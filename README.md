# ai-api-hub — 国内 AI 供应商聚合转售平台

统一网关聚合国内主流 AI 供应商（DeepSeek、通义千问、Kimi、智谱 GLM、豆包、MiniMax 等）的 API，以 **Chat Completions、Anthropic Messages 和 Responses 协议**对外提供服务。运营者作为二级分销商从上游拿低价额度，加价转售给下游客户：平台负责统一接入入口、按 token 计量扣费、客户与 Key 管理、充值收款、用量与利润统计。

> 设计文档见 [`docs/superpowers/specs/2026-10-06-ai-api-hub-design.md`](docs/superpowers/specs/2026-10-06-ai-api-hub-design.md)，各里程碑计划与验收记录见 `docs/superpowers/plans/`。

## 功能特性

- **三种对话协议入口** — `/v1/chat/completions`、`/v1/messages`、`/v1/responses`，均支持 SSE 流式与非流式；`/v1/models` 返回当前 Key 可用模型
- **上游协议配置** — 供应商设置默认协议，渠道可继承或覆盖；支持常用文本、图片、工具调用、工具结果和 token 用量转换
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
| 前端 | Vue 3 · TypeScript · Vite · Element Plus · Pinia · Vue Router · ECharts |
| 部署 | Docker Compose · Nginx 静态托管与反代 |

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
├── migrations/            # SQL 迁移（embed 嵌入，0001–0004）
├── web/                   # Vue 3 PC 用户端与管理后台、单元测试、独立 Docker 构建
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

### PC 用户端与管理后台

Docker Compose 会构建 Vue 3 页面，并由 Nginx 在 `http://127.0.0.1:8081` 提供服务。用户和管理员共用 `/login`：普通用户进入 `/console`，管理员进入 `/admin/overview`；普通用户不能进入管理后台。新用户从 `/register` 注册，有效邀请码可直接激活，无邀请码时按当前注册模式进入审核或提示限制。前端页面刷新使用 history 路由回退。

用户端提供控制台、API Key、用量与请求明细、价格、充值订单、余额流水、公告、接入文档和个人中心。`/prices`、`/announcements`、`/docs` 可公开访问，其他用户页面需要登录。API Key 完整明文仅在签发成功时展示一次；修改密码成功后需要重新登录。

充值采用手动转账：先联系运营确认收款信息，再提交实际金额及图片凭证，管理员确认后入账；提交申请不会立即增加余额。Token 额度是按在售价格与近七日用量结构折算的估算值，不能保证实际可调用数量。用量 CSV 为所选期间的按日汇总；流水 CSV 为所选期间全部类型中最新的 5000 条，与列表类型筛选独立。

Windows 等没有 make 的环境可直接运行：

```bash
docker compose -f deploy/docker-compose.yml up -d --build --wait
```

首次部署需要在 `deploy/.env` 设置 `ADMIN_USERNAME` / `ADMIN_PASSWORD`，再执行 `docker compose -f deploy/docker-compose.yml run --rm migrate --seed-admin` 创建管理员；已有同名账号不会被改密或升权。已有 `.env` 时不要用示例文件覆盖。

前端独立开发需要 Node 22.12+（Docker 与 CI 固定 Node 22.22.0），保持后端 Compose 服务运行：

```bash
npm --prefix web ci
npm --prefix web run dev
# http://127.0.0.1:5173，/api 请求代理到 8081
npm --prefix web test
npm --prefix web run build
```

后台覆盖资源供给、用户与邀请码、充值审核、结算、调用检索、报表、审计、公告及设置。金额按元显示六位小数，模型单价为元/百万 tokens；报表 CSV 是模型汇总。设置中尚未接入运行时的参数标注为“仅保存”。

模型创建与编辑在“平台模型”弹窗中同时维护渠道绑定：每条绑定分别填写渠道、上游模型别名、输入/输出进货价和启用状态。保存采用可重试的分步流程，先保存下架草稿，再同步绑定，最后按选择的状态保存；过程中失败会明确保留已完成步骤，不会重复创建模型或已成功的绑定。只有至少一条所属供应商正常、渠道启用且映射启用的绑定时才允许上架；没有渠道或绑定加载失败时可保存下架草稿，但不能上架。已有绑定也可从“渠道与映射”页面按渠道维护。

充值凭证由 `uploads` 命名卷持久化，通过管理员鉴权的 `/api/admin/orders/:id/proof` 读取，不公开整个上传目录。数据库与 Redis 命名卷继续保留；不要用 `down -v` 停止日常服务。

### 本地运行

前置：Go ≥ 1.22、PostgreSQL 16、Redis 7。

```bash
export DATABASE_URL=postgres://user:pass@127.0.0.1:5432/ai_api_hub?sslmode=disable
export REDIS_ADDR=127.0.0.1:6379
export JWT_SECRET=$(openssl rand -hex 32)
export ENCRYPT_KEY=$(openssl rand -base64 32)   # 32 字节的 base64，用于渠道 Key 加密

make migrate                      # 应用迁移；加 ARG="--seed-admin" 可播种管理员
make run                          # 启动网关（默认 :8080）
```

