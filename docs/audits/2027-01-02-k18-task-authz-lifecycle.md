# 2027-01-02 K1.8 — 任务授权生命周期一致性：历史操作人 assigned_by 滞留写权限（QA-0528）

> **本轮定位**：K1.8 按 P0-A → P0-B → P0-C 推进，**每轮只闭环一个无认领冲突的缺陷**。P0-A（QA-0523 独立 GREEN 复验）因修复停在未合并的 PR #557 而无法在主干达成 CLOSED_VERIFIED，本轮只做只读审查与状态定性；实际闭环的内核缺陷是 **P0-B**：任务授权生命周期中把「历史派发事实」当作「当前写权限凭据」。

## 0. 一句话结论

`authorizeTaskAccessWithClient` 把 `task_variables.assigned_by` 当作写权限凭据并在 `requireActor=true` 路径直接放行。该字段在每次 `AssignTask`/`ReassignTask` 都被覆写成当时的操作人，于是**任一任操作人在任务转交他人后永久保留对该任务的改写权**（改派、取消、改变量），既不是当前处理人也不是候选人也能推翻他人名下的任务。本轮把 `assigned_by` 收敛到与 `delegated_from` 相同的「仅只读」口径，并保留当前处理人、候选人、`task:admin` 三条既有写路径。

## 1. 基线与并行协调

| 项 | 事实 |
| --- | --- |
| 真实主干 | `origin/main = 7d9af64a7084366d51512abb1ac8b9f2da407107`（`fix(sla): 统计资源身份三元组与错误上抛（QA-0519） (#552)`），2027-01-02 22:19 +08:00 fetch，与 K1.7 基线同 SHA（本轮期间主干无推进） |
| 本会话 worktree | `/private/tmp/itsm-k18-authz`，分支 `fix/k18-task-authz-lifecycle`，基线 `origin/main`；交付 **PR #558** |
| 认领 | 账本 `k18-task-authz`：`bpmn_task_service.go`、新守卫文件、本审计文档、`defect-backlog.md`、changelog 分片（与在途会话零重叠） |
| 在途 PR | **#557**（`fix/c13-runtime-history`，QA-0523 修复，head `c1cc8e755`，MERGEABLE/CLEAN，**未合并**）、**#556**（K1.7 复验文档）、**#555**（QA-0522 领取审计事实）；另有 9 个 dependabot 依赖 PR |
| 并行会话 | `c13-reassign`（20:47:59 进入，认领 9 文件，1 提交，并发执行隔离栈 HTTP/浏览器复验，未释放）、`2027-01-02-k21-bpmn-expr`（21:47:54 进入，15 文件，占用 `.github/workflows/pg-integration-guard.yml` 与 `test-coverage-matrix.md`） |
| 避让结论 | 本轮不触碰 `workflow.go` / `rbac_precheck_gen.go` / `workflow-api.ts` / `pg-integration-guard.yml`，不重复 QA-0523 修复、不开重叠 PR |

## 2. 生产调用链（逐层取证）

| 层 | 位置 | 本轮相关行为 |
| --- | --- | --- |
| 前端 | `itsm-frontend/src/lib/api/workflow-api.ts` | 主干上**无** `reassignTask`（改派调用由 #557 添加，未合并）；本轮改动不涉及前端 |
| 路由 | `handlers/bpmn/workflow.go:98-111`（规范 `RegisterRoutes`）、`handlers/bpmn/handler.go:89`（兼容 `/api/v1/workflow`） | 主干上改派只在兼容前缀可达（QA-0523，仍在 #557） |
| 鉴权中间件 | `middleware/rbac_precheck_gen.go:964` + `middleware/precheck_fallback.go:96` | 资源级 `task:update`；对象级判定在服务层二次收口 |
| Handler | `handlers/bpmn/workflow.go` `ReassignTask` / `CancelTask` / `SetTaskVariables` | 直接转调 `TaskService`，无对象级判定 |
| Service | `internal/services/bpmn_task_service.go:91-142` `authorizeTaskAccessWithClient` | **缺陷点**：`assigned_by` 短路不区分读写 |
| 事务/持久化 | `bpmn_task_service.go:593-675`（ReassignTask 单事务：任务更新 + `process_audit_logs` 写入） | 本轮未改动；授权函数在事务内复用 `tx.Client()` |
| 审计读面 | `handlers/bpmn/monitoring.go` → `GET /api/v1/bpmn/monitoring/instances/:instanceKey/timeline` | `reassigned` 事实可读 |

