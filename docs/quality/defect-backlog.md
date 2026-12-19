



## QA-0352 — 工单视图 creator 富化回显他租身份（P1，读面跨租身份泄漏）

- **影响范围**：`itsm-backend/handlers/ticket_view/service.go` 的 `ListTicketViews` / `GetTicketView` / `CreateTicketView` / `UpdateTicketView`。前两者用 `WithCreator()` 无参 eager-load，四者用裸 `s.client.User.Get(ctx, id)` 按 User 主键反查展示用 creator，`dto.UserResponse` 明确含 `Username`/`Email`/`Name`/`Role`。`ticket_view.created_by` 是指向 User 主键的裸 FK（`edge.To("creator")...Field("created_by")`，无租户约束），只保证用户存在、不保证与视图同租。
- **复现步骤**：① 建租户 A/B，A 下建用户 owner（A）、reader（A）、stranger（B）；② 以裸 FK 落一条「tenant_id=A、created_by=stranger(B)、is_shared=true」的视图（模拟历史跨租写入 / 主键复用 / 身份上下文错配）；③ 以 reader(A) 读 `GET /api/v1/tickets/views` 与 `GET /api/v1/tickets/views/:id`；④ 修复前两处响应均含租户 B 的 `Stranger B` / `view-b@example.com` / `view-b-stranger`（判别用例实测逐字复现）。
- **根因**：与 QA-0350（评论/附件作者富化）/ QA-0346（评分姓名富化）/ QA-0351（知识作者富化）同族的**读面富化越权**——主查询带 `ticketview.TenantID` 谓词正确，但展示用的 creator 富化另走主键反查、漏带租户谓词；两个权威源不一致，主查询安全掩盖了富化泄漏。共享视图对同租他人可见，正好把脏 creator 引用的身份暴露给同租读者。
- **涉及代码**：仅 `handlers/ticket_view/service.go`（两处 `WithCreator` 加租户谓词、四处裸 `Get` 收敛到 `scopedCreator`）+ 既有 `cross_tenant_http_test.go` 追加用例。零 schema / 迁移 / 路由 / 权限码 / API 契约（响应字段集合与 `createdBy` 裸 ID 口径不变）/ 前端。
- **修复**：新增 `scopedCreator(ctx, creatorID, tenantID)` 单一判据——`User.Query().Where(ID, TenantID).Only`，查不到（跨租/已删除）返回 nil 并告警，由 DTO 的 `omitempty` 省略 creator；eager-load 两处同步 `WithCreator(func(q){ q.Where(user.TenantID(tenantID)) })`。避免「一律清空」式假修（同租 creator 正控制保留）。
- **验收证据**：红前置两子用例精确红（响应逐字泄漏 `Stranger B` / `view-b@example.com` / `view-b-stranger`）、同租正控制绿；修复后整包 `go test -count=1` EXIT=0；两路反向验证——① 摘除两处 `WithCreator` 租户谓词、② 中和 `scopedCreator` 回裸 `Get`——各自精确红且判别力独立，`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL，裸 `Get`/无参 `WithCreator` 哨兵 0。详见 `docs/audit/product-audit.md` §25。
