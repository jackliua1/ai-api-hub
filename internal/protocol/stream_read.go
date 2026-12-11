package protocol

import "fmt"

func (s *Stream) readChatChunk(obj object) (streamUpdate, error) {
	var update streamUpdate
	if err := s.readIdentity(obj, "created"); err != nil {
		return update, err
	}
	usage, err := parseUsage(obj["usage"], ChatCompletions)
	if err != nil {
		return update, err
	}
	update.usage = usage
	if len(obj["choices"]) == 0 && usage != nil {
		update.activity = true
		return update, nil
	}
	choices, err := decodeArray(obj["choices"], "chunk.choices", false)
	if err != nil {
		return update, err
	}
	if s.to != ChatCompletions && len(choices) > 1 {
		return update, &UnsupportedError{Feature: "multiple streaming choices"}
	}
	for position, rawChoice := range choices {
		choice, err := decodeObject(rawChoice, "chunk choice")
		if err != nil {
			return update, err
		}
		index, err := intField(choice, "index", "chunk choice", 0, false)
		if err != nil {
			return update, err
		}
		if s.to != ChatCompletions && index != nil && *index != 0 {
			return update, &UnsupportedError{Feature: "nonzero streaming choice index"}
		}
		finish, err := stringField(choice, "finish_reason", "chunk choice", false)
		if err != nil {
			return update, err
		}
		if s.to != ChatCompletions {
			if err := checkChatFinish(finish); err != nil {
				return update, err
			}
			if finish == "content_filter" {
				return update, fmt.Errorf("upstream stream stopped by content filter")
			}
		}
		if finish != "" {
			update.finish = finish
		}
		if len(choice["delta"]) == 0 {
			if finish == "" {
				return update, fmt.Errorf("chunk choice requires delta or finish_reason")
			}
			continue
		}
		delta, err := decodeObject(choice["delta"], "chunk delta")
		if err != nil {
			return update, err
		}
		if s.to == ChatCompletions {
			// Canonical is the entire original object, including every choice.
			// Validate standard fragments without discarding native extensions.
			choiceIndex := int64(position)
			if index != nil {
				choiceIndex = *index
			}
			if err := s.readNativeChatDelta(delta, choiceIndex); err != nil {
				return update, err
			}
			continue
		}
		if err := allowedFields(delta, "chunk delta", "role content tool_calls refusal"); err != nil {
			return update, err
		}
		role, err := stringField(delta, "role", "chunk delta", false)
		if err != nil || (role != "" && role != "assistant") {
			return update, fmt.Errorf("chunk delta.role must be assistant")
		}
		if role != "" {
			if update.delta == nil {
				update.delta = make(map[string]any)
			}
			update.delta["role"] = role
		}
		text, err := stringField(delta, "content", "chunk delta", false)
		if err != nil {
			return update, err
		}
		addText(&update, text)
		refusal, err := stringField(delta, "refusal", "chunk delta", false)
		if err != nil {
			return update, err
		}
		if refusal != "" {
			return update, &UnsupportedError{Feature: "streaming refusal"}
		}
		if raw, ok := delta["tool_calls"]; ok && !isNull(raw) {
			calls, err := decodeArray(raw, "delta.tool_calls", false)
			if err != nil {
				return update, err
			}
			for _, rawCall := range calls {
				call, err := decodeObject(rawCall, "tool call delta")
				if err != nil {
					return update, err
				}
				if err := allowedFields(call, "tool call delta", "index id type function"); err != nil {
					return update, err
				}
				index, err := eventIndex(call, "index")
				if err != nil {
					return update, err
				}
				kind, err := stringField(call, "type", "tool call delta", false)
				if err != nil {
					return update, err
				}
				if kind != "" && kind != "function" {
					return update, &UnsupportedError{Feature: "tool call type " + kind}
				}
				function, err := decodeObject(call["function"], "tool call delta.function")
				if err != nil {
					return update, err
				}
				if err := allowedFields(function, "tool call delta.function", "name arguments"); err != nil {
					return update, err
				}
				id, err := stringField(call, "id", "tool call delta", false)
				if err != nil {
					return update, err
				}
				name, err := stringField(function, "name", "tool call delta.function", false)
				if err != nil {
					return update, err
				}
				arguments, err := stringField(function, "arguments", "tool call delta.function", false)
				if err != nil {
					return update, err
				}
				// Unlike arguments, names/ids are required on the first fragment.
				// A partial name cannot be announced in Messages/Responses and
				// then changed after its output item has started.
				if _, ok := s.tools[index]; !ok && (id == "" || !validToolName(name)) {
					return update, fmt.Errorf("initial tool call delta requires id and function name")
				}
				addCall(&update, index, id, name, arguments, id != "" || name != "")
			}
		}
	}
	update.activity = len(choices) > 0 || usage != nil
	return update, nil
}

