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

// channelColumns is the exact projection of scanChannel; keep in sync.
const channelColumns = `id, name, provider_id, protocol, base_url, api_key_encrypted,
	weight, priority, timeout_ms, rate_limit_rpm, extra_headers, status,
	created_at, updated_at`

// Channel is one row of channels (design section 4.4): one upstream endpoint
// with its key ciphertext, routing weights and limits.
//
// APIKeyEncrypted is the AES-256-GCM ciphertext (design section 6). It never
// leaves the server: the admin API does not return it and the gateway
// decrypts it in memory only at request time (internal/crypto).
type Channel struct {
	ID              int64
	Name            string
	ProviderID      int64
	Protocol        string // empty inherits the provider's default
	BaseURL         string
	APIKeyEncrypted string
	Weight          int
	Priority        int
	TimeoutMs       int
	RateLimitRPM    *int
	ExtraHeaders    map[string]string // jsonb; nil = NULL
	Status          string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// CreateChannelInput is the validated admin payload. The repo only ever sees
// the sealed ciphertext — sealing happens in the service that owns
// internal/crypto.
type CreateChannelInput struct {
	Name            string
	ProviderID      int64
	Protocol        string // empty inherits the provider's default
	BaseURL         string
	APIKeyEncrypted string
	Weight          int
	Priority        int
	TimeoutMs       int
	RateLimitRPM    *int
	ExtraHeaders    map[string]string
}

// ChannelRepository reads and writes channels.
type ChannelRepository struct {
	pool *pgxpool.Pool
}

// NewChannelRepository binds the repository to a connection pool.
func NewChannelRepository(pool *pgxpool.Pool) *ChannelRepository {
	return &ChannelRepository{pool: pool}
}

// Create inserts one channel and returns it with its column defaults.
func (r *ChannelRepository) Create(ctx context.Context, in CreateChannelInput) (Channel, error) {
	c, err := scanChannel(r.pool.QueryRow(ctx, `
		INSERT INTO channels (name, provider_id, protocol, base_url, api_key_encrypted,
		                      weight, priority, timeout_ms, rate_limit_rpm, extra_headers)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING `+channelColumns,
		in.Name, in.ProviderID, in.Protocol, in.BaseURL, in.APIKeyEncrypted,
		in.Weight, in.Priority, in.TimeoutMs, in.RateLimitRPM, in.ExtraHeaders))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			// provider_id FK violation is a 400-class input problem, but the
			// admin service validates the provider exists first; reaching this
			// means a race — surface it as the plain wrapped error.
			return Channel{}, fmt.Errorf("repo: channel provider missing: %w", err)
		}
		return Channel{}, err
	}
	return c, nil
}

// GetByID reads one channel; a missing row is repo.ErrNotFound.
func (r *ChannelRepository) GetByID(ctx context.Context, id int64) (Channel, error) {
	c, err := scanChannel(r.pool.QueryRow(ctx,
		`SELECT `+channelColumns+` FROM channels WHERE id = $1`, id))
	if errors.Is(err, ErrNotFound) {
		return Channel{}, fmt.Errorf("repo: channel %d: %w", id, ErrNotFound)
	}
	return c, err
}

// AdapterFor looks up the provider's adapter type for this channel — the
// connectivity probe resolves the adapter through it (design 3.3).
func (r *ChannelRepository) AdapterFor(ctx context.Context, channelID int64) (string, error) {
	var adapter string
	err := r.pool.QueryRow(ctx, `
		SELECT p.adapter FROM channels ch JOIN providers p ON p.id = ch.provider_id
		WHERE ch.id = $1`, channelID).Scan(&adapter)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("repo: adapter for channel %d: %w", channelID, ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("repo: adapter lookup: %w", err)
	}
	return adapter, nil
}

// ProtocolFor returns the channel override or its provider's default protocol.
func (r *ChannelRepository) ProtocolFor(ctx context.Context, channelID int64) (string, error) {
	var protocol string
	err := r.pool.QueryRow(ctx, `
		SELECT COALESCE(NULLIF(ch.protocol, ''), p.protocol)
		FROM channels ch JOIN providers p ON p.id = ch.provider_id
		WHERE ch.id = $1`, channelID).Scan(&protocol)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("repo: protocol for channel %d: %w", channelID, ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("repo: protocol lookup: %w", err)
	}
	return protocol, nil
}

// ListByProvider returns the channels of one provider, oldest first.
func (r *ChannelRepository) ListByProvider(ctx context.Context, providerID int64) ([]Channel, error) {
	return r.listWhere(ctx, `WHERE provider_id = $1`, providerID)
}

// List returns every channel — the admin channel list is small enough to skip
// pagination in M2; health aggregates arrive with the M3 admin pages.
func (r *ChannelRepository) List(ctx context.Context) ([]Channel, error) {
	return r.listWhere(ctx, ``)
}

