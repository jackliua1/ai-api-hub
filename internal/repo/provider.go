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

// M2 routing entities (design sections 4.4, 4.5, 4.12). Like the user domain
// values they mirror CHECK constraints because status strings are part of the
// API contract.
const (
	ProviderStatusActive = "active"
	ProviderStatusPaused = "paused"

	ChannelStatusEnabled      = "enabled"
	ChannelStatusDisabled     = "disabled"
	ChannelStatusAutoDisabled = "auto_disabled"
)

// Sentinel errors of the routing repositories, translated into business codes
// by callers: ErrProviderCodeTaken → 40900, ErrModelNotFound → 404
// model_not_found, ErrModelOffSale → 404 as well (design 3.2 step 0), the
// InUse pair → 40900 (下挂渠道禁删 / 有用量禁删).
var (
	ErrProviderCodeTaken  = errors.New("repo: provider code already exists")
	ErrProviderHasChannel = errors.New("repo: provider still has channels")
	ErrChannelInUse       = errors.New("repo: channel still has usage logs")
	ErrModelNotFound      = errors.New("repo: model not found")
	ErrModelOffSale       = errors.New("repo: model is off sale")
)

// providerColumns is the exact projection of scanProvider; keep in sync.
const providerColumns = `id, code, name, adapter, protocol, website, balance,
	balance_checked_at, status, remark, created_at, updated_at`

// Provider is one row of providers (design section 4.12): the cooperation
// entity. Channels are the access points beneath it.
type Provider struct {
	ID               int64
	Code             string
	Name             string
	Adapter          string
	Protocol         string
	Website          *string
	Balance          *float64
	BalanceCheckedAt *time.Time
	Status           string
	Remark           *string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// CreateProviderInput is the validated admin payload. Status defaults to
// active at the column level.
type CreateProviderInput struct {
	Code     string
	Name     string
	Adapter  string
	Protocol string
	Website  *string
	Remark   *string
}

// UpdateProviderInput is the editable state of one provider; Code stays fixed.
type UpdateProviderInput struct {
	Name     string
	Adapter  string
	Protocol string
	Website  *string
	Remark   *string
	Status   string
}

// ProviderRepository reads and writes providers.
type ProviderRepository struct {
	pool *pgxpool.Pool
}

// NewProviderRepository binds the repository to a connection pool.
func NewProviderRepository(pool *pgxpool.Pool) *ProviderRepository {
	return &ProviderRepository{pool: pool}
}

// Create inserts one provider; a duplicate code is ErrProviderCodeTaken.
func (r *ProviderRepository) Create(ctx context.Context, in CreateProviderInput) (Provider, error) {
	p, err := scanProvider(r.pool.QueryRow(ctx, `
		INSERT INTO providers (code, name, adapter, protocol, website, remark)
		VALUES ($1, $2, $3, COALESCE(NULLIF($4, ''), 'chat_completions'), $5, $6)
		RETURNING `+providerColumns,
		in.Code, in.Name, in.Adapter, in.Protocol, in.Website, in.Remark))
	if err != nil {
		return Provider{}, mapProviderWriteError(err)
	}
	return p, nil
}

// GetByID reads one provider; a missing row is repo.ErrNotFound.
func (r *ProviderRepository) GetByID(ctx context.Context, id int64) (Provider, error) {
	row := r.pool.QueryRow(ctx,
		`SELECT `+providerColumns+` FROM providers WHERE id = $1`, id)
	p, err := scanProvider(row)
	if errors.Is(err, ErrNotFound) {
		return Provider{}, fmt.Errorf("repo: provider %d: %w", id, ErrNotFound)
	}
	return p, err
}

// List returns every provider, oldest first — the admin list is small.
func (r *ProviderRepository) List(ctx context.Context) ([]Provider, error) {
	rows, err := r.pool.Query(ctx,
		`SELECT `+providerColumns+` FROM providers ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("repo: list providers: %w", err)
	}
	defer rows.Close()

	out := []Provider{}
	for rows.Next() {
		p, err := scanProvider(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdateStatus flips active/paused. Pausing excludes every channel of the
// provider from routing (design 4.12).
func (r *ProviderRepository) UpdateStatus(ctx context.Context, id int64, status string) (Provider, error) {
	row := r.pool.QueryRow(ctx, `
		UPDATE providers SET status = $2, updated_at = now()
		WHERE id = $1
		RETURNING `+providerColumns, id, status)
	return scanProvider(row)
}

// UpdateBalance records one upstream balance snapshot from the hourly check
// (design 3.8: 结果写 providers.balance，详情页展示). balance_checked_at marks
// the check time; updated_at stays untouched — a background probe is not an
// admin edit. A provider with several channels gets one write per channel
// query; the stored value is "last seen", not an aggregate.
func (r *ProviderRepository) UpdateBalance(ctx context.Context, id int64, balance float64) error {
	tag, err := r.pool.Exec(ctx, `
		UPDATE providers SET balance = $2, balance_checked_at = now()
		WHERE id = $1`, id, balance)
	if err != nil {
		return fmt.Errorf("repo: update provider balance: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: update provider %d balance: %w", id, ErrNotFound)
	}
	return nil
}

// Update rewrites the editable columns of one provider (code is the
// business identity and stays fixed).
func (r *ProviderRepository) Update(ctx context.Context, id int64, in UpdateProviderInput) (Provider, error) {
	p, err := scanProvider(r.pool.QueryRow(ctx, `
		UPDATE providers SET name = $2, adapter = $3, protocol = COALESCE(NULLIF($4, ''), 'chat_completions'),
		       website = $5, remark = $6, status = $7, updated_at = now()
		WHERE id = $1
		RETURNING `+providerColumns, id, in.Name, in.Adapter, in.Protocol, in.Website, in.Remark, in.Status))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Provider{}, fmt.Errorf("repo: provider %d: %w", id, ErrNotFound)
		}
		return Provider{}, mapProviderWriteError(err)
	}
	return p, nil
}

// Delete removes a provider with no channels left (the FK enforces it; the
// mapped error keeps callers from parsing SQLSTATEs).
func (r *ProviderRepository) Delete(ctx context.Context, id int64) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM providers WHERE id = $1`, id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return fmt.Errorf("%w: %v", ErrProviderHasChannel, pgErr.Message)
		}
		return fmt.Errorf("repo: delete provider: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: delete provider %d: %w", id, ErrNotFound)
	}
	return nil
}

