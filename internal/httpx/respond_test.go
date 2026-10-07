package httpx_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

// logBuffer is a concurrency-safe sink for slog output.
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

// captureSlog routes the default logger into a buffer for the test duration.
func captureSlog(t *testing.T) *logBuffer {
	t.Helper()
	buf := &logBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func doRequest(r *gin.Engine, target string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// decodeEnvelope parses the body and asserts it carries exactly the three
// envelope fields — no ad-hoc keys may leak into business responses.
func decodeEnvelope(t *testing.T, body []byte) envelope {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("response body %q is not a JSON object: %v", body, err)
	}
	if len(fields) != 3 {
		t.Errorf("response body keys = %d (%v), want exactly code/message/data", len(fields), fields)
	}
	var got envelope
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("response body %q does not match the envelope: %v", body, err)
	}
	return got
}

// TestErrorWritesBusinessEnvelope covers every business code the M1 plan
// requires (design section 5.0): status line, envelope code and message.
func TestErrorWritesBusinessEnvelope(t *testing.T) {
	tests := []struct {
		name        string
		code        int
		wantStatus  int
		wantMessage string
	}{
		{"40001 missing param", apperr.CodeMissingParam, http.StatusBadRequest, "参数缺失"},
		{"40100 unauthorized", apperr.CodeUnauthorized, http.StatusUnauthorized, "未登录或登录已失效"},
		{"40200 insufficient balance", apperr.CodeInsufficientBalance, http.StatusPaymentRequired, "余额不足"},
		{"40301 not admin", apperr.CodeNotAdmin, http.StatusForbidden, "需要管理员权限"},
		{"40302 account not reviewed", apperr.CodeAccountNotReviewed, http.StatusForbidden, "账号未通过审核"},
		{"40303 registration closed", apperr.CodeRegisterClosed, http.StatusForbidden, "注册已关闭"},
		{"40304 invite only", apperr.CodeInviteOnly, http.StatusForbidden, "当前仅支持邀请码注册"},
		{"40401 key not found", apperr.CodeKeyNotFound, http.StatusNotFound, "API Key 不存在"},
		{"40901 order processed", apperr.CodeOrderProcessed, http.StatusConflict, "订单已处理"},
		{"40902 invite exhausted", apperr.CodeInviteExhausted, http.StatusConflict, "邀请码已用完"},
		{"40903 invite used", apperr.CodeInviteUsed, http.StatusConflict, "邀请码已被使用，不可删除"},
		{"42900 rate limited", apperr.CodeRateLimited, http.StatusTooManyRequests, "请求过于频繁，请稍后再试"},
		{"50000 internal", apperr.CodeInternal, http.StatusInternalServerError, "internal_error"},
	}

	captureSlog(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := gin.New()
			r.GET("/x", func(c *gin.Context) { httpx.Error(c, apperr.New(tt.code)) })

			w := doRequest(r, "/x", nil)
			if w.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", w.Code, tt.wantStatus)
			}
			if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			got := decodeEnvelope(t, w.Body.Bytes())
			if got.Code != tt.code {
				t.Errorf("body code = %d, want %d", got.Code, tt.code)
			}
			if got.Message != tt.wantMessage {
				t.Errorf("body message = %q, want %q", got.Message, tt.wantMessage)
			}
			if string(got.Data) != "null" {
				t.Errorf("body data = %s, want null", got.Data)
			}
		})
	}
}

func TestOKWritesSuccessEnvelope(t *testing.T) {
	captureSlog(t)
	tests := []struct {
		name string
		data any
	}{
		{"object", map[string]any{"id": 7, "username": "ada"}},
		{"array", []any{1, 2, 3}},
		{"null", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := gin.New()
			r.GET("/x", func(c *gin.Context) { httpx.OK(c, tt.data) })

			w := doRequest(r, "/x", nil)
			if w.Code != http.StatusOK {
				t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
			}
			got := decodeEnvelope(t, w.Body.Bytes())
			if got.Code != 0 {
				t.Errorf("body code = %d, want 0", got.Code)
			}
			if got.Message != "ok" {
				t.Errorf("body message = %q, want %q", got.Message, "ok")
			}
			if tt.data == nil && string(got.Data) != "null" {
				t.Errorf("body data = %s, want null", got.Data)
			}
			if tt.data != nil && !json.Valid(got.Data) {
				t.Errorf("body data = %s, want the marshalled payload", got.Data)
			}
		})
	}
}

