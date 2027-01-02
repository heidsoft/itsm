# 2027-01-02 K1.7 — QA-0523 BPMN 任务改派契约与执行内核一致性：独立证据复验

> **本轮定位**：这不是修复轮，是**证据复验轮**。QA-0523 的全部目标文件在 2027-01-02T20:47:59 已被并行会话 `c13-reassign` 有效认领（账本 `.workbuddy/parallel/sessions/c13-reassign.json`，租约 14400s），且该会话正在实时作业。按仓库既有并行避让约定（同 baseline、同缺陷、同文件冲突时后到者避让、不写入、不开重叠 PR），本会话只做**独立取证**，不改任何被认领文件。
>
> **状态口径**：QA-0523 = `OPEN`（缺陷在生产主干真实存在，修复由 `c13-reassign` 在途）；本轮产物 = `VERIFIED_DEFECT`，不是 `FIXED`。

## 0. 一句话结论

在真实主干 `7d9af64a7` 上，对外公布的规范改派入口 `PUT /api/v1/bpmn/tasks/:id/reassign` **不存在真实路由**，请求由 `NoRoute` 兜底返回 `4004 接口不存在`；同一业务能力只存活于兼容前缀 `PUT /api/v1/workflow/tasks/:id/reassign`。业务内核 `ReassignTask` 本身已具备事务、租户过滤、状态机与审计写入，缺陷不在"能力缺失"而在**契约表面缺失**，并且沿途还暴露出四处独立的不变量缺口（见 §6）。

## 1. 真实基线与并行协调

| 项 | 事实 |
| --- | --- |
| 真实主干 | `origin/main = 7d9af64a7084366d51512abb1ac8b9f2da407107`（`fix(sla): 统计资源身份三元组与错误上抛（QA-0519） (#552)`），fetch 于 2027-01-02 20:48 +08:00 |
| 本地主工作树 | `ced5b5dfc`，**落后 396 个提交**、且含 67 项他人 WIP → 本报告一律以镜像内跑起来的 `7d9af64a7` 行为为准，不用其磁盘文件判断产品行为 |
| PR #555（QA-0522） | `OPEN` / `MERGEABLE` / `CLEAN`，head `5f6ed670c`，6 个文件，未合并 |
| 开放 PR | 除 #555 外仅 9 个 dependabot 依赖升级 PR（#485–#493），无他人 rank 冲突 |
| 并行会话 | `c13-reassign`：20:47:59 认领 QA-0523 全 9 文件；20:48:34 写入 `itsm-backend/handlers/bpmn/task_reassign_route_test.go`；同时启动专属 `c13reassign-pg` 容器；**无远程分支、0 提交** |
| 本会话 | worktree `/private/tmp/itsm-k17-reverify`，分支 `docs/k17-qa0523-reverify`，基线 `7d9af64a7`；认领仅 `docs/audits/2027-01-02-k17-reassign-reverify.md`、`docs/quality/defect-backlog.md`、`.changes/unreleased/cl-20270102-k17reverify.yaml`（与 `c13-reassign` 零重叠） |

> 结论：QA-0523 **未被他会话修复**（0 提交、无分支、无 PR），也**未被修复过**（主干运行时仍然 404）。因此不存在"重复开发"以外的选项——本会话按避让处理。

## 2. 生产调用链（逐层取证）

