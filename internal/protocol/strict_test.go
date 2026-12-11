package protocol_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"ai-api-hub/internal/protocol"
)

const responsesStrictObject = `{"type":"object","properties":{"x":{"type":"string"}},"required":["x"],"additionalProperties":false}`

func responsesStrictRequest(schema, strict string) []byte {
	option := ""
	if strict != "" {
		option = `,"strict":` + strict
	}
	return []byte(`{"model":"m","input":"x","store":false,"tools":[{"type":"function","name":"f","parameters":` + schema + option + `}]}`)
}

func TestResponsesStrictToolConversions(t *testing.T) {
	wrap := func(property string) string {
		return `{"type":"object","properties":{"x":` + property + `},"required":["x"],"additionalProperties":false}`
	}
	optional := `{"type":"object","properties":{"x":{"type":"string"}}}`
	array := func(items string) string { return `{"type":"array","items":` + items + `}` }
	anyOf := `{"anyOf":[{"type":"string"},` + responsesStrictObject + `]}`
	tests := []struct {
		name, schema string
		normalized   bool
	}{
		{"minimal fixture", responsesStrictObject, true},
		{"empty object", `{"type":"object","properties":{},"required":[],"additionalProperties":false}`, true},
		{"nested object", wrap(responsesStrictObject), true},
		{"nullable object", wrap(`{"type":["object","null"],"properties":{"x":{"type":"string"}},"required":["x"],"additionalProperties":false}`), true},
		{"array of objects", wrap(array(responsesStrictObject)), true},
		{"anyOf", wrap(anyOf), true},
		{"array of anyOf", wrap(array(anyOf)), true},
		{"nullable scalar", wrap(`{"type":["null","string"]}`), true},
		{"enum and annotations", wrap(`{"type":"string","enum":["a","b"],"title":"Choice","description":"Pick one"}`), true},
		{"optional schema", optional, false},
		{"missing required", `{"type":"object","properties":{"x":{"type":"string"}},"additionalProperties":false}`, false},
		{"incomplete required", `{"type":"object","properties":{"x":{"type":"string"},"y":{"type":"integer"}},"required":["x"],"additionalProperties":false}`, false},
		{"duplicate required", `{"type":"object","properties":{"x":{"type":"string"},"y":{"type":"integer"}},"required":["x","x"],"additionalProperties":false}`, false},
		{"unknown required property", `{"type":"object","properties":{"x":{"type":"string"}},"required":["y"],"additionalProperties":false}`, false},
		{"null required", `{"type":"object","properties":{},"required":null,"additionalProperties":false}`, false},
		{"missing additionalProperties", `{"type":"object","properties":{"x":{"type":"string"}},"required":["x"]}`, false},
		{"open object", `{"type":"object","properties":{"x":{"type":"string"}},"required":["x"],"additionalProperties":true}`, false},
		{"null additionalProperties", `{"type":"object","properties":{"x":{"type":"string"}},"required":["x"],"additionalProperties":null}`, false},
		{"schema additionalProperties", `{"type":"object","properties":{},"required":[],"additionalProperties":{"type":"string"}}`, false},
		{"missing root type", `{"properties":{"x":{"type":"string"}},"required":["x"],"additionalProperties":false}`, false},
		{"nested optional object", wrap(optional), false},
		{"nullable optional object", wrap(`{"type":["object","null"],"properties":{"x":{"type":"string"}}}`), false},
		{"array optional object", wrap(array(optional)), false},
		{"array missing items", wrap(`{"type":"array"}`), false},
		{"anyOf optional branch", wrap(`{"anyOf":[{"type":"string"},` + optional + `]}`), false},
		{"anyOf unresolved reference", wrap(`{"anyOf":[{"type":"string"},{"$ref":"#/$defs/value"}]}`), false},
		{"unresolved reference", wrap(`{"$ref":"#/$defs/value"}`), false},
		{"definitions", `{"type":"object","properties":{},"required":[],"additionalProperties":false,"$defs":{"value":{"type":"string"}}}`, false},
		{"unhandled composition", wrap(`{"allOf":[{"type":"string"}]}`), false},
		{"unhandled keyword", wrap(`{"type":"string","default":null}`), false},
	}
	modes := []struct {
		name, value string
		strict      bool
	}{
		{"omitted", "", true},
		{"null", "null", true},
		{"true", "true", true},
		{"false", "false", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, mode := range modes {
				t.Run(mode.name, func(t *testing.T) {
					body := responsesStrictRequest(tt.schema, mode.value)
					for _, to := range []string{protocol.ChatCompletions, protocol.AnthropicMessages, protocol.Responses} {
						t.Run(to, func(t *testing.T) {
							out, err := protocol.ConvertRequest(body, protocol.Responses, to)
							if to == protocol.Responses {
								if err != nil || !bytes.Equal(out, body) {
									t.Fatalf("native request changed: %s; err %v", out, err)
								}
								return
							}
							if mode.strict && (!tt.normalized || to == protocol.AnthropicMessages) {
								var unsupported *protocol.UnsupportedError
								if !errors.As(err, &unsupported) {
									t.Fatalf("error = %v; want *UnsupportedError (output %s)", err, out)
								}
								if len(out) != 0 {
									t.Errorf("unsupported conversion returned a body: %s", out)
								}
								if tt.normalized && to == protocol.AnthropicMessages && unsupported.Feature != "strict function schema for Anthropic" {
									t.Errorf("strict tool bypassed existing Anthropic rejection: %v", err)
								}
								return
							}
							if err != nil {
								t.Fatalf("ConvertRequest: %v", err)
							}
							obj := jsonObject(t, out)
							tool := obj["tools"].([]any)[0].(map[string]any)
							schemaKey := "input_schema"
							if to == protocol.ChatCompletions {
								tool = tool["function"].(map[string]any)
								schemaKey = "parameters"
								if tool["strict"] != mode.strict {
									t.Errorf("strict = %v; want %v (%s)", tool["strict"], mode.strict, out)
								}
							}
							var wantSchema any
							if err := json.Unmarshal([]byte(tt.schema), &wantSchema); err != nil {
								t.Fatalf("invalid test schema: %v", err)
							}
							if !reflect.DeepEqual(tool[schemaKey], wantSchema) {
								t.Errorf("tool schema changed: %s", out)
							}
						})
					}
				})
			}
		})
	}
}

func TestResponsesStrictNativePreservesBytes(t *testing.T) {
	body := []byte(" \n" + string(responsesStrictRequest(`{"type":"object","properties":{"x":{"$ref":"#/$defs/value"}},"vendor_schema":null}`, "null")) + "\n\t")
	out, err := protocol.ConvertRequest(body, protocol.Responses, protocol.Responses)
	if err != nil || !bytes.Equal(out, body) {
		t.Fatalf("native request changed: %q; err %v", out, err)
	}
}
