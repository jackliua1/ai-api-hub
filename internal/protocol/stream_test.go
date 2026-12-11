package protocol_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"ai-api-hub/internal/protocol"
)

type streamEvent struct{ name, data string }

func chatEvents() []streamEvent {
	return []streamEvent{
		{"", `{"id":"r1","model":"upstream","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`},
		{"", `{"id":"r1","choices":[{"index":0,"delta":{"content":"你"}}]}`},
		{"", `{"id":"r1","choices":[{"index":0,"delta":{"content":"好"}}]}`},
		{"", `{"id":"r1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"x\":"}}]}}]}`},
		{"", `{"id":"r1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}`},
		{"", `{"id":"r1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`},
		{"", `{"id":"r1","choices":[],"usage":{"prompt_tokens":13,"completion_tokens":5,"total_tokens":18}}`},
		{"", `[DONE]`},
	}
}

func messageEvents() []streamEvent {
	return []streamEvent{
		{"message_start", `{"type":"message_start","message":{"id":"r1","type":"message","role":"assistant","model":"upstream","content":[],"stop_reason":null,"usage":{"input_tokens":13,"output_tokens":0}}}`},
		{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"你"}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"好"}}`},
		{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_1","name":"lookup","input":{}}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"x\":"}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"1}"}}`},
		{"content_block_stop", `{"type":"content_block_stop","index":1}`},
		{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":5}}`},
		{"message_stop", `{"type":"message_stop"}`},
	}
}

func responseEvents() []streamEvent {
	return []streamEvent{
		{"response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"r1","model":"upstream","status":"in_progress","output":[]}}`},
		{"response.in_progress", `{"type":"response.in_progress","sequence_number":1,"response":{"id":"r1","model":"upstream","status":"in_progress","output":[]}}`},
		{"response.output_item.added", `{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"msg1","type":"message","role":"assistant","status":"in_progress","content":[]}}`},
		{"response.content_part.added", `{"type":"response.content_part.added","sequence_number":3,"output_index":0,"content_index":0,"item_id":"msg1","part":{"type":"output_text","text":"","annotations":[]}}`},
		{"response.output_text.delta", `{"type":"response.output_text.delta","sequence_number":4,"output_index":0,"content_index":0,"item_id":"msg1","delta":"你"}`},
		{"response.output_text.delta", `{"type":"response.output_text.delta","sequence_number":5,"output_index":0,"content_index":0,"item_id":"msg1","delta":"好"}`},
		{"response.output_text.done", `{"type":"response.output_text.done","sequence_number":6,"output_index":0,"content_index":0,"item_id":"msg1","text":"你好"}`},
		{"response.content_part.done", `{"type":"response.content_part.done","sequence_number":7,"output_index":0,"content_index":0,"item_id":"msg1","part":{"type":"output_text","text":"你好","annotations":[]}}`},
		{"response.output_item.done", `{"type":"response.output_item.done","sequence_number":8,"output_index":0,"item":{"id":"msg1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"你好","annotations":[]}]}}`},
		{"response.output_item.added", `{"type":"response.output_item.added","sequence_number":9,"output_index":1,"item":{"type":"function_call","id":"fc1","call_id":"call_1","name":"lookup","arguments":"","status":"in_progress"}}`},
		{"response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","sequence_number":10,"output_index":1,"item_id":"fc1","delta":"{\"x\":"}`},
		{"response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","sequence_number":11,"output_index":1,"item_id":"fc1","delta":"1}"}`},
		{"response.function_call_arguments.done", `{"type":"response.function_call_arguments.done","sequence_number":12,"output_index":1,"item_id":"fc1","arguments":"{\"x\":1}"}`},
		{"response.output_item.done", `{"type":"response.output_item.done","sequence_number":13,"output_index":1,"item":{"type":"function_call","id":"fc1","call_id":"call_1","name":"lookup","arguments":"{\"x\":1}","status":"completed"}}`},
		{"response.completed", `{"type":"response.completed","sequence_number":14,"response":{"id":"r1","model":"upstream","status":"completed","output":[{"id":"msg1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"你好","annotations":[]}]},{"id":"fc1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"x\":1}","status":"completed"}],"usage":{"input_tokens":13,"output_tokens":5,"total_tokens":18}}}`},
	}
}

