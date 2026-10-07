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
| 计费 | 预充值余额，按 token 用量实时扣费；销售价按模型、进货价按渠道，逐笔固化利润；支持**特定模型 × 特定时段的计费倍率**（如晚高峰翻倍） |
| 收款 | 手动转账（客户提交凭证，管理员后台确认到账） |
| 管理后台 | 供应商管理、渠道管理、模型管理（总览/上下架）、定价与时段倍率、用户管理、订单确认、邀请码、公告、用量/收入/利润报表 |
| 调用记录 | 每次调用落库一条：平台模型、供应商与上游模型、渠道尝试轨迹（含失败的切换尝试）、tokens、成本/利润、结算状态——管理端可按供应商/渠道/Key 检索，对客只展示平台模型 |
| 并发/限流 | 按 Key 的并发与速率限制、可选消费限额与模型白名单（交付他人调用的 Key 可单独设限） |

**一期明确不做（写入范围，防止实现时蔓延）：** 图片/音频生成接口（`/v1/images/*`、`/v1/audio/*`）、按次计费与阶梯价、优惠券/充值赠送、发票、用户分组差异化定价、邮件/短信通知（一期用面板站内提示代替）。

**二期（不在本期）：** 多级分销佣金体系、套餐/月卡、支付宝官方支付、海外供应商、图片/音频生成转售、优惠券与充值赠送、订单退款流程、邮件/短信通知与邮箱找回密码。

### 1.3 成功标准

- 客户用 OpenAI SDK 改一行 base_url + key 即可调用全部接入模型
- 流式与非流式调用的 token 扣费误差 ≤ 估算兜底场景的合理范围（优先精确 usage）
- 余额永不为负（原子扣款保证；结算失败单独标记追缴，不体现为负余额）
- 管理员可清晰看到每笔调用的成本、售价、利润
- 任一上游故障时，已配多渠道的模型自动切换到其他供应商的同一模型，客户无感（流式已开始透传除外）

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
│   │   ├── price.go            # 定价查询（进货价/销售价/时段倍率命中）
│   │   ├── meter.go            # 预估、结算、原子扣款
│   │   └── ledger.go           # 余额流水记账
│   ├── apperr/                 # 统一错误类型、错误码表（全站共享，见 5.0）
│   ├── repo/                   # 数据访问（pgx，手写 SQL）
│   │   ├── user.go  apikey.go  channel.go  provider.go  price.go
│   │   ├── order.go  transaction.go  usagelog.go  invite.go  model.go
│   ├── scheduler/              # 后台定时任务：渠道健康巡检、上游余额检查、订单超时、冻结清理（见 3.8）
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

### 2.5 前端设计（web/）

- **技术**：Vue3 + Vite + Element Plus + Pinia + Vue Router；JWT 存 `localStorage`，axios 拦截器统一处理 `{code, message, data}` 包裹：`code !== 0` → 按 message 弹错；`40100` → 跳登录；`40300` → 提示账号状态。
- **用户端页面**：`/login`、`/register`（邀请码 + 协议勾选）、`/console`（页头平台可用率与当前时段倍率，来自 `GET /api/status`；余额、今日用量与**调用成功率**（failed_calls 派生）、低余额告警横条、**可用 token 额度**——余额 ÷ 在售加权均价折算（输入/输出权重取近 7 日用量结构，默认 80%/20%；均价取当前在售模型售价的用量加权平均；近 7 日无用量时按默认 80%/20% 权重、各在售模型等权），随余额变化实时联动）、`/keys`（含各项 Key 限制配置）、`/usage`（趋势 + 请求明细，状态三态：成功 / 失败 / 重试（`retry_count>1` 且成功））、`/prices`（价格表：token 单价（元 / 百万 token 用量）+ 模型说明 + **每元可用 token 折算**（1 ÷ 单价，随价实时更新）+ 时段倍率提示）、`/orders`（充值 + 凭证上传）、`/transactions`、`/announcements`、`/profile`（改密码）、**`/docs`（快速开始：base_url、示例代码、Key 使用与限额说明，交付 Key 时直接发此页给对方；前端静态内容，无接口）**。
- **管理端页面**（`/admin/*`，路由守卫校验 `role=admin`）：`/admin/dashboard`（今日概览 + 告警条）、**`/admin/providers`（供应商列表与详情）**、`/admin/channels`（含**「渠道模型映射与进货价」卡片**——upstream_model 映射与进货价在此维护）、**`/admin/models`（模型总览 + 上下架 + 单渠道警告）**、`/admin/prices`、`/admin/users`、`/admin/orders`、`/admin/invites`、`/admin/announcements`、`/admin/stats`、`/admin/requests`（调用检索：平台模型↔上游模型对照 + 尝试轨迹 + 逐笔计费明细）、`/admin/alerts`（告警列表）、`/admin/settings`、`/admin/audit-logs`、`/admin/settlements`（欠费列表）。
- 前端构建产物由 Nginx 与 API 同源托管，不开 CORS；`web/` 下按 `views/user`、`views/admin`、`api/`、`stores/` 组织。

---

## 3. 模块设计

### 3.1 网关模块（internal/gateway）

**职责**：接收 `/v1/*` 请求 → 鉴权 → 路由 → 转发 → 捕获用量 → 交给计费结算。

**关键点：**

1. **请求解析**：读取 body 得 `model`、`stream`；流式请求注入 `stream_options: {"include_usage": true}`（客户端未设置时），用于拿到供应商返回的精确 usage。
2. **鉴权与预扣冻结**：`Authorization: Bearer sk-xxx` → 查 Redis `key:{sha256}` → 用户 ID/状态/余额；缓存 TTL 60s，Key 签发/吊销、用户禁用、限制变更时主动失效。鉴权同时执行 Key 校验链（状态/过期/IP 白名单，见 3.5）。放行条件：`balance − frozen ≥ 预估成本` 且未超该 Key 当日消费限额，其中 `frozen` 是该用户在 Redis 的并发冻结额（`INCRBY frozen:{uid}` 原子累加，TTL 10 分钟兜底，结算完成/请求失败时 `DECRBY` 释放），不满足直接 `402`。**预估成本公式**：`max(输入 tokens 估算, 1024) × input_sale/1e6 + (max_tokens 或默认 4096) × output_sale/1e6`（**embeddings 无输出项**，预估 = `max(输入估算, 1024) × input_sale/1e6`），**若当前时点命中时段倍率则整体 × m**（预估按高倍率算，防低估放行）。`frozen:{uid}` 每次 INCRBY 后立即 PEXPIRE 刷新 TTL（TTL 不随累加自动续期，长流式请求跨 TTL 会提前解冻）。
3. **流式转发**（SSE）：
   - 上游请求复用 `http.Transport` 连接池；逐 chunk 读取 → 写回客户端并 `Flush()`。
   - 解析 SSE 事件：遇到 `usage` 字段（通常在 `chat.completion.chunk` 最后一个 chunk 或 `data: [DONE]` 前）记录精确 tokens。
   - 上游响应一旦开始转发，不可重试（客户端已收到部分数据）。
   - 客户端断开时通过 `context` 取消上游请求，及时止损。
4. **非流式转发**：读全量响应 → 解析 JSON 取 `usage` → 结算。失败可进入故障转移重试。
5. **超时**：上游连接超时 10s；流式整体超时可配（默认 300s）；每次外部调用必须带 `context.WithTimeout`。
6. **token 估算兜底**：供应商未返回 usage 时按固定规则估算——**中文字符按 1 token/字，其余字符按 4 字符/token，图片输入按 500 token/张计入 prompt**（文本与图片分别估算后相加），对 prompt 与 completion 分别估算后代入销售价结算，`usage_source=estimated` 标记该笔记录。估算只用于无法拿到精确值的场景，报表中与精确计费分开统计。

### 3.2 渠道路由与故障转移（gateway/router.go）

**核心目标：任一上游出问题时，及时切到其他供应商提供的同一平台模型，客户无感。**

**路由前提（运营规范）**：每个在售 `platform_model` **至少配置 2 家供应商渠道**（`channel_models` 中同一 `platform_model` 多行、分属不同 channel），否则故障转移无从谈起——M2 验收标准之一；渠道配置页对"单渠道模型"给出警告提示。

**选路步骤：**

0. **模型合法性**：`model_prices` 中存在该模型且 `status=on`，否则直接 404 `model_not_found`（不进路由）。
1. 查 `model → [channel…]`，过滤：`channel_models.enabled=true`、渠道 `status=enabled`（排除 `disabled`/`auto_disabled`）、所属供应商 `status=active`（4.12 暂停合作直接排除）、**熔断中**的渠道。
2. 熔断过滤（Redis 运行态，不落库）：某渠道**连续失败 5 次或 1 分钟失败率 > 50%** → 熔断打开 60s，期间直接跳过（不用等它超时）；60s 后放一个探测请求（half-open），成功则关闭熔断，失败则再开 60s。熔断只影响"选择"，不影响已进行中的请求。
3. 排序与灰度：先按 `priority ASC` 分组；**同优先级内按 `weight` 加权随机**选首发渠道（而非确定性 `weight DESC` 排序——那只会永远命中最大权重，起不到灰度作用）；故障转移重试按剩余渠道依次进行，自动落到其他供应商的同名模型。
4. 命中渠道后带该渠道的 `upstream_model` 映射与 `timeout_ms` 发起请求。

