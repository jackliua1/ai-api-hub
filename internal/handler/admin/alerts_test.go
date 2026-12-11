// alerts_test.go: POST /alerts/:id/resolve end to end over a real schema
// (testdb) — the flip answers 200 with exactly one audit row, the idempotent
// repeat answers 200 without a second audit row, and an unknown id is a 404
// envelope. Skips without a database.
package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/auth"
	"ai-api-hub/internal/testdb"
)

// adminClaimsStub stands in for Authenticate+AdminOnly: it plants the claims
// the Auditor reads, exactly as the real middleware chain would.
func adminClaimsStub(adminID int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(middleware.ClaimsContextKey, auth.Claims{UID: adminID, Role: "admin", JTI: "test"})
		c.Next()
	}
}

func TestResolveAlertEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pool := testdb.Pool(t, "admin_alerts_resolve_test")
	ctx := context.Background()

	var adminID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, status, signup_source)
		VALUES ('resolve-admin', 'argon2id-placeholder', 'admin', 'active', 'seed')
		RETURNING id`).Scan(&adminID); err != nil {
		t.Fatalf("seed admin: %v", err)
	}

	alerts := repo.NewAlertRepository(pool)
	var alertID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO alerts (level, source_type, source_id, message, status, last_seen_at, created_at)
		VALUES ('warning', 'channel', 1, '渠道 A 失败率超阈值', 'open', now(), now())
		RETURNING id`).Scan(&alertID); err != nil {
		t.Fatalf("seed alert: %v", err)
	}

	r := gin.New()
	r.Use(adminClaimsStub(adminID))
	MountOperations(r.Group("/api/admin"), nil, nil, nil, alerts, Auditor{Audit: repo.NewAuditRepository(pool)})

	post := func(path string) (int, int) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
		var env struct {
			Code int `json:"code"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &env)
		return w.Code, env.Code
	}
	auditRows := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `
			SELECT count(*) FROM audit_logs WHERE action = 'alert.resolve' AND target_id = $1`, alertID).
			Scan(&n); err != nil {
			t.Fatalf("count audit rows: %v", err)
		}
		return n
	}

	// Unknown id: 404 before anything flips.
	if code, envCode := post("/api/admin/alerts/999999/resolve"); code != http.StatusNotFound || envCode != apperr.CodeNotFound {
		t.Fatalf("unknown id = HTTP %d code %d, want 404/40400", code, envCode)
	}

	// First resolve: 200, the row flips, exactly one audit row.
	if code, envCode := post("/api/admin/alerts/" + strconv.FormatInt(alertID, 10) + "/resolve"); code != http.StatusOK || envCode != apperr.CodeOK {
		t.Fatalf("resolve = HTTP %d code %d, want 200/0", code, envCode)
	}
	var status string
	var resolvedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT status, resolved_at FROM alerts WHERE id = $1`, alertID).
		Scan(&status, &resolvedAt); err != nil {
		t.Fatalf("reload alert: %v", err)
	}
	if status != "resolved" || resolvedAt.IsZero() {
		t.Fatalf("alert row = %s/%v, want resolved with resolved_at", status, resolvedAt)
	}
	if n := auditRows(); n != 1 {
		t.Fatalf("audit rows after first resolve = %d, want 1", n)
	}

	// Idempotent repeat: 200, and the audit trail stays at one row.
	if code, envCode := post("/api/admin/alerts/" + strconv.FormatInt(alertID, 10) + "/resolve"); code != http.StatusOK || envCode != apperr.CodeOK {
		t.Fatalf("repeat resolve = HTTP %d code %d, want 200/0", code, envCode)
	}
	if n := auditRows(); n != 1 {
		t.Errorf("audit rows after repeat resolve = %d, want still 1 (no double trail)", n)
	}

	// A malformed path id is 40001 before any store runs.
	if code, envCode := post("/api/admin/alerts/zero/resolve"); code != http.StatusBadRequest || envCode != apperr.CodeMissingParam {
		t.Errorf("malformed id = HTTP %d code %d, want 400/40001", code, envCode)
	}
}
