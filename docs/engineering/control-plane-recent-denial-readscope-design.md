# 控制面「最近拒绝」读面归属收口设计（V4.0 r43）

## 1. 问题

`GET /api/v1/agent/control-plane` 是 AI 工具控制面的聚合读面，一次返回工具可见面、待批队列计数、策略配置摘要、最近拒绝明细。其路由注册为：

```go
agentGrp.GET("/control-plane", middleware.RequirePermission("ai", "read"), h.ControlPlaneOverview)
```

路由闸只有 `ai:read`，该码由 `end_user` 持有（见 `migrations/20260916_agent_role_permissions.sql`）。而 `recentDenials` 查询只按租户与真实调用过滤：

```go
s.entClient.ToolInvocation.Query().Where(
    toolinvocation.TenantIDEQ(tenantID),
    toolinvocation.DryRunEQ(false),
    toolinvocation.StatusEQ("denied"),
).Order(...).Limit(10).All(ctx)
```

一条 `ControlPlaneRecentDenial` 投影包含：`toolName`、`reason`（= `permission_reason`，策略判定细节）、`runId`、`roleSnapshot`、`userId`、`policyVersion`。这些是**他人被拒绝执行的工具与理由**，属于信息面泄露。普通用户只要能调这个端点，就能读到全租户最近 10 条被拒调用。

这是同一族的缺陷：列表读面在 r18 已按 `ai:approve` 分段，工具调用详情与运行轮次在 r36 收口，全局搜索在 r38/r39 收口，分析历史在 r40 收口——控制面聚合读面是漏掉的那一条。模式是「同一域的多个读面要一起扫，修了一个不代表其余闭合」。

## 2. 判据

- 「动作安全」≠「读面安全」：审批动作由 `ai:approve` 门控，但「能看见」是独立的一层。
- 判定入口必须与审批端点同源，且必须用**多角色** `AuthorizeResource`（而非单主角色 `HasResourcePermission`）：RBACMiddleware 会把主角色 + 附加角色物化到 context，附加角色同样是生效角色。只看主角色会把「通过附加角色授予 ai:approve」的审批人误降级成只看本人，表现为「拒绝列表莫名空了」。

## 3. 修复（生产代码部分，r43 首版）

### 3.1 单一真源 scope

```go
type ControlPlaneReadScope struct {
    FullAccess  bool // 持 ai:approve → 租户全量
    OwnerUserID int  // 非全量 → SQL 层 user_id 谓词
}
```

### 3.2 handler 判定

新增 `controlPlaneReadScope(c, tenantID)`，与 `analysisReadScope`（r40）、`invocationReadScope`（r36）、审批队列读面（r18）完全同构：

- `user_id <= 0` → `(零值, false)` → handler 返回 401，根本不查；
- `entClient != nil && AuthorizeResource(ctx, client, GetContextRoles(c), "ai", "approve", tenantID)` → `FullAccess`；
- 否则（含 entClient=nil 的真源不可读）→ 收窄到本人 `OwnerUserID`。

### 3.3 SQL 层收窄

`recentDenials(ctx, tenantID, scope)`：

```go
q := s.entClient.ToolInvocation.Query().Where(
    toolinvocation.TenantIDEQ(tenantID),
    toolinvocation.DryRunEQ(false),
    toolinvocation.StatusEQ("denied"),
)
if !scope.FullAccess {
    q = q.Where(toolinvocation.UserIDEQ(scope.OwnerUserID))
}
```

收窄必须在 **SQL 层**、且**先于 Limit**：查全量后在内存里丢弃会让「最近 10 条」被他人记录占满（本人一条都看不到），且他人数据已经越过 DB 边界进进程。

非全量而 `OwnerUserID <= 0` 时返回错误（fail-closed），绝不静默退化成全量——那会把「读不到身份」翻成「看全租户」。

## 4. r50 的等价重实现（已在 main）

r43 首版引入的 `ControlPlaneReadScope` 类型，在 r50 以**等价语义**重新实现并合入 main：

- 判定入口：`handlers/ai/handler.go` 的 `invocationReadScope(c, tenantID, userID) int`；
  持 `ai:approve`（多角色 `AuthorizeResource`）→ 返回 `0` 表示「不收窄」，
  否则返回 `userID` 表示「只看本人发起」。
- SQL 层收窄：`handlers/ai/control_plane.go` 的 `recentDenials(ctx, tenantID, ownerUserID)`，
  `ownerUserID > 0` 时追加 `toolinvocation.UserIDEQ(ownerUserID)` 谓词，与租户谓词同级、先于 Limit。
- fail-closed：缺 `user_id` → handler 直接 401；`entClient` 不可读 → `canApprove=false` → 收窄到本人。

