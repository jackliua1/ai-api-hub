package openai_test

// The M2 acceptance drill of design section 9: 拔掉一家上游可自动切换, and
// concurrent hammering never drives a balance below zero.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ai-api-hub/internal/crypto"
	"ai-api-hub/internal/repo"
)

func timeNowUnix() int64 { return time.Now().UnixNano() }

func mustSeal(t *testing.T) string {
	t.Helper()
	sealed, err := crypto.Seal(encryptKey, "sk-vendor-b")
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	return sealed
}

var _ = sha256.Sum256

func TestFailoverSwitchesToSecondProvider(t *testing.T) {
	w := newWorld(t)

	// Vendor A always fails with 500; vendor B serves fine.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer dead.Close()
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"from B"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":10}}`))
	}))
	defer live.Close()

	userID, key := w.seedUpstream(t, 10.0, dead.URL)

	// Wire a second channel on another provider for the same model.
	ctx := context.Background()
	suffix := fmt.Sprint(timeNowUnix())
	var providerID, channelID int64
	if err := w.pool.QueryRow(ctx, `
		INSERT INTO providers (code, name, adapter) VALUES ($1, 'Vendor B', 'openaicompat') RETURNING id`,
		"prov-b-"+suffix).Scan(&providerID); err != nil {
		t.Fatalf("seed provider B: %v", err)
	}
	sealed := mustSeal(t)
	if err := w.pool.QueryRow(ctx, `
		INSERT INTO channels (name, provider_id, base_url, api_key_encrypted, priority, timeout_ms)
		VALUES ('ch-b', $1, $2, $3, 200, 5000) RETURNING id`,
		providerID, live.URL, sealed).Scan(&channelID); err != nil {
		t.Fatalf("seed channel B: %v", err)
	}
	if _, err := w.pool.Exec(ctx, `
		INSERT INTO channel_models (channel_id, platform_model, upstream_model, input_cost, output_cost)
		VALUES ($1, 'e2e-model', 'e2e-model-b', 1.5, 3)`, channelID); err != nil {
		t.Fatalf("seed mapping B: %v", err)
	}

	rec := w.chat(t, key, `{"model":"e2e-model","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s, want success via channel B", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"from B"`) {
		t.Errorf("body = %s, want vendor B's completion", rec.Body.String())
	}

	// The attempt trail proves the switch: channel A failed, B served
	// (design 3.2: 每次上游调用（含失败的尝试）都写入 attempts).
	var attempts []repo.Attempt
	var channelIDLogged *int64
	var cost, upstreamCost, profit float64
	var rawAttempts []byte
	if err := w.pool.QueryRow(ctx, `
		SELECT channel_id, cost, upstream_cost, profit, attempts FROM usage_logs WHERE user_id = $1`, userID).
		Scan(&channelIDLogged, &cost, &upstreamCost, &profit, &rawAttempts); err != nil {
		t.Fatalf("read usage log: %v", err)
	}
	if err := json.Unmarshal(rawAttempts, &attempts); err != nil {
		t.Fatalf("decode attempts: %v", err)
	}
	if len(attempts) != 2 || attempts[0].Status != "error" || attempts[1].Status != "ok" {
		t.Fatalf("attempts = %+v, want [error A, ok B]", attempts)
	}
	if channelIDLogged == nil || *channelIDLogged != channelID {
		t.Errorf("usage_logs.channel_id = %v, want the winning channel %d (design 3.2: 记实际使用渠道)", channelIDLogged, channelID)
	}
	// Sale cost uses the MODEL prices (same on every channel): 100×2/1e6 + 10×4/1e6.
	if cost != 0.00024 {
		t.Errorf("cost = %v, want 0.00024 (model sale prices)", cost)
	}
	// The purchase side uses the WINNING channel's prices: 100×1.5/1e6 + 10×3/1e6
	// — 渠道级成本, the reason failover stats stay honest (design 3.4).
	if upstreamCost != 0.00018 {
		t.Errorf("upstream_cost = %v, want 0.00018 (channel B's purchase prices)", upstreamCost)
	}
	if profit != 0.00006 {
		t.Errorf("profit = %v, want 0.00006", profit)
	}
}

func TestConcurrentHammerNeverDrainsBelowZero(t *testing.T) {
	w := newWorld(t)

	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":0}}`))
	}))
	defer vendor.Close()

	// Balance 0.02 covers the pre-deduct estimate (0.0184: the 1024-token
	// input floor + default 4096 output budget), while each real call costs
	// exactly 1000×2/1e6 = 0.002. Twenty concurrent callers: the freeze lets
	// exactly ONE through, nobody goes negative.
	userID, key := w.seedUpstream(t, 0.02, vendor.URL)

	var ok, blocked, limited atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := w.chat(t, key, `{"model":"e2e-model","messages":[{"role":"user","content":"hi"}]}`)
			switch rec.Code {
			case http.StatusOK:
				ok.Add(1)
			case http.StatusPaymentRequired:
				blocked.Add(1)
			case http.StatusTooManyRequests:
				limited.Add(1) // the concurrency guard (default 5) is doing its job
			default:
				t.Errorf("unexpected status %d body %s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
	if ok.Load()+blocked.Load()+limited.Load() != 20 {
		t.Errorf("outcomes = %d/%d/%d, want all 20 accounted for",
			ok.Load(), blocked.Load(), limited.Load())
	}

	// The freeze narrows the racing window (设计承认并发突发可穿透冻结窗口),
	// the atomic deduct is the hard wall: at most 0.02/0.002 = 10 calls can
	// ever settle, the balance can never go below zero, and every successful
	// settle reconciles with the ledger.
	final := balanceOf(t, w.pool, userID)
	if final < 0 {
		t.Errorf("balance = %v, want >= 0 (design §10 超扣对策 violated)", final)
	}
	if ok.Load() == 0 {
		t.Errorf("ok=%d, want at least one success", ok.Load())
	}
	// float64 arithmetic on 6-decimal money needs an epsilon, not ==.
	want := 0.02 - 0.002*float64(ok.Load())
	if diff := final - want; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("balance = %v, want %v (0.02 − 0.002×%d settles)", final, want, ok.Load())
	}
	if ok.Load() > 10 {
		t.Errorf("ok=%d, want ≤ 10 (the atomic deduct walls at balance 0)", ok.Load())
	}

	// The ledger reconciles: 0.02 + Σ amount == final (design 4.8 invariant).
	var sum float64
	if err := w.pool.QueryRow(context.Background(),
		`SELECT COALESCE(SUM(amount), 0) FROM transactions WHERE user_id = $1`, userID).Scan(&sum); err != nil {
		t.Fatalf("sum ledger: %v", err)
	}
	if diff := (sum + 0.02) - final; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("0.02 + Σ = %v, balance = %v, want equal (design 4.8 invariant)", sum+0.02, final)
	}
}
