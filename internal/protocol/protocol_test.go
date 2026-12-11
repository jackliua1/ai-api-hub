package protocol_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"ai-api-hub/internal/protocol"
)

var protocols = []string{protocol.ChatCompletions, protocol.AnthropicMessages, protocol.Responses}

func jsonObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		t.Fatalf("invalid object: %v (%s)", err, raw)
	}
	return obj
}

func TestProtocolNamesAreExact(t *testing.T) {
	for _, p := range protocols {
		if !protocol.Valid(p) || protocol.Normalize(p) != p {
			t.Errorf("protocol %q not accepted", p)
		}
	}
	for _, p := range []string{"", "chat", "CHAT_COMPLETIONS", " responses", "responses ", "\tanthropic_messages\n"} {
		if protocol.Valid(p) {
			t.Errorf("Valid(%q) = true", p)
		}
		want := p
		if p == "" {
			want = protocol.ChatCompletions
		}
		if got := protocol.Normalize(p); got != want {
			t.Errorf("Normalize(%q) = %q; want %q", p, got, want)
		}
	}
}

const chatRequest = `{
 "model":"public","max_tokens":37,"temperature":0.4,"top_p":0.8,"stream":true,
 "messages":[
  {"role":"system","content":"Be helpful"},
  {"role":"user","content":[{"type":"text","text":"看图"},{"type":"image_url","image_url":{"url":"data:image/png;base64,aGk="}}]},
  {"role":"assistant","content":"checking","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"x\":1}"}}]},
  {"role":"tool","tool_call_id":"call_1","content":"found"},
  {"role":"user","content":"continue"}
 ],
 "tools":[{"type":"function","function":{"name":"lookup","description":"Find x","parameters":{"type":"object","properties":{"x":{"type":"integer"}}}}}],
 "tool_choice":{"type":"function","function":{"name":"lookup"}},"parallel_tool_calls":false
}`

