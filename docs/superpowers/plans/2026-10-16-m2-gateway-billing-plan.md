# M2 Gateway and Billing Core Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Build the M2 core (design §9 milestone table): the OpenAI-compatible `/v1/chat/completions` gateway (streaming + non-streaming) with per-key auth/rate limiting, channel routing with circuit breaker and cross-provider failover, and the billing engine (freeze → settle → atomic deduct → ledger) that makes real calls deduct balance without ever going negative.

**Architecture:** A new `internal/gateway` package orchestrates the request chain: sk-key authn (Redis-cached) → limits → price estimate + Redis freeze → channel selection (breaker + weighted random + failover) → provider adapter forwarding (SSE passthrough or buffered) → usage capture → settlement in one DB transaction (`usage_logs` + `transactions` + atomic balance deduct). Vendors differ only inside `internal/provider` adapters (`openaicompat` covers most Chinese providers). Admin UI/CRUD, orders, stats pages and the alerts scheduler stay in M3 — M2 writes the states (`settlement=failed`, alerts rows, breaker counters) that M3 will operate on.

**Tech Stack:** Go 1.22, Gin, pgx/v5, Redis 7 + go-redis/v9, AES-256-GCM (stdlib), `httptest.Server` fake upstreams for tests, `alicebob/miniredis/v2` as the Redis test double.

## Global Constraints

- All money math rounds to 6 decimals (`round(x, 6)`), matching `numeric(18,6)`; unit is 元/百万tokens everywhere (design 5.6).
- Every balance mutation happens in the same PostgreSQL transaction as its `transactions` row (design 4.8); no bare `UPDATE users SET balance`.
- Atomic deduct is `UPDATE users SET balance = balance - $cost WHERE id = $uid AND balance >= $cost`; 0 rows → settlement-failed path, never a negative balance.
- Freeze order is fixed: release the full frozen estimate **only after** the deduct transaction commits; on every failure branch the freeze is also released (design 3.4 step 5).
- `usage_logs` records every call — success, upstream error, all-channels-failed, settlement-failed — differing only in `status`/`settlement`/`cost` (design 4.9); no log-only paths.
- The plaintext channel API key exists only decrypted in memory at request time; storage is AES-256-GCM ciphertext under `ENCRYPT_KEY` (design 6).
- `/v1/*` errors use the OpenAI envelope `{"error":{"message","type","param","code"}}` built only through a shared `httpx` helper; `/api/*` keeps the `{code,message,data}` envelope (design 5.0).
- A streaming response already forwarded to the client must never be retried against another channel; errors before first byte may fail over (design 3.1/3.2).
- Timeouts: upstream connect 10s, per-channel `timeout_ms`, streaming overall default 300s; every outbound call carries `context.WithTimeout` (design 3.1 point 5).
- Redis keys (exact): `key:{sha256}` (key auth cache, TTL 60s), `frozen:{uid}` + `frozen_key:{key_id}` (INCRBY + PEXPIRE 10min on every INCRBY), `keyday:{key_id}:{yyyymmdd}` (TTL 48h), `price_rules` cache (TTL 30s + DEL on write), `user_arrears:{uid}` (no TTL), breaker counters under `breaker:{channel_id}:*` (design 3.1/3.4/5.4).
- Token estimation fallback: CJK chars count 1 token each, other text 4 chars/token, images 500 tokens each into prompt; `usage_source=estimated` marks such rows (design 3.1 point 6).
- M2 does NOT implement: `/v1/embeddings` (M3), admin UI (Vue), orders, stats aggregates, settlement collect/waive endpoints, alert scheduler/webhook (M3) — but M2 does write `settlement=failed`, `user_arrears:{uid}`, breaker counters, and alerts rows that M3 consumes. (Scope decision 2026-10-16: minimal admin CRUD APIs for providers/channels/models/prices ARE in M2, UI-free, so channels are configurable without SQL.)
- Every admin mutation (provider/channel/model/price/rule changes) writes an `audit_logs` row (`资源.动作` naming, detail jsonb) in the same request — design 4.10; the audit query API stays M3.
- Concurrency safety is proven, not assumed: concurrent-spend tests must show balance never below 0 and frozen accounting never leaks.

---

### Task 1: Migration 0002 — providers, channels, channel_models, model_prices, price_rules, usage_logs, alerts

**Files:**
- Create: `migrations/0002_gateway_billing.sql`
- Test: `internal/repo/repo_test.go` (extend: assert 0002 tables exist)

