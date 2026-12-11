package user_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/contract"
	handleruser "ai-api-hub/internal/handler/user"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/auth"
)

type panelFake struct {
	usageRows      []repo.StatsRow
	usageErr       error
	requestByUser  map[int64][]repo.UserRequestRow
	requestUser    int64
	transactionErr error
}

func (f *panelFake) UserUsage(context.Context, int64, string, string) ([]repo.StatsRow, error) {
	return f.usageRows, f.usageErr
}

func (f *panelFake) UserTransactions(context.Context, int64, string, string, int, int) ([]repo.UserTransactionsRow, int, error) {
	if f.transactionErr != nil {
		return nil, 0, f.transactionErr
	}
	return nil, 0, nil
}

func (f *panelFake) UserRequests(_ context.Context, userID, _ int64, _, _, _ string, _, _ int) ([]repo.UserRequestRow, int, error) {
	f.requestUser = userID
	return f.requestByUser[userID], len(f.requestByUser[userID]), nil
}

func userPanelRouter(uid int64, f handleruser.PanelRepo) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	claims := func(c *gin.Context) {
		c.Set(middleware.ClaimsContextKey, auth.Claims{UID: uid, JTI: "test"})
		c.Next()
	}
	r.GET("/api/user/usage", claims, handleruser.UserUsage(f))
	r.GET("/api/user/requests", claims, handleruser.UserRequests(f))
	r.GET("/api/user/export", claims, handleruser.ExportCSV(f))
	return r
}

