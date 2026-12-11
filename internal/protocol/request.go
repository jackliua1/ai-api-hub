package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
)

type request struct {
	model       string
	messages    []message
	maxTokens   *int64
	temperature *float64
	topP        *float64
	stream      *bool
	stop        []string
	tools       []tool
	choice      *toolChoice
	parallel    *bool
}

// ConvertRequest validates a request and converts its conversational semantics.
// Native requests are returned unchanged, including unknown extension fields.
func ConvertRequest(body []byte, from, to string) ([]byte, error) {
	from, to, err := checkProtocols(from, to)
	if err != nil {
		return nil, err
	}
	obj, err := decodeObject(body, "request")
	if err != nil {
		return nil, err
	}
	r, err := parseRequest(obj, from, from == to)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", from, err)
	}
	if from == to {
		return bytesCopy(body), nil
	}
	converted, err := renderRequest(r, to)
	if err != nil {
		return nil, err
	}
	return json.Marshal(converted)
}

func bytesCopy(raw []byte) []byte { return append([]byte(nil), raw...) }

func parseRequest(obj object, protocol string, native bool) (request, error) {
	var r request
	var err error
	r.model, err = stringField(obj, "model", "request", true)
	if err != nil {
		return r, err
	}
	r.stream, err = boolField(obj, "stream", "request")
	if err != nil {
		return r, err
	}
	maxTemp := 2.0
	if protocol == AnthropicMessages {
		maxTemp = 1
	}
	r.temperature, err = floatField(obj, "temperature", "request", 0, maxTemp)
	if err != nil {
		return r, err
	}
	r.topP, err = floatField(obj, "top_p", "request", 0, 1)
	if err != nil {
		return r, err
	}
	limitKey := "max_tokens"
	if protocol == Responses {
		limitKey = "max_output_tokens"
	}
	r.maxTokens, err = intField(obj, limitKey, "request", 1, protocol == AnthropicMessages)
	if err != nil {
		return r, err
	}
	if protocol == ChatCompletions {
		maxCompletion, err := intField(obj, "max_completion_tokens", "request", 1, false)
		if err != nil {
			return r, err
		}
		if maxCompletion != nil {
			if r.maxTokens != nil && *r.maxTokens != *maxCompletion {
				return r, fmt.Errorf("max_tokens and max_completion_tokens disagree")
			}
			r.maxTokens = maxCompletion
		}
		n, err := intField(obj, "n", "request", 1, false)
		if err != nil {
			return r, err
		}
		if !native && n != nil && *n != 1 {
			return r, &UnsupportedError{Feature: "n > 1"}
		}
	}
	for _, key := range []string{"store", "background"} {
		value, err := boolField(obj, key, "request")
		if err != nil {
			return r, err
		}
		if !native && value != nil && *value {
			return r, &UnsupportedError{Feature: key}
		}
	}
	if protocol == Responses {
		if raw, ok := obj["previous_response_id"]; ok && !isNull(raw) {
			if _, err := stringField(obj, "previous_response_id", "request", true); err != nil {
				return r, err
			}
		}
	}
	if !native {
		fields := "model stream temperature top_p tools tool_choice"
		switch protocol {
		case ChatCompletions:
			fields += " messages max_tokens max_completion_tokens stop n parallel_tool_calls stream_options store"
		case AnthropicMessages:
			fields += " messages system max_tokens stop_sequences"
		case Responses:
			fields += " input instructions max_output_tokens parallel_tool_calls store background"
		}
		if err := allowedFields(obj, "request", fields); err != nil {
			return r, err
		}
		if raw, ok := obj["stream_options"]; ok && !isNull(raw) {
			options, err := decodeObject(raw, "stream_options")
			if err != nil {
				return r, err
			}
			if err := allowedFields(options, "stream_options", "include_usage"); err != nil {
				return r, err
			}
			if _, err := boolField(options, "include_usage", "stream_options"); err != nil {
				return r, err
			}
		}
	}
	stopKey := "stop"
	if protocol == AnthropicMessages {
		stopKey = "stop_sequences"
	}
	if raw, ok := obj[stopKey]; ok && !isNull(raw) {
		var value string
		if protocol == ChatCompletions && json.Unmarshal(raw, &value) == nil {
			if value == "" {
				return r, fmt.Errorf("stop must not be empty")
			}
			r.stop = []string{value}
		} else {
			arr, err := decodeArray(raw, stopKey, false)
			if err != nil {
				return r, err
			}
			for _, item := range arr {
				if err := json.Unmarshal(item, &value); err != nil || value == "" {
					return r, fmt.Errorf("%s must contain nonempty strings", stopKey)
				}
				r.stop = append(r.stop, value)
			}
		}
	}
	switch protocol {
	case ChatCompletions:
		r.messages, err = parseChatMessages(obj["messages"], native)
	case AnthropicMessages:
		if raw, ok := obj["system"]; ok && !isNull(raw) {
			parts, parseErr := parseParts(raw, protocol, "system", native)
			if parseErr != nil {
				return r, parseErr
			}
			r.messages = append(r.messages, message{role: "system", parts: parts})
		}
		var messages []message
		messages, err = parseAnthropicMessages(obj["messages"], native)
		r.messages = append(r.messages, messages...)
	case Responses:
		if raw, ok := obj["instructions"]; ok && !isNull(raw) {
			instructions, parseErr := textField(obj, "instructions", "request")
			if parseErr != nil {
				return r, parseErr
			}
			r.messages = append(r.messages, message{role: "system", parts: []contentPart{{kind: "text", text: instructions}}})
		}
		if native && (len(obj["input"]) == 0 || isNull(obj["input"])) {
			if _, err := stringField(obj, "previous_response_id", "request", true); err != nil {
				return r, fmt.Errorf("input or previous_response_id is required")
			}
		} else {
			var messages []message
			messages, err = parseResponsesInput(obj["input"], native)
			r.messages = append(r.messages, messages...)
		}
	}
	if err != nil {
		return r, err
	}
	r.tools, err = parseTools(obj["tools"], protocol, native)
	if err != nil {
		return r, err
	}
	r.choice, r.parallel, err = parseToolChoice(obj, protocol, native)
	if err != nil {
		return r, err
	}
	if !native && r.choice != nil && r.choice.mode != "none" {
		if len(r.tools) == 0 {
			return r, fmt.Errorf("tool_choice requires tools")
		}
		if r.choice.name != "" {
			found := false
			for _, tool := range r.tools {
				found = found || tool.name == r.choice.name
			}
			if !found {
				return r, fmt.Errorf("tool_choice references an undefined function")
			}
		}
	}
	return r, nil
}

