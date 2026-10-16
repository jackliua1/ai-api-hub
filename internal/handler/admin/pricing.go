// pricing.go: /api/admin pricing management (design section 5.3 minimal M2
// scope) — models CRUD, channel-model mappings, the sale-price batch PUT with
// the 不亏卖 validation (售价 ≥ 全部在售渠道进货价最大值, design 4.6), and the
// time-window multiplier rules with overlap + worst-case checks (design 4.11).
// Every rule mutation invalidates the Redis rule cache.
package admin

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/repo"
)

// Pricing bundles the pricing-management dependencies; nil fields disable
// their route groups (Mount is called from router.MountAdmin).
type Pricing struct {
	Prices *repo.ModelPriceRepository
	Maps   *repo.ChannelModelRepository
	Rules  *repo.PriceRuleRepository
	Quoter *billing.RuleCache // rule-cache invalidation on writes; nil-safe
	Audit  Auditor
	// floorImpl is the sale-floor check; nil falls back to Maps (whose
	// concrete type implements it). Kept concrete to avoid a
	// pointer-to-interface field.
	floorImpl SaleFloor
}

// SaleFloor exposes the worst-case channel cost of design 4.6;
// *repo.ChannelModelRepository implements it.
type SaleFloor interface {
	MaxChannelCost(ctx context.Context, model string) (inputMax, outputMax float64, hasChannel bool, err error)
	CountModelRefs(ctx context.Context, model string) (int, error)
}

// Mount attaches the pricing routes to the admin group.
func (p *Pricing) Mount(g *gin.RouterGroup) {
	if p.Prices != nil {
		g.GET("/models", p.listModels)
		g.POST("/models", p.createModel)
		g.PUT("/models/:model", p.updateModel)
		g.DELETE("/models/:model", p.deleteModel)
		g.GET("/prices", p.listPrices)
		g.PUT("/prices", p.putPrices)
	}
	if p.Maps != nil {
		g.GET("/channel-models", p.listMappings)
		g.POST("/channel-models", p.createMapping)
		g.PUT("/channel-models/:id", p.updateMapping)
		g.DELETE("/channel-models/:id", p.deleteMapping)
	}
	if p.Rules != nil {
		g.GET("/price-rules", p.listRules)
		g.POST("/price-rules", p.createRule)
		g.PUT("/price-rules/:id", p.updateRule)
		g.DELETE("/price-rules/:id", p.deleteRule)
	}
}

// --- models (the platform model overview) -----------------------------------

type modelRequest struct {
	Model       string   `json:"model"`
	InputSale   *float64 `json:"input_sale"`
	OutputSale  *float64 `json:"output_sale"`
	Description *string  `json:"description"`
	Status      string   `json:"status"`
}

func (p *Pricing) listModels(c *gin.Context) {
	rows, err := p.Prices.ListOnSale(c.Request.Context())
	if err != nil {
		httpx.Error(c, internal(err))
		return
	}
	items := make([]gin.H, 0, len(rows))
	for _, m := range rows {
		inputMax, outputMax, _, _ := p.floor().MaxChannelCost(c.Request.Context(), m.ModelName)
		items = append(items, gin.H{
			"model": m.ModelName, "input_sale": m.InputSale, "output_sale": m.OutputSale,
			"description": m.Description, "status": m.Status,
			// admin-only per 5.6: the worst-case purchase prices.
			"input_cost": inputMax, "output_cost": outputMax,
			"updated_at": m.UpdatedAt.Format(time.RFC3339),
		})
	}
	httpx.OK(c, gin.H{"items": items, "total": len(items), "page": 1, "page_size": len(items)})
}

