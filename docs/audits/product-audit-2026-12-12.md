# CloudMesh ITSM 产品审计报告（第一轮）

> 审计基准：`origin/main = 4cf55b2ea`（2026-12-12）
> 审计方式：全部结论对 `origin/main` 代码 grep 核验（`git show origin/main:<path>`），不信工作树、不信历史文档、不信旧审计记忆。每个发现给出代码锚点与核验方法。
> 本轮审计未修改生产数据库、未部署、未执行破坏性迁移、未运行 Ent Codegen。
> 前序审计基线：`docs/audits/cloudmesh-product-audit.md`（2026-11-21，commit `b3bfd748`）。本报告是**增量核验**：先逐项排除该报告已闭合项，剩余真实缺口才计入本轮清单。

---

## 1. 审计范围与执行摘要

按任务书第一阶段的 9 个重点方向逐项核验。结论：**任务书列举的架构问题清单中，绝大多数已被此前 V4.0 治理轮（r43–r70）修复**。当前真实状态：

| 级别 | 数量 | 说明 |
|:---|:---:|:---|
| P0（开放） | **1** | QA-0303 值班人员确认机制缺失（能力缺口，商业验收阻断项） |
| P1（开放） | 3 | 见 §4，均为流程/交付类，非代码缺陷 |
| P2（残留） | 2 | release 声明门禁未接、契约文档未入库（本轮一并修复） |
| 已排除（已修/不成立） | 20+ | 见 §2，逐项给出闭合证据 |

**唯一开放 P0 = QA-0303**：`docs/quality/commercial-readiness.md:57` 与 `customer-acceptance.md:48` 均将其列为商业交付阻断项。事件从「告警/邮件派单给值班人」到「SLA 计时」之间没有责任凭证链路。

---

## 2. 已排除项（禁止重复实施）

以下项在 origin/main 上核验为**已闭合**。列出核验方法，防止后续轮次凭旧审计或任务书原文重复立项：

| 任务书疑点 / 旧审计项 | 闭合证据（origin/main） | 核验方法 |
|:---|:---|:---|
| AUDIT-002 重复索引阻断首装门禁（旧 P0） | `database/database.go:161-195` `duplicateIndexPairs` 已含 20261119 两对（行 172-173，注释注明 fresh-install 门禁实测出处）；双守卫 `ent/migrate/index_duplicate_guard_test.go` + `database/index_convergence_test.go` | `git show origin/main:itsm-backend/database/database.go` grep |
| AUDIT-013 权限停用只挡 AI 不挡人工 | `middleware/rbac.go:264-283` `permissionFromEntRow` 解码信封 + `IsActive=false` 人工路径 fail-closed | `git show origin/main:itsm-backend/middleware/rbac.go` |
| AUDIT-014 DBOnly L3 回退放行 | `middleware/smart_permission.go:378-381` L3 委托 `AuthorizeResource` 保留三态语义 | 同上 |
| 前后端状态枚举不一致（任务书疑点） | **不成立**：backend `common/constants.go:48-59` 与 frontend `constants/taxonomy.ts:62-73` 十值逐一对齐（new/open/assigned/in_progress/pending/resolved/closed/cancelled/approved/rejected）；后端有共享状态机 `IsValidTicketStatusTransition` 且守卫测试可枚举 | 双侧 grep 对照 |
| 工单双击重复提交（今晨 P0） | PR #277（r71 会话，MERGEABLE，CI 绿中）已交付提交同步闸门，文件仅 3 个前端文件 +110 行 | `gh pr view 277`；不重复认领 |
| AI 绕过审批执行（任务书疑点） | `handlers/ai/service.go:227` `RevalidateApprovedTool` + 三道 Gate + PolicyVersion + 过期落 `approval_state=expired`（repository_impl.go:411）；HITL 双人审批、禁自批 | `git grep` handlers/ai |
| 通知无限重拨（任务书 §4.3） | `OperationalCommand.max_attempts` 默认 8 + `dead_letter` 终态（commandbus.go:28）+ 手动重试幂等守卫（delivery_handler.go:280-300）| `git grep` commandbus + notification |
| 领域事件/异步任务可靠性（任务书疑点） | Outbox 模式完整：`operational_commands` 唯一键 `(tenant,type,idempotency_key)` + fencing token + lease + attempt 上限；跨租户入箱被 `validateEnqueueRequest` 拦截（commandbus.go:107-113） | 同上 |
| QA-0309 实例详情错误伪装空态（P1 前端） | `WorkflowInstanceDetail.tsx:263-308` 三路请求独立失败标记 + 乱序守卫 + 兜底异常统一错误态 | `git show origin/main:itsm-frontend/src/components/workflow/WorkflowInstanceDetail.tsx` |
| 旧 QA-0315~0322 系列（SLA 重开、批量删除诚实性、告警提升幂等、TOCTOU） | defect-backlog 登记逐项有修复+反向验证+验收证据记录；抽查 QA-0320：`handlers/problem/service.go:136,138,622` `recordReopenOnSLAInTx` 在库 | `git grep` handlers/problem |
| SLA 时区/工作日历（任务书 §4.2 疑点） | 策略级已实现：`sla_policy.business_hours` JSON（`time_zone`/`workdays`/`holiday_list`/`is_24_7`，sla_policy.go:41-48）→ `service/sla/engine.go:167+` 解析含 `time.LoadLocation` | 双侧 grep |
| 状态机 CAS / 乐观锁 | 事件更新走 `IsValidIncidentStatusTransition` 白名单 + `VersionEQ` 条件更新（incident/service.go:699-712）；BPMN 任务完成边界守卫（bpmn_completion_guard_test.go，P1-02 回归） | 代码读取 |

