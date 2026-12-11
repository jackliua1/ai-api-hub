package repo

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// UserPanelRepository: the user-side reads of design section 5.2 — 我的用量
// 聚合、流水、请求明细。Everything is scoped by user_id; the projection
// strips the operations-only columns (5.6 用户端裁剪).
type UserPanelRepository struct {
	pool *pgxpool.Pool
}

// NewUserPanelRepository binds the repository.
func NewUserPanelRepository(pool *pgxpool.Pool) *UserPanelRepository {
	return &UserPanelRepository{pool: pool}
}

// UserUsage groups the caller's usage: day|model|key (design 5.2).
func (r *UserPanelRepository) UserUsage(ctx context.Context, userID int64, group, range_ string) ([]StatsRow, error) {
	var groupExpr, join string
	switch group {
	case "day", "":
		groupExpr = "to_char(date_trunc('day', u.created_at), 'YYYY-MM-DD')"
	case "model":
		groupExpr = "u.model"
	case "key":
		groupExpr = "u.api_key_id"
		join = " LEFT JOIN api_keys k ON k.id = u.api_key_id"
	default:
		return nil, fmt.Errorf("repo: unknown usage group %q", group)
	}

	args := []any{userID}
	where := fmt.Sprintf(" WHERE u.user_id = $1") + rangeClause("u.created_at", range_, &args)

	keyColumns := ""
	groupBy := "GROUP BY dim"
	if group == "key" {
		keyColumns = "k.name, k.key_prefix,"
		groupBy = "GROUP BY dim, k.name, k.key_prefix"
	}
	query := `
		SELECT ` + groupExpr + ` AS dim,
		       ` + keyColumns + `
		       count(*),
		       count(*) FILTER (WHERE u.status = 'error'),
		       COALESCE(SUM(u.prompt_tokens), 0),
		       COALESCE(SUM(u.completion_tokens), 0),
		       COALESCE(SUM(u.cost), 0)
		FROM usage_logs u` + join + where + `
		` + groupBy + `
		ORDER BY dim DESC
		LIMIT 200`

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("repo: user usage: %w", err)
	}
	defer rows.Close()

	out := []StatsRow{}
	for rows.Next() {
		var row StatsRow
		var dim any
		var keyName, keyPrefix *string
		if group == "key" {
			if err := rows.Scan(&dim, &keyName, &keyPrefix, &row.Calls, &row.FailedCalls,
				&row.PromptTokens, &row.CompletionTokens, &row.Cost); err != nil {
				return nil, fmt.Errorf("repo: scan user usage: %w", err)
			}
			row.KeyName, row.KeyPrefix = keyName, keyPrefix
		} else if err := rows.Scan(&dim, &row.Calls, &row.FailedCalls, &row.PromptTokens,
			&row.CompletionTokens, &row.Cost); err != nil {
			return nil, fmt.Errorf("repo: scan user usage: %w", err)
		}
		assignDimension(&row, groupOrModel(group), dim)

		out = append(out, row)
	}
	return out, rows.Err()
}

func groupOrModel(group string) string {
	if group == "key" {
		return "key"
	}
	return group
}

// UserTransactionsRow is the joined ledger row (5.6: order_no/request_id 为
// join 展示列).
type UserTransactionsRow struct {
	ID           int64
	Type         string
	Amount       float64
	BalanceAfter float64
	Remark       *string
	OrderID      *int64
	OrderNo      *string
	UsageLogID   *int64
	RequestID    *string
	CreatedAt    string
}

