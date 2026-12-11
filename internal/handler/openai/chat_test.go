package openai_test

// End-to-end /v1 tests: the production router, the real gateway pipeline, the
// real billing and repositories — only PostgreSQL (testdb), Redis (miniredis)
// and the vendor (httptest) are fakes. Proves design 3.4's core promise:
// 真实调用可扣费、余额不为负、冻结释放、流水对账。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"ai-api-hub/internal/billing"
	"ai-api-hub/internal/crypto"
	"ai-api-hub/internal/gateway"
	// Register the production adapter in this test binary, exactly as
	// cmd/server does.
	openai "ai-api-hub/internal/handler/openai"
	_ "ai-api-hub/internal/provider/openaicompat"
	"ai-api-hub/internal/repo"
	"ai-api-hub/internal/router"
	"ai-api-hub/internal/testdb"
)

// world is one test's wired stack.
type world struct {
	pool   *pgxpool.Pool
	mr     *miniredis.Miniredis
	rdb    *redis.Client
	engine *gin.Engine
	// v1 is the gateway pipeline itself, exposed so tests can attach optional
	// pieces (e.g. the alert webhook pusher) before the first request.
	v1 *gateway.Service
}

// encryptKey mirrors the ENCRYPT_KEY a deployment would carry (base64 form).
var encryptKey = func() []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = byte(0xA0 + i)
	}
	return k
}()

func newWorld(t *testing.T) *world {
	t.Helper()
	gin.SetMode(gin.TestMode)
	pool := testdb.Pool(t, "openai_test")
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	arrears := billing.NewRedisArrearsStore(rdb)
	breaker := gateway.NewBreaker(rdb)
	rules := billing.NewRuleCache(rdb, billing.RepoRuleSource{Rules: repo.NewPriceRuleRepository(pool)})
	freezer := billing.NewFreezer(rdb)
	settler := billing.NewSettler(pool, freezer, arrears)
	v1 := gateway.NewService(
		gateway.NewKeyAuthn(repo.NewAPIKeyRepository(pool), rdb, arrears),
		gateway.NewLimiter(rdb),
		gateway.NewRouteSelector(repo.NewModelRouteRepository(pool)),
		gateway.NewPicker(breaker, gateway.NewChannelThrottle(rdb)),
		gateway.NewForwarder(gateway.NewProxy(), func(sealed string) (string, error) {
			return crypto.Open(encryptKey, sealed)
		}),
		rules, freezer, settler,
		repo.NewAlertRepository(pool),
	)
	engine := router.New(router.Deps{
		V1:       v1,
		V1Authn:  gateway.NewKeyAuthn(repo.NewAPIKeyRepository(pool), rdb, arrears),
		V1Models: modelsDeps(pool, rules),
	})
	return &world{pool: pool, mr: mr, rdb: rdb, engine: engine, v1: v1}
}