| 层 | 位置 | 规范入口 `/api/v1/bpmn/tasks/:id/reassign` | 兼容入口 `/api/v1/workflow/tasks/:id/reassign` |
| --- | --- | --- | --- |
| 前端 API Client | `itsm-frontend/src/lib/api/workflow-api.ts` | **无** `reassignTask` 方法（同文件只有 `assignTask:1702`、`completeTask:1712`、`cancelTask:1737`） | 同左（同一文件，同样无） |
| 前端 UI | `itsm-frontend/src` 全量检索 `reassign` / `改派` / `转派` | 仅命中审计动作文案映射（`audit-logs/page.tsx:76`、`workflow/audit/page.tsx:142`），**无任何改派操作入口** | 同左 |
| Router（注册） | `itsm-backend/router/router.go:709-712` → `handlers/bpmn/handler.go:52-92` | `WorkflowHandler.RegisterRoutes`（`handlers/bpmn/workflow.go:98-111`）**未注册 reassign** | `registerWorkflowCompatibilityRoutes`（`handler.go:89`）**已注册** |
| 兜底 | `router/router.go:326-329` | `NoRoute` → `4004 接口不存在` | 命中真实路由 |
| Middleware | `router.go:446` RBAC 预检 + 各路由 `RequirePermission("task","update")` | 无路由 → 预检不参与 | `task:update` |
| Authz 预检映射 | `middleware/rbac_precheck_gen.go:964` | 生成映射**无** `/api/v1/bpmn/tasks/*/reassign`；但族级回退 `middleware/precheck_fallback.go:96` 的 `PUT /api/v1/bpmn/tasks/* => task:update` **已覆盖**，语义与兼容入口一致 | 生成条目 + 族级回退 `precheck_fallback.go:100` 双覆盖 |
| Handler | `handlers/bpmn/workflow.go:963-982` | 实现**已存在**（`ReassignTask`），仅未挂到规范前缀 | 同一 handler 函数（非平行实现） |
| TaskService | `internal/services/bpmn_task_service.go:580-677` | 同一份实现 | 同左 |
| Engine / Ent / PostgreSQL | `tx := s.client.Tx` → `ProcessTask.UpdateOne` + `ProcessAuditLog.Create` → `tx.Commit`（同事务） | 同左 | 同左 |
| Audit Timeline | `handlers/bpmn/monitoring.go:41,245` → `GET /api/v1/bpmn/monitoring/instances/:instanceKey/timeline` | 事实可读（`eventType:"reassigned"`） | 同左 |

## 3. 任务书 §3 七个确认点：逐条结论

| # | 确认点 | 结论 | 证据 |
| --- | --- | --- | --- |
| 1 | 规范入口是否真实返回 404 | **是**，且是**路由级** 404 | 已认证 `PUT /api/v1/bpmn/tasks/1/reassign` → `404 {"code":4004,"message":"接口不存在"}`；同前缀已注册路由返回的是业务级文案（见 §5 对照表） |
| 2 | 是否存在已实现但未注册的 Handler | **是** | `workflow.go:963` `ReassignTask` 已实现且被兼容前缀使用；规范 `RegisterRoutes`（`workflow.go:98-111`）无该行 |
| 3 | 运维提示 / API 文档 / 实际路由是否一致 | **三者互不一致** | 运维提示 `internal/services/bpmn_pending_inventory.go:263` 推荐 `PUT /bpmn/tasks/:id/reassign`（不存在）；`docs/api-reference.md` 全文**没有** BPMN 任务改派条目（只有服务请求分派/转派）；实际可用入口只在 `/api/v1/workflow/...` |
| 4 | 兼容入口是否使用相同业务语义 | **业务语义相同（同一 handler + 同一 service），但参数语义与规范任务路由不一致** | 兼容入口把路径 `:id` 当 **BPMN `task_id` 字符串**（`processtask.TaskID(...)`），而 `GET/PUT /bpmn/tasks/:id/complete` 等把纯数字当**数据库主键**。实测：`/workflow/tasks/1/reassign` → `404 资源不存在或已被删除`；`/workflow/tasks/TASK-Activity_Assign-…/reassign` → `200 任务重新分配成功` |
| 5 | 权限映射是否覆盖规范入口 | **间接覆盖**：生成映射缺条目，但族级回退 `PUT /api/v1/bpmn/tasks/* => task:update` 已把语义对齐到兼容入口。**补齐路由后仍必须重跑 `cmd/authz-gen`**，否则 `TestPrecheckMapIsFresh` 判红 | `rbac_precheck_gen.go:964`、`precheck_fallback.go:96` |
| 6 | 改派操作是否真实产生审计事实 | **是**，一次成功改派恰好一条 | 真实 PG：`process_audit_logs` 5 条 `reassigned`，含 operator/assignee/tenant/activity/前后值；`monitoring` timeline 返回 `eventType:"reassigned"` |
| 7 | 前端是否调用了正确的入口 | **前端根本没有改派调用**（API 层与 UI 层均无） | `workflow-api.ts` 无 `reassignTask`；`src` 内 `reassign` 仅命中审计文案 |

