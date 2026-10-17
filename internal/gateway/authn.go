// Package gateway is the /v1 request pipeline of design section 3.1:
// authenticate the sk- key → enforce limits → price and freeze → pick a
// channel → forward → settle. authn.go is the first stage: resolve the
// presented credential, apply the full check chain, and serve the hot path
// from a 60-second Redis cache so a burst of requests does not become a
// burst of PostgreSQL reads.
package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/repo"
)

// keyCacheTTL bounds staleness of the auth cache (design 3.1 point 2: 60s).
// Invalidation on issue/update/revoke makes it effectively instant; the TTL
// only covers a lost invalidation (e.g. a Redis hiccup during revocation).
const keyCacheTTL = 60 * time.Second

// AuthedKey is the authenticated identity one gateway request runs with —
// the exact field set the check chain and the limiter/billing stages need.
// It is what gets cached under key:{sha256}.
type AuthedKey struct {
	KeyID            int64
	KeyStatus        string
	ExpiresAt        *time.Time
	UserID           int64
	UserStatus       string
	Balance          float64
	RateLimitRPM     *int
	ConcurrencyLimit *int
	DailySpendLimit  *float64
	AllowedModels    []string
	IPWhitelist      []string
}

// KeyLookup is the durable credential read; *repo.APIKeyRepository is the
// production implementation.
type KeyLookup interface {
	FindByHashWithUser(ctx context.Context, keyHash string) (repo.APIKey, repo.User, error)
}

// ArrearsChecker reports the hard gate flag of design 3.4;
// *billing.RedisArrearsStore is the production implementation.
type ArrearsChecker interface {
	IsArrears(ctx context.Context, uid int64) (bool, error)
}

// CacheStore is the Redis slice the authenticator needs; *redis.Client in
// production, miniredis in tests.
type CacheStore interface {
	Get(ctx context.Context, key string) *redis.StringCmd
	Set(ctx context.Context, key string, value any, ttl time.Duration) *redis.StatusCmd
}

// ArrearsSwitch reports whether the 欠费拦截开关 is on (settings
// arrears_block, default on); *admin.Reader implements it at runtime.
type ArrearsSwitch interface {
	ArrearsBlock(ctx context.Context) bool
}

// KeyAuthn authenticates sk- keys for the /v1 routes.
type KeyAuthn struct {
	lookup   KeyLookup
	cache    CacheStore
	arrears  ArrearsChecker
	switcher ArrearsSwitch // nil = always enforce (the default)
}

// NewKeyAuthn builds the authenticator. lookup must not be nil; cache may be
// nil (every request then reads the database — tests and degraded mode).
func NewKeyAuthn(lookup KeyLookup, cache CacheStore, arrears ArrearsChecker) *KeyAuthn {
	return &KeyAuthn{lookup: lookup, cache: cache, arrears: arrears}
}

// WithArrearsSwitch attaches the settings-driven gate (chainable).
func (a *KeyAuthn) WithArrearsSwitch(sw ArrearsSwitch) *KeyAuthn {
	a.switcher = sw
	return a
}

