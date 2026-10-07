// Command migrate applies database migrations and optionally seeds the first
// admin account. It runs as a one-shot Compose service before the gateway.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"ai-api-hub/internal/config"
	"ai-api-hub/internal/database"
	"ai-api-hub/migrations"
)

func main() {
	seedAdmin := flag.Bool("seed-admin", false, "create the initial admin from ADMIN_USERNAME/ADMIN_PASSWORD (idempotent)")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	if err := run(*seedAdmin); err != nil {
		slog.Error("migrate failed", "error", err)
		os.Exit(1)
	}
}

func run(seedAdmin bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if seedAdmin {
		if err := cfg.ValidateAdminSeed(); err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	// Task 2: numbered migrations run first, then the optional idempotent
	// admin seed. Both are safe to repeat: applied versions are skipped and
	// an existing admin username is never rewritten.
	if err := database.RunMigrations(ctx, pool, migrations.FS); err != nil {
		return err
	}
	if seedAdmin {
		created, err := database.SeedAdmin(ctx, pool, cfg.AdminUsername, cfg.AdminPassword)
		if err != nil {
			return err
		}
		if created {
			slog.Info("migrate: admin seeded", "username", cfg.AdminUsername)
		} else {
			slog.Info("migrate: admin already exists, seed skipped", "username", cfg.AdminUsername)
		}
	}
	return nil
}
