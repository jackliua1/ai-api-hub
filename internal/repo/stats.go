package repo

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Stats repositories of design section 3.7/5.3: SQL GROUP BY over usage_logs,
// leaning on the composite indexes of 0002 (no pre-aggregation in M3).

// StatsRow is one aggregate row: the dimension fields depend on the group,
// the metric set is fixed by design 5.6.
type StatsRow struct {
	// dimensions
	Date         *string
	Model        *string
	APIKeyID     *int64
	KeyPrefix    *string
	KeyName      *string
	UserID       *int64
	Username     *string
	ChannelID    *int64
	ChannelName  *string
	ProviderID   *int64
	ProviderName *string

	// metrics
	Calls            int64
	FailedCalls      int64
	PromptTokens     int64
	CompletionTokens int64
	Cost             float64
	UpstreamCost     float64
	Profit           float64
}

// StatsOverview is the single-day dashboard (design 5.3 /stats/overview)
// plus the real-time badge counters (侧栏红条).
type StatsOverview struct {
	StatsRow
	OpenAlerts        int `json:"open_alerts"`
	FailedSettlements int `json:"failed_settlements"`
	PendingOrders     int `json:"pending_orders"`
}

// StatsRepository answers the aggregate queries.
type StatsRepository struct {
	pool *pgxpool.Pool
}

// NewStatsRepository binds the repository.
func NewStatsRepository(pool *pgxpool.Pool) *StatsRepository {
	return &StatsRepository{pool: pool}
}

// rangeClause maps range=7d|30d to an interval on a trusted timestamp column.
// Empty or unsupported ranges add no filter.
func rangeClause(column, range_ string, args *[]any) string {
	switch range_ {
	case "7d":
		*args = append(*args, "7 days")
	case "30d":
		*args = append(*args, "30 days")
	default:
		return ""
	}
	return fmt.Sprintf(" AND %s >= now() - $%d::interval", column, len(*args))
}

// dateClause pins a single UTC day (the by-* endpoints accept date= OR range=).
func dateClause(date string, args *[]any) string {
	if date == "" {
		return ""
	}
	*args = append(*args, date)
	return fmt.Sprintf(" AND u.created_at >= $%d::date AND u.created_at < $%d::date + interval '1 day'", len(*args), len(*args))
}

