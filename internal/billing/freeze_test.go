package billing_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/apperr"
	"ai-api-hub/internal/billing"
)

func newFreezer(t *testing.T) (*billing.Freezer, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return billing.NewFreezer(client), mr
}

func TestFreezeReleaseSymmetryUnderConcurrency(t *testing.T) {
	freezer, _ := newFreezer(t)
	ctx := context.Background()

	const workers = 20
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := freezer.Freeze(ctx, 1, 11, 0.001); err != nil {
				t.Errorf("Freeze: %v", err)
			}
			if err := freezer.Release(ctx, 1, 11, 0.001); err != nil {
				t.Errorf("Release: %v", err)
			}
		}()
	}
	wg.Wait()

	got, err := freezer.Frozen(ctx, 1)
	if err != nil {
		t.Fatalf("Frozen: %v", err)
	}
	if got != 0 {
		t.Errorf("frozen after freeze/release cycles = %v, want 0 (no leak)", got)
	}
	gotKey, err := freezer.FrozenForKey(ctx, 11)
	if err != nil {
		t.Fatalf("FrozenForKey: %v", err)
	}
	if gotKey != 0 {
		t.Errorf("frozen_key after cycles = %v, want 0", gotKey)
	}
}

func TestFreezeAccumulatesAndReleaseFloorsAtZero(t *testing.T) {
	freezer, _ := newFreezer(t)
	ctx := context.Background()

	if err := freezer.Freeze(ctx, 2, 22, 0.5); err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	if err := freezer.Freeze(ctx, 2, 22, 0.25); err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	if got, _ := freezer.Frozen(ctx, 2); got != 0.75 {
		t.Errorf("frozen = %v, want 0.75", got)
	}

	// Releasing more than frozen (a lost-freeze crash recovery path) floors
	// at zero instead of going negative.
	if err := freezer.Release(ctx, 2, 22, 2.0); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if got, _ := freezer.Frozen(ctx, 2); got != 0 {
		t.Errorf("frozen after over-release = %v, want 0", got)
	}
}

func TestFreezeRefreshesTTL(t *testing.T) {
	freezer, mr := newFreezer(t)
	ctx := context.Background()

	if err := freezer.Freeze(ctx, 3, 33, 0.1); err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	// Freeze at t=0 (expires t=10m), again at t=9m: the explicit PEXPIRE
	// must push expiry to t=19m, so the key is still alive at t=18m. Without
	// the refresh the first TTL would have killed it at t=10m (design 3.1:
	// TTL 不随累加自动续期 — the code must PEXPIRE on every freeze).
	mr.FastForward(9 * time.Minute)
	if err := freezer.Freeze(ctx, 3, 33, 0.1); err != nil {
		t.Fatalf("second Freeze: %v", err)
	}
	mr.FastForward(9 * time.Minute)
	if got, _ := freezer.Frozen(ctx, 3); got != 0.2 {
		t.Errorf("frozen = %v, want 0.2 (refresh must keep the key alive past the first TTL)", got)
	}
}

func TestPrecheckBalanceVsFrozen(t *testing.T) {
	freezer, _ := newFreezer(t)
	ctx := context.Background()

	// 0.008 frozen: a balance of 0.01 cannot afford another 0.005 estimate.
	if err := freezer.Freeze(ctx, 4, 44, 0.008); err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	err := billing.Precheck(ctx, freezer, 4, 44, 0.01, 0.005, nil)
	if !apperr.HasCode(err, apperr.CodeInsufficientBalance) {
		t.Errorf("precheck err = %v, want 40200 (balance − frozen < estimate)", err)
	}

	// The same balance affords a 0.002 estimate.
	if err := billing.Precheck(ctx, freezer, 4, 44, 0.01, 0.002, nil); err != nil {
		t.Errorf("affordable precheck = %v, want pass", err)
	}

	// Exactly equal passes: 放行条件是 balance − frozen ≥ estimate.
	if err := billing.Precheck(ctx, freezer, 4, 44, 0.01, 0.002, nil); err != nil {
		t.Errorf("boundary precheck = %v, want pass", err)
	}
}

func TestPrecheckDailyLimit(t *testing.T) {
	freezer, _ := newFreezer(t)
	ctx := context.Background()
	limit := 1.0

	// Spent 0.6 recorded today; freezing 0.3 more leaves 0.1 headroom.
	recorder := billing.NewDailySpendRecorder(freezer.Client())
	if err := recorder.Add(ctx, 55, 0.6); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := freezer.Freeze(ctx, 5, 55, 0.3); err != nil {
		t.Fatalf("Freeze: %v", err)
	}

	// spent(0.6) + frozen_key(0.3) + estimate(0.2) = 1.1 > 1 → 42901.
	err := billing.Precheck(ctx, freezer, 5, 55, 10, 0.2, &limit)
	if !apperr.HasCode(err, apperr.CodeKeyDailyQuota) {
		t.Errorf("precheck err = %v, want 42901 (daily quota exceeded)", err)
	}

	// estimate 0.1 fits exactly: 0.6 + 0.3 + 0.1 = 1.0 ≤ 1.
	if err := billing.Precheck(ctx, freezer, 5, 55, 10, 0.1, &limit); err != nil {
		t.Errorf("boundary precheck = %v, want pass", err)
	}

	// nil limit = unlimited day spend (the balance check still applies).
	if err := billing.Precheck(ctx, freezer, 5, 55, 10, 0.2, nil); err != nil {
		t.Errorf("unlimited precheck = %v, want pass", err)
	}
}

func TestDailySpendRecorderAccumulatesWithTTL(t *testing.T) {
	freezer, _ := newFreezer(t)
	ctx := context.Background()
	recorder := billing.NewDailySpendRecorder(freezer.Client())

	if err := recorder.Add(ctx, 66, 0.25); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := recorder.Add(ctx, 66, 0.5); err != nil {
		t.Fatalf("Add: %v", err)
	}
	got, err := recorder.Spent(ctx, 66)
	if err != nil {
		t.Fatalf("Spent: %v", err)
	}
	if got != 0.75 {
		t.Errorf("spent = %v, want 0.75", got)
	}
	if ttl, err := freezer.Client().TTL(ctx, "keyday:66:"+time.Now().UTC().Format("20060102")).Result(); err != nil || ttl <= 0 {
		t.Errorf("keyday TTL = %v err = %v, want set (48h)", ttl, err)
	}

	// A different key spends independently.
	if err := recorder.Add(ctx, 67, 1.0); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if got, _ := recorder.Spent(ctx, 67); got != 1.0 {
		t.Errorf("other key spent = %v, want 1.0", got)
	}
}

func TestFreezerNilClientFailsClosed(t *testing.T) {
	freezer := billing.NewFreezer(nil)
	if err := freezer.Freeze(context.Background(), 1, 1, 1); err == nil {
		t.Error("nil client Freeze succeeded, want a fail-closed error")
	}
	if err := billing.Precheck(context.Background(), freezer, 1, 1, 1, 1, nil); err == nil {
		t.Error("nil client Precheck succeeded, want a fail-closed error")
	}
}
