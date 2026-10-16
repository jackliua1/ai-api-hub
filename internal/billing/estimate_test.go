package billing_test

import (
	"strings"
	"testing"

	"ai-api-hub/internal/billing"
)

func TestEstimateTextTokens(t *testing.T) {
	// CJK counts 1 token per char.
	if got := billing.EstimateTextTokens("你好世界"); got != 4 {
		t.Errorf("CJK tokens = %d, want 4", got)
	}
	// Everything else: 4 chars per token, rounded up.
	if got := billing.EstimateTextTokens("abcdefgh"); got != 2 {
		t.Errorf("ascii tokens = %d, want 2", got)
	}
	if got := billing.EstimateTextTokens("abcde"); got != 2 {
		t.Errorf("ascii remainder tokens = %d, want 2 (ceil 5/4)", got)
	}
	// Mixed: 2 CJK + 4 ascii = 2 + 1.
	if got := billing.EstimateTextTokens("你好abcd"); got != 3 {
		t.Errorf("mixed tokens = %d, want 3", got)
	}
	if got := billing.EstimateTextTokens(""); got != 0 {
		t.Errorf("empty tokens = %d, want 0", got)
	}
	// A long CJK-heavy body: every rune of 你 is one token.
	if got := billing.EstimateTextTokens(strings.Repeat("你", 1000)); got != 1000 {
		t.Errorf("long CJK tokens = %d, want 1000", got)
	}
}

func TestEstimateImageTokens(t *testing.T) {
	if got := billing.EstimateImageTokens(0); got != 0 {
		t.Errorf("zero images = %d, want 0", got)
	}
	if got := billing.EstimateImageTokens(3); got != 1500 {
		t.Errorf("three images = %d, want 1500 (500 each)", got)
	}
}

func TestEstimateCostFormula(t *testing.T) {
	// prompt 2000 tokens (above the 1024 floor), max completion 1000,
	// prices 2 / 4, no multiplier:
	// 2000×2/1e6 + 1000×4/1e6 = 0.004 + 0.004 = 0.008
	if got := billing.EstimateCost(2000, 1000, 2, 4, 1); got != 0.008 {
		t.Errorf("estimate = %v, want 0.008", got)
	}

	// Below the floor: prompt est 100 → max(100, 1024) = 1024.
	if got := billing.EstimateCost(100, 0, 2, 4, 1); got != 1024*2/1e6+4096*4/1e6 {
		t.Errorf("floored estimate = %v, want 1024 input + default 4096 output", got)
	}

	// maxTokens <= 0 falls back to 4096.
	if got := billing.EstimateCost(2000, -5, 2, 4, 1); got != 0.004+4096*4/1e6 {
		t.Errorf("default max tokens estimate = %v", got)
	}

	// The multiplier multiplies the whole estimate (design 3.1: 预估按高倍率).
	if got := billing.EstimateCost(2000, 1000, 2, 4, 2); got != 0.016 {
		t.Errorf("multiplied estimate = %v, want 0.016", got)
	}
}
