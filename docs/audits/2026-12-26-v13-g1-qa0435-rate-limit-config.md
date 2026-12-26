# V13.1 G1 · QA-0435 限流可配置化实现与生产镜像验收记录

- **日期**:2026-12-26
- **执行会话**:`claude-v131-qa0435-20261226`(账本认领:限流相关源码/compose/env 文档/质量台账与矩阵)
- **问题域**:QA-0435 限流可配置化(V13.1 章程单域;G1 阻断项之一)
- **基准**:`origin/main@017ca93f1`;分支 `fix/v131-rate-limit-config`(修复提交 rebase 前 `72c05a3554`、后 `8ac699069`,两树后端代码零差异,差异仅 #436 质量文档)

## Phase 0 主干与并行治理

- 开工核对:origin/main SHA、#433/#435/#436 状态。章程授权下合并了 CI 全绿的 #433(章程+G1 证据)、#435(QA-0446 审批 fail-closed)、#436(QA-0434 G0 验收文档,等 Build 完成后合并)。
- QA-0435 认领归属:共享板裁决归本窗口实现(他窗口交叉评审);`.worktrees/g1-rate-limit-config` 已被并行会话改作 QA-0446 使用,本轮使用独立隔离树 `/private/tmp/itsm-v130-ratelimit`(QA-0434 轮同树延续),未新建 worktree。
- 复用既有证据:本窗口 QA-0434 轮的限流复现报告(`reports/v130-ratelimit/`,基线镜像 520 连发 500×200+20×429)与其他窗口的 G1 运行时证据 r2(有效登录预算 11 次、全局 ≥ 语义)。

## Phase 1 限流机制审计(代码级,非仅观测)

| 审计项 | 结论(代码位置为证) |
|:--|:--|
| 登录限流 | `middleware/rate_limiter.go`:ulule v3.11.2 memory store,先 Peek 后 Get |
| 有效预算公式 | `drivers/store/common/context.go`:`reached = !(count <= limit)` 即 `count > limit`;第 k 次 Peek 看 k-1 → **预算 = limit+1 = 11 次/min/IP**(实测 11×401+1×429 精确吻合;"10 attempts"注释存在 ±1 偏差,已如实修正注释,不擅改行为) |
| 全局限流 | 自研 `middleware/rate_limiter_redis.go` 滑窗(ZSet):`currentCount >= limit` → **预算恰 = limit = 500 次/min/IP**(520 连发实测 500×200+20×429) |
| 限流键维度 | 全局=客户端 IP(`ratelimit:<ip>`);登录=客户端 IP×端点(每个挂 `LoginRateLimiter()` 的路由独立 memory store,共 6 处:login/register/forgot/reset/validate-reset/sso);无用户/租户/路由维度 |
| Redis vs 内存 | Redis 已配置 → 分布式滑窗;未配置或 Redis 故障 → 进程内存限流器;**同名 `RATE_LIMIT` env 仅内存路径读取,Redis 路径硬编码 500**(本缺陷核心) |
| 可信代理 | `internal/bootstrap/app.go:1456-1478`:默认回环+RFC1918 全段,`TRUSTED_PROXIES` 追加;gin 仅信任来自可信 peer 的 XFF |
| 429 契约 | HTTP 429 + 业务码 `RateLimitCode=4290`(common/response.go:36,83);登录命中额外带 `Retry-After` 头与 `retryAfterSeconds` 字段 |
| 多实例一致性 | Redis 路径共享窗口(键同);内存回退为每实例独立(契约见 §2) |
| E2E 策略 | `auth-utils.ts` 每用例 `clearCookies`+重新登录;`harness.ts` 已有 storageState 复用设施但主规格未使用;Playwright workers 未显式配置(默认并发) → 同 IP 高频登录被误限 |

## Phase 2 最小实现

- `middleware/rate_limit_config.go`(新):`RATE_LIMIT`(全局,默认 500)/`LOGIN_RATE_LIMIT`(登录,默认 10)统一经 `RateLimitFromEnv` 解析——未设置回落默认;**非法(非整数/≤0/超护栏 100 万)启动期显式失败**(app.go 路径 `sugar.Fatalw`,router 内存路径 panic,均 fail-fast,禁止静默回落)。窗口固定 1 分钟(`middleware.RateLimitWindow`),配置仅启动期读取。
- `middleware/rate_limit_middleware.go`(新):`RedisRateLimitMiddlewareWithFallback` —— Redis 故障切每实例 10/min 严格内存回退(fail-closed),告警回调透传结构化日志。
- `docker-compose.e2e.yml`:一次性栈 `E2E_RATE_LIMIT=3000`/`E2E_LOGIN_RATE_LIMIT=120`(可覆盖;非关闭限流)。
- `docker-compose.prod.yml`:透传 `RATE_LIMIT`/`LOGIN_RATE_LIMIT`(留空=默认)。
- `deploy/.env.saas.example`:两条 env + `TRUSTED_PROXIES` 文档化。
- changelog 分片 `cl-20261226-26369bcf.yaml`(Fixed/platform/QA-0435)。
- **零变更面**:无 schema/迁移/路由/权限码/API 契约/前端改动;生产默认行为逐字节一致(S1 镜像级对照证明)。

## Phase 3 红绿与反向验证

- **红**:`TestLoginRateLimiterEnvOverrideBudget` 对修复前代码精确红(LOGIN_RATE_LIMIT=2 下 5×200,env 被忽略)。
- **绿**:middleware 全量套件、`TestRateLimitFromEnv` 10 子例、预算/隔离/恢复(秒级窗口注入,无长 sleep)、回退 4 例、router 包、internal/layering、build/vet 全绿。
- **反向**:镜像层 S1(默认配置与历史逐字节一致)即"摘掉修复"对照——env 生效是唯一变量;S5 非法配置 fail-fast 为负向判据。
- **NOT_RUN**:E2E 会话复用(未实现,属 harness 长期方案);Redis 路径的确定性时钟单测(miniredis 未引入,以镜像层真实 Redis 多实例场景 S7 覆盖)。

## Phase 4 真实生产镜像验收

- 栈:compose 项目 `itsm-v131-rl`(127.0.0.1:55522 PG / 56522 Redis / 18081 API / 13082 前端;与其他会话栈零交叉);PG17(pgvector)+ Redis7;空卷 `itsm-init`(ITSM_BOOTSTRAP_ONLY+AUTO_MIGRATE+AUTO_SEED)。
- 镜像:`itsm-backend:v131qa0435-72c05a3554`(ID `74d746a4f10c`,`scripts/build-images.sh` 构建);前端复用本机既有真实镜像 `itsm-frontend:main-qa0437-78662988`(前端代码与本修复无关,如实记录)。
- 九场景 + 浏览器黄金路径结果见测试矩阵「QA-0435」节(全 PASS;E2E 会话复用 NOT_RUN)。
- 验收脚本自身的缺陷(共享窗口记账/`--rm` 丢日志/uniq 锚点)导致的中间 FAIL 已如实留档(verdicts.jsonl 完整保留两轮),修正的是脚本不是产品。

## Phase 5 证据链

| 证据 | 位置 |
|:--|:--|
| verdicts(两轮全量) | `docs/audits/run-manifests/qa0435-verdicts.jsonl` |
| S1-S8 原始输出 | `docs/audits/run-manifests/qa0435-s*.txt/json`(仓库零 .log 惯例,故以 .txt 入库) |
| 单元与镜像审计 | 本文档 + `docs/quality/test-coverage-matrix.md` QA-0435 节 |
| 临时目录留档 | `/private/tmp/itsm-v130-ratelimit/reports/v131-qa0435/`(pw trace 等) |

## Close

- QA-0435 台账状态 **CLOSED_VERIFIED**(随本 PR 合并生效:实现+测试+镜像验收+证据归档四项齐备)。
- 本轮零新增缺陷立案;三条跟进项见台账「未闭合/跟进」。
- 资源回收:验收栈 `docker compose -p itsm-v131-rl down -v`(见交付记录);隔离树与镜像保留供复核。

## 结果汇总

| 层 | 结果 |
|:--|:--:|
| 单元(含修复前精确红) | 全绿 |
| 生产镜像九场景 | 全 PASS |
| 浏览器黄金路径 | 8/8 PASS |
| 默认行为与历史一致性 | 逐字节一致(S1) |
