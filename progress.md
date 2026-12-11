# progress.md — 会话进度

- 日期：2026-12-11（第二次更新）
- 状态：**全绿已提交**（WSL Ubuntu-26.04 修复，本机 Go 1.26 + Windows Node 22）

## 验证记录（shell 恢复后执行）

| 检查 | 结果 |
|------|------|
| `gofmt -l .` | 无输出 ✅ |
| `go build ./...` | OK ✅ |
| `go vet ./...` | OK ✅ |
| `go test ./...` | 27 包全部 ok ✅（无 TEST_DATABASE_URL 的集成测试按原设计跳过） |
| `make lint` | OK ✅ |
| 前端 `vitest run` | 18 文件 136 测试全过 ✅ |
| 前端 `vue-tsc --noEmit` | OK ✅ |

## 本次提交内容（此前多会话积累的未提交工作 + 优化批次）

- 三协议入口（`/v1/chat/completions`、`/v1/messages`、`/v1/responses`）+ `internal/protocol` 转换层 + 迁移 `0004_upstream_protocols`
- Vue 前端（`web/`：用户端 + 管理后台）
- 告警 webhook 推送（`internal/webhook`，ALERT_WEBHOOK_URL 未设=只落 alerts 表）+ 上游余额检查（每小时快照）
- 优化批次：JWT_SECRET ≥32 字节、CI golangci-lint、recordDailySpend、IdleTimeout 90s、调度器绑定信号 ctx、buildEngine 仓库去重（修复了 ctx 未定义的编译错误）
- `.gitignore`：web 构建产物 + `.zcode/`；AGENTS.md 与本文档

## 环境备忘

- WSL：Ubuntu-26.04 已设默认发行版，普通用户 `lixu`（sudo 组）；Go 1.26.8 经 apt 安装；`GOPROXY=https://goproxy.cn,direct`（默认源国内超时）
- Windows Node 22.22 可从 WSL 互操作调用：`"/mnt/c/Program Files/nodejs/node.exe" node_modules/vitest/vitest.mjs run`

## 剩余待办

- [ ] M4 部署上线：HTTPS（acme.sh/certbot）、pg_dump 备份 cron、E2E 冒烟 + 真实账单核对（可跑 `make compose-acceptance`）、运维文档
- [ ] 冻结清扫 tick 保留 log-only 占位（TTL 兜底，有意为之）
- [ ] 上游余额检查一期只做快照，不做阈值告警（设计 3.8 一期口径）
- [ ] 未跑 Docker Compose 全栈验收（M4 一并做）
