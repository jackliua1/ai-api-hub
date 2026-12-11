package openai_test

// These tests use the production router and gateway from newWorld. All three
// request, completion, and SSE fixtures are handwritten in their native wire
// formats: a converter must not also manufacture its own expected result.
// Do not use t.Parallel: newWorld recreates the shared openai_test schema.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/protocol"
	"ai-api-hub/internal/repo"
)

type protocolFrame struct {
	event string
	data  string
}

type protocolFixture struct {
	name     string
	wire     string
	path     string
	request  string
	response string
	frames   []protocolFrame
	// The prefix contains a started stream and text, but no tool or terminator.
	prefix int
}

var protocolFixtures = []protocolFixture{
	{
		name: "chat", wire: protocol.ChatCompletions, path: "/v1/chat/completions",
		request: `{
			"model":"e2e-model","stream":false,"max_tokens":64,
			"messages":[
				{"role":"system","content":"Use the weather tool."},
				{"role":"user","content":"Check Paris."},
				{"role":"assistant","content":"Looking up Paris.","tool_calls":[{"id":"call_history","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\",\"unit\":\"celsius\"}"}}]},
				{"role":"tool","tool_call_id":"call_history","content":"18 C and sunny"},
				{"role":"user","content":"Now check Tokyo."}
			],
			"tools":[{"type":"function","function":{"name":"get_weather","description":"Read the weather","parameters":{"type":"object","properties":{"city":{"type":"string"},"unit":{"type":"string","enum":["celsius","fahrenheit"]}},"required":["city"],"additionalProperties":false}}}],
			"tool_choice":{"type":"function","function":{"name":"get_weather"}}
		}`,
		response: `{"id":"reply-protocol","object":"chat.completion","created":1700000000,"model":"e2e-model-v1","choices":[{"index":0,"message":{"role":"assistant","content":"Checking Tokyo.","tool_calls":[{"id":"call_next","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\",\"unit\":\"celsius\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":120,"completion_tokens":45,"total_tokens":165}}`,
		frames: []protocolFrame{
			{data: `{"id":"reply-protocol","object":"chat.completion.chunk","created":1700000000,"model":"e2e-model-v1","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`},
			{data: `{"id":"reply-protocol","object":"chat.completion.chunk","created":1700000000,"model":"e2e-model-v1","choices":[{"index":0,"delta":{"content":"Checking "},"finish_reason":null}]}`},
			{data: `{"id":"reply-protocol","object":"chat.completion.chunk","created":1700000000,"model":"e2e-model-v1","choices":[{"index":0,"delta":{"content":"Tokyo."},"finish_reason":null}]}`},
			{data: `{"id":"reply-protocol","object":"chat.completion.chunk","created":1700000000,"model":"e2e-model-v1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_next","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\""}}]},"finish_reason":null}]}`},
			{data: `{"id":"reply-protocol","object":"chat.completion.chunk","created":1700000000,"model":"e2e-model-v1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"Tokyo\",\"unit\":\"celsius\"}"}}]},"finish_reason":null}]}`},
			{data: `{"id":"reply-protocol","object":"chat.completion.chunk","created":1700000000,"model":"e2e-model-v1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`},
			{data: `{"id":"reply-protocol","object":"chat.completion.chunk","created":1700000000,"model":"e2e-model-v1","choices":[],"usage":{"prompt_tokens":120,"completion_tokens":45,"total_tokens":165}}`},
			{data: `[DONE]`},
		},
		prefix: 3,
	},
	{
		name: "messages", wire: protocol.AnthropicMessages, path: "/v1/messages",
		request: `{
			"model":"e2e-model","stream":false,"max_tokens":64,"system":"Use the weather tool.",
			"messages":[
				{"role":"user","content":[{"type":"text","text":"Check Paris."}]},
				{"role":"assistant","content":[{"type":"text","text":"Looking up Paris."},{"type":"tool_use","id":"call_history","name":"get_weather","input":{"city":"Paris","unit":"celsius"}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_history","content":[{"type":"text","text":"18 C and sunny"}]},{"type":"text","text":"Now check Tokyo."}]}
			],
			"tools":[{"name":"get_weather","description":"Read the weather","input_schema":{"type":"object","properties":{"city":{"type":"string"},"unit":{"type":"string","enum":["celsius","fahrenheit"]}},"required":["city"],"additionalProperties":false}}],
			"tool_choice":{"type":"tool","name":"get_weather"}
		}`,
		response: `{"id":"reply-protocol","type":"message","role":"assistant","model":"e2e-model-v1","content":[{"type":"text","text":"Checking Tokyo."},{"type":"tool_use","id":"call_next","name":"get_weather","input":{"city":"Tokyo","unit":"celsius"}}],"stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":120,"output_tokens":45}}`,
		frames: []protocolFrame{
			{event: "message_start", data: `{"type":"message_start","message":{"id":"reply-protocol","type":"message","role":"assistant","model":"e2e-model-v1","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":120,"output_tokens":0}}}`},
			{event: "content_block_start", data: `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{event: "content_block_delta", data: `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Checking "}}`},
			{event: "content_block_delta", data: `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Tokyo."}}`},
			{event: "content_block_stop", data: `{"type":"content_block_stop","index":0}`},
			{event: "content_block_start", data: `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_next","name":"get_weather","input":{}}}`},
			{event: "content_block_delta", data: `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"city\":\""}}`},
			{event: "content_block_delta", data: `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"Tokyo\",\"unit\":\"celsius\"}"}}`},
			{event: "content_block_stop", data: `{"type":"content_block_stop","index":1}`},
			{event: "message_delta", data: `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":45}}`},
			{event: "message_stop", data: `{"type":"message_stop"}`},
		},
		prefix: 4,
	},
	{
		name: "responses", wire: protocol.Responses, path: "/v1/responses",
		request: `{
			"model":"e2e-model","stream":false,"max_output_tokens":64,"instructions":"Use the weather tool.",
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"Check Paris."}]},
				{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Looking up Paris.","annotations":[]}]},
				{"type":"function_call","call_id":"call_history","name":"get_weather","arguments":"{\"city\":\"Paris\",\"unit\":\"celsius\"}"},
				{"type":"function_call_output","call_id":"call_history","output":"18 C and sunny"},
				{"type":"message","role":"user","content":[{"type":"input_text","text":"Now check Tokyo."}]}
			],
			"tools":[{"type":"function","name":"get_weather","description":"Read the weather","parameters":{"type":"object","properties":{"city":{"type":"string"},"unit":{"type":"string","enum":["celsius","fahrenheit"]}},"required":["city"],"additionalProperties":false},"strict":false}],
			"tool_choice":{"type":"function","name":"get_weather"}
		}`,
		response: `{"id":"reply-protocol","object":"response","created_at":1700000000,"model":"e2e-model-v1","status":"completed","output":[{"id":"msg_native","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Checking Tokyo.","annotations":[]}]},{"id":"fc_native","type":"function_call","call_id":"call_next","name":"get_weather","arguments":"{\"city\":\"Tokyo\",\"unit\":\"celsius\"}","status":"completed"}],"error":null,"incomplete_details":null,"usage":{"input_tokens":120,"output_tokens":45,"total_tokens":165}}`,
		frames: []protocolFrame{
			{event: "response.created", data: `{"type":"response.created","sequence_number":0,"response":{"id":"reply-protocol","object":"response","created_at":1700000000,"model":"e2e-model-v1","status":"in_progress","output":[],"error":null,"usage":null}}`},
			{event: "response.output_item.added", data: `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_native","type":"message","role":"assistant","status":"in_progress","content":[]}}`},
			{event: "response.content_part.added", data: `{"type":"response.content_part.added","sequence_number":2,"item_id":"msg_native","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`},
			{event: "response.output_text.delta", data: `{"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_native","output_index":0,"content_index":0,"delta":"Checking "}`},
			{event: "response.output_text.delta", data: `{"type":"response.output_text.delta","sequence_number":4,"item_id":"msg_native","output_index":0,"content_index":0,"delta":"Tokyo."}`},
			{event: "response.output_text.done", data: `{"type":"response.output_text.done","sequence_number":5,"item_id":"msg_native","output_index":0,"content_index":0,"text":"Checking Tokyo."}`},
			{event: "response.content_part.done", data: `{"type":"response.content_part.done","sequence_number":6,"item_id":"msg_native","output_index":0,"content_index":0,"part":{"type":"output_text","text":"Checking Tokyo.","annotations":[]}}`},
			{event: "response.output_item.done", data: `{"type":"response.output_item.done","sequence_number":7,"output_index":0,"item":{"id":"msg_native","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Checking Tokyo.","annotations":[]}]}}`},
			{event: "response.output_item.added", data: `{"type":"response.output_item.added","sequence_number":8,"output_index":1,"item":{"id":"fc_native","type":"function_call","call_id":"call_next","name":"get_weather","arguments":"","status":"in_progress"}}`},
			{event: "response.function_call_arguments.delta", data: `{"type":"response.function_call_arguments.delta","sequence_number":9,"item_id":"fc_native","output_index":1,"delta":"{\"city\":\""}`},
			{event: "response.function_call_arguments.delta", data: `{"type":"response.function_call_arguments.delta","sequence_number":10,"item_id":"fc_native","output_index":1,"delta":"Tokyo\",\"unit\":\"celsius\"}"}`},
			{event: "response.function_call_arguments.done", data: `{"type":"response.function_call_arguments.done","sequence_number":11,"item_id":"fc_native","output_index":1,"arguments":"{\"city\":\"Tokyo\",\"unit\":\"celsius\"}"}`},
			{event: "response.output_item.done", data: `{"type":"response.output_item.done","sequence_number":12,"output_index":1,"item":{"id":"fc_native","type":"function_call","call_id":"call_next","name":"get_weather","arguments":"{\"city\":\"Tokyo\",\"unit\":\"celsius\"}","status":"completed"}}`},
			{event: "response.completed", data: `{"type":"response.completed","sequence_number":13,"response":{"id":"reply-protocol","object":"response","created_at":1700000000,"model":"e2e-model-v1","status":"completed","output":[{"id":"msg_native","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Checking Tokyo.","annotations":[]}]},{"id":"fc_native","type":"function_call","call_id":"call_next","name":"get_weather","arguments":"{\"city\":\"Tokyo\",\"unit\":\"celsius\"}","status":"completed"}],"error":null,"incomplete_details":null,"usage":{"input_tokens":120,"output_tokens":45,"total_tokens":165}}}`},
		},
		prefix: 5,
	},
}

type protocolSeed struct {
	userID       int64
	keyID        int64
	providerID   int64
	channelID    int64
	providerCode string
	key          string
}

func protocolSeedUpstream(t *testing.T, w *world, vendorURL, wire string, override bool) protocolSeed {
	t.Helper()
	var seed protocolSeed
	seed.userID, seed.key = w.seedUpstream(t, 10, vendorURL)
	seed.keyID = firstKeyID(t, w, seed.userID)
	ctx := context.Background()
	if err := w.pool.QueryRow(ctx, `
		SELECT c.id, p.id, p.code FROM channels c
		JOIN providers p ON p.id = c.provider_id WHERE c.base_url = $1`, vendorURL).
		Scan(&seed.channelID, &seed.providerID, &seed.providerCode); err != nil {
		t.Fatalf("read seeded protocol route: %v", err)
	}
	providerWire, channelWire := wire, ""
	if override {
		providerWire, channelWire = protocol.ChatCompletions, wire
		if wire == protocol.ChatCompletions {
			providerWire = protocol.Responses
		}
	}
	if _, err := w.pool.Exec(ctx, `UPDATE providers SET protocol = $2 WHERE id = $1`, seed.providerID, providerWire); err != nil {
		t.Fatalf("set provider protocol: %v", err)
	}
	if _, err := w.pool.Exec(ctx, `UPDATE channels SET protocol = $2 WHERE id = $1`, seed.channelID, channelWire); err != nil {
		t.Fatalf("set channel protocol: %v", err)
	}
	return seed
}

func protocolSetPriority(t *testing.T, w *world, channelID int64, priority int) {
	t.Helper()
	if _, err := w.pool.Exec(context.Background(), `UPDATE channels SET priority = $2 WHERE id = $1`, channelID, priority); err != nil {
		t.Fatalf("set channel priority: %v", err)
	}
}

func protocolRequestBody(fixture protocolFixture, stream bool) string {
	if stream {
		return strings.Replace(fixture.request, `"stream":false`, `"stream":true`, 1)
	}
	return fixture.request
}

func protocolCall(w *world, client protocolFixture, key, body, requestID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, client.path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	// Both headers deliberately carry the client key, including on Chat and
	// Responses. Only the encrypted channel key may reach any vendor.
	req.Header.Set("X-Api-Key", key)
	req.Header.Set("Anthropic-Version", "1900-01-01")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-Id", requestID)
	rec := httptest.NewRecorder()
	w.engine.ServeHTTP(rec, req)
	return rec
}

type protocolObservedRequest struct {
	method     string
	path       string
	header     http.Header
	body       string
	frozenUser float64
	frozenKey  float64
	err        error
}

// Capture inside the vendor handler, assert on the test goroutine. A nonzero
// snapshot proves the successful and failed calls really froze funds in flight.
func protocolObserve(w *world, seed protocolSeed, req *http.Request) protocolObservedRequest {
	observed := protocolObservedRequest{method: req.Method, path: req.URL.RequestURI(), header: req.Header.Clone()}
	raw, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
	if err != nil {
		observed.err = fmt.Errorf("read vendor request: %w", err)
		return observed
	}
	observed.body = string(raw)
	freezer := billing.NewFreezer(w.rdb)
	observed.frozenUser, err = freezer.Frozen(context.Background(), seed.userID)
	if err != nil {
		observed.err = err
		return observed
	}
	observed.frozenKey, observed.err = freezer.FrozenForKey(context.Background(), seed.keyID)
	return observed
}

func protocolTakeRequest(t *testing.T, observed <-chan protocolObservedRequest) protocolObservedRequest {
	t.Helper()
	select {
	case req := <-observed:
		return req
	default:
		t.Fatal("vendor received no request")
		return protocolObservedRequest{}
	}
}

func protocolAssertUpstream(t *testing.T, req protocolObservedRequest, upstream protocolFixture, clientProtocol, clientKey string, stream bool) {
	t.Helper()
	if req.err != nil {
		t.Fatalf("observe vendor request: %v", req.err)
	}
	protocolEqual(t, "upstream method", req.method, http.MethodPost)
	protocolEqual(t, "upstream path", req.path, upstream.path)
	protocolEqual(t, "upstream content type", req.header.Get("Content-Type"), "application/json")
	accept := "application/json"
	if stream {
		accept = "text/event-stream"
	}
	protocolEqual(t, "upstream accept", req.header.Get("Accept"), accept)
	if upstream.wire == protocol.AnthropicMessages {
		protocolEqual(t, "vendor Messages API key", req.header.Get("X-Api-Key"), "sk-vendor-key")
		protocolEqual(t, "vendor Messages authorization", req.header.Get("Authorization"), "")
		protocolEqual(t, "vendor Messages version", req.header.Get("Anthropic-Version"), "2023-06-01")
	} else {
		protocolEqual(t, "vendor bearer key", req.header.Get("Authorization"), "Bearer sk-vendor-key")
		protocolEqual(t, "vendor X-Api-Key", req.header.Get("X-Api-Key"), "")
		protocolEqual(t, "non-Messages version header", req.header.Get("Anthropic-Version"), "")
	}
	for name, values := range req.header {
		for _, value := range values {
			if strings.Contains(value, clientKey) {
				t.Errorf("client key leaked in upstream header %s", name)
			}
		}
	}
	if strings.Contains(req.body, clientKey) {
		t.Error("client key leaked in upstream body")
	}
	if req.frozenUser <= 0 || req.frozenKey <= 0 {
		t.Errorf("in-flight freeze = %v/%v, want positive user and key freezes", req.frozenUser, req.frozenKey)
	}
	protocolMoney(t, "matching in-flight freezes", req.frozenUser, req.frozenKey)

	// Compare the actual native request against the independently handwritten
	// target fixture, including system placement, function schema, call IDs,
	// argument JSON, tool result association, and absence of foreign fields.
	got, want := protocolDecode(t, req.body), protocolDecode(t, upstream.request)
	want["model"], want["stream"] = "e2e-model-v1", stream
	if upstream.wire == protocol.Responses && clientProtocol != protocol.Responses {
		// Cross-protocol conversion must not enable Responses storage by default.
		want["store"] = false
	}
	if upstream.wire == protocol.ChatCompletions {
		if stream {
			want["stream_options"] = map[string]any{"include_usage": true}
		}
		// Responses explicitly defaults strict to false; Chat may spell the
		// same non-strict schema with or without that optional false value.
		tool := protocolObject(t, protocolArray(t, got["tools"], 1)[0])
		function := protocolObject(t, tool["function"])
		if strict, present := function["strict"]; present {
			protocolEqual(t, "non-strict Chat function", strict, false)
			delete(function, "strict")
		}
	}
	protocolEqual(t, "native upstream request", got, want)
}

func protocolWriteFrames(out http.ResponseWriter, frames []protocolFrame) {
	out.Header().Set("Content-Type", "text/event-stream")
	for _, frame := range frames {
		if frame.event != "" {
			if _, err := fmt.Fprintf(out, "event: %s\n", frame.event); err != nil {
				return
			}
		}
		if _, err := fmt.Fprintf(out, "data: %s\n\n", frame.data); err != nil {
			return
		}
		out.(http.Flusher).Flush()
	}
}

type protocolUsage struct {
	id, keyID, channelID, providerID    int64
	requestID, model, upstreamModel     string
	status, settlement, source, finish  string
	errorMsg                            string
	stream                              bool
	prompt, completion                  int
	cost, upstreamCost, profit, balance float64
	multiplier                          float64
	attempts                            []repo.Attempt
	snapshot                            repo.PriceSnapshot
}

func protocolReadUsage(t *testing.T, w *world, userID int64) protocolUsage {
	t.Helper()
	protocolAssertCounts(t, w, userID, 1, -1)
	var usage protocolUsage
	var attempts, snapshot []byte
	if err := w.pool.QueryRow(context.Background(), `
		SELECT id, request_id, COALESCE(api_key_id, 0), COALESCE(channel_id, 0), COALESCE(provider_id, 0),
			model, COALESCE(upstream_model, ''), status, COALESCE(settlement, ''), usage_source,
			COALESCE(finish_reason, ''), COALESCE(error_msg, ''), stream, prompt_tokens, completion_tokens,
			cost, upstream_cost, profit, COALESCE(balance_at_settlement, 0), price_multiplier, attempts, price_snapshot
		FROM usage_logs WHERE user_id = $1`, userID).
		Scan(&usage.id, &usage.requestID, &usage.keyID, &usage.channelID, &usage.providerID,
			&usage.model, &usage.upstreamModel, &usage.status, &usage.settlement, &usage.source,
			&usage.finish, &usage.errorMsg, &usage.stream, &usage.prompt, &usage.completion,
			&usage.cost, &usage.upstreamCost, &usage.profit, &usage.balance, &usage.multiplier, &attempts, &snapshot); err != nil {
		t.Fatalf("read protocol usage: %v", err)
	}
	if err := json.Unmarshal(attempts, &usage.attempts); err != nil {
		t.Fatalf("decode protocol attempts: %v", err)
	}
	if err := json.Unmarshal(snapshot, &usage.snapshot); err != nil {
		t.Fatalf("decode protocol price snapshot: %v", err)
	}
	return usage
}

func protocolAssertSettled(t *testing.T, w *world, seed protocolSeed, requestID string, stream bool, source, finish, attemptStatus string) protocolUsage {
	t.Helper()
	protocolAssertCounts(t, w, seed.userID, 1, 1)
	usage := protocolReadUsage(t, w, seed.userID)
	protocolEqual(t, "request ID", usage.requestID, requestID)
	protocolEqual(t, "usage API key", usage.keyID, seed.keyID)
	protocolEqual(t, "usage channel", usage.channelID, seed.channelID)
	protocolEqual(t, "usage provider", usage.providerID, seed.providerID)
	protocolEqual(t, "usage platform model", usage.model, "e2e-model")
	protocolEqual(t, "usage upstream model", usage.upstreamModel, "e2e-model-v1")
	protocolEqual(t, "usage stream flag", usage.stream, stream)
	protocolEqual(t, "usage status", usage.status, "ok")
	protocolEqual(t, "usage settlement", usage.settlement, "settled")
	protocolEqual(t, "usage source", usage.source, source)
	protocolEqual(t, "usage finish reason", usage.finish, finish)
	protocolEqual(t, "usage attempt count", len(usage.attempts), 1)
	protocolAssertAttempt(t, usage.attempts[0], seed, 1, attemptStatus)
	protocolEqual(t, "frozen price snapshot", usage.snapshot, repo.PriceSnapshot{InputSale: 2, OutputSale: 4, InputCost: 1, OutputCost: 2})
	protocolMoney(t, "sale multiplier", usage.multiplier, 1)
	protocolMoney(t, "token sale arithmetic", usage.cost, float64(usage.prompt*2+usage.completion*4)/1e6)
	protocolMoney(t, "token purchase arithmetic", usage.upstreamCost, float64(usage.prompt+usage.completion*2)/1e6)
	protocolMoney(t, "profit arithmetic", usage.profit, usage.cost-usage.upstreamCost)
	wantBalance := 10 - usage.cost
	protocolMoney(t, "persisted user balance", balanceOf(t, w.pool, seed.userID), wantBalance)
	protocolMoney(t, "usage balance snapshot", usage.balance, wantBalance)
	var ledgerType, remark string
	var amount, balanceAfter float64
	var usageID int64
	if err := w.pool.QueryRow(context.Background(), `
		SELECT type, amount, balance_after, usage_log_id, remark FROM transactions WHERE user_id = $1`, seed.userID).
		Scan(&ledgerType, &amount, &balanceAfter, &usageID, &remark); err != nil {
		t.Fatalf("read protocol ledger: %v", err)
	}
	protocolEqual(t, "ledger type", ledgerType, "consume")
	protocolEqual(t, "ledger usage link", usageID, usage.id)
	protocolEqual(t, "ledger model", remark, "e2e-model")
	protocolMoney(t, "ledger amount", amount, -usage.cost)
	protocolMoney(t, "ledger balance", balanceAfter, wantBalance)
	protocolAssertReleased(t, w, seed, false)
	spent, err := billing.NewDailySpendRecorder(w.rdb).Spent(context.Background(), seed.keyID)
	if err != nil {
		t.Fatalf("read protocol daily spend: %v", err)
	}
	protocolMoney(t, "daily spend", spent, usage.cost)
	return usage
}

func protocolAssertAttempt(t *testing.T, attempt repo.Attempt, seed protocolSeed, no int, status string) {
	t.Helper()
	protocolEqual(t, "attempt number", attempt.No, no)
	protocolEqual(t, "attempt channel", attempt.ChannelID, seed.channelID)
	protocolEqual(t, "attempt provider", attempt.Provider, seed.providerCode)
	protocolEqual(t, "attempt upstream model", attempt.UpstreamModel, "e2e-model-v1")
	protocolEqual(t, "attempt status", attempt.Status, status)
	if status == "error" && (attempt.Error == nil || *attempt.Error == "") {
		t.Error("failed attempt has no error")
	}
	if status == "ok" && attempt.Error != nil {
		t.Errorf("successful attempt has error %q", *attempt.Error)
	}
}

func protocolAssertCounts(t *testing.T, w *world, userID int64, wantUsage, wantTransactions int) {
	t.Helper()
	var usage, transactions int
	if err := w.pool.QueryRow(context.Background(), `
		SELECT (SELECT count(*) FROM usage_logs WHERE user_id = $1),
			(SELECT count(*) FROM transactions WHERE user_id = $1)`, userID).Scan(&usage, &transactions); err != nil {
		t.Fatalf("count protocol billing rows: %v", err)
	}
	if wantUsage >= 0 {
		protocolEqual(t, "unique usage row count", usage, wantUsage)
	}
	if wantTransactions >= 0 {
		protocolEqual(t, "unique transaction count", transactions, wantTransactions)
	}
}

func protocolAssertNoCharge(t *testing.T, w *world, seed protocolSeed, wantUsage int, neverFrozen bool) {
	t.Helper()
	protocolAssertCounts(t, w, seed.userID, wantUsage, 0)
	protocolMoney(t, "unchanged balance", balanceOf(t, w.pool, seed.userID), 10)
	protocolAssertReleased(t, w, seed, neverFrozen)
	spent, err := billing.NewDailySpendRecorder(w.rdb).Spent(context.Background(), seed.keyID)
	if err != nil {
		t.Fatalf("read rejected request daily spend: %v", err)
	}
	protocolMoney(t, "unchanged daily spend", spent, 0)
}

func protocolAssertReleased(t *testing.T, w *world, seed protocolSeed, neverFrozen bool) {
	t.Helper()
	freezer := billing.NewFreezer(w.rdb)
	userFrozen, err := freezer.Frozen(context.Background(), seed.userID)
	if err != nil {
		t.Fatalf("read final user freeze: %v", err)
	}
	keyFrozen, err := freezer.FrozenForKey(context.Background(), seed.keyID)
	if err != nil {
		t.Fatalf("read final key freeze: %v", err)
	}
	protocolMoney(t, "released user freeze", userFrozen, 0)
	protocolMoney(t, "released API key freeze", keyFrozen, 0)
	if neverFrozen {
		keys, err := w.rdb.Exists(context.Background(), fmt.Sprintf("frozen:%d", seed.userID), fmt.Sprintf("frozen_key:%d", seed.keyID)).Result()
		if err != nil {
			t.Fatalf("check absent freezes: %v", err)
		}
		protocolEqual(t, "request never froze funds", keys, int64(0))
	}
	arrears, err := w.rdb.Exists(context.Background(), fmt.Sprintf("user_arrears:%d", seed.userID)).Result()
	if err != nil {
		t.Fatalf("check arrears flag: %v", err)
	}
	protocolEqual(t, "arrears flag", arrears, int64(0))
}

func protocolAssertCompletion(t *testing.T, client protocolFixture, doc map[string]any) {
	t.Helper()
	protocolEqual(t, "client model", doc["model"], "e2e-model")
	protocolEqual(t, "client response identity", doc["id"], "reply-protocol")
	switch client.wire {
	case protocol.ChatCompletions:
		protocolEqual(t, "Chat completion object", doc["object"], "chat.completion")
		choice := protocolObject(t, protocolArray(t, doc["choices"], 1)[0])
		protocolEqual(t, "Chat choice index", choice["index"], float64(0))
		protocolEqual(t, "Chat tool stop reason", choice["finish_reason"], "tool_calls")
		message := protocolObject(t, choice["message"])
		protocolEqual(t, "Chat assistant role", message["role"], "assistant")
		protocolEqual(t, "Chat assistant text", message["content"], "Checking Tokyo.")
		call := protocolObject(t, protocolArray(t, message["tool_calls"], 1)[0])
		protocolEqual(t, "Chat tool call type", call["type"], "function")
		function := protocolObject(t, call["function"])
		protocolAssertCall(t, call["id"], function["name"], function["arguments"])
		protocolAssertUsageShape(t, protocolObject(t, doc["usage"]), true)
		protocolAbsent(t, doc, "content", "output", "stop_reason", "type")
	case protocol.AnthropicMessages:
		protocolEqual(t, "Messages type", doc["type"], "message")
		protocolEqual(t, "Messages role", doc["role"], "assistant")
		protocolEqual(t, "Messages tool stop reason", doc["stop_reason"], "tool_use")
		content := protocolArray(t, doc["content"], 2)
		text, call := protocolObject(t, content[0]), protocolObject(t, content[1])
		protocolEqual(t, "Messages text type", text["type"], "text")
		protocolEqual(t, "Messages text", text["text"], "Checking Tokyo.")
		protocolEqual(t, "Messages tool type", call["type"], "tool_use")
		protocolEqual(t, "Messages call ID", call["id"], "call_next")
		protocolEqual(t, "Messages function name", call["name"], "get_weather")
		protocolEqual(t, "Messages object arguments", protocolObject(t, call["input"]), map[string]any{"city": "Tokyo", "unit": "celsius"})
		protocolAssertUsageShape(t, protocolObject(t, doc["usage"]), false)
		protocolAbsent(t, doc, "choices", "output", "object")
	case protocol.Responses:
		protocolEqual(t, "Responses object", doc["object"], "response")
		protocolEqual(t, "Responses status", doc["status"], "completed")
		protocolEqual(t, "Responses error", doc["error"], nil)
		protocolEqual(t, "Responses incomplete details", doc["incomplete_details"], nil)
		output := protocolArray(t, doc["output"], 2)
		message, call := protocolObject(t, output[0]), protocolObject(t, output[1])
		protocolEqual(t, "Responses message type", message["type"], "message")
		protocolEqual(t, "Responses message role", message["role"], "assistant")
		protocolEqual(t, "Responses message status", message["status"], "completed")
		text := protocolObject(t, protocolArray(t, message["content"], 1)[0])
		protocolEqual(t, "Responses text type", text["type"], "output_text")
		protocolEqual(t, "Responses text", text["text"], "Checking Tokyo.")
		protocolArray(t, text["annotations"], 0)
		protocolEqual(t, "Responses tool type", call["type"], "function_call")
		protocolEqual(t, "Responses tool status", call["status"], "completed")
		if id, ok := call["id"].(string); !ok || id == "" || id == "call_next" {
			t.Errorf("Responses item ID = %#v, want a separate nonempty item identity", call["id"])
		}
		protocolAssertCall(t, call["call_id"], call["name"], call["arguments"])
		protocolAssertUsageShape(t, protocolObject(t, doc["usage"]), false)
		protocolAbsent(t, doc, "choices", "content", "stop_reason", "type")
	default:
		t.Fatalf("unknown client protocol %q", client.wire)
	}
}

func protocolAssertCall(t *testing.T, id, name, arguments any) {
	t.Helper()
	protocolEqual(t, "response tool call ID", id, "call_next")
	protocolEqual(t, "response function name", name, "get_weather")
	encoded, ok := arguments.(string)
	if !ok {
		t.Fatalf("function arguments = %#v, want a JSON string", arguments)
	}
	protocolEqual(t, "response function arguments", protocolDecode(t, encoded), map[string]any{"city": "Tokyo", "unit": "celsius"})
}

func protocolAssertUsageShape(t *testing.T, usage map[string]any, chat bool) {
	t.Helper()
	input, output := "input_tokens", "output_tokens"
	if chat {
		input, output = "prompt_tokens", "completion_tokens"
	}
	protocolEqual(t, "response input tokens", usage[input], float64(120))
	protocolEqual(t, "response output tokens", usage[output], float64(45))
	if chat {
		protocolEqual(t, "response total tokens", usage["total_tokens"], float64(165))
		protocolAbsent(t, usage, "input_tokens", "output_tokens")
	} else {
		protocolAbsent(t, usage, "prompt_tokens", "completion_tokens")
	}
}

func protocolAbsent(t *testing.T, doc map[string]any, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, exists := doc[name]; exists {
			t.Errorf("foreign protocol field %q in native client response", name)
		}
	}
}

