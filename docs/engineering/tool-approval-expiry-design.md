# Agent 工具审批有效期（设计/实现记录）

## 1. 问题与证据

### 1.1 现象

AI 写工具（`NeedsApproval=true`）的审批记录**永不过期**：

- `ent/schema/tool_invocation.go` 只有 `created_at` / `approved_at`，没有任何
  `expires_at` 或 TTL 字段。
- `handlers/ai/repository_impl.go` 的 `DecideToolInvocation` 只按
  `approval_state` 做状态机校验，不比较时间。
- `internal/services/tool_executor.go` 的 `ExecuteApprovedInvocation` 在执行前
  只做主体/策略指纹复核（`RevalidateApprovedTool`），同样不看时间。

因此一条几个月前的待批写操作，今天仍可被放行并真实执行（建单、改状态、
调用外部系统）；双人审批的首票也可以无限期等待第二票。这与
`AGENTS.md`「审批通过不代表永久授权。执行前必须重新校验权限、审批有效期、
参数一致性和目标资源状态」直接冲突，并且是「审批一次 = 永久授权」的隐性
绕过路径——无需攻击任何校验，只要拖时间。

### 1.2 为什么不是「加一个字段」就够

`approved_at` / `created_at` 已经在表里，过期判定不依赖新列：

- 待决请求（`pending` / `pending_agent` / `pending_agent_two`）以创建时间为基准；
- 双人复审（`awaiting_second`）以首审时间为基准（否则首审后无限期等第二票）；
- 已批准待执行的调用以最终批准时间为基准。

新增 `expires_at` 会引入「谁写入、何时刷新、旧行怎么办」的第二套事实，
而这三个基准都能从既有列推导。故本轮零 schema、零迁移。

## 2. 不变量

1. 任意一次放行票都必须落在有效期窗口内；过期请求不能被批准。
2. 任意一次真实执行都必须基于一个仍在有效期内的最终批准。
3. 过期不是静默失败：状态落成 `expired` 并写原因，审计可回答「为什么没执行」。
4. 拒绝票不受有效期限制——叫停 AI 是安全方向，也允许管理员清理待办。
5. 有效期只有一个真源（`internal/toolapproval.TTL`），决策侧与执行侧共用。

## 3. 实现

### 3.1 单一真源

新增 `itsm-backend/internal/toolapproval`：

- `TTL = 24h`（保守默认；改变窗口是产品/安全决策，只改这一处）。
- `Expired(at, now)`：`at` 为零值视为过期（fail-closed），`now-at > TTL`
  才算过期（恰好等于 TTL 仍有效，避免边界抖动）。

24h 的理由：AI 写工具的意图（参数、目标资源、策略版本）只在上下文新鲜时
可信；更长的窗口把「忘了的审批」变成永久能力授予，更短的窗口会让下班前
提交的工单在次日无法审批。

### 3.2 决策侧（`DecideToolInvocation`）

在状态合法性校验之后、自审/双人校验之前判定：

- `pending*` → 基准 `created_at`
- `awaiting_second` → 基准 `approved_at`（首审时间）
- `approve=true` 且过期 → CAS 写 `approval_state=expired` + `approval_reason`，
  提交事务后返回 `409 / 4090`，**不创建执行命令**。
- `approve=false` 不拦截（拒绝票允许清理过期待办）。
- 并发窗口：CAS 失败（`ent.IsNotFound`）按既有「已审批，不能重复处理」返回。

### 3.3 执行侧（`ExecuteApprovedInvocation`）

在 `status=done` 幂等判断之后、`claim` 之前判定：

- 以最终 `approved_at` 为基准；过期则 CAS 写
  `approval_state=expired` + `status=failed` + `permission_check=denied` +
  原因，然后返回错误。
- 必须在 claim 之前：先 claim 会把状态推成 `running`，让「从未执行」与
  「执行到一半」在审计里不可区分；而过期调用本就不该产生任何副作用。
- 返回错误而不是 `nil`：outbox 命令应显式失败（`MaxAttempts=1` 进死信），
  否则一次过期审批的执行尝试会被记成「处理成功」。

### 3.4 复核读面（ReviewInvocation）

审批人点是「这条调用现在还该放行吗」，因此复核读面必须与决策/执行同口径：

- 决策/执行已拒绝过期审批时，复核若仍报 `allowed=true`，审批人看到的是一条
  必然 409 的调用；
- 实现上复用同一判定函数（`approvalStateExpired(state, createdAt, approvedAt, now)`），
  只是输入从 Ent 实体换成领域对象的时间字段，不在 handler 里另写时间比较；