**切换时机（及时性关键）：**

| 失败类型 | 动作 |
|----------|------|
| 连接失败 / DNS / TLS 错误 | **立即**切下一渠道（不等满超时） |
| 429 / 5xx | 立即切下一渠道，原渠道计一次失败（喂给熔断器） |
| 响应超时（渠道 `timeout_ms`） | 按渠道独立超时快速失败，切下一渠道 |
| 流式**已开始透传** | 不可切换（客户端已收到部分数据），终止并按实际用量结算 |
| 全部渠道失败 | 聚合错误返回（OpenAI 格式），记 `usage_logs.status=error`，渠道失败喂熔断器并触发告警 |

- 非流式最多试 3 个渠道（可配），流式仅在"上游未开始返回响应"阶段可切换。
- **错误请求的计费口径**：所有渠道失败/上游返回错误的请求，`usage_logs` 照记（`status=error`、`cost=0`、`settlement` 置空）但**不产生 transactions、不扣款**（只算渠道失败率与告警）；冻结额在此分支释放（见 3.4）。
- 每次切换打 slog WARN（含 model、失败渠道、切换到的渠道、request_id），供 3.8 巡检与告警统计；`usage_logs.channel_id` 记**实际使用**的渠道，保证按渠道的利润统计准确。
- **每次上游调用（含失败的尝试）都写入 `usage_logs.attempts`**：客户请求的平台模型、映射后的上游模型、每条被试渠道的结果与错误——一次请求一行主记录 + 完整尝试轨迹，平台侧与供应商侧的调用均可追溯。
- 熔断（秒级，Redis，管"及时"）与 `auto_disabled`（分钟级，管"止损"）分层：连续故障先熔断快速绕开，巡检确认持续故障后才落到 auto_disabled 并告警，恢复探测成功后自动回 `enabled` 并关闭熔断。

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

- 国内主流厂商均提供 **OpenAI 兼容端点**，`openaicompat` 通用适配覆盖 base_url + key + 模型改写即可。**接入一家新厂商 ≈ 建一条供应商记录（4.12，定 adapter 类型）→ 建渠道（填 base_url/Key）→ 挂渠道模型映射**，三步全在后台完成，不改代码（除非协议有差异需单独实现 adapter）。
- 协议有差异的厂商（如需特殊 header、响应格式不同）在 `provider/<name>` 单独实现，实现类与 `providers.adapter` 代码一一对应。
- **模型映射**：`channel_models.platform_model → upstream_model`（例：平台 `qwen-max` → 上游 `qwen-max-2025`），渠道级配置，后台可改；平台模型的总览与上下架见"模型管理"（5.3）。

### 3.4 计费引擎（internal/billing）

**定价模型**（两级：销售价按模型、进货价按渠道）：

- `model_prices`（每模型一行）：`input_sale / output_sale` **销售价**（向客户收取），单位统一 **元 / 百万 tokens**。
- `channel_models`（每渠道 × 模型一行）：`input_cost / output_cost` **进货价**（该渠道实际支付的成本）——同一模型从不同渠道拿货成本不同，成本必须按渠道记，否则渠道利润统计失真。
- `price_rules`（时段倍率，见 4.11）：**特定模型 × 特定时间段计费翻倍**——命中规则时 `sale_multiplier` 乘到销售价上（等价于 token 数翻倍），`cost_multiplier` 独立配置（上游不同时涨价则保持 1）。
- 利润 = 销售价 − 所用渠道的进货价，逐笔固化在 `usage_logs`（事后改价不影响历史记录）。

**时段倍率的计费规则：**

- **时点**：以**请求到达网关的时间**取命中规则；流式请求跨越时段边界不中途重算（一次调用只用一个倍率）。
- **命中**：同模型的生效时段不允许重叠（保存时校验），命中即用该倍率，无命中 = 1；规则支持每日时段（可跨零点，如 23:00–02:00）、可选星期几、可选生效日期区间。
- **缓存（多实例一致）**：规则存 **Redis**（TTL 30s + 管理端保存时主动 DEL），热路径读 Redis 未命中回源 DB——不可用"各进程常驻内存"，否则多实例下管理端只刷新到其中一台、倍率不同步。

**计费时序（一次调用）：**

```
1. 预校验 + 冻结：balance − frozen ≥ 预估成本（否则 402）；冻结额 INCRBY 进 Redis（TTL 10min）
   预估成本按当前命中的时段倍率代入（见 3.1）
2. 转发上游，捕获 usage（精确或估算）
3. 结算（金额统一四舍五入到 6 位小数，与 balance 精度一致，避免流水对账漂移）：
   m = 当前请求时点命中的 sale_multiplier（无命中 = 1）
   chat：        cost = round((prompt × input_sale + completion × output_sale) × m / 1e6, 6)
   embeddings：  cost = round(prompt × input_sale × m / 1e6, 6)   ← 无 completion 项
   upstream_cost = 同公式代入所用渠道的 *_cost × cost_multiplier
4. 原子扣款（PostgreSQL 单语句，天然防超扣/并发重复扣）：
   UPDATE users SET balance = balance - $cost
    WHERE id = $uid AND balance >= $cost;
   -- 影响行数 = 0 → 冻结窗口外的极端竞态：见下方"结算失败处理"
5. **扣款成功后才释放全额冻结**（DECRBY 整笔预估额）——顺序不可颠倒：
   先释放冻结会让并发请求在"balance 已减、frozen 已清"的窗口里误判放行；
   扣款失败分支同样必须释放冻结，否则冻结额泄漏占用后续预校验额度
6. 写 usage_logs（平台模型 + 上游模型 + provider_id + 尝试轨迹 attempts、tokens、cost、upstream_cost、profit、渠道、延迟、settlement、price_multiplier）——成功/失败/结算失败各形态必落库，见 4.9
7. 写 transactions（type=consume, amount=−cost, balance_after=新余额，remark=模型名；命中倍率 > 1 时为「模型 · ×m 规则名」，如 `qwen-max · ×2 晚高峰`——流水页与对账直接可读，免前端二次 join）
```

- **非流式先结算后交付**：步骤 4/6/7 在把上游响应**转发给客户端之前**完成——扣款失败则不返回结果，直接 402 `insufficient_quota`（`usage_logs` 记 `status=error`、`cost=0`、实际 `upstream_cost` 留痕作平台损失、`settlement` 置空），**非流式不存在欠费窗口**；流式在 `[DONE]` 后完成（或客户端中途断开按已收 tokens 结算），因数据已交付，扣款失败才走 `settlement=failed` 追缴。
- **原子性**：步骤 4、6、7（原子扣款、usage_logs、transactions）在**同一数据库事务**内完成——要么全成（记录与资金一致），要么全不成（事务回滚，走 settlement=failed 分支，仅 usage_logs 单独落库留证），不允许出现"扣了款没记录"或"有记录没扣款"。步骤 5 的 Redis 冻结释放（DECRBY）在**该事务提交后**执行（Redis 不参与 DB 事务；释放失败由 TTL 兜底 + 3.8 清理，不会永久泄漏）。
- **结算失败的既成事实处理**：流式响应已发给客户端、扣款失败时无法再向客户端追回错误 —— 此时 `usage_logs.settlement=failed` 标记、不写 transactions（balance 保持不为负），进管理端"欠费列表"由管理员追缴：`POST /settlements/:id/collect` 生成改余额流水（adjust，amount=−追缴额，`usage_log_id` 关联该欠费记录——流水页 request_id join 列随之有值，remark 自动带 req_…，幂等 `WHERE settlement='failed'`）并把该笔 `settlement` 置 `collected`；**余额不足以全额追缴时按当前余额尽力追缴**（amount = −min(cost, balance)，remark 注明「部分追缴 x/y」），状态仍置 collected，差额由管理员另行改余额或 `POST /settlements/:id/waive` 豁免（填理由 + 审计）——**追缴/豁免后该笔才离开欠费列表**，状态机闭环；同时打 ERROR 告警。**不允许"先服务后补扣"无限挂账**：欠费必须可查询、可追缴，而非只打一行日志。
- **欠费拦截（settings `arrears_block`，默认开）**：`settlement=failed` 即 `SET user_arrears:{uid} 1`（不设 TTL，作为硬门槛），collect / waive 成功后 `DEL`；网关鉴权链在余额预校验前检查该标志，命中且开关开 → `402`（message：账户存在欠费记录，请联系管理员处理），保证"欠费期间无法继续白嫖"；开关关则仅展示不限流。用户端 profile 以 `arrears: true` 同步该状态供横幅提示。
- 冻结机制与原子扣款是双保险：正常并发下几乎不会走到结算失败分支。

### 3.5 用户与 Key 模块（internal/service/auth、apikey）

