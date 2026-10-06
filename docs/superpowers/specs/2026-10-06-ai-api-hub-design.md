# ai-api-hub 开发文档 — 国内 AI 供应商聚合转售平台

- 日期：2026-10-06
- 状态：待审查
- 方案：全自研（Go 后端 + Vue3 前端）

---

## 1. 项目概述

### 1.1 业务定位

将国内主流 AI 供应商的 API 聚合到统一平台，运营者作为**二级分销商**从上游拿低价额度，加价转售给下游客户赚取差价。平台负责：统一接入入口、按 token 计量扣费、客户与 Key 管理、充值收款、用量与利润统计。

### 1.2 范围

**一期（本文档）：**

| 能力 | 说明 |
|------|------|
| 供应商聚合 | DeepSeek、通义千问、Kimi、智谱 GLM、豆包、MiniMax、文心一言、腾讯混元、讯飞星火（≥6 家优先接入） |
| 统一入口 | OpenAI 兼容协议（`/v1/chat/completions`、`/v1/embeddings`、`/v1/models`），客户用任意 OpenAI SDK 直接切换 |
| 客户体系 | 开放注册 + 邀请码/人工审核；登录、个人面板 |
| API Key | 客户自助签发/吊销平台 Key（`sk-` 前缀） |
| 计费 | 预充值余额，按 token 用量实时扣费，每模型可设进货价/销售价（即差价） |
| 收款 | 手动转账（客户提交凭证，管理员后台确认到账） |
| 管理后台 | 渠道管理、模型上下架与定价、用户管理、订单确认、邀请码、公告、用量/收入/利润报表 |
| 限流 | 按 Key 的并发与速率限制 |

**二期（不在本期）：** 多级分销佣金体系、套餐/月卡、支付宝官方支付、海外供应商。

### 1.3 成功标准

- 客户用 OpenAI SDK 改一行 base_url + key 即可调用全部接入模型
- 流式与非流式调用的 token 扣费误差 ≤ 估算兜底场景的合理范围（优先精确 usage）
- 余额永不为负（原子扣款保证）
- 管理员可清晰看到每笔调用的成本、售价、利润

---

## 2. 总体架构

### 2.1 架构风格与 DI（已定）

- **架构：简洁分层** — `handler → service → repository` 三层 + `provider`（供应商适配）、`billing`（计费）领域包；不过度抽象、接口仅在需要测试替换处定义。适合单人/小团队维护。
- **依赖注入：手工构造器注入** — `NewXxx(deps...)` 逐层组装，零 DI 框架依赖。
- **配置：12-factor 环境变量**（`DATABASE_URL`、`REDIS_ADDR`、`JWT_SECRET`、`ENCRYPT_KEY`、`PORT` 等）。

### 2.2 技术栈

| 层 | 选型 | 说明 |
|----|------|------|
| 语言 | Go ≥ 1.22 | 单二进制部署、并发模型适合网关 |
| Web 框架 | Gin | 中间件生态成熟，SSE 转发直接用 `http.Flusher` |
| 数据库 | PostgreSQL 16 | `pgx` 驱动 + 手写 SQL（计费关键路径用原子 UPDATE，不引入 ORM） |
| 缓存 | Redis 7 + `go-redis/v9` | 限流令牌桶、Key→用户缓存、登录会话 |
| 密码哈希 | `golang.org/x/crypto/argon2` | argon2id |
| JWT | `golang-jwt/jwt/v5` | HS256，访问令牌 24h |
| 前端 | Vue 3 + Element Plus + Vite | 管理后台与用户面板（单页应用，构建产物由 Nginx 托管） |
| 部署 | Docker Compose + Nginx | 国内云服务器，HTTPS（acme.sh/certbot） |
| 日志 | `log/slog` JSON 结构化日志 | 输出 stdout，容器采集 |

### 2.3 请求链路

