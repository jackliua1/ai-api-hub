package repo

import (
	"context"
	"fmt"
	"time"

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

// ListOnSale returns every status='on' model ordered by name — the /v1/models
// and price-table read.
func (r *ModelPriceRepository) ListOnSale(ctx context.Context) ([]ModelPrice, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT model_name, input_sale, output_sale, description, status, updated_at
		FROM model_prices
		WHERE status = 'on'
		ORDER BY model_name`)
	if err != nil {
		return nil, fmt.Errorf("repo: list on-sale models: %w", err)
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