- **注册**：`username + password + invite_code?` + 协议勾选；邀请码有效则直接 `status=active`，无邀请码则 `status=pending` 等管理员审核。初始余额 0。邀请码消费用单条原子 UPDATE 防并发超用：`UPDATE invites SET used_count = used_count + 1 WHERE code=$1 AND status='active' AND used_count < max_uses`（影响行数 = 0 → 40902 邀请码已用完），与建用户同一事务。
- **登录**：argon2 校验 → 签发 JWT（24h，`{uid, role}`）→ Redis 记在线会话（`session:{jti}` 同时 `SADD sessions:{uid}`；**业务中间件校验 JWT 签名后还核对 `session:{jti}` 存在**，登出/踢出立即生效——只签发不校验则踢出形同虚设；踢出 = 遍历 `sessions:{uid}` 逐个 DEL）；**登录失败计数存 Redis（按账号维度 `login_fail:{username}`），连续 5 次失败锁定 15 分钟**（阈值 settings 可调）。
- **修改密码**：校验旧密码 → 改密 → 该用户全部会话失效，需重新登录。
- **平台 Key**：`sk-` + 48 位随机 hex（`crypto/rand`）；库中存 **SHA-256 哈希 + 前缀明文**（`sk-ab12…f9`，列表展示用），全量 Key 仅签发时返回一次（丢失即吊销重签，无"再次查看"接口，防泄漏）。支持命名、启用/停用、各项限制（均可通过 `PUT /keys/:id` 修改）。**吊销 = 置 `status=revoked`（行保留、永不物理删除）**——`usage_logs.api_key_id` 归因与历史统计依赖该行，物理删除会产生悬空引用；revoked Key 调用即 401。
- **Key 交付他人调用的两种模式**：
  1. **推荐：一人一 Key** — 受让人自己注册（邀请码）→ 充值 → 自助签发自己的 Key，用量/流水各自可查、限额各自可控；
  2. **管理员代开户** — 管理端 `POST /users` 创建用户（代注册，默认 active）+ `POST /users/:id/keys` 代签 Key，全量 Key 由管理员复制交付对方；扣的是该用户余额。
  - 运营者也可把自己的 Key 直接给他人用（扣自己余额），但多人共用一个 Key 无法归因是谁在调——分发场景应坚持一人一 Key，`usage_logs.api_key_id` 已支持按 Key 归因统计。
- **Key 级限制（给他人调用时的关键防线）**：单 Key 可单独配置 —— 并发上限、速率（`rate_limit_rpm`）、**当日消费限额**（`daily_spend_limit`，防止对方刷爆余额）、**可调模型白名单**（`allowed_models`，如只开放 deepseek-chat）、**来源 IP 白名单**（`ip_whitelist`）、过期时间（`expires_at`）。
- **Key 校验链**（网关鉴权，任一不过即拒绝；`body.model` 在请求解析阶段已取出，故以下均可在转发前一次完成）：`key_hash` 查找 → `status=enabled` → 未过期 → IP 白名单 → 模型白名单（`allowed_models`）→ **欠费拦截（3.4 `user_arrears:{uid}`）** → 限流/并发 → 当日消费限额 + 冻结预校验。
- **角色**：`user` / `admin`，管理路由组按 role 拒绝。

### 3.6 订单模块（充值收款）

```
客户：创建订单(金额) → 上传转账截图/填备注 → status=pending
管理员：列表查看凭证 → 确认(confirm) / 拒绝(reject, 填原因)
confirm 时同一事务内：orders.status=confirmed + users.balance += amount + transactions 写 type=recharge（remark=「管理员确认入账」）
```

- 订单号：`YYYYMMDDHHmmss + 随机 4 位`，幂等确认（重复点确认不重复入账，靠 `WHERE status='pending'` 原子更新）。
- 用户可自助取消自己的 `pending` 订单；`pending` 超过 24h 由定时任务自动关闭（`status=closed`）。
- 确认后如需退款：一期无独立退款流程，由管理员"改余额"（`type=adjust`，负数，remark 注明原因）完成，流水留痕。

### 3.7 统计报表（internal/service/stats）

- **今日概览**：调用次数、总 tokens、客户消费（收入）、上游成本、利润。
- **维度聚合**：按模型 / 按用户 / 按渠道 / 按供应商 / 按 Key / 按小时（与 5.3 `/stats/by-*` 一一对应），直接 SQL `GROUP BY`（`usage_logs` 按天预聚合可作二期优化，一期单表索引查询足够）。
- **用户侧**：我的用量趋势、余额变动、Key 维度统计。

### 3.8 后台任务与告警（internal/scheduler）

单进程内 goroutine ticker 驱动（多实例部署时用 Redis `SETNX` 抢锁，保证同一任务只有一实例执行）：

| 任务 | 频率 | 行为 |
|------|------|------|
| 渠道健康巡检 | 1 分钟 | 统计各渠道最近 5 分钟失败率；> 50% 且样本 ≥ 10 → `status=auto_disabled` + 告警（熔断管秒级绕开，巡检管分钟级止损，见 3.2）；定时最小请求探测成功后自动恢复 `enabled` 并关闭熔断 |
| 上游余额检查 | 每小时 | 支持余额查询的供应商调查询接口；不支持的用每日最小请求探测；结果写 `providers.balance`（详情页展示），低于阈值 → 告警。**上游欠费 = 全平台不可用，优先级高于一切下游告警** |
| 订单超时关闭 | 5 分钟 | `pending` 超 24h → `closed` |
| 冻结额清理 | 1 分钟 | 释放过期 Redis `frozen:{uid}` / `frozen_key:{key_id}`（TTL 之外的主动清扫，防泄漏） |
| 日报预聚合 | 每日 00:05 | 按昨日维度聚合写统计缓存（一期可选，量小可直接查） |
| 数据保留 | 每日 | usage_logs、audit_logs、alerts 保留 ≥ 6 个月，更旧归档 |

**告警通道（一期）**：巡检/结算失败/上游余额检查等事件写 `alerts` 表（4.13）→ 管理端仪表盘红条（open 告警数）+ `GET /alerts` 列表 + slog ERROR；环境变量 `ALERT_WEBHOOK_URL`（飞书/企微机器人）配置了就推送，对象恢复时自动置 `resolved`。**去重**：去重键 = `source_type + source_id + level`（不含 message——失败率等数值会随巡检变化），已有 open 记录时不重复插入，仅刷新 `last_seen_at` 并把 `message` 更新为最新值（列表「首次/最近」两列口径见 4.13），避免每分钟巡检刷屏。邮件/短信通知二期。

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
| signup_source | varchar(16) NOT NULL DEFAULT 'open' | open（开放注册）/ invite（邀请码）/ admin（管理员代开户）/ seed（初始化）——注册或代开户时固化，用户列表「注册方式」列取此值（invite 时附邀请人名 = invited_by join） |
| email | varchar(128) NULL UNIQUE | 联系方式（可选填；一期不发邮件，找回密码走管理员重置） |
| agreed_at / agreed_version | timestamptz / varchar(32) NULL | 注册协议勾选留痕（版本对照 settings 协议版本，合规取证；未勾选不得注册，见 5.2） |
| remark | text NULL | 管理员备注 |
| last_login_at | timestamptz NULL | |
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
| status | varchar(16) DEFAULT 'enabled' | enabled / disabled / revoked（吊销，行保留供 usage_logs 归因，永不删除） |
| concurrency_limit | int NULL | 单 Key 并发上限（NULL=用全局默认） |
| rate_limit_rpm | int NULL | 单 Key 速率上限 req/min（NULL=用全局默认） |
| daily_spend_limit | numeric(18,6) NULL | 当日消费限额（元，NULL=不限；交付他人调用防刷爆余额） |
| allowed_models | jsonb NULL | 可调模型白名单数组（NULL=全部在售模型） |
| ip_whitelist | jsonb NULL | 来源 IP/CIDR 白名单（NULL=不限） |
| expires_at | timestamptz NULL | 过期时间（NULL=长期有效） |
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
| provider_id | bigint FK→providers | 所属供应商（主体信息、adapter 类型见 4.12）；同一供应商可建多条渠道（官方/代理商/备用端点） |
| base_url | varchar(255) NOT NULL | 上游端点 |
| api_key_encrypted | text NOT NULL | AES-256-GCM 密文（nonce+ct，base64） |
| weight | int NOT NULL DEFAULT 100 | 权重（同优先级分流） |
| priority | int NOT NULL DEFAULT 100 | 越小越优先 |
| timeout_ms | int NOT NULL DEFAULT 30000 | 该渠道整体超时（流式可放宽） |
| rate_limit_rpm | int NULL | 上游限速：本渠道每分钟请求上限（NULL=不限） |
| extra_headers | jsonb NULL | 厂商要求的额外 header |
| status | varchar(16) DEFAULT 'enabled' | enabled / disabled / auto_disabled（巡检自动禁用，见 3.8） |
| created_at / updated_at | timestamptz | |

