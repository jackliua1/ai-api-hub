// router.go: channel selection of design section 3.2. The selector answers
// "which channels can serve this model", the picker walks them:
//
//	优先级 ASC 分组 → 组内 weight 加权随机（灰度，而非永远命中最大权重）
//	→ 熔断中的渠道直接跳过 → 渠道限速超限顺延下一个（不算故障、不喂熔断）
//
// The iterator hands out candidates one at a time so the proxy can fail over
// lazily and stop as soon as a channel succeeds.
package gateway

import (
	"context"
	"errors"
	"log/slog"
	"math/rand"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/repo"
)

// RouteSelector loads the persisted routing plan for one model.
type RouteSelector struct {
	routes *repo.ModelRouteRepository
}

// NewRouteSelector builds the selector over the routing repository.
func NewRouteSelector(routes *repo.ModelRouteRepository) *RouteSelector {
	return &RouteSelector{routes: routes}
}

// Plan resolves the model; the repo sentinels pass through:
// ErrModelNotFound/ErrModelOffSale → 404 model_not_found, zero candidates →
// 50300 no_available_channel at the handler.
func (s *RouteSelector) Plan(ctx context.Context, model string) (repo.RoutePlan, error) {
	plan, err := s.routes.Route(ctx, model)
	if errors.Is(err, repo.ErrModelNotFound) || errors.Is(err, repo.ErrModelOffSale) {
		return repo.RoutePlan{}, apperr.New(apperr.CodeNotFound).
			WithMessage("模型不存在或已下架").
			WithOpenAICode("model_not_found").
			WithCause(err)
	}
	if err != nil {
		return repo.RoutePlan{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return plan, nil
}

// BreakerGate is the runtime breaker check; *Breaker is the production
// implementation, tests substitute fakes.
type BreakerGate interface {
	Allow(ctx context.Context, channelID int64) (bool, error)
}

// ThrottleGate is the channel RPM check; *ChannelThrottle is production.
type ThrottleGate interface {
	AllowChannel(ctx context.Context, channelID int64, rpm *int) bool
}

// Picker walks a plan's candidates: lowest priority group first, weighted
// random within a group, breaker-open and throttled channels silently
// bypassed (bypass is not a failure and never feeds the breaker — the caller
// only records outcomes for candidates it actually tried).
type Picker struct {
	breaker  BreakerGate
	throttle ThrottleGate

	// weighted draws go through this indirection for deterministic tests.
	weightedPick func(weights []int64) int
}

// NewPicker builds the picker over the runtime gates.
func NewPicker(breaker BreakerGate, throttle ThrottleGate) *Picker {
	return &Picker{breaker: breaker, throttle: throttle, weightedPick: weightedRandomIndex}
}

// Iterate returns the candidate iterator for one request. The skip set is
// owned by the iterator: every handed-out (or bypassed) candidate is added,
// so calling Next repeatedly walks the whole plan exactly once.
func (p *Picker) Iterate(ctx context.Context, plan repo.RoutePlan, skip map[int64]bool) func() (repo.ChannelCandidate, bool) {
	if skip == nil {
		skip = map[int64]bool{}
	}
	return func() (repo.ChannelCandidate, bool) {
		for {
			remaining := make([]repo.ChannelCandidate, 0, len(plan.Candidates))
			for _, c := range plan.Candidates {
				if !skip[c.ChannelID] {
					remaining = append(remaining, c)
				}
			}
			if len(remaining) == 0 {
				return repo.ChannelCandidate{}, false
			}

			// Lowest priority value wins (design 4.4: 越小越优先); ties are
			// broken by the weighted draw within the group.
			minPriority := remaining[0].Priority
			for _, c := range remaining[1:] {
				if c.Priority < minPriority {
					minPriority = c.Priority
				}
			}
			group := make([]repo.ChannelCandidate, 0, len(remaining))
			weights := make([]int64, 0, len(remaining))
			for _, c := range remaining {
				if c.Priority == minPriority {
					group = append(group, c)
					weights = append(weights, int64(c.Weight))
				}
			}
			chosen := group[p.weightedPick(weights)]

			skip[chosen.ChannelID] = true // consumed whether or not we hand it out

			// Audit L2: Allow returning (true, err) means fail-open — a
			// Redis hiccup must not skip the channel. Skip only when the
			// gate says closed; the error is logged, the attempt proceeds.
			if ok, err := p.breaker.Allow(ctx, chosen.ChannelID); err != nil {
				slog.Warn("gateway: breaker check failed, failing open",
					"channel_id", chosen.ChannelID, "error", err)
			} else if !ok {
				continue // breaker open: silently bypass (bypass never feeds the breaker)
			}
			if !p.throttle.AllowChannel(ctx, chosen.ChannelID, chosen.RateLimitRPM) {
				continue // over its upstream budget: 顺延下一个,不喂熔断 (design 5.4)
			}
			return chosen, true
		}
	}
}

// weightedRandomIndex picks an index with probability weight[i]/Σweight.
// Weights are CHECKed positive at the column level; a zero/missing sum falls
// back to index 0.
func weightedRandomIndex(weights []int64) int {
	var total int64
	for _, w := range weights {
		if w > 0 {
			total += w
		}
	}
	if total == 0 {
		return 0
	}
	draw := rand.Int63n(total)
	for i, w := range weights {
		if w <= 0 {
			continue
		}
		if draw < w {
			return i
		}
		draw -= w
	}
	return len(weights) - 1
}
