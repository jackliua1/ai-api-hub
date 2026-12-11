package protocol_test

import (
	"strings"
	"testing"

	"ai-api-hub/internal/protocol"
)

func TestStreamPartialUsageDoesNotFabricateCounters(t *testing.T) {
	for _, from := range []string{protocol.AnthropicMessages, protocol.Responses} {
		for _, missing := range []string{"input", "output"} {
			t.Run(from+"/missing_"+missing, func(t *testing.T) {
				s := protocol.NewStream(from, protocol.ChatCompletions, "m")
				var events []streamEvent
				if from == protocol.AnthropicMessages {
					startUsage, finalUsage := `{"output_tokens":0}`, `{"output_tokens":2}`
					if missing == "output" {
						startUsage, finalUsage = `{"input_tokens":7,"output_tokens":0}`, `{}`
					}
					events = []streamEvent{
						{"message_start", `{"type":"message_start","message":{"id":"r","role":"assistant","content":[],"usage":` + startUsage + `}}`},
						{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":` + finalUsage + `}`},
						{"message_stop", `{"type":"message_stop"}`},
					}
				} else {
					usage := `{"input_tokens":7}`
					if missing == "input" {
						usage = `{"output_tokens":2}`
					}
					events = []streamEvent{{"response.completed", `{"type":"response.completed","response":{"id":"r","status":"completed","output":[],"usage":` + usage + `}}`}}
				}
				var final map[string]any
				missingKey, presentKey := "prompt_tokens", "completion_tokens"
				if missing == "output" {
					missingKey, presentKey = presentKey, missingKey
				}
				for _, event := range events {
					_, canonical, err := s.Translate(event.name, []byte(event.data))
					if err != nil {
						t.Fatal(err)
					}
					if canonical == nil {
						continue
					}
					if usage, ok := jsonObject(t, canonical)["usage"].(map[string]any); ok {
						if _, exists := usage[missingKey]; exists {
							t.Fatalf("missing counter became a measured zero: %s", canonical)
						}
						final = usage
					}
				}
				if !s.Done() || final[presentKey] == nil {
					t.Fatalf("terminal or measured counter missing: done=%v usage=%v", s.Done(), final)
				}
			})
		}
	}
}

func TestResponsesIncompletePreservesTerminalUsageAndOutput(t *testing.T) {
	for _, to := range protocols {
		t.Run(to, func(t *testing.T) {
			s := protocol.NewStream(protocol.Responses, to, "public")
			events := []streamEvent{
				{"response.created", `{"type":"response.created","response":{"id":"r","status":"in_progress","output":[]}}`},
				{"response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"m1","type":"message","role":"assistant","status":"in_progress","content":[]}}`},
				{"response.output_text.delta", `{"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"m1","delta":"abcd"}`},
				{"response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"m1","type":"message","role":"assistant","status":"incomplete","content":[{"type":"output_text","text":"abcd","annotations":[]}]}}`},
				{"response.incomplete", `{"type":"response.incomplete","response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"id":"m1","type":"message","role":"assistant","status":"incomplete","content":[{"type":"output_text","text":"abcd","annotations":[]}]}],"usage":{"input_tokens":7,"output_tokens":2}}}`},
			}
			var capture capturedStream
			var wire []byte
			for _, event := range events {
				frames, canonical, err := s.Translate(event.name, []byte(event.data))
				if err != nil {
					t.Fatalf("%s: %v", event.name, err)
				}
				wire = append(wire, frames...)
				capture.observe(t, canonical)
			}
			if !s.Done() || capture.text != "abcd" || capture.finish != "length" || capture.input != 7 || capture.output != 2 {
				t.Fatalf("done=%v capture=%+v", s.Done(), capture)
			}
			last := parseFrames(t, wire)
			lastEvent := last[len(last)-1]
			if to == protocol.Responses && (lastEvent.name != "response.incomplete" || strings.Contains(string(wire), "response.completed")) {
				t.Fatalf("truncation terminal changed: %s", wire)
			}
			if to == protocol.ChatCompletions && lastEvent.data != "[DONE]" {
				t.Fatalf("Chat terminal missing: %s", wire)
			}
			if to == protocol.AnthropicMessages && !strings.Contains(string(wire), `"stop_reason":"max_tokens"`) {
				t.Fatalf("Messages truncation reason missing: %s", wire)
			}
		})
	}
}

func TestNativeResponsesIncompletePreservesTruncatedToolArguments(t *testing.T) {
	s := protocol.NewStream(protocol.Responses, protocol.Responses, "")
	data := `{"type":"response.incomplete","response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"id":"f1","type":"function_call","call_id":"c1","name":"lookup","arguments":"{\"x\":","status":"incomplete"}],"usage":{"input_tokens":7,"output_tokens":2}}}`
	frames, canonical, err := s.Translate("response.incomplete", []byte(data))
	if err != nil || !s.Done() {
		t.Fatalf("done=%v err=%v", s.Done(), err)
	}
	if events := parseFrames(t, frames); len(events) != 1 || events[0].data != data {
		t.Fatalf("native truncated tool changed: %s", frames)
	}
	if usage := jsonObject(t, canonical)["usage"].(map[string]any); usage["completion_tokens"] != float64(2) {
		t.Fatalf("terminal usage lost: %s", canonical)
	}
}

func TestNativeChatCustomToolCanTerminate(t *testing.T) {
	s := protocol.NewStream(protocol.ChatCompletions, protocol.ChatCompletions, "")
	events := []string{
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c","type":"custom","custom":{"name":"f","input":"x"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":7,"completion_tokens":2}}`,
		`[DONE]`,
	}
	for _, data := range events {
		frames, _, err := s.Translate("", []byte(data))
		if err != nil {
			t.Fatal(err)
		}
		if got := parseFrames(t, frames); len(got) != 1 || got[0].data != data {
			t.Fatalf("native custom tool changed: %s", frames)
		}
	}
	if !s.Done() {
		t.Fatal("custom tool stream did not terminate")
	}
}
