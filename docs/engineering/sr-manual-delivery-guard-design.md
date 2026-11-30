# 服务申请手工交付前置校验（V3.0 第 18 轮）

> 状态：已实现，待评审。基线 `origin/main@1c4c3b26f`，独立分支 `fix/sr-manual-delivery-guard-v3`。
> 零 schema 变更、零迁移、零权限码、零路由、零新生产文件（守卫落在已有 `service.go`）。

## 1. 缺口：provisioning→delivered 手工推进无交付前置校验

`handlers/service_request/service.go` 的 `UpdateStatus`（HTTP `PUT /api/v1/service-requests/:id/status`，
权限码 `service_request:write`）现有校验只有四项：存在性+租户隔离、状态机转移表、角色（operator：
admin/super_admin/agent/technician）、落库 Version CAS。**没有任何「交付是否真实发生」的检查**。

于是 operator 可以把处于 `provisioning` 的 SR 直接置为 `delivered`——即使：

- 交付任务还在 `pending`/`running`（worker 尚未执行或正在执行）；
- 交付任务已 `failed` 且从未成功；
- 甚至还没有任何成功证据。

后果不只是状态展示：`UpdateStatus` 的 delivered 分支会联动 `markSLAResolved`（记 SLA resolution）
与 `advanceDeliveryWorkflow`（推进 BPMN 交付节点）。**假交付会污染 SLA 合规统计与流程事实**，
且「已交付」是不可逆终态（状态机 delivered 无出边），无法事后纠错。

r12 守卫（`assertServiceRequestDeliverable`，分支未合入）方向相反：挡「SR 已终态时 task 动作」；
本轮挡「task 未收口时 SR 假交付」。两个方向合围后 SR 状态与 task 状态才形成双向一致性。

## 2. 两条交付形态的区分（为什么不能一刀切）

`internal/services/provisioning_service.go` 的 `CreateTaskFromServiceRequest` 只对支持自动交付的
目录项（vm 等）建 provisioning_task；**人工履约/咨询类目录项在设计上不建任务**（该处明确拒绝）。
对后者，手工推进 delivered 是唯一交付路径——3 个既有测试正面锁死这条合法路径：

- `handler_test.go:1084` GoldenJourney（零 task，`completed` 别名→delivered 落库成功）；
- `service_request_delivery_link_test.go:87`（零 task 手工 delivered 记 SLA resolution）；
- `handler_test.go:326`（delivered 请求走 404 路径，不触达守卫）。

因此守卫语义必须是「**有交付任务的 SR** 才要求任务收口」，零 task 放行。

## 3. 判定语义

`assertManualDeliveryBacked(ctx, req)`，仅在 `status == delivered && req.Status == provisioning`
（状态机唯一进入 delivered 的边）且非幂等重放（`req.Status != delivered`，与
`isValidServiceRequestOperationalTransition` 的幂等放行一致）时调用：

1. 查该 SR 的全部 provisioning_task（tenant + service_request_id，域内 `s.client`）。
2. **零 task → 放行**（人工履约形态）。
3. 任一 task 处于 `pending`/`running` → 409「交付任务尚未收口」（正在执行或排队中，手工交付
   会与 worker 回写互相矛盾）。
4. 有 task 但无一条 `succeeded` → 409「无成功交付记录」（failed-only，须执行/重试/人工判定）。
5. 存在 `succeeded` task → 放行（对齐「completeTask 后 SR 回写失败的修复态」：任务已真实交付，
   手工补正是把状态机事实对齐，不是凭空制造）。
6. **fail-closed**：task 查询错误 → 409 拒绝交付，不得当「零 task」放行。

failed → delivered 不是合法边（状态机无此边），无需覆盖；cancelled/rejected 等
终态手工推进由状态机拒绝，同样无需覆盖。

## 4. 落点与 layering

守卫落 `handlers/service_request/service.go`（已有文件，域内私有方法）。使用
`itsm-backend/ent/provisioningtask` 谓词包（handlers 域 import ent 谓词包是既定模式，
本域 `repository_impl.go` 即 import `ent/role`、`ent/servicerequest`）与
`itsm-backend/domain/provisioning` 常量包（domain 包是跨域共享常量层，
本文件既有 `domainServiceRequest`/`domainrole` 同模式 import）。

**不 import** `internal/services` 与 `service/`（Gate C.8/L.3 棘轮禁令）；
r12 守卫的语义不能复用（谓词主体、放行集合、错误方向都不同），故域内独立实现。

## 5. 验证口径

- 真实 ent SQLite 回归（`manual_delivery_guard_test.go`）：
  1. pending/running task → 409 零副作用（SR 仍 provisioning、task 状态不变）；
  2. failed-only task → 409；
  3. succeeded task → 放行且 SLA resolution 记录（对齐修复态语义）；
  4. 零 task → 放行（显式用例）；
  5. 查询错误 → fail-closed 拒绝（注入 ent hook 报错）；
  6. delivered 幂等重放（req.Status 已 delivered）→ 不触达守卫，仍 409 于状态机（无出边），
     但守卫判定函数直接调用时对 `req.Status==delivered` 返回 nil（幂等语义单一）。
- **反向验证两路**：① 完全中和守卫 → 阻断用例红在「期望 409 实际成功」；
  ② 把「零 task 放行」错改成「一律要求 task」（假修复）→ 零 task 用例红在 409。
  每路 `cmp` 逐字恢复。
- 全量 `go test -p 2 ./...`、vet、CI 同版 gofumpt、layering、Gate C.8、docs-gate。
- 既有 GoldenJourney / UpdateStatusDeliveredResolvesSLA / UpdateStatusCannotBypassApproval
  / MissingStatus / NotFound 五组测试必须保持全绿（兼容性验收）。

## 6. 安全分析

- 权限面不变：`service_request:write` + operator 角色；守卫收紧的是 operator 的操作边界，
  不放宽任何权限。
- 租户隔离：task 查询带 `TenantIDEQ`；SR 本身经 `GetWithApprovals` 租户过滤读取。
- fail-closed：task 查询异常不降级为放行。
- 不自动执行、不自动重试、不自动判定任务；只拒绝无证据的手工交付，运维路径
  （RetryTask/ResolveTaskManually/ExecuteTask）不受影响。

## 7. 兼容性与回滚

- 零 task 的人工履约形态行为逐字不变；有 succeeded task 的修复态从「可交付」变「可交付」
  （仍放行，但有了显式判据）；pending/running/failed-only 的 SR 手工交付被拒（行为收紧，
  属预期修复）。
- 回滚：`git revert` 本提交即可；无数据迁移，revert 后退回无守卫行为。

## 8. 遗留

- 自动交付侧（completeTask/failTask/ResolveTaskManually）SR 回写仍无源状态谓词
  （r12 遗留 #2，本轮未动共享层）。
- BPMN `provisionResource` 假可用（r12 遗留 #3）未动——它只改状态不调 provider，
  属独立缺口。
- 守卫未覆盖异步/BPMN 路径写入 delivered（BPMN completeRequest 词表问题属 r13 分支）。
- 零前端改动、零浏览器取证（隔离树未部署运行栈），如实记录。
