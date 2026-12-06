# 工单 workflow/resolve SLA 收口设计（V4.0 r5）

日期：2026-12-06 ｜ 分支：`fix/v4-r5-ticket-workflow-resolve-sla` ｜ 状态：已实现待审

## 1. 问题（P1 业务数据正确性）

工单解决有两个入口，SLA 收口水位不齐：

| 入口 | 路由 | SLA 收口 |
|---|---|---|
| 列表页/状态更新 | `POST /tickets/:id/resolve`、`PUT /tickets/:id/status` | ✅ `slaResolutionHook` → `RecordResolutionInTx`（同事务） |
| 详情页 | `POST /tickets/workflow/resolve` | ❌ 事务内 0 处 SLA 调用 |

证据（origin/main `897f688c2`）：

- `internal/services/ticket_workflow_service.go:952` `ResolveTicket`：事务内更新工单状态、写流转记录、`advanceTicketWorkflowTx` 推进 BPMN，随后直接 commit，无任何 sla_states 触点。
- 对照 `handlers/ticket/service.go:383`：`ResolveTicketWithTxHook` + `slaResolutionHook`。

## 2. 业务影响

- 走详情页解决的工单，`sla_states` 永久停留 `active`。
- `BreachCheck` 扫描器继续把已解决工单判为违约候选 → 违约数虚高。
- 解决率/SLA 合规统计失真（`GetSLAComplianceRate` 以 sla_states 为权威）。
- 幂等收口失效：之后任何路径再解决，`RecordResolutionInTx` 的 `ResolvedAtIsNil` 条件才首次写入，时间戳晚于真实解决时间。

## 3. 修复（最小安全，零 schema/权限码/路由/契约改动）

`internal/services/ticket_workflow_service.go`：

1. `TicketWorkflowService` 增加 `slaStore *sla.Store` 字段与 `SetSLARecorder(TicketWorkflowSLARecorder)` 注入。
2. `TicketWorkflowSLARecorder` 接口与 `SLAMonitorService` 适配（同包私有方法 `slaStoreForWorkflow`），避免 handlers/ticket 包反向 import 造成依赖倒置。
3. `ResolveTicket` 在 `advanceTicketWorkflowTx` 之后、`tx.Commit()` 之前调用 `recordWorkflowResolutionSLA`：`ResolvedAt` 取工单既有值（非零）否则 now，失败则回滚工单解决——SLA 权威状态与工单状态不允许分叉。

`internal/bootstrap/app.go`：

4. 装配接线 `ticketWorkflowService.SetSLARecorder(service.NewTicketWorkflowServiceSLARecorder(slaMonitorService))`——测试证明"注入后工作"而生产装配缺接线是纸面防御。

## 4. 降级语义（与既有路径一致）

- 未注入 recorder：Warnw 不阻断（同 handlers/ticket 的 `slaMonitor == nil` 分支）。
- 未绑定 SLA 的工单：`RecordResolutionInTx` 对 NotFound 返回 nil（既有语义，解决不失败）。
- 已 resolved：幂等保留首次时间戳（`ResolvedAtIsNil` 条件更新）。
- 已 breached：保持 breached，迟到解决不抹违规事实（`resolutionStatus` 既有判定）。

## 5. 测试

真实 PG 守卫 `internal/services/ticket_workflow_resolve_sla_postgres_test.go`（`ITSM_TICKET_WF_SLA_DSN`，DSN 未设 skip，与 incident/bpmn 守卫同模式）：

- `TestTicketWorkflowResolveRecordsSLA`：已绑定 SLA 的工单经 workflow 路径解决 → `resolved_at` 写入、status 离开 active。旧代码红（TDD 前置）、修复后绿。
- `TestTicketWorkflowResolveWithoutSLA`：未绑定 SLA 的工单解决不失败。
- 反向验证：中和 `recordWorkflowResolutionSLA` 后首个用例精确变红、`cp`+`cmp` 逐字恢复后复绿。

## 6. 边界与登记

- Close 路径不加 SLA 收口：SLA 语义只在 resolution 收口（handlers/ticket 路径同口径），close 是业务终态无独立 SLA 语义。
- Accept 路径已有 `SetFirstResponseAt`（`ticket_workflow_service.go:95`）供 SLA 计时，本轮不动。
- 遗留（另行处理）：P1b 连接器 Provider↔manifest 绑定、P1c seedDefaultTenant 覆盖运维自定义、P2 webhook 出站 SSRF。
