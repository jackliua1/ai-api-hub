package repo_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/repo"
)

// seedModel inserts one on-sale model with prices and returns nothing; tests
// re-seed per case because testPool gives each package run a fresh schema but
// tests inside one run share it.
func seedModel(t *testing.T, pool *pgxpool.Pool, name string, inputSale, outputSale float64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO model_prices (model_name, input_sale, output_sale) VALUES ($1, $2, $3)`,
		name, inputSale, outputSale); err != nil {
		t.Fatalf("seed model %s: %v", name, err)
	}
}

// seedMapping wires model→channel with the given cost/priority/weight and
// enabled flag.
func seedMapping(t *testing.T, pool *pgxpool.Pool, channelID int64, model, upstream string, inCost, outCost float64, priority, weight int, enabled bool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`UPDATE channels SET priority = $2, weight = $3 WHERE id = $1`,
		channelID, priority, weight); err != nil {
		t.Fatalf("seed channel priority: %v", err)
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO channel_models (channel_id, platform_model, upstream_model, input_cost, output_cost, enabled)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		channelID, model, upstream, inCost, outCost, enabled); err != nil {
		t.Fatalf("seed mapping %s→%s: %v", model, upstream, err)
	}
}

func TestRouteOrdersCandidatesByPriority(t *testing.T) {
	pool := testPool(t)
	providerA := seedProvider(t, pool)
	providerB := seedProvider(t, pool)
	chHigh := seedChannel(t, pool, providerA) // priority 10
	chMid := seedChannel(t, pool, providerB)  // priority 15
	chLow := seedChannel(t, pool, providerA)  // priority 20
	seedModel(t, pool, "route-model", 2, 4)
	seedMapping(t, pool, chHigh, "route-model", "rm-v1", 1, 2, 10, 100, true)
	seedMapping(t, pool, chMid, "route-model", "rm-b", 1.5, 3, 15, 100, true)
	seedMapping(t, pool, chLow, "route-model", "rm-v1", 1, 2, 20, 100, true)

	repo2 := repo.NewModelRouteRepository(pool)
	plan, err := repo2.Route(context.Background(), "route-model")
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if plan.Price.InputSale != 2 || plan.Price.OutputSale != 4 {
		t.Errorf("price = %+v, want input 2 / output 4", plan.Price)
	}
	gotIDs := []int64{plan.Candidates[0].ChannelID, plan.Candidates[1].ChannelID, plan.Candidates[2].ChannelID}
	wantIDs := []int64{chHigh, chMid, chLow}
	if gotIDs[0] != wantIDs[0] || gotIDs[1] != wantIDs[1] || gotIDs[2] != wantIDs[2] {
		t.Errorf("candidates order = %v, want %v (priority ASC)", gotIDs, wantIDs)
	}

	// The winning candidate carries its mapping and channel fields verbatim.
	top := plan.Candidates[0]
	if top.UpstreamModel != "rm-v1" || top.InputCost != 1 || top.OutputCost != 2 ||
		top.ProviderID != providerA || top.Weight != 100 || top.TimeoutMs != 30000 {
		t.Errorf("top candidate = %+v, want rm-v1 mapping fields", top)
	}
}

func TestRouteAppliesAllFilters(t *testing.T) {
	pool := testPool(t)
	providerA := seedProvider(t, pool)
	providerB := seedProvider(t, pool)
	chA1 := seedChannel(t, pool, providerA)
	chB1 := seedChannel(t, pool, providerB)
	seedModel(t, pool, "filter-model", 2, 4)
	seedMapping(t, pool, chA1, "filter-model", "fm-a", 1, 2, 10, 100, true)
	seedMapping(t, pool, chB1, "filter-model", "fm-b", 1, 2, 20, 100, true)
	repo2 := repo.NewModelRouteRepository(pool)

	// Pausing provider B removes its channel (design 4.12: paused excludes all).
	if _, err := pool.Exec(context.Background(),
		`UPDATE providers SET status = 'paused' WHERE id = $1`, providerB); err != nil {
		t.Fatalf("pause provider: %v", err)
	}
	plan, err := repo2.Route(context.Background(), "filter-model")
	if err != nil {
		t.Fatalf("Route after provider pause: %v", err)
	}
	if len(plan.Candidates) != 1 || plan.Candidates[0].ChannelID != chA1 {
		t.Errorf("candidates after provider pause = %+v, want only channel %d", plan.Candidates, chA1)
	}

	// auto_disabled removes the channel too (design 3.2 filter).
	if _, err := pool.Exec(context.Background(),
		`UPDATE channels SET status = 'auto_disabled' WHERE id = $1`, chA1); err != nil {
		t.Fatalf("auto-disable channel: %v", err)
	}
	plan, err = repo2.Route(context.Background(), "filter-model")
	if err != nil {
		t.Fatalf("Route after auto-disable: %v", err)
	}
	if len(plan.Candidates) != 0 {
		t.Errorf("candidates after auto-disable = %+v, want none", plan.Candidates)
	}

	// Recover the channel, then disable the mapping itself (4.5: enabled=false).
	if _, err := pool.Exec(context.Background(),
		`UPDATE channels SET status = 'enabled' WHERE id = $1`, chA1); err != nil {
		t.Fatalf("re-enable channel: %v", err)
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE channel_models SET enabled = false WHERE channel_id = $1`, chA1); err != nil {
		t.Fatalf("disable mapping: %v", err)
	}
	plan, err = repo2.Route(context.Background(), "filter-model")
	if err != nil {
		t.Fatalf("Route after mapping disable: %v", err)
	}
	if len(plan.Candidates) != 0 {
		t.Errorf("candidates after mapping disable = %+v, want none", plan.Candidates)
	}
}

