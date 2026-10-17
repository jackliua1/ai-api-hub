package database_test

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"ai-api-hub/internal/database"
	"ai-api-hub/migrations"

	"github.com/jackc/pgx/v5/pgxpool"
)

var migrationNamePattern = regexp.MustCompile(`^\d{4}_[a-z0-9_]+\.sql$`)

// TestMigrationFilesAreNumbered runs without a database: migration discovery
// expects lexical, numbered filenames, so a misnamed file must fail loudly.
func TestMigrationFilesAreNumbered(t *testing.T) {
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("no embedded migration files")
	}

	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		names = append(names, e.Name())
	}
	if !sort.StringsAreSorted(names) {
		t.Errorf("migration files not in lexical order: %v", names)
	}
	for _, n := range names {
		if !migrationNamePattern.MatchString(n) {
			t.Errorf("migration file %q does not match NNNN_name.sql", n)
		}
	}
	if names[0] != "0001_init.sql" {
		t.Errorf("first migration = %q, want 0001_init.sql", names[0])
	}
}

// testPool opens a pool for the integration database. TEST_DATABASE_URL wins
// over DATABASE_URL so a dedicated test database can be used. The test is
// skipped when neither variable is set, so `go test ./...` stays runnable on
// machines without PostgreSQL.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("DATABASE_URL")
	}
	if strings.TrimSpace(dsn) == "" {
		t.Skip("integration test: set TEST_DATABASE_URL (or DATABASE_URL) to a disposable PostgreSQL database")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := database.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to integration database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// resetSchema drops only the objects M1 owns, so pointing the test at a real
// database cannot take down tables outside this project's scope.
func resetSchema(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	ctx := context.Background()
	stmts := []string{
		// M2 tables first (they reference users/api_keys); CASCADE covers the
		// usage_logs → transactions FK both ways.
		"DROP TABLE IF EXISTS alerts CASCADE",
		"DROP TABLE IF EXISTS audit_logs CASCADE",
		"DROP TABLE IF EXISTS usage_logs CASCADE",
		"DROP TABLE IF EXISTS price_rules CASCADE",
		"DROP TABLE IF EXISTS channel_models CASCADE",
		"DROP TABLE IF EXISTS model_prices CASCADE",
		"DROP TABLE IF EXISTS channels CASCADE",
		"DROP TABLE IF EXISTS providers CASCADE",
		"DROP TABLE IF EXISTS transactions CASCADE",
		"DROP TABLE IF EXISTS api_keys CASCADE",
		"DROP TABLE IF EXISTS invites CASCADE",
		"DROP TABLE IF EXISTS users CASCADE",
		"DROP TABLE IF EXISTS orders CASCADE",
		"DROP TABLE IF EXISTS announcements CASCADE",
		"DROP TABLE IF EXISTS settings CASCADE",
		"DROP TABLE IF EXISTS schema_migrations CASCADE",
	}
	for _, stmt := range stmts {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("reset schema (%q): %v", stmt, err)
		}
	}
}

func appliedVersions(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()

	rows, err := pool.Query(context.Background(),
		`SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	defer rows.Close()

	var versions []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("scan schema_migrations: %v", err)
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate schema_migrations: %v", err)
	}
	return versions
}

// TestRunMigrationsTwiceSecondRunIsNoOp is the plan's core integration check:
// 0001_init.sql is plain CREATE TABLE DDL (not idempotent), so a second run
// can only succeed if the version was recorded and the file was skipped.
func TestRunMigrationsTwiceSecondRunIsNoOp(t *testing.T) {
	pool := testPool(t)
	resetSchema(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if err := database.RunMigrations(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("first RunMigrations: %v", err)
	}
	first := appliedVersions(t, pool)
	// Lexical order, one entry per applied file (0001_init + 0002_gateway_billing).
	wantVersions := []string{"0001_init", "0002_gateway_billing", "0003_m3_operations"}
	if !equalStrings(first, wantVersions) {
		t.Fatalf("applied versions after first run = %v, want %v", first, wantVersions)
	}

	// The probe row proves the second run neither re-executes DDL nor resets
	// data that the first run created.
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (username, password_hash) VALUES ($1, $2)`,
		"probe-user", "argon2id-placeholder"); err != nil {
		t.Fatalf("insert probe row: %v", err)
	}

	if err := database.RunMigrations(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("second RunMigrations (must be a no-op): %v", err)
	}
	second := appliedVersions(t, pool)
	if !equalStrings(first, second) {
		t.Fatalf("applied versions changed on second run: %v -> %v", first, second)
	}

	var users int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&users); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if users != 1 {
		t.Errorf("users rows = %d, want 1 (second run must not reset data)", users)
	}
}

