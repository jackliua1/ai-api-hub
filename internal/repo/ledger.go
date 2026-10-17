package repo

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// LedgerRepository writes balance transactions (design section 4.8). The
// global invariant lives one layer up: every caller mutates users.balance in
// the SAME transaction that inserts the row — this repository deliberately
// offers no non-transactional write.
type LedgerRepository struct {
	pool *pgxpool.Pool
}

// NewLedgerRepository binds the repository to a connection pool.
func NewLedgerRepository(pool *pgxpool.Pool) *LedgerRepository {
	return &LedgerRepository{pool: pool}
}

// InsertRechargeTx writes the recharge row of design 3.6 inside the caller's
// transaction: amount carries the sign (positive), balanceAfter is the value
// the credit RETURNED, orderID links the money to the confirmed order.
func (r *LedgerRepository) InsertRechargeTx(ctx context.Context, tx pgx.Tx,
	userID, orderID int64, amount, balanceAfter float64, remark string) error {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO transactions (user_id, order_id, type, amount, balance_after, remark)
		VALUES ($1, $2, 'recharge', $3, $4, $5)
		RETURNING id`,
		userID, nn64(orderID), amount, balanceAfter, nn(remark)).Scan(&id)
	if err != nil {
		return fmt.Errorf("repo: insert recharge ledger row: %w", err)
	}
	return nil
}

// InsertAdjustTx writes the manual-adjustment row (design 4.8: 改余额、退款、
// 追缴均走 adjust, remark 注明原因) inside the caller's transaction.
func (r *LedgerRepository) InsertAdjustTx(ctx context.Context, tx pgx.Tx,
	userID, usageLogID int64, amount, balanceAfter float64, remark string) error {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO transactions (user_id, usage_log_id, type, amount, balance_after, remark)
		VALUES ($1, $2, 'adjust', $3, $4, $5)
		RETURNING id`,
		userID, nn64(usageLogID), amount, balanceAfter, nn(remark)).Scan(&id)
	if err != nil {
		return fmt.Errorf("repo: insert adjust ledger row: %w", err)
	}
	return nil
}

// InsertAdjust (non-transactional form for admin flows that own their tx
// differently) — kept unexported until needed.
// InsertConsumeTx writes the consume row of design 3.4 step 7 inside the
// caller's transaction: amount carries the sign (negative), balanceAfter is
// the value the atomic deduct RETURNED (never re-read), usageLogID links the
// money to the call it paid for.
func (r *LedgerRepository) InsertConsumeTx(ctx context.Context, tx pgx.Tx,
	userID, usageLogID int64, amount, balanceAfter float64, remark string) error {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO transactions (user_id, usage_log_id, type, amount, balance_after, remark)
		VALUES ($1, $2, 'consume', $3, $4, $5)
		RETURNING id`,
		userID, nn64(usageLogID), amount, balanceAfter, nn(remark)).Scan(&id)
	if err != nil {
		return fmt.Errorf("repo: insert consume ledger row: %w", err)
	}
	return nil
}