func (s *Stream) readMessageEvent(event string, obj object) (streamUpdate, error) {
	var update streamUpdate
	kind, err := eventKind(event, obj)
	if err != nil {
		return update, err
	}
	native := s.to == AnthropicMessages
	if kind == "ping" {
		return update, nil
	}
	if kind == "message_start" {
		if s.started {
			return update, fmt.Errorf("duplicate message_start")
		}
		message, err := decodeObject(obj["message"], "message_start.message")
		if err != nil {
			return update, err
		}
		if err := s.readIdentity(message, "created"); err != nil {
			return update, err
		}
		if role, err := stringField(message, "role", "message_start.message", false); err != nil || (role != "" && role != "assistant") {
			return update, fmt.Errorf("message_start.message.role must be assistant")
		}
		update.usage, err = parseUsage(message["usage"], AnthropicMessages)
		if update.usage != nil {
			// message_start reports a provisional output count. Only the final
			// message_delta can establish precise completion usage.
			update.usage.output = nil
		}
		update.delta = map[string]any{"role": "assistant"}
		update.activity = true
		return update, err
	}
	if !s.started {
		return update, fmt.Errorf("%s received before message_start", kind)
	}
	switch kind {
	case "content_block_start":
		index, err := eventIndex(obj, "index")
		if err != nil {
			return update, err
		}
		if s.sourceBlocks[index] != nil {
			return update, fmt.Errorf("duplicate content block index")
		}
		if err := s.itemLimit(); err != nil {
			return update, err
		}
		content, err := decodeObject(obj["content_block"], "content_block")
		if err != nil {
			return update, err
		}
		blockKind, err := stringField(content, "type", "content_block", true)
		if err != nil {
			return update, err
		}
		if err := s.reserve(len(blockKind)); err != nil {
			return update, err
		}
		block := &sourceBlock{kind: blockKind}
		s.sourceBlocks[index] = block
		switch blockKind {
		case "text":
			if !native {
				if err := allowedFields(content, "content_block", "type text citations"); err != nil {
					return update, err
				}
				if raw := content["citations"]; len(raw) > 0 && !isNull(raw) && string(raw) != "[]" {
					return update, &UnsupportedError{Feature: "text citations"}
				}
			}
			text, err := textField(content, "text", "content_block")
			if err != nil {
				return update, err
			}
			addText(&update, text)
		case "tool_use":
			call, err := parseAnthropicCall(content, native)
			if err != nil {
				return update, err
			}
			if err := s.reserve(len(call.id) + len(call.name) + len(call.arguments)); err != nil {
				return update, err
			}
			block.callID, block.name, block.seed, block.toolIndex = call.id, call.name, call.arguments, s.nextTool
			s.nextTool++
			addCall(&update, block.toolIndex, call.id, call.name, "", true)
		default:
			if !native {
				return update, &UnsupportedError{Feature: "content block " + blockKind}
			}
		}
	case "content_block_delta":
		index, err := eventIndex(obj, "index")
		if err != nil {
			return update, err
		}
		block := s.sourceBlocks[index]
		if block == nil || block.closed {
			return update, fmt.Errorf("delta refers to an inactive content block")
		}
		delta, err := decodeObject(obj["delta"], "content block delta")
		if err != nil {
			return update, err
		}
		deltaKind, err := stringField(delta, "type", "content block delta", true)
		if err != nil {
			return update, err
		}
		switch deltaKind {
		case "text_delta":
			if block.kind != "text" {
				return update, fmt.Errorf("text delta refers to a non-text block")
			}
			text, err := textField(delta, "text", "text delta")
			if err != nil {
				return update, err
			}
			addText(&update, text)
		case "input_json_delta":
			if block.kind != "tool_use" {
				return update, fmt.Errorf("input JSON delta refers to a non-tool block")
			}
			fragment, err := textField(delta, "partial_json", "input JSON delta")
			if err != nil {
				return update, err
			}
			if err := s.retain(&block.arguments, fragment); err != nil {
				return update, err
			}
			addCall(&update, block.toolIndex, "", "", fragment, false)
		default:
			if !native {
				return update, &UnsupportedError{Feature: "content block delta " + deltaKind}
			}
		}
	case "content_block_stop":
		index, err := eventIndex(obj, "index")
		if err != nil {
			return update, err
		}
		block := s.sourceBlocks[index]
		if block == nil || block.closed {
			return update, fmt.Errorf("stop refers to an inactive content block")
		}
		if block.kind == "tool_use" {
			if block.arguments.Len() == 0 {
				addCall(&update, block.toolIndex, "", "", block.seed, false)
				if err := s.retain(&block.arguments, block.seed); err != nil {
					return update, err
				}
			}
			if _, err := decodeObject([]byte(block.arguments.String()), "streamed tool arguments"); err != nil {
				return update, err
			}
		}
		block.closed = true
	case "message_delta":
		delta, err := decodeObject(obj["delta"], "message_delta.delta")
		if err != nil {
			return update, err
		}
		reason, err := stringField(delta, "stop_reason", "message_delta.delta", false)
		if err != nil {
			return update, err
		}
		update.finish, err = anthropicFinish(reason, native)
		if err != nil {
			return update, err
		}
		update.usage, err = parseUsage(obj["usage"], AnthropicMessages)
		if err != nil {
			return update, err
		}
	case "message_stop":
		for _, block := range s.sourceBlocks {
			if !block.closed {
				return update, fmt.Errorf("message stopped with an open content block")
			}
		}
		update.terminal = true
	default:
		if !native {
			return update, &UnsupportedError{Feature: "Anthropic event " + kind}
		}
	}
	return update, nil
}

// A done event contains a full snapshot. The suffix helper ensures neither text
// nor tool arguments are replayed when the provider also sent delta events.
func (s *Stream) completeArguments(block *sourceBlock, full string, update *streamUpdate) error {
	if block.argsDone && full != block.arguments.String() {
		return fmt.Errorf("completed function arguments changed")
	}
	fragment, err := s.suffix(&block.arguments, full)
	if err != nil {
		return err
	}
	if _, err := decodeObject([]byte(full), "streamed tool arguments"); err != nil {
		return err
	}
	if fragment != "" {
		addCall(update, block.toolIndex, "", "", fragment, false)
	}
	block.argsDone = true
	return nil
}
