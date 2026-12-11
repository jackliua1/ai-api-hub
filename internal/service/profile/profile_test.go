package profile

import (
	"context"
	"errors"
	"math"
	"testing"

	"ai-api-hub/internal/repo"
)

func TestAvailableTokensUsesUsageWeightedInputOutputPrices(t *testing.T) {
	modelA, modelB := "a", "b"
	prices := []repo.ModelPrice{
		{ModelName: modelA, InputSale: 1, OutputSale: 3, Status: "on"},
		{ModelName: modelB, InputSale: 10, OutputSale: 20, Status: "on"},
	}
	usage := []repo.StatsRow{
		{Model: &modelA, PromptTokens: 80, CompletionTokens: 20},
		{Model: &modelB, PromptTokens: 0, CompletionTokens: 100},
	}
	got := availableTokens(12, prices, usage)
	if got == nil {
		t.Fatal("availableTokens returned nil")
	}
	// Weighted price: (80*1 + 20*3 + 100*20) / 200 = 10.7.
	want := 12 * 1e6 / 10.7
	if math.Abs(*got-want) > 1e-6 {
		t.Fatalf("available tokens = %v, want %v", *got, want)
	}
}

func TestAvailableTokensFallsBackToEqualModel80_20Mix(t *testing.T) {
	prices := []repo.ModelPrice{
		{ModelName: "a", InputSale: 10, OutputSale: 20, Status: "on"},
		{ModelName: "b", InputSale: 30, OutputSale: 40, Status: "on"},
	}
	got := availableTokens(1, prices, nil)
	if got == nil {
		t.Fatal("availableTokens returned nil")
	}
	// Equal model weighting: average((10*.8+20*.2), (30*.8+40*.2)) = 22.
	if want := 1e6 / 22; math.Abs(*got-want) > 1e-6 {
		t.Fatalf("available tokens = %v, want %v", *got, want)
	}
}

func TestAvailableTokensRejectsMissingInvalidAndZeroPrice(t *testing.T) {
	for name, prices := range map[string][]repo.ModelPrice{
		"missing": nil,
		"zero":    {{ModelName: "a", Status: "on"}},
		"nan":     {{ModelName: "a", InputSale: math.NaN(), Status: "on"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := availableTokens(1, prices, nil); got != nil {
				t.Fatalf("availableTokens = %v, want nil", *got)
			}
		})
	}
	if got := availableTokens(math.Inf(1), []repo.ModelPrice{{ModelName: "a", InputSale: 1, Status: "on"}}, nil); got != nil {
		t.Fatalf("non-finite balance produced %v", *got)
	}
}

func TestEnrichKeepsFailedSourcesNilIndependently(t *testing.T) {
	service := New(
		settingsFake{err: errors.New("settings unavailable")},
		freezerFake{value: 0},
		arrearsFake{err: errors.New("redis unavailable")},
		priceSourceFake{rows: []repo.ModelPrice{{ModelName: "m", InputSale: 1, OutputSale: 2, Status: "on"}}},
		usageSourceFake{err: errors.New("usage unavailable")},
	)
	got := service.Enrich(context.Background(), 9, 5)
	if got.LowBalance != nil || got.Arrears != nil || got.AvailableTokens != nil {
		t.Fatalf("failed source fabricated values: %+v", got)
	}
	if got.Frozen == nil || *got.Frozen != 0 {
		t.Fatalf("successful zero frozen amount should remain measurable: %+v", got)
	}
}

type settingsFake struct {
	value string
	err   error
}

func (f settingsFake) Get(context.Context, string) (string, error) { return f.value, f.err }

type freezerFake struct {
	value float64
	err   error
}

func (f freezerFake) Frozen(context.Context, int64) (float64, error) { return f.value, f.err }

type arrearsFake struct {
	value bool
	err   error
}

func (f arrearsFake) IsArrears(context.Context, int64) (bool, error) { return f.value, f.err }

type priceSourceFake struct {
	rows []repo.ModelPrice
	err  error
}

func (f priceSourceFake) ListOnSale(context.Context) ([]repo.ModelPrice, error) { return f.rows, f.err }

type usageSourceFake struct {
	rows []repo.StatsRow
	err  error
}

func (f usageSourceFake) UserUsage(context.Context, int64, string, string) ([]repo.StatsRow, error) {
	return f.rows, f.err
}

func TestNilServiceEnrichment(t *testing.T) {
	var service *Service
	got := service.Enrich(context.Background(), 1, 1)
	if got.LowBalance != nil || got.AvailableTokens != nil || got.Frozen != nil || got.Arrears != nil {
		t.Fatalf("nil service returned indicators %+v", got)
	}
}