## 4. 系统不变量覆盖矩阵

| 不变量 | 实现位置 | 现有守卫 | 本轮实测 | 判定 |
| --- | --- | --- | --- | --- |
| **I-ROUTE** 公布的规范 API 必须有真实路由 | `workflow.go:98-111` | 无（无 canonical↔compat 一致性守卫） | 规范入口 `404 接口不存在` | **违反** |
| **I-AUTHZ** 规范/兼容入口授权语义一致 | `rbac_precheck_gen.go:964` + `precheck_fallback.go:96` | `TestPrecheckMapIsFresh`、`TestWriteRoutesRequirePermission` | 资源级一致（都 `task:update`）；但对象级存在**授权滞留**：上一任操作人凭 `task_variables.assigned_by` 在任务改派给他人后仍可再改派（§6.2） | **部分违反** |
| **I-TENANT** 目标与归属满足租户隔离 | `bpmn_task_service.go:599-633` | `bpmn_process_engine_ext_test.go:993`（跨租目标拒绝且零副作用）、`bpmn_reassign_pool_postgres_test.go` | 跨租目标被拒、零审计 | **满足**（服务级已覆盖，路由级未在 CI 门禁跑） |
| **I-STATE** 仅合法状态可改派 | `:615-617` | 无专门用例 | 终态任务改派被拒且零事实（`5001` 而非 409，见 §6.3） | **满足但错误码不当** |
| **I-ASSIGNEE** 变更符合领域规则 | `:618-625` + `checkChangeTask`（`bpmn_approval_bridge_service.go:977`） | 部分（变更域 SoD） | 目标用户须同租且 `active`；变更域 SoD 生效 | **满足** |
| **I-ATOMIC** 责任归属与审计同事务 | `:593-675` | 代码内单一事务 | 静态确认同 `tx`；**故障注入回滚未实测**（本轮未做 DB 层故障注入） | **代码满足 / 运行未验证** |
| **I-FACT** 每次真实变更恰好一条事实 | `:651-672` | `bpmn_reassign_pool_postgres_test.go:172,215` | 每次成功调用恰好 1 条；失败与越权零事实 | **满足** |
| **I-IDEMPOTENT** 无实际变更不得重复副作用 | **缺失短路** | 无 | 同一目标重复改派：**第 2 条事实 + `assigned_time` 被重置**（§6.1） | **违反** |
| **I-CONCURRENT** 并发不得丢失更新/重复事实 | `:641-643` 仅 `independentTask` 带条件更新 | `bpmn_reassign_pool_postgres_test.go:181` 只测**不同任务**并发 | 同一任务并发改派无乐观守卫（非独立任务）→ 最后写入者胜、两条事实 | **违反（同一任务）** |

## 5. 运行态证据（真实镜像 + 真实 PostgreSQL 17）

栈：独立 network `k17rv-net`、`k17rv-pg`（`pgvector/pgvector:pg17`）、`k17rv-redis`、一次性 `k17rv-init`（`ITSM_AUTO_MIGRATE/SEED/BOOTSTRAP_ONLY`）、`k17rv-api`（`itsm-backend:k17-reverify`，`ITSM_PROCESS_MODE=api`，宿主 `18080`→容器 `8090`）。镜像 `VERSION=k17-reverify`，源码 = `7d9af64a7`。未触碰其他会话任何容器/镜像/数据卷。

### 5.1 路由级 404 与业务级 404 的区分（决定性证据）

