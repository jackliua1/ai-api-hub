package billing_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/repo"
)

// settleFixture carries the one pool every helper of a test must share:
// testPool drops and recreates the schema per call, so a test may call it
// exactly once and pass the pool down.
type settleFixture struct {
	Pool *pgxpool.Pool

	UserID    int64
	KeyID     int64
	ChannelID int64

	// ChannelCost prices used by every assertion.
	ProviderID int64
}

func seedSettleFixture(t *testing.T, balance float64) settleFixture {
	t.Helper()
	pool := testPool(t)
	ctx := context.Background()

	suffix := randSuffix(t)
	var userID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, status, balance, signup_source)
		VALUES ($1, 'argon2id-placeholder', 'user', 'active', $2, 'seed')
		RETURNING id`, "settle-"+suffix, balance).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	var keyID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO api_keys (user_id, key_prefix, key_hash)
		VALUES ($1, 'sk-settle', $2)
		RETURNING id`, userID, "hash-"+suffix).Scan(&keyID); err != nil {
		t.Fatalf("seed api key: %v", err)
	}
	providerID := seedProvider(t, pool)
	channelID := seedChannel(t, pool, providerID)
	if _, err := pool.Exec(ctx, `
		INSERT INTO model_prices (model_name, input_sale, output_sale) VALUES ('settle-model', 2, 4)`); err != nil {
		t.Fatalf("seed model: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO channel_models (channel_id, platform_model, upstream_model, input_cost, output_cost)
		VALUES ($1, 'settle-model', 'settle-model-v1', 1, 2)`, channelID); err != nil {
		t.Fatalf("seed mapping: %v", err)
	}
	return settleFixture{Pool: pool, UserID: userID, KeyID: keyID, ChannelID: channelID, ProviderID: providerID}
}

func newTestSettler(t *testing.T, pool *pgxpool.Pool) (*billing.Settler, *redis.Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	settler := billing.NewSettler(pool, billing.NewFreezer(client), billing.NewRedisArrearsStore(client))
	return settler, client, mr
}

func settleInput(t *testing.T, f settleFixture, prompt, completion int) billing.SettleInput {
	return billing.SettleInput{
		UserID:           f.UserID,
		KeyID:            f.KeyID,
		RequestID:        "req_" + randSuffix(t),
		Model:            "settle-model",
		UpstreamModel:    "settle-model-v1",
		ChannelID:        f.ChannelID,
		ProviderID:       f.ProviderID,
		Attempts:         []repo.Attempt{{No: 1, ChannelID: f.ChannelID, Provider: "probe", UpstreamModel: "settle-model-v1", Status: "ok", LatencyMs: 42}},
		PromptTokens:     prompt,
		CompletionTokens: completion,
		InputSale:        2,
		OutputSale:       4,
		InputCost:        1,
		OutputCost:       2,
		Estimate:         1,
	}
}

func balanceOf(t *testing.T, f settleFixture) float64 {
	t.Helper()
	var b float64
	if err := f.Pool.QueryRow(context.Background(),
		`SELECT balance FROM users WHERE id = $1`, f.UserID).Scan(&b); err != nil {
		t.Fatalf("read balance: %v", err)
	}
	return b
}

func TestSettleChatDeductsAndWritesLedger(t *testing.T) {
	f := seedSettleFixture(t, 10.0)
	settler, _, _ := newTestSettler(t, f.Pool)

	// 1M prompt @ 2 + 1M completion @ 4 = 6; upstream 1+2 = 3 → profit 3.
	res, err := settler.SettleChat(context.Background(), settleInput(t, f, 1_000_000, 1_000_000))
	if err != nil {
		t.Fatalf("SettleChat: %v", err)
	}
	if res.Status != billing.Settled || res.Cost != 6 || res.BalanceAfter != 4 {
		t.Errorf("result = %+v, want settled cost 6 balance 4", res)
	}
	if got := balanceOf(t, f); got != 4 {
		t.Errorf("balance = %v, want 4", got)
	}

	// Ledger reconciliation: one consume row linked to the usage log with
	// balance_after matching the atomic deduct's RETURNING (design 4.8).
	var amount float64
	var usageID int64
	var typ, remark string
	var balanceAfter float64
	if err := f.Pool.QueryRow(context.Background(), `
		SELECT amount, usage_log_id, type, balance_after, remark FROM transactions WHERE user_id = $1`,
		f.UserID).Scan(&amount, &usageID, &typ, &balanceAfter, &remark); err != nil {
		t.Fatalf("read transaction: %v", err)
	}
	if amount != -6 || usageID != res.UsageLogID || typ != "consume" || balanceAfter != 4 {
		t.Errorf("ledger row = %v/%v/%s/%v, want -6/%d/consume/4", amount, usageID, typ, balanceAfter, res.UsageLogID)
	}
	if remark != "settle-model" {
		t.Errorf("remark = %q, want the model name", remark)
	}
}

func TestSettleChatConcurrentNeverNegative(t *testing.T) {
	f := seedSettleFixture(t, 0.01)
	settler, _, _ := newTestSettler(t, f.Pool)

	// 100 prompt tokens @ 2 = 0.0002 per call; the balance affords exactly
	// 50 of the 80 concurrent settles. The atomic guard decides which ones
	// win, but the balance must land at exactly zero and never below.
	in := settleInput(t, f, 100, 0)
	const total = 80
	var settled, failed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := settler.SettleChat(context.Background(), in)
			if err != nil {
				t.Errorf("SettleChat: %v", err)
				return
			}
			switch res.Status {
			case billing.Settled:
				settled.Add(1)
			case billing.Failed:
				failed.Add(1)
			}
		}()
	}
	wg.Wait()

	final := balanceOf(t, f)
	if final < 0 {
		t.Errorf("balance = %v, want >= 0 (atomic deduct violated)", final)
	}
	if failed.Load() == 0 || settled.Load() == 0 {
		t.Errorf("settled = %d failed = %d, want both outcomes present", settled.Load(), failed.Load())
	}
	// Reconciliation: balance == initial + Σ ledger amounts (design 4.8).
	var sum float64
	if err := f.Pool.QueryRow(context.Background(),
		`SELECT COALESCE(SUM(amount), 0) FROM transactions WHERE user_id = $1`, f.UserID).Scan(&sum); err != nil {
		t.Fatalf("sum ledger: %v", err)
	}
	if sum+0.01 != final {
		t.Errorf("0.01 + Σ amount = %v, balance = %v, want equal", sum+0.01, final)
	}
}

func TestSettleFailedBranchWritesNoLedgerAndMarksArrears(t *testing.T) {
	f := seedSettleFixture(t, 0.001)
	settler, _, mr := newTestSettler(t, f.Pool)

	// Balance 0.001 cannot pay cost 6 → Failed, no money moves.
	res, err := settler.SettleChat(context.Background(), settleInput(t, f, 1_000_000, 1_000_000))
	if err != nil {
		t.Fatalf("SettleChat: %v", err)
	}
	if res.Status != billing.Failed {
		t.Fatalf("status = %v, want Failed", res.Status)
	}
	if got := balanceOf(t, f); got != 0.001 {
		t.Errorf("balance = %v, want unchanged 0.001", got)
	}

	// The failed usage row records what should have been paid and the
	// balance snapshot at the failure instant (design 4.9).
	var cost float64
	var settlement string
	var balanceAt float64
	if err := f.Pool.QueryRow(context.Background(), `
		SELECT cost, settlement, balance_at_settlement FROM usage_logs WHERE id = $1`,
		res.UsageLogID).Scan(&cost, &settlement, &balanceAt); err != nil {
		t.Fatalf("read usage log: %v", err)
	}
	if cost != 6 || settlement != "failed" || balanceAt != 0.001 {
		t.Errorf("failed row = cost %v settlement %s balance_at %v, want 6/failed/0.001", cost, settlement, balanceAt)
	}

	// No ledger row for the failed branch (4.8 invariant).
	var count int
	if err := f.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM transactions WHERE user_id = $1`, f.UserID).Scan(&count); err != nil {
		t.Fatalf("count transactions: %v", err)
	}
	if count != 0 {
		t.Errorf("transactions rows = %d, want 0 on the failed branch", count)
	}

	// The arrears gate flag is set (design 3.4).
	if !mr.Exists("user_arrears:" + fmt.Sprint(f.UserID)) {
		t.Error("user_arrears flag not set after a failed settlement")
	}
}

