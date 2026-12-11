// channels.go: /api/admin/channels CRUD + enable (design section 5.3).
// The plaintext API key is write-only: it arrives in the body, gets sealed
// in the service, and NO response ever carries it or its ciphertext.
package admin

import (
	"context"
	"errors"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/service/admin"
)

// ChannelService is the slice the channel handlers use; *admin.ChannelService
// in production.
type ChannelService interface {
	Create(ctx context.Context, adminID int64, in admin.ChannelInput) (repo.Channel, error)
	Update(ctx context.Context, adminID, channelID int64, in admin.ChannelInput) (repo.Channel, error)
	Delete(ctx context.Context, adminID, channelID int64) error
	Enable(ctx context.Context, adminID, channelID int64) (repo.Channel, error)
	List(ctx context.Context) ([]repo.Channel, error)
	GetByID(ctx context.Context, id int64) (repo.Channel, error)
}

// channelRequest is the create/update body. api_key is write-only.
type channelRequest struct {
	Name         string            `json:"name"`
	ProviderID   int64             `json:"provider_id"`
	Protocol     *string           `json:"protocol"`
	BaseURL      string            `json:"base_url"`
	APIKey       string            `json:"api_key"`
	Weight       int               `json:"weight"`
	Priority     int               `json:"priority"`
	TimeoutMs    int               `json:"timeout_ms"`
	RateLimitRPM *int              `json:"rate_limit_rpm"`
	ExtraHeaders map[string]string `json:"extra_headers"`
	Status       string            `json:"status"`
}

func (r channelRequest) input() admin.ChannelInput {
	wireProtocol := ""
	if r.Protocol != nil {
		wireProtocol = *r.Protocol
	}
	return admin.ChannelInput{
		Name: r.Name, ProviderID: r.ProviderID, Protocol: wireProtocol, BaseURL: r.BaseURL,
		APIKey: r.APIKey, Weight: r.Weight, Priority: r.Priority,
		TimeoutMs: r.TimeoutMs, RateLimitRPM: r.RateLimitRPM,
		ExtraHeaders: r.ExtraHeaders, Status: defaultStatus(r.Status, repo.ChannelStatusEnabled),
	}
}

// ListChannels handles GET /api/admin/channels.
func ListChannels(svc ChannelService) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := svc.List(c.Request.Context())
		if err != nil {
			httpx.Error(c, apperr.New(apperr.CodeInternal).WithCause(err))
			return
		}
		items := make([]gin.H, 0, len(rows))
		for _, ch := range rows {
			items = append(items, channelBody(ch))
		}
		httpx.OK(c, gin.H{"items": items, "total": len(items), "page": 1, "page_size": len(items)})
	}
}

// GetChannel handles GET /api/admin/channels/:id.
func GetChannel(svc ChannelService) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		ch, err := svc.GetByID(c.Request.Context(), id)
		if err != nil {
			httpx.Error(c, mapChannelErr(err))
			return
		}
		httpx.OK(c, channelBody(ch))
	}
}

// CreateChannel handles POST /api/admin/channels.
func CreateChannel(svc ChannelService, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := decodeChannel(c)
		if !ok {
			return
		}
		adminID, _ := middleware.AdminID(c)
		created, err := svc.Create(c.Request.Context(), adminID, req.input())
		if err != nil {
			httpx.Error(c, mapChannelErr(err))
			return
		}
		httpx.OK(c, channelBody(created))
	}
}

// UpdateChannel handles PUT /api/admin/channels/:id; an empty api_key keeps
// the stored ciphertext.
func UpdateChannel(svc ChannelService, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		req, ok := decodeChannel(c)
		if !ok {
			return
		}
		if req.Protocol == nil {
			current, err := svc.GetByID(c.Request.Context(), id)
			if err != nil {
				httpx.Error(c, mapChannelErr(err))
				return
			}
			req.Protocol = &current.Protocol
		}
		adminID, _ := middleware.AdminID(c)
		updated, err := svc.Update(c.Request.Context(), adminID, id, req.input())
		if err != nil {
			httpx.Error(c, mapChannelErr(err))
			return
		}
		httpx.OK(c, channelBody(updated))
	}
}

// DeleteChannel handles DELETE /api/admin/channels/:id; referenced channels
// are 40900 (只能 disabled).
func DeleteChannel(svc ChannelService, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		adminID, _ := middleware.AdminID(c)
		if err := svc.Delete(c.Request.Context(), adminID, id); err != nil {
			httpx.Error(c, mapChannelErr(err))
			return
		}
		httpx.OK(c, nil)
	}
}

// EnableChannel handles POST /api/admin/channels/:id/enable: status=enabled
// plus the breaker reset (design 5.3).
func EnableChannel(svc ChannelService, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		adminID, _ := middleware.AdminID(c)
		enabled, err := svc.Enable(c.Request.Context(), adminID, id)
		if err != nil {
			httpx.Error(c, mapChannelErr(err))
			return
		}
		httpx.OK(c, channelBody(enabled))
	}
}

// channelBody is the shared serializer. Deliberately absent: api_key and
// api_key_encrypted — the admin UI edits the key, it never reads it back.
func channelBody(ch repo.Channel) gin.H {
	return gin.H{
		"id": ch.ID, "name": ch.Name, "provider_id": ch.ProviderID, "protocol": ch.Protocol,
		"base_url": ch.BaseURL, "weight": ch.Weight, "priority": ch.Priority,
		"timeout_ms": ch.TimeoutMs, "rate_limit_rpm": ch.RateLimitRPM,
		"extra_headers": ch.ExtraHeaders, "status": ch.Status,
		"created_at": ch.CreatedAt.Format(time.RFC3339), "updated_at": ch.UpdatedAt.Format(time.RFC3339),
	}
}

// mapChannelErr translates repo/service sentinels into business codes.
func mapChannelErr(err error) error {
	switch {
	case errors.Is(err, repo.ErrChannelInUse):
		return apperr.New(apperr.CodeConflict).
			WithMessage("渠道已有调用记录，禁止删除；请改为停用").WithCause(err)
	case errors.Is(err, repo.ErrNotFound):
		return apperr.New(apperr.CodeNotFound).WithCause(err)
	}
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return err
	}
	return apperr.New(apperr.CodeInternal).WithCause(err)
}

// decodeChannel parses and validates the body once for create/update.
func decodeChannel(c *gin.Context) (channelRequest, bool) {
	var req channelRequest
	if err := httpx.DecodeJSON(c, &req); err != nil {
		httpx.Error(c, err)
		return channelRequest{}, false
	}
	if req.Name == "" || req.BaseURL == "" {
		httpx.Error(c, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：name/base_url").WithCause(errors.New("name and base_url are required")))
		return channelRequest{}, false
	}
	if req.Protocol != nil && *req.Protocol != "" && !protocol.Valid(*req.Protocol) {
		httpx.Error(c, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：protocol").WithCause(errors.New("unsupported channel protocol")))
		return channelRequest{}, false
	}
	return req, true
}
