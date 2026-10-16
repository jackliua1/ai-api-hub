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
	ErrModelNotFound      = errors.New("repo: model not found")
	ErrModelOffSale       = errors.New("repo: model is off sale")
)

// providerColumns is the exact projection of scanProvider; keep in sync.
const providerColumns = `id, code, name, adapter, website, balance,
	balance_checked_at, status, remark, created_at, updated_at`

// Provider is one row of providers (design section 4.12): the cooperation
// entity. Channels are the access points beneath it.
type Provider struct {
	ID               int64
	Code             string
	Name             string
	Adapter          string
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
	Code    string
	Name    string
	Adapter string
	Website *string
	Remark  *string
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
		INSERT INTO providers (code, name, adapter, website, remark)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING `+providerColumns,
		in.Code, in.Name, in.Adapter, in.Website, in.Remark))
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

// scanProvider turns one row (or one error) into a Provider record.
func scanProvider(row pgx.Row) (Provider, error) {
	var p Provider
	if err := row.Scan(
		&p.ID, &p.Code, &p.Name, &p.Adapter, &p.Website, &p.Balance,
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
