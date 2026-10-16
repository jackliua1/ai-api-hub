package apikey_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/apikey"
)

// --- fakes ---------------------------------------------------------------

// fakeStore is an in-memory apikey.KeyStore that mirrors the semantics the
// PostgreSQL repository enforces in SQL (internal/repo/apikey.go):
//
//   - every row access is scoped by user id — a row that belongs to another
//     user is indistinguishable from a missing row (repo.ErrKeyNotFound);
//   - Update carries the `AND status <> 'revoked'` guard of the UPDATE
//     statement, so revocation stays terminal even under a race;
//   - Revoke only flips the status; rows are never deleted (design 4.2).
type fakeStore struct {
	mu sync.Mutex

	rows   map[int64]repo.APIKey
	nextID int64

	createErr error
	listErr   error
	findErr   error
	updateErr error
	revokeErr error

	lastCreate     *repo.CreateAPIKeyInput
	lastUpdate     *repo.UpdateAPIKeyInput
	lastListUserID int64
	lastLimit      int
	lastOffset     int
	updateCalls    int
	findCalls      int
}

func newFakeStore() *fakeStore {
	return &fakeStore{rows: map[int64]repo.APIKey{}}
}

func (f *fakeStore) Create(_ context.Context, in repo.CreateAPIKeyInput) (repo.APIKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return repo.APIKey{}, f.createErr
	}
	f.lastCreate = &in
	f.nextID++
	row := repo.APIKey{
		ID:               f.nextID,
		UserID:           in.UserID,
		Name:             in.Name,
		KeyPrefix:        in.KeyPrefix,
		KeyHash:          in.KeyHash,
		Status:           repo.KeyStatusEnabled,
		ConcurrencyLimit: in.ConcurrencyLimit,
		RateLimitRPM:     in.RateLimitRPM,
		DailySpendLimit:  in.DailySpendLimit,
		AllowedModels:    in.AllowedModels,
		IPWhitelist:      in.IPWhitelist,
		ExpiresAt:        in.ExpiresAt,
		CreatedAt:        time.Now().UTC(),
	}
	f.rows[row.ID] = row
	return row, nil
}

func (f *fakeStore) List(_ context.Context, userID int64, limit, offset int) ([]repo.APIKey, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, 0, f.listErr
	}
	f.lastListUserID, f.lastLimit, f.lastOffset = userID, limit, offset

	var own []repo.APIKey
	for _, row := range f.rows {
		if row.UserID == userID {
			own = append(own, row)
		}
	}
	// ORDER BY id DESC (newest first) of the repository.
	sort.Slice(own, func(i, j int) bool { return own[i].ID > own[j].ID })

	total := len(own)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := own[offset:end]
	if page == nil {
		page = []repo.APIKey{} // `items` must serialize as [], never null
	}
	return page, total, nil
}

func (f *fakeStore) FindByID(_ context.Context, userID, id int64) (repo.APIKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.findCalls++
	if f.findErr != nil {
		return repo.APIKey{}, f.findErr
	}
	row, ok := f.rows[id]
	if !ok || row.UserID != userID {
		return repo.APIKey{}, repo.ErrKeyNotFound
	}
	return row, nil
}

func (f *fakeStore) Update(_ context.Context, userID, id int64, in repo.UpdateAPIKeyInput) (repo.APIKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateCalls++
	if f.updateErr != nil {
		return repo.APIKey{}, f.updateErr
	}
	row, ok := f.rows[id]
	if !ok || row.UserID != userID || row.Status == repo.KeyStatusRevoked {
		// Mirrors `WHERE id = $1 AND user_id = $2 AND status <> 'revoked'`.
		return repo.APIKey{}, repo.ErrKeyNotFound
	}
	f.lastUpdate = &in
	row.Name = in.Name
	row.Status = in.Status
	row.ConcurrencyLimit = in.ConcurrencyLimit
	row.RateLimitRPM = in.RateLimitRPM
	row.DailySpendLimit = in.DailySpendLimit
	row.AllowedModels = in.AllowedModels
	row.IPWhitelist = in.IPWhitelist
	row.ExpiresAt = in.ExpiresAt
	f.rows[id] = row
	return row, nil
}

func (f *fakeStore) Revoke(_ context.Context, userID, id int64) (repo.APIKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revokeErr != nil {
		return repo.APIKey{}, f.revokeErr
	}
	row, ok := f.rows[id]
	if !ok || row.UserID != userID {
		return repo.APIKey{}, repo.ErrKeyNotFound
	}
	row.Status = repo.KeyStatusRevoked
	f.rows[id] = row
	return row, nil
}

