package order_test

// The money path of design 3.6: confirm credits the balance exactly once
// with its ledger row in the same transaction; double confirm is 40901;
// reject stores the reason and never moves money.

import (
	"context"
	"strconv"
	"testing"
	"time"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/order"
)

type noopAudit struct{}

func (noopAudit) Write(context.Context, repo.AuditInput) error { return nil }

func newAdminFixture(t *testing.T) (fixture, *order.AdminService, int64, int64) {
	t.Helper()
	f := newFixture(t)
	pool := f.pool

	var adminID, userID int64
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO users (username, password_hash, role, status, signup_source)
		VALUES ($1, 'argon2id-placeholder', 'admin', 'active', 'seed') RETURNING id`,
		"admin-"+suffix).Scan(&adminID); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
	userID = f.newUser(t)

	svc := order.NewAdmin(repo.NewOrderRepository(pool), pool, noopAudit{})
	return f, svc, adminID, userID
}

func balanceOf(t *testing.T, f fixture, userID int64) float64 {
	t.Helper()
	var b float64
	if err := f.pool.QueryRow(context.Background(),
		`SELECT balance FROM users WHERE id = $1`, userID).Scan(&b); err != nil {
		t.Fatalf("read balance: %v", err)
	}
	return b
}

func TestConfirmCreditsBalanceOnceWithLedger(t *testing.T) {
	f, svc, adminID, userID := newAdminFixture(t)
	ctx := context.Background()

	created, err := f.svc.Create(ctx, userID, order.CreateInput{Amount: 88.5})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	result, err := svc.Confirm(ctx, adminID, created.ID)
	if err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	if result.Status != repo.OrderStatusConfirmed || result.ConfirmedAt == nil || result.Username == "" {
		t.Errorf("result = %+v, want confirmed with the username filled", result)
	}
	if got := balanceOf(t, f, userID); got != 88.5 {
		t.Errorf("balance = %v, want 88.5", got)
	}

	// The ledger row reconciles: recharge amount + balance_after + order link.
	var amount, after float64
	var typ string
	var orderID int64
	if err := f.pool.QueryRow(ctx, `
		SELECT amount, balance_after, type, order_id FROM transactions WHERE user_id = $1`,
		userID).Scan(&amount, &after, &typ, &orderID); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	if amount != 88.5 || after != 88.5 || typ != "recharge" || orderID != created.ID {
		t.Errorf("ledger = %v/%v/%s/%d, want 88.5/88.5/recharge/%d", amount, after, typ, orderID, created.ID)
	}

	// Double confirm: 40901, the balance does not move twice (幂等确认).
	if _, err := svc.Confirm(ctx, adminID, created.ID); !apperr.HasCode(err, apperr.CodeOrderProcessed) {
		t.Errorf("double confirm err = %v, want 40901", err)
	}
	if got := balanceOf(t, f, userID); got != 88.5 {
		t.Errorf("balance after double confirm = %v, want 88.5", got)
	}
}

func TestRejectStoresReasonWithoutMoney(t *testing.T) {
	f, svc, adminID, userID := newAdminFixture(t)
	ctx := context.Background()

	created, err := f.svc.Create(ctx, userID, order.CreateInput{Amount: 50})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// A reason is mandatory.
	if _, err := svc.Reject(ctx, adminID, created.ID, ""); !apperr.HasCode(err, apperr.CodeMissingParam) {
		t.Errorf("reject without reason err = %v, want 40001", err)
	}

	result, err := svc.Reject(ctx, adminID, created.ID, "凭证模糊")
	if err != nil {
		t.Fatalf("Reject: %v", err)
	}
	if result.Status != repo.OrderStatusRejected || result.RejectReason == nil || *result.RejectReason != "凭证模糊" {
		t.Errorf("result = %+v", result)
	}
	if got := balanceOf(t, f, userID); got != 0 {
		t.Errorf("balance = %v, want untouched 0", got)
	}

	// A rejected order can never be confirmed afterwards.
	if _, err := svc.Confirm(ctx, adminID, created.ID); !apperr.HasCode(err, apperr.CodeOrderProcessed) {
		t.Errorf("confirm after reject err = %v, want 40901", err)
	}
}

func TestConfirmAfterUserCancelIsConflict(t *testing.T) {
	f, svc, adminID, userID := newAdminFixture(t)
	ctx := context.Background()

	created, err := f.svc.Create(ctx, userID, order.CreateInput{Amount: 10})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := f.svc.Cancel(ctx, userID, created.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if _, err := svc.Confirm(ctx, adminID, created.ID); !apperr.HasCode(err, apperr.CodeOrderProcessed) {
		t.Errorf("confirm after cancel err = %v, want 40901", err)
	}
}
