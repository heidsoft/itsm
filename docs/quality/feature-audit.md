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

## 5. r48 复核：#248 新合并的告警/事件协同域（2026-12-11）

> 基线 `origin/main@3d07db231`。本节只记录代码路径与已执行验证；未跑的场景不计通过。

| 能力 | 代码证据 | 本轮结论 |
|:---|:---|:---|
| 告警提升为事件+跟进工单 | `connector/alert/handler.go:125-135`（提升失败如实返回 422）、`internal/alertpromotion/promoter.go:96-166`（事件→工单→CI→back-link→去重记账） | 静态证据齐备；真实 PG 并发去重未执行 |
| 告警标签→同租户 CI | `internal/alertpromotion/ci_lookup.go:62-67`（`TenantIDEQ` + 精确标签） | 租户谓词存在；端到端关联未跑 |
| 业务恢复确认 | `router/incident_routes.go`（`incident:write` + `acknowledgeGuard`）、`handlers/incident/recovery_handler.go`、`service.go` | 修复前存在 QA-0314 不可重试缺陷；本轮已做判别性复现+修复+回归 |
| 工业维护模板 / 邮件报修 | `pkg/seeder/industrial_template.go`、`handlers/email_intake/repair_ticket.go` | 本轮仅静态审计，未执行安装/幂等场景，不计通过 |

**新增反例**：`confirm-recovery` 的 6 个存量单测全部通过，仍漏掉「生命周期写失败后重试被 409 拒绝」——
单测覆盖成功路径与权限/租户路径，不等于覆盖失败后的状态可恢复性（QA-0314）。

## 7. r61 复核：告警提升 ↔ 业务恢复确认的关联链（2026-12-12）

> 基线 `origin/main@6223c8cf5`。本节补 §5 静态审计未覆盖的「失败后状态可恢复性」一项；其余能力未重跑，不计通过。

| 能力 | 代码证据 | 本轮结论 |
|:---|:---|:---|
| 事件 ↔ 跟进工单双向关联 | `internal/alertpromotion/promoter.go`（`linkIncidentToTicket`）、`handlers/incident/service.go`（`linkedTicketID`、`ConfirmRecovery`） | 修复前：版本冲突后静默丢弃 `ticketId`，`Promote` 仍 `Applied=true`（QA-0321）；本轮判别性复现 + 重试/上抛修复 + 回归，新例 2/2 绿 |
| 告警去重与重复建单防护 | `promoter.go` 的 `businessRecordsCreated` + `defer Forget` 条件 | 修复保留 QA-0315 语义：关联写失败时不释放去重，重投判 `Duplicate`，事件/工单各只建 1 |

**新增反例**：既有 9 例告警提升测试覆盖成功、重复、建单失败、CI 查询失败、记账失败，
仍漏掉「事件建成后版本被并发推进 → metadata 回写 CAS 失败」窗口；
**成功路径全绿不等于失败路径不丢关联**，商业验收必须专门测回写冲突后的闭环可用性。

## 4. 复用入口（避免重复建框架）

- 场景/API 测试：`tests/api/`、`tests/fixtures/`、`itsm_api_runner.py`
- E2E：`tests/e2e/`、`scripts/e2e-isolated-stack.sh`
- 验收证据：`docs/acceptance/`、`scripts/acceptance/`
- 门禁：`scripts/docs-gate/`、`scripts/fresh-install-gate.sh`、`scripts/preflight.sh`

## 6. r51 复核：告警提升的失败可重入性（2026-12-11）

> 基线 `origin/main@7bdcd16aa`。在 §5 静态审计基础上补一条失败路径判别证据；其余能力本轮未执行，不计通过。

| 能力 | 代码证据 | 本轮结论 |
|:---|:---|:---|
| 告警提升去重记账失败可重入 | `internal/alertpromotion/promoter.go:125-166`（`businessRecordsCreated` + `defer` 释放条件）、`connector/inbound_dedup.go:103-141`（`MarkProcessed`/`Forget`） | 修复前记账失败释放去重 → 重投重复建事件+工单（QA-0315）；本轮判别性复现+修复+回归，9/9 绿 |
| 建单失败释放去重让重投接管 | `promoter_test.go` 既有 `TestPromoteFailureReleasesDedup`、`dedup_integration_test.go::TestPromoteWithRealDedupRecoversAfterFailure` | 全绿，与 QA-0315 修复不冲突：仅「已建单后记账失败」保留去重，「建单失败」仍释放 |

**新增反例**：9 个存量/新例覆盖成功、重复、建单失败、无 reporter、CI 查询失败等路径仍漏掉
「事件+工单已建成、仅收尾记账失败」这一窗口——失败可重入性必须专门审计失败发生的位置，
而不是只测「某个步骤报错了」。

## 7. r74 复核：CMDB 批量删除（2026-12-13）

> 基线 `origin/main@bd4365515`。在既有 CMDB 功能矩阵基础上补一条「批量写失败后对外计数是否等于落库事实」的判别证据；其余能力本轮未重跑，不计通过。

| 能力 | 代码证据 | 本轮结论 |
|:---|:---|:---|
| CMDB 批量删除计数诚实性 | `internal/services/configuration_item_service.go::BatchDeleteCI` 回滚分支 `successCount = 0`；既有 `BatchCreateCI`/`BatchUpdateCI` 同语义 | 曾整批回滚后仍报 `successCount>0`（QA-0324）；本轮判别性复现 + 修复 + 回归，2/2 绿 |
| CMDB 批量删除事务原子性（保留） | `BatchDeleteCI` 的 `tx.Rollback()` / `tx.Commit()` 分支、正控制用例确认全成功真提交 | 修复未削弱原子性：全成功仍提交并如实报 2，部分失败仍整批回滚 |

**新增反例**：`cmdb_audit_regression_test.go` 既有的历史失败回滚用例覆盖 create/update/batch-create/batch-update/revert，唯独漏了 batch-delete——
事务原子性通过（库里没删）不等于对外反馈诚实（`successCount` 仍 >0）；失败路径要同时断言「落库事实」与「API 反馈」两侧。
