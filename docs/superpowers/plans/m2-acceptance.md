# M2 网关与计费核心 — 验收记录

- 日期:2026-10-16
- 分支/提交:master @ 故障转移演练提交(17 任务全部完成)
- 环境:Windows 10(x64)、Docker 29.7.2 / Compose v5.5.0、Go 1.22.4
- 计划:`docs/superpowers/plans/2026-10-16-m2-gateway-billing-plan.md`(设计 §3.1–3.4/§5.1/§5.4;范围决议:并入 admin 基础 CRUD,UI 留 M3)

## 1. 质量门禁(宿主机)

| 命令 | 结果 |
|------|------|
| `gofmt -l .` | 无输出 |
| `go vet ./...` | 通过 |
| `go test ./...` | 19 个包全部 ok(见 §4) |

`go test -race` 本机无 gcc 无法执行,由 CI(`.github/workflows/ci.yml`)覆盖(与 M1 相同)。

## 2. Compose 实测(经 nginx 8081 → gateway)

启动序列同 M1(`up -d postgres redis` → `run --rm migrate` → `up -d --build gateway web`),迁移 `0002_gateway_billing` 应用,四服务 healthy。

| # | 验收项 | 请求/动作 | 观察结果 |
|---|--------|-----------|----------|
| A | 健康与就绪 | `GET /healthz` `/readyz` | `{"postgres":true,"redis":true,"status":"ok"}` / `{"status":"ready"}` |
| B | admin 门禁 | 无凭证 `GET /api/admin/providers` | `401/40100`;非 admin 角色 40301(中间件测试覆盖) |
| C | admin 三步接入 | POST providers → channels → models → channel-models | 全部 `code:0`;**渠道响应永不含 api_key/密文**(写-only 契约);每次变更落 audit_logs |
| D | Key 签发 | 邀请码注册 → 登录 → POST /api/user/keys | 明文 Key 仅签发响应一次 |
| E | /v1/models | `GET /v1/models`(Bearer sk-) | OpenAI list:`deepseek-chat` + `pricing:{input_sale,output_sale}` + `price_multiplier:1`(§5.1) |
| F | 余额预检 | 余额 0 调 `/v1/chat/completions` | `402 insufficient_quota`,**未触达上游**(预检在转发前) |
| G | 真实上游失败路径 | 有效余额 + 演示 Key 调真实 api.deepseek.com | 上游 401 → 聚合 `502 upstream_error`(OpenAI 域);usage_logs 落 `status=error, settlement=NULL, cost=0` 行含上游错误摘要;**余额未扣、冻结已释放** |
| H | 限流 | 超 RPM/并发 | `429 rate_limit_exceeded` + `Retry-After`;当日限额超限为 `42901 key_quota_exceeded`(insufficient_quota)(§5.0 映射) |

## 3. 集成测试覆盖(go test,对真实 PostgreSQL/Redis/httptest 假上游)

- **计费链路 e2e**(`internal/handler/openai/chat_test.go`):非流式先结算后交付、精确扣费(120×4/1e6+45×12/1e6 级)、流水对账(`balance = 初始 + Σ amount`)、流式 [DONE] 后结算、错误 Key/未知模型 401/404 的 OpenAI 信封、限流 Retry-After、预检拦截且不触上游、**结算后冻结归零**。
- **故障转移演练**(`failover_test.go`):渠道 A 500 → 自动切 B,`usage_logs.attempts` 完整留痕 [error A, ok B],`channel_id` 记实际服务的 B,渠道级 `upstream_cost/profit` 按 B 的进货价;20 并发锤击:余额永不为负、结算数被原子扣款墙死(≤ 余额/单价)、流水恒等式成立。
- **结算引擎**(`internal/billing/settle_test.go`):并发 80 扣款仅可负担子集成功、余额精确归零、failed 分支不写流水且 `balance_at_settlement` 落库、欠费标志 `user_arrears:{uid}` 置位、错误行 attempts JSON。
- **时段倍率**(`price_test.go`):跨零点 23:59/00:00 边界、weekdays、日期区间、半开窗口、倍率对 cost/upstream 分别生效、Redis 规则缓存 30s + 失效。
- **冻结/限额**(`freeze_test.go`):并发冻结释放对称、TTL 刷新、`balance−frozen ≥ estimate`、当日限额 `spent+frozen+est ≤ limit`。
- **熔断**(`breaker_test.go`):连续 5 败 / 1 分钟 >50%(≥10 样本)触发、半开单探测、成功关闭、失败重开。
- **admin CRUD**(`internal/handler/admin/`):渠道 Key 密文写-only、无新 Key 更新保留旧密文、下挂渠道供应商禁删、模型售价 ≥ 在售渠道最高进货价(40002)、批量 /prices 原子、倍率规则跨零点重叠校验、规则写入失效缓存、审计行落库。

## 4. 本机适配记录(deploy/.env,已 gitignore)

- `ENCRYPT_KEY` 换为真实 base64 密钥:M2 起 `crypto.KeyFromString` 校验,M1 的占位值无法通过(启动即失败——符合设计 §6 的 fail-fast)。
- `ADMIN_PASSWORD` 重新随机生成并 `--seed-admin` 重播种。**原因**:M2 期间 `go test ./internal/database/` 的 `resetSchema` 会清空 TEST_DATABASE_URL 指向库的 public schema(该测试自 M1 起就操作默认 schema),本地卷中的 M1 种子数据(admin/invites)被重置;旧的 `root` 账户密码为测试已知值,上线前必须轮换或重建。
- 建议后续任务:database 集成测试改为独立 schema(同 repo_test 模式),避免再清空共享库。

## 5. 真实渠道接入(≥6 家,运营步骤)

代码侧已就绪:接入一家 = 三步(§3.3),全部经 admin API 完成,不改代码:
1. `POST /api/admin/providers {code,name,adapter:"openaicompat"}`
2. `POST /api/admin/channels {name,provider_id,base_url,api_key:<真实Key>,...}`
3. `POST /api/admin/models {model,input_sale,output_sale}` + 每渠道 `POST /api/admin/channel-models`(硬性要求:每个在售模型 ≥2 渠道,否则故障转移无从谈起,§3.2)

参考 `deploy/seed-m2.sql.example`(脚本化引导用;真实 Key 只走 admin API,不进 git)。真实 Key 的采购与额度属于运营输入,不在代码验收范围。

## 6. 清理

```bash
docker compose -f deploy/docker-compose.yml down   # 不带 -v,保留卷
git status --porcelain                              # 仅 Task 17 文件;无源码/密钥变更
```