// Authenticate runs the full check chain of design 3.1/3.5/3.4/5.4 in order:
//
//	key exists (401 invalid_api_key) → enabled → not expired (401
//	expired_api_key) → user active (401) → no arrears flag (402) →
//	client IP whitelisted (403) → model allowed (403 model_not_allowed)
//
// Order matters: identification failures come before policy failures, and
// the arrears gate sits before the balance/freeze stage ever runs, so an
// indebted account cannot even freeze headroom (design 3.4 欠费拦截).
func (a *KeyAuthn) Authenticate(ctx context.Context, plaintextKey, clientIP, model string) (AuthedKey, error) {
	if plaintextKey == "" {
		return AuthedKey{}, apperr.New(apperr.CodeUnauthorized).
			WithCause(errors.New("gateway: empty bearer credential"))
	}
	sum := sha256.Sum256([]byte(plaintextKey))
	hash := hex.EncodeToString(sum[:])

	key, ok := a.fromCache(ctx, hash)
	if !ok {
		repoKey, repoUser, err := a.lookup.FindByHashWithUser(ctx, hash)
		if errors.Is(err, repo.ErrKeyNotFound) {
			return AuthedKey{}, apperr.New(apperr.CodeUnauthorized).
				WithCause(fmt.Errorf("gateway: unknown key hash %.12s…", hash))
		}
		if err != nil {
			return AuthedKey{}, apperr.New(apperr.CodeInternal).WithCause(err)
		}
		key = authedFromRepo(repoKey, repoUser)
		a.toCache(ctx, hash, key)
	}

	// --- the check chain ---
	if key.KeyStatus != repo.KeyStatusEnabled {
		return AuthedKey{}, apperr.New(apperr.CodeUnauthorized).
			WithCause(fmt.Errorf("gateway: key %d status %q", key.KeyID, key.KeyStatus))
	}
	if key.ExpiresAt != nil && !key.ExpiresAt.After(time.Now()) {
		return AuthedKey{}, apperr.New(apperr.CodeUnauthorized).
			WithOpenAICode("expired_api_key").
			WithCause(fmt.Errorf("gateway: key %d expired at %s", key.KeyID, key.ExpiresAt))
	}
	if key.UserStatus != repo.StatusActive {
		return AuthedKey{}, apperr.New(apperr.CodeUnauthorized).
			WithCause(fmt.Errorf("gateway: user %d status %q", key.UserID, key.UserStatus))
	}
	if a.arrears != nil {
		// The settings switch gates the enforcement (design 3.4: 开关关则仅
		// 展示不限流); a switch read error fails closed (enforce).
		enforce := true
		if a.switcher != nil {
			enforce = a.switcher.ArrearsBlock(ctx)
		}
		if enforce {
			blocked, err := a.arrears.IsArrears(ctx, key.UserID)
			if err != nil {
				return AuthedKey{}, apperr.New(apperr.CodeInternal).WithCause(err)
			}
			if blocked {
				return AuthedKey{}, apperr.New(apperr.CodeInsufficientBalance).
					WithMessage("账户存在欠费记录，请联系管理员处理").
					WithCause(fmt.Errorf("gateway: user %d is in arrears", key.UserID))
			}
		}
	}
	if !ipAllowed(key.IPWhitelist, clientIP) {
		return AuthedKey{}, apperr.New(apperr.CodeForbidden).
			WithMessage("来源 IP 不在白名单内").
			WithCause(fmt.Errorf("gateway: client ip %q not whitelisted for key %d", clientIP, key.KeyID))
	}
	if !modelAllowed(key.AllowedModels, model) {
		return AuthedKey{}, apperr.New(apperr.CodeForbidden).
			WithMessage("该模型不在当前 Key 的可用范围内").
			WithOpenAICode("model_not_allowed").
			WithCause(fmt.Errorf("gateway: model %q not allowed for key %d", model, key.KeyID))
	}
	return key, nil
}

// fromCache reads the cached identity; any decode failure counts as a miss.
func (a *KeyAuthn) fromCache(ctx context.Context, hash string) (AuthedKey, bool) {
	if a.cache == nil {
		return AuthedKey{}, false
	}
	raw, err := a.cache.Get(ctx, keyCacheKey(hash)).Bytes()
	if err != nil {
		return AuthedKey{}, false
	}
	var key AuthedKey
	if err := json.Unmarshal(raw, &key); err != nil {
		return AuthedKey{}, false
	}
	return key, true
}

// toCache stores the identity for 60s; a cache write failure must not fail
// authentication — the database read already succeeded.
func (a *KeyAuthn) toCache(ctx context.Context, hash string, key AuthedKey) {
	if a.cache == nil {
		return
	}
	raw, err := json.Marshal(key)
	if err != nil {
		return
	}
	_ = a.cache.Set(ctx, keyCacheKey(hash), raw, keyCacheTTL).Err()
}

// keyCacheKey builds the design-mandated key:{sha256}.
func keyCacheKey(hash string) string { return "key:" + hash }

// authedFromRepo projects the joined row onto the cached identity.
func authedFromRepo(k repo.APIKey, u repo.User) AuthedKey {
	return AuthedKey{
		KeyID:            k.ID,
		KeyStatus:        k.Status,
		ExpiresAt:        k.ExpiresAt,
		UserID:           u.ID,
		UserStatus:       u.Status,
		Balance:          u.Balance,
		RateLimitRPM:     k.RateLimitRPM,
		ConcurrencyLimit: k.ConcurrencyLimit,
		DailySpendLimit:  k.DailySpendLimit,
		AllowedModels:    k.AllowedModels,
		IPWhitelist:      k.IPWhitelist,
	}
}

// ipAllowed: an empty whitelist means unlimited (design 4.2). Entries are IP
// or CIDR; the match uses the stored strings verbatim (they were validated
// at issuance).
func ipAllowed(whitelist []string, ip string) bool {
	if len(whitelist) == 0 {
		return true
	}
	for _, entry := range whitelist {
		if entry == ip {
			return true
		}
		if isCIDR(entry) && cidrContains(entry, ip) {
			return true
		}
	}
	return false
}

// isCIDR reports whether entry parses as a CIDR prefix (a bare IP parses as
// an address, not a prefix).
func isCIDR(entry string) bool {
	_, err := netip.ParsePrefix(entry)
	return err == nil
}

// cidrContains reports whether ip falls inside the CIDR prefix; malformed
// input on either side simply never matches.
func cidrContains(entry, ip string) bool {
	prefix, err := netip.ParsePrefix(entry)
	if err != nil {
		return false
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	return prefix.Contains(addr.Unmap())
}

// modelAllowed: an empty list means all on-sale models (design 4.2); the
// match is exact — platform model names are case-sensitive identifiers.
func modelAllowed(allowed []string, model string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, m := range allowed {
		if m == model {
			return true
		}
	}
	return false
}
