# AGENTS.md — ai-api-hub

国内 AI 供应商聚合转售平台：统一网关（Chat Completions / Anthropic Messages / Responses 三协议）+ 计费 + 客户体系 + 管理后台。Go ≥1.22 · Gin · PostgreSQL 16（pgx 手写 SQL）· Redis 7 · Vue 3 + TypeScript + Element Plus + Pinia + ECharts · Docker Compose。

## 必读文档

- 设计文档（唯一权威规格）：`docs/superpowers/specs/2026-10-06-ai-api-hub-design.md`
  - §3 模块设计、§4 数据库表、§5 API 与双端字段契约（5.6）、§9 里程碑
- 里程碑计划与验收：`docs/superpowers/plans/`（m1/m2/m3-acceptance.md + 各阶段 plan）

## 当前状态（2026-12）

- M1 骨架与账号体系 ✅、M2 网关与计费 ✅、M3 后台与收款（后端 API）✅、M4 部署与上线（本地可验证项）✅
- 三协议入口（`/v1/chat/completions`、`/v1/messages`、`/v1/responses`）与迁移 `0004_upstream_protocols` 已交付；跨协议转换在冻结前拒绝不兼容特性，不静默丢失
- Vue 前端（`web/`）：用户端 + 管理后台已可用，随 compose 由 Nginx 托管
- M4 交付：`deploy/nginx-tls.conf` + `deploy/docker-compose.prod.yml`（TLS 生产栈）、`deploy/backup.sh`（每日 pg_dump）、`docs/deployment.md`（部署运维手册）、E2E 冒烟全项通过（`docs/superpowers/plans/m4-acceptance.md`）
- README 是对外说明，与本文件冲突时以设计文档为准；改了行为要同步改 README

### 遗留待办（2026-12-11 更新）

- [x] 告警 webhook 推送 —— 已实现（`internal/webhook` + 接线到网关与调度器；ALERT_WEBHOOK_URL 未设 = 只落 alerts 表）
- [x] 上游余额检查 —— 已实现（每小时快照刷新 `providers.balance`，仅 slog；一期不做阈值告警）；冻结清扫保留 log-only 占位（TTL 已兜底，有意为之）
- [x] M4 部署上线（本地）—— TLS 栈/备份脚本/E2E 冒烟/运维手册全通过；**上线动作**（生产 .env、正式证书签发、备份 cron、真实上游账单核对）按 `docs/deployment.md` §2–§7 在生产服务器执行
- [x] 优化批次验证 —— 2026-12-11 已全绿提交（27 包 ok + lint + 前端 136 测试）

## 常用命令

```bash
make test      # go test ./...（部分集成测试需 TEST_DATABASE_URL + postgres/redis）
make lint      # gofmt + go vet（CI 另跑 golangci-lint）
make build     # bin/server + bin/migrate

# 本地运行需环境变量：DATABASE_URL / REDIS_ADDR / JWT_SECRET / ENCRYPT_KEY
make migrate                        # 幂等迁移；ARG="--seed-admin" 播种首个管理员
make run                            # 网关 :8080

# Docker Compose（postgres + redis + migrate + gateway + nginx，web 暴露 :8081）
make compose-up                     # 首次：cp deploy/.env.example deploy/.env 并设 ADMIN_USERNAME/PASSWORD
make compose-acceptance             # M1 验收流程
make compose-down                   # 日常停栈，禁止 down -v（数据在命名卷）

# 前端（Node ≥22.12）
npm --prefix web ci
npm --prefix web run dev            # http://127.0.0.1:5173，/api 代理到 8081
npm --prefix web test               # vitest
npm --prefix web run build          # vue-tsc 类型检查 + vite build
```

## 项目结构速查

- `cmd/server`（装配与启动）、`cmd/migrate`（embed 迁移，0001–0004）
- `internal/router` 路由注册；`internal/handler/{openai,user,admin}`
- `internal/gateway` 网关核心（authn/路由/熔断/限流/SSE 代理/usage 捕获）
- `internal/billing` 计费（定价、时段倍率、冻结/结算/追缴）；`internal/contract` 双端 DTO（5.6 契约）
- `internal/repo`（pgx 手写 SQL）、`internal/provider/openaicompat`（通用适配器）
- `internal/scheduler` 后台巡检；`migrations/`；`web/`（Vue3 单应用：`src/views/user|admin`）；`deploy/`

## 关键约束（改动前必看）

- **余额永不为负**：`users.balance` 变动必须与 transactions 同事务；原子 UPDATE 条件扣款，禁止裸 UPDATE balance
- **契约测试**：双端字段一致性收敛在 `internal/contract`，管理端 = 用户端同名超集；新增字段先改设计文档 5.6 表再改代码
- **错误出口**：业务域统一 `apperr` + `{code, message, data}` 信封；OpenAI 域固定 error 结构；handler 禁止手写错误 JSON
- **Key 安全**：平台 Key 库中只存 SHA-256 + 前缀，明文仅签发时返回一次；渠道 Key AES-256-GCM 加密落库
- **usage_logs**：所有调用（成功/上游错误/全渠道失败/结算失败）必落库；`attempts` 记录完整尝试轨迹
- **熔断 vs auto_disabled**：秒级绕开（Redis 熔断）与分钟级止损（巡检禁用）分层，勿混用
- **金额精度**：全站 6 位小数（numeric(18,6)），结算前 round，与 balance 对齐
- SSE：首个响应帧交付前可故障转移；交付后出错按已收内容结算，不补发结束事件

## 部署注意

- `deploy/.env` 含真实密钥，已 gitignore，严禁提交；不要用 example 覆盖已有 .env
- 充值凭证持久化在 `uploads` 命名卷，仅经管理端鉴权的 `/api/admin/orders/:id/proof` 读取
- PostgreSQL/Redis 不暴露公网；生产由 Nginx 终止 TLS

## 会话工作约定

- 开始多步任务时，把任务分解和进度写到 `docs/superpowers/plans/` 或根目录 `progress.md`，结束时更新验收记录——下个会话靠这些文件接续
- 每个里程碑/大改动：`go test ./...` + `make lint` 全绿后再提交；提交信息风格见 git log（`feat:/test:/docs:` + 英文小写）
