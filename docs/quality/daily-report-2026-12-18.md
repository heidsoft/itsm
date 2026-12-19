# 每日研发报告 — 2026-12-18（V5.1 r118，产品质量收敛与发布门禁专项）

> 状态口径：**[HEAD实测]** 本轮在当前 HEAD 亲手执行所得 ｜ **[历史证据]** 引用既有 CI/文档记录 ｜
> **[部分验证]** 只覆盖子集 ｜ **[未执行]** 本轮未跑 ｜ **[阻塞]** 需人工/外部条件。
>
> 本轮交付物：本报告、`docs/quality/release-readiness.md`（NO-GO 判定）、
> `docs/quality/business-scenario-matrix.md`（场景 A–G 证据链矩阵）、
> `docs/testing/e2e-suite-inventory.md`（75 spec 分级清单 + 三层执行设计）、
> `docs/quality/defect-backlog.md`（QA-0363 登记）。

## 1. 基线状态（[HEAD实测]）

| 项 | 值 |
|:---|:---|
| origin/main | `8f6f90c11` fix(ai): 对齐知识搜索契约并按事件权限检索历史记录（12-17） |
| 本地主树 main | `4bc700348` **领先 origin/main 1 个提交未推送**（V5.1 r116：多租户隔离 E2E 空壳 spec 重写，ledger `2026-12-18-r116-iso-spec` 认领中） |
| 主树未提交 WIP | `handlers/bpmn/ai_generator.go`(M) + 4 个新测试/脚本(??)，ledger `2026-12-17-qa-fixes-1`（16 认领 / 0 提交）持有——**非本会话，不触碰** |
| 开放 PR | 8 个（#320 #322 #324 #325 #326 #327 #328 #329），全部 `MERGEABLE`、base=main |
| main required checks | **双红**：`Lint` failure + `Swagger Docs Freshness` failure（run `50040502265`，main 提交自身即红）→ 全部在途 PR 的合并通道被阻断 |
| 本会话分支 | `docs/v5.1-r118-release-readiness`（基于 origin/main，零代码改动） |

## 2. P0 基线恢复：Lint / Swagger 失败真实根因（[HEAD实测]）

### 2.1 Lint（gofumpt）红 —— 两层根因

- **直接根因**：pinned `gofumpt v0.7.0 -l` 实测报 **5 个文件漂移**（本地 pin 版与 CI 同版复现一致）：
  `itsm-agent/internal/human/reviewer_test.go`、`itsm-agent/internal/pr/creator.go`、
  `itsm-backend/handlers/ai/conversation_tenant_guard_test.go`、
  `itsm-backend/internal/services/report_export_service.go`、`scripts/verify-acl-coverage.go`。
- **机制根因（门禁盲区）**：backend-ci 的 Lint step 实际执行的是 `cd itsm-backend && test -z "$(gofumpt -l .)"`
  （run `50184350566` 日志逐字取证）→ **只查后端子树**。`itsm-agent/`、`scripts/` 下的 `.go` 文件
  **永不被该检查覆盖**，漂移可长期潜伏；一旦有后端提交触发全仓视角的检查即集中爆发。
- **为何带病进 main**：引入提交 `2e764ebc9`（itsm-agent×2）、`1bf3d244d`（scripts×1，其 check-runs 实录
  `Lint=failure` 仍被合入）、`b92a46279`/`6d6eb37e6`（后端两文件，check-runs 为空）——即**历史合并未以
  Lint 通过为硬约束**，且 paths 过滤（`itsm-backend/**`）使部分 push 根本不触发 backend-ci。

### 2.2 Swagger Docs Freshness 红

- **根因**：`POST /api/v1/analytics/export` 迁移到 `/api/v1/tickets/analytics/export` 后，
  已提交的 `itsm-backend/docs/{docs.go,swagger.json,swagger.yaml}` 未重新生成。
  本轮 `make swagger-gen` 复现：3 文件出现 90+/90− 行 diff（路径条目搬家），**stale 实锤**。
- **连带**：swag 生成时对 `dto.CreateSLADefinitionRequest.businessHours` 等 example value 有
  parse error 警告（[历史证据] run `50206010082` 日志），属生成器告警，非本次 stale 主因。

### 2.3 修复载体 = PR #324（[HEAD实测] 全绿待审批）

- 变更影响（8 文件）：swagger 3 文件重新生成（与本轮复现 diff 同源）+ 后端 2 文件格式化
  （`conversation_tenant_guard_test.go`、`report_export_service.go`，与 5 文件漂移中的后端两文件重合）+
  `CHANGELOG`/`product-audit`/`defect-backlog` 文档回填。
- CI：**31 checks 全 SUCCESS**（含 Lint、Swagger Docs Freshness、Test、Build、Fresh install、GA Gate）；
  `mergeable=MERGEABLE` 但 `mergeStateStatus=BLOCKED`、**reviews=[] 零审批** → 真因是
  `required_approving_review_count=1`，**不是检查**。GitHub 禁自批，须人工审批。
