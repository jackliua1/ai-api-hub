# M1 Docker 验收记录

- 日期:2026-10-16
- 分支/提交:master @ `822b79e`(feat: expose m1 auth and key api)
- 环境:Windows 10(x64)、Docker 29.7.2 / Compose v5.5.0、Go 1.22.4
- 栈:`deploy/docker-compose.yml`(postgres 16-alpine / redis 7-alpine / migrate 一次性 / gateway / web nginx)

## 1. 质量门禁(宿主机)

| 命令 | 结果 |
|------|------|
| `gofmt -l .` | 无输出(全部已格式化) |
| `go vet ./...` | 通过 |
| `go test ./...` | 全部 ok(见 §4) |
| `go build ./...` | 通过 |

说明:本机无 gcc,`go test -race` 无法本地执行(CGO 依赖),已由 CI workflow(`.github/workflows/ci.yml`)在 ubuntu-latest 上以 `go test -race ./...` 覆盖。需要 PostgreSQL 的集成测试在未设置 `TEST_DATABASE_URL`/`DATABASE_URL` 时自动跳过,保持 `go test ./...` 随处可跑。

## 2. Compose 启动序列(等价 `make compose-acceptance`)

```bash
docker compose -f deploy/docker-compose.yml up -d postgres redis
docker compose -f deploy/docker-compose.yml run --rm migrate          # 幂等,二次运行输出 "database up to date"
docker compose -f deploy/docker-compose.yml up -d --build gateway web
# 健康探针(经 nginx 8081 → gateway):
curl -fsS http://127.0.0.1:8081/healthz   # → {"postgres":true,"redis":true,"status":"ok"}
curl -fsS http://127.0.0.1:8081/readyz    # → {"status":"ready"}
```

结果:四个服务全部 `healthy`;`schema_migrations` 记录 `0001_init`;重复执行 `migrate` 为 no-op。

## 3. 业务验收(对运行中的容器,经 nginx → gateway)

| # | 验收项 | 请求 | 观察结果 |
|---|--------|------|----------|
| A | 开放注册(无邀请码)→ 待审核 | `POST /api/auth/register` | `{code:0,data:{user}}`,`status=pending`,**无 token 字段**,5.6 契约 12 字段齐全(派生字段为显式 null) |
| B | 待审核账号登录被拒 | `POST /api/auth/login` | `403/40302 账号未通过审核` |
| C | 邀请码注册 → 激活并自动登录 | `POST /api/auth/register`(invite_code) | `{token,user}`,`status=active`,`role=user` |
| D | 管理员种子登录 | `POST /api/auth/login`(root/admin) | `{token,user}`,`role=admin`(同一 profile 序列化器) |
| E | Profile 与请求 ID 贯通 | `GET /api/user/profile` + `X-Request-Id` | 与登录 `user` 同一序列化器;响应头原样回显 `X-Request-Id` |
| F | Key 一次性明文 | `POST /api/user/keys` | 响应含 `key`(sk- + 48 hex)仅此一次;`GET /api/user/keys` 无明文、无 `key_hash`,分页信封 `{items,total,page,page_size}` |
| G | 登出即时失效 | `POST /api/auth/logout` 后复用 token | logout `200`;原 token 再访问 profile → `401/40100` |
| H | 无凭证访问受保护路由 | `GET /api/user/keys` | `401/40100` |
| I | 改密全端下线 | `PUT /api/user/password` | 旧密码错误 → `40100 旧密码错误`;改密成功 → 旧 token 全部 `40100`,旧密码登录 `40100`,新密码登录 `200` |

均符合设计文档 §5.0/§5.2/§5.5/§5.6 与计划 Task 7/8 的验收口径。

## 4. 单元/集成测试覆盖(对应上面各项的离线等价)

- 全流程 HTTP 测试:`internal/handler/handler_test.go`(register→login→profile→key→logout,真实服务 + 假存储)。
- 路由与探针:`internal/router/router_test.go`(healthz 依赖明细、readyz 迁移就绪、受保护路由 40100 矩阵)。
- 契约快照:`internal/contract/user_test.go`、`internal/handler/user/keys_test.go`(5.6 字段集逐字比对)。
- 服务层:`internal/service/auth`(注册模式/锁定/改密踢会话)、`internal/service/apikey`(sk- 前缀、仅哈希落库、吊销保留行)。

## 5. 本机适配记录(deploy/.env,已 gitignore)

- `REDIS_PORT=6380`:6379 被另一本地栈占用(compose 注释预留的覆盖项)。
- `GOPROXY=https://goproxy.cn,direct`:容器内访问不了 proxy.golang.org;compose 已将该变量作为 build arg 透传给 Dockerfile(默认值不变)。
- `ADMIN_PASSWORD=<随机值>`:原 .env 密码为空,按「无默认密码」设计以 `openssl rand` 生成后 `docker compose run --rm migrate --seed-admin` 重新播种(`admin`,幂等未动 `root`)。

## 6. 清理

```bash
docker compose -f deploy/docker-compose.yml down   # 不带 -v,保留 pgdata/redisdata 卷
git status --porcelain                              # 仅 Task 8 的新增文件;无源码/密钥变更
```
