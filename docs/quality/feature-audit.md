# 真实功能基线审计（静态证据）

> 证据截止：2026-12-09 · 基线 `origin/main@8a6f9954c`
>
> 判据：前端页面文件、后端 handler、Ent schema、权限码/中间件、自动化测试文件。
> 符号：`✓` 有代码路径证据；`~` 仅预览/部分证据；`—` 未找到；`?` 本轮未核实。
> **「菜单存在」与「API 返回 200」不计为业务闭环通过。**

## 1. 功能矩阵

| 功能域 | 前端 | 后端 | 数据模型 | 权限 | 测试 | 商业状态 |
|:---|:---|:---|:---|:---|:---|:---|
| 用户与组织 | ✓ `(main)/admin/users` 等 | ✓ `handlers/user`、`handlers/rbac`、`handlers/tenant` | ✓ `user.go`/`department.go`/`team.go`/`tenant.go` | ✓ `middleware/rbac_precheck_gen.go` | ✓ `internal/layering/*contract_test.go` | 可用（README） |
| 多租户 | ✓ 租户切换入口 | ✓ `database/rls/`、`middleware/tenant` | ✓ 137 个 schema 普遍带 `tenant_id` | ✓ RLS 会话变量 + tenant context | ✓ 租户隔离负向用例散见各域 | 可用；负向矩阵未跑全 |
| IAM | ✓ 角色/权限管理页 | ✓ `handlers/rbac`、`handlers/auth` | ✓ `permission.go`/`role.go`/`role_permission.go`/`permission_definition.go` | ✓ Endpoint ACL + `RequirePermission` | ✓ 权限码一致性与菜单 UX 契约测试 | 可用 |
| 工单管理 | ✓ `tickets/`、`my-requests/` | ✓ `handlers/ticket*` 共 13 个域包 | ✓ `ticket.go`/`ticket_comment.go`/`ticket_attachment.go`/`ticket_workflow_record.go` | ✓ `ticket:*` 分段 + datascope | ✓ 1008 个 backend Go 测试文件中大量工单用例 | 可用；状态机边界仍属持续加固 |
| 工作流引擎 | ✓ 流程定义/实例/版本页 | ✓ `handlers/bpmn`、`handlers/approval_chain` | ✓ `process_definition.go`/`process_instance.go`/`process_task.go`/`process_timer.go` 等 11 schema | ✓ `bpmn:read/write` + 审批人集合后端判定 | ✓ 跨域验收脚本 `scripts/acceptance/workflow-cross-domain-acceptance.sh` | 预览（README） |
| SLA | ✓ SLA 策略/违规页 | ✓ `handlers/sla`、`handlers/escalation_matrix`、`internal/services/sla*` | ✓ `sla_policy.go`/`sla_state.go`/`slaviolation.go`/`sladefinition.go` | ✓ SLA 读面域内校验 | ✓ 未配置不再报合规的判别用例（r18） | 可用 |
| CMDB | ✓ CMDB/拓扑/发现页 | ✓ `handlers/cmdb`、`handlers/cloudsignal` | ✓ `configurationitem.go`/`configurationitemhistory.go`/关系相关 schema | ✓ 写路径租户谓词已钉（r23） | ✓ 真实 PG 判别用例 5 子例 | 可用；云发现预览 |
| 知识库 | ✓ 知识库/版本页 | ✓ `handlers/knowledge`、`handlers/vector_store` | ✓ `knowledgearticle.go`/版本/参与人/点赞 schema | ✓ 发布门禁与租户过滤 | ✓ RAG 契约与 XSS 回归（r16/r24） | 预览（README） |
| 审计日志 | ✓ 审计/报表页 | ✓ `handlers/auditlog`、`handlers/ai` 审计读面 | ✓ `auditlog.go`/`process_audit_log.go` | ✓ `audit:read`；AI 审计读面按 `ai:write` 分段（r27） | ✓ 信封五键与读面收口用例 | 可用 |
| AI Agent | ✓ AI 面板/工具审批页 | ✓ `handlers/ai`（30+ Go 文件）、`handlers/mcp`、`handlers/skill` | ✓ `tool_invocation.go`、`process_approval_decision.go` | ✓ Plan→Policy→Approval→Execute 控制面；读面已收口（r18/r27/r29） | ✓ 审批 CAS 与过期/越权用例 | 预览；准确率指标未测 |

## 2. 审计方法与反例

- 统计口径：`ent/schema/*.go` 137 个；`router/*.go`（非 test）37 个；`migrations/*.sql` 101 个；
  backend `*_test.go` 1008 个；frontend `*.test.*` 338 个；`*.spec.ts` 74 个；CI workflow 19 个。
- 反例 1：`handlers/on_call` 存在 ≠ 值班人员确认闭环存在。README 与成熟度矩阵均登记该子项为 L0；
  本轮未核实确认入口的实现状态，故不计通过。
- 反例 2：`GET /api/v1/ai/audit-logs` 返回 200 曾等价于「普通用户可读全租户提示词」——r27 才收口。
  **HTTP 成功只证明可达，不证明授权边界正确。**
- 反例 3：API 返回 `compliant=true` 曾等价于「SLA 未配置」——r18 加入 `bound`/`status` 才可区分。
  **业务成功必须校验数据语义，而非只看响应码/布尔值。**

## 3. 未核实项（不得写成「已实现」）

| 项 | 原因 |
|:---|:---|
| 场景 B–F 的行业对象建模（WMS/PLC/医疗设备/SQL 变更） | 未找到成套模拟数据与端到端用例 |
| 100/500/1000 并发与 10 万/100 万数据量容量结论 | 无本轮压测数据；档位≠容量 |
| AI 分类准确率、检索命中率、Token 成本 | 无评测集与度量脚本 |

## 4. 复用入口（避免重复建框架）

- 场景/API 测试：`tests/api/`、`tests/fixtures/`、`itsm_api_runner.py`
- E2E：`tests/e2e/`、`scripts/e2e-isolated-stack.sh`
- 验收证据：`docs/acceptance/`、`scripts/acceptance/`
- 门禁：`scripts/docs-gate/`、`scripts/fresh-install-gate.sh`、`scripts/preflight.sh`
