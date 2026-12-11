package protocol

import "fmt"

func (s *Stream) readResponseEvent(event string, obj object) (streamUpdate, error) {
	var update streamUpdate
	kind, err := eventKind(event, obj)
	if err != nil {
		return update, err
	}
	native := s.to == Responses
	switch kind {
	case "response.created", "response.in_progress", "response.queued":
		if kind == "response.queued" && !native {
			return update, &UnsupportedError{Feature: "queued background response"}
		}
		response, err := decodeObject(obj["response"], "event.response")
		if err != nil {
			return update, err
		}
		if err := rejectError(response, "event.response"); err != nil {
			return update, err
		}
		status, err := stringField(response, "status", "event.response", false)
		if err != nil {
			return update, err
		}
		if status != "" && status != "in_progress" && status != "queued" {
			return update, fmt.Errorf("response start has invalid status %q", status)
		}
		if err := s.readIdentity(response, "created_at"); err != nil {
			return update, err
		}
		update.usage, err = parseUsage(response["usage"], Responses)
		if err != nil {
			return update, err
		}
		update.activity = true
		if !s.started {
			update.delta = map[string]any{"role": "assistant"}
		}
		return update, nil
	case "response.completed", "response.incomplete":
		response, err := decodeObject(obj["response"], "event.response")
		if err != nil {
			return update, err
		}
		status, err := stringField(response, "status", "event.response", false)
		if err != nil {
			return update, err
		}
		if kind == "response.incomplete" && status != "incomplete" {
			return update, fmt.Errorf("response.incomplete requires incomplete status")
		}
		finish, err := responseFinish(response, status, kind == "response.completed")
		if err != nil {
			return update, err
		}
		if err := s.readIdentity(response, "created_at"); err != nil {
			return update, err
		}
		items, err := decodeArray(response["output"], "response.output", false)
		if err != nil {
			return update, err
		}
		for index := range s.sourceItems {
			if index >= len(items) {
				return update, fmt.Errorf("completed response omitted an emitted output item")
			}
		}
		for index, rawItem := range items {
			item, err := decodeObject(rawItem, "response output item")
			if err != nil {
				return update, err
			}
			if kind == "response.completed" {
				itemStatus, err := stringField(item, "status", "response output item", false)
				if err != nil || itemStatus == "incomplete" {
					return update, fmt.Errorf("completed response contains an incomplete output item")
				}
			}
			if err := s.snapshotResponseItem(index, item, native, true, &update); err != nil {
				return update, err
			}
		}
		update.usage, err = parseUsage(response["usage"], Responses)
		if err != nil {
			return update, err
		}
		update.activity, update.terminal, update.finish = true, true, finish
		if finish == "stop" && s.nextTool > 0 {
			update.finish = "tool_calls"
		}
		return update, nil
	}
	if !s.started {
		return update, fmt.Errorf("%s received before response start", kind)
	}
	switch kind {
	case "response.output_item.added", "response.output_item.done":
		index, err := eventIndex(obj, "output_index")
		if err != nil {
			return update, err
		}
		item, err := decodeObject(obj["item"], "event.item")
		if err != nil {
			return update, err
		}
		if kind == "response.output_item.added" && s.sourceItems[index] != nil {
			return update, fmt.Errorf("duplicate response output item")
		}
		if err := s.snapshotResponseItem(index, item, native, kind == "response.output_item.done", &update); err != nil {
			return update, err
		}
	case "response.content_part.added", "response.content_part.done":
		index, err := eventIndex(obj, "output_index")
		if err != nil {
			return update, err
		}
		contentIndex, err := eventIndex(obj, "content_index")
		if err != nil {
			return update, err
		}
		item, err := s.responseItem(index, "message", "", "", "", &update)
		if err != nil {
			return update, err
		}
		if err := s.checkItemReference(item, obj); err != nil {
			return update, err
		}
		part, err := decodeObject(obj["part"], "event.part")
		if err != nil {
			return update, err
		}
		if kind == "response.content_part.added" && item.parts[contentIndex] != nil {
			return update, fmt.Errorf("duplicate response content part")
		}
		if err := s.snapshotResponsePart(item, contentIndex, part, native, &update); err != nil {
			return update, err
		}
		if kind == "response.content_part.done" && item.parts[contentIndex] != nil {
			item.parts[contentIndex].closed = true
		}
	case "response.output_text.delta", "response.output_text.done":
		index, err := eventIndex(obj, "output_index")
		if err != nil {
			return update, err
		}
		contentIndex, err := eventIndex(obj, "content_index")
		if err != nil {
			return update, err
		}
		item, err := s.responseItem(index, "message", "", "", "", &update)
		if err != nil {
			return update, err
		}
		if err := s.checkItemReference(item, obj); err != nil {
			return update, err
		}
		part, err := s.responsePart(item, contentIndex, "output_text")
		if err != nil {
			return update, err
		}
		field := "delta"
		if kind == "response.output_text.done" {
			field = "text"
		}
		text, err := textField(obj, field, "output text event")
		if err != nil {
			return update, err
		}
		if field == "text" {
			if part.closed && text != part.text.String() {
				return update, fmt.Errorf("completed response text changed")
			}
			text, err = s.suffix(&part.text, text)
			part.closed = true
		} else {
			if part.closed {
				return update, fmt.Errorf("text delta refers to a completed content part")
			}
			err = s.retain(&part.text, text)
		}
		if err != nil {
			return update, err
		}
		addText(&update, text)
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		index, err := eventIndex(obj, "output_index")
		if err != nil {
			return update, err
		}
		block := s.sourceItems[index]
		if block == nil || block.kind != "function_call" {
			return update, fmt.Errorf("function arguments refer to an unknown function call")
		}
		if err := s.checkItemReference(block, obj); err != nil {
			return update, err
		}
		if kind == "response.function_call_arguments.done" {
			full, err := textField(obj, "arguments", "function arguments done")
			if err != nil {
				return update, err
			}
			if err := s.completeArguments(block, full, &update); err != nil {
				return update, err
			}
		} else {
			if block.argsDone {
				return update, fmt.Errorf("argument delta refers to completed function arguments")
			}
			fragment, err := textField(obj, "delta", "function arguments delta")
			if err != nil {
				return update, err
			}
			if err := s.retain(&block.arguments, fragment); err != nil {
				return update, err
			}
			addCall(&update, block.toolIndex, "", "", fragment, false)
		}
	default:
		if !native {
			return update, &UnsupportedError{Feature: "Responses event " + kind}
		}
	}
	return update, nil
}