| 探测 | 请求 | HTTP | 响应体 |
| --- | --- | --- | --- |
| A0 未认证·规范改派 | `PUT /api/v1/bpmn/tasks/1/reassign` | 404 | `{"code":4004,"message":"接口不存在"}` |
| A1 已认证·规范改派 | `PUT /api/v1/bpmn/tasks/1/reassign` | 404 | `{"code":4004,"message":"接口不存在"}` |
| A2 已认证·兼容改派 | `PUT /api/v1/workflow/tasks/1/reassign` | 404 | `{"code":4004,"message":"资源不存在或已被删除"}` |
| B1 规范前缀未知子路径 | `GET /api/v1/bpmn/__k17_probe__` | 404 | `接口不存在`（路由级基线） |
| B2 规范已注册路由 | `GET /api/v1/bpmn/tasks/999999` | 404 | `任务不存在`（业务级基线） |
| C1 规范 claim | `PUT /api/v1/bpmn/tasks/999999/claim` | 404 | `资源不存在或已被删除`（**路由存在**） |
| C2 规范 assign | `PUT /api/v1/bpmn/tasks/999999/assign` | 404 | `资源不存在或已被删除`（**路由存在**） |
| C3 规范 reassign | `PUT /api/v1/bpmn/tasks/999999/reassign` | 404 | `接口不存在`（**路由缺失**） |

> 解读：同一个数字 id、同样缺失的业务对象，claim/assign 返回「资源不存在或已被删除」（handler 已进入），reassign 返回「接口不存在」（NoRoute 兜底）。这是 I-ROUTE 违反的运行时铁证，而非历史报告转述。
>
> 附注：A0 与 A1 响应完全相同，说明规范入口连鉴权都没进入——它不是一个"被保护但缺失"的入口，而是**完全不存在**。

### 5.2 兼容入口的真实业务语义（同一套引擎与事务）

夹具：`POST /api/v1/bpmn/process-instances` 启动 `ticket_general_flow`（实例 key `PI-ticket_general_flow-1798895560371929065`），引擎自动生成用户任务 `TASK-Activity_Assign-1798895560450362676`（`status=created`，`assignee=""`）。

| 序号 | 操作 | 结果 | `process_tasks` | `process_audit_logs`（reassigned 累计） |
| --- | --- | --- | --- | --- |
| R3 | 兼容入口 + BPMN `task_id`，目标 2，理由「K17 复验-首次改派」 | `200 任务重新分配成功` | `assignee=2,status=assigned` | 1 |
| R2 | 兼容入口 + 数字 `1`（= 数据库主键），目标 2 | `404 资源不存在或已被删除` | 未变 | 1 |
| I1 | 同目标 2 再改派（幂等探针） | `200` | `assigned_time` 被重置 | **2** |
| I2 | assignee(2) 自行改派给 1 | `200` | `assignee=1` | 3 |
| I3 | assignee 已变为 1 后，用户 2（**非归属人，仅曾为 assigned_by**）再改派给 2 | `200` | `assignee=2` | **4** |
| I5 | 全新用户 3（非归属、非 assigned_by）改派 | `403 当前用户不是该任务的处理人或候选人` | 未变 | 4 |
| I6 | assignee(2) 完成任务后，admin 再改派 | `5001 重新分配任务失败` | `status=completed` 未变 | 4（零新增） |
| R4 | 规范 assign + 数字 `1` | `404 资源不存在或已被删除` | — | — |

审计事实逐列核对（真实 PG）：

```
id | action     | user_id | assignee_id | tenant_id | process_instance_id | activity_id     | variables_before      | variables_after
 2 | reassigned |       1 |           2 |         1 |                   1 | Activity_Assign | {"assignee": ""}      | {"assignee": "2"}
 3 | reassigned |       1 |           2 |         1 |                   1 | Activity_Assign | {"assignee": "2"}     | {"assignee": "2"}   ← 幂等缺口
 4 | reassigned |       2 |           1 |         1 |                   1 | Activity_Assign | {"assignee": "2"}     | {"assignee": "1"}
 5 | reassigned |       2 |           2 |         1 |                   1 | Activity_Assign | {"assignee": "1"}     | {"assignee": "2"}   ← 授权滞留
```

Timeline（`GET /api/v1/bpmn/monitoring/instances/PI-…/timeline`，注意参数必须是**实例 Key** 不是数字 id）返回 7 条，其中改派条目结构完整：

