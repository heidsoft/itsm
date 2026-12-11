# AI 控制面「最近拒绝」读面行级收口设计（V4.0 r50）

## 1. 问题与证据

`GET /api/v1/agent/control-plane` 路由闸为 `ai:read`（`end_user` 默认持有）。
其聚合读面的 `recentDenial` 段此前由 `Service.recentDenials(ctx, tenantID)` 产出，
查询只有三个谓词：`tenant_id` / `dry_run=false` / `status=denied`，**没有发起人行级谓词**。

投影字段（`ControlPlaneRecentDenial`）含：工具名、拒绝理由、`roleSnapshot`、
`policyVersion`、发起者 `userId`。拒绝理由由判定面写入，常含内网地址、他人单据
内容等敏感信息。结果：任何持 `ai:read` 的普通用户打开控制面，即可逐条读走全租户
最近 10 条他人被拒调用。

这是 r18（列表）/r27（审计日志）/r36（详情+轮次）/r38（全局搜索）/r39（搜索知识域）/
r40（分析历史）之后，AI 域最后一条未分段的主读面——同属「同一域多个读面，修一条
漏一条」的泄露族。

**复现（修复前红前置，真实 ent + 真实 RBAC + 真实 HTTP handler）**：普通用户
请求 `/control-plane`，`recentDenial[].reason` 含他人 canary
`APPROVER-CANARY-internal-10.0.0.7`；缺 `user_id` 的链路返回 200 且带全量数据。

## 2. 根因

1. 路由闸 `ai:read` 只回答「能否看控制面」，不回答「能看到谁的拒绝记录」——
   能力判定 ≠ 行级范围判定。
2. `invocationReadScope`（r36 引入）已把工具调用列表/详情/轮次按 `ai:approve`
   分段，但控制面是后加的聚合读面，直接调了不带分段的 `GetControlPlaneOverview`，
   没有接进这条共享判定——写出「第四份口径」的反面：这里干脆一份都没有。
3. handler 不读 `user_id`，零值会走 `ownerUserID=0`（不收窄）分支。

## 3. 修复（最小、单一真源）

- **判定复用**：handler 调 `h.invocationReadScope(c, tenantID, userID)`，与列表/
  详情/轮次完全同一个函数：持 `ai:approve`（主角色或附加角色）→ 0（全量）；
  不持 → userID（本人）；RBAC 真源不可读 → fail-closed 收窄；不新写判定。
- **fail-closed 入口**：handler 缺 `user_id`（<=0）直接 401，不让零值走向不收窄。
- **SQL 层收窄**：`recentDenials(ctx, tenantID, ownerUserID)` 在 `ownerUserID>0`
  时追加 `toolinvocation.UserIDEQ(ownerUserID)` 谓词；`Where` 在 `Limit(10)` 之前，
  他人记录既不占最近 10 条配额，也不越过 DB 边界进进程。
- **契约兼容**：保留 `GetControlPlaneOverview(ctx, tenantID, role)`（内部传 0，
  供受信任调用方与既有 9 例测试）；新增 `GetControlPlaneOverviewScoped(...,ownerUserID)`
  供 HTTP 读面。API 响应结构、字段集合、swagger 三件套、authz 生成物均零变化。

零 schema / 迁移 / 权限码 / 路由 / 前端改动。

## 4. 验收证据

测试走真实 ent + 真实 RBAC 真源（`AuthorizeResource` 读 `role_permissions`，
不 mock 判定）+ 真实 HTTP handler：

| 用例 | 断言 | 修复前 |
|---|---|---|
| 普通用户只见本人 | 响应不含他人 canary、含本人 canary | 红（含他人） |
| 审批人见全量 | 含自己与他人 canary | 绿（不误伤） |
| 附加角色审批人 | 含他人 canary | 绿 |
| 跨租户隔离 | 不含他人租户 canary | 绿 |
| 缺 user_id | 401 | 红（200） |

- TDD 红前置：2 条核心断言修复前精确红。
- 两路反向验证：① 中和 SQL `UserIDEQ` 谓词 → 普通用户用例精确红；
  ② 中和 handler 401 校验 → 缺 user_id 用例精确红（200）。均 `cmp` 逐字恢复。
- 全量 `go test -count=1 -p 2 ./...`：139 包 ok，0 FAIL。
- 全仓 `gofumpt v0.7.0 -l .` 干净；`go vet ./handlers/ai/...` 0；
  `layering` 绿；`docs-gate` 8/8；`gate-at-head` 判定行一致；
  swagger / authz-gen 零漂移。
- rebase 到 `origin/main=c4dac18f0`（#243）后目标测试复绿、零冲突标记。

## 5. 边界与后续

- 「可见」与「可审批」仍是两个层次：本修复只收窄读面范围，不新增权限码、
  不改审批链；持 `ai:approve` 的审批/审计视角完整保留。
- 其余聚合段（工具可见性/队列计数/策略计数）不含逐条个人数据，不在本轮范围。
- 同族待查：控制面之外若有新的 AI 聚合读面接入，必须走 `invocationReadScope`
  或等价共享判定，禁止直接查 `tool_invocations` 全量。
