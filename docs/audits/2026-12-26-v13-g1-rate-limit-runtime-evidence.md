# V13.0 G1 限流根因运行时证据（429 专项，r2 修正版）

> Status: historical
> 只证明当次运行（2026-12-26）。r1 版「镜像限流未生效/构建溯源」结论有误，本版修正：测试连发 11 次未达实际阻断阈值（12 次），属测试设计缺陷，非镜像缺陷。结论迁移见 `docs/quality/defect-backlog.md` 对应 QA 条目（QA-0435，编号以修复 PR 为准）。

## 核查环境

| 项 | 值 |
|---|---|
| 日期 | 2026-12-26 17:11–17:50 (+08:00) |
| 源码核查基准 | `origin/main@ee8ad9085`（PR #432 合并后）、镜像标签提交 `cd07a3faa`、本地旧 HEAD `1c23e2e56` |
| 运行时 A | `v112accept` 栈（镜像 `itsm-backend:v112-cd07a3faa`，backend `127.0.0.1:18992`） |
| 运行时 B | `itsm-v13-mainline` 复验栈（镜像 `itsm-backend:main-qa0434-ee8ad908`，本日从 ee8ad9085 全新构建，全新 PG17 卷，backend `127.0.0.1:18093`） |
| 数据库/缓存 | 各栈独立 PG17 + Redis（Redis 限流路径激活） |
| 执行命令 | 循环 `curl -w %{http_code}`（容器外）、busybox `wget -S`（容器内）、`go test` httptest 单测探针 |

## 源码层结论（ee8ad9085，静态核实）

1. **全局 Redis 限流 500/min 硬编码、生产路径无 env**：`internal/bootstrap/app.go:1497`
   `middleware.NewRedisRateLimiter(redisClient, 500, time.Minute)`。`RATE_LIMIT` 环境变量只在
   `router/router.go:355`（未配置 Redis 的内存分支）被读取，Redis 部署路径完全不生效。
   算法为滑动窗口，**同 IP 全部路由共享一个窗口**，判定 `currentCount >= 500`（达到 500 即拒绝）。
2. **Redis 运行时故障回退 10/min 硬编码**：`router/router.go:335`。
3. **登录限流 10/min/IP、鉴权之前无条件计数**：`middleware/rate_limiter.go`，ulule/limiter v3.11.2
   内存 store（多副本部署限额为每副本各自一份）。中间件 `Peek→Get`（先查后计）叠加库的
   `reached = count > limit` 严格大于语义 ⇒ **有效预算为 11 次/60 秒/IP，第 12 次请求返回 429**——
   成功与失败登录同样计数（实测证实）。注释声称「10 attempts per minute」，实际放行 11 次，
   语义存在 ±1 偏差，修复时需一并确认产品口径。
4. 登录限流接线自 `df2bcd81e`（2026-08-04）存在，三代核查对象（旧 HEAD、cd07a3faa、ee8ad9085）参数一致；
   middleware 仅一个包路径（`itsm-backend/middleware`），无 build-tag 替身，Dockerfile.prod 主二进制无 tags。
5. `RateLimitCode=4290` 经 `common/response.go` `statusForCode` 映射为真实 HTTP 429，
   响应体含 `retryAfterSeconds` 并设 `Retry-After` 头。

## 运行时层结论（全部实测）

- **mainline 镜像（ee8ad9085 新构建）登录限流生效**：14 连发失败登录 → `401×11, 429×3`（第 12 发起阻断），
  响应体 `{"code":4290,"message":"登录请求过于频繁，请稍后再试","data":{"retryAfterSeconds":59}}`。
- **成功登录同样计数**：窗口重置后 12 连发成功登录（admin）→ `200×11`，第 12 发 `429/4290`。
- **全局 Redis 500/min 生效且同 IP 共享窗口**：紧接登录测试后连发 `GET /api/v1/health`，
  首个 429 出现在第 489 发 = 此前 12 个登录请求 + 488 个 GET = 窗口计数恰达 500（`>=` 语义吻合）。
- **单测探针**（httptest 隔离，12 连发）：`[200×11, 429×1]`，与运行时逐字一致。
- **v112accept 旧镜像行为与 mainline 一致**：r1 版观察到的「11 连发全放行」是阈值误判（11 < 12），
  **构建溯源候选缺陷撤回**，两代镜像限流行为无差异。

## E2E 429 根因映射（G1 结论）

Playwright 各 worker 共享来源 IP，任一 分钟内：登录类请求 >11 次（每用例 HttpOnly cookie 会话重建都会登录）
或 全部 API 请求合计 >500 次，即触发 429。修复方向（env 可配置化）由 G1 修复 PR 承接；默认值不建议放宽，
E2E 应改为复用会话/降低登录频次 + 修复 PR 提供的 env 调额能力（验收环境专用值）。

## 未验证层级

- 多副本部署下登录限额按副本放大的真实行为未测。
- Redis 故障时回退 10/min 路径未实测（需故障注入）。
- `Retry-After` 头与响应体数值的一致性仅抽样核对。
