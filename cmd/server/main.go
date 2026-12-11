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
	profilesvc "ai-api-hub/internal/service/profile"
	"ai-api-hub/internal/webhook"
)

const shutdownTimeout = 10 * time.Second

var startScheduler = scheduler.Start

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

	engine, err := buildEngine(ctx, cfg, pool, redisClient)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           engine,
		ReadHeaderTimeout: 5 * time.Second,
		// Streams deliberately have no WriteTimeout (a long SSE answer is
		// legitimate), but idle keep-alive connections must not squat on
		// file descriptors forever.
		IdleTimeout: 90 * time.Second,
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

func buildEngine(ctx context.Context, cfg config.Config, pool *pgxpool.Pool, redisClient *redis.Client) (*gin.Engine, error) {
	sessions := auth.NewRedisSessionStore(redisClient)
	tokens, err := auth.NewTokenService(cfg.JWTSecret, sessions, 0)
	if err != nil {
		return nil, err
	}

	handleruser.UploadRoot = "uploads" // proof reads and writes share the local upload root

	// register_mode and the arrears switch live in the settings table
	// (design 4.10), read through the 30s-cached reader. The same reader
	// backs every runtime tunable wired below (per-key limiter fallbacks,
	// login lockout, health thresholds, non-stream retry budget) so a
	// settings change lands without a restart.
	settingsReader := adminsvc.NewReader(repo.NewSettingRepository(pool), redisClient)
	authSvc := auth.New(
		repo.NewUserRepository(pool),
		auth.NewRedisFailureStore(redisClient, 0),
		settingsReader.RegisterMode,
		&auth.Config{Sessions: tokens, FailThresholdFn: settingsReader.LoginFailThreshold},
	)
	encryptKey, err := crypto.KeyFromString(cfg.EncryptKey)
	if err != nil {
		return nil, err
	}

	statsRepo := repo.NewStatsRepository(pool)
	ordersRepo := repo.NewOrderRepository(pool)
	channelTester := adminsvc.NewChannelTester(pool, encryptKey)

	// Shared repo handles — each is a stateless wrapper around the pool, so
	// construct once and reuse across every consumer below.
	apiKeys := repo.NewAPIKeyRepository(pool)
	modelPrices := repo.NewModelPriceRepository(pool)
	announcements := repo.NewAnnouncementRepository(pool)
	auditRepo := repo.NewAuditRepository(pool)
	providers := repo.NewProviderRepository(pool)
	alertsRepo := repo.NewAlertRepository(pool)

	// The /v1 pipeline (design section 3.1): one proxy, one forwarder, and
	// the shared Redis-backed guards. Key lifecycle changes invalidate the
	// auth cache so revocation beats the 60s TTL.
	authCache := gateway.NewAuthCacheInvalidator(redisClient)
	keySvc := apikey.New(apiKeys, &apikey.Config{Invalidator: authCache})
	arrears := billing.NewRedisArrearsStore(redisClient)
	breaker := gateway.NewBreaker(redisClient)
	rules := billing.NewRuleCache(redisClient, billing.RepoRuleSource{Rules: repo.NewPriceRuleRepository(pool)})
	freezer := billing.NewFreezer(redisClient)
	profileMetrics := profilesvc.New(settingsReader, freezer, arrears,
		modelPrices, repo.NewUserPanelRepository(pool))
	settler := billing.NewSettler(pool, freezer, arrears)
	// One webhook pusher shared by both alert raisers (design 4.13): the
	// gateway's settlement/all-channels-failed paths and the scheduler's
	// health tick. ALERT_WEBHOOK_URL unset = row-only alerts.
	alertPusher := webhook.NewAlertPusher(os.Getenv("ALERT_WEBHOOK_URL"))

	v1 := gateway.NewService(
		gateway.NewKeyAuthn(apiKeys, redisClient, arrears).WithArrearsSwitch(settingsReader),
		// Per-key RPM/concurrency defaults and the non-stream retry budget
		// come from the settings reader; keys with their own columns win.
		gateway.NewLimiter(redisClient).WithKeyDefaults(settingsReader),
		gateway.NewRouteSelector(repo.NewModelRouteRepository(pool)),
		gateway.NewPicker(breaker, gateway.NewChannelThrottle(redisClient)),
		gateway.NewForwarder(gateway.NewProxy(), func(sealed string) (string, error) {
			return crypto.Open(encryptKey, sealed)
		}).WithRetryLimit(settingsReader),
		rules, freezer, settler,
		alertsRepo,
	).WithAlertPusher(alertPusher)

	// Background jobs of design 3.8 (channel health / order timeout / freeze
	// sweep / upstream balance), Redis-lock coordinated. Bound to the signal
	// context so Ctrl-C/TERM stops the tickers together with the HTTP server
	// (an in-flight tick still finishes: jobs run under WithoutCancel).
	startScheduler(ctx, scheduler.Deps{
		Redis: redisClient,
		Pool:  pool,
		// fail_pct / probe_samples are read from the settings reader at the
		// start of each tick (design 3.8 tunables); the shared webhook pusher
		// turns ALERT_WEBHOOK_URL into the design-4.13 alert mirror.
		Probes: scheduler.NewHealthInspector(
			redisClient, pool,
			probeAdapter{tester: channelTester},
			settingsReader,
			alertPusher,
		),
		// Same master key the forwarder decrypts channel keys with: the
		// balance tick opens each channel's key the same way.
		Decrypt: func(sealed string) (string, error) {
			return crypto.Open(encryptKey, sealed)
		},
	})

	return router.New(router.Deps{
		Auth:           authSvc,
		Tokens:         tokens,
		Sessions:       sessions,
		Keys:           keySvc,
		Orders:         ordersvc.New(ordersRepo, pool),
		Panel:          repo.NewUserPanelRepository(pool),
		ProfileMetrics: profileMetrics,
		Prices:         modelPrices,
		Rules:          rules,
		PublicStats:    publicStatus{stats: statsRepo, rules: rules},
		V1:             v1,
		V1Authn:        gateway.NewKeyAuthn(apiKeys, redisClient, arrears),
		V1Models: openaihandler.ModelsDeps{
			Prices: modelPrices,
			Rules:  rules,
		},
		Providers: providers,
		Channels: adminsvc.NewChannelService(
			repo.NewChannelRepository(pool),
			providers,
			auditRepo,
			breaker,
			func(plaintext string) (string, error) { return crypto.Seal(encryptKey, plaintext) },
		),
		Pricing: &adminhandler.Pricing{
			Prices: modelPrices,
			Maps:   repo.NewChannelModelRepository(pool),
			Rules:  repo.NewPriceRuleRepository(pool),
			Quoter: rules,
		},
		AdminOrders:   ordersvc.NewAdmin(ordersRepo, pool, auditRepo),
		OrderProofs:   ordersRepo,
		UploadRoot:    handleruser.UploadRoot,
		AuditQuery:    repo.NewAuditQueryRepository(pool),
		RequestSearch: repo.NewRequestSearchRepository(pool),
		Alerts:        alertsRepo,
		Stats:         statsRepo,
		ChannelTest:   channelTester,
		Settlements:   billing.NewSettlements(pool, arrears, auditRepo),
		Users:         adminsvc.NewUsers(pool, auditRepo, tokens),
		AdminKeys:     keySvc,
		Invites:       adminhandler.NewInvites(repo.NewInviteAdminRepository(pool), pool),
		Announce:      adminhandler.NewAnnouncements(announcements),
		PublicAnnc:    adminhandler.NewAnnouncements(announcements),
		Settings:      adminsvc.NewSettings(repo.NewSettingRepository(pool), auditRepo, redisClient),
		Admin:         adminhandler.Auditor{Audit: auditRepo},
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
