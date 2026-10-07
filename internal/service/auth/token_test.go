package auth_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/service/auth"
)

// testSecret is the HS256 key the token unit tests sign with.
const testSecret = "unit-test-secret-0123456789abcdef"

// fakeSessions is an in-memory auth.SessionStore mirroring the Redis
// semantics the design mandates (section 3.5): Create registers a jti under
// its uid, Delete is idempotent, DeleteAll removes every session of one uid
// only. Errors can be injected per method to prove the service maps storage
// failures onto 50000 instead of leaking them or passing them off as a
// successful login.
type fakeSessions struct {
	mu    sync.Mutex
	byJTI map[string]int64
	byUID map[int64]map[string]struct{}

	lastTTL time.Duration

	createErr    error
	existsErr    error
	deleteErr    error
	deleteAllErr error
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{
		byJTI: map[string]int64{},
		byUID: map[int64]map[string]struct{}{},
	}
}

func (f *fakeSessions) Create(_ context.Context, uid int64, jti string, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return f.createErr
	}
	if uid <= 0 || jti == "" || ttl <= 0 {
		return fmt.Errorf("invalid session create (uid=%d jti=%q ttl=%v)", uid, jti, ttl)
	}
	f.byJTI[jti] = uid
	if f.byUID[uid] == nil {
		f.byUID[uid] = map[string]struct{}{}
	}
	f.byUID[uid][jti] = struct{}{}
	f.lastTTL = ttl
	return nil
}

func (f *fakeSessions) Exists(_ context.Context, jti string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.existsErr != nil {
		return false, f.existsErr
	}
	_, ok := f.byJTI[jti]
	return ok, nil
}

func (f *fakeSessions) Delete(_ context.Context, jti string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	uid, ok := f.byJTI[jti]
	if !ok {
		return nil
	}
	delete(f.byJTI, jti)
	delete(f.byUID[uid], jti)
	return nil
}

func (f *fakeSessions) DeleteAll(_ context.Context, uid int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteAllErr != nil {
		return f.deleteAllErr
	}
	for jti := range f.byUID[uid] {
		delete(f.byJTI, jti)
	}
	delete(f.byUID, uid)
	return nil
}

// alive reports whether jti is still registered (test helper).
func (f *fakeSessions) alive(jti string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.byJTI[jti]
	return ok
}

// count reports how many sessions uid has (test helper).
func (f *fakeSessions) count(uid int64) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.byUID[uid])
}

// --- helpers ---------------------------------------------------------------

func newTokenService(t *testing.T, sessions auth.SessionStore) *auth.TokenService {
	t.Helper()
	svc, err := auth.NewTokenService(testSecret, sessions, 0)
	if err != nil {
		t.Fatalf("NewTokenService: %v", err)
	}
	return svc
}

// rawClaims returns a well-formed claim set; negative tests mutate it to
// forge specific invalid tokens that still carry a valid signature.
func rawClaims() *auth.Claims {
	now := time.Now().UTC()
	return &auth.Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    auth.DefaultIssuer,
			IssuedAt:  jwt.NewNumericDate(now.Add(-time.Hour)),
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
		},
		UID:  7,
		Role: "user",
		JTI:  "raw-jti-1",
	}
}

// signRaw signs claims with an arbitrary key and algorithm so tests can
// produce expired, tampered, or claim-incomplete tokens.
func signRaw(t *testing.T, alg jwt.SigningMethod, key any, claims *auth.Claims) string {
	t.Helper()
	signed, err := jwt.NewWithClaims(alg, claims).SignedString(key)
	if err != nil {
		t.Fatalf("sign raw token: %v", err)
	}
	return signed
}

// --- construction and issuance ---------------------------------------------

func TestNewTokenServiceRequiresSecret(t *testing.T) {
	if _, err := auth.NewTokenService("  ", newFakeSessions(), 0); err == nil {
		t.Error("NewTokenService with a blank secret = nil error, want an error (anyone could mint tokens)")
	}
}

