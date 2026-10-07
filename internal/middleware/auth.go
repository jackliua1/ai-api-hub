package middleware

import (
	"context"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/service/auth"
)

const (
	// ClaimsContextKey is the Gin context key Authenticate stores the
	// validated auth.Claims under; read it through Claims(c), not directly.
	ClaimsContextKey = "auth_claims"

	// HeaderAuthorization carries the "Bearer <token>" credential.
	HeaderAuthorization = "Authorization"

	// bearerScheme is matched case-insensitively (RFC 7235: the auth
	// scheme is case-insensitive).
	bearerScheme = "Bearer"
)

// TokenParser validates a bearer token; *auth.TokenService is the production
// implementation. The narrow interface keeps the middleware unit-testable
// and leaves room for a future key-based parser.
//
// The contract a parser must honour: every invalid token — forged, expired,
// tampered, claim-incomplete — is rejected with 40100, so handlers and this
// middleware can rely on one shared code for "not authenticated".
type TokenParser interface {
	Parse(token string) (auth.Claims, error)
}

// SessionChecker reports whether the session behind a jti is still live;
// *auth.RedisSessionStore is the production implementation.
type SessionChecker interface {
	Exists(ctx context.Context, jti string) (bool, error)
}

// Authenticate is the business authentication middleware of design section
// 3.5: it validates the JWT (HS256 signature, issuer, expiry, required
// uid/role/jti claims) and then re-checks session:{jti} in Redis. The second
// step is what makes 登出 (logout), 踢出 (kick) and 改密 (password change)
// take effect immediately — validating the signature alone would let every
// issued token live out its full 24 hours no matter what the user did
// afterwards (只签发不校验则踢出形同虚设). On success the claims are stored
// in the Gin context for handlers; tokens and sessions must not be nil.
//
// Install it after RequestID/Recovery on the protected routes only:
//
//	router.GET("/api/user/profile", middleware.Authenticate(tokens, sessions), handler)
//
// Rejection contract, all through the shared {code,message,data} envelope:
//   - missing/malformed Authorization header, invalid or expired token,
//     evicted session → 40100 (client re-authenticates);
//   - session store outage → 50000 with the generic message, because a
//     client cannot fix a server-side Redis failure by logging in again.
func Authenticate(tokens TokenParser, sessions SessionChecker) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, err := bearerToken(c.GetHeader(HeaderAuthorization))
		if err != nil {
			reject(c, apperr.New(apperr.CodeUnauthorized).WithCause(err))
			return
		}

		claims, err := tokens.Parse(raw)
		if err != nil {
			// Parse's contract is 40100 for every token failure; pass the
			// error through so the apperr code stays the single authority.
			reject(c, err)
			return
		}
		if claims.JTI == "" {
			// Defensive: a parser that yields no jti cannot be session-
			// checked, and trusting it would authenticate without Redis.
			reject(c, apperr.New(apperr.CodeUnauthorized).
				WithCause(errors.New("auth: parsed claims carry no jti")))
			return
		}

		live, err := sessions.Exists(c.Request.Context(), claims.JTI)
		if err != nil {
			reject(c, apperr.New(apperr.CodeInternal).WithCause(err))
			return
		}
		if !live {
			reject(c, apperr.New(apperr.CodeUnauthorized).
				WithCause(errors.New("auth: session was logged out, kicked or expired")))
			return
		}

		c.Set(ClaimsContextKey, claims)
		c.Next()
	}
}

// Claims returns the authenticated identity stored by Authenticate; the
// second result is false when the request did not pass the middleware, so
// handlers treat a missing claim as an internal wiring error, never as a
// zero-valued user.
func Claims(c *gin.Context) (auth.Claims, bool) {
	v, ok := c.Get(ClaimsContextKey)
	if !ok {
		return auth.Claims{}, false
	}
	claims, ok := v.(auth.Claims)
	return claims, ok
}

// UserID returns the uid claim of the current request — the shorthand every
// Task 7 handler uses to scope its work to the caller.
func UserID(c *gin.Context) (int64, bool) {
	claims, ok := Claims(c)
	if !ok {
		return 0, false
	}
	return claims.UID, true
}

// reject writes the shared error envelope and stops the chain, so no
// downstream handler ever sees an unauthenticated request (the 50000 case
// likewise must not run handlers that assume live dependencies).
func reject(c *gin.Context, err error) {
	httpx.Error(c, err)
	c.Abort()
}

// bearerToken extracts the credential of "Authorization: Bearer <token>",
// accepting the scheme case-insensitively. Anything else — a missing header,
// a different scheme, an empty token — is an authentication failure.
func bearerToken(header string) (string, error) {
	scheme, token, found := strings.Cut(strings.TrimSpace(header), " ")
	if !found || !strings.EqualFold(scheme, bearerScheme) {
		return "", errors.New("auth: Authorization header is not a bearer credential")
	}
	if token = strings.TrimSpace(token); token == "" {
		return "", errors.New("auth: bearer credential is empty")
	}
	return token, nil
}
