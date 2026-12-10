# 全局搜索知识域分类可见性收口设计（V4.0 r39）

## 1. 问题与证据

`GET /api/v1/global-search` 是跨域聚合读面（工单/事件/问题/变更/知识），结果带标题与描述正文。

r38 已把工单/事件/问题/变更四域收窄到行级归属，但**知识域只按 `tenant_id + deleted_at IS NULL + is_published=true + 关键词` 过滤**，没有接入知识分类可见性守卫。

知识库自身的列表/详情/搜索/统计全部经 `knowledgeaccess.Guard` 做分类级收窄：管理员可把某分类（如「财务制度」）纳管，只有持 `knowledge_category:read:<分类>` 的角色或作者本人可读。纳管后该分类文章在知识库列表里消失、详情返回 404。

**缺陷**：同一篇文章在知识库里看不到，却能经全局搜索一次搜出标题 + `Content` 全文（`SearchResult.Description` 直接取 `item.Content`）。这与 r18（AI 工具调用列表）、r27（AI 审计日志）、r36（AI 工具详情/轮次）、r38（全局搜索四域）是同一类「同一域的多个读面只修了一个」——**列表安全 ≠ 聚合读面安全**。

红前置实证（未改代码时）：普通读者搜 `薪酬带宽探针`，他人写的「财务制度」已发布文章被搜到（标题 + 正文），匿名（无 Viewer）同样搜到。

## 2. 根因

1. 分类可见性判定没有单一谓词源：知识库列表的 SQL 谓词是 `handlers/knowledge/repository_impl.go` 的私有 `applyVisibility`，全局搜索无法复用，若各自拼装必然漂移。
2. 全局搜索 Service 没有 Guard 依赖，handler 也没有把访问者身份注入 context（`Guard.DeniedCategories` 从 ctx 的 `Viewer` 取角色）。
3. 收窄点错位的风险：若在内存里查全量再过滤，被隐藏文章的正文已经越过 DB 边界进进程，且 `Limit(perTypeLimit)` 会把隐藏文章算进 top-N 配额，导致结果条数失真。

## 3. 修复

### 3.1 单一谓词源

在 `internal/knowledgeaccess` 新增导出函数：

```go
func ApplyArticleVisibility(q *ent.KnowledgeArticleQuery, denied []string, viewerUserID int) *ent.KnowledgeArticleQuery
```

- `denied` 为空 → 不过滤（向后兼容：未纳管分类全租户可读）。
- `DenyAllSentinel` → 只放行无分类文章（权限状态不可得时 fail-closed，不把任何有分类文章当公开）。
- `viewerUserID > 0` → `CategoryNotIn(denied...) OR AuthorID == viewerUserID`（作者豁免：可读自己写的受限分类）。
- 否则 → `CategoryNotIn(denied...)`。

知识库 `applyVisibility` 改为委托该函数（零行为变化，知识库全包回归通过）——从此两个读面共用同一份谓词，杜绝「列表看不到但搜索能搜到」漂移。

### 3.2 全局搜索接入 Guard

- `Service` 增加 `guard *knowledgeaccess.Guard`。`NewService(client)` 默认装配 `knowledgeaccess.NewGuard(client, nil)`（fail-closed 安全默认，不依赖调用方记得注入）；新增 `NewServiceWithGuard(client, g)` 供 bootstrap 注入共享实例。
- 知识域查询：`denied, err := guard.DeniedCategories(ctx, tenantID)`（读 ctx 的 Viewer）；`err != nil` 直接返回（读面失败关闭，与知识库 `visibilityFor` 一致）；再 `query = knowledgeaccess.ApplyArticleVisibility(query, denied, userID)`。**收窄在 SQL 层、先于 `Limit`**。
- handler 注入 `Viewer{UserID: ctx.GetInt("user_id"), Role: ctx.GetString("role")}` 到请求 context，与知识库读面同口径（主角色决定能否读受限分类，user_id 用于作者豁免）。

### 3.3 缓存联动

bootstrap 用共享 `knowledgeGuard` 实例装配全局搜索（`NewServiceWithGuard`），使管理员新增/解除纳管分类后的 `Invalidate(tenantID)` 立即对搜索生效，避免各读面各自 TTL 缓存出现「改了配置但搜索仍放行」窗口。

## 4. 兼容性

- 零 schema / 迁移 / 权限码 / 路由 / API 契约 / 前端改动。
- 响应结构与字段集合不变。
- `NewService(client)` 签名不变（既有调用与测试无需改）；新增构造函数是增量。
- 未注入 Viewer 的调用按匿名处理（受限分类一律拒绝），与知识库读面一致。

## 5. 验证

- TDD 红前置：3 例（他人受限分类被搜出、匿名可读受限分类、HTTP 正文外泄）。
- 反保护：公开/无分类/作者本人文章仍可见；持分类权限角色可见；草稿仍不可见。
- 反向验证：中和 `ApplyArticleVisibility` 调用后 3 个越权断言精确红、反保护保持绿，`cmp` 逐字恢复。
- 门禁：全量 `go test`、CI 版 gofumpt v0.7.0 全仓、vet、layering、docs-gate、gate-at-head、authz/swagger 零漂移。
