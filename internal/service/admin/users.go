// users.go: the admin user management of design section 5.3 — 代开户 (with
// an atomic initial-balance adjust), 改余额, 审核/启停, 踢出, 重置密码 and the
// 代签 Key delegation. Every balance move is a ledger-backed transaction;
// every mutation writes an audit row.
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/passhash"
	"ai-api-hub/internal/repo"
)

// SessionRevoker invalidates every session of one user (kick / password
// reset / disable); *auth.TokenService implements it.
type SessionRevoker interface {
	RevokeAllSessions(ctx context.Context, userID int64) error
}

// Users is the admin user-management service.
type Users struct {
	repo     *repo.UserAdminRepository
	users    *repo.UserRepository
	pool     *pgxpool.Pool
	audit    AuditWriter
	sessions SessionRevoker
}

// AuditWriter is the shared audit trail; *repo.AuditRepository.
type AuditWriter interface {
	Write(ctx context.Context, in repo.AuditInput) error
}

// NewUsers wires the service.
func NewUsers(pool *pgxpool.Pool, audit AuditWriter, sessions SessionRevoker) *Users {
	return &Users{
		repo:     repo.NewUserAdminRepository(pool),
		users:    repo.NewUserRepository(pool),
		pool:     pool,
		audit:    audit,
		sessions: sessions,
	}
}

// CreateUserInput is the 代开户 body (design 5.3): an active user with an
// optional initial balance that lands as an adjust ledger row.
type CreateUserInput struct {
	Username string
	Password string
	Remark   *string
	Balance  float64
}

