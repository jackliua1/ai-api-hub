package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Login failure accounting (design section 3.5): the counter lives in Redis
// under login_fail:{username}, every failure (re)arms a 15-minute TTL, five
// consecutive failures lock the username out, and a successful login clears
// the counter. The threshold and the window are settings-tunable (design
// section 4.10); until the settings table exists they are the constants of
// this package, and the policy that interprets them lives in Service.
const (
	// loginFailKeyPrefix namespaces the counters so they cannot collide with
	// session keys (session:{jti}) or key cache entries (key:{sha256}).
	loginFailKeyPrefix = "login_fail:"

	// DefaultFailThreshold is the number of consecutive failures that locks a
	// username (design section 3.5: 连续 5 次失败).
	DefaultFailThreshold = 5

	// DefaultLockoutTTL is how long the counter — and therefore the lockout —
	// survives without another failure (design section 3.5: 锁定 15 分钟).
	DefaultLockoutTTL = 15 * time.Minute
)

// FailureStore persists per-username login failure counters.
//
// Status reports the current counter together with the time left before it
// expires; the caller decides when count >= threshold means "locked", so the
// policy stays unit-testable and tunable without touching the storage.
type FailureStore interface {
	Status(ctx context.Context, username string) (count int64, remaining time.Duration, err error)
	RecordFailure(ctx context.Context, username string) (count int64, err error)
	Reset(ctx context.Context, username string) error
}

// incrWithTTL keeps INCR and PEXPIRE in one atomic script: a failure that
// increments without re-arming the TTL could otherwise lock an account
// forever, and a TTL without an increment would silently shorten the window.
var incrWithTTL = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
redis.call('PEXPIRE', KEYS[1], ARGV[1])
return n
`)

// RedisFailureStore is the production FailureStore.
type RedisFailureStore struct {
	rdb *redis.Client
	ttl time.Duration
}

// NewRedisFailureStore wraps a Redis client. A non-positive ttl selects
// DefaultLockoutTTL (15 minutes).
func NewRedisFailureStore(rdb *redis.Client, ttl time.Duration) *RedisFailureStore {
	if ttl <= 0 {
		ttl = DefaultLockoutTTL
	}
	return &RedisFailureStore{rdb: rdb, ttl: ttl}
}

// Status returns the failure counter of username and the time left before
// Redis drops it; both are zero for an unknown or expired username.
func (s *RedisFailureStore) Status(ctx context.Context, username string) (int64, time.Duration, error) {
	key := loginFailKey(username)

	get := s.rdb.Get(ctx, key)
	pttl := s.rdb.PTTL(ctx, key)
	if err := get.Err(); err != nil {
		if errors.Is(err, redis.Nil) {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("auth: read login failure counter: %w", err)
	}
	if err := pttl.Err(); err != nil && !errors.Is(err, redis.Nil) {
		return 0, 0, fmt.Errorf("auth: read login failure ttl: %w", err)
	}

	count, err := get.Int64()
	if err != nil {
		// A non-integer value means the key holds something unexpected.
		return 0, 0, fmt.Errorf("auth: parse login failure counter: %w", err)
	}
	remaining := pttl.Val()
	if remaining < 0 {
		remaining = 0
	}
	return count, remaining, nil
}

// RecordFailure increments the counter and (re)arms its TTL in one atomic
// step, returning the new count.
func (s *RedisFailureStore) RecordFailure(ctx context.Context, username string) (int64, error) {
	count, err := incrWithTTL.Run(ctx, s.rdb,
		[]string{loginFailKey(username)}, s.ttl.Milliseconds()).Int64()
	if err != nil {
		return 0, fmt.Errorf("auth: record login failure: %w", err)
	}
	return count, nil
}

// Reset clears the counter after a successful login, so the next failure
// starts a fresh window.
func (s *RedisFailureStore) Reset(ctx context.Context, username string) error {
	if err := s.rdb.Del(ctx, loginFailKey(username)).Err(); err != nil {
		return fmt.Errorf("auth: reset login failure counter: %w", err)
	}
	return nil
}

// loginFailKey builds the design-mandated key login_fail:{username}.
func loginFailKey(username string) string {
	return loginFailKeyPrefix + username
}
