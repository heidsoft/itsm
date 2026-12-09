# AI 工具审批与执行的一致性（乐观锁基线贯穿审批快照）

## 1. 问题与证据

### 1.1 现象

AI 写工具 `update_ticket` 在参数缺 `version` 时，工具层会**自动读取工单当前版本**
再以此做 CAS（`internal/services/tool_registry.go`，修复前的 `update_ticket` 分支）。
对审批流而言，这条兜底路径等于取消了审批的基线约束：

1. 审批人看到的是「把工单 X 改为状态 S」；
2. 审批与执行之间，工单可能已被他人推进（状态、优先级、处理人都变了）；
3. 执行时工具层用的是「**执行瞬间**的当前版本」，于是 CAS 必然成功——冲突永远不会暴露；
4. 被批准的变更被强加在一个已经变化的资源上。

结果是「审批通过」不等于「批准的内容被原样执行」。审批人在毫不知情的
情况下批准了一个已经过期的意图。

### 1.2 它同时违反了一条既有禁令

`internal/services/ticket_service.go` 的 `UpdateTicket` 明令：

> 乐观锁要求客户端必须传入 version，禁止回退到 current.Version 绕过检查

而工具层的自动兜底，正是这条禁令在 AI/MCP 写路径上的**唯一漏网路径**。
领域层已经拒绝「回退到 current.Version」，工具层却又把它放行——两处口径分叉，
且分叉的方向是「更宽松的一侧赢」。

### 1.3 为什么会长期存在

旧行为的动机是可用性：模型不会稳定地主动带 `version`，若直接拒绝，
AI 写路径会整体不可用。这个动机成立，但它被实现成了「执行时自取当前版本」，
而正确的位置是「**发起时**快照」——两者的差别就是审批有没有基线。

## 2. 不变量

1. 写工具 `update_ticket` 的 CAS 基线恒等于**发起时刻**的工单版本，不得是执行瞬间的版本。
2. 基线一旦确定，必须随审批记录一起持久化，审批人可见、可判断。
3. 目标工单在审批期间被他人推进 → 执行必须以版本冲突失败关闭，且不得改动工单。
4. 调用方显式提供的 `version` 不被服务端覆盖（那是调用方自己的基线）。
5. 查不到目标工单时不得臆造版本：保持缺省，由工具层按缺参拒绝。
6. 「缺 version」是**参数错误**，不是权限错误——两者不得共用同一句文案。

## 3. 实现

### 3.1 发起侧：按发起时刻补快照

`handlers/ai/service.go` 新增 `withToolVersionSnapshot`，在写工具落库前
（`invocationid.Encode` 之前）按发起时刻的工单版本补一份 `version` 写进 `arguments`：

- 仅对 `update_ticket` 生效（其余写工具不携带乐观锁基线，不做无谓查询）；
- 调用方已显式给出正数 `version` → 原样保留，不覆盖；
- 工单查询带 `tenant_id` 谓词：异租户工单查不到 → 不补版本 → 工具层按缺参拒绝，
  绝不把别家工单的版本写进本租户的审批记录；
- 查不到目标 → 不臆造，保持缺省。

因为 `arguments` 是审批记录的一部分，审批人在待办里看到的参数里就带着
「批准的是哪个版本」，可判断性由此成立。

### 3.2 执行侧：缺 version 即拒绝

`internal/services/tool_registry.go` 的 `update_ticket` 分支改为：

- 从参数取 `version`（兼容 `float64` / `int` / `int64` 三种形态）；
- 缺省或非正数 → 直接拒绝，**不再回退到读当前版本**；
- 取到的 `version` 原样传给 `TicketService.UpdateTicket`，由领域层做 CAS。

删除的正是那段「读当前版本」的兜底——它是冲突被掩盖的根源。

### 3.3 参数契约

工具 schema 中 `version` 的描述改为如实表述（原先写「必填；缺失即拒绝执行」，
与服务端实际行为不符——服务端会补齐，会误导模型）：

> 缺省时由服务端按发起时刻的当前版本补一份快照；显式提供则以你给的为准。
> 该版本即审批与执行之间的 CAS 基线，工单在此期间被他人推进则执行报版本冲突并拒绝。

## 4. 兼容性

### 4.1 API 契约

无破坏性变更：`POST /api/v1/agent/tools/execute` 与 MCP `tools/call` 的
请求体形状不变；`version` 仍是可选参数。变化在服务端语义：缺省时补齐的快照
成为审批基线。

### 4.2 数据库

零 schema / 迁移变更：`version` 写在既有的 `tool_invocations.arguments` JSON 里。

### 4.3 权限码 / 路由 / 前端

零变更。审批页本就展示 `arguments` 原文，基线版本自然可见。

### 4.4 既有测试的口径变更

`internal/services/ai_tool_ontology_e2e_test.go` 的
`TestE2E_UpdateTicketResolvesCurrentVersion`（引入于 `7063011e5`，一次纯分层
迁移提交）断言的是旧兜底语义：「工具参数缺 version 时必须读取当前版本再 CAS；
否则 UpdateTicket 会以『缺少 version 字段』拒绝每次 AI 更新」。

该断言与新的不变量直接冲突。它保护的是**可用性垫片**，不是安全契约，
因此按新口径重写为 `TestE2E_UpdateTicketCarriesApprovalSnapshotVersion`：
携带快照版本即成功，保留 e2e 的原意（AI 更新工单主链路仍然可用），
而不是把功能改成不可用。

## 5. 验证

- `internal/services/tool_registry_update_cas_test.go`：
  - 携带快照版本 → 成功；
  - 快照后目标被推进 → 版本冲突、工单未被改动；
  - 缺 version → 拒绝且不 bump 版本；
  - schema 必须声明 `version`（审批人看得到基线）。
- `handlers/ai/tool_version_snapshot_test.go`：发起侧补齐语义四例
  （补齐 / 不覆盖调用方值 / 不动其它工具 / 目标不可读时不臆造）。
- `handlers/ai/tool_approval_snapshot_e2e_test.go`：端到端三例
  （落库参数含发起时刻快照 / 快照不随目标漂移 / 用快照执行暴露冲突）。
- 反向验证：中和掉「用执行瞬间版本覆盖快照」的关键行，目标用例精确变红，
  其余保持绿，`cmp` 逐字恢复。

## 6. 已知边界

- 只覆盖 `update_ticket`。其余写工具（`create_ticket` / `create_ticket_type` /
  `link_ticket_ci` / `create_ci_relationship` / `delete_ci_relationship`）
  目前不带乐观锁基线，其中 CI 关系类操作在领域层已有版本校验，
  其余待按同一口径逐个评估——**不在本轮扩围**，避免一次性改动多条写路径。
- AI 发起时若目标工单在发起瞬间就已被他人推进，快照的是「已被推进后的版本」，
  属正常语义：审批人看到的基线与库内一致即可判断。
- 审批期超过 24h 会被有效期门禁拦下（既有 `internal/toolapproval.TTL`），
  与本轮的版本基线是两道独立的闸门。