// TestMigrationSchemaMatchesDesign pins columns, constraints, and indexes to
// design sections 4.1-4.3 and 4.8.
func TestMigrationSchemaMatchesDesign(t *testing.T) {
	pool := testPool(t)
	resetSchema(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := database.RunMigrations(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}

	t.Run("users columns", func(t *testing.T) {
		assertColumnTypes(t, pool, "users", map[string]string{
			"id":             "bigint",
			"username":       "character varying(64)",
			"password_hash":  "text",
			"role":           "character varying(16)",
			"status":         "character varying(16)",
			"balance":        "numeric(18,6)",
			"invited_by":     "bigint",
			"signup_source":  "character varying(16)",
			"email":          "character varying(128)",
			"agreed_at":      "timestamp with time zone",
			"agreed_version": "character varying(32)",
			"remark":         "text",
			"last_login_at":  "timestamp with time zone",
			"created_at":     "timestamp with time zone",
			"updated_at":     "timestamp with time zone",
		})
	})

	t.Run("api_keys columns", func(t *testing.T) {
		assertColumnTypes(t, pool, "api_keys", map[string]string{
			"id":                "bigint",
			"user_id":           "bigint",
			"name":              "character varying(64)",
			"key_prefix":        "character varying(12)",
			"key_hash":          "character varying(64)",
			"status":            "character varying(16)",
			"concurrency_limit": "integer",
			"rate_limit_rpm":    "integer",
			"daily_spend_limit": "numeric(18,6)",
			"allowed_models":    "jsonb",
			"ip_whitelist":      "jsonb",
			"expires_at":        "timestamp with time zone",
			"last_used_at":      "timestamp with time zone",
			"created_at":        "timestamp with time zone",
		})
	})

	t.Run("invites columns", func(t *testing.T) {
		assertColumnTypes(t, pool, "invites", map[string]string{
			"id":         "bigint",
			"code":       "character varying(32)",
			"max_uses":   "integer",
			"used_count": "integer",
			"status":     "character varying(16)",
			"created_by": "bigint",
			"created_at": "timestamp with time zone",
		})
	})

	t.Run("transactions columns", func(t *testing.T) {
		assertColumnTypes(t, pool, "transactions", map[string]string{
			"id":            "bigint",
			"user_id":       "bigint",
			"order_id":      "bigint",
			"usage_log_id":  "bigint",
			"type":          "character varying(16)",
			"amount":        "numeric(18,6)",
			"balance_after": "numeric(18,6)",
			"remark":        "character varying(255)",
			"created_at":    "timestamp with time zone",
		})
	})

	t.Run("balance check constraint", func(t *testing.T) {
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (username, password_hash, balance)
			 VALUES ('neg-balance', 'x', -0.01)`); err == nil {
			t.Error("INSERT with balance = -0.01 succeeded, want CHECK (balance >= 0) violation")
		}
	})

	t.Run("unique username", func(t *testing.T) {
		stmt := `INSERT INTO users (username, password_hash) VALUES ($1, 'x')`
		if _, err := pool.Exec(ctx, stmt, "dup-user"); err != nil {
			t.Fatalf("first insert: %v", err)
		}
		if _, err := pool.Exec(ctx, stmt, "dup-user"); err == nil {
			t.Error("second insert of same username succeeded, want unique violation")
		}
	})

	t.Run("unique email", func(t *testing.T) {
		stmt := `INSERT INTO users (username, password_hash, email) VALUES ($1, 'x', 'dup@example.com')`
		if _, err := pool.Exec(ctx, stmt, "email-owner"); err != nil {
			t.Fatalf("first insert: %v", err)
		}
		if _, err := pool.Exec(ctx, stmt, "email-other"); err == nil {
			t.Error("second insert with same email succeeded, want unique violation")
		}

		// NULL emails stay allowed (design 4.1: optional contact field).
		nullStmt := `INSERT INTO users (username, password_hash) VALUES ($1, 'x')`
		if _, err := pool.Exec(ctx, nullStmt, "email-null-a"); err != nil {
			t.Fatalf("insert user without email (a): %v", err)
		}
		if _, err := pool.Exec(ctx, nullStmt, "email-null-b"); err != nil {
			t.Errorf("insert user without email (b): %v; NULL emails must not collide", err)
		}
	})

	t.Run("unique invite code", func(t *testing.T) {
		stmt := `INSERT INTO invites (code, created_by) VALUES ($1, (SELECT min(id) FROM users))`
		if _, err := pool.Exec(ctx, stmt, "dup-code"); err != nil {
			t.Fatalf("first insert: %v", err)
		}
		if _, err := pool.Exec(ctx, stmt, "dup-code"); err == nil {
			t.Error("second insert of same invite code succeeded, want unique violation")
		}
	})

	t.Run("unique key hash", func(t *testing.T) {
		stmt := `INSERT INTO api_keys (user_id, key_prefix, key_hash)
		         VALUES ((SELECT min(id) FROM users), 'sk-abc123', $1)`
		if _, err := pool.Exec(ctx, stmt, strings.Repeat("a", 64)); err != nil {
			t.Fatalf("first insert: %v", err)
		}
		if _, err := pool.Exec(ctx, stmt, strings.Repeat("a", 64)); err == nil {
			t.Error("second insert of same key_hash succeeded, want unique violation")
		}
	})

	t.Run("indexes", func(t *testing.T) {
		wantIndexes := []string{
			"users_username_key",            // UNIQUE (username), design 4.1
			"users_email_key",               // UNIQUE (email), design 4.1
			"idx_users_status",              // design 4.1
			"invites_code_key",              // UNIQUE (code), design 4.3
			"api_keys_key_hash_key",         // UNIQUE (key_hash), design 4.2
			"idx_api_keys_user_id",          // list keys by owner
			"idx_transactions_user_created", // design 4.8 (user_id, created_at DESC)
		}
		have := indexNames(t, pool)
		for _, name := range wantIndexes {
			if !contains(have, name) {
				t.Errorf("index %q missing; have %v", name, have)
			}
		}
	})
}

// TestSeedAdminIsIdempotent proves the plan's --seed-admin contract: the
// account is created once, hashed with argon2id, and later runs never rewrite
// it. There is no default password (design section 7).
func TestSeedAdminIsIdempotent(t *testing.T) {
	pool := testPool(t)
	resetSchema(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := database.RunMigrations(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}

	if _, err := database.SeedAdmin(ctx, pool, "root", ""); err == nil {
		t.Error("SeedAdmin with empty password succeeded, want error (no default password)")
	}
	if _, err := database.SeedAdmin(ctx, pool, "  ", "secret-value"); err == nil {
		t.Error("SeedAdmin with blank username succeeded, want error")
	}

	created, err := database.SeedAdmin(ctx, pool, "root", "change-me-admin-pass")
	if err != nil {
		t.Fatalf("first SeedAdmin: %v", err)
	}
	if !created {
		t.Fatal("first SeedAdmin created = false, want true")
	}

	type adminRow struct {
		username, role, status, signupSource, passwordHash string
	}
	var first adminRow
	if err := pool.QueryRow(ctx, `
		SELECT username, role, status, signup_source, password_hash
		FROM users WHERE username = 'root'`).
		Scan(&first.username, &first.role, &first.status, &first.signupSource, &first.passwordHash); err != nil {
		t.Fatalf("read seeded admin: %v", err)
	}
	if first.role != "admin" || first.status != "active" || first.signupSource != "seed" {
		t.Errorf("seeded admin = %+v, want role=admin status=active signup_source=seed", first)
	}
	if !strings.HasPrefix(first.passwordHash, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Errorf("password hash = %q, want argon2id PHC hash with m=65536,t=3,p=4", first.passwordHash)
	}
	if first.passwordHash == "change-me-admin-pass" {
		t.Error("password stored in plaintext")
	}

	// Second run must skip: same row, unchanged hash, still one admin.
	created, err = database.SeedAdmin(ctx, pool, "root", "a-different-passphrase")
	if err != nil {
		t.Fatalf("second SeedAdmin: %v", err)
	}
	if created {
		t.Error("second SeedAdmin created = true, want false (username already present)")
	}
	var second adminRow
	if err := pool.QueryRow(ctx, `
		SELECT username, role, status, signup_source, password_hash
		FROM users WHERE username = 'root'`).
		Scan(&second.username, &second.role, &second.status, &second.signupSource, &second.passwordHash); err != nil {
		t.Fatalf("re-read seeded admin: %v", err)
	}
	if second.passwordHash != first.passwordHash {
		t.Error("second SeedAdmin rewrote the stored password hash")
	}

	var count int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM users WHERE role = 'admin'`).Scan(&count); err != nil {
		t.Fatalf("count admins: %v", err)
	}
	if count != 1 {
		t.Errorf("admin count = %d, want 1", count)
	}
}

func assertColumnTypes(t *testing.T, pool *pgxpool.Pool, table string, want map[string]string) {
	t.Helper()

	rows, err := pool.Query(context.Background(), `
		SELECT column_name, data_type,
		       character_maximum_length,
		       coalesce(numeric_precision, 0), coalesce(numeric_scale, 0)
		FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = $1`, table)
	if err != nil {
		t.Fatalf("read columns of %s: %v", table, err)
	}
	defer rows.Close()

	type colType struct {
		dataType  string
		precision int
		scale     int
	}
	have := map[string]colType{}
	for rows.Next() {
		var col, dt string
		var charLen *int64
		var precision, scale int
		if err := rows.Scan(&col, &dt, &charLen, &precision, &scale); err != nil {
			t.Fatalf("scan column row: %v", err)
		}
		// information_schema reports varchar length separately from data_type.
		if charLen != nil {
			dt = fmt.Sprintf("%s(%d)", dt, *charLen)
		} else if dt == "numeric" && precision > 0 {
			dt = fmt.Sprintf("numeric(%d,%d)", precision, scale)
		}
		have[col] = colType{dt, precision, scale}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate columns: %v", err)
	}

	for col, wantType := range want {
		got, ok := have[col]
		if !ok {
			t.Errorf("%s.%s missing", table, col)
			continue
		}
		if got.dataType != wantType {
			t.Errorf("%s.%s type = %q, want %q", table, col, got.dataType, wantType)
		}
	}
	for col := range have {
		if _, ok := want[col]; !ok {
			t.Errorf("%s.%s exists but is not part of the M1 design table", table, col)
		}
	}
}

func indexNames(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()

	rows, err := pool.Query(context.Background(),
		`SELECT indexname FROM pg_indexes WHERE schemaname = 'public'`)
	if err != nil {
		t.Fatalf("read pg_indexes: %v", err)
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scan index row: %v", err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate indexes: %v", err)
	}
	sort.Strings(names)
	return names
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