func (p *Pricing) createModel(c *gin.Context) {
	var req modelRequest
	if !decodeInto(c, &req) {
		return
	}
	if req.Model == "" || req.InputSale == nil || req.OutputSale == nil {
		httpx.Error(c, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：model/input_sale/output_sale"))
		return
	}
	if err := validateSale(c.Request.Context(), p.floor(), req.Model, *req.InputSale, *req.OutputSale); err != nil {
		httpx.Error(c, err)
		return
	}
	created, err := p.Prices.Create(c.Request.Context(), repo.ModelPrice{
		ModelName: req.Model, InputSale: *req.InputSale, OutputSale: *req.OutputSale,
		Description: req.Description, Status: defaultStatus(req.Status, "on"),
	})
	if err != nil {
		httpx.Error(c, mapPricingErr(err))
		return
	}
	p.Audit.Write(c.Request.Context(), c, "model.create", "model_prices", 0,
		map[string]any{"model": created.ModelName})
	httpx.OK(c, gin.H{"model": created.ModelName, "input_sale": created.InputSale, "output_sale": created.OutputSale, "status": created.Status})
}

func (p *Pricing) updateModel(c *gin.Context) {
	model := c.Param("model")
	var req modelRequest
	if !decodeInto(c, &req) {
		return
	}
	existing, err := p.Prices.Get(c.Request.Context(), model)
	if err != nil {
		httpx.Error(c, mapPricingErr(err))
		return
	}
	inputSale, outputSale := existing.InputSale, existing.OutputSale
	if req.InputSale != nil {
		inputSale = *req.InputSale
	}
	if req.OutputSale != nil {
		outputSale = *req.OutputSale
	}
	if err := validateSale(c.Request.Context(), p.floor(), model, inputSale, outputSale); err != nil {
		httpx.Error(c, err)
		return
	}
	description := existing.Description
	if req.Description != nil {
		description = req.Description
	}
	status := existing.Status
	if req.Status != "" {
		status = req.Status // 上下架 = status on/off (design 5.3)
	}
	updated, err := p.Prices.Update(c.Request.Context(), repo.ModelPrice{
		ModelName: model, InputSale: inputSale, OutputSale: outputSale,
		Description: description, Status: status,
	})
	if err != nil {
		httpx.Error(c, mapPricingErr(err))
		return
	}
	p.Audit.Write(c.Request.Context(), c, "model.update", "model_prices", 0,
		map[string]any{"model": model, "input_sale": inputSale, "output_sale": outputSale, "status": status})
	httpx.OK(c, gin.H{"model": updated.ModelName, "input_sale": updated.InputSale, "output_sale": updated.OutputSale, "status": updated.Status})
}

func (p *Pricing) deleteModel(c *gin.Context) {
	model := c.Param("model")
	refs, err := p.floor().CountModelRefs(c.Request.Context(), model)
	if err == nil && refs > 0 {
		httpx.Error(c, apperr.New(apperr.CodeConflict).
			WithMessage("模型仍有渠道引用，禁止删除；请下架").
			WithCause(fmt.Errorf("model %q referenced by %d channel mappings", model, refs)))
		return
	}
	hasUsage, err := p.Prices.HasUsage(c.Request.Context(), model)
	if err == nil && hasUsage {
		httpx.Error(c, apperr.New(apperr.CodeConflict).
			WithMessage("模型已有用量记录，禁止删除；请下架").
			WithCause(fmt.Errorf("model %q has usage logs", model)))
		return
	}
	if err := p.Prices.Delete(c.Request.Context(), model); err != nil {
		httpx.Error(c, mapPricingErr(err))
		return
	}
	p.Audit.Write(c.Request.Context(), c, "model.delete", "model_prices", 0, map[string]any{"model": model})
	httpx.OK(c, nil)
}

// --- prices (sale-price batch, design 5.3 PUT /prices) ----------------------

type priceRow struct {
	Model       string   `json:"model"`
	InputSale   *float64 `json:"input_sale"`
	OutputSale  *float64 `json:"output_sale"`
	Description *string  `json:"description"`
	Status      string   `json:"status"`
}

func (p *Pricing) listPrices(c *gin.Context) {
	p.listModels(c) // the same aggregate (admin price view = model view + costs)
}

func (p *Pricing) putPrices(c *gin.Context) {
	var rows []priceRow
	if err := httpx.DecodeJSON(c, &rows); err != nil {
		httpx.Error(c, err)
		return
	}
	if len(rows) == 0 {
		httpx.Error(c, apperr.New(apperr.CodeMissingParam).WithMessage("参数缺失：批量数组为空"))
		return
	}
	updated := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.Model == "" || row.InputSale == nil || row.OutputSale == nil {
			httpx.Error(c, apperr.New(apperr.CodeMissingParam).
				WithMessage(fmt.Sprintf("参数缺失：第 %d 行缺少 model/input_sale/output_sale", len(updated)+1)))
			return
		}
		if err := validateSale(c.Request.Context(), p.floor(), row.Model, *row.InputSale, *row.OutputSale); err != nil {
			httpx.Error(c, err)
			return
		}
	}
	// Validation passed for every row: write them all.
	for _, row := range rows {
		_, err := p.Prices.Update(c.Request.Context(), repo.ModelPrice{
			ModelName: row.Model, InputSale: *row.InputSale, OutputSale: *row.OutputSale,
			Description: row.Description, Status: defaultStatus(row.Status, "on"),
		})
		if errors.Is(err, repo.ErrNotFound) {
			// PUT /prices upserts: a new model name creates its price row.
			if _, cerr := p.Prices.Create(c.Request.Context(), repo.ModelPrice{
				ModelName: row.Model, InputSale: *row.InputSale, OutputSale: *row.OutputSale,
				Description: row.Description, Status: defaultStatus(row.Status, "on"),
			}); cerr != nil {
				httpx.Error(c, mapPricingErr(cerr))
				return
			}
		} else if err != nil {
			httpx.Error(c, mapPricingErr(err))
			return
		}
		updated = append(updated, row.Model)
	}
	p.Audit.Write(c.Request.Context(), c, "price.update", "model_prices", 0,
		map[string]any{"models": updated})
	httpx.OK(c, gin.H{"updated": updated})
}