// seedUpstream creates provider+channel+model+mapping pointing at the fake
// vendor, and an active user with a plaintext key. Returns (userID, plaintextKey).
func (w *world) seedUpstream(t *testing.T, balance float64, vendorURL string) (int64, string) {
	t.Helper()
	ctx := context.Background()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)

	plaintext := "sk-e2e-" + suffix
	sum := sha256.Sum256([]byte(plaintext))
	hash := hex.EncodeToString(sum[:])

	var userID int64
	if err := w.pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, status, balance, signup_source)
		VALUES ($1, 'argon2id-placeholder', 'user', 'active', $2, 'seed')
		RETURNING id`, "e2e-"+suffix, balance).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	sealed, err := crypto.Seal(encryptKey, "sk-vendor-key")
	if err != nil {
		t.Fatalf("seal vendor key: %v", err)
	}
	var providerID, channelID int64
	if err := w.pool.QueryRow(ctx, `
		INSERT INTO providers (code, name, adapter) VALUES ($1, $2, 'openaicompat') RETURNING id`,
		"prov-"+suffix, "E2E Vendor").Scan(&providerID); err != nil {
		t.Fatalf("seed provider: %v", err)
	}
	if err := w.pool.QueryRow(ctx, `
		INSERT INTO channels (name, provider_id, base_url, api_key_encrypted, timeout_ms)
		VALUES ($1, $2, $3, $4, 5000) RETURNING id`,
		"ch-"+suffix, providerID, vendorURL, sealed).Scan(&channelID); err != nil {
		t.Fatalf("seed channel: %v", err)
	}
	// ON CONFLICT: several seeds in one test share the fixed model name.
	if _, err := w.pool.Exec(ctx, `
		INSERT INTO model_prices (model_name, input_sale, output_sale) VALUES ($1, 2, 4)
		ON CONFLICT (model_name) DO NOTHING`,
		"e2e-model"); err != nil {
		t.Fatalf("seed model: %v", err)
	}
	if _, err := w.pool.Exec(ctx, `
		INSERT INTO channel_models (channel_id, platform_model, upstream_model, input_cost, output_cost)
		VALUES ($1, 'e2e-model', 'e2e-model-v1', 1, 2)`, channelID); err != nil {
		t.Fatalf("seed mapping: %v", err)
	}

	var keyID int64
	if err := w.pool.QueryRow(ctx, `
		INSERT INTO api_keys (user_id, key_prefix, key_hash)
		VALUES ($1, 'sk-e2e', $2) RETURNING id`, userID, hash).Scan(&keyID); err != nil {
		t.Fatalf("seed api key: %v", err)
	}
	_ = keyID
	return userID, plaintext
}

func (w *world) chat(t *testing.T, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	w.engine.ServeHTTP(rec, req)
	return rec
}

func balanceOf(t *testing.T, pool *pgxpool.Pool, userID int64) float64 {
	t.Helper()
	var b float64
	if err := pool.QueryRow(context.Background(),
		`SELECT balance FROM users WHERE id = $1`, userID).Scan(&b); err != nil {
		t.Fatalf("read balance: %v", err)
	}
	return b
}

func TestChatCompletionNonStreamDeductsExactly(t *testing.T) {
	w := newWorld(t)
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"1","object":"chat.completion","choices":[{"message":{"content":"你好"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":45}}`))
	}))
	defer vendor.Close()

	userID, key := w.seedUpstream(t, 10.0, vendor.URL)

	rec := w.chat(t, key, `{"model":"e2e-model","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	// The upstream body passes through verbatim (域一不改写结构).
	if !strings.Contains(rec.Body.String(), `"prompt_tokens":120`) {
		t.Errorf("body = %s, want the vendor completion untouched", rec.Body.String())
	}

	// cost = 120×2/1e6 + 45×4/1e6 = 0.00042 (design 3.4 step 3).
	if got := balanceOf(t, w.pool, userID); got != 10-0.00042 {
		t.Errorf("balance = %v, want %v", got, 10-0.00042)
	}

	// The ledger row reconciles with the deduct.
	var amount float64
	var typ string
	if err := w.pool.QueryRow(context.Background(),
		`SELECT amount, type FROM transactions WHERE user_id = $1`, userID).Scan(&amount, &typ); err != nil {
		t.Fatalf("read transaction: %v", err)
	}
	if amount != -0.00042 || typ != "consume" {
		t.Errorf("ledger = %v/%s, want -0.00042/consume", amount, typ)
	}

	// The usage row records the precise path.
	var status, settlement, source string
	var cost float64
	if err := w.pool.QueryRow(context.Background(), `
		SELECT status, settlement, usage_source, cost FROM usage_logs WHERE user_id = $1`,
		userID).Scan(&status, &settlement, &source, &cost); err != nil {
		t.Fatalf("read usage log: %v", err)
	}
	if status != "ok" || settlement != "settled" || source != "precise" || cost != 0.00042 {
		t.Errorf("usage row = %s/%s/%s/%v, want ok/settled/precise/0.00042", status, settlement, source, cost)
	}

	// The freeze was released after the commit (design 3.4 step 5).
	frozen, _ := gatewayFreezerValue(t, w, userID)
	if frozen != 0 {
		t.Errorf("frozen = %v, want 0 after settlement", frozen)
	}
}

func TestChatCompletionStreamSettles(t *testing.T) {
	w := newWorld(t)
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, chunk := range []string{
			`{"choices":[{"delta":{"content":"早"}}]}`,
			`{"choices":[{"delta":{"content":"安"}}],"usage":{"prompt_tokens":50,"completion_tokens":2}}`,
			`[DONE]`,
		} {
			_, _ = w.Write([]byte("data: " + chunk + "\n\n"))
			flusher.Flush()
		}
	}))
	defer vendor.Close()

	userID, key := w.seedUpstream(t, 5.0, vendor.URL)

	rec := w.chat(t, key, `{"model":"e2e-model","stream":true,"messages":[{"role":"user","content":"早"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"content":"早"`) || !strings.Contains(rec.Body.String(), "[DONE]") {
		t.Errorf("streamed body = %s, want forwarded chunks + [DONE]", rec.Body.String())
	}

	// cost = 50×2/1e6 + 2×4/1e6 = 0.000108.
	if got := balanceOf(t, w.pool, userID); got != 5-0.000108 {
		t.Errorf("balance = %v, want %v", got, 5-0.000108)
	}
}

func TestChatCompletionRejectsBadKeyAndUnknownModel(t *testing.T) {
	w := newWorld(t)
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer vendor.Close()
	w.seedUpstream(t, 1.0, vendor.URL)

	rec := w.chat(t, "sk-wrong", `{"model":"e2e-model","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	assertOpenAIError(t, rec, "authentication_error", "invalid_api_key")

	// An existing key asking for an unlisted model → 404 model_not_found.
	_, key := w.seedUpstream(t, 1.0, vendor.URL)
	rec = w.chat(t, key, `{"model":"no-such","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	assertOpenAIError(t, rec, "not_found_error", "model_not_found")
}

func TestChatCompletionRateLimitedCarriesRetryAfter(t *testing.T) {
	w := newWorld(t)
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer vendor.Close()
	userID, key := w.seedUpstream(t, 1.0, vendor.URL)

	// Burn the whole default minute budget in Redis directly.
	minute := time.Now().Unix() / 60
	bucket := "ratelimit:key:" + strconv.FormatInt(firstKeyID(t, w, userID), 10) + ":" + strconv.FormatInt(minute, 10)
	if err := w.rdb.Set(context.Background(), bucket, 60, time.Minute).Err(); err != nil {
		t.Fatalf("preset rate bucket: %v", err)
	}

	rec := w.chat(t, key, `{"model":"e2e-model","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	assertOpenAIError(t, rec, "rate_limit_error", "rate_limit_exceeded")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After (design 5.0)")
	}
}

func TestChatCompletionPrecheckBlocksBeforeUpstream(t *testing.T) {
	w := newWorld(t)
	called := false
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
	}))
	defer vendor.Close()

	// Balance far below any estimate → 402 before the vendor is touched.
	// (0.000001 is exactly representable in the numeric(18,6) column.)
	userID, key := w.seedUpstream(t, 0.000001, vendor.URL)

	rec := w.chat(t, key, `{"model":"e2e-model","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d body = %s, want 402", rec.Code, rec.Body.String())
	}
	assertOpenAIError(t, rec, "insufficient_quota", "insufficient_quota")
	if called {
		t.Error("upstream called despite a failed precheck (design 3.1 point 2)")
	}
	if got := balanceOf(t, w.pool, userID); got != 0.000001 {
		t.Errorf("balance = %v, want untouched 0.000001", got)
	}
}

// --- helpers ---------------------------------------------------------------

func assertOpenAIError(t *testing.T, rec *httptest.ResponseRecorder, wantType, wantCode string) {
	t.Helper()
	var body struct {
		Error struct {
			Type string          `json:"type"`
			Code json.RawMessage `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not an OpenAI error: %v (%s)", err, rec.Body.String())
	}
	if body.Error.Type != wantType {
		t.Errorf("type = %q, want %q", body.Error.Type, wantType)
	}
	if string(body.Error.Code) != strconv.Quote(wantCode) {
		t.Errorf("code = %s, want %q", body.Error.Code, wantCode)
	}
}

func firstKeyID(t *testing.T, w *world, userID int64) int64 {
	t.Helper()
	var id int64
	if err := w.pool.QueryRow(context.Background(),
		`SELECT id FROM api_keys WHERE user_id = $1 LIMIT 1`, userID).Scan(&id); err != nil {
		t.Fatalf("read key id: %v", err)
	}
	return id
}

func gatewayFreezerValue(t *testing.T, w *world, userID int64) (float64, error) {
	t.Helper()
	return billingFrozen(t, w.rdb, userID)
}

func billingFrozen(t *testing.T, rdb *redis.Client, uid int64) (float64, error) {
	t.Helper()
	v, err := rdb.Get(context.Background(), "frozen:"+strconv.FormatInt(uid, 10)).Float64()
	if err != nil && err.Error() != "redis: nil" {
		return 0, err
	}
	return v, nil
}

// modelsDeps builds the /v1/models read dependencies.
func modelsDeps(pool *pgxpool.Pool, rules *billing.RuleCache) openai.ModelsDeps {
	return openai.ModelsDeps{Prices: repo.NewModelPriceRepository(pool), Rules: rules}
}
