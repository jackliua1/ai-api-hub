package auth_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/database"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/auth"
	"ai-api-hub/migrations"
)

// schema isolates this package's integration tests from the developer's
// public schema (see internal/repo/repo_test.go).
const schema = "auth_test"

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

// seedInvite inserts the inviter row invites.created_by requires plus one
// invite code (admin invite creation is an M3 admin-API concern).
func seedInvite(t *testing.T, pool *pgxpool.Pool, code string, maxUses int) int64 {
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

func countUsers(t *testing.T, pool *pgxpool.Pool, where string, args ...any) int {
	t.Helper()

	var n int
	if err := pool.QueryRow(context.Background(),
		"SELECT count(*) FROM users WHERE "+where, args...).Scan(&n); err != nil {
		t.Fatalf("count users: %v", err)
	}
	return n
}

// TestRegisterAndLoginAgainstPostgreSQL walks the flows the plan calls out:
// open registration stays pending and never logs in, an invited registration
// activates, duplicates conflict, exhausted invite codes are rejected, and an
// active account verifies its argon2id password.
func TestRegisterAndLoginAgainstPostgreSQL(t *testing.T) {
	pool := testPool(t)
	users := repo.NewUserRepository(pool)
	failures := newFakeFailures()
	svc := newService(users, failures, openMode())
	ctx := context.Background()

	// 1. Open registration without an invite → pending, agreement recorded.
	res, err := svc.Register(ctx, auth.RegisterInput{
		Username: "pending-user",
		Password: "s3cret-passphrase",
		Agreed:   true,
	})
	if err != nil {
		t.Fatalf("register pending user: %v", err)
	}
	if !res.IsPending() {
		t.Fatalf("status = %q, want pending", res.User.Status)
	}
	if _, err := svc.VerifyPassword(ctx, "pending-user", "s3cret-passphrase"); !apperr.HasCode(err, apperr.CodeAccountNotReviewed) {
		t.Errorf("login as pending user = %v, want 40302", err)
	}

	// 2. Invite registration → active, invite consumed exactly once.
	const code = "ACTIVE-CODE"
	seedInvite(t, pool, code, 1)
	res2, err := svc.Register(ctx, auth.RegisterInput{
		Username:   "active-user",
		Password:   "s3cret-passphrase",
		Agreed:     true,
		InviteCode: code,
	})
	if err != nil {
		t.Fatalf("register invited user: %v", err)
	}
	if res2.IsPending() {
		t.Fatalf("status = %q, want active", res2.User.Status)
	}

	// 3. Duplicate username → 40900 (unique constraint surfaced as a
	// conflict, not as a generic 50000).
	_, err = svc.Register(ctx, auth.RegisterInput{
		Username: "active-user",
		Password: "another-passphrase",
		Agreed:   true,
	})
	if !apperr.HasCode(err, apperr.CodeConflict) {
		t.Fatalf("duplicate registration = %v, want 40900", err)
	}

	// 4. Reusing the exhausted invite code → 40902 without creating a user.
	_, err = svc.Register(ctx, auth.RegisterInput{
		Username:   "third-user",
		Password:   "s3cret-passphrase",
		Agreed:     true,
		InviteCode: code,
	})
	if !apperr.HasCode(err, apperr.CodeInviteExhausted) {
		t.Fatalf("exhausted invite = %v, want 40902", err)
	}
	if n := countUsers(t, pool, "username = 'third-user'"); n != 0 {
		t.Errorf("rejected registration created %d row(s), want 0", n)
	}

	// 5. Active account: correct password logs in and stamps last_login_at.
	got, err := svc.VerifyPassword(ctx, "active-user", "s3cret-passphrase")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if got.LastLoginAt == nil {
		t.Error("last_login_at not stored on successful login")
	}
	if _, err := svc.VerifyPassword(ctx, "active-user", "wrong-password"); !apperr.HasCode(err, apperr.CodeUnauthorized) {
		t.Errorf("wrong password = %v, want 40100", err)
	}
}

// TestConcurrentInviteConsumptionIsAtomic is the plan's concurrency check:
// parallel registrations racing on one invite code must never exceed
// invites.max_uses, because the counter update and the user insert share a
// transaction.
func TestConcurrentInviteConsumptionIsAtomic(t *testing.T) {
	pool := testPool(t)
	users := repo.NewUserRepository(pool)
	svc := newService(users, newFakeFailures(), openMode())
	ctx := context.Background()

	const (
		code     = "RACE-CODE"
		maxUses  = 2
		attempts = 6
	)
	adminID := seedInvite(t, pool, code, maxUses)

	var wg sync.WaitGroup
	errs := make([]error, attempts)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = svc.Register(ctx, auth.RegisterInput{
				Username:   fmt.Sprintf("racer-%d", i),
				Password:   "s3cret-passphrase",
				Agreed:     true,
				InviteCode: code,
			})
		}(i)
	}
	wg.Wait()

	ok, exhausted, other := 0, 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case apperr.HasCode(err, apperr.CodeInviteExhausted):
			exhausted++
		default:
			other++
			t.Errorf("unexpected registration error: %v", err)
		}
	}
	if other != 0 {
		t.Fatalf("%d unexpected error(s), want 0", other)
	}
	if ok != maxUses {
		t.Errorf("successful registrations = %d, want exactly max_uses = %d", ok, maxUses)
	}
	if exhausted != attempts-maxUses {
		t.Errorf("rejected registrations = %d, want %d", exhausted, attempts-maxUses)
	}

	var used int
	if err := pool.QueryRow(ctx,
		`SELECT used_count FROM invites WHERE code = $1`, code).Scan(&used); err != nil {
		t.Fatalf("read used_count: %v", err)
	}
	if used != maxUses {
		t.Errorf("used_count = %d, want %d", used, maxUses)
	}
	if n := countUsers(t, pool, "invited_by = $1", adminID); n != maxUses {
		t.Errorf("users created from this invite = %d, want %d", n, maxUses)
	}
}

