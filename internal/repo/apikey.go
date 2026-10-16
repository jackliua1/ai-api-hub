package repo

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// API key domain values (design section 4.2, table api_keys). Like the user
// values above they mirror the CHECK constraint of 0001_init.sql because the
// statuses are part of the API contract: list and detail responses expose
// them verbatim.
const (
	KeyStatusEnabled  = "enabled"
	KeyStatusDisabled = "disabled"
	KeyStatusRevoked  = "revoked" // 吊销: terminal, the row is kept forever

	// KeyNameColumnLimit mirrors api_keys.name varchar(64) (design 4.2) so
	// an over-long label is a clean 40001 in the service instead of a
	// database error at the edge of a transaction.
	KeyNameColumnLimit = 64
)

// Sentinel errors of this file. ErrKeyNotFound collapses "no such row" and
// "row belongs to another user": every query below carries the ownership
// predicate `user_id = $n`, so a caller can never tell the two apart (and
// therefore cannot probe other users' key ids). ErrKeyHashTaken maps the
// UNIQUE (key_hash) violation — a collision is a server-side event, the
// service reports it as 50000 and regenerates nothing.
var (
	ErrKeyNotFound  = errors.New("repo: api key not found or not owned by user")
	ErrKeyHashTaken = errors.New("repo: api key hash already exists")
)

// apiKeyColumns is the exact projection of scanAPIKey; keep the two in sync.
//
// key_hash is part of the record because the future gateway lookup resolves a
// presented credential through it (design 5.1: Bearer sk- auth). It must never
// leave the server: the client-facing DTO of internal/service/apikey carries
// neither this column nor any plaintext.
const apiKeyColumns = `id, user_id, name, key_prefix, key_hash, status,
	concurrency_limit, rate_limit_rpm, daily_spend_limit, allowed_models,
	ip_whitelist, expires_at, last_used_at, created_at`

// APIKey is one row of api_keys (design section 4.2).
//
// The struct holds no plaintext — the secret exists exactly once, in the
// service that generated it, and is returned to the client at issuance only.
type APIKey struct {
	ID               int64
	UserID           int64
	Name             *string // NULL = no display label
	KeyPrefix        string  // e.g. sk-ab12cd, shown in lists
	KeyHash          string  // SHA-256 hex of the full key; log/read access restricted to the server
	Status           string  // enabled / disabled / revoked
	ConcurrencyLimit *int    // NULL = global default
	RateLimitRPM     *int    // NULL = global default
	DailySpendLimit  *float64
	AllowedModels    []string // jsonb array; nil = NULL = all models
	IPWhitelist      []string // jsonb array; nil = NULL = unlimited
	ExpiresAt        *time.Time
	LastUsedAt       *time.Time
	CreatedAt        time.Time
}

// CreateAPIKeyInput is the validated issuance payload the service hands to the
// repository: the display prefix and the SHA-256 hash of the freshly generated
// key, plus the optional limits. Status is the column default (enabled).
type CreateAPIKeyInput struct {
	UserID           int64
	Name             *string
	KeyPrefix        string
	KeyHash          string
	ConcurrencyLimit *int
	RateLimitRPM     *int
	DailySpendLimit  *float64
	AllowedModels    []string
	IPWhitelist      []string
	ExpiresAt        *time.Time
}

// UpdateAPIKeyInput is the full replacement state of every mutable column
// (design 5.2: PUT /api/user/keys/:id 改名、启停、调各项限制). Nil slices and
// pointers write NULL, i.e. back to the global defaults / unlimited. The
// credential columns (key_prefix, key_hash, user_id) are immutable by design
// and are not part of this struct at all.
type UpdateAPIKeyInput struct {
	Name             *string
	Status           string
	ConcurrencyLimit *int
	RateLimitRPM     *int
	DailySpendLimit  *float64
	AllowedModels    []string
	IPWhitelist      []string
	ExpiresAt        *time.Time
}

// APIKeyRepository reads and writes api_keys. Every statement carries the
// ownership predicate user_id = $n — a row of another user is reported as
// ErrKeyNotFound, never as a permission difference (design section 3.5).
type APIKeyRepository struct {
	pool *pgxpool.Pool
}

// NewAPIKeyRepository binds the repository to a connection pool.
func NewAPIKeyRepository(pool *pgxpool.Pool) *APIKeyRepository {
	return &APIKeyRepository{pool: pool}
}

