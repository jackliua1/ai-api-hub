package profile

import (
	"context"
	"math"
	"strconv"

	"ai-api-hub/internal/contract"
	"ai-api-hub/internal/repo"
)

const lowBalanceThresholdKey = "low_balance_threshold"

// SettingReader reads one runtime setting.
type SettingReader interface {
	Get(ctx context.Context, key string) (string, error)
}

// FrozenReader reads the user's in-flight reservation total.
type FrozenReader interface {
	Frozen(ctx context.Context, userID int64) (float64, error)
}

// ArrearsReader reports the billing gate flag for one user.
type ArrearsReader interface {
	IsArrears(ctx context.Context, userID int64) (bool, error)
}

// PriceReader reads currently on-sale model prices.
type PriceReader interface {
	ListOnSale(ctx context.Context) ([]repo.ModelPrice, error)
}

// UsageReader reads the user's grouped usage totals.
type UsageReader interface {
	UserUsage(ctx context.Context, userID int64, group, range_ string) ([]repo.StatsRow, error)
}

// Service enriches a full profile with independently nullable indicators.
type Service struct {
	settings SettingReader
	freezer  FrozenReader
	arrears  ArrearsReader
	prices   PriceReader
	usage    UsageReader
}

// New wires the optional profile enrichment sources.
func New(settings SettingReader, freezer FrozenReader, arrears ArrearsReader, prices PriceReader, usage UsageReader) *Service {
	return &Service{settings: settings, freezer: freezer, arrears: arrears, prices: prices, usage: usage}
}

// Enrich reads each source independently; a failed source stays nil rather than
// turning an unavailable measurement into a fabricated zero or false value.
func (s *Service) Enrich(ctx context.Context, userID int64, balance float64) contract.ProfileIndicators {
	var result contract.ProfileIndicators
	if s == nil {
		return result
	}
	if s.settings != nil {
		if raw, err := s.settings.Get(ctx, lowBalanceThresholdKey); err == nil {
			if threshold, err := strconv.ParseFloat(raw, 64); err == nil && finite(threshold) && threshold >= 0 && finite(balance) {
				low := balance <= threshold
				result.LowBalance = &low
			}
		}
	}
	if s.freezer != nil {
		if value, err := s.freezer.Frozen(ctx, userID); err == nil && finite(value) {
			result.Frozen = &value
		}
	}
	if s.arrears != nil {
		if value, err := s.arrears.IsArrears(ctx, userID); err == nil {
			result.Arrears = &value
		}
	}
	if s.prices != nil && s.usage != nil && finite(balance) {
		prices, priceErr := s.prices.ListOnSale(ctx)
		if priceErr == nil {
			usage, usageErr := s.usage.UserUsage(ctx, userID, "model", "7d")
			if usageErr == nil {
				if value := availableTokens(balance, prices, usage); value != nil {
					result.AvailableTokens = value
				}
			}
		}
	}
	return result
}

// availableTokens estimates quota using the user's 7-day model/token mix. If
// there is no usage, every on-sale model receives equal weight and token mix is
// estimated as 80% input / 20% output.
func availableTokens(balance float64, prices []repo.ModelPrice, usage []repo.StatsRow) *float64 {
	if !finite(balance) || len(prices) == 0 {
		return nil
	}
	byModel := make(map[string]repo.ModelPrice, len(prices))
	for _, price := range prices {
		if price.Status != "on" || !finite(price.InputSale) || !finite(price.OutputSale) || price.InputSale < 0 || price.OutputSale < 0 {
			continue
		}
		byModel[price.ModelName] = price
	}
	if len(byModel) == 0 {
		return nil
	}

	var weightedPrice, totalWeight float64
	for _, row := range usage {
		if row.PromptTokens < 0 || row.CompletionTokens < 0 {
			return nil
		}
		promptTokens := float64(row.PromptTokens)
		completionTokens := float64(row.CompletionTokens)
		tokens := promptTokens + completionTokens
		if !finite(tokens) {
			return nil
		}
		if tokens == 0 {
			continue
		}
		if row.Model == nil {
			return nil
		}
		price, ok := byModel[*row.Model]
		if !ok {
			return nil
		}
		cost := promptTokens*price.InputSale + completionTokens*price.OutputSale
		if !finite(cost) || !finite(tokens) {
			return nil
		}
		weightedPrice += cost
		totalWeight += tokens
	}
	if totalWeight == 0 {
		if len(usage) != 0 {
			// Usage exists but contains no priceable tokens; don't mislabel it as
			// a no-usage estimate.
			for _, row := range usage {
				if row.Calls > 0 {
					return nil
				}
			}
		}
		for _, price := range byModel {
			weightedPrice += price.InputSale*0.8 + price.OutputSale*0.2
		}
		totalWeight = float64(len(byModel))
	}
	average := weightedPrice / totalWeight
	if !finite(average) || average <= 0 {
		return nil
	}
	available := balance * 1e6 / average
	if !finite(available) || available < 0 {
		return nil
	}
	return &available
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}
