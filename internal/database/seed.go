package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/passhash"
)

// SeedAdmin creates the initial admin account from the configured
// credentials. It is idempotent: when a user with that username already
// exists, nothing is written and created=false is returned, so repeated
// `cmd/migrate --seed-admin` runs never rotate an existing password.
//
// There is intentionally no default password (design section 7): an empty
// username or password is rejected, and the caller additionally validates
// ADMIN_USERNAME/ADMIN_PASSWORD via config.ValidateAdminSeed.
//
// Password hashing lives in internal/passhash (design section 6, argon2id
// m=65536,t=3,p=4) so the auth service verifies exactly the hashes this seed
// writes.
func SeedAdmin(ctx context.Context, pool *pgxpool.Pool, username, password string) (created bool, err error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return false, fmt.Errorf("database: seed admin: username is empty")
	}
	if password == "" {
		return false, fmt.Errorf("database: seed admin: password is empty (no default password by design)")
	}

	hash, err := passhash.Hash(password)
	if err != nil {
		return false, fmt.Errorf("database: seed admin: %w", err)
	}

	tag, err := pool.Exec(ctx, `
		INSERT INTO users (username, password_hash, role, status, balance, signup_source)
		VALUES ($1, $2, 'admin', 'active', 0, 'seed')
		ON CONFLICT (username) DO NOTHING`, username, hash)
	if err != nil {
		return false, fmt.Errorf("database: seed admin: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
