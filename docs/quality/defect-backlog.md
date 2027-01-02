# 商业化缺陷 Backlog

> 每项必须有：ID / 级别 / 影响范围 / 复现 / 根因 / 涉及代码 / 修复 / 回归 / 验收证据。
> 未验证的修复写「待回填」，不得预写「已通过」。

> **2026-12-19 台账恢复说明**：本文件曾在 `89b916cce`（合并 `origin/main` 进 `fix/v4-r104-rating-stats-tenant`
> 的 merge 提交）中因冲突解决误选「整文件替换」，一次性删除 728 行、44 条已修缺陷的完整验收证据，
> 并经 PR #322 合入 main；此后 main 上只剩 1 条（QA-0367）。本次从 git 历史逐条恢复：
> 基线取 `dfa79957f`（含 46 条的最全版本）、`2ac360674`（QA-0346）、`3a449b3a0`，
> 再并入 main 的 QA-0367、PR #332 的 QA-0360，共 55 条。
> 新登记条目（QA-0363 门禁盲区、QA-0365 跨租断言前提不成立）随各自实现 PR 提交，不在本文件。
> 同一编号曾被复用于两个不同缺陷（QA-0309 / 0336 / 0338 / 0340 / 0341 / 0342），
> 本次统一加 `a`/`b` 后缀区分，**正文内的交叉引用仍写原编号**——仅标题行带后缀。
> 缺陷编号规则见 `docs/audit/product-audit.md`；新增缺陷请勿复用已占用编号。
>
> **2026-12-19 测试矩阵恢复说明**：`docs/quality/test-coverage-matrix.md` 存在同源的截断问题
> ——main 上该文件被缩到 17 行（仅剩 r126 一节），而历史执行记录共 41 节 / 720 行。
> 本次一并恢复：以 PR #342 分支版本为基线（41 节中含 §r129），并入 PR #343 的
> §r130 与 PR #344 的 §r131，以及 main 的 r126 节。三个 PR 的共有节逐字相同
> （交叉验证：共有节内容差异为 0），恢复内容不引入任何新结论。

## QA-0523 — 规范改派入口 `PUT /api/v1/bpmn/tasks/:id/reassign` 不存在真实路由（P1，K1.7）

- **状态**：`OPEN` / `VERIFIED_DEFECT`（独立复验已完成；**代码修复由并行会话 `c13-reassign` 在途，本条目非修复 PR**）。
- **严重程度**：P1（对外公布的规范入口 404，任务责任归属变更能力在规范面上不可达；运维提示把用户指向该不存在的入口，兼容入口的 `:id` 语义又与规范任务路由冲突）。
- **影响范围**：`itsm-backend/handlers/bpmn/workflow.go:98-111`（`RegisterRoutes` 缺 reassign）、`handlers/bpmn/handler.go:89`（仅兼容前缀 `/api/v1/workflow` 注册）、`middleware/rbac_precheck_gen.go:964`（生成映射缺规范条目）、`internal/services/bpmn_pending_inventory.go:263`（运维提示）、`docs/api-reference.md`（全文无该接口）、前端 `itsm-frontend/src/lib/api/workflow-api.ts`（无 `reassignTask`，UI 无改派入口）。
- **复现**：真实主干 `7d9af64a7` 隔离栈（`itsm-backend:k17-reverify` + `pgvector/pgvector:pg17`）已认证请求 `PUT /api/v1/bpmn/tasks/1/reassign` → `404 {"code":4004,"message":"接口不存在"}`；同 id 调 `PUT /api/v1/bpmn/tasks/1/assign` → `404 资源不存在或已被删除`（handler 已进入），证明前者是 NoRoute 兜底而非业务 404。
- **根因**：`ReassignTask` handler 已实现且被兼容前缀使用，但规范 `RegisterRoutes` 从未登记该行；仓库没有任何 canonical↔compat 一致性守卫，兼容面手写维护导致规范面静默漂移。
- **修复**：待 `c13-reassign` 落地（注册行 + `go run ./cmd/authz-gen` 重生成 + `TestPrecheckMapIsFresh` + OpenAPI 契约 + 前端仅在确认不一致时补）。
- **回归用例**：必须覆盖规范入口可达（非 404）、无权限拒绝、终态拒绝、跨租拒绝、幂等不重复、同任务并发语义、审计失败全回滚。
- **验收证据**：[K1.7 QA-0523 独立复验](../audits/2027-01-02-k17-reassign-reverify.md)（含路由级/业务级 404 对照、真实 PG 审计列核对、Timeline 返回结构）。
- **未闭合**：浏览器端到端（前端无入口 + 生产口令不可得）、I-ATOMIC 故障注入回滚、同任务双事务并发实测。

## QA-0525 — `ReassignTask` 缺幂等短路与同任务并发乐观守卫（P1，K1.7 复验发现）

- **状态**：`OPEN`（本轮只取证不修复）。
- **严重程度**：P1（同一目标重复改派会写第二条 `reassigned` 审计事实并重置 `assigned_time`，审计无法用于追责；同一任务并发改派无乐观谓词，最后写入者胜）。
- **影响范围**：`itsm-backend/internal/services/bpmn_task_service.go:634-650`（无 `previousAssignee == 目标` 短路）、`:641-643`（条件更新只对 `independentTask` 生效）。
- **复现**：真实 PG 上对同一任务连续两次改派到同一用户 2 → `process_audit_logs` 出现 2 条 `reassigned`（`variables_before/after` 均为 `{"assignee":"2"}`），`process_tasks.assigned_time` 从 `13:12:59` 变为 `13:13:09`。
- **根因**：缺少「无实际归属变化即无副作用」的短路；非独立任务的条件更新没有 `assignee`/`status` 乐观谓词。
- **修复**：待定（建议：目标等于当前 assignee 直接返回成功且不写事实；非独立任务补条件更新并在冲突时返回 409）。
- **回归用例**：现有 `handlers/bpmn/bpmn_reassign_pool_postgres_test.go:147,181` 只覆盖「池=1 不自锁」与「不同任务并发」，需补「同目标重复改派零新增事实」与「同任务双事务并发冲突语义」。
- **验收证据**：同上复验报告 §5.2 / §6.1。
- **未闭合**：同任务真并发实测。

## QA-0526 — 生产镜像 OCI revision/version 为 unknown，无法反查源码 SHA（P2，交付可观测性）

- **状态**：`OPEN`。
- **严重程度**：P2（阻断「当前生产到底跑哪份代码」的可验证性；发布/回滚/事故复盘只能靠 tag 猜）。
- **影响范围**：`docker-compose.prod.yml` 的 `itsm-backend`/`itsm-frontend` 等镜像构建链路；实测生产配置环境 `itsm-backend:1.6.74-fe3aea5ce` 的标签为 `org.opencontainers.image.revision=unknown`、`version=unknown`。
- **复现**：`docker image inspect itsm-backend:1.6.74-fe3aea5ce --format '{{json .Config.Labels}}'`。
- **根因**：构建时未注入 `org.opencontainers.image.revision`（源码 SHA）；`VERSION` 构建参数只进入 tag，未落到 label。
- **修复**：待定（构建期注入 SHA 到 label，并在发布门禁校验 label 非 `unknown`）。
- **回归用例**：待补（发布前的 label 断言）。
- **验收证据**：同上复验报告 §1 / §6.6。
- **未闭合**：生产环境当前实际源码 SHA 仍未知。

## QA-0527 — QA-0522 的真实 PostgreSQL 守卫未接入 CI 门禁（P2，门禁缺口）

- **状态**：`OPEN`（PR #555 自述"本轮未接入"，目前只有 sqlite 证据）。
- **严重程度**：P2（领取写审计只在 sqlite 上验证；PG 方言/事务行为回归时门禁不会红）。
- **影响范围**：`.github/workflows/pg-integration-guard.yml`（无 claim 承接 DSN 与零 SKIP 哨兵）；`itsm-backend/handlers/bpmn/task_claim_audit_test.go`（PR #555 新增用例）。
- **复现**：全仓检索 workflow 内无 claim 相关 DSN；PR #555 diff 第 246-248 行自述未接入。
- **根因**：`pg-integration-guard.yml` 在本轮并行期间被他人占用，未同批接入。
- **修复**：待定（补 DSN + 建库 + 零 SKIP 哨兵三步）。
- **回归用例**：`task_claim_audit_test.go` 的 PG 版本。
- **验收证据**：PR #555 diff 自述 + 本报告 §6.5。
- **未闭合**：未与 #555 合并顺序协调。

## QA-0519 — SLA 统计合规率按二元组匹配违约：跨域同 ID 串号 + 查询错误被吞成 100% 达标（P1，V2.6）

- **状态**：FIXED（PR #552 待合并；隔离树 `/private/tmp/itsm-qa0517-sla-metrics-identity`）。
- **编号治理**：本缺陷原占 QA-0517，与已合并 PR #547（事件取消终态与 SLA 生命周期同事务收口，QA-0517）撞号；保留 QA-0517 归 #547，经 `qa-id-allocator.py allocate` 改号 **QA-0519**（原 QA-0517 → QA-0519，PR #552 分支名 `fix/qa0517-sla-metrics-resource-identity` 为历史名）。另：main 上 `pg-integration-guard.yml` 中 #547 的 step 名仍写 `(QA-0506)`，属 #547 合并时未随改号清理的历史残留，登记待后续治理。
- **严重程度**：P1（统计读数失真：同租户内同数字 ID 的事件/问题违约被计为工单违约；数据库/上下文查询失败时静默按「无违约」计算 → 假 100% 合规率，违反 INV-01/INV-05/INV-08）。
- **影响范围**：`itsm-backend/internal/services/sla_monitor_service.go` `CalculateSLAMetrics`；生产链路 `tickets/analytics` 页 SLA 达标率卡片 → `GET /api/v1/tickets/stats` → `handlers/ticket GetStats → attachSLACompliance`。
- **根因**：`sla_violations` 为多态表（`ticket_type ∈ ticket/incident/problem`），违约判定只按 `(tenant_id, ticket_id)` 匹配、缺 `ticket_type='ticket'`；且 `hasViolation, _ := ...Exist(ctx)` 丢弃查询错误。
- **修复**：补 `slaviolation.TicketTypeEQ("ticket")` 使身份为 `(tenant_id, ticket_type, ticket_id)` 三元组；查询错误上抛（handler 对 nil 渲染为不可用而非数字）。
- **回归用例**：`itsm-backend/internal/services/sla_metrics_resource_identity_postgres_test.go`（真实 PG 3 例：跨域同 ID 串号/租户隔离/查询错误上抛；DSN `ITSM_SLA_METRICS_IDENTITY_DSN`，已接 `pg-integration-guard.yml` 零 SKIP 哨兵 PASS=3）。RED 2 FAIL + 1 PASS（租户隔离基线）→ 修复后 3/3 PASS 0 SKIP；反向中和 A（去 TicketTypeEQ）与 B（吞 err）均精确转红，逐字还原后全绿。
- **验收证据**：见 [V2.6 审计](../audits/2027-01-02-qa0519-sla-metrics-resource-identity.md)（查询矩阵、T 矩阵、三套统计口径对照、Golden Dataset 设计、V2.7 候选）。浏览器验收 NOT_RUN（本机运行中容器属并行会话）。
- **未闭合**：同族缺 `ticket_type` 残留（`GetSLAComplianceData` 生产路由 `/api/v1/dashboard/sla-data`、`calculateSummary`、`GetDashboardMetrics` 三处、`GetSLAComplianceByDefinition`）；三套统计口径分歧需产品决策；N+1 查询优化；INV-11 时区口径。

## QA-0518 — 审批中心误报待指派、实例详情丢失业务键（P1）

- 复现与影响：直接指派的审批任务仍显示“待指派”，从实例详情无法核对业务键。见 [QA-0513 遗留证据](../audits/2027-01-02-c11-history.md)。
- 根因与修复：审批中心 page.tsx 只看 created，现结合 assignee 显示；workflow-api.ts 在启动及详情转换中遗漏 businessKey，现与列表保持一致，WorkflowInstanceDetail.tsx 直接读取类型字段。
- 回归与验收：[定向测试与隔离栈复验](../audits/2027-01-02-c12-facts.md)。待主干集成和人工验收。

## QA-0384 — 审批组四条写路径按主键裸写跨租改写/销毁他租组（P1，P0-04 写路径租户谓词缺失）

- **严重程度**：P1（P0-04 租户数据边界；读校验通过后按全局主键 UPDATE/DELETE，读与写之间行归属变化时本租请求可改写/删除他租组、往他租组挂成员或移除他租组成员）。
- **影响范围**：`itsm-backend/handlers/group/service.go` 的四条写路径——`UpdateGroup`（PUT `/api/v1/groups/:id`）、`DeleteGroup`（DELETE `/api/v1/groups/:id`）、`AddUserToGroup`（POST `/api/v1/groups/:id/members`）、`RemoveUserFromGroup`（DELETE `/api/v1/groups/:id/members`）。四者都先按 `ID + TenantID` 做读校验，随后用 `UpdateOneID`/`DeleteOneID` 按全局主键写。
- **复现步骤**：① 建租户 A/B 与 A 租用户；② 在 A 下建审批组；③ 在读校验与写之间把组行迁到 B 租（ent Query 拦截器在首次 `GroupQuery` 命中后执行 `SetTenantID(B)`，确定性复现 TOCTOU）；④ 以 A 租调用四条写路径 → 修复前全部返回 nil（HTTP 200），B 租组的描述被改写 / 组被删除 / 成员被增删。
- **根因**：读校验与写语句分离，写侧没有租户谓词。与 QA-0376（change_review 评审组成员写路径）同族，是读面富化家族（QA-0346…QA-0382）之外独立的**写路径越权面**。
- **额外发现（ent 语义）**：`UpdateOneID(...).Where(tenant).AddMembers(u)` 的**纯边更新**不会执行带谓词的 UPDATE——ent `sqlgraph.updater.node` 在 `update.Empty()` 时跳过谓词直接改边；因此边写路径必须同时写一个字段（`SetUpdatedAt`）让带租户谓词的 UPDATE 真实执行。反向探针 E（仅保留 `Where`、去掉 `SetUpdatedAt`）仍为假绿，已纳入证据。
- **涉及代码**：仅 `itsm-backend/handlers/group/service.go`（四处写语句）+ 新增 `handlers/group/write_path_tenant_guard_test.go`（5 例）+ `internal/layering/testdata/user_enrichment_exceptions.tsv` 行号指纹 1 行（新增 `time` import 使 `ListGroups WithMembers` 由 `75:3` 移至 `76:3`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变。
- **修复**：四条写语句把 `group.TenantIDEQ(tenantID)` 钉在 UPDATE/DELETE 上；写侧未命中（`ent.IsNotFound`）返回与读校验相同的「组不存在或无权访问」，不新增状态码；边写路径叠加 `SetUpdatedAt(time.Now())`。
- **回归用例**：`TestUpdateGroupWriteCarriesTenantScope`、`TestDeleteGroupWriteCarriesTenantScope`、`TestAddUserToGroupWriteCarriesTenantScope`、`TestRemoveUserFromGroupWriteCarriesTenantScope`（ent Query 拦截器确定性制造 TOCTOU + 断言他租行外部事实未变）、`TestGroupWritesSameTenantStillSucceed`（本租正控制，防「一律拒绝」式伪修复）。
- **验收证据**：修复前 4 例精确红（`An error is expected but got nil`）、正控制绿；反向注入 A/B/C/D 各只摘一处写侧谓词（`MATCH_COUNT=1` 可编译）→ 各自仅对应负例红、其余绿（判别力独立）；探针 E（仅摘 `SetUpdatedAt` 保留 `Where`）红；`cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL`（SHA256 `5720da3ae50233ebd2f76f9d924bbb28ac1be74b51aa45dfb01cbf0829384b14`）；`go test ./handlers/group ./internal/layering -count=1` PASS；`check-repo-go-quality.sh` PASS（gofumpt v0.7.0 / vet / build）。详见测试矩阵 r151 节与 `output/v7.11-r151-commercial-quality-report.md`。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补审批组写路径单点。

## QA-0381 — BPMN 候选审批组跨租成员泄漏（P1，P0-01 工作流待办归属 + P0-04 租户隔离）

- **严重程度**：P1（流程可发布、任务可创建，但候选审批人可落到他租账号；不直接篡改工单状态，故非 P0）。
- **影响范围**：`GroupResolver.ExpandGroupsToUsers` 的全部消费方——BPMN 任务实例化写入 `candidate_users`（`bpmn_process_executor.go:1219`）、审批链求值（`approval_chain_evaluation.go:324`）、审批服务（`approval_service.go:661`）、工单工作流（`ticket_workflow_service.go:1670`）；发布期就绪判定 `approversForGroupName` 同口径。
- **复现步骤**：① 建租户 A/B 及各自用户；② 在 A 下建审批组，把 B 的活跃用户挂进该组 M2M（模拟历史脏边/误配）；③ 用 A 租户调用 `ExpandGroupsToUsers(ctx, tenantA, "approvers-qa0381")` → 修复前 `userIDs=[A,B]`、用户名 CSV 回显 `STRANGER-B`；④ 同一组在发布期被判「可发布」，与运行时不应分派他租用户的事实不对称。
- **根因**：`Group.Query().Where(group.TenantID(tenantID))` 正确，但 `WithMembers()` 只加载 M2M 关联用户，不带租户谓词；`ActiveGroupMembers` 只过滤 `Active`，不校验 `TenantID`。守卫例外清单（QA-0374）曾把这两处登记为「待验证实例租户边界」。与 QA-0380（组成员读面泄漏）是同一条边的**不同消费点**：QA-0380 修展示，本项修工作流候选解析。
- **涉及代码**：`itsm-backend/service/bpmn/bpmn_group_resolver.go`、`itsm-backend/internal/services/bpmn_process_definition_service.go`；回归在 `service/bpmn/group_resolver_tenant_test.go`（新增）与既有 `internal/services/bpmn_publish_approval_readiness_test.go`（并入，C.6.4 388 不变）；守卫例外清单 2 进 0 出。零 schema/迁移/路由/权限码/API 契约/前端变更。
- **修复**：两处 `WithMembers()` 改为 `WithMembers(func(q *ent.UserQuery){ q.Where(user.TenantIDEQ(tenantID)) })`，谓词随 request 租户下推到 SQL；查不到即视为本租无成员，保留 fail-closed 诊断，不回退裸主键。
- **回归用例**：`TestExpandGroupsToUsersTenantScope`（他租 ID/用户名不出现在候选 + 本租成员正控制）、`TestPublishApprovalReadiness_CrossTenantMemberNotApprover`（混杂组可发布且只有他租成员时不可发布 + 诊断文案）。
- **验收证据**：红前置两例精确红（`[]int{1,2} should not contain 2`；`Should be false` / reason 空）；两路反向注入（分别中和一处谓词，`MATCH_COUNT=1` 可编译）各自精确红且另一例仍绿；`cp`+`cmp` 两次逐字恢复 BYTE_IDENTICAL；守卫 `go test ./internal/layering -run TestReadFaceEnrichment` PASS（retire 2 条旧指纹后棘轮仍绿）。命令与结果见测试矩阵 r145 节。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补工作流候选解析与发布判定两处单点。存量脏成员只读检查尚未对生产环境执行。

## QA-0377 — 自动化规则创建人跨租户引用（P1）

- 复现与根因：租户 A 的规则引用租户 B 的用户。单列外键不保证租户一致，旧查询可返回 B 的身份，创建也未验证归属。
- 修复：[PR #362](https://github.com/heidsoft/itsm/pull/362) 在 ticket_automation_rule_service.go 约束创建人查询，拒绝无效写入。
- 回归与证据：见测试矩阵 QA-0377。历史数据只读检查见 itsm-backend/sql/check_ticket_identity_scope.sql，尚未对存量环境执行。

## QA-0301 — 事务内二次借连接缺少静态防线（P1）

- **影响范围**：任何「已开启 `*sql.Tx`/`*ent.Tx` 后调用 `database.WithTenantSQL`」的代码路径。
  池=1 时请求静默挂死（无 error/无日志/无超时）；池=N 时并发占满池，退化为偶发慢。
- **复现步骤**：r25 原缺陷在 `handlers/change.TransitionStatus`：单连接池下点「通过/驳回」，请求永不返回。
  本轮缺陷形态是**防线缺失**：构造任意持有 tx 的函数调用 `WithTenantSQL`，现有门禁不会失败。
- **根因**：r25 只修了已发现的两处调用点；没有静态守卫，后续把池读包进事务会重新引入同类挂死。
- **涉及代码**：`itsm-backend/database/tenant_sql.go`、`itsm-backend/handlers/change/service.go`（已修）；
  守卫落在 `itsm-backend/internal/layering/tx_connection_scope_guard_test.go`。
- **修复**：新增 AST 守卫——函数持有事务句柄（`*sql.Tx`/`*ent.Tx`，或 `BeginTx`/`Begin`/`Tx`/`RawTx` 赋值）
  且同一函数体出现精确命名 `WithTenantSQL` 调用 → FAIL。`WithTenantSQLTx` 不算；注释文本不算。
- **回归**：`TestTxScopeGuardAnalyzerFixtures`（5 阳性 / 5 阴性夹具自证分析器）+
  `TestProductionCodeHasNoTxScopePoolBorrow`（全仓生产文件零违规 + 扫描数下限防假绿）。
- **验收证据**：11 夹具 + 全仓扫描 PASS；反向注入精确命中 `database/zzz_guard_probe_tmp.go:10`
  并 EXIT=1，删除后复绿。命令与结果见 `test-coverage-matrix.md`，PR body 记录注入过程。

## QA-0374 — 读面用户富化裸主键反查缺静态防线（P1，防线缺失 / 预防）

**更新（da23fc4a6）** 当前实现按 Go 语法树及 Ent 用户关联逐处核对例外。文件、调用位置、函数、方法与表达式摘要必须匹配，新增调用与失效例外均会失败。历史例外只表示待复核，不代表安全。

### 初版历史记录（已被上述实现取代）


- **严重程度**：P1（不直接产生新的泄漏点，但已有十次同族复发，缺守卫意味着第十一次必然发生）。
- **影响范围**：`itsm-backend/handlers/`、`internal/services/`、`service/` 下全部生产 `.go` 文件（当前 494 个）。任何新增的 `.User.Get(ctx, id)` / 无谓词 `WithUser()` / `WithUploader()` 富化点都不会被 CI 拦截。
- **复现步骤**：① 在任一生产文件新增一个函数，写 `_, _ = c.User.Get(ctx, id)`；② 运行 `go test ./internal/layering -run TestReadFaceEnrichmentScopeRatchet`；③ 修复前该目录无任何守卫，命令只跑既有测试、不会因新调用失败（缺陷=防线缺失）。历史证据：QA-0346/0350/0351/0352/0368/0369/0370/0371/0372/0373 十次逐函数修复，均无预防机制。
- **根因**：逐点修复模式只覆盖已发现的函数；读面富化是「主查询带租户谓词、展示字段另走裸主键反查」的独立越权面，代码评审与运行时测试都无法保证下一个人不重复。
- **涉及代码**：新增 `itsm-backend/internal/layering/read_face_enrichment_scope_guard_test.go`；零业务代码 / schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：新增棘轮守卫——扫描上述三个目录的生产 `.go`（排除 `_test.go`），精确匹配 `.User.Get(` 与零参数 `WithUser()`/`WithUploader()`；命中总数从 `origin/main@29eb9a34d`（#359 合入后）实测基线 23 起只允许下降，上升即 FAIL 并列出文件与计数。`User.Query().Where(...TenantID...)` 与带回调的 `WithUser(func(q *ent.UserQuery){...})` 不计入；扫描文件数下限 400、命中文件数下限 10，防目录缺失/过滤过宽导致空守卫。
- **回归用例**：`TestReadFaceEnrichmentScanner_DetectsBareCalls`（3 处裸调用精确命中）、`TestReadFaceEnrichmentScanner_IgnoresScopedCallsAndTests`（租户收窄形态不计入、`_test.go` 排除）、`TestReadFaceEnrichmentScopeRatchet`（全仓 23≤23 + 下限防假绿）。
- **验收证据**：三例修复后全绿；反向注入 A（中和 `User.Get` 正则）精确红 2 vs 3、B（中和 `WithUser|WithUploader` 正则）精确红 1 vs 3、C（向生产文件注入一条真裸调用）棘轮精确红 24>23；四次均 `cp`+`cmp` 逐字恢复 BYTE_IDENTICAL。命令与结果见 `test-coverage-matrix.md` §r139。
- **注释处理**：扫描器用 `go/scanner` 抹除注释 token（保留偏移），避免上游 #359 在注释里写旧调用串被误计；反向注入 D（跳过抹除）精确红 2 vs 0。
- **未闭合**：现有 23 处中部分为认证路径/存在性校验/审计姓名富化，本轮不批量改写（避免无关重构）；两租户 IDOR 全矩阵、真实 PG、Playwright E2E 未执行，Gate 4 仅补静态防线。

## QA-0302 — 潜伏的 22 处池读未纳入事务感知（P2，潜伏）

- **影响范围**：`internal/services/dashboard_repository.go`（3 处）、
  `handlers/cloudsignal/repository_impl.go`/`bridge_repository.go`（19 处）等。
- **复现步骤**：当前均为独立请求路径，**不构成现网缺陷**；把它们包进 `WorkflowTx` 即变成 QA-0301。
- **根因**：`WithTenantSQL` 的契约前提是「调用方没有事务」，无类型系统约束。
- **涉及代码**：上述 22 处调用点；`database.WithTenantSQLTx` 是既有正确形态。
- **修复方案**：不批量改写（避免无关重构）；由 QA-0301 守卫在包事务时阻断，按需逐个迁移。
- **回归**：守卫的阳性夹具覆盖「BeginTx 局部 + 池读」与「RawTx 包装 + 池读」。
- **验收证据**：`grep -rn 'WithTenantSQL(' itsm-backend --include='*.go'` 静态清单。

## QA-0303 — 值班人员确认机制缺失（P0，能力缺口）

- **影响范围**：事件受理到 SLA 计时之间的责任边界。无确认动作即无法证明「故障已被正式受理」。
- **复现步骤**：`handlers/on_call` 存在排班 CRUD，但工作区成熟度矩阵登记「人员确认机制 = L0」，
  未找到确认/拒绝/超时升级入口。本轮仅静态核对，未做浏览器复现。
- **根因**：值班通知只有投递侧，缺人员回执状态机与 SLA 计时联动。
- **涉及代码**：`handlers/on_call/`、`internal/services/notification*`、SLA 计时入口（待定位）。
- **修复方案**：作为独立业务闭环切片实施，需先定审批语义与幂等/审计契约，不并入本轮。
- **回归**：待实现时补「确认→SLA 启动 / 拒绝→退回 / 超时→升级」三态判别用例。
- **验收证据**：本轮**未通过**；`SELECTED_LOOP.md`（工作区未跟踪文件）仅说明已选该闭环，非实现证据。
- **r72 更新（2026-12-12）**：三态回执契约已定稿入库（[docs/engineering/qa-0303-oncall-ack-contract.md](../engineering/qa-0303-oncall-ack-contract.md)）：
  pending/acknowledged/declined/escalated 四态闭集、幂等键 `(tenant_id, target_type, target_id)`、
  version CAS、审计字段、SLA 起算点方案 A/B（**待产品拍板，默认推荐 A**）、四切片实施计划。
  「需先定契约」的停滞根因已解除；实现（Slice A 领域内核起步）待 §5 拍板后启动。
  QA-0303 保持 P0 未闭合直至 Slice A–D 全部验收通过。
- **r79 更新（2026-12-13，本轮）**：按方案 A（保守，零 SLA 口径变更）完成 Slice A–D 实现：
  四态状态机 + 原生 SQL 迁移（唯一键/CAS/租户谓词）+ 4 路由 + `on_call:acknowledge` + 审计 +
  邮件派单幂等建 pending + 超时 CAS 升级 + 值班工作台前端；并修复审计发现的 `EscalateOverdue`
  死代码（新增 `AckDispatcher.RunEscalationWorker` 逐租户接线，反向验证中和后精确红）。
  **状态：实现完成、PR 待人工审批合并；P0 尚未闭合**（合并后 main 复跑门禁 + QA-0305 场景 A/B
  E2E 证据包方可关闭）。新发现 P1 `R79-2`：回执状态已 CAS 升级但审计 sink 失败时，调用方收到 500、
  重放得到 409，责任凭证与反馈不一致（`acknowledgement_service.go` decide/审计段）——登记下一轮，
  本批未修。详见 `docs/audit/product-audit.md` §3/§5。
- **r82 更新（2026-12-14，QA-0303 已合并 main / mergeCommit 9ee209fb6）**：`R79-2` 已修复——
  状态 CAS 与审计 INSERT 合入同一 PostgreSQL 事务（`DecideWithAudit` + `RecordAckTransitionTx`），
  审计失败整笔回滚、状态回 `pending`、同 version 可安全重放；确认/拒绝/升级三路径统一经
  `decideAtomically`。真实 PG 双路径回归 + 反向验证（中和后精确红、逐字恢复）通过。详见
  `docs/audit/product-audit.md` §9。QA-0303 的 P0 实现与证据链一致性均已闭合；
  余 QA-0305 场景 A/B E2E 证据包（前置 prod 重建）待验收。

## QA-0304 — 主工作树并行 WIP 污染提交快照（P1，流程）

- **影响范围**：主工作树 `/Users/heidsoft/Downloads/research/itsm` 当前有 12 个未提交文件
  （`ticket_comment/*`、`datascope.go`、`router/*`、`middleware/ticket_read_scope*` 等）。
- **复现步骤**：在该树提交任一 tracked Go 文件，若其依赖未跟踪的 `ticket_read_scope.go`，
  快照在 CI 全新检出后会编译失败。
- **根因**：多会话共享工作树；没有每轮隔离。
- **涉及代码**：`git status --short` 输出所列文件。
- **修复**：本轮改用独立 worktree（`fix/v4-r30-tx-scope-guard`），从 `origin/main` 拉出；
  不动主工作树任何文件。
- **回归**：PR diff 文件清单核对（`gh pr diff --name-only`）。
- **验收证据**：`git worktree list` 与 PR 文件清单。

## QA-0305 — 场景 A–G 端到端证据缺失（P1，交付）

- **影响范围**：Gate 3 / Gate 6；客户验收无法签字。
- **复现步骤**：`tests/e2e/` 有 74 个 spec，但本轮未执行任何浏览器用例；
  无截图、Trace、Network Log、关键 DB 状态与审计记录的同场景串联证据。
- **根因**：自动化金字塔已有骨架，缺「按场景组织的可重复执行证据包」。
- **修复方案**：后续轮次逐个场景跑真实浏览器并落证据包；禁止直接改数据库代替用户操作。
- **验收证据**：本轮**未通过**，不得标记 E2E Passed。

## QA-0306 — 空卷首装门禁不校验身份/RBAC/服务目录基线（P1，门禁漏检，r31 已修复）

- **影响范围**：Gate 3 / Gate 5；P0-02「系统管理员、租户、组织、角色、权限、菜单、服务目录」初始化链在门禁视角不可见。
- **复现步骤**：在 r31 之前的 `scripts/fresh-install-gate.sh` 上，门禁只断言迁移入账/checksum、BPMN 模板、流程绑定、运营索引；把 seeder 的 `identity-rbac` 组件整体跳过（或削弱其内部 verify）后，`itsm-init` 仍可能退出 0，门禁照样 PASS。这不是假设：组件 apply/verify 是否在 CI 中被触发，门禁没有任何 SQL 级反证。
- **根因**：门禁断言集与初始化验收清单不对齐；把「seeder 自报成功」当成「基线真的落库」。
- **涉及代码**：`scripts/fresh-install-gate.sh`（唯一改动）；seeder 侧 `itsm-backend/pkg/seeder/initialization_adapter.go:87-115` 提供组件 apply/verify，未改动。
- **修复**：新增平台租户 `code=default`、启用且 `role=super_admin` 的 admin、`super_admin` 角色三处精确断言；并对 roles/permissions/menus/role_permissions/departments/teams/service_catalogs/service_catalog_items 加保守下限（来自空卷实测 20/173/101/745/14/10/22/16，阈值约取 7 成）。下限而非等值，避免客户自定义配置使升级场景误报。
- **回归**：`GATE_RUN_ID=r31verify1` 与 `r31final` 两次空卷门禁 PASS；`bash -n` 通过；docs-gate 8/8。
- **验收证据**：判别性探针在一次性门禁库把 admin 置为非启用、删光基线 menus，同 SQL 返回 `admin=0` / `menus=0`（两条新断言均会 FAIL）；探针库随即销毁。完整命令见 `test-coverage-matrix.md` §3b；首装日志 `reports/fresh-install-gate/2026-12-09-run-r31fresh1/itsm-init.log`。

## QA-0307 — 升级矩阵配置软删后重存丢失（P1，API 成功但状态错误）

- **影响范围**：SLA 升级策略配置（`escalation.matrix`）。管理员经 `DELETE /system-configs/:id` 软删该配置后，
  再通过 `PUT /escalation-matrices` 重新保存：HTTP 200，但下一步 `Load` 仍返回「未配置」→ 静默回落到默认矩阵。
  运维以为自定义升级链已生效，实际回归默认值；故障升级策略在真正需要时不会按配置执行。
- **复现步骤**：① 租户 A 保存自定义升级矩阵；② 用 system-configs 删除端点软删该行（`deleted_at` 置非 NULL）；
  ③ 再次保存新矩阵（返回成功）；④ 读回矩阵 → 得到默认矩阵。
- **根因**：`Load` 以 `DeletedAtIsNil()` 判定可见行，而 `Save` 的「存在性」查询只按 `(tenant_id, key)` 定位，
  命中软删行后只更新 value、`deleted_at` 不清空 → 行仍对 `Load` 不可见。`Delete` 同样不过滤软删行，
  把历史软删行物理删除，抹掉审计痕迹。
- **涉及代码**：`itsm-backend/handlers/escalation_matrix/escalation_matrix_store.go`（`Save` / `Delete`）；
  唯一索引 `uq_system_configs_tenant_key` 是 `WHERE deleted_at IS NULL` 部分索引，软删行与可见行可共存。
- **修复**：`Save` 与 `Delete` 的存在性查询统一加 `systemconfig.DeletedAtIsNil()`，与 `Load` 同口径；
  `Save` 走创建分支时由部分唯一索引保证同租户仅一行可见。
- **回归**：`escalation_matrix_store_softdelete_test.go` 三例——软删后重存可读回、Delete 不清物理软删行、
  租户隔离对照。
- **验收证据**：修复前两断言精确红；反向注入分别移除 Save/Delete 谓词各精确红，`cmp` 逐字恢复；
  修复后三例全绿、相关三包 `go test` 全绿。详见 `test-coverage-matrix.md` §5。

## QA-0308 — SLA 多级升级一次扫描只升到 L1（P1，超时升级失效）

- **影响范围**：`EscalationService.processSLAEscalations` 的多级连续升级。默认 critical 矩阵 L1/L2/L3 分别在 15/30/60 分钟触发；一条已跨多级的告警在单次扫描中只推进到 L1，L2/L3 的通知与升级被推迟到后续轮询周期，严重时故障升级永远到不了正确的责任层级。
- **复现步骤**：① 创建 critical 工单 + 启用升级的 SLA 规则；② 建一条 `escalation_level=0`、`created_at` 为 70 分钟前的告警（跨 L1/L2/L3）；③ 调用一次 `processSLAEscalations`；④ 读回告警 → 级别停在 1 而非 3。日志把 L2 误记为 "claimed by concurrent scan"。
- **根因**：`escalateToLevelByMatrix` 的 claim-once CAS 以 `alert.EscalationLevel` 为期望值做条件更新；循环内 L1 成功后落库为 1，但内存快照 `alert` 从未更新，下一轮 L2 的 CAS 仍以 0 为期望值 → 0 行命中 → `ErrEscalationLevelClaimed` → `break`，循环提前终止。日志据此误判为并发副本抢先。
- **涉及代码**：`itsm-backend/handlers/escalation_matrix/escalation_service.go`（`processSLAEscalations` 循环）。
- **修复**：仅在拿到推进权后，循环内同步 `alert.EscalationLevel = nextLevel.Level`，使下一次 CAS 以最新落库级别为期望值；落败副本仍走原 `break` 跳过语义，claim-once 去重不变。零 schema/迁移/权限码/路由/API 契约变更。
- **回归**：`escalation_multilevel_test.go` 两例——单次扫描推进到 L3、重复扫描幂等不越级；并复跑 `TestEscalateToLevelByMatrix_ClaimOnce` 证明去重未破坏。
- **验收证据**：修复前两断言精确红（停在 L1/L2）；反向注入移除该赋值行（匹配数=1）后两例精确红、EXIT=1；`cp`+`cmp` 逐字恢复后全绿。详见 `test-coverage-matrix.md` §4。

## QA-0309a — 工作流实例列表不可达第 51 条起、接口失败伪装为空（P1，可观测性失真）

- **影响范围**：`/workflow/instances` 运维监控页。后端 `GET /api/v1/bpmn/process-instances` 已支持 page/pageSize 与 total，但页面固定 `page:1,pageSize:50`、Table 用本地 `pageSize:10`，第 51 条起无任何入口可达；实例接口失败时 `setInstances([])` 且渲染无 error 分支，显示「暂无工作流实例」而统计卡仍保留上次数字——把「拉取失败」谎报成「没有实例」。
- **复现步骤**：① 造 >50 条实例，打开页面 → 分页器只覆盖 50 条、无第 6 页；② mock `getInstances` reject → 页面显示空态、统计卡未清零。
- **根因**：服务端 `total` 被丢弃 + 本地分页；catch 分支只清列表不清错误态，渲染三元表达式无 `listError`。
- **涉及代码**：`itsm-frontend/src/app/(main)/workflow/instances/page.tsx`（`loadData`、Table `pagination`、`LoadingEmptyError` state）。
- **修复**：页长统一为 10，`loadData(page=1)` 传服务端分页并消费 `total`；分页器受控翻页，失败时进入 error 态、清空列表/total/统计并保留重试入口。零 schema/迁移/权限码/路由/API 契约变更。
- **回归**：`workflow/instances/__tests__/page.test.tsx` 新增两例（服务端分页可达第 2 页、失败错误态与重试），原有防抖/乱序两例保留。
- **验收证据**：修复前 2 新例精确红（pageSize=50≠10；找不到「实例列表加载失败」），既有 2 例绿；两路反向注入各精确红 1 例、`cmp` 逐字恢复后 4/4 绿；`tsc`/eslint/lint:antd 干净。详见 `test-coverage-matrix.md` §6。

## QA-0309b — 工作流实例详情页把接口失败伪装成无数据（P1，前端可用性）

- **影响范围**：`/workflow/instances` 详情弹窗与 `/workflow/instances/[id]` 深链页三个 Tab。
- **复现步骤**：登录 → 打开任一实例详情 → 拦截 `getInstance` / `getNodeInstances` / `getProcessTimeline` 使其返回 5xx →
  基本信息 Tab 永久显示「正在加载基本信息...」；任务 Tab 显示「暂无任务数据」；
  执行历史 Tab 的错误按钮标注「重试」但点击不发请求。
- **根因**：`loadDetail` 对三路请求统一 `.catch(() => null/[])`，把失败与空结果合并；
  摘要失败时保留旧 `summary` 快照；执行历史错误态未绑定 `onAction`。
- **涉及代码**：`itsm-frontend/src/components/workflow/WorkflowInstanceDetail.tsx`。
- **修复**：三路各自记录失败标志；摘要失败清空旧快照；三个 Tab 分别进入错误态并绑定可重试动作，
  清掉重试后仍显示旧数据的可能。
- **回归用例**：`.../__tests__/WorkflowInstanceDetail.error-honesty.test.tsx`（3 例）。
- **验收证据**：3 例修复前精确红；三路反向注入各精确红 1 例；`cmp` 逐字恢复后复绿；
  相关 4 suites / 29 tests 与工作流组件 14 suites / 175 tests 全绿。

## 已关闭的历史问题（仅列与本轮相关者）

| ID | 原级别 | 关闭依据 |
|:---|:---|:---|
| r25 变更审批事务内自锁 | P1 | 单连接池判别用例 + 三路反向注入；已并入 main（#224） |
| r23 CMDB↔工单关联跨租户写 | P1 | 写语句自身带租户谓词 + 真实 PG 判别用例；PR #218 OPEN |
| r27 AI 审计日志读面泄露 | P1 | 按 `ai:write` 分段 + 五键信封守卫；已并入 main（#225） |

> r44 更新：本轮基于 `origin/main@68090d869`，新增 QA-0310。

## QA-0310 — 工作流重开未清解决时间戳（P1，API 成功但 DB 状态错误）

- **影响范围**：P0-01 工单闭环「重开后状态是否正确」；`POST /api/v1/tickets/workflow/reopen`。重开后工单 `status=open`，但行上 `resolved_at`/`closed_at` 仍保留旧值，导致 SLA 解决耗时（`ticket_sla_service.go`）、解决时间展示（`ticket_service.go` GetTicketSLAInfo）、仪表盘解决率与处理时长（`dashboard_service.go`）把仍在处理的工单当成已解决，报表失真且时间被冻结。
- **复现步骤**：① 造一条 `status=resolved` 且 `resolved_at`、`closed_at` 非空的工单；② 调 `ReopenTicket` → 返回成功；③ 读回该工单 → `status=open` 但两个时间字段仍是旧值。
- **根因**：`TicketWorkflowService.ReopenTicket` 的 CAS 更新只 `SetStatus("open")` + `SetVersion(+1)`，未清时间字段；而另两条重开路径——`TicketLifecycleService.UpdateStatus(open)` 用 `ClearResolvedAt().ClearClosedAt()`、`IncidentService.ReopenIncident` 用 `ClearResolvedAt().ClearClosedAt()`——都会在迁出 resolved/closed 时清理。工作流路径是唯一遗漏，造成同一业务动作三条入口状态分叉。
- **涉及代码**：`itsm-backend/internal/services/ticket_workflow_service.go`（`ReopenTicket`）。
- **修复**：在同一 CAS 更新链上补 `ClearResolvedAt().ClearClosedAt()`，与生命周期 / 事件重开语义对齐；零 schema / 零迁移 / 零路由 / 零权限码 / 零 API 契约变更。
- **回归用例**：`itsm-backend/internal/services/ticket_workflow_service_test.go::TestTicketWorkflowService_ReopenTicket_ClearsResolutionTimestamps`（断言 status=open、版本 +1、两个时间字段清零；并入既有文件以不触发产物面棘轮）。
- **验收证据**：修复前精确红（两断言 failure）；反向注入移除两行修复后再次精确红；`cp` + `cmp` 逐字恢复；修复后 2 个 reopen 用例全绿，三包 `go test` ok；详见 `test-coverage-matrix.md` §6、`release-gates.md` r44 增补。

> r41 更新：本轮基于 `origin/main@977ec54b1`（r36–r40 仍在各自未合并 PR 中），新增 QA-0309。

## QA-0311 — 工单重开后 SLA 权威状态仍停留 met/breached（P1，超时扫描漏单）

- **影响范围**：`GET /api/v1/tickets/workflow/reopen`（前端「重新打开」按钮实际调用路径）重开工单后，`sla_states` 仍保留解决时写入的 `status=met|breached` 与 `resolved_at`。`FindOverdueAggregateIDs` 只扫描 `status=active`，因此已重开且早已越过解决截止时间的工单永久退出逾期列表、看板分母与超期过滤；下一次解决还会被 `RecordResolutionInTx` 的 `resolved_at` 幂等早退吞掉。
- **复现步骤**：① 建已解决工单并写入 `sla_states{status:met, resolved_at:now, resolution_deadline:过去}`；② 调用 `POST /tickets/workflow/reopen`；③ 查 `sla_states` → 仍为 `met` 且 `resolved_at` 非空；④ `FindOverdueAggregateIDs` → 返回空列表。
- **根因**：`TicketWorkflowService.ReopenTicket` 只把工单置 `open` 并写流转记录，与 `ResolveTicket` 的 `RecordResolutionInTx` 收口不对称；业务状态回到未解决，权威 SLA 表没有对应回写。
- **涉及代码**：`internal/services/ticket_workflow_service.go`（`ReopenTicket`、`recordWorkflowReopenSLA`）；`service/sla/store.go`（`ReopenInTx`）。零 schema/迁移/路由/权限码/API 契约变更。
- **修复**：在重开同一事务内调用 `ReopenInTx`：按 `(tenant_id, aggregate_type, aggregate_id)` 定位，CAS `ResolvedAtNotNil()` 后 `ClearResolvedAt()` + `SetStatus("active")`；截止时间保持原值（恢复计时而非重新起算）。未绑定 SLA 或已激活行按幂等跳过；未注入 recorder 仅告警不阻断，与解决路径降级语义一致。
- **回归**：`ticket_workflow_service_test.go` 两例——重开后 SLA 状态/时间戳/逾期扫描三项断言、无 SLA 绑定重开不失败；并入既有文件（避免新增 `internal/services/*.go` 触发 C.6.4 产物面棘轮）。
- **验收证据**：修复前精确红（status=met、resolved_at 非空、逾期列表空两例断言）；两路反向注入（摘掉事务 hook、移除 `ClearResolvedAt()`）各精确红、恢复 `cmp` 逐字一致后复绿；相关三包 `go test` 全绿（见 `test-coverage-matrix.md` §5）。
- **未覆盖**：`PUT /tickets/:id/status` 的列表页重开路径与 incident/problem 域同类回写本轮未修，保留在下一轮 Backlog。

## QA-0312 — 技能发布可覆盖并发拒绝结果（P1，审批门禁被绕过）

- **影响范围**：`POST /api/v1/learning/candidates/:id/publish`。审批人 A 在详情页看到候选 `accepted` 后、点击发布前后，审批人 B 通过 `/reject` 把候选置 `rejected`；A 的发布仍返回成功，候选被改回 `published`，并凭空生成一条 `skill_versions` 已发布版本，`published_version_id` 指向该版本。双人审批与时间顺序失效——「接口 200 但数据库状态被污染」，是 Phase 6 HITL 治理门禁的可绕过缺陷。
- **复现步骤**：① 构造 gatePassed + test split 通过的 accepted 候选；② 在 `PublishCandidate` 事务外快照读之后、状态写入之前，用第二条 DB 连接把候选 UPDATE 为 `rejected`（测试用共享内存 SQLite 的 `SkillVersion.Create` hook 精确注入该窗口）；③ 观察发布返回 nil error，候选状态变 `published`，`skill_versions` 多出一行。
- **根因**：`PublishCandidate` 的六道门禁（`publishBlockers`）全部基于事务外读到的 `row`/`evals` 快照判定；`tx.SkillCandidate.Update()` 只带 `IDEQ + TenantIDEQ`，没有以 `status=accepted` 做 CAS，也没有检查受影响行数。竞态窗口内任何状态变更都会被静默覆盖。
- **涉及代码**：`itsm-backend/handlers/learning/service.go`（`PublishCandidate` 状态写入）。
- **修复**：同一 UPDATE 增加 `skillcandidate.StatusEQ(CandidateStatusAccepted)` 乐观锁条件；`n==0`（状态在窗口内已变）返回 `StateConflictError`，由既有 `defer tx.Rollback()` 连带回滚新建的版本行。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **回归**：`handlers/learning/publish_candidate_cas_test.go` 一例——注入并发拒绝后发布必须报错、候选保持 `rejected`、`published_version_id==0`、无残留版本；既有 31 例发布/两原则/租户/校验全绿。
- **验收证据**：修复前精确定位红（`An error is expected but got nil`）；反向注入移除 CAS 条件与 0 行守卫（`MATCH_COUNT=1/1`）再次精确红；`cp`+`cmp` 逐字恢复后复绿；`go build ./...`、`go vet ./handlers/learning/`、pinned gofumpt v0.7.0、docs-gate `--strict` 全绿。

> r34 更新：本轮基于 `origin/main@d5f538a3`（r31/r32 仍在各自未合并 PR 中），新增 QA-0308。
> r47 更新：基于 `origin/main@9195502ec`，新增 QA-0313。

## QA-0313 — 并发发布被拒绝操作静默覆盖（P1，HITL 审批结果不一致）

- **影响范围**：Agent Learning Plane 的技能候选双人审批。`RejectCandidate` 读快照判定「未发布」后，另一位审批人可在写回前完成发布；接口返回 200，但 `status` 被改回 `rejected`，而 `published_version_id` 与已发布 `skill_versions` 仍然存在，技能市场与审计读到互相矛盾的状态。
- **复现步骤**：① 构造一个已 `accepted` 且通过六道发布门禁的候选；② 在 `RejectCandidate` 完成快照读取、尚未写回时，用第二个数据库连接执行 `PublishCandidate`；③ 观察拒绝返回成功；④ 读回候选 → `status=rejected`、`published_version_id` 非 0、版本仍为 `published`。
- **根因**：`status != published` 只在事务外的快照上判定；写回 UPDATE 仅带 `IDEQ + TenantIDEQ`，无乐观锁，TOCTOU 窗口内并发发布被覆盖。
- **涉及代码**：`itsm-backend/handlers/learning/service.go`（`RejectCandidate`）。
- **修复**：写回 UPDATE 增加 `StatusNEQ(CandidateStatusPublished)`，`n==0` 返回 `StateConflictError`；正常拒绝（accepted→rejected）不变。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **回归**：`handlers/learning/reject_candidate_cas_test.go` 两例——并发发布后拒绝必须失败且已发布版本保留；普通 accepted 拒绝仍成功。共享内存 SQLite 双连接 + `s.now()` 注入点确定性复现，无 goroutine。
- **验收证据**：修复前竞态用例精确红（期望 error 得到 nil），正常用例绿；修复后两例全绿；反向注入分别移除 CAS 谓词与 `n==0` 守卫（`MATCH_COUNT=1`）各精确红，`cp`+`cmp` 逐字恢复后复绿。详见 `test-coverage-matrix.md` §5。

> r48 更新：本轮基于 `origin/main@3d07db231`（含已合并 #248），新增 QA-0314（业务恢复确认不可重试）。
> 历史条目保留其原轮次口径，不因主干推进而改写已记录的证据范围。
> r55 更新：本轮基于 `origin/main@7bdcd16aa`，新增 B-r54-1（恢复确认白名单漂移）；
> 该靶子由 r54 只读审计轮登记，r55 完成复现→修复→判别性回归，未合并/未部署。

## B-r54-1 — 业务恢复确认：状态白名单与状态机单一事实源漂移（P2，拒绝不一致 + 意图残留）

- **影响范围**：场景 B（物流仓储设备故障）最后一环 `POST /api/v1/incidents/:id/confirm-recovery`。
  事件处于 `assigned` 时，业务人员点「确认恢复」得到 409「当前事件状态不允许此操作」，
  看起来是操作不被允许，但事件 metadata 已被写入 `recoveryPendingBy/At/Note` 待确认意图；
  同样被拒的 `acknowledged` 却返回「当前事件状态不允许业务恢复确认」且无残留。
  同一类拒绝出现两种文案、两种副作用；残留意图落在 r48 的可重试保护内，不阻断正常闭环。
- **复现步骤**：① 建一条 `assigned`、metadata 含 `ticketId` 的事件；② 调用 confirm-recovery；
  ③ 观察 HTTP 409、message「当前事件状态不允许此操作」；④ 读回 metadata，
  `recoveryPendingBy/At/Note` 已写入但状态仍是 `assigned`。
- **根因**：`ConfirmRecovery` 手写白名单 `assigned, in_progress, resolved`，但
  `common/constants.go` 的状态机只有 `in_progress → resolved`（`assigned → resolved` 非法）。
  白名单先放行 `assigned`，落 pending 意图后再被权威 `ResolveIncident` 以非法转换拒绝，
  错误经 `lifecycleError` 映射成另一种 409 文案；手写白名单与状态机各说一套，缺少推导关系。
- **涉及代码**：`itsm-backend/handlers/incident/service.go`（`ConfirmRecovery` 状态门禁）；
  `itsm-backend/common/constants.go`（`IsValidIncidentStatusTransition` / `incidentStatusTransitions` 单一事实源）。
- **修复**：把白名单改成从状态机推导——`switch` 只显式保留 `closed` + pending 的重放分支；
  其余状态用 `!common.IsValidIncidentStatusTransition(status, resolved)` 判定拒绝，
  该函数同态自反故 `resolved` 自动允许，`in_progress` 由状态机放行，`assigned` 等非法状态
  在进入两阶段写意图之前被统一拒绝。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **回归**：`recovery_contract_test.go` 新增 `TestConfirmRecoveryStatusWhitelistDerivesFromStateMachine`，
  遍历 10 个事件状态常量，断言「被放行的状态 ⊆ 状态机允许 resolve 的状态」，且所有被拒路径
  返回统一 409 文案、状态不变、不写任何 pending 意图；既有 8 例恢复确认契约测试保持全绿。
- **验收证据**：修复前精确红——`assigned` 子例同时报 message「当前事件状态不允许此操作」
  与 `recoveryPendingBy` 残留；反向注入「补回 assigned 放行分支」（`MATCH_COUNT=1`，保持可编译）
  再精确红；`cp` + `cmp` 逐字恢复后 9 例全绿；`go vet`、pinned gofumpt v0.7.0 零输出；
  详见 `test-coverage-matrix.md` r55 记录。

## QA-0314 — 业务恢复确认：生命周期失败后不可重试（P1，事件闭环卡死）

- **影响范围**：场景 B（物流仓储设备故障）最后一环 `POST /api/v1/incidents/:id/confirm-recovery`，
  由 #248 新引入。业务人员确认恢复时，若 `ResolveIncident` 或 `CloseIncident` 瞬时失败
  （版本冲突、SLA hook 失败、BPMN 桥接失败），事件被永久钉在 `recoveryConfirmed=true` 且未关闭的状态。
- **复现步骤**：① 建一条 `in_progress`、metadata 含 `ticketId` 的事件；② 注入一次 `ResolveIncident` 失败；
  ③ 调用确认恢复 → 返回错误；④ 修复瞬时故障后原样重试 → 返回 409「该事件已完成业务恢复确认」，
  事件状态仍为 `in_progress`，无法再通过该入口关闭。
- **根因**：`Service.ConfirmRecovery` 在权威生命周期**之前**用 `repo.Update` 写入 `recoveryConfirmed=true`；
  后续生命周期失败不回滚该标记，而方法开头的重复确认守卫把该标记视为终态，重试被永久拒绝。
  这是「API 报错但数据库状态错误」的反向形态：失败路径污染了成功语义所需的状态。
- **涉及代码**：`itsm-backend/handlers/incident/service.go`（`ConfirmRecovery`）；
  新增端点 `handlers/incident/recovery_handler.go`、路由 `router/incident_routes.go`（零 schema/迁移/权限码变更）。
- **修复**：改为两阶段确认——先写 `recoveryPending*` 意图标记（不置 `recoveryConfirmed`），
  再经权威 `ResolveIncident`/`CloseIncident` 收口，全部成功后按最新 CAS 版本落正式确认事实并清理 pending；
  `closed` 状态仅在存在 pending 标记时允许重放补写，避免把手工关闭事件事后追认为业务确认。
- **回归**：`recovery_contract_test.go` 两例（`Resolve` 失败 / `Close` 失败），断言失败后无正式确认标记、
  故障解除后原样重试可关闭且保留原说明与关联；原有 6 例（含终态/重复确认 409）全部保持。
- **验收证据**：修复前两例精确红在「生命周期失败后不得落正式确认标记」；反向注入提前写 `recoveryConfirmed`
  （`MATCH_COUNT=1`）后两例精确红，`cp`+`cmp` 逐字恢复后复绿。详见 `test-coverage-matrix.md` §6。
fix(incident): keep business recovery confirmation retryable)
fix(incident): keep business recovery confirmation retryable)

## QA-0315 — 告警提升记账失败后释放去重，重投重复建事件+工单（P1，场景 B 告警去重失效）

- **影响范围**：`Promote` 收尾步骤 `MarkProcessed` 把去重结果状态写回 `connector_inbound_dedups`。事件与跟进工单**均已建成**后，若该写回瞬时失败（DB 抖动/约束/超时），`defer` 里的 `Forget` 会删除去重登记；监控平台收到 422 后原样重投（Webhook 重试是常态），第二投再次走完整条提升链，**重复创建第二个事件与跟进工单**。每条告警在 SLA/审计/看板里裂成两条，与场景 B「告警去重 + 事件唯一」要求直接冲突。这是「API 报错但数据库状态错误」的形态：失败路径污染了幂等语义所需的状态。
- **复现步骤**：① 用真实 `connector.InboundDedup` 装配 `Promoter`；② 包装 `MarkProcessed` 让其第一次返回错误；③ 首次 `Promote` → 报错，但事件/工单各已建 1；④ 原样重投同一告警 → 判为新事件，事件/工单各变成 2。
- **根因**：`completed` 标志只在全流程成功末尾置 true，`defer` 以 `!completed` 为唯一释放条件；未区分「建单失败（无业务记录，应释放让重投接管）」与「建单成功但收尾记账失败（已有业务记录，必须保留去重）」两种失败语义。
- **涉及代码**：`itsm-backend/internal/alertpromotion/promoter.go`（`Promote` 的 `defer` 与 `completed` 标志）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **修复**：新增 `businessRecordsCreated` 标志，在跟进工单建成后立即置 true；`defer` 改为仅当 `!completed && !businessRecordsCreated` 才 `Forget`。建单失败路径行为完全不变（既有 `TestPromoteFailureReleasesDedup` / `TestPromoteWithRealDedupRecoversAfterFailure` 保持绿）。
- **回归**：`promoter_test.go` 新增 `TestPromoteMarkProcessedFailureKeepsDedup`（记账失败后 `forgotten==0` 且事件/工单 ID 仍回传）；`dedup_integration_test.go` 新增 `TestPromoteWithRealDedupMarkFailureKeepsDedupOnRedelivery`（真实去重器 + `MarkProcessed` 一次性失败，重投判 `Duplicate` 且事件/工单各只建 1）。
- **验收证据**：两例修复前精确红（实际重投建了 2 事件 + 2 工单、`forgotten==1`）；两路反向注入（把标志赋值改 false、把标志置位挪到 `MarkProcessed` 之后）各精确红且可编译；`cp`+`cmp` 逐字恢复后 9/9 绿。详见 `test-coverage-matrix.md` §7。
> r54 更新：本轮基于 `origin/main@7bdcd16aa`（CI 绿），新增 QA-0316（列表页重开未恢复 SLA 计时）。

## QA-0316 — 列表页重开工单未恢复 SLA 权威计时（P1，API 成功但 SLA 状态错误）

- **影响范围**：P0-01 工单闭环的重开环节；`PUT /api/v1/tickets/:id/status` 写 `open`/`in_progress`
  是列表页重开的唯一入口。工单行被清 `resolved_at`/`closed_at` 并置回在办态，但 `sla_states`
  仍保留解决时的 `status=met|breached` 与 `resolved_at`。`FindOverdueAggregateIDs` 只扫
  `status=active`，导致重开且早已越截止时间的工单永久退出逾期列表与看板分母；下次解决还被
  `RecordResolutionInTx` 的 `resolved_at` 幂等早退吞掉。与 r45 修复的 `/tickets/workflow/reopen`
  是同一业务动作的两个入口，后者已回写、本入口此前未回写，形成状态分叉。
- **复现步骤**：① 造一条 `resolved` 工单，`sla_states{status:met, resolved_at:now, resolution_deadline:过去}`；
  ② `PUT /api/v1/tickets/:id/status {"status":"open"}` → 200；③ 读回工单为 `open`；
  ④ 读 `sla_states` → 仍 `met` 且 `resolved_at` 非空；⑤ `FindOverdueAggregateIDs` → 不含该工单。
- **根因**：`handlers/ticket.Service.UpdateStatus` 对 `resolved` 与 `closed` 都接了同事务 hook，
  唯独对「回到在办态」的重开没有对应分支，直接落到无 hook 的 `repo.UpdateStatus`。
  仓储层的 `Update` 会清工单时间戳，但权威 SLA 表没有任何写入方。
- **涉及代码**：`itsm-backend/handlers/ticket/service.go`（`UpdateStatus`、`isTicketReopen`）；
  `handlers/ticket/contracts.go`（`TicketSLAReopenRecorder` / `TxTicketReopener` / `TxTicketReopenHook`）；
  `handlers/ticket/repository_impl.go`（`ReopenTicketWithTxHook`）；
  `internal/services/sla_monitor_service.go`（`ReopenTx` → `sla.Store.ReopenInTx`）。
  零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **修复**：在 `UpdateStatus` 识别 `resolved -> open|in_progress`，经窄接口断言拿到事务钩子，
  在 CAS 状态写入的同一事务内调用 `ReopenInTx`（清 `resolved_at` + 回 `active`，截止时间不变）；
  hook 失败整笔回滚。未接线时显式告警并保留旧行为，不静默伪装成已收口。
- **回归**：`handlers/ticket/status_reopen_sla_test.go` 两例——重开后 SLA 清戳/回 active/重新进入逾期列表；
  hook 注入失败时工单与 SLA 双双回滚（无半截事实）。
- **验收证据**：两例修复前精确红（SLA `resolved_at` 未清、hook 失败仍返回 200）；
  反向注入 1 令 `isTicketReopen` 恒 false → 两例精确红；反向注入 2 移除 `ReopenInTx` 的
  `SetStatus("active")` → active 断言精确红；`cp`+`cmp` 逐字恢复后复绿（四文件字节一致）。
  `go build ./...`、`go vet`、pinned gofumpt v0.7.0 全绿；其余门禁结果见 `test-coverage-matrix.md` §7。

> r59 更新：本轮基于 `origin/main@1dd23e7f1a`（由 `7bdcd16aa` rebase），新增 QA-0319（邮件报修人工修正半提交）。

## QA-0317 — 重开后再次接单重置首次响应时间（P1，SLA 报表失真）

- **影响范围**：P0-01 工单闭环 + 4.3 SLA；`AcceptTicket`（接单入口）无条件写 `ticket.first_response_at`。工单解决后重开回到 `open`，再次接单把原「首次响应」时间戳覆盖成第二次接单时间。SLA 首次响应耗时（`ticket_sla_service.go:116` `FirstResponseAt-CreatedAt`）、仪表盘平均响应时长（`dashboard_service.go`）、分析报表（`analytics_service.go`）全部读到被污染的时间——API 200 但数据库状态错误，报表对同一工单给出失真数字。
- **复现步骤**：① 造一条 `status=open` 且 `first_response_at=2026-12-01T09:30:00Z` 的工单（模拟已接单后重开）；② 调 `AcceptTicket` 成功；③ 读回工单 → `status=in_progress` 但 `first_response_at` 变成当前接单时间，原值丢失。
- **根因**：`AcceptTicket`（`ticket_workflow_service.go:158-164`）的 CAS 更新链无条件 `SetFirstResponseAt(now)`。首次响应是「一次性事实」，与 `sla_states.first_response_at` 的落戳语义（只在首次记录）不一致；重开路径只清 `resolved_at`/`closed_at`（r44），不重置首次响应，于是再接单再次写入造成分叉。
- **涉及代码**：`itsm-backend/internal/services/ticket_workflow_service.go`（`AcceptTicket`）。
- **修复**：仅在 `tk.FirstResponseAt.IsZero()` 时写入 `SetFirstResponseAt(now)`；首次接单照常落戳，重开后再接单保留原值。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **回归用例**：并入 `internal/services/ticket_workflow_accept_owner_test.go`——`TestAcceptTicketPreservesFirstResponseAtOnReopen`（重开保留原值）、`TestAcceptTicketSetsFirstResponseAtOnFirstAccept`（首次仍落戳，防「只保留不写」假修复）。
- **验收证据**：修复前保留用例精确红（期望 2026-12-01T09:30:00Z，实际 2026-12-11 接单时间），对照用例绿；反向注入无条件覆盖（`MATCH_COUNT=1`，仍可编译）再次精确红；`cp`+`cmp` 逐字恢复后两例全绿；`internal/services` 全包 95.54s、`handlers/ticket` 包、vet、pinned gofumpt v0.7.0 全绿。详见 `test-coverage-matrix.md` §7、`release-gates.md` r57 增补。

## QA-0318 — 事件重开后 SLA 权威状态未回写（P1，计时失联 / 逾期漏单）

- **影响范围**：事件闭环「重开后状态是否正确」与 SLA 逾期统计。
  `POST /api/v1/incidents/:id/reopen`（`handlers/incident` → `IncidentService.ReopenIncident`）。
  事件从 `resolved`/`closed` 重开后，事件侧 `resolved_at`/`closed_at` 已清空，
  但 `sla_states` 仍停在 `status=met|breached` 且 `resolved_at` 非空。
  由于 `FindOverdueAggregateIDs` / `FindResponseBreachedAggregateIDs` 只扫描
  `status=active` 的行，重开且早已越过解决截止时间的事件**永久退出**逾期列表、
  看板分母与超期过滤；后续再次解决时，`RecordResolutionInTx` 的「已 resolved 幂等早退」
  还会把这次真正的解决吞掉，`resolved_at` 停在第一次的旧时间戳上，解决耗时随之失真。
  这是 QA-0311（工单重开，SLA 未回写，r45 已修）的**事件域同构缺陷**。
- **复现步骤**：① 建一条 `status=resolved` 的事件，并写 `sla_states{status:met, resolved_at:过去, resolution_deadline:过去}`；
  ② 调用重开 → 返回成功；③ 读回 `sla_states` → 仍为 `met` 且 `resolved_at` 非空；
  ④ `FindOverdueAggregateIDs(tenant, "incident", now)` → 返回空列表，该事件「消失」。
- **根因**：`ReopenIncident` 的 CAS 更新链清了事件侧的 `resolved_at`/`closed_at`，
  但从未调用 `sla.Store.ReopenInTx`；而同一文件的解决路径（`ResolveIncident`）
  已经在同一事务内调用 `RecordResolutionInTx(... "incident" ...)` 收口 SLA——
  **收口有、回开无**，两条路径不对称。
- **涉及代码**：`itsm-backend/internal/services/incident_service.go`（`ReopenIncident`）。
- **修复**：在重开事务内、事件流转记录之后同步调用 `sla.Store.ReopenInTx(ctx, tx, tenantID, "incident", id)`
  （清 `resolved_at` + 回 `active`，截止时间保持原值以恢复计时而非重新起算）；
  未注入 SLA store 或未绑定 SLA 均按降级跳过，与工单重开、解决路径的语义一致。
  零 schema / 零迁移 / 零路由 / 零权限码 / 零 API 契约变更。
- **回归**：`itsm-backend/internal/services/incident_service_test.go` 两例——
  重开后 SLA 状态回 `active`、`resolved_at` 清零、已超期事件重新进入 `FindOverdueAggregateIDs`；
  未绑定 SLA 的事件重开不失败（降级语义对照）。
- **验收证据**：修复前精确红三项（`met≠active`、`resolved_at` 非空、逾期列表 `[]int{}`），
  对照用例绿；反向注入移除回写调用（`MATCH_COUNT=1`，仍可编译）后同三项精确红；
  `cp` + `cmp` 逐字恢复后复绿；`go test ./internal/services/` 整包 EXIT=0（137.567s）。
  详见 `test-coverage-matrix.md` §5、`release-gates.md` r59 增补。
- **同类未覆盖路径**：`problem` 域重开回写（问题管理域当前无独立的 SLA 收口入口），
  以及 `PUT /tickets/:id/status` 的列表页重开（r45 已登记，均保留在下一轮 Backlog）。

## QA-0319 — 人工修正半提交，失败后不可重试（P1，审计状态分叉）

- **影响范围**：`POST /api/v1/email-intake/conversations/:id/corrections`（邮件报修人工复核）。会话主记录的「规范化字段 + 状态 + 版本」先落库，`field_sources` 与 `EmailIntakeAnalysis` 的 `corrected` 修订随后各自写入。第二次或第三次写入失败时，页面报失败，但会话已推进版本；操作员按原版本重试只会得到「已被他人修改」，AI 分析记录永远停在 `pending`，审计无法回答这次修正谁确认了哪些字段。
- **复现步骤**：① 造一条 `MANUAL_REVIEW` 会话（带一条 `pending` AI 分析、`field_sources.title=ai`）；② 在 `EmailIntakeAnalysis.UpdateOne` 上注入一次性错误；③ 调 `ApplyCorrections` → 返回错误；④ 读回会话发现 `version` 已从 1 变成 2、状态已变为解析结果，但 `field_sources.title` 仍是 `ai`、分析仍是 `pending`；⑤ 用原版本 1 重试被拒。
- **根因**：`ApplyCorrections` 三处业务写入不在同一事务；`updateConversation` 用 `o.client` 单独提交，后两处再用根客户端写，任一失败都不会回滚已提交的主记录。版本 CAS 保护了并发，却让失败恢复无路可走。
- **涉及代码**：`itsm-backend/handlers/email_intake/orchestrator.go`（`ApplyCorrections`、`updateConversation`）。
- **修复**：`ApplyCorrections` 开一个事务，三处写入统一用 `tx.Client()`（新增 `updateConversationWithClient` 承载连接归属）；任一写入失败整笔回滚，成功才 `Commit`。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **回归用例**：新增 `handlers/email_intake/orchestrator_correction_atomicity_test.go`——失败注入用例断言版本/状态/字段来源/分析状态都保持原值；成功路径用例断言三处写入同时可见。
- **验收证据**：修复前失败注入用例精确红（version 期望 1、实际 2），成功路径用例绿；两路反向注入（字段来源写回根客户端、`tx.Commit()` 改成 `tx.Rollback()`）各精确红且可编译；`cp` + `cmp` 逐字恢复后两例全绿；`handlers/email_intake` 整包、全 handler 包、build/vet/pinned gofumpt 全绿。详见 `test-coverage-matrix.md` §8、`release-gates.md` r59 增补。

## QA-0320 — 问题重开后 sla_states 停留 met/breached（P1，逾期扫描漏单）

- **影响范围**：`PUT /api/v1/problems/:id` 把 `resolved` 改回 `investigating`（状态机允许的重开路径）。业务侧清了问题的 `resolved_at`/`closed_at`，但 `sla_states` 仍是 `met|breached` 且 `resolved_at` 非空。`FindOverdueAggregateIDs` 只扫 `status=active` → 已重开且越过解决截止时间的问题永久退出逾期列表与看板分母；下次解决被 `RecordResolution` 的 `resolved_at` 早退吞掉，MTTR/达成率失真。与 QA-0311（工单）、QA-0318（事件）同构，问题域此前遗漏。
- **复现步骤**：① 建问题并写入 `sla_states{aggregate_type:"problem", status:breached, resolved_at:now, resolution_deadline:过去}`；② `PUT /problems/:id {"status":"investigating"}`；③ 查 `sla_states` → 仍 `breached` 且 resolved_at 非空；④ `FindOverdueAggregateIDs("problem")` → 不含该问题。
- **根因**：`handlers/problem.Service.Update` 的 `case "investigating"` 只清业务侧时间戳，SLA 解决收口（`recordResolutionOnSLA`）有、回开无；与工单 `ReopenTicket`/事件 `ReopenIncident` 的修复不对称。
- **涉及代码**：`itsm-backend/handlers/problem/service.go`（`Update`、新增 `recordReopenOnSLAInTx`/`reopenSLAOutsideTx`）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **修复**：以 `reopenedFromResolved` 捕获「首次从 resolved/closed 回到 investigating」，原子路径在同一事务内调 `sla.Store.ReopenInTx`（清 resolved_at + 回 active，截止不变），失败整笔回滚；非原子仓储路径降级为业务提交后单独事务回写并告警。未绑定 SLA 由 Store 幂等跳过。
- **回归**：`handlers/problem/sla_reopen_test.go` 两例——重开后状态回 active / resolved_at 清零 / 重新进入逾期扫描；未绑定 SLA 重开不失败。
- **验收证据**：修复前精确红三项（active≠breached、resolved_at 未清、逾期列表空），未绑定对照绿；反向注入移除事务内 hook（`MATCH_COUNT=1`）再精确红；`cp`+`cmp` 逐字恢复后两例全绿。详见 `test-coverage-matrix.md` §7。

> r61 更新：本轮基于 `origin/main@6223c8cf5`（CI 绿），新增 QA-0321（告警提升回写事件-工单关联静默丢失）。

## QA-0321 — 告警提升回写事件-工单关联静默丢失，业务恢复确认永久不可用（P1，场景 B 闭环阻断）

- **影响范围**：场景 B「告警 → 事件 + 跟进工单 → 业务恢复确认」。`Promote` 在事件、工单建成后把
  `ticketId` 写回事件 metadata；这一步用的是**建单时返回的旧版本与旧 metadata 快照**做 CAS。
  事件创建后规则/工作流/SLA 同步推进版本是常态，CAS 必然 0 行命中；旧实现只 `Warnw` 后继续，
  并对调用方返回 `Applied=true`。事件永久缺少 `ticketId`，`ConfirmRecovery` 以 422
  「该事件未关联跟进工单，无法执行业务恢复确认」拒绝，而去重登记已置 processed，重投判重复，
  没有自动修复路径。属于「API 成功但数据库状态错误」且直接卡死业务闭环。
- **复现步骤**：① 造 `CreateAutomatedIncident` 返回 version=1 的事件；② 令 metadata 回写第一次
  抛 `VersionConflictError`（服务端已到 version=2，且新增了 `workflowInstanceId`）；③ 调 `Promote`
  → 旧实现返回 nil error、`Applied=true`；④ 读回事件 metadata 无 `ticketId`；⑤ 调 `ConfirmRecovery`
  → 422，事件无法关闭。
- **根因**：① 关联写用陈旧快照 CAS，冲突后没有重读；② 写失败被降级为告警，业务事实与 API 响应分叉。
- **涉及代码**：`itsm-backend/internal/alertpromotion/promoter.go`（`linkIncidentToTicket`、`Promote`）；
  `itsm-backend/internal/services/incident_service.go`（新增窄读面 `GetIncidentMetadata`）。
  零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；生产装配无需改（IncidentService 天然满足可选读面）。
- **修复**：写回遇版本冲突时，经可选窄接口重读最新 metadata + version，按最新版本重试（上限 3 次），
  且始终基于最新 metadata 追加 `ticketId`，不覆盖并发写入字段；非冲突错误或重试耗尽如实上抛，
  保留去重登记（业务单据已落地，重投判重复、不重复建单），不伪装成 `Applied=true`。
- **回归**：`promoter_test.go` 新增 `TestPromoteRelinksTicketAfterIncidentVersionConflict`（冲突后第二次写
  Version=2、保留 `workflowInstanceId` 与 `alertId`、`ticketId=77`、去重不释放）与
  `TestPromoteFailsClosedWhenIncidentTicketLinkCannotBeWritten`（永久失败上抛、`forgotten==0`、`marked==0`）。
- **验收证据**：两例修复前精确红（用例1 写回仅 1 次；用例2 期望 error 得到 nil）；两路反向注入
  （关闭重试 / 吞掉关联错误，各 `MATCH_COUNT=1` 且可编译）各精确红；`cp` + `cmp` 逐字恢复后
  `internal/alertpromotion`、`handlers/incident`、`internal/services` 三包全绿。详见 `test-coverage-matrix.md` §8。
- **r65 复核（2026-12-12）**：上游 #266 合并后 PR #268 变 `CONFLICTING`；本轮 rebase 到
  `origin/main@8e4b98fe4`，四处文档冲突均保留双方内容，零冲突标记；修复语义与代码未改。
  新基线三包 `go test` EXIT=0，关闭重试反向注入精确红且逐字恢复，build/vet/pinned gofumpt/docs-gate 8/8 通过。
  推送后 PR `mergeable=MERGEABLE`，技术性 merge 阻断已解除（仍 OPEN，未合并/未部署）。

## QA-0322 — 工单批量删除伪造 deletedCount、跨租户 ID 静默跳过（P1，API 成功但数据库状态错误）

- **影响范围**：`POST /api/v1/tickets/batch-delete`（路由带 `ticket:delete`，`super_admin` 走 DataScopeAll 跳过逐单归属校验）。管理员在批量删除中夹带他租户工单 ID、不存在 ID 或已软删 ID 时，仓储 UPDATE 的 `TenantID` / `DeletedAtIsNil` 谓词会跳过这些行，但 `Save()` 返回的 affected rows 被丢弃，handler 直接把 `len(req.TicketIDs)` 作为 `deletedCount` 返回 200 +「批量删除成功」。用户看到删除成功，库里部分或全部工单仍在，复发时无从追溯。
- **复现步骤**：① 租户 A 建两张工单、租户 B 建一张；② 以租户 A `super_admin` 调 `POST /api/v1/tickets/batch-delete` 请求体 `{ticketIds:[A1,A2,B1,99999999]}`；③ 修复前返回 200、`deletedCount=4`、`message=批量删除成功`；④ 查库：仅 A1/A2 被软删，B1 与不存在 ID 从未被触及。
- **根因**：`repository/ticket/repository_impl.go::BatchDelete` 丢弃 `Save()` 的影响行数；`handlers/ticket/service.go::BatchDelete` 与 handler 均无法得知真实删除行数，遂以请求条数代替落库事实。这是「API 200 ≠ 业务成功」的典型形态。
- **涉及代码**：`repository/ticket/repository.go`、`repository/ticket/repository_impl.go`、`handlers/ticket/repository_impl.go`、`handlers/ticket/service.go`、`handlers/ticket/handler.go`（handler 未改，因成功响应现在由 Service 的 fail-closed 守卫保证诚实）。
- **修复**：仓储新增 `BatchDeleteWithCount`，返回真正被 UPDATE 命中的行数（原 `BatchDelete` 委托给它，签名与既有调用方兼容）；`handlers/ticket.Service.BatchDelete` 经可选窄接口消费该计数，请求条数 ≠ 实际删除条数即返回 `StateConflictError`（409），文案提示刷新并核对工单归属/是否已删除。零 schema / 零迁移 / 零路由 / 零权限码 / 零 API 契约 / 零前端变更。
- **回归用例**：`handlers/ticket/batch_delete_honesty_test.go` 三例——① 夹带他租户+不存在 ID 必须报错且对端数据零副作用；② 全部本租户 ID 照常成功（正控制）；③ 仓储计数只算真正命中的行且与软删标记一致。
- **验收证据**：修复前 2 例精确红（「期望报错实得 nil」/ 窄接口不存在）、正控制绿；两路反向注入（服务层中和计数守卫 `if false &&`，仓储层伪造 `return len(ids)` 并 `_ = n` 保编译）各精确红；`cp`+`cmp` 逐字恢复后 3/3 绿。三包 `go test`（handlers/ticket / repository/ticket / internal/services）EXIT=0；build(`-p 1 -s -w`)/vet/pinned gofumpt v0.7.0/docs-gate --strict 8/8 全绿。详见 `test-coverage-matrix.md` 与 `release-gates.md` 的 r66 记录。

## QA-0323 — 系统配置批量保存吞错、HTTP 200 假成功且半提交（P1）

- **影响范围**：`PUT /api/v1/system-configs/batch`（生产路由 `router/system_config_routes.go:31,49`，权限 `system_config:write`，`/configs` 兼容别名同入口）。管理员一次性保存多项配置（如密码策略 + SMTP），其中一项写入失败时，服务层 `continue` 吞错，handler 仍 `common.Success` 返回 200 与只含成功项的结果数组。前端没有逐项失败信号，用户误以为全部保存；已成功项留在库中，失败项缺失，操作员按页面提示重试会造成重复的部分写入，安全相关配置（密码长度、2FA、登录锁定）可能停留在与界面显示不一致的旧值。
- **复现步骤**：① 租户 7 已有 `sessionTimeout=30`；② 批量请求 `[{key:sessionTimeout,value:60},{key:smtpHost,value:mail.internal}]`；③ 令第二条 `Create` 抛错（DB 抖动/约束/超时）；④ 修复前调用返回 `err=nil`、结果数组仅 1 项，API 200；⑤ 读库 `sessionTimeout=60`、`smtpHost` 不存在。
- **根因**：`handlers/systemconfig/service.go::BatchUpdateSystemConfigs` 对查询/创建/更新的每条错误都只 `logger.Errorf` 后 `continue`，且逐条用根客户端独立提交，既无失败上抛也无事务边界。
- **涉及代码**：`itsm-backend/handlers/systemconfig/service.go`（仅该方法）；handler / 路由 / DTO 未改（成功响应现在由 Service 的 fail-closed 保证诚实）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：整批一个 `s.client.Tx(ctx)`，查询/更新/创建全部走 `tx`；更新补 `TenantIDEQ + DeletedAtIsNil` 写谓词；任一错误带配置 key 上抛，整笔回滚；仅全部成功后 `Commit`。
- **回归用例**：`handlers/systemconfig/batch_update_honesty_test.go` 三例——① 第二条写入失败必须返回错误、结果为空且第一条回滚、失败项未落库；② 两条全部成功返回完整结果并落库（防「一律报错」假绿）；③ 同名 key 跨租户更新不得改写他租户行。
- **验收证据**：修复前用例①精确红（`Expected error ... but got nil`），另两例绿；两路反向注入（恢复 `continue` 吞错；错误返回前提前 `tx.Commit()`，各 `MATCH_COUNT=1` 且可编译）分别精确红在「期望 error 实得 nil」与「期望 30 实得 60」；`cp` + `cmp` 逐字恢复后 3/3 绿。详见 `test-coverage-matrix.md` §9。
> r74 更新：本轮基于 `origin/main@bd4365515`（CI 绿），新增 QA-0324（CMDB 批量删除整批回滚后 successCount 仍 >0）。

## QA-0324 — CMDB 批量删除整批回滚后仍报 successCount>0（P1，API 成功但数据库状态错误）

- **影响范围**：`DELETE /api/v1/cmdb/cis/batch`（路由带 `cmdb:delete`，`ConfigurationItemService.BatchDeleteCI`）。批量里只要有一条 CI 在事务内 retire 失败（历史写入失败 / 版本冲突 / DB 抖动），整笔事务回滚、一条都没删，但响应仍把回滚前 `retireCIInTx` 成功过的条数计入 `successCount` 并以 HTTP 200 返回。运维/前端据此认为部分 CI 已删除，实际全部仍在；重试时又因状态未变产生重复判断，属于「API 200 ≠ 业务成功」。
- **复现步骤**：① 同租户建两条 active CI（ci1、ci2）；② 用 ent hook 仅对 ci2 的 `ConfigurationItemHistory.Create` 注入非约束错误（ci1 的 retire 照常成功）；③ 调 `BatchDeleteCI({ids:[ci1,ci2]})` → 修复前返回 `successCount=1, failedCount=1`；④ 查库：ci1、ci2 均仍为原生命周期，历史一行未增——1 条「成功」是被回滚掉的假象。
- **根因**：`BatchDeleteCI` 的 `len(failedIDs)>0` 回滚分支只 `tx.Rollback()`，未像同文件的 `BatchCreateCI` / `BatchUpdateCI` 那样把 `successCount` 归零。回滚抹掉了事务内所有 retire，`successCount` 却保留了回滚前的累加值。
- **涉及代码**：`itsm-backend/internal/services/configuration_item_service.go`（`BatchDeleteCI` 回滚分支，新增 `successCount = 0`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：回滚分支在 `tx.Rollback()` 成功后置 `successCount = 0`，与 `BatchCreateCI`/`BatchUpdateCI` 语义一致；全部成功的提交路径不变。
- **回归用例**：并入既有 `internal/services/cmdb_audit_regression_test.go` 两例——`TestCMDBAuditBatchDeleteRollbackReportsZeroSuccess`（部分失败回滚后 successCount=0 + 两条 CI 均未退役 + 历史未增）、`TestCMDBAuditBatchDeleteCommitsAllOnSuccess`（正控制：全成功时 successCount=2 且两条 CI 确已退役）。并入既有文件而非新建，避免 C.6.4 产物面棘轮（`internal/services` 仍 388）。
- **验收证据**：修复前判别用例精确红（successCount=1 期望 0），正控制绿；反向注入（把 `successCount = 0` 改为 `_ = successCount`，`MATCH_COUNT=1` 且可编译）判别用例再次精确红、正控制仍绿；`cp`+`cmp` 逐字恢复后两例全绿。`internal/services` 整包 `go test` 105.345s 全绿，`go build -p 1 -ldflags='-s -w' ./...`、vet、pinned gofumpt v0.7.0 通过。详见 `test-coverage-matrix.md` §12 与 `release-gates.md` r74 增补。

## QA-0326 — 全非法工作日配置导致 SLA 截止时间计算无限循环挂死（P0）

- **影响范围**：`itsm-backend/service/sla/engine.go` 的 `parseBusinessHoursConfig` / `isWorkDay` / `nextWorkDayStart` / `adjustToBusinessHoursStart`。任何启用业务时间窗口（非 24×7）的 SLA 策略，一旦保存了全越界或类型不符的 `work_days`（如 `[8,9]` / `[0]` / `["Monday"]`），`workDays` 成空 map，`nextWorkDayStart` 的 `for !isWorkDay` 恒真无限推进日期，SLA 响应/解决截止时间计算把请求 goroutine 永久挂死。工单/事件创建与该租户 SLA 监控扫描均会堆积挂死 goroutine，可致服务整体不可用。
- **复现步骤**：① `parseBusinessHoursConfig({"work_days":[8,9],"start_time":"09:00","end_time":"18:00"})` → `workDays` 为空 map；② `ComputeDeadlines` 传入该 BusinessHours + 任一 Monday 起始时间 → 3 秒内不返回（修复前）；③ parse 层断言 `len(cfg.workDays)==0` 直接成立。
- **根因**：配置归一化缺少 fail-closed 边界。「非法配置」被静默归一成「无任何工作日」，下游循环把「无工作日」当有限状态处理，形成活锁。
- **涉及代码**：仅 `itsm-backend/service/sla/engine.go`（`parseDays()` 后 +8 行守卫）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：`if len(cfg.workDays) == 0 { cfg.workDays = defaultBusinessHoursConfig().workDays }` —— 与「未配置 work_days」同义（默认周一至周五），绝不放大成 24×7。
- **回归用例**：并入既有 `engine_test.go` 两例——`TestParseBusinessHoursConfig_AllInvalidWorkDaysFailClosed`（work_days/workdays 两键：空表必回落默认工作日、周末不得被当工作日）、`TestComputeDeadlines_AllInvalidWorkDaysDoesNotHang`（端到端 3 秒超时锁不挂死 + 截止时间非 nil）。并入既有文件避免新增文件触发 C.6.4 棘轮。
- **验收证据**：红前置两例精确红（parse 空表红 + 端到端 3 秒超时红证明真实挂死）；反向中和 fail-closed 后两例再次精确红，`cp`+`cmp` 逐字恢复后 sla 包全量 1.099s 全绿、gofumpt v0.7.0 零命中、哨兵=0。注：原承载 PR #283 含 7589 行删除（倒退分支，会回退 QA-0303 等），本轮从最新 main 干净隔离树只移植最小修复，见审计报告 §9.2。

## QA-0327 — 变更评审组成员更新跨租户身份回显 + 空引用 panic（P1，水平越权 + 500）

- **严重程度**：P1（跨租户用户身份泄漏 + 可触发的服务端 panic→500；身份面属审计敏感数据）。
- **影响范围**：`PUT /api/v1/change-review/members/:id`（`router/change_review_routes.go:16`，`change:write`）。`handlers/change_review/service.go::UpdateMember` 在成员行通过本租校验后，用无租户谓词的 `s.client.User.Get(ctx, member.UserID)` 解析引用用户并回显 `userName`/`email`。`ChangeReviewMember.user_id` 是不带 FK edge 的普通整数字段（`ent/schema/change_review_member.go:21`），历史导入/迁移可能留下指向他租用户或已不存在用户的成员行——`ListMembers` 已有同类纵深防御注释，但 UpdateMember 遗漏。
- **复现步骤**：① 租户 A 管理员；② 构造租户 A 的成员行，`user_id` 指向租户 B 用户（Stranger B / cr-b@example.com）；③ `PUT /change-review/members/{id} {"role":"chair","isActive":false}`；④ 修复前返回 200，响应体含 `"userName":"Stranger B","email":"cr-b@example.com"`（跨租户 IDOR）。变体：成员 `user_id` 指向不存在的用户 → `User.Get` 返回 nil+err，仅告警后 `user.Name` 解引用 → gin.Recovery 转 500，且成员角色已被改（半提交）。
- **根因**：① 身份回显的用户解析缺租户谓词（`User.Get` 实为 `Query().Where(ID(id)).Only()`）；② not-found 时继续解引用 nil `user`；③ 用户解析放在成员更新之后，失败留下「角色已改、响应失败」半提交；④ handler 用 `FailWithErr` 丢弃领域安全文案，统一压成「操作失败」。
- **涉及代码**：`itsm-backend/handlers/change_review/service.go`（`UpdateMember`）、`itsm-backend/handlers/change_review/handler.go`（`UpdateMember` 改 `RespondError`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：在请求租户内以 `Where(entuser.ID(existing.UserID), entuser.TenantID(tenantID)).Only(ctx)` 解析引用用户，且放在成员更新之前；缺失返回 `NewBusinessError(ParamErrorCode, "评审组成员关联的用户不存在或不属于当前租户，请先移除该成员", "")`，整笔拒绝（更新未发生）；handler 改用 `RespondError(c, err, "操作失败")` 透出领域安全文案、未知错误仍回落兜底。
- **回归用例**：`handlers/change_review/update_member_user_scope_test.go` 3 例——① 他租 user 引用不回显他租身份且零副作用（拒绝后角色/激活态未变）；② dangling user 引用是 4xx 而非 500、无半提交；③ 本租正常成员仍更新并正确回显本租姓名。
- **验收证据**：修复前两例精确红（① 200 泄漏 `Stranger B`/`cr-b@example.com`；② 500 + 真实 nil-deref 堆栈）；反向注入仅移除租户谓词（`MATCH_COUNT=1`，可编译）→ ① 再红（200 泄漏）；`cp`+`cmp` 逐字恢复两文件 `BYTE_IDENTICAL` 后整包 `go test ./handlers/change_review/... -count=1` EXIT=0（8 存量 + 3 新例全绿）；build(`-p 1 -s -w`)/vet/pinned gofumpt v0.7.0/docs-gate --strict 8/8 全绿。详见 `test-coverage-matrix.md` §11。
- **验证边界**：本轮零业务装配变更，未跑 Playwright / 场景 A–G / 真实 PG 并发 / 空卷首装 / 升级预检 / 备份恢复；缺陷在同步 HTTP 请求路径，集成测试足以确定性复现与回归。

## QA-0329 — 工单评分业务拒绝文案被吞成「操作失败」（P2，错误信息不可操作 / 需求 #9）

- **影响范围**：`POST /api/v1/tickets/:id/rating`（路由带 `ticket:update`）。服务层对三类业务违规返回带可操作文案的 `BusinessError`：待解决工单「只能对已解决或已关闭的工单进行评分」、非申请人「只有申请人可以评分」、重复评分「该工单已经评分过了」；但 handler 用 `common.FailWithErr(c, err, "操作失败")`，`classifyError` 已提取领域文案却被 `FailWithErr` 丢弃，只写 publicMsg。用户看到「操作失败」无从判断该换工单、换账号还是查看已有评分——业务拒绝退化成无信息盖章，评分闭环在客户端无法自恢复。HTTP 状态码/业务码正确（400/1001、403/2003、409/4090），仅文案失信息；与「防枚举」无关（不涉及存在性泄露）。
- **复现步骤**：① 造一条 `status=open` 工单，申请人持 `ticket:update` 提交 `{"rating":5}` → 修复前 400/1001 但 message=`操作失败`，不含状态原因；② 同租户非申请人对 `resolved` 工单评分 → 403/2003 但 message=`操作失败`；③ 申请人对已评分工单再提交 → 409/4090 但 message=`操作失败`。
- **根因**：`handlers/ticket_rating/handler.go::SubmitRating` 错用 `FailWithErr`（其注释明确「保留 handler 传入的 publicMsg 而不是领域错误自带文案；需要领域文案时用 RespondError」）。领域文案是面向中文终端用户的可操作提示，正是应当透出的那一类；用错 helper 与 r81 的 change-review 同源。
- **涉及代码**：`itsm-backend/handlers/ticket_rating/handler.go`（`SubmitRating` 错误分支一行改为 `common.RespondError`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；未分类错误仍回落 fallback 且不泄漏 `err.Error()`。
- **修复**：`FailWithErr` → `RespondError`：分类成功透出领域安全文案；未分类（驱动错误等）回落 `操作失败`，`classifyError` 对未知错误返回 `ok=false` 保证不泄漏内部串。
- **回归用例**：`handlers/ticket_rating/rating_error_message_test.go` 三例——三类业务拒绝的 message 必须包含各自可操作文案；另有一例未分类错误仍回落 generic、不含内部串（正控制）。复用同包 `newFixture`（真实 ent + SetupRoutes + JWT）。
- **验收证据**：修复前三例精确红（message=`操作失败`，日志可见领域层已构造正确文案）；反向注入把 `RespondError` 改回 `FailWithErr`（`MATCH_COUNT=1`，可编译）三例再精确红；`cp`+`cmp` 逐字恢复后整包全绿（含既有 HTTP 契约 7 例）；`handlers/ticket_rating` 与 `common` 包 `go test` EXIT=0、vet/gofumpt v0.7.0 干净、docs-gate --strict 8/8、C.6.4 产物面 388=388 不变。
> r85 更新：本轮基于 `origin/main@42555c9a`，新增 QA-0330（评审组审批人跨租户身份泄漏 + 停用成员可审批）。

## QA-0330 — 变更审批链评审组解析注入他租审批人 / 停用成员（P1，跨租户身份泄漏 + 审批绕过）

- **影响范围**：`review:REVIEW` / `review:EREVIEW` 审批链步骤（变更 / 服务申请的审批计划求值）。`resolveReviewMembers` 注释声明「租户隔离、仅活跃成员」，但成员行 `ChangeReviewMember.user_id` 是无 FK edge 的整数字段——历史脏数据、用户跨租户重装后主键复用都可能让它指向他租用户。旧实现只给成员行查询加 `TenantID` 谓词，用户详情却用无租户谓词的 `client.User.Get(ctx, m.UserID)` 解析，于是他租用户 ID + 姓名被注入本租变更审批链的 `ApproverIDs` / `ApproverNames`，外租人员成为本租变更的合法审批人（P0-04 租户隔离 + P0-01 审批归属一致性）；停用成员（`active=false`）同样被当成可审批人，指派给无法登录的账号会造成永久无人可批。
- **复现步骤**：① 建租户 A、B；② 在 A 建 REVIEW 成员行，`user_id` 指向 B 的用户，另建一条指向 A 的停用用户和一条指向 A 的活跃用户；③ 用 `role="review:REVIEW"` 的审批链在租户 A 求值；④ 修复前 `ApproverIDs` 含 B 用户与停用用户 ID，`ApproverNames` 回显他租姓名。
- **根因**：用户详情读取缺少租户谓词与 `active` 过滤；同文件 `resolveFallbackApprovers` 与 `handlers/change_review/service.go::ListMembers` 已有正确口径，唯独本路径遗漏。
- **涉及代码**：`itsm-backend/internal/services/approval_chain_evaluation.go`（`resolveReviewMembers` 一处查询）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：用户详情改用 `client.User.Query().Where(user.ID(m.UserID), user.TenantIDEQ(tenantID), user.Active(true)).Only(ctx)`，缺失即静默跳过，与同文件兜底解析与管理端列表口径一致。
- **回归用例**：并入既有 `internal/services/approval_chain_evaluation_test.go` 两例——① `TestEvaluateApprovalChain_ReviewMembersTenantScopedAndActive`（经公开 `Evaluate` 断言他租/停用都不进候选、本租活跃保留）；② `TestResolveReviewMembers_TenantScopedAndActive`（直接断言解析函数，防「只堵 Evaluate 一条路」假修复）。
- **验收证据**：修复前两例精确红（`[]int{1,2,3} should not contain 2 / 3`，姓名同样泄漏）；反向注入仅移除 `TenantIDEQ`（`MATCH_COUNT=1`，可编译）他租用户再次进入候选；`cp` + `cmp` 逐字恢复后两例全绿；`internal/services` 整包 `go test` 99.994s 全绿；build(`-p 1 -s -w`)/vet/pinned gofumpt v0.7.0 通过。详见 `test-coverage-matrix.md` 与 `release-gates.md` 的 r85 记录。
> r86 更新：本轮基于 `origin/main@42555c9a0`，新增 QA-0331（CMDB 统一 CI 类型基线只给 8 类、缺 5 类统一抽象，商业场景 B/C 无落点，P1）。
> r86 补登记：QA-0332（CI 属性模板既无种子也无前端入口，P1）—— 见文末与审计报告 §10.4，代码修复留作下一轮独立切片。
> r81 更新：本轮基于 `origin/main@a9e4c1a1d`，新增 QA-0327（变更评审组成员更新跨租户身份回显 / 空引用 nil-deref 500）。

## QA-0331 — CMDB 统一 CI 类型基线只给 8 类，缺 5 类统一抽象（P1，商业场景 B/C 无落点）

- **影响范围**：`itsm-backend/pkg/seeder/manifest_definitions.go` 的 `ciTypeDefinitions()`、`itsm-backend/config/seed/default.json` 的 `ci_types`。CMDB 建项的类型下拉开箱只有 8 项通用类型（server/database/network/storage/application/middleware/cloud_vm/kubernetes），任务书要求的 13 类统一 CI 抽象缺 `business_service` / `application_environment` / `deployment` / `runtime_instance` / `container` / `industrial_equipment`。后果：①「一个应用多套独立生产环境」的应用拓扑（服务→应用→环境→部署→实例）无法建模；②工业设备（制造设备维护场景 C）没有类型可挂，CI 台账退化为自由文本 `ci_type` 字段；③业务服务节点缺失，影响分析无法从技术资产跨到业务线。
- **复现步骤**：① `ciTypeDefinitions()` 返回 8 条，逐一比对 13 类必需 code，缺 6 条；② `config/seed/default.json` 的 `ci_types` 同样只有 8 条；③ 全新部署后打开 CMDB 建项表单，类型下拉只有 8 项。
- **根因**：CMDB 类型目录是数据驱动的（`ci_types` 表 + `CIAttributeDefinition` 属性模板 + 父子层级），模型层完备；但产品基线只铺了通用 IT 资产，未按统一 CI 抽象补齐。`business_service` 仅出现在独立 CMDB 兼容入口（`cmd/cmdb/main.go` 的 `cmdb_ci_business_service`）与工具入参枚举中，主链路基线未落地——双轨且主链缺失。
- **涉及代码**：`itsm-backend/pkg/seeder/manifest_definitions.go`（`ciTypeDefinitions()`，+6 条）、`itsm-backend/config/seed/default.json`（`ci_types`，+6 行）、`itsm-backend/pkg/seeder/manifest_digest_test.go`（+2 个守卫测试）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：①内置基线补齐到 13 类；②shipped default.json 同步补齐——该段合并语义是**整体替换**（`mergeSeedConfig` 对 `override.CITypes` 直接赋值；`expectedCITypes()` 在 JSON 非空时完全以 JSON 为准），两处不同步则补的类型永不生效；③历史 code `server`/`cloud_vm`/`kubernetes`/`network` 不重命名——它们被 `ci_type` 字段默认值 `"server"`、云发现投影 `ecs|cvm|ec2→cloud_vm` 与 `pod→kubernetes`、规范类型排序白名单硬编码依赖，重命名会让存量 CI 指向已不存在的类型并打断发现链路。
- **升级路径**：内置清单已计入 `cmdb-core` 组件摘要（`manifest_digest.go` 的 `ci-type-default=` 条目），新增类型改变 checksum → 存量部署升级时 cmdb-core 重放 → `seedCITypes` 的「存在则跳过、不存在则创建」把新类型补进存量租户。零 DDL、零数据迁移。
- **回归用例**：并入既有 `manifest_digest_test.go` 两例——`TestBuiltinCITypesCoverUnifiedCIabstraction`（13 类齐备且属性非空）、`TestShippedDefaultJSONCITypesMatchBuiltinBaseline`（双向一致：shipped 有而内置无、内置有而 shipped 无、同名属性漂移均须红）。并入既有文件避免 C.6.4 产物面棘轮。
- **验收证据**：红前置精确红于「CI type baseline missing business_service」；两路反向注入（shipped 删 `industrial_equipment` → 精确红「would never be installed」；内置删 `business_service` → 两例各自精确红）后 `cp`+`cmp` 逐字恢复，哨兵=0；`pkg/seeder` 整包 22.674s 全绿；`internal/initialization` / `cmd/...` / `internal/services` 全绿；gofumpt v0.7.0 零命中、vet 通过、docs-gate 8/8、gate-at-head C.6 判定行一致 0 FAIL。详见 `docs/audit/product-audit.md` §10.2。

## QA-0332 — CI 属性模板既无种子也无前端入口，补齐的类型是空壳（P1）

- **影响范围**：CI 属性模板（`ci_attribute_definitions`）。模型完备（`ent/schema/ciattributedefinition.go` 18 字段：type / required / unique / default_value / validation_rules / enum_values / reference_type / group_name / placeholder / is_searchable / is_system 等）；后端 CRUD 完整（`router/cmdb_routes.go:72-84` 列表 / 详情 / 增 / 改 / 删）。但 **① `pkg/seeder` 无 `seedCIAttribute*` 函数，属性模板不在 `manifest_digest.go` 任何组件摘要内 → 没有任何内置模板；② 前端 `app/(main)/cmdb/ci-types/page.tsx` 零 `attribute` 引用，`lib/api/cmdb-api.ts` 无属性模板 API 封装 → UI 上无处可维护**。后果：QA-0331 补齐的 13 类 CI 类型是**空壳**——有类型名、无属性定义；运营人员无法为 `industrial_equipment` 定义「设备编号 / 厂商 / 位置 / 运行状态 / 维保计划」，也无法为 `runtime_instance` 定义「副本数 / 镜像 / 端口」。任务书「工业设备模型支持扩展属性、但不污染通用 CI 核心模型」无法落地。
- **复现步骤**：① `grep -rn "seedCIAttribute" itsm-backend/pkg/seeder/` → 零命中；② 全新部署后查 `ci_attribute_definitions` → 空表；③ 打开 CMDB「配置项类型」页 → 无属性模板入口；④ `GET /api/v1/cmdb/ci-types/:id/attributes` 返回空数组。
- **根因**：属性模板是「类型 → 属性」的二级数据模型，产品基线只覆盖了一级（CI 类型），二级既无种子也无 UI 入口。
- **修复建议（下一轮切片）**：① 新增 `seedCIAttributeDefinitions()`，与 CI 类型同事务、同组件（`cmdb-core`）落地，属性模板清单必须纳入 `cmdb-core` 摘要——否则存量租户收不到新模板；② 属性模板绑定 `ci_type_id`（表已有 `(tenant_id, ci_type_id, name)` 唯一索引，天然支持按类型挂模板，符合「不污染通用 CI 核心模型」）；③ 优先为 `industrial_equipment` 与 `runtime_instance` 提供内置模板；④ 前端在 `cmdb/ci-types/page.tsx` 增加属性模板抽屉（按类型分组、必填/唯一/枚举/引用类型编辑），`cmdb-api.ts` 补 5 个方法；⑤ 回归：播种幂等、摘要变更触发存量重放、前端组件测试覆盖属性模板增删改主路径。
- **验收证据**：**V4.0 r90 已修复，待 PR 审批**。回代码复核修正根因：前端 `admin/cmdb-types/page.tsx` 已有完整属性模板编辑器（r87 结论），且前端从不调用 `/cmdb/attributes/*` CRUD（仅 `types/cmdb.ts` 声明），真实消费路径是 `CIType.attributeSchema`（`ci-editor-shared.ts:196` / `CIBasicInfo.tsx:41`）。缺口是 seeder 从未写该字段，不是二级表无种子。修复：`CITypeSeed` 增 `AttributeSchema`，`ciTypeDefinitions()` 为 business_service/application_environment/deployment/runtime_instance/industrial_equipment 5 类内置模板；`seedCITypes` 创建时写入并对存量空模板（NULL）按 `AttributeSchemaIsNil()` 回填、不覆盖租户自定义；`default.json` 同步（整体替换语义）；`cmdb-core` 摘要纳入 `ci-attr-schema-default=` 以触发存量重放。4 例判别测试（含真实 seeder 装配），两路反向中和精确红、`cmp` 逐字恢复。零 schema/迁移/路由/权限码/API/前端。细节见 `docs/audit/product-audit.md` §14。

## AUDIT-004 — `cmd/cmdb/main.go` 存在第二套 CI 类型清单，与主链路 code 命名不同（P2）

- **影响范围**：`itsm-backend/cmd/cmdb/main.go:245-263` 的 `ciClasses` 清单（`cmdb_ci` / `cmdb_ci_server` / `cmdb_ci_ip_switch` / `cmdb_ci_ip_router` / `cmdb_ci_ip_firewall` / `cmdb_ci_vm_instance` / `cmdb_ci_database` / `cmdb_ci_kubernetes` / `cmdb_ci_business_service`）与主链路 `pkg/seeder/manifest_definitions.go` 的 `ciTypeDefinitions()`（`server` / `cloud_vm` / `kubernetes` / `network` …）命名体系不同。
- **复现步骤**：对比两处清单的 name 取值——前缀与取值均不同；主链路已补 `business_service`，独立入口是 `cmdb_ci_business_service`。
- **根因**：`cmd/cmdb` 是独立 CMDB 兼容入口（历史上还有硬编码 `tenant_id = 1` 的问题记录），未收敛到主链路的类型词表。
- **影响**：运营人员若从独立入口建 CI，会与主链路台账互不相通；本轮补齐的 13 类统一抽象在独立入口不可见。
- **修复建议**：把 `cmd/cmdb` 的类型清单改为引用主链路 `ciTypeDefinitions()`（或明确标记该入口为 dev-only 并在 UI 隐藏），收敛为单一词表。
- **验收证据**：待回填（本轮仅登记）。

## QA-0333 — 值班回执 API 响应缺 json tag，前端读 undefined 致 UI 无法回执（P1）

- **影响范围**：QA-0303 值班回执四个端点（列表 / 详情 / 确认 / 拒绝）的 HTTP 响应；场景 B（告警事件闭环 + 值班回执）UI 不可签字。
- **复现步骤**：登录后进入值班回执列表，派单目标显示 `#`、值班人显示 `用户#undefined`、状态显示 `—`、操作列无「确认受理」按钮；抓包看 `GET /api/v1/on-call/acknowledgements` 响应为 `{"ID":4,"TargetType":"incident","TargetID":4,...}`（PascalCase），而前端按 camelCase 读取。
- **根因**：`handlers/on_call/acknowledgement.go` 的 `Acknowledgement` 结构体无 json tag，Go 默认输出 PascalCase；前后端单测都不校验真实 JSON 序列化形态（后端用结构体字段访问、前端用 camelCase mock），只能由 E2E 暴露。
- **涉及代码**：`handlers/on_call/acknowledgement.go`（+ 新增 `acknowledgement_json_contract_test.go`）。
- **修复**：给结构体 14 字段补 camelCase json tag（可选字段加 omitempty），与前端 `OnCallAcknowledgement` 类型对齐。零 schema/迁移/路由/权限码/API 契约（字段名集合不变）/前端。
- **验收证据**：V4.0 r102 已修复。红前置精确红于 PascalCase 键泄漏（真实 JSON 与证据包逐字一致）；反向中和后精确红、`cp`+`cmp` 逐字恢复、哨兵零命中；on_call 整包全绿；swagger 零漂移。详见 `docs/audit/product-audit.md` §21。

## QA-0334 — 通知偏好批量保存吞错、HTTP 200 假成功且半提交（P1）

- **严重程度**：P1（API 成功但数据库状态错误；通知渠道配置与界面不一致，直接影响 SLA 升级通知是否送达）。
- **影响范围**：`PUT /api/v1/notification-preferences`（`router/common_system_routes.go:214`，`notification:write`）→ `handlers/notification/handler.go::BulkUpdatePreferences` → `preferenceService.BulkUpdatePreferences`。批量设置某事件类型的邮件/站内/短信/推送开关时，任一条写入失败（DB 抖动、约束、超时）旧实现只打 Warn 日志后 `continue`，handler 用 `nil` error 回 200 且结果数组只含成功项。用户看不到失败信号；失败渠道随后按旧偏好投递或漏投，SLA 告警/审批提醒链路失真，重试又对已落库项重复写入。
- **复现步骤**：① 租户 A 用户 u1；② 批量请求 `[{eventType:ticket_created},{eventType:ticket_assigned}]`；③ 在第二条 `NotificationPreference.Create` 注入失败；④ 修复前返回 `err=nil`、响应仅 1 项、HTTP 200；⑤ 读库 `ticket_created` 已落库、`ticket_assigned` 不存在。更新分支变体：第一条已存在的 `ticket_created.email_enabled=true` 被改成 false、第二条失败 → 修复后旧值应保留 true。
- **根因**：`BulkUpdatePreferences` 逐条调用单条写入、捕获错误后 `continue`，既不上抛也无事务边界，且逐条用根客户端独立提交。
- **涉及代码**：`itsm-backend/handlers/notification/preference_service.go`（抽出 `createOrUpdatePreferenceWithClient`（`client *ent.Client` 承载查询/更新/创建），`BulkUpdatePreferences` 单事务 + `tx.Client()` + fail-fast）；`handlers/notification/handler.go`、路由、DTO 未改（Service 的 fail-closed 保证 200 响应诚实）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：整批一个 `s.client.Tx(ctx)`，`defer tx.Rollback()`（Commit 后 no-op）；任一条错误带 `第 N 条（事件类型）` 上抛，全部成功才 `Commit`。与 `handlers/systemconfig.BatchUpdateSystemConfigs`（QA-0323/r73）及事务连接归属纪律（QA-0301/r25）同口径。
- **回归用例**：`handlers/notification/preference_bulk_atomicity_test.go` 三例——① 创建分支部分失败：必须报错、不得返回部分数据、错误文案含 `ticket_assigned`、库中零行；② 正控制：全成功 2 条全部落库；③ 更新分支部分失败：第一条的旧值 `email_enabled=true` 必须回滚保留。全部使用真实 ent + SQLite 内存库（`cache=shared&_fk=1`，真实租户/用户 FK）+ ent hook 确定性故障注入。
- **验收证据**：修复前 2 例精确红（`Expected error ... but got nil`）、正控制绿；反向注入恢复 `continue` 吞错（`MATCH_COUNT=1`，可编译）两例再精确红；`cp` + `cmp` 逐字恢复后三例与整包（含既有 15 例）全绿。`go vet` / pinned gofumpt v0.7.0 / `go build -p 1 -ldflags='-s -w' ./...` / docs-gate --strict 8/8 均通过。详见 `test-coverage-matrix.md` §r92。

## QA-0335 — 分派规则畸形 actions：保存 200 假成功 + 执行 panic（P1，API 成功但业务不可用 / 错误信息不可操作）

- **影响范围**：`POST /api/v1/tickets/assignment-rules`（`assignment_rule:write`）、`POST /api/v1/tickets/assignment-rules/test`、`POST /api/v1/tickets/:id/auto-assign`（`ticket:assign`）、工单自动化规则触发路径。管理员可通过 HTTP 提交任意 `actions` JSON，写面无校验即落库返回 200；执行侧 `internal/services/ticket_assignment_rule_service.go::executeRuleAction` 对 `actionValue.([]interface{})` 与 `users[idx].(float64)` 做 unchecked type assertion。把 `round_robin`/`load_balance` 配成标量（如 `{"type":"round_robin","value":7}`），或数组里放字符串，执行即 panic：请求线程被 Recovery 兜成 500，工单没有被分派；规则试运行同样 500，操作员看不到「哪个字段写错了」，只能反复重试或删规则。
- **复现步骤**：① 以 `assignment_rule:write` 用户 POST `{"name":"坏规则","conditions":[],"actions":{"type":"round_robin","value":7},"isActive":true}` → 修复前 200 + 规则已落库；② 对任意工单 POST `/api/v1/tickets/:id/auto-assign` → panic → 500，工单 `assignee_id` 未变；③ 对历史脏规则 POST `/assignment-rules/test` → 500，无可执行原因。
- **根因**：写面（`CreateAssignmentRule`/`UpdateAssignmentRule`）把 `map[string]interface{}` 当作不透明 JSON 直存；执行侧假定数组形态且成员必为 float64，两处 unchecked 断言在管理员可配置输入上 panic；handler 错误分支用 `FailWithErr` 丢弃领域文案。
- **涉及代码**：`itsm-backend/internal/services/ticket_assignment_rule_service.go`（新增 `validateAssignmentRuleActions` / `ruleActionInt` / `ruleActionIntSlice` 单一判据，Create/Update/execute 三处共用；`executeRuleAction` 改 checked conversion）；`itsm-backend/handlers/assignment_smart/handler.go`（Create/Update 错误分支 `FailWithErr` → `RespondError`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：写面先校验再落库——`user` 必须正整数用户 ID，`round_robin`/`load_balance` 必须非空正整数 ID 数组，`type` 必须为三种受控值；执行面对历史坏配置复用同一校验，返回带字段指引的 400/4000 领域错误，试运行 reason 可见，不再 panic。数值转换兼容 JSON `float64` 与 Go 侧 `int`/`json.Number`，拒绝小数（避免静默截断责任人）。
- **回归用例**：`internal/services/ticket_assignment_service_test.go` 的 `TestAssignmentRuleMalformedActionsNoPanic`（4 子例：标量 value / user 数组 / 字符串成员 / 未知 type）与 `TestCreateAssignmentRuleRejectsMalformedActions`；`handlers/assignment_smart/rule_lifecycle_http_test.go` 的 `TestAssignmentRuleMalformedActionsHttpHonesty`（写面 400/4000 + 文案含 value；历史坏规则试运行 200 且 reason 指明动作配置错误）。
- **验收证据**：修复前服务层精确红（2 子例 `interface conversion ... not float64/[]interface{}` panic，另 1 例「期望 error 得到 nil」），HTTP 层修复前 200 把坏规则落库；反向注入移除写面与执行面两处校验（各 `MATCH_COUNT=1`、可编译）后两层精确红，`cp`+`cmp` 逐字恢复后 affected 两包全绿（`internal/services` 101.757s / `handlers/assignment_smart` 0.234s）；`go build -p 1 -ldflags='-s -w' ./...`、`go vet`、pinned gofumpt v0.7.0、docs-gate --strict 结果见 `test-coverage-matrix.md` §9。
> r99 更新：本轮基于 `origin/main@f8442819c4`，新增 QA-0340（事件通用更新绕过解决/关闭/重开专用动作，SLA 与 BPMN 副作用失联）。
> r102 更新：本轮基于 `origin/main@65e79e77d`，新增并修复 QA-0342（变更单受指人跨租户 / 停用写入，API 200 但 DB 状态错误）。

## QA-0336a — 工单生命周期第三入口缺 SLA / BPMN 收敛（路径不对称，P1）

- **影响范围**：`PUT /api/v1/tickets/:id`（`handlers/ticket/service.go` 的 `Service.Update`）。该端点把 `status` 字段随表单一起提交，因此「解决 / 重开 / 关闭」三个业务动作在这里有**第二个可达入口**。工单生命周期共四条写入口，其余三条已与权威事实同生共死：

  | 入口 | 解决→SLA收口 | 重开→SLA复原 | 关闭→BPMN终止 |
  |:--|:--:|:--:|:--:|
  | `POST /tickets/:id/resolve` | ✅ | — | — |
  | `POST /tickets/:id/close` | — | — | ✅ |
  | `PUT /tickets/:id/status` | ✅ | ✅ | ✅ |
  | `POST /tickets/workflow/reopen` | — | ✅ | — |
  | **`PUT /tickets/:id`** | ❌ | ❌ | ❌ |

  三处失联：
  1. **重开**（`resolved → open/in_progress`）：`sla_states` 停留 `met|breached` 且 `resolved_at` 非空 → `FindOverdueAggregateIDs` 只扫 `status=active`，该工单**永久退出逾期列表与看板分母**；下一次解决还会被 `RecordResolutionInTx` 的「已 resolved 幂等早退」吞掉（`service/sla/store.go:348`），SLA 计时彻底失联。
  2. **解决**（`→ resolved`）：`sla_states` 停留 `active`，解决后的工单仍被逾期扫描当作未解决计入分母。
  3. **关闭**（`→ closed`）：BPMN 流程实例不终止、遗留待办不取消——**F1 同构形态**（`ebc01a701` 修过 `/close` 与 `/status` 两个入口，本入口被漏掉），表现为「工单已关闭却不断冒出新待办」。

  属「API 200 但数据库状态错误 / 权威事实与业务事实分叉」，直接卡死场景 A（企业 IT 服务台）的 SLA 与流程闭环。
- **复现步骤**：① 造 `status=resolved` 且 `sla_states.status=met` + `resolved_at` 非空、解决截止时间已过的工单；② `PUT /api/v1/tickets/:id` body `{"status":"open","version":<v>}` → 200，工单变 `open`；③ 读回 `sla_states` → 仍 `met` + `resolved_at` 非空；④ `FindOverdueAggregateIDs` → 该工单**不在**列表中；⑤ 再次 `PUT {"status":"resolved"}` → `RecordResolutionInTx` 因 `resolved_at` 非空**早退**，SLA 永不收口。关闭路径同理：`PUT {"status":"closed"}` 后 BPMN 实例仍 `running`、待办仍可完成。
- **根因**：收敛点虽落在 service 层（对），但**分派逻辑只覆盖「专用状态入口」**（`ResolveTicket` / `CloseTicket` / `UpdateStatus` / `workflow/reopen`），通用更新入口 `Update` 自带 `status` 字段却未走分派。逐个 handler 补必漏——与 r59/r45 的判据同构：**「同一业务动作的多条路径必须对称」**。
- **现网可达性**：非理论死路径。`itsm-frontend/src/components/ticket/TicketDetail.tsx:1325` 编辑表单含 `status` 字段 → `TicketApi.updateTicket` → `PUT /api/v1/tickets/:id`；`itsm-frontend/src/components/ticket/TicketKanban.tsx:196` 看板拖拽 → `updateTicket(ticket.id, { status: newStatus })` → 同一端点。
- **修复**：`handlers/ticket/service.go` 新增 `applyUpdate`，把 `Update` 的写面按「本次是否改变工单状态」分派到与其它入口**同一条**收敛路径——`→ closed` 走 `closeWithWorkflowTermination`（拿事务 client 终止 BPMN 实例）；`→ resolved` 走 `ResolveTicketWithTxHook` + `slaResolutionHook`（SLA 收口与状态写入同事务）；`→ open/in_progress` 且属重开走 `ReopenTicketWithTxHook` + `ReopenTx`（SLA 复原与状态写入同事务）；状态未变或其余状态回落普通 `repo.Update`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **回归**：`handlers/ticket/update_sla_symmetry_test.go` 4 例——重开后清 `resolved_at`、回 `active`、**重新进入逾期扫描分母**（闭环断言）；解决后写入 `resolved_at`、退出 `active`、**不再出现在逾期列表**（闭环断言）；SLA hook 失败时整笔状态写入回滚（不留「工单已 resolved 但 SLA 仍 active」的半截事实）；写 closed 必须经事务钩子并终止 BPMN 实例、终止器拿到**事务 client**（F1 同构锁）。
- **r95b 补强（Codex 自动评审两发现，均成立）**：① **生命周期分派丢弃同请求提交的其它字段**——r95 的 `applyUpdate` 分派到三个 **status-only** 钩子，它们各自构造只含 `Status`/`Version`（解决时另加 `Resolution`）的新 params，同请求提交的 title/description/priority/assignee/category/formFields 全部被丢弃而 API 返回 200（假成功）；现网载荷=详情页编辑表单（`TicketDetail.tsx` 的 status 下拉与 title/priority 同表单提交）。② **丢失客户端 version，stale 写入被静默放行**——r95 三个分派分支都传 `current.Version`（服务端刚读到的版本），CAS 永远命中，而旧 `repo.Update` 用 `params.Version` 会返回 409；分派等于把乐观锁从「客户端版本」降级成「无条件覆盖」，过期客户端可覆盖别人刚做的生命周期决策。**修复**：新增窄契约 `TxTicketLifecycleUpdater`（`UpdateTicketWithTxHook`）+ `TxTicketLifecycleHook`，由 `EntRepository` 走底层 `TransactionalUpdater.UpdateWithTxHook` 携带**完整 UpdateParams** 与**客户端 version**，在同一事务内既写全部字段又执行 SLA/流程钩子；`applyUpdate` 三个分支统一改走它。**回归**：新增三例——解决分支字段保全（标题+优先级+解决方案全部落库且 SLA 收口语义不变）、关闭分支字段保全、stale version 解决写入必须 409 且状态不得被推进。三路反向验证（退回普通更新 / 模拟 status-only 丢字段 / 放行 stale version）各自精确红在对应断言，`cp`+`cmp` 逐字恢复，哨兵=0。零 schema/迁移/路由/权限码/API/前端。补强后的不变式：**同一业务动作的每条路径，必须在同一事务里写入「客户端提交的完整字段集 + 客户端提交的 version」，并在该事务内完成权威副作用。** 详见 `docs/audit/product-audit.md` §16。
- **验收证据**：**V4.0 r95 已修复（r95b 补强），待 PR 审批**。四例红前置精确红于「重开后必须清除 SLA 权威解决时间戳」「解决后必须写入 SLA 权威解决时间戳」「hook 失败不得返回成功」；三路反向注入（中和 closed 分支 / 中和 resolved 分支 / 中和重开分支）各自精确红在对应断言，`cp`+`cmp` 逐字恢复，哨兵=0。`handlers/ticket` 整包 1.5s 全绿；`internal/services` 101s / `internal/layering` / `service/sla` 全绿；`go build ./...` EXIT=0、vet 通过、gofumpt 零命中。详见 `docs/audit/product-audit.md` §15。

## QA-0336b — 规则自动分派把工单指派给跨租户/停用用户（P1，API 200 但 DB 悬空引用 / P0-01+P0-04）

- **影响范围**：两个生产入口——① 工单创建时按 TicketType 绑定规则自动分派（`ticket_service.go` → `AutoAssignWithRule`）；② `POST /api/v1/tickets/:id/auto-assign`（`ticket_assignment_smart_service.go::tryRuleBasedAssignment`，路由带 `ticket:assign`）。规则 `actions` 的 `type=user` / `round_robin` / `load_balance` 产出裸用户 ID 后直接 `SetAssigneeID` 落库，无归属/激活校验。
- **复现步骤**：① 租户 A 管理员建规则 `{"type":"user","value":<租户 B 用户 ID>}`（误配或接口篡改）；② 租户 A 建工单触发绑定规则自动分派，或对新工单调 `auto-assign`；③ 修复前返回 200 + `AssignedTo=<租户 B 用户 ID>`，读回 `ticket.assignee_id` 为他租 ID——本租处理人列表查不到该单，他租账号按租户谓词也查不到（悬空引用），SLA 责任人与工作流执行人不一致。④ 规则指向本租已停用用户（`active=false`）时同样落库，工单指派给无法登录账号。
- **根因**：`executeRuleAction` 只做类型断言与取模，返回裸 ID，不带租户/激活语义；两个调用点信任这个 ID 直接写库。对比 `ForwardTicket`（转发接收人 `user.TenantIDEQ(tenantID)+Active(true)`）与 `AssignTicket`（`getAvailableUsers` 同样双谓词），规则路径是唯一遗漏面。
- **涉及代码**：`itsm-backend/internal/services/ticket_assignment_smart_service.go`（新增 `validateRuleAssignee`，在 `AutoAssignWithRule` 与 `tryRuleBasedAssignment` 两处写库前调用）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：新增 `validateRuleAssignee(ctx, tenantID, userID)`：拒绝 `userID<=0`，并要求 `user.ID + user.TenantIDEQ(tenantID) + user.Active(true)` 命中后再落库，与既有接收人口径一致。绑定规则入口命中即返回领域错误（400/1001「分配规则指向的用户不存在、已停用或不属于当前租户」）；自动分派入口跳过该规则并 `continue` 到下一条/智能分配，记录 Warn 日志，保证整体可用性。
- **回归用例**：并入既有 `approval_service_auto_assignment_test.go`（避免 C.6.4 产物面增长）的 `TestRuleAutoAssignRejectsForeignAndInactiveAssignee` 四子例：跨租户被指派人拒绝（绑定规则入口）、停用被指派人拒绝（绑定规则入口）、本租激活用户正控制仍落库、跨租户被指派人在 auto-assign 入口被拒并降级。真实 ent + SQLite 内存库（`cache=shared&_fk=1`）。
- **验收证据**：修复前两入口精确红（「An error is expected but got nil」+ auto-assign 落他租 ID）；反向注入把租户/激活拒绝中和为 `_ = ok`（`MATCH_COUNT=1`，可编译，保留 import 使用）后三子例再精确红；`cp`+`cmp` 逐字恢复后 4/4 全绿。`internal/services` 整包 116.571s ok（另一次 110.992s 因 timer 时序用例在满载下偶发失败，单独重跑 `TestTimerScheduler_ScheduleAndFire` PASS、整包重跑 PASS，非本批引入）、`handlers/assignment_smart` 整包 0.166s ok、vet EXIT=0、pinned gofumpt v0.7.0 两文件零输出、C.6.4 产物面 388=388 不变。
> r93 更新：本轮基于 `origin/main@f8442819c4`，新增并修复 QA-0335（分派规则畸形 actions 保存假成功 + 执行 panic）。

## QA-0337 — BPMN 任务审计归属由跨租户实例反推（P1，跨租户审计污染 / 审计丢失）

- **影响范围**：`itsm-backend/internal/services/bpmn_audit_service.go` 的 `RecordTaskAssigned` / `RecordTaskClaimed` / `RecordTaskCompletedWithClient`。三处都用无租户谓词的 `client.ProcessInstance.Get(ctx, task.ProcessInstanceID)` 取实例，并把 `instance.TenantID` 作为审计行的 `TenantID`。`ProcessTask.process_instance_id` 是无 FK edge 的普通整数字段（`ent/schema/process_task.go`），历史导入、跨租户主键复用、数据修复都可能留下指向他租实例的悬空引用；实例行不存在时 `tenantID` 保持 0 仍写审计。后果：A 租户操作人姓名、候选人、流程变量写进 B 租户审计流（跨租户审计污染）；`tenant_id=0` 的审计在所有租户作用域查询中不可见（操作发生但无审计）。属 P0-04 租户隔离 + 需求 8「工单/资产/审批/审计一致性」。
- **复现步骤**：① 建租户 A/B，在 B 下建运行中的流程实例；② 建 `tenant_id=A`、`process_instance_id=B实例.ID` 的任务（schema 无 FK edge，合法落库）；③ 以 A 租户操作人调用 `RecordTaskClaimed`；④ 修复前审计行 `tenant_id=B`（判别用例实测 2 而非 1），B 租户管理员可见 A 的操作人；⑤ 变体：任务指向不存在的实例，审计行 `tenant_id=0`，任何租户都查不到。
- **根因**：审计归属取自「被引用的实例」而非「已通过对象级归属校验的任务」。任务侧 `AuthorizeTaskAccess` 已校验 `task.TenantID == 请求租户`，但审计写入另起炉灶、用无租户谓词读实例反推归属，两个权威源不一致。
- **涉及代码**：仅 `itsm-backend/internal/services/bpmn_audit_service.go`（新增 `taskAuditInstanceEnrichment`，三处 `TenantID` 赋值改为 `task.TenantID`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：实例业务键与定义 ID 只在 `task.TenantID` 内查询（同 tenant 时行为完全不变）；查不到时不写他租键/ID，用 `process_instance_key="unavailable"` 与按任务所属租户解析的定义 ID（再查不到用占位 1）——两者都是 `NotEmpty`/`Positive` 字段，不能返回空值让审计写入校验失败而丢审计。审计 `TenantID` 恒取 `task.TenantID`。
- **回归用例**：并入既有 `bpmn_process_executor_audit_test.go` 四例——分派/认领/完成三条写入各一例跨租户实例引用（断言审计行落在任务租户、操作人姓名未被改写）；一例同租户正控制（键/定义 ID 正常回填，防「一律置空」假修复）。并入既有文件以不触发 C.6.4 产物面棘轮。
- **验收证据**：修复前 3 例精确红（`expected 1, actual 2`，正控制绿）；反向注入旧口径（补回无租户谓词的实例查询、审计归属改从实例取，`MATCH_COUNT=3/1`）3 例再红、正控制仍绿；`cp` + `cmp` 逐字恢复（`BYTE_IDENTICAL`，哨兵计数 0）后 4/4 绿。相关三包 `go test -count=1` EXIT=0（96.973s / 2.821s / 5.835s）。详见 `test-coverage-matrix.md` r96 节与 `release-gates.md` r96 记录。
> r97 更新：基于 `origin/main@f8442819c` 修复 QA-0338（密码找回邮件服务生产装配遗漏）并登记 QA-0339。
> r98 更新：QA-0339 已修（配置化 `PUBLIC_BASE_URL` + 组合根注入 `SetBaseURL`，叠加 r97 分支同 PR #308）。
> r100 更新：基于 `origin/main@f986c8b3f` 修复 QA-0341（通用工单自动分配派给管理员，服务台接单 409 阻断）。
> r46 更新：本轮基于 `origin/main@9195502ec`（CI 绿），新增 QA-0312（Agent Learning Plane 发布门禁 TOCTOU）。
> r51 更新：本轮基于 `origin/main@7bdcd16aa`（CI 绿），新增 QA-0315（告警提升去重记账失败后重投重复建单）。
> r60 更新：本轮基于 `origin/main@0439958cd2`，新增 QA-0320（问题重开未回写 SLA 权威状态）。
> r66 更新：本轮基于 `origin/main@8e4b98fe4`，新增 QA-0322（批量删除假成功 / 跨租户 ID 静默跳过）。
> r73 更新：本轮基于 `origin/main@bd4365515`，新增 QA-0323（系统配置批量保存假成功 / 半提交）。
> r84 更新：本轮基于 `origin/main@42555c9a0`，登记并修复 QA-0326（全非法工作日配置导致 SLA 截止时间无限循环挂死，P0）。
> r83 更新：本轮基于 `origin/main@42555c9a0`，新增 QA-0329（评分业务拒绝文案被吞成「操作失败」）。
> r97 更新：本轮基于 `origin/main@f8442819c`，新增 QA-0338（资产/许可证请求体夹带他租关联 ID，API 200 但落库跨租引用）。

## QA-0338a — 密码找回邮件服务生产装配遗漏，生产恒返 503（P1，商业交付 / 账号自助）

- **影响范围**：全新部署后「忘记密码」对任意已注册邮箱恒返 `503/5003`，用户无法自助找回密码，只能求助管理员。前端 `/forgot-password`、`/reset-password` 与登录入口完整，产品承诺可达。
- **复现步骤**：① 全新部署（不注入任何 mock）；② 登录页点「忘记密码」提交已注册邮箱；③ 修复前恒 503「密码重置功能未启用：邮件服务未配置」。
- **根因**：`NewApplication`（`internal/bootstrap/app.go:1297`）构造 `authService` 后从未调用 `SetEmailService`，全仓亦无生产代码调用 `NewEmailService`；`s.emailService==nil` 走 fail-closed 分支。服务级/路由级测试自注入 mock 而全绿，属「测试注入 ≠ 生产装配」盲区（同 `SetSSOService`/`SetMatrixService`）。
- **涉及代码**：`internal/bootstrap/app.go`（NewApplication）、新增 `internal/bootstrap/auth_email_wiring.go`（字段映射）。
- **修复**：按 `cfg.SMTP.Enabled` 开关注入生产邮件服务；`passwordResetEmailConfig` 完成 SMTPConfig→EmailConfig 全字段映射；默认 `enabled=false` 行为不变。零 schema/迁移/路由/权限码/API/前端。
- **回归**：`internal/bootstrap/auth_email_wiring_test.go` 2 例（装配链 + 字段映射），红前置精确红、两路反向中和精确红后 `cmp` 逐字恢复、哨兵=0。
- **验收证据**：`go test ./internal/bootstrap/ ./handlers/auth/` EXIT=0；`go build ./...` EXIT=0；PR 待人工审批合并。浏览器 E2E NOT_RUN（分支未部署、prod 旧镜像，不伪造）。

## QA-0338b — 资产/许可证关联对象缺少租户校验（P1，跨租户引用写入 + 200 假成功）

- **严重程度**：P1（P0-04 租户数据边界 + 「API 成功但数据库状态不正确」；影响场景 B/C 设备↔CMDB↔许可证一致性）。
- **影响范围**：`POST /api/v1/assets`、`PUT /api/v1/assets/:id`、`PUT /api/v1/assets/:id/status`、`PUT /api/v1/assets/:id/assign`（`asset:{write,delete}`）；`POST /api/v1/licenses`、`PUT /api/v1/licenses/:id`（`license:{write}`）。`Asset.ci_id/assigned_to/parent_asset_id` 与 `AssetLicense.asset_id` 均为普通整数字段，写前无租户谓词。
- **复现步骤**：① 建租户 A/B，各自有用户、资产与 CI；② 租户 A 管理员 `POST /assets {"assetNumber":"X","name":"X","ciId":<B的CI>}` → 修复前 200，库里 A 资产 `ci_id` 指向 B 的 CI；③ 同法夹带 `assignedTo=<B用户>`、`parentAssetId=<B资产>`、`assetId=<B资产>` 均 200；④ `PUT /assets/:id/assign` 指派他租用户同样 200。
- **根因**：服务层只校验「目标行属于本租」，请求体携带的关联对象 ID 直接进 `SetNillableCiID/SetNillableAssignedTo/SetNillableParentAssetID/SetNillableAssetID`；handler 用 `FailWithErr` 即使有领域错误也会吞掉文案。
- **涉及代码**：`itsm-backend/handlers/asset/service.go`、`license_service.go`、`handler.go`。零 schema/迁移/路由/权限码/API 契约/前端变更；未改 C.6.4 计数（无 `internal/services` 新增文件）。
- **修复**：新增 `validateTenantOwnedReferences` / `validateAssetReference`，所有关联 ID 写入前在请求租户内按实体 ID + `TenantIDEQ` 查存在性，非正整数或跨租/不存在即 400 + 可操作文案，零写入；五个 handler 错误分支改 `RespondError` 透出领域文案，未分类错误仍回落 generic。
- **回归用例**：并入既有 `handlers/asset/cross_tenant_http_test.go`：`TestAssetPayloadReferenceTenantScope`（5 子例：建单三种他租引用、更新/指派拒绝且零副作用、同租引用正控制）与 `TestLicenseAssetReferenceTenantScope`（3 子例：创建拒绝、更新拒绝且原值不变、同租正控制）。
- **验收证据**：修复前 6 个负向子例精确红（全为 200 + 跨租 ID 已落库），正控制绿；反向注入移除四个租户谓词（`MATCH_COUNT=1`，可编译）6 个负向子例再红、正控制仍绿；`cp`+`cmp` 逐字恢复后整包 `go test ./handlers/asset -count=1` EXIT=0（1.416s）。详见 `test-coverage-matrix.md` §16 与 `release-gates.md` r97 增补。
> r94 更新：本轮基于 `origin/main@f8442819c`，新增 QA-0336（规则自动分派把工单派给跨租户/已停用用户）。

## QA-0339 — 密码重置邮件链接 baseURL 硬编码 localhost（P1，已修，V4.0 r98）

- **影响范围**：即便 QA-0338 完成装配，重置邮件里的链接仍是 `http://localhost:3000/reset-password?token=...`（`handlers/auth/service.go:33` `SetBaseURL` 全仓无生产调用点、`baseURL` 在 `NewService` 硬编码），生产用户点开指向本机，仍无法完成重置。
- **根因**：缺少生产 URL 配置项与注入；config/config.go 无 PublicBaseURL/FrontendURL 字段，compose/k8s 仅有前端 `NEXT_PUBLIC_*`（构建期 bake），无后端可用的对外域名来源。
- **修复（r98）**：配置先行——`config` 新增 `PublicBaseURL` + `PUBLIC_BASE_URL` env 覆盖 + 尾部斜杠归一 + 空值回落；各 compose/.env 配好对外地址（prod=`https://itsm.cloudmesh.top`，SaaS 从 `SAAS_DOMAIN` 派生，默认 dev=localhost）。代码侧 `NewApplication` 无条件注入 `SetBaseURL(cfg.PublicBaseURL)`。附带补齐 compose 缺失的 `SMTP_ENABLED` 与 `SMTP_FROM_EMAIL`（否则 r97 注入分支不触发 / From 空致 503）。- **验收**：配置守卫 2 例 + 装配守卫 1 例 + 行为守卫 1 例全绿，反向验证两路精确红、cmp 恢复、哨兵 0。浏览器 E2E NOT_RUN（未部署）。

> r92 更新：本轮基于 `origin/main@ae55ad674`（CI 27 success / 1 skipped），新增 QA-0334（通知偏好批量保存吞错、HTTP 200 假成功 / 半提交，P1）。

## QA-0340a — 事件通用更新绕过解决/关闭/重开专用动作（P1，API 200 但 SLA/BPMN/审计副作用失联）

- **影响范围**：`PUT /api/v1/incidents/:id` 与 `PUT /api/v1/incidents/:id/status`（共用 `handlers/incident/handler.go::Update` → `handlers/incident/service.go::updateIncident`）。该入口把 `status` 随表单一起写库，是事件生命周期动作的第二条可达入口：
  - `→ resolved`：无「解决方案」必填校验，不写 `RecordResolutionInTx`（SLA 停留 `active`，解决后的事件仍被逾期扫描计入分母），不写 `resolution` 审计事件，不推进 BPMN 待办（`advanceIncidentWorkflow`）；
  - `→ closed`：无「关闭说明」必填校验，不写 `closure` 事件、不推进 BPMN；
  - `resolved/closed → in_progress`：绕过专用重开动作，`ReopenInTx` 不回写，`sla_states` 停留 `met/breached` 且 `resolved_at` 非空 → 重开后的超期事件永久退出逾期扫描（与 QA-0311/QA-0318 同构）；
  - 附带数据污染：编辑已解决事件时表单原样回传 `status=resolved`，旧逻辑无条件 `ResolvedAt = now`，把首次解决时间重写为当前时间，MTTR 与 SLA 报表失真。
  生产服务 `internal/services/incident_service.go::UpdateIncident` 早有「解决/关闭必须走专用动作」守卫，但 HTTP 路径走的是 `handlers/incident` 自有的 `updateIncident`（直接 `repo.Update`），守卫被整条绕过。
- **复现步骤**：① 造 `status=in_progress` 事件并绑定 `sla_states.status=active`；② `PUT /api/v1/incidents/:id` body `{"status":"resolved"}` → 修复前 200，事件变 `resolved`、`resolved_at` 写入，但无 `resolution` 事件、`sla_states` 仍 `active`；③ `{"status":"closed"}` 同理；④ 对 `resolved` 事件（`sla_states.status=met` + `resolved_at` 非空）发 `{"status":"in_progress"}` → 200 且 SLA 仍 `met`；⑤ 对 `resolved` 事件发 `{"status":"resolved","title":"改标题"}` → 200 且 `resolved_at` 被刷新为当前时间。
- **根因**：同一业务动作存在多条写入口，HTTP 通用更新入口自带 `status` 字段却未接入生命周期领域用例的约束；守卫只落在其中一条路径上。与 QA-0336（工单 `PUT /tickets/:id` 失联 SLA/BPMN）同构——**收敛点必须覆盖所有能写该状态的入口**。
- **涉及代码**：`itsm-backend/handlers/incident/service.go`（`updateIncident` + 新增 `rejectLifecycleStatusViaUpdate`，移除无条件 `ResolvedAt`/`ClosedAt` 写入）；`itsm-backend/internal/services/incident_service.go`（`UpdateIncident` 补「重开必须走专用动作」、同状态视为普通更新、不再原地改写状态时间戳）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：通用入口在写入前拒绝三类转换并返回 `409/4090` 可操作文案（「解决事件请使用『解决事件』操作并填写解决方案…」「关闭事件请使用『关闭事件』操作…」「已解决或已关闭的事件请使用『重新打开』操作…」），请求零写入、不推进 version、不写审计事件；状态未变化（编辑表单回传当前状态）视为普通字段更新，不触发状态机也不改写时间戳。专用动作 `/resolve`、`/close`、`/reopen` 仍是唯一生命周期执行者（必填凭据 + SLA 回写 + BPMN 推进 + 专用事件）。
- **回归用例**：`handlers/incident/update_contract_test.go::TestUpdateGenericEntryCannotBypassIncidentLifecycle`（5 子例：resolve 409 零写入且 SLA 不变、close 409 零写入、reopen 409 且 SLA 不变、同状态编辑保留 `resolved_at`、专用 `/resolve` 正控制回写 SLA）；`internal/services/incident_service_test.go` 补 2 子例（生产服务重开拒绝、同状态不重写解决时间）。
- **验收证据**：修复前 4 例精确红（200 + 状态被改写 / `resolved_at` 被刷新）+ 正控制绿；反向注入 4 路（中和 HTTP 守卫 / 恢复 HTTP 时间戳写入 / 中和生产重开守卫 / 去掉生产同状态跳过）各自精确红在对应断言，`cp`+`cmp` 逐字恢复；`handlers/incident` 整包 6.6s、`internal/services` 整包 116.1s 全绿；vet / pinned gofumpt v0.7.0 / `go build ./...` / docs-gate --strict 全过。

## QA-0340b — 自动化规则「智能分配 / 发送通知」生产装配遗漏（P1，规则静默失效）

- **影响范围**：工单自动化交付（场景 A 服务台）。前端 `admin/tickets/automation-rules/page.tsx` 把 `auto_assign`（智能分配）、`send_notification`（发送通知）作为可选动作暴露给运营，后端 `TicketAutomationRuleService.executeActions` 对应分支有完整实现，但都包在 `if s.assignmentService != nil` / `if s.notificationService != nil` 内。组合根 `NewApplication` 构造自动化规则服务后从未注入这两个依赖，全仓无生产调用点 → 生产上两字段恒 nil：规则保存成功、页面显示已启用，却既不分配也不通知、无任何日志。
- **复现步骤**：① `grep -rn '\.SetAssignmentService(\|\.SetNotificationService(' itsm-backend --include=*.go | grep -v _test` → 零命中；② 读 `executeActions` 两分支确认 nil 检查包裹；③ 生产创建一条含 `auto_assign`/`send_notification` 的规则并触发 → 无分配、无通知、无错误。
- **根因**：组合根装配遗漏，与 r97 `SetEmailService` / SSO `SetSSOService` 同属「测试注入 ≠ 生产装配」盲区——服务级测试自注入 mock 全绿掩盖生产缺口。
- **涉及代码**：`itsm-backend/internal/bootstrap/app.go`（`NewApplication`）。零 schema/迁移/路由/权限码/API/前端变更。
- **修复**：在 `NewApplication` 复用已构造的 `ticketAssignmentService`（415 行）与 `ticketNotificationService`（411 行）注入 `ticketAutomationRuleService`（567 行构造），保留 nil 降级语义。
- **回归用例**：`itsm-backend/internal/bootstrap/automation_rule_assembly_test.go::TestAutomationRuleServicesAreInjectedInNewApplication`（复用 `functionSource` 范式锁定两条注入链）。
- **验收证据**：红前置源码谓词两注入均 MISSING（精确红）；两路反向中和各自精确红且另一谓词仍绿（判别力独立），`cp`+`cmp` 逐字恢复、哨兵=0；绿后置两注入均 FOUND、变量声明早于使用、作用域正确。详见 `docs/audit/product-audit.md` §17。

## QA-0341a — 事件优先级矩阵服务未装配（P1，待产品确认是否启用）

- **影响范围**：`internal/services/incident_service.go:288-289/717-730` 用 `priorityMatrixService.CalculatePriority(tenantID, impact, urgency)` 由影响度×紧急度算优先级，但 `NewPriorityMatrixService` 全仓无生产调用点、`SetPriorityMatrixService` 无生产调用 → 生产上 `priorityMatrixService==nil`，优先级恒回落默认 `medium`（有显式 priority 时不受影响）。
- **根因**：与 QA-0340 同族的组合根装配遗漏；但该服务还缺租户矩阵配置来源（`GetMatrix`/`SetMatrix` 走 system_configs），是否启用需产品拍板。
- **处置**：本轮仅登记不修——启用的话需同时注入服务 + 补全租户矩阵配置 + 回归优先级计算，单独立切片；若产品确认事件优先级恒由显式 priority 指定则关闭为「设计取舍」。
- **验收证据**：待回填（本轮静态审计登记）。

## QA-0341b — 通用工单创建即被自动派给管理员，服务台接单 409 卡单（P0，P0-01 服务台闭环阻断）

- **影响范围**：P0-01「员工创建工单 → 服务台接单 → 指派工程师 → 工程师处理 → 用户确认 → 关闭」。全新安装后员工在 `/tickets/create` 提交通用工单（不选工单类型），`POST /api/v1/tickets` 返回 `assigneeId=1`（系统管理员）；服务台坐席打开详情点「接单」→ `POST /api/v1/tickets/workflow/accept` 返回 `409/4090 工单已分配给其他处理人，请刷新后查看最新分配`，工单状态停在 `new`、BPMN 停在「任务分配」，闭环第一步即中断。浏览器 E2E 实测复现（工单 #2，`assigneeId=1`）。
- **复现步骤**：① 全新一次性栈，租户内存在管理员（最小 ID）、end_user、agent；② 员工浏览器登录 → `/tickets/create` 提交工单；③ 读回工单 `assigneeId=1`、`assigneeName=系统管理员`；④ 服务台坐席浏览器打开工单点「接单」→ 409，状态仍 `new`。
- **根因**：① `TicketService.CreateTicket`（`internal/services/ticket_service.go`）在 `configuredType == nil` 时也调用 `assignmentSmartService.AutoAssign`，绕过「未分配进入服务台待领取队列」与 `tier1-support` 组默认处理人语义；② `TicketAssignmentService.getAvailableUsers`（`internal/services/ticket_assignment_service.go`）查询租户内**全部**活跃用户（无角色过滤），评分并列时按主键先命中管理员（id=1）；③ `AcceptTicket` 的「已分配给其他处理人」冲突校验本身正确，是上游错误分配把合法接单人挡在门外。
- **涉及代码**：`itsm-backend/internal/services/ticket_service.go`（创建时自动分配触发条件）、`itsm-backend/internal/services/ticket_assignment_service.go`（自动分配候选池角色过滤）。零 schema/迁移/路由/权限码/API 契约/前端变更。
- **修复**：① 自动分配仅在 `configuredType != nil && configuredType.AutoAssignEnabled` 时触发（绑定规则优先，否则智能分配）；通用工单保持未分配进入待领取队列；② `getAvailableUsers` 在 `AutoAssign=true` 时候选池限定 `agent`/`technician`（`domain/role` 单一词表），推荐列表口径不变。
- **回归用例**：`internal/services/ticket_service_test.go`（并入既有文件）3 例——`TestCreateTicketWithoutTypeLeavesUnassignedForServiceDeskQueue`（未配置类型工单 `assignee_id=0`）、`TestAutoAssignCandidatePoolExcludesNonHandlingRoles`（类型开启自动分配时只派给 agent/technician）、`TestServiceDeskCanAcceptUntypedTicketCreatedByEmployee`（员工建单 → 坐席接单成功、状态 `in_progress`、处理人=坐席）。
- **验收证据**：修复前 3 例精确红（`assignee_id=1` 管理员 / 派给管理员 / 接单 409）；两路反向注入（恢复 `configuredType == nil` 触发条件、移除角色过滤）各精确红；`cp`+`cmp` 逐字恢复后 3 例全绿；`go test ./internal/services ./handlers/ticket ./handlers/assignment_smart ./handlers/ticket_workflow ./router` 全绿（EXIT=0）；`go build ./...` EXIT=0；`go vet ./internal/services` EXIT=0；pinned gofumpt v0.7.0 零输出。浏览器 E2E 场景 A 修复后复跑结果以 r98 证据包为准，未跑通前不标记 Passed。

## QA-0342a — main 分支 Ent 生成代码漂移导致 backend-ci 持续红线（P0，交付阻塞）

- **影响范围**：`origin/main@65e79e77d` 的 `backend-ci` run `49727793350` 中 Ent generated code drift job 真红（`make entgen-check` 报 4 文件 differ、exit 2）。main 红线被所有新 PR 继承；任何触碰 `Makefile` / ent schema / 生成器的 PR 都撞红。
- **复现步骤**：干净树 `bash itsm-backend/scripts/entgen.sh --check` → `M servicerequest.go` / `servicerequest/where.go` / `servicerequest_create.go` / `servicerequest_update.go`，`4 file(s) differ`。
- **根因**：r15（`0606faf54`）改服务申请幂等键 schema 后，4 个生成物被手工 gofumpt 成「本地包 import 单独分组」，与 pinned 生成器（ent v0.14.6）原始输出不一致。两种分组都满足 `gofumpt -l .`（Lint 一直绿）故长期潜伏；`backend-ci.yml` 的 entgen job 由 change-detection 门控（`ENTGEN_PATHS` 含 `Makefile`），PR #315 改了 Makefile → 门控转 true → main 上首次真正跑 `entgen-check` → 漂移显形。
- **涉及代码**：4 个生成文件（纯 import 分组），零 schema/迁移/路由/权限码/API/前端/语义变更。
- **修复**：`scripts/entgen.sh --apply` 同步 4 文件为生成器原始输出；回退 go.sum 的本地 Go 版本 side effect。未改生成器、未放宽门禁。
- **验收证据**：红前置 `--check` 4 文件 differ/exit 1（与 CI 逐字一致）；修复后 `--check` 0 文件 differ/exit 0；`gofumpt -l .` 全后端 0 文件；`git diff --check` 干净；build/vet 见审计报告 §19.4。浏览器 E2E / PG NOT_RUN（纯分组变更无运行时行为变化）。详见 `docs/audit/product-audit.md` §19。

## QA-0342b — 变更单受指人跨租户 / 停用写入（P1，API 200 但 DB 状态错误 + 跨租户身份泄漏）

- **影响范围**：`POST /api/v1/changes/:id/assign`（路由 `router/change_routes.go:21`，权限 `change:write`）与共用写漏斗 `Service.UpdateChange`（`handlers/change/service.go`）。`change.assignee_id` 是 `field.Int(...).Optional()` 的裸整数、无 user FK edge。变更域此前对受指人没有任何同租户 / 在职校验——而 ticket / incident / problem 三域都有 `ValidateAssignee`（`internal/services/ticket_service.go:1385`、`incident_service.go:197`、`handlers/problem/service.go:393`）。
- **复现步骤**：① 租户 A 的 super_admin 建一条 draft 变更；② `POST /changes/{id}/assign {"assigneeId": <租户B在职用户ID>}`（或本租户已停用用户 ID）；③ 修复前返回 200，响应 `assigneeId` 为该越界 ID；④ 查库 `changes.assignee_id=<越界 ID>`——变更单含风险快照 / 实施与回滚方案被静默指向他租员工或停用账号，详情/列表的 `assigneeName` 因 `hydrateUsers` 租户过滤而为空（跨租时），处理人永远看不到该变更（停用时），闭环断裂。
- **根因**：`AssignChange` handler 把请求体 `AssigneeID` 原样塞进 `existing` 后调 `UpdateChange`，后者只校验写权限（`datascope.CanWriteResource`，super_admin 恒真）与受影响 CI 归属，唯独漏掉受指人归属 / 在职校验；裸整数字段 + 无 FK 让越界 ID 直接落库。
- **涉及代码**：`itsm-backend/handlers/change/service.go`（新增 `validateAssignee`（requested/stored/tenantID）并在 `UpdateChange` 写入前调用，新增 `ent/user` import）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：受指人实际变化（新指派或改派，与 stored 不同）时才校验：`id>0` + `User.Query().Where(ID, TenantIDEQ, ActiveEQ(true)).Exist()`，缺失返回可操作 400/4000 文案并点名 ID；查询失败 fail-closed（409 + 稍后重试）；受指人未变化（历史脏数据 / 后来停用的老受理人）跳过，不阻断无关字段编辑；`entClient==nil` 属 legacy/单测装配跳过（生产组合根恒注入）。
- **回归用例**：`handlers/change/assignee_tenant_guard_test.go` 4 例——① 跨租户受指人拒绝且零写入；② 本租户停用受指人拒绝且零写入；③ 本租在职受指人照常指派（正控制）；④ 受指人未变化时停用不阻断普通字段编辑（边界）。真实 ent + SQLite 内存库，复用同包 `newTestService` 夹具。
- **验收证据**：修复前 2 负例精确红（`An error is expected but got nil`）、2 正控制绿；反向注入关闭守卫（`s.entClient == nil || true`，`MATCH_COUNT=1` 可编译）后 2 负例再精确红、正控制仍绿；`cp`+`cmp` 逐字恢复（SHA256 一致）、哨兵零命中。修复后 `go test ./handlers/change/ -count=1` 整包 5.562s EXIT=0（含存量全绿）；build/vet/pinned gofumpt v0.7.0/docs-gate --strict 见质量报告。

## QA-0345 — 工单分类所属部门跨租户引用（P1，API 200 但 DB 落了他租引用 + 裸 FK 错误 500）

- **影响范围**：`POST /api/v1/ticket-categories` 与 `PUT /api/v1/ticket-categories/:id`（权限 `ticket_category:create/update`）把请求体的 `departmentId` 原样写入 `ticket_category.department_id`（`ent/schema/ticketcategory.go` 中是对 Department 的真实 FK edge）。同一 service 里 `parentId` 按 `ID + TenantID` 校验、`workflowDefinitionKey` 经 `validateWorkflowKey` 校验租户，唯独 `departmentId` 零校验。数据库外键只保证部门行存在、不保证属于当前租户，故租户 A 可把分类挂到租户 B 的部门：API 200 + 库里留下跨租引用，部门维度的数据归属错乱（需求 P0-04 租户隔离 + 缺陷模式#2「API 成功但数据库状态不正确」）。传不存在的部门 ID 则暴露裸 FK 错误 → 500「操作失败」（需求 9 错误信息不可操作）。
- **复现步骤**：① 在租户 2 建部门 `FOREIGN-DEPT`；② 以租户 1 认证 `POST /ticket-categories` body `{"name":"网络故障","code":"net-fault","departmentId":<租户2部门ID>}` → 修复前 200，库里分类 `department_id` 指向租户 2 部门；③ `PUT /:id` body `{"departmentId":<租户2部门ID>}` → 200 且覆盖既有合法引用；④ 传 `departmentId=999999` → 500 + `FOREIGN KEY constraint failed`。
- **根因**：与 QA-0342（变更单受指人）/ QA-0338（资产关联对象）同构——请求体可控的外键引用只靠数据库「存在性」约束，缺应用层「租户归属」校验。跨租户但真实存在的部门能通过 FK，造成跨租引用。
- **涉及代码**：仅 `itsm-backend/handlers/ticket_category/service.go`（新增 `validateDepartment`，create/update 两处写入前调用）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：`validateDepartment(ctx, tenantID, departmentID)` 按 `department.ID + TenantID + DeletedAtIsNil()` 在请求租户内查存在性：缺失 / 跨租 / 已软删一律返回 `common.NewValidationError("所属部门不存在或不属于当前租户")` → handler `RespondError` 映射 400/4000 + 可操作文案，整笔不写入；查询失败 fail-closed；`departmentId=0`（清空）不参与校验。create 与 update 两条路径同口径。
- **回归用例**：`handlers/ticket_category/handler_test.go` 4 例——跨租创建拒绝且计数 0、跨租更新拒绝且不改写既有合法引用、不存在部门拒绝（原 500）、本租部门创建/更新放行。
- **验收证据**：修复前 3 精确红（200/200/500）+ 正控制绿；创建与更新两路反向注入各 `MATCH_COUNT=1` 可编译再精确红，`cp`+`cmp` 逐字恢复、哨兵零命中；整包 `go test ./handlers/ticket_category/` EXIT=0（1.433s）；pinned gofumpt v0.7.0 零命中；`go vet` / `go build -p1 -ldflags=-s -w ./...` EXIT=0（独占 GOCACHE，规避并行会话共享缓存损坏）。Playwright E2E / PG 集成 NOT_RUN（分支未部署、无 PG DSN，不伪造）。详见质量报告 `output/v4-round103-commercial-quality-report.md`。

## QA-0346 — 评分统计姓名富化缺少租户边界（P1，读面跨租户身份泄漏）

- **严重程度**：P1（P0-04 租户数据边界 / 需求 3 权限与数据一致；不篡改数值，只外泄身份标签）。
- **影响范围**：`GET /api/v1/tickets/rating-stats`（`ticket:read`）。`handlers/ticket_rating/service.go::GetRatingStats` 对本租已评分工单按 `assignee_id`/`category_id` 聚合后，用 `s.client.User.Get(ctx, assigneeID)` 与 `s.client.TicketCategory.Get(ctx, categoryID)` 取姓名——两个都是仅主键、无租户谓词的全局查询。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「Stranger B」与分类「Stranger Cat B」；③ 在 A 下建已评分工单（`rating>0`、`tenant_id=A`），其 `assignee_id`/`category_id` 指向 B 的两个 ID（历史跨租写入遗留、主键复用或脏数据均可产生，两字段均为无 FK edge 的普通整数）；④ 以 A 租户用户 `GET /rating-stats` → 修复前 `byAssignee[*].assigneeName` 显示 `Stranger B`、`byCategory[*].categoryName` 显示 `Stranger Cat B`，API 200。
- **根因**：工单行查询本身带 `ticket.TenantID(req.TenantID)`，但富化阶段回到「按全局主键 Get」的旧习惯，与主查询的租户作用域脱节；同一类读面身份泄漏已在 QA-0330/0337/0342 被逐个修复，评分统计是尚未覆盖的一处。
- **涉及代码**：仅 `itsm-backend/handlers/ticket_rating/service.go`（两处姓名富化改为租户内 `Query().Where(ID, TenantIDEQ).Only`）+ `rating_http_contract_test.go`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；未改 C.6.4 计数（无 `internal/services` 新增文件）。
- **修复**：处理人与分类姓名都限定在 `req.TenantID` 内查询；查不到（他租 / 已删 / 不可见）留空并 `Warnw`，与既有「引用对象不可见则姓名留空」降级口径一致；非 NotFound 查询错误仅告警不影响报表，不放大任何他租信息。
- **回归用例**：并入既有 `rating_http_contract_test.go` 的 `TestRatingStatsNoCrossTenantNameLeak`——他租处理人/分类引用各一例（断言姓名为空）+ 本租正控制各一例（断言姓名正常解析），避免「一律置空」的假修复。
- **验收证据**：修复前精确红（`Should be empty, but was LEAK-Stranger-Assignee-B`，API 200）；反向注入①两处租户谓词全移除 → 精确红在处理人断言；反向注入②仅移除分类租户谓词 → 精确红在分类断言（两路判别力独立）；`cp` + `cmp` 逐字恢复（`BYTE_IDENTICAL`，SHA256 `06a34d3a...`，哨兵计数 0）后整包 `go test ./handlers/ticket_rating -count=1` EXIT=0（0.630s）、`./router` EXIT=0（12.359s）；`go build -p 1 -ldflags='-s -w' ./...` / vet / pinned gofumpt v0.7.0 / docs-gate --strict 8/8 / gate-at-head 判定行一致 0 FAIL 全 PASS。

## QA-0347 — 发版流程不完整导致 main 双红、阻塞所有在途 PR（P0，交付阻塞）

- **影响范围**：`origin/main@321ac0f1f`（PR #321 发布 v1.6.74 之后）。两条真红同时挂在 main：`backend-ci / Test`（run `49955651133`）与 `docs / Version Truth`（run `49955651128`）。其中「Test」是 main 分支保护的 required check（`required_status_checks.contexts = [Lint, Build, Test, Frontend]`）→ **所有在途 PR 全部被阻塞**（实测 PR #320 / #322 的 CI 均撞这条）。
- **复现步骤**：① `gh api repos/heidsoft/itsm/actions/runs/49955651133/jobs` → `Test` conclusion=failure，日志中 `--- FAIL: TestAcceptanceVersionIsNotBehindLatestRelease`，消息逐字为「能力矩阵验收基线 2026.12.08 早于最新发布 2026-12-17（1.6.74）：发版时必须复核矩阵并同批更新」；② 同 run 集合中 `gh api .../runs/49955651128/jobs` → `Version Truth` conclusion=failure，10 个表面逐条 FAIL，canonical 为 `v1.6.73`；③ 本地隔离树复现：`node scripts/check-version-consistency.js --canonical="v1.6.73" --strict` → 逐字同一批 FAIL、exit 1；`go test ./handlers/capability/ -run TestAcceptanceVersion -count=1` → 精确红在同一断言。
- **根因（两层，同一源头）**：v1.6.74 的发版 PR 只做完了「对齐 10 个版本表面」这一件事——① 没复核能力矩阵（`acceptanceVersion` 停在 `2026.12.08`，而发布日是 `2026-12-17`）；② 没打 `v1.6.74` tag（canonical 取自 `git describe --tags`，tag 不存在 → canonical 停在 `v1.6.73` → 10 个表面全部被判漂移）。守卫本身**按设计工作**（它就是要拦下发版未复核），问题在于「发版必复核矩阵 + 必打 tag」这件事此前只存在于流程文档与人的记忆里，没有任何机器在发版提交上检查过。同一坑已在 v1.6.60 / v1.6.61 / v1.6.72 / v1.6.73 / v1.6.74 上复发**五次**。
- **涉及代码**：`itsm-backend/handlers/capability/handler.go`（基线常量）、`docs/product/itsm-commercial-capability-contract.md`、`docs/product/current-state.md`、`scripts/check-release-completeness.js`（新增）、`scripts/__tests__/release-completeness.test.js`（新增）、`scripts/check-version-consistency.js`（导出 + 假绿修复）、`scripts/__tests__/version-consistency.test.js`（新增 2 例回归）、`scripts/prepare-release.sh`、`/.github/workflows/docs.yml`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：① 复核能力矩阵后基线推进到 `2026.12.17`（三处同改；机械取证：registry 成熟度零变化、README/README.en 成熟度表 15 行逐行比对零等级变化、商业契约仅基线日期一行变化；v1.6.74 内容为域内加固与契约新增，不构成成熟度晋升）——**未改动任何成熟度等级、未放宽任何断言**；② 新增发版完备性守卫：①版本表面对齐 ②能力矩阵基线不早于发布日且与商业契约同源 ③tag 已存在，三者缺一即 fail-closed；接入 `prepare-release.sh`（打 tag 之前拦截）与 `docs.yml` Version Truth job；③ 修掉 `check-version-consistency.js` 的一处假绿路径（导出分支吞掉 `main()` → 静默 exit 0）。
- **验收证据**：能力矩阵整包 `go test ./handlers/capability/ -count=1` 全绿；脚本守卫测试 152/152 全绿；完备性守卫 7 例（版本推导 / 能力基线早于发布日 / 商业契约不同源 / 版本表面对齐 / --version 指向非最新条目 / CHANGELOG 缺失 fail-closed / 无带日期发布条目 fail-closed）；三路反向中和各自精确红、互不干扰，`cp`+`cmp` 逐字恢复；假绿路径反向注入后 5 例精确红（DIRECT_EXIT=0 而表面 1.6.74 ≠ canonical 1.6.73），恢复后 7/7 绿。详见 `docs/audit/product-audit.md` §22。
- **CI 实证（PR #323）**：首轮 `backend-ci/Lint` FAIL——红在 `scripts/static-gates/check-shell-var-boundary.sh`：`scripts/prepare-release.sh:159: $COMPLETENESS_CHECKER` 的中文逗号被 bash 当作变量名的一部分，`set -u` 下抛 unbound variable 掩盖真实失败（本轮引入）；改 `${COMPLETENESS_CHECKER}` 定界后第二轮 `Lint` SUCCESS、`Test` SUCCESS（核心修复在 CI 上确认生效）、`Build`/`Frontend`/`Fresh install`/`GA Gate` 全绿。首轮 `Version Truth` 的 job 日志里 `##[group]Run` 只有四步——**新接的完备性守卫与两个守卫测试根本没跑**：根因是 `check-version-consistency.js --strict` 在 tag 未创建时 exit 1，GitHub Actions 立即中止 job，其后步骤未执行；修法=把会失败的检查移到 job 最后（既有的红不因调序消失，只是不再掩盖其它检查）。

- **未闭合（需人工审批）**：`v1.6.74` tag 仍未创建 → `docs / Version Truth` 在打 tag 前必然仍红。打 tag 属发布动作，按协议不擅自执行；执行后需复核 main 上该 job 转绿。

### QA-0347 复核（V5.2 r125，2026-12-19，基准 `origin/main=8f6f90c11`）
- **状态变更（纠正旧记载）**：旧 §22 / 本条记载「`v1.6.74` tag 仍未创建 → Version Truth 必然红」已过时。远端实证 `refs/tags/v1.6.74`（annotated `371e38efc`，指向 `0def79cfc9df7e9e3fea927818dc1c981a8bd68b`）**已存在**；PR #324 head 的 `Version Truth` check 实测 `pass`。QA-0347 的「tag 缺失」子问题已闭合。
- **剩余未闭合**：main 两条 required check 红（backend-ci/Lint 两文件 gofumpt + api-contract-check/Swagger 旧路径）仍未消除，修复在 PR #324（20 项 CI 全绿、`MERGEABLE`、BLOCKED 仅因禁自批）。main run `50040502265`/`50040502419` 截至本轮仍 failure。审批顺序：先 #324 → 其余 rebase 重跑。本轮无人审批授权，未合并。详见 `docs/audit/product-audit.md` §31。

### QA-0358 二次复现（V6.2 r128，2026-12-19，基准 `origin/main=8f6f90c11`）
- **新证据**：在 `itsm-accept-*` 栈做场景三验收时，`POST /api/v1/cmdb/cis` 用重复 `serialNumber` 创建工业设备 CI，返回 **HTTP 500 / code=5001「创建配置项失败」**，后端日志逐字为 `pq: duplicate key value violates unique constraint "configurationitem_tenant_id_serial_number" (23505)`。改唯一序列号后 200。
- **结论**：QA-0358（唯一约束冲突应返回 409 而非 500）在 CMDB 配置项创建路径二次复现，**已由 r120 worktree（`fix/v5-r120-unique-constraint-409`，PR 在途）认领**，非本轮新缺陷。请合并时确认其覆盖面包含 `configuration_items` 的 `tenant_id+serial_number` 唯一约束，而不仅是工单路径。
- **溯源**：证据见 `output/acceptance-v62/` 与 `docs/audit/product-audit.md` §33.3。

## QA-0349 — main required check 双红（Swagger 契约漂移 + gofumpt 格式）阻塞全部在途 PR（P0，交付阻塞）

- **影响范围**：`origin/main@8f6f90c11`（及前一次 `aa2ba732f8`）。两条 required check 持续失败：`backend-ci / Lint`（run `50040502265`）与 `api-contract-check / Swagger Docs Freshness`（run `50040502419`）。`Lint` 是 main 分支保护必需检查 → **所有在途 PR 无法合入**（开工时 #320/#322 均 CONFLICTING）。这是当前商业交付最大阻塞项，但非业务功能缺陷（生成物/格式同步缺口）。
- **复现步骤**：① `gh api repos/heidsoft/itsm/actions/runs/50040502265/jobs` → `Lint` failure，日志 `Run 'gofumpt -w .' to fix formatting`，diff 命中两文件；② `gh api .../runs/50040502419/jobs` → `Swagger Docs Freshness` failure，`itsm-backend/docs is stale`，重生成 diff 显示旧→新路径；③ 本地隔离树 `gofumpt -l` 两文件精确列出；④ 本地 `swag init` 重生成后 `git diff` 逐字显示 `/api/v1/analytics/export` → `/api/v1/tickets/analytics/export`。
- **根因（两份守卫都按设计工作，缺口在合入前未同步）**：① `f03819414`（fix reports）把导出端点注解/路由改为 `/api/v1/tickets/analytics/export`（源码三处权威一致：`handlers/analytics/handler.go:38` / `router/ticket_routes.go:304` / `export_format_contract_test.go`），但 `docs/{swagger.json,swagger.yaml,docs.go}` 停在旧路径 → Freshness job 重生成后 diff 检出漂移；② `6d6eb37e6` 与 `b92a46279` 合入的两个文件未过 gofumpt（import 分组错误 / 方法间缺空行）→ Lint 检出。
- **涉及代码**：`itsm-backend/docs/{docs.go,swagger.json,swagger.yaml}`（纯路径同步）、`handlers/ai/conversation_tenant_guard_test.go` 与 `internal/services/report_export_service.go`（纯格式）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端 / 业务逻辑变更。
- **修复**：按 CI 同源命令重生成 swagger 三件套（go.mod pin 版本 `swag init`）+ gofumpt v0.7.0 格式化两文件。
- **验收证据**：红前置两处精确红（与 CI 逐字一致）、绿后置 `gofumpt -l` 全后端 0 文件、`git diff --check` 干净、diff 对称性审查通过（每个变化行 +N/−N 对称，仅一处路径变更）；build/vet 与 PR CI 见 `docs/audit/product-audit.md` §23.4。真实 PG / Playwright NOT_RUN（纯生成物与格式变更、零行为变化、分支未部署）。
- **未闭合**：PR #324 head CI 已全绿（2026-12-18 核实 28 pass / 2 skip，`Lint` 与 `Swagger Docs Freshness` 均转绿，run `50082962569` / `50082962649`），但仍需人工审批合并；合并后须在**最新 main 上**确认两条 job 转绿（PR head 绿 ≠ main 绿，参考 r100 教训）。当前 BLOCKED 仅因 GitHub 禁自批（required approving review=1），非检查红。根因是流程——建议下一轮评估在 PR 合并门禁前置「改 handler 注解必须带 swagger 生成物」检查（需确认与现有 Freshness job 不重复）。

## QA-0350 — 工单评论/附件读面跨租户作者身份泄漏（P1，读面越权 / P0-04）

- **严重程度**：P1（P0-04 租户数据边界；需求「API 成功但业务/数据不正确」——HTTP 200 却把他租身份显示给本租用户）。
- **影响范围**：`itsm-backend/handlers/ticket_comment/service.go` 的 `CreateTicketComment`/`ListTicketComments`/`UpdateTicketComment` 与 `itsm-backend/handlers/ticket_attachment/service.go` 的 `UploadAttachment`/`ListAttachments`/`GetAttachment`。这些路径用 `s.client.User.Get(ctx, id)` 或 `WithUser()`/`WithUploader()` 按主键反查用户，**无租户谓词**。`user_id`/`uploaded_by` 是指向 `User` 主键的真实 FK edge，FK 只保证用户存在、不保证与评论/附件同租；历史跨租写入、重装主键复用或身份上下文错配可留下指向他租用户的引用，导致租户 A 的评论/附件列表把租户 B 真实姓名、邮箱、登录名、租户号回显给他租用户。`dto.UserInfo` 明确含 `Name`/`Email`/`Username`/`TenantID`，泄漏面真实。
- **复现步骤**：① 建租户 A/B，A 下建工单；② 以裸 FK 落一条「tenant_id=A、user_id=租户 B 用户」的评论（及同型附件）；③ 以租户 A 用户 `GET /api/v1/tickets/:id/comments`（及 `/attachments`）；④ 修复前返回 200 且响应含租户 B 的 `Stranger B` / `comment-b@example.com` / `tenantId:2`（判别用例实测）；⑤ 同租作者身份仍正常显示。
- **根因**：与 QA-0346（评分统计姓名富化）同族的**读面富化越权**——主查询带 `TenantID` 谓词正确，但展示用的用户富化另走主键反查、漏带租户谓词；两个权威源不一致，主查询安全掩盖了富化泄漏。
- **涉及代码**：仅这两个 `service.go` 的 6 处用户反查（eager-load 加 `TenantID` 谓词、兜底 `Get` 改限定租户的 `Query().Where(ID, TenantID).Only`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；`UserInfo` DTO 字段不变。
- **修复**：所有展示用户反查一律带请求租户谓词；查不到（跨租/已删除）留空（`user`/`uploader` 为 `omitempty`）并告警，数值字段（`userId`/`uploadedBy` 裸 ID）口径不变，评论/附件正文与落库不受影响。避免「一律清空」式假修——同租作者身份经正控制用例保留。
- **回归用例**：并入既有 `cross_tenant_http_test.go`（不新建文件，不触发 C.6.4 产物面棘轮）各 1 例：`TestCommentListNoCrossTenantAuthorIdentity` / `TestAttachmentListNoCrossTenantUploaderIdentity`，各含跨租负向三断言 + 同租正向对照。
- **验收证据**：修复前（服务文件还原到 HEAD）两例精确红，实测响应泄漏 `Stranger B` / `comment-b@example.com` / `att-b@example.com`；修复后整包 `go test -count=1` EXIT=0（comment 0.230s / attachment 0.445s）；单路反向注入（仅摘掉 comment list `WithUser` 租户谓词，MATCH_COUNT=1）使 comment 例精确红、attachment 例仍绿（判别力独立）；`cp` + `cmp` 逐字恢复两个 service.go `BYTE_IDENTICAL`、裸 `User.Get`/`WithUser()`/`WithUploader()` 哨兵 0。详见 `test-coverage-matrix.md` 与 `release-gates.md` r109 记录。

## QA-0351 — 知识文章作者名富化未限定租户，读面跨租身份泄漏（P1，读面跨租身份泄漏）

- **严重程度**：P1（P0-04 租户数据边界 + 「API 200 但返回他租身份」；不破坏数据正确性，但把另一租户的自然人姓名暴露给本租用户）。
- **影响范围**：`itsm-backend/handlers/knowledge/repository_impl.go` 的 `userDisplayNames`，共 6 处调用点，覆盖知识域三处读面：`Get`（详情）、`List`（列表）、`ListVersions` / `GetVersion`（版本历史）。对应接口 `GET /api/v1/knowledge/articles/:id`、`GET /api/v1/knowledge/articles`、`GET /api/v1/knowledge/articles/:id/versions`。
- **复现步骤**：① 建租户 A 与租户 B，B 下有用户 `victim`（姓名如「他租机密姓名」）；② 在 A 下造一篇知识文章，`author_id` 指�� B 的 `victim`（历史脏数据：跨租导入 / 数据修复遗留；`author_id` 是无 FK edge 的裸整数字段，只保证用户存在、不保证与文章同租）；③ 以 A 的身份 `GET /api/v1/knowledge/articles/:id`；④ 修复前响应的 `authorName` 回显「他租机密姓名」；⑤ 列表与版本历史读面同样回显。
- **根因**：`userDisplayNames` 原实现是 `r.client.User.Query().Where(user.IDIn(ids...)).All(ctx)`——**只有 ID 谓词，没有租户谓词**。与 `handlers/ticket_comment`（`WithUser()` 未加租户谓词、兜底反查用裸 `User.Get`）、`handlers/ticket_attachment` 完全同构（该族已由 PR #327 / QA-0350 修复，**知识域未被覆盖**）。
- **写入路径核查（已确认无缺口）**：`dto.CreateKnowledgeArticleRequest` **不含** `authorId`，handler 由认证上下文注入 `AuthorID: userID`；`UpdateKnowledgeArticleRequest` 同样不含 `authorId`；版本表 `author_id` 取自文章的 `AuthorID`。因此**客户端无法直接写入他租作者**，残留风险仅来自历史脏数据。
- **修复**：`userDisplayNames` 增加 `tenantID` 参数并加 `user.TenantIDEQ(tenantID)`；他租作者一律视为查不到（展示名退化为空串由前端兜底），**不回退到无租户谓词的主键查询**；`tenantID<=0`（缺租户上下文）时直接返回空映射，不猜归属。5 处调用点按所在函数的租户参数传入（`Create` 用 `a.TenantID`，其余用函数参数 `tenantID`）。
- **涉及代码**：`itsm-backend/handlers/knowledge/repository_impl.go`（`userDisplayNames` 加租户谓词 + 5 处调用点传租户）、`itsm-backend/handlers/knowledge/author_tenant_scope_test.go`（新增）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **回归用例（6 例，四类断言齐备）**：
  1. **跨租负向**：`TestAuthorDisplayName_ExcludesForeignTenantAuthor`——脏数据下 `authorName` 必须为空，不得含他租用户名；
  2. **同租正向**：`TestAuthorDisplayName_KeepsSameTenantAuthor`——同租作者名必须回填为「本租作者」（防「一律清空」的假修复）；
  3. **列表读面负向 + 正控制**：`TestAuthorDisplayName_ListExcludesForeignTenantAuthor`——批量富化不得让一个他租作者污染整页，且本租作者仍须出现；
  4. **无副作用断言**：`TestAuthorDisplayName_ReadHasNoSideEffect`——读文章前后文章数与用户数不变（纯读）；
  5. **历史脏数据不被静默改写**：`TestForeignTenantAuthorRowIsNotMutated`——读面不得改写存量 `author_id`，他租用户记录本身必须完好（不做无审计的破坏性「清理」）；
  6. **版本历史读面负向**：`TestAuthorDisplayName_VersionListExcludesForeignTenantAuthor`——版本表无 `tenant_id`（租户经 `article_id` 间接确定），该路径同样必须收窄。
- **验收证据**：修复后 6/6 绿；**反向中和**（移除 `user.TenantIDEQ(tenantID)` 谓词并保持可编译）后 3 例负例精确红（「他租作者姓名不得回显」「列表读面不得回显」「版本列表不得回显」）、3 例正控制仍绿，判别力独立；`cp` + `cmp` 逐字恢复（`BYTE_IDENTICAL`）、哨兵计数 0；`go test ./handlers/knowledge/ -count=1` 整包绿；`go test ./internal/layering/` 棘轮绿（新增测试在 handlers 域下，不计入 `shared_services_go_files` 棘轮）；`go vet` 零输出；整目录 `gofumpt -l .` 对本次两个文件零漂移。

## QA-0360 — DB 断开时登录返回「用户名或密码错误」（P2，V5.2 r121 已修）

- **复核基准**：`origin/main@8f6f90c11`（2026-12-19）。本条为 r121 对本缺陷的复核与修复记录；r117 文档分支（PR #326）已有 QA-0360 登记，合并时保留双方。
- **影响范围**：`POST /api/v1/auth/login`。`handlers/common/service.go` 的 `Login` 把三类 DB 查询错误（tenantCode 解析 `First`、用户名全库 `All`、指定租户 `Only`）**一律**折叠成 `invalid credentials` → handler 返回 401「用户名或密码错误」。
- **复现步骤**：① 建好租户+用户；② `client.Close()` 关闭底层 DB（模拟连接断开，查询返回驱动错误 `sql: database is closed`，非 `ent.NotFoundError`）；③ 调登录 → 当前返回 401「用户名或密码错误」，而非 503。
- **根因**：把「基础设施故障」与「凭证缺失」合并成同一错误分支。真实数据库宕机被伪装成撞库/输错密码，运维无法从响应区分，掩盖根因；前端也不会进入「服务不可用」处理路径。
- **涉及代码**：`itsm-backend/handlers/common/service.go`（哨兵 `ErrAuthInfrastructure` + 三处 `ent.IsNotFound` 区分）、`itsm-backend/handlers/common/handler.go`（503 分支 + 安全文案）、`itsm-backend/handlers/common/login_infra_error_test.go`（新增）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：保留 {NotFound/密码错/账户锁定}→401 防枚举不变；{连接断开/驱动错误}→包装 `ErrAuthInfrastructure` → handler 返回 503（业务码 5003）+ 安全文案「认证服务暂时不可用，请稍后重试」，原始错误只进服务端日志（不触发 error-leak 棘轮）。
- **验收证据**：红前置两路径精确红（401 而非 503）、负控制（用户不存在仍 401）PASS；绿后置 6 例全 PASS；两路反向验证（handler 503 分支 / service tenantCode 区分）各自精确红，判别力独立，`cp`+`cmp` 逐字恢复；`go test ./handlers/common/ ./tests/contract/ ./internal/layering/` 全绿；vet / gofumpt v0.7.0 / diff --check 净。详见 `docs/audit/product-audit.md` §34。

## QA-0367 — 变更实施后审查未记录审查人，二次写入失败半提交（P1，审计证据链断裂 / API 假成功）

- **严重程度**：P1（需求 8「审批与审计一致性」、Gate 2 领域逻辑；变更 PIR 是实施后结论的签字凭据，缺审查人等于结论不可追溯）。
- **影响范围**：`POST /api/v1/changes/:id/pir`（`change:write`，`router/change_routes.go:54`）→ `handlers/change/service.go::CreatePIR` → `handlers/change/pir_service.go::CreatePIR`。所有经 HTTP 创建的 PIR。
- **复现步骤**：① 以 `change:write` 用户对已完成变更提交 PIR，请求带审查人身份与可选字段（successSummary 等）；② 修复前响应 `reviewerId=0`，库中 `change_pir.reviewer_id=0`，尽管 handler 已把登录用户 ID 传入 service 且日志打印了它；③ 注入可选字段 UPDATE 失败：首次 CREATE 已提交必填行，错误被 `Warnw` 吞掉，随后在 `pir.ID` 处空指针 panic（gin.Recovery → 500），库内留下无可选字段的半提交行。
- **根因**：`CreatePIR` 的 CREATE 链没有 `SetReviewerID(reviewerID)`；可选字段在第二次独立 `pir.Update().Save()` 中写入，失败只告警不返回，且失败时 `Save` 返回 nil 实体仍被解引用。
- **涉及代码**：仅 `itsm-backend/handlers/change/pir_service.go`（审查人写入 + 单次 CREATE）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；未新增文件，C.6.4 计数不变。
- **修复**：把 `SetReviewerID(reviewerID)` 与全部可选字段（`success_summary`/`issues_encountered`/`lessons_learned`/`improvement_recommendations`/`actual_start_time`/`actual_end_time`/`rollback_reason`）合并进唯一 CREATE；删除第二次 UPDATE 及其吞错分支，任一写入失败即返回领域错误、不返回半提交结果。
- **回归用例**：并入既有 `handlers/change/pir_service_test.go` 两例——`TestCreatePIR_PersistsReviewerIdentity`（响应与数据库双重断言审查人）与 `TestCreatePIR_OptionalFieldsSurviveFailedSecondWrite`（ent hook 注入 UPDATE 失败，断言不 panic、不误报成功、全部可选字段落库）。
- **验收证据**：修复前精确红（`expected 7, actual 0` 两处；第二例 nil-pointer panic）；反向注入移除 `SetReviewerID`（`MATCH_COUNT=1`）与恢复二次写入吞错（各 `MATCH_COUNT=1`）分别再红，`cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL`；修复后 4/4 PIR 用例绿。详见 `test-coverage-matrix.md` r126 节与 `release-gates.md` r126 记录。

## QA-0370 — 工单通知列表收件人富化跨租身份泄漏（P1，P0-04）

- **影响范围**：`GET /api/v1/tickets/:id/notifications` 全量读者（含管理角色）。读面跨租身份泄漏同族第七例（QA-0346/0350/0351/0352/0368/0369 之后）。
- **复现步骤**：租户 A 的通知行 `user_id` 指向租户 B 用户（历史脏引用；FK 只保证存在、不保证同租）→ 以租户 A 管理角色请求该工单通知列表 → API 200，`user` 字段回显他租 `Username/Name/Email/Role/Department/TenantID`。
- **根因**：`internal/services/ticket_notification_service.go::ListTicketNotifications` 主查询 `TicketID + TenantID + 行级可见性` 正确，但收件人富化用无谓词 `WithUser()` 与兜底 `User.Get(ctx, userID)`；`ticket_notification.user_id` 是 edge 上的裸整数字段，FK 不约束租户。`dto.ToTicketNotificationResponse` 把 `UserInfo` 整包下发，故泄漏姓名/邮箱/租户号。
- **涉及代码**：`itsm-backend/internal/services/ticket_notification_service.go`（两处富化）；测试并入 `internal/services/ticket_notification_tx_test.go`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：`WithUser(func(q *ent.UserQuery){ q.Where(user.TenantID(tenantID)) })`；兜底改 `User.Query().Where(user.ID(id), user.TenantID(tenantID)).Only(ctx)`，查不到留空 + Warn，绝不回退裸主键查询。行级可见性与响应字段集合不变。
- **回归用例**：`TestListTicketNotifications_NoCrossTenantRecipientLeak`（他租姓名/邮箱/租户号三重断言 + 同租正控制）。
- **验收证据**：V6.5 r130 修复前精确红（`"&{ID:3 Username:LEAK-Stranger-B ... TenantID:2}" should not contain "LEAK-Stranger-B"`，API 200）；两路反向注入（只摘 `WithUser` 谓词 / 只把兜底退回裸 `Get`，各 `MATCH_COUNT=1` 可编译）各自精确红、判别力独立；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL（SHA256 `cc106fa32dcd3c4b09ce3836794bafc1fb5cbffdc2d4457ae2b5fdc141eda83e`），生产代码裸 `User.Get(ctx, notification.UserID)` / 无谓词 `WithUser()` 哨兵 0。详见 `output/v65-r130-commercial-quality-report.md`。


## QA-0352 — 工单视图 creator 富化回显他租身份（P1，读面跨租身份泄漏）

- **影响范围**：`itsm-backend/handlers/ticket_view/service.go` 的 `ListTicketViews` / `GetTicketView` / `CreateTicketView` / `UpdateTicketView`。前两者用 `WithCreator()` 无参 eager-load，四者用裸 `s.client.User.Get(ctx, id)` 按 User 主键反查展示用 creator，`dto.UserResponse` 明确含 `Username`/`Email`/`Name`/`Role`。`ticket_view.created_by` 是指向 User 主键的裸 FK（`edge.To("creator")...Field("created_by")`，无租户约束），只保证用户存在、不保证与视图同租。
- **复现步骤**：① 建租户 A/B，A 下建用户 owner（A）、reader（A）、stranger（B）；② 以裸 FK 落一条「tenant_id=A、created_by=stranger(B)、is_shared=true」的视图（模拟历史跨租写入 / 主键复用 / 身份上下文错配）；③ 以 reader(A) 读 `GET /api/v1/tickets/views` 与 `GET /api/v1/tickets/views/:id`；④ 修复前两处响应均含租户 B 的 `Stranger B` / `view-b@example.com` / `view-b-stranger`（判别用例实测逐字复现）。
- **根因**：与 QA-0350（评论/附件作者富化）/ QA-0346（评分姓名富化）/ QA-0351（知识作者富化）同族的**读面富化越权**——主查询带 `ticketview.TenantID` 谓词正确，但展示用的 creator 富化另走主键反查、漏带租户谓词；两个权威源不一致，主查询安全掩盖了富化泄漏。共享视图对同租他人可见，正好把脏 creator 引用的身份暴露给同租读者。
- **涉及代码**：仅 `handlers/ticket_view/service.go`（两处 `WithCreator` 加租户谓词、四处裸 `Get` 收敛到 `scopedCreator`）+ 既有 `cross_tenant_http_test.go` 追加用例。零 schema / 迁移 / 路由 / 权限码 / API 契约（响应字段集合与 `createdBy` 裸 ID 口径不变）/ 前端。
- **修复**：新增 `scopedCreator(ctx, creatorID, tenantID)` 单一判据——`User.Query().Where(ID, TenantID).Only`，查不到（跨租/已删除）返回 nil 并告警，由 DTO 的 `omitempty` 省略 creator；eager-load 两处同步 `WithCreator(func(q){ q.Where(user.TenantID(tenantID)) })`。避免「一律清空」式假修（同租 creator 正控制保留）。
- **验收证据**：红前置两子用例精确红（响应逐字泄漏 `Stranger B` / `view-b@example.com` / `view-b-stranger`）、同租正控制绿；修复后整包 `go test -count=1` EXIT=0；两路反向验证——① 摘除两处 `WithCreator` 租户谓词、② 中和 `scopedCreator` 回裸 `Get`——各自精确红且判别力独立，`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL，裸 `Get`/无参 `WithCreator` 哨兵 0。详见 `docs/audit/product-audit.md` §25。


## QA-0366 — 关单不进入工单活动历史（P2，场景 A 关闭→审计证据链断裂）

- **影响范围**：`GET /api/v1/tickets/{id}/history`（Swagger 自述「状态流转与操作留痕（创建、指派、状态变更、评论等）」）。`itsm-backend/internal/services/ticket_service.go::GetTicketActivity` 合成 created/commented/assigned/first_response/resolved 五类活动，唯独不消费工单已落库的 `ClosedAt`，不生成 `closed` 活动。工单详情 `closedAt` 已正确持久化，但客户按历史 Tab 核对「谁在何时关闭工单」时看不到该动作，属任务书问题 8「工单与审计之间缺少一致性」、场景 A「用户确认 → 关闭 → 验证审计」证据缺口。不影响状态机与权限，故定 P2。
- **复现步骤**：① 建工单并经 `new → open → resolved`；② `CloseTicket` 关闭，确认响应与库内 `closed_at` 非空；③ `GET /api/v1/tickets/:id/history` → 活动数组含 `resolved` 但无 `closed`；④ 关闭前后对比历史，最后一条仍是 `resolved`。修复前判别用例在同一路径上精确命中此差异（HTTP 层未单独起服务，服务层证据见下）。
- **根因**：活动历史由「按时间戳合成」实现，`addActivity` 链条在 `resolved` 处截断；`CloseTicket`/生命周期 `SetClosedAt` 写的是工单行 `closed_at`，与该合成逻辑无关联，形成「数据库权威态有、操作留痕视图无」的分叉。与 r44/r45 的「重开时间戳/权威态漏回写」是同族：同一业务事实在不同视图间不对称。
- **涉及代码**：仅 `itsm-backend/internal/services/ticket_service.go`（`GetTicketActivity` 增加 3 行）。零 schema / 迁移 / 路由 / 权限码 / API 契约（返回字段集合不变，新增一条既有 action 词表值）/ 前端变更。
- **修复**：在 `resolved` 合成之后紧接 `if tkt.ClosedAt != nil { addActivity("closed", "工单已关闭", *tkt.ClosedAt, ...) }`，使关闭时间直接取自已持久化的权威时间戳，与 `resolved` 同构；倒序逻辑不变，未关闭工单不会产生该活动。
- **回归用例**：并入既有 `itsm-backend/internal/services/ticket_service_ext_test.go::TestTicketService_GetTicketActivity_ClosedEntry`（2 子例，真实 ent + SQLite 内存库 + 既有 ticketFixture，C.6.4 产物面仍 388）：① 关闭后历史含 `closed`、details 为「工单已关闭」、`createdAt` 与 `ClosedAt` 同一时刻；② 未关闭工单不含 `closed`（防无条件伪造）。
- **验收证据**：修复前精确红（正例 `Should be true` / 关单后历史无 closed，负例绿）；反向注入把新条件改为 `if false && tkt.ClosedAt != nil`（`MATCH_COUNT=1`，可编译）再精确红、负例仍绿；`cp` + `cmp` 逐字恢复 `BYTE_IDENTICAL`（SHA256 `9b5686c6efdea51d9658d136e3703e3d24b5e73a6cdd6da75b0e7a1dfe776589`），哨兵 0。隔离树 `origin/main@8f6f90c11`，PR 与包级/静态门禁结果见 `test-coverage-matrix.md` r124 节。真实浏览器 E2E / 真实 PG / 场景 A–G 本轮 **NOT_RUN**，不标记通过。


## QA-0368 — 发布详情创建人/负责人姓名富化跨租身份泄漏（P1，读面富化越权 / P0-04 租户隔离）
- **影响范围**：`itsm-backend/internal/services/release_service.go` 的 `GetReleaseByID`（两处）与 `CreateRelease`（创建人一处）。`createdByName`/`ownerName` 走裸 `s.client.User.Get(ctx, id)` 按主键反查，而 `release.created_by`/`owner_id` 是指向 User 主键的裸整数字段（schema 无租户约束）。历史跨租写入、主键复用或身份上下文错配可留下「发布单属 A 租、引用用户属 B 租」的脏数据，同租读者读取发布详情即看到他租用户姓名（API 200，写入路径 `validateReferences` 的租户校验不覆盖历史脏数据与 `created_by` 创建人）。与 QA-0346/0350/0351/0352 同族读面富化越权。
- **复现步骤**：① 建租户 A/B，B 下建用户 stranger（姓名 `LEAK-Stranger-B`）；② 以裸 FK 落一条 `tenant_id=A`、`created_by=stranger.ID`、`owner_id=stranger.ID` 的发布单（模拟历史跨租脏引用）；③ 以 A 租户读 `GET /api/v1/releases/:id`（经 `handlers/release/handler.go:138` → `GetReleaseByID`）；④ 修复前响应 `createdByName="LEAK-Stranger-B"`（判别用例实测逐字命中），同租正控制显示正常姓名。
- **根因**：主查询带 `release.TenantIDEQ` 谓词正确，但展示用姓名富化另走仅主键的 `User.Get`，两个权威源不一致；主查询安全掩盖了富化泄漏。
- **涉及代码**：仅 `itsm-backend/internal/services/release_service.go`（新增 `scopedReleaseUser` 并收敛三处富化）+ 既有 `release_reference_tenant_test.go` 追加用例。零 schema / 迁移 / 路由 / 权限码 / API 契约（响应字段集合与裸 ID 口径不变）/ 前端变更。
- **修复**：`scopedReleaseUser(ctx, userID, tenantID)` 单一判据——`User.Query().Where(ID, TenantID).Only`，查不到（跨租/已删除）返回 nil 并告警，由 DTO 留空；三处富化统一收敛，避免「一律清空」式假修（同租正控制保留）。
- **回归用例**：并入既有 `release_reference_tenant_test.go` 的 `TestGetReleaseByID_NoCrossTenantNameLeak`——他租 `createdBy`/`ownerName` 双断言留空 + 同租用户姓名正常富化正控制。并入既有文件以不触发 C.6.4 产物面棘轮（388 不变）。
- **验收证据**：修复前精确红（`Should be empty, but was LEAK-Stranger-B`）；反向注入移除 `scopedReleaseUser` 的 `TenantIDEQ` 谓词（`MATCH_COUNT=1`，可编译）再精确红；`cp` + `cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0。详见 `test-coverage-matrix.md` r127 节与 `output/v53-r127-commercial-quality-report.md`。

## QA-0363 — backend-ci Lint 为 `cd itsm-backend` 子树检查，`itsm-agent/`、`scripts/` 下 Go 文件是门禁盲区（P1，门禁完整性）

- **影响范围**：`.github/workflows/backend-ci.yml` 的 Lint job。检查实为 `cd itsm-backend && test -z "$(gofumpt -l .)"`，只覆盖后端子树；`itsm-agent/`、`scripts/` 等目录下的 `.go` 文件**永远不被 Lint 检查**。此外 push 触发的 `paths:` 过滤仅含 `itsm-backend/**`、`Makefile`、workflow 自身——不含后端的提交不触发任何 Lint。已致 **3 个漂移文件潜伏 main**（本地全仓 `gofumpt -l .` 实测；CI Lint 却 SUCCESS），且历史提交 `1bf3d244d` 实录 Lint=failure 仍被合入（当时未硬卡）。
- **复现步骤**：① 本地 `gofumpt -l .`（仓库根）→ 报 3 个 `itsm-agent/`/`scripts/` 下文件；② `cd itsm-backend && gofumpt -l .` → 0 文件（与 CI 判定一致）；③ 读 CI job 日志 `##[group]Run cd itsm-backend` 确认工作目录。
- **根因**：两层——**直接原因**是 5 文件 gofumpt v0.7.0 格式漂移（其中 2 个在后端子树，#324 已修）；**机制原因**是 Lint 步骤的子树作用域 + paths 过滤 + 历史合并未硬卡，使盲区文件的漂移对门禁不可见。CI 通过 ≠ 全仓通过。
- **涉及代码**：`.github/workflows/backend-ci.yml`（Lint step 与 `paths:`）、新增 `scripts/static-gates/check-repo-go-quality.sh`、`scripts/__tests__/repo-go-quality.test.js`、`Makefile`（`repo-go-gate` / `repo-go-gate-quick` 目标）、`docs/testing/static-analysis-gates.md`（5.15 节）；盲区漂移文件 5 个（`itsm-agent/` 2、`scripts/` 1、`itsm-backend/` 2）。零 schema / 迁移 / 路由 / 权限码 / API / 前端变更。
- **修复（V5.2 r119，2026-12-18）**：① 新增仓库级 Go 质量门禁 `check-repo-go-quality.sh`——自动发现全部 Go Module（`find go.mod` 排除 `.git`/`node_modules`/`.worktrees`，**零模块发现直接 exit 1 拒绝空过**）+ 模块外散落 `.go` 文件，逐模块执行 gofumpt 格式检查（工具解析失败 fail-closed）+ `go vet` + `go build`，`--with-ent` / `--with-swagger` 模式追加 Ent 生成一致性与 Swagger 再生成 diff 校验（Swagger 走临时目录不脏树）；第三方依赖仅按 `vendor/modules.txt` 排除，ent 生成包保持在范围内。② backend-ci Lint 步改为 `bash scripts/static-gates/check-repo-go-quality.sh --format-only`，**不再回退 `cd itsm-backend` 子树**；push `paths:` 补含 `itsm-agent/**`、`scripts/**`。③ 5 个漂移文件全部格式化修复（`itsm-agent/internal/human/reviewer_test.go`、`itsm-agent/internal/pr/creator.go`、`itsm-backend/handlers/ai/conversation_tenant_guard_test.go`、`itsm-backend/internal/services/report_export_service.go`、`scripts/verify-acl-coverage.go`）。**未**通过扩大排除范围、降低 gofumpt 版本（钉 v0.7.0 与 CI 一致）或修改测试基线掩盖缺陷。
- **验收证据（r119 实测）**：① 红前置——修复前 `check-repo-go-quality.sh --format-only` exit 1 并点名全部 5 文件，对照 `cd itsm-backend` 子树检查 exit 0（复现盲区）；② 修复后全仓格式 PASS；③ 全量 `--with-ent` 之外的 format+vet+build 双模块 PASS（12m57s，`GOFLAGS=-p=1 GOMAXPROCS=2`；entgen 因本机内存 2845MB<6000MB 被资源护栏 fail-closed 拦截，属 [阻断]本机资源，CI 历史 SUCCESS 作证据）；④ 守卫测试 9/9（`scripts/__tests__/repo-go-quality.test.js`）：零模块拒绝空过 / GOFUMPT_BIN 指向不存在路径 fail-closed / 干净双模块过 / **第二模块（非后端）格式错→红且点名 `mod-b/pkg/util.go`** / 模块外散落文件格式错→红 / 编译错退出码传播 `FAIL: build` / backend-ci 接线契约（必须 `--format-only`、不得回退子树、必须有守卫自测步）/ push paths 必含 `itsm-agent/**`+`scripts/**` / 脚本文本契约（errexit+pipefail、检查行无 `|| true`）；⑤ 全套件 `node --test scripts/__tests__/*.test.js` 161/161；⑥ `check-shell-var-boundary.sh` 全仓 0 命中；⑦ `make docs-gate` 8/8。
- **登记**：V5.1 r118（2026-12-18）发现并登记，详见 `docs/quality/daily-report-2026-12-18.md` §7；V5.2 r119（2026-12-18）修复闭环。


- **影响范围**：`POST /api/v1/incidents/:id/convert-to-problem` → `itsm-backend/internal/services/root_cause_analysis_service.go` 的 `CreateProblemFromIncident`。影响所有以事件转问题方式建单的问题单：编号空白、按编号检索命中不到、流程不启动、重复转单产生多张单据。
- **复现步骤**：① 建租户与用户，建一条 `in_progress` 事件；② `POST /api/v1/incidents/:id/convert-to-problem`（`incident:write`）；③ 查 `problems` 表：`problem_number` 为空字符串；④ 查 `operational_commands`：该租户下无 `workflow.start` / `aggregate_type=problem` 的命令；⑤ 重发同一请求：新建第二张问题单，两张都挂同一事件，命令数翻倍。对照组：`POST /api/v1/problems` 建的问题单编号为 `PRB-YYYYMMDD-XXXX`，且同事务写入一条 `workflow.start` 命令。
- **根因**：转换链路与问题域创建链路分叉。`handlers/problem/repository_impl.go` 的 `Create` 在同一事务内完成「写编号 + 投起流命令 + 幂等键」三件事；而 `internal/services` 层的 `CreateProblemFromIncident`（位于共享层，无法直接调用 `handlers/problem` 的包内私有方法）只做「插行 + 写 `problem_linked` 活动」，既不发号也不投命令，且没有任何幂等身份——重试即多单。
- **涉及代码**：仅 `itsm-backend/internal/services/root_cause_analysis_service.go`（+63 行：新增 `findConvertedProblem` 幂等回查、事务内补发号、`commandbus.EnqueueTxIdempotent` 投起流命令）。回归用例并入既有 `itsm-backend/internal/services/root_cause_analysis_sla_binding_test.go`（C.6.4 棘轮按 `ls internal/services/*.go` 计数，新建测试文件会被当成新增生产文件；仓库先例 r44/r45/r57）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：① 事务内按问题域同格式补写编号 `PRB-YYYYMMDD-XXXX`（与主体行同生共死，编号写失败即回滚）；② 用 `commandbus.EnqueueTxIdempotent` 投 `workflow.start`，幂等键 `problem:<id>:workflow:start` 与问题域同口径；③ 转换前按「问题行属本租户 + 未软删 + 关联边同租户」三条件回查既有转换结果，命中即返回既有问题单（租户谓词双条件：只判问题行不判关联边的话，异租户事件 ID 被写进边时会把本租户问题误认成「已转换」，让转换入口静默返回别人的问题）。
- **验收证据**：`go test ./internal/services/ -run TestCreateProblemFromIncident -count=1` 全绿（新增 4 例 + 既有 5 例 SLA 回归 + 1 审计例 = 10/10）。**判别能力验证（两路故障注入，不得提交注入代码）**：① 去掉发号 → `TestCreateProblemFromIncident_AssignsProblemNumber` 精确红；② 篡改起流命令幂等键 → `TestCreateProblemFromIncident_EnqueuesWorkflowStartCommand` 精确红；③ `cp` + `cmp` 逐字恢复（一致），`grep -c "NEUTRALIZED\|INJECT\|WRONG"` 计数 0，恢复后 10/10 绿。
- **关联审计项**：codex 六份审计报告 Task4 · P1-05（审计基线 `f8442819c4b3`）。完整去重与重新定性台账见 `docs/audit/v5.5-codex-audit-traceability.md`。



- **影响范围**：`GET /api/v1/dashboard/overview`（`dashboard:read`）；租户 A 看板「团队负载」展示他租处理人真实姓名/用户名。与 QA-0346/0350/0351/0352/0368 同族，本轮为看板域新点位。
- **复现步骤**：① 构造租户 A/B；② 在租户 A 建两张工单，一张 `assignee_id` 指向 B 租用户（历史跨租脏引用，主键无租户约束），一张指向 A 租用户；③ 调 `getTeamWorkload(ctx, tenantA.ID)`（HTTP 入口 `/api/v1/dashboard/overview`）；④ 结果中「团队负载」行 `Assignee` 出现 B 租用户姓名 `LEAK-Stranger-B`，API 200。
- **根因**：`dashboard_service.go::getTeamWorkload` 主查询按 `ticket.TenantIDEQ(tenantID)` 限定正确，但姓名富化用裸 `User.Get(ctx, assigneeID)`；`ticket.assignee_id` 是对 User 主键的裸整数 FK edge，只保证存在不保证同租，历史脏数据/跨租重装主键复用让本租看板回显他租身份。
- **涉及代码**：`itsm-backend/internal/services/dashboard_service.go`（+ 并入既有 `dashboard_overview_failclosed_test.go`，不新建文件）。
- **修复**：富化改 `User.Query().Where(user.ID(assigneeID), user.TenantID(tenantID)).Only(ctx)`；查不到仅保留 `用户<ID>` 占位并 Warn 告警，绝不回退裸主键查询；本租正控制姓名照常展示。零 schema/迁移/路由/权限码/API 契约/前端变更，响应字段集合不变。
- **回归用例**：`TestDashboardTeamWorkload_NoCrossTenantAssigneeName`（他租姓名/用户名双断言 + 本租正控制）。
- **验收证据**：修复前精确红（`"LEAK-Stranger-B" should not contain "LEAK-Stranger-B"`）；反向注入移除 `user.TenantID(tenantID)`（`MATCH_COUNT=1`，可编译）再精确红；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL（SHA256 `0ead4502…`）、哨兵 0。详见 `output/v64-r129-commercial-quality-report.md`。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补看板读面单点。



- **严重程度**：P1（P0-04 租户数据边界 / 需求 3 权限与数据一致；不篡改数值，只外泄身份标签）。
- **影响范围**：`GET /api/v1/tickets/:id/rating`（`ticket:read`）。`handlers/ticket_rating/service.go::GetRating` 对本租已评分工单，用 `s.client.User.Get(ctx, ticketEntity.RatedBy)` 取评分人姓名——仅主键、无租户谓词的全局查询。与 QA-0346（统计面，同文件）同族，但走单工单详情路径，独立缺陷。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「LEAK-Rater-Stranger-B」；③ 在 A 下建已评分工单（`rating>0`、`tenant_id=A`），其 `rated_by` 指向 B 的用户 ID（历史跨租写入遗留 / 主键复用 / 脏数据均可产生，`rated_by` 是无 FK edge 的普通整数）；④ 以 A 租户用户 `GET /tickets/:id/rating` → 修复前 `ratedByName` 显示 `LEAK-Rater-Stranger-B`，API 200。
- **根因**：工单行查询本身带 `ticket.TenantID(tenantID)`，但富化阶段回到「按全局主键 Get」的旧习惯，与主查询租户作用域脱节；同文件 `SubmitRating`（QA-0346 一并修）与 `GetRatingStats` 已收窄，唯独 `GetRating` 遗漏。
- **涉及代码**：仅 `itsm-backend/handlers/ticket_rating/service.go`（一处富化改为租户内 `Query().Where(ID, TenantIDEQ).Only`）+ `rating_http_contract_test.go`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；未改 C.6.4 计数（无 `internal/services` 新增文件）。
- **修复**：评分人姓名限定在 `tenantID` 内查询；查不到（他租 / 已删 / 不可见）留空并 `Warnw`，与既有「引用对象不可见则姓名留空」降级口径一致；非 NotFound 查询错误仅告警不影响响应，不放大任何他租信息。
- **回归用例**：并入既有 `rating_http_contract_test.go` 的 `TestGetRatingNoCrossTenantRaterNameLeak`——他租 `rated_by` 引用一例（断言 `ratedByName` 为空、`ratedBy` 裸 ID 不变）+ 本租正控制一例（断言姓名正常解析），避免「一律置空」的假修复。
- **验收证据**：修复前精确红（`Should be empty, but was LEAK-Rater-Stranger-B`，API 200）；反向注入恢复裸 `User.Get`（`MATCH_COUNT=1`，可编译）→ 同一负例精确红；`cp` + `cmp` 逐字恢复（`BYTE_IDENTICAL`，SHA256 `ef3f85d6...`，哨兵计数 0）后整包 `go test ./handlers/ticket_rating -count=1` EXIT=0（0.679s）。

> r104 更新：本轮基于 `origin/main@82299467c`，修复 QA-0346（评分统计读面跨租户姓名泄漏）。

## QA-0365 — flow-9 跨租隔离断言前提不成立：夹具同租户，「必须被拒」断言在同租户对上假红（P1，测试有效性）

- **影响范围**：`itsm-frontend/tests/e2e/flows/flow-9-tenant-isolation.spec.ts`（T074/T075）。夹具 `tenant1admin`/`user1`/`admin` 全部由 default 租户管理员经 `provisionRoleUser` 供给（无 tenantId 参数）——「跨租户 GET/UPDATE/DELETE 必须拒绝」「LIST 必须按 tenant 过滤」在同租户对上前提不成立：返回 200 是正确行为而非产品泄漏（CI 首跑 L1 实测 T074 断言 `user1 GET tenant1admin 工单必须被拒绝，实际状态: 200`、T075 断言 `admin 列表不应包含 user1 的工单`双双假红）。
- **根因**：测试夹具结构缺陷。产品侧租户隔离未见缺陷（工单读/写/列表均带租户谓词），但 E2E 层缺少真跨租户夹具，隔离断言从未真正执行过。
- **修复（V5.2 r119，2026-12-19）**：新增真跨租户夹具 `provisionCrossTenantAdmin`——管理员 API 新建独立租户（`e2e_t2_` 前缀唯一 code），并在该租户内建 super_admin（走 `req.Role` 内置码主角色路径，Rank 同秩放行；新租户 roles 行由基线安装 outbox 命令异步生成且 roles API 按调用者租户收敛，普通角色用户夹具既拿不到 roleIds 也无法轮询就绪，super_admin 不依赖 user_roles 边，无需等待）。`tenant2admin` 并入 fixtures/auth.ts 角色夹具（缓存复用机制不变）。T074/T075 改用 `admin`/`tenant2admin` 真跨租户对重写，断言语义不变（跨租 GET/UPDATE/DELETE 仍必须 403/404、LIST 仍必须按租户过滤、响应体仍不得泄露他租标题），未放宽任何断言。
- **副作用契约**：夹具租户为 active 态（中间件对非 active 租户 JWT 全拒，租户须可用），使栈内活跃租户数 >1，自助注册按后端契约 fail-closed（`AuthService.Register` 多活跃租户返回 5003「暂未开放」）。register.spec 相应改为按注册响应分支断言两份真实契约：开放态走完整注册→登录旅程；fail-closed 态断言 503+文案+账号不创建，登录半程由 seed 管理员覆盖。两分支均为真实产品行为断言，无跳过。
- **验收证据**：L1 门禁由 15 failed/56 passed 收敛至 0 failed（CI 复跑验证）；T074/T075 修复前精确红（CI run 50481112646 日志）、修复后绿（同门禁复跑）。

## QA-0372 — SLA 出站邮件用裸主键解析收件人：历史跨租脏引用外发工单详情（P1，P0-04）

- **严重程度**：P1（租户数据边界；出站通道泄漏，不改 DB 状态）。
- **影响范围**：① `internal/services/sla_alert_service.go::checkAndCreateAlert` 的 critical 预警邮件；② `internal/services/ticket_notification_service.go::NotifySLABreached` 的违规通知邮件。两处都从工单的 `requester_id` / `assignee_id`（裸整数、无租户约束）取 ID，再用 `User.Get(ctx, id)` 全局主键反查邮箱，把「工单编号 + 标题 + 告警内容」发给该邮箱。
- **复现步骤**：① 建租户 A/B；② 在 A 建工单（正控制处理人属 A）并把 `requester_id` 指向 B 的用户（历史跨租写入遗留的同形态脏引用）；③ 配置 critical SLA 预警规则并使工单超时；④ 触发 `CheckAndTriggerAlerts` → 修复前 SMTP 收件人同时包含 A 与 B 的用户；⑤ 直接触发 `NotifySLABreached` → 同一泄漏。
- **根因**：主业务写入面早已为工单关联 ID 加租户校验，但出站通知的收件人解析仍沿用「按全局主键 Get」；与读面富化越权族（QA-0346/0350/0351/0352/0368/0369/0370/0371）同构，只是出口从 API 响应变成邮件。站内通知路径 `SendNotification` 已做同租户校验，唯独邮件旁路遗漏。
- **涉及代码**：`internal/services/sla_alert_service.go`（事务内 `tx.User.Query()` 按 `tenant_id` + `IDIn` + `active` + 邮箱非空批量取收件人）、`internal/services/ticket_notification_service.go`（`NotifySLABreached` 校验 tenant/ticket 参数、工单按租户查询、收件人按租户+有效账号查询）；零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；测试并入既有 `sla_alert_breach_test.go`。
- **修复**：两处均不再回退裸主键查询；历史跨租引用、已停用账号与空邮箱不参与投递；本租有效收件人照常收到站内与邮件通知。
- **回归用例**：`TestCheckAndTriggerAlerts_CriticalEmailStaysInTenant` 与 `TestNotifySLABreached_EmailStaysInTenant`——测试内最小 SMTP 接收端捕获 RCPT TO，他租邮箱不得出现 + 本租邮箱必须出现（正控制）。
- **验收证据**：修复前两例均捕获 2 个收件人（含他租邮箱）；修复后仅本租户有效用户；反向注入分别摘除两处租户谓词后对应用例精确红、另一例保持绿，判别力独立。
- **未闭合**：真实 SMTP/PG 环境出站审计、工作流/角色授权与完整升级链、两租户 IDOR 全矩阵、Playwright E2E 未执行；Gate 4 仅补 SLA 出站单点。

## QA-0373 — 工单活动历史评论作者富化跨租泄漏（P1，P0-04 租户隔离）

- **严重程度**：P1（P0-04 租户数据边界；只外泄身份标签，不篡改数值）。
- **影响范围**：`GET /api/v1/tickets/{id}/history`（`ticket:read`）。`internal/services/ticket_service.go::GetTicketActivity` 合成 commented 活动时，用裸 `WithUser()` 富化评论作者姓名/用户名。`ticket_comment.user_id` 是指向 User 主键的 FK edge（只保证用户存在、不保证同租），历史跨租脏引用使租户 A 的工单历史以 200 回显租户 B 用户姓名。与 QA-0350（评论/附件列表，同族已修）同构，但本路径此前遗漏。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「LEAK-Stranger-B」；③ 在 A 下建工单与一条评论，`comment.user_id` 指向 B 用户、`comment.tenant_id=A`（模拟历史脏引用 / 主键复用）；④ 以 A 用户调 `/tickets/{id}/history` → 修复前 commented 活动 `userName` 显示 `LEAK-Stranger-B`，API 200。正控制：本租作者的姓名正常显示。
- **根因**：工单主查询经 `repo.GetByID(ctx, ticketID, tenantID)` 已按租户收窄，但评论作者富化回到「按全局主键 eager-load」的旧习惯，与主查询租户作用域脱节；`handlers/ticket_comment/service.go::ListTicketComments`（QA-0350）已修同类富化，唯独本方法遗漏。
- **涉及代码**：仅 `itsm-backend/internal/services/ticket_service.go`（一处 `WithUser()` 改为带租户谓词的 eager-load）+ 既有 `ticket_service_ext_test.go`（并入回归，不新建文件）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变。
- **修复**：`WithUser(func(q *ent.UserQuery) { q.Where(user.TenantID(tenantID)) })`；查不到（他租 / 已删）时 `c.Edges.User` 为 nil，姓名留空；本租正控制姓名照常展示，不回退裸主键查询。
- **回归用例**：`TestTicketService_GetTicketActivity_CommentAuthorTenant`——跨租作者姓名/用户名双断言 + 本租正控制，覆盖真实生产方法（handler → `handlers/ticket/service.go::GetTicketActivity` → `productionSvc.GetTicketActivity` 即本实现）。
- **验收证据**：修复前精确红（`"LEAK-Stranger-B" should not contain "LEAK-Stranger-B"`，正控制绿）；反向注入恢复裸 `WithUser()`（`MATCH_COUNT=1`，可编译）再精确红；`cp` + 重建比对逐字恢复 BYTE_IDENTICAL（源 SHA256 `9b5686c6…` 基准 + 修复块，哨兵计数 0）；修复后定点用例与整包 `go test ./internal/services/ -count=1` EXIT=0（99.573s）绿。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补工单活动历史读面单点。

## QA-0375 — 飞书工单同步出站被指派人跨租身份泄漏（P1，P0-04 租户隔离）

- **严重程度**：P1（P0-04 租户数据边界；向外部系统泄漏他租身份并错误指派，不篡改数值）。
- **影响范围**：`POST /api/v1/feishu/sync/ticket/:ticket_id`（`ticket:update`）。`handlers/feishu/service.go::ticketToFeishuTask` 构造飞书任务载荷时，用裸 `s.client.User.Get(ctx, ticket.AssigneeID)` 解析被指派人的飞书 OpenID。`ticket.assignee_id` 是无租户约束的裸整数（历史脏引用 / 跨租写入可指向他租用户），使租户 A 的工单把租户 B 用户的 OpenID 写进飞书任务负责人——出站身份泄漏 + 错误指派。属读面富化越权家族（QA-0346…0373）的出站变体，站点此前未覆盖。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户，飞书 OpenID=`ou-STRANGER-B-QA0375`；③ 在 A 下建工单，`assignee_id` 指向 B 的用户（模拟历史脏引用）；④ 调 `ticketToFeishuTask(ctx, ticket)`（HTTP 入口 `/feishu/sync/ticket/:id` 真实调用的载荷构造器）→ 修复前 `task.Assignees` 含他租 OpenID。正控制：本租被指派人 OpenID 正常带入。
- **根因**：工单查询本身带 `ticket.TenantID(tenantID)` 作用域正确，但被指派人 OpenID 富化回到「全局主键 Get」旧习惯，与主查询租户边界脱节；`assignee_id` 无 FK edge 租户保证，裸主键查询把他租身份带出站外。
- **涉及代码**：仅 `itsm-backend/handlers/feishu/service.go`（一处富化改租户内 `Query().Where(ID, TenantIDEQ).Only`）+ 新测试 `handlers/feishu/feishu_assignee_tenant_test.go`（不在 `internal/services/` 下，不触发 C.6.4 产物面棘轮）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：被指派人反查限定在 `ticket.TenantID` 内；查不到（他租 / 已删）时负责人留空、非 NotFound 仅告警，绝不回退裸主键；本租正控制 OpenID 照常带入。
- **回归用例**：`TestTicketToFeishuTask_CrossTenantAssigneeNotLeaked`（他租 OpenID 不得进入负责人 + 留空双断言）+ `TestTicketToFeishuTask_SameTenantAssigneeStillResolved`（本租正控制），覆盖真实生产载荷构造器。
- **验收证据**：修复前精确红（`Should not be: "ou-STRANGER-B-QA0375"`，正控制绿）；反向注入恢复裸 `User.Get`（`MATCH_COUNT=1`，可编译）同一负例精确红、正控制仍绿（判别力独立）；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL（SHA256 `7c41eba29856d9c…`）、哨兵 0；修复后定点 2/2 与整包 `go test ./handlers/feishu -count=1` EXIT=0（2.379s）绿。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补飞书出站富化单点。

## QA-0376 — 变更评审组成员写路径用裸主键增删/改，租户校验只是读侧（P1，P0-04 租户隔离）

- **严重程度**：P1（P0-04 租户数据边界；HTTP 200 但可跨租销毁/改写成员行）。
- **影响范围**：`PUT /api/v1/change-review/members/:id`、`DELETE /api/v1/change-review/members/:id`（`change:write`）。评审组成员决定「review:REVIEW / review:EREVIEW」审批链解析出的审批人，跨租改写会污染变更审批归属。
- **复现步骤**：① 建租户 A/B 与 A 下成员行 #1；② 在 `ChangeReviewMemberQuery` 的租户校验读返回后、写操作前，把 #1 的 `tenant_id` 迁到 B（模拟历史脏数据 / 跨租重装 / 并发归属变化）；③ 以 A 用户调 `DELETE /members/1` → 修复前 API 200 且 B 的行被物理删除；`PUT /members/1` → API 200 且 B 行角色/激活状态被改写。
- **根因**：`RemoveMember` / `UpdateMember` 先用 `Query().Where(ID, TenantID).Only(ctx)` 做租户校验，随后却用 `DeleteOneID(memberID)` / `UpdateOneID(memberID)` 按全局主键写——读校验是唯一防线。与 QA-0323 同族（r23 修的 CMDB 关联写回）。
- **涉及代码**：仅 `itsm-backend/handlers/change_review/service.go`（两处写补 `Where(changereviewmember.TenantID(tenantID))`，并把写侧 NotFoundError 映射为既有 404/4004）+ 新回归 `write_path_tenant_guard_test.go`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变（测试不在 `internal/services/` 下）。
- **修复**：租户谓词钉在 UPDATE/DELETE 语句上；读与写之间归属变化时写命中 0 行 → NotFoundError → 404/4004，与前置读校验同形，防存在性探测；真不存在与跨租仍同码同文案。
- **回归用例**：`TestRemoveMemberWriteCarriesTenantScope`、`TestUpdateMemberWriteCarriesTenantScope`（ent Query 拦截器在校验读后精确注入归属迁移，断言返回 error 且他租行仍在、字段未被改写）+ `TestWriteGuardSameTenantStillSucceeds`（本租正控制，防「一律拒绝」伪修复）。
- **验收证据**：修复前两负例精确红（日志 `Change review member removed/updated` + `An error is expected but got nil`）、正控制绿；两路反向注入分别摘掉 DELETE/UPDATE 谓词（`MATCH_COUNT=1`，可编译）各精确红且另一例仍绿；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL，SHA256 `929cb1c32d25e19d1650249344866c271a0563e4af4da13c6923f3c48674cd47`；修复后定点 3/3、整包 `go test ./handlers/change_review -count=1` EXIT=0。详见 `test-coverage-matrix.md` §r141 与 `output/v613-r141-commercial-quality-report.md`。
- **未闭合**：两租户 IDOR 全矩阵因 1 个真实 PG DSN 用例 SKIP 而 fail-closed 判 FAIL（非产品缺陷）；Playwright E2E / 场景 A–G 未执行。Gate 4 仅补本写面单点。

## QA-0378 — 抄送列表读面富化跨租身份泄漏（P1，P0-04 租户隔离）

- **严重程度**：P1（P0-04 租户数据边界；HTTP 200 但回显异租户用户身份与工单信息）。
- **影响范围**：`GET /api/v1/tickets/cc/my`、`GET /api/v1/tickets/:id/cc` 的 `user`/`addedBy` 富化字段（username/fullName/email/role/department）与工单标题/编号/状态/优先级。
- **复现步骤**：① 建租户 A/B，在 B 下建陌生人用户（username=`cc-leak-stranger-b`、role=`super_admin`、department=`B-SECRET-DEPT`）；② 建 tenant A 工单与 readerA，插入一条 `tenant_id=A`、`user_id=readerA`、`added_by=陌生人B` 的 CC 记录（模拟脏数据/迁移/MSP 场景）；③ 以 readerA 调 `ListMyCCRecords` → 修复前 `addedBy` 回显陌生人 B 的 5 个身份字段。
- **根因**：`buildCCListResponse` 用裸 `ticket.IDIn`/`user.IDIn` 批量富化，无租户谓词；`TicketCC.user_id`/`added_by` 是指向 User 主键的裸 FK（schema 无 edge、无租户约束）。写入路径 `CCTicket` 有同租户校验，但读面未独立 fail-closed。与同文件 `:1842` 已带 `user.TenantID` 的同类富化不一致，属遗漏。
- **涉及代码**：仅 `itsm-backend/internal/services/ticket_workflow_service.go`（`buildCCListResponse` 加 `tenantID` 参数 + 两处查询叠加 `TenantID(tenantID)`）+ 回归 `ticket_cc_scope_test.go`（追加 1 用例）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变（测试已在既有的非 `internal/services/` 顶层新文件之外追加，且 `internal/services/` 下既有测试文件不计入新增生产文件）。
- **修复**：富化查询叠加租户谓词；异租户 FK 查不到 → `workflowUserInfoFromEnt(nil)` 返回空结构、工单字段留空（fail-closed）。
- **回归用例**：`TestListMyCCRecords_CreatorEnrichmentScopedToTenant`（5 身份字段逐一断言不泄漏）。
- **验收证据**：修复前 5 字段精确红（`cc-leak-stranger-b`/邮箱/`CC-STRAY-B`/`super_admin`/`B-SECRET-DEPT` 全回显）、修复后绿；中和两处租户谓词后测试重新精确红（判别力来自本修复）、`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL（SHA256 `f0d327500be2f5c59110bd98f8cc8787cc7fdaf2931acd1183c8c08f49e21fd4`）；既有 CC 测试全绿；`go vet` EXIT=0、gofumpt 0 输出、`go test ./internal/layering/` 绿。详见审计 §39。
- **未闭合**：真实 PG / Playwright E2E 未执行（零 schema/迁移，enttest SQLite 已覆盖富化边界；部署需授权）。

## QA-0379 — 审批中心我的待办 assignee 姓名富化跨租泄漏（P1，P0-04 租户隔离）

- **严重程度**：P1（P0-04 租户数据边界；只外泄身份标签，不篡改数值、不越权操作）。
- **影响范围**：`ListUserTaskViews` 驱动的审批中心三个读面（`handlers/bpmn/workflow.go:835/867/908`，我的待办/全部任务/实例节点任务）。`process_task.assignee` 存无租户约束的字符串用户 ID，历史跨租脏引用/主键复用使其指向他租用户 ID 时，富化以 API 200 回显他租用户姓名/用户名到 `BPMNTaskResponse.AssigneeName`。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「Stranger-B-LEAK」(`username=stranger_b`)；③ 在 A 下建流程定义/实例与任务，`task.assignee=strconv.Itoa(B用户ID)`、`task.tenant_id=A`（模拟脏引用）；④ 以 A 用户 `ListUserTaskViews(TenantID=A, AllTasks=true)` → 修复前 `AssigneeName` 显示 `Stranger-B-LEAK`；正控制：本租用户姓名正常显示。
- **根因**：`ListUserTasks` 已按 `processtask.TenantID(req.TenantID)` 收窄任务，但 assignee 姓名富化 `user.IDIn(assigneeIDs...)` 回到全局主键批量反查旧习惯，与主查询租户作用域脱节；同函数下方「流程定义显示名」富化带 `req.TenantID > 0` 保护，唯独此处遗漏。与 QA-0350/0352/0369/0373/0378 同族（第 13 例）。
- **涉及代码**：仅 `itsm-backend/internal/services/bpmn_task_service.go`（1 处 `IDIn` 叠加 `user.TenantID`）+ 既有 `bpmn_task_assignee_name_test.go`（并入跨租负例，不新建文件）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变。
- **修复**：`Where(user.IDIn(assigneeIDs...), user.TenantID(req.TenantID))`；查不到（他租/已删）自然留空 fail-closed，不回退裸主键查询；本租正控制姓名照常展示。
- **回归用例**：`TestListUserTaskViews_AssigneeName_NoCrossTenantLeak`——他租姓名/用户名双断言 + 本租正控制，覆盖真实生产方法 `ListUserTaskViews`。
- **验收证据**：修复前精确红（`Should not be: "Stranger-B-LEAK"` + `Should be empty`）；中和 `user.TenantID` 谓词后精确红（判别力真实）、Edit 逐字恢复后哨兵 0、diff 仅预期 5 行；修复后 `go test ./internal/services/ -run TestListUserTaskViews`、`go test ./internal/layering/`、`go vet ./internal/services/` 全 PASS。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补本读面单点。建议把 `IDIn` 批量反查纳入富化守卫检测面（本轮不扩面，避免与在途 #360 冲突）。

## QA-0380 — 组成员富化跨租身份泄漏（P1，P0-04 租户隔离，读面富化家族第 14 例）

- **严重程度**：P1（P0-04 租户数据边界；只外泄身份标签，不篡改数值、不越权操作）。
- **影响范围**：`GET /api/v1/groups/:id`（详情）与 `GET /api/v1/groups/:id/members`（成员列表）两个读面，把成员富化为 `dto.UserDTO`（username/name/email/role）回显。`ListGroups` 的 memberCount 也计入他租脏成员。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「Stranger-B-LEAK-QA0380」；③ 在 A 下建组，`members` 是 `users.group_members` 裸 FK（无租户约束），注入「A 组指向 B 用户」脏边（模拟历史数据/迁移/并发）；④ 以 A 用户调两接口 → 修复前 API 200 回显 B 用户身份四字段。
- **根因**：组按 `group.TenantID(tenantID)` 过滤正确，但成员加载 `WithMembers()`/`QueryMembers()` 无租户谓词，与主查询租户边界脱节；`ListGroups` 的 `WithMembers(Select(ID))` 亦未收窄。与 QA-0350/0352/0369/0373/0375/0378/0379 同族（第 14 例）。守卫例外清单（QA-0374）曾登记这两处为「待核验跨租脏边」，本轮真实化。
- **涉及代码**：仅 `itsm-backend/handlers/group/service.go`（3 处富化叠加租户谓词）+ 回归并入 `handlers/group/handler_test.go`（不新建）+ 守卫例外清单 1 进 1 出。零 schema/迁移/路由/权限码/API/前端变更；C.6.4 产物面 388 不变。
- **修复**：`GetGroup` 的 `WithMembers` 叠加 `user.TenantID(tenantID)`；`GetGroupMembers` 的 `QueryMembers().Where(user.TenantID(tenantID))`；`ListGroups` 的 `WithMembers` 叠加 `user.TenantID(req.TenantID)` 后仍只 Select(ID)。查不到留空 fail-closed，本租正控制照常显示。
- **回归用例**：`TestGetGroup_CrossTenantMemberNotLeaked`、`TestGetGroupMembers_CrossTenantMemberNotLeaked`——各含他租身份 4 字段不回显 + 本租成员身份正常显示（防「一律留空」伪修复）+ 脏边成员身份为空。
- **验收证据**：红前置两例精确红（回显 `stranger_b_qa0380`/`Stranger-B-LEAK-QA0380`/邮箱/role）；绿后置 `go test ./handlers/group -count=1` PASS；两路反向验证（中和每处谓词，MATCH=1 可编译）各自精确红，`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL；守卫 `go test ./internal/layering -run TestReadFaceEnrichment` PASS（例外清单 retire 2 旧指纹、登记 1 新指纹）；`gofmt`/`go vet` 净。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补本读面单点。建议把 O2M 关联加载（`WithMembers`/`QueryMembers` 裸边）纳入富化守卫检测面（本轮不扩面）。

## QA-0382 — 团队成员富化跨租身份泄漏（P1，P0-04 租户隔离，读面富化家族第 15 例）
- **状态**：FIXED（待 PR 人工审查；V7.7 r146，基准 `origin/main@cace9007c`）。
- **复现**：团队 members 是 `users.team_users` 单向 O2M 外键（无租户约束）。构造「A 租团队挂 B 租用户」脏边后，`GET /api/v1/org/teams/:id` 与 `GET /api/v1/org/teams` 以 HTTP 200 回显 B 租用户 username/name/email。红前置测试 `TestTeamMemberProjectionDoesNotLeakForeignTenantUsers` 精确复现。
- **根因**：`withTeamMembers()` 的 `WithUsers` 回调无租户谓词；同文件 `attachManagerNames` 已带 `user.TenantID()`，两处对照是强遗漏证据。守卫例外清单已登记三条 WithUsers 为「需核对」。
- **修复**：`withTeamMembers(tenantID)` 叠加 `user.TenantID(tenantID)`，GetTeam/ListTeams 传参；查不到留空 fail-closed。零 schema/迁移/路由/权限码/API/前端。
- **验证**：红前置精确红 → 绿后置 PASS → 反向验证（中和谓词为 `user.IDGT(0)`）精确红、恢复后 PASS → common/layering 全套件 PASS → 守卫例外清单 3 行同步（指纹取自守卫实际输出）。
- **影响**：只外泄身份标签，不篡改数据、不越权操作；与 QA-0380/0381 同族第 15 例。建议把 O2M 裸边纳入守卫检测面（后续独立切片）。

## QA-0383 — 角色列表「权限数量」列把超管通配授权显示为 0（P1，P0-A 权限/租户/菜单）

- **严重程度**：P1（P0-A 展示层缺陷：管理员误判超管无权限，进而在角色页给 super_admin 手工加码「补救」，制造与全局旁路并存的第二套口径；不涉及越权本身）。
- **影响范围**：`itsm-frontend/src/app/(main)/admin/roles/page.tsx` 角色列表「权限数量」列。`GetRole`/`ListRoles` 后端行为正确（按 DB `role_permissions` 计数返回空数组），缺陷纯在展示口径。
- **复现步骤**：① 以租户管理员登录打开「管理 → 角色管理」；② 观察 `super_admin` 行「权限数量」列 → 修复前显示 `0`；③ 同一账号实际持有全量权限（登录会话返回 `["*"]`）——展示与生效语义背离。
- **根因**：`super_admin` 在后端是全局旁路：登录/SSO 签发返回 `["*"]`（`auth/service.go userPermissions`），DB `role_permissions` 从不为其播种权限码行（`pkg/seeder/role_permission_guard_test.go` 契约豁免）。前端 render 直接 `permissions?.length || 0`，把「DB 无权限码行」误读为「无权限」。
- **涉及代码**：仅前端 `roles/page.tsx`（新增 `permissionCountDisplay` 纯函数 + 列 render 改造）+ `role-permission-display.test.ts`（3 个新断言并入既有文件）+ `translations.ts`（zh/en 各 1 键 `roles.wildcardPermission`）。零后端/schema/迁移/路由/权限码变更。
- **修复**：权限数量单元格按角色 code 分流——`super_admin` 展示通配语义文案「全部权限（通配授权）」（如实展示全局旁路，不伪造计数）；其余角色展示真实 `role_permissions` 计数。函数为导出纯函数（单一事实源，详情弹窗/未来消费方复用）。
- **回归用例**：`permissionCountDisplay` describe 块 3 例——超管不显示 0 且命中 i18n 键、英文字典不暴露 key、其余角色/缺 code 角色按真实计数。
- **验收证据**：修复前现象=render 恒 0（无断言锁）；本 PR 前置红（中和 `if (false && roleCode === 'super_admin')` 后 2 例精确红，判别力来自本修复）；绿后置 jest 11/11 PASS（含既有 8 例无回归）；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL；`npm run type-check` 净；`npm run lint:antd` 净（存量基线内 0 新增）。
- **未闭合**：真实浏览器多租户验收（NOT_RUN，本轮未部署）；后端 `GetRole` 详情接口若未来新增「有效权限」语义需同步该口径（当前后端口径一致，无需变更）。


## QA-0385 — 配置继承未校验组织归属且并发保存覆盖版本（P1，P0-C 配置继承）

- **状态**：FIXED（待 PR 人工审查；V7.12 r152，基准 `origin/main@7df5c9312`）。
- **严重程度**：P1（P0-C「配置继承」：跨租户/不存在组织可进入继承链并让绑定其上的配置真实生效；并发保存丢更新且版本停滞）。
- **影响范围**：`POST /api/v1/domain-configs`（`SetDomainConfig` → `ConfigInheritanceService.SetConfig`）与 `GET /api/v1/domain-configs/effective`（`GetEffectiveConfig`）。涉及 `itsm-backend/internal/services/config_inheritance_service.go` 的 `SetConfig` / `buildInheritanceChain` / `getDepartmentAncestors`。
- **复现步骤**：① 建租户 A/B 的真实部门与团队（B 的部门/团队归 B）；② 以 A 身份 `POST /api/v1/domain-configs` 携带 B 的 `departmentId` 或 `teamId`（或 99999、或已软删部门 ID）→ 修复前返回 200「配置已保存」并落库；③ 以 A 身份 `GET /api/v1/domain-configs/effective?departmentId=<B 部门>` / `?teamId=<B 团队>` / `?departmentId=99999` → 修复前返回该配置，`source=department:<B 部门>` / `team:<B 团队>` / `department:99999`；④ 历史脏数据下同样命中。并发场景：两个写者读到同一版本 N 后先后保存 → 修复前后写者把版本写回 N+1 并覆盖前者值，版本不递增。
- **根因**：`SetConfig` 对 `departmentId`/`teamId` 零校验直接落库；`buildInheritanceChain` 对 `teamId` 无条件入链，`getDepartmentAncestors` 先入链再查存在性（NotFound 仅 break，悬空 ID 留在链里），导致任何传入的部门/团队 ID 都能成为配置作用域；更新路径用 `UpdateOneID(existing.ID).SetVersion(existing.Version+1)` 的读后盲写，没有版本 CAS，也没有并发创建撞唯一索引后的重试。
- **涉及代码**：仅 `itsm-backend/internal/services/config_inheritance_service.go`（新增 `validateOrgScope`、`configWriteMaxRetries`、`SetConfig` 乐观锁重试、继承链组织存在性校验）+ `itsm-backend/handlers/bpmn/domain_config_contract_test.go`（既有 fixture 改为真实部门/团队行 + 新增 4 个用例）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变（测试并入既有文件）。
- **修复**：写入口先校验 `departmentId`/`teamId` 归属当前租户且未软删（不存在/他租/已软删统一 400/4000 文案，防探测），非法 `inheritMode` 同样拒绝；解析链只纳入本租户真实存在且未软删的部门/团队（指定部门非法时团队层级一并跳过）；更新改为 `WHERE id AND tenant_id AND version` 的 CAS，影响 0 行则重读重试，创建撞唯一索引转更新，重试上限用尽返回 409 而非覆盖。
- **回归用例**：`TestSetDomainConfig_RejectsForeignOrMissingOrgScope`（5 子例：跨租部门/跨租团队/不存在部门/不存在团队/已软删部门 → 400/4000 且 0 行落库；本租正控制保存并解析到团队层级）、`TestGetEffectiveDomainConfig_ExcludesForeignOrMissingOrgFromChain`（脏配置绑定他租部门/他租团队/不存在部门均返回 `data=null`；本租正控制命中）、`TestSetConfig_ConcurrentVersionAdvanceRetriesInsteadOfOverwriting`（ent Querier 拦截器在读后注入并发版本 2 → 最终版本 3 且值为本次写入）、`TestSetConfig_ConcurrentCreateRetriesAsUpdate`（注入并发创建 → 本次保存转为更新落到版本 2）。
- **验收证据**：修复前精确红（5 子例 HTTP 200/0；链测试命中 `department:<B>`/`team:<B>`/`department:99999`；并发版本 `expected 3 actual 2`；并发创建返回唯一约束错误）；修复后定点 12/12 PASS；5 路反向注入（中和组织校验 / 中和团队存在校验 / 部门恢复先入链后查存在 / 去掉版本 CAS / 去掉唯一索引重试，均 `MATCH_COUNT=1` 可编译）各自只红对应用例；`cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL`（sha256 `e16313bbed0f...`）；`go test ./handlers/bpmn ./internal/layering ./internal/services -count=1` 全 PASS；repo-go-gate（gofumpt v0.7.0/vet/build）PASS；docs-gate `--strict` 9/9。
- **未闭合**：字段级来源解释（任务书 P0-C #5）、配置与真实业务消费者的绑定（工单流程/SLA/审批策略消费域配置）未在本切片；真实 PG 并发、Playwright E2E、场景 A–G 未执行。

## QA-0386 — 配置继承缺少字段级来源解释且无真实业务消费者（P0-C 配置继承闭环）

- **状态**：FIXED（待 PR 人工审查；V7.12 r153，基准 `origin/main@7df5c9312` + QA-0385 分支 `4abe8fda1`，未合并/未部署）。
- **严重程度**：P0-C 能力缺口（管理员只能看命中层级 `source`，无法解释每个最终字段来自哪条配置/哪个版本；域配置无真实业务消费者，配置继承无法证明实际生效）。
- **影响范围**：`GET /api/v1/domain-configs/effective`（`dto.ResolvedConfig` / `ConfigInheritanceService.GetEffectiveConfig`）与工单创建审批链路（`TicketService.CreateTicket` → `ApprovalService.TriggerApproval`）。涉及 `itsm-backend/internal/services/config_inheritance_service.go`、`itsm-backend/dto/bpmn_config_inheritance_dto.go`、`itsm-backend/handlers/bpmn/process_trigger.go`、`itsm-backend/internal/services/approval_service.go`、`itsm-backend/internal/bootstrap/app.go`、前端配置继承页/API client、Swagger 三件与 API 文档。
- **问题**：① `/domain-configs/effective` 只返回最终 `source`/`version`，`extend` 合并后无法知道单个字段来源；记录存在但 `inheritMode=inherit` 时来源语义不清；全链路未命中只返回 `data=null` 无默认值来源说明。② `ConfigInheritanceService` 仅被预览接口调用，审批策略仍只读 ProcessBinding/旧 ApprovalWorkflow，配置继承未接入任何真实工单生命周期。
- **修复 A（字段级来源解释）**：`ResolvedConfig` 新增 `fieldSources`（保留既有字段不变）：键为点分字段路径（嵌套对象展开为叶子，如 `sla.resolution`），值为 `{value, sourceScope, sourceConfigId, sourceVersion, inherited, overridden, inheritancePath}`。`override` 整段替换并移除被替换字段来源；`extend` 递归合并、只改写其声明字段的来源并标记 `overridden`；`inherit` / 停用 / 未知模式脏记录不成为来源；`inherited` 按“是否来自比查询目标更上层”判定；`inheritancePath` 为 `global → ... → 提供层` 标签链。全链路未命中保持 `data=null` 兼容契约，新增响应头 `X-Config-Source-Scope: default` / `X-Config-Default-Source: builtin`。跨租户/不存在组织已在 QA-0385 的继承链校验中排除，来源解释不会出现他租配置 ID/组织 ID/字段内容。
- **修复 B（真实业务消费链路）**：选择审批策略（已有 `approval_workflow` 配置类型与工单创建审批触发，不新建平行规则引擎）。`ApprovalService` 注入 `EffectiveConfigResolver`（生产装配 `bootstrap/app.go` 传 `ConfigInheritanceService`），在 `TriggerApproval` 中读取 `configType=approval_workflow`、`configKey=<工单类型>` 的有效配置字段 `approval_required`：`false` 跳过审批；`true` 要求审批，无可用流程时返回错误而非静默跳过；配置读取失败/字段非法时安全策略为不跳过审批、回退既有租户内流程解析（不读跨租配置）并审计原因。作用域只从认证租户与工单/申请人库内归属解析，忽略调用方传入的 `departmentId`/`teamId`。每次评估写 `audit_logs`（`resource=ticket:<id>`、`action=approval_config_evaluated`），记录决策、来源作用域、配置 ID/版本、是否继承/覆盖、继承路径与实际值。
- **兼容性**：既有 `/domain-configs/effective` 字段与 `data=null` 语义保留；新增 `fieldSources` 与未命中响应头；前端 API client/页面在保留旧字段基础上展示字段来源表；Swagger 补 `/api/v1/domain-configs/effective` 契约并重新生成三件；零 Ent Schema / Migration / 路由 / 权限码变更，零新增 `internal/services` 文件（C.6.4 / L.1 不变）。
- **回归用例**：`handlers/bpmn/domain_config_contract_test.go` 新增 `TestGetEffectiveDomainConfig_FieldSourcesExplainFullChain`（global/tenant/department/team 全链、嵌套字段、继承/覆盖/路径）、`_FieldSourcesOverrideReplacesWholeObject`、`_FieldSourcesRestoreInherit`、`_FieldSourcesExcludeDirtyConfigs`、`_FieldSourcesDoNotLeakForeignTenant`、`_MissingConfigDeclaresDefaultSource`；`internal/services/approval_service_test.go` 新增 `TestApprovalPolicy_DepartmentOverrideSkipsOnlyOwnDepartment`、`_GlobalChangePropagatesAndRestoreInherit`、`_IgnoresUntrustedScopeParamsAndForeignConfig`、`_ConfigReadErrorDoesNotSkipApproval`、`_RequireWithoutWorkflowFailsLoudly`、`TestTicketCreation_ConsumesApprovalPolicyEffectiveConfig`（真实 `TicketService.CreateTicket` → `TriggerApproval` → 审计记录来源版本）。
- **验收证据**：字段来源契约 `go test ./handlers/bpmn -run 'Test(GetEffectiveDomainConfig|SetDomainConfig|SetConfig)' -count=1 -v` PASS 18/18；审批策略与创建链路 `go test ./internal/services -run 'TestApprovalPolicy|TestTicketCreation_ConsumesApprovalPolicyEffectiveConfig|TestApprovalService_TriggerApproval|TestTriggerApproval' -count=1 -v` PASS 9/9（含表驱动 4 子例）；包级回归与静态门禁见 test-coverage-matrix r153；前端 `npx jest src/lib/api/__tests__/domain-config-api.test.ts --runInBand` 11/11 PASS、`npx tsc --noEmit` 干净。
- **未闭合**：真实 PostgreSQL 并发集成（本机无可用 PG DSN）、Playwright E2E、场景 A–L 与部署验证未执行（无部署授权）；`approval_workflow` 仅消费 `approval_required` 布尔字段，审批人/流程选择仍沿用既有 ProcessBinding/ApprovalWorkflow；工单流程绑定与 SLA 尚未消费域配置。

## QA-0388 — 审批策略硬失败被吞成半完成工单 / override 形状变化时 overridden 漏报（P1，QA-0386 合并前复核 findings）

- **状态**：FIXED（待 PR 人工审查；V7.13 r156，基准 `origin/main@95cdbdf3a`，已含 #375/#386；未合并、未部署）。
- **来源**：PR #386 的 codex review 两个未解决 findings（P1 `approval_required=true` 且无流程时 `CreateTicket` 吞掉 `TriggerApproval` 错误；P2 标量替换对象时 `overridden` 误报）。本轮独立复核确认两者均成立。
- **严重程度**：P1（配置要求必须审批却无流程时，工单已落库且通知已入箱，审批链路静默缺失，仅一条 `Warnw`；管理员看到的 `overridden` 字段与真实覆盖语义不一致）。
- **影响范围**：`itsm-backend/internal/services/ticket_service.go`（`CreateTicket`）、`itsm-backend/internal/services/approval_service.go`（`TriggerApproval`/`evaluateApprovalConfigPolicy`）、`itsm-backend/internal/services/config_inheritance_service.go`（`GetEffectiveConfig` 的 override 分支）。
- **复现**：① 全局与租户级 `approval_workflow/incident` 配置 `approval_required=true`，不建任何审批流程，调用 `TicketService.CreateTicket` → 修复前返回 200 且库里有工单、无审批记录；② 全局 override 配 `{"sla":{"resolution":60,"response":30}}`，部门 override 配 `{"sla":0}`，查询 `/domain-configs/effective` → 修复前 `fieldSources["sla"].overridden=false`。判别性测试见下，修复前精确红。
- **根因**：① `TriggerApproval` 新增 `require_without_workflow` 错误路径后，`CreateTicket` 沿用的存量 `Warnw` 吞错模式未跟进；且审批触发位于 `runCreateTicketTx` 事务提交之后，即便把错误上抛也会留下半完成工单。② override 分支用 `oldLeaves[fieldPath]` 精确键判 `hadParentValue`，而 extend 分支用 `configFieldConflicts`（含前缀匹配）；标量替换对象/对象替换标量是前缀形状冲突，override 分支漏报。
- **修复**：① 新增哨兵 `ErrApprovalRequiredWithoutWorkflow` 并让 `TriggerApproval` 以 `%w` 包装；新增只读 `PreflightApprovalRequirement`，复用 `evaluateApprovalConfigPolicy` + `resolveApprovalWorkflow`（作用域仍只取认证租户与库内业务对象），在事务前 fail-closed 返回明确业务错误；`TriggerApproval` 调用处对哨兵做竞态兜底（`Errorw` + 明确错误），其余瞬时失败仍按既有策略告警。预检不写审计，避免伪造决策记录。② override 分支改用 `configFieldConflicts`，与 extend 判定一致。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端 / Swagger 变更；零新增 `internal/services` 文件（C.6.4 棘轮不变）。
- **回归用例**：`handlers/bpmn/domain_config_contract_test.go` 新增 `_OverrideScalarReplacesObjectMarksOverridden`、`_OverrideObjectReplacesScalarMarksOverridden`；`internal/services/approval_service_test.go` 新增 `TestTicketCreation_RequireWithoutWorkflowFailsBeforePersisting`（含「预检失败库内 0 工单」事务边界断言）、`TestApprovalPolicy_RequireWithoutWorkflowErrorIsSentinel`。
- **验收证据**：修复前 4/4 精确红；修复后 4/4 绿；反向验证（中和 override 判定 / `if false &&` 中和预检 / 去掉哨兵包装，均保持可编译）4/4 精确红，`cp`+`cmp` 逐字恢复后二次正向 `go test ./handlers/bpmn ./internal/services -count=1` 全 PASS；vet/build/gofumpt 净。
- **未闭合**：真实 PostgreSQL 集成、Playwright E2E、场景 A–L 未执行（无 PG DSN / 部署授权，明确 NOT_RUN，不以 enttest SQLite 冒充）；`approval_workflow` 仍只消费 `approval_required`。

## QA-0389 — 审批链写路径 TOCTOU 跨租越权（P1，V7.16 r157 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@f8a0a40b7`；未合并、未部署）。
- **来源**：本轮九方向审计，按「同一业务动作的多条路径必须对称」横切写路径时发现；与 QA-0384（group 域写路径 TOCTOU，在途 #374）**同根因模式、不同文件**，`approval_chain_service.go` 未被 #374 或任何会话认领，为干净未认领缺陷。
- **严重程度**：P1（跨租户写越权，租户隔离红线；审批链控制审批流转，篡改可致审批绕过或被挟持）。
- **影响范围**：`itsm-backend/internal/services/approval_chain_service.go` 的 `UpdateApprovalChain` / `DeleteApprovalChain`；真实入口 `handlers/approval_chain/handler.go:150`（PUT）、`:172`（DELETE）。
- **复现**：用 `baseent.Interceptor` 拦截 `ApprovalChainQuery`，在 `Only`/`Exist` 命中目标行后把该审批链搬到他租，模拟读校验与主键写之间的 TOCTOU 窗口；修复前 `UpdateApprovalChain`/`DeleteApprovalChain` 均返回 nil（越权成功），`TestUpdateApprovalChainWriteCarriesTenantScope` / `TestDeleteApprovalChainWriteCarriesTenantScope` 精确红（「error expected but got nil」，拦截器真实 fired）。
- **根因**：`Only`/`Exist` 带 `TenantIDEQ(tenantID)` 读校验通过，但后续 `UpdateOneID(id)` / `DeleteOneID(id)` 无租户谓词；两步之间行归属可变（跨租重装 / 历史脏数据 / 并发写），使本租请求改写/删除他租审批链且 API 返回 200。
- **修复**：`UpdateOneID(id)` / `DeleteOneID(id)` 均叠加 `Where(approvalchain.TenantIDEQ(tenantID))`；`ent.IsNotFound` 与读校验同口径返回「审批链不存在」（不泄漏存在性）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增 `internal/services` 文件（C.6.4 棘轮不变）。
- **验收证据**：红前置 2/2 FAIL → 绿后置 2/2 PASS；两路反向验证（中和写谓词为恒真 `approvalchain.IDGT(0)` 保持可编译）各自精确红、另一条仍绿（判别力独立），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0；`go test ./internal/services -run ApprovalChain` PASS、`./internal/layering` PASS、vet/gofmt 净、`gate-at-head` 0 FAIL/0 WARN（388/71/173 基线一致）。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无 DSN / 部署授权，明确 NOT_RUN）；QA-0384/#374 仍待人工审批合并（唯一交付瓶颈为审批非缺功能）。

## QA-0390 — 审批工作流删除写路径 TOCTOU 跨租越权（P1，V7.17 r158 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@1a5931c9e`；未合并、未部署）。
- **来源**：本轮九方向审计，按「同一业务动作的多条路径必须对称」横切写路径时发现；与 QA-0384（group）/ QA-0389（approval_chain）**同根因模式、不同文件**，`approval_service.go` 未被任何在途 PR 或会话认领，为干净未认领缺陷。
- **严重程度**：P1（跨租户写越权，租户隔离红线；审批工作流控制工单审批流转，删除可致审批流程被破坏/绕过）。
- **影响范围**：`itsm-backend/internal/services/approval_service.go` 的 `DeleteWorkflow`；真实入口 `handlers/approval/routes.go:109`（`DELETE /api/v1/approval-workflows/:id`），经 `router/ticket_routes.go:218/228` 装配并带 `RequirePermission("approval","write")`。
- **复现**：用 `baseent.Interceptor` 拦截 `ApprovalWorkflowQuery`，在 `Only` 命中目标行后把该工作流搬到他租，模拟租户读校验与主键删除之间的 TOCTOU 窗口；修复前 `DeleteWorkflow` 返回 nil（他租工作流被本租请求删除），`TestDeleteApprovalWorkflowWriteCarriesTenantScope` 精确红（「error expected but got nil」，拦截器真实 fired）。
- **根因**：`Query().Where(IDEQ, TenantIDEQ).Only(ctx)` 读校验通过，但后续 `DeleteOneID(id)` 无租户谓词；两步之间行归属可变（跨租重装 / 历史脏数据 / 并发写），使本租请求删除他租审批工作流且 API 返回 200。同文件的 `UpdateWorkflow` 已用 `Update().Where(IDEQ, TenantIDEQ)` 收窄，唯独 Delete 遗漏（同类操作不对称）。
- **修复**：`DeleteOneID(id)` 叠加 `Where(approvalworkflow.TenantIDEQ(tenantID))`；`ent.IsNotFound` 与读校验同口径返回「workflow not found」（不泄漏存在性）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增 `internal/services` 文件（C.6.4 棘轮不变）。
- **回归用例**：`internal/services/approval_service_test.go` 并入既有文件（不新建 `_test.go`）：`TestDeleteApprovalWorkflowWriteCarriesTenantScope`（TOCTOU 越权）、`TestDeleteApprovalWorkflowSameTenantStillDeletes`（正向不误伤）、`TestDeleteApprovalWorkflowCrossTenantDenied`（跨租直删拒绝）。
- **验收证据**：红前置 1/1 FAIL（精确红）+ 对照 2/2 PASS → 绿后置 3/3 PASS；反向验证（中和写谓词为恒真 `approvalworkflow.IDGT(0)` 保持可编译）TOCTOU 用例精确红、对照仍绿，`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0；域回归、vet/gofmt、门禁、C.9、敏感扫描见本轮审计 §49。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无 DSN / 部署授权，明确 NOT_RUN）；QA-0384/#374 等历史安全修复仍待人工审批合并（唯一交付瓶颈为审批非缺功能）。

## QA-0391 — CMDB CI 标签/关联边写路径 TOCTOU 跨租越权（P1，V8.0 r159 · 用户确认启动）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@1a5931c9e`；未合并、未部署）。
- **来源**：V8.0 专项第一轮（用户 2026-12-22 确认「是的」启动）。首选切片（knowledge_service/user_service 横切）核验为**全部已收窄**（如实记录未命中），按同族判据横切扩大到 CMDB 域后命中。与 QA-0384(group)/QA-0389(approval_chain)/QA-0390(approval_workflow) 同根因不同文件。
- **严重程度**：P1（跨租户边注入，租户隔离红线）。
- **影响范围**（三个真实写点，均有生产 HTTP 入口）：
  1. `internal/services/configuration_item_service.go` `AddTagsToCI`（挂标签边）：入口 `POST /api/v1/cmdb/cis/:id/tags`（`cmdb write`）。
  2. 同文件 `RemoveTagsFromCI`（摘标签边）：入口 `DELETE /api/v1/cmdb/cis/:id/tags`。
  3. `internal/services/ticketassociationservice.go` `SetConfigurationItems` 清旧边：入口 `POST /api/v1/alerts/sources/:source/ingest`（`alert write`）→ alertpromotion promoter → 工单 CI 关联重建。
- **复现**：`baseent.Interceptor` 拦截 `ConfigurationItemQuery`，读校验命中后把 CI 搬到他租；修复前三条路径均成功（`Tags added to CI successfully` 日志 + err==nil），本租请求把标签/工单关联写进他租 CI。`TestAddTagsToCIWriteCarriesTenantScope` / `TestSetConfigurationItemsClearEdgeCarriesTenantScope` 精确红。
- **根因**：三处均「先租户谓词读校验（First/All）→ 裸 `UpdateOneID` 边写」。读校验与写入之间行归属可变（跨租重装/历史脏数据/并发写）时越权。`ticketassociationservice.go` 同文件 393 行 `linkUpdateMutation` 注释已明文要求写路径钉租户谓词——清旧边恰好违反同文件自身规范（同类操作不对称强遗漏信号）。
- **修复**：三处写叠加 `Where(configurationitem.TenantIDEQ(...))`，`ent.IsNotFound` 与读校验同口径返回 not-found（不泄漏存在性）。零 schema/迁移/路由/权限码/API 契约/前端变更；零新增 `internal/services` 文件。
- **回归用例**：并入既有测试文件（不新建 `_test.go`，C.6.4 棘轮不变）——`configuration_item_lifecycle_test.go` 3 条（TOCTOU + 同租正向 + 跨租拒绝）、`ticketassociationservice_test.go` 1 条（清边 TOCTOU）。
- **验收证据**：红前置 2 条 TOCTOU 精确红 + 对照 2 条绿 → 绿后置 4/4 PASS → 反向验证（中和为恒真 `configurationitem.IDGT(0)` 保持可编译）TOCTOU 精确红 → `cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0；全量 `internal/services` 套件、vet/gofmt、门禁见审计 §50。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无部署授权，标 BLOCKED/NOT_RUN）；#390 及历史安全 PR 仍待人工审批（瓶颈仍是审批非缺功能）。

## QA-0392 — SSO 提供方写路径 TOCTOU 跨租越权 / OIDC 登录劫持（P1 安全红线，V8.1 r161 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@1a5931c9e`；未合并、未部署）。
- **来源**：本轮九方向审计 + 独立审计代理交叉复核。按「同一业务动作的多条路径必须对称」横切 handlers 域写路径时发现；与 QA-0384(group)/QA-0389(approval_chain)/QA-0390(approval_workflow)/QA-0391(CI 边) 同根因模式、不同文件，`sso_provider_admin.go` 未被任何在途 PR 或活跃会话认领，为干净未认领缺陷。
- **严重程度**：P1 安全红线（跨租户写越权 + 身份系统接管面，危害等同 P0）。
- **影响范围**：`itsm-backend/handlers/auth/sso_provider_admin.go` 的 `UpdateProvider` / `DeleteProvider`；真实入口 `router/sso_routes.go:51-52`（`RequirePermission("sso","write")`）→ `handlers/auth/sso_handler.go:286-298/318-330`。
- **复现**：用 `baseent.Interceptor` 拦截 `SSOProviderQuery`，在 `Only` 命中目标行后把该 provider 搬到他租，模拟读校验与主键写之间的 TOCTOU 窗口；修复前 `UpdateProvider`/`DeleteProvider` 均返回 nil（越权成功），`TestSSOUpdateProviderWriteCarriesTenantScope` / `TestSSODeleteProviderWriteCarriesTenantScope` 精确红（「error expected but got nil」，拦截器真实 fired）。
- **根因**：`Query().Where(TenantIDEQ).Only` 读校验通过，但后续 `UpdateOneID(provider.ID)` / `DeleteOneID(provider.ID)` 及 `SSOIdentity.Delete(ProviderID)` 无租户谓词；两步之间行归属可变（跨租重装 / 历史脏数据 / 并发写），使本租请求改写/删除他租 SSO 提供方且 API 返回 200。issuer / client_secret 被改写等于劫持他租 OIDC 登录实现账号接管。
- **修复**：`UpdateOneID` 叠加 `Where(ssoprovider.TenantIDEQ(tenantID))`；`DeleteProvider` 事务内 `SSOIdentity.Delete()` 与 `SSOProvider.DeleteOneID()` 均叠加租户谓词；`ent.IsNotFound` 与读校验同口径返回「提供方不存在」（不泄漏存在性）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增 `internal/services` 文件（C.6.4 棘轮不变）。
- **验收证据**：红前置 2/2 FAIL → 绿后置 4/4 PASS；两路反向验证（中和写谓词为恒真 `IDGT(0)` 保持可编译）各自精确红、另一条仍绿（判别力独立），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0；`go test ./handlers/auth -count=1` PASS（4.075s）、`./internal/layering` PASS（3.585s）、vet/gofmt/diff-check 净。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无 DSN / 部署授权，明确 NOT_RUN）；另 5 组同族 P1（知识文章 / 资产 / CMDB 保存视图 / 变更 PIR / OnCall）留待后续切片；#390/#391/#374/#373/#372 待人工审批合并（唯一交付瓶颈为审批非缺功能）。

## QA-0393 — 通知偏好写路径 TOCTOU 跨租越权（P1，V8.2 r162 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@4298ec203`；未合并、未部署）。
- **来源**：本轮全量审计，`go run ./cmd/tenant-write-audit` 报出的唯一「基线外新增」无租户谓词真实写点（另一条 `root_cause_analysis_service.go:379` 为同事务刚建行回填编号的误报，已排除）。r161 声称遗留的 5 组候选（知识文章/资产/CMDB 保存视图/变更 PIR/OnCall）本轮回源码逐一核验全部安全（多为基于已读实体的写），如实记录不虚构。`preference_service.go` 未被任何在途 PR 或活跃会话认领，为干净未认领缺陷。
- **严重程度**：P1（跨租户写越权，租户隔离红线；危害低于 SSO 账号接管但同属该类）。
- **影响范围**：`itsm-backend/handlers/notification/preference_service.go` 的 `createOrUpdatePreferenceWithClient` 更新分支；真实入口 `router/common_system_routes.go:214` `POST /api/v1/notification-preferences`（`RequirePermission("notification","create")`），单条与批量共用同一实现。
- **复现**：用 `baseent.Interceptor` 拦截 `NotificationPreferenceQuery`，在 Only 命中目标行后把该偏好搬到他租，模拟读校验与主键写之间的 TOCTOU 窗口；修复前 `CreateOrUpdatePreference` 返回 nil（越权成功、HTTP 200），`TestCreateOrUpdatePreferenceWriteCarriesTenantScope` 精确红（「error expected but got nil」，拦截器真实 fired）。
- **根因**：`Where(UserID+TenantID+EventType).Only` 读校验通过，但后续 `UpdateOneID(existing.ID)` 无租户谓词；两步之间行归属可变（跨租重装 / 历史脏边 / 并发写），使本租请求改写他租用户通知偏好且 API 返回 200。强遗漏信号=同函数读校验带 TenantID，同文件 `DeletePreference`/`ResetToDefaults` 均带 `Where(TenantID)`，唯独此处裸写。
- **修复**：`UpdateOneID(existing.ID)` 叠加 `Where(TenantID(tenantID), UserID(userID))`；`ent.IsNotFound` 与读校验同口径返回「通知偏好不存在」（不泄漏存在性）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **验收证据**：红前置 1/1 FAIL → 绿后置 2/2 PASS；反向验证（中和写谓词为恒真 `IDGT(0)` 保持可编译）TOCTOU 用例精确红、同租对照仍绿（判别力独立），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0；`go test ./handlers/notification -count=1` PASS（1.143s）、`./internal/layering` PASS（3.574s）、gofumpt/vet 净。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无 DSN / 部署授权，明确 NOT_RUN）；#391/#390/#374/#373/#372 及本轮新 PR 待人工审批合并（唯一交付瓶颈为审批非缺功能）。

## QA-0394 — 知识文章发布写路径 TOCTOU 跨租越权 / 线上版本指针劫持（P1 安全红线，V8.3 r163 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@695f81061`；未合并、未部署）。
- **来源**：r161 §51 遗留候选①，r162 §52 曾以「`s.repo.Update(ctx, a)` 基于已读实体」排除——该理由只核验了在线更新（PUT）路径，遗漏了真正的发布指针路径 `publishWithPointerTx`。本轮按「同一业务动作的多条路径必须对称」横切 `repository_impl.go` 全部写函数时命中：同文件 `unpublishWithPointerTx`/`updateTx`/`TransitionReview`/`MarkReviewed`/`Delete` 均带租户谓词，唯独 `publishWithPointerTx` 裸写。与 QA-0392(SSO)/QA-0393(通知偏好) 同根因不同文件，未被任何在途 PR 或活跃会话认领。
- **严重程度**：P1 安全红线（跨租写越权 + RAG 可见面污染 + 线上版本身份劫持）。
- **影响范围**：`itsm-backend/handlers/knowledge/repository_impl.go` 的 `publishWithPointerTx`；真实入口 `router/knowledge_routes.go:23`（`POST /knowledge/articles/:id/publish`，`RequirePermission("knowledge","write")`）→ `service.SetArticlePublished` → `setPublishedWithVectorOutbox`/`repo.PublishWithPointer`。
- **复现**：用 `baseent.Interceptor` 拦截 `KnowledgeArticleQuery`，在 `Only` 命中目标行后把文章搬到他租，模拟读校验与主键写之间的 TOCTOU 窗口；修复前 `publishWithPointerTx` 返回 nil（裸 `UpdateOneID(id)` 改写他租行的 `is_published`/`published_version` 且 API 200），`TestPublishWriteCarriesTenantScope` 精确红（「error expected but got nil」，`takeover.fired` 真实命中）。
- **根因**：`Query().Where(ID, TenantID, DeletedAtIsNil).Only` 读校验通过后，`UpdateOneID(id)` 无租户谓词；两步之间行归属可变（跨租重装 / 历史脏数据 / 并发写），本租请求即改写他租文章的发布状态与线上版本指针。他租知识被发布进 RAG 可见面 = 内容注入；`published_version` 被改写 = 审计「线上是哪一版」失真。
- **修复**：`UpdateOneID(id)` 叠加 `Where(knowledgearticle.TenantID(tenantID), knowledgearticle.DeletedAtIsNil())`（与读校验完全同口径）；`ent.IsNotFound` 与 `Only` 的 `NotFoundError` 同类型同口径，404 语义一致不泄漏存在性。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增测试文件（并入既有 `published_version_pointer_test.go`，C.6.4 棘轮不变）。
- **验收证据**：红前置 1/1 FAIL（精确红，拦截器 fired，同租对照 PASS）→ 绿后置 2/2 PASS → 反向中和 `IDGT(0)` 精确红/同租对照绿 → `cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0、二次正向 PASS；`go test ./handlers/knowledge -count=1` PASS（2.642s）、`./internal/layering` PASS、gofumpt/vet/format/diff-check 净。
- **测试方法判据**：`repo.PublishWithPointer`/`setPublishedWithVectorOutbox` 均在事务内，interceptor 搬运用根 client 会撞 SQLite 事务锁（首轮假红在「拦截器自身失败」）；改直调非事务核心 `publishWithPointerTx(ctx, client, …)` 后得到有效红。TOCTOU 靶子与是否开事务无关；事务路径由 `TestPublishSameTenantStillWorks` 覆盖。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无 DSN / 部署授权，明确 NOT_RUN）；另 4 组 r161 遗留候选（资产 / CMDB 保存视图 / 变更 PIR / OnCall）留待后续，须回源码逐条核验 r162 排除理由；在途 5 PR 待人工审批合并。

## QA-0404 — 前端生产依赖 es-toolkit 高危代码注入阻断 NPM Security Audit（P0 供应链交付门禁，V8.12 r173 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@299a5e9ab`；未合并、未部署）。
- **来源**：本轮全量审计 `main` HEAD check-runs 与 `NPM Security Audit` 实际日志（`.github/workflows/security.yml:149-167`）。时间驱动的新披露 CVE，非本轮代码提交引入；与在途 #399（Trivy Gate / `http-cache-semantics@4.2.0`）同属供应链门禁红，但不同包、不同锁文件、互不冲突。
- **严重程度**：P0 商业交付供应链阻断（HIGH 代码注入 + 每条在途 PR 的安全审计门禁失败）。
- **影响范围**：`itsm-frontend/package-lock.json` 的 `node_modules/es-toolkit@1.45.1`（经 `@ant-design/charts` 等 `^1.39.3` 传递引入，生产依赖）；`npm audit --omit=dev --audit-level=high` 报 `es-toolkit >=1.26.0 <1.53.1` HIGH / GHSA-mc5p-3gj7-h877（`compat` `template` 将攻击者可控的 options 编译为可执行源码，三处注入点）。
- **复现**：`cd itsm-frontend && npm audit --registry=https://registry.npmjs.org --omit=dev --audit-level=high` 退出码 1，报告明确指向 `es-toolkit@1.45.1`。
- **修复**：仅锁文件 3 行（version / resolved / integrity）升级到 `1.53.1`（满足原 `^1.39.3` 范围，`package.json` 零变更）；npmmirror 与 npmjs 官方源 integrity 一致（sha512-VhMc6IXme…）。
- **验收证据**：`npm audit --omit=dev --audit-level=high` 退出码 0（剩 3 个 moderate，非 high）；`npm ci --legacy-peer-deps` 退出码 0 且解析 `es-toolkit@1.53.1`；`npm run type-check`、`npm run lint:antd` 均 0；前端全量 jest 与门禁结果见 audit §54.5。
- **未闭合**：`next <=15.5.28`、`semver`、`terser` 的 3 个 moderate 暂不处理（非 high、需主版本/上游升级评估）；main 的 Trivy Gate 修复在途 #399；真实部署与 Playwright E2E 需人工授权，明确 NOT_RUN。

## QA-0411 — CLI 锁文件 es-toolkit 高危代码注入阻断 Trivy Gate（P0 供应链交付门禁，V8.19 r179 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@64b493f1b`；未合并、未部署）。
- **来源**：#400 只升级了 `itsm-frontend/package-lock.json` 的 `es-toolkit`，main HEAD `Trivy Gate (High and Critical)` 仍真实 FAIL（job `158346056834`），日志指向 `es-toolkit 1.45.1 / CVE-2026-144776 / HIGH`；全仓仅剩 `itsm-cli/package-lock.json` 未修。
- **严重程度**：P0 商业交付供应链阻断（HIGH 代码注入 + main 与全部 PR 的 Trivy Gate 红灯）。
- **影响范围**：`itsm-cli/package-lock.json:310-313` `node_modules/es-toolkit@1.45.1`；`.github/workflows/security.yml:95-109` 以 `scan-type: fs`、`scan-ref: '.'` 扫描全仓锁文件，`compat.template` 会把攻击者可控 options 编译为可执行源码（GHSA-mc5p-3gj7-h877）。
- **复现**：`cd itsm-cli && npm audit --registry=https://registry.npmjs.org --omit=dev --audit-level=high` 退出码 1，报 `es-toolkit >=1.26.0 <1.53.1` HIGH；CI Trivy Gate 同步 `Total: 1 (HIGH: 1, CRITICAL: 0)`。
- **修复**：仅锁文件 3 行（version / resolved / integrity）升级到 `1.53.1`（满足上游 `^1.39.10`，package.json 零变更）；npmmirror 与 npmjs 官方源 integrity 一致。
- **验收证据**：`npm audit --omit=dev --audit-level=high` 退出码 0（`found 0 vulnerabilities`）；`npm ci --legacy-peer-deps --no-audit --ignore-scripts` 解析 `1.53.1`；`npm run typecheck`、`npm run build` 净；`npm test` 108/108 PASS；零 schema/迁移/业务代码变更。
- **未闭合**：PR #402 head（`ff3e2183e`）`Security Scan` run `51263716907` 实读 `Trivy Gate (High and Critical)` = **success**（红→绿实证）；真实部署与 Playwright E2E 需人工授权，明确 NOT_RUN。

## QA-0412 — 内置 BPMN 模板 service task 动作与 handler 支持集不一致且 lint 放行导致运行期死信（P0 商业流程闭环，V8.5 r165 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@9961890a6`；未合并、未部署）。
- **来源**：本轮九方向审计的「工单与工作流状态机」方向，逐条比对 `internal/bpmntemplates/bpmn/*.bpmn` 的 service task `action` 与 `service/bpmn/*_handler.go` 的 `switch` 支持集及 `BPMNLintService` 规则组 7；未与任何在途 PR 或活跃会话认领冲突（账本 `2026-12-22-r165-bpmn-action`）。
- **严重程度**：P0（商业交付流程闭环；内置事件/工单派单模板部署成功但服务节点执行必败，重试 8 次进 `dead_letter`，且部署期 lint 与门禁全部为绿，问题到生产执行才暴露）。
- **影响范围**：
  - `itsm-backend/internal/bpmntemplates/bpmn/incident_emergency_flow_cn.bpmn`：`auto_assign` / `escalate_to_l2` / `escalate_to_l3` / `major_incident_escalate` 四个 `incident_task` 动作均不在 `incident_handler` 支持集（`assign_incident` / `escalate_incident` 等）。
  - `itsm-backend/internal/bpmntemplates/bpmn/ticket_assignment_flow.bpmn`：`auto_assign`、`notify_assignee` / `sla_warning` 三个 `ticket_task` 动作均不在 `ticket_handler` 支持集（`assign` / `notify_handler` 等）；`Gateway_AssignResult` / `Gateway_SLA` 缺 `default` 分支，default 流还带条件表达式；`assignTicket` 成功未输出网关判据变量导致悬挂到手动分支；通知节点缺省无文案。
  - `itsm-backend/internal/services/bpmn_lint_service.go:285` 规则组 7 只校验 action 非空，不校验是否在 handler 支持集；`notification_task`/`webhook_task` 未知 action 在 `default` 静默降级（分别执行 in-app 通知 / 调 webhook）伪造成功；`service_request_task`/`notification_task`/`webhook_task` 的 `Validate` 恒返回 nil。
- **根因**：lint 维护了一份独立的 service_task_type 名单（只判非空），handler 各自维护 `switch` 动作集，模板作者凭直觉写动作名；三方无唯一事实源，模板可部署但运行期必进 default 分支。跨网关缺 default + 缺判据变量是同一模板集成测试缺口。
- **修复**：`service/bpmn/service_task_action.go` 导出唯一白名单 `SupportedServiceTaskActions()` / `IsActionBasedServiceTaskType()`（覆盖六个 action-based handler），lint 与 handler 的 `Validate`/`Execute` 错误信息共用；lint 未知 action 报 error，`generic_task` 声明非空 action 报 warning；三个 handler 补 `Validate` 与显式报错 default；修正两个模板动作与网关并升 patch 版本 `2.0.1`/`1.0.1`；`assignTicket` 输出 `assign_success=true`，通知缺省生成默认文案；更新嵌入式模板摘要锚点。零 Schema / Migration / Seed / 路由 / 权限码 / API 契约 / 前端变更。
- **回归用例**：`internal/services/bpmn_service_task_action_test.go`（未知动作 error、generic_task warning、21 个内置模板动作均受支持）；`service/bpmn/unknown_action_test.go`（notification/webhook 未知动作报错、白名单与 handler 一致）；`service/bpmn/ticket_handler_test.go`（`assign_success` 输出）；`service/bpmn/ticket_handler_notify_test.go`（缺省通知文案）。
- **验收证据**：红前置确认修复前 21 模板 lint 0 error；绿后置定向 + 全包 `./service/bpmn`、`./internal/services`、`./internal/layering` 全 PASS；反向中和 lint 动作判定与 `assign_success` 输出各精确红后 `cp`+`cmp` BYTE_IDENTICAL 恢复并复跑 PASS；vet / build / diff-check 净。
- **未闭合**：`service/bpmn/generic_handler.go` 忽略 action 恒成功使 29 个内置 `generic_task` 节点（部署/建变更/建知识/开权限/通知等）空转——已登记为下轮 QA-0413，本轮仅暴露 warning 不冒充已实现；真实 PG / Playwright E2E 与部署未执行（无 DSN / 授权，明确 NOT_RUN）。
## QA-0413 — BPMN generic_task 忽略 action 且恒返回成功（P1 流程/业务一致性，V8.6 r166 · 专项 · 基准 `origin/main@9961890a6`）

- **状态**：FIXED（待 PR 人工审查；未合并、未部署）。
- **严重程度**：P1（流程状态与业务状态系统性不一致；30 个内置模板节点可在无任何业务副作用时推进流程，且无租户/幂等/审计校验；部署类/通知类动作静默「成功」可能误导运维）。
- **影响范围**：`itsm-backend/service/bpmn/generic_handler.go`（`GenericServiceTaskHandler.Execute/Validate`）；21 个内置模板 30 个 `generic_task` 节点（盘点表见 `docs/audit/product-audit.md` §62.1）；`itsm-backend/internal/services/bpmn_lint_service.go` 未把 `generic_task` 纳入 action 必填 error 集合，`cloud_security_scan_flow.bpmn` 的 `Task_AutoScan` 缺 action 仍过部署门禁。
- **根因**：`Execute` 只读 `variables["operation"]`、恒返回 `Success:true` 并透传全部输入变量为 `OutputVars`；`Validate` 恒 nil；无 action 白名单、无真实执行器、无参数/租户校验、无结构化结果验证。
- **修复**：建立 `genericTaskActions` 注册表与 `Validate/Execute` 契约；缺 action/未知/未实现 action 显式拒绝且不推进流程；`Validate` 校验 action 白名单与 `completion_note`/`request_id` 类型；首个纵向切片 `complete_service` 复用 `ResolveTenantID`、租户隔离 SR 查询、`writableSRUpdateFor`（租户谓词 + 终态 `StatusNotIn(rejected/delivered/cancelled)` + `AddVersion(1)` CAS）写 `delivered/completed_at/completion_note`，返回结构化输出 `service_request_id/status/completed/idempotent`；`delivered` 重放幂等不改写版本/时间/备注，`delivered` 缺 `completed_at` 失败关闭，`cancelled/rejected` 拒绝复活；lint 将 `generic_task` 缺 action 纳入 error、未实现 action 报 warning；模板 `cloud_security_scan_flow.bpmn` 补显式 action 并升 `versionTag 1.0→1.1` 同步模板摘要锚点。零 schema/迁移/路由/权限码/API 契约/前端变更。
- **验收证据**：反向中和旧 handler → `go test ./service/bpmn -run TestGenericHandler_ -count=1` **FAIL 7/7** 顶层（精确红：静默成功、不写库、透传输入、无结构化输出等），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL；修复后 **PASS 7/7** 顶层（13 子用例）+ 2 个 BPMN 端到端 + `TestBPMNLint_ServiceTaskMissingActionIsError`/`TestBuiltinTemplates_Gate` PASS；受影响包全量 `go test ./service/bpmn ./internal/services ./internal/layering -count=1` PASS（7.781s / 115.764s / 4.072s）；`go build ./...` + `go vet` PASS；`gofmt`/`git diff --check` 净；产品/文档/静态门禁见本轮交付摘要。
- **未闭合**：其余 29 个 `generic_task` action 未实现（现均显式拒绝，不伪造成功），需后续按 B（通知/知识/工具）→ D（发布/交付外部适配器+HITL+幂等审计）分片补齐；`cloud_security_scan` 缺真实扫描 worker；真实 PostgreSQL 并发/回放与浏览器 E2E、外部系统集成 **BLOCKED / NOT_RUN**（无 DSN/部署授权/外部环境）。

## QA-0417 — 已终结工单因异步 workflow.start 迟到命令补建 running 实例与遗留待办（P0 异步业务一致性，V10.1 · 基准 `origin/main@d85f0fc19`）

- **状态**：FIXED（已合并 #418，`27e4e2b03`；未部署）。
- **来源**：`output/v10.1-production-acceptance-2026-12-25.md` §4 在隔离生产容器（基线 `71b16ce19`）两轮独立实测发现。PR #417 已修复同族 `service_request` 终态延迟起流并合入 `d85f0fc19`，但 `ticket` 分支未封闭；本轮回源码复核 `d85f0fc19` 确认缺陷仍在。
- **严重程度**：P0（业务状态与工作流实例分叉，产生不可消除的非法活跃待办）。
- **影响范围**：`itsm-backend/internal/services/workflow_start_command_handler.go` `Handle` 的 `case "ticket"`；生产链路 `internal/services/ticket_service.go:413`（建单同事务投 `workflow.start`）→ `commandbus` 异步 Worker → `WorkflowStartCommandHandler.Handle` → `TriggerProcess`。
- **复现**：`TestWorkflowStart_TicketTerminalStatusSkipsLateCommand` 在 `ticket_general_flow` 已部署的隔离租户中先建 `new` 状态工单与 `workflow.start` 命令，再将工单置 `closed`/`cancelled` 后消费命令；红前置 `closed` 即 FAIL（`Should be empty, but was [2 个 TriggerProcess 请求]`），命令重放产生重复起流。真实生产容器中工单 1 关闭于 `23:45:04.247`、实例 id=1 创建于 `23:45:07.220` 且 `running`（遗留 `Activity_Assign` 待办）。
- **根因**：`case "ticket"` 按租户+未删读取工单后直接解析流程并调用 `TriggerProcess`，未重验 `ticket_status` 是否已进入 `common.ticketStatusTransitions` 的终态（出边为空的 `closed`/`cancelled`）；建单与消费之间状态可变（TOCTOU），消费侧无终态闸。与 `case "problem"` 的 `if item.Status == "closed" { return nil }` 及 PR #417 对 `service_request` 的终态闸不对称。
- **修复**：在 `case "ticket"` 读取工单后按 `common.TicketStatusClosed` / `common.TicketStatusCancelled` 记录 `workflow start obsolete` 并 `return nil`；保留租户谓词、流程选路、幂等与正向起流语义。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **回归用例**：并入既有 `workflow_start_command_handler_ticket_test.go`（C.6.4 棘轮不新增测试文件）；覆盖 `closed`/`cancelled` 终态、重复消费幂等、跨租户命令拒绝、零 `ProcessTask` 副作用与非终态正向对照。
- **验收证据**：红前置精确红（2 个 TriggerProcess 请求）→ 绿后置 PASS → 反向中和（可编译 `case common.TicketStatusRejected:`）精确红 + `cp`+`cmp` BYTE_IDENTICAL 恢复；详见 `docs/quality/test-coverage-matrix.md` r1018 执行记录。
- **未闭合**：`incident` / `change` / `release` 聚合的同类终态迟到起流尚未逐一复现，记为观察风险；真实 PG 与生产容器黄金路径复验 NOT_RUN（本轮未获部署授权，不伪造）。

## QA-0418 — 普通变更申请人提交时自动完成风险评估（P0）

基线 `27e4e2b03`。#408 允许业务操作认领前置作业，#410 保留申请人推进路径，#412 将提交与签批分开，但提交和审批仍可直接推进评估。旧测试要求提交后评估任务为 completed。

普通变更提交时刷新独立评估候选人。评估人须为同租户活跃用户，具有变更审批权限且不是创建人。评估人从审批中心领取并完成评估，评审人从变更单审批。没有合格候选人时，管理员需为其他用户配置变更审批权限。起流命令尚未完成时禁止直接审批。问题登记、分类、调查保留原路径。

本轮只读盘点本地历史记录，无存量改写。历史已完成任务由业务负责人核对审计记录并决定是否复评。待主干复验，详见测试矩阵 QA-0418。

## QA-0419 — 业务终态与异步 workflow.start 并发提交仍补建流程实例（P0 异步业务一致性，V10.1 · 基准 `origin/main@afd48a573`）

- **状态**：FIXED（PR #420 已合并 `b9aac9df7`；未部署）。
- **严重程度**：P0（业务终态与流程实例分叉，产生非法活跃待办）。
- **影响范围**：`itsm-backend/internal/services/workflow_start_command_handler.go`（`WorkflowStartCommandHandler.Handle` → `TriggerProcess` / `CustomProcessEngine.StartProcessWithVersion`）；ticket / service_request / problem 三类业务终态。
- **复现**：`TestWorkflowStart_TerminalCommitDuringConsumption_BlockedAtInstanceCreation` 在真实 `enttest` + `ProcessTriggerService` + `CustomProcessEngine` + `WorkflowStartCommandHandler.Handle` 链路中，于消费侧读取 `new` 工单快照后由查询拦截器同步提交 `closed`；修复前 FAIL（`Should be zero, but was 1`，业务已关闭仍补建 1 条 `ProcessInstance`）。
- **根因**：终态闸只在 `Handle` 快速路径校验一次，而 `ProcessInstance.Create` 在另一事务内执行，两者之间缺少与实例创建同事务的权威终态重验（TOCTOU）。
- **修复**：抽出 `terminalBusinessStart` 作为唯一终态谓词（ticket `closed/cancelled`、service_request `delivered/cancelled/rejected`、problem `closed`）；在 `ProcessInstance.Create` 上挂事务级守卫 `registerTerminalWorkflowStartGuard`，仅拦截 `OpCreate` 并用事务内 client 重验终态，命中 `errTerminalBusinessWorkflow` 由 `Handle` 按过期命令幂等丢弃；`sync.Map` 按 `*ent.Client` 只注册一次。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **验收证据**：红前置 FAIL（1 条实例）→ 绿后置 PASS（零实例/零待办、非终态正向闭环、同步屏障并发、引擎内部回写不误拦）；反向中和可编译精确红 + `cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL`；既有 QA-0417 与路由回归 11 子例 PASS；包级 `go test ./internal/services ./internal/layering -count=1` PASS（111.708s / 3.930s）；静态与门禁 PASS；详见 `docs/quality/test-coverage-matrix.md` r103。
- **未闭合**：真实 PostgreSQL 下两事务并发锁序、生产容器浏览器验收 NOT_RUN；真实部署/发布 BLOCKED（无授权）。

## QA-0420 — incident / change / release 终态后迟到 workflow.start 仍补建流程实例（P0 异步业务一致性，V10.2 · 基准 `origin/main@b9aac9df7`）

- **状态**：FIXED（PR #421 已合并 `f6103a902`；未部署）。
- **严重程度**：P0（六域异步业务事务一致性缺口，终态记录仍可能出现 `running` 实例与遗留待办）。
- **影响范围**：`itsm-backend/internal/services/workflow_start_command_handler.go` 的 `terminalBusinessStart` 与 `registerTerminalWorkflowStartGuard`；`incident`（`closed`/`cancelled`）、`change`（`rejected`/`cancelled`/`closed`/`completed`/`rolled_back`）、`release`（`completed`/`cancelled`/`rolled_back`）终态。
- **复现**：`TestWorkflowStart_RemainingAggregatesTerminalStatusSkipsLateCommand` 在部署可执行 Start→End BPMN 的隔离租户中，消费 `incident status=closed` 的迟到 `workflow.start`；修复前 FAIL（`Should be zero, but was 1`，补建 1 条 `ProcessInstance`）。同步屏障用例在消费侧读后立即提交 `release completed`，修复前同样可补建实例。
- **根因**：#420 的单一终态谓词仅覆盖 ticket / service_request / problem，`incident` / `change` / `release` 在 `Handle` 快速路径与 `ProcessInstance.Create` 事务级守卫两处均被放行；三域均在创建同事务投递 `workflow.start`，延迟或并发消费可绕过终态。
- **修复**：仅扩展 `terminalBusinessStart` 单一谓词，按现有状态机终态补齐三域集合，所有查询保留 `TenantIDEQ`，事务级守卫自动继承；不新增机制。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更，零新增 `_test.go`。
- **验收证据**：红前置 FAIL（1 条实例）→ 绿后置 PASS（三域 10 个终态全部丢弃、重放幂等、跨租户拒绝、零遗留待办、三域非终态正向推进至 `completed`、并发同步屏障被拦截）；反向中和（三 case 改为 `*_disabled`）精确红 + `cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL`；包级 `go test ./internal/services ./internal/layering -count=1` PASS（103.365s / 3.959s）；静态/门禁 PASS；详见 `docs/quality/test-coverage-matrix.md` r104。
- **未闭合**：真实 PostgreSQL 三域并发事务锁序、生产容器浏览器验收 NOT_RUN；真实部署/发布 BLOCKED（无授权）。

## QA-0422 — incident_task 服务任务绕过事件状态机并复活终态事件（P0 流程闭环/业务一致性，V10.3 · 基准 `origin/main@f6103a902`）

- **状态**：FIXED（PR #422 已合并 `11f11ef4b`；未部署）。
- **来源**：P0「服务任务内置模板逐个验证真实业务后置条件」；复核内置 `incident_emergency_flow.bpmn` / `incident_emergency_flow_cn.bpmn` 的 `assign_incident` / `escalate_incident` 服务任务与 `service/bpmn/incident_handler.go` 全部 `incident_task` 动作。
- **严重程度**：P0（已关闭/已取消事件可被内置/已运行流程服务任务复活；非法状态迁移、跨租/停用处理人与并发静默覆盖会破坏业务事实）。
- **影响范围**：`itsm-backend/service/bpmn/incident_handler.go` 的 `assign_incident` / `escalate_incident` / `resolve_incident` / `close_incident` / `update_incident` / `acknowledge_incident` / `categorize_incident` 及公共读取/更新路径；新增回归 `itsm-backend/service/bpmn/incident_handler_transition_test.go`；变更分片 `.changes/unreleased/cl-20261225-d1aafcae.yaml`。
- **根因**：所有动作先按 ID 读取（未过滤软删除），随后用 `UpdateOneID().Save` 直接写状态/字段：未调用 `common.IsValidIncidentStatusTransition`，`closed`/`cancelled` 可被改写为 `assigned`/`escalated`/`resolved`/`closed`/`triaged`/`acknowledged`；`update_incident` 接受任意状态字符串并可绕过专用生命周期直接写 `resolved`/`closed` 或从 `resolved` 改状态；`assign_incident` 不校验处理人存在、同租户且启用；写入无条件、不递增 `version`，并发时静默覆盖。
- **修复**：新增 `getWritableIncidentByIDWithTenant`（租户 + 软删除 + 终态 `closed`/`cancelled` 拒绝）与 `validateIncidentStatusTransition` / `updateIncidentWithCAS`；所有状态写入统一走 `common.IsValidIncidentStatusTransition` / `common.StatusValueAllowed`；分配/升级/分类对非法目标迁移保留原状态（字段更新主后置条件仍生效，绝不改坏状态机）；升级级别必须严格递增且 `resolved` 禁止服务任务升级；通用更新禁止直接写 `resolved`/`closed`，也禁止绕过重新打开生命周期从 `resolved` 改状态；处理人校验同租户启用用户；写入带租户 + 软删 + `version` CAS 并递增版本；解决/关闭/确认对已处于目标状态做幂等 no-op，不改写时间戳和版本。
- **回归用例**：`TestIncidentServiceTask_TerminalIncidentIsNotWritable`（`closed`/`cancelled` 终态 × 8 类动作拒绝 + 零写入，`cancelled` 重复 close 拒绝、`closed` 重复 close 幂等）、`TestIncidentServiceTask_StatusMachineGuard`（非法迁移拒绝、合法迁移/版本递增/时间戳落库、非法附带迁移保留状态）、`TestIncidentServiceTask_AssignValidatesAssignee`（跨租/停用/不存在处理人拒绝）、`TestIncidentServiceTask_SoftDeletedIncidentRejected`（软删除拒绝）。
- **验收证据**：修复前 `GOFLAGS=-p=1 GOMAXPROCS=2 go test ./service/bpmn -run 'TestIncidentServiceTask_' -count=1` 红（终态动作未报错、非法状态被接受）；修复后 PASS；包级 `GOFLAGS=-p=1 GOMAXPROCS=2 go test ./service/bpmn -count=1` PASS（9.769s）；`go test ./internal/layering -count=1` PASS（7.176s）；`go build ./...`、`go vet ./service/bpmn`、`staticcheck ./service/bpmn` PASS；`gofmt`/`git diff --check` 净；C.9 validate PASS；PR #422 CI 全部通过（Go Security Scan 非必需 skipped，0 FAIL）；详见 `docs/quality/test-coverage-matrix.md` r105。
- **未闭合**：`change_task` 的 `notify_stakeholders` 假成功与变更状态机/CAS 缺口仍未处理（后续轮次）；真实 PostgreSQL 并发、浏览器 E2E、生产容器验收 NOT_RUN；正式部署/发布 BLOCKED（无授权）。

## QA-0421 — 生产后端将可选 LLM_API_KEY 误设为致命启动依赖（P1 开源可用性与能力申报，V11.0 RC · 基准 `origin/main@f6103a902`）

- **状态**：FIXED（PR #423 已合并 `67175919a`；未部署）。
- **影响范围**：`itsm-backend/internal/bootstrap/app.go`（`log.Fatalf("LLM API Key 未配置...")`）、`itsm-backend/router/router.go`（`SetLLMConfigured`）；`config.yaml` / `config.yaml.example` 注释。
- **复现与根因**：独立真实 PG17 + Redis 下以生产 env + 空 LLM key 启动 `f6103a902` 二进制，`EXIT_CODE=1`；可选 AI 增强凭据被当成核心 ITSM 启动硬约束，且占位符密钥/仅设 endpoint 时 `/api/v1/capabilities` 可能谎报已配置。
- **修复**：`llmStartupDegraded` 接真实启动点，生产未配置 LLM 记 Error 级降级说明并继续启动；`SetLLMConfigured` 收紧为 `!common.IsPlaceholderSecret(cfg.APIKey)`（local provider 看非空 endpoint），`ai.health.ok=false` 与 `degradedReason` 如实申报。
- **验收证据**：同隔离 PG17+Redis 绿后置核心 health/login/tickets/version 200、`/capabilities` 如实降级；反向重注入 `log.Fatalf` 精确 EXIT_CODE=1 + `cp`+`cmp` BYTE_IDENTICAL；bootstrap/router/layering PASS；详见 `output/v11.0-rc-delivery-readiness-2026-12-25.md`。
- **未闭合**：`67175919a` 完整生产容器镜像复验 NOT_RUN；正式部署/发布 BLOCKED（无授权）。

## QA-0423 — change_task 服务任务绕过变更状态机并跨租 TOCTOU 写入（P0 流程闭环/业务一致性，V11.0 RC · 基准 `origin/main@0fda1c467`）

- **状态**：FIXED（已合并 #426，`a329cb185`；未部署）。
- **来源**：QA-0422 台账「未闭合」明示 `change_task` 的变更状态机/CAS 缺口；本轮回源码复核 `itsm-backend/service/bpmn/change_handler.go` 确认缺陷仍在，且不与在途 PR #422/#424 或活跃认领冲突。
- **严重程度**：P0（已驳回/已取消/已关闭变更可被 BPMN 服务任务复活或改写；非法状态迁移破坏 ITIL 生命周期；读校验与裸主键写之间存在跨租 TOCTOU 窗口；软删除变更可被写回）。
- **影响范围**：`itsm-backend/service/bpmn/change_handler.go` 的 `update_change` / `approve_change` / `reject_change` / `schedule_change` / `implement_change` / `verify_change` / `close_change` / `assess_risk`；回归并入既有 `change_status_vocabulary_test.go`（零新增 `_test.go`，C.6.4 棘轮不变）；Changie 分片 `.changes/unreleased/cl-20261225-0423a1b2.yaml`。
- **根因**：`getChangeByIDWithTenant` 仅按 ID + TenantID 读（未过滤 `deleted_at`），所有写入用裸 `UpdateOneID(changeID).Save`，不调用 `dto.IsValidChangeStatusTransition` / `common.StatusValueAllowed`；不接受 `rejected`/`cancelled`/`closed` 终态约束；读校验后行迁往他租或状态并发漂移时静默跨租/覆盖写。
- **修复**：读路径叠加 `DeletedAtIsNil` 与租户正数校验；新增 `isTerminalChangeStatus`（对齐 `dto.ChangeBaseTransitions` 空出边）、`isArchivedChangeStatus`、`getWritableChangeByIDWithTenant`、`validateChangeStatusTransition`（状态机单一事实源 + CHECK 词表）与 `updateChangeWithCAS`（`Where(ID, TenantID, DeletedAtIsNil, StatusEQ(读时状态))`）；全部写动作统一经上述守卫；`approve_change` 对已处于 `pending`/`submitted` 做幂等 no-op。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **回归用例**：并入 `change_status_vocabulary_test.go`，覆盖 3 类终态 × 8 动作零写入、12 条非法迁移拒绝、10 条合法迁移正向、3 动作跨租 TOCTOU 拦截器、软删除拒绝，并校准原有 2 个用例的合法源状态（保留词表与 action→status 映射不变量）。
- **验收证据**：红前置原始生产代码跑判别用例 42 子例 FAIL（终态复活/非法迁移/TOCTOU/软删）→ 绿后置相关用例及 `./service/bpmn`、`./internal/layering` 全 PASS；三路可编译反向中和（终态判定 4 FAIL、状态机判定 13 FAIL、租户/软删 CAS 谓词 3 FAIL）逐次 `cp`+`cmp` BYTE_IDENTICAL 恢复；gofumpt / go vet / git diff --check / gate-at-head 0 FAIL 0 WARN / docs-gate 9/9 PASS；详见 `docs/quality/test-coverage-matrix.md` r106。
- **未闭合**：`change_task` 中 `notify_stakeholders` 仍只记日志未真实发通知（与 QA-0422 同族观察项，本轮未扩面伪修）；真实 PostgreSQL 并发、浏览器 E2E、生产容器验收 NOT_RUN；正式部署/发布 BLOCKED（无授权）。

## QA-0430 — PostgreSQL 迟到起流与任务完成、终止锁冲突（P0，CLOSED_VERIFIED · 修复 PR #424）

- **状态**：CLOSED_VERIFIED（2026-12-30 V18.2 台账真实性复核：修复代码、主干合并、真实 PostgreSQL 回归三者齐备）。
- 复现于 a329cb185 基线及 #424 原分支。普通终态查询可读到并发写入前的状态。另在终止锁住实例后，完成任务先写任务再更新实例，与取消待办形成死锁，PG17 实报 40P01。
- 事务级起流守卫锁定同租户业务行。完成任务及事务内置作业认领先锁同租户流程实例，再更新任务，等待后复核实例状态。正常完成与人工终止保持不同结果。
- 详细锁矩阵、边界和反向验证见 [V10.5 验收记录](v105-workflow-consistency.md)。V10.4 报告曾标 QA-0422，台账该号归事件任务 #422。
- **修复与主干合并**：`f1dfdf568`（完成任务前锁定同租户实例，避免与人工终止死锁），经 PR #424 合并为 `6d03bcb14`；`git merge-base --is-ancestor 6d03bcb14 origin/main` 核验在主干历史。核心改动：`internal/services/workflow_start_command_handler.go` 与 `bpmn_approval_bridge_service.go` 的终态重验改为 `SELECT … FOR UPDATE`。
- **回归测试**：真实 PostgreSQL 守卫 `itsm-backend/integration/v104_consistency_postgres_test.go::TestV104_P0A_TerminalCommitDuringWorkflowStartGuard_RealPG`（经 `scripts/ci/v104-consistency.sh` 接入 CI Test 作业），以 `pg_blocking_pids` 实证终结事务与起流事务在业务行上互斥。
- **真实 PostgreSQL 验收（2026-12-30 V18.2 复核）**：隔离库 `itsm_v104_v182_audit`（库名前缀 `itsm_v104_` 为守卫硬要求，不满足则 fail-closed 拒连），**23 个子场景全 PASS**——6 域（ticket/service_request/problem/incident/change/release）各覆盖 commit/rollback/start_first，ticket 额外覆盖 terminate_first/complete_first 两个死锁场景。

## QA-0432 — 备份恢复演练把恢复失败降级为警告并报告虚假 PASSED（P0 恢复能力真实性，V12.0 · 基准 `origin/main@7d6aa3012`）

- **状态**：FIXED（已合并 #430，`bf328f92d`；未部署）。
- **来源**：V12.0 专项 §19 指定优先核实「P0：备份恢复假成功」。基准 SHA `7d6aa3012` 即任务书给定的历史审查基线，说明该发现至今未被修复；台账中无同类条目（QA-0414 为 CMDB 类），`scripts/prod-restore-drill.sh` 与 `scripts/prod-backup.sh` 无活跃会话认领（`2026-12-12-restore-integrity-1` 账本已不存在，`2026-11-28-false-success-restore-4` 认领的是 `prod-post-deploy-verify.sh`）。
- **严重程度**：P0（备份是交付底线能力；恢复演练报 PASSED 会让运维在备份已损坏、恢复已中断的情况下得到虚假安全感，直接影响「数据可恢复」这一商业交付门禁项）。
- **影响范围**：`scripts/prod-restore-drill.sh`（恢复执行 + 断言 + PASS 判定）、`scripts/prod-backup.sh`（备份产物元数据）；新增 `scripts/prod-backup-lib.sh`（共享判定库）、`scripts/prod-restore-drill.test.sh`（判定层反向注入）、`scripts/prod-restore-drill.e2e.sh`（真实 PG 端到端反向注入）。
- **根因（四处独立缺陷）**：①恢复错误被显式降级——`docker exec ... psql -f /tmp/drill.sql > /dev/null 2>&1 || log_warn "restore emitted errors..."`，且 psql 未启用 `ON_ERROR_STOP`（默认遇错继续执行剩余语句并最终返回 0），任何 SQL 错误都不影响最终判定；②断言死代码——`FAIL=0` 配合管道内 `exit 1`，`while` 在子 shell 中执行，`exit` 只退子 shell，外层 `FAIL` 恒为 0（源码注释显示作者已察觉该问题，但只补了 users/roles 二次断言）；③断言覆盖不足——`tickets`/`incidents`/`changes`/`problems` 查了行数却从不断言，恢复目标表为空照样 PASSED，且结构完整性（索引/约束/序列）与业务关联完整性（孤儿记录）完全不校验；④并发不安全——演练库名与临时 SQL 文件用秒级时间戳（`itsm_drill_<TS>` / `.drill_<TS>.sql`），同秒启动的两个演练互相撞库撞文件，结论不可信。产物侧无 Manifest（缺 Git SHA / 版本 / PG 版本 / Schema 版本 / 文件 SHA-256 / 关键表行数），恢复时无法判断「恢复的是不是期望的那个版本」。
- **修复**：判定逻辑抽到 `scripts/prod-backup-lib.sh`（可注入执行器的纯判定函数，失败原因累积到全局数组，由调用方统一影响退出码，消除管道子 shell 死代码）；恢复改用 `psql -v ON_ERROR_STOP=1 -1`（首个错误即中止 + 单事务保证失败不留半恢复残留）；断言扩为「关键表存在性 + users/roles 非零基线 + 索引/约束/序列结构完整性 + 跨表孤儿记录为 0」四层，全部失败一律 `exit 1` 且禁止输出 PASSED；演练标识改为 PID+纳秒+随机串（并发安全）；`prod-backup.sh` 生成同名 `.manifest`（Git SHA / 产品版本 / PG 版本 / Schema 版本 / 备份时间 / 一致性快照说明 / 文件 SHA-256 / 字节数 / 关键业务表行数 / 关联完整性摘要），剪枝时同步删除 manifest。
- **回归用例**：`scripts/prod-restore-drill.test.sh` 13 例（判定层确定性注入：表缺失 / 查询失败 / 空表 / 结构缺失 / 孤儿记录 / psql 非零退出 / 并发标识唯一性 / Manifest 字段完整性与 SHA-256 真实性，含「断言不是恒失败」的反向验证）；`scripts/prod-restore-drill.e2e.sh` 11 例（真实 PostgreSQL 17 容器：基线恢复成功 / 损坏备份 / 关键表缺失 / 非法 SQL / 恢复中途失败 / 无索引约束序列 / users-roles 为空 / 三个演练并发且临时库零残留）。
- **验收证据**：判定层 13/13 PASS、端到端 11/11 PASS（真实 PG17 `pgvector/pgvector:pg17`，独立容器 `v12-restore-pg` + 独立库，16 张关键表 + 22 索引 + 28 约束 + 17 序列的真实 schema）；三路反向验证精确命中——摘掉 `ON_ERROR_STOP` → 含非法 SQL 的备份恢复变 EXIT=0 且输出 `RESTORE DRILL PASSED`（精确复现旧假成功）、中和全部断言 → 缺表备份同样变 EXIT=0 且 `tickets: (missing)` 被忽略（证明断言是判定唯一来源）、摘掉表存在性断言 → 仍 FAIL（多重防线生效）；修复版缺表场景给出可行动原因（`missing tables after restore: tickets` / `tables present in manifest but not queryable after restore:tickets`）而非静默退出。
- **真实 prod 库复验（第二轮）**：从运行中的 prod 库（186 张表 / 761 索引 / 387 约束 / 23 序列）做只读备份 → 隔离容器恢复 → **恢复演练 PASS（exit 0）**，断言全绿：users=19 / roles=60 / tenants=3 / tickets=30 / incidents=2 / problems=3 / changes=4 / process_instances=34 / process_tasks=48 / sla_states=32 / operational_commands=371 / configuration_items=2，孤儿记录 0。恢复库与源库 admin 密码哈希逐字一致（`$2a$10$elkjZwds7GjBw`），证明恢复的是同一份数据。
- **恢复后启动独立应用实例（任务书 §3 目标 6-7，已执行）**：用**真实生产镜像** `itsm-backend:r112base-7d6aa3012`（基准同 SHA）启动独立容器连恢复库 → `Up (healthy)`，`tenant_guard` 扫描 186 张表通过；`/api/v1/health` 200、`/api/v1/readyz` 200；**登录 200**（super_admin，`permissions:["*"]`）；工单查询 200（30 条）、流程实例查询 200（34 个，含 running/terminated 真实状态）、CMDB 查询 200（2 个 CI，真实路径是 `/configuration-items`，`/cmdb/configuration-items` 为不存在的臆想别名）；**新增业务操作成功**（POST /tickets → 200，工单 id=31 / TKT-202612-000028），DB 侧逐字核对落库，审计日志完整（user_action/create/tickets/200），**源生产库零污染**（同名工单 count=0）。
- **本轮发现并修复的自身缺陷**：断言清单最初用了臆想表名 `cmdb_configuration_items` 与 `ticket_cc`（真实为 `configuration_items` / `ticket_ccs`，均复数形式）—— 在真实 prod 库上首次演练即被自身的存在性断言抓出（`missing tables after restore: cmdb_configuration_items`）。这是断言「宁可误报不可漏报」的直接体现；若当时用简化测试库则会静默通过。已按真实 prod schema 逐一核对 17 张关键表并同步修正测试夹具。
- **未闭合**：RTO/RPO 在真实数据量下的测量（本次恢复耗时已记录但未做基线对比）；`scripts/backup.sh`（旧版备份脚本）未纳入本轮（本轮为隔离测试库，16 表简化 schema）；恢复后**启动独立应用实例**并执行登录/工单查询/流程查询/CMDB 查询与新增业务操作 NOT_RUN（任务书 §3 目标 6-7）；RTO/RPO 指标尚未在真实数据量下测量；`scripts/backup.sh`（旧版备份脚本）未纳入本轮改动范围；正式部署/发布 BLOCKED（无授权）。

## QA-0431 — 发布终结后残留活动流程及待办（P0，CLOSED_VERIFIED · 修复 PR #429）

- **状态**：CLOSED_VERIFIED（2026-12-30 V18.2 台账真实性复核）。
- 主干 7d6aa3012 已包含同事务终结与 Worker 回写保护。PostgreSQL 15 项通过，隔离生产镜像 5 张单据在 Worker 重启后均为 0 活动任务、0 活动命令，每实例一条终止审计。L1 串行复跑通过。详见[锁矩阵和回归契约](v106-release-lifecycle.md)及 [PR 验收记录](https://github.com/heidsoft/itsm/pull/429)。
- **修复与主干合并**：`7d6aa3012`（同事务终止取消、拒绝和回滚发布的活动流程并隔离失租回写），PR #429 合并即该提交；`git merge-base --is-ancestor 7d6aa3012 origin/main` 核验在主干历史。
- **回归测试与 CI 接线**：`itsm-backend/internal/services/release_approval_test.go::TestReleaseLifecyclePostgres`（A–L、CAS 等 15 子场景），经 `scripts/ci/release-lifecycle.sh` 接入 `backend-ci.yml` 的 Test 作业（独立库 `itsm_v106_pg`，先跑 `--self-test` 再跑主体；缺 DSN / SKIP / 缺子项一律失败）。
- **真实 PostgreSQL 验收（2026-12-30 V18.2 复核）**：隔离库 `itsm_v106_v182_audit`（库名前缀 `itsm_v106_` 为守卫硬要求），**15 子场景全 PASS**（A/B/G/H 取消与重放、C/D/E 锁等待与终态、F Worker 认领与失租、I/J/K 审计回滚与租户隔离、L_reject/L_rollback/L_complete、CAS 同状态编辑冲突）；C/D/E/F/CAS 用独立连接 `application_name` 与 `pg_blocking_pids` 实证等待边。
- **主干 CI 证据**：测试矩阵引用的主干 Test 运行 `51871026255`（head=`7d6aa3012`）结论 **success**。
- **证据边界（如实记录）**：原台账提及的「专项浏览器拒绝、批准后回滚通过」在仓库内**无独立归档的浏览器证据文件**（`docs/quality/v106-release-lifecycle.md` 只记录锁矩阵与测试契约，前端仅有 `itsm-frontend/tests/e2e/releases.spec.ts` 覆盖发布创建/列表/编辑，不覆盖本次的终结流程浏览器路径）。该项按 NOT_RUN 记录，不作为 CLOSED_VERIFIED 的支撑；CLOSED_VERIFIED 依据为上述真实 PostgreSQL 回归 + 主干 CI 绿。

## QA-0433 — 创建发布要求手填编号，落库时却被自动编号覆盖（P1，CLOSED_VERIFIED · 修复 PR #431）

- **状态**：CLOSED_VERIFIED（2026-12-30 V18.2 台账真实性复核）。
- 在 7d6aa3012 的生产镜像上，只有标题的创建请求返回 HTTP 400、业务码 1001。手填编号则创建成功，但列表显示按发布 ID 生成的编号。创建表单与请求 DTO 误将兼容字段设为必填。保留既有事务内发号逻辑，表单改为只读，旧客户端仍可传入编号。既有号码无需迁移。
- **修复与主干合并**：`6732c0c12`（创建时使用系统编号并核对列表刷新和编辑回读），PR #431 合并即该提交；`git merge-base --is-ancestor 6732c0c12 origin/main` 核验在主干历史。
- **回归测试**：`itsm-backend/handlers/release/handler_contract_test.go::TestCreateReleaseNumberContract`——省略编号与携带旧编号（`releaseNumber=legacy`）两种请求均返回 200 且响应为服务端编号 `REL-20261226-000007`；仅编号无标题返回 400 且不进入 service；`itsm-backend/internal/services/release_number_test.go::TestReleaseNumberIsIDDerivedAndUnique` 校验编号由 ID 派生且唯一。
- **前端形态**：`itsm-frontend/src/components/release/ReleaseForm.tsx` 的「发布编号」输入框为 `readOnly`，新建时显示「创建后由系统自动生成」，编辑时回显服务端编号（页面不发送编号）。
- **浏览器 E2E**：`itsm-frontend/tests/e2e/releases.spec.ts`（发布创建与刷新后查看、列表查看/编辑进入各自页面）存在于主干。

## QA-0434 — 升级把已解决工单隐式重开却不复活权威 SLA，工单永久退出逾期分母（P1，V11.0 · 基准 `origin/main@7d6aa3012`）

- **编号说明**：本项最初登记为 QA-0433，与同期开放 PR #431（创建发布自动发号）撞号，2026-12-26 按「先占先得」让号改为 QA-0434；提交 `c91d45785` 的信息仍写旧号，以本台账为准。
- **状态**：**CLOSED_VERIFIED**（2026-12-26，V13.0 G0 主干镜像验收；实现修复（PR #432）+ 必要测试 + 合并主干（`ee8ad9085`）+ 同版本专项验收均完成，见下「主干验收」）。

- **严重程度**：P1（业务事实失真 + SLA 契约失效：不越权、不崩服务，但逾期看板、SLA 达成率与下一次解决的幂等判断全部基于错误的已收口状态，且没有任何告警）。
- **影响范围**：`POST /api/v1/tickets/:id/escalate`（`handlers/ticket/service.go:530` → `handlers/ticket/repository_impl.go:605`）。升级固定写 `status=in_progress`，而仓储层 `repository/ticket/repository_impl.go:318` 对 `in_progress` 一律 `ClearResolvedAt().ClearClosedAt()`，因此对 `resolved` 工单而言**升级本身就是一次重开**；但只有 `PUT /tickets/:id`（`service.go:342`）、`PUT /tickets/:id/status`（`service.go:685`）与 `/tickets/workflow/reopen`（`internal/services/ticket_workflow_service.go:108/1282`）三条入口挂了 `TicketSLAReopenRecorder.ReopenTx`，升级入口漏了。
- **复现步骤**（真实 PG17 + 生产构建镜像 + 独立租户，空库起步）：① 建租户并等角色基线就位；② 建单 → `PUT /tickets/:id/status {"status":"open"}` → `POST /tickets/:id/resolve`（实测 `sla_states` 收口为 `status=met`、`resolved_at` 有值）；③ `POST /tickets/:id/escalate` → HTTP 200，工单变 `in_progress`、`tickets.resolved_at` 被清空（隐式重开确实发生）；④ 读权威 SLA 行：修复前仍为 `status=met` + `resolved_at` 有值，`GET /tickets/overdue` 查不到它。**判别对照**：同一镜像、同一租户改用 `PUT /tickets/:id/status {"status":"open"}` 重开，同一张已收口行恢复为 `active` + 清空——证明不变量真实存在且可达，红不是「产品没这功能」。
- **根因**：同一「重开必须复活 SLA」契约在四条写入口上只落了三条，属入口级遗漏（历史成因见 r167 审计 P1-1/P2-2：升级原先只翻状态、后续补上抬优先级时未同步补 SLA 钩子）。
- **涉及代码**：`itsm-backend/handlers/ticket/contracts.go`（新增窄接口 `TxTicketEscalater`，复用既有 `TxTicketReopenHook`）、`handlers/ticket/repository_impl.go`（抽出 `escalateUpdateParams` 使两条入口共用同一阶梯字段源，零双实现；新增 `EscalateTicketWithTxHook`，仓储不支持事务钩子时返回 `ErrTxCloserUnavailable` 而非静默降级）、`handlers/ticket/service.go`（升级在 `isTicketReopen` 时改走同事务钩子，未注入记录器时 `Warnw` 显式告警）+ 新增 `handlers/ticket/escalate_reopen_sla_test.go`（3 例）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：升级重开与工单写入进同一事务（`UpdateWithTxHook` 内执行 `sla.Store.ReopenInTx`），任一失败整体回滚；只覆盖「`resolved` → 在办」这一条重开语义，非重开路径不碰已收口的 SLA 行。
- **回归用例**：`TestEscalateReopenRevivesSLA`（复活 + 重新进入 `FindOverdueAggregateIDs`）、`TestEscalateReopenHookFailureRollsBack`（钩子失败整体回滚）、`TestEscalateOnInProgressTicketKeepsSLA`（过度修复守卫，修复前后均应绿）。
- **验收证据**：单元侧修复前 2 例精确红（`reports/r112/redtest2.log`：`revive=FAIL rollback=FAIL keep=PASS`），修复后三例全绿（`green1.log`，`TEST_EXIT=0`，含既有 3 例升级契约）；反向中和 N0 整体退回主干版本 / N1 去 `isTicketReopen` 范围判定 / N2 去 service 侧 `ReopenTx` 调用 / N4 去仓储事务内 `hook(...)` 执行，各自独立变红后 `cp`+`cmp` 逐字节恢复（`reverse.log`）。真实 HTTP + 真实 PG17 一次性栈两轮重放同一份最终仪表（主干 `itsm-backend:r112base-7d6aa3012` 见 `base4-flow.log`，修复 `r112fix-952082ecc` 见 `fix-flow.log`）：K4 由 `DEFECT_REPRODUCED` 转 `DEFECT_ABSENT`，K10/K12/K15 由 `FAIL` 转 `PASS`，其余 19 项两侧对照全 `PASS`、`NOT_RUN=0`；逾期分母的业务后果另有正面判据 K18（`flow_k18.py`：SQL 只把截止时间改到过去、不改产品写路径）——主干上被升级重开的工单 `GET /tickets/overdue` 查不到（`ids=[]`），修复镜像同构造下重新入列，仅 `resolve` 的 `met` 对照组两侧均不入列，证明排除由 `sla_states.status` 驱动。
- **未闭合**：**存量数据未回填**——历史上已被升级重开、`sla_states` 仍停在 `met`/`breached` 的工单需要一条显式检测+修复迁移（口径：`tickets.status in (open,in_progress)` 且 `tickets.resolved_at is null` 且 `sla_states.resolved_at is not null`），属需要产品拍板的存量数据处理，未与本轮混做。升级原因/操作人无落库（K9）、升级后不重算 SLA 截止时间（K11b，`UpdateSLADeadlines` 全仓仅建单时调用）为同族可观测性缺口，本轮仅取证。真实 PG 全链、逾期看板与浏览器 E2E 验收见测试矩阵 r112 节。
- **主干验收（2026-12-26，V13.0 G0，PR #432 合并后）**：主干 `ee8ad9085` 真实生产镜像红绿对照。空卷 `itsm-init` 迁移+seed → 真实 HTTP 全链（admin 登录 / 建单 / 解决 / 升级）+ PG 权威行核对：缺陷对照镜像 `v130base-6732c0c12a`（修复前主干）升级后 `sla_states` 仍 `met|resolved_at 有值`、deadline 拨过去后逾期列表缺单（J5/J6 FAIL，缺陷运行时复现）；主干镜像 `v130main-ee8ad9085` 同流程 `sla_states` 复活为 `active|null`、`tickets`=in_progress|null、逾期分母含单（J5/J6 PASS），红绿差异完全归因本修复。单元侧主干上 `TestEscalateReopenRevivesSLA` / `TestEscalateReopenHookFailureRollsBack` / `TestEscalateOnInProgressTicketKeepsSLA` + 既有升级契约 6/6 PASS，`handlers/ticket` 包全绿（2.741s），build/vet exit 0。证据：`reports/v130-main-qa0434/`（`base-red-verdict.json` / `main-green-verdict.json` / flow 日志，隔离树 `/private/tmp/itsm-v130-ratelimit`）、`docs/audits/2026-12-26-v13-g0-qa0434-main-accept.md`、测试矩阵「QA-0434 合并后主干镜像验收」节。**存量回填迁移与 K9/K11b 可观测性缺口不在本次验收范围**，仍按上文口径另行处理。

## QA-0435 — 限流不可配置化：全局（Redis 500/min）与登录（10/min）阈值硬编码，同 IP 高频真实流量被误限（可运维性/可观测性，P2，V13.1 · 基准 `origin/main@017ca93f1`）

- **状态**：**CLOSED_VERIFIED**（实现 + 回归测试 + 生产镜像验收 + 证据归档齐备，随本 PR 合并生效；见下「生产镜像验收」）。
- **编号说明**：本号由 V13.0 G1 运行时证据报告（`docs/audits/2026-12-26-v13-g1-rate-limit-runtime-evidence.md`）预留；QA-0436~0446 为并行窗口占用区间。
- **严重程度**：P2（不越权、不崩服务；但 ①E2E/验收栈同回环 IP 高频真实流量被 429 误限，是「登录会话隔离」表象的公共根因；②运维无法按部署形态调优阈值；③`RATE_LIMIT` 同名变量仅在无-Redis 分支生效、Redis 路径硬编码——同名 env 半生效属配置契约缺陷）。
- **影响范围**：`internal/bootstrap/app.go`（Redis 全局限流 500/min 硬编码无 env）、`middleware/rate_limiter.go`（登录 10/min 硬编码；ulule 语义下有效预算=limit+1=11，注释与实际不符）、`router/router.go`（内存路径读 RATE_LIMIT 而 Redis 路径忽略；Redis 故障回退 10/min 内联闭包不可测）。
- **运行时证据（修复前，基线镜像 `v130base-6732c0c12a`）**：注入 `RATE_LIMIT=100000` 后 `GET /api/v1/health` 520 连发 = 500×200+20×429（精确卡 500，env 被忽略）；同 IP 登录 12 连发 = 11×401+1×429；Redis 键 `ratelimit:*` 证实分布式窗口。源码级公式：ulule memory store `Reached = !(count <= limit)`（`drivers/store/common/context.go`）且中间件先 Peek 后 Get → 登录有效预算 = limit+1；自研 Redis 滑窗 `currentCount >= limit` → 预算恰 = limit。证据 `docs/audits/run-manifests/qa0435-` 前缀文件与 G1 运行时证据报告。
- **修复**（零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；**生产默认行为零变更**）：
  - `middleware/rate_limit_config.go`（新）：`RateLimitFromEnv` 统一解析——未设置回落默认；非法（非整数/≤0/超护栏 100 万）启动期显式失败（fail-fast），消除 router/app 两处各自解析的双实现。
  - `RATE_LIMIT`（全局，默认 500）与 `LOGIN_RATE_LIMIT`（登录类端点，默认 10）两条 env；窗口固定 1 分钟；作用域=每客户端 IP（登录类端点各自独立计数）；配置仅启动期读取。
  - Redis 故障回退提取为 `middleware.RedisRateLimitMiddlewareWithFallback`（fail-closed，回退=每实例 10/min 严格内存限流），支持替身注入测试。
  - `docker-compose.e2e.yml` 一次性栈阈值调高（`E2E_RATE_LIMIT=3000`/`E2E_LOGIN_RATE_LIMIT=120`，可覆盖；不是关闭限流）；`docker-compose.prod.yml` 透传 env；`deploy/.env.saas.example` 补文档（含 `TRUSTED_PROXIES` 说明）。
- **回归用例**：`TestRateLimitFromEnv`（10 子例：未设置/空白/合法/裁剪/非整数/浮点/零/负/护栏内/超护栏）、`TestLoginRateLimiterEnvOverrideBudget`（修复前精确红：env 被忽略 5×200）、`TestLoginRateLimiterPerIPIsolation`、`TestLoginRateLimiterRecoversAfterWindow`（秒级窗口注入，确定性断言）、`TestRedisFallbackMiddleware*` 4 例（放行/拒绝/故障回退/按 IP 独立）。middleware 包全量套件绿；router 包、internal/layering 回归绿；build/vet exit 0。
- **生产镜像验收（2026-12-26，镜像 `itsm-backend:v131qa0435-72c05a3554` ID `74d746a4f10c`；该提交树与合并后代码零差异）**：九场景 PASS——S1 默认与历史一致（500×200+20×429 / 11×401+1×429）；S2 自定义生效（LOGIN_RATE_LIMIT=3 → 4×401+1×429；RATE_LIMIT=100 → 100×200+10×429）；S3 429 契约（HTTP 429 + Retry-After + retryAfterSeconds + code 4290）；S4 窗口滑动恢复；S5 非法配置启动失败（exit=1，日志明确报错）；S6 `TRUSTED_PROXIES` 追加生效（cidrs 实测）；S7 双实例共享 Redis 窗口（120 发合计放行=100）；S8 资源采样（CPU 0.55% / MEM 26.94MiB）；浏览器黄金路径 login.spec **8/8**（真实 Chromium，HttpOnly cookie + CSRF 双提交，经前端代理）。首轮脚本记账缺陷（共享窗口未隔离/`--rm` 丢日志/uniq 锚点）导致的 FAIL 已如实留档并修正脚本后复测。证据：`docs/audits/run-manifests/qa0435-*`（已入库）与隔离树 `/private/tmp/itsm-v130-ratelimit/reports/v131-qa0435/`；审计 `docs/audits/2026-12-26-v13-g1-qa0435-rate-limit-config.md`。
- **未闭合/跟进**：①E2E 会话复用（harness storageState）未实现，是登录 429 的长期解，登记为 G1 跟进（本轮 NOT_RUN）；②登录阈值注释语义（limit）与有效预算（limit+1）存在 ±1 差异，产品口径待拍板，本轮如实注释不擅改；③XFF 仅信任回环+RFC1918+`TRUSTED_PROXIES` 追加，内网发起方理论可轮换限流键，属部署信任边界（已在代码注释与 .env 文档化），不另立案。

## QA-0437~QA-0448 — V13.0 G2/P0 专项缺陷批次补登（2026-12-26 编号 · 2026-12-27 入册）

> 本批缺陷由 V13.0 G2 双账号全生命周期验收（判定 FAIL，`docs/audits/2026-12-26-v13-g2-ticket-lifecycle-acceptance.md` §3）
> 与 P0 专项（QA-0446/0447/0448）产出。编号登记时本文件被并行会话认领未及时入册，本节为合并后补登；
> 各缺陷的完整影响范围/复现/根因细节以引用的验收报告为事实源，本节登记状态与证据指针。
> QA-0436 为预留空号（见 QA-0435 编号说明），无对应缺陷。

### QA-0437（P0，前端阻断）— 创建工单表单校验失败后 submittingRef 永久锁死 — **CLOSED_VERIFIED**

- **影响范围/根因**：`itsm-frontend/src/app/(main)/tickets/create/page.tsx:392-397` 校验失败分支不复位 `submittingRef`，一次校验失败后表单永久锁死（0 条 POST）。
- **修复/回归**：PR #434（merge `78662988f`，2026-12-26）；`submit-guard.test.tsx` 新用例，CI Frontend PASS。
- **验收证据**：主干镜像 `main-qa0437-78662988` 独立栈（:13081/:18094）真实浏览器复验 **10/10 PASS**（G2 报告 §8）。

### QA-0438（P1）— 工单类型绑定流程运行时不生效 — **CLOSED_VERIFIED**

- **影响范围/根因（复核后）**：原「resolver 不读 `workflow_definition_key`」诊断为误诊（创建链自 `d80ae263f` 起即正确读取并写入 payload）；真实根因 = `workflow_start_command_handler.ticketProcessCategories` 域守卫白名单缺 `service_request`，已部署无跨域变量写入的 `service_request_flow` 静默回落 `general`。
- **修复/回归**：PR #448（merge `5c0c72bac`）白名单加 `service_request`；红→绿 `TestWorkflowStart_TicketTypeBinding_ServiceRequestFlow`；负向 `RejectsOtherDomainFlow` 保留（incident 类仍拒）；复核结论修正随 PR #449 入库。
- **验收证据**：生产镜像红绿对照（RC 镜像缺陷现场 ↔ 修复镜像 `85b2c7f1dc33` 正向绑定真实启动 + 负向仍回退）；证据 `docs/audits/2026-12-27-v132-qa0438-acceptance.md` + run-manifests。

### QA-0439（P1）— 工单历史操作者失真 + 生命周期动作缺失 + 排序乱序 — **CLOSED_VERIFIED**

- **影响范围/根因**：`/history` 全条目 `userName=""`、`first_response` userId=0、escalate/pending/resume 不入历史、排序乱序（G2 报告 §3 / §6）。
- **修复/回归**：PR #440（merge `637636c3d`，2026-12-26）——records 第一事实源 + 操作者富化 + escalate 落库 + 排序；SPR/C.6 守卫钉值随 `a5f3b286b` 入账。
- **验收证据**：主干镜像（`55ba2bf78`）复验 9 项 **3 FAIL**，判定不满足 CLOSED_VERIFIED（PR #444 报告 §9：escalate 补写落在 `internal/services` 层而 HTTP 主链路直达 repo 层等）；**残留续修已交付（本 PR，rebase 后 `c788e6287`）**：生命周期动作 HTTP 链路落历史 + rated 四字段领域映射 + `history_lifecycle_records_test.go` 7 用例回归；红绿验证 = 无修复基线精确红（escalate/resolve/close 历史 0 条、已评价工单历史缺 rated 条目）→ 修复分支 handlers/ticket + repository/ticket + internal/services + internal/layering 全绿；**主干镜像级复验 PASS（2026-12-28，随 PR #464 入库报告）→ CLOSED_VERIFIED**：修复后主干生产镜像 `main-qa0439r2-4bdab2452`（含 #460+#463）按 #444 §9 同款九项仪表重跑 **9/9 PASS**——escalate/resolve/close 真实落 record 且操作者三面一致（uid+userName）、rated 条目富化（DB 四字段全落库）、脏操作者/跨租户/排序/并发受理面全保持 PASS，浏览器历史页与 API/DB 逐条一致。证据 `docs/audits/2026-12-28-v134-qa0439-mirror-reverify.md` + `run-manifests/qa0439r2-verdict-*.json`。

### QA-0440（P1）— 批量删除无逐项结果且部分执行报整体失败 — **CLOSED（代码级 + HTTP 契约）**

- **影响范围/根因**：`POST /api/v1/tickets/batch-delete` 单条 `UPDATE ... WHERE id IN (...) AND tenant_id=? AND deleted_at IS NULL` 静默跳过越权/不存在/已软删行；上层 `affected < len(ids)` 抛 409 但合法行已提交（G2 实测 `[7,8,999]` → 7/8 已软删 + 响应 409「操作失败」）；真实文案被 `FailWithErr` 兜底吞掉。
- **修复/回归**：PR #450（merge `301035215`，2026-12-27）——`repository/ticket.EntRepository.BatchDeleteWithCount` 事务化：`n != len(ids)` 即回滚返回 0（拒绝批次零写入），全命中才 commit；handler 409 改 `common.RespondError` 透传真实原因；`repository_batch_delete_atomic_test.go` 7 例 + `batch_delete_http_contract_test.go` 3 例（真实 Router + Ent）；`batch_delete_honesty_test.go` 校正 QA-0322 两条把「部分执行」当契约的旧断言（业务契约变更：部分提交 → 全有或全无，已在 G2 报告 §3 登记变更原因）。
- **验收证据**：单元 + HTTP 契约 + layering + build/vet + docs-gate 9/9 全绿（PR #450 CI 全绿后合并）；镜像级红绿双腿证据来自前序会话基线 `55ba2bf78`（与本修复零文件交集，见 `docs/audits/2026-12-26-v133-qa0440-batch-delete-atomicity.md` §6/§7）；**PR head 镜像级红绿重跑 NOT_RUN**（如实在档）；浏览器 E2E NOT_RUN。

### QA-0441（P2）— escalate 提升优先级后 SLA 定义/截止不重算 — **OPEN**

复现/根因见 G2 报告 §3；与 QA-0442 同属 SLA 语义批次，需产品先拍板升级是否重算 SLA（`UpdateSLADeadlines` 全仓仅建单时调用，与 QA-0434 未闭合项 K11b 同族）。

### QA-0442（P2，需产品确认）— pending 挂起不联动 SLA 暂停 — **OPEN**

复现/根因见 G2 报告 §3（挂起不写 `paused_at`、恢复不顺延）；pending↔pause 联动语义待产品确认后修复。

### QA-0443（P3）— GET /:id/sla 对 paused 无感知 — **OPEN**

复现/根因见 G2 报告 §3；修复涉及 `handlers/ticket/service.go`（编写时曾由 v134 会话认领，该会话残留续修亦未交付，见 QA-0439）。

### QA-0444（P3）— 分派规则 executionCount 恒 0 + autoAssignEnabled 静默依赖 — **CLOSED（代码级）**

- **影响范围/根因**：①类型绑定规则运行时入口 `AutoAssignWithRule` 写完 assignee 直接返回，漏统计写入——`round_robin` 以 `rule.ExecutionCount % len(users)` 轮转，绑定规则永不计数 → 永远命中第一候选人；②`validateBindings` 只校验规则存在/激活/同租，不校验 `autoAssignEnabled`——开关关闭时绑定静默永不执行且无提示；③附带发现 `assignmentRuleId: 0` 解绑按规则 ID 0 查库报「分配规则不存在」。
- **修复/回归**：PR #452（merge `b02cafc7e`，2026-12-27）——新增 `applyRuleAssignment` + `recordRuleExecution`（绑定入口落库统计 + 钉租户谓词，统计写入失败不阻断分派仅告警）；`validateBindings` 增加 `autoAssignEnabled` 校验（`assignmentRuleId != 0 && !autoAssignEnabled` 返回 400/4000 可操作文案）；`assignmentRuleId == 0` 视为解绑不再查库；前端关闭自动分派提交时显式传 `assignmentRuleId: 0` 解绑。红前置两用例精确红（`expected 1 actual 0`、`LastExecutedAt nil`、未轮转到 agentB、创建/更新未拒绝、解绑红）+ 反向注入 A/B/C/D 各自独立变红后逐字恢复。
- **验收证据**：单元红绿 + 反向注入四条、整包 `internal/services` 126.147s PASS、`handlers/ticket_type` / `handlers/assignment_smart` / `internal/layering` PASS、门禁全绿（PR #452 CI 全绿后合并）；**真实 PostgreSQL 集成与浏览器 E2E NOT_RUN**（变更仅为 ent 更新谓词与统计字段，SQLite ent 回归覆盖，如实在档于 PR 描述）。

### QA-0445（P3）— WebSocket 通知握手 403，实时推送不可用 — **OPEN**

复现/根因见 G2 报告 §3（浏览器 network/console：WS 403）；无在飞修复。

### QA-0446（P0）— 审批规则一致性：超三级截断 / 会签阈值钳制 / 解析异常回退默认链 — **CLOSED_VERIFIED**

- **影响范围/根因**：`ResolveApprovalPlan` 把「无链」与「异常」都折成 error → 失败关闭语义被破坏（超三级链截断执行、会签阈值被钳制放行、解析异常静默回退默认三级链）。
- **修复/回归**：PR #435（merge `017ca93f1`，2026-12-26）——失败关闭（fail-closed）；红绿测试 5 例（3 红转绿 + 2 对照）走真实 gin Router。
- **验收证据**：镜像 `p0a-fix-fc677c267` 重建 `itsm-v13-mainline` 复验四场景 PASS（S1' 四级链 409 零落库 / S2' 阈值 2 可批 1 → 409 零落库 / C2' 阈值 2 可批 2 → 200 保留 / S3' 无链 → 默认三级 200）；changelog 分片 `cl-20261226-917da985`。

### QA-0447（P0）— 租户生命周期统一状态机与登录租户状态校验 — **CLOSED_VERIFIED**

- **影响范围/根因**：缺陷 A/B/C + 变体 D（暂停/过期/删除租户仍可登录开户，见 `docs/audits/2026-12-26-v13-qa0447-final-acceptance.md`）。
- **修复/回归**：PR #437（merge `56f56baa9`，2026-12-26）租户生命周期统一状态机；归档 PR #442（merge `15377ebf3`）。
- **验收证据**：空卷生产镜像 F1-F15 全 PASS（409/400/403 语义 + 零副作用 + 审计 LOGIN×7 + 并发边界 8 写 + 中途 suspended=3×200+5×403 落库恰 3 行零幽灵写）；认证入口矩阵登录/切租 PASS。遗留观察：Refresh 链无租户状态校验（既有缺口，另有会话 `claude-v14-refresh-tenant-20261227` 在飞处理）；SSO 入口 NOT_RUN（无 IdP）——已于 PR #451 补齐原子提交与租户行锁（见下）。

### QA-0448（P0）— 租户删除/恢复/状态变更与开户并发一致性 — **CLOSED_VERIFIED**

- **影响范围/根因**：并发开户 vs 删除竞态（G2/P0-B2 验收登记）。
- **修复/回归**：PR #446（merge `73a3bc7cf`，2026-12-26）——租户行锁 + 锁内复检 + 事务贯穿。
- **验收证据**：验收 P1 并发开户 vs 删除 8×200 + 删除 409（不变式成立）/ P2 串行化合法交错 / P3 幂等 / P4 非 active 开户 409 零落库；空卷生产镜像复验 PASS（P0-B2 全链闭环）；归档 PR #447（merge `cca03fdf7`，2026-12-27）证据 `docs/audits/2026-12-27-v13-p0b2-final-acceptance.md`。

## QA-0471 — README 双语技术栈版本与 go.mod 真相源冲突（P2 文档一致性，V15.1 · 基准 `origin/main@c96e4753d`）

- **状态**：FIXED（已合并 #471，`db9666e99`）。
- **来源**：V15.1 专项 §6「核实 Go、Node、Next.js、React、TypeScript、Ant Design 版本」+「将测试函数和内部实现细节迁入技术文档」。
- **复现**：`README.md` 徽章写 `Go-1.26.12` 而技术栈表写 `Go 1.25.13`，同文件自相矛盾；`README.en.md` 技术栈表同为 1.25.13。唯一真相源 `itsm-backend/go.mod` 为 `go 1.26.12`。前端版本（Next 15.5.28 / React 19.2.8 / TS 6.0.3 / antd 6.2.2）与 `itsm-frontend/package.json` 核对一致，无矛盾。
- **修复**：两份 README 技术栈表统一为 `Go 1.26.12` 并补记 `PostgreSQL 17（pgvector）`；能力与成熟度表内联的中文 10 处、英文 4 处测试函数名（`TestQueryPhaseFilter…`、`TestInstanceStatsScopedBusinessKey` 等）迁移为指向 `docs/quality/test-coverage-matrix.md` 的验收锚点，README 保持面向用户的能力描述。冲突解决时以最新主干 README 为基，保留了在途 PR 合并带入的新能力描述（待我审批跨页查询与重试、实例按业务键统计、发现缓存隔离等），未回退任何 upstream 内容。
- **验证**：本地链接有效性全部通过（README.md 32 条 + README.en.md）；docs-gate 9/9 PASS；`git diff --check` 净；Makefile 命令 14/14、仓库目录 9/9、dev compose 服务 10 个全部核实存在。
- **未闭合**：10 张 README 引用截图均为 2026-09-13 旧版本（3.5 个月前）需重截（§7，Docker daemon 无响应 → BLOCKED）；15 张 docs/images 孤儿旧图待截图轮一并清理。

## QA-0473 — 变更风险评估无职责分离，申请人可自评（P0 安全，V16 · 基准 `origin/main@db9666e99`）

- **状态**：**CLOSED_VERIFIED**（2026-12-28，PR #473 已合并 `7f68c884c`；主干 `7f68c884c` 复验：`handlers/change` 整包 PASS、main CI 24 success / 0 failure、逐文件 sha 比对 4/4 逐字一致。真实部署/发布未授权，标 NOT_RUN）。
- **来源**：V16 §5 三条业务规则回归第 3 条「变更风险评估必须由非申请人完成」。
- **复现**：全仓检索确认此前**无任何实现**——`handlers/change/handler.go` 的 `UpdateRisk` 不取任何操作人身份（无 `c.GetInt("user_id")`）；`handlers/change/service.go` 的 `UpdateRisk` 不比对操作人与变更申请人；`change_risk_assessments` 表无 `assessed_by` 列（该表无 Ent schema，走独立 raw SQL 仓储）；全仓无职责分离谓词。后果：变更申请人可以给自己的变更填一个 `low`，让后续审批门禁失去意义——风险评估沦为申请人自证。
- **业务规则依据**：台账 QA-0418 已确认「评估人须为同租户活跃用户，具有变更审批权限且不是创建人」。变更申请人即 `changes.created_by`（由认证上下文写入，非请求体）。
- **修复**：两道闸，权限判定留在 handler 层（中间件只把主角色写进 ctx，service 拿不到 m2m 附加角色，注入回调给 service 会静默丢授权）——① handler 层 `canAssessChangeRisk`：操作人须具备 `change:approve` 权限，用 `GetContextRoles(c)` 而非主角色（`change:approve` 可能来自 m2m 附加角色），探测失败退化为不放行（fail-closed）且不把请求打成 500；② service 层 `UpdateRisk`：`actorID` 取自认证上下文，与 `changes.created_by` 比对，申请人自评拒绝，`actorID<=0`（身份缺失）同样拒绝。
- **未改数据模型**：`change_risk_assessments` 表保持不变。职责分离的安全属性在写入时刻判定即可完整保证，无需持久化评估人身份；若后续需要「谁评估的」可追溯，再单独立项加列。
- **验收证据**：真实 SQLite + 真实 `sql.DB` 装配（`change_risk_assessments` 手工建表）——申请人自评 403 + 零落库、他人评估 200 + 落库、缺权限 403 + 零落库；**反向验证双向精确命中**（中和权限闸 → 仅缺权限用例红；中和职责分离闸 → 仅自评用例红），两次恢复后逐字节还原；回归 `handlers/change` 整包 / `router` / `internal/layering` 全绿。

## QA-0472 — 服务请求状态写路径复用读面可见性，合法受理被 404（P0 业务可用性，V16 · 基准 `origin/main@db9666e99`）

- **状态**：**CLOSED_VERIFIED**（2026-12-28，PR #474 已合并 `60878f48a`；主干 `60878f48a` 复验：**真实 PostgreSQL `TestPostgresStatusRowScope` 10/10 PASS、零 SKIP**（本地 PG16 隔离库 `itsm_init_test_v16_sr_scope`）、`handlers/service_request` + `tests/scenarios` + `router` + `internal/layering` 全绿、逐文件 sha 比对 6/6 逐字一致。真实部署/发布未授权，标 NOT_RUN）。
- **来源**：V16 §3「收敛在途 PR」（#467 `TestScenario10_ServiceCatalogFullLoop` 失败）+ §4「服务目录与服务请求专项」。
- **复现**：#467 把 `handlers/service_request/service.go` 的 `UpdateStatus` 取数从 `repo.GetWithApprovals` 换成 `GetForActor`，复用了**读面**行级可见性 `canReadServiceRequest`（发起人 / 经办人 / 审批链上的人）。请求未分派时 `processor_id` 为空、发起人不是运维、审批链里也没有他，合法受理被 404 掉。真实 SQLite + enttest 复现：`TestScenario10_ServiceCatalogFullLoop/operator_transitions_to_provisioning` → `[NOT_FOUND] Service Request not found`，delivered 子例同样 404；`main@db9666e99` 上同一用例 **PASS**，确认为 #467 引入的真实退化而非夹具过时。
- **根因**：读面与写面的资格口径不同。读面判「这条申请是否属于我」，写面合法主体是服务台运维角色（agent / technician / admin），业务语义上就是「所有待履约申请的受理人」。另有自锁：`processor_id` 只在进入 `provisioning` 时写入（`repository UpdateStatus` 的 `SetProcessorID(actorID)`），受理动作要求「事先可见」就意味着必须先被分派才能受理，而分派只能由受理动作完成。
- **修复**：新增 `canOperateServiceRequest` 把写面资格与读面可见性分开——管理角色（admin / super_admin）可推进全租户申请；运维角色可受理**尚未归属他人**的申请（受理即建立归属）；已被他人受理的申请**不可抢单**（403）；其余角色不可推进履约状态（403）。刻意用 `isServiceRequestOperator` 而非 `datascope.IsDataScopeAllRole` 判角色资格：后者是**数据视野**口径（含 manager / sysadmin / audit_admin），混用会让 manager 拿到推进履约状态的权限——「看得见」不等于「能推进」。本次修复同时消除了该越权（原 #467 的读面口径意外掩盖了它）。
- **保持不变**：读面仍按 `canReadServiceRequest` 收窄；取消仍限申请人本人或管理员；跨租户仍 404（租户谓词在仓储层强制）；版本 CAS、履约证据校验、幂等语义不变；拒绝路径零写入（状态、经办人、版本、审批版本均不变）。
- **验收证据**：SQLite 10 例 PASS；**真实 PostgreSQL 10 例 PASS、零 SKIP**（`ITSM_SR_IDEM_DSN`，本地 PG16 隔离库 `itsm_init_test_v16_sr_scope`）；反向验证两次精确命中（中和归属边界 → 抢单用例红；恢复读面口径 → 合法受理与 scenario10 同时红），两次恢复后逐字节还原；回归 `handlers/service_request` 整包 / `tests/scenarios` / `router` / `internal/layering` 全绿。
- **交付处置**：#467 已关闭并注明被 #474 覆盖；同时修正 #467 基于旧基线 `7eb29080f` 的回退风险（落后 main 6 提交、合并会回退 #462/#466/#468/#469/#470/#471，3580 行删除），#474 净差异零删除行。

## QA-0474 — README 双语事实一致性无守卫，漂移无人报警（P2 文档一致性，V16 · 基准 `origin/main@db9666e99`）

- **状态**：**CLOSED_VERIFIED**（2026-12-28，PR #475 已合并 `0105097c4`；主干 `0105097c4` 复验：`bash scripts/docs-gate/run-all.sh` **10/10 PASS**（含新增 C.10）、`bash scripts/static-gates/run-all.sh` 8/8 PASS、守卫自测 39/39 PASS、C.9 分片治理 PASS、逐文件 sha 比对 5/5 逐字一致。真实部署/发布未授权，标 NOT_RUN）。
- **来源**：V16 §7「在现有 docs-gate 中补充低成本防漂移检查，避免引入新框架」+ V15.1 专项 §8 同源要求。
- **复现**：四类检查当时全部缺失——README 本地链接仅由 C.3（`check-broken-links.sh`，**advisory only**）覆盖仓库内 markdown 链接；图片引用有效性、技术版本一致性、中英文关键能力一致性均无守卫。V15.1 实测到的真实漂移正是这类：`README.md` 徽章 `Go-1.26.12` 与同文件技术栈表 `Go 1.25.13` 自相矛盾、英文版同错，而 README 的错误没有任何测试会替它报警。
- **修复**：新增 `scripts/docs-gate/check-readme-consistency.sh`（Gate C.10，hard + fail-closed），四类检查全部对着**代码真相源**校验而非对着 README 自己校验——① 技术版本一致性（`itsm-backend/go.mod` 的 `go` 指令 + `itsm-frontend/package.json` 的依赖版本；README 允许主版本表述如 `React 19` 对应真相源 `19.2.8`，但不得出现真相源之外的版本号）；② 图片引用有效性（README 引用的 `docs/images/**` 必须真实存在）；③ 中英能力表条目数一一对应；④ README 本地链接目标存在（只针对 README 的硬断言）。注册到 `docs-gate/run-all.sh`（C.10，hard），CI 经 `run-all.sh` 统一调度，`scripts/docs-gate/**` 已在 `docs-gate.yml` 的 `paths` 触发列表内，**未新增 CI job / 新框架 / 新依赖**。
- **验收证据**：守卫自测 6 例（干净仓库不误报 + Go 版本漂移 / 失效图片 / 失效本地链接 / 中英能力表条目数不一致 / 真相源缺失 五类场景逐一断言变红），全套 `scripts/__tests__/docs-gate.test.js` **39 例 PASS**；反向验证在真实仓库内注入三类漂移均精确红、恢复后复验 PASS；`bash scripts/docs-gate/run-all.sh` 10/10 PASS；`bash scripts/static-gates/run-all.sh` 8/8 PASS（含 shell 变量边界守卫 89 文件 0 命中）。

## QA-0475 — 规则 1/2 的业务规则回归未进真实 PostgreSQL 守卫（P1 验收覆盖，V16 · 基准 `origin/main@3b6256746`）

- **状态**：**CLOSED_VERIFIED**（2026-12-28，PR #478 已合并 `8b839a232`；主干 `8b839a232` 复验：真实 PostgreSQL 4/4 PASS、零 SKIP（本地 PG16 隔离库 `itsm_init_test_v16_pending_sla`）、CI `Real PostgreSQL integration guards` = success、`handlers/ticket` + `handlers/service_request` + `handlers/change` + `tests/scenarios` 整包全绿、逐文件 sha 比对 4/4 逐字一致。真实部署/发布未授权，标 NOT_RUN）。
- **来源**：V16 §5「通过真实业务角色、HTTP API 和 PostgreSQL 验证业务规则，不以 grep 结果替代运行验收」。
- **复现**：`ITSM_TICKET_WF_SLA_DSN` 在 `pg-integration-guard.yml` 的 env 里定义，但**没有任何守卫步骤使用它**（唯一读它的 `internal/services/ticket_workflow_resolve_sla_postgres_test.go` 覆盖的是 workflow resolve 路径的 SLA 收口，不是本条的规则）。规则 1、2 的用例（`handlers/ticket/pending_escalate_sla_test.go` 3 例、`pending_sla_test.go` 1 例）**只跑 SQLite**且未进守卫的 `-run` 清单 → V16 §5 要求的「真实 PG 验收」实际未在 CI 生效。这是**验收覆盖缺口**，非业务缺陷：规则 1/2 的实现本身正确（SQLite 与真实 PG 均 PASS）。
- **修复**：把规则 1/2 的用例参数化为双库入口——`pendingEscalateFixture` 接受 `dbOpen`，SQLite 走内存库、PostgreSQL 走 `ITSM_TICKET_PENDING_SLA_DSN`；测试体抽为共享函数 `check*`，新增 4 个 `TestPostgres*` 入口（零新增 `_test.go`，并入既有文件以免破 C.6.4 棘轮）。守卫新增步骤「Verify pending SLA pause and escalation repricing」，带**零 SKIP 哨兵**（`-run` 精确限定 4 个用例，DSN 未设或任一被跳过即 `::error::`）。
- **顺带修**：真实 PostgreSQL 是**共享**测试库，固定租户 code 会撞 `tenants_code_key` 唯一约束（第二轮运行即撞，SQLite 每次新内存库看不出来）→ 租户 code / 域名 / 用户名统一加 `UnixNano` 后缀。
- **验收证据**：真实 PostgreSQL 4/4 PASS、零 SKIP（本地 PG16 隔离库 `itsm_init_test_v16_pending_sla`）；SQLite 4/4 PASS；同库连续三轮运行均 PASS（证明无唯一约束残留冲突）；**未设 DSN 时 4 例全 SKIP**（哨兵正确触发 `::error::`，不静默假绿）；**库名非 `itsm_init_test_` 前缀时 fail-fast**（防止误连生产库）；**反向验证**：中和 `sla_monitor_service.go` 的 `paused := state.PausedDurationSeconds` 后两个 PG 用例精确变红，恢复后复验 PASS；回归 `handlers/ticket` 整包 + `internal/services` + `handlers/service_request` + `tests/scenarios` 全绿。

## QA-0476 — 服务台无待受理队列：受理动作在读面看不到可受理对象（P0 业务可用性，V17 · 基准 `origin/main@541f2397d`）

- **状态**：FIXED（已合并 #483，`c88b40ecd`）。
- **来源**：V17 §4 P0-B「服务台待受理队列」。
- **复现**：`service_request` 的列表读面硬编码 `DataScopeOwnedOrAssigned`（仅本人创建或本人处理的单据），而**受理动作本身会写入 `processor_id`**（`repository_impl.go` 的 `UpdateStatus` → `SetProcessorID(actorID)`）。因此「尚未受理」的申请在读面既不属于申请人、也不属于任何受理人——服务台运维在列表里**看不到任何可受理的对象**。写路径在 V16（QA-0472）已把「可操作资格」与「读面可见性」分开，因此**写面能受理、读面无入口**：申请永远躺在那里没人接。这与 2026-12-08 工单域「坐席在标准流程里全程无单可接」是同一形态。
- **业务规则依据**：工单域 `datascope.DataScopeOwnedOrAssignedOrUnclaimed` + `datascope.ClaimableScope`（2026-12-08 建立），以及 `service_request:provision` 权限码（"执行服务交付"，默认授予 agent/technician/it_admin/admin/sysadmin）。本条**复用**该模式，不新建数据模型、不新建权限码、不新建状态机。
- **修复**：
  1. **仓储层**：`ListFilters` 增 `OnlyUnclaimed`；`DataScope` 支持 `DataScopeOwnedOrAssignedOrUnclaimed`（放开本租户 `processor_id IS NULL`）；新增 `CatalogID` / `ServiceType` / `CreatedFrom` / `CreatedTo` 过滤维度（均在 SQL 层完成，`ServiceType` 经 `service_catalogs` 两段式查询，不做查全量后内存过滤）。
  2. **Handler 层**：`canProvisionServiceRequest` 用 `service_request:provision` 权限码 + `middleware.AuthorizeResource` + `GetContextRoles`（**全部生效角色**，中间件只把主角色写进 ctx，按主角色反推会静默漏掉 m2m 附加角色）判定受理资格；探测不可读时 fail-closed 退回最窄档。
  3. **队列读法仅在显式请求时生效**：`unclaimed=true` 或 `scope=queue` 才放宽到含未受理单的档位；**默认列表维持 `OwnedOrAssigned`**，与统计/搜索口径严格一致（工单域 2026-10-20 生产实测教训：坐席默认列表被塞进未分配单后会与 `GetStats` 读数对不上）。
  4. **前端**：由并行 PR #482 交付（在既有 `ServiceRequestList.tsx` 内按 `service_request:provision` 权限码门控新增三个视图：待受理队列 / 履约队列 / 已交付，含行内受理与交付入口）。本 PR 只交付后端腿——两侧参数契约（`scope`/`unclaimed`/`status`/`keyword`/`catalogId`/`serviceType`/`createdFrom`/`createdTo`）完全一致，可直接对接；前端不重复实现同一功能。
- **边界保持**：跨租户仍 404（租户谓词在仓储层强制）；普通用户看不到他人未受理单据；管理角色传 `unclaimed=true` 同样只返回无人受理的单子；拒绝路径零写入。
- **验收证据**：SQLite 9/9 PASS；**真实 PostgreSQL 9/9 PASS、零 SKIP**（本地 PG16 隔离库 `itsm_init_test_v17_sr_queue`，同库连跑三轮均 PASS）；**反向验证双向精确命中**：中和队列放宽 → 5 例变红（越权用例与默认列表用例仍绿）；中和 `OnlyUnclaimed` 过滤 → 仅管理角色用例变红；恢复后逐字节还原；回归 `handlers/service_request` 整包 + `router`（含 SR 列表路由契约 16/16，**默认列表口径未被破坏**）+ `tests/scenarios` + `internal/layering` + `handlers/ticket` 全绿。
- **协作**：与并行 PR #482（`fix/v17-sr-frontend-queue`，前端腿，已在真实浏览器验证权限门控）互补而非重复——本 PR 收敛为纯后端（移除本轮自建的前端组件与 API 方法），避免同一功能两套 UI 并存。
- **顺带修复**：镜像缺少 OCI revision 标签，导致「镜像版本 ↔ 源码 SHA」无法机器核实（`docker inspect` 的 `Config.Labels` 为 null）。两个 Dockerfile 增补标准 OCI annotation（`org.opencontainers.image.revision` 等），使生产验收的「镜像 OCI revision 与源码 SHA 一致」可执行。

## QA-0477 — 变更域审批链解析异常被降级为旧逻辑，静默绕过租户已配置的审批（P0 审批策略一致性，V17.2 · 基准 `origin/main@4c1d919d5`）

- **状态**：FIXED（已合并 #494，`da01dc693`）。
- **来源**：V17.2 §3 P0-A「审批策略一致性」——检查 change 与 service_request 两域的审批链解析、默认审批策略与错误处理契约，区分未配置审批链、审批规则正常解析、审批配置阻塞及基础设施异常。
- **复现**：`handlers/change/service.go` 的 `resolveChangeChainPlan` 把「租户无激活链」与「解析基础设施异常」混在同一个 `err != nil` 分支里，`Warnw` 记日志后 `return nil, nil`（降级为旧逻辑）。共享层 `internal/services/approval_chain_evaluation.go` 的 `ResolveApprovalPlan` 对「无链」返回 `error`（`未找到实体类型 change 的激活审批链`），与基础设施异常在类型上无法区分，导致 change 域只能一起降级。调用方 `SubmitChange` 看到 `(nil, nil)` 即判定「无激活链」，回退到旧逻辑的 `ids := req.ApproverIDs` → **调用方自选审批人直接生效**，租户已配置链的层级 / `approval_type` / `threshold` / `is_required` / 审批人约束全部丢失。submit 时的 `ShadowCompare` 只写日志不阻断。
- **根因**：`service_request` 域已修复同构缺陷（P0-A 缺陷 C：`errApprovalChainUnavailable` 失败关闭，注释明确「不得借『解析失败回退默认链』绕过已配置审批」），并在 `ApprovalChainResolver` 契约上增加 `FindActiveChainByEntityType` 先做存在性区分；**change 域未同步该语义**，其窄契约只有 `ResolveApprovalPlan` + `ShadowCompare` 两个方法。属于「同一业务动作的多条路径必须对称」判据的又一实例，与 QA-0311 / r59 / r95 同构。
- **业务规则依据**：本条**不新增业务规则、不改审批语义、不改数据模型、不做数据迁移**；复用 service_request 域既有审批语义与共享层 `FindActiveChainByEntityType`（`NotSingular`/`NotFound` → `(nil, nil)`，其它异常 → `error`）的现有契约。V17.2 §8 三条已确认规则（SLA 重算、pending 暂停、风险评估由非申请人完成）均未触碰。
- **修复**：
  1. `handlers/change/contracts.go`：`ApprovalChainResolver` 窄契约补 `FindActiveChainByEntityType(ctx, tenantID, entityType) (*ent.ApprovalChain, error)`，与 service_request 域对齐；共享层 `ApprovalChainService` 已隐式满足，无新实现。
  2. `handlers/change/service.go` 的 `resolveChangeChainPlan`：**先查链存在性再求值**——查询异常 → `InternalErrorCode` 失败关闭并给出运营可读反馈「变更审批链查询失败，无法确认审批配置，已拒绝提交以避免绕过已配置的审批」；`chain == nil` → 合法配置状态，回退旧逻辑（`return nil, nil`，语义与修复前一致）；链存在但 `ResolveApprovalPlan` 求值异常（含两次查询间链被并发删除）→ 失败关闭「变更审批链解析失败，已拒绝提交以避免绕过已配置的审批」；`plan.Blocked` 仍按既有 `ConflictCode` 报「请先配置审批人」。函数注释同步为四类状态的显式契约。
- **边界保持**：租户真的没配置 change 审批链时仍回退旧逻辑（不把合法配置状态变成失败）；链阻塞的错误码与文案未改；跨租户 / 自审边界未触碰；拒绝路径零写入（不落 `change_approval_chains` 行，变更保持 draft）。
- **验收证据**：
  - **缺陷复现**（修复前探针）：注入「链存在但 `ResolveApprovalPlan` 恒返 `context.DeadlineExceeded`」的 resolver + 调用方显式 `ApproverIDs` → 提交成功（`PROBE3_RESULT=BYPASS`），证实降级路径绕过已配置链。
  - **红绿测试**（并入既有 `change_approval_chain_test.go`，零新增 `_test.go` 以免破 C.6.4 棘轮）：`TestChange_SubmitChange_ChainResolutionErrorFailsClosed`（链存在但求值异常 → `require.Error` 且审批链行数为 0）、`TestChange_SubmitChange_NoChainStillFallsBack`（无链回退，且错误文案不得误报「审批链解析失败」）。
  - **反向验证**：把修复中和回「不区分无链与异常、一律降级」（`if false &&` 等价的可编译中和）→ `TestChange_SubmitChange_ChainResolutionErrorFailsClosed` 精确变红；恢复后 `NEUTRALIZED` 计数为 0、复跑 PASS。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresChange_ChainResolutionErrorFailsClosed` 复用 `ITSM_CHANGE_ASSESSMENT_DSN`，隔离库 `itsm_init_test_v172_change_approval`；PG 变体 1/1 PASS、**同库连跑三轮均 PASS**（租户 code / 用户名带 `UnixNano` 后缀，规避共享库 `tenants_code_key`）；未设 DSN 时 `t.Skip`（配合既有零 SKIP 哨兵口径，不静默假绿）。
  - **回归**：`handlers/change` 整包、`handlers/service_request` 整包（接口对齐后无桩破损）、`internal/layering` 全绿；`scripts/docs-gate/run-all.sh`、`scripts/static-gates/run-all.sh`、`scripts/changelog/validate.js --base origin/main`、`scripts/parallel/gate-at-head.sh` 全绿；`gofumpt -l` 干净。
  - **对照核查**：`service_request` 域审批语义已一致（`errApprovalChainUnavailable` / `errApprovalChainBlocked` 两类哨兵 + 失败关闭），无同类残留；SLA 的「降级为无 SLA 绑定」属可选子系统降级，不是审批绕过，不在本缺陷面内。

## QA-0478 — 云发现待补全队列漏按 provider 去重，不同云厂商同名资源 ID 互相顶掉（P1-C 投影失败运营处理 / 不完整资源属性补齐，V17.2 · 基准 `origin/main@da01dc693`）

- **状态**：FIXED（已合并 #495，`379cdbda5`）。
- **来源**：V17.2 §7 P1-C「重点关注重复数据控制、投影失败的运营处理、不完整资源属性的识别与补齐，以及业务引用一致性」。
- **复现**：`handlers/cmdb/discovery_manual_completion.go` 的 `ListPending` 注释声明排除口径为「已按 ref 或 `(provider, 云上资源ID)` 链接了配置项」，且 `findLinkedCI` / `FindCIByCloudResourceIdentity` 的谓词确为 `tenant_id + cloud_provider + cloud_resource_id`；但 `ListPending` 实际只按 `ci.CloudResourceID` 建 `linkedIdentities` 集合，查资源时也只查 `res.ResourceID`。于是同租户下不同云厂商恰好使用相同 `ResourceID`（如阿里云与 AWS 均有 `i-shared`）时，先建账那台会把另一台从待补全队列里顶掉。
- **根因**：「同一业务动作的多条路径必须对称」判据的又一实例——写入侧 `newCreateCIRequest`、`findLinkedCI` 与运营读面 `ListPending` 的云资源身份口径不一致（注释与实现自相矛盾，与 QA-0477 同形态）。更严重的后果是 `CompleteManually` 调 `findLinkedCI` 判定未链接、允许建账，但运营在 `ListPending` 里根本看不到这台缺必填属性的机器，人工补全入口失效。
- **业务规则依据**：复用现有 `FindCIByCloudResourceIdentity` 的 `(provider, cloud_resource_id)` 身份定义，不新增业务规则、不改数据模型、无数据迁移、不改路由与权限码；V17.2 §8 三条已确认规则未触碰。
- **修复**：`ListPending` 的 `linkedIdentities` key 改为 `ci.CloudProvider + "|" + ci.CloudResourceID`，查资源时用 `res.Provider + "|" + res.ResourceID`；与 `newCreateCIRequest` 写入的 `CloudProvider` / `CloudResourceID` 及 `findLinkedCI` 的谓词完全对齐。历史 `CloudProvider` 为空的手工建账 CI 仍只按 `""|resourceID` 匹配，不与带 provider 的云资源误撞。
- **边界保持**：`cloud_resource_ref_id` 排除口径、CI 类型映射与必填属性判定、排序、跨租户隔离、零 SKIP 哨兵均未改；已建账资源仍被排除（不重复建账）。
- **验收证据**：
  - **红绿测试**（并入既有 `discovery_manual_completion_test.go`，零新增 `_test.go` 以免破 C.6.4 棘轮）：`TestListPendingDistinguishesCloudProvider` —— 阿里云 `i-shared` 经人工补全建账，AWS `i-shared` 缺必填 `responsible`；**修复前 `pending=[]` 精确变红**，修复后 1/1 命中 AWS 那条且缺失属性为 `responsible`。
  - **反向验证**：把两处 key 中和回仅 `ResourceID`（保持可编译）→ 仅新用例变红、既有 `TestListPendingExcludesPerProjectionRules` 仍绿；`cp /tmp` + `cmp` 逐字节还原，`NEUTRALIZED` 计数 0。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresListPendingDistinguishesCloudProvider` 复用 CI 既有 `ITSM_QA414_DSN` 约定，隔离库 `itsm_init_test_v172_p1c_cmdb`；1/1 PASS、**同库连跑三轮均 PASS**（租户 code 与资源 ID 带 `UnixNano` 后缀规避共享库唯一约束）；未设 DSN 时 `t.Skip`（配合既有零 SKIP 哨兵口径，不静默假绿）。
  - **回归**：`handlers/cmdb`、`internal/services`、`router`、`internal/layering` 整包全绿；`docs-gate/run-all.sh`、`static-gates/run-all.sh`、`changelog/validate.js --base origin/main`、`parallel/gate-at-head.sh`（0 FAIL / 0 WARN / 0 WAIVED）全绿；`gofumpt -l` 干净。

## QA-0479 — 服务请求交付后副作用失败无持久化恢复记录，业务永久停在不一致状态（P1-A 履约异常恢复，V17.2 · 基准 `origin/main@379cdbda5`）

- **状态**：FIXED（已合并 #496，`bb8e18dcc`）。
- **来源**：V17.2 §5 P1-A「检查服务请求交付后的 SLA 写入、工作流推进和 CMDB 投影……对于无法恢复的业务副作用，优先完善持久化状态记录、幂等处理和可见的运营恢复入口。确保业务操作成功后，不会因某一后续处理失败而永久停留在不一致状态。禁止重复开发已有可靠性框架」。
- **复现**：`handlers/service_request/service.go` 的 `OnProvisioningFinished` 在交付事务提交后顺序调用 `markSLAFirstResponse`、`markSLAResolved`、`advanceDeliveryWorkflow`，三者失败仅 `s.logger.Warnw` 后返回。业务状态已 `delivered`，但 SLA 解决时间缺失、流程作业待办未收口，且无任何持久化待办记录，运维既查不到也无从重放。
- **根因**：交付成功后的跨域副作用没有接入仓库既有的持久化可靠性框架。核查现有覆盖：`internal/commandbus` 已提供持久化 `operational_commands`（唯一幂等键、fencing、lease、8 次退避重试、dead_letter + `last_error`），`commandWorker.Run` 在 bootstrap 常驻，且 `handlers/operations` 已提供 dead_letter 查询、单条/批量重放与取消的可见运营恢复入口——只需把收口副作用接入该 outbox，不需另造框架。
- **业务规则依据**：复用既有 Command Bus outbox 与 `handlers/operations` 恢复入口，新增命令类型常量 `commandbus.CommandFinalizeServiceRequestDelivery`（`operational_commands.command_type` 为字符串无枚举迁移，无 DDL/数据模型变更）。不新增业务规则、不改路由与权限码；V17.2 §8 三条已确认规则未触碰；`markSLAResolved` 仍保持已 breached 状态由 Store 维持。
- **修复**：
  1. `internal/commandbus/commandbus.go`：新增 `CommandFinalizeServiceRequestDelivery = "service_request.delivery.finalize"`。
  2. `handlers/service_request/service.go`：三个 helper 改为返回 `error`（SLA `NotFound` 视为「未绑定 SLA」合法状态、不误报异常）；新 `finalizeDeliveryFollowups` 用 `errors.Join` 汇总三类错误；`OnProvisioningFinished` 收口失败时经 `commandbus.Enqueue` 入队幂等补偿命令（幂等键 `sr-delivery-finalize:<requestID>`、payload 含 `actorUserID`），重复回调/并发撞唯一约束时按已登记收敛；新增 `HandleFinalizeDeliveryFollowups` 作为 Command Bus handler。
  3. `internal/bootstrap/app.go`：在 `srService` 构造后注册该 handler（在 `commandRegistry` 初始化后、`commandWorker.Run` 启动前），由真实 worker 执行补偿。
- **边界保持**：交付事务与结论不被副作用失败回滚（仍不重做交付）；三步副作用均幂等（SLA 检查时间零值、`CompleteBusinessWorkTasks` 无待办返回 `(0, nil)`），worker 重试与运营重放安全；重试耗尽落 `dead_letter` + `last_error`，复用 `handlers/operations` 可见运营入口重放。
- **验收证据**：
  - **红绿测试**（并入既有 `service_request_outbox_test.go`，零新增 `_test.go` 以免破 C.6.4 棘轮）：`TestOnProvisioningFinished_EnqueuesFinalizeCommandOnFailure` —— **修复前 `OperationalCommand` 查询 `[]` 精确变红**，修复后 1/1 命中 `pending` 补偿命令（类型/聚合/幂等键全匹配）。
  - **恢复闭环**：`TestDeliveryFinalizeCommand_WorkerRecoversAndIsIdempotent` 用**真实 `commandbus.Worker.RunOnce`** 而非复刻 helper 执行补偿，断言 bridge 实际被调用、命令转 `succeeded`、重复回调不新增命令、成功路径不产生补偿噪声。
  - **反向验证**：中和 `OnProvisioningFinished` 回「失败只告警、不入队」（保持可编译）→ 两例**精确变红**；`cp /tmp` + `cmp` 逐字节还原，`NEUTRALIZED` 计数 0。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresDeliveryFinalizeCommand_WorkerRecovers` 复用 CI 既有 `ITSM_SR_IDEM_DSN` 约定、隔离库 `itsm_init_test_v172_p1a_followup`，1/1 PASS、**同库连跑三轮均 PASS**（租户 code/domain 带 `UnixNano` 后缀规避共享库唯一约束）；未设 DSN 时 `t.Skip`（配合零 SKIP 哨兵口径，不静默假绿）。
  - **回归**：`handlers/service_request`、`internal/commandbus`、`handlers/operations`、`internal/bootstrap`、`internal/layering` 整包全绿；`docs-gate/run-all.sh`、`static-gates/run-all.sh`、`changelog/validate.js --base origin/main`、`parallel/gate-at-head.sh`（0 FAIL / 0 WARN / 0 WAIVED）全绿；`gofumpt -l` 干净。


## QA-0480 — 服务请求受理后无履约责任人分派/转派入口，执行人归属无法收敛（P0-B 履约责任归属，V17.2 · 基准 `origin/main@4c1d919d5`）

- **状态**：FIXED（已合并 #497，`823ff86f9`）。
- **来源与编号重分配**：V17.2 P0-B 服务请求履约责任归属链路。原 WIP 分片 `cl-20261229-7b3e1c04.yaml` 与 `docs/api-reference.md` 新增节误标 `QA-0477`（与 P0-A 变更审批链解析异常 fail-closed 的已登记条目撞号），本轮统一重分配为 `QA-0480`，并保留 main 上既有的 QA-0477/0478/0479 条目。
- **复现**：服务请求受理（`provisioning`）时 `processor_id` 由服务台写入自己，此后没有合法入口把履约责任转交给执行人；`PUT /service-requests/:id/status` 的归属守卫又禁止他人抢单，导致受理后责任无法收敛到真正执行人，执行人也没有权属查看详情并完成交付。
- **根因**：`service_request` 域只有受理时写 `processor_id` 的状态写路径，缺少独立的分派/转派写入口及目标用户的履约资格校验。
- **修复**：
  1. `router/service_request_routes.go`、`middleware/rbac_precheck_gen.go`：新增 `POST /api/v1/service-requests/:id/assign`（`service_request:provision`），同步权限预检表。
  2. `dto/service_dto.go`、`handlers/service_request/{handler.go,service.go,entity.go,repository_impl.go}`：新增 `AssignServiceRequestRequest`、`Service.Assign` 与 `EntRepository.AssignProcessor`；仅 `provisioning` 可分派，写面沿用 `canOperateServiceRequest`（未归属或当前经办人本人可分派/转派，归属他人 403）；目标必须同租户、未软删、启用且具备履约角色（主角色或 m2m 附加角色，查询失败 fail-closed）；租户/软删/状态/版本 CAS 保证并发唯一赢家，分派给当前经办人幂等不推进版本。
  3. 文档与分片：`docs/api-reference.md` 新增契约说明；`itsm-backend/docs/{docs.go,swagger.json,swagger.yaml}` 同步生成产物；Changie 分片 `cl-20261229-7b3e1c04.yaml` 标 `QA: QA-0480`。
- **验收证据**（与最新 `origin/main@bb8e18dcc` 合流预演）：
  - 三方合并：`git merge` ort 策略自动合并 `service.go`，16/16 文件零文本冲突，`git diff --check` 干净。
  - 编译与守卫：`GOFLAGS=-p=1 GOMAXPROCS=2 GOMEMLIMIT=2GiB go build ./...` PASS；`middleware`（含 `TestPrecheckMapIsFresh`）与 `internal/layering` 全包 PASS。
  - SQLite 回归：`TestAssignProcessor` PASS，覆盖授权分派/转派/幂等/归属边界/权限码/目标资格（跨租户、停用、普通员工、不存在）/状态栅栏/跨租户请求/并发 CAS 唯一赢家。
  - 真实 PostgreSQL：`TestPostgresAssignProcessor`（隔离库 `itsm_init_test_v172_p0b_assign`，复用 `ITSM_SR_IDEM_DSN`）同库连跑三轮 PASS、零 SKIP。
## QA-0481 — 交付 CI 投影与服务请求 CI 关联分属两事务，投影持久化失败留下悬空引用（P1-C 业务引用一致性 / 事务一致性，V17.2 · 基准 `origin/main@bb8e18dcc`）

- **状态**：FIXED（已合并 #498，`3ced68578`）。
- **来源**：V17.2 §7 P1-C「验证服务申请、模拟资源交付、CI 投影……重点关注重复数据控制、投影失败的运营处理、不完整资源属性的识别与补齐，以及业务引用一致性」及 §1「事务一致性」。
- **复现**：`internal/services/provisioning_service.go` 的 `projectDeliveredResource` 在交付主事实提交后，先以独立事务 `linkServiceRequestCI` 写 `service_requests.ci_id`，再以另一事务 `persistCIProjectionOutcome` 写 `provisioning_tasks.result.cmdbProjection` 与 `provision.ci.projected` 审计。注入投影审计写入失败后，SR 已挂 `ci_id=501`，但任务结果与投影审计均无记录，形成悬空业务引用；`linkServiceRequestCI` 的写入错误还被仅告警吞掉。
- **根因**：「同一业务动作的多条路径/多个副作用必须同事务原子提交」判据的实例——交付后 CI 投影的三个落点（SR 关联、任务结果、审计）被拆成两个事务，且第一个事务吞错。
- **涉及代码**：仅 `itsm-backend/internal/services/provisioning_service.go`（`projectDeliveredResource` 删除独立关联调用、`persistCIProjectionOutcome` 同事务调用 `linkServiceRequestCITx`、`linkServiceRequestCITx` 返回 error）+ 既有 `provisioning_delivery_link_test.go` 追加用例（零新增 `_test.go`，不触发 C.6.4 产物面棘轮）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更；V17.2 §8 三条已确认规则未涉及。
- **修复**：把 `linkServiceRequestCITx(ctx, tx, …)` 收敛进 `persistCIProjectionOutcome` 的事务，与 `task.result.cmdbProjection` 和 `provision.ci.projected` 审计同事务提交；关联失败返回 error 让整笔投影事务回滚，主交付结论仍不被改判。`CiIDIsNil()` 首次关联幂等栅栏与「已由用户指定 CI 不被覆盖」的语义保持不变。
- **验收证据**：
  - **红绿测试**：`TestExecuteTaskCIProjectionOutcomeAndServiceRequestLinkAreAtomic` 注入投影审计失败，修复前 `service_requests.ci_id` 仍为 501 精确变红（`Should be zero, but was 501`），既有正控制 `TestExecuteTaskProjectsCIAndNotifiesDeliveryFinished` 保持绿；修复后两例全绿。
  - **反向验证**：把 `linkServiceRequestCITx` 中和回修复前的「独立事务先写关联 + 同事务调用改 `if false &&`」（保持可编译）→ 仅新用例精确变红、既有正例仍绿；`cp /tmp` + `cmp` 逐字节还原，`NEUTRALIZED` 计数 0。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresExecuteTaskCIProjectionOutcomeAndServiceRequestLinkAreAtomic` 用 `ITSM_PROV_CI_LINK_DSN` 隔离库 `itsm_init_test_v172_p1c_ci_link`，租户 code / 用户名 / 云账号 ID 带 `UnixNano` 后缀，1/1 PASS、**同库连跑三轮均 PASS**；未设 DSN 时 `t.Skip`（配合零 SKIP 哨兵），库名非 `itsm_init_test_` 前缀 fail-fast。
  - **回归**：`internal/services`、`handlers/provisioning`、`internal/layering` 整包全绿；`docs-gate`、`static-gates`、`changelog/validate.js`、`gate-at-head.sh` 与 `gofumpt` 结果见本轮 PR 记录。
## QA-0482 — 云发现待补全队列漏报必填属性枚举值不合规的资源，CI 投影 deferred 后无运营补录入口（P1-C 不完整资源属性识别与补齐 / 投影失败运营处理，V17.2 · 基准 `origin/main@bb8e18dcc`）

- **状态**：FIXED（已合并 #499，`680f85f17`）。
- **来源**：V17.2 §7 P1-C「验证服务申请、模拟资源交付、CI 投影、资源发现、CI 关系及变更影响分析的完整链路……重点关注重复数据控制、投影失败的运营处理、不完整资源属性的识别与补齐，以及业务引用一致性」。
- **复现**：在租户 `cloud_vm` 上定义必填枚举属性 `environment`（允许 `prod`/`stage`），云资源标签为 `{"responsible":"alice","environment":"production"}`。`DiscoveryCIProjector.Project` 返回 `CIProjectionDeferred`（`属性 环境 校验失败: 值 "production" 不在允许范围内`），但 `ListPending` 的 `satisfied` 判定只看「标签非空或有默认值」，判 `missing == 0` 而跳过该资源；`CompleteManually` 无入口可达，该云资源永久无法建账。
- **根因**：待补全队列与 `CIAttributeValidator.NormalizeAttributes` 的属性校验口径不对称——只对齐了必填存在性与默认值填充，未对齐 `effectiveEnumValues`（与 `normalizeAttributeValue` 同源）的枚举取值表校验。
- **涉及代码**：仅 `itsm-backend/handlers/cmdb/discovery_manual_completion.go`（`ListPending` 的 `satisfied` 判定与排除口径注释）+ 既有 `discovery_manual_completion_test.go` 追加用例（零新增 `_test.go`，不触发 C.6.4 产物面棘轮）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更；V17.2 §8 三条已确认规则未涉及。
- **修复**：`ListPending` 按 `NormalizeAttributes` 的真实通过条件计算有效值（缺值/空白用默认值，否则取标签值），并在 `def.EnumValues` 非空时按精确字符串匹配（与 `applyAttributeValidationRules` 同源）判定是否合规；不合规即标记 `Satisfied=false` 并计入 `MissingAttributeNames()`，运营补录合法值后 `CompleteManually` 建账成功。仍排除唯一值冲突等非属性补录原因的 deferred，避免误导运营。
- **验收证据**：
  - **红绿测试**：`TestListPendingIncludesInvalidEnumTag` 修复前 `Project` 返回 `deferred` 但 `ListPending` 为 `[]`（`"[]" should have 1 item(s), but has 0`）精确变红；既有 `TestListPendingExcludesPerProjectionRules` 等 4 例保持绿；修复后新用例（含补录合法值建账闭环）与既有回归全绿。
  - **反向验证**：中和枚举识别（`if false && satisfied && len(def.EnumValues) > 0`，保持可编译）→ 仅新用例精确变红、既有正例仍绿；`cp /tmp` + `cmp` 逐字节还原，`if false &&` 计数 0。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresListPendingIncludesInvalidEnumTag` 用 `ITSM_V172_PENDING_ENUM_DSN` 隔离库 `itsm_init_test_v172_p1c_enum`，租户 code / 资源 ID 带 `UnixNano` 后缀，库名非 `itsm_init_test_` 前缀 fail-fast、未设 DSN 时 `t.Skip`，**同库连跑三轮均 PASS**。
  - **回归**：`handlers/cmdb`、`internal/layering`、`middleware` 整包全绿；`gofumpt -l` 干净；`docs-gate`、`static-gates`、`changelog/validate.js`、`gate-at-head.sh` 结果见本轮 PR 记录。
## QA-0483 — 云发现 CI 投影失败不留痕且指纹未变轮次永不重试，失败资源成永久孤儿（P1-C 投影失败的运营处理 / 业务引用一致性，V17.2 · 基准 `origin/main@bb8e18dcc`）

- **状态**：FIXED（已合并 #500，`6ec8c86f2`）。
- **来源**：V17.2 §7 P1-C「重点关注重复数据控制、投影失败的运营处理、不完整资源属性的识别与补齐，以及业务引用一致性」。
- **复现**：租户有 `cloud_vm` 类型，云资源标签齐全（必填项可满足）。发现执行器 `applyResource` 先落 `cloud_resources`（指纹已前进），随后 `DiscoveryCIProjector.Project` 因非属性原因失败（如瞬时 DB 错误、类型在 resolve 与 create 间被删、`ErrCIAttributeValidation` 之外的校验错误）返回 `failed`：①`discovery_results` 行仍写 `status=applied` 且 `error_code/error_message` 为空，运营只看得到 applied + 空 `ci_id`，无从定位哪台资源、为什么；②下一轮发现指纹一致走 unchanged 短路，**不再调用 Project**——该资源不进待补全队列（必填项齐全，`missing==0` 被排除）、重跑发现也不再试，唯一痕迹是任务汇总的聚合计数 `ciFailed`。`RetryDiscoveryJob` 只重试失败作业，救不了成功作业里的投影失败。
- **根因**：两条既有判据的实例——①「同一业务动作的多个副作用必须留可定位的持久化痕迹」：`status=applied` 只表达云上事实已落库，CI 回写结果被降级成日志与聚合计数；②「自愈依赖状态可派生」：`resolveCITypeID` 注释写明「租户补上该 CI 类型后下一轮发现就该生效」，但 unchanged 短路让「下一轮」永远不会发生，指纹前进与投影失败之间没有补偿路径。
- **涉及代码**：仅 `itsm-backend/handlers/cmdb/` 三个生产文件——`discovery_ci_projection.go`（新增 `recordProjectionError`）、`discovery_job_executor.go`（create/update 落结果时留痕 + unchanged 轮次对未链接且类型已映射的资源重试投影）、`discovery_result_decisions.go`（人工应用路径同口径留痕）+ 既有 `discovery_job_executor_test.go` 追加用例（零新增 `_test.go`，不触发 C.6.4 产物面棘轮）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更（`error_code/error_message` 字段与 DTO 本就存在，仅补齐写入方）；V17.2 §8 三条已确认规则未涉及。
- **修复**：
  - **留痕**：`recordProjectionError` 把 `failed/deferred` 写进 `discovery_result.error_code`（`ci_projection_failed`/`ci_projection_deferred`）与 `error_message`（截断 400），三条写路径（执行器 create、执行器 auto-update、人工 `ApplyDiscoveryResult`）同口径；`skipped` 是刻意少建账的产品决策，只留日志。
  - **自愈**：unchanged 短路前，对「类型已映射且 `findLinkedCI` 为 nil」的资源重试 `Project`——覆盖投影瞬时失败、租户后补 CI 类型、人工删账三类可自愈场景；已链接的账不动（避免每轮无谓刷新放大写入与历史噪声）。副作用边界：人工删账的 CI 会在下一轮被重建——与既有 stale 往返路径语义一致（内容变化/缺失回归同样重建），不是新行为类。
- **验收证据**：
  - **红绿测试**：`TestDiscoveryJobExecutor_ProjectionFailureRecordedOnResult` 修复前 `expected: "ci_projection_failed", actual: ""` 精确变红；`TestDiscoveryJobExecutor_UnchangedRetriesFailedProjection` Part1 后独立红于 `"[]" should have 1 item(s), but has 0`（指纹未变不重试）；两段修复后全绿，既有正控制（`TestDiscoveryJobExecutor_EndToEnd`、`TestDiscoveryCIProjectionEndToEnd`、人工应用/待补全全套用例）保持绿。
  - **反向验证**：①中和 `recordProjectionError` 函数体（保持可编译）→ 两用例均变红；②中和 unchanged 重试块（`if false &&`）→ 仅自愈用例变红、留痕用例仍绿。两次均 `cp /tmp` + `cmp` 逐字节还原，`NEUTRALIZED` 计数 0。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresDiscoveryProjectionRetryOnUnchanged` 用 `ITSM_V172_PROJ_RETRY_DSN` 隔离库 `itsm_init_test_v172_proj_retry`（库名非 `itsm_init_test_` 前缀 fail-fast 拒连），租户 code / 资源 ID 带 `UnixNano` 后缀，**同库连跑三轮均 PASS**（2.16s / 0.86s / 0.98s）；未设 DSN 时 `t.Skip`（配合零 SKIP 哨兵）。
  - **回归**：`handlers/cmdb`、`internal/layering`、`middleware` 整包全绿（带 DSN 复跑）；`gofumpt -l` 干净；`docs-gate`、`static-gates`、`changelog/validate.js`、`gate-at-head.sh` 结果见本轮 PR 记录。
## QA-0485 — 云发现已链接 CI 的更新失败后指纹未变轮次永不重试，云上新属性永久无法回写（P1-C 云自动发现更新失败恢复，V18 · 基准 `origin/main@6ec8c86f2`）

- **状态**：FIXED（已合并 #505，`f1aa4283a`；未部署）。
- **来源**：V18 任务书 P1-C「第一次云发现创建 CI → 云资源属性变更 → 注入 CI 更新失败 → 下一轮发现指纹不变 → 解除故障 → 验证 CI 能够恢复到正确状态。避免无条件重复写 CI，不得反复创建相同配置项」。
- **复现**：租户有 `cloud_vm` 类型且资源已建账。第二轮云资源属性变更（如 ResourceName `web-lur-1`→`web-lur-2`）触发 auto-update 路径：`applyResource` 先写 `cloud_resources`（`SourceFingerprint` 已前进到新指纹）再 `Project`，注入 `UpdateCI` 失败后仅靠 QA-0483 的 `recordProjectionError` 留痕（`error_code=ci_projection_failed`）。第三轮云上内容不再变化 → 指纹相等走 unchanged 短路，但 QA-0483 的自愈条件是 `findLinkedCI == nil`（只覆盖未建账资源），**已链接 CI 的失败更新永不重试**——CI 属性永久停留在旧状态，云上新属性回写无路径。
- **根因**：自愈判据的状态空间不完整——「未建账」是一种可派生状态（`findLinkedCI`），而「已链接但上次回写失败」没有对应的可派生态：失败留痕在 `discovery_results.error_code`，但 unchanged 短路从不读它；指纹前进与回写失败之间缺少补偿路径（QA-0483 只补了 create 半边）。
- **涉及代码**：仅 `itsm-backend/handlers/cmdb/` 三个生产文件——`repository.go`（接口新增 `FindLatestUpdateResult`）、`repository_impl.go`（按 tenant+identity+afterHash 取最新 update 行，不过滤错误码，镜像 `FindPendingDiscoveryResult` 形状）、`discovery_job_executor.go`（unchanged 分支：已链接且最新 update 行仍带 `ci_projection_failed` 时重试 `Project`，成功补恢复行收口）+ 既有 `discovery_job_executor_test.go` 追加用例与 `service_test.go` mock 新方法（零新增 `_test.go`，不触发 C.6.4 产物面棘轮）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更；V18 保留的三条产品规则未涉及。
- **修复**：
  - **重试条件**：unchanged 分支在「类型已映射 + 已链接」时查该身份+指纹下最新一条 `action=update` 结果行，其 `ErrorCode == ci_projection_failed` 即重试 `Project`——覆盖执行器 auto-update 失败与人工 `ApplyDiscoveryResult` 回写失败（两者都留下 `afterHash=当前指纹` 的失败行）。
  - **收口防放大**：重试成功（`updated` 且 `CIID>0`）补一条恢复行（`action=update`、`status=applied`、无错误码、`before==after==当前指纹`、`diff.op=ci_projection_recovered`），成为该指纹下最新 update 行后失败留痕不再命中，后续轮次自然停止——恢复后每轮 `ciUpdated=0`、零结果行写入；失败行本身保留，事故痕迹不丢。
  - **不重复建账**：重试走 `Project` 的已链接分支（`updateCI`），全程不触 `CreateCI`；四轮测试每轮断言 CI 数量恒为 1。
- **验收证据**：
  - **红绿测试**：`TestDiscoveryJobExecutor_LinkedCIUpdateFailureRecoversOnUnchanged` 修复前精确变红于第三轮 `expected: 1, actual: 0`（`ciUpdated`——指纹未变不重试），前两轮控制组（建账成功、失败留痕、CI 停旧态）保持绿；修复后四轮全绿，QA-0483 既有两用例（`ProjectionFailureRecordedOnResult`、`UnchangedRetriesFailedProjection`）无回归。
  - **反向验证**：中和重试判据（`failed.ErrorCode == "never_equals_neutralized"`，保持可编译）→ 同一断言行精确变红；`cp /tmp` + `cmp` 逐字节还原。
  - **真实 PostgreSQL**：`TestPostgresDiscoveryLinkedCIUpdateRecovery` 用 `ITSM_V18_P1C_DSN` 隔离库 `itsm_init_test_v18_p1c`（库名非 `itsm_init_test_` 前缀 fail-fast 拒连，负例已实测 FAIL），租户 code / 资源 ID 带 `UnixNano` 后缀，**同库连跑三轮均 PASS**（2.23s / 0.86s / 0.86s）；未设 DSN 时 `t.Skip`（配合零 SKIP 哨兵）。
  - **回归**：`handlers/cmdb`、`internal/layering` 整包全绿；`go build ./...` 通过；`gofumpt -l` 干净；`git diff --check` 无空白错误。


## QA-0484 — 管理角色在已分派服务请求上被归属守卫 403 阻断，接管/改派/交付全失效（P0 业务可用性 / 履约责任归属，V17.2 · 基准 `origin/main@823ff86f9`）

- **状态**：FIXED（已合并 #503，`489b5fdf9`；未部署）。
- **来源**：`docs/api-reference.md` 与 `canOperateServiceRequest` 注释均已确认「管理角色（管理员/超级管理员）可推进全租户申请」，QA-0480 交付的分派入口与既有状态推进共用同一写面资格判定；回源码核对发现实现与已确认语义不一致（#503 交付时补登本条目，其会话未写台账）。
- **复现**：管理员对 `processor_id` 已是他人（agent/technician）的 `provisioning` 单据调用 `PUT /api/v1/service-requests/:id/status` 或 `POST /api/v1/service-requests/:id/assign` → HTTP 403（业务码 2003），状态仍为 provisioning，管理员无法接管、改派或推进交付。修复前 SQLite `TestStatusRowScope/admin_overrides_request_owned_by_another` 403/2003、`TestAssignProcessor` 步骤 10 返回 403 而期望 200。
- **根因**：`canOperateServiceRequest` 把「已归属他人不得抢单」守卫无例外施加于所有角色。该守卫本意是防普通服务台/技术人员互相抢单导致履约责任无主（QA-0472 边界），却连带把与读面 `DataScopeAll` 同口径的管理角色也挡住，形成「读面看得见、写面推不动」的不对称——与 QA-0476「读面无入口」互为镜像（那次是读面窄于写面，这次是写面窄于已确认语义）。
- **修复**：`canOperateServiceRequest` 在 `isServiceRequestOperator` 之后增加 `isServiceRequestAdmin(actorRole)` 例外——管理角色（admin/super_admin）可操作全租户已分派单据；普通服务台/技术人员的抢单守卫、manager/end_user 403、跨租户 404、版本 CAS 唯一责任人约束均不变。同步 `UpdateStatus` / `Assign` / `canOperateServiceRequest` 三处注释与已确认语义一致。零 schema / 迁移 / 路由 / 权限码 / DTO / 前端变更。
- **验收证据**：修复前 SQLite 两例精确变红（403/2003 与 403 vs 200）；修复后 SQLite PASS；真实 PostgreSQL 17 隔离库 `TestPostgresStatusRowScope` + `TestPostgresAssignProcessor` 2/2 PASS、0 SKIP；反向中和（仅摘除 4 行 admin 例外）→ 仅两新例变红、既有 19 例全绿，`cp`+`cmp` 逐字恢复；整包 `handlers/service_request` + `internal/layering` PASS，`go build` / `go vet` / pinned gofumpt / docs-gate --strict 10/10 / static-gates 8/8 通过。
- **文档同步**：#503 交付时 `docs/api-reference.md` 分派节（QA-0480）被活跃会话认领，未越界写入；本条目所在 PR 顺带把该节「仅尚未归属或当前经办人本人可分派」补正为与实现一致的管理角色例外口径。
# 商业化缺陷 Backlog

> 每项必须有：ID / 级别 / 影响范围 / 复现 / 根因 / 涉及代码 / 修复 / 回归 / 验收证据。
> 未验证的修复写「待回填」，不得预写「已通过」。

> **2026-12-19 台账恢复说明**：本文件曾在 `89b916cce`（合并 `origin/main` 进 `fix/v4-r104-rating-stats-tenant`
> 的 merge 提交）中因冲突解决误选「整文件替换」，一次性删除 728 行、44 条已修缺陷的完整验收证据，
> 并经 PR #322 合入 main；此后 main 上只剩 1 条（QA-0367）。本次从 git 历史逐条恢复：
> 基线取 `dfa79957f`（含 46 条的最全版本）、`2ac360674`（QA-0346）、`3a449b3a0`，
> 再并入 main 的 QA-0367、PR #332 的 QA-0360，共 55 条。
> 新登记条目（QA-0363 门禁盲区、QA-0365 跨租断言前提不成立）随各自实现 PR 提交，不在本文件。
> 同一编号曾被复用于两个不同缺陷（QA-0309 / 0336 / 0338 / 0340 / 0341 / 0342），
> 本次统一加 `a`/`b` 后缀区分，**正文内的交叉引用仍写原编号**——仅标题行带后缀。
> 缺陷编号规则见 `docs/audit/product-audit.md`；新增缺陷请勿复用已占用编号。
>
> **2026-12-19 测试矩阵恢复说明**：`docs/quality/test-coverage-matrix.md` 存在同源的截断问题
> ——main 上该文件被缩到 17 行（仅剩 r126 一节），而历史执行记录共 41 节 / 720 行。
> 本次一并恢复：以 PR #342 分支版本为基线（41 节中含 §r129），并入 PR #343 的
> §r130 与 PR #344 的 §r131，以及 main 的 r126 节。三个 PR 的共有节逐字相同
> （交叉验证：共有节内容差异为 0），恢复内容不引入任何新结论。

## QA-0384 — 审批组四条写路径按主键裸写跨租改写/销毁他租组（P1，P0-04 写路径租户谓词缺失）

- **严重程度**：P1（P0-04 租户数据边界；读校验通过后按全局主键 UPDATE/DELETE，读与写之间行归属变化时本租请求可改写/删除他租组、往他租组挂成员或移除他租组成员）。
- **影响范围**：`itsm-backend/handlers/group/service.go` 的四条写路径——`UpdateGroup`（PUT `/api/v1/groups/:id`）、`DeleteGroup`（DELETE `/api/v1/groups/:id`）、`AddUserToGroup`（POST `/api/v1/groups/:id/members`）、`RemoveUserFromGroup`（DELETE `/api/v1/groups/:id/members`）。四者都先按 `ID + TenantID` 做读校验，随后用 `UpdateOneID`/`DeleteOneID` 按全局主键写。
- **复现步骤**：① 建租户 A/B 与 A 租用户；② 在 A 下建审批组；③ 在读校验与写之间把组行迁到 B 租（ent Query 拦截器在首次 `GroupQuery` 命中后执行 `SetTenantID(B)`，确定性复现 TOCTOU）；④ 以 A 租调用四条写路径 → 修复前全部返回 nil（HTTP 200），B 租组的描述被改写 / 组被删除 / 成员被增删。
- **根因**：读校验与写语句分离，写侧没有租户谓词。与 QA-0376（change_review 评审组成员写路径）同族，是读面富化家族（QA-0346…QA-0382）之外独立的**写路径越权面**。
- **额外发现（ent 语义）**：`UpdateOneID(...).Where(tenant).AddMembers(u)` 的**纯边更新**不会执行带谓词的 UPDATE——ent `sqlgraph.updater.node` 在 `update.Empty()` 时跳过谓词直接改边；因此边写路径必须同时写一个字段（`SetUpdatedAt`）让带租户谓词的 UPDATE 真实执行。反向探针 E（仅保留 `Where`、去掉 `SetUpdatedAt`）仍为假绿，已纳入证据。
- **涉及代码**：仅 `itsm-backend/handlers/group/service.go`（四处写语句）+ 新增 `handlers/group/write_path_tenant_guard_test.go`（5 例）+ `internal/layering/testdata/user_enrichment_exceptions.tsv` 行号指纹 1 行（新增 `time` import 使 `ListGroups WithMembers` 由 `75:3` 移至 `76:3`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变。
- **修复**：四条写语句把 `group.TenantIDEQ(tenantID)` 钉在 UPDATE/DELETE 上；写侧未命中（`ent.IsNotFound`）返回与读校验相同的「组不存在或无权访问」，不新增状态码；边写路径叠加 `SetUpdatedAt(time.Now())`。
- **回归用例**：`TestUpdateGroupWriteCarriesTenantScope`、`TestDeleteGroupWriteCarriesTenantScope`、`TestAddUserToGroupWriteCarriesTenantScope`、`TestRemoveUserFromGroupWriteCarriesTenantScope`（ent Query 拦截器确定性制造 TOCTOU + 断言他租行外部事实未变）、`TestGroupWritesSameTenantStillSucceed`（本租正控制，防「一律拒绝」式伪修复）。
- **验收证据**：修复前 4 例精确红（`An error is expected but got nil`）、正控制绿；反向注入 A/B/C/D 各只摘一处写侧谓词（`MATCH_COUNT=1` 可编译）→ 各自仅对应负例红、其余绿（判别力独立）；探针 E（仅摘 `SetUpdatedAt` 保留 `Where`）红；`cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL`（SHA256 `5720da3ae50233ebd2f76f9d924bbb28ac1be74b51aa45dfb01cbf0829384b14`）；`go test ./handlers/group ./internal/layering -count=1` PASS；`check-repo-go-quality.sh` PASS（gofumpt v0.7.0 / vet / build）。详见测试矩阵 r151 节与 `output/v7.11-r151-commercial-quality-report.md`。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补审批组写路径单点。

## QA-0381 — BPMN 候选审批组跨租成员泄漏（P1，P0-01 工作流待办归属 + P0-04 租户隔离）

- **严重程度**：P1（流程可发布、任务可创建，但候选审批人可落到他租账号；不直接篡改工单状态，故非 P0）。
- **影响范围**：`GroupResolver.ExpandGroupsToUsers` 的全部消费方——BPMN 任务实例化写入 `candidate_users`（`bpmn_process_executor.go:1219`）、审批链求值（`approval_chain_evaluation.go:324`）、审批服务（`approval_service.go:661`）、工单工作流（`ticket_workflow_service.go:1670`）；发布期就绪判定 `approversForGroupName` 同口径。
- **复现步骤**：① 建租户 A/B 及各自用户；② 在 A 下建审批组，把 B 的活跃用户挂进该组 M2M（模拟历史脏边/误配）；③ 用 A 租户调用 `ExpandGroupsToUsers(ctx, tenantA, "approvers-qa0381")` → 修复前 `userIDs=[A,B]`、用户名 CSV 回显 `STRANGER-B`；④ 同一组在发布期被判「可发布」，与运行时不应分派他租用户的事实不对称。
- **根因**：`Group.Query().Where(group.TenantID(tenantID))` 正确，但 `WithMembers()` 只加载 M2M 关联用户，不带租户谓词；`ActiveGroupMembers` 只过滤 `Active`，不校验 `TenantID`。守卫例外清单（QA-0374）曾把这两处登记为「待验证实例租户边界」。与 QA-0380（组成员读面泄漏）是同一条边的**不同消费点**：QA-0380 修展示，本项修工作流候选解析。
- **涉及代码**：`itsm-backend/service/bpmn/bpmn_group_resolver.go`、`itsm-backend/internal/services/bpmn_process_definition_service.go`；回归在 `service/bpmn/group_resolver_tenant_test.go`（新增）与既有 `internal/services/bpmn_publish_approval_readiness_test.go`（并入，C.6.4 388 不变）；守卫例外清单 2 进 0 出。零 schema/迁移/路由/权限码/API 契约/前端变更。
- **修复**：两处 `WithMembers()` 改为 `WithMembers(func(q *ent.UserQuery){ q.Where(user.TenantIDEQ(tenantID)) })`，谓词随 request 租户下推到 SQL；查不到即视为本租无成员，保留 fail-closed 诊断，不回退裸主键。
- **回归用例**：`TestExpandGroupsToUsersTenantScope`（他租 ID/用户名不出现在候选 + 本租成员正控制）、`TestPublishApprovalReadiness_CrossTenantMemberNotApprover`（混杂组可发布且只有他租成员时不可发布 + 诊断文案）。
- **验收证据**：红前置两例精确红（`[]int{1,2} should not contain 2`；`Should be false` / reason 空）；两路反向注入（分别中和一处谓词，`MATCH_COUNT=1` 可编译）各自精确红且另一例仍绿；`cp`+`cmp` 两次逐字恢复 BYTE_IDENTICAL；守卫 `go test ./internal/layering -run TestReadFaceEnrichment` PASS（retire 2 条旧指纹后棘轮仍绿）。命令与结果见测试矩阵 r145 节。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补工作流候选解析与发布判定两处单点。存量脏成员只读检查尚未对生产环境执行。

## QA-0377 — 自动化规则创建人跨租户引用（P1）

- 复现与根因：租户 A 的规则引用租户 B 的用户。单列外键不保证租户一致，旧查询可返回 B 的身份，创建也未验证归属。
- 修复：[PR #362](https://github.com/heidsoft/itsm/pull/362) 在 ticket_automation_rule_service.go 约束创建人查询，拒绝无效写入。
- 回归与证据：见测试矩阵 QA-0377。历史数据只读检查见 itsm-backend/sql/check_ticket_identity_scope.sql，尚未对存量环境执行。

## QA-0301 — 事务内二次借连接缺少静态防线（P1）

- **影响范围**：任何「已开启 `*sql.Tx`/`*ent.Tx` 后调用 `database.WithTenantSQL`」的代码路径。
  池=1 时请求静默挂死（无 error/无日志/无超时）；池=N 时并发占满池，退化为偶发慢。
- **复现步骤**：r25 原缺陷在 `handlers/change.TransitionStatus`：单连接池下点「通过/驳回」，请求永不返回。
  本轮缺陷形态是**防线缺失**：构造任意持有 tx 的函数调用 `WithTenantSQL`，现有门禁不会失败。
- **根因**：r25 只修了已发现的两处调用点；没有静态守卫，后续把池读包进事务会重新引入同类挂死。
- **涉及代码**：`itsm-backend/database/tenant_sql.go`、`itsm-backend/handlers/change/service.go`（已修）；
  守卫落在 `itsm-backend/internal/layering/tx_connection_scope_guard_test.go`。
- **修复**：新增 AST 守卫——函数持有事务句柄（`*sql.Tx`/`*ent.Tx`，或 `BeginTx`/`Begin`/`Tx`/`RawTx` 赋值）
  且同一函数体出现精确命名 `WithTenantSQL` 调用 → FAIL。`WithTenantSQLTx` 不算；注释文本不算。
- **回归**：`TestTxScopeGuardAnalyzerFixtures`（5 阳性 / 5 阴性夹具自证分析器）+
  `TestProductionCodeHasNoTxScopePoolBorrow`（全仓生产文件零违规 + 扫描数下限防假绿）。
- **验收证据**：11 夹具 + 全仓扫描 PASS；反向注入精确命中 `database/zzz_guard_probe_tmp.go:10`
  并 EXIT=1，删除后复绿。命令与结果见 `test-coverage-matrix.md`，PR body 记录注入过程。

## QA-0374 — 读面用户富化裸主键反查缺静态防线（P1，防线缺失 / 预防）

**更新（da23fc4a6）** 当前实现按 Go 语法树及 Ent 用户关联逐处核对例外。文件、调用位置、函数、方法与表达式摘要必须匹配，新增调用与失效例外均会失败。历史例外只表示待复核，不代表安全。

### 初版历史记录（已被上述实现取代）


- **严重程度**：P1（不直接产生新的泄漏点，但已有十次同族复发，缺守卫意味着第十一次必然发生）。
- **影响范围**：`itsm-backend/handlers/`、`internal/services/`、`service/` 下全部生产 `.go` 文件（当前 494 个）。任何新增的 `.User.Get(ctx, id)` / 无谓词 `WithUser()` / `WithUploader()` 富化点都不会被 CI 拦截。
- **复现步骤**：① 在任一生产文件新增一个函数，写 `_, _ = c.User.Get(ctx, id)`；② 运行 `go test ./internal/layering -run TestReadFaceEnrichmentScopeRatchet`；③ 修复前该目录无任何守卫，命令只跑既有测试、不会因新调用失败（缺陷=防线缺失）。历史证据：QA-0346/0350/0351/0352/0368/0369/0370/0371/0372/0373 十次逐函数修复，均无预防机制。
- **根因**：逐点修复模式只覆盖已发现的函数；读面富化是「主查询带租户谓词、展示字段另走裸主键反查」的独立越权面，代码评审与运行时测试都无法保证下一个人不重复。
- **涉及代码**：新增 `itsm-backend/internal/layering/read_face_enrichment_scope_guard_test.go`；零业务代码 / schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：新增棘轮守卫——扫描上述三个目录的生产 `.go`（排除 `_test.go`），精确匹配 `.User.Get(` 与零参数 `WithUser()`/`WithUploader()`；命中总数从 `origin/main@29eb9a34d`（#359 合入后）实测基线 23 起只允许下降，上升即 FAIL 并列出文件与计数。`User.Query().Where(...TenantID...)` 与带回调的 `WithUser(func(q *ent.UserQuery){...})` 不计入；扫描文件数下限 400、命中文件数下限 10，防目录缺失/过滤过宽导致空守卫。
- **回归用例**：`TestReadFaceEnrichmentScanner_DetectsBareCalls`（3 处裸调用精确命中）、`TestReadFaceEnrichmentScanner_IgnoresScopedCallsAndTests`（租户收窄形态不计入、`_test.go` 排除）、`TestReadFaceEnrichmentScopeRatchet`（全仓 23≤23 + 下限防假绿）。
- **验收证据**：三例修复后全绿；反向注入 A（中和 `User.Get` 正则）精确红 2 vs 3、B（中和 `WithUser|WithUploader` 正则）精确红 1 vs 3、C（向生产文件注入一条真裸调用）棘轮精确红 24>23；四次均 `cp`+`cmp` 逐字恢复 BYTE_IDENTICAL。命令与结果见 `test-coverage-matrix.md` §r139。
- **注释处理**：扫描器用 `go/scanner` 抹除注释 token（保留偏移），避免上游 #359 在注释里写旧调用串被误计；反向注入 D（跳过抹除）精确红 2 vs 0。
- **未闭合**：现有 23 处中部分为认证路径/存在性校验/审计姓名富化，本轮不批量改写（避免无关重构）；两租户 IDOR 全矩阵、真实 PG、Playwright E2E 未执行，Gate 4 仅补静态防线。

## QA-0302 — 潜伏的 22 处池读未纳入事务感知（P2，潜伏）

- **影响范围**：`internal/services/dashboard_repository.go`（3 处）、
  `handlers/cloudsignal/repository_impl.go`/`bridge_repository.go`（19 处）等。
- **复现步骤**：当前均为独立请求路径，**不构成现网缺陷**；把它们包进 `WorkflowTx` 即变成 QA-0301。
- **根因**：`WithTenantSQL` 的契约前提是「调用方没有事务」，无类型系统约束。
- **涉及代码**：上述 22 处调用点；`database.WithTenantSQLTx` 是既有正确形态。
- **修复方案**：不批量改写（避免无关重构）；由 QA-0301 守卫在包事务时阻断，按需逐个迁移。
- **回归**：守卫的阳性夹具覆盖「BeginTx 局部 + 池读」与「RawTx 包装 + 池读」。
- **验收证据**：`grep -rn 'WithTenantSQL(' itsm-backend --include='*.go'` 静态清单。

## QA-0303 — 值班人员确认机制缺失（P0，能力缺口）

- **影响范围**：事件受理到 SLA 计时之间的责任边界。无确认动作即无法证明「故障已被正式受理」。
- **复现步骤**：`handlers/on_call` 存在排班 CRUD，但工作区成熟度矩阵登记「人员确认机制 = L0」，
  未找到确认/拒绝/超时升级入口。本轮仅静态核对，未做浏览器复现。
- **根因**：值班通知只有投递侧，缺人员回执状态机与 SLA 计时联动。
- **涉及代码**：`handlers/on_call/`、`internal/services/notification*`、SLA 计时入口（待定位）。
- **修复方案**：作为独立业务闭环切片实施，需先定审批语义与幂等/审计契约，不并入本轮。
- **回归**：待实现时补「确认→SLA 启动 / 拒绝→退回 / 超时→升级」三态判别用例。
- **验收证据**：本轮**未通过**；`SELECTED_LOOP.md`（工作区未跟踪文件）仅说明已选该闭环，非实现证据。
- **r72 更新（2026-12-12）**：三态回执契约已定稿入库（[docs/engineering/qa-0303-oncall-ack-contract.md](../engineering/qa-0303-oncall-ack-contract.md)）：
  pending/acknowledged/declined/escalated 四态闭集、幂等键 `(tenant_id, target_type, target_id)`、
  version CAS、审计字段、SLA 起算点方案 A/B（**待产品拍板，默认推荐 A**）、四切片实施计划。
  「需先定契约」的停滞根因已解除；实现（Slice A 领域内核起步）待 §5 拍板后启动。
  QA-0303 保持 P0 未闭合直至 Slice A–D 全部验收通过。
- **r79 更新（2026-12-13，本轮）**：按方案 A（保守，零 SLA 口径变更）完成 Slice A–D 实现：
  四态状态机 + 原生 SQL 迁移（唯一键/CAS/租户谓词）+ 4 路由 + `on_call:acknowledge` + 审计 +
  邮件派单幂等建 pending + 超时 CAS 升级 + 值班工作台前端；并修复审计发现的 `EscalateOverdue`
  死代码（新增 `AckDispatcher.RunEscalationWorker` 逐租户接线，反向验证中和后精确红）。
  **状态：实现完成、PR 待人工审批合并；P0 尚未闭合**（合并后 main 复跑门禁 + QA-0305 场景 A/B
  E2E 证据包方可关闭）。新发现 P1 `R79-2`：回执状态已 CAS 升级但审计 sink 失败时，调用方收到 500、
  重放得到 409，责任凭证与反馈不一致（`acknowledgement_service.go` decide/审计段）——登记下一轮，
  本批未修。详见 `docs/audit/product-audit.md` §3/§5。
- **r82 更新（2026-12-14，QA-0303 已合并 main / mergeCommit 9ee209fb6）**：`R79-2` 已修复——
  状态 CAS 与审计 INSERT 合入同一 PostgreSQL 事务（`DecideWithAudit` + `RecordAckTransitionTx`），
  审计失败整笔回滚、状态回 `pending`、同 version 可安全重放；确认/拒绝/升级三路径统一经
  `decideAtomically`。真实 PG 双路径回归 + 反向验证（中和后精确红、逐字恢复）通过。详见
  `docs/audit/product-audit.md` §9。QA-0303 的 P0 实现与证据链一致性均已闭合；
  余 QA-0305 场景 A/B E2E 证据包（前置 prod 重建）待验收。

## QA-0304 — 主工作树并行 WIP 污染提交快照（P1，流程）

- **影响范围**：主工作树 `/Users/heidsoft/Downloads/research/itsm` 当前有 12 个未提交文件
  （`ticket_comment/*`、`datascope.go`、`router/*`、`middleware/ticket_read_scope*` 等）。
- **复现步骤**：在该树提交任一 tracked Go 文件，若其依赖未跟踪的 `ticket_read_scope.go`，
  快照在 CI 全新检出后会编译失败。
- **根因**：多会话共享工作树；没有每轮隔离。
- **涉及代码**：`git status --short` 输出所列文件。
- **修复**：本轮改用独立 worktree（`fix/v4-r30-tx-scope-guard`），从 `origin/main` 拉出；
  不动主工作树任何文件。
- **回归**：PR diff 文件清单核对（`gh pr diff --name-only`）。
- **验收证据**：`git worktree list` 与 PR 文件清单。

## QA-0305 — 场景 A–G 端到端证据缺失（P1，交付）

- **影响范围**：Gate 3 / Gate 6；客户验收无法签字。
- **复现步骤**：`tests/e2e/` 有 74 个 spec，但本轮未执行任何浏览器用例；
  无截图、Trace、Network Log、关键 DB 状态与审计记录的同场景串联证据。
- **根因**：自动化金字塔已有骨架，缺「按场景组织的可重复执行证据包」。
- **修复方案**：后续轮次逐个场景跑真实浏览器并落证据包；禁止直接改数据库代替用户操作。
- **验收证据**：本轮**未通过**，不得标记 E2E Passed。

## QA-0306 — 空卷首装门禁不校验身份/RBAC/服务目录基线（P1，门禁漏检，r31 已修复）

- **影响范围**：Gate 3 / Gate 5；P0-02「系统管理员、租户、组织、角色、权限、菜单、服务目录」初始化链在门禁视角不可见。
- **复现步骤**：在 r31 之前的 `scripts/fresh-install-gate.sh` 上，门禁只断言迁移入账/checksum、BPMN 模板、流程绑定、运营索引；把 seeder 的 `identity-rbac` 组件整体跳过（或削弱其内部 verify）后，`itsm-init` 仍可能退出 0，门禁照样 PASS。这不是假设：组件 apply/verify 是否在 CI 中被触发，门禁没有任何 SQL 级反证。
- **根因**：门禁断言集与初始化验收清单不对齐；把「seeder 自报成功」当成「基线真的落库」。
- **涉及代码**：`scripts/fresh-install-gate.sh`（唯一改动）；seeder 侧 `itsm-backend/pkg/seeder/initialization_adapter.go:87-115` 提供组件 apply/verify，未改动。
- **修复**：新增平台租户 `code=default`、启用且 `role=super_admin` 的 admin、`super_admin` 角色三处精确断言；并对 roles/permissions/menus/role_permissions/departments/teams/service_catalogs/service_catalog_items 加保守下限（来自空卷实测 20/173/101/745/14/10/22/16，阈值约取 7 成）。下限而非等值，避免客户自定义配置使升级场景误报。
- **回归**：`GATE_RUN_ID=r31verify1` 与 `r31final` 两次空卷门禁 PASS；`bash -n` 通过；docs-gate 8/8。
- **验收证据**：判别性探针在一次性门禁库把 admin 置为非启用、删光基线 menus，同 SQL 返回 `admin=0` / `menus=0`（两条新断言均会 FAIL）；探针库随即销毁。完整命令见 `test-coverage-matrix.md` §3b；首装日志 `reports/fresh-install-gate/2026-12-09-run-r31fresh1/itsm-init.log`。

## QA-0307 — 升级矩阵配置软删后重存丢失（P1，API 成功但状态错误）

- **影响范围**：SLA 升级策略配置（`escalation.matrix`）。管理员经 `DELETE /system-configs/:id` 软删该配置后，
  再通过 `PUT /escalation-matrices` 重新保存：HTTP 200，但下一步 `Load` 仍返回「未配置」→ 静默回落到默认矩阵。
  运维以为自定义升级链已生效，实际回归默认值；故障升级策略在真正需要时不会按配置执行。
- **复现步骤**：① 租户 A 保存自定义升级矩阵；② 用 system-configs 删除端点软删该行（`deleted_at` 置非 NULL）；
  ③ 再次保存新矩阵（返回成功）；④ 读回矩阵 → 得到默认矩阵。
- **根因**：`Load` 以 `DeletedAtIsNil()` 判定可见行，而 `Save` 的「存在性」查询只按 `(tenant_id, key)` 定位，
  命中软删行后只更新 value、`deleted_at` 不清空 → 行仍对 `Load` 不可见。`Delete` 同样不过滤软删行，
  把历史软删行物理删除，抹掉审计痕迹。
- **涉及代码**：`itsm-backend/handlers/escalation_matrix/escalation_matrix_store.go`（`Save` / `Delete`）；
  唯一索引 `uq_system_configs_tenant_key` 是 `WHERE deleted_at IS NULL` 部分索引，软删行与可见行可共存。
- **修复**：`Save` 与 `Delete` 的存在性查询统一加 `systemconfig.DeletedAtIsNil()`，与 `Load` 同口径；
  `Save` 走创建分支时由部分唯一索引保证同租户仅一行可见。
- **回归**：`escalation_matrix_store_softdelete_test.go` 三例——软删后重存可读回、Delete 不清物理软删行、
  租户隔离对照。
- **验收证据**：修复前两断言精确红；反向注入分别移除 Save/Delete 谓词各精确红，`cmp` 逐字恢复；
  修复后三例全绿、相关三包 `go test` 全绿。详见 `test-coverage-matrix.md` §5。

## QA-0308 — SLA 多级升级一次扫描只升到 L1（P1，超时升级失效）

- **影响范围**：`EscalationService.processSLAEscalations` 的多级连续升级。默认 critical 矩阵 L1/L2/L3 分别在 15/30/60 分钟触发；一条已跨多级的告警在单次扫描中只推进到 L1，L2/L3 的通知与升级被推迟到后续轮询周期，严重时故障升级永远到不了正确的责任层级。
- **复现步骤**：① 创建 critical 工单 + 启用升级的 SLA 规则；② 建一条 `escalation_level=0`、`created_at` 为 70 分钟前的告警（跨 L1/L2/L3）；③ 调用一次 `processSLAEscalations`；④ 读回告警 → 级别停在 1 而非 3。日志把 L2 误记为 "claimed by concurrent scan"。
- **根因**：`escalateToLevelByMatrix` 的 claim-once CAS 以 `alert.EscalationLevel` 为期望值做条件更新；循环内 L1 成功后落库为 1，但内存快照 `alert` 从未更新，下一轮 L2 的 CAS 仍以 0 为期望值 → 0 行命中 → `ErrEscalationLevelClaimed` → `break`，循环提前终止。日志据此误判为并发副本抢先。
- **涉及代码**：`itsm-backend/handlers/escalation_matrix/escalation_service.go`（`processSLAEscalations` 循环）。
- **修复**：仅在拿到推进权后，循环内同步 `alert.EscalationLevel = nextLevel.Level`，使下一次 CAS 以最新落库级别为期望值；落败副本仍走原 `break` 跳过语义，claim-once 去重不变。零 schema/迁移/权限码/路由/API 契约变更。
- **回归**：`escalation_multilevel_test.go` 两例——单次扫描推进到 L3、重复扫描幂等不越级；并复跑 `TestEscalateToLevelByMatrix_ClaimOnce` 证明去重未破坏。
- **验收证据**：修复前两断言精确红（停在 L1/L2）；反向注入移除该赋值行（匹配数=1）后两例精确红、EXIT=1；`cp`+`cmp` 逐字恢复后全绿。详见 `test-coverage-matrix.md` §4。

## QA-0309a — 工作流实例列表不可达第 51 条起、接口失败伪装为空（P1，可观测性失真）

- **影响范围**：`/workflow/instances` 运维监控页。后端 `GET /api/v1/bpmn/process-instances` 已支持 page/pageSize 与 total，但页面固定 `page:1,pageSize:50`、Table 用本地 `pageSize:10`，第 51 条起无任何入口可达；实例接口失败时 `setInstances([])` 且渲染无 error 分支，显示「暂无工作流实例」而统计卡仍保留上次数字——把「拉取失败」谎报成「没有实例」。
- **复现步骤**：① 造 >50 条实例，打开页面 → 分页器只覆盖 50 条、无第 6 页；② mock `getInstances` reject → 页面显示空态、统计卡未清零。
- **根因**：服务端 `total` 被丢弃 + 本地分页；catch 分支只清列表不清错误态，渲染三元表达式无 `listError`。
- **涉及代码**：`itsm-frontend/src/app/(main)/workflow/instances/page.tsx`（`loadData`、Table `pagination`、`LoadingEmptyError` state）。
- **修复**：页长统一为 10，`loadData(page=1)` 传服务端分页并消费 `total`；分页器受控翻页，失败时进入 error 态、清空列表/total/统计并保留重试入口。零 schema/迁移/权限码/路由/API 契约变更。
- **回归**：`workflow/instances/__tests__/page.test.tsx` 新增两例（服务端分页可达第 2 页、失败错误态与重试），原有防抖/乱序两例保留。
- **验收证据**：修复前 2 新例精确红（pageSize=50≠10；找不到「实例列表加载失败」），既有 2 例绿；两路反向注入各精确红 1 例、`cmp` 逐字恢复后 4/4 绿；`tsc`/eslint/lint:antd 干净。详见 `test-coverage-matrix.md` §6。

## QA-0309b — 工作流实例详情页把接口失败伪装成无数据（P1，前端可用性）

- **影响范围**：`/workflow/instances` 详情弹窗与 `/workflow/instances/[id]` 深链页三个 Tab。
- **复现步骤**：登录 → 打开任一实例详情 → 拦截 `getInstance` / `getNodeInstances` / `getProcessTimeline` 使其返回 5xx →
  基本信息 Tab 永久显示「正在加载基本信息...」；任务 Tab 显示「暂无任务数据」；
  执行历史 Tab 的错误按钮标注「重试」但点击不发请求。
- **根因**：`loadDetail` 对三路请求统一 `.catch(() => null/[])`，把失败与空结果合并；
  摘要失败时保留旧 `summary` 快照；执行历史错误态未绑定 `onAction`。
- **涉及代码**：`itsm-frontend/src/components/workflow/WorkflowInstanceDetail.tsx`。
- **修复**：三路各自记录失败标志；摘要失败清空旧快照；三个 Tab 分别进入错误态并绑定可重试动作，
  清掉重试后仍显示旧数据的可能。
- **回归用例**：`.../__tests__/WorkflowInstanceDetail.error-honesty.test.tsx`（3 例）。
- **验收证据**：3 例修复前精确红；三路反向注入各精确红 1 例；`cmp` 逐字恢复后复绿；
  相关 4 suites / 29 tests 与工作流组件 14 suites / 175 tests 全绿。

## 已关闭的历史问题（仅列与本轮相关者）

| ID | 原级别 | 关闭依据 |
|:---|:---|:---|
| r25 变更审批事务内自锁 | P1 | 单连接池判别用例 + 三路反向注入；已并入 main（#224） |
| r23 CMDB↔工单关联跨租户写 | P1 | 写语句自身带租户谓词 + 真实 PG 判别用例；PR #218 OPEN |
| r27 AI 审计日志读面泄露 | P1 | 按 `ai:write` 分段 + 五键信封守卫；已并入 main（#225） |

> r44 更新：本轮基于 `origin/main@68090d869`，新增 QA-0310。

## QA-0310 — 工作流重开未清解决时间戳（P1，API 成功但 DB 状态错误）

- **影响范围**：P0-01 工单闭环「重开后状态是否正确」；`POST /api/v1/tickets/workflow/reopen`。重开后工单 `status=open`，但行上 `resolved_at`/`closed_at` 仍保留旧值，导致 SLA 解决耗时（`ticket_sla_service.go`）、解决时间展示（`ticket_service.go` GetTicketSLAInfo）、仪表盘解决率与处理时长（`dashboard_service.go`）把仍在处理的工单当成已解决，报表失真且时间被冻结。
- **复现步骤**：① 造一条 `status=resolved` 且 `resolved_at`、`closed_at` 非空的工单；② 调 `ReopenTicket` → 返回成功；③ 读回该工单 → `status=open` 但两个时间字段仍是旧值。
- **根因**：`TicketWorkflowService.ReopenTicket` 的 CAS 更新只 `SetStatus("open")` + `SetVersion(+1)`，未清时间字段；而另两条重开路径——`TicketLifecycleService.UpdateStatus(open)` 用 `ClearResolvedAt().ClearClosedAt()`、`IncidentService.ReopenIncident` 用 `ClearResolvedAt().ClearClosedAt()`——都会在迁出 resolved/closed 时清理。工作流路径是唯一遗漏，造成同一业务动作三条入口状态分叉。
- **涉及代码**：`itsm-backend/internal/services/ticket_workflow_service.go`（`ReopenTicket`）。
- **修复**：在同一 CAS 更新链上补 `ClearResolvedAt().ClearClosedAt()`，与生命周期 / 事件重开语义对齐；零 schema / 零迁移 / 零路由 / 零权限码 / 零 API 契约变更。
- **回归用例**：`itsm-backend/internal/services/ticket_workflow_service_test.go::TestTicketWorkflowService_ReopenTicket_ClearsResolutionTimestamps`（断言 status=open、版本 +1、两个时间字段清零；并入既有文件以不触发产物面棘轮）。
- **验收证据**：修复前精确红（两断言 failure）；反向注入移除两行修复后再次精确红；`cp` + `cmp` 逐字恢复；修复后 2 个 reopen 用例全绿，三包 `go test` ok；详见 `test-coverage-matrix.md` §6、`release-gates.md` r44 增补。

> r41 更新：本轮基于 `origin/main@977ec54b1`（r36–r40 仍在各自未合并 PR 中），新增 QA-0309。

## QA-0311 — 工单重开后 SLA 权威状态仍停留 met/breached（P1，超时扫描漏单）

- **影响范围**：`GET /api/v1/tickets/workflow/reopen`（前端「重新打开」按钮实际调用路径）重开工单后，`sla_states` 仍保留解决时写入的 `status=met|breached` 与 `resolved_at`。`FindOverdueAggregateIDs` 只扫描 `status=active`，因此已重开且早已越过解决截止时间的工单永久退出逾期列表、看板分母与超期过滤；下一次解决还会被 `RecordResolutionInTx` 的 `resolved_at` 幂等早退吞掉。
- **复现步骤**：① 建已解决工单并写入 `sla_states{status:met, resolved_at:now, resolution_deadline:过去}`；② 调用 `POST /tickets/workflow/reopen`；③ 查 `sla_states` → 仍为 `met` 且 `resolved_at` 非空；④ `FindOverdueAggregateIDs` → 返回空列表。
- **根因**：`TicketWorkflowService.ReopenTicket` 只把工单置 `open` 并写流转记录，与 `ResolveTicket` 的 `RecordResolutionInTx` 收口不对称；业务状态回到未解决，权威 SLA 表没有对应回写。
- **涉及代码**：`internal/services/ticket_workflow_service.go`（`ReopenTicket`、`recordWorkflowReopenSLA`）；`service/sla/store.go`（`ReopenInTx`）。零 schema/迁移/路由/权限码/API 契约变更。
- **修复**：在重开同一事务内调用 `ReopenInTx`：按 `(tenant_id, aggregate_type, aggregate_id)` 定位，CAS `ResolvedAtNotNil()` 后 `ClearResolvedAt()` + `SetStatus("active")`；截止时间保持原值（恢复计时而非重新起算）。未绑定 SLA 或已激活行按幂等跳过；未注入 recorder 仅告警不阻断，与解决路径降级语义一致。
- **回归**：`ticket_workflow_service_test.go` 两例——重开后 SLA 状态/时间戳/逾期扫描三项断言、无 SLA 绑定重开不失败；并入既有文件（避免新增 `internal/services/*.go` 触发 C.6.4 产物面棘轮）。
- **验收证据**：修复前精确红（status=met、resolved_at 非空、逾期列表空两例断言）；两路反向注入（摘掉事务 hook、移除 `ClearResolvedAt()`）各精确红、恢复 `cmp` 逐字一致后复绿；相关三包 `go test` 全绿（见 `test-coverage-matrix.md` §5）。
- **未覆盖**：`PUT /tickets/:id/status` 的列表页重开路径与 incident/problem 域同类回写本轮未修，保留在下一轮 Backlog。

## QA-0312 — 技能发布可覆盖并发拒绝结果（P1，审批门禁被绕过）

- **影响范围**：`POST /api/v1/learning/candidates/:id/publish`。审批人 A 在详情页看到候选 `accepted` 后、点击发布前后，审批人 B 通过 `/reject` 把候选置 `rejected`；A 的发布仍返回成功，候选被改回 `published`，并凭空生成一条 `skill_versions` 已发布版本，`published_version_id` 指向该版本。双人审批与时间顺序失效——「接口 200 但数据库状态被污染」，是 Phase 6 HITL 治理门禁的可绕过缺陷。
- **复现步骤**：① 构造 gatePassed + test split 通过的 accepted 候选；② 在 `PublishCandidate` 事务外快照读之后、状态写入之前，用第二条 DB 连接把候选 UPDATE 为 `rejected`（测试用共享内存 SQLite 的 `SkillVersion.Create` hook 精确注入该窗口）；③ 观察发布返回 nil error，候选状态变 `published`，`skill_versions` 多出一行。
- **根因**：`PublishCandidate` 的六道门禁（`publishBlockers`）全部基于事务外读到的 `row`/`evals` 快照判定；`tx.SkillCandidate.Update()` 只带 `IDEQ + TenantIDEQ`，没有以 `status=accepted` 做 CAS，也没有检查受影响行数。竞态窗口内任何状态变更都会被静默覆盖。
- **涉及代码**：`itsm-backend/handlers/learning/service.go`（`PublishCandidate` 状态写入）。
- **修复**：同一 UPDATE 增加 `skillcandidate.StatusEQ(CandidateStatusAccepted)` 乐观锁条件；`n==0`（状态在窗口内已变）返回 `StateConflictError`，由既有 `defer tx.Rollback()` 连带回滚新建的版本行。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **回归**：`handlers/learning/publish_candidate_cas_test.go` 一例——注入并发拒绝后发布必须报错、候选保持 `rejected`、`published_version_id==0`、无残留版本；既有 31 例发布/两原则/租户/校验全绿。
- **验收证据**：修复前精确定位红（`An error is expected but got nil`）；反向注入移除 CAS 条件与 0 行守卫（`MATCH_COUNT=1/1`）再次精确红；`cp`+`cmp` 逐字恢复后复绿；`go build ./...`、`go vet ./handlers/learning/`、pinned gofumpt v0.7.0、docs-gate `--strict` 全绿。

> r34 更新：本轮基于 `origin/main@d5f538a3`（r31/r32 仍在各自未合并 PR 中），新增 QA-0308。
> r47 更新：基于 `origin/main@9195502ec`，新增 QA-0313。

## QA-0313 — 并发发布被拒绝操作静默覆盖（P1，HITL 审批结果不一致）

- **影响范围**：Agent Learning Plane 的技能候选双人审批。`RejectCandidate` 读快照判定「未发布」后，另一位审批人可在写回前完成发布；接口返回 200，但 `status` 被改回 `rejected`，而 `published_version_id` 与已发布 `skill_versions` 仍然存在，技能市场与审计读到互相矛盾的状态。
- **复现步骤**：① 构造一个已 `accepted` 且通过六道发布门禁的候选；② 在 `RejectCandidate` 完成快照读取、尚未写回时，用第二个数据库连接执行 `PublishCandidate`；③ 观察拒绝返回成功；④ 读回候选 → `status=rejected`、`published_version_id` 非 0、版本仍为 `published`。
- **根因**：`status != published` 只在事务外的快照上判定；写回 UPDATE 仅带 `IDEQ + TenantIDEQ`，无乐观锁，TOCTOU 窗口内并发发布被覆盖。
- **涉及代码**：`itsm-backend/handlers/learning/service.go`（`RejectCandidate`）。
- **修复**：写回 UPDATE 增加 `StatusNEQ(CandidateStatusPublished)`，`n==0` 返回 `StateConflictError`；正常拒绝（accepted→rejected）不变。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **回归**：`handlers/learning/reject_candidate_cas_test.go` 两例——并发发布后拒绝必须失败且已发布版本保留；普通 accepted 拒绝仍成功。共享内存 SQLite 双连接 + `s.now()` 注入点确定性复现，无 goroutine。
- **验收证据**：修复前竞态用例精确红（期望 error 得到 nil），正常用例绿；修复后两例全绿；反向注入分别移除 CAS 谓词与 `n==0` 守卫（`MATCH_COUNT=1`）各精确红，`cp`+`cmp` 逐字恢复后复绿。详见 `test-coverage-matrix.md` §5。

> r48 更新：本轮基于 `origin/main@3d07db231`（含已合并 #248），新增 QA-0314（业务恢复确认不可重试）。
> 历史条目保留其原轮次口径，不因主干推进而改写已记录的证据范围。
> r55 更新：本轮基于 `origin/main@7bdcd16aa`，新增 B-r54-1（恢复确认白名单漂移）；
> 该靶子由 r54 只读审计轮登记，r55 完成复现→修复→判别性回归，未合并/未部署。

## B-r54-1 — 业务恢复确认：状态白名单与状态机单一事实源漂移（P2，拒绝不一致 + 意图残留）

- **影响范围**：场景 B（物流仓储设备故障）最后一环 `POST /api/v1/incidents/:id/confirm-recovery`。
  事件处于 `assigned` 时，业务人员点「确认恢复」得到 409「当前事件状态不允许此操作」，
  看起来是操作不被允许，但事件 metadata 已被写入 `recoveryPendingBy/At/Note` 待确认意图；
  同样被拒的 `acknowledged` 却返回「当前事件状态不允许业务恢复确认」且无残留。
  同一类拒绝出现两种文案、两种副作用；残留意图落在 r48 的可重试保护内，不阻断正常闭环。
- **复现步骤**：① 建一条 `assigned`、metadata 含 `ticketId` 的事件；② 调用 confirm-recovery；
  ③ 观察 HTTP 409、message「当前事件状态不允许此操作」；④ 读回 metadata，
  `recoveryPendingBy/At/Note` 已写入但状态仍是 `assigned`。
- **根因**：`ConfirmRecovery` 手写白名单 `assigned, in_progress, resolved`，但
  `common/constants.go` 的状态机只有 `in_progress → resolved`（`assigned → resolved` 非法）。
  白名单先放行 `assigned`，落 pending 意图后再被权威 `ResolveIncident` 以非法转换拒绝，
  错误经 `lifecycleError` 映射成另一种 409 文案；手写白名单与状态机各说一套，缺少推导关系。
- **涉及代码**：`itsm-backend/handlers/incident/service.go`（`ConfirmRecovery` 状态门禁）；
  `itsm-backend/common/constants.go`（`IsValidIncidentStatusTransition` / `incidentStatusTransitions` 单一事实源）。
- **修复**：把白名单改成从状态机推导——`switch` 只显式保留 `closed` + pending 的重放分支；
  其余状态用 `!common.IsValidIncidentStatusTransition(status, resolved)` 判定拒绝，
  该函数同态自反故 `resolved` 自动允许，`in_progress` 由状态机放行，`assigned` 等非法状态
  在进入两阶段写意图之前被统一拒绝。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **回归**：`recovery_contract_test.go` 新增 `TestConfirmRecoveryStatusWhitelistDerivesFromStateMachine`，
  遍历 10 个事件状态常量，断言「被放行的状态 ⊆ 状态机允许 resolve 的状态」，且所有被拒路径
  返回统一 409 文案、状态不变、不写任何 pending 意图；既有 8 例恢复确认契约测试保持全绿。
- **验收证据**：修复前精确红——`assigned` 子例同时报 message「当前事件状态不允许此操作」
  与 `recoveryPendingBy` 残留；反向注入「补回 assigned 放行分支」（`MATCH_COUNT=1`，保持可编译）
  再精确红；`cp` + `cmp` 逐字恢复后 9 例全绿；`go vet`、pinned gofumpt v0.7.0 零输出；
  详见 `test-coverage-matrix.md` r55 记录。

## QA-0314 — 业务恢复确认：生命周期失败后不可重试（P1，事件闭环卡死）

- **影响范围**：场景 B（物流仓储设备故障）最后一环 `POST /api/v1/incidents/:id/confirm-recovery`，
  由 #248 新引入。业务人员确认恢复时，若 `ResolveIncident` 或 `CloseIncident` 瞬时失败
  （版本冲突、SLA hook 失败、BPMN 桥接失败），事件被永久钉在 `recoveryConfirmed=true` 且未关闭的状态。
- **复现步骤**：① 建一条 `in_progress`、metadata 含 `ticketId` 的事件；② 注入一次 `ResolveIncident` 失败；
  ③ 调用确认恢复 → 返回错误；④ 修复瞬时故障后原样重试 → 返回 409「该事件已完成业务恢复确认」，
  事件状态仍为 `in_progress`，无法再通过该入口关闭。
- **根因**：`Service.ConfirmRecovery` 在权威生命周期**之前**用 `repo.Update` 写入 `recoveryConfirmed=true`；
  后续生命周期失败不回滚该标记，而方法开头的重复确认守卫把该标记视为终态，重试被永久拒绝。
  这是「API 报错但数据库状态错误」的反向形态：失败路径污染了成功语义所需的状态。
- **涉及代码**：`itsm-backend/handlers/incident/service.go`（`ConfirmRecovery`）；
  新增端点 `handlers/incident/recovery_handler.go`、路由 `router/incident_routes.go`（零 schema/迁移/权限码变更）。
- **修复**：改为两阶段确认——先写 `recoveryPending*` 意图标记（不置 `recoveryConfirmed`），
  再经权威 `ResolveIncident`/`CloseIncident` 收口，全部成功后按最新 CAS 版本落正式确认事实并清理 pending；
  `closed` 状态仅在存在 pending 标记时允许重放补写，避免把手工关闭事件事后追认为业务确认。
- **回归**：`recovery_contract_test.go` 两例（`Resolve` 失败 / `Close` 失败），断言失败后无正式确认标记、
  故障解除后原样重试可关闭且保留原说明与关联；原有 6 例（含终态/重复确认 409）全部保持。
- **验收证据**：修复前两例精确红在「生命周期失败后不得落正式确认标记」；反向注入提前写 `recoveryConfirmed`
  （`MATCH_COUNT=1`）后两例精确红，`cp`+`cmp` 逐字恢复后复绿。详见 `test-coverage-matrix.md` §6。
fix(incident): keep business recovery confirmation retryable)
fix(incident): keep business recovery confirmation retryable)

## QA-0315 — 告警提升记账失败后释放去重，重投重复建事件+工单（P1，场景 B 告警去重失效）

- **影响范围**：`Promote` 收尾步骤 `MarkProcessed` 把去重结果状态写回 `connector_inbound_dedups`。事件与跟进工单**均已建成**后，若该写回瞬时失败（DB 抖动/约束/超时），`defer` 里的 `Forget` 会删除去重登记；监控平台收到 422 后原样重投（Webhook 重试是常态），第二投再次走完整条提升链，**重复创建第二个事件与跟进工单**。每条告警在 SLA/审计/看板里裂成两条，与场景 B「告警去重 + 事件唯一」要求直接冲突。这是「API 报错但数据库状态错误」的形态：失败路径污染了幂等语义所需的状态。
- **复现步骤**：① 用真实 `connector.InboundDedup` 装配 `Promoter`；② 包装 `MarkProcessed` 让其第一次返回错误；③ 首次 `Promote` → 报错，但事件/工单各已建 1；④ 原样重投同一告警 → 判为新事件，事件/工单各变成 2。
- **根因**：`completed` 标志只在全流程成功末尾置 true，`defer` 以 `!completed` 为唯一释放条件；未区分「建单失败（无业务记录，应释放让重投接管）」与「建单成功但收尾记账失败（已有业务记录，必须保留去重）」两种失败语义。
- **涉及代码**：`itsm-backend/internal/alertpromotion/promoter.go`（`Promote` 的 `defer` 与 `completed` 标志）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **修复**：新增 `businessRecordsCreated` 标志，在跟进工单建成后立即置 true；`defer` 改为仅当 `!completed && !businessRecordsCreated` 才 `Forget`。建单失败路径行为完全不变（既有 `TestPromoteFailureReleasesDedup` / `TestPromoteWithRealDedupRecoversAfterFailure` 保持绿）。
- **回归**：`promoter_test.go` 新增 `TestPromoteMarkProcessedFailureKeepsDedup`（记账失败后 `forgotten==0` 且事件/工单 ID 仍回传）；`dedup_integration_test.go` 新增 `TestPromoteWithRealDedupMarkFailureKeepsDedupOnRedelivery`（真实去重器 + `MarkProcessed` 一次性失败，重投判 `Duplicate` 且事件/工单各只建 1）。
- **验收证据**：两例修复前精确红（实际重投建了 2 事件 + 2 工单、`forgotten==1`）；两路反向注入（把标志赋值改 false、把标志置位挪到 `MarkProcessed` 之后）各精确红且可编译；`cp`+`cmp` 逐字恢复后 9/9 绿。详见 `test-coverage-matrix.md` §7。
> r54 更新：本轮基于 `origin/main@7bdcd16aa`（CI 绿），新增 QA-0316（列表页重开未恢复 SLA 计时）。

## QA-0316 — 列表页重开工单未恢复 SLA 权威计时（P1，API 成功但 SLA 状态错误）

- **影响范围**：P0-01 工单闭环的重开环节；`PUT /api/v1/tickets/:id/status` 写 `open`/`in_progress`
  是列表页重开的唯一入口。工单行被清 `resolved_at`/`closed_at` 并置回在办态，但 `sla_states`
  仍保留解决时的 `status=met|breached` 与 `resolved_at`。`FindOverdueAggregateIDs` 只扫
  `status=active`，导致重开且早已越截止时间的工单永久退出逾期列表与看板分母；下次解决还被
  `RecordResolutionInTx` 的 `resolved_at` 幂等早退吞掉。与 r45 修复的 `/tickets/workflow/reopen`
  是同一业务动作的两个入口，后者已回写、本入口此前未回写，形成状态分叉。
- **复现步骤**：① 造一条 `resolved` 工单，`sla_states{status:met, resolved_at:now, resolution_deadline:过去}`；
  ② `PUT /api/v1/tickets/:id/status {"status":"open"}` → 200；③ 读回工单为 `open`；
  ④ 读 `sla_states` → 仍 `met` 且 `resolved_at` 非空；⑤ `FindOverdueAggregateIDs` → 不含该工单。
- **根因**：`handlers/ticket.Service.UpdateStatus` 对 `resolved` 与 `closed` 都接了同事务 hook，
  唯独对「回到在办态」的重开没有对应分支，直接落到无 hook 的 `repo.UpdateStatus`。
  仓储层的 `Update` 会清工单时间戳，但权威 SLA 表没有任何写入方。
- **涉及代码**：`itsm-backend/handlers/ticket/service.go`（`UpdateStatus`、`isTicketReopen`）；
  `handlers/ticket/contracts.go`（`TicketSLAReopenRecorder` / `TxTicketReopener` / `TxTicketReopenHook`）；
  `handlers/ticket/repository_impl.go`（`ReopenTicketWithTxHook`）；
  `internal/services/sla_monitor_service.go`（`ReopenTx` → `sla.Store.ReopenInTx`）。
  零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **修复**：在 `UpdateStatus` 识别 `resolved -> open|in_progress`，经窄接口断言拿到事务钩子，
  在 CAS 状态写入的同一事务内调用 `ReopenInTx`（清 `resolved_at` + 回 `active`，截止时间不变）；
  hook 失败整笔回滚。未接线时显式告警并保留旧行为，不静默伪装成已收口。
- **回归**：`handlers/ticket/status_reopen_sla_test.go` 两例——重开后 SLA 清戳/回 active/重新进入逾期列表；
  hook 注入失败时工单与 SLA 双双回滚（无半截事实）。
- **验收证据**：两例修复前精确红（SLA `resolved_at` 未清、hook 失败仍返回 200）；
  反向注入 1 令 `isTicketReopen` 恒 false → 两例精确红；反向注入 2 移除 `ReopenInTx` 的
  `SetStatus("active")` → active 断言精确红；`cp`+`cmp` 逐字恢复后复绿（四文件字节一致）。
  `go build ./...`、`go vet`、pinned gofumpt v0.7.0 全绿；其余门禁结果见 `test-coverage-matrix.md` §7。

> r59 更新：本轮基于 `origin/main@1dd23e7f1a`（由 `7bdcd16aa` rebase），新增 QA-0319（邮件报修人工修正半提交）。

## QA-0317 — 重开后再次接单重置首次响应时间（P1，SLA 报表失真）

- **影响范围**：P0-01 工单闭环 + 4.3 SLA；`AcceptTicket`（接单入口）无条件写 `ticket.first_response_at`。工单解决后重开回到 `open`，再次接单把原「首次响应」时间戳覆盖成第二次接单时间。SLA 首次响应耗时（`ticket_sla_service.go:116` `FirstResponseAt-CreatedAt`）、仪表盘平均响应时长（`dashboard_service.go`）、分析报表（`analytics_service.go`）全部读到被污染的时间——API 200 但数据库状态错误，报表对同一工单给出失真数字。
- **复现步骤**：① 造一条 `status=open` 且 `first_response_at=2026-12-01T09:30:00Z` 的工单（模拟已接单后重开）；② 调 `AcceptTicket` 成功；③ 读回工单 → `status=in_progress` 但 `first_response_at` 变成当前接单时间，原值丢失。
- **根因**：`AcceptTicket`（`ticket_workflow_service.go:158-164`）的 CAS 更新链无条件 `SetFirstResponseAt(now)`。首次响应是「一次性事实」，与 `sla_states.first_response_at` 的落戳语义（只在首次记录）不一致；重开路径只清 `resolved_at`/`closed_at`（r44），不重置首次响应，于是再接单再次写入造成分叉。
- **涉及代码**：`itsm-backend/internal/services/ticket_workflow_service.go`（`AcceptTicket`）。
- **修复**：仅在 `tk.FirstResponseAt.IsZero()` 时写入 `SetFirstResponseAt(now)`；首次接单照常落戳，重开后再接单保留原值。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **回归用例**：并入 `internal/services/ticket_workflow_accept_owner_test.go`——`TestAcceptTicketPreservesFirstResponseAtOnReopen`（重开保留原值）、`TestAcceptTicketSetsFirstResponseAtOnFirstAccept`（首次仍落戳，防「只保留不写」假修复）。
- **验收证据**：修复前保留用例精确红（期望 2026-12-01T09:30:00Z，实际 2026-12-11 接单时间），对照用例绿；反向注入无条件覆盖（`MATCH_COUNT=1`，仍可编译）再次精确红；`cp`+`cmp` 逐字恢复后两例全绿；`internal/services` 全包 95.54s、`handlers/ticket` 包、vet、pinned gofumpt v0.7.0 全绿。详见 `test-coverage-matrix.md` §7、`release-gates.md` r57 增补。

## QA-0318 — 事件重开后 SLA 权威状态未回写（P1，计时失联 / 逾期漏单）

- **影响范围**：事件闭环「重开后状态是否正确」与 SLA 逾期统计。
  `POST /api/v1/incidents/:id/reopen`（`handlers/incident` → `IncidentService.ReopenIncident`）。
  事件从 `resolved`/`closed` 重开后，事件侧 `resolved_at`/`closed_at` 已清空，
  但 `sla_states` 仍停在 `status=met|breached` 且 `resolved_at` 非空。
  由于 `FindOverdueAggregateIDs` / `FindResponseBreachedAggregateIDs` 只扫描
  `status=active` 的行，重开且早已越过解决截止时间的事件**永久退出**逾期列表、
  看板分母与超期过滤；后续再次解决时，`RecordResolutionInTx` 的「已 resolved 幂等早退」
  还会把这次真正的解决吞掉，`resolved_at` 停在第一次的旧时间戳上，解决耗时随之失真。
  这是 QA-0311（工单重开，SLA 未回写，r45 已修）的**事件域同构缺陷**。
- **复现步骤**：① 建一条 `status=resolved` 的事件，并写 `sla_states{status:met, resolved_at:过去, resolution_deadline:过去}`；
  ② 调用重开 → 返回成功；③ 读回 `sla_states` → 仍为 `met` 且 `resolved_at` 非空；
  ④ `FindOverdueAggregateIDs(tenant, "incident", now)` → 返回空列表，该事件「消失」。
- **根因**：`ReopenIncident` 的 CAS 更新链清了事件侧的 `resolved_at`/`closed_at`，
  但从未调用 `sla.Store.ReopenInTx`；而同一文件的解决路径（`ResolveIncident`）
  已经在同一事务内调用 `RecordResolutionInTx(... "incident" ...)` 收口 SLA——
  **收口有、回开无**，两条路径不对称。
- **涉及代码**：`itsm-backend/internal/services/incident_service.go`（`ReopenIncident`）。
- **修复**：在重开事务内、事件流转记录之后同步调用 `sla.Store.ReopenInTx(ctx, tx, tenantID, "incident", id)`
  （清 `resolved_at` + 回 `active`，截止时间保持原值以恢复计时而非重新起算）；
  未注入 SLA store 或未绑定 SLA 均按降级跳过，与工单重开、解决路径的语义一致。
  零 schema / 零迁移 / 零路由 / 零权限码 / 零 API 契约变更。
- **回归**：`itsm-backend/internal/services/incident_service_test.go` 两例——
  重开后 SLA 状态回 `active`、`resolved_at` 清零、已超期事件重新进入 `FindOverdueAggregateIDs`；
  未绑定 SLA 的事件重开不失败（降级语义对照）。
- **验收证据**：修复前精确红三项（`met≠active`、`resolved_at` 非空、逾期列表 `[]int{}`），
  对照用例绿；反向注入移除回写调用（`MATCH_COUNT=1`，仍可编译）后同三项精确红；
  `cp` + `cmp` 逐字恢复后复绿；`go test ./internal/services/` 整包 EXIT=0（137.567s）。
  详见 `test-coverage-matrix.md` §5、`release-gates.md` r59 增补。
- **同类未覆盖路径**：`problem` 域重开回写（问题管理域当前无独立的 SLA 收口入口），
  以及 `PUT /tickets/:id/status` 的列表页重开（r45 已登记，均保留在下一轮 Backlog）。

## QA-0319 — 人工修正半提交，失败后不可重试（P1，审计状态分叉）

- **影响范围**：`POST /api/v1/email-intake/conversations/:id/corrections`（邮件报修人工复核）。会话主记录的「规范化字段 + 状态 + 版本」先落库，`field_sources` 与 `EmailIntakeAnalysis` 的 `corrected` 修订随后各自写入。第二次或第三次写入失败时，页面报失败，但会话已推进版本；操作员按原版本重试只会得到「已被他人修改」，AI 分析记录永远停在 `pending`，审计无法回答这次修正谁确认了哪些字段。
- **复现步骤**：① 造一条 `MANUAL_REVIEW` 会话（带一条 `pending` AI 分析、`field_sources.title=ai`）；② 在 `EmailIntakeAnalysis.UpdateOne` 上注入一次性错误；③ 调 `ApplyCorrections` → 返回错误；④ 读回会话发现 `version` 已从 1 变成 2、状态已变为解析结果，但 `field_sources.title` 仍是 `ai`、分析仍是 `pending`；⑤ 用原版本 1 重试被拒。
- **根因**：`ApplyCorrections` 三处业务写入不在同一事务；`updateConversation` 用 `o.client` 单独提交，后两处再用根客户端写，任一失败都不会回滚已提交的主记录。版本 CAS 保护了并发，却让失败恢复无路可走。
- **涉及代码**：`itsm-backend/handlers/email_intake/orchestrator.go`（`ApplyCorrections`、`updateConversation`）。
- **修复**：`ApplyCorrections` 开一个事务，三处写入统一用 `tx.Client()`（新增 `updateConversationWithClient` 承载连接归属）；任一写入失败整笔回滚，成功才 `Commit`。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **回归用例**：新增 `handlers/email_intake/orchestrator_correction_atomicity_test.go`——失败注入用例断言版本/状态/字段来源/分析状态都保持原值；成功路径用例断言三处写入同时可见。
- **验收证据**：修复前失败注入用例精确红（version 期望 1、实际 2），成功路径用例绿；两路反向注入（字段来源写回根客户端、`tx.Commit()` 改成 `tx.Rollback()`）各精确红且可编译；`cp` + `cmp` 逐字恢复后两例全绿；`handlers/email_intake` 整包、全 handler 包、build/vet/pinned gofumpt 全绿。详见 `test-coverage-matrix.md` §8、`release-gates.md` r59 增补。

## QA-0320 — 问题重开后 sla_states 停留 met/breached（P1，逾期扫描漏单）

- **影响范围**：`PUT /api/v1/problems/:id` 把 `resolved` 改回 `investigating`（状态机允许的重开路径）。业务侧清了问题的 `resolved_at`/`closed_at`，但 `sla_states` 仍是 `met|breached` 且 `resolved_at` 非空。`FindOverdueAggregateIDs` 只扫 `status=active` → 已重开且越过解决截止时间的问题永久退出逾期列表与看板分母；下次解决被 `RecordResolution` 的 `resolved_at` 早退吞掉，MTTR/达成率失真。与 QA-0311（工单）、QA-0318（事件）同构，问题域此前遗漏。
- **复现步骤**：① 建问题并写入 `sla_states{aggregate_type:"problem", status:breached, resolved_at:now, resolution_deadline:过去}`；② `PUT /problems/:id {"status":"investigating"}`；③ 查 `sla_states` → 仍 `breached` 且 resolved_at 非空；④ `FindOverdueAggregateIDs("problem")` → 不含该问题。
- **根因**：`handlers/problem.Service.Update` 的 `case "investigating"` 只清业务侧时间戳，SLA 解决收口（`recordResolutionOnSLA`）有、回开无；与工单 `ReopenTicket`/事件 `ReopenIncident` 的修复不对称。
- **涉及代码**：`itsm-backend/handlers/problem/service.go`（`Update`、新增 `recordReopenOnSLAInTx`/`reopenSLAOutsideTx`）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **修复**：以 `reopenedFromResolved` 捕获「首次从 resolved/closed 回到 investigating」，原子路径在同一事务内调 `sla.Store.ReopenInTx`（清 resolved_at + 回 active，截止不变），失败整笔回滚；非原子仓储路径降级为业务提交后单独事务回写并告警。未绑定 SLA 由 Store 幂等跳过。
- **回归**：`handlers/problem/sla_reopen_test.go` 两例——重开后状态回 active / resolved_at 清零 / 重新进入逾期扫描；未绑定 SLA 重开不失败。
- **验收证据**：修复前精确红三项（active≠breached、resolved_at 未清、逾期列表空），未绑定对照绿；反向注入移除事务内 hook（`MATCH_COUNT=1`）再精确红；`cp`+`cmp` 逐字恢复后两例全绿。详见 `test-coverage-matrix.md` §7。

> r61 更新：本轮基于 `origin/main@6223c8cf5`（CI 绿），新增 QA-0321（告警提升回写事件-工单关联静默丢失）。

## QA-0321 — 告警提升回写事件-工单关联静默丢失，业务恢复确认永久不可用（P1，场景 B 闭环阻断）

- **影响范围**：场景 B「告警 → 事件 + 跟进工单 → 业务恢复确认」。`Promote` 在事件、工单建成后把
  `ticketId` 写回事件 metadata；这一步用的是**建单时返回的旧版本与旧 metadata 快照**做 CAS。
  事件创建后规则/工作流/SLA 同步推进版本是常态，CAS 必然 0 行命中；旧实现只 `Warnw` 后继续，
  并对调用方返回 `Applied=true`。事件永久缺少 `ticketId`，`ConfirmRecovery` 以 422
  「该事件未关联跟进工单，无法执行业务恢复确认」拒绝，而去重登记已置 processed，重投判重复，
  没有自动修复路径。属于「API 成功但数据库状态错误」且直接卡死业务闭环。
- **复现步骤**：① 造 `CreateAutomatedIncident` 返回 version=1 的事件；② 令 metadata 回写第一次
  抛 `VersionConflictError`（服务端已到 version=2，且新增了 `workflowInstanceId`）；③ 调 `Promote`
  → 旧实现返回 nil error、`Applied=true`；④ 读回事件 metadata 无 `ticketId`；⑤ 调 `ConfirmRecovery`
  → 422，事件无法关闭。
- **根因**：① 关联写用陈旧快照 CAS，冲突后没有重读；② 写失败被降级为告警，业务事实与 API 响应分叉。
- **涉及代码**：`itsm-backend/internal/alertpromotion/promoter.go`（`linkIncidentToTicket`、`Promote`）；
  `itsm-backend/internal/services/incident_service.go`（新增窄读面 `GetIncidentMetadata`）。
  零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；生产装配无需改（IncidentService 天然满足可选读面）。
- **修复**：写回遇版本冲突时，经可选窄接口重读最新 metadata + version，按最新版本重试（上限 3 次），
  且始终基于最新 metadata 追加 `ticketId`，不覆盖并发写入字段；非冲突错误或重试耗尽如实上抛，
  保留去重登记（业务单据已落地，重投判重复、不重复建单），不伪装成 `Applied=true`。
- **回归**：`promoter_test.go` 新增 `TestPromoteRelinksTicketAfterIncidentVersionConflict`（冲突后第二次写
  Version=2、保留 `workflowInstanceId` 与 `alertId`、`ticketId=77`、去重不释放）与
  `TestPromoteFailsClosedWhenIncidentTicketLinkCannotBeWritten`（永久失败上抛、`forgotten==0`、`marked==0`）。
- **验收证据**：两例修复前精确红（用例1 写回仅 1 次；用例2 期望 error 得到 nil）；两路反向注入
  （关闭重试 / 吞掉关联错误，各 `MATCH_COUNT=1` 且可编译）各精确红；`cp` + `cmp` 逐字恢复后
  `internal/alertpromotion`、`handlers/incident`、`internal/services` 三包全绿。详见 `test-coverage-matrix.md` §8。
- **r65 复核（2026-12-12）**：上游 #266 合并后 PR #268 变 `CONFLICTING`；本轮 rebase 到
  `origin/main@8e4b98fe4`，四处文档冲突均保留双方内容，零冲突标记；修复语义与代码未改。
  新基线三包 `go test` EXIT=0，关闭重试反向注入精确红且逐字恢复，build/vet/pinned gofumpt/docs-gate 8/8 通过。
  推送后 PR `mergeable=MERGEABLE`，技术性 merge 阻断已解除（仍 OPEN，未合并/未部署）。

## QA-0322 — 工单批量删除伪造 deletedCount、跨租户 ID 静默跳过（P1，API 成功但数据库状态错误）

- **影响范围**：`POST /api/v1/tickets/batch-delete`（路由带 `ticket:delete`，`super_admin` 走 DataScopeAll 跳过逐单归属校验）。管理员在批量删除中夹带他租户工单 ID、不存在 ID 或已软删 ID 时，仓储 UPDATE 的 `TenantID` / `DeletedAtIsNil` 谓词会跳过这些行，但 `Save()` 返回的 affected rows 被丢弃，handler 直接把 `len(req.TicketIDs)` 作为 `deletedCount` 返回 200 +「批量删除成功」。用户看到删除成功，库里部分或全部工单仍在，复发时无从追溯。
- **复现步骤**：① 租户 A 建两张工单、租户 B 建一张；② 以租户 A `super_admin` 调 `POST /api/v1/tickets/batch-delete` 请求体 `{ticketIds:[A1,A2,B1,99999999]}`；③ 修复前返回 200、`deletedCount=4`、`message=批量删除成功`；④ 查库：仅 A1/A2 被软删，B1 与不存在 ID 从未被触及。
- **根因**：`repository/ticket/repository_impl.go::BatchDelete` 丢弃 `Save()` 的影响行数；`handlers/ticket/service.go::BatchDelete` 与 handler 均无法得知真实删除行数，遂以请求条数代替落库事实。这是「API 200 ≠ 业务成功」的典型形态。
- **涉及代码**：`repository/ticket/repository.go`、`repository/ticket/repository_impl.go`、`handlers/ticket/repository_impl.go`、`handlers/ticket/service.go`、`handlers/ticket/handler.go`（handler 未改，因成功响应现在由 Service 的 fail-closed 守卫保证诚实）。
- **修复**：仓储新增 `BatchDeleteWithCount`，返回真正被 UPDATE 命中的行数（原 `BatchDelete` 委托给它，签名与既有调用方兼容）；`handlers/ticket.Service.BatchDelete` 经可选窄接口消费该计数，请求条数 ≠ 实际删除条数即返回 `StateConflictError`（409），文案提示刷新并核对工单归属/是否已删除。零 schema / 零迁移 / 零路由 / 零权限码 / 零 API 契约 / 零前端变更。
- **回归用例**：`handlers/ticket/batch_delete_honesty_test.go` 三例——① 夹带他租户+不存在 ID 必须报错且对端数据零副作用；② 全部本租户 ID 照常成功（正控制）；③ 仓储计数只算真正命中的行且与软删标记一致。
- **验收证据**：修复前 2 例精确红（「期望报错实得 nil」/ 窄接口不存在）、正控制绿；两路反向注入（服务层中和计数守卫 `if false &&`，仓储层伪造 `return len(ids)` 并 `_ = n` 保编译）各精确红；`cp`+`cmp` 逐字恢复后 3/3 绿。三包 `go test`（handlers/ticket / repository/ticket / internal/services）EXIT=0；build(`-p 1 -s -w`)/vet/pinned gofumpt v0.7.0/docs-gate --strict 8/8 全绿。详见 `test-coverage-matrix.md` 与 `release-gates.md` 的 r66 记录。

## QA-0323 — 系统配置批量保存吞错、HTTP 200 假成功且半提交（P1）

- **影响范围**：`PUT /api/v1/system-configs/batch`（生产路由 `router/system_config_routes.go:31,49`，权限 `system_config:write`，`/configs` 兼容别名同入口）。管理员一次性保存多项配置（如密码策略 + SMTP），其中一项写入失败时，服务层 `continue` 吞错，handler 仍 `common.Success` 返回 200 与只含成功项的结果数组。前端没有逐项失败信号，用户误以为全部保存；已成功项留在库中，失败项缺失，操作员按页面提示重试会造成重复的部分写入，安全相关配置（密码长度、2FA、登录锁定）可能停留在与界面显示不一致的旧值。
- **复现步骤**：① 租户 7 已有 `sessionTimeout=30`；② 批量请求 `[{key:sessionTimeout,value:60},{key:smtpHost,value:mail.internal}]`；③ 令第二条 `Create` 抛错（DB 抖动/约束/超时）；④ 修复前调用返回 `err=nil`、结果数组仅 1 项，API 200；⑤ 读库 `sessionTimeout=60`、`smtpHost` 不存在。
- **根因**：`handlers/systemconfig/service.go::BatchUpdateSystemConfigs` 对查询/创建/更新的每条错误都只 `logger.Errorf` 后 `continue`，且逐条用根客户端独立提交，既无失败上抛也无事务边界。
- **涉及代码**：`itsm-backend/handlers/systemconfig/service.go`（仅该方法）；handler / 路由 / DTO 未改（成功响应现在由 Service 的 fail-closed 保证诚实）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：整批一个 `s.client.Tx(ctx)`，查询/更新/创建全部走 `tx`；更新补 `TenantIDEQ + DeletedAtIsNil` 写谓词；任一错误带配置 key 上抛，整笔回滚；仅全部成功后 `Commit`。
- **回归用例**：`handlers/systemconfig/batch_update_honesty_test.go` 三例——① 第二条写入失败必须返回错误、结果为空且第一条回滚、失败项未落库；② 两条全部成功返回完整结果并落库（防「一律报错」假绿）；③ 同名 key 跨租户更新不得改写他租户行。
- **验收证据**：修复前用例①精确红（`Expected error ... but got nil`），另两例绿；两路反向注入（恢复 `continue` 吞错；错误返回前提前 `tx.Commit()`，各 `MATCH_COUNT=1` 且可编译）分别精确红在「期望 error 实得 nil」与「期望 30 实得 60」；`cp` + `cmp` 逐字恢复后 3/3 绿。详见 `test-coverage-matrix.md` §9。
> r74 更新：本轮基于 `origin/main@bd4365515`（CI 绿），新增 QA-0324（CMDB 批量删除整批回滚后 successCount 仍 >0）。

## QA-0324 — CMDB 批量删除整批回滚后仍报 successCount>0（P1，API 成功但数据库状态错误）

- **影响范围**：`DELETE /api/v1/cmdb/cis/batch`（路由带 `cmdb:delete`，`ConfigurationItemService.BatchDeleteCI`）。批量里只要有一条 CI 在事务内 retire 失败（历史写入失败 / 版本冲突 / DB 抖动），整笔事务回滚、一条都没删，但响应仍把回滚前 `retireCIInTx` 成功过的条数计入 `successCount` 并以 HTTP 200 返回。运维/前端据此认为部分 CI 已删除，实际全部仍在；重试时又因状态未变产生重复判断，属于「API 200 ≠ 业务成功」。
- **复现步骤**：① 同租户建两条 active CI（ci1、ci2）；② 用 ent hook 仅对 ci2 的 `ConfigurationItemHistory.Create` 注入非约束错误（ci1 的 retire 照常成功）；③ 调 `BatchDeleteCI({ids:[ci1,ci2]})` → 修复前返回 `successCount=1, failedCount=1`；④ 查库：ci1、ci2 均仍为原生命周期，历史一行未增——1 条「成功」是被回滚掉的假象。
- **根因**：`BatchDeleteCI` 的 `len(failedIDs)>0` 回滚分支只 `tx.Rollback()`，未像同文件的 `BatchCreateCI` / `BatchUpdateCI` 那样把 `successCount` 归零。回滚抹掉了事务内所有 retire，`successCount` 却保留了回滚前的累加值。
- **涉及代码**：`itsm-backend/internal/services/configuration_item_service.go`（`BatchDeleteCI` 回滚分支，新增 `successCount = 0`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：回滚分支在 `tx.Rollback()` 成功后置 `successCount = 0`，与 `BatchCreateCI`/`BatchUpdateCI` 语义一致；全部成功的提交路径不变。
- **回归用例**：并入既有 `internal/services/cmdb_audit_regression_test.go` 两例——`TestCMDBAuditBatchDeleteRollbackReportsZeroSuccess`（部分失败回滚后 successCount=0 + 两条 CI 均未退役 + 历史未增）、`TestCMDBAuditBatchDeleteCommitsAllOnSuccess`（正控制：全成功时 successCount=2 且两条 CI 确已退役）。并入既有文件而非新建，避免 C.6.4 产物面棘轮（`internal/services` 仍 388）。
- **验收证据**：修复前判别用例精确红（successCount=1 期望 0），正控制绿；反向注入（把 `successCount = 0` 改为 `_ = successCount`，`MATCH_COUNT=1` 且可编译）判别用例再次精确红、正控制仍绿；`cp`+`cmp` 逐字恢复后两例全绿。`internal/services` 整包 `go test` 105.345s 全绿，`go build -p 1 -ldflags='-s -w' ./...`、vet、pinned gofumpt v0.7.0 通过。详见 `test-coverage-matrix.md` §12 与 `release-gates.md` r74 增补。

## QA-0326 — 全非法工作日配置导致 SLA 截止时间计算无限循环挂死（P0）

- **影响范围**：`itsm-backend/service/sla/engine.go` 的 `parseBusinessHoursConfig` / `isWorkDay` / `nextWorkDayStart` / `adjustToBusinessHoursStart`。任何启用业务时间窗口（非 24×7）的 SLA 策略，一旦保存了全越界或类型不符的 `work_days`（如 `[8,9]` / `[0]` / `["Monday"]`），`workDays` 成空 map，`nextWorkDayStart` 的 `for !isWorkDay` 恒真无限推进日期，SLA 响应/解决截止时间计算把请求 goroutine 永久挂死。工单/事件创建与该租户 SLA 监控扫描均会堆积挂死 goroutine，可致服务整体不可用。
- **复现步骤**：① `parseBusinessHoursConfig({"work_days":[8,9],"start_time":"09:00","end_time":"18:00"})` → `workDays` 为空 map；② `ComputeDeadlines` 传入该 BusinessHours + 任一 Monday 起始时间 → 3 秒内不返回（修复前）；③ parse 层断言 `len(cfg.workDays)==0` 直接成立。
- **根因**：配置归一化缺少 fail-closed 边界。「非法配置」被静默归一成「无任何工作日」，下游循环把「无工作日」当有限状态处理，形成活锁。
- **涉及代码**：仅 `itsm-backend/service/sla/engine.go`（`parseDays()` 后 +8 行守卫）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：`if len(cfg.workDays) == 0 { cfg.workDays = defaultBusinessHoursConfig().workDays }` —— 与「未配置 work_days」同义（默认周一至周五），绝不放大成 24×7。
- **回归用例**：并入既有 `engine_test.go` 两例——`TestParseBusinessHoursConfig_AllInvalidWorkDaysFailClosed`（work_days/workdays 两键：空表必回落默认工作日、周末不得被当工作日）、`TestComputeDeadlines_AllInvalidWorkDaysDoesNotHang`（端到端 3 秒超时锁不挂死 + 截止时间非 nil）。并入既有文件避免新增文件触发 C.6.4 棘轮。
- **验收证据**：红前置两例精确红（parse 空表红 + 端到端 3 秒超时红证明真实挂死）；反向中和 fail-closed 后两例再次精确红，`cp`+`cmp` 逐字恢复后 sla 包全量 1.099s 全绿、gofumpt v0.7.0 零命中、哨兵=0。注：原承载 PR #283 含 7589 行删除（倒退分支，会回退 QA-0303 等），本轮从最新 main 干净隔离树只移植最小修复，见审计报告 §9.2。

## QA-0327 — 变更评审组成员更新跨租户身份回显 + 空引用 panic（P1，水平越权 + 500）

- **严重程度**：P1（跨租户用户身份泄漏 + 可触发的服务端 panic→500；身份面属审计敏感数据）。
- **影响范围**：`PUT /api/v1/change-review/members/:id`（`router/change_review_routes.go:16`，`change:write`）。`handlers/change_review/service.go::UpdateMember` 在成员行通过本租校验后，用无租户谓词的 `s.client.User.Get(ctx, member.UserID)` 解析引用用户并回显 `userName`/`email`。`ChangeReviewMember.user_id` 是不带 FK edge 的普通整数字段（`ent/schema/change_review_member.go:21`），历史导入/迁移可能留下指向他租用户或已不存在用户的成员行——`ListMembers` 已有同类纵深防御注释，但 UpdateMember 遗漏。
- **复现步骤**：① 租户 A 管理员；② 构造租户 A 的成员行，`user_id` 指向租户 B 用户（Stranger B / cr-b@example.com）；③ `PUT /change-review/members/{id} {"role":"chair","isActive":false}`；④ 修复前返回 200，响应体含 `"userName":"Stranger B","email":"cr-b@example.com"`（跨租户 IDOR）。变体：成员 `user_id` 指向不存在的用户 → `User.Get` 返回 nil+err，仅告警后 `user.Name` 解引用 → gin.Recovery 转 500，且成员角色已被改（半提交）。
- **根因**：① 身份回显的用户解析缺租户谓词（`User.Get` 实为 `Query().Where(ID(id)).Only()`）；② not-found 时继续解引用 nil `user`；③ 用户解析放在成员更新之后，失败留下「角色已改、响应失败」半提交；④ handler 用 `FailWithErr` 丢弃领域安全文案，统一压成「操作失败」。
- **涉及代码**：`itsm-backend/handlers/change_review/service.go`（`UpdateMember`）、`itsm-backend/handlers/change_review/handler.go`（`UpdateMember` 改 `RespondError`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：在请求租户内以 `Where(entuser.ID(existing.UserID), entuser.TenantID(tenantID)).Only(ctx)` 解析引用用户，且放在成员更新之前；缺失返回 `NewBusinessError(ParamErrorCode, "评审组成员关联的用户不存在或不属于当前租户，请先移除该成员", "")`，整笔拒绝（更新未发生）；handler 改用 `RespondError(c, err, "操作失败")` 透出领域安全文案、未知错误仍回落兜底。
- **回归用例**：`handlers/change_review/update_member_user_scope_test.go` 3 例——① 他租 user 引用不回显他租身份且零副作用（拒绝后角色/激活态未变）；② dangling user 引用是 4xx 而非 500、无半提交；③ 本租正常成员仍更新并正确回显本租姓名。
- **验收证据**：修复前两例精确红（① 200 泄漏 `Stranger B`/`cr-b@example.com`；② 500 + 真实 nil-deref 堆栈）；反向注入仅移除租户谓词（`MATCH_COUNT=1`，可编译）→ ① 再红（200 泄漏）；`cp`+`cmp` 逐字恢复两文件 `BYTE_IDENTICAL` 后整包 `go test ./handlers/change_review/... -count=1` EXIT=0（8 存量 + 3 新例全绿）；build(`-p 1 -s -w`)/vet/pinned gofumpt v0.7.0/docs-gate --strict 8/8 全绿。详见 `test-coverage-matrix.md` §11。
- **验证边界**：本轮零业务装配变更，未跑 Playwright / 场景 A–G / 真实 PG 并发 / 空卷首装 / 升级预检 / 备份恢复；缺陷在同步 HTTP 请求路径，集成测试足以确定性复现与回归。

## QA-0329 — 工单评分业务拒绝文案被吞成「操作失败」（P2，错误信息不可操作 / 需求 #9）

- **影响范围**：`POST /api/v1/tickets/:id/rating`（路由带 `ticket:update`）。服务层对三类业务违规返回带可操作文案的 `BusinessError`：待解决工单「只能对已解决或已关闭的工单进行评分」、非申请人「只有申请人可以评分」、重复评分「该工单已经评分过了」；但 handler 用 `common.FailWithErr(c, err, "操作失败")`，`classifyError` 已提取领域文案却被 `FailWithErr` 丢弃，只写 publicMsg。用户看到「操作失败」无从判断该换工单、换账号还是查看已有评分——业务拒绝退化成无信息盖章，评分闭环在客户端无法自恢复。HTTP 状态码/业务码正确（400/1001、403/2003、409/4090），仅文案失信息；与「防枚举」无关（不涉及存在性泄露）。
- **复现步骤**：① 造一条 `status=open` 工单，申请人持 `ticket:update` 提交 `{"rating":5}` → 修复前 400/1001 但 message=`操作失败`，不含状态原因；② 同租户非申请人对 `resolved` 工单评分 → 403/2003 但 message=`操作失败`；③ 申请人对已评分工单再提交 → 409/4090 但 message=`操作失败`。
- **根因**：`handlers/ticket_rating/handler.go::SubmitRating` 错用 `FailWithErr`（其注释明确「保留 handler 传入的 publicMsg 而不是领域错误自带文案；需要领域文案时用 RespondError」）。领域文案是面向中文终端用户的可操作提示，正是应当透出的那一类；用错 helper 与 r81 的 change-review 同源。
- **涉及代码**：`itsm-backend/handlers/ticket_rating/handler.go`（`SubmitRating` 错误分支一行改为 `common.RespondError`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；未分类错误仍回落 fallback 且不泄漏 `err.Error()`。
- **修复**：`FailWithErr` → `RespondError`：分类成功透出领域安全文案；未分类（驱动错误等）回落 `操作失败`，`classifyError` 对未知错误返回 `ok=false` 保证不泄漏内部串。
- **回归用例**：`handlers/ticket_rating/rating_error_message_test.go` 三例——三类业务拒绝的 message 必须包含各自可操作文案；另有一例未分类错误仍回落 generic、不含内部串（正控制）。复用同包 `newFixture`（真实 ent + SetupRoutes + JWT）。
- **验收证据**：修复前三例精确红（message=`操作失败`，日志可见领域层已构造正确文案）；反向注入把 `RespondError` 改回 `FailWithErr`（`MATCH_COUNT=1`，可编译）三例再精确红；`cp`+`cmp` 逐字恢复后整包全绿（含既有 HTTP 契约 7 例）；`handlers/ticket_rating` 与 `common` 包 `go test` EXIT=0、vet/gofumpt v0.7.0 干净、docs-gate --strict 8/8、C.6.4 产物面 388=388 不变。
> r85 更新：本轮基于 `origin/main@42555c9a`，新增 QA-0330（评审组审批人跨租户身份泄漏 + 停用成员可审批）。

## QA-0330 — 变更审批链评审组解析注入他租审批人 / 停用成员（P1，跨租户身份泄漏 + 审批绕过）

- **影响范围**：`review:REVIEW` / `review:EREVIEW` 审批链步骤（变更 / 服务申请的审批计划求值）。`resolveReviewMembers` 注释声明「租户隔离、仅活跃成员」，但成员行 `ChangeReviewMember.user_id` 是无 FK edge 的整数字段——历史脏数据、用户跨租户重装后主键复用都可能让它指向他租用户。旧实现只给成员行查询加 `TenantID` 谓词，用户详情却用无租户谓词的 `client.User.Get(ctx, m.UserID)` 解析，于是他租用户 ID + 姓名被注入本租变更审批链的 `ApproverIDs` / `ApproverNames`，外租人员成为本租变更的合法审批人（P0-04 租户隔离 + P0-01 审批归属一致性）；停用成员（`active=false`）同样被当成可审批人，指派给无法登录的账号会造成永久无人可批。
- **复现步骤**：① 建租户 A、B；② 在 A 建 REVIEW 成员行，`user_id` 指向 B 的用户，另建一条指向 A 的停用用户和一条指向 A 的活跃用户；③ 用 `role="review:REVIEW"` 的审批链在租户 A 求值；④ 修复前 `ApproverIDs` 含 B 用户与停用用户 ID，`ApproverNames` 回显他租姓名。
- **根因**：用户详情读取缺少租户谓词与 `active` 过滤；同文件 `resolveFallbackApprovers` 与 `handlers/change_review/service.go::ListMembers` 已有正确口径，唯独本路径遗漏。
- **涉及代码**：`itsm-backend/internal/services/approval_chain_evaluation.go`（`resolveReviewMembers` 一处查询）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：用户详情改用 `client.User.Query().Where(user.ID(m.UserID), user.TenantIDEQ(tenantID), user.Active(true)).Only(ctx)`，缺失即静默跳过，与同文件兜底解析与管理端列表口径一致。
- **回归用例**：并入既有 `internal/services/approval_chain_evaluation_test.go` 两例——① `TestEvaluateApprovalChain_ReviewMembersTenantScopedAndActive`（经公开 `Evaluate` 断言他租/停用都不进候选、本租活跃保留）；② `TestResolveReviewMembers_TenantScopedAndActive`（直接断言解析函数，防「只堵 Evaluate 一条路」假修复）。
- **验收证据**：修复前两例精确红（`[]int{1,2,3} should not contain 2 / 3`，姓名同样泄漏）；反向注入仅移除 `TenantIDEQ`（`MATCH_COUNT=1`，可编译）他租用户再次进入候选；`cp` + `cmp` 逐字恢复后两例全绿；`internal/services` 整包 `go test` 99.994s 全绿；build(`-p 1 -s -w`)/vet/pinned gofumpt v0.7.0 通过。详见 `test-coverage-matrix.md` 与 `release-gates.md` 的 r85 记录。
> r86 更新：本轮基于 `origin/main@42555c9a0`，新增 QA-0331（CMDB 统一 CI 类型基线只给 8 类、缺 5 类统一抽象，商业场景 B/C 无落点，P1）。
> r86 补登记：QA-0332（CI 属性模板既无种子也无前端入口，P1）—— 见文末与审计报告 §10.4，代码修复留作下一轮独立切片。
> r81 更新：本轮基于 `origin/main@a9e4c1a1d`，新增 QA-0327（变更评审组成员更新跨租户身份回显 / 空引用 nil-deref 500）。

## QA-0331 — CMDB 统一 CI 类型基线只给 8 类，缺 5 类统一抽象（P1，商业场景 B/C 无落点）

- **影响范围**：`itsm-backend/pkg/seeder/manifest_definitions.go` 的 `ciTypeDefinitions()`、`itsm-backend/config/seed/default.json` 的 `ci_types`。CMDB 建项的类型下拉开箱只有 8 项通用类型（server/database/network/storage/application/middleware/cloud_vm/kubernetes），任务书要求的 13 类统一 CI 抽象缺 `business_service` / `application_environment` / `deployment` / `runtime_instance` / `container` / `industrial_equipment`。后果：①「一个应用多套独立生产环境」的应用拓扑（服务→应用→环境→部署→实例）无法建模；②工业设备（制造设备维护场景 C）没有类型可挂，CI 台账退化为自由文本 `ci_type` 字段；③业务服务节点缺失，影响分析无法从技术资产跨到业务线。
- **复现步骤**：① `ciTypeDefinitions()` 返回 8 条，逐一比对 13 类必需 code，缺 6 条；② `config/seed/default.json` 的 `ci_types` 同样只有 8 条；③ 全新部署后打开 CMDB 建项表单，类型下拉只有 8 项。
- **根因**：CMDB 类型目录是数据驱动的（`ci_types` 表 + `CIAttributeDefinition` 属性模板 + 父子层级），模型层完备；但产品基线只铺了通用 IT 资产，未按统一 CI 抽象补齐。`business_service` 仅出现在独立 CMDB 兼容入口（`cmd/cmdb/main.go` 的 `cmdb_ci_business_service`）与工具入参枚举中，主链路基线未落地——双轨且主链缺失。
- **涉及代码**：`itsm-backend/pkg/seeder/manifest_definitions.go`（`ciTypeDefinitions()`，+6 条）、`itsm-backend/config/seed/default.json`（`ci_types`，+6 行）、`itsm-backend/pkg/seeder/manifest_digest_test.go`（+2 个守卫测试）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：①内置基线补齐到 13 类；②shipped default.json 同步补齐——该段合并语义是**整体替换**（`mergeSeedConfig` 对 `override.CITypes` 直接赋值；`expectedCITypes()` 在 JSON 非空时完全以 JSON 为准），两处不同步则补的类型永不生效；③历史 code `server`/`cloud_vm`/`kubernetes`/`network` 不重命名——它们被 `ci_type` 字段默认值 `"server"`、云发现投影 `ecs|cvm|ec2→cloud_vm` 与 `pod→kubernetes`、规范类型排序白名单硬编码依赖，重命名会让存量 CI 指向已不存在的类型并打断发现链路。
- **升级路径**：内置清单已计入 `cmdb-core` 组件摘要（`manifest_digest.go` 的 `ci-type-default=` 条目），新增类型改变 checksum → 存量部署升级时 cmdb-core 重放 → `seedCITypes` 的「存在则跳过、不存在则创建」把新类型补进存量租户。零 DDL、零数据迁移。
- **回归用例**：并入既有 `manifest_digest_test.go` 两例——`TestBuiltinCITypesCoverUnifiedCIabstraction`（13 类齐备且属性非空）、`TestShippedDefaultJSONCITypesMatchBuiltinBaseline`（双向一致：shipped 有而内置无、内置有而 shipped 无、同名属性漂移均须红）。并入既有文件避免 C.6.4 产物面棘轮。
- **验收证据**：红前置精确红于「CI type baseline missing business_service」；两路反向注入（shipped 删 `industrial_equipment` → 精确红「would never be installed」；内置删 `business_service` → 两例各自精确红）后 `cp`+`cmp` 逐字恢复，哨兵=0；`pkg/seeder` 整包 22.674s 全绿；`internal/initialization` / `cmd/...` / `internal/services` 全绿；gofumpt v0.7.0 零命中、vet 通过、docs-gate 8/8、gate-at-head C.6 判定行一致 0 FAIL。详见 `docs/audit/product-audit.md` §10.2。

## QA-0332 — CI 属性模板既无种子也无前端入口，补齐的类型是空壳（P1）

- **影响范围**：CI 属性模板（`ci_attribute_definitions`）。模型完备（`ent/schema/ciattributedefinition.go` 18 字段：type / required / unique / default_value / validation_rules / enum_values / reference_type / group_name / placeholder / is_searchable / is_system 等）；后端 CRUD 完整（`router/cmdb_routes.go:72-84` 列表 / 详情 / 增 / 改 / 删）。但 **① `pkg/seeder` 无 `seedCIAttribute*` 函数，属性模板不在 `manifest_digest.go` 任何组件摘要内 → 没有任何内置模板；② 前端 `app/(main)/cmdb/ci-types/page.tsx` 零 `attribute` 引用，`lib/api/cmdb-api.ts` 无属性模板 API 封装 → UI 上无处可维护**。后果：QA-0331 补齐的 13 类 CI 类型是**空壳**——有类型名、无属性定义；运营人员无法为 `industrial_equipment` 定义「设备编号 / 厂商 / 位置 / 运行状态 / 维保计划」，也无法为 `runtime_instance` 定义「副本数 / 镜像 / 端口」。任务书「工业设备模型支持扩展属性、但不污染通用 CI 核心模型」无法落地。
- **复现步骤**：① `grep -rn "seedCIAttribute" itsm-backend/pkg/seeder/` → 零命中；② 全新部署后查 `ci_attribute_definitions` → 空表；③ 打开 CMDB「配置项类型」页 → 无属性模板入口；④ `GET /api/v1/cmdb/ci-types/:id/attributes` 返回空数组。
- **根因**：属性模板是「类型 → 属性」的二级数据模型，产品基线只覆盖了一级（CI 类型），二级既无种子也无 UI 入口。
- **修复建议（下一轮切片）**：① 新增 `seedCIAttributeDefinitions()`，与 CI 类型同事务、同组件（`cmdb-core`）落地，属性模板清单必须纳入 `cmdb-core` 摘要——否则存量租户收不到新模板；② 属性模板绑定 `ci_type_id`（表已有 `(tenant_id, ci_type_id, name)` 唯一索引，天然支持按类型挂模板，符合「不污染通用 CI 核心模型」）；③ 优先为 `industrial_equipment` 与 `runtime_instance` 提供内置模板；④ 前端在 `cmdb/ci-types/page.tsx` 增加属性模板抽屉（按类型分组、必填/唯一/枚举/引用类型编辑），`cmdb-api.ts` 补 5 个方法；⑤ 回归：播种幂等、摘要变更触发存量重放、前端组件测试覆盖属性模板增删改主路径。
- **验收证据**：**V4.0 r90 已修复，待 PR 审批**。回代码复核修正根因：前端 `admin/cmdb-types/page.tsx` 已有完整属性模板编辑器（r87 结论），且前端从不调用 `/cmdb/attributes/*` CRUD（仅 `types/cmdb.ts` 声明），真实消费路径是 `CIType.attributeSchema`（`ci-editor-shared.ts:196` / `CIBasicInfo.tsx:41`）。缺口是 seeder 从未写该字段，不是二级表无种子。修复：`CITypeSeed` 增 `AttributeSchema`，`ciTypeDefinitions()` 为 business_service/application_environment/deployment/runtime_instance/industrial_equipment 5 类内置模板；`seedCITypes` 创建时写入并对存量空模板（NULL）按 `AttributeSchemaIsNil()` 回填、不覆盖租户自定义；`default.json` 同步（整体替换语义）；`cmdb-core` 摘要纳入 `ci-attr-schema-default=` 以触发存量重放。4 例判别测试（含真实 seeder 装配），两路反向中和精确红、`cmp` 逐字恢复。零 schema/迁移/路由/权限码/API/前端。细节见 `docs/audit/product-audit.md` §14。

## AUDIT-004 — `cmd/cmdb/main.go` 存在第二套 CI 类型清单，与主链路 code 命名不同（P2）

- **影响范围**：`itsm-backend/cmd/cmdb/main.go:245-263` 的 `ciClasses` 清单（`cmdb_ci` / `cmdb_ci_server` / `cmdb_ci_ip_switch` / `cmdb_ci_ip_router` / `cmdb_ci_ip_firewall` / `cmdb_ci_vm_instance` / `cmdb_ci_database` / `cmdb_ci_kubernetes` / `cmdb_ci_business_service`）与主链路 `pkg/seeder/manifest_definitions.go` 的 `ciTypeDefinitions()`（`server` / `cloud_vm` / `kubernetes` / `network` …）命名体系不同。
- **复现步骤**：对比两处清单的 name 取值——前缀与取值均不同；主链路已补 `business_service`，独立入口是 `cmdb_ci_business_service`。
- **根因**：`cmd/cmdb` 是独立 CMDB 兼容入口（历史上还有硬编码 `tenant_id = 1` 的问题记录），未收敛到主链路的类型词表。
- **影响**：运营人员若从独立入口建 CI，会与主链路台账互不相通；本轮补齐的 13 类统一抽象在独立入口不可见。
- **修复建议**：把 `cmd/cmdb` 的类型清单改为引用主链路 `ciTypeDefinitions()`（或明确标记该入口为 dev-only 并在 UI 隐藏），收敛为单一词表。
- **验收证据**：待回填（本轮仅登记）。

## QA-0333 — 值班回执 API 响应缺 json tag，前端读 undefined 致 UI 无法回执（P1）

- **影响范围**：QA-0303 值班回执四个端点（列表 / 详情 / 确认 / 拒绝）的 HTTP 响应；场景 B（告警事件闭环 + 值班回执）UI 不可签字。
- **复现步骤**：登录后进入值班回执列表，派单目标显示 `#`、值班人显示 `用户#undefined`、状态显示 `—`、操作列无「确认受理」按钮；抓包看 `GET /api/v1/on-call/acknowledgements` 响应为 `{"ID":4,"TargetType":"incident","TargetID":4,...}`（PascalCase），而前端按 camelCase 读取。
- **根因**：`handlers/on_call/acknowledgement.go` 的 `Acknowledgement` 结构体无 json tag，Go 默认输出 PascalCase；前后端单测都不校验真实 JSON 序列化形态（后端用结构体字段访问、前端用 camelCase mock），只能由 E2E 暴露。
- **涉及代码**：`handlers/on_call/acknowledgement.go`（+ 新增 `acknowledgement_json_contract_test.go`）。
- **修复**：给结构体 14 字段补 camelCase json tag（可选字段加 omitempty），与前端 `OnCallAcknowledgement` 类型对齐。零 schema/迁移/路由/权限码/API 契约（字段名集合不变）/前端。
- **验收证据**：V4.0 r102 已修复。红前置精确红于 PascalCase 键泄漏（真实 JSON 与证据包逐字一致）；反向中和后精确红、`cp`+`cmp` 逐字恢复、哨兵零命中；on_call 整包全绿；swagger 零漂移。详见 `docs/audit/product-audit.md` §21。

## QA-0334 — 通知偏好批量保存吞错、HTTP 200 假成功且半提交（P1）

- **严重程度**：P1（API 成功但数据库状态错误；通知渠道配置与界面不一致，直接影响 SLA 升级通知是否送达）。
- **影响范围**：`PUT /api/v1/notification-preferences`（`router/common_system_routes.go:214`，`notification:write`）→ `handlers/notification/handler.go::BulkUpdatePreferences` → `preferenceService.BulkUpdatePreferences`。批量设置某事件类型的邮件/站内/短信/推送开关时，任一条写入失败（DB 抖动、约束、超时）旧实现只打 Warn 日志后 `continue`，handler 用 `nil` error 回 200 且结果数组只含成功项。用户看不到失败信号；失败渠道随后按旧偏好投递或漏投，SLA 告警/审批提醒链路失真，重试又对已落库项重复写入。
- **复现步骤**：① 租户 A 用户 u1；② 批量请求 `[{eventType:ticket_created},{eventType:ticket_assigned}]`；③ 在第二条 `NotificationPreference.Create` 注入失败；④ 修复前返回 `err=nil`、响应仅 1 项、HTTP 200；⑤ 读库 `ticket_created` 已落库、`ticket_assigned` 不存在。更新分支变体：第一条已存在的 `ticket_created.email_enabled=true` 被改成 false、第二条失败 → 修复后旧值应保留 true。
- **根因**：`BulkUpdatePreferences` 逐条调用单条写入、捕获错误后 `continue`，既不上抛也无事务边界，且逐条用根客户端独立提交。
- **涉及代码**：`itsm-backend/handlers/notification/preference_service.go`（抽出 `createOrUpdatePreferenceWithClient`（`client *ent.Client` 承载查询/更新/创建），`BulkUpdatePreferences` 单事务 + `tx.Client()` + fail-fast）；`handlers/notification/handler.go`、路由、DTO 未改（Service 的 fail-closed 保证 200 响应诚实）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：整批一个 `s.client.Tx(ctx)`，`defer tx.Rollback()`（Commit 后 no-op）；任一条错误带 `第 N 条（事件类型）` 上抛，全部成功才 `Commit`。与 `handlers/systemconfig.BatchUpdateSystemConfigs`（QA-0323/r73）及事务连接归属纪律（QA-0301/r25）同口径。
- **回归用例**：`handlers/notification/preference_bulk_atomicity_test.go` 三例——① 创建分支部分失败：必须报错、不得返回部分数据、错误文案含 `ticket_assigned`、库中零行；② 正控制：全成功 2 条全部落库；③ 更新分支部分失败：第一条的旧值 `email_enabled=true` 必须回滚保留。全部使用真实 ent + SQLite 内存库（`cache=shared&_fk=1`，真实租户/用户 FK）+ ent hook 确定性故障注入。
- **验收证据**：修复前 2 例精确红（`Expected error ... but got nil`）、正控制绿；反向注入恢复 `continue` 吞错（`MATCH_COUNT=1`，可编译）两例再精确红；`cp` + `cmp` 逐字恢复后三例与整包（含既有 15 例）全绿。`go vet` / pinned gofumpt v0.7.0 / `go build -p 1 -ldflags='-s -w' ./...` / docs-gate --strict 8/8 均通过。详见 `test-coverage-matrix.md` §r92。

## QA-0335 — 分派规则畸形 actions：保存 200 假成功 + 执行 panic（P1，API 成功但业务不可用 / 错误信息不可操作）

- **影响范围**：`POST /api/v1/tickets/assignment-rules`（`assignment_rule:write`）、`POST /api/v1/tickets/assignment-rules/test`、`POST /api/v1/tickets/:id/auto-assign`（`ticket:assign`）、工单自动化规则触发路径。管理员可通过 HTTP 提交任意 `actions` JSON，写面无校验即落库返回 200；执行侧 `internal/services/ticket_assignment_rule_service.go::executeRuleAction` 对 `actionValue.([]interface{})` 与 `users[idx].(float64)` 做 unchecked type assertion。把 `round_robin`/`load_balance` 配成标量（如 `{"type":"round_robin","value":7}`），或数组里放字符串，执行即 panic：请求线程被 Recovery 兜成 500，工单没有被分派；规则试运行同样 500，操作员看不到「哪个字段写错了」，只能反复重试或删规则。
- **复现步骤**：① 以 `assignment_rule:write` 用户 POST `{"name":"坏规则","conditions":[],"actions":{"type":"round_robin","value":7},"isActive":true}` → 修复前 200 + 规则已落库；② 对任意工单 POST `/api/v1/tickets/:id/auto-assign` → panic → 500，工单 `assignee_id` 未变；③ 对历史脏规则 POST `/assignment-rules/test` → 500，无可执行原因。
- **根因**：写面（`CreateAssignmentRule`/`UpdateAssignmentRule`）把 `map[string]interface{}` 当作不透明 JSON 直存；执行侧假定数组形态且成员必为 float64，两处 unchecked 断言在管理员可配置输入上 panic；handler 错误分支用 `FailWithErr` 丢弃领域文案。
- **涉及代码**：`itsm-backend/internal/services/ticket_assignment_rule_service.go`（新增 `validateAssignmentRuleActions` / `ruleActionInt` / `ruleActionIntSlice` 单一判据，Create/Update/execute 三处共用；`executeRuleAction` 改 checked conversion）；`itsm-backend/handlers/assignment_smart/handler.go`（Create/Update 错误分支 `FailWithErr` → `RespondError`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：写面先校验再落库——`user` 必须正整数用户 ID，`round_robin`/`load_balance` 必须非空正整数 ID 数组，`type` 必须为三种受控值；执行面对历史坏配置复用同一校验，返回带字段指引的 400/4000 领域错误，试运行 reason 可见，不再 panic。数值转换兼容 JSON `float64` 与 Go 侧 `int`/`json.Number`，拒绝小数（避免静默截断责任人）。
- **回归用例**：`internal/services/ticket_assignment_service_test.go` 的 `TestAssignmentRuleMalformedActionsNoPanic`（4 子例：标量 value / user 数组 / 字符串成员 / 未知 type）与 `TestCreateAssignmentRuleRejectsMalformedActions`；`handlers/assignment_smart/rule_lifecycle_http_test.go` 的 `TestAssignmentRuleMalformedActionsHttpHonesty`（写面 400/4000 + 文案含 value；历史坏规则试运行 200 且 reason 指明动作配置错误）。
- **验收证据**：修复前服务层精确红（2 子例 `interface conversion ... not float64/[]interface{}` panic，另 1 例「期望 error 得到 nil」），HTTP 层修复前 200 把坏规则落库；反向注入移除写面与执行面两处校验（各 `MATCH_COUNT=1`、可编译）后两层精确红，`cp`+`cmp` 逐字恢复后 affected 两包全绿（`internal/services` 101.757s / `handlers/assignment_smart` 0.234s）；`go build -p 1 -ldflags='-s -w' ./...`、`go vet`、pinned gofumpt v0.7.0、docs-gate --strict 结果见 `test-coverage-matrix.md` §9。
> r99 更新：本轮基于 `origin/main@f8442819c4`，新增 QA-0340（事件通用更新绕过解决/关闭/重开专用动作，SLA 与 BPMN 副作用失联）。
> r102 更新：本轮基于 `origin/main@65e79e77d`，新增并修复 QA-0342（变更单受指人跨租户 / 停用写入，API 200 但 DB 状态错误）。

## QA-0336a — 工单生命周期第三入口缺 SLA / BPMN 收敛（路径不对称，P1）

- **影响范围**：`PUT /api/v1/tickets/:id`（`handlers/ticket/service.go` 的 `Service.Update`）。该端点把 `status` 字段随表单一起提交，因此「解决 / 重开 / 关闭」三个业务动作在这里有**第二个可达入口**。工单生命周期共四条写入口，其余三条已与权威事实同生共死：

  | 入口 | 解决→SLA收口 | 重开→SLA复原 | 关闭→BPMN终止 |
  |:--|:--:|:--:|:--:|
  | `POST /tickets/:id/resolve` | ✅ | — | — |
  | `POST /tickets/:id/close` | — | — | ✅ |
  | `PUT /tickets/:id/status` | ✅ | ✅ | ✅ |
  | `POST /tickets/workflow/reopen` | — | ✅ | — |
  | **`PUT /tickets/:id`** | ❌ | ❌ | ❌ |

  三处失联：
  1. **重开**（`resolved → open/in_progress`）：`sla_states` 停留 `met|breached` 且 `resolved_at` 非空 → `FindOverdueAggregateIDs` 只扫 `status=active`，该工单**永久退出逾期列表与看板分母**；下一次解决还会被 `RecordResolutionInTx` 的「已 resolved 幂等早退」吞掉（`service/sla/store.go:348`），SLA 计时彻底失联。
  2. **解决**（`→ resolved`）：`sla_states` 停留 `active`，解决后的工单仍被逾期扫描当作未解决计入分母。
  3. **关闭**（`→ closed`）：BPMN 流程实例不终止、遗留待办不取消——**F1 同构形态**（`ebc01a701` 修过 `/close` 与 `/status` 两个入口，本入口被漏掉），表现为「工单已关闭却不断冒出新待办」。

  属「API 200 但数据库状态错误 / 权威事实与业务事实分叉」，直接卡死场景 A（企业 IT 服务台）的 SLA 与流程闭环。
- **复现步骤**：① 造 `status=resolved` 且 `sla_states.status=met` + `resolved_at` 非空、解决截止时间已过的工单；② `PUT /api/v1/tickets/:id` body `{"status":"open","version":<v>}` → 200，工单变 `open`；③ 读回 `sla_states` → 仍 `met` + `resolved_at` 非空；④ `FindOverdueAggregateIDs` → 该工单**不在**列表中；⑤ 再次 `PUT {"status":"resolved"}` → `RecordResolutionInTx` 因 `resolved_at` 非空**早退**，SLA 永不收口。关闭路径同理：`PUT {"status":"closed"}` 后 BPMN 实例仍 `running`、待办仍可完成。
- **根因**：收敛点虽落在 service 层（对），但**分派逻辑只覆盖「专用状态入口」**（`ResolveTicket` / `CloseTicket` / `UpdateStatus` / `workflow/reopen`），通用更新入口 `Update` 自带 `status` 字段却未走分派。逐个 handler 补必漏——与 r59/r45 的判据同构：**「同一业务动作的多条路径必须对称」**。
- **现网可达性**：非理论死路径。`itsm-frontend/src/components/ticket/TicketDetail.tsx:1325` 编辑表单含 `status` 字段 → `TicketApi.updateTicket` → `PUT /api/v1/tickets/:id`；`itsm-frontend/src/components/ticket/TicketKanban.tsx:196` 看板拖拽 → `updateTicket(ticket.id, { status: newStatus })` → 同一端点。
- **修复**：`handlers/ticket/service.go` 新增 `applyUpdate`，把 `Update` 的写面按「本次是否改变工单状态」分派到与其它入口**同一条**收敛路径——`→ closed` 走 `closeWithWorkflowTermination`（拿事务 client 终止 BPMN 实例）；`→ resolved` 走 `ResolveTicketWithTxHook` + `slaResolutionHook`（SLA 收口与状态写入同事务）；`→ open/in_progress` 且属重开走 `ReopenTicketWithTxHook` + `ReopenTx`（SLA 复原与状态写入同事务）；状态未变或其余状态回落普通 `repo.Update`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **回归**：`handlers/ticket/update_sla_symmetry_test.go` 4 例——重开后清 `resolved_at`、回 `active`、**重新进入逾期扫描分母**（闭环断言）；解决后写入 `resolved_at`、退出 `active`、**不再出现在逾期列表**（闭环断言）；SLA hook 失败时整笔状态写入回滚（不留「工单已 resolved 但 SLA 仍 active」的半截事实）；写 closed 必须经事务钩子并终止 BPMN 实例、终止器拿到**事务 client**（F1 同构锁）。
- **r95b 补强（Codex 自动评审两发现，均成立）**：① **生命周期分派丢弃同请求提交的其它字段**——r95 的 `applyUpdate` 分派到三个 **status-only** 钩子，它们各自构造只含 `Status`/`Version`（解决时另加 `Resolution`）的新 params，同请求提交的 title/description/priority/assignee/category/formFields 全部被丢弃而 API 返回 200（假成功）；现网载荷=详情页编辑表单（`TicketDetail.tsx` 的 status 下拉与 title/priority 同表单提交）。② **丢失客户端 version，stale 写入被静默放行**——r95 三个分派分支都传 `current.Version`（服务端刚读到的版本），CAS 永远命中，而旧 `repo.Update` 用 `params.Version` 会返回 409；分派等于把乐观锁从「客户端版本」降级成「无条件覆盖」，过期客户端可覆盖别人刚做的生命周期决策。**修复**：新增窄契约 `TxTicketLifecycleUpdater`（`UpdateTicketWithTxHook`）+ `TxTicketLifecycleHook`，由 `EntRepository` 走底层 `TransactionalUpdater.UpdateWithTxHook` 携带**完整 UpdateParams** 与**客户端 version**，在同一事务内既写全部字段又执行 SLA/流程钩子；`applyUpdate` 三个分支统一改走它。**回归**：新增三例——解决分支字段保全（标题+优先级+解决方案全部落库且 SLA 收口语义不变）、关闭分支字段保全、stale version 解决写入必须 409 且状态不得被推进。三路反向验证（退回普通更新 / 模拟 status-only 丢字段 / 放行 stale version）各自精确红在对应断言，`cp`+`cmp` 逐字恢复，哨兵=0。零 schema/迁移/路由/权限码/API/前端。补强后的不变式：**同一业务动作的每条路径，必须在同一事务里写入「客户端提交的完整字段集 + 客户端提交的 version」，并在该事务内完成权威副作用。** 详见 `docs/audit/product-audit.md` §16。
- **验收证据**：**V4.0 r95 已修复（r95b 补强），待 PR 审批**。四例红前置精确红于「重开后必须清除 SLA 权威解决时间戳」「解决后必须写入 SLA 权威解决时间戳」「hook 失败不得返回成功」；三路反向注入（中和 closed 分支 / 中和 resolved 分支 / 中和重开分支）各自精确红在对应断言，`cp`+`cmp` 逐字恢复，哨兵=0。`handlers/ticket` 整包 1.5s 全绿；`internal/services` 101s / `internal/layering` / `service/sla` 全绿；`go build ./...` EXIT=0、vet 通过、gofumpt 零命中。详见 `docs/audit/product-audit.md` §15。

## QA-0336b — 规则自动分派把工单指派给跨租户/停用用户（P1，API 200 但 DB 悬空引用 / P0-01+P0-04）

- **影响范围**：两个生产入口——① 工单创建时按 TicketType 绑定规则自动分派（`ticket_service.go` → `AutoAssignWithRule`）；② `POST /api/v1/tickets/:id/auto-assign`（`ticket_assignment_smart_service.go::tryRuleBasedAssignment`，路由带 `ticket:assign`）。规则 `actions` 的 `type=user` / `round_robin` / `load_balance` 产出裸用户 ID 后直接 `SetAssigneeID` 落库，无归属/激活校验。
- **复现步骤**：① 租户 A 管理员建规则 `{"type":"user","value":<租户 B 用户 ID>}`（误配或接口篡改）；② 租户 A 建工单触发绑定规则自动分派，或对新工单调 `auto-assign`；③ 修复前返回 200 + `AssignedTo=<租户 B 用户 ID>`，读回 `ticket.assignee_id` 为他租 ID——本租处理人列表查不到该单，他租账号按租户谓词也查不到（悬空引用），SLA 责任人与工作流执行人不一致。④ 规则指向本租已停用用户（`active=false`）时同样落库，工单指派给无法登录账号。
- **根因**：`executeRuleAction` 只做类型断言与取模，返回裸 ID，不带租户/激活语义；两个调用点信任这个 ID 直接写库。对比 `ForwardTicket`（转发接收人 `user.TenantIDEQ(tenantID)+Active(true)`）与 `AssignTicket`（`getAvailableUsers` 同样双谓词），规则路径是唯一遗漏面。
- **涉及代码**：`itsm-backend/internal/services/ticket_assignment_smart_service.go`（新增 `validateRuleAssignee`，在 `AutoAssignWithRule` 与 `tryRuleBasedAssignment` 两处写库前调用）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：新增 `validateRuleAssignee(ctx, tenantID, userID)`：拒绝 `userID<=0`，并要求 `user.ID + user.TenantIDEQ(tenantID) + user.Active(true)` 命中后再落库，与既有接收人口径一致。绑定规则入口命中即返回领域错误（400/1001「分配规则指向的用户不存在、已停用或不属于当前租户」）；自动分派入口跳过该规则并 `continue` 到下一条/智能分配，记录 Warn 日志，保证整体可用性。
- **回归用例**：并入既有 `approval_service_auto_assignment_test.go`（避免 C.6.4 产物面增长）的 `TestRuleAutoAssignRejectsForeignAndInactiveAssignee` 四子例：跨租户被指派人拒绝（绑定规则入口）、停用被指派人拒绝（绑定规则入口）、本租激活用户正控制仍落库、跨租户被指派人在 auto-assign 入口被拒并降级。真实 ent + SQLite 内存库（`cache=shared&_fk=1`）。
- **验收证据**：修复前两入口精确红（「An error is expected but got nil」+ auto-assign 落他租 ID）；反向注入把租户/激活拒绝中和为 `_ = ok`（`MATCH_COUNT=1`，可编译，保留 import 使用）后三子例再精确红；`cp`+`cmp` 逐字恢复后 4/4 全绿。`internal/services` 整包 116.571s ok（另一次 110.992s 因 timer 时序用例在满载下偶发失败，单独重跑 `TestTimerScheduler_ScheduleAndFire` PASS、整包重跑 PASS，非本批引入）、`handlers/assignment_smart` 整包 0.166s ok、vet EXIT=0、pinned gofumpt v0.7.0 两文件零输出、C.6.4 产物面 388=388 不变。
> r93 更新：本轮基于 `origin/main@f8442819c4`，新增并修复 QA-0335（分派规则畸形 actions 保存假成功 + 执行 panic）。

## QA-0337 — BPMN 任务审计归属由跨租户实例反推（P1，跨租户审计污染 / 审计丢失）

- **影响范围**：`itsm-backend/internal/services/bpmn_audit_service.go` 的 `RecordTaskAssigned` / `RecordTaskClaimed` / `RecordTaskCompletedWithClient`。三处都用无租户谓词的 `client.ProcessInstance.Get(ctx, task.ProcessInstanceID)` 取实例，并把 `instance.TenantID` 作为审计行的 `TenantID`。`ProcessTask.process_instance_id` 是无 FK edge 的普通整数字段（`ent/schema/process_task.go`），历史导入、跨租户主键复用、数据修复都可能留下指向他租实例的悬空引用；实例行不存在时 `tenantID` 保持 0 仍写审计。后果：A 租户操作人姓名、候选人、流程变量写进 B 租户审计流（跨租户审计污染）；`tenant_id=0` 的审计在所有租户作用域查询中不可见（操作发生但无审计）。属 P0-04 租户隔离 + 需求 8「工单/资产/审批/审计一致性」。
- **复现步骤**：① 建租户 A/B，在 B 下建运行中的流程实例；② 建 `tenant_id=A`、`process_instance_id=B实例.ID` 的任务（schema 无 FK edge，合法落库）；③ 以 A 租户操作人调用 `RecordTaskClaimed`；④ 修复前审计行 `tenant_id=B`（判别用例实测 2 而非 1），B 租户管理员可见 A 的操作人；⑤ 变体：任务指向不存在的实例，审计行 `tenant_id=0`，任何租户都查不到。
- **根因**：审计归属取自「被引用的实例」而非「已通过对象级归属校验的任务」。任务侧 `AuthorizeTaskAccess` 已校验 `task.TenantID == 请求租户`，但审计写入另起炉灶、用无租户谓词读实例反推归属，两个权威源不一致。
- **涉及代码**：仅 `itsm-backend/internal/services/bpmn_audit_service.go`（新增 `taskAuditInstanceEnrichment`，三处 `TenantID` 赋值改为 `task.TenantID`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：实例业务键与定义 ID 只在 `task.TenantID` 内查询（同 tenant 时行为完全不变）；查不到时不写他租键/ID，用 `process_instance_key="unavailable"` 与按任务所属租户解析的定义 ID（再查不到用占位 1）——两者都是 `NotEmpty`/`Positive` 字段，不能返回空值让审计写入校验失败而丢审计。审计 `TenantID` 恒取 `task.TenantID`。
- **回归用例**：并入既有 `bpmn_process_executor_audit_test.go` 四例——分派/认领/完成三条写入各一例跨租户实例引用（断言审计行落在任务租户、操作人姓名未被改写）；一例同租户正控制（键/定义 ID 正常回填，防「一律置空」假修复）。并入既有文件以不触发 C.6.4 产物面棘轮。
- **验收证据**：修复前 3 例精确红（`expected 1, actual 2`，正控制绿）；反向注入旧口径（补回无租户谓词的实例查询、审计归属改从实例取，`MATCH_COUNT=3/1`）3 例再红、正控制仍绿；`cp` + `cmp` 逐字恢复（`BYTE_IDENTICAL`，哨兵计数 0）后 4/4 绿。相关三包 `go test -count=1` EXIT=0（96.973s / 2.821s / 5.835s）。详见 `test-coverage-matrix.md` r96 节与 `release-gates.md` r96 记录。
> r97 更新：基于 `origin/main@f8442819c` 修复 QA-0338（密码找回邮件服务生产装配遗漏）并登记 QA-0339。
> r98 更新：QA-0339 已修（配置化 `PUBLIC_BASE_URL` + 组合根注入 `SetBaseURL`，叠加 r97 分支同 PR #308）。
> r100 更新：基于 `origin/main@f986c8b3f` 修复 QA-0341（通用工单自动分配派给管理员，服务台接单 409 阻断）。
> r46 更新：本轮基于 `origin/main@9195502ec`（CI 绿），新增 QA-0312（Agent Learning Plane 发布门禁 TOCTOU）。
> r51 更新：本轮基于 `origin/main@7bdcd16aa`（CI 绿），新增 QA-0315（告警提升去重记账失败后重投重复建单）。
> r60 更新：本轮基于 `origin/main@0439958cd2`，新增 QA-0320（问题重开未回写 SLA 权威状态）。
> r66 更新：本轮基于 `origin/main@8e4b98fe4`，新增 QA-0322（批量删除假成功 / 跨租户 ID 静默跳过）。
> r73 更新：本轮基于 `origin/main@bd4365515`，新增 QA-0323（系统配置批量保存假成功 / 半提交）。
> r84 更新：本轮基于 `origin/main@42555c9a0`，登记并修复 QA-0326（全非法工作日配置导致 SLA 截止时间无限循环挂死，P0）。
> r83 更新：本轮基于 `origin/main@42555c9a0`，新增 QA-0329（评分业务拒绝文案被吞成「操作失败」）。
> r97 更新：本轮基于 `origin/main@f8442819c`，新增 QA-0338（资产/许可证请求体夹带他租关联 ID，API 200 但落库跨租引用）。

## QA-0338a — 密码找回邮件服务生产装配遗漏，生产恒返 503（P1，商业交付 / 账号自助）

- **影响范围**：全新部署后「忘记密码」对任意已注册邮箱恒返 `503/5003`，用户无法自助找回密码，只能求助管理员。前端 `/forgot-password`、`/reset-password` 与登录入口完整，产品承诺可达。
- **复现步骤**：① 全新部署（不注入任何 mock）；② 登录页点「忘记密码」提交已注册邮箱；③ 修复前恒 503「密码重置功能未启用：邮件服务未配置」。
- **根因**：`NewApplication`（`internal/bootstrap/app.go:1297`）构造 `authService` 后从未调用 `SetEmailService`，全仓亦无生产代码调用 `NewEmailService`；`s.emailService==nil` 走 fail-closed 分支。服务级/路由级测试自注入 mock 而全绿，属「测试注入 ≠ 生产装配」盲区（同 `SetSSOService`/`SetMatrixService`）。
- **涉及代码**：`internal/bootstrap/app.go`（NewApplication）、新增 `internal/bootstrap/auth_email_wiring.go`（字段映射）。
- **修复**：按 `cfg.SMTP.Enabled` 开关注入生产邮件服务；`passwordResetEmailConfig` 完成 SMTPConfig→EmailConfig 全字段映射；默认 `enabled=false` 行为不变。零 schema/迁移/路由/权限码/API/前端。
- **回归**：`internal/bootstrap/auth_email_wiring_test.go` 2 例（装配链 + 字段映射），红前置精确红、两路反向中和精确红后 `cmp` 逐字恢复、哨兵=0。
- **验收证据**：`go test ./internal/bootstrap/ ./handlers/auth/` EXIT=0；`go build ./...` EXIT=0；PR 待人工审批合并。浏览器 E2E NOT_RUN（分支未部署、prod 旧镜像，不伪造）。

## QA-0338b — 资产/许可证关联对象缺少租户校验（P1，跨租户引用写入 + 200 假成功）

- **严重程度**：P1（P0-04 租户数据边界 + 「API 成功但数据库状态不正确」；影响场景 B/C 设备↔CMDB↔许可证一致性）。
- **影响范围**：`POST /api/v1/assets`、`PUT /api/v1/assets/:id`、`PUT /api/v1/assets/:id/status`、`PUT /api/v1/assets/:id/assign`（`asset:{write,delete}`）；`POST /api/v1/licenses`、`PUT /api/v1/licenses/:id`（`license:{write}`）。`Asset.ci_id/assigned_to/parent_asset_id` 与 `AssetLicense.asset_id` 均为普通整数字段，写前无租户谓词。
- **复现步骤**：① 建租户 A/B，各自有用户、资产与 CI；② 租户 A 管理员 `POST /assets {"assetNumber":"X","name":"X","ciId":<B的CI>}` → 修复前 200，库里 A 资产 `ci_id` 指向 B 的 CI；③ 同法夹带 `assignedTo=<B用户>`、`parentAssetId=<B资产>`、`assetId=<B资产>` 均 200；④ `PUT /assets/:id/assign` 指派他租用户同样 200。
- **根因**：服务层只校验「目标行属于本租」，请求体携带的关联对象 ID 直接进 `SetNillableCiID/SetNillableAssignedTo/SetNillableParentAssetID/SetNillableAssetID`；handler 用 `FailWithErr` 即使有领域错误也会吞掉文案。
- **涉及代码**：`itsm-backend/handlers/asset/service.go`、`license_service.go`、`handler.go`。零 schema/迁移/路由/权限码/API 契约/前端变更；未改 C.6.4 计数（无 `internal/services` 新增文件）。
- **修复**：新增 `validateTenantOwnedReferences` / `validateAssetReference`，所有关联 ID 写入前在请求租户内按实体 ID + `TenantIDEQ` 查存在性，非正整数或跨租/不存在即 400 + 可操作文案，零写入；五个 handler 错误分支改 `RespondError` 透出领域文案，未分类错误仍回落 generic。
- **回归用例**：并入既有 `handlers/asset/cross_tenant_http_test.go`：`TestAssetPayloadReferenceTenantScope`（5 子例：建单三种他租引用、更新/指派拒绝且零副作用、同租引用正控制）与 `TestLicenseAssetReferenceTenantScope`（3 子例：创建拒绝、更新拒绝且原值不变、同租正控制）。
- **验收证据**：修复前 6 个负向子例精确红（全为 200 + 跨租 ID 已落库），正控制绿；反向注入移除四个租户谓词（`MATCH_COUNT=1`，可编译）6 个负向子例再红、正控制仍绿；`cp`+`cmp` 逐字恢复后整包 `go test ./handlers/asset -count=1` EXIT=0（1.416s）。详见 `test-coverage-matrix.md` §16 与 `release-gates.md` r97 增补。
> r94 更新：本轮基于 `origin/main@f8442819c`，新增 QA-0336（规则自动分派把工单派给跨租户/已停用用户）。

## QA-0339 — 密码重置邮件链接 baseURL 硬编码 localhost（P1，已修，V4.0 r98）

- **影响范围**：即便 QA-0338 完成装配，重置邮件里的链接仍是 `http://localhost:3000/reset-password?token=...`（`handlers/auth/service.go:33` `SetBaseURL` 全仓无生产调用点、`baseURL` 在 `NewService` 硬编码），生产用户点开指向本机，仍无法完成重置。
- **根因**：缺少生产 URL 配置项与注入；config/config.go 无 PublicBaseURL/FrontendURL 字段，compose/k8s 仅有前端 `NEXT_PUBLIC_*`（构建期 bake），无后端可用的对外域名来源。
- **修复（r98）**：配置先行——`config` 新增 `PublicBaseURL` + `PUBLIC_BASE_URL` env 覆盖 + 尾部斜杠归一 + 空值回落；各 compose/.env 配好对外地址（prod=`https://itsm.cloudmesh.top`，SaaS 从 `SAAS_DOMAIN` 派生，默认 dev=localhost）。代码侧 `NewApplication` 无条件注入 `SetBaseURL(cfg.PublicBaseURL)`。附带补齐 compose 缺失的 `SMTP_ENABLED` 与 `SMTP_FROM_EMAIL`（否则 r97 注入分支不触发 / From 空致 503）。- **验收**：配置守卫 2 例 + 装配守卫 1 例 + 行为守卫 1 例全绿，反向验证两路精确红、cmp 恢复、哨兵 0。浏览器 E2E NOT_RUN（未部署）。

> r92 更新：本轮基于 `origin/main@ae55ad674`（CI 27 success / 1 skipped），新增 QA-0334（通知偏好批量保存吞错、HTTP 200 假成功 / 半提交，P1）。

## QA-0340a — 事件通用更新绕过解决/关闭/重开专用动作（P1，API 200 但 SLA/BPMN/审计副作用失联）

- **影响范围**：`PUT /api/v1/incidents/:id` 与 `PUT /api/v1/incidents/:id/status`（共用 `handlers/incident/handler.go::Update` → `handlers/incident/service.go::updateIncident`）。该入口把 `status` 随表单一起写库，是事件生命周期动作的第二条可达入口：
  - `→ resolved`：无「解决方案」必填校验，不写 `RecordResolutionInTx`（SLA 停留 `active`，解决后的事件仍被逾期扫描计入分母），不写 `resolution` 审计事件，不推进 BPMN 待办（`advanceIncidentWorkflow`）；
  - `→ closed`：无「关闭说明」必填校验，不写 `closure` 事件、不推进 BPMN；
  - `resolved/closed → in_progress`：绕过专用重开动作，`ReopenInTx` 不回写，`sla_states` 停留 `met/breached` 且 `resolved_at` 非空 → 重开后的超期事件永久退出逾期扫描（与 QA-0311/QA-0318 同构）；
  - 附带数据污染：编辑已解决事件时表单原样回传 `status=resolved`，旧逻辑无条件 `ResolvedAt = now`，把首次解决时间重写为当前时间，MTTR 与 SLA 报表失真。
  生产服务 `internal/services/incident_service.go::UpdateIncident` 早有「解决/关闭必须走专用动作」守卫，但 HTTP 路径走的是 `handlers/incident` 自有的 `updateIncident`（直接 `repo.Update`），守卫被整条绕过。
- **复现步骤**：① 造 `status=in_progress` 事件并绑定 `sla_states.status=active`；② `PUT /api/v1/incidents/:id` body `{"status":"resolved"}` → 修复前 200，事件变 `resolved`、`resolved_at` 写入，但无 `resolution` 事件、`sla_states` 仍 `active`；③ `{"status":"closed"}` 同理；④ 对 `resolved` 事件（`sla_states.status=met` + `resolved_at` 非空）发 `{"status":"in_progress"}` → 200 且 SLA 仍 `met`；⑤ 对 `resolved` 事件发 `{"status":"resolved","title":"改标题"}` → 200 且 `resolved_at` 被刷新为当前时间。
- **根因**：同一业务动作存在多条写入口，HTTP 通用更新入口自带 `status` 字段却未接入生命周期领域用例的约束；守卫只落在其中一条路径上。与 QA-0336（工单 `PUT /tickets/:id` 失联 SLA/BPMN）同构——**收敛点必须覆盖所有能写该状态的入口**。
- **涉及代码**：`itsm-backend/handlers/incident/service.go`（`updateIncident` + 新增 `rejectLifecycleStatusViaUpdate`，移除无条件 `ResolvedAt`/`ClosedAt` 写入）；`itsm-backend/internal/services/incident_service.go`（`UpdateIncident` 补「重开必须走专用动作」、同状态视为普通更新、不再原地改写状态时间戳）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：通用入口在写入前拒绝三类转换并返回 `409/4090` 可操作文案（「解决事件请使用『解决事件』操作并填写解决方案…」「关闭事件请使用『关闭事件』操作…」「已解决或已关闭的事件请使用『重新打开』操作…」），请求零写入、不推进 version、不写审计事件；状态未变化（编辑表单回传当前状态）视为普通字段更新，不触发状态机也不改写时间戳。专用动作 `/resolve`、`/close`、`/reopen` 仍是唯一生命周期执行者（必填凭据 + SLA 回写 + BPMN 推进 + 专用事件）。
- **回归用例**：`handlers/incident/update_contract_test.go::TestUpdateGenericEntryCannotBypassIncidentLifecycle`（5 子例：resolve 409 零写入且 SLA 不变、close 409 零写入、reopen 409 且 SLA 不变、同状态编辑保留 `resolved_at`、专用 `/resolve` 正控制回写 SLA）；`internal/services/incident_service_test.go` 补 2 子例（生产服务重开拒绝、同状态不重写解决时间）。
- **验收证据**：修复前 4 例精确红（200 + 状态被改写 / `resolved_at` 被刷新）+ 正控制绿；反向注入 4 路（中和 HTTP 守卫 / 恢复 HTTP 时间戳写入 / 中和生产重开守卫 / 去掉生产同状态跳过）各自精确红在对应断言，`cp`+`cmp` 逐字恢复；`handlers/incident` 整包 6.6s、`internal/services` 整包 116.1s 全绿；vet / pinned gofumpt v0.7.0 / `go build ./...` / docs-gate --strict 全过。

## QA-0340b — 自动化规则「智能分配 / 发送通知」生产装配遗漏（P1，规则静默失效）

- **影响范围**：工单自动化交付（场景 A 服务台）。前端 `admin/tickets/automation-rules/page.tsx` 把 `auto_assign`（智能分配）、`send_notification`（发送通知）作为可选动作暴露给运营，后端 `TicketAutomationRuleService.executeActions` 对应分支有完整实现，但都包在 `if s.assignmentService != nil` / `if s.notificationService != nil` 内。组合根 `NewApplication` 构造自动化规则服务后从未注入这两个依赖，全仓无生产调用点 → 生产上两字段恒 nil：规则保存成功、页面显示已启用，却既不分配也不通知、无任何日志。
- **复现步骤**：① `grep -rn '\.SetAssignmentService(\|\.SetNotificationService(' itsm-backend --include=*.go | grep -v _test` → 零命中；② 读 `executeActions` 两分支确认 nil 检查包裹；③ 生产创建一条含 `auto_assign`/`send_notification` 的规则并触发 → 无分配、无通知、无错误。
- **根因**：组合根装配遗漏，与 r97 `SetEmailService` / SSO `SetSSOService` 同属「测试注入 ≠ 生产装配」盲区——服务级测试自注入 mock 全绿掩盖生产缺口。
- **涉及代码**：`itsm-backend/internal/bootstrap/app.go`（`NewApplication`）。零 schema/迁移/路由/权限码/API/前端变更。
- **修复**：在 `NewApplication` 复用已构造的 `ticketAssignmentService`（415 行）与 `ticketNotificationService`（411 行）注入 `ticketAutomationRuleService`（567 行构造），保留 nil 降级语义。
- **回归用例**：`itsm-backend/internal/bootstrap/automation_rule_assembly_test.go::TestAutomationRuleServicesAreInjectedInNewApplication`（复用 `functionSource` 范式锁定两条注入链）。
- **验收证据**：红前置源码谓词两注入均 MISSING（精确红）；两路反向中和各自精确红且另一谓词仍绿（判别力独立），`cp`+`cmp` 逐字恢复、哨兵=0；绿后置两注入均 FOUND、变量声明早于使用、作用域正确。详见 `docs/audit/product-audit.md` §17。

## QA-0341a — 事件优先级矩阵服务未装配（P1，待产品确认是否启用）

- **影响范围**：`internal/services/incident_service.go:288-289/717-730` 用 `priorityMatrixService.CalculatePriority(tenantID, impact, urgency)` 由影响度×紧急度算优先级，但 `NewPriorityMatrixService` 全仓无生产调用点、`SetPriorityMatrixService` 无生产调用 → 生产上 `priorityMatrixService==nil`，优先级恒回落默认 `medium`（有显式 priority 时不受影响）。
- **根因**：与 QA-0340 同族的组合根装配遗漏；但该服务还缺租户矩阵配置来源（`GetMatrix`/`SetMatrix` 走 system_configs），是否启用需产品拍板。
- **处置**：本轮仅登记不修——启用的话需同时注入服务 + 补全租户矩阵配置 + 回归优先级计算，单独立切片；若产品确认事件优先级恒由显式 priority 指定则关闭为「设计取舍」。
- **验收证据**：待回填（本轮静态审计登记）。

## QA-0341b — 通用工单创建即被自动派给管理员，服务台接单 409 卡单（P0，P0-01 服务台闭环阻断）

- **影响范围**：P0-01「员工创建工单 → 服务台接单 → 指派工程师 → 工程师处理 → 用户确认 → 关闭」。全新安装后员工在 `/tickets/create` 提交通用工单（不选工单类型），`POST /api/v1/tickets` 返回 `assigneeId=1`（系统管理员）；服务台坐席打开详情点「接单」→ `POST /api/v1/tickets/workflow/accept` 返回 `409/4090 工单已分配给其他处理人，请刷新后查看最新分配`，工单状态停在 `new`、BPMN 停在「任务分配」，闭环第一步即中断。浏览器 E2E 实测复现（工单 #2，`assigneeId=1`）。
- **复现步骤**：① 全新一次性栈，租户内存在管理员（最小 ID）、end_user、agent；② 员工浏览器登录 → `/tickets/create` 提交工单；③ 读回工单 `assigneeId=1`、`assigneeName=系统管理员`；④ 服务台坐席浏览器打开工单点「接单」→ 409，状态仍 `new`。
- **根因**：① `TicketService.CreateTicket`（`internal/services/ticket_service.go`）在 `configuredType == nil` 时也调用 `assignmentSmartService.AutoAssign`，绕过「未分配进入服务台待领取队列」与 `tier1-support` 组默认处理人语义；② `TicketAssignmentService.getAvailableUsers`（`internal/services/ticket_assignment_service.go`）查询租户内**全部**活跃用户（无角色过滤），评分并列时按主键先命中管理员（id=1）；③ `AcceptTicket` 的「已分配给其他处理人」冲突校验本身正确，是上游错误分配把合法接单人挡在门外。
- **涉及代码**：`itsm-backend/internal/services/ticket_service.go`（创建时自动分配触发条件）、`itsm-backend/internal/services/ticket_assignment_service.go`（自动分配候选池角色过滤）。零 schema/迁移/路由/权限码/API 契约/前端变更。
- **修复**：① 自动分配仅在 `configuredType != nil && configuredType.AutoAssignEnabled` 时触发（绑定规则优先，否则智能分配）；通用工单保持未分配进入待领取队列；② `getAvailableUsers` 在 `AutoAssign=true` 时候选池限定 `agent`/`technician`（`domain/role` 单一词表），推荐列表口径不变。
- **回归用例**：`internal/services/ticket_service_test.go`（并入既有文件）3 例——`TestCreateTicketWithoutTypeLeavesUnassignedForServiceDeskQueue`（未配置类型工单 `assignee_id=0`）、`TestAutoAssignCandidatePoolExcludesNonHandlingRoles`（类型开启自动分配时只派给 agent/technician）、`TestServiceDeskCanAcceptUntypedTicketCreatedByEmployee`（员工建单 → 坐席接单成功、状态 `in_progress`、处理人=坐席）。
- **验收证据**：修复前 3 例精确红（`assignee_id=1` 管理员 / 派给管理员 / 接单 409）；两路反向注入（恢复 `configuredType == nil` 触发条件、移除角色过滤）各精确红；`cp`+`cmp` 逐字恢复后 3 例全绿；`go test ./internal/services ./handlers/ticket ./handlers/assignment_smart ./handlers/ticket_workflow ./router` 全绿（EXIT=0）；`go build ./...` EXIT=0；`go vet ./internal/services` EXIT=0；pinned gofumpt v0.7.0 零输出。浏览器 E2E 场景 A 修复后复跑结果以 r98 证据包为准，未跑通前不标记 Passed。

## QA-0342a — main 分支 Ent 生成代码漂移导致 backend-ci 持续红线（P0，交付阻塞）

- **影响范围**：`origin/main@65e79e77d` 的 `backend-ci` run `49727793350` 中 Ent generated code drift job 真红（`make entgen-check` 报 4 文件 differ、exit 2）。main 红线被所有新 PR 继承；任何触碰 `Makefile` / ent schema / 生成器的 PR 都撞红。
- **复现步骤**：干净树 `bash itsm-backend/scripts/entgen.sh --check` → `M servicerequest.go` / `servicerequest/where.go` / `servicerequest_create.go` / `servicerequest_update.go`，`4 file(s) differ`。
- **根因**：r15（`0606faf54`）改服务申请幂等键 schema 后，4 个生成物被手工 gofumpt 成「本地包 import 单独分组」，与 pinned 生成器（ent v0.14.6）原始输出不一致。两种分组都满足 `gofumpt -l .`（Lint 一直绿）故长期潜伏；`backend-ci.yml` 的 entgen job 由 change-detection 门控（`ENTGEN_PATHS` 含 `Makefile`），PR #315 改了 Makefile → 门控转 true → main 上首次真正跑 `entgen-check` → 漂移显形。
- **涉及代码**：4 个生成文件（纯 import 分组），零 schema/迁移/路由/权限码/API/前端/语义变更。
- **修复**：`scripts/entgen.sh --apply` 同步 4 文件为生成器原始输出；回退 go.sum 的本地 Go 版本 side effect。未改生成器、未放宽门禁。
- **验收证据**：红前置 `--check` 4 文件 differ/exit 1（与 CI 逐字一致）；修复后 `--check` 0 文件 differ/exit 0；`gofumpt -l .` 全后端 0 文件；`git diff --check` 干净；build/vet 见审计报告 §19.4。浏览器 E2E / PG NOT_RUN（纯分组变更无运行时行为变化）。详见 `docs/audit/product-audit.md` §19。

## QA-0342b — 变更单受指人跨租户 / 停用写入（P1，API 200 但 DB 状态错误 + 跨租户身份泄漏）

- **影响范围**：`POST /api/v1/changes/:id/assign`（路由 `router/change_routes.go:21`，权限 `change:write`）与共用写漏斗 `Service.UpdateChange`（`handlers/change/service.go`）。`change.assignee_id` 是 `field.Int(...).Optional()` 的裸整数、无 user FK edge。变更域此前对受指人没有任何同租户 / 在职校验——而 ticket / incident / problem 三域都有 `ValidateAssignee`（`internal/services/ticket_service.go:1385`、`incident_service.go:197`、`handlers/problem/service.go:393`）。
- **复现步骤**：① 租户 A 的 super_admin 建一条 draft 变更；② `POST /changes/{id}/assign {"assigneeId": <租户B在职用户ID>}`（或本租户已停用用户 ID）；③ 修复前返回 200，响应 `assigneeId` 为该越界 ID；④ 查库 `changes.assignee_id=<越界 ID>`——变更单含风险快照 / 实施与回滚方案被静默指向他租员工或停用账号，详情/列表的 `assigneeName` 因 `hydrateUsers` 租户过滤而为空（跨租时），处理人永远看不到该变更（停用时），闭环断裂。
- **根因**：`AssignChange` handler 把请求体 `AssigneeID` 原样塞进 `existing` 后调 `UpdateChange`，后者只校验写权限（`datascope.CanWriteResource`，super_admin 恒真）与受影响 CI 归属，唯独漏掉受指人归属 / 在职校验；裸整数字段 + 无 FK 让越界 ID 直接落库。
- **涉及代码**：`itsm-backend/handlers/change/service.go`（新增 `validateAssignee`（requested/stored/tenantID）并在 `UpdateChange` 写入前调用，新增 `ent/user` import）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：受指人实际变化（新指派或改派，与 stored 不同）时才校验：`id>0` + `User.Query().Where(ID, TenantIDEQ, ActiveEQ(true)).Exist()`，缺失返回可操作 400/4000 文案并点名 ID；查询失败 fail-closed（409 + 稍后重试）；受指人未变化（历史脏数据 / 后来停用的老受理人）跳过，不阻断无关字段编辑；`entClient==nil` 属 legacy/单测装配跳过（生产组合根恒注入）。
- **回归用例**：`handlers/change/assignee_tenant_guard_test.go` 4 例——① 跨租户受指人拒绝且零写入；② 本租户停用受指人拒绝且零写入；③ 本租在职受指人照常指派（正控制）；④ 受指人未变化时停用不阻断普通字段编辑（边界）。真实 ent + SQLite 内存库，复用同包 `newTestService` 夹具。
- **验收证据**：修复前 2 负例精确红（`An error is expected but got nil`）、2 正控制绿；反向注入关闭守卫（`s.entClient == nil || true`，`MATCH_COUNT=1` 可编译）后 2 负例再精确红、正控制仍绿；`cp`+`cmp` 逐字恢复（SHA256 一致）、哨兵零命中。修复后 `go test ./handlers/change/ -count=1` 整包 5.562s EXIT=0（含存量全绿）；build/vet/pinned gofumpt v0.7.0/docs-gate --strict 见质量报告。

## QA-0345 — 工单分类所属部门跨租户引用（P1，API 200 但 DB 落了他租引用 + 裸 FK 错误 500）

- **影响范围**：`POST /api/v1/ticket-categories` 与 `PUT /api/v1/ticket-categories/:id`（权限 `ticket_category:create/update`）把请求体的 `departmentId` 原样写入 `ticket_category.department_id`（`ent/schema/ticketcategory.go` 中是对 Department 的真实 FK edge）。同一 service 里 `parentId` 按 `ID + TenantID` 校验、`workflowDefinitionKey` 经 `validateWorkflowKey` 校验租户，唯独 `departmentId` 零校验。数据库外键只保证部门行存在、不保证属于当前租户，故租户 A 可把分类挂到租户 B 的部门：API 200 + 库里留下跨租引用，部门维度的数据归属错乱（需求 P0-04 租户隔离 + 缺陷模式#2「API 成功但数据库状态不正确」）。传不存在的部门 ID 则暴露裸 FK 错误 → 500「操作失败」（需求 9 错误信息不可操作）。
- **复现步骤**：① 在租户 2 建部门 `FOREIGN-DEPT`；② 以租户 1 认证 `POST /ticket-categories` body `{"name":"网络故障","code":"net-fault","departmentId":<租户2部门ID>}` → 修复前 200，库里分类 `department_id` 指向租户 2 部门；③ `PUT /:id` body `{"departmentId":<租户2部门ID>}` → 200 且覆盖既有合法引用；④ 传 `departmentId=999999` → 500 + `FOREIGN KEY constraint failed`。
- **根因**：与 QA-0342（变更单受指人）/ QA-0338（资产关联对象）同构——请求体可控的外键引用只靠数据库「存在性」约束，缺应用层「租户归属」校验。跨租户但真实存在的部门能通过 FK，造成跨租引用。
- **涉及代码**：仅 `itsm-backend/handlers/ticket_category/service.go`（新增 `validateDepartment`，create/update 两处写入前调用）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：`validateDepartment(ctx, tenantID, departmentID)` 按 `department.ID + TenantID + DeletedAtIsNil()` 在请求租户内查存在性：缺失 / 跨租 / 已软删一律返回 `common.NewValidationError("所属部门不存在或不属于当前租户")` → handler `RespondError` 映射 400/4000 + 可操作文案，整笔不写入；查询失败 fail-closed；`departmentId=0`（清空）不参与校验。create 与 update 两条路径同口径。
- **回归用例**：`handlers/ticket_category/handler_test.go` 4 例——跨租创建拒绝且计数 0、跨租更新拒绝且不改写既有合法引用、不存在部门拒绝（原 500）、本租部门创建/更新放行。
- **验收证据**：修复前 3 精确红（200/200/500）+ 正控制绿；创建与更新两路反向注入各 `MATCH_COUNT=1` 可编译再精确红，`cp`+`cmp` 逐字恢复、哨兵零命中；整包 `go test ./handlers/ticket_category/` EXIT=0（1.433s）；pinned gofumpt v0.7.0 零命中；`go vet` / `go build -p1 -ldflags=-s -w ./...` EXIT=0（独占 GOCACHE，规避并行会话共享缓存损坏）。Playwright E2E / PG 集成 NOT_RUN（分支未部署、无 PG DSN，不伪造）。详见质量报告 `output/v4-round103-commercial-quality-report.md`。

## QA-0346 — 评分统计姓名富化缺少租户边界（P1，读面跨租户身份泄漏）

- **严重程度**：P1（P0-04 租户数据边界 / 需求 3 权限与数据一致；不篡改数值，只外泄身份标签）。
- **影响范围**：`GET /api/v1/tickets/rating-stats`（`ticket:read`）。`handlers/ticket_rating/service.go::GetRatingStats` 对本租已评分工单按 `assignee_id`/`category_id` 聚合后，用 `s.client.User.Get(ctx, assigneeID)` 与 `s.client.TicketCategory.Get(ctx, categoryID)` 取姓名——两个都是仅主键、无租户谓词的全局查询。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「Stranger B」与分类「Stranger Cat B」；③ 在 A 下建已评分工单（`rating>0`、`tenant_id=A`），其 `assignee_id`/`category_id` 指向 B 的两个 ID（历史跨租写入遗留、主键复用或脏数据均可产生，两字段均为无 FK edge 的普通整数）；④ 以 A 租户用户 `GET /rating-stats` → 修复前 `byAssignee[*].assigneeName` 显示 `Stranger B`、`byCategory[*].categoryName` 显示 `Stranger Cat B`，API 200。
- **根因**：工单行查询本身带 `ticket.TenantID(req.TenantID)`，但富化阶段回到「按全局主键 Get」的旧习惯，与主查询的租户作用域脱节；同一类读面身份泄漏已在 QA-0330/0337/0342 被逐个修复，评分统计是尚未覆盖的一处。
- **涉及代码**：仅 `itsm-backend/handlers/ticket_rating/service.go`（两处姓名富化改为租户内 `Query().Where(ID, TenantIDEQ).Only`）+ `rating_http_contract_test.go`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；未改 C.6.4 计数（无 `internal/services` 新增文件）。
- **修复**：处理人与分类姓名都限定在 `req.TenantID` 内查询；查不到（他租 / 已删 / 不可见）留空并 `Warnw`，与既有「引用对象不可见则姓名留空」降级口径一致；非 NotFound 查询错误仅告警不影响报表，不放大任何他租信息。
- **回归用例**：并入既有 `rating_http_contract_test.go` 的 `TestRatingStatsNoCrossTenantNameLeak`——他租处理人/分类引用各一例（断言姓名为空）+ 本租正控制各一例（断言姓名正常解析），避免「一律置空」的假修复。
- **验收证据**：修复前精确红（`Should be empty, but was LEAK-Stranger-Assignee-B`，API 200）；反向注入①两处租户谓词全移除 → 精确红在处理人断言；反向注入②仅移除分类租户谓词 → 精确红在分类断言（两路判别力独立）；`cp` + `cmp` 逐字恢复（`BYTE_IDENTICAL`，SHA256 `06a34d3a...`，哨兵计数 0）后整包 `go test ./handlers/ticket_rating -count=1` EXIT=0（0.630s）、`./router` EXIT=0（12.359s）；`go build -p 1 -ldflags='-s -w' ./...` / vet / pinned gofumpt v0.7.0 / docs-gate --strict 8/8 / gate-at-head 判定行一致 0 FAIL 全 PASS。

## QA-0347 — 发版流程不完整导致 main 双红、阻塞所有在途 PR（P0，交付阻塞）

- **影响范围**：`origin/main@321ac0f1f`（PR #321 发布 v1.6.74 之后）。两条真红同时挂在 main：`backend-ci / Test`（run `49955651133`）与 `docs / Version Truth`（run `49955651128`）。其中「Test」是 main 分支保护的 required check（`required_status_checks.contexts = [Lint, Build, Test, Frontend]`）→ **所有在途 PR 全部被阻塞**（实测 PR #320 / #322 的 CI 均撞这条）。
- **复现步骤**：① `gh api repos/heidsoft/itsm/actions/runs/49955651133/jobs` → `Test` conclusion=failure，日志中 `--- FAIL: TestAcceptanceVersionIsNotBehindLatestRelease`，消息逐字为「能力矩阵验收基线 2026.12.08 早于最新发布 2026-12-17（1.6.74）：发版时必须复核矩阵并同批更新」；② 同 run 集合中 `gh api .../runs/49955651128/jobs` → `Version Truth` conclusion=failure，10 个表面逐条 FAIL，canonical 为 `v1.6.73`；③ 本地隔离树复现：`node scripts/check-version-consistency.js --canonical="v1.6.73" --strict` → 逐字同一批 FAIL、exit 1；`go test ./handlers/capability/ -run TestAcceptanceVersion -count=1` → 精确红在同一断言。
- **根因（两层，同一源头）**：v1.6.74 的发版 PR 只做完了「对齐 10 个版本表面」这一件事——① 没复核能力矩阵（`acceptanceVersion` 停在 `2026.12.08`，而发布日是 `2026-12-17`）；② 没打 `v1.6.74` tag（canonical 取自 `git describe --tags`，tag 不存在 → canonical 停在 `v1.6.73` → 10 个表面全部被判漂移）。守卫本身**按设计工作**（它就是要拦下发版未复核），问题在于「发版必复核矩阵 + 必打 tag」这件事此前只存在于流程文档与人的记忆里，没有任何机器在发版提交上检查过。同一坑已在 v1.6.60 / v1.6.61 / v1.6.72 / v1.6.73 / v1.6.74 上复发**五次**。
- **涉及代码**：`itsm-backend/handlers/capability/handler.go`（基线常量）、`docs/product/itsm-commercial-capability-contract.md`、`docs/product/current-state.md`、`scripts/check-release-completeness.js`（新增）、`scripts/__tests__/release-completeness.test.js`（新增）、`scripts/check-version-consistency.js`（导出 + 假绿修复）、`scripts/__tests__/version-consistency.test.js`（新增 2 例回归）、`scripts/prepare-release.sh`、`/.github/workflows/docs.yml`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：① 复核能力矩阵后基线推进到 `2026.12.17`（三处同改；机械取证：registry 成熟度零变化、README/README.en 成熟度表 15 行逐行比对零等级变化、商业契约仅基线日期一行变化；v1.6.74 内容为域内加固与契约新增，不构成成熟度晋升）——**未改动任何成熟度等级、未放宽任何断言**；② 新增发版完备性守卫：①版本表面对齐 ②能力矩阵基线不早于发布日且与商业契约同源 ③tag 已存在，三者缺一即 fail-closed；接入 `prepare-release.sh`（打 tag 之前拦截）与 `docs.yml` Version Truth job；③ 修掉 `check-version-consistency.js` 的一处假绿路径（导出分支吞掉 `main()` → 静默 exit 0）。
- **验收证据**：能力矩阵整包 `go test ./handlers/capability/ -count=1` 全绿；脚本守卫测试 152/152 全绿；完备性守卫 7 例（版本推导 / 能力基线早于发布日 / 商业契约不同源 / 版本表面对齐 / --version 指向非最新条目 / CHANGELOG 缺失 fail-closed / 无带日期发布条目 fail-closed）；三路反向中和各自精确红、互不干扰，`cp`+`cmp` 逐字恢复；假绿路径反向注入后 5 例精确红（DIRECT_EXIT=0 而表面 1.6.74 ≠ canonical 1.6.73），恢复后 7/7 绿。详见 `docs/audit/product-audit.md` §22。
- **CI 实证（PR #323）**：首轮 `backend-ci/Lint` FAIL——红在 `scripts/static-gates/check-shell-var-boundary.sh`：`scripts/prepare-release.sh:159: $COMPLETENESS_CHECKER` 的中文逗号被 bash 当作变量名的一部分，`set -u` 下抛 unbound variable 掩盖真实失败（本轮引入）；改 `${COMPLETENESS_CHECKER}` 定界后第二轮 `Lint` SUCCESS、`Test` SUCCESS（核心修复在 CI 上确认生效）、`Build`/`Frontend`/`Fresh install`/`GA Gate` 全绿。首轮 `Version Truth` 的 job 日志里 `##[group]Run` 只有四步——**新接的完备性守卫与两个守卫测试根本没跑**：根因是 `check-version-consistency.js --strict` 在 tag 未创建时 exit 1，GitHub Actions 立即中止 job，其后步骤未执行；修法=把会失败的检查移到 job 最后（既有的红不因调序消失，只是不再掩盖其它检查）。

- **未闭合（需人工审批）**：`v1.6.74` tag 仍未创建 → `docs / Version Truth` 在打 tag 前必然仍红。打 tag 属发布动作，按协议不擅自执行；执行后需复核 main 上该 job 转绿。

### QA-0347 复核（V5.2 r125，2026-12-19，基准 `origin/main=8f6f90c11`）
- **状态变更（纠正旧记载）**：旧 §22 / 本条记载「`v1.6.74` tag 仍未创建 → Version Truth 必然红」已过时。远端实证 `refs/tags/v1.6.74`（annotated `371e38efc`，指向 `0def79cfc9df7e9e3fea927818dc1c981a8bd68b`）**已存在**；PR #324 head 的 `Version Truth` check 实测 `pass`。QA-0347 的「tag 缺失」子问题已闭合。
- **剩余未闭合**：main 两条 required check 红（backend-ci/Lint 两文件 gofumpt + api-contract-check/Swagger 旧路径）仍未消除，修复在 PR #324（20 项 CI 全绿、`MERGEABLE`、BLOCKED 仅因禁自批）。main run `50040502265`/`50040502419` 截至本轮仍 failure。审批顺序：先 #324 → 其余 rebase 重跑。本轮无人审批授权，未合并。详见 `docs/audit/product-audit.md` §31。

### QA-0358 二次复现（V6.2 r128，2026-12-19，基准 `origin/main=8f6f90c11`）
- **新证据**：在 `itsm-accept-*` 栈做场景三验收时，`POST /api/v1/cmdb/cis` 用重复 `serialNumber` 创建工业设备 CI，返回 **HTTP 500 / code=5001「创建配置项失败」**，后端日志逐字为 `pq: duplicate key value violates unique constraint "configurationitem_tenant_id_serial_number" (23505)`。改唯一序列号后 200。
- **结论**：QA-0358（唯一约束冲突应返回 409 而非 500）在 CMDB 配置项创建路径二次复现，**已由 r120 worktree（`fix/v5-r120-unique-constraint-409`，PR 在途）认领**，非本轮新缺陷。请合并时确认其覆盖面包含 `configuration_items` 的 `tenant_id+serial_number` 唯一约束，而不仅是工单路径。
- **溯源**：证据见 `output/acceptance-v62/` 与 `docs/audit/product-audit.md` §33.3。

## QA-0349 — main required check 双红（Swagger 契约漂移 + gofumpt 格式）阻塞全部在途 PR（P0，交付阻塞）

- **影响范围**：`origin/main@8f6f90c11`（及前一次 `aa2ba732f8`）。两条 required check 持续失败：`backend-ci / Lint`（run `50040502265`）与 `api-contract-check / Swagger Docs Freshness`（run `50040502419`）。`Lint` 是 main 分支保护必需检查 → **所有在途 PR 无法合入**（开工时 #320/#322 均 CONFLICTING）。这是当前商业交付最大阻塞项，但非业务功能缺陷（生成物/格式同步缺口）。
- **复现步骤**：① `gh api repos/heidsoft/itsm/actions/runs/50040502265/jobs` → `Lint` failure，日志 `Run 'gofumpt -w .' to fix formatting`，diff 命中两文件；② `gh api .../runs/50040502419/jobs` → `Swagger Docs Freshness` failure，`itsm-backend/docs is stale`，重生成 diff 显示旧→新路径；③ 本地隔离树 `gofumpt -l` 两文件精确列出；④ 本地 `swag init` 重生成后 `git diff` 逐字显示 `/api/v1/analytics/export` → `/api/v1/tickets/analytics/export`。
- **根因（两份守卫都按设计工作，缺口在合入前未同步）**：① `f03819414`（fix reports）把导出端点注解/路由改为 `/api/v1/tickets/analytics/export`（源码三处权威一致：`handlers/analytics/handler.go:38` / `router/ticket_routes.go:304` / `export_format_contract_test.go`），但 `docs/{swagger.json,swagger.yaml,docs.go}` 停在旧路径 → Freshness job 重生成后 diff 检出漂移；② `6d6eb37e6` 与 `b92a46279` 合入的两个文件未过 gofumpt（import 分组错误 / 方法间缺空行）→ Lint 检出。
- **涉及代码**：`itsm-backend/docs/{docs.go,swagger.json,swagger.yaml}`（纯路径同步）、`handlers/ai/conversation_tenant_guard_test.go` 与 `internal/services/report_export_service.go`（纯格式）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端 / 业务逻辑变更。
- **修复**：按 CI 同源命令重生成 swagger 三件套（go.mod pin 版本 `swag init`）+ gofumpt v0.7.0 格式化两文件。
- **验收证据**：红前置两处精确红（与 CI 逐字一致）、绿后置 `gofumpt -l` 全后端 0 文件、`git diff --check` 干净、diff 对称性审查通过（每个变化行 +N/−N 对称，仅一处路径变更）；build/vet 与 PR CI 见 `docs/audit/product-audit.md` §23.4。真实 PG / Playwright NOT_RUN（纯生成物与格式变更、零行为变化、分支未部署）。
- **未闭合**：PR #324 head CI 已全绿（2026-12-18 核实 28 pass / 2 skip，`Lint` 与 `Swagger Docs Freshness` 均转绿，run `50082962569` / `50082962649`），但仍需人工审批合并；合并后须在**最新 main 上**确认两条 job 转绿（PR head 绿 ≠ main 绿，参考 r100 教训）。当前 BLOCKED 仅因 GitHub 禁自批（required approving review=1），非检查红。根因是流程——建议下一轮评估在 PR 合并门禁前置「改 handler 注解必须带 swagger 生成物」检查（需确认与现有 Freshness job 不重复）。

## QA-0350 — 工单评论/附件读面跨租户作者身份泄漏（P1，读面越权 / P0-04）

- **严重程度**：P1（P0-04 租户数据边界；需求「API 成功但业务/数据不正确」——HTTP 200 却把他租身份显示给本租用户）。
- **影响范围**：`itsm-backend/handlers/ticket_comment/service.go` 的 `CreateTicketComment`/`ListTicketComments`/`UpdateTicketComment` 与 `itsm-backend/handlers/ticket_attachment/service.go` 的 `UploadAttachment`/`ListAttachments`/`GetAttachment`。这些路径用 `s.client.User.Get(ctx, id)` 或 `WithUser()`/`WithUploader()` 按主键反查用户，**无租户谓词**。`user_id`/`uploaded_by` 是指向 `User` 主键的真实 FK edge，FK 只保证用户存在、不保证与评论/附件同租；历史跨租写入、重装主键复用或身份上下文错配可留下指向他租用户的引用，导致租户 A 的评论/附件列表把租户 B 真实姓名、邮箱、登录名、租户号回显给他租用户。`dto.UserInfo` 明确含 `Name`/`Email`/`Username`/`TenantID`，泄漏面真实。
- **复现步骤**：① 建租户 A/B，A 下建工单；② 以裸 FK 落一条「tenant_id=A、user_id=租户 B 用户」的评论（及同型附件）；③ 以租户 A 用户 `GET /api/v1/tickets/:id/comments`（及 `/attachments`）；④ 修复前返回 200 且响应含租户 B 的 `Stranger B` / `comment-b@example.com` / `tenantId:2`（判别用例实测）；⑤ 同租作者身份仍正常显示。
- **根因**：与 QA-0346（评分统计姓名富化）同族的**读面富化越权**——主查询带 `TenantID` 谓词正确，但展示用的用户富化另走主键反查、漏带租户谓词；两个权威源不一致，主查询安全掩盖了富化泄漏。
- **涉及代码**：仅这两个 `service.go` 的 6 处用户反查（eager-load 加 `TenantID` 谓词、兜底 `Get` 改限定租户的 `Query().Where(ID, TenantID).Only`）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；`UserInfo` DTO 字段不变。
- **修复**：所有展示用户反查一律带请求租户谓词；查不到（跨租/已删除）留空（`user`/`uploader` 为 `omitempty`）并告警，数值字段（`userId`/`uploadedBy` 裸 ID）口径不变，评论/附件正文与落库不受影响。避免「一律清空」式假修——同租作者身份经正控制用例保留。
- **回归用例**：并入既有 `cross_tenant_http_test.go`（不新建文件，不触发 C.6.4 产物面棘轮）各 1 例：`TestCommentListNoCrossTenantAuthorIdentity` / `TestAttachmentListNoCrossTenantUploaderIdentity`，各含跨租负向三断言 + 同租正向对照。
- **验收证据**：修复前（服务文件还原到 HEAD）两例精确红，实测响应泄漏 `Stranger B` / `comment-b@example.com` / `att-b@example.com`；修复后整包 `go test -count=1` EXIT=0（comment 0.230s / attachment 0.445s）；单路反向注入（仅摘掉 comment list `WithUser` 租户谓词，MATCH_COUNT=1）使 comment 例精确红、attachment 例仍绿（判别力独立）；`cp` + `cmp` 逐字恢复两个 service.go `BYTE_IDENTICAL`、裸 `User.Get`/`WithUser()`/`WithUploader()` 哨兵 0。详见 `test-coverage-matrix.md` 与 `release-gates.md` r109 记录。

## QA-0351 — 知识文章作者名富化未限定租户，读面跨租身份泄漏（P1，读面跨租身份泄漏）

- **严重程度**：P1（P0-04 租户数据边界 + 「API 200 但返回他租身份」；不破坏数据正确性，但把另一租户的自然人姓名暴露给本租用户）。
- **影响范围**：`itsm-backend/handlers/knowledge/repository_impl.go` 的 `userDisplayNames`，共 6 处调用点，覆盖知识域三处读面：`Get`（详情）、`List`（列表）、`ListVersions` / `GetVersion`（版本历史）。对应接口 `GET /api/v1/knowledge/articles/:id`、`GET /api/v1/knowledge/articles`、`GET /api/v1/knowledge/articles/:id/versions`。
- **复现步骤**：① 建租户 A 与租户 B，B 下有用户 `victim`（姓名如「他租机密姓名」）；② 在 A 下造一篇知识文章，`author_id` 指�� B 的 `victim`（历史脏数据：跨租导入 / 数据修复遗留；`author_id` 是无 FK edge 的裸整数字段，只保证用户存在、不保证与文章同租）；③ 以 A 的身份 `GET /api/v1/knowledge/articles/:id`；④ 修复前响应的 `authorName` 回显「他租机密姓名」；⑤ 列表与版本历史读面同样回显。
- **根因**：`userDisplayNames` 原实现是 `r.client.User.Query().Where(user.IDIn(ids...)).All(ctx)`——**只有 ID 谓词，没有租户谓词**。与 `handlers/ticket_comment`（`WithUser()` 未加租户谓词、兜底反查用裸 `User.Get`）、`handlers/ticket_attachment` 完全同构（该族已由 PR #327 / QA-0350 修复，**知识域未被覆盖**）。
- **写入路径核查（已确认无缺口）**：`dto.CreateKnowledgeArticleRequest` **不含** `authorId`，handler 由认证上下文注入 `AuthorID: userID`；`UpdateKnowledgeArticleRequest` 同样不含 `authorId`；版本表 `author_id` 取自文章的 `AuthorID`。因此**客户端无法直接写入他租作者**，残留风险仅来自历史脏数据。
- **修复**：`userDisplayNames` 增加 `tenantID` 参数并加 `user.TenantIDEQ(tenantID)`；他租作者一律视为查不到（展示名退化为空串由前端兜底），**不回退到无租户谓词的主键查询**；`tenantID<=0`（缺租户上下文）时直接返回空映射，不猜归属。5 处调用点按所在函数的租户参数传入（`Create` 用 `a.TenantID`，其余用函数参数 `tenantID`）。
- **涉及代码**：`itsm-backend/handlers/knowledge/repository_impl.go`（`userDisplayNames` 加租户谓词 + 5 处调用点传租户）、`itsm-backend/handlers/knowledge/author_tenant_scope_test.go`（新增）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **回归用例（6 例，四类断言齐备）**：
  1. **跨租负向**：`TestAuthorDisplayName_ExcludesForeignTenantAuthor`——脏数据下 `authorName` 必须为空，不得含他租用户名；
  2. **同租正向**：`TestAuthorDisplayName_KeepsSameTenantAuthor`——同租作者名必须回填为「本租作者」（防「一律清空」的假修复）；
  3. **列表读面负向 + 正控制**：`TestAuthorDisplayName_ListExcludesForeignTenantAuthor`——批量富化不得让一个他租作者污染整页，且本租作者仍须出现；
  4. **无副作用断言**：`TestAuthorDisplayName_ReadHasNoSideEffect`——读文章前后文章数与用户数不变（纯读）；
  5. **历史脏数据不被静默改写**：`TestForeignTenantAuthorRowIsNotMutated`——读面不得改写存量 `author_id`，他租用户记录本身必须完好（不做无审计的破坏性「清理」）；
  6. **版本历史读面负向**：`TestAuthorDisplayName_VersionListExcludesForeignTenantAuthor`——版本表无 `tenant_id`（租户经 `article_id` 间接确定），该路径同样必须收窄。
- **验收证据**：修复后 6/6 绿；**反向中和**（移除 `user.TenantIDEQ(tenantID)` 谓词并保持可编译）后 3 例负例精确红（「他租作者姓名不得回显」「列表读面不得回显」「版本列表不得回显」）、3 例正控制仍绿，判别力独立；`cp` + `cmp` 逐字恢复（`BYTE_IDENTICAL`）、哨兵计数 0；`go test ./handlers/knowledge/ -count=1` 整包绿；`go test ./internal/layering/` 棘轮绿（新增测试在 handlers 域下，不计入 `shared_services_go_files` 棘轮）；`go vet` 零输出；整目录 `gofumpt -l .` 对本次两个文件零漂移。

## QA-0360 — DB 断开时登录返回「用户名或密码错误」（P2，V5.2 r121 已修）

- **复核基准**：`origin/main@8f6f90c11`（2026-12-19）。本条为 r121 对本缺陷的复核与修复记录；r117 文档分支（PR #326）已有 QA-0360 登记，合并时保留双方。
- **影响范围**：`POST /api/v1/auth/login`。`handlers/common/service.go` 的 `Login` 把三类 DB 查询错误（tenantCode 解析 `First`、用户名全库 `All`、指定租户 `Only`）**一律**折叠成 `invalid credentials` → handler 返回 401「用户名或密码错误」。
- **复现步骤**：① 建好租户+用户；② `client.Close()` 关闭底层 DB（模拟连接断开，查询返回驱动错误 `sql: database is closed`，非 `ent.NotFoundError`）；③ 调登录 → 当前返回 401「用户名或密码错误」，而非 503。
- **根因**：把「基础设施故障」与「凭证缺失」合并成同一错误分支。真实数据库宕机被伪装成撞库/输错密码，运维无法从响应区分，掩盖根因；前端也不会进入「服务不可用」处理路径。
- **涉及代码**：`itsm-backend/handlers/common/service.go`（哨兵 `ErrAuthInfrastructure` + 三处 `ent.IsNotFound` 区分）、`itsm-backend/handlers/common/handler.go`（503 分支 + 安全文案）、`itsm-backend/handlers/common/login_infra_error_test.go`（新增）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：保留 {NotFound/密码错/账户锁定}→401 防枚举不变；{连接断开/驱动错误}→包装 `ErrAuthInfrastructure` → handler 返回 503（业务码 5003）+ 安全文案「认证服务暂时不可用，请稍后重试」，原始错误只进服务端日志（不触发 error-leak 棘轮）。
- **验收证据**：红前置两路径精确红（401 而非 503）、负控制（用户不存在仍 401）PASS；绿后置 6 例全 PASS；两路反向验证（handler 503 分支 / service tenantCode 区分）各自精确红，判别力独立，`cp`+`cmp` 逐字恢复；`go test ./handlers/common/ ./tests/contract/ ./internal/layering/` 全绿；vet / gofumpt v0.7.0 / diff --check 净。详见 `docs/audit/product-audit.md` §34。

## QA-0367 — 变更实施后审查未记录审查人，二次写入失败半提交（P1，审计证据链断裂 / API 假成功）

- **严重程度**：P1（需求 8「审批与审计一致性」、Gate 2 领域逻辑；变更 PIR 是实施后结论的签字凭据，缺审查人等于结论不可追溯）。
- **影响范围**：`POST /api/v1/changes/:id/pir`（`change:write`，`router/change_routes.go:54`）→ `handlers/change/service.go::CreatePIR` → `handlers/change/pir_service.go::CreatePIR`。所有经 HTTP 创建的 PIR。
- **复现步骤**：① 以 `change:write` 用户对已完成变更提交 PIR，请求带审查人身份与可选字段（successSummary 等）；② 修复前响应 `reviewerId=0`，库中 `change_pir.reviewer_id=0`，尽管 handler 已把登录用户 ID 传入 service 且日志打印了它；③ 注入可选字段 UPDATE 失败：首次 CREATE 已提交必填行，错误被 `Warnw` 吞掉，随后在 `pir.ID` 处空指针 panic（gin.Recovery → 500），库内留下无可选字段的半提交行。
- **根因**：`CreatePIR` 的 CREATE 链没有 `SetReviewerID(reviewerID)`；可选字段在第二次独立 `pir.Update().Save()` 中写入，失败只告警不返回，且失败时 `Save` 返回 nil 实体仍被解引用。
- **涉及代码**：仅 `itsm-backend/handlers/change/pir_service.go`（审查人写入 + 单次 CREATE）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；未新增文件，C.6.4 计数不变。
- **修复**：把 `SetReviewerID(reviewerID)` 与全部可选字段（`success_summary`/`issues_encountered`/`lessons_learned`/`improvement_recommendations`/`actual_start_time`/`actual_end_time`/`rollback_reason`）合并进唯一 CREATE；删除第二次 UPDATE 及其吞错分支，任一写入失败即返回领域错误、不返回半提交结果。
- **回归用例**：并入既有 `handlers/change/pir_service_test.go` 两例——`TestCreatePIR_PersistsReviewerIdentity`（响应与数据库双重断言审查人）与 `TestCreatePIR_OptionalFieldsSurviveFailedSecondWrite`（ent hook 注入 UPDATE 失败，断言不 panic、不误报成功、全部可选字段落库）。
- **验收证据**：修复前精确红（`expected 7, actual 0` 两处；第二例 nil-pointer panic）；反向注入移除 `SetReviewerID`（`MATCH_COUNT=1`）与恢复二次写入吞错（各 `MATCH_COUNT=1`）分别再红，`cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL`；修复后 4/4 PIR 用例绿。详见 `test-coverage-matrix.md` r126 节与 `release-gates.md` r126 记录。

## QA-0370 — 工单通知列表收件人富化跨租身份泄漏（P1，P0-04）

- **影响范围**：`GET /api/v1/tickets/:id/notifications` 全量读者（含管理角色）。读面跨租身份泄漏同族第七例（QA-0346/0350/0351/0352/0368/0369 之后）。
- **复现步骤**：租户 A 的通知行 `user_id` 指向租户 B 用户（历史脏引用；FK 只保证存在、不保证同租）→ 以租户 A 管理角色请求该工单通知列表 → API 200，`user` 字段回显他租 `Username/Name/Email/Role/Department/TenantID`。
- **根因**：`internal/services/ticket_notification_service.go::ListTicketNotifications` 主查询 `TicketID + TenantID + 行级可见性` 正确，但收件人富化用无谓词 `WithUser()` 与兜底 `User.Get(ctx, userID)`；`ticket_notification.user_id` 是 edge 上的裸整数字段，FK 不约束租户。`dto.ToTicketNotificationResponse` 把 `UserInfo` 整包下发，故泄漏姓名/邮箱/租户号。
- **涉及代码**：`itsm-backend/internal/services/ticket_notification_service.go`（两处富化）；测试并入 `internal/services/ticket_notification_tx_test.go`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：`WithUser(func(q *ent.UserQuery){ q.Where(user.TenantID(tenantID)) })`；兜底改 `User.Query().Where(user.ID(id), user.TenantID(tenantID)).Only(ctx)`，查不到留空 + Warn，绝不回退裸主键查询。行级可见性与响应字段集合不变。
- **回归用例**：`TestListTicketNotifications_NoCrossTenantRecipientLeak`（他租姓名/邮箱/租户号三重断言 + 同租正控制）。
- **验收证据**：V6.5 r130 修复前精确红（`"&{ID:3 Username:LEAK-Stranger-B ... TenantID:2}" should not contain "LEAK-Stranger-B"`，API 200）；两路反向注入（只摘 `WithUser` 谓词 / 只把兜底退回裸 `Get`，各 `MATCH_COUNT=1` 可编译）各自精确红、判别力独立；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL（SHA256 `cc106fa32dcd3c4b09ce3836794bafc1fb5cbffdc2d4457ae2b5fdc141eda83e`），生产代码裸 `User.Get(ctx, notification.UserID)` / 无谓词 `WithUser()` 哨兵 0。详见 `output/v65-r130-commercial-quality-report.md`。


## QA-0352 — 工单视图 creator 富化回显他租身份（P1，读面跨租身份泄漏）

- **影响范围**：`itsm-backend/handlers/ticket_view/service.go` 的 `ListTicketViews` / `GetTicketView` / `CreateTicketView` / `UpdateTicketView`。前两者用 `WithCreator()` 无参 eager-load，四者用裸 `s.client.User.Get(ctx, id)` 按 User 主键反查展示用 creator，`dto.UserResponse` 明确含 `Username`/`Email`/`Name`/`Role`。`ticket_view.created_by` 是指向 User 主键的裸 FK（`edge.To("creator")...Field("created_by")`，无租户约束），只保证用户存在、不保证与视图同租。
- **复现步骤**：① 建租户 A/B，A 下建用户 owner（A）、reader（A）、stranger（B）；② 以裸 FK 落一条「tenant_id=A、created_by=stranger(B)、is_shared=true」的视图（模拟历史跨租写入 / 主键复用 / 身份上下文错配）；③ 以 reader(A) 读 `GET /api/v1/tickets/views` 与 `GET /api/v1/tickets/views/:id`；④ 修复前两处响应均含租户 B 的 `Stranger B` / `view-b@example.com` / `view-b-stranger`（判别用例实测逐字复现）。
- **根因**：与 QA-0350（评论/附件作者富化）/ QA-0346（评分姓名富化）/ QA-0351（知识作者富化）同族的**读面富化越权**——主查询带 `ticketview.TenantID` 谓词正确，但展示用的 creator 富化另走主键反查、漏带租户谓词；两个权威源不一致，主查询安全掩盖了富化泄漏。共享视图对同租他人可见，正好把脏 creator 引用的身份暴露给同租读者。
- **涉及代码**：仅 `handlers/ticket_view/service.go`（两处 `WithCreator` 加租户谓词、四处裸 `Get` 收敛到 `scopedCreator`）+ 既有 `cross_tenant_http_test.go` 追加用例。零 schema / 迁移 / 路由 / 权限码 / API 契约（响应字段集合与 `createdBy` 裸 ID 口径不变）/ 前端。
- **修复**：新增 `scopedCreator(ctx, creatorID, tenantID)` 单一判据——`User.Query().Where(ID, TenantID).Only`，查不到（跨租/已删除）返回 nil 并告警，由 DTO 的 `omitempty` 省略 creator；eager-load 两处同步 `WithCreator(func(q){ q.Where(user.TenantID(tenantID)) })`。避免「一律清空」式假修（同租 creator 正控制保留）。
- **验收证据**：红前置两子用例精确红（响应逐字泄漏 `Stranger B` / `view-b@example.com` / `view-b-stranger`）、同租正控制绿；修复后整包 `go test -count=1` EXIT=0；两路反向验证——① 摘除两处 `WithCreator` 租户谓词、② 中和 `scopedCreator` 回裸 `Get`——各自精确红且判别力独立，`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL，裸 `Get`/无参 `WithCreator` 哨兵 0。详见 `docs/audit/product-audit.md` §25。


## QA-0366 — 关单不进入工单活动历史（P2，场景 A 关闭→审计证据链断裂）

- **影响范围**：`GET /api/v1/tickets/{id}/history`（Swagger 自述「状态流转与操作留痕（创建、指派、状态变更、评论等）」）。`itsm-backend/internal/services/ticket_service.go::GetTicketActivity` 合成 created/commented/assigned/first_response/resolved 五类活动，唯独不消费工单已落库的 `ClosedAt`，不生成 `closed` 活动。工单详情 `closedAt` 已正确持久化，但客户按历史 Tab 核对「谁在何时关闭工单」时看不到该动作，属任务书问题 8「工单与审计之间缺少一致性」、场景 A「用户确认 → 关闭 → 验证审计」证据缺口。不影响状态机与权限，故定 P2。
- **复现步骤**：① 建工单并经 `new → open → resolved`；② `CloseTicket` 关闭，确认响应与库内 `closed_at` 非空；③ `GET /api/v1/tickets/:id/history` → 活动数组含 `resolved` 但无 `closed`；④ 关闭前后对比历史，最后一条仍是 `resolved`。修复前判别用例在同一路径上精确命中此差异（HTTP 层未单独起服务，服务层证据见下）。
- **根因**：活动历史由「按时间戳合成」实现，`addActivity` 链条在 `resolved` 处截断；`CloseTicket`/生命周期 `SetClosedAt` 写的是工单行 `closed_at`，与该合成逻辑无关联，形成「数据库权威态有、操作留痕视图无」的分叉。与 r44/r45 的「重开时间戳/权威态漏回写」是同族：同一业务事实在不同视图间不对称。
- **涉及代码**：仅 `itsm-backend/internal/services/ticket_service.go`（`GetTicketActivity` 增加 3 行）。零 schema / 迁移 / 路由 / 权限码 / API 契约（返回字段集合不变，新增一条既有 action 词表值）/ 前端变更。
- **修复**：在 `resolved` 合成之后紧接 `if tkt.ClosedAt != nil { addActivity("closed", "工单已关闭", *tkt.ClosedAt, ...) }`，使关闭时间直接取自已持久化的权威时间戳，与 `resolved` 同构；倒序逻辑不变，未关闭工单不会产生该活动。
- **回归用例**：并入既有 `itsm-backend/internal/services/ticket_service_ext_test.go::TestTicketService_GetTicketActivity_ClosedEntry`（2 子例，真实 ent + SQLite 内存库 + 既有 ticketFixture，C.6.4 产物面仍 388）：① 关闭后历史含 `closed`、details 为「工单已关闭」、`createdAt` 与 `ClosedAt` 同一时刻；② 未关闭工单不含 `closed`（防无条件伪造）。
- **验收证据**：修复前精确红（正例 `Should be true` / 关单后历史无 closed，负例绿）；反向注入把新条件改为 `if false && tkt.ClosedAt != nil`（`MATCH_COUNT=1`，可编译）再精确红、负例仍绿；`cp` + `cmp` 逐字恢复 `BYTE_IDENTICAL`（SHA256 `9b5686c6efdea51d9658d136e3703e3d24b5e73a6cdd6da75b0e7a1dfe776589`），哨兵 0。隔离树 `origin/main@8f6f90c11`，PR 与包级/静态门禁结果见 `test-coverage-matrix.md` r124 节。真实浏览器 E2E / 真实 PG / 场景 A–G 本轮 **NOT_RUN**，不标记通过。


## QA-0368 — 发布详情创建人/负责人姓名富化跨租身份泄漏（P1，读面富化越权 / P0-04 租户隔离）
- **影响范围**：`itsm-backend/internal/services/release_service.go` 的 `GetReleaseByID`（两处）与 `CreateRelease`（创建人一处）。`createdByName`/`ownerName` 走裸 `s.client.User.Get(ctx, id)` 按主键反查，而 `release.created_by`/`owner_id` 是指向 User 主键的裸整数字段（schema 无租户约束）。历史跨租写入、主键复用或身份上下文错配可留下「发布单属 A 租、引用用户属 B 租」的脏数据，同租读者读取发布详情即看到他租用户姓名（API 200，写入路径 `validateReferences` 的租户校验不覆盖历史脏数据与 `created_by` 创建人）。与 QA-0346/0350/0351/0352 同族读面富化越权。
- **复现步骤**：① 建租户 A/B，B 下建用户 stranger（姓名 `LEAK-Stranger-B`）；② 以裸 FK 落一条 `tenant_id=A`、`created_by=stranger.ID`、`owner_id=stranger.ID` 的发布单（模拟历史跨租脏引用）；③ 以 A 租户读 `GET /api/v1/releases/:id`（经 `handlers/release/handler.go:138` → `GetReleaseByID`）；④ 修复前响应 `createdByName="LEAK-Stranger-B"`（判别用例实测逐字命中），同租正控制显示正常姓名。
- **根因**：主查询带 `release.TenantIDEQ` 谓词正确，但展示用姓名富化另走仅主键的 `User.Get`，两个权威源不一致；主查询安全掩盖了富化泄漏。
- **涉及代码**：仅 `itsm-backend/internal/services/release_service.go`（新增 `scopedReleaseUser` 并收敛三处富化）+ 既有 `release_reference_tenant_test.go` 追加用例。零 schema / 迁移 / 路由 / 权限码 / API 契约（响应字段集合与裸 ID 口径不变）/ 前端变更。
- **修复**：`scopedReleaseUser(ctx, userID, tenantID)` 单一判据——`User.Query().Where(ID, TenantID).Only`，查不到（跨租/已删除）返回 nil 并告警，由 DTO 留空；三处富化统一收敛，避免「一律清空」式假修（同租正控制保留）。
- **回归用例**：并入既有 `release_reference_tenant_test.go` 的 `TestGetReleaseByID_NoCrossTenantNameLeak`——他租 `createdBy`/`ownerName` 双断言留空 + 同租用户姓名正常富化正控制。并入既有文件以不触发 C.6.4 产物面棘轮（388 不变）。
- **验收证据**：修复前精确红（`Should be empty, but was LEAK-Stranger-B`）；反向注入移除 `scopedReleaseUser` 的 `TenantIDEQ` 谓词（`MATCH_COUNT=1`，可编译）再精确红；`cp` + `cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0。详见 `test-coverage-matrix.md` r127 节与 `output/v53-r127-commercial-quality-report.md`。

## QA-0363 — backend-ci Lint 为 `cd itsm-backend` 子树检查，`itsm-agent/`、`scripts/` 下 Go 文件是门禁盲区（P1，门禁完整性）

- **影响范围**：`.github/workflows/backend-ci.yml` 的 Lint job。检查实为 `cd itsm-backend && test -z "$(gofumpt -l .)"`，只覆盖后端子树；`itsm-agent/`、`scripts/` 等目录下的 `.go` 文件**永远不被 Lint 检查**。此外 push 触发的 `paths:` 过滤仅含 `itsm-backend/**`、`Makefile`、workflow 自身——不含后端的提交不触发任何 Lint。已致 **3 个漂移文件潜伏 main**（本地全仓 `gofumpt -l .` 实测；CI Lint 却 SUCCESS），且历史提交 `1bf3d244d` 实录 Lint=failure 仍被合入（当时未硬卡）。
- **复现步骤**：① 本地 `gofumpt -l .`（仓库根）→ 报 3 个 `itsm-agent/`/`scripts/` 下文件；② `cd itsm-backend && gofumpt -l .` → 0 文件（与 CI 判定一致）；③ 读 CI job 日志 `##[group]Run cd itsm-backend` 确认工作目录。
- **根因**：两层——**直接原因**是 5 文件 gofumpt v0.7.0 格式漂移（其中 2 个在后端子树，#324 已修）；**机制原因**是 Lint 步骤的子树作用域 + paths 过滤 + 历史合并未硬卡，使盲区文件的漂移对门禁不可见。CI 通过 ≠ 全仓通过。
- **涉及代码**：`.github/workflows/backend-ci.yml`（Lint step 与 `paths:`）、新增 `scripts/static-gates/check-repo-go-quality.sh`、`scripts/__tests__/repo-go-quality.test.js`、`Makefile`（`repo-go-gate` / `repo-go-gate-quick` 目标）、`docs/testing/static-analysis-gates.md`（5.15 节）；盲区漂移文件 5 个（`itsm-agent/` 2、`scripts/` 1、`itsm-backend/` 2）。零 schema / 迁移 / 路由 / 权限码 / API / 前端变更。
- **修复（V5.2 r119，2026-12-18）**：① 新增仓库级 Go 质量门禁 `check-repo-go-quality.sh`——自动发现全部 Go Module（`find go.mod` 排除 `.git`/`node_modules`/`.worktrees`，**零模块发现直接 exit 1 拒绝空过**）+ 模块外散落 `.go` 文件，逐模块执行 gofumpt 格式检查（工具解析失败 fail-closed）+ `go vet` + `go build`，`--with-ent` / `--with-swagger` 模式追加 Ent 生成一致性与 Swagger 再生成 diff 校验（Swagger 走临时目录不脏树）；第三方依赖仅按 `vendor/modules.txt` 排除，ent 生成包保持在范围内。② backend-ci Lint 步改为 `bash scripts/static-gates/check-repo-go-quality.sh --format-only`，**不再回退 `cd itsm-backend` 子树**；push `paths:` 补含 `itsm-agent/**`、`scripts/**`。③ 5 个漂移文件全部格式化修复（`itsm-agent/internal/human/reviewer_test.go`、`itsm-agent/internal/pr/creator.go`、`itsm-backend/handlers/ai/conversation_tenant_guard_test.go`、`itsm-backend/internal/services/report_export_service.go`、`scripts/verify-acl-coverage.go`）。**未**通过扩大排除范围、降低 gofumpt 版本（钉 v0.7.0 与 CI 一致）或修改测试基线掩盖缺陷。
- **验收证据（r119 实测）**：① 红前置——修复前 `check-repo-go-quality.sh --format-only` exit 1 并点名全部 5 文件，对照 `cd itsm-backend` 子树检查 exit 0（复现盲区）；② 修复后全仓格式 PASS；③ 全量 `--with-ent` 之外的 format+vet+build 双模块 PASS（12m57s，`GOFLAGS=-p=1 GOMAXPROCS=2`；entgen 因本机内存 2845MB<6000MB 被资源护栏 fail-closed 拦截，属 [阻断]本机资源，CI 历史 SUCCESS 作证据）；④ 守卫测试 9/9（`scripts/__tests__/repo-go-quality.test.js`）：零模块拒绝空过 / GOFUMPT_BIN 指向不存在路径 fail-closed / 干净双模块过 / **第二模块（非后端）格式错→红且点名 `mod-b/pkg/util.go`** / 模块外散落文件格式错→红 / 编译错退出码传播 `FAIL: build` / backend-ci 接线契约（必须 `--format-only`、不得回退子树、必须有守卫自测步）/ push paths 必含 `itsm-agent/**`+`scripts/**` / 脚本文本契约（errexit+pipefail、检查行无 `|| true`）；⑤ 全套件 `node --test scripts/__tests__/*.test.js` 161/161；⑥ `check-shell-var-boundary.sh` 全仓 0 命中；⑦ `make docs-gate` 8/8。
- **登记**：V5.1 r118（2026-12-18）发现并登记，详见 `docs/quality/daily-report-2026-12-18.md` §7；V5.2 r119（2026-12-18）修复闭环。


- **影响范围**：`POST /api/v1/incidents/:id/convert-to-problem` → `itsm-backend/internal/services/root_cause_analysis_service.go` 的 `CreateProblemFromIncident`。影响所有以事件转问题方式建单的问题单：编号空白、按编号检索命中不到、流程不启动、重复转单产生多张单据。
- **复现步骤**：① 建租户与用户，建一条 `in_progress` 事件；② `POST /api/v1/incidents/:id/convert-to-problem`（`incident:write`）；③ 查 `problems` 表：`problem_number` 为空字符串；④ 查 `operational_commands`：该租户下无 `workflow.start` / `aggregate_type=problem` 的命令；⑤ 重发同一请求：新建第二张问题单，两张都挂同一事件，命令数翻倍。对照组：`POST /api/v1/problems` 建的问题单编号为 `PRB-YYYYMMDD-XXXX`，且同事务写入一条 `workflow.start` 命令。
- **根因**：转换链路与问题域创建链路分叉。`handlers/problem/repository_impl.go` 的 `Create` 在同一事务内完成「写编号 + 投起流命令 + 幂等键」三件事；而 `internal/services` 层的 `CreateProblemFromIncident`（位于共享层，无法直接调用 `handlers/problem` 的包内私有方法）只做「插行 + 写 `problem_linked` 活动」，既不发号也不投命令，且没有任何幂等身份——重试即多单。
- **涉及代码**：仅 `itsm-backend/internal/services/root_cause_analysis_service.go`（+63 行：新增 `findConvertedProblem` 幂等回查、事务内补发号、`commandbus.EnqueueTxIdempotent` 投起流命令）。回归用例并入既有 `itsm-backend/internal/services/root_cause_analysis_sla_binding_test.go`（C.6.4 棘轮按 `ls internal/services/*.go` 计数，新建测试文件会被当成新增生产文件；仓库先例 r44/r45/r57）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：① 事务内按问题域同格式补写编号 `PRB-YYYYMMDD-XXXX`（与主体行同生共死，编号写失败即回滚）；② 用 `commandbus.EnqueueTxIdempotent` 投 `workflow.start`，幂等键 `problem:<id>:workflow:start` 与问题域同口径；③ 转换前按「问题行属本租户 + 未软删 + 关联边同租户」三条件回查既有转换结果，命中即返回既有问题单（租户谓词双条件：只判问题行不判关联边的话，异租户事件 ID 被写进边时会把本租户问题误认成「已转换」，让转换入口静默返回别人的问题）。
- **验收证据**：`go test ./internal/services/ -run TestCreateProblemFromIncident -count=1` 全绿（新增 4 例 + 既有 5 例 SLA 回归 + 1 审计例 = 10/10）。**判别能力验证（两路故障注入，不得提交注入代码）**：① 去掉发号 → `TestCreateProblemFromIncident_AssignsProblemNumber` 精确红；② 篡改起流命令幂等键 → `TestCreateProblemFromIncident_EnqueuesWorkflowStartCommand` 精确红；③ `cp` + `cmp` 逐字恢复（一致），`grep -c "NEUTRALIZED\|INJECT\|WRONG"` 计数 0，恢复后 10/10 绿。
- **关联审计项**：codex 六份审计报告 Task4 · P1-05（审计基线 `f8442819c4b3`）。完整去重与重新定性台账见 `docs/audit/v5.5-codex-audit-traceability.md`。



- **影响范围**：`GET /api/v1/dashboard/overview`（`dashboard:read`）；租户 A 看板「团队负载」展示他租处理人真实姓名/用户名。与 QA-0346/0350/0351/0352/0368 同族，本轮为看板域新点位。
- **复现步骤**：① 构造租户 A/B；② 在租户 A 建两张工单，一张 `assignee_id` 指向 B 租用户（历史跨租脏引用，主键无租户约束），一张指向 A 租用户；③ 调 `getTeamWorkload(ctx, tenantA.ID)`（HTTP 入口 `/api/v1/dashboard/overview`）；④ 结果中「团队负载」行 `Assignee` 出现 B 租用户姓名 `LEAK-Stranger-B`，API 200。
- **根因**：`dashboard_service.go::getTeamWorkload` 主查询按 `ticket.TenantIDEQ(tenantID)` 限定正确，但姓名富化用裸 `User.Get(ctx, assigneeID)`；`ticket.assignee_id` 是对 User 主键的裸整数 FK edge，只保证存在不保证同租，历史脏数据/跨租重装主键复用让本租看板回显他租身份。
- **涉及代码**：`itsm-backend/internal/services/dashboard_service.go`（+ 并入既有 `dashboard_overview_failclosed_test.go`，不新建文件）。
- **修复**：富化改 `User.Query().Where(user.ID(assigneeID), user.TenantID(tenantID)).Only(ctx)`；查不到仅保留 `用户<ID>` 占位并 Warn 告警，绝不回退裸主键查询；本租正控制姓名照常展示。零 schema/迁移/路由/权限码/API 契约/前端变更，响应字段集合不变。
- **回归用例**：`TestDashboardTeamWorkload_NoCrossTenantAssigneeName`（他租姓名/用户名双断言 + 本租正控制）。
- **验收证据**：修复前精确红（`"LEAK-Stranger-B" should not contain "LEAK-Stranger-B"`）；反向注入移除 `user.TenantID(tenantID)`（`MATCH_COUNT=1`，可编译）再精确红；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL（SHA256 `0ead4502…`）、哨兵 0。详见 `output/v64-r129-commercial-quality-report.md`。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补看板读面单点。



- **严重程度**：P1（P0-04 租户数据边界 / 需求 3 权限与数据一致；不篡改数值，只外泄身份标签）。
- **影响范围**：`GET /api/v1/tickets/:id/rating`（`ticket:read`）。`handlers/ticket_rating/service.go::GetRating` 对本租已评分工单，用 `s.client.User.Get(ctx, ticketEntity.RatedBy)` 取评分人姓名——仅主键、无租户谓词的全局查询。与 QA-0346（统计面，同文件）同族，但走单工单详情路径，独立缺陷。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「LEAK-Rater-Stranger-B」；③ 在 A 下建已评分工单（`rating>0`、`tenant_id=A`），其 `rated_by` 指向 B 的用户 ID（历史跨租写入遗留 / 主键复用 / 脏数据均可产生，`rated_by` 是无 FK edge 的普通整数）；④ 以 A 租户用户 `GET /tickets/:id/rating` → 修复前 `ratedByName` 显示 `LEAK-Rater-Stranger-B`，API 200。
- **根因**：工单行查询本身带 `ticket.TenantID(tenantID)`，但富化阶段回到「按全局主键 Get」的旧习惯，与主查询租户作用域脱节；同文件 `SubmitRating`（QA-0346 一并修）与 `GetRatingStats` 已收窄，唯独 `GetRating` 遗漏。
- **涉及代码**：仅 `itsm-backend/handlers/ticket_rating/service.go`（一处富化改为租户内 `Query().Where(ID, TenantIDEQ).Only`）+ `rating_http_contract_test.go`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；未改 C.6.4 计数（无 `internal/services` 新增文件）。
- **修复**：评分人姓名限定在 `tenantID` 内查询；查不到（他租 / 已删 / 不可见）留空并 `Warnw`，与既有「引用对象不可见则姓名留空」降级口径一致；非 NotFound 查询错误仅告警不影响响应，不放大任何他租信息。
- **回归用例**：并入既有 `rating_http_contract_test.go` 的 `TestGetRatingNoCrossTenantRaterNameLeak`——他租 `rated_by` 引用一例（断言 `ratedByName` 为空、`ratedBy` 裸 ID 不变）+ 本租正控制一例（断言姓名正常解析），避免「一律置空」的假修复。
- **验收证据**：修复前精确红（`Should be empty, but was LEAK-Rater-Stranger-B`，API 200）；反向注入恢复裸 `User.Get`（`MATCH_COUNT=1`，可编译）→ 同一负例精确红；`cp` + `cmp` 逐字恢复（`BYTE_IDENTICAL`，SHA256 `ef3f85d6...`，哨兵计数 0）后整包 `go test ./handlers/ticket_rating -count=1` EXIT=0（0.679s）。

> r104 更新：本轮基于 `origin/main@82299467c`，修复 QA-0346（评分统计读面跨租户姓名泄漏）。

## QA-0365 — flow-9 跨租隔离断言前提不成立：夹具同租户，「必须被拒」断言在同租户对上假红（P1，测试有效性）

- **影响范围**：`itsm-frontend/tests/e2e/flows/flow-9-tenant-isolation.spec.ts`（T074/T075）。夹具 `tenant1admin`/`user1`/`admin` 全部由 default 租户管理员经 `provisionRoleUser` 供给（无 tenantId 参数）——「跨租户 GET/UPDATE/DELETE 必须拒绝」「LIST 必须按 tenant 过滤」在同租户对上前提不成立：返回 200 是正确行为而非产品泄漏（CI 首跑 L1 实测 T074 断言 `user1 GET tenant1admin 工单必须被拒绝，实际状态: 200`、T075 断言 `admin 列表不应包含 user1 的工单`双双假红）。
- **根因**：测试夹具结构缺陷。产品侧租户隔离未见缺陷（工单读/写/列表均带租户谓词），但 E2E 层缺少真跨租户夹具，隔离断言从未真正执行过。
- **修复（V5.2 r119，2026-12-19）**：新增真跨租户夹具 `provisionCrossTenantAdmin`——管理员 API 新建独立租户（`e2e_t2_` 前缀唯一 code），并在该租户内建 super_admin（走 `req.Role` 内置码主角色路径，Rank 同秩放行；新租户 roles 行由基线安装 outbox 命令异步生成且 roles API 按调用者租户收敛，普通角色用户夹具既拿不到 roleIds 也无法轮询就绪，super_admin 不依赖 user_roles 边，无需等待）。`tenant2admin` 并入 fixtures/auth.ts 角色夹具（缓存复用机制不变）。T074/T075 改用 `admin`/`tenant2admin` 真跨租户对重写，断言语义不变（跨租 GET/UPDATE/DELETE 仍必须 403/404、LIST 仍必须按租户过滤、响应体仍不得泄露他租标题），未放宽任何断言。
- **副作用契约**：夹具租户为 active 态（中间件对非 active 租户 JWT 全拒，租户须可用），使栈内活跃租户数 >1，自助注册按后端契约 fail-closed（`AuthService.Register` 多活跃租户返回 5003「暂未开放」）。register.spec 相应改为按注册响应分支断言两份真实契约：开放态走完整注册→登录旅程；fail-closed 态断言 503+文案+账号不创建，登录半程由 seed 管理员覆盖。两分支均为真实产品行为断言，无跳过。
- **验收证据**：L1 门禁由 15 failed/56 passed 收敛至 0 failed（CI 复跑验证）；T074/T075 修复前精确红（CI run 50481112646 日志）、修复后绿（同门禁复跑）。

## QA-0372 — SLA 出站邮件用裸主键解析收件人：历史跨租脏引用外发工单详情（P1，P0-04）

- **严重程度**：P1（租户数据边界；出站通道泄漏，不改 DB 状态）。
- **影响范围**：① `internal/services/sla_alert_service.go::checkAndCreateAlert` 的 critical 预警邮件；② `internal/services/ticket_notification_service.go::NotifySLABreached` 的违规通知邮件。两处都从工单的 `requester_id` / `assignee_id`（裸整数、无租户约束）取 ID，再用 `User.Get(ctx, id)` 全局主键反查邮箱，把「工单编号 + 标题 + 告警内容」发给该邮箱。
- **复现步骤**：① 建租户 A/B；② 在 A 建工单（正控制处理人属 A）并把 `requester_id` 指向 B 的用户（历史跨租写入遗留的同形态脏引用）；③ 配置 critical SLA 预警规则并使工单超时；④ 触发 `CheckAndTriggerAlerts` → 修复前 SMTP 收件人同时包含 A 与 B 的用户；⑤ 直接触发 `NotifySLABreached` → 同一泄漏。
- **根因**：主业务写入面早已为工单关联 ID 加租户校验，但出站通知的收件人解析仍沿用「按全局主键 Get」；与读面富化越权族（QA-0346/0350/0351/0352/0368/0369/0370/0371）同构，只是出口从 API 响应变成邮件。站内通知路径 `SendNotification` 已做同租户校验，唯独邮件旁路遗漏。
- **涉及代码**：`internal/services/sla_alert_service.go`（事务内 `tx.User.Query()` 按 `tenant_id` + `IDIn` + `active` + 邮箱非空批量取收件人）、`internal/services/ticket_notification_service.go`（`NotifySLABreached` 校验 tenant/ticket 参数、工单按租户查询、收件人按租户+有效账号查询）；零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；测试并入既有 `sla_alert_breach_test.go`。
- **修复**：两处均不再回退裸主键查询；历史跨租引用、已停用账号与空邮箱不参与投递；本租有效收件人照常收到站内与邮件通知。
- **回归用例**：`TestCheckAndTriggerAlerts_CriticalEmailStaysInTenant` 与 `TestNotifySLABreached_EmailStaysInTenant`——测试内最小 SMTP 接收端捕获 RCPT TO，他租邮箱不得出现 + 本租邮箱必须出现（正控制）。
- **验收证据**：修复前两例均捕获 2 个收件人（含他租邮箱）；修复后仅本租户有效用户；反向注入分别摘除两处租户谓词后对应用例精确红、另一例保持绿，判别力独立。
- **未闭合**：真实 SMTP/PG 环境出站审计、工作流/角色授权与完整升级链、两租户 IDOR 全矩阵、Playwright E2E 未执行；Gate 4 仅补 SLA 出站单点。

## QA-0373 — 工单活动历史评论作者富化跨租泄漏（P1，P0-04 租户隔离）

- **严重程度**：P1（P0-04 租户数据边界；只外泄身份标签，不篡改数值）。
- **影响范围**：`GET /api/v1/tickets/{id}/history`（`ticket:read`）。`internal/services/ticket_service.go::GetTicketActivity` 合成 commented 活动时，用裸 `WithUser()` 富化评论作者姓名/用户名。`ticket_comment.user_id` 是指向 User 主键的 FK edge（只保证用户存在、不保证同租），历史跨租脏引用使租户 A 的工单历史以 200 回显租户 B 用户姓名。与 QA-0350（评论/附件列表，同族已修）同构，但本路径此前遗漏。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「LEAK-Stranger-B」；③ 在 A 下建工单与一条评论，`comment.user_id` 指向 B 用户、`comment.tenant_id=A`（模拟历史脏引用 / 主键复用）；④ 以 A 用户调 `/tickets/{id}/history` → 修复前 commented 活动 `userName` 显示 `LEAK-Stranger-B`，API 200。正控制：本租作者的姓名正常显示。
- **根因**：工单主查询经 `repo.GetByID(ctx, ticketID, tenantID)` 已按租户收窄，但评论作者富化回到「按全局主键 eager-load」的旧习惯，与主查询租户作用域脱节；`handlers/ticket_comment/service.go::ListTicketComments`（QA-0350）已修同类富化，唯独本方法遗漏。
- **涉及代码**：仅 `itsm-backend/internal/services/ticket_service.go`（一处 `WithUser()` 改为带租户谓词的 eager-load）+ 既有 `ticket_service_ext_test.go`（并入回归，不新建文件）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变。
- **修复**：`WithUser(func(q *ent.UserQuery) { q.Where(user.TenantID(tenantID)) })`；查不到（他租 / 已删）时 `c.Edges.User` 为 nil，姓名留空；本租正控制姓名照常展示，不回退裸主键查询。
- **回归用例**：`TestTicketService_GetTicketActivity_CommentAuthorTenant`——跨租作者姓名/用户名双断言 + 本租正控制，覆盖真实生产方法（handler → `handlers/ticket/service.go::GetTicketActivity` → `productionSvc.GetTicketActivity` 即本实现）。
- **验收证据**：修复前精确红（`"LEAK-Stranger-B" should not contain "LEAK-Stranger-B"`，正控制绿）；反向注入恢复裸 `WithUser()`（`MATCH_COUNT=1`，可编译）再精确红；`cp` + 重建比对逐字恢复 BYTE_IDENTICAL（源 SHA256 `9b5686c6…` 基准 + 修复块，哨兵计数 0）；修复后定点用例与整包 `go test ./internal/services/ -count=1` EXIT=0（99.573s）绿。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补工单活动历史读面单点。

## QA-0375 — 飞书工单同步出站被指派人跨租身份泄漏（P1，P0-04 租户隔离）

- **严重程度**：P1（P0-04 租户数据边界；向外部系统泄漏他租身份并错误指派，不篡改数值）。
- **影响范围**：`POST /api/v1/feishu/sync/ticket/:ticket_id`（`ticket:update`）。`handlers/feishu/service.go::ticketToFeishuTask` 构造飞书任务载荷时，用裸 `s.client.User.Get(ctx, ticket.AssigneeID)` 解析被指派人的飞书 OpenID。`ticket.assignee_id` 是无租户约束的裸整数（历史脏引用 / 跨租写入可指向他租用户），使租户 A 的工单把租户 B 用户的 OpenID 写进飞书任务负责人——出站身份泄漏 + 错误指派。属读面富化越权家族（QA-0346…0373）的出站变体，站点此前未覆盖。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户，飞书 OpenID=`ou-STRANGER-B-QA0375`；③ 在 A 下建工单，`assignee_id` 指向 B 的用户（模拟历史脏引用）；④ 调 `ticketToFeishuTask(ctx, ticket)`（HTTP 入口 `/feishu/sync/ticket/:id` 真实调用的载荷构造器）→ 修复前 `task.Assignees` 含他租 OpenID。正控制：本租被指派人 OpenID 正常带入。
- **根因**：工单查询本身带 `ticket.TenantID(tenantID)` 作用域正确，但被指派人 OpenID 富化回到「全局主键 Get」旧习惯，与主查询租户边界脱节；`assignee_id` 无 FK edge 租户保证，裸主键查询把他租身份带出站外。
- **涉及代码**：仅 `itsm-backend/handlers/feishu/service.go`（一处富化改租户内 `Query().Where(ID, TenantIDEQ).Only`）+ 新测试 `handlers/feishu/feishu_assignee_tenant_test.go`（不在 `internal/services/` 下，不触发 C.6.4 产物面棘轮）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：被指派人反查限定在 `ticket.TenantID` 内；查不到（他租 / 已删）时负责人留空、非 NotFound 仅告警，绝不回退裸主键；本租正控制 OpenID 照常带入。
- **回归用例**：`TestTicketToFeishuTask_CrossTenantAssigneeNotLeaked`（他租 OpenID 不得进入负责人 + 留空双断言）+ `TestTicketToFeishuTask_SameTenantAssigneeStillResolved`（本租正控制），覆盖真实生产载荷构造器。
- **验收证据**：修复前精确红（`Should not be: "ou-STRANGER-B-QA0375"`，正控制绿）；反向注入恢复裸 `User.Get`（`MATCH_COUNT=1`，可编译）同一负例精确红、正控制仍绿（判别力独立）；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL（SHA256 `7c41eba29856d9c…`）、哨兵 0；修复后定点 2/2 与整包 `go test ./handlers/feishu -count=1` EXIT=0（2.379s）绿。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补飞书出站富化单点。

## QA-0376 — 变更评审组成员写路径用裸主键增删/改，租户校验只是读侧（P1，P0-04 租户隔离）

- **严重程度**：P1（P0-04 租户数据边界；HTTP 200 但可跨租销毁/改写成员行）。
- **影响范围**：`PUT /api/v1/change-review/members/:id`、`DELETE /api/v1/change-review/members/:id`（`change:write`）。评审组成员决定「review:REVIEW / review:EREVIEW」审批链解析出的审批人，跨租改写会污染变更审批归属。
- **复现步骤**：① 建租户 A/B 与 A 下成员行 #1；② 在 `ChangeReviewMemberQuery` 的租户校验读返回后、写操作前，把 #1 的 `tenant_id` 迁到 B（模拟历史脏数据 / 跨租重装 / 并发归属变化）；③ 以 A 用户调 `DELETE /members/1` → 修复前 API 200 且 B 的行被物理删除；`PUT /members/1` → API 200 且 B 行角色/激活状态被改写。
- **根因**：`RemoveMember` / `UpdateMember` 先用 `Query().Where(ID, TenantID).Only(ctx)` 做租户校验，随后却用 `DeleteOneID(memberID)` / `UpdateOneID(memberID)` 按全局主键写——读校验是唯一防线。与 QA-0323 同族（r23 修的 CMDB 关联写回）。
- **涉及代码**：仅 `itsm-backend/handlers/change_review/service.go`（两处写补 `Where(changereviewmember.TenantID(tenantID))`，并把写侧 NotFoundError 映射为既有 404/4004）+ 新回归 `write_path_tenant_guard_test.go`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变（测试不在 `internal/services/` 下）。
- **修复**：租户谓词钉在 UPDATE/DELETE 语句上；读与写之间归属变化时写命中 0 行 → NotFoundError → 404/4004，与前置读校验同形，防存在性探测；真不存在与跨租仍同码同文案。
- **回归用例**：`TestRemoveMemberWriteCarriesTenantScope`、`TestUpdateMemberWriteCarriesTenantScope`（ent Query 拦截器在校验读后精确注入归属迁移，断言返回 error 且他租行仍在、字段未被改写）+ `TestWriteGuardSameTenantStillSucceeds`（本租正控制，防「一律拒绝」伪修复）。
- **验收证据**：修复前两负例精确红（日志 `Change review member removed/updated` + `An error is expected but got nil`）、正控制绿；两路反向注入分别摘掉 DELETE/UPDATE 谓词（`MATCH_COUNT=1`，可编译）各精确红且另一例仍绿；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL，SHA256 `929cb1c32d25e19d1650249344866c271a0563e4af4da13c6923f3c48674cd47`；修复后定点 3/3、整包 `go test ./handlers/change_review -count=1` EXIT=0。详见 `test-coverage-matrix.md` §r141 与 `output/v613-r141-commercial-quality-report.md`。
- **未闭合**：两租户 IDOR 全矩阵因 1 个真实 PG DSN 用例 SKIP 而 fail-closed 判 FAIL（非产品缺陷）；Playwright E2E / 场景 A–G 未执行。Gate 4 仅补本写面单点。

## QA-0378 — 抄送列表读面富化跨租身份泄漏（P1，P0-04 租户隔离）

- **严重程度**：P1（P0-04 租户数据边界；HTTP 200 但回显异租户用户身份与工单信息）。
- **影响范围**：`GET /api/v1/tickets/cc/my`、`GET /api/v1/tickets/:id/cc` 的 `user`/`addedBy` 富化字段（username/fullName/email/role/department）与工单标题/编号/状态/优先级。
- **复现步骤**：① 建租户 A/B，在 B 下建陌生人用户（username=`cc-leak-stranger-b`、role=`super_admin`、department=`B-SECRET-DEPT`）；② 建 tenant A 工单与 readerA，插入一条 `tenant_id=A`、`user_id=readerA`、`added_by=陌生人B` 的 CC 记录（模拟脏数据/迁移/MSP 场景）；③ 以 readerA 调 `ListMyCCRecords` → 修复前 `addedBy` 回显陌生人 B 的 5 个身份字段。
- **根因**：`buildCCListResponse` 用裸 `ticket.IDIn`/`user.IDIn` 批量富化，无租户谓词；`TicketCC.user_id`/`added_by` 是指向 User 主键的裸 FK（schema 无 edge、无租户约束）。写入路径 `CCTicket` 有同租户校验，但读面未独立 fail-closed。与同文件 `:1842` 已带 `user.TenantID` 的同类富化不一致，属遗漏。
- **涉及代码**：仅 `itsm-backend/internal/services/ticket_workflow_service.go`（`buildCCListResponse` 加 `tenantID` 参数 + 两处查询叠加 `TenantID(tenantID)`）+ 回归 `ticket_cc_scope_test.go`（追加 1 用例）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变（测试已在既有的非 `internal/services/` 顶层新文件之外追加，且 `internal/services/` 下既有测试文件不计入新增生产文件）。
- **修复**：富化查询叠加租户谓词；异租户 FK 查不到 → `workflowUserInfoFromEnt(nil)` 返回空结构、工单字段留空（fail-closed）。
- **回归用例**：`TestListMyCCRecords_CreatorEnrichmentScopedToTenant`（5 身份字段逐一断言不泄漏）。
- **验收证据**：修复前 5 字段精确红（`cc-leak-stranger-b`/邮箱/`CC-STRAY-B`/`super_admin`/`B-SECRET-DEPT` 全回显）、修复后绿；中和两处租户谓词后测试重新精确红（判别力来自本修复）、`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL（SHA256 `f0d327500be2f5c59110bd98f8cc8787cc7fdaf2931acd1183c8c08f49e21fd4`）；既有 CC 测试全绿；`go vet` EXIT=0、gofumpt 0 输出、`go test ./internal/layering/` 绿。详见审计 §39。
- **未闭合**：真实 PG / Playwright E2E 未执行（零 schema/迁移，enttest SQLite 已覆盖富化边界；部署需授权）。

## QA-0379 — 审批中心我的待办 assignee 姓名富化跨租泄漏（P1，P0-04 租户隔离）

- **严重程度**：P1（P0-04 租户数据边界；只外泄身份标签，不篡改数值、不越权操作）。
- **影响范围**：`ListUserTaskViews` 驱动的审批中心三个读面（`handlers/bpmn/workflow.go:835/867/908`，我的待办/全部任务/实例节点任务）。`process_task.assignee` 存无租户约束的字符串用户 ID，历史跨租脏引用/主键复用使其指向他租用户 ID 时，富化以 API 200 回显他租用户姓名/用户名到 `BPMNTaskResponse.AssigneeName`。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「Stranger-B-LEAK」(`username=stranger_b`)；③ 在 A 下建流程定义/实例与任务，`task.assignee=strconv.Itoa(B用户ID)`、`task.tenant_id=A`（模拟脏引用）；④ 以 A 用户 `ListUserTaskViews(TenantID=A, AllTasks=true)` → 修复前 `AssigneeName` 显示 `Stranger-B-LEAK`；正控制：本租用户姓名正常显示。
- **根因**：`ListUserTasks` 已按 `processtask.TenantID(req.TenantID)` 收窄任务，但 assignee 姓名富化 `user.IDIn(assigneeIDs...)` 回到全局主键批量反查旧习惯，与主查询租户作用域脱节；同函数下方「流程定义显示名」富化带 `req.TenantID > 0` 保护，唯独此处遗漏。与 QA-0350/0352/0369/0373/0378 同族（第 13 例）。
- **涉及代码**：仅 `itsm-backend/internal/services/bpmn_task_service.go`（1 处 `IDIn` 叠加 `user.TenantID`）+ 既有 `bpmn_task_assignee_name_test.go`（并入跨租负例，不新建文件）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变。
- **修复**：`Where(user.IDIn(assigneeIDs...), user.TenantID(req.TenantID))`；查不到（他租/已删）自然留空 fail-closed，不回退裸主键查询；本租正控制姓名照常展示。
- **回归用例**：`TestListUserTaskViews_AssigneeName_NoCrossTenantLeak`——他租姓名/用户名双断言 + 本租正控制，覆盖真实生产方法 `ListUserTaskViews`。
- **验收证据**：修复前精确红（`Should not be: "Stranger-B-LEAK"` + `Should be empty`）；中和 `user.TenantID` 谓词后精确红（判别力真实）、Edit 逐字恢复后哨兵 0、diff 仅预期 5 行；修复后 `go test ./internal/services/ -run TestListUserTaskViews`、`go test ./internal/layering/`、`go vet ./internal/services/` 全 PASS。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补本读面单点。建议把 `IDIn` 批量反查纳入富化守卫检测面（本轮不扩面，避免与在途 #360 冲突）。

## QA-0380 — 组成员富化跨租身份泄漏（P1，P0-04 租户隔离，读面富化家族第 14 例）

- **严重程度**：P1（P0-04 租户数据边界；只外泄身份标签，不篡改数值、不越权操作）。
- **影响范围**：`GET /api/v1/groups/:id`（详情）与 `GET /api/v1/groups/:id/members`（成员列表）两个读面，把成员富化为 `dto.UserDTO`（username/name/email/role）回显。`ListGroups` 的 memberCount 也计入他租脏成员。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「Stranger-B-LEAK-QA0380」；③ 在 A 下建组，`members` 是 `users.group_members` 裸 FK（无租户约束），注入「A 组指向 B 用户」脏边（模拟历史数据/迁移/并发）；④ 以 A 用户调两接口 → 修复前 API 200 回显 B 用户身份四字段。
- **根因**：组按 `group.TenantID(tenantID)` 过滤正确，但成员加载 `WithMembers()`/`QueryMembers()` 无租户谓词，与主查询租户边界脱节；`ListGroups` 的 `WithMembers(Select(ID))` 亦未收窄。与 QA-0350/0352/0369/0373/0375/0378/0379 同族（第 14 例）。守卫例外清单（QA-0374）曾登记这两处为「待核验跨租脏边」，本轮真实化。
- **涉及代码**：仅 `itsm-backend/handlers/group/service.go`（3 处富化叠加租户谓词）+ 回归并入 `handlers/group/handler_test.go`（不新建）+ 守卫例外清单 1 进 1 出。零 schema/迁移/路由/权限码/API/前端变更；C.6.4 产物面 388 不变。
- **修复**：`GetGroup` 的 `WithMembers` 叠加 `user.TenantID(tenantID)`；`GetGroupMembers` 的 `QueryMembers().Where(user.TenantID(tenantID))`；`ListGroups` 的 `WithMembers` 叠加 `user.TenantID(req.TenantID)` 后仍只 Select(ID)。查不到留空 fail-closed，本租正控制照常显示。
- **回归用例**：`TestGetGroup_CrossTenantMemberNotLeaked`、`TestGetGroupMembers_CrossTenantMemberNotLeaked`——各含他租身份 4 字段不回显 + 本租成员身份正常显示（防「一律留空」伪修复）+ 脏边成员身份为空。
- **验收证据**：红前置两例精确红（回显 `stranger_b_qa0380`/`Stranger-B-LEAK-QA0380`/邮箱/role）；绿后置 `go test ./handlers/group -count=1` PASS；两路反向验证（中和每处谓词，MATCH=1 可编译）各自精确红，`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL；守卫 `go test ./internal/layering -run TestReadFaceEnrichment` PASS（例外清单 retire 2 旧指纹、登记 1 新指纹）；`gofmt`/`go vet` 净。
- **未闭合**：两租户 IDOR 全矩阵、真实 PG 并发、Playwright E2E 未执行；Gate 4 仅补本读面单点。建议把 O2M 关联加载（`WithMembers`/`QueryMembers` 裸边）纳入富化守卫检测面（本轮不扩面）。

## QA-0382 — 团队成员富化跨租身份泄漏（P1，P0-04 租户隔离，读面富化家族第 15 例）
- **状态**：FIXED（待 PR 人工审查；V7.7 r146，基准 `origin/main@cace9007c`）。
- **复现**：团队 members 是 `users.team_users` 单向 O2M 外键（无租户约束）。构造「A 租团队挂 B 租用户」脏边后，`GET /api/v1/org/teams/:id` 与 `GET /api/v1/org/teams` 以 HTTP 200 回显 B 租用户 username/name/email。红前置测试 `TestTeamMemberProjectionDoesNotLeakForeignTenantUsers` 精确复现。
- **根因**：`withTeamMembers()` 的 `WithUsers` 回调无租户谓词；同文件 `attachManagerNames` 已带 `user.TenantID()`，两处对照是强遗漏证据。守卫例外清单已登记三条 WithUsers 为「需核对」。
- **修复**：`withTeamMembers(tenantID)` 叠加 `user.TenantID(tenantID)`，GetTeam/ListTeams 传参；查不到留空 fail-closed。零 schema/迁移/路由/权限码/API/前端。
- **验证**：红前置精确红 → 绿后置 PASS → 反向验证（中和谓词为 `user.IDGT(0)`）精确红、恢复后 PASS → common/layering 全套件 PASS → 守卫例外清单 3 行同步（指纹取自守卫实际输出）。
- **影响**：只外泄身份标签，不篡改数据、不越权操作；与 QA-0380/0381 同族第 15 例。建议把 O2M 裸边纳入守卫检测面（后续独立切片）。

## QA-0383 — 角色列表「权限数量」列把超管通配授权显示为 0（P1，P0-A 权限/租户/菜单）

- **严重程度**：P1（P0-A 展示层缺陷：管理员误判超管无权限，进而在角色页给 super_admin 手工加码「补救」，制造与全局旁路并存的第二套口径；不涉及越权本身）。
- **影响范围**：`itsm-frontend/src/app/(main)/admin/roles/page.tsx` 角色列表「权限数量」列。`GetRole`/`ListRoles` 后端行为正确（按 DB `role_permissions` 计数返回空数组），缺陷纯在展示口径。
- **复现步骤**：① 以租户管理员登录打开「管理 → 角色管理」；② 观察 `super_admin` 行「权限数量」列 → 修复前显示 `0`；③ 同一账号实际持有全量权限（登录会话返回 `["*"]`）——展示与生效语义背离。
- **根因**：`super_admin` 在后端是全局旁路：登录/SSO 签发返回 `["*"]`（`auth/service.go userPermissions`），DB `role_permissions` 从不为其播种权限码行（`pkg/seeder/role_permission_guard_test.go` 契约豁免）。前端 render 直接 `permissions?.length || 0`，把「DB 无权限码行」误读为「无权限」。
- **涉及代码**：仅前端 `roles/page.tsx`（新增 `permissionCountDisplay` 纯函数 + 列 render 改造）+ `role-permission-display.test.ts`（3 个新断言并入既有文件）+ `translations.ts`（zh/en 各 1 键 `roles.wildcardPermission`）。零后端/schema/迁移/路由/权限码变更。
- **修复**：权限数量单元格按角色 code 分流——`super_admin` 展示通配语义文案「全部权限（通配授权）」（如实展示全局旁路，不伪造计数）；其余角色展示真实 `role_permissions` 计数。函数为导出纯函数（单一事实源，详情弹窗/未来消费方复用）。
- **回归用例**：`permissionCountDisplay` describe 块 3 例——超管不显示 0 且命中 i18n 键、英文字典不暴露 key、其余角色/缺 code 角色按真实计数。
- **验收证据**：修复前现象=render 恒 0（无断言锁）；本 PR 前置红（中和 `if (false && roleCode === 'super_admin')` 后 2 例精确红，判别力来自本修复）；绿后置 jest 11/11 PASS（含既有 8 例无回归）；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL；`npm run type-check` 净；`npm run lint:antd` 净（存量基线内 0 新增）。
- **未闭合**：真实浏览器多租户验收（NOT_RUN，本轮未部署）；后端 `GetRole` 详情接口若未来新增「有效权限」语义需同步该口径（当前后端口径一致，无需变更）。


## QA-0385 — 配置继承未校验组织归属且并发保存覆盖版本（P1，P0-C 配置继承）

- **状态**：FIXED（待 PR 人工审查；V7.12 r152，基准 `origin/main@7df5c9312`）。
- **严重程度**：P1（P0-C「配置继承」：跨租户/不存在组织可进入继承链并让绑定其上的配置真实生效；并发保存丢更新且版本停滞）。
- **影响范围**：`POST /api/v1/domain-configs`（`SetDomainConfig` → `ConfigInheritanceService.SetConfig`）与 `GET /api/v1/domain-configs/effective`（`GetEffectiveConfig`）。涉及 `itsm-backend/internal/services/config_inheritance_service.go` 的 `SetConfig` / `buildInheritanceChain` / `getDepartmentAncestors`。
- **复现步骤**：① 建租户 A/B 的真实部门与团队（B 的部门/团队归 B）；② 以 A 身份 `POST /api/v1/domain-configs` 携带 B 的 `departmentId` 或 `teamId`（或 99999、或已软删部门 ID）→ 修复前返回 200「配置已保存」并落库；③ 以 A 身份 `GET /api/v1/domain-configs/effective?departmentId=<B 部门>` / `?teamId=<B 团队>` / `?departmentId=99999` → 修复前返回该配置，`source=department:<B 部门>` / `team:<B 团队>` / `department:99999`；④ 历史脏数据下同样命中。并发场景：两个写者读到同一版本 N 后先后保存 → 修复前后写者把版本写回 N+1 并覆盖前者值，版本不递增。
- **根因**：`SetConfig` 对 `departmentId`/`teamId` 零校验直接落库；`buildInheritanceChain` 对 `teamId` 无条件入链，`getDepartmentAncestors` 先入链再查存在性（NotFound 仅 break，悬空 ID 留在链里），导致任何传入的部门/团队 ID 都能成为配置作用域；更新路径用 `UpdateOneID(existing.ID).SetVersion(existing.Version+1)` 的读后盲写，没有版本 CAS，也没有并发创建撞唯一索引后的重试。
- **涉及代码**：仅 `itsm-backend/internal/services/config_inheritance_service.go`（新增 `validateOrgScope`、`configWriteMaxRetries`、`SetConfig` 乐观锁重试、继承链组织存在性校验）+ `itsm-backend/handlers/bpmn/domain_config_contract_test.go`（既有 fixture 改为真实部门/团队行 + 新增 4 个用例）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变（测试并入既有文件）。
- **修复**：写入口先校验 `departmentId`/`teamId` 归属当前租户且未软删（不存在/他租/已软删统一 400/4000 文案，防探测），非法 `inheritMode` 同样拒绝；解析链只纳入本租户真实存在且未软删的部门/团队（指定部门非法时团队层级一并跳过）；更新改为 `WHERE id AND tenant_id AND version` 的 CAS，影响 0 行则重读重试，创建撞唯一索引转更新，重试上限用尽返回 409 而非覆盖。
- **回归用例**：`TestSetDomainConfig_RejectsForeignOrMissingOrgScope`（5 子例：跨租部门/跨租团队/不存在部门/不存在团队/已软删部门 → 400/4000 且 0 行落库；本租正控制保存并解析到团队层级）、`TestGetEffectiveDomainConfig_ExcludesForeignOrMissingOrgFromChain`（脏配置绑定他租部门/他租团队/不存在部门均返回 `data=null`；本租正控制命中）、`TestSetConfig_ConcurrentVersionAdvanceRetriesInsteadOfOverwriting`（ent Querier 拦截器在读后注入并发版本 2 → 最终版本 3 且值为本次写入）、`TestSetConfig_ConcurrentCreateRetriesAsUpdate`（注入并发创建 → 本次保存转为更新落到版本 2）。
- **验收证据**：修复前精确红（5 子例 HTTP 200/0；链测试命中 `department:<B>`/`team:<B>`/`department:99999`；并发版本 `expected 3 actual 2`；并发创建返回唯一约束错误）；修复后定点 12/12 PASS；5 路反向注入（中和组织校验 / 中和团队存在校验 / 部门恢复先入链后查存在 / 去掉版本 CAS / 去掉唯一索引重试，均 `MATCH_COUNT=1` 可编译）各自只红对应用例；`cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL`（sha256 `e16313bbed0f...`）；`go test ./handlers/bpmn ./internal/layering ./internal/services -count=1` 全 PASS；repo-go-gate（gofumpt v0.7.0/vet/build）PASS；docs-gate `--strict` 9/9。
- **未闭合**：字段级来源解释（任务书 P0-C #5）、配置与真实业务消费者的绑定（工单流程/SLA/审批策略消费域配置）未在本切片；真实 PG 并发、Playwright E2E、场景 A–G 未执行。

## QA-0386 — 配置继承缺少字段级来源解释且无真实业务消费者（P0-C 配置继承闭环）

- **状态**：FIXED（待 PR 人工审查；V7.12 r153，基准 `origin/main@7df5c9312` + QA-0385 分支 `4abe8fda1`，未合并/未部署）。
- **严重程度**：P0-C 能力缺口（管理员只能看命中层级 `source`，无法解释每个最终字段来自哪条配置/哪个版本；域配置无真实业务消费者，配置继承无法证明实际生效）。
- **影响范围**：`GET /api/v1/domain-configs/effective`（`dto.ResolvedConfig` / `ConfigInheritanceService.GetEffectiveConfig`）与工单创建审批链路（`TicketService.CreateTicket` → `ApprovalService.TriggerApproval`）。涉及 `itsm-backend/internal/services/config_inheritance_service.go`、`itsm-backend/dto/bpmn_config_inheritance_dto.go`、`itsm-backend/handlers/bpmn/process_trigger.go`、`itsm-backend/internal/services/approval_service.go`、`itsm-backend/internal/bootstrap/app.go`、前端配置继承页/API client、Swagger 三件与 API 文档。
- **问题**：① `/domain-configs/effective` 只返回最终 `source`/`version`，`extend` 合并后无法知道单个字段来源；记录存在但 `inheritMode=inherit` 时来源语义不清；全链路未命中只返回 `data=null` 无默认值来源说明。② `ConfigInheritanceService` 仅被预览接口调用，审批策略仍只读 ProcessBinding/旧 ApprovalWorkflow，配置继承未接入任何真实工单生命周期。
- **修复 A（字段级来源解释）**：`ResolvedConfig` 新增 `fieldSources`（保留既有字段不变）：键为点分字段路径（嵌套对象展开为叶子，如 `sla.resolution`），值为 `{value, sourceScope, sourceConfigId, sourceVersion, inherited, overridden, inheritancePath}`。`override` 整段替换并移除被替换字段来源；`extend` 递归合并、只改写其声明字段的来源并标记 `overridden`；`inherit` / 停用 / 未知模式脏记录不成为来源；`inherited` 按“是否来自比查询目标更上层”判定；`inheritancePath` 为 `global → ... → 提供层` 标签链。全链路未命中保持 `data=null` 兼容契约，新增响应头 `X-Config-Source-Scope: default` / `X-Config-Default-Source: builtin`。跨租户/不存在组织已在 QA-0385 的继承链校验中排除，来源解释不会出现他租配置 ID/组织 ID/字段内容。
- **修复 B（真实业务消费链路）**：选择审批策略（已有 `approval_workflow` 配置类型与工单创建审批触发，不新建平行规则引擎）。`ApprovalService` 注入 `EffectiveConfigResolver`（生产装配 `bootstrap/app.go` 传 `ConfigInheritanceService`），在 `TriggerApproval` 中读取 `configType=approval_workflow`、`configKey=<工单类型>` 的有效配置字段 `approval_required`：`false` 跳过审批；`true` 要求审批，无可用流程时返回错误而非静默跳过；配置读取失败/字段非法时安全策略为不跳过审批、回退既有租户内流程解析（不读跨租配置）并审计原因。作用域只从认证租户与工单/申请人库内归属解析，忽略调用方传入的 `departmentId`/`teamId`。每次评估写 `audit_logs`（`resource=ticket:<id>`、`action=approval_config_evaluated`），记录决策、来源作用域、配置 ID/版本、是否继承/覆盖、继承路径与实际值。
- **兼容性**：既有 `/domain-configs/effective` 字段与 `data=null` 语义保留；新增 `fieldSources` 与未命中响应头；前端 API client/页面在保留旧字段基础上展示字段来源表；Swagger 补 `/api/v1/domain-configs/effective` 契约并重新生成三件；零 Ent Schema / Migration / 路由 / 权限码变更，零新增 `internal/services` 文件（C.6.4 / L.1 不变）。
- **回归用例**：`handlers/bpmn/domain_config_contract_test.go` 新增 `TestGetEffectiveDomainConfig_FieldSourcesExplainFullChain`（global/tenant/department/team 全链、嵌套字段、继承/覆盖/路径）、`_FieldSourcesOverrideReplacesWholeObject`、`_FieldSourcesRestoreInherit`、`_FieldSourcesExcludeDirtyConfigs`、`_FieldSourcesDoNotLeakForeignTenant`、`_MissingConfigDeclaresDefaultSource`；`internal/services/approval_service_test.go` 新增 `TestApprovalPolicy_DepartmentOverrideSkipsOnlyOwnDepartment`、`_GlobalChangePropagatesAndRestoreInherit`、`_IgnoresUntrustedScopeParamsAndForeignConfig`、`_ConfigReadErrorDoesNotSkipApproval`、`_RequireWithoutWorkflowFailsLoudly`、`TestTicketCreation_ConsumesApprovalPolicyEffectiveConfig`（真实 `TicketService.CreateTicket` → `TriggerApproval` → 审计记录来源版本）。
- **验收证据**：字段来源契约 `go test ./handlers/bpmn -run 'Test(GetEffectiveDomainConfig|SetDomainConfig|SetConfig)' -count=1 -v` PASS 18/18；审批策略与创建链路 `go test ./internal/services -run 'TestApprovalPolicy|TestTicketCreation_ConsumesApprovalPolicyEffectiveConfig|TestApprovalService_TriggerApproval|TestTriggerApproval' -count=1 -v` PASS 9/9（含表驱动 4 子例）；包级回归与静态门禁见 test-coverage-matrix r153；前端 `npx jest src/lib/api/__tests__/domain-config-api.test.ts --runInBand` 11/11 PASS、`npx tsc --noEmit` 干净。
- **未闭合**：真实 PostgreSQL 并发集成（本机无可用 PG DSN）、Playwright E2E、场景 A–L 与部署验证未执行（无部署授权）；`approval_workflow` 仅消费 `approval_required` 布尔字段，审批人/流程选择仍沿用既有 ProcessBinding/ApprovalWorkflow；工单流程绑定与 SLA 尚未消费域配置。

## QA-0388 — 审批策略硬失败被吞成半完成工单 / override 形状变化时 overridden 漏报（P1，QA-0386 合并前复核 findings）

- **状态**：FIXED（待 PR 人工审查；V7.13 r156，基准 `origin/main@95cdbdf3a`，已含 #375/#386；未合并、未部署）。
- **来源**：PR #386 的 codex review 两个未解决 findings（P1 `approval_required=true` 且无流程时 `CreateTicket` 吞掉 `TriggerApproval` 错误；P2 标量替换对象时 `overridden` 误报）。本轮独立复核确认两者均成立。
- **严重程度**：P1（配置要求必须审批却无流程时，工单已落库且通知已入箱，审批链路静默缺失，仅一条 `Warnw`；管理员看到的 `overridden` 字段与真实覆盖语义不一致）。
- **影响范围**：`itsm-backend/internal/services/ticket_service.go`（`CreateTicket`）、`itsm-backend/internal/services/approval_service.go`（`TriggerApproval`/`evaluateApprovalConfigPolicy`）、`itsm-backend/internal/services/config_inheritance_service.go`（`GetEffectiveConfig` 的 override 分支）。
- **复现**：① 全局与租户级 `approval_workflow/incident` 配置 `approval_required=true`，不建任何审批流程，调用 `TicketService.CreateTicket` → 修复前返回 200 且库里有工单、无审批记录；② 全局 override 配 `{"sla":{"resolution":60,"response":30}}`，部门 override 配 `{"sla":0}`，查询 `/domain-configs/effective` → 修复前 `fieldSources["sla"].overridden=false`。判别性测试见下，修复前精确红。
- **根因**：① `TriggerApproval` 新增 `require_without_workflow` 错误路径后，`CreateTicket` 沿用的存量 `Warnw` 吞错模式未跟进；且审批触发位于 `runCreateTicketTx` 事务提交之后，即便把错误上抛也会留下半完成工单。② override 分支用 `oldLeaves[fieldPath]` 精确键判 `hadParentValue`，而 extend 分支用 `configFieldConflicts`（含前缀匹配）；标量替换对象/对象替换标量是前缀形状冲突，override 分支漏报。
- **修复**：① 新增哨兵 `ErrApprovalRequiredWithoutWorkflow` 并让 `TriggerApproval` 以 `%w` 包装；新增只读 `PreflightApprovalRequirement`，复用 `evaluateApprovalConfigPolicy` + `resolveApprovalWorkflow`（作用域仍只取认证租户与库内业务对象），在事务前 fail-closed 返回明确业务错误；`TriggerApproval` 调用处对哨兵做竞态兜底（`Errorw` + 明确错误），其余瞬时失败仍按既有策略告警。预检不写审计，避免伪造决策记录。② override 分支改用 `configFieldConflicts`，与 extend 判定一致。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端 / Swagger 变更；零新增 `internal/services` 文件（C.6.4 棘轮不变）。
- **回归用例**：`handlers/bpmn/domain_config_contract_test.go` 新增 `_OverrideScalarReplacesObjectMarksOverridden`、`_OverrideObjectReplacesScalarMarksOverridden`；`internal/services/approval_service_test.go` 新增 `TestTicketCreation_RequireWithoutWorkflowFailsBeforePersisting`（含「预检失败库内 0 工单」事务边界断言）、`TestApprovalPolicy_RequireWithoutWorkflowErrorIsSentinel`。
- **验收证据**：修复前 4/4 精确红；修复后 4/4 绿；反向验证（中和 override 判定 / `if false &&` 中和预检 / 去掉哨兵包装，均保持可编译）4/4 精确红，`cp`+`cmp` 逐字恢复后二次正向 `go test ./handlers/bpmn ./internal/services -count=1` 全 PASS；vet/build/gofumpt 净。
- **未闭合**：真实 PostgreSQL 集成、Playwright E2E、场景 A–L 未执行（无 PG DSN / 部署授权，明确 NOT_RUN，不以 enttest SQLite 冒充）；`approval_workflow` 仍只消费 `approval_required`。

## QA-0389 — 审批链写路径 TOCTOU 跨租越权（P1，V7.16 r157 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@f8a0a40b7`；未合并、未部署）。
- **来源**：本轮九方向审计，按「同一业务动作的多条路径必须对称」横切写路径时发现；与 QA-0384（group 域写路径 TOCTOU，在途 #374）**同根因模式、不同文件**，`approval_chain_service.go` 未被 #374 或任何会话认领，为干净未认领缺陷。
- **严重程度**：P1（跨租户写越权，租户隔离红线；审批链控制审批流转，篡改可致审批绕过或被挟持）。
- **影响范围**：`itsm-backend/internal/services/approval_chain_service.go` 的 `UpdateApprovalChain` / `DeleteApprovalChain`；真实入口 `handlers/approval_chain/handler.go:150`（PUT）、`:172`（DELETE）。
- **复现**：用 `baseent.Interceptor` 拦截 `ApprovalChainQuery`，在 `Only`/`Exist` 命中目标行后把该审批链搬到他租，模拟读校验与主键写之间的 TOCTOU 窗口；修复前 `UpdateApprovalChain`/`DeleteApprovalChain` 均返回 nil（越权成功），`TestUpdateApprovalChainWriteCarriesTenantScope` / `TestDeleteApprovalChainWriteCarriesTenantScope` 精确红（「error expected but got nil」，拦截器真实 fired）。
- **根因**：`Only`/`Exist` 带 `TenantIDEQ(tenantID)` 读校验通过，但后续 `UpdateOneID(id)` / `DeleteOneID(id)` 无租户谓词；两步之间行归属可变（跨租重装 / 历史脏数据 / 并发写），使本租请求改写/删除他租审批链且 API 返回 200。
- **修复**：`UpdateOneID(id)` / `DeleteOneID(id)` 均叠加 `Where(approvalchain.TenantIDEQ(tenantID))`；`ent.IsNotFound` 与读校验同口径返回「审批链不存在」（不泄漏存在性）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增 `internal/services` 文件（C.6.4 棘轮不变）。
- **验收证据**：红前置 2/2 FAIL → 绿后置 2/2 PASS；两路反向验证（中和写谓词为恒真 `approvalchain.IDGT(0)` 保持可编译）各自精确红、另一条仍绿（判别力独立），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0；`go test ./internal/services -run ApprovalChain` PASS、`./internal/layering` PASS、vet/gofmt 净、`gate-at-head` 0 FAIL/0 WARN（388/71/173 基线一致）。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无 DSN / 部署授权，明确 NOT_RUN）；QA-0384/#374 仍待人工审批合并（唯一交付瓶颈为审批非缺功能）。

## QA-0390 — 审批工作流删除写路径 TOCTOU 跨租越权（P1，V7.17 r158 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@1a5931c9e`；未合并、未部署）。
- **来源**：本轮九方向审计，按「同一业务动作的多条路径必须对称」横切写路径时发现；与 QA-0384（group）/ QA-0389（approval_chain）**同根因模式、不同文件**，`approval_service.go` 未被任何在途 PR 或会话认领，为干净未认领缺陷。
- **严重程度**：P1（跨租户写越权，租户隔离红线；审批工作流控制工单审批流转，删除可致审批流程被破坏/绕过）。
- **影响范围**：`itsm-backend/internal/services/approval_service.go` 的 `DeleteWorkflow`；真实入口 `handlers/approval/routes.go:109`（`DELETE /api/v1/approval-workflows/:id`），经 `router/ticket_routes.go:218/228` 装配并带 `RequirePermission("approval","write")`。
- **复现**：用 `baseent.Interceptor` 拦截 `ApprovalWorkflowQuery`，在 `Only` 命中目标行后把该工作流搬到他租，模拟租户读校验与主键删除之间的 TOCTOU 窗口；修复前 `DeleteWorkflow` 返回 nil（他租工作流被本租请求删除），`TestDeleteApprovalWorkflowWriteCarriesTenantScope` 精确红（「error expected but got nil」，拦截器真实 fired）。
- **根因**：`Query().Where(IDEQ, TenantIDEQ).Only(ctx)` 读校验通过，但后续 `DeleteOneID(id)` 无租户谓词；两步之间行归属可变（跨租重装 / 历史脏数据 / 并发写），使本租请求删除他租审批工作流且 API 返回 200。同文件的 `UpdateWorkflow` 已用 `Update().Where(IDEQ, TenantIDEQ)` 收窄，唯独 Delete 遗漏（同类操作不对称）。
- **修复**：`DeleteOneID(id)` 叠加 `Where(approvalworkflow.TenantIDEQ(tenantID))`；`ent.IsNotFound` 与读校验同口径返回「workflow not found」（不泄漏存在性）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增 `internal/services` 文件（C.6.4 棘轮不变）。
- **回归用例**：`internal/services/approval_service_test.go` 并入既有文件（不新建 `_test.go`）：`TestDeleteApprovalWorkflowWriteCarriesTenantScope`（TOCTOU 越权）、`TestDeleteApprovalWorkflowSameTenantStillDeletes`（正向不误伤）、`TestDeleteApprovalWorkflowCrossTenantDenied`（跨租直删拒绝）。
- **验收证据**：红前置 1/1 FAIL（精确红）+ 对照 2/2 PASS → 绿后置 3/3 PASS；反向验证（中和写谓词为恒真 `approvalworkflow.IDGT(0)` 保持可编译）TOCTOU 用例精确红、对照仍绿，`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0；域回归、vet/gofmt、门禁、C.9、敏感扫描见本轮审计 §49。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无 DSN / 部署授权，明确 NOT_RUN）；QA-0384/#374 等历史安全修复仍待人工审批合并（唯一交付瓶颈为审批非缺功能）。

## QA-0391 — CMDB CI 标签/关联边写路径 TOCTOU 跨租越权（P1，V8.0 r159 · 用户确认启动）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@1a5931c9e`；未合并、未部署）。
- **来源**：V8.0 专项第一轮（用户 2026-12-22 确认「是的」启动）。首选切片（knowledge_service/user_service 横切）核验为**全部已收窄**（如实记录未命中），按同族判据横切扩大到 CMDB 域后命中。与 QA-0384(group)/QA-0389(approval_chain)/QA-0390(approval_workflow) 同根因不同文件。
- **严重程度**：P1（跨租户边注入，租户隔离红线）。
- **影响范围**（三个真实写点，均有生产 HTTP 入口）：
  1. `internal/services/configuration_item_service.go` `AddTagsToCI`（挂标签边）：入口 `POST /api/v1/cmdb/cis/:id/tags`（`cmdb write`）。
  2. 同文件 `RemoveTagsFromCI`（摘标签边）：入口 `DELETE /api/v1/cmdb/cis/:id/tags`。
  3. `internal/services/ticketassociationservice.go` `SetConfigurationItems` 清旧边：入口 `POST /api/v1/alerts/sources/:source/ingest`（`alert write`）→ alertpromotion promoter → 工单 CI 关联重建。
- **复现**：`baseent.Interceptor` 拦截 `ConfigurationItemQuery`，读校验命中后把 CI 搬到他租；修复前三条路径均成功（`Tags added to CI successfully` 日志 + err==nil），本租请求把标签/工单关联写进他租 CI。`TestAddTagsToCIWriteCarriesTenantScope` / `TestSetConfigurationItemsClearEdgeCarriesTenantScope` 精确红。
- **根因**：三处均「先租户谓词读校验（First/All）→ 裸 `UpdateOneID` 边写」。读校验与写入之间行归属可变（跨租重装/历史脏数据/并发写）时越权。`ticketassociationservice.go` 同文件 393 行 `linkUpdateMutation` 注释已明文要求写路径钉租户谓词——清旧边恰好违反同文件自身规范（同类操作不对称强遗漏信号）。
- **修复**：三处写叠加 `Where(configurationitem.TenantIDEQ(...))`，`ent.IsNotFound` 与读校验同口径返回 not-found（不泄漏存在性）。零 schema/迁移/路由/权限码/API 契约/前端变更；零新增 `internal/services` 文件。
- **回归用例**：并入既有测试文件（不新建 `_test.go`，C.6.4 棘轮不变）——`configuration_item_lifecycle_test.go` 3 条（TOCTOU + 同租正向 + 跨租拒绝）、`ticketassociationservice_test.go` 1 条（清边 TOCTOU）。
- **验收证据**：红前置 2 条 TOCTOU 精确红 + 对照 2 条绿 → 绿后置 4/4 PASS → 反向验证（中和为恒真 `configurationitem.IDGT(0)` 保持可编译）TOCTOU 精确红 → `cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0；全量 `internal/services` 套件、vet/gofmt、门禁见审计 §50。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无部署授权，标 BLOCKED/NOT_RUN）；#390 及历史安全 PR 仍待人工审批（瓶颈仍是审批非缺功能）。

## QA-0392 — SSO 提供方写路径 TOCTOU 跨租越权 / OIDC 登录劫持（P1 安全红线，V8.1 r161 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@1a5931c9e`；未合并、未部署）。
- **来源**：本轮九方向审计 + 独立审计代理交叉复核。按「同一业务动作的多条路径必须对称」横切 handlers 域写路径时发现；与 QA-0384(group)/QA-0389(approval_chain)/QA-0390(approval_workflow)/QA-0391(CI 边) 同根因模式、不同文件，`sso_provider_admin.go` 未被任何在途 PR 或活跃会话认领，为干净未认领缺陷。
- **严重程度**：P1 安全红线（跨租户写越权 + 身份系统接管面，危害等同 P0）。
- **影响范围**：`itsm-backend/handlers/auth/sso_provider_admin.go` 的 `UpdateProvider` / `DeleteProvider`；真实入口 `router/sso_routes.go:51-52`（`RequirePermission("sso","write")`）→ `handlers/auth/sso_handler.go:286-298/318-330`。
- **复现**：用 `baseent.Interceptor` 拦截 `SSOProviderQuery`，在 `Only` 命中目标行后把该 provider 搬到他租，模拟读校验与主键写之间的 TOCTOU 窗口；修复前 `UpdateProvider`/`DeleteProvider` 均返回 nil（越权成功），`TestSSOUpdateProviderWriteCarriesTenantScope` / `TestSSODeleteProviderWriteCarriesTenantScope` 精确红（「error expected but got nil」，拦截器真实 fired）。
- **根因**：`Query().Where(TenantIDEQ).Only` 读校验通过，但后续 `UpdateOneID(provider.ID)` / `DeleteOneID(provider.ID)` 及 `SSOIdentity.Delete(ProviderID)` 无租户谓词；两步之间行归属可变（跨租重装 / 历史脏数据 / 并发写），使本租请求改写/删除他租 SSO 提供方且 API 返回 200。issuer / client_secret 被改写等于劫持他租 OIDC 登录实现账号接管。
- **修复**：`UpdateOneID` 叠加 `Where(ssoprovider.TenantIDEQ(tenantID))`；`DeleteProvider` 事务内 `SSOIdentity.Delete()` 与 `SSOProvider.DeleteOneID()` 均叠加租户谓词；`ent.IsNotFound` 与读校验同口径返回「提供方不存在」（不泄漏存在性）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增 `internal/services` 文件（C.6.4 棘轮不变）。
- **验收证据**：红前置 2/2 FAIL → 绿后置 4/4 PASS；两路反向验证（中和写谓词为恒真 `IDGT(0)` 保持可编译）各自精确红、另一条仍绿（判别力独立），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0；`go test ./handlers/auth -count=1` PASS（4.075s）、`./internal/layering` PASS（3.585s）、vet/gofmt/diff-check 净。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无 DSN / 部署授权，明确 NOT_RUN）；另 5 组同族 P1（知识文章 / 资产 / CMDB 保存视图 / 变更 PIR / OnCall）留待后续切片；#390/#391/#374/#373/#372 待人工审批合并（唯一交付瓶颈为审批非缺功能）。

## QA-0393 — 通知偏好写路径 TOCTOU 跨租越权（P1，V8.2 r162 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@4298ec203`；未合并、未部署）。
- **来源**：本轮全量审计，`go run ./cmd/tenant-write-audit` 报出的唯一「基线外新增」无租户谓词真实写点（另一条 `root_cause_analysis_service.go:379` 为同事务刚建行回填编号的误报，已排除）。r161 声称遗留的 5 组候选（知识文章/资产/CMDB 保存视图/变更 PIR/OnCall）本轮回源码逐一核验全部安全（多为基于已读实体的写），如实记录不虚构。`preference_service.go` 未被任何在途 PR 或活跃会话认领，为干净未认领缺陷。
- **严重程度**：P1（跨租户写越权，租户隔离红线；危害低于 SSO 账号接管但同属该类）。
- **影响范围**：`itsm-backend/handlers/notification/preference_service.go` 的 `createOrUpdatePreferenceWithClient` 更新分支；真实入口 `router/common_system_routes.go:214` `POST /api/v1/notification-preferences`（`RequirePermission("notification","create")`），单条与批量共用同一实现。
- **复现**：用 `baseent.Interceptor` 拦截 `NotificationPreferenceQuery`，在 Only 命中目标行后把该偏好搬到他租，模拟读校验与主键写之间的 TOCTOU 窗口；修复前 `CreateOrUpdatePreference` 返回 nil（越权成功、HTTP 200），`TestCreateOrUpdatePreferenceWriteCarriesTenantScope` 精确红（「error expected but got nil」，拦截器真实 fired）。
- **根因**：`Where(UserID+TenantID+EventType).Only` 读校验通过，但后续 `UpdateOneID(existing.ID)` 无租户谓词；两步之间行归属可变（跨租重装 / 历史脏边 / 并发写），使本租请求改写他租用户通知偏好且 API 返回 200。强遗漏信号=同函数读校验带 TenantID，同文件 `DeletePreference`/`ResetToDefaults` 均带 `Where(TenantID)`，唯独此处裸写。
- **修复**：`UpdateOneID(existing.ID)` 叠加 `Where(TenantID(tenantID), UserID(userID))`；`ent.IsNotFound` 与读校验同口径返回「通知偏好不存在」（不泄漏存在性）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **验收证据**：红前置 1/1 FAIL → 绿后置 2/2 PASS；反向验证（中和写谓词为恒真 `IDGT(0)` 保持可编译）TOCTOU 用例精确红、同租对照仍绿（判别力独立），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0；`go test ./handlers/notification -count=1` PASS（1.143s）、`./internal/layering` PASS（3.574s）、gofumpt/vet 净。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无 DSN / 部署授权，明确 NOT_RUN）；#391/#390/#374/#373/#372 及本轮新 PR 待人工审批合并（唯一交付瓶颈为审批非缺功能）。

## QA-0394 — 知识文章发布写路径 TOCTOU 跨租越权 / 线上版本指针劫持（P1 安全红线，V8.3 r163 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@695f81061`；未合并、未部署）。
- **来源**：r161 §51 遗留候选①，r162 §52 曾以「`s.repo.Update(ctx, a)` 基于已读实体」排除——该理由只核验了在线更新（PUT）路径，遗漏了真正的发布指针路径 `publishWithPointerTx`。本轮按「同一业务动作的多条路径必须对称」横切 `repository_impl.go` 全部写函数时命中：同文件 `unpublishWithPointerTx`/`updateTx`/`TransitionReview`/`MarkReviewed`/`Delete` 均带租户谓词，唯独 `publishWithPointerTx` 裸写。与 QA-0392(SSO)/QA-0393(通知偏好) 同根因不同文件，未被任何在途 PR 或活跃会话认领。
- **严重程度**：P1 安全红线（跨租写越权 + RAG 可见面污染 + 线上版本身份劫持）。
- **影响范围**：`itsm-backend/handlers/knowledge/repository_impl.go` 的 `publishWithPointerTx`；真实入口 `router/knowledge_routes.go:23`（`POST /knowledge/articles/:id/publish`，`RequirePermission("knowledge","write")`）→ `service.SetArticlePublished` → `setPublishedWithVectorOutbox`/`repo.PublishWithPointer`。
- **复现**：用 `baseent.Interceptor` 拦截 `KnowledgeArticleQuery`，在 `Only` 命中目标行后把文章搬到他租，模拟读校验与主键写之间的 TOCTOU 窗口；修复前 `publishWithPointerTx` 返回 nil（裸 `UpdateOneID(id)` 改写他租行的 `is_published`/`published_version` 且 API 200），`TestPublishWriteCarriesTenantScope` 精确红（「error expected but got nil」，`takeover.fired` 真实命中）。
- **根因**：`Query().Where(ID, TenantID, DeletedAtIsNil).Only` 读校验通过后，`UpdateOneID(id)` 无租户谓词；两步之间行归属可变（跨租重装 / 历史脏数据 / 并发写），本租请求即改写他租文章的发布状态与线上版本指针。他租知识被发布进 RAG 可见面 = 内容注入；`published_version` 被改写 = 审计「线上是哪一版」失真。
- **修复**：`UpdateOneID(id)` 叠加 `Where(knowledgearticle.TenantID(tenantID), knowledgearticle.DeletedAtIsNil())`（与读校验完全同口径）；`ent.IsNotFound` 与 `Only` 的 `NotFoundError` 同类型同口径，404 语义一致不泄漏存在性。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增测试文件（并入既有 `published_version_pointer_test.go`，C.6.4 棘轮不变）。
- **验收证据**：红前置 1/1 FAIL（精确红，拦截器 fired，同租对照 PASS）→ 绿后置 2/2 PASS → 反向中和 `IDGT(0)` 精确红/同租对照绿 → `cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0、二次正向 PASS；`go test ./handlers/knowledge -count=1` PASS（2.642s）、`./internal/layering` PASS、gofumpt/vet/format/diff-check 净。
- **测试方法判据**：`repo.PublishWithPointer`/`setPublishedWithVectorOutbox` 均在事务内，interceptor 搬运用根 client 会撞 SQLite 事务锁（首轮假红在「拦截器自身失败」）；改直调非事务核心 `publishWithPointerTx(ctx, client, …)` 后得到有效红。TOCTOU 靶子与是否开事务无关；事务路径由 `TestPublishSameTenantStillWorks` 覆盖。
- **未闭合**：真实 PostgreSQL 并发复验与 Playwright E2E 未执行（无 DSN / 部署授权，明确 NOT_RUN）；另 4 组 r161 遗留候选（资产 / CMDB 保存视图 / 变更 PIR / OnCall）留待后续，须回源码逐条核验 r162 排除理由；在途 5 PR 待人工审批合并。

## QA-0404 — 前端生产依赖 es-toolkit 高危代码注入阻断 NPM Security Audit（P0 供应链交付门禁，V8.12 r173 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@299a5e9ab`；未合并、未部署）。
- **来源**：本轮全量审计 `main` HEAD check-runs 与 `NPM Security Audit` 实际日志（`.github/workflows/security.yml:149-167`）。时间驱动的新披露 CVE，非本轮代码提交引入；与在途 #399（Trivy Gate / `http-cache-semantics@4.2.0`）同属供应链门禁红，但不同包、不同锁文件、互不冲突。
- **严重程度**：P0 商业交付供应链阻断（HIGH 代码注入 + 每条在途 PR 的安全审计门禁失败）。
- **影响范围**：`itsm-frontend/package-lock.json` 的 `node_modules/es-toolkit@1.45.1`（经 `@ant-design/charts` 等 `^1.39.3` 传递引入，生产依赖）；`npm audit --omit=dev --audit-level=high` 报 `es-toolkit >=1.26.0 <1.53.1` HIGH / GHSA-mc5p-3gj7-h877（`compat` `template` 将攻击者可控的 options 编译为可执行源码，三处注入点）。
- **复现**：`cd itsm-frontend && npm audit --registry=https://registry.npmjs.org --omit=dev --audit-level=high` 退出码 1，报告明确指向 `es-toolkit@1.45.1`。
- **修复**：仅锁文件 3 行（version / resolved / integrity）升级到 `1.53.1`（满足原 `^1.39.3` 范围，`package.json` 零变更）；npmmirror 与 npmjs 官方源 integrity 一致（sha512-VhMc6IXme…）。
- **验收证据**：`npm audit --omit=dev --audit-level=high` 退出码 0（剩 3 个 moderate，非 high）；`npm ci --legacy-peer-deps` 退出码 0 且解析 `es-toolkit@1.53.1`；`npm run type-check`、`npm run lint:antd` 均 0；前端全量 jest 与门禁结果见 audit §54.5。
- **未闭合**：`next <=15.5.28`、`semver`、`terser` 的 3 个 moderate 暂不处理（非 high、需主版本/上游升级评估）；main 的 Trivy Gate 修复在途 #399；真实部署与 Playwright E2E 需人工授权，明确 NOT_RUN。

## QA-0411 — CLI 锁文件 es-toolkit 高危代码注入阻断 Trivy Gate（P0 供应链交付门禁，V8.19 r179 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@64b493f1b`；未合并、未部署）。
- **来源**：#400 只升级了 `itsm-frontend/package-lock.json` 的 `es-toolkit`，main HEAD `Trivy Gate (High and Critical)` 仍真实 FAIL（job `158346056834`），日志指向 `es-toolkit 1.45.1 / CVE-2026-144776 / HIGH`；全仓仅剩 `itsm-cli/package-lock.json` 未修。
- **严重程度**：P0 商业交付供应链阻断（HIGH 代码注入 + main 与全部 PR 的 Trivy Gate 红灯）。
- **影响范围**：`itsm-cli/package-lock.json:310-313` `node_modules/es-toolkit@1.45.1`；`.github/workflows/security.yml:95-109` 以 `scan-type: fs`、`scan-ref: '.'` 扫描全仓锁文件，`compat.template` 会把攻击者可控 options 编译为可执行源码（GHSA-mc5p-3gj7-h877）。
- **复现**：`cd itsm-cli && npm audit --registry=https://registry.npmjs.org --omit=dev --audit-level=high` 退出码 1，报 `es-toolkit >=1.26.0 <1.53.1` HIGH；CI Trivy Gate 同步 `Total: 1 (HIGH: 1, CRITICAL: 0)`。
- **修复**：仅锁文件 3 行（version / resolved / integrity）升级到 `1.53.1`（满足上游 `^1.39.10`，package.json 零变更）；npmmirror 与 npmjs 官方源 integrity 一致。
- **验收证据**：`npm audit --omit=dev --audit-level=high` 退出码 0（`found 0 vulnerabilities`）；`npm ci --legacy-peer-deps --no-audit --ignore-scripts` 解析 `1.53.1`；`npm run typecheck`、`npm run build` 净；`npm test` 108/108 PASS；零 schema/迁移/业务代码变更。
- **未闭合**：PR #402 head（`ff3e2183e`）`Security Scan` run `51263716907` 实读 `Trivy Gate (High and Critical)` = **success**（红→绿实证）；真实部署与 Playwright E2E 需人工授权，明确 NOT_RUN。

## QA-0412 — 内置 BPMN 模板 service task 动作与 handler 支持集不一致且 lint 放行导致运行期死信（P0 商业流程闭环，V8.5 r165 · 自动化触发）

- **状态**：FIXED（待 PR 人工审查；基准 `origin/main@9961890a6`；未合并、未部署）。
- **来源**：本轮九方向审计的「工单与工作流状态机」方向，逐条比对 `internal/bpmntemplates/bpmn/*.bpmn` 的 service task `action` 与 `service/bpmn/*_handler.go` 的 `switch` 支持集及 `BPMNLintService` 规则组 7；未与任何在途 PR 或活跃会话认领冲突（账本 `2026-12-22-r165-bpmn-action`）。
- **严重程度**：P0（商业交付流程闭环；内置事件/工单派单模板部署成功但服务节点执行必败，重试 8 次进 `dead_letter`，且部署期 lint 与门禁全部为绿，问题到生产执行才暴露）。
- **影响范围**：
  - `itsm-backend/internal/bpmntemplates/bpmn/incident_emergency_flow_cn.bpmn`：`auto_assign` / `escalate_to_l2` / `escalate_to_l3` / `major_incident_escalate` 四个 `incident_task` 动作均不在 `incident_handler` 支持集（`assign_incident` / `escalate_incident` 等）。
  - `itsm-backend/internal/bpmntemplates/bpmn/ticket_assignment_flow.bpmn`：`auto_assign`、`notify_assignee` / `sla_warning` 三个 `ticket_task` 动作均不在 `ticket_handler` 支持集（`assign` / `notify_handler` 等）；`Gateway_AssignResult` / `Gateway_SLA` 缺 `default` 分支，default 流还带条件表达式；`assignTicket` 成功未输出网关判据变量导致悬挂到手动分支；通知节点缺省无文案。
  - `itsm-backend/internal/services/bpmn_lint_service.go:285` 规则组 7 只校验 action 非空，不校验是否在 handler 支持集；`notification_task`/`webhook_task` 未知 action 在 `default` 静默降级（分别执行 in-app 通知 / 调 webhook）伪造成功；`service_request_task`/`notification_task`/`webhook_task` 的 `Validate` 恒返回 nil。
- **根因**：lint 维护了一份独立的 service_task_type 名单（只判非空），handler 各自维护 `switch` 动作集，模板作者凭直觉写动作名；三方无唯一事实源，模板可部署但运行期必进 default 分支。跨网关缺 default + 缺判据变量是同一模板集成测试缺口。
- **修复**：`service/bpmn/service_task_action.go` 导出唯一白名单 `SupportedServiceTaskActions()` / `IsActionBasedServiceTaskType()`（覆盖六个 action-based handler），lint 与 handler 的 `Validate`/`Execute` 错误信息共用；lint 未知 action 报 error，`generic_task` 声明非空 action 报 warning；三个 handler 补 `Validate` 与显式报错 default；修正两个模板动作与网关并升 patch 版本 `2.0.1`/`1.0.1`；`assignTicket` 输出 `assign_success=true`，通知缺省生成默认文案；更新嵌入式模板摘要锚点。零 Schema / Migration / Seed / 路由 / 权限码 / API 契约 / 前端变更。
- **回归用例**：`internal/services/bpmn_service_task_action_test.go`（未知动作 error、generic_task warning、21 个内置模板动作均受支持）；`service/bpmn/unknown_action_test.go`（notification/webhook 未知动作报错、白名单与 handler 一致）；`service/bpmn/ticket_handler_test.go`（`assign_success` 输出）；`service/bpmn/ticket_handler_notify_test.go`（缺省通知文案）。
- **验收证据**：红前置确认修复前 21 模板 lint 0 error；绿后置定向 + 全包 `./service/bpmn`、`./internal/services`、`./internal/layering` 全 PASS；反向中和 lint 动作判定与 `assign_success` 输出各精确红后 `cp`+`cmp` BYTE_IDENTICAL 恢复并复跑 PASS；vet / build / diff-check 净。
- **未闭合**：`service/bpmn/generic_handler.go` 忽略 action 恒成功使 29 个内置 `generic_task` 节点（部署/建变更/建知识/开权限/通知等）空转——已登记为下轮 QA-0413，本轮仅暴露 warning 不冒充已实现；真实 PG / Playwright E2E 与部署未执行（无 DSN / 授权，明确 NOT_RUN）。
## QA-0413 — BPMN generic_task 忽略 action 且恒返回成功（P1 流程/业务一致性，V8.6 r166 · 专项 · 基准 `origin/main@9961890a6`）

- **状态**：FIXED（待 PR 人工审查；未合并、未部署）。
- **严重程度**：P1（流程状态与业务状态系统性不一致；30 个内置模板节点可在无任何业务副作用时推进流程，且无租户/幂等/审计校验；部署类/通知类动作静默「成功」可能误导运维）。
- **影响范围**：`itsm-backend/service/bpmn/generic_handler.go`（`GenericServiceTaskHandler.Execute/Validate`）；21 个内置模板 30 个 `generic_task` 节点（盘点表见 `docs/audit/product-audit.md` §62.1）；`itsm-backend/internal/services/bpmn_lint_service.go` 未把 `generic_task` 纳入 action 必填 error 集合，`cloud_security_scan_flow.bpmn` 的 `Task_AutoScan` 缺 action 仍过部署门禁。
- **根因**：`Execute` 只读 `variables["operation"]`、恒返回 `Success:true` 并透传全部输入变量为 `OutputVars`；`Validate` 恒 nil；无 action 白名单、无真实执行器、无参数/租户校验、无结构化结果验证。
- **修复**：建立 `genericTaskActions` 注册表与 `Validate/Execute` 契约；缺 action/未知/未实现 action 显式拒绝且不推进流程；`Validate` 校验 action 白名单与 `completion_note`/`request_id` 类型；首个纵向切片 `complete_service` 复用 `ResolveTenantID`、租户隔离 SR 查询、`writableSRUpdateFor`（租户谓词 + 终态 `StatusNotIn(rejected/delivered/cancelled)` + `AddVersion(1)` CAS）写 `delivered/completed_at/completion_note`，返回结构化输出 `service_request_id/status/completed/idempotent`；`delivered` 重放幂等不改写版本/时间/备注，`delivered` 缺 `completed_at` 失败关闭，`cancelled/rejected` 拒绝复活；lint 将 `generic_task` 缺 action 纳入 error、未实现 action 报 warning；模板 `cloud_security_scan_flow.bpmn` 补显式 action 并升 `versionTag 1.0→1.1` 同步模板摘要锚点。零 schema/迁移/路由/权限码/API 契约/前端变更。
- **验收证据**：反向中和旧 handler → `go test ./service/bpmn -run TestGenericHandler_ -count=1` **FAIL 7/7** 顶层（精确红：静默成功、不写库、透传输入、无结构化输出等），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL；修复后 **PASS 7/7** 顶层（13 子用例）+ 2 个 BPMN 端到端 + `TestBPMNLint_ServiceTaskMissingActionIsError`/`TestBuiltinTemplates_Gate` PASS；受影响包全量 `go test ./service/bpmn ./internal/services ./internal/layering -count=1` PASS（7.781s / 115.764s / 4.072s）；`go build ./...` + `go vet` PASS；`gofmt`/`git diff --check` 净；产品/文档/静态门禁见本轮交付摘要。
- **未闭合**：其余 29 个 `generic_task` action 未实现（现均显式拒绝，不伪造成功），需后续按 B（通知/知识/工具）→ D（发布/交付外部适配器+HITL+幂等审计）分片补齐；`cloud_security_scan` 缺真实扫描 worker；真实 PostgreSQL 并发/回放与浏览器 E2E、外部系统集成 **BLOCKED / NOT_RUN**（无 DSN/部署授权/外部环境）。

## QA-0417 — 已终结工单因异步 workflow.start 迟到命令补建 running 实例与遗留待办（P0 异步业务一致性，V10.1 · 基准 `origin/main@d85f0fc19`）

- **状态**：FIXED（已合并 #418，`27e4e2b03`；未部署）。
- **来源**：`output/v10.1-production-acceptance-2026-12-25.md` §4 在隔离生产容器（基线 `71b16ce19`）两轮独立实测发现。PR #417 已修复同族 `service_request` 终态延迟起流并合入 `d85f0fc19`，但 `ticket` 分支未封闭；本轮回源码复核 `d85f0fc19` 确认缺陷仍在。
- **严重程度**：P0（业务状态与工作流实例分叉，产生不可消除的非法活跃待办）。
- **影响范围**：`itsm-backend/internal/services/workflow_start_command_handler.go` `Handle` 的 `case "ticket"`；生产链路 `internal/services/ticket_service.go:413`（建单同事务投 `workflow.start`）→ `commandbus` 异步 Worker → `WorkflowStartCommandHandler.Handle` → `TriggerProcess`。
- **复现**：`TestWorkflowStart_TicketTerminalStatusSkipsLateCommand` 在 `ticket_general_flow` 已部署的隔离租户中先建 `new` 状态工单与 `workflow.start` 命令，再将工单置 `closed`/`cancelled` 后消费命令；红前置 `closed` 即 FAIL（`Should be empty, but was [2 个 TriggerProcess 请求]`），命令重放产生重复起流。真实生产容器中工单 1 关闭于 `23:45:04.247`、实例 id=1 创建于 `23:45:07.220` 且 `running`（遗留 `Activity_Assign` 待办）。
- **根因**：`case "ticket"` 按租户+未删读取工单后直接解析流程并调用 `TriggerProcess`，未重验 `ticket_status` 是否已进入 `common.ticketStatusTransitions` 的终态（出边为空的 `closed`/`cancelled`）；建单与消费之间状态可变（TOCTOU），消费侧无终态闸。与 `case "problem"` 的 `if item.Status == "closed" { return nil }` 及 PR #417 对 `service_request` 的终态闸不对称。
- **修复**：在 `case "ticket"` 读取工单后按 `common.TicketStatusClosed` / `common.TicketStatusCancelled` 记录 `workflow start obsolete` 并 `return nil`；保留租户谓词、流程选路、幂等与正向起流语义。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **回归用例**：并入既有 `workflow_start_command_handler_ticket_test.go`（C.6.4 棘轮不新增测试文件）；覆盖 `closed`/`cancelled` 终态、重复消费幂等、跨租户命令拒绝、零 `ProcessTask` 副作用与非终态正向对照。
- **验收证据**：红前置精确红（2 个 TriggerProcess 请求）→ 绿后置 PASS → 反向中和（可编译 `case common.TicketStatusRejected:`）精确红 + `cp`+`cmp` BYTE_IDENTICAL 恢复；详见 `docs/quality/test-coverage-matrix.md` r1018 执行记录。
- **未闭合**：`incident` / `change` / `release` 聚合的同类终态迟到起流尚未逐一复现，记为观察风险；真实 PG 与生产容器黄金路径复验 NOT_RUN（本轮未获部署授权，不伪造）。

## QA-0418 — 普通变更申请人提交时自动完成风险评估（P0）

基线 `27e4e2b03`。#408 允许业务操作认领前置作业，#410 保留申请人推进路径，#412 将提交与签批分开，但提交和审批仍可直接推进评估。旧测试要求提交后评估任务为 completed。

普通变更提交时刷新独立评估候选人。评估人须为同租户活跃用户，具有变更审批权限且不是创建人。评估人从审批中心领取并完成评估，评审人从变更单审批。没有合格候选人时，管理员需为其他用户配置变更审批权限。起流命令尚未完成时禁止直接审批。问题登记、分类、调查保留原路径。

本轮只读盘点本地历史记录，无存量改写。历史已完成任务由业务负责人核对审计记录并决定是否复评。待主干复验，详见测试矩阵 QA-0418。

## QA-0419 — 业务终态与异步 workflow.start 并发提交仍补建流程实例（P0 异步业务一致性，V10.1 · 基准 `origin/main@afd48a573`）

- **状态**：FIXED（PR #420 已合并 `b9aac9df7`；未部署）。
- **严重程度**：P0（业务终态与流程实例分叉，产生非法活跃待办）。
- **影响范围**：`itsm-backend/internal/services/workflow_start_command_handler.go`（`WorkflowStartCommandHandler.Handle` → `TriggerProcess` / `CustomProcessEngine.StartProcessWithVersion`）；ticket / service_request / problem 三类业务终态。
- **复现**：`TestWorkflowStart_TerminalCommitDuringConsumption_BlockedAtInstanceCreation` 在真实 `enttest` + `ProcessTriggerService` + `CustomProcessEngine` + `WorkflowStartCommandHandler.Handle` 链路中，于消费侧读取 `new` 工单快照后由查询拦截器同步提交 `closed`；修复前 FAIL（`Should be zero, but was 1`，业务已关闭仍补建 1 条 `ProcessInstance`）。
- **根因**：终态闸只在 `Handle` 快速路径校验一次，而 `ProcessInstance.Create` 在另一事务内执行，两者之间缺少与实例创建同事务的权威终态重验（TOCTOU）。
- **修复**：抽出 `terminalBusinessStart` 作为唯一终态谓词（ticket `closed/cancelled`、service_request `delivered/cancelled/rejected`、problem `closed`）；在 `ProcessInstance.Create` 上挂事务级守卫 `registerTerminalWorkflowStartGuard`，仅拦截 `OpCreate` 并用事务内 client 重验终态，命中 `errTerminalBusinessWorkflow` 由 `Handle` 按过期命令幂等丢弃；`sync.Map` 按 `*ent.Client` 只注册一次。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **验收证据**：红前置 FAIL（1 条实例）→ 绿后置 PASS（零实例/零待办、非终态正向闭环、同步屏障并发、引擎内部回写不误拦）；反向中和可编译精确红 + `cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL`；既有 QA-0417 与路由回归 11 子例 PASS；包级 `go test ./internal/services ./internal/layering -count=1` PASS（111.708s / 3.930s）；静态与门禁 PASS；详见 `docs/quality/test-coverage-matrix.md` r103。
- **未闭合**：真实 PostgreSQL 下两事务并发锁序、生产容器浏览器验收 NOT_RUN；真实部署/发布 BLOCKED（无授权）。

## QA-0420 — incident / change / release 终态后迟到 workflow.start 仍补建流程实例（P0 异步业务一致性，V10.2 · 基准 `origin/main@b9aac9df7`）

- **状态**：FIXED（PR #421 已合并 `f6103a902`；未部署）。
- **严重程度**：P0（六域异步业务事务一致性缺口，终态记录仍可能出现 `running` 实例与遗留待办）。
- **影响范围**：`itsm-backend/internal/services/workflow_start_command_handler.go` 的 `terminalBusinessStart` 与 `registerTerminalWorkflowStartGuard`；`incident`（`closed`/`cancelled`）、`change`（`rejected`/`cancelled`/`closed`/`completed`/`rolled_back`）、`release`（`completed`/`cancelled`/`rolled_back`）终态。
- **复现**：`TestWorkflowStart_RemainingAggregatesTerminalStatusSkipsLateCommand` 在部署可执行 Start→End BPMN 的隔离租户中，消费 `incident status=closed` 的迟到 `workflow.start`；修复前 FAIL（`Should be zero, but was 1`，补建 1 条 `ProcessInstance`）。同步屏障用例在消费侧读后立即提交 `release completed`，修复前同样可补建实例。
- **根因**：#420 的单一终态谓词仅覆盖 ticket / service_request / problem，`incident` / `change` / `release` 在 `Handle` 快速路径与 `ProcessInstance.Create` 事务级守卫两处均被放行；三域均在创建同事务投递 `workflow.start`，延迟或并发消费可绕过终态。
- **修复**：仅扩展 `terminalBusinessStart` 单一谓词，按现有状态机终态补齐三域集合，所有查询保留 `TenantIDEQ`，事务级守卫自动继承；不新增机制。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更，零新增 `_test.go`。
- **验收证据**：红前置 FAIL（1 条实例）→ 绿后置 PASS（三域 10 个终态全部丢弃、重放幂等、跨租户拒绝、零遗留待办、三域非终态正向推进至 `completed`、并发同步屏障被拦截）；反向中和（三 case 改为 `*_disabled`）精确红 + `cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL`；包级 `go test ./internal/services ./internal/layering -count=1` PASS（103.365s / 3.959s）；静态/门禁 PASS；详见 `docs/quality/test-coverage-matrix.md` r104。
- **未闭合**：真实 PostgreSQL 三域并发事务锁序、生产容器浏览器验收 NOT_RUN；真实部署/发布 BLOCKED（无授权）。

## QA-0422 — incident_task 服务任务绕过事件状态机并复活终态事件（P0 流程闭环/业务一致性，V10.3 · 基准 `origin/main@f6103a902`）

- **状态**：FIXED（PR #422 已合并 `11f11ef4b`；未部署）。
- **来源**：P0「服务任务内置模板逐个验证真实业务后置条件」；复核内置 `incident_emergency_flow.bpmn` / `incident_emergency_flow_cn.bpmn` 的 `assign_incident` / `escalate_incident` 服务任务与 `service/bpmn/incident_handler.go` 全部 `incident_task` 动作。
- **严重程度**：P0（已关闭/已取消事件可被内置/已运行流程服务任务复活；非法状态迁移、跨租/停用处理人与并发静默覆盖会破坏业务事实）。
- **影响范围**：`itsm-backend/service/bpmn/incident_handler.go` 的 `assign_incident` / `escalate_incident` / `resolve_incident` / `close_incident` / `update_incident` / `acknowledge_incident` / `categorize_incident` 及公共读取/更新路径；新增回归 `itsm-backend/service/bpmn/incident_handler_transition_test.go`；变更分片 `.changes/unreleased/cl-20261225-d1aafcae.yaml`。
- **根因**：所有动作先按 ID 读取（未过滤软删除），随后用 `UpdateOneID().Save` 直接写状态/字段：未调用 `common.IsValidIncidentStatusTransition`，`closed`/`cancelled` 可被改写为 `assigned`/`escalated`/`resolved`/`closed`/`triaged`/`acknowledged`；`update_incident` 接受任意状态字符串并可绕过专用生命周期直接写 `resolved`/`closed` 或从 `resolved` 改状态；`assign_incident` 不校验处理人存在、同租户且启用；写入无条件、不递增 `version`，并发时静默覆盖。
- **修复**：新增 `getWritableIncidentByIDWithTenant`（租户 + 软删除 + 终态 `closed`/`cancelled` 拒绝）与 `validateIncidentStatusTransition` / `updateIncidentWithCAS`；所有状态写入统一走 `common.IsValidIncidentStatusTransition` / `common.StatusValueAllowed`；分配/升级/分类对非法目标迁移保留原状态（字段更新主后置条件仍生效，绝不改坏状态机）；升级级别必须严格递增且 `resolved` 禁止服务任务升级；通用更新禁止直接写 `resolved`/`closed`，也禁止绕过重新打开生命周期从 `resolved` 改状态；处理人校验同租户启用用户；写入带租户 + 软删 + `version` CAS 并递增版本；解决/关闭/确认对已处于目标状态做幂等 no-op，不改写时间戳和版本。
- **回归用例**：`TestIncidentServiceTask_TerminalIncidentIsNotWritable`（`closed`/`cancelled` 终态 × 8 类动作拒绝 + 零写入，`cancelled` 重复 close 拒绝、`closed` 重复 close 幂等）、`TestIncidentServiceTask_StatusMachineGuard`（非法迁移拒绝、合法迁移/版本递增/时间戳落库、非法附带迁移保留状态）、`TestIncidentServiceTask_AssignValidatesAssignee`（跨租/停用/不存在处理人拒绝）、`TestIncidentServiceTask_SoftDeletedIncidentRejected`（软删除拒绝）。
- **验收证据**：修复前 `GOFLAGS=-p=1 GOMAXPROCS=2 go test ./service/bpmn -run 'TestIncidentServiceTask_' -count=1` 红（终态动作未报错、非法状态被接受）；修复后 PASS；包级 `GOFLAGS=-p=1 GOMAXPROCS=2 go test ./service/bpmn -count=1` PASS（9.769s）；`go test ./internal/layering -count=1` PASS（7.176s）；`go build ./...`、`go vet ./service/bpmn`、`staticcheck ./service/bpmn` PASS；`gofmt`/`git diff --check` 净；C.9 validate PASS；PR #422 CI 全部通过（Go Security Scan 非必需 skipped，0 FAIL）；详见 `docs/quality/test-coverage-matrix.md` r105。
- **未闭合**：`change_task` 的 `notify_stakeholders` 假成功与变更状态机/CAS 缺口仍未处理（后续轮次）；真实 PostgreSQL 并发、浏览器 E2E、生产容器验收 NOT_RUN；正式部署/发布 BLOCKED（无授权）。

## QA-0421 — 生产后端将可选 LLM_API_KEY 误设为致命启动依赖（P1 开源可用性与能力申报，V11.0 RC · 基准 `origin/main@f6103a902`）

- **状态**：FIXED（PR #423 已合并 `67175919a`；未部署）。
- **影响范围**：`itsm-backend/internal/bootstrap/app.go`（`log.Fatalf("LLM API Key 未配置...")`）、`itsm-backend/router/router.go`（`SetLLMConfigured`）；`config.yaml` / `config.yaml.example` 注释。
- **复现与根因**：独立真实 PG17 + Redis 下以生产 env + 空 LLM key 启动 `f6103a902` 二进制，`EXIT_CODE=1`；可选 AI 增强凭据被当成核心 ITSM 启动硬约束，且占位符密钥/仅设 endpoint 时 `/api/v1/capabilities` 可能谎报已配置。
- **修复**：`llmStartupDegraded` 接真实启动点，生产未配置 LLM 记 Error 级降级说明并继续启动；`SetLLMConfigured` 收紧为 `!common.IsPlaceholderSecret(cfg.APIKey)`（local provider 看非空 endpoint），`ai.health.ok=false` 与 `degradedReason` 如实申报。
- **验收证据**：同隔离 PG17+Redis 绿后置核心 health/login/tickets/version 200、`/capabilities` 如实降级；反向重注入 `log.Fatalf` 精确 EXIT_CODE=1 + `cp`+`cmp` BYTE_IDENTICAL；bootstrap/router/layering PASS；详见 `output/v11.0-rc-delivery-readiness-2026-12-25.md`。
- **未闭合**：`67175919a` 完整生产容器镜像复验 NOT_RUN；正式部署/发布 BLOCKED（无授权）。

## QA-0423 — change_task 服务任务绕过变更状态机并跨租 TOCTOU 写入（P0 流程闭环/业务一致性，V11.0 RC · 基准 `origin/main@0fda1c467`）

- **状态**：FIXED（已合并 #426，`a329cb185`；未部署）。
- **来源**：QA-0422 台账「未闭合」明示 `change_task` 的变更状态机/CAS 缺口；本轮回源码复核 `itsm-backend/service/bpmn/change_handler.go` 确认缺陷仍在，且不与在途 PR #422/#424 或活跃认领冲突。
- **严重程度**：P0（已驳回/已取消/已关闭变更可被 BPMN 服务任务复活或改写；非法状态迁移破坏 ITIL 生命周期；读校验与裸主键写之间存在跨租 TOCTOU 窗口；软删除变更可被写回）。
- **影响范围**：`itsm-backend/service/bpmn/change_handler.go` 的 `update_change` / `approve_change` / `reject_change` / `schedule_change` / `implement_change` / `verify_change` / `close_change` / `assess_risk`；回归并入既有 `change_status_vocabulary_test.go`（零新增 `_test.go`，C.6.4 棘轮不变）；Changie 分片 `.changes/unreleased/cl-20261225-0423a1b2.yaml`。
- **根因**：`getChangeByIDWithTenant` 仅按 ID + TenantID 读（未过滤 `deleted_at`），所有写入用裸 `UpdateOneID(changeID).Save`，不调用 `dto.IsValidChangeStatusTransition` / `common.StatusValueAllowed`；不接受 `rejected`/`cancelled`/`closed` 终态约束；读校验后行迁往他租或状态并发漂移时静默跨租/覆盖写。
- **修复**：读路径叠加 `DeletedAtIsNil` 与租户正数校验；新增 `isTerminalChangeStatus`（对齐 `dto.ChangeBaseTransitions` 空出边）、`isArchivedChangeStatus`、`getWritableChangeByIDWithTenant`、`validateChangeStatusTransition`（状态机单一事实源 + CHECK 词表）与 `updateChangeWithCAS`（`Where(ID, TenantID, DeletedAtIsNil, StatusEQ(读时状态))`）；全部写动作统一经上述守卫；`approve_change` 对已处于 `pending`/`submitted` 做幂等 no-op。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **回归用例**：并入 `change_status_vocabulary_test.go`，覆盖 3 类终态 × 8 动作零写入、12 条非法迁移拒绝、10 条合法迁移正向、3 动作跨租 TOCTOU 拦截器、软删除拒绝，并校准原有 2 个用例的合法源状态（保留词表与 action→status 映射不变量）。
- **验收证据**：红前置原始生产代码跑判别用例 42 子例 FAIL（终态复活/非法迁移/TOCTOU/软删）→ 绿后置相关用例及 `./service/bpmn`、`./internal/layering` 全 PASS；三路可编译反向中和（终态判定 4 FAIL、状态机判定 13 FAIL、租户/软删 CAS 谓词 3 FAIL）逐次 `cp`+`cmp` BYTE_IDENTICAL 恢复；gofumpt / go vet / git diff --check / gate-at-head 0 FAIL 0 WARN / docs-gate 9/9 PASS；详见 `docs/quality/test-coverage-matrix.md` r106。
- **未闭合**：`change_task` 中 `notify_stakeholders` 仍只记日志未真实发通知（与 QA-0422 同族观察项，本轮未扩面伪修）；真实 PostgreSQL 并发、浏览器 E2E、生产容器验收 NOT_RUN；正式部署/发布 BLOCKED（无授权）。

## QA-0430 — PostgreSQL 迟到起流与任务完成、终止锁冲突（P0，CLOSED_VERIFIED · 修复 PR #424）

- **状态**：CLOSED_VERIFIED（2026-12-30 V18.2 台账真实性复核：修复代码、主干合并、真实 PostgreSQL 回归三者齐备）。
- 复现于 a329cb185 基线及 #424 原分支。普通终态查询可读到并发写入前的状态。另在终止锁住实例后，完成任务先写任务再更新实例，与取消待办形成死锁，PG17 实报 40P01。
- 事务级起流守卫锁定同租户业务行。完成任务及事务内置作业认领先锁同租户流程实例，再更新任务，等待后复核实例状态。正常完成与人工终止保持不同结果。
- 详细锁矩阵、边界和反向验证见 [V10.5 验收记录](v105-workflow-consistency.md)。V10.4 报告曾标 QA-0422，台账该号归事件任务 #422。
- **修复与主干合并**：`f1dfdf568`（完成任务前锁定同租户实例，避免与人工终止死锁），经 PR #424 合并为 `6d03bcb14`；`git merge-base --is-ancestor 6d03bcb14 origin/main` 核验在主干历史。核心改动：`internal/services/workflow_start_command_handler.go` 与 `bpmn_approval_bridge_service.go` 的终态重验改为 `SELECT … FOR UPDATE`。
- **回归测试**：真实 PostgreSQL 守卫 `itsm-backend/integration/v104_consistency_postgres_test.go::TestV104_P0A_TerminalCommitDuringWorkflowStartGuard_RealPG`（经 `scripts/ci/v104-consistency.sh` 接入 CI Test 作业），以 `pg_blocking_pids` 实证终结事务与起流事务在业务行上互斥。
- **真实 PostgreSQL 验收（2026-12-30 V18.2 复核）**：隔离库 `itsm_v104_v182_audit`（库名前缀 `itsm_v104_` 为守卫硬要求，不满足则 fail-closed 拒连），**23 个子场景全 PASS**——6 域（ticket/service_request/problem/incident/change/release）各覆盖 commit/rollback/start_first，ticket 额外覆盖 terminate_first/complete_first 两个死锁场景。

## QA-0432 — 备份恢复演练把恢复失败降级为警告并报告虚假 PASSED（P0 恢复能力真实性，V12.0 · 基准 `origin/main@7d6aa3012`）

- **状态**：FIXED（已合并 #430，`bf328f92d`；未部署）。
- **来源**：V12.0 专项 §19 指定优先核实「P0：备份恢复假成功」。基准 SHA `7d6aa3012` 即任务书给定的历史审查基线，说明该发现至今未被修复；台账中无同类条目（QA-0414 为 CMDB 类），`scripts/prod-restore-drill.sh` 与 `scripts/prod-backup.sh` 无活跃会话认领（`2026-12-12-restore-integrity-1` 账本已不存在，`2026-11-28-false-success-restore-4` 认领的是 `prod-post-deploy-verify.sh`）。
- **严重程度**：P0（备份是交付底线能力；恢复演练报 PASSED 会让运维在备份已损坏、恢复已中断的情况下得到虚假安全感，直接影响「数据可恢复」这一商业交付门禁项）。
- **影响范围**：`scripts/prod-restore-drill.sh`（恢复执行 + 断言 + PASS 判定）、`scripts/prod-backup.sh`（备份产物元数据）；新增 `scripts/prod-backup-lib.sh`（共享判定库）、`scripts/prod-restore-drill.test.sh`（判定层反向注入）、`scripts/prod-restore-drill.e2e.sh`（真实 PG 端到端反向注入）。
- **根因（四处独立缺陷）**：①恢复错误被显式降级——`docker exec ... psql -f /tmp/drill.sql > /dev/null 2>&1 || log_warn "restore emitted errors..."`，且 psql 未启用 `ON_ERROR_STOP`（默认遇错继续执行剩余语句并最终返回 0），任何 SQL 错误都不影响最终判定；②断言死代码——`FAIL=0` 配合管道内 `exit 1`，`while` 在子 shell 中执行，`exit` 只退子 shell，外层 `FAIL` 恒为 0（源码注释显示作者已察觉该问题，但只补了 users/roles 二次断言）；③断言覆盖不足——`tickets`/`incidents`/`changes`/`problems` 查了行数却从不断言，恢复目标表为空照样 PASSED，且结构完整性（索引/约束/序列）与业务关联完整性（孤儿记录）完全不校验；④并发不安全——演练库名与临时 SQL 文件用秒级时间戳（`itsm_drill_<TS>` / `.drill_<TS>.sql`），同秒启动的两个演练互相撞库撞文件，结论不可信。产物侧无 Manifest（缺 Git SHA / 版本 / PG 版本 / Schema 版本 / 文件 SHA-256 / 关键表行数），恢复时无法判断「恢复的是不是期望的那个版本」。
- **修复**：判定逻辑抽到 `scripts/prod-backup-lib.sh`（可注入执行器的纯判定函数，失败原因累积到全局数组，由调用方统一影响退出码，消除管道子 shell 死代码）；恢复改用 `psql -v ON_ERROR_STOP=1 -1`（首个错误即中止 + 单事务保证失败不留半恢复残留）；断言扩为「关键表存在性 + users/roles 非零基线 + 索引/约束/序列结构完整性 + 跨表孤儿记录为 0」四层，全部失败一律 `exit 1` 且禁止输出 PASSED；演练标识改为 PID+纳秒+随机串（并发安全）；`prod-backup.sh` 生成同名 `.manifest`（Git SHA / 产品版本 / PG 版本 / Schema 版本 / 备份时间 / 一致性快照说明 / 文件 SHA-256 / 字节数 / 关键业务表行数 / 关联完整性摘要），剪枝时同步删除 manifest。
- **回归用例**：`scripts/prod-restore-drill.test.sh` 13 例（判定层确定性注入：表缺失 / 查询失败 / 空表 / 结构缺失 / 孤儿记录 / psql 非零退出 / 并发标识唯一性 / Manifest 字段完整性与 SHA-256 真实性，含「断言不是恒失败」的反向验证）；`scripts/prod-restore-drill.e2e.sh` 11 例（真实 PostgreSQL 17 容器：基线恢复成功 / 损坏备份 / 关键表缺失 / 非法 SQL / 恢复中途失败 / 无索引约束序列 / users-roles 为空 / 三个演练并发且临时库零残留）。
- **验收证据**：判定层 13/13 PASS、端到端 11/11 PASS（真实 PG17 `pgvector/pgvector:pg17`，独立容器 `v12-restore-pg` + 独立库，16 张关键表 + 22 索引 + 28 约束 + 17 序列的真实 schema）；三路反向验证精确命中——摘掉 `ON_ERROR_STOP` → 含非法 SQL 的备份恢复变 EXIT=0 且输出 `RESTORE DRILL PASSED`（精确复现旧假成功）、中和全部断言 → 缺表备份同样变 EXIT=0 且 `tickets: (missing)` 被忽略（证明断言是判定唯一来源）、摘掉表存在性断言 → 仍 FAIL（多重防线生效）；修复版缺表场景给出可行动原因（`missing tables after restore: tickets` / `tables present in manifest but not queryable after restore:tickets`）而非静默退出。
- **真实 prod 库复验（第二轮）**：从运行中的 prod 库（186 张表 / 761 索引 / 387 约束 / 23 序列）做只读备份 → 隔离容器恢复 → **恢复演练 PASS（exit 0）**，断言全绿：users=19 / roles=60 / tenants=3 / tickets=30 / incidents=2 / problems=3 / changes=4 / process_instances=34 / process_tasks=48 / sla_states=32 / operational_commands=371 / configuration_items=2，孤儿记录 0。恢复库与源库 admin 密码哈希逐字一致（`$2a$10$elkjZwds7GjBw`），证明恢复的是同一份数据。
- **恢复后启动独立应用实例（任务书 §3 目标 6-7，已执行）**：用**真实生产镜像** `itsm-backend:r112base-7d6aa3012`（基准同 SHA）启动独立容器连恢复库 → `Up (healthy)`，`tenant_guard` 扫描 186 张表通过；`/api/v1/health` 200、`/api/v1/readyz` 200；**登录 200**（super_admin，`permissions:["*"]`）；工单查询 200（30 条）、流程实例查询 200（34 个，含 running/terminated 真实状态）、CMDB 查询 200（2 个 CI，真实路径是 `/configuration-items`，`/cmdb/configuration-items` 为不存在的臆想别名）；**新增业务操作成功**（POST /tickets → 200，工单 id=31 / TKT-202612-000028），DB 侧逐字核对落库，审计日志完整（user_action/create/tickets/200），**源生产库零污染**（同名工单 count=0）。
- **本轮发现并修复的自身缺陷**：断言清单最初用了臆想表名 `cmdb_configuration_items` 与 `ticket_cc`（真实为 `configuration_items` / `ticket_ccs`，均复数形式）—— 在真实 prod 库上首次演练即被自身的存在性断言抓出（`missing tables after restore: cmdb_configuration_items`）。这是断言「宁可误报不可漏报」的直接体现；若当时用简化测试库则会静默通过。已按真实 prod schema 逐一核对 17 张关键表并同步修正测试夹具。
- **未闭合**：RTO/RPO 在真实数据量下的测量（本次恢复耗时已记录但未做基线对比）；`scripts/backup.sh`（旧版备份脚本）未纳入本轮（本轮为隔离测试库，16 表简化 schema）；恢复后**启动独立应用实例**并执行登录/工单查询/流程查询/CMDB 查询与新增业务操作 NOT_RUN（任务书 §3 目标 6-7）；RTO/RPO 指标尚未在真实数据量下测量；`scripts/backup.sh`（旧版备份脚本）未纳入本轮改动范围；正式部署/发布 BLOCKED（无授权）。

## QA-0431 — 发布终结后残留活动流程及待办（P0，CLOSED_VERIFIED · 修复 PR #429）

- **状态**：CLOSED_VERIFIED（2026-12-30 V18.2 台账真实性复核）。
- 主干 7d6aa3012 已包含同事务终结与 Worker 回写保护。PostgreSQL 15 项通过，隔离生产镜像 5 张单据在 Worker 重启后均为 0 活动任务、0 活动命令，每实例一条终止审计。L1 串行复跑通过。详见[锁矩阵和回归契约](v106-release-lifecycle.md)及 [PR 验收记录](https://github.com/heidsoft/itsm/pull/429)。
- **修复与主干合并**：`7d6aa3012`（同事务终止取消、拒绝和回滚发布的活动流程并隔离失租回写），PR #429 合并即该提交；`git merge-base --is-ancestor 7d6aa3012 origin/main` 核验在主干历史。
- **回归测试与 CI 接线**：`itsm-backend/internal/services/release_approval_test.go::TestReleaseLifecyclePostgres`（A–L、CAS 等 15 子场景），经 `scripts/ci/release-lifecycle.sh` 接入 `backend-ci.yml` 的 Test 作业（独立库 `itsm_v106_pg`，先跑 `--self-test` 再跑主体；缺 DSN / SKIP / 缺子项一律失败）。
- **真实 PostgreSQL 验收（2026-12-30 V18.2 复核）**：隔离库 `itsm_v106_v182_audit`（库名前缀 `itsm_v106_` 为守卫硬要求），**15 子场景全 PASS**（A/B/G/H 取消与重放、C/D/E 锁等待与终态、F Worker 认领与失租、I/J/K 审计回滚与租户隔离、L_reject/L_rollback/L_complete、CAS 同状态编辑冲突）；C/D/E/F/CAS 用独立连接 `application_name` 与 `pg_blocking_pids` 实证等待边。
- **主干 CI 证据**：测试矩阵引用的主干 Test 运行 `51871026255`（head=`7d6aa3012`）结论 **success**。
- **证据边界（如实记录）**：原台账提及的「专项浏览器拒绝、批准后回滚通过」在仓库内**无独立归档的浏览器证据文件**（`docs/quality/v106-release-lifecycle.md` 只记录锁矩阵与测试契约，前端仅有 `itsm-frontend/tests/e2e/releases.spec.ts` 覆盖发布创建/列表/编辑，不覆盖本次的终结流程浏览器路径）。该项按 NOT_RUN 记录，不作为 CLOSED_VERIFIED 的支撑；CLOSED_VERIFIED 依据为上述真实 PostgreSQL 回归 + 主干 CI 绿。

## QA-0433 — 创建发布要求手填编号，落库时却被自动编号覆盖（P1，CLOSED_VERIFIED · 修复 PR #431）

- **状态**：CLOSED_VERIFIED（2026-12-30 V18.2 台账真实性复核）。
- 在 7d6aa3012 的生产镜像上，只有标题的创建请求返回 HTTP 400、业务码 1001。手填编号则创建成功，但列表显示按发布 ID 生成的编号。创建表单与请求 DTO 误将兼容字段设为必填。保留既有事务内发号逻辑，表单改为只读，旧客户端仍可传入编号。既有号码无需迁移。
- **修复与主干合并**：`6732c0c12`（创建时使用系统编号并核对列表刷新和编辑回读），PR #431 合并即该提交；`git merge-base --is-ancestor 6732c0c12 origin/main` 核验在主干历史。
- **回归测试**：`itsm-backend/handlers/release/handler_contract_test.go::TestCreateReleaseNumberContract`——省略编号与携带旧编号（`releaseNumber=legacy`）两种请求均返回 200 且响应为服务端编号 `REL-20261226-000007`；仅编号无标题返回 400 且不进入 service；`itsm-backend/internal/services/release_number_test.go::TestReleaseNumberIsIDDerivedAndUnique` 校验编号由 ID 派生且唯一。
- **前端形态**：`itsm-frontend/src/components/release/ReleaseForm.tsx` 的「发布编号」输入框为 `readOnly`，新建时显示「创建后由系统自动生成」，编辑时回显服务端编号（页面不发送编号）。
- **浏览器 E2E**：`itsm-frontend/tests/e2e/releases.spec.ts`（发布创建与刷新后查看、列表查看/编辑进入各自页面）存在于主干。

## QA-0434 — 升级把已解决工单隐式重开却不复活权威 SLA，工单永久退出逾期分母（P1，V11.0 · 基准 `origin/main@7d6aa3012`）

- **编号说明**：本项最初登记为 QA-0433，与同期开放 PR #431（创建发布自动发号）撞号，2026-12-26 按「先占先得」让号改为 QA-0434；提交 `c91d45785` 的信息仍写旧号，以本台账为准。
- **状态**：**CLOSED_VERIFIED**（2026-12-26，V13.0 G0 主干镜像验收；实现修复（PR #432）+ 必要测试 + 合并主干（`ee8ad9085`）+ 同版本专项验收均完成，见下「主干验收」）。

- **严重程度**：P1（业务事实失真 + SLA 契约失效：不越权、不崩服务，但逾期看板、SLA 达成率与下一次解决的幂等判断全部基于错误的已收口状态，且没有任何告警）。
- **影响范围**：`POST /api/v1/tickets/:id/escalate`（`handlers/ticket/service.go:530` → `handlers/ticket/repository_impl.go:605`）。升级固定写 `status=in_progress`，而仓储层 `repository/ticket/repository_impl.go:318` 对 `in_progress` 一律 `ClearResolvedAt().ClearClosedAt()`，因此对 `resolved` 工单而言**升级本身就是一次重开**；但只有 `PUT /tickets/:id`（`service.go:342`）、`PUT /tickets/:id/status`（`service.go:685`）与 `/tickets/workflow/reopen`（`internal/services/ticket_workflow_service.go:108/1282`）三条入口挂了 `TicketSLAReopenRecorder.ReopenTx`，升级入口漏了。
- **复现步骤**（真实 PG17 + 生产构建镜像 + 独立租户，空库起步）：① 建租户并等角色基线就位；② 建单 → `PUT /tickets/:id/status {"status":"open"}` → `POST /tickets/:id/resolve`（实测 `sla_states` 收口为 `status=met`、`resolved_at` 有值）；③ `POST /tickets/:id/escalate` → HTTP 200，工单变 `in_progress`、`tickets.resolved_at` 被清空（隐式重开确实发生）；④ 读权威 SLA 行：修复前仍为 `status=met` + `resolved_at` 有值，`GET /tickets/overdue` 查不到它。**判别对照**：同一镜像、同一租户改用 `PUT /tickets/:id/status {"status":"open"}` 重开，同一张已收口行恢复为 `active` + 清空——证明不变量真实存在且可达，红不是「产品没这功能」。
- **根因**：同一「重开必须复活 SLA」契约在四条写入口上只落了三条，属入口级遗漏（历史成因见 r167 审计 P1-1/P2-2：升级原先只翻状态、后续补上抬优先级时未同步补 SLA 钩子）。
- **涉及代码**：`itsm-backend/handlers/ticket/contracts.go`（新增窄接口 `TxTicketEscalater`，复用既有 `TxTicketReopenHook`）、`handlers/ticket/repository_impl.go`（抽出 `escalateUpdateParams` 使两条入口共用同一阶梯字段源，零双实现；新增 `EscalateTicketWithTxHook`，仓储不支持事务钩子时返回 `ErrTxCloserUnavailable` 而非静默降级）、`handlers/ticket/service.go`（升级在 `isTicketReopen` 时改走同事务钩子，未注入记录器时 `Warnw` 显式告警）+ 新增 `handlers/ticket/escalate_reopen_sla_test.go`（3 例）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：升级重开与工单写入进同一事务（`UpdateWithTxHook` 内执行 `sla.Store.ReopenInTx`），任一失败整体回滚；只覆盖「`resolved` → 在办」这一条重开语义，非重开路径不碰已收口的 SLA 行。
- **回归用例**：`TestEscalateReopenRevivesSLA`（复活 + 重新进入 `FindOverdueAggregateIDs`）、`TestEscalateReopenHookFailureRollsBack`（钩子失败整体回滚）、`TestEscalateOnInProgressTicketKeepsSLA`（过度修复守卫，修复前后均应绿）。
- **验收证据**：单元侧修复前 2 例精确红（`reports/r112/redtest2.log`：`revive=FAIL rollback=FAIL keep=PASS`），修复后三例全绿（`green1.log`，`TEST_EXIT=0`，含既有 3 例升级契约）；反向中和 N0 整体退回主干版本 / N1 去 `isTicketReopen` 范围判定 / N2 去 service 侧 `ReopenTx` 调用 / N4 去仓储事务内 `hook(...)` 执行，各自独立变红后 `cp`+`cmp` 逐字节恢复（`reverse.log`）。真实 HTTP + 真实 PG17 一次性栈两轮重放同一份最终仪表（主干 `itsm-backend:r112base-7d6aa3012` 见 `base4-flow.log`，修复 `r112fix-952082ecc` 见 `fix-flow.log`）：K4 由 `DEFECT_REPRODUCED` 转 `DEFECT_ABSENT`，K10/K12/K15 由 `FAIL` 转 `PASS`，其余 19 项两侧对照全 `PASS`、`NOT_RUN=0`；逾期分母的业务后果另有正面判据 K18（`flow_k18.py`：SQL 只把截止时间改到过去、不改产品写路径）——主干上被升级重开的工单 `GET /tickets/overdue` 查不到（`ids=[]`），修复镜像同构造下重新入列，仅 `resolve` 的 `met` 对照组两侧均不入列，证明排除由 `sla_states.status` 驱动。
- **未闭合**：**存量数据未回填**——历史上已被升级重开、`sla_states` 仍停在 `met`/`breached` 的工单需要一条显式检测+修复迁移（口径：`tickets.status in (open,in_progress)` 且 `tickets.resolved_at is null` 且 `sla_states.resolved_at is not null`），属需要产品拍板的存量数据处理，未与本轮混做。升级原因/操作人无落库（K9）、升级后不重算 SLA 截止时间（K11b，`UpdateSLADeadlines` 全仓仅建单时调用）为同族可观测性缺口，本轮仅取证。真实 PG 全链、逾期看板与浏览器 E2E 验收见测试矩阵 r112 节。
- **主干验收（2026-12-26，V13.0 G0，PR #432 合并后）**：主干 `ee8ad9085` 真实生产镜像红绿对照。空卷 `itsm-init` 迁移+seed → 真实 HTTP 全链（admin 登录 / 建单 / 解决 / 升级）+ PG 权威行核对：缺陷对照镜像 `v130base-6732c0c12a`（修复前主干）升级后 `sla_states` 仍 `met|resolved_at 有值`、deadline 拨过去后逾期列表缺单（J5/J6 FAIL，缺陷运行时复现）；主干镜像 `v130main-ee8ad9085` 同流程 `sla_states` 复活为 `active|null`、`tickets`=in_progress|null、逾期分母含单（J5/J6 PASS），红绿差异完全归因本修复。单元侧主干上 `TestEscalateReopenRevivesSLA` / `TestEscalateReopenHookFailureRollsBack` / `TestEscalateOnInProgressTicketKeepsSLA` + 既有升级契约 6/6 PASS，`handlers/ticket` 包全绿（2.741s），build/vet exit 0。证据：`reports/v130-main-qa0434/`（`base-red-verdict.json` / `main-green-verdict.json` / flow 日志，隔离树 `/private/tmp/itsm-v130-ratelimit`）、`docs/audits/2026-12-26-v13-g0-qa0434-main-accept.md`、测试矩阵「QA-0434 合并后主干镜像验收」节。**存量回填迁移与 K9/K11b 可观测性缺口不在本次验收范围**，仍按上文口径另行处理。

## QA-0435 — 限流不可配置化：全局（Redis 500/min）与登录（10/min）阈值硬编码，同 IP 高频真实流量被误限（可运维性/可观测性，P2，V13.1 · 基准 `origin/main@017ca93f1`）

- **状态**：**CLOSED_VERIFIED**（实现 + 回归测试 + 生产镜像验收 + 证据归档齐备，随本 PR 合并生效；见下「生产镜像验收」）。
- **编号说明**：本号由 V13.0 G1 运行时证据报告（`docs/audits/2026-12-26-v13-g1-rate-limit-runtime-evidence.md`）预留；QA-0436~0446 为并行窗口占用区间。
- **严重程度**：P2（不越权、不崩服务；但 ①E2E/验收栈同回环 IP 高频真实流量被 429 误限，是「登录会话隔离」表象的公共根因；②运维无法按部署形态调优阈值；③`RATE_LIMIT` 同名变量仅在无-Redis 分支生效、Redis 路径硬编码——同名 env 半生效属配置契约缺陷）。
- **影响范围**：`internal/bootstrap/app.go`（Redis 全局限流 500/min 硬编码无 env）、`middleware/rate_limiter.go`（登录 10/min 硬编码；ulule 语义下有效预算=limit+1=11，注释与实际不符）、`router/router.go`（内存路径读 RATE_LIMIT 而 Redis 路径忽略；Redis 故障回退 10/min 内联闭包不可测）。
- **运行时证据（修复前，基线镜像 `v130base-6732c0c12a`）**：注入 `RATE_LIMIT=100000` 后 `GET /api/v1/health` 520 连发 = 500×200+20×429（精确卡 500，env 被忽略）；同 IP 登录 12 连发 = 11×401+1×429；Redis 键 `ratelimit:*` 证实分布式窗口。源码级公式：ulule memory store `Reached = !(count <= limit)`（`drivers/store/common/context.go`）且中间件先 Peek 后 Get → 登录有效预算 = limit+1；自研 Redis 滑窗 `currentCount >= limit` → 预算恰 = limit。证据 `docs/audits/run-manifests/qa0435-` 前缀文件与 G1 运行时证据报告。
- **修复**（零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；**生产默认行为零变更**）：
  - `middleware/rate_limit_config.go`（新）：`RateLimitFromEnv` 统一解析——未设置回落默认；非法（非整数/≤0/超护栏 100 万）启动期显式失败（fail-fast），消除 router/app 两处各自解析的双实现。
  - `RATE_LIMIT`（全局，默认 500）与 `LOGIN_RATE_LIMIT`（登录类端点，默认 10）两条 env；窗口固定 1 分钟；作用域=每客户端 IP（登录类端点各自独立计数）；配置仅启动期读取。
  - Redis 故障回退提取为 `middleware.RedisRateLimitMiddlewareWithFallback`（fail-closed，回退=每实例 10/min 严格内存限流），支持替身注入测试。
  - `docker-compose.e2e.yml` 一次性栈阈值调高（`E2E_RATE_LIMIT=3000`/`E2E_LOGIN_RATE_LIMIT=120`，可覆盖；不是关闭限流）；`docker-compose.prod.yml` 透传 env；`deploy/.env.saas.example` 补文档（含 `TRUSTED_PROXIES` 说明）。
- **回归用例**：`TestRateLimitFromEnv`（10 子例：未设置/空白/合法/裁剪/非整数/浮点/零/负/护栏内/超护栏）、`TestLoginRateLimiterEnvOverrideBudget`（修复前精确红：env 被忽略 5×200）、`TestLoginRateLimiterPerIPIsolation`、`TestLoginRateLimiterRecoversAfterWindow`（秒级窗口注入，确定性断言）、`TestRedisFallbackMiddleware*` 4 例（放行/拒绝/故障回退/按 IP 独立）。middleware 包全量套件绿；router 包、internal/layering 回归绿；build/vet exit 0。
- **生产镜像验收（2026-12-26，镜像 `itsm-backend:v131qa0435-72c05a3554` ID `74d746a4f10c`；该提交树与合并后代码零差异）**：九场景 PASS——S1 默认与历史一致（500×200+20×429 / 11×401+1×429）；S2 自定义生效（LOGIN_RATE_LIMIT=3 → 4×401+1×429；RATE_LIMIT=100 → 100×200+10×429）；S3 429 契约（HTTP 429 + Retry-After + retryAfterSeconds + code 4290）；S4 窗口滑动恢复；S5 非法配置启动失败（exit=1，日志明确报错）；S6 `TRUSTED_PROXIES` 追加生效（cidrs 实测）；S7 双实例共享 Redis 窗口（120 发合计放行=100）；S8 资源采样（CPU 0.55% / MEM 26.94MiB）；浏览器黄金路径 login.spec **8/8**（真实 Chromium，HttpOnly cookie + CSRF 双提交，经前端代理）。首轮脚本记账缺陷（共享窗口未隔离/`--rm` 丢日志/uniq 锚点）导致的 FAIL 已如实留档并修正脚本后复测。证据：`docs/audits/run-manifests/qa0435-*`（已入库）与隔离树 `/private/tmp/itsm-v130-ratelimit/reports/v131-qa0435/`；审计 `docs/audits/2026-12-26-v13-g1-qa0435-rate-limit-config.md`。
- **未闭合/跟进**：①E2E 会话复用（harness storageState）未实现，是登录 429 的长期解，登记为 G1 跟进（本轮 NOT_RUN）；②登录阈值注释语义（limit）与有效预算（limit+1）存在 ±1 差异，产品口径待拍板，本轮如实注释不擅改；③XFF 仅信任回环+RFC1918+`TRUSTED_PROXIES` 追加，内网发起方理论可轮换限流键，属部署信任边界（已在代码注释与 .env 文档化），不另立案。

## QA-0437~QA-0448 — V13.0 G2/P0 专项缺陷批次补登（2026-12-26 编号 · 2026-12-27 入册）

> 本批缺陷由 V13.0 G2 双账号全生命周期验收（判定 FAIL，`docs/audits/2026-12-26-v13-g2-ticket-lifecycle-acceptance.md` §3）
> 与 P0 专项（QA-0446/0447/0448）产出。编号登记时本文件被并行会话认领未及时入册，本节为合并后补登；
> 各缺陷的完整影响范围/复现/根因细节以引用的验收报告为事实源，本节登记状态与证据指针。
> QA-0436 为预留空号（见 QA-0435 编号说明），无对应缺陷。

### QA-0437（P0，前端阻断）— 创建工单表单校验失败后 submittingRef 永久锁死 — **CLOSED_VERIFIED**

- **影响范围/根因**：`itsm-frontend/src/app/(main)/tickets/create/page.tsx:392-397` 校验失败分支不复位 `submittingRef`，一次校验失败后表单永久锁死（0 条 POST）。
- **修复/回归**：PR #434（merge `78662988f`，2026-12-26）；`submit-guard.test.tsx` 新用例，CI Frontend PASS。
- **验收证据**：主干镜像 `main-qa0437-78662988` 独立栈（:13081/:18094）真实浏览器复验 **10/10 PASS**（G2 报告 §8）。

### QA-0438（P1）— 工单类型绑定流程运行时不生效 — **CLOSED_VERIFIED**

- **影响范围/根因（复核后）**：原「resolver 不读 `workflow_definition_key`」诊断为误诊（创建链自 `d80ae263f` 起即正确读取并写入 payload）；真实根因 = `workflow_start_command_handler.ticketProcessCategories` 域守卫白名单缺 `service_request`，已部署无跨域变量写入的 `service_request_flow` 静默回落 `general`。
- **修复/回归**：PR #448（merge `5c0c72bac`）白名单加 `service_request`；红→绿 `TestWorkflowStart_TicketTypeBinding_ServiceRequestFlow`；负向 `RejectsOtherDomainFlow` 保留（incident 类仍拒）；复核结论修正随 PR #449 入库。
- **验收证据**：生产镜像红绿对照（RC 镜像缺陷现场 ↔ 修复镜像 `85b2c7f1dc33` 正向绑定真实启动 + 负向仍回退）；证据 `docs/audits/2026-12-27-v132-qa0438-acceptance.md` + run-manifests。

### QA-0439（P1）— 工单历史操作者失真 + 生命周期动作缺失 + 排序乱序 — **CLOSED_VERIFIED**

- **影响范围/根因**：`/history` 全条目 `userName=""`、`first_response` userId=0、escalate/pending/resume 不入历史、排序乱序（G2 报告 §3 / §6）。
- **修复/回归**：PR #440（merge `637636c3d`，2026-12-26）——records 第一事实源 + 操作者富化 + escalate 落库 + 排序；SPR/C.6 守卫钉值随 `a5f3b286b` 入账。
- **验收证据**：主干镜像（`55ba2bf78`）复验 9 项 **3 FAIL**，判定不满足 CLOSED_VERIFIED（PR #444 报告 §9：escalate 补写落在 `internal/services` 层而 HTTP 主链路直达 repo 层等）；**残留续修已交付（本 PR，rebase 后 `c788e6287`）**：生命周期动作 HTTP 链路落历史 + rated 四字段领域映射 + `history_lifecycle_records_test.go` 7 用例回归；红绿验证 = 无修复基线精确红（escalate/resolve/close 历史 0 条、已评价工单历史缺 rated 条目）→ 修复分支 handlers/ticket + repository/ticket + internal/services + internal/layering 全绿；**主干镜像级复验 PASS（2026-12-28，随 PR #464 入库报告）→ CLOSED_VERIFIED**：修复后主干生产镜像 `main-qa0439r2-4bdab2452`（含 #460+#463）按 #444 §9 同款九项仪表重跑 **9/9 PASS**——escalate/resolve/close 真实落 record 且操作者三面一致（uid+userName）、rated 条目富化（DB 四字段全落库）、脏操作者/跨租户/排序/并发受理面全保持 PASS，浏览器历史页与 API/DB 逐条一致。证据 `docs/audits/2026-12-28-v134-qa0439-mirror-reverify.md` + `run-manifests/qa0439r2-verdict-*.json`。

### QA-0440（P1）— 批量删除无逐项结果且部分执行报整体失败 — **CLOSED（代码级 + HTTP 契约）**

- **影响范围/根因**：`POST /api/v1/tickets/batch-delete` 单条 `UPDATE ... WHERE id IN (...) AND tenant_id=? AND deleted_at IS NULL` 静默跳过越权/不存在/已软删行；上层 `affected < len(ids)` 抛 409 但合法行已提交（G2 实测 `[7,8,999]` → 7/8 已软删 + 响应 409「操作失败」）；真实文案被 `FailWithErr` 兜底吞掉。
- **修复/回归**：PR #450（merge `301035215`，2026-12-27）——`repository/ticket.EntRepository.BatchDeleteWithCount` 事务化：`n != len(ids)` 即回滚返回 0（拒绝批次零写入），全命中才 commit；handler 409 改 `common.RespondError` 透传真实原因；`repository_batch_delete_atomic_test.go` 7 例 + `batch_delete_http_contract_test.go` 3 例（真实 Router + Ent）；`batch_delete_honesty_test.go` 校正 QA-0322 两条把「部分执行」当契约的旧断言（业务契约变更：部分提交 → 全有或全无，已在 G2 报告 §3 登记变更原因）。
- **验收证据**：单元 + HTTP 契约 + layering + build/vet + docs-gate 9/9 全绿（PR #450 CI 全绿后合并）；镜像级红绿双腿证据来自前序会话基线 `55ba2bf78`（与本修复零文件交集，见 `docs/audits/2026-12-26-v133-qa0440-batch-delete-atomicity.md` §6/§7）；**PR head 镜像级红绿重跑 NOT_RUN**（如实在档）；浏览器 E2E NOT_RUN。

### QA-0441（P2）— escalate 提升优先级后 SLA 定义/截止不重算 — **OPEN**

复现/根因见 G2 报告 §3；与 QA-0442 同属 SLA 语义批次，需产品先拍板升级是否重算 SLA（`UpdateSLADeadlines` 全仓仅建单时调用，与 QA-0434 未闭合项 K11b 同族）。

### QA-0442（P2，需产品确认）— pending 挂起不联动 SLA 暂停 — **OPEN**

复现/根因见 G2 报告 §3（挂起不写 `paused_at`、恢复不顺延）；pending↔pause 联动语义待产品确认后修复。

### QA-0443（P3）— GET /:id/sla 对 paused 无感知 — **OPEN**

复现/根因见 G2 报告 §3；修复涉及 `handlers/ticket/service.go`（编写时曾由 v134 会话认领，该会话残留续修亦未交付，见 QA-0439）。

### QA-0444（P3）— 分派规则 executionCount 恒 0 + autoAssignEnabled 静默依赖 — **CLOSED（代码级）**

- **影响范围/根因**：①类型绑定规则运行时入口 `AutoAssignWithRule` 写完 assignee 直接返回，漏统计写入——`round_robin` 以 `rule.ExecutionCount % len(users)` 轮转，绑定规则永不计数 → 永远命中第一候选人；②`validateBindings` 只校验规则存在/激活/同租，不校验 `autoAssignEnabled`——开关关闭时绑定静默永不执行且无提示；③附带发现 `assignmentRuleId: 0` 解绑按规则 ID 0 查库报「分配规则不存在」。
- **修复/回归**：PR #452（merge `b02cafc7e`，2026-12-27）——新增 `applyRuleAssignment` + `recordRuleExecution`（绑定入口落库统计 + 钉租户谓词，统计写入失败不阻断分派仅告警）；`validateBindings` 增加 `autoAssignEnabled` 校验（`assignmentRuleId != 0 && !autoAssignEnabled` 返回 400/4000 可操作文案）；`assignmentRuleId == 0` 视为解绑不再查库；前端关闭自动分派提交时显式传 `assignmentRuleId: 0` 解绑。红前置两用例精确红（`expected 1 actual 0`、`LastExecutedAt nil`、未轮转到 agentB、创建/更新未拒绝、解绑红）+ 反向注入 A/B/C/D 各自独立变红后逐字恢复。
- **验收证据**：单元红绿 + 反向注入四条、整包 `internal/services` 126.147s PASS、`handlers/ticket_type` / `handlers/assignment_smart` / `internal/layering` PASS、门禁全绿（PR #452 CI 全绿后合并）；**真实 PostgreSQL 集成与浏览器 E2E NOT_RUN**（变更仅为 ent 更新谓词与统计字段，SQLite ent 回归覆盖，如实在档于 PR 描述）。

### QA-0445（P3）— WebSocket 通知握手 403，实时推送不可用 — **OPEN**

复现/根因见 G2 报告 §3（浏览器 network/console：WS 403）；无在飞修复。

### QA-0446（P0）— 审批规则一致性：超三级截断 / 会签阈值钳制 / 解析异常回退默认链 — **CLOSED_VERIFIED**

- **影响范围/根因**：`ResolveApprovalPlan` 把「无链」与「异常」都折成 error → 失败关闭语义被破坏（超三级链截断执行、会签阈值被钳制放行、解析异常静默回退默认三级链）。
- **修复/回归**：PR #435（merge `017ca93f1`，2026-12-26）——失败关闭（fail-closed）；红绿测试 5 例（3 红转绿 + 2 对照）走真实 gin Router。
- **验收证据**：镜像 `p0a-fix-fc677c267` 重建 `itsm-v13-mainline` 复验四场景 PASS（S1' 四级链 409 零落库 / S2' 阈值 2 可批 1 → 409 零落库 / C2' 阈值 2 可批 2 → 200 保留 / S3' 无链 → 默认三级 200）；changelog 分片 `cl-20261226-917da985`。

### QA-0447（P0）— 租户生命周期统一状态机与登录租户状态校验 — **CLOSED_VERIFIED**

- **影响范围/根因**：缺陷 A/B/C + 变体 D（暂停/过期/删除租户仍可登录开户，见 `docs/audits/2026-12-26-v13-qa0447-final-acceptance.md`）。
- **修复/回归**：PR #437（merge `56f56baa9`，2026-12-26）租户生命周期统一状态机；归档 PR #442（merge `15377ebf3`）。
- **验收证据**：空卷生产镜像 F1-F15 全 PASS（409/400/403 语义 + 零副作用 + 审计 LOGIN×7 + 并发边界 8 写 + 中途 suspended=3×200+5×403 落库恰 3 行零幽灵写）；认证入口矩阵登录/切租 PASS。遗留观察：Refresh 链无租户状态校验（既有缺口，另有会话 `claude-v14-refresh-tenant-20261227` 在飞处理）；SSO 入口 NOT_RUN（无 IdP）——已于 PR #451 补齐原子提交与租户行锁（见下）。

### QA-0448（P0）— 租户删除/恢复/状态变更与开户并发一致性 — **CLOSED_VERIFIED**

- **影响范围/根因**：并发开户 vs 删除竞态（G2/P0-B2 验收登记）。
- **修复/回归**：PR #446（merge `73a3bc7cf`，2026-12-26）——租户行锁 + 锁内复检 + 事务贯穿。
- **验收证据**：验收 P1 并发开户 vs 删除 8×200 + 删除 409（不变式成立）/ P2 串行化合法交错 / P3 幂等 / P4 非 active 开户 409 零落库；空卷生产镜像复验 PASS（P0-B2 全链闭环）；归档 PR #447（merge `cca03fdf7`，2026-12-27）证据 `docs/audits/2026-12-27-v13-p0b2-final-acceptance.md`。

## QA-0471 — README 双语技术栈版本与 go.mod 真相源冲突（P2 文档一致性，V15.1 · 基准 `origin/main@c96e4753d`）

- **状态**：FIXED（已合并 #471，`db9666e99`）。
- **来源**：V15.1 专项 §6「核实 Go、Node、Next.js、React、TypeScript、Ant Design 版本」+「将测试函数和内部实现细节迁入技术文档」。
- **复现**：`README.md` 徽章写 `Go-1.26.12` 而技术栈表写 `Go 1.25.13`，同文件自相矛盾；`README.en.md` 技术栈表同为 1.25.13。唯一真相源 `itsm-backend/go.mod` 为 `go 1.26.12`。前端版本（Next 15.5.28 / React 19.2.8 / TS 6.0.3 / antd 6.2.2）与 `itsm-frontend/package.json` 核对一致，无矛盾。
- **修复**：两份 README 技术栈表统一为 `Go 1.26.12` 并补记 `PostgreSQL 17（pgvector）`；能力与成熟度表内联的中文 10 处、英文 4 处测试函数名（`TestQueryPhaseFilter…`、`TestInstanceStatsScopedBusinessKey` 等）迁移为指向 `docs/quality/test-coverage-matrix.md` 的验收锚点，README 保持面向用户的能力描述。冲突解决时以最新主干 README 为基，保留了在途 PR 合并带入的新能力描述（待我审批跨页查询与重试、实例按业务键统计、发现缓存隔离等），未回退任何 upstream 内容。
- **验证**：本地链接有效性全部通过（README.md 32 条 + README.en.md）；docs-gate 9/9 PASS；`git diff --check` 净；Makefile 命令 14/14、仓库目录 9/9、dev compose 服务 10 个全部核实存在。
- **未闭合**：10 张 README 引用截图均为 2026-09-13 旧版本（3.5 个月前）需重截（§7，Docker daemon 无响应 → BLOCKED）；15 张 docs/images 孤儿旧图待截图轮一并清理。

## QA-0473 — 变更风险评估无职责分离，申请人可自评（P0 安全，V16 · 基准 `origin/main@db9666e99`）

- **状态**：**CLOSED_VERIFIED**（2026-12-28，PR #473 已合并 `7f68c884c`；主干 `7f68c884c` 复验：`handlers/change` 整包 PASS、main CI 24 success / 0 failure、逐文件 sha 比对 4/4 逐字一致。真实部署/发布未授权，标 NOT_RUN）。
- **来源**：V16 §5 三条业务规则回归第 3 条「变更风险评估必须由非申请人完成」。
- **复现**：全仓检索确认此前**无任何实现**——`handlers/change/handler.go` 的 `UpdateRisk` 不取任何操作人身份（无 `c.GetInt("user_id")`）；`handlers/change/service.go` 的 `UpdateRisk` 不比对操作人与变更申请人；`change_risk_assessments` 表无 `assessed_by` 列（该表无 Ent schema，走独立 raw SQL 仓储）；全仓无职责分离谓词。后果：变更申请人可以给自己的变更填一个 `low`，让后续审批门禁失去意义——风险评估沦为申请人自证。
- **业务规则依据**：台账 QA-0418 已确认「评估人须为同租户活跃用户，具有变更审批权限且不是创建人」。变更申请人即 `changes.created_by`（由认证上下文写入，非请求体）。
- **修复**：两道闸，权限判定留在 handler 层（中间件只把主角色写进 ctx，service 拿不到 m2m 附加角色，注入回调给 service 会静默丢授权）——① handler 层 `canAssessChangeRisk`：操作人须具备 `change:approve` 权限，用 `GetContextRoles(c)` 而非主角色（`change:approve` 可能来自 m2m 附加角色），探测失败退化为不放行（fail-closed）且不把请求打成 500；② service 层 `UpdateRisk`：`actorID` 取自认证上下文，与 `changes.created_by` 比对，申请人自评拒绝，`actorID<=0`（身份缺失）同样拒绝。
- **未改数据模型**：`change_risk_assessments` 表保持不变。职责分离的安全属性在写入时刻判定即可完整保证，无需持久化评估人身份；若后续需要「谁评估的」可追溯，再单独立项加列。
- **验收证据**：真实 SQLite + 真实 `sql.DB` 装配（`change_risk_assessments` 手工建表）——申请人自评 403 + 零落库、他人评估 200 + 落库、缺权限 403 + 零落库；**反向验证双向精确命中**（中和权限闸 → 仅缺权限用例红；中和职责分离闸 → 仅自评用例红），两次恢复后逐字节还原；回归 `handlers/change` 整包 / `router` / `internal/layering` 全绿。

## QA-0472 — 服务请求状态写路径复用读面可见性，合法受理被 404（P0 业务可用性，V16 · 基准 `origin/main@db9666e99`）

- **状态**：**CLOSED_VERIFIED**（2026-12-28，PR #474 已合并 `60878f48a`；主干 `60878f48a` 复验：**真实 PostgreSQL `TestPostgresStatusRowScope` 10/10 PASS、零 SKIP**（本地 PG16 隔离库 `itsm_init_test_v16_sr_scope`）、`handlers/service_request` + `tests/scenarios` + `router` + `internal/layering` 全绿、逐文件 sha 比对 6/6 逐字一致。真实部署/发布未授权，标 NOT_RUN）。
- **来源**：V16 §3「收敛在途 PR」（#467 `TestScenario10_ServiceCatalogFullLoop` 失败）+ §4「服务目录与服务请求专项」。
- **复现**：#467 把 `handlers/service_request/service.go` 的 `UpdateStatus` 取数从 `repo.GetWithApprovals` 换成 `GetForActor`，复用了**读面**行级可见性 `canReadServiceRequest`（发起人 / 经办人 / 审批链上的人）。请求未分派时 `processor_id` 为空、发起人不是运维、审批链里也没有他，合法受理被 404 掉。真实 SQLite + enttest 复现：`TestScenario10_ServiceCatalogFullLoop/operator_transitions_to_provisioning` → `[NOT_FOUND] Service Request not found`，delivered 子例同样 404；`main@db9666e99` 上同一用例 **PASS**，确认为 #467 引入的真实退化而非夹具过时。
- **根因**：读面与写面的资格口径不同。读面判「这条申请是否属于我」，写面合法主体是服务台运维角色（agent / technician / admin），业务语义上就是「所有待履约申请的受理人」。另有自锁：`processor_id` 只在进入 `provisioning` 时写入（`repository UpdateStatus` 的 `SetProcessorID(actorID)`），受理动作要求「事先可见」就意味着必须先被分派才能受理，而分派只能由受理动作完成。
- **修复**：新增 `canOperateServiceRequest` 把写面资格与读面可见性分开——管理角色（admin / super_admin）可推进全租户申请；运维角色可受理**尚未归属他人**的申请（受理即建立归属）；已被他人受理的申请**不可抢单**（403）；其余角色不可推进履约状态（403）。刻意用 `isServiceRequestOperator` 而非 `datascope.IsDataScopeAllRole` 判角色资格：后者是**数据视野**口径（含 manager / sysadmin / audit_admin），混用会让 manager 拿到推进履约状态的权限——「看得见」不等于「能推进」。本次修复同时消除了该越权（原 #467 的读面口径意外掩盖了它）。
- **保持不变**：读面仍按 `canReadServiceRequest` 收窄；取消仍限申请人本人或管理员；跨租户仍 404（租户谓词在仓储层强制）；版本 CAS、履约证据校验、幂等语义不变；拒绝路径零写入（状态、经办人、版本、审批版本均不变）。
- **验收证据**：SQLite 10 例 PASS；**真实 PostgreSQL 10 例 PASS、零 SKIP**（`ITSM_SR_IDEM_DSN`，本地 PG16 隔离库 `itsm_init_test_v16_sr_scope`）；反向验证两次精确命中（中和归属边界 → 抢单用例红；恢复读面口径 → 合法受理与 scenario10 同时红），两次恢复后逐字节还原；回归 `handlers/service_request` 整包 / `tests/scenarios` / `router` / `internal/layering` 全绿。
- **交付处置**：#467 已关闭并注明被 #474 覆盖；同时修正 #467 基于旧基线 `7eb29080f` 的回退风险（落后 main 6 提交、合并会回退 #462/#466/#468/#469/#470/#471，3580 行删除），#474 净差异零删除行。

## QA-0474 — README 双语事实一致性无守卫，漂移无人报警（P2 文档一致性，V16 · 基准 `origin/main@db9666e99`）

- **状态**：**CLOSED_VERIFIED**（2026-12-28，PR #475 已合并 `0105097c4`；主干 `0105097c4` 复验：`bash scripts/docs-gate/run-all.sh` **10/10 PASS**（含新增 C.10）、`bash scripts/static-gates/run-all.sh` 8/8 PASS、守卫自测 39/39 PASS、C.9 分片治理 PASS、逐文件 sha 比对 5/5 逐字一致。真实部署/发布未授权，标 NOT_RUN）。
- **来源**：V16 §7「在现有 docs-gate 中补充低成本防漂移检查，避免引入新框架」+ V15.1 专项 §8 同源要求。
- **复现**：四类检查当时全部缺失——README 本地链接仅由 C.3（`check-broken-links.sh`，**advisory only**）覆盖仓库内 markdown 链接；图片引用有效性、技术版本一致性、中英文关键能力一致性均无守卫。V15.1 实测到的真实漂移正是这类：`README.md` 徽章 `Go-1.26.12` 与同文件技术栈表 `Go 1.25.13` 自相矛盾、英文版同错，而 README 的错误没有任何测试会替它报警。
- **修复**：新增 `scripts/docs-gate/check-readme-consistency.sh`（Gate C.10，hard + fail-closed），四类检查全部对着**代码真相源**校验而非对着 README 自己校验——① 技术版本一致性（`itsm-backend/go.mod` 的 `go` 指令 + `itsm-frontend/package.json` 的依赖版本；README 允许主版本表述如 `React 19` 对应真相源 `19.2.8`，但不得出现真相源之外的版本号）；② 图片引用有效性（README 引用的 `docs/images/**` 必须真实存在）；③ 中英能力表条目数一一对应；④ README 本地链接目标存在（只针对 README 的硬断言）。注册到 `docs-gate/run-all.sh`（C.10，hard），CI 经 `run-all.sh` 统一调度，`scripts/docs-gate/**` 已在 `docs-gate.yml` 的 `paths` 触发列表内，**未新增 CI job / 新框架 / 新依赖**。
- **验收证据**：守卫自测 6 例（干净仓库不误报 + Go 版本漂移 / 失效图片 / 失效本地链接 / 中英能力表条目数不一致 / 真相源缺失 五类场景逐一断言变红），全套 `scripts/__tests__/docs-gate.test.js` **39 例 PASS**；反向验证在真实仓库内注入三类漂移均精确红、恢复后复验 PASS；`bash scripts/docs-gate/run-all.sh` 10/10 PASS；`bash scripts/static-gates/run-all.sh` 8/8 PASS（含 shell 变量边界守卫 89 文件 0 命中）。

## QA-0475 — 规则 1/2 的业务规则回归未进真实 PostgreSQL 守卫（P1 验收覆盖，V16 · 基准 `origin/main@3b6256746`）

- **状态**：**CLOSED_VERIFIED**（2026-12-28，PR #478 已合并 `8b839a232`；主干 `8b839a232` 复验：真实 PostgreSQL 4/4 PASS、零 SKIP（本地 PG16 隔离库 `itsm_init_test_v16_pending_sla`）、CI `Real PostgreSQL integration guards` = success、`handlers/ticket` + `handlers/service_request` + `handlers/change` + `tests/scenarios` 整包全绿、逐文件 sha 比对 4/4 逐字一致。真实部署/发布未授权，标 NOT_RUN）。
- **来源**：V16 §5「通过真实业务角色、HTTP API 和 PostgreSQL 验证业务规则，不以 grep 结果替代运行验收」。
- **复现**：`ITSM_TICKET_WF_SLA_DSN` 在 `pg-integration-guard.yml` 的 env 里定义，但**没有任何守卫步骤使用它**（唯一读它的 `internal/services/ticket_workflow_resolve_sla_postgres_test.go` 覆盖的是 workflow resolve 路径的 SLA 收口，不是本条的规则）。规则 1、2 的用例（`handlers/ticket/pending_escalate_sla_test.go` 3 例、`pending_sla_test.go` 1 例）**只跑 SQLite**且未进守卫的 `-run` 清单 → V16 §5 要求的「真实 PG 验收」实际未在 CI 生效。这是**验收覆盖缺口**，非业务缺陷：规则 1/2 的实现本身正确（SQLite 与真实 PG 均 PASS）。
- **修复**：把规则 1/2 的用例参数化为双库入口——`pendingEscalateFixture` 接受 `dbOpen`，SQLite 走内存库、PostgreSQL 走 `ITSM_TICKET_PENDING_SLA_DSN`；测试体抽为共享函数 `check*`，新增 4 个 `TestPostgres*` 入口（零新增 `_test.go`，并入既有文件以免破 C.6.4 棘轮）。守卫新增步骤「Verify pending SLA pause and escalation repricing」，带**零 SKIP 哨兵**（`-run` 精确限定 4 个用例，DSN 未设或任一被跳过即 `::error::`）。
- **顺带修**：真实 PostgreSQL 是**共享**测试库，固定租户 code 会撞 `tenants_code_key` 唯一约束（第二轮运行即撞，SQLite 每次新内存库看不出来）→ 租户 code / 域名 / 用户名统一加 `UnixNano` 后缀。
- **验收证据**：真实 PostgreSQL 4/4 PASS、零 SKIP（本地 PG16 隔离库 `itsm_init_test_v16_pending_sla`）；SQLite 4/4 PASS；同库连续三轮运行均 PASS（证明无唯一约束残留冲突）；**未设 DSN 时 4 例全 SKIP**（哨兵正确触发 `::error::`，不静默假绿）；**库名非 `itsm_init_test_` 前缀时 fail-fast**（防止误连生产库）；**反向验证**：中和 `sla_monitor_service.go` 的 `paused := state.PausedDurationSeconds` 后两个 PG 用例精确变红，恢复后复验 PASS；回归 `handlers/ticket` 整包 + `internal/services` + `handlers/service_request` + `tests/scenarios` 全绿。

## QA-0476 — 服务台无待受理队列：受理动作在读面看不到可受理对象（P0 业务可用性，V17 · 基准 `origin/main@541f2397d`）

- **状态**：FIXED（已合并 #483，`c88b40ecd`）。
- **来源**：V17 §4 P0-B「服务台待受理队列」。
- **复现**：`service_request` 的列表读面硬编码 `DataScopeOwnedOrAssigned`（仅本人创建或本人处理的单据），而**受理动作本身会写入 `processor_id`**（`repository_impl.go` 的 `UpdateStatus` → `SetProcessorID(actorID)`）。因此「尚未受理」的申请在读面既不属于申请人、也不属于任何受理人——服务台运维在列表里**看不到任何可受理的对象**。写路径在 V16（QA-0472）已把「可操作资格」与「读面可见性」分开，因此**写面能受理、读面无入口**：申请永远躺在那里没人接。这与 2026-12-08 工单域「坐席在标准流程里全程无单可接」是同一形态。
- **业务规则依据**：工单域 `datascope.DataScopeOwnedOrAssignedOrUnclaimed` + `datascope.ClaimableScope`（2026-12-08 建立），以及 `service_request:provision` 权限码（"执行服务交付"，默认授予 agent/technician/it_admin/admin/sysadmin）。本条**复用**该模式，不新建数据模型、不新建权限码、不新建状态机。
- **修复**：
  1. **仓储层**：`ListFilters` 增 `OnlyUnclaimed`；`DataScope` 支持 `DataScopeOwnedOrAssignedOrUnclaimed`（放开本租户 `processor_id IS NULL`）；新增 `CatalogID` / `ServiceType` / `CreatedFrom` / `CreatedTo` 过滤维度（均在 SQL 层完成，`ServiceType` 经 `service_catalogs` 两段式查询，不做查全量后内存过滤）。
  2. **Handler 层**：`canProvisionServiceRequest` 用 `service_request:provision` 权限码 + `middleware.AuthorizeResource` + `GetContextRoles`（**全部生效角色**，中间件只把主角色写进 ctx，按主角色反推会静默漏掉 m2m 附加角色）判定受理资格；探测不可读时 fail-closed 退回最窄档。
  3. **队列读法仅在显式请求时生效**：`unclaimed=true` 或 `scope=queue` 才放宽到含未受理单的档位；**默认列表维持 `OwnedOrAssigned`**，与统计/搜索口径严格一致（工单域 2026-10-20 生产实测教训：坐席默认列表被塞进未分配单后会与 `GetStats` 读数对不上）。
  4. **前端**：由并行 PR #482 交付（在既有 `ServiceRequestList.tsx` 内按 `service_request:provision` 权限码门控新增三个视图：待受理队列 / 履约队列 / 已交付，含行内受理与交付入口）。本 PR 只交付后端腿——两侧参数契约（`scope`/`unclaimed`/`status`/`keyword`/`catalogId`/`serviceType`/`createdFrom`/`createdTo`）完全一致，可直接对接；前端不重复实现同一功能。
- **边界保持**：跨租户仍 404（租户谓词在仓储层强制）；普通用户看不到他人未受理单据；管理角色传 `unclaimed=true` 同样只返回无人受理的单子；拒绝路径零写入。
- **验收证据**：SQLite 9/9 PASS；**真实 PostgreSQL 9/9 PASS、零 SKIP**（本地 PG16 隔离库 `itsm_init_test_v17_sr_queue`，同库连跑三轮均 PASS）；**反向验证双向精确命中**：中和队列放宽 → 5 例变红（越权用例与默认列表用例仍绿）；中和 `OnlyUnclaimed` 过滤 → 仅管理角色用例变红；恢复后逐字节还原；回归 `handlers/service_request` 整包 + `router`（含 SR 列表路由契约 16/16，**默认列表口径未被破坏**）+ `tests/scenarios` + `internal/layering` + `handlers/ticket` 全绿。
- **协作**：与并行 PR #482（`fix/v17-sr-frontend-queue`，前端腿，已在真实浏览器验证权限门控）互补而非重复——本 PR 收敛为纯后端（移除本轮自建的前端组件与 API 方法），避免同一功能两套 UI 并存。
- **顺带修复**：镜像缺少 OCI revision 标签，导致「镜像版本 ↔ 源码 SHA」无法机器核实（`docker inspect` 的 `Config.Labels` 为 null）。两个 Dockerfile 增补标准 OCI annotation（`org.opencontainers.image.revision` 等），使生产验收的「镜像 OCI revision 与源码 SHA 一致」可执行。

## QA-0477 — 变更域审批链解析异常被降级为旧逻辑，静默绕过租户已配置的审批（P0 审批策略一致性，V17.2 · 基准 `origin/main@4c1d919d5`）

- **状态**：FIXED（已合并 #494，`da01dc693`）。
- **来源**：V17.2 §3 P0-A「审批策略一致性」——检查 change 与 service_request 两域的审批链解析、默认审批策略与错误处理契约，区分未配置审批链、审批规则正常解析、审批配置阻塞及基础设施异常。
- **复现**：`handlers/change/service.go` 的 `resolveChangeChainPlan` 把「租户无激活链」与「解析基础设施异常」混在同一个 `err != nil` 分支里，`Warnw` 记日志后 `return nil, nil`（降级为旧逻辑）。共享层 `internal/services/approval_chain_evaluation.go` 的 `ResolveApprovalPlan` 对「无链」返回 `error`（`未找到实体类型 change 的激活审批链`），与基础设施异常在类型上无法区分，导致 change 域只能一起降级。调用方 `SubmitChange` 看到 `(nil, nil)` 即判定「无激活链」，回退到旧逻辑的 `ids := req.ApproverIDs` → **调用方自选审批人直接生效**，租户已配置链的层级 / `approval_type` / `threshold` / `is_required` / 审批人约束全部丢失。submit 时的 `ShadowCompare` 只写日志不阻断。
- **根因**：`service_request` 域已修复同构缺陷（P0-A 缺陷 C：`errApprovalChainUnavailable` 失败关闭，注释明确「不得借『解析失败回退默认链』绕过已配置审批」），并在 `ApprovalChainResolver` 契约上增加 `FindActiveChainByEntityType` 先做存在性区分；**change 域未同步该语义**，其窄契约只有 `ResolveApprovalPlan` + `ShadowCompare` 两个方法。属于「同一业务动作的多条路径必须对称」判据的又一实例，与 QA-0311 / r59 / r95 同构。
- **业务规则依据**：本条**不新增业务规则、不改审批语义、不改数据模型、不做数据迁移**；复用 service_request 域既有审批语义与共享层 `FindActiveChainByEntityType`（`NotSingular`/`NotFound` → `(nil, nil)`，其它异常 → `error`）的现有契约。V17.2 §8 三条已确认规则（SLA 重算、pending 暂停、风险评估由非申请人完成）均未触碰。
- **修复**：
  1. `handlers/change/contracts.go`：`ApprovalChainResolver` 窄契约补 `FindActiveChainByEntityType(ctx, tenantID, entityType) (*ent.ApprovalChain, error)`，与 service_request 域对齐；共享层 `ApprovalChainService` 已隐式满足，无新实现。
  2. `handlers/change/service.go` 的 `resolveChangeChainPlan`：**先查链存在性再求值**——查询异常 → `InternalErrorCode` 失败关闭并给出运营可读反馈「变更审批链查询失败，无法确认审批配置，已拒绝提交以避免绕过已配置的审批」；`chain == nil` → 合法配置状态，回退旧逻辑（`return nil, nil`，语义与修复前一致）；链存在但 `ResolveApprovalPlan` 求值异常（含两次查询间链被并发删除）→ 失败关闭「变更审批链解析失败，已拒绝提交以避免绕过已配置的审批」；`plan.Blocked` 仍按既有 `ConflictCode` 报「请先配置审批人」。函数注释同步为四类状态的显式契约。
- **边界保持**：租户真的没配置 change 审批链时仍回退旧逻辑（不把合法配置状态变成失败）；链阻塞的错误码与文案未改；跨租户 / 自审边界未触碰；拒绝路径零写入（不落 `change_approval_chains` 行，变更保持 draft）。
- **验收证据**：
  - **缺陷复现**（修复前探针）：注入「链存在但 `ResolveApprovalPlan` 恒返 `context.DeadlineExceeded`」的 resolver + 调用方显式 `ApproverIDs` → 提交成功（`PROBE3_RESULT=BYPASS`），证实降级路径绕过已配置链。
  - **红绿测试**（并入既有 `change_approval_chain_test.go`，零新增 `_test.go` 以免破 C.6.4 棘轮）：`TestChange_SubmitChange_ChainResolutionErrorFailsClosed`（链存在但求值异常 → `require.Error` 且审批链行数为 0）、`TestChange_SubmitChange_NoChainStillFallsBack`（无链回退，且错误文案不得误报「审批链解析失败」）。
  - **反向验证**：把修复中和回「不区分无链与异常、一律降级」（`if false &&` 等价的可编译中和）→ `TestChange_SubmitChange_ChainResolutionErrorFailsClosed` 精确变红；恢复后 `NEUTRALIZED` 计数为 0、复跑 PASS。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresChange_ChainResolutionErrorFailsClosed` 复用 `ITSM_CHANGE_ASSESSMENT_DSN`，隔离库 `itsm_init_test_v172_change_approval`；PG 变体 1/1 PASS、**同库连跑三轮均 PASS**（租户 code / 用户名带 `UnixNano` 后缀，规避共享库 `tenants_code_key`）；未设 DSN 时 `t.Skip`（配合既有零 SKIP 哨兵口径，不静默假绿）。
  - **回归**：`handlers/change` 整包、`handlers/service_request` 整包（接口对齐后无桩破损）、`internal/layering` 全绿；`scripts/docs-gate/run-all.sh`、`scripts/static-gates/run-all.sh`、`scripts/changelog/validate.js --base origin/main`、`scripts/parallel/gate-at-head.sh` 全绿；`gofumpt -l` 干净。
  - **对照核查**：`service_request` 域审批语义已一致（`errApprovalChainUnavailable` / `errApprovalChainBlocked` 两类哨兵 + 失败关闭），无同类残留；SLA 的「降级为无 SLA 绑定」属可选子系统降级，不是审批绕过，不在本缺陷面内。

## QA-0478 — 云发现待补全队列漏按 provider 去重，不同云厂商同名资源 ID 互相顶掉（P1-C 投影失败运营处理 / 不完整资源属性补齐，V17.2 · 基准 `origin/main@da01dc693`）

- **状态**：FIXED（已合并 #495，`379cdbda5`）。
- **来源**：V17.2 §7 P1-C「重点关注重复数据控制、投影失败的运营处理、不完整资源属性的识别与补齐，以及业务引用一致性」。
- **复现**：`handlers/cmdb/discovery_manual_completion.go` 的 `ListPending` 注释声明排除口径为「已按 ref 或 `(provider, 云上资源ID)` 链接了配置项」，且 `findLinkedCI` / `FindCIByCloudResourceIdentity` 的谓词确为 `tenant_id + cloud_provider + cloud_resource_id`；但 `ListPending` 实际只按 `ci.CloudResourceID` 建 `linkedIdentities` 集合，查资源时也只查 `res.ResourceID`。于是同租户下不同云厂商恰好使用相同 `ResourceID`（如阿里云与 AWS 均有 `i-shared`）时，先建账那台会把另一台从待补全队列里顶掉。
- **根因**：「同一业务动作的多条路径必须对称」判据的又一实例——写入侧 `newCreateCIRequest`、`findLinkedCI` 与运营读面 `ListPending` 的云资源身份口径不一致（注释与实现自相矛盾，与 QA-0477 同形态）。更严重的后果是 `CompleteManually` 调 `findLinkedCI` 判定未链接、允许建账，但运营在 `ListPending` 里根本看不到这台缺必填属性的机器，人工补全入口失效。
- **业务规则依据**：复用现有 `FindCIByCloudResourceIdentity` 的 `(provider, cloud_resource_id)` 身份定义，不新增业务规则、不改数据模型、无数据迁移、不改路由与权限码；V17.2 §8 三条已确认规则未触碰。
- **修复**：`ListPending` 的 `linkedIdentities` key 改为 `ci.CloudProvider + "|" + ci.CloudResourceID`，查资源时用 `res.Provider + "|" + res.ResourceID`；与 `newCreateCIRequest` 写入的 `CloudProvider` / `CloudResourceID` 及 `findLinkedCI` 的谓词完全对齐。历史 `CloudProvider` 为空的手工建账 CI 仍只按 `""|resourceID` 匹配，不与带 provider 的云资源误撞。
- **边界保持**：`cloud_resource_ref_id` 排除口径、CI 类型映射与必填属性判定、排序、跨租户隔离、零 SKIP 哨兵均未改；已建账资源仍被排除（不重复建账）。
- **验收证据**：
  - **红绿测试**（并入既有 `discovery_manual_completion_test.go`，零新增 `_test.go` 以免破 C.6.4 棘轮）：`TestListPendingDistinguishesCloudProvider` —— 阿里云 `i-shared` 经人工补全建账，AWS `i-shared` 缺必填 `responsible`；**修复前 `pending=[]` 精确变红**，修复后 1/1 命中 AWS 那条且缺失属性为 `responsible`。
  - **反向验证**：把两处 key 中和回仅 `ResourceID`（保持可编译）→ 仅新用例变红、既有 `TestListPendingExcludesPerProjectionRules` 仍绿；`cp /tmp` + `cmp` 逐字节还原，`NEUTRALIZED` 计数 0。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresListPendingDistinguishesCloudProvider` 复用 CI 既有 `ITSM_QA414_DSN` 约定，隔离库 `itsm_init_test_v172_p1c_cmdb`；1/1 PASS、**同库连跑三轮均 PASS**（租户 code 与资源 ID 带 `UnixNano` 后缀规避共享库唯一约束）；未设 DSN 时 `t.Skip`（配合既有零 SKIP 哨兵口径，不静默假绿）。
  - **回归**：`handlers/cmdb`、`internal/services`、`router`、`internal/layering` 整包全绿；`docs-gate/run-all.sh`、`static-gates/run-all.sh`、`changelog/validate.js --base origin/main`、`parallel/gate-at-head.sh`（0 FAIL / 0 WARN / 0 WAIVED）全绿；`gofumpt -l` 干净。

## QA-0479 — 服务请求交付后副作用失败无持久化恢复记录，业务永久停在不一致状态（P1-A 履约异常恢复，V17.2 · 基准 `origin/main@379cdbda5`）

- **状态**：FIXED（已合并 #496，`bb8e18dcc`）。
- **来源**：V17.2 §5 P1-A「检查服务请求交付后的 SLA 写入、工作流推进和 CMDB 投影……对于无法恢复的业务副作用，优先完善持久化状态记录、幂等处理和可见的运营恢复入口。确保业务操作成功后，不会因某一后续处理失败而永久停留在不一致状态。禁止重复开发已有可靠性框架」。
- **复现**：`handlers/service_request/service.go` 的 `OnProvisioningFinished` 在交付事务提交后顺序调用 `markSLAFirstResponse`、`markSLAResolved`、`advanceDeliveryWorkflow`，三者失败仅 `s.logger.Warnw` 后返回。业务状态已 `delivered`，但 SLA 解决时间缺失、流程作业待办未收口，且无任何持久化待办记录，运维既查不到也无从重放。
- **根因**：交付成功后的跨域副作用没有接入仓库既有的持久化可靠性框架。核查现有覆盖：`internal/commandbus` 已提供持久化 `operational_commands`（唯一幂等键、fencing、lease、8 次退避重试、dead_letter + `last_error`），`commandWorker.Run` 在 bootstrap 常驻，且 `handlers/operations` 已提供 dead_letter 查询、单条/批量重放与取消的可见运营恢复入口——只需把收口副作用接入该 outbox，不需另造框架。
- **业务规则依据**：复用既有 Command Bus outbox 与 `handlers/operations` 恢复入口，新增命令类型常量 `commandbus.CommandFinalizeServiceRequestDelivery`（`operational_commands.command_type` 为字符串无枚举迁移，无 DDL/数据模型变更）。不新增业务规则、不改路由与权限码；V17.2 §8 三条已确认规则未触碰；`markSLAResolved` 仍保持已 breached 状态由 Store 维持。
- **修复**：
  1. `internal/commandbus/commandbus.go`：新增 `CommandFinalizeServiceRequestDelivery = "service_request.delivery.finalize"`。
  2. `handlers/service_request/service.go`：三个 helper 改为返回 `error`（SLA `NotFound` 视为「未绑定 SLA」合法状态、不误报异常）；新 `finalizeDeliveryFollowups` 用 `errors.Join` 汇总三类错误；`OnProvisioningFinished` 收口失败时经 `commandbus.Enqueue` 入队幂等补偿命令（幂等键 `sr-delivery-finalize:<requestID>`、payload 含 `actorUserID`），重复回调/并发撞唯一约束时按已登记收敛；新增 `HandleFinalizeDeliveryFollowups` 作为 Command Bus handler。
  3. `internal/bootstrap/app.go`：在 `srService` 构造后注册该 handler（在 `commandRegistry` 初始化后、`commandWorker.Run` 启动前），由真实 worker 执行补偿。
- **边界保持**：交付事务与结论不被副作用失败回滚（仍不重做交付）；三步副作用均幂等（SLA 检查时间零值、`CompleteBusinessWorkTasks` 无待办返回 `(0, nil)`），worker 重试与运营重放安全；重试耗尽落 `dead_letter` + `last_error`，复用 `handlers/operations` 可见运营入口重放。
- **验收证据**：
  - **红绿测试**（并入既有 `service_request_outbox_test.go`，零新增 `_test.go` 以免破 C.6.4 棘轮）：`TestOnProvisioningFinished_EnqueuesFinalizeCommandOnFailure` —— **修复前 `OperationalCommand` 查询 `[]` 精确变红**，修复后 1/1 命中 `pending` 补偿命令（类型/聚合/幂等键全匹配）。
  - **恢复闭环**：`TestDeliveryFinalizeCommand_WorkerRecoversAndIsIdempotent` 用**真实 `commandbus.Worker.RunOnce`** 而非复刻 helper 执行补偿，断言 bridge 实际被调用、命令转 `succeeded`、重复回调不新增命令、成功路径不产生补偿噪声。
  - **反向验证**：中和 `OnProvisioningFinished` 回「失败只告警、不入队」（保持可编译）→ 两例**精确变红**；`cp /tmp` + `cmp` 逐字节还原，`NEUTRALIZED` 计数 0。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresDeliveryFinalizeCommand_WorkerRecovers` 复用 CI 既有 `ITSM_SR_IDEM_DSN` 约定、隔离库 `itsm_init_test_v172_p1a_followup`，1/1 PASS、**同库连跑三轮均 PASS**（租户 code/domain 带 `UnixNano` 后缀规避共享库唯一约束）；未设 DSN 时 `t.Skip`（配合零 SKIP 哨兵口径，不静默假绿）。
  - **回归**：`handlers/service_request`、`internal/commandbus`、`handlers/operations`、`internal/bootstrap`、`internal/layering` 整包全绿；`docs-gate/run-all.sh`、`static-gates/run-all.sh`、`changelog/validate.js --base origin/main`、`parallel/gate-at-head.sh`（0 FAIL / 0 WARN / 0 WAIVED）全绿；`gofumpt -l` 干净。


## QA-0480 — 服务请求受理后无履约责任人分派/转派入口，执行人归属无法收敛（P0-B 履约责任归属，V17.2 · 基准 `origin/main@4c1d919d5`）

- **状态**：FIXED（已合并 #497，`823ff86f9`）。
- **来源与编号重分配**：V17.2 P0-B 服务请求履约责任归属链路。原 WIP 分片 `cl-20261229-7b3e1c04.yaml` 与 `docs/api-reference.md` 新增节误标 `QA-0477`（与 P0-A 变更审批链解析异常 fail-closed 的已登记条目撞号），本轮统一重分配为 `QA-0480`，并保留 main 上既有的 QA-0477/0478/0479 条目。
- **复现**：服务请求受理（`provisioning`）时 `processor_id` 由服务台写入自己，此后没有合法入口把履约责任转交给执行人；`PUT /service-requests/:id/status` 的归属守卫又禁止他人抢单，导致受理后责任无法收敛到真正执行人，执行人也没有权属查看详情并完成交付。
- **根因**：`service_request` 域只有受理时写 `processor_id` 的状态写路径，缺少独立的分派/转派写入口及目标用户的履约资格校验。
- **修复**：
  1. `router/service_request_routes.go`、`middleware/rbac_precheck_gen.go`：新增 `POST /api/v1/service-requests/:id/assign`（`service_request:provision`），同步权限预检表。
  2. `dto/service_dto.go`、`handlers/service_request/{handler.go,service.go,entity.go,repository_impl.go}`：新增 `AssignServiceRequestRequest`、`Service.Assign` 与 `EntRepository.AssignProcessor`；仅 `provisioning` 可分派，写面沿用 `canOperateServiceRequest`（未归属或当前经办人本人可分派/转派，归属他人 403）；目标必须同租户、未软删、启用且具备履约角色（主角色或 m2m 附加角色，查询失败 fail-closed）；租户/软删/状态/版本 CAS 保证并发唯一赢家，分派给当前经办人幂等不推进版本。
  3. 文档与分片：`docs/api-reference.md` 新增契约说明；`itsm-backend/docs/{docs.go,swagger.json,swagger.yaml}` 同步生成产物；Changie 分片 `cl-20261229-7b3e1c04.yaml` 标 `QA: QA-0480`。
- **验收证据**（与最新 `origin/main@bb8e18dcc` 合流预演）：
  - 三方合并：`git merge` ort 策略自动合并 `service.go`，16/16 文件零文本冲突，`git diff --check` 干净。
  - 编译与守卫：`GOFLAGS=-p=1 GOMAXPROCS=2 GOMEMLIMIT=2GiB go build ./...` PASS；`middleware`（含 `TestPrecheckMapIsFresh`）与 `internal/layering` 全包 PASS。
  - SQLite 回归：`TestAssignProcessor` PASS，覆盖授权分派/转派/幂等/归属边界/权限码/目标资格（跨租户、停用、普通员工、不存在）/状态栅栏/跨租户请求/并发 CAS 唯一赢家。
  - 真实 PostgreSQL：`TestPostgresAssignProcessor`（隔离库 `itsm_init_test_v172_p0b_assign`，复用 `ITSM_SR_IDEM_DSN`）同库连跑三轮 PASS、零 SKIP。
## QA-0481 — 交付 CI 投影与服务请求 CI 关联分属两事务，投影持久化失败留下悬空引用（P1-C 业务引用一致性 / 事务一致性，V17.2 · 基准 `origin/main@bb8e18dcc`）

- **状态**：FIXED（已合并 #498，`3ced68578`）。
- **来源**：V17.2 §7 P1-C「验证服务申请、模拟资源交付、CI 投影……重点关注重复数据控制、投影失败的运营处理、不完整资源属性的识别与补齐，以及业务引用一致性」及 §1「事务一致性」。
- **复现**：`internal/services/provisioning_service.go` 的 `projectDeliveredResource` 在交付主事实提交后，先以独立事务 `linkServiceRequestCI` 写 `service_requests.ci_id`，再以另一事务 `persistCIProjectionOutcome` 写 `provisioning_tasks.result.cmdbProjection` 与 `provision.ci.projected` 审计。注入投影审计写入失败后，SR 已挂 `ci_id=501`，但任务结果与投影审计均无记录，形成悬空业务引用；`linkServiceRequestCI` 的写入错误还被仅告警吞掉。
- **根因**：「同一业务动作的多条路径/多个副作用必须同事务原子提交」判据的实例——交付后 CI 投影的三个落点（SR 关联、任务结果、审计）被拆成两个事务，且第一个事务吞错。
- **涉及代码**：仅 `itsm-backend/internal/services/provisioning_service.go`（`projectDeliveredResource` 删除独立关联调用、`persistCIProjectionOutcome` 同事务调用 `linkServiceRequestCITx`、`linkServiceRequestCITx` 返回 error）+ 既有 `provisioning_delivery_link_test.go` 追加用例（零新增 `_test.go`，不触发 C.6.4 产物面棘轮）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更；V17.2 §8 三条已确认规则未涉及。
- **修复**：把 `linkServiceRequestCITx(ctx, tx, …)` 收敛进 `persistCIProjectionOutcome` 的事务，与 `task.result.cmdbProjection` 和 `provision.ci.projected` 审计同事务提交；关联失败返回 error 让整笔投影事务回滚，主交付结论仍不被改判。`CiIDIsNil()` 首次关联幂等栅栏与「已由用户指定 CI 不被覆盖」的语义保持不变。
- **验收证据**：
  - **红绿测试**：`TestExecuteTaskCIProjectionOutcomeAndServiceRequestLinkAreAtomic` 注入投影审计失败，修复前 `service_requests.ci_id` 仍为 501 精确变红（`Should be zero, but was 501`），既有正控制 `TestExecuteTaskProjectsCIAndNotifiesDeliveryFinished` 保持绿；修复后两例全绿。
  - **反向验证**：把 `linkServiceRequestCITx` 中和回修复前的「独立事务先写关联 + 同事务调用改 `if false &&`」（保持可编译）→ 仅新用例精确变红、既有正例仍绿；`cp /tmp` + `cmp` 逐字节还原，`NEUTRALIZED` 计数 0。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresExecuteTaskCIProjectionOutcomeAndServiceRequestLinkAreAtomic` 用 `ITSM_PROV_CI_LINK_DSN` 隔离库 `itsm_init_test_v172_p1c_ci_link`，租户 code / 用户名 / 云账号 ID 带 `UnixNano` 后缀，1/1 PASS、**同库连跑三轮均 PASS**；未设 DSN 时 `t.Skip`（配合零 SKIP 哨兵），库名非 `itsm_init_test_` 前缀 fail-fast。
  - **回归**：`internal/services`、`handlers/provisioning`、`internal/layering` 整包全绿；`docs-gate`、`static-gates`、`changelog/validate.js`、`gate-at-head.sh` 与 `gofumpt` 结果见本轮 PR 记录。
## QA-0482 — 云发现待补全队列漏报必填属性枚举值不合规的资源，CI 投影 deferred 后无运营补录入口（P1-C 不完整资源属性识别与补齐 / 投影失败运营处理，V17.2 · 基准 `origin/main@bb8e18dcc`）

- **状态**：FIXED（已合并 #499，`680f85f17`）。
- **来源**：V17.2 §7 P1-C「验证服务申请、模拟资源交付、CI 投影、资源发现、CI 关系及变更影响分析的完整链路……重点关注重复数据控制、投影失败的运营处理、不完整资源属性的识别与补齐，以及业务引用一致性」。
- **复现**：在租户 `cloud_vm` 上定义必填枚举属性 `environment`（允许 `prod`/`stage`），云资源标签为 `{"responsible":"alice","environment":"production"}`。`DiscoveryCIProjector.Project` 返回 `CIProjectionDeferred`（`属性 环境 校验失败: 值 "production" 不在允许范围内`），但 `ListPending` 的 `satisfied` 判定只看「标签非空或有默认值」，判 `missing == 0` 而跳过该资源；`CompleteManually` 无入口可达，该云资源永久无法建账。
- **根因**：待补全队列与 `CIAttributeValidator.NormalizeAttributes` 的属性校验口径不对称——只对齐了必填存在性与默认值填充，未对齐 `effectiveEnumValues`（与 `normalizeAttributeValue` 同源）的枚举取值表校验。
- **涉及代码**：仅 `itsm-backend/handlers/cmdb/discovery_manual_completion.go`（`ListPending` 的 `satisfied` 判定与排除口径注释）+ 既有 `discovery_manual_completion_test.go` 追加用例（零新增 `_test.go`，不触发 C.6.4 产物面棘轮）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更；V17.2 §8 三条已确认规则未涉及。
- **修复**：`ListPending` 按 `NormalizeAttributes` 的真实通过条件计算有效值（缺值/空白用默认值，否则取标签值），并在 `def.EnumValues` 非空时按精确字符串匹配（与 `applyAttributeValidationRules` 同源）判定是否合规；不合规即标记 `Satisfied=false` 并计入 `MissingAttributeNames()`，运营补录合法值后 `CompleteManually` 建账成功。仍排除唯一值冲突等非属性补录原因的 deferred，避免误导运营。
- **验收证据**：
  - **红绿测试**：`TestListPendingIncludesInvalidEnumTag` 修复前 `Project` 返回 `deferred` 但 `ListPending` 为 `[]`（`"[]" should have 1 item(s), but has 0`）精确变红；既有 `TestListPendingExcludesPerProjectionRules` 等 4 例保持绿；修复后新用例（含补录合法值建账闭环）与既有回归全绿。
  - **反向验证**：中和枚举识别（`if false && satisfied && len(def.EnumValues) > 0`，保持可编译）→ 仅新用例精确变红、既有正例仍绿；`cp /tmp` + `cmp` 逐字节还原，`if false &&` 计数 0。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresListPendingIncludesInvalidEnumTag` 用 `ITSM_V172_PENDING_ENUM_DSN` 隔离库 `itsm_init_test_v172_p1c_enum`，租户 code / 资源 ID 带 `UnixNano` 后缀，库名非 `itsm_init_test_` 前缀 fail-fast、未设 DSN 时 `t.Skip`，**同库连跑三轮均 PASS**。
  - **回归**：`handlers/cmdb`、`internal/layering`、`middleware` 整包全绿；`gofumpt -l` 干净；`docs-gate`、`static-gates`、`changelog/validate.js`、`gate-at-head.sh` 结果见本轮 PR 记录。
## QA-0483 — 云发现 CI 投影失败不留痕且指纹未变轮次永不重试，失败资源成永久孤儿（P1-C 投影失败的运营处理 / 业务引用一致性，V17.2 · 基准 `origin/main@bb8e18dcc`）

- **状态**：FIXED（已合并 #500，`6ec8c86f2`）。
- **来源**：V17.2 §7 P1-C「重点关注重复数据控制、投影失败的运营处理、不完整资源属性的识别与补齐，以及业务引用一致性」。
- **复现**：租户有 `cloud_vm` 类型，云资源标签齐全（必填项可满足）。发现执行器 `applyResource` 先落 `cloud_resources`（指纹已前进），随后 `DiscoveryCIProjector.Project` 因非属性原因失败（如瞬时 DB 错误、类型在 resolve 与 create 间被删、`ErrCIAttributeValidation` 之外的校验错误）返回 `failed`：①`discovery_results` 行仍写 `status=applied` 且 `error_code/error_message` 为空，运营只看得到 applied + 空 `ci_id`，无从定位哪台资源、为什么；②下一轮发现指纹一致走 unchanged 短路，**不再调用 Project**——该资源不进待补全队列（必填项齐全，`missing==0` 被排除）、重跑发现也不再试，唯一痕迹是任务汇总的聚合计数 `ciFailed`。`RetryDiscoveryJob` 只重试失败作业，救不了成功作业里的投影失败。
- **根因**：两条既有判据的实例——①「同一业务动作的多个副作用必须留可定位的持久化痕迹」：`status=applied` 只表达云上事实已落库，CI 回写结果被降级成日志与聚合计数；②「自愈依赖状态可派生」：`resolveCITypeID` 注释写明「租户补上该 CI 类型后下一轮发现就该生效」，但 unchanged 短路让「下一轮」永远不会发生，指纹前进与投影失败之间没有补偿路径。
- **涉及代码**：仅 `itsm-backend/handlers/cmdb/` 三个生产文件——`discovery_ci_projection.go`（新增 `recordProjectionError`）、`discovery_job_executor.go`（create/update 落结果时留痕 + unchanged 轮次对未链接且类型已映射的资源重试投影）、`discovery_result_decisions.go`（人工应用路径同口径留痕）+ 既有 `discovery_job_executor_test.go` 追加用例（零新增 `_test.go`，不触发 C.6.4 产物面棘轮）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更（`error_code/error_message` 字段与 DTO 本就存在，仅补齐写入方）；V17.2 §8 三条已确认规则未涉及。
- **修复**：
  - **留痕**：`recordProjectionError` 把 `failed/deferred` 写进 `discovery_result.error_code`（`ci_projection_failed`/`ci_projection_deferred`）与 `error_message`（截断 400），三条写路径（执行器 create、执行器 auto-update、人工 `ApplyDiscoveryResult`）同口径；`skipped` 是刻意少建账的产品决策，只留日志。
  - **自愈**：unchanged 短路前，对「类型已映射且 `findLinkedCI` 为 nil」的资源重试 `Project`——覆盖投影瞬时失败、租户后补 CI 类型、人工删账三类可自愈场景；已链接的账不动（避免每轮无谓刷新放大写入与历史噪声）。副作用边界：人工删账的 CI 会在下一轮被重建——与既有 stale 往返路径语义一致（内容变化/缺失回归同样重建），不是新行为类。
- **验收证据**：
  - **红绿测试**：`TestDiscoveryJobExecutor_ProjectionFailureRecordedOnResult` 修复前 `expected: "ci_projection_failed", actual: ""` 精确变红；`TestDiscoveryJobExecutor_UnchangedRetriesFailedProjection` Part1 后独立红于 `"[]" should have 1 item(s), but has 0`（指纹未变不重试）；两段修复后全绿，既有正控制（`TestDiscoveryJobExecutor_EndToEnd`、`TestDiscoveryCIProjectionEndToEnd`、人工应用/待补全全套用例）保持绿。
  - **反向验证**：①中和 `recordProjectionError` 函数体（保持可编译）→ 两用例均变红；②中和 unchanged 重试块（`if false &&`）→ 仅自愈用例变红、留痕用例仍绿。两次均 `cp /tmp` + `cmp` 逐字节还原，`NEUTRALIZED` 计数 0。
  - **真实 PostgreSQL**（V17.2 §10）：`TestPostgresDiscoveryProjectionRetryOnUnchanged` 用 `ITSM_V172_PROJ_RETRY_DSN` 隔离库 `itsm_init_test_v172_proj_retry`（库名非 `itsm_init_test_` 前缀 fail-fast 拒连），租户 code / 资源 ID 带 `UnixNano` 后缀，**同库连跑三轮均 PASS**（2.16s / 0.86s / 0.98s）；未设 DSN 时 `t.Skip`（配合零 SKIP 哨兵）。
  - **回归**：`handlers/cmdb`、`internal/layering`、`middleware` 整包全绿（带 DSN 复跑）；`gofumpt -l` 干净；`docs-gate`、`static-gates`、`changelog/validate.js`、`gate-at-head.sh` 结果见本轮 PR 记录。
## QA-0485 — 云发现已链接 CI 的更新失败后指纹未变轮次永不重试，云上新属性永久无法回写（P1-C 云自动发现更新失败恢复，V18 · 基准 `origin/main@6ec8c86f2`）

- **状态**：FIXED（已合并 #505，`f1aa4283a`；未部署）。
- **来源**：V18 任务书 P1-C「第一次云发现创建 CI → 云资源属性变更 → 注入 CI 更新失败 → 下一轮发现指纹不变 → 解除故障 → 验证 CI 能够恢复到正确状态。避免无条件重复写 CI，不得反复创建相同配置项」。
- **复现**：租户有 `cloud_vm` 类型且资源已建账。第二轮云资源属性变更（如 ResourceName `web-lur-1`→`web-lur-2`）触发 auto-update 路径：`applyResource` 先写 `cloud_resources`（`SourceFingerprint` 已前进到新指纹）再 `Project`，注入 `UpdateCI` 失败后仅靠 QA-0483 的 `recordProjectionError` 留痕（`error_code=ci_projection_failed`）。第三轮云上内容不再变化 → 指纹相等走 unchanged 短路，但 QA-0483 的自愈条件是 `findLinkedCI == nil`（只覆盖未建账资源），**已链接 CI 的失败更新永不重试**——CI 属性永久停留在旧状态，云上新属性回写无路径。
- **根因**：自愈判据的状态空间不完整——「未建账」是一种可派生状态（`findLinkedCI`），而「已链接但上次回写失败」没有对应的可派生态：失败留痕在 `discovery_results.error_code`，但 unchanged 短路从不读它；指纹前进与回写失败之间缺少补偿路径（QA-0483 只补了 create 半边）。
- **涉及代码**：仅 `itsm-backend/handlers/cmdb/` 三个生产文件——`repository.go`（接口新增 `FindLatestUpdateResult`）、`repository_impl.go`（按 tenant+identity+afterHash 取最新 update 行，不过滤错误码，镜像 `FindPendingDiscoveryResult` 形状）、`discovery_job_executor.go`（unchanged 分支：已链接且最新 update 行仍带 `ci_projection_failed` 时重试 `Project`，成功补恢复行收口）+ 既有 `discovery_job_executor_test.go` 追加用例与 `service_test.go` mock 新方法（零新增 `_test.go`，不触发 C.6.4 产物面棘轮）。零 schema / 迁移 / 路由 / 权限码 / API 契约变更；V18 保留的三条产品规则未涉及。
- **修复**：
  - **重试条件**：unchanged 分支在「类型已映射 + 已链接」时查该身份+指纹下最新一条 `action=update` 结果行，其 `ErrorCode == ci_projection_failed` 即重试 `Project`——覆盖执行器 auto-update 失败与人工 `ApplyDiscoveryResult` 回写失败（两者都留下 `afterHash=当前指纹` 的失败行）。
  - **收口防放大**：重试成功（`updated` 且 `CIID>0`）补一条恢复行（`action=update`、`status=applied`、无错误码、`before==after==当前指纹`、`diff.op=ci_projection_recovered`），成为该指纹下最新 update 行后失败留痕不再命中，后续轮次自然停止——恢复后每轮 `ciUpdated=0`、零结果行写入；失败行本身保留，事故痕迹不丢。
  - **不重复建账**：重试走 `Project` 的已链接分支（`updateCI`），全程不触 `CreateCI`；四轮测试每轮断言 CI 数量恒为 1。
- **验收证据**：
  - **红绿测试**：`TestDiscoveryJobExecutor_LinkedCIUpdateFailureRecoversOnUnchanged` 修复前精确变红于第三轮 `expected: 1, actual: 0`（`ciUpdated`——指纹未变不重试），前两轮控制组（建账成功、失败留痕、CI 停旧态）保持绿；修复后四轮全绿，QA-0483 既有两用例（`ProjectionFailureRecordedOnResult`、`UnchangedRetriesFailedProjection`）无回归。
  - **反向验证**：中和重试判据（`failed.ErrorCode == "never_equals_neutralized"`，保持可编译）→ 同一断言行精确变红；`cp /tmp` + `cmp` 逐字节还原。
  - **真实 PostgreSQL**：`TestPostgresDiscoveryLinkedCIUpdateRecovery` 用 `ITSM_V18_P1C_DSN` 隔离库 `itsm_init_test_v18_p1c`（库名非 `itsm_init_test_` 前缀 fail-fast 拒连，负例已实测 FAIL），租户 code / 资源 ID 带 `UnixNano` 后缀，**同库连跑三轮均 PASS**（2.23s / 0.86s / 0.86s）；未设 DSN 时 `t.Skip`（配合零 SKIP 哨兵）。
  - **回归**：`handlers/cmdb`、`internal/layering` 整包全绿；`go build ./...` 通过；`gofumpt -l` 干净；`git diff --check` 无空白错误。


## QA-0484 — 管理角色在已分派服务请求上被归属守卫 403 阻断，接管/改派/交付全失效（P0 业务可用性 / 履约责任归属，V17.2 · 基准 `origin/main@823ff86f9`）

- **状态**：FIXED（已合并 #503，`489b5fdf9`；未部署）。
- **来源**：`docs/api-reference.md` 与 `canOperateServiceRequest` 注释均已确认「管理角色（管理员/超级管理员）可推进全租户申请」，QA-0480 交付的分派入口与既有状态推进共用同一写面资格判定；回源码核对发现实现与已确认语义不一致（#503 交付时补登本条目，其会话未写台账）。
- **复现**：管理员对 `processor_id` 已是他人（agent/technician）的 `provisioning` 单据调用 `PUT /api/v1/service-requests/:id/status` 或 `POST /api/v1/service-requests/:id/assign` → HTTP 403（业务码 2003），状态仍为 provisioning，管理员无法接管、改派或推进交付。修复前 SQLite `TestStatusRowScope/admin_overrides_request_owned_by_another` 403/2003、`TestAssignProcessor` 步骤 10 返回 403 而期望 200。
- **根因**：`canOperateServiceRequest` 把「已归属他人不得抢单」守卫无例外施加于所有角色。该守卫本意是防普通服务台/技术人员互相抢单导致履约责任无主（QA-0472 边界），却连带把与读面 `DataScopeAll` 同口径的管理角色也挡住，形成「读面看得见、写面推不动」的不对称——与 QA-0476「读面无入口」互为镜像（那次是读面窄于写面，这次是写面窄于已确认语义）。
- **修复**：`canOperateServiceRequest` 在 `isServiceRequestOperator` 之后增加 `isServiceRequestAdmin(actorRole)` 例外——管理角色（admin/super_admin）可操作全租户已分派单据；普通服务台/技术人员的抢单守卫、manager/end_user 403、跨租户 404、版本 CAS 唯一责任人约束均不变。同步 `UpdateStatus` / `Assign` / `canOperateServiceRequest` 三处注释与已确认语义一致。零 schema / 迁移 / 路由 / 权限码 / DTO / 前端变更。
- **验收证据**：修复前 SQLite 两例精确变红（403/2003 与 403 vs 200）；修复后 SQLite PASS；真实 PostgreSQL 17 隔离库 `TestPostgresStatusRowScope` + `TestPostgresAssignProcessor` 2/2 PASS、0 SKIP；反向中和（仅摘除 4 行 admin 例外）→ 仅两新例变红、既有 19 例全绿，`cp`+`cmp` 逐字恢复；整包 `handlers/service_request` + `internal/layering` PASS，`go build` / `go vet` / pinned gofumpt / docs-gate --strict 10/10 / static-gates 8/8 通过。
- **文档同步**：#503 交付时 `docs/api-reference.md` 分派节（QA-0480）被活跃会话认领，未越界写入；本条目所在 PR 顺带把该节「仅尚未归属或当前经办人本人可分派」补正为与实现一致的管理角色例外口径。

## QA-0486 — 履约详情页无分派入口且不显示当前负责人，与履约队列列表页形成操作断点（P1 产品功能完整性 / 履约责任归属，V18.2 · 基准 `origin/main@d23c9057d`）

- **状态**：FIXED（本轮 PR 待合并；未部署）。
- **来源**：V18.2 专项 P1-B「履约详情页分派操作完整性」——列表页存在的分派能力，详情页是否缺失；详情页是否正确显示当前负责人及履约状态。
- **复现**：QA-0480（后端分派入口，PR #497）与 PR #507（履约队列列表页分派入口）已就位，但 `itsm-frontend/src/components/service-request/ServiceRequestDetail.tsx` 全文件 `grep -i "assign\|分派\|转派"` 为空——详情页既没有分派/转派入口，也不渲染 `processorId`（当前负责人）与履约状态。后果有三：①服务台从详情页接手单据时看不到「这单现在归谁管」，只能回列表页操作；②同一业务动作在列表页与详情页两处入口不一致（列表能分派、详情不能），用户对「哪里能改」形成错误预期；③详情页缺少负责人展示，执行人自查「我的单」时无法在详情页确认归属。
- **根因**：QA-0480 的后端接口与 PR #507 的列表页入口分两次交付，前端只补了列表页——详情页未同步补齐同一业务动作的入口与只读展示。属「同一业务动作的多条路径必须对称」判据的前端侧实例（后端侧 r95 已用同判据修过工单域的通用更新入口）。
- **修复**（零后端改动，零 schema / 迁移 / 路由 / 权限码 / API 契约变更）：
  - **抽取共享组件** `itsm-frontend/src/components/service-request/ServiceRequestAssignModal.tsx`：把候选加载、履约角色过滤、单选、原因输入、提交与重入守卫收敛到一处。列表页原内联的 6 个 state + 4 个函数 + 弹窗 JSX 改为复用该组件，**消除两处实现漂移**（候选口径、角色词表、提交后刷新行为一旦不同步就会出现「列表能分派、详情报错」）。履约角色词表（agent/technician/admin/super_admin，主角色或 m2m 附加角色）与后端 `Service.Assign` 的目标资格校验同源。
  - **详情页接入**：新增「分派履约责任人」按钮与共享弹窗；`Descriptions` 补「履约状态」与「当前负责人」两项只读展示。
  - **权限与状态口径**：分派入口的显示条件与后端 `canOperateServiceRequest` 同口径——权限码 `service_request:provision`（角色可被租户增删权限，按角色名反推会静默漏掉 m2m 附加角色）+ 仅 `provisioning` 状态 + 归属判定（管理角色 admin/super_admin 可管理全租户已分派请求，其余人仅能分派自己受理的单据）。终态（delivered/cancelled/rejected）与未受理状态（submitted 等）一律不给入口；已归属他人且非管理角色时不给入口（后端会 403，不给必然失败的入口）。
  - **失败可行动**：后端错误文案原样透出（如「已归属他人的单据不可抢单」「仅已受理的服务请求可分派」），不替换成无信息量的兜底文案；候选加载失败显式报错并清空候选，绝不把「加载失败」显示成「没有可分派的人」。
- **验收证据**：
  - **红绿测试**：新增 `itsm-frontend/src/components/service-request/__tests__/ServiceRequestAssignModal.test.tsx` 12 例，覆盖入口显示条件（本人受理 / 无权限码 / 已归属他人 / 管理角色例外 / 四种终态与未受理状态）、当前负责人与履约状态展示、候选只含具备履约角色者、重复提交只发一次请求、后端失败文案透出。修复前详情页无入口（用例精确红）；修复后 12/12 PASS，`src/components/service-request/` 整目录 47/47 PASS（既有 35 例无回归）。
  - **反向验证**：①中和分派入口判定（`canAssign` 前置 `false &&`，保持可编译）→ 5 例精确变红、其余 7 例仍绿；②中和「当前负责人」展示（移除整个 `Descriptions.Item`）→ 7 例变红、5 例仍绿。两次均 `cp /tmp` + `cmp` 逐字节还原，`NEUTRALIZED` 计数 0。
  - **真实浏览器验收**：见本轮交付报告「履约详情页验收结果」——真实 Chromium 在最新主干镜像上完成「列表页分派」与「详情页分派」两条路径，并核对分派后详情、列表与审计记录三者一致。
  - **回归**：`npx tsc --noEmit` 0 错；`npx eslint` 三个改动文件 0 告警；`npm run lint:antd` 干净。

## QA-0487 — 服务请求履约责任人与 BPMN「执行服务」任务责任人分叉（P0 业务履约一致性，V19 · 基准 `origin/main@194b8efd2`）

- **状态**：FIXED（PR #512；未部署）。
- **来源**：V15 黄金路径验收证据 `service_request:6`：业务状态 delivered、`processor_id=4`，但 `Activity_Execute.assignee=3`（申请人），流程实例 completed。
- **根因**：`service_requests.processor_id` 与 BPMN 任务 assignee 是两份独立写入。①引擎 `resolveTaskAssignment` 对声明 `taskPurpose=work` 的节点按 `requester_id/triggered_by` 兜底，`Activity_Execute` 因此被派给申请人；②受理/分派只改 SR 的 `processor_id`（`repository_impl.go`），从不更新已存在的活动履约任务；③BPMN 任务认领（`bpmn_task_service.claimTask`）只校验任务自身 assignee/候选人，不校验也不回写业务履约责任人，可绕过业务归属抢单。
- **修复**（零 schema / 迁移 / 路由 / 权限码 / API 契约变更）：
  - **权威来源唯一**：`service_requests.processor_id` 是履约责任人唯一事实源。在 `internal/services/bpmn_process_executor.go` 内联 `serviceRequestFulfillmentOwner`：`Activity_Execute` 节点解析直接读取同租户 SR 的 `processor_id`，未受理时保持待指派（`assignmentReason=service_request_not_accepted`），绝不再回退申请人；「用户确认」（`Activity_Confirm`）保留申请人兜底，确认语义独立。
  - **事务内同步**：`UpdateStatus(→provisioning)` 与 `AssignProcessor` 改为在同一事务内先做 SR 版本 CAS，再由 `syncServiceRequestFulfillmentTask` 按 `status+assignee+updated_at` 三重 CAS 改写活动 `Activity_Execute` 任务；任一步失败整体回滚。只改 created/assigned/started/delegated 的活动任务，不改写 completed/cancelled 历史任务，终态实例幂等跳过。
  - **任务创建/复用收敛**：`createUserTask` 新建走权威解析；复用既有活动任务时（Worker 重启/重复消息重放）把仍挂在申请人名下的遗留活动任务收敛到当前 `processor_id`。
  - **认领守卫**：`claimTask` 对服务请求 `Activity_Execute` 增加守卫——未受理拒绝（不得绕过受理授权）、已归属他人拒绝（须走转派）、请求已终结拒绝；仅当前履约责任人幂等放行；非服务请求流程（发布流程同名节点）不受影响。
- **验收证据**：
  - **红绿测试**：`handlers/service_request/fulfillment_task_sync_test.go` 覆盖受理同步、转派同步、重复分派幂等、无权限分派零写入、任务同步失败整体回滚、终态迟到消息不改写、跨租户隔离；`internal/services/bpmn_process_executor_assignment_test.go` 覆盖解析/认领守卫/复用收敛/真实内置模板端到端（未受理待指派 → 已受理落 processor → 确认任务归申请人 → 无残留待办）。
  - **真实 PostgreSQL**：`TestPostgresFulfillmentTaskSyncAcceptAndAssign`、`TestPostgresFulfillmentTaskSyncDeterministicConcurrency`（同版本并发分派，栅栏同时起跑，恰一个赢家且任务归属与赢家一致）PASS；既有 `TestPostgresStatusRowScope` / `TestPostgresQueueVisibility` / `TestPostgresAssignProcessor` 无回归。
  - **反向验证**：中和执行器权威解析（条件恒假）→ 解析与复用两例精确变红；中和事务同步（直接 return nil）→ 受理与回滚两例精确变红；均 `cp`+`cmp` 逐字节还原。
- **未完成边界**：存量已处于 `provisioning` 且活动任务仍挂他人的历史单据不做批量回写（禁止直接改历史任务操作者），需经一次显式转派/重派收敛；P0-A 服务目录—履约队列授权在主干不存在绑定模型（仅有 `service_request:provision` 权限与未认领可见性），需先确定目录绑定 Team/队列的权威模型与迁移方案，本轮按 Feature Freeze 不做 schema 扩张，记录为 BLOCKED 待产品决策。

## QA-0488 — 服务目录无法配置并使用专属审批链，目录级审批策略不进入服务请求审批执行链路（P0 业务能力缺失 / 审批策略治理，V19.1 · 基准 `origin/main@194b8efd2`，交付基准 `origin/main@55859e4f8`）

- **状态**：**CLOSED_VERIFIED**（2026-12-31，V19.2 验收专项补齐 T16 真实浏览器黄金路径：在 `origin/main@46b63f4677d6` 隔离 Docker 验收栈（真实 PostgreSQL 17.12 + 真实 Chromium 149 + 真实前后端接口，镜像 OCI revision=代码 SHA）上 14/14 PASS、87 checks、46 张截图、636 条 API 请求，阻断缺陷 0；证据 `docs/audits/2026-12-31-v19.2-qa0488-t16-acceptance.md` 与 `docs/audits/run-manifests/v19.2-qa0488-t16-evidence.json`；随本 PR 合并生效。真实部署/发布未授权，标 NOT_RUN）。
- **来源**：V19.1 专项「目录级审批策略闭环」——V19.0 R1 调查发现 `service_catalog_items.approval_chain_id` 是孤儿表字段（仅 seeder 写入，无路由消费），真实业务聚合根是 `service_catalogs`，该表无任何审批链绑定载体，服务请求创建时审批计划一律按租户 `service_request` 激活链生成。
- **复现**：租户建两条有效 `entity_type=service_request` 激活链（审批人不同），两个服务目录分别期望走各自审批链。修复前：①`POST /api/v1/service-catalogs` 与 `PUT /api/v1/service-catalogs/{id}` 无任何审批链入参（`dto.CreateServiceCatalogRequest` / `UpdateServiceCatalogRequest` 无 `approvalChainId`）；②`service_catalogs` 表无 `approval_chain_id` 列（`ent/migrate/schema.go` 的 `ServiceCatalogsColumns` 24 列无该项）；③`handlers/service_request/service.go` 的 `resolveServiceRequestChain` 按实体类型取**唯一**租户激活链，两个目录无法使用不同审批链；④该函数注释自陈「若需按目录项维度绑定审批链，需为 ServiceCatalog 增加 approval_chain_id 字段（schema 变更 + 迁移），列为后续独立重构项」。后果：管理员无法为不同服务目录配置不同审批策略，目录级审批治理能力完全缺失。
- **根因**：审批链配置模型的**载体选错 + 消费路径单一**。①载体：`service_catalog_items` 有 `approval_chain_id` 字段，但该表是孤儿表（无路由、无 handler、仅 seeder 写），服务请求真正关联的目录实体是 `service_catalogs`，配置无处落库；②消费：`resolveServiceRequestChain` 只按 `entity_type` 取租户级激活链，目录维度在审批策略解析链路上根本没有位置。
- **修复**（schema 变更 + 迁移 + 后端 + 前端）：
  - **schema 与迁移**：`ent/schema/servicecatalog.go` 新增 `approval_chain_id`（Optional，可空整型，0=未绑定）；`migrations/20261230_add_service_catalog_approval_chain_id.sql`（+ `_down.sql`）手写 `ALTER TABLE service_catalogs ADD COLUMN IF NOT EXISTS approval_chain_id INTEGER` 与 `(tenant_id, approval_chain_id)` 索引。取可空整型而非 NOT NULL：存量行一律 NULL 等价于未绑定，无需大表回填；该列不参与任何唯一约束，无存量重复检测与修复负担。
  - **目录写面**：`dto.CreateServiceCatalogRequest` / `UpdateServiceCatalogRequest` / `ServiceCatalogResponse` 新增 `approvalChainId`（Update 为指针：缺席=保持原值，显式 0=清除绑定）；`handlers/service_catalog` 的 entity / repository / service / handler 全链路接通。写入前校验链**属于当前租户** + `entity_type=service_request` + `status=active`，任一不满足即 HTTP 400 拒绝并给出字段级中文文案（跨租户文案不暴露该链属于哪个租户）。
  - **审批策略解析**（`handlers/service_request/approval_policy.go` 新增）：按「目录绑定 > 租户激活链 > 系统默认策略 > 免审批」四级优先级解析，结果显式区分 `catalog` / `tenant_default` / `system_default` / `no_approval` 四种来源。**只有上一级确实未配置才进入下一级**；目录绑定链失效（不存在 / 已停用 / 跨租户 / 实体类型不符 / 读取异常）或链阻塞时**失败关闭**拒绝提交，不静默降级。共享层 `ApprovalChainService` 新增 `GetChainByID`（带 `TenantIDEQ` 谓词）与 `ResolvePlanForChain`（对指定链求值，与 `ResolveApprovalPlan` 共用同一求值引擎，不引入第二套审批策略）；`resolveServiceRequestChain` 已被 `resolveApprovalPolicy` 取代并删除，避免双实现。`service_request_approvals` 仍是审批执行的单一事实源，BPMN 起流路径不变（仍从落库的审批记录读审批人）。
  - **读面如实披露**：`GET /service-catalogs` / `GET /service-catalogs/{id}` / `POST` / `PUT` 响应新增 `approvalChainId` / `approvalChainStatus`（`ok` / `missing` / `inactive` / `wrong_entity_type` / `cross_tenant`）/ `approvalChainName`。失效绑定不被静默清零——静默清零会让管理员以为配置还在生效，实际运行时是失败关闭。列表读面一次查库覆盖整页（`GetApprovalChainBindings`），不逐条目录查审批链。
  - **前端**（`itsm-frontend`）：新增 `CatalogApprovalChainSelect`（只列本租户、`entity_type=service_request`、`status=active` 的链；「使用租户默认审批策略」是显式选项而非空态）与 `CatalogApprovalChainBindingTag`（三态分清：未绑定 / 已绑定有效 / 绑定失效红色标记）；管理页创建/编辑表单接入选择器，详情页与列表列接入状态标签；提交路径显式传 `approvalChainId`（含 0，清除动作不省略键，否则后端保持原值导致清除静默失效）；目录复制**不继承**专属审批链绑定。
  - **零新增受棘轮约束的生产文件**：`handlers/` 目录数 71、`internal/services` 文件数 390、`app.go` 行数 2437、前端页面数 173、`ent/schema` 文件数 142，全部未变（新增的 `approval_policy.go` 在既有域包内，不新增域包）。
- **验收证据**：
  - **红绿测试**：新增 `itsm-backend/handlers/service_request/catalog_approval_policy_test.go`，**12/12 PASS**（SQLite），覆盖两个目录用不同审批链（T01/T02）、未绑定回退租户激活链（T03）、免审批直通（T05）、清除绑定恢复默认（T06）、跨租户拒绝（T07）、不存在链拒绝（T08）、停用链拒绝写面（T09）、绑定链后续停用时新申请失败关闭且零业务数据写入（T09/T11）、改绑不影响已生成计划（T12）、四种策略来源可区分、读取异常失败关闭。
  - **反向验证**：中和「目录绑定优先级」判定（`if false && catalogApprovalChainID > 0`，保持可编译）→ **3 例精确变红**（`TwoCatalogsUseDifferentChains`、`DisabledChainFailsClosedForNewRequests`、`PolicySourceDistinguishable`），其余 9 例仍绿（精准命中，无过度杀伤）；`cp /tmp` + `cmp` **逐字节还原一致**，`NEUTRALIZED` 计数 0；还原后 12/12 全绿。
  - **真实 PostgreSQL 17**：新增 `itsm-backend/handlers/service_request/catalog_approval_policy_postgres_test.go`，隔离库 `itsm_init_test_v19_catalog_approval`，DSN=`ITSM_V19_CATALOG_APPROVAL_DSN`。覆盖跨租户绑定拒绝、两目录各自审批人、清零回读。**同库连跑三轮全 PASS**（2.205s / 1.688s / 1.767s）；**前缀护栏负例实测拒连**（DSN 指向 `itsm_v19_r1` → fail-closed 报「拒绝连接：DSN 指向的库名不含 itsm_init_test_ 前缀」，exit 1）；未设 DSN 时 `t.Skip`。
  - **CI 守卫接线（否则只是纸面防御）**：`.github/workflows/pg-integration-guard.yml` 注入 `ITSM_V19_CATALOG_APPROVAL_DSN`、建库清单加入 `itsm_init_test_v19_catalog_approval`、执行步骤带零 SKIP 哨兵（DSN 未接上时用例会 Skip，统计 SKIP 行出现即红）、用例名加入「Verify no guard silently skipped」的重跑 `-run` 清单（否则重跑阶段不执行它、统计不到它的 SKIP）、paths 过滤补 `handlers/service_catalog/**`。本地按 CI 同样命令形态验证：**PASS=1、SKIP=0**。
  - **回归**：`handlers/service_catalog`（8.804s）、`handlers/service_request`（45.923s）、`internal/layering`（12.105s）**三包全绿、零失败**。
  - **门禁**：`go build` 三包通过（EXIT=0）；`gofumpt -l` 干净；`docs-gate` **10/10 PASS**；`static-gates` **8/8 PASS**；`gate-at-head` **0 FAIL / 0 WARN**（棘轮五项全等于基线：handlers 71 / shared_services 390 / service 0 / 前端页面 173）；C.9 Changie 门禁 PASS；Swagger 重新生成（`docs/{docs.go,swagger.json,swagger.yaml}` +63 行，仅新增 3 个 approvalChain* 字段）。
  - **HTTP 契约测试**（真实 `SetupRoutes` 入口，覆盖鉴权 + 权限码 + 路由注册 + camelCase DTO）：新增 `itsm-backend/router/service_catalog_approval_chain_route_test.go`，10 个场景全通过（创建回显 / GET 回显 / 改绑 / 显式 0 清除 / 字段缺席保持原值 / 跨租户 400 / 不存在链 400 / 已停用链 400 / 实体类型不符 400 / 失效绑定如实披露）。**该用例暴露并修复一个真实产品缺陷**：失效绑定原先不回显 `approvalChainName`（管理页无从判断该换成哪条链），修复为所有失效状态也回填 Name（跨租户除外，那会暴露他租链信息）。
  - **CI 守卫接线**（否则只是纸面防御）：`.github/workflows/pg-integration-guard.yml` 注入 `ITSM_V19_CATALOG_APPROVAL_DSN`、建库清单加入 `itsm_init_test_v19_catalog_approval`、执行步骤带零 SKIP 哨兵、用例名加入「Verify no guard silently skipped」的重跑 `-run` 清单、paths 过滤补 `handlers/service_catalog/**`。本地按 CI 同样命令形态验证：PASS=1、SKIP=0。
  - **合并后主干定向复验**（`origin/main@23f9e3d0d`，独立干净 worktree）：`handlers/service_catalog`（6.169s）、`handlers/service_request`（13.341s）、`internal/layering`（4.270s）、`router`（13.068s）**四包全绿**；真实 PostgreSQL 隔离库**同库连跑三轮全 PASS**（1.166s / 0.922s / 0.751s）；SQLite 目录策略 12 例 PASS；HTTP 契约用例 PASS。
  - **PR CI 终态**：#514 合并前 **29 SUCCESS + 2 SKIPPED、零红**（含 Trivy Gate——其红灯由独立 PR #515 修复 `ws` CVE 后消除），`mergeState=CLEAN`，必需 4 项（Lint/Build/Test/Frontend）全 SUCCESS，无自批（review 来自自动审查器 chatgpt-codex-connector，state=COMMENTED 非 APPROVED）。
  - **前端**：`npx tsc --noEmit` **0 错**；`jest --testPathPattern=service-catalogs` **13/13 PASS**（覆盖率阈值为全局 80% 口径，单目录运行必然不达标，非本批问题）。
- **浏览器黄金路径（T16）**：**14/14 PASS**（2026-12-31 V19.2 验收专项，`origin/main@46b63f4677d6`，独立 Docker 验收栈 `itsm-v19-2-accept`：pgvector/pgvector:pg17、redis:7-alpine、真实 backend(api) 与 frontend 生产镜像（postgres/redis/backend/frontend healthy，worker 进程 running 但既有健康检查误探使其显示 unhealthy）；真实 Chromium headless 149.0.7827.55）。场景与结论：T16-01 管理员创建两条不同审批链（7 checks）／T16-02 两个目录分别绑定不同链（5）／T16-03 保存刷新后列表/详情/编辑三处回显（5）／T16-04 员工提交目录A申请（4）／T16-05 员工提交目录B申请（4）／T16-06 两申请分别命中正确链且审批人互斥（7）／T16-07 审批人完成审批（6）／T16-08 审批通过进入履约（待受理队列可见 A/B 且可受理，3）／T16-09 履约人员受理并交付（7）／T16-10 员工查看终态与处理历史（5）／T16-11 未绑定目录走租户默认策略（8）／T16-12 免审批目录直通履约（8）／T16-13 失效链回显「审批链已停用」且提交 409 失败关闭零写入（11）／T16-14 跨租户绑定 400 拒绝且库内绑定未被改写（7）。全部业务动作经真实浏览器 UI；关键 HTTP 响应 34 组、PostgreSQL 快照 20 组、截图 46 张（sha256 清单入机读证据）。验收期间修正的仅为验收脚本对页面呈现与响应契约的断言（如 `/my-requests` 卡片展示目录名而非标题、履约受理入口在「待受理队列」、Playwright `resp.status()` 调用），未修改任何产品代码；`itsm-worker` 健康检查误探 8090 导致 unhealthy、WS 通知握手 403 属既有环境噪声，作为非阻断观察项登记。生产部署未授权，保持未部署。
- **遗留未解决事项（不阻断本缺陷关闭）**：V19.2 验收专项未扩大范围处理以下遗留，保持原状——`approval_level` 与 `approvers` 遗留配置仍在服务目录上保留但**不参与运行时审批决策**（运行时决策只看 `approvalChainId` → 租户链 → 系统默认）。本轮未做字段删除，删除需先评估存量数据迁移，属独立重构项。前端管理页的「审批级别」控件仍存在，**不得宣称其已参与运行时决策**。

## QA-0490 — Worker 健康检查三处失真：8090 误探长期 unhealthy、kill -0 1 假健康、K8s 无探针（P1 运行时可靠性 / 部署交付，V20.0 · 基准 `origin/main@d60f6f6c9`）

- **状态**：**CLOSED_VERIFIED**（2026-12-31，PR #519 合并 `5ff2928d9`；合并后主干干净 worktree 定向测试全绿、主干镜像 OCI revision = 合并 SHA 的 worker 在隔离栈 healthy 且三端点 200，见 `docs/audits/2026-12-31-v20.0-qa0490-worker-health.md` §7。生产部署未授权，保持未部署）。
- **来源**：V19.2 验收报告（`docs/audits/2026-12-31-v19.2-qa0488-t16-acceptance.md`）非阻断观察项——`itsm-worker` 进程 running 但容器显示 `unhealthy`。
- **复现**（隔离栈 `itsm-v20-worker-health`，镜像 `itsm-backend:v20-194b8efd2`，`ITSM_PROCESS_MODE=worker`）：
  - ① 容器继承 Dockerfile 默认 `HEALTHCHECK curl -f http://localhost:8090/api/v1/health`，worker 不监听 8090 → `State.Health.Status=unhealthy`（running=true，进程存活）。
  - ② compose worker healthcheck 为 `kill -0 1`：停 PostgreSQL 后 worker 日志持续 `pq: the database system is shutting down (57P03)` / `EOF`，`kill -0 1` 两次（间隔 15s）仍 exit 0、`running=true` → 依赖中断时假健康。
  - ③ `deploy/k8s/21-worker.yaml` 无 `livenessProbe`/`readinessProbe`、无健康端口声明（K8s 不执行 Dockerfile HEALTHCHECK）→ 集群内 worker 无任何健康信号。
- **根因**：worker 模式的健康语义缺失——进程不监听 Web API 端口（`Run()` 中 worker 分支仅等待退出信号），部署侧没有探测真实运行状态的端点；compose 为消除误报改用只证明 PID 存活的 `kill -0 1`，把误报换成了更危险的假健康。
- **修复**：
  - **进程内只读健康面**（`itsm-backend/internal/workerhealth/` 新包，默认端口 8091，`ITSM_WORKER_HEALTH_PORT` 可配、非法值 fail-fast）：`/healthz` liveness（仅运行期 + 常驻任务存活，不访问外部依赖）；`/readyz` readiness（叠加消费循环心跳 ≤45s 未过期 + PostgreSQL/command bus 存储/Redis 依赖探测成功且未过期）；`/healthz/dependencies` 依赖明细；仅 GET/HEAD，`no-store`。
  - **任务状态真实化**（`bootstrap/worker_health.go` + `app.go`）：12 个后台任务统一经 `startBackgroundTask` 登记；常驻任务提前退出/panic → failed → liveness 503；一次性任务（`service-request-approval-repair`）完成记 completed；关停退出记 stopped；`command-worker` 通过 `commandbus.Worker.SetHeartbeatHook` 在每轮迭代与租约续期续心跳，消费循环停滞会反映为 readiness 失败。
  - **部署清单**：`Dockerfile.prod` HEALTHCHECK 按 `ITSM_PROCESS_MODE` 分流（worker→`127.0.0.1:8091/readyz`，其余→`8090/api/v1/health`）；`docker-compose.prod.yml`、`deploy/docker-compose.saas.yml`、`deploy/docker-compose.saas-host.yml` worker 探针改 `/readyz`；`deploy/k8s/21-worker.yaml` 补 8091 `worker-health` 端口与 liveness/readiness 探针；`deploy/k8s/README.md` 记录语义。
  - **构建期纠正**：首版 Dockerfile 误写 compose 的 `CMD-SHELL` 导致 `docker build` 解析失败（`Unknown type "CMD-SHELL" in HEALTHCHECK`），改回 Dockerfile 支持的 `CMD` shell 形式，并在守卫测试增加 `CMD-SHELL` 反向注入断言；docs-gate 触发路径补 `deploy/docker-compose.saas*.yml`（守卫读取的被测文件）。
  - 零 schema/迁移/路由/权限码/API 契约/前端变更；C.6.4 表面棘轮五项不变。
- **验收证据**（`output/v20-worker-health/evidence/`，镜像 `itsm-backend:v20-a270a7898`，OCI revision `a270a78986128c7d4bb47099c381d4c85ecea162` = 源码 SHA）：
  - **修复前**：`prefix-worker-inspect.json`（unhealthy + 8090 探针）、`prefix-fake-healthcheck-kill0.txt`（依赖中断期间 `kill -0 1` exit 0 两次）。
  - **修复后运行时**：正常启动容器 **healthy**、`/healthz /readyz /healthz/dependencies` 均 HTTP 200（readyz 含 12 任务、3 依赖全 ok）；停 PostgreSQL → `/healthz` 仍 200，`/readyz` 503（`database`/`command_bus_storage` unhealthy），容器 ~60s 转 **unhealthy**，重启后恢复 healthy；停 Redis → `/healthz` 仍 200，`/readyz` 503（`redis: probe timed out after 3s`），容器 ~71s 转 **unhealthy**，重启后恢复 healthy。见 `postfix-baseline-healthy.txt`、`postfix-worker-inspect-healthy.json`、`postfix-postgres-{down,recovered}.txt`、`postfix-redis-{down,recovered}.txt`。
  - **单测/守卫**：`internal/workerhealth` 19/19 PASS；`internal/commandbus` 心跳 hook 2/2 PASS；`internal/bootstrap` 装配与任务状态 6/6 PASS；`internal/layering` PASS；`scripts/__tests__/worker-healthcheck.test.js` 8/8 PASS（5 个反向注入：旧 8090 探针、`kill -0 1`、`CMD-SHELL`、K8s 缺 readinessProbe、K8s `/api/v1/health`）；全量脚本守卫 195 pass / 0 fail。
  - **完整报告**：`docs/audits/2026-12-31-v20.0-qa0490-worker-health.md`。
- **未闭合**：未在真实 K8s 集群验证探针（仅清单契约守卫 + Docker 运行时验证）；消费循环停滞/任务 panic 的故障注入为单测级（未在隔离栈实机注入）；如需收敛 8091 暴露面（当前绑定全接口以适配 K8s 探 Pod IP）需集群 NetworkPolicy/Service 层；生产部署未授权。

## QA-0491 — 分离部署（api/worker 双进程）下 WebSocket 实时通知丢失：投递落在无连接的 worker 本地 hub（P1 实时通知链路，V20.0 · 基准 `origin/main@0df2bc93b`）

- **状态**：**CLOSED_VERIFIED**（2026-12-31，PR #521 合并 `a706f9288`；合并后主干干净 worktree 定向测试全绿、主干镜像 OCI revision = 合并 SHA 的容器化双进程拓扑上 Chromium 浏览器经 nginx 与直连 Next 均收到实时通知帧且 PostgreSQL 行一致，见 `docs/audits/2026-12-31-v20.0-qa0491-ws-fanout.md` §7。生产部署未授权，保持未部署）。
- **复现**（隔离栈 `itsm-v20-ws`：真实 PostgreSQL 17 + Redis 7 + `origin/main@0df2bc93b` 构建二进制 `/tmp/itsm-v20-prefix-bin`，`ITSM_PROCESS_MODE=api` 与 `worker` 分进程）：通过真实 `POST /api/v1/auth/login`、`GET /api/v1/csrf-token`、`POST /api/v1/ws/ticket` 建连 WebSocket 后 `POST /api/v1/tickets` 创建工单——`operational_commands` 中 `notification.deliver` 状态 `succeeded`、`notifications` 行落库、`notification_deliveries` 为 `in_app/sent`、`GET /api/v1/notifications` 能读到新通知，但 **WebSocket 收到 0 帧**（`verdict=FAIL_WS_PUSH_MISSING`）。同一二进制改为单进程 `all` 模式对照收到 1 帧（`PASS_WS_PUSH_RECEIVED`），变量收敛到「进程是否分离」。
- **根因**：`NewApplication()` 在 api 与 worker 进程各自创建独立的 `service.WebSocketService`/`WebSocketHub`；客户端连接只进入 api 进程，而 `commandbus.Worker`（仅 worker 进程运行）消费 `notification.deliver` 后 `pushInAppNotification` 调用 `SendToTenantUser` 推到 worker 进程本地 hub（无任何连接）。单进程 `all` 部署连接与投递同进程所以正常，生产 compose 的 api/worker 分离部署下实时推送恒丢失。
- **修复**（零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 表面棘轮五项不变）：
  - 新增 `itsm-backend/internal/wsnotify`：`Fanout` 包装本地 hub，`SendToTenantUser(tenantID,userID,msg)` 将 `Envelope{tenantId,userId,message}` JSON 发布到 Redis 频道 `itsm:ws:user-notify`（2s 超时）；发布/序列化失败自动回退本地投递并 Warn；`Run(ctx)` 在持有连接的进程订阅（`Receive` 确认订阅 + go-redis 自动重订阅）并调用 `hub.SendToTenantUser` 按租户+用户严格单播；畸形或 `tenantId<=0 || userId<=0` 的载荷 fail-closed 丢弃；无 Redis 时退化为进程内投递（单进程行为不变）。
  - `bootstrap/ws_fanout.go`：`newWSFanoutRedisClient`（`REDIS_HOST` 空或 Ping 失败返回 nil 并 Warn，成功记录 `websocket notification fanout bridged via redis`）；`startWSFanout(ctx)`（带 panic 隔离）仅在 api/all 进程启动（`Run()` 中位于 worker 分支 `return` 之后、HTTP 服务之前）。
  - `bootstrap/app.go`：`Application.WSFanout` 字段；`NotificationDeliveryCommandHandler` 注入 `wsFanout` 取代裸 hub。
- **验收证据**（`output/v20-ws-fanout/evidence/`，镜像 `itsm-backend:v20-b72da6bd7`，`sha256:9dcdc0b5…`，OCI revision `b72da6bd7d403f0ce83d2227cf16bc4c7442b06c` = 源码 SHA）：
  - **修复前/后**：`prefix-harness-result.json`（FAIL，ws 0 帧，通知已落库）、`prefix-allmode-control.json`（单进程对照 PASS 1 帧）、`postfix-harness-result.json`（双进程 PASS 1 帧，`PUBSUB NUMSUB itsm:ws:user-notify=1`）。
  - **真实浏览器端到端**（Chromium 149 headless，容器化拓扑 api+worker+frontend+仓库 nginx 配置+PG17+Redis7，五容器 healthy）：经 nginx `101` 并收到 `{"type":"notification",…}` 帧（`PASS_BROWSER_WS_PUSH_RECEIVED`），直连 Next 配置允许来源后同样 PASS；PG 中 6 条 `E2E-WS-*` 工单对应 6 条 `notifications`、6 条 `in_app/sent` 投递、6 条 `notification.deliver` 命令 `succeeded`（`e2e-browser-result.json`、`e2e-db-state.txt`、`e2e-stack-evidence.txt`）。
  - **单测/集成/反向**：`internal/wsnotify` 4/4 PASS（含真实 Redis 跨进程与跨用户/跨租户负向）；`internal/bootstrap` 2/2 PASS；`internal/layering` PASS；中和发布路径（`if true`）→ 跨进程用例精确 FAIL，`cp`+`cmp` 逐字节还原后 4/4 全绿（`postfix-neutralization-crossprocess-fail.txt`）。
  - **V19.2 WS 403 归因**：`CheckOrigin` 默认要求 `Origin == http(s)://r.Host`；隔离栈非默认端口 19450 + nginx `Host $host`（去端口）导致来源不匹配 403，配置既有部署项 `WEBSOCKET_ALLOWED_ORIGINS` 即通过（未改产品代码）；属验收环境代理/端口配置问题，非认证失败，非应用缺陷。同时更正「Next.js rewrites 不升级 WebSocket」的旧推断：配置允许来源后直连 Next 同样可升级并收帧。
  - **完整报告**：`docs/audits/2026-12-31-v20.0-qa0491-ws-fanout.md`；机读清单 `docs/audits/run-manifests/v20-qa0491-ws-fanout-evidence.json`。
- **未闭合**：Redis 启动期不可达时退化进程内模式且不会自动切回（有 Warn，需重启）；运行期发布失败回退本地（worker 本地无连接，等价该条丢失并告警）；浏览器端到端使用既有前端镜像 `itsm-frontend:v20-194b8efd2`（本轮未改前端）；P1-C 默认审批策略确定性与 P1-D 审批/履约可靠性本轮未开展（NOT_RUN）；生产部署未授权。


## QA-0492 — 实时通知通道生命周期缺陷：Redis 启动期不可达导致跨进程 WebSocket 推送永久降级（P1 实时通知链路，V20.1 · 基准 `origin/main@cc128c3dc`）

- **状态**：**CLOSED_VERIFIED**（2027-01-01，PR `#523` squash 合并为 `696206474c8e1cac5ef25da0c4894601cfa1089c`；合并后主干定向测试、真实双进程栈复验与镜像 OCI revision 对应关系全部通过，见 `docs/audits/2026-12-31-v20.1-ws-lifecycle.md` §7。生产部署未授权，保持未部署）。
- **复现**（隔离栈 `itsm-v201-ws`：真实 PostgreSQL 17（pgvector/pgvector:pg17，端口 15641）+ Redis 7（redis:7-alpine，端口 16341，启动时保持停止）+ `origin/main@cc128c3dc` 构建二进制 `/tmp/itsm-v20.1-prefix-bin`，`ITSM_PROCESS_MODE=api` 与 `worker` 分进程，`ADMIN_PASSWORD` 经种子创建管理员）：
  - ① Redis 端口未监听时启动 api/worker：日志仅一行 `redis is unreachable: websocket notification fanout stays process-local; clients connected to another api process will not receive pushed notifications`；`POST /api/v1/tickets` 后 `notifications` 落库（id=1）、`notification_deliveries` 为 `in_app/sent`、`notification.deliver` 命令 `succeeded`，但 WebSocket 收到 0 帧（`verdict=FAIL_WS_PUSH_MISSING`，`notificationPersisted=1`）。`/api/v1/health` 只有 `{status,timestamp}`，无法辨识通道降级。
  - ② 随后启动 Redis 并确认 `PING=PONG`，不重启进程再建工单：`PUBSUB NUMSUB itsm:ws:user-notify = 0`（api 进程从未订阅，worker 也不再发布）、WS 仍 0 帧（`FAIL_WS_PUSH_MISSING`，通知照常落库 id=2）、健康响应无通道字段。
  - ③ 对照：同一二进制在 Redis 可达后重启 api/worker → `PUBSUB NUMSUB = 1`、`verdict=PASS_WS_PUSH_RECEIVED`（通知 id=3），证明缺陷仅由「启动期 Redis 不可达」触发，且修复前只能靠重启进程恢复。
  - 修复前单测：新增 `TestNewWSFanoutRedisClientKeepsClientWhenRedisUnreachable` 在 `cc128c3dc` 树上运行精确 FAIL（`Expected value not to be nil`）。
- **根因**：`bootstrap.newWSFanoutRedisClient` 启动时 `Ping` 失败即 `client.Close()` 并返回 nil；`wsnotify.New(hub, nil, …)` 把 Fanout 永久置为「无 Redis」模式（`SendToTenantUser` 直接投本进程 hub——worker 进程无 WebSocket 连接，实时帧丢失），`Run` 因 `pub == nil` 立即返回、永不订阅，启动后 Redis 恢复也没有任何重建路径。此外原 `wsnotify` 没有生命周期状态、退避重建与指标，`/health`/日志无法区分「未配置 / 暂不可用 / 正常 / 恢复中」；CI 没有 Redis 服务，跨进程用例在 `ITSM_TEST_REDIS_ADDR` 未设时 `t.Skip`，真实 Redis 回归没有不可跳过的门禁。
- **修复**（零 schema / 迁移 / 权限码 / 破坏性 API 契约 / 前端变更；C.6.4 表面棘轮五项不变）：
  - `internal/bootstrap/ws_fanout.go`：配置了 `REDIS_HOST` 就总是返回短超时客户端（`DialTimeout/ReadTimeout/WriteTimeout=2s`、`MaxRetries=1`），不再在启动期因 Ping 失败丢弃客户端；`startWSFanout(ctx)`（api/all 订阅）与新增 `startWSFanoutPublisher(ctx)`（worker 发布侧探测）均绑定应用退出 `rootCtx`、带 panic 隔离。
  - `internal/wsnotify/fanout.go`（重写）：四态状态机 `disabled`（未配置）/ `unavailable`（已配置未就绪）/ `ready` / `recovering`（曾就绪后失败，退避重建）；`Run(ctx)` 订阅确认后置 ready，连接失败/EOF 置 recovering 并按 250ms→5s 指数退避重建（本次曾确认成功则回起点快速恢复）；订阅读循环用 `ReceiveTimeout` 空闲超时（5s）+ 同连接 `PING`/`PONG` 探测，连续一个空闲周期无 PONG 判定静默失联并主动重建；`RunPublisher(ctx)` 在 worker 侧周期 PING（10s，失败退避重试）刷新发布侧状态；告警日志按 30s 节流，只含事件名/状态/错误，不含租户/用户/通知正文；`Status()` 快照只含状态与计数；订阅连接在 ctx 取消或重建时关闭，`subscribed` 标志随之清零。
  - `internal/wsnotify/metrics.go`（新增）：`itsm_ws_notify_fanout_state{state}`（四态互斥 Gauge）、`itsm_ws_notify_publish_total{result}`（published/publish_failed/disabled）、`itsm_ws_notify_subscriber_reconnects_total`、`itsm_ws_notify_envelopes_delivered_total`、`itsm_ws_notify_envelopes_dropped_total{reason}`（malformed/unscoped）；标签仅有限枚举，无高基数身份数据。
  - `router/router.go` + `internal/bootstrap/app.go`：`RouterConfig.WSNotifyHealth` 注入 `wsFanout.Status()`，`/health` 与 `/healthz` 增加附加诊断字段 `wsNotify`（不改变 liveness 判定；未装配时为 nil 则字段缺席，保持响应形状）；`Run()` 的 worker 分支在 `<-rootCtx.Done()` 前调用 `app.startWSFanoutPublisher(rootCtx)`。
  - `internal/bootstrap/worker_health.go`：`METRICS_REQUIRE_AUTH=false`（与 API `/metrics` 同口径）时在只读健康端口 8091 挂载 `/metrics`，使 worker 发布侧指标可被抓取。
  - `.github/workflows/backend-ci.yml`：`test` job 新增一次性 `redis:7-alpine` 服务（127.0.0.1:56379，health-cmd `redis-cli ping`）与「Verify realtime notification fanout on Redis (QA-0492)」步骤：实际执行 4 个真实 Redis 用例，断言 `--- SKIP:` 计数为 0 且每个用例都有 `--- PASS:` 行，任一缺失或 SKIP 即 `::error::` 失败。
  - 测试：`internal/wsnotify/fanout_test.go` 新增 `TestFanoutDisabledWithoutRedis`、`TestFanoutUnavailableUntilRedisReachable`、`TestFanoutSubscriberRecoversAfterConnectionLoss`（可启停 TCP 代理模拟连接中断→恢复：订阅就绪→首帧→中断进入 recovering 且故障期无帧→恢复后免重启收到帧）、`TestFanoutSubscriberDetectsSilentConnection`（代理 Blackhole 模拟无 FIN 静默失联）、`TestFanoutPublisherReportsRedisState`；`internal/bootstrap/ws_fanout_test.go` 新增 `TestNewWSFanoutRedisClientKeepsClientWhenRedisUnreachable`（修复前失败用例）与 `TestWSNotifyLifecycleWiringInBootstrap`。
- **验收证据**（`output/v20.1-ws-lifecycle/evidence/`，完整报告 `docs/audits/2026-12-31-v20.1-ws-lifecycle.md`，机读清单 `docs/audits/run-manifests/v20.1-ws-lifecycle-evidence.json`）：
  - **修复前**：`prefix-redis-down-ws-wait.json`、`prefix-db-state-redis-down.txt`、`prefix-redis-recovered-no-restart-ws-wait.json`、`prefix-redis-recovered-numsub.txt`（NUMSUB=0 且健康无字段）、`prefix-health-redis-down.json`、`prefix-restart-control-ws-wait.json`（重启对照 PASS）、`prefix-api.log`/`prefix-worker.log`、`prefix-bootstrap-test-fail.txt`。
  - **修复后启动期不可用→恢复**（二进制 `/tmp/itsm-v20.1-postfix-bin`，同隔离 PG/Redis，`ITSM_PROCESS_MODE=api|worker`）：故障期 `postfix-down-api-health.json`（`state=unavailable, configured=true, subscribed=false`）、`postfix-down-api-metrics.txt`/`postfix-down-worker-metrics.txt`（`fanout_state{state="unavailable"} 1`）、`postfix-startup-down-ws-wait.json`（0 帧、`notificationPersisted=1`）、`postfix-startup-down-notif-query.json`（`PASS_NOTIFICATION_HTTP`）、`postfix-startup-down-db.txt`（通知/投递/命令均落库）；启动 Redis 后不重启进程：`postfix-recovery-watch.txt`（约 5–6s 转 `ready True`）、`postfix-recovered-api-health.json`、`postfix-recovered-no-restart-ws-wait.json`（`PASS_WS_PUSH_RECEIVED`）、`postfix-recovered-numsub.txt`（NUMSUB=1）、`postfix-recovered-api-metrics.txt`/`postfix-recovered-worker-metrics.txt`（`state="ready" 1`、`subscriber_reconnects_total 10`、`publish_total{result="publish_failed"} 1`）、`postfix-api-log-fanout.txt`/`postfix-worker-log-fanout.txt`（configured→degraded→ready）。
  - **修复后运行期重启→恢复**：`postfix-runtime-restart-down-watch.txt`（停 Redis 后 1s 内转 `recovering False`）、`postfix-runtime-restart-down-api-health.json`、`postfix-runtime-restart-down-ws-wait.json`（故障期 0 帧、持久化 1）、`postfix-runtime-restart-down-notif-query.json`（`PASS_NOTIFICATION_HTTP`）、`postfix-runtime-restart-down-db.txt`、`postfix-runtime-restart-down-worker-metrics.txt`（`recovering 1`、`publish_failed 2`）；重启 Redis 后 `postfix-runtime-restart-recovered-watch.txt`（约 5–6s 回 `ready True`）、`postfix-runtime-restart-recovered-ws-wait.json`（`PASS_WS_PUSH_RECEIVED`）、`postfix-runtime-restart-recovered-db.txt`（7 工单 = 7 通知 = 7 `in_app/sent` 投递 = 7 `notification.deliver` succeeded，恢复期间无丢失无重复）、`postfix-runtime-restart-log-excerpt.txt`（EOF→recovering→ready）。
  - **退出与资源释放**：`postfix-shutdown.txt`、`postfix-final-shutdown.txt`（SIGTERM api/worker 约 1s 退出；`PUBSUB NUMSUB` 1→0；端口关闭；日志 `all background tasks stopped cleanly`）；最终 DB 一致性 `postfix-final-db-state.txt`（12 工单 = 12 通知 = 12 `in_app/sent` = 12 `notification.deliver` succeeded）。
  - **单进程 all 模式回归**：`postfix-all-mode-health.json` + `postfix-all-mode-redis-up-ws-wait.json`（Redis 正常 PASS）；启动期 Redis 不可达 `postfix-all-mode-startup-down-health.json`（`unavailable`）+ `postfix-all-mode-startup-down-ws-wait.json`（`PASS_WS_PUSH_RECEIVED`，发布失败回退本地投递仍到达客户端）；启动 Redis 后 `postfix-all-mode-recovery-watch.txt`（约 3s 回 ready）、`postfix-all-mode-recovered-ws-wait.json`（PASS）、`postfix-all-mode-recovered-numsub.txt`（1→0）。
  - **幂等性**：`postfix-idempotency.txt`（把 `notification.deliver` 命令 25 重置为 pending 由 worker 重新执行：命令再次 succeeded/attempt=1，而 notifications=7、deliveries=7、`deliveries_for_cmd25`=1 保持不变）。
  - **多用户/多租户隔离**：`postfix-user-scope-isolation.json`（`PASS_USER_SCOPE_ISOLATION`：admin 收到 1 帧 `payload.userId=1`，同租第二用户 0 帧且其通知中心列表 +0）；跨用户/跨租户负向另由真实 Redis 用例 `TestFanoutCrossProcessDeliveryViaRedis` 断言。
  - **单测/集成/守卫**：`postfix-go-test-wsnotify.txt`（9/9 PASS，0 SKIP，含 4 个真实 Redis 用例）、`postfix-go-test-bootstrap.txt`（4/4 PASS）、`postfix-go-test-router.txt`（PASS，含路由权限守卫与健康端点）、`postfix-go-test-layering.txt`（71 PASS / 0 FAIL）。
  - **CI 门禁实跑**：`ci-backend-run52999583867-qa0492-step.txt`（`backend-ci` run 52999583867 的 `Verify realtime notification fanout on Redis (QA-0492)` 步骤：4/4 真实 Redis 用例 `--- PASS:`、0 SKIP、无 `::error::`；PR 29 项检查 27 pass / 2 skipping（条件未触发）/ 0 failure）。
  - **合并后主干复验**（`origin/main@696206474`）：`postmerge-go-test-wsnotify.txt`（9/9 PASS，0 SKIP）、`postmerge-go-test-bootstrap.txt`（2/2 PASS）、`postmerge-go-test-router.txt`、`postmerge-go-test-layering.txt`（ok）；主干二进制 `/tmp/itsm-v20.1-main-bin` 双进程栈 `postmerge-main-api-health.json`（`state=ready, subscribed=true`）、`postmerge-main-numsub.txt`（1）、`postmerge-main-ws-wait.json`（`PASS_WS_PUSH_RECEIVED`，1 帧，持久化 1）、`postmerge-main-notif-query.json`（`PASS_NOTIFICATION_HTTP`）、`postmerge-main-db.txt`（14=14=14）、`postmerge-main-shutdown.txt` + `postmerge-main-numsub-after-stop.txt`（退出后 1→0、端口关闭）；镜像 `itsm-backend:v20-696206474` 的 `org.opencontainers.image.revision = 696206474c8e1cac5ef25da0c4894601cfa1089c`（`postmerge-main-image-inspect.json`）。
- **未闭合**：多 API 副本 WS 票据共享治理、前端断线后权威数据对账、通知全业务覆盖矩阵、大规模连接容量、通知平台重构均不在本轮范围（未开展）；all 模式运行期（非启动期）Redis 中断时 `/api/v1/ws/ticket` 会因既有 token 吊销存储 fail-closed 返回 401，属认证层既有行为、本轮未改动（单进程兼容由启动期不可达→本地回退与恢复流程验证）；真实 K8s 与多副本拓扑未验证；生产部署未授权。

## QA-0489 — 服务请求手工交付收口失败被静默丢弃，业务已 delivered 但工作流/SLA 永久不收敛（P1-A 履约一致性，V17 · 基准 `origin/main@55859e4f8`）

- **状态**：FIXED（PR #516；2026-12-31 在最新主干 `cc128c3dc` 上重基线并复跑红→绿与全部门禁，PR 已创建、未合并/未部署）。
- **影响范围**：`POST /api/v1/service-requests/:id/status`（`provisioning → delivered` 手工交付路径）→ `handlers/service_request/service.go::UpdateStatus` → `markSLAFirstResponse` / `markSLAResolved` / `advanceDeliveryWorkflow`。
- **复现步骤**：① 建人工履约目录（`service_type=custom`）与已受理 SR；② 注入 BPMN 作业任务推进失败（`CompleteBusinessWorkTasks` 返回错误）；③ 以履约操作人调用 `PUT /api/v1/service-requests/:id/status` 置 `delivered`；④ 修复前：HTTP 200，SR 已 `delivered`，但 `operational_commands` 中零条 `service_request.delivery.finalize` 补偿命令，SLA 解决与流程作业待办失败被直接丢弃，无 worker 恢复机会（与 PR #496 已为自动交付建立的持久化补偿闭环不一致）。
- **根因**：`UpdateStatus` 的 delivered 分支直接顺序调用三个副作用并忽略其 error，未复用 `OnProvisioningFinished` 已建立的 `finalizeDeliveryFollowups` + `enqueueDeliveryFinalize` + `HandleFinalizeDeliveryFollowups` 幂等补偿链路。
- **涉及代码**：`itsm-backend/handlers/service_request/service.go`（1 处调用收敛 + 注释），测试并入既有 `itsm-backend/handlers/service_request/service_request_outbox_test.go`（零新增文件，C.6.4 产物面计数不变）；零 schema / 迁移 / 路由 / 权限码 / DTO / API 契约变更。
- **修复**：手工交付分支改为调用 `finalizeDeliveryFollowups`；失败时 `enqueueDeliveryFinalize` 入队幂等键 `sr-delivery-finalize:<requestID>` 的持久化补偿命令，由 Command Bus worker 按既有退避/dead_letter/运营重放机制收敛，交付业务结论不回滚。
- **回归用例**：`TestManualDeliveryFinalizeEnqueuesCompensationAndRecovers`（红前置：0 条补偿命令 FAIL；绿后置：入队 1 条 pending、真实 worker 恢复后 `StatusSucceeded` 且 bridge 实际调用 2 次）+ 正控制 `TestManualDeliveryFinalizeSuccessNoCompensation`（收口成功零补偿噪声）。
- **未完成边界**：补偿命令恢复依赖运行中的 Command Bus worker（bootstrap 已注册）；本轮未执行真实浏览器/最新主干镜像 VPN+VM 黄金路径复验。

## QA-0512 — 审批链 satisfied 层被服务请求投影为待审批行，条件跳过/auto_approve 反转为人工卡点（P0 审批语义一致性 / 内核公共契约，V21 · 基准 `origin/main@22a4172f5`）

- **严重程度**：P0（审批语义一致性）。服务请求域在审批链路径直接遍历 `plan.Levels` 生成审批行，忽视求值引擎的 `Status` / `Skipped` / `FallbackTriggered` 语义：条件跳过层与 `fallback=auto_approve` 层被建成 pending 审批行，并经 `enrichApprovalsWithApprovers` 补上默认角色审批人；全层 satisfied 时还会因 `approvals` 为空落回默认三级兜底。结果是管理员配置的「该层自动通过 / 仅高优先级适用」被反向执行为额外人工审批，且 `TotalLevels` 与层级编号失真。变更域则靠「ApproverIDs 是否为空」自行跳过，两域口径分叉，公共能力被重复实现。
- **影响范围**：`handlers/service_request/service.go::Create`（审批链路径投影）、`ensureChainQuorumFeasible`；内核 `dto/approval_chain_eval_dto.go`（状态词汇表与行动层级契约）、`internal/services/approval_chain_evaluation.go`（状态常量收口）；`handlers/change/service.go::resolveChangeChainPlan`（同类投影复用）。
- **复现步骤**：① 租户激活 `entity_type=service_request` 审批链：L1 必需角色不存在且 `fallback_action=auto_approve`，L2 `role=agent` 必需；创建需审批目录与 agent/manager/end_user 用户后提交服务请求。修复前：`TotalLevels=2`、`service_request_approvals` 为 2 行 pending，L1 被 enrich 成 manager 的真实待办（`AutoApproveLevelNotProjected` 修复前实测期望 1、实际 2）。② 链 L1 带 `condition_priorities=["critical"]`（服务请求求值上下文无 priority → 跳过）、L2 `role=agent`：修复前同样 2 行待审批、`TotalLevels=2`。③ 链仅 L1 且 `fallback_action=auto_approve`：修复前请求停留 `submitted` 且留 1 行 pending 审批；修复后直接 `security_approved`、0 审批行。
- **根因**：内核求值结果同时表达 `pending` / `satisfied` / `blocked` 三种层级，但公共契约缺少「哪些层需要人工审批」的统一投影。service_request 直接遍历完整 `Levels` 生成待审批行（`ensureChainQuorumFeasible` 注释声称 satisfied 不产生审批动作却未过滤）；change 用 `len(lv.ApproverIDs)==0` 启发式跳过。两域各自推断同一语义，口径必然分叉。
- **修复**（零 schema / 迁移 / 路由 / 权限码 / 破坏性 API 契约 / 前端变更；C.6.4 产物面计数不变）：
  - `dto/approval_chain_eval_dto.go`：新增 `ApprovalLevelStatusPending` / `Satisfied` / `Blocked` 唯一状态词汇表、`ApprovalLevelEval.Actionable()`（仅 pending 为真）、`ApprovalChainEvaluation.ActionableLevels()`（按原层级顺序返回 pending 层，nil 安全）。
  - `internal/services/approval_chain_evaluation.go`：求值引擎改用状态常量，行为不变。
  - `handlers/service_request/service.go`：审批链投影改用 `plan.ActionableLevels()`，只对 pending 层生成审批行并连续编号；0 个待审批层时按免审批同一语义直接置 `security_approved` / `TotalLevels=0` / `CurrentLevel=0` / `ApprovedAt=now`，不再落入默认三级兜底；`ensureChainQuorumFeasible` 改按 `Actionable()` 判定。
  - `handlers/change/service.go`：`resolveChangeChainPlan` 改用 `ActionableLevels()`，移除「ApproverIDs 为空」启发式（保留空名单防御）；行为与原语义等价，change 与 service_request 两个真实调用方共用同一内核契约。
- **回归用例**：
  - 内核：`internal/services/approval_chain_evaluation_test.go::TestApprovalChainEvaluation_ActionableLevels`（条件跳过、auto_approve、pending、blocked、nil 接收者）。
  - 服务请求：`handlers/service_request/service_request_chain_blocked_test.go::TestServiceRequest_Create_AutoApproveLevelNotProjected`、`TestServiceRequest_Create_ConditionSkippedLevelNotProjected`、`TestServiceRequest_Create_AllLevelsSatisfiedAutoApproved`（修复前精确红：`expected 1, actual 2` 与 `expected "security_approved", actual "submitted"`；`cp` + `cmp` 逐字恢复后全绿）。真实 PostgreSQL：`TestPostgres_CatalogApprovalChainBinding_ActionableLevels`（复用 `ITSM_V19_CATALOG_APPROVAL_DSN` 隔离库；函数名沿用既有批处理 `-run` 前缀以纳入 CI 零 SKIP 哨兵，经 JSONB 往返断言只落 1 行 pending 且 `approver_ids` 仅指向 L2 的 agent）。
  - 变更：`handlers/change/change_approval_chain_test.go::TestChange_SubmitChange_SatisfiedLevelNotProjected`（条件跳过层不投影为审批人）。
- **验收证据**：本地真实 PostgreSQL 17（临时容器 `127.0.0.1:25432` 库 `itsm_init_test_kernel_r1`）上 `TestPostgres_CatalogApprovalChainBinding` 与 `TestPostgres_CatalogApprovalChainBinding_ActionableLevels` 均 PASS，既有 `TestPostgresChange_ChainResolutionErrorFailsClosed` PASS；SQLite 包级回归 `go test ./handlers/service_request/ ./handlers/change/ ./internal/services/ ./internal/layering/ -count=1` 全绿；`go build ./...` 通过。
- **未闭合**：服务请求求值上下文仍未传入 `priority`（`handlers/service_request/approval_policy.go` 只填 TenantID/EntityType/RequesterID），带优先级条件的链目前恒跳过；`ResolveApprovalPlan` 对「无激活链」仍返回非哨兵 error 迫使调用方两段查询；BPMN `approval_chain_task` 仍原样输出含 satisfied 层的 levels JSON，若后续流程按该 JSON 生成人工任务需同样按本契约过滤。CI 真实 PG 执行结果待 PR 运行回填。
## QA-0495 — 审批链审批人解析基础设施异常被静默降级为 auto_approve（P0 审批决策语义安全性 / Kernel K1.1 P0-A · 基准 `origin/main@33c8df02f`）

- **状态**：FIXED（PR 待创建；隔离树 `/private/tmp/itsm-k11-p0a`；基于最新主干 `33c8df02f`，不依赖未合并的 PR #529）。
- **严重程度**：P0（不变量 3「求值异常不得静默降级为自动审批」被破坏）。`EvaluateApprovalChain` 将 `resolveChainApprovers` 返回的**全部**错误一律当作「该层无审批人」并触发 fallback：当管理员为必需层配置 `fallback_action=auto_approve`（或 `escalate` 兜底解析异常）时，只要数据库查询失败或上下文取消/超时，该层即被判为 `satisfied`，整条链返回 `Passed=true, Blocked=false, err=nil`，必要审批被静默放行。同时 `usersByRole` 使用 `context.Background()` 查询，完全丢弃调用方 ctx 的取消与超时。
- **影响范围**：`itsm-backend/internal/services/approval_chain_evaluation.go`（`EvaluateApprovalChain`、`resolveChainApprovers`、`resolveReviewMembers`、`usersByRole`）；所有消费审批链求值的业务域（change、service_request、BPMN `approval_chain_task`）共享同一内核引擎。
- **复现步骤**：① 创建租户与激活审批链，L1 必需 `Role="group:managers"`、`FallbackAction="auto_approve"`；② 以已取消的 ctx 调用 `EvaluateApprovalChain`（真实 PG 上 `ExpandGroupsToUsers` 查询返回 `context.Canceled`）；③ 修复前实测 `err=nil`、`plan.Passed=true`、`plan.Blocked=false`、`plan.Levels[0].Status="satisfied"`（测试 `TestEvaluateApprovalChain_InfraErrorDoesNotAutoApprove` / `TestPostgresApprovalEvalInfraFailClosed` 期望 error 却返回 nil）。角色路径 `Role="manager"` 同样因 `usersByRole` 忽略 ctx 而继续求值（`TestEvaluateApprovalChain_UsersByRoleRespectsContext` 修复前红）。
- **根因**：内核未区分「配置/业务不可用（审批人停用、角色不存在、部门不存在）」与「基础设施异常（DB 故障、ctx 取消/超时）」；前者才属于 fallback 策略的适用域，后者必须返回 error 失败关闭。
- **修复**（零 schema / 迁移 / 路由 / 权限码 / 破坏性 API 契约 / 前端变更；未新增 `internal/services/*.go`，C.6.4 产物面计数不变）：
  - 审批人解析器与求值器共享 `approver.QueryError`，保留底层错误链，由 `isInfraResolverError` 识别查询异常和上下文取消、超时；
  - `resolveChainApprovers` 对指定审批人查询（仅 `ent.IsNotFound` 归为配置不可用）、`group:`、`role:`/默认角色名、`review:` 成员查询的 DB 错误包装为基础设施异常；部门、团队、临时团队、项目、金额及指定兜底审批人查询失败时返回错误，保留正常查询无人可审时的 fallback 语义；
  - `EvaluateApprovalChain` 在步骤审批人与 `escalate` 兜底审批人解析遇到基础设施异常时立即返回 error 失败关闭，不再进入 fallback；
  - `usersByRole` 改为接收并传递调用方 `ctx`，不再使用 `context.Background()`；`resolveReviewMembers` 的成员用户查询仅在 NotFound 时跳过，其余 DB 错误失败关闭。
- **回归用例**（测试并入既有 `internal/services/approval_chain_evaluation_test.go`）：
  - `TestEvaluateApprovalChain_InfraErrorDoesNotAutoApprove`（group + auto_approve + cancel ctx）
  - `TestEvaluateApprovalChain_UsersByRoleRespectsContext`（role + cancel ctx）
  - `TestEvaluateApprovalChain_ConfigUnavailableStillAutoApproves`（正常配置语义控制组，不制造假修复）
  - 真实 PostgreSQL 17：`TestPostgresApprovalEvalInfraFailClosed`（复用同包 `newCILinkPostgresSchema` 隔离 schema 夹具；取消 ctx 失败关闭 + 正常 ctx 下 auto_approve 兼容），已加入 `pg-integration-guard.yml` 批处理 `-run` 选择器，由零 SKIP 哨兵保证执行。
  - 修复前 RED：恢复旧 `approval_chain_evaluation.go` 后前两例精确 FAIL（`An error is expected but got nil`），控制组 PASS；`cp` + `cmp` 逐字恢复修复版后全绿。
  - K1.2 复验（PR #532，基于 `ba12517b0`）在隔离 PostgreSQL 17 事务中触发唯一约束冲突，保持调用上下文有效。原实现的五种解析路径将查询失败判作 `satisfied`，指定兜底审批人路径丢失错误。修复后 `TestPostgresApprovalEvalInfraFailClosed` 六个子用例均返回空计划并保留 SQLSTATE 25P02，零跳过。正常连接下同一配置继续按显式策略自动通过或阻塞。
- **未闭合**：`ResolveApprovalPlan` 对「无激活链」仍返回非哨兵 error（P1-A）；BPMN `approval_chain_task` 输出完整 `levels` 与 `blocked`/`pending_level` 的消费者契约另案审查（P0-C）。
## QA-0496 — BPMN 审批链任务 priority 非字符串被静默转空串，条件审批层遭跳过（P0 求值上下文完整性 / Kernel K1.1 P0-B · 基准 `origin/main@33c8df02f`）

- **状态**：FIXED（PR 待创建；隔离树 `/private/tmp/itsm-k11-p0b`）。
- **严重程度**：P0（求值上下文完整性）。`service/bpmn/approval_chain_handler.go::resolvePlan` 用 `GetStringFromVars(variables, "priority")` 读取优先级，非 string 类型一路静默返回 `""`；求值引擎 `stepAppliesToContext` 把空串判为 `priority_not_match`，带 `ConditionPriorities` 的必需层被当作条件跳过（`satisfied`）。类型错误因此变成静默绕过必要审批。
- **priority 来源/类型/默认值/匹配规则核查（P0-B 证据）**：
  - `change`：`ent/schema/change.go` 定义 `priority` 为 string、`Default("medium")`；`handlers/change/service.go::SubmitChange` 传数据库实体 `c.Priority` 给 `resolveChangeChainPlan`，属可信业务数据。
  - `service_request`：`ent/schema/service_request.go` 无 `priority` 字段，`handlers/service_request/approval_policy.go` 构造 `ApprovalEvalContext` 仅填 TenantID/EntityType/RequesterID；带 `ConditionPriorities` 的 `service_request` 链会命中 `priority_not_match`。是否给服务请求引入优先级字段属产品决策，本轮不新增未经确认的审批策略，登记为未闭合边界。
  - `BPMN approval_chain_task`：变量约定 `priority (string, 可选)`；`GetStringFromVars` 仅接受 string，其余静默空串。
  - `stepAppliesToContext`：大小写不敏感、白名单语义（`strings.EqualFold(strings.TrimSpace(...))`），非空优先级仅在白名单内匹配；金额条件为闭区间且 0 表示无限制。
- **影响范围**：`service/bpmn/approval_chain_handler.go`（BPMN Service Task 求值入口）；`internal/services/approval_chain_dynamic_level_test.go`（优先级匹配/不匹配/缺失/非法值验收矩阵）。
- **复现步骤**：调用 `approval_chain_task / resolve_plan`，`variables["priority"] = 3`（数字）；修复前 `err=nil`、resolver 被调用且收到 `priority=""`，链上带 `ConditionPriorities` 的必需层被跳过（`TestApprovalChainHandler_InvalidPriorityTypeFailsClosed` 修复前 `An error is expected but got nil`）。
- **修复**（零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；不新增优先级词表，保持合法条件策略兼容）：`resolvePlan` 在 `priority` 变量存在且非 nil 时严格校验其必须为 string，否则返回 error 阻塞流程并拒绝调用 resolver；缺失或 nil 仍按可选语义为空串。
- **回归用例**：`TestApprovalChainHandler_InvalidPriorityTypeFailsClosed`（修复前 RED、修复后 GREEN、`cp` + `cmp` 逐字还原）；`TestStepAppliesToContext_TableDriven` 补齐 `priority missing` 与 `priority invalid value` 两例，连同既有匹配/不匹配/大小写不敏感构成完整矩阵；`go test ./service/bpmn/ ./internal/services/` 相关用例全绿。
- **未闭合**：`service_request` 无 priority 字段（见上）；`ResolveApprovalPlan` 无激活链的非哨兵错误（P1-A）；BPMN `blocked=true` 仍返回 Success 另案处理（P0-C）。
## QA-0497 — BPMN approval_chain_task 在 blocked 时仍返回成功，阻塞层进入自动通过流程（P0 BPMN 投影一致性 / Kernel K1.1 P0-C · 基准 `origin/main@33c8df02f`）

- **状态**：FIXED（PR 待创建；隔离树 `/private/tmp/itsm-k11-p0c`）。
- **严重程度**：P0（「blocked 层不得进入自动通过流程」不变量被破坏）。`service/bpmn/approval_chain_handler.go::resolvePlan` 在 `blocked=true` 时仍返回 `Success=true, err=nil`，仅把 `blocked` 放入输出变量；而流程引擎 `internal/services/bpmn_service_task_command_handler.go` 只在 `handler.Execute` 返回 `err != nil` 时阻塞/重试 ServiceTask，`result.Success` 不参与推进判定。因此必需层缺少审批人而触发 `block`/`auto_reject` 时，流程会继续向下流转，等价于自动通过。
- **生产/消费链路核查（P0-C 证据）**：
  - 生产端：`service/bpmn/approval_chain_handler.go::resolvePlan` → `dto.ServiceTaskResult.OutputVars{chain_id, levels, passed, pending_level, blocked}`（`levels` 为完整求值结果 JSON 字符串，来自 `internal/services/approval_chain_resolver_adapter.go` 的 `json.Marshal(plan.Levels)`）。
  - 消费端：全仓检索 `"levels"` / `"pending_level"` / `approval_chain_task` 后确认，生产代码中**没有**按 `levels` 生成人工审批任务的消费者；唯一额外读取 `ResolveApprovalPlanRaw` 的是 `internal/services/approval_chain_shadow.go` 影子对比及测试。因此当前不存在「satisfied 层产生人工待办」或「按 levels 重复生成任务」的实缺陷，完整 `levels` 保留供审计与诊断。
  - 重复任务防护：`bpmn_service_task_command_handler.go` 以 `_serviceTaskExecutedOccurrences` 完成凭据与 `_serviceTaskCompletedOccurrences` 事务内 CAS 判定跳过重复副作用（非本轮改动）。
- **影响范围**：`service/bpmn/approval_chain_handler.go`（blocked 分支）；`service/bpmn/approval_chain_handler_test.go`（新增阻塞与控制组用例）。
- **复现步骤**：mock resolver 返回 `blocked=true, passed=false, pending_level=1`，调用 `approval_chain_task / resolve_plan`；修复前 `err=nil`、`result.Success=true`，流程引擎据此推进（`TestApprovalChainHandler_BlockedFailsClosed` 修复前 `An error is expected but got nil`）。
- **修复**（零 schema / 迁移 / 路由 / 权限码 / 输出 JSON 字段变更；历史流程契约兼容）：`blocked=true` 时记录 Error 日志并返回 error 阻塞流程；`levels` / `blocked` / `pending_level` 等输出字段在非阻塞路径完全不变，全层 `satisfied` 仍按既有语义放行。
- **回归用例**：`TestApprovalChainHandler_BlockedFailsClosed`（修复前 RED、反向验证 RED、修复后 GREEN）、`TestApprovalChainHandler_AllSatisfiedStillSucceeds`（控制组，防「一律拒绝」假修复）；`go test ./service/bpmn/ -count=1` 全包 PASS。
- **未闭合**：`dto.ApprovalChainEvaluation.ActionableLevels()` 公共契约尚未进入主干（PR #529 未合并），因此本轮未向 BPMN 输出新增 `actionable_levels` 字段；合并后如需由 BPMN 生成人工任务，必须复用该契约而非重复遍历 `levels`。
## QA-0498 — ResolveApprovalPlan 无激活链与基础设施异常不可区分，调用方重复两段式查询（P1 解析错误契约 / Kernel K1.1 P1-A · 基准 `origin/main@33c8df02f`）

- **状态**：FIXED（PR 待创建；隔离树 `/private/tmp/itsm-k11-p1a`）。
- **严重程度**：P1（审批策略来源判定歧义 + 重复查询竞态）。`ResolveApprovalPlan` 对「租户未配置/不存在/已停用激活审批链」返回普通 `fmt.Errorf`，与数据库查询失败、策略求值失败、上下文不合法完全无法区分；`change` 与 `service_request` 为避免把数据库抖动误认为「无审批策略」，各自先调 `FindActiveChainByEntityType` 再调 `ResolveApprovalPlan`，造成重复查询及两次查询间链被并发删除/停用的竞态。
- **六场景审查结论（P1-A 证据）**：
  - 未配置 / 链不存在 / 已停用：`FindActiveChainByEntityType` 返回 `(nil, nil)`，旧 `ResolveApprovalPlan` 返回普通 error（与本应失败关闭的异常同形）；
  - 数据库查询失败：返回原始 Ent error；
  - 策略求值失败：返回 `EvaluateApprovalChain` 的 error（含 QA-0495 修复的基础设施异常失败关闭）；
  - 租户或资源上下文不合法：旧实现无入口校验，`tenantID<=0` / `entityType` 空白会直接落库查询。
- **影响范围**：`dto/approval_chain_eval_dto.go`（公共哨兵）、`internal/services/approval_chain_evaluation.go`（`ResolveApprovalPlan`）、`handlers/service_request/approval_policy.go`（第二级租户默认链）、`handlers/change/service.go::resolveChangeChainPlan`；`handlers/change/change_approval_chain_test.go` 中 `noChainResolverStub` 随新契约更新。
- **修复**（零 schema / 迁移 / 路由 / 权限码 / HTTP API 契约 / 前端变更；不新增跨层依赖）：
  - `dto.ErrNoActiveApprovalChain` 作为「合法空策略」公共哨兵，语义明确区别于基础设施异常；
  - `ResolveApprovalPlan` 入口校验 `tenantID>0` 且 `entityType` 非空，无激活链时返回 `fmt.Errorf("%w: ...", dto.ErrNoActiveApprovalChain)`；
  - `service_request/approval_policy.go` 与 `change/service.go` 均改为单次调用 `ResolveApprovalPlan` + `errors.Is(err, dto.ErrNoActiveApprovalChain)`：无链进入系统默认/旧逻辑，其余 error 一律失败关闭；`FindActiveChainByEntityType` 接口方法保留仅为兼容既有 stub 与分层契约。
- **回归用例**：
  - 内核：`TestResolveApprovalPlan_NoChainSentinel`（修复前 RED：`Target error should be in err chain`）、`TestResolveApprovalPlan_DBErrorIsNotNoChain`、`TestResolveApprovalPlan_InvalidContextFailsClosed`；反向验证恢复旧实现后精确 RED、`cp` + `cmp` 逐字还原后 GREEN。
  - 真实 PostgreSQL 17：`TestPostgresResolveApprovalPlanErrorContract`（激活链命中、跨租户无链哨兵、停用链哨兵、取消 ctx 非哨兵），已加入 `pg-integration-guard.yml` 批处理 `-run` 选择器纳入零 SKIP 哨兵；既有 `TestPostgres_CatalogApprovalChainBinding` 与 `TestPostgresChange_ChainResolutionErrorFailsClosed` 均 PASS。
  - 包级回归：`go build ./...`、`go test ./handlers/change/ ./handlers/service_request/ ./internal/services/ ./internal/layering/ -count=1` 全绿；`noChainResolverStub` 改为返回公共哨兵后 `TestChange_SubmitChange_NoChainStillFallsBack` 与 `TestChange_SubmitChange_ChainResolutionErrorFailsClosed` 均通过。
- **未闭合**：BPMN `ApprovalChainResolverAdapter.ResolveApprovalPlanRaw` 仍将无激活链作为 error 阻塞流程，是否改为无审批策略需产品确认；`FindActiveChainByEntityType` 接口方法尚未从两域契约中移除（受分层白名单约束，留待后续收敛）。
## QA-0499 — 服务请求缺少 priority，带 conditionPriorities 的必需审批层被永久跳过（P0 求值上下文完整性 / 内核 K1.1 P0-B 续）

- **状态**：FIXED（PR 待创建；隔离树 `/private/tmp/itsm-k12-srprio`；基线 `origin/fix/kernel-approval-levels`@`c6cc422a8`（PR #529），依赖 #529 先合并）。
- **严重程度**：P0（审批绕过）。`service_requests` 表既无 `priority` 列，`dto.CreateServiceRequestRequest` 也不接收 priority，`handlers/service_request/approval_policy.go::resolveApprovalPolicy` 构造的 `dto.ApprovalEvalContext` 只填 TenantID/EntityType/RequesterID。求值引擎 `stepAppliesToContext` 对「带 ConditionPriorities 但上下文 priority 为空」的层判定 `priority_not_match` 并整层跳过（`satisfied`）。后果：管理员在服务请求审批链上配置的「紧急件加审」层**永不生效**，紧急件与普通件走同一条审批路径——必要审批被静默绕过，且读面无任何异常可查。
- **影响范围**：`ent/schema/servicerequest.go`、`dto/service_dto.go`、`handlers/service_request/{entity,handler,service,approval_policy,repository_impl}.go`、`itsm-backend/migrations/20270101_add_service_request_priority.sql`（+_down.sql）、`handlers/service_request/service_request_priority_test.go`。
- **复现步骤**：① 创建 entity_type=service_request 的激活审批链，L1 必需 `ConditionPriorities=["urgent"]`、L2 无条件；② 以 priority=urgent 提交服务请求；③ 修复前实测该申请只生成 L2 一层待办（L1 因上下文缺 priority 被跳过），紧急件加审被静默丢弃。修复后 L1 正常产生待办。反向验证：中和「上下文携带 priority」这一处后，`TestServiceRequest_Create_PriorityConditionEvaluatesAgainstRequestPriority` 精确由 PASS 转 FAIL（期望 2 层实际 1 层）。
- **根因**：求值上下文的完整性责任落在调用方，但服务请求侧从未提供 priority 数据源——既无持久化列，也无 DTO 字段与写入口校验，属于「引擎支持了条件语义，但业务域没有喂数据」的类型错误。叠加一处既有缺陷：服务请求投影按过滤后的下标分配步骤标签与层级编号（`stepLabels[i]`），条件跳过后链上后续层会拿到靠前的标签（如链上 L2 拿到 manager），而审批资格判定 `checkEligibility` 按标签匹配角色，导致该层实际配置的审批人（如 agent）被判无资格，形成「无人可批」死锁。
- **修复**（零路由 / 权限码 / 破坏性 API 契约变更；ent schema 变更已按规范重新生成 `ent/`（8 个文件）并配套手写 SQL 迁移）：
  - `ent/schema/servicerequest.go`：新增 `priority` 字段（NOT NULL、默认 `medium`），取值口径与工单一致（low|medium|high|critical|urgent），不另立词表；
  - `itsm-backend/migrations/20270101_add_service_request_priority.sql`（+_down.sql）：手写迁移，`ADD COLUMN IF NOT EXISTS` 幂等，附非法值兜底归一与 `(tenant_id, priority)` 索引；不参与唯一约束，无存量重复检测负担；
  - `dto/service_dto.go`：请求 DTO 新增 `priority`（`oneof=low medium high critical urgent`），响应 DTO 与 `ToServiceRequestResponse` 补 `priority`（后端恒定返回，满足前端 `ServiceRequestRaw.priority` 契约）；
  - `handlers/service_request/entity.go` / `repository_impl.go`：领域实体与读写全链路映射 priority（创建、幂等创建、更新三处写入口 + 读回）；
  - `handlers/service_request/handler.go`：`normalizeCreateServiceRequest` 归一优先级（顶层字段优先，兼容 `formData.priority`，缺省归一 `medium`）；
  - `handlers/service_request/service.go`：`Create` 校验优先级合法性（非法值失败关闭，不静默修正——把紧急件当普通件求值同样等于绕过该层审批）；
  - `handlers/service_request/approval_policy.go`：`resolveApprovalPolicy` 接收 priority 并写入 `dto.ApprovalEvalContext.Priority`，条件审批层按请求自身优先级求值；
  - `handlers/service_request/service.go`：步骤标签与审批行 Level 改按链**原层级**（`lv.Level`）分配，不再用过滤后下标，消除条件跳过后的标签错位死锁。
- **回归用例**：
  - `TestServiceRequest_Create_PriorityConditionEvaluatesAgainstRequestPriority`（urgent 命中 → 两级待办，审批人分别为链内 manager/agent；修复前精确红）
  - `TestServiceRequest_Create_PriorityConditionSkipsOnNonMatch`（low 不命中 → L1 按条件跳过，只剩 L2，合法条件策略不被破坏）
  - `TestServiceRequest_Create_PriorityPersistedAndDefaulted`（缺省落 medium、非法值拒绝）
  - `TestServiceRequest_Create_ReplayKeepsOriginalPriority`（重复提交：同一幂等键重放返回既有申请，不得用新载荷的 priority 覆盖已落库值——否则一次重放就能把已按 urgent 审批的申请降级为 medium）
  - 真实 PostgreSQL 17：`TestPostgres_CatalogApprovalChainBinding_PriorityContext`（列建成与落库、urgent 命中/ low 跳过的求值闭环、缺省落库、跨租户读取拒绝），与既有 `TestPostgres_CatalogApprovalChainBinding`、`..._ActionableLevels` 同库同轮 PASS；用例名沿用既有 `-run` 前缀，自动纳入 `pg-integration-guard.yml` 批处理零 SKIP 哨兵。
  - 反向验证：中和「上下文携带 priority」后精确转红，`cp` + `cmp` 逐字还原修复版后全绿。
- **未闭合**：
  - 本 PR 以 PR #529（QA-0512）为基线，#529 合并后本 PR 可直接合并；两者在 `handlers/service_request/service.go` 有文件重叠（改动位置不同），合并顺序为 #529 → 本 PR。
  - 步骤标签与链层级的语义错配本身（标签是服务请求三级语义 `manager/it/security`，链的角色是 `manager/agent` 等）仍需产品确认口径：当前按链层级位置分配标签，链若使用第 4 种角色仍落到 `security` 标签，属既有设计的延伸风险。
  - 服务请求的 priority 尚无独立更新接口（仅创建时写入）；后续如需调整优先级需另行设计并同步审批链重算语义。
## QA-0507 — 服务请求申请表单无优先级输入项，条件审批层在真实用户路径上永不触发（P1 前端功能闭环 / Kernel K1.2 P1-A）

- **状态**：FIXED（PR #543 已创建，head `9ea68ff10`；真实浏览器 E2E 2/2 PASS，隔离栈 PG 实测 `priority=urgent / total_levels=3 / current_level=1`、审批行三级齐备；基线 `origin/fix/k12-service-request-priority`@`118832959`（PR #538），依赖 #538 先合并）。
- **严重程度**：P1（产品能力未闭环，非审批绕过）。后端 QA-0499（PR #538）已把 `priority` 接入审批求值上下文，带 `condition_priorities` 的必需审批层按申请自身优先级求值；但前端**申请表单完全没有优先级输入项**，且 API 层 `createServiceRequest` **不透传 `priority`**，导致所有真实用户提交一律落到缺省 `medium`。后果：管理员配置的「紧急件加审」层在生产路径上永不触发——后端能力可用但用户无法触达，K1.1 的审批求值上下文完整性在端到端链路上仍是断的。另有一处词表分叉：前端 `types/service-catalog.ts` 的优先级类型只有 `low|medium|high|urgent`（缺 `critical`），与后端 `oneof=low medium high critical urgent` 不一致；`types/approval-chain.ts` 的条件优先级词表同样只有 4 档（缺 `urgent`），管理员在审批链配置界面无法选择 `urgent`。
- **影响范围**：`itsm-frontend/src/app/(main)/service-catalog/request/[id]/page.tsx`（申请表单）、`itsm-frontend/src/lib/api/service-catalog-api.ts`（提交载荷）、`itsm-frontend/src/lib/api/service-request-api.ts`（响应类型）、`itsm-frontend/src/types/service-catalog.ts`（词表单一来源）、`itsm-frontend/src/app/(main)/service-catalog/__tests__/request-priority.test.tsx`（新增）。
- **复现步骤**：① 目录绑定一条带 `condition_priorities=["urgent"]` 必需层的服务请求审批链；② 以普通员工身份在浏览器打开 `/service-catalog/request/<id>` 申请页；③ 修复前表单无「优先级」字段，无法选择任何优先级；④ 即使手工在网络层构造 `priority: "urgent"`，API 层 `createServiceRequest` 的 payload 也不含该字段（payload 白名单里没有 priority），后端仍按缺省 `medium` 求值 → 紧急件加审层被跳过。
- **根因**：K1.1 的 #538 把 priority 做成了「后端单方面能力」，但没有同步前端契约——`CreateServiceRequestRequest`（前端）虽已有 `priority?` 字段，词表却与后端不一致且缺 `critical`；表单未渲染该字段；API 层构造 payload 时未透传。三个缺口叠加，后端能力在真实用户路径上不可达。
- **修复**：
  - `src/types/service-catalog.ts`：新增单一来源 `SERVICE_REQUEST_PRIORITIES`（5 档）与 `ServiceRequestPriority` 类型，替换此前散落的两份 4 档字面量词表，`ServiceRequest.priority` 与 `CreateServiceRequestRequest.priority` 统一引用；
  - `src/lib/api/service-request-api.ts`：`ServiceRequest` 响应类型补 `priority?: ServiceRequestPriority`（此前该类型无此字段，响应数据到不了消费方）；
  - `src/app/(main)/service-catalog/request/[id]/page.tsx`：申请表单新增「优先级」选择项（默认 `medium`，与后端缺省归一一致），提交时写入载荷**顶层** `priority` 字段（后端 `CreateServiceRequestRequest` 优先读顶层，缺失才回退 `formData.priority`，放顶层避免被自定义表单字段覆盖）；
  - `src/lib/api/service-catalog-api.ts`：`createServiceRequest` 的 payload 补 `priority` 透传（此前 payload 白名单不含该字段，表单选的值到不了后端）。
- **回归用例**：
  - `src/app/(main)/service-catalog/__tests__/request-priority.test.tsx::申请表单提供优先级选择并随载荷提交`（修复前精确红：`Unable to find a label with the text of: 优先级`）；`::优先级可选项覆盖后端全部五档`（五档齐全，含此前缺失的 `critical` 与 `urgent`）。
  - `src/lib/api/__tests__/service-catalog-api.test.ts::createServiceRequest` 组内新增 3 例（priority 透传顶层 / 未指定时不透传由后端归一 / critical 档可透传），并入既有测试文件（零新增产物面文件）。
  - 反向验证：中和 API 层 `priority: request.priority` 一行后，API 层 2 例精确转红（`把 priority 透传到请求体顶层`、`critical 档位可透传`），`cp` + `cmp` 逐字还原后全绿；表单层用例在 API 层中和时仍绿——据此补齐了 API 层用例（先只写表单层用例时反向验证未转红，暴露出 API 层透传未被覆盖的盲区）。
- **未闭合**：`src/types/approval-chain.ts` 的 `APPROVAL_CONDITION_PRIORITIES`（审批链条件优先级词表）仍是 4 档且缺 `urgent`，管理员在审批链配置界面无法选择 `urgent` 条件——与本条同源但属审批链配置界面，不在本 PR 范围，留作独立条目；服务请求详情页仍未展示 priority 字段（后端响应已带），前端可读性缺口留作后续。
## QA-0502 — CMDB 更新 CI 关系时 relationshipType 被静默忽略，PUT 返回成功但数据库类型不变（P1，API 成功但状态错误）

- **状态**：FIXED（本 PR 待合并；未部署）。
- **来源**：CMDB 关系更新写路径核对：`dto.UpdateCIRelationshipRequest` 提供 `relationshipType` 字段，前端 `UpdateRelationshipRequest` 也声明了该字段，但服务层校验后未写入更新 builder。
- **影响范围**：`PUT /api/v1/cmdb/relationships/{id}`（路由 `router/cmdb_routes.go`）→ `ProductionService.UpdateCIRelationship` → `CIRelationshipService.UpdateCIRelationship`（`itsm-backend/internal/services/ci_relationship_service.go`）。
- **复现步骤**：创建 `depends_on` 关系后调用 `PUT /api/v1/cmdb/relationships/{id}`，请求体 `{"relationshipType":"hosts"}`。修复前：HTTP 200、`code=0`、响应 `data.relationshipType=depends_on`，数据库 `ci_relationships.relationship_type` 仍为 `depends_on`；调用方看到成功却拿不到任何变更。
- **根因**：`UpdateCIRelationship` 对 `req.RelationshipType` 调用了 `validateRelationshipType`，但随后构造的 `UpdateOneID(...).Where(TenantIDEQ(...))` 只写入 `strength` / `impact_level` / `description` / `metadata` / `is_active`，漏掉 `SetRelationshipType`，校验后的关系类型被静默丢弃。同文件的创建路径 `CreateCIRelationship` 正常写入该字段，因此创建、更新两条路径语义不一致。
- **修复**：`UpdateCIRelationship` 在更新 builder 中按请求写入 `SetRelationshipType(string(*req.RelationshipType))`。既有词表校验（非法类型 400，不落库）与 `(tenant_id, source_ci_id, target_ci_id, relationship_type)` 唯一约束（变更为已存在类型时 409 冲突，不改写原值）保持不变；仅更新类型时不覆盖其他字段（如 strength）。零 schema / 迁移 / 路由 / 权限码 / DTO / 前端变更。
- **验收证据**：
  - **红绿测试**（新增 `itsm-backend/handlers/cmdb/relationship_update_type_test.go`，经 Gin + 真实 `ProductionService`/`CIRelationshipService` 入口）：修复前 `TestUpdateCIRelationship_PersistsRelationshipType` 精确失败（期望 `hosts`，HTTP 响应与数据库均为 `depends_on`），`TestUpdateCIRelationship_TypeChangeToDuplicateIsConflict` 精确失败（期望 409，实际 200 返回旧值）；`TestUpdateCIRelationship_InvalidTypeRejected` 作为既有校验守卫保持 PASS。修复后 3/3 PASS。
  - **反向验证**：仅摘除 `SetRelationshipType` 新增块（保持可编译）→ 上述 2 例精确变红、守卫例仍绿；`cp` 备份 + `cmp` 校验逐字节还原一致，还原后 3/3 PASS。
  - **真实 PostgreSQL**：本机隔离 PostgreSQL 14.18（库名 `itsm_init_test_qa0502_cmdb_reltype`，仅监听 127.0.0.1:55432）走同一 HTTP 入口验证：合法 `depends_on → hosts` 持久化且 `strength=critical` 未被覆盖；非法类型 400 且不改库；变更为已存在类型返回 409（PG `23505` 唯一约束 `cirelationship_tenant_source_target_type`）且不改库，`TestPostgresQA0502CIRelationshipTypeUpdate` PASS（1.13s）；`psql` 回查落库行 `id=1 hosts/critical`、`id=2 connects_to/critical`。该临时 PG 用例未入库（未配置 CI 守卫的 PG 用例会静默 skip，不制造假绿）。
  - **回归**：`go build ./...` PASS；`go test ./handlers/cmdb/ ./internal/layering/ -count=1` 两包 PASS；`go test ./internal/services/ -run 'CIRelationship|Relationship' -count=1` PASS。
  - **门禁**：`docs-gate --strict` 10/10 PASS；`static-gates` 8/8 PASS；`gate-at-head.sh` C.6 判定行一致、0 FAIL/0 WARN；`node scripts/changelog/validate.js --base origin/main` PASS；`git diff --check` 干净；C.6.4 表面棘轮五项均等于基线（新增测试在既有 handlers/cmdb 域内，未扩张域包或共享服务文件数）。

## QA-0513 — 已连接流程被设计器误判为悬空，阻断部署（P0）

- 状态：已复现并本地修复，待合并后复验。影响流程设计器的保存校验、部署校验及节点可达性。
- 不变量：合法顺序流的图形端点在画布转换后必须保留，真正缺少端点的连线继续阻断部署。
- 复现：空白流程的开始与结束之间插入指定经理的审批任务。后端 lint 返回零错误，页面报告连线缺端点和节点不可达各两项，确认部署后定义数仍为零。
- 根因与修复：BPMNDesigner 的轻量投影遗漏顺序流自身的 source 和 target。补齐两端 ID 并在 ConnectivityElement 声明类型，沿用原连通性和后端语义检查。
- 回归：BPMNDesigner.apply.test.tsx 从画布 API 调用校验。旧实现对完整连线误报两项，修复后通过，移除终点仍被拦截。反向覆盖旧组件重新失败。
- 证据：[C11 设计与执行验收](../audits/2027-01-02-c11-history.md)。
## QA-0515 — 目录自定义表单可占用 priority 键，覆盖用户选择的审批优先级（P1 审批上下文一致性 / Kernel K1.3 P1-A）

- **状态**：FIXED（PR 待创建；隔离树 `/private/tmp/itsm-k13`；基线 `origin/main@c7bc8777c` + 审批内核交付分支）。
- **严重程度**：P1（审批上下文被静默改写）。服务请求申请表单内置「优先级」选择器（QA-0507），而目录自定义表单的保留键集合（前端 `RESERVED_FORM_DATA_KEYS` / 后端 `ReservedFormDataKeys`）**不含 `priority`** → 管理员可配置一个 key 为 `priority` 的自定义字段。该字段与内置选择器在 Ant Design 中注册同一个表单值，后者（自定义字段，渲染在后面）覆盖前者 → 用户在选择器里选的优先级被目录自定义值顶掉，审批条件按错误优先级求值。Codex 对 PR #543 的独立审核正是此发现（`has_any_findings: true`）。
- **影响范围**：`itsm-frontend/src/lib/utils/form-schema.ts`、`itsm-backend/handlers/service_catalog/form_schema.go`（前后端保留键集合同步新增 `priority`）。
- **复现步骤**：① 目录配置自定义字段 `key=priority`（修复前后端均允许）；② 员工打开申请页，选择优先级 `urgent`；③ 自定义字段渲染在优先级选择器之后，同名表单值被覆盖 → 提交时 priority 取自定义字段的值；④ 审批条件按该值求值，紧急件加审层不触发。
- **根因**：QA-0507 引入内置 priority 控件时，未把 `priority` 纳入目录自定义表单的保留键闭集 —— 「内置字段」与「自定义字段」两套命名空间没有交汇点的校验。
- **修复**：前后端保留键集合同步新增 `priority`，目录配置阶段直接拒绝该 key（前后端同一套闭集、同一句错误文案）。
- **回归用例**：`itsm-backend/handlers/service_catalog/form_schema_test.go::TestParseFormSchema_RejectsReservedKeysAndInvalidDefinitions/reserved_priority_key`；`itsm-frontend/src/lib/utils/__tests__/form-schema.test.ts`（同一断言）。RED 证据：修复前两端各自精确红（后端 `An error is expected but got nil`、前端 `Received string: ""`）；反向验证中和保留键后两端各精确转红，`cp` + `cmp` 逐字还原后全绿。
- **未闭合**：目录自定义字段与内置字段的命名空间冲突仅覆盖 `priority` 一项；其余内置键（`title`/`reason` 等）已在保留闭集内，但闭集本身仍是两份手工同步的列表（前端 TS + 后端 Go），无机制化同源保证。

## QA-0509 — 审批链配置界面的条件优先级词表缺 urgent，条件层对 urgent 永不触发（P1 配置能力与执行能力不一致 / Kernel K1.3 P1-A）

- **状态**：FIXED（PR 待创建；隔离树 `/private/tmp/itsm-k13`）。
- **严重程度**：P1（配置能力缺口）。`itsm-frontend/src/types/approval-chain.ts` 的 `APPROVAL_CONDITION_PRIORITIES` 只有 4 档（`low|medium|high|critical`），**缺 `urgent`** —— 而后端口径是 5 档（`dto` 的 `oneof=low medium high critical urgent`）。审批链配置界面用该常量渲染条件优先级多选框 → 管理员**无法选择 urgent**，带 `condition_priorities=["urgent"]` 的必需审批层永远配不出来（即使手工改库能配上，界面也无从复现与维护）。这与 QA-0509 的前端词表分叉同源：`types/service-catalog.ts` 的 priority 类型也缺 `critical`。
- **影响范围**：`itsm-frontend/src/constants/priority.ts`（新增共享词表）、`itsm-frontend/src/types/approval-chain.ts`、`itsm-frontend/src/types/service-catalog.ts`（改为引用共享词表）。
- **根因**：前端把「实体 priority 词表」在多个模块各存一份副本（`approval-chain.ts` 4 档、`service-catalog.ts` 4 档、若干内联字面量），彼此不同步，也无机制与后端 `oneof` 对齐。
- **修复**：新增 `src/constants/priority.ts` 作为前端唯一事实源：`PRIORITY_VALUES`（5 档，与后端 `oneof` 一致）、`Priority` 类型、`PRIORITY_LABELS`（`critical` → 「严重」、`urgent` → 「紧急」，两者标签唯一可区分）、`isValidPriority()` / `priorityLabel()`；`approval-chain.ts` 与 `service-catalog.ts` 改为引用共享词表，删除各自副本。
- **回归用例**：`itsm-frontend/src/app/(main)/admin/approval-chains/components/__tests__/ApprovalChainModal.test.tsx::条件优先级的可选值覆盖后端全部五档（含 urgent）`（断言词表集合等于后端五档，且各档中文标签唯一、critical ≠ urgent）。RED 证据：修复前精确红（4 档 vs 5 档，差 `urgent`）；反向验证把共享词表退回 4 档后精确转红，`cp` + `cmp` 逐字还原后全绿。
- **未闭合**：后端仍无跨域共享的 priority 词表常量（`dto` 层 5 处 `oneof` 字面量 + 各域各自常量）；前端词表与后端的一致性目前靠人工同步，无契约测试锁定。

## QA-0510 — 服务请求详情页不回显 priority，申请人无法确认审批条件依据（P1 审批可解释性 / Kernel K1.3 P1-B）

- **状态**：FIXED（PR 待创建；隔离树 `/private/tmp/itsm-k13`）。
- **严重程度**：P1（可解释性缺口，非数据错误）。后端自 QA-0499 起在服务请求响应中恒定返回 `priority`（`dto.ServiceRequestResponse.Priority`），但前端详情页 `ServiceRequestDetail` 无任何 priority 展示 → 申请人刷新后看不到自己提交的是哪一档，审批人也无法在审批界面判断该单为何命中加审层。`critical` 与 `urgent` 语义相邻，若展示层做错映射还会把「严重」显示成「紧急」，审批解释直接失真。
- **影响范围**：`itsm-frontend/src/components/service-request/ServiceRequestDetail.tsx`（新增「优先级」展示项 + 复用共享 `priorityLabel()`）。
- **修复**：详情页在「数据分类」旁新增「优先级」项，标签取自共享词表（`critical`→「严重」、`urgent`→「紧急」），缺失时回落为后端缺省语义「中 (medium)」。
- **回归用例**：`itsm-frontend/src/components/service-request/__tests__/ServiceRequestDetail.test.tsx::回显申请时选择的优先级，critical 与 urgent 标签不混淆`（断言 `critical` 显示为「严重」且页面不出现「紧急」）。RED 证据：修复前精确红（`Unable to find an element with the text: 优先级`）；反向验证移除展示项后精确转红，`cp` + `cmp` 逐字还原后全绿。
- **未闭合**：审批行未持久化条件命中信息（内核求值结果有 `SkipReason`，但服务请求只把 `step_label` 等写进 `node`），因此「这一层为何被跳过」在审批历史里仍不可见 —— 需后端补持久化，属独立可解释性任务；本轮不扩大开发范围。

## QA-0511 — 目录可绑定超出服务请求执行层级的审批链，形成「配置成功、申请失败」断点（P1 配置能力与执行能力不一致 / Kernel K1.3 P1-C）

- **状态**：FIXED（PR 待创建；隔离树 `/private/tmp/itsm-k13`）。
- **严重程度**：P1（业务断点）。服务请求状态机只建模到三级（`SRStatusManagerApproved→ITApproved→SecurityApproved`），超限的链在**员工提交**阶段才 409 拒绝（`handlers/service_request/service.go::Create` 的层级上限校验）；但审批链创建 API 不限制层级数，目录绑定校验也只看「存在/租户/实体类型/启用状态」四项 → 管理员可以成功配置并绑定一条 4 层链，随后每个按该目录提交的申请都失败，且错误发生在业务写入前的最后一步。改用 change 域的链不受影响（change 支持任意层级），因此**不能全局禁止四级以上审批链**。
- **影响范围**：`itsm-backend/handlers/service_catalog/entity.go`（新增绑定状态 `ApprovalChainBindingTooManyLevels`）、`itsm-backend/handlers/service_catalog/repository_impl.go`（`GetApprovalChainBinding` 增加执行能力判定 + `approvalChainMaxLevel` 辅助）、`itsm-backend/handlers/service_catalog/service.go`（`validateApprovalChainBinding` 增加该分支的可行动错误文案）、`itsm-backend/domain/servicerequest/approval.go`（新增 `MaxApprovalChainLevels` 单一事实源）、`itsm-backend/handlers/service_request/service.go`（原 `srMaxApprovalChainLevels` 改为引用共享常量）。
- **根因**：绑定校验只回答「这条链能不能用」，不回答「这条链能不能**被服务请求**用」；而层级能力约束只存在于提交路径。两处知识没有交汇点。
- **修复**：① 层级上限提取为 `domain/servicerequest.MaxApprovalChainLevels`（中立层：绑定方向是 `service_request → service_catalog` 单向，共享常量必须落在两域之下）；② 绑定判定按链的**原始层级最大值**（`step.Level` 的最大值，不是步骤个数 —— 审批链允许层级不连续，只配 L1 与 L4 时步骤数 2 但跨度 4 级）与服务请求上限比较，超限即判为不可绑定；③ 绑定阶段给出可行动文案（说明层级上限并要求改用更浅的链），不在提交阶段才炸。change 域的链不受影响。
- **回归用例**：`itsm-backend/handlers/service_catalog/approval_chain_binding_level_test.go::TestGetApprovalChainBinding_RejectsChainBeyondServiceRequestCapacity`（三层链绑定有效 + 四层链判为 `too_many_levels`）。RED 证据：修复前编译红（常量未定义）；反向验证把判定改为永假后精确转红（`too_many_levels` → `ok`），`cp` + `cmp` 逐字还原后全绿。
- **未闭合**：租户激活链（未经目录绑定的那条）仍只能在提交阶段才发现超限 —— 租户级审批链没有「绑定」这个配置时机，需要在审批链**启用/激活**时校验，或在租户级配置面提示，属独立任务；审批链本身仍允许配置任意层级（这是对的：其他业务域支持更多层级）。
