package billing_test

// The arrears state machine of design 3.4: collect recovers min(cost,
// balance) with an exact adjust ledger row, waive excuses with a reason,
// both are idempotent past `failed`, and the user_arrears gate clears only
// when the user's LAST failed row leaves the state.

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"encoding/json"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/testdb"
)

// noopAudit satisfies billing.SettlementAudit without touching the DB.
type noopAudit struct{}

func (noopAudit) Write(_ context.Context, _ repo.AuditInput) error { return nil }

// captureAudit records every AuditInput for the audit-detail assertions
// (audit R1).
type captureAudit struct {
	inputs []repo.AuditInput
}

func (a *captureAudit) Write(_ context.Context, in repo.AuditInput) error {
	a.inputs = append(a.inputs, in)
	return nil
}

// newCapturingSettlements builds the state machine with a detail-capturing
// audit recorder.
func newCapturingSettlements(t *testing.T, pool *pgxpool.Pool, rdb *redis.Client) (*billing.Settlements, *captureAudit) {
	t.Helper()
	audit := &captureAudit{}
	return billing.NewSettlements(pool, billing.NewRedisArrearsStore(rdb), audit), audit
}

type settleFixture2 struct {
	pool   *pgxpool.Pool
	rdb    *redis.Client
	svc    *billing.Settlements
	userID int64
}

