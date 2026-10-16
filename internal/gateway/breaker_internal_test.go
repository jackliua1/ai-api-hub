package gateway

import (
	"context"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func newTestBreaker(t *testing.T) *Breaker {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return NewBreaker(client)
}

// expireOpen simulates the 60s open window elapsing by deleting the key —
// Allow only reads EXISTS, and Redis-side TTL expiry is standard SETEX
// behaviour that does not need re-testing. (miniredis.FastForward deadlocks
// behind a live command connection, so the direct deletion is the reliable
// equivalent here.)
func expireOpen(t *testing.T, b *Breaker, channel int64) {
	t.Helper()
	if err := b.rdb.Del(context.Background(), b.key(channel, "open")).Err(); err != nil {
		t.Fatalf("expire open: %v", err)
	}
}

func mustAllow(t *testing.T, b *Breaker, channel int64) bool {
	t.Helper()
	ok, err := b.Allow(context.Background(), channel)
	if err != nil {
		t.Fatalf("Allow: %v", err)
	}
	return ok
}

func tripConsecutively(t *testing.T, b *Breaker, channel int64) {
	t.Helper()
	for i := 0; i < tripAfterConsecutive; i++ {
		if err := b.RecordFailure(context.Background(), channel); err != nil {
			t.Fatalf("RecordFailure: %v", err)
		}
	}
}

func TestBreakerStaysClosedOnSporadicFailures(t *testing.T) {
	b := newTestBreaker(t)
	ctx := context.Background()

	// Successes keep clearing the streak: never trips.
	b.RecordFailure(ctx, 1)
	b.RecordSuccess(ctx, 1)
	b.RecordFailure(ctx, 1)
	b.RecordFailure(ctx, 1)
	b.RecordSuccess(ctx, 1)
	if !mustAllow(t, b, 1) {
		t.Error("breaker open after sporadic failures, want closed")
	}
}

func TestBreakerTripsOnConsecutiveFailures(t *testing.T) {
	b := newTestBreaker(t)

	for i := 0; i < tripAfterConsecutive-1; i++ {
		_ = b.RecordFailure(context.Background(), 1)
		if !mustAllow(t, b, 1) {
			t.Fatalf("breaker tripped after %d failures, want open only at %d", i+1, tripAfterConsecutive)
		}
	}
	_ = b.RecordFailure(context.Background(), 1)
	if mustAllow(t, b, 1) {
		t.Error("breaker still closed after 5 consecutive failures, want open")
	}
}

func TestBreakerTripsOnWindowFailureRate(t *testing.T) {
	b := newTestBreaker(t)
	ctx := context.Background()

	// Alternate failures and successes within one minute: the streak keeps
	// resetting, but the window rate rule sees the big picture. 6 fails out
	// of 11 samples (54.5% > 50%) trips at the 11th sample; every earlier
	// point stays under the rule (≤50% or <10 samples).
	for i := 0; i < rateTripSamples; i++ {
		if i%2 == 0 {
			_ = b.RecordFailure(ctx, 1)
		} else {
			b.RecordSuccess(ctx, 1)
		}
		if i%2 == 1 && !mustAllow(t, b, 1) {
			t.Fatalf("tripped early at sample %d (before the rate rule can fire)", i+1)
		}
	}
	// 10 samples: 5 fails / 5 successes = exactly 50% — not >50% yet.
	if !mustAllow(t, b, 1) {
		t.Fatal("tripped at exactly 50%, want closed (strictly greater)")
	}
	_ = b.RecordFailure(ctx, 1) // 6 fails / 11 samples = 54.5%
	if mustAllow(t, b, 1) {
		t.Error("breaker closed above 50% window failure rate with ≥10 samples, want open")
	}
}

func TestBreakerHalfOpenAdmitsOneProbe(t *testing.T) {
	b := newTestBreaker(t)

	tripConsecutively(t, b, 1)
	if mustAllow(t, b, 1) {
		t.Fatal("breaker open, want rejected")
	}

	// Past the open window: the first caller wins the probe slot, everyone
	// else within the probe TTL is turned away.
	expireOpen(t, b, 1)
	if !mustAllow(t, b, 1) {
		t.Fatal("probe request rejected after the open window, want one admitted")
	}
	if mustAllow(t, b, 1) {
		t.Error("second concurrent caller admitted during half-open, want bypassed")
	}
}

func TestBreakerSuccessClosesAfterProbe(t *testing.T) {
	b := newTestBreaker(t)
	ctx := context.Background()

	tripConsecutively(t, b, 1)
	expireOpen(t, b, 1)
	if !mustAllow(t, b, 1) {
		t.Fatal("no probe admitted")
	}

	b.RecordSuccess(ctx, 1) // probe succeeded → breaker fully closes
	for i := 0; i < 5; i++ {
		if !mustAllow(t, b, 1) {
			t.Fatal("traffic rejected after a successful probe, want closed")
		}
	}

	// The streak was cleared: a couple of new failures do not trip.
	_ = b.RecordFailure(ctx, 1)
	_ = b.RecordFailure(ctx, 1)
	if !mustAllow(t, b, 1) {
		t.Error("streak not cleared by the closing success, tripped too early")
	}
}

func TestBreakerFailedProbeReTrips(t *testing.T) {
	b := newTestBreaker(t)

	tripConsecutively(t, b, 1)
	expireOpen(t, b, 1)
	if !mustAllow(t, b, 1) {
		t.Fatal("no probe admitted")
	}

	_ = b.RecordFailure(context.Background(), 1) // the probe failed
	if mustAllow(t, b, 1) {
		t.Error("breaker not re-tripped by a failed probe, want open for another 60s")
	}
}
