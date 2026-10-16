// Router-level tests: the infrastructure probes of design section 5.5 and the
// authentication boundary of design section 3.5, wired exactly as production
// builds them.
package router_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/router"
)

func get(t *testing.T, engine *gin.Engine, path string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))

	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: response is not JSON: %v (%s)", path, err, w.Body.String())
	}
	return w, body
}

func TestHealthzReportsEachDependency(t *testing.T) {
	gin.SetMode(gin.TestMode)

	healthy := []router.Probe{
		{Name: "postgres", Ping: func(context.Context) error { return nil }},
		{Name: "redis", Ping: func(context.Context) error { return nil }},
	}
	engine := router.New(router.Deps{Probes: healthy})

	w, body := get(t, engine, "/healthz")
	if w.Code != http.StatusOK || body["status"] != "ok" {
		t.Errorf("healthy probes: status %d body %v, want 200/ok", w.Code, body)
	}
	if body["postgres"] != true || body["redis"] != true {
		t.Errorf("probe results = %v, want both true", body)
	}

	failing := []router.Probe{
		{Name: "postgres", Ping: func(context.Context) error { return nil }},
		{Name: "redis", Ping: func(context.Context) error { return errors.New("connection refused") }},
	}
	engine = router.New(router.Deps{Probes: failing})

	w, body = get(t, engine, "/healthz")
	if w.Code != http.StatusServiceUnavailable || body["status"] != "unavailable" {
		t.Errorf("failing probe: status %d body %v, want 503/unavailable", w.Code, body)
	}
	if body["postgres"] != true || body["redis"] != false {
		t.Errorf("probe results = %v, want postgres true and redis false", body)
	}
}

func TestReadyzReportsMigrationReadiness(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// No readiness function wired: always ready (test engines, and the M1
	// compose stack migrates before the gateway starts).
	engine := router.New(router.Deps{})
	w, body := get(t, engine, "/readyz")
	if w.Code != http.StatusOK || body["status"] != "ready" {
		t.Errorf("nil readiness: status %d body %v, want 200/ready", w.Code, body)
	}

	migrated := func(context.Context) error { return nil }
	engine = router.New(router.Deps{Ready: migrated})
	w, body = get(t, engine, "/readyz")
	if w.Code != http.StatusOK || body["status"] != "ready" {
		t.Errorf("migrated readiness: status %d body %v, want 200/ready", w.Code, body)
	}

	pending := func(context.Context) error { return errors.New("migrate has not run yet") }
	engine = router.New(router.Deps{Ready: pending})
	w, body = get(t, engine, "/readyz")
	if w.Code != http.StatusServiceUnavailable || body["status"] != "unavailable" {
		t.Errorf("unmigrated readiness: status %d body %v, want 503/unavailable", w.Code, body)
	}
}

// TestProtectedRoutesRequireAuthentication walks every authenticated route of
// design section 5.2 without a credential: the middleware must reject with the
// shared 40100 envelope. The nil services are safe here precisely because the
// middleware must stop the chain before any handler (or service) runs — a
// request that reached a nil dependency would fail the test loudly.
func TestProtectedRoutesRequireAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := router.New(router.Deps{})

	requests := []struct {
		method, path, body string
	}{
		{http.MethodPost, "/api/auth/logout", ""},
		{http.MethodGet, "/api/user/profile", ""},
		{http.MethodPut, "/api/user/password", `{"old_password":"a","new_password":"b"}`},
		{http.MethodGet, "/api/user/keys", ""},
		{http.MethodPost, "/api/user/keys", `{}`},
		{http.MethodPut, "/api/user/keys/1", `{"status":"enabled"}`},
		{http.MethodDelete, "/api/user/keys/1", ""},
	}
	for _, req := range requests {
		var r *http.Request
		if req.body == "" {
			r = httptest.NewRequest(req.method, req.path, nil)
		} else {
			r = httptest.NewRequest(req.method, req.path, strings.NewReader(req.body))
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)

		var env struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Data    any    `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Errorf("%s %s: not a business envelope: %v (%s)", req.method, req.path, err, w.Body.String())
			continue
		}
		if w.Code != http.StatusUnauthorized || env.Code != apperr.CodeUnauthorized {
			t.Errorf("%s %s: status %d code %d, want 401/%d",
				req.method, req.path, w.Code, env.Code, apperr.CodeUnauthorized)
		}
		if env.Data != nil {
			t.Errorf("%s %s: data = %v, want null", req.method, req.path, env.Data)
		}
	}
}
