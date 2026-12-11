// panel.go: the user-panel reads of design section 5.2 — usage aggregates,
// transactions, request details, CSV export, the public /api/prices and
// /api/status. All queries scope to the verified caller id; the projections
// never expose provider/channel/purchase data (5.6 用户端裁剪).
package user

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/repo"
)

// PanelRepo is the user-panel read slice; *repo.UserPanelRepository in
// production.
type PanelRepo interface {
	UserUsage(ctx context.Context, userID int64, group, range_ string) ([]repo.StatsRow, error)
	UserTransactions(ctx context.Context, userID int64, typeFilter, range_ string, limit, offset int) ([]repo.UserTransactionsRow, int, error)
	UserRequests(ctx context.Context, userID int64, apiKeyID int64, model, status, range_ string, limit, offset int) ([]repo.UserRequestRow, int, error)
}

// UserUsage handles GET /api/user/usage?range=&group=day|model|key.
func UserUsage(repo2 PanelRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		rows, err := repo2.UserUsage(c.Request.Context(), uid, c.DefaultQuery("group", "day"), c.Query("range"))
		if err != nil {
			httpx.Error(c, err)
			return
		}
		items := make([]contract.UserUsageRow, 0, len(rows))
		for i := range rows {
			items = append(items, contract.UserUsageRow{
				Date: rows[i].Date, Model: rows[i].Model,
				APIKeyID: rows[i].APIKeyID, KeyPrefix: rows[i].KeyPrefix, KeyName: rows[i].KeyName,
				Calls: rows[i].Calls, FailedCalls: rows[i].FailedCalls,
				PromptTokens: rows[i].PromptTokens, CompletionTokens: rows[i].CompletionTokens,
				TotalTokens: rows[i].PromptTokens + rows[i].CompletionTokens,
				Cost:        rows[i].Cost,
			})
		}

		httpx.OK(c, gin.H{"items": items, "total": len(items), "page": 1, "page_size": len(items)})
	}
}

// UserTransactions handles GET /api/user/transactions?type=&range=.
func UserTransactions(repo2 PanelRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		page, pageSize, err := paging(c)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		rows, total, err := repo2.UserTransactions(c.Request.Context(), uid,
			c.Query("type"), c.Query("range"), pageSize, (page-1)*pageSize)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		items := make([]contract.Transaction, 0, len(rows))
		for _, row := range rows {
			createdAt := row.CreatedAt
			items = append(items, contract.Transaction{
				ID: row.ID, Type: row.Type, Amount: row.Amount,
				BalanceAfter: row.BalanceAfter, Remark: row.Remark,
				OrderID: row.OrderID, OrderNo: row.OrderNo,
				UsageLogID: row.UsageLogID, RequestID: row.RequestID,
				CreatedAt: parseRFC3339(createdAt),
			})
		}
		httpx.OK(c, contract.Page[contract.Transaction]{Items: items, Total: total, Page: page, PageSize: pageSize})
	}
}

// UserRequests handles GET /api/user/requests?range=&api_key_id=&model=&status=.
func UserRequests(repo2 PanelRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		page, pageSize, err := paging(c)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		apiKeyID := int64(0)
		if raw, present := c.GetQuery("api_key_id"); present {
			apiKeyID, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || apiKeyID <= 0 {
				if err == nil {
					err = fmt.Errorf("api_key_id must be positive")
				}
				httpx.Error(c, invalidParam("api_key_id", raw, err))
				return
			}
		}
		rows, total, err := repo2.UserRequests(c.Request.Context(), uid, apiKeyID,
			c.Query("model"), c.Query("status"), c.Query("range"), pageSize, (page-1)*pageSize)
		if err != nil {
			httpx.Error(c, err)
			return
		}
		items := make([]contract.RequestRow, 0, len(rows))
		for _, row := range rows {
			items = append(items, contract.RequestRow{
				RequestID: row.RequestID, CreatedAt: parseRFC3339(row.CreatedAt),
				Model: row.Model, PromptTokens: row.PromptTokens,
				CompletionTokens: row.CompletionTokens,
				TotalTokens:      contract.TotalTokens(row.PromptTokens, row.CompletionTokens),
				PriceMultiplier:  row.PriceMultiplier, RuleLabel: row.RuleLabel, Cost: row.Cost,
				Status: row.Status, Settlement: row.Settlement, RetryCount: row.RetryCount,

				APIKeyID: row.APIKeyID, KeyPrefix: row.KeyPrefix, KeyName: row.KeyName,
				LatencyMs: row.LatencyMs,
			})
		}
		httpx.OK(c, contract.Page[contract.RequestRow]{Items: items, Total: total, Page: page, PageSize: pageSize})
	}
}