func protocolReadFrames(t *testing.T, raw string) []protocolFrame {
	t.Helper()
	var frames []protocolFrame
	var current protocolFrame
	var data []string
	scanner := bufio.NewScanner(strings.NewReader(raw))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(data) > 0 {
				current.data = strings.Join(data, "\n")
				frames = append(frames, current)
			}
			current, data = protocolFrame{}, nil
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			current.event = value
		case "data":
			data = append(data, value)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read client SSE: %v", err)
	}
	if len(data) != 0 {
		t.Fatal("client SSE ended with an unterminated event")
	}
	if len(frames) == 0 {
		t.Fatal("client received no SSE events")
	}
	return frames
}

func protocolAssertStream(t *testing.T, client protocolFixture, raw string) {
	t.Helper()
	frames := protocolReadFrames(t, raw)
	switch client.wire {
	case protocol.ChatCompletions:
		protocolAssertChatStream(t, frames)
	case protocol.AnthropicMessages:
		protocolAssertMessagesStream(t, frames)
	case protocol.Responses:
		protocolAssertResponsesStream(t, client, frames)
	default:
		t.Fatalf("unknown stream protocol %q", client.wire)
	}
}

func protocolAssertChatStream(t *testing.T, frames []protocolFrame) {
	t.Helper()
	var text, arguments strings.Builder
	var callID, name, finish string
	var usage map[string]any
	for i, frame := range frames {
		protocolEqual(t, "Chat SSE event name", frame.event, "")
		if frame.data == "[DONE]" {
			protocolEqual(t, "Chat terminator is last", i, len(frames)-1)
			continue
		}
		doc := protocolDecode(t, frame.data)
		protocolEqual(t, "Chat chunk object", doc["object"], "chat.completion.chunk")
		protocolEqual(t, "Chat chunk model", doc["model"], "e2e-model")
		protocolAbsent(t, doc, "type", "output", "content", "error")
		if counters, present := doc["usage"].(map[string]any); present {
			usage = counters
		}
		for _, rawChoice := range protocolArray(t, doc["choices"], -1) {
			choice := protocolObject(t, rawChoice)
			protocolEqual(t, "Chat streamed choice index", choice["index"], float64(0))
			if value, _ := choice["finish_reason"].(string); value != "" {
				finish = value
			}
			delta := protocolObject(t, choice["delta"])
			if role, present := delta["role"]; present {
				protocolEqual(t, "Chat streamed role", role, "assistant")
			}
			if part, _ := delta["content"].(string); part != "" {
				text.WriteString(part)
			}
			if calls, present := delta["tool_calls"]; present {
				for _, rawCall := range protocolArray(t, calls, 1) {
					call := protocolObject(t, rawCall)
					protocolEqual(t, "Chat streamed tool index", call["index"], float64(0))
					if id, _ := call["id"].(string); id != "" {
						protocolEqual(t, "Chat streamed tool type", call["type"], "function")
						callID = id
					}
					function := protocolObject(t, call["function"])
					if value, _ := function["name"].(string); value != "" {
						name = value
					}
					if part, _ := function["arguments"].(string); part != "" {
						arguments.WriteString(part)
					}
				}
			}
		}
	}
	protocolEqual(t, "Chat terminator", frames[len(frames)-1].data, "[DONE]")
	protocolEqual(t, "Chat text without snapshot replay", text.String(), "Checking Tokyo.")
	protocolEqual(t, "Chat streamed finish reason", finish, "tool_calls")
	protocolAssertCall(t, callID, name, arguments.String())
	protocolAssertUsageShape(t, usage, true)
}

