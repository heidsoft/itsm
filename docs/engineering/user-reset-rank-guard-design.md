# ResetPassword 越权守卫设计（CloudMesh Product Hardening V3.0 第 10 轮）

## 1. 结论摘要

`PUT /api/v1/users/:id/reset-password` 是用户管理写路径中唯一遗漏角色层级（rank）守卫的接口。同 handler 的 `DeleteUser` 与 `ChangeUserStatus` 在 V3.0 前已补 `ensureTargetRankNotAboveCaller`，但密码重置未同步。结果是租户内 **admin → sysadmin/super_admin 的确定性提权**：普通租户管理员可重置同租户高权限账号密码，再以该账号登录取得全部权限。本轮只闭合这一条路径，不扩张到同族其他缺口。

## 2. 威胁模型与真实攻击序列

前置条件：攻击者是某租户内 `admin`（`RequirePermission("user","write")` 天然放行），且能通过 `GET /api/v1/users` 枚举同租户高权限账号 ID。

```
1) GET  /api/v1/users?pageSize=1000            # 取得 sysadmin 的 id / username
2) PUT  /api/v1/users/<sysadmin-id>/reset-password
       {"newPassword":"Str0ng!Pass2026"}       # 旧代码：无 rank 守卫 → 200，密码被改
3) POST /api/v1/auth/login
       {"username":"<sysadmin用户名>","password":"Str0ng!Pass2026","tenantCode":"<T>"}
       # common/service.go 按库中角色签发 JWT role=sysadmin → hasPermission 全放行
```

关键点：整条链路都在**同一租户内**，`GetUserByID(id, tenantID)` 的租户谓词照常通过——跨租户防护无法挡住租户内提权。`InvalidateUserTokens` 吊销的是目标账号旧 token，反而帮攻击者清掉受害者的在线会话。

## 3. 根因

`handlers/user/handler.go` 已有单一真源守卫：

```go
func (h *UserHandler) ensureTargetRankNotAboveCaller(c *gin.Context, targetID, tenantID int) bool {
    target, err := h.userService.GetUserByID(c.Request.Context(), targetID, tenantID)
    if err != nil { return false }            // 目标不存在 → 放行，交给后续统一报 404
    callerRole := c.GetString("role")
    if domainrole.Rank(string(target.Role)) > domainrole.Rank(callerRole) {
        common.Forbidden(c, "无权限操作高于自身角色的用户")
        return true
    }
    return false
}
```

守卫只被 `DeleteUser`（348 行）和 `ChangeUserStatus`（401 行）调用。`ResetPassword`（原 431 行）在租户校验后直接调 `userService.ResetPassword`，没有任何层级判断——属于**守卫覆盖遗漏**，而非守卫本身逻辑错误。Rank 表沿用 `domain/role.Rank`（single source）：super_admin=100 / sysadmin=90 / security_admin,audit_admin=80 / admin=70 / …。

## 4. 修复

在 `ResetPassword` 的 `tenant_id` 上下文校验之后、调用 service 之前插入同源守卫调用：

```go
if h.ensureTargetRankNotAboveCaller(c, id, tenantID) {
    return
}
```

- **零 schema / 零迁移 / 零权限码 / 零路由 / 零新生产文件 / 零新依赖**：只改已有 `handler.go`，L.1 棘轮（124）、L.3 依赖（0）、L.5 清单（9）均不变。
- **错误契约不变**：目标不存在时守卫按既有语义放行，由 service 统一返回 404；新增 `TestResetPassword_UnknownTargetFallsThrough` 锁定该语义，防止把守卫改成「查不到即拒绝」而改变错误码。
- **不放行高于自身的账号**：`Rank(target) > Rank(caller)` 为严格大于，同级/低级正常放行，`TestResetPassword_AllowsLowerRankTarget` 防止修复退化为「一律 403」的假安全。

## 5. 回归测试与反向验证

`handlers/user/handler_rank_guard_test.go`：