// ExportCSV handles GET /api/user/export?type=usage|transactions&range= —
// the raw CSV stream of design 5.0 (表头 = 5.6 用户端字段, 不套信封).
func ExportCSV(repo2 PanelRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := callerID(c)
		if !ok {
			return
		}
		exportType := c.DefaultQuery("type", "usage")
		range_ := c.Query("range")
		if exportType != "usage" && exportType != "transactions" {
			httpx.Error(c, invalidParam("type", exportType, fmt.Errorf("must be usage or transactions")))
			return
		}
		if range_ != "" && range_ != "7d" && range_ != "30d" {
			httpx.Error(c, invalidParam("range", range_, fmt.Errorf("must be 7d or 30d")))
			return
		}

		var records [][]string
		if exportType == "transactions" {
			records = append(records, []string{"id", "type", "amount", "balance_after", "remark", "order_id", "order_no", "usage_log_id", "request_id", "created_at"})
			rows, _, err := repo2.UserTransactions(c.Request.Context(), uid, "", range_, 5000, 0)
			if err != nil {
				httpx.Error(c, err)
				return
			}
			for _, row := range rows {
				records = append(records, []string{
					strconv.FormatInt(row.ID, 10), row.Type,
					fmt.Sprintf("%.6f", row.Amount), fmt.Sprintf("%.6f", row.BalanceAfter),
					deref(row.Remark), int64PtrStr(row.OrderID), deref(row.OrderNo),
					int64PtrStr(row.UsageLogID), deref(row.RequestID), row.CreatedAt,
				})
			}
		} else {
			records = append(records, []string{"date", "model", "calls", "failed_calls", "prompt_tokens", "completion_tokens", "total_tokens", "cost"})
			rows, err := repo2.UserUsage(c.Request.Context(), uid, "day", range_)
			if err != nil {
				httpx.Error(c, err)
				return
			}
			for _, row := range rows {
				records = append(records, []string{
					deref(row.Date), deref(row.Model),
					strconv.FormatInt(row.Calls, 10), strconv.FormatInt(row.FailedCalls, 10),
					strconv.FormatInt(row.PromptTokens, 10), strconv.FormatInt(row.CompletionTokens, 10),
					strconv.FormatInt(row.PromptTokens+row.CompletionTokens, 10),
					fmt.Sprintf("%.6f", row.Cost),
				})
			}
		}

		var payload bytes.Buffer
		writer := csv.NewWriter(&payload)
		for _, record := range records {
			if err := writer.Write(record); err != nil {
				httpx.Error(c, fmt.Errorf("handler/user: encode CSV: %w", err))
				return
			}
		}
		writer.Flush()
		if err := writer.Error(); err != nil {
			httpx.Error(c, fmt.Errorf("handler/user: encode CSV: %w", err))
			return
		}

		c.Header("Content-Disposition", `attachment; filename="`+exportType+`.csv"`)
		c.Header("Content-Type", "text/csv; charset=utf-8")
		c.Status(http.StatusOK)
		if _, err := c.Writer.Write(payload.Bytes()); err != nil {
			_ = c.Error(fmt.Errorf("handler/user: write CSV response: %w", err))
		}
	}
}

func int64PtrStr(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}

