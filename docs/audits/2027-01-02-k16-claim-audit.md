# QA-0522——任务领取（claim）无审计事实，实例「执行历史」不可追溯

基线 `origin/main@fe3aea5ce`（PR #554 合并后）。方向：P0-A 设计态与运行态语义一致 +
P0-B 任务归属变更的事务与并发一致性。承接 QA-0518 遗留的「实际责任人 / 审计事实」专项。

## 1. 生产调用链（修复前）

```
PUT /api/v1/bpmn/tasks/:id/claim            handlers/bpmn/workflow.go:102（RequirePermission task:update）
  → WorkflowHandler.ClaimTask                handlers/bpmn/workflow.go:1005
    → TaskService().ClaimTaskByID / ClaimTask internal/services/bpmn_task_service.go:749/762
      → claimTask                            internal/services/bpmn_task_service.go:770
        ├─ checkChangeTask / guardServiceRequestFulfillmentClaim（业务归属守卫）
        ├─ validateTaskCandidate（候选人/候选组校验）
        ├─ ProcessTask.Update ... SetAssignee/SetStatus(assigned)/SetAssignedTime（CAS 条件更新）
        └─ tx.Commit()                        ← 事务里没有 process_audit_logs 写入
```

兼容入口 `POST /api/v1/workflow/tasks/:id/claim`（handlers/bpmn/handler.go:88）复用同一
handler，缺陷面相同。

审计事实的唯一读面是 `/api/v1/bpmn/monitoring/instances/:instanceId/timeline`
（`BPMNMonitoringService.GetProcessTimeline`，`EventType = audit_log.action`），
即实例详情页「执行历史」。领取不写审计 ⇒ 该页永远没有领取记录。

## 2. 系统不变量

- **I-CLAIM-AUDIT**：任务「实际责任人」的每一次真实变更（空 → 某人、某人 → 另一人）
  必须且只能产生一条审计事实，含 action、前后责任人、操作人、租户、节点定位；
  幂等重复领取不得产生第二条；被拒绝的领取不得留下任何事实。
- **I-ATOMIC**：归属写入与审计事实必须同事务提交（与 `complete` 的
  `recordTaskCompletedAudit`、`reassign` 的 `SetAction(AuditActionTaskReassigned)`
  同约定），不得出现「已领取但无事实」。
- **I-SYMMETRY**：同一业务动作（归属变更）的四条写路径审计口径对齐：
  reassign→审计、delegate→决策行、complete→审计、claim→审计。
- **I-TENANT**：审计行 TenantID 取已校验归属的任务租户，不取请求体或他租实例。

## 3. 缺陷证据（修复前，真实主干隔离栈）

隔离栈 `itsm-v104aa`（`docker-compose.v104aa.yml`，nginx 127.0.0.1:18202 /
backend 127.0.0.1:18203），后端镜像 `itsm-backend:v104aa-fe3aea5ce`
（label `org.opencontainers.image.revision=fe3aea5ce`，即真实主干），数据库
PostgreSQL `itsm_prod`。复现命令：cookie 会话登录 → `GET /api/v1/csrf-token` →
`PUT /api/v1/bpmn/tasks/13/claim`。

```
== audit before (claimed) ==
0
== claim task 13 ==
http=200
{"code":0,"message":"任务认领成功"}
== task 13 after ==
13|assigned|1|2027-01-02 08:48:08.221997+00
== audit after (claimed) ==
0
== instance audit actions ==
started x1
```

即：实际责任人已从 NULL 变为 1，`assigned_time` 已落库，但
`process_audit_logs where action='claimed'` 仍为 0 行，该实例审计流只有 `started`。

### 3.1 假绿证据

`AuditActionTaskClaimed`（internal/services/bpmn_audit_service.go:84）与
`RecordTaskClaimed`（同文件 :286）在整个后端**只被** `bpmn_process_executor_audit_test.go`
以 helper 直调方式引用（:234、:301），没有任何生产调用点：

