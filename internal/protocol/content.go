package protocol

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

type contentPart struct {
	kind   string
	text   string
	url    string
	detail string
}

type toolCall struct {
	id        string
	name      string
	arguments string
}

type message struct {
	role   string
	parts  []contentPart
	calls  []toolCall
	toolID string
}

type tool struct {
	name        string
	description string
	parameters  json.RawMessage
	strict      *bool
}

type toolChoice struct {
	mode string
	name string
}

func textField(obj object, key, path string) (string, error) {
	if raw, ok := obj[key]; !ok || isNull(raw) {
		return "", fmt.Errorf("%s.%s is required", path, key)
	}
	return stringField(obj, key, path, false)
}

func parseParts(raw []byte, protocol, role string, native bool) ([]contentPart, error) {
	if len(raw) == 0 || isNull(raw) {
		return nil, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return []contentPart{{kind: "text", text: text}}, nil
	}
	arr, err := decodeArray(raw, "content", false)
	if err != nil {
		return nil, err
	}
	parts := make([]contentPart, 0, len(arr))
	for _, rawPart := range arr {
		obj, err := decodeObject(rawPart, "content part")
		if err != nil {
			return nil, err
		}
		kind, err := stringField(obj, "type", "content part", true)
		if err != nil {
			return nil, err
		}
		if !native {
			fields := "type text"
			switch kind {
			case "image_url":
				fields = "type image_url"
			case "image":
				fields = "type source"
			case "input_image":
				fields = "type image_url detail"
			case "output_text":
				fields = "type text annotations"
			}
			if err := allowedFields(obj, "content part", fields); err != nil {
				return nil, err
			}
		}
		switch {
		case kind == "text" && protocol != Responses,
			(kind == "input_text" || kind == "output_text") && protocol == Responses:
			text, err := textField(obj, "text", "content part")
			if err != nil {
				return nil, err
			}
			if !native && kind == "output_text" && len(obj["annotations"]) > 0 && !isNull(obj["annotations"]) {
				annotations, err := decodeArray(obj["annotations"], "annotations", false)
				if err != nil {
					return nil, err
				}
				if len(annotations) != 0 {
					return nil, &UnsupportedError{Feature: "output text annotations"}
				}
			}
			parts = append(parts, contentPart{kind: "text", text: text})
		case kind == "image_url" && protocol == ChatCompletions:
			image, err := decodeObject(obj["image_url"], "image_url")
			if err != nil {
				return nil, err
			}
			if !native {
				if err := allowedFields(image, "image_url", "url detail"); err != nil {
					return nil, err
				}
			}
			imageURL, err := stringField(image, "url", "image_url", true)
			if err != nil {
				return nil, err
			}
			detail, err := imageDetail(image)
			if err != nil {
				return nil, err
			}
			if err := validateImageURL(imageURL); err != nil {
				return nil, err
			}
			parts = append(parts, contentPart{kind: "image", url: imageURL, detail: detail})
		case kind == "input_image" && protocol == Responses:
			imageURL, err := stringField(obj, "image_url", "input_image", !native)
			if err != nil {
				return nil, err
			}
			if imageURL == "" && native {
				if _, err := stringField(obj, "file_id", "input_image", true); err != nil {
					return nil, fmt.Errorf("input_image requires image_url or file_id")
				}
				if _, err := imageDetail(obj); err != nil {
					return nil, err
				}
				continue // Native file_id images are preserved by the caller.
			}
			detail, err := imageDetail(obj)
			if err != nil {
				return nil, err
			}
			if err := validateImageURL(imageURL); err != nil {
				return nil, err
			}
			parts = append(parts, contentPart{kind: "image", url: imageURL, detail: detail})
		case kind == "image" && protocol == AnthropicMessages:
			image, err := decodeObject(obj["source"], "image.source")
			if err != nil {
				return nil, err
			}
			if !native {
				if err := allowedFields(image, "image.source", "type url media_type data"); err != nil {
					return nil, err
				}
			}
			sourceType, err := stringField(image, "type", "image.source", true)
			if err != nil {
				return nil, err
			}
			var imageURL string
			switch sourceType {
			case "url":
				imageURL, err = stringField(image, "url", "image.source", true)
			case "base64":
				mediaType, mediaErr := stringField(image, "media_type", "image.source", true)
				if mediaErr != nil {
					return nil, mediaErr
				}
				data, dataErr := stringField(image, "data", "image.source", true)
				if dataErr != nil {
					return nil, dataErr
				}
				imageURL = "data:" + mediaType + ";base64," + data
			default:
				if native {
					continue
				}
				return nil, &UnsupportedError{Feature: "image source " + sourceType}
			}
			if err != nil {
				return nil, err
			}
			if err := validateImageURL(imageURL); err != nil {
				return nil, err
			}
			parts = append(parts, contentPart{kind: "image", url: imageURL})
		default:
			if !native {
				return nil, &UnsupportedError{Feature: "content type " + kind}
			}
		}
	}
	if !native && (role == "system" || role == "developer" || role == "tool") {
		for _, part := range parts {
			if part.kind != "text" {
				return nil, &UnsupportedError{Feature: role + " image content"}
			}
		}
	}
	return parts, nil
}

