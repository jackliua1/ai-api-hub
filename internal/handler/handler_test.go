// End-to-end HTTP tests of plan Task 7: the full register → login → profile
// → key issue → logout flow runs against the real router wiring and the real
// auth/apikey services, with only the stores (PostgreSQL, Redis) replaced by
// in-memory fakes — so what is proven is the assembled product, not a stub
// of it.
package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/router"
	"ai-api-hub/internal/service/apikey"
	"ai-api-hub/internal/service/auth"
)

// --- fake stores -----------------------------------------------------------

// flowUsers is an in-memory auth.UserStore: the status/signup_source it
// stores are the service's decision, FindByUsername/FindByID read the same
// records, and UpdatePassword rotates the hash like the repository does.
type flowUsers struct {
	mu     sync.Mutex
	seq    int64
	byID   map[int64]repo.User
	byName map[string]repo.User
}

func newFlowUsers() *flowUsers {
	return &flowUsers{byID: map[int64]repo.User{}, byName: map[string]repo.User{}}
}

func (f *flowUsers) Register(_ context.Context, in repo.CreateUserInput) (repo.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.byName[in.Username]; exists {
		return repo.User{}, repo.ErrUsernameTaken
	}
	f.seq++
	u := repo.User{
		ID:           f.seq,
		Username:     in.Username,
		PasswordHash: in.PasswordHash,
		Role:         repo.RoleUser,
		Status:       in.Status,
		SignupSource: in.SignupSource,
		CreatedAt:    time.Now().UTC(),
	}
	f.byName[u.Username] = u
	f.byID[u.ID] = u
	return u, nil
}

func (f *flowUsers) FindByUsername(_ context.Context, username string) (repo.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byName[username]
	if !ok {
		return repo.User{}, repo.ErrNotFound
	}
	return u, nil
}

func (f *flowUsers) FindByID(_ context.Context, id int64) (repo.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byID[id]
	if !ok {
		return repo.User{}, repo.ErrNotFound
	}
	return u, nil
}

func (f *flowUsers) TouchLastLogin(_ context.Context, id int64) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byID[id]
	if !ok {
		return time.Time{}, repo.ErrNotFound
	}
	at := time.Now().UTC()
	u.LastLoginAt = &at
	f.byID[id] = u
	return at, nil
}

func (f *flowUsers) UpdatePassword(_ context.Context, id int64, passwordHash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byID[id]
	if !ok {
		return repo.ErrNotFound
	}
	u.PasswordHash = passwordHash
	f.byID[id] = u
	// The record lives in both indexes; the login path reads byName.
	if u2, ok := f.byName[u.Username]; ok {
		u2.PasswordHash = passwordHash
		f.byName[u.Username] = u2
	}
	return nil
}

// flowFailures is a counter-per-username FailureStore.
type flowFailures struct {
	mu     sync.Mutex
	counts map[string]int64
}

func newFlowFailures() *flowFailures { return &flowFailures{counts: map[string]int64{}} }

func (f *flowFailures) Status(_ context.Context, username string) (int64, time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[username], 0, nil
}

func (f *flowFailures) RecordFailure(_ context.Context, username string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts[username]++
	return f.counts[username], nil
}

func (f *flowFailures) Reset(_ context.Context, username string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.counts, username)
	return nil
}

// flowSessions is the Redis session store reduced to its contract: one live
// jti per entry, DeleteAll scoped to one uid.
type flowSessions struct {
	mu   sync.Mutex
	keys map[string]int64 // jti → uid
}

func newFlowSessions() *flowSessions { return &flowSessions{keys: map[string]int64{}} }

func (f *flowSessions) Create(_ context.Context, uid int64, jti string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys[jti] = uid
	return nil
}

func (f *flowSessions) Exists(_ context.Context, jti string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.keys[jti]
	return ok, nil
}

func (f *flowSessions) Delete(_ context.Context, jti string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.keys, jti)
	return nil
}

func (f *flowSessions) DeleteAll(_ context.Context, uid int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for jti, owner := range f.keys {
		if owner == uid {
			delete(f.keys, jti)
		}
	}
	return nil
}

// flowKeys mints one key row per Create; the flow only exercises issuance and
// listing, so the other operations report their not-found sentinel.
type flowKeys struct {
	mu  sync.Mutex
	seq int64
}

func newFlowKeys() *flowKeys { return &flowKeys{} }