func newSettleFixture2(t *testing.T, balance float64) settleFixture2 {
	t.Helper()
	pool := testdb.Pool(t, "settlements_test")
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	arrears := billing.NewRedisArrearsStore(rdb)
	svc := billing.NewSettlements(pool, arrears, noopAudit{})

	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	var userID int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO users (username, password_hash, role, status, balance, signup_source)
		VALUES ($1, 'argon2id-placeholder', 'user', 'active', $2, 'seed') RETURNING id`,
		"debtor-"+suffix, balance).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return settleFixture2{pool: pool, rdb: rdb, svc: svc, userID: userID}
}

// seedFailedUsage writes one settlement=failed usage row for the fixture user.
func (f settleFixture2) seedFailedUsage(t *testing.T, cost float64) int64 {
	t.Helper()
	var id int64
	err := f.pool.QueryRow(context.Background(), `
		INSERT INTO usage_logs (request_id, user_id, model, cost, status, settlement, balance_at_settlement, error_msg)
		VALUES ($1, $2, 'deepseek-chat', $3, 'ok', 'failed', 0, 'settlement lost the freeze race')
		RETURNING id`, "req_"+strconv.FormatInt(time.Now().UnixNano(), 36), f.userID, cost).Scan(&id)
	if err != nil {
		t.Fatalf("seed failed usage: %v", err)
	}
	// The gate flag matches what the M2 settle path sets.
	_ = f.rdb.Set(context.Background(), "user_arrears:"+fmt.Sprint(f.userID), 1, 0).Err()
	return id
}

func balanceOf2(t *testing.T, f settleFixture2) float64 {
	t.Helper()
	var b float64
	if err := f.pool.QueryRow(context.Background(),
		`SELECT balance FROM users WHERE id = $1`, f.userID).Scan(&b); err != nil {
		t.Fatalf("read balance: %v", err)
	}
	return b
}

func TestCollectRecoversCostAndWritesAdjustLedger(t *testing.T) {
	f := newSettleFixture2(t, 5.0)
	usageID := f.seedFailedUsage(t, 2.5)

	result, err := f.svc.Collect(context.Background(), 1, usageID)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Collected != 2.5 || result.Shortfall != 0 {
		t.Errorf("result = %+v, want full recovery", result)
	}
	if got := balanceOf2(t, f); got != 2.5 {
		t.Errorf("balance = %v, want 2.5", got)
	}

	// The adjust row joins the usage record with the request id in the remark.
	var amount float64
	var usageLogID int64
	var remark string
	if err := f.pool.QueryRow(context.Background(), `
		SELECT amount, usage_log_id, remark FROM transactions WHERE user_id = $1`, f.userID).
		Scan(&amount, &usageLogID, &remark); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	if amount != -2.5 || usageLogID != usageID {
		t.Errorf("ledger = %v/%d, want -2.5/%d", amount, usageLogID, usageID)
	}
	if !contains(remark, "欠费追缴") {
		t.Errorf("remark = %q, want the 欠费追缴 prefix", remark)
	}

	// The gate flag cleared (the user's only failed row left the state).
	if f.rdb.Exists(context.Background(), "user_arrears:"+fmt.Sprint(f.userID)).Val() != 0 {
		t.Error("user_arrears flag still set after full collection")
	}

	// Idempotence past `failed`: a second collect is 40900.
	if _, err := f.svc.Collect(context.Background(), 1, usageID); !apperr.HasCode(err, apperr.CodeConflict) {
		t.Errorf("double collect err = %v, want 40900", err)
	}
}

func TestCollectPartialWhenBalanceIsShort(t *testing.T) {
	f := newSettleFixture2(t, 1.0)
	usageID := f.seedFailedUsage(t, 2.5)

	result, err := f.svc.Collect(context.Background(), 1, usageID)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Collected != 1.0 || result.Shortfall != 1.5 {
		t.Errorf("result = %+v, want partial 1.0/1.5", result)
	}
	if got := balanceOf2(t, f); got != 0 {
		t.Errorf("balance = %v, want 0 (尽力追缴)", got)
	}
	var remark string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT remark FROM transactions WHERE user_id = $1`, f.userID).Scan(&remark); err != nil {
		t.Fatalf("read remark: %v", err)
	}
	if !contains(remark, "部分追缴 1.000000/2.500000") {
		t.Errorf("remark = %q, want the 部分追缴 annotation (design 3.4)", remark)
	}
	// A partially collected row still leaves the failed state...
	var settlement string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT settlement FROM usage_logs WHERE id = $1`, usageID).Scan(&settlement); err != nil {
		t.Fatalf("read settlement: %v", err)
	}
	if settlement != "collected" {
		t.Errorf("settlement = %q, want collected", settlement)
	}
	// ...and the arrears flag clears with it (the admin handles the shortfall).
	if f.rdb.Exists(context.Background(), "user_arrears:"+fmt.Sprint(f.userID)).Val() != 0 {
		t.Error("arrears flag should clear; the shortfall is admin-side now")
	}
}

func TestWaiveRequiresReasonAndClearsFlag(t *testing.T) {
	f := newSettleFixture2(t, 3.0)
	usageID := f.seedFailedUsage(t, 2.0)

	// Reason mandatory.
	if err := f.svc.Waive(context.Background(), 1, usageID, ""); !apperr.HasCode(err, apperr.CodeMissingParam) {
		t.Errorf("waive without reason err = %v, want 40001", err)
	}
	if err := f.svc.Waive(context.Background(), 1, usageID, "客户已线下结清"); err != nil {
		t.Fatalf("Waive: %v", err)
	}
	// No money moved.
	if got := balanceOf2(t, f); got != 3.0 {
		t.Errorf("balance = %v, want untouched 3.0", got)
	}
	var settlement string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT settlement FROM usage_logs WHERE id = $1`, usageID).Scan(&settlement); err != nil {
		t.Fatalf("read settlement: %v", err)
	}
	if settlement != "waived" {
		t.Errorf("settlement = %q, want waived", settlement)
	}
	if f.rdb.Exists(context.Background(), "user_arrears:"+fmt.Sprint(f.userID)).Val() != 0 {
		t.Error("arrears flag still set after waiver")
	}
	// Idempotence past failed.
	if err := f.svc.Waive(context.Background(), 1, usageID, "again"); !apperr.HasCode(err, apperr.CodeConflict) {
		t.Errorf("double waive err = %v, want 40900", err)
	}
}

