package protocol

import (
	"encoding/json"
	"fmt"
	"math"
)

type tokenUsage struct {
	input      *int64
	output     *int64
	cacheRead  *int64
	cacheWrite *int64
}

func (u *tokenUsage) merge(next *tokenUsage) error {
	if next == nil {
		return nil
	}
	if next.input != nil {
		u.input = next.input
	}
	if next.output != nil {
		u.output = next.output
	}
	if next.cacheRead != nil {
		u.cacheRead = next.cacheRead
	}
	if next.cacheWrite != nil {
		u.cacheWrite = next.cacheWrite
	}
	return u.validate()
}

func (u *tokenUsage) validate() error {
	var total int64
	for _, count := range []*int64{u.input, u.output, u.cacheRead, u.cacheWrite} {
		if count != nil {
			if *count > math.MaxInt64-total {
				return fmt.Errorf("usage token total overflows int64")
			}
			total += *count
		}
	}
	return nil
}

func (u *tokenUsage) values() (int64, int64) {
	var input, output int64
	if u != nil {
		if u.input != nil {
			input = *u.input
		}
		if u.cacheRead != nil {
			input += *u.cacheRead
		}
		if u.cacheWrite != nil {
			input += *u.cacheWrite
		}
		if u.output != nil {
			output = *u.output
		}
	}
	return input, output
}

func parseUsage(raw []byte, protocol string) (*tokenUsage, error) {
	if len(raw) == 0 || isNull(raw) {
		return nil, nil
	}
	obj, err := decodeObject(raw, "usage")
	if err != nil {
		return nil, err
	}
	inputKey, outputKey := "input_tokens", "output_tokens"
	if protocol == ChatCompletions {
		inputKey, outputKey = "prompt_tokens", "completion_tokens"
	}
	input, err := intField(obj, inputKey, "usage", 0, false)
	if err != nil {
		return nil, err
	}
	output, err := intField(obj, outputKey, "usage", 0, false)
	if err != nil {
		return nil, err
	}
	u := &tokenUsage{input: input, output: output}
	if protocol == AnthropicMessages {
		u.cacheRead, err = intField(obj, "cache_read_input_tokens", "usage", 0, false)
		if err != nil {
			return nil, err
		}
		u.cacheWrite, err = intField(obj, "cache_creation_input_tokens", "usage", 0, false)
		if err != nil {
			return nil, err
		}
	}
	if u.input == nil && u.output == nil && u.cacheRead == nil && u.cacheWrite == nil {
		return nil, nil
	}
	if err := u.validate(); err != nil {
		return nil, err
	}
	return u, nil
}

func (u *tokenUsage) render(protocol string) map[string]any {
	result := map[string]any{}
	if u == nil {
		return result
	}
	input, output := u.values()
	inputKey, outputKey := "input_tokens", "output_tokens"
	if protocol == ChatCompletions {
		inputKey, outputKey = "prompt_tokens", "completion_tokens"
	}
	// Missing counters must stay missing so accounting can fall back to an
	// estimate. An explicit zero is still a precise measurement.
	if u.input != nil {
		result[inputKey] = input
	}
	if u.output != nil {
		result[outputKey] = output
	}
	if protocol == AnthropicMessages {
		if u.input != nil {
			result[inputKey] = *u.input
		}
		if u.cacheRead != nil {
			result["cache_read_input_tokens"] = *u.cacheRead
		}
		if u.cacheWrite != nil {
			result["cache_creation_input_tokens"] = *u.cacheWrite
		}
	} else if u.input != nil && u.output != nil {
		result["total_tokens"] = input + output
	}
	if protocol == Responses {
		if u.input != nil {
			result["input_tokens_details"] = map[string]any{"cached_tokens": 0}
		}
		if u.output != nil {
			result["output_tokens_details"] = map[string]any{"reasoning_tokens": 0}
		}
	}
	return result
}

type completion struct {
	id      string
	model   string
	created int64
	parts   []contentPart
	calls   []toolCall
	finish  string
	usage   *tokenUsage
}

// ConvertResponse converts a buffered completion. model, when nonempty, is the
// public model name exposed to the client. Native extension fields are retained.
func ConvertResponse(body []byte, from, to, model string) ([]byte, error) {
	from, to, err := checkProtocols(from, to)
	if err != nil {
		return nil, err
	}
	obj, err := decodeObject(body, "response")
	if err != nil {
		return nil, err
	}
	c, err := parseCompletion(obj, from, from == to)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", from, err)
	}
	if from == to {
		if model == "" {
			return bytesCopy(body), nil
		}
		obj["model"], _ = json.Marshal(model)
		return json.Marshal(obj)
	}
	if model != "" {
		c.model = model
	}
	for _, part := range c.parts {
		if part.kind != "text" {
			return nil, &UnsupportedError{Feature: "non-text assistant output"}
		}
	}
	if to == AnthropicMessages && c.finish == "content_filter" {
		return nil, &UnsupportedError{Feature: "content_filter stop reason for Anthropic"}
	}
	return json.Marshal(c.render(to))
}

