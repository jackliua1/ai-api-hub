// Package admin holds the /api/admin handlers (design section 5.3, minimal
// M2 scope): provider/channel CRUD and the model/price/rule management.
// Every mutation writes an audit row; every response uses the shared
// envelope; no handler returns key material of any kind.
package admin

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/gin-gonic/gin"

	handleruser "ai-api-hub/internal/handler/user"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/repo"
	adminsvc "ai-api-hub/internal/service/admin"
	"ai-api-hub/internal/service/apikey"
)

// AdminDeps is the complete admin panel dependency set — one struct so the
// mount signature stops growing with every M3 endpoint group.
type AdminDeps struct {
	Providers   ProviderRepo
	Channels    ChannelService
	Pricing     *Pricing
	AdminOrders OrderAdminService
	OrderProofs OrderProofReader
	UploadRoot  string
	Settlements SettlementService
	Users       UsersAdminService
	AdminKeys   *apikey.Service
	Invites     *InvitesService
	Announce    *AnnouncementsService
	Settings    *adminsvc.SettingsService
	Auditor     Auditor

	// Read-only query repositories (audit/requests/alerts/stats).
	AuditQuery    *repo.AuditQueryRepository
	RequestSearch *repo.RequestSearchRepository
	Alerts        *repo.AlertRepository
	Stats         StatsReader
	ChannelTest   *adminsvc.ChannelTester
	Panel         handleruser.PanelRepo
}

// Auditor is the shared audit trail writer of the admin handlers: it
// captures the admin id from the verified claims and never lets a failed
// trail row break the business mutation (design 4.10: 审计与业务解耦).
type Auditor struct {
	Audit *repo.AuditRepository
}

// Write records one action; failures are logged, not propagated.
func (a Auditor) Write(ctx context.Context, c *gin.Context, action, targetType string, targetID int64, detail any) {
	if a.Audit == nil {
		return
	}
	adminID, ok := middleware.AdminID(c)
	if !ok {
		return
	}
	var raw []byte
	if detail != nil {
		raw, _ = json.Marshal(detail)
	}
	if err := a.Audit.Write(ctx, repo.AuditInput{
		AdminID: adminID, Action: action, TargetType: targetType,
		TargetID: targetID, Detail: raw, IP: c.ClientIP(),
	}); err != nil {
		slog.Warn("admin: audit write failed", "action", action, "error", err)
	}
}
