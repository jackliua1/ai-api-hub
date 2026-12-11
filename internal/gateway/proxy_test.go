package gateway_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-api-hub/internal/gateway"
	// Register the production adapter in this test binary, exactly as
	// cmd/server does.
	_ "ai-api-hub/internal/provider/openaicompat"
	"ai-api-hub/internal/repo"
)

func testForwarder(t *testing.T) *gateway.Forwarder {
	t.Helper()
	return gateway.NewForwarder(gateway.NewProxy(), func(sealed string) (string, error) {
		return "decrypted-" + sealed, nil // the fake upstream never checks the key
	})
}

func candidateFor(srv *httptest.Server, id int64) repo.ChannelCandidate {
	return repo.ChannelCandidate{
		ChannelID:       id,
		ProviderCode:    "openaicompat",
		Adapter:         "openaicompat",
		BaseURL:         srv.URL,
		APIKeyEncrypted: "sealed",
		UpstreamModel:   "upstream-model",
		Weight:          1,
		Priority:        100,
		TimeoutMs:       5000,
	}
}

func attemptsRecorder() (*[]repo.Attempt, gateway.AttemptReporter) {
	attempts := &[]repo.Attempt{}
	return attempts, func(a repo.Attempt) { *attempts = append(*attempts, a) }
}

func TestBufferedForwardsAndParsesUsage(t *testing.T) {
	var seenAuth atomic.Pointer[string]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth.Store(strPtr(r.Header.Get("Authorization")))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":45}}`))
	}))
	defer srv.Close()

	attempts, report := attemptsRecorder()
	iter := oneIterator(candidateFor(srv, 1))
	res, err := testForwarder(t).Buffered(context.Background(), iter, []byte(`{"model":"platform","messages":[{"role":"user","content":"hi"}]}`), report)
	if err != nil {
		t.Fatalf("Buffered: %v", err)
	}
	if res.StatusCode != http.StatusOK || !res.Precise {
		t.Fatalf("result = %+v, want 200 with precise usage", res)
	}
	if res.Usage.PromptTokens != 120 || res.Usage.CompletionTokens != 45 {
		t.Errorf("usage = %+v, want 120/45", res.Usage)
	}
	if res.FinishReason != "stop" {
		t.Errorf("finish_reason = %q, want stop", res.FinishReason)
	}
	if got := *seenAuth.Load(); got != "Bearer decrypted-sealed" {
		t.Errorf("upstream Authorization = %q, want the decrypted bearer key", got)
	}
	if len(*attempts) != 1 || (*attempts)[0].Status != "ok" {
		t.Errorf("attempts = %+v, want one ok record", *attempts)
	}
}

