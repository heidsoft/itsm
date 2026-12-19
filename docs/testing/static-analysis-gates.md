# Static Analysis Gates

> Status: current

本文档定义了 Stage 5 的静态门禁。已实现门禁对应 `scripts/static-gates/` 下的
shell 脚本（5.11 例外，位于 `itsm-frontend/tools/check-antd-legacy.sh`）；
`scripts/static-gates/run-all.sh` 聚合 5.1–5.5、5.10、5.13 与 5.14 八条
（以该文件的 `run_gate` 列表为准）。**5.6–5.9 目前没有脚本、没有接入点**，表中列出的脚本名是待实现占位，
`git ls-files` 全仓匹配数为 0。

| # | 规则 | 脚本 | 状态 | 阻断构建 |
|---|------|------|------|---------|
| 5.1 | 禁止 `c.JSON(...)` 绕过 `common.Success/Fail` | `check-bare-json.sh` | **HARD** | ❌（见下） |
| 5.2 | `common.Fail` 必须把 2002/2004/2005 映射到 401/403/404 | `check-http-status-mapping.sh` | **HARD** | ✅ |
| 5.3 | 前端禁用 raw `fetch` / `axios`，统一走 BaseApi | `check-raw-fetch.sh` | ADVISORY | ❌ |
| 5.4 | `service` 层 `go func` 内不得裸用 `context.Background()` | `check-context-bg.sh` | ADVISORY | ❌ |
| 5.5 | 列表信封只用 `items` + 标准分页键（分页列表五元组 / 不分页列表 `{items,total}`） | `check-pagination-shape.sh` → 委托 `tests/contract` 棘轮 | **HARD** | ✅（棘轮随 `go test ./...` 在 backend-ci 失败） |
| 5.6 | `next.config.ts` 不得启用 `ignoreBuildErrors` / `ignoreDuringBuilds` | `check-next-ignore-build-errors.sh`（未创建） | 未实现 | ❌ |
| 5.7 | 主要路由组必须具备 `loading.tsx` / `error.tsx` / `not-found.tsx` | `check-next-route-states.sh`（未创建） | 未实现 | ❌ |
| 5.8 | `ErrorBoundary` / `AccessDenied` 不得跳转 `/` 营销路径 | `check-error-boundary-target.sh`（未创建） | 未实现 | ❌ |
| 5.9 | 测试夹具不得硬编码共享唯一键（如 `ticket_categories.code`） | `check-test-fixture-uniqueness.sh`（未创建） | 未实现 | ❌ |
| 5.10 | `handlers/**` 分页 `gin.H` 响应体的集合键必须是 `items` | `check-list-envelope.sh` | **HARD** | ✅（backend-ci lint job） |
| 5.11 | Ant Design v4/v5 弃用 API 零新增（9 类，组件归属判定 + 基线棘轮） | `itsm-frontend/tools/check-antd-legacy.sh` | HARD（本地棘轮） | ❌（未接 CI） |
| 5.13 | 事务内不得吞掉 `ent.IsConstraintError` 后继续执行 | `check-tx-constraint-swallow.sh` | **HARD** | ✅（backend-ci lint job） |
| 5.14 | shell 中未加花括号的 `$VAR` 不得紧邻非 ASCII 字符（`set -u` unbound variable） | `check-shell-var-boundary.sh` | **HARD** | ✅（backend-ci lint job） |
| 5.15 | 仓库级 Go 质量门禁：全模块（含 `itsm-agent/`、散落 `.go`）gofumpt/vet/build + Ent 生成一致性 + Swagger 再生成 diff | `check-repo-go-quality.sh` | **HARD** | ✅（backend-ci lint job，`--format-only`） |

> 5.6–5.9 迁移自 2026-06-19 前端 UX Review 与 2026-07-01 系统功能评审结果（两份报告已随 2026-10 文档清理删除，原文可用 `git log --diff-filter=D -- docs/review` 取回）；对应的四个脚本从未落地，规则目前只以本文描述的形式存在。

## 接入位置

### 本地开发

```bash
./scripts/static-gates/run-all.sh
```

### CI

2026-11-10 复核（`grep -rn "static-gates" .github/workflows/`）：接在
`.github/workflows/backend-ci.yml` lint job 的是 **5.10、5.13、5.14 三条**，
`run-all.sh` 仍未被任何 workflow 调用。以 5.10 为例：

```yaml
- name: List envelope gate (handlers must use items)
  run: |
    bash scripts/static-gates/check-list-envelope.sh
```

2026-12-18（QA-0363 / V5.2 r119）新增第 4 条：**5.15 仓库级 Go 质量门禁**
以 `bash scripts/static-gates/check-repo-go-quality.sh --format-only` 接入同一
lint job，取代原 `cd itsm-backend && test -z "$(gofumpt -l .)"` 子树检查；同批
push `paths:` 补含 `itsm-agent/**` 与 `scripts/**`。5.15 **不进 `run-all.sh`**
（其模式分层 format/ent/swagger 与 run-all 的统一入口语义不同，本地全量入口是
`make repo-go-gate`，快速入口 `make repo-go-gate-quick`）。

