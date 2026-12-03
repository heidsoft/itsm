# BPMN 任务重新分配的连接池自锁治理（V3.0 第 26 轮）

## 1. 问题与定级

定级：第一优先级（可用性 / 数据损坏）。不涉及权限绕过，不改动租户边界。

`internal/services/bpmn_task_service.go::ReassignTask` 是「审批人休假 / 离职 / 误派单」的
恢复路径。它在 `tx := s.client.Tx(ctx)` 已经占用一条连接池连接之后，仍在事务内调用
`s.AuthorizeTaskAccess(ctx, task, true)`。该授权函数所有数据访问都使用根 `client`：

| 位置 | 访问 | 说明 |
|:---|:---|:---|
| `middleware.AuthorizeResourceForRole(ctx, s.client, role, "task", "admin", ...)` | `loadPermissionsByMode` → 权限表 | 有 RBAC 角色上下文时触发 |
| `s.client.User.Query().Where(user.ID(userID), user.TenantID(...))` | 用户表 | 无 `task:admin` 时必然触发 |
| `s.completeTaskEngine().authorizeTaskActorWithClient(ctx, s.client, task)` | `client.User.Query()` | 归属/候选人判定必然触发 |

`defer tx.Rollback()` 只在函数返回时生效，救不了事务内的第二次取连接。生产装配
（`internal/services/bpmn_process_engine.go:94`）把同一根 `client` 同时注入引擎与任务服务，
因此该路径**必然触发**，不是罕见错误分支：

- `MaxOpenConns=1`：每次重新分配永久阻塞，既无成功也无错误返回；
- `MaxOpenConns=N`：N 个并发重新分配各持一条事务连接、又都等第 N+1 条连接，整个进程
  连接池（含无关请求）被自己耗死。

后果：唯一可用的恢复路径挂死，流程卡在无人可批的状态，任务改派与恢复审计底账都无法落库。

## 2. 修复设计

引入包内显式 client 变体，把「用哪个 client 查询」交给调用方决定，判定语义逐字不变：

```go
func (s *bpmnTaskService) AuthorizeTaskAccess(ctx, task, requireActor) error {
    return s.authorizeTaskAccessWithClient(ctx, s.client, task, requireActor)
}
func (s *bpmnTaskService) authorizeTaskAccessWithClient(ctx, client, task, requireActor) error { ... }
```

- 公开入口 `AuthorizeTaskAccess` 仍传 `s.client`，`dto.TaskCatalog` 签名、全部 5 个外部
  调用方（含 `handlers/bpmn/workflow.go`）行为不变；
- `ReassignTask` 在事务内改传 `tx.Client()`，归属判定与后续任务改派、审计写入共用同一
  事务连接，不再向根池二次取连接。

其余 `AuthorizeTaskAccess` 调用点（`AssignTask` / `CancelTask` / `SetTaskVariables` /
会签创建）经核验均不在事务内，本轮不改。零 schema / 零迁移 / 零权限码 / 零路由 /
零新生产文件 / 零新依赖；L.1 仍 124、L.3 仍 0。

## 3. 验证证据

测试 `itsm-backend/handlers/bpmn/bpmn_reassign_pool_postgres_test.go` 用真实 PostgreSQL 16，
由 `ITSM_BPMN_REASSIGN_DSN` 启用，未设置即 skip（不制造无库假绿）。放在 `handlers/bpmn/`
而非 `internal/services/`，避免加剧 C.6.4 既有基线漏账。

- **先红后绿**：未修改代码上，池=1 用例 9.09s 触发真实时钟看门狗、池=5 用例 8.64s 超时；
  修复后分别为 0.62s / 0.57s 通过。看门狗用真实时钟而非 ctx 超时，避免把「等连接」
  伪装成 `deadline exceeded`。
- **不删功能**：断言目标处理人、任务状态与 `reassigned` 审计记录真实落库（各 1 条 / 5 条），
  防止把根因「修」成直接跳过归属校验。
- **反向验证 1**：把 `ReassignTask` 的 `tx.Client()` 改回 `s.client` → 两例分别 8.57s /
  9.17s 再次超时。
- **反向验证 2**：在变体内部把三处 `client` 全部中和回 `s.client`（保留调用点写法）→
  两例分别 8.57s / 13.93s 再次超时。
- 两路均先 `cp` 备份、替换后实测、`cp` 恢复并 `cmp` 逐字一致。

## 4. 兼容性 / 安全 / 回滚

- 行为兼容：公开接口与全部现有调用方不变；`tenantctx.IsSystemBypass`、RBAC `task:admin`
  直通、`assigned_by` / `delegated_from` 放行等分支逐字保留。
- 数据兼容：归属判定改走事务连接，读到的仍是同一条事务快照内的任务与用户，判定更一致；
  无 schema 变化、无存量数据需回填。
- 安全：不引入跨租户查询，所有 `tenantID` 谓词保持原样；没有放宽或新增授权面。
- 回滚：单文件回退即恢复旧行为（会重新引入自锁）；无需迁移、无需清理数据。

## 5. 遗留

- 同类事务内根 client 访问仍待逐项处理：`Vote` 的 `resolveCounterSignTask(ctx, s.client, ...)`
  与 `NewCustomProcessEngine(s.client)`、`provisioning_service.go` 交付失败投影、
  `sla_alert_service.go` 严重预警取邮箱。`Vote` 有其他会话未提交改动，本轮刻意避开。
- 本轮零前端改动；分支未部署到任何栈，未做登录后浏览器取证。