语义与 r43 的 `ControlPlaneReadScope{FullAccess, OwnerUserID}` 一一对应（`FullAccess == (ownerUserID == 0)`），
`ownerUserID` 用「0 = 全量」的哨兵值而非布尔字段，代码更短但同样 fail-closed。

因此 **r43 的生产代码不再重复实现**——本批只补 r43 独有的**路由级回归测试**。

## 5. 本批交付：路由级回归测试（r43 独有增量）

### 5.1 为什么 handler 层用例不够

r50 的回归用例（`handlers/ai/control_plane_readscope_test.go`）直接往 `gin.Context` 写身份：

```go
r.GET("/plain/cp", withCtx(plain.ID, "cp_plain"), h.ControlPlaneOverview)
```

它证明「**给定**身份时，收窄逻辑正确」，但证明不了「**路由闸到底放谁进来**」。
而本缺陷的前提正是路由闸只要求 `ai:read`——普通用户本来就进得来。
只有经真实路由栈打一遍，才能同时锁住两件事：

1. 普通用户**确实进得来**（若日后把路由闸改成 `ai:approve`，本用例的普通用户分支会 403 而失败——
   那是一次需要被看见的契约变更，而不是静默改动）；
2. 进来后**读不到他人拒绝**（canary 不得出现在响应里）。

### 5.2 测试装配

`itsm-backend/router/ai_control_plane_readscope_route_test.go`，打在真实 `SetupRoutes` 上：

- 真实 `enttest.Open` SQLite 内存库 + 真实 `role_permissions` 真源；
- 两个自定义角色 `cp_route_plain`（仅 `ai:read`）与 `cp_route_approver`（`ai:read` + `ai:approve`），
  **刻意不用 `super_admin`**——它的通配放行会掩盖 `ai:approve` 分段判定；
- 真实 JWT（`middleware.GenerateAccessToken`）→ `AuthMiddleware` → `RBACMiddleware`（物化主角色 +
  附加角色）→ `RequirePermission("ai","read")` → handler；
- 两条真实 `denied` 记录（`DryRun=false`），其中他人那条带 canary 理由。

断言：

| 子例 | 断言 |
|:---|:---|
| 只持 `ai:read` 的普通用户 | HTTP 200（进得来）+ 只看到 1 条本人拒绝 + 响应不含 canary + 不含他人工具名 |
| 持 `ai:approve` 的审批人 | HTTP 200 + 看到 2 条租户全量拒绝 + 含 canary |

### 5.3 反向验证（判别力取证）

把 handler 的收窄判定中和为「不收窄」（`ownerUserID := 0`，模拟修复前只按 tenant 过滤），
用例**精确红**：

```
--- FAIL: .../只持_ai:read_的普通用户进得来且只看到本人拒绝
    Error: "[...]" should have 1 item(s), but has 2
    Messages: 普通用户只能看到本人拒绝：{"code":0,...,"recentDenial":[
      {"id":2,"toolName":"delete_ticket","userId":2,
       "reason":"ROUTE-OTHER-USER-DENIAL-CANARY",...},
      {"id":1,"toolName":"create_ticket","userId":1,
       "reason":"own denial",...}]}
```

canary 确实出现在普通用户的响应里 → 用例具备判别力，不是恒绿。
`cp` + `cmp` 逐字恢复后复跑全绿（`RESTORE=byte-identical`，哨兵 0 命中）。

### 5.4 验收证据

| 命令 | 结果 |
|:---|:---|
| `go test ./router/ -run 'TestAIControlPlaneRouteRecentDenialReadScope' -count=1 -v` | PASS / EXIT=0，2 子例全绿 |
| 反向注入（中和收窄判定） | FAIL / EXIT=1，精确红于「应 1 条实 2 条」 |
| `cp` + `cmp` 逐字恢复 | `RESTORE=byte-identical`，无 `REVERSE-INJECTION` 残留 |
| `go test ./router/ -count=1`（整包） | PASS / EXIT=0，13.092s |
| `go test ./internal/layering/ -count=1` | PASS / EXIT=0，2.971s（C.6.4 棘轮未被突破） |
| `go vet ./router/` / pinned `gofumpt v0.7.0 -l` | 均 EXIT=0、零输出 |

环境：SQLite 内存库（`enttest.Open`）+ 真实 `role_permissions` 真源 + 真实 `SetupRoutes`；
未用真实 PostgreSQL、未启浏览器、未部署。

## 6. 边界

本批**不改生产代码**：`control_plane.go` / `handler.go` 的收窄实现已在 main（r50），
重复实现会引入第二份分段判定——那正是本设计 §2 要避免的漂移源。

本批只补**测试**，把「修复在真实路由链路里生效」这件事变成可回归的契约。
