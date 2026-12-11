package protocol_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"ai-api-hub/internal/protocol"
)

func TestAnthropicCachedUsageIsIncludedInPromptTokens(t *testing.T) {
	body := []byte(`{"content":[{"type":"text","text":"x"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"cache_creation_input_tokens":3,"cache_read_input_tokens":8,"output_tokens":5}}`)
	out, err := protocol.ConvertResponse(body, protocol.AnthropicMessages, protocol.ChatCompletions, "m")
	if err != nil {
		t.Fatal(err)
	}
	usage := jsonObject(t, out)["usage"].(map[string]any)
	if usage["prompt_tokens"] != float64(13) || usage["completion_tokens"] != float64(5) {
		t.Errorf("cached usage not included: %s", out)
	}
	for _, to := range protocols {
		s := protocol.NewStream(protocol.AnthropicMessages, to, "m")
		events := messageEvents()
		events[0].data = `{"type":"message_start","message":{"id":"r1","model":"upstream","role":"assistant","content":[],"usage":{"input_tokens":2,"cache_creation_input_tokens":3,"cache_read_input_tokens":8,"output_tokens":0}}}`
		var capture capturedStream
		for _, e := range events {
			_, canonical, err := s.Translate(e.name, []byte(e.data))
			if err != nil {
				t.Fatal(err)
			}
			capture.observe(t, canonical)
		}
		capture.check(t)
	}
}

func TestUsageRejectsNegativeAndOverflowingTotals(t *testing.T) {
	for _, usage := range []string{
		`{"input_tokens":1,"cache_read_input_tokens":-1}`,
		`{"input_tokens":9223372036854775807,"output_tokens":1}`,
		`{"input_tokens":9223372036854775807,"cache_creation_input_tokens":1}`,
	} {
		body := []byte(`{"content":[],"usage":` + usage + `}`)
		if _, err := protocol.ConvertResponse(body, protocol.AnthropicMessages, protocol.ChatCompletions, ""); err == nil {
			t.Errorf("accepted invalid usage %s", usage)
		}
	}
	s := protocol.NewStream(protocol.AnthropicMessages, protocol.ChatCompletions, "m")
	if _, _, err := s.Translate("message_start", []byte(`{"type":"message_start","message":{"id":"r","content":[],"usage":{"input_tokens":9223372036854775807}}}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Translate("message_delta", []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`)); err == nil || s.Done() {
		t.Error("partial usage overflow accepted")
	}
}

func TestNativeBackgroundResponseAndQueuedEventArePreserved(t *testing.T) {
	for _, status := range []string{"queued", "in_progress"} {
		body := []byte(`{"id":"r","model":"up","status":"` + status + `","output":[],"background":true,"vendor":42}`)
		out, err := protocol.ConvertResponse(body, protocol.Responses, protocol.Responses, "public")
		if err != nil {
			t.Fatal(err)
		}
		obj := jsonObject(t, out)
		if obj["status"] != status || obj["vendor"] != float64(42) || obj["model"] != "public" {
			t.Errorf("native background state lost: %s", out)
		}
		if _, err := protocol.ConvertResponse(body, protocol.Responses, protocol.ChatCompletions, "m"); err == nil {
			t.Error("cross-protocol background response accepted")
		}
	}
	s := protocol.NewStream(protocol.Responses, protocol.Responses, "")
	data := []byte(`{"type":"response.queued","response":{"id":"r","model":"up","status":"queued","output":[]},"vendor":true}`)
	frames, _, err := s.Translate("response.queued", data)
	if err != nil || s.Done() {
		t.Fatalf("queued event: %v", err)
	}
	if got := parseFrames(t, frames); len(got) != 1 || got[0].data != string(data) {
		t.Errorf("queued event changed: %s", frames)
	}
}

func TestParallelToolFragmentsRetainIndependentIndexes(t *testing.T) {
	events := []streamEvent{
		{"", `{"id":"r","choices":[{"index":0,"delta":{"role":"assistant"}}]}`},
		{"", `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"type":"function","id":"c0","function":{"name":"first","arguments":"{\"a\":"}},{"index":1,"type":"function","id":"c1","function":{"name":"second","arguments":"{\"b\":"}}]}}]}`},
		{"", `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"2}"}},{"index":0,"function":{"arguments":"1}"}}]}}]}`},
		{"", `{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`},
		{"", `[DONE]`},
	}
	for _, to := range protocols {
		t.Run(to, func(t *testing.T) {
			s := protocol.NewStream(protocol.ChatCompletions, to, "m")
			var wire []byte
			for _, e := range events {
				frames, _, err := s.Translate(e.name, []byte(e.data))
				if err != nil {
					t.Fatal(err)
				}
				wire = append(wire, frames...)
			}
			back := protocol.NewStream(to, protocol.ChatCompletions, "m")
			arguments, names, ids := make(map[float64]string), make(map[float64]string), make(map[float64]string)
			for _, e := range parseFrames(t, wire) {
				_, canonical, err := back.Translate(e.name, []byte(e.data))
				if err != nil {
					t.Fatal(err)
				}
				if canonical == nil {
					continue
				}
				obj := jsonObject(t, canonical)
				for _, rawChoice := range obj["choices"].([]any) {
					delta := rawChoice.(map[string]any)["delta"].(map[string]any)
					calls, _ := delta["tool_calls"].([]any)
					for _, rawCall := range calls {
						call := rawCall.(map[string]any)
						index := call["index"].(float64)
						function := call["function"].(map[string]any)
						if id, _ := call["id"].(string); id != "" {
							ids[index] = id
						}
						if name, _ := function["name"].(string); name != "" {
							names[index] = name
						}
						fragment, _ := function["arguments"].(string)
						arguments[index] += fragment
					}
				}
			}
			if arguments[0] != `{"a":1}` || arguments[1] != `{"b":2}` || ids[0] != "c0" || ids[1] != "c1" || names[0] != "first" || names[1] != "second" || !back.Done() {
				t.Errorf("parallel calls corrupted: arguments=%v names=%v ids=%v", arguments, names, ids)
			}
		})
	}
}

