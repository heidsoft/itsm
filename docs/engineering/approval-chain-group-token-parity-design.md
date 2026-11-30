# 审批链组引用 token 解析口径对齐设计（CloudMesh Product Hardening V3.0 第 7 轮）

## 1. 背景与缺口

V3.0 第 1 轮在 `handlers/group/group_reference.go` 建了变更期引用守卫：被流程或审批链引用的组，改名/删除返回 409，避免审批人解析键被破坏后静默变空（第一优先级审批绕过）。其中审批链分支的判定写成：

```go
if st.Role == "group:"+groupName { ... }
```

即要求 `chain[].role` 恰好等于 `group:<组名>`。

第 6 轮交付报告把一处缺口登记为第一优先级遗留：**审批链 `group:` 的精确相等匹配漏报 CSV 多组 / 带空格写法**。本轮只闭合这一项，不动其他主题。

## 2. 根因：守卫与运行时的解析口径不一致

运行时审批人解析 `internal/services/approval_chain_evaluation.go:resolveChainApprovers` 对 `chain[].role` 的处理是：

1. `strings.Index(role, ":")`，`idx>0` 时按首个冒号拆出 `assigneeType` 与 `assigneeValue`；
2. 仅当 `assigneeType=="group"` 时，把 `assigneeValue` **原样**交给 `GroupResolver.ExpandGroupsToUsers`；
3. `ExpandGroupsToUsers`（`service/bpmn/bpmn_group_resolver.go`）调用 `splitCSV`：逗号分隔 + 逐项 `TrimSpace` + 丢空项，得到组名列表，再 `group.NameIn(...)` 精确查组。

因此以下写法在运行时**都真实解析到审批人**：

| `chain[].role` | 运行时拆出的组名 |
|:---|:---|
| `group:approvers-l1` | `[approvers-l1]` |
| `group: approvers-l1` | `[approvers-l1]`（前导空格被 splitCSV trim） |
| `group:approvers-l1,approvers-l2` | `[approvers-l1, approvers-l2]` |
| `group: other, approvers-l1` | `[other, approvers-l1]` |

而旧守卫只认第一种。于是管理员看到一个「没被引用」的组（视图也显示零引用，因为视图复用同一个 `findGroupReferences`），改名或删除后：流程照常发布、审批任务照常创建，运行时 `ExpandGroupsToUsers` 却拆不出该组 → 候选审批人静默变空、永远无人可批，且无任何报错。**这是读写两侧共用一套错误口径导致的静默审批绕过**，比没有守卫更危险——它给出了「安全可改」的假信号。

## 3. 设计方案

### 3.1 不变式

> **守卫的识别面 == 运行时的解析面。** 凡是运行时会解析成审批组引用的写法，守卫必须识别；凡运行时不当作组引用的写法（`role:`、纯角色名、子串），守卫不得误报。

这与第 3 轮「视图所见 = 守卫所拦」叠加后形成完整链路：**运行时解析 == 守卫识别 == 视图呈现**。

### 3.2 落点

仅改 `handlers/group/group_reference.go` 一个已有生产文件：

- 审批链分支由内联的精确相等改为调用新 helper `approvalChainRoleReferencesGroup(role, groupName)`；
- helper 严格复刻运行时三步：首个冒号拆 type/value → 只认 `type=="group"` → 对 value 用 `csvContainsToken`（与同文件 `candidateGroups` 匹配、与 `splitCSV` 同语义：逗号 + TrimSpace + 丢空 + 整 token 相等）。

零 schema、零迁移、零权限码、零路由、零新生产文件、零新依赖（L.1 棘轮不升、L.3 handler→共享层依赖仍为 0）。读侧视图与写侧守卫共用同一个 `findGroupReferences`，自动同时受益，不产生读写漂移。

### 3.3 为什么不用放宽成子串 / 前缀匹配

子串匹配（`strings.Contains(role, groupName)`）会让 `role:approvers-l1`、`group:approvers-l1x`、`Group:approvers-l1` 全部误报，守卫退化成「一律拒绝」，正常改名也被拦。反向验证第二路专门锁死这一点：注入子串匹配后，`TestApprovalChainRoleReferencesGroup` 的 5 个不误报子用例与 `TestGuard_审批链非组写法不误报` 的 2 个集成用例全部变红。

## 4. 验证与反向证据

- 纯函数表驱动 `approval_chain_role_token_test.go`：17 个 role 写法（8 正 / 9 负）+ 空组名 2 例。
- 集成 `group_reference_guard_test.go` 新增两组：
  - `TestGuard_审批链CSV多组与空格写法被识别`：3 种漏报写法下扫描器识别引用，且 `UpdateGroup`/`DeleteGroup` 均返回 409；
  - `TestGuard_审批链非组写法不误报`：3 种非引用写法下扫描为空、改名删除均成功。
- **反向验证一**：把守卫调用点回退成 `st.Role == "group:"+groupName`，3 个漏报写法的集成用例全部红在「引用扫描为空」。
- **反向验证二**：把 helper 放宽成子串匹配，5 个负向纯函数子用例 + 2 个非引用集成用例全部红。
- 两路注入后均用 `cmp` 校验恢复文件与备份逐字一致，排除残留污染。

## 5. 兼容性与回滚

- 向后兼容：既有 `group:<name>`（无空格单组）写法判定不变，第 1/3 轮既有 9+10 个用例全绿。
- 回滚：单个 commit 只改 1 个生产文件 + 2 个测试文件，直接 revert 该 commit 即回到旧口径；无数据迁移、无 schema 变更、无缓存失效问题。
- 不改变运行时解析行为，只让守卫与视图追平运行时——不会出现「守卫放行但运行时解析不到」的新缺口。

## 6. 遗留（本轮不处理）

- 审批链写路径守卫（`validateApprovalChainReadiness`，PR #153 未合并）与本轮同属「审批组 token 解析」家族，落在不同分支；其 CSV 口径已在 `bpmn_process_definition_service.go:splitApprovalCSVTokens` 实现，合并后需确认与本文 helper 的判定一致。
- 运行时「组存在但成员全被禁用仍解析出用户 ID」是既有解析口径，本轮未改。
- 存量审批链的非法写法不会被动扫描；仅在组变更时按新口径拦截。
