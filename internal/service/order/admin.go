// admin.go: the money half of the order module (design section 3.6).
//
// Confirm is one transaction: the guarded status transition (幂等: rows=0 →
// 40901, 绝不二次入账) + the atomic balance credit + the recharge ledger row.
// Reject only flips the status and stores the reason — no money moves.
package order

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/repo"
)

// AdminService executes the admin order operations.
type AdminService struct {
	orders *repo.OrderRepository
	ledger *repo.LedgerRepository
	users  *repo.UserRepository
	audit  AuditTrail
	pool   *pgxpool.Pool
}

// AuditTrail records the admin action; *repo.AuditRepository in production.
type AuditTrail interface {
	Write(ctx context.Context, in repo.AuditInput) error
}

// NewAdmin builds the admin order service.
func NewAdmin(orders *repo.OrderRepository, pool *pgxpool.Pool, audit AuditTrail) *AdminService {
	return &AdminService{
		orders: orders, ledger: repo.NewLedgerRepository(pool),
		users: repo.NewUserRepository(pool), audit: audit, pool: pool,
	}
}

// Confirm credits the user's balance exactly once for one pending order.
// Everything lands or rolls back together; a lost race against another admin
// (or a double click) is 40901, never a double credit.
func (s *AdminService) Confirm(ctx context.Context, adminID, orderID int64) (contract.AdminOrder, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return contract.AdminOrder{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	confirmed, err := s.orders.TransitionTx(ctx, tx, orderID, repo.OrderStatusPending, repo.OrderStatusConfirmed, &adminID, nil)
	if errors.Is(err, repo.ErrOrderConflict) {
		return contract.AdminOrder{}, apperr.New(apperr.CodeOrderProcessed).
			WithCause(fmt.Errorf("order %d already processed", orderID))
	}
	if err != nil {
		return contract.AdminOrder{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	balanceAfter, err := s.orders.CreditBalanceTx(ctx, tx, confirmed.UserID, confirmed.Amount)
	if err != nil {
		return contract.AdminOrder{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if err := s.ledger.InsertRechargeTx(ctx, tx, confirmed.UserID, confirmed.ID,
		confirmed.Amount, balanceAfter, "管理员确认入账"); err != nil {
		return contract.AdminOrder{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return contract.AdminOrder{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	s.trail(ctx, adminID, "order.confirm", orderID, map[string]any{
		"order_no": confirmed.OrderNo, "user_id": confirmed.UserID, "amount": confirmed.Amount,
	})
	return s.adminView(ctx, confirmed, &adminID), nil
}

// Reject declines a pending order with a mandatory reason; no money moves.
func (s *AdminService) Reject(ctx context.Context, adminID, orderID int64, reason string) (contract.AdminOrder, error) {
	if reason == "" {
		return contract.AdminOrder{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：reason").WithCause(errors.New("reject reason is required"))
	}
	rejected, err := s.orders.Transition(ctx, orderID, repo.OrderStatusPending, repo.OrderStatusRejected, &adminID, &reason)
	if errors.Is(err, repo.ErrOrderConflict) {
		return contract.AdminOrder{}, apperr.New(apperr.CodeOrderProcessed).
			WithCause(fmt.Errorf("order %d already processed", orderID))
	}
	if err != nil {
		return contract.AdminOrder{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	s.trail(ctx, adminID, "order.reject", orderID, map[string]any{"reason": reason})
	return s.adminView(ctx, rejected, &adminID), nil
}

// List returns the admin order page with join columns (design 5.3); orderBy
// is the sort whitelist literal ("" = default id ordering).
func (s *AdminService) List(ctx context.Context, status, q, orderBy string, page, pageSize int) (contract.Page[contract.AdminOrder], error) {
	if page < 1 || pageSize < 1 || pageSize > 100 {
		return contract.Page[contract.AdminOrder]{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：page/page_size").WithCause(fmt.Errorf("page %d size %d", page, pageSize))
	}
	rows, total, err := s.orders.ListAdmin(ctx, status, q, orderBy, pageSize, (page-1)*pageSize)
	if err != nil {
		return contract.Page[contract.AdminOrder]{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	items := make([]contract.AdminOrder, 0, len(rows))
	for _, row := range rows {
		items = append(items, contract.AdminOrderOf(row.Order, row.Username, row.ConfirmedByName))
	}
	return contract.Page[contract.AdminOrder]{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// adminView enriches the order row with the username (the confirm path
// already holds the tx-returned row; a cheap read fills the display name).
func (s *AdminService) adminView(ctx context.Context, o repo.Order, adminID *int64) contract.AdminOrder {
	username := ""
	if u, err := s.users.FindByID(ctx, o.UserID); err == nil {
		username = u.Username
	}
	var confirmedByName *string
	if adminID != nil {
		if u, err := s.users.FindByID(ctx, *adminID); err == nil {
			confirmedByName = &u.Username
		}
	}
	return contract.AdminOrderOf(o, username, confirmedByName)
}

// trail writes the audit row; detail is serialized when passed (audit
// R1) and failures never fail the operation (design 4.10: business is
// authoritative).
func (s *AdminService) trail(ctx context.Context, adminID int64, action string, orderID int64, detail any) {
	if s.audit == nil {
		return
	}
	input := repo.AuditInput{AdminID: adminID, Action: action, TargetType: "orders", TargetID: orderID}
	if detail != nil {
		if raw, err := json.Marshal(detail); err != nil {
			slog.Warn("order: audit detail marshal failed", "action", action, "error", err)
		} else {
			input.Detail = raw
		}
	}
	if err := s.audit.Write(ctx, input); err != nil {
		slog.Warn("order: audit write failed", "action", action, "error", err)
	}
}
