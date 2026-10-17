// stats.go: the admin stats endpoints (design 5.3) — overview with badge
// counters, the by-* aggregates and the CSV export (表头 = 5.6 字段, no
// envelope, attachment disposition).
package admin

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/repo"
)

// StatsReader is the stats slice; *repo.StatsRepository in production.
type StatsReader interface {
	Overview(ctx context.Context, date string) (repo.StatsOverview, error)
	ByDimension(ctx context.Context, dimension, date, range_ string) ([]repo.StatsRow, error)
	FillNames(ctx context.Context, rows []repo.StatsRow, dimension string) error
}

// MountStats attaches the stats routes (CSV + JSON).
func MountStats(g *gin.RouterGroup, stats StatsReader) {
	if stats == nil {
		return
	}
	g.GET("/stats/overview", overview(stats))
	g.GET("/stats/by-model", byDimension(stats, "model"))
	g.GET("/stats/by-user", byDimension(stats, "user"))
	g.GET("/stats/by-channel", byDimension(stats, "channel"))
	g.GET("/stats/by-provider", byDimension(stats, "provider"))
	g.GET("/stats/by-key", byDimension(stats, "key"))
	g.GET("/stats/trend", byDimension(stats, "day"))
	g.GET("/stats/export", exportCSV(stats))
}

func overview(stats StatsReader) gin.HandlerFunc {
	return func(c *gin.Context) {
		result, err := stats.Overview(c.Request.Context(), c.Query("date"))
		if err != nil {
			httpx.Error(c, internal(err))
			return
		}
		httpx.OK(c, gin.H{
			"calls": result.Calls, "failed_calls": result.FailedCalls,
			"prompt_tokens": result.PromptTokens, "completion_tokens": result.CompletionTokens,
			"total_tokens": result.PromptTokens + result.CompletionTokens,
			"cost":         result.Cost, "upstream_cost": result.UpstreamCost, "profit": result.Profit,
			"open_alerts": result.OpenAlerts, "failed_settlements": result.FailedSettlements,
			"pending_orders": result.PendingOrders,
		})
	}
}

func byDimension(stats StatsReader, dimension string) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := stats.ByDimension(c.Request.Context(), dimension, c.Query("date"), c.Query("range"))
		if err != nil {
			httpx.Error(c, internal(err))
			return
		}
		if err := stats.FillNames(c.Request.Context(), rows, dimension); err != nil {
			httpx.Error(c, internal(err))
			return
		}
		items := make([]contract.UsageRow, 0, len(rows))
		for i := range rows {
			items = append(items, usageView(&rows[i]))
		}
		httpx.OK(c, gin.H{"items": items, "total": len(items), "page": 1, "page_size": len(items)})
	}
}

// usageView serializes one aggregate row per design 5.6 (admin superset:
// upstream_cost/profit present).
func usageView(row *repo.StatsRow) contract.UsageRow {
	upstream, profit := row.UpstreamCost, row.Profit
	return contract.UsageRow{
		Date: row.Date, Model: row.Model,
		APIKeyID: row.APIKeyID, KeyPrefix: row.KeyPrefix, KeyName: row.KeyName,
		UserID: row.UserID, Username: row.Username,
		ChannelID: row.ChannelID, ChannelName: row.ChannelName,
		ProviderID: row.ProviderID, ProviderName: row.ProviderName,
		Calls: row.Calls, FailedCalls: row.FailedCalls,
		PromptTokens: row.PromptTokens, CompletionTokens: row.CompletionTokens,
		TotalTokens:  row.PromptTokens + row.CompletionTokens,
		Cost:         row.Cost,
		UpstreamCost: &upstream, Profit: &profit,
	}
}

// statsCSVColumns is the CSV header of design 5.0: field names identical to
// the 5.6 contract so Excel/前端 map directly.
var statsCSVColumns = []string{
	"model", "calls", "failed_calls", "prompt_tokens", "completion_tokens",
	"total_tokens", "cost", "upstream_cost", "profit",
}

// exportCSV streams the by-model aggregate as text/csv (design 5.0: 不套信封,
// Content-Disposition: attachment).
func exportCSV(stats StatsReader) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := stats.ByDimension(c.Request.Context(), "model", c.Query("date"), "")
		if err != nil {
			httpx.Error(c, internal(err))
			return
		}
		c.Header("Content-Disposition", `attachment; filename="stats.csv"`)
		c.Header("Content-Type", "text/csv; charset=utf-8")
		c.Status(http.StatusOK)

		w := csv.NewWriter(c.Writer)
		_ = w.Write(statsCSVColumns)
		for _, row := range rows {
			_ = w.Write([]string{
				deref(row.Model),
				strconv.FormatInt(row.Calls, 10),
				strconv.FormatInt(row.FailedCalls, 10),
				strconv.FormatInt(row.PromptTokens, 10),
				strconv.FormatInt(row.CompletionTokens, 10),
				strconv.FormatInt(row.PromptTokens+row.CompletionTokens, 10),
				fmt.Sprintf("%.6f", row.Cost),
				fmt.Sprintf("%.6f", row.UpstreamCost),
				fmt.Sprintf("%.6f", row.Profit),
			})
		}
		w.Flush()
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
