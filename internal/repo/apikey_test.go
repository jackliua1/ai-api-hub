package repo_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/repo"
)

// The API key tests run against the same isolated schema as the rest of the
// package (see testPool) because the guarantees under test — SHA-256-only
// storage, the `status <> 'revoked'` guard, the ownership predicate — are
// SQL-level properties. An in-memory fake cannot prove them.

// keyPlaintext stands in for what internal/service/apikey issued.
const keyPlaintext = "sk-0123456789abcdef0123456789abcdef0123456789abcdef"

func seedKeyUser(t *testing.T, pool *pgxpool.Pool, username string) int64 {
	t.Helper()

	var id int64
	err := pool.QueryRow(context.Background(), `
		INSERT INTO users (username, password_hash, role, status, signup_source)
		VALUES ($1, 'argon2id-placeholder', 'user', 'active', 'open')
		RETURNING id`, username).Scan(&id)
	if err != nil {
		t.Fatalf("insert key owner: %v", err)
	}
	return id
}

// keyInput builds the repository input the service produces: the SHA-256 hex
// of the full plaintext plus its display prefix, never the secret itself.
func keyInput(userID int64, plaintext string) repo.CreateAPIKeyInput {
	sum := sha256.Sum256([]byte(plaintext))
	return repo.CreateAPIKeyInput{
		UserID:    userID,
		KeyPrefix: plaintext[:9],
		KeyHash:   hex.EncodeToString(sum[:]),
	}
}