```json
{"eventType":"reassigned","activityId":"Activity_Assign","activityName":"任务分配","activityType":"user_task",
 "userId":1,"userName":"系统管理员","assigneeId":2,"assigneeName":"K17 目标处理人","tenantId":1,
 "variablesBefore":{"assignee":""},"variablesAfter":{"assignee":"2"},"comment":"K17 复验-首次改派",
 "metadata":{"recoveryAction":"reassign","taskId":"TASK-Activity_Assign-…"}}
```

## 6. 本轮发现的不变量缺口（交修复方，本会话不写代码）

### 6.1 QA-0525 — `ReassignTask` 缺幂等短路与同任务并发乐观守卫（I-IDEMPOTENT / I-CONCURRENT）

`bpmn_task_service.go:634-650` 直接以新目标覆盖 `assignee` 并重置 `assigned_time`，**没有** `if previousAssignee == 目标` 的短路；`:641-643` 的条件更新只对 `independentTask(task)` 生效，普通任务走无守卫的 `UpdateOne`。后果：①目标未变仍写第二条 `reassigned` 事实（实测 R3→I1 累计 2 条，`assigned_time` 13:12:59→13:13:09 被重置）；②同一任务并发改派时两个事务都能提交，最后写入者胜且事实重复，审计不可用于追责。现有 PG 守卫（`bpmn_reassign_pool_postgres_test.go:147,181`）只覆盖「池=1 不自锁」与「不同任务并发不耗尽连接池」，**不覆盖同一任务**。

### 6.2 QA-0523 附带 —— 对象级授权滞留：`assigned_by` 旧操作人永久可写

`bpmn_task_service.go:96-101`（`authorizeTaskAccessWithClient`）把 `task_variables.assigned_by` 视作可写凭据。`ReassignTask` 每次成功都会把 `assigned_by` 写成当前操作人（`:639`），于是**上一任操作人在任务已改派他人后仍保持写权限**。实测 I3：任务已归 admin(id=1)，用户 2 仍成功改派并落下第 4 条事实；而从未操作过的用户 3 被正确 403（I5）。这与该函数自身的注释「委托后原处理人仍应能读取自己处理过的任务；写操作仍只允许当前 assignee/candidate 或 task:admin」直接矛盾。

### 6.3 状态冲突被映射成 5001

`:616` 返回 `fmt.Errorf("任务状态 %s 不允许重新分配")`，经 `common.RespondError` 落到 `5001`（实测 I6）。客户端无法区分「服务故障」与「任务已终态」，不符合 `ConflictCode(4090)`/参数错误口径，也与错误分类集中化的既有约定冲突。

### 6.4 参数语义分裂：`:id` 是主键还是 `task_id`

规范任务路由内部已不统一：`GetTask/CompleteTask` 支持数字=主键（`workflow.go:895-910` 注释明确），而 `AssignTask/ReassignTask` 直接把路径串当 `task_id`（`:954`、`:977`）。实测：列表接口给出 `id=1`，前端/运维照抄 `1` 调 assign/reassign 一律 `404 资源不存在`。补齐规范 reassign 路由时若沿用现状，会把「路由存在」变成「永远改派不到」。

### 6.5 QA-0527 — QA-0522 的真实 PostgreSQL 守卫未进门禁

PR #555 只入库 sqlite 用例 `handlers/bpmn/task_claim_audit_test.go`，并在 diff 中自述"真实 PostgreSQL 守卫（DSN 门控）本轮未接入 `pg-integration-guard.yml`"。全仓 workflow 检索无 claim 相关 DSN。即「领取写审计」目前只有 sqlite 证据，一旦 PG 方言/事务行为回归，门禁不会红。

### 6.6 QA-0526 — 生产镜像无法溯源

生产配置环境在跑 `itsm-backend:1.6.74-fe3aea5ce`（对应合并点 `fe3aea5ce` = PR #554，**不是** `7d9af64a7`），但其 OCI 标签为 `org.opencontainers.image.revision=unknown`、`version=unknown`。`docker ps`/镜像标签都无法反查源码 SHA，"当前生产环境到底跑哪份代码"只能靠 tag 猜。

## 7. 交给修复方的最小必要改动清单（不复制实现）