// failingReader denies entropy so the crypto/rand failure path can be tested.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("random source unavailable")
}

// --- helpers ---------------------------------------------------------------

func newService(store apikey.KeyStore) *apikey.Service {
	return apikey.New(store, nil)
}

func ptr[T any](v T) *T { return &v }

func wantCode(t *testing.T, err error, code int) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want code %d", code)
	}
	if !apperr.HasCode(err, code) {
		t.Fatalf("error = %v, want code %d", err, code)
	}
}

// issued is the shortest path to a stored key: issue one key for userID.
func issued(t *testing.T, svc *apikey.Service, store *fakeStore, userID int64, in apikey.IssueInput) string {
	t.Helper()
	_, plaintext, err := svc.Issue(context.Background(), userID, in)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if store.lastCreate == nil {
		t.Fatal("store.Create not called")
	}
	return plaintext
}

// design56KeySet is the exact shared field set of design section 5.6 for the
// API Key entity. Anything outside it — plaintext, key_hash, user_id — is a
// contract violation and a potential leak.
var design56KeySet = []string{
	"id", "name", "key_prefix", "status", "rate_limit_rpm",
	"concurrency_limit", "daily_spend_limit", "allowed_models",
	"ip_whitelist", "expires_at", "last_used_at", "created_at",
}

func jsonKeys(t *testing.T, v any) []string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// --- issue: key generation (design section 3.5) ------------------------------

func TestIssueGeneratesSkKeyWith48RandomHexChars(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)

	key, plaintext, err := svc.Issue(context.Background(), 7, apikey.IssueInput{Name: ptr("prod")})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if !regexp.MustCompile(`^sk-[0-9a-f]{48}$`).MatchString(plaintext) {
		t.Fatalf("plaintext = %q, want sk- + 48 random hex chars (crypto/rand, design 3.5)", plaintext)
	}
	if len(plaintext) != len(apikey.KeyPrefix)+apikey.KeyRandomHexLen {
		t.Errorf("len(plaintext) = %d, want %d", len(plaintext), len(apikey.KeyPrefix)+apikey.KeyRandomHexLen)
	}
	if key.KeyPrefix != plaintext[:apikey.KeyDisplayPrefixLen] {
		t.Errorf("key_prefix = %q, want display prefix %q of the plaintext", key.KeyPrefix, plaintext[:apikey.KeyDisplayPrefixLen])
	}
	if !strings.HasPrefix(key.KeyPrefix, "sk-") {
		t.Errorf("key_prefix = %q, want sk- prefix", key.KeyPrefix)
	}
	if len(key.KeyPrefix) > 12 {
		t.Errorf("key_prefix = %q (%d chars), must fit api_keys.key_prefix varchar(12)", key.KeyPrefix, len(key.KeyPrefix))
	}
	if key.Status != repo.KeyStatusEnabled {
		t.Errorf("status = %q, want enabled on issuance", key.Status)
	}
	if key.ID == 0 || key.CreatedAt.IsZero() {
		t.Errorf("key = %+v, want an id and created_at from the store", key)
	}
	if key.Name == nil || *key.Name != "prod" {
		t.Errorf("name = %v, want prod", key.Name)
	}

	// Only the SHA-256 hash and the display prefix reach storage.
	sum := sha256.Sum256([]byte(plaintext))
	wantHash := hex.EncodeToString(sum[:])
	stored := store.rows[key.ID]
	if stored.KeyHash != wantHash {
		t.Errorf("stored hash = %q, want SHA-256 hex %q", stored.KeyHash, wantHash)
	}
	if stored.KeyPrefix != plaintext[:apikey.KeyDisplayPrefixLen] {
		t.Errorf("stored prefix = %q, want %q", stored.KeyPrefix, plaintext[:apikey.KeyDisplayPrefixLen])
	}
	if stored.KeyHash == plaintext || strings.Contains(stored.KeyHash, plaintext) {
		t.Error("plaintext leaked into the stored hash")
	}
	if strings.Contains(stored.KeyPrefix, plaintext[len(apikey.KeyPrefix)+6:]) {
		t.Error("secret part of the plaintext beyond the display prefix was stored")
	}
}

