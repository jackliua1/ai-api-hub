package admin_test

// Admin handler tests against the real router wiring, real repositories and
// the integration database: proves CRUD, the delete guards, the write-only
// key contract, and the audit trail end to end.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/contract"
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
		Alerts:  repo.NewAlertRepository(pool),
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

// TestAlertsListEndpoint drives GET /api/admin/alerts end to end through the
// production mount: the default status=open filter, the page envelope and the
// 4.13 wire fields (首次/最近 two-column pair, nullable source_id/resolved_at).
func TestAlertsListEndpoint(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	// Fixtures straight into the table (the scheduler's write path has its
	// own coverage); created_at runs AGAINST the id order (id 1 = oldest)
	// so the default id-DESC and the created_at-ASC orderings differ.
	for _, a := range []struct {
		id, day int
		level   string
		status  string
	}{
		{1, 1, "critical", "open"},
		{2, 3, "warning", "open"},
		{3, 2, "info", "resolved"},
	} {
		created := time.Date(2026, 10, a.day, 12, 0, 0, 0, time.UTC)
		var resolvedAt *time.Time
		if a.status == "resolved" {
			at := created.Add(time.Hour)
			resolvedAt = &at
		}
		if _, err := h.pool.Exec(ctx, `
			INSERT INTO alerts (level, source_type, source_id, message, status, last_seen_at, created_at, resolved_at)
			VALUES ($1, 'channel', $2, $3, $4, now(), $5, $6)`,
			a.level, a.id, fmt.Sprintf("alert-%d", a.id), a.status, created, resolvedAt); err != nil {
			t.Fatalf("seed alert %d: %v", a.id, err)
		}
	}

	type alertItem struct {
		ID         int64      `json:"id"`
		Level      string     `json:"level"`
		SourceType string     `json:"source_type"`
		SourceID   *int64     `json:"source_id"`
		Message    string     `json:"message"`
		Status     string     `json:"status"`
		LastSeenAt time.Time  `json:"last_seen_at"`
		CreatedAt  time.Time  `json:"created_at"`
		ResolvedAt *time.Time `json:"resolved_at"`
	}

	get := func(query string) (contract.Page[alertItem], int) {
		t.Helper()
		w := adminCall(t, h, http.MethodGet, "/api/admin/alerts"+query, "")
		var response struct {
			Code int                      `json:"code"`
			Data contract.Page[alertItem] `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode alerts response: %v", err)
		}
		return response.Data, w.Code
	}

	// Default: status=open, newest id first, 20/20 paging window.
	page, status := get("")
	if status != http.StatusOK {
		t.Fatalf("default status = %d, want 200", status)
	}
	if page.Total != 2 || len(page.Items) != 2 || page.Page != 1 || page.PageSize != 20 {
		t.Fatalf("page = %+v, want 2 open rows default paging", page)
	}
	if page.Items[0].ID != 2 || page.Items[0].Status != "open" || page.Items[0].ResolvedAt != nil {
		t.Errorf("first open row = %+v, want id 2 with null resolved_at", page.Items[0])
	}
	if page.Items[1].ID != 1 {
		t.Errorf("second open row id = %d, want 1 (id desc)", page.Items[1].ID)
	}

	// status=all adds the resolved row with its resolved_at populated.
	page, status = get("?status=all")
	if status != http.StatusOK || page.Total != 3 {
		t.Fatalf("status=all = %d total %d, want 3 open+resolved", status, page.Total)
	}
	var resolved *alertItem
	for i := range page.Items {
		if page.Items[i].Status == "resolved" {
			resolved = &page.Items[i]
		}
	}
	if resolved == nil || resolved.ResolvedAt == nil {
		t.Fatalf("resolved row missing resolved_at: %+v", resolved)
	}

	// Level filter and q fuzzy both compose with the status filter.
	page, _ = get("?status=all&level=info")
	if page.Total != 1 || page.Items[0].Level != "info" {
		t.Errorf("level filter = %+v, want the info row", page.Items)
	}
	page, _ = get("?status=all&q=alert-3")
	if page.Total != 1 || page.Items[0].ID != 3 {
		t.Errorf("q filter = %+v, want alert-3", page.Items)
	}

	// Sort whitelist: created_at asc re-orders the open rows (oldest first —
	// the reverse of the id-desc default above).
	page, _ = get("?status=open&sort=created_at&order=asc")
	if len(page.Items) != 2 || page.Items[0].ID != 1 || page.Items[1].ID != 2 {
		t.Errorf("created_at asc order = ids %d,%d, want 1,2", page.Items[0].ID, page.Items[1].ID)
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
func (stubProviders) Update(ctx context.Context, id int64, in repo.UpdateProviderInput) (repo.Provider, error) {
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