func (s *Stream) checkItemReference(item *sourceBlock, obj object) error {
	if item.closed {
		return fmt.Errorf("stream event refers to a completed output item")
	}
	id, err := stringField(obj, "item_id", "stream event", false)
	if err != nil {
		return err
	}
	if id != "" {
		if item.id != "" && item.id != id {
			return fmt.Errorf("stream event changed output item identity")
		}
		if item.id == "" {
			if err := s.reserve(len(id)); err != nil {
				return err
			}
			item.id = id
		}
	}
	return nil
}

func (s *Stream) responseItem(index int, kind, id, callID, name string, update *streamUpdate) (*sourceBlock, error) {
	if block := s.sourceItems[index]; block != nil {
		if block.kind != kind || (id != "" && block.id != "" && block.id != id) ||
			(callID != "" && block.callID != callID) || (name != "" && block.name != name) {
			return nil, fmt.Errorf("response output item changed identity")
		}
		if block.id == "" {
			block.id = id
		}
		return block, nil
	}
	if index < 0 || index >= maxStreamItems {
		return nil, fmt.Errorf("response output index exceeds limit")
	}
	if err := s.itemLimit(); err != nil {
		return nil, err
	}
	if err := s.reserve(len(id) + len(callID) + len(name)); err != nil {
		return nil, err
	}
	block := &sourceBlock{kind: kind, id: id, callID: callID, name: name, parts: make(map[int]*sourceBlock)}
	if kind == "function_call" {
		if callID == "" || !validToolName(name) {
			return nil, fmt.Errorf("function call requires call_id and valid name")
		}
		block.toolIndex = s.nextTool
		s.nextTool++
		addCall(update, block.toolIndex, callID, name, "", true)
	}
	s.sourceItems[index] = block
	return block, nil
}

