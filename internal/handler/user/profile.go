// Profile and password-change handlers of the user panel (design section 5.2:
// GET /api/user/profile, PUT /api/user/password). Both sit behind the
// authentication middleware; like keys.go they are thin adapters that never
// build JSON by hand.
package user

import (
	"context"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/repo"
)

// ProfileService loads the authenticated user's current record; *auth.Service
// is the production implementation.
type ProfileService interface {
	Profile(ctx context.Context, userID int64) (repo.User, error)
}

// ProfileEnricher loads optional indicators for the full profile endpoint only.
// Login and registration deliberately do not depend on this interface.
type ProfileEnricher interface {
	Enrich(ctx context.Context, userID int64, balance float64) contract.ProfileIndicators
}

// PasswordChanger verifies the old password, rotates the hash and revokes all
// sessions; *auth.Service is the production implementation.
type PasswordChanger interface {
	ChangePassword(ctx context.Context, userID int64, oldPassword, newPassword string) error
}

// Profile handles GET /api/user/profile: the caller's own account in the
// shared contract serializer (design 5.6: 登录/注册/资料同一序列化器). A user
// may only ever read themselves — the id comes from the verified claims, not
// from the request.
func Profile(svc ProfileService, enrichers ...ProfileEnricher) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		user, err := svc.Profile(c.Request.Context(), uid)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		profile := contract.UserProfileOf(user)
		if len(enrichers) > 0 && enrichers[0] != nil {
			indicators := enrichers[0].Enrich(c.Request.Context(), user.ID, user.Balance)
			profile.LowBalance = indicators.LowBalance
			profile.AvailableTokens = indicators.AvailableTokens
			profile.Frozen = indicators.Frozen
			profile.Arrears = indicators.Arrears
		}
		httpx.OK(c, profile)
	}
}

// changePasswordRequest is the PUT /api/user/password body: the old password
// proves identity, the new one replaces it. On success every session of the
// user is revoked — including the caller's own, which must log in again.
type changePasswordRequest struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

// ChangePassword handles PUT /api/user/password. The response carries no
// data: the token that performed the change is dead by the time the client
// reads the reply, so there is nothing to hand back but the envelope.
func ChangePassword(svc PasswordChanger) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		var req changePasswordRequest
		if err := httpx.DecodeJSON(c, &req); err != nil {
			httpx.Error(c, err)
			return
		}
		if err := svc.ChangePassword(c.Request.Context(), uid, req.OldPassword, req.NewPassword); err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, nil)
	}
}