## 3. 本轮明确的授权契约（P0-B）

任务对象级授权按「关系新鲜度」分级，**历史关系只给只读**：

| 身份 | 读 | 写（改派/取消/改变量/完成） | 依据 |
| --- | --- | --- | --- |
| 当前处理人 `assignee` | ✅ | ✅ | 现行业务责任人 |
| 候选人 / 候选组 | ✅ | 认领后 ✅ | `authorizeTaskActorWithClient` 既有口径 |
| `task:admin` 角色 | ✅ | ✅ | 既有短路，**未放宽** |
| 历史派发人 `assigned_by` | ✅ | ❌ | 历史审计事实，不代表当前责任 |
| 历史委托人 `delegated_from` | ✅ | ❌ | 既有口径（`TestTaskObjectAuthorization_DelegatedActorCanReadButNotWrite`） |
| 其余同租户用户 | ❌ | ❌ | 既有口径 |

契约取舍：**不删除**历史操作人的可见性（派发人要能追溯自己派出去的任务），也**不引入**新的管理员绕过（`task:admin` 是既有机制）。运维后果：非 `task:admin` 的服务台人员把任务派出后不能再次改派，需由当前处理人转派或由持 `task:admin` 的调度角色操作 —— 这是「派发权」与「持续改写权」分离的必然结果，已在 §8 列为产品待确认项。

## 4. 系统不变量矩阵

| 不变量 | 结论 | 证据 |
| --- | --- | --- |
| **I-AUTHZ** 对象级写权限只属于当前责任人 | **违反 → 本轮修复** | SQLite RED：历史操作人改派返回 `nil`；真实 PG 同形复现；修复后 403（`ForbiddenCode`）且零副作用 |
| I-TENANT 租户隔离 | 满足 | 跨租任务在授权前即被 `processtask.TenantID` 过滤拒绝，零审计（守卫内已锁） |
| I-STATE 合法状态转换 | 满足（错误码待治理） | 终态任务改派被拒；该路径仍为裸 `fmt.Errorf`（`5001`），属 QA-0524 错误码议题，本轮不扩大 |
| I-FACT 审计只记真实变更 | 满足 | 被拒绝的越权改派未新增 `reassigned` 事实（守卫断言累计数不变） |
| I-IDEMPOTENT / I-CONCURRENT | **仍违反** | QA-0525（同目标重复改派写第二条事实并重置 `assigned_time`；同任务并发无乐观守卫），本轮按「一缺陷一 PR」不混修 |
| I-ATOMIC | 代码满足 / 故障注入未跑 | ReassignTask 单事务；本轮未做审计写入失败注入 |

## 5. RED / GREEN 证据

守卫：`itsm-backend/internal/services/bpmn_task_assigned_by_authz_postgres_test.go`
（`TestTaskAssignedByAuthz_SQLite` + `TestTaskAssignedByAuthz_Postgres`，同一契约体，PG 复用既有 `ITSM_BPMN_TASK_AUTH_DSN` 与库名前缀护栏 `itsm_init_test_bpmn_task_auth`）

RED（修复前，SQLite）：

```
=== RUN   TestTaskAssignedByAuthz_SQLite/历史操作人改派他人后不得再改派
    bpmn_task_assigned_by_authz_postgres_test.go:74:
        Error: An error is expected but got nil.
        Messages: 历史操作人（assigned_by）不得再改写任务归属
--- FAIL: TestTaskAssignedByAuthz_SQLite (0.08s)
```

修复前该用例的失败原因是**目标缺陷本身**（越权改派成功返回 nil），不是环境异常；相邻四例（历史操作人只读、当前处理人可改派、管理员可改派、跨租户拒绝）在修复前即通过，说明 RED 精确指向写权限滞留。

GREEN（修复后，SQLite）：

```
--- PASS: TestTaskAssignedByAuthz_SQLite (0.09s)
    --- PASS: /历史操作人改派他人后不得再改派
    --- PASS: /历史操作人仍可读取自己派发过的任务
    --- PASS: /当前处理人仍可改派
    --- PASS: /本租户管理员仍可改派
    --- PASS: /跨租户任务不得被历史操作人改写
```

GREEN（修复后，真实 PostgreSQL 17）：

```
--- PASS: TestTaskAssignedByAuthz_Postgres (5.07s)  5/5 子用例，0 SKIP
--- PASS: TestTaskObjectAuth_TenantScope_Postgres (1.59s)  7/7 子用例，0 SKIP（相邻回归未退化）
```

