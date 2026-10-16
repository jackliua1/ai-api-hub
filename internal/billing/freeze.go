// freeze.go: the Redis freeze of design sections 3.1/3.4 — the first half of
// the double guard against concurrent over-spend (the second is the atomic
// deduct). Two counters exist per request:
//
//	frozen:{uid}        the user's total in-flight estimate (precheck input)
//	frozen_key:{key_id} the key's in-flight estimate (daily-limit input)
//
// Every Freeze INCRBYFLOATs both and PEXPIREs both to 10 minutes — the TTL
// is the crash-recovery path, so it is refreshed explicitly on every
// accumulation (a long stream must not quietly unfreeze mid-flight).
package billing

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/apperr"
)

const (
	frozenUserKeyPrefix = "frozen:"     // design 3.1: frozen:{uid}
	frozenKeyKeyPrefix  = "frozen_key:" // design 5.4: frozen_key:{key_id}
	keyDayPrefix        = "keyday:"     // design 5.4: keyday:{key_id}:{yyyymmdd}

	// FreezeTTL is the design-mandated 10-minute crash backstop.
	FreezeTTL = 10 * time.Minute
	// KeyDayTTL keeps the daily counter 48h (design 5.4), covering midnight.
	KeyDayTTL = 48 * time.Hour
)

// releaseScript decrements one frozen counter and floors it at zero: a
// release arriving after a TTL expiry (crash + manual cleanup) must not
// resurrect a negative freeze that would then *credit* the user headroom.
var releaseScript = redis.NewScript(`
local v = redis.call('INCRBYFLOAT', KEYS[1], ARGV[1])
if tonumber(v) < 0 then
  redis.call('SET', KEYS[1], '0')
  return '0'
end
return v
`)

// Freezer owns the two frozen counters.
type Freezer struct {
	rdb *redis.Client
}

// NewFreezer builds the freezer; rdb must not be nil (fail closed on nil is
// implemented in the methods, because wiring bugs should surface as errors
// rather than panics).
func NewFreezer(rdb *redis.Client) *Freezer {
	return &Freezer{rdb: rdb}
}

// Client exposes the underlying client for components sharing the same
// Redis instance (the daily spend recorder).
func (f *Freezer) Client() *redis.Client { return f.rdb }

// Freeze adds amount to both counters of (uid, keyID) and refreshes both
// TTLs (design 3.1: 每次 INCRBY 后立即 PEXPIRE).
func (f *Freezer) Freeze(ctx context.Context, uid, keyID int64, amount float64) error {
	if err := f.requireRedis("freeze"); err != nil {
		return err
	}
	if amount <= 0 {
		return fmt.Errorf("billing: freeze amount must be positive, got %v", amount)
	}

	pipe := f.rdb.TxPipeline()
	userKey := frozenUserKeyPrefix + strconv.FormatInt(uid, 10)
	keyKey := frozenKeyKeyPrefix + strconv.FormatInt(keyID, 10)
	pipe.IncrByFloat(ctx, userKey, amount)
	pipe.Expire(ctx, userKey, FreezeTTL)
	pipe.IncrByFloat(ctx, keyKey, amount)
	pipe.Expire(ctx, keyKey, FreezeTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("billing: freeze uid=%d key=%d: %w", uid, keyID, err)
	}
	return nil
}

// Release subtracts amount from both counters, flooring at zero. It runs
// strictly AFTER the deduct transaction commits (design 3.4 step 5) — the
// caller owns that ordering.
func (f *Freezer) Release(ctx context.Context, uid, keyID int64, amount float64) error {
	if err := f.requireRedis("release"); err != nil {
		return err
	}
	if amount <= 0 {
		return fmt.Errorf("billing: release amount must be positive, got %v", amount)
	}
	for _, key := range []string{
		frozenUserKeyPrefix + strconv.FormatInt(uid, 10),
		frozenKeyKeyPrefix + strconv.FormatInt(keyID, 10),
	} {
		if err := releaseScript.Run(ctx, f.rdb, []string{key}, -amount).Err(); err != nil {
			return fmt.Errorf("billing: release %s: %w", key, err)
		}
	}
	return nil
}

// Frozen reports the user's total in-flight estimate (precheck input).
func (f *Freezer) Frozen(ctx context.Context, uid int64) (float64, error) {
	if err := f.requireRedis("frozen"); err != nil {
		return 0, err
	}
	v, err := f.rdb.Get(ctx, frozenUserKeyPrefix+strconv.FormatInt(uid, 10)).Float64()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("billing: read frozen uid=%d: %w", uid, err)
	}
	return v, nil
}