1. `handlers/bpmn/workflow.go:105` 附近新增 `bpmn.PUT("/tasks/:id/reassign", middleware.RequirePermission("task","update"), c.ReassignTask)`，复用现有 handler，**不新增业务逻辑**。
2. `cd itsm-backend && go run ./cmd/authz-gen` 重新生成 `middleware/rbac_precheck_gen.go`，并跑 `TestPrecheckMapIsFresh`。
3. 统一 `:id` 语义（§6.4）或在 handler 内做数字/字符串双解析，与 `GetTask/CompleteTask` 对齐；否则新路由形同虚设。
4. 修 `ReassignTask`：目标==当前 assignee 时短路（不写事实、不动 `assigned_time`）；非独立任务的条件更新补 `assignee`/`status` 乐观谓词；状态冲突改 `ConflictCode`。
5. 收紧 `assigned_by` 语义：仅在「读取/委托后只读回看」路径生效，写路径必须以当前 assignee/candidate 或 `task:admin` 为准。
6. 同步 `internal/services/bpmn_pending_inventory.go:263` 的运维提示文案与 `docs/api-reference.md` 的缺口。
7. 前端若要在审批中心提供改派入口，再补 `workflow-api.ts` 的 `reassignTask` 与 UI；**本轮实测前端完全没有改派能力，属独立产品缺口，不在 QA-0523 代码修复范围内**。
8. 新增 PG 守卫至少覆盖：规范入口可达（非 404）、无权限拒绝、终态拒绝、跨租拒绝、幂等不重复、同一任务并发冲突语义、审计写入失败全回滚；并接 `pg-integration-guard.yml` 零 SKIP 哨兵。

## 8. 未验证事项与剩余风险

| 项 | 状态 | 说明 |
| --- | --- | --- |
| I-ATOMIC 的故障注入回滚 | **NOT_RUN** | 静态确认审计与任务更新同 `tx`；本轮未做 DB 约束/权限级故障注入让 `ProcessAuditLog.Create` 失败 |
| 浏览器端到端验收 | **NOT_RUN** | ①前端 API 层与 UI 层均无改派实现（静态证据已充分）；②生产配置环境 `itsm-*-prod` 的管理员口令不在本会话掌握范围，无法登录取证；③本轮为证据复验，不对 UI 行为下断言 |
| 同一任务真并发（双事务同时改派） | **NOT_RUN** | 代码层已确认非独立任务无条件更新谓词；未做双连接并发实测（宿主机编译受限，避免长时间构建第二轮镜像） |
| QA-0523 修复与主干复验 | **PENDING** | 由 `c13-reassign` 完成后，本报告结论需在主干上复验才能升级为 `CLOSED_VERIFIED` |
| 生产环境验证 | **NOT_APPLICABLE** | 生产跑 `fe3aea5ce`，且镜像 revision=unknown（QA-0526），无法宣称 `PRODUCTION_VERIFIED` |

## 9. 复现方法（可重放）

```bash
# 1) 基线镜像（宿主机禁全量编译，一律走 BuildKit）
git worktree add /private/tmp/itsm-k17-reverify -b docs/k17-qa0523-reverify 7d9af64a7
cd /private/tmp/itsm-k17-reverify/itsm-backend
docker buildx build --load -f Dockerfile.prod -t itsm-backend:k17-reverify --build-arg VERSION=k17-reverify .

# 2) 隔离栈：k17rv-pg(pgvector/pgvector:pg17) + k17rv-redis + 一次性 bootstrap + ITSM_PROCESS_MODE=api
#    注意容器内监听端口是 8090（SERVER_PORT 缺省），发布 18080:8090

# 3) 判定口径：同一数字 id、同一缺失业务对象
#    PUT /api/v1/bpmn/tasks/1/reassign      -> 接口不存在        （NoRoute ⇒ 路由缺失）
#    PUT /api/v1/bpmn/tasks/1/assign        -> 资源不存在或已被删除（handler 已进入 ⇒ 路由存在）
#    PUT /api/v1/workflow/tasks/1/reassign  -> 资源不存在或已被删除（ditto）
#    PUT /api/v1/workflow/tasks/<bpmn task_id>/reassign -> 200      （兼容入口真实可用）
```
