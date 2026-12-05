# 撤回服务申请交付守卫设计（CloudMesh Product Hardening V3.0 第 12 轮）

## 1. 结论摘要

服务申请的撤回路径只终止审批流程实例，不取消已经创建的交付任务；交付执行/人工判定此前只校验任务自身状态，不看关联服务申请（SR）是否有效。结果是**已撤回的申请仍会被复活并真实创建云资源**，或被人工作弊判成「已交付」。本轮在交付的两个副作用闸门（`ExecuteTask` / `ResolveTaskManually`）前加同一个 SR 可交付性守卫，终态直接拒绝（409），零写入、零副作用。

## 2. 根因与真实攻击序列

SR 撤回走 `handlers/service_request/service.go:1310,1322` 的 `UpdateStatus(cancelled)` + `cancelApprovalFollowUps`（终止旧流程实例），但 `ProvisioningTask` 是另一张表，撤回不会取消它。而：

- `ExecuteTask`（`provisioning_service.go:295`）只读任务状态，原子领取（`pending|failed|过期 running → running`）后无条件 `markServiceRequestStatus(..., provisioning)`，随后调用真实 provider。
- `ResolveTaskManually`（`:800`）只按任务状态校验 `CanResolveManually`，写库时把 SR 置 `delivered`/`failed`。
- 两处 SR 更新都是 `Where(ID, TenantID)` 无源状态谓词，能把 `cancelled` 直接覆写。

```
1) 提交 vm 目录项申请 → 三级审批通过（SR=security_approved）
2) POST /service-requests/:id/provision        → SR=provisioning、task=pending
3) 让首次执行失败（无云账号等）                → SR=failed、task=failed
4) PUT /service-requests/:id/status cancelled  → SR=cancelled、审批实例终止（任务仍在）
5) POST /provisioning-tasks/:id/execute
   旧代码：CanExecute(failed)=true → 领取 → SR 复活 provisioning → RunInstances 真实开机器
变体：步骤 5 改 POST /:id/resolve {outcome:"delivered"} → SR 被判成 delivered
```

**危害**：撤回形同虚设、产生真实云资源费用、SLA/审计/BPMN 收口建立在假事实上。属第一优先级「撤回绕过 + 数据损坏」。

## 3. 修复设计

新增单一守卫 `assertServiceRequestDeliverable(ctx, task, tenantID)`：按 `service_request.ID + TenantID` 查关联 SR，只有 `provisioning` / `failed` 两种状态放行（失败态是合法重试场景），其余（`cancelled`/`rejected`/`delivered`/审批中态）一律返回 `ErrProvisioningRequestNotActive` 哨兵错误。查询失败按 **fail-closed**（拒绝），避免「查不到就放行」把未知当安全。

在两个副作用闸门调用：
- `ExecuteTask`：任务状态校验之后、原子领取之前——拒绝时任务不被领取、不消耗尝试次数、不入箱执行命令。
- `ResolveTaskManually`：`CanResolveManually` 之后、写库之前——拒绝时任务与 SR 状态均不变。

错误哨兵放 `dto/provisioning.go`（与既有 `ErrProvisioningTask*` 同族），service 保留别名使公开 API 不变；handler 的统一错误映射 `respondProvisioningError` 增一条映射为 `ConflictCode`（409）+ 可行动文案，前端可提示「先恢复申请状态」。

**零 schema / 零迁移 / 零权限码 / 零路由 / 零新生产文件**（守卫落在已有 `provisioning_service.go`，L.1 棘轮不升）；不改 `markServiceRequestStatus` 的 best-effort 语义（它有独立职责：任务完成是主事实，投影失败只告警不回滚已发生的副作用）。

## 4. 回归测试与反向验证

新测试 `internal/services/provisioning_cancelled_guard_test.go` 用真实 ent 内存 SQLite（复用同包 `newRecoveryFixture` / `seedProvisioningTask`）：

| 用例 | 断言 |
|:--|:--|
| `TestExecuteTaskRefusesCancelledServiceRequest` | SR=cancelled/rejected/delivered 三类终态执行均被拒；任务未领取（status 仍 failed、attempt_count 不变）、SR 未复活、**没有入箱任何执行命令** |
| `TestExecuteTaskAllowsFailedServiceRequest` | SR=failed 的合法重试越过守卫并真实完成到 succeeded（防「一律拒绝」假安全） |
| `TestResolveTaskManuallyRefusesCancelledServiceRequest` | delivered/failed 两种人工判定均被拒，SR 仍 cancelled、任务状态不变 |

**反向验证（两路）**：① 把两处守卫调用中和后，5 个终态子用例精确红在 `Expected error ... but got nil`，而放行用例仍绿——证明守卫是有效闸门且能区分两条路径；② 把白名单错误地扩大到包含 `cancelled`，取消相关 3 个子用例红——证明「仅 provisioning/failed 放行」的边界不是随意值。两路均 `cmp` 校验恢复后与备份逐字一致。

**既有测试 fixture 的本轮修正（本轮引入的真红，按证据修复而非放宽守卫）**：两处既有测试构造了与新业务不变量冲突的不真实状态——① `cross_tenant_http_test.go` 的「跨租户执行」子用例用 `newApprovedSR` 造 `SR=security_approved` 再手工建 pending task（该测试自己的包注释就写明正控制应为「任务 pending + SR 置 provisioning」，真实链路 `CreateTaskFromServiceRequest` 也在同事务推进 SR），现于建 task 后显式把 SR 推到 provisioning 并把断言同步为 provisioning；② `provisioning_resolve_audit_test.go` 的审计用例把第二个 task 挂在第一次判定后已 `delivered` 的同一个 SR 上再判 failed，现改为给第二个 task 建独立的 `failed` SR，保留「失败判定也要留审计」的原测试意图。两处都只修 fixture 让其反映真实合法场景，守卫白名单未因既有测试变红而放宽。

## 5. 权限安全与兼容性

- 守卫按 `TenantID` 过滤查询，跨租户任务查不到关联 SR 时 fail-closed 拒绝，不引入跨租户面。
- 未自动创建用户、未自动授予角色、未自动通过审批；拒绝时零写入、零云调用。
- 兼容性：仅新增此前不该放行的 409；合法的 provisioning/failed 重试不受影响。回滚 = 删除守卫调用与哨兵，无数据/配置迁移。
- **失败态放行的权衡**：`failed` 是执行失败后的合法重试前提（与 `CanExecute(failed)=true` 一致）；守卫只挡「申请已终结」，不重试的业务限制仍由 `MaxTaskAttempts` 与任务状态守卫负责。

## 6. 遗留（不在本轮范围）

1. **状态机旁路未闭合**：`handlers/service_request` 的 `UpdateStatus` 仍允许 `security_approved→provisioning→delivered` 手工推进，不检查是否存在成功交付任务（可凭空「已交付」）。属另一独立缺口，建议下一轮单独处理。
2. **异步终态覆盖**：交付完成/失败的 SR 回写无源状态谓词与 RowsAffected 检查，理论上仍可被并发状态更新互相覆盖（本轮守卫挡住撤回复活，但不改这一层）。
3. **BPMN service_request_task 写入词表外状态**：`service/bpmn/service_request_handler.go` 写 `approved`/`in_progress`/`completed`，不在 SR 9 值 CHECK 词表内，自定义流程运行到该任务会触发 23514 约束错误；`provisionResource` 只置状态无 provider 调用，属假可用能力。
4. **重复提交无幂等**：`POST /service-requests` 不接受幂等键，双击可生成两个 SR、两次云资源。
5. 本轮零前端改动、未做浏览器验证、未部署、未合并 PR。