`run-all.sh` 目前**没有任何 workflow 调用**，因此 5.1–5.4 只在本地执行（5.5 的判定逻辑
本身在 `tests/contract` 里，随 backend-ci 的 `go test` 硬失败，脚本只是本地入口）。
这直接掩盖了一条
已存在的 HARD 门禁违规：`check-bare-json.sh`（5.1）实测有 5 处命中（`handlers/dingtalk/handler.go`
:73/:86/:93 三处、`handlers/wecom/handler.go`:83/:90 两处；2026-10-11 由该脚本直接复跑确认，
早前记为 6 处并含 `handlers/approval/routes.go` 一条，该条已不存在），本地 `run-all.sh`
以退出码 1 结束，CI 却是绿的。把 `run-all.sh` 接进 CI 之前，需要先处置这 5 处（钉钉/企业微信
是外部回调协议，响应形状由对方规定，属于 5.1 的合理豁免面，应显式登记而不是继续裸用）。

> 5.3 / 5.4 为 advisory（exit 0），日志中可见违规命中；当历史命中全部迁移完成后会
> 切换为硬门禁（exit 1）。5.5 已于 2026-10-03 改为委托棘轮并升为 HARD（见该节）。

---

## 5.1 — 禁止裸 c.JSON()

**目的**：所有 HTTP 响应必须经过 `common.Success / common.Fail /
common.SuccessWithList`，确保 `{code, message, data}` 三元组与 HTTP 状态码
映射契约不会被绕过。

**实现**：扫描 `itsm-backend/handlers`、`itsm-backend/service` 下的 `.go` 文件
（排除 `_test.go` / `_mock.go`），匹配 `c.JSON(<digit>, …)`。原先还扫描 `itsm-backend/controller`，
该目录已在 `48eae74a` 删除，扫描目标同步移除（2026-10-11）。

**当前状态**：❌ 失败（2026-10-11 复跑 `check-bare-json.sh` = 5 处命中，见「接入位置 / CI」）。本门禁标记为
HARD，但因 `run-all.sh` 未接入 CI，实际不阻断任何合并。

**修复示例**：

```go
// 反例：
c.JSON(http.StatusOK, gin.H{"foo": bar})

// 正例：
common.Success(c, gin.H{"foo": bar})
// 或
common.SuccessWithList(c, items, total, page, pageSize)
```

---

## 5.2 — HTTP 状态映射契约