// --- channel-model mappings ---------------------------------------------------

type mappingRequest struct {
	ChannelID     int64    `json:"channel_id"`
	PlatformModel string   `json:"platform_model"`
	UpstreamModel string   `json:"upstream_model"`
	InputCost     *float64 `json:"input_cost"`
	OutputCost    *float64 `json:"output_cost"`
	Enabled       *bool    `json:"enabled"`
}

func (p *Pricing) listMappings(c *gin.Context) {
	channelID, _ := strconv.ParseInt(c.Query("channel_id"), 10, 64)
	rows, err := p.Maps.List(c.Request.Context(), channelID)
	if err != nil {
		httpx.Error(c, internal(err))
		return
	}
	items := make([]gin.H, 0, len(rows))
	for _, m := range rows {
		items = append(items, gin.H{
			"id": m.ID, "channel_id": m.ChannelID, "platform_model": m.PlatformModel,
			"upstream_model": m.UpstreamModel, "input_cost": m.InputCost,
			"output_cost": m.OutputCost, "enabled": m.Enabled,
		})
	}
	httpx.OK(c, gin.H{"items": items, "total": len(items), "page": 1, "page_size": len(items)})
}

func (p *Pricing) createMapping(c *gin.Context) {
	var req mappingRequest
	if !decodeInto(c, &req) {
		return
	}
	if req.ChannelID <= 0 || req.PlatformModel == "" || req.UpstreamModel == "" || req.InputCost == nil || req.OutputCost == nil {
		httpx.Error(c, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：channel_id/platform_model/upstream_model/input_cost/output_cost"))
		return
	}
	created, err := p.Maps.Create(c.Request.Context(), repo.ChannelModel{
		ChannelID: req.ChannelID, PlatformModel: req.PlatformModel,
		UpstreamModel: req.UpstreamModel, InputCost: *req.InputCost,
		OutputCost: *req.OutputCost, Enabled: req.Enabled == nil || *req.Enabled,
	})
	if err != nil {
		httpx.Error(c, mapPricingErr(err))
		return
	}
	p.Audit.Write(c.Request.Context(), c, "channel-model.create", "channel_models", created.ID,
		map[string]any{"channel_id": created.ChannelID, "model": created.PlatformModel})
	httpx.OK(c, gin.H{"id": created.ID})
}

func (p *Pricing) updateMapping(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req mappingRequest
	if !decodeInto(c, &req) {
		return
	}
	if req.UpstreamModel == "" || req.InputCost == nil || req.OutputCost == nil {
		httpx.Error(c, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：upstream_model/input_cost/output_cost"))
		return
	}
	updated, err := p.Maps.Update(c.Request.Context(), id, repo.ChannelModel{
		ID: id, UpstreamModel: req.UpstreamModel, InputCost: *req.InputCost,
		OutputCost: *req.OutputCost, Enabled: req.Enabled == nil || *req.Enabled,
	})
	if err != nil {
		httpx.Error(c, mapPricingErr(err))
		return
	}
	p.Audit.Write(c.Request.Context(), c, "channel-model.update", "channel_models", id,
		map[string]any{"upstream_model": updated.UpstreamModel, "enabled": updated.Enabled})
	httpx.OK(c, gin.H{"id": updated.ID, "enabled": updated.Enabled, "upstream_model": updated.UpstreamModel})
}

func (p *Pricing) deleteMapping(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	if err := p.Maps.Delete(c.Request.Context(), id); err != nil {
		httpx.Error(c, mapPricingErr(err))
		return
	}
	p.Audit.Write(c.Request.Context(), c, "channel-model.delete", "channel_models", id, nil)
	httpx.OK(c, nil)
}

// --- price rules (time-window multipliers, design 4.11) -----------------------

type ruleRequest struct {
	ModelName      string     `json:"model_name"`
	Label          *string    `json:"label"`
	StartTime      string     `json:"start_time"` // HH:MM
	EndTime        string     `json:"end_time"`   // HH:MM, may cross midnight
	Weekdays       []int16    `json:"weekdays"`
	SaleMultiplier *float64   `json:"sale_multiplier"`
	CostMultiplier *float64   `json:"cost_multiplier"`
	EffectiveFrom  *time.Time `json:"effective_from"`
	EffectiveTo    *time.Time `json:"effective_to"`
	Status         string     `json:"status"`
}

func (p *Pricing) listRules(c *gin.Context) {
	rows, err := p.Rules.List(c.Request.Context())
	if err != nil {
		httpx.Error(c, internal(err))
		return
	}
	httpx.OK(c, gin.H{"items": rows, "total": len(rows), "page": 1, "page_size": len(rows)})
}

func (p *Pricing) createRule(c *gin.Context) {
	rule, err := p.decodeRule(c)
	if err != nil {
		httpx.Error(c, err)
		return
	}
	if err := p.validateRule(c.Request.Context(), rule, 0); err != nil {
		httpx.Error(c, err)
		return
	}
	created, err := p.Rules.Create(c.Request.Context(), rule)
	if err != nil {
		httpx.Error(c, mapPricingErr(err))
		return
	}
	p.invalidateRules(c)
	p.Audit.Write(c.Request.Context(), c, "rule.create", "price_rules", created.ID,
		map[string]any{"model": created.ModelName, "label": created.Label})
	httpx.OK(c, gin.H{"id": created.ID})
}

func (p *Pricing) updateRule(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	rule, err := p.decodeRule(c)
	if err != nil {
		httpx.Error(c, err)
		return
	}
	if err := p.validateRule(c.Request.Context(), rule, id); err != nil {
		httpx.Error(c, err)
		return
	}
	if err := p.Rules.Update(c.Request.Context(), id, rule); err != nil {
		httpx.Error(c, mapPricingErr(err))
		return
	}
	p.invalidateRules(c)
	p.Audit.Write(c.Request.Context(), c, "rule.update", "price_rules", id,
		map[string]any{"model": rule.ModelName})
	httpx.OK(c, nil)
}

func (p *Pricing) deleteRule(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	if err := p.Rules.Delete(c.Request.Context(), id); err != nil {
		httpx.Error(c, mapPricingErr(err))
		return
	}
	p.invalidateRules(c)
	p.Audit.Write(c.Request.Context(), c, "rule.delete", "price_rules", id, nil)
	httpx.OK(c, nil)
}

// decodeRule parses and validates the rule body (times, multiplier floors).
func (p *Pricing) decodeRule(c *gin.Context) (repo.PriceRule, error) {
	var req ruleRequest
	if err := httpx.DecodeJSON(c, &req); err != nil {
		return repo.PriceRule{}, err
	}
	start, err := time.Parse("15:04", req.StartTime)
	if err != nil {
		return repo.PriceRule{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：start_time 须为 HH:MM").WithCause(err)
	}
	end, err := time.Parse("15:04", req.EndTime)
	if err != nil {
		return repo.PriceRule{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：end_time 须为 HH:MM").WithCause(err)
	}
	if req.ModelName == "" || req.SaleMultiplier == nil || req.CostMultiplier == nil {
		return repo.PriceRule{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("参数缺失：model_name/sale_multiplier/cost_multiplier")
	}
	if *req.SaleMultiplier < 1 || *req.CostMultiplier < 1 {
		return repo.PriceRule{}, apperr.New(apperr.CodeMissingParam).
			WithMessage("倍率须 ≥ 1").WithCause(fmt.Errorf("sale %v cost %v", *req.SaleMultiplier, *req.CostMultiplier))
	}
	for _, d := range req.Weekdays {
		if d < 1 || d > 7 {
			return repo.PriceRule{}, apperr.New(apperr.CodeMissingParam).
				WithMessage("weekdays 取值 1-7").WithCause(fmt.Errorf("weekday %d", d))
		}
	}
	// Zero the parsed times' date part: the column is a wall-clock time.
	return repo.PriceRule{
		ModelName:      req.ModelName,
		Label:          req.Label,
		StartTime:      time.Date(0, 1, 1, start.Hour(), start.Minute(), 0, 0, time.UTC),
		EndTime:        time.Date(0, 1, 1, end.Hour(), end.Minute(), 0, 0, time.UTC),
		Weekdays:       req.Weekdays,
		SaleMultiplier: *req.SaleMultiplier,
		CostMultiplier: *req.CostMultiplier,
		EffectiveFrom:  req.EffectiveFrom,
		EffectiveTo:    req.EffectiveTo,
		Status:         defaultStatus(req.Status, "on"),
	}, nil
}

// validateRule enforces the design 4.11 save-time checks: no same-model
// window overlap (crossing midnight aware; the check is deliberately
// conservative — weekday/date scoping only ever narrows a rule) and the
// worst-case 不亏卖 floor on the multiplied prices.
func (p *Pricing) validateRule(ctx context.Context, rule repo.PriceRule, selfID int64) error {
	existing, err := p.Rules.RulesForModel(ctx, rule.ModelName)
	if err != nil {
		return internal(err)
	}
	for _, other := range existing {
		if other.ID == selfID {
			continue
		}
		if windowsOverlap(other.StartTime, other.EndTime, rule.StartTime, rule.EndTime) {
			return apperr.New(apperr.CodeMissingParam).
				WithMessage(fmt.Sprintf("与既有规则 #%d 的时段重叠", other.ID)).
				WithCause(fmt.Errorf("windows overlap: #%d %s-%s vs %s-%s",
					other.ID, hhmm(other.StartTime), hhmm(other.EndTime), hhmm(rule.StartTime), hhmm(rule.EndTime)))
		}
	}

	// Worst case: sale × saleMult must stay above the worst channel's
	// purchase × costMult (design 4.11 不亏卖口径).
	price, err := p.Prices.Get(ctx, rule.ModelName)
	if errors.Is(err, repo.ErrNotFound) {
		return apperr.New(apperr.CodeMissingParam).
			WithMessage("模型未定价，无法配置倍率").WithCause(err)
	}
	if err != nil {
		return internal(err)
	}
	inputMax, outputMax, hasChannel, err := p.floor().MaxChannelCost(ctx, rule.ModelName)
	if err != nil {
		return internal(err)
	}
	if hasChannel {
		if price.InputSale*rule.SaleMultiplier < inputMax*rule.CostMultiplier ||
			price.OutputSale*rule.SaleMultiplier < outputMax*rule.CostMultiplier {
			return apperr.New(apperr.CodeInvalidAmount).
				WithMessage(fmt.Sprintf("倍率后售价低于最高进货价：%s", rule.ModelName)).
				WithCause(fmt.Errorf("sale %.4f×%.2f vs cost %.4f×%.2f (output %.4f vs %.4f)",
					price.InputSale, rule.SaleMultiplier, inputMax, rule.CostMultiplier, price.OutputSale, outputMax))
		}
	}
	return nil
}

// windowsOverlap reports whether two daily windows (each possibly crossing
// midnight) share any minute. Overlap never happens at a shared endpoint:
// windows are half-open [start, end).
func windowsOverlap(s1, e1, s2, e2 time.Time) bool {
	m := func(t time.Time) int { return t.Hour()*60 + t.Minute() }
	a1, b1, a2, b2 := m(s1), m(e1), m(s2), m(e2)
	// Expand each window to its minute sets' overlap logic via the crossing
	// form: [start,1440) ∪ [0,end).
	overlaps := func(as, ae, bs, be int) bool {
		return rangeOverlap(as, 1440, bs, be) || rangeOverlap(0, ae, bs, be)
	}
	if a1 < b1 && a2 < b2 { // both plain
		return rangeOverlap(a1, b1, a2, b2)
	}
	if a1 > b1 && a2 > b2 { // both crossing
		return overlaps(a1, b1, a2, b2)
	}
	if a1 > b1 { // only 1 crosses
		return rangeOverlap(a1, 1440, a2, b2) || rangeOverlap(0, b1, a2, b2)
	}
	// only 2 crosses
	return rangeOverlap(a2, 1440, a1, b1) || rangeOverlap(0, b2, a1, b1)
}

func rangeOverlap(as, ae, bs, be int) bool {
	return as < be && bs < ae
}

func hhmm(t time.Time) string { return fmt.Sprintf("%02d:%02d", t.Hour(), t.Minute()) }

// invalidateRules drops the multiplier cache so the /v1 hot path reads the
// new set within one TTL (design 3.4: 管理端保存时主动 DEL).
func (p *Pricing) invalidateRules(c *gin.Context) {
	if p.Quoter != nil {
		if err := p.Quoter.Invalidate(c.Request.Context()); err != nil {
			// The 30s TTL bounds the staleness; log-only.
			p.Audit.Write(c.Request.Context(), c, "rule.cache-invalidate-failed", "price_rules", 0, nil)
		}
	}
}

func (p *Pricing) floor() SaleFloor {
	if p.floorImpl != nil {
		return p.floorImpl
	}
	if p.Maps != nil {
		return p.Maps // *repo.ChannelModelRepository implements SaleFloor
	}
	return nilSaleFloor{}
}

// nilSaleFloor lets pricing routes run without the floor check (plain tests).
type nilSaleFloor struct{}

func (nilSaleFloor) MaxChannelCost(context.Context, string) (float64, float64, bool, error) {
	return 0, 0, false, nil
}

func (nilSaleFloor) CountModelRefs(context.Context, string) (int, error) {
	return 0, nil
}

// validateSale is the design 4.6 floor: every sale price must stay at or
// above the worst on-sale channel cost of the model.
func validateSale(ctx context.Context, floor SaleFloor, model string, inputSale, outputSale float64) error {
	if inputSale < 0 || outputSale < 0 {
		return apperr.New(apperr.CodeInvalidAmount).
			WithMessage("售价不能为负").WithCause(fmt.Errorf("model %q negative price", model))
	}
	if floor == nil {
		return nil
	}
	inputMax, outputMax, hasChannel, err := floor.MaxChannelCost(ctx, model)
	if err != nil {
		return internal(err)
	}
	if hasChannel && (inputSale < inputMax || outputSale < outputMax) {
		return apperr.New(apperr.CodeInvalidAmount).
			WithMessage(fmt.Sprintf("售价低于在售渠道进货价：%s（进货最高 %.4f/%.4f）", model, inputMax, outputMax)).
			WithCause(fmt.Errorf("model %q sale %.6f/%.6f < channel cost %.6f/%.6f", model, inputSale, outputSale, inputMax, outputMax))
	}
	return nil
}

// mapPricingErr translates the pricing sentinels into business codes.
func mapPricingErr(err error) error {
	switch {
	case errors.Is(err, repo.ErrModelPriceTaken):
		return apperr.New(apperr.CodeConflict).WithMessage("模型已存在").WithCause(err)
	case errors.Is(err, repo.ErrMappingTaken):
		return apperr.New(apperr.CodeConflict).WithMessage("该渠道已配置此模型").WithCause(err)
	case errors.Is(err, repo.ErrNotFound):
		return apperr.New(apperr.CodeNotFound).WithCause(err)
	}
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return err
	}
	return internal(err)
}

func internal(err error) error {
	return apperr.New(apperr.CodeInternal).WithCause(err)
}

func decodeInto(c *gin.Context, dst any) bool {
	if err := httpx.DecodeJSON(c, dst); err != nil {
		httpx.Error(c, err)
		return false
	}
	return true
}