```
客户端 (OpenAI SDK, sk-平台Key)
   │ HTTPS
Nginx（TLS 终止 / 反代 / 前端静态资源）
   │
Go 网关（Gin 单进程，可多实例）
   ├─ 鉴权中间件：Key → 用户/余额校验（Redis 缓存，未命中查库）
   ├─ 模型路由：model → 选渠道（权重/优先级 + 故障转移链）
   ├─ 流式代理：SSE 透传 + usage 捕获
   ├─ 计费引擎：预估校验 → 转发 → 精确结算 → 扣款 → 流水
   └─ 业务 API：用户面板 / 管理后台（同进程路由组 /api/*）
   │
供应商适配层（每家一个 Adapter：base_url + 加密Key + 模型映射 + 协议差异）
   │
上游供应商 API（DeepSeek / 通义 / Kimi / 智谱 / 豆包 / …）

存储：PostgreSQL（业务数据） · Redis（限流/缓存/会话）
```

### 2.4 Go 项目结构

```
ai-api-hub/
├── cmd/
│   ├── server/main.go          # 主服务入口：装配、启动、优雅退出
│   └── migrate/main.go         # 数据库迁移（一次性命令）
├── internal/
│   ├── config/                 # 环境变量加载与校验
│   ├── handler/                # HTTP 层（Gin handler + 中间件）
│   │   ├── openai/             # 对外 /v1/* OpenAI 兼容接口
│   │   ├── user/               # 用户面板 /api/user/*、/api/auth/*
│   │   ├── admin/              # 管理后台 /api/admin/*
│   │   └── middleware/         # 鉴权、限流、日志、IP 白名单
│   ├── service/                # 业务逻辑层
│   │   ├── auth/               # 注册（邀请码/审核）、登录、JWT
│   │   ├── apikey/             # 平台 Key 签发/吊销
│   │   ├── order/              # 充值订单（创建/确认/拒绝）
│   │   └── stats/              # 用量/收入/利润聚合查询
│   ├── gateway/                # 网关核心
│   │   ├── proxy.go            # 请求解析、SSE 流式/非流式转发
│   │   ├── router.go           # 模型 → 渠道选择与故障转移
│   │   └── usage.go            # usage 捕获与 token 估算兜底
│   ├── provider/               # 供应商适配层
│   │   ├── provider.go         # Adapter 接口 + 注册表
│   │   ├── openaicompat/       # OpenAI 兼容通用适配（覆盖国内多数厂商）
│   │   └── <各厂商>/           # 非兼容协议的厂商单独实现
│   ├── billing/                # 计费引擎
│   │   ├── price.go            # 定价查询（进货价/销售价）
│   │   ├── meter.go            # 预估、结算、原子扣款
│   │   └── ledger.go           # 余额流水记账
│   ├── repo/                   # 数据访问（pgx，手写 SQL）
│   │   ├── user.go  apikey.go  channel.go  price.go
│   │   ├── order.go  transaction.go  usagelog.go  invite.go
│   ├── crypto/                 # AES-256-GCM 渠道 Key 加解密
│   └── database/               # 连接池、迁移执行
├── web/                        # Vue3 前端（vite build → dist 由 Nginx 托管）
├── migrations/                 # SQL 迁移文件（0001_init.sql …）
├── deploy/
│   ├── docker-compose.yml
│   ├── nginx.conf
│   └── .env.example
├── Makefile                    # build / run / test / migrate / lint
├── .golangci.yml
├── go.mod  go.sum
└── docs/
```

---

## 3. 模块设计

### 3.1 网关模块（internal/gateway）

**职责**：接收 `/v1/*` 请求 → 鉴权 → 路由 → 转发 → 捕获用量 → 交给计费结算。

**关键点：**

1. **请求解析**：读取 body 得 `model`、`stream`；流式请求注入 `stream_options: {"include_usage": true}`（客户端未设置时），用于拿到供应商返回的精确 usage。
2. **鉴权**：`Authorization: Bearer sk-xxx` → 查 Redis `key:{sha256}` → 用户 ID/状态/余额；缓存 TTL 60s，签发/吊销时主动失效。余额不足直接 `402` 拒绝（余额 > 0 且 ≥ 预估最小成本才放行）。
3. **流式转发**（SSE）：
   - 上游请求复用 `http.Transport` 连接池；逐 chunk 读取 → 写回客户端并 `Flush()`。
   - 解析 SSE 事件：遇到 `usage` 字段（通常在 `chat.completion.chunk` 最后一个 chunk 或 `data: [DONE]` 前）记录精确 tokens。
   - 上游响应一旦开始转发，不可重试（客户端已收到部分数据）。
   - 客户端断开时通过 `context` 取消上游请求，及时止损。
