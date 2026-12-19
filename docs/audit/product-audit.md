


---

## 23. QA-0360 基础设施故障伪装成凭证错误（V5.2 r121 · 自动化触发，基准 `origin/main@8f6f90c11`，2026-12-19）

### 23.1 阶段零：真实基线核验（先查事实，不读工作树主树）
- `origin/main = 8f6f90c11`（**未推进**），本地主树停在 `4bc700348`（他人 r116 的 1 个未推送提交）+ 18 项他人 WIP，全程只读未碰；隔离树 `.worktrees/r121-auth-infra` 基于 `origin/main`。
- **开放 PR 10 个**（#320/#322/#324/#325/#326/#327/#328/#329/#330/#331），全部 `MERGEABLE/BLOCKED`，**瓶颈仍是仓库禁自批**；main 双红（`backend-ci/Lint` + `api-contract-check/Swagger Docs Freshness`，head 均 `8f6f90c11`）的修复在 **PR #324**，该 PR head `5b23abb74` 实测 **31 项 check success**（含 Lint / Build / Test / Swagger Docs Freshness / GA Gate），仅因 review=0 阻塞。
- **本轮不重复修 #324、不擅自合并**（无人工授权）。业务功能 P0 已全部清空（历史 QA-0303/0326/0342-entgen/0347 均已修或修复在途）。

### 23.2 切片选择：为什么是 QA-0360（诚实定级）
- QA-0360 在台账登记为 **P2**，本轮如实按 P2 处理，**不冒充 P0**。选它的唯一理由：它是当前**代码仍在最新 main、且无任何 worktree/PR 认领**的真实缺陷（全分支 grep 确认只出现在审计/验收文档，无 `fix/*` 分支）。其余候选均已认领：QA-0352/0350/0351→#327/#328/#329、QA-0345/0346→#320/#322、QA-0358→`fix/v5-r120-unique-constraint-409`、QA-0359→`fix/v5-r118-qa0359`、QA-0362→`fix/v5-r118-domain-consistency`、QA-0363/0354→#331、QA-0357→r117 隔离树 `c81f4e2bc`。
- 缺陷本质：`handlers/common/service.go` 的 `Login` 把 DB 查询错误**一律**折叠成 `invalid credentials` → handler 返回 401「用户名或密码错误」。数据库宕机/连接断开这类**基础设施故障被伪装成凭证错误**，运维会误判为撞库或用户输入错误，掩盖真实根因；前端也不会触发「服务不可用」提示。

### 23.3 复现（红前置，真实执行）
- 复用同包 `loginService` / `newLoginTenant` / `newLoginUser` 装配，新建 `login_infra_error_test.go`：`infraDownLoginContext` 建好租户+用户后 `client.Close()` 关闭底层 DB，令 ent 查询返回驱动错误（`sql: database is closed`，**非** `ent.NotFoundError`）。
- 红前置实测：`TestLoginDBDownReturns503` / `TestLoginDBDownTenantCodeReturns503` 均得 `expected 503, actual 401`，响应体 `{"code":2001,"message":"用户名或密码错误"}`；负控制 `TestLoginUnknownUserStill401`（用户确实不存在）PASS。

### 23.4 修复（最小可行，零 schema/迁移/路由/权限码/API 契约/前端）
- `service.go`：新增哨兵 `ErrAuthInfrastructure`；`Login` 三处 DB 查询按 `ent.IsNotFound(err)` 区分——**NotFound=真·凭证缺失**保持 401 防枚举；其余错误（tenantCode 解析 / username 全库查 / 指定租户查）包装为 `ErrAuthInfrastructure` 并返回。
- `handler.go`：`errors.Is(err, ErrAuthInfrastructure)` 分支 → 记录真实错误到服务端日志 + `common.Fail(c, ServiceUnavailableCode=5003, "认证服务暂时不可用，请稍后重试")`。原始驱动错误只进日志，不进响应（避开 error-leak 棘轮）。
- **不变式**：{用户/租户不存在、密码错误、账户锁定} → 401（防枚举不变）；{连接断开/驱动错误} → 503 + 安全文案 + 日志根因。

### 23.5 测试报告（区分 PASS/FAIL/BLOCKED/NOT_RUN）
| 项 | 执行方式 | 结论 | 证据 |
|:---|:---|:---|:---|
| 红前置：两条 DB 断连路径 | 本地真实执行 | FAIL（精确红） | 均 `401` 而非 `503`；负控制仍 401 |
| 绿后置：6 条登录用例（含 3 新增 + 3 既有） | 本地真实执行 | PASS | 全 `--- PASS` |
| 反向验证 A：中和 handler 的 503 识别分支 | 本地真实执行 | FAIL（精确红） | 两条 DB 断连用例红，`cp`+`cmp` 逐字恢复 |
| 反向验证 B：中和 service 的 tenantCode `IsNotFound` 区分 | 本地真实执行 | FAIL（精确红） | 仅 `TestLoginDBDownTenantCodeReturns503` 红，tenantID 路径仍绿（两条防线判别力独立） |
| `go test ./handlers/common/ ./tests/contract/` | 本地真实执行 | PASS（1.567s / 2.130s） | 错误泄漏棘轮未增长 |
| `go test ./internal/layering/` | 本地真实执行 | PASS（3.335s） | 零 `internal/services/` 顶层新增 |
| `go vet` / gofumpt v0.7.0 / `git diff --check` | 本地真实执行 | PASS | 三改动文件 gofumpt 零命中 |
| 真实 PG 断连 / Playwright / 部署 | 未执行 | NOT_RUN | 分支未部署；单元测试已用关闭 DB 精确模拟断连语义 |

### 23.6 交付与未闭合
- 改动 3 文件：`handlers/common/service.go`、`handlers/common/handler.go`、新增 `handlers/common/login_infra_error_test.go`。零生成物/路由/schema/迁移变更，无需 authz-gen / swagger-gen。
- 创建 PR 供人工审查（不合并/不部署/不打 tag/不迁移）；回滚点 `8f6f90c11`。
- **真正阻塞商业交付的仍是流程**：main 双红修复在 #324、10 个在途 PR 全卡人工审批。本轮未增 PR 数量以外的流程改动——需人工优先审批 #324 解除 required check，再按序收敛跨租富化 PR。
- 下一轮建议：①人工审批 #324 → 最新 main 复核 Lint+Swagger 转绿；② QA-0341 产品拍板；③ QA-0305 场景 A–G E2E（需 prod 重建+部署授权）。
