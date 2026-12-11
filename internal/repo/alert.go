package repo

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// AlertRow is one row of the admin alerts list (design 4.13/5.3): the row
// carries the dedup pair 首次 created_at / 最近 last_seen_at and the nullable
// resolution timestamp, so the page can render both columns without a join.
type AlertRow struct {
	ID         int64
	Level      string
	SourceType string
	SourceID   *int64
	Message    string
	Status     string
	LastSeenAt time.Time
	CreatedAt  time.Time
	ResolvedAt *time.Time
}

// AlertFilter is the /alerts filter set: status open|resolved|all (empty =
// open, the dashboard red-badge default), level info|warning|critical
// (optional), q message fuzzy (optional). OrderBy is the sort whitelist
// literal built by the admin handler ("" = default id ordering); never raw
// user text.
type AlertFilter struct {
	Status  string
	Level   string
	Q       string
	OrderBy string
}

// AlertRepository writes alerts (design section 4.13). The dedup key is
// (source_type, source_id, level): an already-open duplicate only refreshes
// last_seen_at and the message, so a flapping channel cannot flood the list
// (首次 = created_at / 最近 = last_seen_at).
type AlertRepository struct {
	pool *pgxpool.Pool
}

// NewAlertRepository binds the repository to a connection pool.
func NewAlertRepository(pool *pgxpool.Pool) *AlertRepository {
	return &AlertRepository{pool: pool}
}

// UpsertOpen raises (or refreshes) one open alert. Resolve (scheduler and
// POST /alerts/:id/resolve) and the admin list below are the read/write
// paths over the same table.
func (r *AlertRepository) UpsertOpen(ctx context.Context, sourceType string, sourceID int64, level, message string) error {
	// One CTE: refresh the open duplicate if present, insert otherwise.
	_, err := r.pool.Exec(ctx, `
		WITH updated AS (
			UPDATE alerts SET last_seen_at = now(), message = $4
			WHERE source_type = $2 AND source_id = $3 AND level = $1 AND status = 'open'
			RETURNING 1
		)
		INSERT INTO alerts (level, source_type, source_id, message, status)
		SELECT $1, $2, $3, $4, 'open'
		WHERE NOT EXISTS (SELECT 1 FROM updated)`,
		level, sourceType, sourceID, message)
	if err != nil {
		return fmt.Errorf("repo: upsert open alert: %w", err)
	}
	return nil
}

// Resolve closes one open alert (design 4.13 手动 resolve). The returned bool
// tells the caller whether this call did the flip:
//
//	(true, nil)         the open row became resolved now
//	(false, nil)        the row was already resolved — idempotent repeat
//	(false, ErrNotFound) no alert with this id exists
//
// The distinction is what makes the admin endpoint safe to retry (double
// click, flaky network, two operators): a repeat answers success like any
// other no-op write, but without a second audit trail row, while a wrong id
// is still a 404. UpsertOpen only re-raises on status='open', so a repeat can
// never silently reopen anything.
func (r *AlertRepository) Resolve(ctx context.Context, id int64) (bool, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE alerts SET status = 'resolved', resolved_at = now()
		WHERE id = $1 AND status = 'open'`, id)
	if err != nil {
		return false, fmt.Errorf("repo: resolve alert %d: %w", id, err)
	}
	if tag.RowsAffected() == 1 {
		return true, nil
	}
	// Zero rows: a missing id and an already-resolved row are different
	// outcomes for the caller — one EXISTS disambiguates. Any surviving row
	// answers the idempotent no-op (false, nil): alerts only ever move
	// open → resolved, so an existing non-affected row means this call did
	// not flip anything.
	var exists bool
	err = r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM alerts WHERE id = $1)`, id).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("repo: resolve alert %d lookup: %w", id, err)
	}
	if !exists {
		return false, fmt.Errorf("repo: resolve alert %d: %w", id, ErrNotFound)
	}
	return false, nil
}

// List returns one page of alerts for GET /api/admin/alerts (design 5.3):
// status default open (the badge's red rows), level exact, q fuzzy over the
// message. orderBy is the whitelist literal from the handler's sort parser;
// the id tiebreaker keeps pages deterministic — and the default id DESC
// ordering shows the newest alert first, which the dashboard list expects.
func (r *AlertRepository) List(ctx context.Context, filter AlertFilter, limit, offset int) ([]AlertRow, int, error) {
	where := " WHERE 1=1"
	args := []any{}
	switch filter.Status {
	case "":
		fallthrough
	case "open":
		where += fmt.Sprintf(" AND a.status = $%d", len(args)+1)
		args = append(args, "open")
	case "resolved":
		where += fmt.Sprintf(" AND a.status = $%d", len(args)+1)
		args = append(args, "resolved")
	case "all":
		// no filter
	default:
		return nil, 0, fmt.Errorf("repo: unknown alert status filter %q", filter.Status)
	}
	if filter.Level != "" {
		where += fmt.Sprintf(" AND a.level = $%d", len(args)+1)
		args = append(args, filter.Level)
	}
	if filter.Q != "" {
		where += fmt.Sprintf(" AND a.message ILIKE $%d", len(args)+1)
		args = append(args, "%"+filter.Q+"%")
	}

	var total int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM alerts a`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("repo: count alerts: %w", err)
	}

	query := `
		SELECT a.id, a.level, a.source_type, a.source_id, a.message, a.status,
		       a.last_seen_at, a.created_at, a.resolved_at
		FROM alerts a` +
		where + adminOrderClause(filter.OrderBy, "a.id DESC") +
		fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, limit, offset)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("repo: list alerts: %w", err)
	}
	defer rows.Close()

	out := []AlertRow{}
	for rows.Next() {
		var row AlertRow
		if err := rows.Scan(&row.ID, &row.Level, &row.SourceType, &row.SourceID,
			&row.Message, &row.Status, &row.LastSeenAt, &row.CreatedAt, &row.ResolvedAt); err != nil {
			return nil, 0, fmt.Errorf("repo: scan alert row: %w", err)
		}
		out = append(out, row)
	}
	return out, total, rows.Err()
}
