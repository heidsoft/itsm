# 交付异步回写源状态谓词守卫设计（V3.0 第 19 轮）

## 1. 背景与根因

服务申请（ServiceRequest）撤回走 `UpdateStatus(cancelled)` 并终止审批流程实例，但**不会取消已创建的 provisioning_task**。历史 r12（PR #156）已在 `ExecuteTask` / `ResolveTaskManually` 的**执行前**加了一道读时闸门 `assertServiceRequestDeliverable`，拒绝已撤回/终态 SR 的交付。

但该闸门与最终状态回写之间存在时间窗口：

1. `ExecuteTask` 在 `provisioning_service.go:327` 读到 SR=`provisioning|failed`，闸门放行；
2. 随后 `markServiceRequestStatus`（`:373`）、provider 调用（`:384`）、`completeTask`（`:404`）之间最长有 5 分钟（worker 超时）；
3. 期间用户撤回 SR（`cancelled`）/ 审批拒绝（`rejected`）/ 另一路交付完成（`delivered`）；
4. 回写点 `completeTask` / `failTask` / `markServiceRequestStatus` / `ResolveTaskManually` 的 `Where` **只有 ID + TenantID**，无源状态谓词、不检查受影响行数 → 终态 SR 被无条件改写为 `provisioning` / `delivered` / `failed`。

后果：已撤回申请被复活、云资源真实创建（费用）、SLA resolution 与 BPMN 交付节点基于被污染的状态收敛、用户看到「已撤回」却产生账单。这是**撤回绕过 + 数据损坏**，属第一优先级。

## 2. 不变式（本轮唯一验收目标）

> 交付链路的**任何异步回写**，在写入时刻必须确认 SR 仍处于可交付源状态 `provisioning|failed`；不满足时不得改写 SR 终态，必须留下审计证据，且不得发送“交付完成”联动。

## 3. 设计方案

改动集中在 `itsm-backend/internal/services/provisioning_service.go` 一个生产文件，复用已有 `domain/servicerequest` 状态常量与 `common.NewAppError`，零 schema / 零迁移 / 零权限码 / 零路由 / 零新生产文件。

### 3.1 源状态谓词单一事实源

新增包级判据（私有）：

```go
// 交付回写唯一允许的源状态集合：provisioning（正在交付）与 failed（重试入口）。
// 与 assertServiceRequestDeliverable 的放行集合逐字一致，避免“闸门放行、回写不放行”。
var provisioningWritableSRStates = []string{
    domainServiceRequest.StatusProvisioning,
    domainServiceRequest.StatusFailed,
}
```

四处写入点统一加 `servicerequest.StatusIn(provisioningWritableSRStates...)`：

| 写入点 | 目标状态 | 源谓词 | affected==0 处理 |
|:--|:--|:--|:--|
| `markServiceRequestStatus` | provisioning / failed | `StatusIn(provisioning, failed)` | Warn 日志 + 冲突审计（best-effort，无事务） |
| `completeTask` | delivered | `StatusIn(provisioning, failed)` | 事务内写 `provision.sr.writeback_conflict` 审计；跳过 `notifyDeliveryFinished`；任务仍 succeeded（云事实不抹改） |
| `failTask` | failed | `StatusIn(provisioning, failed)` | Warn 日志 + 冲突审计；任务仍 failed |
| `ResolveTaskManually` | delivered / failed | `StatusIn(provisioning, failed)` | 返回 409 冲突错误，事务回滚（人工判定零写入，交调用方重新读取后重试） |

### 3.2 乐观锁对齐

四处实际写入（affected>0）统一 `AddVersion(1)`。此前异步回写不推进 version，HTTP 层 `repo.UpdateStatus` 的 `VersionEQ(req.Version)` 检测不到异步写入，会基于过期快照覆盖新状态。推进后两层写入的乐观锁语义一致。

### 3.3 冲突审计

新增私有辅助 `recordSRWritebackConflict(ctx, tx, tenantID, actorUserID, task, targetStatus, actualStatus)`，复用 `recordProvisioningAudit`，action = `provision.sr.writeback_conflict`，statusCode=409，body 带 taskId / serviceRequestId / target / actual / reason。**不新建表、不新增字段**。

`markServiceRequestStatus` 无事务，冲突时只记 Warn；要给出可观测证据时由调用链上游审计覆盖（`completeTask` / `failTask` 在同一流程中）。

### 3.4 为什么不改运行时闸门

- 不在闸门里加锁把整个 provider 执行包进事务——云 API 是 5 分钟级的外部副作用，不能与 DB 事务同生命周期。
- 不在 `UpdateStatus(cancelled)` 里删除/取消 provisioning_task——会丢失真实云资源线索；任务仍应完成并留审计，只是不许污染 SR 终态。
- 不把 `blocked` 降级为默认审批（审计中另一 P1 项）——那是审批策略契约变更，与数据损坏修复不同主题。

## 4. 验收标准

1. SR=cancelled + task=pending，直接调 `markServiceRequestStatus(provisioning)`：SR 仍 cancelled，version 不变。
2. SR=cancelled + task=failed，调 `completeTask`：SR 仍 cancelled，任务=succeeded，审计含 `provision.sr.writeback_conflict`，无 delivered 通知。
3. 自定义 Provider 在 `Execute()` 内把 SR 置 cancelled 后返回成功（确定性复现闸门后撤回窗口）：`ExecuteTask` 返回后 SR 仍 cancelled，任务=succeeded，冲突审计存在。
4. SR=failed + task=failed 的合法重试：SR 正常 → provisioning → delivered（防「一律拒绝」假修复）。
5. `ResolveTaskManually` 闸门后状态被改写：返回冲突错误，任务状态不变，SR 终态不变。
6. 跨租户：tenantID 不匹配时回写不影响他租户 SR。

## 5. 兼容性与回滚

- 合法交付路径（provisioning/failed → delivered/failed）行为不变，仅多推进一个 version。
- 终态 SR 不再被异步回写改写——这是期望修正，不是回归；已产生的存量污染数据不在本轮清洗范围。
- 回滚方式：`git revert <commit>`；无 schema/迁移/种子数据变更，回滚即可恢复原行为。