func (f *flowKeys) Create(_ context.Context, in repo.CreateAPIKeyInput) (repo.APIKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	return repo.APIKey{
		ID:        f.seq,
		UserID:    in.UserID,
		Name:      in.Name,
		KeyPrefix: in.KeyPrefix,
		KeyHash:   in.KeyHash,
		Status:    repo.KeyStatusEnabled,
		CreatedAt: time.Now().UTC(),
	}, nil
}

func (f *flowKeys) List(context.Context, int64, int, int) ([]repo.APIKey, int, error) {
	return []repo.APIKey{}, 0, nil
}

func (f *flowKeys) FindByID(context.Context, int64, int64) (repo.APIKey, error) {
	return repo.APIKey{}, repo.ErrKeyNotFound
}

func (f *flowKeys) Update(context.Context, int64, int64, repo.UpdateAPIKeyInput) (repo.APIKey, error) {
	return repo.APIKey{}, repo.ErrKeyNotFound
}

func (f *flowKeys) Revoke(context.Context, int64, int64) (repo.APIKey, error) {
	return repo.APIKey{}, repo.ErrKeyNotFound
}

// --- harness ----------------------------------------------------------------

// newFlowEngine wires the production router on top of the real services and
// the fake stores above. The deterministic randomness pins the issued key's
// wire format.
func newFlowEngine(t *testing.T) (*gin.Engine, *flowSessions) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	sessions := newFlowSessions()
	tokens, err := auth.NewTokenService("flow-test-secret", sessions, time.Hour)
	if err != nil {
		t.Fatalf("token service: %v", err)
	}
	authSvc := auth.New(newFlowUsers(), newFlowFailures(), nil, &auth.Config{Sessions: tokens})
	keySvc := apikey.New(newFlowKeys(), &apikey.Config{Rand: strings.NewReader(strings.Repeat("\xa5", 32))})

	engine := router.New(router.Deps{
		Auth:     authSvc,
		Tokens:   tokens,
		Sessions: sessions,
		Keys:     keySvc,
	})
	return engine, sessions
}

type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func call(t *testing.T, engine *gin.Engine, method, path, body string, headers map[string]string) (*httptest.ResponseRecorder, envelope) {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	var env envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s %s: response is not a business envelope: %v (%s)", method, path, err, w.Body.String())
	}
	return w, env
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func dataObject(t *testing.T, env envelope) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(env.Data, &m); err != nil {
		t.Fatalf("data is not an object: %v (%s)", err, env.Data)
	}
	return m
}

// design56ProfileSet is the user-side profile field set of design 5.6,
// including the four profile-only derived indicators (explicit null in M1).
var design56ProfileSet = []string{
	"id", "username", "role", "status", "balance", "email",
	"last_login_at", "created_at",
	"low_balance", "available_tokens", "frozen", "arrears",
}

func assertFieldSet(t *testing.T, raw json.RawMessage, want []string, what string) {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	got := make([]string, 0, len(m))
	for k := range m {
		got = append(got, k)
	}
	sort.Strings(got)
	sortedWant := append([]string{}, want...)
	sort.Strings(sortedWant)
	if strings.Join(got, ",") != strings.Join(sortedWant, ",") {
		t.Errorf("%s fields = %v, want %v", what, got, sortedWant)
	}
}

// login authenticates an existing account and returns the fresh token.
func login(t *testing.T, engine *gin.Engine, username, password string) string {
	t.Helper()
	w, env := call(t, engine, http.MethodPost, "/api/auth/login",
		`{"username":"`+username+`","password":"`+password+`"}`, nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("login %s: status %d code %d body %s", username, w.Code, env.Code, w.Body.String())
	}
	var issued struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(env.Data, &issued); err != nil {
		t.Fatalf("login data: %v", err)
	}
	if issued.Token == "" {
		t.Fatalf("login %s returned no token", username)
	}
	return issued.Token
}

// registerAndLogin registers username/password with an invite (active
// account), then logs in, and returns the access token.
func registerAndLogin(t *testing.T, engine *gin.Engine, username, password string) string {
	t.Helper()
	w, env := call(t, engine, http.MethodPost, "/api/auth/register",
		`{"username":"`+username+`","password":"`+password+`","agreed":true,"invite_code":"WELCOME"}`, nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("register %s: status %d code %d body %s", username, w.Code, env.Code, w.Body.String())
	}
	return login(t, engine, username, password)
}

// --- the full flow of plan Task 7 --------------------------------------------

