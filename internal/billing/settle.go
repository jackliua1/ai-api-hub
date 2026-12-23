// settle.go: the settlement engine of design section 3.4 — steps 3 through 7
// of one call's billing timeline, glued together with the exact ordering the
// design mandates:
//
//	one tx { atomic deduct (balance >= cost) → usage_logs → transactions }
//	→ commit → release the freeze
//
// The release strictly follows the commit: freeing first would open a window
// where balance is already reduced but frozen already cleared, letting a
// concurrent request misread the precheck. On the settlement-failed branch
// (streaming already delivered, deduct lost the race) usage_logs is the only
// row — no transactions, balance untouched, arrears flag set — and the
// freeze is still released, because a leaked freeze would strangle the
// user's next prechecks.
package billing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"strconv"

	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/repo"
)

// arrearsKeyPrefix holds the hard gate of design 3.4: user_arrears:{uid} is
// set (no TTL) the moment a settlement fails, and only collect/waive (M3)
// clears it.
const arrearsKeyPrefix = "user_arrears:"

func arrearsKey(uid int64) string { return arrearsKeyPrefix + strconv.FormatInt(uid, 10) }

// SettleInput carries everything one settlement needs: identity, call shape,
// the frozen prices, and the freeze amount to release afterwards.
type SettleInput struct {
	UserID    int64
	KeyID     int64
	RequestID string
	ClientIP  string

	Model            string
	UpstreamModel    string
	ChannelID        int64
	ProviderID       int64
	Attempts         []repo.Attempt
	Stream           bool
	PromptTokens     int
	CompletionTokens int
	UsageSource      string // precise / estimated; "" = precise
	FinishReason     string
	LatencyMs        int

	// Frozen pricing (design 4.9 price_snapshot): what the request arrived with.
	InputSale      float64
	OutputSale     float64
	InputCost      float64
	OutputCost     float64
	SaleMultiplier float64 // 0 = 1
	CostMultiplier float64 // 0 = 1
	RuleLabel      *string

	// Estimate is the freeze amount to release once the tx commits.
	Estimate float64
}

// SettleStatus is the outcome of one settlement attempt.
type SettleStatus string

const (
	Settled SettleStatus = "settled" // money moved, ledger row written
	Failed  SettleStatus = "failed"  // deduct lost the race after delivery; arrears marked
)

// SettleResult reports what happened and the numbers the caller (SSE tail,
// logs) may surface.
type SettleResult struct {
	Status       SettleStatus
	Cost         float64
	BalanceAfter float64
	UsageLogID   int64
}

// ArrearsStore marks and clears the hard gate of design 3.4; the Redis
// implementation is RedisArrearsStore below. Clear is the collect/waive
// side of the state machine (M3 settlements).
type ArrearsStore interface {
	MarkArrears(ctx context.Context, uid int64) error
	ClearArrears(ctx context.Context, uid int64) error
}

// RedisArrearsStore sets user_arrears:{uid} without a TTL.
type RedisArrearsStore struct {
	rdb *redis.Client
}

// NewRedisArrearsStore builds the marker.
func NewRedisArrearsStore(rdb *redis.Client) *RedisArrearsStore {
	return &RedisArrearsStore{rdb: rdb}
}

// MarkArrears sets the flag; collect/waive (M3) clears it.
func (s *RedisArrearsStore) MarkArrears(ctx context.Context, uid int64) error {
	if s.rdb == nil {
		return errors.New("billing: arrears store needs a redis client")
	}
	if err := s.rdb.Set(ctx, arrearsKey(uid), 1, 0).Err(); err != nil {
		return fmt.Errorf("billing: mark arrears uid=%d: %w", uid, err)
	}
	return nil
}

// ClearArrears removes the gate flag (design 3.4: collect/waive 成功后 DEL).
func (s *RedisArrearsStore) ClearArrears(ctx context.Context, uid int64) error {
	if s.rdb == nil {
		return errors.New("billing: arrears store needs a redis client")
	}
	if err := s.rdb.Del(ctx, arrearsKey(uid)).Err(); err != nil {
		return fmt.Errorf("billing: clear arrears uid=%d: %w", uid, err)
	}
	return nil
}

// IsArrears reports whether the hard gate flag is set (the gateway
// authentication chain reads it before any balance check, design 3.4).
func (s *RedisArrearsStore) IsArrears(ctx context.Context, uid int64) (bool, error) {
	if s.rdb == nil {
		return false, errors.New("billing: arrears store needs a redis client")
	}
	n, err := s.rdb.Exists(ctx, arrearsKey(uid)).Result()
	if err != nil {
		return false, fmt.Errorf("billing: read arrears uid=%d: %w", uid, err)
	}
	return n > 0, nil
}

