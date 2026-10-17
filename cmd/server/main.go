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

	adminhandler "ai-api-hub/internal/handler/admin"
	openaihandler "ai-api-hub/internal/handler/openai"
	handleruser "ai-api-hub/internal/handler/user"
	adminsvc "ai-api-hub/internal/service/admin"
	ordersvc "ai-api-hub/internal/service/order"

	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/config"
	"ai-api-hub/internal/crypto"
	"ai-api-hub/internal/database"
	"ai-api-hub/internal/gateway"
	_ "ai-api-hub/internal/provider/openaicompat" // register the default adapter
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/router"
	"ai-api-hub/internal/scheduler"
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
// probeAdapter converts the admin channel tester into the scheduler's probe.
type probeAdapter struct {
	tester *adminsvc.ChannelTester
}

func (p probeAdapter) Test(ctx context.Context, channelID int64) (bool, int64, error) {
	result, err := p.tester.Test(ctx, channelID)
	if err != nil {
		return false, 0, err
	}
	return result.OK, result.LatencyMs, nil
}

// publicStatus adapts the stats repo + rule cache to the /api/status read.
type publicStatus struct {
	stats *repo.StatsRepository
	rules *billing.RuleCache
}

func (p publicStatus) Availability24h(ctx context.Context) (float64, error) {
	return p.stats.Availability24h(ctx)
}

func (p publicStatus) ActiveRulesNow(ctx context.Context) ([]billing.PriceRule, error) {
	return p.rules.ActiveRules(ctx)
}

func buildEngine(cfg config.Config, pool *pgxpool.Pool, redisClient *redis.Client) (*gin.Engine, error) {
	sessions := auth.NewRedisSessionStore(redisClient)
	tokens, err := auth.NewTokenService(cfg.JWTSecret, sessions, 0)
	if err != nil {
		return nil, err
	}

	handleruser.UploadRoot = "uploads" // §6: 凭证存 uploads/,Nginx 只读托管

	// register_mode and the arrears switch live in the settings table
	// (design 4.10), read through the 30s-cached reader.
	settingsReader := adminsvc.NewReader(repo.NewSettingRepository(pool), redisClient)
	authSvc := auth.New(
		repo.NewUserRepository(pool),
		auth.NewRedisFailureStore(redisClient, 0),
		settingsReader.RegisterMode,
		&auth.Config{Sessions: tokens},
	)
	encryptKey, err := crypto.KeyFromString(cfg.EncryptKey)
	if err != nil {
		return nil, err
	}

	statsRepo := repo.NewStatsRepository(pool)

	// The /v1 pipeline (design section 3.1): one proxy, one forwarder, and
	// the shared Redis-backed guards. Key lifecycle changes invalidate the
	// auth cache so revocation beats the 60s TTL.
	authCache := gateway.NewAuthCacheInvalidator(redisClient)
	keySvc := apikey.New(repo.NewAPIKeyRepository(pool), &apikey.Config{Invalidator: authCache})
	arrears := billing.NewRedisArrearsStore(redisClient)
	breaker := gateway.NewBreaker(redisClient)
	rules := billing.NewRuleCache(redisClient, billing.RepoRuleSource{Rules: repo.NewPriceRuleRepository(pool)})
	freezer := billing.NewFreezer(redisClient)
	settler := billing.NewSettler(pool, freezer, arrears)
	v1 := gateway.NewService(
		gateway.NewKeyAuthn(repo.NewAPIKeyRepository(pool), redisClient, arrears).WithArrearsSwitch(settingsReader),
		gateway.NewLimiter(redisClient),
		gateway.NewRouteSelector(repo.NewModelRouteRepository(pool)),
		gateway.NewPicker(breaker, gateway.NewChannelThrottle(redisClient)),
		gateway.NewForwarder(gateway.NewProxy(), func(sealed string) (string, error) {
			return crypto.Open(encryptKey, sealed)
		}),
		rules, freezer, settler,
		repo.NewAlertRepository(pool),
	)

	// Background jobs of design 3.8 (channel health / order timeout /
	// freeze sweep / balance placeholder), Redis-lock coordinated. Tied to
	// no request context; process shutdown tears the goroutines down.
	scheduler.Start(context.Background(), scheduler.Deps{
		Redis: redisClient,
		Pool:  pool,
		Probes: scheduler.NewHealthInspector(
			redisClient, pool,
			probeAdapter{tester: adminsvc.NewChannelTester(pool, encryptKey)},
			50, 10,
		),
		Webhook: os.Getenv("ALERT_WEBHOOK_URL"),
	})

	return router.New(router.Deps{
		Auth:        authSvc,
		Tokens:      tokens,
		Sessions:    sessions,
		Keys:        keySvc,
		Orders:      ordersvc.New(repo.NewOrderRepository(pool), pool),
		Panel:       repo.NewUserPanelRepository(pool),
		Prices:      repo.NewModelPriceRepository(pool),
		Rules:       rules,
		PublicStats: publicStatus{stats: statsRepo, rules: rules},
		V1:          v1,
		V1Authn:     gateway.NewKeyAuthn(repo.NewAPIKeyRepository(pool), redisClient, arrears),
		V1Models: openaihandler.ModelsDeps{
			Prices: repo.NewModelPriceRepository(pool),
			Rules:  rules,
		},
		Providers: repo.NewProviderRepository(pool),
		Channels: adminsvc.NewChannelService(
			repo.NewChannelRepository(pool),
			repo.NewProviderRepository(pool),
			repo.NewAuditRepository(pool),
			breaker,
			func(plaintext string) (string, error) { return crypto.Seal(encryptKey, plaintext) },
		),
		Pricing: &adminhandler.Pricing{
			Prices: repo.NewModelPriceRepository(pool),
			Maps:   repo.NewChannelModelRepository(pool),
			Rules:  repo.NewPriceRuleRepository(pool),
			Quoter: rules,
		},
		AdminOrders: ordersvc.NewAdmin(repo.NewOrderRepository(pool), pool, repo.NewAuditRepository(pool)),
		Settlements: billing.NewSettlements(pool, arrears, repo.NewAuditRepository(pool)),
		Users:       adminsvc.NewUsers(pool, repo.NewAuditRepository(pool), tokens),
		AdminKeys:   keySvc,
		Invites:     adminhandler.NewInvites(repo.NewInviteAdminRepository(pool), pool),
		Announce:    adminhandler.NewAnnouncements(repo.NewAnnouncementRepository(pool)),
		PublicAnnc:  adminhandler.NewAnnouncements(repo.NewAnnouncementRepository(pool)),
		Settings:    adminsvc.NewSettings(repo.NewSettingRepository(pool), repo.NewAuditRepository(pool), redisClient),
		Admin:       adminhandler.Auditor{Audit: repo.NewAuditRepository(pool)},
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