### 4.5 channel_models（渠道可用模型与映射）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| channel_id | bigint FK→channels | |
| platform_model | varchar(128) NOT NULL | 对客模型名（如 `deepseek-chat`） |
| upstream_model | varchar(128) NOT NULL | 实际请求上游的模型名 |
| input_cost | numeric(12,6) NOT NULL | **进货价** 元/百万tokens（渠道级：同模型不同渠道成本不同） |
| output_cost | numeric(12,6) NOT NULL | 同上 |
| enabled | boolean DEFAULT true | |

UNIQUE(`channel_id`, `platform_model`)；索引 `platform_model`（路由查询关键路径）。

### 4.6 model_prices（销售价 = 差价核心）

| 字段 | 类型 | 说明 |
|------|------|------|
| model_name | varchar(128) PK | 平台模型名 |
| input_sale | numeric(12,6) NOT NULL | 销售价 元/百万tokens |
| output_sale | numeric(12,6) NOT NULL | 同上 |
| description | varchar(255) NULL | 模型说明（价格表/模型总览展示，如「DeepSeek · 通用对话」） |
| status | varchar(16) DEFAULT 'on' | on=可调用 / off=下架 |
| updated_at | timestamptz | |

进货价不在本表（在 `channel_models`，按渠道记，见 4.5）。约束：售价必须 ≥ 该模型**所有在售渠道**进货价的最大值——单表 CHECK 无法表达渠道级成本，改为后台保存/导入时应用层校验，防配置失误亏卖。

### 4.7 orders（充值订单）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| order_no | varchar(32) UNIQUE NOT NULL | |
| user_id | bigint FK→users | |
| amount | numeric(18,6) NOT NULL | 充值金额（元），> 0 |
| payment_method | varchar(16) DEFAULT 'manual' | manual / alipay（二期） |
| status | varchar(16) DEFAULT 'pending' | pending / confirmed / rejected / closed（超时或用户取消） |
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
| type | varchar(16) NOT NULL | recharge / consume / adjust（改余额、退款均用 adjust，remark 注明原因；`refund` 待二期订单退款流程再引入） |
| amount | numeric(18,6) NOT NULL | 带符号：充值 +，消费 − |
| balance_after | numeric(18,6) NOT NULL | 该笔之后余额（对账依据） |
| remark | varchar(255) NULL | |
| created_at | timestamptz | |

索引：`(user_id, created_at DESC)`。**全局不变量：`users.balance` 的任何变动必须与一条 transactions 记录在同一事务内完成**（recharge/consume/adjust/collect 均不例外），禁止裸 UPDATE balance——流水即余额变动的唯一入口，对账恒等式：任意时点 `balance = Σ amount`。

### 4.9 usage_logs（调用明细 = 成本/利润原始数据）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| request_id | varchar(64) | `X-Request-Id`，与 slog 日志关联（索引，`/requests?request_id=` 直查；透传客户端值时若重复则后缀去重，保证一次调用一行） |
| user_id / api_key_id | bigint | 调用者归因 |
| channel_id | bigint NULL | 最终实际服务的渠道；**全部渠道失败（status=error）时为 NULL** |
| provider_id | bigint NULL | 最终供应商（冗余自 channels.provider_id，**按供应商统计/检索免 join**；同上可为 NULL） |
| model | varchar(128) | **平台模型名**（客户请求的模型） |
| upstream_model | varchar(128) | **实际请求上游的模型名**（渠道映射后的供应商模型，与 model 对照记录） |
| attempts | jsonb NULL | **渠道尝试轨迹**：`[{no, channel_id, provider, upstream_model, status, error, latency_ms}]`——含故障转移中失败的每次尝试，全挂时也完整留痕 |
| stream | boolean | 是否流式 |
| prompt_tokens / completion_tokens | int | |
| usage_source | varchar(16) | precise / estimated |
| cost | numeric(18,6) | 向客户收的钱（全站金额统一 6 位小数，扣款前已 round，与 balance 一致） |
| upstream_cost | numeric(18,6) | 上游成本（按所用渠道的进货价） |
| profit | numeric(18,6) | = cost − upstream_cost |
| price_multiplier | numeric(6,2) DEFAULT 1 | **请求到达时点**命中的时段倍率（流式不中途重算，见 3.4）；**error 行同样记录**（解释当时预估成本），对账/报表解释用 |
| price_snapshot | jsonb NULL | **到达时点**固化的计费快照 `{input_sale, output_sale, input_cost, output_cost, rule_label}`（error 行也记录）——调用检索「计费明细」展示当时售价/进货价、明细「×2 晚高峰」展示规则名，事后改价/改名不影响历史展示 |
| settlement | varchar(16) NULL | settled / failed（结算失败待追缴）/ collected（已追缴）/ waived（已豁免），状态机见 3.4；**NULL = error 请求未涉及结算** |
| balance_at_settlement | numeric(18,6) NULL | 结算失败瞬间的用户余额快照（欠费列表「当时余额」列，辅助管理员判断追缴可行性） |
| finish_reason | varchar(32) NULL | |
| client_ip | inet NULL | 风控与排查（不存对话内容，见 6 合规） |
| status | varchar(16) | ok / error |
| error_msg | varchar(512) NULL | |
| latency_ms | int | |
| created_at | timestamptz | |

索引：`(created_at)`、`(request_id)`、`(user_id, created_at)`、`(model, created_at)`、`(api_key_id, created_at)`（Key 维度统计）、`(channel_id, created_at)`（渠道统计）、`(provider_id, created_at)`（供应商统计）。**所有调用必落库**：成功、上游错误、全部渠道失败、结算失败各形态都写本表（区别在 `status`/`settlement`/`cost`），不许只打日志不落库。数据量大后按月分区（一期不分区）。

### 4.10 announcements、settings、audit_logs

- `announcements(id, title, content, level[normal/notice/important], status[on/off], created_at, published_at NULL)` — content 存 **Markdown**（前端渲染，禁止存原始 HTML，防存储型 XSS）；`published_at` = 发布/更新时间（下线不删行、置 off）
- `settings(key varchar PK, value text, updated_at)` — 站点名、**注册模式 `register_mode`[open / invite_only / closed]**、协议版本、全局限流默认值、登录锁定阈值、低余额/上游余额告警阈值、渠道失败率阈值与巡检样本下限、非流式最大重试渠道数、管理接口 IP 白名单、告警 Webhook URL（配置后告警同步推送飞书/企微机器人）、**欠费拦截开关 `arrears_block`（默认开，见 3.4）**等；后台 `GET/PUT /settings` 可改（逐项写审计）。
- `audit_logs(id, admin_id, action varchar, target_type varchar, target_id bigint, detail jsonb, ip inet, created_at)` — **管理操作审计**：改余额、改价、供应商/渠道增删改、模型上下架、用户启禁、订单确认/拒绝、设置变更、管理员登录全部留痕；`action` 按 **`资源.动作`** 点分命名（`balance.adjust` / `price.update` / `order.confirm` / `admin.login` …）；`detail` 记录**变更前后值**（jsonb diff），只增不删，保留 ≥ 6 个月。索引 `(created_at)`、`(admin_id, created_at)`。

### 4.11 price_rules（时段倍率 = 特定模型特定时间 token 翻倍）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| model_name | varchar(128) NOT NULL | 适用的平台模型（一条规则只针对一个模型） |
| label | varchar(32) NULL | 展示名（如「晚高峰」）——用户价格页倍率标签与消费流水 remark 用，空则按「模型 · 时段」展示 |
| start_time | time NOT NULL | 时段开始（每日） |
| end_time | time NOT NULL | 时段结束（**可跨零点**，如 23:00–02:00） |
| weekdays | smallint[] NULL | 1=周一 … 7=周日；NULL=每天 |
| sale_multiplier | numeric(6,2) NOT NULL DEFAULT 2 | 销售价倍率，≥1；2 = token 计费翻倍 |
| cost_multiplier | numeric(6,2) NOT NULL DEFAULT 1 | 进货价倍率（上游不同时涨价则保持 1，利润算得准） |
| effective_from / effective_to | date NULL | 生效日期区间（NULL=不限，临时活动用） |
| status | varchar(16) DEFAULT 'on' | on / off |
| created_at / updated_at | timestamptz | |

**约束**：同一模型的生效时段**不允许重叠**（保存时校验，保证任一时刻最多命中一条）；保存/导入规则时校验最坏口径不亏卖：`input_sale × sale_multiplier ≥ max(在售渠道 input_cost) × cost_multiplier`（output 同式）——否则命中期会出现"售价翻倍仍低于进货翻倍"的亏卖窗口。索引 `(model_name)`。倍率变更写 `audit_logs`，已结算记录不受影响（`usage_logs.price_multiplier` 已固化）。

