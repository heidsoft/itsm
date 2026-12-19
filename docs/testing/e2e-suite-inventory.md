# E2E 测试套件分级清单（V5.1 r118）

> 基线：`origin/main@8f6f90c11`（2026-12-18 盘点）｜数据源：`itsm-frontend/tests/e2e/**/*.spec.ts`（**75 spec**）
> 用途：三层执行体系（PR 冒烟 / main 关键回归 / 定时全量）的分级依据 + 场景 A–G → spec 映射。
> skip 数与 `docs/testing/e2e-skip-inventory.md` 台账同源，由 `scripts/__tests__/e2e-skip-inventory.test.js` 机械校验。
> 计数纪律：**总数 / 执行数 / 通过数 / 失败数 / 跳过数五元组必须逐层给出；未执行的测试不得计入 PASS。**

## 1. 分级规则

| 级别 | 定义 | 数量 | 接线目标 |
|:---|:---|---:|:---|
| **Smoke** | 环境可用即应通过的基础冒烟：登录 / 注册 / 首页 / 导航 / 首跑建单 / 隔离栈守卫 | 9 | PR 冒烟（每次 pull_request） |
| **Critical** | 核心业务旅程：`business-flows/`、`flows/`（除安全类）、`roles/`（除安全类）、工单全链、工作流、MSP | 28 | main 关键回归（push main） |
| **Security** | 租户隔离 / RBAC / 权限面：`security`、`multi-tenant/`、`flow-9`、`flow-ai-tool-rbac`、`module-access`、菜单权限、role-admin/agent/end-user | 10 | main 关键回归 + 定时全量 |
| **Regression** | 模块回归 / UI 布局 / 性能预算 / 诊断类 | 28 | 定时全量（schedule） |
| 合计 | | **75** | |

分级由目录约定与文件名规则机械判定（`business-flows|flows|roles` 默认 Critical，安全关键词上提 Security，首跑路径下沉 Smoke），脚本口径可复算。

## 2. 75 spec 分级清单