type protocolClientBlock struct {
	kind, id, callID, name string
	text, arguments        strings.Builder
	closed                 bool
}

func protocolAssertMessagesStream(t *testing.T, frames []protocolFrame) {
	t.Helper()
	blocks := map[float64]*protocolClientBlock{}
	var text, callID, name, arguments, finish string
	var input, output float64
	protocolEqual(t, "Messages start event", frames[0].event, "message_start")
	for i, frame := range frames {
		doc := protocolDecode(t, frame.data)
		protocolEqual(t, "Messages native event type", doc["type"], frame.event)
		protocolAbsent(t, doc, "choices", "output", "error")
		switch frame.event {
		case "message_start":
			protocolEqual(t, "Messages start is first", i, 0)
			message := protocolObject(t, doc["message"])
			protocolEqual(t, "Messages start type", message["type"], "message")
			protocolEqual(t, "Messages start role", message["role"], "assistant")
			protocolEqual(t, "Messages start model", message["model"], "e2e-model")
			counters := protocolObject(t, message["usage"])
			input, _ = counters["input_tokens"].(float64)
		case "content_block_start":
			index := protocolNumber(t, doc["index"])
			if blocks[index] != nil {
				t.Fatalf("duplicate Messages block index %v", index)
			}
			content := protocolObject(t, doc["content_block"])
			block := &protocolClientBlock{}
			block.kind, _ = content["type"].(string)
			if block.kind == "text" {
				part, _ := content["text"].(string)
				block.text.WriteString(part)
			} else {
				protocolEqual(t, "Messages tool block type", block.kind, "tool_use")
				block.callID, _ = content["id"].(string)
				block.name, _ = content["name"].(string)
				protocolEqual(t, "Messages tool starts with object", protocolObject(t, content["input"]), map[string]any{})
			}
			blocks[index] = block
		case "content_block_delta":
			block := protocolActiveBlock(t, blocks, doc["index"])
			delta := protocolObject(t, doc["delta"])
			if block.kind == "text" {
				protocolEqual(t, "Messages text delta type", delta["type"], "text_delta")
				block.text.WriteString(protocolString(t, delta["text"]))
			} else {
				protocolEqual(t, "Messages JSON delta type", delta["type"], "input_json_delta")
				block.arguments.WriteString(protocolString(t, delta["partial_json"]))
			}
		case "content_block_stop":
			protocolActiveBlock(t, blocks, doc["index"]).closed = true
		case "message_delta":
			delta := protocolObject(t, doc["delta"])
			finish, _ = delta["stop_reason"].(string)
			counters := protocolObject(t, doc["usage"])
			if value, present := counters["input_tokens"].(float64); present {
				input = value
			}
			output = protocolNumber(t, counters["output_tokens"])
		case "message_stop":
			protocolEqual(t, "Messages stop is last", i, len(frames)-1)
		default:
			t.Fatalf("unexpected Messages client event %q", frame.event)
		}
	}
	protocolEqual(t, "Messages terminal event", frames[len(frames)-1].event, "message_stop")
	protocolEqual(t, "Messages output blocks", len(blocks), 2)
	for _, block := range blocks {
		protocolEqual(t, "Messages block closed", block.closed, true)
		if block.kind == "text" {
			text += block.text.String()
		} else {
			callID, name, arguments = block.callID, block.name, block.arguments.String()
		}
	}
	protocolEqual(t, "Messages text without snapshot replay", text, "Checking Tokyo.")
	protocolEqual(t, "Messages streamed finish reason", finish, "tool_use")
	protocolAssertCall(t, callID, name, arguments)
	protocolEqual(t, "Messages stream input tokens", input, float64(120))
	protocolEqual(t, "Messages stream output tokens", output, float64(45))
}

