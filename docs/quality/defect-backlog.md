


> r127 更新：基于 `origin/main@8f6f90c11`，新增 QA-0368（发布单创建人/负责人姓名富化跨租身份泄漏）。

## QA-0368 — 发布详情创建人/负责人姓名富化跨租身份泄漏（P1，读面富化越权 / P0-04 租户隔离）

- **影响范围**：`itsm-backend/internal/services/release_service.go` 的 `GetReleaseByID`（两处）与 `CreateRelease`（创建人一处）。`createdByName`/`ownerName` 走裸 `s.client.User.Get(ctx, id)` 按主键反查，而 `release.created_by`/`owner_id` 是指向 User 主键的裸整数字段（schema 无租户约束）。历史跨租写入、主键复用或身份上下文错配可留下「发布单属 A 租、引用用户属 B 租」的脏数据，同租读者读取发布详情即看到他租用户姓名（API 200，写入路径 `validateReferences` 的租户校验不覆盖历史脏数据与 `created_by` 创建人）。与 QA-0346/0350/0351/0352 同族读面富化越权。
- **复现步骤**：① 建租户 A/B，B 下建用户 stranger（姓名 `LEAK-Stranger-B`）；② 以裸 FK 落一条 `tenant_id=A`、`created_by=stranger.ID`、`owner_id=stranger.ID` 的发布单（模拟历史跨租脏引用）；③ 以 A 租户读 `GET /api/v1/releases/:id`（经 `handlers/release/handler.go:138` → `GetReleaseByID`）；④ 修复前响应 `createdByName="LEAK-Stranger-B"`（判别用例实测逐字命中），同租正控制显示正常姓名。
- **根因**：主查询带 `release.TenantIDEQ` 谓词正确，但展示用姓名富化另走仅主键的 `User.Get`，两个权威源不一致；主查询安全掩盖了富化泄漏。
- **涉及代码**：仅 `itsm-backend/internal/services/release_service.go`（新增 `scopedReleaseUser` 并收敛三处富化）+ 既有 `release_reference_tenant_test.go` 追加用例。零 schema / 迁移 / 路由 / 权限码 / API 契约（响应字段集合与裸 ID 口径不变）/ 前端变更。
- **修复**：`scopedReleaseUser(ctx, userID, tenantID)` 单一判据——`User.Query().Where(ID, TenantID).Only`，查不到（跨租/已删除）返回 nil 并告警，由 DTO 留空；三处富化统一收敛，避免「一律清空」式假修（同租正控制保留）。
- **回归用例**：并入既有 `release_reference_tenant_test.go` 的 `TestGetReleaseByID_NoCrossTenantNameLeak`——他租 `createdBy`/`ownerName` 双断言留空 + 同租用户姓名正常富化正控制。并入既有文件以不触发 C.6.4 产物面棘轮（388 不变）。
- **验收证据**：修复前精确红（`Should be empty, but was LEAK-Stranger-B`）；反向注入移除 `scopedReleaseUser` 的 `TenantIDEQ` 谓词（`MATCH_COUNT=1`，可编译）再精确红；`cp` + `cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0。详见 `test-coverage-matrix.md` r127 节与 `output/v53-r127-commercial-quality-report.md`。
