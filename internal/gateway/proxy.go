// proxy.go: upstream forwarding of design section 3.1 — buffered (non-stream)
// and streaming (SSE) paths with per-channel failover. The switching table:
//
//	连接失败 / DNS / TLS / 429 / 5xx / 超时 → 立即切下一渠道（最多 3 个）
//	流式已开始透传 → 绝不切换，终止并按实际用量结算
//
// The buffered path holds the upstream body back so the handler can settle
// BEFORE delivering (design 3.4 非流式先结算后交付).
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"ai-api-hub/internal/provider"
	"ai-api-hub/internal/repo"
)

// Failover budget and timeouts of design section 3.1 point 5.
const (
	// maxNonStreamRetries is the design's 最多试 3 个渠道 (可配 via settings
	// in M3; M2 pins the constant).
	maxNonStreamRetries = 3

	// streamOverallTimeout is the default streaming ceiling (流式整体超时可配).
	streamOverallTimeout = 300 * time.Second

	// upstreamBodyCap bounds how much of an upstream response is read.
	upstreamBodyCap = 10 << 20
)

// ErrNoChannel reports that every candidate failed (or none existed). The
// handler maps it onto 502 upstream_error / 503 no_available_channel.
var ErrNoChannel = errors.New("gateway: no upstream channel could serve the request")

// ErrClientDisconnected reports that the caller's client went away mid-stream;
// the capture still carries what arrived, which is what gets settled.
var ErrClientDisconnected = errors.New("gateway: client disconnected mid-stream")

// Decrypt turns a channel's stored ciphertext into the request-time key;
// crypto.Open bound to ENCRYPT_KEY in production.
type Decrypt func(sealed string) (string, error)

// AttemptReporter receives one attempt record per try, successful or not —
// the usage_logs.attempts trail of design section 3.2.
type AttemptReporter func(attempt repo.Attempt)

// Proxy owns the shared connection pool (design 3.1 point 3: 复用
// http.Transport). One instance serves the whole process.
type Proxy struct {
	client *http.Client
}

// NewProxy builds the forwarder with the pooled transport: dial/TLS capped
// at 10s, generous idle pool for vendor keep-alives, no global response
// timeout (streams govern themselves via contexts).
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
	return &Proxy{client: &http.Client{Transport: transport}}
}

// Client exposes the pooled HTTP client for the one-off probes (channel
// connectivity test) that bypass the failover loop.
func (p *Proxy) Client() *http.Client { return p.client }

// Forwarder runs the failover loop on top of a Proxy.
type Forwarder struct {
	proxy   *Proxy
	decrypt Decrypt

	// maxRetries is injectable for tests; 0 selects maxNonStreamRetries.
	maxRetries int
}

// NewForwarder wires the failover loop.
func NewForwarder(proxy *Proxy, decrypt Decrypt) *Forwarder {
	return &Forwarder{proxy: proxy, decrypt: decrypt}
}

// BufferedResult is one successful non-stream upstream response, held back
// from the client until the handler settles.
type BufferedResult struct {
	StatusCode   int
	Body         []byte
	Usage        provider.Usage
	Precise      bool // usage parsed from the upstream body
	FinishReason string
}

