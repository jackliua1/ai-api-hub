package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AdminUserRow is one row of the admin user list (design 5.3): the shared
// user fields plus the aggregates the console renders — lifetime spend,
// today's spend, key count and the inviter's name.
type AdminUserRow struct {
	ID            int64
	Username      string
	Role          string
	Status        string
	Balance       float64
	Email         *string
	LastLoginAt   *time.Time
	CreatedAt     time.Time
	InvitedBy     *int64
	InvitedByName *string
	Remark        *string
	SignupSource  string
	TotalSpent    float64
	TodaySpend    float64
	KeyCount      int
}

// UserAdminRepository answers the admin user list/detail queries. Mutations
// (status/remark) go through the focused methods below; balance moves only
// through the ledger-backed service paths.
type UserAdminRepository struct {
	pool *pgxpool.Pool
}

// NewUserAdminRepository binds the repository to a connection pool.
func NewUserAdminRepository(pool *pgxpool.Pool) *UserAdminRepository {
	return &UserAdminRepository{pool: pool}
}

// ErrUsernameTaken is reused from user.go; the admin Create maps it the same.

// adminOrderClause renders the ORDER BY fragment shared by the admin list
// queries: orderBy is a whitelist literal built by the handler's sort parser
// (never raw user text), and idExpr stays as the tiebreaker so pages remain
// deterministic on ties; an empty orderBy keeps the default ordering.
func adminOrderClause(orderBy, idExpr string) string {
	if orderBy == "" {
		return " ORDER BY " + idExpr
	}
	return " ORDER BY " + orderBy + ", " + idExpr
}

// Search returns one page of users filtered by q (username substring OR the
// exact numeric id) and exact status/role, with the 5.3 aggregates as scalar
// subqueries — one query, page-sized work. orderBy is the sort whitelist
// literal ("" = default id ordering).
func (r *UserAdminRepository) Search(ctx context.Context, q, status, role, orderBy string, limit, offset int) ([]AdminUserRow, int, error) {
	where := " WHERE 1=1"
	args := []any{}
	if q != "" {
		where += fmt.Sprintf(" AND (u.username ILIKE $%d OR u.id::text = $%d)", len(args)+1, len(args)+2)
		args = append(args, "%"+q+"%", q)
	}
	if status != "" && status != "all" {
		where += fmt.Sprintf(" AND u.status = $%d", len(args)+1)
		args = append(args, status)
	}
	if role != "" && role != "all" {
		where += fmt.Sprintf(" AND u.role = $%d", len(args)+1)
		args = append(args, role)
	}

	var total int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM users u`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("repo: count admin users: %w", err)
	}

	query := `
		SELECT u.id, u.username, u.role, u.status, u.balance, u.email,
		       u.last_login_at, u.created_at, u.invited_by, inv.username, u.remark,
		       u.signup_source,
		       COALESCE((SELECT SUM(ul.cost) FROM usage_logs ul WHERE ul.user_id = u.id), 0),
		       COALESCE((SELECT SUM(ul.cost) FROM usage_logs ul WHERE ul.user_id = u.id AND ul.created_at >= date_trunc('day', now())), 0),
		       (SELECT count(*) FROM api_keys k WHERE k.user_id = u.id)
		FROM users u
		LEFT JOIN users inv ON inv.id = u.invited_by` +
		where + adminOrderClause(orderBy, "u.id DESC") + fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, limit, offset)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("repo: search admin users: %w", err)
	}
	defer rows.Close()

	out := []AdminUserRow{}
	for rows.Next() {
		var row AdminUserRow
		if err := rows.Scan(
			&row.ID, &row.Username, &row.Role, &row.Status, &row.Balance, &row.Email,
			&row.LastLoginAt, &row.CreatedAt, &row.InvitedBy, &row.InvitedByName, &row.Remark,
			&row.SignupSource, &row.TotalSpent, &row.TodaySpend, &row.KeyCount,
		); err != nil {
			return nil, 0, fmt.Errorf("repo: scan admin user: %w", err)
		}
		out = append(out, row)
	}
	return out, total, rows.Err()
}

// GetDetail returns one user's admin row; a missing id is ErrNotFound.
func (r *UserAdminRepository) GetDetail(ctx context.Context, id int64) (AdminUserRow, error) {
	rows, _, err := r.Search(ctx, fmt.Sprint(id), "", "", "", 1, 0)
	if err != nil {
		return AdminUserRow{}, err
	}
	for _, row := range rows {
		if row.ID == id {
			return row, nil
		}
	}
	return AdminUserRow{}, fmt.Errorf("repo: admin user %d: %w", id, ErrNotFound)
}

// SetStatus flips active/pending/disabled (审核/启停); the service owns the
// session revocation on disable.
func (r *UserAdminRepository) SetStatus(ctx context.Context, id int64, status string) error {
	tag, err := r.pool.Exec(ctx,
		`UPDATE users SET status = $2, updated_at = now() WHERE id = $1`, id, status)
	if err != nil {
		return fmt.Errorf("repo: set user status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: set user status %d: %w", id, ErrNotFound)
	}
	return nil
}

// SetRemark updates the admin remark column (design 4.1).
func (r *UserAdminRepository) SetRemark(ctx context.Context, id int64, remark *string) error {
	tag, err := r.pool.Exec(ctx,
		`UPDATE users SET remark = $2, updated_at = now() WHERE id = $1`, id, remark)
	if err != nil {
		return fmt.Errorf("repo: set user remark: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: set user remark %d: %w", id, ErrNotFound)
	}
	return nil
}

// CreateByAdminTx inserts an active admin-created user (代开户, design 3.5:
// signup_source='admin', role=user) inside the caller's transaction — the
// initial-balance adjust row must land atomically with it (design 4.8).
func (r *UserAdminRepository) CreateByAdminTx(ctx context.Context, tx pgx.Tx, username, passwordHash string, remark *string, initialBalance float64) (User, error) {
	user, err := scanUser(tx.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, status, balance, signup_source, remark)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING `+userColumns,
		username, passwordHash, RoleUser, StatusActive, initialBalance, SourceAdmin, remark))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "users_username_key" {
			return User{}, fmt.Errorf("%w: %v", ErrUsernameTaken, pgErr.Message)
		}
		return User{}, err
	}
	return user, nil
}