**Interfaces:**
- Produces: tables matching design 4.4–4.6, 4.9, 4.11–4.13 exactly (columns, CHECKs, indexes as specified there) plus `audit_logs` of 4.10 (`id, admin_id, action, target_type, target_id, detail jsonb, ip inet, created_at`; indexes `(created_at)`, `(admin_id, created_at)`). `transactions.usage_log_id` gains its FK in this migration (design 4.9); the `order_id` FK waits for the M3 orders table, matching the comment in 0001.
- `usage_logs` CHECKs: `status IN ('ok','error')`, `usage_source IN ('precise','estimated')`, `settlement IN ('settled','failed','collected','waived') OR NULL`, `cost >= 0`, `upstream_cost >= 0`.
- `channels.status` CHECK `IN ('enabled','disabled','auto_disabled')`; `providers.status` CHECK `IN ('active','paused')`; `model_prices.status` CHECK `IN ('on','off')`; `price_rules.sale_multiplier >= 1`, `cost_multiplier >= 1`.

- [ ] Write the migration DDL verbatim from design 4.4, 4.5, 4.6, 4.9, 4.11, 4.12, 4.13 — every column, CHECK, UNIQUE, and the index set of 4.9 (`created_at`, `request_id`, `(user_id, created_at)`, `(model, created_at)`, `(api_key_id, created_at)`, `(channel_id, created_at)`, `(provider_id, created_at)`) plus `(model_name)` on price_rules and `platform_model` on channel_models.
- [ ] Add `ALTER TABLE transactions ADD CONSTRAINT transactions_usage_log_id_fkey FOREIGN KEY (usage_log_id) REFERENCES usage_logs (id)` (the `order_id` FK waits for the M3 orders table, per the comment in 0001).
- [ ] Run `TEST_DATABASE_URL=... go test ./internal/repo/...` with a test that selects from each new table (expect pass after migration runs via `RunMigrations` harness already in repo_test.go).
- [ ] Run the migration twice via the existing double-run test; verify no-op second run.
- [ ] Commit: `feat: add m2 gateway and billing schema`.

### Task 2: AES-256-GCM channel-key crypto (`internal/crypto`)

**Files:**
- Create: `internal/crypto/aesgcm.go`
- Test: `internal/crypto/aesgcm_test.go`

**Interfaces:**
- `crypto.Seal(key []byte, plaintext string) (string, error)` → base64(nonce‖ciphertext‖tag), AES-256-GCM; key must be 32 bytes.
- `crypto.Open(key []byte, sealed string) (string, error)` → plaintext; tampered ciphertext or wrong key errors (never panics, never returns partial plaintext).
- Decoding from the `ENCRYPT_KEY` env: `crypto.KeyFromString(s string) ([]byte, error)` accepts raw 32-byte or base64 input.

- [ ] Write failing tests: roundtrip equality; flipped ciphertext bit → error; wrong key → error; short key → error; Seal output differs for identical plaintext (random nonce).
- [ ] Implement with `crypto/aes`, `crypto/cipher`.NewGCM, `crypto/rand` nonce (12 bytes), constant-time comparisons not needed (GCM authenticates).
- [ ] `go test ./internal/crypto/...` passes.
- [ ] Commit: `feat: add aes-256-gcm channel key crypto`.

### Task 3: Provider/channel/model routing repositories

**Files:**
- Create: `internal/repo/provider.go`, `internal/repo/channel.go`, `internal/repo/modelroute.go`
- Test: `internal/repo/channel_test.go`, `internal/repo/modelroute_test.go` (integration, skip without `TEST_DATABASE_URL`/`DATABASE_URL`)

**Interfaces:**
- `repo.ProviderRepository`: `Create/GetByID/List/UpdateStatus` per design 4.12.
- `repo.ChannelRepository`: `Create(ctx, in CreateChannelInput)` (stores `api_key_encrypted` = `crypto.Seal` output — repo takes ciphertext, never plaintext), `GetByID`, `ListByProvider`, `UpdateStatus` (enabled/disabled/auto_disabled).
- `repo.ModelRouteRepository.Route(ctx, model string) (RoutePlan, error)`:
  - `RoutePlan{ModelPrice{ModelName, InputSale, OutputSale, Status}, Candidates []ChannelCandidate}`; `ErrModelNotFound`/`ErrModelOffSale` sentinels → 404 `model_not_found`.
  - SQL joins `model_prices → channel_models → channels → providers` with filters: `model_prices.status='on'`, `channel_models.enabled=true`, `channels.status='enabled'`, `providers.status='active'`; `ORDER BY priority ASC`; candidates carry `ChannelID, ProviderID, ProviderCode, BaseURL, APIKeyEncrypted, UpstreamModel, InputCost, OutputCost, Weight, Priority, TimeoutMs, RateLimitRPM, ExtraHeaders`.
- Seed helper for tests inserting provider+2 channels+model+mapping (each on-sale model must have ≥2 channels — design 3.2).

