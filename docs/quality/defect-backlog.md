

> r126 更新：本轮基于 `origin/main@8f6f90c11`，新增并修复 QA-0367（PIR 审查人未落库 + 二次写入失败半提交/空指针）。

## QA-0367 — 变更实施后审查未记录审查人，二次写入失败半提交（P1，审计证据链断裂 / API 假成功）

- **严重程度**：P1（需求 8「审批与审计一致性」、Gate 2 领域逻辑；变更 PIR 是实施后结论的签字凭据，缺审查人等于结论不可追溯）。
- **影响范围**：`POST /api/v1/changes/:id/pir`（`change:write`，`router/change_routes.go:54`）→ `handlers/change/service.go::CreatePIR` → `handlers/change/pir_service.go::CreatePIR`。所有经 HTTP 创建的 PIR。
- **复现步骤**：① 以 `change:write` 用户对已完成变更提交 PIR，请求带审查人身份与可选字段（successSummary 等）；② 修复前响应 `reviewerId=0`，库中 `change_pir.reviewer_id=0`，尽管 handler 已把登录用户 ID 传入 service 且日志打印了它；③ 注入可选字段 UPDATE 失败：首次 CREATE 已提交必填行，错误被 `Warnw` 吞掉，随后在 `pir.ID` 处空指针 panic（gin.Recovery → 500），库内留下无可选字段的半提交行。
- **根因**：`CreatePIR` 的 CREATE 链没有 `SetReviewerID(reviewerID)`；可选字段在第二次独立 `pir.Update().Save()` 中写入，失败只告警不返回，且失败时 `Save` 返回 nil 实体仍被解引用。
- **涉及代码**：仅 `itsm-backend/handlers/change/pir_service.go`（审查人写入 + 单次 CREATE）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；未新增文件，C.6.4 计数不变。
- **修复**：把 `SetReviewerID(reviewerID)` 与全部可选字段（`success_summary`/`issues_encountered`/`lessons_learned`/`improvement_recommendations`/`actual_start_time`/`actual_end_time`/`rollback_reason`）合并进唯一 CREATE；删除第二次 UPDATE 及其吞错分支，任一写入失败即返回领域错误、不返回半提交结果。
- **回归用例**：并入既有 `handlers/change/pir_service_test.go` 两例——`TestCreatePIR_PersistsReviewerIdentity`（响应与数据库双重断言审查人）与 `TestCreatePIR_OptionalFieldsSurviveFailedSecondWrite`（ent hook 注入 UPDATE 失败，断言不 panic、不误报成功、全部可选字段落库）。
- **验收证据**：修复前精确红（`expected 7, actual 0` 两处；第二例 nil-pointer panic）；反向注入移除 `SetReviewerID`（`MATCH_COUNT=1`）与恢复二次写入吞错（各 `MATCH_COUNT=1`）分别再红，`cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL`；修复后 4/4 PIR 用例绿。详见 `test-coverage-matrix.md` r126 节与 `release-gates.md` r126 记录。

## QA-0360 — DB 断开时登录返回「用户名或密码错误」（P2，V5.2 r121 已修）

- **复核基准**：`origin/main@8f6f90c11`（2026-12-19）。本条为 r121 对本缺陷的复核与修复记录；r117 文档分支（PR #326）已有 QA-0360 登记，合并时保留双方。
- **影响范围**：`POST /api/v1/auth/login`。`handlers/common/service.go` 的 `Login` 把三类 DB 查询错误（tenantCode 解析 `First`、用户名全库 `All`、指定租户 `Only`）**一律**折叠成 `invalid credentials` → handler 返回 401「用户名或密码错误」。
- **复现步骤**：① 建好租户+用户；② `client.Close()` 关闭底层 DB（模拟连接断开，查询返回驱动错误 `sql: database is closed`，非 `ent.NotFoundError`）；③ 调登录 → 当前返回 401「用户名或密码错误」，而非 503。
- **根因**：把「基础设施故障」与「凭证缺失」合并成同一错误分支。真实数据库宕机被伪装成撞库/输错密码，运维无法从响应区分，掩盖根因；前端也不会进入「服务不可用」处理路径。
- **涉及代码**：`itsm-backend/handlers/common/service.go`（哨兵 `ErrAuthInfrastructure` + 三处 `ent.IsNotFound` 区分）、`itsm-backend/handlers/common/handler.go`（503 分支 + 安全文案）、`itsm-backend/handlers/common/login_infra_error_test.go`（新增）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：保留 {NotFound/密码错/账户锁定}→401 防枚举不变；{连接断开/驱动错误}→包装 `ErrAuthInfrastructure` → handler 返回 503（业务码 5003）+ 安全文案「认证服务暂时不可用，请稍后重试」，原始错误只进服务端日志（不触发 error-leak 棘轮）。
- **验收证据**：红前置两路径精确红（401 而非 503）、负控制（用户不存在仍 401）PASS；绿后置 6 例全 PASS；两路反向验证（handler 503 分支 / service tenantCode 区分）各自精确红，判别力独立，`cp`+`cmp` 逐字恢复；`go test ./handlers/common/ ./tests/contract/ ./internal/layering/` 全绿；vet / gofumpt v0.7.0 / diff --check 净。详见 `docs/audit/product-audit.md` §34。