```
$ rg -n "RecordTaskClaimed" itsm-backend
bpmn_process_executor_audit_test.go:234  svc.RecordTaskClaimed(...)
bpmn_audit_service.go:286               func (s *BPMNAuditService) RecordTaskClaimed(...)
```

按 AGENTS.md §9「只测未接线 helper 不能证明功能可用」，这是守卫存在但从未生效的假绿。

## 4. 根因

`claimTask` 在引入时只实现了「状态机 + 归属」写入，审计能力（`BPMNAuditService`）
当时只接到 `started/completed`，后续 `reassign` 又以**内联 ent 写入**补了自己那条事实，
于是归属变更的四条写路径各长各的，没有任何单一实现或守卫强制「归属变更必须留事实」。
`RecordTaskClaimed` 写了但没人调用，测试又只测 helper，缺陷因此长期隐形。

## 5. 修复（最小必要）

1. `BPMNAuditService.RecordTaskClaimedWithClient(ctx, client, task, userID, userName,
   previousAssignee)`：新增可传事务客户端的变体，事实形状与 reassign 对齐
   （`VariablesBefore/After = {assignee}`、`Metadata = {taskId, ownershipAction:"claim"}`、
   TenantID 取任务租户）；`RecordTaskClaimed` 改为委托它，原 helper 语义不变。
2. `claimTask` 在 CAS 更新命中 1 行之后、`tx.Commit()` 之前写审计：
   - 领取人姓名在同一事务内按 `(id, tenant_id)` 反查，查不到不阻塞（审计仍有 UserID）；
   - 审计写入失败 ⇒ 整笔领取回滚（I-ATOMIC）；
   - 幂等分支（`task.Assignee == currentUser`）在审计之前 return，不产生第二条事实。
3. 未改授权、候选校验、状态机、数据库结构与前端；未做历史回填。

## 6. 回归守卫

`itsm-backend/handlers/bpmn/task_claim_audit_test.go`（真实路由 + 真实引擎 + 真实 ent）：

| 用例 | 锁定的不变量 |
|:--|:--|
| `TestClaimRouteRecordsClaimAuditFact` | 领取后 assignee/status 正确，且恰好一条 `claimed` 事实（操作人、前后责任人、节点、实例键、租户） |
| `TestClaimRouteRepeatClaimIsIdempotentWithoutDuplicateAudit` | 幂等重复领取不产生第二条事实 |
| `TestClaimRouteRejectedClaimWritesNoAudit` | 冲突领取 409，不改写责任人，不污染审计 |

生产态验收（同一隔离栈，替换为打好补丁的后端镜像后重放 3 节命令）：见 §7。

## 7. 验收结果（修复后，独立隔离栈 + 真实 PostgreSQL）

隔离栈：`docker network create itsm-k16-net` + `pgvector/pgvector:pg17`（库 `itsm_k16`）+
`redis:7-alpine` + 本补丁镜像 `itsm-backend:k16-claim-audit`
（sha `abc828018b57`，由 `Dockerfile.prod` 构建，`go build` 211.8s 通过）。
一次性 bootstrap 容器执行迁移与 seed（tenant 1 + admin），随后 web 容器以
`ITSM_PROCESS_MODE=api` 启动（不触碰任何既有栈）。

用真实设计器资产起流：`POST /api/v1/bpmn/process-instances`
（`release_approval_flow`，businessKey `k16-claim-1`）→ 引擎在
`Activity_TechReview` 生成未指派用户任务（id=1，candidate 为空）。

```
== audit before ==            0
== claim #1 ==                http=200 {"code":0,"message":"任务认领成功"}
== claim #2 (幂等) ==          http=200 {"code":0,"message":"任务认领成功"}
== task state ==              1|assigned|1|2027-01-02 09:42:52.280005+00
== audit facts ==
 started | user 1 | start               | 流程开始
 claimed | user 1 | Activity_TechReview | 技术评审 | PI-release_approval_flow-...-1798882957444043217
           variables_before={"assignee": ""}  variables_after={"assignee": "1"}
           metadata={"taskId":"TASK-Activity_TechReview-...","ownershipAction":"claim"}
== claimed 事实总数 ==        1   （第二次领取未产生第二条）
```

