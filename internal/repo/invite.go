package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrInviteExhausted collapses every zero-row outcome of the conditional
// invite UPDATE — unknown code, disabled code, or used_count at max_uses —
// into one sentinel. The service reports it as 40902 (design section 3.5),
// which also avoids telling a caller whether a code merely exists.
var ErrInviteExhausted = errors.New("repo: invite code not found, disabled, or exhausted")

// Invite is one row of invites (design section 4.3).
type Invite struct {
	ID        int64
	Code      string
	MaxUses   int
	UsedCount int
	Status    string
	CreatedBy int64
	CreatedAt time.Time
}

// InviteRepository reads invite codes. The pool is kept for the admin-side
// listing/creation endpoints (design section 5.4) that arrive after M1.
type InviteRepository struct {
	pool *pgxpool.Pool
}

// NewInviteRepository binds the repository to a connection pool.
func NewInviteRepository(pool *pgxpool.Pool) *InviteRepository {
	return &InviteRepository{pool: pool}
}

// Consume atomically books one use of the invite code inside the caller's
// transaction (plan Task 4 interface):
//
//	UPDATE invites SET used_count = used_count + 1
//	WHERE code = $1 AND status = 'active' AND used_count < max_uses
//
// The row lock plus the re-checked WHERE clause is what keeps concurrent
// registrations from exceeding max_uses; zero affected rows (unknown,
// disabled, or exhausted code) is ErrInviteExhausted.
func (r *InviteRepository) Consume(ctx context.Context, tx pgx.Tx, code string) (Invite, error) {
	row := tx.QueryRow(ctx, `
		UPDATE invites SET used_count = used_count + 1
		WHERE code = $1 AND status = 'active' AND used_count < max_uses
		RETURNING id, code, max_uses, used_count, status, created_by, created_at`, code)

	var inv Invite
	if err := row.Scan(&inv.ID, &inv.Code, &inv.MaxUses, &inv.UsedCount,
		&inv.Status, &inv.CreatedBy, &inv.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Invite{}, ErrInviteExhausted
		}
		return Invite{}, fmt.Errorf("repo: consume invite: %w", err)
	}
	return inv, nil
}

// FindByCode reads an invite without consuming it (admin inspection, M3).
func (r *InviteRepository) FindByCode(ctx context.Context, code string) (Invite, error) {
	var inv Invite
	err := r.pool.QueryRow(ctx, `
		SELECT id, code, max_uses, used_count, status, created_by, created_at
		FROM invites WHERE code = $1`, code).
		Scan(&inv.ID, &inv.Code, &inv.MaxUses, &inv.UsedCount,
			&inv.Status, &inv.CreatedBy, &inv.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Invite{}, ErrNotFound
	}
	if err != nil {
		return Invite{}, fmt.Errorf("repo: find invite: %w", err)
	}
	return inv, nil
}