### 4.12 providers（供应商）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| code | varchar(32) UNIQUE NOT NULL | deepseek / qwen / kimi / zhipu / doubao / minimax / ernie / hunyuan / spark / openai-compat |
| name | varchar(64) NOT NULL | 展示名，如 "深度求索（DeepSeek）" |
| adapter | varchar(32) NOT NULL | 适配器类型：`openaicompat`（默认）/ 各厂商专有实现，与 `provider/<name>` 代码对应 |
| website | varchar(255) NULL | 官网/控制台地址 |
| balance | numeric(18,6) NULL | 最近一次查询到的上游余额（元），3.8 巡检更新；详情页与低余额告警展示 |
| balance_checked_at | timestamptz NULL | 最近一次余额检查时间 |
| status | varchar(16) DEFAULT 'active' | active / paused（暂停合作，下挂全部渠道一并停用） |
| remark | text NULL | 商务备注（合同价、联系方式、账号主体） |
| created_at / updated_at | timestamptz | |

索引：`code` 唯一。**供应商是主体、渠道是接入点**：供应商管"跟谁合作、用什么适配器"，渠道管"具体端点、Key、权重、限额"；供应商 `paused` 时其下所有渠道在路由中直接过滤。供应商详情页聚合展示：下挂渠道、提供的平台模型、近 7 天消耗/成本、余额告警状态（3.8）。`channels.provider` 字符串字段由本表 `provider_id` 外键取代（原 4.4）。**删除保护**：下挂渠道时禁止 DELETE（只能 `status=paused`）。

### 4.13 alerts（告警记录）

| 字段 | 类型 | 说明 |
|------|------|------|
| id | bigserial PK | |
| level | varchar(16) | info / warning / critical |
| source_type | varchar(16) | provider / channel / settlement / system |
| source_id | bigint NULL | 对象 id（渠道故障、欠费记录等） |
| message | varchar(512) | 告警内容（含恢复信息） |
| status | varchar(16) DEFAULT 'open' | open / resolved（对象恢复时自动置 resolved） |
| last_seen_at | timestamptz | 最近一次触发时间——**同类告警（去重键 = source_type + source_id + level，见 3.8）已有 open 记录时不插新行**，仅刷新本字段与 message（列表展示「首次 = created_at / 最近 = last_seen_at」两列） |
| created_at / resolved_at | timestamptz | |

索引：`(status, created_at)`、`(created_at)`；保留 ≥ 6 个月。写入与 3.8 巡检/结算失败/上游余额检查同源；仪表盘红条 = open 告警数，`GET /alerts` 查该表。

---

## 5. API 设计

### 5.0 统一响应与错误处理（全局规范）

全站只有两个响应域，格式全局统一；**handler 不允许自行拼装响应体**，一律经统一出口函数输出。

**域一：OpenAI 兼容域 `/v1/*`**

- 成功：OpenAI 原生格式原样透传（`chat.completion` / `chat.completion.chunk` / `list` …），网关不改写结构。
- 错误：固定结构 `{"error": {"message": string, "type": string, "param": null, "code": string|null}}`，HTTP 状态码语义与 OpenAI 一致。

**域二：业务域 `/api/*`（用户面板 + 管理后台）**

