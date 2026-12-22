# R167 工作流归属与升级动作实测审计（2026-12-22）

基线：`origin/main@299a5e9ab691edea5df147e70ed4b989610b0a7d`，隔离 worktree `/private/tmp/itsm-r167-audit`。
本次审计的所有结论均来自**实际运行**的 current-main 后端（`127.0.0.1:18095`，隔离 PostgreSQL
`127.0.0.1:55433` / Redis `127.0.0.1:56379`，空库初始化后走真实 Router 入口），而非代码命名推断或历史文档转述。

## 0. 结论摘要

| ID | 严重程度 | 主题 | 状态 |
|:--|:--|:--|:--|
| P0-1 | P0 | BPMN 首个待办归属提交人，且配置的分派规则被绕过 | **未修（写入冲突，见 §2）** |
| P1-1 | P1 | `POST /tickets/:id/escalate` 不升级优先级，只翻状态 | **本 PR 已修并实测** |
| P1-2 | P1 | 工单活动日志伪造无操作者条目 | 未修 |
| P2-1 | P2 | 域级审计 `approval_config_evaluated` 记 `user_id=0` | 未修 |
| P2-2 | P2 | 升级逻辑三处并存，两处不可达且含跨租户硬编码 | 未修 |
| P2-3 | P2 | 21 个内置模板仅 1 个声明 `itsm:taskPurpose` | P0-1 的放大因子 |

---

## 1. P0-1：BPMN 待办错误归属提交人（违反职责分离）

### 复现方式（实测）

```bash
# 1) 以 end_user 身份建单（emp.r167，user id = 3，role = end_user）
POST /api/v1/tickets {"title":"R167 SoD probe VPN cannot connect","priority":"high","type":"incident"}
# 2) 查该员工自己的待办列表
GET  /api/v1/bpmn/tasks?status=created&page=1&pageSize=20
```

数据库事实（`process_tasks` join `process_instances`）：

```
task_definition_key | task_name | assignee | status   | src          | business_key
Activity_Assign     | 任务分配  | 3        | created  | requester_id | ticket:3
Activity_Assign     | 任务分配  | 1        | created  | requester_id | ticket:1
```

员工 `emp.r167` 的待办列表里出现了自己提的单的「任务分配」节点
（`TASK-Activity_Assign-1797950439907739000`，businessKey `ticket:3`）。服务台侧对应队列为空。
在 P1-1 修复后重新建单（ticket 5，提交人 = admin/id 1）仍复现同一形态：
`currentActivity=Activity_Assign`、`currentAssignees=[{"id":1,...}]` —— 与提交人同一人。

### 根因

`itsm-backend/internal/services/bpmn_process_executor.go:1337-1350`（非审批分支）：

```go
for _, key := range []string{"requester_id", "triggered_by", "assignee_id"} {
    if candidate := variableUserID(instance, key); candidate != "" { ... return }
}
if candidate := e.getDefaultAssignee(ctx, instance, task); candidate != "" { ... }
```

1. 发起人兜底排在分派规则**之前**：即使租户配了 `ticket_assignment_rules`，规则也被 `requester_id` 抢先覆盖。
2. `assignee_id`（业务层显式派单结果）排在**最后一位**，而工单起流时 `requester_id` 必然存在
   （`workflow_start_command_handler.go:107-114`），因此显式派单永远赢不了。
3. `triggered_by` 对工单而言也等于发起人（同文件 `:117` `TriggeredBy: fmt.Sprintf("%d", tkt.RequesterID)`），
   兜底清单里两项实际指向同一人。
4. 放大因子：`normalizeTaskPurpose("")` 默认返回 `"work"`（`bpmn_process_executor.go:1061-1066`），
   而 21 个内置模板里只有 `service_request_flow.bpmn` 声明了 `itsm:taskPurpose`。
   于是 `ticket_general_flow.bpmn` 的 `Activity_Assign`/`Activity_Handle`/`Activity_Escalate`/`Activity_Resolve`
   （L23/L34/L52/L62，均未声明 assignee 或候选池）**全部**落进上面的兜底分支。
5. 连带影响：同一模板的 `Activity_Approval`（工单审批，L93）也未声明用途，
   因此在引擎里 `isApproval == false`，第 1237-1240 行的发起人剔除根本不执行——
   审批节点同样会被兜底给发起人。工单层已有 `ticketWorkflowApprovalNode`
   （`ticket_workflow_service.go:2216-2231`）按节点名/ID 兜底 fail-closed，
   但它拦的是「生命周期动作代签」，不拦「待办归属」本身。