// ProviderWithCount is the admin list row: the provider plus how many
// channels hang beneath it (design 5.3).
type ProviderWithCount struct {
	Provider
	ChannelCount int
}

// ListWithCounts returns every provider with its channel count.
func (r *ProviderRepository) ListWithCounts(ctx context.Context) ([]ProviderWithCount, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT p.id, p.code, p.name, p.adapter, p.protocol, p.website, p.balance,
		       p.balance_checked_at, p.status, p.remark, p.created_at, p.updated_at,
		       count(ch.id)::int AS channel_count
		FROM providers p
		LEFT JOIN channels ch ON ch.provider_id = p.id
		GROUP BY p.id
		ORDER BY p.id`)
	if err != nil {
		return nil, fmt.Errorf("repo: list providers with counts: %w", err)
	}
	defer rows.Close()

	out := []ProviderWithCount{}
	for rows.Next() {
		var row ProviderWithCount
		if err := rows.Scan(
			&row.ID, &row.Code, &row.Name, &row.Adapter, &row.Protocol, &row.Website, &row.Balance,
			&row.BalanceCheckedAt, &row.Status, &row.Remark, &row.CreatedAt, &row.UpdatedAt,
			&row.ChannelCount,
		); err != nil {
			return nil, fmt.Errorf("repo: scan provider with count: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// scanProvider turns one row (or one error) into a Provider record.
func scanProvider(row pgx.Row) (Provider, error) {
	var p Provider
	if err := row.Scan(
		&p.ID, &p.Code, &p.Name, &p.Adapter, &p.Protocol, &p.Website, &p.Balance,
		&p.BalanceCheckedAt, &p.Status, &p.Remark, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Provider{}, ErrNotFound
		}
		return Provider{}, fmt.Errorf("repo: scan provider: %w", err)
	}
	return p, nil
}

// mapProviderWriteError translates the UNIQUE (code) violation; everything
// else stays wrapped for the 50000 log-only path.
func mapProviderWriteError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "providers_code_key" {
		return fmt.Errorf("%w: %v", ErrProviderCodeTaken, pgErr.Message)
	}
	return fmt.Errorf("repo: insert provider: %w", err)
}