4. **非流式转发**：读全量响应 → 解析 JSON 取 `usage` → 结算。失败可进入故障转移重试。
5. **超时**：上游连接超时 10s；流式整体超时可配（默认 300s）；每次外部调用必须带 `context.WithTimeout`。
6. **token 估算兜底**：供应商未返回 usage 时按固定规则估算——**中文字符按 1 token/字，其余字符按 4 字符/token**，对 prompt 与 completion 分别估算后代入销售价结算，`usage_source=estimated` 标记该笔记录。估算只用于无法拿到精确值的场景，报表中与精确计费分开统计。

### 3.2 渠道路由与故障转移（gateway/router.go）

- 渠道表按 `model → [channel…]` 查询，过滤 `status=enabled`，按 `priority ASC, weight DESC` 排序（权重做随机灰度）。
- **非流式**请求遇 `429/5xx/连接失败/超时` → 切换下一渠道重试，最多 3 个渠道，每个渠道独立超时。
- **流式**请求仅在"上游未开始返回响应"阶段可切换；已开始透传则终止并按实际用量结算。
- 所有渠道连续失败 → 返回上游聚合错误（OpenAI 格式 `{"error": {...}}`），记 `usage_logs.status=error`。

### 3.3 供应商适配层（internal/provider）

```go
// Adapter 是唯一需要为厂商定制的地方
type Adapter interface {
    Name() string
    // 构建上游请求：可改写 model（平台模型名 → 上游模型名）、注入协议差异
    BuildRequest(ctx context.Context, in *UpstreamRequest, ch *Channel) (*http.Request, error)
    // 解析上游响应中的用量（非流式）
    ParseUsage(resp *http.Response) (*Usage, error)
}
```

- 国内主流厂商均提供 **OpenAI 兼容端点**，`openaicompat` 通用适配覆盖 base_url + key + 模型改写即可，接入一家新厂商 ≈ 插一条渠道配置 + 可选模型名映射。
- 协议有差异的厂商（如需特殊 header、响应格式不同）在 `provider/<name>` 单独实现。
- **模型映射**：`channel_models.platform_model → upstream_model`（例：平台 `qwen-max` → 上游 `qwen-max-2025`），渠道级配置，后台可改。

### 3.4 计费引擎（internal/billing）

**定价模型**（`model_prices` 表，每模型一行）：

- `input_cost / output_cost`：**进货价**（你从上游实际支付的成本）
- `input_sale / output_sale`：**销售价**（向客户收取）
- 单位统一为 **元 / 百万 tokens**；利润 = 销售价 − 进货价

**计费时序（一次调用）：**

```
1. 预校验：余额 balance ≥ 该模型最低预估成本（否则 402）
2. 转发上游，捕获 usage（精确或估算）
3. 结算：
   cost = prompt_tokens × input_sale/1e6 + completion_tokens × output_sale/1e6
   上游成本 upstream_cost = 同公式代入 *_cost
4. 原子扣款（PostgreSQL 单语句，天然防超扣/并发重复扣）：
   UPDATE users SET balance = balance - $cost
    WHERE id = $uid AND balance >= $cost;
   -- 影响行数 = 0 → 记欠费日志（仅极端竞态出现），不做负余额
5. 写 usage_logs（tokens、cost、upstream_cost、profit、渠道、延迟）
6. 写 transactions（type=consume, amount=-cost, balance_after=新余额）
```

- 非流式在响应返回后同步完成；流式在 `[DONE]` 后完成（或客户端中途断开按已收 tokens 结算）。
- 扣款失败/超时必须返回错误，**不允许"先服务后补扣"无限挂账**。

### 3.5 用户与 Key 模块（internal/service/auth、apikey）

