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

// Order domain values (design section 4.7). They mirror the CHECK constraints
// because they are part of the API contract.
const (
	OrderStatusPending   = "pending"
	OrderStatusConfirmed = "confirmed"
	OrderStatusRejected  = "rejected"
	OrderStatusClosed    = "closed"

	PaymentMethodManual = "manual"
	PaymentMethodAlipay = "alipay"
)

// Order is one row of orders (design section 4.7).
type Order struct {
	ID            int64
	OrderNo       string
	UserID        int64
	Amount        float64
	PaymentMethod string
	Status        string
	ProofImageURL *string
	ContactRemark *string
	RejectReason  *string
	ConfirmedBy   *int64
	ConfirmedAt   *time.Time
	CreatedAt     time.Time
}

// OrderRepository reads and writes orders. The confirm transition lives in
// the billing/admin service (it owns the balance+ledger transaction); this
// repository provides the guarded status updates.
type OrderRepository struct {
	pool *pgxpool.Pool
}

// NewOrderRepository binds the repository to a connection pool.
func NewOrderRepository(pool *pgxpool.Pool) *OrderRepository {
	return &OrderRepository{pool: pool}
}

// ErrOrderNotFound reports a missing or foreign order row.
var ErrOrderNotFound = errors.New("repo: order not found")

// ErrOrderNoTaken reports the UNIQUE (order_no) collision — the caller
// regenerates the number instead of failing the user (design 3.6).
var ErrOrderNoTaken = errors.New("repo: order number already taken")

const orderColumns = `id, order_no, user_id, amount, payment_method, status,
	proof_image_url, contact_remark, reject_reason, confirmed_by, confirmed_at, created_at`

// Create inserts one pending order inside the caller's transaction (the
// caller may or may not need one; embedding the tx keeps the invariant that
// a created order is always visible atomically).
func (r *OrderRepository) Create(ctx context.Context, tx pgx.Tx, o Order) (Order, error) {
	row := tx.QueryRow(ctx, `
		INSERT INTO orders (order_no, user_id, amount, payment_method, proof_image_url, contact_remark)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING `+orderColumns,
		o.OrderNo, o.UserID, o.Amount, o.PaymentMethod, o.ProofImageURL, o.ContactRemark)
	out, err := scanOrder(row)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "orders_order_no_key" {
			return Order{}, fmt.Errorf("%w: %v", ErrOrderNoTaken, pgErr.Message)
		}
		return Order{}, err
	}
	return out, nil
}

// FindByID reads one order; userID > 0 scopes to the owner.
func (r *OrderRepository) FindByID(ctx context.Context, id, userID int64) (Order, error) {
	query := `SELECT ` + orderColumns + ` FROM orders WHERE id = $1`
	args := []any{id}
	if userID > 0 {
		query += ` AND user_id = $2`
		args = append(args, userID)
	}
	o, err := scanOrder(r.pool.QueryRow(ctx, query, args...))
	if err != nil {
		return Order{}, err
	}
	return o, nil
}

// Transition moves an order between statuses; rowsAffected = 0 reports a
// lost race (already processed) as ErrOrderConflict — the caller maps it to
// 40901 rather than retrying (design 3.6: 幂等确认).
var ErrOrderConflict = errors.New("repo: order status conflict")

// Transition executes `UPDATE orders SET status=$to … WHERE id=$1 AND status=$from`
// plus the optional admin/reason columns.
func (r *OrderRepository) Transition(ctx context.Context, id int64, from, to string, confirmedBy *int64, rejectReason *string) (Order, error) {
	o, err := scanOrder(r.pool.QueryRow(ctx, `
		UPDATE orders SET status = $3,
		       confirmed_by = COALESCE($4, confirmed_by),
		       confirmed_at = CASE WHEN $6::text = 'confirmed' THEN now() ELSE confirmed_at END,
		       reject_reason = COALESCE($5, reject_reason)
		WHERE id = $1 AND status = $2
		RETURNING `+orderColumns, id, from, to, confirmedBy, rejectReason, to))
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, ErrOrderConflict
	}
	return o, err
}

// TransitionTx is Transition inside the caller's transaction — the confirm
// path needs the guarded state change, the balance credit and the ledger row
// to commit or roll back together (design 4.8 invariant).
func (r *OrderRepository) TransitionTx(ctx context.Context, tx pgx.Tx, id int64, from, to string, confirmedBy *int64, rejectReason *string) (Order, error) {
	o, err := scanOrder(tx.QueryRow(ctx, `
		UPDATE orders SET status = $3,
		       confirmed_by = COALESCE($4, confirmed_by),
		       confirmed_at = CASE WHEN $6::text = 'confirmed' THEN now() ELSE confirmed_at END,
		       reject_reason = COALESCE($5, reject_reason)
		WHERE id = $1 AND status = $2
		RETURNING `+orderColumns, id, from, to, confirmedBy, rejectReason, to))
	// scanOrder normalizes ErrNoRows to the repository sentinel; either way
	// a zero-row outcome here is the guarded-transition conflict.
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, ErrOrderNotFound) {
		return Order{}, ErrOrderConflict
	}
	return o, err
}