func (s *Stream) responsePart(item *sourceBlock, index int, kind string) (*sourceBlock, error) {
	if part := item.parts[index]; part != nil {
		if part.kind != kind {
			return nil, fmt.Errorf("response content part changed type")
		}
		return part, nil
	}
	if err := s.itemLimit(); err != nil {
		return nil, err
	}
	part := &sourceBlock{kind: kind}
	item.parts[index] = part
	return part, nil
}

func (s *Stream) snapshotResponseItem(index int, obj object, native, complete bool, update *streamUpdate) error {
	kind, err := stringField(obj, "type", "output item", true)
	if err != nil {
		return err
	}
	id, err := stringField(obj, "id", "output item", false)
	if err != nil {
		return err
	}
	status := ""
	if complete {
		status, err = stringField(obj, "status", "output item", false)
		if err != nil {
			return err
		}
		if status != "" && status != "completed" && status != "incomplete" {
			return fmt.Errorf("output item did not complete")
		}
	}
	var callID, name string
	if kind == "function_call" {
		callID, err = stringField(obj, "call_id", "function call", true)
		if err != nil {
			return err
		}
		name, err = stringField(obj, "name", "function call", true)
		if err != nil {
			return err
		}
	} else if kind != "message" && !native {
		return &UnsupportedError{Feature: "Responses output type " + kind}
	}
	block, err := s.responseItem(index, kind, id, callID, name, update)
	if err != nil {
		return err
	}
	switch kind {
	case "message":
		role, err := stringField(obj, "role", "output message", false)
		if err != nil || (role != "" && role != "assistant") {
			return fmt.Errorf("output message.role must be assistant")
		}
		parts, err := decodeArray(obj["content"], "output message.content", false)
		if err != nil {
			return err
		}
		if complete {
			for contentIndex := range block.parts {
				if contentIndex >= len(parts) {
					return fmt.Errorf("completed output message omitted an emitted content part")
				}
			}
		}
		for contentIndex, rawPart := range parts {
			part, err := decodeObject(rawPart, "output content part")
			if err != nil {
				return err
			}
			if err := s.snapshotResponsePart(block, contentIndex, part, native, update); err != nil {
				return err
			}
		}
	case "function_call":
		arguments, err := textField(obj, "arguments", "function call")
		if err != nil {
			return err
		}
		if complete && status == "incomplete" {
			fragment, err := s.suffix(&block.arguments, arguments)
			if err != nil {
				return err
			}
			if fragment != "" {
				addCall(update, block.toolIndex, "", "", fragment, false)
			}
			block.argsDone = true
		} else if complete {
			if err := s.completeArguments(block, arguments, update); err != nil {
				return err
			}
		} else if arguments != "" {
			if err := s.retain(&block.arguments, arguments); err != nil {
				return err
			}
			addCall(update, block.toolIndex, "", "", arguments, false)
		}
	}
	if complete {
		block.closed = true
	}
	return nil
}

func (s *Stream) snapshotResponsePart(item *sourceBlock, index int, obj object, native bool, update *streamUpdate) error {
	kind, err := stringField(obj, "type", "content part", true)
	if err != nil {
		return err
	}
	if kind != "output_text" {
		if native {
			return nil
		}
		return &UnsupportedError{Feature: "Responses content type " + kind}
	}
	if !native {
		if raw := obj["annotations"]; len(raw) > 0 && !isNull(raw) {
			annotations, err := decodeArray(raw, "annotations", false)
			if err != nil {
				return err
			}
			if len(annotations) > 0 {
				return &UnsupportedError{Feature: "output text annotations"}
			}
		}
	}
	part, err := s.responsePart(item, index, kind)
	if err != nil {
		return err
	}
	text, err := textField(obj, "text", "content part")
	if err != nil {
		return err
	}
	if (part.closed || item.closed) && text != part.text.String() {
		return fmt.Errorf("completed response text changed")
	}
	fragment, err := s.suffix(&part.text, text)
	if err != nil {
		return err
	}
	addText(update, fragment)
	return nil
}
