# 业务场景矩阵（Scenario → Test Case → UI → API → DB → Audit → Evidence）

> 基线：`origin/main@8f6f90c11`（2026-12-18，V5.1 r118）｜上位模板：`customer-acceptance.md` §2（证据位）+ §3（采集要求）
> 状态四分法：**HEAD实测 / 历史证据 / 部分验证 / 未执行**——未执行不得标通过；HTTP 200 不构成证据。
> spec 分级与执行状态见 `docs/testing/e2e-suite-inventory.md` §4–§5。

## 1. 场景矩阵总表

| 场景 | Scenario | Test Case（E2E 主责 spec） | UI 页面 | API（已核验路由） | DB（ent 实体） | Audit | 证据状态（r118） |
|:---|:---|:---|:---|:---|:---|:---|:---|
| **A** | 企业内部 IT 服务台：员工报障→分派→处理→关闭 | `business-flows/ticket-lifecycle.spec.ts`、`business-flows/approval-workflow.spec.ts`、`roles/engineer.spec.ts`、`roles/end-user.spec.ts` | `/tickets`、`/tickets/[ticketId]`、`/workbench` | `POST /api/v1/tickets`、`PUT /api/v1/tickets/:id`、`POST /api/v1/tickets/:id/{assign,resolve,close,status}` | `ticket`、`ticket_comment`、`ticket_assignment_rule`、`ticket_workflow_record` | `audit_log`（工单写入口全量） | **未执行**（浏览器证据缺，QA-0305；r110 仅验收了改密/登出子链路） |
| **B** | 物流仓储设备故障：告警→事件→升级→值班回执 | `business-flows/incident-escalation.spec.ts`、`flows/flow-1-incident-to-change.spec.ts`、`flows/flow-3-major-incident.spec.ts` | `/incidents`、`/incidents/[id]`、`/on-call` | `POST /api/v1/incidents`、事件升级/回执端点（`/api/v1/on-call/*`） | `incident`、`incident_escalation_rule`、`on_call_schedule`、`on_call_shift` | `audit_log`（`resource=on_call` 口径同 auth） | **未执行**（值班回执代码 QA-0303 已合入 commit `9ee209fb6`/PR #282，浏览器证据待补 QA-0305） |
| **C** | 制造工厂设备运维：工单→AI 分析→人工审批→执行 | `business-flows/change-approval.spec.ts`、`ai-approval-expired-state.spec.ts`、`workflow.spec.ts`、`workflow-node-test.spec.ts` | `/changes`、`/changes/[id]`、`/workflow/ticket-approval`、`/ai/approval` | `POST /api/v1/changes`、`POST /api/v1/changes/:id/{submit,…}`（动词式）、`POST /api/v1/changes/:id/approvals` | `change`、`approval_record`、`process_approval_decision`、`process_instance` | `audit_log` + `process_audit_log` | **未执行**（任务书优先补齐；硬约束见 §2-C） |
| **D** | 工业园区综合运维：多事件并行→SLA 监控→违约处置 | `flows/flow-2-5-6-8.spec.ts`、`business-flows/sla-monitoring.spec.ts`、`flows/flow-7-sla-breach.spec.ts` | `/sla`、`/sla-monitor`、`/sla-dashboard`、`/reports/sla` | `GET /api/v1/sla/*`、工单 SLA 回写（随 `PUT /api/v1/tickets/:id/status`） | `sla_policy`、`sla_state`（权威）、`sla_alert_rule`、`sla_violation` | `audit_log` + `sla_alert_history` | **未执行**（任务书优先补齐；r18 未绑定口径为历史证据） |
| **E** | 医院设备与 IT 运维：知识辅助排障→问题根因 | `flows/flow-10-knowledge.spec.ts`、`business-flows/problem-rca.spec.ts`、`knowledge.spec.ts` | `/knowledge`、`/knowledge/[id]`、`/problems`、`/problems/known-errors` | `GET/POST /api/v1/knowledge`、问题/RCA 端点 | `knowledge_article`、`problem`、`root_cause_analysis`、`known_error` | `audit_log`（知识读取按事件权限检索，`8f6f90c11` 已对齐） | **未执行** |
| **F** | 企业数据库变更治理：申请→评审→审批→凭据执行 | `business-flows/change-review-management.spec.ts`、`changes.spec.ts`、`roles/approver.spec.ts` | `/changes`、`/admin/change-review`、`/changes/pirs` | `POST /api/v1/changes/:id/approvals`（评审/审批链）、PIR 端点 | `change`、`change_pir`、`change_review_member`、`standard_change` | `audit_log` + `process_audit_log` | **未执行**（硬约束见 §2-F；审批链 Bug 为在案高优先级线索） |
| **G** | 多租户 SaaS 客户交付：开租户→隔离→交付验收 | `multi-tenant/tenant-isolation.spec.ts`、`flows/flow-9-tenant-isolation.spec.ts`、`msp-workflow.spec.ts`、`tenant-provisioning.spec.ts` | `/admin/tenants`、`/msp/management`、`/installations` | 租户头/claims 隔离（`X-Tenant-Code` + JWT tenant）、`/api/v1/*` 全域 | `tenant`、`tenant_installation`、`msp_allocation` | `audit_log`（按租户过滤） | **部分验证**（r110 实测：accept_t2 双向 404、写归属正确、越权 2003；场景级证据未串联） |