### 影响范围

- 商业场景 A（企业 IT 服务台）无法按验收口径跑通：服务台看不到待派单，提交人看到不该属于自己的待办。
- 职责分离（SoD）失效：提交人可以出现在自己工单的处理链待办里；审批节点同样可能落到提交人。
- 管理员配置的自动分派规则静默失效，排障时只能靠 `assignmentSource` 事后发现。

### 修复方案（尚未落地，见 §2 冲突说明）

只改 `resolveTaskAssignment` 的非审批分支取值顺序与准入条件，不动引擎结构、不改数据：

1. 先 `assignee_id`（业务层显式派单）→ 再 `getDefaultAssignee`（分派规则）→ 最后才允许发起人兜底。
2. 发起人兜底加上准入条件：仅当模板**显式声明** `taskPurpose`（`work`/`rework`/`confirm` 类）时才生效；
   未声明用途的节点一律留 `taskAssignmentUnassigned`（`assignmentReason` 记 `requester_self_assignment_filtered`）。
   该语义与既有设计自述一致（同文件 1206-1210 行）。

可安全落地的依据（已实测/已读码确认）：

- 未指派任务不会被卡死：`bpmn_task_service.go:761-766`，候选池为空时 `validateTaskCandidate` 直接放行，
  且首认领用 `processtask.AssigneeIsNil()`（`:738`）识别。
- 工单侧动作不依赖待办归属：`ticket_workflow_service.go:2361-2363` 对
  `assignee == "" && candidateUsers == ""` 的待办走 `bpmn.WithBPMNSystemAdvance`，
  接单/分配/解决/关闭照旧可用（这正是 2026-12-05 那批修复留下的兼容面）。
- 存量兼容：`:2336-2338` 的 `isFallbackOwned`（`assignmentSource == "requester_id"`）继续处理历史待办。
- 不会复活 QA-0341b「建单即自动派给管理员」：`ticket_assignment_rules` 无任何 seed 写入
  （仅 `ticket_assignment_rule_service.go:157` 的后台接口创建），且
  `matchRuleConditions`（`bpmn_process_executor.go:1766-1769`）在条件为空时返回 false。

### 回归测试方法（待随修复同批提交）

在 `internal/services/bpmn_process_executor_assignment_test.go` 补：

- 未声明 `taskPurpose` + 仅有 `requester_id` → `state == unassigned`、`assignee == ""`、
  `reason == "requester_self_assignment_filtered"`（**修复前红、修复后绿**）。
- 声明 `assignee_id` 且同时存在 `requester_id` → `assignee == assignee_id`、`source == "assignee_id"`。
- 存在激活分派规则且 `requester_id` 也在实例变量中 → `source == "assignment_rule"`。
- 既有 `TestResolveTaskAssignmentWorkFallsBackToRequester` / `Rework...` 必须保持绿（显式声明仍兜底）。
- 反向验证：仅回退分支顺序、保留其余改动时必须变红（本次 P1-1 已按同法验证，见 §6）。

---

## 2. 为什么本 PR 不含 P0-1

并行会话 `r167-workflow-ticket-closure` 于 2026-12-22T22:20:02+08:00 认领了
`itsm-backend/internal/services/bpmn_process_executor.go` 与其测试文件（租约 14400s），
改动主题同为 assignee/事务收敛。按 AGENTS.md §4「认领冲突时停止写入冲突路径」，
本轮不写该文件，改为交付同域内可独立验证的 P1-1，并把 P0-1 的根因、复现与补丁设计完整留档于此。
不得用 `--force-reclaim` 覆盖在途工作。

### 2.1 租约已释放，但同一函数仍有未合并改动（接手前必读）

`2026-12-22T23:01:20+08:00` 该会话释放租约（`claims: []`），本轮随后已认领
`bpmn_process_executor.go` 与 `bpmn_process_executor_assignment_test.go` 并建立隔离树
`/private/tmp/itsm-r167-p01`（分支 `fix/v8.5-r167-bpmn-requester-sod`）。
但对方已把同一处改动开成 **未合并的 PR #396**（`fix/v8.7-r167-workflow-ticket-closure`，QA-0388）：

