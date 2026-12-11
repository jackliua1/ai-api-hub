// Package provider is the vendor adaptation layer of design section 3.3:
// the only place a vendor's protocol quirks are allowed to live. The gateway
// speaks one shape (UpstreamRequest → *http.Request, response → Usage);
// adapters translate. Registering a new OpenAI-compatible vendor is data
// (a provider row + a channel), not code.
package provider

import (
	"context"
	"fmt"
	"net/http"
	"sort"
)

// UpstreamRequest is what the gateway wants to send: the mapped upstream
// model name, the (already usage-instrumented) request body, and any
// per-request headers that must survive into the upstream call.
type UpstreamRequest struct {
	Model        string
	Protocol     string // client's wire protocol; empty keeps Chat Completions compatibility
	Body         []byte
	Stream       bool
	ExtraHeaders map[string]string
}

// Channel is the request-time view of one channel row: base URL, the
// decrypted API key, its timeout budget and static extra headers.
type Channel struct {
	BaseURL      string
	Protocol     string // resolved upstream protocol; empty means Chat Completions
	APIKey       string // plaintext, decrypted in memory only (design section 6)
	TimeoutMs    int
	ExtraHeaders map[string]string
}

// Usage is the token accounting of one upstream response (design 3.1).
type Usage struct {
	PromptTokens     int64
	CompletionTokens int64
}

// Adapter is the only vendor-specific seam (design section 3.3): build the
// HTTP request, and read the usage back out of a non-streaming response.
// Streaming usage parsing lives with the gateway's SSE reader, which all
// OpenAI-compatible vendors share.
type Adapter interface {
	Name() string
	BuildRequest(ctx context.Context, in *UpstreamRequest, ch *Channel) (*http.Request, error)
	ParseUsage(resp *http.Response) (Usage, error)
}

// BalanceQuerier is the optional balance-query capability of design 3.8: an
// adapter whose vendor exposes an account-balance API implements it beside
// Adapter. The scheduler's balance tick type-asserts for it — vendors without
// such an API simply never implement it and get skipped with a debug line, so
// adding this capability stays opt-in per vendor and breaks no adapter.
type BalanceQuerier interface {
	// QueryBalance returns the account's remaining balance in the vendor's
	// billing currency. (0, err) means the upstream does not expose a
	// balance API (or it answered nonsense) — not "the balance is zero".
	QueryBalance(ctx context.Context, base, key string) (float64, error)
}

// registry is the adapter table; providers.adapter column values key into it.
var registry = map[string]Adapter{}

// Register adds an adapter under its providers.adapter name; called from
// adapter package init()s.
func Register(a Adapter) {
	registry[a.Name()] = a
}

// Get resolves an adapter name; an unknown adapter is a configuration error
// (a provider row pointing at code that does not exist).
func Get(name string) (Adapter, error) {
	a, ok := registry[name]
	if !ok {
		known := make([]string, 0, len(registry))
		for k := range registry {
			known = append(known, k)
		}
		sort.Strings(known)
		return nil, fmt.Errorf("provider: unknown adapter %q (known: %v)", name, known)
	}
	return a, nil
}
