// balance_test.go: the upstream balance tick against a real PostgreSQL schema
// (testdb) with mock adapters — one implementing the balance capability, one
// whose query fails, one without it at all. Skips without a database.
package scheduler_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"ai-api-hub/internal/provider"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/scheduler"
	"ai-api-hub/internal/testdb"
)

// stubBalanceAdapter implements provider.Adapter + provider.BalanceQuerier
// with canned answers and counts its queries.
type stubBalanceAdapter struct {
	name    string
	balance float64
	err     error

	mu      sync.Mutex
	queries int
	lastKey string
}

func (a *stubBalanceAdapter) Name() string { return a.name }

func (a *stubBalanceAdapter) BuildRequest(context.Context, *provider.UpstreamRequest, *provider.Channel) (*http.Request, error) {
	return nil, errors.New("stubBalanceAdapter: BuildRequest is not part of the balance tick")
}

func (a *stubBalanceAdapter) ParseUsage(*http.Response) (provider.Usage, error) {
	return provider.Usage{}, errors.New("stubBalanceAdapter: ParseUsage is not part of the balance tick")
}

func (a *stubBalanceAdapter) QueryBalance(_ context.Context, _, key string) (float64, error) {
	a.mu.Lock()
	a.queries++
	a.lastKey = key
	a.mu.Unlock()
	if a.err != nil {
		return 0, a.err
	}
	return a.balance, nil
}

// stubPlainAdapter implements provider.Adapter only: the common vendor case
// with no balance API, which the tick must skip without any noise.
type stubPlainAdapter struct{ name string }

func (a *stubPlainAdapter) Name() string { return a.name }

func (a *stubPlainAdapter) BuildRequest(context.Context, *provider.UpstreamRequest, *provider.Channel) (*http.Request, error) {
	return nil, errors.New("stubPlainAdapter: BuildRequest is not part of the balance tick")
}

func (a *stubPlainAdapter) ParseUsage(*http.Response) (provider.Usage, error) {
	return provider.Usage{}, errors.New("stubPlainAdapter: ParseUsage is not part of the balance tick")
}

func TestBalanceCheckerRecordsProviderSnapshots(t *testing.T) {
	pool := testdb.Pool(t, "scheduler_balance_test")
	ctx := context.Background()

	querier := &stubBalanceAdapter{name: "testbalance-querier", balance: 42.5}
	failer := &stubBalanceAdapter{name: "testbalance-failing", err: errors.New("upstream balance API answered 404")}
	plain := &stubPlainAdapter{name: "testbalance-plain"}
	provider.Register(querier)
	provider.Register(failer)
	provider.Register(plain)

	providers := repo.NewProviderRepository(pool)
	pQuerier, err := providers.Create(ctx, repo.CreateProviderInput{Code: "balq", Name: "Querier Vendor", Adapter: querier.Name()})
	if err != nil {
		t.Fatalf("create querier provider: %v", err)
	}
	pFailing, err := providers.Create(ctx, repo.CreateProviderInput{Code: "balf", Name: "Failing Vendor", Adapter: failer.Name()})
	if err != nil {
		t.Fatalf("create failing provider: %v", err)
	}
	pPlain, err := providers.Create(ctx, repo.CreateProviderInput{Code: "balp", Name: "Plain Vendor", Adapter: plain.Name()})
	if err != nil {
		t.Fatalf("create plain provider: %v", err)
	}

	channels := repo.NewChannelRepository(pool)
	seed := func(providerID int64) repo.Channel {
		t.Helper()
		c, err := channels.Create(ctx, repo.CreateChannelInput{
			Name: fmt.Sprintf("ch-%d", providerID), ProviderID: providerID,
			BaseURL: "https://upstream.example/v1", APIKeyEncrypted: "sealed",
			Weight: 100, Priority: 100, TimeoutMs: 30000,
		})
		if err != nil {
			t.Fatalf("create channel: %v", err)
		}
		return c
	}
	seed(pQuerier.ID) // enabled → queried
	seed(pFailing.ID) // enabled → queried, fails
	seed(pPlain.ID)   // enabled → skipped (no capability)
	if _, err := channels.UpdateStatus(ctx, seed(pQuerier.ID).ID, repo.ChannelStatusDisabled); err != nil {
		t.Fatalf("disable extra channel: %v", err)
	}

	checker := scheduler.NewBalanceChecker(pool, func(sealed string) (string, error) {
		return "key-for-" + sealed, nil
	})
	if err := checker.Check(ctx); err != nil {
		t.Fatalf("Check: %v", err)
	}

	// The capable provider gets the snapshot (balance + check timestamp) and
	// the decrypted key travelled through.
	got, err := providers.GetByID(ctx, pQuerier.ID)
	if err != nil {
		t.Fatalf("reload querier provider: %v", err)
	}
	if got.Balance == nil || *got.Balance != 42.5 {
		t.Errorf("querier provider balance = %v, want 42.5", got.Balance)
	}
	if got.BalanceCheckedAt == nil {
		t.Error("querier provider balance_checked_at is NULL, want the check timestamp")
	}
	querier.mu.Lock()
	queries, lastKey := querier.queries, querier.lastKey
	querier.mu.Unlock()
	if queries != 1 {
		t.Errorf("querier adapter called %d time(s), want 1 (the disabled channel is skipped)", queries)
	}
	if lastKey != "key-for-sealed" {
		t.Errorf("upstream key = %q, want the decrypted channel key", lastKey)
	}

	// The failing and capability-less providers keep their NULL snapshot:
	// a skipped or failed query must not fabricate a balance.
	for _, p := range []repo.Provider{pFailing, pPlain} {
		got, err := providers.GetByID(ctx, p.ID)
		if err != nil {
			t.Fatalf("reload provider %s: %v", p.Code, err)
		}
		if got.Balance != nil || got.BalanceCheckedAt != nil {
			t.Errorf("provider %s snapshot = %v/%v, want untouched NULLs", p.Code, got.Balance, got.BalanceCheckedAt)
		}
	}
}