- **注册**：`username + password + invite_code`；邀请码有效则直接 `status=active`，无邀请码则 `status=pending` 等管理员审核。初始余额 0。
- **登录**：argon2 校验 → 签发 JWT（24h，`{uid, role}`）→ Redis 记在线会话（可后台踢出）。
- **平台 Key**：`sk-` + 48 位随机 hex（`crypto/rand`）；库中存 **SHA-256 哈希 + 前缀明文**（`sk-ab12…f9`，列表展示用），全量 Key 仅签发时返回一次。支持命名、启用/吊销、单 Key 并发限制。
- **角色**：`user` / `admin`，管理路由组按 role 拒绝。

### 3.6 订单模块（充值收款）

```
客户：创建订单(金额) → 上传转账截图/填备注 → status=pending
管理员：列表查看凭证 → 确认(confirm) / 拒绝(reject, 填原因)
confirm 时同一事务内：orders.status=confirmed + users.balance += amount + transactions 写 type=recharge
```

- 订单号：`YYYYMMDDHHmmss + 随机 4 位`，幂等确认（重复点确认不重复入账，靠 `WHERE status='pending'` 原子更新）。

### 3.7 统计报表（internal/service/stats）

- **今日概览**：调用次数、总 tokens、客户消费（收入）、上游成本、利润。
- **维度聚合**：按模型 / 按用户 / 按渠道 / 按小时，直接 SQL `GROUP BY`（`usage_logs` 按天预聚合可作二期优化，一期单表索引查询足够）。
- **用户侧**：我的用量趋势、余额变动、Key 维度统计。

---

## 4. 数据库设计（PostgreSQL）

> 迁移文件按序号管理（`migrations/0001_init.sql`…），`cmd/migrate` 执行。

### 4.1 users

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| username | varchar(64) UNIQUE NOT NULL | |
| password_hash | text NOT NULL | argon2id |
| role | varchar(16) NOT NULL DEFAULT 'user' | user / admin |
| status | varchar(16) NOT NULL DEFAULT 'pending' | pending / active / disabled |
| balance | numeric(18,6) NOT NULL DEFAULT 0 | 余额（元），约束 ≥ 0 |
| invited_by | bigint NULL | 邀请人（注册用的邀请码归属者） |
| remark | text NULL | 管理员备注 |
| created_at / updated_at | timestamptz | |

索引：`username` 唯一；`status`。

### 4.2 api_keys

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| user_id | bigint FK→users | |
| name | varchar(64) | 备注名 |
| key_prefix | varchar(12) NOT NULL | 展示用，如 `sk-ab12cd` |
| key_hash | varchar(64) UNIQUE NOT NULL | 全量 key 的 SHA-256 hex |
| status | varchar(16) DEFAULT 'enabled' | enabled / disabled |
| concurrency_limit | int NULL | 单 Key 并发上限（NULL=用全局默认） |
| last_used_at | timestamptz NULL | |
| created_at | timestamptz | |

### 4.3 invites（邀请码）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| code | varchar(32) UNIQUE NOT NULL | |
| max_uses | int NOT NULL DEFAULT 1 | |
| used_count | int NOT NULL DEFAULT 0 | |
| status | varchar(16) DEFAULT 'active' | active / disabled |
| created_by | bigint FK→users | 一般为管理员 |
| created_at | timestamptz | |

### 4.4 channels（供应商渠道）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| name | varchar(64) | 如 "DeepSeek-官方" |
| provider | varchar(32) | deepseek / qwen / kimi / zhipu / doubao / minimax / ernie / hunyuan / spark / openai-compat |
| base_url | varchar(255) NOT NULL | 上游端点 |
| api_key_encrypted | text NOT NULL | AES-256-GCM 密文（nonce+ct，base64） |
| weight | int NOT NULL DEFAULT 100 | 权重（同优先级分流） |
| priority | int NOT NULL DEFAULT 100 | 越小越优先 |
| status | varchar(16) DEFAULT 'enabled' | enabled / disabled |
| created_at / updated_at | timestamptz | |

