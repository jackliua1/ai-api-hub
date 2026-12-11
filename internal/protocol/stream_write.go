package protocol

import (
	"encoding/json"
	"fmt"
)

func (s *Stream) emit(frames *[]byte, event string, obj map[string]any) error {
	if s.to == Responses {
		obj["type"] = event
		obj["sequence_number"] = s.sequence
		s.sequence++
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return fmt.Errorf("encode translated stream event: %w", err)
	}
	*frames = append(*frames, sseFrame(event, raw)...)
	return nil
}

func (s *Stream) writeUpdate(update streamUpdate) ([]byte, error) {
	var frames []byte
	if s.to == ChatCompletions {
		canonical, err := s.canonical(update)
		if err != nil {
			return nil, err
		}
		if canonical != nil {
			frames = append(frames, sseFrame("", canonical)...)
		}
		if update.terminal {
			frames = append(frames, sseFrame("", []byte("[DONE]"))...)
		}
		return frames, nil
	}
	if !s.outputStart && (update.activity || len(update.delta) > 0 || update.terminal) {
		if err := s.startOutput(&frames); err != nil {
			return nil, err
		}
	}
	if text, _ := update.delta["content"].(string); text != "" {
		if err := s.writeText(&frames, text); err != nil {
			return nil, err
		}
	}
	if calls, _ := update.delta["tool_calls"].([]any); len(calls) > 0 {
		for _, rawCall := range calls {
			call := rawCall.(map[string]any)
			if err := s.writeCall(&frames, call); err != nil {
				return nil, err
			}
		}
	}
	if update.terminal {
		if err := s.finishOutput(&frames); err != nil {
			return nil, err
		}
	}
	return frames, nil
}

func (s *Stream) startOutput(frames *[]byte) error {
	s.outputStart = true
	if s.to == AnthropicMessages {
		input, _ := s.usage.values()
		return s.emit(frames, "message_start", map[string]any{"type": "message_start", "message": map[string]any{
			"id": s.id, "type": "message", "role": "assistant", "model": s.model, "content": []any{},
			"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": input, "output_tokens": 0},
		}})
	}
	if err := s.emit(frames, "response.created", map[string]any{"response": s.responseObject("in_progress", false)}); err != nil {
		return err
	}
	return s.emit(frames, "response.in_progress", map[string]any{"response": s.responseObject("in_progress", false)})
}

func (s *Stream) newOutput(kind, id string) (*streamOutput, error) {
	if err := s.itemLimit(); err != nil {
		return nil, err
	}
	if err := s.reserve(len(id)); err != nil {
		return nil, err
	}
	output := &streamOutput{kind: kind, id: id, index: len(s.outputs)}
	s.outputs = append(s.outputs, output)
	return output, nil
}