func TestIssueRoundTripsThroughParse(t *testing.T) {
	svc := newTokenService(t, newFakeSessions())

	token, jti, expiresAt, err := svc.Issue(7, "admin")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if token == "" || jti == "" {
		t.Fatalf("Issue = (token %q, jti %q, %v, %v), want non-empty token and jti", token, jti, expiresAt, err)
	}

	// The contract of design sections 3.5/7: HS256, 24h lifetime.
	parsed, _, err := jwt.NewParser().ParseUnverified(token, &auth.Claims{})
	if err != nil {
		t.Fatalf("ParseUnverified: %v", err)
	}
	if got := parsed.Method.Alg(); got != "HS256" {
		t.Errorf("signing alg = %q, want HS256", got)
	}
	if auth.DefaultTokenTTL != 24*time.Hour {
		t.Errorf("DefaultTokenTTL = %v, want 24h", auth.DefaultTokenTTL)
	}
	if d := time.Until(expiresAt); d < 24*time.Hour-time.Second || d > 24*time.Hour+time.Second {
		t.Errorf("expiresAt is %v from now, want ~24h", d)
	}

	claims, err := svc.Parse(token)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if claims.UID != 7 || claims.Role != "admin" || claims.JTI != jti {
		t.Errorf("claims = {uid:%d role:%q jti:%q}, want {7 admin %q}",
			claims.UID, claims.Role, claims.JTI, jti)
	}
	if claims.Issuer != auth.DefaultIssuer {
		t.Errorf("issuer = %q, want %q", claims.Issuer, auth.DefaultIssuer)
	}
	if claims.ExpiresAt == nil || claims.IssuedAt == nil {
		t.Fatal("parsed claims lost exp/iat")
	}
	if got := claims.ExpiresAt.Time.Sub(claims.IssuedAt.Time); got != 24*time.Hour {
		t.Errorf("exp - iat = %v, want exactly 24h", got)
	}
}

func TestIssueGeneratesUniqueJTI(t *testing.T) {
	svc := newTokenService(t, newFakeSessions())

	_, jti1, _, err := svc.Issue(7, "user")
	if err != nil {
		t.Fatalf("Issue #1: %v", err)
	}
	_, jti2, _, err := svc.Issue(7, "user")
	if err != nil {
		t.Fatalf("Issue #2: %v", err)
	}
	if jti1 == jti2 {
		t.Errorf("two issues produced the same jti %q (crypto/rand failure?)", jti1)
	}
}

func TestIssueRejectsInvalidSubject(t *testing.T) {
	svc := newTokenService(t, newFakeSessions())

	tests := []struct {
		name string
		uid  int64
		role string
	}{
		{"zero uid", 0, "user"},
		{"negative uid", -3, "user"},
		{"missing role", 7, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, jti, expiresAt, err := svc.Issue(tt.uid, tt.role)
			// Not client input: an invalid subject here is a server bug, so
			// it collapses into the generic 50000 instead of a client error.
			wantCode(t, err, apperr.CodeInternal)
			if token != "" || jti != "" || !expiresAt.IsZero() {
				t.Errorf("Issue still returned a token (%q, %q, %v) despite the error", token, jti, expiresAt)
			}
		})
	}
}

// --- parsing: every rejection path lands on 40100 ---------------------------

