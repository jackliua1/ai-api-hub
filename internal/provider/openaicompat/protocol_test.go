package openaicompat_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/provider"
	"ai-api-hub/internal/provider/openaicompat"
)

func TestProtocolEndpointPaths(t *testing.T) {
	for _, tt := range []struct {
		name, base, target, want string
	}{
		{"root", "https://upstream.example/", protocol.AnthropicMessages, "https://upstream.example/v1/messages"},
		{"version", "https://upstream.example/v2/", protocol.Responses, "https://upstream.example/v2/responses"},
		{"prefix", "https://upstream.example/proxy/compatible-mode/v1", protocol.ChatCompletions, "https://upstream.example/proxy/compatible-mode/v1/chat/completions"},
		{"unversioned prefix", "https://upstream.example/proxy", protocol.Responses, "https://upstream.example/proxy/v1/responses"},
		{"full path", "https://upstream.example/proxy/v1/chat/completions", protocol.AnthropicMessages, "https://upstream.example/proxy/v1/messages"},
		{"full unversioned path", "https://upstream.example/proxy/chat/completions/", protocol.Responses, "https://upstream.example/proxy/responses"},
		{"query", "https://upstream.example/v1/messages?region=local#unused", protocol.ChatCompletions, "https://upstream.example/v1/chat/completions?region=local"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := openaicompat.Adapter{}.BuildRequest(context.Background(), &provider.UpstreamRequest{
				Model: "mapped", Body: []byte(`{"model":"public","messages":[{"role":"user","content":"hello"}]}`),
			}, &provider.Channel{BaseURL: tt.base, Protocol: tt.target, APIKey: "test-channel-key"})
			if err != nil {
				t.Fatal(err)
			}
			defer req.Body.Close()
			if got := req.URL.String(); got != tt.want {
				t.Fatalf("endpoint = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestProtocolCredentialsOverrideBothHeaderSources(t *testing.T) {
	for _, target := range []string{protocol.ChatCompletions, protocol.AnthropicMessages, protocol.Responses} {
		t.Run(target, func(t *testing.T) {
			req, err := openaicompat.Adapter{}.BuildRequest(context.Background(), &provider.UpstreamRequest{
				Model: "mapped", Stream: true,
				Body:         []byte(`{"model":"public","stream":true,"messages":[{"role":"user","content":"hello"}]}`),
				ExtraHeaders: map[string]string{"Authorization": "Bearer request-key", "X-Api-Key": "request-key"},
			}, &provider.Channel{
				BaseURL: "https://upstream.example/v1", Protocol: target, APIKey: "channel-key",
				ExtraHeaders: map[string]string{"Authorization": "Bearer static-key", "X-Api-Key": "static-key"},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer req.Body.Close()
			wantAuth, wantAPIKey := "Bearer channel-key", ""
			if target == protocol.AnthropicMessages {
				wantAuth, wantAPIKey = "", "channel-key"
				if req.Header.Get("Anthropic-Version") != "2023-06-01" {
					t.Fatal("Messages request has no default API version")
				}
			}
			if req.Header.Get("Authorization") != wantAuth || req.Header.Get("X-Api-Key") != wantAPIKey {
				t.Fatalf("unexpected credentials: Authorization=%q X-Api-Key=%q", req.Header.Get("Authorization"), req.Header.Get("X-Api-Key"))
			}
			raw, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			if doc["model"] != "mapped" || doc["stream"] != true {
				t.Fatalf("mapped request = %s", raw)
			}
			_, hasStreamOptions := doc["stream_options"]
			if hasStreamOptions != (target == protocol.ChatCompletions) {
				t.Fatalf("stream_options in %s request: %s", target, raw)
			}
		})
	}
}

func TestProtocolUsageRequiresCompleteSafeCounters(t *testing.T) {
	for _, tt := range []struct {
		name, body    string
		input, output int64
		valid         bool
	}{
		{"precise zero", `{"usage":{"prompt_tokens":0,"completion_tokens":0}}`, 0, 0, true},
		{"responses", `{"usage":{"input_tokens":120,"output_tokens":45}}`, 120, 45, true},
		{"cached messages", `{"usage":{"input_tokens":10,"output_tokens":3,"cache_read_input_tokens":90,"cache_creation_input_tokens":20}}`, 120, 3, true},
		{"missing output", `{"usage":{"input_tokens":120}}`, 0, 0, false},
		{"empty usage", `{"usage":{}}`, 0, 0, false},
		{"negative", `{"usage":{"prompt_tokens":-1,"completion_tokens":2}}`, 0, 0, false},
		{"oversized input", `{"usage":{"input_tokens":2147483648,"output_tokens":2}}`, 0, 0, false},
		{"oversized output", `{"usage":{"input_tokens":1,"output_tokens":2147483648}}`, 0, 0, false},
		{"cache exceeds storage", `{"usage":{"input_tokens":2147483647,"output_tokens":2,"cache_read_input_tokens":1}}`, 0, 0, false},
		{"cache overflow", `{"usage":{"input_tokens":9223372036854775807,"output_tokens":0,"cache_creation_input_tokens":1}}`, 0, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			usage, err := openaicompat.Adapter{}.ParseUsage(responseWithBody(http.StatusOK, tt.body))
			if (err == nil) != tt.valid {
				t.Fatalf("usage=%+v err=%v, want valid=%v", usage, err, tt.valid)
			}
			if tt.valid && (usage.PromptTokens != tt.input || usage.CompletionTokens != tt.output) {
				t.Fatalf("usage = %+v, want %d/%d", usage, tt.input, tt.output)
			}
		})
	}
}