func TestFullRegisterLoginProfileKeyLogoutFlow(t *testing.T) {
	engine, sessions := newFlowEngine(t)

	// 1. Open registration without an invite: the account waits for review
	// and the response carries {user} without a token (design 5.2).
	w, env := call(t, engine, http.MethodPost, "/api/auth/register",
		`{"username":"pending-user","password":"pass-123456","agreed":true}`, nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("pending register: status %d code %d body %s", w.Code, env.Code, w.Body.String())
	}
	data := dataObject(t, env)
	if _, ok := data["token"]; ok {
		t.Error("pending registration must not return a token")
	}
	assertFieldSet(t, data["user"], design56ProfileSet, "register user")
	var user map[string]any
	if err := json.Unmarshal(data["user"], &user); err != nil {
		t.Fatalf("user: %v", err)
	}
	if user["status"] != repo.StatusPending || user["role"] != repo.RoleUser {
		t.Errorf("pending user = %v, want status pending + role user", user)
	}
	if user["balance"] != float64(0) {
		t.Errorf("initial balance = %v, want 0 (design 3.5)", user["balance"])
	}

	// The agreement checkbox is mandatory (design 5.2: agreed 必填).
	w, env = call(t, engine, http.MethodPost, "/api/auth/register",
		`{"username":"no-agreement","password":"pass-123456"}`, nil)
	if w.Code != http.StatusBadRequest || env.Code != 40001 {
		t.Errorf("register without agreement: status %d code %d, want 400/40001", w.Code, env.Code)
	}

	// 2. A pending account cannot log in (40302 账号未审核).
	w, env = call(t, engine, http.MethodPost, "/api/auth/login",
		`{"username":"pending-user","password":"pass-123456"}`, nil)
	if w.Code != http.StatusForbidden || env.Code != 40302 {
		t.Errorf("pending login: status %d code %d, want 403/40302", w.Code, env.Code)
	}

	// 3. An invite activates immediately and auto-logs in: {token, user}.
	w, env = call(t, engine, http.MethodPost, "/api/auth/register",
		`{"username":"active-user","password":"pass-123456","agreed":true,"invite_code":"WELCOME"}`, nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("active register: status %d code %d body %s", w.Code, env.Code, w.Body.String())
	}
	assertFieldSet(t, dataObject(t, env)["user"], design56ProfileSet, "active register user")
	var payload struct {
		Token string         `json:"token"`
		User  map[string]any `json:"user"`
	}
	if err := json.Unmarshal(env.Data, &payload); err != nil {
		t.Fatalf("active register data: %v", err)
	}
	if payload.Token == "" || payload.User["status"] != repo.StatusActive {
		t.Errorf("active registration: token=%q status=%v, want a token and status active",
			payload.Token, payload.User["status"])
	}

	// 4. Login returns {token, user} with the same serializer.
	w, env = call(t, engine, http.MethodPost, "/api/auth/login",
		`{"username":"active-user","password":"pass-123456"}`, nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("login: status %d code %d body %s", w.Code, env.Code, w.Body.String())
	}
	var loginPayload struct {
		Token string         `json:"token"`
		User  map[string]any `json:"user"`
	}
	if err := json.Unmarshal(env.Data, &loginPayload); err != nil {
		t.Fatalf("login data: %v", err)
	}
	if loginPayload.Token == "" {
		t.Error("login returned no token")
	}

	// 5. Profile: the same serializer output as login's `user`, and the
	// X-Request-Id of design 5.0 point 4 is echoed end to end.
	headers := bearer(loginPayload.Token)
	headers["X-Request-Id"] = "supplied-request-id"
	w, env = call(t, engine, http.MethodGet, "/api/user/profile", "", headers)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("profile: status %d code %d body %s", w.Code, env.Code, w.Body.String())
	}
	assertFieldSet(t, env.Data, design56ProfileSet, "profile")
	if got, want := w.Header().Get("X-Request-Id"), "supplied-request-id"; got != want {
		t.Errorf("X-Request-Id = %q, want the echoed %q", got, want)
	}

	w, _ = call(t, engine, http.MethodGet, "/api/user/profile", "", nil)
	if got := w.Header().Get("X-Request-Id"); !strings.HasPrefix(got, "req_") {
		t.Errorf("generated X-Request-Id = %q, want a req_ prefixed id", got)
	}

	// 6. Key issuance returns the plaintext exactly once; the list never
	// carries it (design 3.5/5.6).
	w, env = call(t, engine, http.MethodPost, "/api/user/keys", `{"name":"flow"}`, bearer(loginPayload.Token))
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("key issue: status %d code %d body %s", w.Code, env.Code, w.Body.String())
	}
	data = dataObject(t, env)
	plaintext := strings.Trim(string(data["key"]), `"`)
	if !strings.HasPrefix(plaintext, "sk-") || len(plaintext) != len("sk-")+48 {
		t.Errorf("issued key = %q, want sk- + 48 hex chars", plaintext)
	}
	if n := strings.Count(w.Body.String(), plaintext); n != 1 {
		t.Errorf("plaintext appears %d times in the issue response, want exactly 1", n)
	}
	w, env = call(t, engine, http.MethodGet, "/api/user/keys", "", bearer(loginPayload.Token))
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("key list: status %d code %d", w.Code, env.Code)
	}
	if strings.Contains(w.Body.String(), plaintext) || strings.Contains(w.Body.String(), "key_hash") {
		t.Error("key list leaks the plaintext or the hash")
	}

	// 7. Logout invalidates the session immediately: the next authenticated
	// request with the same token is 40100 (design 3.5).
	w, env = call(t, engine, http.MethodPost, "/api/auth/logout", "", bearer(loginPayload.Token))
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("logout: status %d code %d body %s", w.Code, env.Code, w.Body.String())
	}
	w, env = call(t, engine, http.MethodGet, "/api/user/profile", "", bearer(loginPayload.Token))
	if w.Code != http.StatusUnauthorized || env.Code != 40100 {
		t.Errorf("profile after logout: status %d code %d, want 401/40100", w.Code, env.Code)
	}

	// 8. Without any credential the protected route is 40100 and nothing else.
	w, env = call(t, engine, http.MethodGet, "/api/user/profile", "", nil)
	if w.Code != http.StatusUnauthorized || env.Code != 40100 {
		t.Errorf("profile without token: status %d code %d, want 401/40100", w.Code, env.Code)
	}
	if string(env.Data) != "null" {
		t.Errorf("error data = %s, want null", env.Data)
	}

	// The logout really removed the session from the store, not just the
	// token's usefulness: only active-user's auto-login token survives.
	if remaining := len(sessions.keys); remaining != 1 {
		t.Errorf("live sessions after logout = %d, want 1", remaining)
	}
}

