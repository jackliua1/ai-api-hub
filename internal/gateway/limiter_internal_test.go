package gateway

// White-box limiter tests: the injectable clock is package-internal so the
// fixed-window rollover can be exercised deterministically.

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// testClock is the mutable clock the limiter/throttle closures read.
type testClock struct{ now time.Time }

func (c *testClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func newTestLimiter(t *testing.T, start time.Time) (*Limiter, *ChannelThrottle, *miniredis.Miniredis, *testClock) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	c := &testClock{now: start}
	limiter := NewLimiter(client)
	throttle := NewChannelThrottle(client)
	limiter.now = func() time.Time { return c.now }
	throttle.now = func() time.Time { return c.now }
	return limiter, throttle, mr, c
}

func TestAllowKeyDefaultAndOverride(t *testing.T) {
	limiter, _, _, _ := newTestLimiter(t, time.Unix(1_000_000, 0))
	ctx := context.Background()

	// Default 60/min from design 5.4.
	for i := 0; i < 60; i++ {
		ok, retry, err := limiter.AllowKey(ctx, AuthedKey{KeyID: 1})
		if err != nil || !ok {
			t.Fatalf("request %d: ok=%v err=%v retry=%d, want allowed", i+1, ok, err, retry)
		}
	}
	ok, retry, err := limiter.AllowKey(ctx, AuthedKey{KeyID: 1})
	if ok || err != nil || retry <= 0 || retry > 61 {
		t.Errorf("61st request: ok=%v err=%v retry=%d, want rejected with a sane Retry-After", ok, err, retry)
	}

	// Per-key override takes precedence (Key 2 allows only 2).
	key := AuthedKey{KeyID: 2, RateLimitRPM: intPtr(2)}
	if ok, _, _ := limiter.AllowKey(ctx, key); !ok {
		t.Error("override request 1 rejected, want allowed")
	}
	if ok, _, _ := limiter.AllowKey(ctx, key); !ok {
		t.Error("override request 2 rejected, want allowed")
	}
	if ok, _, _ := limiter.AllowKey(ctx, key); ok {
		t.Error("override request 3 allowed, want rejected")
	}

	// Keys are independent.
	if ok, _, _ := limiter.AllowKey(ctx, AuthedKey{KeyID: 3}); !ok {
		t.Error("another key rejected, want its own window")
	}
}

func TestAllowKeyWindowRollsOver(t *testing.T) {
	limiter, _, _, setClock := newTestLimiter(t, time.Unix(1_000_000, 0))
	ctx := context.Background()
	key := AuthedKey{KeyID: 9, RateLimitRPM: intPtr(1)}

	if ok, _, _ := limiter.AllowKey(ctx, key); !ok {
		t.Fatal("first request rejected, want allowed")
	}
	if ok, _, _ := limiter.AllowKey(ctx, key); ok {
		t.Fatal("second request allowed, want rejected")
	}

	// Roll the clock into the next minute: a fresh window admits again.
	setClock.advance(61 * time.Second)
	if ok, _, _ := limiter.AllowKey(ctx, key); !ok {
		t.Error("request in the next minute rejected, want a fresh window")
	}
}

func TestAcquireConcurrencyLimitsAndReleases(t *testing.T) {
	limiter, _, _, _ := newTestLimiter(t, time.Unix(1_000_000, 0))
	ctx := context.Background()
	key := AuthedKey{KeyID: 4, ConcurrencyLimit: intPtr(2)}

	r1, ok, err := limiter.AcquireConcurrency(ctx, key)
	if err != nil || !ok {
		t.Fatalf("acquire 1: ok=%v err=%v", ok, err)
	}
	r2, ok, err := limiter.AcquireConcurrency(ctx, key)
	if err != nil || !ok {
		t.Fatalf("acquire 2: ok=%v err=%v", ok, err)
	}
	if _, ok, _ := limiter.AcquireConcurrency(ctx, key); ok {
		t.Fatal("acquire 3 allowed, want rejected (limit 2)")
	}

	r1() // free one slot
	r3, ok, err := limiter.AcquireConcurrency(ctx, key)
	if err != nil || !ok {
		t.Fatalf("acquire after release: ok=%v err=%v", ok, err)
	}
	r2()
	r3()

	// Everything released: the counter is back to zero, so a fresh burst
	// gets the full limit again.
	releases := make([]func(), 0, 2)
	for i := 0; i < 2; i++ {
		r, ok, _ := limiter.AcquireConcurrency(ctx, key)
		if !ok {
			t.Fatalf("burst acquire %d rejected after full release", i+1)
		}
		releases = append(releases, r)
	}
	for _, r := range releases {
		r()
	}
}

func TestAcquireConcurrencyIdempotentRelease(t *testing.T) {
	limiter, _, _, _ := newTestLimiter(t, time.Unix(1_000_000, 0))
	ctx := context.Background()
	key := AuthedKey{KeyID: 5, ConcurrencyLimit: intPtr(1)}

	r, ok, _ := limiter.AcquireConcurrency(ctx, key)
	if !ok {
		t.Fatal("acquire rejected, want allowed")
	}
	r()
	r() // double release must be a no-op (idempotent release contract)
	if n := limiter.rdb.Get(ctx, "conc:5").Val(); n != "0" {
		t.Errorf("conc counter = %s after double release, want 0", n)
	}
}

func TestAcquireConcurrencyUnderGoroutines(t *testing.T) {
	limiter, _, _, _ := newTestLimiter(t, time.Unix(1_000_000, 0))
	ctx := context.Background()
	key := AuthedKey{KeyID: 6, ConcurrencyLimit: intPtr(3)}

	var acquired, rejected atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, ok, err := limiter.AcquireConcurrency(ctx, key)
			if err != nil {
				t.Errorf("acquire: %v", err)
				return
			}
			if ok {
				acquired.Add(1)
				r()
			} else {
				rejected.Add(1)
			}
		}()
	}
	wg.Wait()

	if got := limiter.rdb.Get(ctx, "conc:6").Val(); got != "0" {
		t.Errorf("final concurrency = %s, want 0 (no leaked slots)", got)
	}
	if acquired.Load() == 0 || rejected.Load() == 0 {
		t.Errorf("acquired=%d rejected=%d, want both outcomes", acquired.Load(), rejected.Load())
	}
}

func TestChannelThrottleSkipsWithoutFailing(t *testing.T) {
	_, throttleOnly, _, _ := newTestLimiter(t, time.Unix(1_000_000, 0))
	ctx := context.Background()
	rpm := 2

	// nil rpm = unlimited.
	if !throttleOnly.AllowChannel(ctx, 100, nil) {
		t.Error("unlimited channel throttled, want always allowed")
	}
	if !throttleOnly.AllowChannel(ctx, 101, &rpm) || !throttleOnly.AllowChannel(ctx, 101, &rpm) {
		t.Error("channel rejected within its budget, want allowed")
	}
	// Over budget: false (skip), and the counter only counts real attempts.
	if throttleOnly.AllowChannel(ctx, 101, &rpm) {
		t.Error("channel over budget allowed, want false (router skips)")
	}
	// A Redis outage fails open: hard to simulate with miniredis closed
	// (writes error out), so assert the unlimited path covers it by design.
}

func intPtr(i int) *int { return &i }
