package repo

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Usage log domain of design section 4.9 — the raw record of every call.
// Like the other domain values, the status strings mirror CHECK constraints
// because they are part of the API contract (list pages expose them).
const (
	UsageStatusOK    = "ok"
	UsageStatusError = "error"

	UsageSourcePrecise   = "precise"
	UsageSourceEstimated = "estimated"

	SettlementSettled   = "settled"
	SettlementFailed    = "failed"
	SettlementCollected = "collected"
	SettlementWaived    = "waived"
)

// Attempt is one entry of usage_logs.attempts (design 4.9): every channel a
// request tried, including the failures that triggered failover.
type Attempt struct {
	No            int     `json:"no"`
	ChannelID     int64   `json:"channel_id"`
	Provider      string  `json:"provider"`
	UpstreamModel string  `json:"upstream_model"`
	Status        string  `json:"status"` // ok / error
	Error         *string `json:"error,omitempty"`
	LatencyMs     int     `json:"latency_ms"`
}

// PriceSnapshot freezes the prices a request was billed with (design 4.9):
// after-the-fact price edits never rewrite history.
type PriceSnapshot struct {
	InputSale  float64 `json:"input_sale"`
	OutputSale float64 `json:"output_sale"`
	InputCost  float64 `json:"input_cost"`
	OutputCost float64 `json:"output_cost"`
	RuleLabel  *string `json:"rule_label,omitempty"`
}

// UsageLog is one row of usage_logs (design section 4.9). Zero-value IDs
// (ChannelID 0, ProviderID 0, APIKeyID 0) write NULL; empty pointers write
// NULL — the gateway sets them for error rows without a serving channel.
type UsageLog struct {
	RequestID           string
	UserID              int64
	APIKeyID            int64
	ChannelID           int64
	ProviderID          int64
	Model               string
	UpstreamModel       string
	Attempts            []Attempt
	Stream              bool
	PromptTokens        int
	CompletionTokens    int
	UsageSource         string
	Cost                float64
	UpstreamCost        float64
	Profit              float64
	PriceMultiplier     float64
	PriceSnapshot       *PriceSnapshot
	Settlement          *string
	BalanceAtSettlement *float64
	FinishReason        string
	ClientIP            string
	Status              string
	ErrorMsg            string
	LatencyMs           int
}

// UsageLogRepository writes usage_logs. Reads (search pages, stats) arrive
// in M3; the billing engine only needs the insert inside its transaction.
type UsageLogRepository struct {
	pool *pgxpool.Pool
}

// NewUsageLogRepository binds the repository to a connection pool.
func NewUsageLogRepository(pool *pgxpool.Pool) *UsageLogRepository {
	return &UsageLogRepository{pool: pool}
}

// InsertTx writes one usage log inside the caller's transaction — the
// billing engine's step 6 of design 3.4, so records and money land or roll
// back together. It returns the generated id (the settlement APIs key off it).
func (r *UsageLogRepository) InsertTx(ctx context.Context, tx pgx.Tx, l UsageLog) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO usage_logs (
			request_id, user_id, api_key_id, channel_id, provider_id,
			model, upstream_model, attempts, stream,
			prompt_tokens, completion_tokens, usage_source,
			cost, upstream_cost, profit, price_multiplier, price_snapshot,
			settlement, balance_at_settlement, finish_reason, client_ip,
			status, error_msg, latency_ms
		) VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9,
			$10, $11, $12,
			$13, $14, $15, $16, $17,
			$18, $19, $20, $21,
			$22, $23, $24
		)
		RETURNING id`,
		nn(l.RequestID), l.UserID, nn64(l.APIKeyID), nn64(l.ChannelID), nn64(l.ProviderID),
		l.Model, nn(l.UpstreamModel), l.Attempts, l.Stream,
		l.PromptTokens, l.CompletionTokens, nnOr(l.UsageSource, UsageSourcePrecise),
		l.Cost, l.UpstreamCost, l.Profit, nnOrF(l.PriceMultiplier, 1), l.PriceSnapshot,
		nnSettlement(l.Settlement), l.BalanceAtSettlement, nn(l.FinishReason), nn(l.ClientIP),
		l.Status, nn(l.ErrorMsg), l.LatencyMs,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("repo: insert usage log: %w", err)
	}
	return id, nil
}

// nullable helpers: Go zero values map to SQL NULL so callers never juggle
// pointers for "absent".
func nn(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nn64(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func nnOr(s, fallback string) any {
	if s == "" {
		return fallback
	}
	return s
}

func nnOrF(f, fallback float64) any {
	if f == 0 {
		return fallback
	}
	return f
}

// nnSettlement keeps an explicit NULL distinct from the empty string: a
// non-nil pointer to "" would violate the CHECK.
func nnSettlement(s *string) any {
	if s == nil || *s == "" {
		return nil
	}
	return *s
}
