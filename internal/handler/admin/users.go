// users.go: the admin user-management endpoints (design 5.3) plus the 代签
// Key delegation, which reuses the user-side key lifecycle scoped to the
// target user (issue response carries the plaintext once, 交付对方).
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/contract"
	handleruser "ai-api-hub/internal/handler/user"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/middleware"
	"ai-api-hub/internal/service/admin"
	"ai-api-hub/internal/service/apikey"
)

// UsersAdminService is the slice the user handlers call; *admin.Users in
// production.
type UsersAdminService interface {
	Create(ctx context.Context, adminID int64, in admin.CreateUserInput) (contract.AdminUser, error)
	AdjustBalance(ctx context.Context, adminID, userID int64, delta float64, remark string) (contract.AdminUser, error)
	SetStatus(ctx context.Context, adminID, userID int64, status string) error
	SetRemark(ctx context.Context, adminID, userID int64, remark *string) error
	Kick(ctx context.Context, adminID, userID int64) error
	ResetPassword(ctx context.Context, adminID, userID int64, newPassword string) error
	Search(ctx context.Context, q, status, role, orderBy string, page, pageSize int) (contract.Page[contract.AdminUser], error)
	Detail(ctx context.Context, userID int64) (contract.AdminUser, error)
}

// MountUsers attaches the user-management routes to the admin group. The
// 代签 Key routes reuse the apikey service directly (target-user scoped).
func MountUsers(g *gin.RouterGroup, svc UsersAdminService, keys *apikey.Service, audit Auditor, ledger handleruser.PanelRepo) {
	if svc == nil {
		return
	}
	g.GET("/users", listUsers(svc))
	g.POST("/users", createUser(svc, audit))
	g.GET("/users/:id", getUser(svc))
	g.PUT("/users/:id", updateUser(svc, audit))
	g.GET("/users/:id/transactions", getUserTransactions(ledger))
	g.POST("/users/:id/kick", kickUser(svc, audit))
	g.POST("/users/:id/reset-password", resetUserPassword(svc, audit))
	if keys != nil {
		g.GET("/users/:id/keys", listUserKeys(keys))
		g.POST("/users/:id/keys", issueUserKey(keys, audit))
		g.DELETE("/users/:id/keys/:key_id", revokeUserKey(keys, audit))
	}
}

// userSortKeys is the /users sort whitelist: the front-end field name of each
// sortable column mapped to its SQL expression (total_spent reuses the scalar
// subquery of the projection so the ordering matches the displayed value).
var userSortKeys = map[string]string{
	"created_at":    "u.created_at",
	"balance":       "u.balance",
	"total_spent":   "COALESCE((SELECT SUM(ul.cost) FROM usage_logs ul WHERE ul.user_id = u.id), 0)",
	"last_login_at": "u.last_login_at",
}

func listUsers(svc UsersAdminService) gin.HandlerFunc {
	return func(c *gin.Context) {
		page, pageSize := adminPaging(c)
		orderBy, err := sortClause(c, userSortKeys, "")
		if err != nil {
			httpx.Error(c, err)
			return
		}
		result, err := svc.Search(c.Request.Context(), c.Query("q"), c.Query("status"), c.Query("role"), orderBy, page, pageSize)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}

func createUser(svc UsersAdminService, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Username string  `json:"username"`
			Password string  `json:"password"`
			Remark   *string `json:"remark"`
			Balance  float64 `json:"balance"`
		}
		if err := httpx.DecodeJSON(c, &req); err != nil {
			httpx.Error(c, err)
			return
		}
		adminID, _ := middleware.AdminID(c)
		result, err := svc.Create(c.Request.Context(), adminID, admin.CreateUserInput{
			Username: req.Username, Password: req.Password, Remark: req.Remark, Balance: req.Balance,
		})
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}

func getUser(svc UsersAdminService) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		result, err := svc.Detail(c.Request.Context(), id)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}

// updateUser applies PUT semantics: any of status / remark / balance_delta+
// remark in one body.
func updateUser(svc UsersAdminService, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var req struct {
			Status       string   `json:"status"`
			Remark       *string  `json:"remark"`
			BalanceDelta *float64 `json:"balance_delta"`
			Reason       string   `json:"reason"`
		}
		if err := httpx.DecodeJSON(c, &req); err != nil {
			httpx.Error(c, err)
			return
		}
		adminID, _ := middleware.AdminID(c)
		ctx := c.Request.Context()

		if req.Status != "" {
			if err := svc.SetStatus(ctx, adminID, id, req.Status); err != nil {
				httpx.Error(c, err)
				return
			}
		}
		if req.Remark != nil {
			if err := svc.SetRemark(ctx, adminID, id, req.Remark); err != nil {
				httpx.Error(c, err)
				return
			}
		}
		if req.BalanceDelta != nil {
			if _, err := svc.AdjustBalance(ctx, adminID, id, *req.BalanceDelta, req.Reason); err != nil {
				httpx.Error(c, err)
				return
			}
		}

		result, err := svc.Detail(ctx, id)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}

