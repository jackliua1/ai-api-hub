package repo_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/database"
	"ai-api-hub/internal/repo"
	"ai-api-hub/migrations"
)

// schema is the isolated PostgreSQL schema this package runs against, so the
// integration tests never touch the developer's `public` schema data and
// packages can still be tested in parallel (`go test ./...`).
const schema = "repo_test"

// testPool opens a pool whose search_path points at this package's schema.
// TEST_DATABASE_URL wins over DATABASE_URL; without either the integration
// tests skip and `go test ./...` stays runnable without PostgreSQL.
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

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse database url: %v", err)
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("connect to integration database: %v", err)
	}

	// Fresh schema per pool: DROP/CREATE is scoped to this schema name only.
	if _, err := pool.Exec(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", schema)); err != nil {
		t.Fatalf("drop schema %s: %v", schema, err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf("CREATE SCHEMA %s", schema)); err != nil {
		t.Fatalf("create schema %s: %v", schema, err)
	}

	mctx, mcancel := context.WithTimeout(ctx, 60*time.Second)
	defer mcancel()
	if err := database.RunMigrations(mctx, pool, migrations.FS); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	return pool
}

// seedAdminAndInvite inserts the inviter row the invites.created_by foreign
// key requires, plus one invite code, using plain SQL: admin/invite creation
// belongs to the M3 admin API, not to Task 4.
func seedAdminAndInvite(t *testing.T, pool *pgxpool.Pool, code string, maxUses int) int64 {
	t.Helper()

	ctx := context.Background()
	var adminID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, status, signup_source)
		VALUES ($1, 'argon2id-placeholder', 'admin', 'active', 'seed')
		RETURNING id`, fmt.Sprintf("admin-%d", time.Now().UnixNano())).Scan(&adminID); err != nil {
		t.Fatalf("insert invite creator: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO invites (code, max_uses, created_by) VALUES ($1, $2, $3)`,
		code, maxUses, adminID); err != nil {
		t.Fatalf("insert invite: %v", err)
	}
	return adminID
}

func inviteUses(t *testing.T, pool *pgxpool.Pool, code string) int {
	t.Helper()

	var used int
	if err := pool.QueryRow(context.Background(),
		`SELECT used_count FROM invites WHERE code = $1`, code).Scan(&used); err != nil {
		t.Fatalf("read invite %q: %v", code, err)
	}
	return used
}

func newRepos(pool *pgxpool.Pool) (*repo.UserRepository, *repo.InviteRepository) {
	return repo.NewUserRepository(pool), repo.NewInviteRepository(pool)
}

func registerInput(username, inviteCode string) repo.CreateUserInput {
	return repo.CreateUserInput{
		Username:      username,
		PasswordHash:  "$argon2id$v=19$m=65536,t=3,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		Status:        repo.StatusPending,
		SignupSource:  repo.SourceOpen,
		InviteCode:    inviteCode,
		AgreedAt:      time.Now().UTC(),
		AgreedVersion: "v1",
	}
}

// TestFindByUsernameAndID covers the two plan-mandated lookups and the
// not-found sentinel the service maps onto 40100.
func TestFindByUsernameAndID(t *testing.T) {
	pool := testPool(t)
	users, _ := newRepos(pool)
	ctx := context.Background()

	in := registerInput("find-me", "")
	in.Status = repo.StatusActive
	in.SignupSource = repo.SourceInvite
	created, err := users.Register(ctx, in)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if created.ID == 0 {
		t.Fatal("Register returned zero id")
	}

	byName, err := users.FindByUsername(ctx, "find-me")
	if err != nil {
		t.Fatalf("FindByUsername: %v", err)
	}
	byID, err := users.FindByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	if byName.ID != created.ID || byID.ID != created.ID {
		t.Errorf("lookups returned ids %d/%d, want %d", byName.ID, byID.ID, created.ID)
	}
	if byName.Username != "find-me" || byName.Status != repo.StatusActive || byName.SignupSource != repo.SourceInvite {
		t.Errorf("found user = %+v, want username/status/source preserved", byName)
	}
	if byName.AgreedAt == nil || byName.AgreedVersion == nil || *byName.AgreedVersion != "v1" {
		t.Errorf("agreement trail not stored: agreed_at=%v agreed_version=%v", byName.AgreedAt, byName.AgreedVersion)
	}
	if byName.InvitedBy != nil {
		t.Errorf("invited_by = %d for an invite-less signup, want nil", *byName.InvitedBy)
	}

	if _, err := users.FindByUsername(ctx, "nobody"); !errors.Is(err, repo.ErrNotFound) {
		t.Errorf("FindByUsername(missing) = %v, want ErrNotFound", err)
	}
	if _, err := users.FindByID(ctx, 999999999); !errors.Is(err, repo.ErrNotFound) {
		t.Errorf("FindByID(missing) = %v, want ErrNotFound", err)
	}
}

