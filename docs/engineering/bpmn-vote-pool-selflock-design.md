# BPMN 会签投票的连接池自锁治理（V3.0 第 27 轮）

## 1. 问题与定级

定级：第一优先级（可用性 / 数据损坏）。不涉及权限绕过，不改租户边界。

`internal/services/bpmn_task_service.go::Vote`（会签投票，HTTP 入口
`PUT /api/v1/bpmn/tasks/:id/vote`）在 `tx := s.client.Tx(ctx)` 已经占用一条连接池
连接之后，仍在事务内用**根 client** 做了两次数据访问：

| 位置 | 访问 | 说明 |
|:---|:---|:---|
| `resolveCounterSignTask(ctx, s.client, taskID, tenantID)` | `ProcessTask` 查询 | 解析会签子任务（数字主键或业务键，限本租户） |
| `NewCustomProcessEngine(s.client, s.logger)` → `authorizeTaskActor(ctx, task)` | `User` 查询 | `authorizeTaskActorWithClient` 内部 `client.User.Query()` 查操作人 |

`defer tx.Rollback()` 只在函数返回时生效，救不了事务内的第二次取连接。生产装配把
同一个根 `client` 注入引擎与任务服务（`internal/services/bpmn_process_engine.go:94`），
因此该路径**必然触发**，不是罕见错误分支：

- `MaxOpenConns=1`：每一次会签投票永久阻塞（不是慢，是永不返回）；
- `MaxOpenConns=N`（生产 `database.go:284` 配置为 25）：N 个并发投票各持一条事务
  连接、又都等第 N+1 条连接，整个进程连接池被自己耗死，连无关请求一起挂住。

会签投票是「多人审批必须逐个点头」的唯一入口。挂死意味着任何一票都投不出，审批链
在会签节点上永久卡住；事务未提交，连审批决策底账（`process_approval_decisions`）都
不会落库——审计事实缺失与流程不可用同时发生。

与第 26 轮（`ReassignTask` 的同类自锁）是同一根因的两个入口：那次修的是
`bpmnTaskService.AuthorizeTaskAccess` 内的三处根 client 访问，这次修的是 `Vote` 内
的两处。

## 2. 修复设计

事务内的只读判定一律复用事务句柄，判定语义逐字不变：

```go
// 事务内的只读判定必须复用 tx.Client()：任务解析与归属授权都要读库，
// 用根 client 会在事务已持有一条连接时再向池里要第二条——池=1 时永久
// 阻塞，池=N 并发时把整池占死，连无关请求一起挂住（V3.0 r27）。
task, err := resolveCounterSignTask(ctx, tx.Client(), taskID, tenantID)
...
if err := s.completeTaskEngine().authorizeTaskActorWithClient(ctx, tx.Client(), task); err != nil {
    return err
}
```

三点说明：

1. `resolveCounterSignTask` 本就接收 `client *ent.Client` 形参，只是此前传的是根
   client；改传 `tx.Client()` 无需改签名。
2. `authorizeTaskActorWithClient` 是既有包内方法，本次改用**带 client 形参**的变体
   替代无参的 `authorizeTaskActor`，判定逻辑完全相同（`e.client` 在该方法内零引用，
   只用到 `e.logger`）。
3. 原来每次投票都 `NewCustomProcessEngine(s.client, s.logger)` 现造一个引擎只为做
   归属判定；改用 `s.completeTaskEngine()` 复用所属引擎实例。`completeTaskEngine()`
   在 `s.engine == nil` 时仍回退为新建裸引擎，行为与旧实现一致。

零 schema / 零迁移 / 零权限码 / 零路由 / 零新生产文件 / 零新依赖；L.1 仍 124、
L.3 仍 0。改动集中在一个已有生产文件的两个调用点。

## 3. 验证证据

测试 `itsm-backend/handlers/bpmn/bpmn_vote_pool_postgres_test.go`（真实 PostgreSQL 16，
按 `ITSM_BPMN_VOTE_DSN` 启用，未设置即 skip，不制造无库假绿）。放在 `handlers/bpmn/`
而非 `internal/services/`，避免加剧 C.6.4 既有基线漏账。

夹具复用同包既有的可执行 BPMN 常量 `countersignWireBPMN`（开始 → 会签用户任务 →
结束）与节点键 `CounterSignTask`，使末票达标后的父任务推进走真实 BPMN 校验与流程
推进路径，而非用占位 XML 掩盖业务。

- **先红后绿**：未修改代码上，池=1 两例分别 9.89s / 8.90s 触发真实时钟看门狗；
  修复后分别 0.77s / 0.91s 通过。
- **池=5 五路并发**：修复后 0.96s 通过，每路都真实落库为 `completed`。
- **归属判定没被修掉**（负例）：同租户但非该子任务 assignee 的用户投票必须被拒，
  且不得改动子任务状态、不得留下审批决策底账。防止有人用「删掉整段授权」来消除自锁。
- **本票真的投出去了**：正例断言子任务落 `completed`，且 `process_approval_decisions`
  恰有 1 条 `action=approve / decision=approved` 的决策底账。
- **反向验证 1**：把任务解析改回 `s.client` → 池=1 两例分别 8.92s / 8.86s 再次超时。
- **反向验证 2**：把归属授权改回 `s.client` → 池=1 两例分别 8.91s / 8.90s 再次超时。
- **反向验证 3**：整段删除归属授权（假修复）→ 负例精确红在「期望报错但得到 nil」，
  正例仍绿——证明负例确实在守授权边界，不是在守自锁。
- 三路反向验证均先 `cp` 备份、替换后实测、`cp` 恢复并 `cmp` 逐字一致。

看门狗使用真实时钟而非 ctx 超时：ctx 超时会把「等连接」变成 deadline 错误，掩盖自锁根因。

## 4. 兼容性 / 安全 / 回滚

- 行为兼容：任务解析与归属授权的判定逻辑逐字未变，只是换用事务句柄执行只读查询；
  `s.engine == nil` 的直构路径行为与旧实现一致。
- 数据兼容：事务结构、写入顺序、CAS 条件（`StatusEQ(assigned)`）与审计写入均未变；
  无 schema 变化、无存量数据需回填。
- 安全：**授权判定被保留且被负例锁定**——非候选人仍被拒，且拒绝路径不落决策底账、
  不改任务状态。本次修复只改「用哪条连接读」，不放宽任何判定。
- 回滚：单文件回退即恢复旧行为（会重新引入自锁）；无需迁移、无需清理数据。

## 5. 遗留

- 同类事务内根 client 访问仍待逐项处理：`provisioning_service.go` 交付失败投影、
  `sla_alert_service.go` 严重预警取邮箱、`handlers/change/service.go` 审批/会签链
  事务内裸 SQL 取连接（面广，需造 tx 版读取）。
- 本轮零前端改动；分支未部署到任何栈，未做登录后浏览器取证。
