# 部署与运维手册（M4）

面向生产部署与日常运维。架构与设计口径以 [`docs/superpowers/specs/2026-10-06-ai-api-hub-design.md`](superpowers/specs/2026-10-06-ai-api-hub-design.md) §7 为准；本地开发见 README「快速开始」。

栈结构（`deploy/docker-compose.yml`）：

```
客户端 ──HTTP/HTTPS──▶ web(nginx:80/443) ──/v1,/api,探针──▶ gateway(:8080) ──▶ postgres / redis / 上游供应商
```

- `postgres`、`redis`：仅绑定宿主回环地址，不暴露公网
- `gateway`：Go 网关 + 后台调度器（goroutine，多实例靠 Redis 抢锁）
- `migrate`：一次性任务，gateway 依赖其成功退出（迁移先行）
- `web`：Nginx 静态托管 Vue 前端 + 反代网关，生产另加载 `docker-compose.prod.yml` 终止 TLS

## 1. 服务器与前置要求

| 项 | 要求 |
|----|------|
| 服务器 | 国内云 2C4G 起步（阿里云/腾讯云）；Docker Engine + compose v2.24+（prod 覆盖文件用到 `!override`/`!reset` 合并标签） |
| 域名 | 已备案；A 记录指向服务器公网 IP |
| 安全组 | 放行 80/443；**不放行** 5432/6379/8080 |
| 对象存储（可选） | 备份异地存放（OSS/COS/S3），见 §4 |

## 2. 首次部署

```bash
git clone <repo> && cd ai-api-hub

# 1) 环境变量（严禁提交；已有 .env 不要用 example 覆盖）
cp deploy/.env.example deploy/.env
vi deploy/.env
```

`deploy/.env` 必改项：

| 变量 | 说明 |
|------|------|
| `POSTGRES_PASSWORD` | 数据库密码（随机） |
| `DATABASE_URL` | 与上一步一致，指向容器内 `postgres:5432` |
| `JWT_SECRET` | ≥32 字节：`openssl rand -hex 32`（长度不足服务拒绝启动） |
| `ENCRYPT_KEY` | 32 字节 base64：`openssl rand -base64 32`（渠道 Key AES 加密；**换钥后旧渠道 Key 无法解密，遗失只能重录渠道**） |
| `ADMIN_USERNAME` / `ADMIN_PASSWORD` | 首个管理员，仅播种时读取 |
| `GOPROXY` | 受限网络设 `https://goproxy.cn,direct` |

```bash
# 2) 起栈（构建镜像 → 迁移 → 网关 → 前端）
docker compose -f deploy/docker-compose.yml up -d --build --wait

# 3) 播种首个管理员（幂等：已存在同名账号则跳过，不改密不升权）
docker compose -f deploy/docker-compose.yml run --rm migrate --seed-admin

# 4) 探活
curl -s http://127.0.0.1:8081/healthz   # {"postgres":true,"redis":true,"status":"ok"}
```

此时仍走 `WEB_PORT`（默认 8081）的 HTTP 明文入口。确认基础功能正常后，进入 §3 切换 TLS。

## 3. HTTPS（acme.sh 签发与自动续期）

生产用 compose 覆盖文件 `deploy/docker-compose.prod.yml`：web 改监听 80/443（`PROD_HTTP_PORT`/`PROD_HTTPS_PORT` 可覆盖），挂载 `nginx-tls.conf`、证书目录 `deploy/certs/` 与 ACME webroot `deploy/acme-webroot/`。HTTP 仅服务 `/.well-known/acme-challenge/`，其余 301 跳转 HTTPS。

### 3.1 首次签发（自签临时证书先起 nginx → http-01 验证 → 换正式证书）

nginx 加载不到证书无法监听 443，因此首次签发前先放一张自签证书把服务拉起：