// TestRegisterConsumesInviteAtomically proves the plan's contract: the atomic
// `UPDATE ... WHERE status='active' AND used_count < max_uses` runs in the
// same transaction as the user insert, activation fields are derived from the
// consumed invite, and an exhausted code is rejected with ErrInviteExhausted.
func TestRegisterConsumesInviteAtomically(t *testing.T) {
	pool := testPool(t)
	users, invites := newRepos(pool)
	ctx := context.Background()

	const code = "one-time-code"
	seedAdminAndInvite(t, pool, code, 1)

	in := registerInput("invited-user", code)
	in.Status = repo.StatusActive
	in.SignupSource = repo.SourceInvite
	created, err := users.Register(ctx, in)
	if err != nil {
		t.Fatalf("first Register: %v", err)
	}
	if created.Status != repo.StatusActive || created.SignupSource != repo.SourceInvite {
		t.Errorf("created user = status %q source %q, want active/invite", created.Status, created.SignupSource)
	}
	if created.InvitedBy == nil {
		t.Fatal("invited_by is nil although an invite code was consumed")
	}
	if got := inviteUses(t, pool, code); got != 1 {
		t.Fatalf("used_count = %d, want 1", got)
	}

	// Second use of the same code must fail without leaving a user behind.
	in2 := registerInput("second-user", code)
	in2.Status = repo.StatusActive
	in2.SignupSource = repo.SourceInvite
	if _, err := users.Register(ctx, in2); !errors.Is(err, repo.ErrInviteExhausted) {
		t.Fatalf("second Register = %v, want ErrInviteExhausted", err)
	}
	after, err := invites.FindByCode(ctx, code)
	if err != nil {
		t.Fatalf("FindByCode: %v", err)
	}
	if after.UsedCount != 1 {
		t.Errorf("used_count after rejected registration = %d, want 1 (transaction rolled back)", after.UsedCount)
	}
	var count int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM users WHERE username = 'second-user'`).Scan(&count); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if count != 0 {
		t.Errorf("rejected registration left %d user row(s), want 0", count)
	}
}

// TestRegisterRollsBackInviteWhenUserInsertFails proves the atomicity in the
// other direction: a failing user insert must not burn an invite use.
func TestRegisterRollsBackInviteWhenUserInsertFails(t *testing.T) {
	pool := testPool(t)
	users, _ := newRepos(pool)
	ctx := context.Background()

	const code = "rollback-code"
	seedAdminAndInvite(t, pool, code, 5)

	in := registerInput("dup-name", code)
	in.Status = repo.StatusActive
	in.SignupSource = repo.SourceInvite
	if _, err := users.Register(ctx, in); err != nil {
		t.Fatalf("first Register: %v", err)
	}
	if got := inviteUses(t, pool, code); got != 1 {
		t.Fatalf("used_count = %d, want 1", got)
	}

	// Same username again: unique violation on users_username_key must abort
	// the whole transaction, invite consumption included.
	if _, err := users.Register(ctx, in); !errors.Is(err, repo.ErrUsernameTaken) {
		t.Fatalf("duplicate Register = %v, want ErrUsernameTaken", err)
	}
	if got := inviteUses(t, pool, code); got != 1 {
		t.Errorf("used_count after unique violation = %d, want 1 (invite use rolled back)", got)
	}
}

// TestConsumeInviteCoversDisabledAndMissingCodes documents that every
// zero-row outcome of the conditional UPDATE collapses into one sentinel,
// which the service reports as 40902 (design section 3.5).
func TestConsumeInviteCoversDisabledAndMissingCodes(t *testing.T) {
	pool := testPool(t)
	users, invites := newRepos(pool)
	ctx := context.Background()

	const code = "disabled-code"
	seedAdminAndInvite(t, pool, code, 3)
	if _, err := pool.Exec(ctx, `UPDATE invites SET status = 'disabled' WHERE code = $1`, code); err != nil {
		t.Fatalf("disable invite: %v", err)
	}

	tx := begin(t, pool)
	if _, err := invites.Consume(ctx, tx, code); !errors.Is(err, repo.ErrInviteExhausted) {
		t.Errorf("Consume(disabled) = %v, want ErrInviteExhausted", err)
	}
	if _, err := invites.Consume(ctx, tx, "does-not-exist"); !errors.Is(err, repo.ErrInviteExhausted) {
		t.Errorf("Consume(missing) = %v, want ErrInviteExhausted", err)
	}
	rollback(t, tx)

	// And registration with an unusable code must not create a user.
	in := registerInput("no-invite", code)
	if _, err := users.Register(ctx, in); !errors.Is(err, repo.ErrInviteExhausted) {
		t.Errorf("Register(disabled code) = %v, want ErrInviteExhausted", err)
	}
}

// TestCreateWithCallerTransaction exercises the plan-literal
// `UserRepository.Create(ctx, tx, input)` entry point for callers that manage
// the transaction themselves (Task 4 plan interface).
func TestCreateWithCallerTransaction(t *testing.T) {
	pool := testPool(t)
	users, _ := newRepos(pool)
	ctx := context.Background()

	tx := begin(t, pool)
	in := registerInput("tx-user", "")
	created, err := users.Create(ctx, tx, in)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Before commit the row is invisible to a new snapshot.
	if _, err := users.FindByUsername(ctx, "tx-user"); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("FindByUsername before commit = %v, want ErrNotFound", err)
	}
	commit(t, tx)

	found, err := users.FindByUsername(ctx, "tx-user")
	if err != nil {
		t.Fatalf("FindByUsername after commit: %v", err)
	}
	if found.ID != created.ID {
		t.Errorf("committed id = %d, want %d", found.ID, created.ID)
	}
}

// TestTouchLastLogin proves the login timestamp is written by the database
// (so profile DTOs show a server clock) and is returned to the caller.
func TestTouchLastLogin(t *testing.T) {
	pool := testPool(t)
	users, _ := newRepos(pool)
	ctx := context.Background()

	created, err := users.Register(ctx, registerInput("login-time", ""))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	at, err := users.TouchLastLogin(ctx, created.ID)
	if err != nil {
		t.Fatalf("TouchLastLogin: %v", err)
	}
	if at.IsZero() {
		t.Fatal("TouchLastLogin returned zero time")
	}
	found, err := users.FindByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	if found.LastLoginAt == nil || !found.LastLoginAt.Equal(at) {
		t.Errorf("last_login_at = %v, want %v", found.LastLoginAt, at)
	}
}

// TestFindByCode covers the read-only invite lookup without consuming a use.
func TestFindByCode(t *testing.T) {
	pool := testPool(t)
	_, invites := newRepos(pool)
	ctx := context.Background()

	const code = "read-only-code"
	seedAdminAndInvite(t, pool, code, 4)

	inv, err := invites.FindByCode(ctx, code)
	if err != nil {
		t.Fatalf("FindByCode: %v", err)
	}
	if inv.Code != code || inv.MaxUses != 4 || inv.UsedCount != 0 || inv.Status != "active" {
		t.Errorf("invite = %+v, want the seeded row", inv)
	}
	if _, err := invites.FindByCode(ctx, "nope"); !errors.Is(err, repo.ErrNotFound) {
		t.Errorf("FindByCode(missing) = %v, want ErrNotFound", err)
	}
	if got := inviteUses(t, pool, code); got != 0 {
		t.Errorf("used_count = %d after a read, want 0", got)
	}
}

func begin(t *testing.T, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	return tx
}

func commit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit tx: %v", err)
	}
}

func rollback(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("rollback tx: %v", err)
	}
}