func parseChatMessages(raw []byte, native bool) ([]message, error) {
	arr, err := decodeArray(raw, "messages", true)
	if err != nil {
		return nil, err
	}
	messages := make([]message, 0, len(arr))
	for _, rawMessage := range arr {
		obj, err := decodeObject(rawMessage, "message")
		if err != nil {
			return nil, err
		}
		if !native {
			if err := allowedFields(obj, "message", "role content tool_calls tool_call_id"); err != nil {
				return nil, err
			}
		}
		role, err := stringField(obj, "role", "message", true)
		if err != nil {
			return nil, err
		}
		switch role {
		case "system", "developer", "user", "assistant", "tool":
		default:
			if !native || role != "function" {
				return nil, fmt.Errorf("invalid message role %q", role)
			}
		}
		parts, err := parseParts(obj["content"], ChatCompletions, role, native)
		if err != nil {
			return nil, err
		}
		calls, err := parseChatCalls(obj["tool_calls"], native)
		if err != nil {
			return nil, err
		}
		if len(calls) > 0 && role != "assistant" {
			return nil, fmt.Errorf("tool_calls require the assistant role")
		}
		if (len(obj["content"]) == 0 || isNull(obj["content"])) && len(calls) == 0 && !(native && (len(obj["function_call"]) > 0 || len(obj["tool_calls"]) > 0)) {
			return nil, fmt.Errorf("message content or assistant tool_calls is required")
		}
		m := message{role: role, parts: parts, calls: calls}
		if role == "tool" {
			m.toolID, err = stringField(obj, "tool_call_id", "message", true)
			if err != nil {
				return nil, err
			}
		}
		messages = append(messages, m)
	}
	return messages, nil
}

