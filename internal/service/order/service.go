// Package order implements the recharge flow of design section 3.6:
// 客户创建订单 → 上传凭证 → pending;管理员 confirm(原子入账)/reject;
// 用户可自助取消自己的 pending 单;pending 超 24h 由调度器关闭。
//
// Money rules live in admin.go (the confirm path owns the balance+ledger
// transaction); this file is the user-facing half.
package order

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/repo"
)

// ErrForbidden reports an order the caller does not own.
var ErrForbidden = errors.New("order: not the caller's order")

// Service serves the user-side order operations.
type Service struct {
	orders *repo.OrderRepository
	pool   *pgxpool.Pool
}

// New builds the user-side order service.
func New(orders *repo.OrderRepository, pool *pgxpool.Pool) *Service {
	return &Service{orders: orders, pool: pool}
}

// CreateInput is the validated POST /api/user/orders payload.
type CreateInput struct {
	Amount        float64
	PaymentMethod string
	ProofImageURL *string
	ContactRemark *string
}

// Create registers a pending recharge order (design 3.6: 创建即 pending,
// 等管理员确认)。The insert runs in its own transaction so the unique
// order_no and the row land atomically.
func (s *Service) Create(ctx context.Context, userID int64, in CreateInput) (contract.Order, error) {
	if in.Amount <= 0 {
		return contract.Order{}, apperr.New(apperr.CodeInvalidAmount).
			WithMessage("充值金额必须大于 0").WithCause(fmt.Errorf("amount %v", in.Amount))
	}
	method := in.PaymentMethod
	if strings.TrimSpace(method) == "" {
		method = repo.PaymentMethodManual
	}
	if method != repo.PaymentMethodManual && method != repo.PaymentMethodAlipay {
		return contract.Order{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：payment_method").WithCause(fmt.Errorf("method %q", method))
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return contract.Order{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The 4-digit suffix collides roughly once per ~20k same-second orders;
	// the UNIQUE constraint catches it and we regenerate instead of failing
	// the user's recharge.
	var created repo.Order
	for attempt := 0; attempt < 3; attempt++ {
		created, err = s.orders.Create(ctx, tx, repo.Order{
			OrderNo:       NewOrderNo(time.Now(), rand.Intn),
			UserID:        userID,
			Amount:        in.Amount,
			PaymentMethod: method,
			ProofImageURL: in.ProofImageURL,
			ContactRemark: in.ContactRemark,
		})
		if err == nil || !errors.Is(err, repo.ErrOrderNoTaken) {
			break
		}
	}
	if err != nil {
		return contract.Order{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return contract.Order{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return contract.OrderOf(created), nil
}

// Cancel lets a user close their own still-pending order (design 3.6:
// 自助取消 pending 订单). A confirmed order is money already moved: 40901.
func (s *Service) Cancel(ctx context.Context, userID, orderID int64) error {
	own, err := s.orders.FindByID(ctx, orderID, userID)
	if errors.Is(err, repo.ErrOrderNotFound) {
		// A foreign order is indistinguishable from a missing one.
		return apperr.New(apperr.CodeNotFound).WithCause(err)
	}
	if err != nil {
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if own.Status != repo.OrderStatusPending {
		return apperr.New(apperr.CodeOrderProcessed).
			WithCause(fmt.Errorf("order %d status %q is not cancellable", orderID, own.Status))
	}
	if _, err := s.orders.Transition(ctx, orderID, repo.OrderStatusPending, repo.OrderStatusClosed, nil, nil); err != nil {
		if errors.Is(err, repo.ErrOrderConflict) {
			return apperr.New(apperr.CodeOrderProcessed).WithCause(err)
		}
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return nil
}

// List returns the caller's orders in the pagination envelope.
func (s *Service) List(ctx context.Context, userID int64, page, pageSize int) (contract.Page[contract.Order], error) {
	if page < 1 || pageSize < 1 || pageSize > 100 {
		return contract.Page[contract.Order]{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：page/page_size").WithCause(fmt.Errorf("page %d size %d", page, pageSize))
	}
	rows, total, err := s.orders.ListByUser(ctx, userID, pageSize, (page-1)*pageSize)
	if err != nil {
		return contract.Page[contract.Order]{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	items := make([]contract.Order, 0, len(rows))
	for _, o := range rows {
		items = append(items, contract.OrderOf(o))
	}
	return contract.Page[contract.Order]{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// NewOrderNo builds the design 3.6 order number: YYYYMMDDHHmmss + 4 random
// digits. The random source is injected for deterministic tests.
func NewOrderNo(now time.Time, randn func(int) int) string {
	return now.Format("20060102150405") + fmt.Sprintf("%04d", randn(10000))
}
