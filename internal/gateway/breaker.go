// breaker.go: the Redis circuit breaker of design section 3.2 — the "及时"
// layer of channel protection (auto_disabled, the minute-scale "止损" layer,
// is the M3 scheduler's job). Trip rules:
//
//   - 5 consecutive failures, or
//   - >50% failure rate within one fixed minute window with ≥10 samples,
//
// after which the channel is skipped for 60s. After the open window expires
// exactly one probe request per few seconds is admitted (half-open): its
// success closes the breaker, its failure re-trips for another 60s. All
// state carries TTLs so a crashed instance heals by itself.
package gateway

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	// breakerTripTTL is the design-mandated 60s open window.
	breakerTripTTL = 60 * time.Second
	// breakerStreakTTL bounds the consecutive-failure counter.
	breakerStreakTTL = 10 * time.Minute
	// breakerWindowTTL garbage-collects the per-minute counters.
	breakerWindowTTL = 61 * time.Second
	// breakerCooldownTTL marks "recently tripped" so the half-open probe
	// gate keeps working after the open key expires.
	breakerCooldownTTL = 5 * time.Minute
	// breakerProbeTTL admits one probe per interval while half-open.
	breakerProbeTTL = 3 * time.Second

	// trip rules (design 3.2).
	tripAfterConsecutive = 5
	rateTripSamples      = 10
	rateTripPercent      = 50
)

// Breaker owns the per-channel breaker state in Redis.
type Breaker struct {
	rdb *redis.Client
	now func() time.Time
}

// NewBreaker builds the breaker; the clock is injectable for tests.
func NewBreaker(rdb *redis.Client) *Breaker {
	return &Breaker{rdb: rdb, now: time.Now}
}

// Allow reports whether a request may try this channel right now. While the
// breaker is open it answers false; after the open window expires it admits
// one probe every breakerProbeTTL (half-open) — the rest of the traffic
// bypasses the channel until the probe outcome lands.
func (b *Breaker) Allow(ctx context.Context, channelID int64) (bool, error) {
	open := b.key(channelID, "open")
	exists, err := b.rdb.Exists(ctx, open).Result()
	if err != nil {
		// Fail open: an unreadable breaker must not blackhole the channel;
		// the streak/window counters re-arm on the next result either way.
		return true, fmt.Errorf("gateway: breaker read: %w", err)
	}
	if exists > 0 {
		return false, nil
	}

	// Half-open gate: only channels that tripped recently are probed one at
	// a time; a healthy closed breaker admits everyone.
	cooled, err := b.rdb.Exists(ctx, b.key(channelID, "cool")).Result()
	if err != nil {
		return true, fmt.Errorf("gateway: breaker cooldown read: %w", err)
	}
	if cooled > 0 {
		return b.rdb.SetNX(ctx, b.key(channelID, "probe"), 1, breakerProbeTTL).Result()
	}
	return true, nil
}

// RecordSuccess closes the breaker completely: streak, open window, cooldown
// mark and probe lock are all cleared. The per-minute total counter still
// counts this attempt — the failure-rate rule needs successes in its
// denominator, so wiping them on success would make the rule impossible to
// fire.
func (b *Breaker) RecordSuccess(ctx context.Context, channelID int64) {
	base := b.key(channelID, "")
	totalKey := base + fmt.Sprintf("total:%d", b.minute())

	pipe := b.rdb.TxPipeline()
	pipe.Incr(ctx, totalKey)
	pipe.Expire(ctx, totalKey, breakerWindowTTL)
	pipe.Del(ctx, base+"streak", base+"open", base+"cool", base+"probe")
	if _, err := pipe.Exec(ctx); err != nil {
		// Best-effort: a missed success sample only slows the rate rule.
		_ = err
	}
}

// RecordFailure feeds one failed attempt into the breaker and trips it when
// a rule fires. Errors are returned for logging; the failure itself already
// happened, so callers must not treat a counter error as a request failure.
func (b *Breaker) RecordFailure(ctx context.Context, channelID int64) error {
	base := b.key(channelID, "")
	minute := b.minute()
	failKey := base + fmt.Sprintf("fail:%d", minute)
	totalKey := base + fmt.Sprintf("total:%d", minute)

	pipe := b.rdb.TxPipeline()
	streak := pipe.Incr(ctx, base+"streak")
	pipe.Expire(ctx, base+"streak", breakerStreakTTL)
	fails := pipe.Incr(ctx, failKey)
	pipe.Expire(ctx, failKey, breakerWindowTTL)
	total := pipe.Incr(ctx, totalKey)
	pipe.Expire(ctx, totalKey, breakerWindowTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("gateway: breaker counters: %w", err)
	}

	trip := streak.Val() >= tripAfterConsecutive ||
		(total.Val() >= rateTripSamples &&
			fails.Val()*100 > total.Val()*rateTripPercent)
	if !trip {
		return nil
	}

	pipe = b.rdb.TxPipeline()
	pipe.Set(ctx, base+"open", 1, breakerTripTTL)
	pipe.Set(ctx, base+"cool", 1, breakerCooldownTTL)
	pipe.Del(ctx, base+"probe")
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("gateway: breaker trip: %w", err)
	}
	return nil
}

// key builds breaker:{channel_id}:{suffix}; the empty suffix returns the
// shared prefix for composing the other keys.
func (b *Breaker) key(channelID int64, suffix string) string {
	return "breaker:" + strconv.FormatInt(channelID, 10) + ":" + suffix
}

func (b *Breaker) minute() int64 { return b.now().Unix() / 60 }