- **缺口**：#324 只覆盖 5 个漂移文件中的**后端 2 个**；`itsm-agent`×2 + `scripts`×1 的漂移
  因 CI 盲区不在其修复面内——合并 #324 后 main 的 `Lint` 会转绿（因它只查 itsm-backend），
  但**全仓 gofumpt 仍报 3 个文件**（本轮实测），盲区缺陷须单独收口（见 §7 QA-0363）。

## 3. 一致性核对（Ent / 迁移 / Swagger / API）

| 检查 | 结论 | 状态 |
|:---|:---|:---|
| Ent schema ↔ 生成代码 | CI `Ent generated code drift=SUCCESS`（#324 checks）；本机 `entgen.sh --check` 被内存护栏 fail-closed 拦下（需 6000MB，本机可回收 5861MB） | [历史证据]+[阻塞]本机资源 |
| 数据库迁移 ↔ schema | 验收栈实测 `readyz`：`schemaVersion=required=025_add_ai_feedback_suggestion_binding`、`baselineVersion=required=1.0.0`，102 条迁移对齐 | [HEAD实测]（r110 验收栈） |
| Swagger ↔ 路由注解 | #324 合并前 stale（§2.2）；#324 分支 `Swagger Docs Freshness=SUCCESS` | [部分验证]（#324 分支绿，main 红） |
| API 契约 ↔ TS 类型 | CI `API Contract Check=SUCCESS`、`API Field Naming Check=SUCCESS`、`Backend Route Registration Check=SUCCESS` | [历史证据]（#324 checks） |

## 4. 8 个在途 PR：依赖、冲突风险、测试证据与合并顺序（[HEAD实测]）

| PR | 规模 | 改动域 | 冲突风险 | 测试证据 | 备注 |
|:---|--:|:---|:---|:---|:---|
| **#324** | 8 | swagger 重生成 + 后端 2 文件格式化 + 文档 | **低**（基线修复，唯一动 swagger 者） | 31 checks 全绿 | **第一优先**：恢复 main required checks 的钥匙 |
| #326 | 3 | 纯文档（audit/台账/CHANGELOG） | 中（与 #324 同改 `product-audit.md`/`defect-backlog.md`/`CHANGELOG.md`） | 13 SUCCESS+1 FAILURE（基线传导） | #324 之后 rebase |
| #327 | 8 | 评论/附件租户隔离（QA-0350）+ release-gates/coverage 文档 | 中（台账/CHANGELOG 段末） | 21 SUCCESS+2 FAILURE（基线传导） | 与 #328/#329 同族，按编号序合 |
| #328 | 4 | 知识作者租户（QA-0351）+ 台账 | 低-中（台账/CHANGELOG） | 同上 | 同上 |
| #329 | 5 | 工单视图创建人租户（QA-0352）+ 台账 | 低-中（台账/CHANGELOG） | 同上 | 同上 |
| #320 | 4 | 工单所属部门租户限定 | 低（独立域 ticket_category） | 同上 | 可与租户族并行审 |
| #322 | 4 | 评分统计租户限定（QA-0346） | 低（独立域 ticket_rating） | 同上 | 同上 |
| #325 | **43** | 预览加固：SSO/BPMN/AI/connector/CMDB/前端多页 | **高**（面最广，含 `handlers/ai/`，与 #324 同目录不同文件） | 23 SUCCESS+2 FAILURE（基线传导） | **最后合**：先 #324 恢复门禁，再逐域评审 |

**依赖关系结论**：
1. `#324 → 其余全部`（恢复 required checks 前，其它 PR 的「绿」都带着基线双红的噪声）。
2. `#326 → #324 后`（同文件段末冲突：`product-audit.md`/`defect-backlog.md`/`CHANGELOG.md`，按纪律
   **冲突保留双方条目**，不按行号定位）。
3. `#327 → #328 → #329`（同族租户隔离修复，建议同批 rebase 到 #324 合并后的 main 再按序合，
   避免台账段末三方冲突）。
4. `#320`/`#322` 独立域，随时可合（仍受基线双红阻塞 → 排在 #324 后）。
5. `#325` 体量最大、面最广，**最后评审合并**；合并前须逐域过测试证据（其 43 文件含多个子系统）。
6. **合并方式**：全部 `mergeable=MERGEABLE`、base=main，无历史 PR 需要改 base；rebase 串行依赖
   ——一批先全部 rebase 到同一起点（#324 合并后的 main）再按上述顺序合。

**合并执行属人工审批事项**（§6），本轮未合并任何 PR。

## 5. E2E 回归体系现状（详见 `docs/testing/e2e-suite-inventory.md`）

- **清单**：75 spec（tests/e2e 下；根目录另有游离副本 `prod-button-test.spec.ts`），
  分级 **Smoke 9 / Critical 28 / Regression 28 / Security 10**（[HEAD实测] 脚本归类）。
