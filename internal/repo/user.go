// Package repo is the persistence layer for the M1 account domain: users and
// invite codes. SQL is parameterized through pgx (no ORM), and every
// multi-statement business operation — registration consuming an invite code
// — owns its transaction here so atomicity cannot be forgotten by callers.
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

// Domain values of the users table (design section 4.1). They are duplicated
// from the CHECK constraints of 0001_init.sql because they are part of the
// API contract: profile DTOs and admin filters expose them verbatim.
const (
	RoleUser  = "user"
	RoleAdmin = "admin"

	StatusPending  = "pending"
	StatusActive   = "active"
	StatusDisabled = "disabled"

	SourceOpen   = "open"
	SourceInvite = "invite"
	SourceAdmin  = "admin"
	SourceSeed   = "seed"

	// usernameColumnLimit mirrors users.username varchar(64) (design 4.1) so
	// over-long input is a clean 40001 instead of a database error.
	UsernameColumnLimit = 64
)

// Sentinel errors translated into business codes by internal/service/auth:
// ErrNotFound → 40100 (login) , ErrUsernameTaken → 40900, ErrInviteExhausted
// → 40902. Callers match them with errors.Is through any wrapping.
var (
	ErrNotFound      = errors.New("repo: record not found")
	ErrUsernameTaken = errors.New("repo: username already exists")
)

// userColumns is the exact projection of scanUser; keep the two in sync.
const userColumns = `id, username, password_hash, role, status, balance,
	invited_by, signup_source, email, agreed_at, agreed_version, remark,
	last_login_at, created_at, updated_at`