func parseCompletion(obj object, protocol string, native bool) (completion, error) {
	var c completion
	var err error
	if err := rejectError(obj, "response"); err != nil {
		return c, err
	}
	c.id, err = stringField(obj, "id", "response", false)
	if err != nil {
		return c, err
	}
	c.model, err = stringField(obj, "model", "response", false)
	if err != nil {
		return c, err
	}
	createdKey := "created"
	if protocol == Responses {
		createdKey = "created_at"
	}
	created, err := intField(obj, createdKey, "response", 0, false)
	if err != nil {
		return c, err
	}
	if created != nil {
		c.created = *created
	}
	c.usage, err = parseUsage(obj["usage"], protocol)
	if err != nil {
		return c, err
	}
	switch protocol {
	case ChatCompletions:
		raw, ok := obj["choices"]
		if !ok && native && c.usage != nil {
			return c, nil
		}
		choices, err := decodeArray(raw, "choices", !native)
		if err != nil {
			return c, err
		}
		if !native && len(choices) != 1 {
			return c, &UnsupportedError{Feature: "multiple completion choices"}
		}
		for i, rawChoice := range choices {
			choice, err := decodeObject(rawChoice, "choice")
			if err != nil {
				return c, err
			}
			if _, err := intField(choice, "index", "choice", 0, false); err != nil {
				return c, err
			}
			finish, err := stringField(choice, "finish_reason", "choice", false)
			if err != nil {
				return c, err
			}
			if !native {
				if err := checkChatFinish(finish); err != nil {
					return c, err
				}
			}
			if len(choice["message"]) == 0 && native {
				continue // Compatible with minimal finish/usage-only vendor replies.
			}
			msg, err := decodeObject(choice["message"], "choice.message")
			if err != nil {
				return c, err
			}
			if !native {
				if err := allowedFields(msg, "choice.message", "role content tool_calls refusal"); err != nil {
					return c, err
				}
				if refusal, err := stringField(msg, "refusal", "choice.message", false); err != nil {
					return c, err
				} else if refusal != "" {
					return c, &UnsupportedError{Feature: "assistant refusal"}
				}
			}
			role, err := stringField(msg, "role", "choice.message", false)
			if err != nil || (role != "" && role != "assistant") {
				return c, fmt.Errorf("choice.message.role must be assistant")
			}
			parts, err := parseParts(msg["content"], protocol, "assistant", native)
			if err != nil {
				return c, err
			}
			calls, err := parseChatCalls(msg["tool_calls"], native)
			if err != nil {
				return c, err
			}
			if len(msg["content"]) == 0 && len(calls) == 0 && !native {
				return c, fmt.Errorf("choice.message requires content or tool_calls")
			}
			if i == 0 {
				c.parts, c.calls, c.finish = parts, calls, finish
			}
		}
	case AnthropicMessages:
		role, err := stringField(obj, "role", "response", false)
		if err != nil || (role != "" && role != "assistant") {
			return c, fmt.Errorf("response.role must be assistant")
		}
		blocks, err := decodeArray(obj["content"], "content", false)
		if err != nil {
			return c, err
		}
		for _, rawBlock := range blocks {
			block, err := decodeObject(rawBlock, "content block")
			if err != nil {
				return c, err
			}
			kind, err := stringField(block, "type", "content block", true)
			if err != nil {
				return c, err
			}
			if kind == "tool_use" {
				call, err := parseAnthropicCall(block, native)
				if err != nil {
					return c, err
				}
				c.calls = append(c.calls, call)
			} else {
				parts, err := parseParts([]byte("["+string(rawBlock)+"]"), protocol, "assistant", native)
				if err != nil {
					return c, err
				}
				c.parts = append(c.parts, parts...)
			}
		}
		stop, err := stringField(obj, "stop_reason", "response", false)
		if err != nil {
			return c, err
		}
		c.finish, err = anthropicFinish(stop, native)
		if err != nil {
			return c, err
		}
	case Responses:
		status, err := stringField(obj, "status", "response", false)
		if err != nil {
			return c, err
		}
		if native && (status == "queued" || status == "in_progress") {
			// Native background requests return a pollable response before
			// generation finishes. Preserve that state for native clients.
			c.finish = ""
		} else {
			c.finish, err = responseFinish(obj, status, false)
			if err != nil {
				return c, err
			}
		}
		items, err := decodeArray(obj["output"], "output", false)
		if err != nil {
			return c, err
		}
		for _, rawItem := range items {
			item, err := decodeObject(rawItem, "output item")
			if err != nil {
				return c, err
			}
			kind, err := stringField(item, "type", "output item", true)
			if err != nil {
				return c, err
			}
			switch kind {
			case "message":
				role, err := stringField(item, "role", "output message", true)
				if err != nil || role != "assistant" {
					return c, fmt.Errorf("output message.role must be assistant")
				}
				parts, err := parseParts(item["content"], protocol, "assistant", native)
				if err != nil {
					return c, err
				}
				c.parts = append(c.parts, parts...)
			case "function_call":
				call, err := parseResponsesCall(item, native)
				if err != nil {
					return c, err
				}
				c.calls = append(c.calls, call)
			default:
				if !native {
					return c, &UnsupportedError{Feature: "Responses output type " + kind}
				}
			}
		}
		if len(c.calls) > 0 && c.finish == "stop" {
			c.finish = "tool_calls"
		}
	}
	return c, nil
}