// ListEnabled returns the routing-eligible channels (status='enabled'); the
// upstream balance tick walks them (design 3.8). Provider status is
// deliberately not filtered here: a paused provider's channels are accounts
// the platform still pays for, so their balances stay worth watching.
func (r *ChannelRepository) ListEnabled(ctx context.Context) ([]Channel, error) {
	return r.listWhere(ctx, `WHERE status = 'enabled'`)
}

// UpdateStatus moves a channel between enabled / disabled / auto_disabled.
// The CHECK constraint rejects unknown values, which the service maps to a
// parameter error before calling.
func (r *ChannelRepository) UpdateStatus(ctx context.Context, id int64, status string) (Channel, error) {
	c, err := scanChannel(r.pool.QueryRow(ctx, `
		UPDATE channels SET status = $2, updated_at = now()
		WHERE id = $1
		RETURNING `+channelColumns, id, status))
	if errors.Is(err, ErrNotFound) {
		return Channel{}, fmt.Errorf("repo: channel %d: %w", id, ErrNotFound)
	}
	return c, err
}

// UpdateChannelInput is the editable state of one channel. APIKeyEncrypted
// empty keeps the stored ciphertext (the admin API only re-seals when the
// caller supplied a new plaintext key).
type UpdateChannelInput struct {
	Name            string
	Protocol        string
	BaseURL         string
	APIKeyEncrypted string
	Weight          int
	Priority        int
	TimeoutMs       int
	RateLimitRPM    *int
	ExtraHeaders    map[string]string
	Status          string
}

// Update rewrites one channel row; the api key column is only touched when
// the input carries a new ciphertext.
func (r *ChannelRepository) Update(ctx context.Context, id int64, in UpdateChannelInput) (Channel, error) {
	setKey := in.APIKeyEncrypted != ""
	var c Channel
	var err error
	if setKey {
		c, err = scanChannel(r.pool.QueryRow(ctx, `
			UPDATE channels SET name = $2, base_url = $3, api_key_encrypted = $4,
			       weight = $5, priority = $6, timeout_ms = $7, rate_limit_rpm = $8,
			       extra_headers = $9, status = $10, protocol = $11, updated_at = now()
			WHERE id = $1
			RETURNING `+channelColumns, id, in.Name, in.BaseURL, in.APIKeyEncrypted,
			in.Weight, in.Priority, in.TimeoutMs, in.RateLimitRPM, in.ExtraHeaders, in.Status, in.Protocol))
	} else {
		c, err = scanChannel(r.pool.QueryRow(ctx, `
			UPDATE channels SET name = $2, base_url = $3,
			       weight = $4, priority = $5, timeout_ms = $6, rate_limit_rpm = $7,
			       extra_headers = $8, status = $9, protocol = $10, updated_at = now()
			WHERE id = $1
			RETURNING `+channelColumns, id, in.Name, in.BaseURL,
			in.Weight, in.Priority, in.TimeoutMs, in.RateLimitRPM, in.ExtraHeaders, in.Status, in.Protocol))
	}
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Channel{}, fmt.Errorf("repo: channel %d: %w", id, ErrNotFound)
		}
		return Channel{}, err
	}
	return c, nil
}

// Delete removes one channel; usage_logs references keep the row alive
// (design 5.3: 有用量禁删，只能 disabled) and surface as ErrChannelInUse.
func (r *ChannelRepository) Delete(ctx context.Context, id int64) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM channels WHERE id = $1`, id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return fmt.Errorf("%w: %v", ErrChannelInUse, pgErr.Message)
		}
		return fmt.Errorf("repo: delete channel: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: delete channel %d: %w", id, ErrNotFound)
	}
	return nil
}

// listWhere is the shared list implementation; cond is a full WHERE clause.
func (r *ChannelRepository) listWhere(ctx context.Context, cond string, args ...any) ([]Channel, error) {
	rows, err := r.pool.Query(ctx,
		`SELECT `+channelColumns+` FROM channels `+cond+` ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("repo: list channels: %w", err)
	}
	defer rows.Close()

	out := []Channel{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// scanChannel turns one row (or one error) into a Channel record.
func scanChannel(row pgx.Row) (Channel, error) {
	var c Channel
	if err := row.Scan(
		&c.ID, &c.Name, &c.ProviderID, &c.Protocol, &c.BaseURL, &c.APIKeyEncrypted,
		&c.Weight, &c.Priority, &c.TimeoutMs, &c.RateLimitRPM, &c.ExtraHeaders,
		&c.Status, &c.CreatedAt, &c.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Channel{}, ErrNotFound
		}
		return Channel{}, fmt.Errorf("repo: scan channel: %w", err)
	}
	return c, nil
}
