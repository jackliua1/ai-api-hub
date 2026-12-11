// Package router wires the HTTP surface of the gateway (plan Task 7): the
// public authentication routes, the JWT-protected user panel, and the
// infrastructure probes of design section 5.5. It is the only place that
// knows paths and middleware chains; handlers and services stay wiring-free,
// and every dependency arrives as a narrow interface so tests can build the
// whole engine without PostgreSQL or Redis.
//
//	main.go builds the production Deps; router.New returns the engine.
package router

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/gateway"
	handler "ai-api-hub/internal/handler"
	adminhandler "ai-api-hub/internal/handler/admin"
	openaihandler "ai-api-hub/internal/handler/openai"
	handleruser "ai-api-hub/internal/handler/user"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/repo"
	adminsvc "ai-api-hub/internal/service/admin"
	"ai-api-hub/internal/service/apikey"
	"ai-api-hub/internal/service/auth"
)

// probeTimeout bounds each /healthz and /readyz execution so a wedged
// dependency cannot hold the probe (and the Docker healthcheck) open.
const probeTimeout = 2 * time.Second

// AuthService is the account capability the routes need; *auth.Service is the
// production implementation, tests substitute fakes.
type AuthService interface {
	Register(ctx context.Context, in auth.RegisterInput) (auth.RegisterResult, error)
	VerifyPassword(ctx context.Context, username, password string) (repo.User, error)
	Profile(ctx context.Context, userID int64) (repo.User, error)
	ChangePassword(ctx context.Context, userID int64, oldPassword, newPassword string) error
}

// TokenService issues, invalidates and parses JWT sessions; *auth.TokenService
// is the production implementation. Parse is shared with the authentication
// middleware through middleware.TokenParser.
type TokenService interface {
	middleware.TokenParser
	Login(ctx context.Context, userID int64, role string) (token string, jti string, expiresAt time.Time, err error)
	Logout(ctx context.Context, jti string) error
}

// Probe is one dependency of /healthz (design section 5.5: DB ping, Redis
// ping). Name is the JSON key the report carries; production passes the
// pool's and the client's Ping methods.
type Probe struct {
	Name string
	Ping func(ctx context.Context) error
}

// Deps is the complete dependency set of the HTTP surface. Every field is a
// narrow interface or function, which is what lets handler_test.go assemble
// the entire engine against in-memory fakes.
type Deps struct {
	// Auth serves register, login, profile and password change.
	Auth AuthService
	// Tokens mints and invalidates sessions and parses bearer tokens.
	Tokens TokenService
	// Sessions reports session liveness for the authentication middleware
	// (auth.SessionStore.Exists).
	Sessions auth.SessionStore
	// Keys serves the API key lifecycle routes.
	Keys handleruser.KeyService

	// Probes are reported by /healthz; nil means no dependencies to report
	// and the probe always succeeds.
	Probes []Probe
	// Ready reports migration readiness for /readyz (design section 5.5:
	// 迁移未完成时 503); nil means always ready.
	Ready func(ctx context.Context) error

	// V1 is the assembled /v1 chat pipeline; nil disables the OpenAI
	// domain (M1-only deployments and plain router tests).
	V1 *gateway.Service
	// V1Authn authenticates sk- keys for the key-scoped /v1 reads.
	V1Authn *gateway.KeyAuthn
	// V1Models carries the /v1/models read dependencies.
	V1Models openaihandler.ModelsDeps

	// Orders serves the user-side recharge endpoints; nil disables them.
	Orders         handleruser.OrderService
	Panel          handleruser.PanelRepo
	ProfileMetrics handleruser.ProfileEnricher

	// Admin services; nil disables the admin panel (plain router tests).
	Providers     adminhandler.ProviderRepo
	Channels      adminhandler.ChannelService
	Pricing       *adminhandler.Pricing
	AdminOrders   adminhandler.OrderAdminService
	OrderProofs   adminhandler.OrderProofReader
	UploadRoot    string // shared with user uploads; empty defaults to uploads
	Settlements   adminhandler.SettlementService
	Users         adminhandler.UsersAdminService
	AdminKeys     *apikey.Service
	Invites       *adminhandler.InvitesService
	Announce      *adminhandler.AnnouncementsService
	Settings      *adminsvc.SettingsService
	PublicAnnc    *adminhandler.AnnouncementsService
	AuditQuery    *repo.AuditQueryRepository
	RequestSearch *repo.RequestSearchRepository
	Alerts        *repo.AlertRepository
	Stats         adminhandler.StatsReader
	ChannelTest   *adminsvc.ChannelTester
	Prices        *repo.ModelPriceRepository
	Rules         *billing.RuleCache
	PublicStats   handleruser.StatusReader
	Admin         adminhandler.Auditor
}