// TestIssueFormatIsDeterministic pins the wire format of design section 3.5:
// sk- + hex(24 bytes from the random source) = 51 characters.
func TestIssueFormatIsDeterministic(t *testing.T) {
	secret := make([]byte, apikey.KeyRandomHexLen/2)
	for i := range secret {
		secret[i] = byte(i)
	}
	store := newFakeStore()
	svc := apikey.New(store, &apikey.Config{Rand: bytes.NewReader(secret)})

	key, plaintext, err := svc.Issue(context.Background(), 7, apikey.IssueInput{})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	want := "sk-" + hex.EncodeToString(secret)
	if plaintext != want {
		t.Errorf("plaintext = %q, want %q (sk- + 48 hex chars of the random source)", plaintext, want)
	}
	if key.KeyPrefix != want[:apikey.KeyDisplayPrefixLen] {
		t.Errorf("key_prefix = %q, want %q", key.KeyPrefix, want[:apikey.KeyDisplayPrefixLen])
	}
	sum := sha256.Sum256([]byte(plaintext))
	if store.rows[key.ID].KeyHash != hex.EncodeToString(sum[:]) {
		t.Errorf("stored hash = %q, want SHA-256 of the plaintext", store.rows[key.ID].KeyHash)
	}
}

func TestIssueGeneratesUniqueKeys(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)

	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		_, plaintext, err := svc.Issue(context.Background(), 7, apikey.IssueInput{})
		if err != nil {
			t.Fatalf("Issue #%d: %v", i, err)
		}
		if seen[plaintext] {
			t.Fatalf("plaintext repeated after %d issuances", i)
		}
		seen[plaintext] = true
	}
}

func TestIssueRandFailureIsInternalAndWritesNothing(t *testing.T) {
	store := newFakeStore()
	svc := apikey.New(store, &apikey.Config{Rand: failingReader{}})

	_, _, err := svc.Issue(context.Background(), 7, apikey.IssueInput{})
	wantCode(t, err, apperr.CodeInternal)
	if apperr.From(err).Message != apperr.MessageInternal {
		t.Errorf("message = %q, want the generic internal message", apperr.From(err).Message)
	}
	if store.lastCreate != nil || len(store.rows) != 0 {
		t.Error("store.Create called although no key could be generated")
	}
}

// --- issue: one-time plaintext (design sections 3.5 and 5.6) ----------------

// TestPlaintextIsReturnedOnlyAtIssuance proves the core invariant: the
// plaintext exists only in Issue's second return value. The persisted row and
// every value a later read hands back are structurally incapable of carrying
// it — no field of the client-facing view holds a credential.
func TestPlaintextIsReturnedOnlyAtIssuance(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)

	key, plaintext, err := svc.Issue(context.Background(), 7, apikey.IssueInput{Name: ptr("prod")})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	// The view handed to clients serializes without any credential material.
	viewJSON, err := json.Marshal(key)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	if strings.Contains(string(viewJSON), plaintext) {
		t.Error("issue response view contains the plaintext key")
	}

	page, err := svc.List(context.Background(), 7, 1, 20)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	pageJSON, err := json.Marshal(page)
	if err != nil {
		t.Fatalf("marshal page: %v", err)
	}
	if strings.Contains(string(pageJSON), plaintext) {
		t.Error("list response contains the plaintext key")
	}
	if strings.Contains(string(pageJSON), "key_hash") {
		t.Error("list response exposes key_hash")
	}
	if strings.Contains(string(pageJSON), `"key":`) {
		t.Error("list response carries a plaintext `key` field")
	}

	// Update and Revoke return no credential either — they cannot: their
	// signatures end in `error`. Exercise them to show the flow completes
	// without ever producing the plaintext again.
	if err := svc.Update(context.Background(), 7, key.ID, apikey.UpdateInput{Status: ptr("disabled")}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if err := svc.Revoke(context.Background(), 7, key.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
}

// TestAPIKeyViewMatchesDesign56Contract pins the shared field set of design
// section 5.6 byte for byte: no plaintext, no key_hash, no user_id may ever
// be added to the user-side key DTO by accident.
func TestAPIKeyViewMatchesDesign56Contract(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)

	in := apikey.IssueInput{
		Name:             ptr("prod"),
		ConcurrencyLimit: ptr(5),
		RateLimitRPM:     ptr(60),
		DailySpendLimit:  ptr(12.5),
		AllowedModels:    []string{"deepseek-chat"},
		IPWhitelist:      []string{"10.0.0.0/8"},
		ExpiresAt:        ptr(time.Now().UTC().Add(24 * time.Hour)),
	}
	key, _, err := svc.Issue(context.Background(), 7, in)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	want := append([]string{}, design56KeySet...)
	sort.Strings(want)
	got := jsonKeys(t, key)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("view JSON keys = %v, want exactly the design 5.6 set %v", got, want)
	}
}

