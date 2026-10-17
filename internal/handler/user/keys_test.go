package user_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/contract"
	handleruser "ai-api-hub/internal/handler/user"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/service/apikey"
	"ai-api-hub/internal/service/auth"
)

const (
	testUID = int64(7)

	// testPlaintext is what the stub hands Issue as the one-time credential;
	// no other response may ever contain it.
	testPlaintext = "sk-0123456789abcdef0123456789abcdef0123456789abcdef"
)

// --- stub service -------------------------------------------------------------

// stubKeys records every call so the tests can assert delegation (caller id,
// paging, parsed body) independently of the service, which has its own tests.
type stubKeys struct {
	mu sync.Mutex

	issueIn  apikey.IssueInput
	issueUID int64
	issueKey apikey.APIKey
	issueErr error
	issues   int

	listUID  int64
	listPage int
	listSize int
	listRes  contract.Page[apikey.APIKey]
	listErr  error
	lists    int

	updateUID int64
	updateID  int64
	updateIn  apikey.UpdateInput
	updateErr error
	updates   int

	revokeUID int64
	revokeID  int64
	revokeErr error
	revokes   int
}

func newStubKeys() *stubKeys {
	return &stubKeys{
		issueKey: apikey.APIKey{
			ID:        11,
			Name:      stringPtr("prod"),
			KeyPrefix: testPlaintext[:apikey.KeyDisplayPrefixLen],
			Status:    "enabled",
			CreatedAt: time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC),
		},
	}
}

func stringPtr(s string) *string { return &s }

func (s *stubKeys) Issue(_ context.Context, userID int64, in apikey.IssueInput) (apikey.APIKey, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issues++
	s.issueUID, s.issueIn = userID, in
	return s.issueKey, testPlaintext, s.issueErr
}

func (s *stubKeys) List(_ context.Context, userID int64, page, pageSize int) (contract.Page[apikey.APIKey], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lists++
	s.listUID, s.listPage, s.listSize = userID, page, pageSize
	return s.listRes, s.listErr
}

func (s *stubKeys) Update(_ context.Context, userID, keyID int64, in apikey.UpdateInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates++
	s.updateUID, s.updateID, s.updateIn = userID, keyID, in
	return s.updateErr
}

func (s *stubKeys) Revoke(_ context.Context, userID, keyID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revokes++
	s.revokeUID, s.revokeID = userID, keyID
	return s.revokeErr
}

// --- harness ------------------------------------------------------------------

type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// newRouter wires the four handlers exactly as plan Task 7 will: the claims
// middleware stands in for middleware.Authenticate, which owns 40100 before a
// request ever reaches these functions.
func newRouter(svc handleruser.KeyService, authenticated bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()

	claims := func(c *gin.Context) {
		c.Set(middleware.ClaimsContextKey, auth.Claims{UID: testUID, JTI: "test-jti"})
		c.Next()
	}

	if authenticated {
		r.GET("/api/user/keys", claims, handleruser.ListKeys(svc))
		r.POST("/api/user/keys", claims, handleruser.IssueKey(svc))
		r.PUT("/api/user/keys/:id", claims, handleruser.UpdateKey(svc))
		r.DELETE("/api/user/keys/:id", claims, handleruser.RevokeKey(svc))
	} else {
		r.GET("/api/user/keys", handleruser.ListKeys(svc))
		r.POST("/api/user/keys", handleruser.IssueKey(svc))
		r.PUT("/api/user/keys/:id", handleruser.UpdateKey(svc))
		r.DELETE("/api/user/keys/:id", handleruser.RevokeKey(svc))
	}
	return r
}

func do(t *testing.T, r *gin.Engine, method, path, body string) (*httptest.ResponseRecorder, envelope) {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var env envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s %s: response is not a business envelope: %v (%s)", method, path, err, w.Body.String())
	}
	return w, env
}

func assertCode(t *testing.T, w *httptest.ResponseRecorder, env envelope, wantStatus, wantCode int) {
	t.Helper()
	if w.Code != wantStatus {
		t.Errorf("http status = %d, want %d (body %s)", w.Code, wantStatus, w.Body.String())
	}
	if env.Code != wantCode {
		t.Errorf("business code = %d, want %d (body %s)", env.Code, wantCode, w.Body.String())
	}
	if env.Code == apperr.CodeOK && env.Message != "ok" {
		t.Errorf("message = %q, want ok", env.Message)
	}
}

func dataMap(t *testing.T, env envelope) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(env.Data, &m); err != nil {
		t.Fatalf("data is not an object: %v (%s)", err, env.Data)
	}
	return m
}

