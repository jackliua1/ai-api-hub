package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// M3 query repositories: audit-log search and the admin request retrieval
// (design 5.3). Both are read-only, filter + page, and reuse the indexes of
// migration 0002.

// AuditRow is one audit-log list row (4.10 + 5.3).
type AuditRow struct {
	ID         int64
	AdminID    int64
	AdminName  string
	Action     string
	TargetType *string
	TargetID   *int64
	Detail     []byte
	IP         *string
	CreatedAt  time.Time
}

// AuditQueryRepository reads audit_logs (append-only; no write methods).
type AuditQueryRepository struct {
	pool *pgxpool.Pool
}

// NewAuditQueryRepository binds the repository.
func NewAuditQueryRepository(pool *pgxpool.Pool) *AuditQueryRepository {
	return &AuditQueryRepository{pool: pool}
}

// Search filters audit rows: admin (id), action prefix, q (target fuzzy via
// action/detail text), and a 7d|30d range. orderBy is the sort whitelist
// literal ("" = default id ordering).
func (r *AuditQueryRepository) Search(ctx context.Context, adminID int64, action, q, range_, orderBy string, limit, offset int) ([]AuditRow, int, error) {
	where := " WHERE 1=1"
	args := []any{}
	if adminID > 0 {
		where += fmt.Sprintf(" AND a.admin_id = $%d", len(args)+1)
		args = append(args, adminID)
	}
	if action != "" {
		where += fmt.Sprintf(" AND a.action ILIKE $%d", len(args)+1)
		args = append(args, action+"%")
	}
	if q != "" {
		where += fmt.Sprintf(" AND (a.detail::text ILIKE $%d OR a.action ILIKE $%d)", len(args)+1, len(args)+1)
		args = append(args, "%"+q+"%")
	}
	switch range_ {
	case "7d":
		where += " AND a.created_at >= now() - interval '7 days'"
	case "30d":
		where += " AND a.created_at >= now() - interval '30 days'"
	}

	var total int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM audit_logs a`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("repo: count audit logs: %w", err)
	}

	query := `
		SELECT a.id, a.admin_id, u.username, a.action, a.target_type, a.target_id,
		       COALESCE(a.detail, 'null'::jsonb), a.ip, a.created_at
		FROM audit_logs a
		JOIN users u ON u.id = a.admin_id` +
		where + adminOrderClause(orderBy, "a.id DESC") + fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, limit, offset)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("repo: search audit logs: %w", err)
	}
	defer rows.Close()

	out := []AuditRow{}
	for rows.Next() {
		var row AuditRow
		if err := rows.Scan(&row.ID, &row.AdminID, &row.AdminName, &row.Action,
			&row.TargetType, &row.TargetID, &row.Detail, &row.IP, &row.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("repo: scan audit row: %w", err)
		}
		out = append(out, row)
	}
	return out, total, rows.Err()
}

// RequestSearchRow is the admin request-retrieval row: everything 5.6 gives
// the admin side, joined from usage_logs.
type RequestSearchRow struct {
	ID               int64
	RequestID        string
	CreatedAt        time.Time
	UserID           int64
	Username         string
	APIKeyID         *int64
	KeyPrefix        *string
	KeyName          *string
	ProviderID       *int64
	ProviderName     *string
	ChannelID        *int64
	ChannelName      *string
	Model            string
	UpstreamModel    *string
	Attempts         []byte
	PriceSnapshot    []byte
	Stream           bool
	PromptTokens     int
	CompletionTokens int
	UsageSource      string
	Cost             float64
	UpstreamCost     float64
	Profit           float64
	PriceMultiplier  float64
	Settlement       *string
	Status           string
	ErrorMsg         *string
	LatencyMs        int
}

// RequestSearchRepository reads usage_logs for the 请求检索 page.
type RequestSearchRepository struct {
	pool *pgxpool.Pool
}

// NewRequestSearchRepository binds the repository.
func NewRequestSearchRepository(pool *pgxpool.Pool) *RequestSearchRepository {
	return &RequestSearchRepository{pool: pool}
}

// Search filters per design 5.3: q (request_id/key_prefix/username 模糊),
// request_id exact, user/api_key/model/provider/channel exact, status
// ok|error, settlement (failed 等), and a 7d|30d range. f.OrderBy is the sort
// whitelist literal ("" = default id ordering).
func (r *RequestSearchRepository) Search(ctx context.Context, f RequestFilter, limit, offset int) ([]RequestSearchRow, int, error) {
	where := " WHERE 1=1"
	args := []any{}
	if f.Q != "" {
		where += fmt.Sprintf(` AND (u.request_id ILIKE $%d OR k.key_prefix ILIKE $%d OR u2.username ILIKE $%d)`,
			len(args)+1, len(args)+1, len(args)+1)
		args = append(args, "%"+f.Q+"%")
	}
	if f.RequestID != "" {
		where += fmt.Sprintf(" AND u.request_id = $%d", len(args)+1)
		args = append(args, f.RequestID)
	}
	if f.UserID > 0 {
		where += fmt.Sprintf(" AND u.user_id = $%d", len(args)+1)
		args = append(args, f.UserID)
	}
	if f.APIKeyID > 0 {
		where += fmt.Sprintf(" AND u.api_key_id = $%d", len(args)+1)
		args = append(args, f.APIKeyID)
	}
	if f.Model != "" {
		where += fmt.Sprintf(" AND u.model = $%d", len(args)+1)
		args = append(args, f.Model)
	}
	if f.ProviderID > 0 {
		where += fmt.Sprintf(" AND u.provider_id = $%d", len(args)+1)
		args = append(args, f.ProviderID)
	}
	if f.ChannelID > 0 {
		where += fmt.Sprintf(" AND u.channel_id = $%d", len(args)+1)
		args = append(args, f.ChannelID)
	}
	if f.Status != "" {
		where += fmt.Sprintf(" AND u.status = $%d", len(args)+1)
		args = append(args, f.Status)
	}
	if f.Settlement != "" {
		if f.Settlement == "none" {
			where += " AND u.settlement IS NULL"
		} else {
			where += fmt.Sprintf(" AND u.settlement = $%d", len(args)+1)
			args = append(args, f.Settlement)
		}
	}
	switch f.Range {
	case "7d":
		where += " AND u.created_at >= now() - interval '7 days'"
	case "30d":
		where += " AND u.created_at >= now() - interval '30 days'"
	}

	const from = ` FROM usage_logs u
		JOIN users u2 ON u2.id = u.user_id
		LEFT JOIN api_keys k ON k.id = u.api_key_id`
	var total int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*)`+from+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("repo: count requests: %w", err)
	}

	query := `
		SELECT u.id, u.request_id, u.created_at, u.user_id, u2.username,
		       u.api_key_id, k.key_prefix, k.name,
		       u.provider_id, p.name, u.channel_id, ch.name,
		       u.model, u.upstream_model, COALESCE(u.attempts, 'null'::jsonb),
		       COALESCE(u.price_snapshot, 'null'::jsonb), u.stream,
		       u.prompt_tokens, u.completion_tokens, u.usage_source,
		       u.cost, u.upstream_cost, u.profit, u.price_multiplier,
		       u.settlement, u.status, u.error_msg, u.latency_ms` + from + `
		LEFT JOIN providers p ON p.id = u.provider_id
		LEFT JOIN channels ch ON ch.id = u.channel_id` +
		where + adminOrderClause(f.OrderBy, "u.id DESC") + fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, limit, offset)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("repo: search requests: %w", err)
	}
	defer rows.Close()

	out := []RequestSearchRow{}
	for rows.Next() {
		var row RequestSearchRow
		if err := rows.Scan(
			&row.ID, &row.RequestID, &row.CreatedAt, &row.UserID, &row.Username,
			&row.APIKeyID, &row.KeyPrefix, &row.KeyName,
			&row.ProviderID, &row.ProviderName, &row.ChannelID, &row.ChannelName,
			&row.Model, &row.UpstreamModel, &row.Attempts, &row.PriceSnapshot,
			&row.Stream, &row.PromptTokens, &row.CompletionTokens, &row.UsageSource,
			&row.Cost, &row.UpstreamCost, &row.Profit, &row.PriceMultiplier,
			&row.Settlement, &row.Status, &row.ErrorMsg, &row.LatencyMs,
		); err != nil {
			return nil, 0, fmt.Errorf("repo: scan request row: %w", err)
		}
		out = append(out, row)
	}
	return out, total, rows.Err()
}

// RequestFilter is the 请求检索 filter set.
type RequestFilter struct {
	Q          string
	RequestID  string
	UserID     int64
	APIKeyID   int64
	Model      string
	ProviderID int64
	ChannelID  int64
	Status     string
	Settlement string
	Range      string
	// OrderBy is the sort whitelist literal built by the admin handler ("" =
	// default id ordering); never raw user text.
	OrderBy string
}

// compile anchors: pgx stays for the error mapping when readers evolve.
var _ = errors.Is
var _ = pgx.ErrNoRows