// parseRFC3339 converts the SQL-formatted UTC timestamp into a time.Time
// for the shared serializer; a bad value yields the zero time.
func parseRFC3339(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// deref renders an optional string column as empty when NULL.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// PriceReader is the /api/prices read; *repo.ModelPriceRepository.
type PriceReader interface {
	ListOnSale(ctx context.Context) ([]repo.ModelPrice, error)
}

// MultiplierResolver resolves the current per-model multiplier;
// *repo.StatsRepository-free implementations read the rule cache.
type MultiplierResolver interface {
	ActiveRules(ctx context.Context) ([]billing.PriceRule, error)
}

// PublicPrices handles GET /api/prices (design 5.2): the on-sale price table
// with the current time-window multipliers, no envelope change.
func PublicPrices(prices PriceReader, rules MultiplierResolver, clocks ...func() time.Time) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := prices.ListOnSale(c.Request.Context())
		if err != nil {
			httpx.Error(c, err)
			return
		}
		var ruleRows []billing.PriceRule
		if rules != nil {
			ruleRows, _ = rules.ActiveRules(c.Request.Context())
		}
		now := currentTime(clocks)

		items := make([]gin.H, 0, len(rows))
		for _, p := range rows {
			modelRules := rulesForModel(ruleRows, p.ModelName)
			hit := billing.HitMultiplier(now, modelRules)
			publicRules := make([]contract.PublicPriceRule, 0, len(modelRules))
			for _, rule := range modelRules {
				publicRules = append(publicRules, publicPriceRule(rule))
			}
			items = append(items, gin.H{
				"model": p.ModelName, "description": p.Description,
				"input_sale": p.InputSale, "output_sale": p.OutputSale,
				"status": p.Status, "price_multiplier": hit.Multiplier,
				"rules": publicRules,
			})
		}
		httpx.OK(c, gin.H{"items": items, "total": len(items), "page": 1, "page_size": len(items)})
	}
}

func publicPriceRule(rule billing.PriceRule) contract.PublicPriceRule {
	var from, to *string
	if rule.EffectiveFrom != nil {
		value := rule.EffectiveFrom.UTC().Format(time.RFC3339)
		from = &value
	}
	if rule.EffectiveTo != nil {
		value := rule.EffectiveTo.UTC().Format(time.RFC3339)
		to = &value
	}
	return contract.PublicPriceRule{
		ID: rule.ID, Model: rule.ModelName, Label: rule.RuleLabel(),
		StartTime: rule.StartTime.UTC().Format("15:04"), EndTime: rule.EndTime.UTC().Format("15:04"),
		Weekdays: rule.Weekdays, SaleMultiplier: rule.SaleMultiplier,
		EffectiveFrom: from, EffectiveTo: to, Status: rule.Status,
	}
}

// StatusReader is GET /api/status's availability read.
type StatusReader interface {
	Availability24h(ctx context.Context) (float64, error)
	ActiveRulesNow(ctx context.Context) ([]billing.PriceRule, error)
}

// PublicStatus handles GET /api/status (design 5.2, 免登录): 24h availability
// plus the currently-active multiplier rules for the console banner.
func PublicStatus(stats StatusReader, clocks ...func() time.Time) gin.HandlerFunc {
	return func(c *gin.Context) {
		if stats == nil {
			httpx.Error(c, fmt.Errorf("handler/user: status reader is not configured"))
			return
		}
		availability, err := stats.Availability24h(c.Request.Context())
		if err != nil {
			httpx.Error(c, err)
			return
		}
		rules, err := stats.ActiveRulesNow(c.Request.Context())
		if err != nil {
			httpx.Error(c, err)
			return
		}
		now := currentTime(clocks)
		active := make([]gin.H, 0, len(rules))
		seen := make(map[string]bool)
		for _, rule := range rules {
			if rule.Status != "on" || seen[rule.ModelName] {
				continue
			}
			hit := billing.HitMultiplier(now, rulesForModel(rules, rule.ModelName))
			if hit.Rule == nil {
				continue
			}
			seen[rule.ModelName] = true
			active = append(active, gin.H{
				"model": hit.Rule.ModelName, "label": hit.Rule.RuleLabel(), "sale_multiplier": hit.Multiplier,
			})
		}
		httpx.OK(c, gin.H{"availability_24h": availability, "active_rules": active})
	}
}

// multiplierFor finds the active multiplier for one model (1 when none).
func multiplierFor(rules []billing.PriceRule, model string) float64 {
	hit := billing.HitMultiplier(timeNow(), rulesForModel(rules, model))
	return hit.Multiplier
}

// rulesForModel narrows the cached rule set to one model.
func rulesForModel(rules []billing.PriceRule, model string) []billing.PriceRule {
	out := make([]billing.PriceRule, 0, len(rules))
	for _, r := range rules {
		if r.ModelName == model && r.Status != "off" {
			out = append(out, r)
		}
	}
	return out
}

func timeNow() time.Time { return time.Now() }

// currentTime returns the first injected clock's reading, or timeNow() when
// the caller passed none — the test seam of PublicPrices.
func currentTime(clocks []func() time.Time) time.Time {
	if len(clocks) > 0 && clocks[0] != nil {
		return clocks[0]()
	}
	return timeNow()
}
