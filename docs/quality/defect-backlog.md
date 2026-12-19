


## QA-0360 — DB 断开时登录返回「用户名或密码错误」（P2，V5.2 r121 已修）

- **复核基准**：`origin/main@8f6f90c11`（2026-12-19）。本条为 r121 对本缺陷的复核与修复记录；r117 文档分支（PR #326）已有 QA-0360 登记，合并时保留双方。
- **影响范围**：`POST /api/v1/auth/login`。`handlers/common/service.go` 的 `Login` 把三类 DB 查询错误（tenantCode 解析 `First`、用户名全库 `All`、指定租户 `Only`）**一律**折叠成 `invalid credentials` → handler 返回 401「用户名或密码错误」。
- **复现步骤**：① 建好租户+用户；② `client.Close()` 关闭底层 DB（模拟连接断开，查询返回驱动错误 `sql: database is closed`，非 `ent.NotFoundError`）；③ 调登录 → 当前返回 401「用户名或密码错误」，而非 503。
- **根因**：把「基础设施故障」与「凭证缺失」合并成同一错误分支。真实数据库宕机被伪装成撞库/输错密码，运维无法从响应区分，掩盖根因；前端也不会进入「服务不可用」处理路径。
- **涉及代码**：`itsm-backend/handlers/common/service.go`（哨兵 `ErrAuthInfrastructure` + 三处 `ent.IsNotFound` 区分）、`itsm-backend/handlers/common/handler.go`（503 分支 + 安全文案）、`itsm-backend/handlers/common/login_infra_error_test.go`（新增）。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- **修复**：保留 {NotFound/密码错/账户锁定}→401 防枚举不变；{连接断开/驱动错误}→包装 `ErrAuthInfrastructure` → handler 返回 503（业务码 5003）+ 安全文案「认证服务暂时不可用，请稍后重试」，原始错误只进服务端日志（不触发 error-leak 棘轮）。
- **验收证据**：红前置两路径精确红（401 而非 503）、负控制（用户不存在仍 401）PASS；绿后置 6 例全 PASS；两路反向验证（handler 503 分支 / service tenantCode 区分）各自精确红，判别力独立，`cp`+`cmp` 逐字恢复；`go test ./handlers/common/ ./tests/contract/ ./internal/layering/` 全绿；vet / gofumpt v0.7.0 / diff --check 净。详见 `docs/audit/product-audit.md` §23。
