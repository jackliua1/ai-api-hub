package middleware_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/middleware"
)

// envelope mirrors the shared business response shape (design section 5.0).
type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureSlog(t *testing.T) *logBuffer {
	t.Helper()
	buf := &logBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func panicRouter(panicValue any) *gin.Engine {
	r := gin.New()
	r.Use(middleware.RequestID(), middleware.Recovery())
	r.GET("/boom", func(c *gin.Context) {
		panic(panicValue)
	})
	return r
}

// TestRecoveryTurnsPanicIntoInternalEnvelope is the core safety property: a
// panic becomes 50000/internal_error while the detail and stack stay in logs.
func TestRecoveryTurnsPanicIntoInternalEnvelope(t *testing.T) {
	logs := captureSlog(t)
	r := panicRouter("db password hunter2 exploded")

	req := httptest.NewRequest(http.MethodGet, "/boom", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want %d", w.Code, http.StatusInternalServerError)
	}
	var got envelope
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %q is not the business envelope: %v", w.Body.String(), err)
	}
	if got.Code != apperr.CodeInternal || got.Message != "internal_error" {
		t.Errorf("envelope = %+v, want code %d message internal_error", got, apperr.CodeInternal)
	}
	if string(got.Data) != "null" {
		t.Errorf("data = %s, want null", got.Data)
	}
	for _, leak := range []string{"hunter2", "goroutine", "panic"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Errorf("response body leaks %q: %s", leak, w.Body.String())
		}
	}
	// The request id header written before the handler must survive.
	if !generatedID.MatchString(w.Header().Get(httpx.HeaderRequestID)) {
		t.Errorf("response %s = %q, want a generated id", httpx.HeaderRequestID, w.Header().Get(httpx.HeaderRequestID))
	}
	// Stack and panic value belong to the logs only.
	if !strings.Contains(logs.String(), "hunter2") {
		t.Errorf("log output lost the panic value: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "goroutine") {
		t.Errorf("log output lost the stack trace: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "request_id=") {
		t.Errorf("log output missing request_id: %s", logs.String())
	}
}

// TestRecoveryKeepsPartialResponse avoids corrupting an already-flushed body:
// once gin wrote bytes we can only abort, not append a second payload.
func TestRecoveryKeepsPartialResponse(t *testing.T) {
	logs := captureSlog(t)
	r := gin.New()
	r.Use(middleware.RequestID(), middleware.Recovery())
	r.GET("/partial", func(c *gin.Context) {
		c.String(http.StatusOK, "half a response")
		panic("after flush")
	})

	req := httptest.NewRequest(http.MethodGet, "/partial", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d (response already started)", w.Code, http.StatusOK)
	}
	if w.Body.String() != "half a response" {
		t.Errorf("body = %q, want the original partial payload", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "internal_error") {
		t.Errorf("body was appended to after flush: %q", w.Body.String())
	}
	if !strings.Contains(logs.String(), "after flush") {
		t.Errorf("log output lost the panic value: %s", logs.String())
	}
}

// TestRecoveryTreatsErrAbortHandlerAsAbort mirrors net/http: an intentional
// abort (client hung up on a stream) is not an error and gets no envelope.
func TestRecoveryTreatsErrAbortHandlerAsAbort(t *testing.T) {
	logs := captureSlog(t)
	r := panicRouter(http.ErrAbortHandler)

	req := httptest.NewRequest(http.MethodGet, "/boom", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if strings.Contains(w.Body.String(), "internal_error") {
		t.Errorf("ErrAbortHandler must not produce an error envelope, got %q", w.Body.String())
	}
	if strings.Contains(logs.String(), "panic recovered") {
		t.Errorf("ErrAbortHandler must not be logged as a panic: %s", logs.String())
	}
}

// TestRecoveryKeepsServingOtherRequests proves the engine is not left in an
// aborted state after a panic.
func TestRecoveryKeepsServingOtherRequests(t *testing.T) {
	captureSlog(t)
	r := panicRouter("boom")
	r.GET("/fine", func(c *gin.Context) {
		httpx.OK(c, nil)
	})

	req := httptest.NewRequest(http.MethodGet, "/fine", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}
	var got envelope
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %q is not the business envelope: %v", w.Body.String(), err)
	}
	if got.Code != 0 {
		t.Errorf("code = %d, want 0", got.Code)
	}
}