// New builds the engine. Middleware order matters: RequestID first so the
// id is set (and echoed) before anything can log or panic, then Recovery,
// then the access log.
func New(d Deps) *gin.Engine {
	r := gin.New()
	r.Use(middleware.RequestID(), middleware.Recovery(), gin.Logger())
	// Trust only private-network proxies (design section 6: 仅信任 Nginx 一层,
	// 反代网段 = 本机 + RFC1918): a spoofed X-Forwarded-For from outside must
	// not drive the IP whitelist or usage_logs.client_ip.
	if err := r.SetTrustedProxies([]string{"127.0.0.1", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}); err != nil {
		// Never happens with literal CIDRs; fail loud if the list corrupts.
		panic(err)
	}

	r.GET("/healthz", healthz(d.Probes))
	r.GET("/readyz", readyz(d.Ready))

	// Public: the authentication entry points (design section 5.2).
	r.POST("/api/auth/register", handler.Register(d.Auth, d.Tokens))
	if d.PublicAnnc != nil {
		r.GET("/api/announcements", handleruser.PublicAnnouncements(d.PublicAnnc))
	}
	if d.Prices != nil {
		r.GET("/api/prices", handleruser.PublicPrices(d.Prices, d.Rules))
	}
	if d.PublicStats != nil {
		r.GET("/api/status", handleruser.PublicStatus(d.PublicStats))
	}
	r.POST("/api/auth/login", handler.Login(d.Auth, d.Tokens))

	// Authenticated: everything that must know who is calling. The
	// middleware rejects missing/invalid/evicted credentials with 40100
	// before any handler runs.
	authed := r.Group("", middleware.Authenticate(d.Tokens, d.Sessions))
	authed.POST("/api/auth/logout", handler.Logout(d.Tokens))

	// Admin panel (design section 5.3): JWT + role=admin. Task 16 mounts
	// the model/price/rule handlers on the same group.
	MountAdmin(authed.Group("/api/admin", middleware.AdminOnly()), adminhandler.AdminDeps{
		Providers: d.Providers, Channels: d.Channels, Pricing: d.Pricing,
		AdminOrders: d.AdminOrders, OrderProofs: d.OrderProofs, UploadRoot: d.UploadRoot,
		Settlements: d.Settlements,
		Users:       d.Users, AdminKeys: d.AdminKeys,
		Invites: d.Invites, Announce: d.Announce, Settings: d.Settings,
		Auditor:    d.Admin,
		AuditQuery: d.AuditQuery, RequestSearch: d.RequestSearch,
		Alerts: d.Alerts,
		Stats:  d.Stats, ChannelTest: d.ChannelTest,
		Panel: d.Panel,
	})
	authed.GET("/api/user/profile", handleruser.Profile(d.Auth, d.ProfileMetrics))
	authed.PUT("/api/user/password", handleruser.ChangePassword(d.Auth))
	authed.GET("/api/user/keys", handleruser.ListKeys(d.Keys))
	authed.POST("/api/user/keys", handleruser.IssueKey(d.Keys))
	authed.PUT("/api/user/keys/:id", handleruser.UpdateKey(d.Keys))
	authed.DELETE("/api/user/keys/:id", handleruser.RevokeKey(d.Keys))
	if d.Orders != nil {
		authed.GET("/api/user/orders", handleruser.ListOrders(d.Orders))
		authed.POST("/api/user/orders", handleruser.CreateOrder(d.Orders))
		authed.POST("/api/user/orders/:id/cancel", handleruser.CancelOrder(d.Orders))
	}
	if d.Panel != nil {
		authed.GET("/api/user/usage", handleruser.UserUsage(d.Panel))
		authed.GET("/api/user/transactions", handleruser.UserTransactions(d.Panel))
		authed.GET("/api/user/requests", handleruser.UserRequests(d.Panel))
		authed.GET("/api/user/export", handleruser.ExportCSV(d.Panel))
	}

	// OpenAI-compatible domain (design section 5.1): sk-key authenticated,
	// NOT the JWT group. Nginx already streams /v1/ unbuffered.
	if d.V1 != nil {
		r.POST("/v1/chat/completions", openaihandler.ChatCompletion(d.V1))
		r.POST("/v1/messages", openaihandler.Messages(d.V1))
		r.POST("/v1/responses", openaihandler.Responses(d.V1))
	}
	if d.V1 != nil && d.V1Authn != nil {
		r.GET("/v1/models", openaihandler.Models(func(ctx context.Context, key, ip, model string) ([]string, error) {
			authed, err := d.V1Authn.Authenticate(ctx, key, ip, model)
			if err != nil {
				return nil, err
			}
			return authed.AllowedModels, nil
		}, d.V1Models))
	}

	return r
}

