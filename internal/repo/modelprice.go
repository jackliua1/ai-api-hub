package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ModelPrice is one row of model_prices (design section 4.6) — the sale side.
type ModelPrice struct {
	ModelName   string
	InputSale   float64
	OutputSale  float64
	Description *string
	Status      string
	UpdatedAt   time.Time
}

// ModelPriceRepository reads model_prices; admin CRUD arrives in Task 16.
type ModelPriceRepository struct {
	pool *pgxpool.Pool
}

// NewModelPriceRepository binds the repository to a connection pool.
func NewModelPriceRepository(pool *pgxpool.Pool) *ModelPriceRepository {
	return &ModelPriceRepository{pool: pool}
}

// ListAll returns all models, including off-sale models, for administration.
func (r *ModelPriceRepository) ListAll(ctx context.Context) ([]ModelPrice, error) {
	return r.list(ctx, false)
}

// ListOnSale returns every status='on' model ordered by name — the /v1/models
// and public price-table read.
func (r *ModelPriceRepository) ListOnSale(ctx context.Context) ([]ModelPrice, error) {
	return r.list(ctx, true)
}

func (r *ModelPriceRepository) list(ctx context.Context, onSaleOnly bool) ([]ModelPrice, error) {
	query := `SELECT model_name, input_sale, output_sale, description, status, updated_at
		FROM model_prices`
	if onSaleOnly {
		query += ` WHERE status = 'on'`
	}
	rows, err := r.pool.Query(ctx, query+` ORDER BY model_name`)
	if err != nil {
		return nil, fmt.Errorf("repo: list model prices: %w", err)
	}
	defer rows.Close()

	out := []ModelPrice{}
	for rows.Next() {
		var m ModelPrice
		if err := rows.Scan(&m.ModelName, &m.InputSale, &m.OutputSale, &m.Description, &m.Status, &m.UpdatedAt); err != nil {
			return nil, fmt.Errorf("repo: scan model price: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ErrModelPriceTaken reports a duplicate model_name insert.
var ErrModelPriceTaken = errors.New("repo: model already priced")

// Create inserts one sale-price row (admin POST /models).
func (r *ModelPriceRepository) Create(ctx context.Context, m ModelPrice) (ModelPrice, error) {
	out, err := scanModelPrice(r.pool.QueryRow(ctx, `
		INSERT INTO model_prices (model_name, input_sale, output_sale, description, status)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING model_name, input_sale, output_sale, description, status, updated_at`,
		m.ModelName, m.InputSale, m.OutputSale, m.Description, m.Status))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ModelPrice{}, fmt.Errorf("%w: %v", ErrModelPriceTaken, pgErr.Message)
		}
		return ModelPrice{}, fmt.Errorf("repo: create model price: %w", err)
	}
	return out, nil
}

// Update rewrites price/description/status of one model (PUT /models/:model
// and the /prices batch). A missing row is repo.ErrNotFound.
func (r *ModelPriceRepository) Update(ctx context.Context, m ModelPrice) (ModelPrice, error) {
	return scanModelPrice(r.pool.QueryRow(ctx, `
		UPDATE model_prices SET input_sale = $2, output_sale = $3, description = $4,
		       status = $5, updated_at = now()
		WHERE model_name = $1
		RETURNING model_name, input_sale, output_sale, description, status, updated_at`,
		m.ModelName, m.InputSale, m.OutputSale, m.Description, m.Status))
}

// Get reads one price row; missing → ErrNotFound.
func (r *ModelPriceRepository) Get(ctx context.Context, model string) (ModelPrice, error) {
	return scanModelPrice(r.pool.QueryRow(ctx, `
		SELECT model_name, input_sale, output_sale, description, status, updated_at
		FROM model_prices WHERE model_name = $1`, model))
}

// Delete removes a price row (the admin API guards references first; the
// price_rules FK cascades).
func (r *ModelPriceRepository) Delete(ctx context.Context, model string) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM model_prices WHERE model_name = $1`, model)
	if err != nil {
		return fmt.Errorf("repo: delete model price: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: delete model price %s: %w", model, ErrNotFound)
	}
	return nil
}

// HasUsage reports whether usage_logs ever recorded this model (the delete
// guard of design 5.3: 有用量禁止删除，只能下架).
func (r *ModelPriceRepository) HasUsage(ctx context.Context, model string) (bool, error) {
	var has bool
	if err := r.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM usage_logs WHERE model = $1)`, model).Scan(&has); err != nil {
		return false, fmt.Errorf("repo: check model usage: %w", err)
	}
	return has, nil
}

// scanModelPrice turns one row (or one error) into a ModelPrice.
func scanModelPrice(row pgx.Row) (ModelPrice, error) {
	var m ModelPrice
	if err := row.Scan(&m.ModelName, &m.InputSale, &m.OutputSale, &m.Description, &m.Status, &m.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ModelPrice{}, ErrNotFound
		}
		return ModelPrice{}, fmt.Errorf("repo: scan model price: %w", err)
	}
	return m, nil
}
