// limiter.go: the Redis rate guards of design section 5.4 — per-key RPM
// (fixed one-minute window), per-key concurrency (INCR/DECR with a TTL
// backstop so a crashed instance cannot leak the counter), and the
// channel-level upstream throttle. Channel throttling is NOT a failure: the
// router skips to the next channel without feeding the breaker (design 5.4
// 上游限速), because vendor-side 429s are not channel faults.
package gateway

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/apperr"
)

// Rate-limit fallbacks of design section 5.4, used only when neither the key
// carries its own value nor a settings reader is wired. Must stay in sync
// with admin.DefaultKeyRPMSetting / DefaultKeyConcurrencySetting (the reader
// side of the same setting), which exist because gateway cannot import the
// admin service package without inverting the layering.
const (
	DefaultKeyRPM         = 60
	DefaultKeyConcurrency = 5

	rateLimitWindowTTL = 61 * time.Second // one minute window + slack
	concurrencyKeyTTL  = 2 * time.Minute  // crash backstop; release DECRs long before
)

// KeyDefaults reads the settings-table per-key limits (design 4.10: the
// key_rate_limit_rpm / key_concurrency rows). *admin.Reader implements it at
// runtime; the narrow interface keeps gateway free of the admin package —
// same pattern as ArrearsSwitch in authn.go. One Redis HGET per request is
// acceptable: the limiter is a Redis consumer anyway, and the reader's 30s
// snapshot makes it a near-free hit.
type KeyDefaults interface {
	KeyRPM(ctx context.Context) int
	KeyConcurrency(ctx context.Context) int
}

// decrFloorScript decrements a counter without letting it go negative — a
// release after a TTL expiry (instance crash + key gone) must not resurrect
// a negative concurrency that would *gift* headroom.
var decrFloorScript = redis.NewScript(`
local v = redis.call('DECR', KEYS[1])
if v < 0 then
  redis.call('SET', KEYS[1], '0')
end
return v
`)

// Limiter enforces the per-key rate and concurrency guards.
type Limiter struct {
	rdb *redis.Client

	// defaults reads the settings fallbacks for keys without their own limits;
	// nil pins the compile-time constants (tests, degraded wiring).
	defaults KeyDefaults

	// now is injectable so tests can roll the fixed window deterministically.
	now func() time.Time
}

// NewLimiter builds the limiter over the shared Redis client.
func NewLimiter(rdb *redis.Client) *Limiter {
	return &Limiter{rdb: rdb, now: time.Now}
}

// WithKeyDefaults attaches the settings-driven fallbacks (chainable, same
// shape as KeyAuthn.WithArrearsSwitch).
func (l *Limiter) WithKeyDefaults(d KeyDefaults) *Limiter {
	l.defaults = d
	return l
}

// allowKeyRPM resolves the effective RPM: the key's own column wins, an
// unset column (nil/0) falls to the settings reader, and a readerless
// construction falls to the design constant.
func (l *Limiter) allowKeyRPM(ctx context.Context, key AuthedKey) int {
	if key.RateLimitRPM != nil && *key.RateLimitRPM > 0 {
		return *key.RateLimitRPM
	}
	if l.defaults != nil {
		return l.defaults.KeyRPM(ctx)
	}
	return DefaultKeyRPM
}

// concurrencyLimit resolves the effective concurrency with the same
// precedence as allowKeyRPM.
func (l *Limiter) concurrencyLimit(ctx context.Context, key AuthedKey) int {
	if key.ConcurrencyLimit != nil && *key.ConcurrencyLimit > 0 {
		return *key.ConcurrencyLimit
	}
	if l.defaults != nil {
		return l.defaults.KeyConcurrency(ctx)
	}
	return DefaultKeyConcurrency
}

