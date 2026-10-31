# ai-api-hub — 国内 AI 供应商聚合转售平台

统一网关聚合国内主流 AI 供应商（DeepSeek、通义千问、Kimi、智谱 GLM、豆包、MiniMax 等）的 API，以 **OpenAI 兼容协议**对外提供服务。运营者作为二级分销商从上游拿低价额度，加价转售给下游客户：平台负责统一接入入口、按 token 计量扣费、客户与 Key 管理、充值收款、用量与利润统计。

> 设计文档见 [`docs/superpowers/specs/2026-10-06-ai-api-hub-design.md`](docs/superpowers/specs/2026-10-06-ai-api-hub-design.md)，各里程碑计划与验收记录见 `docs/superpowers/plans/`。

## 功能特性

- **OpenAI 兼容入口** — `/v1/chat/completions`、`/v1/models`，客户用任意 OpenAI SDK 改一行 `base_url` + `key` 即可切换；支持 SSE 流式与非流式
- **多渠道故障转移** — `model → 渠道` 路由（权重/优先级），任一上游故障自动切换到其他供应商的同一模型；含熔断与按 Key 的并发/速率限制
- **计费引擎** — 预充值余额，按 token 实时扣费；销售价按模型、进货价按渠道，逐笔固化利润；支持模型 × 时段计费倍率（如晚高峰翻倍）；余额永不为负（原子扣款）
- **客户体系** — 开放注册（支持邀请码）/登录（JWT）、API Key 自助签发/吊销（`sk-` 前缀）、可选并发限额与模型白名单
- **充值收款** — 手动转账模式：客户提交凭证 → 管理员确认/拒绝
- **管理后台** — 供应商/渠道/模型管理、定价与倍率、订单审核、结算追缴、用量/收入/利润报表、操作审计
- **调用记录** — 每次调用落库一条：平台模型、供应商与上游模型、渠道尝试轨迹、tokens、成本/利润、结算状态

## 技术栈

| 层 | 选型 |
|----|------|
| 语言/框架 | Go ≥ 1.22 · Gin |
| 数据库 | PostgreSQL 16（`pgx/v5`，手写 SQL，计费关键路径原子 UPDATE） |
| 缓存 | Redis 7（`go-redis/v9`：限流令牌桶、Key 缓存、会话） |
| 安全 | argon2id 密码哈希 · JWT（HS256）· 渠道 Key AES 加密存储 |
| 部署 | Docker Compose · Nginx 反代 |

## 项目结构

```
├── cmd/
│   ├── server/            # 主服务入口：装配、启动、优雅退出
│   └── migrate/           # 数据库迁移（支持 --seed-admin）
├── internal/
│   ├── config/            # 环境变量加载与校验
│   ├── router/            # 路由注册
│   ├── middleware/        # 鉴权、管理员、recovery、request-id
│   ├── handler/           # HTTP 层：openai/ user/ admin/
│   ├── service/           # 业务层：auth/ apikey/ order/ admin/
│   ├── gateway/           # 网关核心：代理、路由、熔断、限流、usage 捕获
│   ├── provider/          # 供应商适配层（openaicompat 通用适配）
│   ├── billing/           # 计费引擎：定价、计量、流水
│   ├── scheduler/         # 后台任务：渠道健康巡检与告警
│   ├── repo/  database/   # 数据访问与连接管理（pgx）
│   ├── apperr/ crypto/ httpx/ passhash/ storage/ testdb/
├── migrations/            # SQL 迁移（embed 嵌入，0001–0003）
├── deploy/                # docker-compose.yml、nginx.conf、.env.example
├── docs/superpowers/      # 设计文档、里程碑计划与验收记录
├── Dockerfile
└── Makefile
```

## 快速开始

### Docker Compose（推荐）

```bash
# 1. 准备环境变量
cp deploy/.env.example deploy/.env   # 按需修改其中的密钥与端口

# 2. 一键起栈：postgres + redis + 一次性迁移 + 网关 + nginx
make compose-up

# 3. 验证（网关经 nginx 暴露在 :8081，可用 WEB_PORT 覆盖）
curl http://127.0.0.1:8081/healthz
curl http://127.0.0.1:8081/readyz

# M1 Docker 验收流程（起依赖 + 迁移 + 探针）
make compose-acceptance

# 停止
make compose-down
```

### 本地运行

前置：Go ≥ 1.22、PostgreSQL 16、Redis 7。

```bash
export DATABASE_URL=postgres://user:pass@127.0.0.1:5432/ai_api_hub?sslmode=disable
export REDIS_ADDR=127.0.0.1:6379
export JWT_SECRET=$(openssl rand -hex 32)
export ENCRYPT_KEY=$(openssl rand -hex 32)   # 32 字节，用于渠道 Key 加密

make migrate                      # 应用迁移；加 ARG="--seed-admin" 可播种管理员
make run                          # 启动网关（默认 :8080）
```

创建首个管理员账号：