// Create opens an account on the user's behalf (design 3.5: 默认 active,
// source=admin). The balance>0 path writes `代开户初始额度` in the same
// transaction as the insert.
func (s *Users) Create(ctx context.Context, adminID int64, in CreateUserInput) (contract.AdminUser, error) {
	username := strings.TrimSpace(in.Username)
	if username == "" || len(username) > repo.UsernameColumnLimit {
		return contract.AdminUser{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：username").WithCause(fmt.Errorf("username %q", in.Username))
	}
	if in.Password == "" {
		return contract.AdminUser{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：password").WithCause(errors.New("password is required"))
	}
	if in.Balance < 0 {
		return contract.AdminUser{}, apperr.New(apperr.CodeInvalidAmount).
			WithMessage("初始余额不能为负").WithCause(fmt.Errorf("balance %v", in.Balance))
	}
	hash, err := passhash.Hash(in.Password)
	if err != nil {
		return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	created, err := s.repo.CreateByAdminTx(ctx, tx, username, hash, in.Remark, in.Balance)
	if errors.Is(err, repo.ErrUsernameTaken) {
		return contract.AdminUser{}, apperr.New(apperr.CodeConflict).
			WithMessage("用户名已存在").WithCause(err)
	}
	if err != nil {
		return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if in.Balance > 0 {
		if err := s.repo.AdjustLedgerTx(ctx, tx, created.ID, in.Balance, in.Balance, "代开户初始额度"); err != nil {
			return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	s.trail(ctx, adminID, "user.create", created.ID, map[string]any{
		"username": username, "initial_balance": in.Balance,
	})
	detail, err := s.repo.GetDetail(ctx, created.ID)
	if err != nil {
		return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return adminUserView(detail), nil
}

// AdjustBalance moves a user's balance by a signed delta with a mandatory
// reason (design 5.3: 改余额 body balance_delta + 必填 remark → adjust 流水).
func (s *Users) AdjustBalance(ctx context.Context, adminID, userID int64, delta float64, remark string) (contract.AdminUser, error) {
	if remark == "" {
		return contract.AdminUser{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：remark").WithCause(errors.New("adjust remark is required"))
	}
	if delta == 0 {
		return contract.AdminUser{}, apperr.New(apperr.CodeInvalidAmount).
			WithMessage("调整额度不能为 0").WithCause(errors.New("zero delta"))
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	balanceAfter, err := s.repo.AdjustBalanceTx(ctx, tx, userID, delta)
	switch {
	case errors.Is(err, repo.ErrNotFound):
		return contract.AdminUser{}, apperr.New(apperr.CodeNotFound).WithCause(err)
	case errors.Is(err, repo.ErrBalanceInsufficient):
		// The non-negative guard caught an over-draw → 40200.
		return contract.AdminUser{}, apperr.New(apperr.CodeInsufficientBalance).
			WithCause(fmt.Errorf("adjust %d by %v would go negative", userID, delta))
	case err != nil:
		return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if err := s.repo.AdjustLedgerTx(ctx, tx, userID, delta, balanceAfter, remark); err != nil {
		return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	s.trail(ctx, adminID, "balance.adjust", userID, map[string]any{"delta": delta, "remark": remark})
	detail, err := s.repo.GetDetail(ctx, userID)
	if err != nil {
		return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return adminUserView(detail), nil
}

// SetStatus 审核 (pending→active) or 启停; disabling also kicks every live
// session so a banned account cannot keep calling (design 3.5 踢出).
func (s *Users) SetStatus(ctx context.Context, adminID, userID int64, status string) error {
	switch status {
	case repo.StatusActive, repo.StatusPending, repo.StatusDisabled:
	default:
		return apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：status").WithCause(fmt.Errorf("status %q", status))
	}
	if err := s.repo.SetStatus(ctx, userID, status); err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return apperr.New(apperr.CodeNotFound).WithCause(err)
		}
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if status == repo.StatusDisabled && s.sessions != nil {
		if err := s.sessions.RevokeAllSessions(ctx, userID); err != nil {
			return apperr.New(apperr.CodeInternal).WithCause(err)
		}
	}
	s.trail(ctx, adminID, "user.status", userID, map[string]any{"status": status})
	return nil
}

// SetRemark updates the admin-only remark column.
func (s *Users) SetRemark(ctx context.Context, adminID, userID int64, remark *string) error {
	if err := s.repo.SetRemark(ctx, userID, remark); err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return apperr.New(apperr.CodeNotFound).WithCause(err)
		}
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	s.trail(ctx, adminID, "user.remark", userID, nil)
	return nil
}

// Kick revokes every live session of the user (design 3.5: 踢出 = 遍历
// sessions:{uid} 逐个 DEL).
func (s *Users) Kick(ctx context.Context, adminID, userID int64) error {
	if s.sessions == nil {
		return apperr.New(apperr.CodeInternal).WithCause(errors.New("admin: kick needs a session revoker"))
	}
	if err := s.sessions.RevokeAllSessions(ctx, userID); err != nil {
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	s.trail(ctx, adminID, "user.kick", userID, nil)
	return nil
}

// ResetPassword sets a new password and invalidates every session — the user
// must log in again everywhere (design 5.3).
func (s *Users) ResetPassword(ctx context.Context, adminID, userID int64, newPassword string) error {
	if newPassword == "" {
		return apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：new_password").WithCause(errors.New("password is required"))
	}
	hash, err := passhash.Hash(newPassword)
	if err != nil {
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if err := s.users.UpdatePassword(ctx, userID, hash); err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return apperr.New(apperr.CodeNotFound).WithCause(err)
		}
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if s.sessions != nil {
		if err := s.sessions.RevokeAllSessions(ctx, userID); err != nil {
			return apperr.New(apperr.CodeInternal).WithCause(err)
		}
	}
	s.trail(ctx, adminID, "user.reset-password", userID, nil)
	return nil
}

// Search returns the admin user page (design 5.3 GET /users?q=&status=&role=
// plus the sort whitelist of the admin handler); orderBy is the pre-built SQL
// fragment and "" keeps the repository default.
func (s *Users) Search(ctx context.Context, q, status, role, orderBy string, page, pageSize int) (contract.Page[contract.AdminUser], error) {
	if page < 1 || pageSize < 1 || pageSize > 100 {
		return contract.Page[contract.AdminUser]{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：page/page_size")
	}
	rows, total, err := s.repo.Search(ctx, q, status, role, orderBy, pageSize, (page-1)*pageSize)
	if err != nil {
		return contract.Page[contract.AdminUser]{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	items := make([]contract.AdminUser, 0, len(rows))
	for _, row := range rows {
		items = append(items, adminUserView(row))
	}
	return contract.Page[contract.AdminUser]{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// Detail returns one user's admin view.
func (s *Users) Detail(ctx context.Context, userID int64) (contract.AdminUser, error) {
	row, err := s.repo.GetDetail(ctx, userID)
	if errors.Is(err, repo.ErrNotFound) {
		return contract.AdminUser{}, apperr.New(apperr.CodeNotFound).WithCause(err)
	}
	if err != nil {
		return contract.AdminUser{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return adminUserView(row), nil
}

// adminUserView is the single serializer for the admin user DTO.
func adminUserView(row repo.AdminUserRow) contract.AdminUser {
	return contract.AdminUser{
		ID: row.ID, Username: row.Username, Role: row.Role, Status: row.Status,
		Balance: row.Balance, Email: row.Email, LastLoginAt: row.LastLoginAt,
		CreatedAt: row.CreatedAt, InvitedBy: row.InvitedBy,
		InvitedByName: row.InvitedByName, Remark: row.Remark,
		TotalSpent: row.TotalSpent, TodaySpend: row.TodaySpend,
		KeyCount: row.KeyCount, SignupSource: row.SignupSource,
	}
}

// trail is the nil-safe audit writer. Detail is serialized JSON when the
// caller passes one (audit R1); the trail must never break the business
// request, so a marshal or write failure degrades to a log line.
func (s *Users) trail(ctx context.Context, adminID int64, action string, targetID int64, detail any) {
	if s.audit == nil {
		return
	}
	input := repo.AuditInput{AdminID: adminID, Action: action, TargetType: "users", TargetID: targetID}
	if detail != nil {
		if raw, err := json.Marshal(detail); err != nil {
			slog.Warn("admin: audit detail marshal failed", "action", action, "error", err)
		} else {
			input.Detail = raw
		}
	}
	if err := s.audit.Write(ctx, input); err != nil {
		slog.Warn("admin: audit write failed", "action", action, "error", err)
	}
}
