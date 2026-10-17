# M3 Backend Implementation Plan (后台与收款 — API 层)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Complete the M3 backend (design §9): recharge orders with admin confirmation, the settlements collect/waive state machine, stats aggregates with CSV export, user/invite/announcement/settings/audit management, request search, the remaining user-panel endpoints, and the background scheduler with alerting — everything the Vue admin UI (separate plan) will consume.

**Architecture:** New tables land in migration 0003 (orders/announcements/settings + the deferred transactions.order_id FK). Money paths reuse the M2 discipline: every balance mutation in one transaction with its ledger row; order confirm and settlement collect are single-statement idempotent state transitions (`WHERE status='pending'` / `WHERE settlement='failed'`). The scheduler is in-process tickers under a Redis SETNX lock, writing alerts through the M2 dedup path and optionally pushing a webhook. All new DTOs go through `internal/contract` per design 5.6 (管理端 = 用户端同名超集).

**Tech Stack:** Go 1.22, Gin, pgx/v5, Redis/go-redis, existing internal/{apperr,httpx,contract,gateway,billing,repo} — no new dependencies except `golang.org/x/text` only if needed for CSV (plain encoding/csv suffices; no new deps).

## Global Constraints

- 余额不变量 (4.8): recharge/adjust/collect 全部与 transactions 同事务；禁止裸 UPDATE balance；对账恒等式 `balance = Σ amount` 随处可验。
- 订单确认幂等 (3.6): `UPDATE orders SET status='confirmed' WHERE id=$1 AND status='pending'` 影响行数=0 → 40901,绝不二次入账。
- 追缴幂等 (3.4): collect/waive 仅对 `settlement='failed'` 生效,成功后 `SET settlement=collected|waived` + `DEL user_arrears:{uid}`(仅当该用户无其他 failed 行)。
- 订单号 (3.6): `YYYYMMDDHHmmss + 4 位随机`;pending 超 24h 由调度器置 closed。
- CSV 导出 (5.0): 不套信封,`Content-Disposition: attachment`,表头与 5.6 契约字段逐字一致。
- 5.6 契约: 双端同名超集;序列化收敛 internal/contract;新增字段先改设计表再改代码。
- 金额 6 位小数;token 三字段 `prompt/completion/total_tokens`(total 序列化时派生);时间 RFC3339 UTC。
- settings 表落地后:register_mode 接入 auth 服务(替换 StaticRegisterMode)、arrears_block 接入网关鉴权链、限流默认值接入 limiter——逐项写审计。
- 告警去重键 = source_type+source_id+level(不含 message);open 行仅刷新 last_seen_at/message (4.13)。
- 调度器多实例: Redis `SETNX scheduler:{task}` 抢锁;每个任务独立 ticker;panic 不带崩主进程 (recover)。
- 上传凭证 (§6): image/*、≤5MB、随机文件名、存 uploads/;Nginx 只读托管。
- M3 backend 不做:Vue 前端(独立计划)、支付宝回调(二期)、日报预聚合表(一期直查)、数据归档(每日任务仅记录骨架)。

---

### Task 1: Migration 0003 — orders, announcements, settings

**Files:**
- Create: `migrations/0003_m3_operations.sql`
- Modify: `internal/database/migrate_test.go` (resetSchema + wantVersions add 0003), `internal/repo/schema_test.go` (probe new tables)
- Test: run repo/database suites against Compose PostgreSQL

**Interfaces:**
- `orders` exactly per design 4.7 (order_no UNIQUE, amount > 0 CHECK, status CHECK pending/confirmed/rejected/closed, proof_image_url varchar(255), confirmed_by/confirmed_at, index (user_id, created_at DESC), (status, created_at)).
- `announcements` per 4.10 (title, content TEXT, level CHECK normal/notice/important, status CHECK on/off, published_at NULL, index (status, published_at DESC)).
- `settings(key varchar(64) PK, value text NOT NULL, updated_at)`; seed defaults: `register_mode=open`, `arrears_block=on`, `key_rate_limit_rpm=60`, `key_concurrency=5`, `login_fail_threshold=5`, `low_balance_threshold=10`, `channel_fail_rate_pct=50`, `channel_probe_samples=10`, `nonstream_max_retries=3`.
- `ALTER TABLE transactions ADD CONSTRAINT transactions_order_id_fkey FOREIGN KEY (order_id) REFERENCES orders(id)` (deferred since 0001).

- [ ] Write migration DDL verbatim from design 4.7/4.10.
- [ ] Extend database migrate_test resetSchema/wantVersions for 0003; repo schema_test probes orders/announcements/settings.
- [ ] `TEST_DATABASE_URL=… go test ./internal/repo/ ./internal/database/` passes (double-run no-op included).
- [ ] Commit: `feat: add m3 orders announcements settings schema`.

### Task 2: Contract DTOs for M3 entities (5.6 snapshot tests)

**Files:**
- Create: `internal/contract/order.go`, `internal/contract/transaction.go`, `internal/contract/request.go`, `internal/contract/usage.go`, `internal/contract/user_admin.go`, `internal/contract/invite.go`, `internal/contract/announcement.go`
- Test: `internal/contract/contract_test.go`

**Interfaces:**
- `contract.Order` (5.6 共有): `id, order_no, amount, payment_method, status, proof_image_url, contact_remark, reject_reason, confirmed_at, created_at`; `contract.AdminOrder` 超集 + `user_id, username, confirmed_by, confirmed_by_name`.
- `contract.Transaction`: `id, type, amount, balance_after, remark, order_id, order_no, usage_log_id, request_id, created_at`(join 展示列由查询填)。
- `contract.RequestRow` 用户端: `request_id, created_at, model, prompt_tokens, completion_tokens, total_tokens, price_multiplier, rule_label, cost, status, settlement, retry_count, api_key_id, key_prefix, key_name, latency_ms`; `contract.AdminRequestRow` + `user_id, username, provider_id, provider_name, channel_id, channel_name, upstream_model, attempts, price_snapshot, upstream_cost, profit, usage_source, stream, finish_reason, client_ip, error_msg`。
- `contract.UsageRow`: 维度字段(date|model|api_key_id+key_prefix+key_name|user_id+username)+ `calls, failed_calls, prompt_tokens, completion_tokens, total_tokens, cost`;admin 聚合 + `upstream_cost, profit`。
- `contract.AdminUser` = UserProfile 共有 8 字段 + `invited_by, invited_by_name, remark, total_spent, today_spend, key_count, signup_source`。
- `contract.Invite`: `id, code, max_uses, used_count, status, created_by_name, created_at`。`contract.Announcement`: `id, title, content, level, status, published_at, created_at`。
- 5.6 快照测试: 用户端字段集 ⊆ 管理端字段集;共有字段名逐字相等;total_tokens 派生。

- [ ] Write the failing contract snapshot test first (field-set assertions like contract/user_test.go).
- [ ] Implement the DTO structs + serializers from repo rows.
- [ ] `go test ./internal/contract/` passes; commit: `feat: add m3 contract dtos`.

### Task 3: Order module — user create/cancel/list

**Files:**
- Create: `internal/repo/order.go`, `internal/service/order/service.go`, `internal/handler/user/orders.go`, `internal/storage/uploads.go`
- Modify: `internal/router/router.go`
- Test: `internal/service/order/service_test.go`, `internal/handler/user/orders_test.go`

**Interfaces:**
- `repo.OrderRepository`: `Create(ctx, tx, in) (Order, error)`, `FindByID`, `ListByUser(ctx, userID, page, pageSize)`, `UpdateStatus(ctx, id, from, to)` (guarded transition), `ListAll(ctx, status, q, page, pageSize)` (q = order_no/username 模糊, join username + confirmed_by_name).
- `order.Service.Create(ctx, userID, amount, method, proofPath, contactRemark) (contract.Order, error)` — order_no `time.Now().Format("20060102150405")+rand4`; amount > 0 else 40002.
- `order.Service.Cancel(ctx, userID, orderID)` — own order + `WHERE status='pending'` else 40901.
- Uploads: `storage.SaveProof(r io.Reader, ext string) (relPath string, err error)` — 随机名、≤5MB、扩展白名单 (jpg/jpeg/png/webp),存 `uploads/`。
- Routes: `GET/POST /api/user/orders` (POST = multipart: amount + proof file + contact_remark), `POST /api/user/orders/:id/cancel`。

- [ ] Failing tests: create generates unique order_no + pending status; cancel only own pending; zero/negative amount → 40002; upload rejects >5MB and non-image.
- [ ] Implement; wire routes with the JWT group.
- [ ] Tests pass; commit: `feat: add user recharge orders`.

### Task 4: Order confirm/reject + atomic recharge

**Files:**
- Create: `internal/service/order/admin.go`, `internal/handler/admin/orders.go`
- Modify: `internal/router/router.go` (MountAdmin gains orders)
- Test: `internal/service/order/admin_test.go`

**Interfaces:**
- `adminService.Confirm(ctx, adminID, orderID) (contract.AdminOrder, error)` — ONE tx: `UPDATE orders SET status='confirmed', confirmed_by=$admin, confirmed_at=now() WHERE id=$1 AND status='pending' RETURNING …`; 0 rows → 40901 订单已处理; then `UPDATE users SET balance = balance + $amount … RETURNING balance`; then ledger `type=recharge, amount=+amount, order_id, remark='管理员确认入账'`; commit. Recharge failure rolls back everything.
- `adminService.Reject(ctx, adminID, orderID, reason)` — guarded transition + reject_reason.
- Routes under MountAdmin: `GET /api/admin/orders?status=&q=&page=`, `POST /orders/:id/confirm`, `POST /orders/:id/reject` (audit `order.confirm`/`order.reject`).
- 5.6: AdminOrder carries user_id/username/confirmed_by_name.

- [ ] Failing tests: confirm credits balance exactly + writes ledger + balance_after correct; double confirm → 40901 and balance unchanged; reject stores reason; confirm after cancel → 40901; ledger invariant `balance = Σ amount`.
- [ ] Implement + audit rows; wire routes.
- [ ] Commit: `feat: add order confirmation with atomic recharge`.

### Task 5: Settlements collect/waive (欠费追缴闭环)

**Files:**
- Create: `internal/billing/settlements.go`, `internal/repo/settlement.go`, `internal/handler/admin/settlements.go`
- Modify: `internal/router/router.go`
- Test: `internal/billing/settlements_test.go`

**Interfaces:**
- `repo.SettlementRepository`: `ListFailed(ctx, status string, range_, page, pageSize)` — rows WHERE settlement IN (failed|collected|waived), join username; `MarkCollected(ctx, usageLogID, collectedAmount, adminID)` — tx: `UPDATE usage_logs SET settlement='collected' WHERE id=$1 AND settlement='failed'` (0 rows → 40900), `UPDATE users SET balance = balance - $amt WHERE id=… AND balance >= $amt` (partial: amt = min(cost, balance)), ledger `type=adjust, amount=-amt, usage_log_id, remark='欠费追缴 req_… (部分追缴 x/y)'`; `MarkWaived(ctx, usageLogID, reason, adminID)`.
- `billing.Settlements.Collect(ctx, adminID, usageLogID)` — after success `DEL user_arrears:{uid}` only when the user has no remaining `settlement='failed'` rows.
- Routes: `GET /api/admin/settlements?status=failed|collected|waived|all`, `POST /settlements/:id/collect`, `POST /settlements/:id/waive {reason}` (audit `settlement.collect|waive`).
- List fields (5.3): `created_at, request_id, user_id, username, model, cost, balance_at_settlement, error_msg`.

- [ ] Failing tests: collect deducts min(cost, balance) with exact ledger remark; second collect → 40900; waive stores reason; arrears flag clears only when no other failed rows; partial collect leaves user_arrears set.
- [ ] Implement + wire.
- [ ] Commit: `feat: add settlement collect and waive`.

### Task 6: Admin user management (审核/代开户/改余额/踢出/重置密码/代签 Key)

**Files:**
- Create: `internal/service/admin/users.go`, `internal/repo/useradmin.go`, `internal/handler/admin/users.go`
- Modify: `internal/router/router.go`
- Test: `internal/service/admin/users_test.go`

**Interfaces:**
- `repo.UserAdminRepository`: `Search(ctx, q, status, role, page, pageSize)` (q = username/ID 模糊; aggregates total_spent = SUM(usage_logs.cost), today_spend, key_count), `GetDetail` (= row + invited_by_name), `SetStatus`, `SetRemark`.
- `adminUsers.Service`:
  - `Create(ctx, adminID, username, password, initialBalance) (contract.AdminUser, error)` — 代开户: argon2id hash, active, source='admin'; balance > 0 → SAME tx writes `type=adjust, remark='代开户初始额度'`.
  - `AdjustBalance(ctx, adminID, userID, delta, remark)` — tx: atomic `balance = balance + delta` with `balance >= 0` guard (negative delta), ledger `type=adjust`; audit `balance.adjust`.
  - `SetStatus` (审核 pending→active / 启停) — audit `user.status`; disabling also `RevokeAllSessions`.
  - `Kick(ctx, adminID, userID)` — tokens.RevokeAllSessions (auth.TokenService already has it).
  - `ResetPassword(ctx, adminID, userID, newPassword)` — UpdatePassword + RevokeAllSessions; audit.
  - `ListKeys/IssueKey/RevokeKey` — reuse `apikey.Service` with the target userID; issue response carries plaintext once (3.5 代签交付).
- Routes: `GET /api/admin/users?q=&status=&role=&page=`, `GET /users/:id`, `POST /users`, `PUT /users/:id` (body: status|remark|balance_delta+remark), `GET /users/:id/transactions`, `POST /users/:id/kick`, `POST /users/:id/reset-password`, `GET/POST /users/:id/keys`, `DELETE /users/:id/keys/:key_id`.

- [ ] Failing tests: 代开户 with balance writes matching adjust ledger; adjust negative beyond balance → 40200 and untouched; kick kills the user's live sessions (fake session store); reset-password invalidates sessions; issue-key returns plaintext once; search filters and aggregates.
- [ ] Implement + wire; commit: `feat: add admin user management`.

### Task 7: Invites + announcements + settings management

**Files:**
- Create: `internal/repo/inviteadmin.go`, `internal/repo/announcement.go`, `internal/repo/setting.go`, `internal/service/admin/misc.go`, `internal/handler/admin/invites.go`, `internal/handler/admin/announcements.go`, `internal/handler/admin/settings.go`
- Modify: `internal/router/router.go`, `cmd/server/main.go` (register_mode provider from settings), `internal/gateway/authn.go` (arrears_block switch)
- Test: `internal/service/admin/misc_test.go`, `internal/repo/setting_test.go`

**Interfaces:**
- Invites: `POST /api/admin/invites {count≤500, max_uses}` → batch of 16-hex `crypto/rand` codes (one-time response); `GET /invites?page=`; `PUT /invites/:id {max_uses?, status?}`; `DELETE /invites/:id` — used_count>0 → 40903.
- Announcements: admin CRUD (`published_at=now()` on publish, 下线置 off 不删行); public `GET /api/announcements` (status='on', ORDER BY published_at DESC) via contract.Announcement.
- Settings: `GET/PUT /api/admin/settings` — full map from the settings table; PUT validates known keys (register_mode via auth.ParseRegisterMode, booleans, positive ints), writes audit per changed key (`settings.update`, detail before/after).
- Wiring: `auth.Service` register-mode provider = settings lookup with 30s Redis cache (fallback open on read error); `gateway.KeyAuthn` checks `settings.arrears_block` before enforcing the arrears flag; limiter defaults read `key_rate_limit_rpm`/`key_concurrency` (cache 30s).

- [ ] Failing tests: batch invite generation unique + persisted; delete used invite → 40903; settings PUT rejects unknown key and invalid register_mode; register_mode=invite_only makes open registration return 40304 end-to-end; arrears_block=off lets an arrears user authenticate.
- [ ] Implement + wire; commit: `feat: add invites announcements and settings management`.

### Task 8: Audit query + admin request search

**Files:**
- Create: `internal/repo/auditquery.go`, `internal/repo/requestsearch.go`, `internal/handler/admin/audit.go`, `internal/handler/admin/requests.go`
- Modify: `internal/router/router.go`
- Test: `internal/repo/requestsearch_test.go`

**Interfaces:**
- `GET /api/admin/audit-logs?admin=&action=&q=&range=&page=` — filters + paging via contract row `{id, admin_id, admin_name, action, target_type, target_id, detail, ip, created_at}`.
- `GET /api/admin/requests?q=&request_id=&user_id=&api_key_id=&model=&provider_id=&channel_id=&status=&settlement=&range=&page=` — q = request_id/key_prefix/username 模糊; rows = `contract.AdminRequestRow` (attempts + price_snapshot JSON passthrough); paging envelope.

- [ ] Failing repo test: seed usage rows + users + keys, assert each filter and the q matcher, retry_count derived from attempts length.
- [ ] Implement handlers (thin) + wire.
- [ ] Commit: `feat: add audit query and request search`.

### Task 9: Stats aggregates + CSV export

**Files:**
- Create: `internal/repo/stats.go`, `internal/service/stats/service.go`, `internal/handler/admin/stats.go`
- Modify: `internal/router/router.go`
- Test: `internal/repo/stats_test.go`

**Interfaces:**
- `GET /api/admin/stats/overview?date=` → `{calls, failed_calls, prompt_tokens, completion_tokens, total_tokens, cost, upstream_cost, profit, open_alerts, failed_settlements, pending_orders}` (角标三项不随 date 变化).
- `GET /api/admin/stats/by-model|by-user|by-channel|by-provider|by-key?date=|range=7d|30d` → contract.UsageRow list (admin superset with upstream_cost/profit; by-key carries key_prefix/key_name).
- `GET /api/admin/stats/trend?range=7d` → by-day rows (`date` yyyy-MM-dd).
- `GET /api/admin/stats/export?date=` → CSV (`text/csv`, attachment, headers = 5.6 by-model field names) via encoding/csv.
- All queries hit the (model, created_at)/(user_id, created_at)/(channel_id, created_at)/(provider_id, created_at)/(api_key_id, created_at) indexes from 0002 — no new indexes.

- [ ] Failing tests: seed usage rows across days/models/channels; assert overview sums, per-dimension rows, range filtering, failed_calls counting, CSV header exactness.
- [ ] Implement + wire; commit: `feat: add stats aggregates and csv export`.

### Task 10: User panel reads (usage/transactions/requests/export/prices/status/announcements)

**Files:**
- Create: `internal/repo/userpanel.go`, `internal/handler/user/panel.go`, `internal/handler/public.go`
- Modify: `internal/router/router.go`
- Test: `internal/repo/userpanel_test.go`, `internal/handler/user/panel_test.go`

**Interfaces:**
- `GET /api/user/usage?range=7d|30d&group=day|model|key` → contract.UsageRow (user-side: no upstream_cost/profit).
- `GET /api/user/transactions?type=recharge|consume|adjust&range=` → contract.Transaction page.
- `GET /api/user/requests?range=&api_key_id=&model=&status=` → contract.RequestRow page (用户端裁剪：无供应商/渠道/上游模型/进货价).
- `GET /api/user/export?type=usage|transactions&range=` → CSV (headers = 5.6 用户端字段).
- `GET /api/prices` → `[{model, description, input_sale, output_sale, status, price_multiplier, rules:[{id,label,start_time,end_time,weekdays,sale_multiplier,effective_from,effective_to,status}]}]` (on-sale only; active rules only).
- `GET /api/status` (免登录) → `{availability_24h: 1−failed/calls (无数据=1), active_rules:[{model,label,sale_multiplier}]}`.
- `GET /api/announcements` (from Task 7).

- [ ] Failing tests: usage groupings per key/day/model scoped to the caller; transactions type filter; requests hide provider/channel/upstream/cost-price fields (5.6 用户端裁剪); CSV headers verbatim; availability with zero data = 1.
- [ ] Implement + wire; commit: `feat: add user panel reads and public status`.

### Task 11: Channel connectivity test (连通性测试)

**Files:**
- Create: `internal/service/admin/channeltest.go`, `internal/handler/admin/channeltest.go` (or extend channels handler)
- Modify: `internal/router/router.go` (POST /channels/:id/test), `internal/handler/admin/channels.go` (interface)
- Test: `internal/service/admin/channeltest_test.go`

**Interfaces:**
- `POST /api/admin/channels/:id/test` → `{ok, latency_ms, error}` — sends a real 1-token chat request (`max_tokens:1`, prompt "ping") through the channel's adapter + decrypted key; **不写 usage_logs、不产生流水、不喂熔断** (design 5.3); 10s ceiling.
- Reuses gateway.Proxy transport + provider adapter; decrypt via the same Forwarder decrypt func.

- [ ] Failing test with httptest upstream: ok=true + latency on success; ok=false + error message on 401; no usage_logs rows written.
- [ ] Implement + wire; commit: `feat: add channel connectivity test`.

### Task 12: Scheduler + alert webhook (3.8)

**Files:**
- Create: `internal/scheduler/scheduler.go`, `internal/scheduler/health.go`, `internal/scheduler/orders.go`, `internal/scheduler/freeze.go`, `internal/scheduler/balance.go`, `internal/repo/channelhealth.go`
- Modify: `cmd/server/main.go` (start scheduler goroutine), `deploy/docker-compose.yml` + `.env.example` (ALERT_WEBHOOK_URL pass-through), `internal/gateway` (export the freeze sweep helpers if needed)
- Test: `internal/scheduler/health_test.go`, `internal/scheduler/orders_test.go`

**Interfaces:**
- `scheduler.Start(ctx, deps)` — launches tickers: 渠道健康巡检 (1min), 订单超时 (5min), 冻结清扫 (1min), 上游余额检查 (1h). Each tick: `SETNX scheduler:{task} lock EX <interval>` — loser skips; `defer recover()` logs.
- Health: per channel, failures/all from Redis breaker window counters (5min = last 5 minute buckets); rate > settings.channel_fail_rate_pct AND samples ≥ settings.channel_probe_samples → `channels.status='auto_disabled'` + alert (level=warning, source=channel) + webhook push. Recovery probe: every tick send a 1-token request to auto_disabled channels (channeltest service); success → `enabled` + `RecordSuccess` + alert resolved (status='resolved', resolved_at).
- Orders: `UPDATE orders SET status='closed' WHERE status='pending' AND created_at < now() - interval '24 hours'`.
- Freeze sweep: scan `frozen:*`/`frozen_key:*` keys whose TTL < 30s and older than 10min → DEL (implementation: SCAN with TTL check — TTL-based keys expire anyway; the sweep is the belt-and-braces pass, logging only anomalies).
- Balance check: for providers with an adapter exposing balance (openaicompat: skip — most don't), write `providers.balance_checked_at`; threshold alert; ALERT_WEBHOOK_URL push (POST JSON {level, message}).
- Alert push helper: `scheduler.PushWebhook(ctx, url, level, message)` — 3s timeout, failure = log only.

- [ ] Failing tests: 5min-window failure rate trips auto_disabled + alert row; probe success re-enables + resolves; pending order older than 24h closes, fresh one untouched; SETNX lock prevents double-run (two Start calls, one execution).
- [ ] Implement + wire into main; commit: `feat: add background scheduler with alerting`.

### Task 13: M3 acceptance

**Files:**
- Create: `docs/superpowers/plans/m3-acceptance.md`
- Modify: `deploy/nginx.conf` (serve /uploads/ read-only alias per §7)
- Test: extend `internal/handler/user/orders_test.go` for the full confirm→balance→transaction chain

**Interfaces:** acceptance doc mirrors M1/M2: commands, observed outputs, coverage notes; compose verify: order create → admin confirm → balance credited → gateway call deducts → CSV exports download; scheduler ticks visible in logs.

- [ ] Full gates (gofmt/vet/test); compose up + end-to-end curl drill: 注册→充值单→管理员确认入账→网关调用扣费→欠费→追缴→CSV 导出。
- [ ] `compose down` (keep volumes); no secret/source drift.
- [ ] Commit: `test: add m3 acceptance`.

## Self-review checklist

- Coverage: orders(3/4)、settlements(5)、users(6)、invites/announcements/settings(7)、audit+requests(8)、stats(9)、user panel(10)、channel test(11)、scheduler(12)、acceptance(14) map the §9 M3 backend row; frontend deliberately split to its own plan.
- Every money path (confirm recharge, adjust, collect) is a single-transaction ledger write with an idempotent state guard.
- 5.6: all list DTOs via internal/contract with snapshot tests; admin = user superset.
- No task depends on undefined names: repo methods, service signatures and route paths are pinned per task.
- Scheduler tasks are individually lock-guarded and recover-protected; alerts reuse the M2 dedup writer.