// design56KeySet is the shared API Key field set of design section 5.6.
var design56KeySet = []string{
	"id", "name", "key_prefix", "status", "rate_limit_rpm",
	"concurrency_limit", "daily_spend_limit", "allowed_models",
	"ip_whitelist", "expires_at", "last_used_at", "created_at",
}

// --- POST /api/user/keys --------------------------------------------------------

func TestIssueKeyReturnsPlaintextExactlyOnce(t *testing.T) {
	svc := newStubKeys()
	svc.listRes = contract.Page[apikey.APIKey]{Items: []apikey.APIKey{svc.issueKey}, Total: 1, Page: 1, PageSize: 20}
	r := newRouter(svc, true)

	w, env := do(t, r, http.MethodPost, "/api/user/keys", `{"name":"prod"}`)
	assertCode(t, w, env, http.StatusOK, apperr.CodeOK)

	if svc.issues != 1 || svc.issueUID != testUID {
		t.Errorf("stub saw issues=%d uid=%d, want 1/%d", svc.issues, svc.issueUID, testUID)
	}
	if svc.issueIn.Name == nil || *svc.issueIn.Name != "prod" {
		t.Errorf("decoded name = %v, want prod", svc.issueIn.Name)
	}

	data := dataMap(t, env)
	if string(data["key"]) != `"`+testPlaintext+`"` {
		t.Errorf("data.key = %s, want the one-time plaintext", data["key"])
	}
	// The view fields plus exactly one `key` field.
	want := append(append([]string{}, design56KeySet...), "key")
	got := make([]string, 0, len(data))
	for k := range data {
		got = append(got, k)
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("issue response fields = %v, want %v", got, want)
	}
	if n := strings.Count(w.Body.String(), testPlaintext); n != 1 {
		t.Errorf("plaintext appears %d times in the response, want exactly 1", n)
	}

	// Nothing else may repeat the credential.
	w2, env2 := do(t, r, http.MethodGet, "/api/user/keys", "")
	assertCode(t, w2, env2, http.StatusOK, apperr.CodeOK)
	if strings.Contains(w2.Body.String(), testPlaintext) {
		t.Error("list response contains the plaintext key")
	}
	if strings.Contains(w2.Body.String(), "key_hash") {
		t.Error("list response exposes key_hash")
	}
}

