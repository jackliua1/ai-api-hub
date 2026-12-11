// queries.go: the admin audit-log query, request-retrieval and alert-list
// endpoints (design 5.3): read-only, filter + page through the shared
// envelope.
package admin

import (
	"encoding/json"
	"strconv"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/repo"
	adminsvc "ai-api-hub/internal/service/admin"
)

// MountQueries attaches the audit/request/alert read routes plus the channel
// connectivity probe (design 5.3: POST /channels/:id/test).
func MountQueries(g *gin.RouterGroup, audit *repo.AuditQueryRepository,
	requests *repo.RequestSearchRepository, alerts *repo.AlertRepository, tester *adminsvc.ChannelTester) {
	if audit != nil {
		g.GET("/audit-logs", listAuditLogs(audit))
	}
	if requests != nil {
		g.GET("/requests", searchRequests(requests))
	}
	if alerts != nil {
		g.GET("/alerts", listAlerts(alerts))
	}
	if tester != nil {
		g.POST("/channels/:id/test", testChannel(tester))
	}
}

func testChannel(tester *adminsvc.ChannelTester) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		result, err := tester.Test(c.Request.Context(), id)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		httpx.OK(c, result)
	}
}

// auditSortKeys is the /audit-logs sort whitelist.
var auditSortKeys = map[string]string{
	"created_at": "a.created_at",
}

// requestSortKeys is the /requests sort whitelist; total_tokens reuses the
// prompt+completion sum of the projection so the ordering matches the
// displayed value (both columns are NOT NULL, so no COALESCE is needed).
var requestSortKeys = map[string]string{
	"created_at":   "u.created_at",
	"total_tokens": "(u.prompt_tokens + u.completion_tokens)",
	"cost":         "u.cost",
	"latency_ms":   "u.latency_ms",
}

func listAuditLogs(repo2 *repo.AuditQueryRepository) gin.HandlerFunc {
	return func(c *gin.Context) {
		page, pageSize := adminPaging(c)
		orderBy, err := sortClause(c, auditSortKeys, "")
		if err != nil {
			httpx.Error(c, err)
			return
		}
		adminID, _ := strconv.ParseInt(c.Query("admin"), 10, 64)
		rows, total, err := repo2.Search(c.Request.Context(), adminID, c.Query("action"),
			c.Query("q"), c.Query("range"), orderBy, pageSize, (page-1)*pageSize)
		if err != nil {
			httpx.Error(c, internal(err))
			return
		}
		items := make([]gin.H, 0, len(rows))
		for _, row := range rows {
			items = append(items, gin.H{
				"id": row.ID, "admin_id": row.AdminID, "admin_name": row.AdminName,
				"action": row.Action, "target_type": row.TargetType, "target_id": row.TargetID,
				"detail": json.RawMessage(row.Detail), "ip": row.IP, "created_at": row.CreatedAt,
			})
		}
		httpx.OK(c, contract.Page[gin.H]{Items: items, Total: total, Page: page, PageSize: pageSize})
	}
}

func searchRequests(repo2 *repo.RequestSearchRepository) gin.HandlerFunc {
	return func(c *gin.Context) {
		page, pageSize := adminPaging(c)
		filter := parseRequestFilter(c)
		orderBy, err := sortClause(c, requestSortKeys, "")
		if err != nil {
			httpx.Error(c, err)
			return
		}
		filter.OrderBy = orderBy
		rows, total, err := repo2.Search(c.Request.Context(), filter, pageSize, (page-1)*pageSize)
		if err != nil {
			httpx.Error(c, internal(err))
			return
		}
		items := make([]contract.AdminRequestRow, 0, len(rows))
		for _, row := range rows {
			items = append(items, adminRequestView(row))
		}
		httpx.OK(c, contract.Page[contract.AdminRequestRow]{Items: items, Total: total, Page: page, PageSize: pageSize})
	}
}

// parseRequestFilter reads the query string into the repo filter.
func parseRequestFilter(c *gin.Context) repo.RequestFilter {
	int64Query := func(key string) int64 {
		v, _ := strconv.ParseInt(c.Query(key), 10, 64)
		return v
	}
	return repo.RequestFilter{
		Q:          c.Query("q"),
		RequestID:  c.Query("request_id"),
		UserID:     int64Query("user_id"),
		APIKeyID:   int64Query("api_key_id"),
		Model:      c.Query("model"),
		ProviderID: int64Query("provider_id"),
		ChannelID:  int64Query("channel_id"),
		Status:     c.Query("status"),
		Settlement: c.Query("settlement"),
		Range:      c.Query("range"),
	}
}

