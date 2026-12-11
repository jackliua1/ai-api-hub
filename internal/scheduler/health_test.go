// health_test.go: the health inspection tick end to end against miniredis +
// a real PostgreSQL schema (testdb) — a channel above the failure threshold
// drops to auto_disabled, the alert row lands open, and the configured webhook
// receives the pushed JSON (设计 4.13: 落库后推送). Skips without a database.
package scheduler_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/scheduler"
	"ai-api-hub/internal/testdb"
	"ai-api-hub/internal/webhook"
)

// noProbe never recovers a channel: this test only exercises the trip path.
type noProbe struct{}

func (noProbe) Test(context.Context, int64) (bool, int64, error) {
	return false, 0, nil
}

// staticHealthSettings pins the tunables NewHealthInspector reads per tick;
// the production implementation is the admin settings Reader.
type staticHealthSettings struct {
	failPct   int
	minSample int
}

func (s staticHealthSettings) ChannelFailRatePct(context.Context) int  { return s.failPct }
func (s staticHealthSettings) ChannelProbeSamples(context.Context) int { return s.minSample }

func TestHealthInspectionTripsAlertsAndPushesWebhook(t *testing.T) {
	pool := testdb.Pool(t, "scheduler_health_test")
	ctx := context.Background()

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	providers := repo.NewProviderRepository(pool)
	p, err := providers.Create(ctx, repo.CreateProviderInput{Code: "health", Name: "Health Vendor", Adapter: "openaicompat"})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	channels := repo.NewChannelRepository(pool)
	ch, err := channels.Create(ctx, repo.CreateChannelInput{
		Name: "flaky", ProviderID: p.ID, BaseURL: "https://upstream.example/v1",
		APIKeyEncrypted: "sealed", Weight: 100, Priority: 100, TimeoutMs: 30000,
	})
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}

	// Breaker window (the gateway writes these): 10 fails of 12 in the
	// current minute — 83% > 50% with 12 ≥ minSample 10.
	minute := time.Now().Unix() / 60
	if err := rdb.Set(ctx, fmt.Sprintf("breaker:%d:fail:%d", ch.ID, minute), 10, 0).Err(); err != nil {
		t.Fatalf("seed breaker fails: %v", err)
	}
	if err := rdb.Set(ctx, fmt.Sprintf("breaker:%d:total:%d", ch.ID, minute), 12, 0).Err(); err != nil {
		t.Fatalf("seed breaker totals: %v", err)
	}

	// The fake robot records the pushed payload.
	type robotAlert struct {
		Level   string `json:"level"`
		Message string `json:"message"`
	}
	var pushed []robotAlert
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var a robotAlert
		_ = json.Unmarshal(body, &a)
		pushed = append(pushed, a)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	inspector := scheduler.NewHealthInspector(rdb, pool, noProbe{},
		staticHealthSettings{failPct: 50, minSample: 10}, webhook.NewAlertPusher(ts.URL))
	tripped, recovered, err := inspector.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if tripped != 1 || recovered != 0 {
		t.Fatalf("Inspect = tripped %d / recovered %d, want 1/0", tripped, recovered)
	}

	got, err := channels.GetByID(ctx, ch.ID)
	if err != nil {
		t.Fatalf("reload channel: %v", err)
	}
	if got.Status != repo.ChannelStatusAutoDisabled {
		t.Errorf("channel status = %q, want auto_disabled", got.Status)
	}

	var level, status string
	if err := pool.QueryRow(ctx, `
		SELECT level, status FROM alerts WHERE source_type = 'channel' AND source_id = $1`, ch.ID).
		Scan(&level, &status); err != nil {
		t.Fatalf("read alert row: %v", err)
	}
	if level != "warning" || status != "open" {
		t.Errorf("alert row = %s/%s, want warning/open", level, status)
	}

	if len(pushed) != 1 {
		t.Fatalf("webhook pushes = %d, want 1 (after the alerts row)", len(pushed))
	}
	if pushed[0].Level != "warning" {
		t.Errorf("pushed level = %q, want warning", pushed[0].Level)
	}
	if want := "渠道 flaky 近 5 分钟失败率 10/12，已自动停用"; pushed[0].Message != want {
		t.Errorf("pushed message = %q, want %q", pushed[0].Message, want)
	}

	// A second inspection does not re-raise: the tripped channel now sits in
	// the recovery branch (probe says no), and the open alert row keeps the
	// dedup key until a resolve flips it.
	if _, _, err := inspector.Inspect(ctx); err != nil {
		t.Fatalf("second Inspect: %v", err)
	}
	if len(pushed) != 1 {
		t.Errorf("webhook pushes after second tick = %d, want still 1", len(pushed))
	}
}