func TestPasswordChangeKillsEverySession(t *testing.T) {
	engine, sessions := newFlowEngine(t)

	// Two sessions of one account, as if two devices were logged in: the
	// auto-login of the registration plus one explicit login.
	token := registerAndLogin(t, engine, "changer", "old-pass-123")
	secondToken := login(t, engine, "changer", "old-pass-123")

	// Wrong old password: 40100 旧密码错误, sessions stay alive.
	w, env := call(t, engine, http.MethodPut, "/api/user/password",
		`{"old_password":"wrong-pass","new_password":"new-pass-456"}`, bearer(token))
	if w.Code != http.StatusUnauthorized || env.Code != 40100 {
		t.Fatalf("change with wrong old password: status %d code %d, want 401/40100", w.Code, env.Code)
	}
	w, env = call(t, engine, http.MethodGet, "/api/user/profile", "", bearer(secondToken))
	if w.Code != http.StatusOK {
		t.Fatalf("profile after failed change: status %d, want still authenticated", w.Code)
	}

	// Correct change: 200, then every session of the user is dead.
	w, env = call(t, engine, http.MethodPut, "/api/user/password",
		`{"old_password":"old-pass-123","new_password":"new-pass-456"}`, bearer(token))
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("password change: status %d code %d body %s", w.Code, env.Code, w.Body.String())
	}
	for name, tk := range map[string]string{"own": token, "second device": secondToken} {
		w, env = call(t, engine, http.MethodGet, "/api/user/profile", "", bearer(tk))
		if w.Code != http.StatusUnauthorized || env.Code != 40100 {
			t.Errorf("%s session after change: status %d code %d, want 401/40100", name, w.Code, env.Code)
		}
	}

	// The old password no longer verifies; the new one logs in.
	w, env = call(t, engine, http.MethodPost, "/api/auth/login",
		`{"username":"changer","password":"old-pass-123"}`, nil)
	if w.Code != http.StatusUnauthorized || env.Code != 40100 {
		t.Errorf("login with old password: status %d code %d, want 401/40100", w.Code, env.Code)
	}
	w, env = call(t, engine, http.MethodPost, "/api/auth/login",
		`{"username":"changer","password":"new-pass-456"}`, nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("login with new password: status %d code %d", w.Code, env.Code)
	}
	if remaining := len(sessions.keys); remaining != 1 {
		t.Errorf("live sessions after password change = %d, want only the fresh login", remaining)
	}
}
