package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Gateway limits still apply to the entire upstream body. These additional
// limits bound the state retained by a translator even when used independently.
const (
	maxStreamState = 16 << 20
	maxStreamItems = 4096
)

var streamSerial atomic.Uint64

type streamUpdate struct {
	delta    map[string]any
	usage    *tokenUsage
	finish   string
	terminal bool
	activity bool
}

type sourceBlock struct {
	kind      string
	id        string
	callID    string
	name      string
	toolIndex int
	text      strings.Builder
	arguments strings.Builder
	seed      string
	closed    bool
	argsDone  bool
	parts     map[int]*sourceBlock
}

type streamOutput struct {
	kind      string
	id        string
	callID    string
	name      string
	index     int
	text      strings.Builder
	arguments strings.Builder
}

// Stream translates one complete SSE event at a time. It is owned by one
// request and must not be used concurrently. EOF is not a successful terminator;
// the caller must check Done after it finishes reading the upstream response.
type Stream struct {
	from          string
	to            string
	model         string
	overrideModel bool
	id            string
	sourceID      string
	created       int64
	initErr       error
	failed        bool
	done          bool
	started       bool
	outputStart   bool
	sequence      int64
	retained      int
	itemCount     int
	finish        string
	usage         tokenUsage
	usageSeen     bool
	sourceBlocks  map[int]*sourceBlock
	sourceItems   map[int]*sourceBlock
	chatTools     map[[2]int64]*sourceBlock
	nextTool      int
	outputs       []*streamOutput
	tools         map[int]*streamOutput
	textOutput    *streamOutput
}

// NewStream creates a translator. Invalid protocol names are reported by the
// first Translate call because construction intentionally has no error result.
func NewStream(from, to, model string) *Stream {
	from, to, err := checkProtocols(from, to)
	serial := streamSerial.Add(1)
	return &Stream{
		from: from, to: to, model: model, overrideModel: model != "", initErr: err,
		id: "stream_" + strconv.FormatUint(serial, 10), created: time.Now().Unix(),
		sourceBlocks: make(map[int]*sourceBlock), sourceItems: make(map[int]*sourceBlock),
		tools: make(map[int]*streamOutput), chatTools: make(map[[2]int64]*sourceBlock),
	}
}

// Done reports a successfully received and translated protocol terminator.
func (s *Stream) Done() bool { return s.done }

// Translate returns complete SSE frames and a Chat Completions chunk used for
// usage/content accounting. data is the already joined data of one SSE event;
// newlines are preserved in native frames using one data line per input line.
func (s *Stream) Translate(event string, data []byte) (frames []byte, canonical []byte, err error) {
	if s.initErr != nil {
		return nil, nil, s.initErr
	}
	if s.failed {
		return nil, nil, fmt.Errorf("stream has already failed")
	}
	if s.done {
		return nil, nil, nil
	}
	if strings.ContainsAny(event, "\r\n") {
		return nil, nil, s.fail(fmt.Errorf("invalid SSE event name"))
	}
	if len(data) > maxStreamState {
		return nil, nil, s.fail(fmt.Errorf("stream event exceeds retained state limit"))
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil, nil
	}
	var update streamUpdate
	var nativeObject object
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		if s.from != ChatCompletions || !s.started {
			return nil, nil, s.fail(fmt.Errorf("unexpected stream terminator"))
		}
		if s.to == ChatCompletions {
			if err := s.validateNativeChatTools(); err != nil {
				return nil, nil, s.fail(err)
			}
		}
		update.terminal = true
	} else {
		obj, decodeErr := decodeObject(data, "stream event")
		if decodeErr != nil {
			return nil, nil, s.fail(decodeErr)
		}
		nativeObject = obj
		if event == "error" || event == "response.failed" {
			return nil, nil, s.fail(fmt.Errorf("upstream stream event %s", event))
		}
		if err := rejectError(obj, "stream event"); err != nil {
			return nil, nil, s.fail(err)
		}
		switch s.from {
		case ChatCompletions:
			update, err = s.readChatChunk(obj)
		case AnthropicMessages:
			update, err = s.readMessageEvent(event, obj)
		case Responses:
			update, err = s.readResponseEvent(event, obj)
		}
		if err != nil {
			return nil, nil, s.fail(err)
		}
	}
	if update.activity {
		s.started = true
	}
	if update.terminal && !s.started {
		return nil, nil, s.fail(fmt.Errorf("stream ended before it started"))
	}
	if update.usage != nil {
		if err := s.usage.merge(update.usage); err != nil {
			return nil, nil, s.fail(err)
		}
		s.usageSeen = true
	}
	if update.finish != "" {
		s.finish = update.finish
	}
	if s.from == ChatCompletions && nativeObject != nil {
		if s.model != "" {
			nativeObject["model"], _ = json.Marshal(s.model)
		}
		canonical, err = json.Marshal(nativeObject)
	} else {
		canonical, err = s.canonical(update)
	}
	if err != nil {
		return nil, nil, s.fail(err)
	}
	if s.from == s.to {
		nativeData := data
		if s.overrideModel && nativeObject != nil {
			nativeData, err = s.rewriteNativeModel(nativeObject)
			if err != nil {
				return nil, nil, s.fail(err)
			}
		}
		frames = sseFrame(event, nativeData)
	} else {
		frames, err = s.writeUpdate(update)
		if err != nil {
			return nil, nil, s.fail(err)
		}
	}
	if update.terminal {
		s.done = true
	}
	return frames, canonical, nil
}

func (s *Stream) fail(err error) error {
	s.failed = true
	return err
}