// --- issue: validation -------------------------------------------------------

func TestIssueValidatesInputBeforeStoring(t *testing.T) {
	tests := []struct {
		name   string
		code   int
		mutate func(*apikey.IssueInput)
	}{
		{"name longer than varchar(64)", apperr.CodeMissingParam, func(in *apikey.IssueInput) {
			in.Name = ptr(strings.Repeat("n", repo.KeyNameColumnLimit+1))
		}},
		{"concurrency zero", apperr.CodeMissingParam, func(in *apikey.IssueInput) { in.ConcurrencyLimit = ptr(0) }},
		{"concurrency negative", apperr.CodeMissingParam, func(in *apikey.IssueInput) { in.ConcurrencyLimit = ptr(-1) }},
		{"rpm zero", apperr.CodeMissingParam, func(in *apikey.IssueInput) { in.RateLimitRPM = ptr(0) }},
		{"rpm negative", apperr.CodeMissingParam, func(in *apikey.IssueInput) { in.RateLimitRPM = ptr(-5) }},
		{"daily spend negative", apperr.CodeInvalidAmount, func(in *apikey.IssueInput) { in.DailySpendLimit = ptr(-0.001) }},
		{"empty model entry", apperr.CodeMissingParam, func(in *apikey.IssueInput) {
			in.AllowedModels = []string{"deepseek-chat", ""}
		}},
		{"blank model entry", apperr.CodeMissingParam, func(in *apikey.IssueInput) {
			in.AllowedModels = []string{"  "}
		}},
		{"overlong model entry", apperr.CodeMissingParam, func(in *apikey.IssueInput) {
			in.AllowedModels = []string{strings.Repeat("m", 256)}
		}},
		{"ip whitelist entry is not an IP or CIDR", apperr.CodeMissingParam, func(in *apikey.IssueInput) {
			in.IPWhitelist = []string{"not-an-ip"}
		}},
		{"ip whitelist entry with invalid prefix length", apperr.CodeMissingParam, func(in *apikey.IssueInput) {
			in.IPWhitelist = []string{"10.0.0.0/33"}
		}},
		{"expiry in the past", apperr.CodeMissingParam, func(in *apikey.IssueInput) {
			in.ExpiresAt = ptr(time.Now().UTC().Add(-time.Hour))
		}},
		{"expiry already reached", apperr.CodeMissingParam, func(in *apikey.IssueInput) {
			in.ExpiresAt = ptr(time.Now().UTC().Add(-time.Second))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newFakeStore()
			svc := newService(store)

			in := apikey.IssueInput{}
			tt.mutate(&in)
			_, _, err := svc.Issue(context.Background(), 7, in)
			wantCode(t, err, tt.code)
			if store.lastCreate != nil {
				t.Error("store.Create called with an invalid input")
			}
		})
	}
}

func TestIssueAcceptsValidLimitsAndNormalizesEmpty(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)

	in := apikey.IssueInput{
		Name:             ptr("  prod  "),
		ConcurrencyLimit: ptr(5),
		RateLimitRPM:     ptr(60),
		DailySpendLimit:  ptr(12.5),
		AllowedModels:    []string{"deepseek-chat", "gpt-4o-mini"},
		IPWhitelist:      []string{"10.0.0.0/8", "203.0.113.9", "2001:db8::/32"},
		ExpiresAt:        ptr(time.Now().UTC().Add(24 * time.Hour)),
	}
	key, _, err := svc.Issue(context.Background(), 7, in)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if key.Name == nil || *key.Name != "prod" {
		t.Errorf("name = %v, want trimmed prod", key.Name)
	}

	got := store.lastCreate
	if got.ConcurrencyLimit == nil || *got.ConcurrencyLimit != 5 ||
		got.RateLimitRPM == nil || *got.RateLimitRPM != 60 ||
		got.DailySpendLimit == nil || *got.DailySpendLimit != 12.5 {
		t.Errorf("limits stored as %+v, want the submitted values", got)
	}
	if len(got.AllowedModels) != 2 || got.AllowedModels[0] != "deepseek-chat" {
		t.Errorf("allowed_models = %v, want the submitted list", got.AllowedModels)
	}
	if len(got.IPWhitelist) != 3 {
		t.Errorf("ip_whitelist = %v, want 3 entries", got.IPWhitelist)
	}

	// An empty name and empty lists normalize to NULL: no label, and NULL
	// means "defaults apply" (design 4.2: NULL = all models / unlimited).
	store2 := newFakeStore()
	svc2 := newService(store2)
	if _, _, err := svc2.Issue(context.Background(), 7, apikey.IssueInput{
		Name:          ptr("   "),
		AllowedModels: []string{},
		IPWhitelist:   []string{},
	}); err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if store2.lastCreate.Name != nil {
		t.Errorf("name = %v, want nil (blank name stores NULL)", store2.lastCreate.Name)
	}
	if store2.lastCreate.AllowedModels != nil || store2.lastCreate.IPWhitelist != nil {
		t.Errorf("empty lists stored as %v/%v, want nil (NULL = defaults, design 4.2)",
			store2.lastCreate.AllowedModels, store2.lastCreate.IPWhitelist)
	}
}