// TestErrorUnknownFallsBackToInternal proves plain and wrapped non-app errors
// become 50000 with a generic message while the details only reach the logs.
func TestErrorUnknownFallsBackToInternal(t *testing.T) {
	logs := captureSlog(t)
	r := gin.New()
	r.Use(middleware.RequestID())
	r.GET("/x", func(c *gin.Context) {
		httpx.Error(c, fmt.Errorf("load api key: %w", errors.New("dial tcp 10.0.0.5:5432: connect: refused")))
	})

	w := doRequest(r, "/x", http.Header{"X-Request-Id": []string{"req-log-test"}})
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want %d", w.Code, http.StatusInternalServerError)
	}
	got := decodeEnvelope(t, w.Body.Bytes())
	if got.Code != apperr.CodeInternal {
		t.Errorf("body code = %d, want %d", got.Code, apperr.CodeInternal)
	}
	if got.Message != "internal_error" {
		t.Errorf("body message = %q, want %q", got.Message, "internal_error")
	}
	for _, leak := range []string{"dial tcp", "10.0.0.5", "load api key"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Errorf("response body leaks %q: %s", leak, w.Body.String())
		}
	}
	// The same detail must be visible server-side and correlated by request id.
	if !strings.Contains(logs.String(), "dial tcp 10.0.0.5:5432") {
		t.Errorf("log output lost the underlying error: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "request_id=req-log-test") {
		t.Errorf("log output missing request_id: %s", logs.String())
	}
}

// TestErrorKeepsWrappedApperrMessage proves fmt.Errorf wrapping preserves the
// business code while the wrap context stays out of the client response.
func TestErrorKeepsWrappedApperrMessage(t *testing.T) {
	captureSlog(t)
	r := gin.New()
	r.GET("/x", func(c *gin.Context) {
		httpx.Error(c, fmt.Errorf("load api key: %w", apperr.New(apperr.CodeKeyNotFound)))
	})

	w := doRequest(r, "/x", nil)
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d", w.Code, http.StatusNotFound)
	}
	got := decodeEnvelope(t, w.Body.Bytes())
	if got.Code != apperr.CodeKeyNotFound {
		t.Errorf("body code = %d, want %d", got.Code, apperr.CodeKeyNotFound)
	}
	if got.Message != "API Key 不存在" {
		t.Errorf("body message = %q, want %q", got.Message, "API Key 不存在")
	}
	if strings.Contains(w.Body.String(), "load api key") {
		t.Errorf("response body leaks wrap context: %s", w.Body.String())
	}
}

// TestErrorNilArgumentStaysInternal guards against a nil error ever producing
// a 200 or a malformed body.
func TestErrorNilArgumentStaysInternal(t *testing.T) {
	captureSlog(t)
	r := gin.New()
	r.GET("/x", func(c *gin.Context) { httpx.Error(c, nil) })

	w := doRequest(r, "/x", nil)
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want %d", w.Code, http.StatusInternalServerError)
	}
	got := decodeEnvelope(t, w.Body.Bytes())
	if got.Code != apperr.CodeInternal || got.Message != "internal_error" {
		t.Errorf("envelope = %+v, want code %d message internal_error", got, apperr.CodeInternal)
	}
}

// TestErrorSetsRetryAfterOnRateLimit covers design section 5.0 point 6: every
// 429 carries Retry-After, a concrete value set by the caller wins, and other
// codes stay clean.
func TestErrorSetsRetryAfterOnRateLimit(t *testing.T) {
	captureSlog(t)

	t.Run("default hint when no caller decided", func(t *testing.T) {
		r := gin.New()
		r.GET("/x", func(c *gin.Context) { httpx.Error(c, apperr.New(apperr.CodeRateLimited)) })

		w := doRequest(r, "/x", nil)
		if got := w.Header().Get(httpx.HeaderRetryAfter); got == "" {
			t.Errorf("%s = %q, want a default hint", httpx.HeaderRetryAfter, got)
		}
	})

	t.Run("caller supplied value is preserved", func(t *testing.T) {
		r := gin.New()
		r.GET("/x", func(c *gin.Context) {
			c.Header(httpx.HeaderRetryAfter, "7")
			httpx.Error(c, apperr.New(apperr.CodeRateLimited))
		})

		w := doRequest(r, "/x", nil)
		if got := w.Header().Get(httpx.HeaderRetryAfter); got != "7" {
			t.Errorf("%s = %q, want the caller's %q", httpx.HeaderRetryAfter, got, "7")
		}
	})

	t.Run("absent for other codes", func(t *testing.T) {
		r := gin.New()
		r.GET("/x", func(c *gin.Context) { httpx.Error(c, apperr.New(apperr.CodeMissingParam)) })

		w := doRequest(r, "/x", nil)
		if got := w.Header().Get(httpx.HeaderRetryAfter); got != "" {
			t.Errorf("%s = %q, want none for a 400", httpx.HeaderRetryAfter, got)
		}
	})
}