func protocolAssertResponsesStream(t *testing.T, client protocolFixture, frames []protocolFrame) {
	t.Helper()
	blocks := map[float64]*protocolClientBlock{}
	var text, callID, name, arguments string
	protocolEqual(t, "Responses start event", frames[0].event, "response.created")
	previousSequence := float64(-1)
	for i, frame := range frames {
		doc := protocolDecode(t, frame.data)
		protocolEqual(t, "Responses native event type", doc["type"], frame.event)
		sequence := protocolNumber(t, doc["sequence_number"])
		if sequence <= previousSequence {
			t.Fatalf("Responses sequence = %v after %v, want increasing", sequence, previousSequence)
		}
		previousSequence = sequence
		protocolAbsent(t, doc, "choices", "error")
		switch frame.event {
		case "response.created", "response.in_progress":
			response := protocolObject(t, doc["response"])
			protocolEqual(t, "Responses starting object", response["object"], "response")
			protocolEqual(t, "Responses starting status", response["status"], "in_progress")
			protocolEqual(t, "Responses starting model", response["model"], "e2e-model")
		case "response.output_item.added":
			index := protocolNumber(t, doc["output_index"])
			if blocks[index] != nil {
				t.Fatalf("duplicate Responses output index %v", index)
			}
			item := protocolObject(t, doc["item"])
			block := &protocolClientBlock{kind: protocolString(t, item["type"]), id: protocolString(t, item["id"])}
			if block.kind == "function_call" {
				block.callID, block.name = protocolString(t, item["call_id"]), protocolString(t, item["name"])
				protocolEqual(t, "Responses initial arguments", item["arguments"], "")
			} else {
				protocolEqual(t, "Responses output message type", block.kind, "message")
				protocolEqual(t, "Responses output message role", item["role"], "assistant")
			}
			blocks[index] = block
		case "response.content_part.added", "response.content_part.done":
			block := protocolActiveBlock(t, blocks, doc["output_index"])
			protocolEqual(t, "Responses text part item ID", doc["item_id"], block.id)
			protocolEqual(t, "Responses text part index", doc["content_index"], float64(0))
			part := protocolObject(t, doc["part"])
			protocolEqual(t, "Responses native text part", part["type"], "output_text")
			if frame.event == "response.content_part.done" {
				protocolEqual(t, "Responses full text part", part["text"], block.text.String())
			}
		case "response.output_text.delta", "response.output_text.done":
			block := protocolActiveBlock(t, blocks, doc["output_index"])
			protocolEqual(t, "Responses text item ID", doc["item_id"], block.id)
			protocolEqual(t, "Responses text content index", doc["content_index"], float64(0))
			if frame.event == "response.output_text.delta" {
				block.text.WriteString(protocolString(t, doc["delta"]))
			} else {
				protocolEqual(t, "Responses full text equals deltas", doc["text"], block.text.String())
			}
		case "response.function_call_arguments.delta", "response.function_call_arguments.done":
			block := protocolActiveBlock(t, blocks, doc["output_index"])
			protocolEqual(t, "Responses function delta identity", doc["item_id"], block.id)
			protocolEqual(t, "Responses function delta target", block.kind, "function_call")
			if frame.event == "response.function_call_arguments.delta" {
				block.arguments.WriteString(protocolString(t, doc["delta"]))
			} else {
				protocolEqual(t, "Responses full arguments equal deltas", doc["arguments"], block.arguments.String())
			}
		case "response.output_item.done":
			block := protocolActiveBlock(t, blocks, doc["output_index"])
			item := protocolObject(t, doc["item"])
			protocolEqual(t, "Responses completed item ID", item["id"], block.id)
			protocolEqual(t, "Responses completed item type", item["type"], block.kind)
			protocolEqual(t, "Responses completed item status", item["status"], "completed")
			if block.kind == "function_call" {
				protocolEqual(t, "Responses completed call ID", item["call_id"], block.callID)
				protocolEqual(t, "Responses completed function", item["name"], block.name)
				protocolEqual(t, "Responses completed arguments", item["arguments"], block.arguments.String())
			}
			block.closed = true
		case "response.completed":
			protocolEqual(t, "Responses completed event is last", i, len(frames)-1)
			protocolAssertCompletion(t, client, protocolObject(t, doc["response"]))
		default:
			t.Fatalf("unexpected Responses client event %q", frame.event)
		}
	}
	protocolEqual(t, "Responses terminal event", frames[len(frames)-1].event, "response.completed")
	protocolEqual(t, "Responses output item count", len(blocks), 2)
	for _, block := range blocks {
		protocolEqual(t, "Responses output item closed", block.closed, true)
		if block.kind == "message" {
			text += block.text.String()
		} else {
			callID, name, arguments = block.callID, block.name, block.arguments.String()
		}
	}
	protocolEqual(t, "Responses text without snapshot replay", text, "Checking Tokyo.")
	protocolAssertCall(t, callID, name, arguments)
}

