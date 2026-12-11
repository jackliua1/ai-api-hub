package middleware_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/auth"
	"ai-api-hub/internal/testdb"
)

// testdbPool gives this package its own schema; call it at most once per test.
func testdbPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testdb.Pool(t, "middleware_test")
}

// adminHarness mounts one guarded route behind the claims middleware, as the
// real router composes Authenticate → AdminOnly.
func adminHarness(t *testing.T, role string) (*gin.Engine, *bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	reached := new(bool)
	claims := func(c *gin.Context) {
		c.Set(middleware.ClaimsContextKey, auth.Claims{UID: 1, Role: role, JTI: "jti"})
		c.Next()
	}
	r.GET("/api/admin/probe", claims, middleware.AdminOnly(), func(c *gin.Context) {
		*reached = true
		c.JSON(http.StatusOK, gin.H{})
	})
	return r, reached
}

func TestAdminOnlyAllowsAdminRole(t *testing.T) {
	r, reached := adminHarness(t, repo.RoleAdmin)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/probe", nil))
	if w.Code != http.StatusOK || !*reached {
		t.Errorf("admin blocked: status %d reached %v", w.Code, *reached)
	}
}

func TestAdminOnlyRejectsOtherRoles(t *testing.T) {
	for _, role := range []string{repo.RoleUser, "", "root"} {
		r, reached := adminHarness(t, role)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/probe", nil))

		var body struct {
			Code int `json:"code"`
			Data any `json:"data"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusForbidden || body.Code != apperr.CodeNotAdmin {
			t.Errorf("role %q: status %d code %d, want 403/40301", role, w.Code, body.Code)
		}
		if *reached {
			t.Errorf("role %q reached the admin route", role)
		}
	}
}

func TestAdminOnlyRejectsMissingClaims(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/admin/probe", middleware.AdminOnly(), func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{}) })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/probe", nil))
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "40100") {
		t.Errorf("status %d body %s, want 401/40100", w.Code, w.Body.String())
	}
}

// auditWriteTest needs the integration database; kept in this file because it
// guards the admin foundation.
func TestAuditWrite(t *testing.T) {
	pool := testdbPool(t)
	ctx := context.Background()
	var adminID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, status, signup_source)
		VALUES ('audit-admin', 'test-placeholder', 'admin', 'active', 'seed')
		RETURNING id`).Scan(&adminID); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
	audit := repo.NewAuditRepository(pool)
	detail, _ := json.Marshal(map[string]any{"before": 1, "after": 2})
	if err := audit.Write(ctx, repo.AuditInput{
		AdminID: adminID, Action: "price.update", TargetType: "model_prices", TargetID: 7,
		Detail: detail, IP: "127.0.0.1",
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	var action string
	if err := pool.QueryRow(ctx,
		`SELECT action FROM audit_logs WHERE admin_id = $1 AND target_id = 7`, adminID).Scan(&action); err != nil {
		t.Fatalf("read audit row: %v", err)
	}
	if action != "price.update" {
		t.Errorf("action = %q", action)
	}
}
