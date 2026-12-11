// operations.go: gin adapters for the M3 management endpoints — invites,
// announcements, settings — plus the public announcements read.
package admin

import (
	"context"
	"errors"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/repo"
	adminsvc "ai-api-hub/internal/service/admin"
)

// MountOperations attaches the invite/announcement/settings routes plus the
// alert resolve write (the alerts list read lives in queries.go's
// MountQueries — the repo-direct read routes have no service layer, and the
// resolve write needs the shared Auditor, which is why it mounts here with
// the other mutations).
func MountOperations(g *gin.RouterGroup, invites *InvitesService, announcements *AnnouncementsService,
	settings *adminsvc.SettingsService, alerts *repo.AlertRepository, auditor Auditor) {
	if invites != nil {
		g.POST("/invites", createInvites(invites))
		g.GET("/invites", listInvites(invites))
		g.PUT("/invites/:id", updateInvite(invites))
		g.DELETE("/invites/:id", deleteInvite(invites))
	}
	if announcements != nil {
		g.GET("/announcements", listAnnouncements(announcements))
		g.POST("/announcements", createAnnouncement(announcements))
		g.PUT("/announcements/:id", updateAnnouncement(announcements))
		g.DELETE("/announcements/:id", deleteAnnouncement(announcements))
	}
	if settings != nil {
		g.GET("/settings", getSettings(settings))
		g.PUT("/settings", putSettings(settings))
	}
	if alerts != nil {
		g.POST("/alerts/:id/resolve", resolveAlert(alerts, auditor))
	}
}

// --- invites ---------------------------------------------------------------

func createInvites(svc *InvitesService) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Count   int `json:"count"`
			MaxUses int `json:"max_uses"`
		}
		if err := httpx.DecodeJSON(c, &req); err != nil {
			httpx.Error(c, err)
			return
		}
		adminID, _ := middleware.AdminID(c)
		codes, err := svc.Create(c.Request.Context(), adminID, req.Count, req.MaxUses)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		// 一次性展示/导出 (design 5.3) — the only response carrying the codes.
		httpx.OK(c, gin.H{"codes": codes})
	}
}

// inviteSortKeys is the /invites sort whitelist: front-end field name → SQL
// expression over the invites alias.
var inviteSortKeys = map[string]string{
	"created_at": "i.created_at",
	"used_count": "i.used_count",
	"max_uses":   "i.max_uses",
}

func listInvites(svc *InvitesService) gin.HandlerFunc {
	return func(c *gin.Context) {
		page, pageSize := adminPaging(c)
		orderBy, err := sortClause(c, inviteSortKeys, "")
		if err != nil {
			httpx.Error(c, err)
			return
		}
		result, err := svc.List(c.Request.Context(), orderBy, page, pageSize)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}

func updateInvite(svc *InvitesService) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var req struct {
			MaxUses *int    `json:"max_uses"`
			Status  *string `json:"status"`
		}
		if err := httpx.DecodeJSON(c, &req); err != nil {
			httpx.Error(c, err)
			return
		}
		if err := svc.Update(c.Request.Context(), id, req.MaxUses, req.Status); err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, nil)
	}
}

func deleteInvite(svc *InvitesService) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		if err := svc.Delete(c.Request.Context(), id); err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, nil)
	}
}

// --- announcements ----------------------------------------------------------

// AnnouncementsService manages announcements (design 5.3 公告).
type AnnouncementsService struct {
	repo *repo.AnnouncementRepository
}

// NewAnnouncements wires the service.
func NewAnnouncements(repo *repo.AnnouncementRepository) *AnnouncementsService {
	return &AnnouncementsService{repo: repo}
}