相邻回归（SQLite）：`TestTaskObjectAuthorization_RequiresAssigneeCandidateOrAdmin`、
`TestTaskObjectAuthorization_DelegatedActorCanReadButNotWrite`、`TestTaskActorUsernameCollision_SQLite` 全部 PASS。
相邻回归（真实 PG）：`TestPostgres_Pool1_ReassignTaskCompletesWithoutSelfLock`、
`TestPostgres_Pool5_ConcurrentReassignsDoNotExhaustPool` 全 PASS（改派路径的连接池语义未退化）。

## 6. 修改文件与架构决策

| 文件 | 变更 |
| --- | --- |
| `itsm-backend/internal/services/bpmn_task_service.go` | `authorizeTaskAccessWithClient`：把 `assigned_by` 的短路并入 `!requireActor` 分支，与 `delegated_from` 同口径；补充契约注释 |
| `itsm-backend/internal/services/bpmn_task_assigned_by_authz_postgres_test.go` | 新增守卫（SQLite + 真实 PG 同一契约体） |
| `scripts/docs-gate/product-surface-baseline.txt` | C.6.4 棘轮同 commit 上调 393→394 并写明理由（新增 1 个测试文件，零新增生产文件；该 measure 口径含 `*_test.go`） |
| `docs/audits/2027-01-02-k18-task-authz-lifecycle.md`、`docs/quality/defect-backlog.md`、`.changes/unreleased/cl-20270102-b7d3e901.yaml` | 审计报告、缺陷台账、changelog 分片 |

架构决策：

1. **不新增机制**：沿用既有 `authorizeTaskAccessWithClient` 单一收口点，不引入新授权框架、不新增字段、不改 schema。
2. **不改写历史字段语义**：`assigned_by` 继续按「谁派发的」写入，仅供追溯与只读判定，避免迁移与数据回填。
3. **不放宽 `task:admin`**：调度能力的授予走既有角色权限配置，不在代码里新开旁路。
4. **不动错误码**：越权返回既有 `ForbiddenCode`（403），状态冲突的错误分类留给 QA-0524。

## 7. HTTP 验收（真实镜像 + 真实 PostgreSQL）

栈：独立 network `k18authz-net`、`k18authz-stack-pg`（`pgvector/pgvector:pg17`）、`k18authz-redis`、一次性 `k18authz-init`（`ITSM_AUTO_MIGRATE/SEED/BOOTSTRAP_ONLY`）、`k18authz-api`（镜像 `itsm-backend:k18-authz`，源码 = `origin/main 7d9af64a7` + 本轮修复，宿主 `18082`→容器 `8090`）。**未触碰** localhost 生产栈（`itsm-*-prod`）、`c13-reassign` 的 `itsm-e2e-*-c13reassign` 栈，也未清理其他会话容器/镜像/数据卷。

真实链路：`PUT /api/v1/workflow/tasks/{taskId}/reassign` → Handler → `TaskService.ReassignTask` → `authorizeTaskAccessWithClient` → Ent → PostgreSQL 17 → `process_audit_logs`。

| 步骤 | 请求 | HTTP | 响应/落库 |
| --- | --- | --- | --- |
| 1 | admin `PUT /workflow/tasks/{taskId}/reassign` → 用户A(2) | 200 | `任务重新分配成功`；DB `assignee=2, status=assigned, assigned_by=1` |
| 2 | 用户A（当前处理人）→ 用户B(3) | 200 | DB `assignee=3, assigned_by=2`；`reassigned` 事实累计 2 |
| 3 | **用户A（历史操作人，仅 assigned_by=2）→ admin(1)** | **403** `code=2003` `当前用户不是该任务的处理人或候选人` | DB 仍 `assignee=3, status=assigned, assigned_by=2` |
| 4 | **用户A 越权取消** `PUT /api/v1/bpmn/tasks/{taskId}/cancel` | **403** `code=2003` | 任务状态仍 `assigned` |
| 5 | 用户A 读取任务 `GET /api/v1/bpmn/tasks/{taskId}` | **200** | 只读权限保留（派发人可追溯自己派出的任务） |
| 6 | 用户B（当前处理人）→ 用户A | 200 | DB `assignee=2`；事实累计 3 |
| 7 | 规范入口 `PUT /api/v1/bpmn/tasks/{taskId}/reassign` | **404** `code=4004 接口不存在` | **校验 P0-A 仍未进主干**（路由级 404，非业务级） |

审计事实逐列（真实 PG，`process_audit_logs`）：

