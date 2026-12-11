package openaicompat_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"ai-api-hub/internal/provider"
	"ai-api-hub/internal/provider/openaicompat"
)

func TestRegistryResolvesAdapter(t *testing.T) {
	a, err := provider.Get("openaicompat")
	if err != nil {
		t.Fatalf("Get(openaicompat): %v", err)
	}
	if a.Name() != "openaicompat" {
		t.Errorf("adapter name = %q", a.Name())
	}
	if _, err := provider.Get("no-such-adapter"); err == nil {
		t.Error("unknown adapter resolved, want error")
	}
}

func TestChatCompletionsURLVariants(t *testing.T) {
	tests := []struct{ base, want string }{
		{"https://api.deepseek.com", "https://api.deepseek.com/v1/chat/completions"},
		{"https://api.deepseek.com/v1", "https://api.deepseek.com/v1/chat/completions"},
		{"https://api.deepseek.com/v1/", "https://api.deepseek.com/v1/chat/completions"},
		{"https://api.deepseek.com/v1/chat/completions", "https://api.deepseek.com/v1/chat/completions"},
		{"https://api.deepseek.com/", "https://api.deepseek.com/v1/chat/completions"},
	}
	for _, tt := range tests {
		req := buildRequest(t, tt.base, "", nil)
		if got := req.URL.String(); got != tt.want {
			t.Errorf("base %q → %q, want %q", tt.base, got, tt.want)
		}
	}
}

func TestBuildRequestHeadersAndModelRewrite(t *testing.T) {
	channelHeaders := map[string]string{"X-Channel": "channel-value"}
	reqHeaders := map[string]string{"X-Channel": "request-wins", "X-Request": "yes"}
	req := buildRequest(t, "https://api.x.com", "sk-vendor-secret", channelHeaders, reqHeaders)

	if got := req.Header.Get("Authorization"); got != "Bearer sk-vendor-secret" {
		t.Errorf("Authorization = %q, want the bearer vendor key", got)
	}
	if got := req.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := req.Header.Get("Accept"); got != "application/json" {
		t.Errorf("non-stream Accept = %q", got)
	}
	if got := req.Header.Get("X-Channel"); got != "request-wins" {
		t.Errorf("X-Channel = %q, want the per-request header to win", got)
	}
	if got := req.Header.Get("X-Request"); got != "yes" {
		t.Errorf("X-Request = %q", got)
	}

	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("body not json: %v (%s)", err, body)
	}
	if doc["model"] != "upstream-model" {
		t.Errorf("model = %v, want the rewritten upstream name", doc["model"])
	}
	if doc["messages"] == nil {
		t.Error("messages field lost in the rewrite")
	}
}

func TestBuildRequestStreamAccept(t *testing.T) {
	a := openaicompat.Adapter{}
	req, err := a.BuildRequest(context.Background(), &provider.UpstreamRequest{
		Model:  "m",
		Body:   []byte(`{"model":"x","messages":[{"role":"user","content":"hi"}]}`),
		Stream: true,
	}, &provider.Channel{BaseURL: "https://api.x.com", APIKey: "k"})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if got := req.Header.Get("Accept"); got != "text/event-stream" {
		t.Errorf("stream Accept = %q, want text/event-stream", got)
	}
}

func TestParseUsage(t *testing.T) {
	body := `{"id":"x","choices":[],"usage":{"prompt_tokens":1500,"completion_tokens":320}}`
	resp := responseWithBody(http.StatusOK, body)

	usage, err := openaicompat.Adapter{}.ParseUsage(resp)
	if err != nil {
		t.Fatalf("ParseUsage: %v", err)
	}
	if usage.PromptTokens != 1500 || usage.CompletionTokens != 320 {
		t.Errorf("usage = %+v, want 1500/320", usage)
	}
}

func TestParseUsageRejectsMissingUsageAndUpstreamError(t *testing.T) {
	a := openaicompat.Adapter{}
	if _, err := a.ParseUsage(
		responseWithBody(http.StatusOK, `{"id":"x","choices":[]}`)); err == nil {
		t.Error("body without usage parsed, want error (estimation fallback)")
	}
	if _, err := a.ParseUsage(
		responseWithBody(http.StatusBadGateway, `{"error":{"message":"boom"}}`)); err == nil {
		t.Error("upstream error body parsed, want error")
	}
}

// --- helpers ---------------------------------------------------------------

func buildRequest(t *testing.T, baseURL, apiKey string, headerSets ...map[string]string) *http.Request {
	t.Helper()
	a := openaicompat.Adapter{}
	var merged provider.UpstreamRequest
	merged = provider.UpstreamRequest{
		Model: "upstream-model",
		Body:  []byte(`{"model":"platform-model","messages":[{"role":"user","content":"hi"}]}`),
	}
	for _, set := range headerSets {
		if merged.ExtraHeaders == nil {
			merged.ExtraHeaders = map[string]string{}
		}
		for k, v := range set {
			merged.ExtraHeaders[k] = v
		}
	}
	req, err := a.BuildRequest(context.Background(), &merged, &provider.Channel{
		BaseURL: baseURL, APIKey: apiKey,
	})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	return req
}

func responseWithBody(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}
