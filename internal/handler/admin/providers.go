// providers.go: /api/admin/providers CRUD (design section 5.3 minimal M2
// scope: CRUD + channel_count; the stats aggregates arrive with M3).
// 下挂渠道时禁删，只能 paused (design 4.12)。
package admin

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/repo"
)

// ProviderRepo is the slice the provider handlers use; *repo.ProviderRepository
// is the production implementation.
type ProviderRepo interface {
	Create(ctx context.Context, in repo.CreateProviderInput) (repo.Provider, error)
	GetByID(ctx context.Context, id int64) (repo.Provider, error)
	ListWithCounts(ctx context.Context) ([]repo.ProviderWithCount, error)
	Update(ctx context.Context, id int64, in repo.UpdateProviderInput) (repo.Provider, error)
	Delete(ctx context.Context, id int64) error
	UpdateStatus(ctx context.Context, id int64, status string) (repo.Provider, error)
}

// providerRequest is the create/update body.
type providerRequest struct {
	Code     string  `json:"code"`
	Name     string  `json:"name"`
	Adapter  string  `json:"adapter"`
	Protocol *string `json:"protocol"`
	Website  *string `json:"website"`
	Status   string  `json:"status"`
	Remark   *string `json:"remark"`
}

// ListProviders handles GET /api/admin/providers.
func ListProviders(repos ProviderRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := repos.ListWithCounts(c.Request.Context())
		if err != nil {
			httpx.Error(c, apperr.New(apperr.CodeInternal).WithCause(err))
			return
		}
		items := make([]gin.H, 0, len(rows))
		for _, p := range rows {
			items = append(items, providerBody(p.Provider, p.ChannelCount))
		}
		httpx.OK(c, gin.H{"items": items, "total": len(items), "page": 1, "page_size": len(items)})
	}
}

// GetProvider handles GET /api/admin/providers/:id.
func GetProvider(repos ProviderRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		p, err := repos.GetByID(c.Request.Context(), id)
		if err != nil {
			httpx.Error(c, mapProviderErr(err))
			return
		}
		httpx.OK(c, providerBody(p, 0))
	}
}

// CreateProvider handles POST /api/admin/providers.
func CreateProvider(repos ProviderRepo, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := decodeProvider(c)
		if !ok {
			return
		}
		if req.Code == "" || req.Name == "" {
			httpx.Error(c, apperr.New(apperr.CodeMissingParam).
				WithMessage("参数缺失：code/name").WithCause(errors.New("code and name are required")))
			return
		}
		wireProtocol := protocol.ChatCompletions
		if req.Protocol != nil {
			wireProtocol = protocol.Normalize(*req.Protocol)
		}
		created, err := repos.Create(c.Request.Context(), repo.CreateProviderInput{
			Code:     req.Code,
			Name:     req.Name,
			Adapter:  defaultAdapter(req.Adapter),
			Protocol: wireProtocol,
			Website:  req.Website,
			Remark:   req.Remark,
		})
		if err != nil {
			httpx.Error(c, mapProviderErr(err))
			return
		}
		audit.Write(c.Request.Context(), c, "provider.create", "providers", created.ID,
			map[string]any{"code": created.Code, "adapter": created.Adapter, "protocol": created.Protocol})
		httpx.OK(c, providerBody(created, 0))
	}
}

// UpdateProvider handles PUT /api/admin/providers/:id.
func UpdateProvider(repos ProviderRepo, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		req, ok := decodeProvider(c)
		if !ok {
			return
		}
		wireProtocol := protocol.ChatCompletions
		if req.Protocol == nil {
			current, err := repos.GetByID(c.Request.Context(), id)
			if err != nil {
				httpx.Error(c, mapProviderErr(err))
				return
			}
			wireProtocol = protocol.Normalize(current.Protocol)
		} else {
			wireProtocol = protocol.Normalize(*req.Protocol)
		}
		updated, err := repos.Update(c.Request.Context(), id, repo.UpdateProviderInput{
			Name: req.Name, Adapter: defaultAdapter(req.Adapter), Protocol: wireProtocol,
			Website: req.Website, Remark: req.Remark, Status: defaultStatus(req.Status, repo.ProviderStatusActive),
		})
		if err != nil {
			httpx.Error(c, mapProviderErr(err))
			return
		}
		audit.Write(c.Request.Context(), c, "provider.update", "providers", id,
			map[string]any{"name": updated.Name, "status": updated.Status, "protocol": updated.Protocol})
		httpx.OK(c, providerBody(updated, 0))
	}
}

