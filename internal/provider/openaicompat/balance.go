// balance.go: the optional BalanceQuerier capability (design 3.8) for
// OpenAI-compatible upstreams. The one-api/new-api ecosystem standardized on
// the old OpenAI dashboard endpoint credit_grants, which is the one carrying
// an actual remaining balance — subscription's hard_limit_usd is a spending
// cap, not money left, so it is deliberately not used.
package openaicompat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"

	"ai-api-hub/internal/provider"
)

// balanceTimeout bounds one balance call independent of the caller's context:
// the scheduler's hourly tick ctx allows a full hour, a single hung upstream
// must not occupy a worker that long.
const balanceTimeout = 15 * time.Second

// balanceClient is shared across queries: connection reuse, one timeout.
var balanceClient = &http.Client{Timeout: balanceTimeout}

// QueryBalance asks the upstream for the remaining credit through the
// dashboard billing endpoint. Not every OpenAI-compatible vendor ships one —
// a non-2xx answer is returned as a plain error meaning "this upstream has no
// balance API"; the scheduler's tick treats any error as skip-with-debug, not
// as a channel fault (设计 3.8: 不支持的用探测兜底).
func (Adapter) QueryBalance(ctx context.Context, base, key string) (float64, error) {
	root, err := apiRoot(base)
	if err != nil {
		return 0, fmt.Errorf("openaicompat: balance query: %w", err)
	}
	balanceURL := *root
	balanceURL.Path += "/dashboard/billing/credit_grants"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, balanceURL.String(), nil)
	if err != nil {
		return 0, fmt.Errorf("openaicompat: build balance request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	resp, err := balanceClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("openaicompat: balance request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, fmt.Errorf("openaicompat: read balance response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("openaicompat: upstream balance API answered %d (endpoint not provided?)", resp.StatusCode)
	}

	// total_available is the OpenAI shape; some vendors suffix it with _usd.
	var doc struct {
		TotalAvailable    *float64 `json:"total_available"`
		TotalAvailableUSD *float64 `json:"total_available_usd"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return 0, fmt.Errorf("openaicompat: decode balance: %w", err)
	}
	balance := doc.TotalAvailable
	if balance == nil {
		balance = doc.TotalAvailableUSD
	}
	if balance == nil || *balance < 0 || math.IsNaN(*balance) || math.IsInf(*balance, 0) {
		return 0, fmt.Errorf("openaicompat: balance response carries no usable total_available")
	}
	return *balance, nil
}

// interface guard: the capability must always satisfy the optional contract.
var _ provider.BalanceQuerier = Adapter{}
