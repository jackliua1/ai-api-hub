// Package billing implements the pricing and settlement engine of design
// section 3.4. price.go is the pure pricing layer: time-window multiplier
// hits (4.11), the cost formulas with 6-decimal rounding, and the Redis
// cache that keeps rule reads multi-instance consistent (TTL 30s + DEL on
// admin writes).
package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/redis/go-redis/v9"
)

// priceRulesCacheKey holds the serialized active-rule set. Every instance
// reads the same key with the same TTL, so an admin write (Invalidate) takes
// effect everywhere within one TTL at worst (design 3.4 缓存 note: an
// in-process map would leave other instances stale).
const priceRulesCacheKey = "price_rules"

// priceRulesCacheTTL bounds staleness when an Invalidate call is lost.
const priceRulesCacheTTL = 30 * time.Second

// PriceRule is one row of price_rules (design section 4.11). StartTime and
// EndTime are wall-clock times of day (End may be before Start: the window
// crosses midnight); EffectiveFrom/To bound the calendar days it applies to.
type PriceRule struct {
	ID             int64
	ModelName      string
	Label          *string
	StartTime      time.Time
	EndTime        time.Time
	Weekdays       []int16 // 1=Mon … 7=Sun; nil = every day
	SaleMultiplier float64
	CostMultiplier float64
	EffectiveFrom  *time.Time
	EffectiveTo    *time.Time
	Status         string
}

// RuleLabel returns the display label flows and detail pages use; an unnamed
// rule degrades to 模型 · 时段 wording at the call site.
func (r PriceRule) RuleLabel() string {
	if r.Label != nil && *r.Label != "" {
		return *r.Label
	}
	return fmt.Sprintf("%s · %02d:%02d-%02d:%02d",
		r.ModelName, r.StartTime.Hour(), r.StartTime.Minute(),
		r.EndTime.Hour(), r.EndTime.Minute())
}

// MultiplierHit is the outcome of one rule lookup: the sale multiplier the
// request must use and the rule that produced it (nil when none hit — the
// multiplier is then exactly 1).
type MultiplierHit struct {
	Multiplier float64
	Rule       *PriceRule
}

// CostMultiplier is the purchase-side multiplier of the hit (1 with no rule);
// the sale and cost sides multiply independently (design 3.4).
func (h MultiplierHit) CostMultiplier() float64 {
	if h.Rule == nil {
		return 1
	}
	return h.Rule.CostMultiplier
}

// HitMultiplier resolves the multiplier in force at `now` for the caller's
// already-filtered rule set (the cache holds only status='on' rows).
//
// Determinism: rules are evaluated in ascending id order no matter how the
// caller ordered them — save-time validation rejects same-model overlaps
// (4.11), so the order is a defensive tiebreak that always resolves the same
// way on every instance. Windows are half-open [start, end): at the end
// instant the rule no longer applies, which keeps adjacent windows from
// double-hitting. Time-of-day is taken in UTC — the compose stack runs UTC
// end to end, and one agreed clock is what makes rules reproducible.
func HitMultiplier(now time.Time, rules []PriceRule) MultiplierHit {
	now = now.UTC()
	tod := now.Hour()*60 + now.Minute() // minutes since midnight
	weekday := int(now.Weekday())       // 0=Sun
	if weekday == 0 {
		weekday = 7 // design 4.11: 1=周一 … 7=周日
	}

	ordered := make([]PriceRule, len(rules))
	copy(ordered, rules)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })

	for i := range ordered {
		r := &ordered[i]
		if !weekdaysAllow(r.Weekdays, weekday) || !dateRangeAllows(r.EffectiveFrom, r.EffectiveTo, now) {
			continue
		}
		start := r.StartTime.Hour()*60 + r.StartTime.Minute()
		end := r.EndTime.Hour()*60 + r.EndTime.Minute()
		if windowContains(start, end, tod) {
			return MultiplierHit{Multiplier: r.SaleMultiplier, Rule: r}
		}
	}
	return MultiplierHit{Multiplier: 1}
}

// windowContains reports whether tod falls in [start, end), where end < start
// means the window crosses midnight (design 4.11: 23:00–02:00).
func windowContains(start, end, tod int) bool {
	if start == end {
		return false // an empty window matches nothing, whatever its intent
	}
	if start < end {
		return tod >= start && tod < end
	}
	return tod >= start || tod < end
}

// weekdaysAllow: nil = every day (design 4.11).
func weekdaysAllow(weekdays []int16, today int) bool {
	if len(weekdays) == 0 {
		return true
	}
	for _, d := range weekdays {
		if int(d) == today {
			return true
		}
	}
	return false
}

// dateRangeAllows: nil bounds are open-ended; bounds compare by calendar day.
func dateRangeAllows(from, to *time.Time, now time.Time) bool {
	if from != nil && nowBeforeDay(now, *from) {
		return false
	}
	if to != nil && nowAfterDay(now, *to) {
		return false
	}
	return true
}