// PauseProvider handles DELETE /api/admin/providers/:id semantics of design
// 4.12: a provider with channels can never be deleted — the route refuses
// with 40900 and pauses instead when the caller asks via ?action=pause.
// For M2 the hard DELETE is simply guarded by the FK.
func DeleteProvider(repos ProviderRepo, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		if c.Query("action") == "pause" {
			paused, err := repos.UpdateStatus(c.Request.Context(), id, repo.ProviderStatusPaused)
			if err != nil {
				httpx.Error(c, mapProviderErr(err))
				return
			}
			audit.Write(c.Request.Context(), c, "provider.pause", "providers", id, nil)
			httpx.OK(c, providerBody(paused, 0))
			return
		}
		if err := repos.Delete(c.Request.Context(), id); err != nil {
			httpx.Error(c, mapProviderErr(err)) // ErrProviderHasChannel → 40900
			return
		}
		audit.Write(c.Request.Context(), c, "provider.delete", "providers", id, nil)
		httpx.OK(c, nil)
	}
}

// providerBody is the shared serializer (admin fields only; nothing secret).
func providerBody(p repo.Provider, channelCount int) gin.H {
	body := gin.H{
		"id": p.ID, "code": p.Code, "name": p.Name, "adapter": p.Adapter, "protocol": p.Protocol,
		"website": p.Website, "balance": p.Balance, "status": p.Status,
		"remark": p.Remark, "channel_count": channelCount,
		"created_at": p.CreatedAt.Format(time.RFC3339), "updated_at": p.UpdatedAt.Format(time.RFC3339),
	}
	return body
}

// decodeProvider preserves the legacy default and rejects unsupported protocols.
func decodeProvider(c *gin.Context) (providerRequest, bool) {
	var req providerRequest
	if err := httpx.DecodeJSON(c, &req); err != nil {
		httpx.Error(c, err)
		return providerRequest{}, false
	}
	if req.Protocol != nil && !protocol.Valid(protocol.Normalize(*req.Protocol)) {
		httpx.Error(c, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：protocol").WithCause(errors.New("unsupported provider protocol")))
		return providerRequest{}, false
	}
	return req, true
}

// mapProviderErr translates repo sentinels into business codes.
func mapProviderErr(err error) error {
	switch {
	case errors.Is(err, repo.ErrProviderCodeTaken):
		return apperr.New(apperr.CodeConflict).WithMessage("供应商 code 已存在").WithCause(err)
	case errors.Is(err, repo.ErrProviderHasChannel):
		return apperr.New(apperr.CodeConflict).
			WithMessage("供应商下仍有渠道，禁止删除；请改为暂停合作").WithCause(err)
	case errors.Is(err, repo.ErrNotFound):
		return apperr.New(apperr.CodeNotFound).WithCause(err)
	}
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return err
	}
	return apperr.New(apperr.CodeInternal).WithCause(err)
}

// defaultAdapter fills the design default when the body omits the adapter.
func defaultAdapter(a string) string {
	if a == "" {
		return "openaicompat"
	}
	return a
}

// defaultStatus falls back to fallback for an omitted status.
func defaultStatus(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// pathID parses the :id route parameter (shared by the admin handlers).
func pathID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.Error(c, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：id").WithCause(errors.New("path id must be a positive integer")))
		return 0, false
	}
	return id, true
}