### 4.5 channel_models（渠道可用模型与映射）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| channel_id | bigint FK→channels | |
| platform_model | varchar(128) NOT NULL | 对客模型名（如 `deepseek-chat`） |
| upstream_model | varchar(128) NOT NULL | 实际请求上游的模型名 |
| enabled | boolean DEFAULT true | |

UNIQUE(`channel_id`, `platform_model`)；索引 `platform_model`（路由查询关键路径）。

### 4.6 model_prices（定价 = 差价核心）

| 字段 | 类型 | 说明 |
|------|------|------|
| model_name | varchar(128) PK | 平台模型名 |
| provider | varchar(32) | |
| input_cost | numeric(12,6) NOT NULL | 进货价 元/百万tokens |
| output_cost | numeric(12,6) NOT NULL | |
| input_sale | numeric(12,6) NOT NULL | 销售价 元/百万tokens |
| output_sale | numeric(12,6) NOT NULL | |
| status | varchar(16) DEFAULT 'on' | on=可调用 / off=下架 |
| updated_at | timestamptz | |

约束：`input_sale ≥ input_cost`、`output_sale ≥ output_cost`（数据库 CHECK，防配置失误亏卖；管理员可申请强改时先放开此约束——默认保留）。

### 4.7 orders（充值订单）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| order_no | varchar(32) UNIQUE NOT NULL | |
| user_id | bigint FK→users | |
| amount | numeric(18,6) NOT NULL | 充值金额（元），> 0 |
| payment_method | varchar(16) DEFAULT 'manual' | manual / alipay（二期） |
| status | varchar(16) DEFAULT 'pending' | pending / confirmed / rejected |
| proof_image_url | varchar(255) NULL | 转账凭证图片（存本地 uploads/ 或对象存储） |
| contact_remark | varchar(255) NULL | 客户填写的转账备注/尾号 |
| reject_reason | varchar(255) NULL | |
| confirmed_by | bigint NULL | 管理员 id |
| confirmed_at | timestamptz NULL | |
| created_at | timestamptz | |

### 4.8 transactions（余额流水，只增不改）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| user_id | bigint FK→users | |
| order_id | bigint NULL FK→orders | 充值时关联 |
| usage_log_id | bigint NULL | 消费时关联 |
| type | varchar(16) NOT NULL | recharge / consume / adjust / refund |
| amount | numeric(18,6) NOT NULL | 带符号：充值 +，消费 − |
| balance_after | numeric(18,6) NOT NULL | 该笔之后余额（对账依据） |
| remark | varchar(255) NULL | |
| created_at | timestamptz | |

索引：`(user_id, created_at DESC)`。

### 4.9 usage_logs（调用明细 = 成本/利润原始数据）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| user_id / api_key_id / channel_id | bigint | |
| model | varchar(128) | 平台模型名 |
| prompt_tokens / completion_tokens | int | |
| usage_source | varchar(16) | precise / estimated |
| cost | numeric(18,8) | 向客户收的钱 |
| upstream_cost | numeric(18,8) | 上游成本 |
| profit | numeric(18,8) | = cost − upstream_cost |
| status | varchar(16) | ok / error |
| error_msg | varchar(512) NULL | |
| latency_ms | int | |
| created_at | timestamptz | |

索引：`(created_at)`、`(user_id, created_at)`、`(model, created_at)`。数据量大后按月分区（一期不分区）。

### 4.10 announcements、settings

- `announcements(id, title, content, level[normal/important], status, created_at)`
- `settings(key varchar PK, value text, updated_at)` — 站点名、注册开关、全局限流默认值等。

---

## 5. API 设计

统一响应包裹：业务错误 `{"error": {"message": "...", "type": "invalid_request_error"}}`（OpenAI 兼容）；面板/后台 `{"code": 0, "data": ...}`。

### 5.1 对外 OpenAI 兼容接口（鉴权：`Bearer sk-`）

| 方法 | 路径 | 说明 |
|------|------|------|
| POST | `/v1/chat/completions` | 流式/非流式，核心接口 |
| POST | `/v1/embeddings` | 向量（接入支持的供应商） |
| GET | `/v1/models` | 返回平台在售且用户可用的模型列表 |

### 5.2 认证与用户面板（鉴权：JWT，`/api/auth` 免登录）

