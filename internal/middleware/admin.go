package middleware

import (
	"errors"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/repo"
)

// AdminOnly guards the /api/admin routes (design section 5.3: JWT +
// role=admin). It runs AFTER Authenticate — the claims are already verified,
// this only checks the role — and rejects everyone else with the shared
// 40301 envelope.
func AdminOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		claims, ok := Claims(c)
		if !ok {
			// Mounted without Authenticate: broken wiring, never a client
			// mistake — refuse rather than role-check a zero identity.
			httpx.Error(c, apperr.New(apperr.CodeUnauthorized).
				WithCause(errors.New("admin gate: no claims on an admin route")))
			c.Abort()
			return
		}
		if claims.Role != repo.RoleAdmin {
			httpx.Error(c, apperr.New(apperr.CodeNotAdmin).
				WithCause(errors.New("admin gate: role is not admin")))
			c.Abort()
			return
		}
		c.Next()
	}
}

// AdminID returns the authenticated admin's user id for audit rows; false
// when the request never passed Authenticate+AdminOnly.
func AdminID(c *gin.Context) (int64, bool) {
	claims, ok := Claims(c)
	if !ok {
		return 0, false
	}
	return claims.UID, true
}
