# BPMN `create_request` 提交幂等（V3.0 第 17 轮）

> 状态：已实现，待评审。依赖同分支前置提交 `21010335a`（PR #158）引入的 `request_key` 字段与唯一索引。
> 基线：`origin/main@1c4c3b26f`。本轮零 schema 变更、零迁移、零权限码、零路由、零新生产文件。

## 1. 缺口：命令层要求 handler 去重，SR handler 没有履行

ServiceTask 走 durable command（`workflow.service_task.execute`）。命令层刻意采用 at-least-once：

- `internal/services/bpmn_process_executor.go:866` 生成幂等键
  `<tenantID>:workflow.service_task:<instanceDBID>:<elementID>:<occurrence>`。
- `internal/services/bpmn_service_task_command_handler.go:87` 把该键以 `_idempotencyKey` 注入流程变量。
- 同文件 `§事务收敛` 注释写明：**副作用在独立事务外执行、完成凭据在另一个事务提交；凭据提交前崩溃 → 重放 handler，且 `_idempotencyKey` 恒定，由 handler/外部系统按幂等键去重**。
- `internal/services/bpmn_service_task_convergence_test.go:150-153` 用行为测试锁定这一契约：
  `handler.calls == 2` 且两次 `_idempotencyKey` 相同。

而 `service/bpmn/service_request_handler.go:86-128` 的 `createRequest` 只读
`title/catalog_id/requester_id/reason/tenant_id`，**完全不读 `_idempotencyKey`**，每次执行都
`h.client.ServiceRequest.Create()...Save(ctx)` 插一条新 SR。于是：

1. worker 在副作用完成后、完成事务提交前被杀 → 重启重放 → 两条 SR；
2. `MaxAttempts: 8` 的重试同样可能重复插入；
3. 两条 SR 各自走审批、`POST /:id/provision` 各自建交付任务、worker 调云 provider **真实重复开机器/计费**；
4. 既有 `request_key` 幂等只覆盖 `POST /api/v1/service-requests` HTTP 入口，BPMN 路径绕过它。

这与上一轮（r15）修复的是同一类业务损害，但**入口不同、代码路径不同、幂等键来源不同**，属独立可验收缺口。

## 2. 幂等键来源与语义

| 项 | 取值 | 理由 |
|:--|:--|:--|
| 来源 | `variables["_idempotencyKey"]` | 命令层注入，同一 occurrence 重放恒定；不是客户端可控的 `requestId` |
| 命名空间 | `bpmn:` 前缀 | 与 HTTP 路径客户端可控的 `requestId` 分区，避免客户端构造同串命中 BPMN 建单 |
| 承载列 | `request_key`（r15 已引入） | 复用 `(tenant_id, requester_id, request_key)` 唯一索引，避免第二个近乎同义的字段 |
| 租户 | `ResolveTenantID(ctx, variables)` | 同 handler 既有 fail-closed 租户解析，不新增租户来源 |
| 申请人 | `variables["requester_id"]` | 流程定义变量，与既有建单语义一致；唯一键含该列，跨申请人各自独立 |
| 长度 | ≤128，超长用 `sha256(raw)` hex 截断 | 与 schema `MaxLen(128)` 对齐，保持确定性（同一 raw 永不漂移） |

**刻意不把 `business_key` 当幂等键**：它跨流程实例稳定，但同一业务实体合法多次申请会被误杀，
且多个 `create_request` 节点会互相冲突。跨流程去重属业务契约决策，不是本轮要闭合的「重放重复」。

## 3. 实现要点

落点：`service/bpmn/service_request_handler.go`（已有文件，L.1 棘轮不升）。

1. 计算 `bpmnRequestKey(variables)`：空 `_idempotencyKey` → `nil`（兼容没有命令层的旧调用，
   保持既有行为逐字不变）。
2. **快速路径**：按 `tenantID + requesterID + requestKey` 查既有 SR；命中即返回既有 `ID`，
   `Success=true`，`OutputVars.request_id` 填既有 ID，保证下游审批/履约作用于同一条申请。
   查询错误（非 NotFound）失败关闭，不落到插入。