- 它把 `getDefaultAssignee` 的签名改为 `(ctx, txc, instance, task)`，并改了
  `resolveTaskAssignment` 内 1314-1345 行的两处调用 —— 正是 §1 补丁要重写的区域；
- 它**没有**改 §1 指出的取值顺序（1337 行 `requester_id / triggered_by / assignee_id` 原样保留），
  所以 P0-1 依然成立、未被 #396 顺带修掉。

结论：**P0-1 必须排在 #396 之后**（等其合并再 rebase，或与之约定同批改写），
不得在 main 上另起一份同函数实现制造双实现与冲突。

### 2.2 §1 补丁设计的一处安全约束（本轮新发现，须在实现前先验证）

`authorizeTaskActorWithClient`（`bpmn_process_executor.go:628-639`）只对
`assignmentSource == "triggered_by"` 的「回落认领态」放行受控信任：变更审批链 / 发布非创建人 /
服务请求 `canApprove` 走业务侧资格校验后，靠这条放行才能完成由创建人独占回落的待办
（回归锁见 `handlers/change/approval_deadlock_fix_test.go`、`internal/services/bpmn_approval_fix_test.go:72-110`）。

因此 §1 第 2 条「未声明 `taskPurpose` 的节点一律留待指派」不能按 XML 声明一刀切：
`release_approval_flow.bpmn` 等未声明用途的审批节点一旦变成
`assignee == "" && candidateUsers == ""`，业务审批桥接路径会落到
`:660` 的 403 分支，把已经可用的审批动作堵死。可用的准入判据需要复用
`inferredTaskPurpose`（`bpmn_approval_bridge_service.go:87-110`）的语义，
把「按名称/节点 ID 推断出的 `approval`」与「推断为空的未知用途」分开处理，
并在改动前先用 `handlers/change` 与 `internal/services` 两组既有回归确认不误伤。
工单侧不受此约束影响：`ticket_workflow_service.go:2353-2363` 已经为
「无受理人且无候选池」的待办走 `WithBPMNSystemAdvance`。


---

## 3. P1-1：升级动作只翻状态、不升优先级（本 PR 已修）

### 复现方式（修复前实测）

```bash
POST /api/v1/tickets  {"title":"R167 escalation probe","priority":"high","type":"incident"}  # → id 4
POST /api/v1/tickets/4/escalate {"reason":"SLA breach risk, needs senior engineer"}
```

修复前 DB 事实：`status=in_progress, priority=high, assignee_id=NULL, version=2`。
接口返回 200 / `code=0`，但优先级没动、处理层级没动、`reason` 不进工单可见字段。

### 根因

`itsm-backend/handlers/ticket/repository_impl.go`（原 574-586 行）只提交
`UpdateParams{Status: in_progress, Version: current.Version}`；
而同一 handler 的 Swagger 契约写的是「将工单升级到更高优先级/处理层级」
（`handlers/ticket/handler.go:710`），`reason` 还是必填字段
（`dto/ticket_dto.go:307-309`）。实现弱于自己声明的契约，
前端 `TicketDetail.tsx:560` 已有真实入口，用户点「升级」看不到任何升级效果。

### 影响

SLA 违约升级是企业 ITSM 的头条能力；状态变了而优先级不变会让
SLA 仍按原档位计时，服务台与甲方都拿不到「已经升级过」的可验证事实。

### 修复（本 PR）

`handlers/ticket/repository_impl.go` 新增 `escalatePriorityLadder`，在同一次 CAS 更新内
把优先级推一档：`low→medium→high→urgent→critical`，`critical` 封顶保持，
词表外存量取值原样保留（不凭空造非法值）。**不改受理人**——
历史实现里的硬编码 `1/2/3` 正是 P2-2 的缺陷来源，本轮不继承。

### 验证

- 单测 `handlers/ticket/escalate_priority_test.go`：五档梯子 + 未知值 + 跨租户拒绝。
- 反向验证：把 `repository_impl.go` 还原到 HEAD 后重跑，`high→urgent`、`urgent→critical`
  两条断言按预期变红（见 §6）。
- 真实 Router 实测（重新编译后端、走 HTTP）：`priority: high → urgent`，DB 行同步确认。

---

## 4. 其余发现（未修，按依赖排序）

### P1-2 工单活动日志伪造无操作者条目

`internal/services/ticket_service.go:2015-2026`：