func nowBeforeDay(now, bound time.Time) bool {
	y, m, d := now.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Before(dayStart(bound))
}

func nowAfterDay(now, bound time.Time) bool {
	y, m, d := now.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).After(dayStart(bound))
}

func dayStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// RoundMoney rounds to the 6-decimal money grid shared with the
// numeric(18,6) columns, so no ledger reconciliation can drift on invisible
// digits (design 3.4 step 3).
func RoundMoney(x float64) float64 {
	return math.Round(x*1e6) / 1e6
}

// Settlement is one priced call: what the customer pays, what the channel
// costs, and the margin between them — all already rounded.
type Settlement struct {
	Cost         float64
	UpstreamCost float64
	Profit       float64
}

// ComputeCost prices one call with the exact formulas of design 3.4:
//
//	cost          = round((prompt×input_sale  + completion×output_sale)  × saleMult / 1e6, 6)
//	upstream_cost = round((prompt×input_cost  + completion×output_cost)  × costMult / 1e6, 6)
//	profit        = cost − upstream_cost
//
// All unit prices are 元/百万tokens (design 5.6). Embeddings callers pass
// completionTokens = 0 and the formula degenerates correctly.
func ComputeCost(promptTokens, completionTokens int64,
	inputSale, outputSale, inputCost, outputCost, saleMult, costMult float64) Settlement {
	cost := RoundMoney((float64(promptTokens)*inputSale + float64(completionTokens)*outputSale) * saleMult / 1e6)
	upstream := RoundMoney((float64(promptTokens)*inputCost + float64(completionTokens)*outputCost) * costMult / 1e6)
	return Settlement{Cost: cost, UpstreamCost: upstream, Profit: RoundMoney(cost - upstream)}
}

// PriceRuleSource produces the active (status='on') rule set from durable
// storage; *repo.PriceRuleRepository is the production implementation.
type PriceRuleSource interface {
	ActiveRules(ctx context.Context) ([]PriceRule, error)
}

// cacheRedis is the slice of the Redis client the rule cache needs;
// *redis.Client is the production implementation and miniredis serves tests.
type cacheRedis interface {
	Get(ctx context.Context, key string) *redis.StringCmd
	Set(ctx context.Context, key string, value any, ttl time.Duration) *redis.StatusCmd
	Del(ctx context.Context, keys ...string) *redis.IntCmd
}

// RuleCache is the Redis-backed rule reader of design 3.4: GET price_rules,
// on miss fall back to the source and SETEX 30s, DEL on admin writes. The
// cache is authoritative for reads exactly one TTL long — long enough to
// absorb a hot path, short enough that a lost invalidation self-heals.
type RuleCache struct {
	rdb     cacheRedis
	source  PriceRuleSource
	decoder func([]byte) ([]PriceRule, error) // injectable for tests
}

// NewRuleCache builds the cache over a Redis client and a DB source.
func NewRuleCache(rdb *redis.Client, source PriceRuleSource) *RuleCache {
	c := &RuleCache{rdb: rdb, source: source}
	c.decoder = decodeRules
	return c
}

// ActiveRules returns the current rule set, cached or from the source.
func (c *RuleCache) ActiveRules(ctx context.Context) ([]PriceRule, error) {
	raw, err := c.rdb.Get(ctx, priceRulesCacheKey).Bytes()
	if err == nil {
		return c.decoder(raw)
	}
	if !errors.Is(err, redis.Nil) {
		return nil, fmt.Errorf("billing: read rule cache: %w", err)
	}

	rules, err := c.source.ActiveRules(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.store(ctx, rules); err != nil {
		// A failed cache write must not fail the request: the source already
		// produced the truth, and the next read retries the fill.
		return rules, nil
	}
	return rules, nil
}

// Invalidate drops the cached set (the admin write path calls this after
// every rule mutation).
func (c *RuleCache) Invalidate(ctx context.Context) error {
	if err := c.rdb.Del(ctx, priceRulesCacheKey).Err(); err != nil {
		return fmt.Errorf("billing: invalidate rule cache: %w", err)
	}
	return nil
}

// store serializes and caches one rule set with the shared TTL.
func (c *RuleCache) store(ctx context.Context, rules []PriceRule) error {
	raw, err := json.Marshal(rules)
	if err != nil {
		return fmt.Errorf("billing: encode rules: %w", err)
	}
	return c.rdb.Set(ctx, priceRulesCacheKey, raw, priceRulesCacheTTL).Err()
}

// decodeRules parses a cached set; a corrupt entry is treated as a miss by
// returning an error the caller may retry past.
func decodeRules(raw []byte) ([]PriceRule, error) {
	var rules []PriceRule
	if err := json.Unmarshal(raw, &rules); err != nil {
		return nil, fmt.Errorf("billing: decode cached rules: %w", err)
	}
	return rules, nil
}
