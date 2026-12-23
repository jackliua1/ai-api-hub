// settlements.go: the arrears state machine of design section 3.4 —
// failed → collected (追缴, adjust ledger + partial when the balance is
// short) or failed → waived (豁免, reason in the audit). The user's
// user_arrears:{uid} gate is cleared only when their LAST failed row leaves
// the state.
package billing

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

// SettlementAudit records the collect/waive trail; *repo.AuditRepository.
type SettlementAudit interface {
	Write(ctx context.Context, in repo.AuditInput) error
}

// Settlements executes the collect/waive operations.
type Settlements struct {
	repo    *repo.SettlementRepository
	ledger  *repo.LedgerRepository
	arrears ArrearsStore
	pool    *pgxpool.Pool
	audit   SettlementAudit
}

// NewSettlements wires the state machine.
func NewSettlements(pool *pgxpool.Pool, arrears ArrearsStore, audit SettlementAudit) *Settlements {
	return &Settlements{
		repo:    repo.NewSettlementRepository(pool),
		ledger:  repo.NewLedgerRepository(pool),
		arrears: arrears,
		pool:    pool,
		audit:   audit,
	}
}

// CollectResult reports what the collect actually recovered.
type CollectResult struct {
	UsageLogID int64
	UserID     int64
	Collected  float64 // what was recovered (partial when the balance ran out)
	Shortfall  float64 // what the admin must handle separately (改余额/再追缴)
}

// Collect advances one failed settlement to collected (design 3.4): the
// deduct is min(cost, locked balance) — 尽力追缴 — and the adjust ledger row
// carries usage_log_id + remark「欠费追缴 req_… (部分追缴 x/y)」 so the flow
// page joins the request directly. A row that already left failed is 40900.
func (s *Settlements) Collect(ctx context.Context, adminID, usageLogID int64) (CollectResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CollectResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row, err := s.repo.FailedTx(ctx, tx, usageLogID, repo.SettlementCollected)
	if errors.Is(err, repo.ErrSettlementConflict) {
		return CollectResult{}, apperr.New(apperr.CodeConflict).
			WithMessage("该欠费记录已处理").WithCause(err)
	}
	if err != nil {
		return CollectResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	// Lock the balance before the arithmetic: a concurrent consume must not
	// slip between the read and the deduct.
	balance, err := s.repo.BalanceForUpdateTx(ctx, tx, row.UserID)
	if err != nil {
		return CollectResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	collected := row.Cost
	if balance < collected {
		collected = balance
	}

	var balanceAfter float64
	if collected > 0 {
		balanceAfter, err = s.repo.DeductTx(ctx, tx, row.UserID, collected)
		if err != nil {
			return CollectResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
		}
		remark := fmt.Sprintf("欠费追缴 %s", row.RequestID)
		if collected < row.Cost {
			remark = fmt.Sprintf("欠费追缴 %s (部分追缴 %.6f/%.6f)", row.RequestID, collected, row.Cost)
		}
		if err := s.ledger.InsertAdjustTx(ctx, tx, row.UserID, usageLogID, -collected, balanceAfter, remark); err != nil {
			return CollectResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return CollectResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	s.trail(ctx, adminID, "settlement.collect", usageLogID, map[string]any{
		"user_id": row.UserID, "collected": collected, "cost": row.Cost,
	})
	if err := s.maybeClearArrears(ctx, row.UserID); err != nil {
		// The state advanced; a failed flag cleanup is the TTL-free gate's
		// downside — surface it loudly but keep the result.
		return CollectResult{UsageLogID: usageLogID, UserID: row.UserID, Collected: collected, Shortfall: row.Cost - collected},
			fmt.Errorf("billing: clear arrears: %w", err)
	}
	return CollectResult{UsageLogID: usageLogID, UserID: row.UserID, Collected: collected, Shortfall: row.Cost - collected}, nil
}

// Waive excuses one failed settlement with a mandatory reason (审计留痕);
// no money moves and the arrears gate clears with the same last-row rule.
func (s *Settlements) Waive(ctx context.Context, adminID, usageLogID int64, reason string) error {
	if reason == "" {
		return apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：reason").WithCause(errors.New("waive reason is required"))
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row, err := s.repo.FailedTx(ctx, tx, usageLogID, repo.SettlementWaived)
	if errors.Is(err, repo.ErrSettlementConflict) {
		return apperr.New(apperr.CodeConflict).
			WithMessage("该欠费记录已处理").WithCause(err)
	}
	if err != nil {
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}

	s.trail(ctx, adminID, "settlement.waive", usageLogID, map[string]any{
		"user_id": row.UserID, "cost": row.Cost, "reason": reason,
	})
	if err := s.maybeClearArrears(ctx, row.UserID); err != nil {
		return fmt.Errorf("billing: clear arrears: %w", err)
	}
	return nil
}

// List returns the settlement page (design 5.3) as repo rows — the handler
// serializes through contract.SettlementRow. orderBy is the sort whitelist
// literal ("" = default id ordering).
func (s *Settlements) List(ctx context.Context, status, orderBy string, page, pageSize int) (contract.Page[repo.SettlementRow], error) {
	if page < 1 || pageSize < 1 || pageSize > 100 {
		return contract.Page[repo.SettlementRow]{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：page/page_size")
	}
	rows, total, err := s.repo.List(ctx, status, orderBy, pageSize, (page-1)*pageSize)
	if err != nil {
		return contract.Page[repo.SettlementRow]{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return contract.Page[repo.SettlementRow]{Items: rows, Total: total, Page: page, PageSize: pageSize}, nil
}

// maybeClearArrears drops the gate flag when the user has no failed rows
// left — the 状态机闭环 of design 3.4.
func (s *Settlements) maybeClearArrears(ctx context.Context, userID int64) error {
	if s.arrears == nil {
		return nil
	}
	remaining, err := s.repo.CountFailed(ctx, userID)
	if err != nil {
		return err
	}
	if remaining > 0 {
		return nil
	}
	return s.arrears.ClearArrears(ctx, userID)
}

// trail is the nil-safe audit writer; Detail is serialized when passed
// (audit R1) and failures never break the operation.
func (s *Settlements) trail(ctx context.Context, adminID int64, action string, targetID int64, detail any) {
	if s.audit == nil {
		return
	}
	input := repo.AuditInput{AdminID: adminID, Action: action, TargetType: "usage_logs", TargetID: targetID}
	if detail != nil {
		if raw, err := json.Marshal(detail); err != nil {
			slog.Warn("billing: audit detail marshal failed", "action", action, "error", err)
		} else {
			input.Detail = raw
		}
	}
	if err := s.audit.Write(ctx, input); err != nil {
		slog.Warn("billing: audit write failed", "action", action, "error", err)
	}
}