func TestRecordErrorWritesErrorRowWithoutLedger(t *testing.T) {
	f := seedSettleFixture(t, 1.0)
	settler, _, mr := newTestSettler(t, f.Pool)

	in := settleInput(t, f, 100, 0)
	in.Attempts = []repo.Attempt{
		{No: 1, ChannelID: f.ChannelID, Provider: "probe", UpstreamModel: "settle-model-v1", Status: "error", LatencyMs: 10},
	}
	logID, err := settler.RecordError(context.Background(), in, "connection refused")
	if err != nil {
		t.Fatalf("RecordError: %v", err)
	}

	var status, settlement *string
	var cost float64
	if err := f.Pool.QueryRow(context.Background(), `
		SELECT status, settlement, cost FROM usage_logs WHERE id = $1`, logID).
		Scan(&status, &settlement, &cost); err != nil {
		t.Fatalf("read usage log: %v", err)
	}
	if status == nil || *status != "error" {
		t.Errorf("status = %v, want error", status)
	}
	if settlement != nil {
		t.Errorf("settlement = %v, want NULL on an error row", *settlement)
	}
	if cost != 0 {
		t.Errorf("cost = %v, want 0", cost)
	}
	if got := balanceOf(t, f); got != 1.0 {
		t.Errorf("balance = %v, want untouched 1.0", got)
	}
	if mr.Exists("user_arrears:" + fmt.Sprint(f.UserID)) {
		t.Error("error path must not set the arrears flag")
	}
}