```
id | action     | user_id | assignee_id | tenant_id | activity_id     | variables_before     | variables_after    | comment
 2 | reassigned |       1 |           2 |         1 | Activity_Assign | {"assignee": ""}     | {"assignee": "2"}  | K18 派单给A
 3 | reassigned |       2 |           3 |         1 | Activity_Assign | {"assignee": "2"}    | {"assignee": "3"}  | K18 A 交接给B
 4 | reassigned |       3 |           2 |         1 | Activity_Assign | {"assignee": "3"}    | {"assignee": "2"}  | K18 B 交回A
```

被拒绝的两次越权（步骤 3、4）**零审计事实**：`select count(*) filter (where comment like '%越权%')` = 0，总数 3 全部来自合法改派，符合 I-FACT。

HTTP 级 RED 对照：同一基线镜像 `7d9af64a7`（修复前）在 K1.7 §5 已实测「用户2 在任务已归属用户1 后仍改派成功（200）且写第 4 条事实」；本轮同场景在修复后返回 403 且零事实。服务级 RED（§5）与本轮 HTTP GREEN 共用同一授权函数，证据链闭合。

浏览器验收：NOT_RUN —— 主干前端仍无改派入口（`workflow-api.ts` 无 `reassignTask`，`src` 内 `reassign` 仅命中审计文案映射），该项属 P1-B，无 UI 可验。

## 8. P0-A：QA-0523 状态定性（只读审查）

- 主干 `7d9af64a7` 上规范入口 `PUT /api/v1/bpmn/tasks/:id/reassign` 仍只有 `NoRoute` 兜底（K1.7 已运行态证实；本轮主干 SHA 未变，未产生新证据需求）。
- 修复在 **PR #557**（head `c1cc8e755`，8 文件，+153）：`RegisterRoutes` 增一行、`rbac_precheck_gen.go` 增一条映射、前端增 `WorkflowApi.reassignTask`、API 文档同步、并带 `task_reassign_route_test.go`。审查结论：**复用同一 `ReassignTask` handler 与同一 `task:update` 语义**，canonical 与 compat 指向同一实现，无平行业务逻辑；prcheck 生成文件与路由同步修改，`TestPrecheckMapIsFresh` 可满足。
- 但因未合并，**QA-0523 不能标记 CLOSED_VERIFIED**，本轮状态：`FIXED_ON_BRANCH`（PR #557 待评审合并），主干侧仍为 `OPEN`。
- 未在 #557 分支上重复执行运行态复验（该会话正在自行执行隔离栈 HTTP/浏览器复验，避免重复占用与覆盖其 WIP）。

## 9. 未验证事项与剩余风险

1. **QA-0525 未修**：重复改派同目标仍写第二条 `reassigned` 事实并重置 `assigned_time`；同任务并发改派无乐观守卫（I-IDEMPOTENT / I-CONCURRENT 仍违反）。
2. **CI 未接新守卫**：`TestTaskAssignedByAuthz_Postgres` 未被 `pg-integration-guard.yml` 的 `-run` 正则包含，CI 中不会执行；该文件当前由 `2027-01-02-k21-bpmn-expr` 认领，本轮按避让规则不改（P1-A 待办，与 QA-0527 同源）。
3. **派发权分离的产品后果**：非 `task:admin` 的服务台派单人不再能重复改派，需产品确认是否给「服务台调度」角色补 `task:admin`，或后续引入「派发人可回收未开始任务」的更细策略（本轮不扩权）。
4. **未认领任务的改派/指派**：`assignee` 为空时 `ReassignTask`/`AssignTask` 跳过对象级授权，同租户任意 `task:update` 用户可把未认领任务派给任意人（绕过候选组约束）。属 QA-0524（assign 契约）范围，本轮仅登记。
5. **状态冲突错误码**：`ReassignTask` 的非法状态仍返回裸 `fmt.Errorf`（映射为 `5001`），应为 409。
6. **故障注入未跑**：审计写入失败时的整体回滚（I-ATOMIC）未做受控注入验证。
7. **浏览器验收 NOT_RUN**：主干前端无改派入口（P1-B），本轮无 UI 可验收。

## 10. 下一轮唯一优先任务

**P0-C / QA-0525**：`ReassignTask` 的幂等短路与同任务并发乐观守卫（I-IDEMPOTENT / I-CONCURRENT / I-ATOMIC），在 `internal/services/bpmn_task_service.go` 同一收口点内以最小机制解决（条件更新 + 变更前值比较，不引入分布式锁）。