func TestRequestMatrixPreservesConversationAndTools(t *testing.T) {
	fixtures := map[string][]byte{protocol.ChatCompletions: []byte(chatRequest)}
	for _, p := range protocols[1:] {
		body, err := protocol.ConvertRequest([]byte(chatRequest), protocol.ChatCompletions, p)
		if err != nil {
			t.Fatalf("create %s fixture: %v", p, err)
		}
		fixtures[p] = body
	}
	for _, from := range protocols {
		for _, to := range protocols {
			t.Run(from+"/"+to, func(t *testing.T) {
				converted, err := protocol.ConvertRequest(fixtures[from], from, to)
				if err != nil {
					t.Fatalf("ConvertRequest: %v", err)
				}
				back, err := protocol.ConvertRequest(converted, to, protocol.ChatCompletions)
				if err != nil {
					t.Fatalf("convert back: %v (%s)", err, converted)
				}
				got := jsonObject(t, back)
				if got["model"] != "public" || got["max_tokens"] != float64(37) || got["temperature"] != 0.4 || got["top_p"] != 0.8 || got["stream"] != true {
					t.Errorf("options lost: %s", back)
				}
				messages := got["messages"].([]any)
				if len(messages) != 5 {
					t.Fatalf("messages = %d; want 5 (%s)", len(messages), back)
				}
				if messages[0].(map[string]any)["content"] != "Be helpful" || messages[3].(map[string]any)["tool_call_id"] != "call_1" || messages[3].(map[string]any)["content"] != "found" {
					t.Errorf("system or result lost: %s", back)
				}
				parts := messages[1].(map[string]any)["content"].([]any)
				if len(parts) != 2 || parts[0].(map[string]any)["text"] != "看图" || parts[1].(map[string]any)["image_url"].(map[string]any)["url"] != "data:image/png;base64,aGk=" {
					t.Errorf("image/text lost: %s", back)
				}
				calls := messages[2].(map[string]any)["tool_calls"].([]any)
				call := calls[0].(map[string]any)
				function := call["function"].(map[string]any)
				if call["id"] != "call_1" || function["name"] != "lookup" || function["arguments"] != `{"x":1}` {
					t.Errorf("call lost: %s", back)
				}
				tool := got["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
				if tool["name"] != "lookup" || tool["description"] != "Find x" || tool["parameters"] == nil {
					t.Errorf("tool lost: %s", back)
				}
				choice := got["tool_choice"].(map[string]any)
				if choice["function"].(map[string]any)["name"] != "lookup" || got["parallel_tool_calls"] != false {
					t.Errorf("tool choice lost: %s", back)
				}
			})
		}
	}
}

func TestNativeRequestsPreserveExtensions(t *testing.T) {
	fixtures := map[string]string{
		protocol.ChatCompletions:   `{"model":"m","messages":[{"role":"user","content":"x","vendor_message":true}],"n":2,"vendor":{"keep":1}}`,
		protocol.AnthropicMessages: `{"model":"m","max_tokens":20,"messages":[{"role":"user","content":"x"}],"thinking":{"type":"enabled","budget_tokens":10}}`,
		protocol.Responses:         `{"model":"m","input":"x","previous_response_id":"resp_old","store":true,"background":true,"tools":[{"type":"web_search"}]}`,
	}
	for p, body := range fixtures {
		out, err := protocol.ConvertRequest([]byte(body), p, p)
		if err != nil || string(out) != body {
			t.Errorf("native %s changed: %s; err %v", p, out, err)
		}
	}
}

func TestRequestValidationAndUnsupported(t *testing.T) {
	tests := []struct {
		name, body, from, to string
		unsupported          bool
	}{
		{"array root", `[]`, protocol.ChatCompletions, protocol.ChatCompletions, false},
		{"missing model", `{"messages":[{"role":"user","content":"x"}]}`, protocol.ChatCompletions, protocol.Responses, false},
		{"empty messages", `{"model":"m","messages":[]}`, protocol.ChatCompletions, protocol.ChatCompletions, false},
		{"missing content", `{"model":"m","messages":[{"role":"user"}]}`, protocol.ChatCompletions, protocol.ChatCompletions, false},
		{"null content", `{"model":"m","messages":[{"role":"user","content":null}]}`, protocol.ChatCompletions, protocol.Responses, false},
		{"bad role", `{"model":"m","messages":[{"role":"invalid","content":"x"}]}`, protocol.ChatCompletions, protocol.ChatCompletions, false},
		{"bad stream", `{"model":"m","stream":1,"messages":[{"role":"user","content":"x"}]}`, protocol.ChatCompletions, protocol.Responses, false},
		{"negative max", `{"model":"m","max_tokens":-1,"messages":[{"role":"user","content":"x"}]}`, protocol.ChatCompletions, protocol.Responses, false},
		{"multiple choices", `{"model":"m","n":2,"messages":[{"role":"user","content":"x"}]}`, protocol.ChatCompletions, protocol.Responses, true},
		{"nonintegral n", `{"model":"m","n":1.5,"messages":[{"role":"user","content":"x"}]}`, protocol.ChatCompletions, protocol.Responses, false},
		{"previous response", `{"model":"m","input":"x","previous_response_id":"old"}`, protocol.Responses, protocol.ChatCompletions, true},
		{"store", `{"model":"m","input":"x","store":true}`, protocol.Responses, protocol.ChatCompletions, true},
		{"background", `{"model":"m","input":"x","background":true}`, protocol.Responses, protocol.ChatCompletions, true},
		{"built-in tool", `{"model":"m","input":"x","tools":[{"type":"web_search"}]}`, protocol.Responses, protocol.ChatCompletions, true},
		{"empty input", `{"model":"m","input":[]}`, protocol.Responses, protocol.Responses, false},
		{"empty input text", `{"model":"m","input":""}`, protocol.Responses, protocol.ChatCompletions, false},
		{"thinking", `{"model":"m","max_tokens":20,"messages":[{"role":"user","content":"x"}],"thinking":{"type":"enabled"}}`, protocol.AnthropicMessages, protocol.ChatCompletions, true},
		{"tool argument array", `{"model":"m","messages":[{"role":"assistant","tool_calls":[{"type":"function","id":"c","function":{"name":"f","arguments":"[]"}}]}]}`, protocol.ChatCompletions, protocol.ChatCompletions, false},
		{"tool argument syntax", `{"model":"m","input":[{"type":"function_call","call_id":"c","name":"f","arguments":"{"}]}`, protocol.Responses, protocol.ChatCompletions, false},
		{"tool argument wrong type", `{"model":"m","input":[{"type":"function_call","call_id":"c","name":"f","arguments":{}}]}`, protocol.Responses, protocol.Responses, false},
		{"tool missing result id", `{"model":"m","messages":[{"role":"tool","content":"x"}]}`, protocol.ChatCompletions, protocol.Responses, false},
		{"tool result error", `{"model":"m","max_tokens":20,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"bad","is_error":true}]}]}`, protocol.AnthropicMessages, protocol.ChatCompletions, true},
		{"temperature range", `{"model":"m","temperature":1.5,"messages":[{"role":"user","content":"x"}]}`, protocol.ChatCompletions, protocol.AnthropicMessages, true},
		{"unknown semantic option", `{"model":"m","messages":[{"role":"user","content":"x"}],"response_format":{"type":"json_object"}}`, protocol.ChatCompletions, protocol.Responses, true},
		{"invalid protocol", `{"model":"m","input":"x"}`, " responses ", protocol.ChatCompletions, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := protocol.ConvertRequest([]byte(tt.body), tt.from, tt.to)
			if err == nil {
				t.Fatal("expected an error")
			}
			var unsupported *protocol.UnsupportedError
			if errors.As(err, &unsupported) != tt.unsupported {
				t.Errorf("error = %v; unsupported want %v", err, tt.unsupported)
			}
		})
	}
}