> DB 列为 ent schema 实体名（`ent/schema/*.go`），落库表名以生成器为准；API 列只写已核验路由，未核验端点以 `docs/swagger.json` 为真源。

## 2. 硬约束与断言要求

### C（制造工厂设备运维）
- **OT/生产控制操作必须人工审批，Agent 不得自动执行危险操作。**
- 断言要求：AI 分析/分类/SOP 生成产物**只落草稿不落单**；`operational_command` 类危险动作在无 `process_approval_decision` 通过记录时必须被拒绝（API 403/409 + 前端禁用态）；审批人与发起人不同时可表决。
- 对应 spec：`ai-approval-expired-state.spec.ts`（审批过期态）、`workflow.spec.ts`；当前**均未执行**。

### F（企业数据库变更治理）
- **执行凭据不得进入前端或模型上下文；审批人与执行人可职责分离。**
- 断言要求：变更执行响应与 AI 上下文中不含凭据字段（敏感扫描）；`roles/approver.spec.ts` 验证审批人不能自执行；PIR（`change_pir`）完成后状态收敛。
- 当前**未执行**；历史线索：变更管理审批链 Bug 为在案高优先级缺陷族。

## 3. 优先补齐顺序（任务书 P0）

| 顺序 | 对象 | 理由 | 落点 |
|:---|:---|:---|:---|
| 1 | **场景 C** | 审批节点尚未运行验证（任务书点名）；AI 审批流为 V5.1 主线 | 跑通 `change-approval` + `ai-approval-expired-state` + `workflow`，补 §2-C 断言，采集七件套证据 |
| 2 | **场景 D** | SLA 端到端时间线从未跑通（customer-acceptance §1「SLA 与审计记录正确=部分」） | 跑通 `sla-monitoring` + `flow-7-sla-breach`，DB 断言以 `sla_state` 为权威 |
| 3 | **未执行角色** | `roles/*` 7 个 spec 全部零执行记录 | 与 L2 main 关键回归层一起接线（分级清单 §5） |
| 4 | 场景 A/B | 证据缺失（QA-0305），但旅程类 spec 已存在 | 依赖 L2 接线 + fixture 补齐（27 处 D 类裸跳过） |

## 4. 证据链七件套（每场景每用例）

`Scenario → Test Case → UI（截图）→ API（Network 响应）→ DB（关键行快照）→ Audit（audit_logs 行）→ Evidence（trace + 报告归档）`

- 采集要求见 `customer-acceptance.md` §3：Screenshot、Trace、Network Log、Console Error、API Response、关键 DB 状态**缺一不可**。
- 归档：Playwright `retain-on-failure` + 报告 retention 14 天（ga-gate 先例）；验收报告引用具体 run 的产物路径。
- 本矩阵每行「证据状态」随轮次更新；**填「通过」必须附产物路径，否则保持未执行/部分验证**。

## 5. 变更记录

| 日期 | 轮次 | 变更 |
|:---|:---|:---|
| 2026-12-18 | V5.1 r118 | 首次建立（A–G 全量映射；C/D 优先补齐序；证据状态按四分法标注） |
