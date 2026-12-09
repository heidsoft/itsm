# 变更审批事务内二次借连接（自锁）——设计与修复

日期：2026-12-09 · 范围：`itsm-backend/handlers/change`、`itsm-backend/database`

## 1. 现象

审批人在变更详情点「通过」或「驳回」，请求永不返回：无 HTTP 响应、无错误日志、
无超时，前端表现为无限转圈。进程不崩、其他请求正常——所以监控上看是「这个页面卡了」，
而不是「服务挂了」。

## 2. 根因

`Service.TransitionStatus` 把「BPMN 桥接 + 变更状态 CAS + 审批链收口」收进同一个
`WorkflowTx`（`database/sql` 事务 + 绑定该事务的 ent client）。事务开启后，函数内部
仍有两处读会**重新向连接池要连接**：

| 位置 | 读法 | 后果 |
|:---|:---|:---|
| 审批人校验 / 会签求值读审批链 | `repo.GetApprovalChain` → `database.WithTenantSQL` → `rls.AcquireConn(db)` | 二次借连接 |
| 审批决定读取 | `s.GetBPMNApprovalDecisions` → `s.entClient`（池绑定 client） | 二次借连接 |

`change_approval_chains` 没有 Ent schema（纯子表，用原生 SQL），所以第一处必须走
`database/sql`；而 `WithTenantSQL` 的设计前提是「调用方没有事务」，它每次都会
`db.Conn(ctx)`。事务已经占着一条物理连接时：

- **池容量 = 1** → 第二条永远借不到，`db.Conn` 无超时地阻塞，请求挂死；
- **池容量 = N** → N 个并发审批把池占满后整体阻塞（症状退化为「高峰期审批很慢」，
  比挂死更难归因）；
- 无论容量多少，读到的都是**事务外快照**——会签求值看不到本事务刚写入的那一票，
  这是同一处代码的第二个语义缺陷（在多连接池下才暴露）。

## 3. 修复

### 3.1 新增 `database.WithTenantSQLTx`

`WithTenantSQL` 的「调用方已持有事务」版本：复用调用方 `*sql.Tx`，**不**调用
`AcquireConn`。租户一致性校验（参数租户必须为正、且与 ctx 租户一致）原样保留——
不因为复用连接就放松隔离；RLS 会话变量由开启事务的那条连接携带（`SET SESSION`
在事务内可见），因此隔离语义不变。

### 3.2 仓储层：事务内读原语

- `changeApprovalChainRepository.ListByChangeTx(ctx, tx, ...)`
- `changeRollbackStepRepository.ListByChangeTx(ctx, tx, ...)`

两者与池版本共用同一份 SQL 与扫描逻辑（抽出 `approvalChainSelect` /
`queryRollbackSteps`），避免「事务版复制一份 SQL」导致列顺序漂移。

### 3.3 服务层：事务句柄优先

- 新增可选接口 `approvalChainTxReader`，由 `EntRepository` 实现
  `GetApprovalChainTx(ctx, tx *WorkflowTx, ...)`；`WorkflowTx.RawTx()` 暴露原生句柄。
- `TransitionStatus` 三处审批链读取统一走 `getApprovalChainInTx`：有 `WorkflowTx`
  用事务句柄，否则（mock/legacy 装配）退回池路径。
- 审批决定读取改用 `tx.Client()`：会签求值必须读得到本事务刚写入的票。
- 回滚清单门禁（`rolled_back` 前置校验）**明确放在开启事务之前**：它是纯前置校验、
  不依赖事务内新写入的行，前置执行既安全又不会自锁。

不使用可选接口而是加进 `Repository` 接口？——mock 仓储没有原生句柄，强行加入会让
全部既有 mock 编译失败，且语义上并不成立（「事务内读」对无事务的装配没有意义）。

## 4. 回归测试（判别性）

### 4.1 `handlers/change/workflow_tx_pool_guard_test.go`

| 用例 | 断言 |
|:---|:---|
| `TestTransitionStatus_RejectWithSingleConnPool` | 池容量=1，驳回必须返回 200 级成功、状态 `rejected`、审批链 `obsolete` |
| `TestListApprovalChain_InsideTxWithSingleConnPool` | 事务内读审批链必须返回数据，不得挂死 |

单连接池是把「二次借连接」从「偶发慢」变成「确定性挂死」的最便宜手段；用例必须
goroutine + `select` 超时，否则挂住整个测试进程。压池必须在**种子数据之后**——
种子阶段本身要多次借连接。

### 4.2 `database/tenant_sql_tx_test.go`

锁 `WithTenantSQLTx` 的四条契约：不二次借连接（单连接池判别）、拒绝 ctx/参数租户
不一致、拒绝租户 0、拒绝 nil 事务。

### 4.3 反向注入（三路，均精确变红后 `cmp` 逐字恢复）

1. `getApprovalChainInTx` 退回 `repo.GetApprovalChain` → 主用例挂死；
2. 审批决定退回 `s.entClient` → 主用例挂死（证明第二处同样致命，只修第一处不够）；
3. `GetApprovalChainTx` 内部退回池路径 → 仓储层用例挂死（证明 `ListByChangeTx`
   本身有判别力，不是被上层掩盖）。

第 3 路尤其重要：如果只写 service 层用例，把仓储改成「表面接 tx 实际走池」也能过，
因为上层已经不再二次借连接——那正是「用例集判别力不足」的典型形态。

## 5. 未覆盖 / 后续

- `internal/services/dashboard_repository.go` 的三处 `WithTenantSQL` 与
  `handlers/cloudsignal/repository_impl.go` 的十九处属**独立请求路径**（无外层事务），
  不受本缺陷影响；但若将来把这些读包进事务，必须同样改用 `WithTenantSQLTx`。
- 建议后续加一条静态守卫：`WithTenantSQL(` 不得出现在已持有 `*sql.Tx` 的函数体内
  （AST 检查，参考 `internal/layering` 的写法）。本轮未做，登记为候选。