// UserTransactions lists the caller's ledger with the join display columns.
func (r *UserPanelRepository) UserTransactions(ctx context.Context, userID int64, typeFilter, range_ string, limit, offset int) ([]UserTransactionsRow, int, error) {
	where := " WHERE t.user_id = $1"
	args := []any{userID}
	if typeFilter != "" {
		where += fmt.Sprintf(" AND t.type = $%d", len(args)+1)
		args = append(args, typeFilter)
	}
	where += rangeClause("t.created_at", range_, &args)

	var total int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM transactions t`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("repo: count user transactions: %w", err)
	}

	query := `
		SELECT t.id, t.type, t.amount, t.balance_after, t.remark,
		       t.order_id, o.order_no, t.usage_log_id, u.request_id,
		       to_char(t.created_at, 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')
		FROM transactions t
		LEFT JOIN orders o ON o.id = t.order_id
		LEFT JOIN usage_logs u ON u.id = t.usage_log_id` +
		where + fmt.Sprintf(" ORDER BY t.id DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, limit, offset)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("repo: user transactions: %w", err)
	}
	defer rows.Close()

	out := []UserTransactionsRow{}
	for rows.Next() {
		var row UserTransactionsRow
		if err := rows.Scan(&row.ID, &row.Type, &row.Amount, &row.BalanceAfter, &row.Remark,
			&row.OrderID, &row.OrderNo, &row.UsageLogID, &row.RequestID, &row.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("repo: scan user transaction: %w", err)
		}
		out = append(out, row)
	}
	return out, total, rows.Err()
}

// UserRequestRow is the user-side request detail: platform model + usage +
// settlement only (5.6 用户端裁剪: 无供应商/渠道/上游模型/进货价).
type UserRequestRow struct {
	RequestID        string
	CreatedAt        string
	Model            string
	PromptTokens     int
	CompletionTokens int
	PriceMultiplier  float64
	RuleLabel        *string
	Cost             float64
	Status           string
	Settlement       *string
	RetryCount       int
	APIKeyID         *int64
	KeyPrefix        *string
	KeyName          *string
	LatencyMs        int
}

// UserRequests lists the caller's request details with the per-key filters.
func (r *UserPanelRepository) UserRequests(ctx context.Context, userID int64, apiKeyID int64, model, status, range_ string, limit, offset int) ([]UserRequestRow, int, error) {
	where := " WHERE u.user_id = $1"
	args := []any{userID}
	if apiKeyID > 0 {
		where += fmt.Sprintf(" AND u.api_key_id = $%d", len(args)+1)
		args = append(args, apiKeyID)
	}
	if model != "" {
		where += fmt.Sprintf(" AND u.model = $%d", len(args)+1)
		args = append(args, model)
	}
	if status != "" {
		where += fmt.Sprintf(" AND u.status = $%d", len(args)+1)
		args = append(args, status)
	}
	where += rangeClause("u.created_at", range_, &args)

	var total int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM usage_logs u`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("repo: count user requests: %w", err)
	}

	query := `
		SELECT u.request_id,
		       to_char(u.created_at, 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),
		       u.model, u.prompt_tokens, u.completion_tokens,
		       u.price_multiplier, u.cost, u.status, u.settlement,
		       CASE WHEN jsonb_typeof(u.attempts) = 'array' THEN jsonb_array_length(u.attempts) ELSE 0 END,
		       u.price_snapshot->>'rule_label', u.api_key_id, k.key_prefix, k.name, u.latency_ms
		FROM usage_logs u
		LEFT JOIN api_keys k ON k.id = u.api_key_id` +
		where + fmt.Sprintf(" ORDER BY u.id DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, limit, offset)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("repo: user requests: %w", err)
	}
	defer rows.Close()

	out := []UserRequestRow{}
	for rows.Next() {
		var row UserRequestRow
		if err := rows.Scan(&row.RequestID, &row.CreatedAt, &row.Model, &row.PromptTokens,
			&row.CompletionTokens, &row.PriceMultiplier, &row.Cost, &row.Status,
			&row.Settlement, &row.RetryCount, &row.RuleLabel, &row.APIKeyID,
			&row.KeyPrefix, &row.KeyName, &row.LatencyMs); err != nil {
			return nil, 0, fmt.Errorf("repo: scan user request: %w", err)
		}
		out = append(out, row)
	}
	return out, total, rows.Err()
}

// compile anchors.
var (
	_ = errors.New
	_ = pgx.ErrNoRows
)
