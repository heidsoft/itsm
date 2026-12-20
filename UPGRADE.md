# 升级指南 (UPGRADE)

本指南面向从 **v1.6.x** 升级到最新版本（含开源就绪加固）的自部署用户，覆盖破坏性变更、环境变量变更、数据库迁移、部署与回滚。

> 当前稳定版本：`1.6.74`（见 `CHANGELOG.md` 最新发布条目与 `git tag`；生产部署镜像标签见 `.env.prod` 的 `VERSION`，需与发布版本一致）。
> 本文档同时适用于 Docker Compose 与私有化（k8s / 二进制）部署。

## 未发布版本的审批与身份接口

调用 AI 流程生成时请移除 `autoDeploy=true` 或 `auto_deploy=true`。这两个参数会触发 HTTP 400。生成草稿后须经人工确认再单独部署。

工作流统计传入 `status` 时，状态分项也使用此筛选。需要全状态分布时请省略 `status`。组织标签无记录时返回空数组。SSO 自助解绑找不到绑定时返回 HTTP 404，客户端可重新查询身份列表。自定义模型适配器应为每次独立工具调用提供唯一、非空的 ID。连接器监控请读取健康布尔值和时间戳，避免依赖错误原文。

## 未发布版本的知识和事件检索

请同步升级前后端并刷新旧页面。调用 `POST /api/v1/ai/rag/search` 时用 `pageSize` 设置条数，旧客户端的 `limit` 不生效。读取 `data.items`，把引用中的 `object_type`、`search_type` 改为 `objectType`、`searchType`。先检查 `data.degraded` 再提示无匹配项。

`type=incident` 现在只返回当前用户可见的历史事件。除 `ai:read` 外还需 `incident:read`。按岗位核对已有授权，禁止将旧缓存中的知识文章编号用作事件编号。

## 未发布版本的 AI 助手与工具审批

自定义客户端调用工具审批接口时必须明确发送 `{"approve":true}` 或 `{"approve":false}`，省略或传入 null 返回 HTTP 400。复核他人调用需要同租户的 `ai:approve` 权限。问答客户端请使用 `pageSize` 指定检索数量。流式问答开始前可能直接返回 JSON 错误，客户端应先检查 HTTP 状态。流中断时先核对会话及调用记录，避免重复提交。

## 未发布版本的预测导出

解析 `POST /api/v1/tickets/prediction/export` 的 CSV 时，请按表头读取明细，遇到空行停止。前五列保持原顺序。按类型或优先级导出且有预测点时，末尾分别追加「分类」或「优先级」列。元数据中的「模型」改为「请求或默认模型名」。规则估算的预设置信度未经校准，请勿将其作为自动审批依据。

## 未发布版本的工作流发起人校验

手动启动流程时，请删除客户端提供的 `variables.triggered_by`、`variables.requester_id`。服务端使用当前登录账号，不能通过流程变量代他人发起。更新实例变量、任务变量、完成任务和提交审批决定时，请只发送变更的业务字段。回传上述身份字段会导致整次操作被拒绝（HTTP 400），即使字段值没有变化。已有流程实例无需迁移。

## 1.6.74 管理接口变更

- 系统配置接口不再回传 SMTP 明文密码。客户端保存表单时只发送修改的项，切勿把读取到的空字符串当作原密码回写。显式传入空字符串会清空配置值。
- 流程定义的 `approvalConfig` 使用 `requireApproval`、`approvalType` 和数字 ID 数组 `approvers`。请将旧客户端的下划线字段名改为上述形式。自动审批与升级策略保留在服务端，普通设计器保存不再负责改写这些策略。现有数据库存储格式保持不变。
- 以上变更请同步更新前后端。无需数据库迁移。

---

## AI 评估与审计响应兼容性

AI 评估 API 的 `acceptedRate` 和 `healthScore` 现在可能为 `null`，分别表示暂无人工决策和样本不足。审计列表的 `accepted` 为 `null` 时表示未决。客户端应将空值与 0% 采纳、零分及明确拒绝分别处理。现有 PostgreSQL 字段支持这些状态，无需迁移。

## 0. 升级前检查清单

- [ ] **完整备份数据库**（PostgreSQL `pg_dump`）与 `uploads/`、`.env.prod`。
- [ ] 确认 `DB_PASSWORD` / `JWT_SECRET` / `ADMIN_PASSWORD` 均为强随机值（≥ 32 字符）。
- [ ] 记录当前运行的镜像标签（如 `ghcr.io/heidsoft/itsm-backend:1.6.9`）。
- [ ] 确认维护窗口：迁移期间建议停止写入或切换到只读。
- [ ] 外部集成方已知悉 [破坏性变更](#1-破坏性变更)（camelCase 字段、Envelope 变更）。

---

## 1. 破坏性变更

以下变更来自 `CHANGELOG.md` 的 `Unreleased` 段，集成方必须适配：

### 1.1 API 响应字段改为 camelCase
Ticket / Incident / SLA / BPMN 响应不再暴露 snake_case 字段：

| 旧（snake_case，已移除） | 新（camelCase） |
| --- | --- |
| `deleted_count` | `deletedCount` |
| `assigned_count` | `assignedCount` |
| `page_size` | `pageSize` |
| `workflow_steps` | `workflowSteps` |
| `avg_resolution_time` | `avgResolutionTime` |

前端 `src/lib/api/http-client.ts` 的 `toCamelCase` 兼容层保留一个版本作为防御，下个次要版本移除。

### 1.2 SLA / BPMN 查询参数改为 camelCase
- `GET /api/v1/sla-policies/match`：`ticket_type` → `ticketType`，`customer_tier` → `customerTier`
- `GET /api/v1/sla-policies/compliance-rate`：`start_date` / `end_date` → `startDate` / `endDate`
- BPMN 监控端点：`time_range` / `start_time` / `end_time` → `timeRange` / `startTime` / `endTime`

### 1.3 SLA 模板与 BPMN 监控端点改用标准信封
`controller/sla_template_controller.go`、`controller/bpmn_monitoring_controller.go` 现在返回
`{ code, message, data }`（通过 `common.Success` / `common.Fail`）。旧的 `{"message":..., "data":...}`
信封已移除；HTTP 状态码语义保持不变（400→`ParamErrorCode`，404→`NotFoundCode`，500→`InternalErrorCode`）。

### 1.4 Ant Design `direction` prop 移除
五个页面的 `Space` / `Steps` 组件改用 `orientation="vertical"`（Ant Design v6 API）。
CI 守卫 `itsm-frontend/tools/check-antd-direction.sh` 会在 `direction="vertical"` 重现时构建失败。

### 1.5 内置角色 admin / technician 权限种子补齐（2026-09-17，权限扩大提示）
`BuiltinRoles()` 种子会将 `users.role` 词表角色写入 `roles` 表（DBOnly 权威态判定为
configured），但角色权限映射此前缺少 `admin` / `technician` 条目，导致这两个角色的
`role_permissions` 为空集——DBOnly 语义下空集=显式撤销，`users.role=admin|technician`
的用户除个别未挂权限中间件的路由外全部 403。

本次补齐：
- `pkg/seeder`：`builtinRolePermissionCodes()` 补 `admin`（91 码，与硬编码兜底全等）
  / `technician`（16 码）条目；`permissionDefinitions()` 补 25 个缺失权限码。
- `handlers/sla_template`：`/sla/templates` 三个路由补挂 `RequirePermission`（此前裸奔）。
- 守卫测试 `pkg/seeder/role_permission_guard_test.go`：词表角色空集、码空间漂移、
  admin/technician 与硬编码兜底不一致，三者任一出现即 CI 红。

**自部署用户注意**：升级后重启时 seeder 会自动为已存在的 admin / technician 角色行补建
权限行（幂等，只增不删）。这是对角色设计语义（"租户内系统管理"/"二线技术处理"）的恢复，
属**权限扩大**——如你曾依赖"空集拒绝"的行为或自行配置过这两个角色，请升级后审计
`roles` 表权限绑定。

### 1.6 任务面与流程面分权：technician 权限收窄 / 任务操作纳入权限码（2026-09-17）
授权平面审计发现 `/bpmn/*` 与 `/process-trigger/*`、`/process-bindings/*` 等**写路由未挂权限
中间件**，仅靠 `ResourceActionMap` 的粗粒度路径预检兜底，而 `bpmn:write` 同时授予了
`technician`（rank=2 二线技术员）——实测该角色可创建/发布 BPMN 流程定义、启动/挂起流程实例、
触发任意流程、改写流程绑定，且可对**他人**任务提交决策。同时 `/bpmn/tasks*` 路由引用的
`task:read` / `task:admin` / `task:update` 权限码在码空间中从未定义，导致 DBOnly 权威态下
**审批中心对所有角色（除 super_admin）不可用**——典型「写通读堵」。

本次变更分两部分，方向相反，请注意：

**（A）权限收窄（需评估是否影响你的自定义角色）**
- `technician` 剥离 `bpmn:write`：不再能设计/发布/克隆/启停流程定义、启停/挂起流程实例、
  触发流程或改写流程绑定。流程写权限现由 `bpmn:write` / `bpmn:delete` 独占（种子中仅 `admin`、
  以及经 `allPermissionCodes()` 的 `sysadmin`/`it_director`/`ops_director` 持有）。
- 若你的租户曾把 `technician` 当作「流程维护者」使用，请在升级前为该角色补授 `bpmn:write`，
  或改用 `admin` / 自建流程管理员角色。
- 同时 `standard-changes`、`known-errors`、`escalation-matrices`、`a2ui`、`surveys`、
  `marketplace` 等域的写路由补挂了权限门（此前裸奔或仅靠预检兜底）。

**（B）权限扩大（恢复既有设计意图）**
- 新增 `task:read` / `task:update`：授予**除 guest 外的全部内置角色**。理由：任何角色都可能被
  流程指派任务（变更 CAB 评审、服务请求审批、工单流转），而粒度控制不在角色层——
  `GET /bpmn/tasks` 只返回本人/候选任务，`task:update` 的每一步（认领态区分、自审批防护、
  委托/加签目标校验）由 handler 层 `authorizeTaskActor` 二次收口。
- 新增 `task:admin`：仅授予 13 个管理/监督角色（`admin`/`sysadmin`/`it_director`/`ops_director`/
  `manager`/`dept_manager`/`team_lead`/`sd_manager`/`ops_manager`/`change_manager`/`it_admin`/
  `security_admin`/`audit_admin`），用于跨用户全量任务视图 `GET /bpmn/tasks/all`。
- 新增 `marketplace:read` / `marketplace:write` / `survey:read` 码定义，**未授予任何角色**
  （仅供后续批次开放，当前不产生任何访问变化）。

**升级注意**：`pkg/seeder` 的 `builtinRolePermissionCodes()` 会在启动时幂等地把上述码写入
`role_permissions`（只增不删、按受管权限集替换）。变更后请重启 backend 以刷新权限缓存

### 1.7 登录/刷新响应令牌收敛（2026-09-20，安全加固）
`POST /api/v1/auth/login` 和 `POST /api/v1/auth/refresh`（含遗留 `/api/v1/refresh-token`）
的 JSON 响应不再返回 `accessToken` 和 `refreshToken` 字段，改为仅通过 HttpOnly cookie 下发
（`access_token` 15 分钟，`refresh_token` 7 天）。响应 `data` 仅保留 `user` 上下文。

**影响范围**：
- 前端从 `response.data.accessToken` 读取令牌的代码将失效，必须改为依赖 HttpOnly cookie
  自动携带（浏览器行为，无需手动处理）
- API 集成方若通过 JSON 解析令牌，需改为 cookie 模式或联系后端获取替代方案
- CSRF 保护已启用，写操作需携带 CSRF token（从 `GET /api/v1/csrf-token` 获取）

**升级注意**：此变更为安全加固，防止 XSS 攻击窃取令牌。升级后所有客户端必须适配
cookie 模式，否则将无法完成认证。
（TTL 5 分钟且无失效端点）。升级后建议用 `admin` 与 `technician` 两个账号各取一个写端点
（如 `POST /api/v1/bpmn/process-definitions`）与一个任务端点（`GET /api/v1/bpmn/tasks`）
复验预期：admin 全通、technician 写 403 / 任务 200。

---

### 1.7 权限码词表统一 + 预检映射全量对齐（2026-09-17，权限扩大提示）
批次 2/3 治本批次落地后，**大量此前对普通管理角色不可达的管理面恢复可用**，属于权限扩大，
私有化部署升级后建议复核各角色的实际可达面是否符合最小权限预期。

**权限变化摘要**（DBOnly configured 态，种子收敛式写入，`itsm-init` 重跑即生效）：
- **CMDB 全域恢复可达**：`cmdb_ci*`/`cmdb_cloud_*`/`cloud_*` 等 15 族路由码收敛到既有 `cmdb:*`，
  持有 `cmdb:read/write/delete` 的角色即刻恢复配置项/CI 类型/关系/标签/视图/导入导出/云资源纳管全量访问。
- **admin 能力补齐**：新增 `ticket:{assign,escalate,export}`、`change:{approve,rollback}`、
  `release:{approve,rollback}`、`service_request:approve`、`incident:delete`、`knowledge:delete`、
  `ticket:{create,update}`（此前 admin 缺 ticket:update/create，**更新工单会 403**）。
- **write⇒同义细分动作奇偶补齐**（全角色）：ticket/ticket_category/ticket_tag/ticket_template 的
  write 持有者自动获得 create/update；department write 持有者获得 create/update/delete；
  notification write 持有者获得 create；system write 持有者获得 read。
- **新增码**：`tenant:{read,write}`（授予 admin/sysadmin）。
- **AI 端点预检放宽**：`/ai/chat`、`/ai/triage`、`/ai/rag/search`、`/ai/predictions`、
  `/ai/*/analyze`、`/agent/tools/execute`、`/cmdb/cis/search`、`/tickets/prediction/*`、
  `/sla/monitor*` 等 18 条 POST 端点预检对齐路由声明的 read——持有对应 read 码的角色
  （如 technician/agent 的 ai:read）此前被预检层误拒，现在可用。若需限制 AI 消耗，
  请用限流/配额机制而非 RBAC。
- **预检映射对齐**：`/vendors /surveys /connectors /applications /reports /menus /tenants /cloud`
  等路径的 403「推断失配」全部消除；`/audit-logs` 资源名错（audit_logs→audit）修复。

**升级操作**：无手工步骤，重建 `itsm-init` 镜像并 `up -d` 即可（seeder 收敛式写入会
补齐新码、删除已收敛的旧映射行）。验证：admin 登录后访问 `/cmdb/cis`、`/audit-logs`、
`/tenants` 应 200。

---

### 1.8 列表响应统一为 `{items,total,page,pageSize,totalPages}`（2026-10-02，破坏性）
`common.ListResponse` 此前会在 `items` 之外**再返回一份同数组的领域名别名**（按切片元素类型
反射推断，例如 `tickets`、`incidents`、`changes`、`articles`），并把同一组分页事实再嵌套一个
`pagination` 对象。同一接口因此有两套真相，消费方读到哪一套取决于代码写的先后。现在
`data` 只输出五个平铺键，别名与嵌套 `pagination` 一律删除。

**旧 → 新**：

```jsonc
// 旧（GET /api/v1/changes）
{ "code": 0, "data": {
    "items": [ … ], "changes": [ … ],           // 同一份数组返回两遍
    "total": 42, "page": 1, "pageSize": 10, "totalPages": 5,
    "pagination": { "total": 42, "page": 1, "pageSize": 10, "totalPages": 5, "hasNext": true, "hasPrev": false }
}}

// 新
{ "code": 0, "message": "success", "data": {
    "items": [ … ], "total": 42, "page": 1, "pageSize": 10, "totalPages": 5 }}
```

**集成方必须改的三件事**：
1. 集合一律读 `data.items`；不要再读领域名顶层键，也不要写 `items ?? tickets ?? []` 这类
   多字段 fallback（AGENTS.md 已禁止，现在也没有第二份数据可供 fallback）。
2. 分页元数据只读平铺的 `data.total` / `data.page` / `data.pageSize` / `data.totalPages`；
   `data.pagination` 不再返回。
3. 请求分页参数只发 `page` 与 `pageSize`。本次同时把事件域读侧从 `size` 改成 `pageSize`
   （`GET /api/v1/incidents`、`GET /api/v1/incidents/alerts/active`），继续发 `size` 会被忽略并
   回退默认 10 条——`TestList_SizeParamIsNotContract` 锁死了这一点。

**本次已切到标准信封的生产入口**：`GET /api/v1/tickets`、`GET /api/v1/incidents`、
`GET /api/v1/incidents/alerts/active`（补上此前缺失的 `totalPages`）、`GET /api/v1/changes`、
`GET /api/v1/knowledge/articles`、`GET /api/v1/ticket-types`，以及所有走
`common.SuccessWithPagination` / `common.NewListResponse` 的接口。`GET /api/v1/bpmn/process-definitions`、
`GET /api/v1/bpmn/process-instances` 的 `pagination.total` 读取点同步改为 `total`。

**尚未收敛（按棘轮基线登记，不构成本次破坏）**：`dto/*.go` 里 30 个手写 List 结构仍返回领域名
集合键（`roles`、`menus`、`tenants`、`catalogs`、`allocations`、`notifications` 等），9 个 CMDB/服务目录/
通知信封仍用 `size` 代替 `pageSize`，11 个信封仍缺 `page`/`pageSize`/`totalPages` 中的若干键。
清单与收敛方法见 `itsm-backend/tests/contract/list_envelope_ratchet_test.go`——三条双向棘轮会让
新增违规和"收敛后忘记收口"都构建失败，因此这些存量形状只减不增。

**验证**：
```bash
cd itsm-backend && go test ./tests/contract/... -run TestListEnvelope
cd itsm-backend && go test ./handlers/incident/... -run 'TestList_CanonicalEnvelope|TestList_SizeParamIsNotContract'
cd itsm-backend && go test ./handlers/knowledge/... -run TestListArticles_CanonicalEnvelope
```

### 1.9 会话真相统一到后端（2026-10-02，破坏性：续签与登出语义）

三处对外行为变化，API 集成方与自研客户端必须适配：

1. **`POST /api/v1/auth/logout` 不再要求认证凭证。** 此前它挂在鉴权中间件之后，access token
   过期（15 分钟）后必然 401，浏览器留下 7 天的 `refresh_token` cookie 被自动续签，登出形同失效。
   现在无条件清除两类 cookie 并吊销请求中携带的 access/refresh token；吊销存储不可用时返回
   HTTP 503 / 业务码 5003（`会话凭证已清除，但服务端吊销未完成`），重复登出幂等返回 200。
2. **refresh token 改为单次使用（含未配置 Redis 的部署）。** 每次
   `POST /api/v1/auth/refresh` 原子认领旧凭证并下发新凭证，重放旧值返回 401 / 业务码 2001。
   旧版本只有配置了 Redis 才生效，`REDIS_HOST` 为空时黑名单检查被静默跳过，同一枚 refresh token
   可无限重放。客户端必须持久化**新签发的 cookie**而不是继续复用旧值；多副本部署若要吊销状态
   跨副本共享，必须配置 `REDIS_HOST`（未配置时启动日志会显式告警，吊销仅覆盖处理该请求的副本）。
3. **改密/停用/降权现在真正吊销存量 refresh token。** 此前该路径调用从未被装配构造的
   `TokenBlacklistService`，属于死代码；`MinIssuedAt` 的 TTL 也只有 1 小时，短于 7 天 refresh
   生命周期。现在 TTL 为 8 天且刷新链路会消费该约束。

**新增端点**：`GET /api/v1/auth/session` → `{user, tenants, expiresIn}`，前端唯一的会话真相来源；
`POST /api/v1/auth/login` 与 refresh 响应新增 `expiresIn`（服务端时钟的 access token 剩余秒数）。
令牌值仍只在 HttpOnly cookie 中，响应体不返回。

**验证**：
```bash
cd itsm-backend && go test ./router/... -run TestSetupRoutes_\(AuthCookieOnlyResponses\|SessionTruthAndLogout\)
cd itsm-backend && go test ./middleware/... -run 'TokenRevocation|InvalidateUserTokens'
```

**前端（同批改动）**：登录态的唯一来源改为 `GET /api/v1/auth/session`（`src/lib/api/session-api.ts`），
以下本地推断入口已删除，自研页面若曾复用需改为读会话端点：

| 删除 | 原用途 |
| --- | --- |
| JS 写入的 `auth-token` 标记 cookie 与 `token-storage.isAuthenticated()` | 用「JS 能看见的 cookie 存在」代替后端结论 |
| `AuthService.setTokens/getAccessToken/getRefreshToken/getToken/clearTokens` | httpOnly 下恒为 null 的凭证读写 helper |
| 废弃客户端 `authApi.refreshToken()/validateToken()` 与 legacy `/api/v1/refresh-token` 前端调用 | 第二套续签与探活 |
| `lib/auth/jwt-decoder.ts`、`components/layout/RouteGuard.tsx`、`components/providers/Providers.tsx` | 按 JWT 形状判定登录；挂在永不为真的 `getToken()` 上的守卫 |
| 登录请求与登录页的 `rememberMe` | 后端从不读该字段，勾选框不改变服务端窗口 |
| `useAuthStore` 的 `token` 字段与 `notificationWS.connect(userId, token)` 的 token 形参 | httpOnly 下 JS 从不持有凭证；通知页曾按 `user?.id && token` 给 WebSocket 设门禁，那个 `token` 恒为 `undefined`，连接因此静默失败 |

`auth-storage` 的持久化改为显式 `merge`：只恢复 `currentTenant`，旧版本写入的 `user`/`isAuthenticated`/`token`
不再被浅合并复活。自研代码若曾读 `useAuthStore.getState().token`，改为直接发起请求（凭证由浏览器 cookie
携带）或读会话端点。

续签改由后端 `expiresIn` 驱动并**强制单飞**：refresh token 单次可用，并行续签会让后到的请求拿旧凭证
认领失败，把有效会话判定为过期。登出请求带 `keepalive`，调用方随后整页跳转也不会取消吊销请求；
服务端吊销失败不再沉默——本地状态清空，同时在控制台留下 `revoked=false` 的原因。

### 1.10 通知列表信封与查询参数收敛（2026-10-03，破坏性）

§1.8 登记为债务的 `notifications` 集合键在通知域落地，两个列表端点各自只有一个真相：

- `GET /api/v1/notifications`：`data` 从 `{notifications,total,page,size}` 改为
  `{items,total,page,pageSize,totalPages}`（该端点实测真的做 `Count` + `Offset/Limit`，
  所以补齐三键而不是降级）。查询参数只认 `page`/`pageSize`/`type`/`read`；此前的
  `size`、`is_read` 不再被读取，`pageSize` 越界或缺省回落到 20（上限 100），`page`
  缺省或非法回落到 1。`userId`/`tenantId` 改为只来自认证上下文，请求里自报的同名
  查询参数不再参与绑定。
- `GET /api/v1/tickets/{id}/notifications`：集合键 `notifications` → `items`，形状保持
  诚实的 `{items,total}`（服务层无 `Offset/Limit`，按 §「不分页的列表」不得伪造分页键）。

```jsonc
// 旧（GET /api/v1/notifications）
{ "code": 0, "data": { "notifications": [ … ], "total": 42, "page": 1, "size": 20 } }

// 新
{ "code": 0, "message": "success", "data": {
    "items": [ … ], "total": 42, "page": 1, "pageSize": 20, "totalPages": 3 } }
```

**集成方必须改的三件事**：读 `data.items` 而非 `data.notifications`；请求分页发
`pageSize` 而非 `size`、已读过滤发 `read` 而非 `is_read`；不要再尝试用查询参数
`userId`/`tenantId` 指定他人（此前该参数会被绑定，现在忽略——通知只会返回认证用户自己的）。

### 1.11 变更列表分页夹紧与风险等级参数名单一化（2026-10-03，破坏性）

`GET /api/v1/changes` 此前用裸 `strconv.Atoi` 读查询参数并忽略错误，值原样传进 Ent 的
`Offset/Limit`，而响应的分页元数据在 `SuccessWithPagination` 里另走一遍
`ValidatePagination`——同一个非法入参在 SQL 侧和声明侧有两个答案。属于 §1.10 之前同一批
未修的缺陷类。现在 HTTP 入口统一走 `common.GetPaginationFromQuery`，与通知、变更 PIR
列表共用同一套夹紧规则。

| 查询入参 | 旧行为 | 新行为 |
| --- | --- | --- |
| `pageSize` 缺省或非法 | 默认 10 | **默认 20** |
| `pageSize=0` | SQL 不加 `LIMIT`，**整表返回**，同时响应写 `pageSize:10` | 夹紧为默认页长 20，响应与行数一致 |
| `page=0` / 负数 | SQL 收到负 `OFFSET`（Postgres 报错） | 回落第 1 页 |
| `pageSize=5000` | SQL 用 5000、响应声明 100（两套夹紧） | 回落默认页长 20（`GetPaginationFromQuery` 只采纳 `(0,100]`，**不是夹到 100**） |
| `risk_level=high` | 生效 | **不再读取**，只认 `riskLevel` |

`risk_level` 的移除不是因为有人用它——实测前端从未发送过该名字（`change-api.ts` 一直发
`riskLevel`）——而是「先读 snake_case、空则读 camelCase」属于 AGENTS.md 禁止的多字段兼容，
保留会让两套参数名长期共存且无法判定哪套是契约。

列表排序同时补了 `ID` 并列键：`created_at` 非唯一，同一秒创建的变更在页边界的归属此前不确定。

**集成方必须改的两件事**：
1. 需要整表或大页时显式发 `pageSize`（上限 100），不要依赖 `pageSize=0`「取全部」——
   该写法此前会返回整个租户的变更表，现在返回 20 条。
2. 风险等级过滤只发 `riskLevel`。同时注意 `type`、`priority` 两个查询参数后端**从不识别**
   （静默忽略，前端表单和 mock 却在按它们过滤）；该缺口已登记为待收敛债务，不要当成可用契约。

**验证**：
```bash
cd itsm-backend && go test ./router/ -run TestChangeListRoute
cd itsm-frontend && npx jest --runTestsByPath src/lib/api/__tests__/change-api.test.ts
```

### 1.12 问题列表信封、分页夹紧与查询参数收敛（2026-10-03，破坏性）

`GET /api/v1/problems` 此前有**三套**页长规则同时生效：handler 把绑定到的原值直接下传，
repository 自己按 `page<1→1、size<1→10、size>200→200` 截断，响应末尾再手写一遍
`page<1→1、pageSize<1→10` 和一个没有上限的除法，把未夹紧的原值回显出去。与 §1.10、
§1.11 是同一个缺陷类，但这里的后果是**静默丢数据**而不是多取：205 条数据配 `pageSize=250`
时 SQL 只返回 200 条，响应却声明 `pageSize:250、totalPages:1`——按响应声明翻页的调用方翻完
第 1 页就停，第 201~205 条在任何一页都拿不到。现在与通知、变更列表共用
`common.GetPaginationFromQuery` 单点夹紧。

| 项目 | 旧行为 | 新行为 |
| --- | --- | --- |
| 响应集合键 | `data.problems` | **`data.items`**（标准五键信封 `{items,total,page,pageSize,totalPages}`） |
| `pageSize` 缺省或非法 | 声明侧默认 10 | **默认 20** |
| `pageSize=0` | 走 repository 的 `size<1→10`，与声明侧 10 恰好一致但无保证 | 夹紧为默认页长 20，SQL 与响应同源 |
| `page=0` / 负数 | SQL 侧与响应侧各自兜到第 1 页（同一规则两处兜底，谁先改谁分叉） | 由 HTTP 入口单点回落第 1 页 |
| `pageSize=300` | SQL 截断为 200、响应声明 300（两个真相） | 回落默认页长 20（只采纳 `(0,100]`，**不是夹到 100**） |
| `sortBy`/`sortOrder`/`dateFrom`/`dateTo` | DTO 声明，但 handler 与 repository 从不读取 | **从请求 DTO 删除**，未识别参数一律忽略 |

排序固定为 `created_at DESC, id ASC`：`created_at` 非唯一列，此前同一秒创建的问题在页边界的
归属不确定，补 `ID` 兜底成全序。

**集成方必须改的两件事**：
1. 读列表用 `data.items`，不要再读 `data.problems`；需要整表或大页时显式发 `pageSize`
   （上限 100），`pageSize=0` 与越界值现在都表示「用默认页长」而不是「取全部」。
2. 删除对 `sortBy`/`sortOrder`/`dateFrom`/`dateTo` 的依赖。这四个参数此前就不生效，任何按
   它们排序或按时间过滤的集成逻辑本来已经是错的，只是没有报错。

**验证**：
```bash
cd itsm-backend && go test ./router/ -run TestProblemListRouteEnvelopeAndPagination
cd itsm-frontend && npx jest --runTestsByPath src/lib/api/__tests__/problem-api.test.ts
```

### 1.13 服务请求列表信封与分页夹紧收敛（2026-10-03，破坏性）

`GET /api/v1/service-requests`、`GET /api/v1/service-requests/me` 与
`GET /api/v1/service-requests/approvals/pending` 原先有**三套**页长规则同时生效：请求 DTO 的
`binding:"omitempty,min=1,max=100"`、handler 里手写的 `Page==0→1 / PageSize==0→10`、
`handlers/service_request/repository_impl.go` 私有的 `page<1→1、PageSize<1→10、>100→100`；
响应末尾再手拼一遍 `map[string]interface{}` 和 `(total+pageSize-1)/pageSize`。
前端 `src/lib/api/service-request-api.ts` 声明的响应形状是**第四套**
`{requests,total,page,size}`，靠 `normalizeList` 的 `raw.requests || raw.items || []`、
`raw.size || raw.pageSize || requests.length` 猜后端到底返回什么，`total` 缺失时静默变成
「当前页长度」。后端 JSON 键名这次**没有变化**（两个 handler 本来就手拼 `items/total/page/
pageSize/totalPages`），变化的是夹紧归属、默认页长与越界值的 HTTP 结果。

| 项目 | 旧行为 | 新行为 |
| --- | --- | --- |
| 缺省 `pageSize` | handler 私有默认 **10**，`totalPages` 按 10 算 | **20**（`common.GetPaginationFromQuery`） |
| `pageSize=0` | 绑定 `min=1` 先失败 → **HTTP 400 / code 1001** | **HTTP 200 / code 0**，回落默认页长 20，且不退化成不加 `LIMIT` |
| `pageSize=5000` | 绑定 `max=100` 失败 → **HTTP 400 / code 1001** | **HTTP 200 / code 0**，回落 **20**（只采纳 `(0,100]`，**不是夹到 100**），SQL 与声明同源 |
| `page=0` / `page=-1` | 绑定 `min=1` 失败 → **HTTP 400 / code 1001** | 由 HTTP 入口单点回落第 1 页，负 `OFFSET` 不出现 |
| 分页夹紧归属 | DTO binding + handler + repository 三处 | HTTP 入口 `common.GetPaginationFromQuery` 单点；repository 保留一道 `common.ValidatePagination` 只服务**非 HTTP 调用方** |
| `size`/`limit`/`sortBy` | DTO 从未声明，前端 `normalizeList` 却按 `size` 优先读 | 前端只读 `items/total/page/pageSize/totalPages`，别名读取全部删除 |
| `userId` | 旧 handler 读 `req.UserID`（该字段无 `form` tag，实测从不生效） | 从请求 DTO 删除；操作者身份只取认证上下文，`/me` 由路径或 `scope=me` 判定 |
| `status`（待审批收件箱） | 绑定但从不参与查询 | **收件箱不再绑定任何查询过滤**，条件只由审批记录的 pending 与认证上下文决定 |
| 排序 | `created_at DESC`（非唯一列，同秒入库的请求单在页边界归属不确定） | `created_at DESC, id ASC` |

**集成方必须改的两件事**：
1. 按「缺省即 20 条」核对分页预期；`pageSize` 越界或为 0 不再返回 400/1001，而是
   **HTTP 200 + code 0 + 页长 20**，把 400 当成「参数非法」信号来处理的那段逻辑需要重看。
   想要大页请显式发 `pageSize`（上限 100）；越界值现在表示「用默认页长」，不表示「取全部」。
2. 前端调用方删除对 `requests` / `size` 的读取。`src/types/biz/service-request.ts`（第三份
   服务请求实体声明，含 `ServiceRequestListResponse{requests,total,page,size}`）已随本批删除，
   唯一类型来源是 `src/lib/api/service-request-api.ts`。

**验证**：
```bash
cd itsm-backend && go test ./router/ -run TestServiceRequestListRouteEnvelopeAndPagination
cd itsm-frontend && npx jest --runTestsByPath src/lib/api/__tests__/service-request-api.test.ts src/lib/api/__tests__/service-catalog-api.test.ts
```

### 1.14 CMDB 列表信封、页长单一所有者与 `size` 别名移除（2026-10-03，破坏性）

受影响端点（`/api/v1/configuration-items/*` 兼容别名同批生效，两者是同一 handler）：

| 端点 | 集合键 | 信封来源 DTO |
| --- | --- | --- |
| `GET /api/v1/cmdb/cis` | `items`（未变） | `dto.CIListResponse` |
| `GET /api/v1/cmdb/ci-types` | `items`（未变） | `dto.CITypeListResponse` |
| `GET /api/v1/cmdb/tags` | `items`（未变） | `dto.CITagListResponse` |
| `GET /api/v1/cmdb/cis/{id}/history` | `items`（未变） | `dto.CIHistoryListResponse` |
| `GET /api/v1/cmdb/views` | `items`（未变） | `dto.ListResponse[CISavedView]` |
| `GET /api/v1/cmdb/import` | `items`（未变） | `dto.ListResponse[ImportCIResult]` |
| `GET /api/v1/cmdb/export` | `items`（未变） | `dto.ListResponse[ExportCIResult]` |

这 7 个端点**实测都真的分页**（`Count` + `Offset/Limit`），响应却只回 `{items,total,page,size}`：
没有 `totalPages`，调用方无法核对是否还有下一页，把当前页当成该租户的全部 CI / CI 类型 / 历史。
`size` 同时是请求侧的分页别名（`dto.ListCIRequest` 的 `form:"size"`）。JSON 键名变化只有
`size`→`pageSize` 与新增 `totalPages`，`items` 从未改过名。

| 项目 | 旧行为 | 新行为 |
| --- | --- | --- |
| 响应分页键 | `page` + `size`，无 `totalPages` | `page` + `pageSize` + `totalPages`（`common.NewPaginationResponse` 单点算出） |
| 请求页长键 | `size`（`pageSize` 不被读取） | **只有 `pageSize`**，`size`/`limit`/`offset` 一律不参与分页决策 |
| `GET /cmdb/cis` 越界页长 | `binding:"min=1,max=200"` → **HTTP 400 / code 1001**（`size=0` 因 `omitempty` 绕过校验，`Limit(0)` 在 Ent 等于不加 LIMIT，**返回整表**） | **HTTP 200 / code 0**，回落默认页长 20 |
| 其余 6 个端点越界页长 | handler 用裸 `strconv.Atoi`，**完全不夹紧**：`size=300` 原样下传取 300 条；`size=abc` 解析失败变 0 → `Limit(0)` **返回整表** | 统一 `common.GetPaginationFromQuery`：缺省 1/20，只采纳 `(0,100]`，越界回落 **20** |
| 默认页长 | 各处 `DefaultQuery("size","20")`，无单一所有者 | 20（平台值） |
| `include_public`（`/cmdb/views`） | 查询参数 `include_public` | **`includePublic`**（camelCase 契约；旧名实测只有 swagger 提到，前端与测试零调用） |
| CI 列表排序 | 无 `sortBy` 时**完全没有 `ORDER BY`**，翻页顺序由数据库返回顺序决定，同一条可能重复或漏出 | 固定 `created_at DESC, id ASC`；类型/标签/历史/视图/导入导出同样补 `id` 并列键 |
| CI 导出记录数 | 任务内 `PageSize: 10000` 一次性下传，被服务层静默夹成 **20 条** | 按 `MaxPageSize` 逐页读到 10000 上限，导出范围与用户勾选一致 |
| `GET /cmdb/ontology` 的 `ciTypes` | 索要 `pageSize=500`（把「要整表」藏在越界页长里），超过 500 个类型静默截断 | 逐页读全该租户活跃类型 |

**集成方必须改的三件事**：
1. 读响应的地方把 `data.size` 改成 `data.pageSize`，并可直接使用新增的 `data.totalPages`。
2. 请求侧删除 `size`，改发 `pageSize`。想要大页必须显式发 `pageSize`（上限 100）；
   **越界值现在意味着「用默认页长 20」，不再意味着「取全部」**，也不会再返回 400/1001。
   原先依赖 `size=500`/`size=10000` 一次取全量的调用方会静默只拿 20 条，必须改成翻页读取
   （前端已提供 `CMDBApi.getAllCIs(params, maxRecords)` / `getCITypes()` 作为参考实现）。
3. `/cmdb/views` 的 `include_public` 改 `includePublic`。

**验证**：
```bash
cd itsm-backend && go test ./router/ -run TestCMDBListRoutesEnvelopeAndPagination
cd itsm-frontend && npx jest --runTestsByPath src/lib/api/__tests__/cmdb-api.test.ts src/lib/api/__tests__/cmdb-relationship.test.ts
```

### 1.15 服务目录列表信封与 `size` 别名移除（2026-10-03，破坏性）

受影响端点（4 个 URL 共用同一个 `Handler.List`，`/search` 共用 `Handler.Search`）：

| 端点 | 集合键 | 信封来源 DTO |
| --- | --- | --- |
| `GET /api/v1/service-catalog` | `items`（原 `catalogs`） | `dto.ServiceCatalogListResponse` |
| `GET /api/v1/service-catalogs` | `items`（原 `catalogs`） | `dto.ServiceCatalogListResponse` |
| `GET /api/v1/service-catalog-services` | `items`（原 `catalogs`） | `dto.ServiceCatalogListResponse` |
| `GET /api/v1/service-catalogs/search` | `items`（原 `catalogs`） | `dto.ServiceCatalogListResponse` |

这是列表信封棘轮里**最后一条 `size` 别名基线**，删除后 `envelopeAliasBaseline` 为空集。
四个服务目录列表端点实测都做 `Count` + `Offset/Limit` 真分页，响应却只回
`{catalogs,total,page,size}`：领域名集合键 + `size` 别名 + 没有 `totalPages`。
页长同时有 4 个所有者（实测互不一致）：

| 项目 | 旧行为（120 条种子实测） | 新行为 |
| --- | --- | --- |
| 响应集合键 | `catalogs` | **`items`** |
| 响应分页键 | `page` + `size`，无 `totalPages` | `page` + `pageSize` + `totalPages`（`common.NewPaginationResponse` 单点算出） |
| 请求页长键 | 只认 `size`（`dto.GetServiceCatalogsRequest` 的 `form:"size"`） | **只有 `pageSize`**，`size` 完全不参与分页决策 |
| `?size=1000` | 通过 `binding:"max=1000"`，再被 handler 静默夹成 **100 条** | HTTP 200 / code 0，回落默认页长 **20** |
| `?size=1001` | `binding` 拒绝 → **业务 code 1001 参数错误** | HTTP 200 / code 0，回落默认页长 **20** |
| 缺省页长 | `Handler.List` 10、`Service.List` 10、`Service.Search` 20，三处各写一遍 | 20（平台值，单点） |
| `GET /service-catalogs/search` 翻页 | `Page`/`Size` 写死 `1`/`20`，**第二页永远拿不到数据** | 与 `List` 共用同一入口所有者，`page`/`pageSize` 真正生效 |
| 空结果 | `var responses []dto.ServiceCatalogResponse` → `"catalogs": null` | `"items": []` |
| 排序 | `created_at DESC`（同秒数据页边界不确定） | `created_at DESC, id ASC` |
| 非 HTTP 调用方零值分页 | `Offset(0)+Limit(0)`，Ent 的 `Limit(0)` 等于不加 LIMIT → **整表读出** | `EntRepository.List/Search` 用 `common.ValidatePagination` 兜底（缺省 10） |

**集成方必须改的三件事**：
1. 读响应的地方把 `data.catalogs` 改成 `data.items`、`data.size` 改成 `data.pageSize`，并可直接使用新增的 `data.totalPages`。
2. 请求侧删除 `size`，改发 `pageSize`（上限 100）。**越界值现在意味着「用默认页长 20」，
   不再意味着「取全部」，也不会再返回 1001**；原先发 `size=1000` 想一次取全的调用方
   （旧实现其实只拿到 100 条）必须改成翻页读取。前端已提供
   `ServiceCatalogApi.getAllServices(params, maxRecords)`，`exportCatalog` 已改为翻页取全并在
   超过 5000 条时显式报错，而不是静默导出半截 CSV。
3. 关键词搜索走 `GET /api/v1/service-catalogs/search?q=`（现在支持 `page`/`pageSize`）。
   列表端点仍不接受 `search`/`q`，前端 `getServices({search})` 只做当前页过滤并如实回显
   后端 `total`，服务端 search 属于账本 E4-24。

**验证**：
```bash
cd itsm-backend && go test ./router/ -run TestServiceCatalogListRoutesEnvelopeAndPagination
cd itsm-backend && go test ./handlers/service_catalog/ ./tests/contract/
cd itsm-frontend && npx jest --runTestsByPath src/lib/api/__tests__/service-catalog-api.test.ts
```

### 1.16 资产/许可证列表信封收敛与第三个页长所有者删除（2026-10-04，破坏性）

| 端点 | 旧响应 | 新响应 |
| --- | --- | --- |
| `GET /api/v1/assets` | `{total, assets, page, pageSize, totalPages}` | `{items, total, page, pageSize, totalPages}` |
| `GET /api/v1/licenses` | `{total, licenses}`（只有两键，无分页回显） | `{items, total, page, pageSize, totalPages}` |

这两个端点原先有**三套**页长真相同时生效，且 `licenses` 那条会静默读整表：

| 项目 | 旧行为 | 新行为 |
| --- | --- | --- |
| `assets` 缺省页长 | handler `DefaultQuery("pageSize","10")` → **10**，服务层再判 `<1 或 >100 → 20` | **20**（`common.GetPaginationFromQuery` 单点） |
| `assets ?pageSize=150` | handler 自称允许到 200 并放行，服务层判 `>100` 静默改成 **20** | HTTP 200 / code 0，回落默认页长 **20**（只采纳 `(0,100]`） |
| `assets ?pageSize=201` / `?page=abc` | handler 手写 `strconv.Atoi` 失败 → **HTTP 400 / code 4000** | HTTP 200 / code 0，回落 1/20，不再用 400 表达「参数写错」 |
| `licenses ?page=abc` | handler 用 `page, _ := strconv.Atoi(...)` **吞掉错误**传 0；服务层条件是 `if page > 0 && pageSize > 0` 才加 `Offset/Limit` → 条件为假，**不带 `LIMIT` 把该租户许可证整表读出** | 无条件分页，非法页码回落 1，页长回落 20 |
| `licenses` 非 HTTP 调用方 | 传 0/0 即等价于「不加 LIMIT」 | `common.ValidatePagination` 兜底（缺省 1/10） |
| 排序 | `created_at DESC`（非唯一列，同秒数据页边界归属不确定） | `created_at DESC, id ASC` |
| 空结果 | `"assets": null` / `"licenses": null` | `"items": []` |

同一批删除三条**零引用死声明**（只被棘轮基线和自身测试引用，不是 HTTP 契约的一部分）：
`dto.ListParticipantsResponse` 与其元素类型 `dto.ArticleParticipantResponse`（知识文章参与者：
没有注册路由、没有 service 方法、前端无调用方），以及泛型 `dto.MSPReportListResponse[T]`
（活的 MSP 报表信封是别的结构体）。按 E4-3 口径直接删除而非改名保留。

**集成方必须改的两件事**：
1. 把 `data.assets` / `data.licenses` 改成 `data.items`，`licenses` 端点现在开始回显
   `page`/`pageSize`/`totalPages`，可以直接用它判断是否还有下一页。
2. 原先依赖「`pageSize` 越大取得越多」或「非法参数返回 400」的调用方需要重看：越界与非法值
   现在都是 HTTP 200 + code 0 + 默认页长 20，想取全量必须翻页。
   前端 `AssetList`/`LicenseList` 已改为直接读五键信封，并删掉 `|| []`、`|| 0` 兜底
   （`total: 0` 是合法值，兜底会把「无数据」与「请求失败」混为一谈）。

**验证**：
```bash
cd itsm-backend && go test ./router/ -run "TestAssetAndLicenseListRoutesEnvelopeAndPagination|TestAssetListDTOKeys"
cd itsm-backend && go test ./service/ -run TestAsset && go test ./tests/contract/
cd itsm-frontend && npx jest --runTestsByPath src/lib/api/__tests__/asset-api.test.ts
```

### 1.17 工单规则与附件三个列表的集合键改为 `items`（2026-10-04，破坏性）

| 端点 | 旧响应 | 新响应 |
| --- | --- | --- |
| `GET /api/v1/tickets/assignment-rules` | `{rules, total}` | `{items, total}` |
| `GET /api/v1/tickets/automation-rules` | `{rules, total}` | `{items, total}` |
| `GET /api/v1/tickets/{id}/attachments` | `{attachments, total}` | `{items, total}` |

这三个端点实测**不分页**：service 整表取回（`Where(tenant_id)` + `All(ctx)`，无 `Count`、无
`Offset/Limit`），handler 里 `Total: len(items)`。因此本批**只**收敛集合键，保留诚实的两键形状，
**没有**补 `page`/`pageSize`/`totalPages`——给不存在的分页协议补键等于用响应伪造契约
（AGENTS「能力状态与失败语义」，`docs/api-reference.md`「不分页的列表」）。

其他行为不变：排序仍是规则 `priority DESC, created_at DESC`、附件 `created_at DESC`；
查询参数仍然一个都没有（发送 `page`/`pageSize` 不报错也不生效）；空结果一直是 `[]`
（service 用 `make(..., 0, len)`）。权限与租户边界不变：规则列表要 `system_config:read`，
附件列表要 `ticket:read` 且调用者须是工单相关方或管理角色，跨租户工单回 404/`4004`。

**同一批删除两条并行声明**（`GET /api/v1/tickets/{id}/attachments` 此前有**三份**前端声明）：
`TicketApi.getTicketAttachments()`（声明 `{attachments,...}`，收敛后必然恒错，零生产调用方）与
`ticketService.getTicketAttachments()`（声明返回**裸数组** `TicketAttachment[]`，后端从不这样返回，
零调用方）。唯一真相是 `TicketAttachmentApi.listAttachments()`。按 E4-3 口径删除而非改名保留。

**集成方必须改的一件事**：把 `data.rules` / `data.attachments` 改成 `data.items`。
如果此前用 `pageSize` 想少取一点，注意这三个端点后端不做分页，返回的是该租户/该工单的全量。

**验证**：
```bash
cd itsm-backend && go test ./router/ -run "TestTicketRuleAndAttachmentListRoutesEnvelope|TestTicketAttachmentDownloadRoute"
cd itsm-backend && go test ./tests/contract/ -run TestListEnvelope
cd itsm-frontend && npx jest --runTestsByPath src/lib/api/__tests__/ticket-attachment-api.test.ts \
  src/lib/api/__tests__/ticket-assignment-api.test.ts src/lib/api/__tests__/ticket-automation-rule-api.test.ts
```

### 1.18 工单抄送两个列表的集合键改为 `items`，姓名键是 `fullName`（2026-10-04，破坏性）

| 端点 | 旧响应 | 新响应 |
| --- | --- | --- |
| `GET /api/v1/tickets/cc/my` | `{records, total}` | `{items, total}` |
| `GET /api/v1/tickets/{id}/cc` | `{records, total}` | `{items, total}` |

两个端点实测**不分页**（`service/ticket_workflow_service.go:339/351` 都是
`Where(tenant_id)` + `All(ctx)`、`Total=len(records)`），所以同样只收敛集合键，
保留诚实的两键形状，**不补** `page`/`pageSize`/`totalPages`。

**同时修一处从未生效的字段读取**：`item.user` / `item.addedBy` 是后端
`dto.WorkflowUserInfo`，姓名键一直是 `fullName`，**从未发出 `name`**。前端类型和
「我的抄送」页面读的是 `user.name`，因此这两列在所有历史版本里都落到 `username`。
本次把前端类型改为复用 `WorkflowUserInfo`，页面改读 `fullName`。
集成方若也按 `user.name` 取姓名，需要同步改为 `user.fullName`。

其他行为变化只有一处：两条列表的排序从 `added_at DESC` 改为
`added_at DESC, id ASC`。此前同一时刻抄送多人时顺序由数据库随意决定，现在是确定的
（自增 id 升序），重复请求不会漂。

权限与租户边界不变：两端都要 `workflow:read`，`cc/my` 只返回收件人为当前用户的记录，
`{id}/cc` 需要调用者是工单申请人/受理人/审批人/被抄送人或管理角色。**已知缺陷**：跨租户
探测 `{id}/cc` 时 service 返回的是 `NotFoundCode`，但 handler 用 `common.FailWithErr`
透传，实测固定成 HTTP 500 + `5001`（把「工单不存在」伪装成内部错误）。这与全站 286 处
`common.Fail(..., err.Error())` 一起登记为 E4-29，等 E4-5 错误分类收敛统一处理；
本次未改语义，只保证零泄漏。

**同一批删除一处死声明**：`src/types/ticket-workflow.ts` 的 `TicketCC` 接口零消费方，
且缺 `ticketNumber/title/status/priority` 四个字段（不是后端形状），按 E4-3 口径删除而
不是改名保留。唯一真相是 `src/lib/api/ticket-api.ts` 的 `TicketCCRecord`。

**验证**：
```bash
cd itsm-backend && go test ./router/ -run TestTicketCCListRoutesEnvelope
cd itsm-backend && go test ./tests/contract/ -run TestListEnvelope
cd itsm-frontend && npx jest --runTestsByPath src/lib/api/__tests__/ticket-api.test.ts
```

### 1.19 分配推荐列表的集合键改为 `items`，item 字段名与后端 DTO 对齐（2026-10-04，破坏性）

| 端点 | 旧响应 | 新响应 |
| --- | --- | --- |
| `GET /api/v1/tickets/assign-recommendations/{id}` | `{recommendations, total}` | `{items, total}` |

该端点实测**不分页**：`service/ticket_assignment_smart_service.go:116` 把租户内全部可用
用户排序后整表返回，handler 写 `Total=len(items)`，因此只收敛集合键并保留诚实的两键，
**不补** `page`/`pageSize`/`totalPages`。

item 的字段一直是后端 `dto.AssignmentRecommendation` 的形状，本次未改：
`{userId, username, name, email, score, reason, workload, skills?, categories?}`。
前端 `src/lib/api/ticket-assignment-api.ts` 此前的类型是**凭空发明**的
`userName/userEmail/userAvatar/factors{skillMatch,workload,historySuccess,availability}`，
后端从未发出任何一个键，消费方按它取值只会拿到 `undefined`；现已逐字段对齐后端 DTO。

**同一批删掉三处自我冗余的兜底**（同文件）：`normalizeRule` 里四处
`x ?? x`、`testRule` 请求体里两处 `data.ruleId ?? data.ruleId`，以及
`normalizeAutoAssign` 给 `assignmentType` 编造的 `'smart'` 默认值。后端实测只发
`auto` / `rule` / `ticket_type_rule` / `manual`（`service/ticket_assignment_service.go:110/138/435`、
`service/ticket_assignment_smart_service.go:112/239`），`'smart'` 是不存在的取值；
`AutoAssignResponse.assignmentType` 的联合类型已改为这四个真实值。

**已知缺陷（本片未改语义）**：跨租户工单推荐实测是 HTTP 500 + `5001`（service 返回
`ticket not found` 后被 `common.FailWithErr` 固定映射成内部错误，`common/response.go:183`），
语义应为 404 + `4004`；与全站 286 处 `common.Fail(..., err.Error())` 一并登记 E4-29，
等 E4-5 错误分类收敛统一裁定。测试已锁定「失败响应绝不携带 `items` 载荷、不泄漏对方
租户用户名」这一半。另有一处待裁：`assign-recommendations/{id}` 与 `{id}/auto-assign`
在前端**零生产调用方**（只有 API client 自身与它的单测），是否退役或补 UI 交 E5 裁决。

**验证**：
```bash
cd itsm-backend && go test ./router/ -run TestTicketAssignRecommendationsRouteEnvelope
cd itsm-backend && go test ./tests/contract/ -run TestListEnvelope
cd itsm-frontend && npx jest --runTestsByPath src/lib/api/__tests__/ticket-assignment-api.test.ts
```

### 1.20 业务拒绝不再伪装成服务故障：错误分类收敛到单一分类器（2026-10-04，破坏性）

本节只改**响应语义**，不改任何字段名、集合键或分页键。

**旧行为**：`common.FailWithErr`、`common.RespondError` 与 `ErrorHandler` 中间件各自持有
一套错误→状态的映射，其中 `FailWithErr` 无条件写 `Fail(c, 5001, publicMsg)`，也就是
HTTP **500**：service 层明确返回的 `common.BusinessError(NotFoundCode)`、`ForbiddenCode`、
`ConflictCode` 业务码在 handler 边界被整条丢弃。结果是「工单不存在」「你没权限看」
「版本冲突」在客户端、前端拦截器和监控里全部长成服务端故障。

**新行为**：`code ⇄ HTTP status` 只有一张登记表（`common/response.go` 的
`codeStatusPairs`），错误分类只有一个入口（`common.classifyError`，经 `errors.As` 识别
`AppError`/`BusinessError`/`VersionConflictError`），发响应只有一个落点（`common.writeClassified`）。
`Fail`、`FailWithData`、`FailWithErr`、`RespondError`、`ErrorHandler` 全部读这三件东西。

调用方会观察到的变化：

| 场景 | 旧响应 | 新响应 |
| --- | --- | --- |
| service 返回 `NotFoundCode` 业务错误 | `500` / `5001` | `404` / `4004` |
| service 返回 `ForbiddenCode` 业务错误 | `500` / `5001` | `403` / `2003` |
| service 返回 `ConflictCode` 业务错误 | `500` / `5001` | `409` / `4090` |
| service 返回 `UnprocessableEntityCode` | `500` / `5001` | `422` / `4220` |
| `AppError{HTTPStatus: 503}`（依赖未接线/不可用） | `500` / `5001` | `503` / `5003` |
| `VersionConflictError`（乐观锁冲突） | `409` / `4090`，`data` 为空 | `409` / `4090`，`data` 为 `{resourceId, currentVersion, serverVersion}` |
| 驱动/SQL/provider 原始错误（非业务错误） | `500` / `5001` + 安全文案 | 不变：仍 `500` / `5001` |

**已在本片锁定精确 status 的真实入口**（其余 292 处 `FailWithErr` 调用点无需改动即继承
正确映射，因为收敛发生在 helper 内部而不是逐个 handler）：

- `POST /api/v1/tickets/workflow/accept`：工单不存在/跨租户 → `404` / `4004`
- `GET /api/v1/tickets/cc/my`、`GET /api/v1/tickets/:id/cc`：跨租户 → `404` / `4004`；
  同租户但非发起人/受理人/审批人/抄送人 → `403` / `2003`
- `POST /api/v1/tickets/:id/auto-assign`、`GET /api/v1/tickets/assign-recommendations/:id`：
  工单不存在与跨租户返回**同一个** `404` / `4004`，探测方无法据此确认工单存在于别的租户
  （这修正了 §1.19 末尾登记的「已知缺陷」）

**不变的部分**（避免误判成更大范围的重构）：

- 公共文案的所有权仍按入口点区分：`FailWithErr` 继续用 handler 传入的 `publicMsg`
  （领域错误消息可能是英文，直接透出会破坏中文界面文案）；`RespondError` 透出领域消息。
- `Fail`/`FailWithData` 对未登记业务码仍然回落 HTTP 200，新码必须显式登记，不靠 default 蒙混。
- 响应信封结构 `{code, message, data}` 未变；`data` 只在版本冲突这一种情况下新增载荷。

**集成方需要检查的**：任何把「HTTP 500」当作「该端点服务端坏了」来告警或兜底的客户端，
现在会收到 404/403/409/422/503。按 HTTP 语义分流的逻辑（4xx 不重试、5xx 才重试）在
本片之后才真正成立；此前把用户探测记成服务端故障的告警面板需要重新设阈值。

**防新增机制**：`itsm-backend/tests/contract/error_leak_ratchet_test.go` 冻结了
「把 `err.Error()` 当公共消息写进响应」的存量面（2026-10-04 实测 **421 处 / 37 个文件**，
§1.21 已把该基线收敛到 418 处 / 36 个文件，
前三名占近半数：`handlers/cmdb/production_service.go` 73、`handlers/bpmn/workflow.go` 67、
`handlers/notification/handler.go` 29）。计数上升即红；下降也必须先把基线改小并写进
CHANGELOG，不允许悄悄少几处却没人知道。重新采集：
`cd itsm-backend && ERROR_LEAK_RATCHET_DUMP=1 go test ./tests/contract/ -run TestErrorLeakRatchet -v`。

**验证**：
```bash
cd itsm-backend && go test ./common/ -run 'TestFailWithErr|TestRespondError|TestFail_Unauthorized|TestFailWithData'
cd itsm-backend && go test ./handlers/ticket_workflow/ -run TestHandler_AcceptTicket
cd itsm-backend && go test ./router/ -run 'TestTicketCCListRoutesEnvelope|TestTicketRuleAttachmentListRoutes'
cd itsm-backend && go test ./tests/contract/ -run TestErrorLeakRatchet
```

### 1.21 工单关联查询端点：跨租户读取通道关闭带来的响应变更（2026-10-04）

**受影响端点**（三条，均为 `itsm-backend/router/ticket_routes.go` 注册、前端 `ticket-relations-api.ts` 之外的真实入口）：

- `GET /api/v1/tickets/:id/relations`
- `GET /api/v1/tickets/:id/relations/stats`
- `GET /api/v1/tickets/:id/configuration-items`

**变更前实际行为。** `service/ticketassociationservice.go` 定位工单只用
`Where(ticket.ID(ticketID))`，没有任何租户谓词；`getChildrenTree` 进一步用
`Where(ticket.ParentTicketID(ticketID))` 做**全表扫描**。也就是说，只要另一租户的工单把
`parent_ticket_id` 指向本租户的工单 ID（该列是普通 int，没有跨租户外键约束保证），子工单的
`title`、`description`、`priority`、`status`、`assignedTo` 就会经由 `buildTicketResponse`
出现在本租户的响应里；`related_tickets` 自关联 M2M 与 `configuration_items` 边是同一形态的
第二、第三条读取通道。同时三条 handler 用 `common.Fail(c, common.InternalErrorCode,
err.Error())` 回应 service 错误，把「工单不存在」和「Ent 内部错误」一起写成 HTTP 500 /
业务码 5001，并把原始错误串透出。

**变更后行为。**

| 场景 | 变更前 | 变更后 |
| --- | --- | --- |
| 工单属于当前租户 | 200 / 0 | 200 / 0（不变） |
| 工单属于当前租户、无关联 | `{"childrenTree":null,"parentChain":null,"relatedTickets":[]}` | 三个集合都是 `[]` |
| 工单不存在 | 500 / 5001 + 原始 Ent 文本 | 404 / 4004 `工单不存在` |
| 工单属于其他租户 | 200 / 0 + **对方工单内容** | 404 / 4004，且响应体与「不存在」**逐字节相同** |
| `:id` 非法 | 400 / 1001 `invalid ticket id` | 400 / 1001 `无效的工单ID` |
| 缺少租户上下文 | 按无租户读取执行 | 401 / 2001（认证上下文解析失败即拒绝） |

逐字节相同是刻意的：如果跨租户返回 403 而不存在返回 404，调用方就能用状态码差异枚举其他
租户的工单 ID。回归测试把这条写成了 `assert.Equal(t, string(nfBody), string(body))`，不是
只比较状态码。

**集成方需要检查的**：

1. 任何依赖「工单不存在返回 500」的兜底或告警必须改判 404；这类请求现在根本不是服务端故障。
2. 任何此前从 `/relations` 拿到过跨租户子工单的部署，说明存在**脏数据**（`parent_ticket_id`
   跨租户指向）。修复后这些行不再出现在响应里，但库里仍然错着；清理属于存量数据修复，需按
   「停用不删、先给引用计数」另行约定，本片没有改动任何数据。
3. 父链遍历新增 64 层上限与环检测，超深/成环的存量数据不再导致无限递归或长时间请求。
4. `data: []` / 全 0 统计并不总是「确实没有关联」：handler 里还有一条 `else` 分支在关联服务
   未装配时返回假成功空结果，`stats` 有三个键恒为 0。已在 `docs/api-reference.md` 如实申报，
   收敛排期记为 E4-35b，不要把它当成可用能力。

**删掉的公共方法**（避免有人继续以为它们可用）：`GetTicketWithAssociations`、`GetTicketHierarchy`
与 `TicketHierarchy` 类型，全仓库零调用方，属于把跨租户读取通道固化下来的死门面。

**防新增机制**：本片把 `router/ticket_routes.go` 的 3 处 `common.Fail(c, InternalErrorCode,
err.Error())` 泄漏点改为 `common.RespondError`，使 `tests/contract/error_leak_ratchet_test.go`
的基线从 §1.20 记录的 421 处 / 37 个文件收敛到 **418 处 / 36 个文件**（该文件键被删除）。
这是棘轮第一次向下收敛——它本来在计数下降时也会红，必须同批把基线改小并写进文档，
不允许「悄悄少了几处」。
新增回归：`itsm-backend/router/ticket_relations_tenant_scope_route_test.go`（5 叶，打在
`SetupRoutes` 真实注册上）+ `service/ticketassociationservice_test.go` 的
`TestTicketAssociationService_RejectsForeignTenantTicketReads`。负证明实测（HEAD 实现 + 本片
新夹具，用 `git worktree` 在 HEAD 上单独跑）：5 叶里 4 叶转红——同租户正例拿到对方子工单、
跨租户三端点 200 且响应含 `PROBE-*` 探针行、不存在工单 500/`5001`、空关联实测
`{"childrenTree":null,"parentChain":null,"relatedTickets":[]}`；只有「非法 ID 400/`1001`」
锁的是既有行为因此常绿。修复后 5 叶全绿。

**验证**：
```bash
cd itsm-backend && go test ./service/ -run TestTicketAssociationService
cd itsm-backend && go test ./router/ -run 'TestTicketAssociationRoutes|TestTicketRelationsRoutesTenantScope'
cd itsm-backend && go test ./tests/contract/ -run TestErrorLeakRatchet
```

### 1.22 云账号/云服务/云资源只保留 `/api/v1/cmdb/cloud-*` 一套表面（2026-10-04，破坏性）

**删除的端点**（15 条，`itsm-backend/router/cloud_routes.go` 整个文件、`itsm-backend/handlers/cloud/`
包与 `itsm-backend/service/cloud_service.go` 一并删除）：

- `GET|POST /api/v1/cloud/accounts`、`GET|PUT|DELETE /api/v1/cloud/accounts/:id`
- `GET|POST /api/v1/cloud/services`、`GET|PUT|DELETE /api/v1/cloud/services/:id`
- `GET|POST /api/v1/cloud/resources`、`GET|PUT|DELETE /api/v1/cloud/resources/:id`

**为什么删。** 这 15 条与 `router/cmdb_routes.go` 里已注册的 `/api/v1/cmdb/cloud-accounts`、
`/api/v1/cmdb/cloud-services`、`/api/v1/cmdb/cloud-resources`（同样 15 条、同一组
`RequirePermission("cmdb", …)`）覆盖的是**同一个用例**，却各有独立的 handler、独立的 service、
独立的仓储查询与独立的 DTO。AGENTS.md 规定「一个用例只能有一个业务规则所有者」，两套并存
意味着同一个云资源列表在两条路径上有不同的租户口径、页长口径与错误口径，而调用方无从知道
自己在用哪一套。实测引用计数：前端 `src/` 对 `/api/v1/cloud/*` **零调用**（`CMDBApi` 自始只用
`/api/v1/cmdb/cloud-*`），`service.NewCloudService` 的构造点只有 `internal/bootstrap` 里那一条
`CloudHandler` 装配；因此删除的是无人使用的第二套实现，不是能力。

**迁移方式**（绝大多数调用只需换 URL 前缀）：

| 旧 | 新 |
| --- | --- |
| `GET /api/v1/cloud/accounts` | `GET /api/v1/cmdb/cloud-accounts` |
| `GET/PUT/DELETE /api/v1/cloud/accounts/:id` | `…/api/v1/cmdb/cloud-accounts/:id` |
| `GET /api/v1/cloud/services` | `GET /api/v1/cmdb/cloud-services` |
| `GET/PUT/DELETE /api/v1/cloud/services/:id` | `…/api/v1/cmdb/cloud-services/:id` |
| `GET /api/v1/cloud/resources` | `GET /api/v1/cmdb/cloud-resources` |
| `GET/PUT/DELETE /api/v1/cloud/resources/:id` | `…/api/v1/cmdb/cloud-resources/:id` |

请求体的 camelCase 字段名在两套表面上一致（`provider`/`accountId`/`accountName`/
`credentialRef`/`regionWhitelist`/`isActive`；云服务为 `serviceCode`/`serviceName`/
`resourceTypeCode`/`resourceTypeName`/`attributeSchema`/`parentId` 等），因此写入侧不需要改字段。

**响应侧的实际变化**（活表面自身被本片修掉的真缺陷，按端点列出）：

| 场景 | 变更前 | 变更后 |
| --- | --- | --- |
| `GET /cmdb/cloud-resources` 信封 | `{items,total,page,size}`，`q.All(ctx)` 整表读取、无 `Count`、无排序 | `{items,total,page,pageSize,totalPages}`，`Count` + `updated_at DESC, id ASC` |
| `GET /cmdb/cloud-resources` 页长 | `strconv.Atoi` 原值下传：`pageSize=0` → Ent 不加 LIMIT 返回整表，`page=-1` → 负 OFFSET，`abc` → 静默当 0 | `cmdbPagination` 单一所有者：缺省 1/20，越界或非数字回落 20 |
| `GET /cmdb/cloud-resources` 过滤 | `service_id`（snake_case）与 `serviceId` 同时接受；`accountId` 是无人读取的幽灵参数 | 只认 `serviceId`/`cloudAccountId`；`serviceId=abc` 返回 400 / code 1001 |
| `GET /cmdb/cloud-accounts`、`GET /cmdb/cloud-services` | 返回 `{items,total}`，但被前端当成可分页列表用 `Array.isArray ? … : items ?? data` 猜测形状 | 仍是 `{items,total}` 两键，并在文档里写明**不分页**（这两个端点是 CI 表单/云资源页的选择器数据源，整份返回）；前端的形状猜测已删除 |
| 三个列表的租户 | `c.GetInt("tenant_id")`：缺上下文返回 **0**，于是去查「租户 0」的数据 | `handlerctx.ResolveTenantID`：缺上下文 401、MSP 越权 403，fail closed |
| 三个列表的错误 | `common.InternalError(… + err.Error())` 把底层串透出 | `common.RespondError` / `common.ParamErrorWithErr`，原始串只进日志 |
| 云账号响应凭据 | 已只外露 `hasCredential` | 不变，且守卫搬进路由级契约测试（响应体断言不含 `credentialRef` 与密钥明文） |

**需要检查的集成方**：

1. 外部脚本/Webhook 若曾调用 `/api/v1/cloud/*`，现在得到 **404**（该组路由不再注册），请改前缀。
2. 若曾用 `?size=200` 或 `?limit=200` 一次性拉全云资源：`size`/`limit`/`offset` 都不参与分页，
   越界页长回落 20。需要整份数据请按页翻到底（前端参考实现：`CMDBApi.getAllCloudResources
   (params, maxRecords)`、`useAllCloudResourcesQuery`）。
3. 若曾用 `?service_id=3` 过滤云资源：别名已删除，请改 `serviceId=3`；否则该条件被忽略并返回
   该租户全部资源（而不是报错），这是移除别名后唯一的行为差异。
4. 写入侧一处**校验强度差异**需如实说明：被删表面在 `provider` 上带
   `oneof=aliyun tencent huawei aws azure onprem`，活表面的 `dto.CloudAccountRequest` /
   `dto.CloudServiceRequest` 只有 `required`。迁移到活表面后枚举校验变弱了，已登记为台账
   E4-20b 遗留项。**该差异已在 §1.23 补齐**（写入与查询两侧现在都认这六个规范值），
   因此原本合法的别名写入现在会变成 400，请按 §1.23 的口径核对存量数据与调用方。

**ACL/预检同步**：`middleware/rbac_precheck_gen.go`（`go run ./cmd/authz-gen` 重新生成，diff 为
纯删除 15 条）与手工维护的 `middleware/precheck_fallback.go`（删除 7 条 `/api/v1/cloud*` 兜底项，
`TestRoutePrecheckAlignment` 不会报告死兜底项，必须手删）一并收敛；`docs/acl-manifest.yaml` 与
`itsm-backend/docs/swagger.{json,yaml}` 已重新生成，不再声明这 15 条。

**防新增机制**：`itsm-backend/router/cmdb_cloud_list_route_test.go` 打在
`SetupRoutes` → `SetupCMDBRoutes` → `RequirePermission("cmdb", …)` 的真实注册上，解码目标为
测试本地 wire 结构（不引用 `dto`，因此修复前也能编译，证明的是运行时行为）。除信封/页长/别名/
租户断言外还锁了两条容易被忽略的路径：租户 B 用 `provider=aliyun` 过滤必须得到 `[]` 而不是跨
租户命中租户 A 的资源（`provider` 走云账号边），以及旧 `/api/v1/cloud/{accounts,services,
resources}` 三路径必须真实 404。
`tests/contract/error_leak_ratchet_test.go` 基线因此从 **418 处 / 36 个文件**收敛到
**415 处 / 36 个文件**（`handlers/cmdb/handler.go` 5 → 2）。
**负证明**：HEAD 实现 + 本片新夹具（`git worktree` 单独跑）修复前转红的正是这些断言——默认页长
返回全部 25 条（整表读取）、`page=-1` 得到负偏移页、`service_id` 别名仍然生效、云资源响应缺
`pageSize`/`totalPages` 键、旧路径 200 而非 404；修复后全绿。

**验证**：
```bash
cd itsm-backend && go test ./router/ -run 'TestCMDBCloud'
cd itsm-backend && go test ./handlers/cmdb/ ./dto/ ./middleware/ ./tests/contract/
cd itsm-frontend && npm run type-check && npm run lint:antd
cd itsm-frontend && npx jest src/lib/api/__tests__/cmdb-api.test.ts src/lib/__tests__/api-contract.test.ts
```

### 1.23 `/api/v1/cmdb/cloud-*` 补齐租户 fail-closed、404 语义与 provider 枚举（2026-10-04，破坏性）

§1.22 把云表面收敛成一套之后，活表面自身还留着三类问题；本片按台账 E4-20b/E4-20c 收口，
以下变更对**已在调用 `/api/v1/cmdb/cloud-*` 的集成方**是可见的。

**行为变更**（逐条实测，变更前取值来自 `HEAD` 的实现）：

| 场景 | 变更前 | 变更后 |
| --- | --- | --- |
| `provider` 写入（`POST`/`PUT` 云账号、云服务、云资源） | 只有 `required`，`alibaba`/`qcloud`/`private` 这类别名照样 200 落库，到发现阶段才表现为「没有适配器」 | `required,oneof=aliyun tencent huawei aws azure onprem`，别名一律 400 / code `1001`（绑定失败，公共文案 `Invalid request body`） |
| `provider` 查询（三个列表） | 无校验，拼错即静默返回空列表 | `omitempty,oneof=…`，省略=不过滤，别名 400 / code `1001` |
| `GET …/{id}` 命中他租户行 | `ent: *_not found` 未分类 → 500 / code `5001` + 「操作失败」 | 404 / code `4004`，文案按资源固定（`cloud service not found` 等） |
| `DELETE …/{id}` 命中 0 行 | 仓储只返回 `error`，0 行也是 `nil` → **200 报删除成功**，对方的行原封不动 | 返回受影响行数，0 行 → 404 / `4004` |
| `PUT …/{id}` 命中他租户行 | `UpdateOneID` 的 `ErrNotFound` 未分类 → 500 / `5001` | 404 / `4004`，且已实测对方的行保持原值 |
| 云资源写入引用他租户的 `cloudAccountId`/`serviceId` | 只按 ID 写入，不做归属校验（跨租户关系注入） | 各自返回 404 / `4004`；账号与服务厂商矛盾返回 400 / `4000` |
| CMDB 其余读取端点（17 处） | `c.GetInt("tenant_id")`，缺上下文退化为「租户 0」查询 | 全部改 `handlerctx.ResolveTenantID`，缺上下文 401 / `2001` fail closed |
| `GET /api/v1/cmdb/capabilities` 缺租户 | 该域自定义 401 / `2002`「缺少租户认证上下文」 | 与其他 CMDB 端点一致：401 / `2001`「租户信息缺失/租户上下文缺失」 |
| CMDB handler 的错误映射 | 域内私有 `failCMDBError` 用 `switch appErr.Code` 复刻一份「领域错误 → 状态码 + 文案」，是 §1.20 单一分类器之外的第二套真相 | 删除该函数，15 条云/发现端点统一走 `common.RespondError`；`errorLeakBaseline` 中 `handlers/cmdb/handler.go` 由 2 清零，棘轮基线 **415 处 / 36 文件 → 413 处 / 35 文件** |
| Swagger | 15 条活路由零覆盖（注解原本只写在已删除的 `handlers/cloud` 上） | 15 条全部有 `@Router`/`@Success`/`@Failure` 与响应模型；`docs/swagger.{json,yaml,go}` 重生成后 157→163 paths、216→231 operations、新增 11 个 definition、删除 0 个 |

**需要检查的集成方**：

1. 若曾用别名 `provider`（`alibaba`、`alicloud`、`qcloud`、`huaweicloud`、`tencentcloud`、`amazon`、
   `private`）写入或过滤，请改为六个规范值，否则现在是 400。别名只在
   `service/cloud.NormalizeProvider` 的适配器边界归一化，不再是 API 取值。
2. 存量数据库里若有别名厂商名，读取路径不受影响（查询不带 `provider` 过滤时仍返回该行），
   但**再次保存**会被拒绝。是否需要一次性数据订正请单独拍板；本片不动存量数据。
3. 若集成方曾把「跨租户 500」或「删除返回 200」当作轮询/幂等依据，需要改成按 404 处理。
   跨租户与真实不存在现在是同一份 404 报文，无法再据此区分。
4. 前端 `CMDBApi.getCloudServices('alibaba')` 这类调用（此前只存在于测试夹具）现在会得到 400，
   夹具已同步为 `aliyun`。

**未收口项（本片只登记，不改）**：`ListCloudAccounts`/`ListCloudServices` 仍是无上限整表读取，
「选择器端点」要不要资源上限或改真分页需产品拍板；`GET /api/v1/cmdb/discovery/sources`
返回裸数组（无信封键）；绑定失败的公共文案在仓库里仍是 `Invalid request body` 与 `请求参数错误` 两套并存。

**已收口（破坏性，需调用方跟进）**：`GET /api/v1/cmdb/discovery/results` 的过滤参数
`job_id` 改名为 `jobId`（平台 camelCase 规则），响应从裸数组改为分页信封
`{items,total,page,pageSize}`（与同域 `ListDiscoveryJobs` 同口径），新增真分页
（`page` 默认 1、`pageSize` 默认 20 上限 100）。唯一生产消费方 itsm-cli 已同批同步源码与 dist；
自研脚本若仍传 `job_id` 会退化为「不过滤列出本租户全部差异」，须改传 `jobId`。

**验证**：
```bash
cd itsm-backend && go test ./router/ -run 'TestCMDBCloud'
cd itsm-backend && go test ./handlers/cmdb/ ./dto/ ./tests/contract/ -count=1
cd itsm-frontend && npm run type-check && npm run lint:antd
cd itsm-frontend && npx jest src/lib/api/__tests__/cmdb-api.test.ts
```

契约测试：`router/cmdb_cloud_authz_route_test.go`（新增，打在真实 `SetupRoutes` +
`RequirePermission("cmdb", …)` + `TenantMiddleware` 上）。缺租户上下文那一组断言的是**链路级**
401/`2001`——`middleware.TenantMiddleware` 先于任何 handler 中止，因此 handler 内的
`ResolveTenantID` 分支在路由级不可达，该分支由 `handlers/cmdb` 的单元测试覆盖，
本片不用它伪造「回归」。

### 1.24 事件列表与活跃告警的页长规则收敛到 `common` 单一所有者（2026-10-04，破坏性）

台账 E4-9b。`GET /api/v1/incidents` 和 `GET /api/v1/incidents/alerts/active` 此前各自解析
`page`/`pageSize`，与平台规则（`common.GetPaginationFromQuery`：缺省 1/20，只采纳 `(0,100]`，
越界或非数字**回落缺省页长**而非夹到上限）不一致。

**行为变更**（变更前取值来自 `HEAD` 的实现，逐例实测）：

| 请求 | 变更前 | 变更后 |
| --- | --- | --- |
| `GET /api/v1/incidents`（不带分页参数） | 10 条 | 20 条（平台缺省） |
| `pageSize=abc` / `0` / 负数 | `strconv.Atoi` 的错误被丢弃 ⇒ `Limit(0)`，Ent 在该分支**不加 `LIMIT`** ⇒ 整租户表一次返回（实测 105 条种子全量返回，响应还回显 `pageSize:0`） | 回落 20，且响应回显的就是实际采纳值 |
| `pageSize=500` | 不设上限，SQL 真去取 500 条 | 回落 20 |
| `page=0` / `page=-5` | 算出负 `OFFSET`；SQLite 当 0 吞掉，**Postgres 按规范报 `OFFSET must not be negative` ⇒ 500** | 回落第 1 页 |
| `GET /api/v1/incidents/alerts/active`（不带分页参数） | 10 条（handler 与 service **各写一份** `1/10/100` 字面量，同一规则两处真相） | 20 条，两层都只读 `common` 的常量 |
| `…alerts/active?pageSize=5000` | 夹到 100（handler 侧夹紧，service 侧再夹一次） | 回落 20（平台语义） |

`docs/api-reference.md` 事件段原先写的「默认 10，上限 200」与两份实现都不符（代码里从未出现
200 这个上限），已按实测改写；swagger 注解的 `default(10)` 同批改为 `default(1)` /
`default(20)`，`docs/swagger.{go,json,yaml}` 已在同一提交重生成。

**需要检查的集成方**：

1. 依赖「不传 `pageSize` 就是 10 条」的调用方现在会拿到 20 条。要固定页长请显式传 `pageSize`。
2. 若曾用 `pageSize` 传一个足够大的值来「一次拉完」，该写法现在失效（回落到 20）；
   请改为按 `page` 翻页，页长上限是 100。
3. 非数字页长在旧实现里是整表读取通道，修复后同一请求只返回 20 条。若之前有集成方在
   依赖这个错误行为做全量导出，需要改成分页拉取。

**未收口项（本片只登记，不改）**：`common.GetPaginationFromQuery`（越界回落 20，26 个非测试调用点）
与 `common.ValidatePagination`（越界夹到 100，19 个调用点）仍是两套夹紧语义，归一要一次性核对
全部既有端点与前端分页预期，属独立批次；`handlers/`/`controller/` 内仍有 11 处自建
`DefaultQuery("pageSize", <字面量>)`（分布在 8 个文件），本片新建了双向棘轮
`tests/contract/page_size_owner_ratchet_test.go` 把它们钉在基线内、新增即红，按域逐片收敛。

**验证**：
```bash
cd itsm-backend && go test ./handlers/incident/ -run 'TestList_|TestActiveAlerts_' -count=1
cd itsm-backend && go test ./tests/contract/ -run 'TestPageSizeSingleOwnerRatchet' -count=1
cd itsm-frontend && npm run type-check && npm run test:unit -- --runTestsByPath src/lib/__tests__/api-contract.test.ts
```

回归形态说明：`handlers/incident/list_pagination_contract_test.go`（7 例）锁缺省页长、整表读取
通道、非数字/零/负值回落、100 边界与回显一致性；`handlers/incident/alert_pagination_route_test.go`
（1 例 6 子例）打在真实 `IncidentHandler` + 真实 `IncidentAlertingService` 装配上（本域路由未走
`router.SetupRoutes`，夹具自行注册该路径并注入租户上下文，因此证明的是 handler+service 两层
只剩一套规则，不是路由级装配）。**负证明**：把 `handlers/incident/handler.go` 与
`service/incident_alerting_service.go` 还原到 `HEAD` 后，10 条断言转红（最直观一条是
`should have 20 item(s), but has 105`）；另有 3 例修复前后皆绿，锁的是既有正确行为。
前端 `incident-api.ts` 同批删除对信封键的 `?? ` 猜测与自算 `totalPages`，改为直接透传
`PaginationResponse<Incident>`，因此后端缺省页长的变化会立刻在契约测试里可见，而不是被前端兜底掩盖。

### 1.25 `GET /api/v1/ai/audit-logs` 的页长与信封收敛（2026-10-04，破坏性）

AI 审计日志端点的页长规则原先有三处真相，且响应信封只有四键：

| 输入 | 修复前实测 | 修复后 |
|:---|:---|:---|
| 不带 `pageSize` | handler 缺省 20、service 缺省也是 20（巧合一致） | 20（`common.DefaultPageSize`） |
| `pageSize=150` | 落在 service 自建的 `auditMaxPageSize=200` 上界内 ⇒ 一次返回 130 条并回显 `pageSize:150` | 20（平台只采纳 `(0,100]`） |
| `pageSize=300` | service 把越界值改回 20，**信封却回显 300** ⇒ 客户端按 300 条/页去翻页 | 20，且回显 20 |
| `pageSize=abc` / `0` | handler 回落 20 | 20 |
| `page=-3` / `abc` | handler 回落 1 | 1 |
| 响应 `data` 键 | `{items,total,page,pageSize}`（无 `totalPages`） | `{items,total,page,pageSize,totalPages}` |
| 缺租户上下文 | 200 长度之外还出现**拼接的两个 JSON 文档**：`{"code":2001,…}{"code":2002,"message":"未授权访问"}` | 单个 401/`2001` 文档 |

最后一条不是分页问题而是响应完整性问题：`handlerctx.ResolveTenantID` 在拒绝时已经写过一份
401 并终止请求（`middleware.AbortIfTenantError` 必然写响应），handler 紧接着又 `common.Fail` 写第二份。
`net/http` 只会把第二份的 status 记成 superfluous WriteHeader，**两份 JSON 字节都会发给客户端**，
任何严格 JSON 解析都会失败。本批把这一处（`handlers/ai/handler.go:620`）的重复写删掉；
同一形态在全仓 `handlers/` 修复后仍剩 **24 处 / 6 个文件**（`ticket_type` 10、`ai` 4、`operations` 4、
`ticket_rating` 3、`timer` 3、`skill` 1），登记为台账 E4-46 交后续统一收敛，本批未动。

**集成检查**：

1. 依赖 `pageSize` 传大值「一次拉完」的调用失效（现回落 20），需改为按 `page` 翻页，上限 100。
2. 直接解析 `data` 四键的客户端需接受新增的 `totalPages`；集合键名 `items` 未变。
3. 非 HTTP 调用方（`service.AITelemetryService.ListAuditLogs`）的页长语义随之改变：`pageSize>100`
   现在是**夹到 100**（`common.ValidatePagination`），而不是旧实现的「>200 才回落 20、
   (100,200] 照原值执行」。

**验证**：
```bash
cd itsm-backend && go test ./tests/contract/ -run TestAIAuditLogs -count=1
cd itsm-frontend && npm run type-check && npx jest src/lib/api/__tests__/ai-api.test.ts
```

回归形态说明：`tests/contract/ai_audit_logs_envelope_test.go` 8 例（回显一例覆盖 `pageSize=5000`、
`pageSize=abc`、`pageSize=0`、`page=-3` 四组输入）打在按 `router/ai_routes.go:37` 与
`internal/bootstrap/app.go:944` 复现的注册与装配上（`RequirePermission` 不在信封契约范围内，夹具自行注入租户上下文），
锁五键精确集合、缺省页长 20、越界页长无法越过平台边界、回显等于实际采纳值、第二页余数、
租户收敛、缺租户只写一份响应、空结果序列化 `[]`。**负证明**：在 HEAD 的独立工作区里跑同一份夹具
（只拷入本批新增测试，实现全部是修复前形态），8 例中 **7 例转红**，实测报文分别是
`should have 20 item(s), but has 130`（`pageSize=150` 整段读出）、回显 `pageSize` 为 `150`/`5000`
（信封声明与真实读取分家）、`data` 键集合缺 `totalPages`（含空结果一例），以及缺租户响应体
`{"code":2001,"message":"租户上下文缺失"}{"code":2002,"message":"未授权访问"}` 解析失败
（`invalid character '{' after top-level value`）；唯一修复前后皆绿的一例锁的是既有的租户收敛行为。
前端 `AIAuditLogsResponse` 同批改为复用平台 `PaginationResponse<AIAuditEntry>`，
`ai/audit/page.tsx` 删掉 `res.items ?? []`、`res.page || page`、`res.total ?? 0` 三处兜底。

### 1.26 BPMN 审计日志与流程实例列表的页长收敛（2026-10-04，破坏性）

`GET /api/v1/bpmn/dashboard/audit-logs`、`GET /api/v1/bpmn/monitoring/audit-logs` 与
`GET /api/v1/bpmn/monitoring/instances/status` 的页长原先有两套 HTTP 解析加两套 service 规则，
其中 service 的分页分支是条件式的（`if req.Page > 0 && req.PageSize > 0 { Offset/Limit }`），
条件不成立时**整条 `LIMIT`/`OFFSET` 子句消失**。HEAD 实测（单租户 25 条种子）：

| 输入 | 修复前实测 | 修复后 |
|:---|:---|:---|
| 不带 `page`/`pageSize` | dashboard 20（`==0` 补默认）、monitoring 20 | 20（`common.DefaultPageSize`） |
| `pageSize=150` / `5000` | 按原值进 `LIMIT`，25 条一次返回；信封却由 `common.SuccessWithList` 内的另一套夹紧回显 `pageSize:100`、`totalPages:1` | 20，且回显 20 |
| `pageSize=-5` | dashboard 只判 `==0`，负值原样下传 ⇒ 分页分支不成立 ⇒ **该租户审计整表返回**（实测 25 条） | 20 |
| `pageSize=abc` | dashboard 回落 20；monitoring 的 `DefaultQuery` + 丢弃 `Atoi` 错误得到 **0** ⇒ 同样整表返回 | 20 |
| `page=abc`（`pageSize=10`） | dashboard 解析失败即保留缺省、回落第 1 页；monitoring 的 `DefaultQuery` + 丢弃错误得到 **0** ⇒ 分页分支不成立 ⇒ 整表返回 25 条 | 第 1 页、10 条 |
| `page=-3`（`pageSize=10`） | dashboard 只补 `==0`，负页码原样下传 ⇒ 分页分支不成立 ⇒ 整表返回 25 条 | 第 1 页、10 条 |
| 非 HTTP 调用方传零值 | `ListProcessInstancesStatus` 自建缺省 1/20 且**无上界**；审计查询走「条件不成立即不分页」 | `common.ValidatePagination`（`page<=0→1`、`pageSize<=0→20`、`>100→100`），任何取值都带 `LIMIT` |

**集成检查**：

1. 用 `pageSize=5000` 之类越界值表达「一次拉完」的调用现在拿到 20 条，需按 `page` 翻页（上限 100）。
2. 依赖「不传分页参数即返回全部」的调用行为改变：过去是整表读取，现在返回第 1 页 20 条，
   需要全量请显式逐页读取或走导出类端点。
3. 三个端点的响应键集合本就已是标准五键（`items,total,page,pageSize,totalPages`），未改名；
   变化只在 `page`/`pageSize`/`totalPages` 的**取值**与 `items` 的行数。

**验证**：
```bash
cd itsm-backend && go test ./handlers/bpmn/ -count=1
```

回归形态说明：`handlers/bpmn/audit_pagination_contract_test.go`（6 例）打在
`DashboardHandler.RegisterRoutes` + `MonitoringHandler.RegisterRoutes` 的真实注册上，锁默认页长 20、
越界与非法页长一律回落且只回 20 条、非法页码回落第 1 页、末页余数如实 5 条、
越界页长下租户 2 仍只见自己的 3 条，以及回显页长等于实际进入 `LIMIT` 的值。
**负证明**：在 HEAD 的独立工作区只拷入这两份测试文件（实现全是修复前形态）跑同一夹具，
6 例转红 3 例，实测报文为 `should have 20 item(s), but has 25`（`pageSize=abc/-5/150/5000`、
`page=abc&pageSize=10`、`page=-3&pageSize=10` 各自的整表读数）与
`expected: 20 / actual: 100`（`pageSize` 回显）、`expected: 2 / actual: 1`（`totalPages`）；
修复前后皆绿的 3 例锁的是既有默认页长、末页余数与租户收敛行为。

同批实测登记而未改的三项（台账 **E4-48**，已于次日收口，见 §1.29）：dashboard 与 monitoring 的 `audit-logs`
是同一用例的两套 HTTP 表面（后者委托到同一个 `BPMNAuditService.QueryAuditLogs`）；
两条路由注册时都没有 `RequirePermission`，只做认证与租户范围收敛；
`dashboard.go` 直接序列化 Ent 模型，响应项的键是 `process_instance_key`、`activity_id`、
`tenant_id` 这类 snake_case 且把租户 ID 本身发给前端（违反 camelCase 与 DTO 规则）。
本批只收页长，未触碰表面归属、鉴权声明与 DTO 序列化。

### 1.27 `handlerctx.Resolve*` 拒绝后不再补写第二份响应（2026-10-04）

E4-45 在 `GET /api/v1/ai/audit-logs` 上实测到一个响应完整性缺陷：
`handlerctx.ResolveTenantID(c)` 失败时委托 `middleware.AbortIfTenantError`
（`middleware/msp_tenant_resolver.go`），后者对 401/403/500 三种情形都**已写体并 abort**；
但 handler 形如：

```go
tenantID, ok := handlerctx.ResolveTenantID(c)
if !ok {
    common.Fail(c, common.UnauthorizedCode, "未授权访问")
    return
}
```

实际上是**两次写响应**——`common.Fail` 写第二份 `{code:2002,...}` 拼接在已写体之后，
客户端按 `{code,message,data}` 严格解析时报 `invalid character '{' after top-level value`。

成功路径完全正常，所以此前从未被报成 bug——但任何按平台信封解析的集成方在这 24 个端点的
**鉴权失败路径**上都会拿到无法解析的响应。

**变更范围**（24 处 / 6 文件，仅删除双写，不改文案、不改 status、不改业务规则）：

| 文件 | 删除的 `!ok` 写响应行 |
|:---|:---|
| `itsm-backend/handlers/ticket_type/handler.go` | 9 |
| `itsm-backend/handlers/ai/handler.go` | 4 |
| `itsm-backend/handlers/operations/handler.go` | 4 |
| `itsm-backend/handlers/ticket_rating/handler.go` | 3 |
| `itsm-backend/handlers/timer/handler.go` | 3 |
| `itsm-backend/handlers/skill/handler.go` | 1 |

全部统一收敛为：

```go
tenantID, ok := handlerctx.ResolveTenantID(c)
if !ok {
    return
}
```

并在 `common/handlerctx/handlerctx.go` 的 `ResolveTenantID` / `RequireTenantID` 函数注释里
写明「失败时 `middleware.AbortIfTenantError` **已写响应并 abort**；调用方在 `!ok` 分支
**禁止**再调用 `common.Fail` / `common.FailWithErr` / `common.ParamError` / `c.JSON` /
`c.AbortWithStatusJSON`，只能 `return`」。

**集成检查**：

1. 任何抓 `*gin.Context` 自渲染的中间件若在 `handlerctx.Resolve*` 之后又读 `c.Writer.Written()`
   来判定「是否写过响应」：现在更可靠——失败时一定 `Written() > 0`，成功时一定为 0。
2. 跨域统一文案（`未授权访问` vs `租户上下文缺失` vs E4-40③ 的 `Invalid request body`/
   `请求参数错误`）是同一类问题，但**本批不动**——只删除双写、不改文案。集成方在
   401/403 路径上仍可能看到两种文案，需等后续单独批次统一。
3. 鉴权失败时实际响应的 HTTP status / 业务 code 全部由 `middleware.AbortIfTenantError` 决定
   （401 / code 2001、403 / code 2003、500 / code 5000），本批不引入新 status / 新 code。

**验证**：

```bash
cd itsm-backend && go test ./tests/contract/ ./common/... ./handlers/... ./service/ -count=1 -run 'HandlerCtx|PageSize|ListEnvelope|AuditLogs|Pagination'
```

回归 `tests/contract/handlerctx_no_double_write_test.go`（双向 AST 棘轮）：
所有 `handlers/*.go` 里 `tenantID, ok := handlerctx.Resolve*` / `userID, ok := handlerctx.Resolve*` /
`tenantID, ok := handlerctx.Require*` 形态的 `!ok` 分支必须只含 `return`、不得包含
`common.Fail` / `common.FailWithErr` / `common.ParamError` / `c.JSON` / `c.AbortWithStatusJSON`
等任何再写响应调用；同时校验 `handlerctx.Resolve*` / `Require*` 自身的契约注释 token
（防止未来给 `Resolve*` 增一个不写响应的返回值时这条注释被悄悄删除）。

**负证明**：把任一文件改回 `common.Fail`（或任何再写响应调用）即红。

**未触碰**（实测登记、本批范围外）：

- `handlers/sla_template/handler.go:32-34` 仍以 `common.Fail(..., AuthFailedCode, ...)` 写第二份（1 处未收口）。
- `handlers/dashboard_handler.go:528-530` 的 `!ok` 分支体不是裸 `return` 而是给本地变量赋空值（按上下文判断是否构成双写，需读全函数后才能定）。

### 1.28 流程实例端点统一以 `processInstanceId`（PI-* 业务键）寻址（2026-10-05，破坏性）

`/api/v1/bpmn/process-instances/:id` 家族此前存在**双寻址键**缺陷：同族六个端点里只有
`GET` 详情把 `:id` 当**数字 Ent 主键**（`strconv.Atoi` 后按 `ID` 查），而
`suspend` / `resume` / `terminate` / `variables` / `approval-history` 与
`monitoring/instances/:instanceId/timeline` 全部按 **PI-* 业务键**（`process_instance_id` 列，
schema 全局唯一）寻址。调用方拿到列表响应里的 `instanceId` 再去打 GET 详情必然 404——
这正是 ga-gate 全链路 E2E（`ticket-type-full-chain.spec.ts` 轮询实例状态至 completed）
连续红的根因。

**变更**：

1. `service.BPMNProcessInstanceService.GetProcessInstance` / `GetProcessInstanceHistory`
   改按 PI 业务键 + 租户谓词查询。**数字 Ent ID 从此不是任何端点的寻址键**，用数字打
   `GET /process-instances/:id` 或 `/:id/approval-history` 返回 404（fail-closed，不再
   猜测调用方意图）。
2. `POST /api/v1/bpmn/process-instances`（启动流程）的响应从直接序列化 Ent 模型改为
   `dto.BPMNProcessInstanceResponse`——响应键从 snake_case（`process_instance_id`）修正为
   camelCase（`instanceId`），与 GET/List 同族契约一致。
3. 前端 `WorkflowApi.getInstances` / `getInstance` / `startWorkflow` 的实例标识只读
   `item.instanceId`（删除 `instanceId || id` 多字段兜底）；审批中心待办的流程实例深链
   从数字 `task.processInstanceId` 改为 `task.processInstanceKey`（PI）。

**集成检查**：

- 任何外部集成若曾依赖「GET 详情可用数字 ID 命中」：改为使用列表/创建响应中的
  `instanceId`（PI 键）。响应 DTO 的 `id` 字段仍是数字 Ent ID，仅作展示与关联用途。
- 解析 `POST /process-instances` 响应的代码需从 snake_case 键改为 camelCase 键。

**验证**：

```bash
cd itsm-backend && go test ./service/ ./handlers/bpmn/ ./tests/contract/ -count=1
```

回归锁：`service/bpmn_process_instance_get_test.go`（PI 命中 / 跨租户拒绝 / **数字 ID
必须 404**）、`service/bpmn_process_instance_history_test.go`（approval-history 同键）。
负证明：把查询改回按 `ID` 即红。

### 1.29 BPMN 流程审计收敛为单一表面 + 权限门 + camelCase DTO（2026-10-05，破坏性）

台账 E4-48（§1.26 同批登记）的收口。此前「流程审计日志读取」同时存在两套已注册 HTTP
表面、两条都没有 `RequirePermission`，dashboard 那条还把 Ent 模型直接序列化给前端：

- `GET /api/v1/bpmn/dashboard/audit-logs`：响应项键为 snake_case（`process_instance_key`、
  `activity_id`、`tenant_id`），并把租户 ID 本身发给前端；
- `GET /api/v1/bpmn/monitoring/audit-logs`：委托到同一个 `BPMNAuditService.QueryAuditLogs`，
  但把行降维成 `resourceType/resourceId` 弱结构；
- 任何已认证且拿到租户上下文的用户都能读全量流程审计；
- 唯一生产消费方 `/workflow/audit` 页面按 camelCase 类型读取，「流程实例/活动/操作人/受理人」
  四列恒空，只能靠 `normalizeAuditLog` 兜底，并额外在查询串里自报 `tenantId`。

**变更**：

1. **唯一表面**是 `GET /api/v1/bpmn/dashboard/audit-logs`（及 `audit-logs/user/:userId`）。
   `GET /api/v1/bpmn/monitoring/audit-logs` 路由、`MonitoringHandler.GetAuditLogs`、
   `BPMNMonitoringService.GetAuditLogs` 与 `AuditLogRequest` 全部删除，调用返回 404。
2. **权限门**：两条 dashboard 审计路由挂 `RequirePermission("bpmn","read")`，
   `rbac_precheck_gen.go` 同批再生成。无 `bpmn:read` 的角色从「任意已认证用户可读」变为
   403 / code 2003；缺认证上下文 fail-closed 401 / code 2001。
3. **DTO**：响应项改为 `dto.ProcessAuditLogResponse`，键集合恰好为 camelCase
   （`processInstanceKey`、`activityId`、`userName`、`assigneeId`、`durationMs` 等 21 键），
   **不再包含 `tenant_id`/`tenantId`**。
4. 死路由 `GET /api/v1/bpmn/dashboard/audit-logs/timeline` 一并删除（注册的参数名与 handler
   读取的 `process_instance_key` 从不匹配，任何调用恒返回 1001，零生产消费方）；
   时间线唯一表面为 `GET /api/v1/bpmn/monitoring/instances/:instanceId/timeline`。
5. 前端 `ProcessAuditLog` 类型删去 `tenantId`，`QueryAuditLogsRequest` 删去 `tenantId?`，
   `getUserActivity` 不再发送 `tenantId` 查询参数；`/workflow/audit` 页面删除
   `normalizeAuditLog` 同键自我复制的兜底与「无 tenantId 就报错」的本地门禁。

**集成检查**：

- 解析 `dashboard/audit-logs` 响应的代码需从 snake_case 键改为 camelCase 键；
  依赖响应中 `tenant_id` 的调用方需改为使用自身认证上下文的租户。
- 调用 `monitoring/audit-logs` 的集成需切换到 `dashboard/audit-logs`（参数集不变：
  `processInstanceId`/`processDefinitionKey`/`action`/`userId`/`activityType`/
  `startTime`/`endTime`/`page`/`pageSize`，时间仍按 `2006-01-02` 日期解析、非法值静默忽略）。
- 以 `msp_viewer` 等非 BPMN 角色轮询审计接口的自动化任务将开始收到 403，需为角色补
  `bpmn:read` 权限或改用有权限的服务账号。

**验证**：

```bash
cd itsm-backend && go test ./handlers/bpmn/ ./service/ ./tests/contract/ ./middleware/ -count=1
```

回归锁：`handlers/bpmn/audit_single_surface_contract_test.go`（重复表面 404 / camelCase
精确键集合且无 tenantId / 权限门 200-403-401 三态）、
`handlers/bpmn/audit_pagination_contract_test.go`（页长与租户收敛，打在真实注册路由上）。

### 1.30 SLA / Skill / 工作台列表页长收敛到单一所有者（2026-10-05，破坏性）

台账 E4-47①–④。`/api/v1/sla/definitions`、`/api/v1/sla/violations`、
`/api/v1/sla/performance`、`/api/v1/sla/alert-history`、`/api/v1/skills`、
`/api/v1/admin/skills`、`/api/v1/workbench` 的页长此前分散在 4 套私有实现里：
sla handler 缺省 10/20 不一且接受 `size` 别名、**没有任何上界**（`pageSize=5000`
原样进 `LIMIT`；`alert-history` 的 `pageSize=abc` 解析成 0 后 `LIMIT` 子句整体消失，
一次写错分页参数即读穿该租户全表）；sla service 又私有夹紧 `>200 → 200`（200 不是
平台值）；skill 私有把 `>100` 截断成 100；workbench 手抄一份 `(0,100]` 判定。

**变更**：

1. 七个端点的 HTTP 入口统一走 `common.GetPaginationFromQuery`：缺省 `page=1`、
   `pageSize=20`，只采纳 `[1,100]`，越界（`150`/`5000`）、非数字（`abc`）、`0`/负数
   一律**回落 20**（不是夹紧），页码下界 1；响应回显即真正下传给 `Offset/Limit` 的值。
2. `GET /api/v1/sla/definitions` 缺省页长由 **10 改为 20**；`size` 查询参数在
   definitions/violations 上**不再被接受**（此前与 `pageSize` 双轨）。
3. `GET /api/v1/sla/performance` 的非法 `page`/`pageSize`（非数字、0、负数）此前返回
   400/1001，现回落缺省 1/20（与平台其它列表端点一致）；`pageSize` 在 `(100,200]`
   此前按原值执行、`>200` 执行 200，现一律回落 20。
4. `GET /api/v1/skills` 与 `/api/v1/admin/skills` 的 `pageSize>100` 此前夹到 100，
   现回落 20。
5. `GET /api/v1/workbench` 行为语义不变（越界本就回落缺省），收敛的是所有权。
6. 信封：sla 三个列表端点（definitions/violations/alert-history）从四键手拼改为
   平台五键 `{items,total,page,pageSize,totalPages}`（新增 `totalPages`）；
   violations/alert-history 空结果此前序列化为 `items: null`，现为 `items: []`。

**集成检查**：

- 仍发送 `size` 的调用方需改为 `pageSize`（仓库内前端实测无此发送点，历史调用面为
  `handlers/sla/handler_test.go`，已同批改走 `pageSize`）。
- 依赖「`/sla/performance` 写错页长返回 400」做输入校验的调用方需改用显式校验；
  现在该请求会成功并返回缺省页。
- 期望 `/sla/definitions` 每页 10 条的调用方需显式传 `pageSize=10`。

**验证**：

```bash
cd itsm-backend && go test ./handlers/sla/ ./handlers/skill/ ./handlers/workbench/ ./tests/contract/ -count=1
```

回归锁：`handlers/sla/pagination_contract_test.go`（缺省 1/20、越界/非数字/零负回落且
回显即下传值、`size` 别名失效、末页余数、performance 非法页长不再 400）、
`handlers/skill/handler_test.go` 与 `handlers/workbench/handler_test.go` 各新增页长回落例；
`tests/contract/page_size_owner_ratchet_test.go` 基线同批 17→11 行。

### 1.31 内置角色权限码集扩权 + 移除双权威硬编码兜底表（2026-10-05，N4/N5 拍板）

`plans/product-remediation-plan-2026-10-03.md` §3 N4（选"扩权"）与 N5（选"移除"）落地。

**变更内容**

1. **N4 扩权**：`authz.BuiltinRolePermissionCodes()` 按 R2-a 实测差集补齐
   `manager`（26 码，含 `dashboard:read`/`release:*`/`group:*`/`org:*` 等经理全域视角）、
   `agent`（7 码：`notification:write`、`dashboard:read`、`service_catalog:read`、
   `change:write`、`alert:read`、`group:read`、`bpmn:read`）、
   `end_user`（16 码，ITIL 读面 + 仪表盘/通知/AI 基线）。播种契约为「只增不减」，
   存量库下次启动自动补齐 `role_permissions` 行，无需手工 SQL。
2. **N5 双权威移除**：`middleware.RolePermissions` 硬编码表删除。DBOnly `unconfigured`
   兜底、`HardcodeOnly`/`Merge`/`Fallback` 模式、菜单构建与 `/auth/me` permissions 展示面
   统一改为 `authz.RolePermissionDefaults()`——内置角色直接派生自播种码集本身，
   兜底与播种结构性同源，不可能再漂移。
3. **拼写收敛**：`agent` 不再授予 `alerts:read`（路由预检实测零条 `alerts:*` 声明，
   统一为 `alert:read`）。`security`（legacy users.role 存量值）与 `msp_*` 五个运行时
   角色的默认集在 authz 侧显式保留，行为不变。

**行为变化与升级检查**

- `/auth/me` 与菜单可见性中，manager/agent/end_user 的权限码数组将按扩权结果变多；
  依赖 permissions 数组做按钮门控的前端定制逻辑需回归验证（本项目前端按后端返回渲染，预期无需改动）。
- `sysadmin` 在 `unconfigured` 兜底态的授权从 `*:*` 通配收敛为枚举码集（与 `configured`
  态 DB 实际授权一致）。全新安装若 RBAC 播种失败，sysadmin 不再自动获得码空间之外的能力——
  属预期收紧；播种失败应看启动日志 `seedRolePermissions` 告警。
- 守卫变化：`pkg/seeder/role_permission_guard_test.go` 的 R2-a `t.Skipf` 待拍板档退役，
  替换为「N4 扩权回归锁」+「单一真源锁」（兜底默认 ⊆ DB 码集，双权威回潮即 CI 红）。

### 1.32 users.username 改为按租户组合唯一（2026-10-06，含 schema 迁移）

修复「第二个租户开不出管理员」。产品基线要求每个租户的管理员都叫 `admin`，而
`users.username` 原本是字段级全局唯一键，跨租户必然冲突。

**变更内容**

1. `ent/schema/user.go`：`username` 去掉字段级 `.Unique()`，新增
   `Indexes().Unique().Fields("tenant_id", "username")`；`email` 保持全局唯一。
2. 新增迁移 `itsm-backend/migrations/20261006_tenant_scope_user_username_unique.sql`
   （配套 `_down.sql`）：先按 `(tenant_id, username)` 检测存量重名，有重名直接
   `RAISE EXCEPTION`（ERRCODE `unique_violation`）中止，再 drop 旧全局唯一键
   `users_username_key` 并建 `user_tenant_id_username`。
3. `service/user_service.go`：`CreateUser` / `UpdateUser` 的用户名查重加上
   `tenant_id` 谓词；邮箱查重保持全局（与找回密码按 email 定位一致）。
4. `handlers/common`：登录必须落在唯一账号上。`tenantCode` 解析失败不再降级为
   跨租户用户名匹配，按凭证错误拒绝；用户名跨租户重名且未指定租户时返回
   「该用户名在多个租户下存在，请选择租户后登录」（业务码 1001 参数错误），
   不再返回「用户名或密码错误」。

**升级影响**

- 迁移由 bootstrap job 自动执行（`ITSM_BOOTSTRAP_ONLY=true ITSM_AUTO_MIGRATE=true`），
  无需手工命令；执行顺序是先 ent 建组合索引、后本迁移删旧全局键，两者都幂等。
- 存量库前提（已在演练副本实测）：`(tenant_id, username)`、全局 `username`、
  全局 `email` 三项重复均为 0 行，因此不需要消解数据。若你的库检测出重名，
  迁移会明确报错并指出组数，此时先改名再升级。
- 登录接口对外契约新增一种失败消息；前端登录页目前只提交用户名/口令，
  单租户与「用户名恰好唯一」的部署行为不变。多租户 SaaS 要在登录页补租户选择器，
  否则重名账号（如各租户的 `admin`）会收到上面的消歧提示。
- 回滚只在前滚不可行时使用：`_down.sql` 会先检测全局重名，跨租户同名 `admin`
  是本次放宽后的合法状态，因此回滚几乎必然被拒绝——正确处置是前滚修复。

**验证**

```bash
cd itsm-backend
# 迁移在真实 PostgreSQL 上的三条证明（旧形状复现冲突 / 重复检测中止 / 与 ent 生成索引同名）
docker run -d --rm --name itsm-drill-uq -e POSTGRES_USER=drill -e POSTGRES_PASSWORD=drill \
  -e POSTGRES_DB=itsm_init_test_users --tmpfs /var/lib/postgresql/data:rw,mode=1777 \
  -p 127.0.0.1:5499:5432 pgvector/pgvector:pg17
ITSM_INITIALIZATION_TEST_DSN="postgres://drill:drill@127.0.0.1:5499/itsm_init_test_users?sslmode=disable" \
  go test ./migration/ -run UserUsername -v
go test ./handlers/common/ -run TestLogin -v
```

### 1.33 角色词表重设与 legacy 角色退役（2026-10-08，破坏性：角色取值 + 数据清理）

角色=权限包，不是岗位。此前 `users.role` 枚举、`roles` 表种子、`internal/authz` 兜底表、
内置审批组与 BPMN 模板各自持有一套词汇，交集很小：审批派单指向 `l1_support` / `it_director`
这类库里查不到人的角色码，`security` 这类 legacy 值又一路泄漏到界面。现在词表集中在
`itsm-backend/domain/role`，其余各层由守卫强制对齐。

**新的封闭词表**

| 层 | 取值 | 承载 |
| --- | --- | --- |
| 主角色 | `super_admin` `admin` `sysadmin` `security_admin` `audit_admin` `it_admin` `manager` `agent` `technician` `end_user` | `users.role` 单字段（一人一个），同时是 `roles` 表的 `is_system` 种子 |
| ITIL 实践角色 | `change_manager` `problem_manager` `knowledge_manager` `cmdb_admin` `service_catalog_admin` | 仅 `roles` + `user_roles` 边，可叠加 |
| MSP 协作角色 | `msp_viewer` `msp_tech` `msp_specialist` `msp_manager` `msp_admin` | 同上 |

`sysadmin` / `security_admin` / `audit_admin` 是等保「三员分立」的三个互斥管理角色。

**退役值**：`security` `it_director` `ops_director` `ops_manager` `ops_engineer` `dba`
`network_eng` `sd_manager` `l1_support` `l2_support` `l3_expert` `rd_manager` `developer`
`qa_engineer` `dept_manager` `team_lead` `guest`。岗位/团队差异请改用部门、团队或租户自建角色。

**升级影响**

- `POST/PUT /api/v1/users` 的 `role` 只接受上表主角色（外加前端别名 `user`，服务端归一为
  `end_user`）。传入退役值现在返回参数错误，不再落库。
- 迁移 `itsm-backend/migrations/20261008_retire_legacy_roles.sql` 由新版本镜像启动时的
  AutoMigrate 自动应用（`migrations/` 目录即真相，且 AutoMigrate 早于 AutoSeed，
  所以删除的退役角色不会被旧种子复活）。它做三件事：
  1. `users.role='security'` 改为 `'security_admin'`（语义等价，权限面不缩小）；
  2. 已部署流程定义 XML 的角色指派位按映射改写：`l1_support`→`agent`，
     `l2_support`/`dba`→`technician`，`l3_expert`/`it_director`/`ops_director`→`it_admin`，
     `sd_manager`/`ops_manager`/`rd_manager`→`manager`；
  3. `roles` 表里的退役角色在**没有任何成员**时连同其 `role_permissions` 一并删除；
     仍有成员的角色会被保留并 `RAISE WARNING` 点名，等你先迁走成员再重跑，避免把人悬空。
- 迁移 `itsm-backend/migrations/20261009_drop_orphan_ai_analysis_result.sql` 同批自动应用，
  下线单数孤儿表 `ai_analysis_result`（Ent 实际写复数 `ai_analysis_results`）。表内有数据即
  `RAISE EXCEPTION` 中止，不静默删。
- **清空演示业务数据的运维陷阱**：若你也用 `TRUNCATE ... RESTART IDENTITY` 清掉工单/事件/变更等
  业务行，主键会从 1 重新分配，而 `operational_commands` 的幂等键形如 `ticket:1:rules:create`。
  只要旧聚合的命令历史还留着，新建第一条工单就会撞唯一约束、返回 `code 5001 创建工单失败`。
  清理时必须一并删除聚合已不存在的命令行（按 `aggregate_type` + `aggregate_id` 回查父表，
  保留聚合仍存活的行），而不是关掉幂等约束。
- **不可逆**：本迁移删除角色行与授权行，不提供 `_down.sql`。执行前必须 `pg_dump`；
  脚本末尾带「定义仍含已映射退役码即 `RAISE EXCEPTION`」的收尾不变量，且可重复执行。
- 若你的自建角色、外部集成或自动化脚本按退役角色码过滤用户/审批人，需在升级前改为新码。
  连接器回调、Webhook payload 中的历史角色字符串不受影响（只是文本）。
- 历史条目 §1.5、§1.6 里出现的 `it_director` / `ops_director` / `dept_manager` / `team_lead` /
  `sd_manager` / `ops_manager` / `guest` 是当时的权限授予清单，仅作记录，现已不是合法角色。

**验证**

```bash
cd itsm-backend
# 词表跨层契约（集合相等 + 退役码零出现，覆盖枚举/DTO/authz/种子/BPMN/前端）
go test ./domain/role/ -run TestContract -v
# 迁移在隔离 PostgreSQL 上的演练：改值、映射改写、无成员才删、幂等重跑
go test ./pkg/seeder/ ./internal/authz/ ./tests/parity/ -count=1
```

### 1.34 SLA 定义响应改为投影后的 camelCase 配置对象（2026-10-15，破坏性：字段删除 + 类型变更）

`SLADefinitionResponse` 过去把数据库里的两个 JSON 列原样透出：`businessHours` 与 `escalationRules`
都是 snake_case 键的自由 map（`time_zone`、`work_days`、`is_24_7`、`levels[].threshold_minutes`、
`notify_roles`）。前端因此只能在页面里各自猜键名，`/admin/sla-definitions` 的服务窗口列被硬编码成
「7×24」，升级规则列直接 `JSON.stringify` 整个 map。现在投影收敛到 DTO 层：

| 旧响应 | 新响应 |
| --- | --- |
| `businessHours`：`{"time_zone":"Asia/Shanghai","is_24_7":true,...}` 原始 map | `businessHours`：`{timeZone,alwaysOn,workDays[],startTime,endTime}`，配置为空时该字段缺省 |
| `escalationRules`：`{"levels":[{"level":1,"threshold_minutes":15,"notify_roles":["manager"]}]}` | `escalationLevels`：`[{level,thresholdMinutes,notifyRoles[]}]`，**`escalationRules` 字段已删除** |
| `conditions` 原始 map | 不变（仍是原始 map，管理页不编辑） |

**升级影响**

- 任何按 `escalationRules.levels[].threshold_minutes` 读取的集成方需改为
  `escalationLevels[].thresholdMinutes`；`businessHours.is_24_7` 改为 `businessHours.alwaysOn`。
- `escalationLevels` 只收录类型正确的层级，条数可能少于原配置；`businessHours` 缺省不等于
  `alwaysOn: false`（前者是「没配」，后者是「配了但不是 7×24」），展示层需区分。
- 纯 API 边界变更：**无数据库迁移、无数据改写**，`sla_definitions` 的列与存量 JSON 保持原样；
  回滚只需退回旧镜像。
- 创建接口 `POST /api/v1/sla/definitions` 的 `isActive` 是非指针 `bool`，不传即按 `false` 落成停用
  状态。这不是本次新增的破坏，但页面/脚本创建 SLA 时应显式提交该字段。
- `GET /api/v1/sla/definitions` 只解析 `page`/`pageSize`（上限 100），不支持按名称或启用状态过滤；
  需要全量请按 `total` 翻页，不要假定一次请求返回全部。

**验证**

```bash
cd itsm-backend && go test ./dto/ ./handlers/sla/ -count=1
cd itsm-frontend && npx jest --coverage=false --testPathPattern "sla-definitions|sla-api|sla-format"
```

### 1.35 SLA 模板响应改为投影配置对象，并新增安装状态字段（2026-10-16，破坏性：类型变更 + 字段新增 + 状态码变更）

`/api/v1/sla/templates`（含 `/{key}` 与 `/{key}/install`）过去把目录里的 JSON 配置原样透出，安装状态则完全由前端
本地点击维护。现在模板与已安装 SLA 定义共用 §1.34 的投影函数，并由服务端返回安装事实。

| 旧响应 | 新响应 |
| --- | --- |
| `businessHours`：`{"time_zone":...,"is_24_7":true}` 原始 map | `businessHours`：`{timeZone,alwaysOn,workDays[],startTime,endTime}`，配置为空时字段缺省 |
| `escalationRules`：`{"levels":[{"threshold_minutes":15,"notify_roles":[...]}]}` | `escalationLevels`：`[{level,thresholdMinutes,notifyRoles[]}]`，**`escalationRules` 字段已删除** |
| 无安装状态 | 新增 `installed`（必填布尔）、`slaDefinitionId`、`installedAt`（已安装时才有值） |
| 未知 `key`、缺租户上下文一律 HTTP 400 | 未知 `key` → HTTP 404 / code 4004；缺租户上下文 → HTTP 401 / code 2001（fail-closed，不再返回「谁都没装过」的列表） |

**升级影响**

- 前端与集成方需按新字段读取：`escalationRules.levels[].threshold_minutes` → `escalationLevels[].thresholdMinutes`，
  `businessHours.is_24_7` → `businessHours.alwaysOn`；安装状态请读 `installed`/`slaDefinitionId`，不要再自行记忆点击结果。
- 列表响应仍是 `{items,total}`（目录固定、无分页参数），安装响应 `{templateKey,slaDefinitionId,created,wasAlreadyExist,message}`
  未变更；`created: false, wasAlreadyExist: true` 表示幂等命中，不是失败。
- **无数据库迁移、无数据改写**。安装识别改用 `sla_definitions.conditions.templateKey` 标记，并兼容标记引入前
  写入的描述约定 `[Template] <key> - …`：存量安装仍能被判为已安装，不会重复创建；改名不影响识别（此前按名称
  前缀判断的版本，改名会让安装记录消失）。若管理员此前改过描述的 `[Template] ` 开头，该条会被视为未安装
  （再点安装会新建一份），需人工确认后删除旧记录。
- 已知边界：安装幂等互斥只在单副本进程内。多副本部署下并发安装同一模板理论上仍可产生两条定义，彻底去重需要
  `sla_definitions` 上的 `(tenant_id, template_key)` 唯一约束（尚未引入）。
- 模板的 `escalationLevels` 只是随定义写入的参考配置，当前没有运行时消费者；升级动作在「升级规则」
  `/admin/escalation-rules` 与「升级矩阵」`/admin/escalation-matrices` 配置。
- 纯 API 边界变更，回滚只需退回旧镜像（旧镜像会重新透出原始 map，新写入的 `templateKey` 标记对旧代码无害）。

**验证**

```bash
cd itsm-backend && go test ./service/ ./handlers/sla_template/ -count=1
cd itsm-frontend && npx jest --coverage=false --testPathPattern "sla-templates|sla-template-api|sla-format"
```

### 1.36 团队列表改为标准列表信封，成员关系升为一等接口（2026-10-16，破坏性：响应结构变更 + 状态码变更）

`GET /api/v1/org/teams`（以及别名 `GET /api/v1/teams`）此前直接把数组塞进 `data`，成员关系只在库里、
接口层完全不可见，前端团队管理页的成员头像与「团队成员总数」因此恒为空。现在列表走统一信封，
成员读写成为独立端点。

| 旧 | 新 |
| --- | --- |
| `data: [{id,name,code,...}]` 裸数组，无分页、无总数 | `data: {items,total,page,pageSize,totalPages}` |
| 团队对象没有成员（部分集成方自行猜 `edges.users`） | `members: [{id,username,name,email}]`，无成员时为 `[]` |
| 无搜索参数，前端拿全量数组本地过滤 | `GET /api/v1/org/teams?search=` 在服务端匹配 `name`/`code`/`description` |
| 成员只能通过未注册的 `POST /api/v1/org/teams/members`（恒 404） | `GET/POST/DELETE /api/v1/org/teams/{id}/members`，写操作 `data` 回带服务端成员列表 |
| `PUT /api/v1/org/teams/{id}` 用非指针字段，传 `""` 清空描述/传 `0` 解除负责人都是空操作 | `description`/`managerId` 为可选指针：未传保持原值，显式 `""` 清空描述、`0` 解除负责人 |
| 未知团队 DELETE 返回成功 | HTTP 404 / code 4004 |
| 缺少租户上下文时按 0 号租户查询（空列表） | HTTP 401 / code 2001（fail-closed） |

**升级影响**

- 读取团队列表的集成方需解一层 `data.items`；分页由服务端负责，`total` 是过滤后的全量条数，
  `pageSize` 超过 100 会被回落到 100（不再是「有多少返回多少」）。
- 成员是 **1:N**（`users.team_users` 外键）：一个用户同一时刻只属于一个团队。把已在别队的用户
  加入新团队返回 HTTP 409 / code 4090，消息里带上其归属团队名；重复添加同一成员返回 200 且不会
  产生第二份关系；移除非成员返回 404。跨租户或已停用的用户作为成员/负责人写入返回 400 / code 4000
  （领域层 `AppError` 路径，不是参数层的 1001）。
- `team:write` 此前在任何角色条目里都不存在，DBOnly 权限模式（企业交付默认）下租户管理员访问
  团队管理恒为 403。现已补进 `admin` 角色；自定义角色若也需要管理团队，需自行授予 `team:read`/`team:write`。
- **无数据库迁移**：成员关系使用既有的 `users.team_users` 列，未新增表或约束。想要「一个用户属于多个团队」
  需要引入 M2M 关联表与迁移，本次未做。
- 前端 `CommonApi.getTeams()`（只返回别名列表、无成员）已删除，统一改用 `teamService`；
  `service/team_service.go` 这条与 `handlers/common` 重复的实现一并移除，后端团队用例只有一个所有者。

**验证**

```bash
cd itsm-backend && go test ./handlers/common/ ./router/ ./internal/authz/ -count=1
cd itsm-frontend && npx jest --coverage=false --testPathPattern "team-service|admin/teams|api-contract"
```

### 1.37 菜单接口的清空语义、上级校验与删除状态码（2026-10-16，破坏性：状态码变更 + 请求语义变更）

`GET /api/v1/menus` 的响应结构没有变化（一直是标准列表信封），但管理页 `/admin/menus` 读的是不存在的
`data.menus`，整表渲染为空、四张统计卡恒为 0。修复前端的同时，把同一组端点上三个会造成数据损坏的
写语义补齐了。

| 旧 | 新 |
| --- | --- |
| `PUT /api/v1/menus/{id}` 只按指针判断，页面无从表达「移除上级菜单」，提交后上级不变（静默失效） | `parentId: 0` 清为**顶级菜单**（写 NULL）；未传保持原上级 |
| `icon`/`permissionCode`/`description` 无法清除 | 显式 `""` 清除；未传保持原值 |
| `parentId` 可指向其他租户的菜单、自身或自己的后代，落库成功后整棵子树从页面上消失 | 写入前校验同租户、非自身、非后代，违反返回 HTTP 400 / code 4000 且不留脏数据 |
| `DELETE /api/v1/menus/{id}` 仍有子菜单时 HTTP 500 / code 5001「删除菜单失败」 | HTTP 409 / code 4090「请先删除子菜单」，父子行都不受影响 |
| `DELETE /api/v1/menus/{id}` 对不存在或跨租户的 id 返回 HTTP 200 / code 0（什么也没删却报成功） | HTTP 404 / code 4004「资源不存在或已被删除」，与读/改同口径 |

**升级影响**

- 依赖「删除任意 id 都成功」的脚本需要按 404 处理已不存在的菜单；需要先清理子树的脚本现在会收到 409，
  应改为自底向上删除或先提示用户。
- 「清空」与「不传」从此是两件事：集成方要清空字段必须显式发送空值（`parentId: 0`、`icon: ""`），
  省略键表示保持不变。前端管理页已按全量提交实现该约定。
- **清除 `permissionCode` 是放权操作**：该字段为空的菜单在侧边栏过滤里视为「无权限要求」，对租户内所有
  登录用户可见。前端保存表单会显式提交空串，因此操作者清空权限码时必须自行确认影响面。
- `GET /api/v1/menus` 一次返回当前租户的**完整**菜单集合，`page` 恒为 1、`pageSize` 恒等于 `total`，
  不接受分页参数；管理页的搜索与树形组装是在这份完整集合上做的本地视图，不是本地分页。
- **无数据库迁移**：上级关系沿用 `menus.parent_id`（可空）与既有 `(tenant_id, path)` 组合唯一索引。

**验证**

```bash
cd itsm-backend && go test ./service/ ./handlers/rbac/ -count=1
cd itsm-frontend && npx jest --coverage=false --testPathPattern "admin/menus|menu-api|api-contract"
```

### 1.38 工单分类「关联工作流」开始真正参与建单选路（2026-10-16，破坏性：写入口状态码变更 + 路由行为变更）

`ticket_categories.workflow_definition_key` 此前只写库、不生效：建单与流程启动代码从未读取它。
管理员在 `/admin/ticket-categories` 选了工作流会收到「保存成功」，新工单却仍走默认流程。
现在该绑定成为建单选路的一级，并对写入增加了可解析性校验。

**建单流程 Key 解析优先级**（`POST /api/v1/tickets`，请求未显式传 `workflowDefinitionKey` 时）

| 顺序 | 来源 | 说明 |
| --- | --- | --- |
| 1 | 请求体 `workflowDefinitionKey` | 最高优先，不再被工单类型静默覆盖 |
| 2 | 工单类型 `ticket_types.workflow_definition_key` | 工单类型已配置时以类型为准，分类配置让位 |
| 3 | 工单分类 `ticket_categories.workflow_definition_key` | 本次新增；分类由 `categoryId` 或分类名解析而来 |
| 4 | 流程绑定表 `process_bindings`（按工单类型匹配） | 兜底命中 `ticket_general_flow` 且工单为 `high`/`urgent` 时改走 `ticket_urgent_flow` |
| 5 | 命令侧最终兜底 `ticket_general_flow` | 解析器不可用或返回空时 |

| 旧 | 新 |
| --- | --- |
| `POST`/`PUT /api/v1/ticket-categories` 接受任意 `workflowDefinitionKey`，不校验是否存在 | 必须是**本租户存在且已激活**的流程定义，否则 HTTP 400 / code 4000「工作流不存在、未激活或不属于当前租户」，行不受影响 |
| 传其他租户的流程 Key 会落库并在启动流程时报「流程定义 X 不存在」，命令反复重试 | 写入即拒绝；已落库的历史脏绑定在消费端回退路由表与内置兜底并告警，不再卡住工单生命周期 |
| 校验失败响应统一为「操作失败」，管理员无从判断原因 | 分类写端点改走 `common.RespondError`，返回分类后的安全文案 |

**升级影响**

- **存量分类绑定会立即改变新工单的流程走向**。升级后请核对：
  `SELECT id, code, workflow_definition_key FROM ticket_categories WHERE workflow_definition_key <> '';`
  若某条绑定本意是「占位」或指向已停用流程，请在管理页清空（提交 `workflowDefinitionKey: ""`）或改绑，
  否则该分类下、且工单类型未配置工作流的新工单会走这条流程。
- 写入校验只作用于新的 `POST`/`PUT`；历史数据不会自动清理，由消费端兜底保证不卡死。
- 分类改绑**不会**重启或迁移已在运行的流程实例，只影响后续新工单。
- **无数据库迁移**：沿用 `ticket_categories.workflow_definition_key`（可空，max 128）。

**验证**

```bash
cd itsm-backend && go test ./service/ ./handlers/ticket_category/ -count=1
```

### 1.39 内置角色权限码变更，需要重跑 bootstrap job（2026-10-16，破坏性：路由下线 + 角色授权增减）

本批三处权限面调整都只改「内置角色 → 权限码」权威源（`internal/authz/roles.go`），
**不会随服务重启自动落到已有安装**，必须重放初始化：

```bash
ITSM_BOOTSTRAP_ONLY=true ITSM_AUTO_SEED=true ./itsm-backend
```

| 变更 | 影响 |
| --- | --- |
| `manager` 新增 `ticket_category:read` | 部门经理此前持 `ticket:write`（派生 `create`/`update`）与 `ticket:assign`，能建单却读不到 `GET /api/v1/ticket-categories`，建单页分类下拉为空。重放后该角色可见并可选分类 |
| `GET /api/v1/system-configs/init`（别名 `GET /api/v1/configs/init`）下线 | 该路由是按 `system_config:read` 守卫的**写**入口，挂在 GET 上；默认配置本就由 `ListConfigs` 懒初始化。外部脚本若曾调用它需改为直接读取配置 |
| `end_user` 撤回 `system_config:read` | 读接口整表返回 SMTP、密码策略、2FA 等租户级配置，而最终用户无任何前端入口。撤回由 `RetiredRolePermissionCodes()` 承载并计入 `identity-rbac` 校验和，因此重放 job 才会真正回收既有授权行 |

授权播种是「只增不减」语义：新增码在重放后立刻生效，撤回码只在退役清单登记后才回收。
未重放前的表现与升级前一致，不会间歇性 403。

**验证**

```bash
cd itsm-backend && go test ./internal/authz/ ./tests/parity/ ./pkg/seeder/ -count=1
```

### 1.40 审批待办菜单改挂 `task:read`（2026-10-16，破坏性：菜单可见性变更，需重放 §1.39 的 bootstrap job）

「审批中心」/「待我审批」两条菜单此前挂 `approval:read`，而页面实际只消费
`GET /api/v1/bpmn/tasks`（`task:read`）与工单/变更/服务请求的 pending 列表，
隔离栈实测该页**没有任何 `approval:*` 调用**。`approval:read` 只授给
change_manager / it_admin / service_catalog_admin / 三员等配置角色，
`agent`、`manager`、`end_user`、`technician` 这些真正的待办处理人不持有它；
叠加 `/approvals` 挂在 `/workflow` 下（`buildMenuTree` 把 `/workflow` 前缀归入 admin 桶，
前端只对管理角色渲染该桶），结果是**处理人在整个侧边栏里没有任何审批入口**，
只能手敲 URL，而该页面对他们返回 200 且正常渲染。

| 菜单 | 旧权限码 | 新权限码 |
| --- | --- | --- |
| `/approvals/pending`「待我审批」（顶级，main 桶） | `approval:read` | `task:read` |
| `/approvals`「审批中心」（`/workflow` 子项，admin 桶） | `approval:read` | `task:read` |

**不会随服务重启自动生效**：`permission_code` 落在 `menus` 表，需要重放初始化
（`pkg/seeder` `upsertMenu` 与 `service/menu_service.go` `upsertBaselineMenu` 都会 UPDATE 已有行）：

```bash
ITSM_BOOTSTRAP_ONLY=true ITSM_AUTO_SEED=true ./itsm-backend
```

**升级影响**

- 重放后 `agent` / `manager` / `end_user` / `technician` 的主导航新增「待我审批」一项；
  该菜单是纯展示层，接口仍逐请求按 `task:read`/`task:update` 与归属校验把关。
- 管理角色无变化：`/approvals` 原码 `approval:read` 与新码 `task:read` 这批角色都持有。
- 若某租户在菜单管理端手工改过这两条的 `permission_code`，重放会覆盖回基线值，需重新配置。
- **未动**的部分：审批记录与流程定义配置面（`GET /api/v1/approvals` → `ApprovalHandler.ListWorkflows`）
  仍要求 `approval:read`；本次只改菜单归属，不给任何角色补授权限。
- **无数据库迁移**：只更新 `menus.permission_code` 两行。

**验证**

```bash
cd itsm-backend && go test ./pkg/menubaseline/ ./pkg/seeder/ -count=1
```

### 1.41 自动化/手工分配规则改用自有权限码，分配推荐并入 `ticket:assign`（2026-10-17，破坏性：权限码变更）

授权平面第二轮收敛的修正：10-17 的功能点台账批次发现 09-17 批次（§1.7）把
`assignment_rule` / `automation_rule` 收敛进 `system_config:*` 过度了——这两组是
分配/自动化的规则配置面而非系统配置面，把只读规则浏览授给 `system_config:read` 会
连带放开其它系统配置读写排查通道。改为自有码：

| 接口组 | 旧权限码 | 新权限码 |
| --- | --- | --- |
| `/tickets/automation-rules`（6 个端点：CRUD + test） | `system_config:read` / `system_config:write` | `automation_rule:read` / `automation_rule:write` |
| `/tickets/assignment-rules`（含 test 共 7 个端点） | `system_config:read` / `system_config:write` | `assignment_rule:read` / `assignment_rule:write` |
| `POST /tickets/{id}/auto-assign`、`GET /tickets/assign-recommendations/{id}` | `system_config:write` / `system_config:read` | `ticket:assign`（与单工单手工分配同码） |

**升级影响**：自定义角色此前按 `system_config:*` 授权的规则浏览/编辑将 403，
需在角色管理里改为对应自有码；`super_admin` 通过快捷分支不受影响。
无 schema/迁移变更（权限码全部命中 `seeder.AllDefinedPermissionCodes()`，由
`permission_code_catalog_guard` 守卫）。



### 1.42 同域错误形态不一致补齐：not-found/越权/非法迁移不再伪装成 500/400（2026-10-18，破坏性：状态码变更）

本节只改**响应状态码与业务码**，不改任何字段、路由或分页契约。§1.20 建立了单一
分类器，但仍有多个同域路径残留裸 `fmt.Errorf` / 统一 `Fail`，表现为同一个
API 里「相邻函数行为不一致」。本批以真实入口 HTTP 回归钉住后逐一纠正，
调用方若一直按 400/500 重试逻辑编码（例如把 500 当作可重试的暂时性故障），
需按新语义识别 404/403/409。

| 接口 | 触发条件 | 旧行为 | 新行为 |
| --- | --- | --- | --- |
| `POST /service-requests/{id}/provision` | 工单不存在 / 跨租户 | 400/`4000` | 404/`4004` |
| `POST /service-requests/{id}/provision` | 状态非 `security_approved` | 500/`5001`（裸 error 兜底） | 409/`4090` |
| `POST /provisioning-tasks/{id}/execute` | 任务不存在 / 跨租户 | 500/`5001` | 404/`4004` |
| `POST /tickets/{id}/comments`、`GET /tickets/{id}/comments` | 工单不存在 / 跨租户 | 500/`5001` | 404/`4004` |
| `POST /tickets/{id}/comments` | 内容为空 / 提及用户无效 / 附件不属于该单 | 500/`5001` | 400/`1001`–`1002` |
| `PUT /tickets/{id}/comments/{cid}`、`DELETE …/{cid}` | 非作者/处理人 | 500/`5001` | 403/`2003` |
| `DELETE /tickets/{id}/attachments/{aid}` | 非上传人/处理人/申请人 | 500/`5001` | 403/`2003` |
| `DELETE /tickets/{id}/attachments/{aid}` | 附件不存在 / 跨租户 | 500/`5001` | 404/`4004` |
| `POST /tickets/{id}/notifications` | 工单不存在 / 跨租户（直发与 outbox 双路径） | 500/`5001` | 404/`4004` |

`POST /tickets/{id}/notifications` 同时收紧**收件人校验**：直发路径与 outbox
入箱路径的收件人必须属于本租户（此前收件人存在性校验不带 `tenant_id` 谓词，
工单租户可为其它租户的真身用户创建通知行 / 入箱投递命令——跨租户引用注入）。
跨租户/不存在收件人按「用户不存在」静默跳过（`code:0` + 零副作用末尾），
与幽灵 `userId` 在响应上不可区分。

存在性防泄漏不变：跨租户与「资源不存在」均为同一个 404/`4004` 错误形态。
无 schema/迁移变更，无需执行额外命令。

**验证**

```bash
cd itsm-backend && go test -count=1 \
  ./handlers/provisioning/ ./handlers/ticket_comment/ ./handlers/ticket_notification/ \
  ./handlers/ticket_view/ ./router/ ./service/
```

### 1.43 附件响应不再暴露服务端磁盘路径 `filePath`（2026-10-18，破坏性：字段删除）

B7 测试侦查发现 `TicketAttachmentResponse` 把 `attachment.file_path`（服务端
磁盘/存储路径，如 `uploads/tickets/<id>_<ts>_<name>`）原样放进 API 响应——
部署拓扑与存储布局属于服务端实现细节，进入客户端契约是信息泄漏面，前端
三个类型声明也无任何组件消费该字段（死字段）。

**变更**：`{items,total}` 条目与单条上传响应删除 `filePath`；下载入口唯一
真相仍是推导的 `fileUrl = /api/v1/tickets/{id}/attachments/{attachmentId}`。
无迁移（列保留在 ent schema，磁盘文件生命周期不受影响）。

**升级影响**：下游调用方若读取 `filePath` 需改用 `fileName` + `fileUrl`。
mapper 侧契约守卫：`dto/ticket_attachment_dto_test.go` 断言响应不含
`filePath`；入口侧由 `handlers/ticket_attachment/cross_tenant_http_test.go`
的列表正控制锁定。

### 1.44 资产/许可证写面 not-found 与席位冲突不再伪装成成功/500（2026-10-18，破坏性：状态码变更）

与 §1.42 同型的残留采集：`handlers/asset` 的写面在跨租户/不存在时因忽略
条件操作影响行数而静默假成功，席位冲突则以裸 error 落入 500 兜底。本批
以真实入口 HTTP 回归（`handlers/asset/cross_tenant_http_test.go`，含
license 双面）钉住后统一为 sentinel 错误语义。

| 接口 | 触发条件 | 旧行为 | 新行为 |
| --- | --- | --- | --- |
| `DELETE /assets/{id}` | 资产不存在 / 跨租户 | 200/`0` 静默假成功（影响行数被忽略） | 404/`4004` |
| `PUT /assets/{id}/assign` | 资产不存在 / 跨租户 | 200/`0` + `data:null` 静默假成功 | 404/`4004` |
| `PUT /assets/{id}/retire` | 资产不存在 / 跨租户 | 200/`0` + `data:null` 静默假成功 | 404/`4004` |
| `DELETE /licenses/{id}` | 许可证不存在 / 跨租户 | 200/`0` 静默假成功 | 404/`4004` |
| `PUT /licenses/{id}/assign` | 许可证不存在 / 跨租户 | 200/`0` + `data:null` 静默假成功 | 404/`4004` |
| `PUT /licenses/{id}/assign` | 席位不足 | 500/`5001`（裸 error 兜底） | 409/`4090` |
| `PUT /licenses/{id}/assign` | 并发扣减未命中（条件 UPDATE 保护） | 500/`5001` | 409/`4090` |

`PUT /licenses/{id}/assign` 同时收紧**被分配用户的租户归属**：`userIds`
只保留本租户真实存在的用户 id，跨租户/无效 id 静默跳过（不写
`license.Users`、不扣席位），与 §1.42 通知收件人语义一致——此前对端租户
真身用户 id 可被写进本租许可证的用户名单（跨租户引用注入）并占用席位。

存在性防泄漏不变：跨租户与「资源不存在」同为 404/`4004`。读面
`Get/Update/UpdateStatus`（asset 与 license 两侧）此前已正确返回
404，本批未改动。无 schema/迁移变更。

**验证**

```bash
cd itsm-backend && go test -count=1 \
  ./handlers/asset/ ./service/ ./router/
```

### 1.45 分配规则与变更评审写面错误形态不再伪装成成功/500（2026-10-18，破坏性：状态码变更）

与 §1.42/§1.44 同型收敛：`handlers/assignment_smart`（分配规则写面）与
`handlers/change_review`（评审组名册）在跨租户/不存在/重复时，此前把状态
码伪装成 200 假成功或 500/`5001` 兜底。

| 接口 | 旧行为 | 新行为 | 不变量 |
|:---|:---|:---|:---|
| `DELETE /tickets/assignment-rules/{id}` | 条件删除忽略 0 行 → 永远 200（跨租户探测面） | 404/`4004` | 不存在/跨租户/重放同掩码；对端行零副作用 |
| `POST /tickets/assignment-rules/test`（ruleId 跨租户） | 裸 error → 500/`5001` | 404/`4004` | 与 `GET` 同域口径（`ErrAssignmentRuleNotFound`） |
| `POST /tickets/assignment-rules/test`（ticketId 跨租户） | **无租户谓词**：他租工单被读取做匹配并回显 `assignedTo` | 404/`4004` | 他租工单零读取（`ErrTestTicketNotFound`） |
| `POST /change-review/members`（userId 跨租户/不存在） | 裸 error → 500/`5001` | 400/`1001` | 引用型资源缺失，与工单评论「提及用户无效」同口径 |
| `POST /change-review/members`（同 user+type 重复） | 裸 error → 500/`5001` | 409/`4090` | 业务冲突语义 |
| `PUT/DELETE /change-review/members/{他租id}` | 裸 error → 500/`5001` | 404/`4004` | 跨租户与不存在同掩码 |
| `GET /change-review/members`（空名册） | `data: null` | `data: []` | 列表契约恒为数组 |

防御纵深：`GET /change-review/members` 读用户详情补租户谓词，历史脏数据
（成员行指向他租用户）在列表中静默跳过。规则面权限码仍为 §1.41 的
`assignment_rule:{read,write}`；动作面（auto-assign/assign-recommendations/
test）归 `ticket:assign`。升级矩阵 HTTP 面（`/escalation-matrices`，sla:read/write）
为纯回归锁定，无语义变更。无 schema/迁移变更。

**验证**

```bash
cd itsm-backend && go test -count=1 \
  ./handlers/assignment_smart/ ./handlers/change_review/ \
  ./handlers/escalation_matrix/ ./service/ ./router/
```


### 1.46 BPMN 列表过滤/分页首次真正生效，实例生命周期与定义删除改用冲突语义（2026-10-18，破坏性：响应结果与状态码变更）

`ListProcessInstancesRequest` 等 BPMN 请求结构只有 `json` 标签，而 handler 用的是
`ShouldBindQuery`——Gin 按 Go 字段名匹配查询参数，camelCase 参数因此静默丢空，
service 里写好的过滤谓词和 `Offset/Limit` 是死代码。补齐 `form` 标签后，**同一批
请求会第一次真的返回被过滤/翻页的结果**；调用方若此前依赖"过滤参数不生效"来拿全量，
需显式不带参数请求。身份与关系键保持不绑定（`form:"-"`）：`tenantId`、`userId`、
`assignee`、`candidateGroups` 只认认证上下文，`processInstanceId`（数值外键）与
`startDate`/`endDate`（wire 格式未收敛）继续忽略，避免把租户变成可覆盖参数、
或把时间过滤变成 400。

| 接口 | 旧行为 | 新行为 | 不变量 |
|:---|:---|:---|:---|
| `GET /bpmn/process-instances`（`processDefinitionKey`/`status`/`businessKey`/`page`/`pageSize`） | 参数恒被丢弃：返回全量首页，翻页重复 | 过滤与分页真正生效 | `tenantId` 仍来自认证上下文 |
| `GET /bpmn/process-definitions`（`key`/`category`/`isActive`） | 同上 | 同上 | 同上 |
| `GET /bpmn/tasks`（`status`/`processDefinitionKey`/`page`/`pageSize`） | 同上 | 同上 | `assignee`/`candidateGroups` 不可由请求注入 |
| `PUT /bpmn/process-instances/{id}/suspend\|resume\|terminate` | 不校验源状态：对 `completed`/`terminated` 实例照样写库、写审计、返回 200 | 非法迁移 **409/`4090`** 且实例状态原样留存；实例不存在/跨租户 **404/`4004`** | 合法迁移收敛为单一状态机表：`suspend←running`、`resume←suspended`、`terminate←running\|suspended` |
| `DELETE /bpmn/process-definitions/{key}`（该版本有实例） | 裸 `fmt.Errorf` → 500/`5001`，看不出是业务拒绝 | 有活跃实例（running/suspended）**409/`4090`**；仅有历史实例 **409/`4090`** 并给出可执行指引 | 无实例版本正常删除；跨租户按 not-found。`process_instances.process_definition_id` 是必填外键，**有历史实例的版本仍删不掉**（归档/软删属 schema 与产品决策） |
| `POST /tickets/analytics/export`（前端调用形状） | 前端把 `dateFrom/dateTo/format` 全塞 query、请求体为空；后端 `ShouldBindJSON` 读 `timeRange`（必填、恰好两个 `YYYY-MM-DD`）→ 必然 400，页面再统一压成"导出失败，请重试" | 请求体带 `timeRange/dimensions/metrics/chartType/filters`，`format` 留在查询参数；页面透出服务端真实文案 | 后端契约未变，属前端调用方修复 |
| 内置流程定义条件表达式 | 读 `variables['approval_result']`，而引擎三条写入路径都写驼峰 → 条件恒 false，审批驳回不走驳回分支且无任何报错 | 模板文件改为 `approvalResult`；存量 `process_definitions.bpmn_xml` 由 `migrations/20261018_fix_bpmn_approval_result_variable.sql` 改写 | 该迁移属磁盘自发现流，版本日期晚于收养 cutoff（`20260908`），下次后端启动即自动执行；幂等（重复命中 0 行），残留则 `RAISE EXCEPTION` fail closed |

本批无新增表结构变更。因该迁移会改写流程定义 XML 文本，升级前建议对目标库做一次备份。

**验证**

```bash
cd itsm-backend && go test -count=1 \
  ./handlers/bpmn/ ./service/ ./migration/ ./internal/bootstrap/
cd itsm-frontend && npx jest \
  src/lib/services/__tests__/analytics-service.test.ts \
  src/lib/api/__tests__/ticket-analytics-api.test.ts \
  src/lib/__tests__/api-contract.test.ts
```

### 1.47 基础管理域写面错误形态与幂等收敛（projects / ticket-tags / ticket-rating / surveys / timers）（2026-10-18，破坏性：状态码变更）

与 §1.42/§1.44/§1.45 同型收敛：项目管理、工单标签、工单评分、满意度调查与
BPMN 计时器各读/写面此前把「不存在/跨租户/业务违规/重复操作」伪装成 200 假
成功或 500/`5001` 兜底。

| 接口 | 旧行为 | 新行为 | 不变量 |
|:---|:---|:---|:---|
| `POST /projects`（managerId/departmentId 他租） | **无引用校验**：他租引用静默落库 | 400/`1001` | 引用型资源缺失与工单评论「提及用户无效」同口径 |
| `POST /projects`（未传 managerId/departmentId） | 显式 `Set 0` → FK 严格环境 500/`5001` | 200（字段留空） | Optional 字段 0 = 未指定 |
| `DELETE /projects/{id}`（重放/跨租户） | 200 假成功或裸「项目不存在: id=..」→ 500 | 404/`4004` | 条件删除验 affected rows；id 不再进错误文本 |
| `GET/PUT /projects` 响应 | 直返 ent 模型（snake_case 泄漏） | DTO（camelCase） | Handler 不直返 ent 模型 |
| `DELETE /ticket-tags/{id}`（重放/跨租户） | 0 行静默 nil → 200 假成功 | 404/`4004` | 条件删除验 affected rows（sentinel `ErrTicketTagNotFound`） |
| `POST /tickets/{id}/tags`（重复提交同 tagIds） | M2M UNIQUE 冲突 → 500/`5001` | 200 + 幂等 | 绑定幂等：已绑定标签跳过，不重复落库 |
| `POST /tickets/{id}/rating`（待解决工单） | 裸 error → 500/`5001` | 400/`1001` | 业务状态违规不伪装成内部故障 |
| `POST /tickets/{id}/rating`（非申请人） | 裸 error → 500/`5001` | 403/`2003` | 域内授权违规 |
| `POST /tickets/{id}/rating`（已评过/并发二次） | check-then-write 竞态可静默覆盖 + 裸 error → 500 | 409/`4090` | 条件更新（rating IS NULL 或 =0）+ affected rows；重放/竞态不覆盖第一次评分 |
| `POST /surveys/responses`（surveyId/ticketId 他租） | **无引用校验**：他租 survey 引用静默落库 | 400/`1001` | 响应 survey/ticket 边必须本租；`respondentId` 写入认证用户（此前硬编码 0） |
| `GET /surveys/{id}/analytics`、`GET /surveys/{id}/responses`（他租/不存在 survey） | 200 + 空统计/空列表（存在性探测面） | 404/`4004` | 读统计/响应前先验 survey 归属 |
| `GET /surveys` 等响应 | 直返 ent 模型（snake_case 泄漏） | DTO（camelCase） | Handler 不直返 ent 模型 |
| `GET /timers/{timerId}`（不存在） | ent NotFound 上抛 → 500/`5001` | 404/`4004` | 空态与跨租户同形掩码（notFoundError） |
| `GET /system/vector-store` | 无变更 | （纯回归锁定） | 未配置=unconfigured、非法 env=error 降级、settings 脱敏 |

未被本批修而明确不动的：`GET /timers/{timerId}` 对跨租户 timerID 保持读后掩码
（timerID 为 BPMN 生成的全局唯一字符串，与不存在同形 404）；`Tag`（系统预置）
与 `TicketTag`（工单关联）双实体并存、`project.code` 全局唯一不按租户组合——
归属裁决记为待办。无 schema/迁移变更。

**验证**

```bash
cd itsm-backend && go test -count=1 \
  ./handlers/project/ ./handlers/survey/ ./handlers/ticket_rating/ \
  ./handlers/ticket_tag/ ./handlers/timer/ ./handlers/vector_store/ \
  ./handlers/prediction/ ./service/ ./router/
```

### 1.48 自助注册与密码找回的失败原因不再统一压成 401（2026-10-18，破坏性：状态码与业务码变更）

`POST /auth/register` 与 `POST /auth/forgot-password` 此前把所有失败交给
`AuthFailedWithErr`，一律返回 **401/`2001`「认证失败」**：用户名被占用、邮箱被占用、
部署只有一个活跃租户的 fail-closed 拒绝、邮件服务未配置，对端看起来完全一样，
新用户只会反复重试同一个表单。现按错误性质分级：

| 场景 | 旧响应 | 新响应 | 不变量 |
|:---|:---|:---|:---|
| 用户名/邮箱已被注册 | 401/`2001` | **409/`4090`** + `用户名已被注册`/`邮箱已被注册` | 冲突不创建任何用户行 |
| 多活跃租户 / 无活跃租户 | 401/`2001` | **503/`5003`** + 自助注册未开放 / 尚未初始化 | 部署状态不得伪装成用户输入错误 |
| 密码找回：邮件服务未配置 | 401/`2001` | **503/`5003`** + `密码重置功能未启用：邮件服务未配置` | 能力未配置属 operational unavailable |
| 请求体校验失败 | 400/`1001` | 不变 | Gin binding 规则未动（用户名 3–20 位字母数字、密码 ≥8 位） |
| 存储层故障 | 401/`2001` | **500/`5001`** | 未分类故障仍按内部错误处理 |

`POST /auth/reset-password` 与重置 token 校验接口本批**未改**：其 service 返回的是
非类型化 error，直接换成 `RespondError` 会把「token 无效」也映射成 500，需要先给
这两个方法补业务错误分类（已记待办）。

前端可见行为（非接口契约）：注册向导第二步提交现在携带第一步的账号与密码；用户名
规则与后端 binding 一致，非法字符在本地即被拦住；`AuthService` 会解析非 2xx 的统一
响应信封，把服务端 `message` 原样显示（登录限流的 `retryAfterSeconds` 也由此带出）。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/auth/ ./router/ -run 'Auth|Register'
cd itsm-frontend && npx jest wizard-submit auth-service --coverage=false
```

### 1.49 CSRF token 响应字段改为 `csrfToken`（2026-10-19，破坏性：字段改名）

`GET /api/v1/csrf-token` 响应体的 `data.csrf_token` 改为 **`data.csrfToken`**（camelCase，
与 API 边界字段命名规范一致），旧字段已移除，不做双字段兼容。`csrf_token` 这一
snake_case 名称仅保留给 HttpOnly cookie 名与 form 字段名（传输层标识，不属于 JSON 契约）。

受影响场景与迁移方式：

| 调用方 | 旧读取 | 新读取 |
|:---|:---|:---|
| curl / jq 脚本 | `.data.csrf_token` | `.data.csrfToken` |
| 前端 `security.csrfProtection` | `data.data?.csrf_token`（已同步修改） | `data.data?.csrfToken` |
| 自定义集成 | — | 同上改名即可 |

请求侧不变：写请求仍携带 `X-CSRF-Token` 头，每次成功写请求后 token 轮换需重新获取。

CHANGELOG / README / API 参考（`docs/api-reference.md` 新增「CSRF Token」小节）已同步。

**验证**

```bash
cd itsm-backend && go test -count=1 ./middleware/ -run 'TestCSRF'
cd itsm-frontend && npx jest src/lib/__tests__/security.test.ts src/lib/api/__tests__/auth-api.test.ts --coverage=false
```

### 1.50 工单流转路由的权限码从 `workflow:*` 改为 `ticket:*`（2026-10-20，破坏性：授权口径变更）

`/api/v1/tickets/workflow/*` 与 `/api/v1/tickets/{id}/workflow*`、`/api/v1/tickets/{id}/cc`、
`/api/v1/tickets/cc/my` 这 16 条路由此前由 `RequirePermission("workflow", "read"|"write")` 守护。
`workflow:read`/`workflow:write` 在权限目录里的语义是**流程定义管理**（同一码还守着
`POST /bpmn/ai/generate` 与 `/bpmn/ai/templates/*/publish`），而这几条路由的动作对象是某一张工单。
两套语义共用一个码，实测（v1.6.21 prod）结果是双向失效：

- `agent`/`manager` 不持 `workflow:*`，工单详情流转面板与批准/接单/拒绝/解决**全部 403/`2003`**，
  但界面照常渲染按钮；反而 `end_user` 因持有 `workflow:read` 能看到自己工单的进度。
- 要给一线角色开结单能力，就必须连带授予流程模板发布权。

现按工单动作归位：

| 路由 | 旧权限码 | 新权限码 |
|:---|:---|:---|
| `GET /tickets/{id}/workflow/state`、`state-v2`、`workflow-history`、`workflow_records`、`{id}/cc`、`/cc/my` | `workflow:read` | `ticket:read` |
| `POST /tickets/workflow/accept`、`forward`、`cc` | `workflow:write` | `ticket:assign` |
| `POST /tickets/workflow/approve`、`reject` | `workflow:write` | `ticket:approve`（新增权限码） |
| `POST /tickets/workflow/resolve` | `workflow:write` | `ticket:resolve` |
| `POST /tickets/workflow/close`、`reopen` | `workflow:write` | `ticket:close` |
| `POST /tickets/workflow/withdraw` | `workflow:write` | `ticket:update` |

对自部署方的影响：

- **内置角色无需手工干预**：`agent`/`manager`/`technician`/`it_admin` 的基线已补齐对应 `ticket:*` 码，
  角色权限播种只增不减，升级重启后自动收敛。
- **租户自建角色按 `workflow:*` 授权的会断**：例如某租户给自定义"服务台组"只发了 `workflow:write`，
  升级后该组不能再操作工单流转，需改授 `ticket:assign`/`ticket:approve`/`ticket:resolve`/`ticket:close`。
- **两处刻意的能力收回**：`change_manager` 此前借 `workflow:write` 可操作工单流转，现按角色职责不再授予；
  `service_catalog_admin` 此前借 `workflow:read` 可读工单流转进度，现无 `ticket:read` 故不可读。
  需要保留的租户可手工授予对应 `ticket:*` 码。
- `workflow:read`/`workflow:write` 现在只表示流程定义管理，与工单数据面完全解耦。

**验证**

```bash
cd itsm-backend && go test -count=1 ./middleware/ -run 'TestTicketWorkflowRoutes|TestTicketFlowRoles'
cd itsm-frontend && npx jest src/components/ticket/__tests__/TicketDetailActionPermissions.test.tsx --coverage=false
```

### 1.51 工作台 KPI 改为按登录者数据范围统计，并取消捏造环比（2026-10-21，行为变更）

`GET /api/v1/dashboard/overview`、`/kpi-metrics` 的工单类指标此前只按租户统计，与坐席实际能看到的
工单集合不是同一范围；同时环比字段是推导出来的假值——上期窗口没有样本时会被折算成 `+100%`，
`overdue-tickets` 的变化值甚至写死为 `3`。接口字段是新增（向后兼容），但**显示的数字会变**：

- `agent`/`manager`/`technician` 等一线角色升级后，工作台工单数会**下降**到本人创建或受理的集合，
  与 `/tickets` 列表、`/tickets/stats` 完全一致（同一 `datascope.ForTicketReader` 判定）。
  管理员与租户管理员仍为租户全量。需要给一线角色看全租户口径时，调整该角色的数据范围而不是改前端。
- KPI DTO 新增 `comparable`（是否有可比上期基线）与 `scope`（`tenant` / `own`）。
  `comparable:false` 时 `change` 恒为 `0`、`trend`/`changeType` 恒为 `stable`。
- 待处理、处理中、超时是时点存量，库里没有上月末快照，**恒不再显示环比**；
  自建看板如果直接消费这些字段，请按 `comparable` 分支渲染，不要继续用 `change !== undefined` 判断。
- 图表区（趋势、团队负载、事件分布、高峰时段）本期仍为租户级口径，前端已在工作台显式标注。

**验证**

```bash
cd itsm-backend && go test -count=1 ./service/ -run 'TestDashboardService_KPI|TestDashboardRepository_KPI'
cd itsm-backend && go test -count=1 ./handlers/ -run TestDashboard
cd itsm-frontend && npx jest --coverage=false --testPathPattern "dashboard/__tests__/(KPICards|useDashboardData)"
```

### 1.52 工单模板配置面：`it_admin` 补授权，`isActive`/`workflowSteps` 真正生效（2026-10-21，行为变更）

`/tickets/templates` 页此前有两类「点了没反应」：

- **权限**：`it_admin` 只有 `ticket_template:read`，能看不能改——「配置模板」这项职责落在只读权限面上，
  保存必然 403。现补 `ticket_template:create`/`ticket_template:update`（仍不含 `delete`，抹掉存量模板留给
  租户管理员与目录管理员）。内置角色升级后由权限播种自动收敛；**租户自建角色**若也勾了模板读，需要手工补写码。
- **模板状态开关与工作流步骤**：创建/更新请求在 handler 重组时只带 6 个字段，`isActive` 与 `workflowSteps`
  被丢弃，服务层又把创建的 `isActive` 写死 `true`、停用只能靠一个 `json:"-"` 的内部标志。因此表单里的
  「模板状态」提交停用仍得到启用模板，复制一个停用模板会得到启用副本，前端类型声明的 `workflowSteps`
  永远存不进库。现在 `dto.TicketTemplate.isActive` 是指针：不传按启用创建（保持历史默认），显式 `false`
  真实落库，PUT 与 `PATCH /templates/{id}/status` 两条停用路径结果一致；`workflowSteps` 会持久化并在响应回显。
- **列表全量**：`GET /api/v1/tickets/templates` 的服务端实现在无分页信封的情况下写死 `PageSize=100`，
  第 101 个模板既不出现也不体现在 `total` 上。现在按契约真实返回全量（模板是配置数据，租户级量级可控）。

**验证**

```bash
cd itsm-backend && go test -count=1 ./middleware/ -run TestTicketTemplate
cd itsm-backend && go test -count=1 ./handlers/ticket/ -run TestTemplateRoutes
```

### 1.53 工单响应的人名改为服务端投影，删除从未赋值的 `requester`/`assignee` 对象（2026-10-21，破坏性：字段删除 + 字段新增）

`dto.TicketResponse` 声明过 `requester`/`assignee` 两个用户对象，但 15 个响应出口从未给它们赋值，
所以这个字段在真实响应里恒为 `null`（`omitempty` 下直接消失）。前端拿不到名字，只能另开
`GET /api/v1/users?pageSize=100` 全量通讯录去猜，或者把已派工单渲染成「未分配」。

**变更**

- 删除 `TicketResponse.requester` / `TicketResponse.assignee` 与 `dto.UserBasicInfo`（连带删除唯一写它们的
  `ToTicketResponseWithUsers`）。工单接口不再返回任何用户对象，也不返回 `username`/`email`/`phone`/`role`。
- 新增 `TicketResponse.requesterName` / `assigneeName`：由 `handlers/ticket` 的 `GetUserNamesByIDs`
  按**当前租户**批量投影（单条一次、一页一次，ID 去重，只 `SELECT id, name`）。查询失败只降级为不显示姓名，
  不影响工单本身可读。
- 无数据库迁移。姓名来源仍是 `users.name`（`NotEmpty`，不存在空显示名的存量行）。

**升级影响**

- 外部调用方若按 `requester.name` / `assignee.username` 取值，需改读 `requesterName` / `assigneeName`。
- **跨租户与已删除的用户 ID 不会返回姓名**：`assigneeId` 照常返回，`assigneeName` 缺省。前端统一用
  `displayUserName(name, id, emptyLabel)`（`src/lib/formatters.ts`）：有姓名显示姓名，只有 ID 显示 `用户 #<id>`，
  两者都没有才显示「未分配」。不要把「只有 ID」折叠成「未分配」——那是把数据缺失冒充成业务状态。
- 需要用户目录（邮箱、部门、可选处理人列表）请显式走 `GET /api/v1/users`，工单接口不再顺带外泄。
  工单详情页已改为只在持有 `ticket:assign` 且真的打开分配/抄送弹窗时才拉通讯录。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/ticket/ -run TestTicket
cd itsm-frontend && npx jest --coverage=false --runInBand TicketDetailUserNames
```

已知遗留：MSP 客户工单列表接口尚未接入同一投影，前端已如实显示 `用户 #id`（见 CHANGELOG「工单列表/详情
把已派工单显示成未分配」条目的遗留说明）。

### 1.54 问题 SLA 与评论从 503 unready 转真实契约（2026-10-21，行为变更：503→200 + 新表）

`GET /api/v1/problems/:id/sla` 与 `GET/POST /api/v1/problems/:id/comments` 此前恒定返回 `503/5003`
（unready），这是能力契约明写的「唯一阻断 GA 的项」。本次接入真实实现：

**SLA**

- 问题创建即按 `service_type="problem"` + 优先级匹配 SLA 定义，写入 `sla_states`
  （`aggregate_type="problem"`，与工单/事件同一引擎同一多态表）；问题进入 `resolved`/`closed`
  时打解决时间戳；SLA monitor 周期扫描与违规创建覆盖 problem。
- **`bound=false` 契约**：租户无 problem 类型定义或优先级无匹配时问题不绑定 SLA，
  响应 `{bound:false, status:"unbound"}`。与工单不同——工单无匹配时回落隐藏默认 60/480 分钟，
  问题域有意不套用，避免升级后存量问题瞬间全部违规。调用方必须把 `bound=false` 与
  `status="active"` 区分开。
- `Store.RecordResolution` 语义修正：`resolved_at` 已存在的记录（迟到解决）不再被改写为 `met`，
  违规事实不因迟到解决被抹除。

**评论**

- 新表 `problem_comments`（迁移 `20261021_create_problem_comments.sql`），`GET` 分页时间正序、
  `POST` 建评（`isInternal`/`mentions`/`attachments`）。无 update/delete（与 incident 评论同一取舍）。
- 跨租户 `problem_id` 统一 `404`/`4004`，不暴露 ID 可枚举信号。
- `userName` 服务端投影（与工单同一口径）。

**升级影响**

- 升级前集成方若按 503 契约做了显式降级，现在会收到 `200`——请改按 `bound`/`status` 字段判断。
- 需要数据库迁移：`20261021_create_problem_comments.sql`（Ent 自动迁移同样会建表）。
- 想让问题绑定 SLA 的租户，需在 SLA 定义中配置 `service_type="problem"` 的定义并按优先级匹配。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/problem/ ./service/sla/
```

### 1.56 问题→知识沉淀闭环（2026-10-22，新端点 + 迁移）

**新增端点**

- `POST /api/v1/problems/:id/knowledge`：把问题沉淀为知识草稿。请求体全字段可选（`{title?, category?, tags?}`），空值用问题单内容兜底；产物为 `draft`，发布须过知识评审流。权限 `knowledge:write`（动作语义是「创建知识」）。
- `GET /api/v1/problems/:id/knowledge`：反查该问题沉淀的知识文章（含草稿，创建时间倒序）。权限 `knowledge:read`。
- 质量门：问题既无根因也无解决方案时沉淀 `422`/`4220`（无复用价值的空壳文章会污染 RAG 语料）。
- 跨租户 `problem_id` 在两个方向统一 `404`/`4004`；知识仓储未装配时沉淀 `503`/`5003`。
- `GET /problem-investigation/problems/:id/summary` 的 `KnowledgeArticles` 字段自此有真实数据（此前恒为空数组）。

**迁移**：`20261022_knowledge_source_problem.sql` —— `knowledge_articles` 增补可空列 `source_problem_id` + 索引 `(tenant_id, source_problem_id)`，幂等可重复执行。裸 ID 引用而非外键：问题删除不级联删知识（沉淀产物是独立资产）。

**消费方注意**：知识文章响应新增 `sourceProblemId` 字段（`omitempty`）；沉淀不是发布——需要对外可见仍要走既有评审端点（`/knowledge/articles/:id/review/submit` → `approve` → `publish`）。

**验证**

```bash
cd itsm-backend && go test -count=1 ./router/ -run TestProblemKnowledgeRouteContract
```

### 1.55 预览域收口批次：服务请求 SLA、变更提交门禁、企微/钉钉连接器转正（2026-10-21，行为变更）

**服务请求 SLA（新端点 + 新写入路径）**

- 服务请求创建即按 `service_type="service_request"` 写入 `sla_states`（与工单/事件/问题同一引擎）。服务请求无 priority 字段，SLA 定义按 service_type 不带优先级匹配；**无匹配定义不绑定**（不套用隐藏默认值），`GET /api/v1/service-requests/:id/sla` 的 `bound=false` 如实回答。
- not-found 契约与该域一致：HTTP 200 + 业务码 404、无 data（不暴露存在性）。
- 想让服务请求计时：在 SLA 定义中配置 `service_type="service_request"` 的定义即可，monitor 自动纳入扫描。

**变更提交门禁（行为变更：此前可提交的现在会被拦）**

- 影响摘要成为提交审批的后端门禁：受影响 CI 命中关键 CI、或关联未关闭事件时，**风险等级必须显式设为 `high`** 才能提交（422）。此前影响摘要只在前端提示，low/medium 风险也能直接提交。
- 进入 `scheduled` 状态时复查排期窗口冲突：审批后修改排期时间到与活跃变更同 CI 时间重叠的窗口会被 422 拦截。
- 两道门禁查询失败均降级放行（best-effort）但留 Warn 日志；被拦截的提交会给出具体补齐指引。

**企微/钉钉连接器转正（Disabled→Pilot）**

- capability 矩阵不再把两渠道标为「未包含在商业发布」；部署就绪改由环境变量申报：`ITSM_WECOM_READY=true` / `ITSM_DINGTALK_READY=true`（与 `ITSM_FEISHU_READY` 同款门控）。未设置时矩阵显示「部署依赖未就绪」，代码能力不隐藏。
- 企微配置：`corp_id` + `corp_secret` + `agent_id` + 回调 `callback_token`/`encoding_aes_key`；钉钉配置：`app_key` + `app_secret` + `agent_id`（加签机器人另需 secret）。渠道诊断 `GET /notifications/channels` 可直接查看两渠道装配与健康状态。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/service_request/ ./handlers/change/ ./handlers/capability/ ./router/ -run "SLA|ImpactGate|Capability|Connector"
```

### 1.56 交付任务失败恢复：执行权守卫、重试与人工接管（2026-10-21，行为变更 + 新表字段）

**行为变更：已完成任务不能再执行**

- `POST /api/v1/provisioning-tasks/:id/execute` 对已 `succeeded` 的任务返回 **409/`4090`「该交付任务已完成，不能重复执行」**（此前会重新跑一遍 provider，等于重复创建云资源）。对 `running` 任务返回 409「正在执行中」。
- 集成方若把「重复调用 execute」当作幂等重试手段，请改用 `retry`（见下）。两者语义不同：`execute` 是执行一次，`retry` 是重新排队。

**新端点**

- `POST /api/v1/provisioning-tasks/:id/retry`（`service_request:write`，请求体 `{reason?}`）：把 `failed` 任务重新排队，返回 `status=pending`；受 `maxAttempts`（5）约束；每次尝试独立幂等键。同时把服务请求从 `failed` 拉回 `provisioning`。
- `POST /api/v1/provisioning-tasks/:id/resolve`（`service_request:write`，请求体 `{outcome, note}`）：人工接管。`outcome` 仅 `delivered|failed`，`note` **必填**（判定依据，用于审计）。仅 `failed`/`pending` 可判定。

**新增字段**

- `provisioning_tasks`：`attempt_count`（默认 0）、`last_attempt_at`、`resolved_by_user_id`、`resolution_note`。全部可空或带默认值，**存量行无需回填**。
- 任务响应新增 `attemptCount`/`maxAttempts`/`lastAttemptAt`/`resolvedByUserId`/`resolutionNote`。前端据此决定是否显示「重试」按钮。

**升级影响**

- 需要数据库迁移：`20261021_provisioning_task_recovery.sql`（Ent 自动迁移同样会加列）。
- 存量 `running` 任务若 `last_attempt_at` 为空，会被租约判定视为「无人持有」并允许重新领取——这是有意的：升级前崩溃留下的僵尸任务必须能自愈。升级前请确认没有正在执行的交付。
- 存量 `failed` 任务 `attempt_count=0`，升级后仍可重试。

**验证**

```bash
cd itsm-backend && go test -count=1 ./service/ -run "Provisioning|ExecuteTask|RetryTask|ResolveTask" && \
  go test -count=1 ./handlers/provisioning/
```


### 1.57 知识发布门禁：发布必须过评审（2026-10-22，行为变更：未过评审 publish 由 200 变 409）

**行为变更：`POST /knowledge/articles/:id/publish` 增加评审门禁**

- `review_status != approved` 的文章调用 publish 返回 **409/`4090`「文章尚未通过评审，不能发布」**。此前该端点直接写 `is_published=true`，等于给评审流开了一条旁路：作者可以绕过「不能自审」（`applyReview` 拒绝作者批自己的稿）把自己写的草稿直接放进 RAG——空壳内容进语料正是 422 质量门要防的事。
- 正确路径：`POST .../review/submit`（作者送审）→ 由**其他**评审人 `POST .../review/approve`（通过即自动发布，并在**同一事务**内入向量索引）。
- `unpublish` 不设门槛（撤下内容永远是安全方向）；`approved` 内容可 unpublish 后再 publish 恢复。
- 已发布文章的重复 publish 改为幂等：不再重复产生向量索引任务。

**集成方影响**

- 若有自动化脚本或外部集成直接调用 publish 去发布草稿，升级后会收到 409，需改为 submit→approve 流程。
- 前端详情页同步调整：草稿展示「提交评审」，`under_review` 只给禁用提示，`approved` 且未发布才给「发布文章」；知识库此前缺少的「作者送审」入口一并补上（审批页只有 approve/reject）。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/knowledge/ -run "PublishRequiresApprovedReview|ApprovePublishes|UnpublishAlwaysAllowed|DraftNotRetrievable"
cd itsm-frontend && npx jest --coverage=false --runInBand ArticleDetail
```

### 1.58 变更审批会签门禁 + 终态收口原子化（2026-10-22，行为变更 + 事务语义修正）

**行为变更一：`POST /changes/{id}/approve` 不再"一票即批准"**

会签（`parallel`/`all`）、N of M 阈值与多级审批链的条件此前只写在**无路由**的 legacy 入口里，
生产路径（`TransitionStatus`）在完成 BPMN 待办后直接把状态 CAS 成 `approved`。结果是：
两人会签的变更，第一位审批人批准后整单即进入 `approved`，第二位审批人的待办形同虚设。

现在按审批链求值：

| 场景 | 变更前 | 变更后 |
|---|---|---|
| 会签 2 人，只批 1 票 | `200` + `approved`（缺陷） | `200` + 仍为 `pending`，该票已写入审计表 |
| 会签 2 人，2 票齐 | `200` + `approved` | `200` + `approved` |
| 3 人链阈值 2，只批 1 票 | `200` + `approved`（缺陷） | `200` + 仍为 `pending` |
| 多级链只批第 1 级 | `200` + `approved`（缺陷） | `200` + 仍为 `pending` |
| 链上已有驳回票，再调 approve | `200` + `approved` | `409`（`ErrInvalidTransition`） |

**集成方影响**：若自动化脚本以"调一次 approve 就拿到 `approved`"为前提，会签/多级链下会
拿到 `200` + `pending`。请读取响应体 `data.status` 判定，不要只看 HTTP 码；未达阈值时不要重试
（重复审批会因"不是待办审批人"返回 403）。

**行为变更二：终态流转的审批链收口进同一事务**

`reject` / `complete` / `cancel` / `rollback` / `close` 在**同一事务**内把残留 `pending`
审批链节点置为 `obsolete`。此前收口在 `commit` 之后用全局 rawDB 执行、失败只记日志，会留下
"变更已终态、审批链仍 pending"的半写状态（审批人待办里永远挂着已终结的单）。现在收口失败
整体回滚并返回错误——不会再出现状态成功、链未收口的部分成功。

**行为变更三：删除无路由的 legacy 审批写入口**

`Service.ProcessApproval` 与 `Repository.UpdateApprovalRecord` 已删除（零调用点、无路由）。
它绕过 BPMN 桥接、把"改审批记录 / 改变更状态 / 收口审批链"分成三段各自成事务。
若你方的二次开发代码调用了这两个 Go 方法，需改为调用 `Service.TransitionStatus`。

**已知边界**：变更未绑定运行中流程实例时（纯业务回退），审批决定不落
`ProcessApprovalDecision`，会签无法求值。该边界在 **1.59** 收紧为失败关闭——
不再"按单票批准"，本批只保证主路径正确，回退路径的缺口见下一节。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/change/ -run "TransitionStatus_ParallelQuorum|TransitionStatus_ThresholdNotMet|TransitionStatus_RejectedDecisionBlocksApprove|TransitionStatus_Reject_ClosesChainsSameTx|TransitionStatus_ChainCloseFailure|EvaluateApprovalQuorum"
```

### 1.59 会签门禁补齐回退路径：缺流程模板时改为失败关闭（2026-10-22，行为变更：未集齐由 200+approved 变 409）

1.58 修好了"有流程实例"的主路径，但留了一个同源缺口：变更**没有绑定运行中的流程实例**
时（`approvalBridge` 为 nil，或桥接返回 `handled=false`），审批决定无处落库，
会签票无法累积，代码退回"桥接后无条件 CAS `approved`"。效果与 1.58 修复前一样——
会签链在缺少流程模板的租户上仍被一个人批掉，只是原因从"逻辑缺失"换成了"配置缺失"。

现在该路径按「当前这一票」求值，不够就失败关闭：

| 场景（均无运行中流程实例） | 变更前 | 变更后 |
|---|---|---|
| 会签 2 人，批 1 票 | `200` + `approved`（缺陷） | `409`（`ErrQuorumRequiresWorkflow`） |
| 多级链只批第 1 级 | `200` + `approved`（缺陷） | `409` |
| 单审批人链 | `200` + `approved` | `200` + `approved`（不变） |
| 或签 2 候选取 1 票 | `200` + `approved` | `200` + `approved`（不变） |
| 未配置审批链（预授权/紧急） | `200` + `approved` | `200` + `approved`（不变） |

**为什么不补写决策行**：`ProcessApprovalDecision` 的 `process_instance_id` /
`process_task_id` / `process_node_key` / `task_id` 都是流程事实，回退路径里没有这些东西，
凭空造一个等于往不可变审计表写假账，事后无法与真实流程对账。

**升级动作**：需要会签 / N of M / 多级审批的租户，必须为对应变更类型配置审批流程模板；
否则审批人调用 `POST /changes/{id}/approve` 会拿到 `409` 与可行动提示（提示文案包含
"配置审批流程模板"）。只做单级单审批的租户无需任何动作。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/change/ -run "QuorumWithoutWorkflowInstance|SingleVoteSufficientWithoutInstance|QuorumWithoutEntClient|NoBoundInstanceFallsBack"
```

### 1.60 变更实施结果留痕：新增 `/fail`，失败与回滚必须写原因（2026-10-22，新端点 + 行为变更 + 新列）

**背景**：状态机一直允许 `in_progress|failed → failed`，`GET /changes/stats` 也有 `failed`
计数，但**没有任何 API 入口**能把变更推进到 `failed`。于是实施失败的变更只能被报成
`completed`（"成功率"虚高）或直接 `rolled_back`（失败原因与回滚原因混为一谈）。
同时 `TransitionStatus` 的 `reason` 只被审批桥接消费，非审批流转的理由**完全不落库**——
审计只能看到"状态从 in_progress 变成 rolled_back"，看不到为什么。

**变更一：新增 `POST /api/v1/changes/{id}/fail`**（权限码 `change:write`）

`failed` 不是死胡同：`failed → scheduled`（重新排期）、`failed → rolled_back`、`failed → cancelled`
都是合法迁移。`GET /changes/stats` 的 `failed` 计数从"永远为 0"变成真实来源。

**变更二：`fail` / `rollback` 必须填写原因**

| 场景 | 变更前 | 变更后 |
|---|---|---|
| `POST /changes/{id}/fail` | 端点不存在 | `200`，状态 `failed` + `outcomeNote` |
| `POST /changes/{id}/fail` 不带原因 | — | `400`（`1002`）+ 指出缺原因及其用途 |
| `POST /changes/{id}/rollback` 不带原因 | `200`，原因丢弃 | `400`（`1002`） |
| `POST /changes/{id}/complete` 带原因 | 原因丢弃 | 写入 `outcomeNote`（可选） |

请求体字段 `reason` 与 `comment` 等价（`comment` 优先，空则取 `reason`）。

**变更三：`changes` 新增列 `outcome_note`，创建 PIR 收紧状态门禁**

- 迁移 `itsm-backend/migrations/20261022_change_outcome_note.sql`（`ADD COLUMN IF NOT EXISTS`，幂等）。
  auto-migrate 会自动加列；只跑版本化迁移的库请执行该文件。
- `GET /changes/{id}` 响应新增 `outcomeNote`；`outcome_note` 与状态在**同一条 UPDATE** 落库。
- `POST /changes/{id}/pir` 此前对任何状态开放（草稿也能建 PIR，把"实施成功率"指标搞乱），
  现在只接受 `completed` / `rolled_back` / `failed`，其余返回 `409` +「尚未实施完成」。

**集成方影响**：脚本若调用 `/rollback` 不带原因会开始收到 `400`；把回滚原因放进
`{"comment": "..."}` 同样生效。以 `completed` 记录实施失败的脚本应改调 `/fail`——
否则失败率指标与 PIR 结论仍然是错的。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/change/ -run "FailRequiresReason|RollbackRequiresReason|FailRecordsOutcomeNote|RollbackRecordsOutcomeNote|FailedCanRescheduleOrRollback"
cd itsm-backend && go test -count=1 ./service/ -run "CreatePIR_"
```

### 1.61 变更回滚清单：失败可回退从「一次状态翻转」变成「逐项确认」（2026-10-22，新端点 + 新表 + 新门禁）

**背景**：能力契约链路 C（受控变更）的最后一条上线门禁是「失败可回退」。此前它只落在一次
状态翻转上——`rollback_plan` 是一段自由文本，提交门禁只校验非空；写了几步、走到第几步、
每步成没成，系统一概不知。审计只能看到「状态从 in_progress 变成 rolled_back」，而真实事故里
最难回答的正是：回滚到第几步了？哪一步没回成？谁确认的？PIR 的「影响是否已复原」因此只能靠记忆填。

**变更一：新增 `change_rollback_steps` 表（一行一步）**

迁移 `itsm-backend/migrations/20261022_change_rollback_steps.sql`（`CREATE TABLE IF NOT EXISTS`，幂等）。
每步带 `status`（`pending`/`done`/`skipped`/`failed`）、`note`、`resolved_by`、`resolved_at`，
并有 `(change_id, step_no)` 唯一索引与 `(tenant_id, change_id, step_no)` 查询索引。

> 不复用 007 迁移预建的 `change_rollback_plans.rollback_steps`（JSONB）：逐项确认需要每步独立的
> 状态/备注/确认人/时间，并要求按行做租户谓词更新与并发 CAS。JSONB 数组只能整段覆盖，
> 并发确认会互相踩踏，也拿不到「谁在什么时候确认了第 3 步」这一行级事实。
> （`change_rollback_plans` / `change_rollback_executions` 至今零 Go 引用的空表，本版仍未使用。）

**变更二：新增三个端点**

| 端点 | 权限码 | 说明 |
|---|---|---|
| `GET /changes/{id}/rollback-steps` | `change:read` | 按 `stepNo` 升序返回清单 |
| `PUT /changes/{id}/rollback-steps` | `change:write` | 覆盖式编排，`{"steps":["摘流量","回滚镜像"]}` |
| `POST /changes/{id}/rollback-steps/{stepId}` | `change:rollback` | `{"status":"done\|skipped\|failed\|pending","note":"..."}` |

`GET /changes/{id}` 响应新增 `rollbackSteps`（`resolved` 为派生字段）。`status=pending` 表示撤销误点。

**变更三：`rolled_back` 增加门禁（行为变更）**

| 场景 | 变更前 | 变更后 |
|---|---|---|
| 清单存在且仍有 `pending` 步骤时回滚 | `200`（无证据也照样"已回滚"） | `422`（`ErrRollbackStepsUnresolved`），文案点出还差哪几步，状态不动 |
| 清单全部已确认（含 `failed`） | `200` | `200`（`failed` 也算确认：回滚失败是真实结果） |
| 没有清单 | `200` | `200`——应急回滚不能被「你还没编排清单」挡住 |
| 清单读取失败 | `200` | 拒绝（失败关闭：读不到就无法证明已走完，而回滚不可逆） |
| 实施开始后改清单 | — | `409`（`ErrRollbackChecklistLocked`）：否则「清空清单→点回滚」即可绕过门禁 |
| 重复确认同一步 | — | `409`，文案说明已被谁于何时确认，不覆盖前人结论 |

**集成方影响**：已有变更都没有清单，回滚行为不变。若脚本先 `PUT /rollback-steps` 再回滚，
必须先把每步确认完，否则会收到 `422`；不想留证据的应急场景不要创建清单。

**刻意不做的事**：不提供「由 ITSM 执行回滚脚本」。回滚多在生产高危路径（数据库恢复、流量切换），
代跑脚本的风险远大于收益；本版承诺的是「可编排、可逐项确认、可审计」，执行仍由人或既定 runbook 完成。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/change/ -run "RollbackBlockedByPendingStep|RollbackAllowedWhenAllStepsResolved|RollbackWithoutChecklistStillAllowed|RollbackChecklistReadFailureFailsClosed|ReplaceRollbackSteps|ResolveRollbackStep|RollbackStepRepository|ValidateRollbackChecklist"
cd itsm-frontend && npx jest src/components/change/__tests__/ChangeDetailChecklist.test.tsx
```

注入回归：临时摘掉 `TransitionStatus` 里的 `validateRollbackChecklist` 调用，
`RollbackBlockedByPendingStep` 与 `RollbackChecklistReadFailureFailsClosed` 均转红（断言"不得标记已回滚"），
恢复后全绿——测试锁定的是门禁本身，不是管道。

### 1.62 连接器健康面跨租户收口（2026-10-22，行为变更：响应形状 + 探测范围）

**缺陷**：`GET /connectors/health` 用的是 `Manager.HealthCheckAll`。任何持 `connector:read` 的租户都能：

1. 读到**全部租户**连接器的 `name/provider/ok`（响应以 `tenantID/name/provider` 为键）；
2. 借一次请求让服务端去**拨号**别家租户的 SMTP / 飞书 / 钉钉端点（健康检查是真实拨号，5 秒超时）——
   等于给普通租户一个跨租户连通性探针。

同一缺陷也在 `GET /connectors`、`GET /connectors/configs`、`GET /connectors/lifecycle` 与
`POST /connectors/configs` 的响应里（这几处输出自身按租户过滤，但**拨号**是全租户的）。

修法早已写好却从未接线：`Manager.HealthCheckTenant` 带着"不能借健康检查探测别家端点"的注释，
`Handler.TenantHealth` 也做了租户过滤，两者都是**零路由引用**的死代码。

**行为变更**

| 项 | 变更前 | 变更后 |
|---|---|---|
| 探测范围 | 全租户实例 | 仅认证租户实例（`HealthCheckTenant`） |
| 响应形状 | `map["<tenantId>/<name>/<provider>"] → {ok,...}` | `{tenantId, items:[{name, provider, ok, latencyMs, message, checkedAt, extra}], checkedAt}` |
| 排序 | map 无序 | 按 `name`、`provider` 升序（便于对比/快照） |
| 其他四个读面 | `HealthCheckAll` | `HealthCheckTenant`（响应形状不变） |

**顺带修掉的前端缺陷**：管理页取健康状态写的是 `health[`${0}/${name}/${provider}`]`，租户号被硬编码成 `0`
（实际是 `1`），所以键永远匹配不上 —— **健康状态列从未显示过真实结果**，一直回落到"已启用"的绿标。
现在按 `name`/`provider` 定位，实例异常会显示红标。

**集成方影响**：直接解析 `map` 形态的脚本会取不到值（本来也只能靠猜租户号）。
改读 `data.items[]`，用 `name` + `provider` 匹配即可；只关心"某个连接器通不通"的调用方也可以直接读
`GET /connectors`（`installed`/`enabled`/`healthy` 字段一直是对的）。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/connector/ -run "Health_OnlyProbesCurrentTenant|ConnectorReadEndpoints_OnlyProbeCurrentTenant|Health_ItemsSortedAndIdentifiable"
cd itsm-frontend && npx jest --coverage=false 'app/\(main\)/admin/connectors'
```

负证明：`health_scope_test.go` 用计数桩连接器，租户 1 发请求时断言租户 2 的 `HealthCheck` 调用次数为 `0`
——把 `HealthCheckTenant` 换回 `HealthCheckAll` 该用例立刻转红；前端用例在旧取值方式下也会红（状态列恒为"已启用"）。

### 1.63 连接器凭据轮换接线（2026-10-22，新端点 + 语义修正）

`Handler.RotateSecret` 的实现在仓库里躺了很久——**没有任何路由指向它**，是个只能读不能调的
死代码，契约里「租户密钥轮换」因此一直挂在"待验收"。本版把它接成端点：

```http
POST /api/v1/connectors/configs/{name}/rotate-secret
{ "newCredentials": { "appSecret": "new-secret" } }
```

权限码 `connector:write`；成功写 `audit_log`（`resource=connector`、`action=rotate_secret`）。

**语义修正（三处，都是原实现的坑）**

| 项 | 变更前 | 变更后 |
|---|---|---|
| `gracePeriodHours` | 请求参数 + 写进 `settings.grace_period_at`，但**全仓没有任何代码读它** —— 假的回滚窗口 | **移除**。明确语义：旧凭据立即失效，不存在新旧并行窗口（三家 IM 收发验签都只读一份凭据） |
| `settings` 合并 | 直接改 `manager` 内实例共享的 map → 未落库的 `rotated_at` 进了运行态 | 复制后写入（`cloneSettings`） |
| 落库失败 | `manager.Revoke(cfg)` → 连接器直接不可用 | `manager.Provision(previous)` 恢复旧配置，返回 `5xx` 并提示"已恢复原配置" |
| 初始化失败 | `RespondError` → 500，文案是套话 | `400` + "新凭据无法初始化，已保留原凭据"，并把错误文案里回显的凭据值脱敏成 `******` |
| 审计写入 | `RequestBody` 含 `gracePeriodHours` | 只含连接器/provider/操作人/时间/凭据**键名**；审计失败以 error 留痕但不回滚轮换 |

**集成方影响**：请求体不再接受 `gracePeriodHours`（传了会被忽略，不报错）；响应字段由
`{name, gracePeriodAt, gracePeriodHours, rotated}` 变为 `{name, provider, rotated, rotatedAt, note}`。
该端点此前无路由，无存量调用方。

**操作建议**：轮换前先在对方平台保留旧密钥（飞书/企微/钉钉控制台可重新启用），
因为它会立即失效；需要回退时用旧凭据调一次 `POST /connectors/configs` 覆盖回来。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/connector/ -run "RotateSecret" \
  && go test -count=1 ./router/ -run "ConnectorRotateSecretRouteRegistered|ConnectorRoutes_PermissionPrecheckResolves"
```

覆盖：成功轮换（运行态 + 库 + 审计三方一致、响应与审计都不回显凭据）、空凭据 400、
不存在 404、Init 失败保留原凭据、落库失败恢复运行态且实例存活、无审计器仍成功、审计失败不回滚。
负证明：注释掉路由注册行 → `TestConnectorRotateSecretRouteRegistered` 转红（"credential rotation is unreachable"）。

### 1.64 连接器市场安装闭环：记录状态不再代替运行态（2026-10-22，行为变更：安装/配置/卸载语义）

连接器类商品（`type=connector`）安装时要做两件事：写 `tenant_installations` 记录，
把实例注册进 `connector.Manager`。旧实现只保证第一件——`provisionConnector` 的错误被
`logger.Warnw` 吞掉后照样把状态置 `active`：

```go
// 旧实现（已删除）
if err := s.provisionConnector(...); err != nil {
    s.logger.Warnw("Connector provisioning failed during install", ...)
    // 不阻塞安装流程 ← 记录成了 active，运行态里根本没有这个实例
}
installation = ...SetStatus(StatusActive).Save(ctx)
```

后果是故障现场与管理界面相反：市场页显示「已安装」，而发送消息、回调、通知投递全部
失败，排障方向被误导。同一个病还有三处变体：配置更新（成功落库后才 provision，失败
只 Warn）、卸载（`Revoke` 失败只 Warn，记录照样 uninstalled）、卸载后重装（复用历史
记录时**完全不 provision**，直接置 active）。

**现在的语义**

| 动作 | 变更前 | 变更后 |
|---|---|---|
| 安装 | provision 失败 → `active`（静默） | `200` + `status=failed` + `error_message`（真实原因），响应 message 提示补配置 |
| 重复安装（记录 `failed`/`installing`） | 幂等短路，返回那条永远起不来的记录 | **视为重试**，重新注册，成功即 `active` |
| 卸载后重装 | 复用历史记录并直接 `active`，不注册 | 复用记录但重置为 `installing` 后走统一注册路径 |
| 更新配置 | 先落库再 provision，失败只 Warn → 「库是新凭据、内存是旧凭据」 | **先 provision 成功再落库**；失败 `409`，库内保留上一份可用配置 |
| 更新配置（记录原为 `failed`） | 状态不动，永远 failed | 注册成功即转 `active` 并清空 `error_message`（补配置即闭环） |
| 卸载 | `Revoke` 失败只 Warn，记录照样 `uninstalled` | 按 `name` 复查运行态，残留即 `409` 且**记录保持原状态** |

**为什么安装失败返回 200 而不是 4xx**：安装记录确实被创建了，`409`/`500` 会让人以为
什么都没发生。返回 `200 + failed` 让前端能显示「已安装但未就绪 + 原因」，安装痕迹也不丢。

**集成方影响**：`POST /marketplace/items/{id}/install` 的响应 `status` 现在可能为
`failed`（此前恒为 `active`），调用方**必须检查** `status`/`errorMessage`，不能只看 HTTP 码。
`PUT /marketplace/installations/{id}/config` 与 `POST .../uninstall` 新增 `409` 响应。

**验证**

```bash
cd itsm-backend && go test -count=1 ./service/marketplace/ ./handlers/marketplace/
```

覆盖：缺凭据安装 → `failed` 且运行态无实例、成功安装 → `active` 且有实例、`failed`
状态重复安装 → 重试成功且复用同一记录、补配置 → `failed` 转 `active`、配置更新失败 →
库保留旧凭据且旧实例存活、正常卸载 → 实例消失、残留实例卸载 → `409` 且记录不变、
卸载后重装 → 仍走注册（缺凭据时为 `failed`），以及 handler 层两例（`200 + failed` payload、
配置失败 `409` 文案含「已保留原配置」）。

负证明（三处逐一注入并恢复）：把安装失败改回「Warn 后照样置 active」→ 两个安装用例转红；
把配置更新改回静默 → 配置用例转红（`expected ErrMarketplaceConnectorNotReady, got <nil>`）；
去掉卸载后的运行态复查 → 残留用例转红；删掉 handler 的「未就绪」分支 → 用例转红并暴露
旧行为正是 `500 {"code":5001,"message":"安装组件失败"}`。

### 1.65 入站回调去重收口：飞书的重放防护其实没接线（2026-10-22，行为变更：回调去重 + 失败可重投）

飞书 webhook 的去重一直用 Handler 私有的 `map[string]time.Time`，而 `connector.InboundDedup`
（持久化到 `connector_inbound_dedup` 表）虽然被 `SetInboundDedup` 注入，**从未被读取过**——
与健康面、密钥轮换同一个病：能力写了、没接线。企微/钉钉早已用持久化版本，飞书是唯一例外。

后果：进程重启后 nonce 表清零，多副本部署时各存一份，同一事件会被重复处理；而飞书的
`task_event` 是全仓唯一会真正改写业务数据的入站路径（同步任务），重复执行就是重复建/改任务。

顺带发现两处配套缺陷：

| 缺陷 | 变更前 | 变更后 |
|---|---|---|
| 过期行覆盖 | schema 注释承诺「`expires_at` 后允许覆盖」，但唯一约束不会随时间消失，只能靠 `CleanupExpired` —— 而它**零生产调用点**（只有单测调）。清理一旦停摆，同一 `event_id` 永久判重复 | 命中唯一约束时先删掉已过期的同一行再重试一次；不依赖后台任务健康度 |
| 表只增不减 | `CleanupExpired` 无调用方 | 后台任务每 10 分钟清理（`connector-inbound-dedup-cleanup`） |
| 失败重投丢失 | 登记行后若业务处理失败，行仍在 → 平台重投被判「重复」直接 200，事件永久丢失（平台看到的是重复，不会再来第三次） | 新增 `InboundDedup.Forget`：处理失败释放该行再返回 `5xx`，平台重投能重新接管 |

**现在飞书回调的语义**：验签 → ±5 分钟时间窗 → `(tenant_id, "feishu", timestamp:nonce)`
登记去重（持久化）→ 处理 → 成功写 `ok`/`ignored`，失败释放。去重存储不可用时 `500`
fail-closed（放过去重等于允许同一事件被二次执行）。

**集成方影响**：飞书 webhook 在去重存储不可用时从「静默放行」变为 `500`——这是刻意的，
飞书会重试。去重行为对外不可见（重复请求仍然返回成功响应，只是不重复执行业务）。

**验证**

```bash
cd itsm-backend && go test -count=1 ./connector/ ./handlers/feishu/ ./router/
```

覆盖：跨进程重启仍判重复（新 Handler + 新去重器、共享同一 DB——内存 map 做不到这一点）、
租户隔离、失败释放后重投可重新接管、`response_status` 从 `processing` 变为 `ok`、
过期行在清理任务没跑过时也能被覆盖（旧实现必然判重复）。

负证明：删掉 `inboundDedup` 分支退回内存 map → 三个持久化用例全部转红
（"persistent dedup must survive a process restart; the in-memory map cannot"）；
去掉过期覆盖分支 → 过期用例转红。既有 `router` 安全契约（同一 nonce 第二次必须 403）
保持通过——去重仍在 URL Verification 之前，所有回调（含探活）都纳入一次性 nonce。

### 1.66 死信人工重放：从「只有 curl」到产品面，同时堵住重复重试（2026-10-22，行为变更：重试幂等 + 新页面）

命令总线的重放（`/admin/operations/commands/{id}/replay`、`/bulk-replay`）与投递重试
（`/notification-deliveries/{id}/retry`）两个入口后端一直存在，但产品里唯一可点的
「重放」是租户初始化抽屉里的那个按钮——它只覆盖「产品基线安装」这一类命令。
BPMN 服务任务死信、通知投递命令死信、失败投递记录，运维都只能 curl。

这一批补两件事：

**1）新增运维面「管理 → 死信与重放」（`/admin/operations`）**

| Tab | 数据源 | 动作 | 幂等语义 |
|---|---|---|---|
| 命令死信 | `GET /admin/operations/commands?status=dead_letter` | 单条重放 / 按筛选批量重放 | 保留原 `idempotency_key` 与 `fencing_token`，worker 仍按原身份去重，不会与历史成功的业务写入重复 |
| 失败投递 | `GET /notification-deliveries?status=failed` | 单条重试 | 以**新幂等键**入箱，会真实再发一次消息 |

页面顶部共用同一份 `summary`（`deadLetter` / `pending` / `processing` / `stuckLeases`）——
「积压」和「死信」是两种完全不同的处置，混在一起看会导错方向。

**2）投递重试不再幂等漏洞（行为变更）**

`failed` 投递记录刻意保持 `failed`（失败证据可追溯），所以界面上的「重试」按钮永远可点。
此前每次点击都会以新幂等键入一条新命令，每条都真实发送一次：

- 运维排障时连点两下 → 收件人收到两条一模一样的通知；
- 重试成功后记录仍是 `failed`，界面上看不出「已经重试过了」，还会再点第三次。

现在按「重试命令谱系」判定（重试命令的幂等键是 `<原键>:retry:<纳秒>`）：

| 上一次重试的状态 | 结果 |
|---|---|
| `pending` / `processing` | **409**「该投递已有在途重试（命令 #N），请等待结果后再决定是否需要再试」 |
| `succeeded` | **409**「该投递已重试成功（命令 #N），无需再次重试」 |
| `dead_letter` / `cancelled` | 放行——确实没送出去，必须允许再试 |

判定用 `IdempotencyKeyHasPrefix` 查命令表，**并且必须再用精确前缀复核一次**：前缀谓词走的是
SQL `LIKE`，幂等键里常见的 `_` 会被当通配符，`ticket_42_created:retry:` 会命中
`ticketX42Xcreated:retry:`，把无关投递判成「已有在途重试」——那会让这条失败投递永远重试不了。

不新增投递状态字段：命令表已经完整记录重试谱系，给 `notification_deliveries` 加「已重试」
状态会污染投递状态机（`pending/sent/failed` 是投递事实，不是操作历史）。

**集成方影响**：对同一条失败投递重复调用 `retry` 现在返回 `409`（此前每次都返回 `200` 并真实发送）。
需要「无论如何再发一次」的场景请先确认收件目标已修复，再单独发通知，不要指望绕过幂等守卫。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/notification/ ./router/
cd itsm-frontend && npx tsc --noEmit
```

新增 4 例：连点两次第二下 409 且只产生一条重试命令、上一次重试成功后 409、上一次重试
`dead_letter` 时放行、`LIKE` 通配误命中不误判。负证明：把守卫条件短路（`false && blocked`）
→ 前两例转红。

### 1.67 限流与「资源不存在」的响应码修正：403/200 变成 429/404（2026-10-22，行为变更：错误码 + HTTP 状态）

`common.Fail(c, code, msg)` 的第二个参数是**业务码**，HTTP 状态由 `codeStatusPairs` 推导；
未登记的业务码兜底为 HTTP 200。有三处代码直接把 HTTP 状态码当作业务码传入，造成协议层假成功：

| 场景 | 之前 | 现在 |
|---|---|---|
| 登录/普通限流 | 登录 `403` + `2003`（权限不足），普通限流 `200` + `429` | `429` + `4290`，响应含 `retryAfter` |
| `GET /service-requests/:id`（不存在/跨租户） | `200` + `404` | `404` + `4004` |
| `GET /service-requests/:id/sla`（不存在/跨租户） | `200` + `404` | `404` + `4004` |
| 未知 CI 建关系 / 重复关系 / 自环 / 成环 | `500` + `5001`「创建CI关系失败」 | `404` + `4004` / `409` + `4090` / `400` + `1002` / `409` + `4090` |

**集成方影响**

- 依赖 `code === 2003` 判断限流的客户端必须改判 `code === 4290`（或 `HTTP 429`）。
  语义也随之变化：`2003` 表示"没有权限，重试无用"，`4290` 表示"稍后重试"——
  响应仍带 `retryAfter` 秒数。
- 依赖"HTTP 200 + `code:404`"判断服务请求不存在的客户端需同时接受 `HTTP 404`；
  `itsm-cli` 已按业务码统一分类，两种历史形态都能识别为 `not_found`。
- CI 关系创建的失败分支从统一 500 拆分为 400/404/409，错误兜底文案不再是唯一线索。

**验证**

```bash
cd itsm-backend && go test -count=1 ./common/ ./service/ ./handlers/service_request/ ./handlers/ticket/
cd itsm-cli && npm run check
```

### 1.68 变更域第二写路径清零 + 服务目录项绑定校验对称化（2026-10-23，行为变更：无效绑定从静默保存变报错）

**变更域（内部收敛，无 API/迁移/配置变化）**：`ProcessApproval` 删除后遗留的复核器
`checkAndTransitionChange` 整体删除——它自带「读状态 → 独立 CAS」的第二条状态写路径，
无事务、无 BPMN 桥接、不收口审批链；会签/阈值/并发守卫测试全部改走 `TransitionStatus`
生产入口。无事务退化路径（mock/legacy 装配才可达）的终态流转把状态与结果说明合并为
单条条件 UPDATE。自部署用户无感知。

**服务目录项绑定校验对称化（自部署用户需关注）**：`ServiceCatalogItem` 的
`sla_id` 此前**从未被校验**——可以指向不存在的 SLA；Update 可把 `approval_chain_id`/
`sla_id` 改成任意整数、`requires_approval` 置 true 可不携带审批链。这些「配置成功、
消费必失败」的假绑定现在会在保存时报错：

- `sla_id`：必须存在且属于当前租户（否则报 `sla definition not found in tenant`）；
- `approval_chain_id`：必须存在、属于当前租户且为 active；
- `requires_approval=true` 时审批链必填（Update 按合并后的生效值判定，未携带的
  字段沿用库中现值——已有合法绑定的条目改名不受影响）。

此前保存成功的非法绑定不会在升级时被清理，需要自查：

```sql
SELECT id, name, sla_id FROM service_catalog_items
WHERE sla_id > 0 AND sla_id NOT IN (SELECT id FROM sla_definitions);
```

（审批链同理。）查出的脏数据修复方式：更新为合法 ID，或把 `sla_id`/`approval_chain_id`
清零（ent 的 Optional int 字段 0 表示未绑定）。

**验证**

```bash
cd itsm-backend && go test -count=1 ./service/ -run 'Binding' && go test -count=1 ./handlers/change/
```

### 1.69 管理者统一服务质量视图：`GET /api/v1/reports/service-quality`（2026-10-23，新增端点 + 口径版本契约）

报表域预览收口：把散在工作台 KPI、`/reports/sla`、`/reports/incidents`、各单域报表与
analytics 工单统计里的局部指标聚合成一次请求的管理视图。权限 `dashboard:read`（报表
资源统一收敛在 dashboard），无迁移、无配置变更。

**响应结构**（`common.Response.data` 为 `service.ServiceQualityReport`）：

- `metricVersion` / `metricVersions`：**口径版本契约**。任何指标的计算语义变更
  （统计窗口、过滤条件、合规率分母、环比基线）都必须递增对应版本号；下游管理层
  月报与外部对账脚本应以版本号感知口径变化，禁止凭数字猜语义。首版 `1.0`。
- `scope`：KPI 行级口径标注（`tenant` / `own`），与工作台 `/dashboard/overview`
  同一规则（`datascope.ForTicketReader`）——管理者看全租户，坐席看本人。
- `kpi` / `sla` / `incidentDistribution` / `satisfaction` / `ticketTrend` /
  `ticketStats` 六块；空集合恒为 `[]` 而非 `null`。
- `days`：统计窗口，默认 30、钳制 [1, 90]。`ticketStats` 块在 analytics 未装配时
  显式缺省——可见降级，不冒充全量。

**给下游消费方**：如果你此前在前端把多个报表端点的数字自己拼成管理视图，迁移到本
端点后请记录首次接入时的 `metricVersion`；后续升级 CHANGELOG 出现「报表口径版本
递增」字样时，按 UPGRADE 对应小节核对数字含义是否变化。

**导出审计说明**：`POST /api/v1/analytics/export` 的审计由全局审计中间件承载
（`export` 动作 + 请求体摘要入 `audit_logs`），此前契约里「导出审计缺失」的表述
经核实为过度报告，本版已如实收敛。

**验证**

```bash
cd itsm-backend && go test -count=1 ./service/ -run 'TestServiceQualityReport' \
  && go test -count=1 ./handlers/ -run 'TestParseQualityWindow|TestGetServiceQualityUnwired'
```

### 1.70 AI 分诊服务端底账 + 置信度契约收紧（2026-10-23，行为变更：`POST /ai/audit` 越界 confidence 返回 400）

AI 域预览收口（置信度强制化 + 反馈收集）：AI 建议的采纳/拒绝反馈从「前端自报」改为
「服务端底账」，置信度口径统一 0-1 并在入口强制校验。

**分诊 `POST /api/v1/ai/triage` 响应新增字段**（向后兼容，纯新增）：

- `promptVersion`：口径版本，当前 `triage-v1`（分词语义/类别枚举/置信度归一化变更必须递增）。
- `model`：决策链路溯源（`guidance` / `llm` / `keyword`），是「哪条路径给出的建议」，
  不是具体模型名（模型名随配置漂移，不适合做契约）。
- `auditId`：服务端决策底账行 ID。服务端在产出建议时自动写一条 `item_type='ai_audit'`
  行（溯源字段由服务端写入，`accepted=NULL` 未决策）。前端采纳/拒绝改为
  `PATCH /api/v1/ai/audit-logs/{auditId}` 翻转底账——旧后端无 `auditId` 时前端自动
  回退旧的 `POST /ai/audit` 自报路径。底账写失败不阻塞建议返回。

**行为变更（集成方影响）**：`POST /ai/audit` 的 `confidence` 必须落在 `[0,1]`
（`0`/`1` 边界合法），越界返回 400 / `1002`，此前是静默 clamp 到 score 0-100。
非法值进入 evaluator 的置信度校准分桶会把整个桶污染成"低置信"，因此不再容忍。

**顺带修复**：分诊此前调 `Suggest`（内部硬编码 `tenant=1`），Guidance sidecar 拿到
的租户上下文是错的，现改用租户版 `SuggestForTenant`。工单 RCA 响应补
`promptVersion`（`ticket-rca-v1`，与 `incident-rca-v1` 同一契约）；RCA/事件分析的
`ai_analysis_results` 持久化记录此前 `confidence_score` 恒空，现携带真实置信度。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/ai/ ./service/ -run 'TestTriage|TestRecordAudit_Confidence|TestAIResultTrace'
cd itsm-frontend && npx tsc --noEmit
```

### 1.71 云发现 Job 闭环：`POST /cmdb/discovery/jobs` 从 fail-closed 转正（2026-10-23，新增端点 + 行为变更）

CMDB 云发现此前只有来源 CRUD 与结果读面，`POST /discovery/jobs` 刻意返回 503
（「禁止创建永远停在 queued 的假任务」）。本版打通完整执行链：

- **创建即入队**：来源/账号校验后，`discovery_jobs` 落库与出箱命令
  `cmdb.cloud_discovery.run` 入队**同一事务**——不存在没有命令的僵尸任务。
  携带 `idempotencyKey` 重复创建返回 409；不携带则每次唯一键（手动重跑不受限）。
- **Job 级执行器**（唯一生产路径）：认领（租约 + fencing token）→ 按来源
  `serviceCodes × regions` 逐 scope 拉取 → 与 `cloud_resources` 按 `identity_hash`
  diff → `discovery_results` 落证据 → 资源写回并维护 `first_seen_at/last_seen_at/
  missing_count`（连续缺失达 `staleThreshold` 置 `stale`）→ 终态 + summary +
  来源 `last_success_at`。取消在 scope 边界生效。
- **新读/操作面**：`GET /discovery/jobs`（分页/按状态过滤）、`GET /discovery/jobs/{id}`、
  `POST .../cancel`、`POST .../retry`（failed/partial_failed → 派生新任务，
  `parentJobId` 溯源）。租约字段不外露。
- **旧路径移除**：`Runner.RunAll`（全账号直写 CI、绕过 jobs/results/CloudResource
  三张表、忽略命令 payload）及其 worker 已删除，`cmdb.cloud_discovery.run` 命令
  改由 job 级执行器消费（payload 缺 `discoveryJobId` 的历史命令会进死信，可查明后重放）。
- **当前 provider 面**：阿里云 ECS（capability 端点如实标注）。`schedule` 字段
  当时仍无 cron 消费者（保持既有状态，未伪造成已支持）——已于 §1.74 补齐。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/cmdb/ ./router/
```

### 1.72 BPMN 审批桥接原子收敛：工单 legacy 路径桥接收进业务事务（2026-10-23，行为变更：失败语义不变、分叉窗口关闭）

`ITSM_APPROVAL_BPMN_FIRST=false`（legacy 路径）下，工单审批的 BPMN 桥接此前在
**业务事务之外**先行执行：先完成流程任务（独立事务提交），之后再开业务事务写
审批行/工单状态。两段提交之间存在分叉窗口——桥接成功后业务写入一旦失败（校验、
约束、取消等其他原因），流程任务已完成而审批行仍是 pending，且无任何补偿路径，
只能人工修数据。BPMNFirst 路径与变更域早已收敛，legacy 是最后一个残留事务边。

- **桥接收进同一事务**：`approveTicketLegacy` 先开事务，approve/reject 桥接改走
  `CompleteBusinessApprovalTaskWithClient`（与 BPMNFirst/变更域同一事务内桥接原语）——
  流程任务完成、审批决策留痕与业务写入原子提交/回滚，不再出现「流程已批、业务未批」
  或「业务已批、流程未批」的孤儿状态。委派（delegate）不涉及事务性业务写入，
  与 BPMNFirst 一致保持事务外。
- **三态语义不变**：未绑定流程（`handled=false`）或 bridge 未装配时仍回退审批链
  计数裁决；「已绑定流程却拿不到可操作待办」仍由 bridge 映射为 conflict 整单 409。
  对调用方唯一可见的变化是：桥接成功但后续业务写入失败时，流程任务**随业务事务
  一起回滚**（此前会残留已完成任务）。
- **建单触发降级语义如实标注**：工单/事件创建的 goroutine 兜底流程触发（outbox
  未启用时的 at-most-once 路径）失败日志从 `Warn` 升为 `Error`，并附补跑指引
  （启用 outbox 或人工调 `/process-trigger` 重放）——该失败意味着这一单永久无
  流程实例，不能用可重试语义的 warn 掩盖。
- **回归锁**：`ticket_workflow_bpmn_bridge_test.go` 9 例——legacy 同事务桥接
  （审批行/工单状态/决策留痕/任务完成同批可见）、hook 注入业务写入失败 ⇒ 流程
  任务随事务回滚不留孤儿任务（原子性反证，旧行为下必红）、unbound 回退计数裁决、
  BPMNFirst unbound 不得走 fallback、fail-closed 三动作等。

**验证**

```bash
cd itsm-backend && go test -count=1 ./service/ -run 'TestApproveTicket_'
```

### 1.73 交付启动与审批的「失败/无进展」开始说人话（2026-10-23，行为变更：错误与成功响应的文案）

两处「操作看起来成功、实际什么都没发生」的协议缺陷，来源是全面测试系统功能点时对
服务目录履约链的端到端验收：

**① 交付启动 409 不带原因（`POST /api/v1/service-requests/:id/provision`）**

状态守卫要求 `security_approved`（三级审批链的履约门禁），但 handler 用
`common.FailWithErr` 把领域文案「当前状态不允许启动交付（需要 security_approved）」
替换成了兜底文案「创建交付任务失败」——运维拿到 409 不知道该补审批链还是改状态，
只能翻后端日志。改为 `common.RespondError`：业务错误透传安全文案，未分类的
内部错误仍回落兜底文案（不泄细节）。响应码不变（409/4090）。

**② 会签审批 200 但不推进（`POST /api/v1/service-requests/:id/approval`）**

会签层（parallel）一票之后请求状态不变、审批行保持 pending——这是正确的产品语义，
但响应只有裸 `success`：运维连点「审批」看到的都是成功、状态却原地不动，既不知道
还需几个人批，也无从判断该继续等人还是去修审批链。现在当「本次审批落在本级且未达
阈值」时，响应的 `message` 带进度：「本级会签未满足（已批 1/2 人），还需 1 人审批后
自动进入下一级」。串行审批、已推进、无会签配置的响应形状不变（`message` 为空走
普通 `success`）。

**集成方影响**：依赖 `message === "创建交付任务失败"` 做分支的客户端需改判
`httpStatus === 409` 或 `code === 4090`；审批响应读取 `message` 的客户端需容忍
非空文案（原有字段结构不变）。

**工具链修复（itsm-cli）**：`flow run service-request-fulfillment` 此前只审批一次，
与产品的三级审批链不同步，verdict 误判 `failed`（实为环境前置：会签层缺可登录的
审批账号）——现逐级推进整条链，推不动时判 `blocked` 并点名卡住的状态；
`request status` 的 usage 字符串由 `--status <value>` 改为实际的
`--data '{"status":"<value>"}'`（照旧写法必 400）。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/provisioning/ ./handlers/service_request/ ./router/
cd itsm-cli && npm run check   # 55 例（含 4 例新增的审批链推进场景单测）
```

### 1.75 云发现差异可决策：`POST /cmdb/discovery/results/{id}/apply|reject`（2026-10-23，新增端点）

manual 对账策略下，执行器对「有变化」的资源只落 `status=pending` 的
`discovery_result`，不改 `cloud_resources`。这是正确的产品语义（生产属性变更要人
确认），但此前**没有任何写入面**能让这条差异被应用或驳回：`/cmdb/reconciliation`
只有只读 GET，`/discovery/results` 只有列表。对账因此永远停在「算出了差异」。

```http
POST /api/v1/cmdb/discovery/results/{id}/apply
POST /api/v1/cmdb/discovery/results/{id}/reject   {"reason":"可选"}
```

- 只有 `action=update` 且 `status=pending` 可被决策。`create` 在发现时已落库
  （再给应用入口等于同一条事实写两次）；`delete` 不产生差异（缺失只推进
  `missingCount`→`stale`，防误删）。
- 应用写 `cloud_resources` 的事实（name/status/region/zone/tags/metadata），
  `status` 走 `NormalizeStatus` 归一，`sourceFingerprint` 换成被发现的那一版
  ——否则下一轮发现会再判 update，人工应用等于没生效。**不写 CI**：CI 回写尚未
  接通，在这里假装写会让「配置项与云上一致」变成假承诺。
- 重复决策返回 409（已 applied/rejected），不当成功返回；差异指向的资源已消失
  返回 409 并提示重跑发现；应用写入失败置 `apply_failed` + `errorMessage`。
- 驳回理由可选，写入该行 `errorMessage`（状态为 `rejected` 时语义为决策说明）。
  操作者与请求体由全局审计中间件留痕。

**集成方影响**：新增两个端点，既有接口形状不变。权限 `cmdb:write`，跨租户按 404。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/cmdb/ -run 'TestApplyDiscoveryResult|TestRejectDiscoveryResult|TestDiscoveryResultDecisions'
```

### 1.74 云发现定时调度落地：`discovery_sources.schedule` 开始生效（2026-10-23，新增能力 + 响应新增字段）

`schedule` 字段从建表起就存在，但**全仓没有任何消费者**：运维在来源里填了
`0 2 * * *`，系统既不会在 2 点跑，也不提示这个配置没生效，云发现只有「手动点一次」
这一条路径。§1.71 把这条如实登记为「未伪造成已支持」，本版补齐：

- **调度器**：后台每分钟按租户扫描「启用 + 配了表达式」的来源，到期的走
  `POST /discovery/jobs` 的同一服务入口（`Service.CreateDiscoveryJob`），
  因此 job 落库与 `cmdb.cloud_discovery.run` 命令入队仍在同一事务里——
  调度不可能产出「有 job 没命令」的僵尸任务。
- **到期锚点是「上次入队时间」而不是 `lastSuccessAt`**：失败的任务也算跑过，
  否则一个持续失败的来源会被每分钟重试；停机恢复只补跑一次（取锚点之后最近的
  触发点），不会把停机期间错过的每个点都补一遍。
- **在途守卫**：来源仍有 `queued/discovering/discovered/reconciling` 任务时跳过，
  长跑任务不会被 cron 堆成一队。
- **时区**：按 `tenants.timezone` 解释 cron（`0 2 * * *` = 租户本地 2 点）。
- **跨副本幂等**：幂等键由「来源 + 触发点」派生（`sched-<sourceId>-<fireAt unix>`）。
  `discovery_jobs` 上的 (tenant, operation, source, idempotency_key) 只是普通索引，
  服务层先查后插存在窗口，因此键必须确定性——后到的副本拿 409 并按「已排上」处理。
- **可观察性**：`GET /cmdb/discovery/sources` 与创建响应新增 `nextRunAt`
  （按租户时区算出的下一次触发时刻）与 `scheduleError`（表达式非法时非空）。
  此前写错 cron 既不报错也不提示，只能观察到「到了点没跑」。

**集成方影响**：来源读面新增两个可选字段（向后兼容，未配置 `schedule` 时不出现）。
修改 `schedule` 不会立即触发一次发现，新表达式从下一个匹配点生效；6 段带秒的 cron
会被判为非法（与 BPMN 定时表达式同一解析器）。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/cmdb/ ./handlers/capability/ ./router/
```

### 1.76 工单更新词表与列表参数收紧（2026-10-24，行为变更：非法输入 200 → 400）

- `PUT|PATCH /api/v1/tickets/{id}` 的 `priority` 现在接受 `urgent`（与创建一致），
  `description` 不再要求至少 10 个字符（仅上限 5000）。此前紧急工单在详情页保存必然 400。
- 同一端点提交非空 `tags` 现在返回 HTTP 400 / `code: 1001` 并指向
  `PATCH /tickets/{id}/relations`。此前该字段被静默忽略，调用方会以为标签已写入。
- `GET /api/v1/tickets` 的 `status`/`priority`/`type`/`sortBy`/`sortOrder` 按文档词表校验，
  非法值返回 400。此前返回 200 + 空列表。
- 更新只落库真正变化的字段；全量回传相同值不再推进 `version`、不再刷新 `updatedAt`，
  也不会重置已解决/已关闭工单的 `resolvedAt`/`closedAt`。过期 `version` 的空更新仍返回 409。

**集成方影响**：依赖「非法过滤值返回空列表」或「PATCH 标签静默成功」的调用方需要改为
处理 400；依赖「每次 PATCH 都推进 version」做变更检测的调用方应改用 `updatedAt` 或
明确写入一个字段。正常的部分更新与全量表单回传行为不变。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/ticket/ ./dto/ ./router/
```

### 1.77 高优工单与紧急变更不再「建了没流程」（2026-10-24，行为变更：从静默死信转为回退内置流程）

本地生产栈实测发现：创建 high/urgent 的通用工单、或 type=emergency 的变更，接口都返回 200，
但 `workflow.start` 命令在后台失败——`流程定义 ticket_urgent_flow 不存在` /
`流程定义 change_emergency_flow 不存在`——重试 8 次后进 `dead_letter`。业务单据已经创建成功，
所以现象是「工单/变更建出来了，但永远没有流程实例、待办里什么都没有」，而唯一线索是一条
既无单据也无可操作建议的死信。

两个 key 都是**代码自己兜底返回的**，但 `service/bpmn/` 下从来没有对应的模板：
`ticket_urgent_flow` 来自 `ProcessResolver.ResolveWithPriority`（high/urgent 兜底），
`change_emergency_flow` 来自 `ResolveForChange` 与默认绑定表。18 个 .bpmn 模板正好等于
18 个已部署流程，第 19、20 个从未被创作。

**变更点**

1. 补齐 `service/bpmn/change_emergency_flow.bpmn`：评估 → 实施 → 验证 → 关闭
   （验证不通过回退实施），不设 CAB 审批与排期，与处理器写入的
   `need_approval = (type != "emergency")` 同语义。启动期 `LoadAndDeployTemplates`
   幂等部署到所有 active 租户，带 lint 门禁。
2. `workflow.start` 在交给触发器前增加存在性闸门 `pickExistingDefinition`：解析出的 key
   不存在或被停用时按候选链回退并告警——工单 → `ticket_general_flow` / `ticket_assignment_flow`，
   变更 → `change_emergency_flow` / `change_normal_flow`。**全部不可用才报错**，
   且错误里带租户与候选 key（此前是重复 8 次同一句「流程定义 X 不存在」）。
3. 顺带修掉 change 分支的漏检：`if processKey != "change_normal_flow" && processKey != "change_emergency_flow"`
   把两个内置 key 排除在校验外，正是 `change_emergency_flow` 缺失没被发现的原因。

**行为差异（集成方可能感知）**

- 高优/紧急工单在未部署 `ticket_urgent_flow` 的租户里，会跑 `ticket_general_flow` 而不是没有流程；
  日志里有一条 `workflow definition unavailable, falling back to builtin` 的 WARN。
  想让高优走独立流程，请部署同名流程定义（或配置 `process_bindings`）。
- 紧急变更现在有流程实例：提交后进入「紧急评估」，与普通变更一样可在 `/changes/{id}/approve`
  等端点推进；不再出现「审批通过但流程不存在」的半状态。
- 一个可用流程定义都没有的租户，`workflow.start` 会失败并给出可操作的错误（列出候选 key 与
  `process_bindings` 指引），不再把不存在的 key 交给触发器。

**验证**

```bash
cd itsm-backend && go test -count=1 ./service/ -run 'TestWorkflowStart|TestBuiltinTemplates_Gate'
```

### 1.78 事件的 severity/impact/urgency 真正落库（2026-10-24，缺陷修复）

`POST /api/v1/incidents` 传 `severity` / `impact` / `urgency` 会被丢弃：`Service.Create`
的 ent 建库语句没有对应 `Set*`，库里三列恒为 schema 默认的 `medium`，创建响应还回显空串。
ITIL 影响度矩阵因此从创建那一刻就是错的，且没有任何报错。

现在显式落库并回显：空值沿用 `medium`（写进实体，不靠 DB 默认兜住一个领域对象里没有的值），
非空只做大小写/空白归一，非法值仍交给 schema 校验器报错（不做静默降级）。
**集成方影响**：依赖「创建后影响度恒为 medium」的逻辑会看到真实值；读取面字段形状不变。

```bash
cd itsm-backend && go test -count=1 ./handlers/incident/ -run TestCreateIncidentPersistsImpactFields
```

### 1.79 SLA 统计契约收口（2026-10-24，行为变更：`/sla/stats` 字段改名）

- 响应字段全部改为 camelCase，旧 snake_case 键不再返回：`totalDefinitions`、`activeDefinitions`、
  `totalViolations`、`openViolations`、`overallComplianceRate`。仍按 `total_definitions`
  等旧键读取的仪表盘/脚本会拿到 `undefined`/空值，必须同步改名。
- 计数改为数据库 `Count`，不再是「最多取 1000 行再数长度」。数据量超过 1000 的租户，
  统计值会显著变大——这是修复前被截断的真实值，不是统计口径变化。
- 计数失败由「静默返回 0」改为 HTTP 500 / `code: 5001`。依赖「调不通时显示零违规」的
  监控看板需要显式处理失败态。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/sla/ ./dto/
```

### 1.80 工单读取错误与子任务更新收口（2026-10-24，行为变更：子任务可写字段与 409 语义）

**`GET /api/v1/tickets/{id}`**

- 仅「不存在/跨租户」返回 404 / `code: 4004`；数据库或内部故障返回 500 / `code: 5001`。
  此前所有错误都是 404，调用方若用 404 判断「已删除」需要接受 500 也可能代表暂时不可读。

**`PUT|PATCH /api/v1/tickets/{id}/subtasks/{subtaskId}`**

- `priority`、`type`、`assigneeId`、`categoryId`、`resolution`、`formFields` 现在真正落库；
  此前传入被静默丢弃。依赖「子任务不会改这些字段」的自动化需要复核。
- 版本冲突返回 HTTP 409 / `code: 4090`（`data` 含 `ticketId`/`currentVersion`/`serverVersion`），
  非法状态迁移同样 409；此前冲突被折叠为 500。非空 `tags` 返回 400/`1001` 并指向
  `PATCH /tickets/{id}/relations`。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/ticket/ ./dto/
```

### 1.81 AI 工具参数统一 camelCase（2026-10-24，行为变更：`aiTools.argsSchema` 参数改名）

`GET /api/v1/cmdb/ontology` 的 `tools[].argsSchema` 与 `ToolRegistry.Execute` 的入参键
现在全部为 camelCase，与 HTTP API 一致：

| 旧参数 | 新参数 |
|:---|:---|
| `ci_id` | `ciId` |
| `ci_number` | `ciNumber` |
| `ci_type` | `ciType` |
| `ticket_id` | `ticketId` |
| `requester_id` / `user_id` | `requesterId` / `userId` |
| `assignee_id` | `assigneeId` |
| `ticket_type_id` | `ticketTypeId` |
| `default_priority` | `defaultPriority` |
| `with_relations` | `withRelations` |
| `source_ci_id` / `target_ci_id` | `sourceCiId` / `targetCiId` |
| `relationship_type` / `relationship_id` | `relationshipType` / `relationshipId` |

工具返回中的 `ci_id`、`ci_number`、`relationship_id` 同步改为 `ciId`、`ciNumber`、
`relationshipId`。**集成方影响**：直接构造工具调用（而非读 schema 动态生成）的 agent
必须改参数名；按 `argsSchema` 自动生成调用的客户端无需改动。`create_ticket` / `update_ticket`
的 schema 同时补齐了实际读取的字段与 `required`，此前两者几乎是空对象。

**验证**

```bash
cd itsm-backend && go test -count=1 ./service/ -run 'TestToolSchemas|TestWriteToolSchemas|TestE2E_|TestToolRegistry'
```

### 1.82 BPMN ServiceTask 的 `action` 真正生效（2026-10-24，缺陷修复 + 部署期新门禁）

**问题**：生产栈 `operational_commands` 里 `workflow.service_task.execute` 共 36 条，
**全部 `dead_letter`、0 条成功**。所有「自动分配 / 自动升级 / 通知相关方」这类自动节点
从未真正执行过，每次都重试 8 次后进死信，错误恒为
`服务任务缺少 action 配置（handler=incident_task, task=<nil>）`。

**根因**：模板没问题（19 个内置模板都写了 `action`），断在链路两端——

1. `enrichProcessElements` 只解析 `service_task_type`，从不解析 `action`，
   `BPMNServiceTask` 结构体里也没有 `Action` 字段；
2. `mergeServiceTaskVariables` 只注入 `type`/`operationRef`/`cc*`，从不写 `variables["action"]`。

而六个 handler（incident / ticket / change / service_request / notification / webhook）
的 `Execute` 全都只读 `variables["action"]`，于是永远拿到空串走 `default` 分支。
单元测试一直全绿，是因为测试自己手工往 variables 里塞了 `"action"`，绕开了生产链路。

**修复后行为**

- `action` 支持两种写法，同值时 `metaData` 优先：
  `<bpmn:metaData name="action">xxx</bpmn:metaData>`（内建模板主约定）、
  `<camunda:inputParameter name="action">xxx</camunda:inputParameter>`（Camunda 标准，
  `incident_emergency_flow_v1.1.bpmn` 用的是这套）。
- **优先级**：节点声明的 `action` 压过流程变量里的同名键。`action` 是节点配置而非流程数据，
  被历史变量带偏会执行到错误的业务动作。节点未声明时才保留变量里的值（老流程兼容）。
- 升级后首次启动会重新部署模板吗？不会——`deployTemplate` 按 key 存在即跳过。已部署的
  流程定义不需要改 XML：`action` 缺失是**解析器**的问题，升级后读同一份 `bpmn_xml`
  就能取到 `action`。只有在旧版本里已经被写坏（模板本身漏写 `action`）的定义才需要重新导入。

**新门禁（可能拦下你自建的流程）**：`bpmn_lint_service` 规则组 7 新增 error——
handler 属于上述六类、但节点没声明 `action` 时，**部署直接失败**。自建流程若依赖
「运行时由流程变量传 action」，请改为在节点上声明；`generic_task`（读 `operation`、恒成功）、
`approval_task`、`cc_task`、`approval_chain_task` 不受此规则约束。

**存量死信**：修复不会自动重放历史死信。`workflow.service_task.execute` 的 36 条旧死信
需要重放才会执行（重放会真正触发自动分配/升级/通知，请先确认业务影响）。

**验证**

```bash
cd itsm-backend && go test -count=1 ./service/ -run 'TestServiceTaskAction|TestBPMNLint_ServiceTaskMissingAction|TestBuiltinTemplates_Gate'
```

### 1.83 `GET /api/v1/sla/metrics` 改为显式 501（2026-10-24，行为变更：空成功 → 未实现）

**问题**：`sla_metrics` 表只有读路径，没有任何生产写入方（`CreateMetric` 全仓零调用）。
端点此前返回 HTTP 200 + `{"metrics":[],"count":0}`，调用方无法区分「采集正常、无异常」
与「采集从未接入」。

**修复后行为**：`GET /api/v1/sla/metrics` 返回 HTTP **501** / `code: 5010`，消息指向可用端点：

```json
{
  "code": 5010,
  "message": "SLA 指标采集尚未实现：当前版本不写入 SLA 指标样本，请改用 GET /api/v1/sla/performance 或 POST /api/v1/sla/monitoring"
}
```

| 需求 | 改用 |
|:---|:---|
| 按服务类型/优先级的绩效与合规聚合 | `GET /api/v1/sla/performance` |
| 监控大屏实时快照与告警 | `POST /api/v1/sla/monitoring` |
| 全量统计汇总 | `GET /api/v1/sla/stats` |
| 窗口合规报表 | `GET /api/v1/sla/compliance-report` |

**配套调整**：前端 `SLAApi.getSLAMetrics()`（无生产调用方）已移除；CLI 保留
`itsm sla metrics` 命令，但会如实返回后端的 501 与替代端点提示——日常使用请改走
`itsm sla performance` / `itsm sla monitoring` / `itsm sla stats`。
直接依赖该端点的自建脚本需要改用上表接口。

**未做数据迁移**：`sla_metrics` 表与 Ent schema 保留（无破坏性变更）。后续接入指标采集任务时，
可以在这张表上恢复该端点。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/sla/ -run 'TestSLAHandler_Violations_AndMetrics'
```

### 1.84 列表响应统一标准信封：`users`/`groups`/`members`/`permissions` 旧集合键退役（2026-10-24，破坏性变更）

**问题**：全站列表契约是 `data: {items,total,page,pageSize,totalPages}`，但用户、用户组与权限字典三个端点各自为政，按标准信封读取的调用方只能拿到空列表。

| 端点 | 变更前 | 变更后 |
|:---|:---|:---|
| `GET /api/v1/users` | `data.users[]` + `data.pagination{page,pageSize,total,totalPage}` | `data.{items,total,page,pageSize,totalPages}` |
| `GET /api/v1/groups` | `data.groups[]` + `data.pagination{...}` | 同上 |
| `GET /api/v1/groups/{id}/members` | `data.members[]` + `data.pagination{...}` | 同上 |
| `GET /api/v1/permissions` | `data.permissions[]`（纯码值）+ 权限对象数组 | `data.{items:[{id,code,name,description,resource,action,tenantId,createdAt}],total}` |
| `GET /api/v1/admin/operations/commands` | `{items,total,page,pageSize,summary,byType}` | 追加 `totalPages` |

`pagination.totalPage`（单数）此前与后端返回的 `totalPages` 也不一致，前端旧类型把真值读成 `undefined`。

**升级动作**：

- 读取 `data.users` / `data.groups` / `data.members` 的脚本改为 `data.items`；
- 读取 `data.pagination.total` / `data.pagination.pageSize` / `data.pagination.totalPage` 的脚本改读顶层 `data.total` / `data.pageSize` / `data.totalPages`；
- 读取 `data.permissions` 的脚本改读 `data.items[].code`。权限字典是**不分页的完整集合**，只返回 `{items,total}`，没有 `page`/`pageSize`/`totalPages`——不要按分页信封校验必填；
- 运维命令列表新增 `totalPages`，原有 `summary`/`byType` 保留，属于聚合附加字段。

**未变更**：分页参数、权限码、排序与过滤语义均未变化，本次只改响应形状。仓库内前端 API client、页面、测试与 Swagger 已同批更新。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/user/ ./handlers/group/ ./handlers/rbac/ ./handlers/operations/ ./service/
cd itsm-frontend && npm run type-check
```

### 1.85 工单搜索 / 逾期列表改为标准分页信封（2026-10-24，破坏性变更）

**问题**：`GET /api/v1/tickets/search` 与 `GET /api/v1/tickets/overdue` 返回裸数组 `data: []`，与全站列表契约不一致。调用方按 `data.items` 读取会得到空集合；传入 `page`/`pageSize` 也不生效——搜索在服务端被硬截断为前 100 条，逾期查询返回全量。

| 端点 | 变更前 | 变更后 |
|:---|:---|:---|
| `GET /api/v1/tickets/search?q=...` | `data: Ticket[]`（最多 100 条） | `data: {items,total,page,pageSize,totalPages}` |
| `GET /api/v1/tickets/overdue` | `data: Ticket[]`（全量） | 同上 |

**升级动作**：

- 把 `data` 当数组遍历的脚本改为 `data.items`，总数从 `data.total` 读取；
- 需要全量结果时按 `totalPages` 翻页（`page` 从 1 开始，`pageSize` 缺省 20、上限 100）；
- 逾期列表排序固定为 `created_at ASC, id ASC`。此前仅按 `created_at` 排序，同一时间戳下的翻页顺序不稳定；搜索的排序与过滤语义未变。

**未变更**：权限码（`ticket:read`）、`q` 参数、逾期判定口径（SLA 已过期且工单未关闭/取消/解决）。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/ticket/ ./repository/ticket/
cd itsm-frontend && npm run type-check
```


### 1.86 工单搜索 / 逾期列表补行级数据范围（2026-10-24，安全修复：此前任何角色可读全租户工单）

`GET /api/v1/tickets/search` 与 `GET /api/v1/tickets/overdue` 是**工单列表的过滤视图**，
不是独立的读取通道，但此前的实现完全不接当前用户与角色：

- `Search` / `GetOverdueTickets` 不接收 `currentUserID`/`currentRole`，也就无法下传 DataScope；
- `DataScopeAll`（无过滤）恰好是 `DataScope` 的**零值**，`dataScopePredicates` 对它返回 nil；
- 于是普通角色（列表本应被收窄为「本人创建或受理」）用 `/tickets/search?q=x`
  或 `/tickets/overdue` 就能读到全租户工单，与 `/tickets` 列表口径直接矛盾。

**修复**：`FindOverduePage` / `FindOverdue` / `Search` 全链路补 `scope` + `viewerID`，
两端点在 handler 层取 `user_id`/`role` 下传，与 `List` 共用 `dataScopeForRole`。
身份缺失（`viewerID<=0`）仍按 datascope 的不变量 **fail-closed** 收窄为空集，不退回全量。

**回归锁**：`handlers/ticket/search_overdue_datascope_test.go` 逐角色断言管理角色拿到
全量档、其余角色拿到收窄档且确实看不到他人工单（mock 若重新忽略 `ds/currentUserID`
会立即失败），另有无身份兜底用例；仓储层 `TestRepository_FindOverduePage_DataScope`
锁住本人/无关人员/匿名三种视角。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/ticket/ ./repository/ticket/
```

### 1.87 事件创建补受指人同租户校验（2026-10-24，安全修复：此前可指派给别家租户员工）

客户端请求体里的 `assignee_id` 可指向任意租户的用户。`handlers/incident` 的 Update 路径
早有 `productionService.ValidateAssignee` 把关，**Create 却完全没有**——创建事件单时能把
单据指派给别家租户的员工，单据详情随后把该用户暴露出来，形成跨租户信息暴露面。
对照问题域：`problem/service.go` 的 Create 显式写了这条校验并注明原因。

**修复**：Create 复用同一实现，且**校验排在编号生成之前**——请求最终会被拒时不应消耗一个
序列号，也不应在开了事务之后再回滚。`s.productionService` 为 nil 时跳过（与 Update 一致的
约定；生产装配阶段该依赖恒由 `internal/bootstrap/app.go` 注入）。

**回归锁**：`handlers/incident/create_assignee_tenant_test.go`——跨租户受指人被拒且不落库、
同租户在职受指人不被误拒。

### 1.88 变更单常规更新加乐观锁（2026-10-24，一致性修复：五域唯一裸写）

change schema 没有 `version` 列，而 `repo.Update` 此前只带租户谓词，handler 又是
「读快照 → 合并请求字段 → 全列回写」。后果是审批刚推进的状态会被一个并发的字段编辑
用陈旧快照**静默覆盖回去**；对照 incident（`VersionEQ+AddVersion`）、problem
（`StatusEQ` CAS）、service_request（`VersionEQ`）都有并发控制，change 是五域里唯一的裸写。

**修复**：

- `repo.Update` 的 `WHERE` 增加 `StatusEQ`——**状态即版本号**：这条 UPDATE 只在本行状态
  自读取后未变时才命中；
- `service.UpdateChange` 把待写状态钉死为读取时的当前值，明确「常规更新不是状态推进入口，
  状态的唯一写路径是 `TransitionStatus`（+ BPMN 桥接）」；
- 未命中（并发审批抢先改掉状态）时返回 **409 冲突**而不是 404——报 404 会让调用方误以为
  单子被删了，从而发起重试或错误清理。

**回归锁**：`handlers/change/update_status_cas_test.go`——并发推进时冲突失败且状态不被回退、
字段编辑也不半途落库；以及调用方试图顺手改状态时被钉回当前值。

**验证**

```bash
cd itsm-backend && go test -count=1 ./handlers/change/
```

### 1.89 前端五处交互与契约修复（2026-10-24，写操作安全 / 数据源一致性 / 错误可见性）

1. **写操作不再自动重试（最危险的一条）**：`QueryProvider` 此前对 mutation 设了
   `retry: 1`。写请求一旦重试就可能重复生效——典型场景是「服务端已受理但响应超时/断连」，
   客户端看到失败而服务端已经落库，1 秒后的自动重放会再写一次，审批决策、建单直接重复。
   现在 mutation `retry: 0`；query 仍可重试，但只对「可能自愈」的失败重试（网络错误 /
   5xx / 429），4xx 是服务端明确拒绝，重试只是让用户多等几秒并刷错误日志。
2. **批量删除加二次确认**：单条删除有确认弹窗、CMDB 有 Popconfirm，唯独影响面最大的
   批量删除此前点了就删。现在弹窗明示条数与不可恢复性。
3. **变更列表改为单一数据源**：`/changes` 页面自己拉一份用于分页与空态，`ChangeList`
   内部再拉一份用于表格——同一数据两个源、两次请求，筛选/翻页时两个响应竞态，会出现
   「分页显示 37 条但表体还是上一页」这类自相矛盾的界面。现在 `ChangeList` 支持受控模式
   （传 `items`/`total`/`loading` 即退化为纯展示），页面只发一次请求。
4. **CMDB 两个 react-query 页面补错误态**：云账号页与对账页只消费 `data`/`isLoading`，
   接口 500/403 时显示「共 0 个账号」或对账指标全 0——看起来像「很干净」，实际是根本没
   取到数据。现在失败时显示可行动文案 + 重试按钮，对账指标显示 `—` 而不是 0。
5. **分页上限契约显式化**：后端 `common.MaxPageSize = 100` 会**静默截断**更大的 pageSize，
   前端却有 17 处直接写 `pageSize: 200/500/1000`，读代码的人会以为真的取到了那么多条
   （大租户下表现为选人下拉缺项、对账漏行，且界面无任何提示）。统一改为
   `BACKEND_MAX_PAGE_SIZE`（`src/lib/api/pagination.ts`），让上限在调用处可见；
   真正需要全量时应改走 `fetchAllPages` 分页循环，而不是调大这个值。


### 1.90 审查 P2 批次：编号原子化、错误分级归位、删除语义收紧（2026-10-24，缺陷修复 + 两处行为变更）

承接 `output/product-code-review-2026-10-24.md` 的 P2 清单（后端 6 条）。均为低风险收口，
其中两条会改变对外错误码，升级时前端需要同步认知。

**1. 编号写入并入创建事务（problem / change）**

`Create` 原先是「先 INSERT、再单独 UPDATE 编号」两步，且第二步失败被静默吞掉（注释声称
「可后台补偿」，但代码库里没有补偿任务）。后果是留下一条**没有编号**的记录：列表编号为
空白、按编号检索永远命中不到，而调用方收到的是 200。现在两者在同一事务内完成，编号写入
失败随事务回滚，创建直接失败并由调用方重试。

编号本身仍是 `PRB/CHG-YYYYMMDD-<ID>`，格式与日序列语义未变。

**2. `GET /api/v1/tickets/:id/sla` 不再把一切错误压成 404（行为变更）**

此前任何 error 都返回 `404 工单不存在`，包括 DB 驱动故障。真实故障在监控里表现为一片
客户端错误，调用方也会按「记录不存在」去重/跳过。改为与 `GET /api/v1/tickets/:id` 同一
口径走 `RespondError`：驱动故障 → 500，记录不存在 → 404。

**3. `DELETE /api/v1/changes/:id` 对不存在的记录返回 404（行为变更）**

此前 service 返回裸 `fmt.Errorf("change not found")`，`RespondError` 无法分类 → **500**；
而仓储层对「0 行命中」也返回 nil，删了个寂寞却报成功。现在仓储校验影响行数、service 用
`common.NewNotFoundError`，删除不存在的记录是 404，不是服务端故障。

配套修正了 `handlers/change/handler_test.go` 的 mock：它原先返回 `http.ErrMissingFile`
（非生产语义），把「500 才是正确」这个错误结论锁进了测试；现在返回 `*ent.NotFoundError`，
与真实 ent 仓储一致。

**4. service_request 审批读取补租户条件 + 删除死代码**

`GetApprovalWithClient` 增加 `TenantIDEQ`（纵深防御：上游一旦漏收敛，不会读到别家租户的
审批行）。不带的非事务版 `GetApproval` 全仓无调用点，已删除，避免被误用。

**5. problem 更新补齐 `workaround` / `assigneeId`**

service 层早就支持这两个字段（且 `assigneeId` 带与 Create 同强度的同租户校验），但 DTO 与
handler 没有透传，接口上「改受理人」「记临时规避方案」做不到。现在 `PUT /api/v1/problems/:id`
接受这两个可选字段；不传与旧行为一致。

**6. `CreateSubtask` 用 `errors.As` 取代顶层类型断言**

`err.(*common.BusinessError)` 只能匹配未包装的错误。service 的校验错误一旦被
`fmt.Errorf("%w")` 或事务包装就漏判，409/403 的业务拒绝会被降级成 500。

**验证**

```bash
cd itsm-backend && go build ./... && go test -count=1 ./handlers/change/ ./handlers/service_request/ ./handlers/problem/
```

**仍未处理（需 DDL，不在本批）**

change 是全域唯一没有 `deleted_at` 的实体，删除走物理删，会让 PIR / 评审成员 / 回滚步骤 /
审批链成为孤儿（无级联、无清理），历史编号也可被复用。改成软删需要：ent schema 加字段 →
重新生成 → `database.RegisterSoftDeleteInterceptors` 的硬编码清单加一项。实测
`go generate ./ent` 会重写 **854 个生成文件**（格式化前 +75 万行，gofmt 后仍有 852 个文件的
import 分组噪声），无法以可审阅的 diff 交付，因此本批先做上面的错误语义收口，软删单独排期。


### 1.91 change 软删、云发现装配收敛与 K8s 适配器、飞书链路缺陷（2026-10-24，含 DDL 与行为变更）

承接 `output/product-code-review-2026-10-24.md` 的剩余项。**本批包含一次建表变更与
一处删除语义变更**，升级时必须按顺序执行。

**1. change 由物理删改为软删（行为变更，需 DDL）**

`changes` 表新增 `deleted_at timestamptz NULL`。此前 change 是全域唯一没有软删字段的
业务实体，删除走物理删：

- PIR / 评审成员 / 回滚步骤 / 审批链全部成为孤儿（无级联、无清理任务）；
- 已用过的变更编号可被复用——审计上「CHG-20261024-0031 被删过一次又重新出现」是硬伤。

现在 `DELETE /api/v1/changes/:id` 写 `deleted_at`，读路径由
`database.RegisterSoftDeleteInterceptors` 统一附加 `DeletedAtIsNil()`，删除后列表、
详情、统计都不再出现，语义与 ticket/incident/problem/service_request 四域一致。

升级步骤（顺序不能反）：

```sql
ALTER TABLE changes ADD COLUMN IF NOT EXISTS deleted_at timestamptz NULL;
CREATE INDEX IF NOT EXISTS idx_changes_deleted_at ON changes (deleted_at) WHERE deleted_at IS NULL;
```

存量数据无需回填：`deleted_at IS NULL` 即未删除。

> 关于 ent 重新生成：本批实测过一次关键诊断——在**未改 schema** 的干净树上跑
> `go generate ./ent` 产出 **0 个文件改动**。此前记录的「854 个生成文件噪声」是
> 生成过程被超时中断、文件写到一半留下的半成品，不是版本漂移。加上
> `deleted_at` 后完整跑完的生成结果是 **8 个文件 / +232/−3，且全部是 change
> 相关**。所以「ent 不能重新生成」这个结论作废；以后再遇到生成噪声，先确认
> 生成是否完整跑完。

**2. 云发现适配器装配收敛 + 新增 Kubernetes 适配器**

- **装配收敛**：`Register` 调用原先直接写在 `internal/bootstrap/app.go` 里，新增厂商
  要去启动流程改代码，「到底注册了谁」只能靠全局搜索。改为统一入口
  `service/cloud/adapters.RegisterAll`，并导出 `SupportedProviders()` 让「未接入」
  成为可查询的事实（AWS / 腾讯云 / 火山 / 华为云 / Azure 显式标 `notImplemented`），
  避免为不支持的厂商配半天凭据才发现跑不通。
- **新增 K8s 适配器**（provider `k8s`，serviceCode `pod`）：列 namespace 当作 region、
  列 Pod 按 `continue` 分页，走 APIServer REST + Bearer token。**刻意不引 client-go**：
  只读发现用不到 Informer/缓存/kubeconfig 那一套，引它只带来 ~40 个间接依赖。
  命名空间级 ServiceAccount 列不了全集群 namespace（403）时退化为只发现 `default`，
  而不是让整个 job 失败。
- **厂商归一补齐**：`NormalizeProvider` 增加 `volcengine`（含 volc/火山别名）与
  `k8s`（含 kubernetes/kube 别名）。

凭据形态（存在 `cloud_accounts.credential_ref`）：

```json
{"type":"token","token":"<ServiceAccount token>","api_server":"https://10.0.0.1:6443"}
```

`api_server` 缺省为 `https://kubernetes.default.svc`（集群内访问）。APIServer 使用
自签 CA 时需要把 CA 装到宿主机信任库——适配器不提供 `insecure_skip_verify` 开关，
避免为了「跑通」把 TLS 校验整体关掉。

**3. 飞书链路三处缺陷（未迁官方 SDK，理由见下）**

- **OAuth 整条断链**：`getAppAccessToken` 原实现是 `return c.Token(ctx)`（拿
  `tenant_access_token` 顶替），而飞书的换码/刷新端点只认 `app_access_token`。
  结果是 OAuth 授权必然失败，且错误被当成「用户未授权」处理，排查方向是错的。
  已按官方端点 `/open-apis/auth/v3/app_access_token/internal` 补齐。
- **响应状态码不判**：`doJSON` 原来直接 `json.Unmarshal(resp.Body)`，网关返回 401/429
  （HTML 或空体）时报的是「decode xxx resp: invalid character '<'」，把鉴权/限流
  问题伪装成响应结构变更。现在先看 `resp.StatusCode`，错误带 `http=<码>` 与响应片段。
- **回调读 body 会 panic**：`body := make([]byte, req.ContentLength)` 在 chunked 请求
  （ContentLength = -1）时直接 panic；且单次 `Read` 不保证读满，大事件体会解析失败。
  改为限额 `io.ReadAll`（1 MiB 上限）。

> **为什么不迁 `larksuite/oapi-sdk-go`**：迁移要引入新依赖并重写 connector/message/
> 三个文件与全部调用点，而本批能修掉的三处都是**具体缺陷**——它们不会因为换了 SDK
> 而自动消失（签名校验、token 缓存、消息幂等 `uuid` 都已正确实现）。先修缺陷、留
> 迁移为独立工作项，收益/风险比更高。

**验证**

```bash
cd itsm-backend && go build ./... \
  && go test ./connector/builtin/feishu/ ./service/cloud/... ./handlers/change/ ./database/
```

**仍未接入（独立工作项）**

华为云（AK/SK 签名）与 Azure（OAuth2 + HMAC）的发现适配器——两家各有自己的签名体系，
不是「照抄现成的」就能落地，`SupportedProviders()` 把它们标为 `notImplemented`。

> ⚠️ 更正上一版的一句过度声明：原先写「`SupportedProviders()` 已标 notImplemented，
> 前端可据此展示暂不支持」。实际上该函数**只有装配代码与单测消费**，并没有对应
> 的 HTTP 端点，前端拿不到这份清单。它是代码层的能力清单（避免「清单说支持、
> 执行却报 no adapter registered」的自相矛盾），**不是已上线的接口**。要真正让
> 前端展示，还需新增一条只读端点并登记授权，属独立工作项。

### 1.92 云发现补齐 AWS / 腾讯云 / 火山引擎（2026-10-24，P2-7 收尾）

承接 §1.91 剩下的三家。**本次无 DDL、无行为变更**，只是新增能力。

**新增适配器**

| 厂商 | provider / serviceCode | 接口 | 签名 |
| --- | --- | --- | --- |
| AWS | `aws` / `ec2` | EC2 Query API（XML） | SigV4（`AWS4-HMAC-SHA256`） |
| 腾讯云 | `tencent` / `cvm` | `cvm.tencentcloudapi.com`（JSON） | TC3-HMAC-SHA256 |
| 火山引擎 | `volcengine` / `ecs` | `open.volcengineapi.com`（JSON） | HMAC-SHA256（SigV4 变体） |

三家都**手写签名、不引官方 SDK**。理由与 §1.91 的 K8s 一致：只读发现只需要
「签一次请求」，而 aws-sdk-go-v2 / tencentcloud-sdk-go / volc-sdk 会带进整套
endpoint 解析、重试、凭证链与数十个间接依赖。签名原语抽到
`service/cloud/signing`，保证「规范请求怎么拼」只有一处实现。

**火山与 SigV4 的三处差异**（混用不会报错、只会 403，所以单独列出）：

1. 算法名是 `HMAC-SHA256`，不是 `AWS4-HMAC-SHA256`；
2. 凭据范围以 `request` 结尾，不是 `aws4_request`；
3. 派生密钥时**不给日期加 `AWS4` 盐**：`kDate = HMAC(kSecret, Date)`。

**凭据体格式**

```jsonc
// AWS
{"type":"keys","access_key_id":"AKIA...","secret_access_key":"...","endpoint":"可选"}
// 腾讯云
{"type":"ak","secret_id":"AKID...","secret_key":"...","endpoint":"可选"}
// 火山引擎
{"type":"ak","access_key_id":"AKLT...","access_key_secret":"...","endpoint":"可选"}
{"type":"sts","access_key_id":"...","access_key_secret":"...","session_token":"..."}
```

`endpoint` 三家都支持，用于 VPC endpoint / 专有或地域接入点。AWS 的中国区地域
（`cn-*`）会自动使用 `amazonaws.com.cn` 后缀，无需配置。

**行为变更（fail closed，可能影响既有配置）**

- AWS `type=iam_role` **不再被接受**：此前它返回一份 AK/SK 皆空、却被判为合法的
  凭据。在没有任何消费者时空凭据无害；AWS 适配器落地后它会被直接送进 SigV4，
  产出必然失败、且错误指向签名算法的请求。真实 IAM Role 要走实例元数据服务
  （IMDSv2），而本产品通常并不跑在 EC2 上，故显式报错并说明改用 `type=keys`。
- AWS 现在同时校验 `access_key_id` 与 `secret_access_key`（此前只校验后者）。

**测试覆盖的诚实边界**

| 厂商 | 官方向量 | 锁到哪一层 |
| --- | --- | --- |
| AWS | 有（General Reference 示例） | 规范请求哈希 + 待签名串 + **最终签名** |
| 腾讯云 | 有，但 SecretId/SecretKey 被打码 | 规范请求哈希 + 待签名串（**最终签名无法复现**） |
| 火山引擎 | **未公开** | Authorization 语法 + 三处与 SigV4 的差异 |

也就是说：火山的签名**没有经过官方向量验证**，只有结构验证。第一次接真实火山
账号时若出现 403，优先怀疑这三处差异而不是网络或权限。

**验证**

```bash
cd itsm-backend && go build ./... \
  && go test ./service/cloud/... ./handlers/cmdb/... ./handlers/change/
```

### 1.93 云厂商发现能力端点，与「接好了但用不了」的枚举漂移（2026-10-24）

**新增端点**

```
GET /api/v1/cmdb/discovery/providers      # cmdb:read（继承 /discovery 组级声明）
```

```json
{
  "code": 0, "message": "success",
  "data": {
    "total": 8,
    "items": [
      {"provider":"aliyun",     "displayName":"阿里云",     "serviceCodes":["ecs"], "notImplemented":false},
      {"provider":"volcengine", "displayName":"火山引擎",   "serviceCodes":["ecs"], "notImplemented":false},
      {"provider":"huawei",     "displayName":"华为云",     "serviceCodes":[],      "notImplemented":true}
    ]
  }
}
```

响应**全量返回厂商全集**，而不是只回「有适配器」的。这是本端点最容易写错的一处：
若按「有没有适配器」过滤，新接入的厂商会从建号下拉里凭空消失（下文那条缺陷就是
这个失效方式的前端版本）。`notImplemented=true` 的语义是「可以建云账号、可以手工
登记资源，但不会自动发现」——把「配了账号也不会发现」从事后失败变成事前可见。

端点不含租户数据，但仍要求租户上下文（与 `/api/v1/cmdb/*` 其余端点同口径）：
未认证请求不应探测出本实例支持哪些云厂商。

**上一批的空头支票（已更正）**

§1.92 写过「`SupportedProviders()` 已把它们标为 `notImplemented`，前端可据此展示
暂不支持」。这句话**没有代码支撑**：该函数当时只有装配代码与单测消费，没有任何
HTTP 端点，前端无从调用。本次补上端点后这句话才成立。写「可据此」这类话之前必须
先确认调用点存在。

**顺带实测出的缺陷：适配器接好了，产品面用不了**

补端点时核对厂商清单，发现 `volcengine` 与 `k8s` 两个适配器（§1.91/§1.92 刚接入）
**根本无法被使用**——`dto` 里 4 处 provider 枚举还停留在六个旧值：

```go
binding:"omitempty,oneof=aliyun tencent huawei aws azure onprem"   // cloud_dto.go ×2
binding:"required,oneof=aliyun tencent huawei aws azure onprem"     // cmdb_dto.go ×2
```

`POST /api/v1/cmdb/cloud-accounts` 传 `provider=volcengine` 会被 400 拒掉，前端
4 处厂商下拉同样没有这两项。发现能力等于零。

这类漂移**不会有任何编译错误**，也不会让任何既有测试变红——它只表现为「功能做完
了但用户用不了」，是本项目最难靠肉眼发现的一类缺陷。

修法分两层：

1. **补值**：后端 4 处枚举 + 前端 4 处下拉（云账号/云服务/云资源三个页面 + 仪表盘
   厂商名映射）+ CI 编辑器的 i18n 中英各 2 条。
2. **补守卫**：`dto/cloud_provider_enum_guard_test.go` 扫描 `dto/` 源码里每一处
   provider `oneof`，**逐处**（不是取并集——并集会掩盖「其中一处漏改」）与
   `cloud.KnownProviders` 比对。守卫本身也有防假绿：扫描器一处都没找到时直接失败。

**厂商全集下沉为单一真源**

此前 `NormalizeProvider` 只做字符串归一（alibaba→aliyun），回答不了「本产品一共认
哪些厂商」。新增 `cloud.KnownProviders` 作为全集，`Registry.SupportedProviders()`
按「逐个问注册表装了没有」推导矩阵，`service/cloud/adapters` 里那份硬编码条目清单
（5 条 implemented + 2 条 notImplemented）随之删除——它正是「注册了新适配器但忘了
同步清单」的第二种写法。

**升级注意事项**

- 无需改配置或执行迁移，本次只新增端点并放宽两处枚举取值。
- 若你的前端自行维护了云厂商下拉，请补齐 `volcengine` / `k8s` 两项；后端枚举已放宽，
  前端不补的话这两个厂商仍然选不到（能力在，入口不在）。
- 新增厂商的标准动作现在是三处，缺一处守卫会红：`cloud.KnownProviders` → `dto` 的
  4 处 `oneof`（守卫测试强制）→ 适配器 `RegisterAll`。

**验证**

```bash
cd itsm-backend && go test ./dto/... ./service/cloud/... ./handlers/cmdb/... \
  ./middleware/... ./router/...
# 新增/改动任何 RequirePermission 声明后：
go run ./cmd/authz-gen
```

### 1.94 云与发现能力接入 `itsm-cli` / `itsm-mcp`（2026-10-25）

云账号、云服务、云资源与发现流水线共 **27 条后端路由，此前一条都没有 CLI 命令**。
网页上能用，`itsm` 与所有 MCP 客户端找不到——包括上一批刚补的
`GET /api/v1/cmdb/discovery/providers` 能力清单。

**为什么会静默这么久**

`scripts/check-route-drift.mjs` 只在**一个方向**上校验：CLI 声明的每条端点都必须能在
后端找到。断言写的是「后端是 URL 契约的唯一真源」，于是只在 CLI 引用了后端没有的路由
时失败。**反方向从来没有检查过**：后端新增一族路由而 CLI 零覆盖，所有门禁全绿。

这不是覆盖率目标没定，是**缺陷方向没被覆盖**。实测下来后端 932 条路由里 CLI 只覆盖
301 条（68% 未覆盖），而云/发现这一族是 27 / 27 全未覆盖。

**本次接入**

新增 `cloud.*` 命令域（`src/agent/commands/cloud.ts`，27 条）：

| 组 | 命令 | 说明 |
|---|---|---|
| 能力清单 | `cloud.providers`、`cloud.discovery.health` | 厂商发现能力矩阵与流水线健康 |
| 云账号 | `cloud.accounts.{list,get,create,update,delete}` | 不分页，选择器数据源 |
| 云服务 | `cloud.services.{list,get,create,update,delete}` | 同上 |
| 云资源 | `cloud.resources.{list,get,create,update,delete}` | 分页，六个过滤器 |
| 发现来源 | `cloud.discovery.sources.{list,create}` | |
| 发现任务 | `cloud.discovery.jobs.{list,get,create,cancel,retry}` | |
| 发现结果 | `cloud.discovery.results.{list,apply,reject}` | |

MCP 精选工具 +4：`itsm_cloud_providers`、`itsm_cloud_accounts_list`、
`itsm_cloud_resources_list`、`itsm_discovery_jobs_list`；`itsm_discover` 补中文同义词
（云 / 多云 / 云厂商 / 云账号 / 云资源 / 发现 / 厂商），否则用中文查「云」一条都命中不了。

**风险分级按语义而非动词**

`deriveRisk` 是从动词名推的（`delete|create|update|…`）。两个命令会因此分级错误，
已显式声明：`cloud.discovery.jobs.retry`（`retry` 不在词表里 → 会被推导成 normal，
但它会新建任务）与 `cloud.discovery.results.apply`（`apply` 同理，而它**会写 CMDB**）。
三个 `delete` 与 `jobs.cancel` 保持 high-risk，走 `--yes` 门。

**反向覆盖检查（棘轮）**

`check-route-drift.mjs` 增加第四节：统计后端有、CLI 没有的路由，与
`scripts/route-coverage-baseline.txt` 比对，语义与门禁 C.6.4 一致——

- `current > baseline` → **FAIL**（必须在同一 commit 上调基线并写明理由）
- `current <= baseline` → PASS（下降是好事，提示同步下调）

本次 632 → **605**。目标不是 100% 覆盖：存量缺口（bpmn / ai / dashboard /
email-intake 等）是产品决策，不是构建门禁。要拦的是**静默回退**——新增后端路由必须
同时接入 CLI。

计数口径与脚本完全一致（后端从 `router/` 与 `handlers/` 静态扫描，CLI 取
`dist/agent/registry.js`）。该口径是启发式的、含噪声，但是确定性的，作为棘轮有效。
**上调前必须按脚本口径实测**，不要凭直觉改数——这与 C.6.4 上踩过的坑是同一类。

已反向验证：把基线从 605 调到 604，检查立刻变红并给出未覆盖清单。

```bash
cd itsm-cli && npm run check     # typecheck + enums + 双向漂移 + flags/positionals 审计 + 73 项协议测试
node scripts/check-route-drift.mjs
```

### 1.95 云服务类型基线：发现链路的隐藏前置数据（2026-10-25，含启动期写入）

**现象。** 五家厂商适配器都装配好了（§1.92/§1.93），但任何租户的云发现任务都在
scope 解析阶段整批失败：

```
load cloud service ecs: ... not found
```

**根因。** `DiscoveryJobExecutor.runScope` 每跑一个 scope，都要先按
`tenant_id + provider + service_code` 查到一条 `cloud_services` 才能把资源落到
正确的资源类型上；查不到就中止。而这张表此前**没有任何生产代码写入过**——
`CloudService.Create()` 只出现在单测里，seeder 零引用，迁移零 INSERT。
它是「手工登记云资源类型」的产品功能入口（`POST /api/v1/cmdb/cloud-services`），
从来没人把它当成发现链路的前置条件。

**本次变更。** 云服务类型成为 `cmdb-core` 组件的产品基线，按
`service/cloud/adapters.RegisterAll` 的实际装配结果预置 5 条：

| provider | service_code | resource_type_code | api_version |
|---|---|---|---|
| aliyun | ecs | instance | 2014-05-26 |
| tencent | cvm | instance | 2017-03-12 |
| aws | ec2 | instance | 2016-11-15 |
| volcengine | ecs | instance | 2020-04-01 |
| k8s | pod | pod | v1 |

- 写入按 `(tenant_id, provider, service_code, resource_type_code)` 唯一索引判存在性，
  **已存在的行一律不动**：租户给预置类型改的名称、分类、停用状态归租户所有。
- 条目带 `is_system=true`，便于与租户自建类型区分。
- 清单**不接 JSON 种子配置覆盖**：条目内容取决于运行时装配了哪些适配器，
  让配置能凭空增删厂商就会与注册表分叉。守卫测试
  `pkg/seeder/cloud_service_baseline_guard_test.go` 双向锁定两边同源。
- `cmdb-core` 的校验和包含这批条目，因此**存量安装的 `source_checksum` 会变**，
  重放该组件是预期行为而不是异常；`verify` 也新增这一项，缺行即该组件校验失败。

**升级影响与操作。**

- 服务启动的内联初始化只跑 **platform scope**（默认租户）。已有租户不会在重启时
  自动补上这批行——这与本仓库所有 per-tenant 基线的既有口径一致，不是本次新增的限制。
- 新租户经创建时下发的 `tenant.bootstrap.install` 命令自动获得基线
  （消费者调用 `ProvisionTenant`，与手工重跑是同一条路径）。
- 存量租户的补录用 `cmd/provision_tenant`：它重放同一套组件、幂等、只补缺项，
  已存在的云服务类型不会被覆盖。先核对状态再补：

```bash
cd itsm-backend
go run ./cmd/initialize -action verify -release-version "$ITSM_RELEASE_VERSION"
go run ./cmd/provision_tenant -tenant-id <已有租户ID>
```

`GET /api/v1/tenants/:id/initialization` 逐组件读回**实时校验**结果（不是历史版本标记），
补录前后可在不登机器的情况下核对 `cmdb-core` 是否通过。

**无 DDL。** 表、列、索引均未变动，本次只补数据。

**验证。** 升级后确认基线已落地，再跑一次发现任务：

```sql
SELECT tenant_id, provider, service_code, resource_type_code, is_system
FROM cloud_services ORDER BY tenant_id, provider;
```

```bash
cd itsm-backend && go test ./pkg/seeder/... ./handlers/cmdb/... ./handlers/capability/...
```

### 1.96 云发现结果回写配置项（2026-10-25，行为变更，无 DDL）

**变化。** §1.95 把发现链路跑通之后，任务只写 `cloud_resources` 与
`discovery_results`，配置项始终要人工录入——CMDB 与云上事实是两套账。现在发现会
按「云服务类型 → CI 类型」把资源落成配置项：新建、刷新，并在资源连续缺失时把已
链接的配置项标成同步滞后。

**映射范围。** 只登记产品基线里确实存在的 CI 类型，映射键是 `serviceCode|resourceType`：

| 云服务 | CI 类型 |
|---|---|
| aliyun/ecs、tencent/cvm、aws/ec2、volcengine/ecs（`instance`） | `cloud_vm` |
| k8s/pod（`pod`） | `kubernetes` |

表外的资源（OSS 桶、RDS 等）显式跳过并给出原因，不会凭空造 CI 类型，也不会把云主机
塞进 `server`。守卫测试
`pkg/seeder/cloud_service_baseline_guard_test.go::TestDiscoveryCIProjectionMatchesBaseline`
双向锁定：映射键必须能在 §1.95 的云服务基线里找到，目标 CI 类型必须在租户 CI 类型
基线里存在。

**两条产品口径（已拍板）。**

- 动态属性只从云标签推断（`env`/`owner`/`cost-center` 等），环境只在无歧义时回填。
  凑不齐 CI 类型的必填属性就不建账，记 `deferred` 交人工补全，**不臆造值**。
- 资源连续缺失（`missing_count` 达阈值）只把配置项的 `cloud_sync_status` 置为
  `stale`，**不动 `lifecycle_status`**——退役是人的决定；资源回来后自动回到 `success`。

**可见契约。**

- 任务 `summary` 新增 7 个计数：`ciCreated`、`ciUpdated`、`ciDeferred`、`ciSkipped`、
  `ciFailed`、`ciUnavailable`、`ciStaleMarked`，每条都带原因（如
  `unmapped_resource_type=oss|bucket`、`ci_type_missing=cloud_vm(tenant=3)`）。
- `discovery_results.ci_id` 现在会被写入，差异可反查配置项；响应字段 `ciId` 早已存在，
  不是新增契约。
- 手工对账 `POST /api/v1/cmdb/discovery/results/:id/apply` 在 CAS 到 `applied` 后同步
  回写配置项；`reject` 行为不变。
- `reconcile_policy=manual` 的资源在待决阶段不回写，只有应用后才建账。

**失败语义。** 回写永远不让发现任务失败：CI 域未装配记 `unavailable`，写库错误记
`failed`，两者都只留日志与计数。`discovered_wins` 与 `manual` 两条路径都如此。

**顺带修的缺陷。** 执行器的 `unchanged` 分支此前从不把 `lifecycle_state` 从 `stale`
改回 `active`——资源回来后永远停在 stale；现在回归即复位，并顺带把配置项的
`cloud_sync_status` 刷回 `success`。

**升级影响。**

- 无需迁移或改配置；首次发现会开始创建真实配置项，请先确认目标租户已装上 `cmdb-core`
  基线（§1.95），否则映射到的 CI 类型不存在，全部记 `skipped`。
- 已手工录入的同类云资源不会被自动识别为同一配置项：链接按
  `cloud_resource_ref_id` → `(tenant, provider, cloud_resource_id)` 顺序解析，命中多条
  时**故意不链接**（歧义交人判断），因此历史重复登记需人工合并。
- 前端 CI 编辑器「云资源同步状态」下拉新增 `stale`（滞后），此前该值无法选择也无法
  显示。

**验证。**

```bash
cd itsm-backend && go test ./handlers/cmdb/... ./pkg/seeder/... ./handlers/capability/...
```

E2E 覆盖：首轮建账、次轮改名但保留人工填写的描述与成本中心、第三轮标 stale、资源
回来后复位、手工对账应用后回填 `ci_id`、必填属性缺失时 `ciDeferred=1` 且任务仍成功。

### 1.97 LLM 调用按租户归集（2026-10-26，含 DDL：迁移 `20261026_add_ai_llm_calls_tenant_request`）

**变化。** `ai_llm_calls` 此前没有任何租户维度（tenant_guard 按「网关级可观测性」豁免），
AI 成本与延迟只有全平台口径；`GET /api/v1/ai/metrics` 还把平台平均延迟混在单租户指标里。
现在网关每次调用都从请求上下文回填 `tenant_id` / `request_id`（新增两列 +
`(tenant_id, created_at)` 索引），`/ai/metrics` 的 `avgResponseTimeSeconds`、`llmCallCount`
改为本租户窗口口径，并新增 `totalTokens`。

**升级动作。** 无需人工操作，启动/`migrate up` 自动执行新迁移。注意两点：
① 存量行无法回填归因（写入时没有任何可 join 的字段），统一落哨兵值 `tenant_id=0`，
按租户聚合时排除——升级后租户若此前无 LLM 调用，`responseTimeAvailable` 会如实转为
`false`，这是归因修复而非回归；② `X-Request-Id` 此前从未全局装配（`RequestIDMiddleware`
只定义未注册，审计行的 request_id 恒为空），现已挂上全局中间件链，响应头新增该字段，
客户端可复用它把一次请求的多次模型调用串起来。

**验证。**

```bash
cd itsm-backend && go test ./service/ ./middleware/ ./router/ ./migration/ ./internal/schema/ ./handlers/capability/...
```

回归锁覆盖：ctx 归因写入、无租户落哨兵 0、取消的 ctx 不吞观测行、聚合排除他租
户与窗口外行、空窗口如实全零、网关透传 ctx、中间件注入与真实路由装配。

### 1.98 云发现人工补全入口（2026-10-26，纯新增 API，无 DDL）

**变化。** §1.96 让发现按映射回写配置项，并定下「凑不齐 CI 类型必填属性就不建账、
记 `deferred` 交人工补全」的口径。但那次只把 `ciDeferred` 写进任务摘要的计数，
没有任何入口说明是哪些资源、缺哪些属性，也没有补录路径——deferred 资源就此沉底。
本次补上这条闭环：把「待人工补全」从摘要里的一个数字变成一张可操作、可建账的队列。

**新增接口。**

- `GET /api/v1/cmdb/discovery/pending-resources`（继承组级 `cmdb:read`，分页信封
  `{items,total,page,pageSize,totalPages}`）列出「已映射到 CI 类型、但因必填属性凑不齐
  而未建账」的云资源。每条给出目标 CI 类型、必填属性现状（`satisfied`、云标签命中的
  `currentValue`、`enumValues`、`defaultValue`）与 `missingAttributeNames` 缺失名单。
  已建账、未映射类型、CI 类型缺失三种资源都不入队，口径与投影阶段一致。
- `POST /api/v1/cmdb/discovery/pending-resources/:id/register`（`cmdb:write`）按提交值补录
  建账：请求体 `{name?, environment?, assignedTo?, attributes?}`，可选字段留空沿用云标签
  推断，`attributes` 与标签同名键按提交值覆盖；成功后回链 `cloud_resource_ref_id`，
  返回标准 `CIResponse`（含 `ciNumber`）。

**必填只有一个来源。** 补录队列算「缺哪些属性」与建账时的必填校验读的是同一份有效属性
定义查询（`CIAttributeValidator`：继承链子覆盖父、租户覆盖全局），不会出现「列表说缺、
建账说够」的双轨。

**失败语义。** 缺租户上下文 fail closed；跨租户读取被隔离，跨租户补录返回 404；属性校验
不过返回 400；资源已建账返回 409；回写服务未装配返回 503（`人工补全不可用`），而非假装
空成功。

**前端。** 「服务图谱注册中心」（`/cmdb/registry`）新增「待建账资源」页签与补录弹窗：
必填项就地校验、枚举走下拉、预填云标签现值，并按 400（补齐后重试）/ 409（已建账，刷新
列表）/ 503（服务未装配）分别提示，不再把三种失败混成一句「操作失败」。

**升级影响。** 无需迁移或改配置；仅新增两个只读/写入端点与对应前端页签。存量 deferred
资源在下一次打开该页签时即出现在队列里，无需重跑发现。

**验证。**

```bash
cd itsm-backend && go test ./handlers/cmdb/... ./service/ ./router/ ./handlers/capability/...
cd itsm-frontend && npm run test:unit -- --runTestsByPath src/lib/api/__tests__/cmdb-api.test.ts \
  src/lib/__tests__/api-contract.test.ts && npm run type-check
```

回归锁覆盖：投影口径排除（已建账/未映射/类型缺失）、成功建账（CI 编号、回链、人工环境
覆盖标签、默认值自动补齐）、失败语义（校验 400 / 冲突 409 / 未装配 503）与真实路由下的
跨租户读写隔离。

### 1.99 应用市场技能与插件停止返回虚假安装成功（2026-10-28，状态码变更）

- `POST /api/v1/marketplace/items/{id}/install` 与 `PUT /api/v1/marketplace/installations/{id}/config` 对 `skill`、`plugin` 返回 HTTP `501`、业务码 `5010`：当前没有分发和加载实现，不再新增、激活安装记录或保存配置。
- 连接器安装流程不变。技能、插件目录仍可浏览，历史安装记录可查看和卸载；历史 `active` 不是运行成功的证据，本次不修改存量数据。
- 配置接口对不存在、已卸载或其他租户的安装记录返回 `404/4004`，不再返回 `500/5001`。
- 调用方应展示服务端错误，不把上述失败作为成功安装，也不要自动重试未实现能力。无数据库迁移。
- **2026-11-03 更新：** 本节的 `skill` 部分已被 §1.102 取代（技能已接真实装载，安装返回 `200` + `active|failed`）；`plugin` 的 `501` 语义仍有效。

### 1.100 问题知识反查移除重复读面（2026-10-31，端点移除 + 写入行为变更）

- `GET /api/v1/problem-knowledge-articles/problems/{id}` 已移除，请求返回 `404`。该端点忽略路径中的 `problemID`、返回租户内全部知识文章，不能表达「由该问题沉淀」。反查请改用 `GET /api/v1/problems/{id}/knowledge`（按 `source_problem_id` 过滤，校验问题可见性与分类权限）。
- `POST /api/v1/problem-knowledge-articles` 保留，但请求中的 `problemId` 现在必须指向当前租户存在的问题：跨租户或不存在统一返回 `404/4004`，且文章会写入 `source_problem_id`。此前 `problemId` 被丢弃，投放的文章在调查摘要与新反查端点中都不可见。
- 影响面：仅自定义集成若调用过被移除的 GET 需要迁移；使用调查页沉淀的前端无需改动，但历史遗留的无来源文章不会自动补 `source_problem_id`。无数据库迁移。

### 1.101 内置流程模板自动升级；在途服务请求需终止重建（2026-10-31，行为变更，无 DDL）

- **启动部署改为版本感知。** 服务启动时仍会为每个 active 租户部署内置 BPMN 模板，但不再「key 已存在就跳过」。现在读取模板内声明的 `metaData version`：版本更高则以新版本发布，旧定义保留、仅新版本标记为 `is_latest`；版本更低不会降级；版本相同但内容变化时自动递增 patch 版本。定义写入与 `is_latest` 翻转在同一事务内完成，多副本并发部署由 `(tenant_id, key, version)` 唯一约束兜底。
- **服务请求模板 2.0.0 → 2.1.0 是结构性变更。** 2.1.0 删除了「请求受理」用户任务（提交即受理），审批/履约任务新增 `taskPurpose`/`approvalLevel`，审批人改由启动变量 `approval_plan` 提供。升级前已启动、仍在运行的旧实例不会自动迁移；旧实例停在新模板已不存在的节点，且旧「请求受理」会被审批桥接当作审批待办，无法正常结束。
- **处置方式：统一终止并提示重建。** 升级后执行一次运维命令（先 dry-run 确认清单）：
  ```bash
  cd itsm-backend
  # 只列出，不写入
  go run ./cmd/service-request-maintenance -actor-id <管理员用户ID>
  # 确认清单后执行
  go run ./cmd/service-request-maintenance -actor-id <管理员用户ID> -apply
  ```
  - `-tenant-id <id>` 只处理指定租户；缺省处理全部 active 租户。`-reason "..."` 可覆盖默认原因。
  - 命令只处理 `business_key=service_request:<id>` 且 `definition_key=service_request_flow`、绑定非最新定义的 `running/suspended` 实例。
  - 执行时终止流程实例、作废待审批步骤、把请求置为 `cancelled`，写入 `cancel_stale_process_instance` 审计，并给发起人发系统通知提示重新提交；重复执行为幂等。
  - `provisioning`（交付中）、`delivered`、`rejected` 的请求只报告不处理，由运维确认交付结果后人工收口。
- **不执行该命令的后果：** 旧实例会长期悬挂，审批收件箱里可能出现无法推进的待办；新提交的请求不受影响，会直接使用 2.1.0。无数据库迁移。

### 1.102 应用市场：技能改为真实装载，新增升级/自动升级/依赖对齐端点（2026-11-03，状态码变更 + 新增端点 + 目录写入校验）

本节取代 §1.99 中关于 **skill** 的部分；plugin 的 `501` 语义保持不变。

- **技能安装不再是 `501`。** `POST /api/v1/marketplace/items/{id}/install` 对 `type=skill` 返回 HTTP `200`，`data.status` 只有两种真实结果：
  - `active`——版本行的 `manifestPath=skill://<技能码>` 命中本进程已注册的技能运行时；
  - `failed`——定位符缺失、格式非法或该技能码在当前进程未注册，`errorMessage` 会列出本进程可用的技能码。
  安装结果反映**运行态**，不是「记录写成功」。技能没有制品下载层：装载的是随本后端版本编译进去的代码，`downloadUrl` 不参与交付。
- **技能配置面收敛为不可用。** `PUT /api/v1/marketplace/installations/{id}/config` 对 `skill` 返回 `400`（技能由代码实现，配置项没有执行者），对 `plugin` 仍返回 `501`。此前技能可以保存一份永远不会生效的配置。
- **三个新端点**（均在 `/api/v1/marketplace` 下，`marketplace:read` / `marketplace:write` 门禁，租户 fail-closed）：
  - `POST /items/{id}/upgrade`——升级与回滚同一入口。`targetVersion` 可省略（升到目录当前 `latestVersion`）、可带 `v` 前缀、可指名比当前更旧的版本（即回滚）；目标必须是目录里已发布的版本行。同版本重复调用返回 `200` 且不写数据；目标版本无法解析时**点名了版本返回 `400`、未点名而目录里没有可用版本返回 `409`**；运行态没能起来返回 `409` 且安装记录保持原版本原状态。
  - `PATCH /items/{id}/auto-upgrade`——请求体 `{"autoUpgrade": true|false}`。该字段是必需布尔值：`false` 是合法关闭，缺字段返回 `400`；改动落审计。开关生效后由 worker 每 15 分钟执行一轮（仅 `ITSM_PROCESS_MODE=worker|all`），单个商品失败不影响同轮其他商品。
  - `GET /dependency-status`——存量安装的依赖对齐报告，`data` 为 `{tenantId, checkedAt, total, satisfied, unsatisfied, declarationMissing, findings[]}`。每条 finding 的 `status` 为 `ok` / `unsatisfied` / `declaration_missing`；第三态表示目录里缺该商品的已发布版本行、没有依赖声明可查，**不得当作健康**。该端点只读，不修数据。
- **目录写入与上架拒绝 plugin。** `POST/PUT /api/v1/marketplace/items` 及发布动作对 `type=plugin` 返回 `400`；历史种子商品 `jira-sync-plugin` 置为 `deprecated`（保留，不删除——安装记录与审计仍引用它）。API 新增可交付类型判定字段 `deliverable`（连接器/技能为 `true`，插件为 `false`），前端与调用方应读这一个字段，不要自行按 `itemType` 枚举。
- **商品详情与安装列表的形状变化。** 商品详情新增 `versions[]`（仅已发布版本，含 `version`/`changelog`/`releasedAt`，按发布倒序；不下发 `manifestPath`、`downloadUrl`、`configSchema`）；商品**列表**不含 `versions`，表示未加载而非没有。安装列表每行新增来自商品边的平铺字段 `itemName`、`itemTitle`、`itemDescription`、`itemIconUrl`、`itemType`、`deliverable`、`latestVersion`、`upgradeAvailable`；商品边未加载时 `upgradeAvailable=false`。`config` 继续脱敏，出站响应不含 `tenantId` 与 `edges`。
- **无数据库迁移。** 上述行为全部落在既有列（`marketplace_item_versions.manifest_path`、`tenant_installations.auto_upgrade/error_message`）。升级后建议调用一次 `GET /marketplace/dependency-status` 确认存量商品的版本行是否补齐。

### 1.103 应用市场两个列表的信封形状，与安装端点的路径参数改名（2026-11-04，破坏性：响应结构变更）

清卷全新部署后的产品功能测试打出的唯一失败项，属于本项目自己的列表契约未落实，不是外部协议变更。

- **`GET /api/v1/marketplace/installations` 不再返回裸数组。** `data` 现为 `{items, total}`。
  该列表是「不分页的列表」：`ListInstallations` 按 `tenant_id` + 状态整表取回，服务层没有 `Offset/Limit`，
  因此**不伪造** `page/pageSize/totalPages`。集成方需把 `data` 当数组读的代码改成 `data.items`。
- **`GET /api/v1/marketplace/items` 与 `GET /api/v1/marketplace/catalog/items` 补齐 `totalPages`。**
  两者原本声明了 `page/pageSize` 却缺 `totalPages`，调用方无法核对是否还有下一页；服务层确实做
  `Count + Offset/Limit`，所以按标准五元组 `{items, total, page, pageSize, totalPages}` 补全，而不是降级成不分页。
- **`GET /marketplace/installations/{itemId}` 与 `PUT /marketplace/installations/{itemId}/config` 的路径参数是商品 ID。**
  安装记录按 `tenant_id + item_id` 定位，而出站 DTO 同时有 `id`（安装行主键）与 `itemId`（商品 ID）；
  此前参数名叫 `{id}`，把列表里的 `id` 填进 URL 会命中另一条安装或 404，配置写错记录比报错更糟。
  本次只改**声明名**（Gin 路由参数、Swagger `@Param`/`@Router`、文档），HTTP 路径形状与请求方式不变，
  已按商品 ID 调用的客户端**无需改动**；此前误用安装行主键的调用方会继续拿到 404，但语义现在与文档一致。

### 1.104 问题调查域「关联」桩端点退役，问题关联统一到 problem 域（2026-11-10，破坏性：端点移除）

调查子域的两个关联端点从未真正工作（一个假成功不写库、一个恒返回空），本次整体移除。问题关联只有一个真实入口，已是问题详情页的默认 Tab：

- **`POST /api/v1/problem-relationships` 已移除。** 创建问题关联改用 `POST /api/v1/problems/:id/associations`，body：`{"relatedType":"ticket|incident|change","relatedIds":[1,2]}`（`relatedIds` 至少一个，目标资源按租户校验）。
- **`GET /api/v1/problems/:id/relationships` 已移除。** 读取改用 `GET /api/v1/problems/:id/associations`；删除改用 `DELETE /api/v1/problems/:id/associations`，body：`{"relatedType":"ticket|incident|change","relatedId":1}`。
- **`GET /api/v1/problems/:id/summary` 不再返回 `relationships` 字段。** 该字段此前硬编码为空数组，前端调查 Tab 的关联子页是死面，已一并删除；需要关联数据请调用上面的 associations 端点。

权限码不变（`problem:read` / `problem:write`）。无 DDL、无数据迁移——被移除的桩从未写入任何数据，存量问题关联（Ent 边）不受影响。

### 1.105 AI Agent 权限适配 Phase A：审批权拆码、end_user 收权、服务间令牌 fail-closed（2026-11-17，破坏性：权限收窄 + 部署必填项）

三项安全收紧同时落地，自部署用户须逐一核对：

**① `ai:approve` 拆码与 end_user 收权。** AI 工具审批端点 `POST /api/v1/agent/tools/{id}/approve` 的权限从 `ai:write` 改为新增的 `ai:approve`；内置种子里 `end_user` 不再持有 `ai:write`（也不再持有 `ai:approve`）——最终用户不应审批「AI 代人写操作」。`admin` / `manager` / `it_admin` 显式授予 `ai:approve`，`super_admin` / `sysadmin` 经全码自然持有。**影响**：end_user 的「删除 AI 会话（`DELETE /ai/conversations/:id`）、删除分析结果、`POST /ai/feedback`、`POST /ai/audit`、`PATCH /ai/audit-logs/:id`」将返回 403；确有此需求的存量租户由管理员显式授予 `ai:write`（这些端点仍挂 `ai:write`）。此外 service 层新增**审批人资格矩阵**：放行票的审批人须持有目标工具的 `resource:action` 权限（如审批 `create_ticket` 须持 `ticket:write`）；拒绝票不受资格限制。

**② `POST /api/v1/ai/tickets/{id}/analyze` 补双权限。** 该端点从仅 `ai:read` 改为 `ai:read` + `ticket:read`（与 investigate / incident analyze 同口径）。持 `ai:read` 但无 `ticket:read` 的角色此后 403。

**③ 服务间令牌 fail-closed（部署必读）。** itsm-ai-service 从「未配 `AI_SERVICE_TOKEN` = 不启用鉴权（放行）」收紧为「未配令牌 = 除 `/health` 等公开路径外全部 401」。`docker-compose.prod.yml` 已将 `AI_SERVICE_TOKEN`（backend 与 ai-service 两处）与 `ITSM_BACKEND_TOKEN` 改为**必填**——缺失时 compose 拒绝启动。**升级动作**：在 `.env.prod` 配置三个变量（`AI_SERVICE_TOKEN` 两侧同值，建议 ≥32 字符随机串，如 `openssl rand -hex 32`）。本地开发如需旧行为，在 sidecar 侧显式设置 `AI_SERVICE_AUTH_MODE=disabled`（生产禁止，启动日志与 `/health` 的 `auth.serviceToken=disabled` 会持续暴露该降级态）。`/health` 的 `auth.serviceToken` 从二态改为三态：`enabled` / `fail-closed`（缺令牌）/ `disabled`（显式降级）。

无 DDL；权限种子在下次启动播种时自动收敛（`ai:approve` 入库、end_user 的 `ai:write` 撤销由播种器按权威源同步）。

### 1.106 AI Agent 权限适配 Phase B3–B6：新增 ai:triage 码、ToolInvocation 业务外键列（2026-11-17，权限扩大 + 新增 DDL）

**① 新增权限码 `ai:triage`（分诊/SOP 起草面）。** 这是**权限扩大**项：`technician` / `agent` / `manager` / `it_admin` / `change_manager` 与 `sysadmin` 会在下次启动播种时自动获得 `ai:triage`（用于 DDL 分析/分类与 SOP 起草工具）；`end_user` 不获得。它的资源动作是 `ai:triage`，DDL/SOP 四个只读工具（见②）用它做工具级 RBAC（Gate 2）。如你的租户需要对某些角色收紧，请在播种后于角色权限配置中撤销对应码——但注意撤销后这些角色将无法执行 DDL/SOP 工具（fail-closed，符合预期）。

**② 四个新 AI 工具与 DDL 流程骨架（无业务副作用）。** `analyze_ddl` / `classify_ddl` / `generate_sop` / `refine_sop` 注册为只读工具（不写业务状态、免人工审批）；新增内置 BPMN 模板 `ddl_ai_approval_flow`（`status=skeleton`，不进部门清单、不自动绑定任何流程）。**边界**：DDL 工单当前仍是 `ticketType=database-change` 预设，工单实例不存储 SQL 自定义字段值——本批是权限骨架，不是可用的端到端 DDL AI 审批流；模板尚未接 ServiceTask handler，不会自动运行。`generate_sop` 依赖 RAG 检索服务装配，未装配时明确报错（不静默产出空 SOP）。

**③ `tool_invocations` 新增两列（需执行迁移）。** 新增可空列 `ticket_id` / `change_id`（Integer），用于替代 `ai_audit.input_ref` 字符串弱关联，可按工单/变更反查 AI 工具调用链；附 `(tenant_id, ticket_id)` / `(tenant_id, change_id)` 部分索引。**升级动作**：执行迁移 `migrations/20261117_tool_invocation_business_refs.sql`（幂等，`IF NOT EXISTS`，可安全重放）；回滚用同名 `_down.sql`。两列可空，存量行自动为 NULL，不影响既有审计记录。若你的部署走 ent auto-migrate（开发环境），启动时会自动补列。

无破坏性行为变更；唯一需运维动作的是③的迁移（生产）与①的播种后权限复核。

### 1.107 CMDB 行级权限：`owned_by` 自由文本 → `owner_id` 用户外键 + 数据认证任务表（2026-11-19，行为变更 + 新增 DDL）

**① `owned_by` 降级为纯展示字段，权限判定改用 `owner_id`（行为变更，需执行迁移）。**
`configuration_items` 新增可空列 `owner_id`（Integer，指向 `users.id`）、`department_id`
（Integer）、`last_confirmed_at`（Timestamp）、`confirmed_by`（Integer）。`owned_by`
**保留不删**（存量读兼容、列表展示），但它在代码里已不再是权限依据：写路径以 `owner_id`
为准，并把 `owned_by` 覆盖成该用户的**显示名**（`name` 优先，回退 `username`）。

**升级动作**：执行迁移 `migrations/20261119_ci_owner_fk_and_certification.sql`（幂等，
`ADD COLUMN IF NOT EXISTS`，可安全重放）。迁移会**按租户回填 `owner_id`**，分两段：
先按 `username` 精确匹配（租户内唯一，不会误配），再按 `name` 兜底（**仅当租户内
该姓名唯一时**才回填）。匹配不上或姓名歧义的保持 NULL，原 `owned_by` 文本保留不删、
待人工核对后补录。回滚用同名 `_down.sql`（DROP 3 索引 + 4 列，**不删**
`ci_certification_tasks`——该表由 ent schema 管理，auto-migrate 环境自动建）。

🔴 **为什么姓名兜底要限唯一性**：`name` 不是唯一键。同名两人的租户里，
`UPDATE ... FROM` 多行命中时 PostgreSQL 会任意挑一行，等于把资产随机挂到某人名下。
这种「看起来成功」的错误比留 NULL 更坏——NULL 至少能在「未归属资产」清单里被人发现。
同理不能图省事写成 `COALESCE(NULLIF(username,''), NULLIF(name,''))`：它只取第一个
非空值，当某用户 `username='zhangsan'` 而 `name='张三'` 时，存量 `owned_by` 里写
「张三」的行会静默匹配不上（而本批新写路径正是优先写 `name`）。

**② 业务读面开始应用行级过滤（行为变更，请重点核对）。** `GET /api/v1/cmdb/cis`
（配置项列表）现在按 `DataScope` 收窄：管理角色（`IsDataScopeAllRole`）全租户可见，
其余角色只看见 `owner_id = 自己` 或 `department_id = 本部门` 的 CI。**刻意保留一条宽口径**：
`owner_id` 与 `department_id` **双 NULL** 的 CI 视为**租户公共资产**，所有角色都可见。

🔴 这条宽口径不是偷懒：存量 CI 在迁移后大多没有 owner（回填只能匹配上的才有），
若把「未归属」判为不可见，上线当天所有非管理角色的 CMDB 列表会**整体变空**——
那是把共享资产库对一线关停，不是权限收紧。真正想收窄时，请先把资产归属补全（或用
部门归属），而不是依赖过滤把未归属数据藏起来。

`department_id <= 0` 时不加部门谓词（`DepartmentIDEQ(0)` 会命中零值脏行，等于凭空放行）；
`user_id <= 0`（如 service 主体）返回空集而非全量。

**治理看板不接行级过滤**（`GET /cmdb/governance/report` 仍是**全租户**质量视图）：
质量指标若按个人可见范围收窄，运维看到的永远只是自己那几条资产的完整率，
「租户真实数据质量」这个用途就失去了。这也是端点的读面权限仍是 `cmdb:read` 的原因。

内部调用方（AI 工具、导出、报表）走同一 service 但**不注入 scope**，保持旧的租户级语义
——它们的调用链各自已有权限门，行级过滤是 HTTP 业务读面的额外收窄。

**③ 新增端点（纯新增，无破坏性）。** `GET|POST /api/v1/cmdb/certification/tasks`、
`POST /api/v1/cmdb/certification/tasks/{id}/confirm`。复用 `cmdb:read` / `cmdb:write`，
**不新增权限码**（因此存量租户无需补播种迁移，不会出现「端点已注册但所有角色 403」）。
详见 `docs/api-reference.md`「CMDB 数据认证任务」。

**④ 前端页面新增。** `src/app/(main)/cmdb/certification`（菜单「CMDB → 数据认证」），
权限 `cmdb:read`。CI 编辑页的负责人输入从自由文本改为用户选择器（提交 `ownerId`）；
编辑页显式传 `ownerId: 0` 表示清空——负责人必须能卸掉（离职/转岗），
自由文本时代的「把字段留空」在指针语义下不再等于清空。

**⑤ 能力矩阵标注为 Pilot，不宣称 GA。** `cmdb.certification` 在 `/api/v1/capabilities`
中标 `MaturityPilot`，剩余阻断如实列出：无周期生成器（认证仍需人工逐条发起）、
未经真实租户验收。

**⑥ `GET /cmdb/governance/report` 响应新增 `certification` 块（纯新增字段）。**
包含 `verified` / `neverConfirmed` / `staleConfirmed` / `freshConfirmed` /
`freshnessPct` / `freshThresholdDays`。三桶互斥完备（和恒等于 `verified`），
可直接画堆叠条。**对接方须注意两个分母不同源**：`certification.verified` 排除退役 CI，
`quality.assessable` 不排除——不要拿其中一个去校验另一个。`verified=0` 时
`freshnessPct` 恒为 0，含义是「没有可评估资产」，不是「全部过期」也不是「全部新鲜」。
阈值当前 90 天，且随响应下发（`freshThresholdDays`），**不要在客户端硬编码**。
该字段为纯新增，不改变既有字段语义，未升级的旧前端会忽略它、照常工作。

**迁移与回填是两件事**：建列由 ent auto-migrate（开发）或迁移脚本（生产）完成；
`owner_id` 回填只在迁移脚本里做。生产环境 `ITSM_AUTO_SEED=false` 时务必确认迁移已执行，
否则 `owner_id` 列不存在会让所有 CI 查询报错。

### 1.108 权限体系产品化修复：AI 工具行级范围、主体显式化与启动严格校验（2026-11-25，行为变更 + 迁移 + 新环境变量）

六批修复来自 codex 权限审计的三条 P1 与三条 P2。**下列四项会改变用户可见行为，升级前必须确认**：

**① AI / MCP 工具的工单与 CI 读取从此遵循登录者数据范围（安全修复）。**
此前 `list_tickets` / `list_cis` 工具只按租户过滤，普通角色经 AI 助手或 MCP 通道能读到同租户他人的工单与已归属他人的 CI，而同一用户在工单/CMDB 页面只能看到本人范围。修复后工具读面与页面统一：普通角色只看本人创建/受理的工单、本人持有或未归属的 CI，管理角色仍全租户可见。**依赖 AI 工具读取他人数据的自动化流程会收窄**——请为其配置具备管理角色的服务账号，而不是给普通角色扩权。CI「owner_id 与 department_id 双空 = 租户公共资产」的既有产品规则不变；治理看板仍是全局质量视图。

**② 审批列表 / 详情的工具调用响应新增 `principal`、`identitySource` 两个字段（纯新增）。**
`principal` 为 `human` / `agent` / `service` 之一，标识这条调用的真实发起主体；`identitySource` 为 `stored`（新记录的服务端主体信封）/ `inferred`（无信封的存量记录按 policyVersion 兼容推断）/ `unreadable`（信封损坏，读面保留原始参数供排查）。`arguments` 字段现在返回**剥离内部信封后的裸参数**，不再暴露服务端存储格式。旧前端忽略新增字段照常工作。

**③ 启动期权限目录严格校验，默认开启（可用性取舍）。**
`internal/authz.Registry.ValidateBootstrap` 此前没有生产调用点，DB 缺码或 `code != resource:action` 只会在运行期以 403 暴露。现在服务启动时会逐租户校验权限目录；**默认 `strict`：任一已初始化租户的目录损坏或缺码即拒绝启动**（sugar.Fatalw）。空库（全新安装、迁移/播种尚未运行）自动跳过，不打断首装链。需要临时降级时设置 `ITSM_AUTHZ_BOOTSTRAP_VALIDATION=report`（只记 warning 继续启动），但这是过渡手段，不是推荐常态。回滚顺序：先把该变量设为 `report` 再降级镜像，避免新旧 worker 对 invocation 主体格式的理解分叉。

**④ 新增 sysadmin MCP 授权补偿迁移（会补回主动撤权的关联）。**
`20261118_mcp_read_permission.sql` 漏给 sysadmin 建 `mcp:read` 关联，存量 `ITSM_AUTO_SEED=false` 实例升级后 sysadmin 访问 MCP 得到 403（用 super_admin 验收发现不了，因其 `*:*` 直通）。新迁移 `20261125_reconcile_sysadmin_mcp_read.sql` 按租户幂等补齐所有 sysadmin 的该关联。**产品决策：全量自动补齐**——如果管理员此前主动撤销过某 sysadmin 的 `mcp:read`，本次会一并补回。该决策的对应回滚 `20261125_reconcile_sysadmin_mcp_read_down.sql` 会移除所有 sysadmin 的 `mcp:read` 关联（不改其它角色、不删权限码），升级前若有定制撤权请记录清单以便回滚后人工恢复。迁移测试在 sqlite 上以真实 SQL 字节验证补齐/幂等/跨租户/down 四态。

**⑤ 身份新鲜度与主体持久化的内部语义变化（无 API 破坏）。**
已批准的工具调用在执行前会重新加载发起人的当前账号状态与角色：降权、停用、删除、租户归属变更后不再按旧角色快照执行，审批人复核页也显示当前能否执行。工具调用的主体不再从 `policy_version` 或 `approval_state` 间接推断，而是由服务端在 `arguments` 中保存版本化信封（形如 `{"_itsmInvocation":{"version":1,"principal":"service"},"toolArguments":{...}}` 的内部布局，不对外暴露）。**多副本滚动升级期间请保持双读兼容**：新格式由新版本写入，旧版本 worker 不识别信封会拒绝执行；请先升级所有 worker/backend，再开启新写入。

### 1.109 组织与权限域修复：MSP 委托关系校验与租户生命周期（2026-11-26，行为变更 + 迁移）

来自 codex 组织与权限基础域审计的 P0-3 / P0-4。**未使用 MSP 模式的部署不受任何影响**；启用 MSP（`/api/v1/msp/*`）的部署请按下列两项核对。

**① 分配创建要求「服务商↔客户」委托关系真实存在（行为收窄）。**
`POST /api/v1/msp/allocations` 此前只校验目标租户是 customer 类型，从不校验该客户是否属于操作者所在的服务商——服务商 A 的管理员可把客户分配给服务商 B 的客户（随后经 `AllowedCustomers` 访问 B 的客户工单）。现在分配必须满足：目标客户的 `msp_provider_id` 指向**目标 MSP 员工所属的服务商租户**，且该值非空。委托关系由租户管理接口维护（`tenants` 的 `mspProviderId`），**分配记录本身不再能建立授权**。

平台级 `super_admin` / `sysadmin` 同样受此约束——他们可以在任意服务商下操作，但分配的对象必须是「该客户已归属的服务商」的员工。**跨服务商托管（同一客户同时由多家服务商管理）当前不被支持**：客户归属是单值字段（`msp_provider_id`），多家服务商场景需要产品侧另行设计。

**新增回填迁移 `20261126_backfill_msp_provider_ownership.sql`：** 该字段此前只有租户管理 API 一条写入路径且前端无设置入口，存量客户租户普遍为空——不兜底的话升级后存量 MSP 租户会因「委托关系缺失」全线被拒（fail-closed 是正确的安全默认，但会造成业务中断）。迁移从**既有活跃分配**（`msp_allocations.deassigned_at IS NULL`）反推归属：只有当某客户的全部活跃分配都指向同一个服务商时（即归属无歧义）才回填。**多服务商歧义、仅有已解除分配、无任何分配的行一律不回填**，保持 NULL，需人工核对后经租户管理 API 显式设定。对应回滚 `20261126_backfill_msp_provider_ownership_down.sql` 按同一判据清空回填写入的值（局限见该文件顶部说明）。迁移在 sqlite 上以真实 SQL 字节验证回填 / 歧义不回填 / 幂等 / down 四态。

**② MSP 路由不再豁免租户生命周期（行为收窄）。**
MSP 路由族是 `tenant-bypass`（不挂 `TenantMiddleware`），此前服务商与客户租户的 `status` / `expires_at` 从不检查——客户租户被暂停或过期后，持有效分配的 MSP 员工仍可继续访问其数据。现在：

- 服务商自身租户被暂停（`status != "active"`）或过期（`expires_at` 已过）→ 该 MSP 员工的 `/api/v1/msp/*` 请求一律 403（口径与普通租户路径一致，文案同为「租户已被暂停或过期」/「租户已过期」）；
- 客户租户被暂停或过期 → 不再出现在 `AllowedCustomers` 里（客户目录同步隐藏），请求头 `X-Customer-Tenant-ID` 指向该客户时返回 403 且文案与「未分配」可区分（「客户租户已被暂停或过期」/「客户租户已过期」 vs 「MSP员工无权访问此客户租户」）；
- 客户租户改换服务商（`msp_provider_id` 变更）→ 旧分配记录不再授予访问权。

**③ 客户目录与工单访问统一到同一份已验证范围。**
`GET /api/v1/msp/customers` 此前直接返回该 MSP 员工的全部有效分配客户（含已暂停 / 已过期 / 已改换服务商的）。现在与工单访问使用同一份经过 provider 归属与生命周期校验的范围。

### 1.110 组织与权限域修复：角色停用对主角色生效（2026-11-27，行为变更）

来自 codex 组织与权限基础域审计的 P1-5。**行为变更，不涉及数据库迁移。**

**① 停用角色现在对主角色同样生效（行为收窄，请先核对现有角色启用状态）。**
此前在角色管理里把某个角色设为「停用」，只会撤销它作为**附加角色**（`user_roles` 多对多）的授权；持有该角色作为**主角色**（`users.role`）的用户权限全部照旧生效——停用只撤销了一半。现在停用对两种用法一致生效：主角色用户会立即失去该角色授予的全部权限。

**升级前请核对**：如果贵方此前用「停用主角色」当作某种软性开关（期望用户仍可访问），升级后这类用户会被拒。这类操作请改为「调整该角色的权限码集合」（`PUT /api/v1/roles/:id` 的 `permissions` 字段），语义是「收窄授权」而非「停用身份」。

**② 停用不会回退到编译期默认权限。**
停用语义是「显式撤销」，与「该租户尚未配置这个角色」严格区分。停用的角色不会经默认权限基线复活；租户完全没有角色行时的既有兜底行为不变。

**③ `super_admin` 的停用不改变其直通判定（有意保留）。**
平台超管的授权不来自角色表的权限绑定（走 `*:*` 旁路），停用其角色行本就不改变任何授权面；且它是平台级兜底身份（内置词表 + 删除双防线保护），一旦停用生效会一并锁死唯一的管理员恢复通道。此立场与既有的内置角色删除保护一致。**如需撤销某个超管的权限，请改用用户管理侧的停用/角色调整，而不是停用 `super_admin` 角色本身。**

**④ 多副本部署无需额外操作。**
角色状态变更走既有写路径即失效并广播相关权限缓存（Redis 频道），其它副本同步生效。

### 1.111 工单类型读取接口权限口径对齐（2026-12-05，破坏性：自定义角色需补授权）

**① 读取权限从 `ticket:read` 改为 `ticket_type:read`。**
`GET /api/v1/ticket-types` 与 `GET /api/v1/ticket-types/{id}` 此前校验 `ticket:read`，导致只持 `ticket_type:*` 的服务目录管理员「菜单可见、列表 403」；现按权限目录定义统一校验 `ticket_type:read`，与 `GET /api/v1/ticket-type-presets` 同口径。侧栏配置页 `/tickets/types` 的展示闸改为 `ticket_type:manage`，只读角色不再看到自己无法操作的配置页。

**② 自定义角色必须手工补授。**
`pkg/seeder` 的 `seedRolePermissions` 只对 `BuiltinRolePermissionCodes()` 中的内置角色幂等补齐授权，未定义的自定义角色会被跳过（只增不减，不会反向删除既有授权）。本次已给五个内置角色（变更/问题/知识经理、最终用户、技术员）补 `ticket_type:read`。**自建的建单角色**若只持有 `ticket:read`，升级前或升级后请通过角色管理接口 `PUT /api/v1/roles/:id` 的 `permissions` 字段补授 `ticket_type:read`，否则建单页类型下拉与详情读取会返回 403 / `code: 2003`。需要进入类型配置页的角色另需 `ticket_type:manage`。

**③ 无数据库迁移、无历史菜单删除。**
改动走既有 seeder 与权限缓存广播，零 DDL、零历史数据清理。回滚时请一并回滚路由权限码与菜单展示码，否则菜单可见性与接口鉴权会再次漂移。

### 1.112 BPMN 版本号改为原样字符串寻址（2026-12-06，破坏性：响应字段类型 + 版本参数语义）

**① 响应字段 `version` 从整数改为字符串。**
`GET /api/v1/bpmn/versions`、`GET /api/v1/bpmn/versions/{key}/{version}` 与版本比较响应里的
`version` 现在是 `process_definitions.version` 列的原始字符串（`"1.0.0"`、`"1.1.0"`），
不再归一化成主版本号。按整数解析该字段的调用方（`int(v)`、`v > 1`、`v + 1` 等）必须改为
字符串处理；需要比较新旧时按分段数值比较，不能直接比字符串（`"1.9.0"` 字典序大于 `"1.10.0"`）。

**② 路径与查询参数 `version` 必须与列表返回值逐字一致。**
`PUT /api/v1/bpmn/versions/{key}/{version}/activate`、`.../rollback`、
`GET /api/v1/bpmn/versions/{key}/{version}`、`DELETE /api/v1/bpmn/process-definitions/{key}?version=`
均按 (key, version) 字符串精确匹配。此前传 `1` 之所以"能工作"，是因为读侧把 `1.1.0` 也当成了 `1`；
现在传 `1` 查不到 `1.0.0`，返回 404 / `code: 4004`。请把列表返回的 `version` 原样回传。

**③ 新版本号生成规则统一。**
`POST /api/v1/bpmn/versions` 与设计器创建/发布共用同一规则：`major.minor.0`，minor 递增、patch 归零。
此前版本接口产出纯整数（`2`、`3`），与设计器的 `1.1.0` 混存于同一 key，导致版本寻址错行。
存量数据不做迁移：历史纯整数版本（`1`、`2`）仍按原字符串可寻址，只是下一个版本会是 `N.1.0` 形态。

**④ 无 DDL、无数据迁移。**
只改读取映射与参数校验，`process_definitions.version` 列类型不变。回滚需同时回滚后端 DTO 与
前端 `WorkflowDefinition.version` 类型，否则前端会把 `"1.1.0"` 当数字解析成 `1`。

## 2. 环境变量变更

本次升级**移除了多个"幽灵配置项"**（在示例文件中声明但代码/Compose 从不读取，用户配置了也不生效），并修正了一个 Grafana 密码安全缺陷。

### 2.1 已移除的变量（从 `.env*` 示例中删除）
如你的 `.env` 仍设置了以下变量，它们现在**无任何效果**，可安全删除：

| 变量 | 原位置 | 说明 |
| --- | --- | --- |
| `SLA_CHECK_INTERVAL` | `.env.example` / `.env.dev.example` | SLA 扫描间隔实际硬编码在服务内 |
| `ESCALATION_CHECK_INTERVAL` | `.env.example` / `.env.dev.example` | 升级检查间隔硬编码在服务内 |
| `EMBEDDING_PIPELINE_INTERVAL` | 全部示例 | 知识库 RAG 未读取该 env |
| `EMBEDDING_BATCH_SIZE` | 全部示例 | 同上 |
| `EMBEDDING_FULL_PASS_SIZE` | 全部示例 | 同上 |
| `MINIO_PORT` | `.env.example` / `.env.dev.example` | MinIO 未随默认部署启动（见 2.3） |
| `GRAFANA_PASSWORD` | 全部示例 | **已废弃**（见 2.2） |
| `ENABLE_METRICS` | `.env.prod.example` | 代码实际读取 `ITSM_ENABLE_PUBLIC_METRICS`；Compose 中残留的 `- ENABLE_METRICS=true` 已删除（死配置） |

### 2.2 新增 / 修正：`GRAFANA_ADMIN_PASSWORD`（安全修复）
原 `GRAFANA_PASSWORD` 从未被 Grafana 读取（Grafana 实际读 `GF_SECURITY_ADMIN_PASSWORD`），导致 Grafana 管理员密码静默回退到弱默认 `admin123`。

- 生产示例新增 `GRAFANA_ADMIN_PASSWORD=`（建议强密码）。
- `scripts/deploy-prod.sh` 现在生成并写入 `GRAFANA_ADMIN_PASSWORD`，而不是无效的 `GRAFANA_PASSWORD`。
- monitoring 堆栈通过 `monitoring/docker-compose.monitoring.yml` 的
  `GF_SECURITY_ADMIN_PASSWORD=${GRAFANA_ADMIN_PASSWORD:-admin123}` 读取。

> 如果你之前依赖 `GRAFANA_PASSWORD`，请改为设置 `GRAFANA_ADMIN_PASSWORD`，否则 Grafana 仍为默认密码。

### 2.3 `SERVER_PORT` 仍有效（保留）
`SERVER_PORT` 通过 `itsm-backend/config.yaml.example` 的 `server.port: ${SERVER_PORT:8080}` 被后端消费，**保留**，请勿删除。`config.yaml` 由后端 `config.LoadConfig()` 加载并做环境变量替换。

### 2.4 新增必填：`AI_SERVICE_TOKEN` / `ITSM_BACKEND_TOKEN`；可选 dev 降级：`AI_SERVICE_AUTH_MODE`（2026-11-17，Phase A）

- **`AI_SERVICE_TOKEN`（必填，生产）**：backend 与 itsm-ai-service 共享的服务间令牌（`X-Service-Token` 头），两侧同值。`docker-compose.prod.yml` 中为 `:?` 必填——缺失时 compose 拒绝启动。sidecar 侧未配置令牌时已从「无鉴权放行」收紧为「非公开端点全部 401（fail-closed）」，后端 triage 调用会全部失败并走降级路径。
- **`ITSM_BACKEND_TOKEN`（必填，生产；Phase B 起格式收紧为 service JWT）**：sidecar 回连后端（`/api/v1/ai/*`）的 Bearer 凭证。**必须是 JWT，不是随机串**——后端 `AuthMiddleware` 以 JWT 解析，随机串会 401 → sidecar 静默降级到规则分诊（日志只记错误类型名，不易察觉）。用后端签发工具生成（`JWT_SECRET` 必须与后端同一把密钥）：

  ```bash
  ITSM_BACKEND_TOKEN=$(JWT_SECRET="$JWT_SECRET" \
    go run ./itsm-backend/cmd/service-token-gen -tenant-id 1 -ttl 8760h)
  ```

  签出的 token 带 `principal=service` + 只读载体角色 `audit_admin` + 固定 `tenantId`，后端据此注入零信任主体并落审计。`-tenant-id` 填 sidecar 被允许访问的固定租户，**禁止按请求自报租户**；`-ttl` 默认 1 年（8760h）。轮换：重新签发并把新值注入 `ITSM_BACKEND_TOKEN`，旧 token 到期即失效。**从 Phase A 的随机串升级**：必须重新签发，否则回连 401。
- **`AI_SERVICE_AUTH_MODE`（可选，仅本地开发）**：设为 `disabled` 时 sidecar 显式降级为无鉴权（等价旧行为）。生产禁止使用；该降级态会在启动日志打 ERROR，并在 `/health` 的 `auth.serviceToken` 持续暴露为 `disabled`。其余任何取值（含未设置）均为鉴权开启。

`AI_SERVICE_TOKEN` 生成建议：`openssl rand -hex 32`（它是共享密钥，不是 JWT，与 `ITSM_BACKEND_TOKEN` 不同）。两者都从 `.env.prod` 注入，不进镜像、不进 git。

- **`ITSM_AUTHZ_BOOTSTRAP_VALIDATION`（可选，默认 `strict`）**：启动期权限目录校验模式。`strict`（默认，用户拍板「全部立即 strict」）在任一已初始化租户的目录缺码或三元组损坏时拒绝启动；`report` 只记 warning 继续启动，用于升级过渡或故障排查。未设置、空串、未知值一律按 `strict`（fail-closed）。空库自动跳过校验。⚠️ 这是**启动可用性取舍**：多租户共享进程下，一个目录损坏的租户会阻止整个实例启动；若不能接受该取舍，显式设为 `report` 并按日志修复目录。详见 §1.108③。

主体信封的双读兼容在代码层实现（写入即信封、读取兼容无信封），**本版本没有引入相关部署开关**；滚动升级时请先升级所有 backend/worker，再让新写入生效（见 §1.108⑤）。

---

## 3. 数据库迁移

后端通过 Ent 自动迁移（`client.Schema.Create()`）应用 schema 变更，**无需手写 SQL**。

- 生产常驻后端建议 `ITSM_AUTO_MIGRATE=false`，由一次性 `itsm-init` 任务执行迁移。
- 手动触发迁移：
  ```bash
  # 安全：仅创建/更新表结构，绝不 DROP DATABASE
  make db-reset        # 交互确认后执行迁移；CI 可用 DB_RESET_CONFIRM=reset 跳过确认
  ```
  > 旧 `make db-migrate` 已被替换为安全的 `make db-reset`。不要再使用名称含 `db-migrate` 的旧脚本——历史上曾有同名脚本执行 `DROP DATABASE`。

- 升级前务必 `pg_dump` 备份；迁移不可逆时可用备份恢复。

---

## 4. Docker Compose 部署

### 4.1 生产部署
```bash
cp .env.prod.example .env.prod
# 编辑 .env.prod：DB_PASSWORD / JWT_SECRET / ADMIN_PASSWORD / CORS_ALLOWED_ORIGINS / GRAFANA_ADMIN_PASSWORD
./scripts/deploy-prod.sh init     # 生成强密钥并写入 .env.prod（chmod 600）
./scripts/deploy-prod.sh deploy   # 拉起全部服务（含 nginx 与 itsm-worker）
```

`deploy-prod.sh deploy` 现已包含：
- 启动 `nginx` 与 `itsm-worker`（历史版本漏起，导致静态资源 502 / 异步任务不执行）。
- `nginx` 健康检查（`:80`）+ `itsm-worker` 存活检查。
- 登录冒烟测试读取 `.env.prod` 的 `ADMIN_PASSWORD`（不再硬编码 `admin123`）。

### 4.2 MinIO 为可选（storage profile）
后端与前端当前**不使用** MinIO/S3。MinIO 仅在 `docker-compose.prod.yml` 的 `storage` profile 下启动：
```bash
docker compose --env-file .env.prod -f docker-compose.prod.yml --profile storage up -d minio
```
常规部署不需要 MinIO，`MINIO_*` 均可留空。

### 4.3 开发部署
```bash
cp .env.dev.example .env
docker compose -f docker-compose.dev.yml up -d
```
`docker-compose.dev.yml` 的核心服务已移出 `dev` profile，默认即可启动；`--profile dev` 仍向后兼容。

---

## 5. 镜像标签与版本固定

- 生产环境**固定具体标签**（如 `:1.6.9`），不要使用 `:latest`，便于回滚。
- 镜像：`ghcr.io/heidsoft/itsm-backend`、`ghcr.io/heidsoft/itsm-frontend`、`ghcr.io/heidsoft/itsm-init`。
- 升级时前后端标签保持一致，避免 DTO 契约错配（见 1.1）。

---

## 6. 升级后验证

```bash
# 1. 服务健康
curl -f http://localhost:80/healthz        # 经 nginx 探活
curl -f http://localhost:8090/health        # 后端探活（如暴露）

# 2. 登录冒烟（deploy 脚本已内置；手动复验）
curl -c cookies.txt -X POST http://localhost/api/v1/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"<你的ADMIN_PASSWORD>"}'

# 3. 网关/前端资源
curl -fI http://localhost/                    # 返回 200，且引用 /_next/ 资源

# 4. Grafana 密码生效
# 用 .env.prod 中的 GRAFANA_ADMIN_PASSWORD 登录 http://localhost:3000
```

---

## 7. 回滚

1. 停止新版本：`docker compose --env-file .env.prod -f docker-compose.prod.yml down`。
2. 如需回滚 schema 变更：从升级前 `pg_dump` 备份恢复数据库（Ent 自动迁移**不提供** down migration，务必依赖备份）。
3. 拉起旧标签镜像：`docker compose ... up -d` 配合旧 `:1.6.x` 镜像。

---

## 8. 常见问题

**Q: 升级后 Grafana 仍用 `admin123` 能登录？**
A: 你设置的是旧的 `GRAFANA_PASSWORD`。改为设置 `GRAFANA_ADMIN_PASSWORD`（或重新跑 `deploy-prod.sh init`）。

**Q: 前端报 DTO 字段不存在？**
A: 集成方/前端缓存了 snake_case 字段（见 1.1）。清缓存并升级前端到同版本；临时兼容层 `toCamelCase` 仅保留一个版本。

**Q: `make db-migrate` 报错？**
A: 该目标已重命名为安全的 `make db-reset`（见 3）。

**Q: MinIO 启动失败？**
A: 常规部署不需要 MinIO。仅在使用对象存储时加 `--profile storage`（见 4.2）。

### 系统状态接口响应

`GET /api/v1/system/config` 返回标准响应信封。调用方从 `data.status`、`data.version` 和 `data.timestamp` 读取原响应字段。
