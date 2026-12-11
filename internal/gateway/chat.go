// chat.go parses the client protocols into the fields needed by the common
// routing and billing pipeline. The original body is retained for the adapter.
package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/protocol"
)

type chatRequest struct {
	Model     string
	Stream    bool
	Protocol  string
	maxTokens int64
	raw       []byte

	promptTextCached string
	imageCountN      int
}

func parseChatRequest(body []byte) (chatRequest, error) {
	return parseRequest(body, protocol.ChatCompletions)
}

func parseRequest(body []byte, wireProtocol string) (chatRequest, error) {
	wireProtocol = protocol.Normalize(wireProtocol)
	if _, err := protocol.ConvertRequest(body, wireProtocol, wireProtocol); err != nil {
		return chatRequest{}, err
	}
	var doc struct {
		Model               string          `json:"model"`
		Stream              bool            `json:"stream"`
		MaxTokens           int64           `json:"max_tokens"`
		MaxCompletionTokens int64           `json:"max_completion_tokens"`
		MaxOutputTokens     int64           `json:"max_output_tokens"`
		Messages            json.RawMessage `json:"messages"`
		Input               json.RawMessage `json:"input"`
		System              json.RawMessage `json:"system"`
		Instructions        json.RawMessage `json:"instructions"`
		Tools               json.RawMessage `json:"tools"`
		N                   int64           `json:"n"`
		Background          bool            `json:"background"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return chatRequest{}, fmt.Errorf("invalid json: %w", err)
	}
	if wireProtocol == protocol.Responses && doc.Background {
		return chatRequest{}, &protocol.UnsupportedError{Feature: "background execution requires asynchronous billing"}
	}
	if doc.MaxTokens < 0 || doc.MaxCompletionTokens < 0 || doc.MaxOutputTokens < 0 || doc.N < 0 {
		return chatRequest{}, fmt.Errorf("token limits and n must not be negative")
	}
	maxTokens := doc.MaxTokens
	if doc.MaxCompletionTokens > 0 {
		maxTokens = doc.MaxCompletionTokens
	}
	if wireProtocol == protocol.Responses {
		maxTokens = doc.MaxOutputTokens
	}
	if doc.N > 1 {
		budget := maxTokens
		if budget == 0 {
			budget = billing.DefaultMaxCompletionTokens
		}
		if doc.N > 128 || budget > (1<<63-1)/doc.N {
			return chatRequest{}, fmt.Errorf("n or output token budget is too large")
		}
		maxTokens = budget * doc.N
	}
	parsed := chatRequest{Model: doc.Model, Stream: doc.Stream, Protocol: wireProtocol, maxTokens: maxTokens, raw: body}
	var text strings.Builder
	for _, part := range []json.RawMessage{doc.System, doc.Instructions, doc.Messages, doc.Input} {
		estimateContent(part, &text, &parsed.imageCountN)
	}
	// Tool definitions and arguments consume prompt tokens as well.
	if len(doc.Tools) != 0 && !bytes.Equal(doc.Tools, []byte("null")) {
		text.Write(doc.Tools)
	}
	parsed.promptTextCached = text.String()
	return parsed, nil
}

func (c chatRequest) maxTokensOr() int64 {
	if c.maxTokens > 0 {
		return c.maxTokens
	}
	return billing.DefaultMaxCompletionTokens
}

func (c *chatRequest) promptText() string { return c.promptTextCached }
func (c *chatRequest) imageCount() int    { return c.imageCountN }

// estimateContent counts text, tool arguments/results, and image parts without
// translating native-only features just to produce a conservative estimate.
func estimateContent(raw json.RawMessage, text *strings.Builder, images *int) {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return
	}
	var visit func(any)
	visit = func(v any) {
		switch v := v.(type) {
		case string:
			text.WriteString(v)
		case []any:
			for _, item := range v {
				visit(item)
			}
		case map[string]any:
			kind, _ := v["type"].(string)
			if kind == "image_url" || kind == "image" || kind == "input_image" {
				*images++
				return
			}
			for _, key := range []string{"text", "content", "input", "output", "arguments", "tool_calls", "function", "name"} {
				if part, ok := v[key]; ok {
					// Anthropic tool input can be an arbitrary JSON object.
					if key == "input" {
						if b, err := json.Marshal(part); err == nil {
							text.Write(b)
						}
					} else {
						visit(part)
					}
				}
			}
		}
	}
	visit(value)
}

// responseAccounting reads protocol-specific output for the estimation fallback
// and maps the native stop reason into the existing usage log vocabulary.
func responseAccounting(body []byte, wireProtocol string) (string, string) {
	var doc struct {
		Choices []struct {
			Message struct {
				Content   json.RawMessage `json:"content"`
				ToolCalls json.RawMessage `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Content           json.RawMessage `json:"content"`
		Output            json.RawMessage `json:"output"`
		StopReason        string          `json:"stop_reason"`
		Status            string          `json:"status"`
		IncompleteDetails struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return "", ""
	}
	var text strings.Builder
	images := 0
	finish := ""
	switch protocol.Normalize(wireProtocol) {
	case protocol.AnthropicMessages:
		estimateContent(doc.Content, &text, &images)
		switch doc.StopReason {
		case "end_turn", "stop_sequence":
			finish = "stop"
		case "max_tokens":
			finish = "length"
		case "tool_use":
			finish = "tool_calls"
		default:
			finish = doc.StopReason
		}
	case protocol.Responses:
		estimateContent(doc.Output, &text, &images)
		if doc.Status == "incomplete" {
			finish = "length"
		} else if doc.Status == "completed" {
			finish = "stop"
			var items []struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(doc.Output, &items)
			for _, item := range items {
				if item.Type == "function_call" {
					finish = "tool_calls"
				}
			}
		}
	default:
		for _, choice := range doc.Choices {
			estimateContent(choice.Message.Content, &text, &images)
			estimateContent(choice.Message.ToolCalls, &text, &images)
			if finish == "" {
				finish = choice.FinishReason
			}
		}
	}
	return text.String(), finish
}

func extractContent(body []byte) string {
	content, _ := responseAccounting(body, protocol.ChatCompletions)
	return content
}