func protocolActiveBlock(t *testing.T, blocks map[float64]*protocolClientBlock, index any) *protocolClientBlock {
	t.Helper()
	block := blocks[protocolNumber(t, index)]
	if block == nil || block.closed {
		t.Fatalf("SSE delta/stop refers to inactive output index %v", index)
	}
	return block
}

func protocolNumber(t *testing.T, value any) float64 {
	t.Helper()
	number, ok := value.(float64)
	if !ok {
		t.Fatalf("native field = %#v, want JSON number", value)
	}
	return number
}

func protocolString(t *testing.T, value any) string {
	t.Helper()
	text, ok := value.(string)
	if !ok {
		t.Fatalf("native field = %#v, want JSON string", value)
	}
	return text
}

func protocolEqual(t *testing.T, label string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %#v, want %#v", label, got, want)
	}
}

func protocolMoney(t *testing.T, label string, got, want float64) {
	t.Helper()
	if math.IsNaN(got) || math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %.9f, want %.9f", label, got, want)
	}
}

func protocolDecode(t *testing.T, raw string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("decode native protocol JSON: %v; body = %s", err, raw)
	}
	if doc == nil {
		t.Fatal("native protocol JSON is not an object")
	}
	return doc
}

func protocolObject(t *testing.T, value any) map[string]any {
	t.Helper()
	doc, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("native field = %#v, want JSON object", value)
	}
	return doc
}

