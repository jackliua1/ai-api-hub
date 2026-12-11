package openaicompat_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ai-api-hub/internal/provider"
	"ai-api-hub/internal/provider/openaicompat"
)

// balanceServer stands in for a vendor's dashboard billing endpoint and
// records what the adapter actually asked for.
func balanceServer(t *testing.T, status int, body string) (*httptest.Server, *[]http.Request) {
	t.Helper()
	var seen []http.Request
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, *r)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(ts.Close)
	return ts, &seen
}

func TestQueryBalanceParsesCreditGrants(t *testing.T) {
	ts, seen := balanceServer(t, http.StatusOK,
		`{"object":"credit_summary","total_granted":100.0,"total_used":25.5,"total_available":74.5}`)

	balance, err := openaicompat.Adapter{}.QueryBalance(context.Background(), ts.URL, "sk-vendor")
	if err != nil {
		t.Fatalf("QueryBalance: %v", err)
	}
	if balance != 74.5 {
		t.Errorf("balance = %v, want 74.5", balance)
	}

	req := (*seen)[0]
	if req.Method != http.MethodGet {
		t.Errorf("method = %q, want GET", req.Method)
	}
	if req.URL.Path != "/v1/dashboard/billing/credit_grants" {
		t.Errorf("path = %q, want /v1/dashboard/billing/credit_grants (base root gets /v1)", req.URL.Path)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer sk-vendor" {
		t.Errorf("Authorization = %q, want the bearer vendor key", got)
	}
}

func TestQueryBalanceURLVariants(t *testing.T) {
	// The same shapes endpointURL accepts: a bare host gets /v1 appended, a
	// versioned base must not double it, a full chat endpoint still resolves
	// to the API root.
	tests := []struct {
		suffix   string // appended to the test server host
		wantPath string
	}{
		{"", "/v1/dashboard/billing/credit_grants"},
		{"/v1", "/v1/dashboard/billing/credit_grants"},
		{"/v1/", "/v1/dashboard/billing/credit_grants"},
		{"/v1/chat/completions", "/v1/dashboard/billing/credit_grants"},
	}
	for _, tt := range tests {
		ts, seen := balanceServer(t, http.StatusOK, `{"total_available":1}`)
		base := ts.URL + tt.suffix
		if _, err := (openaicompat.Adapter{}).QueryBalance(context.Background(), base, "k"); err != nil {
			t.Fatalf("base %q: %v", base, err)
		}
		if got := (*seen)[0].URL.Path; got != tt.wantPath {
			t.Errorf("base %q → path %q, want %q", base, got, tt.wantPath)
		}
		ts.Close()
	}
}

func TestQueryBalanceAcceptsUSDSuffixedField(t *testing.T) {
	ts, _ := balanceServer(t, http.StatusOK, `{"total_available_usd":12.25}`)

	balance, err := openaicompat.Adapter{}.QueryBalance(context.Background(), ts.URL, "k")
	if err != nil {
		t.Fatalf("QueryBalance: %v", err)
	}
	if balance != 12.25 {
		t.Errorf("balance = %v, want the total_available_usd fallback", balance)
	}
}

func TestQueryBalanceUnsupportedUpstream(t *testing.T) {
	// Most OpenAI-compatible vendors never shipped the dashboard API: a 404
	// must surface as a plain error, not a zero balance.
	ts, _ := balanceServer(t, http.StatusNotFound, `{"error":{"message":"no such endpoint"}}`)

	balance, err := openaicompat.Adapter{}.QueryBalance(context.Background(), ts.URL, "k")
	if err == nil {
		t.Fatalf("QueryBalance on a 404 upstream = %v, want an error", balance)
	}
	if balance != 0 {
		t.Errorf("balance on error = %v, want 0", balance)
	}
}

func TestQueryBalanceRejectsUnusableBody(t *testing.T) {
	tests := []struct{ name, body string }{
		{"no balance fields", `{"object":"credit_summary"}`},
		{"not json", `<html>login page</html>`},
		{"negative balance", `{"total_available":-1}`},
	}
	for _, tt := range tests {
		ts, _ := balanceServer(t, http.StatusOK, tt.body)
		if _, err := (openaicompat.Adapter{}).QueryBalance(context.Background(), ts.URL, "k"); err == nil {
			t.Errorf("body %q (%s): parsed without error, want error", tt.body, tt.name)
		}
	}
}

func TestQueryBalanceHonorsContextDeadline(t *testing.T) {
	ts, _ := balanceServer(t, http.StatusOK, `{"total_available":1}`)
	// Slow it down after wiring: the default handler answers instantly, so
	// replace it with one that holds the request past the deadline.
	ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		fmt.Fprint(w, `{"total_available":1}`)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := openaicompat.Adapter{}.QueryBalance(ctx, ts.URL, "k")
	if err == nil {
		t.Fatal("QueryBalance with an expired ctx returned no error")
	}
	if elapsed := time.Since(start); elapsed >= 250*time.Millisecond {
		t.Errorf("QueryBalance blocked %v, want the ctx deadline (~50ms) to bound it", elapsed)
	}
}

// TestQueryBalanceImplementsCapability is the compile-time proof that the
// openaicompat adapter carries the optional balance capability the
// scheduler asserts for.
func TestQueryBalanceImplementsCapability(t *testing.T) {
	var a provider.Adapter = openaicompat.Adapter{}
	if _, ok := a.(provider.BalanceQuerier); !ok {
		t.Fatal("openaicompat.Adapter does not implement provider.BalanceQuerier")
	}
}
