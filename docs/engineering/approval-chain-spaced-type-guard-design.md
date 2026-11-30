# 审批链写守卫：`group:` type 判定口径修复设计（V3.0 第 9 轮）

> 状态：已实现 / 已测试 / 已提交（PR #153 分支追加 commit）；未合并、未部署。
> 基线：`origin/main@1c4c3b26f` + PR #153 `6f545cb4d`。本轮零 schema、零迁移、零权限码、零路由、零新生产文件、零新依赖。

## 1. 背景与问题来源

第 8 轮四方 token 口径审计（只读轮）用**直接调用生产函数 `resolveChainApprovers`** 的真实行为探针发现：

| role 写法 | 运行时解析 | 旧写守卫（PR #153） | 结论 |
|:---|:---|:---|:---|
| `group:approvers-l1` | 1 人 | 校验（组有成员→放行） | 一致 |
| `group: a,b` | 多人 | 校验（CSV trim） | 一致 |
| **` group:approvers-l1`** | **0 人**（type=` group` 走 default 当角色名） | **校验后放行**（TrimSpace 命中 group:） | **假就绪** |
| **`group :approvers-l1`** | **0 人**（type=`group ` 走 default） | **校验后放行**（TrimSpace 命中 group:） | **假就绪** |

根因：写守卫 `validateApprovalChainReadiness` 用 `strings.TrimSpace(step.Role)` 后 `HasPrefix("group:")` 判定是否组引用；而运行时用 `strings.Index(role, ":")` 按**首个冒号**拆 type/value，只认 `type=="group"`，**不 trim type**。于是 type 带空格的畸形写法在守卫侧被当组、在运行时侧被当角色名。后果：一条运行时必然解析出 0 审批人的 active 审批链，通过写守卫被保存生效，管理员在保存时得不到任何诊断，任务创建后落入 fallback（默认 block，静默死锁）。

## 2. 为什么不能简单「去掉 TrimSpace」

第 8 轮报告 §8 建议方案 A「去 TrimSpace、改 Index 拆 type/value、只认 type==group」。本轮实施前复核发现**方案 A 是无效修复**，并用反向验证实证：

- 守卫逻辑是 `if 非组引用 { continue }`——畸形写法改成纯 `Index` 后会被判为「非组步骤」直接 `continue`，连「组是否存在/有无成员」都不再校验；
- 旧实现至少还能在「组无成员」时拦截（尽管是对 trim 后名字的误判校验），方案 A 后这类链也一并放行；
- 关键：即使守卫不再误判，链仍可生效且运行时 0 审批人，**管理员依然无诊断**，缺口未闭合。

因此本轮方案在对齐 type 判定的同时，**对 type 因空格不匹配的写法主动拦截并给可操作诊断**，而不是放行或跳过。

## 3. 采用的方案

`validateApprovalChainReadiness` 的 step 循环改为：

1. `idx := strings.Index(role, ":")`；`idx <= 0` 视为无 type 前缀，跳过（与运行时 default 分支一致，非组引用）；
2. `assigneeType, assigneeValue := role[:idx], role[idx+1:]`；
3. `assigneeType == "group"` → 对 `assigneeValue` 走原 `splitApprovalCSVTokens` + `approversForGroupName` 校验（CSV trim、丢空、租户隔离、失败关闭全部沿用）；
4. `assigneeType != "group"` 但 `strings.TrimSpace(assigneeType) == "group"` → **409 拦截**，诊断「第 N 级审批人写法 [xxx] 的组标识含多余空格，运行时无法识别为组引用，请改为 group:<组名>」；
5. 其他 type（`role`/`dept_manager`/`team_leader`/纯角色名等）→ 保持既有跳过语义，不误伤既有按角色配置的审批链。

**关键取舍**：value 侧的空格继续由 `splitApprovalCSVTokens` trim（与运行时 `splitCSV` 一致）。因此 `group: a,b`、`group:  name  ` 等合法写法不受影响——只拦 type 侧的空格畸形，不拦 value 侧的合法空格。

## 4. 测试与反向验证

新增 3 个测试（`approval_chain_readiness_guard_test.go`）：

| 用例 | 构造 | 断言 |
|:---|:---|:---|
| `SpacedGroupTypeBlocked/前导空格` | role=` group:space-l1`，组**有成员** | 409 + 诊断含「第 1 级/多余空格/运行时无法识别」+ 零写入 |
| `SpacedGroupTypeBlocked/type尾空格` | role=`group :space-l2`，组**有成员** | 同上 |
| `ValueSpacesStillAllowed` | role=`group:  value-space-staffed  ` | 放行，防「一律拒绝空格」的假修复 |

前两个用例刻意让**组有成员**——旧守卫会误判「就绪」放行，新守卫必须拦截，因此用例能真正区分新旧实现，而非空转。

**两路反向验证**（均 `cmp` 校验恢复后逐字一致）：

1. 回退旧 `TrimSpace+HasPrefix` → 两个空格用例红在 `An error is expected but got nil`（旧守卫放行）；
2. 去掉诊断拦截、只留 `Index` 拆 type + 跳过（即第 8 轮方案 A）→ 用例**仍红**在同一断言——证明纯跳过是无效修复，本方案的主动拦截不可省。

既有 10 个守卫用例 + HTTP 层 409 用例全绿。

## 5. 兼容性与安全

- **向后兼容**：`group:name`、`group: a,b`、`group: name ` 等既有合法写法判定不变；非 group type 步骤继续跳过。
- **失败关闭**：判据查询异常仍返回 409，新增的空格诊断也是 409 拦截，无新增放行路径。
- **租户隔离**：沿用 `approversForGroupName` 的 `tenantID` 限定，未改动。
- **无契约变更**：未改运行时 `resolveChainApprovers` 的 default 语义、未加 DTO 格式白名单、未改 fallback、未改 schema/权限码/路由。畸形 role 的最终入口拦截（DTO 白名单）仍属需产品签字的契约决策，留作后续轮次。
- **回滚**：单 commit 只改 1 个生产文件的守卫函数 + 1 个测试文件，直接 revert 即回旧口径；无数据迁移、无缓存失效。

## 6. 遗留

1. DTO 层 `ApprovalChainStepDTO.Role` 仍无格式校验，其他未知 type（如 `Group:x`、`groupx:x`） runtime 解析 0 人但守卫跳过——需产品决策是否加 type 白名单（契约变更）。
2. 运行时 `resolveChainApprovers` 对 0 审批人的 fallback 默认 block 是有意设计，是否统一告警需架构签字。
3. 本轮为后端写守卫修复，前端审批链配置页未加 role 格式提示；浏览器验证未做（无 UI 面改动）。