func TestBufferedFailsOverToNextCandidate(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer dead.Close()
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"usage":{"prompt_tokens":10,"completion_tokens":2}}`))
	}))
	defer live.Close()

	attempts, report := attemptsRecorder()
	candidates := []repo.ChannelCandidate{candidateFor(dead, 1), candidateFor(live, 2)}
	iter := sliceIterator(candidates)

	res, err := testForwarder(t).Buffered(context.Background(), iter, []byte(`{"model":"platform","messages":[{"role":"user","content":"hi"}]}`), report)
	if err != nil {
		t.Fatalf("Buffered: %v", err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 from the second channel", res.StatusCode)
	}
	if len(*attempts) != 2 || (*attempts)[0].Status != "error" || (*attempts)[1].Status != "ok" {
		t.Fatalf("attempts = %+v, want error then ok (full trail, design 3.2)", *attempts)
	}
}

func TestBufferedAllChannelsFail(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer dead.Close()

	attempts, report := attemptsRecorder()
	candidates := []repo.ChannelCandidate{
		candidateFor(dead, 1), candidateFor(dead, 2), candidateFor(dead, 3), candidateFor(dead, 4),
	}
	_, err := testForwarder(t).Buffered(context.Background(), sliceIterator(candidates), []byte(`{"model":"platform","messages":[{"role":"user","content":"hi"}]}`), report)
	if err == nil || !strings.Contains(err.Error(), "no upstream channel") {
		t.Fatalf("err = %v, want ErrNoChannel", err)
	}
	// 非流式最多试 3 个渠道 (design 3.2) — the 4th candidate is never tried.
	if len(*attempts) != 3 {
		t.Errorf("attempts = %d, want exactly 3 (retry budget)", len(*attempts))
	}
}

// fakeRetryLimit is the settings reader stand-in for WithRetryLimit.
type fakeRetryLimit struct{ n int }

func (f fakeRetryLimit) NonstreamRetries(context.Context) int { return f.n }

// TestBufferedRetryBudgetFromSettings pins the M3 wiring: the non-stream
// budget comes from the injected settings reader per call, a broken read
// (<=0) falls back to the design constant, and the budget is resolved once
// per invocation — both candidates of one call see the same number.
func TestBufferedRetryBudgetFromSettings(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer dead.Close()
	body := []byte(`{"model":"platform","messages":[{"role":"user","content":"hi"}]}`)

	// Settings budget 1: a two-candidate call stops after the first channel.
	attempts, report := attemptsRecorder()
	fwd := gateway.NewForwarder(gateway.NewProxy(), fakeDecrypt).WithRetryLimit(fakeRetryLimit{n: 1})
	_, err := fwd.Buffered(context.Background(), sliceIterator([]repo.ChannelCandidate{
		candidateFor(dead, 1), candidateFor(dead, 2),
	}), body, report)
	if err == nil || !strings.Contains(err.Error(), "no upstream channel") {
		t.Fatalf("err = %v, want ErrNoChannel", err)
	}
	if len(*attempts) != 1 {
		t.Errorf("attempts = %d, want 1 (settings budget 1)", len(*attempts))
	}

	// Settings budget 4 stretches the window past the constant 3.
	attempts, report = attemptsRecorder()
	fwd = gateway.NewForwarder(gateway.NewProxy(), fakeDecrypt).WithRetryLimit(fakeRetryLimit{n: 4})
	_, err = fwd.Buffered(context.Background(), sliceIterator([]repo.ChannelCandidate{
		candidateFor(dead, 1), candidateFor(dead, 2), candidateFor(dead, 3), candidateFor(dead, 4),
	}), body, report)
	if err == nil {
		t.Fatal("err = nil, want ErrNoChannel")
	}
	if len(*attempts) != 4 {
		t.Errorf("attempts = %d, want 4 (settings budget 4)", len(*attempts))
	}

	// A broken read (<=0) keeps the pre-M3 constant: exactly 3 attempts.
	attempts, report = attemptsRecorder()
	fwd = gateway.NewForwarder(gateway.NewProxy(), fakeDecrypt).WithRetryLimit(fakeRetryLimit{n: 0})
	_, err = fwd.Buffered(context.Background(), sliceIterator([]repo.ChannelCandidate{
		candidateFor(dead, 1), candidateFor(dead, 2), candidateFor(dead, 3), candidateFor(dead, 4),
	}), body, report)
	if err == nil {
		t.Fatal("err = nil, want ErrNoChannel")
	}
	if len(*attempts) != 3 {
		t.Errorf("attempts = %d, want 3 (default budget on broken read)", len(*attempts))
	}
}

func TestStreamForwardsChunksAndCapturesUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The gateway must have injected stream_options.include_usage.
		body, _ := io.ReadAll(r.Body)
		var doc map[string]any
		_ = json.Unmarshal(body, &doc)
		so, _ := doc["stream_options"].(map[string]any)
		if so == nil || so["include_usage"] != true {
			t.Errorf("stream_options = %v, want injected include_usage", doc["stream_options"])
		}

		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, chunk := range []string{
			`{"choices":[{"delta":{"content":"你"}}]}`,
			`{"choices":[{"delta":{"content":"好"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2}}`,
			`[DONE]`,
		} {
			_, _ = w.Write([]byte("data: " + chunk + "\n\n"))
			flusher.Flush()
		}
	}))
	defer srv.Close()

	_, report := attemptsRecorder()
	w := httptest.NewRecorder()
	res, err := testForwarder(t).Stream(context.Background(), w, oneIterator(candidateFor(srv, 1)), []byte(`{"model":"platform","stream":true,"messages":[{"role":"user","content":"hi"}]}`), report)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if !res.Precise || res.Usage.PromptTokens != 9 || res.Usage.CompletionTokens != 2 {
		t.Errorf("usage = %+v precise=%v, want 9/2 precise", res.Usage, res.Precise)
	}
	if res.Content != "你好" {
		t.Errorf("content = %q, want 你好", res.Content)
	}
	if res.FinishReason != "stop" {
		t.Errorf("finish_reason = %q", res.FinishReason)
	}
	if got := w.Body.String(); !strings.Contains(got, `"content":"你"`) || !strings.Contains(got, "[DONE]") {
		t.Errorf("client body = %q, want the forwarded chunks", got)
	}
	if !w.Flushed {
		t.Error("response never flushed; SSE requires per-chunk flush")
	}
}

func TestStreamWithoutUsageCapturesContentForEstimation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, chunk := range []string{
			`{"choices":[{"delta":{"content":"abcd"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`[DONE]`,
		} {
			_, _ = w.Write([]byte("data: " + chunk + "\n\n"))
			flusher.Flush()
		}
	}))
	defer srv.Close()

	w := httptest.NewRecorder()
	res, err := testForwarder(t).Stream(context.Background(), w, oneIterator(candidateFor(srv, 1)), []byte(`{"model":"platform","stream":true,"messages":[{"role":"user","content":"hi"}]}`), nil)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if res.Precise {
		t.Error("usage marked precise without a usage chunk")
	}
	if res.Content != "abcd" {
		t.Errorf("content = %q, want abcd (estimation input)", res.Content)
	}
}

func TestStreamRespectsClientSuppliedStreamOptions(t *testing.T) {
	var seen atomic.Pointer[string]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen.Store(strPtr(string(body)))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	w := httptest.NewRecorder()
	_, err := testForwarder(t).Stream(context.Background(), w, oneIterator(candidateFor(srv, 1)),
		[]byte(`{"model":"platform","stream":true,"messages":[{"role":"user","content":"hi"}],"stream_options":{"include_usage":false}}`), nil)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if !strings.Contains(*seen.Load(), `"include_usage":false`) {
		t.Errorf("upstream body = %s, want the client's stream_options respected", *seen.Load())
	}
}

func TestStreamTimeoutAborts(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n"))
		w.(http.Flusher).Flush()
		<-release // hold the stream open past the overall ceiling
	}))
	defer srv.Close()
	defer close(release)

	slow := candidateFor(srv, 1)
	slow.TimeoutMs = 0
	c := slow
	forwarder := gateway.NewForwarder(gateway.NewProxy(), fakeDecrypt)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	w := httptest.NewRecorder()
	start := time.Now()
	_, err := forwarder.Stream(ctx, w, oneIterator(c), []byte(`{"model":"platform","stream":true,"messages":[{"role":"user","content":"hi"}]}`), nil)
	if err == nil {
		t.Fatal("stream over the ceiling returned no error")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("stream abort took %v, want promptly at the context ceiling", elapsed)
	}
}

// --- helpers ---------------------------------------------------------------

func fakeDecrypt(sealed string) (string, error) { return "decrypted-" + sealed, nil }

func strPtr(s string) *string { return &s }

func oneIterator(c repo.ChannelCandidate) func() (repo.ChannelCandidate, bool) {
	used := false
	return func() (repo.ChannelCandidate, bool) {
		if used {
			return repo.ChannelCandidate{}, false
		}
		used = true
		return c, true
	}
}

func sliceIterator(cs []repo.ChannelCandidate) func() (repo.ChannelCandidate, bool) {
	i := 0
	return func() (repo.ChannelCandidate, bool) {
		if i >= len(cs) {
			return repo.ChannelCandidate{}, false
		}
		c := cs[i]
		i++
		return c, true
	}
}