func TestParseRejectsInvalidTokens(t *testing.T) {
	svc := newTokenService(t, newFakeSessions())

	tests := []struct {
		name  string
		token func(t *testing.T) string
	}{
		{"expired", func(t *testing.T) string {
			c := rawClaims()
			c.IssuedAt = jwt.NewNumericDate(time.Now().UTC().Add(-2 * time.Hour))
			c.ExpiresAt = jwt.NewNumericDate(time.Now().UTC().Add(-time.Minute))
			return signRaw(t, jwt.SigningMethodHS256, []byte(testSecret), c)
		}},
		{"wrong secret", func(t *testing.T) string {
			return signRaw(t, jwt.SigningMethodHS256, []byte("attacker-secret"), rawClaims())
		}},
		{"wrong issuer", func(t *testing.T) string {
			c := rawClaims()
			c.Issuer = "someone-else"
			return signRaw(t, jwt.SigningMethodHS256, []byte(testSecret), c)
		}},
		{"missing jti", func(t *testing.T) string {
			c := rawClaims()
			c.JTI = ""
			return signRaw(t, jwt.SigningMethodHS256, []byte(testSecret), c)
		}},
		{"missing uid", func(t *testing.T) string {
			c := rawClaims()
			c.UID = 0
			return signRaw(t, jwt.SigningMethodHS256, []byte(testSecret), c)
		}},
		{"missing role", func(t *testing.T) string {
			c := rawClaims()
			c.Role = ""
			return signRaw(t, jwt.SigningMethodHS256, []byte(testSecret), c)
		}},
		{"missing expiry", func(t *testing.T) string {
			c := rawClaims()
			c.ExpiresAt = nil
			return signRaw(t, jwt.SigningMethodHS256, []byte(testSecret), c)
		}},
		{"non-HS256 algorithm", func(t *testing.T) string {
			return signRaw(t, jwt.SigningMethodHS512, []byte(testSecret), rawClaims())
		}},
		{"none algorithm", func(t *testing.T) string {
			return signRaw(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, rawClaims())
		}},
		{"garbage token", func(*testing.T) string { return "not-a-jwt" }},
		{"empty token", func(*testing.T) string { return "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := svc.Parse(tt.token(t))
			wantCode(t, err, apperr.CodeUnauthorized)
			if got := apperr.From(err).HTTPStatus; got != 401 {
				t.Errorf("HTTP status = %d, want 401", got)
			}
		})
	}
}

// --- session lifecycle: login / logout / kick / password change -------------

func TestLoginRegistersSession(t *testing.T) {
	sessions := newFakeSessions()
	svc := newTokenService(t, sessions)
	ctx := context.Background()

	token, jti, _, err := svc.Login(ctx, 7, "admin")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if !sessions.alive(jti) {
		t.Error("Login did not register session:{jti} (logout/kick would be a no-op)")
	}
	if got := sessions.count(7); got != 1 {
		t.Errorf("sessions:{uid} membership = %d, want 1", got)
	}
	if sessions.lastTTL != auth.DefaultTokenTTL {
		t.Errorf("session TTL = %v, want the token TTL %v", sessions.lastTTL, auth.DefaultTokenTTL)
	}
	// The token must parse so the middleware can reach the session check.
	if _, err := svc.Parse(token); err != nil {
		t.Errorf("issued token does not parse: %v", err)
	}
}

func TestLogoutInvalidatesSession(t *testing.T) {
	sessions := newFakeSessions()
	svc := newTokenService(t, sessions)
	ctx := context.Background()

	token, jti, _, err := svc.Login(ctx, 7, "user")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}

	if err := svc.Logout(ctx, jti); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if sessions.alive(jti) {
		t.Error("session survives logout; every subsequent request would still pass the middleware")
	}
	// The JWT stays signature-valid on purpose: the Redis session, not token
	// expiry, is what makes logout take effect immediately (design 3.5).
	if _, err := svc.Parse(token); err != nil {
		t.Errorf("token should still parse after logout: %v", err)
	}

	// Logout is idempotent: an already-gone or never-issued jti is not an error.
	if err := svc.Logout(ctx, jti); err != nil {
		t.Errorf("second Logout = %v, want nil", err)
	}
	if err := svc.Logout(ctx, "never-issued"); err != nil {
		t.Errorf("Logout of unknown jti = %v, want nil", err)
	}
}

func TestLogoutRejectsEmptySessionID(t *testing.T) {
	svc := newTokenService(t, newFakeSessions())
	// A handler always carries claims after Authenticate, so an empty jti is
	// a server bug (50000), not something the client can trigger.
	if err := svc.Logout(context.Background(), ""); !apperr.HasCode(err, apperr.CodeInternal) {
		t.Errorf("Logout(\"\") = %v, want 50000", err)
	}
}