---

## 3. P0 — QA-0303 值班人员确认机制缺失

- **位置**：能力缺口，非单点 bug。涉及 `handlers/on_call/`（仅 3 文件：handler.go / service.go / service_test.go）、`ent/schema/notification_delivery.go`、`handlers/email_intake/`（派单点）。
- **复现方式**（静态核对，无浏览器复现）：`handlers/on_call` 只有排班（schedules ×5 路由）与班次（shifts ×4）CRUD + 当前值班人解析（current ×1）；`ent/schema/` 无任何 acknowledgement/回执实体；`internal/authz/catalog.go:193-194` 仅 `on_call:read`/`on_call:write` 两码。值班人被派单（`email_intake/orchestrator.go` `CurrentResolver` → `incidentService.CreateFromEmail`）后，无任何「确认/拒绝/超时升级」入口。
- **根因**：值班通知只建了投递侧（notification_deliveries 记录发送状态），缺人员回执状态机与 SLA 联动。成熟度矩阵登记 L0。
- **影响范围**：场景 A/B（企业服务台、告警事件）验收被阻断——无法证明「故障已被正式受理」，SLA 责任边界悬空。`docs/quality/customer-acceptance.md:18` 明确「无阻断性 P0/P1 未满足：QA-0303 未关闭」。
- **严重程度**：P0（商业交付阻断）。
- **修复方案**：r68 轮已产出完整三态契约设计（`docs/engineering/qa-0303-oncall-ack-contract.md`，2026-12-12 对 main 代码核验后定稿）——三态状态机（pending/acknowledged/declined/escalated）、幂等键 `(tenant_id, target_type, target_id)`、version CAS、审计字段、SLA 联动方案 A/B、四切片实施计划（Slice A 领域内核 → B API+隔离 → C 派单接线+超时升级 → D 前端）。**该契约此前只存在于 r68 隔离树的 untracked 文件中，未进任何 commit——本轮将其接管入库**。
- **回归测试方法**：契约 §8 已定义各切片验收标准（状态机单测三态+非法转换+幂等+CAS；集成测试本人 ack 200 / 他人 409 / 跨租户 404 / 重复 ack 幂等 / decline 缺 reason 400；迟到 ack 不改写 escalated）。
- **本轮动作**：① 契约文档入库（本 PR）；② defect-backlog QA-0303 条目状态推进为「契约已定，待产品对 SLA 起算点（§5 方案 A/B）拍板后按 §8 切片实施」。
- **风险声明**：实现未开始，QA-0303 仍为 P0 未闭合，成熟度矩阵不得标 L4/L5。

---

## 4. P1 — 流程与交付类（开放）

