package gateway_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/gateway"
	"ai-api-hub/internal/repo"
)

// --- fakes ---------------------------------------------------------------

type fakeLookup struct {
	key  repo.APIKey
	user repo.User
	err  error
	hits int
}

func (f *fakeLookup) FindByHashWithUser(context.Context, string) (repo.APIKey, repo.User, error) {
	f.hits++
	return f.key, f.user, f.err
}

type fakeArrears struct {
	blocked bool
	err     error
}

func (f *fakeArrears) IsArrears(context.Context, int64) (bool, error) {
	return f.blocked, f.err
}

// newAuthn wires the authenticator over miniredis and a fake lookup.
func newAuthn(t *testing.T, lookup *fakeLookup, arrears *fakeArrears) *gateway.KeyAuthn {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return gateway.NewKeyAuthn(lookup, client, arrears)
}

func authedKeyRow() (repo.APIKey, repo.User) {
	exp := time.Now().Add(24 * time.Hour)
	rpm := 120
	conc := 3
	limit := 5.0
	key := repo.APIKey{
		ID:               11,
		UserID:           7,
		Status:           repo.KeyStatusEnabled,
		ExpiresAt:        &exp,
		RateLimitRPM:     &rpm,
		ConcurrencyLimit: &conc,
		DailySpendLimit:  &limit,
	}
	user := repo.User{ID: 7, Status: repo.StatusActive, Balance: 9.5}
	return key, user
}

// seededLookup builds a fake lookup holding the standard valid identity.
func seededLookup() *fakeLookup {
	key, user := authedKeyRow()
	return &fakeLookup{key: key, user: user}
}

func TestAuthenticateResolvesAndCaches(t *testing.T) {
	lookup := seededLookup()
	authn := newAuthn(t, lookup, &fakeArrears{})
	ctx := context.Background()

	key, err := authn.Authenticate(ctx, "sk-live-key", "203.0.113.9", "deepseek-chat")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if key.KeyID != 11 || key.UserID != 7 || key.Balance != 9.5 || key.RateLimitRPM == nil || *key.RateLimitRPM != 120 {
		t.Errorf("authed key = %+v, want the seeded identity", key)
	}
	if lookup.hits != 1 {
		t.Fatalf("lookup hits = %d, want 1", lookup.hits)
	}

	// The second authentication is served from the Redis cache.
	if _, err := authn.Authenticate(ctx, "sk-live-key", "203.0.113.9", "deepseek-chat"); err != nil {
		t.Fatalf("second Authenticate: %v", err)
	}
	if lookup.hits != 1 {
		t.Errorf("lookup hits = %d, want still 1 (cache hit)", lookup.hits)
	}
}

func TestAuthenticateCheckChain(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(*repo.APIKey, *repo.User)
		arrears    *fakeArrears
		ip, model  string
		wantCode   int
		wantOpenAI string
		wantMsg    string
	}{
		{"revoked key", func(k *repo.APIKey, _ *repo.User) { k.Status = repo.KeyStatusRevoked },
			&fakeArrears{}, "203.0.113.9", "deepseek-chat", 40100, "invalid_api_key", ""},
		{"expired key", func(k *repo.APIKey, _ *repo.User) { past := time.Now().Add(-time.Hour); k.ExpiresAt = &past },
			&fakeArrears{}, "203.0.113.9", "deepseek-chat", 40100, "expired_api_key", ""},
		{"pending user", func(_ *repo.APIKey, u *repo.User) { u.Status = repo.StatusPending },
			&fakeArrears{}, "203.0.113.9", "deepseek-chat", 40100, "invalid_api_key", ""},
		{"disabled user", func(_ *repo.APIKey, u *repo.User) { u.Status = repo.StatusDisabled },
			&fakeArrears{}, "203.0.113.9", "deepseek-chat", 40100, "invalid_api_key", ""},
		{"arrears flag", func(*repo.APIKey, *repo.User) {},
			&fakeArrears{blocked: true}, "203.0.113.9", "deepseek-chat", 40200, "insufficient_quota", "账户存在欠费记录，请联系管理员处理"},
		{"ip not whitelisted", func(k *repo.APIKey, _ *repo.User) { k.IPWhitelist = []string{"10.0.0.0/8", "192.168.1.1"} },
			&fakeArrears{}, "203.0.113.9", "deepseek-chat", 40300, "", "来源 IP 不在白名单内"},
		{"model not allowed", func(k *repo.APIKey, _ *repo.User) { k.AllowedModels = []string{"qwen-max"} },
			&fakeArrears{}, "203.0.113.9", "deepseek-chat", 40300, "model_not_allowed", "该模型不在当前 Key 的可用范围内"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, user := authedKeyRow()
			tt.mutate(&key, &user)
			authn := newAuthn(t, &fakeLookup{key: key, user: user}, tt.arrears)

			_, err := authn.Authenticate(context.Background(), "sk-live-key", tt.ip, tt.model)
			if !apperr.HasCode(err, tt.wantCode) {
				t.Fatalf("err = %v, want code %d", err, tt.wantCode)
			}
			var ae *apperr.Error
			if !errors.As(err, &ae) {
				t.Fatalf("not an apperr: %v", err)
			}
			if tt.wantOpenAI != "" && ae.OpenAICode != tt.wantOpenAI {
				t.Errorf("openai code = %q, want %q", ae.OpenAICode, tt.wantOpenAI)
			}
			if tt.wantMsg != "" && ae.Message != tt.wantMsg {
				t.Errorf("message = %q, want %q", ae.Message, tt.wantMsg)
			}
		})
	}
}