func (s *Stream) reserve(size int) error {
	if size > maxStreamState-s.retained {
		return fmt.Errorf("stream retained state exceeds %d bytes", maxStreamState)
	}
	s.retained += size
	return nil
}

func (s *Stream) retain(builder *strings.Builder, fragment string) error {
	if err := s.reserve(len(fragment)); err != nil {
		return err
	}
	builder.WriteString(fragment)
	return nil
}

func (s *Stream) itemLimit() error {
	if s.itemCount >= maxStreamItems {
		return fmt.Errorf("stream contains too many content items")
	}
	s.itemCount++
	return nil
}

func (s *Stream) readIdentity(obj object, createdKey string) error {
	id, err := stringField(obj, "id", "stream response", false)
	if err != nil {
		return err
	}
	if id != "" {
		if s.sourceID != "" && s.sourceID != id {
			return fmt.Errorf("stream response changed identity")
		}
		if s.sourceID == "" {
			if err := s.reserve(len(id)); err != nil {
				return err
			}
			s.sourceID = id
		}
		if !s.outputStart {
			s.id = id
		}
	}
	model, err := stringField(obj, "model", "stream response", false)
	if err != nil {
		return err
	}
	if s.model == "" {
		s.model = model
	}
	created, err := intField(obj, createdKey, "stream response", 0, false)
	if err != nil {
		return err
	}
	if created != nil && !s.outputStart {
		s.created = *created
	}
	return nil
}

func (s *Stream) canonical(update streamUpdate) ([]byte, error) {
	if len(update.delta) == 0 && update.usage == nil && update.finish == "" && !update.terminal {
		return nil, nil
	}
	choices := []any{}
	finish := update.finish
	if update.terminal {
		finish = s.finish
		if finish == "" {
			finish = "stop"
			if s.nextTool > 0 {
				finish = "tool_calls"
			}
		}
	}
	if len(update.delta) > 0 || finish != "" {
		delta := update.delta
		if delta == nil {
			delta = map[string]any{}
		}
		choice := map[string]any{"index": 0, "delta": delta, "finish_reason": nil}
		if finish != "" {
			choice["finish_reason"] = finish
		}
		choices = append(choices, choice)
	}
	chunk := map[string]any{"id": s.id, "object": "chat.completion.chunk", "model": s.model, "created": s.created, "choices": choices}
	if update.usage != nil || (update.terminal && s.usageSeen) {
		chunk["usage"] = s.usage.render(ChatCompletions)
	}
	return json.Marshal(chunk)
}

func (s *Stream) rewriteNativeModel(obj object) ([]byte, error) {
	switch s.from {
	case ChatCompletions:
		obj["model"], _ = json.Marshal(s.model)
	case AnthropicMessages:
		if raw, ok := obj["message"]; ok && !isNull(raw) {
			message, err := decodeObject(raw, "message_start.message")
			if err != nil {
				return nil, err
			}
			message["model"], _ = json.Marshal(s.model)
			obj["message"], _ = json.Marshal(message)
		}
	case Responses:
		if raw, ok := obj["response"]; ok && !isNull(raw) {
			response, err := decodeObject(raw, "event.response")
			if err != nil {
				return nil, err
			}
			response["model"], _ = json.Marshal(s.model)
			obj["response"], _ = json.Marshal(response)
		}
	}
	return json.Marshal(obj)
}

func sseFrame(event string, data []byte) []byte {
	var frame bytes.Buffer
	if event != "" {
		frame.WriteString("event: ")
		frame.WriteString(event)
		frame.WriteByte('\n')
	}
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		frame.WriteString("data: ")
		frame.Write(bytes.TrimSuffix(line, []byte{'\r'}))
		frame.WriteByte('\n')
	}
	frame.WriteByte('\n')
	return frame.Bytes()
}

func eventKind(event string, obj object) (string, error) {
	kind, err := stringField(obj, "type", "stream event", false)
	if err != nil {
		return "", err
	}
	if event != "" && kind != "" && event != kind {
		return "", fmt.Errorf("SSE event name does not match payload type")
	}
	if kind == "" {
		kind = event
	}
	if kind == "" {
		return "", fmt.Errorf("stream event type is required")
	}
	if kind == "error" || kind == "response.failed" {
		return "", fmt.Errorf("upstream stream event %s", kind)
	}
	return kind, nil
}

func eventIndex(obj object, key string) (int, error) {
	index, err := intField(obj, key, "stream event", 0, true)
	if err != nil {
		return 0, err
	}
	if *index >= maxStreamItems {
		return 0, fmt.Errorf("stream event index exceeds limit")
	}
	return int(*index), nil
}

func addText(update *streamUpdate, text string) {
	if text == "" {
		return
	}
	if update.delta == nil {
		update.delta = make(map[string]any)
	}
	previous, _ := update.delta["content"].(string)
	update.delta["content"] = previous + text
}

func addCall(update *streamUpdate, index int, id, name, arguments string, initial bool) {
	if update.delta == nil {
		update.delta = make(map[string]any)
	}
	function := map[string]any{"arguments": arguments}
	call := map[string]any{"index": index, "function": function}
	if initial {
		call["id"], call["type"], function["name"] = id, "function", name
	}
	calls, _ := update.delta["tool_calls"].([]any)
	update.delta["tool_calls"] = append(calls, call)
}

func (s *Stream) suffix(builder *strings.Builder, full string) (string, error) {
	if !strings.HasPrefix(full, builder.String()) {
		return "", fmt.Errorf("final stream snapshot conflicts with emitted content")
	}
	suffix := full[builder.Len():]
	if err := s.retain(builder, suffix); err != nil {
		return "", err
	}
	return suffix, nil
}
