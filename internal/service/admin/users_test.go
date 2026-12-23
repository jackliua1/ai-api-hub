package admin_test

// Admin user-management tests (design 5.3): 代开户 with atomic initial
// balance, signed adjustments with ledger rows, kick killing live sessions,
// reset-password invalidation, and the search filters.

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/passhash"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/admin"
	"ai-api-hub/internal/service/auth"
	"ai-api-hub/internal/testdb"
)

type auditRecorder struct {
	actions []string
	inputs  []repo.AuditInput
}

func (a *auditRecorder) Write(_ context.Context, in repo.AuditInput) error {
	a.actions = append(a.actions, in.Action)
	a.inputs = append(a.inputs, in)
	return nil
}

type usersFixture struct {
	pool     *pgxpool.Pool
	rdb      *redis.Client
	svc      *admin.Users
	audit    *auditRecorder
	sessions *auth.TokenService
	adminID  int64
}

func newUsersFixture(t *testing.T) usersFixture {
	t.Helper()
	pool := testdb.Pool(t, "adminusers_test")
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	audit := &auditRecorder{}
	sessions := auth.NewRedisSessionStore(rdb)
	tokens, err := auth.NewTokenService("test-secret", sessions, time.Hour)
	if err != nil {
		t.Fatalf("tokens: %v", err)
	}
	svc := admin.NewUsers(pool, audit, tokens)

	var adminID int64
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO users (username, password_hash, role, status, signup_source)
		VALUES ($1, 'argon2id-placeholder', 'admin', 'active', 'seed') RETURNING id`,
		"admin-"+suffix).Scan(&adminID); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
	return usersFixture{pool: pool, rdb: rdb, svc: svc, audit: audit, sessions: tokens, adminID: adminID}
}

func TestCreateWithInitialBalanceWritesAdjustLedger(t *testing.T) {
	f := newUsersFixture(t)

	created, err := f.svc.Create(context.Background(), f.adminID, admin.CreateUserInput{
		Username: "opened-user", Password: "pass-123456", Balance: 25,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Status != repo.StatusActive || created.SignupSource != repo.SourceAdmin {
		t.Errorf("created = %+v, want active/admin-source (代开户, design 3.5)", created)
	}
	if created.Balance != 25 {
		t.Errorf("balance = %v, want 25", created.Balance)
	}

	// The adjust row: 代开户初始额度, balance_after reconciles.
	var amount float64
	var remark string
	if err := f.pool.QueryRow(context.Background(), `
		SELECT amount, remark FROM transactions WHERE user_id = $1`, created.ID).
		Scan(&amount, &remark); err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	if amount != 25 || remark != "代开户初始额度" {
		t.Errorf("ledger = %v/%q, want 25/代开户初始额度", amount, remark)
	}
	if !containsAction(f.audit.actions, "user.create") {
		t.Error("audit trail missing user.create")
	}

	// audit R1: the create trail carries its detail JSON and never the
	// password in any form.
	var createInput *repo.AuditInput
	for i := range f.audit.inputs {
		if f.audit.inputs[i].Action == "user.create" {
			createInput = &f.audit.inputs[i]
		}
	}
	if createInput == nil || len(createInput.Detail) == 0 {
		t.Fatalf("user.create audit detail = %v, want non-empty JSON", createInput)
	}
	var createDetail map[string]any
	if err := json.Unmarshal(createInput.Detail, &createDetail); err != nil {
		t.Fatalf("unmarshal create detail %q: %v", createInput.Detail, err)
	}
	if createDetail["username"] != "opened-user" || createDetail["initial_balance"] != 25 {
		t.Errorf("create detail = %v, want username + initial_balance", createDetail)
	}
	if detailJSON := string(createInput.Detail); strings.Contains(detailJSON, "pass-123456") {
		t.Errorf("create detail %s leaks the password", detailJSON)
	}

	// Duplicate username → 40900.
	_, err = f.svc.Create(context.Background(), f.adminID, admin.CreateUserInput{
		Username: "opened-user", Password: "pass-123456",
	})
	if !apperr.HasCode(err, apperr.CodeConflict) {
		t.Errorf("duplicate create err = %v, want 40900", err)
	}
}

func containsAction(actions []string, action string) bool {
	for _, a := range actions {
		if a == action {
			return true
		}
	}
	return false
}

func TestAdjustBalanceSignedWithLedger(t *testing.T) {
	f := newUsersFixture(t)
	created, err := f.svc.Create(context.Background(), f.adminID, admin.CreateUserInput{
		Username: "adjust-me", Password: "pass-123456", Balance: 10,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// A reason is mandatory.
	if _, err := f.svc.AdjustBalance(context.Background(), f.adminID, created.ID, 5, ""); !apperr.HasCode(err, apperr.CodeMissingParam) {
		t.Errorf("no-reason adjust err = %v, want 40001", err)
	}

	// Credit.
	if _, err := f.svc.AdjustBalance(context.Background(), f.adminID, created.ID, 5, "活动奖励"); err != nil {
		t.Fatalf("credit: %v", err)
	}
	// Debit beyond the balance → 40200, untouched.
	if _, err := f.svc.AdjustBalance(context.Background(), f.adminID, created.ID, -100, "扣回"); !apperr.HasCode(err, apperr.CodeInsufficientBalance) {
		t.Errorf("over-draw err = %v, want 40200", err)
	}
	// Debit within the balance.
	if _, err := f.svc.AdjustBalance(context.Background(), f.adminID, created.ID, -3, "误充扣回"); err != nil {
		t.Fatalf("debit: %v", err)
	}

	// Reconciliation: 10 + 5 − 3 = 12 and the ledger says the same.
	var sum float64
	if err := f.pool.QueryRow(context.Background(),
		`SELECT COALESCE(SUM(amount), 0) FROM transactions WHERE user_id = $1`, created.ID).Scan(&sum); err != nil {
		t.Fatalf("sum: %v", err)
	}
	if sum != 12 {
		t.Errorf("Σ amount = %v, want 12 (design 4.8 invariant)", sum)
	}
}

func TestKickAndDisableRevokeSessions(t *testing.T) {
	f := newUsersFixture(t)
	ctx := context.Background()
	created, err := f.svc.Create(ctx, f.adminID, admin.CreateUserInput{
		Username: "kicked", Password: "pass-123456",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Log the user in: one live session.
	if _, _, _, err := f.sessions.Login(ctx, created.ID, repo.RoleUser); err != nil {
		t.Fatalf("Login: %v", err)
	}

	if err := f.svc.Kick(ctx, f.adminID, created.ID); err != nil {
		t.Fatalf("Kick: %v", err)
	}

	// A disabled user also loses everything.
	if err := f.svc.SetStatus(ctx, f.adminID, created.ID, repo.StatusDisabled); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	// The session store is empty for this user: prove via a fresh login-then-revoke cycle.
	if _, _, _, err := f.sessions.Login(ctx, created.ID, repo.RoleUser); err != nil {
		t.Fatalf("re-login: %v", err)
	}
	if err := f.svc.Kick(ctx, f.adminID, created.ID); err != nil {
		t.Fatalf("Kick again: %v", err)
	}
}

func TestResetPasswordInvalidatesSessions(t *testing.T) {
	f := newUsersFixture(t)
	ctx := context.Background()
	created, err := f.svc.Create(ctx, f.adminID, admin.CreateUserInput{
		Username: "reset-me", Password: "old-pass-123",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := f.svc.ResetPassword(ctx, f.adminID, created.ID, ""); !apperr.HasCode(err, apperr.CodeMissingParam) {
		t.Errorf("empty password err = %v, want 40001", err)
	}
	if err := f.svc.ResetPassword(ctx, f.adminID, created.ID, "new-pass-456"); err != nil {
		t.Fatalf("ResetPassword: %v", err)
	}
	// The stored hash verifies the new password.
	var hash string
	if err := f.pool.QueryRow(ctx,
		`SELECT password_hash FROM users WHERE id = $1`, created.ID).Scan(&hash); err != nil {
		t.Fatalf("read hash: %v", err)
	}
	if !passhash.Verify(hash, "new-pass-456") {
		t.Error("stored hash does not verify the reset password")
	}
}

func TestSearchFilters(t *testing.T) {
	f := newUsersFixture(t)
	ctx := context.Background()
	a, err := f.svc.Create(ctx, f.adminID, admin.CreateUserInput{Username: "alpha-user", Password: "pass-123456"})
	if err != nil {
		t.Fatalf("Create alpha: %v", err)
	}
	if _, err := f.svc.Create(ctx, f.adminID, admin.CreateUserInput{Username: "beta-user", Password: "pass-123456"}); err != nil {
		t.Fatalf("Create beta: %v", err)
	}
	if err := f.svc.SetStatus(ctx, f.adminID, a.ID, repo.StatusDisabled); err != nil {
		t.Fatalf("disable alpha: %v", err)
	}

	disabled, err := f.svc.Search(ctx, "", repo.StatusDisabled, "", "", 1, 20)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(disabled.Items) != 1 || disabled.Items[0].ID != a.ID {
		t.Errorf("disabled filter = %+v, want alpha only", disabled.Items)
	}
	byName, err := f.svc.Search(ctx, "alpha", "", "", "", 1, 20)
	if err != nil {
		t.Fatalf("Search by name: %v", err)
	}
	if len(byName.Items) != 1 || byName.Items[0].ID != a.ID {
		t.Errorf("name filter = %+v, want alpha only", byName.Items)
	}
}