```bash
cd deploy && mkdir -p certs acme-webroot/.well-known/acme-challenge
openssl req -x509 -newkey rsa:2048 -nodes -days 7 \
  -keyout certs/privkey.pem -out certs/fullchain.pem -subj "/CN=placeholder"
cd ..

# 用 prod 覆盖起栈（端口默认 80/443）
docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.prod.yml up -d
```

安装 acme.sh 并签发（webroot 模式，容器已把 `deploy/acme-webroot` 挂到 `/.well-known/acme-challenge/`）：

```bash
curl https://get.acme.sh | sh -s email=admin@example.com   # 或 apt/curl 安装

~/.acme.sh/acme.sh --issue \
  -d api.example.com \
  -w <repo>/deploy/acme-webroot \
  --keylength ec-256
```

签发成功后用 `--install-cert` 把证书安装到 `deploy/certs/` 并挂 reload 钩子（acme.sh 自动建续期 cron，默认 60 天续一次）：

```bash
~/.acme.sh/acme.sh --install-cert -d api.example.com --ecc \
  --fullchain-file <repo>/deploy/certs/fullchain.pem \
  --key-file       <repo>/deploy/certs/privkey.pem \
  --reloadcmd "docker compose -f <repo>/deploy/docker-compose.yml -f <repo>/deploy/docker-compose.prod.yml exec web nginx -s reload"
```

验证：`curl -sI https://api.example.com/healthz` 返回 200；`curl -sI http://api.example.com/` 返回 301。

> `deploy/certs/` 已在 `.gitignore`，私钥永不入库。续期后 `--reloadcmd` 热加载证书，无需重启容器。

### 3.2 云厂商备选

若用云 CDN/负载均衡终止 TLS，可不开本节，直接把回源指向 web 的 80 端口；SSE 场景确认 CDN 支持 `text/event-stream` 不缓冲。

## 4. 备份与恢复

### 4.1 每日备份

`deploy/backup.sh`：从运行中的 postgres 容器 `pg_dump -Fc` 到 `deploy/backups/`，默认保留 7 天，可选上传对象存储。已实测：752K 转储、1862 个 TOC 条目、208 张表数据可列举。

宿主 crontab（示例每天 03:30）：

```bash
30 3 * * * cd /opt/ai-api-hub && deploy/backup.sh >> /var/log/ai-api-hub-backup.log 2>&1
```

异地备份（推荐）：在 `deploy/.env` 追加 `BACKUP_UPLOAD_CMD`（`{}` 会被替换为转储文件路径）：

```bash
BACKUP_UPLOAD_CMD=rclone copy {} oss:ai-api-hub-backups/
# 或 ossutil：BACKUP_UPLOAD_CMD=ossutil cp -f {} oss://<bucket>/ai-api-hub/
```

可调参数（`deploy/.env`）：`BACKUP_DIR`（默认 `deploy/backups`）、`BACKUP_KEEP_DAYS`（默认 7）。

### 4.2 恢复演练

```bash
# 1) 停网关避免写入
docker compose -f deploy/docker-compose.yml stop gateway

# 2) 恢复到新卷（销毁现有数据，先备份现库！）
docker compose -f deploy/docker-compose.yml down
docker volume rm ai-api-hub_pgdata
docker compose -f deploy/docker-compose.yml up -d postgres
docker exec -i ai-api-hub-postgres-1 \
  pg_restore -U ai_api_hub -d ai_api_hub --no-owner < deploy/backups/<dump>.dump

# 3) 重新起栈并核对
docker compose -f deploy/docker-compose.yml up -d
```

> 恢复演练应纳入例行运维（至少每季度一次）；只验证“能备份”不等于“能恢复”。

## 5. 升级

```bash
cd /opt/ai-api-hub
git pull
docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.prod.yml build
docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.prod.yml up -d   # migrate 先行，成功后滚动重启 gateway/web
```

有 make 的宿主等价于 `make compose-prod-up`（备份为 `make backup`）。

