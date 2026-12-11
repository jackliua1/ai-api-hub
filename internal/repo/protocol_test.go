package repo_test

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"

	"ai-api-hub/internal/database"
	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/repo"
	"ai-api-hub/migrations"
)

func TestProtocolMigrationPreservesLegacyConfiguration(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	// Rebuild only this test's isolated schema with the pre-protocol migrations.
	if _, err := pool.Exec(ctx, `DROP SCHEMA repo_test CASCADE; CREATE SCHEMA repo_test`); err != nil {
		t.Fatalf("reset isolated schema: %v", err)
	}
	legacy := fstest.MapFS{}
	for _, name := range []string{"0001_init.sql", "0002_gateway_billing.sql", "0003_m3_operations.sql"} {
		body, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatalf("read legacy migration %s: %v", name, err)
		}
		legacy[name] = &fstest.MapFile{Data: body}
	}
	if err := database.RunMigrations(ctx, pool, legacy); err != nil {
		t.Fatalf("apply legacy migrations: %v", err)
	}
	providerID := seedProvider(t, pool)
	channelID := seedChannel(t, pool, providerID)
	seedModel(t, pool, "legacy-protocol-model", 2, 4)
	seedMapping(t, pool, channelID, "legacy-protocol-model", "legacy-upstream-model", 1, 2, 7, 250, true)
	if _, err := pool.Exec(ctx, `
		UPDATE channels SET extra_headers = '{"X-Legacy":"preserved"}'::jsonb,
		                    timeout_ms = 42000, rate_limit_rpm = 60 WHERE id = $1`, channelID); err != nil {
		t.Fatalf("configure legacy channel: %v", err)
	}

	for i := 0; i < 2; i++ {
		if err := database.RunMigrations(ctx, pool, migrations.FS); err != nil {
			t.Fatalf("apply protocol migration, run %d: %v", i+1, err)
		}
	}
	p, err := repo.NewProviderRepository(pool).GetByID(ctx, providerID)
	if err != nil {
		t.Fatalf("read migrated provider: %v", err)
	}
	if p.Protocol != protocol.ChatCompletions || p.Adapter != "openaicompat" || p.Name != "Probe Provider" {
		t.Errorf("migrated provider = %+v, want chat default and original configuration", p)
	}
	ch, err := repo.NewChannelRepository(pool).GetByID(ctx, channelID)
	if err != nil {
		t.Fatalf("read migrated channel: %v", err)
	}
	if ch.Protocol != "" || ch.ProviderID != providerID || ch.BaseURL != "https://upstream.example/v1" ||
		ch.APIKeyEncrypted != "sealed" || ch.Weight != 250 || ch.Priority != 7 || ch.TimeoutMs != 42000 ||
		ch.ExtraHeaders["X-Legacy"] != "preserved" || ch.RateLimitRPM == nil || *ch.RateLimitRPM != 60 {
		t.Errorf("migrated channel = %+v, want original configuration and inherited protocol", ch)
	}
	plan, err := repo.NewModelRouteRepository(pool).Route(ctx, "legacy-protocol-model")
	if err != nil || len(plan.Candidates) != 1 {
		t.Fatalf("legacy Route = %+v, error = %v", plan, err)
	}
	candidate := plan.Candidates[0]
	if candidate.Protocol != protocol.ChatCompletions || candidate.Adapter != "openaicompat" ||
		candidate.UpstreamModel != "legacy-upstream-model" || candidate.InputCost != 1 || candidate.OutputCost != 2 {
		t.Errorf("legacy candidate = %+v", candidate)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations WHERE version = '0004_upstream_protocols'`).Scan(&count); err != nil || count != 1 {
		t.Errorf("protocol migration count = %d, error = %v, want one applied version", count, err)
	}
}

func TestProtocolConstraints(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	providerID := seedProvider(t, pool)
	channelID := seedChannel(t, pool, providerID)

	for _, wireProtocol := range []string{protocol.ChatCompletions, protocol.AnthropicMessages, protocol.Responses} {
		if _, err := pool.Exec(ctx, `UPDATE providers SET protocol = $2 WHERE id = $1`, providerID, wireProtocol); err != nil {
			t.Errorf("valid provider protocol %q rejected: %v", wireProtocol, err)
		}
		if _, err := pool.Exec(ctx, `UPDATE channels SET protocol = $2 WHERE id = $1`, channelID, wireProtocol); err != nil {
			t.Errorf("valid channel protocol %q rejected: %v", wireProtocol, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE channels SET protocol = '' WHERE id = $1`, channelID); err != nil {
		t.Errorf("inherited channel protocol rejected: %v", err)
	}

	for _, tc := range []struct {
		name, query, constraint string
		id                      int64
		values                  []string
	}{
		{"provider", `UPDATE providers SET protocol = $2 WHERE id = $1`, "providers_protocol_check", providerID,
			[]string{"", "unknown", "CHAT_COMPLETIONS", " responses ", "anthropic"}},
		{"channel", `UPDATE channels SET protocol = $2 WHERE id = $1`, "channels_protocol_check", channelID,
			[]string{"unknown", "CHAT_COMPLETIONS", " responses ", "inherit"}},
	} {
		for _, value := range tc.values {
			_, err := pool.Exec(ctx, tc.query, tc.id, value)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != tc.constraint {
				t.Errorf("%s protocol %q error = %v, want CHECK %s", tc.name, value, err, tc.constraint)
			}
		}
	}
}
