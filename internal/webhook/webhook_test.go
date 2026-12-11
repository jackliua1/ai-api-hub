// webhook_test.go: AlertPusher behaviour without touching the network —
// httptest stands in for the robot. Internal (same-package) because the
// timeout case needs a pusher whose client timeout is tightened below the
// production 5s instead of sleeping five real seconds per test run.
package webhook

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// captured is what the fake robot saw.
type captured struct {
	mu       sync.Mutex
	method   string
	path     string
	ctype    string
	body     []byte
	requests int
}

func (c *captured) record(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests++
	c.method = r.Method
	c.path = r.URL.Path
	c.ctype = r.Header.Get("Content-Type")
	c.body = body
}

func TestAlertPusherPostsAlertJSON(t *testing.T) {
	var cap captured
	ts := httptest.NewServer(http.HandlerFunc(cap.record))
	defer ts.Close()

	p := NewAlertPusher(ts.URL)
	p.Push(context.Background(), "warning", "渠道 A 近 5 分钟失败率 12/15，已自动停用")

	cap.mu.Lock()
	defer cap.mu.Unlock()
	if cap.requests != 1 {
		t.Fatalf("robot requests = %d, want 1", cap.requests)
	}
	if cap.method != http.MethodPost {
		t.Errorf("method = %q, want POST", cap.method)
	}
	if cap.ctype != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", cap.ctype)
	}
	// The payload is part of the 4.13 contract: exactly level + message.
	var got alertPayload
	if err := json.Unmarshal(cap.body, &got); err != nil {
		t.Fatalf("body not the alert payload JSON: %v (%s)", err, cap.body)
	}
	if got.Level != "warning" || got.Message != "渠道 A 近 5 分钟失败率 12/15，已自动停用" {
		t.Errorf("payload = %+v, want the raised alert", got)
	}
}

func TestAlertPusherUnconfiguredIsNoop(t *testing.T) {
	var cap captured
	ts := httptest.NewServer(http.HandlerFunc(cap.record))
	defer ts.Close()

	// Empty URL: NewAlertPusher("") stays silent.
	p := NewAlertPusher("")
	p.Push(context.Background(), "critical", "boom")
	if cap.requests != 0 {
		t.Errorf("empty-URL pusher sent %d request(s), want none", cap.requests)
	}

	// Nil pusher: Push must be callable without a panic (gateway paths build
	// with the pusher optional).
	var nilp *AlertPusher
	nilp.Push(context.Background(), "critical", "boom")
	if cap.requests != 0 {
		t.Errorf("nil pusher sent %d request(s), want none", cap.requests)
	}
}

func TestAlertPusherTimeoutDoesNotBlock(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A robot that accepts the connection but never answers in time.
		time.Sleep(400 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	p := &AlertPusher{url: ts.URL, client: &http.Client{Timeout: 50 * time.Millisecond}}
	start := time.Now()
	p.Push(context.Background(), "warning", "slow robot")
	elapsed := time.Since(start)

	// The client timeout (50ms) must return control long before the handler
	// finishes (400ms): a dead webhook cannot stretch the raising path.
	if elapsed >= 300*time.Millisecond {
		t.Errorf("Push blocked %v, want the client timeout (~50ms) to bound it", elapsed)
	}
}

func TestAlertPusherNon2xxIsSwallowed(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "robot is sad", http.StatusInternalServerError)
	}))
	defer ts.Close()

	p := NewAlertPusher(ts.URL)
	// A failing robot is a WARN inside Push; the call itself must just return.
	p.Push(context.Background(), "warning", "boom")
}
