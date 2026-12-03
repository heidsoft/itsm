# 事件创建期 SLA 绑定的连接池自锁治理（V3.0 第 24 轮）

## 1. 问题与定级

定级：第一优先级（数据损坏 / 可用性）。不涉权限绕过、不改租户边界。

`internal/services/incident_service.go::createIncident` 原实现在 `tx := s.client.Tx(ctx)` 已经占用一条
连接池连接之后，仍在事务内做两次**根 client**访问：

1. `s.slaSvc.CalculateSLADeadlineFromRequest(ctx, ...)` → `s.client.SLADefinition.Query()`
   （`internal/services/ticket_sla_service.go:688`，未命中时 `:699` 再查一次默认定义；
   降级路径还会用根 client 解析工作日历）；
2. `s.slaSvc.SLAStore().SaveDeadlines(...)` → `s.client.SLAState.Query()/Create()`
   （`service/sla/store.go:96-137`）。

`defer`/显式 `tx.Rollback()` 只在函数返回时生效，救不了事务内的第二次取连接。于是：

- `MaxOpenConns=1`：每一次新建事件都永久阻塞；
- `MaxOpenConns=N`：N 个并发新建事件各持一条事务连接、又都在等第 N+1 条连接，
  整个进程连接池被自己耗死，无关请求一起挂住，且没有报错。

生产装配 `internal/bootstrap/app.go:394/398/413` 把同一个根 `client` 同时注入
`TicketSLAService` 与 `IncidentService`，因此这条路径**必然触发**，不是罕见错误分支。

同类缺陷已有先例：`handlers/service_request/repository_impl.go` 的唯一键冲突回查
（PR #176 修复：先 `tx.Rollback()` 再用 `r.client` 回查）。本轮是同一模式在事件域
创建期的实例，属于今日日志登记的「38 处 `client.Tx(ctx)` 扫描」中风险最高的一处
（必然而非异常分支）。

## 2. 修复设计

把三类操作按「是否需要事务原子性」重新分层：

| 操作 | 位置 | 使用的 client | 理由 |
|:---|:---|:---|:---|
| SLA 定义查询与截止时间计算 | **事务之前** | 根 client | 纯只读，结果与事务内写入无关 |
| 事件内联 SLA 字段更新 | 事务内（`tx.Incident.UpdateOne`） | 事务句柄 | 必须与事件本体原子一致 |
| `sla_states` 双写 | **Commit 之后** | 根 client（经 Store） | 双写本就是独立记录；失败仅告警 |

降级语义逐字保留：

- SLA 计算失败 → `Warnw`，事件照常创建、不带 SLA 截止时间；
- 内联字段写失败 → `Warnw`，不回滚事件；
- 双写失败 → `Warnw`，不影响已提交事件。

零 schema / 零迁移 / 零权限码 / 零路由 / 零新生产文件 / 零新依赖。只改一个已有生产文件；
L.1 棘轮不升，L.3 依赖仍为 0。

## 3. 验证证据

测试：`itsm-backend/handlers/incident/incident_sla_pool_postgres_test.go`（真实 PostgreSQL，
按 `ITSM_INCIDENT_SLA_DSN` 启用；未设置即 skip，不制造假绿）。刻意放在 `handlers/incident/`
而非 `internal/services/`：本轮零触碰 `internal/services/*_test.go`，不加剧 C.6.4 既有基线漏账。

- **先红后绿**：测试先在未修改的 `origin/main` 代码上运行，池=1 用例 10s 看门狗超时
  （真实自锁，不是 `ctx deadline exceeded`）；修复后 0.78s 通过。
- **池=1 用例**：断言事件返回、内联截止时间落库、`sla_states` 双写存在——防止把根因
  「修」成直接删掉双写。
- **池饱和用例**：池=5、5 路并发创建，30s 内全完成且 5 条事件全部落库，复现生产规模。
- **反向验证 1**：在事务内重新注入一次根 client 的 SLA 查询 → 池=1 用例再次 10.79s 超时。
- **反向验证 2**：删掉 Commit 后的 `SaveDeadlines` → 用例红在 `ent: sla_state not found`。
- 两路反向验证均先 `cp` 备份、替换后实测、`cp` 恢复并 `cmp` 逐字一致。

看门狗使用真实时钟而非 ctx 超时：ctx 超时会把「等连接」变成 deadline 错误，掩盖自锁根因。

## 4. 兼容性 / 安全 / 回滚

- 行为兼容：`s.slaSvc == nil` 的旧组装与单测路径完全不变；无 SLA 定义时仍走原有默认截止时间。
- 数据兼容：SLA 字段仍在同事务内写入；`sla_states` 仍按 `(tenant, aggregate_type, aggregate_id)` upsert。
- 安全：不引入跨租户查询，所有谓词与调用参数保持原样；无新增入参、无新增授权面。
- 回滚：单文件回退即恢复旧行为（会重新引入自锁）；无需数据迁移、无需清理存量数据。

## 5. 遗留

- 今日日志登记的其余事务自锁候选未逐一修复：`handlers/change/service.go`（面广，需造 tx 版
  `GetApprovalChain`/`Get`/`GetBPMNApprovalDecisions`）、`internal/services/bpmn_task_service.go`
  重新分配与会签投票、`provisioning_service.go` 的交付失败投影与人工交付校验、
  `sla_alert_service.go` 严重预警取邮箱、`handlers/feishu/service.go` 同步失败分支。
  其中 `Vote` 与飞书路径有其他会话未提交改动，本轮刻意避开。
- 本轮零前端改动、未做浏览器取证；分支未部署到任何栈。
