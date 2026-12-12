# BPMN 任务对象级授权必须落在请求租户内（V4.0 r14）

## 1. 问题

`authorizeTaskAccessWithClient` 接收**调用方传入的任务实体**，判定顺序是：

```go
if task == nil { return 任务不存在 }
if tenantctx.IsSystemBypass(ctx) { return nil }
// ← 这里没有租户收窄
userID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
// ...task:admin 短路：按 task.TenantID 取角色定义
```

`task:admin` 短路**按 `task.TenantID` 取角色定义**——传入非本租户的任务时，
当前用户会拿**对方租户的角色配置**换到授权。请求缺租户上下文时同样走到这条短路。

两处缺口：

| 缺口 | 后果 |
|:---|:---|
| 跨租户任务 | 拿对方租户的 `task:admin` 定义给自己授权 → 越权操作他人流程任务 |
| 缺租户上下文 | 判定落到 `task.TenantID` 而非请求租户 → 同上 |

另有 `CancelTask` 的更新只带 `processtask.ID(task.ID)`，缺租户谓词。

## 2. 判据

- 授权判定必须先落在**请求租户**内，再谈角色与归属。
- 跨租户任务按「**任务不存在**」处理（404），不向调用方确认任务归属——
  与 `resolveCounterSignTask` 的口径一致，避免通过错误差异探测他租户任务是否存在。
- 缺租户上下文直接拒绝（fail-closed），不允许退化成「按任务自身租户判定」。
- 同租户内的 admin / 处理人 / 非处理人语义不变。

## 3. 修复

```go
tenantID, err := requireBPMNTenantContext(ctx)
if err != nil {
    return err
}
if task.TenantID != tenantID {
    return common.NewBusinessError(common.NotFoundCode, "任务不存在", "")
}
```

`CancelTask` 的更新补上 `processtask.TenantID(task.TenantID)` 谓词。

## 4. 守卫

`itsm-backend/internal/services/bpmn_task_object_auth_tenant_scope_test.go`，
7 个子例，SQLite 与真实 PostgreSQL 跑**同一套**（`taskAuthScopeContract`）：

| 子例 | 断言 |
|:---|:---|
| 跨租户任务不得凭 `task:admin` 放行 | 404 |
| 缺租户上下文不得放行 | 拒绝 |
| 本租户 `task:admin` 仍然放行 | 放行（防过度收窄） |
| 本租户处理人仍然放行 | 放行 |
| 本租户非处理人仍然拒绝 | 403 |
| 取消任务不得跨租户生效 | 拒绝 |
| 本租户取消仍然生效 | 生效 |

### 4.1 库名 fail-closed 护栏

本守卫会 `client.Schema.Create(ctx)` **建表并写入夹具数据**——DSN 拼错（例如误指向生产库）
就是破坏性操作。因此校验 DSN 指向的库名必须以 `itsm_init_test_bpmn_task_auth` 开头，
不满足就 **fail-closed 报错**而不是继续跑。

与 `ci_ticket_link_tenant_postgres_test.go` 的 `ciLinkTestDBPrefix`、
以及同族的 `bpmn_task_actor_username_collision_test.go` 同一约定。

### 4.2 接线

守卫在 DSN 未设时 `t.Skip`——**「守卫存在」≠「守卫生效」**。
接线由 **#271** 承载（同一 workflow、同族两个守卫一次接齐，避免两个 PR 改同一文件冲突）：
`ITSM_BPMN_TASK_AUTH_DSN` / 建库列表 / 测试命令 / 「零静默跳过」统计的 `-run` 限定。

## 5. 验收证据

| 命令 | 结果 |
|:---|:---|
| `go test ./internal/services/ -run 'TestTaskObjectAuth' -count=1 -v`（SQLite） | PASS / EXIT=0，7 子例全绿 |
| `ITSM_BPMN_TASK_AUTH_DSN=... go test ./internal/services/ -run 'TestTaskObjectAuth_TenantScope_Postgres' -count=1 -v`（真实 PG 17） | PASS / EXIT=0，7 子例全绿（2.01s） |
| 库名护栏负例：DSN 指向不满足前缀的库 | **FAIL / EXIT=1**，`requires a database named itsm_init_test_bpmn_task_auth...` |
| **反向注入**：移除 `requireBPMNTenantContext` + 租户比对 | **FAIL / EXIT=1**，SQLite 与真实 PG 均精确红在「跨租户 task:admin 放行」与「缺租户上下文放行」两条 |
| `cp` + `cmp` 逐字恢复 | `RESTORE=byte-identical`，无 `REVERSE-INJECTION` 残留 |

环境：本地独立 PG 容器 `pgvector/pgvector:pg17`（端口 55432，库 `itsm_init_test_bpmn_task_auth`）——
**不连 prod 库**。

## 6. 边界

零 schema / 迁移 / 路由 / 权限码 / API 契约变更。C.6.4 棘轮 `shared_services_go_files` 386→387，
基线与分层钉值同 commit 同步（新增 1 个测试文件，零新增生产文件）。