func protocolArray(t *testing.T, value any, wantLen int) []any {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("native field = %#v, want JSON array", value)
	}
	if wantLen >= 0 {
		protocolEqual(t, "native array length", len(items), wantLen)
	}
	return items
}

func TestProtocolIntegrationMatrix(t *testing.T) {
	for clientIndex, client := range protocolFixtures {
		for upstreamIndex, upstream := range protocolFixtures {
			for _, stream := range []bool{false, true} {
				mode := "buffered"
				if stream {
					mode = "sse"
				}
				t.Run(client.name+"_to_"+upstream.name+"/"+mode, func(t *testing.T) {
					w := newWorld(t)
					observed := make(chan protocolObservedRequest, 1)
					var calls atomic.Int32
					var seed protocolSeed
					vendor := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
						calls.Add(1)
						observed <- protocolObserve(w, seed, req)
						if stream {
							protocolWriteFrames(out, upstream.frames)
							return
						}
						out.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(out, upstream.response)
					}))
					defer vendor.Close()
					// On overridden channels the provider deliberately advertises a
					// different protocol; seeing this endpoint proves effective routing.
					override := (clientIndex+upstreamIndex)%2 == 1
					if stream {
						override = !override
					}
					seed = protocolSeedUpstream(t, w, vendor.URL, upstream.wire, override)
					requestID := "protocol-matrix-" + client.name + "-" + upstream.name + "-" + mode
					rec := protocolCall(w, client, seed.key, protocolRequestBody(client, stream), requestID)
					if rec.Code != http.StatusOK {
						t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
					}
					protocolEqual(t, "upstream call count", calls.Load(), int32(1))
					protocolAssertUpstream(t, protocolTakeRequest(t, observed), upstream, client.wire, seed.key, stream)
					if stream {
						if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
							t.Fatalf("content type = %q, want SSE", rec.Header().Get("Content-Type"))
						}
						protocolAssertStream(t, client, rec.Body.String())
					} else {
						protocolEqual(t, "content type", rec.Header().Get("Content-Type"), "application/json")
						protocolAssertCompletion(t, client, protocolDecode(t, rec.Body.String()))
					}
					usage := protocolAssertSettled(t, w, seed, requestID, stream, "precise", "tool_calls", "ok")
					protocolEqual(t, "prompt tokens", usage.prompt, 120)
					protocolEqual(t, "completion tokens", usage.completion, 45)
					protocolMoney(t, "sale cost", usage.cost, 0.00042)
					protocolMoney(t, "purchase cost", usage.upstreamCost, 0.00021)
					protocolMoney(t, "profit", usage.profit, 0.00021)
				})
			}
		}
	}
}