失败路径（真实 PG）：新建用户 `k16second` 抢领已归属任务 → `409 {"code":4090,
"message":"任务已被他人认领"}`，`claimed` 事实仍为 1，`assignee` 仍为 1。

用户可见面（实例详情「执行历史」的唯一数据源）：
`GET /api/v1/bpmn/monitoring/instances/PI-release_approval_flow-.../timeline`
返回第二条 `eventType=claimed`、`activityId=Activity_TechReview`、
`userName/assigneeName=系统管理员`、`variablesBefore={assignee:""}` 的条目。

> 顺带证实一处寻址口径差异（登记，不属本修复范围）：该 timeline 接口只认
> `process_instance_id` 业务键，传数字主键返回空列表 `{"entries":[]}`。

### 7.1 反向验证（中和修复 → 必须变红）

把 `claimTask` 的审计写入用 `if false { ... }` 中和（保持可编译），重建镜像
`itsm-backend:k16-neutralized`（sha `2fa2a3db03dc`，`go build` 315.9s），
在同一库上另起 `:18206` 实例，重新起流并领取：

```
== claimed facts before ==    1
== claim on neutralized ==    http=200 {"code":0,"message":"任务认领成功"}
== task state ==              2|assigned|1          ← 归属照样变更
== claimed facts after ==     1                     ← 事实没有新增
```

即：同一场景、同一断言，修复在则有事实、修复无则无事实——守卫指向的正是本次修复，
不是「反正都会绿」的弱断言。

### 7.2 Go 守卫执行状态（如实记录）

`task_claim_audit_test.go` 三条用例走真实路由 + 真实引擎 + 真实 ent，需编译
`itsm-backend/ent`。本机（Intel i9-9880H / 16G，且与隔离栈共用资源）实测：

- 宿主机 `go test ./handlers/bpmn` 编译 `ent` 单包运行 2h 仍未结束，已中止；
- 改为 `golang:1.26.12-alpine`（linux/amd64，`-p=4`，6 核）容器内编译，
  `ent` 单包 `compile` 进程累计 1h29m CPU 仍未完成，同样中止。

因此本轮 **未完成本地 Go 套件执行**，也没有为此放宽任何超时、跳过或断言；
Go 侧绿由 PR #555 的 CI 给出：
`itsm-backend/handlers/bpmn ok 2.938s coverage: 38.8%`（三条用例同包执行通过），
另有 `Real PostgreSQL pool self-lock guard`、`Backend Route Registration Check`、
`Source/Test Coverage Guard` 等门禁全绿。

CI 首轮还抓出本测试文件的一处真实编译错误（`itsm-backend/internal/services` 的包名是
`service`，我按目录名误写为 `services`），已修正后重跑通过——这也说明该守卫确实在
CI 的编译面上生效，不是纸面用例。本轮权威证据仍是 §3（修复前生产态）与 §7（修复后
生产态 + 反向验证），两者都在真实 HTTP + 真实 PostgreSQL 上完成。

## 8. 同族缺陷登记（本轮已取证、未在本轮修复）

取证均在 §3 的同一真实主干隔离栈上完成。

### QA-0523——`PUT /api/v1/bpmn/tasks/:id/reassign` 规范入口未注册（P0）

- 实测：`PUT /api/v1/bpmn/tasks/12/reassign {...}` → `404 {"code":4004,"message":"接口不存在"}`。
- 源码：规范前缀只注册了 claim/assign/complete/cancel/variables
  （handlers/bpmn/workflow.go:98-111），`reassign` 仅存在于兼容前缀
  `PUT /api/v1/workflow/tasks/:id/reassign`（handlers/bpmn/handler.go:89），
  且 `middleware/rbac_precheck_gen.go:964` 也只收录了 `/api/v1/workflow/tasks/*/reassign`。