func TestRevokeAllSessionsKicksEverySessionOfUser(t *testing.T) {
	sessions := newFakeSessions()
	svc := newTokenService(t, sessions)
	ctx := context.Background()

	_, deviceA, _, err := svc.Login(ctx, 7, "user")
	if err != nil {
		t.Fatalf("Login device A: %v", err)
	}
	_, deviceB, _, err := svc.Login(ctx, 7, "user")
	if err != nil {
		t.Fatalf("Login device B: %v", err)
	}
	_, otherUser, _, err := svc.Login(ctx, 8, "user")
	if err != nil {
		t.Fatalf("Login other user: %v", err)
	}

	if err := svc.RevokeAllSessions(ctx, 7); err != nil {
		t.Fatalf("RevokeAllSessions: %v", err)
	}
	if sessions.alive(deviceA) || sessions.alive(deviceB) {
		t.Error("kick left sessions of the target user alive")
	}
	if !sessions.alive(otherUser) {
		t.Error("kick removed a session of a different user")
	}
}

// TestPasswordChangeRevokesCurrentSession pins the 改密 invalidation path:
// every session of the user dies, including the device that changed the
// password, so the next request must authenticate again.
func TestPasswordChangeRevokesCurrentSession(t *testing.T) {
	sessions := newFakeSessions()
	svc := newTokenService(t, sessions)
	ctx := context.Background()

	_, current, _, err := svc.Login(ctx, 7, "user")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}

	if err := svc.RevokeAllSessions(ctx, 7); err != nil {
		t.Fatalf("RevokeAllSessions after password change: %v", err)
	}
	if sessions.alive(current) {
		t.Error("password change left the current session alive")
	}
	if got := sessions.count(7); got != 0 {
		t.Errorf("sessions remaining after password change = %d, want 0", got)
	}
}

// --- storage failures collapse into 50000 ----------------------------------

func TestSessionStoreFailuresAreInternal(t *testing.T) {
	ctx := context.Background()

	t.Run("create", func(t *testing.T) {
		sessions := newFakeSessions()
		sessions.createErr = errors.New("redis down")
		svc := newTokenService(t, sessions)

		_, _, _, err := svc.Login(ctx, 7, "user")
		wantCode(t, err, apperr.CodeInternal)
		if got := apperr.From(err).Message; got != apperr.MessageInternal {
			t.Errorf("message = %q, want the generic %q (details stay log-only)", got, apperr.MessageInternal)
		}
	})

	t.Run("delete", func(t *testing.T) {
		sessions := newFakeSessions()
		sessions.deleteErr = errors.New("redis down")
		svc := newTokenService(t, sessions)

		if err := svc.Logout(ctx, "some-jti"); !apperr.HasCode(err, apperr.CodeInternal) {
			t.Errorf("Logout = %v, want 50000", err)
		}
	})

	t.Run("delete all", func(t *testing.T) {
		sessions := newFakeSessions()
		sessions.deleteAllErr = errors.New("redis down")
		svc := newTokenService(t, sessions)

		if err := svc.RevokeAllSessions(ctx, 7); !apperr.HasCode(err, apperr.CodeInternal) {
			t.Errorf("RevokeAllSessions = %v, want 50000", err)
		}
	})
}

func TestSessionOperationsWithoutStoreAreInternal(t *testing.T) {
	ctx := context.Background()
	svc := newTokenService(t, nil)

	if _, _, _, err := svc.Login(ctx, 7, "user"); !apperr.HasCode(err, apperr.CodeInternal) {
		t.Errorf("Login without a session store = %v, want 50000", err)
	}
	if err := svc.Logout(ctx, "some-jti"); !apperr.HasCode(err, apperr.CodeInternal) {
		t.Errorf("Logout without a session store = %v, want 50000", err)
	}
	if err := svc.RevokeAllSessions(ctx, 7); !apperr.HasCode(err, apperr.CodeInternal) {
		t.Errorf("RevokeAllSessions without a session store = %v, want 50000", err)
	}
}

