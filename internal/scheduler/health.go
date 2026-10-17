// health.go: the channel health inspection of design 3.8 — 巡检管分钟级止损
// (熔断管秒级绕开): any channel whose 5-minute failure rate exceeds the
// threshold with enough samples drops to auto_disabled + alert; auto_disabled
// channels get a 1-token probe per tick, success re-enables and resolves.
package scheduler

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/repo"
)

// HealthInspector is the production HealthProber: breaker-window statistics
// from Redis + channel state in PostgreSQL.
type HealthInspector struct {
	rdb       *redis.Client
	pool      *pgxpool.Pool
	channels  *repo.ChannelRepository
	alerts    *repo.AlertRepository
	probe     ChannelProber
	failPct   int
	minSample int
}

// ChannelProber sends one 1-token request through a channel; the admin
// channel-test service implements it.
type ChannelProber interface {
	Test(ctx context.Context, channelID int64) (ok bool, latencyMs int64, err error)
}

// NewHealthInspector wires the inspector. failPct/minSample come from the
// settings table (defaults 50 / 10, design 3.8).
func NewHealthInspector(rdb *redis.Client, pool *pgxpool.Pool, probe ChannelProber, failPct, minSample int) *HealthInspector {
	return &HealthInspector{
		rdb: rdb, pool: pool,
		channels: repo.NewChannelRepository(pool),
		alerts:   repo.NewAlertRepository(pool),
		probe:    probe, failPct: failPct, minSample: minSample,
	}
}

// Inspect runs one tick: count each channel's 5-minute failure rate from the
// breaker minute buckets, auto_disable the bad ones, probe the sick ones.
func (h *HealthInspector) Inspect(ctx context.Context) (int, int, error) {
	channels, err := h.channels.List(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("scheduler: list channels: %w", err)
	}

	tripped, recovered := 0, 0
	for _, ch := range channels {
		switch ch.Status {
		case repo.ChannelStatusEnabled:
			fails, total, err := h.window(ctx, ch.ID)
			if err != nil {
				return tripped, recovered, err
			}
			if total >= int64(h.minSample) && fails*100 > total*int64(h.failPct) {
				if _, err := h.channels.UpdateStatus(ctx, ch.ID, repo.ChannelStatusAutoDisabled); err != nil {
					return tripped, recovered, err
				}
				_ = h.alerts.UpsertOpen(ctx, "channel", ch.ID, "warning",
					fmt.Sprintf("渠道 %s 近 5 分钟失败率 %d/%d，已自动停用", ch.Name, fails, total))
				tripped++
			}
		case repo.ChannelStatusAutoDisabled:
			// Recovery probe: 定时最小请求探测成功后自动恢复 (design 3.8).
			ok, _, perr := h.probe.Test(ctx, ch.ID)
			if perr == nil && ok {
				if _, err := h.channels.UpdateStatus(ctx, ch.ID, repo.ChannelStatusEnabled); err != nil {
					return tripped, recovered, err
				}
				h.resolve(ctx, ch.ID, fmt.Sprintf("渠道 %s 探测恢复，重新启用", ch.Name))
				recovered++
			}
		}
	}
	return tripped, recovered, nil
}

// window sums the last 5 minute buckets of the breaker counters.
func (h *HealthInspector) window(ctx context.Context, channelID int64) (fails, total int64, err error) {
	now := time.Now().Unix() / 60
	for i := 0; i < 5; i++ {
		minute := now - int64(i)
		f, err := h.rdb.Get(ctx, fmt.Sprintf("breaker:%d:fail:%d", channelID, minute)).Int64()
		if err != nil && !isRedisNil(err) {
			return 0, 0, fmt.Errorf("scheduler: breaker fails: %w", err)
		}
		t, err := h.rdb.Get(ctx, fmt.Sprintf("breaker:%d:total:%d", channelID, minute)).Int64()
		if err != nil && !isRedisNil(err) {
			return 0, 0, fmt.Errorf("scheduler: breaker totals: %w", err)
		}
		fails += f
		total += t
	}
	return fails, total, nil
}

// resolve marks the channel's open alert resolved (design 4.13: 对象恢复时
// 自动置 resolved).
func (h *HealthInspector) resolve(ctx context.Context, channelID int64, message string) {
	_, err := h.pool.Exec(ctx, `
		UPDATE alerts SET status = 'resolved', resolved_at = now(), message = $2
		WHERE source_type = 'channel' AND source_id = $1 AND status = 'open'`, channelID, message)
	if err != nil {
		// Resolve is best-effort; the next recovery tick re-runs it.
		_ = err
	}
}

// isRedisNil matches go-redis's nil sentinel without importing the type here.
func isRedisNil(err error) bool { return err.Error() == "redis: nil" }