func TestIssueKeyRejectsMalformedBodies(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"empty body", ""},
		{"truncated json", `{"name":`},
		{"malformed json", `not json at all`},
		{"unknown field", `{"bogus":1}`},
		{"trailing document", `{"name":"a"}{"name":"b"}`},
		{"array body", `[]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newStubKeys()
			r := newRouter(svc, true)

			w, env := do(t, r, http.MethodPost, "/api/user/keys", tt.body)
			assertCode(t, w, env, http.StatusBadRequest, apperr.CodeMissingParam)
			if env.Data == nil || string(env.Data) != "null" {
				t.Errorf("data = %s, want null on an error", env.Data)
			}
			if svc.issues != 0 {
				t.Error("service called with a malformed body")
			}
		})
	}
}

func TestIssueKeyMapsServiceErrorsToTheEnvelope(t *testing.T) {
	svc := newStubKeys()
	svc.issueErr = apperr.New(apperr.CodeInternal).WithCause(errors.New("pg: detail that must not leak"))
	r := newRouter(svc, true)

	w, env := do(t, r, http.MethodPost, "/api/user/keys", `{}`)
	assertCode(t, w, env, http.StatusInternalServerError, apperr.CodeInternal)
	if env.Message != apperr.MessageInternal {
		t.Errorf("message = %q, want %q (driver detail is log-only)", env.Message, apperr.MessageInternal)
	}
	if strings.Contains(w.Body.String(), "must not leak") {
		t.Error("internal cause leaked into the response body")
	}
	if string(env.Data) != "null" {
		t.Errorf("data = %s, want null", env.Data)
	}
}

// --- GET /api/user/keys ---------------------------------------------------------

func TestListKeysEnvelopeAndDefaults(t *testing.T) {
	svc := newStubKeys()
	svc.listRes = contract.Page[apikey.APIKey]{
		Items:    []apikey.APIKey{svc.issueKey},
		Total:    1,
		Page:     1,
		PageSize: 20,
	}
	r := newRouter(svc, true)

	w, env := do(t, r, http.MethodGet, "/api/user/keys", "")
	assertCode(t, w, env, http.StatusOK, apperr.CodeOK)
	if svc.lists != 1 || svc.listUID != testUID {
		t.Errorf("stub saw lists=%d uid=%d, want 1/%d", svc.lists, svc.listUID, testUID)
	}
	if svc.listPage != 1 || svc.listSize != 20 {
		t.Errorf("default paging = page %d size %d, want 1/20 (design 5.0)", svc.listPage, svc.listSize)
	}

	data := dataMap(t, env)
	for _, field := range []string{"items", "total", "page", "page_size"} {
		if _, ok := data[field]; !ok {
			t.Errorf("data misses %q (pagination envelope of design 5.0)", field)
		}
	}

	// items[0] must serialize to exactly the design 5.6 field set.
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(data["items"], &items); err != nil {
		t.Fatalf("items: %v", err)
	}
	got := make([]string, 0, len(items[0]))
	for k := range items[0] {
		got = append(got, k)
	}
	sort.Strings(got)
	want := append([]string{}, design56KeySet...)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("item fields = %v, want %v", got, want)
	}
}

func TestListKeysPassesExplicitPaging(t *testing.T) {
	svc := newStubKeys()
	r := newRouter(svc, true)

	w, env := do(t, r, http.MethodGet, "/api/user/keys?page=3&page_size=50", "")
	assertCode(t, w, env, http.StatusOK, apperr.CodeOK)
	if svc.listPage != 3 || svc.listSize != 50 {
		t.Errorf("paging = %d/%d, want 3/50", svc.listPage, svc.listSize)
	}
}

func TestListKeysRejectsMalformedPaging(t *testing.T) {
	for _, path := range []string{
		"/api/user/keys?page=abc",
		"/api/user/keys?page_size=ten",
		"/api/user/keys?page=",
		"/api/user/keys?page_size=",
	} {
		svc := newStubKeys()
		r := newRouter(svc, true)

		w, env := do(t, r, http.MethodGet, path, "")
		assertCode(t, w, env, http.StatusBadRequest, apperr.CodeMissingParam)
		if svc.lists != 0 {
			t.Errorf("%s: service called although the query is malformed", path)
		}
	}
}

func TestListKeysMapsServiceErrors(t *testing.T) {
	svc := newStubKeys()
	svc.listErr = apperr.New(apperr.CodeKeyNotFound)
	r := newRouter(svc, true)

	w, env := do(t, r, http.MethodGet, "/api/user/keys", "")
	assertCode(t, w, env, http.StatusNotFound, apperr.CodeKeyNotFound)
	if env.Message != "API Key 不存在" {
		t.Errorf("message = %q, want the shared 40401 text", env.Message)
	}
}

// --- PUT /api/user/keys/:id -----------------------------------------------------

func TestUpdateKeyDecodesBodyAndDelegates(t *testing.T) {
	svc := newStubKeys()
	r := newRouter(svc, true)

	body := `{"status":"disabled","name":"renamed","concurrency_limit":5,` +
		`"daily_spend_limit":3.5,"allowed_models":["deepseek-chat"],"ip_whitelist":["10.0.0.0/8"]}`
	w, env := do(t, r, http.MethodPut, "/api/user/keys/42", body)
	assertCode(t, w, env, http.StatusOK, apperr.CodeOK)
	if string(env.Data) != "null" {
		t.Errorf("data = %s, want null (the service returns no credential on update)", env.Data)
	}
	if svc.updates != 1 || svc.updateUID != testUID || svc.updateID != 42 {
		t.Errorf("stub saw updates=%d uid=%d id=%d, want 1/%d/42", svc.updates, svc.updateUID, svc.updateID, testUID)
	}
	if svc.updateIn.Status == nil || *svc.updateIn.Status != "disabled" {
		t.Errorf("status = %v, want disabled", svc.updateIn.Status)
	}
	if svc.updateIn.Name == nil || *svc.updateIn.Name != "renamed" {
		t.Errorf("name = %v, want renamed", svc.updateIn.Name)
	}
	if svc.updateIn.ConcurrencyLimit == nil || *svc.updateIn.ConcurrencyLimit != 5 {
		t.Errorf("concurrency_limit = %v, want 5", svc.updateIn.ConcurrencyLimit)
	}
	if svc.updateIn.DailySpendLimit == nil || *svc.updateIn.DailySpendLimit != 3.5 {
		t.Errorf("daily_spend_limit = %v, want 3.5", svc.updateIn.DailySpendLimit)
	}
	if strings.Contains(w.Body.String(), testPlaintext) {
		t.Error("update response contains a plaintext key")
	}
}

func TestUpdateKeyRejectsBadRequests(t *testing.T) {
	tests := []struct {
		name string
		path string
		body string
	}{
		{"non-numeric id", "/api/user/keys/abc", `{"status":"enabled"}`},
		{"zero id", "/api/user/keys/0", `{"status":"enabled"}`},
		{"empty body", "/api/user/keys/42", ""},
		{"malformed body", "/api/user/keys/42", `{"status":`},
		{"unknown field", "/api/user/keys/42", `{"bogus":1}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newStubKeys()
			r := newRouter(svc, true)

			w, env := do(t, r, http.MethodPut, tt.path, tt.body)
			assertCode(t, w, env, http.StatusBadRequest, apperr.CodeMissingParam)
			if svc.updates != 0 {
				t.Error("service called with an invalid request")
			}
		})
	}
}

func TestUpdateKeyMapsServiceErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   int
		wantMsg    string
	}{
		{"missing key", apperr.New(apperr.CodeKeyNotFound), http.StatusNotFound, apperr.CodeKeyNotFound, "API Key 不存在"},
		{"revoked key", apperr.New(apperr.CodeConflict).WithMessage("API Key 已吊销，不可修改"),
			http.StatusConflict, apperr.CodeConflict, "API Key 已吊销，不可修改"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newStubKeys()
			svc.updateErr = tt.err
			r := newRouter(svc, true)

			w, env := do(t, r, http.MethodPut, "/api/user/keys/42", `{"status":"enabled"}`)
			assertCode(t, w, env, tt.wantStatus, tt.wantCode)
			if env.Message != tt.wantMsg {
				t.Errorf("message = %q, want %q", env.Message, tt.wantMsg)
			}
			if string(env.Data) != "null" {
				t.Errorf("data = %s, want null", env.Data)
			}
		})
	}
}

// --- DELETE /api/user/keys/:id ---------------------------------------------------

func TestRevokeKeyDelegatesAndSucceeds(t *testing.T) {
	svc := newStubKeys()
	r := newRouter(svc, true)

	w, env := do(t, r, http.MethodDelete, "/api/user/keys/42", "")
	assertCode(t, w, env, http.StatusOK, apperr.CodeOK)
	if svc.revokes != 1 || svc.revokeUID != testUID || svc.revokeID != 42 {
		t.Errorf("stub saw revokes=%d uid=%d id=%d, want 1/%d/42", svc.revokes, svc.revokeUID, svc.revokeID, testUID)
	}
	if string(env.Data) != "null" {
		t.Errorf("data = %s, want null (revocation returns no credential)", env.Data)
	}
	if strings.Contains(w.Body.String(), testPlaintext) {
		t.Error("revoke response contains a plaintext key")
	}
}

func TestRevokeKeyRejectsBadID(t *testing.T) {
	svc := newStubKeys()
	r := newRouter(svc, true)

	w, env := do(t, r, http.MethodDelete, "/api/user/keys/not-a-number", "")
	assertCode(t, w, env, http.StatusBadRequest, apperr.CodeMissingParam)
	if svc.revokes != 0 {
		t.Error("service called with a non-numeric key id")
	}
}

func TestRevokeKeyMapsMissingKey(t *testing.T) {
	svc := newStubKeys()
	svc.revokeErr = apperr.New(apperr.CodeKeyNotFound)
	r := newRouter(svc, true)

	w, env := do(t, r, http.MethodDelete, "/api/user/keys/404", "")
	assertCode(t, w, env, http.StatusNotFound, apperr.CodeKeyNotFound)
}

// --- unauthenticated access -------------------------------------------------------

// TestUnauthenticatedRequestsAreRejected documents the contract of Task 7:
// without middleware.Authenticate these handlers must never treat a request
// as a user (40100 through the shared envelope, service untouched).
func TestUnauthenticatedRequestsAreRejected(t *testing.T) {
	svc := newStubKeys()
	r := newRouter(svc, false)

	requests := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/user/keys", ""},
		{http.MethodPost, "/api/user/keys", `{}`},
		{http.MethodPut, "/api/user/keys/42", `{"status":"enabled"}`},
		{http.MethodDelete, "/api/user/keys/42", ""},
	}
	for _, req := range requests {
		w, env := do(t, r, req.method, req.path, req.body)
		assertCode(t, w, env, http.StatusUnauthorized, apperr.CodeUnauthorized)
		if string(env.Data) != "null" {
			t.Errorf("%s %s: data = %s, want null", req.method, req.path, env.Data)
		}
	}
	if svc.issues+svc.lists+svc.updates+svc.revokes != 0 {
		t.Errorf("service called without authentication: issues=%d lists=%d updates=%d revokes=%d",
			svc.issues, svc.lists, svc.updates, svc.revokes)
	}
}