func (s *Stream) writeText(frames *[]byte, text string) error {
	output := s.textOutput
	if output == nil {
		var err error
		output, err = s.newOutput("text", "msg_"+s.id)
		if err != nil {
			return err
		}
		s.textOutput = output
		if s.to == AnthropicMessages {
			if err := s.emit(frames, "content_block_start", map[string]any{"type": "content_block_start", "index": output.index,
				"content_block": map[string]any{"type": "text", "text": ""}}); err != nil {
				return err
			}
		} else {
			if err := s.emit(frames, "response.output_item.added", map[string]any{"output_index": output.index, "item": output.responseItem("in_progress", false)}); err != nil {
				return err
			}
			if err := s.emit(frames, "response.content_part.added", map[string]any{"item_id": output.id, "output_index": output.index, "content_index": 0,
				"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}}); err != nil {
				return err
			}
		}
	}
	if err := s.retain(&output.text, text); err != nil {
		return err
	}
	if s.to == AnthropicMessages {
		return s.emit(frames, "content_block_delta", map[string]any{"type": "content_block_delta", "index": output.index,
			"delta": map[string]any{"type": "text_delta", "text": text}})
	}
	return s.emit(frames, "response.output_text.delta", map[string]any{"item_id": output.id, "output_index": output.index, "content_index": 0, "delta": text, "logprobs": []any{}})
}

func (s *Stream) writeCall(frames *[]byte, call map[string]any) error {
	index := call["index"].(int)
	function := call["function"].(map[string]any)
	id, _ := call["id"].(string)
	name, _ := function["name"].(string)
	arguments, _ := function["arguments"].(string)
	output := s.tools[index]
	if output == nil {
		if id == "" || !validToolName(name) {
			return fmt.Errorf("initial tool delta requires id and function name")
		}
		var err error
		output, err = s.newOutput("tool", "fc_"+id)
		if err != nil {
			return err
		}
		output.callID, output.name = id, name
		s.tools[index] = output
		if s.to == AnthropicMessages {
			if err := s.emit(frames, "content_block_start", map[string]any{"type": "content_block_start", "index": output.index,
				"content_block": map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{}}}); err != nil {
				return err
			}
		} else {
			if err := s.emit(frames, "response.output_item.added", map[string]any{"output_index": output.index, "item": output.responseItem("in_progress", false)}); err != nil {
				return err
			}
		}
	} else if (id != "" && output.callID != id) || (name != "" && output.name != name) {
		return fmt.Errorf("stream tool call changed identity")
	}
	if arguments == "" {
		return nil
	}
	if err := s.retain(&output.arguments, arguments); err != nil {
		return err
	}
	if s.to == AnthropicMessages {
		return s.emit(frames, "content_block_delta", map[string]any{"type": "content_block_delta", "index": output.index,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": arguments}})
	}
	return s.emit(frames, "response.function_call_arguments.delta", map[string]any{"item_id": output.id, "output_index": output.index, "delta": arguments})
}

func (s *Stream) finishOutput(frames *[]byte) error {
	for _, output := range s.outputs {
		if output.kind == "tool" {
			if _, err := decodeObject([]byte(output.arguments.String()), "streamed tool arguments"); err != nil {
				return err
			}
		}
	}
	finish := s.finish
	if finish == "" {
		finish = "stop"
		if len(s.tools) > 0 {
			finish = "tool_calls"
		}
	}
	if s.to == AnthropicMessages {
		if finish == "content_filter" {
			return &UnsupportedError{Feature: "content_filter stop reason for Anthropic"}
		}
		for _, output := range s.outputs {
			if err := s.emit(frames, "content_block_stop", map[string]any{"type": "content_block_stop", "index": output.index}); err != nil {
				return err
			}
		}
		obj := map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": toAnthropicFinish(finish), "stop_sequence": nil}}
		if s.usageSeen {
			obj["usage"] = s.usage.render(AnthropicMessages)
		} else {
			obj["usage"] = map[string]any{"output_tokens": 0}
		}
		if err := s.emit(frames, "message_delta", obj); err != nil {
			return err
		}
		return s.emit(frames, "message_stop", map[string]any{"type": "message_stop"})
	}
	for _, output := range s.outputs {
		if output.kind == "text" {
			if err := s.emit(frames, "response.output_text.done", map[string]any{"item_id": output.id, "output_index": output.index, "content_index": 0, "text": output.text.String(), "logprobs": []any{}}); err != nil {
				return err
			}
			if err := s.emit(frames, "response.content_part.done", map[string]any{"item_id": output.id, "output_index": output.index, "content_index": 0,
				"part": map[string]any{"type": "output_text", "text": output.text.String(), "annotations": []any{}}}); err != nil {
				return err
			}
		} else {
			if err := s.emit(frames, "response.function_call_arguments.done", map[string]any{"item_id": output.id, "output_index": output.index, "arguments": output.arguments.String()}); err != nil {
				return err
			}
		}
		if err := s.emit(frames, "response.output_item.done", map[string]any{"output_index": output.index, "item": output.responseItem("completed", true)}); err != nil {
			return err
		}
	}
	status, event := "completed", "response.completed"
	if finish == "length" || finish == "content_filter" {
		status, event = "incomplete", "response.incomplete"
	}
	return s.emit(frames, event, map[string]any{"response": s.responseObject(status, true)})
}

func (output *streamOutput) responseItem(status string, full bool) map[string]any {
	if output.kind == "text" {
		content := []any{}
		if full {
			content = append(content, map[string]any{"type": "output_text", "text": output.text.String(), "annotations": []any{}})
		}
		return map[string]any{"id": output.id, "type": "message", "role": "assistant", "status": status, "content": content}
	}
	arguments := ""
	if full {
		arguments = output.arguments.String()
	}
	return map[string]any{"id": output.id, "type": "function_call", "call_id": output.callID, "name": output.name,
		"arguments": arguments, "status": status}
}

func (s *Stream) responseObject(status string, full bool) map[string]any {
	output := make([]any, 0, len(s.outputs))
	if full {
		for _, item := range s.outputs {
			output = append(output, item.responseItem("completed", true))
		}
	}
	obj := map[string]any{"id": s.id, "object": "response", "model": s.model, "created_at": s.created, "status": status,
		"output": output, "error": nil, "incomplete_details": nil, "usage": nil}
	if status == "incomplete" {
		reason := "max_output_tokens"
		if s.finish == "content_filter" {
			reason = "content_filter"
		}
		obj["incomplete_details"] = map[string]any{"reason": reason}
	}
	if full && s.usageSeen {
		obj["usage"] = s.usage.render(Responses)
	}
	return obj
}
