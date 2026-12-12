# 任务处理人用户名匹配在跨租户同名时 fail-closed（V4.0 r13 补）

## 1. 问题

用户名唯一性是 **(tenant_id, username) 组合唯一**（`ent/schema/user.go`）。但任务处理人的归属校验只按**用户名**匹配，不看操作人来自哪个租户：

```go
matches := func(csv string) bool {
    for _, candidate := range strings.Split(csv, ",") {
        candidate = strings.TrimSpace(candidate)
        if candidate == strconv.Itoa(userID) || candidate == actor.Username {
            return true
        }
    }
    return false
}
```

跨租户进来的操作人（MSP 员工 / `super_admin` 经 `SwitchTenant` 拿到客户租户令牌，`users.tenant_id` 仍是原租户）只要与任务租户内某个用户**同名**，就能凭 `assignee` / `candidateUsers` 里的用户名顶替对方处理审批。

关键点：`SwitchTenant` 换的是**令牌里的租户上下文**，`users.tenant_id` 不变 → `actor.Username` 与任务租户内用户的 `username` 天然可能撞名；而任务表里记的却是「租户内某人」的用户名，两者语义不同却按字符串比。

### 影响面

`authorizeTaskActorWithClient` 是四条入口的共用判定：

| 入口 | 后果 |
|:---|:---|
| 任务完成 `PUT /bpmn/tasks/:id/complete` | 越权完成他人待办 |
| 会签投票 | 越权投票改变审批结论 |
| 工单驳回处理人校验 | 越权驳回他人单据 |
| 业务审批委派 | 越权代表他人审批 |

## 2. 判据

- 「按用户名指派」在**同租户内**是既有语义（历史数据里 assignee 存的就是用户名），不能改。
- 「按用户 ID 指派」是显式指向（ID 全局唯一），**不受影响**。
- 跨租户 + 任务租户内**存在同名用户** → 歧义，拒绝。
- 跨租户 + 任务租户内**无同名用户** → 保留既有跨租户用户名指派（MSP 代客操作的真实场景不能被一刀切砍掉）。

## 3. 修复

```go
usernameUsable := true
if actor.TenantID != task.TenantID {
    collision, err := client.User.Query().
        Where(user.TenantIDEQ(task.TenantID), user.UsernameEQ(actor.Username)).
        Exist(ctx)
    if err != nil {
        return fmt.Errorf("校验任务处理人身份失败: %w", err)
    }
    usernameUsable = !collision
}
```

用户名分支改为受 `usernameUsable` 约束；用户 ID 分支保持不变。

## 4. 守卫

`itsm-backend/internal/services/bpmn_task_actor_username_collision_test.go`，7 个子例，
SQLite 与真实 PostgreSQL 跑**同一套**（`actorUsernameContract`）：

| 子例 | 断言 |
|:---|:---|
| 跨租户同名用户名不得顶替认领人 | 403 |
| 跨租户同名用户名不得顶替候选人 | 403 |
| 跨租户同名用户名不得完成任务 | 403 |
| 租户内无同名时跨租户用户名指派仍然放行 | 放行（防过度收窄） |
| 按用户 ID 指派不受同名影响 | 放行 |
| 同租户用户名匹配仍然放行 | 放行 |
| 同租户非处理人仍然拒绝 | 403 |

### 4.1 库名 fail-closed 护栏

本守卫会 `client.Schema.Create(ctx)` **建表并写入夹具数据**——DSN 拼错（例如误指向生产库）
就是破坏性操作。因此校验 DSN 指向的库名必须以 `itsm_init_test_actor_username` 开头，
不满足就 **fail-closed 报错**而不是继续跑。

与 `ci_ticket_link_tenant_postgres_test.go` 的 `ciLinkTestDBPrefix` 同一约定。

### 4.2 接线（否则守卫是死代码）

守卫本身在 DSN 未设时 `t.Skip`——**「守卫存在」≠「守卫生效」**。
必须同时接进 `.github/workflows/pg-integration-guard.yml` 的四处：

1. `env.ITSM_BPMN_ACTOR_USERNAME_DSN`
2. `Create guard databases` 的建库列表（`itsm_init_test_actor_username`）
3. `Run tenant isolation and idempotency guards` 的 `go test ./internal/services/ -run '...|TestTaskActorUsernameCollision_Postgres'`
4. `Verify no guard silently skipped` 的 `-run` 限定（否则该守卫不在 SKIP 统计口径内，接线断了也看不出来）

workflow 的 `paths:` 已含 `itsm-backend/internal/services/**`，改动守卫文件会触发该 job。

## 5. 验收证据

| 命令 | 结果 |
|:---|:---|
| `go test ./internal/services/ -run 'ActorUsername' -count=1`（SQLite） | PASS / EXIT=0，7 子例全绿 |
| `ITSM_BPMN_ACTOR_USERNAME_DSN=... go test ./internal/services/ -run 'TestTaskActorUsernameCollision_Postgres' -count=1 -v`（真实 PG 17） | PASS / EXIT=0，7 子例全绿（2.24s） |
| 库名护栏负例：DSN 指向 `production_db` | **FAIL / EXIT=1**，`requires a database named itsm_init_test_actor_username...` |
| 库名护栏负例：DSN 指向 `itsm_init_test_learning`（别的守卫的库） | **FAIL / EXIT=1**，同上 |
| **反向注入**：`usernameUsable := true` 恒放行（模拟修复前的无条件用户名匹配） | **FAIL / EXIT=1**，SQLite 与真实 PG 均精确红在三个「跨租户同名」子例（`An error is expected but got nil` / `Should be true`） |
| `cp` + `cmp` 逐字恢复 | `RESTORE=byte-identical`，无 `REVERSE-INJECTION` 残留；复跑全绿 |

环境：本地独立 PG 容器 `pgvector/pgvector:pg17`（端口 55432，库 `itsm_init_test_actor_username`）——
**不连 prod 库**（prod PG 在 5433，库名不满足护栏前缀，护栏也会拦）。

## 6. 边界

零 schema / 迁移 / 路由 / 权限码 / API 契约变更。C.6.4 棘轮 `shared_services_go_files` 386→387，
基线与分层钉值同 commit 同步（新增 1 个测试文件，零新增生产文件）。
