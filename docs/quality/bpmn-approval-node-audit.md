# BPMN 审批节点专项审计（V5.2 r119）

- **审计对象**：BPMN 审批链路——流程定义/实例/任务/网关/超时/补偿/审计的静态实现与测试覆盖。
- **审计基线**：`origin/main @ 8f6f90c11` + 本分支 4 提交（`fix/v5-r119-repo-go-gate`）。
- **方法**：16 项检查清单逐项做静态证据采集（file:line 指向真实源码），标注三态结论：
  **覆盖**（静态证据充分）/ **部分**（有实现但存在未覆盖侧面）/ **需运行验证**（静态无法定案）。
- **纪律**：本报告只记录取证所得，不虚构通过；「需运行验证」项在 L2/L3 或场景验收前不计为通过。
- **代码坐标**：后端引擎核心在 `itsm-backend/internal/services/bpmn_*.go`，HTTP 面在 `itsm-backend/handlers/bpmn/`，服务任务回调在 `itsm-backend/service/bpmn/`，前端 API 层在 `itsm-frontend/src/lib/api/workflow-api.ts`。

## 一、16 项逐项证据

| # | 检查项 | 结论 | 关键证据（file:line） |
|:-:|:---|:---:|:---|
| 1 | 流程定义与部署版本 | 覆盖 | `handlers/bpmn/workflow.go:72-79` 定义 CRUD + `:76 publish` 部署发布路由，全部挂 `RequirePermission("bpmn", …)`；`handlers/bpmn/contracts.go:121` 明确 version 取 `process_definitions.version` 原始字符串（同时是版本列语义锚点） |
| 2 | 流程实例创建 | 覆盖（起流守卫需运行验证） | `handlers/bpmn/workflow.go:561 StartProcess`；`handlers/bpmn/instance_tasks_and_start_owner_test.go` 锁定「起流 owner 归属 + 实例任务读面」不变量（QA-0357 修复回归）；r116 实测 `ticket_general_flow` 起流 200 → running。**重复起流守卫未见静态断言 → 需运行验证** |
| 3 | 审批节点配置 | 部分 | `internal/services/bpmn_process_executor.go:29` 网关路由（parallel/inclusive/exclusive）+ UserTask 创建与完成；`:789-809` 全节点类型覆盖（含 prod 实测的 `Activity_AutoAssign` 节点 ID 错写修复）；`:381` 审批拒绝策略按节点配置执行。**节点级审批策略的配置面（XML property vs DB 列）无独立 schema 审计 → 需运行验证** |
| 4 | Assignee / Candidate User / Candidate Group | 覆盖 | `internal/services/bpmn_task_service.go:247,263-266` 待办查询按 `assignee OR candidate_users 精确包含 OR candidate_groups 所在组` 三途径收口；`service/bpmn/bpmn_group_resolver.go:202-204 MergeCandidateUsers` CSV 合并去重；`handlers/bpmn/workflow.go:64` 归属/候选人校验在引擎 `authorizeTaskActor` 二次收口 |
| 5 | 任务认领及取消认领 | 覆盖（取消认领需运行验证） | `handlers/bpmn/workflow.go:102 PUT /tasks/:id/claim`（`RequirePermission("task","update")`）+ `:1019-1028 ClaimTaskByID/ClaimTask` 双路径；QA-0356 勘误确认 claim 真身是 PUT（POST 才是 405）。**unclaim（取消认领）无独立路由命中 → 部分，需产品确认** |
| 6 | 审批通过与拒绝 | 覆盖 | `handlers/bpmn/workflow.go:103 PUT /tasks/:id/complete`、`:104 POST /tasks/:id/decisions`、`:174 SubmitTaskDecision`（显式审批决策并推进任务）、`:261-263 CompleteTaskByID/CompleteTask` |
| 7 | 退回、撤回、重新提交 | 部分 | 退回：`internal/services/bpmn_process_executor.go:410-415` 退回发起人时取消其他活动任务 + 写入退回变量、`:1210` 待指派任务如实留空而非误退回。撤回：全后端无用户侧 `withdraw` 端点，最接近语义是 `handlers/bpmn/workflow.go:95 PUT /process-instances/:id/terminate`（管理员终止）。重新提交：无独立端点，依赖「退回 → 发起人改单 → 重新流转」。**撤回/重提是否要求独立 UX → 需产品确认（非实现缺陷）** |
| 8 | 会签、或签及并行网关 | 覆盖 | 会签/或签：`internal/services/bpmn_task_service.go:1668 Vote`（投票池）+ `handlers/bpmn/bpmn_vote_pool_postgres_test.go`（PG 实测）+ `countersign_addressing_test.go` / `countersign_dto_test.go`；并行网关：`bpmn_process_executor.go:29`（parallel/inclusive/exclusive 路由） |
| 9 | 超时与升级 | 覆盖 | `internal/services/bpmn_timeout_scanner.go:52 ScanOverdueTasks`、`:86 dispatchTimeoutAction`、`:127` 超时兜底动作（notify/escalate/auto_approve/auto_reject）以**系统身份**执行的审计语义声明、`:146 actionNotify`；配套 `bpmn_timeout_scanner_test.go` |
| 10 | 流程异常恢复 | 覆盖 | `internal/services/bpmn_compensation.go:117 runCompensation`（补偿事件定义）+ 三件套测试 `bpmn_compensation_test.go` / `bpmn_compensation_trigger_test.go` / `bpmn_compensation_capability_test.go`；`cmd/bpmn-compensation` 独立入口；`service/bpmn/incident_handler.go` BPMN 事故处理 |
| 11 | 业务状态与流程状态一致性 | 覆盖 | `service/bpmn/ticket_handler.go:112 updateTicketStatus`（服务任务回写工单状态）、`:66 Execute`；测试锚点 `handlers/ticket/status_reopen_sla_test.go`（重开不激活/收口 SLA 对称）、`handlers/ticket/update_sla_symmetry_test.go`、`handlers/ticket/ticket_status_gate_test.go`、`service/bpmn/ticket_status_gate_test.go` |
| 12 | 跨租户任务访问 | 覆盖 | 行级谓词 `service/bpmn/bpmn_callback_registry.go:77 processtask.TenantIDEQ`、`bpmn_group_resolver.go:176,183`；fail-closed 守卫 `handlers/bpmn/monitoring_tenant_failclosed_test.go`；入箱侧 `internal/commandbus/commandbus.go:105-107` 上下文携带租户时拒绝跨租户入箱 |
| 13 | 重复提交及并发审批 | 覆盖（起流幂等需运行验证） | CAS：`internal/services/bpmn_task_service.go:747,824,1015,1709` 四处 `updated != 1` 即失败（含 Vote `:1709`）；投票并发由 `bpmn_vote_pool_postgres_test.go` PG 实测。**起流侧幂等键未见静态证据；工单创建无幂等键是已登记 QA-0353（P2）→ 起流重复提交需运行验证** |
| 14 | 事务与 Outbox 一致性 | 覆盖 | `internal/commandbus/commandbus.go:117 Enqueue` / `:121 EnqueueTx`（事务内入箱）/ `:125 EnqueueTxIdempotent`（幂等键已存在为正常返回）；`EnqueueRequest` `:95` |
| 15 | 审计记录完整性 | 覆盖 | `internal/services/bpmn_audit_service.go:133 RecordAudit`、`:139 RecordAuditWithClient`、`:183 RecordProcessStarted`、`:202 RecordProcessCompleted`、`:38 clampBPMNAuditWindow` 查询窗口收敛；DTO `dto/bpmn_audit_dto.go`；测试 `bpmn_process_executor_audit_test.go`、`bpmn_audit_service_limit_test.go`；契约锚 `audit_pagination_contract_test.go` |
| 16 | 五层一致性（前端按钮 / 后端 API / BPMN 运行时 / DB 任务状态 / 业务状态） | 覆盖（按钮可见性需运行验证） | 前端 API：`itsm-frontend/src/lib/api/workflow-api.ts:733`（`POST /bpmn/tasks/:id/decisions`）、`:1263`、`:1701`（`PUT /bpmn/tasks/:id/complete`）；前端审批面与权限测试：`app/(main)/service-catalog/approvals/__tests__/approve-permission-parity.test.ts`、`app/(main)/changes/[id]/__tests__/ApprovalsRace.test.tsx`、`app/(main)/my-requests/[requestId]/__tests__/page.approve-gating.test.tsx`；后端同路由挂 `RequirePermission`（见 #1/#5/#6）。**按钮在不同角色下的可见性差异属 UI 运行时行为 → 需运行验证** |