- 过期时返回 `allowed=false`、清空 `approvalState`/`minApprovals`，原因写明
  「审批已超过有效期，请重新发起」，并落 `dry_run_denied` 审计，而不是
  `dry_run_allowed`；
- 复核仍是零副作用：不把记录改写成 `expired`，不推进执行状态。

## 4. 兼容性

- 数据库：零 DDL。`approval_state` 是普通字符串列（无枚举约束），新增值
  `expired` 可直接写入。
- API：`POST /api/v1/agent/tools/:id/approve` 新增一种 `409 / 4090` 业务结果，
  文案包含「有效期」。旧客户端仍按通用冲突提示处理，不破坏契约。
- 存量数据：已 `approved` 且长期未执行的记录，在下一次执行时被判过期并
  落 `expired`；`pending` 记录在下一次放行时被判过期。不会自动批量改写，
  避免后台任务误伤。
- 前端：`expired` 不在待办筛选的四种 `pending*` 内，会自然退出待办列表；
  如需专门展示，作为后续 UI 任务（本轮不改前端）。

## 5. 回归锁

| 用例 | 锁什么 |
| --- | --- |
| `TestExpired`（6 子例） | 零值 fail-closed、窗口边界、未来时间 |
| `TestApproveToolRejectsExpiredPendingInvocation` | 过期放行 409、落 `expired`、零命令、不记批准人 |
| `TestApproveToolAllowsInvocationInsideWindow` | 防「一律拒绝」，窗口内仍入箱 |
| `TestRejectExpiredInvocationStillAllowed` | 拒绝票不受有效期限制 |
| `TestSecondApproverCannotCompleteExpiredAwaitingSecond` | 双人首票过期后第二票被拒 |
| `TestApproveExpiredToolHTTPContract` | HTTP 409 + 业务码 + 可读文案 |
| `TestToolExecutorRefusesExpiredApproval` | 执行前拦截、零副作用、落 `expired/failed` |
| `TestToolExecutorExecutesApprovalInsideWindow` | 防「执行侧一律拒绝」 |
| `TestReview_ExpiredPendingReportsNotAllowed` | 复核报不可用、清审批态、审计为 denied、零副作用 |
| `TestReview_AwaitingSecondUsesFirstApprovalTime` | 复审基准是首审时间，不是创建时间 |
| `TestReview_ExpiredAwaitingSecondReportsNotAllowed` | 首审过期后复核不可用 |
| `TestReview_ExpiredApprovedReportsNotAllowed` | 已批准超期与执行侧同口径 |
| `TestReview_FreshPendingStillAllowed` | 防复核「一律拒绝」 |

反向验证（已完成）：

1. 中和决策侧守卫（`if false && approve && ...`）→ 决策侧 3 个过期用例精确
   红在「期望 error 得到 nil」，恢复后 `cmp` 逐字一致。
2. 中和执行侧守卫（`if false && toolapproval.Expired(...)`）→ 过期调用被
   真实执行，用例红在「期望 error / 期望零副作用」；恢复后 `cmp` 逐字一致。
3. 中和复核侧结论覆盖（`if false && blockedReason != "" ...`）→ 3 个过期复核
   用例红在 `Allowed` 仍为 true；恢复后逐字一致。
4. 把 `awaiting_second` 的基准改回 `created_at` → 「首审新鲜仍可复核」用例
   精确变红；恢复后逐字一致。

## 6. 回滚

改动仅 3 个生产文件（新增 `internal/toolapproval`、改
`handlers/ai/repository_impl.go`、`internal/services/tool_executor.go`），
复核读面一致性补齐只改 `handlers/ai/service.go` 并复用同一判定函数；
无 schema/迁移/路由/权限码。回滚只需还原这些文件；已写入的 `expired` 行是
审计事实，不应回滚（它们本来就不该再执行）。

## 7. 遗留（未在本轮处理）

- 有效期窗口目前是编译期常量，尚无可配置项；若不同租户需要不同窗口，
  应在 `toolapproval` 增加受审计的配置入口，而不是在调用方各写一份。
- 前端尚未为 `expired` 提供独立标签/筛选；当前表现为退出待办列表，
  审批页的 `STATE_LABELS` 会回退成原始 `expired` 文案（未本地化）。
- 未执行 `expires_at` 列或后台批量过期任务：过期在决策/执行/复核三个读点
  按需判定，避免后台任务误伤或引入第二套时间事实。
- `tool_invocations` 的 `approved_at` 仍是单列：双人审批只保留「最终批准
  时间 + 首审人写进 reason」，若未来需要完整审批时间线，应另建 decision
  记录，而不是继续在单行上叠字段。