// Overview aggregates one day (or today when date is empty) and loads the
// badge counters that never depend on the date.
func (r *StatsRepository) Overview(ctx context.Context, date string) (StatsOverview, error) {
	args := []any{}
	where := " WHERE 1=1" + dateClause(date, &args)

	overview := StatsOverview{}
	err := r.pool.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE u.status = 'error'),
		       COALESCE(SUM(u.prompt_tokens), 0),
		       COALESCE(SUM(u.completion_tokens), 0),
		       COALESCE(SUM(u.cost), 0),
		       COALESCE(SUM(u.upstream_cost), 0),
		       COALESCE(SUM(u.profit), 0)
		FROM usage_logs u`+where, args...).Scan(
		&overview.Calls, &overview.FailedCalls, &overview.PromptTokens,
		&overview.CompletionTokens, &overview.Cost, &overview.UpstreamCost, &overview.Profit)
	if err != nil {
		return StatsOverview{}, fmt.Errorf("repo: stats overview: %w", err)
	}

	if err := r.pool.QueryRow(ctx, `
		SELECT
		  (SELECT count(*) FROM alerts WHERE status = 'open'),
		  (SELECT count(*) FROM usage_logs WHERE settlement = 'failed'),
		  (SELECT count(*) FROM orders WHERE status = 'pending')`).
		Scan(&overview.OpenAlerts, &overview.FailedSettlements, &overview.PendingOrders); err != nil {
		return StatsOverview{}, fmt.Errorf("repo: stats badges: %w", err)
	}
	return overview, nil
}

// ByDimension groups by the given dimension over a date or range window.
// dimension ∈ day|model|user|channel|provider|key.
func (r *StatsRepository) ByDimension(ctx context.Context, dimension, date, range_ string) ([]StatsRow, error) {
	var groupExpr string
	join := ""
	orderBy := "COALESCE(SUM(u.cost), 0) DESC, dim ASC"
	switch dimension {
	case "day":
		groupExpr = "to_char(date_trunc('day', u.created_at), 'YYYY-MM-DD')"
		orderBy = "dim ASC"
	case "model":
		groupExpr = "u.model"
	case "user":
		groupExpr = "u.user_id"
		join = " JOIN users u2 ON u2.id = u.user_id"
	case "channel":
		groupExpr = "u.channel_id"
		join = " LEFT JOIN channels ch ON ch.id = u.channel_id"
	case "provider":
		groupExpr = "u.provider_id"
		join = " LEFT JOIN providers p ON p.id = u.provider_id"
	case "key":
		groupExpr = "u.api_key_id"
		join = " LEFT JOIN api_keys k ON k.id = u.api_key_id"
	default:
		return nil, fmt.Errorf("repo: unknown stats dimension %q", dimension)
	}

	args := []any{}
	where := " WHERE 1=1" + dateClause(date, &args) + rangeClause("u.created_at", range_, &args)

	query := `
		SELECT ` + groupExpr + ` AS dim,
		       count(*),
		       count(*) FILTER (WHERE u.status = 'error'),
		       COALESCE(SUM(u.prompt_tokens), 0),
		       COALESCE(SUM(u.completion_tokens), 0),
		       COALESCE(SUM(u.cost), 0),
		       COALESCE(SUM(u.upstream_cost), 0),
		       COALESCE(SUM(u.profit), 0)
		FROM usage_logs u` + join + where + `
		GROUP BY dim
		ORDER BY ` + orderBy + `
		LIMIT 500`

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("repo: stats by %s: %w", dimension, err)
	}
	defer rows.Close()

	out := []StatsRow{}
	for rows.Next() {
		var row StatsRow
		var dim any
		if err := rows.Scan(&dim, &row.Calls, &row.FailedCalls, &row.PromptTokens,
			&row.CompletionTokens, &row.Cost, &row.UpstreamCost, &row.Profit); err != nil {
			return nil, fmt.Errorf("repo: scan stats row: %w", err)
		}
		assignDimension(&row, dimension, dim)
		out = append(out, row)
	}
	return out, rows.Err()
}

// assignDimension copies the grouped dim value into the right DTO field and
// fills the human-readable companion columns where a join exists.
func assignDimension(row *StatsRow, dimension string, dim any) {
	switch dimension {
	case "day":
		v := dim.(string)
		row.Date = &v
	case "model":
		v := dim.(string)
		row.Model = &v
	case "user":
		if id, ok := dim.(int64); ok && id != 0 {
			row.UserID = &id
		}
	case "channel":
		if id, ok := dim.(int64); ok && id != 0 {
			row.ChannelID = &id
		}
	case "provider":
		if id, ok := dim.(int64); ok && id != 0 {
			row.ProviderID = &id
		}
	case "key":
		if id, ok := dim.(int64); ok && id != 0 {
			row.APIKeyID = &id
		}
	}
}

// FillNames backfills the display names for grouped rows in one round trip
// per dimension (the GROUP BY dims carry only ids).
func (r *StatsRepository) FillNames(ctx context.Context, rows []StatsRow, dimension string) error {
	ids := make([]int64, 0, len(rows))
	for i := range rows {
		switch dimension {
		case "user":
			if rows[i].UserID != nil {
				ids = append(ids, *rows[i].UserID)
			}
		case "channel":
			if rows[i].ChannelID != nil {
				ids = append(ids, *rows[i].ChannelID)
			}
		case "provider":
			if rows[i].ProviderID != nil {
				ids = append(ids, *rows[i].ProviderID)
			}
		case "key":
			if rows[i].APIKeyID != nil {
				ids = append(ids, *rows[i].APIKeyID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}

	table, nameCol := "", "name"
	switch dimension {
	case "user":
		table, nameCol = "users", "username"
	case "channel":
		table = "channels"
	case "provider":
		table = "providers"
	case "key":
		table, nameCol = "api_keys", "name"
	}
	nameExpr := nameCol
	if dimension == "key" {
		nameExpr = "name, key_prefix" // two columns for the key dimension
	}
	query := fmt.Sprintf(
		`SELECT id, %s FROM %s WHERE id = ANY($1::bigint[])`, nameExpr, table)
	rrows, err := r.pool.Query(ctx, query, ids)
	if err != nil {
		return fmt.Errorf("repo: fill names: %w", err)
	}
	defer rrows.Close()

	names := map[int64]string{}
	var prefixes map[int64]string
	if dimension == "key" {
		prefixes = map[int64]string{}
	}
	for rrows.Next() {
		var id int64
		var name string
		if dimension == "key" {
			var prefix string
			if err := rrows.Scan(&id, &name, &prefix); err != nil {
				return fmt.Errorf("repo: scan key name: %w", err)
			}
			prefixes[id] = prefix
		} else if err := rrows.Scan(&id, &name); err != nil {
			return fmt.Errorf("repo: scan name: %w", err)
		}
		names[id] = name
	}
	if err := rrows.Err(); err != nil {
		return err
	}

	for i := range rows {
		switch dimension {
		case "user":
			if rows[i].UserID != nil {
				v := names[*rows[i].UserID]
				rows[i].Username = &v
			}
		case "channel":
			if rows[i].ChannelID != nil {
				v := names[*rows[i].ChannelID]
				rows[i].ChannelName = &v
			}
		case "provider":
			if rows[i].ProviderID != nil {
				v := names[*rows[i].ProviderID]
				rows[i].ProviderName = &v
			}
		case "key":
			if rows[i].APIKeyID != nil {
				v := names[*rows[i].APIKeyID]
				rows[i].KeyName = &v
				if prefixes != nil {
					p := prefixes[*rows[i].APIKeyID]
					rows[i].KeyPrefix = &p
				}
			}
		}
	}
	return nil
}

// Availability24h is GET /api/status's availability: 1 − failed/calls over
// the last 24h platform-wide, 1 when no data (design 5.2).
func (r *StatsRepository) Availability24h(ctx context.Context) (float64, error) {
	var calls, failed int64
	err := r.pool.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE status = 'error')
		FROM usage_logs WHERE created_at >= now() - interval '24 hours'`).
		Scan(&calls, &failed)
	if err != nil {
		return 0, fmt.Errorf("repo: availability: %w", err)
	}
	if calls == 0 {
		return 1, nil
	}
	return 1 - float64(failed)/float64(calls), nil
}