func TestCompletedResponseCannotOmitPriorOutput(t *testing.T) {
	for _, to := range protocols {
		s := protocol.NewStream(protocol.Responses, to, "m")
		for _, e := range responseEvents()[:6] {
			if _, _, err := s.Translate(e.name, []byte(e.data)); err != nil {
				t.Fatal(err)
			}
		}
		_, _, err := s.Translate("response.completed", []byte(`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`))
		if err == nil || s.Done() {
			t.Errorf("%s accepted missing final output", to)
		}
	}
}

func TestChatLengthMapsToResponsesIncomplete(t *testing.T) {
	s := protocol.NewStream(protocol.ChatCompletions, protocol.Responses, "m")
	for _, data := range []string{
		`{"choices":[{"delta":{"role":"assistant","content":"partial"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"length"}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`,
	} {
		frames, _, err := s.Translate("", []byte(data))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(frames, []byte("response.completed")) || bytes.Contains(frames, []byte("response.incomplete")) {
			t.Error("terminal response sent before DONE")
		}
	}
	frames, _, err := s.Translate("", []byte("[DONE]"))
	if err != nil || !s.Done() {
		t.Fatalf("terminal: %v", err)
	}
	events := parseFrames(t, frames)
	last := events[len(events)-1]
	if last.name != "response.incomplete" || strings.Contains(string(frames), "response.completed") {
		t.Errorf("truncation reported as success: %s", frames)
	}
	response := jsonObject(t, []byte(last.data))["response"].(map[string]any)
	if response["status"] != "incomplete" || response["incomplete_details"].(map[string]any)["reason"] != "max_output_tokens" {
		t.Errorf("incomplete response lost reason: %v", response)
	}
}

func TestToolChoiceModesAndURLImages(t *testing.T) {
	for _, mode := range []string{"auto", "none", "required"} {
		body := fmt.Sprintf(`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png","detail":"auto"}}]}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}],"tool_choice":%q}`, mode)
		for _, to := range protocols {
			out, err := protocol.ConvertRequest([]byte(body), protocol.ChatCompletions, to)
			if err != nil {
				t.Fatal(err)
			}
			back, err := protocol.ConvertRequest(out, to, protocol.ChatCompletions)
			if err != nil {
				t.Fatal(err)
			}
			if obj := jsonObject(t, back); obj["tool_choice"] != mode {
				t.Errorf("choice %s lost: %s", mode, back)
			}
		}
	}
}

func TestConvertedResponsesDoesNotEnableStorageOrStrictSchemas(t *testing.T) {
	for _, from := range []string{protocol.ChatCompletions, protocol.AnthropicMessages} {
		body := []byte(chatRequest)
		if from == protocol.AnthropicMessages {
			var err error
			body, err = protocol.ConvertRequest(body, protocol.ChatCompletions, from)
			if err != nil {
				t.Fatal(err)
			}
		}
		out, err := protocol.ConvertRequest(body, from, protocol.Responses)
		if err != nil {
			t.Fatal(err)
		}
		obj := jsonObject(t, out)
		if obj["store"] != false {
			t.Errorf("conversion enabled Responses storage: %s", out)
		}
		tool := obj["tools"].([]any)[0].(map[string]any)
		if tool["strict"] != false {
			t.Errorf("conversion enabled strict schemas: %s", out)
		}
	}
}

func FuzzConvertersRejectMalformedShapesWithoutPanicking(f *testing.F) {
	for _, seed := range []string{`null`, `{}`, `[]`, `{"model":"m","messages":[{"role":"assistant","tool_calls":[null]}]}`, `{"status":"completed","output":[null]}`, `{"choices":[{"delta":{"tool_calls":[{}]}}]}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, body string) {
		if len(body) > 4096 || !json.Valid([]byte(body)) {
			return
		}
		for _, from := range protocols {
			for _, to := range protocols {
				_, _ = protocol.ConvertRequest([]byte(body), from, to)
				_, _ = protocol.ConvertResponse([]byte(body), from, to, "m")
				_, _, _ = protocol.NewStream(from, to, "m").Translate("", []byte(body))
			}
		}
	})
}