// TestHealthInspectionSettingsTakeEffect pins the M3 wiring: the tick reads
// channel_fail_rate_pct / channel_probe_samples instead of the compile-time
// 50/10. Two rounds, because the tunables are per-tick globals:
//
//	round 1 — a tightened fail_pct (20%) trips a 25% channel the defaults
//	          would spare;
//	round 2 — a raised min_sample (20) spares a 58% channel the defaults
//	          would have tripped.
func TestHealthInspectionSettingsTakeEffect(t *testing.T) {
	pool := testdb.Pool(t, "scheduler_health_test")
	ctx := context.Background()

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	providers := repo.NewProviderRepository(pool)
	p, err := providers.Create(ctx, repo.CreateProviderInput{Code: "health", Name: "Health Vendor", Adapter: "openaicompat"})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	channels := repo.NewChannelRepository(pool)
	seed := func(name string) repo.Channel {
		ch, err := channels.Create(ctx, repo.CreateChannelInput{
			Name: name, ProviderID: p.ID, BaseURL: "https://upstream.example/v1",
			APIKeyEncrypted: "sealed", Weight: 100, Priority: 100, TimeoutMs: 30000,
		})
		if err != nil {
			t.Fatalf("create channel %s: %v", name, err)
		}
		return ch
	}
	// The window sums five minute buckets; seed only the current one so the
	// fixture counts are the totals the assertions quote.
	seedBreaker := func(chID int64, fails, total int64) {
		t.Helper()
		minute := time.Now().Unix() / 60
		if err := rdb.Set(ctx, fmt.Sprintf("breaker:%d:fail:%d", chID, minute), fails, 0).Err(); err != nil {
			t.Fatalf("seed breaker fails: %v", err)
		}
		if err := rdb.Set(ctx, fmt.Sprintf("breaker:%d:total:%d", chID, minute), total, 0).Err(); err != nil {
			t.Fatalf("seed breaker totals: %v", err)
		}
	}
	status := func(chID int64) string {
		t.Helper()
		got, err := channels.GetByID(ctx, chID)
		if err != nil {
			t.Fatalf("reload channel %d: %v", chID, err)
		}
		return got.Status
	}

	// Round 1: fail_pct from settings.
	tight := seed("tight")
	seedBreaker(tight.ID, 3, 12) // 25% — under the default 50%, over 20%
	inspector := scheduler.NewHealthInspector(rdb, pool, noProbe{},
		staticHealthSettings{failPct: 20, minSample: 10}, nil)
	tripped, recovered, err := inspector.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect round 1: %v", err)
	}
	if tripped != 1 || recovered != 0 {
		t.Fatalf("round 1 = tripped %d / recovered %d, want 1/0", tripped, recovered)
	}
	if got := status(tight.ID); got != repo.ChannelStatusAutoDisabled {
		t.Errorf("tight status = %q, want auto_disabled (fail_pct 20 from settings)", got)
	}

	// Round 2: probe_samples from settings.
	sparse := seed("sparse")
	seedBreaker(sparse.ID, 7, 12) // 58% — over the default rate, but ...
	inspector = scheduler.NewHealthInspector(rdb, pool, noProbe{},
		staticHealthSettings{failPct: 50, minSample: 20}, nil)
	tripped, recovered, err = inspector.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect round 2: %v", err)
	}
	if tripped != 0 || recovered != 0 {
		t.Fatalf("round 2 = tripped %d / recovered %d, want 0/0", tripped, recovered)
	}
	if got := status(sparse.ID); got != repo.ChannelStatusEnabled {
		t.Errorf("sparse status = %q, want enabled (min_sample 20 > 12 samples)", got)
	}
}