func TestIssueRejectsUnauthenticatedCaller(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)

	_, _, err := svc.Issue(context.Background(), 0, apikey.IssueInput{})
	wantCode(t, err, apperr.CodeUnauthorized)
	if store.lastCreate != nil {
		t.Error("store.Create called without an authenticated user")
	}
}

func TestIssueMapsStoreErrors(t *testing.T) {
	t.Run("hash collision is internal", func(t *testing.T) {
		store := newFakeStore()
		store.createErr = repo.ErrKeyHashTaken
		svc := newService(store)

		_, _, err := svc.Issue(context.Background(), 7, apikey.IssueInput{})
		wantCode(t, err, apperr.CodeInternal)
		if apperr.From(err).Message != apperr.MessageInternal {
			t.Errorf("message = %q, want the generic internal message", apperr.From(err).Message)
		}
	})

	t.Run("driver error is internal", func(t *testing.T) {
		store := newFakeStore()
		store.createErr = errors.New("connection reset by peer")
		svc := newService(store)

		_, _, err := svc.Issue(context.Background(), 7, apikey.IssueInput{})
		wantCode(t, err, apperr.CodeInternal)
		if apperr.From(err).Message != apperr.MessageInternal {
			t.Errorf("message = %q, must never expose driver detail", apperr.From(err).Message)
		}
	})
}

// --- list (design sections 5.0 and 5.6) ---------------------------------------

func TestListPaginatesNewestFirstWithTotals(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)

	for i := 0; i < 5; i++ {
		issued(t, svc, store, 7, apikey.IssueInput{Name: ptr(fmt.Sprintf("key-%d", i))})
	}

	first, err := svc.List(context.Background(), 7, 1, 2)
	if err != nil {
		t.Fatalf("List(page 1): %v", err)
	}
	if first.Total != 5 || first.Page != 1 || first.PageSize != 2 {
		t.Errorf("page = %+v, want total=5 page=1 page_size=2", first)
	}
	if len(first.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(first.Items))
	}
	if first.Items[0].ID <= first.Items[1].ID {
		t.Errorf("ids %d, %d, want newest first (ORDER BY id DESC)", first.Items[0].ID, first.Items[1].ID)
	}
	if store.lastLimit != 2 || store.lastOffset != 0 {
		t.Errorf("store saw limit=%d offset=%d, want 2/0", store.lastLimit, store.lastOffset)
	}

	last, err := svc.List(context.Background(), 7, 3, 2)
	if err != nil {
		t.Fatalf("List(page 3): %v", err)
	}
	if len(last.Items) != 1 || last.Total != 5 {
		t.Errorf("page 3 = %d items total %d, want 1 item total 5", len(last.Items), last.Total)
	}
	if store.lastOffset != 4 {
		t.Errorf("offset = %d, want (page-1)*page_size = 4", store.lastOffset)
	}

	empty, err := svc.List(context.Background(), 7, 4, 2)
	if err != nil {
		t.Fatalf("List(page 4): %v", err)
	}
	if len(empty.Items) != 0 {
		t.Errorf("items = %d, want 0 beyond the last page", len(empty.Items))
	}
	raw, _ := json.Marshal(empty)
	if !strings.Contains(string(raw), `"items":[]`) {
		t.Errorf("page %s, want items serialized as [] (never null)", raw)
	}
}