| 方法 | 路径 | 说明 |
|------|------|------|
| POST | `/api/auth/register` | `{username,password,invite_code?}` → active 或 pending |
| POST | `/api/auth/login` | → `{token, user}` |
| GET | `/api/user/profile` | 资料 + 余额 |
| GET/POST | `/api/user/keys` | Key 列表 / 签发（返回全量 key 仅此一次） |
| DELETE | `/api/user/keys/:id` | 吊销 |
| GET | `/api/user/transactions` | 流水分页 |
| GET | `/api/user/usage?range=7d` | 用量趋势聚合 |
| GET/POST | `/api/user/orders` | 充值单列表 / 创建（multipart 上传凭证） |
| GET | `/api/announcements` | 公告 |

### 5.3 管理后台（鉴权：JWT + `role=admin`）

| 分组 | 路径（前缀 `/api/admin`） | 说明 |
|------|------|------|
| 渠道 | `GET/POST/PUT/DELETE /channels`、`POST /channels/:id/test` | CRUD + 连通性测试（发一条 1-token 请求） |
| 模型 | `GET/POST/PUT /channel-models` | 渠道模型映射 |
| 定价 | `GET/PUT /prices`、`POST /prices/import` | 定价 CRUD（JSON 批量导入） |
| 用户 | `GET /users`、`PUT /users/:id` | 搜索、改余额（adjust 流水）、启用/禁用/审核 |
| 订单 | `GET /orders`、`POST /orders/:id/confirm`、`/reject` | 确认/拒绝充值 |
| 邀请码 | `GET/POST/DELETE /invites` | 批量生成 |
| 统计 | `GET /stats/overview?date=`、`/stats/by-model`、`/stats/by-user`、`/stats/trend` | 概览与聚合 |
| 公告 | `GET/POST/PUT/DELETE /announcements` | |

### 5.4 限流（Redis 令牌桶）

- 维度：每 API Key；参数（settings 可调）：默认 `60 req/min`、并发 `5`。
- 超限返回 HTTP 429 + `Retry-After`，OpenAI 格式错误体。

---

## 6. 安全设计