- 影响：`ReassignTask` 是唯一带审计事实的改派/恢复路径（审批人休假、离职、误派），
  在规范入口上不可达；产品自己的运维提示却在教用户调这个不存在的地址
  （internal/services/bpmn_pending_inventory.go:263「可经 PUT /bpmn/tasks/:id/reassign 改派」）。
  运维因此会退回 `assign`——而 `assign` 既无审计，前后端契约也不一致（见 QA-0524）。
- 修复要点：在规范前缀注册该路由（同步 `go run ./cmd/authz-gen` 重新生成预检表与
  `TestPrecheckMapIsFresh`），并补路由级回归。

### QA-0524——`PUT /api/v1/bpmn/tasks/:id/assign` 寻址/契约不一致且无审计（P1）

- 实测（同一隔离栈，tenant-1 目标用户 `id=4`）：
  - 数字主键寻址 + `{"assignee":"4"}` → `404 {"code":4004,"message":"资源不存在或已被删除"}`；
  - BPMN `task_id` 寻址 + `{"assignee":"4"}` → `200 任务分配成功`，`process_tasks: 10|assigned|4`；
  - `task_id` 寻址 + `{"assignee":4}`（前端 TS 类型就是 number）→ `400 {"code":1001,"message":"请求参数错误"}`。
- 根因：`AssignTask` 走 `GetTask`（internal/services/bpmn_task_service.go:160）**只按 `task_id`
  字符串**寻址，而 claim/complete 在 handler 层做了数字主键与 `task_id` 双口径
  （`ClaimTaskByID`/`CompleteTaskByID`）；body 字段是 `string assignee`
  （handlers/bpmn/workflow.go:942-944），前端 `BpmnAssignTaskRequest.assignee: number`
  （itsm-frontend/src/lib/api/workflow-api.ts:160-162）、CLI `{assigneeId}`
  （itsm-cli/src/lib/api-client.ts:1405）都对不上。
- 审计：成功的指派（第 2 条）只写 `taskVars["assigned_by"]`，`process_audit_logs`
  里没有任何 `assigned` 行（tenant 1 只有 `started x16` 与 `completed x1`）；
  `RecordTaskAssigned`（bpmn_audit_service.go:258）同样只被 helper 测试引用。
- 影响：前端「指派」入口按其类型定义调用必然 400，按列表主键调用必然 404，
  两条失败路径都无法产生指派事实；只有手工拼 `task_id` + 字符串 body 才能成功，
  而成功之后同样查不到「谁把任务派给了谁」。

## 9. 未验证 / 遗留风险

- 本轮未在本地跑通全量 Go 套件：宿主机（Intel i9-9880H / 16G，同时运行隔离栈）编译
  `itsm-backend/ent` 单包超过 1 小时未完成，本地执行被中止；Go 侧证据以
  PR 的 CI（backend-ci + pg-integration-guard）为准，见 PR 记录。
- `bpmn_process_executor_audit_test.go` 的 helper 直调用例保留（它们守的是审计租户口径），
  但「已接线的证明」现在由 `task_claim_audit_test.go` 承担。
- 真实 PostgreSQL 守卫（DSN 门控）本轮未接入 `pg-integration-guard.yml`：该文件被并行
  会话 `qa0517-sla-metrics-identity` 认领，按 §4 并行写入规则未强行占用；补齐时需同时
  加 DSN、建库与零 SKIP 哨兵三步，否则会变成静默跳过。
- `docs/quality/defect-backlog.md` 在此期间被并行会话 `qa0517-sla-metrics-identity` 认领，
  本轮先落本文件；该会话合并后台账已释放，QA-0522/0523/0524 三条已回填台账。
