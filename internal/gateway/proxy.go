// proxy.go forwards buffered and SSE calls with per-channel failover. A stream
// may switch channels only before response bytes have reached the client.
// Buffered responses are held back until the service has settled the call.
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"

	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/provider"
	"ai-api-hub/internal/repo"
)

const (
	maxNonStreamRetries  = 3
	streamOverallTimeout = 300 * time.Second
	upstreamBodyCap      = 10 << 20
)

var ErrNoChannel = errors.New("gateway: no upstream channel could serve the request")
var ErrClientDisconnected = errors.New("gateway: client disconnected mid-stream")

type Decrypt func(sealed string) (string, error)
type AttemptReporter func(attempt repo.Attempt)

// Proxy owns the shared connection pool. Redirects are not followed: channel
// credentials must never be forwarded to an endpoint chosen by an upstream.
type Proxy struct {
	client *http.Client
}

func NewProxy() *Proxy {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          200,
		MaxIdleConnsPerHost:   50,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &Proxy{client: &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

func (p *Proxy) Client() *http.Client { return p.client }

// RetryLimit reads the non-stream retry budget per call (settings row
// nonstream_max_retries, design 3.2/4.10); *admin.Reader implements it. A
// narrow interface for the same reason as KeyDefaults: gateway must not
// import the admin service package.
type RetryLimit interface {
	NonstreamRetries(ctx context.Context) int
}

type Forwarder struct {
	proxy      *Proxy
	decrypt    Decrypt
	maxRetries int        // static override; zero selects maxNonStreamRetries
	retries    RetryLimit // per-call dynamic budget; nil selects maxRetries/static
}

func NewForwarder(proxy *Proxy, decrypt Decrypt) *Forwarder {
	return &Forwarder{proxy: proxy, decrypt: decrypt}
}

// WithRetryLimit attaches the settings-driven budget (chainable). Read once
// per Buffered/Stream invocation — not per attempt — so one request keeps a
// single, consistent idea of how many channels it may try.
func (f *Forwarder) WithRetryLimit(r RetryLimit) *Forwarder {
	f.retries = r
	return f
}

// retryBudget resolves the effective non-stream retry budget: settings first,
// then the constructor override, then the design constant. A reader answering
// <=0 (unreadable setting) falls through the same way — a broken setting must
// not collapse the budget to zero and fail every request on the first channel.
func (f *Forwarder) retryBudget(ctx context.Context) int {
	if f.retries != nil {
		if n := f.retries.NonstreamRetries(ctx); n > 0 {
			return n
		}
	}
	if f.maxRetries > 0 {
		return f.maxRetries
	}
	return maxNonStreamRetries
}

type BufferedResult struct {
	StatusCode   int
	Body         []byte
	Usage        provider.Usage
	Precise      bool
	Content      string // upstream output, independent of client representation
	FinishReason string
}

// Buffered retains the original Chat Completions forwarding API.
func (f *Forwarder) Buffered(ctx context.Context, iter func() (repo.ChannelCandidate, bool),
	body []byte, onAttempt AttemptReporter) (BufferedResult, error) {
	return f.BufferedProtocol(ctx, iter, body, protocol.ChatCompletions, onAttempt)
}

func (f *Forwarder) BufferedProtocol(ctx context.Context, iter func() (repo.ChannelCandidate, bool),
	body []byte, clientProtocol string, onAttempt AttemptReporter) (BufferedResult, error) {
	budget := f.retryBudget(ctx)
	var lastErr error
	for i := 0; i < budget && ctx.Err() == nil; i++ {
		candidate, ok := iter()
		if !ok {
			break
		}
		result, err := f.tryBuffered(ctx, candidate, body, clientProtocol, i+1, onAttempt)
		if err == nil {
			return result, nil
		}
		lastErr = err
	}
	if ctx.Err() != nil {
		lastErr = ctx.Err()
	}
	if lastErr == nil {
		lastErr = errors.New("no candidate available")
	}
	return BufferedResult{}, fmt.Errorf("%w: %w", ErrNoChannel, lastErr)
}

func (f *Forwarder) tryBuffered(ctx context.Context, candidate repo.ChannelCandidate,
	body []byte, clientProtocol string, no int, onAttempt AttemptReporter) (BufferedResult, error) {
	start := time.Now()
	report := attemptReporter(candidate, no, start, onAttempt)
	resp, cancel, err := f.send(ctx, candidate, body, clientProtocol, false)
	defer cancel()
	if err != nil {
		report(err)
		return BufferedResult{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, upstreamBodyCap+1))
	if err == nil && len(raw) > upstreamBodyCap {
		err = errors.New("upstream response exceeds 10 MiB")
	}
	if err != nil {
		report(err)
		return BufferedResult{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Upstream bodies may contain credentials or echoed prompt content.
		err = fmt.Errorf("upstream status %d", resp.StatusCode)
		report(err)
		return BufferedResult{}, err
	}

	upstream := protocol.Normalize(candidate.Protocol)
	if upstream == protocol.Responses {
		var state struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(raw, &state) == nil && (state.Status == "queued" || state.Status == "in_progress") {
			err = errors.New("upstream returned an unfinished asynchronous response")
			report(err)
			return BufferedResult{}, err
		}
	}
	converted, err := protocol.ConvertResponse(raw, upstream, clientProtocol, requestModel(body))
	if err != nil {
		err = fmt.Errorf("convert upstream response: %w", err)
		report(err)
		return BufferedResult{}, err
	}
	// Accounting reads the original protocol directly; a native advanced block
	// need not be representable in Chat Completions just to extract its usage.
	content, finish := responseAccounting(raw, upstream)
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	usage, usageErr := f.adapterOf(candidate).ParseUsage(resp)
	result := BufferedResult{
		StatusCode: resp.StatusCode, Body: converted, Usage: usage,
		Precise: usageErr == nil, Content: content, FinishReason: finish,
	}
	report(nil)
	return result, nil
}

type StreamResult struct {
	Usage        provider.Usage
	Precise      bool
	Content      string
	FinishReason string
}

func (f *Forwarder) Stream(ctx context.Context, w http.ResponseWriter,
	iter func() (repo.ChannelCandidate, bool), body []byte, onAttempt AttemptReporter) (StreamResult, error) {
	return f.StreamProtocol(ctx, w, iter, body, protocol.ChatCompletions, onAttempt)
}

func (f *Forwarder) StreamProtocol(ctx context.Context, w http.ResponseWriter,
	iter func() (repo.ChannelCandidate, bool), body []byte, clientProtocol string, onAttempt AttemptReporter) (StreamResult, error) {
	budget := f.retryBudget(ctx)
	var lastErr error
	for i := 0; i < budget && ctx.Err() == nil; i++ {
		candidate, ok := iter()
		if !ok {
			break
		}
		delivered, result, err := f.tryStream(ctx, w, candidate, body, clientProtocol, i+1, onAttempt)
		if err == nil {
			return result, nil
		}
		if delivered {
			if ctx.Err() != nil || errors.Is(err, ErrClientDisconnected) {
				return result, ErrClientDisconnected
			}
			return result, err
		}
		lastErr = err
	}
	if ctx.Err() != nil {
		lastErr = ctx.Err()
	}
	if lastErr == nil {
		lastErr = errors.New("no candidate available")
	}
	return StreamResult{}, fmt.Errorf("%w: %w", ErrNoChannel, lastErr)
}

func (f *Forwarder) tryStream(ctx context.Context, w http.ResponseWriter, candidate repo.ChannelCandidate,
	body []byte, clientProtocol string, no int, onAttempt AttemptReporter) (delivered bool, result StreamResult, err error) {
	start := time.Now()
	report := attemptReporter(candidate, no, start, onAttempt)
	resp, cancel, err := f.send(ctx, candidate, body, clientProtocol, true)
	defer cancel()
	if err != nil {
		report(err)
		return false, result, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err = fmt.Errorf("upstream status %d", resp.StatusCode)
		report(err)
		return false, result, err
	}
	mediaType, _, typeErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if typeErr != nil || mediaType != "text/event-stream" {
		err = errors.New("upstream did not return an SSE response")
		report(err)
		return false, result, err
	}

	translator := protocol.NewStream(protocol.Normalize(candidate.Protocol), clientProtocol, requestModel(body))
	capture := streamCapture{}
	writeFrames := func(frames []byte) error {
		if len(frames) == 0 {
			return nil
		}
		if !delivered {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
			delivered = true
		}
		if _, err := w.Write(frames); err != nil {
			return fmt.Errorf("%w: %w", ErrClientDisconnected, err)
		}
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		return nil
	}

	// SSE events may span data lines and arbitrary network reads. Bound the
	// entire stream, not just each line, because translation retains output.
	reader := io.LimitReader(resp.Body, upstreamBodyCap+1)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), upstreamBodyCap+1)
	var event string
	var data bytes.Buffer
	hasData := false
	total := 0
	dispatch := func() error {
		if !hasData {
			event = ""
			return nil
		}
		payload := data.Bytes()
		if len(payload) > 0 {
			payload = payload[:len(payload)-1] // last data-line newline
		}
		frames, canonical, err := translator.Translate(event, payload)
		data.Reset()
		hasData, event = false, ""
		if err != nil {
			return err
		}
		if len(canonical) != 0 {
			capture.observePayload(canonical)
		}
		return writeFrames(frames)
	}
	for scanner.Scan() {
		line := scanner.Bytes()
		total += len(line) + 1
		if total > upstreamBodyCap {
			err = errors.New("upstream stream exceeds 10 MiB")
			break
		}
		if len(line) == 0 {
			err = dispatch()
			if err != nil || translator.Done() {
				break
			}
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			event = string(value)
		case "data":
			hasData = true
			data.Write(value)
			data.WriteByte('\n')
		}
	}
	if err == nil {
		err = scanner.Err()
	}
	// An unterminated event or plain EOF is not a successful completion.
	if err == nil && !translator.Done() {
		err = errors.New("upstream stream ended without a terminal event")
	}
	result.Usage, result.Precise, result.Content, result.FinishReason = capture.export()
	if err != nil {
		result.Precise = false
		result.FinishReason = "upstream_error"
		if ctx.Err() != nil || errors.Is(err, ErrClientDisconnected) {
			result.FinishReason = "client_disconnected"
		} else if delivered {
			_ = writeFrames(streamErrorFrame(clientProtocol))
		}
		report(err)
		return delivered, result, err
	}
	report(nil)
	return delivered, result, nil
}

func (f *Forwarder) send(ctx context.Context, candidate repo.ChannelCandidate,
	body []byte, clientProtocol string, stream bool) (*http.Response, context.CancelFunc, error) {
	key, err := f.decrypt(candidate.APIKeyEncrypted)
	if err != nil {
		return nil, func() {}, fmt.Errorf("decrypt channel %d key: %w", candidate.ChannelID, err)
	}
	adapter, err := provider.Get(candidate.Adapter)
	if err != nil {
		return nil, func() {}, err
	}
	timeout := time.Duration(candidate.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if stream {
		timeout = streamOverallTimeout
	}
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	req, err := adapter.BuildRequest(attemptCtx, &provider.UpstreamRequest{
		Model: candidate.UpstreamModel, Protocol: clientProtocol, Body: body, Stream: stream,
	}, &provider.Channel{
		BaseURL: candidate.BaseURL, Protocol: candidate.Protocol, APIKey: key,
		TimeoutMs: candidate.TimeoutMs, ExtraHeaders: candidate.ExtraHeaders,
	})
	if err != nil {
		cancel()
		return nil, func() {}, err
	}
	resp, err := f.proxy.client.Do(req)
	if err != nil {
		cancel()
		return nil, func() {}, fmt.Errorf("upstream call: %w", err)
	}
	return resp, cancel, nil
}

func (f *Forwarder) adapterOf(candidate repo.ChannelCandidate) provider.Adapter {
	a, err := provider.Get(candidate.Adapter)
	if err != nil {
		return nilAdapter{}
	}
	return a
}

type nilAdapter struct{}

func (nilAdapter) Name() string { return "nil" }
func (nilAdapter) BuildRequest(context.Context, *provider.UpstreamRequest, *provider.Channel) (*http.Request, error) {
	return nil, errors.New("provider: unknown adapter")
}
func (nilAdapter) ParseUsage(*http.Response) (provider.Usage, error) {
	return provider.Usage{}, errors.New("provider: unknown adapter")
}

func attemptReporter(candidate repo.ChannelCandidate, no int, start time.Time, onAttempt AttemptReporter) func(error) {
	return func(err error) {
		if onAttempt == nil {
			return
		}
		a := repo.Attempt{
			No: no, ChannelID: candidate.ChannelID, Provider: candidate.ProviderCode,
			UpstreamModel: candidate.UpstreamModel, Status: repo.UsageStatusOK,
			LatencyMs: int(time.Since(start) / time.Millisecond),
		}
		if err != nil {
			a.Status = repo.UsageStatusError
			a.Error = strPtr(truncate(err.Error(), 512))
		}
		onAttempt(a)
	}
}

func requestModel(body []byte) string {
	var doc struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &doc)
	return doc.Model
}

func streamErrorFrame(clientProtocol string) []byte {
	switch protocol.Normalize(clientProtocol) {
	case protocol.AnthropicMessages:
		return []byte("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"upstream_error\"}}\n\n")
	case protocol.Responses:
		return []byte("event: error\ndata: {\"type\":\"error\",\"code\":\"upstream_error\",\"message\":\"upstream_error\",\"param\":null}\n\n")
	default:
		return []byte("data: {\"error\":{\"type\":\"api_error\",\"code\":\"upstream_error\",\"message\":\"upstream_error\"}}\n\n")
	}
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func orDefault(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