func kickUser(svc UsersAdminService, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		adminID, _ := middleware.AdminID(c)
		if err := svc.Kick(c.Request.Context(), adminID, id); err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, nil)
	}
}

func resetUserPassword(svc UsersAdminService, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var req struct {
			NewPassword string `json:"new_password"`
		}
		if err := httpx.DecodeJSON(c, &req); err != nil {
			httpx.Error(c, err)
			return
		}
		adminID, _ := middleware.AdminID(c)
		if err := svc.ResetPassword(c.Request.Context(), adminID, id, req.NewPassword); err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, nil)
	}
}

// --- 代签 Key (reuse the user-side lifecycle, scoped to the target user) ---

func listUserKeys(keys *apikey.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		page, pageSize := adminPaging(c)
		result, err := keys.List(c.Request.Context(), id, page, pageSize)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}

func issueUserKey(keys *apikey.Service, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		var in apikey.IssueInput
		if err := httpx.DecodeJSON(c, &in); err != nil {
			httpx.Error(c, err)
			return
		}
		adminID, _ := middleware.AdminID(c)
		key, plaintext, err := keys.Issue(c.Request.Context(), id, in)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		audit.Write(c.Request.Context(), c, "key.issue", "api_keys", key.ID,
			map[string]any{"user_id": id, "prefix": key.KeyPrefix})
		_ = adminID
		httpx.OK(c, issuedKeyView(key, plaintext))
	}
}

func revokeUserKey(keys *apikey.Service, audit Auditor) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		keyID, ok := pathIDNamed(c, "key_id")
		if !ok {
			return
		}
		adminID, _ := middleware.AdminID(c)
		if err := keys.Revoke(c.Request.Context(), id, keyID); err != nil {
			httpx.Error(c, err)
			return
		}
		audit.Write(c.Request.Context(), c, "key.revoke", "api_keys", keyID,
			map[string]any{"user_id": id})
		_ = adminID
		httpx.OK(c, nil)
	}
}

// issuedKeyView mirrors handler/user's one-time issue response without
// importing it (the shape is the design 5.6 contract).
func issuedKeyView(key apikey.APIKey, plaintext string) gin.H {
	body := gin.H{"key": plaintext}
	raw, _ := jsonMarshal(key)
	var m map[string]any
	if jsonUnmarshal(raw, &m) == nil {
		for k, v := range m {
			body[k] = v
		}
	}
	return body
}

// getUserTransactions is the per-user ledger page (5.3): the same join
// projection as the user side, scoped to the target user.
func getUserTransactions(ledger handleruser.PanelRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		page, pageSize := adminPaging(c)
		rows, total, err := ledger.UserTransactions(c.Request.Context(), id,
			c.Query("type"), c.Query("range"), pageSize, (page-1)*pageSize)
		if err != nil {
			httpx.Error(c, internal(err))
			return
		}
		items := make([]contract.Transaction, 0, len(rows))
		for _, row := range rows {
			createdAt, err := time.Parse(time.RFC3339Nano, row.CreatedAt)
			if err != nil {
				httpx.Error(c, internal(fmt.Errorf("parse transaction %d created_at: %w", row.ID, err)))
				return
			}
			items = append(items, contract.Transaction{
				ID: row.ID, Type: row.Type, Amount: row.Amount,
				BalanceAfter: row.BalanceAfter, Remark: row.Remark,
				OrderID: row.OrderID, OrderNo: row.OrderNo,
				UsageLogID: row.UsageLogID, RequestID: row.RequestID,
				CreatedAt: createdAt,
			})
		}
		httpx.OK(c, contract.Page[contract.Transaction]{Items: items, Total: total, Page: page, PageSize: pageSize})
	}
}

// jsonMarshal/jsonUnmarshal re-export encoding/json for the view merge.
func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

func jsonUnmarshal(raw []byte, v any) error { return json.Unmarshal(raw, v) }

// pathIDNamed parses a named positive :param.
func pathIDNamed(c *gin.Context, name string) (int64, bool) {
	id, err := strconv.ParseInt(c.Param(name), 10, 64)
	if err != nil || id <= 0 {
		httpx.Error(c, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法："+name).WithCause(errors.New("must be a positive integer")))
		return 0, false
	}
	return id, true
}
