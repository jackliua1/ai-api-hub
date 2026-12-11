// sort_test.go: the admin sort parameter parsing — a bad sort/order is 40001
// before any store runs, a whitelisted sort reaches the service/repo as its
// SQL fragment, and a request without sort params keeps the default ordering
// ("" ordering, the repository falls back to id DESC).
package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/repo"
	adminsvc "ai-api-hub/internal/service/admin"
)

func TestSortClause(t *testing.T) {
	gin.SetMode(gin.TestMode)
	allowed := map[string]string{"created_at": "u.created_at", "balance": "u.balance"}
	for _, tt := range []struct {
		name, query string
		defaultExpr string
		want        string
		wantErr     bool
	}{
		{"no params keeps the repo default", "", "", "", false},
		{"no params returns defaultExpr", "", "u.created_at DESC", "u.created_at DESC", false},
		{"sort defaults to desc", "sort=balance", "", "u.balance DESC", false},
		{"asc direction", "sort=balance&order=asc", "", "u.balance ASC", false},
		{"explicit desc direction", "sort=balance&order=desc", "", "u.balance DESC", false},
		{"order without sort is ignored", "order=asc", "", "", false},
		{"unknown sort key", "sort=id", "", "", true},
		{"unknown direction", "sort=balance&order=descending", "", "", true},
		{"unknown direction without sort", "order=down", "", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodGet, "/?"+tt.query, nil)
			got, err := sortClause(c, allowed, tt.defaultExpr)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("sortClause(%q) = %v, want %q", tt.query, err, tt.want)
				}
				if got != tt.want {
					t.Errorf("sortClause(%q) = %q, want %q", tt.query, got, tt.want)
				}
				return
			}
			if !apperr.HasCode(err, apperr.CodeMissingParam) {
				t.Fatalf("sortClause(%q) err = %v, want 40001", tt.query, err)
			}
			if e := apperr.From(err); e.HTTPStatus != http.StatusBadRequest {
				t.Errorf("sortClause(%q) http status = %d, want 400", tt.query, e.HTTPStatus)
			}
		})
	}
}

// userSearchRecorder records the orderBy the handler forwards; everything
// else of UsersAdminService is unused by the route under test.
type userSearchRecorder struct {
	called     bool
	gotOrderBy string
}

func (s *userSearchRecorder) Search(_ context.Context, _, _, _, orderBy string, _, _ int) (contract.Page[contract.AdminUser], error) {
	s.called, s.gotOrderBy = true, orderBy
	return contract.Page[contract.AdminUser]{}, nil
}

func (userSearchRecorder) Create(context.Context, int64, adminsvc.CreateUserInput) (contract.AdminUser, error) {
	return contract.AdminUser{}, nil
}
func (userSearchRecorder) AdjustBalance(context.Context, int64, int64, float64, string) (contract.AdminUser, error) {
	return contract.AdminUser{}, nil
}
func (userSearchRecorder) SetStatus(context.Context, int64, int64, string) error { return nil }
func (userSearchRecorder) SetRemark(context.Context, int64, int64, *string) error {
	return nil
}
func (userSearchRecorder) Kick(context.Context, int64, int64) error { return nil }
func (userSearchRecorder) ResetPassword(context.Context, int64, int64, string) error {
	return nil
}
func (userSearchRecorder) Detail(context.Context, int64) (contract.AdminUser, error) {
	return contract.AdminUser{}, nil
}

func TestListUsersSortParam(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name, query, wantOrderBy string
		wantHTTP, wantCode       int
	}{
		{"default ordering", "", "", http.StatusOK, apperr.CodeOK},
		{"whitelisted sort", "?sort=balance&order=asc", "u.balance ASC", http.StatusOK, apperr.CodeOK},
		{"unknown sort", "?sort=id", "", http.StatusBadRequest, apperr.CodeMissingParam},
		{"unknown order", "?sort=balance&order=both", "", http.StatusBadRequest, apperr.CodeMissingParam},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := &userSearchRecorder{}
			r := gin.New()
			r.GET("/api/admin/users", listUsers(rec))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/users"+tt.query, nil))

			var body struct {
				Code int `json:"code"`
			}
			if err := jsonUnmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != tt.wantHTTP || body.Code != tt.wantCode {
				t.Fatalf("response = %d %s; want HTTP %d, code %d", w.Code, w.Body.String(), tt.wantHTTP, tt.wantCode)
			}
			if tt.wantHTTP == http.StatusOK && (!rec.called || rec.gotOrderBy != tt.wantOrderBy) {
				t.Errorf("service orderBy = %q (called %v), want %q", rec.gotOrderBy, rec.called, tt.wantOrderBy)
			}
		})
	}
}

// orderListRecorder records the orderBy of the admin order route.
type orderListRecorder struct {
	called     bool
	gotOrderBy string
}

func (s *orderListRecorder) List(_ context.Context, _, _, orderBy string, _, _ int) (contract.Page[contract.AdminOrder], error) {
	s.called, s.gotOrderBy = true, orderBy
	return contract.Page[contract.AdminOrder]{}, nil
}
func (orderListRecorder) Confirm(context.Context, int64, int64) (contract.AdminOrder, error) {
	return contract.AdminOrder{}, nil
}
func (orderListRecorder) Reject(context.Context, int64, int64, string) (contract.AdminOrder, error) {
	return contract.AdminOrder{}, nil
}