| 项 | 方案 |
|----|------|
| 渠道 Key | AES-256-GCM，密文存库；主密钥来自 `ENCRYPT_KEY` 环境变量；仅网关运行时解密进内存 |
| 平台 Key | `crypto/rand` 生成，库中只存 SHA-256；明文仅签发时返回一次 |
| 用户密码 | argon2id（memory 64MB, threads 4, time 3） |
| 会话 | JWT HS256（`JWT_SECRET` 随机 64 字节），24h 过期；Redis 黑名单支持踢出 |
| SQL | 全部参数化查询（pgx），无字符串拼接 |
| 超扣 | 单语句条件更新原子扣款；余额列 `CHECK (balance >= 0)` 双保险 |
| 限流 | Redis 令牌桶按 Key；管理接口另加 IP 白名单（settings 配置） |
| 上传 | 充值凭证限定 image/*、≤5MB、重命名为随机文件名、存 uploads/（Nginx 不对该目录开执行） |
| 依赖 | `govulncheck ./...` 进 CI；`golangci-lint` 全量 |
| 传输 | 全站 HTTPS；上游请求校验 TLS |

---

## 7. 部署方案

```yaml
# deploy/docker-compose.yml 服务清单
services:
  postgres:  postgres:16-alpine   # 卷：pgdata；每日 pg_dump 定时任务
  redis:     redis:7-alpine       # appendonly yes
  gateway:   ./Dockerfile (Go 多阶段构建)  # env 注入 DATABASE_URL/REDIS_ADDR/JWT_SECRET/ENCRYPT_KEY
  web:       nginx:alpine         # 托管 web/dist 静态 + 反代 /v1、/api → gateway
```

- **服务器**：国内云（阿里云/腾讯云）2C4G 起步；域名备案 + HTTPS（acme.sh 自动续期）。
- **Nginx**：`client_max_body_size 10m`；`/v1/`、`/api/` 反代 gateway；SSE 需 `proxy_buffering off`、`proxy_read_timeout 3600s`。
- **日志**：slog JSON → stdout，宿主 logrotate 或 Loki 采集（可选）。
- **备份**：cron 每日 `pg_dump` 保留 7 天到对象存储。
- **升级**：`docker compose build && up -d` 滚动重启；迁移先行（`cmd/migrate`）。

---

## 8. 测试策略

| 层 | 手段 |
|----|------|
| 单元测试 | 计费计算（precise/estimated 两种路径）、余额边界（恰好等于成本/差 1 分）、渠道路由排序、邀请码消费并发 |
| 集成测试 | testcontainers 起 Postgres/Redis；注册→签 key→mock 上游转发→扣费→流水对账全链路 |
| 上游 mock | `httptest.Server` 模拟供应商：SSE 带/不带 usage、429、5xx、慢响应，验证故障转移与兜底估算 |
| E2E 冒烟 | 上线前用真实供应商小额 key 跑通流式/非流式各一次，核对扣费与上游账单 |
| 前端 | 构建通过 + 关键路径手测（Vitest 组件测试可选） |
| CI | GitHub Actions / Gitee Go 流水线：`gofmt` + `golangci-lint` + `go test ./...` + `govulncheck` |

---

## 9. 里程碑计划表

| 里程碑 | 内容 | 交付物 | 预估（一人全职） |
|--------|------|--------|------------------|
| **M1 项目骨架与账号体系** | Go 项目初始化（布局/Makefile/lint/CI）、配置与迁移框架、users/invites/api_keys 表与 repo、注册（邀请码/审核）登录 JWT、Key 签发吊销、用户面板前端（登录/注册/Key 管理） | 可登录的空壳站点，Key 可签发 | 3–4 天 |
| **M2 网关与计费核心** | `/v1/chat/completions` 流式+非流式、鉴权中间件与 Redis 缓存、渠道/模型/定价表、openaicompat 适配 + ≥6 家真实渠道接入、计费引擎（预校验/结算/原子扣款/流水）、usage 捕获与估算兜底、限流、渠道故障转移 | 真实调用可扣费、余额不为负 | 5–7 天 |
| **M3 后台与收款** | 管理端登录与权限、渠道 CRUD+连通测试、定价管理、用户管理/审核、充值订单确认、邀请码管理、公告、统计报表（概览/按模型/按用户/利润）、用户面板用量页 | 管理员可完整运营 | 4–5 天 |
| **M4 部署与上线** | Docker Compose、Nginx+HTTPS、备份脚本、E2E 冒烟与真实账单核对、运维文档（README/部署手册） | 正式对外可用 | 2–3 天 |

**合计：约 14–19 个工作日。** 每个里程碑结束跑一次全量测试 + lint，打 tag。详细任务分解见后续实现计划（writing-plans）。

---

## 10. 风险与对策

| 风险 | 对策 |
|------|------|
| 供应商不返回精确 usage（流式） | `include_usage` 注入 + 字符估算兜底，`usage_source` 标记，报表可区分 |
| 流式中途断开导致少扣费 | 断开即取消上游并按已收内容估算结算；单日亏损上限靠余额预校验兜底 |
| 配置定价失误（售价 < 进价） | 数据库 CHECK 约束 + 后台录入校验 + 日利润报表巡检 |
| 供应商协议变更 | 差异全部收敛在 provider 适配层，改一处不动网关 |
| 恶意刷 Key | 余额预校验 + 令牌桶限流 + 单 Key 并发上限 |
| 管理员账号被盗 | JWT 短期 + 后台 IP 白名单（可配）+ 登录失败锁定 |
| 数据量增长拖慢统计 | usage_logs 按月分区（二期）、日报表预聚合 |

---

## 11. 二期展望（仅记录，不实现）

- 多级分销：`referrals` 关系表 + 佣金比例配置 + 按下级流水结算（`transactions` 增加 `type=commission`）
- 套餐/月卡：`plans` 表 + 额度周期重置
- 支付宝官方支付：当面付/网页支付回调自动入账（`payment_method=alipay` 走自动 confirm）
- 海外供应商：接入 OpenAI/Anthropic 官方或合规中转