func TestProtocolMessagesAuthenticationHeaders(t *testing.T) {
	client, upstream := protocolFixtures[1], protocolFixtures[2]
	for _, tc := range []struct {
		name          string
		authorization string
		xAPIKey       string
		status        int
	}{
		{name: "x_api_key_only", xAPIKey: "$key", status: http.StatusOK},
		{name: "bearer_wins_over_invalid_x_api_key", authorization: "Bearer $key", xAPIKey: "sk-invalid-client", status: http.StatusOK},
		{name: "invalid_bearer_wins_over_valid_x_api_key", authorization: "Bearer sk-invalid-client", xAPIKey: "$key", status: http.StatusUnauthorized},
		{name: "other_authorization_scheme_does_not_fall_back", authorization: "Basic invalid-client", xAPIKey: "$key", status: http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			observed := make(chan protocolObservedRequest, 1)
			var calls atomic.Int32
			var seed protocolSeed
			vendor := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				observed <- protocolObserve(w, seed, req)
				out.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(out, upstream.response)
			}))
			defer vendor.Close()
			seed = protocolSeedUpstream(t, w, vendor.URL, upstream.wire, true)
			req := httptest.NewRequest(http.MethodPost, client.path, strings.NewReader(client.request))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Request-Id", "protocol-auth")
			if tc.authorization != "" {
				req.Header.Set("Authorization", strings.ReplaceAll(tc.authorization, "$key", seed.key))
			}
			req.Header.Set("X-Api-Key", strings.ReplaceAll(tc.xAPIKey, "$key", seed.key))
			rec := httptest.NewRecorder()
			w.engine.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, body = %s, want %d", rec.Code, rec.Body.String(), tc.status)
			}
			if tc.status == http.StatusOK {
				protocolEqual(t, "upstream call count", calls.Load(), int32(1))
				protocolAssertUpstream(t, protocolTakeRequest(t, observed), upstream, client.wire, seed.key, false)
				protocolAssertCompletion(t, client, protocolDecode(t, rec.Body.String()))
				protocolAssertSettled(t, w, seed, "protocol-auth", false, "precise", "tool_calls", "ok")
				return
			}
			protocolEqual(t, "upstream call count", calls.Load(), int32(0))
			doc := protocolDecode(t, rec.Body.String())
			protocolEqual(t, "Messages error envelope", doc["type"], "error")
			protocolEqual(t, "Messages authentication error", protocolObject(t, doc["error"])["type"], "authentication_error")
			protocolAssertNoCharge(t, w, seed, 0, true)
		})
	}
}

func TestProtocolResponsesRejectBackgroundWithoutSideEffects(t *testing.T) {
	client := protocolFixtures[2]
	for _, upstream := range protocolFixtures {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("to_%s/stream_%t", upstream.name, stream), func(t *testing.T) {
				w := newWorld(t)
				var calls atomic.Int32
				vendor := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					out.WriteHeader(http.StatusInternalServerError)
				}))
				defer vendor.Close()
				seed := protocolSeedUpstream(t, w, vendor.URL, upstream.wire, false)
				body := fmt.Sprintf(`{"model":"e2e-model","stream":%t,"background":true,"input":"Run this later."}`, stream)
				rec := protocolCall(w, client, seed.key, body, "protocol-background")
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, body = %s, want 400", rec.Code, rec.Body.String())
				}
				protocolObject(t, protocolDecode(t, rec.Body.String())["error"])
				protocolEqual(t, "upstream call count", calls.Load(), int32(0))
				protocolAssertNoCharge(t, w, seed, 0, true)
			})
		}
	}
}

func TestProtocolAllChannelsFailWithoutCharging(t *testing.T) {
	for _, client := range protocolFixtures {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream_%t", client.name, stream), func(t *testing.T) {
				w := newWorld(t)
				observed := make(chan protocolObservedRequest, 2)
				var callsA, callsB atomic.Int32
				var seed protocolSeed
				vendorA := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
					callsA.Add(1)
					observed <- protocolObserve(w, seed, req)
					out.WriteHeader(http.StatusBadGateway)
					_, _ = io.WriteString(out, `{"error":{"message":"fake vendor A failed"}}`)
				}))
				defer vendorA.Close()
				vendorB := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
					callsB.Add(1)
					observed <- protocolObserve(w, seed, req)
					out.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(out, `{"type":"error","error":{"type":"overloaded_error","message":"fake vendor B failed"}}`)
				}))
				defer vendorB.Close()
				seed = protocolSeedUpstream(t, w, vendorA.URL, protocol.ChatCompletions, false)
				backup := protocolSeedUpstream(t, w, vendorB.URL, protocol.AnthropicMessages, true)
				protocolSetPriority(t, w, backup.channelID, 200)
				rec := protocolCall(w, client, seed.key, protocolRequestBody(client, stream), "protocol-all-failed")
				if rec.Code != http.StatusBadGateway {
					t.Fatalf("status = %d, body = %s, want 502", rec.Code, rec.Body.String())
				}
				protocolObject(t, protocolDecode(t, rec.Body.String())["error"])
				protocolEqual(t, "vendor A calls", callsA.Load(), int32(1))
				protocolEqual(t, "vendor B calls", callsB.Load(), int32(1))
				protocolAssertUpstream(t, protocolTakeRequest(t, observed), protocolFixtures[0], client.wire, seed.key, stream)
				protocolAssertUpstream(t, protocolTakeRequest(t, observed), protocolFixtures[1], client.wire, seed.key, stream)
				protocolAssertNoCharge(t, w, seed, 1, false)
				usage := protocolReadUsage(t, w, seed.userID)
				protocolEqual(t, "failed request ID", usage.requestID, "protocol-all-failed")
				protocolEqual(t, "failed usage status", usage.status, "error")
				protocolEqual(t, "failed usage settlement", usage.settlement, "")
				protocolEqual(t, "failed usage stream flag", usage.stream, stream)
				protocolMoney(t, "failed usage cost", usage.cost, 0)
				protocolMoney(t, "failed usage purchase cost", usage.upstreamCost, 0)
				protocolMoney(t, "failed usage profit", usage.profit, 0)
				if usage.errorMsg == "" {
					t.Error("failed usage has no error message")
				}
				protocolEqual(t, "attempt count", len(usage.attempts), 2)
				protocolAssertAttempt(t, usage.attempts[0], seed, 1, "error")
				protocolAssertAttempt(t, usage.attempts[1], backup, 2, "error")
			})
		}
	}
}

