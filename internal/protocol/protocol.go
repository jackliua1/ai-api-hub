// Package protocol converts the common conversational subset of Chat
// Completions, Anthropic Messages, and OpenAI Responses. Native conversions
// preserve extension fields; cross-protocol conversions reject unsupported
// semantics instead of silently discarding them.
package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	ChatCompletions   = "chat_completions"
	AnthropicMessages = "anthropic_messages"
	Responses         = "responses"
)

// UnsupportedError identifies valid protocol features that cannot be expressed
// by the target protocol. Callers can use errors.As to distinguish these from
// malformed payloads and upstream failures.
type UnsupportedError struct {
	Feature string
}

func (e *UnsupportedError) Error() string {
	return "unsupported protocol feature: " + e.Feature
}

// Normalize supplies the default only when the protocol is empty.
func Normalize(p string) string {
	if p == "" {
		return ChatCompletions
	}
	return p
}

// Valid reports whether p is one of the three exact protocol names.
func Valid(p string) bool {
	switch p {
	case ChatCompletions, AnthropicMessages, Responses:
		return true
	default:
		return false
	}
}

type object map[string]json.RawMessage

func decodeObject(raw []byte, path string) (object, error) {
	var obj object
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("%s must be a JSON object: %w", path, err)
	}
	if obj == nil {
		return nil, fmt.Errorf("%s must be a JSON object", path)
	}
	return obj, nil
}

func decodeArray(raw []byte, path string, nonempty bool) ([]json.RawMessage, error) {
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		return nil, fmt.Errorf("%s must be an array: %w", path, err)
	}
	if arr == nil {
		return nil, fmt.Errorf("%s must be an array", path)
	}
	if nonempty && len(arr) == 0 {
		return nil, fmt.Errorf("%s must not be empty", path)
	}
	return arr, nil
}

func stringField(obj object, key, path string, required bool) (string, error) {
	raw, ok := obj[key]
	if !ok || isNull(raw) {
		if required {
			return "", fmt.Errorf("%s.%s is required", path, key)
		}
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("%s.%s must be a string", path, key)
	}
	if required && strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%s.%s must not be empty", path, key)
	}
	return value, nil
}

func boolField(obj object, key, path string) (*bool, error) {
	raw, ok := obj[key]
	if !ok || isNull(raw) {
		return nil, nil
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("%s.%s must be a boolean", path, key)
	}
	return &value, nil
}

func intField(obj object, key, path string, min int64, required bool) (*int64, error) {
	raw, ok := obj[key]
	if !ok || isNull(raw) {
		if required {
			return nil, fmt.Errorf("%s.%s is required", path, key)
		}
		return nil, nil
	}
	var value int64
	if err := json.Unmarshal(raw, &value); err != nil || value < min {
		return nil, fmt.Errorf("%s.%s must be an integer >= %d", path, key, min)
	}
	return &value, nil
}

func floatField(obj object, key, path string, min, max float64) (*float64, error) {
	raw, ok := obj[key]
	if !ok || isNull(raw) {
		return nil, nil
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil || value < min || value > max {
		return nil, fmt.Errorf("%s.%s must be a number between %g and %g", path, key, min, max)
	}
	return &value, nil
}

func isNull(raw []byte) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func allowedFields(obj object, path, fields string) error {
	allowed := make(map[string]bool)
	for _, key := range strings.Fields(fields) {
		allowed[key] = true
	}
	for key, raw := range obj {
		if !isNull(raw) && !allowed[key] {
			return &UnsupportedError{Feature: path + "." + key}
		}
	}
	return nil
}

func jsonArguments(raw []byte, path string) (string, error) {
	obj, err := decodeObject(raw, path)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return "", fmt.Errorf("encode %s: %w", path, err)
	}
	return string(encoded), nil
}

func argumentString(obj object, key, path string) (string, error) {
	if _, ok := obj[key]; !ok || isNull(obj[key]) {
		return "", fmt.Errorf("%s.%s is required", path, key)
	}
	value, err := stringField(obj, key, path, false)
	if err != nil {
		return "", err
	}
	if _, err := decodeObject([]byte(value), path+"."+key); err != nil {
		return "", err
	}
	return value, nil
}

func checkProtocols(from, to string) (string, string, error) {
	from, to = Normalize(from), Normalize(to)
	if !Valid(from) || !Valid(to) {
		return "", "", fmt.Errorf("invalid protocol conversion %q to %q", from, to)
	}
	return from, to, nil
}

func rejectError(obj object, path string) error {
	if raw, ok := obj["error"]; ok && !isNull(raw) {
		// Upstream error payloads can contain secrets or request content. The
		// caller already has the original payload; do not copy it into errors.
		return fmt.Errorf("%s contains an upstream error", path)
	}
	return nil
}