// CreditBalanceTx adds amount to one user's balance inside the caller's
// transaction and returns the new balance (design 3.6 confirm path).
func (r *OrderRepository) CreditBalanceTx(ctx context.Context, tx pgx.Tx, userID int64, amount float64) (float64, error) {
	var balance float64
	err := tx.QueryRow(ctx, `
		UPDATE users SET balance = balance + $2, updated_at = now()
		WHERE id = $1
		RETURNING balance`, userID, amount).Scan(&balance)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("repo: credit user %d: %w", userID, ErrNotFound)
	}
	if err != nil {
		return 0, fmt.Errorf("repo: credit balance: %w", err)
	}
	return balance, nil
}

// ListByUser returns one page of the caller's orders, newest first.
func (r *OrderRepository) ListByUser(ctx context.Context, userID int64, limit, offset int) ([]Order, int, error) {
	var total int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM orders WHERE user_id = $1`, userID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("repo: count orders: %w", err)
	}
	if total == 0 {
		return []Order{}, 0, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT `+orderColumns+` FROM orders WHERE user_id = $1
		ORDER BY id DESC LIMIT $2 OFFSET $3`, userID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("repo: list orders: %w", err)
	}
	defer rows.Close()

	out := []Order{}
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, o)
	}
	return out, total, rows.Err()
}

// ListAdmin returns one page of orders with the admin join columns: the
// owner username and the confirming admin's name (design 5.3).
type OrderAdminRow struct {
	Order
	Username        string
	ConfirmedByName *string
}

// ListAdmin filters by status ("all" or empty = every status) and a fuzzy q
// over order_no/username; orderBy is the sort whitelist literal ("" = default
// id ordering).
func (r *OrderRepository) ListAdmin(ctx context.Context, status, q, orderBy string, limit, offset int) ([]OrderAdminRow, int, error) {
	where := " WHERE 1=1"
	args := []any{}
	if status != "" && status != "all" {
		where += fmt.Sprintf(" AND o.status = $%d", len(args)+1)
		args = append(args, status)
	}
	if q != "" {
		where += fmt.Sprintf(" AND (o.order_no ILIKE $%d OR u.username ILIKE $%d)", len(args)+1, len(args)+1)
		args = append(args, "%"+q+"%")
	}

	var total int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM orders o JOIN users u ON u.id = o.user_id`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("repo: count admin orders: %w", err)
	}

	query := `
		SELECT ` + qualify("o.", orderColumns) + `, u.username, admin.username
		FROM orders o
		JOIN users u ON u.id = o.user_id
		LEFT JOIN users admin ON admin.id = o.confirmed_by` +
		where + adminOrderClause(orderBy, "o.id DESC") + fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, limit, offset)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("repo: list admin orders: %w", err)
	}
	defer rows.Close()

	out := []OrderAdminRow{}
	for rows.Next() {
		var row OrderAdminRow
		if err := rows.Scan(
			&row.ID, &row.OrderNo, &row.UserID, &row.Amount, &row.PaymentMethod, &row.Status,
			&row.ProofImageURL, &row.ContactRemark, &row.RejectReason, &row.ConfirmedBy,
			&row.ConfirmedAt, &row.CreatedAt,
			&row.Username, &row.ConfirmedByName,
		); err != nil {
			return nil, 0, fmt.Errorf("repo: scan admin order: %w", err)
		}
		out = append(out, row)
	}
	return out, total, rows.Err()
}

// CountPendingBefore is the scheduler's order-timeout input.
func (r *OrderRepository) CloseStale(ctx context.Context, olderThan time.Duration) (int, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE orders SET status = 'closed'
		WHERE status = 'pending' AND created_at < now() - $1::interval`,
		fmt.Sprintf("%d seconds", int(olderThan.Seconds())))
	if err != nil {
		return 0, fmt.Errorf("repo: close stale orders: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// scanOrder turns one row (or one error) into an Order.
func scanOrder(row pgx.Row) (Order, error) {
	var o Order
	if err := row.Scan(
		&o.ID, &o.OrderNo, &o.UserID, &o.Amount, &o.PaymentMethod, &o.Status,
		&o.ProofImageURL, &o.ContactRemark, &o.RejectReason, &o.ConfirmedBy,
		&o.ConfirmedAt, &o.CreatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Order{}, ErrOrderNotFound
		}
		return Order{}, fmt.Errorf("repo: scan order: %w", err)
	}
	return o, nil
}