- `migrate` 是 gateway 的 `depends_on: service_completed_successfully` 依赖，迁移失败网关不启动，不会出现“新代码 + 旧 schema”
- 回滚：`git checkout <tag>` 后重复上述步骤；迁移无自动回滚，跨版本回滚前先做全量备份并人工核对 schema
- 数据卷（`pgdata`/`redisdata`/`uploads`）不随升级重建；**禁止 `down -v`**

## 6. 监控与告警

| 手段 | 说明 |
|------|------|
| `/healthz` | 存活探针（进程 + 依赖连通），gateway 容器 healthcheck 与云监控拨测均指向它 |
| `/readyz` | 就绪探针，LB 摘除用 |
| `ALERT_WEBHOOK_URL` | 渠道熔断/auto_disabled/结算失败等告警推送（飞书/企微机器人）；未设置 = 只落 `alerts` 表，管理端「告警」页可见 |
| 上游余额 | 调度器每小时快照 `providers.balance`（一期只快照不做阈值告警） |
| 日志 | slog JSON → stdout：`docker compose logs -f gateway`；建议接入宿主 logrotate 或采集到 Loki |

## 7. 上线前 E2E 冒烟清单（设计 §8）

1. 管理端录入至少一家真实上游（小额 key），每在售模型 ≥2 渠道
2. 用小额平台 Key 各跑一次**流式与非流式**对话（三种协议入口至少各测 Chat）
3. 核对扣费：管理端「调用记录」中 tokens/成本/利润与上游账单一致；`usage_source=precise` 应占绝对多数，估算路径要能解释原因
4. 核对余额与流水：用户余额变动 = Σ consume 流水；无负余额
5. 拔掉一家上游（改错 base_url），确认自动切换且 `usage_logs.attempts` 记录完整尝试轨迹
6. SSE 中断测试：流式响应中途断开客户端，确认按已收内容结算、冻结释放
7. 备份脚本跑一次并完成一次恢复演练（§4.2）

> 本地无真实上游时可用同流程冒烟：仓库栈内跑 `make compose-acceptance`，mock 上游（OpenAI 兼容、返回固定 usage）经 `http://host.docker.internal:<port>` 配为渠道，走完「建渠道 → 建用户 → 代签 Key → 流式/非流式调用 → 核对扣费」。2026-12-11 已按此法在 Windows Docker Desktop 上全项通过。

## 8. 常见故障处理

| 症状 | 处理 |
|------|------|
| 渠道大量 5xx/超时 | Redis 熔断秒级绕开；持续故障由巡检 `auto_disabled`（分钟级止损）。恢复上游后在管理端重新启用，**两者分层勿混用** |
| 调用记录 `settlement=failed` | 流式已发出无法追回的挂账：管理端「结算追缴」列表走 collect/waive 闭环，不会体现为负余额 |
| 流式响应中途报错 | 首帧前自动故障转移；首帧后按已收内容结算，不补发结束事件——客户侧表现即如此，属设计行为 |
| gateway 反复重启 | 先看 `docker compose logs migrate`（迁移失败会阻塞启动），再核对 `JWT_SECRET` 长度等配置校验 |
| 忘记管理员密码 | 无后门：用新的 `ADMIN_USERNAME` 再跑一次 `--seed-admin` 建一个临时管理员，登录后从后台重置原账号密码，再删除临时账号 |
| 换 `ENCRYPT_KEY` | 旧渠道密文不可解：需重新录入全部渠道 Key（历史 `usage_logs` 不受影响） |

## 9. 安全清单

- [ ] `deploy/.env` 权限 600，永不提交；`.gitignore` 已含 `.env`、`backups/`、`certs/`
- [ ] 安全组仅放行 80/443；5432/6379 仅回环
- [ ] HTTPS 已启用并验证 301 跳转；证书自动续期 `--reloadcmd` 生效
- [ ] 备份异地化 + 恢复演练完成
- [ ] 充值凭证 `uploads` 卷仅经管理端鉴权接口 `/api/admin/orders/:id/proof` 读取
- [ ] 管理后台 IP 白名单（设置页可配）与登录失败锁定已确认