// User is one row of users (design section 4.1).
//
// PasswordHash is part of the record because login verification and the
// future password-change flow need it in memory; it must never be serialized
// to a client — the profile DTO (design section 5.6) has no such field.
type User struct {
	ID            int64
	Username      string
	PasswordHash  string
	Role          string
	Status        string
	Balance       float64
	InvitedBy     *int64
	SignupSource  string
	Email         *string
	AgreedAt      *time.Time
	AgreedVersion *string
	Remark        *string
	LastLoginAt   *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// CreateUserInput is the validated registration payload the service hands to
// the repository. Status and SignupSource are business decisions made by the
// service (invite code present → active/invite, otherwise pending/open).
type CreateUserInput struct {
	Username      string
	PasswordHash  string
	Status        string
	SignupSource  string
	InviteCode    string // "" = no invite; consumed in the same transaction
	InvitedBy     *int64 // derived from the consumed invite; Create writes it as-is
	AgreedAt      time.Time
	AgreedVersion string
}

// UserRepository reads and writes users. It owns the registration transaction
// because the invite consumption and the user insert must be atomic together
// (design section 3.5).
type UserRepository struct {
	pool    *pgxpool.Pool
	invites *InviteRepository
}

// NewUserRepository binds the repository to a connection pool.
func NewUserRepository(pool *pgxpool.Pool) *UserRepository {
	return &UserRepository{pool: pool, invites: NewInviteRepository(pool)}
}

// Register creates a user and, when in.InviteCode is set, consumes that invite
// code — both inside one transaction, so an invite use can never be burned by
// a failed insert and concurrent registrations can never exceed
// invites.max_uses (design section 3.5: single conditional UPDATE, rows=0 →
// ErrInviteExhausted).
//
// in.InvitedBy is derived from the consumed invite and is forced to nil when
// no code is supplied, keeping invited_by consistent with signup_source.
func (r *UserRepository) Register(ctx context.Context, in CreateUserInput) (User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return User{}, fmt.Errorf("repo: begin registration: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if code := strings.TrimSpace(in.InviteCode); code != "" {
		invite, err := r.invites.Consume(ctx, tx, code)
		if err != nil {
			return User{}, err
		}
		createdBy := invite.CreatedBy
		in.InvitedBy = &createdBy
	} else {
		in.InvitedBy = nil
	}

	user, err := r.Create(ctx, tx, in)
	if err != nil {
		return User{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return User{}, fmt.Errorf("repo: commit registration: %w", err)
	}
	return user, nil
}

// Create inserts one user inside the caller's transaction (plan Task 4
// interface). It performs no invite handling: Register does, in the same
// transaction.
func (r *UserRepository) Create(ctx context.Context, tx pgx.Tx, in CreateUserInput) (User, error) {
	row := tx.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, status, balance,
		                   invited_by, signup_source, agreed_at, agreed_version)
		VALUES ($1, $2, $3, $4, 0, $5, $6, $7, $8)
		RETURNING `+userColumns,
		in.Username,
		in.PasswordHash,
		RoleUser,
		in.Status,
		in.InvitedBy,
		in.SignupSource,
		in.AgreedAt,
		in.AgreedVersion,
	)
	user, err := scanUser(row)
	if err != nil {
		return User{}, mapUserWriteError(err)
	}
	return user, nil
}

// FindByUsername looks up a user by exact username; a missing row is
// repo.ErrNotFound.
func (r *UserRepository) FindByUsername(ctx context.Context, username string) (User, error) {
	return scanUser(r.pool.QueryRow(ctx,
		`SELECT `+userColumns+` FROM users WHERE username = $1`, username))
}

// FindByID looks up a user by primary key; a missing row is repo.ErrNotFound.
func (r *UserRepository) FindByID(ctx context.Context, id int64) (User, error) {
	return scanUser(r.pool.QueryRow(ctx,
		`SELECT `+userColumns+` FROM users WHERE id = $1`, id))
}

// UpdatePassword replaces the stored argon2id hash of one user (plan Task 7:
// PUT /api/user/password). A missing row is repo.ErrNotFound; updated_at is
// stamped so the rotation is visible to admin tooling. Session invalidation
// is deliberately not part of this statement — it lives in Redis and belongs
// to the service that owns the session lifecycle.
func (r *UserRepository) UpdatePassword(ctx context.Context, id int64, passwordHash string) error {
	tag, err := r.pool.Exec(ctx, `
		UPDATE users SET password_hash = $2, updated_at = now()
		WHERE id = $1`, id, passwordHash)
	if err != nil {
		return fmt.Errorf("repo: update password: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repo: update password: %w", ErrNotFound)
	}
	return nil
}

// Balance reads one user's current balance — the settlement engine reads it
// for the balance_at_settlement snapshot of design 4.9. A missing row is
// repo.ErrNotFound.
func (r *UserRepository) Balance(ctx context.Context, id int64) (float64, error) {
	var balance float64
	if err := r.pool.QueryRow(ctx,
		`SELECT balance FROM users WHERE id = $1`, id).Scan(&balance); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, fmt.Errorf("repo: balance of user %d: %w", id, ErrNotFound)
		}
		return 0, fmt.Errorf("repo: balance of user %d: %w", id, err)
	}
	return balance, nil
}

// TouchLastLogin stamps last_login_at with the database clock on a successful
// login and returns the stored value, so profile DTOs never depend on
// application/database clock agreement.
func (r *UserRepository) TouchLastLogin(ctx context.Context, id int64) (time.Time, error) {
	var at time.Time
	err := r.pool.QueryRow(ctx, `
		UPDATE users SET last_login_at = now(), updated_at = now()
		WHERE id = $1
		RETURNING last_login_at`, id).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, fmt.Errorf("repo: touch last login: %w", ErrNotFound)
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("repo: touch last login: %w", err)
	}
	return at, nil
}

// scanUser turns one row (or one error) into a User record.
func scanUser(row pgx.Row) (User, error) {
	var u User
	if err := row.Scan(
		&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.Status, &u.Balance,
		&u.InvitedBy, &u.SignupSource, &u.Email, &u.AgreedAt, &u.AgreedVersion,
		&u.Remark, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, ErrNotFound
		}
		return User{}, fmt.Errorf("repo: scan user: %w", err)
	}
	return u, nil
}

// mapUserWriteError translates constraint violations into the sentinels the
// service maps onto business codes, leaving everything else wrapped for the
// 50000 log-only path.
func mapUserWriteError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "users_username_key":
			return fmt.Errorf("%w: %v", ErrUsernameTaken, pgErr.Message)
		}
	}
	return fmt.Errorf("repo: insert user: %w", err)
}
