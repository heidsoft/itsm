# AI 工具调用「详情」与「按运行轮次」读面越权收口（设计稿，V4.0 r36）

> 缺陷性质：P0 安全（租户内越权读）。修复不含 schema / 迁移 / 权限码 / 路由变更，
> API 响应结构与字段集合完全不变，只收窄「谁能读到哪一条」。

## 1. 缺陷

### 1.1 现象

两个 AI 工具调用的读面在同租户内越权：

| 端点 | 路由闸 | 原仓储过滤 | 越权内容 |
|---|---|---|---|
| `GET /api/v1/agent/tools/:id` | `ai:read` | 仅 `tenant_id` | 工具名、风险等级、**服务端解包后的真实参数**、执行结果、审批态、策略版本 |
| `GET /api/v1/agent/runs/:runId/invocations` | `ai:read` | 仅 `tenant_id` + `run_id` | 同上（整轮） |

`ai:read` 是 `end_user` 持有的入口权限（`internal/authz/roles.go`）。因此
**任何普通终端用户**只要拿到一个 invocation id 或 run_id，就能读走全租户
他人的工具调用。

### 1.2 为什么现在才发现：r18 只修了一半

2026-12-08 的 r18（`603ce052c`）把**列表**读面 `GET /agent/tools/invocations`
收口成「无 `ai:approve` 只看本人发起」，并在仓储层加了
`FilterByOwner` / `OwnerUserID` 谓词。

但同一域的另外两条读面——**详情**与**按运行轮次**——没有走这套收窄：

- `GetToolInvocation(ctx, id, tenantID)`：谓词只有 `ID` + `TenantID`；
- `ListToolInvocationsByRun(ctx, tenantID, runID)`：谓词只有 `TenantID` + `RunID`。

这正是本项目反复踩过的一类形态：**「列表安全而详情可越权」**。列表页看不到，
但知道 id 就能直接点开详情；审批页的「展开本轮证据链」会拉出整轮他人调用。
前端审批页（`itsm-frontend/src/app/(main)/ai/approval/page.tsx`）正好会调
`aiGetRunInvocations(runId)`，所以这不是死代码路径。

同类判据在 r27（`5696b5e71`）用于 `/api/v1/ai/audit-logs` 时已再次确认：
**「能看见」与「能审批」是两个层次的权限，动作受门控不等于读面安全。**

### 1.3 影响面

参数是服务端 `invocationid.Decode` 解包后的**裸业务载荷**，可能含：
内网地址（`http://10.0.0.7:8080`）、凭据、他人工单/变更单内容、业务查询条件。
`policyVersion`（策略指纹）与 `approvalState` 同时暴露，等于把「谁在什么策略下
对什么资源做了什么」整条证据链交出去。

## 2. 修复设计

### 2.1 分段口径（与 r18 列表读面同源）

按 `ai:approve` 分段，三条读面共用同一个判定函数：

| 判定结果 | ownerUserID | 可见范围 |
|---|---|---|
| 持 `ai:approve` | 0 | 租户全量（审批链需要读他人参数，不破） |
| 不持 `ai:approve` | > 0 | 仅本人发起 |
| `entClient == nil`（判定不可读） | > 0 | 仅本人发起（fail-closed） |
| 缺 `user_id` | — | 401 |

### 2.2 判定入口必须同源

用 `middleware.AuthorizeResource(ctx, client, GetContextRoles(c), "ai", "approve", tenantID)`
而不是单角色便捷入口：`RBACMiddleware` 会把主角色 + 附加角色物化到 context，
附加角色同样是生效角色。只读主角色会让「附加角色授予的 `ai:approve`」失效——
用户实际能审批（审批端点走同一多角色入口），却在这里被降级成只看自己的，
表现为「队列是空的」而不是报错。

判定入口与审批端点 `POST /agent/tools/:id/approve` **必须同源**。

### 2.3 三条读面共用 `invocationReadScope`

新增 `Handler.invocationReadScope(c, tenantID, userID) int`。列表、详情、轮次
三条读面全部走它。

**为什么必须共用**：三处各写一份判定必然漂移，漂移的后果是
「列表里看不到、详情里能点开」这种前后不一致的越权缺口——比单点越权更难被发现。
本轮修的正是这种漂移，所以修法不能是「再写第三份判定」。

### 2.4 收窄必须在 SQL 层

新增仓储方法（**不**改既有方法签名，避免影响审批路径与既有契约锁）：