func TestListIsScopedToTheCaller(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)

	for i := 0; i < 3; i++ {
		issued(t, svc, store, 7, apikey.IssueInput{})
	}
	for i := 0; i < 2; i++ {
		issued(t, svc, store, 8, apikey.IssueInput{})
	}

	mine, err := svc.List(context.Background(), 8, 1, 100)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if mine.Total != 2 || len(mine.Items) != 2 {
		t.Errorf("total=%d items=%d, want 2/2 (only the caller's own keys)", mine.Total, len(mine.Items))
	}
	if store.lastListUserID != 8 {
		t.Errorf("store queried for user %d, want 8 (ownership predicate)", store.lastListUserID)
	}

	other, err := svc.List(context.Background(), 9, 1, 100)
	if err != nil {
		t.Fatalf("List(user 9): %v", err)
	}
	if other.Total != 0 || len(other.Items) != 0 {
		t.Errorf("user 9 sees %d items, want 0", len(other.Items))
	}
}

func TestListValidatesPagination(t *testing.T) {
	tests := []struct {
		name     string
		page     int
		pageSize int
	}{
		{"page zero", 0, 20},
		{"page negative", -1, 20},
		{"page size zero", 1, 0},
		{"page size negative", 1, -10},
		{"page size above the design 5.0 cap of 100", 1, 101},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newFakeStore()
			svc := newService(store)
			_, err := svc.List(context.Background(), 7, tt.page, tt.pageSize)
			wantCode(t, err, apperr.CodeMissingParam)
			if store.lastListUserID != 0 {
				t.Error("store.List called with an out-of-range page request")
			}
		})
	}

	// The documented bounds themselves are accepted.
	store := newFakeStore()
	svc := newService(store)
	if _, err := svc.List(context.Background(), 7, 1, 100); err != nil {
		t.Errorf("page_size=100 (the cap) rejected: %v", err)
	}
	if _, err := svc.List(context.Background(), 7, 1, apikey.DefaultPageSize); err != nil {
		t.Errorf("default page_size=%d rejected: %v", apikey.DefaultPageSize, err)
	}
	if _, err := svc.List(context.Background(), 0, 1, 20); !apperr.HasCode(err, apperr.CodeUnauthorized) {
		t.Errorf("List without an authenticated user = %v, want 40100", err)
	}
}

func TestListStoreErrorIsInternal(t *testing.T) {
	store := newFakeStore()
	store.listErr = errors.New("database is gone")
	svc := newService(store)

	_, err := svc.List(context.Background(), 7, 1, 20)
	wantCode(t, err, apperr.CodeInternal)
	if apperr.From(err).Message != apperr.MessageInternal {
		t.Errorf("message = %q, want the generic internal message", apperr.From(err).Message)
	}
}

// --- update (design section 5.2: 改名、启停、调各项限制) ------------------------

func TestUpdateValidatesInputAndOwnershipFirst(t *testing.T) {
	tests := []struct {
		name   string
		code   int
		mutate func(*apikey.UpdateInput)
	}{
		{"missing status", apperr.CodeMissingParam, func(in *apikey.UpdateInput) { in.Name = ptr("x") }},
		{"unknown status", apperr.CodeMissingParam, func(in *apikey.UpdateInput) { in.Status = ptr("revoked") }},
		{"empty status", apperr.CodeMissingParam, func(in *apikey.UpdateInput) { in.Status = ptr("  ") }},
		{"name longer than varchar(64)", apperr.CodeMissingParam, func(in *apikey.UpdateInput) {
			in.Status = ptr(repo.KeyStatusEnabled)
			in.Name = ptr(strings.Repeat("n", repo.KeyNameColumnLimit+1))
		}},
		{"concurrency zero", apperr.CodeMissingParam, func(in *apikey.UpdateInput) {
			in.Status = ptr(repo.KeyStatusEnabled)
			in.ConcurrencyLimit = ptr(0)
		}},
		{"rpm negative", apperr.CodeMissingParam, func(in *apikey.UpdateInput) {
			in.Status = ptr(repo.KeyStatusEnabled)
			in.RateLimitRPM = ptr(-1)
		}},
		{"daily spend negative", apperr.CodeInvalidAmount, func(in *apikey.UpdateInput) {
			in.Status = ptr(repo.KeyStatusEnabled)
			in.DailySpendLimit = ptr(-1.0)
		}},
		{"empty model entry", apperr.CodeMissingParam, func(in *apikey.UpdateInput) {
			in.Status = ptr(repo.KeyStatusEnabled)
			in.AllowedModels = []string{""}
		}},
		{"ip whitelist entry is not an IP or CIDR", apperr.CodeMissingParam, func(in *apikey.UpdateInput) {
			in.Status = ptr(repo.KeyStatusEnabled)
			in.IPWhitelist = []string{"1.2.3.4/99"}
		}},
		{"expiry in the past", apperr.CodeMissingParam, func(in *apikey.UpdateInput) {
			in.Status = ptr(repo.KeyStatusEnabled)
			in.ExpiresAt = ptr(time.Now().UTC().Add(-time.Minute))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newFakeStore()
			svc := newService(store)
			issued(t, svc, store, 7, apikey.IssueInput{Name: ptr("prod")})

			in := apikey.UpdateInput{}
			tt.mutate(&in)
			err := svc.Update(context.Background(), 7, 1, in)
			wantCode(t, err, tt.code)
			if store.updateCalls != 0 {
				t.Error("store.Update called with an invalid input")
			}
		})
	}

	t.Run("key of another user", func(t *testing.T) {
		store := newFakeStore()
		svc := newService(store)
		issued(t, svc, store, 7, apikey.IssueInput{})

		err := svc.Update(context.Background(), 8, 1, apikey.UpdateInput{Status: ptr(repo.KeyStatusEnabled)})
		wantCode(t, err, apperr.CodeKeyNotFound)
		if store.updateCalls != 0 {
			t.Error("store.Update called for a key owned by another user")
		}
	})

	t.Run("missing key", func(t *testing.T) {
		store := newFakeStore()
		svc := newService(store)
		err := svc.Update(context.Background(), 7, 404, apikey.UpdateInput{Status: ptr(repo.KeyStatusEnabled)})
		wantCode(t, err, apperr.CodeKeyNotFound)
	})

	t.Run("unauthenticated caller", func(t *testing.T) {
		store := newFakeStore()
		svc := newService(store)
		err := svc.Update(context.Background(), 0, 1, apikey.UpdateInput{Status: ptr(repo.KeyStatusEnabled)})
		wantCode(t, err, apperr.CodeUnauthorized)
	})
}

