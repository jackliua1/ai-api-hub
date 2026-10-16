package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PriceRule is one row of price_rules (design section 4.11) as stored; the
// billing domain view lives in internal/billing.
type PriceRule struct {
	ID             int64
	ModelName      string
	Label          *string
	StartTime      time.Time
	EndTime        time.Time
	Weekdays       []int16
	SaleMultiplier float64
	CostMultiplier float64
	EffectiveFrom  *time.Time
	EffectiveTo    *time.Time
	Status         string
}

// PriceRuleRepository reads price_rules. CRUD arrives with the M2 admin API
// (plan Task 16); the billing hot path only needs ActiveRules.
type PriceRuleRepository struct {
	pool *pgxpool.Pool
}

// NewPriceRuleRepository binds the repository to a connection pool.
func NewPriceRuleRepository(pool *pgxpool.Pool) *PriceRuleRepository {
	return &PriceRuleRepository{pool: pool}
}

// ActiveRules returns every status='on' rule. Date windows are applied at
// hit time (billing.HitMultiplier), not here, so a cached set stays valid
// across midnight without a refill (design 3.4: 30s Redis cache).
func (r *PriceRuleRepository) ActiveRules(ctx context.Context) ([]PriceRule, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, model_name, label, start_time, end_time, weekdays,
		       sale_multiplier, cost_multiplier, effective_from, effective_to, status
		FROM price_rules
		WHERE status = 'on'
		ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("repo: list active price rules: %w", err)
	}
	defer rows.Close()

	out := []PriceRule{}
	for rows.Next() {
		var p PriceRule
		if err := rows.Scan(
			&p.ID, &p.ModelName, &p.Label, &p.StartTime, &p.EndTime, &p.Weekdays,
			&p.SaleMultiplier, &p.CostMultiplier, &p.EffectiveFrom, &p.EffectiveTo, &p.Status,
		); err != nil {
			return nil, fmt.Errorf("repo: scan price rule: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Create inserts one rule (admin POST /price-rules).
func (r *PriceRuleRepository) Create(ctx context.Context, p PriceRule) (PriceRule, error) {
	var id int64
	err := r.pool.QueryRow(ctx, `
		INSERT INTO price_rules (model_name, label, start_time, end_time, weekdays,
		                         sale_multiplier, cost_multiplier, effective_from, effective_to, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id`,
		p.ModelName, p.Label, p.StartTime, p.EndTime, p.Weekdays,
		p.SaleMultiplier, p.CostMultiplier, p.EffectiveFrom, p.EffectiveTo, p.Status).Scan(&id)
	if err != nil {
		return PriceRule{}, fmt.Errorf("repo: create price rule: %w", err)
	}
	p.ID = id
	return p, nil
}

// Update rewrites one rule's editable columns.
func (r *PriceRuleRepository) Update(ctx context.Context, id int64, p PriceRule) error {
	tag, err := r.pool.Exec(ctx, `
		UPDATE price_rules SET model_name = $2, label = $3, start_time = $4, end_time = $5,
		       weekdays = $6, sale_multiplier = $7, cost_multiplier = $8,
		       effective_from = $9, effective_to = $10, status = $11, updated_at = now()
		WHERE id = $1`,
		id, p.ModelName, p.Label, p.StartTime, p.EndTime, p.Weekdays,
		p.SaleMultiplier, p.CostMultiplier, p.EffectiveFrom, p.EffectiveTo, p.Status)
	if err != nil {
		return fmt.Errorf("repo: update price rule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: update price rule %d: %w", id, ErrNotFound)
	}
	return nil
}

// Delete removes one rule row (its settled history keeps the multiplier
// frozen in usage_logs, design 4.11).
func (r *PriceRuleRepository) Delete(ctx context.Context, id int64) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM price_rules WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("repo: delete price rule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: delete price rule %d: %w", id, ErrNotFound)
	}
	return nil
}

// List returns every rule including off ones (the admin table).
func (r *PriceRuleRepository) List(ctx context.Context) ([]PriceRule, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, model_name, label, start_time, end_time, weekdays,
		       sale_multiplier, cost_multiplier, effective_from, effective_to, status
		FROM price_rules ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("repo: list price rules: %w", err)
	}
	defer rows.Close()

	out := []PriceRule{}
	for rows.Next() {
		var p PriceRule
		if err := rows.Scan(&p.ID, &p.ModelName, &p.Label, &p.StartTime, &p.EndTime, &p.Weekdays,
			&p.SaleMultiplier, &p.CostMultiplier, &p.EffectiveFrom, &p.EffectiveTo, &p.Status); err != nil {
			return nil, fmt.Errorf("repo: scan price rule: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// RulesForModel returns every rule of one model (the overlap check reads it).
func (r *PriceRuleRepository) RulesForModel(ctx context.Context, model string) ([]PriceRule, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, model_name, label, start_time, end_time, weekdays,
		       sale_multiplier, cost_multiplier, effective_from, effective_to, status
		FROM price_rules WHERE model_name = $1 ORDER BY id`, model)
	if err != nil {
		return nil, fmt.Errorf("repo: rules for model: %w", err)
	}
	defer rows.Close()

	out := []PriceRule{}
	for rows.Next() {
		var p PriceRule
		if err := rows.Scan(&p.ID, &p.ModelName, &p.Label, &p.StartTime, &p.EndTime, &p.Weekdays,
			&p.SaleMultiplier, &p.CostMultiplier, &p.EffectiveFrom, &p.EffectiveTo, &p.Status); err != nil {
			return nil, fmt.Errorf("repo: scan price rule: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// FindByID reads one rule; a missing row is repo.ErrNotFound (admin edit path).
func (r *PriceRuleRepository) FindByID(ctx context.Context, id int64) (PriceRule, error) {
	var p PriceRule
	err := r.pool.QueryRow(ctx, `
		SELECT id, model_name, label, start_time, end_time, weekdays,
		       sale_multiplier, cost_multiplier, effective_from, effective_to, status
		FROM price_rules WHERE id = $1`, id).
		Scan(&p.ID, &p.ModelName, &p.Label, &p.StartTime, &p.EndTime, &p.Weekdays,
			&p.SaleMultiplier, &p.CostMultiplier, &p.EffectiveFrom, &p.EffectiveTo, &p.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return PriceRule{}, fmt.Errorf("repo: price rule %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return PriceRule{}, fmt.Errorf("repo: find price rule: %w", err)
	}
	return p, nil
}