| Spec 文件 | 分级 | skip 数 |
|:---|:---:|---:|
| `admin-layout-viewport.spec.ts` | Regression | — |
| `admin-menu-permission-readability.spec.ts` | Security | — |
| `admin-menu-route-token.spec.ts` | Regression | — |
| `admin-modal-viewport.spec.ts` | Regression | — |
| `admin-toolbar-typography.spec.ts` | Regression | — |
| `ai-approval-expired-state.spec.ts` | Regression | — |
| `assets.spec.ts` | Regression | — |
| `business-flows/approval-workflow.spec.ts` | Critical | 9 |
| `business-flows/change-approval.spec.ts` | Critical | — |
| `business-flows/change-review-management.spec.ts` | Critical | 1 |
| `business-flows/incident-escalation.spec.ts` | Critical | — |
| `business-flows/problem-rca.spec.ts` | Critical | — |
| `business-flows/sla-monitoring.spec.ts` | Critical | 7 |
| `business-flows/smoke-test.spec.ts` | Smoke | — |
| `business-flows/ticket-first-run.spec.ts` | Smoke | 1 |
| `business-flows/ticket-lifecycle-boundary.spec.ts` | Critical | 1 |
| `business-flows/ticket-lifecycle.spec.ts` | Critical | 2 |
| `changes.spec.ts` | Regression | — |
| `cmdb.spec.ts` | Regression | — |
| `comprehensive-e2e.spec.ts` | Regression | — |
| `dashboard.spec.ts` | Smoke | — |
| `flows/flow-1-incident-to-change.spec.ts` | Critical | — |
| `flows/flow-10-knowledge.spec.ts` | Critical | — |
| `flows/flow-2-5-6-8.spec.ts` | Critical | — |
| `flows/flow-3-major-incident.spec.ts` | Critical | — |
| `flows/flow-4-service-request.spec.ts` | Critical | — |
| `flows/flow-7-sla-breach.spec.ts` | Critical | — |
| `flows/flow-9-tenant-isolation.spec.ts` | Security | — |
| `flows/flow-ai-chat-stream.spec.ts` | Critical | 3 |
| `flows/flow-ai-investigation.spec.ts` | Critical | 3 |
| `flows/flow-ai-tool-rbac.spec.ts` | Security | 2 |
| `flows/flow-ai-triage.spec.ts` | Critical | 1 |
| `flows/flow-auth-journey.spec.ts` | Critical | — |
| `full-e2e.spec.ts` | Regression | — |
| `golden/dashboard.spec.ts` | Regression | 11 |
| `happy-path.spec.ts` | Smoke | — |
| `incidents.spec.ts` | Regression | — |
| `integration.spec.ts` | Regression | — |
| `isolated-stack-guard.spec.ts` | Smoke | — |
| `knowledge.spec.ts` | Regression | 1 |
| `licenses.spec.ts` | Regression | — |
| `login.spec.ts` | Smoke | — |
| `module-access.spec.ts` | Security | — |
| `msp-workflow.spec.ts` | Critical | — |
| `multi-tenant/tenant-isolation.spec.ts` | Security | — |
| `navigation.spec.ts` | Smoke | — |
| `performance-budgets.spec.ts` | Regression | 2 |
| `problems.spec.ts` | Regression | 3 |
| `prod-button-test.spec.ts` | Regression | — |
| `prod-diagnostic.spec.ts` | Regression | — |
| `register.spec.ts` | Smoke | — |
| `releases.spec.ts` | Regression | — |
| `responsive-layout.spec.ts` | Regression | — |
| `role-admin.spec.ts` | Security | — |
| `role-agent.spec.ts` | Security | — |
| `role-end-user.spec.ts` | Security | — |
| `roles/approver.spec.ts` | Critical | — |
| `roles/end-user.spec.ts` | Critical | — |
| `roles/engineer.spec.ts` | Critical | — |
| `roles/sd-manager.spec.ts` | Critical | — |
| `roles/security.spec.ts` | Security | — |
| `roles/super-admin.spec.ts` | Critical | — |
| `roles/tenant-admin.spec.ts` | Critical | — |
| `screenshot.spec.ts` | Regression | — |
| `screenshots.spec.ts` | Regression | — |
| `security.spec.ts` | Security | — |
| `service-catalog.spec.ts` | Regression | — |
| `sla.spec.ts` | Regression | — |
| `soak.spec.ts` | Regression | 1 |
| `tenant-provisioning.spec.ts` | Regression | — |
| `ticket-flow.spec.ts` | Smoke | — |
| `ticket-type-full-chain.spec.ts` | Critical | — |
| `tickets.spec.ts` | Regression | 4 |
| `workflow-node-test.spec.ts` | Critical | — |
| `workflow.spec.ts` | Critical | — |

分级小计：Smoke 9 / Critical 28 / Regression 28 / Security 10 = 75。

## 3. skip 现状（与台账对齐）

| 口径 | 文件数 | 处数 | 与台账关系 |
|:---|---:|---:|:---|
| `origin/main@8f6f90c11`（本清单基线） | 16 | 52 | **与 `e2e-skip-inventory.md` 12-17 盘点一致，docs-gate 绿** |
| 本地 main `4bc700348`（r116，未推送） | 17 | 53 | 差 1 = `multi-tenant/tenant-isolation.spec.ts` 新增 `test.fixme(true, 'MSP 聚合需父子租户夹具…')`；**r116 push 前必须同步台账 52→53，否则 docs-gate 红** |

- 分类构成（台账口径）：`P` 计划占位 11 / `G` 环境开关 14 / `D` 数据依赖裸跳过 27。
- ⚠️ 永久禁用：`flows/flow-ai-tool-rbac.spec.ts` 两处 `test.skip(true, …)` 条件硬编码，等价于该业务能力永远无断言在跑（台账 §4 治理项 P1）。
- 治理前置：27 处 `D` 类裸跳过补 reason 前，**不得把含裸跳过的 spec 接入必跑层**（否则报告里的"通过"含静默跳过）。