- `GetToolInvocationScoped(ctx, id, tenantID, ownerUserID)`
- `ListToolInvocationsByRunScoped(ctx, tenantID, runID, ownerUserID)`

收窄谓词是 `user_id = ownerUserID`，写在 SQL WHERE 里。

若改成「查全量再在内存里比对 user_id」，他人的参数已经越过 DB 边界进了进程——
那时即便最终不返回，也已经不满足「不读走」的要求。轮次读面更不能内存过滤：
它的语义是「这一轮 Agent 做了哪几步」，条数不符会让审计回放推断出的因果链失真。

### 2.5 错误语义：404 与「不存在」同码

详情端点按 id 精确寻址。读他人记录时返回 `NotFoundCode`（与「不存在」同码），
不从错误差异暴露「这个 id 是否存在」。

## 3. 保留的既有行为

- 审批人（持 `ai:approve`）读他人详情与整轮证据链——审批链不断；
- 普通用户读**自己**发起的调用——查自己的是合理需求，不是一刀切 403；
- `GET /agent/tools/invocations`（列表）行为完全不变，只是判定改为共用 helper；
- `GET /agent/control-plane`（聚合面）不受影响：它是运维视角、无参数展开，
  且其队列计数走 `CountToolInvocationsByApprovalState`（按状态聚合，不含参数）。

## 4. 测试证据

`itsm-backend/handlers/ai/ai_invocation_detail_readscope_test.go`（6 例），
用**真实 ent + 真实 RBAC 真源**（`AuthorizeResource` 读 `role_permissions`），
不用内存 mock 判定权限——mock 能返回 true 但生产 RBAC 未必。

| 用例 | 断言 |
|---|---|
| `TestToolInvocationDetailApproverSeesOthers` | 审批人仍能读他人详情（反向保护） |
| `TestToolInvocationDetailPlainUserCannotReadOthers` | 普通用户读他人详情被拒，且参数不泄漏 |
| `TestToolInvocationDetailPlainUserCanReadOwn` | 普通用户读自己发起的不被误挡（反向保护） |
| `TestRunInvocationsPlainUserSeesOnlyOwn` | 轮次读面只返回本人那一条 |
| `TestRunInvocationsApproverSeesWholeRun` | 审批人看到整轮（反向保护） |
| `TestDetailReadScopeFailsClosedWithoutEntClient` | 判定不可读时两条读面都 fail-closed 收窄 |

红前置：改前 3 例精确红（详情 200 返回他人参数、轮次返回 2 条、
fail-closed 场景返回 2 条），3 例反向保护绿。

反向验证（两路，均 `cmp` 逐字恢复）：

1. 中和仓储层两条收窄谓词 → 3 例精确红（详情/轮次/fail-closed）；
2. 中和 handler 层分段判定（`canApprove := false`）→ `TestRunInvocationsApproverSeesWholeRun` 精确红
   （审批人看不到整轮，说明反向保护用例真的在守审批链）。

## 5. 兼容性与风险

| 维度 | 结论 |
|---|---|
| Schema / 迁移 | 无变更 |
| 权限码 | 无新增（复用 `ai:approve`，命中 dead-codes 只减不增基线） |
| 路由 | 无变更 |
| API 契约 | 响应结构与字段集合**完全不变**；仅可见集合收窄（安全修复属行为收窄，非能力回退） |
| Swagger | 这两个端点无 swagger 注解（`docs/docs.go` 无对应路径）→ swagger 三件套零漂移 |
| 前端 | 零改动。审批页调用方本身持 `ai:approve`，行为不变；普通用户访问详情/轮次从「看到他人」变为「404 / 只看自己」，是本轮要修的行为 |
| 既有夹具 | 三处 mock repo 补 `Scoped` 方法（接口契约强制覆盖收窄语义）；两处夹具的 `user_id` 与记录 `UserID` 对齐（此前不自洽，因无收窄而不暴露） |

## 6. 遗留

- `GET /api/v1/ai/analysis-results`（列表/详情）同样只按 `tenant_id` 过滤，
  DTO 含 `requestPrompt` / `resultJson`（原始 prompt 与完整分析结果）。
  本轮未纳入：它属另一个数据域（AI 分析结果而非工具调用），且前端无消费点，
  建议下一轮单独评估。
- `GET /api/v1/agent/control-plane` 的 `recentDenial` 会返回他人被拒调用的
  工具名与拒绝理由。它是运维聚合面（面向管理员），但路由闸同样只有 `ai:read`，
  也应按 `ai:approve` 分段。下一轮评估。