```bash
make migrate ARG="--seed-admin"   # 读取 ADMIN_USERNAME / ADMIN_PASSWORD
```

## 环境变量

| 变量 | 必填 | 默认 | 说明 |
|------|:---:|------|------|
| `DATABASE_URL` | ✅ | — | PostgreSQL 连接串 |
| `REDIS_ADDR` | ✅ | — | Redis 地址（compose 内为 `redis:6379`） |
| `JWT_SECRET` | ✅ | — | JWT 签名密钥（HS256） |
| `ENCRYPT_KEY` | ✅ | — | 上游渠道 Key 的 AES 加密密钥（32 字节 hex） |
| `PORT` | | `8080` | 网关监听端口 |
| `ADMIN_USERNAME` / `ADMIN_PASSWORD` | | — | 仅 `migrate --seed-admin` 播种管理员时使用 |

compose 额外变量（写入 `deploy/.env`）：`POSTGRES_USER/PASSWORD/DB`、`REDIS_PORT`、`WEB_PORT`、`GOPROXY`（受限网络可指向国内镜像）。

## API 概览

### OpenAI 兼容（`Authorization: Bearer sk-...`）

| 方法 | 路径 | 说明 |
|------|------|------|
| POST | `/v1/chat/completions` | 对话补全（SSE 流式 / 非流式），按 token 计费 |
| GET | `/v1/models` | 当前 Key 可用的平台模型列表 |

### 公开端点

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/healthz` / `/readyz` | 存活 / 就绪探针 |
| POST | `/api/auth/register` · `/api/auth/login` | 注册 / 登录 |
| GET | `/api/announcements` · `/api/prices` · `/api/status` | 公告 / 公开价格 / 平台状态 |

### 用户面板（需登录）

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/api/user/profile` | PUT `/api/user/password` 改密 |
| GET/POST/PUT/DELETE | `/api/user/keys[...]` | API Key 签发 / 列表 / 更新 / 吊销 |
| GET/POST | `/api/user/orders` | 充值订单创建 / 列表 / 取消 |
| GET | `/api/user/usage` · `/transactions` · `/requests` | 用量 / 流水 / 调用记录 |
| GET | `/api/user/export` | CSV 导出 |

### 管理后台（`/api/admin/*`，需管理员）

| 分组 | 路径 | 说明 |
|------|------|------|
| 供应商 | `/providers`（CRUD） | 上游供应商管理 |
| 渠道 | `/channels`（CRUD）、`:id/enable`、`:id/test` | 渠道管理、启停、连通性测试 |
| 模型 | `/models`、`/channel-models`（CRUD） | 平台模型总览/上下架、渠道模型映射 |
| 定价 | `/prices`（GET/PUT）、`/price-rules`（CRUD） | 销售定价、模型 × 时段计费倍率 |
| 订单 | `/orders`、`:id/confirm`、`:id/reject` | 充值订单审核 |
| 结算 | `/settlements`、`:id/collect`、`:id/waive` | 上游成本结算 / 追缴 / 豁免 |
| 用户 | `/users`、`:id/kick`、`:id/reset-password`、`:id/keys` | 用户管理、强制下线、重置密码、Key 管理 |
| 邀请码 | `/invites`（CRUD） | 注册邀请码 |
| 公告 | `/announcements`（CRUD） | 面板公告 |
| 报表 | `/stats/overview` · `/trend` · `/by-provider` · `/by-channel` · `/by-model` · `/by-key` · `/by-user` · `/export` | 用量/收入/利润多维统计与导出 |
| 审计 | `/audit-logs`、`/requests` | 操作审计日志、调用记录检索 |
| 设置 | `/settings`（GET/PUT） | 平台设置 |

## 开发

```bash
make test    # go test ./...
make lint    # gofmt + go vet（CI 另跑 golangci-lint）
make build   # 产出 bin/server 与 bin/migrate
```

配置以 12-factor 环境变量注入；迁移使用 embed 嵌入，`cmd/migrate` 幂等执行。集成测试可通过 `deploy/docker-compose.yml` 单独起 `postgres`/`redis`（仅绑定 127.0.0.1）。

## 里程碑

| 阶段 | 内容 | 状态 |
|------|------|------|
| M1 | 基础框架、认证、Docker 化 | ✅（见 `docs/superpowers/plans/m1-acceptance.md`） |
| M2 | 网关与计费 | ✅（见 `docs/superpowers/plans/m2-acceptance.md`） |
| M3 | 运营能力（健康巡检、告警、报表导出） | ✅（见 `docs/superpowers/plans/m3-acceptance.md`） |

## 安全说明

- `deploy/.env` 含真实密钥，已被 `.gitignore` 排除，**严禁提交**
- 上游供应商 Key 以 AES 加密落库，日志不落敏感信息
- 生产部署建议：Nginx 终止 TLS（acme.sh/certbot）、PostgreSQL/Redis 不暴露公网
