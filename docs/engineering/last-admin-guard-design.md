# 租户最后管理员保护（V3.0 第 25 轮）

## 1. 问题与定级

定级：第一优先级（权限空洞 / 数据损坏）。V3.0 第 6 节明确要求「最后一个管理员保护」。

`internal/services/user_service.go` 的四条用户写路径只有两类守卫：

- 目标角色等级不得高于调用者（`ensureTargetRankNotAboveCaller`，同级放行）；
- 不能停用 / 批量停用当前登录用户。

**没有任何租户级管理员计数**。因此：

1. 两名 admin 的租户，admin A 删除 admin B（同级 rank 放行），再删除自己（无 self-delete 守卫）→ 零管理员；
2. 一次 `POST /users/batch` 的 `deactivate` 可同时停用全部管理员；
3. `PUT /users/:id` 把最后一名管理员降级为 `end_user` 同样无人拦截。

后果是不可逆的：软删用户不可复活、被停用用户的 token 被吊销、租户内再无任何人有 `user:write` 能恢复管理面。
全仓对 `EnsureLastAdmin|CanRemove|lastAdmin|last_admin|LastAdmin|最后一个管理员` 的搜索零命中；唯一相关内容是
`docs/engineering/user-reset-rank-guard-design.md:90` 登记的遗留，以及 `ent/schema/user.go:87` 的
`is_bootstrap_admin`（用户管理面零消费、seeder 建 admin 时也不设置）。

## 2. 契约决策（本轮钉死）

| 决策 | 结论 | 依据 |
|:---|:---|:---|
| 谁算管理员 | `super_admin` / `sysadmin` / `admin` | `internal/authz.BuiltinRolePermissionCodes`：sysadmin=allPermissionCodes、admin 显式持 `user:write`/`user:delete`/`role:write`；super_admin 走全局旁路。**不用** `IsAdminLike`——那是数据视野口径，含 `manager`、`audit_admin`（对用户仅 `user:read`） |
| 主角色 vs M2M | 只看 `users.role` 主角色 | Tier2 实践角色与 MSP 角色均无 `user:write`；`msp_admin` 持 MSP 面权限，不构成本租户用户管理资格 |
| 自定义角色 | 不计入 | 若自定义角色带 `user:write` 被当成唯一管理员，本守卫会保守地拒绝移除——宁可多拦，不可放开。口径可由 `domain/role.IsUserAdministrator` 单点调整 |
| 状态 | 只计 `active=true` 且 `deleted_at IS NULL` | 已停用/已软删账号无法登录，不能承担恢复职责 |
| 跨租户 | 严格按 `tenant_id` 计数 | 与既有 rank/租户谓词同源；MSP provider 身份不串入客户租户 |
| `is_bootstrap_admin` | 不作为计数口径也不作为豁免 | 该字段在用户管理面零消费且 seeder 未设置，不能当权威 |
| 错误契约 | HTTP 403（业务码 2003）+ 可行动文案 | 区别于输入错误 400、冲突 409；文案提示「先新增或提升其他用户」 |
| 并发口径 | 接受与既有 rank 守卫同级的 TOCTOU 残余 | 本轮不引入 PG 行锁；设计上先查后写，同一管理员被两个请求并发操作是已知残余，记录在案 |
| 逃生口 | 先增设/提升管理员；bootstrap token 仍可恢复首装租户 | 不自动创建用户、不自动授予角色、不自动通过审批 |

## 3. 实现

- `domain/role/role.go`：新增 `IsUserAdministrator(code)` 作为**单一事实源**；`ent` 谓词侧 `lastAdministratorRoles` 只做类型转换，不复制角色列表。
- `internal/services/user_service.go`：
  - `ensureTenantRetainsAdministrator(ctx, tenantID, affectedIDs...)`：排除本次受影响用户后计数存活管理员；查询失败返回普通错误（调用方拒绝写入，不把「未知」当「安全」）。
  - `guardRemoveAdministrator(ctx, target, tenantID, ...)`：目标当前是管理员且本次移除其资格时才触发。
  - 四个写入口：`DeleteUser`（软删前）、`ChangeUserStatus`（仅 `active=false`）、`UpdateUser`（**角色写入与 token 吊销之前**，管理员之间转换不拦）、`BatchUpdateUsers`（批次含任一存活管理员时按整批排除计数）。
- `dto/user_dto.go`：哨兵 `ErrTenantLastAdministrator`。
- `handlers/user/handler.go`：`mapLastAdminError` 在通用 `FailWithErr` 之前映射 403 + 领域文案——否则文案被折叠成「操作失败」，管理员无从下手。

零 schema / 迁移 / 权限码 / 路由 / 新生产文件；L.1 不升、L.3 仍 0。

## 4. 验证

测试：`handlers/user/user_last_admin_service_test.go`（6 例，真实 ent SQLite + 软删拦截器）、
`domain/role/user_administrator_test.go`（口径封闭集）、`handlers/user/handler_last_admin_test.go`（4 条 HTTP 路径）。
service 层回归刻意放在 `handlers/user/` 而非 `internal/services/`：后者顶层 `.go` 是 C.6.4 棘轮，
新增测试文件会把 origin/main 既有的 374>373 漏账再推高一层；移出后门禁红与纯 HEAD 判定行一致。

**先红后绿**：5 条 service 用例在未修改代码上全部红，日志显示删除/停用/降级/批量写入确实发生（非假红）。

| 反向验证 | 预期红 | 实测 |
|:---|:---|:---|
| 中和 `ensureTenantRetainsAdministrator`（`if false && count==0`） | 6 条 service 用例全红 | ✅ 全红在「An error is expected but got nil」 |
| 只删除批量路径守卫 | 只有批量用例红 | ✅ 仅 `TestLastAdmin_BatchDeactivate` 红，证明逐路径守卫不可省 |
| 中和 handler 的 `mapLastAdminError` | 4 条 HTTP 用例红在 403 与文案 | ✅ 4 条全红，403→500 |

三路均先 `cp` 备份、替换、实测、`cp` 恢复、`cmp` 逐字一致。

## 5. 兼容性 / 安全 / 回滚

- 非管理员、启用操作、管理员之间转换、有另一名存活管理员时的删除/停用/降级：行为逐字不变。
- 跨租户计数隔离；已停用/已软删管理员不凑数。
- 不自动创建用户、不自动授予管理员、不自动通过审批；拒绝时零写入、零 token 吊销。
- 回滚：回退四个生产文件即恢复旧行为（会重新引入锁死风险）；无需数据迁移、无需清理存量数据。

## 6. 遗留

- 并发 TOCTOU：两个请求同时移除最后两名管理员仍可能同时通过计数（与 rank 守卫同级残余）；彻底闭合需 PG 行锁或租户级串行化，另轮评估。
- `handlers/common/repository_impl.go:198-213` 的遗留 `UpdateUser` 仓储直接写 `SetRole`/`SetActive`，当前全仓无生产调用点（潜伏向量），本轮未改。
- 自定义角色带 `user:write` 的场景按保守拒绝处理，未建立动态权限码→管理员口径的映射。
- 本轮零前端改动、未做浏览器取证、未部署。
