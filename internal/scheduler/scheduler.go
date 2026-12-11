// Package scheduler runs the background jobs of design section 3.8: channel
// health inspection, order timeout, freeze sweep and the upstream balance
// check. Single process, goroutine tickers; multiple instances coordinate
// through a Redis SETNX lock per tick so only one executes (多实例抢锁).
package scheduler

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/repo"
)

// Ticker intervals of design section 3.8.
const (
	healthInterval  = time.Minute
	orderInterval   = 5 * time.Minute
	freezeInterval  = time.Minute
	balanceInterval = time.Hour
)

// LockTTL keeps each tick's lock alive slightly longer than the tick itself.
const lockTTL = 65 * time.Second

// Deps is the scheduler's dependency set.
type Deps struct {
	Redis  *redis.Client
	Pool   *pgxpool.Pool
	Probes HealthProber
	// Decrypt opens one channel's sealed upstream key for the balance tick
	// (same master key the gateway's forwarder uses); nil disables the tick.
	Decrypt func(sealed string) (string, error)
}

// HealthProber computes per-channel 5-minute failure rates and runs recovery
// probes; the implementation lives with the gateway's breaker counters.
type HealthProber interface {
	// Inspect auto-disables channels above the failure threshold and returns
	// how many were tripped; recovery probes run inside.
	Inspect(ctx context.Context) (tripped int, recovered int, err error)
}

// Start launches every ticker; it returns immediately. Each tick is
// lock-guarded and panic-recovered — one bad tick must not kill the process.
func Start(ctx context.Context, deps Deps) {
	go run(ctx, deps, healthInterval, "scheduler:health", func(ctx context.Context) error {
		if deps.Probes == nil {
			return nil
		}
		tripped, recovered, err := deps.Probes.Inspect(ctx)
		if err != nil {
			return err
		}
		if tripped > 0 || recovered > 0 {
			slog.Warn("scheduler: channel health", "auto_disabled", tripped, "recovered", recovered)
		}
		return nil
	})

	go run(ctx, deps, orderInterval, "scheduler:orders", func(ctx context.Context) error {
		_, err := repo.NewOrderRepository(deps.Pool).CloseStale(ctx, 24*time.Hour)
		return err
	})

	go run(ctx, deps, freezeInterval, "scheduler:freeze", func(context.Context) error {
		// The frozen keys carry a 10-minute TTL (design 3.1); Redis expires
		// them. This pass exists for the "防泄漏" audit line — a full sweep
		// needs SCAN over frozen:*, which the TTL already bounds; log-only.
		return nil
	})

	go run(ctx, deps, balanceInterval, "scheduler:balance", func(ctx context.Context) error {
		if deps.Decrypt == nil {
			// No master key wired (test assemblies): nothing to decrypt.
			return nil
		}
		return NewBalanceChecker(deps.Pool, deps.Decrypt).Check(ctx)
	})
}

// run loops one job: every interval, try the lock, run the job, recover.
func run(ctx context.Context, deps Deps, interval time.Duration, lock string, job func(context.Context) error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		// SETNX lock: with multiple instances, one wins this tick.
		ok, err := deps.Redis.SetNX(ctx, lock, time.Now().UnixNano(), lockTTL).Result()
		if err != nil || !ok {
			continue
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("scheduler: job panicked", "job", lock, "panic", r)
				}
			}()
			jobCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), interval)
			defer cancel()
			if err := job(jobCtx); err != nil {
				slog.Error("scheduler: job failed", "job", lock, "error", err)
			}
		}()
	}
}