func TestUpdateReplacesEveryMutableColumn(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)
	key, _, err := svc.Issue(context.Background(), 7, apikey.IssueInput{
		Name:             ptr("prod"),
		ConcurrencyLimit: ptr(5),
		AllowedModels:    []string{"deepseek-chat"},
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	in := apikey.UpdateInput{
		Status:          ptr(repo.KeyStatusDisabled),
		DailySpendLimit: ptr(3.25),
		RateLimitRPM:    ptr(30),
		IPWhitelist:     []string{"192.0.2.1"},
	}
	hashBefore, prefixBefore := store.rows[key.ID].KeyHash, store.rows[key.ID].KeyPrefix
	if err := svc.Update(context.Background(), 7, key.ID, in); err != nil {
		t.Fatalf("Update: %v", err)
	}

	stored := store.rows[key.ID]
	if stored.Status != repo.KeyStatusDisabled {
		t.Errorf("status = %q, want disabled", stored.Status)
	}
	if stored.Name != nil {
		t.Errorf("name = %v, want nil (PUT replaces: omitted fields are cleared)", stored.Name)
	}
	if stored.ConcurrencyLimit != nil || stored.AllowedModels != nil {
		t.Errorf("limits = %v/%v, want nil (cleared back to the global defaults, design 4.2)",
			stored.ConcurrencyLimit, stored.AllowedModels)
	}
	if stored.DailySpendLimit == nil || *stored.DailySpendLimit != 3.25 {
		t.Errorf("daily_spend_limit = %v, want 3.25", stored.DailySpendLimit)
	}
	if stored.RateLimitRPM == nil || *stored.RateLimitRPM != 30 {
		t.Errorf("rate_limit_rpm = %v, want 30", stored.RateLimitRPM)
	}
	if len(stored.IPWhitelist) != 1 || stored.IPWhitelist[0] != "192.0.2.1" {
		t.Errorf("ip_whitelist = %v, want [192.0.2.1]", stored.IPWhitelist)
	}
	if stored.KeyHash != hashBefore || stored.KeyPrefix != prefixBefore {
		t.Error("update changed the credential hash or prefix — only mutable columns may be written")
	}
}

func TestUpdateRejectsRevokedKey(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)
	key, _, err := svc.Issue(context.Background(), 7, apikey.IssueInput{})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if err := svc.Revoke(context.Background(), 7, key.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	err = svc.Update(context.Background(), 7, key.ID, apikey.UpdateInput{Status: ptr(repo.KeyStatusEnabled)})
	wantCode(t, err, apperr.CodeConflict)
	if store.updateCalls != 0 {
		t.Error("store.Update called although the key is revoked (revocation must stay terminal)")
	}
	// The row itself must still exist with status=revoked (design 4.2).
	if row := store.rows[key.ID]; row.Status != repo.KeyStatusRevoked {
		t.Errorf("status = %q, want revoked to survive", row.Status)
	}
}

// TestUpdateMapsConcurrentRevocation covers the SQL guard: if the key is
// revoked between the service's read and its guarded UPDATE, the zero-row
// UPDATE must surface as a state conflict, not as "not found".
func TestUpdateMapsConcurrentRevocation(t *testing.T) {
	store := newFakeStore()
	store.updateErr = repo.ErrKeyNotFound
	svc := newService(store)
	key, _, err := svc.Issue(context.Background(), 7, apikey.IssueInput{})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	err = svc.Update(context.Background(), 7, key.ID, apikey.UpdateInput{Status: ptr(repo.KeyStatusDisabled)})
	wantCode(t, err, apperr.CodeConflict)
}

func TestUpdateMapsDriverErrorToInternal(t *testing.T) {
	store := newFakeStore()
	store.updateErr = errors.New("deadlock detected")
	svc := newService(store)
	key, _, err := svc.Issue(context.Background(), 7, apikey.IssueInput{})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	err = svc.Update(context.Background(), 7, key.ID, apikey.UpdateInput{Status: ptr(repo.KeyStatusDisabled)})
	wantCode(t, err, apperr.CodeInternal)
	if apperr.From(err).Message != apperr.MessageInternal {
		t.Errorf("message = %q, want the generic internal message", apperr.From(err).Message)
	}
}

// --- revoke (design sections 3.5 and 4.2: 行保留，永不删除) --------------------

func TestRevokeKeepsRowAndListsItAsRevoked(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)
	key, plaintext, err := svc.Issue(context.Background(), 7, apikey.IssueInput{Name: ptr("prod")})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if len(store.rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(store.rows))
	}

	if err := svc.Revoke(context.Background(), 7, key.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if len(store.rows) != 1 {
		t.Errorf("rows = %d after revocation, want the row kept for usage attribution (design 4.2)", len(store.rows))
	}
	if row := store.rows[key.ID]; row.Status != repo.KeyStatusRevoked {
		t.Errorf("status = %q, want revoked (never a DELETE)", row.Status)
	}

	page, err := svc.List(context.Background(), 7, 1, 20)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].Status != repo.KeyStatusRevoked {
		t.Fatalf("list = %+v, want the revoked key still listed with status revoked", page.Items)
	}
	// Revocation must not resurrect the credential in any response.
	raw, _ := json.Marshal(page)
	if strings.Contains(string(raw), plaintext) {
		t.Error("list response leaked the plaintext after revocation")
	}

	// Revoking twice is idempotent: the row is already in the target state.
	if err := svc.Revoke(context.Background(), 7, key.ID); err != nil {
		t.Errorf("second Revoke = %v, want idempotent success", err)
	}
	if store.rows[key.ID].Status != repo.KeyStatusRevoked {
		t.Error("second Revoke changed the row state")
	}
}

