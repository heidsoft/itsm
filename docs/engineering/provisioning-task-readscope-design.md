# 交付任务列表读面对象级授权设计（V4.0 r68）

## 1. 问题证据

`GET /api/v1/service-requests/:id/provisioning-tasks` 的路由门禁为
`RequirePermission("service_request", "read")`，而该权限码授予普通 `end_user`。
handler 此前仅校验 `tenant_id != 0`，随后直接按 `(tenant_id, service_request_id)`
查询交付任务，没有任何对象级可见性判定。

后果：同租户内任意登录用户只要猜到他人服务申请的 ID，就能读取该申请下所有交付任务，
响应 `taskToResponse` 含 `payload`（云资源规格/配置）、`result`（实例 ID）、
`resolutionNote`（人工处理说明）等敏感字段。

这是典型的「聚合读面子段漏判」：服务申请**详情**路由
`GET /service-requests/:id` 已用 `GetForActor` 做了行级收窄（详情看不到），
但挂在详情路径下的 `provisioning-tasks` 子段却绕过它（子段读得到）。与
`/agent/control-plane` 的 recentDenial 读面缺陷同构。

## 2. 根因

- 可见性判定分散：`canReadServiceRequest` 存在于 `service_request` 包内且为私有，
  provisioning 包无法复用，导致子读面只能退化为「只判租户」。
- 路由门禁只表达「能力」（能否读服务申请），不表达「意图」（能不能读这一条），
  对象级判定必须在 handler/service 层补齐。

## 3. 修复设计

单一事实源：可见性判定仍只有 `canReadServiceRequest` 一处，不新建第二份口径。

1. `service_request.Service.AssertReadable(ctx, id, tenantID, actorID, actorRole) error`
   ——导出方法，内部直接调用 `GetForActor`，只返回 error、不返回业务数据。
   不可见/不存在统一返回 `*common.AppError(NotFound)`。
2. `provisioning.ServiceRequestReadable` ——同签名函数类型，签名不含
   `service_request` 包类型，**零横向依赖**，避免 provisioning → service_request 的 import 环。
3. `provisioning.NewHandler(svc, logger, readable ...ServiceRequestReadable)`
   ——可选变参，兼容既有两参调用；未注入时该读面 fail-closed。
4. 组合根 `app.go`：`NewHandler(provisioningService, sugar, srService.AssertReadable)`
   ——1:1 行内替换，app.go 行数不变（避开 C.6.4 bootstrap_app_lines 棘轮）。
5. `ListProvisioningTasks` 在查询任务前先判可见性，不可见经 `RespondError` 映射 404/4004，
   与「资源不存在」同形态，不在响应层区分，避免资源枚举。

## 4. 兼容性

- API 契约：路径、方法、请求参数、成功响应结构均不变；仅越权场景由 200+空列表
  收敛为 404/4004（安全收紧）。
- Schema/迁移：无。权限码：无新增。路由：无变更。
- 既有 `cross_tenant_http_test.go` 的跨租户列表用例同步为新契约（404/4004），
  并注入真实判定器以模拟生产装配。

## 5. 测试与反向验证

`task_list_readscope_test.go`（真实 `SetupRoutes` + JWT + RBAC + ent）：

- 普通角色读他人任务 → 404/4004，响应无 `secret_note`/`i-private`；
- 普通角色读本人任务、管理角色读任意任务 → 200 且拿到任务；
- 跨租户读 → 404/4004；
- 未装配判定器 → fail-closed 404。

反向验证：把 handler 中的 `h.readable(...)` 调用整段中和（保留可编译），
`ordinary_role_cannot_read_others_tasks` 与 `cross_tenant_read_is_not_found` 精确红，
且越权响应实际含 `secret_note`/`i-private`（证明是真泄漏而非测试误设）。
`cp` 备份 + `cmp` 逐字恢复后两个包全绿。

## 6. 已知边界

- `AssertReadable` 会额外查一次服务申请（含审批链），是该低频管理读面的可接受代价；
- 判定器为可选注入是兼容既有测试夹具的过渡形态；生产组合根始终注入，未注入即拒绝，
  不存在「忘了装配而静默放行」的窗口。