**目的**：锁定 `common.Fail(c, code, msg)` 与 `common.FailWithData` 中
业务码 → HTTP 状态码的映射。这是 [对齐审计 P0 #3] 的回归防护：
- `2001` / `2002` (AuthFailed / Unauthorized) → **401**
- `2003` / `2004` (Forbidden / ToolPermissionDenied) → **403**
- `2005` (UnknownTool) / `4004` (NotFound) → **404**

**实现**：运行 `common` 包下 6 个固定名称的测试：
- `TestFail_Unauthorized2002`
- `TestFail_ToolPermissionDenied2004`
- `TestFail_UnknownTool2005`
- `TestFailWithData_Unauthorized2002`
- `TestFailWithData_ToolPermissionDenied2004`
- `TestFailWithData_UnknownTool2005`

测试代码位于 `itsm-backend/common/response_test.go`，当 switch 分支被改动
时（删除或改名）会立即失败。

**当前状态**：✅ 通过。映射关系已写入 `common/response.go`：

```go
case AuthFailedCode, UnauthorizedCode:
    statusCode = http.StatusUnauthorized
case ForbiddenCode, ToolPermissionDeniedCode:
    statusCode = http.StatusForbidden
case NotFoundCode, UnknownToolCode:
    statusCode = http.StatusNotFound
```

---

## 5.3 — 前端禁用 raw fetch / axios

**目的**：所有 HTTP 调用必须经过 `BaseApi` / `request` 拦截器链（统一
CSRF token 注入、X-Tenant-ID、401 跳登录、错误规范化）。裸 `fetch` /
`axios` 调用会绕过拦截器。

**实现**：扫描 `itsm-frontend/src/` 下匹配 `\bfetch\(` / `\baxios\(` 的
文件，排除：
- `utils/api*` / `BaseApi.ts` / `request.ts` / `apiClient`
- `http-client.ts` / `auth-api.ts` / `service-request-api.ts`（封装层）
- `lib/services/*-service.ts`（流式导出端点，不能用 BaseApi）
- `__tests__` / `mocks` / `fixtures` / `node_modules`

**当前状态**：⚠️ advisory。仓库现存 13 处历史命中，主要分布在
`services/ticket-service.ts`、`services/auth-service.ts` 等。

**修复示例**：

```ts
// 反例：
const response = await fetch('/api/v1/foo', { method: 'GET' })

// 正例：
import { BaseApi } from '@/utils/api'
const data = await BaseApi.get('/foo')
```

---

## 5.4 — context.Background() 蔓延检测

**目的**：防止 `service` 层在 `go func(){...}()` 内裸用
`context.Background()`。正确做法是从入参 `ctx` 派生
`context.WithTimeout(ctx, ...)`，这样上游请求结束时后台 goroutine 也能
被取消（同时保留 RLS tenant_id 上下文）。

**实现**：扫描 `itsm-backend/service/` 下同时包含 `go func` 与
`context.Background()` 的文件。

**当前状态**：⚠️ advisory。仓库现存 7 处历史命中（2026-10-03 实测，详见
`scripts/static-gates/run-all.sh` 输出）。集中在 `service/ticket_service.go`
（4）、`service/incident_service.go`（2）、`service/common/event/event_bus.go`
（1）。原先并列的 `problem_service.go` 与 `change_service.go` 已不在名单里：
前者是零生产构造的死第二实现，已整文件删除（台账 E4-13）。

**修复示例**：

```go
// 反例：
go func() {
    ctx2, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    ...
}()

// 正例（推荐）：
go func() {
    ctx2, cancel := context.WithTimeout(ctx, 30*time.Second) // 继承入参 ctx
    defer cancel()
    ...
}()
```

---

## 5.5 — 列表信封与分页形状契约

**目的**：列表响应只允许两种形状，且分页字段不得双轨。

- **分页列表**：`data: {items, total, page, pageSize, totalPages}`（由 `common.SuccessWithList` 产出）
- **不分页列表**：`data: {items, total}`——`total` 必须是全量计数，契约见
  [`docs/api-reference.md`](../api-reference.md)「不分页的列表」

两种形状都禁止把集合挂在领域名键下（`tickets`/`changes`/`releases`/`cloudAccounts` …），
也禁止 `size`/`limit`/`offset`/`totalCount`/`totalPage` 这类分页别名。旧版本要求
「所有 `*ListResponse` 必须含五元组」，与上面第二种形状直接矛盾，因此照该规则升硬
只会永远无法满足；2026-10-03 已按实测改掉这个判定。

**实现（2026-10-03 起为委托）**：`check-pagination-shape.sh` 不再自带扫描器，只做两件事——

1. 跑 `common` 的分页序列化单元测试（`totalPages` 由 `NewListResponse` 真实算出）；
2. 跑 `itsm-backend/tests/contract/list_envelope_ratchet_test.go` 的三条棘轮
   （`TestListEnvelopeRatchet` 领域名集合键、`TestListEnvelopeKeys` 分页键不完整、
   `TestListEnvelopePagingAliases` 分页别名残留），任一失败即 **exit 1**。

为什么交给棘轮而不是脚本自己扫：棘轮用 AST 扫 `dto/*.go`，判定条件是「名称含 List 且带
total」，实测是旧文本扫描器的**超集**——当前 28 个 `*ListResponse` 全部命中且全部含
`json:"total"`（本批删除 8 个死 DTO 前是 36 个），棘轮另外还覆盖 11 个不以 `ListResponse`
结尾的信封（`ListTicketsResponse`/`ListCIsResponse`/`ListProblemsResponse`/
`ListAuditLogsResponse` 等，旧扫描器对它们完全失明）。同一件债务写在两处正是本批次在消除的问题。

**当前状态**：**HARD**（棘轮随 `go test ./...` 在 backend-ci 硬失败；脚本本身只在本地
`run-all.sh` 里跑，而 `run-all.sh` 未接任何 workflow，见「接入位置」）。存量债务以基线
形式登记在测试文件内，2026-10-03（E4-6f 收敛服务目录信封后）实测 **20 条 / 20 个结构体**
（20 领域名集合键 + 0 分页键不完整 + 0 分页别名；`envelopeKeyBaseline` 与 `envelopeAliasBaseline`
均为空集，因此「带分页键但不全」和「用 `size` 顶替 `pageSize`」两类违规已从存量债务变成硬失败），
只减不增：新增违规失败，
**基线过期（收敛后忘记删条目）同样失败**。
轨迹：33 条 / 27 个结构体 →（E4-6e 把 CMDB 五个信封补成五元组、删掉零引用的 `ListCIsResponse`、
`envelopeKeyBaseline` 清零）22 条 / 21 个结构体 →（E4-6f 把 `ServiceCatalogListResponse` 的
`catalogs`→`items`、`size`→`pageSize`+`totalPages`，并删掉 `dto.GetServiceCatalogsRequest`
的 `page`/`size`——第四条页长真相）20 条 / 20 个结构体。

分页键那条只判**部分分页**：信封里出现了 `page`/`pageSize`/`totalPages` 任一键就必须凑满
五元组，纯 `{items,total}` 属上面第二种合法形状、不登记为违规——此前该规则与文档矛盾，
8 条里有 2 条（工单视图、工单评论）实测是 service 层无 `Limit` 的诚实不分页，被当成债务
登记；另 1 条（变更 PIR）确实真分页却只回 `{items,total}`，按补全五元组收口而不是降级。
改判后剩 5 条（全在 CMDB 一侧：`page` + `size` 且无 `totalPages`），2026-10-03 E4-6e 已把这 5 条
补成五元组并清零 `envelopeKeyBaseline`，因此 CMDB 侧再引入「带分页键但不全」的信封会直接失败。
改判不是放宽：实测注入「只有 `page`」的探针仍 FAIL。

**接入位置的真实差别**（避免误读成「脚本变硬 = CI 变硬」）：

| 层次 | 谁在跑 | 是否阻断 CI |
|------|--------|------------|
| 结构体层（`dto/`） | `tests/contract` 棘轮 ← backend-ci 的 `go test $TESTABLE_PKGS` | ✅ |
| handler 层（就地拼的 `gin.H`） | 5.10 `check-list-envelope.sh` ← backend-ci lint job | ✅ |
| 本地聚合 | `scripts/static-gates/run-all.sh`（无 workflow 调用） | ❌ |

**收敛一条的做法**：把 json tag 改成 `items`（并按端点是否真分页补齐
`page/pageSize/totalPages`，或确认属「不分页的列表」），同步 Mapper、真实路由契约测试、
前端 `src/lib/api` 类型与调用点，然后从对应基线删除该条。

**修复示例**：

```go
// 反例：集合挂在领域名键，且用 size 代替 pageSize
type FooListResponse struct {
    Foos  []Foo `json:"foos"`
    Total int   `json:"total"`
    Size  int   `json:"size"`
}

// 正例（分页列表）：
type FooListResponse struct {
    Items      []Foo `json:"items"`
    Total      int   `json:"total"`
    Page       int   `json:"page"`
    PageSize   int   `json:"pageSize"`
    TotalPages int   `json:"totalPages"`
}

// 正例（端点确实不分页）：
type FooListResponse struct {
    Items []Foo `json:"items"`
    Total int   `json:"total"` // 必须是全量计数
}
```

历史拼写修复（`TotalPage` → `TotalPages`）已完成于 `dto/role_dto.go`、`dto/user_dto.go`
及 `controller/role_controller.go`、`controller/group_controller.go`、`service/user_service.go`
调用点；`totalPage` 现已作为分页别名之一登记进棘轮的 `forbiddenPagingKeys`，不需要再靠
脚本里的文本 grep 兜住。

---

## 5.6 — `next.config.ts` 不得启用 ignoreBuildErrors

**目的**：任何 `typescript.ignoreBuildErrors` / `eslint.ignoreDuringBuilds` 都会让类型错误 / lint 问题进入生产构建。评审 P0-4 明确指出该选项需删除。

**实现**：扫描 `itsm-frontend/next.config.ts` 与 `next.config.js`，匹配：

- `ignoreBuildErrors\s*:\s*true`
- `ignoreDuringBuilds\s*:\s*true`

**当前状态**：未实现（无脚本，任何位置都不执行）。规则层面的事实：`itsm-frontend/next.config.ts:45/48` 目前显式写 `ignoreBuildErrors: false` / `ignoreDuringBuilds: false`。

**修复示例**：

```ts
// 反例：
const nextConfig = {
  typescript: { ignoreBuildErrors: true },
  eslint: { ignoreDuringBuilds: true },
};

// 正例：删除两个 ignore 配置；CI 强制 `tsc --noEmit` 与 `next lint`。
const nextConfig = {
  reactStrictMode: true,
};
```

---

## 5.7 — 路由必备状态文件

**目的**：评审 P0-2 / P0-3 / P1-2 指出 Next.js 路由缺少 `loading.tsx` / `error.tsx` / `not-found.tsx` / `global-error.tsx` 会导致整页白屏或默认 404。

**实现**：扫描 `itsm-frontend/src/app/` 下每个路由目录（含 `(main)/`、`(auth)/`）：

- 必须存在 `error.tsx`（路由级错误边界）
- 公共路由（`/`、`(main)`）必须存在 `loading.tsx`、`not-found.tsx`
- 根 `app/` 必须存在 `global-error.tsx`

**豁免**：动态路由目录、API 路由（`api/`）。

**当前状态**：未实现（无脚本，任何位置都不执行）。2026-10-11 实测缺口与文中结论相反：`src/app/(main)/` 只有 `loading.tsx`，缺 `error.tsx` 与 `not-found.tsx`；根 `src/app/` 已有 `error.tsx`、`not-found.tsx`、`global-error.tsx`，缺 `loading.tsx`。

---

## 5.8 — 错误边界跳转目标

**目的**：评审 P1-3 / P2-10 指出 `ErrorBoundary.handleGoHome` 与 `AccessDenied` "返回首页"在无历史记录时跳 `/`（营销页 / 重定向到登录），导致用户被登出。

**实现**：扫描 `itsm-frontend/src/components/common/ErrorBoundary.tsx`、`AuthGuard.tsx`：

- 不得出现 `router.push('/')` 或 `window.location.href = '/'`
- 必须跳 `/dashboard` 或基于认证状态动态决定

**当前状态**：未实现（无脚本，任何位置都不执行）。2026-10-11 实测：`src/components/common/ErrorBoundary.tsx` 存在但无跳转 `/` 的写法；文中列出的 `AuthGuard.tsx` 在 `src/` 下不存在，规则需要先确认它实际对应哪个守卫组件。

---

## 5.9 — 测试夹具共享唯一键

**目的**：评审 F-6..F-9 指出 controller 测试硬编码 `ticket_categories.code = "incident"` 会导致唯一约束冲突，9 个 ticket 测试因此失败。

**实现**（规则草稿，脚本 `check-test-fixture-uniqueness.sh` 尚未创建）：扫描 `itsm-backend/handlers/<domain>/*_test.go`、`service/*_test.go`（controller 目录已在 `48eae74a` 删除），匹配：

- `SetCode\(["']incident["']\)`（不带 uniqueTestID）
- `SetName\(["']incident["']\)` 同模式
- 任何 `SetCode(["']` + 字面量 + `["'])` 后跟 `.Save(ctx)` 且未含 `unique` / `+.*ID` / `fmt.Sprintf`

豁免：测试夹具必须含 `uniqueTestID()`、`uuid`、`fmt.Sprintf` 或 `time.Now()` 等唯一化逻辑。

**当前状态**：⚠️ advisory。F-6..F-9 已在 2026-08-12 修复，但守门规则缺失；本门禁防止未来再次引入同类硬编码。

---

## 5.10 — handler 列表信封的集合键必须是 items

**目的**：5.5 只看 `dto/*ListResponse` 结构体，管不到 handler 里就地拼的
`gin.H{...}`。E2-3 盘点时 `handlers/` 下有一批响应把集合放在领域键
（`tickets`/`reports`/`instances`/`logs`/`templates`/`notifications`/`categories`…）
下，前端只能按每种别名取值；更糟的是几个**不分页**的接口为了凑形状伪造
`page: 1, pageSize: len(list)`，调用方据此以为存在一套不存在的分页协议。
本门禁把「分页字段与 `items` 键必须同生同灭」变成硬约束。

**实现**：解析 `itsm-backend/handlers/**/*.go`（排除 `_test.go`）里每个
`gin.H{...}` 字面量块，提取其中的键名后判定两条规则：

1. 块内出现 `page` / `pageSize` / `totalPages` 但没有 `items` → 违规；
2. 块内出现领域列表键黑名单（`tickets incidents problems changes releases reports
   templates notifications instances logs records allocations customers users tasks
   comments`）且同时带分页字段 → 违规。

**当前状态**：✅ 通过，且已在 CI（backend-ci lint job）执行。新增于 2026-10-02，
引入当轮即命中 `handlers/known_error` 的统计接口伪造分页与 `categories` 别名，
顺带挖出 Ent 统计查询 AND 串联导致 6 个计数器恒为 0 的真实缺陷。

**修复示例**：

```go
// 反例 1：分页信封缺 items
common.Success(c, gin.H{"tickets": tickets, "total": total, "page": page, "pageSize": pageSize})

// 反例 2：不分页的列表伪造分页
common.Success(c, gin.H{"templates": normalized, "total": len(normalized), "page": 1, "pageSize": len(normalized)})

// 正例 1：分页列表走统一构造
common.SuccessWithList(c, tickets, total, page, pageSize)

// 正例 2：全量列表只带诚实的子集
common.Success(c, gin.H{"items": normalized, "total": len(normalized)})
```

---

## 5.11 — Ant Design 弃用 API 零新增（lint:antd）

**目的**：项目使用 antd v6，v4/v5 遗留 API 禁止新增（AGENTS.md「Ant Design v6 旧 API
零新增规则」）。原脚本只覆盖 3 类全局文本模式，`visible=`/`destroyOnClose`/`bodyStyle`/
`overlay`/`dropdownRender`/`onDropdownVisibleChange` 六类完全无门禁。2026-10-03 补齐。
同批次的变更统计修复又暴露出两类仍然空白的废弃面（改报表页时写进 `Statistic valueStyle`
与 `Spin tip`，门禁报绿、只在 Jest 里从 antd 的 `warningOnce` 露出），故再补两类。

**接入**：`cd itsm-frontend && npm run lint:antd`（本地门禁；frontend-ci 只跑 eslint，
未接 CI）。

**两层检测**：

1. **全局模式**（历史行为不变，按行匹配）：`Space direction=`、`<Tabs.TabPane`、
   `Form.(Input|TextArea|Select|DatePicker|Radio|Checkbox)` 复合组件。
2. **组件归属模式**：八类 prop 仅当 JSX 标签是**本文件从 `'antd'` 具名导入**（含
   `as` 别名与 `import type`）的组件时才判违规。项目自有组件可以合法拥有同名
   prop（如自研 `Drawer` 的 `visible`），归属由 import 决定，不做全局文本误伤。

   判定算法：提取 `<Alias` 到下一个 `>` 的开标签区域 → 迭代剥离平衡 `{...}` 与
   引号字符串 → 对剩余裸属性名匹配。因此布尔简写（`<Drawer destroyOnClose`）与
   值形式（`visible={x}`）都能命中，而表达式内部的同名词（`title={visible ? ...}`、
   `a.visible ===`）不会误报。

**弃用面**（已逐一对照 `node_modules/antd` 6.2.2 的 `.d.ts` @deprecated 注释核实）：

| 类别 | 触发组件 | 替换 |
|------|---------|------|
| `visible` | Modal / Drawer（v6 已移除） | `open` |
| `destroyOnClose` | Modal / Drawer | `destroyOnHidden` |
| `bodyStyle` | Card / Modal / Drawer | `styles={{ body }}` |
| `overlay` | Dropdown（v6 已移除） | `menu` |
| `dropdownRender` | Select / TreeSelect / AutoComplete / Cascader / Dropdown | `popupRender` |
| `onDropdownVisibleChange` | Select / TreeSelect / AutoComplete / Cascader | `onOpenChange` |
| `valueStyle` | Statistic | `styles={{ content }}` |
| `Spin.tip` | Spin | `description` |

**基线棘轮**：各类别命中数与 `itsm-frontend/tools/antd-legacy-baseline.txt` 比较——
超过基线 → exit 1；低于基线 → 提示收紧（只许降不许升）；新类别命中且未登记 →
exit 1（缺类别按 0 处理）。`npm run lint:antd -- --list` 打印全部 file:line 明细，
用于收紧基线前核对。

**当前状态**：✅ 通过。基线登记于 2026-10-03：仅 `bodyStyle 5`
（`src/components/business/AISuggestionPanel.tsx` ×4 + `src/components/common/LazyLoadWrapper.tsx`
×1，均为 Card 的旧式 `bodyStyle`，待迁移为 `styles={{ body }}` 后同步下调基线），
其余 8 类为 0。检测逻辑经正反探针验证：六类各造一例违规全部命中（含布尔简写），
项目自有同名组件零误报。

---

## 5.12 — 文件级孤儿检测（C.7.4）

**目的**：发现 `src/components/**` 与 `src/lib/api/**` 中不被任何 `src/app/**` 页面到达的文件。

**脚本**：`scripts/docs-gate/check-scope-creep.sh` 的 C.7.4 段，委托 `scripts/docs-gate/find-frontend-orphans.py` 执行 BFS 可达性分析。

**算法**：
1. 种子：`src/app/**` 下所有 `.tsx/.ts` 文件 + 根 `layout.tsx` + `middleware.ts`
2. 从种子出发，解析静态 `import`/`export from`、动态 `import()`、`require()` 三种形式
3. 解析 `@/` 别名到 `src/`，相对路径按当前文件位置展开，尝试 `.ts`/`.tsx`/`index.ts`/`index.tsx` 四种后缀
4. BFS 遍历构建可达文件集合
5. 扫描 `src/components/**` 和 `src/lib/api/**`，报告不在可达集合中的文件

**当前状态**：advisory（仅 WARN，不阻断）。原因：`check-scope-creep.sh:22-33` 记录的教训——静态检测假阳性会逼人删掉正确的东西。需要 R5 人工复核清理后再转 blocking。

**用法**：

```bash
# 仅报告（advisory）
./scripts/docs-gate/check-scope-creep.sh --advisory

# 单独运行孤儿检测
python3 scripts/docs-gate/find-frontend-orphans.py itsm-frontend
```

**已知限制**：
- 不识别 `React.lazy(() => import(...))` 以外的间接动态引用
- barrel 文件（`index.ts`）的 re-export 链会被跟踪，但如果 barrel 自身不可达，其下所有文件都报为孤儿
- 测试文件（`__tests__/`、`*.test.tsx`）不作为种子，因此只被测试引用的生产文件会报为孤儿（这通常是正确的——如果生产代码只被测试引用，说明生产侧确实没用到）

---

## 升级 advisory → hard 的条件

当以下条件同时满足时，对应门禁切换为硬门禁（`exit 1`）：
- `advisory` 模式下连续 10 次 CI 运行未出现新违规；
- 模块 owner 确认剩余 hit 已迁移或被豁免（豁免须写明理由并加 TODO）。

升级时只需移除脚本中的 `exit 0` / 添加 `exit 1` 即可。
---

## 5.13 — 事务内不得吞掉 `ent.IsConstraintError`

**目的**：堵住 PostgreSQL 事务语义误用导致的连坐回滚。

PostgreSQL 遇到唯一约束冲突会把**整条事务**标记为 `aborted`（SQLSTATE `25P02`），
此后该事务内的任何语句——包括 `COMMIT`——都会失败。因此下面两种写法都是错的：

```go
// 错：把「事务已废」当成「幂等命中」
if ent.IsConstraintError(err) { continue }
if err != nil && !ent.IsConstraintError(err) { return err }   // 约束错误被静默吞掉
```

后果是同一事务内的无关业务写入（SLA 违规记录、预警历史、通知入箱）被连坐回滚，
而调用方只看到"最后一个错误"，极难定位。

**正确的两种写法**：

```go
// A. 先回滚再按幂等处理（需 rollback 在前，见 service/sla_monitor_service.go:468）
if rbErr := tx.Rollback(); rbErr != nil { s.logger.Errorw(...) }
if ent.IsConstraintError(err) { return nil }

// B. 直接上抛，让调用方回滚
if err != nil { return err }
```

事务内入箱应优先规避冲突本身：改用 `commandbus.EnqueueTxIdempotent`
（`internal/commandbus/commandbus.go:107`，事务内先查后插）。该函数的存在理由
与该门禁规则同源，注释已完整记录 `25P02` 语义。

**检测逻辑**：`scripts/static-gates/check-tx-constraint-swallow.sh` 扫描
`itsm-backend/{handlers,service,repository}`，定位 `if` 条件含
`IsConstraintError` 的语句，提取 then 块判定：
- 块内或紧邻前 12 行出现 `Rollback(` → PASS（模式 A）
- then 块向上传播错误（`return err` / `fmt.Errorf`）→ PASS（模式 B）
- then 块为 `continue` 或返回全空值 → **FAIL**

**为什么需要它而不是只靠注释**：`commandbus.go` 的注释从写下那天起就没变过，
但 2026-10-13 的实测仍命中 4 处，其中 `repository/ticket/repository_impl.go`
的 `CreateWithTx` 在工单创建主链路上。知识停在注释里必然漂移，因此固化为守卫。

**当前状态**：✅ 通过（0 命中）。检出能力经注入回归验证：临时写入一个
`if ent.IsConstraintError(err) { continue }` 样本 → 守卫 FAIL 并给出 `file:line`，
删除样本后恢复 PASS。

**已修复位置**（2026-10-13）：
- `repository/ticket/repository_impl.go` — `CreateWithTx` 移除事务内重试，
  新增 `ErrTicketNumberConflict`；`service/ticket_service.go` 改为事务外预生成工单号 +
  撞号重开事务
- `service/bpmn/notification_handler.go` — 改用 `EnqueueTxIdempotent`
- `service/ticket_notification_service.go` — `enqueueResourceNotificationCommandTx`
  改用幂等变体；5 处 tx 内调用点不再吞错

---

## 5.14 — shell 变量边界（unbraced `$VAR` 不得紧邻非 ASCII 字符）

**问题**：bash 的变量名允许含高位字节（非 ASCII）。`set -u` 下写
`fail "flow run $FLOW_SCENARIO（场景失败）"` 时，展开的其实是名为
`FLOW_SCENARIO（` 的变量，脚本直接以 `unbound variable` / EXIT=127 结束。
汉字同样如此（`echo "$X条"` 也炸），不止全角标点。最要命的是这类写法
几乎都在 `fail` / `die` / `error` 的**失败分支**里：脚本崩在报错语句上，
真正的失败原因反而被吞掉，验收剧本拿不到可用证据。

**复现**（2026-11-10 本机 prod `v1.6.50` 重建验收）：
`scripts/prod-post-deploy-verify.sh --full` 在 `itsm-cli flow run` 失败分支的
`fail` 行报 `line 136: FLOW_SCENARIO?: unbound variable`，EXIT=5；当时只能用
`/tmp` 里的临时修补副本跑完 24 项验收。

**最小证据**：

```bash
bash -c 'set -u; X=a; echo "$X（x）"'    # EXIT=127 unbound variable
bash -c 'set -u; X=a; echo "${X}（x）"'  # EXIT=0，文案不变
```

**修法**：统一用 `${VAR}` 显式给出变量边界，或在变量与非 ASCII 文本之间插入
ASCII 分隔符；输出文案零变化。本批一次清理 18 处 / 5 个脚本：

| 脚本 | 处数 | 典型位置 |
|:--|--:|:--|
| `scripts/e2e-isolated-stack.sh` | 10 | 未知动作、`proof` 缺失、代理 upstream 不符等 `die`/`say` 分支 |
| `scripts/prepare-release.sh` | 3 | 版本号格式非法、CHANGELOG 日期告警 |
| `scripts/prod-dead-letter-check.sh` | 2 | 超阈值 webhook 告警 payload |
| `scripts/prod-post-deploy-verify.sh` | 2 | 登录失败、`--full` 业务旅程失败 |
| `itsm-frontend/tools/check-antd-direction.sh` | 1 | Bug 7 回归命中提示 |

**守卫**：`scripts/static-gates/check-shell-var-boundary.sh` 扫描全仓 `*.sh`，
匹配「未加花括号的 `$VAR` 紧跟任意非 ASCII 字节」（纯注释行不展开变量，排除）。
防假绿三件套：违规样本必须命中 / `${VAR}` 与 ASCII 分隔样本必须零命中 /
扫描文件数为 0 直接判守卫不可用（EXIT=2）；命中逐条打印 `file:line`，EXIT=1 阻断。
接入 `scripts/static-gates/run-all.sh`（第 8 条）与
`.github/workflows/backend-ci.yml` 的 lint job。

---

## 5.15 — 仓库级 Go 质量门禁（QA-0363）

**问题**：backend-ci Lint 此前是 `cd itsm-backend && test -z "$(gofumpt -l .)"`，
只检查后端子树。仓库有 **2 个 Go Module**（`itsm-backend/go.mod`、`itsm-agent/go.mod`，
无 go.work）加 1 个模块外散落文件（`scripts/verify-acl-coverage.go`）——`itsm-agent/`
与 `scripts/` 下的 `.go` 文件**永远不被 Lint 检查**；且 push `paths:` 不含这两个目录，
不碰后端的提交连 Lint 都不触发。已致 5 个漂移文件潜伏 main 而 CI 绿（详见
`docs/quality/defect-backlog.md` QA-0363）。

**实现**：`scripts/static-gates/check-repo-go-quality.sh`，`set -euo pipefail`，
macOS bash 3.2 兼容（无 `mapfile`）。执行流程：

1. **模块发现**：`find` 全仓 `go.mod`（排除 `.git`/`node_modules`/`.worktrees`）+
   模块外散落 `.go` 文件清单；**零模块发现 exit 1 拒绝空过**；
2. **第三方排除**：仅按 `vendor/modules.txt` 标记排除 vendor 第三方包，
   ent 生成包（在 `itsm-backend/ent/vendor` 内但属生成物）保持在检查范围内；
3. **gofumpt 解析 fail-closed**：`GOFUMPT_BIN` 可注入（测试用），解析失败即退出，
   不静默跳过；`gofumpt -l` 有输出（漂移）即失败——注意 `gofumpt -l` 自身漂移也
   exit 0，所以判定靠输出非空而非退出码；
4. **逐模块 + 散落文件**：格式检查（gofumpt）→ `go vet ./...` → `go build ./...`
   （`--format-only` 模式跳过 vet/build 并打 `SKIP[explicit]`，绝不静默）；
5. **Ent 一致性**（`--with-ent`）：`entgen --check`；**Swagger 一致性**
   （`--with-swagger`）：再生成到临时目录 diff（不脏工作树）。

**模式**：`--format-only`（CI Lint 用，只查格式）/ `--with-ent` / `--with-swagger`
（本地全量，`make repo-go-gate`）。汇总行固定为
`repo-go-gate: PASS modules=N format=PASS vet_build=... ent=... swagger=...`。

**防假绿**：任一模块格式错误 → exit 1 并点名 `file:line`；工具不存在/崩溃 →
fail-closed（不是 `|| true`）；检查行禁 `|| true`；退出码逐级传播
（`set -euo pipefail`）。**不得**通过扩大排除范围、降低 gofumpt 版本（钉
v0.7.0，与 CI go1.26.11 环境一致）或修改测试基线来获得绿。

**守卫测试**：`scripts/__tests__/repo-go-quality.test.js`（9 例），由 backend-ci
Lint job 的 `Repo quality gate guard self-test` 步执行：

| # | 用例 | 期望 |
|---|------|------|
| 1 | 零模块 fixture | exit 1 拒绝空过 |
| 2 | `GOFUMPT_BIN` 指向不存在路径 | fail-closed exit ≠ 0 |
| 3 | 干净双模块 fixture | PASS |
| 4 | **第二（非后端）模块**注入 `var n=1` 格式错 | 红且点名 `mod-b/pkg/util.go` |
| 5 | 模块外散落 `tools/helper.go` 格式错 | 红 |
| 6 | 编译错 | 退出码传播，输出含 `FAIL: build` |
| 7 | backend-ci 接线契约 | 必须调 `--format-only`、不得回退 `cd itsm-backend` 子树、必须有守卫自测步 |
| 8 | push `paths:` | 必含 `itsm-agent/**` 与 `scripts/**` |
| 9 | 脚本文本契约 | `set -euo pipefail`、检查行无 `\|\| true` |

用例 3–6 仅在检测到 Go 工具链时定义（backend-ci Lint job 必有 Go，判别力证明
必跑；非静默 skip——文件头注释说明该前提）。

**当前状态**：✅ 通过（2026-12-18 实测：红前置 5 文件 exit 1 → 修复后全仓
格式 PASS；全量 format+vet+build 双模块 PASS 12m57s；守卫 9/9；全套件 161/161）。
接入 `.github/workflows/backend-ci.yml` lint job 与 `docs-gate.yml` 的
required 路径数组（改门禁脚本会触发 docs-gate）。
