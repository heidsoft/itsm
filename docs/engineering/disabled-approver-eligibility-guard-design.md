# 禁用审批组成员资格守卫设计（CloudMesh Product Hardening V3.0 · 第 16 轮）

## 1. 本轮范围与验收标准

本轮只做一件可独立验收的事：**禁用用户（`users.active=false`）不再被解析为审批人**；运行时与发布/激活守卫共用同一判据，组存在但成员全禁用时发布被阻断并给出可定位诊断。

验收标准：

1. 组内混合活跃与禁用成员 → 运行时只解析活跃成员，发布放行。
2. 组存在但成员全禁用 → 运行时展开为空，发布/重新激活返回 409，文案含节点 ID、组名与「成员均被禁用」，拒绝时零写入。
3. 全禁用组即使存在同名 `role.code` 的活跃用户，也不回退角色（与运行时 `found[name]=true` 分支一致）。
4. 跨租户隔离：只按当前租户的组成员判定，不借用他租户同名组/角色。
5. 反向验证：中和运行时过滤、中和发布守卫，各自必须让对应用例变红，且红点层级不同。
6. 零 schema / 零迁移 / 零权限码 / 零路由 / 零新生产文件。

刻意不做（避免假装修好）：

- 不删除组成员关系、不自动启用用户、不自动创建用户、不自动授予管理员角色、不自动通过审批。
- 不被动扫描存量已发布流程，也不重分配已经生成的历史待办任务（属存量治理，另轮）。
- 不改变角色回退路径的既有活跃用户口径（已是 `user.ActiveEQ(true)`）。
- 不修改审批链 `chain[].role="group:<name>"` 在 PR #153 中的写守卫实现；该守卫复用 `approversForGroupName`，本轮修复进 main 后自动继承，无需跨分支改动。

## 2. 根因

`users.active` 是用户禁用语义（`ent/schema/user.go` 的 `field.Bool("active")`），角色回退路径 `resolveRoleUsers` 已经用 `user.ActiveEQ(true)` 过滤；但组直接成员分支此前无条件 `appendUser(m.ID, ...)`（`service/bpmn/bpmn_group_resolver.go`），把禁用用户写进 `process_task.candidate_users` 与审批链展开结果。

更严重的是发布期守卫：`approversForGroupName` 原以 `len(g.Edges.Members) > 0` 判就绪，禁用的成员被算作「有审批人」→ 流程照常发布、任务照常创建，禁用用户永远无法登录审批，且系统无任何报错。这是典型的「表面全绿、流程走不完」假就绪，与第 2 轮登记的「组存在但成员全禁用仍解析出用户」遗留完全对应。

## 3. 单一判据与改动面

新增 `service/bpmn.ActiveGroupMembers(g *ent.Group) []*ent.User`：从 `WithMembers()` 预加载的边中筛出 `m.Active==true` 的成员。两处消费同一函数：

| 位置 | 改动 | 作用 |
|:--|:--|:--|
| `service/bpmn/bpmn_group_resolver.go` `ExpandGroupsToUsers` | 成员分支改遍历 `ActiveGroupMembers(g)` | 运行时不再把禁用用户分发为审批人；组存在仍跳过角色回退 |
| `internal/services/bpmn_process_definition_service.go` `approversForGroupName` | 就绪判定改 `len(bpmn.ActiveGroupMembers(g)) > 0`；全禁用另给原因「组存在但成员均被禁用」 | 发布/激活期阻断假就绪，诊断可定位到"该启用成员" |

`internal/services` 对 `service/bpmn` 是既有依赖方向（同包多处已 import），无导入环；生产代码落在两个**已有**文件，L.1 棘轮（顶层生产文件数 124）不升；新增仅 `*_test.go`，C.6.4 文件数基线不受影响。

错误语义沿用 `common.ErrCodeConflict` + HTTP 409，`common.RespondError` 原样透传诊断，无需改前端文案。

## 4. 兼容性与回滚

- 零 schema / 零迁移 / 零新权限码 / 零新路由 / 无生成物变化；回滚 = 回退该提交，静态数据不受影响。
- 组成员关系保留，管理员启用用户后该成员自动恢复审批资格，无需重新加组。
- 内置模板走角色回退分支，口径不变；混合组中有活跃成员即放行。
- 已在运行的历史待办不被动改写；如需治理存量，另做只读诊断看板与人工处置。

## 5. 证据与反证

- 新增 4 例 SQLite 真实 ent 用例（运行时 1 例、发布守卫 3 例），全部调用生产函数，禁止手抄判定副本。
- 反向验证一：把运行时遍历改回 `g.Edges.Members` → 运行时用例红（混合组返回禁用成员、全禁用组仍解析出人），发布守卫用例仍绿。
- 反向验证二：把守卫判定改回 `len(g.Edges.Members) > 0` → 仅两条阻断用例红在「期望 409 得 nil」，运行时用例仍绿。
- 每路恢复均 `cmp` 与备份逐字一致。
- 全量后端 `go test ./...`、`go vet`、`internal/layering`、Gate C.8、docs-gate、gofumpt 均需通过。