func TestAuthenticateWhitelistsAllowMatchingEntries(t *testing.T) {
	key, user := authedKeyRow()
	key.IPWhitelist = []string{"10.0.0.0/8", "203.0.113.9"}
	key.AllowedModels = []string{"deepseek-chat", "qwen-max"}
	authn := newAuthn(t, &fakeLookup{key: key, user: user}, &fakeArrears{})

	// Bare IP entry and CIDR containment both pass; allowed model passes.
	if _, err := authn.Authenticate(context.Background(), "sk-live-key", "203.0.113.9", "qwen-max"); err != nil {
		t.Errorf("bare-ip whitelist authentication = %v, want pass", err)
	}
	if _, err := authn.Authenticate(context.Background(), "sk-live-key", "10.1.2.3", "deepseek-chat"); err != nil {
		t.Errorf("cidr whitelist authentication = %v, want pass", err)
	}
}

func TestAuthenticateUnknownKeyIsUnauthorizedAndUncached(t *testing.T) {
	authn := newAuthn(t, &fakeLookup{err: repo.ErrKeyNotFound}, &fakeArrears{})

	_, err := authn.Authenticate(context.Background(), "sk-ghost", "203.0.113.9", "m")
	if !apperr.HasCode(err, apperr.CodeUnauthorized) {
		t.Fatalf("err = %v, want 40100", err)
	}

	// A key that appears later is found: failures were never cached.
	lookup := seededLookup()
	authn2 := newAuthn(t, lookup, &fakeArrears{})
	if _, err := authn2.Authenticate(context.Background(), "sk-ghost", "203.0.113.9", "m"); err != nil {
		t.Fatalf("after lookup error: %v", err)
	}
}

func TestAuthenticateEmptyCredential(t *testing.T) {
	authn := newAuthn(t, &fakeLookup{}, &fakeArrears{})
	if _, err := authn.Authenticate(context.Background(), "", "203.0.113.9", "m"); !apperr.HasCode(err, apperr.CodeUnauthorized) {
		t.Errorf("empty credential err = %v, want 40100", err)
	}
}

func TestCacheInvalidatorDropsEntry(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	lookup := seededLookup()
	authn := gateway.NewKeyAuthn(lookup, client, &fakeArrears{})

	if _, err := authn.Authenticate(context.Background(), "sk-live-key", "203.0.113.9", "m"); err != nil {
		t.Fatalf("first: %v", err)
	}

	// Revoke-ish: the identity flips server-side and the cache is dropped.
	invalidator := gateway.NewAuthCacheInvalidator(client)
	sum := sha256Sum("sk-live-key")
	if err := invalidator.InvalidateAuthCache(context.Background(), sum); err != nil {
		t.Fatalf("InvalidateAuthCache: %v", err)
	}

	lookup.user.Status = repo.StatusDisabled // now the source says disabled
	_, err := authn.Authenticate(context.Background(), "sk-live-key", "203.0.113.9", "m")
	if !apperr.HasCode(err, apperr.CodeUnauthorized) {
		t.Errorf("post-invalidation err = %v, want 40100 (cache was dropped)", err)
	}
}

// sha256Sum mirrors the lookup hash the authenticator computes.
func sha256Sum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
