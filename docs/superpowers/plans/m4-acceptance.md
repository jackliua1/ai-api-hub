# M4 验收记录 — 部署与上线

- 日期：2026-12-11
- 环境：Windows Docker Desktop 29.7.2（栈内 5 容器）、WSL Ubuntu-26.04 Go 1.26.8、Node 22.22
- 结论：**本地可验证项全部通过**；证书正式签发与真实上游账单核对属上线动作，清单见 docs/deployment.md §7

## 1. compose 全栈验收

| 步骤 | 结果 |
|------|------|
| `docker compose up -d postgres redis` | healthy ✅ |
| `run --rm migrate`（幂等，4 个迁移） | up to date ✅ |
| `run --rm migrate --seed-admin` | admin seeded ✅（该卷此前未 seed，40100 复现后补种） |
| `up -d --build gateway web` | 5 容器全部 healthy ✅ |
| `GET /healthz`（经 nginx :8081） | `{"postgres":true,"redis":true,"status":"ok"}` ✅ |
| `GET /readyz` | `{"status":"ready"}` ✅ |
| 管理员登录 → `GET /api/admin/stats/overview` | code=0 ✅ |
| 前端 `GET /` | 200 text/html ✅ |

修复：本地 `deploy/.env` 的 `JWT_SECRET` 为 10 月旧值（<32 字节），不满足优化批次加的启动校验；已就地换为 `openssl rand -hex 32` 新值（本地栈旧 token 失效无影响，未覆盖 .env 其他内容）。

## 2. E2E 冒烟（mock 上游，真实栈上全链路）

mock 上游：宿主 Node `http.Server`（OpenAI 兼容，固定 usage 10/20 tokens），容器经 `host.docker.internal:18080` 访问。

| 检查 | 结果 |
|------|------|
| 管理端建 provider/channel（chat_completions）/model/channel-model | 全部 ✅ |
| 代开户（balance=1）+ 代签 Key（明文返回一次） | ✅ |
| 非流式 `/v1/chat/completions` | 200，回复与 usage 直通 ✅ |
| 流式 `/v1/chat/completions`（SSE） | 200，含 usage 帧与 `data: [DONE]` ✅ |
| 扣费对账 | 余额恰好扣 2×0.0001 = (10×2+20×4)/1e6 ✅ |
| 流水对账 | 2 条 consume 流水，amount=-0.0001，balance_after 连续 ✅ |
| `usage_logs` 直查 | 10/20 tokens、cost=0.000100、upstream_cost=0.000050、`usage_source=precise`、`settlement=settled`、platform/upstream model 记录正确 ✅ |

真实账单核对（真实上游 key + 上游账单）留待上线执行，见部署手册 §7 清单。

## 3. 备份

- `deploy/backup.sh`：pg_dump -Fc → `deploy/backups/`，保留 `BACKUP_KEEP_DAYS`（默认 7），可选 `BACKUP_UPLOAD_CMD` 上传对象存储
- 实测：752K 转储；`pg_restore --list` 1862 TOC 条目、208 张表数据 ✅
- cron 示例与恢复演练步骤见 docs/deployment.md §4

## 4. HTTPS

- 新增 `deploy/nginx-tls.conf`（80→301、ACME webroot、443 TLS1.2/1.3、SSE 反代同本地配置）与 `deploy/docker-compose.prod.yml`（覆盖 web：80/443，`PROD_HTTP_PORT/PROD_HTTPS_PORT` 可调；volumes `!override` 整体替换）
- 实测（自签证书 + 8082/8443 测试端口）：`https :8443/healthz` 200 ✅、`http :8082/` 301→https ✅、ACME challenge 路径 200 ✅、前端 200 ✅；测毕已恢复本地栈并删除测试证书
- acme.sh 正式签发/`--install-cert` 续期 reload 流程见 docs/deployment.md §3

## 5. 运维文档

- 新增 `docs/deployment.md`（部署手册：首次部署、HTTPS、备份恢复、升级、监控告警、E2E 冒烟清单、故障处理、安全清单）
- README 增「生产部署」章节并补 M4 里程碑行

## 6. 回归

| 检查 | 结果 |
|------|------|
| `gofmt -l .` | 无输出 ✅ |
| `go vet ./...` | OK ✅ |
| `go test ./...` | 27 包全部 ok ✅ |
| 前端 | 本里程碑未改动 `web/`，未重跑（上次会话 136 测试 + vue-tsc 全绿） |
