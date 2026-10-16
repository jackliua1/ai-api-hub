package repo

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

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

// UpsertOpen raises (or refreshes) one open alert. Queries (resolve, list)
// arrive with the M3 admin pages.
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