3. 插入时 `SetNillableRequestKey`。约束冲突（`ent.IsConstraintError`，即并发赢家或串行重放）
   时从 DB 回查同一键的既有行并返回；不重试插入、不报错，避免 `MaxAttempts` 死信放大。
4. `request_key=NULL`（无命令键）时完全走原路径，零行为变化。

**没有事务包裹**：该 handler 由命令层在独立事务外调用，裸 `*ent.Client` 插入；
唯一索引是原子兜底，回查在冲突后直接执行（不像 r15 的 repository 有已 aborted 的 PG 事务需要 rollback）。

## 4. 安全分析

- **跨租户**：键查询与插入都带 `tenantID`（来自 `ResolveTenantID`，缺上下文即返回错误），
  他租户同键不可见、不可复用。
- **跨申请人**：唯一键含 `requester_id`，即使同一 `requestId` 串，不同申请人各自创建。
- **命名空间**：`bpmn:` 前缀使 HTTP 客户端提交的 `requestId` 不能自然命中 BPMN 建单；
  requester 仍取自流程变量而非请求体，客户端无法通过改 body 越过该分区。
- **不引入新的授权面**：无新路由、无新权限码、无新字段可写接口；`request_key` 只由受信任的
  命令层键派生，客户端不能直接为 BPMN 建单指定键（流程变量由流程定义/触发方控制，
  与 HTTP 申请入口的信任边界分离）。
- **失败关闭**：快速路径查询异常、约束冲突后回查为空/异常，均返回错误而不是新建一条 SR。

## 5. 验证口径

- SQLite 真实 ent 回归（8 例）：重放两次只落一行且 ID 相同、不同键各建各的、跨租户/跨申请人隔离、
  跨租户伪造变量仍被拒、无命令键兼容、超长键 sha256 确定性截断、`OutputVars.request_id` 指向既有行、
  派生函数空键语义。
- **确定性约束兜底探针**：用 ent hook 在 handler 的 INSERT 到达数据库前抢先写入同键行（相位机保证
  抢先行与 handler 原始 INSERT 都真实落库），强制走 `ent.IsConstraintError` 回查分支，断言复用赢家 ID、
  只有一行。日志实测出现 `conflict reused` 分支。**不依赖 goroutine 调度时序**。
- 真实 PostgreSQL 集成（env `ITSM_BPMN_SR_IDEM_DSN`，未设置则 Skip）：唯一约束 23505 真存在、串行重放
  只落一行、6 路齐发并发同键只有一行且返回同一 ID，排除 SQLite 假绿。
- **未采信 SQLite 并发用例**：SQLite 内存库不支持真并发写，`8` 协程同键实测随机报
  `database table is locked`（加 `_busy_timeout` 无效），属测试环境限制而非产品缺陷；并发语义由上面的
  PG 齐发测试 + 确定性 hook 探针真实覆盖，不保留时序依赖的假绿/假红用例。
- **反向验证**：中和幂等逻辑（去掉快速路径与 `SetNillableRequestKey`）→ 重放/冲突/长键用例红；
  只去掉约束冲突回查 → 确定性冲突探针精确红在 `UNIQUE constraint failed`。每路 `cmp` 逐字恢复。
- 全量 `go test -p 2 ./...`、`go vet`、`internal/layering`、Gate C.8、`make docs-gate`、CI 同版 gofumpt。

## 6. 兼容性与回滚

- 兼容：`request_key=NULL` 的旧流程逐字不变；存量 SR 无键，无需回填。
- 与 PR #158 同一分支叠加，不产生 ent schema 冲突；合并顺序无额外要求。
- 回滚：`git revert` 本提交即可，schema/数据无需变更；回滚后行为退回到 r15 之前的 BPMN 语义
  （重放可能重复建单），不会破坏已有数据。

## 7. 遗留

- `business_key` 维度的跨流程去重未做（业务契约决策）。
- 无 `_idempotencyKey` 的直接调用（如手工构造 `Execute` 的测试/脚本）仍无幂等；
  正常生产路径必经命令层注入。
- 本轮零前端改动、零浏览器取证（隔离树未部署运行栈），如实记录，不宣称 UI 已验证。
