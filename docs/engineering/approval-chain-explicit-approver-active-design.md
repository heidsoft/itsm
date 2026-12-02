# 审批链显式审批人 active 校验设计（V3.0 第 24 轮）

## 1. 问题（第一优先级：审批死锁 / 假就绪）

审批链求值引擎 `internal/services/approval_chain_evaluation.go` 把 step 解析为候选审批人时，有两条「显式指定用户」路径：

- `resolveChainApprovers` 的 `step.ApproverID > 0` 分支（主审批人）
- `resolveFallbackApprovers` 的 `fallbackApproverID > 0` 分支（escalate 兜底审批人）

两条分支的查询谓词都只有 `user.ID(...)` + `user.TenantIDEQ(...)`，**未过滤 `active`**。而同文件的角色分支 `usersByRole`、组分支 `bpmn.ActiveGroupMembers`、变更域 `bpmn_task_service.validateTargetUser` 都已用 `user.Active(true)` / `IsActive(true)` 过滤停用用户。

后果：管理员把同租户用户 U 停用（`DeleteUser` / `ChangeUserStatus(false)` 只写 `active=false`）后，配置 `approverId=U.ID`（或 `fallbackApproverId=U.ID`）的审批链：

1. 求值引擎照常把 U 放进候选名单 → 层级状态 `pending`（有审批人），不触发 fallback；
2. `parallel`/`all` 会签阈值按 `len(allApprovers)` 计算，停用用户抬高阈值，永远凑不齐票；
3. BPMN 把待办指派给无法登录的 U → 该申请永久无人可批，且无报错、无诊断。

这不是审批绕过（投票时 `ApplyApproval` 会带 `Active` 过滤拒绝），而是**假就绪 + 会签阈值污染 + 审批死锁**，与 r16「禁用成员不得作为审批人」同族——r16 修了组成员路径，本轮补齐显式 ID 路径，口径收敛到「停用用户不得作为审批人」这一既有产品决策。

## 2. 修复

两处查询补 `user.Active(true)`，与主审批人/角色/组/BPMN 目标用户口径一致：

```go
// resolveChainApprovers 显式 ID 分支
Where(user.ID(step.ApproverID), user.TenantIDEQ(evalCtx.TenantID), user.Active(true))

// resolveFallbackApprovers 显式 ID 分支
Where(user.ID(fallbackApproverID), user.TenantIDEQ(evalCtx.TenantID), user.Active(true))
```

停用用户查不到 → 引擎既有逻辑「解析失败视为无审批人 → 触发 fallback」接管：

- 主审批人停用：必需层无人 → 按 `fallbackAction`（默认 block）失败关闭，`res.Blocked=true`；
- 兜底审批人停用：escalate 拿不到有效兜底 → `blocked`，失败关闭。

错误文案同步为「审批人 %d 不可用（不属于租户 %d 或已停用）」，原「不属于租户」文案在测试与生产代码均无断言依赖（全仓 grep 确认）。

零 schema / 零迁移 / 零权限码 / 零路由 / 零新生产文件 / 零新依赖，L.1 棘轮仍 124、L.3 依赖仍 0、L.5 仍 9。不自动创建用户、不自动授权、不自动通过审批。

## 3. 兼容性与契约判定

- **非契约决策**：对齐 r16 已确立的「停用用户不得作为审批人」口径，不是新规则；只改查询谓词，不改引擎签名、不改 HTTP 形状、不改 fallback 策略语义。
- `active=true` 的显式审批人行为逐字不变（保护用例 12/14 钉死）；跨租户用户仍被拒（既有用例 8 保持绿）；非必需层无人仍自动通过（既有用例 9 保持绿）。
- 存量审批链配置无需迁移：唯一行为变化是「引用的用户被停用后，不再被当作有效审批人」，这正是期望的 fail-closed 修正。

## 4. 验证

4 例回归追加到已有 `approval_chain_evaluation_test.go`（不新建文件，避免 C.6.4 计数红）：

| 用例 | 断言 | 旧代码 |
|:---|:---|:---|
| 11 显式 ID 停用 → block | 不进候选、status=blocked、Blocked=true | **红**（pending） |
| 12 显式 ID active → 保留 | 进候选、status=pending、不 Blocked | 绿 |
| 13 兜底 ID 停用 → block | 不进候选、status=blocked、Blocked=true | **红**（pending） |
| 14 兜底 ID active → 保留 | 进候选、status=pending、不 Blocked | 绿 |

- **先红后绿**：旧代码上 11/13 精确红在「停用用户进入候选名单」「expected blocked actual pending」，12/14 绿——证明用例区分两条路径。
- **两路反向验证**（严格备份→assert 替换→跑红→`cmp` 逐字恢复）：中和显式 ID 过滤 → 仅用例 11 红；中和兜底 ID 过滤 → 仅用例 13 红；两处修复各自必要、非假绿。
- 全量 `go test -p 2 ./...`、vet、CI 版 gofumpt v0.7.0、layering、Gate C.8 见交付报告。

## 5. 遗留

- 变更域 `ValidateApproverBelongsToTenant`（`handlers/change/repository_impl.go:766`）同样只校验租户、不过滤 active，属另一入口的同类缺口（域内独立切片，另轮处理）。
- 「plan 有层级但全 satisfied」相邻语义漂移（satisfied 层被 SR 消费成 pending）方向是 fail-closed 且涉三级状态机契约，需产品签字。
- 写路径（`CreateApprovalChain`/`UpdateApprovalChain`）对 `ApproverID` 无存在性/active 校验，属 DTO 白名单契约决策。