func imageDetail(obj object) (string, error) {
	detail, err := stringField(obj, "detail", "image", false)
	if err != nil {
		return "", err
	}
	switch detail {
	case "", "auto", "high", "low":
		return detail, nil
	default:
		return "", fmt.Errorf("image.detail must be auto, high, or low")
	}
}

func validateImageURL(value string) error {
	if strings.HasPrefix(value, "data:") {
		meta, data, ok := strings.Cut(strings.TrimPrefix(value, "data:"), ",")
		if !ok || !strings.HasPrefix(meta, "image/") || !strings.HasSuffix(meta, ";base64") || data == "" {
			return fmt.Errorf("image URL must contain base64 image data")
		}
		if _, err := base64.StdEncoding.DecodeString(data); err != nil {
			return fmt.Errorf("image URL contains invalid base64 data")
		}
		return nil
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return fmt.Errorf("image URL must use http, https, or base64 image data")
	}
	return nil
}

func textParts(parts []contentPart) string {
	var text strings.Builder
	for _, part := range parts {
		text.WriteString(part.text)
	}
	return text.String()
}

func renderParts(parts []contentPart, protocol, role string) (any, error) {
	if protocol == ChatCompletions {
		onlyText := true
		for _, part := range parts {
			onlyText = onlyText && part.kind == "text"
		}
		if onlyText {
			return textParts(parts), nil
		}
	}
	result := make([]any, 0, len(parts))
	for _, part := range parts {
		if part.kind == "text" {
			kind := "text"
			if protocol == Responses {
				kind = "input_text"
				if role == "assistant" {
					kind = "output_text"
				}
			}
			obj := map[string]any{"type": kind, "text": part.text}
			if kind == "output_text" {
				obj["annotations"] = []any{}
			}
			result = append(result, obj)
			continue
		}
		switch protocol {
		case ChatCompletions:
			image := map[string]any{"url": part.url}
			if part.detail != "" {
				image["detail"] = part.detail
			}
			result = append(result, map[string]any{"type": "image_url", "image_url": image})
		case AnthropicMessages:
			if role != "user" {
				return nil, &UnsupportedError{Feature: role + " image content for Anthropic"}
			}
			if part.detail != "" && part.detail != "auto" {
				return nil, &UnsupportedError{Feature: "image detail " + part.detail}
			}
			source := map[string]any{"type": "url", "url": part.url}
			if strings.HasPrefix(part.url, "data:") {
				meta, data, _ := strings.Cut(strings.TrimPrefix(part.url, "data:"), ",")
				source = map[string]any{"type": "base64", "media_type": strings.TrimSuffix(meta, ";base64"), "data": data}
			}
			result = append(result, map[string]any{"type": "image", "source": source})
		case Responses:
			if role == "assistant" {
				return nil, &UnsupportedError{Feature: "assistant image output"}
			}
			image := map[string]any{"type": "input_image", "image_url": part.url}
			if part.detail != "" {
				image["detail"] = part.detail
			}
			result = append(result, image)
		}
	}
	return result, nil
}

func validToolName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for _, ch := range name {
		if (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') && ch != '_' && ch != '-' {
			return false
		}
	}
	return true
}

func parseChatCalls(raw []byte, native bool) ([]toolCall, error) {
	if len(raw) == 0 || isNull(raw) {
		return nil, nil
	}
	arr, err := decodeArray(raw, "tool_calls", true)
	if err != nil {
		return nil, err
	}
	calls := make([]toolCall, 0, len(arr))
	seen := make(map[string]bool)
	for _, rawCall := range arr {
		obj, err := decodeObject(rawCall, "tool call")
		if err != nil {
			return nil, err
		}
		if !native {
			if err := allowedFields(obj, "tool call", "id type function"); err != nil {
				return nil, err
			}
		}
		kind, err := stringField(obj, "type", "tool call", true)
		if err != nil {
			return nil, err
		}
		if kind != "function" {
			if native {
				continue
			}
			return nil, &UnsupportedError{Feature: "tool call type " + kind}
		}
		id, err := stringField(obj, "id", "tool call", true)
		if err != nil {
			return nil, err
		}
		if seen[id] {
			return nil, fmt.Errorf("duplicate tool call id")
		}
		seen[id] = true
		function, err := decodeObject(obj["function"], "tool call.function")
		if err != nil {
			return nil, err
		}
		if !native {
			if err := allowedFields(function, "tool call.function", "name arguments"); err != nil {
				return nil, err
			}
		}
		name, err := stringField(function, "name", "tool call.function", true)
		if err != nil {
			return nil, err
		}
		if !validToolName(name) {
			return nil, fmt.Errorf("invalid function name")
		}
		arguments, err := argumentString(function, "arguments", "tool call.function")
		if err != nil {
			return nil, err
		}
		calls = append(calls, toolCall{id: id, name: name, arguments: arguments})
	}
	return calls, nil
}