func TestSettleChatWritesPriceSnapshotAndMultiplier(t *testing.T) {
	f := seedSettleFixture(t, 10.0)
	settler, _, _ := newTestSettler(t, f.Pool)

	in := settleInput(t, f, 1_000_000, 0)
	in.SaleMultiplier = 2
	in.CostMultiplier = 1
	label := "晚高峰"
	in.RuleLabel = &label

	// 1M × 2 × 2 / 1e6 = 4 cost; upstream unchanged at 1.
	res, err := settler.SettleChat(context.Background(), in)
	if err != nil {
		t.Fatalf("SettleChat: %v", err)
	}
	if res.Status != billing.Settled || res.Cost != 4 {
		t.Fatalf("result = %+v, want settled cost 4", res)
	}

	var multiplier float64
	var snapshot struct {
		InputSale float64 `json:"input_sale"`
		InputCost float64 `json:"input_cost"`
		RuleLabel *string `json:"rule_label"`
	}
	var remark string
	if err := f.Pool.QueryRow(context.Background(), `
		SELECT price_multiplier, price_snapshot, remark FROM usage_logs JOIN transactions ON transactions.usage_log_id = usage_logs.id
		WHERE usage_logs.id = $1`, res.UsageLogID).Scan(&multiplier, &snapshot, &remark); err != nil {
		// The remark lives on the transactions row; re-read if the join shape drifted.
		t.Fatalf("read snapshot row: %v", err)
	}
	if multiplier != 2 || snapshot.InputSale != 2 || snapshot.InputCost != 1 || snapshot.RuleLabel == nil || *snapshot.RuleLabel != "晚高峰" {
		t.Errorf("multiplier = %v snapshot = %+v, want ×2 with the rule label frozen", multiplier, snapshot)
	}
	if remark != "settle-model · ×2 晚高峰" {
		t.Errorf("remark = %q, want 'settle-model · ×2 晚高峰' (design 3.4 step 7)", remark)
	}
}

// audit L1: a freeze-release failure after the settlement commit must not
// reach the caller as an error. runBuffered treats err != nil as total
// failure, so result + error together would drop an already-paid-for body
// behind a 500. Redis is killed before the settle: the success path's only
// Redis call is the post-commit release, so any release failure exercised
// here is exactly the audited case.
func TestSettleChatStillReturnsResultWhenReleaseFails(t *testing.T) {
	f := seedSettleFixture(t, 10.0)
	settler, _, mr := newTestSettler(t, f.Pool)

	mr.Close()

	res, err := settler.SettleChat(context.Background(), settleInput(t, f, 1_000_000, 1_000_000))
	if err != nil {
		t.Fatalf("SettleChat err = %v, want nil (release failure is log-only)", err)
	}
	if res.Status != billing.Settled || res.Cost != 6 || res.BalanceAfter != 4 {
		t.Errorf("result = %+v, want settled cost 6 balance 4", res)
	}
	if got := balanceOf(t, f); got != 4 {
		t.Errorf("balance = %v, want 4 (the deduct stands even though the release failed)", got)
	}
	// The money trail landed with the usage row in the same transaction.
	var count int
	if err := f.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM transactions WHERE user_id = $1`, f.UserID).Scan(&count); err != nil {
		t.Fatalf("count transactions: %v", err)
	}
	if count != 1 {
		t.Errorf("transactions rows = %d, want 1", count)
	}
}
