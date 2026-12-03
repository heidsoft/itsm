# 审批链畸形 type 假就绪守卫设计（V3.0 第 20 轮）

## 1. 背景

V3.0 第 19 轮合并态四方审计（基线 `origin/main@635eb9394`，PR #153–160 全 MERGED）确认：` group:x` / `group :x` 的空格型假就绪已由 PR #153 在写守卫 `validateApprovalChainReadiness` 中 409 拦截并钉死回归。但同一函数仍残留两类同族缺口，均满足「运行时 0 审批人、写守卫放行」：

| 写法 | 运行时（`resolveChainApprovers`） | 写守卫（旧） | 后果 |
|:--|:--|:--|:--|
| `group:` / `group:   ` / `group:,` | `splitCSV` 丢空项 → 0 人 | `for range` 对空切片直接跳过 → 放行 | 必填层静默死锁 / 非必填层直接 satisfied |
| `Group:X` / `GROUP:X` / `gRoUp:X` | `switch assigneeType` 精确匹配失败 → default 当角色名 → 0 人 | `TrimSpace(type)=="group"` 仍不等 → 跳过 → 放行 | 同上 |

危害：审批链不随流程定义发布，`CreateApprovalChain` 默认即 `active`，`UpdateApprovalChain` 可 `SetStatus` 激活。链生效后运行时 `FindActiveChainByEntityType` 选中它，展开出 0 审批人；必填层走 `blocked`（变更/BPMN 消费 fail-closed），非必填层直接 `satisfied`。保存时无任何报错，管理员以为已配好审批人。

## 2. 不变式

> 写守卫放行的每一条 `group:` 步骤，运行时必须至少解析出一个审批人；任何「恒 0 人」的畸形写法必须在写入时被 409 拒绝。

## 3. 设计

改动集中在 `itsm-backend/internal/services/approval_chain_service.go` 的 `validateApprovalChainReadiness` 一个函数，复用既有 409 出口与诊断拼装，零 schema / 零迁移 / 零权限码 / 零路由 / 零新生产文件。

### 3.1 大小写变形

将 `strings.TrimSpace(assigneeType) == "group"` 拆成两支：

- `trimmedType == "group"` → **保留原文案**「含多余空格，运行时无法识别为组引用」（不破坏 V3.0 第 9 轮已钉死的诊断断言）；
- `strings.EqualFold(trimmedType, "group")` → 新增诊断「大小写不符，运行时无法识别为组引用，请改为 group:<组名>」。

只覆盖 type 侧；`role:` 等合法小写非 group type 仍跳过（`TestApprovalChainReadiness_LowercaseRoleTypeStillAllowed` 钉死反向保护）。

### 3.2 空 value

显式取出 `names := splitApprovalCSVTokens(assigneeValue)`，在 `len(names)==0` 时追加诊断「group: 后未指定有效组名，运行时无法解析出审批人」并 `continue`。`group:   `、`group:,  ,` 等全是空 token 的写法一并覆盖。

### 3.3 明确不做

- **不在运行时 `resolveChainApprovers` 给 type 加 `TrimSpace` / `EqualFold`**：那会让存量畸形链突然解析到组，改变运行时契约，并连带要求放宽变更守卫（改名/删除引用扫描）以免误报。
- **不放宽 `approvalChainRoleReferencesGroup` 的识别面**：运行时根本不引用这些畸形写法，放宽会造出假 409。
- **不处理 `role:` / 纯角色名零校验**：那是 r9 已登记的 P2 契约遗留（运行时只认主角色、守卫侧角色回退认 M2M ∪ 主角色），需产品签字，不混入本轮。
- **不校验显式 `ApproverID` 的 active 状态**：同属 P2，另轮。

## 4. 验收证据

在既有 `approval_chain_readiness_guard_test.go` 追加（不新增文件，C.6.4 计数不变）：

1. `TestApprovalChainReadiness_EmptyGroupValueBlocked`：`group:` / `group:   ` / `group:,  ,` 三子用例，目标组**有成员**（区分「空 value 恒 0 人」与「组真的空」），断言 409 + 诊断含「未指定有效组名」+ 零写入。
2. `TestApprovalChainReadiness_CaseVariantGroupTypeBlocked`：`Group:` / `GROUP:` / `gRoUp:` 三子用例，目标组**有成员**，断言 409 + 诊断含「大小写不符」+ 零写入。
3. `TestApprovalChainReadiness_LowercaseRoleTypeStillAllowed`：`role:tech_lead` 仍放行，防「一律拒绝带冒号的非 group type」假修复。

新用例**先在旧代码上跑红**（6 个红、反向保护绿），再改生产代码；两路反向验证分别中和大小写检查与空 value 检查，各自精确红在对应用例，`cmp` 逐字恢复。

## 5. 兼容性与回滚

- 合法写法 `group:X`、`group: a,b`、`group: X , Y`、空格型畸形（原有 409）、`role:`、纯角色名行为逐字不变。
- 被拒绝的创建/激活零写入；存量已生效的畸形链不被动重写（与 PR #153 口径一致）。
- 回滚：`git revert <commit>`；无 schema/迁移/种子数据变更。