## 4. 场景 A–G → spec 映射

执行映射与证据链见 `docs/quality/business-scenario-matrix.md`（Scenario → Test Case → UI → API → DB → Audit → Evidence）。本表只列主责 spec 归属：

| 场景 | 主责 spec（分级） | 执行状态（r118） |
|:---|:---|:---|
| A 企业内部 IT 服务台 | `business-flows/ticket-lifecycle`（C）、`business-flows/approval-workflow`（C）、`roles/*`（C） | 未执行（浏览器证据缺，QA-0305） |
| B 物流仓储设备故障 | `business-flows/incident-escalation`（C）、`flows/flow-1-incident-to-change`（C）、`flows/flow-3-major-incident`（C） | 未执行 |
| C 制造工厂设备运维 | `business-flows/change-approval`（C）、`ai-approval-expired-state`（R）、`workflow`（C） | 未执行（**任务书优先补齐**） |
| D 工业园区综合运维 | `flows/flow-2-5-6-8`（C）、`business-flows/sla-monitoring`（C）、`flows/flow-7-sla-breach`（C） | 未执行（**任务书优先补齐**） |
| E 医院设备与 IT 运维 | `flows/flow-10-knowledge`（C）、`business-flows/problem-rca`（C）、`knowledge`（R） | 未执行 |
| F 企业数据库变更治理 | `business-flows/change-review-management`（C）、`changes`（R）、`roles/approver`（C） | 未执行 |
| G 多租户 SaaS 客户交付 | `multi-tenant/tenant-isolation`（S）、`msp-workflow`（C）、`tenant-provisioning`（R）、`flows/flow-9-tenant-isolation`（S） | 部分（隔离栈基础隔离 PASS，r110 验收；场景级证据未串联） |

> 分级缩写：C=Critical、S=Security、R=Regression。

## 5. 三层执行设计 vs 当前接线

| 层 | 范围 | 触发 | 目标执行数 | 当前实际执行 | 状态 |
|:---|:---|:---|---:|:---|:---|
| L1 PR 冒烟 | Smoke 9 | `pull_request` | 9 | **0**（frontend-ci 无 E2E 步骤） | 未接线 |
| L2 main 关键回归 | Critical 28 + Security 10 | `push` main | 38 | **1**（ga-gate 仅 `ticket-type-full-chain.spec.ts`，`1 passed (5.4s)`） | 未接线 |
| L3 定时全量 | 全部 75 | `schedule` | 75 | **0**（无 schedule E2E workflow） | 未接线 |

当前 CI 的 E2E 五元组（ga-gate，唯一执行点）：**总数 75 / 执行 1 / 通过 1 / 失败 0 / 跳过 74（未执行，非 PASS）**。

接线共性要求（沿用 ga-gate 已验证先例）：

- runner 钉 `ubuntu-24.04`（playwright 1.58.2 不支持 26.04）；
- 隔离栈 fail-closed：`ITSM_E2E_ISOLATED_STACK=1` 时必须显式 `PLAYWRIGHT_BASE_URL`，否则 throw；
- 产物保留：`trace/screenshot/video: retain-on-failure` + HTML/JSON 报告 `retention-days: 14`；
- 每层产出五元组与失败证据（截图 / Trace / Network / Console / API / DB 快照，见 `customer-acceptance.md` §3）。

## 6. 与既有文档的关系

| 文档 | 角色 |
|:---|:---|
| `docs/testing/e2e-skip-inventory.md` | skip 事实台账（机械绑定门禁），本清单第 3 节与其对齐 |
| `docs/testing/e2e-conventions.md` | spec 编写规范（golden / multi-tenant 项目与 tag 约定） |
| `docs/quality/customer-acceptance.md` §2–§3 | 场景 A–G 证据位模板与采集要求 |
| `docs/quality/business-scenario-matrix.md` | Scenario → Test Case → UI → API → DB → Audit → Evidence 执行映射 |
| `docs/quality/release-gates.md` | Gate 3（业务闭环）/ Gate 5（交付）判据来源 |