| 用例 | 断言 |
|:--|:--|
| `TestResetPassword_RejectsHigherRankTarget` | admin 重置 super_admin/sysadmin/security_admin/audit_admin 均 403，且**不触达 service** |
| `TestResetPassword_AllowsLowerRankTarget` | admin 重置 agent 为 200，密码原样传给 service |
| `TestResetPassword_UnknownTargetFallsThrough` | 目标查询失败时放行并落入 service，守卫不伪造响应 |

既有 `handler_test.go` 的两个 ResetPassword 用例补 `GetUserByID` mock 期望（返回低级目标），使其继续专注原有断言（弱密码错误映射、成功路径）——这是本轮引入的真实红，已按证据修复而非忽略。

**反向验证**：把守卫调用中和后，`TestResetPassword_RejectsHigherRankTarget` 精确红在 `expected 403, actual 200` 且 `resetPasswordCall=true`（证明攻击序列在无守卫时确实成立）；用 `cmp` 校验恢复后的 `handler.go` 与备份逐字一致。

## 6. 权限安全分析

- 修复后，管理员能重置的账号层级被限制在不高于自身范围内；`admin` 无法再取得 `sysadmin` 的 JWT。
- 守卫从认证上下文 `c.GetString("role")` 取调用者角色，不接受请求体覆盖；目标租户来自 `c.GetInt("tenant_id")`，不接受请求参数覆盖——与同 handler 的其他 rank 守卫口径一致。
- 未自动创建用户、未自动授予任何角色、未自动通过任何审批。

## 7. 兼容性与回滚

- 兼容性：仅新增一种此前不该放行的 403；合法的低级/同级密码重置不受影响。前端无需改动（错误码 403 与 Delete/Status 既有守卫一致）。
- 回滚：单次提交，删除守卫调用块即可完全回退；无数据迁移、无配置变更、无缓存结构变化。

## 8. 第 11 轮追加：BatchUpdateUsers 批量秩守卫

同一 PR 追加闭合第 10 轮登记的第 1 项遗留。`POST /api/v1/users/batch` 此前把 `userIds` 直接透传 service，service 只校验租户归属与「停用不含自己」，没有任何角色层级判断——admin 可用一次请求停用或改部门同租户的 sysadmin/super_admin，绕过单用户路径的秩守卫（批量停用还连带吊销目标 token，监督账号集体失效）。

修复：新增 `ensureBatchTargetsRankNotAboveCaller`，复用同一个 `ensureTargetRankNotAboveCaller` 逐个目标检查（Rank 单一真源不另立口径），任一目标层级高于调用者即整批 403、service 零写入（fail-closed）。目标不存在时单用户守卫放行、交由 service 报既有文案「部分用户不存在或不属于当前租户」，错误契约不变。零 schema/权限码/路由/新接口/新生产文件。

回归 3 例：三种 action（deactivate/activate/department）含 sysadmin 目标整批拒绝且不触达 service、全低级/同级目标放行、目标不存在交给 service。两路反向验证：① 完全中和批量守卫 → 3 用例红在 403→200；② 只检查首个目标（模拟「部分检查」假修复，高 rank 目标放在第二位）→ 同样红在断言，证明守卫覆盖整批而非仅首项；两路 `cmp` 逐字恢复。

## 9. 遗留（登记，不在本轮范围）

1. **最后管理员保护缺失**：`is_bootstrap_admin` 字段在用户管理面无消费方，租户可被删/停到无管理员。
2. **mspRole 自授提权**：MSP 租户内 admin 可在 `UpdateUser` 请求体写 `mspRole:"provider_admin"`，登录时映射为 `msp_manager` 取得跨租户客户数据面；需 MSP 身份边界校验。
3. **自定义角色 rank 绕过**：`CanGrantRoles` 按 `code` 查 rank，词表外自定义 code 落 default=0，可由有 `role:write` 的管理员建全权限角色再自授；需按权限码集合而非 code 比较。
4. 两轮均零前端改动、未做浏览器验证、未部署、未合并 PR。
