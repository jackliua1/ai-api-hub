// Migration runner: numbered SQL files are applied exactly once inside a
// schema_migrations table guarded by a PostgreSQL advisory lock.
package database

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// migrationLockKey serializes concurrent migrators (two simultaneous
// `docker compose run --rm migrate`); any stable arbitrary value works.
const migrationLockKey int64 = 4919202610071

// migrationFilePattern requires the numbered naming scheme the plan relies on
// for lexical ordering (0001_init.sql, 0002_..., ...).
var migrationFilePattern = regexp.MustCompile(`^\d{4}_[a-z0-9_]+\.sql$`)

const createSchemaMigrationsSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    text        PRIMARY KEY,
    applied_at timestamptz NOT NULL DEFAULT now()
)`

// RunMigrations applies every numbered *.sql file found in fsys exactly once.
//
// Discovery is lexical by filename; each file runs in its own transaction and
// records its version (`NNNN_name`) in schema_migrations, so a second run is
// a no-op. A session advisory lock keeps concurrent runs from racing on the
// applied-version set. The caller must call this before the gateway starts
// (plan Task 2 / design section 7).
func RunMigrations(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) error {
	files, err := migrationFiles(fsys)
	if err != nil {
		return err
	}

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("database: acquire migration connection: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLockKey); err != nil {
		return fmt.Errorf("database: acquire migration lock: %w", err)
	}
	defer func() {
		// The caller's context may already be canceled or canceled by a
		// signal; releasing the lock must still happen or the next migrate
		// run would block until the connection is closed.
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", migrationLockKey)
	}()

	if _, err := conn.Exec(ctx, createSchemaMigrationsSQL); err != nil {
		return fmt.Errorf("database: create schema_migrations: %w", err)
	}

	applied, err := appliedVersions(ctx, conn)
	if err != nil {
		return err
	}

	appliedCount := 0
	for _, name := range files {
		version := strings.TrimSuffix(name, ".sql")
		if applied[version] {
			continue
		}
		body, err := fs.ReadFile(fsys, name)
		if err != nil {
			return fmt.Errorf("database: read migration %s: %w", name, err)
		}
		if err := applyMigration(ctx, conn, version, body); err != nil {
			return err
		}
		appliedCount++
		slog.Info("migrate: applied", "version", version)
	}
	if appliedCount == 0 {
		slog.Info("migrate: database up to date", "migrations", len(files))
	}
	return nil
}

// CountAppliedMigrations reports how many migrations schema_migrations
// records — the readiness signal of GET /readyz (design section 5.5). A
// missing table (migrate never ran) propagates as an error so the caller
// reports not-ready instead of guessing.
func CountAppliedMigrations(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		return 0, fmt.Errorf("database: count schema_migrations: %w", err)
	}
	return n, nil
}

// migrationFiles returns the *.sql filenames in lexical order and rejects
// files that do not follow the NNNN_name.sql convention.
func migrationFiles(fsys fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("database: read migrations directory: %w", err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		if !migrationFilePattern.MatchString(entry.Name()) {
			return nil, fmt.Errorf("database: migration file %q does not match NNNN_name.sql", entry.Name())
		}
		names = append(names, entry.Name())
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("database: no .sql migrations found")
	}
	sort.Strings(names)
	return names, nil
}

// appliedVersions reads the already-recorded migration versions.
func appliedVersions(ctx context.Context, conn *pgxpool.Conn) (map[string]bool, error) {
	rows, err := conn.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("database: read schema_migrations: %w", err)
	}
	defer rows.Close()

	applied := make(map[string]bool)
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			return nil, fmt.Errorf("database: scan schema_migrations: %w", err)
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("database: iterate schema_migrations: %w", err)
	}
	return applied, nil
}

// applyMigration executes one migration file and its bookkeeping row in a
// single transaction: either the schema and the version land together, or
// neither does. PostgreSQL executes DDL transactionally, so a failing file
// leaves the database untouched.
func applyMigration(ctx context.Context, conn *pgxpool.Conn, version string, body []byte) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("database: begin migration %s: %w", version, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// No arguments: pgx uses the simple query protocol, so a file may contain
	// multiple statements.
	if _, err := tx.Exec(ctx, string(body)); err != nil {
		return fmt.Errorf("database: apply migration %s: %w", version, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO schema_migrations (version) VALUES ($1)`, version); err != nil {
		return fmt.Errorf("database: record migration %s: %w", version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("database: commit migration %s: %w", version, err)
	}
	return nil
}
