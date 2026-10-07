package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/apperr"
)

// This file implements the JWT session layer of plan Task 5 (design section
// 3.5): HS256 access tokens with a 24-hour lifetime, plus their Redis-backed
// sessions. Signing alone would make logout, kick and password change
// meaningless — a token stays valid until it expires — so every request also
// verifies session:{jti} exists, and those three flows simply delete Redis
// keys to take effect immediately.
const (
	// DefaultTokenTTL is the access-token lifetime of design sections 3.5
	// and 7 (HS256, 24h); NewTokenService selects it for ttl <= 0.
	DefaultTokenTTL = 24 * time.Hour

	// DefaultIssuer is the "iss" claim of every token this service signs.
	// Parse rejects a token minted for anyone else even under the same
	// secret, so a leaked signing context cannot widen its scope.
	DefaultIssuer = "ai-api-hub"

	// sessionKeyPrefix namespaces one session: session:{jti} stores the uid
	// with the token's TTL, so expiry cleans sessions up without a sweeper
	// and the stored uid lets a single jti reach its membership set.
	sessionKeyPrefix = "session:"

	// sessionsKeyPrefix namespaces the kick index: sessions:{uid} is the set
	// of jtis design section 3.5 walks on 踢出 (kick) and 改密 (password
	// change). It is intentionally distinct from login_fail:{username}.
	sessionsKeyPrefix = "sessions:"

	// jtiBytes is the entropy of one session id: 16 bytes → 32 hex chars.
	jtiBytes = 16
)

// Claims is the access-token payload (design section 3.5: {uid, role}).
// RegisteredClaims supplies the standard iss/iat/exp claims that
// TokenService.Parse validates through the jwt parser options; uid, role and
// jti are checked explicitly afterwards, so a token missing any of the three
// is rejected with 40100 instead of reaching a handler with a zero identity.
type Claims struct {
	jwt.RegisteredClaims
	UID  int64  `json:"uid"`
	Role string `json:"role"`
	JTI  string `json:"jti"`
}

// SessionStore is the online-session storage of design section 3.5. The
// concrete implementation is RedisSessionStore; unit tests substitute a fake.
// Methods return plain errors — the caller (TokenService) decides which
// apperr code they become, mirroring how FailureStore errors are handled.
type SessionStore interface {
	// Create registers jti under uid with the given TTL.
	Create(ctx context.Context, uid int64, jti string, ttl time.Duration) error
	// Exists reports whether the session behind jti is still live.
	Exists(ctx context.Context, jti string) (bool, error)
	// Delete removes one session; it is idempotent.
	Delete(ctx context.Context, jti string) error
	// DeleteAll removes every session of uid (kick / password change).
	DeleteAll(ctx context.Context, uid int64) error
}

// TokenService issues and validates access tokens and owns their session
// lifecycle: Login registers the jti in Redis, Logout deletes one session,
// RevokeAllSessions walks sessions:{uid}.
type TokenService struct {
	secret   []byte
	ttl      time.Duration
	issuer   string
	sessions SessionStore
}

// NewTokenService builds the service. secret must not be blank — anyone who
// knows it can mint tokens for any uid (production supplies the random
// JWT_SECRET of design section 2.1). ttl <= 0 selects DefaultTokenTTL (24h).
// sessions may be nil for issue/parse-only wiring; Login, Logout and
// RevokeAllSessions then fail closed with 50000 instead of pretending the
// session was recorded.
func NewTokenService(secret string, sessions SessionStore, ttl time.Duration) (*TokenService, error) {
	if strings.TrimSpace(secret) == "" {
		return nil, errors.New("auth: JWT secret must not be empty")
	}
	if ttl <= 0 {
		ttl = DefaultTokenTTL
	}
	return &TokenService{
		secret:   []byte(secret),
		ttl:      ttl,
		issuer:   DefaultIssuer,
		sessions: sessions,
	}, nil
}