| ID | 标题 | 证据 | 建议归属 |
|:---|:---|:---|:---|
| QA-0304 | 主工作树并行 WIP 污染提交快照 | 本轮实测：主树 3 个未推送 commit + 24 文件在途 WIP（BPMN AI 生成器、RAG、发布脚本）；`git status --short` | 持续执行并行协议（本轮已用隔离 worktree 规避） |
| QA-0305 | 场景 A–G 端到端证据缺失 | `tests/e2e/` 74 个 spec 无按场景组织的可重复证据包（截图/Trace/DB 状态/审计串联）；客户验收无法签字 | 独立验收轮（前置：prod 重建到当前 main） |
| 在途 PR 审批瓶颈 | 5 个已合并 PR 均卡人工 approving review（仓库禁自批）| r69/r70 日志：`gh pr review --approve` 被 GitHub 拒；r70 用户授权 --admin 自合并后才收敛 | 流程决策项，非代码 |

## 5. P2 — 残留

| ID | 标题 | 证据 | 状态 |
|:---|:---|:---|:---|
| AUDIT-003 半 | `check-release-claims.sh` 存在但未接入 release workflow | `git show origin/main:.github/workflows/release.yml` 无 `check-release-claims` 调用（release-notes 质量检查已接入，行 180-183） | 待接线（独立小切片，不改业务代码） |
| 契约文档漂移 | QA-0303 契约只在 r68 隔离树 untracked | `git -C /private/tmp/itsm-r68-* status` → `?? docs/engineering/qa-0303-oncall-ack-contract.md` | **本轮修复** |

---

## 6. 任务书其余方向的一句话结论

1. **目录结构与模块边界**：`handlers/<domain>/` 垂直切片已全量落地（69 包），`controller/` 已删除（48eae74a），`service/` 迁移在进行中——符合 AGENTS.md 目标架构。
2. **Ent 职责划分**：schema 手写 DSL + SQL 迁移纪律已固化（禁 generate 的项目约定）。
3. **权限判定**：统一授权已收敛（AuthorizeResourceForRole 单入口 + precheck 生成器 + 层层守卫测试），「权限只在前端」不成立。
4. **租户过滤重复实现**：写路径有 ent Hook 守卫（RegisterTenantWriteGuard + strict 模式）+ 租户隔离负例测试矩阵；读面收窄在 SQL 层（user_id 谓词）。QA-0301 的 `WithTenantSQL` 事务边界守卫已落地。
5. **初始化机制**：幂等 bootstrap + checksum 账本 + fresh-install CI 门禁（fresh-install-gate.yml 在工作树 WIP 中被并行会话修改，未见破坏）。
6. **AI 治理**：Agent Identity、工具 allowlist、HITL、执行 Trace、Token/成本统计、Prompt Injection 防护（ai-invocation 系列 design 文档 + 测试）齐备。
7. **CMDB**：统一 ConfigurationItem 抽象 + CIType/CIAttributeDefinition 模板 + 关系图 + 工业设备扩展属性（详见旧审计 §5 及后续 CMDB 域审计轮）。
8. **测试体系**：单元/集成/契约/PG 集成/E2E 骨架齐备；核心缺口是 QA-0305 的场景证据包。
9. **商业场景验收**：三类场景（企业服务台/物流仓储/制造设备）在 `docs/quality/commercial-readiness.md` 有成熟度登记，阻断项即 QA-0303/QA-0305。

---

## 7. 下一轮建议（优先级排序）

1. **QA-0303 实现启动**：产品对契约 §5（SLA 起算点方案 A/B）拍板后，按 §8 Slice A（领域内核：schema + SQL 迁移 + 状态机单测）开始。推荐方案 A（零报表口径变更，纯增量闭环）。
2. **QA-0305 场景 A 证据包**：前置「prod 重建到当前 main」，然后按 e2e-acceptance-matrix 逐场景跑真实浏览器证据。
3. **AUDIT-003 残留**：`check-release-claims.sh` 接入 release workflow（小切片）。
4. 主树 24 文件 WIP 归属待并行会话收口后复核。

---

## 8. 验证边界

- 本轮未运行 `go test ./...`（体量原因，且本轮零业务代码改动）；核验以 `git grep`/`git show` 对 origin/main 的静态证据为主，辅以 `gh pr view` 的 CI 状态。
- 未启动浏览器/Playwright；QA-0303 的「无确认入口」结论是代码级静态证据（路由清单 + schema 清单 + 权限码清单三重交叉）。
- 生产环境未被触碰。