func parseAnthropicMessages(raw []byte, native bool) ([]message, error) {
	arr, err := decodeArray(raw, "messages", true)
	if err != nil {
		return nil, err
	}
	var messages []message
	for _, rawMessage := range arr {
		obj, err := decodeObject(rawMessage, "message")
		if err != nil {
			return nil, err
		}
		if !native {
			if err := allowedFields(obj, "message", "role content"); err != nil {
				return nil, err
			}
		}
		role, err := stringField(obj, "role", "message", true)
		if err != nil {
			return nil, err
		}
		if role != "user" && role != "assistant" {
			return nil, fmt.Errorf("Anthropic message role must be user or assistant")
		}
		var text string
		if json.Unmarshal(obj["content"], &text) == nil && !isNull(obj["content"]) {
			messages = append(messages, message{role: role, parts: []contentPart{{kind: "text", text: text}}})
			continue
		}
		blocks, err := decodeArray(obj["content"], "message.content", true)
		if err != nil {
			return nil, err
		}
		current := message{role: role}
		flush := func() {
			if len(current.parts) > 0 || len(current.calls) > 0 {
				messages = append(messages, current)
				current = message{role: role}
			}
		}
		for _, block := range blocks {
			content, err := decodeObject(block, "content block")
			if err != nil {
				return nil, err
			}
			kind, err := stringField(content, "type", "content block", true)
			if err != nil {
				return nil, err
			}
			switch kind {
			case "tool_use":
				if role != "assistant" {
					return nil, fmt.Errorf("tool_use requires the assistant role")
				}
				call, err := parseAnthropicCall(content, native)
				if err != nil {
					return nil, err
				}
				current.calls = append(current.calls, call)
			case "tool_result":
				if role != "user" {
					return nil, fmt.Errorf("tool_result requires the user role")
				}
				if !native {
					if err := allowedFields(content, "tool_result", "type tool_use_id content is_error"); err != nil {
						return nil, err
					}
				}
				isError, err := boolField(content, "is_error", "tool_result")
				if err != nil {
					return nil, err
				}
				if !native && isError != nil && *isError {
					return nil, &UnsupportedError{Feature: "tool_result.is_error"}
				}
				id, err := stringField(content, "tool_use_id", "tool_result", true)
				if err != nil {
					return nil, err
				}
				parts, err := parseParts(content["content"], AnthropicMessages, "tool", native)
				if err != nil {
					return nil, err
				}
				flush()
				messages = append(messages, message{role: "tool", toolID: id, parts: parts})
			default:
				parts, err := parseParts([]byte("["+string(block)+"]"), AnthropicMessages, role, native)
				if err != nil {
					return nil, err
				}
				current.parts = append(current.parts, parts...)
			}
		}
		flush()
	}
	return messages, nil
}

func parseAnthropicCall(obj object, native bool) (toolCall, error) {
	var call toolCall
	var err error
	if !native {
		if err := allowedFields(obj, "tool_use", "type id name input"); err != nil {
			return call, err
		}
	}
	call.id, err = stringField(obj, "id", "tool_use", true)
	if err != nil {
		return call, err
	}
	call.name, err = stringField(obj, "name", "tool_use", true)
	if err != nil {
		return call, err
	}
	if !validToolName(call.name) {
		return call, fmt.Errorf("invalid tool_use name")
	}
	call.arguments, err = jsonArguments(obj["input"], "tool_use.input")
	return call, err
}