- 成功：`{"code": 0, "message": "ok", "data": <对象|数组|null>}`，HTTP 200。
- 错误：`{"code": <非0业务码>, "message": "可直接展示给用户的提示", "data": null}`，HTTP 状态码与 code 段一致。
- **分页信封（/api/* 全部分页接口统一）**：`data = {"items": [...], "total": int, "page": int, "page_size": int}`，查询参数 `page=`（从 1 起）、`page_size=`（默认 20，上限 100）。**分页接口清单**：requests / transactions / orders / users / keys / announcements / alerts / settlements / invites / audit-logs 及管理端同名列表；**不分页**：价格表、用量与统计聚合（`range` 限定行数）、单对象详情。同一列表的用户端/管理端 `items` 元素字段必须遵守 5.6 契约。
- **CSV 导出例外**：`GET /api/user/export` 与 `GET /stats/export` 直接返回 `text/csv` 文件流（`Content-Disposition: attachment`），**不套信封**；CSV 表头字段名与 5.6 契约字段逐字一致（前端/Excel 直接对得上）。

**业务域错误码分段表：**

| code 段 | HTTP | 含义 | 示例 |
|---------|------|------|------|
| 0 | 200 | 成功 | |
| 40000–40999 | 400 | 参数/请求格式错误 | 40001 参数缺失，40002 金额非法 |
| 40100 | 401 | 未登录 / token 失效或被踢出 | |
| 40200 | 402 | 余额不足 / 欠费拦截（`arrears`，见 3.4） | |
| 40300 | 403 | 无权限 / 账号 pending·disabled | 40301 非管理员，40302 账号未审核，40303 注册关闭，40304 仅邀请码注册 |
| 40400 | 404 | 资源不存在 | 40401 Key 不存在 |
| 40900 | 409 | 状态冲突（幂等保护） | 40901 订单已处理，40902 邀请码已用完，40903 邀请码已被使用不可删除 |
| 42900 | 429 | 限流 | 附 `Retry-After` |
| 50000 | 500 | 内部错误 | 对客只回 `internal_error`，细节仅进日志 |
| 50200 | 502 | 上游渠道错误（聚合后） | |
| 50300 | 503 | 无可用渠道 / 渠道全挂 | |
| 50400 | 504 | 上游超时 | |

**OpenAI 域错误映射（网关内部错误 → 对客 error）：**

| 场景 | HTTP | type | code |
|------|------|------|------|
| Key 无效/吊销/用户非 active（pending/disabled） | 401 | `authentication_error` | `invalid_api_key` |
| Key 已过期 | 401 | `authentication_error` | `expired_api_key` |
| 余额不足 | 402 | `insufficient_quota` | `insufficient_quota` |
| 模型不存在或已下架 | 404 | `not_found_error` | `model_not_found` |
| 限流 / 单 Key 并发超限 | 429 | `rate_limit_error` | `rate_limit_exceeded` |
| 模型不在 Key 白名单 | 403 | `permission_error` | `model_not_allowed` |
| Key 当日消费限额用尽 | 429 | `insufficient_quota` | `key_quota_exceeded` |
| 请求体解析失败 / 参数非法 | 400 | `invalid_request_error` | `invalid_request` |
| 上游渠道全部失败（聚合） | 502 | `api_error` | `upstream_error` |
| 上游超时 | 504 | `api_error` | `upstream_timeout` |
| 内部错误 | 500 | `api_error` | `internal_error` |

**实现机制：**

1. 新增 `internal/apperr` 包：`type Error struct { Code int; HTTPStatus int; Message string; OpenAIType string }` + 全局错误码常量表；service/repository 层只返回 `*apperr.Error`（或用 `fmt.Errorf` 包装），handler 统一经 `respondError(c, err)` 输出，**禁止在 handler 手写错误 JSON**。
2. 哨兵判定用 `errors.Is/As`；repo 层把 `pgx.ErrNoRows` 等驱动错误即时转成 apperr，不让驱动类型泄漏到上层。
3. panic 恢复中间件兜底为 50000：响应体不含堆栈，堆栈与 SQL 只进 slog。
4. **`X-Request-Id` 全链路贯通**：入口生成（或透传客户端传入值）→ 写响应头、slog、`usage_logs.request_id`，一次排查可串起日志与计费记录。
5. **上游错误脱敏后再透传**：过滤 Authorization、内网 URL、供应商原始 message 中的敏感信息，聚合为 OpenAI 格式；任何对客响应不泄露 SQL、堆栈、文件路径、渠道 Key。
6. 429 统一带 `Retry-After`；所有 4xx/5xx 记 slog（含 code + request_id），便于告警统计。

### 5.1 对外 OpenAI 兼容接口（鉴权：`Bearer sk-`）

| 方法 | 路径 | 说明 |
|------|------|------|
| POST | `/v1/chat/completions` | 流式/非流式，核心接口 |
| POST | `/v1/embeddings` | 向量（接入支持的供应商） |
| GET | `/v1/models` | 平台在售且用户可用的模型列表，含每模型 `pricing`（input_sale/output_sale）与当前时段倍率 `price_multiplier`（= usage_logs 同名字段口径，未命中规则为 1）供客户端预估 |

### 5.2 认证与用户面板（鉴权：JWT，`/api/auth` 与 `GET /api/status` 免登录；返回字段遵守 5.6 契约）

| 方法 | 路径 | 说明 |
|------|------|------|
| POST | `/api/auth/register` | `{username,password,invite_code?,agreed}` → active 或 pending；受 settings `register_mode` 控制：`open`（邀请码直接激活 / 无码进审核）、`invite_only`（无码 **40304**，message「当前仅支持邀请码注册」）、`closed`（**40303**，message「注册已关闭」）——业务域错误码用数字（见 5.0），不使用字符串 code；`agreed=true` 必填（落 users.agreed_at/agreed_version）。**响应**：active → `{token, user}` 自动登录；pending → `{user}`（不发 token，提示等待审核） |
| POST | `/api/auth/login` | → `{token, user}`，`user` 与 `GET /profile` 同一序列化器（含 `role`，前端据此路由 /console 或 /admin）；失败计数锁定（见 3.5） |
| POST | `/api/auth/logout` | 使当前会话失效（Redis 删 session） |
| GET | `/api/status` | **免登录**平台状态（控制台页头）：`availability_24h`（近 24h 全平台 `1 − failed/calls`，无数据 = 1）、`active_rules[]`（当前命中时段倍率 `model/label/sale_multiplier`，空 = 「当前时段无计费倍率」） |
| GET | `/api/user/profile` | 资料 + 余额（含 `low_balance` 告警标志与 `available_tokens`：可用 token 折算额度，公式见 2.5 `/console`；后端返回免前端重复计算；`low_balance` 阈值取 settings 低余额阈值）；另含 `frozen`（当前并发冻结额，Redis 实取）、`arrears`（欠费拦截状态，见 3.4）。低余额横幅的近 7 日日均消耗与预计可用天数由前端用 `usage group=day` 计算，后端不重复提供 |
| PUT | `/api/user/password` | 修改密码（校验旧密码，成功后该用户全部会话失效） |
| GET/POST | `/api/user/keys` | Key 列表 / 签发（签发响应含 `key` 明文字段，**仅此一次**，列表与任何查询永不含） |
| PUT/DELETE | `/api/user/keys/:id` | 改名、启停、调各项限制（并发/速率/当日限额/模型白名单/IP 白名单/过期）/ 吊销 |
| GET | `/api/user/transactions?type=recharge\|consume\|adjust&range=7d\|30d` | 流水分页（类型/时间筛选，见流水页工具栏） |
| GET | `/api/user/usage?range=7d\|30d&group=day\|model\|key` | 用量聚合（控制台今日汇总卡片 + 用量页按日/按模型/按密钥三视图） |
| GET | `/api/user/export?type=usage\|transactions&range=` | CSV 导出（用量页 / 流水页导出按钮） |
| GET | `/api/user/requests?range=7d\|30d&api_key_id=&model=&status=` | 我的请求明细（分页，按 Key/模型/状态筛选，含 cost 与结算状态）；**对客只展示平台模型与用量，不暴露供应商/渠道/上游模型/进货价**（运营数据） |
| GET | `/api/prices` | 在售模型价格表（售价 + 生效中的时段倍率规则，供用户选型与预估） |
| GET/POST | `/api/user/orders` | 充值单列表 / 创建（multipart 上传凭证） |
| POST | `/api/user/orders/:id/cancel` | 自助取消 pending 订单 |
| GET | `/api/announcements` | 公告（仅 `status=on`，按 `published_at` 倒序） |

### 5.3 管理后台（鉴权：JWT + `role=admin`；管理端字段集 = 用户端同名超集，见 5.6）

| 分组 | 路径（前缀 `/api/admin`） | 说明 |
|------|------|------|
| 供应商 | `GET/POST/PUT/DELETE /providers`、`GET /providers/:id` | 供应商 CRUD（code/名称/adapter/官网/合作状态/商务备注）；列表聚合字段 `channel_count, model_count, cost_7d, upstream_cost_7d`（近 7 天消耗 = SUM(cost)、成本 = SUM(upstream_cost)）；详情聚合：下挂渠道、提供的平台模型、近 7 天消耗与成本、余额告警（见 4.12）；**下挂渠道时禁删，只能 paused** |
| 渠道 | `GET/POST/PUT/DELETE /channels`、`POST /channels/:id/test`、`POST /channels/:id/enable` | CRUD（挂 provider_id）+ 连通性测试（发一条 1-token 请求；**测试调用不写 usage_logs、不产生流水**——成本由平台承担，避免污染用量/利润统计与告警失败率口径，仅返回成功/失败 + 延迟）；列表返回健康状态（近 5 分钟失败率、熔断中、auto_disabled）；`enable` 手动解除 auto_disabled 并关闭熔断（见 3.8）；**有 usage_logs 引用时禁删，只能 disabled** |
| 模型管理 | `GET /models`、`POST /models`、`PUT /models/:model`、`DELETE /models/:model` | **平台模型总览**（聚合：销售价、在售状态、提供渠道数与供应商列表、上游映射、单渠道标黄警告）；创建 = 建价格行（body `{model, input_sale, output_sale, description}`）、上下架、删除（有渠道引用或用量时禁止删除，只能下架） |
| 模型映射 | `GET/POST/PUT/DELETE /channel-models` | 渠道模型映射 + 渠道级进货价（DELETE 移除映射；仅需停用历史保留时用 `enabled=false`）；**UI = 渠道页「渠道模型映射与进货价」卡片**（进货价与上游模型映射在此维护，定价页进货价为只读聚合） |
| 定价 | `GET/PUT /prices`、`POST /prices/import`、`GET/POST/PUT/DELETE /price-rules` | 销售价 CRUD（`PUT /prices` body = 批量数组 `[{model, input_sale, output_sale, description}]`，JSON 批量导入同构，保存时校验 ≥ 全部在售渠道进货价）+ **时段倍率规则**（重叠校验，见 4.11） |
| 用户 | `GET /users?q=&status=&role=&page=`、`GET /users/:id`、`POST /users`、`PUT /users/:id`、`GET /users/:id/transactions`、`POST /users/:id/kick`、`POST /users/:id/reset-password` | 搜索（q = 用户名/ID 模糊）、**代开户**（管理员创建用户，默认 active；body 可带初始 `balance`，> 0 时按 4.8 不变量同事务写 `type=adjust` 流水，remark=「代开户初始额度」）、改余额（body `balance_delta` + 必填 `remark`，写 adjust 流水）、启用/禁用/审核、踢出全部会话、重置密码；`GET /users/:id` 详情 = 用户同 DTO + 5.6 扩展字段；`/users/:id/transactions` = 该用户流水（同 5.6 DTO，核对改余额前后 balance_after） |
| 代签 Key | `GET/POST /users/:id/keys`、`DELETE /users/:id/keys/:key_id` | 管理员替用户查/签/吊销 Key（签发响应含 `key` 明文一次，复制交付对方，见 3.5；DELETE 语义 = 置 revoked，行保留） |
| 订单 | `GET /orders?status=&q=&page=`、`POST /orders/:id/confirm`、`/reject` | 确认/拒绝充值（q = 订单号/用户名模糊；列表 admin 扩展含 `confirmed_by_name`） |
| 邀请码 | `GET /invites?page=`、`POST /invites`、`PUT /invites/:id`、`DELETE /invites/:id` | 批量生成（POST body `{count, max_uses}`，一次性展示/导出）；PUT 改 `max_uses`/启停；DELETE 仅 `used_count=0` 可删，否则 40903；列表字段 `code, max_uses, used_count, status, created_by_name, created_at` |
| 统计 | `GET /stats/overview?date=`、`/stats/by-model`、`/stats/by-user`、`/stats/by-channel`、`/stats/by-provider`、`/stats/by-key`、`/stats/trend?range=`、`GET /stats/export?date=` | 概览与聚合 + CSV 导出；by-* 接受 `date=`（单日，默认今天）或 `range=7d\|30d`，`/stats/trend` 默认 `range=7d`，overview 按 `date=`；overview 另含**实时角标计数** `open_alerts, failed_settlements, pending_orders`（侧栏/顶栏徽标用，不随 date 变化） |
| 请求检索 | `GET /requests?q=&request_id=&user_id=&api_key_id=&model=&provider_id=&channel_id=&status=&settlement=&range=&page=` | 单笔调用明细检索：`q` = request_id/key_prefix/用户名模糊（对应工具栏搜索框），`status=ok\|error`，`settlement=failed` = 筛选项「结算失败」；返回平台模型 ↔ 上游模型对照、`attempts` 尝试轨迹、`price_snapshot` 逐笔单价、结算状态（排查扣费与上游故障用，见 5.0） |
| 欠费列表 | `GET /settlements?status=&range=&page=`（`status=failed\|collected\|waived\|all`，默认 failed）、`POST /settlements/:id/collect`、`POST /settlements/:id/waive` | **无独立表，`:id` = usage_logs.id**（settlement 非 NULL 的行）；列表字段 `created_at, request_id, user_id, username, model, cost（应扣）, balance_at_settlement（当时余额）, error_msg（原因）`；collect = adjust 改余额流水 + 置 collected（幂等 `WHERE settlement='failed'`，审计留痕），waive = 填理由豁免（审计）——状态机见 3.4 |
| 告警 | `GET /alerts?status=&level=&source_type=&range=&page=`（`status=open\|resolved\|all`）、`POST /alerts/:id/resolve` | 列表（仪表盘红条 = `status=open` 计数；行含首次 `created_at` / 最近 `last_seen_at`）+ 手动确认处理（写审计；对象恢复仍自动 resolved），见 3.8 |
| 设置 | `GET/PUT /settings` | 站点名、注册模式、协议版本、限流默认值、告警阈值、告警 Webhook、管理 IP 白名单、欠费拦截开关（完整清单见 4.10） |
| 审计 | `GET /audit-logs?admin=&action=&q=&range=&page=` | 管理操作留痕查询（q = 目标模糊，动作命名见 4.10） |
| 公告 | `GET/POST/PUT/DELETE /announcements` | |

### 5.4 限流与 Key 级配额（Redis）

- **速率/并发**：维度每 API Key；全局默认（settings 可调）`60 req/min`、并发 `5`；单 Key 可用 `rate_limit_rpm`、`concurrency_limit` 覆盖。
- **多实例实现**：速率用 Redis 令牌桶；并发用 Redis `INCR/DECR` 计数（请求结束 `DECR`，key 带 TTL 兜底，防实例崩溃导致计数泄漏）。
- **当日消费限额**：结算后 `INCRBY keyday:{key_id}:{yyyymmdd} cost`（TTL 48h），预校验时比较 `keyday + 该 Key 在途冻结`（`frozen_key:{key_id}`，预估额 INCRBY/结算后 DECRBY，与 3.1 balance 冻结同生命周期——不叠加则并发突发可成倍穿透当日限额），超限 429 `key_quota_exceeded`；跨日自然重置。
- **上游限速（渠道级）**：`channels.rate_limit_rpm` 用 Redis 令牌桶按渠道计数；本渠道超限时**直接顺延下一渠道**（不算故障失败、不喂熔断），避免把供应商侧限速误判为渠道故障。
- **模型白名单/来源 IP 白名单**：见 3.5 校验链，未授权模型返回 403 `model_not_allowed`。
- 超限统一返回 HTTP 429 + `Retry-After`，OpenAI 格式错误体（映射见 5.0）。

### 5.5 基础设施接口（免鉴权）

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/healthz` | 存活 + 依赖探测（DB ping、Redis ping），Docker healthcheck 与 Nginx upstream 探活用 |
| GET | `/readyz` | 就绪（迁移未完成时 503，滚动升级用） |

### 5.6 双端返回字段一致性契约（用户面板 ↔ 管理后台）

**原则：同一实体 = 同一序列化器。** 同一实体在用户端与管理端必须复用同一 DTO/序列化函数：管理端字段集 = 用户端字段集的**同名超集**（只增不改），用户端 = 同名裁剪（隐藏运营数据）。**禁止**对同一字段在两端使用不同名称、单位、精度或时间格式。例外：下表标注「仅 profile 与登录 user」的派生指标只回用户端（控制台横幅/卡片用），不进管理端列表。

**全局约定：**

- 金额与单价：一律 6 位小数（对齐 `numeric(18,6)`）；单价单位 = 元 / 百万 token 用量。单价字段名全站唯一——销售价 `input_sale/output_sale`、进货价 `input_cost/output_cost`（含管理端 `GET /models`、`GET /providers/:id` 等一切聚合），禁止 `sale_price`/`cost_price` 等别名；OpenAI 域（域一）字段名相同、仅结构随规范嵌套（`pricing.input_sale`）。
- 时间：明细行统一 `created_at`（RFC3339 UTC）；按日聚合维度统一 `date`（`yyyy-MM-dd`）。
- token：`prompt_tokens`、`completion_tokens`、`total_tokens`——DB 无 total 列，序列化时统一 `total_tokens = prompt_tokens + completion_tokens`，双端同值。
- 倍率：请求/价格**快照**字段统一 `price_multiplier`（= `usage_logs.price_multiplier`，未命中规则为 1）；**规则**字段为 `sale_multiplier / cost_multiplier`（4.11），两者不混用。
- 重试：`retry_count` = attempts 尝试次数（1 = 首渠道直接成功），**双端共有**（派生自 attempts，轨迹本身仅管理端）。UI 规则：`status=ok && retry_count>1` 显示「重试」标签（故障转移后成功）。
- 分页：统一信封见 5.0。
- 登录/注册：`POST /auth/login` 与 active 注册返回的 `user` = profile 同一序列化器（含 role/frozen/available_tokens/arrears）；pending 注册不发 token。
- 明文 Key：仅签发接口（`POST /user/keys`、`POST /users/:id/keys`）响应含 `key` 字段（一次性），列表、详情、日志永不含。

**共享实体字段表（字段名即契约）：**

| 实体 | 用户端接口 ↔ 管理端接口 | 共有字段（同名同值） | 管理端独有（用户端禁止返回） |
|------|------------------------|--------------------|---------------------------|
| 请求明细 | `/api/user/requests` ↔ `/api/admin/requests` | `request_id, created_at, model, prompt_tokens, completion_tokens, total_tokens, price_multiplier, rule_label, cost, status, settlement, retry_count, api_key_id, key_prefix, key_name, latency_ms`（`rule_label` 派生自 price_snapshot，未命中规则为 NULL，明细显示「×2 晚高峰」） | `user_id, username, provider_id, provider_name, channel_id, channel_name, upstream_model, attempts, price_snapshot, upstream_cost, profit, usage_source, stream, finish_reason, client_ip, error_msg` |
| 用量/统计聚合 | `/api/user/usage?group=` ↔ `/api/admin/stats/by-*`、`/stats/trend`、`/stats/overview` | 维度字段按 group 取一：`date` / `model` / `api_key_id`+`key_prefix`+`key_name` / `user_id`+`username` / `channel_id`+`channel_name` / `provider_id`+`provider_name`；指标恒为 `calls, failed_calls, prompt_tokens, completion_tokens, total_tokens, cost`（overview = 单日版，字段同名，管理端独有接口） | `upstream_cost, profit`；管理端聚合行可另带 `username` 等归因列 |
| 价格表 | `/api/prices` ↔ `/api/admin/prices` | `model, description, input_sale, output_sale, status, price_multiplier, rules[]`（rules 共有字段 = `id, label, start_time, end_time, weekdays, sale_multiplier, effective_from, effective_to, status`，字段名同 4.11） | `input_cost, output_cost`（**该模型在售渠道进货价最大值**——与售价保存校验同口径，毛利按最坏渠道算）、`channels[]`（各在售渠道进货价明细）、`cost_multiplier`（进货倍率） |
| 余额流水 | `/api/user/transactions` ↔ `/api/admin/users/:id/transactions` | `id, type, amount（带符号）, balance_after, remark, order_id, order_no, usage_log_id, request_id, created_at`（order_no / request_id 为 join 展示列：充值行显示订单号、消费行显示 req_…；人工调整行为空，**欠费追缴 collect 行例外**——usage_log_id 关联欠费记录，request_id 随之有值，见 3.4） | — |
| 充值订单 | `/api/user/orders` ↔ `/api/admin/orders` | `id, order_no, amount, payment_method, status, proof_image_url, contact_remark, reject_reason, confirmed_at, created_at` | `user_id, username, confirmed_by, confirmed_by_name` |
| API Key | `/api/user/keys` ↔ `/api/admin/users/:id/keys` | `id, name, key_prefix, status, rate_limit_rpm, concurrency_limit, daily_spend_limit, allowed_models, ip_whitelist, expires_at, last_used_at, created_at` | `user_id, username` |
| 公告 | `/api/announcements` ↔ `/api/admin/announcements` | `id, title, content（Markdown）, level, status, published_at, created_at`（level 取值 normal/notice/important，两端一致） | — |
| 用户 | `/api/user/profile`（登录/注册的 `user` 同此） ↔ `/api/admin/users`、`/users/:id` | `id, username, role, status, balance, email, last_login_at, created_at`（`role` 双端都回——前端据其路由 /console 或 /admin） | `invited_by, invited_by_name, remark, total_spent`（= SUM(cost) 终身消费，派生）、`today_spend, key_count`、`signup_source`（4.1 固化列 open/invite/admin/seed）；**仅 profile 与登录 `user`**：`low_balance, available_tokens, frozen, arrears`（阈值走 settings，冻结/欠费为 Redis 实取——管理端列表不查，避免 N+1 Redis） |

**金额语义（最易偏差处，显式钉死）：** 聚合指标 `cost` = 向客户收取的销售金额（`SUM(usage_logs.cost)`）。**对客 UI 标签「消费」、对内 UI 标签「收入」，是同一字段的两种文案，数值必须逐笔一致**；管理端另有 `upstream_cost`（进货）与 `profit = cost − upstream_cost`。禁止自造 `revenue` / `spend` 等别名字段。

**实现约束（防后续漂移）：** 双端响应结构体与序列化函数收敛到 `internal/contract` 包；测试分别以用户态/管理员态请求同一实体，断言「管理端字段集 − 用户端字段集 ⊆ 上表白名单」且共有字段值逐字段相等；新增字段必须先改本表再改代码，CI 做契约快照比对。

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
| 限流 | Redis 令牌桶按 Key（速率/并发/当日限额三级，见 5.4）；Key 可选来源 IP 白名单；管理接口另加 IP 白名单（settings 配置） |
| 错误信息 | 统一经 `apperr` 出口输出，响应体不含堆栈/SQL/上游敏感信息（见 5.0）；`X-Request-Id` 贯穿日志与计费记录 |
| 登录防护 | Redis 计数：连续 5 次失败锁定 15 分钟（阈值 settings 可调）；邀请码限 `max_uses` 次数，一期不做图形验证码（刷号由审计与注册量监控兜底） |
| 审计 | 管理操作全部写 `audit_logs`（见 4.10），只增不删，保留 ≥ 6 个月 |
| 客户端 IP | `usage_logs.client_ip` 与登录失败计数的 IP 取自反代注入的 `X-Forwarded-For` 首段——**仅信任 Nginx 一层**（Go 直连端口不对外暴露，`gin.SetTrustedProxies` 只信本机/反代网段），防止伪造绕过管理接口 IP 白名单 |
| 合规 | 注册页勾选用户协议/隐私政策；**不保存 prompt/response 对话内容**，`usage_logs` 仅存元数据并保留 ≥ 6 个月；如后续需留存内容须单独评估生成式 AI 监管要求 |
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
- **初始化**：首个管理员账号由 `cmd/migrate --seed-admin` 创建（读环境变量 `ADMIN_USERNAME`/`ADMIN_PASSWORD`，幂等：已存在则跳过），上线后管理员增删走后台；不存在"默认 admin/admin"后门。
- **Nginx**：`client_max_body_size 10m`；`/v1/`、`/api/` 反代 gateway；SSE 需 `proxy_buffering off`、`proxy_read_timeout 3600s`；`location /uploads/ { alias /data/uploads/; }` 只读托管充值凭证（不开执行、不进反代）。
- **日志**：slog JSON → stdout，宿主 logrotate 或 Loki 采集（可选）。
- **备份**：cron 每日 `pg_dump` 保留 7 天到对象存储。
- **升级**：`docker compose build && up -d` 滚动重启；迁移先行（`cmd/migrate`）。
- **健康检查**：gateway 容器 `healthcheck` 打 `/healthz`；Nginx `proxy_next_upstream error timeout` 配合多实例滚动。
- **后台任务**：`scheduler` 随主进程以 goroutine 启动，多实例靠 Redis 抢锁保证单实例执行（见 3.8）。

---

## 8. 测试策略

| 层 | 手段 |
|----|------|
| 单元测试 | 计费计算（precise/estimated 两种路径、chat/embeddings、6 位舍入）、**时段倍率（命中/未命中、跨零点边界 23:59→00:00、weekdays、请求跨时段只取到达时点、倍率对 cost/upstream_cost 分别生效）**、余额边界（恰好等于成本/差 1 分）、**并发冻结（多请求并发预校验不击穿余额）**、**Key 级限制（当日限额、模型/IP 白名单、过期、单 Key 速率与并发覆盖）**、渠道路由排序与 auto_disabled 过滤、邀请码消费并发、**错误码映射一致性（每个 apperr 断言 HTTP 状态 + 响应体结构，防止各 handler 格式漂移）** |
| 集成测试 | testcontainers 起 Postgres/Redis；注册→签 key→mock 上游转发→扣费→流水对账全链路；**SSE 中途断连 → 结算/冻结释放/欠费标记链路**；**扣款事务回滚 → settlement=failed 且 balance 不变（4、6、7 原子性）**；**欠费状态机 failed → collected/waive 闭环（追缴 adjust 流水与 balance_after 对账）**；**故障转移场景断言 `usage_logs` 完整（platform model、upstream_model、provider_id、失败尝试的 attempts 轨迹）** |
| 上游 mock | `httptest.Server` 模拟供应商：SSE 带/不带 usage、429、5xx、慢响应、连接拒绝，验证故障转移（含熔断开/半开/关、跨供应商同模型切换顺序）与兜底估算 |
| E2E 冒烟 | 上线前用真实供应商小额 key 跑通流式/非流式各一次，核对扣费与上游账单 |
| 前端 | 构建通过 + 关键路径手测（Vitest 组件测试可选） |
| CI | GitHub Actions / Gitee Go 流水线：`gofmt` + `golangci-lint` + `go test ./...` + `govulncheck` |

---

## 9. 里程碑计划表

| 里程碑 | 内容 | 交付物 | 预估（一人全职） |
|--------|------|--------|------------------|
| **M1 项目骨架与账号体系** | Go 项目初始化（布局/Makefile/lint/CI）、配置与迁移框架、**统一响应与错误框架（apperr + respondError + X-Request-Id，见 5.0）**、users/invites/api_keys 表与 repo、注册（邀请码/审核）登录 JWT、Key 签发吊销、**首个管理员 seed（`--seed-admin`）**、用户面板前端（登录/注册/Key 管理） | 可登录的空壳站点，Key 可签发 | 3–4 天 |
| **M2 网关与计费核心** | `/v1/chat/completions` 流式+非流式、鉴权中间件与 Redis 缓存、供应商/渠道/模型/定价表、openaicompat 适配 + ≥6 家真实渠道接入、**渠道路由与故障转移（熔断 + 跨供应商同模型切换，每个在售模型 ≥2 渠道）**、计费引擎（预校验+冻结/结算/原子扣款/流水/渠道级成本）、usage 捕获与估算兜底、限流 | 真实调用可扣费、余额不为负、**拔掉一家上游可自动切换** | 5–7 天 |
| **M3 后台与收款** | 管理端登录与权限、**供应商管理（CRUD + 详情聚合）与模型管理（总览/创建/上下架/单渠道警告）**、渠道 CRUD+连通测试、**渠道模型映射与进货价配置（渠道页卡片）**、销售价管理 + **时段倍率规则管理**、用户管理/审核/**代开户/代签 Key**/踢出/重置密码、充值订单确认、邀请码管理、公告、设置管理、审计日志、统计报表（概览/按模型/按供应商/按用户/按渠道/按 Key + CSV 导出）、请求检索与欠费列表、后台任务与告警（3.8）、用户面板**控制台（含可用 token 额度、成功率与平台状态页头）**、用量页（含 CSV 导出）、充值/流水页、公告/个人中心页、价格表与快速开始文档页 | 管理员可完整运营、可代开户交付 Key | 6–8 天 |
| **M4 部署与上线** | Docker Compose、Nginx+HTTPS、`/healthz` 接入探活、备份脚本、E2E 冒烟与真实账单核对、运维文档（README/部署手册） | 正式对外可用 | 2–3 天 |

