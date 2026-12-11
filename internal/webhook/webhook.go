// Package webhook owns the ALERT_WEBHOOK_URL push of design 4.13 — every
// alert raised anywhere in the process (gateway settlement/all-channels-failed
// paths, scheduler health tick) also reaches the configured robot (飞书/企微)
// besides its alerts row. The push is strictly best-effort: the PostgreSQL
// row is the source of truth, a hung or unreachable robot costs at most one
// 5s-timeout POST per alert and can never fail or delay the raising path.
//
// The type started life in internal/scheduler (P1) and moved here in M3 so
// the gateway can share it without importing the scheduler (a background-jobs
// package) from a request-path package — both now depend on this leaf.
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// alertPushTimeout bounds one webhook POST. Five seconds is generous for a
// robot that only ACKs, yet small enough that a dead endpoint cannot stretch
// a tick (or a settlement error path) past its own latency budget.
const alertPushTimeout = 5 * time.Second

// alertPayload is the pushed JSON. Level + message mirror the alerts row's own
// columns; source ids stay internal — the robot side needs no channel ids.
type alertPayload struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

// AlertPusher posts alerts to one webhook URL. A nil pusher, an empty URL and
// an unconfigured NewAlertPusher("") are all valid no-ops, so callers need no
// feature flag of their own (设计 4.13: 配置了才推送).
type AlertPusher struct {
	url    string
	client *http.Client // shared across pushes: one connection pool, one timeout
}

// NewAlertPusher wires the pusher; url comes from ALERT_WEBHOOK_URL and an
// empty value disables pushing entirely.
func NewAlertPusher(url string) *AlertPusher {
	return &AlertPusher{
		url:    url,
		client: &http.Client{Timeout: alertPushTimeout},
	}
}

// Push posts one alert. Design decision: synchronous inside the raising call
// instead of a fire-and-forget goroutine — the 5s client timeout already
// bounds the worst case, the alert volume is tiny (UpsertOpen dedupes), and a
// detached goroutine would race process shutdown mid-POST. Errors are WARNs,
// never returned: the webhook mirrors the alert row, it is not a delivery
// contract.
func (p *AlertPusher) Push(ctx context.Context, level, message string) {
	if p == nil || p.url == "" {
		return
	}
	payload, err := json.Marshal(alertPayload{Level: level, Message: message})
	if err != nil {
		slog.Warn("webhook: encode alert payload", "error", err)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(payload))
	if err != nil {
		slog.Warn("webhook: build alert request", "error", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		slog.Warn("webhook: push alert", "error", err)
		return
	}
	defer resp.Body.Close()
	// Drain (a slice of) the body so the connection returns to the pool and
	// gets reused by the next push.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		slog.Warn("webhook: alert endpoint answered", "status", resp.StatusCode)
	}
}
