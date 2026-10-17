// announcements.go: GET /api/announcements (design 5.2, 免登录) — the
// published page for the console banner.
package user

import (
	"context"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/repo"
)

// AnnouncementReader is the public announcements read; the admin service
// exposes it via ListPublished.
type AnnouncementReader interface {
	ListPublished(ctx context.Context) ([]repo.Announcement, error)
}

// PublicAnnouncements handles GET /api/announcements (no envelope change:
// the shared business envelope wraps the list).
func PublicAnnouncements(svc AnnouncementReader) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := svc.ListPublished(c.Request.Context())
		if err != nil {
			httpx.Error(c, err)
			return
		}
		items := make([]gin.H, 0, len(rows))
		for _, a := range rows {
			items = append(items, gin.H{
				"id": a.ID, "title": a.Title, "content": a.Content, "level": a.Level,
				"published_at": a.PublishedAt,
			})
		}
		httpx.OK(c, gin.H{"items": items, "total": len(items), "page": 1, "page_size": len(items)})
	}
}