func TestOutputLimitInstructionsStopAndDefaults(t *testing.T) {
	out, err := protocol.ConvertRequest([]byte(`{"model":"m","max_completion_tokens":42,"stop":"END","messages":[{"role":"developer","content":"rules"},{"role":"user","content":"x"}]}`), protocol.ChatCompletions, protocol.AnthropicMessages)
	if err != nil {
		t.Fatal(err)
	}
	obj := jsonObject(t, out)
	if obj["max_tokens"] != float64(42) || obj["system"] != "rules" || !reflect.DeepEqual(obj["stop_sequences"], []any{"END"}) {
		t.Errorf("options: %s", out)
	}
	_, err = protocol.ConvertRequest([]byte(`{"model":"m","max_tokens":2,"stop_sequences":["END"],"messages":[{"role":"user","content":"x"}]}`), protocol.AnthropicMessages, protocol.Responses)
	var unsupported *protocol.UnsupportedError
	if !errors.As(err, &unsupported) {
		t.Errorf("Responses stop should be unsupported: %v", err)
	}
	out, err = protocol.ConvertRequest([]byte(`{"model":"m","input":"x","instructions":"rules","store":false,"background":false}`), protocol.Responses, protocol.AnthropicMessages)
	if err != nil {
		t.Fatal(err)
	}
	if obj := jsonObject(t, out); obj["max_tokens"] != float64(4096) || obj["system"] != "rules" {
		t.Errorf("Anthropic required defaults: %s", out)
	}
}

const chatResponse = `{"id":"r1","object":"chat.completion","model":"upstream","created":123,"choices":[{"index":0,"message":{"role":"assistant","content":"你好","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"x\":1}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":13,"completion_tokens":5,"total_tokens":18}}`

func TestResponseMatrixPreservesTextToolsUsage(t *testing.T) {
	fixtures := map[string][]byte{protocol.ChatCompletions: []byte(chatResponse)}
	for _, p := range protocols[1:] {
		body, err := protocol.ConvertResponse([]byte(chatResponse), protocol.ChatCompletions, p, "")
		if err != nil {
			t.Fatal(err)
		}
		fixtures[p] = body
	}
	for _, from := range protocols {
		for _, to := range protocols {
			t.Run(from+"/"+to, func(t *testing.T) {
				out, err := protocol.ConvertResponse(fixtures[from], from, to, "public")
				if err != nil {
					t.Fatal(err)
				}
				back, err := protocol.ConvertResponse(out, to, protocol.ChatCompletions, "public")
				if err != nil {
					t.Fatalf("back: %v (%s)", err, out)
				}
				obj := jsonObject(t, back)
				choice := obj["choices"].([]any)[0].(map[string]any)
				msg := choice["message"].(map[string]any)
				usage := obj["usage"].(map[string]any)
				call := msg["tool_calls"].([]any)[0].(map[string]any)
				if obj["model"] != "public" || msg["content"] != "你好" || choice["finish_reason"] != "tool_calls" || call["id"] != "call_1" || call["function"].(map[string]any)["arguments"] != `{"x":1}` || usage["prompt_tokens"] != float64(13) || usage["completion_tokens"] != float64(5) {
					t.Errorf("round trip mismatch: %s", back)
				}
			})
		}
	}
}