// Buffered forwards a non-streaming chat completion, trying candidates until
// one succeeds or the budget is spent. Every try — including failures — is
// reported through onAttempt (design 3.2: 每次上游调用（含失败的尝试）都写入
// attempts).
func (f *Forwarder) Buffered(ctx context.Context, iter func() (repo.ChannelCandidate, bool),
	body []byte, onAttempt AttemptReporter) (BufferedResult, error) {

	budget := f.maxRetries
	if budget <= 0 {
		budget = maxNonStreamRetries
	}

	var lastErr error
	for i := 0; i < budget; i++ {
		candidate, ok := iter()
		if !ok {
			break
		}
		result, err := f.tryBuffered(ctx, candidate, body, i+1, onAttempt)
		if err == nil {
			return result, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no candidate available")
	}
	return BufferedResult{}, fmt.Errorf("%w: %v", ErrNoChannel, lastErr)
}

// tryBuffered runs one attempt: build → send (channel timeout) → read →
// parse usage. Any failure is an attempt record, never a client error yet.
func (f *Forwarder) tryBuffered(ctx context.Context, candidate repo.ChannelCandidate,
	body []byte, no int, onAttempt AttemptReporter) (BufferedResult, error) {

	attempt := repo.Attempt{No: no, ChannelID: candidate.ChannelID, Provider: candidate.ProviderCode, UpstreamModel: candidate.UpstreamModel}
	report := func(status string, errMsg string, latency int) {
		attempt.Status = status
		attempt.Error = strPtr(errMsg)
		attempt.LatencyMs = latency
		if onAttempt != nil {
			onAttempt(attempt)
		}
	}

	start := time.Now()
	resp, cancel, err := f.send(ctx, candidate, body, false)
	defer cancel()
	if err != nil {
		report(repo.UsageStatusError, err.Error(), 0)
		return BufferedResult{}, err
	}
	latencyMs := int(time.Since(start) / time.Millisecond)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, upstreamBodyCap))
	resp.Body.Close()
	if err != nil {
		report(repo.UsageStatusError, "read upstream body: "+err.Error(), latencyMs)
		return BufferedResult{}, err
	}
	if resp.StatusCode >= 400 {
		msg := fmt.Sprintf("upstream status %d: %.256s", resp.StatusCode, raw)
		report(repo.UsageStatusError, msg, latencyMs)
		return BufferedResult{}, errors.New(msg)
	}

	// Hand the body back to the adapter for usage parsing without losing
	// the bytes the handler still has to deliver.
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	usage, usageErr := f.adapterOf(candidate).ParseUsage(resp)

	result := BufferedResult{
		StatusCode:   resp.StatusCode,
		Body:         raw,
		Usage:        usage,
		Precise:      usageErr == nil,
		FinishReason: extractFinishReason(raw),
	}
	report(repo.UsageStatusOK, "", latencyMs)
	return result, nil
}

// StreamResult is what a streamed call captured, on top of what already went
// to the client: the accounting and the text needed for estimation.
type StreamResult struct {
	Usage        provider.Usage
	Precise      bool
	Content      string // received delta.content, for estimation fallback
	FinishReason string
}

