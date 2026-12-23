package gateway

import (
	"context"
	"errors"
	"testing"

	"ai-api-hub/internal/repo"
)

// --- fakes ---------------------------------------------------------------

type fakeGateBreaker struct {
	deny map[int64]bool
}

func (f *fakeGateBreaker) Allow(_ context.Context, id int64) (bool, error) {
	return !f.deny[id], nil
}

type fakeGateThrottle struct {
	deny map[int64]bool
}

func (f *fakeGateThrottle) AllowChannel(_ context.Context, id int64, _ *int) bool {
	return !f.deny[id]
}

func candidate(id, priority, weight int64) repo.ChannelCandidate {
	return repo.ChannelCandidate{ChannelID: id, Priority: int(priority), Weight: int(weight)}
}

func planOf(candidates ...repo.ChannelCandidate) repo.RoutePlan {
	return repo.RoutePlan{Candidates: candidates}
}

// collect drains the iterator into a slice of channel ids.
func collect(t *testing.T, iter func() (repo.ChannelCandidate, bool)) []int64 {
	t.Helper()
	var got []int64
	for {
		c, ok := iter()
		if !ok {
			return got
		}
		got = append(got, c.ChannelID)
	}
}

// errGateBreaker models the audited Allow contract (audit L2): a Redis
// read failure answers fail-open — ok=true with a non-nil error.
type errGateBreaker struct{}

func (errGateBreaker) Allow(context.Context, int64) (bool, error) {
	return true, errors.New("redis down")
}

func TestPickerSingleChannel(t *testing.T) {
	p := NewPicker(&fakeGateBreaker{}, &fakeGateThrottle{})
	iter := p.Iterate(context.Background(), planOf(candidate(1, 100, 100)), nil)
	if c, ok := iter(); !ok || c.ChannelID != 1 {
		t.Fatalf("first = %v ok=%v, want channel 1", c, ok)
	}
	if _, ok := iter(); ok {
		t.Error("second candidate handed out, want exhausted")
	}
}

func TestPickerOrdersByPriority(t *testing.T) {
	p := NewPicker(&fakeGateBreaker{}, &fakeGateThrottle{})
	// Equal weights make the weighted draw deterministic (single-element groups aside).
	plan := planOf(
		candidate(30, 20, 1),
		candidate(10, 10, 1),
		candidate(20, 15, 1),
	)
	got := collect(t, p.Iterate(context.Background(), plan, nil))
	want := []int64{10, 20, 30}
	if got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("order = %v, want %v (priority ASC)", got, want)
	}
}

func TestPickerWeightedRandomDistributes(t *testing.T) {
	deterministic := &Picker{breaker: &fakeGateBreaker{}, throttle: &fakeGateThrottle{}}
	deterministic.weightedPick = weightedRandomIndex

	// Same priority, weights 1 vs 3 over 1000 draws: both channels must
	// appear, and the light one in [15%, 35%] (expected 25%).
	plan := planOf(candidate(1, 100, 1), candidate(2, 100, 3))
	counts := map[int64]int{}
	for i := 0; i < 1000; i++ {
		iter := deterministic.Iterate(context.Background(), plan, nil)
		if c, ok := iter(); !ok {
			t.Fatal("iterator exhausted on the first draw")
		} else {
			counts[c.ChannelID]++
		}
	}
	if counts[1] == 0 || counts[2] == 0 {
		t.Fatalf("distribution = %v, want both channels hit (灰度, not weight DESC)", counts)
	}
	share := float64(counts[1]) / float64(counts[1]+counts[2])
	if share < 0.15 || share > 0.35 {
		t.Errorf("light channel share = %.2f, want ~0.25", share)
	}
}

func TestPickerSkipsOpenBreaker(t *testing.T) {
	p := NewPicker(&fakeGateBreaker{deny: map[int64]bool{10: true}}, &fakeGateThrottle{})
	plan := planOf(candidate(10, 10, 1), candidate(20, 20, 1))

	got := collect(t, p.Iterate(context.Background(), plan, nil))
	if len(got) != 1 || got[0] != 20 {
		t.Errorf("candidates = %v, want only 20 (breaker-open 10 bypassed)", got)
	}
}

func TestPickerSkipsThrottledChannelWithoutFailing(t *testing.T) {
	p := NewPicker(&fakeGateBreaker{}, &fakeGateThrottle{deny: map[int64]bool{10: true}})
	plan := planOf(candidate(10, 10, 1), candidate(20, 20, 1))

	got := collect(t, p.Iterate(context.Background(), plan, nil))
	if len(got) != 1 || got[0] != 20 {
		t.Errorf("candidates = %v, want only 20 (throttled 10 顺延)", got)
	}
}

func TestPickerSkipSetWalksOnce(t *testing.T) {
	p := NewPicker(&fakeGateBreaker{}, &fakeGateThrottle{})
	plan := planOf(candidate(1, 100, 1), candidate(2, 100, 1))
	skip := map[int64]bool{1: true} // first channel already tried by the caller

	got := collect(t, p.Iterate(context.Background(), plan, skip))
	if len(got) != 1 || got[0] != 2 {
		t.Errorf("candidates = %v, want only 2 (skip set respected)", got)
	}
}

// audit L2: a breaker read failure must not skip the channel. Allow's
// (true, err) is fail-open; the Picker logs the error and still hands the
// candidate out instead of silently bypassing it.
func TestPickerFailsOpenWhenBreakerErrors(t *testing.T) {
	p := NewPicker(errGateBreaker{}, &fakeGateThrottle{})
	plan := planOf(candidate(10, 10, 1), candidate(20, 20, 1))

	got := collect(t, p.Iterate(context.Background(), plan, nil))
	if len(got) != 2 || got[0] != 10 || got[1] != 20 {
		t.Errorf("candidates = %v, want 10 then 20 (breaker read error must fail open)", got)
	}
}
