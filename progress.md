# progress.md — 会话进度

- 日期：2026-12-11（第三次更新）
- 状态：**M4 部署上线完成，全绿已提交**（本地可验证项全部通过；证书正式签发与真实上游账单核对属上线动作，清单见 docs/deployment.md §7）

## M4 交付（2026-12-11 本会话）

- **compose 全栈验收**：5 容器 healthy、迁移 4 个 up to date、healthz/readyz/管理员登录/管理统计/前端 200 全通过（见 `docs/superpowers/plans/m4-acceptance.md`）
- **E2E 冒烟（真实栈 + mock 上游）**：建渠道→代开户→代签 Key→流式/非流式调用→扣费对账全链路通过；usage_logs 逐笔核对（cost/upstream_cost/precise/settled）
- **备份**：`deploy/backup.sh`（pg_dump -Fc、保留 7 天、可选 `BACKUP_UPLOAD_CMD` 上传对象存储），实测 752K dump 可 pg_restore --list
- **HTTPS**：`deploy/nginx-tls.conf` + `deploy/docker-compose.prod.yml`（80→301、ACME webroot、443 TLS1.2/1.3、端口可经 `PROD_HTTP_PORT/PROD_HTTPS_PORT` 覆盖）；自签证书实测 301/healthz/ACME 路径全通过，测毕已还原
- **运维文档**：`docs/deployment.md`（部署手册）+ README「生产部署」章节；`.gitignore` 增 `deploy/backups/`、`deploy/certs/`
- 修复：本地 `deploy/.env` 的 JWT_SECRET 为旧值（<32 字节）被新校验拒绝，已就地换新（旧 token 失效）；该卷还漏了 admin seed，已补 `--seed-admin`

## 回归记录

| 检查 | 结果 |
|------|------|
| `gofmt -l .` / `go vet ./...` | 无输出 / OK ✅ |
| `go test ./...`（WSL Go 1.26） | 27 包全部 ok ✅ |
| 前端 | M4 未改动 `web/`，未重跑（上次 136 测试 + vue-tsc 全绿） |

## 环境备忘

- WSL：Ubuntu-26.04 已设默认发行版，普通用户 `lixu`（sudo 组）；Go 1.26.8 经 apt 安装；`GOPROXY=https://goproxy.cn,direct`（默认源国内超时）
- Windows Node 22.22 可从 WSL 互操作调用：`"/mnt/c/Program Files/nodejs/node.exe" node_modules/vitest/vitest.mjs run`
- 容器访问宿主服务用 `host.docker.internal`（E2E mock 上游即此法）；本机 80 端口被占用，TLS 测试用 PROD_HTTP_PORT=8082/PROD_HTTPS_PORT=8443
- E2E 冒烟脚本与 mock 上游（Node）在 `%TEMP%\aiapi-m4-e2e\`（e2e.js / mock-upstream.js），幂等可重跑；本地库留有 mock-upstream 渠道与 e2e_smoke_user 测试数据，可随时删除

## 剩余待办（上线动作，非代码）

- [ ] 生产服务器执行 docs/deployment.md §2–§4（.env、TLS 正式签发、备份 cron）
- [ ] 上线前按 §7 清单用真实上游小额 key 跑流式/非流式 + 账单核对
- [ ] 冻结清扫 tick 保留 log-only 占位（TTL 兜底，有意为之）
- [ ] 上游余额检查一期只做快照，不做阈值告警（设计 3.8 一期口径）
