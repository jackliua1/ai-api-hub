package admin_test

// Pricing management tests (plan Task 16): models CRUD with the 不亏卖 floor,
// the /prices batch upsert, channel-model mappings, and the time-window rule
// overlap + worst-case checks with cache invalidation.

import (
	"context"
	"net/http"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/handler/admin"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/router"
	adminsvc "ai-api-hub/internal/service/admin"
	"ai-api-hub/internal/service/auth"
)

var adminClaims = auth.Claims{UID: 1, Role: repo.RoleAdmin, JTI: "pricing"}

func miniredisFor(t *testing.T) *miniredis.Miniredis {
	t.Helper()
	return miniredis.RunT(t)
}

func redisFor(t *testing.T, mr *miniredis.Miniredis) *redis.Client {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func newPricingHarness(t *testing.T) (harness, *billing.RuleCache) {
	t.Helper()
	h := newHarness(t)

	mr := miniredisFor(t)
	rdb := redisFor(t, mr)
	rules := billing.NewRuleCache(rdb, billing.RepoRuleSource{Rules: repo.NewPriceRuleRepository(h.pool)})
	pricing := &admin.Pricing{
		Prices: repo.NewModelPriceRepository(h.pool),
		Maps:   repo.NewChannelModelRepository(h.pool),
		Rules:  repo.NewPriceRuleRepository(h.pool),
		Quoter: rules,
	}
	// Re-mount with the pricing routes on a fresh engine.
	claims := func(c *gin.Context) {
		c.Set(middleware.ClaimsContextKey, adminClaims)
		c.Next()
	}
	r := gin.New()
	adminGroup := r.Group("/api/admin", claims)
	router.MountAdmin(adminGroup, admin.AdminDeps{
		Providers: repo.NewProviderRepository(h.pool),
		Channels: adminsvc.NewChannelService(repo.NewChannelRepository(h.pool),
			repo.NewProviderRepository(h.pool), h.audit, fakeBreakerReset{},
			func(plaintext string) (string, error) { return "sealed:" + plaintext, nil }),
		Pricing: pricing,
		Auditor: admin.Auditor{Audit: h.audit},
	})
	h.engine = r
	return h, rules
}

func TestModelCrudAndSaleFloor(t *testing.T) {
	h, _ := newPricingHarness(t)

	// Create a model.
	w := adminCall(t, h, http.MethodPost, "/api/admin/models",
		`{"model":"deepseek-chat","input_sale":2,"output_sale":4,"description":"通用对话"}`)
	if w.Code != http.StatusOK || !contains(w.Body.String(), `"model":"deepseek-chat"`) {
		t.Fatalf("create = %d %s", w.Code, w.Body.String())
	}

	// A channel mapping with cost 5: the sale floor (2/4) now blocks
	// raising... rather, selling BELOW the max channel cost fails.
	seedProviderAndChannel(t, h.pool)
	if _, err := h.pool.Exec(context.Background(), `
		INSERT INTO channel_models (channel_id, platform_model, upstream_model, input_cost, output_cost)
		VALUES (1, 'deepseek-chat', 'ds-v1', 5, 8)`); err != nil {
		t.Fatalf("seed mapping: %v", err)
	}

	w = adminCall(t, h, http.MethodPut, "/api/admin/models/deepseek-chat",
		`{"input_sale":1,"output_sale":2}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("sale below cost = %d %s, want 400", w.Code, w.Body.String())
	}

	// Raising above the floor succeeds.
	w = adminCall(t, h, http.MethodPut, "/api/admin/models/deepseek-chat",
		`{"input_sale":6,"output_sale":9}`)
	if w.Code != http.StatusOK || !contains(w.Body.String(), `"input_sale":6`) {
		t.Errorf("raise = %d %s", w.Code, w.Body.String())
	}

	// Delete with a channel reference → 40900 (只能下架).
	w = adminCall(t, h, http.MethodDelete, "/api/admin/models/deepseek-chat", "")
	if w.Code != http.StatusConflict {
		t.Errorf("delete with refs = %d, want 409", w.Code)
	}
}

func TestPricesBatchUpsert(t *testing.T) {
	h, _ := newPricingHarness(t)

	w := adminCall(t, h, http.MethodPut, "/api/admin/prices",
		`[{"model":"m-one","input_sale":1,"output_sale":2},{"model":"m-two","input_sale":3,"output_sale":4}]`)
	if w.Code != http.StatusOK {
		t.Fatalf("batch = %d %s", w.Code, w.Body.String())
	}

	// Both rows exist (upsert created the new names).
	for _, model := range []string{"m-one", "m-two"} {
		if _, err := repo.NewModelPriceRepository(h.pool).Get(context.Background(), model); err != nil {
			t.Errorf("model %s missing after batch: %v", model, err)
		}
	}

	// A row violating the floor rolls the whole batch back (no partial).
	seedProviderAndChannel(t, h.pool)
	if _, err := h.pool.Exec(context.Background(), `
		INSERT INTO channel_models (channel_id, platform_model, upstream_model, input_cost, output_cost)
		VALUES (1, 'm-two', 'mt-v1', 10, 10)`); err != nil {
		t.Fatalf("seed mapping: %v", err)
	}
	w = adminCall(t, h, http.MethodPut, "/api/admin/prices",
		`[{"model":"m-one","input_sale":1.5,"output_sale":2.5},{"model":"m-two","input_sale":1,"output_sale":1}]`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("bad batch = %d, want 400", w.Code)
	}
	if _, err := repo.NewModelPriceRepository(h.pool).Get(context.Background(), "m-one"); err != nil {
		t.Fatalf("read m-one: %v", err)
	}
	var sale float64
	if err := h.pool.QueryRow(context.Background(),
		`SELECT input_sale FROM model_prices WHERE model_name = 'm-one'`).Scan(&sale); err != nil {
		t.Fatalf("read sale: %v", err)
	}
	if sale != 1 {
		t.Errorf("m-one input_sale = %v, want untouched 1 (batch is all-or-nothing)", sale)
	}
}

func TestChannelModelMappings(t *testing.T) {
	h, _ := newPricingHarness(t)
	seedProviderAndChannel(t, h.pool)
	if _, err := h.pool.Exec(context.Background(), `
		INSERT INTO model_prices (model_name, input_sale, output_sale) VALUES ('map-model', 2, 4)`); err != nil {
		t.Fatalf("seed model: %v", err)
	}

	w := adminCall(t, h, http.MethodPost, "/api/admin/channel-models",
		`{"channel_id":1,"platform_model":"map-model","upstream_model":"map-v1","input_cost":1,"output_cost":2}`)
	if w.Code != http.StatusOK || !contains(w.Body.String(), `"id":1`) {
		t.Fatalf("create mapping = %d %s", w.Code, w.Body.String())
	}

	// Duplicate (channel, model) → 40900.
	w = adminCall(t, h, http.MethodPost, "/api/admin/channel-models",
		`{"channel_id":1,"platform_model":"map-model","upstream_model":"map-v2","input_cost":1,"output_cost":2}`)
	if w.Code != http.StatusConflict {
		t.Errorf("duplicate mapping = %d, want 409", w.Code)
	}

	// Disable via update (历史保留场景).
	w = adminCall(t, h, http.MethodPut, "/api/admin/channel-models/1",
		`{"upstream_model":"map-v1","input_cost":1,"output_cost":2,"enabled":false}`)
	if !contains(w.Body.String(), `"enabled":false`) {
		t.Errorf("disable = %s", w.Body.String())
	}

	// Delete removes the row entirely.
	w = adminCall(t, h, http.MethodDelete, "/api/admin/channel-models/1", "")
	if w.Code != http.StatusOK {
		t.Errorf("delete mapping = %d %s", w.Code, w.Body.String())
	}
}

func TestPriceRulesOverlapAndWorstCase(t *testing.T) {
	h, rules := newPricingHarness(t)
	if _, err := h.pool.Exec(context.Background(), `
		INSERT INTO model_prices (model_name, input_sale, output_sale) VALUES ('rule-model', 2, 4)`); err != nil {
		t.Fatalf("seed model: %v", err)
	}

	// Create the evening rule.
	w := adminCall(t, h, http.MethodPost, "/api/admin/price-rules",
		`{"model_name":"rule-model","label":"晚高峰","start_time":"19:00","end_time":"23:00","sale_multiplier":2,"cost_multiplier":1}`)
	if w.Code != http.StatusOK || !contains(w.Body.String(), `"id":1`) {
		t.Fatalf("create rule = %d %s", w.Code, w.Body.String())
	}

	// Overlap (plain windows) → rejected.
	w = adminCall(t, h, http.MethodPost, "/api/admin/price-rules",
		`{"model_name":"rule-model","start_time":"22:00","end_time":"23:30","sale_multiplier":2,"cost_multiplier":1}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("overlap = %d %s, want 400", w.Code, w.Body.String())
	}

	// Crossing-midnight overlap (23:30-02:00 overlaps 19:00-23:00 at 23:30 boundary? no:
	// half-open [19,23) vs [23.5h, 2h) — no overlap; this one must PASS.
	w = adminCall(t, h, http.MethodPost, "/api/admin/price-rules",
		`{"model_name":"rule-model","start_time":"23:30","end_time":"02:00","sale_multiplier":2,"cost_multiplier":1}`)
	if w.Code != http.StatusOK {
		t.Errorf("crossing rule = %d %s, want 200 (no overlap)", w.Code, w.Body.String())
	}

	// Crossing-midnight true overlap with the plain rule → rejected.
	w = adminCall(t, h, http.MethodPost, "/api/admin/price-rules",
		`{"model_name":"rule-model","start_time":"23:30","end_time":"20:00","sale_multiplier":2,"cost_multiplier":1}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("crossing overlap = %d, want 400", w.Code)
	}

	// Multiplier < 1 → rejected.
	w = adminCall(t, h, http.MethodPost, "/api/admin/price-rules",
		`{"model_name":"rule-model","start_time":"01:00","end_time":"03:00","sale_multiplier":0.5,"cost_multiplier":1}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("multiplier < 1 = %d, want 400", w.Code)
	}

	// Rule writes invalidate the cache.
	n, err := rules.ActiveRules(context.Background())
	if err != nil {
		t.Fatalf("ActiveRules: %v", err)
	}
	if len(n) != 2 {
		t.Errorf("active rules = %d, want 2 (the two valid ones)", len(n))
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