// Stream forwards an SSE response chunk by chunk (design 3.1 point 3):
// every upstream chunk is written through and flushed immediately; the
// capture records usage chunks and delta content for estimation. Once the
// first byte has been forwarded there is no failover — the returned error
// then is ErrClientDisconnected, not ErrNoChannel.
func (f *Forwarder) Stream(ctx context.Context, w http.ResponseWriter,
	iter func() (repo.ChannelCandidate, bool), body []byte, onAttempt AttemptReporter) (StreamResult, error) {

	var lastErr error
	for i := 0; i < maxNonStreamRetries; i++ {
		candidate, ok := iter()
		if !ok {
			break
		}
		// Try to connect: only a response with a 2xx status may start
		// streaming; anything else is still switchable.
		delivered, result, err := f.tryStream(ctx, w, candidate, body, i+1, onAttempt)
		if err == nil {
			return result, nil
		}
		if delivered {
			// The client already saw bytes. No retry — settle what arrived.
			if ctx.Err() != nil {
				return result, ErrClientDisconnected
			}
			return result, err
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no candidate available")
	}
	return StreamResult{}, fmt.Errorf("%w: %v", ErrNoChannel, lastErr)
}

// tryStream runs one streaming attempt. delivered reports whether response
// bytes already went to the client (which forbids switching).
func (f *Forwarder) tryStream(ctx context.Context, w http.ResponseWriter, candidate repo.ChannelCandidate,
	body []byte, no int, onAttempt AttemptReporter) (delivered bool, result StreamResult, err error) {

	attempt := repo.Attempt{No: no, ChannelID: candidate.ChannelID, Provider: candidate.ProviderCode, UpstreamModel: candidate.UpstreamModel}
	report := func(status string, errMsg string, latency int) {
		attempt.Status = status
		attempt.Error = strPtr(errMsg)
		attempt.LatencyMs = latency
		if onAttempt != nil {
			onAttempt(attempt)
		}
	}

	start := time.Now()
	resp, cancel, err := f.send(ctx, candidate, body, true)
	defer cancel()
	if err != nil {
		report(repo.UsageStatusError, err.Error(), 0)
		return false, result, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		msg := fmt.Sprintf("upstream status %d: %.256s", resp.StatusCode, raw)
		report(repo.UsageStatusError, msg, int(time.Since(start)/time.Millisecond))
		return false, result, errors.New(msg)
	}

	// Commit to this channel: hand the SSE stream to the client.
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, canFlush := w.(http.Flusher)
	if canFlush {
		flusher.Flush()
	}

	capture := streamCapture{}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), upstreamBodyCap)
	for scanner.Scan() {
		line := scanner.Bytes()
		if _, werr := w.Write(append(line, '\n')); werr != nil {
			// The client is gone; stop reading upstream immediately (止损).
			result.Usage, result.Precise, result.Content, result.FinishReason = capture.export()
			result.FinishReason = orDefault(result.FinishReason, "client_disconnected")
			report(repo.UsageStatusError, "client write failed: "+werr.Error(), int(time.Since(start)/time.Millisecond))
			return true, result, werr
		}
		if canFlush {
			flusher.Flush()
		}
		capture.observe(line)
	}
	scanErr := scanner.Err()
	latency := int(time.Since(start) / time.Millisecond)

	result.Usage, result.Precise, result.Content, result.FinishReason = capture.export()
	if scanErr != nil {
		report(repo.UsageStatusError, "upstream stream broken: "+scanErr.Error(), latency)
		return true, result, scanErr
	}
	report(repo.UsageStatusOK, "", latency)
	return true, result, nil
}

// send builds and executes one upstream request with the channel's timeout
// budget: non-stream calls get the channel timeout_ms; streams get the
// overall ceiling (the dial/TLS 10s caps come from the shared transport).
func (f *Forwarder) send(ctx context.Context, candidate repo.ChannelCandidate,
	body []byte, stream bool) (*http.Response, context.CancelFunc, error) {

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
		body, err = instrumentStreamBody(body)
		if err != nil {
			return nil, func() {}, err
		}
		timeout = streamOverallTimeout
	}

	// The attempt's whole lifetime is bounded: non-stream by the channel's
	// timeout_ms, stream by the overall ceiling.
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	req, err := adapter.BuildRequest(attemptCtx, &provider.UpstreamRequest{
		Model:  candidate.UpstreamModel,
		Body:   body,
		Stream: stream,
	}, &provider.Channel{
		BaseURL:      candidate.BaseURL,
		APIKey:       key,
		TimeoutMs:    candidate.TimeoutMs,
		ExtraHeaders: candidate.ExtraHeaders,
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
	// The caller owns the body; the cancel func releases the context when
	// the body has been consumed.
	return resp, cancel, nil
}

// adapterOf resolves the candidate's adapter (already validated by send for
// successful attempts; a lookup failure here yields a nil-safe error path).
func (f *Forwarder) adapterOf(candidate repo.ChannelCandidate) provider.Adapter {
	a, err := provider.Get(candidate.Adapter)
	if err != nil {
		return nilAdapter{}
	}
	return a
}

// nilAdapter never matches: it exists so adapterOf can return a non-nil
// Adapter whose ParseUsage reports the configuration problem.
type nilAdapter struct{}

func (nilAdapter) Name() string { return "nil" }

func (nilAdapter) BuildRequest(context.Context, *provider.UpstreamRequest, *provider.Channel) (*http.Request, error) {
	return nil, errors.New("provider: unknown adapter")
}

func (nilAdapter) ParseUsage(*http.Response) (provider.Usage, error) {
	return provider.Usage{}, errors.New("provider: unknown adapter")
}

// --- helpers ---------------------------------------------------------------

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
