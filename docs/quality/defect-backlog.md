


## QA-0366 — 关单不进入工单活动历史（P2，场景 A 关闭→审计证据链断裂）

- **影响范围**：`GET /api/v1/tickets/{id}/history`（Swagger 自述「状态流转与操作留痕（创建、指派、状态变更、评论等）」）。`itsm-backend/internal/services/ticket_service.go::GetTicketActivity` 合成 created/commented/assigned/first_response/resolved 五类活动，唯独不消费工单已落库的 `ClosedAt`，不生成 `closed` 活动。工单详情 `closedAt` 已正确持久化，但客户按历史 Tab 核对「谁在何时关闭工单」时看不到该动作，属任务书问题 8「工单与审计之间缺少一致性」、场景 A「用户确认 → 关闭 → 验证审计」证据缺口。不影响状态机与权限，故定 P2。
- **复现步骤**：① 建工单并经 `new → open → resolved`；② `CloseTicket` 关闭，确认响应与库内 `closed_at` 非空；③ `GET /api/v1/tickets/:id/history` → 活动数组含 `resolved` 但无 `closed`；④ 关闭前后对比历史，最后一条仍是 `resolved`。修复前判别用例在同一路径上精确命中此差异（HTTP 层未单独起服务，服务层证据见下）。
- **根因**：活动历史由「按时间戳合成」实现，`addActivity` 链条在 `resolved` 处截断；`CloseTicket`/生命周期 `SetClosedAt` 写的是工单行 `closed_at`，与该合成逻辑无关联，形成「数据库权威态有、操作留痕视图无」的分叉。与 r44/r45 的「重开时间戳/权威态漏回写」是同族：同一业务事实在不同视图间不对称。
- **涉及代码**：仅 `itsm-backend/internal/services/ticket_service.go`（`GetTicketActivity` 增加 3 行）。零 schema / 迁移 / 路由 / 权限码 / API 契约（返回字段集合不变，新增一条既有 action 词表值）/ 前端变更。
- **修复**：在 `resolved` 合成之后紧接 `if tkt.ClosedAt != nil { addActivity("closed", "工单已关闭", *tkt.ClosedAt, ...) }`，使关闭时间直接取自已持久化的权威时间戳，与 `resolved` 同构；倒序逻辑不变，未关闭工单不会产生该活动。
- **回归用例**：并入既有 `itsm-backend/internal/services/ticket_service_ext_test.go::TestTicketService_GetTicketActivity_ClosedEntry`（2 子例，真实 ent + SQLite 内存库 + 既有 ticketFixture，C.6.4 产物面仍 388）：① 关闭后历史含 `closed`、details 为「工单已关闭」、`createdAt` 与 `ClosedAt` 同一时刻；② 未关闭工单不含 `closed`（防无条件伪造）。
- **验收证据**：修复前精确红（正例 `Should be true` / 关单后历史无 closed，负例绿）；反向注入把新条件改为 `if false && tkt.ClosedAt != nil`（`MATCH_COUNT=1`，可编译）再精确红、负例仍绿；`cp` + `cmp` 逐字恢复 `BYTE_IDENTICAL`（SHA256 `9b5686c6efdea51d9658d136e3703e3d24b5e73a6cdd6da75b0e7a1dfe776589`），哨兵 0。隔离树 `origin/main@8f6f90c11`，PR 与包级/静态门禁结果见 `test-coverage-matrix.md` r124 节。真实浏览器 E2E / 真实 PG / 场景 A–G 本轮 **NOT_RUN**，不标记通过。
