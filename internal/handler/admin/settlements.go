// settlements.go: the 欠费列表 endpoints (design 5.3): the failed-settlement
// queue and its collect/waive transitions (`:id` = usage_logs.id).
package admin

import (
	"context"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/repo"
)

// SettlementService is the slice the settlement handlers call;
// *billing.Settlements in production (CollectResult lives there).
type SettlementService interface {
	Collect(ctx context.Context, adminID, usageLogID int64) (billing.CollectResult, error)
	Waive(ctx context.Context, adminID, usageLogID int64, reason string) error
	List(ctx context.Context, status, orderBy string, page, pageSize int) (contract.Page[repo.SettlementRow], error)
}

// settlementSortKeys is the /settlements sort whitelist: front-end field name
// → SQL expression over the usage_logs alias (cost = 应扣金额).
var settlementSortKeys = map[string]string{
	"created_at": "u.created_at",
	"cost":       "u.cost",
}

// ListSettlements handles GET /api/admin/settlements?status=&sort=&order=&page=.
func ListSettlements(svc SettlementService) gin.HandlerFunc {
	return func(c *gin.Context) {
		status := c.DefaultQuery("status", "failed")
		page, pageSize := adminPaging(c)
		orderBy, err := sortClause(c, settlementSortKeys, "")
		if err != nil {
			httpx.Error(c, err)
			return
		}
		result, err := svc.List(c.Request.Context(), status, orderBy, page, pageSize)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		items := make([]gin.H, 0, len(result.Items))
		for _, row := range result.Items {
			items = append(items, gin.H{
				"id": row.ID, "created_at": row.CreatedAt, "request_id": row.RequestID,
				"user_id": row.UserID, "username": row.Username, "model": row.Model,
				"cost": row.Cost, "balance_at_settlement": row.BalanceAtSettlement,
				"error_msg": row.ErrorMsg, "settlement": row.Settlement,
			})
		}
		httpx.OK(c, contract.Page[gin.H]{Items: items, Total: result.Total, Page: result.Page, PageSize: result.PageSize})
	}
}

// CollectSettlement handles POST /api/admin/settlements/:id/collect.
func CollectSettlement(svc SettlementService, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		adminID, _ := middleware.AdminID(c)
		result, err := svc.Collect(c.Request.Context(), adminID, id)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, gin.H{
			"id": result.UsageLogID, "collected": result.Collected, "shortfall": result.Shortfall,
		})
	}
}

// WaiveSettlement handles POST /api/admin/settlements/:id/waive {reason}.
func WaiveSettlement(svc SettlementService, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var req struct {
			Reason string `json:"reason"`
		}
		if err := httpx.DecodeJSON(c, &req); err != nil {
			httpx.Error(c, err)
			return
		}
		adminID, _ := middleware.AdminID(c)
		if err := svc.Waive(c.Request.Context(), adminID, id, req.Reason); err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, nil)
	}
}