func TestRevokeEnforcesOwnership(t *testing.T) {
	store := newFakeStore()
	svc := newService(store)
	key, _, err := svc.Issue(context.Background(), 7, apikey.IssueInput{})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	if err := svc.Revoke(context.Background(), 8, key.ID); !apperr.HasCode(err, apperr.CodeKeyNotFound) {
		t.Errorf("foreign Revoke = %v, want 40401 (ownership predicate)", err)
	}
	if store.rows[key.ID].Status != repo.KeyStatusEnabled {
		t.Error("foreign revoke modified the row")
	}
	if err := svc.Revoke(context.Background(), 7, 9999); !apperr.HasCode(err, apperr.CodeKeyNotFound) {
		t.Errorf("missing key Revoke = %v, want 40401", err)
	}
	if err := svc.Revoke(context.Background(), 0, key.ID); !apperr.HasCode(err, apperr.CodeUnauthorized) {
		t.Errorf("unauthenticated Revoke = %v, want 40100", err)
	}
}

func TestRevokeMapsDriverErrorToInternal(t *testing.T) {
	store := newFakeStore()
	store.revokeErr = errors.New("connection lost")
	svc := newService(store)

	err := svc.Revoke(context.Background(), 7, 1)
	wantCode(t, err, apperr.CodeInternal)
	if apperr.From(err).Message != apperr.MessageInternal {
		t.Errorf("message = %q, want the generic internal message", apperr.From(err).Message)
	}
}