// Settler executes settlements.
type Settler struct {
	pool    *pgxpool.Pool
	usage   *repo.UsageLogRepository
	ledger  *repo.LedgerRepository
	users   *repo.UserRepository
	freezer *Freezer
	arrears ArrearsStore
}

// NewSettler wires the engine. freezer may be nil in tests that call
// RecordError only; SettleChat fails closed without it (releasing the freeze
// is part of the contract).
func NewSettler(pool *pgxpool.Pool, freezer *Freezer, arrears ArrearsStore) *Settler {
	return &Settler{
		pool:    pool,
		usage:   repo.NewUsageLogRepository(pool),
		ledger:  repo.NewLedgerRepository(pool),
		users:   repo.NewUserRepository(pool),
		freezer: freezer,
		arrears: arrears,
	}
}

// SettleChat runs steps 3–7 of design 3.4 for one completed call. The error
// return covers infrastructure failures (DB down); a lost deduct race is NOT
// a Go error — it is the Failed result with the arrears branch, because the
// call already happened.
func (s *Settler) SettleChat(ctx context.Context, in SettleInput) (SettleResult, error) {
	priced := ComputeCost(int64(in.PromptTokens), int64(in.CompletionTokens),
		in.InputSale, in.OutputSale, in.InputCost, in.OutputCost,
		normalizeMult(in.SaleMultiplier), normalizeMult(in.CostMultiplier))

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SettleResult{}, apperr.New(apperr.CodeInternal).WithCause(fmt.Errorf("billing: begin settle: %w", err))
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Atomic deduct (design 3.4 step 4): one statement, the CHECK
	// (balance >= 0) and the WHERE agree — a 0-row outcome means someone
	// spent first and this call cannot be paid.
	var balanceAfter float64
	err = tx.QueryRow(ctx, `
		UPDATE users SET balance = balance - $2, updated_at = now()
		WHERE id = $1 AND balance >= $2
		RETURNING balance`, in.UserID, priced.Cost).Scan(&balanceAfter)
	if errors.Is(err, pgx.ErrNoRows) {
		// Discard the aborted transaction BEFORE the failed branch opens its
		// own: holding one pool connection while asking for a second is how
		// a small pool deadlocks under concurrency.
		_ = tx.Rollback(ctx)
		return s.settleFailed(ctx, in, priced.Cost)
	}
	if err != nil {
		return SettleResult{}, apperr.New(apperr.CodeInternal).WithCause(fmt.Errorf("billing: atomic deduct: %w", err))
	}

	// usage_logs (step 6) inside the same tx — records and money land together.
	logID, err := s.insertUsageLog(ctx, tx, in, priced, &balanceAfter, repo.SettlementSettled)
	if err != nil {
		return SettleResult{}, err
	}
	// transactions (step 7) inside the same tx: the 4.8 invariant.
	remark := consumeRemark(in)
	if err := s.ledger.InsertConsumeTx(ctx, tx, in.UserID, logID, -priced.Cost, balanceAfter, remark); err != nil {
		return SettleResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	if err := tx.Commit(ctx); err != nil {
		return SettleResult{}, apperr.New(apperr.CodeInternal).WithCause(fmt.Errorf("billing: commit settle: %w", err))
	}

	// Step 5: release only after the commit. A release failure here is not
	// fatal to the result (the money moved) — it leaks a freeze that the TTL
	// backstop clears within 10 minutes. Log it and return the settled
	// result cleanly: result + error together made runBuffered drop an
	// already-paid-for body with a 500 (audit L1).
	if s.freezer != nil && in.Estimate > 0 {
		if rerr := s.freezer.Release(ctx, in.UserID, in.KeyID, in.Estimate); rerr != nil {
			slog.Error("billing: release freeze after commit",
				"user_id", in.UserID, "key_id", in.KeyID, "estimate", in.Estimate,
				"usage_log_id", logID, "error", rerr)
		}
	}
	return SettleResult{Status: Settled, Cost: priced.Cost, BalanceAfter: balanceAfter, UsageLogID: logID}, nil
}

// settleFailed runs the 既成事实 branch (design 3.4 结算失败处理) after the
// deduct found 0 rows: SettleChat's deferred Rollback discards the aborted
// transaction, this opens its own for the failed usage row.
func (s *Settler) settleFailed(ctx context.Context, in SettleInput, cost float64) (SettleResult, error) {
	balance, err := s.users.Balance(ctx, in.UserID)
	if err != nil {
		return SettleResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SettleResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	failed := repo.SettlementFailed
	logID, err := s.insertUsageLog(ctx, tx, in, Settlement{Cost: cost}, &balance, failed)
	if err != nil {
		return SettleResult{}, err
	}
	// No transactions row: the balance did not move (4.8 invariant).
	if err := tx.Commit(ctx); err != nil {
		return SettleResult{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}

	result := SettleResult{Status: Failed, Cost: cost, BalanceAfter: balance, UsageLogID: logID}
	if s.arrears != nil {
		if aerr := s.arrears.MarkArrears(ctx, in.UserID); aerr != nil {
			// The gate flag is what M3 operates on; a Redis outage here must
			// not lose the usage record — surface as a joined error.
			return result, fmt.Errorf("billing: mark arrears: %w", aerr)
		}
	}
	if s.freezer != nil && in.Estimate > 0 {
		if rerr := s.freezer.Release(ctx, in.UserID, in.KeyID, in.Estimate); rerr != nil {
			return result, fmt.Errorf("billing: release freeze after failed settle: %w", rerr)
		}
	}
	return result, nil
}

// RecordError writes the all-channels-failed row (design 3.2 错误计费口径):
// status=error, cost=0, no settlement, no transactions — but upstream_cost
// records what the failed attempts would have cost, and attempts preserves
// the trail. The caller releases the freeze; this method never touches Redis.
func (s *Settler) RecordError(ctx context.Context, in SettleInput, errMsg string) (int64, error) {
	if errMsg == "" {
		errMsg = "all channels failed"
	}
	if len(errMsg) > 512 {
		errMsg = errMsg[:512]
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	l := newUsageLog(in, Settlement{Cost: 0})
	l.Status = repo.UsageStatusError
	l.Settlement = nil
	l.ErrorMsg = errMsg
	logID, err := s.usage.InsertTx(ctx, tx, l)
	if err != nil {
		return 0, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return logID, nil
}

// insertUsageLog shares the row construction of both success and failed
// branches inside the caller's transaction.
func (s *Settler) insertUsageLog(ctx context.Context, tx pgx.Tx, in SettleInput, priced Settlement, balance *float64, settlement string) (int64, error) {
	l := newUsageLog(in, priced)
	set := settlement
	l.Settlement = &set
	if balance != nil {
		l.BalanceAtSettlement = balance
	}
	l.Status = repo.UsageStatusOK
	logID, err := s.usage.InsertTx(ctx, tx, l)
	if err != nil {
		return 0, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return logID, nil
}

// newUsageLog builds the row from the input; branch-specific fields are set
// by the callers.
func newUsageLog(in SettleInput, priced Settlement) repo.UsageLog {
	var snapshot *repo.PriceSnapshot
	if in.InputSale != 0 || in.OutputSale != 0 || in.InputCost != 0 || in.OutputCost != 0 {
		snapshot = &repo.PriceSnapshot{
			InputSale:  in.InputSale,
			OutputSale: in.OutputSale,
			InputCost:  in.InputCost,
			OutputCost: in.OutputCost,
			RuleLabel:  in.RuleLabel,
		}
	}
	upstream := in.UpstreamModel
	return repo.UsageLog{
		RequestID:        in.RequestID,
		UserID:           in.UserID,
		APIKeyID:         in.KeyID,
		ChannelID:        in.ChannelID,
		ProviderID:       in.ProviderID,
		Model:            in.Model,
		UpstreamModel:    upstream,
		Attempts:         in.Attempts,
		Stream:           in.Stream,
		PromptTokens:     in.PromptTokens,
		CompletionTokens: in.CompletionTokens,
		UsageSource:      in.UsageSource,
		Cost:             priced.Cost,
		UpstreamCost:     priced.UpstreamCost,
		Profit:           priced.Profit,
		PriceMultiplier:  normalizeMult(in.SaleMultiplier),
		PriceSnapshot:    snapshot,
		FinishReason:     in.FinishReason,
		ClientIP:         in.ClientIP,
		LatencyMs:        in.LatencyMs,
	}
}

// consumeRemark builds the ledger remark of design 3.4 step 7: the model
// name, plus 「模型 · ×m 规则名」 when a rule multiplied the call.
func consumeRemark(in SettleInput) string {
	if in.RuleLabel != nil && *in.RuleLabel != "" && normalizeMult(in.SaleMultiplier) != 1 {
		return fmt.Sprintf("%s · ×%g %s", in.Model, normalizeMult(in.SaleMultiplier), *in.RuleLabel)
	}
	return in.Model
}

func normalizeMult(m float64) float64 {
	if m == 0 {
		return 1
	}
	return m
}

// txKey exists so no one re-introduces cross-transaction state; the settle
// path keeps every branch's transaction local.
type txKey struct{}
