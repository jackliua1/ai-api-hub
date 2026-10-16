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

// ChannelModel is one row of channel_models (design section 4.5): a
// channel's mapping and purchase price for one platform model.
type ChannelModel struct {
	ID            int64
	ChannelID     int64
	PlatformModel string
	UpstreamModel string
	InputCost     float64
	OutputCost    float64
	Enabled       bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// ChannelModelRepository reads and writes channel_models.
type ChannelModelRepository struct {
	pool *pgxpool.Pool
}

// NewChannelModelRepository binds the repository to a connection pool.
func NewChannelModelRepository(pool *pgxpool.Pool) *ChannelModelRepository {
	return &ChannelModelRepository{pool: pool}
}

// ErrMappingTaken reports the UNIQUE (channel_id, platform_model) violation.
var ErrMappingTaken = errors.New("repo: channel already maps this platform model")

const channelModelColumns = `id, channel_id, platform_model, upstream_model,
	input_cost, output_cost, enabled, created_at, updated_at`

// Create inserts one mapping; a duplicate is ErrMappingTaken.
func (r *ChannelModelRepository) Create(ctx context.Context, m ChannelModel) (ChannelModel, error) {
	out, err := scanChannelModel(r.pool.QueryRow(ctx, `
		INSERT INTO channel_models (channel_id, platform_model, upstream_model, input_cost, output_cost, enabled)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING `+channelModelColumns,
		m.ChannelID, m.PlatformModel, m.UpstreamModel, m.InputCost, m.OutputCost, m.Enabled))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "channel_models_unique" {
			return ChannelModel{}, fmt.Errorf("%w: %v", ErrMappingTaken, pgErr.Message)
		}
		return ChannelModel{}, err
	}
	return out, nil
}

// Update rewrites one mapping (upstream model, costs, enabled flag).
func (r *ChannelModelRepository) Update(ctx context.Context, id int64, m ChannelModel) (ChannelModel, error) {
	return scanChannelModel(r.pool.QueryRow(ctx, `
		UPDATE channel_models SET upstream_model = $2, input_cost = $3, output_cost = $4,
		       enabled = $5, updated_at = now()
		WHERE id = $1
		RETURNING `+channelModelColumns, id, m.UpstreamModel, m.InputCost, m.OutputCost, m.Enabled))
}

// Delete removes one mapping row entirely (design 5.3: DELETE 移除映射).
func (r *ChannelModelRepository) Delete(ctx context.Context, id int64) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM channel_models WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("repo: delete channel model: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: delete channel model %d: %w", id, ErrNotFound)
	}
	return nil
}

// List returns every mapping, optionally scoped to one channel (id > 0).
func (r *ChannelModelRepository) List(ctx context.Context, channelID int64) ([]ChannelModel, error) {
	query := `SELECT ` + channelModelColumns + ` FROM channel_models`
	args := []any{}
	if channelID > 0 {
		query += ` WHERE channel_id = $1`
		args = append(args, channelID)
	}
	query += ` ORDER BY id`

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("repo: list channel models: %w", err)
	}
	defer rows.Close()

	out := []ChannelModel{}
	for rows.Next() {
		m, err := scanChannelModel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MaxChannelCost returns the highest purchase prices over a model's on-sale
// channels — the worst-case cost the admin sale-price validation compares
// against (design 4.6: 售价 ≥ 全部在售渠道进货价最大值). hasChannel is false
// when nothing sells the model yet.
func (r *ChannelModelRepository) MaxChannelCost(ctx context.Context, model string) (inputMax, outputMax float64, hasChannel bool, err error) {
	err = r.pool.QueryRow(ctx, `
		SELECT
		  COALESCE((SELECT MAX(cm.input_cost) FROM channel_models cm WHERE cm.platform_model = $1), 0),
		  COALESCE((SELECT MAX(cm.output_cost) FROM channel_models cm WHERE cm.platform_model = $1), 0),
		  EXISTS (
			SELECT 1
			FROM channel_models cm2
			JOIN channels ch ON ch.id = cm2.channel_id
			JOIN providers p ON p.id = ch.provider_id
			WHERE cm2.platform_model = $1 AND cm2.enabled = true
			  AND ch.status = 'enabled' AND p.status = 'active'
		  )`, model).Scan(&inputMax, &outputMax, &hasChannel)
	if err != nil {
		return 0, 0, false, fmt.Errorf("repo: max channel cost %s: %w", model, err)
	}
	return inputMax, outputMax, hasChannel, nil
}

// CountModelRefs counts the channel mappings of one model (the delete guard
// of design 5.3: 有渠道引用禁止删除).
func (r *ChannelModelRepository) CountModelRefs(ctx context.Context, model string) (int, error) {
	var n int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM channel_models WHERE platform_model = $1`, model).Scan(&n); err != nil {
		return 0, fmt.Errorf("repo: count model refs: %w", err)
	}
	return n, nil
}

// scanChannelModel turns one row (or one error) into a ChannelModel.
func scanChannelModel(row pgx.Row) (ChannelModel, error) {
	var m ChannelModel
	if err := row.Scan(&m.ID, &m.ChannelID, &m.PlatformModel, &m.UpstreamModel,
		&m.InputCost, &m.OutputCost, &m.Enabled, &m.CreatedAt, &m.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ChannelModel{}, ErrNotFound
		}
		return ChannelModel{}, fmt.Errorf("repo: scan channel model: %w", err)
	}
	return m, nil
}
