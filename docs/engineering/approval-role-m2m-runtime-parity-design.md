# V3.0 第 22 轮：role: 前缀运行时口径对齐（M2M 角色解析）

- 日期：2026-12-01
- 状态：已实现，附真实 ent 回归与两路反向验证
- 分支：`fix/approval-role-m2m-runtime-v3`（基于 `origin/main@635eb9394`）

## 1. 缺口（真实缺陷，探针实测）

运行时 `resolveChainApprovers` 对 `role:<code>` 前缀走 `usersByRole`，谓词只有
`user.RoleEQ(user.Role(code))`（主角色枚举单字段）。而角色的授予有两条路径：

- Tier 1 主角色：`users.role` 枚举单字段（一人一主角色）；
- Tier 2 ITIL 实践角色 / Tier 3 MSP 角色：只通过 `user_roles` M2M 边叠加，
  不进入 `users.role` 枚举（见 `domain/role/role.go` 包注释与 `Practice`/`MSP` 词表）。

于是 `role:change_manager`（Tier 2 实践角色，仅 M2M 可授予）在运行时**恒解析 0 审批人**，
即使租户里有多名在职的 change_manager。

对比同一文件里的 `group:<name>` 路径：`ExpandGroupsToUsers` 的角色回退
`resolveRoleUsers` 认 **M2M ∪ 主角色**（`user.HasRolesWith(...) OR user.RoleEQ(...)`）。
同为「按角色解析」，两条前缀口径不一致。

守卫侧 `validateApprovalChainReadiness` 对 `role:` 前缀完全不校验（非 group 步骤直接跳过），
`approversForGroupName` 的角色回退却认 M2M ∪ 主角色。四方口径对照：

| 路径 | 谓词 | M2M-only 用户 |
|:---|:---|:---|
| 运行时 `role:` → `usersByRole` | `RoleEQ` 仅主角色 | **0 人（缺陷）** |
| 运行时 `group:` 角色回退 → `resolveRoleUsers` | `HasRolesWith ∪ RoleEQ` | 命中 |
| 守卫 `group:` → `approversForGroupName` | `HasRolesWith ∪ RoleEQ` | 命中 |
| 守卫 `role:` | 不校验（跳过） | 未知（假就绪风险） |

后果（与第 20 轮同族，但触发面更宽）：管理员在审批链 UI 角色下拉（角色列表来自
`GET /roles`，含 Tier 2 实践角色如 change_manager）选了实践角色并保存为 `role:<code>`，
链 active 生效后该层运行时恒 0 人：必需层触发 fallback（默认 blocked）或静默降级，
非必需层直接 satisfied。保存时无任何报错。

探针证据（临时测试直接调 `resolveChainApprovers`，验证后已删除）：

- `role:mq_approver` + M2M-only 用户（主角色 technician）→ 运行时 `ids` 为空；
- `group:mq_approver2` 同一构造 → 运行时解析出该用户；
- `approversForGroupName("mq_approver3")` 同构造 → 判「有审批人」。

## 2. 修复方案

**对齐到宽口径（M2M ∪ 主角色），而不是收紧。** 理由：

1. `group:` 前缀的角色回退、`approversForGroupName`、`FindActiveUsersByRole`
   （service_request 域）三处已经是 M2M ∪ 主角色；`role:` 前缀是唯一窄口径，
   对齐它消除了同引擎内的口径分裂，而不是引入新口径。
2. 收紧（把其他三处也改成仅主角色）会破坏 Tier 2/3 角色的既有审批资格，
   属于产品契约变更，需要独立签字，不在本轮范围。
3. 宽口径不产生安全问题：谓词仍带 `tenantID` + `Active(true)`，M2M 边是
   显式授予的审批资格，不是隐式扩大。

实现：`usersByRole` 查询谓词从单一 `RoleEQ` 改为
`user.Or(user.RoleEQ(...), user.HasRolesWith(entrole.TenantIDEQ(tenantID), entrole.CodeEQ(role)))`，
与 `resolveRoleUsers` 的语义一致（那里先 Only 查角色再按 ID 关联；这里直接按
code+tenant 谓词过滤，等价且一次查询）。`resolveChainApprovers` 的 `role:` 分支、
default 分支（纯角色名）都走 `usersByRole`，自动同步受益。

## 3. 边界与不处理

- 守卫侧对 `role:` 前缀仍不校验（保持「非 group 步骤跳过」语义）：本轮把运行时
  修到与守卫同一宽口径后，守卫跳过造成的「假就绪」窗口大幅收窄——M2M-only 角色
  用户现在运行时能解析出。**角色 code 本身不存在**（拼写错误/已退役）时运行时仍
  0 人，这属于 DTO `role` 格式白名单校验（第 8 轮方案 B，契约变更）的范围，需签字。
- 运行时对 type 加 TrimSpace/EqualFold（第 20 轮已登记，不重复处理）。
- `ApproverID` active 校验（P2 契约遗留）。

## 4. 回归设计

先写测试（旧代码上红）再改生产代码：

1. `role:<Tier2 code>` + M2M-only 用户（主角色 technician）→
   `resolveChainApprovers` 解析出该用户（旧代码 0 人 → 红）。
2. 纯角色名（default 分支）+ M2M-only 用户 → 同样解析出（同函数第二个调用点）。
3. 反向保护：主角色命中的既有场景不回归（`manager` 主角色用户仍解析出）。
4. 租户隔离：他租户同 code 角色的 M2M 用户不串。

两路反向验证：

- 中和修复（回退到仅 `RoleEQ`）→ 新用例红在 `ids` 为空；
- 放宽成跨租户（去 `entrole.TenantIDEQ`）→ 租户隔离用例红。

## 5. 验证记录

见 CHANGELOG 与 commit message；全量 `go test -p 2 ./...`、vet、gofumpt、
layering、Gate C.8、docs-gate 结果以 commit 时点为准。
