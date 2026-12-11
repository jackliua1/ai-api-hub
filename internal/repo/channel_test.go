package repo_test

import (
	"context"
	"errors"
	"testing"

	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/repo"
)

func TestChannelProtocolCRUDAndInheritance(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	providerID := seedProvider(t, pool)
	if _, err := pool.Exec(ctx, `UPDATE providers SET protocol = $2 WHERE id = $1`, providerID, protocol.AnthropicMessages); err != nil {
		t.Fatalf("set provider protocol: %v", err)
	}
	channels := repo.NewChannelRepository(pool)

	created, err := channels.Create(ctx, repo.CreateChannelInput{
		Name: "protocol-channel", ProviderID: providerID, BaseURL: "https://upstream.example/v1",
		APIKeyEncrypted: "sealed-original", Weight: 100, Priority: 100, TimeoutMs: 30000,
	})
	if err != nil {
		t.Fatalf("Create legacy input: %v", err)
	}
	if created.Protocol != "" {
		t.Fatalf("stored protocol = %q, want empty inheritance", created.Protocol)
	}
	resolved, err := channels.ProtocolFor(ctx, created.ID)
	if err != nil || resolved != protocol.AnthropicMessages {
		t.Fatalf("inherited protocol = %q, error = %v", resolved, err)
	}
	adapter, err := channels.AdapterFor(ctx, created.ID)
	if err != nil || adapter != "openaicompat" {
		t.Fatalf("AdapterFor = %q, error = %v, want openaicompat", adapter, err)
	}

	for _, tc := range []struct {
		name, protocol, sealedKey, wantKey, wantResolved string
	}{
		{"override without key rotation", protocol.Responses, "", "sealed-original", protocol.Responses},
		{"override with key rotation", protocol.ChatCompletions, "sealed-rotated", "sealed-rotated", protocol.ChatCompletions},
		{"clear override", "", "", "sealed-rotated", protocol.AnthropicMessages},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updated, err := channels.Update(ctx, created.ID, repo.UpdateChannelInput{
				Name: created.Name, BaseURL: created.BaseURL, Protocol: tc.protocol,
				APIKeyEncrypted: tc.sealedKey, Weight: 100, Priority: 100, TimeoutMs: 30000,
				Status: repo.ChannelStatusEnabled,
			})
			if err != nil {
				t.Fatalf("Update: %v", err)
			}
			if updated.Protocol != tc.protocol || updated.APIKeyEncrypted != tc.wantKey {
				t.Errorf("protocol/key = %q/%q, want %q/%q", updated.Protocol, updated.APIKeyEncrypted, tc.protocol, tc.wantKey)
			}
			byID, err := channels.GetByID(ctx, created.ID)
			if err != nil || byID.Protocol != tc.protocol {
				t.Fatalf("GetByID protocol = %q, error = %v", byID.Protocol, err)
			}
			resolved, err := channels.ProtocolFor(ctx, created.ID)
			if err != nil || resolved != tc.wantResolved {
				t.Errorf("ProtocolFor = %q, error = %v, want %q", resolved, err, tc.wantResolved)
			}
			rows, err := channels.List(ctx)
			if err != nil || len(rows) != 1 || rows[0].Protocol != tc.protocol {
				t.Fatalf("List = %+v, error = %v", rows, err)
			}
			rows, err = channels.ListByProvider(ctx, providerID)
			if err != nil || len(rows) != 1 || rows[0].Protocol != tc.protocol {
				t.Fatalf("ListByProvider = %+v, error = %v", rows, err)
			}
			disabled, err := channels.UpdateStatus(ctx, created.ID, repo.ChannelStatusDisabled)
			if err != nil || disabled.Protocol != tc.protocol {
				t.Fatalf("UpdateStatus protocol = %q, error = %v", disabled.Protocol, err)
			}
		})
	}

	if _, err := channels.ProtocolFor(ctx, created.ID+1000); !errors.Is(err, repo.ErrNotFound) {
		t.Errorf("ProtocolFor missing error = %v, want ErrNotFound", err)
	}
	for _, wireProtocol := range []string{protocol.ChatCompletions, protocol.AnthropicMessages, protocol.Responses} {
		ch, err := channels.Create(ctx, repo.CreateChannelInput{
			Name: wireProtocol, ProviderID: providerID, Protocol: wireProtocol, BaseURL: created.BaseURL,
			APIKeyEncrypted: "sealed", Weight: 100, Priority: 100, TimeoutMs: 30000,
		})
		if err != nil || ch.Protocol != wireProtocol {
			t.Errorf("Create protocol %q = %+v, error = %v", wireProtocol, ch, err)
		}
	}
}