创建首个管理员账号：

```bash
make migrate ARG="--seed-admin"   # 读取 ADMIN_USERNAME / ADMIN_PASSWORD
```

## 生产部署

生产环境（HTTPS、每日备份、升级与监控告警）见 **[docs/deployment.md](docs/deployment.md)** 部署与运维手册。要点：

- TLS 由 `deploy/docker-compose.prod.yml` 覆盖文件启用：web 监听 80/443，挂载 `deploy/nginx-tls.conf` 与 `deploy/certs/`；acme.sh webroot 模式签发与自动续期
- 每日备份：`deploy/backup.sh`（pg_dump，保留 7 天，可选上传对象存储），配宿主 cron
- 升级：`git pull && docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.prod.yml build && ... up -d`；迁移先行，失败则网关不启动
- 上线前 E2E 冒烟清单（真实上游流式/非流式 + 账单核对 + 故障转移）见手册 §7

## 环境变量

| 变量 | 必填 | 默认 | 说明 |
|------|:---:|------|------|
| `DATABASE_URL` | ✅ | — | PostgreSQL 连接串 |
| `REDIS_ADDR` | ✅ | — | Redis 地址（compose 内为 `redis:6379`） |
| `JWT_SECRET` | ✅ | — | JWT 签名密钥（HS256） |
| `ENCRYPT_KEY` | ✅ | — | 上游渠道 Key 的 AES 加密密钥（32 原始字节或其 base64） |
| `PORT` | | `8080` | 网关监听端口 |
| `ADMIN_USERNAME` / `ADMIN_PASSWORD` | | — | 仅 `migrate --seed-admin` 播种管理员时使用 |

compose 额外变量（写入 `deploy/.env`）：`POSTGRES_USER/PASSWORD/DB`、`REDIS_PORT`、`WEB_PORT`、`GOPROXY`（受限网络可指向国内镜像）。

## API 概览

### 对话协议（平台 API Key）

Chat Completions 和 Responses 使用 `Authorization: Bearer sk-...`；Messages 也接受 Anthropic SDK 的 `X-Api-Key: sk-...`。同时提供两个头时优先使用 Authorization。客户端的密钥只用于平台鉴权，上游请求使用渠道配置的密钥。

| 方法 | 路径 | 说明 |
|------|------|------|
| POST | `/v1/chat/completions` | Chat Completions（SSE 流式 / 非流式），按 token 计费 |
| POST | `/v1/messages` | Anthropic Messages（SSE 流式 / 非流式），使用相同路由与计费流程 |
| POST | `/v1/responses` | Responses（SSE 流式 / 非流式），使用相同路由与计费流程 |
| GET | `/v1/models` | 当前 Key 可用的平台模型列表 |

供应商和渠道管理 API 的 `protocol` 可选 `chat_completions`、`anthropic_messages`、`responses`。供应商默认 `chat_completions`，渠道空串表示动态继承供应商默认值。更新时省略 `protocol` 保留原配置；供应商显式空串恢复 Chat 默认，渠道显式空串取消覆盖。迁移 `0004_upstream_protocols` 为旧数据补齐默认值，`adapter` 字段继续用于选择供应商适配器。

Base URL 可填写域名根地址（自动补 `/v1`）、带版本及代理前缀的地址（如 `/compatible-mode/v1`），或完整的 `/chat/completions`、`/messages`、`/responses` 端点；完整端点按所选协议替换末尾路径。

跨协议支持常用文本、图片、系统指令、函数工具定义/调用/结果、输出限制和用量。无法等价转换的特性会在冻结前拒绝或跳过不兼容渠道，不会静默丢失；例如 `n > 1` 仅支持原生 Chat，依赖 `previous_response_id` 的请求只能路由到原生 Responses。Chat/Responses 转 Messages 时未指定输出上限会使用 `max_tokens=4096`。当前只提供以上同步 POST 入口，`background:true` 会被拒绝；未提供 Responses 的查询、删除等存储接口。

精确计量要求上游提供完整、合法的输入和输出计数；缺失时按内容估算。SSE 在首个响应帧交付前可故障转移，交付后遇错或缺少正式终止事件会停止并按已接收内容结算，不会补发成功结束事件。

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
| M4 | 部署上线（HTTPS、备份、E2E 冒烟、运维手册） | ✅（见 [docs/deployment.md](docs/deployment.md)） |

## 安全说明

- `deploy/.env` 含真实密钥，已被 `.gitignore` 排除，**严禁提交**
- 上游供应商 Key 以 AES 加密落库，日志不落敏感信息
- 生产部署建议：Nginx 终止 TLS（acme.sh/certbot）、PostgreSQL/Redis 不暴露公网
