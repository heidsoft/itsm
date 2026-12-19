

> r104 更新：本轮基于 `origin/main@82299467c`，修复 QA-0346（评分统计读面跨租户姓名泄漏）。

## QA-0346 — 评分统计姓名富化缺少租户边界（P1，读面跨租户身份泄漏）

- **严重程度**：P1（P0-04 租户数据边界 / 需求 3 权限与数据一致；不篡改数值，只外泄身份标签）。
- **影响范围**：`GET /api/v1/tickets/rating-stats`（`ticket:read`）。`handlers/ticket_rating/service.go::GetRatingStats` 对本租已评分工单按 `assignee_id`/`category_id` 聚合后，用 `s.client.User.Get(ctx, assigneeID)` 与 `s.client.TicketCategory.Get(ctx, categoryID)` 取姓名——两个都是仅主键、无租户谓词的全局查询。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「Stranger B」与分类「Stranger Cat B」；③ 在 A 下建已评分工单（`rating>0`、`tenant_id=A`），其 `assignee_id`/`category_id` 指向 B 的两个 ID（历史跨租写入遗留、主键复用或脏数据均可产生，两字段均为无 FK edge 的普通整数）；④ 以 A 租户用户 `GET /rating-stats` → 修复前 `byAssignee[*].assigneeName` 显示 `Stranger B`、`byCategory[*].categoryName` 显示 `Stranger Cat B`，API 200。
- **根因**：工单行查询本身带 `ticket.TenantID(req.TenantID)`，但富化阶段回到「按全局主键 Get」的旧习惯，与主查询的租户作用域脱节；同一类读面身份泄漏已在 QA-0330/0337/0342 被逐个修复，评分统计是尚未覆盖的一处。
- **涉及代码**：仅 `itsm-backend/handlers/ticket_rating/service.go`（两处姓名富化改为租户内 `Query().Where(ID, TenantIDEQ).Only`）+ `rating_http_contract_test.go`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；未改 C.6.4 计数（无 `internal/services` 新增文件）。
- **修复**：处理人与分类姓名都限定在 `req.TenantID` 内查询；查不到（他租 / 已删 / 不可见）留空并 `Warnw`，与既有「引用对象不可见则姓名留空」降级口径一致；非 NotFound 查询错误仅告警不影响报表，不放大任何他租信息。
- **回归用例**：并入既有 `rating_http_contract_test.go` 的 `TestRatingStatsNoCrossTenantNameLeak`——他租处理人/分类引用各一例（断言姓名为空）+ 本租正控制各一例（断言姓名正常解析），避免「一律置空」的假修复。
- **验收证据**：修复前精确红（`Should be empty, but was LEAK-Stranger-Assignee-B`，API 200）；反向注入①两处租户谓词全移除 → 精确红在处理人断言；反向注入②仅移除分类租户谓词 → 精确红在分类断言（两路判别力独立）；`cp` + `cmp` 逐字恢复（`BYTE_IDENTICAL`，SHA256 `06a34d3a...`，哨兵计数 0）后整包 `go test ./handlers/ticket_rating -count=1` EXIT=0（0.630s）、`./router` EXIT=0（12.359s）；`go build -p 1 -ldflags='-s -w' ./...` / vet / pinned gofumpt v0.7.0 / docs-gate --strict 8/8 / gate-at-head 判定行一致 0 FAIL 全 PASS。
