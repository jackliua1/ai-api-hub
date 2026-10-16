package repo

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// AuditInput is one admin operation trail row (design section 4.10): action
// uses 资源.动作 naming (provider.create, channel.update, price.update, …)
// and detail carries the before/after diff as JSON.
type AuditInput struct {
	AdminID    int64
	Action     string
	TargetType string
	TargetID   int64 // 0 = NULL
	Detail     []byte
	IP         string
}

// AuditRepository writes audit_logs. It is append-only by contract — the
// query side (GET /audit-logs) arrives with M3.
type AuditRepository struct {
	pool *pgxpool.Pool
}

// NewAuditRepository binds the repository to a connection pool.
func NewAuditRepository(pool *pgxpool.Pool) *AuditRepository {
	return &AuditRepository{pool: pool}
}

// Write appends one trail row. The audit trail must never break the business
// request it records: callers wrap this and log failures, so the error
// return exists for them, and the insert itself is fire-and-forget safe.
func (r *AuditRepository) Write(ctx context.Context, in AuditInput) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO audit_logs (admin_id, action, target_type, target_id, detail, ip)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		in.AdminID, in.Action, nn(in.TargetType), nn64(in.TargetID), in.Detail, nn(in.IP))
	if err != nil {
		return fmt.Errorf("repo: write audit log: %w", err)
	}
	return nil
}