func TestListOrdersAdminSortParam(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name, query, wantOrderBy string
		wantHTTP, wantCode       int
	}{
		{"default ordering", "", "", http.StatusOK, apperr.CodeOK},
		{"whitelisted sort", "?sort=amount", "o.amount DESC", http.StatusOK, apperr.CodeOK},
		{"unknown sort", "?sort=order_no", "", http.StatusBadRequest, apperr.CodeMissingParam},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := &orderListRecorder{}
			r := gin.New()
			r.GET("/api/admin/orders", ListOrdersAdmin(rec))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/orders"+tt.query, nil))

			var body struct {
				Code int `json:"code"`
			}
			if err := jsonUnmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != tt.wantHTTP || body.Code != tt.wantCode {
				t.Fatalf("response = %d %s; want HTTP %d, code %d", w.Code, w.Body.String(), tt.wantHTTP, tt.wantCode)
			}
			if tt.wantHTTP == http.StatusOK && (!rec.called || rec.gotOrderBy != tt.wantOrderBy) {
				t.Errorf("service orderBy = %q (called %v), want %q", rec.gotOrderBy, rec.called, tt.wantOrderBy)
			}
		})
	}
}

// settlementListRecorder records the orderBy of the settlements route.
type settlementListRecorder struct {
	called     bool
	gotOrderBy string
}

func (s *settlementListRecorder) List(_ context.Context, _, orderBy string, _, _ int) (contract.Page[repo.SettlementRow], error) {
	s.called, s.gotOrderBy = true, orderBy
	return contract.Page[repo.SettlementRow]{}, nil
}
func (settlementListRecorder) Collect(context.Context, int64, int64) (billing.CollectResult, error) {
	return billing.CollectResult{}, nil
}
func (settlementListRecorder) Waive(context.Context, int64, int64, string) error { return nil }

func TestListSettlementsSortParam(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name, query, wantOrderBy string
		wantHTTP, wantCode       int
	}{
		{"default ordering", "", "", http.StatusOK, apperr.CodeOK},
		{"whitelisted sort", "?sort=cost&order=asc", "u.cost ASC", http.StatusOK, apperr.CodeOK},
		{"unknown sort", "?sort=amount", "", http.StatusBadRequest, apperr.CodeMissingParam},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := &settlementListRecorder{}
			r := gin.New()
			r.GET("/api/admin/settlements", ListSettlements(rec))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/settlements"+tt.query, nil))

			var body struct {
				Code int `json:"code"`
			}
			if err := jsonUnmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != tt.wantHTTP || body.Code != tt.wantCode {
				t.Fatalf("response = %d %s; want HTTP %d, code %d", w.Code, w.Body.String(), tt.wantHTTP, tt.wantCode)
			}
			if tt.wantHTTP == http.StatusOK && (!rec.called || rec.gotOrderBy != tt.wantOrderBy) {
				t.Errorf("service orderBy = %q (called %v), want %q", rec.gotOrderBy, rec.called, tt.wantOrderBy)
			}
		})
	}
}

// The three repo-direct routes have no stub seam, so only the rejection is
// asserted here: the handler must refuse a bad sort before touching the
// (nil) store. The default/whitelisted paths run through the same sortClause
// cases above and the repository tests.
func TestListSortParamRejectedBeforeStore(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name, path string
		register   func(*gin.Engine)
	}{
		{"invites", "/api/admin/invites", func(r *gin.Engine) { r.GET("/api/admin/invites", listInvites(&InvitesService{})) }},
		{"audit-logs", "/api/admin/audit-logs", func(r *gin.Engine) {
			r.GET("/api/admin/audit-logs", listAuditLogs(repo.NewAuditQueryRepository(nil)))
		}},
		{"requests", "/api/admin/requests", func(r *gin.Engine) {
			r.GET("/api/admin/requests", searchRequests(repo.NewRequestSearchRepository(nil)))
		}},
		{"alerts", "/api/admin/alerts", func(r *gin.Engine) {
			r.GET("/api/admin/alerts", listAlerts(repo.NewAlertRepository(nil)))
		}},
	} {
		for _, query := range []string{"?sort=id", "?sort=created_at&order=desc2"} {
			t.Run(tt.name+query, func(t *testing.T) {
				r := gin.New()
				tt.register(r)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.path+query, nil))

				var body struct {
					Code int `json:"code"`
				}
				if err := jsonUnmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if w.Code != http.StatusBadRequest || body.Code != apperr.CodeMissingParam {
					t.Fatalf("response = %d %s; want HTTP 400, code 40001", w.Code, w.Body.String())
				}
			})
		}
	}
}

// TestListAlertsFilterValidation pins the /alerts filter domain checks: only
// status open|resolved|all (default open) and level info|warning|critical
// pass, page_size stays under the 100 cap (design 5.0); anything else is
// 40001 before the (nil) repository runs. Accepted values are covered by the
// admin harness integration tests; q is free text and stays unvalidated by
// design (fuzzy search).
func TestListAlertsFilterValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name, query string
	}{
		{"bad status", "?status=paused"},
		{"bad level", "?level=fatal"},
		{"bad status and level", "?status=x&level=y"},
		{"page size over the cap", "?page_size=101"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := gin.New()
			r.GET("/api/admin/alerts", listAlerts(repo.NewAlertRepository(nil)))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/alerts"+tt.query, nil))

			var body struct {
				Code int `json:"code"`
			}
			if err := jsonUnmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusBadRequest || body.Code != apperr.CodeMissingParam {
				t.Fatalf("response = %d %s; want HTTP 400, code 40001", w.Code, w.Body.String())
			}
		})
	}
}
