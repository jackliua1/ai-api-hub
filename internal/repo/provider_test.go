package repo_test

import (
	"context"
	"testing"

	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/repo"
)

func TestProviderProtocolCRUD(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	providers := repo.NewProviderRepository(pool)

	created, err := providers.Create(ctx, repo.CreateProviderInput{
		Code: "protocol-provider", Name: "Protocol Provider", Adapter: "openaicompat",
	})
	if err != nil {
		t.Fatalf("Create legacy input: %v", err)
	}
	if created.Protocol != protocol.ChatCompletions || created.Adapter != "openaicompat" {
		t.Fatalf("legacy input protocol/adapter = %q/%q", created.Protocol, created.Adapter)
	}

	for _, wireProtocol := range []string{protocol.AnthropicMessages, protocol.Responses, ""} {
		updated, err := providers.Update(ctx, created.ID, repo.UpdateProviderInput{
			Name: created.Name, Adapter: created.Adapter, Protocol: wireProtocol, Status: repo.ProviderStatusActive,
		})
		if err != nil {
			t.Fatalf("Update protocol %q: %v", wireProtocol, err)
		}
		want := wireProtocol
		if want == "" {
			want = protocol.ChatCompletions
		}
		if updated.Protocol != want || updated.Adapter != created.Adapter {
			t.Errorf("updated protocol/adapter = %q/%q, want %q/%q", updated.Protocol, updated.Adapter, want, created.Adapter)
		}
		byID, err := providers.GetByID(ctx, created.ID)
		if err != nil || byID.Protocol != want {
			t.Fatalf("GetByID protocol = %q, error = %v, want %q", byID.Protocol, err, want)
		}
		rows, err := providers.List(ctx)
		if err != nil || len(rows) != 1 || rows[0].Protocol != want {
			t.Fatalf("List = %+v, error = %v, want one provider with protocol %q", rows, err, want)
		}
		counts, err := providers.ListWithCounts(ctx)
		if err != nil || len(counts) != 1 || counts[0].Protocol != want {
			t.Fatalf("ListWithCounts = %+v, error = %v, want protocol %q", counts, err, want)
		}
		paused, err := providers.UpdateStatus(ctx, created.ID, repo.ProviderStatusPaused)
		if err != nil || paused.Protocol != want {
			t.Fatalf("UpdateStatus protocol = %q, error = %v, want %q", paused.Protocol, err, want)
		}
	}

	for _, wireProtocol := range []string{protocol.ChatCompletions, protocol.AnthropicMessages, protocol.Responses} {
		p, err := providers.Create(ctx, repo.CreateProviderInput{
			Code: wireProtocol, Name: wireProtocol, Adapter: "openaicompat", Protocol: wireProtocol,
		})
		if err != nil || p.Protocol != wireProtocol || p.Adapter != "openaicompat" {
			t.Errorf("Create protocol %q = %+v, error = %v", wireProtocol, p, err)
		}
	}
}