func parseResponsesInput(raw []byte, native bool) ([]message, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil && !isNull(raw) {
		if strings.TrimSpace(text) == "" {
			return nil, fmt.Errorf("input must not be empty")
		}
		return []message{{role: "user", parts: []contentPart{{kind: "text", text: text}}}}, nil
	}
	arr, err := decodeArray(raw, "input", true)
	if err != nil {
		return nil, err
	}
	var messages []message
	for _, rawItem := range arr {
		obj, err := decodeObject(rawItem, "input item")
		if err != nil {
			return nil, err
		}
		kind, err := stringField(obj, "type", "input item", false)
		if err != nil {
			return nil, err
		}
		switch kind {
		case "", "message":
			if !native {
				if err := allowedFields(obj, "input message", "type id status role content"); err != nil {
					return nil, err
				}
			}
			role, err := stringField(obj, "role", "input message", true)
			if err != nil {
				return nil, err
			}
			if role != "system" && role != "developer" && role != "user" && role != "assistant" {
				return nil, fmt.Errorf("invalid input message role %q", role)
			}
			if len(obj["content"]) == 0 || isNull(obj["content"]) {
				return nil, fmt.Errorf("input message.content is required")
			}
			parts, err := parseParts(obj["content"], Responses, role, native)
			if err != nil {
				return nil, err
			}
			messages = append(messages, message{role: role, parts: parts})
		case "function_call":
			call, err := parseResponsesCall(obj, native)
			if err != nil {
				return nil, err
			}
			if len(messages) > 0 && messages[len(messages)-1].role == "assistant" {
				messages[len(messages)-1].calls = append(messages[len(messages)-1].calls, call)
			} else {
				messages = append(messages, message{role: "assistant", calls: []toolCall{call}})
			}
		case "function_call_output":
			if !native {
				if err := allowedFields(obj, "function_call_output", "type id call_id output status"); err != nil {
					return nil, err
				}
			}
			id, err := stringField(obj, "call_id", "function_call_output", true)
			if err != nil {
				return nil, err
			}
			if len(obj["output"]) == 0 || isNull(obj["output"]) {
				return nil, fmt.Errorf("function_call_output.output is required")
			}
			parts, err := parseParts(obj["output"], Responses, "tool", native)
			if err != nil {
				return nil, err
			}
			messages = append(messages, message{role: "tool", toolID: id, parts: parts})
		default:
			if !native {
				return nil, &UnsupportedError{Feature: "Responses input type " + kind}
			}
		}
	}
	return messages, nil
}

func parseResponsesCall(obj object, native bool) (toolCall, error) {
	var call toolCall
	var err error
	if !native {
		if err := allowedFields(obj, "function_call", "type id status call_id name arguments"); err != nil {
			return call, err
		}
	}
	call.id, err = stringField(obj, "call_id", "function_call", true)
	if err != nil {
		return call, err
	}
	call.name, err = stringField(obj, "name", "function_call", true)
	if err != nil {
		return call, err
	}
	if !validToolName(call.name) {
		return call, fmt.Errorf("invalid function_call name")
	}
	call.arguments, err = argumentString(obj, "arguments", "function_call")
	return call, err
}

