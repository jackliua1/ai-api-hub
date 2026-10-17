package admin_test

// Admin handler tests against the real router wiring, real repositories and
// the integration database: proves CRUD, the delete guards, the write-only
// key contract, and the audit trail end to end.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	adminhandler "ai-api-hub/internal/handler/admin"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/router"
	"ai-api-hub/internal/service/admin"
	"ai-api-hub/internal/service/auth"
	"ai-api-hub/internal/testdb"
)

type harness struct {
	pool   *pgxpool.Pool
	engine *gin.Engine
	audit  *repo.AuditRepository
}

// newHarness wires the admin routes exactly as production does, with the
// claims middleware stubbed to an authenticated admin (the JWT path has its
// own tests in middleware).
func newHarness(t *testing.T) harness {
	t.Helper()
	gin.SetMode(gin.TestMode)
	pool := testdb.Pool(t, "admin_test")

	providers := repo.NewProviderRepository(pool)
	audit := repo.NewAuditRepository(pool)
	channels := admin.NewChannelService(
		repo.NewChannelRepository(pool), providers, audit,
		fakeBreakerReset{}, func(plaintext string) (string, error) { return "sealed:" + plaintext, nil },
	)

	// The production chain minus the JWT: a stub middleware plants the
	// admin claims (Authenticate has its own tests; the role gate is
	// covered by the middleware suite). The admin id must exist: the
	// audit trail's FK points at users.
	var adminID int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO users (username, password_hash, role, status, signup_source)
		VALUES ('admin-x', 'argon2id-placeholder', 'admin', 'active', 'seed')
		RETURNING id`).Scan(&adminID); err != nil {
		t.Fatalf("seed admin user: %v", err)
	}
	r := gin.New()
	claims := func(c *gin.Context) {
		c.Set(middleware.ClaimsContextKey, auth.Claims{UID: adminID, Role: repo.RoleAdmin, JTI: "test"})
		c.Next()
	}
	adminGroup := r.Group("/api/admin", claims)
	router.MountAdmin(adminGroup, adminhandler.AdminDeps{
		Providers: providers, Channels: channels,
		Auditor: adminhandler.Auditor{Audit: audit},
	})
	return harness{pool: pool, engine: r, audit: audit}
}

type fakeBreakerReset struct{}

func (fakeBreakerReset) RecordSuccess(context.Context, int64) {}

func adminCall(t *testing.T, h harness, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.engine.ServeHTTP(w, req)
	return w
}

func TestProviderCRUDAndDeleteGuard(t *testing.T) {
	h := newHarness(t)

	w := adminCall(t, h, http.MethodPost, "/api/admin/providers",
		`{"code":"deepseek","name":"深度求索","adapter":"openaicompat"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"code":"deepseek"`) {
		t.Fatalf("create = %d %s", w.Code, w.Body.String())
	}

	// Duplicate code → 40900.
	w = adminCall(t, h, http.MethodPost, "/api/admin/providers",
		`{"code":"deepseek","name":"again"}`)
	if w.Code != http.StatusConflict {
		t.Errorf("duplicate create = %d, want 409", w.Code)
	}

	// List carries the channel_count aggregate.
	w = adminCall(t, h, http.MethodGet, "/api/admin/providers", "")
	if !strings.Contains(w.Body.String(), `"channel_count":0`) {
		t.Errorf("list = %s, want channel_count field", w.Body.String())
	}

	// Update.
	w = adminCall(t, h, http.MethodPut, "/api/admin/providers/1",
		`{"name":"深度求索（更新）","adapter":"openaicompat","status":"active"}`)
	if !strings.Contains(w.Body.String(), "更新") {
		t.Errorf("update = %s", w.Body.String())
	}

	// DELETE ?action=pause pauses instead of deleting.
	w = adminCall(t, h, http.MethodDelete, "/api/admin/providers/1?action=pause", "")
	if !strings.Contains(w.Body.String(), `"status":"paused"`) {
		t.Errorf("pause = %s", w.Body.String())
	}
}

func TestChannelLifecycleWriteOnlyKey(t *testing.T) {
	h := newHarness(t)

	// Seed the provider directly (its CRUD has its own test).
	if _, err := h.pool.Exec(context.Background(), `
		INSERT INTO providers (code, name, adapter) VALUES ('prov-x', 'X', 'openaicompat')`); err != nil {
		t.Fatalf("seed provider: %v", err)
	}

	w := adminCall(t, h, http.MethodPost, "/api/admin/channels",
		`{"name":"官方","provider_id":1,"base_url":"https://api.x.com","api_key":"sk-vendor-secret","timeout_ms":5000}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":1`) {
		t.Fatalf("create = %d %s", w.Code, w.Body.String())
	}

	// The response carries NO key material, plaintext or ciphertext.
	if strings.Contains(w.Body.String(), "sk-vendor-secret") || strings.Contains(w.Body.String(), "sealed:") {
		t.Errorf("channel response leaks key material: %s", w.Body.String())
	}

	// The stored ciphertext is the sealed plaintext.
	var sealed string
	if err := h.pool.QueryRow(context.Background(),
		`SELECT api_key_encrypted FROM channels WHERE id = 1`).Scan(&sealed); err != nil {
		t.Fatalf("read ciphertext: %v", err)
	}
	if sealed != "sealed:sk-vendor-secret" {
		t.Errorf("stored ciphertext = %q, want the sealed plaintext", sealed)
	}

	// Update WITHOUT api_key keeps the stored ciphertext.
	w = adminCall(t, h, http.MethodPut, "/api/admin/channels/1",
		`{"name":"官方改","provider_id":1,"base_url":"https://api.x.com/v1","status":"enabled"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("update = %d %s", w.Code, w.Body.String())
	}
	if err := h.pool.QueryRow(context.Background(),
		`SELECT api_key_encrypted FROM channels WHERE id = 1`).Scan(&sealed); err != nil {
		t.Fatalf("re-read ciphertext: %v", err)
	}
	if sealed != "sealed:sk-vendor-secret" {
		t.Errorf("ciphertext changed without a new key: %q", sealed)
	}

	// Delete → enabled (no usage yet) succeeds.
	w = adminCall(t, h, http.MethodDelete, "/api/admin/channels/1", "")
	if w.Code != http.StatusOK {
		t.Errorf("delete = %d %s", w.Code, w.Body.String())
	}

	// Audit rows for create/update/delete exist.
	var count int
	if err := h.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_logs WHERE action LIKE 'channel.%'`).Scan(&count); err != nil {
		t.Fatalf("count audit: %v", err)
	}
	if count != 3 {
		t.Errorf("audit rows = %d, want 3 (create+update+delete)", count)
	}
}