- **skip**：[HEAD实测] 双口径——`origin/main@8f6f90c11`（本分支基线）**16 文件 / 52 处**，
  与 `docs/testing/e2e-skip-inventory.md` 台账 12-17 盘点一致（docs-gate 绿）；
  本地 main `4bc700348`（r116，未推送）**17 文件 / 53 处**，差 1 = r116 新增
  `multi-tenant/tenant-isolation.spec.ts` 的 `test.fixme(true,…)`（MSP 聚合夹具）——
  **r116 push 前须同步台账 52→53，否则 docs-gate 会红**。
  其中 `flow-ai-tool-rbac.spec.ts` 两处 `test.skip(true,…)` 为**永久禁用**（台账已标 ⚠️）。
- **CI 实际执行**（[HEAD实测] run `50227360042`）：常规 PR 的 `frontend-ci` **不跑任何 E2E**；
  `ga-gate` 起整栈后跑 API smoke + **仅 1 个 spec**（`ticket-type-full-chain`，`1 passed 5.4s`）
  + 产物归档（trace/screenshot/video retain-on-failure，retention 14d）。
  → **75 个 spec 中 CI 常态执行 1 个**；「PR 冒烟 / main 回归 / 定时全量」三层均未建立。
- **skip 治理**：已有机械绑定台账 + `e2e-skip-inventory.test.js` 守卫（改 skip 数不改表即红）✅；
  治理三步（补 reason / 修硬编码 skip / 挑 smoke 进 ga-gate）已写入台账 §4，**本轮未执行** [未执行]。

## 6. 人工审批事项（禁绕过分支保护、禁自批）

| # | 事项 | 说明 |
|:---|:---|:---|
| 1 | **审批合并 PR #324** | 31 checks 全绿、零审批 BLOCKED；合并后 main `Lint`+`Swagger Docs Freshness` 转绿，8 个在途 PR 解除基线阻断。**这是当前唯一的关键路径** |
| 2 | 按 §4 顺序审批其余 7 个 PR | #324 → #326 → #327→#328→#329 → #320/#322 → #325（rebase 后复验再合） |
| 3 | 授权本地 main 未推送提交 `4bc700348`（r116）走 push/PR 流程 | 属 ledger `2026-12-18-r116-iso-spec` 会话产出；push 前须同步 `e2e-skip-inventory.md`（52→53） |
| 4 | 确认 `flow-ai-tool-rbac.spec.ts` 永久 skip 的处置 | 改真实能力探测（台账治理路线第 2 步）或显式声明该能力不测 |

## 7. 本轮新登记缺陷

| ID | 级别 | 摘要 |
|:---|:---|:---|
| QA-0363 | P1 | backend-ci Lint 为 `cd itsm-backend` 子树检查，`itsm-agent/`、`scripts/` 下 `.go` 文件是门禁盲区——已致 3 文件漂移潜伏 main（`1bf3d244d` 实录 Lint=failure 仍合入），且 paths 过滤使部分 push 不触发检查 |

（已登记 `docs/quality/defect-backlog.md`。）

## 8. 结论状态总表

| 任务书要求 | 状态 |
|:---|:---|
| main/PR/本地/CI 状态核查 | [HEAD实测] §1 |
| Lint/Swagger 真实根因 | [HEAD实测] §2 |
| #324 审批状态与影响 | [HEAD实测] §4 |
| Ent/迁移/Swagger/API 一致性 | [部分验证] §3 |
| 8 PR 依赖/冲突/测试证据 | [HEAD实测] §4 |
| 按依赖顺序合并、恢复 required checks | **[阻塞] 待人工审批 §6-1/2** |
| E2E 清单/分级/skip 检查 | [HEAD实测] §5 + `e2e-suite-inventory.md` |
| PR/main/定时三层 E2E 执行 | [未执行]（设计已给出，待下轮接线） |
| 核心领域专项审查（工作流/CMDB/权限/SLA） | [未执行] 下轮 |
| 场景 C/D 真实闭环验收 | [未执行] 下轮（r110 已有 A 部分旅程与两租户 API 面） |
| 页面级租户隔离 | [部分验证]（r110 API 面两租户矩阵 PASS；页面面待补） |
| 交付可靠性（升级/备份/恢复/回滚） | [未执行] 下轮（首装 PASS 为 r31 历史证据） |
| UI 交互质量巡检 | [部分验证]（r110 巡检 6 页 PASS + 5 缺陷） |
| 发布判定 | **NO-GO**（见 `release-readiness.md`：Gate 1 双红 + Gate 6 不完整） |

## 9. 下一轮研发优先级

1. **[人工] 审批合并 #324** → 观察 main required checks 转绿 → 其余 PR 按 §4 顺序 rebase+合并。
2. **QA-0363 收口**：Lint 检查从 `cd itsm-backend` 改为全仓 `gofumpt -l .`（或补 itsm-agent/scripts 覆盖），
   同批格式化剩余 3 文件——与 #324 解除阻断同批或紧随其后，防止盲区再次潜伏。
3. **E2E 三层接线**：按 `e2e-suite-inventory.md` 把 Smoke 9 接入 PR 冒烟、Critical 28 接入 main 回归、
   全量接定时任务；先修 27 处裸 `test.skip()` 补 reason（台账治理第 1 步）。
4. **领域专项审查**（工作流审批节点运行验证优先）与场景 C/D 闭环验收。