func parseFrames(t *testing.T, frames []byte) []streamEvent {
	t.Helper()
	scanner := bufio.NewScanner(bytes.NewReader(frames))
	var events []streamEvent
	var name string
	var data []string
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if len(data) > 0 {
				events = append(events, streamEvent{name, strings.Join(data, "\n")})
			}
			name, data = "", nil
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimPrefix(strings.TrimPrefix(line, "event:"), " ")
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		default:
			t.Fatalf("unexpected SSE line %q", line)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(data) > 0 || !bytes.HasSuffix(frames, []byte("\n\n")) {
		t.Fatalf("not complete SSE frames: %s", frames)
	}
	return events
}

type capturedStream struct {
	text, arguments string
	name, id        string
	input, output   float64
	finish          string
}

func (c *capturedStream) observe(t *testing.T, raw []byte) {
	t.Helper()
	if raw == nil {
		return
	}
	obj := jsonObject(t, raw)
	if usage, ok := obj["usage"].(map[string]any); ok {
		if n, ok := usage["prompt_tokens"].(float64); ok {
			c.input = n
		}
		if n, ok := usage["completion_tokens"].(float64); ok {
			c.output = n
		}
	}
	choices, _ := obj["choices"].([]any)
	for _, rawChoice := range choices {
		choice := rawChoice.(map[string]any)
		if finish, _ := choice["finish_reason"].(string); finish != "" {
			c.finish = finish
		}
		delta, _ := choice["delta"].(map[string]any)
		if text, _ := delta["content"].(string); text != "" {
			c.text += text
		}
		calls, _ := delta["tool_calls"].([]any)
		for _, rawCall := range calls {
			call := rawCall.(map[string]any)
			if id, _ := call["id"].(string); id != "" {
				c.id = id
			}
			function := call["function"].(map[string]any)
			if name, _ := function["name"].(string); name != "" {
				c.name = name
			}
			arguments, _ := function["arguments"].(string)
			c.arguments += arguments
		}
	}
}

func (c capturedStream) check(t *testing.T) {
	t.Helper()
	if c.text != "你好" || c.arguments != `{"x":1}` || c.id != "call_1" || c.name != "lookup" || c.input != 13 || c.output != 5 || c.finish != "tool_calls" {
		t.Errorf("stream content/tools/usage/finish mismatch: %+v", c)
	}
}

func TestStreamMatrixToolsUsageAndLifecycle(t *testing.T) {
	fixtures := map[string][]streamEvent{protocol.ChatCompletions: chatEvents(), protocol.AnthropicMessages: messageEvents(), protocol.Responses: responseEvents()}
	for _, from := range protocols {
		for _, to := range protocols {
			t.Run(from+"/"+to, func(t *testing.T) {
				s := protocol.NewStream(from, to, "public")
				var frames []byte
				var capture capturedStream
				for i, e := range fixtures[from] {
					out, canonical, err := s.Translate(e.name, []byte(e.data))
					if err != nil {
						t.Fatalf("event %d %s: %v", i, e.name, err)
					}
					frames = append(frames, out...)
					capture.observe(t, canonical)
					if s.Done() && i != len(fixtures[from])-1 {
						t.Fatalf("Done too early at event %d", i)
					}
				}
				if !s.Done() {
					t.Fatal("stream did not complete")
				}
				capture.check(t)
				events := parseFrames(t, frames)
				// Re-read the generated wire protocol, not only the internal
				// canonical result. This verifies both sides of every pair.
				roundTrip := protocol.NewStream(to, protocol.ChatCompletions, "public")
				var back capturedStream
				for i, e := range events {
					_, canonical, err := roundTrip.Translate(e.name, []byte(e.data))
					if err != nil {
						t.Fatalf("read generated event %d %s: %v\n%s", i, e.name, err, e.data)
					}
					back.observe(t, canonical)
				}
				if !roundTrip.Done() {
					t.Fatal("generated stream missing terminator")
				}
				back.check(t)
				if to == protocol.Responses && from != to {
					checkResponseLifecycle(t, events)
				}
				if to == protocol.AnthropicMessages && from != to {
					checkMessageLifecycle(t, events)
				}
			})
		}
	}
}

