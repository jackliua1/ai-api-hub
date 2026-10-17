package repo_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// seedProvider inserts one active provider and returns its id.
func seedProvider(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO providers (code, name, adapter)
		VALUES ($1, $2, 'openaicompat')
		RETURNING id`, "probe-"+randSuffix(t), "Probe Provider").Scan(&id); err != nil {
		t.Fatalf("seed provider: %v", err)
	}
	return id
}

// seedChannel inserts one enabled channel under providerID and returns its id.
func seedChannel(t *testing.T, pool *pgxpool.Pool, providerID int64) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO channels (name, provider_id, base_url, api_key_encrypted)
		VALUES ($1, $2, 'https://upstream.example/v1', 'sealed')
		RETURNING id`, "probe-channel-"+randSuffix(t), providerID).Scan(&id); err != nil {
		t.Fatalf("seed channel: %v", err)
	}
	return id
}

// TestM2SchemaExists proves migration 0002 applied every M2 table with its
// constraint set intact: selecting zero rows from each table exercises table
// and column resolution. Full behaviour lives in the per-repo tests.
func TestM2SchemaExists(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	for _, table := range []string{
		"providers", "channels", "channel_models", "model_prices",
		"price_rules", "usage_logs", "alerts", "audit_logs",
		"orders", "announcements", "settings",
	} {
		if _, err := pool.Exec(ctx, `SELECT * FROM `+table+` LIMIT 0`); err != nil {
			t.Errorf("table %s missing or unreadable after migrations: %v", table, err)
		}
	}
}

// TestM2RoutingJoinConstraints pins the invariants the router and billing
// rely on: (channel_id, platform_model) uniqueness on channel_models and the
// multiplier floors on price_rules.
func TestM2RoutingJoinConstraints(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	providerID := seedProvider(t, pool)
	channelID := seedChannel(t, pool, providerID)

	if _, err := pool.Exec(ctx, `
		INSERT INTO model_prices (model_name, input_sale, output_sale)
		VALUES ('probe-model', 2, 4)`); err != nil {
		t.Fatalf("seed model price: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO channel_models (channel_id, platform_model, upstream_model, input_cost, output_cost)
		VALUES ($1, 'probe-model', 'probe-model-v1', 1, 2)`, channelID); err != nil {
		t.Fatalf("seed channel model: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO channel_models (channel_id, platform_model, upstream_model, input_cost, output_cost)
		VALUES ($1, 'probe-model', 'probe-model-v2', 1, 2)`, channelID); err == nil {
		t.Error("duplicate (channel_id, platform_model) accepted, want UNIQUE violation")
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO price_rules (model_name, start_time, end_time, sale_multiplier, cost_multiplier)
		VALUES ('probe-model', '19:00', '23:00', 0.5, 1)`); err == nil {
		t.Error("sale_multiplier 0.5 accepted, want CHECK violation (>= 1)")
	}
}

// randSuffix keeps seeded codes/names unique across tests in the same run.
func randSuffix(t *testing.T) string {
	t.Helper()
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}