// FrozenForKey reports the key's in-flight estimate (daily-limit input).
func (f *Freezer) FrozenForKey(ctx context.Context, keyID int64) (float64, error) {
	if err := f.requireRedis("frozen for key"); err != nil {
		return 0, err
	}
	v, err := f.rdb.Get(ctx, frozenKeyKeyPrefix+strconv.FormatInt(keyID, 10)).Float64()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("billing: read frozen key=%d: %w", keyID, err)
	}
	return v, nil
}

// requireRedis fails closed when the freezer was built without a client:
// proceeding without the freeze would silently disable the over-spend guard.
func (f *Freezer) requireRedis(op string) error {
	if f.rdb == nil {
		return apperr.New(apperr.CodeInternal).
			WithCause(fmt.Errorf("billing: %s needs a redis client", op))
	}
	return nil
}

// DailySpendRecorder maintains keyday:{key_id}:{yyyymmdd} (design 5.4):
// settlement adds the cost, precheck compares spent + frozen_key + estimate
// against the key's daily limit; the day rolls over by key name.
type DailySpendRecorder struct {
	rdb *redis.Client
}

// NewDailySpendRecorder builds the recorder over the shared Redis client.
func NewDailySpendRecorder(rdb *redis.Client) *DailySpendRecorder {
	return &DailySpendRecorder{rdb: rdb}
}

// Add records one settled cost against today's counter with a 48h TTL.
func (r *DailySpendRecorder) Add(ctx context.Context, keyID int64, cost float64) error {
	if r.rdb == nil {
		return apperr.New(apperr.CodeInternal).
			WithCause(errors.New("billing: daily spend add needs a redis client"))
	}
	key := keyDayKey(keyID)
	pipe := r.rdb.TxPipeline()
	pipe.IncrByFloat(ctx, key, cost)
	pipe.Expire(ctx, key, KeyDayTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("billing: record daily spend key=%d: %w", keyID, err)
	}
	return nil
}

// Spent reports today's settled total for the key (0 before the first call).
func (r *DailySpendRecorder) Spent(ctx context.Context, keyID int64) (float64, error) {
	if r.rdb == nil {
		return 0, apperr.New(apperr.CodeInternal).
			WithCause(errors.New("billing: daily spend read needs a redis client"))
	}
	v, err := r.rdb.Get(ctx, keyDayKey(keyID)).Float64()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("billing: read daily spend key=%d: %w", keyID, err)
	}
	return v, nil
}

// keyDayKey builds keyday:{key_id}:{yyyymmdd} on the shared UTC clock (the
// same clock the multiplier rules use).
func keyDayKey(keyID int64) string {
	return keyDayPrefix + strconv.FormatInt(keyID, 10) + ":" + time.Now().UTC().Format("20060102")
}

// Precheck is the gate of design 3.1 point 2 and 5.4: the request may pass
// only when
//
//	balance − frozen:{uid} ≥ estimate                 (else 40200)
//	spent + frozen_key + estimate ≤ daily_limit       (when the limit is set; else 42901)
//
// The freeze itself happens right after this passes (caller's job), so the
// frozen numbers read here are the pre-existing in-flight set.
func Precheck(ctx context.Context, freezer *Freezer, uid, keyID int64, balance, estimate float64, dailyLimit *float64) error {
	if dailyLimit != nil {
		spent, err := NewDailySpendRecorder(freezer.Client()).Spent(ctx, keyID)
		if err != nil {
			return apperr.New(apperr.CodeInternal).WithCause(err)
		}
		frozenKey, err := freezer.FrozenForKey(ctx, keyID)
		if err != nil {
			return apperr.New(apperr.CodeInternal).WithCause(err)
		}
		if spent+frozenKey+estimate > *dailyLimit {
			return apperr.New(apperr.CodeKeyDailyQuota).
				WithCause(fmt.Errorf("daily quota: spent %.6f + frozen %.6f + estimate %.6f > limit %.6f",
					spent, frozenKey, estimate, *dailyLimit))
		}
	}

	frozen, err := freezer.Frozen(ctx, uid)
	if err != nil {
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if balance-frozen < estimate {
		return apperr.New(apperr.CodeInsufficientBalance).
			WithCause(fmt.Errorf("balance %.6f − frozen %.6f < estimate %.6f", balance, frozen, estimate))
	}
	return nil
}
