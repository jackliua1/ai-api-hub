// models.go: GET /v1/models (design section 5.1) — the on-sale model list in
// OpenAI list format, extended with the pricing fields of design 5.6
// (pricing.input_sale/output_sale + the current time-window multiplier) so
// clients can pre-estimate cost.
package openai

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/httpx"
	"ai-api-hub/internal/repo"
)

// ModelsDeps is everything the models list needs beyond key authentication:
// the on-sale price rows and the rule cache for the current multipliers.
type ModelsDeps struct {
	Prices *repo.ModelPriceRepository
	Rules  *billing.RuleCache
	Now    func() time.Time
}

// Models wires GET /v1/models. Authentication uses the same chain as chat
// (an empty model name skips the model whitelist — the list itself is then
// filtered to the key's allowed models when one is configured, design 5.1:
// 平台在售且用户可用).
func Models(authnKey func(ctx context.Context, key, ip, model string) (allowedModels []string, err error), deps ModelsDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		allowed, err := authnKey(c.Request.Context(),
			bearerKey(c.GetHeader("Authorization")), c.ClientIP(), "")
		if err != nil {
			httpx.OpenAIError(c, err)
			return
		}

		prices, err := deps.Prices.ListOnSale(c.Request.Context())
		if err != nil {
			httpx.OpenAIError(c, apperr.New(apperr.CodeInternal).WithCause(err))
			return
		}
		rules, err := deps.Rules.ActiveRules(c.Request.Context())
		if err != nil {
			httpx.OpenAIError(c, apperr.New(apperr.CodeInternal).WithCause(err))
			return
		}
		now := deps.Now
		if now == nil {
			now = time.Now
		}

		data := make([]gin.H, 0, len(prices))
		for _, p := range prices {
			if len(allowed) > 0 && !containsModel(allowed, p.ModelName) {
				continue // not usable by this key (design 5.1: 用户可用)
			}
			hit := billing.HitMultiplier(now(), rulesFor(rules, p.ModelName))
			data = append(data, gin.H{
				"id":       p.ModelName,
				"object":   "model",
				"owned_by": "ai-api-hub",
				"created":  p.UpdatedAt.Unix(),
				"pricing": gin.H{
					"input_sale":  p.InputSale,
					"output_sale": p.OutputSale,
				},
				"price_multiplier": hit.Multiplier,
			})
		}
		c.JSON(http.StatusOK, gin.H{"object": "list", "data": data})
	}
}

// rulesFor narrows the cached rule set to one model (HitMultiplier is
// order-sensitive only within a model's rules).
func rulesFor(all []billing.PriceRule, model string) []billing.PriceRule {
	out := make([]billing.PriceRule, 0, len(all))
	for _, r := range all {
		if r.ModelName == model {
			out = append(out, r)
		}
	}
	return out
}

func containsModel(list []string, model string) bool {
	for _, m := range list {
		if m == model {
			return true
		}
	}
	return false
}