// CreditBalanceTx is reused from order.go for the adjust path; DeductBalanceTx
// mirrors it for negative adjustments with the same non-negative guard.
func (r *UserAdminRepository) AdjustBalanceTx(ctx context.Context, tx pgx.Tx, userID int64, delta float64) (float64, error) {
	var balance float64
	err := tx.QueryRow(ctx, `
		UPDATE users SET balance = balance + $2, updated_at = now()
		WHERE id = $1 AND balance + $2 >= 0
		RETURNING balance`, userID, delta).Scan(&balance)
	if errors.Is(err, pgx.ErrNoRows) {
		// 0 rows is ambiguous: a missing user or a negative balance. Probe
		// existence so the service can answer 404 vs 402 correctly.
		var exists bool
		if probeErr := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`, userID).Scan(&exists); probeErr == nil && !exists {
			return 0, fmt.Errorf("repo: adjust user %d: %w", userID, ErrNotFound)
		}
		return 0, fmt.Errorf("repo: adjust user %d: %w", userID, ErrBalanceInsufficient)
	}
	if err != nil {
		return 0, fmt.Errorf("repo: adjust balance: %w", err)
	}
	return balance, nil
}

// ErrBalanceInsufficient reports an adjustment that would drive the balance
// negative (the caller answers 40200).
var ErrBalanceInsufficient = errors.New("repo: balance would go negative")

// AdjustLedgerTx writes the adjust row of an admin balance change.
func (r *UserAdminRepository) AdjustLedgerTx(ctx context.Context, tx pgx.Tx, userID int64, delta, balanceAfter float64, remark string) error {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO transactions (user_id, type, amount, balance_after, remark)
		VALUES ($1, 'adjust', $2, $3, $4)
		RETURNING id`, userID, delta, balanceAfter, remark).Scan(&id)
	if err != nil {
		return fmt.Errorf("repo: insert adjust ledger: %w", err)
	}
	return nil
}