// adminRequestView serializes one search row per design 5.6, deriving
// total_tokens and retry_count.
func adminRequestView(row repo.RequestSearchRow) contract.AdminRequestRow {
	var keyPrefix, keyName *string
	if row.APIKeyID != nil {
		keyPrefix, keyName = row.KeyPrefix, row.KeyName
	}
	return contract.AdminRequestRow{
		RequestRow: contract.RequestRow{
			RequestID: row.RequestID, CreatedAt: row.CreatedAt, Model: row.Model,
			PromptTokens: row.PromptTokens, CompletionTokens: row.CompletionTokens,
			TotalTokens:     contract.TotalTokens(row.PromptTokens, row.CompletionTokens),
			PriceMultiplier: row.PriceMultiplier, Cost: row.Cost,
			Status: row.Status, Settlement: row.Settlement,
			RetryCount: attemptsCount(row.Attempts),
			APIKeyID:   row.APIKeyID, KeyPrefix: keyPrefix, KeyName: keyName,
			LatencyMs: row.LatencyMs,
		},
		UserID: row.UserID, Username: row.Username,
		ProviderID: row.ProviderID, ProviderName: row.ProviderName,
		ChannelID: row.ChannelID, ChannelName: row.ChannelName,
		UpstreamModel: row.UpstreamModel,
		Attempts:      json.RawMessage(row.Attempts),
		PriceSnapshot: json.RawMessage(row.PriceSnapshot),
		UpstreamCost:  row.UpstreamCost, Profit: row.Profit,
		UsageSource: row.UsageSource, Stream: row.Stream,
		ErrorMsg: row.ErrorMsg,
	}
}

// attemptsCount derives retry_count from the attempts trail (1 = 首渠道成功).
func attemptsCount(attemptsJSON []byte) int {
	var attempts []map[string]any
	if err := json.Unmarshal(attemptsJSON, &attempts); err != nil || len(attempts) == 0 {
		return 1
	}
	return len(attempts)
}

// alertSortKeys is the /alerts sort whitelist. level maps to a severity CASE
// (info=1 < warning=2 < critical=3, the CHECK-constraint domain): plain
// varchar ordering would sort alphabetically (critical first on asc), which
// reads wrong on the page. resolved_at follows the Postgres NULL defaults
// (DESC → open rows first, ASC → open rows last); the resolved-only filter
// has no NULLs, so the quirk only shows on status=all.
var alertSortKeys = map[string]string{
	"created_at":  "a.created_at",
	"resolved_at": "a.resolved_at",
	"level":       "CASE a.level WHEN 'info' THEN 1 WHEN 'warning' THEN 2 WHEN 'critical' THEN 3 END",
}

// alertStatuses / alertLevels are the /alerts filter domains; the empty
// status means open (the dashboard red-badge default) and an empty level
// means no filter.
var (
	alertStatuses = map[string]bool{"open": true, "resolved": true, "all": true}
	alertLevels   = map[string]bool{"info": true, "warning": true, "critical": true}
)

// listAlerts handles GET /api/admin/alerts?status=&level=&q=&sort=&order=&page=.
func listAlerts(alerts *repo.AlertRepository) gin.HandlerFunc {
	return func(c *gin.Context) {
		status := c.DefaultQuery("status", "open")
		if !alertStatuses[status] {
			httpx.Error(c, apperr.New(apperr.CodeMissingParam).
				WithMessage("参数非法：status"))
			return
		}
		level := c.Query("level")
		if level != "" && !alertLevels[level] {
			httpx.Error(c, apperr.New(apperr.CodeMissingParam).
				WithMessage("参数非法：level"))
			return
		}
		page, pageSize := adminPaging(c)
		// The repo-direct routes have no service layer, so the page_size
		// upper bound (design 5.0: 默认 20 上限 100) lives here — the invites
		// handler and users service enforce the same domain with 40001.
		if pageSize > 100 {
			httpx.Error(c, apperr.New(apperr.CodeMissingParam).
				WithMessage("参数非法：page_size"))
			return
		}
		orderBy, err := sortClause(c, alertSortKeys, "")
		if err != nil {
			httpx.Error(c, err)
			return
		}
		rows, total, err := alerts.List(c.Request.Context(), repo.AlertFilter{
			Status: status, Level: level, Q: c.Query("q"), OrderBy: orderBy,
		}, pageSize, (page-1)*pageSize)
		if err != nil {
			httpx.Error(c, internal(err))
			return
		}
		items := make([]contract.Alert, 0, len(rows))
		for _, row := range rows {
			items = append(items, alertView(row))
		}
		httpx.OK(c, contract.Page[contract.Alert]{Items: items, Total: total, Page: page, PageSize: pageSize})
	}
}

// alertView projects one repo alert row onto the wire contract.
func alertView(row repo.AlertRow) contract.Alert {
	return contract.Alert{
		ID: row.ID, Level: row.Level, SourceType: row.SourceType, SourceID: row.SourceID,
		Message: row.Message, Status: row.Status,
		LastSeenAt: row.LastSeenAt, CreatedAt: row.CreatedAt, ResolvedAt: row.ResolvedAt,
	}
}