func checkResponseLifecycle(t *testing.T, events []streamEvent) {
	t.Helper()
	seen := make(map[string]int)
	itemIDs := make(map[float64]string)
	for sequence, e := range events {
		obj := jsonObject(t, []byte(e.data))
		if obj["sequence_number"] != float64(sequence) || obj["type"] != e.name {
			t.Errorf("invalid sequence/type at %d: %s", sequence, e.data)
		}
		seen[e.name]++
		if e.name == "response.output_item.added" {
			index := obj["output_index"].(float64)
			itemIDs[index] = obj["item"].(map[string]any)["id"].(string)
		}
		if id, _ := obj["item_id"].(string); id != "" {
			if itemIDs[obj["output_index"].(float64)] != id {
				t.Errorf("unstable item id: %s", e.data)
			}
		}
	}
	for _, name := range []string{"response.created", "response.in_progress", "response.content_part.added", "response.output_text.delta", "response.output_text.done", "response.content_part.done", "response.function_call_arguments.delta", "response.function_call_arguments.done", "response.completed"} {
		if seen[name] == 0 {
			t.Errorf("missing lifecycle event %s", name)
		}
	}
	if seen["response.output_item.added"] != 2 || seen["response.output_item.done"] != 2 {
		t.Errorf("item lifecycle incomplete: %v", seen)
	}
	final := jsonObject(t, []byte(events[len(events)-1].data))["response"].(map[string]any)
	if final["model"] != "public" || final["status"] != "completed" {
		t.Errorf("final envelope: %v", final)
	}
	items := final["output"].([]any)
	text := items[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]
	if len(items) != 2 || text != "你好" || items[1].(map[string]any)["arguments"] != `{"x":1}` {
		t.Errorf("final output not fully assembled: %v", final)
	}
	usage := final["usage"].(map[string]any)
	if usage["input_tokens"] != float64(13) || usage["output_tokens"] != float64(5) {
		t.Errorf("final usage: %v", usage)
	}
}

func checkMessageLifecycle(t *testing.T, events []streamEvent) {
	t.Helper()
	if events[0].name != "message_start" || events[len(events)-1].name != "message_stop" || events[len(events)-2].name != "message_delta" {
		t.Fatalf("incomplete message envelope: %v", events)
	}
	starts, stops := make(map[float64]bool), make(map[float64]bool)
	var arguments string
	for _, e := range events {
		obj := jsonObject(t, []byte(e.data))
		switch e.name {
		case "content_block_start":
			index := obj["index"].(float64)
			if starts[index] {
				t.Errorf("duplicate block start %v", index)
			}
			starts[index] = true
		case "content_block_delta":
			index := obj["index"].(float64)
			if !starts[index] || stops[index] {
				t.Errorf("delta outside block %v", index)
			}
			delta := obj["delta"].(map[string]any)
			if delta["type"] == "input_json_delta" {
				arguments += delta["partial_json"].(string)
			}
		case "content_block_stop":
			stops[obj["index"].(float64)] = true
		}
	}
	if len(starts) != 2 || len(stops) != 2 || arguments != `{"x":1}` {
		t.Errorf("blocks/arguments: starts=%v stops=%v args=%s", starts, stops, arguments)
	}
	usage := jsonObject(t, []byte(events[len(events)-2].data))["usage"].(map[string]any)
	if usage["input_tokens"] != float64(13) || usage["output_tokens"] != float64(5) {
		t.Errorf("message final usage: %v", usage)
	}
}

func TestResponseCompletedHydratesWithoutReplayingDeltas(t *testing.T) {
	fixtures := responseEvents()
	for _, to := range protocols {
		t.Run(to, func(t *testing.T) {
			for _, prefix := range []int{0, 1, 6, len(fixtures) - 1} {
				s := protocol.NewStream(protocol.Responses, to, "public")
				var capture capturedStream
				for _, e := range fixtures[:prefix] {
					_, canonical, err := s.Translate(e.name, []byte(e.data))
					if err != nil {
						t.Fatal(err)
					}
					capture.observe(t, canonical)
				}
				final := fixtures[len(fixtures)-1]
				_, canonical, err := s.Translate(final.name, []byte(final.data))
				if err != nil {
					t.Fatalf("prefix %d: %v", prefix, err)
				}
				capture.observe(t, canonical)
				capture.check(t)
				if !s.Done() {
					t.Fatal("missing Done")
				}
			}
		})
	}
}