```go
addActivity("first_response", ..., *tkt.FirstResponseAt, 0, "", nil, nil)
addActivity("resolved",       ..., *tkt.ResolvedAt,      0, "", nil, nil)
addActivity("closed",         ..., *tkt.ClosedAt,        0, "", nil, nil)
```

实测 `GET /tickets/4/history` 只有 1 条 `created`（`userId=1, userName=""`），升级动作完全不出现；
`first_response/resolved/closed` 的操作者被硬编码成 `0`，
`assigned` 条目则把**受理人**当成操作者写进 `userId`（`:2016`）——
谁点的「分配」和谁被分配是两件事。`tickets` 表没有 `resolved_by/closed_by/first_response_by`
列（`ent/schema/ticket.go` 只有时间戳与 `rated_by`），所以历史页现在无法回答「谁解决的这张单」。
修复需要先决定事实来源（`audit_logs` 已含真实 `user_id` 与 `request_body`，见实测 §6），
属新增持久语义，受本地 Ent codegen 不可用约束，故不与本 PR 混装。

### P2-1 域级审计记 `user_id=0`

`internal/services/approval_service.go:724-733` 固定 `SetUserID(0)`。
实测确认该行会真实落库：`audit_logs` id 28/30 中 `approval_config_evaluated` 的 `user_id=0`。
HTTP 层审计本身是对的（同一次请求 id 30 `escalate` 记 `user_id=1` 且
`request_body` 完整保留了 reason），所以这是**纵深链路上的一个断点**而非全局缺失：
按 AGENTS.md §8「审计日志记录真实操作者」应收口为传入 actor。改动面小，适合与 P1-2 同批。

### P2-2 升级逻辑三处并存（违反「禁止双实现」）

同一语义存在三份实现：

- `handlers/ticket/repository_impl.go:574`（**唯一生产可达**，本 PR 修的就是它）；
- `internal/services/ticket_service.go:1852`；
- `internal/services/ticket_lifecycle_service.go:144`。

后两者只能从测试到达（全仓 `EscalateTicket(` 调用方仅 `handlers/ticket/service.go:538` 与各 `*_test.go`），
而它们调用的 `getEscalationAssignee`（`ticket_service.go:2052-2061`、
`ticket_lifecycle_service.go:398`）无视传入的 `tenantID` 参数直接 `return 1/2/3`——
一旦被接回真实入口，就会把工单派给任意租户的 id 1/2/3，既不过 `ValidateAssignee`
（`internal/services/ticket_service.go:1407`）也不保证用户存在。
建议按 AGENTS.md §1 与 §5 构造保证：确认零调用点后连同重复梯子函数一并退役。

### P2-3 模板未声明 `itsm:taskPurpose`

`internal/bpmntemplates/bpmn/*.bpmn` 中只有 `service_request_flow.bpmn`（L26/40/54/77/85/96）声明了用途。
其余 20 个模板（含 `ticket_general_flow.bpmn`、`release_approval_flow.bpmn` 等审批流）留空，
于是引擎按 `work` 处理，P0-1 的兜底与「审批节点剔除发起人」两道防线一起失效。
补声明要同时考虑存量租户库里已固化的 `process_definitions` XML（改模板不会自动改写存量定义），
属于需要迁移策略的独立批次，不宜与引擎改动混做。

### 环境可复现性观察（非产品缺陷，但影响交付）

`config.yaml` 与 `migrations/` 均按进程 cwd 解析：从 `/tmp/itsm-r167/run` 启动时，
缺 `migrations` 目录会让 bootstrap 直接 EXIT=1（`read migrations dir "migrations": no such file or directory`）。
与既有「seed 配置 cwd 依赖」同类，私有化部署换目录会静默丢配置，建议改为可注入的绝对路径或显式 flag。

---

## 5. 修复依赖关系

```
P0-1 引擎取值顺序  ←── 排序依赖：未合并的 PR #396 正在改同一函数（§2.1），须等其合并后 rebase
   │                 实现前置校验：§2.2 的 triggered_by 受控信任放行，禁做一刀切用途门禁
   │
   ├── P2-3 模板声明 taskPurpose（迁移策略：存量 process_definitions 不会随模板更新）
   └── P1-2 活动日志操作者  ──→ 需要新增持久列（受本地 Ent codegen 不可用约束）
                                     └── P2-1 域级审计 user_id=0（同批收口最省）
P1-1 升级优先级  ✅ 本 PR
P2-2 双实现退役  ←── 独立，零调用点即可构造性保证安全
```