// MountAdmin attaches the /api/admin handler set to an already-guarded
// group (the caller owns the Authenticate+AdminOnly chain). Nil dependencies
// mount nothing, so partial deployments stay routable.
func MountAdmin(admin *gin.RouterGroup, deps adminhandler.AdminDeps) {
	if deps.Providers != nil {
		admin.GET("/providers", adminhandler.ListProviders(deps.Providers))
		admin.POST("/providers", adminhandler.CreateProvider(deps.Providers, deps.Auditor))
		admin.GET("/providers/:id", adminhandler.GetProvider(deps.Providers))
		admin.PUT("/providers/:id", adminhandler.UpdateProvider(deps.Providers, deps.Auditor))
		admin.DELETE("/providers/:id", adminhandler.DeleteProvider(deps.Providers, deps.Auditor))
	}
	if deps.Channels != nil {
		admin.GET("/channels", adminhandler.ListChannels(deps.Channels))
		admin.POST("/channels", adminhandler.CreateChannel(deps.Channels, deps.Auditor))
		admin.GET("/channels/:id", adminhandler.GetChannel(deps.Channels))
		admin.PUT("/channels/:id", adminhandler.UpdateChannel(deps.Channels, deps.Auditor))
		admin.DELETE("/channels/:id", adminhandler.DeleteChannel(deps.Channels, deps.Auditor))
		admin.POST("/channels/:id/enable", adminhandler.EnableChannel(deps.Channels, deps.Auditor))
	}
	if deps.Pricing != nil {
		deps.Pricing.Mount(admin)
	}
	if deps.AdminOrders != nil {
		admin.GET("/orders", adminhandler.ListOrdersAdmin(deps.AdminOrders))
		admin.POST("/orders/:id/confirm", adminhandler.ConfirmOrder(deps.AdminOrders, deps.Auditor))
		admin.POST("/orders/:id/reject", adminhandler.RejectOrder(deps.AdminOrders, deps.Auditor))
	}
	if deps.OrderProofs != nil {
		root := deps.UploadRoot
		if root == "" {
			root = "uploads"
		}
		admin.GET("/orders/:id/proof", adminhandler.OrderProof(deps.OrderProofs, root))
	}
	adminhandler.MountUsers(admin, deps.Users, deps.AdminKeys, deps.Auditor, deps.Panel)
	adminhandler.MountOperations(admin, deps.Invites, deps.Announce, deps.Settings, deps.Alerts, deps.Auditor)
	adminhandler.MountQueries(admin, deps.AuditQuery, deps.RequestSearch, deps.Alerts, deps.ChannelTest)
	adminhandler.MountStats(admin, deps.Stats)
	if deps.Settlements != nil {
		admin.GET("/settlements", adminhandler.ListSettlements(deps.Settlements))
		admin.POST("/settlements/:id/collect", adminhandler.CollectSettlement(deps.Settlements, deps.Auditor))
		admin.POST("/settlements/:id/waive", adminhandler.WaiveSettlement(deps.Settlements, deps.Auditor))
	}
}

// healthz reports liveness plus per-dependency probes (design section 5.5):
// 200 {"status":"ok","postgres":true,...} or, if any probe fails, 503 with
// "unavailable" and every dependency's individual result — the shape Docker
// healthchecks and Nginx upstream probes consume (status code only).
func healthz(probes []Probe) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), probeTimeout)
		defer cancel()

		report := gin.H{}
		healthy := true
		for _, p := range probes {
			ok := p.Ping(ctx) == nil
			report[p.Name] = ok
			healthy = healthy && ok
		}
		if healthy {
			report["status"] = "ok"
			c.JSON(http.StatusOK, report)
			return
		}
		report["status"] = "unavailable"
		c.JSON(http.StatusServiceUnavailable, report)
	}
}

// readyz reports migration readiness (design section 5.5: 迁移未完成时 503,
// 滚动升级用): the Compose `migrate` one-shot must have recorded at least its
// schema before the gateway admits traffic.
func readyz(ready func(ctx context.Context) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), probeTimeout)
		defer cancel()

		if ready != nil && ready(ctx) != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	}
}
