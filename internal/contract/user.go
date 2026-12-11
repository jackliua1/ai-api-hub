// Package contract holds the shared response DTOs of design section 5.6: the
// same entity serializes through the same struct and function on the user and
// admin sides, so a field can never drift in name, unit or time format
// between the two ends. 管理端字段集 = 用户端同名超集：new fields are added to
// the design table first, then here.
package contract

import (
	"time"

	"ai-api-hub/internal/repo"
)

// UserProfile is the user entity of design section 5.6. It is the single
// serializer for the three places a client sees an account on the user side:
// GET /api/user/profile and the `user` field of login and of an active
// registration (design 5.6: 登录/注册的 user = profile 同一序列化器).
//
// Shared field set (user side ⊂ admin side, same names and values):
// id, username, role, status, balance, email, last_login_at, created_at.
// role is included on both ends so the frontend can route /console or /admin.
type UserProfile struct {
	ID          int64      `json:"id"`
	Username    string     `json:"username"`
	Role        string     `json:"role"`
	Status      string     `json:"status"`
	Balance     float64    `json:"balance"`
	Email       *string    `json:"email"`
	LastLoginAt *time.Time `json:"last_login_at"`
	CreatedAt   time.Time  `json:"created_at"`

	// Profile-only derived indicators (design 5.6 标注「仅 profile 与登录
	// user」): low_balance, available_tokens, frozen, arrears. They are
	// nullable until their M2 sources exist — the settings table (low
	// balance threshold), the billing engine (available token quota,
	// arrears interception) and Redis (the in-flight frozen amount) — and
	// serialize as explicit null in M1. They must never appear in the
	// admin list DTO, which is why they live here and not in a shared
	// "user core" struct.
	LowBalance      *bool    `json:"low_balance"`
	AvailableTokens *float64 `json:"available_tokens"`
	Frozen          *float64 `json:"frozen"`
	Arrears         *bool    `json:"arrears"`
}

// ProfileIndicators are optional values enriched only by GET /api/user/profile.
// Login and registration keep using UserProfileOf without statistics or cache reads.
type ProfileIndicators struct {
	LowBalance      *bool
	AvailableTokens *float64
	Frozen          *float64
	Arrears         *bool
}

// UserProfileOf projects one stored user onto the wire contract. Deliberately
// absent: password_hash, invited_by, signup_source, agreed_at/…_version,
// remark and updated_at — those are admin-side or internal-only fields of
// design section 5.6 (signup_source/remark/…) or secrets (password_hash),
// and must not leak into any user-side response.
func UserProfileOf(u repo.User) UserProfile {
	return UserProfile{
		ID:          u.ID,
		Username:    u.Username,
		Role:        u.Role,
		Status:      u.Status,
		Balance:     u.Balance,
		Email:       u.Email,
		LastLoginAt: u.LastLoginAt,
		CreatedAt:   u.CreatedAt,
	}
}