- [ ] Write failing integration tests: Route returns candidates in priority order with all filters applied (pausing a provider, auto_disabling a channel, disabling a mapping removes the candidate); off-sale model → `ErrModelOffSale`; unknown model → `ErrModelNotFound`.
- [ ] Implement the three repos with parameterized pgx SQL.
- [ ] Run `go test ./internal/repo/...` against the Compose PostgreSQL (`TEST_DATABASE_URL`); verify pass.
- [ ] Commit: `feat: add provider channel and model route repositories`.

### Task 4: Pricing lookup and time-window multiplier (`internal/billing/price.go`)

**Files:**
- Create: `internal/billing/price.go`
- Test: `internal/billing/price_test.go`

**Interfaces:**
- `billing.PriceSource` interface: `SalesPrice(ctx, model) (SalesPrice, error)`, `ActiveRules(ctx) ([]PriceRule, error)` (DB-backed impl lands with Task 3's repos; Redis cache wraps it).
- `billing.Multiplier(now time.Time, rules []PriceRule) (m float64, rule *PriceRule)` — per design 4.11: daily window `start_time–end_time` possibly crossing midnight (23:00–02:00), optional `weekdays` (1=Mon…7=Sun), optional `effective_from/to` date range, `status='on'`; no overlap guarantee assumed at read time (first match wins deterministically by id).
- `billing.CostOf(promptTokens, completionTokens int64, p SalesPrice, inputCost, outputCost float64, saleMult, costMult float64) Settlement` where `Settlement{Cost, UpstreamCost, Profit}` — exact formulas (design 3.4):
  - chat: `cost = round((prompt×input_sale + completion×output_sale) × m / 1e6, 6)`
  - `upstream_cost = round((prompt×input_cost + completion×output_cost) × cm / 1e6, 6)`; `profit = round(cost − upstream_cost, 6)`
- Redis cache for `ActiveRules` under key `price_rules`, TTL 30s, `billing.RuleCache.Invalidate()` for the M3 admin path.

- [ ] Write table-driven tests: no rules → m=1; inside/outside window; midnight-crossing window at 23:59 and 00:00; weekday filter (request Tue, rule weekdays=[1]); date range in/out; two overlapping rules → lowest id wins; cost/rounding formulas with 6-decimal expectations (e.g. prompt=1500, input_sale=2 → 0.003).
- [ ] Implement pure functions (no I/O) + the Redis-cached rule reader (go-redis `Get/Set`, JSON body, DB fallback on miss).
- [ ] `go test ./internal/billing/...` passes.
- [ ] Commit: `feat: add billing price lookup and multiplier`.

### Task 5: Freeze manager and spending guards (`internal/billing/freeze.go`)

**Files:**
- Create: `internal/billing/freeze.go`, `internal/billing/estimate.go`
- Modify: `go.mod` (add `github.com/alicebob/miniredis/v2` test dep)
- Test: `internal/billing/freeze_test.go`, `internal/billing/estimate_test.go`

**Interfaces:**
- `billing.Estimator.EstimateChat(promptChars, images int64, maxTokens int64, p SalesPrice, m float64) float64` — design 3.1: `max(est(prompt), 1024) × input_sale/1e6 + (max_tokens or 4096) × output_sale/1e6`, whole result × m (multiply by the multiplier, never round yet); estimation rule: CJK 1 token/char, others 4 chars/token, images 500 tokens each.
- `billing.Freezer` (Redis): `Freeze(ctx, uid, keyID int64, amount float64) error` — `INCRBY frozen:{uid}` + `INCRBY frozen_key:{key_id}` then `PEXPIRE` both to 10min (refresh on every INCRBY — design 3.1 note about long streams); `Release(ctx, uid, keyID int64, amount float64) error` (DECRBY both, floor at 0); `BalanceFrozen(ctx, uid int64) (float64, error)`.
- `billing.Precheck(ctx, uid, keyID, balance, estimate) error` — passes iff `balance − frozen_uid ≥ estimate` AND `keyday_spent + frozen_key ≥ … ` no: passes iff `keyday:{key_id}:{yyyymmdd} + frozen_key + estimate ≤ daily_spend_limit` when the limit is set; failures map to 40200 (insufficient balance) or 42900 with `Retry-After` (daily quota, `key_quota_exceeded` in OpenAI domain).
- `billing.DailySpendRecorder.Add(ctx, keyID int64, cost float64) error` — `INCRBYFLOAT keyday:{key_id}:{yyyymmdd}`, TTL 48h.

- [ ] Write miniredis tests: freeze/release symmetry under N concurrent goroutines (frozen returns to exactly 0); TTL refreshed on re-freeze; precheck blocks when `balance − frozen < estimate` even with healthy balance; daily-limit boundary (at limit → 42900); release floors at 0 (no negative frozen).
- [ ] Implement with Lua or TxPipeline keeping INCRBY+PEXPIRE atomic per key.
- [ ] `go test -race`-compatible (no shared maps; miniredis is safe).
- [ ] Commit: `feat: add billing freeze and spending guards`.

### Task 6: Settlement engine (`internal/billing/settle.go`)

**Files:**
- Create: `internal/billing/settle.go`
- Create: `internal/repo/usagelog.go`, `internal/repo/ledger.go`
- Test: `internal/billing/settle_test.go` (integration for DB paths + unit for orchestration with fakes)

**Interfaces:**
- `repo.UsageLogRepository.InsertTx(ctx, tx pgx.Tx, log UsageLog) (id int64, err error)` — full column set of design 4.9 including `attempts`/`price_snapshot` JSONB.
- `repo.LedgerRepository.InsertConsumeTx(ctx, tx, userID, usageLogID int64, amount float64, balanceAfter float64, remark string) error`.
- `billing.Settler.SettleChat(ctx, req SettleInput) SettleResult` where `SettleInput{UserID, KeyID, RequestID, Model, UpstreamModel, ChannelID, ProviderID, Attempts, Stream, PromptTokens, CompletionTokens, UsageSource, SalesPrice, Costs, Multipliers, RuleLabel, Latency, FinishReason, ClientIP}`:
  - Success: one tx = atomic deduct (`WHERE balance >= cost`) + `usage_logs(status=ok, settlement='settled')` + `transactions(type=consume, amount=−cost, balance_after)`; commit → `Freezer.Release` full estimate. Deduct 0 rows → settlement-failed branch.
  - Settlement-failed (streaming already delivered): tx = `usage_logs(settlement='failed', balance_at_settlement, cost>0)` only, no transactions row; then `SET user_arrears:{uid} 1` (no TTL); returns `Failed`.
  - Error path (all channels failed): `usage_logs(status='error', cost=0, channel_id NULL, settlement NULL, upstream_cost = actual attempted-channel costs, attempts recorded)`; no transactions; freeze released by caller.
- Caller contract documented in the package doc: release happens strictly after commit (design 3.4 step 5).

- [ ] Write integration tests: settle deducts balance exactly and writes matching transactions row (`balance_after` reconciles: `balance = Σ amount`); concurrent settles on a balance-1.0 user — exactly one succeeds, balance never negative; settlement-failed writes no transactions and leaves balance unchanged; error path writes usage_logs with attempts JSON.
- [ ] Implement `repo` insert helpers + `Settler` orchestration; keep the transaction inside `Settler` using `pgxpool.Begin`.
- [ ] Run against Compose PostgreSQL; verify.
- [ ] Commit: `feat: add settlement engine with atomic deduct`.

### Task 7: sk-key authentication chain (`internal/gateway/authn.go`)

**Files:**
- Create: `internal/gateway/authn.go`
- Modify: `internal/service/apikey/service.go` (cache invalidation hook), `internal/repo/apikey.go` (lookup-with-user join)
- Test: `internal/gateway/authn_test.go`

**Interfaces:**
- `gateway.KeyAuthn.Authenticate(ctx, plaintextKey, clientIP, model string) (AuthedKey, error)`:
  - SHA-256 lookup → Redis `key:{sha256}` cache (TTL 60s, JSON of `AuthedKey`) → miss → DB join `api_keys×users`.
  - Check chain (design 3.1/3.5/5.4/3.4): key `status='enabled'` → 401 `invalid_api_key`; `expires_at` past → 401 `expired_api_key`; user missing/not active → 401; `user_arrears:{uid}` set → 402 message「账户存在欠费记录，请联系管理员处理」; IP not in `ip_whitelist` → 403; model not in `allowed_models` → 403 `model_not_allowed`.
  - `AuthedKey{KeyID, UserID, UserStatus, Balance, RateLimitRPM *int, ConcurrencyLimit *int, DailySpendLimit *float64, AllowedModels []string, IPWhitelist []string}`.
- Cache invalidation: `service/apikey.Service` gains optional `CacheInvalidator interface{ Invalidate(ctx, keyHash string) error }` called on Issue/Update/Revoke (hash computed from the plaintext/prefix at hand — Issue and Revoke know the hash; Update re-derives from the stored row).

- [ ] Write tests (miniredis + fake repo): cache hit avoids repo call; revoked key rejected on next request after invalidation; each check-chain failure maps to its exact apperr code; expired key → `expired_api_key`; whitelist hits and misses; arrears flag blocks before balance check.
- [ ] Implement; wire invalidator into `service/apikey` with nil-safety (M1 tests keep passing).
- [ ] `go test ./internal/gateway/... ./internal/service/apikey/...` passes.
- [ ] Commit: `feat: add gateway key authentication chain`.

### Task 8: Rate and concurrency limiting (`internal/gateway/limiter.go`)

**Files:**
- Create: `internal/gateway/limiter.go`
- Test: `internal/gateway/limiter_test.go` (miniredis)

**Interfaces:**
- `gateway.Limiter.AllowKey(ctx, key AuthedKey) (ok bool, retryAfter int, err error)` — fixed-window RPM counter `ratelimit:key:{key_id}:{unix_minute}` (INCR + EXPIRE 61s, first-write TTL), default 60/min, per-key override `RateLimitRPM`; over → 429 `rate_limit_exceeded` + `Retry-After`.
- `gateway.Limiter.AcquireConcurrency(ctx, key AuthedKey) (release func(), ok bool, err error)` — `INCR conc:{key_id}` with TTL 120s cap-check against `ConcurrencyLimit` (default 5); over → 429 `rate_limit_exceeded`; `release()` DECRs (idempotent, floors at 0).
- `gateway.ChannelThrottle.AllowChannel(ctx, channelID int64, rpm *int) bool` — channel RPM bucket; over-limit returns false (router skips to next channel, NOT a failure, breaker not fed — design 5.4).

- [ ] Write miniredis tests: under/over RPM; window rollover; concurrency acquire/release symmetric under goroutines; channel throttle returns false without counting a failure.
- [ ] Implement.
- [ ] Commit: `feat: add key rate concurrency and channel throttles`.

### Task 9: Provider adapter layer (`internal/provider`)

**Files:**
- Create: `internal/provider/provider.go`, `internal/provider/openaicompat/openaicompat.go`
- Test: `internal/provider/openaicompat/openaicompat_test.go`

**Interfaces:**
- Per design 3.3:
  ```go
  type UpstreamRequest struct {
      Model string; Body []byte; Stream bool; ExtraHeaders map[string]string
  }
  type Channel struct { BaseURL, APIKey string; TimeoutMs int; ExtraHeaders map[string]string }
  type Usage struct { PromptTokens, CompletionTokens int64 }
  type Adapter interface {
      Name() string
      BuildRequest(ctx context.Context, in *UpstreamRequest, ch *Channel) (*http.Request, error)
      ParseUsage(resp *http.Response) (Usage, error)
  }
  var Registry = map[string]Adapter{"openaicompat": openaicompat.Adapter{}}
  ```
- `openaicompat`: joins `base_url + /chat/completions` (tolerating trailing slash and a base_url that already ends with `/v1`), sets `Authorization: Bearer <key>`, `Content-Type: application/json`, applies `ExtraHeaders`, rewrites `model` into the body from `UpstreamRequest.Model`; `ParseUsage` reads `usage.prompt_tokens/completion_tokens` from the JSON body.

- [ ] Write failing tests: request building (URL join variants, headers, model rewrite); ParseUsage on a canned DeepSeek-style JSON; ParseUsage error when usage missing.
- [ ] Implement; register in Registry.
- [ ] Commit: `feat: add provider adapter interface and openaicompat`.

### Task 10: Circuit breaker (`internal/gateway/breaker.go`)

**Files:**
- Create: `internal/gateway/breaker.go`
- Test: `internal/gateway/breaker_test.go` (miniredis)

**Interfaces:**
- `gateway.Breaker.Allow(ctx, channelID int64) (bool, error)` — open state (60s after trip) rejects; after expiry allows one half-open probe.
- `gateway.Breaker.RecordSuccess(ctx, channelID)` — closes breaker, clears counters.
- `gateway.Breaker.RecordFailure(ctx, channelID)` — increments `breaker:{id}:fail_streak` and the 1-min window counter `breaker:{id}:fail:{unix_minute}` + `breaker:{id}:total:{unix_minute}`; trips (SETEX `breaker:{id}:open` 60s) when streak ≥5 or (fail/total > 0.5 AND total ≥ 10) within the last minute (design 3.2).
- Redis keys carry TTLs (streak 10min, window keys 61s, open 60s) so state self-heals.

- [ ] Write miniredis tests: stays closed under sporadic failures; trips at 5 consecutive; trips at >50% window failure with ≥10 samples; half-open allows exactly one probe; success closes; trip expiry reopens the channel.
- [ ] Implement (Lua where counter+decision must be atomic).
- [ ] Commit: `feat: add redis circuit breaker`.

### Task 11: Channel router with failover (`internal/gateway/router.go`)

**Files:**
- Create: `internal/gateway/router.go`
- Test: `internal/gateway/router_test.go`

**Interfaces:**
- `gateway.RouteSelector.Plan(ctx, model string) (*RoutePlan, error)` — wraps `repo.ModelRouteRepository` (404 `model_not_found` passthrough).
- `gateway.ChannelPicker.Next(ctx, plan, skip map[int64]bool) (candidate, ok)` — per design 3.2: filter breaker-open channels and `skip`; group remaining by `priority ASC`; within the lowest untried priority group pick one by **weighted random** (not weight DESC); returns candidates for failover in (priority, weighted-random) order until exhausted.
- `gateway.TryRecord`: after each attempt the gateway calls `breaker.RecordSuccess/RecordFailure`; channel-throttle skips call `skip[candidate.ChannelID]=true` without feeding the breaker.

- [ ] Write unit tests with a fake breaker/throttle: single-channel model; two priorities → lower tried first; weighted random distributes over 1000 draws (both weights hit, ratio within tolerance); breaker-open channel skipped; all channels exhausted → `ok=false`.
- [ ] Implement.
- [ ] Commit: `feat: add channel picker with weighted failover`.

### Task 12: Proxy, usage capture, estimation (`internal/gateway/proxy.go`, `internal/gateway/usage.go`)

**Files:**
- Create: `internal/gateway/proxy.go`, `internal/gateway/usage.go`
- Test: `internal/gateway/proxy_test.go` (httptest fake upstreams)

**Interfaces:**
- `gateway.Proxiyer.Forward(ctx, req ForwardInput) ForwardResult` — `ForwardInput{UpstreamReq, Candidates iterator, ConnectTimeout 10s, StreamTimeout 300s, OnAttempt func(TryRecord)}`:
  - Non-stream: read full body → `Adapter.ParseUsage` → success, and the buffered body is **held back** — the handler settles first and only then writes the body to the client (design 3.4 非流式先结算后交付: deduct failure → client gets 402, never the result); transport/5xx/429/timeout errors → next candidate (max 3 candidates per design 3.2, constant `maxNonStreamRetries = 3`).
  - Stream: inject `stream_options:{include_usage:true}` when the client did not set it (JSON body rewrite before BuildRequest); stream SSE chunks to the client with `http.Flusher`; parse `usage` from chunks; **after the first byte is forwarded, no retry** — disconnect/cancel → estimate from received text and settle (settlement-failed path if the deduct then loses the race).
  - Shared `http.Transport` (MaxIdleConnsPerHost tuned, response header timeout none for SSE), `context.WithTimeout` per attempt.
- `usage.Capture` result: `{PromptTokens, CompletionTokens int64, Source precise|estimated, FinishReason string}`; `usage.EstimateText(s string)` + `usage.EstimateImages(n int)` implement the design 3.1 point 6 rule (CJK 1/char, else 4 chars/token, images 500 each); stream estimation concatenates received `delta.content`.

- [ ] Write httptest upstream tests: non-stream success captures precise usage; upstream 500 then second candidate 200 → success + attempts has 2 records; SSE with usage chunk → precise; SSE without usage → estimated from content; client disconnect mid-stream cancels the upstream request (assert via upstream request context); stream timeout aborts.
- [ ] Implement; keep the SSE parser allocation-light (incremental scan for `data:` lines, `usage` JSON decode only on the usage-bearing chunk).
- [ ] Commit: `feat: add gateway proxy with sse and usage capture`.

### Task 13: `/v1` handler wiring, OpenAI error domain, `/v1/models`

**Files:**
- Modify: `internal/httpx/respond.go` (add `OpenAIError(c, err)`, `OpenAIErrorWithStatus`), `internal/router/router.go`, `cmd/server/main.go`
- Create: `internal/handler/openai/chat.go`, `internal/handler/openai/models.go`
- Test: `internal/handler/openai/chat_test.go` (full chain with miniredis + Compose DB + httptest upstream), extend `internal/router/router_test.go`

**Interfaces:**
- Routes: `POST /v1/chat/completions` (key-authenticated), `GET /v1/models` (key-authenticated, per design 5.1 — the list is on-sale models with `pricing.input_sale/output_sale` and current `price_multiplier`).
- Request chain in the handler (design 3.1 step order): parse body (`model`, `stream`; body cap 10MB) → `KeyAuthn` → `Limiter.AllowKey` → `Limiter.AcquireConcurrency` (defer release) → `Estimator` + `Precheck` + `Freezer.Freeze` → `RouteSelector.Plan` → `ChannelPicker` loop (`ChannelThrottle`, `Breaker`) → `Proxiyer.Forward` → **non-stream: settle before writing the held-back upstream body (402 on deduct failure); stream: settle after `[DONE]`** → `DailySpendRecorder.Add` + `Settler.SettleChat` → `Freezer.Release` (post-commit).
- Error mapping via each `apperr` code's `OpenAIType` (table exists since M1): write through `httpx.OpenAIError`; all-channels-failed → 502 `upstream_error` (503 `no_available_channel` when plan has zero candidates); settlement-failed on stream → the response already went out, only log ERROR + alerts row.
- Alerts: minimal `internal/repo/alert.go` `UpsertOpen(ctx, sourceType, sourceID, level, message)` (dedup key source_type+source_id+level refreshes `last_seen_at`, design 4.13) called on all-channels-failed and settlement-failed.
- `gin.SetTrustedProxies` loopback-only in `cmd/server/main.go`; `usage_logs.client_ip` from `c.ClientIP()`.

- [ ] Write failing e2e test: register→issue key→(fake upstream) non-stream chat→balance deducted exactly, transactions row `type=consume` with `balance_after`, usage_logs row `status=ok/settlement=settled/usage_source=precise`; stream variant with usage chunk; wrong key → OpenAI envelope 401 `invalid_api_key`; unknown model → 404 `model_not_found`; over-rate → 429 with `Retry-After`.
- [ ] Implement handlers + wiring; keep `/api/*` untouched.
- [ ] `go test ./...` passes; `docker compose` manual curl check: `/v1/models` returns seeded model with pricing.
- [ ] Commit: `feat: expose v1 chat completions with billing`.

### Task 14: Admin gate and audit trail (`/api/admin` foundation)

**Files:**
- Create: `internal/middleware/admin.go`
- Create: `internal/repo/audit.go`
- Modify: `internal/router/router.go` (admin route group)
- Test: `internal/middleware/admin_test.go`, `internal/repo/audit_test.go`

**Interfaces:**
- `middleware.AdminOnly() gin.HandlerFunc` — runs after `Authenticate`; reads `middleware.Claims`, `role != admin` → 40301 需要管理员权限, missing claims → 40100.
- `repo.AuditRepository.Write(ctx, in AuditInput) error` — `AuditInput{AdminID int64, Action, TargetType string, TargetID int64, DetailJSON []byte, IP string}`; action naming `资源.动作` (design 4.10: `provider.create`, `channel.update`, `price.update`, `model.status`, `rule.create`, …); detail records before/after values; audit failures never fail the business request (log WARN, swallow — audit is best-effort trail, business tx stays authoritative).
- Route group `admin := authed.Group("/api/admin", middleware.AdminOnly())` — Tasks 15/16 mount their handlers here.

- [ ] Write failing middleware tests: user-role JWT → 40301; no claims → 40100; admin passes through. Audit repo test: row lands with all columns.
- [ ] Implement; wire the group into the router (no routes yet).
- [ ] `go test ./internal/middleware/... ./internal/repo/...` passes.
- [ ] Commit: `feat: add admin gate and audit trail`.

### Task 15: Admin providers and channels CRUD

**Files:**
- Create: `internal/handler/admin/providers.go`, `internal/handler/admin/channels.go`, `internal/service/admin/channel.go` (service wrapping repo + crypto + breaker invalidation)
- Modify: `internal/router/router.go`
- Test: `internal/handler/admin/providers_test.go`, `internal/handler/admin/channels_test.go`

**Interfaces:**
- Providers (design 5.3): `GET/POST /api/admin/providers`, `GET/PUT/DELETE /api/admin/providers/:id`; body `{code,name,adapter,website,status,remark}`; list/detail aggregate `channel_count` (model_count/cost_7d stay M3 with stats); **DELETE with channels attached → 40900, only `status=paused` allowed** (design 4.12).
- Channels: `GET/POST/PUT/DELETE /api/admin/channels`, `POST /api/admin/channels/:id/enable`; create/update body `{name,provider_id,base_url,api_key?,weight,priority,timeout_ms,rate_limit_rpm,extra_headers,status}` — `api_key` plaintext is accepted **write-only**, stored via `crypto.Seal`, never returned by any response (5.6: no key material); update without `api_key` keeps the stored ciphertext; **DELETE with usage_logs references → 40900, only disabled** (design 5.3); `enable` sets status=enabled and calls `gateway.Breaker.RecordSuccess`-equivalent reset (`breaker` injected as narrow interface).
- Responses use the shared envelope; every mutation writes an audit row (`provider.create|update|delete`, `channel.…`).

- [ ] Write failing handler tests (fake service/repo + real middleware): CRUD roundtrips; provider delete blocked with channels; channel response contains no `api_key`/`api_key_encrypted` field ever; update without api_key preserves the old ciphertext (assert via repo fake capturing input); enable resets breaker (fake records the call); non-admin → 40301.
- [ ] Implement service + handlers + route mounting.
- [ ] `go test ./...` passes.
- [ ] Commit: `feat: add admin provider and channel management`.

### Task 16: Admin models, channel-models, prices and price rules

**Files:**
- Create: `internal/handler/admin/models.go`, `internal/handler/admin/prices.go`
- Create: `internal/repo/modelprice.go`, `internal/repo/pricerule.go`
- Modify: `internal/router/router.go`
- Test: `internal/handler/admin/models_test.go`, `internal/handler/admin/prices_test.go` (integration where repo-level rules apply)

**Interfaces:**
- Models (design 5.3 minimal): `GET /api/admin/models` (overview rows: `model, input_sale, output_sale, description, status, channel_count, providers[]`), `POST /api/admin/models` (`{model,input_sale,output_sale,description}`), `PUT /api/admin/models/:model` (price/description/上下架 `status`), `DELETE` only with zero channel references and zero usage (else 40900).
- Channel-models: `GET/POST/PUT/DELETE /api/admin/channel-models` — mapping rows `{channel_id, platform_model, upstream_model, input_cost, output_cost, enabled}`; UNIQUE(channel_id, platform_model) violation → 40900.
- Prices: `GET /api/admin/prices` (shared 5.6 fields + admin-only `input_cost, output_cost` = max over on-sale channels), `PUT /api/admin/prices` batch `[{model,input_sale,output_sale,description,status}]`; save-time validation: sale price ≥ max on-sale channel cost per model (design 4.6), violation → 40002 with the offending model named.
- Price rules: `GET/POST/PUT/DELETE /api/admin/price-rules` per design 4.11; create/update validates: same-model effective windows must not overlap (跨零点 aware) → 40001, `sale_multiplier ≥ 1`, `cost_multiplier ≥ 1`, worst-case check `input_sale × sale_multiplier ≥ max(channel input_cost) × cost_multiplier` (and output likewise) → 40002; every write invalidates the `price_rules` Redis cache (`billing.RuleCache.Invalidate`).
- Every mutation writes an audit row (`price.update`, `model.status`, `rule.create`, …).

- [ ] Write failing tests: model CRUD + 上下架; delete guards; channel-model unique violation; PUT /prices applies batch and rejects sale-below-cost with 40002; rule overlap across midnight rejected; multiplier <1 rejected; rule save invalidates the cache (fake cache records the call); admin-only enforced.
- [ ] Implement repos + handlers + mounting; audit on each mutation.
- [ ] `go test ./...` passes.
- [ ] Commit: `feat: add admin model price and rule management`.

### Task 17: Failover drill, seed data, M2 acceptance

**Files:**
- Create: `deploy/seed-m2.sql.example` (providers ≥3, each on-sale model ≥2 channels across providers, models with prices — placeholders for real keys)
- Modify: `cmd/migrate/main.go` (optional `--seed-demo` loading the example data only when `SEED_DEMO=true`)
- Create: `docs/superpowers/plans/m2-acceptance.md`
- Test: `internal/handler/openai/failover_test.go`

**Interfaces:**
- Failover integration test (design §8): two fake upstreams, kill A (close listener) mid-run → next request succeeds via B with `usage_logs.attempts` containing the failed A attempt (`error` recorded) and final channel = B; concurrent 20-request hammer on a 0.01-balance user → no negative balance, exactly one non-error settlement.
- Acceptance doc mirrors `m1-acceptance.md`: commands, observed outputs, coverage notes; real-provider wiring (≥6 channels) documented as ops steps requiring real keys (out of code scope).

- [ ] Write the failover + no-negative-balance integration tests; run against Compose PostgreSQL + miniredis.
- [ ] Add seed SQL example + `--seed-demo` guard (or, since admin APIs exist now, document seeding through the admin API as the primary path); document the 3-step onboarding of a provider (provider row → channel row → channel_models rows, design 3.3).
- [ ] Run full `go test ./...`, `gofmt -l .`, `go vet ./...`; run the Compose stack and curl `/healthz`, `/readyz`, `/v1/models`, and one admin CRUD roundtrip.
- [ ] Write `m2-acceptance.md`; `docker compose down` (keep volumes); confirm no secret files changed.
- [ ] Commit: `test: add m2 failover drill and acceptance`.

## Self-review checklist

- Coverage: migration/crypto/routing-repos/pricing/freeze/settle/authn/limiter/adapters/breaker/picker/proxy/handler/admin-gate/admin-providers-channels/admin-models-prices/acceptance map to design §3.1–3.4, §5.1, §5.3 (minimal CRUD), §5.4 and the §9 M2 row; every Redis key of the constraint list appears in exactly one task.
- Every balance-touching path ends in Task 6's transaction; freeze release ordering is stated in Tasks 5/6/13 consistently (release after commit); non-stream settles before delivery (Task 12/13).
- M3 leftovers are explicit: admin UI, orders, stats aggregates, collect/waive endpoints, channel connectivity test, alert scheduler/webhook, embeddings, settings table (M2 uses constants + config for tunables), audit query API.
- No task depends on undefined functions: adapter struct names, repo methods and Redis key names are pinned in the Interfaces blocks.
- Tests use fake upstreams (httptest) and miniredis; Compose PostgreSQL backs the integration suites, matching the M1 harness convention.