// testRedis returns a client for the Compose Redis, or skips when neither
// TEST_REDIS_ADDR nor REDIS_ADDR points at one.
func testRedis(t *testing.T) *redis.Client {
	t.Helper()

	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		addr = os.Getenv("REDIS_ADDR")
	}
	if strings.TrimSpace(addr) == "" {
		t.Skip("integration test: set TEST_REDIS_ADDR (or REDIS_ADDR) to a disposable Redis")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := database.OpenRedis(ctx, addr)
	if err != nil {
		t.Fatalf("connect to redis at %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// TestRedisFailureStoreLockout exercises the production counter implementation:
// key login_fail:{username}, TTL refreshed on every failure, cleared on reset.
func TestRedisFailureStoreLockout(t *testing.T) {
	client := testRedis(t)
	ctx := context.Background()
	store := auth.NewRedisFailureStore(client, 0) // default 15 minute TTL

	user := fmt.Sprintf("lockout-%d", time.Now().UnixNano())
	t.Cleanup(func() { _ = store.Reset(context.Background(), user) })

	if count, remaining, err := store.Status(ctx, user); err != nil || count != 0 || remaining != 0 {
		t.Fatalf("Status on a fresh key = (%d, %v, %v), want (0, 0, nil)", count, remaining, err)
	}

	for i := 1; i <= auth.DefaultFailThreshold; i++ {
		count, err := store.RecordFailure(ctx, user)
		if err != nil {
			t.Fatalf("RecordFailure #%d: %v", i, err)
		}
		if count != int64(i) {
			t.Fatalf("counter = %d, want %d", count, i)
		}
	}

	count, remaining, err := store.Status(ctx, user)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if count != auth.DefaultFailThreshold {
		t.Errorf("counter = %d, want %d", count, auth.DefaultFailThreshold)
	}
	if remaining <= 14*time.Minute || remaining > auth.DefaultLockoutTTL {
		t.Errorf("remaining lockout = %v, want close to %v", remaining, auth.DefaultLockoutTTL)
	}

	if err := store.Reset(ctx, user); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if count, _, err := store.Status(ctx, user); err != nil || count != 0 {
		t.Errorf("Status after Reset = (%d, _, %v), want 0", count, err)
	}
}

// TestRedisFailureStoreExpires proves the TTL actually releases the lock, so
// a locked account is not stuck forever (15 minutes in production, shortened
// here to keep the test fast).
func TestRedisFailureStoreExpires(t *testing.T) {
	client := testRedis(t)
	store := auth.NewRedisFailureStore(client, 500*time.Millisecond)
	ctx := context.Background()

	user := fmt.Sprintf("expiry-%d", time.Now().UnixNano())
	t.Cleanup(func() { _ = store.Reset(context.Background(), user) })

	if _, err := store.RecordFailure(ctx, user); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	if count, _, err := store.Status(ctx, user); err != nil || count != 1 {
		t.Fatalf("Status before expiry = (%d, _, %v), want 1", count, err)
	}

	time.Sleep(700 * time.Millisecond)
	if count, remaining, err := store.Status(ctx, user); err != nil || count != 0 || remaining != 0 {
		t.Errorf("Status after TTL = (%d, %v, %v), want (0, 0, nil)", count, remaining, err)
	}
}

// TestLoginLockoutEndToEnd wires the real Redis store and the real repository
// together: five wrong passwords lock the username for the configured window,
// and even the correct password stays rejected until the counter clears.
func TestLoginLockoutEndToEnd(t *testing.T) {
	pool := testPool(t)
	client := testRedis(t)

	users := repo.NewUserRepository(pool)
	store := auth.NewRedisFailureStore(client, 0)
	svc := newService(users, store, openMode())
	ctx := context.Background()

	const code = "LOCKOUT-CODE"
	seedInvite(t, pool, code, 1)

	username := fmt.Sprintf("locked-%d", time.Now().UnixNano())
	if _, err := svc.Register(ctx, auth.RegisterInput{
		Username:   username,
		Password:   "s3cret-passphrase",
		Agreed:     true,
		InviteCode: code,
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	t.Cleanup(func() { _ = store.Reset(context.Background(), username) })

	for i := 1; i <= auth.DefaultFailThreshold; i++ {
		if _, err := svc.VerifyPassword(ctx, username, "wrong-password"); !apperr.HasCode(err, apperr.CodeUnauthorized) {
			t.Fatalf("attempt %d = %v, want 40100", i, err)
		}
	}

	if _, err := svc.VerifyPassword(ctx, username, "s3cret-passphrase"); !apperr.HasCode(err, apperr.CodeRateLimited) {
		t.Fatalf("correct password while locked = %v, want 42900", err)
	}

	// Simulate the 15-minute window elapsing: the counter clears and the very
	// same credentials work again.
	if err := store.Reset(ctx, username); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if _, err := svc.VerifyPassword(ctx, username, "s3cret-passphrase"); err != nil {
		t.Fatalf("login after the lockout window = %v, want success", err)
	}
}
