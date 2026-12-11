package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Settlement domain (design sections 3.4/5.3): the 欠费列表 has no table of
// its own — `:id` is usage_logs.id with a non-NULL settlement.
type SettlementRow struct {
	ID                  int64
	UserID              int64
	Username            string
	RequestID           string
	Model               string
	Cost                float64
	BalanceAtSettlement *float64
	ErrorMsg            *string
	Settlement          string
	CreatedAt           time.Time
}

// SettlementRepository reads and advances the settlement state machine.
type SettlementRepository struct {
	pool *pgxpool.Pool
}

// NewSettlementRepository binds the repository to a connection pool.
func NewSettlementRepository(pool *pgxpool.Pool) *SettlementRepository {
	return &SettlementRepository{pool: pool}
}

// settlementColumns is the joined projection of scanSettlement.
const settlementColumns = `u.id, u.user_id, u2.username, u.request_id, u.model,
	u.cost, u.balance_at_settlement, u.error_msg, u.settlement, u.created_at`

// List returns one page of the settlement list; status filters
// failed|collected|waived|all (design 5.3: 默认 failed). orderBy is the sort
// whitelist literal ("" = default id ordering).
func (r *SettlementRepository) List(ctx context.Context, status, orderBy string, limit, offset int) ([]SettlementRow, int, error) {
	where := " WHERE u.settlement IS NOT NULL"
	args := []any{}
	switch status {
	case "", "failed":
		where += " AND u.settlement = 'failed'"
	case "collected", "waived":
		where += fmt.Sprintf(" AND u.settlement = $%d", len(args)+1)
		args = append(args, status)
	case "all":
	default:
		return nil, 0, fmt.Errorf("repo: invalid settlement status %q", status)
	}

	var total int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM usage_logs u`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("repo: count settlements: %w", err)
	}

	query := `SELECT ` + settlementColumns + `
		FROM usage_logs u
		JOIN users u2 ON u2.id = u.user_id` +
		where + adminOrderClause(orderBy, "u.id DESC") + fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, limit, offset)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("repo: list settlements: %w", err)
	}
	defer rows.Close()

	out := []SettlementRow{}
	for rows.Next() {
		row, err := scanSettlement(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, row)
	}
	return out, total, rows.Err()
}

// FailedTx locks the failed settlement inside the caller's transaction and
// moves it to the target state — 0 rows means someone collected/waived first
// (ErrSettlementConflict, design 3.4: 幂等 WHERE settlement='failed').
// (UPDATE...RETURNING cannot carry the users join, so the read locks first
// and the guarded UPDATE confirms the state inside the same transaction.)
func (r *SettlementRepository) FailedTx(ctx context.Context, tx pgx.Tx, id int64, to string) (SettlementRow, error) {
	row, err := scanSettlement(tx.QueryRow(ctx, `
		SELECT `+settlementColumns+`
		FROM usage_logs u
		JOIN users u2 ON u2.id = u.user_id
		WHERE u.id = $1 AND u.settlement = 'failed'
		FOR UPDATE OF u`, id))
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, ErrNotFound) {
		return SettlementRow{}, ErrSettlementConflict
	}
	if err != nil {
		return SettlementRow{}, err
	}

	tag, err := tx.Exec(ctx,
		`UPDATE usage_logs SET settlement = $2 WHERE id = $1 AND settlement = 'failed'`, id, to)
	if err != nil {
		return SettlementRow{}, fmt.Errorf("repo: advance settlement: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return SettlementRow{}, ErrSettlementConflict
	}
	row.Settlement = to
	return row, nil
}

// BalanceForUpdateTx reads and locks the user's balance inside the caller's
// transaction, so the partial-collect arithmetic cannot race a live deduct.
func (r *SettlementRepository) BalanceForUpdateTx(ctx context.Context, tx pgx.Tx, userID int64) (float64, error) {
	var balance float64
	if err := tx.QueryRow(ctx,
		`SELECT balance FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&balance); err != nil {
		return 0, fmt.Errorf("repo: lock balance %d: %w", userID, err)
	}
	return balance, nil
}

// DeductTx subtracts a non-negative amount inside the caller's transaction
// (the caller computed it from the locked balance, so the guard is the FOR
// UPDATE itself; the CHECK (balance >= 0) stays as the last line of defense).
func (r *SettlementRepository) DeductTx(ctx context.Context, tx pgx.Tx, userID int64, amount float64) (float64, error) {
	var balance float64
	if err := tx.QueryRow(ctx, `
		UPDATE users SET balance = balance - $2, updated_at = now()
		WHERE id = $1
		RETURNING balance`, userID, amount).Scan(&balance); err != nil {
		return 0, fmt.Errorf("repo: collect deduct: %w", err)
	}
	return balance, nil
}

// CountFailed reports the user's remaining failed settlements — the arrears
// flag is cleared only when this drops to zero (design 3.4 状态机闭环).
func (r *SettlementRepository) CountFailed(ctx context.Context, userID int64) (int, error) {
	var n int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM usage_logs WHERE user_id = $1 AND settlement = 'failed'`, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("repo: count failed settlements: %w", err)
	}
	return n, nil
}

// scanSettlement turns one row (or one error) into a SettlementRow.
func scanSettlement(row pgx.Row) (SettlementRow, error) {
	var s SettlementRow
	if err := row.Scan(&s.ID, &s.UserID, &s.Username, &s.RequestID, &s.Model,
		&s.Cost, &s.BalanceAtSettlement, &s.ErrorMsg, &s.Settlement, &s.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SettlementRow{}, ErrNotFound
		}
		return SettlementRow{}, fmt.Errorf("repo: scan settlement: %w", err)
	}
	return s, nil
}

// ErrSettlementConflict reports a settlement already advanced past failed.
var ErrSettlementConflict = errors.New("repo: settlement already processed")