func TestRevokeAllSessionsRejectsInvalidUID(t *testing.T) {
	svc := newTokenService(t, newFakeSessions())
	for _, uid := range []int64{0, -1} {
		if err := svc.RevokeAllSessions(context.Background(), uid); !apperr.HasCode(err, apperr.CodeInternal) {
			t.Errorf("RevokeAllSessions(%d) = %v, want 50000", uid, err)
		}
	}
}

// TestRedisSessionStoreLifecycle pins the production key layout of design
// section 3.5 against a real Redis: session:{jti} holds the uid with the
// token TTL, sessions:{uid} is the membership set the kick path walks, and
// deleting one session never disturbs another user's set.
func TestRedisSessionStoreLifecycle(t *testing.T) {
	client := testRedis(t)
	store := auth.NewRedisSessionStore(client)
	ctx := context.Background()

	uid := time.Now().UnixNano()
	otherUID := uid + 1
	jti := fmt.Sprintf("jti-%d", uid)
	jti2 := fmt.Sprintf("jti-2-%d", uid)
	otherJTI := fmt.Sprintf("jti-%d", otherUID)
	setKey := fmt.Sprintf("sessions:%d", uid)
	t.Cleanup(func() {
		_ = store.DeleteAll(context.Background(), uid)
		_ = store.DeleteAll(context.Background(), otherUID)
	})

	const ttl = time.Hour
	if err := store.Create(ctx, uid, jti, ttl); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if n, err := client.Exists(ctx, "session:"+jti).Result(); err != nil || n != 1 {
		t.Errorf("session:{jti} key exists = (%d, %v), want (1, nil)", n, err)
	}
	if ok, err := client.SIsMember(ctx, setKey, jti).Result(); err != nil || !ok {
		t.Errorf("jti in sessions:{uid} = (%v, %v), want (true, nil)", ok, err)
	}
	if got, err := client.TTL(ctx, "session:"+jti).Result(); err != nil || got <= 0 || got > ttl {
		t.Errorf("session TTL = (%v, %v), want (0, %v]", got, err, ttl)
	}
	if ok, err := store.Exists(ctx, jti); err != nil || !ok {
		t.Errorf("Exists = (%v, %v), want (true, nil)", ok, err)
	}

	// A second device plus an unrelated user, then delete only the first jti.
	if err := store.Create(ctx, uid, jti2, ttl); err != nil {
		t.Fatalf("Create second device: %v", err)
	}
	if err := store.Create(ctx, otherUID, otherJTI, ttl); err != nil {
		t.Fatalf("Create other user: %v", err)
	}
	if err := store.Delete(ctx, jti); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if ok, _ := store.Exists(ctx, jti); ok {
		t.Error("deleted session still exists")
	}
	if ok, _ := client.SIsMember(ctx, setKey, jti).Result(); ok {
		t.Error("deleted jti still in sessions:{uid}")
	}
	if err := store.Delete(ctx, "never-created"); err != nil {
		t.Errorf("Delete of unknown jti = %v, want idempotent nil", err)
	}

	// Kick: every session of uid disappears, the other user's survives.
	if err := store.DeleteAll(ctx, uid); err != nil {
		t.Fatalf("DeleteAll: %v", err)
	}
	if ok, _ := store.Exists(ctx, jti2); ok {
		t.Error("kick left a session of the target user alive")
	}
	if ok, _ := store.Exists(ctx, otherJTI); !ok {
		t.Error("kick removed a session of a different user")
	}
	if n, _ := client.Exists(ctx, setKey).Result(); n != 0 {
		t.Error("sessions:{uid} survived the kick")
	}

	// A non-positive TTL must never create a session that cannot expire.
	if err := store.Create(ctx, uid, "zero-ttl", 0); err == nil {
		t.Error("Create with ttl=0 = nil error, want a rejection")
	}
}
