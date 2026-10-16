// estimate.go: the token estimation fallback of design section 3.1 point 6 —
// 中文字符按 1 token/字，其余字符按 4 字符/token，图片按 500 token/张 — plus
// the pre-deduct cost estimate of design 3.1 point 2. The gateway uses the
// same functions for settlement fallback (usage capture) and for the
// precheck estimate, so both sides of the money can never disagree.
package billing

import (
	"unicode"
)

// DefaultMaxCompletionTokens is the output budget assumed when the client
// did not send max_tokens (design 3.1 point 2).
const DefaultMaxCompletionTokens = 4096

// MinEstimatePromptTokens is the floor under the prompt estimate: tiny
// prompts still cost a round trip and the vendor bills minimum overhead.
const MinEstimatePromptTokens = 1024

// tokensPerNonCJKChar is the "4 字符/token" rule for non-CJK text.
const tokensPerNonCJKChar = 4

// tokensPerImage is the flat per-image prompt cost (design 3.1 point 6).
const tokensPerImage = 500

// EstimateTextTokens estimates one text blob: CJK runes count 1 token each,
// every other rune 1/4 token, rounded up per blob.
func EstimateTextTokens(s string) int64 {
	var cjk, other int64
	for _, r := range s {
		if unicode.Is(unicode.Han, r) ||
			unicode.Is(unicode.Hiragana, r) ||
			unicode.Is(unicode.Katakana, r) ||
			unicode.Is(unicode.Hangul, r) {
			cjk++
			continue
		}
		other++
	}
	tokens := cjk + (other+tokensPerNonCJKChar-1)/tokensPerNonCJKChar
	return tokens
}

// EstimateImageTokens totals the flat per-image prompt cost.
func EstimateImageTokens(images int) int64 {
	if images <= 0 {
		return 0
	}
	return int64(images) * tokensPerImage
}

// EstimateCost prices the worst plausible outcome of one call before it is
// placed (design 3.1 point 2):
//
//	max(est(prompt), 1024) × input_sale/1e6 + (max_tokens or 4096) × output_sale/1e6, × m
//
// m is the time-window multiplier — the estimate uses the hit multiplier so
// an ×2 window cannot sneak an underfunded request through. maxTokens <= 0
// selects DefaultMaxCompletionTokens. The result is intentionally not
// rounded: it is a Redis counter input, not a ledger amount.
func EstimateCost(promptTokens, maxTokens int64, inputSale, outputSale, multiplier float64) float64 {
	if maxTokens <= 0 {
		maxTokens = DefaultMaxCompletionTokens
	}
	prompt := promptTokens
	if prompt < MinEstimatePromptTokens {
		prompt = MinEstimatePromptTokens
	}
	return (float64(prompt)*inputSale + float64(maxTokens)*outputSale) * multiplier / 1e6
}