func countKeys(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()

	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM api_keys`).Scan(&n); err != nil {
		t.Fatalf("count api_keys: %v", err)
	}
	return n
}

func findRaw(t *testing.T, pool *pgxpool.Pool, id int64) repo.APIKey {
	t.Helper()

	key, err := repo.NewAPIKeyRepository(pool).FindByID(context.Background(), ownerOf(t, pool, id), id)
	if err != nil {
		t.Fatalf("FindByID(%d): %v", id, err)
	}
	return key
}

// ownerOf reads user_id directly so a test can ask for the *correct* owner of
// a row without threading it through every helper.
func ownerOf(t *testing.T, pool *pgxpool.Pool, id int64) int64 {
	t.Helper()

	var uid int64
	if err := pool.QueryRow(context.Background(),
		`SELECT user_id FROM api_keys WHERE id = $1`, id).Scan(&uid); err != nil {
		t.Fatalf("read owner of key %d: %v", id, err)
	}
	return uid
}

// TestCreateStoresOnlyHashAndPrefix is the storage half of design section
// 3.5: the row must hold the SHA-256 hash and the display prefix, and no
// fragment of the secret beyond that prefix.
func TestCreateStoresOnlyHashAndPrefix(t *testing.T) {
	pool := testPool(t)
	keys := repo.NewAPIKeyRepository(pool)
	ctx := context.Background()
	user := seedKeyUser(t, pool, "key-owner")

	created, err := keys.Create(ctx, keyInput(user, keyPlaintext))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.ID == 0 {
		t.Fatal("Create returned a zero id")
	}
	if created.Status != repo.KeyStatusEnabled {
		t.Errorf("status = %q, want enabled (column default)", created.Status)
	}
	if created.UserID != user {
		t.Errorf("user_id = %d, want %d", created.UserID, user)
	}

	// Raw columns as the database stores them.
	var storedHash, storedPrefix string
	if err := pool.QueryRow(ctx,
		`SELECT key_hash, key_prefix FROM api_keys WHERE id = $1`, created.ID).
		Scan(&storedHash, &storedPrefix); err != nil {
		t.Fatalf("read raw key columns: %v", err)
	}
	sum := sha256.Sum256([]byte(keyPlaintext))
	if want := hex.EncodeToString(sum[:]); storedHash != want {
		t.Errorf("key_hash = %q, want SHA-256 hex %q", storedHash, want)
	}
	if len(storedHash) != 64 {
		t.Errorf("len(key_hash) = %d, want 64 (sha256 hex)", len(storedHash))
	}
	if storedPrefix != keyPlaintext[:9] {
		t.Errorf("key_prefix = %q, want %q", storedPrefix, keyPlaintext[:9])
	}
	if len(storedPrefix) > 12 {
		t.Errorf("key_prefix is %d chars, exceeds varchar(12)", len(storedPrefix))
	}

	// No row serialization may contain the secret (only its 9-char prefix).
	var rowJSON string
	if err := pool.QueryRow(ctx,
		`SELECT row_to_json(k)::text FROM api_keys k WHERE id = $1`, created.ID).
		Scan(&rowJSON); err != nil {
		t.Fatalf("serialize row: %v", err)
	}
	if strings.Contains(rowJSON, keyPlaintext) {
		t.Errorf("row JSON contains the full plaintext: %s", rowJSON)
	}
	// The entropy after the display prefix (42 hex chars) must be absent.
	if strings.Contains(rowJSON, keyPlaintext[9:]) {
		t.Errorf("row JSON contains the secret tail of the plaintext: %s", rowJSON)
	}
	if strings.Contains(storedHash, keyPlaintext) {
		t.Error("key_hash contains the plaintext")
	}
}

func TestCreateRejectsDuplicateKeyHash(t *testing.T) {
	pool := testPool(t)
	keys := repo.NewAPIKeyRepository(pool)
	ctx := context.Background()
	userA := seedKeyUser(t, pool, "dup-a")
	userB := seedKeyUser(t, pool, "dup-b")

	if _, err := keys.Create(ctx, keyInput(userA, keyPlaintext)); err != nil {
		t.Fatalf("first Create: %v", err)
	}
	// api_keys.key_hash is UNIQUE: a second row with the same hash — even
	// under another user — must surface as the collision sentinel.
	dup := keyInput(userB, keyPlaintext)
	dup.KeyPrefix = "sk-other1"
	if _, err := keys.Create(ctx, dup); !errors.Is(err, repo.ErrKeyHashTaken) {
		t.Errorf("duplicate Create = %v, want ErrKeyHashTaken", err)
	}
	if got := countKeys(t, pool); got != 1 {
		t.Errorf("rows = %d, want 1 (the duplicate insert rolled back)", got)
	}
}

func TestListScopesToUserAndPaginatesNewestFirst(t *testing.T) {
	pool := testPool(t)
	keys := repo.NewAPIKeyRepository(pool)
	ctx := context.Background()
	alice := seedKeyUser(t, pool, "list-alice")
	bob := seedKeyUser(t, pool, "list-bob")

	// Alice gets three keys, one of them with full limit metadata.
	full := keyInput(alice, "sk-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	full.Name = ptrStr("with-limits")
	full.ConcurrencyLimit = ptrInt(5)
	full.RateLimitRPM = ptrInt(60)
	full.DailySpendLimit = ptrFloat(12.5)
	full.AllowedModels = []string{"deepseek-chat", "gpt-4o-mini"}
	full.IPWhitelist = []string{"10.0.0.0/8", "203.0.113.9"}
	full.ExpiresAt = ptrTime(time.Now().UTC().Add(24 * time.Hour))
	first, err := keys.Create(ctx, full)
	if err != nil {
		t.Fatalf("Create(full): %v", err)
	}
	second, err := keys.Create(ctx, keyInput(alice, "sk-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	third, err := keys.Create(ctx, keyInput(alice, "sk-cccccccccccccccccccccccccccccccccccccccccccccccc"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := keys.Create(ctx, keyInput(bob, fmt.Sprintf("sk-%048d", i))); err != nil {
			t.Fatalf("Create(bob): %v", err)
		}
	}

	// The full round trip of every nullable limit column.
	fullRow, err := keys.FindByID(ctx, alice, first.ID)
	if err != nil {
		t.Fatalf("FindByID(full): %v", err)
	}
	if fullRow.Name == nil || *fullRow.Name != "with-limits" {
		t.Errorf("name = %v, want with-limits", fullRow.Name)
	}
	if fullRow.ConcurrencyLimit == nil || *fullRow.ConcurrencyLimit != 5 ||
		fullRow.RateLimitRPM == nil || *fullRow.RateLimitRPM != 60 ||
		fullRow.DailySpendLimit == nil || *fullRow.DailySpendLimit != 12.5 {
		t.Errorf("limits = %+v, want the stored values", fullRow)
	}
	if len(fullRow.AllowedModels) != 2 || fullRow.AllowedModels[1] != "gpt-4o-mini" {
		t.Errorf("allowed_models = %v, want [deepseek-chat gpt-4o-mini]", fullRow.AllowedModels)
	}
	if len(fullRow.IPWhitelist) != 2 || fullRow.IPWhitelist[0] != "10.0.0.0/8" {
		t.Errorf("ip_whitelist = %v, want the stored list", fullRow.IPWhitelist)
	}
	if fullRow.ExpiresAt == nil {
		t.Error("expires_at = nil, want the stored timestamp")
	}

	// NULL jsonb columns must scan as nil (design 4.2: NULL = defaults).
	bareRow, err := keys.FindByID(ctx, alice, second.ID)
	if err != nil {
		t.Fatalf("FindByID(bare): %v", err)
	}
	if bareRow.AllowedModels != nil || bareRow.IPWhitelist != nil ||
		bareRow.ConcurrencyLimit != nil || bareRow.RateLimitRPM != nil ||
		bareRow.DailySpendLimit != nil || bareRow.ExpiresAt != nil || bareRow.Name != nil {
		t.Errorf("bare row = %+v, want every nullable column nil", bareRow)
	}

	page1, total, err := keys.List(ctx, alice, 2, 0)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if total != 3 || len(page1) != 2 {
		t.Fatalf("total=%d page=%d, want 3/2", total, len(page1))
	}
	if page1[0].ID != third.ID || page1[1].ID != second.ID {
		t.Errorf("order = %d,%d, want newest first (%d,%d)", page1[0].ID, page1[1].ID, third.ID, second.ID)
	}
	for _, k := range page1 {
		if k.UserID != alice {
			t.Errorf("List returned key %d of user %d, want only user %d", k.ID, k.UserID, alice)
		}
	}

	page2, total, err := keys.List(ctx, alice, 2, 2)
	if err != nil {
		t.Fatalf("List(page 2): %v", err)
	}
	if total != 3 || len(page2) != 1 || page2[0].ID != first.ID {
		t.Errorf("page 2 = %+v (total %d), want the oldest key with total 3", page2, total)
	}

	bobPage, bobTotal, err := keys.List(ctx, bob, 10, 0)
	if err != nil {
		t.Fatalf("List(bob): %v", err)
	}
	if bobTotal != 2 || len(bobPage) != 2 {
		t.Errorf("bob total=%d page=%d, want 2/2", bobTotal, len(bobPage))
	}
	for _, k := range bobPage {
		if k.UserID != bob {
			t.Errorf("List returned key %d of user %d to bob", k.ID, k.UserID)
		}
	}
}

// TestFindByIDEnforcesOwnership proves the predicate every query carries: a
// row that exists but belongs to someone else is repo.ErrKeyNotFound, so no
// caller can probe for other users' key ids.
func TestFindByIDEnforcesOwnership(t *testing.T) {
	pool := testPool(t)
	keys := repo.NewAPIKeyRepository(pool)
	ctx := context.Background()
	alice := seedKeyUser(t, pool, "own-alice")
	bob := seedKeyUser(t, pool, "own-bob")

	created, err := keys.Create(ctx, keyInput(alice, keyPlaintext))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if _, err := keys.FindByID(ctx, alice, created.ID); err != nil {
		t.Fatalf("FindByID(owner): %v", err)
	}
	if _, err := keys.FindByID(ctx, bob, created.ID); !errors.Is(err, repo.ErrKeyNotFound) {
		t.Errorf("FindByID(other user) = %v, want ErrKeyNotFound", err)
	}
	if _, err := keys.FindByID(ctx, alice, 999999999); !errors.Is(err, repo.ErrKeyNotFound) {
		t.Errorf("FindByID(missing) = %v, want ErrKeyNotFound", err)
	}
}

// TestUpdateReplacesColumnsAndGuardsRevokedRow covers the full-replace PUT
// semantics and — crucially — the `AND status <> 'revoked'` guard that keeps
// revocation terminal: a guarded UPDATE hitting a revoked row affects zero
// rows and must never re-enable the key.
func TestUpdateReplacesColumnsAndGuardsRevokedRow(t *testing.T) {
	pool := testPool(t)
	keys := repo.NewAPIKeyRepository(pool)
	ctx := context.Background()
	alice := seedKeyUser(t, pool, "upd-alice")
	bob := seedKeyUser(t, pool, "upd-bob")

	created, err := keys.Create(ctx, keyInput(alice, keyPlaintext))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := keys.Update(ctx, alice, created.ID, repo.UpdateAPIKeyInput{
		Name:          nil, // clears the label
		Status:        repo.KeyStatusDisabled,
		RateLimitRPM:  ptrInt(30),
		IPWhitelist:   []string{"192.0.2.1"},
		AllowedModels: nil, // clears the model list back to NULL
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	updated, err := keys.FindByID(ctx, alice, created.ID)
	if err != nil {
		t.Fatalf("FindByID after update: %v", err)
	}
	if updated.Status != repo.KeyStatusDisabled {
		t.Errorf("status = %q, want disabled", updated.Status)
	}
	if updated.Name != nil || updated.ConcurrencyLimit != nil ||
		updated.AllowedModels != nil || updated.ExpiresAt != nil {
		t.Errorf("cleared columns = %+v, want nil after a full replace", updated)
	}
	if updated.RateLimitRPM == nil || *updated.RateLimitRPM != 30 {
		t.Errorf("rate_limit_rpm = %v, want 30", updated.RateLimitRPM)
	}
	if len(updated.IPWhitelist) != 1 || updated.IPWhitelist[0] != "192.0.2.1" {
		t.Errorf("ip_whitelist = %v, want [192.0.2.1]", updated.IPWhitelist)
	}
	if updated.KeyHash != created.KeyHash || updated.KeyPrefix != created.KeyPrefix {
		t.Error("update modified the credential columns — they are immutable")
	}

	// Ownership: another user's UPDATE is a zero-row update, not an error of
	// the database, and leaves the row untouched.
	before, _ := keys.FindByID(ctx, alice, created.ID)
	if _, err := keys.Update(ctx, bob, created.ID, repo.UpdateAPIKeyInput{
		Status: repo.KeyStatusEnabled,
	}); !errors.Is(err, repo.ErrKeyNotFound) {
		t.Errorf("foreign Update = %v, want ErrKeyNotFound", err)
	}
	after, _ := keys.FindByID(ctx, alice, created.ID)
	if after.Status != before.Status || after.RateLimitRPM == nil || *after.RateLimitRPM != 30 {
		t.Errorf("foreign Update modified the row: %+v", after)
	}

	// Revocation must be terminal.
	if _, err := keys.Revoke(ctx, alice, created.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := keys.Update(ctx, alice, created.ID, repo.UpdateAPIKeyInput{
		Status: repo.KeyStatusEnabled,
	}); !errors.Is(err, repo.ErrKeyNotFound) {
		t.Errorf("Update after revoke = %v, want ErrKeyNotFound (guard status <> 'revoked')", err)
	}
	revoked, err := keys.FindByID(ctx, alice, created.ID)
	if err != nil {
		t.Fatalf("FindByID(revoked): %v", err)
	}
	if revoked.Status != repo.KeyStatusRevoked {
		t.Errorf("status = %q, want revoked — the guard must not re-enable it", revoked.Status)
	}
}

// TestRevokeKeepsRowAndIsIdempotent pins the design 3.5 rule: 吊销 = status
// only, the row survives for usage attribution, and a repeated DELETE is a
// no-op instead of an error.
func TestRevokeKeepsRowAndIsIdempotent(t *testing.T) {
	pool := testPool(t)
	keys := repo.NewAPIKeyRepository(pool)
	ctx := context.Background()
	alice := seedKeyUser(t, pool, "rev-alice")
	bob := seedKeyUser(t, pool, "rev-bob")

	created, err := keys.Create(ctx, keyInput(alice, keyPlaintext))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	before := countKeys(t, pool)

	if _, err := keys.Revoke(ctx, bob, created.ID); !errors.Is(err, repo.ErrKeyNotFound) {
		t.Errorf("foreign Revoke = %v, want ErrKeyNotFound", err)
	}
	if row := findRaw(t, pool, created.ID); row.Status != repo.KeyStatusEnabled {
		t.Fatalf("status = %q after a foreign revoke, want enabled", row.Status)
	}

	revoked, err := keys.Revoke(ctx, alice, created.ID)
	if err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if revoked.Status != repo.KeyStatusRevoked {
		t.Errorf("status = %q, want revoked", revoked.Status)
	}
	if got := countKeys(t, pool); got != before {
		t.Errorf("row count = %d after revocation, want %d (rows are never deleted)", got, before)
	}
	// The revoked key stays visible to its owner's list for attribution.
	rows, total, err := keys.List(ctx, alice, 10, 0)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].Status != repo.KeyStatusRevoked {
		t.Errorf("list = %+v total %d, want the revoked row with total 1", rows, total)
	}

	// Second revoke: same target state, zero rows changed, no error.
	again, err := keys.Revoke(ctx, alice, created.ID)
	if err != nil {
		t.Errorf("second Revoke = %v, want idempotent success", err)
	}
	if again.Status != repo.KeyStatusRevoked {
		t.Errorf("status after second revoke = %q", again.Status)
	}
	if got := countKeys(t, pool); got != before {
		t.Errorf("row count = %d, want %d (idempotent)", got, before)
	}
}

func ptrStr(s string) *string        { return &s }
func ptrInt(v int) *int              { return &v }
func ptrFloat(v float64) *float64    { return &v }
func ptrTime(v time.Time) *time.Time { return &v }
