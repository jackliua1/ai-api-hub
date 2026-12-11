// usage.go captures the canonical Chat Completions chunks emitted by the
// protocol translator. Estimation also counts streamed tool arguments.
package gateway

import (
	"encoding/json"
	"strings"

	"ai-api-hub/internal/provider"
)

type streamCapture struct {
	usage        provider.Usage
	inputSeen    bool
	outputSeen   bool
	invalidUsage bool
	content      strings.Builder
	finishReason string
}

func (c *streamCapture) observePayload(payload []byte) {
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content   json.RawMessage `json:"content"`
				ToolCalls []struct {
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens     *int64 `json:"prompt_tokens"`
			CompletionTokens *int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(payload, &chunk) != nil {
		return
	}
	if chunk.Usage != nil {
		if n := chunk.Usage.PromptTokens; n != nil {
			if *n < 0 || *n > 1<<31-1 {
				c.invalidUsage = true
			} else {
				c.usage.PromptTokens, c.inputSeen = *n, true
			}
		}
		if n := chunk.Usage.CompletionTokens; n != nil {
			if *n < 0 || *n > 1<<31-1 {
				c.invalidUsage = true
			} else {
				c.usage.CompletionTokens, c.outputSeen = *n, true
			}
		}
	}
	for _, choice := range chunk.Choices {
		images := 0
		estimateContent(choice.Delta.Content, &c.content, &images)
		for _, tool := range choice.Delta.ToolCalls {
			c.content.WriteString(tool.Function.Name)
			c.content.WriteString(tool.Function.Arguments)
		}
		if c.finishReason == "" && choice.FinishReason != "" {
			c.finishReason = choice.FinishReason
		}
	}
}

func (c *streamCapture) export() (usage provider.Usage, precise bool, content string, finishReason string) {
	return c.usage, c.inputSeen && c.outputSeen && !c.invalidUsage, c.content.String(), c.finishReason
}