## 6. 本轮验证记录

| 检查 | 命令 | 结果 |
|:--|:--|:--|
| 窄单测（含修复） | `go test ./handlers/ticket/ -run TestEscalateTicket -count=1` | PASS |
| 反向验证（还原 HEAD） | 同上，`repository_impl.go` 替换为 HEAD 版本 | **FAIL（预期）**：`high→urgent`、`urgent→critical` 断言变红 |
| 领域套件 | `go test ./handlers/ticket/ -count=1` | PASS |
| 格式 | `gofumpt -l handlers/ticket/repository_impl.go handlers/ticket/escalate_priority_test.go` | PASS（无输出） |
| 真实 Router 实测 | 重编译后端 → `POST /tickets/5/escalate` → `tickets` 行 | PASS：`priority high→urgent`，`version 1→2` |
| 跨租户 | `TestEscalateTicket_RejectsCrossTenantTicket` | PASS（修复前后均绿，属行为钉，非区分性用例） |
| 全量后端套件 | `go test ./...` | NOT_RUN（改动仅及 `handlers/ticket`，先跑最窄相关集） |
| P0-1 引擎回归 | 见 §1「回归测试方法」 | BLOCKED（同一函数有未合并的 PR #396，见 §2.1） |
| P0-1 基线（改动前跑绿） | `go test ./internal/services/ -run 'TestResolveTaskAssignment\|...' -count=1` | **NOT_RUN**：`internal/services` 冷缓存编译超过 15 分钟仍未跑完（与既有「全树 Go 构建冷缓存超时」同源）。首轮误报「已完成」是 `cmd \| tail` 吞掉了超时退出码，已按无管道口径复核为未完成。**接手前必须先拿到该基线的真实结果**。 |
| P1-2 审计链路 | `audit_logs` 查询确认 HTTP 审计含真实 `user_id` 与 reason | 已完成取证，未改代码 |
| 前端 | — | NOT_RUN（无前端改动） |
| 产品漂移门禁 | `bash scripts/parallel/gate-at-head.sh` | PASS（C.6 汇总 0 FAIL / 0 WARN；结论行确认既有红均可在 HEAD 基线复现） |

## 6.1 PR #397 的 CI 实测结果

| 检查 | 结果 | 归因 |
|:--|:--|:--|
| Backend 构建 / Lint / 单测、Docs Gate (C.6 hard)、Script Guard、API Contract / Field Naming / Route Registration、Engineering Contract Guard、Swagger Freshness、Version Truth、Secret Detection、Dependency Review、Fresh install · empty volume、Trivy Vulnerability Report | PASS | — |
| Trivy Gate (High and Critical) | **FAIL** | **存量红，与本 PR 无关**：`itsm-cli/package-lock.json` 的 `http-cache-semantics 4.2.0`（CVE-2026-93750，修复版 4.3.0）。同一条红在 `main` 的 push 运行 `51066750581` 以及 `fix/v8.6-r166-sla-config-closure`、`fix/v8.3-r163-knowledge-publish-tenant` 等无关分支上同样出现；本 PR 只改 `itsm-backend/handlers/ticket/` 与文档，未触碰任何 lockfile。 |
| Frontend / Test | 取证时仍 PENDING | 无前端改动，等 CI 自然收敛 |
| Deploy GitHub Pages / Go Security Scan | SKIPPING | 触发条件不匹配（非 main push） |

合并仍需人工审批；本轮未做任何部署或 Tag 动作。

## 7. 台账登记待办

`docs/quality/defect-backlog.md` 现由并行会话 `2026-12-22-r164-audit-tool` 认领，按 AGENTS.md §4
本轮不写入该文件，因此 P1-1 与 P2-x 尚未取得 QA 编号，提交信息与 Changie 分片的 `QA` 字段暂记 `N/A`。
租约释放后需按本仓库台账格式补登记：P1-1（升级只翻状态）、P1-2（活动日志伪造操作者）、
P2-1（域级审计 `user_id=0`）、P2-2（升级三处并存）、P2-3（模板未声明 `itsm:taskPurpose`），
并把 P0-1 的实测证据（§1 的 `process_tasks` 行）作为该条目的复现依据。