func parseTools(raw []byte, protocol string, native bool) ([]tool, error) {
	if len(raw) == 0 || isNull(raw) {
		return nil, nil
	}
	arr, err := decodeArray(raw, "tools", false)
	if err != nil {
		return nil, err
	}
	tools := make([]tool, 0, len(arr))
	names := make(map[string]bool)
	for _, rawTool := range arr {
		obj, err := decodeObject(rawTool, "tool")
		if err != nil {
			return nil, err
		}
		if protocol != AnthropicMessages {
			kind, err := stringField(obj, "type", "tool", true)
			if err != nil {
				return nil, err
			}
			if kind != "function" {
				if native {
					continue
				}
				return nil, &UnsupportedError{Feature: "built-in tool " + kind}
			}
		} else if kind, err := stringField(obj, "type", "tool", false); err != nil {
			return nil, err
		} else if kind != "" && kind != "custom" {
			if native {
				continue
			}
			return nil, &UnsupportedError{Feature: "built-in tool " + kind}
		}
		if protocol == ChatCompletions {
			if !native {
				if err := allowedFields(obj, "tool", "type function"); err != nil {
					return nil, err
				}
			}
			obj, err = decodeObject(obj["function"], "tool.function")
			if err != nil {
				return nil, err
			}
		}
		schemaKey := "parameters"
		fields := "name description parameters strict type"
		if protocol == AnthropicMessages {
			schemaKey = "input_schema"
			fields = "type name description input_schema"
		}
		if !native {
			if err := allowedFields(obj, "tool", fields); err != nil {
				return nil, err
			}
		}
		name, err := stringField(obj, "name", "tool", true)
		if err != nil {
			return nil, err
		}
		if !validToolName(name) || names[name] {
			return nil, fmt.Errorf("invalid or duplicate tool name")
		}
		names[name] = true
		description, err := stringField(obj, "description", "tool", false)
		if err != nil {
			return nil, err
		}
		schema := obj[schemaKey]
		if len(schema) == 0 && protocol != AnthropicMessages {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		parameters, err := decodeObject(schema, "tool."+schemaKey)
		if err != nil {
			return nil, err
		}
		kind, err := stringField(parameters, "type", "tool schema", false)
		if err != nil {
			return nil, err
		} else if kind != "" && kind != "object" {
			return nil, fmt.Errorf("tool schema.type must be object")
		}
		strict, err := boolField(obj, "strict", "tool")
		if err != nil {
			return nil, err
		}
		if protocol == Responses {
			// Omitted and null strict both enable Responses schema normalization.
			if strict == nil {
				value := true
				strict = &value
			}
			if !native && *strict && (kind != "object" || !normalizedResponsesSchema(parameters)) {
				return nil, &UnsupportedError{Feature: "Responses strict function schema requiring normalization or unsupported schema keywords"}
			}
		}
		tools = append(tools, tool{name: name, description: description, parameters: schema, strict: strict})
	}
	return tools, nil
}

// normalizedResponsesSchema recognizes a conservative strict schema subset.
// It never normalizes schemas or resolves references: cross-protocol conversion
// is safe only when every object is already closed and every property required.
func normalizedResponsesSchema(schema object) bool {
	allowed := map[string]bool{"title": true, "description": true, "enum": true}
	if raw, ok := schema["anyOf"]; ok {
		allowed["anyOf"] = true
		branches, err := decodeArray(raw, "strict schema.anyOf", true)
		if err != nil {
			return false
		}
		for _, rawBranch := range branches {
			branch, err := decodeObject(rawBranch, "strict schema.anyOf branch")
			if err != nil || !normalizedResponsesSchema(branch) {
				return false
			}
		}
	} else {
		allowed["type"] = true
		var kind string
		if json.Unmarshal(schema["type"], &kind) != nil {
			// Nullable types preserve required fields without making them optional.
			var kinds []string
			if json.Unmarshal(schema["type"], &kinds) != nil || len(kinds) != 2 || kinds[0] == kinds[1] {
				return false
			}
			if kinds[0] == "null" {
				kind = kinds[1]
			} else if kinds[1] == "null" {
				kind = kinds[0]
			} else {
				return false
			}
		}
		switch kind {
		case "object":
			allowed["properties"], allowed["required"], allowed["additionalProperties"] = true, true, true
			additional, err := boolField(schema, "additionalProperties", "strict schema")
			if err != nil || additional == nil || *additional {
				return false
			}
			properties, err := decodeObject(schema["properties"], "strict schema.properties")
			if err != nil {
				return false
			}
			var required []string
			if json.Unmarshal(schema["required"], &required) != nil || required == nil || len(required) != len(properties) {
				return false
			}
			seen := make(map[string]bool, len(required))
			for _, name := range required {
				if _, ok := properties[name]; !ok || seen[name] {
					return false
				}
				seen[name] = true
			}
			for _, rawProperty := range properties {
				property, err := decodeObject(rawProperty, "strict schema property")
				if err != nil || !normalizedResponsesSchema(property) {
					return false
				}
			}
		case "array":
			allowed["items"] = true
			items, err := decodeObject(schema["items"], "strict schema.items")
			if err != nil || !normalizedResponsesSchema(items) {
				return false
			}
		case "string", "number", "integer", "boolean", "null":
		default:
			return false
		}
	}
	for key := range schema {
		if !allowed[key] {
			return false
		}
	}
	return true
}

func parseToolChoice(obj object, protocol string, native bool) (*toolChoice, *bool, error) {
	parallel, err := boolField(obj, "parallel_tool_calls", "request")
	if err != nil {
		return nil, nil, err
	}
	raw, ok := obj["tool_choice"]
	if !ok || isNull(raw) {
		return nil, parallel, nil
	}
	var mode string
	if protocol != AnthropicMessages && json.Unmarshal(raw, &mode) == nil {
		if mode != "auto" && mode != "none" && mode != "required" {
			return nil, nil, fmt.Errorf("invalid tool_choice")
		}
		return &toolChoice{mode: mode}, parallel, nil
	}
	choice, err := decodeObject(raw, "tool_choice")
	if err != nil {
		return nil, nil, err
	}
	kind, err := stringField(choice, "type", "tool_choice", true)
	if err != nil {
		return nil, nil, err
	}
	if !native {
		if err := allowedFields(choice, "tool_choice", "type name function disable_parallel_tool_use"); err != nil {
			return nil, nil, err
		}
	}
	if protocol == AnthropicMessages {
		disable, err := boolField(choice, "disable_parallel_tool_use", "tool_choice")
		if err != nil {
			return nil, nil, err
		}
		if disable != nil {
			value := !*disable
			parallel = &value
		}
		switch kind {
		case "auto", "none":
			return &toolChoice{mode: kind}, parallel, nil
		case "any":
			return &toolChoice{mode: "required"}, parallel, nil
		case "tool":
			mode = "function"
		default:
			if native {
				return nil, parallel, nil
			}
			return nil, nil, &UnsupportedError{Feature: "tool_choice " + kind}
		}
	} else if kind == "function" {
		mode = "function"
	} else if native {
		return nil, parallel, nil
	} else {
		return nil, nil, &UnsupportedError{Feature: "tool_choice " + kind}
	}
	if protocol == ChatCompletions {
		choice, err = decodeObject(choice["function"], "tool_choice.function")
		if err != nil {
			return nil, nil, err
		}
		if !native {
			if err := allowedFields(choice, "tool_choice.function", "name"); err != nil {
				return nil, nil, err
			}
		}
	}
	name, err := stringField(choice, "name", "tool_choice", true)
	if err != nil {
		return nil, nil, err
	}
	return &toolChoice{mode: mode, name: name}, parallel, nil
}

func renderRequest(r request, protocol string) (map[string]any, error) {
	obj := map[string]any{"model": r.model}
	if protocol == Responses {
		// Responses stores generated responses by default. Conversion from
		// a stateless conversation must not opt the caller into storage.
		obj["store"] = false
	}
	if r.stream != nil {
		obj["stream"] = *r.stream
	}
	if r.temperature != nil {
		if protocol == AnthropicMessages && *r.temperature > 1 {
			return nil, &UnsupportedError{Feature: "temperature > 1 for Anthropic"}
		}
		obj["temperature"] = *r.temperature
	}
	if r.topP != nil {
		obj["top_p"] = *r.topP
	}
	limitKey := "max_tokens"
	if protocol == Responses {
		limitKey = "max_output_tokens"
	}
	if r.maxTokens != nil {
		obj[limitKey] = *r.maxTokens
	} else if protocol == AnthropicMessages {
		obj[limitKey] = 4096
	}
	if len(r.stop) > 0 {
		if protocol == Responses {
			return nil, &UnsupportedError{Feature: "stop sequences for Responses"}
		}
		key := "stop"
		if protocol == AnthropicMessages {
			key = "stop_sequences"
		}
		obj[key] = r.stop
	}
	var messages []any
	var system []string
	conversation := false
	for _, m := range r.messages {
		if protocol != ChatCompletions && (m.role == "system" || m.role == "developer") {
			if conversation {
				return nil, &UnsupportedError{Feature: "system instructions after conversation messages"}
			}
			system = append(system, textParts(m.parts))
			continue
		}
		conversation = true
		parts, err := renderParts(m.parts, protocol, m.role)
		if err != nil {
			return nil, err
		}
		switch protocol {
		case ChatCompletions:
			msg := map[string]any{"role": m.role, "content": parts}
			if m.role == "tool" {
				msg["tool_call_id"] = m.toolID
			}
			if len(m.calls) > 0 {
				calls := make([]any, 0, len(m.calls))
				for _, call := range m.calls {
					calls = append(calls, chatCall(call))
				}
				msg["tool_calls"] = calls
				if len(m.parts) == 0 {
					msg["content"] = nil
				}
			}
			messages = append(messages, msg)
		case AnthropicMessages:
			role := m.role
			blocks := parts.([]any)
			if role == "tool" {
				role = "user"
				blocks = []any{map[string]any{"type": "tool_result", "tool_use_id": m.toolID, "content": blocks}}
			}
			for _, call := range m.calls {
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": call.id, "name": call.name, "input": json.RawMessage(call.arguments)})
			}
			// Messages treats adjacent messages with the same role as one turn.
			if len(messages) > 0 && messages[len(messages)-1].(map[string]any)["role"] == role {
				previous := messages[len(messages)-1].(map[string]any)
				previous["content"] = append(previous["content"].([]any), blocks...)
			} else {
				messages = append(messages, map[string]any{"role": role, "content": blocks})
			}
		case Responses:
			if m.role == "tool" {
				messages = append(messages, map[string]any{"type": "function_call_output", "call_id": m.toolID, "output": textParts(m.parts)})
				continue
			}
			if len(m.parts) > 0 || len(m.calls) == 0 {
				messages = append(messages, map[string]any{"type": "message", "role": m.role, "content": parts})
			}
			for _, call := range m.calls {
				messages = append(messages, map[string]any{"type": "function_call", "call_id": call.id, "name": call.name, "arguments": call.arguments})
			}
		}
	}
	if len(messages) == 0 {
		return nil, fmt.Errorf("request must contain conversation input")
	}
	key := "messages"
	if protocol == Responses {
		key = "input"
	}
	obj[key] = messages
	if len(system) > 0 {
		key := "system"
		if protocol == Responses {
			key = "instructions"
		}
		obj[key] = strings.Join(system, "\n\n")
	}
	if len(r.tools) > 0 {
		tools := make([]any, 0, len(r.tools))
		for _, tool := range r.tools {
			definition := map[string]any{"name": tool.name}
			if tool.description != "" {
				definition["description"] = tool.description
			}
			if protocol == AnthropicMessages {
				if tool.strict != nil && *tool.strict {
					return nil, &UnsupportedError{Feature: "strict function schema for Anthropic"}
				}
				definition["input_schema"] = tool.parameters
			} else {
				definition["parameters"] = tool.parameters
				if tool.strict != nil {
					definition["strict"] = *tool.strict
				} else if protocol == Responses {
					// Responses otherwise defaults function schemas to strict,
					// unlike Chat Completions and Anthropic custom tools.
					definition["strict"] = false
				}
				if protocol == Responses {
					definition["type"] = "function"
				} else {
					definition = map[string]any{"type": "function", "function": definition}
				}
			}
			tools = append(tools, definition)
		}
		obj["tools"] = tools
	}
	if r.choice != nil || (protocol == AnthropicMessages && r.parallel != nil) {
		choice := r.choice
		if choice == nil {
			choice = &toolChoice{mode: "auto"}
		}
		if protocol == AnthropicMessages {
			mode := choice.mode
			if mode == "required" {
				mode = "any"
			} else if mode == "function" {
				mode = "tool"
			}
			value := map[string]any{"type": mode}
			if choice.name != "" {
				value["name"] = choice.name
			}
			if r.parallel != nil {
				value["disable_parallel_tool_use"] = !*r.parallel
			}
			obj["tool_choice"] = value
		} else if choice.mode == "function" {
			value := map[string]any{"type": "function", "name": choice.name}
			if protocol == ChatCompletions {
				value = map[string]any{"type": "function", "function": map[string]any{"name": choice.name}}
			}
			obj["tool_choice"] = value
		} else {
			obj["tool_choice"] = choice.mode
		}
	}
	if protocol != AnthropicMessages && r.parallel != nil {
		obj["parallel_tool_calls"] = *r.parallel
	}
	return obj, nil
}

func chatCall(call toolCall) map[string]any {
	return map[string]any{"id": call.id, "type": "function", "function": map[string]any{"name": call.name, "arguments": call.arguments}}
}