func TestUserRequestsProjectsRetryLabelAndScopesUser(t *testing.T) {
	f := &panelFake{requestByUser: map[int64][]repo.UserRequestRow{
		7: {{RequestID: "req-a", Model: "model-a", Status: "ok", RetryCount: 2, RuleLabel: stringPointer("peak"), APIKeyID: int64Pointer(71), KeyName: stringPointer("alice-key")}},
		8: {{RequestID: "req-b", Model: "model-b", Status: "ok", RetryCount: 1, RuleLabel: stringPointer("base")}},
	}}
	for _, uid := range []int64{7, 8} {
		r := userPanelRouter(uid, f)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/user/requests", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("uid %d status=%d body=%s", uid, w.Code, w.Body.String())
		}
		var body struct {
			Data struct {
				Items []map[string]any `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if f.requestUser != uid || len(body.Data.Items) != 1 {
			t.Fatalf("uid=%d repository uid=%d items=%v", uid, f.requestUser, body.Data.Items)
		}
		row := body.Data.Items[0]
		if row["request_id"] == "req-a" && row["retry_count"] != float64(2) {
			t.Fatalf("retry count projection = %v", row)
		}
		if _, ok := row["rule_label"]; !ok {
			t.Fatalf("rule_label missing: %v", row)
		}
		for _, forbidden := range []string{"attempts", "price_snapshot", "upstream_cost", "profit", "trace"} {
			if _, ok := row[forbidden]; ok {
				t.Errorf("user request exposed %q", forbidden)
			}
		}
	}
}

func TestUserUsageOmitsUpstreamCostAndProfit(t *testing.T) {
	date, keyName, prefix := "2026-12-08", "my key", "sk-abcd"
	f := &panelFake{usageRows: []repo.StatsRow{{Date: &date, KeyName: &keyName, KeyPrefix: &prefix, Calls: 2, PromptTokens: 4, CompletionTokens: 3, Cost: 0.5, UpstreamCost: 99, Profit: 88}}}
	w := httptest.NewRecorder()
	userPanelRouter(7, f).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/user/usage?group=key", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(body)
	for _, forbidden := range []string{"upstream_cost", "profit"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Errorf("usage response contains %q: %s", forbidden, encoded)
		}
	}
	if !strings.Contains(string(encoded), `"key_name":"my key"`) || !strings.Contains(string(encoded), `"key_prefix":"sk-abcd"`) {
		t.Errorf("key group labels missing: %s", encoded)
	}
}

func TestUserRequestsRejectsInvalidKeyAndPaging(t *testing.T) {
	f := &panelFake{}
	for _, path := range []string{
		"/api/user/requests?api_key_id=nope",
		"/api/user/requests?page=0",
		"/api/user/requests?page_size=101",
	} {
		w := httptest.NewRecorder()
		userPanelRouter(7, f).ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s status=%d body=%s, want 400", path, w.Code, w.Body.String())
		}
	}
}

func TestExportCSVQueriesBeforeWritingAndValidatesFilters(t *testing.T) {
	f := &panelFake{usageErr: errors.New("database unavailable")}
	r := userPanelRouter(7, f)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/user/export?type=usage", nil))
	if w.Code == http.StatusOK || strings.HasPrefix(w.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("query failure started CSV response: %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	for _, path := range []string{"/api/user/export?type=other", "/api/user/export?range=all"} {
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s status=%d, want 400", path, w.Code)
		}
	}
}

type priceFake struct{ rows []repo.ModelPrice }

func (f priceFake) ListOnSale(context.Context) ([]repo.ModelPrice, error) { return f.rows, nil }

type rulesFake struct {
	rows []billing.PriceRule
	err  error
}

func (f rulesFake) ActiveRules(context.Context) ([]billing.PriceRule, error) { return f.rows, f.err }

type statusFake struct {
	rows            []billing.PriceRule
	availabilityErr error
	rulesErr        error
}

func (f statusFake) Availability24h(context.Context) (float64, error) { return 0.99, f.availabilityErr }
func (f statusFake) ActiveRulesNow(context.Context) ([]billing.PriceRule, error) {
	return f.rows, f.rulesErr
}

func TestPublicPricesExposeSaleRuleDTOOnly(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	label := "lunch"
	rule := billing.PriceRule{
		ID: 4, ModelName: "m", Label: &label,
		StartTime: time.Date(0, 1, 1, 11, 0, 0, 0, time.UTC),
		EndTime:   time.Date(0, 1, 1, 13, 0, 0, 0, time.UTC),
		Weekdays:  []int16{2}, SaleMultiplier: 1.5, CostMultiplier: 99,
		EffectiveFrom: &from, Status: "on",
	}
	r := gin.New()
	r.GET("/api/prices", handleruser.PublicPrices(priceFake{rows: []repo.ModelPrice{{ModelName: "m", InputSale: 10, OutputSale: 20, Status: "on"}}}, rulesFake{rows: []billing.PriceRule{rule}}, func() time.Time { return now }))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/prices", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(body)
	for _, forbidden := range []string{"cost_multiplier", "input_cost", "output_cost"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Errorf("public price response contains %q: %s", forbidden, encoded)
		}
	}
	if !strings.Contains(string(encoded), `"start_time":"11:00"`) || !strings.Contains(string(encoded), `"effective_from":"2026-12-01T00:00:00Z"`) {
		t.Errorf("public rule fields missing or malformed: %s", encoded)
	}
}

func TestPublicStatusOnlyReturnsRulesHitAtInjectedTime(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	rules := []billing.PriceRule{
		{ID: 0, ModelName: "m", StartTime: time.Date(0, 1, 1, 11, 0, 0, 0, time.UTC), EndTime: time.Date(0, 1, 1, 13, 0, 0, 0, time.UTC), SaleMultiplier: 99, Status: "off"},
		{ID: 1, ModelName: "m", StartTime: time.Date(0, 1, 1, 11, 0, 0, 0, time.UTC), EndTime: time.Date(0, 1, 1, 13, 0, 0, 0, time.UTC), SaleMultiplier: 2, Status: "on"},
		{ID: 2, ModelName: "later", StartTime: time.Date(0, 1, 1, 15, 0, 0, 0, time.UTC), EndTime: time.Date(0, 1, 1, 16, 0, 0, 0, time.UTC), SaleMultiplier: 3, Status: "on"},
	}
	r := gin.New()
	r.GET("/api/status", handleruser.PublicStatus(statusFake{rows: rules}, func() time.Time { return now }))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var body struct {
		Data struct {
			Active []map[string]any `json:"active_rules"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data.Active) != 1 || body.Data.Active[0]["model"] != "m" {
		t.Fatalf("active rules = %v, want only current hit", body.Data.Active)
	}
}

func TestPublicStatusReturnsReadErrorsAndHandlesNilDependency(t *testing.T) {
	for name, reader := range map[string]handleruser.StatusReader{
		"availability error": statusFake{availabilityErr: errors.New("availability unavailable")},
		"rules error":        statusFake{rulesErr: errors.New("rules unavailable")},
		"nil reader":         nil,
	} {
		t.Run(name, func(t *testing.T) {
			r := gin.New()
			r.GET("/api/status", handleruser.PublicStatus(reader))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/status", nil))
			if w.Code == http.StatusOK {
				t.Fatalf("status read failure returned success: %s", w.Body.String())
			}
		})
	}
}

func stringPointer(value string) *string { return &value }
func int64Pointer(value int64) *int64    { return &value }

var _ handleruser.PanelRepo = (*panelFake)(nil)
var _ = contract.UserUsageRow{}
