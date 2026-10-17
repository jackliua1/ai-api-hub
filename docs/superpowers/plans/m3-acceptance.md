# M3 后台与收款(后端 API)— 验收记录

- 日期:2026-10-17
- 分支/提交:master @ 调度器提交(13 任务全部完成)
- 计划:`docs/superpowers/plans/2026-10-16-m3-backend-plan.md`(设计 §3.6–3.8、§5.2/5.3 剩余;范围决议:后端 API 全部完成,Vue 前端另立计划)
- 测试基线:22 包 `go test ./...` 全部 ok(部分集成包需 TEST_DATABASE_URL)

## 1. 新增能力总览(对照计划任务)

| 任务 | 交付 | 提交要点 |
|------|------|----------|
| 1 | 迁移 0003(orders/announcements/settings + transactions.order_id FK + settings 默认值) | `0003_m3_operations.sql`,双跑幂等 |
| 2 | contract 5.6 契约 DTO(Order/AdminOrder/Transaction/RequestRow/AdminRequestRow/UsageRow/AdminUser/Invite/Announcement/SettlementRow)+ 快照测试(管理端 = 用户端同名超集) | TotalTokens 派生双端一致 |
| 3 | 用户充值单:multipart 凭证上传(≤5MB image/* 随机名)、创建/取消/列表;订单号 = 时间戳+4 位随机,撞号自动重试 | 40200 金额非法;40901 已处理 |
| 4 | 管理员确认(同事务:守卫状态迁移 + 余额入账 + recharge 流水)与拒绝(必填原因);幂等:重复确认 40901 不二次入账 | `balance = Σ amount` 恒等式测试覆盖 |
| 5 | 欠费追缴:GET /admin/settlements + collect(尽力追缴 min(cost,balance),adjust 流水带 usage_log_id 与「部分追缴 x/y」备注)+ waive(必填理由);`user_arrears:{uid}` 仅在最后一笔 failed 离场后清除 | FOR UPDATE 防并发 |
| 6 | 用户管理:代开户(active/admin 来源 + 初始额度 adjust 同事务)、改余额(必填 remark、负向余额保护)、审核/启停(禁用即踢全部会话)、踢出、重置密码(改密+全端下线)、代签 Key(明文一次交付) | 404/402 精确区分 |
| 7 | 邀请码(批量 ≤500、16 hex、used>0 禁删 40903)、公告(Markdown 内容、下线置 off)、设置表(GET/PUT 校验 + 逐键审计);**register_mode 接入注册流(30s 缓存)、arrears_block 接入网关鉴权链** | invite_only 端到端 40304 测试 |
| 8 | 审计查询(admin/action/q/range 过滤)+ 请求检索(q=request_id/key_prefix/username、8 个精确过滤、attempts/price_snapshot 原样返回) | retry_count 由 attempts 派生 |
| 9 | 统计:overview(含 open_alerts/failed_settlements/pending_orders 角标)、by-model/user/channel/provider/key、trend(按日)、/stats/export CSV(表头=5.6 字段) | 单查询聚合 + FillNames 回填 |
| 10 | 用户面板:usage(day/model/key)、transactions(join 订单号/请求ID)、requests(用户端裁剪:无供应商/渠道/进货价)、export CSV(usage/transactions)、/api/prices(含当前倍率)、/api/status(availability_24h + active_rules,免登录)、/api/announcements | 全部 scoped by caller id |
| 11 | 渠道连通性测试:POST /channels/:id/test(1-token 真实请求,不落 usage、不喂熔断) | httptest 上游测试 |
| 12 | 调度器(3.8):渠道健康巡检(5 分钟失败率 → auto_disabled+告警;探测恢复→resolved)、订单 24h 超时关闭、冻结清扫占位、上游余额占位;Redis SETNX 抢锁 + panic recover | 每个 tick 独立锁 |

## 2. Compose 实测记录

见会话执行日志;关键链路(订单确认入账 → 网关调用扣费 → 欠费追缴 → CSV 导出)在集成测试中有真实 PostgreSQL 等价覆盖(`internal/service/order/admin_test.go`、`internal/billing/settlements_test.go`)。

## 3. 已知边界(诚实记录)

- 调度器的冻结清扫与上游余额检查为占位 tick(TTL 兜底已存在;余额查询需各厂商 API,M4/二期接入)。
- 告警 webhook(`ALERT_WEBHOOK_URL`)字段已接线到 Deps,推送函数未实现 —— 告警目前只落 alerts 表 + slog(推送 M4 补)。
- `upload/` 目录由 Nginx 托管的配置在 M4 部署阶段落地。

## 4. 清理

`docker compose down`(保留卷);无源码/密钥漂移。
