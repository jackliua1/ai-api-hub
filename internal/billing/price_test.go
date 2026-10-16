package billing_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/billing"
)

// rule builds a PriceRule with the daily window and multipliers given; every
// other field is "always applies".
func rule(id int64, model, start, end string, saleMult, costMult float64) billing.PriceRule {
	return billing.PriceRule{
		ID:             id,
		ModelName:      model,
		StartTime:      mustClock(start),
		EndTime:        mustClock(end),
		SaleMultiplier: saleMult,
		CostMultiplier: costMult,
		Status:         "on",
	}
}

func mustClock(hhmm string) time.Time {
	t, err := time.Parse("15:04", hhmm)
	if err != nil {
		panic(err)
	}
	return t
}

// at builds the request-arrival instant: 2026-10-16 is a Friday.
func at(day time.Weekday, hour, minute int) time.Time {
	// 2026-10-11 is a Sunday; walk forward to the requested weekday.
	base := time.Date(2026, 10, 11, hour, minute, 0, 0, time.UTC)
	offset := (int(day) - int(time.Sunday) + 7) % 7
	return base.AddDate(0, 0, offset)
}

func multiplier(t *testing.T, now time.Time, rules []billing.PriceRule) billing.MultiplierHit {
	t.Helper()
	return billing.HitMultiplier(now, rules)
}

func TestHitMultiplierNoRules(t *testing.T) {
	hit := multiplier(t, at(time.Friday, 20, 0), nil)
	if hit.Multiplier != 1 || hit.Rule != nil {
		t.Errorf("hit = %+v, want multiplier 1 with no rule", hit)
	}
}

func TestHitMultiplierInsideAndOutsideWindow(t *testing.T) {
	rules := []billing.PriceRule{rule(1, "deepseek-chat", "19:00", "23:00", 2, 1)}

	if hit := multiplier(t, at(time.Friday, 20, 0), rules); hit.Multiplier != 2 || hit.Rule == nil {
		t.Errorf("inside window hit = %+v, want ×2", hit)
	}
	if hit := multiplier(t, at(time.Friday, 18, 59), rules); hit.Multiplier != 1 {
		t.Errorf("before window hit = %+v, want ×1", hit)
	}
	// Half-open window: [start, end) — end instant belongs to no rule.
	if hit := multiplier(t, at(time.Friday, 23, 0), rules); hit.Multiplier != 1 {
		t.Errorf("at end instant hit = %+v, want ×1 (half-open window)", hit)
	}
	if hit := multiplier(t, at(time.Friday, 19, 0), rules); hit.Multiplier != 2 {
		t.Errorf("at start instant hit = %+v, want ×2", hit)
	}
}

func TestHitMultiplierCrossesMidnight(t *testing.T) {
	rules := []billing.PriceRule{rule(1, "m", "23:00", "02:00", 2, 1)}

	if hit := multiplier(t, at(time.Friday, 23, 59), rules); hit.Multiplier != 2 {
		t.Errorf("23:59 hit = %+v, want ×2 (window crosses midnight)", hit)
	}
	if hit := multiplier(t, at(time.Saturday, 0, 0), rules); hit.Multiplier != 2 {
		t.Errorf("00:00 hit = %+v, want ×2", hit)
	}
	if hit := multiplier(t, at(time.Saturday, 1, 59), rules); hit.Multiplier != 2 {
		t.Errorf("01:59 hit = %+v, want ×2", hit)
	}
	if hit := multiplier(t, at(time.Saturday, 2, 0), rules); hit.Multiplier != 1 {
		t.Errorf("02:00 hit = %+v, want ×1 (end exclusive)", hit)
	}
	if hit := multiplier(t, at(time.Friday, 22, 59), rules); hit.Multiplier != 1 {
		t.Errorf("22:59 hit = %+v, want ×1", hit)
	}
}

func TestHitMultiplierWeekdayFilter(t *testing.T) {
	// weekdays {1} = Monday only.
	r := rule(1, "m", "00:00", "23:59", 2, 1)
	r.Weekdays = []int16{1}

	if hit := multiplier(t, at(time.Monday, 12, 0), []billing.PriceRule{r}); hit.Multiplier != 2 {
		t.Errorf("monday hit = %+v, want ×2", hit)
	}
	if hit := multiplier(t, at(time.Tuesday, 12, 0), []billing.PriceRule{r}); hit.Multiplier != 1 {
		t.Errorf("tuesday hit = %+v, want ×1", hit)
	}

	// nil weekdays = every day.
	r2 := rule(2, "m", "00:00", "23:59", 3, 1)
	if hit := multiplier(t, at(time.Sunday, 12, 0), []billing.PriceRule{r2}); hit.Multiplier != 3 {
		t.Errorf("sunday hit = %+v, want ×3", hit)
	}
}

