package protocol

import "fmt"

// Native Chat chunks can contain several choices and provider extensions. Keep
// those chunks intact while tracking standard function arguments independently
// for each (choice, tool) pair so malformed JSON cannot end as a successful call.
func (s *Stream) readNativeChatDelta(delta object, choiceIndex int64) error {
	for _, key := range []string{"role", "content", "refusal"} {
		if _, err := stringField(delta, key, "chunk delta", false); err != nil {
			return err
		}
	}
	raw := delta["tool_calls"]
	if len(raw) == 0 || isNull(raw) {
		return nil
	}
	calls, err := decodeArray(raw, "delta.tool_calls", false)
	if err != nil {
		return err
	}
	for _, rawCall := range calls {
		call, err := decodeObject(rawCall, "tool call delta")
		if err != nil {
			return err
		}
		index, err := eventIndex(call, "index")
		if err != nil {
			return err
		}
		kind, err := stringField(call, "type", "tool call delta", false)
		if err != nil {
			return err
		}
		key := [2]int64{choiceIndex, int64(index)}
		block := s.chatTools[key]
		if kind != "" && kind != "function" {
			if block == nil {
				if err := s.itemLimit(); err != nil {
					return err
				}
				s.chatTools[key] = &sourceBlock{kind: "native"}
			}
			continue // Custom/native tool formats are preserved as extensions.
		}
		if block != nil && block.kind == "native" {
			continue
		}
		function, err := decodeObject(call["function"], "tool call delta.function")
		if err != nil {
			return err
		}
		id, err := stringField(call, "id", "tool call delta", false)
		if err != nil {
			return err
		}
		name, err := stringField(function, "name", "tool call delta.function", false)
		if err != nil {
			return err
		}
		arguments, err := stringField(function, "arguments", "tool call delta.function", false)
		if err != nil {
			return err
		}
		if block == nil {
			if err := s.itemLimit(); err != nil {
				return err
			}
			block = &sourceBlock{kind: "function_call"}
			s.chatTools[key] = block
		}
		if id != "" {
			if block.callID != "" && block.callID != id {
				return fmt.Errorf("stream tool call changed identity")
			}
			if block.callID == "" {
				if err := s.reserve(len(id)); err != nil {
					return err
				}
				block.callID = id
			}
		}
		if name != "" && name != block.name {
			if len(block.name)+len(name) > 64 {
				return fmt.Errorf("streamed function name exceeds 64 bytes")
			}
			block.name += name
		}
		if err := s.retain(&block.arguments, arguments); err != nil {
			return err
		}
	}
	return nil
}

func (s *Stream) validateNativeChatTools() error {
	for _, call := range s.chatTools {
		if call.kind != "function_call" {
			continue
		}
		if call.callID == "" || !validToolName(call.name) {
			return fmt.Errorf("streamed function call requires id and valid name")
		}
		if _, err := decodeObject([]byte(call.arguments.String()), "streamed tool arguments"); err != nil {
			return err
		}
	}
	return nil
}
