package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ai-api-hub/internal/crypto"
	"ai-api-hub/internal/protocol"
	_ "ai-api-hub/internal/provider/openaicompat"
	"ai-api-hub/internal/repo"
	adminsvc "ai-api-hub/internal/service/admin"
)

type probeObservation struct {
	method, path, authorization, apiKey, version, extraHeader string
	body                                                      map[string]json.RawMessage
	err                                                       error
}

func TestChannelTesterUsesResolvedProtocol(t *testing.T) {
	pool := testdbPool(t)
	ctx := context.Background()
	observed := make(chan probeObservation, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := probeObservation{
			method: r.Method, path: r.URL.Path, authorization: r.Header.Get("Authorization"),
			apiKey: r.Header.Get("X-Api-Key"), version: r.Header.Get("Anthropic-Version"), extraHeader: r.Header.Get("X-Probe"),
		}
		request.err = json.NewDecoder(r.Body).Decode(&request.body)
		observed <- request
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()

	masterKey := []byte("0123456789abcdef0123456789abcdef")
	sealed, err := crypto.Seal(masterKey, "probe-test-key")
	if err != nil {
		t.Fatalf("seal test key: %v", err)
	}
	p, err := repo.NewProviderRepository(pool).Create(ctx, repo.CreateProviderInput{
		Code: "probe-provider", Name: "Probe Provider", Adapter: "openaicompat",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	ch, err := repo.NewChannelRepository(pool).Create(ctx, repo.CreateChannelInput{
		Name: "Probe Channel", ProviderID: p.ID, BaseURL: upstream.URL, APIKeyEncrypted: sealed,
		Weight: 100, Priority: 100, TimeoutMs: 2000, ExtraHeaders: map[string]string{"X-Probe": "preserved"},
	})
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	tester := adminsvc.NewChannelTester(pool, masterKey)

	for _, tc := range []struct {
		name, providerProtocol, channelProtocol, resolved, path string
	}{
		{"legacy default", protocol.ChatCompletions, "", protocol.ChatCompletions, "/v1/chat/completions"},
		{"inherit messages", protocol.AnthropicMessages, "", protocol.AnthropicMessages, "/v1/messages"},
		{"inherit responses", protocol.Responses, "", protocol.Responses, "/v1/responses"},
		{"override chat", protocol.AnthropicMessages, protocol.ChatCompletions, protocol.ChatCompletions, "/v1/chat/completions"},
		{"override messages", protocol.Responses, protocol.AnthropicMessages, protocol.AnthropicMessages, "/v1/messages"},
		{"override responses", protocol.ChatCompletions, protocol.Responses, protocol.Responses, "/v1/responses"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, `UPDATE providers SET protocol = $2 WHERE id = $1`, p.ID, tc.providerProtocol); err != nil {
				t.Fatalf("set provider protocol: %v", err)
			}
			if _, err := pool.Exec(ctx, `UPDATE channels SET protocol = $2 WHERE id = $1`, ch.ID, tc.channelProtocol); err != nil {
				t.Fatalf("set channel protocol: %v", err)
			}
			probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			result, err := tester.Test(probeCtx, ch.ID)
			if err != nil || !result.OK {
				t.Fatalf("Test = %+v, error = %v", result, err)
			}
			request := <-observed
			if request.err != nil {
				t.Fatalf("decode probe body: %v", request.err)
			}
			if request.method != http.MethodPost || request.path != tc.path || request.extraHeader != "preserved" {
				t.Errorf("request method/path/header = %q/%q/%q, want POST/%s/preserved", request.method, request.path, request.extraHeader, tc.path)
			}
			if string(request.body["model"]) != `"probe"` {
				t.Errorf("model = %s, want probe", request.body["model"])
			}
			if tc.resolved == protocol.AnthropicMessages {
				if request.apiKey != "probe-test-key" || request.authorization != "" || request.version != "2023-06-01" {
					t.Error("messages probe did not use Anthropic authentication and version")
				}
			} else if request.authorization != "Bearer probe-test-key" || request.apiKey != "" {
				t.Error("OpenAI probe did not use bearer authentication")
			}
			if tc.resolved == protocol.Responses {
				if string(request.body["max_output_tokens"]) != "1" || len(request.body["input"]) == 0 || len(request.body["messages"]) != 0 {
					t.Errorf("responses probe body = %+v, want input and one max_output_token", request.body)
				}
			} else if string(request.body["max_tokens"]) != "1" || len(request.body["messages"]) == 0 {
				t.Errorf("chat/messages probe body = %+v, want messages and one max_token", request.body)
			}
		})
	}

	for _, table := range []string{"usage_logs", "transactions"} {
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&count); err != nil || count != 0 {
			t.Errorf("probe wrote %d %s rows, error = %v, want no metering or ledger effects", count, table, err)
		}
	}
}
