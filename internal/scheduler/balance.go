// balance.go: the upstream balance check of design 3.8 — 每小时遍历启用渠道，
// 向支持余额 API 的适配器（provider.BalanceQuerier）查询，结果写 providers
// 的 balance 快照与 balance_checked_at。查询失败只记 debug，不产生告警：
// OpenAI 兼容上游并非家家都有余额 API，"查不到"是常态而非事故，渠道本身的
// 健康由 1 分钟的巡检 tick 兜底。
package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/provider"
	"ai-api-hub/internal/repo"
)

const (
	// balanceQueryTimeout bounds one upstream call; the tick ctx itself
	// allows the whole hour, which must never become one query's budget.
	balanceQueryTimeout = 10 * time.Second
	// balanceConcurrency caps the parallel queries: polite to the vendors
	// (no hourly burst) while a reasonable channel list still finishes fast.
	balanceConcurrency = 3
)

// BalanceChecker runs the hourly upstream balance pass.
type BalanceChecker struct {
	channels  *repo.ChannelRepository
	providers *repo.ProviderRepository
	decrypt   func(sealed string) (string, error)
}

// NewBalanceChecker wires the checker; decrypt opens channel keys with the
// same master key the gateway's forwarder uses.
func NewBalanceChecker(pool *pgxpool.Pool, decrypt func(sealed string) (string, error)) *BalanceChecker {
	return &BalanceChecker{
		channels:  repo.NewChannelRepository(pool),
		providers: repo.NewProviderRepository(pool),
		decrypt:   decrypt,
	}
}

// Check walks the enabled channels and refreshes the provider balances. Only
// infrastructure errors fail the tick (channel list unreadable); every
// per-channel problem is a debug line and a skip — the hourly snapshot is
// best-effort by design.
func (b *BalanceChecker) Check(ctx context.Context) error {
	channels, err := b.channels.ListEnabled(ctx)
	if err != nil {
		return fmt.Errorf("scheduler: list enabled channels: %w", err)
	}

	sem := make(chan struct{}, balanceConcurrency)
	var wg sync.WaitGroup
	for _, ch := range channels {
		wg.Add(1)
		go func(ch repo.Channel) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			b.checkChannel(ctx, ch)
		}(ch)
	}
	wg.Wait()
	return nil
}

// checkChannel queries one channel's upstream and records the provider
// snapshot. It cannot return an error: a channel that yields no balance
// leaves the previous snapshot untouched until the next tick.
func (b *BalanceChecker) checkChannel(ctx context.Context, ch repo.Channel) {
	adapterName, err := b.channels.AdapterFor(ctx, ch.ID)
	if err != nil {
		slog.Debug("scheduler: balance: channel adapter lookup", "channel", ch.Name, "error", err)
		return
	}
	adapter, err := provider.Get(adapterName)
	if err != nil {
		slog.Debug("scheduler: balance: unknown adapter", "channel", ch.Name, "adapter", adapterName, "error", err)
		return
	}
	querier, ok := adapter.(provider.BalanceQuerier)
	if !ok {
		// Deliberate skip, not an error: an adapter without a balance API is
		// the common case for OpenAI-compatible vendors (设计 3.8).
		slog.Debug("scheduler: balance: adapter exposes no balance API", "adapter", adapterName, "channel", ch.Name)
		return
	}
	key, err := b.decrypt(ch.APIKeyEncrypted)
	if err != nil {
		slog.Debug("scheduler: balance: decrypt channel key", "channel", ch.Name, "error", err)
		return
	}

	qctx, cancel := context.WithTimeout(ctx, balanceQueryTimeout)
	defer cancel()
	balance, err := querier.QueryBalance(qctx, ch.BaseURL, key)
	if err != nil {
		slog.Debug("scheduler: balance: query upstream", "channel", ch.Name, "adapter", adapterName, "error", err)
		return
	}

	if err := b.providers.UpdateBalance(ctx, ch.ProviderID, balance); err != nil {
		// A failed write is our side (DB), not the upstream's: one WARN.
		slog.Warn("scheduler: balance: record provider balance", "provider_id", ch.ProviderID, "error", err)
		return
	}
	// The balance snapshot itself goes to the log (设计 3.8 一期口径).
	slog.Info("scheduler: upstream balance", "channel", ch.Name, "provider_id", ch.ProviderID, "balance", balance)
}