func TestNativeResponsesPreserveUnknownFieldsAndMinimalChat(t *testing.T) {
	fixtures := map[string][]string{
		protocol.ChatCompletions:   {`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2},"vendor":true}`, `{"choices":[],"usage":{"prompt_tokens":1}}`, `{"usage":{"completion_tokens":2}}`},
		protocol.AnthropicMessages: {`{"model":"m","content":[{"type":"thinking","thinking":"private","signature":"sig"},{"type":"text","text":"answer"}],"stop_reason":"end_turn","vendor":true}`},
		protocol.Responses:         {`{"model":"m","status":"completed","output":[{"type":"reasoning","id":"rs1","encrypted_content":"opaque"}],"vendor":true}`},
	}
	for p, bodies := range fixtures {
		for _, body := range bodies {
			out, err := protocol.ConvertResponse([]byte(body), p, p, "")
			if err != nil || string(out) != body {
				t.Errorf("native %s altered: %s (%v)", p, out, err)
			}
			out, err = protocol.ConvertResponse([]byte(body), p, p, "public")
			if err != nil || jsonObject(t, out)["model"] != "public" {
				t.Errorf("native model rewrite %s: %s (%v)", p, out, err)
			}
		}
	}
}

func TestResponseErrorsAndFinishReasons(t *testing.T) {
	for _, reason := range []struct{ source, want string }{{"end_turn", "stop"}, {"stop_sequence", "stop"}, {"max_tokens", "length"}, {"tool_use", "tool_calls"}} {
		body := `{"content":[{"type":"text","text":"x"}],"stop_reason":"` + reason.source + `"}`
		out, err := protocol.ConvertResponse([]byte(body), protocol.AnthropicMessages, protocol.ChatCompletions, "m")
		if err != nil {
			t.Fatal(err)
		}
		choice := jsonObject(t, out)["choices"].([]any)[0].(map[string]any)
		if choice["finish_reason"] != reason.want {
			t.Errorf("reason %s: %s", reason.source, out)
		}
	}
	for _, tt := range []struct{ body, from, to string }{
		{`null`, protocol.ChatCompletions, protocol.ChatCompletions},
		{`{"error":{"message":"secret"}}`, protocol.Responses, protocol.Responses},
		{`{"choices":[{"finish_reason":"stop"}]}`, protocol.ChatCompletions, protocol.Responses},
		{`{"choices":[{"message":{"content":"a"}},{"message":{"content":"b"}}]}`, protocol.ChatCompletions, protocol.Responses},
		{`{"content":[{"type":"thinking","thinking":"private"}],"stop_reason":"end_turn"}`, protocol.AnthropicMessages, protocol.ChatCompletions},
		{`{"content":[],"stop_reason":"pause_turn"}`, protocol.AnthropicMessages, protocol.ChatCompletions},
		{`{"status":"failed","output":[]}`, protocol.Responses, protocol.Responses},
		{`{"status":"in_progress","output":[]}`, protocol.Responses, protocol.ChatCompletions},
		{`{"status":"completed","output":[{"type":"reasoning"}]}`, protocol.Responses, protocol.ChatCompletions},
		{`{"choices":[],"usage":{"prompt_tokens":-1}}`, protocol.ChatCompletions, protocol.ChatCompletions},
	} {
		if _, err := protocol.ConvertResponse([]byte(tt.body), tt.from, tt.to, ""); err == nil {
			t.Errorf("response should fail: %s", tt.body)
		} else if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "private") {
			t.Errorf("error leaked payload: %v", err)
		}
	}
}
