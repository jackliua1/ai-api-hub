// orders.go: the admin order endpoints (design 5.3): the pending queue with
// proof links, confirm (atomic recharge) and reject (reason required).
package admin

import (
	"context"
	"strconv"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/middleware"
)

// OrderAdminService is the slice the order handlers call;
// *order.AdminService in production.
type OrderAdminService interface {
	Confirm(ctx context.Context, adminID, orderID int64) (contract.AdminOrder, error)
	Reject(ctx context.Context, adminID, orderID int64, reason string) (contract.AdminOrder, error)
	List(ctx context.Context, status, q, orderBy string, page, pageSize int) (contract.Page[contract.AdminOrder], error)
}

// orderSortKeys is the /orders sort whitelist: front-end field name → SQL
// expression over the orders alias.
var orderSortKeys = map[string]string{
	"created_at": "o.created_at",
	"amount":     "o.amount",
}

// ListOrdersAdmin handles GET /api/admin/orders?status=&q=&sort=&order=&page=.
func ListOrdersAdmin(svc OrderAdminService) gin.HandlerFunc {
	return func(c *gin.Context) {
		page, pageSize := adminPaging(c)
		orderBy, err := sortClause(c, orderSortKeys, "")
		if err != nil {
			httpx.Error(c, err)
			return
		}
		result, err := svc.List(c.Request.Context(), c.Query("status"), c.Query("q"), orderBy, page, pageSize)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}

// ConfirmOrder handles POST /api/admin/orders/:id/confirm (幂等入账).
func ConfirmOrder(svc OrderAdminService, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		adminID, _ := middleware.AdminID(c)
		result, err := svc.Confirm(c.Request.Context(), adminID, id)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}

// RejectOrder handles POST /api/admin/orders/:id/reject {reason}.
func RejectOrder(svc OrderAdminService, audit Auditor) gin.HandlerFunc {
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
		result, err := svc.Reject(c.Request.Context(), adminID, id, req.Reason)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}

// adminPaging reads page/page_size with the admin defaults; bounds are
// enforced by the service.
func adminPaging(c *gin.Context) (int, int) {
	page, size := 1, 20
	if v, err := strconvQuery(c, "page"); err == nil && v > 0 {
		page = v
	}
	if v, err := strconvQuery(c, "page_size"); err == nil && v > 0 {
		size = v
	}
	return page, size
}

func strconvQuery(c *gin.Context, key string) (int, error) {
	return strconv.Atoi(c.Query(key))
}