func TestNativeChatPreservesAllChoicesAndMultilineData(t *testing.T) {
	data := "{\n  \"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"}},{\"index\":1,\"delta\":{\"content\":\"b\",\"reasoning_content\":\"r\"}}],\n  \"vendor\":true\n}"
	s := protocol.NewStream(protocol.ChatCompletions, protocol.ChatCompletions, "")
	frames, canonical, err := s.Translate("message", []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	events := parseFrames(t, frames)
	if len(events) != 1 || events[0].data != data || events[0].name != "message" {
		t.Errorf("native frame changed: %s", frames)
	}
	obj := jsonObject(t, canonical)
	if len(obj["choices"].([]any)) != 2 || obj["vendor"] != true {
		t.Errorf("canonical dropped native choices/extensions: %s", canonical)
	}
	_, _, err = s.Translate("", []byte("[DONE]"))
	if err != nil || !s.Done() {
		t.Errorf("Done: %v", err)
	}
}

func TestNativeAdvancedEventsRemainIntact(t *testing.T) {
	events := []streamEvent{
		messageEvents()[0],
		{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"secret"}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"opaque"}}`},
		{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`},
		{"message_stop", `{"type":"message_stop"}`},
	}
	s := protocol.NewStream(protocol.AnthropicMessages, protocol.AnthropicMessages, "")
	for _, e := range events {
		frames, canonical, err := s.Translate(e.name, []byte(e.data))
		if err != nil {
			t.Fatal(err)
		}
		got := parseFrames(t, frames)
		if len(got) != 1 || got[0] != e {
			t.Errorf("native event changed: %s", frames)
		}
		if bytes.Contains(canonical, []byte("secret")) || bytes.Contains(canonical, []byte("opaque")) {
			t.Errorf("thinking leaked into billable content: %s", canonical)
		}
	}
	if !s.Done() {
		t.Fatal("native advanced stream did not complete")
	}
}

