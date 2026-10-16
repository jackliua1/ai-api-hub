package billing

import (
	"context"

	"ai-api-hub/internal/repo"
)

// RepoRuleSource adapts *repo.PriceRuleRepository to PriceRuleSource — the
// production fallback behind RuleCache. The row→domain conversion lives here
// so repo never imports billing.
type RepoRuleSource struct {
	Rules *repo.PriceRuleRepository
}

// ActiveRules implements PriceRuleSource.
func (s RepoRuleSource) ActiveRules(ctx context.Context) ([]PriceRule, error) {
	rows, err := s.Rules.ActiveRules(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PriceRule, 0, len(rows))
	for _, r := range rows {
		out = append(out, PriceRule{
			ID:             r.ID,
			ModelName:      r.ModelName,
			Label:          r.Label,
			StartTime:      r.StartTime,
			EndTime:        r.EndTime,
			Weekdays:       r.Weekdays,
			SaleMultiplier: r.SaleMultiplier,
			CostMultiplier: r.CostMultiplier,
			EffectiveFrom:  r.EffectiveFrom,
			EffectiveTo:    r.EffectiveTo,
			Status:         r.Status,
		})
	}
	return out, nil
}

// ensure the adapter stays honest about the interface it claims.
var _ PriceRuleSource = RepoRuleSource{}