func TestRouteModelNotFoundAndOffSale(t *testing.T) {
	pool := testPool(t)
	repo2 := repo.NewModelRouteRepository(pool)

	if _, err := repo2.Route(context.Background(), "no-such-model"); !errors.Is(err, repo.ErrModelNotFound) {
		t.Errorf("unknown model err = %v, want ErrModelNotFound", err)
	}

	provider := seedProvider(t, pool)
	ch := seedChannel(t, pool, provider)
	seedModel(t, pool, "offsale-model", 2, 4)
	seedMapping(t, pool, ch, "offsale-model", "om", 1, 2, 10, 100, true)
	if _, err := pool.Exec(context.Background(),
		`UPDATE model_prices SET status = 'off' WHERE model_name = 'offsale-model'`); err != nil {
		t.Fatalf("delist model: %v", err)
	}
	if _, err := repo2.Route(context.Background(), "offsale-model"); !errors.Is(err, repo.ErrModelOffSale) {
		t.Errorf("off-sale model err = %v, want ErrModelOffSale", err)
	}
}

func TestRouteCarriesExtraHeadersAndNullableRPM(t *testing.T) {
	pool := testPool(t)
	provider := seedProvider(t, pool)
	ch := seedChannel(t, pool, provider)
	seedModel(t, pool, "headers-model", 2, 4)
	seedMapping(t, pool, ch, "headers-model", "hm", 1, 2, 10, 100, true)
	if _, err := pool.Exec(context.Background(),
		`UPDATE channels SET extra_headers = '{"X-Custom":"1"}'::jsonb, rate_limit_rpm = 600 WHERE id = $1`, ch); err != nil {
		t.Fatalf("set extra headers: %v", err)
	}

	plan, err := repo.NewModelRouteRepository(pool).Route(context.Background(), "headers-model")
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if len(plan.Candidates) != 1 {
		t.Fatalf("candidates = %d, want 1", len(plan.Candidates))
	}
	c := plan.Candidates[0]
	if c.ExtraHeaders["X-Custom"] != "1" {
		t.Errorf("extra_headers = %v, want X-Custom=1", c.ExtraHeaders)
	}
	if c.RateLimitRPM == nil || *c.RateLimitRPM != 600 {
		t.Errorf("rate_limit_rpm = %v, want 600", c.RateLimitRPM)
	}
}

func TestRouteResolvesChannelProtocol(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	providerID := seedProvider(t, pool)
	inheritedID := seedChannel(t, pool, providerID)
	overrideID := seedChannel(t, pool, providerID)
	seedModel(t, pool, "protocol-model", 2, 4)
	seedMapping(t, pool, inheritedID, "protocol-model", "upstream-inherited", 1, 2, 10, 100, true)
	seedMapping(t, pool, overrideID, "protocol-model", "upstream-override", 1, 2, 20, 100, true)
	if _, err := pool.Exec(ctx, `UPDATE channels SET protocol = $2 WHERE id = $1`, overrideID, protocol.Responses); err != nil {
		t.Fatalf("set channel override: %v", err)
	}

	routes := repo.NewModelRouteRepository(pool)
	assertProtocols := func(inherited, override string) {
		t.Helper()
		plan, err := routes.Route(ctx, "protocol-model")
		if err != nil {
			t.Fatalf("Route: %v", err)
		}
		if len(plan.Candidates) != 2 {
			t.Fatalf("candidates = %d, want 2", len(plan.Candidates))
		}
		for i, want := range []string{inherited, override} {
			if got := plan.Candidates[i].Protocol; got != want {
				t.Errorf("candidate %d protocol = %q, want %q", i, got, want)
			}
			if got := plan.Candidates[i].Adapter; got != "openaicompat" {
				t.Errorf("candidate %d adapter = %q, want openaicompat", i, got)
			}
		}
	}

	assertProtocols(protocol.ChatCompletions, protocol.Responses)
	if _, err := pool.Exec(ctx, `UPDATE providers SET protocol = $2 WHERE id = $1`, providerID, protocol.AnthropicMessages); err != nil {
		t.Fatalf("change provider default: %v", err)
	}
	assertProtocols(protocol.AnthropicMessages, protocol.Responses)
	if _, err := pool.Exec(ctx, `UPDATE channels SET protocol = '' WHERE id = $1`, overrideID); err != nil {
		t.Fatalf("clear channel override: %v", err)
	}
	assertProtocols(protocol.AnthropicMessages, protocol.AnthropicMessages)
}
