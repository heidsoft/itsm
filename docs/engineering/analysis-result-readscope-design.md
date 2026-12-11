# AI 分析历史读面越权收口设计（V4.0 r40）

## 1. 问题证据

两个端点的路由闸与仓储查询：

| 端点 | 路由闸 | 仓储查询（修复前） |
|:---|:---|:---|
| `GET /api/v1/ai/analysis-results` | `ai:read` | `Where(TenantID(tenantID))` |
| `GET /api/v1/ai/analysis-results/:id` | `ai:read` | `Where(ID(id), TenantID(tenantID))` |

`ai:read` 由 `end_user` 默认持有（迁移 `20260501_enable_rbac_from_db.sql`）。
`AIAnalysisResult` schema 自带 `user_id`（分析发起人）字段，但两条读面都不用它。

后果：同租户普通用户一次列表即可读走全租户的 `request_prompt`（用户原始提问正文，
可能含工单内容、内网地址、凭据片段）与 `result_json`（完整分析结论）；详情端点按 id
精确寻址，知道或枚举 id 即可点开他人分析。

红前置实测（修复前 4 条精确红）：普通用户列表返回 2 条（含他人 canary 正文）、
详情读他人返回 200、`entClient=nil` 未收窄、缺 `user_id` 未拒。

## 2. 根因

与 r18（工具调用列表）/r27（审计日志）/r36（工具调用详情+轮次）/r38（全局搜索四域）/
r39（全局搜索知识域）同构：**同一域多条读面，修一条漏一条**。分析历史是 AI 域里
最后一条未分段的主读面。测试夹具全用管理员，行级越权测试长期真空，故漏检。

核心误判：把「能发起分析」（`ai:read`）等同于「能看所有人的分析」。「能看见」与
「能发起」是两个层次的权限，动作安全不等于读面安全——数据已被看走。

## 3. 修复

### 3.1 单一真源判定

抽 `handler.analysisReadScope(c, tenantID) (AnalysisReadScope, bool)`，列表与详情共用：

- 持 `ai:approve` → `FullAccess=true`（审批/审计链不破，原行为不变）；
- 不持 → `FullAccess=false, OwnerUserID=userID`（仅本人发起）；
- `entClient=nil`（RBAC 真源不可读）→ fail-closed 收窄到本人；
- 缺 `user_id` → `ok=false`，handler 直接 401，不继续查询。

判定走 `middleware.AuthorizeResource` + `GetContextRoles`（多角色，与审批端点同一入口），
附加角色授予的 `ai:approve` 同样生效，不退化成只看自己。

### 3.2 SQL 层收窄

`AnalysisReadScope{FullAccess, OwnerUserID}` 替代位置参数：`FullAccess` 显式声明收窄意图，
`OwnerUserID` 必须 >0，否则 repository 返回错误，绝不静默退化成「不过滤」（那会把
「上下文缺失」翻成「看全租户」）。

- `ListAIAnalysisResults`：非全量时 `Where(user_id = ownerID)`；
- `GetAIAnalysisResult`：非全量时 `Where(ID, TenantID, user_id = ownerID)`,
  读他人与「不存在」同码 404，不通过错误差异暴露 id 是否存在。

收窄在 SQL 层，不在内存过滤：后者让他人正文已越过 DB 边界进进程，且 top-N 截断失真。

### 3.3 兼容性

零 schema / 迁移 / 权限码 / 路由 / API 契约 / 前端变更。响应字段集合完全不变，
两端点无 swagger 注解 → swagger 三件套零漂移。持 `ai:approve` 的角色行为完全不变。

## 4. 测试证据

7 例走真实 ent + 真实 RBAC 真源（`AuthorizeResource` 读 role_permissions）+ 真实路由装配：

1. 审批人列表见全量 2 条（含他人 canary）；
2. 审批人详情可读他人；
3. 普通用户列表只见本人 1 条，响应体不含他人提问/结论正文；
4. 普通用户详情读他人被拒（非 200）且正文不泄漏；
5. 普通用户详情可读自己；
6. `entClient=nil` 列表收窄到本人；
7. 缺 `user_id` → 401 且零数据。

反向验证：中和 `analysisReadScope` 为强制 `FullAccess` 后，核心越权断言
（3/4/6）精确红，`cmp` 逐字恢复后全绿。

## 5. 边界与判据

- 「同一域多个读面一起扫」再次验证：分析历史与工具调用、审计日志、全局搜索同属 AI/读面
  家族，逐一收窄不能只覆盖被点名的那个端点。
- 判定必须单一真源：列表/详情各写一份判定必然漂移，漂移后果正是「列表看不到、详情能点开」。
- 收窄在 SQL 层先于 Limit；内存过滤不可接受。
- fail-closed 方向：真源不可读、上下文缺失都走「看得更少」，不退化成全量。
- 无前端改动、未部署时，真实路由 + 真源 RBAC 的 HTTP 端到端测试（响应正文 canary 断言）
  是比截图更强的读面证据。