// Create inserts one key row and returns it. Only the prefix and the hash are
// written — the plaintext never reaches this layer (design section 3.5).
func (r *APIKeyRepository) Create(ctx context.Context, in CreateAPIKeyInput) (APIKey, error) {
	row := r.pool.QueryRow(ctx, `
		INSERT INTO api_keys (user_id, name, key_prefix, key_hash,
		                      concurrency_limit, rate_limit_rpm, daily_spend_limit,
		                      allowed_models, ip_whitelist, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING `+apiKeyColumns,
		in.UserID,
		in.Name,
		in.KeyPrefix,
		in.KeyHash,
		in.ConcurrencyLimit,
		in.RateLimitRPM,
		in.DailySpendLimit,
		in.AllowedModels,
		in.IPWhitelist,
		in.ExpiresAt,
	)
	key, err := scanAPIKey(row)
	if err != nil {
		return APIKey{}, mapAPIKeyWriteError(err)
	}
	return key, nil
}

// List returns one page of the caller's keys, newest first (id DESC), plus
// the total row count of that user for the pagination envelope of design
// section 5.0 (data = {items, total, page, page_size}). Revoked keys stay in
// the result: the frontend labels them and usage attribution depends on the
// row existing (design sections 4.2 and 3.5).
func (r *APIKeyRepository) List(ctx context.Context, userID int64, limit, offset int) ([]APIKey, int, error) {
	var total int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM api_keys WHERE user_id = $1`, userID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("repo: count api keys: %w", err)
	}
	if total == 0 {
		return []APIKey{}, 0, nil
	}

	rows, err := r.pool.Query(ctx, `
		SELECT `+apiKeyColumns+`
		FROM api_keys
		WHERE user_id = $1
		ORDER BY id DESC
		LIMIT $2 OFFSET $3`, userID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("repo: list api keys: %w", err)
	}
	defer rows.Close()

	keys := make([]APIKey, 0, limit)
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(
			&k.ID, &k.UserID, &k.Name, &k.KeyPrefix, &k.KeyHash, &k.Status,
			&k.ConcurrencyLimit, &k.RateLimitRPM, &k.DailySpendLimit, &k.AllowedModels,
			&k.IPWhitelist, &k.ExpiresAt, &k.LastUsedAt, &k.CreatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("repo: scan api key: %w", err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("repo: iterate api keys: %w", err)
	}
	return keys, total, nil
}

// FindByID reads one key the caller owns; a missing or foreign row is
// ErrKeyNotFound. Revoked rows are returned as they are — the caller decides
// whether a revoked key may still be acted on (design section 4.2: the row
// exists forever).
func (r *APIKeyRepository) FindByID(ctx context.Context, userID, id int64) (APIKey, error) {
	return scanAPIKey(r.pool.QueryRow(ctx,
		`SELECT `+apiKeyColumns+` FROM api_keys WHERE id = $1 AND user_id = $2`,
		id, userID))
}

// qualify prefixes every column of a projection constant with a table alias,
// so one column list serves both single-table queries and joins.
func qualify(alias, cols string) string {
	parts := strings.Split(cols, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		fields := strings.Fields(part)
		if len(fields) == 0 {
			continue
		}
		out = append(out, alias+fields[0])
	}
	return strings.Join(out, ", ")
}

// FindByHashWithUser resolves a presented credential through its SHA-256
// lookup hash and returns the key together with its owner — the gateway
// authentication read (design 3.1: Bearer sk- → key:{sha256} → 用户/状态/余额).
// A missing hash is ErrKeyNotFound, identical for "never existed" and
// "revoked rows stay but are filtered by status checks upstream".
func (r *APIKeyRepository) FindByHashWithUser(ctx context.Context, keyHash string) (APIKey, User, error) {
	row := r.pool.QueryRow(ctx, `
		SELECT `+qualify("k.", apiKeyColumns)+`, `+qualify("u.", userColumns)+`
		FROM api_keys k
		JOIN users u ON u.id = k.user_id
		WHERE k.key_hash = $1`, keyHash)

	var (
		k APIKey
		u User
	)
	// Column order: key projection first, then the user projection — exactly
	// the two column lists joined above, qualified per table so the shared
	// id/created_at columns stay unambiguous.
	err := row.Scan(
		&k.ID, &k.UserID, &k.Name, &k.KeyPrefix, &k.KeyHash, &k.Status,
		&k.ConcurrencyLimit, &k.RateLimitRPM, &k.DailySpendLimit, &k.AllowedModels,
		&k.IPWhitelist, &k.ExpiresAt, &k.LastUsedAt, &k.CreatedAt,
		&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.Status, &u.Balance,
		&u.InvitedBy, &u.SignupSource, &u.Email, &u.AgreedAt, &u.AgreedVersion,
		&u.Remark, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return APIKey{}, User{}, ErrKeyNotFound
		}
		return APIKey{}, User{}, fmt.Errorf("repo: scan key with user: %w", err)
	}
	return k, u, nil
}

// Update writes the full replacement state of one owned key:
//
//	UPDATE api_keys SET <all mutable columns>
//	WHERE id = $1 AND user_id = $2 AND status <> 'revoked'
//
// Two predicates matter:
//
//   - user_id keeps the ownership check inside the statement itself, so a
//     racing transfer (or a mis-scoped caller) cannot write another user's row;
//   - status <> 'revoked' makes revocation terminal. Without it a PUT racing a
//     DELETE could flip a revoked key back to enabled, which would resurrect a
//     credential the user believed destroyed (design sections 3.5 and 4.2).
//
// A zero-row outcome of a key that just vanished from under the caller is
// ErrKeyNotFound; the service maps it onto a state conflict when it has just
// observed the row.
func (r *APIKeyRepository) Update(ctx context.Context, userID, id int64, in UpdateAPIKeyInput) (APIKey, error) {
	key, err := scanAPIKey(r.pool.QueryRow(ctx, `
		UPDATE api_keys SET
			name               = $3,
			status             = $4,
			concurrency_limit  = $5,
			rate_limit_rpm     = $6,
			daily_spend_limit  = $7,
			allowed_models     = $8,
			ip_whitelist       = $9,
			expires_at         = $10
		WHERE id = $1 AND user_id = $2 AND status <> 'revoked'
		RETURNING `+apiKeyColumns,
		id, userID,
		in.Name,
		in.Status,
		in.ConcurrencyLimit,
		in.RateLimitRPM,
		in.DailySpendLimit,
		in.AllowedModels,
		in.IPWhitelist,
		in.ExpiresAt,
	))
	if err != nil {
		return APIKey{}, err // scanAPIKey already resolved ErrKeyNotFound
	}
	return key, nil
}

// Revoke sets status = 'revoked' on one owned key and returns the row. There
// is no DELETE in this file on purpose: usage_logs.api_key_id and historical
// statistics reference the row, so 吊销 is a state change only (design
// sections 3.5 and 4.2). Revoking an already revoked key changes nothing and
// succeeds — the statement is idempotent for the same target state.
func (r *APIKeyRepository) Revoke(ctx context.Context, userID, id int64) (APIKey, error) {
	key, err := scanAPIKey(r.pool.QueryRow(ctx, `
		UPDATE api_keys SET status = $3
		WHERE id = $1 AND user_id = $2
		RETURNING `+apiKeyColumns,
		id, userID, KeyStatusRevoked))
	if err != nil {
		return APIKey{}, err // scanAPIKey already resolved ErrKeyNotFound
	}
	return key, nil
}

// scanAPIKey turns one row (or one error) into an APIKey record; pgx.ErrNoRows
// becomes the ownership-aware sentinel so driver types never leak upward
// (design section 5.0, implementation mechanism 2).
func scanAPIKey(row pgx.Row) (APIKey, error) {
	var k APIKey
	if err := row.Scan(
		&k.ID, &k.UserID, &k.Name, &k.KeyPrefix, &k.KeyHash, &k.Status,
		&k.ConcurrencyLimit, &k.RateLimitRPM, &k.DailySpendLimit, &k.AllowedModels,
		&k.IPWhitelist, &k.ExpiresAt, &k.LastUsedAt, &k.CreatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return APIKey{}, ErrKeyNotFound
		}
		return APIKey{}, fmt.Errorf("repo: scan api key: %w", err)
	}
	return k, nil
}

// mapAPIKeyWriteError translates the UNIQUE (key_hash) violation into the
// collision sentinel; everything else stays wrapped for the 50000 log-only
// path (mirrors mapUserWriteError in user.go).
func mapAPIKeyWriteError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "api_keys_key_hash_key" {
		return fmt.Errorf("%w: %v", ErrKeyHashTaken, pgErr.Message)
	}
	return fmt.Errorf("repo: insert api key: %w", err)
}
