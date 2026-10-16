// Package handler holds the business-domain HTTP handlers of design sections
// 5.2 and 5.5 (this file: the authentication endpoints; package user: the
// user panel). Each constructor below returns a thin gin adapter: parse the
// request, call the service, and emit through internal/httpx — the single
// response exit. No handler builds JSON by hand or invents a status code.
//
// Route registration lives in internal/router (plan Task 7).
package handler

import (
	"context"
	"errors"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/auth"
)

// RegisterService creates accounts; *auth.Service is the production
// implementation. The narrow interface keeps the handler unit-testable.
type RegisterService interface {
	Register(ctx context.Context, in auth.RegisterInput) (auth.RegisterResult, error)
}

// LoginService verifies username/password credentials; *auth.Service is the
// production implementation.
type LoginService interface {
	VerifyPassword(ctx context.Context, username, password string) (repo.User, error)
}

// SessionIssuer mints a token and registers its session — the login path of
// auth.TokenService (Issue alone would produce a token the middleware
// rejects, because session:{jti} would not exist).
type SessionIssuer interface {
	Login(ctx context.Context, userID int64, role string) (token string, jti string, expiresAt time.Time, err error)
}

// SessionTerminator invalidates one session — the logout path of
// auth.TokenService.
type SessionTerminator interface {
	Logout(ctx context.Context, jti string) error
}

// sessionPayload is the response of POST /api/auth/login and of an active
// POST /api/auth/register: {token, user} with `user` serialized by the shared
// contract serializer (design 5.6: 登录/注册的 user = profile 同一序列化器).
// A pending registration omits the token entirely (design 5.2: pending →
// {user}，不发 token)，which omitempty achieves structurally.
type sessionPayload struct {
	Token string               `json:"token,omitempty"`
	User  contract.UserProfile `json:"user"`
}

// registerRequest is the POST /api/auth/register body (design 5.2:
// {username,password,invite_code?,agreed}). agreed is mandatory — the service
// rejects a missing agreement with 40001 (未勾选不得注册).
type registerRequest struct {
	Username      string `json:"username"`
	Password      string `json:"password"`
	InviteCode    string `json:"invite_code"`
	Agreed        bool   `json:"agreed"`
	AgreedVersion string `json:"agreed_version"`
}

// loginRequest is the POST /api/auth/login body.
type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Register handles POST /api/auth/register. The account status is the
// service's decision (invite → active, open mode without invite → pending);
// an active account is logged in immediately by minting a session, a pending
// one only returns the user and waits for admin review.
func Register(accounts RegisterService, sessions SessionIssuer) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req registerRequest
		if err := httpx.DecodeJSON(c, &req); err != nil {
			httpx.Error(c, err)
			return
		}
		result, err := accounts.Register(c.Request.Context(), auth.RegisterInput{
			Username:      req.Username,
			Password:      req.Password,
			InviteCode:    req.InviteCode,
			Agreed:        req.Agreed,
			AgreedVersion: req.AgreedVersion,
		})
		if err != nil {
			httpx.Error(c, err)
			return
		}

		payload := sessionPayload{User: contract.UserProfileOf(result.User)}
		if !result.IsPending() {
			token, _, _, err := sessions.Login(c.Request.Context(), result.User.ID, result.User.Role)
			if err != nil {
				// The account exists; a failed auto-login surfaces as 50000
				// and the client falls back to POST /api/auth/login.
				httpx.Error(c, err)
				return
			}
			payload.Token = token
		}
		httpx.OK(c, payload)
	}
}

// Login handles POST /api/auth/login: verify the credential, mint a session,
// return {token, user}. A pending account is 40302 and a disabled one 40300
// — the service never hands those callers a user record.
func Login(accounts LoginService, sessions SessionIssuer) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req loginRequest
		if err := httpx.DecodeJSON(c, &req); err != nil {
			httpx.Error(c, err)
			return
		}
		user, err := accounts.VerifyPassword(c.Request.Context(), req.Username, req.Password)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		token, _, _, err := sessions.Login(c.Request.Context(), user.ID, user.Role)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, sessionPayload{Token: token, User: contract.UserProfileOf(user)})
	}
}

// Logout handles POST /api/auth/logout (design 5.2: 使当前会话失效). It sits
// behind the authentication middleware because the jti to delete comes from
// the parsed claims; missing claims here mean a wiring mistake, reported as
// 40100 rather than a silent no-op. Logout itself is idempotent.
func Logout(sessions SessionTerminator) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims, ok := middleware.Claims(c)
		if !ok {
			httpx.Error(c, apperr.New(apperr.CodeUnauthorized).
				WithCause(errors.New("handler: logout without authenticated claims")))
			return
		}
		if err := sessions.Logout(c.Request.Context(), claims.JTI); err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, nil)
	}
}
