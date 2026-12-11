// Package openaicompat adapts configured Chat Completions, Anthropic Messages
// and Responses endpoints while preserving the existing provider adapter name.
package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/provider"
)

type Adapter struct{}

func (Adapter) Name() string { return "openaicompat" }

func init() { provider.Register(Adapter{}) }

// BuildRequest translates the client's body to the channel's configured
// protocol. Credentials always come from the channel, never from the client.
func (Adapter) BuildRequest(ctx context.Context, in *provider.UpstreamRequest, ch *provider.Channel) (*http.Request, error) {
	if ch == nil {
		return nil, fmt.Errorf("openaicompat: nil channel")
	}
	if in == nil || in.Model == "" {
		return nil, fmt.Errorf("openaicompat: no upstream model to rewrite into")
	}
	upstream := protocol.Normalize(ch.Protocol)
	body, err := protocol.ConvertRequest(in.Body, protocol.Normalize(in.Protocol), upstream)
	if err != nil {
		return nil, fmt.Errorf("openaicompat: convert request: %w", err)
	}
	body, err = rewriteModel(body, in.Model)
	if err != nil {
		return nil, err
	}
	// Only Chat Completions understands stream_options.include_usage.
	if in.Stream && upstream == protocol.ChatCompletions {
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(body, &doc); err != nil {
			return nil, err
		}
		doc["stream"] = json.RawMessage("true")
		if _, ok := doc["stream_options"]; !ok {
			doc["stream_options"] = json.RawMessage(`{"include_usage":true}`)
		}
		body, err = json.Marshal(doc)
		if err != nil {
			return nil, err
		}
	}
	endpoint, err := endpointURL(ch.BaseURL, upstream)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("openaicompat: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if in.Stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	if upstream == protocol.AnthropicMessages {
		req.Header.Set("Anthropic-Version", "2023-06-01")
	}
	for k, v := range ch.ExtraHeaders {
		req.Header.Set(k, v)
	}
	for k, v := range in.ExtraHeaders {
		req.Header.Set(k, v)
	}
	if ch.APIKey != "" {
		if upstream == protocol.AnthropicMessages {
			req.Header.Del("Authorization")
			req.Header.Set("X-Api-Key", ch.APIKey)
		} else {
			req.Header.Del("X-Api-Key")
			req.Header.Set("Authorization", "Bearer "+ch.APIKey)
		}
	}
	return req, nil
}

// ParseUsage accepts the token names of all three protocols. A missing or
// invalid counter is not a precise zero: the gateway must estimate it.
func (Adapter) ParseUsage(resp *http.Response) (provider.Usage, error) {
	if resp == nil || resp.Body == nil {
		return provider.Usage{}, fmt.Errorf("openaicompat: no response body to parse")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (10<<20)+1))
	if err != nil {
		return provider.Usage{}, fmt.Errorf("openaicompat: read response: %w", err)
	}
	if len(raw) > 10<<20 {
		return provider.Usage{}, fmt.Errorf("openaicompat: response exceeds 10 MiB")
	}
	var doc struct {
		Usage *struct {
			PromptTokens     *int64 `json:"prompt_tokens"`
			CompletionTokens *int64 `json:"completion_tokens"`
			InputTokens      *int64 `json:"input_tokens"`
			OutputTokens     *int64 `json:"output_tokens"`
			CacheCreation    int64  `json:"cache_creation_input_tokens"`
			CacheRead        int64  `json:"cache_read_input_tokens"`
		} `json:"usage"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return provider.Usage{}, fmt.Errorf("openaicompat: decode usage: %w", err)
	}
	if len(doc.Error) > 0 && string(doc.Error) != "null" {
		return provider.Usage{}, fmt.Errorf("openaicompat: upstream error")
	}
	if doc.Usage == nil {
		return provider.Usage{}, fmt.Errorf("openaicompat: response carries no usage object")
	}
	input, output := doc.Usage.PromptTokens, doc.Usage.CompletionTokens
	if input == nil {
		input = doc.Usage.InputTokens
	}
	if output == nil {
		output = doc.Usage.OutputTokens
	}
	if input == nil || output == nil || *input < 0 || *output < 0 || doc.Usage.CacheCreation < 0 || doc.Usage.CacheRead < 0 {
		return provider.Usage{}, fmt.Errorf("openaicompat: incomplete or invalid usage counters")
	}
	prompt := *input
	for _, cached := range []int64{doc.Usage.CacheCreation, doc.Usage.CacheRead} {
		if prompt > (1<<31-1)-cached {
			return provider.Usage{}, fmt.Errorf("openaicompat: usage exceeds token storage range")
		}
		prompt += cached
	}
	if prompt > 1<<31-1 || *output > 1<<31-1 {
		return provider.Usage{}, fmt.Errorf("openaicompat: usage exceeds token storage range")
	}
	return provider.Usage{
		PromptTokens:     prompt,
		CompletionTokens: *output,
	}, nil
}

func rewriteModel(body []byte, model string) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("openaicompat: decode request body: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("openaicompat: request must be an object")
	}
	doc["model"], _ = json.Marshal(model)
	return json.Marshal(doc)
}

var versionPath = regexp.MustCompile(`^v[0-9]+(beta[0-9]*)?$`)

// apiRoot normalizes a channel base URL to the vendor's API root: an optional
// version segment (v1, v1beta…) with any full-endpoint suffix stripped. Both
// the chat endpoints (endpointURL) and the balance endpoint (balance.go) hang
// off this root, so a channel configured with a full chat/completions URL
// still resolves to the same root.
func apiRoot(base string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("openaicompat: invalid base URL")
	}
	basePath := strings.TrimRight(u.Path, "/")
	fullEndpoint := false
	for _, suffix := range []string{"/chat/completions", "/messages", "/responses"} {
		if strings.HasSuffix(basePath, suffix) {
			basePath = strings.TrimSuffix(basePath, suffix)
			fullEndpoint = true
			break
		}
	}
	if !fullEndpoint && !versionPath.MatchString(path.Base(basePath)) {
		basePath += "/v1"
	}
	u.Path = basePath
	u.RawPath = ""
	u.Fragment = ""
	return u, nil
}

// endpointURL accepts an API root, a versioned base, or a full endpoint. A full
// endpoint is replaced when a channel changes protocol, avoiding double paths.
func endpointURL(base, wireProtocol string) (string, error) {
	u, err := apiRoot(base)
	if err != nil {
		return "", err
	}
	endpoint := "chat/completions"
	switch wireProtocol {
	case protocol.AnthropicMessages:
		endpoint = "messages"
	case protocol.Responses:
		endpoint = "responses"
	case protocol.ChatCompletions:
	default:
		return "", fmt.Errorf("openaicompat: unknown protocol %q", wireProtocol)
	}
	u.Path += "/" + endpoint
	return u.String(), nil
}
