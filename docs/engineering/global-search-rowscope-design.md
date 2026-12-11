# 全局搜索行级读权限收口（V4.0 第 38 轮）

## 1. 问题与定级

定级：P1（租户内越权读 / 读面安全）。不涉及权限绕过、状态机或数据结构变更。

`GET /api/v1/global-search?q=` 是跨域聚合读面（工单 / 事件 / 问题 / 变更 / 知识），
返回结果的**标题、描述正文、单号、状态**。路由挂 `dashboard:read`——基线迁移
`20260501_enable_rbac_from_db.sql` 把该权限授予 `END_USER (id=107)` 等普通角色，
即普通终端用户可合法进入该端点。

但 `handlers/global_search/service.go` 的 `Search(ctx, tenantID, keyword, roles)`：

- `allowedDomains` 按 roles 判定"能否搜索某个域"（**能力**判定，复用
  `middleware.AuthorizeResource`，语义正确）；
- 四个业务域的查询只加 `tenant_id` 谓词，**没有任何行级归属过滤**。

后果：同租户的普通用户只要持有任一域 `:read`（end_user 基线持有 ticket:read、
incident:read、problem:read、change:read），即可一次搜索捞走全租户工单 / 事件 /
问题 / 变更的标题、描述正文与单号。工单**列表**读面早已用 `datascope`
（本人创建 / 分配给本人 / 管理角色全量）收窄，但全局搜索是同一域的另一个读面，
只判能力不判范围——与 r18/r27/r36 反复出现的"列表安全而另一个读面越权"同构。

## 2. 根因

"能搜哪个域"（能力，role→permission）与"能搜到该域里哪些行"（意图，行级 scope）
是两件事。`AuthorizeResource(resource, "read")` 只回答前者。各域列表读面由
`handlers/<domain>/repository_impl.go` 的 `DataScopeOwnedOrAssigned` 分支追加
owner/assignee 谓词；全局搜索是后加的聚合面，接入时只复用了能力判定，
漏接了行级判定。缺的不是权限码，而是**行级 scope 的复用**。

## 3. 修复设计

### 3.1 判定单一源

`Search` 增加 `userID int` 参数；新增 `isFullScope(roles []string) bool`，
任一角色命中 `datascope.IsDataScopeAllRole`（词表来自 `domain/role.IsAdminLike`）
即为全量，否则收窄。与 incident/problem/change 列表读面的
`datascope.IsDataScopeAllRole(currentRole)` 完全同源。

### 3.2 收窄在 SQL 层

不查全量再内存过滤（他人数据已越过 DB 边界进进程，且 top-N 截断会让条数失真）。
对每个域在原有 `tenant_id` 谓词之上追加归属谓词，与各域列表读面**同一口径**：

| 域 | 普通角色可见（OwnedOrAssigned） | 口径来源 |
|---|---|---|
| ticket | `RequesterID(uid)` OR `AssigneeID(uid)` | `datascope.ApplyTicketFilter` |
| incident | `ReporterIDEQ(uid)` OR `AssigneeIDEQ(uid)` | `incident/repository_impl.go` |
| problem | `CreatedByEQ(uid)` OR `AssigneeIDEQ(uid)` | `problem/repository_impl.go` |
| change | `CreatedByEQ(uid)` OR `AssigneeIDEQ(uid)` | `change/repository_impl.go` |

管理角色（含 super_admin）与旧行为一致，看全租户。

### 3.3 fail-closed

`userID <= 0` 且非全量角色时，四域一律追加 `IDEQ(-1)`（空集），
与 `ApplyTicketFilter` / 各域 List 的 fail-closed 分支一致：身份读不出来就不放宽。

### 3.4 知识域说明

知识文章走 `knowledge:read` 能力门 + 已发布的 `IsPublished(true)` 谓词，
本身不含个人归属语义（作者名不是访问边界），本次不改。

## 4. 兼容性

- **API 契约**：`Search` 是内部 service 方法，不出现在 swagger（路由注解返回
  `common.Response`），改签名不影响外部契约；响应结构、字段集合、排序、top-N
  语义完全不变。handler 从 `middleware` 注入的 `user_id` 取身份传入。
- **数据/迁移**：零 schema、零迁移、零权限码、零路由变更。
- **行为变化**：普通角色从"搜到全租户"收窄为"只搜到本人创建 / 受理"；
  这是与安全基线对齐的预期收窄，管理角色不受影响。

## 5. 验收

- 3 例 TDD 红前置（工单越权 / 四域全覆盖越权 / fail-closed）。
- 反向验证：中和 SQL 层归属谓词后越权用例精确红，`cmp` 逐字恢复。
- 反保护：super_admin / 管理角色仍可见全租户，本人单据仍可搜到。
- 全量 `go test`、build、vet、gofumpt、docs-gate、gate-at-head。
