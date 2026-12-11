package repo

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SalesPrice is the on-sale price row of one platform model (design 4.6).
type SalesPrice struct {
	ModelName  string
	InputSale  float64
	OutputSale float64
	Status     string
}

// ChannelCandidate is one routable (channel × model mapping) pair with the
// channel and provider fields the gateway needs to place an upstream call —
// the result row of the routing hot path (design 3.2 step 1).
type ChannelCandidate struct {
	ChannelID       int64
	ProviderID      int64
	ProviderCode    string
	Adapter         string // providers.adapter: which internal/provider implements it
	Protocol        string // resolved channel override or provider default
	BaseURL         string
	APIKeyEncrypted string
	UpstreamModel   string
	InputCost       float64
	OutputCost      float64
	Weight          int
	Priority        int
	TimeoutMs       int
	RateLimitRPM    *int
	ExtraHeaders    map[string]string
}

// RoutePlan is what one Route call returns: the model's sale price plus its
// candidate channels ordered by priority ASC. An empty Candidates slice means
// the model is on sale but no channel can currently serve it (the gateway
// answers 50300 no_available_channel).
type RoutePlan struct {
	Price      SalesPrice
	Candidates []ChannelCandidate
}

// ModelRouteRepository answers "which channels can serve this model right
// now" — the query the router runs once per gateway request (design 3.2).
type ModelRouteRepository struct {
	pool *pgxpool.Pool
}

// NewModelRouteRepository binds the repository to a connection pool.
func NewModelRouteRepository(pool *pgxpool.Pool) *ModelRouteRepository {
	return &ModelRouteRepository{pool: pool}
}

// Route resolves one platform model to its sale price and filtered candidate
// channels, ordered by priority ASC then channel id.
//
// Filters of design 3.2 step 1: model_prices.status='on' (off → ErrModelOffSale,
// missing → ErrModelNotFound), channel_models.enabled, channels.status='enabled'
// (disabled and auto_disabled both excluded), providers.status='active'
// (paused cooperation excludes every channel beneath it).
//
// Runtime exclusions (circuit breaker, per-channel throttle) are Redis state
// and stay in internal/gateway — this query returns the persisted candidate
// set only.
func (r *ModelRouteRepository) Route(ctx context.Context, model string) (RoutePlan, error) {
	// The sale price must exist and be on sale before any channel matters
	// (design 3.2 step 0: 非法模型不进路由).
	var price SalesPrice
	err := r.pool.QueryRow(ctx, `
		SELECT model_name, input_sale, output_sale, status
		FROM model_prices WHERE model_name = $1`, model).
		Scan(&price.ModelName, &price.InputSale, &price.OutputSale, &price.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return RoutePlan{}, fmt.Errorf("%w: %s", ErrModelNotFound, model)
	}
	if err != nil {
		return RoutePlan{}, fmt.Errorf("repo: route price %s: %w", model, err)
	}
	if price.Status != "on" {
		return RoutePlan{}, fmt.Errorf("%w: %s is %s", ErrModelOffSale, model, price.Status)
	}

	rows, err := r.pool.Query(ctx, `
		SELECT ch.id, ch.provider_id, p.code, p.adapter, COALESCE(NULLIF(ch.protocol, ''), p.protocol),
		       ch.base_url, ch.api_key_encrypted, cm.upstream_model, cm.input_cost, cm.output_cost,
		       ch.weight, ch.priority, ch.timeout_ms, ch.rate_limit_rpm, ch.extra_headers
		FROM channel_models cm
		JOIN channels ch ON ch.id = cm.channel_id
		JOIN providers p ON p.id = ch.provider_id
		WHERE cm.platform_model = $1
		  AND cm.enabled = true
		  AND ch.status = 'enabled'
		  AND p.status = 'active'
		ORDER BY ch.priority ASC, ch.id ASC`, model)
	if err != nil {
		return RoutePlan{}, fmt.Errorf("repo: route candidates %s: %w", model, err)
	}
	defer rows.Close()

	plan := RoutePlan{Price: price, Candidates: []ChannelCandidate{}}
	for rows.Next() {
		var c ChannelCandidate
		if err := rows.Scan(
			&c.ChannelID, &c.ProviderID, &c.ProviderCode, &c.Adapter, &c.Protocol, &c.BaseURL, &c.APIKeyEncrypted,
			&c.UpstreamModel, &c.InputCost, &c.OutputCost,
			&c.Weight, &c.Priority, &c.TimeoutMs, &c.RateLimitRPM, &c.ExtraHeaders,
		); err != nil {
			return RoutePlan{}, fmt.Errorf("repo: scan route candidate %s: %w", model, err)
		}
		plan.Candidates = append(plan.Candidates, c)
	}
	if err := rows.Err(); err != nil {
		return RoutePlan{}, fmt.Errorf("repo: iterate route candidates %s: %w", model, err)
	}
	return plan, nil
}
