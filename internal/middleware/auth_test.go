package middleware_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/service/auth"
)

// mwTestSecret signs the tokens the middleware tests validate; the token
// service is built without a session store because the middleware under test
// talks to the fake store directly (plan Task 5: fake session store).
const mwTestSecret = "middleware-test-secret-0123456789"

// fakeSessions is the fake session store of the middleware tests: it answers
// Exists for the jtis explicitly registered through allow, and can fail as a
// whole to prove storage outages surface as 50000, not as a silent 401.
type fakeSessions struct {
	mu   sync.Mutex
	live map[string]bool
	err  error
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{live: map[string]bool{}}
}

func (f *fakeSessions) Exists(_ context.Context, jti string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, f.err
	}
	return f.live[jti], nil
}

func (f *fakeSessions) allow(jti string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.live[jti] = true
}

// revoke simulates logout/kick removing the session behind jti.
func (f *fakeSessions) revoke(jti string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.live, jti)
}

// --- helpers ---------------------------------------------------------------

func newTokens(t *testing.T) *auth.TokenService {
	t.Helper()
	tokens, err := auth.NewTokenService(mwTestSecret, nil, 0)
	if err != nil {
		t.Fatalf("NewTokenService: %v", err)
	}
	return tokens
}

// issueToken mints a token and registers its jti with the fake store, i.e.
// exactly what Login does for a real store.
func issueToken(t *testing.T, tokens *auth.TokenService, sessions *fakeSessions, uid int64, role string) string {
	t.Helper()
	token, jti, _, err := tokens.Issue(uid, role)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	sessions.allow(jti)
	return token
}

// rawClaims returns a claim set an attacker can fully control; tests sign it
// with the right or wrong key to isolate signature/expiry checks from the
// session check.
func rawClaims(jti string) *auth.Claims {
	now := time.Now().UTC()
	return &auth.Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    auth.DefaultIssuer,
			IssuedAt:  jwt.NewNumericDate(now.Add(-time.Minute)),
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
		},
		UID:  7,
		Role: "user",
		JTI:  jti,
	}
}

// handlerProbe records whether the protected handler ran and with what claims.
type handlerProbe struct {
	calls  int
	claims auth.Claims
	ok     bool
}

func protectedRouter(tokens *auth.TokenService, sessions middleware.SessionChecker) (*gin.Engine, *handlerProbe) {
	probe := &handlerProbe{}
	r := gin.New()
	r.GET("/me", middleware.Authenticate(tokens, sessions), func(c *gin.Context) {
		probe.calls++
		probe.claims, probe.ok = middleware.Claims(c)
		c.JSON(http.StatusOK, gin.H{"uid": probe.claims.UID, "role": probe.claims.Role})
	})
	return r, probe
}

func authedRequest(r *gin.Engine, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	if authorization != "" {
		req.Header.Set(middleware.HeaderAuthorization, authorization)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// decodeEnvelope parses the shared {code,message,data} contract (design
// section 5.0); the envelope type itself lives in recovery_test.go.
func decodeEnvelope(t *testing.T, w *httptest.ResponseRecorder) envelope {
	t.Helper()
	var e envelope
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("decode envelope %q: %v", w.Body.String(), err)
	}
	return e
}

// wantUnauthorized asserts the full 40100 contract: status, envelope, and
// that the protected handler never ran.
func wantUnauthorized(t *testing.T, w *httptest.ResponseRecorder, probe *handlerProbe) {
	t.Helper()
	if w.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401 (body %s)", w.Code, w.Body.String())
	}
	e := decodeEnvelope(t, w)
	if e.Code != apperr.CodeUnauthorized {
		t.Errorf("code = %d, want %d", e.Code, apperr.CodeUnauthorized)
	}
	if want := apperr.New(apperr.CodeUnauthorized).Message; e.Message != want {
		t.Errorf("message = %q, want %q", e.Message, want)
	}
	if string(e.Data) != "null" {
		t.Errorf("data = %s, want null", e.Data)
	}
	if probe.calls != 0 {
		t.Errorf("protected handler ran %d time(s) despite rejection", probe.calls)
	}
}

// --- acceptance ------------------------------------------------------------

func TestAuthenticateAcceptsValidSession(t *testing.T) {
	tokens := newTokens(t)
	sessions := newFakeSessions()
	token := issueToken(t, tokens, sessions, 7, "admin")
	r, probe := protectedRouter(tokens, sessions)

	w := authedRequest(r, "Bearer "+token)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	if probe.calls != 1 {
		t.Errorf("protected handler calls = %d, want 1", probe.calls)
	}
	if !probe.ok {
		t.Fatal("claims were not stored in the Gin context")
	}
	if probe.claims.UID != 7 || probe.claims.Role != "admin" {
		t.Errorf("claims = {uid:%d role:%q}, want {7 admin}", probe.claims.UID, probe.claims.Role)
	}
}

func TestAuthenticateAcceptsCaseInsensitiveScheme(t *testing.T) {
	// RFC 7235: the auth scheme is case-insensitive, so "bearer" is valid.
	tokens := newTokens(t)
	sessions := newFakeSessions()
	token := issueToken(t, tokens, sessions, 7, "user")
	r, probe := protectedRouter(tokens, sessions)

	w := authedRequest(r, "bearer "+token)
	if w.Code != http.StatusOK {
		t.Errorf("status = %d for lowercase scheme, want 200 (body %s)", w.Code, w.Body.String())
	}
	if probe.calls != 1 {
		t.Errorf("protected handler calls = %d, want 1", probe.calls)
	}
}

