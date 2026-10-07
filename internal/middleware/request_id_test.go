package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/middleware"
)

// generatedID matches the shape middleware.RequestID mints for absent or
// rejected client ids: "req_" plus 32 hex characters (4+32 = 36 <= 64).
var generatedID = regexp.MustCompile(`^req_[0-9a-f]{32}$`)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

// echoRouter reports the id the handler observed in the Gin context.
func echoRouter() *gin.Engine {
	r := gin.New()
	r.Use(middleware.RequestID())
	r.GET("/echo", func(c *gin.Context) {
		c.String(http.StatusOK, "%s", httpx.RequestID(c))
	})
	return r
}

func runIDRequest(r *gin.Engine, clientID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/echo", nil)
	if clientID != "" {
		req.Header.Set(httpx.HeaderRequestID, clientID)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestRequestIDEchoesSuppliedID(t *testing.T) {
	r := echoRouter()
	clientID := "req_client-supplied.123:abc"

	w := runIDRequest(r, clientID)

	if got := w.Header().Get(httpx.HeaderRequestID); got != clientID {
		t.Errorf("response %s = %q, want %q", httpx.HeaderRequestID, got, clientID)
	}
	if got := w.Body.String(); got != clientID {
		t.Errorf("handler context id = %q, want %q", got, clientID)
	}
}

func TestRequestIDGeneratesWhenAbsent(t *testing.T) {
	r := echoRouter()

	first := runIDRequest(r, "")
	second := runIDRequest(r, "")

	for _, w := range []*httptest.ResponseRecorder{first, second} {
		id := w.Header().Get(httpx.HeaderRequestID)
		if !generatedID.MatchString(id) {
			t.Errorf("generated %s = %q, want %q", httpx.HeaderRequestID, id, generatedID.String())
		}
		if len(id) > middleware.MaxRequestIDLen {
			t.Errorf("generated id %q exceeds MaxRequestIDLen=%d", id, middleware.MaxRequestIDLen)
		}
		if body := w.Body.String(); body != id {
			t.Errorf("handler context id = %q, want %q", body, id)
		}
	}
	if first.Header().Get(httpx.HeaderRequestID) == second.Header().Get(httpx.HeaderRequestID) {
		t.Errorf("two generated ids are identical: %q", first.Header().Get(httpx.HeaderRequestID))
	}
}

// TestRequestIDReplacesInvalidIDs keeps client input bounded and log-safe:
// ids longer than the usage_logs.request_id column or carrying an unexpected
// charset are discarded instead of echoed.
func TestRequestIDReplacesInvalidIDs(t *testing.T) {
	tests := []struct {
		name   string
		supply string
	}{
		{"too long", strings.Repeat("a", middleware.MaxRequestIDLen+1)},
		{"spaces", "id with spaces"},
		{"newline-ish control char", "bad\x00id"},
		{"non ascii", "请求-id"},
	}

	r := echoRouter()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := runIDRequest(r, tt.supply)

			id := w.Header().Get(httpx.HeaderRequestID)
			if !generatedID.MatchString(id) {
				t.Errorf("id = %q, want a freshly generated one matching %q", id, generatedID.String())
			}
			if id == tt.supply {
				t.Errorf("invalid id %q was echoed back", tt.supply)
			}
			if len(id) > middleware.MaxRequestIDLen {
				t.Errorf("id %q exceeds MaxRequestIDLen=%d", id, middleware.MaxRequestIDLen)
			}
		})
	}
}

// TestRequestIDAcceptsMaxLengthBoundaries documents the exact bound: exactly
// MaxRequestIDLen valid characters pass through, one more is replaced.
func TestRequestIDAcceptsMaxLengthBoundaries(t *testing.T) {
	r := echoRouter()

	exact := strings.Repeat("a", middleware.MaxRequestIDLen)
	w := runIDRequest(r, exact)
	if got := w.Header().Get(httpx.HeaderRequestID); got != exact {
		t.Errorf("id of exactly MaxRequestIDLen = %q, want it echoed (%q)", got, exact)
	}

	w = runIDRequest(r, exact+"b")
	if got := w.Header().Get(httpx.HeaderRequestID); got == exact+"b" {
		t.Errorf("id of MaxRequestIDLen+1 = %q, want it replaced", got)
	}
}

// TestRequestIDSetOnEveryResponse makes sure the header is present before the
// handler runs, so it survives panics handled downstream.
func TestRequestIDSetOnEveryResponse(t *testing.T) {
	r := echoRouter()

	w := runIDRequest(r, "")
	if !strings.HasPrefix(w.Header().Get(httpx.HeaderRequestID), "req_") {
		t.Errorf("missing generated request id header: %v", w.Header())
	}
}