// AllowKey consumes one RPM slot for the key. Over limit → (false,
// retryAfterSeconds, nil); the caller answers 429 rate_limit_exceeded with
// Retry-After. The window key carries the minute stamp, so it resets by
// itself and a 61s TTL garbage-collects it.
func (l *Limiter) AllowKey(ctx context.Context, key AuthedKey) (bool, int, error) {
	rpm := l.allowKeyRPM(ctx, key)

	minute := l.now().Unix() / 60
	name := "ratelimit:key:" + strconv.FormatInt(key.KeyID, 10) + ":" + strconv.FormatInt(minute, 10)
	n, err := l.rdb.Incr(ctx, name).Result()
	if err != nil {
		return false, 0, apperr.New(apperr.CodeInternal).
			WithCause(fmt.Errorf("gateway: rate limit incr: %w", err))
	}
	if n == 1 {
		l.rdb.Expire(ctx, name, rateLimitWindowTTL)
	}
	if n > int64(rpm) {
		// Seconds until the window rolls over (design 5.4: 429 带 Retry-After).
		retry := int(60 - l.now().Unix()%60 + 1)
		return false, retry, nil
	}
	return true, 0, nil
}

// AcquireConcurrency takes one concurrency slot and returns its release
// function. Over limit → (nil, false, nil); the caller answers 429. The
// release is idempotent-safe per slot: every acquired slot DECRs exactly
// once, floored at zero.
func (l *Limiter) AcquireConcurrency(ctx context.Context, key AuthedKey) (release func(), ok bool, err error) {
	limit := l.concurrencyLimit(ctx, key)

	name := "conc:" + strconv.FormatInt(key.KeyID, 10)
	pipe := l.rdb.TxPipeline()
	incr := pipe.Incr(ctx, name)
	pipe.Expire(ctx, name, concurrencyKeyTTL)
	if _, perr := pipe.Exec(ctx); perr != nil {
		return nil, false, apperr.New(apperr.CodeInternal).
			WithCause(fmt.Errorf("gateway: concurrency incr: %w", perr))
	}

	n := incr.Val()
	if n > int64(limit) {
		// Give the slot back immediately — the rejection must not consume
		// concurrency the next request could use.
		if _, derr := decrFloorScript.Run(ctx, l.rdb, []string{name}).Result(); derr != nil {
			return nil, false, apperr.New(apperr.CodeInternal).
				WithCause(fmt.Errorf("gateway: concurrency rollback: %w", derr))
		}
		return nil, false, nil
	}

	var once bool
	return func() {
		if once {
			return
		}
		once = true
		_, _ = decrFloorScript.Run(context.WithoutCancel(ctx), l.rdb, []string{name}).Result()
	}, true, nil
}

// ChannelThrottle guards channels.rate_limit_rpm (design 5.4 上游限速):
// over-limit returns false so the router moves to the next candidate —
// never an error, never a breaker failure.
type ChannelThrottle struct {
	rdb *redis.Client
	now func() time.Time
}

// NewChannelThrottle builds the throttle.
func NewChannelThrottle(rdb *redis.Client) *ChannelThrottle {
	return &ChannelThrottle{rdb: rdb, now: time.Now}
}

// AllowChannel consumes one slot of the channel's minute window; rpm nil or
// non-positive means unlimited. A Redis error fails open (return true):
// blocking all traffic because the throttle's own counter is unreadable
// would turn a dependency hiccup into a full outage, and the channel's own
// upstream still enforces its real limits.
func (t *ChannelThrottle) AllowChannel(ctx context.Context, channelID int64, rpm *int) bool {
	if rpm == nil || *rpm <= 0 {
		return true
	}
	minute := t.now().Unix() / 60
	name := "ratelimit:channel:" + strconv.FormatInt(channelID, 10) + ":" + strconv.FormatInt(minute, 10)
	n, err := t.rdb.Incr(ctx, name).Result()
	if err != nil {
		return true
	}
	if n == 1 {
		t.rdb.Expire(ctx, name, rateLimitWindowTTL)
	}
	return n <= int64(*rpm)
}
