// Package testdb gives integration tests an isolated PostgreSQL schema.
//
// go test runs package test binaries in parallel, so every caller passes its
// own schema name (repo_test, billing_test, …): the pool's search_path pins
// it, and each call drops/recreates the schema, giving every test a fresh
// migration applied from scratch. Without either environment variable the
// caller skips, keeping `go test ./...` runnable without PostgreSQL.
package testdb

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ai-api-hub/internal/database"
	"ai-api-hub/migrations"
)

// Pool opens a pool against TEST_DATABASE_URL (or DATABASE_URL), scoped to
// the given schema, freshly migrated. Call it at most once per test: the
// drop/recreate wipes whatever the schema held.
func Pool(t *testing.T, schema string) *pgxpool.Pool {
	t.Helper()

	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("DATABASE_URL")
	}
	if strings.TrimSpace(dsn) == "" {
		t.Skip("integration test: set TEST_DATABASE_URL (or DATABASE_URL) to a disposable PostgreSQL database")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse database url: %v", err)
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("connect to integration database: %v", err)
	}

	// Fresh schema per call: DROP/CREATE is scoped to this schema name only,
	// so parallel packages never touch each other.
	if _, err := pool.Exec(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", schema)); err != nil {
		t.Fatalf("drop schema %s: %v", schema, err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf("CREATE SCHEMA %s", schema)); err != nil {
		t.Fatalf("create schema %s: %v", schema, err)
	}

	mctx, mcancel := context.WithTimeout(ctx, 60*time.Second)
	defer mcancel()
	if err := database.RunMigrations(mctx, pool, migrations.FS); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	return pool
}