func TestStreamRejectsErrorsAndInvalidOrdering(t *testing.T) {
	startMessage := messageEvents()[0]
	startResponse := responseEvents()[0]
	for _, to := range protocols {
		for i, tt := range []struct {
			from   string
			events []streamEvent
		}{
			{protocol.ChatCompletions, []streamEvent{{"", "[DONE]"}}},
			{protocol.ChatCompletions, []streamEvent{{"", `{"choices":[{"delta":{"content":"x"}}]}`}, {"error", `{"error":{"message":"secret"}}`}}},
			{protocol.AnthropicMessages, []streamEvent{{"message_stop", `{"type":"message_stop"}`}}},
			{protocol.AnthropicMessages, []streamEvent{startMessage, {"error", `{"type":"error","error":{"type":"overloaded_error","message":"secret"}}`}}},
			{protocol.AnthropicMessages, []streamEvent{startMessage, {"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`}}},
			{protocol.AnthropicMessages, []streamEvent{startMessage, {"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`}, {"message_stop", `{"type":"message_stop"}`}}},
			{protocol.Responses, []streamEvent{startResponse, {"response.failed", `{"type":"response.failed","response":{"status":"failed","error":{"message":"secret"}}}`}}},
			{protocol.Responses, []streamEvent{startResponse, {"response.incomplete", `{"type":"response.incomplete","response":{"status":"incomplete"}}`}}},
			{protocol.Responses, []streamEvent{startResponse, {"response.completed", `{"type":"response.completed","response":{"status":"incomplete","output":[]}}`}}},
			{protocol.Responses, []streamEvent{startResponse, {"response.completed", `{"type":"response.completed","response":{"status":"failed","output":[]}}`}}},
			{protocol.Responses, []streamEvent{startResponse, {"response.output_text.delta", `{"type":"response.function_call_arguments.delta","output_index":0,"delta":"x"}`}}},
			{protocol.Responses, []streamEvent{{"response.created\nevent: error", `{}`}}},
		} {
			t.Run(fmt.Sprintf("%s/%d", to, i), func(t *testing.T) {
				s := protocol.NewStream(tt.from, to, "m")
				for j, e := range tt.events {
					frames, _, err := s.Translate(e.name, []byte(e.data))
					if j == len(tt.events)-1 {
						if err == nil || len(frames) > 0 || s.Done() {
							t.Fatalf("error event accepted: frames=%s Done=%v err=%v", frames, s.Done(), err)
						}
						if strings.Contains(err.Error(), "secret") {
							t.Errorf("error leaked payload: %v", err)
						}
					} else if err != nil {
						t.Fatalf("setup failed: %v", err)
					}
				}
			})
		}
	}
}

func TestEOFIsNotDoneAndFinishWaitsForUsage(t *testing.T) {
	for _, to := range protocols {
		s := protocol.NewStream(protocol.ChatCompletions, to, "m")
		events := chatEvents()
		var frames []byte
		for _, e := range events[:len(events)-1] {
			out, _, err := s.Translate(e.name, []byte(e.data))
			if err != nil {
				t.Fatal(err)
			}
			frames = append(frames, out...)
		}
		if s.Done() || bytes.Contains(frames, []byte("event: message_stop")) || bytes.Contains(frames, []byte("event: response.completed")) {
			t.Errorf("%s sent successful terminator before upstream DONE", to)
		}
		out, _, err := s.Translate("", []byte("[DONE]"))
		if err != nil || !s.Done() || len(out) == 0 {
			t.Errorf("%s terminal: %v", to, err)
		}
	}
}

func TestStreamToolArgumentsValidateAndDoNotRepeatFirstFragment(t *testing.T) {
	for _, to := range []string{protocol.AnthropicMessages, protocol.Responses} {
		s := protocol.NewStream(protocol.ChatCompletions, to, "m")
		events := chatEvents()
		for _, e := range events[:4] { // Initial fragment {"x": has arrived.
			if _, _, err := s.Translate(e.name, []byte(e.data)); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := s.Translate("", []byte("[DONE]")); err == nil || s.Done() {
			t.Errorf("%s accepted incomplete JSON tool arguments", to)
		}
	}
}

func TestResponsesSnapshotConflictIsAnError(t *testing.T) {
	for _, to := range protocols {
		s := protocol.NewStream(protocol.Responses, to, "m")
		events := responseEvents()
		for _, e := range events[:6] {
			if _, _, err := s.Translate(e.name, []byte(e.data)); err != nil {
				t.Fatal(err)
			}
		}
		_, _, err := s.Translate("response.output_text.done", []byte(`{"type":"response.output_text.done","output_index":0,"content_index":0,"text":"different"}`))
		if err == nil || s.Done() {
			t.Errorf("%s accepted conflicting text snapshot", to)
		}
	}
}

func TestStreamNoToolDeltasUsesInitialInput(t *testing.T) {
	for _, to := range protocols {
		s := protocol.NewStream(protocol.AnthropicMessages, to, "m")
		events := []streamEvent{
			messageEvents()[0],
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call_1","name":"lookup","input":{"x":1}}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`},
			{"message_stop", `{"type":"message_stop"}`},
		}
		var capture capturedStream
		for _, e := range events {
			_, canonical, err := s.Translate(e.name, []byte(e.data))
			if err != nil {
				t.Fatal(err)
			}
			capture.observe(t, canonical)
		}
		if capture.arguments != `{"x":1}` || !s.Done() {
			t.Errorf("%s lost initial tool input: %+v", to, capture)
		}
	}
}

func TestInvalidStreamProtocolIsReported(t *testing.T) {
	s := protocol.NewStream("Responses", protocol.ChatCompletions, "")
	_, _, err := s.Translate("", []byte(`{}`))
	if err == nil || s.Done() {
		t.Error("invalid protocol accepted")
	}
}

// Keep a direct JSON decoder test for multi-line input, independent of the SSE
// frame parser used by the matrix above.
func TestJoinedMultilineJSONEvent(t *testing.T) {
	data := []byte("{\n\"choices\":[{\n\"delta\":{\"content\":\"line\\nnext\"}}]} ")
	s := protocol.NewStream(protocol.ChatCompletions, protocol.Responses, "m")
	frames, canonical, err := s.Translate("", data)
	if err != nil {
		t.Fatal(err)
	}
	var chunk struct {
		Choices []struct{ Delta struct{ Content string } }
	}
	if err := json.Unmarshal(canonical, &chunk); err != nil || chunk.Choices[0].Delta.Content != "line\nnext" {
		t.Errorf("multiline canonical: %s (%v)", canonical, err)
	}
	if !bytes.Contains(frames, []byte(`line\nnext`)) {
		t.Errorf("newline text not preserved: %s", frames)
	}
}
