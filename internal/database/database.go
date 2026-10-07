// Package database opens the PostgreSQL and Redis connections shared by the
// server and migration commands.
package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

// Open creates a PostgreSQL connection pool and verifies it with a
// context-aware ping. The caller owns the returned pool and must Close it.
func Open(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("database: create pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database: ping postgres: %w", err)
	}
	return pool, nil
}

// OpenRedis creates a Redis client and verifies it with a context-aware ping.
// The caller owns the returned client and must Close it.
func OpenRedis(ctx context.Context, addr string) (*redis.Client, error) {
	client := redis.NewClient(&redis.Options{Addr: addr})
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("database: ping redis: %w", err)
	}
	return client, nil
}