func checkChatFinish(finish string) error {
	switch finish {
	case "", "stop", "length", "tool_calls", "content_filter":
		return nil
	default:
		return &UnsupportedError{Feature: "finish_reason " + finish}
	}
}

func anthropicFinish(reason string, native bool) (string, error) {
	switch reason {
	case "":
		return "", nil
	case "end_turn", "stop_sequence":
		return "stop", nil
	case "max_tokens":
		return "length", nil
	case "tool_use":
		return "tool_calls", nil
	default:
		if native {
			return reason, nil
		}
		return "", &UnsupportedError{Feature: "stop_reason " + reason}
	}
}

func responseFinish(obj object, status string, streaming bool) (string, error) {
	if err := rejectError(obj, "response"); err != nil {
		return "", err
	}
	switch status {
	case "", "completed":
		return "stop", nil
	case "incomplete":
		if !streaming {
			details, err := decodeObject(obj["incomplete_details"], "incomplete_details")
			if err != nil {
				return "", err
			}
			reason, err := stringField(details, "reason", "incomplete_details", true)
			if err != nil {
				return "", err
			}
			if reason == "max_output_tokens" {
				return "length", nil
			}
			if reason == "content_filter" {
				return "content_filter", nil
			}
		}
		return "", fmt.Errorf("response is incomplete")
	case "failed", "cancelled":
		return "", fmt.Errorf("response %s", status)
	default:
		return "", fmt.Errorf("response did not complete (status %q)", status)
	}
}

func toAnthropicFinish(reason string) string {
	switch reason {
	case "length":
		return "max_tokens"
	case "tool_calls":
		return "tool_use"
	default:
		return "end_turn"
	}
}

func (c completion) render(protocol string) map[string]any {
	if c.id == "" {
		c.id = "completion"
	}
	if c.finish == "" {
		c.finish = "stop"
		if len(c.calls) > 0 {
			c.finish = "tool_calls"
		}
	}
	var obj map[string]any
	switch protocol {
	case ChatCompletions:
		msg := map[string]any{"role": "assistant", "content": textParts(c.parts)}
		if len(c.calls) > 0 {
			calls := make([]any, 0, len(c.calls))
			for _, call := range c.calls {
				calls = append(calls, chatCall(call))
			}
			msg["tool_calls"] = calls
			if len(c.parts) == 0 {
				msg["content"] = nil
			}
		}
		obj = map[string]any{"id": c.id, "object": "chat.completion", "model": c.model, "created": c.created,
			"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": c.finish}}}
	case AnthropicMessages:
		blocks := make([]any, 0, len(c.parts)+len(c.calls))
		for _, part := range c.parts {
			blocks = append(blocks, map[string]any{"type": "text", "text": part.text})
		}
		for _, call := range c.calls {
			blocks = append(blocks, map[string]any{"type": "tool_use", "id": call.id, "name": call.name, "input": json.RawMessage(call.arguments)})
		}
		obj = map[string]any{"id": c.id, "type": "message", "role": "assistant", "model": c.model,
			"content": blocks, "stop_reason": toAnthropicFinish(c.finish), "stop_sequence": nil}
	case Responses:
		output := make([]any, 0, 1+len(c.calls))
		if len(c.parts) > 0 {
			parts := make([]any, 0, len(c.parts))
			for _, part := range c.parts {
				parts = append(parts, map[string]any{"type": "output_text", "text": part.text, "annotations": []any{}})
			}
			output = append(output, map[string]any{"type": "message", "id": "msg_" + c.id, "status": "completed", "role": "assistant", "content": parts})
		}
		for _, call := range c.calls {
			output = append(output, map[string]any{"type": "function_call", "id": "fc_" + call.id, "call_id": call.id,
				"name": call.name, "arguments": call.arguments, "status": "completed"})
		}
		status := "completed"
		var incomplete any
		if c.finish == "length" || c.finish == "content_filter" {
			status = "incomplete"
			reason := "max_output_tokens"
			if c.finish == "content_filter" {
				reason = "content_filter"
			}
			incomplete = map[string]any{"reason": reason}
		}
		obj = map[string]any{"id": c.id, "object": "response", "model": c.model, "created_at": c.created,
			"status": status, "output": output, "error": nil, "incomplete_details": incomplete}
	}
	if c.usage != nil {
		obj["usage"] = c.usage.render(protocol)
	} else if protocol != ChatCompletions {
		obj["usage"] = nil
	}
	return obj
}
