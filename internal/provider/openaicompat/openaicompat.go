// Package openaicompat is the generic OpenAI-compatible adapter (design
// section 3.3): base_url + bearer key + model rewrite covers DeepSeek, Qwen
// (DashScope compatible mode), Kimi/Moonshot, Zhipu, Doubao (Ark), MiniMax
// and the rest of the domestic compatible endpoints — onboarding a vendor is
// three rows of configuration, not an adapter.
package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"ai-api-hub/internal/provider"
)

// Adapter implements provider.Adapter for OpenAI-compatible chat endpoints.
type Adapter struct{}

// Name matches the providers.adapter column value.
func (Adapter) Name() string { return "openaicompat" }

func init() { provider.Register(Adapter{}) }

// BuildRequest assembles POST {base}/chat/completions with the mapped model
// name rewritten into the client's body. The body is re-encoded only around
// the `model` field — every other field (including stream_options injected
// by the gateway) passes through untouched.
func (Adapter) BuildRequest(ctx context.Context, in *provider.UpstreamRequest, ch *provider.Channel) (*http.Request, error) {
	if ch == nil {
		return nil, fmt.Errorf("openaicompat: nil channel")
	}
	if in == nil || in.Model == "" {
		return nil, fmt.Errorf("openaicompat: no upstream model to rewrite into")
	}

	body, err := rewriteModel(in.Body, in.Model)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, chatCompletionsURL(ch.BaseURL), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("openaicompat: build request: %w", err)
	}

	// Header order of precedence: defaults < channel static headers <
	// per-request headers — the innermost layer wins.
	req.Header.Set("Content-Type", "application/json")
	if in.Stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	for k, v := range ch.ExtraHeaders {
		req.Header.Set(k, v)
	}
	for k, v := range in.ExtraHeaders {
		req.Header.Set(k, v)
	}
	// The vendor key is the last identity word: a channel header cannot
	// silently replace it.
	if ch.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+ch.APIKey)
	}
	return req, nil
}

// usageResponse is the slice of the OpenAI chat completion body ParseUsage
// reads; unknown fields are ignored. Usage is a pointer so an absent usage
// object is distinguishable from a zero-token one.
type usageResponse struct {
	Usage *struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// ParseUsage extracts the token accounting from a non-streaming chat
// completion (design 3.1 point 4). A body without usage is an error so the
// caller falls back to estimation and marks the row usage_source=estimated.
func (Adapter) ParseUsage(resp *http.Response) (provider.Usage, error) {
	if resp == nil || resp.Body == nil {
		return provider.Usage{}, fmt.Errorf("openaicompat: no response body to parse")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return provider.Usage{}, fmt.Errorf("openaicompat: read response: %w", err)
	}

	var parsed usageResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return provider.Usage{}, fmt.Errorf("openaicompat: decode completion (status %d): %w", resp.StatusCode, err)
	}
	if parsed.Error != nil {
		return provider.Usage{}, fmt.Errorf("openaicompat: upstream error: %s", parsed.Error.Message)
	}
	if parsed.Usage == nil {
		return provider.Usage{}, fmt.Errorf("openaicompat: completion carries no usage object (status %d)", resp.StatusCode)
	}
	return provider.Usage{
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
	}, nil
}

// rewriteModel replaces the top-level "model" field, preserving everything
// else byte-for-byte semantics (json.RawMessage round-trip).
func rewriteModel(body []byte, model string) ([]byte, error) {
	var doc map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(&doc); err != nil {
		return nil, fmt.Errorf("openaicompat: decode request body: %w", err)
	}
	doc["model"], _ = json.Marshal(model)
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("openaicompat: encode request body: %w", err)
	}
	return out, nil
}

// chatCompletionsURL normalizes the channel base URL:
//
//	https://api.x.com                → https://api.x.com/v1/chat/completions
//	https://api.x.com/v1             → https://api.x.com/v1/chat/completions
//	https://api.x.com/v1/            → https://api.x.com/v1/chat/completions
//	https://api.x.com/v1/chat/completions → unchanged (admin typo tolerated)
func chatCompletionsURL(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	switch {
	case strings.HasSuffix(base, "/chat/completions"):
		return base
	case strings.HasSuffix(base, "/v1"):
		return base + "/chat/completions"
	default:
		return base + "/v1/chat/completions"
	}
}