func TestChannelEnableResetsStatus(t *testing.T) {
	h := newHarness(t)
	seedProviderAndChannel(t, h.pool)

	if _, err := h.pool.Exec(context.Background(),
		`UPDATE channels SET status = 'auto_disabled' WHERE id = 1`); err != nil {
		t.Fatalf("auto-disable: %v", err)
	}
	w := adminCall(t, h, http.MethodPost, "/api/admin/channels/1/enable", "")
	if !strings.Contains(w.Body.String(), `"status":"enabled"`) {
		t.Errorf("enable = %d %s", w.Code, w.Body.String())
	}
}

func TestAdminRoutesRejectMissingClaims(t *testing.T) {
	// A guarded group without the claims middleware: AdminOnly refuses the
	// zero identity with 40100 before any handler runs (the 40301
	// non-admin path lives in the middleware suite).
	gin.SetMode(gin.TestMode)
	r := gin.New()
	adminGroup := r.Group("/api/admin", middleware.AdminOnly())
	router.MountAdmin(adminGroup, adminhandler.AdminDeps{Providers: stubProviders{}})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/providers", nil))
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "40100") {
		t.Errorf("status %d body %s, want 401/40100", w.Code, w.Body.String())
	}
}

// stubProviders satisfies the mounting interface without touching the DB.
type stubProviders struct{}

func (stubProviders) Create(ctx context.Context, in repo.CreateProviderInput) (repo.Provider, error) {
	return repo.Provider{}, nil
}
func (stubProviders) GetByID(ctx context.Context, id int64) (repo.Provider, error) {
	return repo.Provider{}, nil
}
func (stubProviders) ListWithCounts(ctx context.Context) ([]repo.ProviderWithCount, error) {
	return nil, nil
}
func (stubProviders) Update(ctx context.Context, id int64, name, adapter string, website, remark *string, status string) (repo.Provider, error) {
	return repo.Provider{}, nil
}
func (stubProviders) Delete(ctx context.Context, id int64) error { return nil }
func (stubProviders) UpdateStatus(ctx context.Context, id int64, status string) (repo.Provider, error) {
	return repo.Provider{}, nil
}

// --- helpers ---------------------------------------------------------------

func seedProviderAndChannel(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO providers (code, name, adapter) VALUES ('prov-y', 'Y', 'openaicompat')`); err != nil {
		t.Fatalf("seed provider: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO channels (name, provider_id, base_url, api_key_encrypted)
		VALUES ('ch-y', 1, 'https://y.example', 'sealed')`); err != nil {
		t.Fatalf("seed channel: %v", err)
	}
}
