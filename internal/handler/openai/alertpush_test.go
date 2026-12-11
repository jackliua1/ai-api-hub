// alertpush_test.go: the design-4.13 gateway webhook mirror — an
// all-channels-failed /v1 call lands the alerts row AND pushes the same
// level/message to the configured robot (落库后推送, same semantics as the
// scheduler tick). The robot is an httptest server; everything else is the
// shared e2e world (testdb + miniredis).
package openai_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/webhook"
)

func TestChatCompletionAllChannelsFailedPushesWebhook(t *testing.T) {
	w := newWorld(t)

	// The fake robot records every push.
	type robotAlert struct {
		Level   string `json:"level"`
		Message string `json:"message"`
	}
	var mu sync.Mutex
	var pushed []robotAlert
	robot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var a robotAlert
		_ = json.Unmarshal(body, &a)
		mu.Lock()
		pushed = append(pushed, a)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer robot.Close()

	// pushCount snapshots the robot's inbox; keep the critical section tiny —
	// Push is synchronous inside the /v1 request path, so a lock held across
	// a chat call would deadlock the handler against the test.
	pushCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(pushed)
	}

	// Attach the pusher before the first request (single-threaded test).
	w.v1.WithAlertPusher(webhook.NewAlertPusher(robot.URL))

	// The only channel always fails: 3 attempts → all-channels-failed → 502,
	// an error usage row, the freeze released, and an open channel alert.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer dead.Close()
	userID, key := w.seedUpstream(t, 10.0, dead.URL)

	rec := w.chat(t, key, `{"model":"e2e-model","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body = %s, want 502 all-channels-failed", rec.Code, rec.Body.String())
	}

	// The alerts row is the source of truth and landed open.
	var level, sourceType, message string
	if err := w.pool.QueryRow(context.Background(), `
		SELECT level, source_type, message FROM alerts WHERE source_type = 'channel' AND status = 'open'`).
		Scan(&level, &sourceType, &message); err != nil {
		t.Fatalf("read alert row: %v", err)
	}
	if level != "warning" {
		t.Errorf("alert level = %q, want warning", level)
	}
	if message == "" {
		t.Error("alert message is empty")
	}

	// The webhook mirrors the row: exactly one push, same level, and the
	// same message the row carries (落库后推送 — no row, no push).
	if got := pushCount(); got != 1 {
		t.Fatalf("webhook pushes = %d, want 1", got)
	}
	mu.Lock()
	if pushed[0].Level != level {
		t.Errorf("pushed level = %q, want %q (mirrors the alerts row)", pushed[0].Level, level)
	}
	if pushed[0].Message != message {
		t.Errorf("pushed message = %q, want the row message %q", pushed[0].Message, message)
	}
	mu.Unlock()

	// A second all-failed call refreshes the same open row (UpsertOpen dedup)
	// but still reports to the robot — an ongoing outage keeps paging.
	// NB: no lock may span this chat — the push is synchronous inside the
	// request, so a held mutex would deadlock the robot handler.
	rec = w.chat(t, key, `{"model":"e2e-model","messages":[{"role":"user","content":"hi again"}]}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("second status = %d, want 502", rec.Code)
	}
	deadline := time.Now().Add(2 * time.Second)
	for pushCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := pushCount(); got != 2 {
		t.Errorf("webhook pushes after second failure = %d, want 2", got)
	}

	// The usage trail recorded the failure without moving money.
	var cost float64
	var status string
	if err := w.pool.QueryRow(context.Background(), `
		SELECT cost, status FROM usage_logs WHERE user_id = $1 ORDER BY id DESC LIMIT 1`, userID).
		Scan(&cost, &status); err != nil {
		t.Fatalf("read usage row: %v", err)
	}
	if status != "error" || cost != 0 {
		t.Errorf("usage row = %s/%v, want error/0 (错误请求不产生扣费)", status, cost)
	}

	// Sanity: the repo list still sees the open alert (dedup key held).
	_, total, err := repo.NewAlertRepository(w.pool).List(context.Background(), repo.AlertFilter{}, 20, 0)
	if err != nil || total != 1 {
		t.Errorf("open alerts = %d/%v, want 1 dedup row", total, err)
	}
}
