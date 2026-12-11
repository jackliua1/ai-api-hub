package gateway_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ai-api-hub/internal/gateway"
	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/repo"
)

const protocolProxyBody = `{"model":"public","messages":[{"role":"user","content":"hello"}]}`
const protocolProxyStreamBody = `{"model":"public","stream":true,"messages":[{"role":"user","content":"hello"}]}`
const protocolProxyReply = `{"choices":[{"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":45}}`

func TestBufferedProtocolRejectsInvalidSuccessAndFailsOver(t *testing.T) {
	for _, badBody := range []string{
		`{"error":{"message":"secret-upstream-detail"}}`,
		`<html>upstream proxy error</html>`,
	} {
		t.Run(badBody, func(t *testing.T) {
			bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(badBody))
			}))
			defer bad.Close()
			good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(protocolProxyReply))
			}))
			defer good.Close()
			attempts, report := attemptsRecorder()
			result, err := testForwarder(t).Buffered(context.Background(),
				sliceIterator([]repo.ChannelCandidate{candidateFor(bad, 1), candidateFor(good, 2)}), []byte(protocolProxyBody), report)
			if err != nil || !result.Precise || result.Content != "recovered" {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if len(*attempts) != 2 || (*attempts)[0].Status != "error" || (*attempts)[1].Status != "ok" {
				t.Fatalf("attempts=%+v", *attempts)
			}
			if (*attempts)[0].Error != nil && strings.Contains(*(*attempts)[0].Error, "secret-upstream-detail") {
				t.Fatal("upstream response detail was copied into the attempt error")
			}
		})
	}
}

func TestBufferedProtocolDoesNotFollowCredentialRedirect(t *testing.T) {
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Store(true)
		_, _ = w.Write([]byte(protocolProxyReply))
	}))
	defer target.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer upstream.Close()
	_, err := testForwarder(t).Buffered(context.Background(), oneIterator(candidateFor(upstream, 1)), []byte(protocolProxyBody), nil)
	if !errors.Is(err, gateway.ErrNoChannel) || redirected.Load() {
		t.Fatalf("redirected=%v err=%v", redirected.Load(), err)
	}
}

func TestBufferedProtocolRejectsOversizedBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", (10<<20)+1)))
	}))
	defer upstream.Close()
	_, err := testForwarder(t).Buffered(context.Background(), oneIterator(candidateFor(upstream, 1)), []byte(protocolProxyBody), nil)
	if !errors.Is(err, gateway.ErrNoChannel) || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("err=%v, want oversized response rejected", err)
	}
}

func TestBufferedProtocolRejectsUnfinishedResponses(t *testing.T) {
	for _, status := range []string{"queued", "in_progress"} {
		t.Run(status, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"id":"pending","status":"` + status + `","output":[],"usage":{"input_tokens":0,"output_tokens":0}}`))
			}))
			defer upstream.Close()
			candidate := candidateFor(upstream, 1)
			candidate.Protocol = protocol.Responses
			_, err := testForwarder(t).BufferedProtocol(context.Background(), oneIterator(candidate),
				[]byte(`{"model":"public","input":"hello"}`), protocol.Responses, nil)
			if !errors.Is(err, gateway.ErrNoChannel) || !strings.Contains(err.Error(), "unfinished asynchronous") {
				t.Fatalf("err=%v, want unfinished response rejected before billing", err)
			}
		})
	}
}

func TestStreamProtocolCanRetryBeforeFirstFrame(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: error\ndata: {\"error\":{\"message\":\"private upstream error\"}}\n\n"))
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer good.Close()
	attempts, report := attemptsRecorder()
	out := httptest.NewRecorder()
	result, err := testForwarder(t).Stream(context.Background(), out,
		sliceIterator([]repo.ChannelCandidate{candidateFor(bad, 1), candidateFor(good, 2)}), []byte(protocolProxyStreamBody), report)
	if err != nil || result.Content != "recovered" || !strings.Contains(out.Body.String(), "[DONE]") {
		t.Fatalf("result=%+v err=%v body=%s", result, err, out.Body.String())
	}
	if len(*attempts) != 2 || (*attempts)[0].Status != "error" || (*attempts)[1].Status != "ok" {
		t.Fatalf("attempts=%+v", *attempts)
	}
	if strings.Contains(out.Body.String(), "private upstream error") {
		t.Fatal("failed first attempt was delivered to the client")
	}
}

func TestStreamProtocolDoesNotRetryOrSucceedAfterPartialFailure(t *testing.T) {
	for _, ending := range []string{
		"event: error\ndata: {\"error\":{\"message\":\"private upstream error\"}}\n\n",
		"",
	} {
		t.Run(ending, func(t *testing.T) {
			bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n" + ending))
			}))
			defer bad.Close()
			var retried atomic.Bool
			good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				retried.Store(true)
				_, _ = w.Write([]byte(protocolProxyReply))
			}))
			defer good.Close()
			attempts, report := attemptsRecorder()
			out := httptest.NewRecorder()
			result, err := testForwarder(t).Stream(context.Background(), out,
				sliceIterator([]repo.ChannelCandidate{candidateFor(bad, 1), candidateFor(good, 2)}), []byte(protocolProxyStreamBody), report)
			if err == nil || errors.Is(err, gateway.ErrNoChannel) || retried.Load() || result.Precise {
				t.Fatalf("result=%+v err=%v retried=%v", result, err, retried.Load())
			}
			if result.Content != "partial" || result.FinishReason != "upstream_error" || len(*attempts) != 1 || (*attempts)[0].Status != "error" {
				t.Fatalf("result=%+v attempts=%+v", result, *attempts)
			}
			body := out.Body.String()
			if strings.Contains(body, "[DONE]") || strings.Contains(body, "private upstream error") || !strings.Contains(body, "upstream_error") {
				t.Fatalf("body=%s", body)
			}
		})
	}
}

func TestStreamProtocolJoinsMultilineData(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = w.Write([]byte(": heartbeat\r\ndata: {\"choices\":\r\ndata: [{\"delta\":{\"content\":\"joined\"}}],\r\ndata: \"usage\":{\"prompt_tokens\":0,\"completion_tokens\":0}}\r\n\r\ndata: [DONE]\r\n\r\n"))
	}))
	defer upstream.Close()
	out := httptest.NewRecorder()
	result, err := testForwarder(t).Stream(context.Background(), out, oneIterator(candidateFor(upstream, 1)), []byte(protocolProxyStreamBody), nil)
	if err != nil || !result.Precise || result.Content != "joined" || result.Usage.PromptTokens != 0 || result.Usage.CompletionTokens != 0 {
		t.Fatalf("result=%+v err=%v body=%s", result, err, out.Body.String())
	}
}
