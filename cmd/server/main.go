// Command server runs the ai-api-hub gateway service.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/config"
	"ai-api-hub/internal/database"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/router"
	"ai-api-hub/internal/service/apikey"
	"ai-api-hub/internal/service/auth"
)

const shutdownTimeout = 10 * time.Second

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	if err := run(); err != nil {
		slog.Error("server failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	redisClient, err := database.OpenRedis(ctx, cfg.RedisAddr)
	if err != nil {
		return err
	}
	defer redisClient.Close()

	engine, err := buildEngine(cfg, pool, redisClient)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           engine,
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("server listening", "port", cfg.Port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("listen: %w", err)
	case <-ctx.Done():
	}

	slog.Info("server shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}

// buildEngine assembles the business services on top of the live
// dependencies and wires the full HTTP surface through internal/router.
func buildEngine(cfg config.Config, pool *pgxpool.Pool, redisClient *redis.Client) (*gin.Engine, error) {
	sessions := auth.NewRedisSessionStore(redisClient)
	tokens, err := auth.NewTokenService(cfg.JWTSecret, sessions, 0)
	if err != nil {
		return nil, err
	}

	// register_mode lives in the settings table of design section 4.10,
	// which lands after M1; until then open registration is the static
	// default (auth.Service treats a nil provider the same way).
	authSvc := auth.New(
		repo.NewUserRepository(pool),
		auth.NewRedisFailureStore(redisClient, 0),
		nil,
		&auth.Config{Sessions: tokens},
	)
	keySvc := apikey.New(repo.NewAPIKeyRepository(pool), nil)

	return router.New(router.Deps{
		Auth:     authSvc,
		Tokens:   tokens,
		Sessions: sessions,
		Keys:     keySvc,
		Probes: []router.Probe{
			{Name: "postgres", Ping: pool.Ping},
			// redis.Client.Ping returns a status command; adapt it to the
			// error-only contract of router.Probe.
			{Name: "redis", Ping: func(ctx context.Context) error { return redisClient.Ping(ctx).Err() }},
		},
		Ready: func(ctx context.Context) error {
			n, err := database.CountAppliedMigrations(ctx, pool)
			if err != nil {
				return err
			}
			if n == 0 {
				return errors.New("database: no migrations applied yet")
			}
			return nil
		},
	}), nil
}