**合计：约 16–22 个工作日。** 每个里程碑结束跑一次全量测试 + lint，打 tag。详细任务分解见后续实现计划（writing-plans）。

---

## 10. 风险与对策

| 风险 | 对策 |
|------|------|
| 供应商不返回精确 usage（流式） | `include_usage` 注入 + 字符/图片估算兜底，`usage_source` 标记，报表可区分 |
| 流式中途断开导致少扣费 | 断开即取消上游并按已收内容估算结算；冻结额 + 余额预校验限制单次可透支上限 |
| **并发请求击穿余额预校验** | Redis 冻结额（frozen）+ 原子扣款双保险，见 3.1/3.4 |
| **结算失败挂账**（流式已发出无法追回） | `usage_logs.settlement=failed` 标记 + 管理端欠费列表追缴（见 3.4），不体现为负余额 |
| 配置定价失误（售价 < 进价） | 后台保存/导入时校验售价 ≥ 全部在售渠道进货价（渠道级成本无法用单表 CHECK，改应用层校验）+ 日利润报表巡检 |
| **时段倍率规则配置错误**（重叠/倍率填错导致多扣或少扣） | 同模型时段重叠校验（4.11）+ 倍率限 ≥1 + `usage_logs.price_multiplier` 逐笔固化可审计 + 价格页对客展示倍率（对客可见即无欺诈争议） |
| **上游故障/抖动（单家不可用）** | 熔断 + 跨供应商同模型自动切换（3.2）：秒级绕开故障渠道；每个在售模型 ≥2 渠道为运营硬性要求；客户仅在流式已开始透传时可感知 |
| **上游欠费/额度耗尽** | 上游余额监控 + 多渠道故障转移自动切换 + `auto_disabled` 告警（见 3.8）；视为 P0 故障 |
| 供应商协议变更 | 差异全部收敛在 provider 适配层，改一处不动网关 |
| 恶意刷 Key | 冻结额预校验 + 令牌桶限流 + 单 Key 并发上限 |
| 管理员账号被盗 | JWT 短期 + 后台 IP 白名单（可配）+ 登录失败锁定（5 次/15 分钟）+ audit_logs 操作留痕 |
| 内容合规/监管 | 不留存对话内容、仅元数据保留 ≥ 6 个月；注册协议勾选（见 6） |
| 数据量增长拖慢统计 | usage_logs 按月分区（二期）、日报表预聚合 |

---

## 11. 二期展望（仅记录，不实现）

- 多级分销：`referrals` 关系表 + 佣金比例配置 + 按下级流水结算（`transactions` 增加 `type=commission`）
- 套餐/月卡：`plans` 表 + 额度周期重置
- 支付宝官方支付：当面付/网页支付回调自动入账（`payment_method=alipay` 走自动 confirm）
- 海外供应商：接入 OpenAI/Anthropic 官方或合规中转
- 图片/音频生成接口（`/v1/images/*`、`/v1/audio/*`）与按次计费模型
- 优惠券/充值赠送、发票、订单退款流程（`type=refund`）
- 邮件/短信通知：邮箱找回密码、余额不足与渠道故障外推
- 用户分组差异化定价（会员折扣价）
- 跨模型降级链：同平台模型全部渠道故障时自动降级到等价模型（`model_prices.fallback_model`，需解决按实际模型计费的对账口径）
