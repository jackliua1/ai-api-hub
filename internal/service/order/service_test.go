package order_test

// Order service tests against the integration database: creation semantics,
// the self-cancel guard, and the order-number format (design 3.6).

import (
	"context"
	"math/rand"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/order"
	"ai-api-hub/internal/testdb"
)

type fixture struct {
	pool *pgxpool.Pool
	svc  *order.Service
}

// newUser adds one more active user to the SAME schema (testPool wipes per
// call, so a test may call it exactly once and add users through here).
func (f fixture) newUser(t *testing.T) int64 {
	t.Helper()
	var userID int64
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := f.pool.QueryRow(context.Background(), `
		INSERT INTO users (username, password_hash, role, status, signup_source)
		VALUES ($1, 'argon2id-placeholder', 'user', 'active', 'seed')
		RETURNING id`, "orderer-"+suffix).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return userID
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	pool := testdb.Pool(t, "order_test")
	f := fixture{pool: pool, svc: order.New(repo.NewOrderRepository(pool), pool)}
	f.newUser(t) // the first user; call newUser again for extra identities
	return f
}

func TestCreateGeneratesPendingOrderWithOrderNo(t *testing.T) {
	f := newFixture(t)

	me := f.newUser(t)
	created, err := f.svc.Create(context.Background(), me, order.CreateInput{
		Amount: 100, PaymentMethod: repo.PaymentMethodManual,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Status != repo.OrderStatusPending {
		t.Errorf("status = %q, want pending (design 3.6)", created.Status)
	}
	if len(created.OrderNo) != 18 || !strings.HasPrefix(created.OrderNo, time.Now().UTC().Format("20060102")) {
		t.Errorf("order_no = %q, want YYYYMMDDHHmmss + 4 digits", created.OrderNo)
	}
	if created.Amount != 100 {
		t.Errorf("amount = %v", created.Amount)
	}
}

func TestCreateRejectsNonPositiveAmount(t *testing.T) {
	f := newFixture(t)
	me := f.newUser(t)
	for _, amount := range []float64{0, -5} {
		_, err := f.svc.Create(context.Background(), me, order.CreateInput{Amount: amount})
		if !apperr.HasCode(err, apperr.CodeInvalidAmount) {
			t.Errorf("amount %v: err = %v, want 40002", amount, err)
		}
	}
}

func TestNewOrderNoFormat(t *testing.T) {
	// Uniqueness is the DB UNIQUE constraint's job (Create retries on the
	// collision); this pins the format and the injectable randomness.
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	no := order.NewOrderNo(now, func(int) int { return 42 })
	if no != "202610161200000042" {
		t.Errorf("order_no = %q, want timestamp + zero-padded 4 digits", no)
	}
}

func randIntn(n int) int { return rand.Intn(n) }

func TestCancelOnlyOwnPendingOrder(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	me := f.newUser(t)

	created, err := f.svc.Create(ctx, me, order.CreateInput{Amount: 50})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// A stranger cannot even see it, let alone cancel it.
	if err := f.svc.Cancel(ctx, me+999, created.ID); !apperr.HasCode(err, apperr.CodeNotFound) {
		t.Errorf("foreign cancel err = %v, want 40400", err)
	}

	// The owner cancels the pending order.
	if err := f.svc.Cancel(ctx, me, created.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	row := f.pool.QueryRow(ctx, `SELECT status FROM orders WHERE id = $1`, created.ID)
	var status string
	if err := row.Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != repo.OrderStatusClosed {
		t.Errorf("status after cancel = %q, want closed", status)
	}

	// Cancelling again is a conflict (40901) — the state transition is over.
	err = f.svc.Cancel(ctx, me, created.ID)
	if !apperr.HasCode(err, apperr.CodeOrderProcessed) {
		t.Errorf("double cancel err = %v, want 40901", err)
	}
}

func TestListScopesToUser(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	me := f.newUser(t)
	other := f.newUser(t)

	for i := 0; i < 3; i++ {
		if _, err := f.svc.Create(ctx, me, order.CreateInput{Amount: float64(10 + i)}); err != nil {
			t.Fatalf("Create %d: %v", i, err)
		}
	}
	if _, err := f.svc.Create(ctx, other, order.CreateInput{Amount: 999}); err != nil {
		t.Fatalf("other Create: %v", err)
	}

	page, err := f.svc.List(ctx, me, 1, 20)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if page.Total != 3 || len(page.Items) != 3 {
		t.Errorf("list = %d/%d, want 3/3 scoped to the caller", len(page.Items), page.Total)
	}
}
