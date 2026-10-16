// chat.go: the inbound /v1/chat/completions body, parsed once into the shape
// the pipeline needs — model, stream, max_tokens, and the prompt size inputs
// for the estimation fallback (text chars + image count, design 3.1 point 6).
package gateway

import (
	"encoding/json"
	"fmt"

	"ai-api-hub/internal/billing"
)

// chatRequest is the parsed inbound body.
type chatRequest struct {
	Model     string
	Stream    bool
	maxTokens int64
	messages  json.RawMessage
	raw       []byte

	promptTextCached string
	imageCountN      int
}

// parseChatRequest decodes and validates the minimal field set the pipeline
// needs; everything else passes through to the vendor untouched.
func parseChatRequest(body []byte) (chatRequest, error) {
	var doc struct {
		Model     string          `json:"model"`
		Stream    bool            `json:"stream"`
		MaxTokens int64           `json:"max_tokens"`
		Messages  json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return chatRequest{}, fmt.Errorf("invalid json: %w", err)
	}
	if doc.Model == "" {
		return chatRequest{}, fmt.Errorf("model is required")
	}
	if len(doc.Messages) == 0 {
		return chatRequest{}, fmt.Errorf("messages is required")
	}

	parsed := chatRequest{
		Model:     doc.Model,
		Stream:    doc.Stream,
		maxTokens: doc.MaxTokens,
		messages:  doc.Messages,
		raw:       body,
	}
	parsed.extractPrompt()
	return parsed, nil
}

// maxTokensOr reports the output budget for the estimate (0 → default 4096).
func (c chatRequest) maxTokensOr() int64 {
	if c.maxTokens > 0 {
		return c.maxTokens
	}
	return billing.DefaultMaxCompletionTokens
}

// promptText concatenates every text part of every message — the estimation
// input (design 3.1 point 6: 中文 1 token/字，其余 4 字符/token).
func (c *chatRequest) promptText() string { return c.promptTextCached }

// imageCount reports how many image parts the prompt carries (500 tokens each).
func (c *chatRequest) imageCount() int { return c.imageCountN }

// extractPrompt walks messages[].content, which OpenAI-compatible bodies
// carry either as a plain string or as an array of typed parts.
func (c *chatRequest) extractPrompt() {
	var msgs []struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(c.messages, &msgs); err != nil {
		return // estimation degrades to the 1024-token floor; never fatal
	}
	for _, m := range msgs {
		var text string
		if err := json.Unmarshal(m.Content, &text); err == nil {
			c.promptTextCached += text
			continue
		}
		var parts []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			ImageURL any    `json:"image_url"`
		}
		if err := json.Unmarshal(m.Content, &parts); err != nil {
			continue
		}
		for _, p := range parts {
			switch p.Type {
			case "text":
				c.promptTextCached += p.Text
			case "image_url":
				c.imageCountN++
			}
		}
	}
}

// extractContent pulls choices[0].message.content out of a buffered
// completion body — the estimation input when usage was missing.
func extractContent(body []byte) string {
	var doc struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.Choices) == 0 {
		return ""
	}
	return doc.Choices[0].Message.Content
}
