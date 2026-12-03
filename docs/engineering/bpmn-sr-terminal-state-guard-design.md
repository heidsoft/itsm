# BPMN 服务任务 SR 终态写回守卫（V3.0 第 21 轮）

## 1. 背景与缺口

`service/bpmn/service_request_handler.go` 的 `ServiceRequestServiceTaskHandler`
处理 8 个 BPMN 服务任务 action，其中 7 个是 UPDATE：`update_request`、
`approve_request`、`reject_request`、`assign_request`、`provision_resource`、
`complete_request`、`cancel_request`。

每个 UPDATE action 的写入路径是：

```go
sr, err := h.getRequestByIDWithTenant(ctx, requestID, tenantID) // 只读校验租户
...
_, err = h.client.ServiceRequest.UpdateOneID(requestID).
    SetStatus(...).SetXxx(...).Save(ctx)                        // 无条件写
```

`getRequestByIDWithTenant` 只校验「SR 存在且属于当前租户」，是读时校验；
`UpdateOneID(...).Save()` 不校验写入时 SR 是否仍处于可改写状态，也没有乐观锁。
这是 r19 在 provisioning 域已闭合的同类缺口，但入口在 BPMN 节点，此前未覆盖。

## 2. 根因：两类真实数据损坏

服务请求的 9 值词表里，`rejected` / `delivered` / `cancelled` 是不可逆终态
（审批驳回、已交付、已取消）。旧实现允许任意 BPMN 节点无条件改写它们：

1. **终态被复活 → 真实开机器 / 计费**。`cancelled` 或 `rejected` 的 SR 若流程
   里还有 `assign_request` / `provision_resource` / `complete_request` 节点（例如
   用户撤回后流程实例未同步终止、或 durable command 重放），节点把状态改回
   `provisioning` / `delivered`，下游 `/provision` 据此创建交付任务、调云 provider
   真实开机器。r12 已在 provisioning worker 侧挡住「撤回的 SR 被任务复活」，
   但 BPMN 节点直接写 SR 是另一条入口，r12 的守卫挡不住。
2. **已交付事实被抹掉 → 污染 SLA / 流程审计**。`delivered` 的 SR 被
   `reject_request` / `cancel_request` 改成 `rejected` / `cancelled`，而
   `delivered` 分支联动的 SLA resolution 与 BPMN 交付推进已经发生，状态回退让
   合规统计与流程事实失真，且终态不可逆、无法事后纠正。

`guardSRStatus`（r13）只校验「写入值在词表内」，不校验「从哪个状态出发合法」，
因此挡不住上述源状态非法的改写。

## 3. 修复设计

### 3.1 终态集合（单一事实源）

```go
var bpmnTerminalSRStates = []string{
    domainServiceRequest.StatusRejected,
    domainServiceRequest.StatusDelivered,
    domainServiceRequest.StatusCancelled,
}
```

与 r19 provisioning 域 `provisioningWritableSRStates` 的补集对齐：
`failed` 是可重试态、`security_approved` 仍要推进履约，均不在终态集合。

### 3.2 写时谓词 + 乐观锁（单一 helper）

```go
func (h *ServiceRequestServiceTaskHandler) writableSRUpdate(id, tenantID int) *ent.ServiceRequestUpdateOne {
    return h.client.ServiceRequest.UpdateOneID(id).
        Where(
            servicerequest.TenantID(tenantID),
            servicerequest.StatusNotIn(bpmnTerminalSRStates...),
        ).
        AddVersion(1)
}
```

- `StatusNotIn` 在 SQL 层挡住终态改写，与读时的 `getRequestByIDWithTenant` 构成
  双层：读校验租户归属，写校验状态未被并发推进到终态。
- `TenantID` 谓词与读时同口径，避免「读校验后、写之前」被并发换绑租户。
- `AddVersion(1)` 提供 CAS 语义：任何一次 UPDATE 都递增 `version`，读校验后到
  写之前若 SR 已被其他路径改写，写入携带的旧版本不再匹配（配合既有 version 字段）。

### 3.3 错误契约

写时谓词未命中时 ent 返回 `ent.NotFoundError`，统一经 `srTerminalGuardErr`
转成中文诊断「服务请求 %d 已处于终态(rejected/delivered/cancelled)，BPMN 服务任务
不得改写已结束的申请」，让管理员能区分「终态拒绝」与「记录不存在」。
其他错误（DB 故障等）按原 action 文案透传，不吞错。

### 3.4 改动范围

零 schema / 零迁移 / 零权限码 / 零路由 / 零新生产文件 / 零新依赖。
只改 1 个已有生产文件（`service/bpmn/service_request_handler.go`）与 2 个测试文件
（新增 `sr_terminal_state_guard_test.go`，既有 `service_request_status_vocabulary_test.go`
不动）。L.1 棘轮不升、L.3 依赖不变、C.6.4 计数不变（`service/bpmn/` 不在任何棘轮口径内）。

未做（需独立契约决策，不在本轮范围）：
- 完整的 SR 状态机合法边表（例如 `submitted` 直接 `complete_request` 跳过审批，
  当前仍放行；r13 既有测试即以此形态验证词表）。本轮只挡不可逆终态，
  不改合法中间态的推进语义。
- HTTP `PUT /:id/status` 与 BPMN handler 的状态机统一（两条入口口径不同）。

## 4. 验证

### 4.1 回归用例（`sr_terminal_state_guard_test.go`）

`TestBPMNTerminalSRIsImmutable`：9 个子用例，对 `cancelled`/`rejected`/`delivered`
三种终态分别跑相关 action，断言返回 error 且文案含「终态」、落库状态不变、
`version` 不变。覆盖两类数据损坏方向。
`TestBPMNNonTerminalSRStillWritable`：7 个子用例，非终态上的合法推进照常成功，
断言目标状态正确且 `version` 从 1→2（防「一律拒绝」假安全 + 验证乐观锁生效）。
`TestBPMNTerminalGuardKeepsTenantIsolation`：跨租户终态改写被拒、状态与 version 不变。

**先在旧代码上跑红**：9 个终态用例全部「An error is expected but got nil」，
7 个合法推进用例红在 `version expected 2 actual 1`。

### 4.2 两路反向验证

- 中和 `StatusNotIn`（去掉终态过滤）：9 个终态用例全部红在「期望 error 得 nil」。
- `AddVersion(1)` → `AddVersion(0)`：7 个合法推进用例全部红在 `version expected 2 actual 1`。
- 两路均 `cmp` 校验恢复后与备份逐字一致。

### 4.3 全量门禁

`go test -p 2 ./...`、`go vet`、`internal/layering`、Gate C.8、docs-gate 全绿。

## 5. 兼容性与回滚

- 兼容性：非终态 SR 的所有合法 action 行为逐字不变（含 version 递增）；
  无 `_idempotencyKey` 的旧 `create_request` 不受影响；既有 6 组词表/映射测试全绿。
- 回滚：单个 commit，直接 `git revert` 即可撤回；守卫只在写路径加谓词，
  不改数据结构与历史数据，回滚后存量 SR 不受影响。
- 不自动创建用户、不自动授权、不自动通过审批、不改写存量终态 SR。

未部署、未打 tag。