// Issue mints a signed HS256 token for userID with a fresh random jti and
// returns it together with the jti and the exact expiry time (now + ttl).
//
// Issue does not touch the session store — callers that need a requestable
// session use Login. An invalid subject (uid <= 0, empty role) cannot come
// from the database, so it is a server bug and fails as 50000, never as a
// client-visible 4xx.
func (s *TokenService) Issue(userID int64, role string) (string, string, time.Time, error) {
	if userID <= 0 || role == "" {
		return "", "", time.Time{}, apperr.New(apperr.CodeInternal).
			WithCause(fmt.Errorf("auth: refuse to issue a token for uid=%d role=%q", userID, role))
	}
	jti, err := newJTI()
	if err != nil {
		return "", "", time.Time{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	now := time.Now().UTC()
	expiresAt := now.Add(s.ttl)
	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    s.issuer,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
		},
		UID:  userID,
		Role: role,
		JTI:  jti,
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.secret)
	if err != nil {
		return "", "", time.Time{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return signed, jti, expiresAt, nil
}

// Parse validates raw end to end: the HS256 signature, the expected issuer,
// a mandatory expiry, and finally the required uid/role/jti claims. Every
// rejection — forged, expired, tampered, claim-incomplete, malformed — is
// 40100 so the middleware and handlers share one code; the underlying jwt
// detail stays in the log-only cause.
func (s *TokenService) Parse(raw string) (Claims, error) {
	if strings.TrimSpace(raw) == "" {
		return Claims{}, apperr.New(apperr.CodeUnauthorized).
			WithCause(errors.New("auth: empty bearer token"))
	}

	claims := &Claims{}
	parsed, err := jwt.ParseWithClaims(raw, claims, s.keyFunc,
		// HS256 only: closes the alg-confusion family (none, HS512-downgrade
		// claims, and RSA-signed tokens replayed under an HMAC key).
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(s.issuer),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return Claims{}, apperr.New(apperr.CodeUnauthorized).WithCause(err)
	}
	if parsed == nil || !parsed.Valid {
		return Claims{}, apperr.New(apperr.CodeUnauthorized).
			WithCause(errors.New("auth: token passed validation without being marked valid"))
	}
	if claims.UID <= 0 || claims.Role == "" || claims.JTI == "" {
		return Claims{}, apperr.New(apperr.CodeUnauthorized).
			WithCause(fmt.Errorf("auth: token missing required claims (uid=%d role=%q jti=%q)",
				claims.UID, claims.Role, claims.JTI))
	}
	return *claims, nil
}

// keyFunc returns the HMAC secret and refuses any non-HMAC algorithm — a
// second line of defense next to WithValidMethods.
func (s *TokenService) keyFunc(token *jwt.Token) (any, error) {
	if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
		return nil, fmt.Errorf("auth: unexpected signing method %q", token.Header["alg"])
	}
	return s.secret, nil
}

// Login is the 登录 path: it issues a token and registers its jti under
// session:{jti} (plus the sessions:{uid} membership) so the middleware has
// something to verify and the invalidation paths have something to delete. A
// token that was signed but never registered is rejected on its first use.
func (s *TokenService) Login(ctx context.Context, userID int64, role string) (string, string, time.Time, error) {
	if err := s.requireSessions("login"); err != nil {
		return "", "", time.Time{}, err
	}
	token, jti, expiresAt, err := s.Issue(userID, role)
	if err != nil {
		return "", "", time.Time{}, err
	}
	if err := s.sessions.Create(ctx, userID, jti, s.ttl); err != nil {
		return "", "", time.Time{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return token, jti, expiresAt, nil
}

// Logout is the 登出 path: it deletes session:{jti} and the jti's membership
// in sessions:{uid}. It is idempotent — logging out a session that already
// expired or was kicked is not an error — but an empty jti is a server bug
// (a handler always carries parsed claims after Authenticate) and fails as
// 50000.
func (s *TokenService) Logout(ctx context.Context, jti string) error {
	if err := s.requireSessions("logout"); err != nil {
		return err
	}
	if jti == "" {
		return apperr.New(apperr.CodeInternal).
			WithCause(errors.New("auth: logout called without a jti"))
	}
	if err := s.sessions.Delete(ctx, jti); err != nil {
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return nil
}

// RevokeAllSessions walks sessions:{uid} and deletes every session of the
// user (design section 3.5: 踢出 = 遍历 sessions:{uid} 逐个 DEL). It is the
// shared invalidation path of the admin kick (踢出) and of a password change
// (改密), which must invalidate all sessions — including the device that
// changed the password — so every request must authenticate again.
func (s *TokenService) RevokeAllSessions(ctx context.Context, userID int64) error {
	if err := s.requireSessions("revoke all sessions"); err != nil {
		return err
	}
	if userID <= 0 {
		return apperr.New(apperr.CodeInternal).
			WithCause(fmt.Errorf("auth: revoke sessions for invalid uid %d", userID))
	}
	if err := s.sessions.DeleteAll(ctx, userID); err != nil {
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return nil
}

// requireSessions fails closed when the service was built without a store:
// pretending a session was created or deleted would silently disable every
// invalidation path.
func (s *TokenService) requireSessions(op string) error {
	if s.sessions == nil {
		return apperr.New(apperr.CodeInternal).
			WithCause(fmt.Errorf("auth: %s needs a session store", op))
	}
	return nil
}

// newJTI mints 32 hex characters (128 bits of crypto/rand entropy), the
// session id every authenticated request is re-checked against.
func newJTI() (string, error) {
	var b [jtiBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("auth: generate jti: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// RedisSessionStore is the production SessionStore (design section 3.5):
// session:{jti} holds the uid with the token TTL, sessions:{uid} is the set
// of live jtis the kick path walks.
type RedisSessionStore struct {
	rdb *redis.Client
}

// NewRedisSessionStore wraps a Redis client; rdb must not be nil.
func NewRedisSessionStore(rdb *redis.Client) *RedisSessionStore {
	return &RedisSessionStore{rdb: rdb}
}

// Create registers a session in one MULTI/EXEC: the key stores the uid so a
// later Delete can reach its membership set, and the set's TTL is refreshed
// to ttl on every login. That refresh keeps two invariants with a constant
// token TTL: the set always expires at or after every member it lists (a
// member logged in at T dies at T+ttl ≤ now+ttl = the set's expiry), so a
// kick can never miss a live session; and the set dies with its last
// session, so stale jtis cannot accumulate for users who never return.
func (s *RedisSessionStore) Create(ctx context.Context, uid int64, jti string, ttl time.Duration) error {
	if uid <= 0 || jti == "" || ttl <= 0 {
		// ttl <= 0 would become a key without expiry — a session that no
		// logout of time can ever clean up.
		return fmt.Errorf("auth: invalid session create (uid=%d jti=%q ttl=%v)", uid, jti, ttl)
	}
	pipe := s.rdb.TxPipeline()
	pipe.Set(ctx, sessionKey(jti), uid, ttl)
	pipe.SAdd(ctx, sessionsKey(uid), jti)
	pipe.Expire(ctx, sessionsKey(uid), ttl)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("auth: create session: %w", err)
	}
	return nil
}

// Exists reports whether session:{jti} is still present — the check every
// authenticated request runs after the signature validates, and the reason
// logout/kick take effect immediately instead of at token expiry.
func (s *RedisSessionStore) Exists(ctx context.Context, jti string) (bool, error) {
	if jti == "" {
		return false, errors.New("auth: empty jti")
	}
	n, err := s.rdb.Exists(ctx, sessionKey(jti)).Result()
	if err != nil {
		return false, fmt.Errorf("auth: check session: %w", err)
	}
	return n > 0, nil
}

// Delete removes session:{jti} and its membership in sessions:{uid}. The key
// stores the uid precisely so one jti is enough to find the set without
// scanning. It is idempotent: an already-expired or never-created session
// is a no-op, not an error.
func (s *RedisSessionStore) Delete(ctx context.Context, jti string) error {
	if jti == "" {
		return errors.New("auth: empty jti")
	}
	uid, err := s.rdb.Get(ctx, sessionKey(jti)).Int64()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("auth: read session owner: %w", err)
	}
	pipe := s.rdb.TxPipeline()
	pipe.Del(ctx, sessionKey(jti))
	pipe.SRem(ctx, sessionsKey(uid), jti)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("auth: delete session: %w", err)
	}
	return nil
}

// revokeAllScript walks sessions:{uid}, deletes every session key, then the
// set itself — as one atomic step. The Lua matters: a login interleaved
// between the membership read and the deletes would keep its session key but
// lose its set entry, and the kick could then never reach that device again.
// The key prefix arrives in ARGV because the jti members are only known at
// runtime; the compose stack runs a single Redis instance, so deriving keys
// inside the script is safe (a clustered Redis would need them in KEYS).
var revokeAllScript = redis.NewScript(`
local jtis = redis.call('SMEMBERS', KEYS[1])
local removed = 0
for i = 1, #jtis do
	removed = removed + redis.call('DEL', ARGV[1] .. jtis[i])
end
redis.call('DEL', KEYS[1])
return removed
`)

// DeleteAll revokes every session of uid — the kick (踢出) and password
// change (改密) path. A uid without sessions is a no-op, so kicking a user
// who is not logged in succeeds.
func (s *RedisSessionStore) DeleteAll(ctx context.Context, uid int64) error {
	if uid <= 0 {
		return fmt.Errorf("auth: invalid uid %d", uid)
	}
	if _, err := revokeAllScript.Run(ctx, s.rdb,
		[]string{sessionsKey(uid)}, sessionKeyPrefix).Result(); err != nil {
		return fmt.Errorf("auth: revoke all sessions: %w", err)
	}
	return nil
}

// sessionKey builds the design-mandated key session:{jti}.
func sessionKey(jti string) string {
	return sessionKeyPrefix + jti
}

// sessionsKey builds the design-mandated key sessions:{uid}.
func sessionsKey(uid int64) string {
	return sessionsKeyPrefix + strconv.FormatInt(uid, 10)
}