func TestProtocolStreamErrorDoesNotFailOverOrComplete(t *testing.T) {
	for i, client := range protocolFixtures {
		upstream := protocolFixtures[(i+1)%len(protocolFixtures)]
		t.Run(client.name+"_from_"+upstream.name, func(t *testing.T) {
			w := newWorld(t)
			observed := make(chan protocolObservedRequest, 1)
			var callsA, callsB atomic.Int32
			var seed protocolSeed
			vendorA := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
				callsA.Add(1)
				observed <- protocolObserve(w, seed, req)
				protocolWriteFrames(out, upstream.frames[:upstream.prefix])
				failure := protocolFrame{data: `{"error":{"type":"server_error","message":"fake vendor stream failed"}}`}
				switch upstream.wire {
				case protocol.AnthropicMessages:
					failure = protocolFrame{event: "error", data: `{"type":"error","error":{"type":"overloaded_error","message":"fake vendor stream failed"}}`}
				case protocol.Responses:
					failure = protocolFrame{event: "response.failed", data: `{"type":"response.failed","response":{"id":"reply-protocol","object":"response","status":"failed","error":{"code":"server_error","message":"fake vendor stream failed"}}}`}
				}
				protocolWriteFrames(out, []protocolFrame{failure})
			}))
			defer vendorA.Close()
			vendorB := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
				callsB.Add(1)
				protocolWriteFrames(out, protocolFixtures[0].frames)
			}))
			defer vendorB.Close()
			seed = protocolSeedUpstream(t, w, vendorA.URL, upstream.wire, true)
			backup := protocolSeedUpstream(t, w, vendorB.URL, protocol.ChatCompletions, false)
			protocolSetPriority(t, w, backup.channelID, 200)
			rec := protocolCall(w, client, seed.key, protocolRequestBody(client, true), "protocol-midstream-error")
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s, want an already-started stream", rec.Code, rec.Body.String())
			}
			protocolEqual(t, "first vendor calls", callsA.Load(), int32(1))
			protocolEqual(t, "backup vendor calls after delivery", callsB.Load(), int32(0))
			protocolAssertUpstream(t, protocolTakeRequest(t, observed), upstream, client.wire, seed.key, true)
			frames := protocolReadFrames(t, rec.Body.String())
			for _, frame := range frames {
				if frame.data == "[DONE]" || frame.event == "message_stop" || frame.event == "response.completed" {
					t.Errorf("failed stream fabricated a success terminator: %+v", frame)
				}
			}
			last := frames[len(frames)-1]
			doc := protocolDecode(t, last.data)
			if client.wire == protocol.ChatCompletions {
				protocolEqual(t, "chat error event", last.event, "")
				protocolEqual(t, "chat stream error", protocolObject(t, doc["error"])["code"], "upstream_error")
			} else {
				protocolEqual(t, "native error event", last.event, "error")
				protocolEqual(t, "native error type", doc["type"], "error")
				if client.wire == protocol.Responses {
					protocolEqual(t, "Responses stream error", doc["code"], "upstream_error")
				} else {
					protocolEqual(t, "Messages stream error", protocolObject(t, doc["error"])["type"], "api_error")
				}
			}
			if !strings.Contains(rec.Body.String(), "Checking ") {
				t.Error("stream error discarded text already delivered to the client")
			}
			usage := protocolAssertSettled(t, w, seed, "protocol-midstream-error", true, "estimated", "upstream_error", "error")
			if usage.prompt <= 0 || usage.completion <= 0 || usage.cost <= 0 {
				t.Errorf("partial output was not settled: %+v", usage)
			}
		})
	}
}

func TestProtocolClientCancellationStillSettles(t *testing.T) {
	w := newWorld(t)
	client, upstream := protocolFixtures[2], protocolFixtures[1]
	observed := make(chan protocolObservedRequest, 1)
	vendorRelease := make(chan struct{})
	var seed protocolSeed
	vendor := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
		observed <- protocolObserve(w, seed, req)
		protocolWriteFrames(out, upstream.frames[:upstream.prefix])
		select {
		case <-req.Context().Done():
		case <-vendorRelease:
		}
	}))
	defer vendor.Close()
	defer close(vendorRelease)
	seed = protocolSeedUpstream(t, w, vendor.URL, upstream.wire, true)
	finished := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
		w.engine.ServeHTTP(out, req)
		close(finished) // The service returns only after the detached settlement.
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+client.path, strings.NewReader(protocolRequestBody(client, true)))
	if err != nil {
		t.Fatalf("build cancelable request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+seed.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-Id", "protocol-client-cancel")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("start cancelable stream: %v", err)
	}
	defer resp.Body.Close()
	protocolEqual(t, "stream status", resp.StatusCode, http.StatusOK)
	scanner := bufio.NewScanner(resp.Body)
	sawText := false
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), "Checking ") {
			sawText = true
			break
		}
	}
	if !sawText {
		t.Fatalf("stream did not deliver text before cancellation: %v", scanner.Err())
	}
	cancel()
	_ = resp.Body.Close()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("gateway did not finish settlement after client cancellation")
	}
	protocolAssertUpstream(t, protocolTakeRequest(t, observed), upstream, client.wire, seed.key, true)
	usage := protocolAssertSettled(t, w, seed, "protocol-client-cancel", true, "estimated", "client_disconnected", "error")
	if usage.prompt <= 0 || usage.completion <= 0 || usage.cost <= 0 {
		t.Errorf("canceled stream lost delivered usage: %+v", usage)
	}
}

func TestProtocolResponsesRejectUnsupportedPreviousResponseID(t *testing.T) {
	client := protocolFixtures[2]
	for _, upstream := range protocolFixtures[:2] {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("to_%s/stream_%t", upstream.name, stream), func(t *testing.T) {
				w := newWorld(t)
				var calls atomic.Int32
				vendor := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					out.WriteHeader(http.StatusInternalServerError)
				}))
				defer vendor.Close()
				seed := protocolSeedUpstream(t, w, vendor.URL, upstream.wire, true)
				body := fmt.Sprintf(`{"model":"e2e-model","stream":%t,"previous_response_id":"resp_previous","input":"Continue the earlier result."}`, stream)
				rec := protocolCall(w, client, seed.key, body, "protocol-unsupported")
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, body = %s, want 400", rec.Code, rec.Body.String())
				}
				protocolEqual(t, "upstream call count", calls.Load(), int32(0))
				errDoc := protocolObject(t, protocolDecode(t, rec.Body.String())["error"])
				protocolEqual(t, "unsupported feature error", errDoc["code"], "unsupported_protocol_feature")
				protocolAssertNoCharge(t, w, seed, 0, true)
			})
		}
	}
}