func TestArrearsFlagSurvivesWhileOtherFailedRowsRemain(t *testing.T) {
	f := newSettleFixture2(t, 5.0)
	first := f.seedFailedUsage(t, 1.0)
	second := f.seedFailedUsage(t, 2.0)

	// Collect one of two: the user still owes, the gate stays.
	if _, err := f.svc.Collect(context.Background(), 1, first); err != nil {
		t.Fatalf("Collect first: %v", err)
	}
	if f.rdb.Exists(context.Background(), "user_arrears:"+fmt.Sprint(f.userID)).Val() == 0 {
		t.Error("arrears flag cleared while another failed settlement remains")
	}

	// Waive the last one: now the gate clears.
	if err := f.svc.Waive(context.Background(), 1, second, "豁免"); err != nil {
		t.Fatalf("Waive: %v", err)
	}
	if f.rdb.Exists(context.Background(), "user_arrears:"+fmt.Sprint(f.userID)).Val() != 0 {
		t.Error("arrears flag not cleared after the last failed row left")
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && stringsIndex(s, sub) >= 0
}

func stringsIndex(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// audit R1: the collect/waive trails carry their detail JSON (user_id,
// collected/cost, reason) instead of dropping the caller's map.
func TestCollectAndWaiveAuditTrailCarriesDetail(t *testing.T) {
	f := newSettleFixture2(t, 5.0)
	usageID := f.seedFailedUsage(t, 2.5)
	svc, audit := newCapturingSettlements(t, f.pool, f.rdb)
	ctx := context.Background()

	collect, err := svc.Collect(ctx, 7, usageID)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if collect.Collected != 2.5 {
		t.Errorf("collected = %v, want 2.5", collect.Collected)
	}
	if len(audit.inputs) != 1 || audit.inputs[0].Action != "settlement.collect" {
		t.Fatalf("audit inputs = %+v, want one settlement.collect row", audit.inputs)
	}
	if audit.inputs[0].TargetID != usageID || audit.inputs[0].AdminID != 7 {
		t.Errorf("collect trail = %+v, want target usage row for admin 7", audit.inputs[0])
	}
	if len(audit.inputs[0].Detail) == 0 {
		t.Fatal("settlement.collect detail is empty, want serialized JSON (audit R1)")
	}
	var collectDetail map[string]any
	if err := json.Unmarshal(audit.inputs[0].Detail, &collectDetail); err != nil {
		t.Fatalf("unmarshal collect detail %q: %v", audit.inputs[0].Detail, err)
	}
	if collectDetail["user_id"] != float64(f.userID) || collectDetail["collected"] != 2.5 || collectDetail["cost"] != 2.5 {
		t.Errorf("collect detail = %v, want user_id/collected/cost", collectDetail)
	}

	// Waive after a fresh failed row: the mandatory reason lands in the
	// detail.
	usageID2 := f.seedFailedUsage(t, 1.0)
	before := len(audit.inputs)
	if err := svc.Waive(ctx, 7, usageID2, "goodwill"); err != nil {
		t.Fatalf("Waive: %v", err)
	}
	if len(audit.inputs) != before+1 || audit.inputs[before].Action != "settlement.waive" {
		t.Fatalf("audit inputs after waive = %+v, want one settlement.waive row", audit.inputs)
	}
	if len(audit.inputs[before].Detail) == 0 {
		t.Fatal("settlement.waive detail is empty, want serialized JSON (audit R1)")
	}
	var waiveDetail map[string]any
	if err := json.Unmarshal(audit.inputs[before].Detail, &waiveDetail); err != nil {
		t.Fatalf("unmarshal waive detail %q: %v", audit.inputs[before].Detail, err)
	}
	if waiveDetail["reason"] != "goodwill" || waiveDetail["user_id"] != float64(f.userID) {
		t.Errorf("waive detail = %v, want user_id + reason", waiveDetail)
	}
}