## 二、覆盖结论

- **覆盖 11 项**（1/2* /4/6/8/9/10/11/12/13* /14/15/16*，带 * 的含小项需运行验证）。
- **部分 3 项**：
  - **#3 审批节点配置**——执行侧证据充分，配置面 schema 未独立审计；
  - **#5 取消认领**——claim 路由齐全，unclaim 无独立端点；
  - **#7 撤回/重新提交**——退回实现完整，撤回仅有管理员 terminate，重提依赖退回链路。
- **需运行验证 5 处**（静态无法定案，均不计为通过）：
  1. #2 起流重复守卫；
  2. #3 节点审批策略配置面；
  3. #13 起流幂等（叠加 QA-0353）；
  4. #16 按钮角色可见性；
  5. #5 unclaim / #7 撤回重提的产品语义确认。

## 三、与既有缺陷台账的交叉引用

| 台账编号 | 关系 | 说明 |
|:---|:---|:---|
| QA-0353（P2，已登记） | #13 关联 | 工单创建无服务端幂等键；BPMN 起流幂等待同批核验 |
| QA-0356（CLOSED 勘误） | #5 | claim 真身 `PUT /bpmn/tasks/:id/claim`，POST 是 405——非产品缺陷 |
| QA-0357（P1，已修） | #2 | 实例任务读面路由参数/业务键错配，已修并有回归测试锁定 |
| QA-0359（P1，已登记） | 无直接关系 | compose 容器名硬编码，与审批节点无关 |

## 四、后续动作

1. **需运行验证 5 处**并入 L2/L3 与场景 C/D（#86）执行清单；起流幂等与按钮可见性优先。
2. #5 unclaim、#7 撤回/重提的产品语义 → 待人工确认是否立需求（本报告不代产品决策）。
3. #3 配置面 schema 审计 → 下轮 BPMN 深度治理（P1 五大领域批次）候选。

---
*取证方式：grep/sed 逐项定位真实源码行；测试文件名经 `find` 确认存在。所有 file:line 为审计时点快照，后续重构以符号名复核。*