// --- header rejection ------------------------------------------------------

func TestAuthenticateRejectsMissingOrMalformedHeader(t *testing.T) {
	tokens := newTokens(t)
	sessions := newFakeSessions()
	// A valid token exists so every rejection below can only come from the
	// header handling itself.
	token := issueToken(t, tokens, sessions, 7, "user")
	r, probe := protectedRouter(tokens, sessions)

	tests := []struct {
		name   string
		header string
	}{
		{"missing header", ""},
		{"scheme only", "Bearer"},
		{"empty bearer token", "Bearer "},
		{"wrong scheme", "Basic dXNlcjpwYXNz"},
		{"raw token without scheme", token},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := authedRequest(r, tt.header)
			wantUnauthorized(t, w, probe)
		})
	}
}

// --- token rejection: signature, expiry, session ---------------------------

func TestAuthenticateRejectsForgedAndExpiredTokens(t *testing.T) {
	tests := []struct {
		name  string
		token func(t *testing.T) string
	}{
		// The forged token's jti IS registered in the store, so only the
		// signature check can reject it — a missing session must not be the
		// hidden reason for the 401.
		{"forged signature", func(t *testing.T) string {
			return signToken(t, jwt.SigningMethodHS256, []byte("attacker-secret"), rawClaims("forged-jti"))
		}},
		{"expired", func(t *testing.T) string {
			c := rawClaims("expired-jti")
			c.IssuedAt = jwt.NewNumericDate(time.Now().UTC().Add(-2 * time.Hour))
			c.ExpiresAt = jwt.NewNumericDate(time.Now().UTC().Add(-time.Minute))
			return signToken(t, jwt.SigningMethodHS256, []byte(mwTestSecret), c)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokens := newTokens(t)
			sessions := newFakeSessions()
			sessions.allow("forged-jti")
			sessions.allow("expired-jti")
			r, probe := protectedRouter(tokens, sessions)

			w := authedRequest(r, "Bearer "+tt.token(t))
			wantUnauthorized(t, w, probe)
		})
	}
}

// TestAuthenticateRejectsEvictedSession covers the two invalidation paths of
// design section 3.5: a session kicked/revoked before this request, and one
// logged out between issuance and reuse. The signature stays valid in both
// cases — only the Redis check stops the request.
func TestAuthenticateRejectsEvictedSession(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(t *testing.T, tokens *auth.TokenService, sessions *fakeSessions) string
	}{
		{"session never registered", func(t *testing.T, tokens *auth.TokenService, _ *fakeSessions) string {
			token, _, _, err := tokens.Issue(7, "user")
			if err != nil {
				t.Fatalf("Issue: %v", err)
			}
			return token
		}},
		{"session logged out", func(t *testing.T, tokens *auth.TokenService, sessions *fakeSessions) string {
			token, jti, _, err := tokens.Issue(7, "user")
			if err != nil {
				t.Fatalf("Issue: %v", err)
			}
			sessions.allow(jti)
			sessions.revoke(jti) // Logout/Kick removed it
			return token
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokens := newTokens(t)
			sessions := newFakeSessions()
			token := tt.prepare(t, tokens, sessions)
			r, probe := protectedRouter(tokens, sessions)

			w := authedRequest(r, "Bearer "+token)
			wantUnauthorized(t, w, probe)
		})
	}
}

// TestAuthenticateMapsSessionStoreErrorToInternal proves a Redis outage is a
// 50000 with the generic message (细节仅进日志) rather than a 40100 that would
// send every client into a pointless re-login loop.
func TestAuthenticateMapsSessionStoreErrorToInternal(t *testing.T) {
	tokens := newTokens(t)
	sessions := newFakeSessions()
	token := issueToken(t, tokens, sessions, 7, "user")
	sessions.err = errors.New("redis down")
	r, probe := protectedRouter(tokens, sessions)

	w := authedRequest(r, "Bearer "+token)
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
	}
	e := decodeEnvelope(t, w)
	if e.Code != apperr.CodeInternal {
		t.Errorf("code = %d, want %d", e.Code, apperr.CodeInternal)
	}
	if e.Message != apperr.MessageInternal {
		t.Errorf("message = %q, want %q (store detail leaked to the client)", e.Message, apperr.MessageInternal)
	}
	if probe.calls != 0 {
		t.Errorf("protected handler ran %d time(s) despite the failure", probe.calls)
	}
}

// TestClaimsAbsentWithoutAuthenticate documents the accessor contract used by
// Task 7 handlers: claims only exist behind the middleware.
func TestClaimsAbsentWithoutAuthenticate(t *testing.T) {
	r := gin.New()
	var (
		claims auth.Claims
		ok     bool
	)
	r.GET("/open", func(c *gin.Context) {
		claims, ok = middleware.Claims(c)
		c.Status(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/open", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if ok {
		t.Errorf("Claims reported success without Authenticate: %+v", claims)
	}
}

// signToken signs claims with an arbitrary key so the tests can forge tokens.
func signToken(t *testing.T, alg jwt.SigningMethod, key any, claims *auth.Claims) string {
	t.Helper()
	signed, err := jwt.NewWithClaims(alg, claims).SignedString(key)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return signed
}