func (s *AnnouncementsService) Create(ctx context.Context, title, content, level string) (repo.Announcement, error) {
	if title == "" || content == "" {
		return repo.Announcement{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：title/content")
	}
	created, err := s.repo.Create(ctx, title, content, defaultStatus(level, "normal"))
	if err != nil {
		return repo.Announcement{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return created, nil
}

func (s *AnnouncementsService) Update(ctx context.Context, id int64, title, content, level, status string) (repo.Announcement, error) {
	updated, err := s.repo.Update(ctx, id, title, content, defaultStatus(level, "normal"), defaultStatus(status, "on"))
	if errors.Is(err, repo.ErrNotFound) {
		return repo.Announcement{}, apperr.New(apperr.CodeNotFound).WithCause(err)
	}
	if err != nil {
		return repo.Announcement{}, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return updated, nil
}

func (s *AnnouncementsService) Delete(ctx context.Context, id int64) error {
	if err := s.repo.Delete(ctx, id); err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return apperr.New(apperr.CodeNotFound).WithCause(err)
		}
		return apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return nil
}

func (s *AnnouncementsService) List(ctx context.Context) ([]repo.Announcement, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return rows, nil
}

// ListPublished is the public read of design 5.2 (仅 status=on).
func (s *AnnouncementsService) ListPublished(ctx context.Context) ([]repo.Announcement, error) {
	rows, err := s.repo.ListPublished(ctx)
	if err != nil {
		return nil, apperr.New(apperr.CodeInternal).WithCause(err)
	}
	return rows, nil
}

func announcementBody(a repo.Announcement) gin.H {
	return gin.H{
		"id": a.ID, "title": a.Title, "content": a.Content, "level": a.Level,
		"status": a.Status, "published_at": a.PublishedAt, "created_at": a.CreatedAt,
	}
}

func listAnnouncements(svc *AnnouncementsService) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := svc.List(c.Request.Context())
		if err != nil {
			httpx.Error(c, err)
			return
		}
		items := make([]gin.H, 0, len(rows))
		for _, a := range rows {
			items = append(items, announcementBody(a))
		}
		httpx.OK(c, gin.H{"items": items, "total": len(items), "page": 1, "page_size": len(items)})
	}
}

func createAnnouncement(svc *AnnouncementsService) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Title   string `json:"title"`
			Content string `json:"content"`
			Level   string `json:"level"`
		}
		if err := httpx.DecodeJSON(c, &req); err != nil {
			httpx.Error(c, err)
			return
		}
		created, err := svc.Create(c.Request.Context(), req.Title, req.Content, req.Level)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, announcementBody(created))
	}
}

func updateAnnouncement(svc *AnnouncementsService) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var req struct {
			Title   string `json:"title"`
			Content string `json:"content"`
			Level   string `json:"level"`
			Status  string `json:"status"`
		}
		if err := httpx.DecodeJSON(c, &req); err != nil {
			httpx.Error(c, err)
			return
		}
		updated, err := svc.Update(c.Request.Context(), id, req.Title, req.Content, req.Level, req.Status)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, announcementBody(updated))
	}
}

func deleteAnnouncement(svc *AnnouncementsService) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		if err := svc.Delete(c.Request.Context(), id); err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, nil)
	}
}

// --- alerts resolve ---------------------------------------------------------

// resolveAlert handles POST /api/admin/alerts/:id/resolve (design 4.13
// 告警手动 resolve). Semantics, matching repo.AlertRepository.Resolve:
//
//   - open row flipped        → 200, one audit row (alert.resolve)
//   - already resolved        → 200, no second audit row (idempotent repeat —
//     double clicks and network retries are normal for this endpoint, and
//     resolve has no side effect beyond the state flip, so a success answer
//     beats a 409 the front-end would have to special-case)
//   - unknown id              → 404
//
// The audit detail records only the state change; the alert row itself is the
// operational record.
func resolveAlert(alerts *repo.AlertRepository, auditor Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		resolved, err := alerts.Resolve(c.Request.Context(), id)
		if errors.Is(err, repo.ErrNotFound) {
			httpx.Error(c, apperr.New(apperr.CodeNotFound).WithCause(err))
			return
		}
		if err != nil {
			httpx.Error(c, apperr.New(apperr.CodeInternal).WithCause(err))
			return
		}
		if resolved {
			auditor.Write(c.Request.Context(), c, "alert.resolve", "alert", id,
				map[string]any{"status": "resolved"})
		}
		httpx.OK(c, nil)
	}
}

// --- settings ---------------------------------------------------------------

func getSettings(svc *adminsvc.SettingsService) gin.HandlerFunc {
	return func(c *gin.Context) {
		all, err := svc.GetAll(c.Request.Context())
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, all)
	}
}

func putSettings(svc *adminsvc.SettingsService) gin.HandlerFunc {
	return func(c *gin.Context) {
		var updates map[string]string
		if err := httpx.DecodeJSON(c, &updates); err != nil {
			httpx.Error(c, err)
			return
		}
		adminID, _ := middleware.AdminID(c)
		result, err := svc.Put(c.Request.Context(), adminID, updates)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}