func TestHitMultiplierEffectiveDateRange(t *testing.T) {
	r := rule(1, "m", "00:00", "23:59", 2, 1)
	from := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC) // Monday
	to := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)   // Friday
	r.EffectiveFrom, r.EffectiveTo = &from, &to
	rules := []billing.PriceRule{r}

	if hit := multiplier(t, at(time.Wednesday, 12, 0), rules); hit.Multiplier != 2 {
		t.Errorf("in-range hit = %+v, want ×2", hit)
	}
	if hit := multiplier(t, at(time.Saturday, 12, 0), rules); hit.Multiplier != 1 {
		t.Errorf("after range hit = %+v, want ×1", hit)
	}
	// Open-ended ranges: NULL bound = unlimited on that side.
	rules[0].EffectiveTo = nil
	if hit := multiplier(t, at(time.Saturday, 12, 0), rules); hit.Multiplier != 2 {
		t.Errorf("open-ended hit = %+v, want ×2", hit)
	}
}

func TestHitMultiplierFirstMatchWins(t *testing.T) {
	// Overlaps are rejected at save time; the read side is still
	// deterministic: lowest id wins.
	overlapping := []billing.PriceRule{
		rule(7, "m", "00:00", "23:59", 5, 1),
		rule(3, "m", "00:00", "23:59", 9, 1),
	}
	if hit := multiplier(t, at(time.Friday, 12, 0), overlapping); hit.Rule == nil || hit.Rule.ID != 3 {
		t.Errorf("hit = %+v, want rule id 3 (lowest id first)", hit)
	}
}

func TestComputeCostFormulas(t *testing.T) {
	// 1500 prompt @ 2 元/M + 500 completion @ 4 元/M, no rule: 0.003 + 0.002.
	s := billing.ComputeCost(1500, 500, 2, 4, 1, 2, 1, 1)
	if s.Cost != 0.005 {
		t.Errorf("cost = %v, want 0.005", s.Cost)
	}
	if s.UpstreamCost != 0.0025 {
		t.Errorf("upstream = %v, want 0.0025", s.UpstreamCost)
	}
	if s.Profit != 0.0025 {
		t.Errorf("profit = %v, want 0.0025", s.Profit)
	}

	// ×2 sale multiplier doubles the sale side only (design 3.4:
	// cost_multiplier independent).
	s = billing.ComputeCost(1_000_000, 0, 2, 4, 1, 2, 2, 1)
	if s.Cost != 4 {
		t.Errorf("cost = %v, want 4 (1M × 2 × 2/1e6)", s.Cost)
	}
	if s.UpstreamCost != 1 {
		t.Errorf("upstream = %v, want 1", s.UpstreamCost)
	}

	// Six-decimal rounding: 1 token @ 0.0000015 元/M would be 1.5e-12 → 0.
	s = billing.ComputeCost(1, 1, 2, 4, 1, 2, 1, 1)
	if s.Cost != 0.000006 { // (2+4)/1e6 rounded to 6 decimals
		t.Errorf("cost = %v, want 0.000006", s.Cost)
	}
}

// fakeSource stands in for the DB rule repository behind the cache.
type fakeSource struct {
	rules []billing.PriceRule
	err   error
	calls int
}

func (f *fakeSource) ActiveRules(context.Context) ([]billing.PriceRule, error) {
	f.calls++
	return f.rules, f.err
}

func newTestRedis(t *testing.T) (*redis.Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client, mr
}

func TestRuleCacheMissFallsBackToSource(t *testing.T) {
	client, _ := newTestRedis(t)
	src := &fakeSource{rules: []billing.PriceRule{rule(1, "m", "19:00", "23:00", 2, 1)}}
	cache := billing.NewRuleCache(client, src)

	got, err := cache.ActiveRules(context.Background())
	if err != nil {
		t.Fatalf("ActiveRules: %v", err)
	}
	if len(got) != 1 || got[0].ID != 1 || src.calls != 1 {
		t.Errorf("rules = %+v calls = %d, want one source call returning one rule", got, src.calls)
	}

	// Second read is served from Redis: the source is not consulted again.
	if _, err := cache.ActiveRules(context.Background()); err != nil {
		t.Fatalf("second ActiveRules: %v", err)
	}
	if src.calls != 1 {
		t.Errorf("source calls = %d, want 1 (second read from cache)", src.calls)
	}
}

func TestRuleCacheInvalidateForcesReload(t *testing.T) {
	client, _ := newTestRedis(t)
	src := &fakeSource{rules: []billing.PriceRule{rule(1, "m", "19:00", "23:00", 2, 1)}}
	cache := billing.NewRuleCache(client, src)

	if _, err := cache.ActiveRules(context.Background()); err != nil {
		t.Fatalf("first: %v", err)
	}
	src.rules = []billing.PriceRule{rule(1, "m", "19:00", "23:00", 2, 1), rule(2, "m2", "00:00", "23:59", 3, 1)}
	if err := cache.Invalidate(context.Background()); err != nil {
		t.Fatalf("Invalidate: %v", err)
	}
	got, err := cache.ActiveRules(context.Background())
	if err != nil {
		t.Fatalf("after invalidate: %v", err)
	}
	if len(got) != 2 || src.calls != 2 {
		t.Errorf("rules = %d source calls = %d, want fresh read after invalidation", len(got), src.calls)
	}
}

func TestRuleCacheSourceErrorPropagates(t *testing.T) {
	client, _ := newTestRedis(t)
	src := &fakeSource{err: errors.New("db down")}
	cache := billing.NewRuleCache(client, src)

	if _, err := cache.ActiveRules(context.Background()); err == nil {
		t.Error("source error swallowed by the cache, want propagation")
	}
}
