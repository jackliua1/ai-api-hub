// usage.go: usage capture of design section 3.1 points 1 and 6 — the SSE
// chunk parser that fishes the precise usage out of a streamed chat
// completion, the stream_options injection that asks the vendor for it, and
// the finish_reason extraction. The estimation rules themselves live in
// internal/billing (EstimateTextTokens/EstimateImageTokens) so the precheck
// and the settlement fallback can never disagree.
package gateway

import (
	"bytes"
	"encoding/json"

	"ai-api-hub/internal/provider"
)

// streamOptions is the design-mandated injection (design 3.1 point 1): the
// gateway asks OpenAI-compatible vendors for the precise usage chunk unless
// the client already set stream_options itself.
type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// instrumentStreamBody ensures the body carries "stream": true and an
// include_usage stream_options. The client's other fields pass through
// untouched; a client-provided stream_options is respected verbatim (its
// choice, its problem).
func instrumentStreamBody(body []byte) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	doc["stream"] = []byte("true")
	if _, ok := doc["stream_options"]; !ok {
		raw, err := json.Marshal(streamOptions{IncludeUsage: true})
		if err != nil {
			return nil, err
		}
		doc["stream_options"] = raw
	}
	return json.Marshal(doc)
}

// streamChunk is the slice of a chat.completion.chunk payload the capture
// reads. Choices may be absent on the terminal usage-only chunk.
type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
	} `json:"usage"`
}

// streamCapture accumulates what one streamed attempt produced.
type streamCapture struct {
	usage        provider.Usage
	usageSeen    bool
	content      bytes.Buffer
	finishReason string
}

// observe feeds one raw SSE line (a `data: {...}` payload or anything else —
// comments and empty lines are ignored, `[DONE]` ends the logical stream but
// more lines may follow harmlessly).
func (c *streamCapture) observe(line []byte) {
	payload, ok := ssePayload(line)
	if !ok {
		return
	}
	if string(payload) == "[DONE]" {
		return
	}
	var chunk streamChunk
	if err := json.Unmarshal(payload, &chunk); err != nil {
		return // keep-alive comments or non-JSON payloads
	}
	if chunk.Usage != nil {
		c.usage = provider.Usage{
			PromptTokens:     chunk.Usage.PromptTokens,
			CompletionTokens: chunk.Usage.CompletionTokens,
		}
		c.usageSeen = true
	}
	for _, choice := range chunk.Choices {
		c.content.WriteString(choice.Delta.Content)
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			c.finishReason = *choice.FinishReason
		}
	}
}

// export hands over the capture: precise usage when a usage chunk arrived,
// otherwise the caller estimates from the content text (design 3.1 point 6).
func (c *streamCapture) export() (usage provider.Usage, precise bool, content string, finishReason string) {
	return c.usage, c.usageSeen, c.content.String(), c.finishReason
}

// ssePayload strips the `data:` prefix of one SSE line; anything else is
// ignored (comments, event names, blank lines).
func ssePayload(line []byte) ([]byte, bool) {
	if !bytes.HasPrefix(line, []byte("data:")) {
		return nil, false
	}
	payload := bytes.TrimPrefix(line, []byte("data:"))
	return bytes.TrimSpace(payload), true
}

// extractFinishReason pulls choices[0].finish_reason out of a buffered
// non-stream completion body; best-effort (an exotic body simply leaves it
// empty).
func extractFinishReason(body []byte) string {
	var doc struct {
		Choices []struct {
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return ""
	}
	if len(doc.Choices) == 0 || doc.Choices[0].FinishReason == nil {
		return ""
	}
	return *doc.Choices[0].FinishReason
}
