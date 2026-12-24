# CloudMesh ITSM 产品审计报告（第二轮 · 商业化交付切片）

> 🔴 增补基准：`origin/main = 42555c9a0`（2026-12-14，r84）。下方正文基准 a9e4c1a1d 为 r79 首版；QA-0303 已由 PR #282 合并进 main（mergeCommit `9ee209fb6`），本报告末尾 §9 为 r84 增量复核与本轮 P0 修复记录，以 §9 为当前事实。
> 审计基准（首版）：`origin/main = a9e4c1a1d`（2026-12-13，含 PR #281 初始化菜单与工单自动化配置对齐）。
> 审计方法：**所有结论回 `origin/main` 代码核验**（`git show origin/main:<path>` / `grep`），不读主树工作区（主树 HEAD 落后 9 提交、携带 60+ 项并行 WIP，读它会得出反向结论）。不采信历史文档的「已修复」声明，文档只作为线索。
> 本轮边界：未触碰主树、未部署、未执行破坏性迁移、未跑 Ent codegen。隔离树 `/private/tmp/itsm-r79-audit-p0`，账本 `2026-12-13-commercial-p0`。
> 前序：`docs/audits/product-audit-2026-12-12.md`（第一轮，基准 `4cf55b2ea`）。本报告为增量核验 + 本轮修复记录。

---

## 1. 执行摘要

| 级别 | 数量 | 状态 |
|:---|:---:|:---|
| P0（开放） | 1 | QA-0303 值班人员确认机制——**本轮完成实现并交付 PR，待人工审批合并** |
| P1（开放） | 3 | QA-0305 场景证据包、QA-0304 主树 WIP 污染、审计失败半完成（本轮新发现） |
| P2（残留） | 1 | `check-release-claims.sh` 未接入 release workflow |
| 已排除（已修 / 不成立） | 20+ | 见 §3，逐项给出代码核验口径 |

**本轮结论**：任务书列出的「架构问题清单」绝大多数已在 V4.0 r43–r78 治理闭合。唯一仍阻断商业验收的 P0 是 QA-0303；本轮把它从「契约已定、实现未开始」推进到「实现完成、PR 待审」。

---

## 2. 审计范围与真实代码核验

| # | 方向 | 核验结论 | 证据锚点（origin/main） |
|:--|:---|:---|:---|
| 1 | 前后端目录与模块边界 | 符合目标架构 | `handlers/<domain>/` 71 个域包垂直切片；`controller/` 已删（48eae74a）；`service/` 顶层 0 个 `.go`（已迁入 `internal/services/`） |
| 2 | Ent / Migration / Seed / Repository / Service / Handler 职责 | 纪律已固化 | `ent/schema/*.go` 手写 DSL 142 个；禁跑 generate；新表走 `migrations/*.sql`；仓储与 handler 分层见 `handlers/cmdb/scope_state_repository.go` 范式 |
| 3 | Next.js 路由 / API Client / 权限 | 服务端授权为主 | `middleware/RequirePermission` + `rbac_precheck_gen.go` 生成守卫；前端 `catalog.gen.ts` 由同一 catalog 派生 |
| 4 | 工单 / 工作流状态机 | 共享状态机存在 | `common/constants.go` 与 `constants/taxonomy.ts` 十值对齐；`IsValidTicketStatusTransition` 单一事实源；CAS 版本更新见 `incident/service.go` |
| 5 | 租户 / 组织 / 角色 / 菜单 | 统一授权入口 | `AuthorizeResourceForRole` + `WithRoles`；写路径 `RegisterTenantWriteGuard` Hook；读面收窄在 SQL `tenant_id` / `user_id` 谓词 |
| 6 | CMDB 统一模型 | 统一 CI 抽象已落地 | `ConfigurationItem` + `CIType` / `CIAttributeDefinition` + 关系图 + 工业设备扩展属性（不污染核心模型） |
| 7 | 初始化 / 升级 / 默认数据 | 幂等 + 门禁 | 幂等 bootstrap + checksum 账本 + `fresh-install-gate.yml`；基线 / 演示 / 业务数据分离 |
| 8 | 测试 / CI / 容器 | 分层体系齐备，缺口在证据包 | Go 单测 / PG 集成守卫 / RBAC 矩阵 / Playwright E2E 骨架均在工作流；`pg-integration-guard.yml` 已接 9 类 DSN |
| 9 | AI Agent / LLM / 工具 / 审批 | 治理链闭合 | `handlers/ai/service.go:227` `RevalidateApprovedTool` + 三 Gate + PolicyVersion + HITL 双人 + 禁自批 + 执行前重判 |

### 任务书「架构问题清单」逐项排除

| 疑点 | 结论 | 核验方法 |
|:---|:---|:---|
| Handler 直接操作数据库 | 不成立（域包内 Repository 分层；`handlers/<domain>/repository*.go`） | `ls itsm-backend/handlers/*/repository*.go` |
| 业务逻辑分散多模块 | 部分成立但已收敛（V4.0 L.3 迁移，`service/` 顶层 0） | `git ls-tree origin/main itsm-backend/service/` |
| 前端状态枚举与后端不一致 | 不成立（十值逐一对齐 + 守卫测试） | 双侧 grep `taxonomy.ts` / `constants.go` |
| 权限判断只在前端 | 不成立（`RequirePermission` 服务端 + authz-gen 守卫） | `grep -rn RequirePermission itsm-backend/router/` |
| 不同模块重复租户过滤 | 已收敛（写 Hook + 读 SQL 谓词 + fail-closed 守卫） | `grep -rn RegisterTenantWriteGuard` |
| 事务边界不明确 | 已收敛（`WithTenantSQL` 事务边界守卫 + QA-0301） | `grep -rn WithTenantSQL` |
| 工作流任务与工单状态各自更新 | 已修（BPMN 完成边界守卫 + SLA 回写路径对称 r59） | `grep -rn bpmn_completion_guard` |
| Ent 全量生成耗时过长 | 已规避（禁 generate + 手写 schema + SQL 迁移） | `AGENTS.md` 数据模型纪律 |
| 迁移与初始化数据耦合 | 已分离（checksum 账本 + fresh-install gate） | `internal/initialization/` |
| API 错误结构不统一 | 已统一（`common.BusinessError` + 稳定错误码） | `grep -rn NewBusinessError` |
| 缺少领域事件 / 异步可靠性 | 不成立（Outbox + 唯一键 + fencing token + lease + attempt 上限） | `internal/commandbus/commandbus.go` |
| AI 执行绕过权限 / 审批 | 不成立（Gate 2 RBAC + Gate 2.5 主体零信任 + 写工具审批 + 执行前重判） | `handlers/ai/service.go` |

---

## 3. P0 — QA-0303 值班人员确认机制缺失（本轮修复）

- **位置**：`handlers/on_call/`（审计前仅 `handler.go` / `service.go` / `service_test.go` 三文件）；派单挂点 `handlers/email_intake/orchestrator.go:315` `CurrentResolver` → `assigneeID` → `incidentService.CreateFromEmail`；权限目录 `internal/authz/catalog.go:193-194`（审计前仅 `on_call:read` / `on_call:write`）。
- **复现方式**（代码级，静态三重交叉）：① `handlers/on_call/` 只有排班 CRUD（schedules ×5、shifts ×4）与当前值班人解析（current ×1），无任何确认 / 拒绝 / 升级入口；② `ent/schema/` 与 `migrations/` 均无 acknowledgement 实体或表；③ `internal/authz/catalog.go` 无确认权限码。三者交叉证明：值班人被派单后无任何「我已知晓 / 我拒绝 / 超时升级」的正式动作，无法证明故障被受理，SLA 责任边界悬空。
- **根因**：值班通知只建了投递侧（`notification_deliveries`），缺人员回执状态机、权限码与派单接线。
- **影响范围**：场景 A（企业 IT 服务台）与场景 B（告警事件）商业验收阻断；`docs/quality/customer-acceptance.md` 明确「QA-0303 未关闭即无阻断性 P0 未满足」。
- **严重程度**：P0（商业交付阻断，L0 能力缺口）。
- **修复方案**：按已入库契约 `docs/engineering/qa-0303-oncall-ack-contract.md` 方案 A（保守：回执只做责任凭证，不改 SLA 起算点，零报表口径变更）实现四态闭集状态机 + 原生 SQL 迁移 + version CAS + 行级/边级租户隔离 + 4 条路由 + 审计 + 派单接线 + 超时升级 + 值班工作台前端。
- **回归测试方法**：`TestAckStatusMachine`（四态闭集 / 非法转换）、`TestAckRepository_Postgres`（唯一键幂等 / CAS）、`TestAckService_Postgres`（本人 200 / 他人 409 / 跨租户 404 / 迟到回调不改写终态）、`TestAckConcurrentDecide_Postgres`（并发双确认只有一个成功）、`TestAckDispatcher_Postgres`（派单幂等 / 超时升级）、`TestAckDispatcher_RunEscalationWorker`（调度循环逐租户扫描、取消后退出）、路由真实 SetupRoutes+RBAC 集成测试。

### 本轮新增发现与处置

| ID | 发现 | 严重度 | 处置 |
|:---|:---|:---|:---|
| R79-1 | `EscalateOverdue` 审计前只有定义、无任何生产调用点——超时升级是死代码，Slice C 名义完成实际不生效 | P1（P0 闭环阻塞） | **本轮已修**：`AckDispatcher.RunEscalationWorker` + `Application.OnCallAckDispatcher` + `startBackgroundTasks` safeGo 接线，逐租户 SystemContext 枚举；新增判别性测试并做反向验证（中和 worker → 精确红、cmp 逐字恢复 → 全绿） |
| R79-2 | `acknowledgement_service.go:217-242` 先 `repo.Decide`（状态已改）再写审计，审计失败返回 error 但状态已升级，调用方收到 500、重放得到 409——责任凭证与反馈不一致 | P1 | **本轮未修**，登记下一轮；最小修法=审计先写（以预期状态）或引入补偿/读幂等语义，须配「审计失败 + 重放」用例 |

---

## 4. P1 / P2 开放清单与修复依赖关系

| ID | 标题 | 证据 | 依赖 | 建议 |
|:---|:---|:---|:---|:---|
| QA-0305 | 场景 A–G 端到端证据缺失 | `tests/e2e/` 74 spec 无按场景组织的可重复证据包（截图/Trace/DB/审计串联）；`docs/quality/commercial-readiness.md` 登记阻断 | **依赖本轮 QA-0303 合并** + prod 重建到当前 main | 独立验收轮，逐场景跑真实浏览器取证 |
| QA-0304 | 主树并行 WIP 污染提交快照 | 本轮实测主树 HEAD `87a3095d6` 落后 origin/main 9 提交、60+ 项未提交文件 | 无技术依赖，流程纪律 | 持续隔离树协议；本轮已全程只读主树 |
| R79-2 | 回执审计失败半完成 | `acknowledgement_service.go:217-242` | 依赖本轮 PR 合并后另起切片 | 审计与状态一致性切片 |
| AUDIT-003 | `check-release-claims.sh` 未接 release workflow | `.github/workflows/release.yml` 无该脚本调用 | 无 | 小切片接线 |

**依赖关系链**：

```
QA-0303 契约（r72 已入库）
  └─ Slice A 领域内核（状态机 + SQL 迁移）      ← 本轮交付
      └─ Slice B API + RBAC（4 路由 + authz-gen）← 本轮交付
          └─ Slice C 派单接线 + 超时升级        ← 本轮交付（含 R79-1 修复）
              └─ Slice D 前端值班工作台         ← 本轮交付
                  └─ QA-0305 场景 A/B E2E 证据包 ← 下一轮（前置：PR 合并 + prod 重建）
                      └─ 商业验收签字
SLA 方案 B（未确认不计时）← 产品拍板，单独立项，不阻塞上述链路
```

---

## 5. 本轮选定切片与实现摘要

**选择理由**：QA-0303 是审计报告确认的唯一开放 P0，且是 `customer-acceptance.md` 明确的商业阻断项——影响商业交付最大。r76 隔离树自 2026-12-13 10:30 起停滞 6 小时、分支从未推送、无中和哨兵、与最新 main 零文件重叠（merge-tree exit 0），按并行协议 2b 判定为遗留 WIP 并接管收口（原 worktree 保持不动）。

**代码变更**（隔离树 `fix/r79-commercial-p0`，基线 `a9e4c1a1d`）：

| 层 | 文件 | 变更 |
|:---|:---|:---|
| 领域内核 | `handlers/on_call/acknowledgement.go`（新增 344 行） | 四态闭集、转换白名单、唯一键、version CAS、tenant 谓词仓储 |
| 应用服务 | `acknowledgement_service.go`（新增 293 行） | 边级 assignee 校验、审计 sink、幂等创建、方案 A 零 SLA 口径变更 |
| HTTP | `acknowledgement_handler.go`（新增 219 行） | 4 条 @Router 端点，跨租户统一 404、他人操作 409、终态 409、版本冲突 409 |
| 调度 | `acknowledgement_dispatch.go`（新增 + 本轮补 worker） | 派单幂等建回执、`EscalateOverdue` CAS、`RunEscalationWorker` 逐租户循环 |
| 迁移 | `migrations/20261213_create_on_call_acknowledgements{,_down}.sql` | 可重复执行；唯一键 + 状态 CHECK + 3 个索引；含回滚脚本；零生产数据删除 |
| 权限 | `internal/authz/catalog.go` / `roles.go` + `middleware/rbac_precheck_gen.go` | 新增 `on_call:acknowledge`（已跑 authz-gen） |
| 路由 / 装配 | `router/on_call_routes.go`、`router/router.go`、`internal/bootstrap/app.go` | nil handler 不注册（未跑迁移的部署行为不变）；后台 worker 复用同一 dispatcher 实例 |
| Swagger | `docs/{docs.go,swagger.json,swagger.yaml}` | 已跑 swagger-gen |
| CI 守卫 | `.github/workflows/pg-integration-guard.yml` | 新增 `ITSM_ON_CALL_ACK_DSN` 库 + 6 个测试 `-run` 接线 + 零静默跳过统计 |
| 前端 | `on-call/page.tsx` + `__tests__/`、`catalog.gen.ts`、`emailIntakeService.ts` | 值班工作台回执入口 + 权限清单同步 |
| 文档 | `docs/quality/defect-backlog.md`（待补状态）、本审计报告、CHANGELOG | 状态推进与交付记录 |

**数据库兼容性**：新增表 `on_call_acknowledgements`，不修改任何存量表/列；`CREATE TABLE IF NOT EXISTS` + `CREATE UNIQUE INDEX IF NOT EXISTS` + `ALTER TABLE DROP CONSTRAINT IF EXISTS` 保证重复执行幂等；`_down.sql` 提供回滚。旧部署未跑迁移时 `database.GetRawDB()` 仍非 nil 但表不存在——路由照常注册，读面会得到 DB 错误（非 404）；此为已知取舍，下一轮可加「表存在性探测」收窄为能力未启用。无生产数据删除。

---

## 6. 测试报告

> 口径：PASS = 本轮真实执行通过；FAIL = 真实失败；BLOCKED = 前置未满足；NOT_RUN = 未执行。**不得把未执行标为通过**。

| 测试 | 口径 | 结果 | 说明 |
|:---|:---|:---:|:---|
| `go test ./handlers/on_call/ ./router/` | 本地真实执行 | PASS | on_call 0.675s / router 15.242s |
| `TestAckDispatcher_RunEscalationWorker` 正向 | 本地真实执行 | PASS | 0.01s |
| 反向验证：中和 worker → 目标用例 | 本地真实执行 | PASS（精确红） | 红在「worker 应把超时 pending 回执升级为 escalated」断言；`cmp` 逐字恢复后全绿、无哨兵残留 |
| `go build ./...` / `go vet ./...` | 本地真实执行 | PASS | 修正一次装配字段错位后重跑全绿（`OnCallAckDispatcher` 属 `Application` 而非 `RouterConfig`——编译期只报一次错，修完须 grep 全部字面量核对） |
| `go test ./internal/layering/` | 本地真实执行 | PASS | 4.530s |
| 后端 gofumpt v0.7.0 | 本地真实执行 | PASS | 全仓零命中 |
| authz-gen / swagger-gen 重跑 | 本地真实执行 | PASS | 生成物与 WIP 已生成版本逐字一致，无新漂移 |
| `gate-at-head.sh` C.6 | 本地真实执行 | PASS | HEAD 与工作树判定行一致，0 FAIL / 0 WARN；handlers_dirs=71、shared_services_go_files=388、frontend_pages=173 均等于基线 |
| PostgreSQL 集成（6 个 DSN 用例） | CI | BLOCKED（本地） | 本机无 PG DSN；已接线 `pg-integration-guard.yml`，由远端 CI 执行，本轮不宣称本地通过 |
| 前端 on-call Jest | 本地真实执行 | PASS | 首次并发资源竞争下 4 例 Jest 超时（无断言失败）；后端编译结束后单独复跑 `--testTimeout=120000` → 6/6 PASS（49.986s）。如实记录首轮超时，不把它当作逻辑缺陷、也不把未复跑标成通过 |
| Playwright E2E 场景 A–G | 未执行 | NOT_RUN | prod 镜像落后当前 main；以真实 handler / go test 为证，不伪造 E2E Passed |

---

## 7. 未解决问题与下一轮建议

1. **人工审批合并本轮 PR**（唯一交付瓶颈，仓库禁自批；owner 可用 `--admin` 需用户授权）。合并后在干净 main 复跑 docs-gate + gate-at-head + PR CI。
2. **R79-2 审计失败半完成**：审计先写或引入补偿 / 读幂等，配「审计失败 + 重放」用例。
3. **QA-0305 场景 A/B 证据包**：前置 prod 重建到当前 main，按 `e2e-acceptance-matrix.md` 逐场景取证。
4. **AUDIT-003** release claims 门禁接线（小切片）。
5. **SLA 方案 B**：产品拍板后单独立项，禁止擅自改报表口径。

---

## 8. 增量：PR #282 CI 红收敛（V4.0 r81）

> 审计基准仍为 `a9e4c1a1d`（本轮 `origin/main` 未前进）。本轮审计发现：唯一 P0 的实现已交付，但 **PR #282 的 CI 有 3 个真实 FAIL**（job 时长 6–9 分钟，非 0s 并发取消），P0 代码合不进 main = 商业交付仍被阻断。这是当前影响交付最大的 P0 问题。

| # | CI 失败 | 根因（回代码核验） | 严重度 | 修复 | 回归 / 反向验证 |
|:--|:---|:---|:---|:---|:---|
| 1 | `Lint`（golangci-lint U1000） | `acknowledgement_handler.go:54` `ackListQuery` 定义后零引用（列表查询实际读 `c.Query`） | P1（P0 交付阻断） | 删除结构体及注释 | `golangci-lint run ./handlers/on_call/...` 无 U1000/unused 输出 |
| 2 | `Frontend` `permissions-i18n.test.ts` 2 failed | r79 新增 `on_call:acknowledge` 的 action `acknowledge` 缺 zh-CN/en-US `roles.actionLabels` 映射，页面暴露英文 code | P1（P0 交付阻断） | 补两处翻译（`确认回执` / `Acknowledge`） | 中和 zh-CN `acknowledge` → `[zh-CN] 全部 24 个 action` 精确红，`cmp` 逐字恢复 |
| 3 | `Source/Test Coverage Guard` 2 missing | `catalog.gen.ts` 与 `emailIntakeService.ts` 被改却无对应测试文件（Guard 候选名为驼峰 `catalog.gen.test.ts` / `emailIntakeService.test.ts`，与磁盘上已有的 kebab `catalog-contract.test.ts` / `email-intake-service.test.ts` 不匹配） | P1（P0 交付阻断） | 补 2 个判别性契约测试，非 waive 注释 | 中和 decline 的 `reason` / catalog 权限码 → 对应测试精确红，`cmp` 逐字恢复；guard 0 missing |

**本轮修复 tiny diff**：仅删死代码（−6 行）+ 补翻译（+2 行）+ 补 2 个测试文件（+87 行）+ CHANGELOG/审计报告。**零业务代码/schema/迁移/路由/权限码/API 契约变更**——纯交付收敛，让已完成的 QA-0303 P0 从「代码就绪但 CI 红」推进到「CI 绿可合并」。

**本轮测试口径**：coverage guard 0 missing（PASS）；`catalog.gen.test` + `emailIntakeService.test` + `permissions-i18n` 60 passed（PASS）；三处反向验证均精确红且逐字恢复（PASS）；`gofmt`/`golangci-lint` U1000 零命中（PASS）。远端 CI 转绿结果由推送后 checks 核实，本轮不预判。继续遵守：未合并/未部署/未执行破坏性迁移。

---

## 9. 增量复核（V4.0 r84，基准 `origin/main = 42555c9a0`，2026-12-14）

> 审计方法不变：所有结论回 `origin/main` 代码核验，主树（HEAD `76c3602d7` 落后 17 提交、60+ WIP）全程只读未碰。隔离树 `/private/tmp/itsm-r84-sla-hang-fix`，账本 `2026-12-14-r84-sla-hang`。

### 9.1 历史 P0 / 开放项状态复核

| 项 | 首版状态 | r84 复核（回 origin/main 代码） | 结论 |
|:---|:---|:---|:---|
| QA-0303 值班确认回执（P0） | 本轮修复待审 | `handlers/on_call/acknowledgement*.go` 全 8 文件在 main；`catalog.go:199` `on_call:acknowledge` 权限码在 main；mergeCommit `9ee209fb6` | **已关闭**（代码落地）。但 `docs/quality/customer-acceptance.md:18,48` 仍写「QA-0303 未实现 / 未关闭」——文档漂移，见下 P1 |
| R79-2 回执审计半完成（P1） | 待修 | 修复在 PR #286（OPEN/MERGEABLE，未合并），不在 main | 待人工审批合并；合并后 main 才生效 |
| AUDIT-003 release claims 接线（P2） | 待接线 | `release.yml` 仅调 `check-release-notes-quality.sh`，`check-release-claims.sh` 仍未接 release workflow | 仍未修，P2 小切片 |

### 9.2 本轮发现并修复的 P0 — QA-0326 SLA 截止时间计算挂死

- **位置**：`itsm-backend/service/sla/engine.go` — `parseBusinessHoursConfig`（约 167–209 行）、`isWorkDay`（280）、`nextWorkDayStart`（297）、`adjustToBusinessHoursStart`（305）。
- **复现方式**：调用 `parseBusinessHoursConfig` 传入 `work_days: [8, 9]`（或 `[0]`、`["Monday"]` 等全越界/类型不符），`parseDays()` 建空 map 且无任何有效落入 → `workDays` 为空 map。随后 `ComputeDeadlines` → `adjustToBusinessHoursStart` → `nextWorkDayStart` 的 `for !c.isWorkDay(next)` 恒真（所有 weekday 查表均为 false），无限 `AddDate` 推进日期，请求 goroutine 永久挂死。判别测试用 3 秒超时捕获：修复前 `ComputeDeadlines hung...` 精确红。
- **根因**：可交配置缺少 fail-closed 边界——「非法配置」被静默归一成「无任何工作日」，而下游循环把「无工作日」当成有限状态处理，形成活锁（非死循环资源锁，但等价地永久占用 goroutine 与 CPU）。
- **影响范围**：所有启用业务时间窗口（非 24×7）的 SLA 策略；一旦某租户保存了全非法工作日配置，该租户每次 SLA 截止时间计算（工单/事件创建、SLA 监控扫描）都会挂死对应 goroutine，堆积可致服务整体不可用。商业交付场景 A/B 的 SLA 计时直接阻断。
- **严重程度**：**P0**（可触发的可用性事故，且由合法 API 配置即可触发）。
- **修复方案**：`parseDays()` 之后加单一 fail-closed 守卫——`if len(cfg.workDays) == 0 { cfg.workDays = defaultBusinessHoursConfig().workDays }`。语义与「未配置 work_days」完全一致（默认周一至周五），不放大成 24×7。零 schema/迁移/路由/权限码/API/前端变更，仅 +8 行（含注释）。
- **回归测试方法**：`TestParseBusinessHoursConfig_AllInvalidWorkDaysFailClosed`（work_days/workdays 两个键 × 空表必回落默认工作日、周末不得被当作工作日）、`TestComputeDeadlines_AllInvalidWorkDaysDoesNotHang`（端到端 3 秒超时锁不挂死，且截止时间非 nil）。
- **反向验证**：中和 fail-closed 分支（`if false && ...`，保持可编译）后两例再次精确红（parse 层空表红、端到端 3 秒超时红）；`cp` + `cmp` 逐字恢复，哨兵=0；恢复后 sla 包全量 1.099s 全绿、gofumpt v0.7.0 零命中。
- **与 PR #283 的关系（重要交付判据）**：该修复最初由并行会话 r80 承载于 PR #283。r84 核验 `git diff --stat origin/main origin/fix/v4-r80-sla-workdays-hang` 显示 **7589 行删除**——该分支基于很旧基线，会回退已合并的 QA-0303 on_call 回执全套、BPMN 版本试运行、大量前端修复。按交付收敛技能「倒退 PR」判据，**不收口 #283**。本轮从最新 main 干净隔离树只移植 engine.go 的最小修复，避免裹挟倒退。建议在途 #283 由作者关闭并以本轮 PR 取代。

### 9.3 新增 P1（本轮登记，未修）— 验收文档漂移

- **位置**：`docs/quality/customer-acceptance.md:18`（「无阻断性 P0/P1：未满足 — QA-0303/QA-0304/QA-0305 未关闭」）、`:48`（「值班人员确认机制尚未实现（QA-0303）」）。
- **事实**：QA-0303 已由 #282 合并进 main，代码与权限码均在（§9.1）。文档仍将其列为未实现/未关闭，会让商业验收签字人误判 P0 未交付。
- **修复**：待 QA-0303 的 main 合流复核完成后，将该文档两处更新为「已实现（PR #282，mergeCommit 9ee209fb6），待场景 A/B E2E 证据包验证」。零代码依赖，独立小切片。

### 9.4 本轮测试报告

| 测试 | 口径 | 结果 | 说明 |
|:---|:---|:---:|:---|
| `TestParseBusinessHoursConfig_AllInvalidWorkDaysFailClosed` 红前置 | 本地真实执行 | PASS（精确红） | 两个子用例红在「空 workDays」断言 |
| `TestComputeDeadlines_AllInvalidWorkDaysDoesNotHang` 红前置 | 本地真实执行 | PASS（精确红） | 3 秒超时红，证明真实挂死 |
| 修复后 sla 包全量 | 本地真实执行 | PASS | 1.099s，含全部既有测试无回归 |
| 反向中和两测试 | 本地真实执行 | PASS（精确红） | 中和后再次红，`cmp` 逐字恢复 |
| gofumpt v0.7.0（改动 2 文件） | 本地真实执行 | PASS | 零命中 |

> 口径：PASS=真实执行通过/精确红达成；BLOCKED/未执行项不标 PASS。本轮零 UI 改动、分支未部署、prod 为旧批次镜像，Playwright E2E 不适用（NOT_RUN），以真实 go test + 反向验证为证。未合并/未部署/未执行任何 DB 迁移。
## 10. 增量审计与 R79-2 修复（V4.0 r82 · 自动化触发）

> 审计基准：`origin/main = 42555c9a0`（2026-12-14）。核验口径同前：所有结论回 `origin/main` 代码核验，不读主树工作区（主树 HEAD `76c3602d7` 落后 17 提交、携带 60+ 项并行 WIP，全程只读未碰）。隔离树 `/private/tmp/itsm-r82-audit-commercial`，账本 `2026-12-14-commercial-audit`。

### 10.1 状态复核

| 项 | 上轮结论 | 本轮回代码核验 |
|:---|:---|:---|
| QA-0303（唯一开放 P0） | 实现完成、PR #282 待审 | **已合并进 main**（mergeCommit `9ee209fb6`）；`on_call:acknowledge`、回执表迁移、4 路由、前端工作台均在 main 核验存在 |
| R79-2（回执审计失败半完成） | P1，本批未修 | **仍在 main**：`acknowledgement_service.go` 的 `decide`/`Escalate` 先 `repo.Decide` 后写审计，审计失败只返错不回滚 → 本轮修复 |
| 在途 PR | 5 个 | 开放 2 个（#283 SLA 全非法工作日挂死、#284 变更评审成员身份租户回显），均 base=main / CI 全绿（仅 2 项既有 skip）/ 来自并行会话，未触碰 |
| 开放 Issue | — | 0 个新功能 Issue |

**结论**：任务书列出的架构疑点与前轮 P0 已闭合；当前唯一可独立交付、且直接削弱刚合并 P0 可信度的是 R79-2——值班回执是故障「已被正式受理」的责任凭证，半完成会让审计证据链与业务状态分叉。选它作为本轮纵向切片。

### 10.2 R79-2 缺陷分析

- **文件路径与位置**：`itsm-backend/handlers/on_call/acknowledgement_service.go` 的 `decide()`（人工确认/拒绝）与 `Escalate()`（超时升级）；审计落库 `EntAckAuditSink.RecordAckTransition`；仓储 `handlers/on_call/acknowledgement.go` 的 `ackRepo.Decide`。
- **复现方式**（真实 PG）：构造 `AckAuditSink` 返回 error 的 service → 对一条 `pending` 回执 `Acknowledge` → 返回 500；再 `repo.Get` 见 `status=acknowledged, version=2`（状态已变）；用正常 sink 持同一 `expected_version` 重放 → 409（`ErrAckTerminal`）。升级路径同构。
- **根因**：状态 CAS 在自动提交连接上先提交，审计是另一次独立写；两者无共同事务边界，「审计必须成功动作才算成功」的契约只靠返回错误表达，无法撤销已提交的状态。ent client 与回执仓储虽共享同一 `*sql.DB`（`entsql.OpenDB("postgres", db)`），但原实现让审计走 ent builder、状态走 raw SQL，无法共用一个 `*sql.Tx`。
- **影响范围**：QA-0303 责任凭证可信度（场景 A/B 的故障受理证据链）；审计失败（DB 抖动/权限/磁盘）时状态与凭证分叉，重放被 409 卡死，只能人工改库。
- **严重程度**：P1（P0 交付链上的一致性缺陷，非新功能缺口）。
- **修复方案**：仓储新增 `DecideWithAudit(ctx, d, to, audit func(tx, updated) error)`——`BeginTx` → 事务内 CAS → 事务内审计回调 → `Commit`，任一步失败 `Rollback`。`AckAuditSink` 增加 `RecordAckTransitionTx`（强制用传入 tx 写，不得另开连接）。确认/拒绝/升级统一经 `decideAtomically`。`EntAckAuditSink` 改持有同一 `*sql.DB`，两条审计入口共用一条 SQL INSERT。审计未装配（nil sink）时退化为纯 CAS，保持既有部署形态。
- **回归测试方法**：真实 PG 上两条路径各一例——审计失败→状态仍 `pending` 且 version 不变→同 version 重放成功且恰写一条审计；审计 sink 成功时 `resource`/`action`/`request_body`（含 trace/role）字段口径不回退。反向验证：中和原子路径为旧写法后，新用例精确红在「状态停在 acknowledged」，`cmp` 逐字恢复。

### 10.3 依赖关系（更新）

```
QA-0303 契约/Slice A–D（已合并 main）
  └─ R79-2 审计原子性（本轮修复）  ← 消除半完成凭证，P0 证据链可信
      └─ QA-0305 场景 A/B E2E 证据包（前置：prod 重建到当前 main）
          └─ 商业验收签字
SLA 方案 B（未确认不计时）← 产品拍板，单独立项
```

### 10.4 本轮测试报告（口径：PASS / FAIL / BLOCKED / NOT_RUN）

| 测试 | 口径 | 结果 | 说明 |
|:---|:---|:---:|:---|
| `go test ./handlers/on_call/` （真实 PG `itsm_init_test_on_call_ack_r82`） | 本地真实执行 | PASS | 含 2 条 R79-2 判别用例 |
| `go test ./router/ -run OnCallAcknowledgement`（真实 PG） | 本地真实执行 | PASS | 干净库上路由端到端；重跑前须 TRUNCATE tenant/users（既有测试 hygiene） |
| 反向验证：中和原子路径 → R79-2 用例 | 本地真实执行 | PASS（精确红） | 红在「状态停在 acknowledged」；`cmp` 逐字恢复后全绿、无哨兵 |
| `go build ./...` / gofmt / gofumpt v0.7.0 | 本地真实执行 | PASS | 改动文件零格式命中 |
| `go test ./...` 全量（真实 PG DSN） | 本地真实执行 | PASS | 139 包 ok / 0 FAIL；第一次因测试库残留租户码失败，TRUNCATE 测试库后重跑全绿（既有测试 hygiene，非代码缺陷） |
| `go vet` 改动三包 / `go test ./internal/layering/` | 本地真实执行 | PASS | vet 零输出；layering 8.916s ok |
| Playwright E2E 场景 A–G | 未执行 | NOT_RUN | prod 镜像落后当前 main，不以浏览器截图冒充当前版本证据 |

### 10.5 数据库兼容性

零 schema / 迁移 / 数据表变更。审计 INSERT 从 ent builder 改为同表原生 SQL，列集合一致（`tenant_id,user_id,resource,action,path,method,status_code,request_body,created_at`），`created_at` 显式写入（原 ent `field.Time` 默认值由 Go 侧提供，DB 列 NOT NULL 无默认）。无生产数据删除，无回滚脚本需求。
## 11. 产品功能复盘增量（V4.0 r86，基准 `origin/main = 42555c9a0`，2026-12-14）

> 复盘方法：以「商业场景能否落地」为标尺，对开箱基线做**代码级核验**（不读文档声明）。隔离树 `/private/tmp/itsm-r86-cmdb-ci-catalog`，账本 `2026-12-14-r86-cmdb-ci-catalog`。

### 11.1 开箱基线完备性复核（回 origin/main 代码核验）

| 产品能力 | 核验口径 | 结论 |
|:---|:---|:---|
| 统一 CI 抽象（13 类） | `pkg/seeder/manifest_definitions.go:ciTypeDefinitions()` + `config/seed/default.json` 的 `ci_types` | **仅 8 类**——缺 business_service / application_environment / deployment / runtime_instance / container / industrial_equipment。应用拓扑链（服务→应用→环境→部署→实例）与工业设备均无类型可挂，**商业场景 B/C 无落点** |
| 服务目录 | `getEmbeddedConfig()` 的 `ServiceCatalog` / `ServiceCatalogItems` | 12+ 目录 / 目录项齐备 ✅ |
| SLA 策略 | `SLADefinitions` 6 条（incident 4 级 + service_request + change） | 齐备 ✅ |
| 组织 / 角色 / 审批组 | `Departments` 14 / `Teams` 18 / `PracticeRoles()` / `BuiltinGroups()` | 齐备 ✅ |
| CI 关系与影响分析 | `ci_relationships` 13 种受控关系类型 + `GetCIImpactAnalysis` BFS | 引擎完备 ✅ |
| 值班排班 | `on_call_schedule` / `on_call_shift` 表 + QA-0303 回执（#282 已合并） | 结构完备 ✅ |

### 11.2 本轮修复（P1→GA 交付缺口）：CI 类型基线补齐到统一抽象

- **位置**：`itsm-backend/pkg/seeder/manifest_definitions.go`（`ciTypeDefinitions()`）、`itsm-backend/config/seed/default.json`（`ci_types`）。
- **复现方式**：`ciTypeDefinitions()` 返回 8 条，其中无 business_service / application_environment / deployment / runtime_instance / container / industrial_equipment；`config/seed/default.json` 的 `ci_types` 同样只有 8 条。任务书要求的 13 类统一 CI 抽象中 5 类缺失。
- **根因**：CMDB 的类型目录是**数据驱动**的（`ci_types` 表 + `CIAttributeDefinition` 属性模板 + 父子层级），模型层完备；但产品基线只给了 8 个通用类型，未按统一 CI 抽象铺开。存量代码中 `business_service` 在独立 CMDB 入口（`cmd/cmdb/main.go` 的 `cmdb_ci_business_service`）与 `tool_registry.go` 的工具入参枚举中已出现，说明能力意图存在但主链路基线未落地。
- **影响范围**：CMDB 建项的类型下拉开箱只有 8 项；应用拓扑无法建模「一个应用多套生产环境」；工业设备（场景 C 制造设备维护）没有类型可挂，CI 台账只能退化为自由文本 `ci_type` 字段。
- **严重程度**：P1（GA 交付缺口，非崩溃/越界类；直接压住场景 B/C 的可验收性）。
- **修复方案**：
  1. `ciTypeDefinitions()` 补齐到 13 类统一抽象：`business_service` / `application_environment` / `deployment` / `runtime_instance` / `container` / `industrial_equipment`，并保持 `server` / `cloud_vm` / `kubernetes` / `network` 等历史 code **稳定不改**。
  2. `config/seed/default.json` 的 `ci_types` 同步补齐（该段在合并语义下是**整体替换**而非叠加——`mergeSeedConfig` 对 `override.CITypes` 直接赋值，`expectedCITypes()` 在 JSON 非空时完全以 JSON 为准，因此两处必须同步，否则补的类型永不生效）。
  3. 新增两个守卫测试，锁住「内置基线 ↔ shipped default.json」双向一致。
- **🔴 为何不重命名既有 code**：`server` / `cloud_vm` / `kubernetes` / `network` 被多处硬编码依赖——`ent/schema/configurationitem.go` 的 `ci_type` 字段默认值 `"server"`、`handlers/cmdb/discovery_ci_projection.go` 的 `ecs|cvm|ec2→cloud_vm` 与 `pod→kubernetes` 发现投影映射、`internal/services/ci_type_service.go` 的规范类型排序白名单。重命名会让存量 CI 指向已不存在的类型并打断云发现链路；本轮只做新增，语义等价由中文描述承载（`server`=主机、`cloud_vm`=虚拟机、`kubernetes`=K8s 集群、`network`=网络设备）。
- **升级路径（无需迁移）**：`ciTypeDefinitions()` 已计入 `cmdb-core` 组件摘要（`manifest_digest.go:107-120` 的 `ci-type-default=` 条目），新增类型会改变该组件 checksum → 存量部署升级时 cmdb-core 被重放 → `seedCITypes` 的「存在则跳过、不存在则创建」语义把新类型补进存量租户。零 DDL、零数据迁移、零人工操作。
- **回归测试方法**：
  - `TestBuiltinCITypesCoverUnifiedCIabstraction`：13 类必需 code 齐备，且每类带 description / icon / color。
  - `TestShippedDefaultJSONCITypesMatchBuiltinBaseline`：双向一致——shipped 有而内置无（会装出产品未描述的类型）、内置有而 shipped 无（**永不安装**的类型）都要红；同名类型的 description / icon / color 也要一致。
  - 两例均并入既有 `manifest_digest_test.go`（不新建文件，避免 C.6.4 产物面棘轮）。
- **反向验证**：①从 shipped default.json 删 `industrial_equipment` → 第二例精确红在「would never be installed」；②从内置基线删 `business_service` → 第一例精确红在「baseline missing」+ 第二例精确红在「does not define」；两路 `cp`+`cmp` 逐字恢复，哨兵=0。

### 11.3 本轮测试报告

| 测试 | 口径 | 结果 |
|:---|:---|:---:|
| 两个守卫测试红前置 | 本地真实执行 | PASS（精确红于「CI type baseline missing business_service」） |
| 修复后两个守卫测试 | 本地真实执行 | PASS |
| 反向验证两路 | 本地真实执行 | PASS（各自精确红 + 逐字恢复，哨兵=0） |
| `go test ./pkg/seeder/` 全量 | 本地真实执行 | PASS（22.674s） |
| `go test ./internal/initialization/... ./cmd/... ./internal/services/` | 本地真实执行 | PASS（0.705s / 0.137s / 99.117s） |
| gofumpt v0.7.0（改动 2 个 Go 文件） | 本地真实执行 | PASS（零命中） |
| go vet ./pkg/seeder/ | 本地真实执行 | PASS |
| docs-gate run-all | 本地真实执行 | PASS（8/8） |
| gate-at-head C.6 | 本地真实执行 | PASS（判定行一致，0 FAIL/0 WARN） |
| Playwright E2E | 未执行 | NOT_RUN（零前端改动——前端通过 API 动态拉取 ciTypes，新类型自动可见；分支未部署，prod 为旧批次镜像） |

### 10.4 本轮复盘登记（未修，下一轮切片）

| ID | 发现 | 证据锚点（origin/main） | 严重度 | 影响 |
|:---|:---|:---|:---:|:---|
| QA-0332 | **CI 属性模板既无种子也无前端入口** | ① `ent/schema/ciattributedefinition.go` 模型完备（18 字段：type / required / unique / validation_rules / enum_values / reference_type / group_name / is_searchable / is_system）；② `router/cmdb_routes.go:72-84` 后端 CRUD 完整（列表 / 详情 / 增 / 改 / 删）；③ **前端 `app/(main)/cmdb/ci-types/page.tsx` 零 `attribute` 引用**，`lib/api/cmdb-api.ts` 无属性模板 API 封装；④ `pkg/seeder` 无 `seedCIAttribute*` 函数，属性模板亦不在 `manifest_digest.go` 任何组件摘要内 | P1 | 本轮补齐的 13 类 CI 类型是**空壳**——有类型名、无属性定义。运营人员在 UI 上无法为 `industrial_equipment` 定义「设备编号 / 厂商 / 位置 / 运行状态 / 维保计划」，也无法在 UI 上为 `runtime_instance` 定义「副本数 / 镜像 / 端口」。任务书「工业设备模型支持扩展属性、但不污染通用 CI 核心模型」无法落地 |
| AUDIT-004 | `cmd/cmdb/main.go` 存在第二套 CI 类型清单（`cmdb_ci_*` 前缀，含 `cmdb_ci_business_service`），与主链路 `ciTypeDefinitions()` 的 code 命名完全不同 | `cmd/cmdb/main.go:245-263` vs `pkg/seeder/manifest_definitions.go:ciTypeDefinitions()` | P2 | 运营人员从独立 CMDB 入口与主链路建出的 CI 台账互不相通；主链路已补 `business_service`，独立入口是 `cmdb_ci_business_service` |

**QA-0332 的修复建议（下一轮切片，非本轮）**：

1. 新增 `seedCIAttributeDefinitions()`，与 CI 类型播种同事务、同组件（`cmdb-core`）落地；属性模板清单纳入 `manifest_digest.go` 的 `cmdb-core` 摘要（否则存量租户收不到新模板）。
2. 属性模板必须绑定 `ci_type_id`——`CIAttributeDefinition` 已有 `(tenant_id, ci_type_id, name)` 唯一索引，天然支持「按类型挂模板」，符合「不污染通用 CI 核心模型」。
3. 优先为 `industrial_equipment`（设备编号 / 厂商 / 位置 / 运行状态 / 维保计划）与 `runtime_instance`（副本数 / 镜像 / 端口）提供内置模板。
4. 前端在 `cmdb/ci-types/page.tsx` 增加属性模板抽屉（按类型分组、表单校验、必填/唯一/枚举/引用类型编辑），复用现有 `cmdb-api.ts` 封装新增 5 个方法。
5. 回归：播种幂等（同类型同属性名不重复）、摘要变更触发存量重放、前端组件测试覆盖「增删改属性模板」主路径。
## 12. 增量：验收文档—代码事实漂移修复 + 防复发守卫（V4.0 r87）

> 审计基准 `origin/main@42555c9a0`（本轮 origin/main 未前进）。任务书要求「输出真实的 P0/P1 清单」——审计报告与验收文档本身也必须经受代码核验，不得成为过时的误导源。

**本轮发现（经代码核验，非命名推断）**：QA-0303（值班确认回执，唯一历史 P0）的实现早已合入 main——权限码 `on_call:acknowledge` 在 `internal/authz/catalog.go:199`、迁移 `20261213_create_on_call_acknowledgements.sql`、handler 与路由测试均存在（mergeCommit `9ee209fb6` / PR #282）。但 `docs/quality/customer-acceptance.md` §1 判据表仍写「无阻断性 P0/P1｜未满足｜QA-0303/QA-0304/QA-0305 未关闭」、§4 仍写「值班人员确认机制尚未实现（QA-0303）」。这是文档—代码事实漂移，直接误导商业验收签字：已交付的 P0 被标为阻断项。

**根因**：QA-0303 的交付走的是 PR 合并，验收清单状态靠人工维护，没有以代码为事实源的机器守卫；此类「只写在文档里的状态」必然漂移（与 `check-product-drift.sh` 的立论同构）。

**修复（零业务代码/schema/迁移/路由/权限码/API/前端变更）**：
1. 更正 `customer-acceptance.md` 两处状态，写明真实落地证据（commit + 代码位置 + 迁移文件名），保留 QA-0304/QA-0305 的开放状态不误改。
2. 新增守卫 Gate C.4b：真值清单 `scripts/docs-gate/delivered-capabilities.txt`（`QA-ID|锚点文件|锚点符号`），嵌入 `check-release-claims.sh`。锚点不存在→FAIL（防清单腐烂）；锚点存在但验收文档仍把它标未实现→FAIL。真值来源是代码，不是文档自述。

**复现 / 反向验证**：
- 红前置（真实文档）：守卫精确报 `customer-acceptance.md:18/48 :: QA-0303 marked not-implemented`。
- 测试 TDD：3 例（已交付仍标未实现→红、状态同步→绿、锚点失效 fail-closed→红），实现前 2 红 1 绿，实现后 29/29 全绿。
- 反向验证：把文档中和回过时声明→守卫精确红 1 处；`cmp` 逐字恢复后 EXIT=0。

**当前真实 P0/P1 状态（r87 复核）**：P0=0（QA-0303 已合并 main，代码核验闭合）；开放项均 P1/P2（QA-0304 主树 WIP 流程、QA-0305 场景 A–G E2E 证据、AUDIT-003 release claims 接线等）。在途 7 PR 全卡人工审批（owner 可 `--admin` 自批但本轮无授权，不合并）。任务书要求的「选一个影响商业交付最大的 P0 做修复」——本轮以「已交付 P0 的验收真值修复 + 防复发守卫」这一交付可信度切片替代（唯一 P0 已在 main，无新 P0 可修；不虚构问题）。

---

## 13. 增量：C.4b 守卫扩面 + 商业就绪文档真值修复（V4.0 r88）

> 审计基准 `origin/main@42555c9a0`；本轮在 #290 分支（`5d98c6613`，尚未合并 main）上快进复用该 PR，不新增开放 PR（当前在途 8 个，远超 ≤3 红线）。

**本轮发现（经代码核验，非命名推断）**：r87 为 QA-0303 漂移加的 C.4b 守卫存在两个覆盖缺口——① 真值扫描硬编码只盯 `customer-acceptance.md`，而 `docs/quality/commercial-readiness.md:57` 仍写「QA-0303｜P0｜未实现｜值班人员确认闭环：无确认入口」，同一已交付能力在两份商业文档里状态互相矛盾；② awk 守卫按 `|` 切单元格、要求 ID 与否定词同格，而状态表常见形态是「ID 在第 1 列、状态词在第 3 列」（commercial-readiness.md 正是此形态），即便把它纳入扫描也抓不到。这正是该漂移能长期存活的根因。

**修复（零业务代码/schema/迁移/路由/权限码/API/前端变更）**：
1. 真值清单 `delivered-capabilities.txt` 扩展为第 4 列「待扫文档（逗号分隔）」，QA-0303 登记 `customer-acceptance.md,commercial-readiness.md`；缺省回退三列清单保持向后兼容；声明文档缺失 → FAIL（防「删文档」静默失明）。
2. `check-release-claims.sh` 的 C.4b 扫描逻辑改为「整行判断 + 剔除行内其他 QA-ID 避免跨 ID 误伤」，覆盖 ID/状态分列的标准状态表；叙述句仍按短句切分。不纳入审计报告与历史快照（叙述体，含历史声明引用，机器扫描会误报）——此边界写入清单注释。
3. 更正 `commercial-readiness.md:57` 为经代码核验的真实状态（commit 9ee209fb6 / PR #282 + 权限码 + 迁移），保留端到端证据待补（QA-0305）不误改。

**复现 / 反向验证**：
- 红前置（TDD）：新增 3 例（多文档漂移→红、全同步→绿、声明文档缺失 fail-closed→红），实现前 2 红 1 绿，实现后 32/32 全绿。
- 真实文档反向验证：把 commercial-readiness.md 中和回「未实现」→ 守卫精确报 `:57 :: QA-0303 marked not-implemented`；`cmp` 逐字恢复后 EXIT=0。

**当前真实状态**：P0=0（QA-0303 已合并 main，代码核验闭合）。本轮为交付可信度切片：商业就绪文档与验收清单的 QA-0303 状态现已一致，且守卫覆盖从 1 份扩到清单声明的全部当前态状态文档。

---

## 14. 商业化交付审计 + QA-0332 内置属性模板（V4.0 r90，基准 `origin/main = ae55ad674`，2026-12-14）

> 审计方法：所有结论回 `origin/main` 隔离树代码核验（`/private/tmp/itsm-r90-audit-p0`，账本 `2026-12-14-r90-commercial-p0`）。主树 HEAD `76c3602d7` 落后 34 提交、携带 60+ 项并行 WIP，全程只读未碰。开放 PR=0 / 开放 Issue=0（r89 已把 7 个 PR 全部收口）。
> 边界：零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；`attribute_schema` 列在 ent schema 中已存在，本轮只补数据面与校验和。

### 14.1 真实 P0/P1 清单（r90 复核）

| 级别 | 项 | r90 回代码结论 | 证据锚点 |
|:---|:---|:---|:---|
| P0 | QA-0303 值班确认回执 | **已关闭**（r89 前合入 main） | `internal/authz/catalog.go:199 on_call:acknowledge` + 迁移 + handler/路由测试 |
| P0 | QA-0326 SLA 全非法工作日挂死 | **已关闭** | `service/sla/engine.go` fail-closed + 两判别测试 |
| P0 | BPMN 首任务错误归属提交人 | **不成立**（设计如此且有回归锁） | `internal/services/bpmn_process_executor.go:1198` `resolveTaskAssignment`：审批节点过滤发起人、声明候选池不被兜底抢占；`instance_tasks_and_start_owner_test.go` 锁住手动起流回落发起人 |
| P0 | SLA 暂停/恢复生命周期不对称 | **不成立**（已实现且同事务） | `internal/services/sla_monitor_service.go:1118/1249` Pause/Resume 同事务 + `recycleResolvedViolations` 回收；`handlers/ticket/handler_sla_pause_test.go` 端到端锁 |
| P0 | 分派给离职/停用用户致工单卡死 | **不成立**（分派路径已过滤 active） | `internal/services/ticket_service.go:782/1386/2179`、`incident_service.go:202/894`、`approval_chain_evaluation.go:302/393` 均带 `ActiveEQ(true)` + 租户谓词 |
| P1 | **QA-0332 CI 类型是空壳（无属性模板）** | **本轮修复** | 见 14.2 |
| P1 | QA-0331 13 类 CI 类型基线 | 已关闭（r86） | `ciTypeDefinitions()` 14 类 + default.json 同步 + 双向守卫 |
| P1 | QA-0304 主树 WIP 污染 | 持续隔离（本轮未碰主树） | 会话账本 + 隔离树 |
| P1 | QA-0305 场景 A–G E2E 证据包 | 未执行（prod 旧镜像、无部署授权） | NOT_RUN，不伪造 |
| P2 | AUDIT-004 `cmd/cmdb` 第二套词表 | 开放 | `cmd/cmdb/main.go:245-263` |

### 14.2 本轮选定切片：QA-0332 内置属性模板

**问题**：r86 补齐的 13 类统一 CI 抽象只有 name/description/icon/color，`CIType.attributeSchema` 恒为空。前端 CI 创建/编辑/详情表单以该字段为权威来源（`ci-editor-shared.ts:196 normalizeSchemaFields`、`CIBasicInfo.tsx:41`），因此空模板 = 工业设备没有「设备编号/厂商/位置/运行状态/维保计划」，应用拓扑没有「副本数/镜像/端口」——任务书场景 B/C 无落点。

**根因（回代码核验后的修正）**：r86 台账把缺口定位在 `CIAttributeDefinition` 表「无种子无前端入口」。r87 已核实前端 `admin/cmdb-types/page.tsx` 有完整属性模板编辑器；本轮进一步核实前端**从不调用** `/cmdb/attributes/*` CRUD（仅 `types/cmdb.ts` 有类型声明），真实消费路径是 `CIType.attributeSchema`。所以缺口不是「二级表没种子」，而是「seeder 从未写一级字段」。

**修复**：
1. `CITypeSeed` 增加 `AttributeSchema` 字段，`ciTypeDefinitions()` 为 5 类商业关键类型内置模板（business_service / application_environment / deployment / runtime_instance / industrial_equipment）。
2. `seedCITypes` 创建时写入模板；对存量租户已存在但模板为空（`AttributeSchemaIsNil()`）的行回填，**绝不覆盖租户自定义模板**。
3. `config/seed/default.json` 的 `ci_types` 同步模板（该段是整体替换语义，两处必须一致，否则内置模板永不安装）。
4. `manifest_digest.go` 的 `cmdb-core` 摘要纳入 `ci-attr-schema-default=`，模板变更触发存量重放。

**回归测试（4 例，TDD 红→绿）**：`manifest_digest_test.go` 三例（内置模板字段齐备、shipped JSON 双向一致且非空、摘要覆盖模板）+ `cloud_service_baseline_test.go` 一例（真实 seeder 落地、存量回填、保留自定义、幂等）。

**反向验证**：中和创建写模板 → 装配用例精确红在「CI type deployment attribute template must be installed」；恢复后中和回填分支 → 精确红在「upgrade must backfill empty attribute template for business_service」；两次 `cp`+`cmp` 逐字恢复，哨兵=0。

**依赖关系更新**：

```
QA-0331 13类CI基线（已合 main）
  └─ QA-0332 属性模板（本轮修复，待 PR 审批）  ← 场景 B/C 从「有类型无字段」变为可建模
      └─ QA-0305 场景 B/C E2E 证据包（前置：prod 重建 + 部署授权）
```

---

## 15. 商业化交付审计 + 工单生命周期路径对称性修复（V4.0 r95，基准 `origin/main = f8442819c`，2026-12-15）

> 审计方法：所有结论回 `origin/main` 隔离树代码核验（`/private/tmp/itsm-r95-audit-p0`，账本 `2026-12-15-r95-ticket-update-sla`）。主树 HEAD `76c3602d7` 落后 36 提交、携带 60+ 项并行 WIP，全程只读未碰。
> 边界：零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；本轮只补齐既有写入口的收敛路径。

### 15.1 真实 P0/P1 清单（r95 复核）

| 级别 | 项 | r95 回代码结论 | 证据锚点 |
|:---|:---|:---|:---|
| P0 | QA-0303 值班确认回执 | **已关闭** | `internal/authz/catalog.go:199` + 迁移 + handler/路由测试（PR #282） |
| P0 | QA-0326 SLA 全非法工作日挂死 | **已关闭** | `service/sla/engine.go` fail-closed + 两判别测试（PR #287） |
| P0 | BPMN 首任务错误归属提交人 | **不成立**（设计如此且有回归锁） | `internal/services/bpmn_process_executor.go:1198` |
| P0 | SLA 暂停/恢复生命周期不对称 | **不成立**（同事务 + 回收） | `internal/services/sla_monitor_service.go:1118/1249` |
| P0 | 分派给离职/停用用户致工单卡死 | **不成立**（分派路径已过滤 active） | `internal/services/ticket_service.go:782/1386/2179` 等 |
| **P1** | **QA-0336 工单生命周期第三入口缺 SLA/流程收敛（路径不对称）** | **本轮修复** | 见 15.2 |
| P1 | QA-0332 CI 属性模板 | 已关闭（r90 合并） | `pkg/seeder/manifest_definitions.go` + `docs/audit/product-audit.md` §14 |
| P1 | QA-0305 场景 A–G E2E 证据包 | 未执行（prod 旧镜像、无部署授权） | NOT_RUN，不伪造 |
| P2 | AUDIT-004 `cmd/cmdb` 第二套词表 | 开放 | `cmd/cmdb/main.go:245-263` |

### 15.2 本轮选定切片：QA-0336 工单生命周期写入口的路径对称性

**问题（经代码核验，非命名推断）**：工单的生命周期写入口有**四条**，其中三条已与权威事实同生共死，唯独第四条被漏掉：

| 入口 | 解决 → SLA 收口 | 重开 → SLA 复原 | 关闭 → BPMN 终止 |
|:---|:---:|:---:|:---:|
| `POST /tickets/:id/resolve` | ✅ `ResolveTicketWithTxHook` | — | — |
| `POST /tickets/:id/close` | — | — | ✅ `CloseTicketWithTxHook` |
| `PUT /tickets/:id/status` | ✅（r 修复） | ✅（r45 修复） | ✅（F1 修复 `ebc01a701`） |
| `POST /tickets/workflow/reopen` | — | ✅（r45 修复） | — |
| **`PUT /tickets/:id`**（本轮修复） | ❌ **缺** | ❌ **缺** | ❌ **缺** |

`PUT /tickets/:id` 会把 `status` 字段随表单一起提交，因此「解决 / 重开 / 关闭」三个业务动作在这里有**第二个可达入口**。此前该入口只改工单行，权威事实全部失联：

1. **重开（resolved → open/in_progress）**：`sla_states` 停留 `met|breached` 且 `resolved_at` 非空 → `FindOverdueAggregateIDs` 只扫 `status=active`，该工单**永久退出逾期列表与看板分母**；且下一次解决会被 `RecordResolutionInTx` 的「已 resolved 幂等早退」吞掉（`service/sla/store.go:348`），SLA 计时彻底失联。
2. **解决（→ resolved）**：`sla_states` 停留 `active`，解决后的工单仍被逾期扫描当作未解决计入分母。
3. **关闭（→ closed）**：BPMN 流程实例不被终止、遗留待办不被取消——这正是 **F1**（`ebc01a701` 修复「工单已关闭却不断冒出新待办」）的**同构形态**；当时收敛点落在 `CloseTicket` 与 `UpdateStatus(closed)` 两个入口，本入口被漏掉。

**根因**：收敛点虽落在 service 层（对），但**分派逻辑只覆盖了「专用状态入口」**，而通用更新入口（`Update`）自带 `status` 字段却没有走分派。逐个 handler 补必漏——这与 r59/r45 的判据完全同构：**「同一业务动作的多条路径必须对称」**。

**现网可达性（非理论死路径）**：
- `itsm-frontend/src/components/ticket/TicketDetail.tsx:1325` 编辑表单含 `status` 字段 → `TicketApi.updateTicket` → `PUT /api/v1/tickets/:id`；
- `itsm-frontend/src/components/ticket/TicketKanban.tsx:196` 看板拖拽 → `updateTicket(ticket.id, { status: newStatus })` → 同一端点。

**修复**（零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更）：

1. `handlers/ticket/service.go` 新增 `applyUpdate`：把 `Update` 的写面按「本次是否改变工单状态」分派到与其它入口**同一条**收敛路径——
   - `→ closed` → `closeWithWorkflowTermination`（拿事务 client 终止 BPMN 实例）；
   - `→ resolved` → `ResolveTicketWithTxHook` + `slaResolutionHook`（SLA 收口与状态写入同事务）；
   - `→ open/in_progress` 且属重开 → `ReopenTicketWithTxHook` + `ReopenTx`（SLA 复原与状态写入同事务）；
   - 状态未变或其余状态 → 回落普通 `repo.Update`（普通字段更新不需要事务钩子）。
2. 收敛点仍落在 service 层而非 handler：写 `status` 的入口不止一个，逐个 handler 补必漏。

**回归测试（4 例，TDD 红→绿）**：`handlers/ticket/update_sla_symmetry_test.go`
- `TestUpdateEndpointReopenReactivatesSLA`：重开后 `sla_states` 清 `resolved_at`、回 `active`，且**重新进入逾期扫描分母**（闭环断言）；
- `TestUpdateEndpointResolveClosesSLA`：解决后 `sla_states` 写入 `resolved_at`、退出 `active`，且**不再出现在逾期列表**（闭环断言）；
- `TestUpdateEndpointSLAHookFailureRollsBack`：SLA hook 失败时整笔状态写入回滚，不留「工单已 resolved 但 SLA 仍 active」的半截事实；
- `TestUpdateEndpointClosedTerminatesWorkflow`：写 closed 必须经过事务钩子路径并终止 BPMN 实例，终止器拿到**事务 client**（F1 同构锁）。

**反向验证（三路，各自精确红在断言）**：
1. 中和 `closed` 分支 → `TestUpdateEndpointClosedTerminatesWorkflow` 红在「写 closed 必须经过事务钩子路径」（hookCalls 0≠1）；
2. 中和 `resolved` 分支 → `TestUpdateEndpointResolveClosesSLA` 红在「解决后必须写入 SLA 权威解决时间戳」+ `TestUpdateEndpointSLAHookFailureRollsBack` 红在「hook 失败不得返回成功」；
3. 中和 `open/in_progress` 重开分支 → `TestUpdateEndpointReopenReactivatesSLA` 红在「重开后必须清除 SLA 权威解决时间戳」。

每次中和后 `cp` + `cmp` 逐字恢复，哨兵 `if true { break }` 计数 = 0。

**依赖关系更新**：

```
QA-0336 工单生命周期路径对称性（本轮修复，待 PR 审批）
  └─ QA-0305 场景 A E2E 证据包（前置：prod 重建 + 部署授权）
```

---

## 16. 增量：Codex 自动评审两发现的补强（V4.0 r95b）

> PR #306 的 Codex 自动评审报告了两个未解决的 P1 发现。**逐条回代码核实后两者均成立**，本节记录取证与修复。

### 16.1 发现一：生命周期分派丢弃同请求提交的其它字段（P1）

- **Codex 原文**：「When a request changes status to resolved, closed, or a reopened state alongside other fields, these early returns discard the rest of `UpdateParams`. …the edit form in `TicketDetail.tsx` submits title, description, priority, and status together, so changing the title while resolving the ticket now returns success without saving the title.」
- **回代码核实：成立。** r95 的 `applyUpdate` 分派到 `ResolveTicketWithTxHook` / `ReopenTicketWithTxHook` / `CloseTicketWithTxHook` 三个 **status-only** 钩子——它们各自构造只含 `Status`/`Version`（解决时另加 `Resolution`）的新 params，**同请求提交的 title / description / priority / assignee / category / formFields 全部被丢弃**，而 API 返回 200（假成功）。
- **现网载荷**：`TicketDetail.tsx:1325` 的编辑表单 `<Form.Item name="status">` 与 `name="title"` / `name="priority"` 同表单提交，`buildUpdateParams` 把它们一并放进 `UpdateParams`。「改标题的同时解决/关闭工单」是常态操作。
- **修复**：新增窄契约 `TxTicketLifecycleUpdater`（`UpdateTicketWithTxHook`）+ `TxTicketLifecycleHook`，由 `handlers/ticket/repository_impl.go` 的 `EntRepository` 实现——走底层 `TransactionalUpdater.UpdateWithTxHook` 携带**完整 UpdateParams**，在同事务内既写全部字段又执行 SLA / 流程钩子。`applyUpdate` 三个生命周期分支统一改走它。
- **回归**：`TestUpdateEndpointLifecyclePreservesSubmittedFields`（解决分支：标题 + 优先级 + 解决方案全部落库，且 SLA 收口语义不变）、`TestUpdateEndpointClosedPreservesSubmittedFields`（关闭分支同）。

### 16.2 发现二：生命周期分支丢失客户端 version，stale 写入被静默放行（P1）

- **Codex 原文**：「the new resolve and reopen branches pass `current.Version` instead, and the close helper also uses `current.Version`. Consequently, a stale edit that resolves, closes, or reopens a ticket can succeed instead of returning the conflict previously enforced by `repo.Update`.」
- **回代码核实：成立。** r95 的三个分派分支都传 `current.Version`（服务端刚读到的版本），CAS 因此**永远命中**；而旧的 `repo.Update` 用的是 `params.Version`（客户端提交的版本），stale 客户端会得到 409。分派等于**把乐观锁语义从「客户端版本」降级成「无条件覆盖」**——过期客户端可以覆盖别人刚做的生命周期决策（如别人已解决的工单被旧页面重新打开）。
- **修复**：`applyUpdate` 统一改走 `TxTicketLifecycleUpdater.UpdateTicketWithTxHook`，`params.Version` 原样透传给底层 `UpdateWithTxHook` → 底层 `currentEntity.Version != params.Version` 时返回类型化 `VersionConflictError` → handler 映射 409/4090，**与旧 `repo.Update` 语义完全一致**。
- **回归**：`TestUpdateEndpointLifecycleStaleVersionConflicts`（服务器 version=3、客户端 version=1 的解决写入必须 409，且状态不得被推进）。

### 16.3 本轮测试报告

| 测试 | 口径 | 结果 |
|:---|:---|:---:|
| 两个新判别测试红前置 | 本地真实执行 | PASS（精确红于「标题不得静默丢弃」/「stale version 必须返回 409」） |
| 修复后 7 例判别测试 | 本地真实执行 | PASS |
| 反向验证三路（退回普通更新 / 模拟 status-only 丢字段 / 放行 stale version） | 本地真实执行 | PASS（各自精确红在对应断言，`cp`+`cmp` 逐字恢复，哨兵=0） |
| `go test ./handlers/ticket/` | 本地真实执行 | PASS（1.601s） |
| `go test ./internal/services/ ./internal/layering/ ./service/sla/ ./repository/ticket/` | 本地真实执行 | PASS（98.8s / 2.9s / 1.1s / 2.6s） |
| `go build ./...` | 本地真实执行 | PASS（EXIT=0） |
| `go vet ./handlers/ticket/` | 本地真实执行 | PASS |
| gofumpt v0.7.0（改动 3 个 Go 文件） | 本地真实执行 | PASS（零命中） |
| Playwright E2E | 未执行 | NOT_RUN（零前端改动；分支未部署，prod 为旧批次镜像） |

### 16.4 补强后的不变式（收敛为一句）

> **同一业务动作的每条路径，必须在同一事务里写入「客户端提交的完整字段集 + 客户端提交的 version」，并在该事务内完成权威副作用（SLA 收口 / SLA 复原 / BPMN 终止）。**

r95 只保证了「权威副作用同事务」，漏了「完整字段集」与「客户端 version」两件事；r95b 补齐后，三个维度同时成立。
## 15. 密码找回邮件服务生产装配遗漏（V4.0 r97，基准 `origin/main = f8442819c`，2026-12-15）

> 审计方法：回 `origin/main` 隔离树代码核验（`/private/tmp/itsm-r97-auth-email-wiring`，账本 `2026-12-15-r97-auth-email-wiring`）。主树 HEAD `76c3602d7` 落后 36 提交、携带 57 项并行 WIP，全程只读未碰。开工时开放 PR=16（6 功能 + 10 dependabot），全卡人工审批；开放 Issue=0。

### 15.1 真实 P0/P1 清单（r97 复核，回代码逐项核验）

| 级别 | 项 | r97 回代码结论 | 证据锚点 |
|:---|:---|:---|:---|
| P0 | QA-0303 / QA-0326 / QA-0336 等历史 P0 | **均已关闭**（主线已合） | 见 §14.1 与台账 |
| P0 | 任务书点名三关注点（首任务归属 / SLA 暂停恢复 / 停用用户分派） | **不成立**（设计如此或已修） | 见 §14.1 |
| P1 | **QA-0338 密码找回邮件服务生产装配遗漏** | **本轮修复** | 见 15.2 |
| P1 | QA-0339 重置链接 baseURL 硬编码 `localhost:3000` | **新增登记，未修**（需产品决策配置源） | `handlers/auth/service.go:33` `SetBaseURL` 全仓无生产调用点 |
| P1 | QA-0305 场景 A–G E2E 证据包 | 未执行（prod 旧镜像、无部署授权） | NOT_RUN，不伪造 |

### 15.2 本轮选定切片：QA-0338 生产密码找回恒 503（影响商业交付最大）

**问题复现**：全新部署后访问登录页「忘记密码」→ 提交已注册邮箱 → 后端 `ForgotPassword` 恒返 `503 / 5003 密码重置功能未启用：邮件服务未配置`。前端 `/forgot-password`、`/reset-password` 页面与登录入口完整，用户看到明确失败，无法自助找回密码。

**根因**：`handlers/auth/service.go` 具备完整 `ForgotPassword` 逻辑与 `SetEmailService` 注入点；`internal/services/email_service.go` 具备完整 `NewEmailService` / `SendPasswordResetEmail` / `ValidateConfig` 生产实现；`config.SMTPConfig` + `config.yaml` + SMTP_* 环境变量齐全。唯一断链是组合根 `internal/bootstrap/app.go:1297` 构造 `authService` 后从未调用 `SetEmailService`，且全仓无生产代码调用 `NewEmailService`。`s.emailService==nil` 时 `ForgotPassword` 走 fail-closed 分支返回 503。服务级/路由级测试各自注入 mock，故全绿却掩盖生产缺口——与同文件 SSO 装配注释所述 `SetSSOService`、SLA `SetMatrixService` 是同一「测试注入 ≠ 生产装配」盲区。

**修复**：`NewApplication` 在构造 `authService` 后，按 `cfg.SMTP.Enabled` 开关注入生产邮件服务（`service.NewEmailService(passwordResetEmailConfig(cfg.SMTP), sugar)`）；未启用保持 nil 降级语义不变（config.yaml 默认 `smtp.enabled=false`，默认部署行为不变）。`passwordResetEmailConfig` 负责 `SMTPConfig → EmailConfig` 全字段映射（Host/Port/Username/Password/From/FromName），满足 `ValidateConfig` 四项必填校验。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。

### 15.3 测试报告（口径：PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 结果 | 证据 |
|:---|:---|:---|
| 红前置：未接线时装配守卫 | FAIL（精确红） | 缺 `cfg.SMTP.Enabled` / `auth_email_wiring.go` 不存在 |
| 修复后装配守卫 2 例 | PASS | `TestAuthEmailServiceIsInjectedIntoAuthService`、`TestAuthEmailWiringMapsAllRequiredConfigFields` |
| 反向验证1：中和注入链 | FAIL（精确红，缺 `service.NewEmailService(`）后 `cmp` 逐字恢复 | 已核 |
| 反向验证2：中和 FromName 映射 | FAIL（精确红，缺 `FromName:`）后 `cmp` 逐字恢复 | 已核 |
| 哨兵残留扫描 | PASS | `grep NEUTRALIZED` 零命中 |
| `go test ./internal/bootstrap/ ./handlers/auth/` | PASS | EXIT=0 |
| `go build ./...` | PASS | EXIT=0 |
| gofumpt（CI 版）/ vet / layering / docs-gate | 见提交前门禁 | 待补 |
| 浏览器 E2E | NOT_RUN | 分支未部署、prod 旧镜像，不伪造 |

### 15.4 未解决问题与下一轮建议

- **QA-0339（P1）**：即使装配修复，重置邮件里的链接 baseURL 仍是硬编码 `http://localhost:3000`（`SetBaseURL` 无生产调用点、配置项缺失）。需产品决策配置源（新增 `PUBLIC_BASE_URL` 或复用部署域名）后修，避免擅自定域名。
- 开放 PR 16 个（远超 ≤3 红线），瓶颈在人工审批；dependence PR 批量合并属交付收敛范畴，非本轮范围。
- 下一轮建议：QA-0339 baseURL 配置化（待产品拍板配置源）→ 场景 A–G E2E 证据包（前置 prod 重建 + 部署授权）→ 在途 PR 收敛。

---

## 16. 密码重置链接 baseURL 配置化（V4.0 r98，叠加 r97 分支，2026-12-15）

> 审计方法：回代码核验，`origin/main=f8442819c` 上 `SetBaseURL` 全仓无生产调用点、`handlers/auth/service.go:33` 硬编码 `http://localhost:3000`，生产 SaaS 对外域名为 `itsm.cloudmesh.top`（`deploy/nginx.itsm.cloudmesh.top.conf:14` / `deploy/docker-compose.saas-host.yml:8` / `SECURITY-HARDENING.md:3`）。本轮按用户指令「先配好邮件源再改代码」执行：先在配置层落地 `PUBLIC_BASE_URL` 并配好各环境，再接入组合根。

### 16.1 真实问题与依赖

QA-0338（r97，PR #308 未合并）修好「邮件服务注入」后，若 baseURL 仍是硬编码 localhost，用户收到的重置邮件链接指向本机——功能「发得出去」却「点不开」。QA-0339 与 QA-0338 是同一条密码找回链路的前后两环，**单独把 QA-0339 合进 main 时邮件服务仍未注入，无法端到端验收**，故本轮叠加在 r97 分支、更新 PR #308，一并提供可用的密码找回。

### 16.2 配置先行（用户明确要求）

| 配置面 | 变更 | 值 |
|:---|:---|:---|
| `config/config.go` | `Config.PublicBaseURL` + viper 注册 + `PUBLIC_BASE_URL` 覆盖 + 尾部斜杠归一 + 空值回落 | env > config.yaml > `http://localhost:3000` |
| `config/config.yaml` | 新增 `public_base_url` 默认值 | `http://localhost:3000`（本地直跑） |
| `docker-compose.prod.yml` | 后端注入 `SMTP_ENABLED` / `SMTP_FROM_EMAIL` / `PUBLIC_BASE_URL` | `PUBLIC_BASE_URL=${PUBLIC_BASE_URL:-https://itsm.cloudmesh.top}` |
| `deploy/docker-compose.saas.yml` / `saas-host.yml` | 同上，SaaS 从 `SAAS_DOMAIN` 派生 | `https://${SAAS_DOMAIN:-itsm.cloudmesh.top}` |
| `deploy/.env.saas.example` | 补齐 `SMTP_ENABLED` / `SMTP_FROM_EMAIL` / `PUBLIC_BASE_URL` 样例 | 显式声明源站 |

**附带修复**：compose 此前只传 `SMTP_FROM`，而 `config.SMTP.FromEmail` 读的是 `SMTP_FROM_EMAIL`，导致 r97 注入后 `ValidateConfig` 因 From 为空仍可能 503；本轮同时补 `SMTP_FROM_EMAIL` 与 `SMTP_ENABLED`（compose 从未传，默认 false 会让 r97 的注入分支永不触发）。两处同属「邮件源未配好」，一并纳入。

### 16.3 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 结果 | 证据 |
|:---|:---|:---|
| 红前置：装配守卫（无 SetBaseURL 注入） | FAIL（精确红） | 缺 `authService.SetBaseURL(cfg.PublicBaseURL)` |
| 配置守卫 `TestPublicBaseURLFromEnv/Default` | PASS | env 覆盖 + 归一 + 默认回落 |
| 装配守卫 `TestAuthPasswordResetBaseURLIsInjectedInNewApplication` | PASS | 锁定 NewApplication 注入链 |
| 行为守卫 `TestService_ForgotPasswordUsesConfiguredBaseURL` | PASS | fake 收到 `https://itsm.cloudmesh.top` 而非 localhost |
| 反向验证1：中和注入链 | FAIL（精确红）后 `cmp` 逐字恢复 | 已核 |
| 反向验证2：中和配置 env 覆盖 | FAIL（精确红，回落 localhost）后 `cmp` 恢复 | 已核 |
| 哨兵残留扫描 | PASS | `grep NEUTRALIZED` 零命中 |
| `go test`（config/bootstrap/auth）/ `go build` / gofumpt / vet / layering / docs-gate / gate-at-head | 见提交前门禁 | 待补 |

### 16.4 未解决与下一轮建议

- 浏览器 E2E：NOT_RUN（分支未部署、prod 旧镜像，需部署授权 + prod 重建，不伪造）。
- 开放 PR 17 个（远超 ≤3 红线），瓶颈人工审批；本轮不新增 PR、更新 PR #308。
- 下一轮：PR #308 合并 → 场景 A–G E2E 证据包 → 开放 PR 收敛。

## 17. 增量：事件通用更新绕过生命周期专用动作（V4.0 r99，基准 `origin/main = f8442819c4`，2026-12-15）

### 17.1 本轮选定切片：QA-0340（codex 审计 P1-01）

**问题**：`PUT /api/v1/incidents/:id`（与 `PUT /:id/status` 共用 handler）允许直接写 `status=resolved|closed`，也允许 `resolved/closed → in_progress`。专用动作 `/resolve`、`/close`、`/reopen` 各自带必填凭据（解决方案 / 关闭说明）、SLA 权威回写（`RecordResolutionInTx` / `ReopenInTx`）、BPMN 待办推进（`advanceIncidentWorkflow`）与专用审计事件（`resolution` / `closure` / `reopen`）；通用入口只写业务行，这些副作用全部失联——事件已 `resolved` 而 `sla_states` 仍 `active`、已关闭事件流程待办仍悬挂、重开后 SLA 停留 `met` 永久退出逾期扫描。附带数据污染：编辑已解决事件时表单原样回传 `status=resolved`，旧逻辑无条件 `ResolvedAt = now`，把首次解决时间重写为当前时间。

**根因**：同一业务动作多条写入口不对称。生产服务 `internal/services/incident_service.go::UpdateIncident` 早有「解决/关闭必须走专用动作」守卫，但 HTTP 路径走的是 `handlers/incident/service.go::updateIncident`（直接 `repo.Update`），守卫被整条绕过——与 QA-0336（工单 `PUT /tickets/:id` 失联 SLA/BPMN）同构：**守卫落在哪条路径上，决定了另一条路径是否成为后门**。

**修复**：
1. `handlers/incident/service.go` 新增 `rejectLifecycleStatusViaUpdate(from, to)`：通用更新入口在写入前拒绝 `→ resolved`、`→ closed` 与离开 `resolved/closed` 的转换，返回 `409/4090` + 可操作文案（指引使用对应专用动作），请求零写入、不推进 version、不写审计事件；状态未变化视为普通字段更新，不再进入状态机分支、不再改写 `resolved_at`/`closed_at`。
2. `internal/services/incident_service.go::UpdateIncident` 同步补齐：离开 `resolved/closed` 必须走专用重开动作；同状态视为普通更新；移除原地写入状态时间戳的分支（时间戳只由专用动作写入）。
3. 零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；专用动作路径的既有行为与契约测试不变。

**回归测试（5 + 2 例，TDD 红→绿）**：
- `handlers/incident/update_contract_test.go::TestUpdateGenericEntryCannotBypassIncidentLifecycle` 5 子例：`in_progress→resolved` 409/4090 且状态/`resolved_at`/version/SLA/事件计数全不变；`resolved→closed` 409/4090 且零写入；`resolved→in_progress` 409/4090 且 SLA 仍 `met` + `resolved_at` 保留；`resolved` 同状态编辑允许改标题且 `resolved_at` 不被刷新；正控制：专用 `/resolve` 仍完成并回写 SLA 为 `met`。
- `internal/services/incident_service_test.go` 在 `TestIncidentService_UpdateIncident_StatusTransition` 内补 2 子例：生产服务 `resolved→in_progress` 必须被拒绝（`dedicated reopen action`）；同状态更新不重写 `resolved_at`。

**反向验证（4 路，各自精确红在目标断言）**：
1. 中和 HTTP 守卫（`&& false`，可编译）→ 3 例负向再红（200 + 状态被改写），正控制仍绿；
2. 恢复 HTTP 时间戳写入 → 仅「同状态编辑保留 `resolved_at`」精确红；
3. 中和生产重开守卫 → 仅「重开 resolved 事件必须走专用动作」精确红；
4. 去掉生产同状态跳过 → 仅「状态未变化不重写解决时间」精确红。
每路 `cp`+`cmp` 逐字恢复，哨兵 `if true` 计数 = 0。

**验证结果**：修复前 4 例精确红 + 正控制绿；修复后 `handlers/incident` 整包 6.625s 绿、`internal/services` 整包 116.050s 绿；`go vet ./handlers/incident/... ./internal/services/...` 通过；pinned gofumpt v0.7.0 零输出；`go build ./...` 通过；docs-gate 见提交记录。

**未执行**：场景 A–G、Playwright E2E、真实 PG 并发、空卷首装复跑、升级预检、备份恢复、两租户 IDOR 全矩阵；本轮仅闭合事件域通用写入口的单个绕过面（其余状态如 `acknowledged`/`assigned`/`escalated` 经通用入口仍跳过对应专用动作的 BPMN 推进，登记为后续 P2 待评估）。
---

## 18. 增量审计 + QA-0340 自动化规则生产装配遗漏（V4.0 r99 自动化装配，基准 `origin/main = f986c8b3f`，2026-12-16）

> 自动化轮。开工时 `origin/main` 已比本地 main 前进 7 个提交（PR #308/#309/#311 等合入）；主树 `main` 停在旧提交且带并行 WIP，全程只读未碰。隔离树 `/private/tmp/itsm-r99-audit-20261216`（分支 `fix/v4-r99-audit-20261216`，基线 `f986c8b3f`），账本 `2026-12-16-r99-audit`。开工开放 PR 19（6 功能全 CONFLICTING + 13 dependabot），瓶颈人工审批。

### 18.1 审计范围与结论（回 `origin/main` 代码核验）

| 方向 | 结论 | 证据锚点 |
|:---|:---|:---|
| 历史 P0/P1 | 全数已合入 main | QA-0303(PR#282)/0336(#306)/0338-0339(#308)/0332(#291) 逐项 `git log` 核实 |
| codex 批次1（#311） | 已合入 | release/incident/ticket-relations 越权修复 17 文件在 `origin/main` |
| 组合根装配（setters） | **发现新缺口 QA-0340** | 见 17.2；`SetPriorityMatrixService` 等为 P1 降级项，非本轮 |
| 工单/工作流状态机 | 闭合 | 十值对齐 + CAS + 四写入口对称（r95/r95b 已在 main） |
| 租户隔离 / RBAC | 闭合 | 写 Hook + 读 SQL 谓词 + 6 个 CONFLICTING PR 待审 |

**「从未在生产调用的 setter」全仓扫描**（排除 `_test.go`）：`SetVirusScanner` / `SetFreshnessJudger` / `SetPriorityMatrixService` / `SetAssignmentService` / `SetNotificationService` 等 13 项。逐项回源码判定：多数为可选降级（nil 检查 + 默认值，属设计取舍）；**唯一造成「前端暴露能力、生产静默失效」的是自动化规则的 `SetAssignmentService` / `SetNotificationService`**，选为本轮切片。

### 18.2 P1 — QA-0340 自动化规则「智能分配 / 发送通知」生产装配遗漏（本轮修复）

- **位置**：`internal/bootstrap/app.go` `NewApplication`（567 行构造 `ticketAutomationRuleService`）；`internal/services/ticket_automation_rule_service.go:28-37`（构造函数只设 client/logger）、`476/511`（两分支在 nil 检查后执行）。
- **复现方式**（代码级静态三重交叉）：① 前端 `admin/tickets/automation-rules/page.tsx:450/454` 暴露 `send_notification`（发送通知）/`auto_assign`（智能分配）动作；② 后端 `executeActions` 两分支有完整实现但都包在 `if s.XxxService != nil` 内；③ 组合根 `NewApplication` 构造后从未调用两个 Setter，全仓无生产调用点（`grep -rn '\.SetAssignmentService('` 仅测试命中）。三者交叉证明：生产上两字段恒 nil → 规则保存成功、页面显示启用，却既不分配也不通知、无任何日志。
- **根因**：组合根装配遗漏，与 r97 `SetEmailService` / SSO `SetSSOService` 同属「测试注入 ≠ 生产装配」盲区——服务级测试自注入 mock 全绿掩盖生产缺口。
- **影响范围**：工单自动化交付（场景 A 服务台自动分派、自动通知）；规则「看似配置成功但完全不生效」，可观测性为零。
- **严重程度**：P1（商业功能静默失效，非数据错误 / 非安全越权）。
- **修复**：在 `NewApplication` 复用已构造的 `ticketAssignmentService`（415 行）/ `ticketNotificationService`（411 行）注入自动化规则服务。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；nil 降级语义保留（未注入的测试构造不受影响）。
- **回归方法**：装配守卫 `TestAutomationRuleServicesAreInjectedInNewApplication`（`internal/bootstrap/automation_rule_assembly_test.go`，复用 `functionSource` 范式锁定两条注入链）。
- **反向验证**：分别中和两条注入 → 对应谓词精确红（另一条仍绿）→ `cp`+`cmp` 逐字恢复、哨兵零命中。

### 18.3 本轮未修开放项（已登记）

| ID | 项 | 严重度 | 处置 |
|:---|:---|:---|:---|
| QA-0341 | `SetPriorityMatrixService` 全仓无生产调用 → 事件优先级退化为默认 medium（impact×urgency 矩阵不生效） | P1 | 需产品确认矩阵是否启用；启用则注入 + 租户矩阵配置，另起切片 |
| R99-2 | 组合根其余 11 个未调用 setter（`SetVirusScanner`/`SetFreshnessJudger` 等）逐项判定是否为可选降级 | P2 | 逐项审计，仅「暴露能力却静默失效」者升级 |

### 18.4 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 口径 | 结果 | 说明 |
|:---|:---|:---:|:---|
| 红前置：源码谓词（无两条注入） | 本地真实执行 | FAIL（精确红） | 两条注入均 MISSING，与守卫断言同逻辑 |
| 反向验证1：中和 SetAssignmentService | 本地真实执行 | FAIL（精确红）后 `cmp` 逐字恢复 | notification 谓词仍绿，判别力独立 |
| 反向验证2：中和 SetNotificationService | 本地真实执行 | FAIL（精确红）后 `cmp` 逐字恢复 | assignment 谓词仍绿 |
| 哨兵残留扫描 | 本地真实执行 | PASS | `grep NEUTRALIZED` 零命中 |
| 绿后置：源码谓词（两条注入均在） | 本地真实执行 | PASS | 两条均 FOUND，变量声明行 411/415 早于使用 567，作用域正确 |
| `GOMAXPROCS=2 go test -p 1 ./internal/bootstrap/ -run TestAutomationRuleServicesAreInjectedInNewApplication -count=1` | 本地真实执行 | PASS | `ok itsm-backend/internal/bootstrap 0.270s`。首轮编译因并行会话同时 `go build ./ent` 挤爆内存 OOM（signal: terminated，非断言红）；低并行重跑后通过 |
| Playwright E2E / PG 集成 | 未执行 | NOT_RUN | 分支未部署、无 PG DSN，不伪造 |

### 18.5 未解决与下一轮建议

1. 人工审批合并本切片 PR（唯一交付瓶颈，仓库禁自批）。
2. QA-0341 事件优先级矩阵：产品确认后决定是否注入 + 补全租户矩阵配置。
3. 场景 A–G E2E 证据包（前置 prod 重建 + 部署授权）。
4. 开放 PR 19 个收敛（6 功能 CONFLICTING 需 rebase、13 dependabot 可批量）。

---

## 19. main 分支红线：Ent 生成代码漂移导致 `backend-ci` 持续失败（V4.0 r100 / QA-0342，基准 `origin/main = 65e79e77d`，2026-12-16）

> 自动化轮。开工基线：`origin/main=65e79e77d`（本地 main `f8442819c` 落后 29 提交，全程只读未碰）；隔离树 `/tmp/itsm-r100-entgen-drift`（分支 `fix/entgen-main-drift-20261216`，基于最新 `origin/main`），账本 `2026-12-16-entgen-main-drift`。开工开放 PR 10（6 功能全 CONFLICTING/UNKNOWN + 4 dependabot），Issue 0。

### 19.1 发现方式：CI 实证，非命名推断

审计 `main` 分支最新 CI run 发现 `backend-ci`（run `49727793350`，head `65e79e77d`）中 **Ent generated code drift** job 真红（`conclusion=failure`）：`make entgen-check` 报 `4 file(s) differ`，退出码 2。紧邻前一次 main run（`49718629770`，head `b7f28097b`，04:29Z）该 job 成功，**红线是新暴露的，不是长期基线红**。其余 job（Lint / Test / Build / Dependency Review）全绿，GA Gate / docs-gate / fresh-install-gate / Security Scan 全绿。

### 19.2 复现与根因

- **复现**：在基于 `origin/main` 的干净隔离树执行 `ENTGEN_SKIP_MEM_CHECK=1 GOMAXPROCS=2 bash itsm-backend/scripts/entgen.sh --check` → `M servicerequest.go` / `M servicerequest/where.go` / `M servicerequest_create.go` / `M servicerequest_update.go`，`4 file(s) differ`。CI 与本地两次独立生成结果逐字一致。
- **差异性质**：4 处全是 **import 分组**，零语义变化。例如 `servicerequest.go` 提交态把 `itsm-backend/ent/servicerequest` 单列一组（前后空行），生成器原始输出把它并入标准库组：`encoding/json` / `fmt` / `itsm-backend/ent/servicerequest` / `strings` / `time`。`where.go` 等三文件同理（`time` 与 `itsm-backend/ent/predicate` 的分组差异）。
- **根因（两层）**：① r15（commit `0606faf54`）为服务申请提交幂等键改 schema 后，生成物被手工 gofumpt 成「本地包单独分组」形态提交；该形态与 pinned 生成器（ent v0.14.6）原始输出不一致，属潜在漂移。② `backend-ci.yml` 的 entgen job 用 change-detection 门控（`ENTGEN_PATHS` 含 `Makefile` / `ent/schema/**` / `cmd/entgen/**` / `scripts/entgen.sh` / `ent/generate.go`），仅在路径变化时跑 `entgen-check`。此前多次合并未触发；**PR #315（dev-ready）改了 `Makefile` → 门控 `changed=true` → 在 main 上首次真正执行 `entgen-check` → 潜伏漂移显形**。两种 import 分组都满足 `gofumpt -l .`（Lint 一直绿），这正是漂移能长期潜伏的原因。
- **影响范围**：main 分支红线，所有新 PR 的 `backend-ci` 继承失败；任何触碰 `Makefile` / ent schema / 生成器的 PR 都会撞红。属交付阻塞 P0，非数据错误、非安全越权。

### 19.3 修复

用 pinned 生成器 `itsm-backend/scripts/entgen.sh --apply` 把 4 个生成文件同步为原始输出（`git checkout HEAD -- go.sum` 回退本地 Go 版本造成的 +100 行 side effect）。**零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端 / 业务语义变更**——纯 import 分组对齐，使「提交的生成代码 == 生成器输出」。未改生成器本身（`entgen-check` 已是正确守卫），未放宽任何门禁。

### 19.4 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 口径 | 结果 | 说明 |
|:---|:---|:---:|:---|
| 红前置：`entgen.sh --check`（修复前，main 基线） | 本地真实执行 | FAIL（`4 file(s) differ`, exit 1） | 与 CI job 逐字一致 |
| 绿后置：`entgen.sh --check`（修复后） | 本地真实执行 | PASS（`0 file(s) differ`, exit 0） | 两次独立生成一致 |
| `gofumpt -l .` 全后端（CI Lint 同范围） | 本地真实执行 | PASS（0 文件） | 两种分组都 gofumpt-clean，修复后仍绿 |
| `git diff --check` | 本地真实执行 | PASS | 无空白错误 |
| `go build ./...` / `go vet`（低并行） | 本地真实执行 | 见下方验证记录 | 内存受限环境按低并行跑 |
| Playwright E2E / 真实 PG | 未执行 | NOT_RUN | 纯生成代码 import 分组变更，零运行时行为变化 |

### 19.5 未解决与下一轮建议

1. 本 PR 经人工审批合并后，`main` 上 `backend-ci` 应恢复全绿；复核下一 main run 的 Ent drift job。
2. QA-0341 事件优先级矩阵：产品确认是否启用后再注入 + 补租户矩阵配置。
3. 场景 A–G E2E 证据包（前置 prod 重建 + 部署授权）。
4. 开放 PR 收敛至 ≤3（6 功能 PR 的修复多数已在 main，属重复/陈旧 PR，需核对后关闭）。

---

## 20. 全量代码审计复核（V4.0 r101，基准 `origin/main = 4bfe7b0eb`，2026-12-17）

> 自动化轮（本任务书第 1 次系统性审计交付）。开工基线 `origin/main=4bfe7b0eb19c`（比本地 main `f8442819c` 新 66 提交，含 #307/#310 合并）；本地 main 全程只读未碰，隔离树 `/private/tmp/itsm-r101-20261216`（detached `origin/main`），账本 `2026-12-17-r101-audit`。开工开放 PR=1（#316，r102 变更单受指人跨租校验）、开放 Issue=0。仓库 CI 最新 main run（49824441471 等 8 条）全部 `success`。

### 20.1 审计方法（遵守「不虚构、不采信文档声明」）

所有结论回 `origin/main` 代码核验（`git show origin/main:<path>` / 隔离树实读 `grep`/`sed`），不读主树工作区（主树带 21 项并行 WIP + HEAD 落后 66 提交，读它必得反向结论）。按任务书第 1 节九大方向 + 第 2 节架构问题清单逐项扫描，并对台账中仍标「未修/待回填」的线索逐条回代码验证真值。

### 20.2 九大方向与架构问题清单核验结论

| # | 方向 | 本轮核验结论 | 代码锚点（origin/main） |
|:--|:---|:---|:---|
| 1 | 前后端目录 / 模块边界 | 符合目标架构 | `handlers/<domain>/` 垂直切片；`controller/` 已删；`service/` 顶层 0 `.go` |
| 2 | Ent / Migration / Seed / Repository / Service / Handler 职责 | 纪律固化 | 142 schema 手写 DSL；禁跑 generate；迁移走 `migrations/*.sql`；`EnableWorkflowOutbox()` 在 ticket/incident/release/SR 四域均已在 `app.go` 生产装配 |
| 3 | Next.js 路由 / API Client / 权限 | 服务端授权为主 | `RequirePermission` + `rbac_precheck_gen.go` 生成守卫；前端 catalog 同源派生 |
| 4 | 工单 / 工作流状态机 | 十值对齐 + CAS + 四写入口对称 | r95/r95b 已合 main；`PUT /tickets/:id` 自带 status 已走收敛分派 |
| 5 | 租户 / 组织 / 角色 / 菜单 | 统一授权入口 | `AuthorizeResourceForRole`+`WithRoles`；写 Hook + 读 SQL 谓词；handler 租户均取 `c.GetInt("tenant_id")`，`json:"tenantId"` 全为响应 DTO 回显，无写请求绑定 |
| 6 | CMDB 统一模型 | 统一 CI 抽象已落地 | 13 类基线 + 5 类内置属性模板（r86/r90 已合 main）；`CIType.attributeSchema` 为前端权威来源 |
| 7 | 初始化 / 升级 / 默认数据 | 幂等 + 门禁 | `20261118_mcp_read_permission.sql` 空库 RAISE 已修并入库 + `fresh_install_mcp_read_permission_test.go` + `fresh-install-gate.sh` |
| 8 | 测试 / CI / 容器 | 分层体系齐备 | Go 单测 / PG 集成守卫 / RBAC 矩阵 / Playwright E2E 骨架均在工作流；本轮 main 8 条 CI run 全绿 |
| 9 | AI Agent / LLM / 工具 / 审批 | 治理链闭合 | `RevalidateApprovedTool` + 三 Gate + PolicyVersion + HITL 禁自批 + 执行前重判；邮件受理发件人身份用 `SourceOrganization` 邮箱/域名白名单精确匹配 + 歧义拒绝，未认证发件人强制 ManualReview（fail-closed） |

**架构问题清单逐项排除**：Handler 直连 DB（否，仓储分层）、业务分散（否，域内 service）、前后端枚举不一致（否，十值同源）、权限仅前端（否，服务端 RequirePermission）、重复租户过滤（否，统一 Hook + SQL）、事务边界不清（否，r19 源状态谓词 + CAS）、工单/流程分别更新（否，Outbox + 同事务）、Ent 全量生成（否，手写 DSL + 增量门禁）、迁移与初始化耦合（否，分离）、错误结构不统一（否，平台五键信封）、缺领域事件/Outbox（否，四域 Outbox 装配）、AI 绕过权限（否，工具白名单 + 重判）——本轮逐项回代码核验，均不成立。

### 20.3 P0 / P1 / P2 开放清单与修复依赖关系（本轮真实状态）

| 级别 | ID | 状态 | 依赖 / 阻塞 | 证据 |
|:---|:---|:---|:---|:---|
| **P0（开放）** | — | **0 项** | — | QA-0303(#282)/QA-0326(#287)/QA-0342-entgen(#317) 逐项核实已合入 main；本轮审计未发现新的可独立验收 P0 |
| P1（待批，非缺陷） | QA-0342-change（#316） | 代码已交付、CI 全绿、MERGEABLE | **卡人工审批**（REVIEW_REQUIRED，仓库禁自批） | 变更单受指人跨租/停用校验；`gh pr checks 316` 28 项全 pass |
| P1（待产品决策） | QA-0341 | 未修 | 产品确认「事件优先级是否由 impact×urgency 自动计算」 | 前端 `incidents/create/page.tsx` impact/urgency/priority **均 required**，用户已显式指定 priority → 矩阵服务未装配不产生错误结果，属设计取舍；若启用需注入服务 + 补租户矩阵配置，另起切片 |
| P1（交付证据） | QA-0305 | 未闭合 | 前置 prod 重建 + 部署授权 | 场景 A–G E2E 证据包；本轮分支未部署，NOT_RUN |
| P1（流程） | QA-0304 | 长期开放 | 并行会话纪律 | 主树 WIP 污染提交快照，靠隔离树 + 账本规避 |
| P2 | AUDIT-004 | 未修 | 低优先级 | `cmd/cmdb/main.go` 第二套 CI 类型词表与主链路命名不同，独立 dev 入口 |

### 20.4 本轮未做代码修改的理由（遵循任务书约束）

任务书第 1 节要求「不能为了满足任务而虚构问题」，第 9 节要求「每轮只选一个具备明确验收标准的纵向切片」「禁止未经验证直接开发大量新模块」。本轮逐项核验后：

1. 历史台账中仍标「未修/待回填」的条目（QA-0311/0316/0317/0318/0319/0308/0307/QA-0336 等）**均已回代码确认修复已合入 main**（`ReopenIncident`/`recordReopenOnSLAInTx` 同事务 SLA 回写、`AcceptTicket` 首响保护、评分 CAS 幂等等均有实现与测试）。
2. 唯一开放的 QA-0341 需产品拍板（前端已强制用户手填 priority，矩阵自动计算非既定契约），**不属可独立验收的确定缺陷**，按任务书不得擅自开发。
3. 唯一开放 PR #316 已是上一轮（r102）完成的完整切片，CI 全绿待人工审批；仓库禁自批、任务书禁未授权合并，遵守不动。

因此本轮定位为**真实审计复核轮**：产出真实 P0/P1 清单与依赖关系，更新审计报告事实基线至最新 main，不制造无依据的代码改动。

### 20.5 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 口径 | 结果 | 说明 |
|:---|:---|:---:|:---|
| main 最新 CI（8 条 run） | GitHub Actions 真实结论 | PASS | 49824441471 等全部 `success`，无真红 |
| 架构问题清单 12 项 | 回 `origin/main` 代码核验 | PASS | 逐项不成立，见 20.2 |
| 台账开放项真值复核（10+ 条） | 回代码核验 | PASS | 「未修」声明多数过时，实际已修 |
| QA-0341 前端影响面 | 隔离树实读 | PASS | impact/urgency/priority 均 required，属产品决策 |
| 本轮代码改动 | — | NOT_RUN | 无新 P0，未虚构修改 |
| E2E / PG 集成 / 浏览器取证 | — | NOT_RUN | 分支未部署、无 PG DSN、无部署授权，如实标注 |

### 20.6 未解决问题与下一轮建议

1. **最优先（唯一交付阻塞）**：PR #316 人工审批合并（CI 全绿、MERGEABLE；仓库禁自批）。
2. QA-0341 产品拍板：确认事件优先级是否启用 impact×urgency 自动计算；若启用则注入 `SetPriorityMatrixService` + 补租户矩阵配置 + 回归，另起独立切片。
3. QA-0305 场景 A–G E2E 证据包：前置 prod 重建 + 部署授权，本自动化无授权不执行。
4. AUDIT-004：将 `cmd/cmdb` 类型词表收敛到主链路，或标记 dev-only 隐藏。
5. 开放 PR 收敛至 ≤3（当前 1 个，符合红线）。

**交付边界**：本轮零业务代码改动、零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；仅更新本审计报告事实基线。未合并 PR、未部署、未打 tag、未执行破坏性迁移。

---

## 21. 值班回执 API JSON 契约 camelCase 断裂（V4.0 r102 / QA-0333，基准 `origin/main = 4bfe7b0eb`，2026-12-17）

> 自动化轮。开工基线 `origin/main=4bfe7b0eb19c`（本地 main 落后 66 提交、21 项并行 WIP，全程只读未碰）；隔离树 `/private/tmp/itsm-r102-qa0333-json-contract`，账本 `2026-12-17-r102-qa0333`。开工开放 PR 2（#318 审计文档 / #316 变更单受指人，均卡人工审批）、Issue 0。main 最新 6 条 CI run 全 success，P0 开放=0。

### 21.1 发现方式（不采信文档声明，回代码核验）

QA-0305 场景 B 端到端证据包（基线 `ae55ad674`，2026-12-14）在真实浏览器中暴露：值班回执列表 UI 的派单目标显示 `#`、值班人显示 `用户#undefined`、状态显示 `—`、操作列无「确认受理」按钮——值班人无法从界面完成 QA-0303 回执，场景 B UI 不可签字。证据包登记为 QA-0333（P1）并建议"补 json tag + 契约测试"。

本轮按纪律回 `origin/main` 代码核验（证据包是 12-14 旧快照，不可按字面认定）：
- `itsm-backend/handlers/on_call/acknowledgement.go:113-128` 的 `Acknowledgement` 结构体**确实完全没有 json tag**（`git show origin/main:...` 全文零 `json:`）。
- `acknowledgement_handler.go:75` `common.Success(c, gin.H{"items": items})` 直接序列化 `*Acknowledgement`；列表/详情/确认/拒绝四个端点都返回该结构体。
- 前端 `emailIntakeService.ts:149-163` 的 `OnCallAcknowledgement` 类型全用 camelCase（`id/tenantId/targetType/targetId/assigneeId/status/version/reason/decidedAt/policyVersion/traceId/createdAt/updatedAt`）；`on-call/page.tsx:381/387/405` 用 `r.targetType`/`r.assigneeId`/`r.decidedAt` 渲染。
- 结论：Go `encoding/json` 对无 tag 导出字段默认输出 PascalCase（`{"ID":11,"TargetType":"incident",...}`），前端读 `undefined`——缺陷在**当前 main 仍真实存在**，且无并行分支认领（`qa-0303-contract-recovery` 为陈旧 worktree、路径已不存在）。

### 21.2 根因与影响范围

- **根因**：API 响应 DTO 缺 json tag，前后端字段命名约定不一致。后端单测用结构体字段访问、前端单测用 camelCase mock，双方都不校验真实 JSON 序列化形态——与 r97 `SetEmailService` / r99 装配遗漏同属"单元测试覆盖不到真实契约"盲区，只能由 E2E 暴露。
- **影响范围**：QA-0303 值班回执（刚合入 main 的 P0）在场景 B 的 UI 闭环；商业验收场景二（告警事件闭环 + 值班回执 + SLA）不可签字。四个回执端点（列表/详情/确认/拒绝）的响应全部受影响。
- **严重程度**：P1（商业功能 UI 不可用；非数据错误、非安全越权、非状态机缺陷）。

### 21.3 修复

给 `Acknowledgement` 全部 14 字段补 camelCase json tag，与前端 `OnCallAcknowledgement` 类型对齐；`decidedAt/policyVersion/traceId/escalatedTo` 按前端可选字段定义加 `omitempty`。零 schema / 迁移 / 路由 / 权限码 / API 契约（字段名集合不变，仅修正大小写）/ 前端变更；swagger 未含该 model（泛型响应注解），零生成物漂移。

### 21.4 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 口径 | 结果 | 说明 |
|:---|:---|:---:|:---|
| 红前置：`json.Marshal` 契约测试（修复前） | 本地真实执行 | FAIL（精确红） | 真实输出 PascalCase `{"ID":11,"TargetType":...}`，与证据包逐字一致 |
| 绿后置：补 tag 后 | 本地真实执行 | PASS | 13 个 camelCase 键齐全、零 PascalCase 泄漏 |
| 反向验证：中和（剥离全部 json tag） | 本地真实执行 | FAIL（精确红）后 `cp`+`cmp` 逐字恢复 | PascalCase 键泄漏断言命中，`CMP=BYTE_IDENTICAL` |
| 哨兵残留扫描 | 本地真实执行 | PASS | `grep NEUTRALIZED` 零命中 |
| `go test ./handlers/on_call/ -count=1`（整包） | 本地真实执行 | PASS | `ok ... 0.182s` |
| Playwright 场景 B UI 复跑 / 真实 PG | 未执行 | NOT_RUN | 分支未部署、prod 旧镜像、无部署授权；以后端真实 JSON 序列化契约测试为证据，不伪造 E2E |

### 21.5 未解决与下一轮建议

1. 本 PR 经人工审批合并后，重建 prod 并复跑 QA-0305 场景 B UI（前置部署授权）；QA-0303 整体方可关闭。
2. 横切扫描其它"无 json tag 的 API 响应 DTO"，防同族契约断裂复发。
3. SLA 方案 B（事件优先级矩阵）待产品拍板；QA-0304 流程 WIP 治理持续。

## 22. 增量：v1.6.74 发版流程不完整导致 main 双红（V4.0 r105 / QA-0347，基准 `origin/main = 321ac0f1f`，2026-12-17）

> 隔离树 `/private/tmp/itsm-r105-release-truth-20261217`（分支 `fix/v4-r105-release-acceptance-matrix`）；主树 5 项并行 WIP 全程只读未碰。审计方法：全部结论回 `origin/main` 与 CI 实证取证，不采信历史文档的「已修」声明。

### 22.1 发现方式：CI 实证，非命名推断

开工时先看 main 的 CI 全貌（`gh run list --branch main`）——两条真红：

| run | workflow | job | 结论 |
|:---|:---|:---|:---:|
| `49955651133` | backend-ci | `Test` | **failure** |
| `49955651128` | docs | `Version Truth` | **failure** |

`main` 的分支保护必需检查为 `[Lint, Build, Test, Frontend]`（`gh api .../branches/main/protection`）——**`Test` 是 required check**，因此这两条红直接阻塞所有在途 PR。实测在途 PR #320（变更单受指人）与 #322（评分统计租户边界）的 CI 均撞这条。

### 22.2 两条红的根因是同一个：发版流程只做了一半

**症状一 · Test 红**（`TestAcceptanceVersionIsNotBehindLatestRelease`）：

```
能力矩阵验收基线 2026.12.08 早于最新发布 2026-12-17（1.6.74）：发版时必须复核矩阵并同批更新
```

`handlers/capability/handler.go:17` 的 `acceptanceVersion` 停在 v1.6.73 复核后的 `2026.12.08`，而 v1.6.74 的发布日是 `2026-12-17`。守卫按设计工作——它就是要拦下「发版未复核能力矩阵」。

**症状二 · Version Truth 红**：canonical 版本取自 `git describe --tags --abbrev=0`，而 **`v1.6.74` tag 从未创建**（`git ls-remote --tags origin` 确认远端最大 tag 仍是 `v1.6.73`），canonical 因此停在 `v1.6.73`，10 个已推进到 `1.6.74` 的版本表面被逐条判漂移。

**共同源头**：PR #321（`chore(release): 发布 v1.6.74`）只完成了「对齐 10 个版本表面」这一件事，既没复核能力矩阵，也没打 tag。而「发版必复核矩阵 + 必打 tag」此前**只存在于 runbook 与人的记忆里**，没有任何机器在发版提交上检查过。

这不是新问题——同一个坑已复发五次：

| 版本 | 复发表现 | 当轮补救 |
|:---|:---|:---|
| v1.6.60 | 基线早于发布日 | `76e1708ca` 统一版本口径 |
| v1.6.61 | 基线早于发布日 | `830efdd98` 复核矩阵 |
| v1.6.72 | 基线早于发布日 | `765e0421d` 版本对齐时复核 |
| v1.6.73 | 基线早于发布日 | PR #213 `553e971d1` 复核矩阵 |
| **v1.6.74** | **基线早于发布日 + tag 缺失** | **本轮** |

v1.6.73 当时的 PR #213 commit body 已写明「缺的只是『发版时重新确认矩阵』动作，不是测试过严」——但那个动作没有被固化成任何可执行检查，于是下一次发版原样复发。

### 22.3 本轮切片：必修 + 防复发

**① 必修（能力矩阵复核）**——按发版要求重新对账，**不是只改日期**：

| 复核项 | 机械取证 | 结论 |
|:---|:---|:---|
| registry 成熟度 / pilotReason / GA 判定 | `git diff v1.6.73..origin/main -- itsm-backend/handlers/capability/` 仅 `acceptanceVersion` 一行变化 | **零变化** |
| README 成熟度等级 | 15 行按「\| 能力 \| 可用/预览 \|」逐行机械比对（v1.6.73 vs origin/main） | **零等级变化**（仅说明文本扩写） |
| 商业契约 | `git diff v1.6.73..origin/main -- docs/product/itsm-commercial-capability-contract.md` | 仅基线日期一行 |
| v1.6.74 实际内容 | 工单审批归属校验、知识评审分页与版本冲突保护、人工服务履约、工作流多版本配置、跨租户收窄 | 域内加固 / API 契约新增，**不构成成熟度晋升** |

故基线推进到 `2026.12.17`，三处同改（`handler.go` / 商业契约 / `current-state.md`）；**未改动任何成熟度等级、未放宽任何断言**。

**② 防复发（机器守卫）**——新增 `scripts/check-release-completeness.js`：一个版本要算发版完成，必须同时满足 ①10 个版本表面对齐该版本 ②能力矩阵验收基线不早于该版本发布日（且与商业契约同源）③该版本 git tag 已存在；三者缺一即 fail-closed 并打印可操作文案。

两处接入：
- `scripts/prepare-release.sh`——**在打 tag 之前**拦截「能力矩阵没复核就发版」（`--expect-tag-pending` 跳过 tag 维度，因为此时 tag 尚未创建是合法顺序）；
- `.github/workflows/docs.yml` 的 `Version Truth` job——CI 里校验前两项（同样用 `--expect-tag-pending`），并把新脚本加进该 workflow 的 `paths:` 门控（漏列则改脚本不触发 job，等于没接）。

**③ 顺带修掉一处假绿路径**——`check-version-consistency.js` 为被姊妹守卫复用而导出 `SURFACES`/`readSurface` 时，一度写成 `if (module.exports) { exports } else { main() }`。但 CommonJS 模块**永远**有 `module.exports`，于是 `main()` 永不执行，脚本退化成静默 `exit 0` 的假绿：实测表面全是 `1.6.74`、canonical 是 `v1.6.73`，守卫却报「通过」。改用 `require.main === module` 判定，并补 2 条回归用例把这条假绿路径钉死。

> 🔴 复用判据：**「守卫存在」≠「守卫生效」**。本轮第二次实测到这一族——而且这次的假绿形态极其隐蔽：退出码 0、无任何输出、CI 上表现为「绿」。判据是「把守卫的关键判定中和掉，看它是否还红」，而不是「跑一遍看它绿不绿」。

**④ CI 实测暴露的第二处「接上了但没跑」**——首轮 PR #323 的 `Version Truth` job 日志里，`##[group]Run` 只有 checkout / setup-node / resolve-canonical / check-version-consistency 四步，**我新接的完备性守卫与两个守卫测试全部消失**。根因：`check-version-consistency.js --strict` 在 tag 未创建时 `exit 1`，GitHub Actions 立即中止该 job，其后步骤根本没执行。**「把守卫写进 workflow 文件」只是文件层面接上了，实际一次都没跑。** 修法：把会失败（exit 1）的检查移到 job 最后，其余提前；既有的红不因调序而消失，只是不再掩盖其它检查。

### 22.4 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 口径 | 结果 | 说明 |
|:---|:---|:---:|:---|
| 红前置：`node scripts/check-version-consistency.js --canonical=v1.6.73 --strict`（修复前） | 本地真实执行 | FAIL（精确红） | 与 CI 日志逐字同一批 10 条 FAIL，exit 1 |
| 红前置：`go test ./handlers/capability/ -run TestAcceptanceVersion -count=1`（修复前） | 本地真实执行 | FAIL（精确红） | 消息逐字「能力矩阵验收基线 2026.12.08 早于最新发布 2026-12-17（1.6.74）」 |
| 绿后置：`go test ./handlers/capability/ -count=1`（整包） | 本地真实执行 | PASS | `ok ... 0.068s` |
| 绿后置：完备性守卫（实仓，`--expect-tag-pending`） | 本地真实执行 | PASS | 「发版完备性检查通过（版本 1.6.74，发布日 2026-12-17，tag 待创建）」 |
| 完备性守卫测试 7 例 | 本地真实执行 | PASS | 版本推导 / 能力基线早于发布日 / 商业契约不同源 / 版本表面对齐 / `--version` 指向非最新条目 / CHANGELOG 缺失 fail-closed / 无带日期条目 fail-closed |
| 版本守卫测试 7 例（含新增 2 例回归） | 本地真实执行 | PASS | 7/7 |
| 全部脚本守卫测试 | 本地真实执行 | PASS | 152/152 |
| 反向验证①：中和能力基线日期判定 | 本地真实执行 | FAIL（精确红）后 `cp`+`cmp` 逐字恢复 | 仅用例 2 变红，其余 6 例绿（判别力独立） |
| 反向验证②：中和商业契约同源判定 | 本地真实执行 | FAIL（精确红） | 仅用例 3 变红 |
| 反向验证③：中和版本表面对齐判定 | 本地真实执行 | FAIL（精确红） | 仅用例 4 变红 |
| 反向验证④：重新引入假绿路径（`module.exports` 分支吞掉 `main()`） | 本地真实执行 | FAIL（精确红） | `DIRECT_EXIT=0` 而表面 `1.6.74` ≠ canonical `v1.6.73`；5 例变红，恢复后 7/7 绿 |
| 在途 PR 三方冲突（#320 / #322） | 本地真实执行 | PASS | `git merge-tree --write-tree` 对两个 PR 均无冲突（`CHANGELOG.md` / `defect-backlog.md` 虽同文件，但插入锚点不同） |
| 真实 PG 集成 / Playwright E2E | 未执行 | NOT_RUN | 纯版本与文档面变更，零业务行为变化；本分支未部署 |
| CI 实测：PR #323 首轮 `backend-ci/Lint` | 远端实证 | FAIL（**本轮引入**，已修） | 红在 `check-shell-var-boundary.sh`：`scripts/prepare-release.sh:159: $COMPLETENESS_CHECKER` —— 中文逗号被 bash 当作变量名的一部分，`set -u` 下抛 unbound variable 掩盖真实失败；改 `${COMPLETENESS_CHECKER}` 后转绿 |
| CI 实测：PR #323 首轮 `Version Truth` | 远端实证 | FAIL（tag 缺失，**需人工授权**） | 10 个版本面全 FAIL，canonical 停在 `v1.6.73`；`v1.6.74` tag 未创建 |
| CI 实测：PR #323 第二轮 `Test` | 远端实证 | **SUCCESS** | 核心修复在 CI 上确认生效（能力矩阵守卫转绿） |
| CI 实测：PR #323 第二轮 `Lint`/`Build`/`Frontend`/`Fresh install`/`GA Gate` | 远端实证 | SUCCESS | 变量定界修复后全绿 |

### 22.5 未解决与下一轮建议

1. **`v1.6.74` tag 仍未创建** → `docs / Version Truth` 在打 tag 前必然仍红。打 tag 属发布动作（触发 `release.yml` 构建产物与镜像），按协议不擅自执行；需人工授权后执行 `scripts/prepare-release.sh v1.6.74 --tag-only`，并复核 main 上该 job 转绿。这是本轮唯一未闭合项。
2. 本 PR 经人工审批合并后，需在**最新 main 上**复跑 `node scripts/check-release-completeness.js`（不带 `--expect-tag-pending`）确认三条件全绿。
3. `prepare-release.sh` 现在会先跑完备性守卫再打 tag——需在真实发版日验证一次（NOT_RUN，本轮无发版窗口）。
4. QA-0341（事件优先级矩阵）待产品拍板；QA-0305 场景 A–G E2E 需 prod 重建 + 部署授权。

---

## 23. main 两处 required check 真红：Swagger 契约漂移 + gofumpt 格式（V4.0 r108 / QA-0349，基准 `origin/main = 8f6f90c11`，2026-12-17）

> 隔离树 `/private/tmp/itsm-r108-main-ci-red-20261217`（分支 `fix/v4-r108-main-ci-red`，后被临时清理，2026-12-18 于主树 `.worktrees/r108` 重建同一分支继续更新本报告）；主树 7 项并行 WIP 全程只读未碰。审计方法：先查 main CI 实际结论，再回 `origin/main` 源码/生成物双向取证，不采信历史文档的「已绿」声明。远端 CI 复核：2026-12-18 核实 PR #324 全套检查 28 pass / 2 skip（详见 §23.4）。

### 23.1 发现方式：main CI 实证，非命名推断

开工时 `gh api repos/heidsoft/itsm/actions/runs?branch=main` 显示最新提交 `8f6f90c110` 上两条真红（且前一次 `aa2ba732f8` 同样红 = 持续存在，非新抖动）：

| run | workflow | job | 结论 | 根因（取自 job 日志） |
|:---|:---|:---|:---:|:---|
| `50040502265` | backend-ci | `Lint` | **failure** | `Run 'gofumpt -w .' to fix formatting`；diff 命中 `handlers/ai/conversation_tenant_guard_test.go`、`internal/services/report_export_service.go` |
| `50040502419` | api-contract-check | `Swagger Docs Freshness` | **failure** | `itsm-backend/docs is stale`；重生成 diff 显示 `/api/v1/analytics/export` → `/api/v1/tickets/analytics/export` |

`main` 分支保护必需检查含 `Lint`（`backend-ci`），因此第一条红**阻塞全部在途 PR**（开工时 #320/#322 均 CONFLICTING/DIRTY，CI 无法转绿）。这是当前对商业交付影响最大的真实 P0：任何修复 PR 都无法合入 main。

### 23.2 根因：源码已改、生成物/格式未同步，两份守卫按设计工作

**① Swagger 契约漂移**：`f03819414`（fix reports）把导出端点的注解与路由从 `/api/v1/analytics/export` 改为 `/api/v1/tickets/analytics/export`——源码三处权威一致：`handlers/analytics/handler.go:38` 的 `@Router`、`router/ticket_routes.go:304` 的注册、`handlers/analytics/export_format_contract_test.go` 的契约测试，全部是新路径；但 `docs/{swagger.json,swagger.yaml,docs.go}` 停在旧路径。`Swagger Docs Freshness` job 用 `swag init` 重生成后 `git diff --exit-code` 检出漂移，fail-closed。守卫本身正确，问题在合入时漏跑 `make swagger-gen`。

**② gofumpt 格式**：`6d6eb37e6`（fix ai）与 `b92a46279`（fix reports）合入的两个文件未过 gofumpt——`conversation_tenant_guard_test.go` 的 `testing` import 落在错误分组、`report_export_service.go` 的两个方法间缺空行。`Lint` job 的 gofumpt v0.7.0 检出，fail-closed。

两份都是**生成物/格式与源码的同步缺口**，零业务逻辑缺陷；但挂在 main required check 上即为交付阻塞。

### 23.3 本轮切片：同步生成物 + 格式化，最小修复

| 文件 | 改动 | 语义 |
|:---|:---|:---:|
| `itsm-backend/docs/swagger.json` | `/api/v1/analytics/export` → `/api/v1/tickets/analytics/export`（含端点描述块重排，+68/−68 对称） | 纯契约路径同步 |
| `itsm-backend/docs/swagger.yaml` | 同上（+44/−44 对称） | 纯契约路径同步 |
| `itsm-backend/docs/docs.go` | 同上（+68/−68 对称） | 纯契约路径同步 |
| `handlers/ai/conversation_tenant_guard_test.go` | `testing` import 归位到标准库组 | 纯格式 |
| `internal/services/report_export_service.go` | 两个方法间补空行 | 纯格式 |

零 schema / 迁移 / 路由 / 权限码 / API 契约（路径以源码为准，生成物只是对齐）/ 前端 / 业务逻辑变更。修复方式严格复用 CI 同源命令：`go run github.com/swaggo/swag/cmd/swag init -d . -g main.go -o docs --parseDependency --parseInternal`（go.mod pin 版本）+ `gofumpt v0.7.0 -w`。

### 23.4 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 口径 | 结果 | 说明 |
|:---|:---|:---:|:---|
| main CI 实证：`backend-ci/Lint`（run 50040502265） | 远端实证 | FAIL（修复前） | `Run 'gofumpt -w .'`，diff 命中两文件 |
| main CI 实证：`Swagger Docs Freshness`（run 50040502419） | 远端实证 | FAIL（修复前） | `docs is stale`，路径漂移 |
| 红前置① `gofumpt -l` 两文件（修复前） | 隔离树真实执行 | FAIL（精确红） | 两文件逐字被列出，与 CI 同一批 |
| 红前置② `swag init` 重生成后 `git diff`（修复前） | 隔离树真实执行 | FAIL（精确红） | diff 逐字显示旧→新路径，与 CI 日志一致；3 文件 +90/−90 |
| 绿后置① `gofumpt -l` 两文件（修复后） | 隔离树真实执行 | PASS | 0 文件输出，exit 0 |
| 绿后置② 全后端 `gofumpt -l .` | 隔离树真实执行 | PASS | 0 文件 |
| diff 对称性审查 | 隔离树真实执行 | PASS | 三件套每个变化行 +N/−N 对称，仅一处路径变更，无意外内容 |
| `git diff --check` | 隔离树真实执行 | PASS | 无空白错误 |
| `go build ./docs/`（swagger docs.go 语法） | 隔离树真实执行 | PASS | EXIT=0，3s |
| `gofmt -e` 两改动文件语法检查 | 隔离树真实执行 | PASS | 两文件均 EXIT=0 |
| `go build ./...` 全量 / `go test`（受影响包，本机） | 本机隔离树尝试 | BLOCKED（本机环境） | 本机 12 个并发编译进程 + `Pages free=1660` + swap 5 亿次，内存 thrashing；单包编译卡 20min 无输出（非断言红、非断言失败） |
| `Build` / `Test`（远端 CI，同一 diff `47d6e26d8`） | 远端实证 run `50082962569` | **PASS** | Build 2m37s、Test 14m29s 全 pass；按判据「本机负载拖住时远端同 diff success 为等价结论」覆盖上一行本机 BLOCKED |
| 反向验证：swagger 三件套还原为旧路径 → CI 判定 | 逻辑等价 | FAIL（精确红） | 红前置②即反向证据（HEAD 旧态 + 重生成 = diff 红） |
| 反向验证：两文件还原为未格式化 → `gofumpt -l` | 逻辑等价 | FAIL（精确红） | 红前置①即反向证据 |
| 真实 PG 集成 / Playwright E2E（本地） | 未执行 | NOT_RUN | 纯生成物与格式变更、零业务行为变化；本分支未部署 |
| `Real PostgreSQL integration guards` / `Fresh install · empty volume`（远端 CI） | 远端实证 run `50082962703` / `50082962653` | **PASS** | 分别 4m49s / 5m50s pass；本地未跑但远端同 diff 已覆盖 |
| PR #324 全套 required check（合并前） | 远端实证 | **PASS（28 pass / 2 skip）** | 本轮两处修复目标均远端转绿：`Lint` pass 7m47s（run `50082962569`）、`Swagger Docs Freshness` pass 32s（run `50082962649`）；另 Build / Test / Frontend / GA Gate·Approved / Docs Gate / Secret Detection / Version Truth 全 pass；`Deploy GitHub Pages`、`Go Security Scan` 预期 skipping |
| PR #324 合并态 | 远端实证 | BLOCKED（仅 review） | OPEN / base=main / MERGEABLE；GitHub 禁自批，required approving review=1，非检查红 |

### 23.5 未解决与下一轮建议

1. **根因是流程而非守卫**：两份守卫都在 CI 上按设计工作，问题在于这些提交合入 main 前漏跑 `swagger-gen` / `gofumpt`。可考虑在 PR 合并门禁加一条「改 handler 注解必须带 swagger 生成物」的前置（但需在下一轮评估是否会与现有 Freshness job 重复）。
2. **PR #324 head CI 已全绿**（2026-12-18 核实：28 pass / 2 skip，本轮两处修复目标 `Lint` 与 `Swagger Docs Freshness` 均远端转绿）。但 PR head 绿 ≠ main 绿：经人工审批合并后，仍需在**最新 main 上**复核这两条 job 转绿（参考 r100 教训）。当前 BLOCKED 仅因 GitHub 禁自批（required approving review=1），非检查红；**本 PR 未合并、未部署、未打 tag、未迁移**。
3. 开放 PR #320/#322 长期 CONFLICTING（CHANGELOG 同锚点 + 基线过旧），需作者 rebase；本 PR 不改变其状态。
4. QA-0341（优先级矩阵）待产品拍板；QA-0305 场景 A–G E2E 需 prod 重建 + 部署授权。


---

## 25. 工单视图 creator 富化跨租身份泄漏（V4.0 r111 / QA-0352，基准 `origin/main = 8f6f90c11`，2026-12-18）

### 25.1 本轮开场真实状态（动手前必查）

| 项 | 实测结论 | 证据 |
|:--|:--|:--|
| 远端 main HEAD | `8f6f90c11`（两次 fetch 未推进） | `git fetch origin` + `git rev-parse origin/main` |
| 本地工作树 | `main@8f6f90c11`，9 项他人 WIP | 全程只读未碰；隔离树 `.worktrees/r111-view-creator` |
| main required check 双红 | **仍在**：run `50040502265`/`50040502419` 均 `completed/failure`，head=`8f6f90c11` | `gh api actions/runs/<id>`；根因见 §23，修复 PR #324 至今**未合并** |
| 开放 PR | 7 个（#320/#322 CONFLICTING；#324/#325/#326/#327/#328 MERGEABLE 但 BLOCKED 因仓库禁自批） | `gh pr list --state open` |
| 开放业务功能 P0 | 0（QA-0303/0326/0342-entgen 均已合入 main） | 逐项回 `origin/main` 核验 |
| 新发现同族 CI 红 | #327/#328 的 `Lint`/`Swagger Freshness` 红 = 继承 main 双红（非各自引入） | `gh api jobs/<id>/logs`：红在 `handlers/ai/conversation_tenant_guard_test.go`、`internal/services/report_export_service.go` swagger 路径 `/analytics/export` |

**任务选择判据**：唯一开放 P0（main 双红）已由 PR #324 修复、卡人工审批，不重复修；QA-0341 属产品决策、QA-0305 E2E 需 prod 重建 + 部署授权，均不可擅自做。按任务书 3.2 节「任何用户不能访问其他租户数据」的核心要求，从正在收敛的读面富化越权家族（QA-0345/0346/0350/0351）中锁定**唯一未被认领**的同类缺口 `ticket_view`（无 worktree / 无 PR，既有跨租户测试只覆盖视图内容隔离、未覆盖 creator 身份富化），作为本轮最小可验收纵向切片。

### 25.2 问题复现（修复前真实执行）

- **构造**：租户 A 的共享视图（`is_shared=true`），`created_by` 用裸 FK 指向租户 B 用户（ent `Create` 不校验 edge 对端租户），模拟历史跨租数据 / 主键复用。
- **动作**：以租户 A reader 读 `GET /api/v1/tickets/views` 与详情。
- **实测响应（红前置逐字）**：两处 `creator` 均含 `{"username":"view-b-stranger","name":"Stranger B","email":"view-b@example.com","role":"super_admin"}` —— 三个身份标记断言全部命中失败；同租 creator 正控制用例绿。测试有判别力，非「一律清空」式假绿。

### 25.3 根因与影响范围

- **根因**：读面富化越权（与 QA-0350 同族）。主查询带 `ticketview.TenantID` 谓词正确；展示用 creator 走裸 `User.Get` / 无参 `WithCreator()`，漏带租户谓词。两个权威源不一致，主查询安全掩盖富化泄漏。
- **影响范围**：`ListTicketViews` / `GetTicketView` 的共享视图读面（同租他人可见），以及 `CreateTicketView` / `UpdateTicketView` 的响应回显。泄漏面为 `dto.UserResponse` 的 `Username`/`Email`/`Name`/`Role`。
- **严重程度**：P1（读面跨租身份泄漏；不构成写越权或租户数据篡改，与家族同级）。
- **边界**：`createdBy` 裸数值 ID 口径不变（非身份信息）；视图内容/配置始终受主查询租户谓词保护。

### 25.4 修复方案与依赖关系

- 新增 `scopedCreator(ctx, creatorID, tenantID)` 单一判据：`User.Query().Where(ID, tenantID).Only`，查不到（跨租/已删除）返回 nil 并告警，`omitempty` 省略 creator。
- 两处 `WithCreator()` → `WithCreator(func(q){ q.Where(user.TenantID(tenantID)) })`。
- 四处裸 `User.Get`（含 Create 的认证 userID，防身份上下文错配）统一收敛到 `scopedCreator`。
- **依赖**：零新增依赖；复用既有 `dto.ToTicketViewResponse` 的 `creator == nil` 分支；与在途 #324/#326/#327/#328 零文件重叠、零 schema/路由/权限码冲突。

### 25.5 测试报告

| 项 | 类型 | 结论 | 说明 |
|:--|:--|:--|:--|
| 红前置（修复前新用例） | 本地真实执行 | FAIL（精确红） | 列表/详情两子用例命中三个身份标记；同租正控制绿 |
| 修复后 `go test ./handlers/ticket_view/ -count=1` | 本地真实执行 | PASS | 0.236s，整包绿 |
| 反向验证①：摘除两处 `WithCreator` 租户谓词 | 本地真实执行 | FAIL（精确红） | 列表/详情两子用例重新泄漏 |
| 反向验证②：`scopedCreator` 中和回裸 `Get` | 本地真实执行 | FAIL（精确红） | 两子用例重新泄漏，判别力与①独立 |
| 恢复逐字性 | `cmp` | PASS | 两路恢复均 BYTE_IDENTICAL，sha=`e1b5209b…` |
| 哨兵（裸 `Get` / 无参 `WithCreator`） | grep | PASS | 0 命中 |
| gofumpt v0.7.0（CI 版）/ vet | 本地真实执行 | PASS | 无输出 / exit 0 |
| `go build ./...`（限流） | 本地真实执行 | 见提交前复核 | `-p 1 GOMAXPROCS=2` |
| 真实 PG 集成 / Playwright E2E | 未执行 | NOT_RUN | 分支未部署、零前端改动；SQLite 内存库 HTTP 全栈夹具（router+JWT+handler+service+ent）已覆盖判别路径 |
| CI 实测：`frontend-ci`/`fresh-install-gate`/`ga-gate`/`docs-gate`/`docs`/`test-coverage-guard`/`Security Scan` | 远端实证 | SUCCESS | 7 个 workflow 全绿（PR #329 head `dff871982`） |
| CI 实测：`backend-ci / Lint` | 远端实证 | FAIL（**既有红**，非本轮引入） | 红在两文件 gofumpt：`handlers/ai/conversation_tenant_guard_test.go`、`internal/services/report_export_service.go`，与 main 基线 run `50040502265`、在途 #327/#328 逐字一致；本 PR 零触碰这两文件；修复在 PR #324（未合并） |
| CI 实测：`api-contract-check / Swagger Docs Freshness` | 远端实证 | FAIL（**既有红**，非本轮引入） | 红在 swagger 旧路径 `/api/v1/analytics/export` → `/api/v1/tickets/analytics/export`，与 main 基线 run `50040502419`、`§23` 逐字一致；修复在 PR #324（未合并） |
| PR 状态 | 远端实证 | OPEN / MERGEABLE / base=main | BLOCKED 仅因仓库禁自批；与 #327/#328 在 CHANGELOG/台账段末有同锚点冲突（历史已知结构性问题，合并时保留双方即可），审计 §25 用独立编号不冲突 |

### 25.6 未解决与下一轮建议

1. **main required check 双红（QA-0349 / §23）仍未闭合**：PR #324 修复已就绪、卡人工审批（仓库禁自批）。合并后须在**最新 main 上**复核 `Lint` 与 `Swagger Freshness` 转绿（PR head 绿 ≠ main 绿）。
2. 读面富化越权家族（QA-0345/0346/0350/0351/0352）五个 PR 全部 BLOCKED 卡人工审批——建议人工批量审批收敛，这是当前交付的**唯一瓶颈**，非缺功能。
3. QA-0341（事件优先级矩阵）待产品拍板；QA-0305 场景 A–G E2E 需 prod 重建 + 部署授权。
4. 下一轮可横切排查其它域的裸 `User.Get` 展示富化（如 `handlers/common/service.go:338`、`handlers/escalation_matrix`），确认是否同族未认领；动手前须回 `origin/main` 核验并避开在途 worktree。

---

## 34. QA-0360 基础设施故障伪装成凭证错误（V5.2 r121 · 自动化触发，基准 `origin/main@8f6f90c11`，2026-12-19）

### 34.1 阶段零：真实基线核验（先查事实，不读工作树主树）
- `origin/main = 8f6f90c11`（**未推进**），本地主树停在 `4bc700348`（他人 r116 的 1 个未推送提交）+ 18 项他人 WIP，全程只读未碰；隔离树 `.worktrees/r121-auth-infra` 基于 `origin/main`。
- **开放 PR 10 个**（#320/#322/#324/#325/#326/#327/#328/#329/#330/#331），全部 `MERGEABLE/BLOCKED`，**瓶颈仍是仓库禁自批**；main 双红（`backend-ci/Lint` + `api-contract-check/Swagger Docs Freshness`，head 均 `8f6f90c11`）的修复在 **PR #324**，该 PR head `5b23abb74` 实测 **31 项 check success**（含 Lint / Build / Test / Swagger Docs Freshness / GA Gate），仅因 review=0 阻塞。
- **本轮不重复修 #324、不擅自合并**（无人工授权）。业务功能 P0 已全部清空（历史 QA-0303/0326/0342-entgen/0347 均已修或修复在途）。

### 34.2 切片选择：为什么是 QA-0360（诚实定级）
- QA-0360 在台账登记为 **P2**，本轮如实按 P2 处理，**不冒充 P0**。选它的唯一理由：它是当前**代码仍在最新 main、且无任何 worktree/PR 认领**的真实缺陷（全分支 grep 确认只出现在审计/验收文档，无 `fix/*` 分支）。其余候选均已认领：QA-0352/0350/0351→#327/#328/#329、QA-0345/0346→#320/#322、QA-0358→`fix/v5-r120-unique-constraint-409`、QA-0359→`fix/v5-r118-qa0359`、QA-0362→`fix/v5-r118-domain-consistency`、QA-0363/0354→#331、QA-0357→r117 隔离树 `c81f4e2bc`。
- 缺陷本质：`handlers/common/service.go` 的 `Login` 把 DB 查询错误**一律**折叠成 `invalid credentials` → handler 返回 401「用户名或密码错误」。数据库宕机/连接断开这类**基础设施故障被伪装成凭证错误**，运维会误判为撞库或用户输入错误，掩盖真实根因；前端也不会触发「服务不可用」提示。

### 34.3 复现（红前置，真实执行）
- 复用同包 `loginService` / `newLoginTenant` / `newLoginUser` 装配，新建 `login_infra_error_test.go`：`infraDownLoginContext` 建好租户+用户后 `client.Close()` 关闭底层 DB，令 ent 查询返回驱动错误（`sql: database is closed`，**非** `ent.NotFoundError`）。
- 红前置实测：`TestLoginDBDownReturns503` / `TestLoginDBDownTenantCodeReturns503` 均得 `expected 503, actual 401`，响应体 `{"code":2001,"message":"用户名或密码错误"}`；负控制 `TestLoginUnknownUserStill401`（用户确实不存在）PASS。

### 34.4 修复（最小可行，零 schema/迁移/路由/权限码/API 契约/前端）
- `service.go`：新增哨兵 `ErrAuthInfrastructure`；`Login` 三处 DB 查询按 `ent.IsNotFound(err)` 区分——**NotFound=真·凭证缺失**保持 401 防枚举；其余错误（tenantCode 解析 / username 全库查 / 指定租户查）包装为 `ErrAuthInfrastructure` 并返回。
- `handler.go`：`errors.Is(err, ErrAuthInfrastructure)` 分支 → 记录真实错误到服务端日志 + `common.Fail(c, ServiceUnavailableCode=5003, "认证服务暂时不可用，请稍后重试")`。原始驱动错误只进日志，不进响应（避开 error-leak 棘轮）。
- **不变式**：{用户/租户不存在、密码错误、账户锁定} → 401（防枚举不变）；{连接断开/驱动错误} → 503 + 安全文案 + 日志根因。

### 34.5 测试报告（区分 PASS/FAIL/BLOCKED/NOT_RUN）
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

### 34.6 交付与未闭合
- 改动 3 文件：`handlers/common/service.go`、`handlers/common/handler.go`、新增 `handlers/common/login_infra_error_test.go`。零生成物/路由/schema/迁移变更，无需 authz-gen / swagger-gen。
- 创建 PR 供人工审查（不合并/不部署/不打 tag/不迁移）；回滚点 `8f6f90c11`。
- **真正阻塞商业交付的仍是流程**：main 双红修复在 #324、10 个在途 PR 全卡人工审批。本轮未增 PR 数量以外的流程改动——需人工优先审批 #324 解除 required check，再按序收敛跨租富化 PR。
- 下一轮建议：①人工审批 #324 → 最新 main 复核 Lint+Swagger 转绿；② QA-0341 产品拍板；③ QA-0305 场景 A–G E2E（需 prod 重建+部署授权）。

---

## 35. 全量现状审计 + 交付级 P0 闭环核验（V6.9 r134 · 自动化触发，基准 `origin/main@158329ec4a`，2026-12-20）

### 35.1 阶段零：真实基线核验（先查事实，不读工作树主树）
- `origin/main = 158329ec4a731e684388996b09cd62e3252de47b`（**较历史轮次的 `8f6f90c11` 已大幅推进**）。本地主树停在 `1c23e2e56`（落后 main）+ 他人 WIP（`handlers/bpmn/ai_generator.go`、`workflow.go` 2 个修改 + 9 个未跟踪文件），全程只读未碰；隔离树 `.worktrees/r134-audit-20261220` 基于 `origin/main`，账本 `2026-12-20-r134-audit`。
- **历史交付级 P0「main 双红」已闭环**：`git show` 取证 PR **#324 已于 2026-12-19T02:28:59Z 合并**（merge commit `0a21684bc`），标题「同步 swagger 契约路径并格式化两文件，消除 main 两处 required check 红」。main HEAD `158329ec4a` 的 14 项 check-runs 实测 **全 success/skipped**（Deploy GitHub Pages / Docs Gate ×3 / NPM Security Audit / Trivy ×2 / Secret Detection / Go Vulnerability Check / pnpm Lockfile Guard / Version Truth / Script Guard Tests 等），**无一 FAIL**。§22/§23/§34 反复记载的阻塞项已不复存在。
- **开放 PR 从历史峰值 18 骤降到 1**（仅 #349）；开放 Issue = 0。跨租富化族（#320/322/327/328/329）、双红修复 #324、门禁强化 #331、预览加固 #325、转问题幂等 #337、台账回填 #348 等均已合入。PR 积压瓶颈已实质性缓解。

### 35.2 当前唯一红点：#349 的 `GA Gate · Approved` 精确归因
- 唯一开放 PR **#349**（`f(v5-r120-l1-e2e-alignment)`，head `029bc2227`，2026-12-19T23:29 rebase main）`mergeable=MERGEABLE` 但 `mergeStateStatus=UNSTABLE`；其 22 项 check 中 **21 项 success/skipped，仅 `GA Gate · Approved` = failure**（run `50505740588`，job `155838753044`）。
- **取证 L1 层 71 例：68 passed / 3 failed**。逐例定性（均非产品业务缺陷）：
  1. `happy-path.spec.ts:231` 变更「创建→提交」期望 200 实得 **409**：`SubmitChange` service（`handlers/change/service.go:615-620`）对非 draft 状态返回 `ConflictCode`。测试体硬编码 `approver_ids: [1]`，而创建人 admin 即 id=1 → 命中「创建人不能审批自己提交的变更」防自审保护（同文件 `:675`）。**产品行为正确**，测试夹具需换非创建人审批人。
  2. `happy-path.spec.ts:337` CMDB 创建 CI 类型期望 200 实得 **403**：`CreateCIType`（`handlers/cmdb/production_service.go:152`）经 `ResolveTenantID` + 权限中间件；403 是 CSRF/权限 fail-closed。测试用 `csrfHeaders` 每次重取 token，长期运行栈上易触发 rotate 竞态。**契约问题非产品缺陷**。
  3. `ticket-flow.spec.ts:89` agent 更新状态：locator `'[class*="status"], select[name*="status"], [class*="select"]'.first()` 命中 `<col class="ant-table-selection-col">`，被 `ant-table-expanded-row-fixed` 拦截点击超时。**纯选择器问题**。
- **归属判定**：#349 的 merge-base 就是 main HEAD `158329ec4a`（基线不旧），它改了 13 个 E2E 文件把失败从 15 降到 3；`ticket-flow.spec.ts` 同时被 #349 与 `fix/v5-r119-e2e-fix` 认领，`happy-path.spec.ts` 虽无独立分支认领，但这 3 例同属「恢复 main L1 ga-gate 绿」这一个交付切片，且 #349 worktree 今晚仍活跃。本轮**不拆分、不抢认领**。
- **历史佐证**：#324 合并时 GA Gate 为 success（run `50431862831`）；是 d228c3e1e（#331，2026-12-19）把 L1 纳入 GA Gate 后，main 隐藏的 15 例 E2E 契约漂移才暴露。这是门禁覆盖面提升的**预期阵痛**，不是新引入的产品回归。

### 35.3 九方向回源码复核（不照搬文档，抽检关键路径）
| 方向 | 本轮核验动作 | 结论 |
|:---|:---|:---|
| 工单↔工作流状态机 | `SubmitChange`、`applyUpdate` 收敛分派、BPMN 发起人保护 | 已在 main，无新缺口 |
| AI 委托执行 | `handlers/ai` tool decision + RBAC + 审批 CAS（#325 加固） | 已在 main |
| 租户隔离 | 跨租读面富化族（#320/322/327/328/329）、SSO binding（#325）已合入 | 已在 main |
| 初始化幂等 | 首装门禁 + outbox 异步装配 | 已在 main |
| 通知可靠性 | outbox 幂等键 + 非事务退役 | 已在 main |
| Ent 生成 | `Ent generated code drift` check 在 #349 head = success | 无漂移 |
| 门禁完整性 | #331 全仓 Go 门禁 + E2E 三层体系已合入 | L1 暴露 3 例契约漂移（见 35.2） |
| 变更审批链 | #337 转问题并发幂等（FOR UPDATE 行锁）已合入 | 已在 main |
| 基础设施故障语义 | QA-0360（401→503）已合入 | 已在 main |

### 35.4 P0/P1 清单与修复依赖关系
- **业务 P0 = 0**：连续多轮（r101/r122/r125/r128 及本轮）独立回源码核验，无干净未认领的产品业务 P0。
- **交付级 P0 = 0**：main 双红已闭环，main CI 全绿；唯一红点 #349 GA Gate 归属明确的 E2E 修复切片，非本轮可独立交付项。
- **P1 候选**：QA-0341（首单自动分配产品拍板）、QA-0353（工单创建幂等键语义拍板）均需产品决策，非代码可自决；场景二/其它 E2E 需部署授权。
- **依赖链**：#349 合并（需人工审批，禁自批）→ main L1 ga-gate 恢复全绿 → 后续 PR 不再被 UNSTABLE 连坐 → 场景 A–L E2E（需 prod 重建+授权）→ QA-0341/0353 产品拍板。

### 35.5 本轮交付与未闭合
- **零业务代码/schema/迁移/路由/权限码/API/前端改动**。产出 3 文档：本审计 §35 + changelog fragment。日报 `output/v69-r134-daily-report-2026-12-20.md`（gitignored）。
- 创建 PR 供人工审查（不合并/不部署/不打 tag/不迁移）；回滚点 `158329ec4a`。
- 测试报告：静态核验（git show / gh api / grep 源码）PASS；真实 PG / Playwright / 部署 **NOT_RUN**（零业务变更，且 #349 栈数据已长期运行不宜复现）。
- **安全检查**：本轮未触碰凭据/secrets；`git diff --check` 净；敏感扫描 0。
- 下一轮建议：①人工审批 #349（唯一交付瓶颈）→ 最新 main 复核 L1 ga-gate 全绿；② #349 作者收口 3 例 E2E 契约漂移（换审批人夹具 / CSRF 写前重取 / locator 收窄到 `.ant-table-row`）；③ QA-0341/0353 产品拍板；④ 场景 A–L E2E 需 prod 重建+部署授权。

---

## 36. 全量现状审计 + #349 合并后 main 红点追踪（V7.0 r137 · 自动化触发，基准 `origin/main@df95c31ad`，2026-12-20）

### 36.1 阶段零：真实基线核验（先查事实，不读工作树主树）
- `origin/main = df95c31ad7d30a6b37448128ff7904d313a5c354`（较 §35 基准 `158329ec4a` 又推进 5 个提交：#349 e2e-alignment、#350 审计 §35、#351 规范重构、#352 contributing 修正、#353 trae rules）。本地主树停在 `1c23e2e56` + 他人 WIP（bpmn 2 改 + 9 未跟踪），全程只读未碰；隔离树 `.worktrees/r137-audit-20261220` 基于 `origin/main`，账本 `2026-12-20-r137-audit`。
- **开放 PR 由 §35 的 1 个变为 4 个，全为 draft**：#354（codex/v70-ga-smoke，e2e 契约）、#355（codex/v70-governance，规范）、#356（codex/v70-workflow，实例任务查询+模板授权）、#357（codex/v70-sla-recipients，告警收件人租户收敛）。开放 Issue = 0。
- **历史判据复核**：业务 P0 连续多轮为 0；历史交付级 P0「main 双红」(#324) 与 §35 记载的「#349 GA Gate 3 例」状态均已变化，本轮以最新 main 实测为准，不照搬 §35 结论。

### 36.2 关键发现：#349 合并后 main 上 ga-gate 仍红，但已从 3 例收敛到 2 例
- 最新 main HEAD `df95c31ad` 的 `ga-gate` run `50560910525` / job `156011031671` = **failure**（L1 层 71 例：69 passed / 2 failed）。逐例取证（job logs 逐字）：
  1. `happy-path.spec.ts:231` 变更「创建→提交审批」期望 200 实得 **409**：测试体硬编码 `approver_ids: [1]`，而创建人 admin id=1 → 命中 `SubmitChange` 反自审守卫（`handlers/change/service.go:615-620` 显式指定创建人拒绝 + `:675`）。**产品行为正确**（防自审 fail-closed），纯测试夹具问题。
  2. `ticket-flow.spec.ts:89` agent 更新状态：`statusSelect` locator `'[class*="status"], select[name*="status"], [class*="select"]'.first()` 命中错误元素，`click()` 超时 10000ms。**纯选择器问题**。
- **与 §35 的差异**：§35.2 记录的第 2 例 CMDB 403（CSRF 竞态）在最新 main run 中**已不再失败**——#349 合并后 L1 失败数 3→2，方向与 #349「修复 15 例」一致，属收敛而非回归。
- **归因定性**：两例均为 E2E 测试契约/选择器问题，非产品业务缺陷。main required check 红 = 交付级 P0（阻塞在途 PR 合并），但修复已就绪。

### 36.3 修复已认领：draft PR #354（并行会话，不抢）
- #354（`codex/v70-ga-smoke`，head `f3b2b6ad2c`，base=main，MERGEABLE）精确覆盖两例：
  - happy-path：动态创建带 `change_manager` 附加角色的独立审批人（≠创建人），`approverIds: [approverId]` + 断言 status 离开 draft；
  - ticket-flow：改用 `provisionRoleUser('agent','l1_agent')` 建独立工单、精确到 `#status` 弹窗选择器的 option 点击、PUT 响应回读 + 详情状态回读 `in_progress`。
- **CI 实证**：#354 head 22 项 check = 16 SUCCESS / 1 SKIPPED / **0 FAILURE**；`git merge-tree` 对 main 无冲突。即「#354 合流后 main ga-gate 可转绿」具备确定性证据。
- **纪律**：#354 属并行 v70 会话的活跃 draft，本轮**不拆分、不抢认领、不合并**（仓库禁自批 + 未获人工审批）。

### 36.4 九方向回源码独立复核（不照搬 §35）
| 方向 | 本轮核验动作 | 结论 |
|:---|:---|:---|
| 工单↔工作流状态机 | `ticket/service.go` `applyUpdate` 同事务分派 closed/resolved/reopen、状态即版本号 CAS | 已在 main，无新缺口 |
| 变更审批并发 | `change/repository_impl.go` `UpdateStatusCAS` + `SubmitApprovalRecordTx` 事务内幂等、approval chain 收口 | 已在 main |
| 变更自审守卫 | `SubmitChange` 显式创建人→409 不静默替换 + `excludeChangeApprover` | 已在 main（正确行为，E2E 夹具需跟进）|
| AI 委托执行边界 | `handlers/ai` tool decision + `HasResourcePermission` + 审批 CAS + dry_run 独立状态 | 已在 main |
| 租户隔离 | 裸 `User.Get` 全仓仅 3 处（auth/common/feishu 均认证或通知路径）、跨租富化族已合入 | 已在 main |
| SLA 时区/日历 | `LoadTenantLocation` + `ExcludeHolidays` + `extractBusinessHoursWindow` + 暂停/恢复 | 已在 main（历史路线图项已完成）|
| 初始化幂等 | checksum + source_checksum + fencing_token + `ON CONFLICT DO UPDATE` | 已在 main |
| 通知可靠性 | `MaxAttempts` 重试上限 + outbox 幂等键 | 已在 main |
| 权限/菜单统一 | `super_admin` 仅主角色不可叠加、tenant fail-closed、菜单来自 `/api/v1/auth/menus` 单一真源 | 已在 main |
| Ent 生成 | 无 schema 改动，无漂移 | 一致 |

### 36.5 P0/P1 清单与修复依赖关系
- **业务 P0 = 0**：九方向独立回源码核验，无干净未认领的产品业务 P0。
- **交付级 P0 = 1（已被认领）**：main HEAD `df95c31ad` 的 `ga-gate` required check 红（2 例 E2E 契约问题），修复在 #354 draft（CI 全绿、无冲突），待人工审批合并后需在**最新 main 上复核转绿**（PR head 绿 ≠ main 绿纪律）。
- **P1 候选**：QA-0341（首单自动分配）、QA-0353（工单创建幂等键语义）均需产品拍板，非代码可自决；场景二/其它 E2E 需真实接口与部署授权。
- **依赖链**：#354 人工审批合并 → 最新 main 复核 ga-gate 转绿 → 其余 3 个 v70 draft 逐个审查/合并 → QA-0341/0353 产品拍板 → 场景 A–L E2E（需 prod 重建+授权）。

### 36.6 本轮交付与未闭合
- **零业务代码/schema/迁移/路由/权限码/API/前端改动**。产出：本审计 §36 + changelog fragment。日报 `output/v7-r137-daily-report-2026-12-20.md`（gitignored）。
- 创建 PR 供人工审查（不合并/不部署/不打 tag/不迁移）；回滚点 `df95c31ad`。
- 测试报告：静态核验（git show / gh api / gh pr diff / merge-tree / grep 源码）PASS；真实 PG / Playwright / 部署 **NOT_RUN**（零业务变更，且 #354 E2E 已在其自身 CI 验证）。
- **安全检查**：本轮未触碰凭据/secrets；`git diff --check` 净；敏感扫描 0。
- 下一轮建议：①人工审批 #354 → 最新 main 复核 ga-gate 转绿（唯一交付瓶颈）；②审查/合并 #355/#356/#357 三个 v70 draft；③ QA-0341/0353 产品拍板；④ 场景 A–L E2E 需 prod 重建+部署授权。

---

## 37. 自动化规则 creator 读面跨租身份泄漏 + 交付级 P0 状态核验（V7.1 r138 · 自动化触发，基准 `origin/main@29eb9a34df`，2026-12-20）

### 37.0 阶段零：真实基线核验（不读工作树主树）
- `origin/main = 29eb9a34df40a9b6d4da450cbc1f64dcc3cb41f9`，较 §36 的 `df95c31ad` 推进 2 提交：`c82e7deaa`（#359 QA-0373 工单活动历史评论作者富化按租户收窄）、`29eb9a34df`（#358 = §36 审计文档）。本地主树停在 `1c23e2e56` + 他人 WIP，**全程只读未碰**；隔离树 `.worktrees/r138-automation-rule-tenant` 基于 `origin/main`。
- **开放 PR 5 个**（#354/355/356/357 四个 v70 draft + #360 r139 读面富化棘轮守卫），全部 `MERGEABLE`，Issue 0。
- **交付级 P0 状态纠正**：§36 记「main ga-gate run 50560910525 仍 2 failed、修复在 draft #354」。本轮实测：main HEAD `29eb9a34df` 的 ga-gate 在 `c82e7deaa` 的 run `50573777851` 仍 **2 failed**（happy-path 变更提交 409=创建人自审守卫、ticket-flow status locator 超时），与 §36 一致；但 **#354 已 rebase 到最新基线，head `f3b2b6ad2c7`，17 项 check 全 pass（含 `GA Gate · Approved` 14m0s pass），MERGEABLE**。其 diff 精确修复两处：①happy-path 动态建独立 `change_manager` 审批人（`approverId≠创建人`，避开反自审 409）、`approver_ids`→`approverIds` 对齐 DTO；②ticket-flow 用独立工单 + `#status` 精确弹窗定位 + `PUT` 响应与详情状态回读。均 E2E 测试契约问题，**非产品缺陷**；修复就绪、卡人工审批（仓库禁自批）。**本轮不重复修、不自批、不合并。**

### 37.1 切片选择：为什么是自动化规则 creator 富化（诚实定级 P1）
- 九方向回源码独立复核：工单 `applyUpdate` 同事务收敛、变更审批 CAS + 反自审守卫、AI `ExecuteTool` RBAC + 审批 CAS、裸 `User.Get` 富化家族、BPMN 发起人保护、初始化幂等、SLA 时区日历、通知重试上限、super_admin 主角色 + 菜单单一真源——**业务 P0=0、交付级 P0 修复在 #354 待审批**，无干净未认领 P0。
- 本轮取唯一**代码仍在最新 main、无活跃 worktree/PR 认领**的真实 P1：`internal/services/ticket_automation_rule_service.go` 的 `ListAutomationRules`/`GetAutomationRule` creator 富化。r133 曾认领该文件但租约过期 8h+、0 提交、无修复分支（放弃）；r140 当前只认领 `defect-backlog.md`（feishu assignee）；r139 守卫 PR #360 只做 23 处裸调用基线、明确「本轮不批量改写」。故本切片与活跃认领无冲突。
- 缺陷本质：`TicketAutomationRule.created_by` 是指向 User 主键的裸 FK（`ent/schema/ticket_automation_rule.go:43,62-66`，edge 无租户约束）。主查询带 `ticketautomationrule.TenantID(tenantID)` 正确，但展示富化另走无谓词 `WithCreator()` 与兜底 `User.Get(ctx, createdBy)`，两个权威源不一致；`dto.ToAutomationRuleResponse` 把 `UserResponse`（Username/Name/Email/Role）整包下发。历史跨租写入/主键复用留下「规则属 A 租、created_by 指 B 租用户」的脏引用，同租读者读列表/详情即 API 200 回显他租身份。与 QA-0346/0350/0351/0352/0368/0369/0370/0373 同族**第 11 例**。

### 37.2 复现（红前置，真实执行）
- 在既有 `ticket_automation_rule_service_test.go` 追加 `TestAutomationRuleCreatorTenantScope`：建 tenant A/B，B 下建用户 stranger（`Username=arule_stranger_b`/`Name=LEAK-Stranger-B`/`Email=arule-stranger-b@example.com`），A 下建 owner；以裸 FK 落两条 A 租规则（dirty 的 `created_by=stranger.ID`、clean 的 `created_by=owner.ID`）。
- 红前置实测：List/Get 两子用例精确红——`Expected nil, but got &dto.UserResponse{ID:1, Username:"arule_stranger_b", Name:"LEAK-Stranger-B", Email:"arule-stranger-b@example.com", Role:"agent"}`；同租正控制（clean→Owner-A）绿。

### 37.3 修复（最小可行，零 schema/迁移/路由/权限码/API 契约/前端）
- 新增单一判据 `scopedCreator(ctx, creatorID, tenantID)`：`User.Query().Where(ID, TenantID).Only`，查不到（跨租/已删除）留空 + Warn，绝不回退裸主键查询。
- 四处富化收敛：List/Get 的 `WithCreator()` → `WithCreator(func(q){ q.Where(user.TenantID(tenantID)) })`；List/Get 兜底 `User.Get` → `scopedCreator`；Create 的 `User.Get(userID)`、Update 的 `User.Get(updatedRule.CreatedBy)` → `scopedCreator`。
- **不变式**：同一读面的每条富化路径（eager-load + 兜底），必须按请求租户过滤；同租身份保留、他租身份留空。`createdBy` 裸 ID 口径与响应字段集合不变。

### 37.4 测试报告（PASS/FAIL/BLOCKED/NOT_RUN）
| 项 | 执行方式 | 结论 | 证据 |
|:---|:---|:---|:---|
| 红前置：List/Get 两子用例 | 本地真实执行 | FAIL（精确红） | 逐字回显 `LEAK-Stranger-B` / `arule-stranger-b@example.com` / `arule_stranger_b`；同租正控制绿 |
| 绿后置：两子用例 | 本地真实执行 | PASS | 0.06s，Warn 日志证实跨租富化被拒、同租正常 |
| 反向验证 A：中和两处 `WithCreator` 租户谓词（MATCH=2） | 本地真实执行 | FAIL（精确红） | 两子用例重新回显他租身份，判别力独立 |
| 反向验证 B：`scopedCreator` 中和回裸 `User.Get`（MATCH=1） | 本地真实执行 | FAIL（精确红） | 两子用例重新回显他租身份，与 A 独立 |
| 恢复逐字性 | `cmp` + sha256 | PASS | 两路恢复均 BYTE_IDENTICAL，sha=`19bfba29ff3c…` |
| 哨兵：目标文件裸 `User.Get(ctx` / `WithCreator()` | grep | PASS | 0 命中 |
| `go test ./internal/services/ ./internal/layering/` | 本地真实执行 | PASS | 110.369s / 4.272s，整包绿 |
| `go vet ./internal/services/` | 本地真实执行 | PASS | EXIT=0 |
| gofumpt v0.7.0（CI 版）/ `git diff --check` | 本地真实执行 | PASS | 两文件零命中 / 净 |
| 真实 PG / Playwright E2E / 部署 | 未执行 | NOT_RUN | 分支未部署、零前端改动；SQLite 内存库 HTTP 全栈夹具已覆盖判别路径 |
| CI 实测 | 未执行 | NOT_RUN | 本轮代码改动待 PR 后由远端 CI 验证 |

### 37.5 交付与未闭合
- 改动 2 文件：`internal/services/ticket_automation_rule_service.go`、`internal/services/ticket_automation_rule_service_test.go`（追加 1 测试函数）。零生成物/路由/schema/迁移/权限码/前端变更，无需 authz-gen / swagger-gen。
- QA-0377 对应 [PR #362](https://github.com/heidsoft/itsm/pull/362) 和回归测试 `TestAutomationRuleCreatorTenantScope`。飞书工单同步保留 QA-0375。发布说明分片为 `cl-20261220-a138a1f3.yaml`。
- 创建 PR 供人工审查（不合并/不部署/不打 tag/不迁移）；回滚点 `29eb9a34df`。
- **真正阻塞商业交付的仍是流程**：#354 全绿卡人工审批（唯一交付瓶颈，合并后须在最新 main 复核 ga-gate 转绿）；其余 4 PR 待审批。本轮未因任务书措辞虚构 P0。
- 下一轮建议：①人工审批 #354 → 最新 main 复核 ga-gate → 其余 PR 按序审查；② r139 守卫 #360 合并后，本轮消除的 4 处裸调用会使基线 23→更低，守卫只允许下降故无需改基线；③ QA-0341/0353 产品拍板；④ 场景 A–L E2E 需 prod 重建+部署授权。

## 38. 全量现状审计 + 交付级 P0 闭环核验（V7.1 r141 · 自动化触发，基准 `origin/main@cd024335f`，2026-12-20）

### 38.1 阶段零：真实基线核验（先查远端事实，不读工作树主树下结论）
- `origin/main = cd024335f94b164600a7c5c492ac7ad49f5e6590`（较 §36/§37 基准 `df95c31ad`/`29eb9a34d` 又推进：`#354` e2e 契约修复已合并为 `cd024335f`，另有 #358 审计 §36、#359 QA-0373 富化修复）。本地主树停在 `1c23e2e56` + 他人 WIP（bpmn 2 改 + 9 未跟踪），全程只读未碰；隔离树 `.worktrees/r141-audit-20261220` 基于 `origin/main`（干净），账本 `2026-12-20-r141-audit`。
- **开放 PR 6 个**：非 draft 3（#360 富化棘轮守卫、#361 飞书受指人租户、#362 自动化规则 creator 富化，均 MERGEABLE/BLOCKED 禁自批）；draft 3（#355 governance、#356 workflow、#357 sla-recipients）。开放 Issue = 0。
- **历史判据复核**：§36 记载「#354 合并后 main ga-gate 仍 2 failed、修复在 draft」，本轮以最新 main 实测为准——该状态已变化，不照搬。

### 38.2 关键发现：交付级 P0 已闭环——#354 合并后 main ga-gate 转绿
- `cd024335f`（#354 merge commit）的 `ga-gate` run `50588801769` / job = **success**（`GA Gate · Approved` 单 job completed/success），较 §36 的 `df95c31ad` run `50560910525` 2 failed 已转绿。§36 两例（happy-path 变更 409 命中反自审守卫、ticket-flow status locator 超时）由 #354 精确修复（动态建独立审批人 + `#status` 精确弹窗 + 状态回读），合并后 main 上实证通过。
- 同 head `cd024335f` 其它检查：`docs-gate` success、`Security Scan` success、`frontend-ci` success、`api-contract-check`（在 `c82e7deaa` 上 success）。required checks 配置 = Lint/Build/Test/Frontend：`frontend-ci` success；`backend-ci` run `50588882742` 本轮初 in_progress，收尾复查 **completed/success**——Lint / Build / Test / Dependency Review / Ent generated code drift 五 job 全 success。**四项 required checks + GA Gate 全绿，交付级 P0 彻底闭环**（本轮开始时 Lint 未定论，故以终态取证而非预判）。
- **定性**：历史 §36/§37 反复记载的「交付级 P0 = main ga-gate 红点」现已闭环，本轮予以纠正。剩余开放 PR 的红点仅存在于 draft #357（见 38.3），不阻塞 main。

### 38.3 在途 PR 全景（唯一红点 = draft #357 的 E2E 选择器问题，非产品缺陷）
- **非 draft 3 个**（#360/#361/#362）：抽查 CI 均 pass（GA Gate/Fresh install/API Contract/Docs Gate/Go Vulnerability 等），`mergeable=MERGEABLE`，BLOCKED 仅因仓库禁自批（review required=1）。三者共同构成读面富化跨租家族收尾（#360 棘轮守卫、#361 飞书受指人、#362 自动化规则 creator）。
- **draft #357**（`codex/v70-sla-recipients`）：`ga-gate` run `50588843498` = **failure**（L1 层 2 failed）。逐例取证（job logs 逐字）：
  1. `navigation.spec.ts:51` `page.locator('h1, h2')` 命中 3 元素 → strict mode violation（纯选择器问题）；
  2. `ticket-flow.spec.ts` agent 更新状态：`waitForResponse` 超时 10000ms + `locator.click` 超时（纯等待/选择器问题）。
  - 与 §36 的 E2E 契约问题同族，均**测试契约问题非产品业务缺陷**；属并行 codex v70 draft，本轮不抢、不拆、不合并。

### 38.4 九方向回源码独立复核（不照搬 §36/§37）
| 方向 | 本轮核验动作 | 结论 |
|:---|:---|:---|
| 工单↔工作流状态机 | `ticket/service.go:500` `AssignTicket` → `TicketService.AssignTicket`(`:1402`) `GetByID(ticketID,tenantID)`+`ValidateAssignee(assigneeID,tenantID)`；批量 `TicketService.AssignTickets`(`:2185`) 带 `TenantIDEQ`+`ActiveEQ` | 已在 main，无新缺口 |
| 变更审批并发 | `UpdateStatusCAS` + `SubmitApprovalRecordTx` 事务内幂等、反自审守卫 | 已在 main（正确行为）|
| AI 委托执行边界 | `handlers/ai` tool decision + `HasResourcePermission` + 审批 CAS | 已在 main |
| 租户隔离（读面富化） | 全仓裸 `User.Get` 逐处：推荐池 `getAvailableUsers`(`:155`) 已 `TenantIDEQ`+`ActiveEQ` 过滤，其 `:205` 裸 Get 只对**本租**用户富化；`ticket_assignment_service.go:584` `AssignTickets` 仅测试调用（live 走 `handlers/ticket/service.go:799`）；`bpmn_task_service.go:269` 裸 Get 用于本租待办候选展开 | 无干净未认领缺口 |
| 通知收件人富化 | `ticket_notification_service.go:746/788` 裸 Get 后均带 `u.TenantID != tenantID` fail-closed；160/572 已被守卫 #360 登记例外「随 #357 清退」 | 已认领/已 fail-closed |
| SLA 时区/日历 | `LoadTenantLocation`+`ExcludeHolidays`+`extractBusinessHoursWindow`+暂停/恢复 | 已在 main |
| 初始化幂等 | checksum + `fencing_token` + `ON CONFLICT DO UPDATE` | 已在 main |
| 通知可靠性 | `MaxAttempts` 重试上限 + outbox 幂等键 | 已在 main |
| 权限/菜单统一 | `super_admin` 仅主角色、tenant fail-closed、菜单单一真源 | 已在 main |
| Ent 生成 | 无 schema 改动，无漂移 | 一致 |

### 38.5 P0/P1 清单与修复依赖关系
- **业务 P0 = 0**：九方向独立回源码核验，无干净未认领的产品业务 P0。
- **交付级 P0 = 0（本轮闭环）**：main HEAD `cd024335f` 的 ga-gate 已 success，历史反复记载的「main 红点」不复存在。
- **P1 候选（均已认领或需拍板，非干净未认领）**：#360/#361/#362 读面富化族在途；#357 SLA 收件人 draft；QA-0341（首单自动分配）、QA-0353（工单创建幂等键语义）需产品拍板；场景 A–L E2E 需真实接口/部署授权。
- **依赖链**：#360/#361/#362 人工审批（读面富化族收尾）→ #355/#356/#357 draft 审查（#357 需先修 2 例 E2E 选择器）→ QA-0341/0353 产品拍板 → 场景 A–L E2E（需 prod 重建+授权）。

### 38.6 本轮交付与未闭合
- **零业务代码/schema/迁移/路由/权限码/API/前端改动**。产出：本审计 §38 + changelog fragment。日报 `output/v7.1-r141-daily-report-2026-12-20.md`（gitignored）。
- 创建 PR 供人工审查（不合并/不部署/不打 tag/不迁移）；回滚点 `cd024335f`。
- 测试报告：静态核验（git show / gh api / gh pr diff / gh pr checks / merge-tree / grep 源码）PASS；真实 PG / Playwright / 部署 **NOT_RUN**（零业务变更，且 ga-gate 已在 CI 验证）。
- **安全检查**：本轮未触碰凭据/secrets；`git diff --check` 净；敏感扫描 0。
- 未闭合/下一轮：①#360/#361/#362 人工审批（读面富化族收尾，唯一交付瓶颈仍是审批非缺功能）；②#357 draft 先修 2 例 E2E 选择器再审；③ QA-0341/0353 产品拍板；④ 场景 A–L E2E 需 prod 重建+部署授权。

---

## 39. 抄送列表读面富化跨租身份泄漏（V7.2 r142 · 自动化触发，基准 `origin/main@a68173e24`，2026-12-20）

### 39.1 现状核验（回源码，不照搬历史）
- 基准 `origin/main = a68173e24`（较 §38 的 `cd024335f` 又进 4 提交：#364 QA-0376 变更评审组成员写路径收口、#366 E2E CSRF 隔离、#365 §38 审计、#363 E2E 状态选择）。开放 PR **3**（#360/#361/#362 全 MERGEABLE/BLOCKED 禁自批，均为读面富化家族/守卫），Issue 0。
- **交付级 P0 = 0**：main HEAD `a68173e24` 的 check-runs 失败项 0（Lint/Build/Test/Swagger/GA Gate 在稳定终态均 success；中途 cancelled 为 #356/#357 合并触发的并发抢占，非真红）。历史 §22/23/34/36/37 反复记载的 main 双红/ga-gate 红点均已闭环。
- **业务 P0 = 0**：九方向独立回源码核验，无新的产品业务 P0。本轮取唯一干净未认领的 P1 作为纵向切片。

### 39.2 缺陷取证（QA-0378，P1，租户隔离 P0-04 家族第 12 例）
- **具体位置**：`itsm-backend/internal/services/ticket_workflow_service.go` 的 `buildCCListResponse`（约 `:2083`）。
- **问题**：`buildCCListResponse` 用 `s.client.Ticket.Query().Where(ticket.IDIn(...))` 与 `s.client.User.Query().Where(user.IDIn(...))` 批量富化抄送记录，两条查询**均无租户谓词**。而 `TicketCC.user_id`/`added_by`/`ticket_id` 是指向主键的裸 FK（`ent/schema/ticket_cc.go` 仅 `ticket_id` 有 required edge，`user_id`/`added_by` 无 edge、无租户约束）。
- **复现**：构造「tenant A 的 CC 记录，`added_by` 指向 tenant B 的陌生人用户」，tenant A 用户读 `ListMyCCRecords` → 响应 `addedBy` 回显 tenant B 的 `username`/`email`/`name`/`role`/`department`。红前置测试实测 5 个身份字段全部泄漏（见 §39.4）。
- **根因**：读面富化只按主键批量查，未叠加租户边界；与同文件 `:1842` 处已带 `user.TenantID(tenantID)` 的同类富化不一致，属遗漏。写入路径 `CCTicket`（`:467`）虽有 `user.TenantID(tenantID), user.Active(true)` 校验，但 DB 层无约束，脏数据/迁移/MSP 场景可绕过——读面必须 fail-closed 独立防御。
- **影响范围**：两个抄送列表端点（`GET /tickets/cc/my`、`GET /tickets/:id/cc`）的 `user` 与 `addedBy` 富化字段；工单标题/编号/状态/优先级（来自 `ticket.IDIn`）同样可跨租回显。
- **严重程度**：P1（身份与工单信息跨租泄漏；非越权写入，故非 P0）。
- **认领核验**：#360/#361/#362 三个在途分支 diff 均未触及 `ticket_workflow_service.go`/`ticket_cc`；r139 守卫只检测 `User.Get` 与 eager-load，不检测 `User.IDIn` 批量反查 → 完全干净的未认领点。

### 39.3 修复方案（最小修复）
- `buildCCListResponse` 增加 `tenantID` 参数，两处批量富化查询叠加 `ticket.TenantID(tenantID)` / `user.TenantID(tenantID)`。
- 异租户 FK 查不到 → `userByID`/`ticketByID` 无对应项 → `workflowUserInfoFromEnt(nil)` 返回空结构、工单字段留空（fail-closed）。
- 零 schema/迁移/路由/权限码/API/前端改动；`createdBy`/`addedBy` 裸 ID 口径与响应字段集合不变。

### 39.4 回归测试与验证
- **红前置**：新增 `TestListMyCCRecords_CreatorEnrichmentScopedToTenant`，修复前 5 个身份字段全部精确泄漏 → FAIL。
- **绿后置**：修复后 PASS；既有 `TestListMyCCRecords*`/`TestListTicketCCRecords*`/`TestTicketCC*` 全绿无回归。
- **反向验证**：中和两处租户谓词 → 测试重新精确红（5 字段全泄漏），判别力来自本修复；`cp` + `cmp` 逐字恢复 BYTE_IDENTICAL（sha `f0d327500be2…`）。
- `go vet ./internal/services/` EXIT=0；gofumpt v0.7.0 两文件 0 输出；`go test ./internal/layering/` 绿（守卫未误伤）。

### 39.5 P0/P1 清单与修复依赖关系
- **业务 P0 = 0；交付级 P0 = 0**（main HEAD 稳定终态无失败项）。
- **本轮修复 P1 = 1**：QA-0378 抄送列表富化跨租泄漏（本 PR）。
- **P1 候选（均已认领或需拍板，非干净未认领）**：#360/#361/#362 读面富化族收尾；QA-0341 首单自动分配、QA-0353 工单创建幂等键语义需产品拍板；场景 A–L E2E 需真实接口/部署授权。
- **依赖链**：#360/#361/#362 人工审批（唯一交付瓶颈仍是审批非缺功能）→ QA-0341/0353 产品拍板 → 场景 A–L E2E（需 prod 重建+授权）。

### 39.6 本轮交付与未闭合
- 代码：2 文件（`ticket_workflow_service.go` 修复 + `ticket_cc_scope_test.go` 测试）；文档：本节 + QA-0378 台账 + changelog fragment。
- 创建 PR 供人工审查（不合并/不部署/不打 tag/不迁移）；回滚点 `a68173e24`。
- 测试报告：红前置/绿后置/反向验证/相关套件/vet/gofumpt/layering 全 PASS；真实 PG / Playwright **NOT_RUN**（零 schema/迁移，单测用 enttest SQLite 已覆盖富化边界，部署需授权）。
- 安全检查：未触碰凭据/secrets；`git diff --check` 净；敏感扫描 0。
- 未闭合/下一轮：①本 PR 人工审查；②#360/#361/#362 人工审批；③ QA-0341/0353 产品拍板；④ 场景 A–L E2E 需 prod 重建+授权。

## 40. 审批中心「我的待办」assignee 富化跨租泄漏（V7.4 r143 · 自动化触发，基准 `origin/main@ca97f2577`，2026-12-20）

### 40.1 阶段零：真实基线核验（先查远端事实，不读工作树主树下结论）
- `origin/main = ca97f2577556eb7522c6bf86e4b4f56fd26fe339`（较 §38 基准 `cd024335f` 又推进：`#355` 规范收敛、`#356` 工作流实例任务查询/模板授权/AI 草稿、`#357` SLA 收件人、`#364` 变更评审组成员写路径租户谓词等已合并）。本地主树停在 `1c23e2e56` + 他人 WIP（bpmn 2 改 + 多未跟踪），全程只读未碰；隔离树 `.worktrees/r143-audit-20261220` 基于 `origin/main`（WIP=0），账本 `2026-12-20-r143-assignee-tenant`。
- **分支保护 required checks = Lint/Build/Test/Frontend**（`gh api branches/main/protection`：`strict=false`、`reviews=0`）。main HEAD `ca97f2577` 全量 check-runs 中四项 required + GA Gate · Approved + Docs Gate + Ent drift + Version Truth 等均 success；唯一失败项 `update` 是 GitHub Actions 自动同步 job（非 required、日志仅退出码 1），**不构成交付阻塞**。
- **开放 PR 4 个**：#367（抄送富化 QA-0378，MERGEABLE）、#362（自动化规则 creator 富化 QA-0377，CONFLICTING）、#361（飞书受指人 QA-0375，MERGEABLE）、#360（富化棘轮守卫 QA-0374，CONFLICTING），全部 fail=0、BLOCKED 仅因禁自批。开放 Issue = 0。r141-audit 会话僵死（PR #365 已合并、commits=0），按账本规则强制回收其对审计文档/changelog 的占用。

### 40.2 九方向回源码独立复核（不照搬 §36–§38）
| 方向 | 本轮核验动作 | 结论 |
|:---|:---|:---|
| 工单↔工作流状态机 | 工单通用更新 `handlers/ticket/service.go:306` 同事务保留完整字段集 + CAS，status-only 钩子字段丢失已由 `update_sla_symmetry_test.go` 红前置覆盖 | 已在 main，无新缺口 |
| 变更审批并发 | `UpdateStatusCAS` + `SubmitApprovalRecordTx` 事务幂等、反自审守卫 | 已在 main（正确行为）|
| AI 委托执行边界 | `handlers/ai` tool decision + `HasResourcePermission` + 审批 CAS（`handler.go:1373/1466`）| 已在 main |
| **租户隔离（读面富化）** | 全仓裸 `User.Get`/`IDIn` 逐处：dashboard 富化已带 `user.TenantID`（QA-0369）、`configuration_item_service.go:74` `resolveOwner` 带 `TenantIDEQ`、`release_service.go:250` `scopedReleaseUser` 带租户谓词；**但 `internal/services/bpmn_task_service.go:381` `ListUserTaskViews` 的 assignee 姓名富化用裸 `user.IDIn(assigneeIDs...)` 无租户谓词** | **发现干净未认领 P1（见 40.3）** |
| 通知收件人富化 | SLA 收件人 `sla_alert_service.go:599` `TenantIDEQ`+`IDIn`+`ActiveEQ`；飞书受指人 #361 在途 | 已修/已认领 |
| SLA 时区/日历 | `LoadTenantLocation`+`ExcludeHolidays`+`extractBusinessHoursWindow`+暂停/恢复 | 已在 main |
| 初始化幂等 | checksum + `fencing_token` + `ON CONFLICT DO UPDATE` | 已在 main |
| 通知可靠性 | `MaxAttempts` 重试上限 + outbox 幂等键 | 已在 main |
| 权限/菜单统一 | `super_admin` 仅主角色、tenant fail-closed、菜单单一真源 | 已在 main |
| Ent 生成 | 无 schema 改动，无漂移 | 一致 |

### 40.3 问题复现（红前置，真实执行）
- **发现方式**：同函数同类富化横切——`ListUserTaskViews` 下方「流程定义显示名」富化带 `if req.TenantID > 0` 保护，而 assignee 富化（`:381`）裸 `user.IDIn` 无谓词；在途 4 PR 均未触及该文件、历史 backlog 未登记。
- **缺陷**：`ListUserTaskViews` 经 `ListUserTasks` 用 `processtask.TenantID(req.TenantID)` 收窄任务（安全），但把 `process_task.assignee`（无租户约束的字符串用户 ID）解析成 `AssigneeName` 时用裸主键反查；历史跨租脏引用 / 主键复用可让本租任务的 assignee 指向他租用户 ID → 富化查询命中他租用户 → 以 API 200 回显其 `Name`/`Username`。该视图有 3 个真实 handler 入口（`handlers/bpmn/workflow.go:835/867/908`）。
- **红前置实测**：新增 `TestListUserTaskViews_AssigneeName_NoCrossTenantLeak`（租户 A 任务的 assignee 指向租户 B 用户「Stranger-B-LEAK」+ 本租正控制）→ 修复前断言精确红：`Should not be: "Stranger-B-LEAK"`、`Should be empty, but was Stranger-B-LEAK`；本租正控制绿。证据链成立，缺陷真实。

### 40.4 根因、影响范围与修复
- **根因**：主查询已按租户收窄，但身份富化回到「按全局主键批量反查」旧习惯，与主查询租户作用域脱节；与 QA-0350/0352/0369/0373/0378 同族（读面富化跨租泄漏第 13 例）。
- **影响范围**：仅身份标签（姓名/用户名）外泄，不篡改数值、不越权操作；涉及审批中心「我的待办/全部任务/实例节点任务」三读面。
- **修复**：`user.IDIn(assigneeIDs...)` 叠加 `user.TenantID(req.TenantID)`，查不到（他租/已删）自然留空 fail-closed，绝不回退裸主键查询。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；C.6.4 产物面 388 不变。
- **依赖关系**：与 #360 富化棘轮守卫同族但不同点（#360 检测 `User.Get`/eager-load，不检测本处 `IDIn` 批量反查），无冲突；与 #367/#362/#361 无文件交集。

### 40.5 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）
| 项目 | 命令 | 结论 |
|:---|:---|:---|
| 红前置复现 | `go test ./internal/services/ -run TestListUserTaskViews_AssigneeName_NoCrossTenantLeak` | FAIL（精确红，见 40.3）|
| 绿后置 | 同上 + `TestListUserTaskViews_ResolvesAssigneeName` | PASS |
| 反向验证 | 中和 `user.TenantID` 谓词后重跑负例 | FAIL（精确红，判别力真实）；Edit 逐字恢复后哨兵 0、diff 仅预期 5 行 |
| 相关测试 | `go test ./internal/services/ -run TestListUserTaskViews` | PASS |
| layering 守卫 | `go test ./internal/layering/` | PASS |
| 静态检查 | `go vet ./internal/services/` | PASS |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（零 schema/路由/前端变更，enttest SQLite 已覆盖跨租负例）|

### 40.6 交付与未闭合
- 业务代码仅 `internal/services/bpmn_task_service.go`（1 处谓词 + 注释）+ 回归测试并入既有 `bpmn_task_assignee_name_test.go`（不新建文件，遵守 C.6.4 棘轮）。产出：本审计 §40 + backlog QA-0379 + changelog fragment `cl-20261220-c5c162c1.yaml`。
- 创建 PR 供人工审查（不合并/不部署/不打 tag/不迁移）；回滚点 `ca97f2577`。
- **安全检查**：未触碰凭据/secrets；`git diff --check` 净；敏感扫描 0。
- 未闭合/下一轮：①#360/#361/#362/#367 人工审批（读面富化族收尾，唯一交付瓶颈仍是审批非缺功能）；②#362/#360 CONFLICTING 需 rebase；③ QA-0341/0353 产品拍板；④ 场景 A–L E2E 需 prod 重建+部署授权；⑤ 读面富化跨租家族已第 13 例，建议把 `IDIn` 批量反查纳入守卫检测面（本轮不扩面，避免与 #360 冲突）。

---

## 41. 全量现状审计 + 组成员富化跨租泄漏第 14 例（V7.5 r144 · 自动化触发，基准 `origin/main@7a083940e`，2026-12-21）

### 41.1 审计范围与事实基线
- 基准 `origin/main=7a083940e891`，较 §40 的 `ca97f2577` 推进：历史在途安全修复族 #360（读面富化裸主键反查棘轮守卫 QA-0374）、#362（自动化规则创建人富化 QA-0377）、#368（我的待办 assignee 富化 QA-0379）、#361（飞书被指派人富化 QA-0375）均已合并。
- 本地主树 `1c23e2e56` + 他人 WIP 全程只读；隔离树 `.worktrees/r144-audit-20261221`（分支 `fix/v7.5-r144-audit-20261221`）。账本 `2026-12-21-r144-group-tenant`。
- 开放 PR 仅 #367（QA-0378 抄送富化，MERGEABLE/base=main/BLOCKED 禁自批）；Issue 0。main HEAD 的 required checks（Lint/Build/Test/Frontend）+ GA Gate + Docs Gate + Ent drift + Swagger + API Contract 全 success → **交付级 P0=0**。
- 独立审计方法：回源码核验，不照搬历史文档；codex 独立审计本轮命中内容安全标记未产出报告，其回显线索（QA-0341b 自动分派卡单）经源码核验已在 `ticket_service.go:456` 修复在位，不采信未落报告的推断。

### 41.2 九方向审计结论（P0/P1 清单与修复依赖）
| 方向 | 核验点（源码证据） | 结论 |
|:--|:--|:--|
| 工单/工作流状态机 | `applyUpdate` 同事务 CAS（客户端 version）、SLA/BPMN 收口钩子；`AcceptTicket` version+status+tenant CAS + first_response_at 幂等 | 无 P0/P1 |
| AI ExecuteTool / 委托权限 | 历史 RBAC+审批 CAS 修复在位（§37/§40 复核） | 无新缺口 |
| 基础设施故障伪装 | Login `ErrAuthInfrastructure` 503（QA-0360）在 `common/service.go:104-125` 在位；注册/找回端点按分类码非折叠 | 无新缺口 |
| 同一动作多写入口对称性 | 工单状态四条写入口均收敛 `applyUpdate`；变更 `UpdateStatusCAS`+`SubmitApprovalRecordTx` 事务幂等 | 无新缺口 |
| 初始化/升级幂等 | seeder checksum/fencing_token/ON CONFLICT（§38 复核） | 无新缺口 |
| 读面富化租户边界 | 第 1–13 例均已修；守卫例外清单 25 处待核验点中 `handlers/group/service.go` 两处为本轮新发现 | **P1：第 14 例（本轮修）** |
| Ent 工程化 / 迁移 | Ent drift check success；迁移 SQL 手写，无 generate 漂移 | 无新缺口 |
| 前端权限一致性 | 无本轮业务变更，沿用 §40 结论 | 无新缺口 |
| 商业化场景 E2E | 场景 A–L 需 prod 重建+部署授权 | NOT_RUN（非缺陷） |

**修复依赖关系**：唯一未认领 P0=0；唯一干净未认领 P1=QA-0380（组成员富化第 14 例），无前置依赖，可独立修复；其余候选均在途认领或产品决策（QA-0341/0353）。按 r101/r122/r128 判据，不因任务书措辞虚构 P0。

### 41.3 QA-0380：组成员富化跨租身份泄漏（P1，读面富化家族第 14 例）
- **严重程度**：P1（P0-04 租户数据边界；只外泄身份标签，不篡改数据、不越权操作）。
- **影响范围**：`GET /api/v1/groups/:id`（组详情）与 `GET /api/v1/groups/:id/members`（成员列表）。两个 handler 都把成员富化成 `dto.UserDTO`（username/name/email/role）回显。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户「Stranger-B-LEAK-QA0380」；③ 在 A 下建组，`members` 是 `users.group_members` 裸 FK（无租户约束），历史脏数据/迁移/并发留下「A 组指向 B 用户」的边；④ 以 A 用户调两个接口 → 修复前 API 200 回显 B 用户 username/name/email/role。
- **根因**：组本身按 `group.TenantID(tenantID)` 过滤正确，但成员加载 `WithMembers()`/`QueryMembers()` 无租户谓词，回到「全局主键加载关联用户」旧习惯，与主查询租户边界脱节；`ListGroups` 的 `WithMembers(Select(ID))` 也把他租脏成员计入 memberCount。与 QA-0350/0352/0369/0373/0375/0378/0379 同族。**守卫例外清单（QA-0374）曾明确登记这两处为「历史组成员关联加载，待核验跨租脏边」——本轮将其真实化。**
- **涉及代码**：仅 `itsm-backend/handlers/group/service.go`（3 处富化叠加租户谓词）+ `handlers/group/handler_test.go`（红前置回归并入既有文件，不新建）+ 守卫例外清单 1 进 1 出。零 schema/迁移/路由/权限码/API/前端变更。
- **修复**：`GetGroup` 的 `WithMembers(func(q){q.Where(user.TenantID(tenantID))})`；`GetGroupMembers` 的 `QueryMembers().Where(user.TenantID(tenantID))`；`ListGroups` 的 `WithMembers` 叠加 `user.TenantID(req.TenantID)` 后仍只 Select(ID)。查不到（他租/已删）自然留空 fail-closed，不回退裸加载；本租正控制成员身份照常显示。
- **回归用例**：`TestGetGroup_CrossTenantMemberNotLeaked` + `TestGetGroupMembers_CrossTenantMemberNotLeaked`，各含①他租身份 4 字段不回显 ②本租成员身份正常显示（防「一律留空」伪修复）③脏边成员如仍出现则身份为空。
- **验收证据**：红前置两例精确红（回显 `stranger_b_qa0380` / `Stranger-B-LEAK-QA0380` / 邮箱 / role）；绿后置 `go test ./handlers/group -count=1` PASS；两路反向验证（分别中和 `GetGroup`/`GetGroupMembers` 谓词，MATCH=1，可编译）各自精确红、判别力独立；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL；守卫例外清单指纹漂移已同步（retire 2 处旧指纹，登记 1 处新指纹），`go test ./internal/layering -run TestReadFaceEnrichment` PASS。

### 41.4 验证矩阵
| 项 | 命令 | 结果 |
|:--|:--|:--|
| 红前置 | 两跨租负例 | FAIL（精确回显他租身份） |
| 绿后置 | `go test ./handlers/group -count=1` | PASS |
| 反向验证 ×2 | 中和每处谓词后重跑对应负例 | FAIL（精确红）；恢复后逐字 BYTE_IDENTICAL |
| 守卫 | `go test ./internal/layering -run TestReadFaceEnrichment` | PASS（例外清单 1 进 1 出） |
| 相关套件 | `go test ./handlers/group/ ./internal/layering/` | PASS |
| 静态检查 | `gofmt -l`（空）/ `go vet ./handlers/group/` | PASS |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（零 schema/路由/前端变更，enttest SQLite 已覆盖跨租负例） |

### 41.5 交付与未闭合
- 业务代码仅 `handlers/group/service.go`（3 处谓词 + 注释）+ 回归测试并入既有 `handler_test.go`。产出：本审计 §41 + backlog QA-0380 + changelog fragment。
- 创建 PR 供人工审查（不合并/不部署/不打 tag/不迁移）；回滚点 `7a083940e`。
- **安全检查**：未触碰凭据/secrets；`git diff --check` 净；敏感扫描 0。
- **数据库兼容性**：零 schema/迁移变更，无兼容性问题。
- 未闭合/下一轮：①#367 人工审批（读面富化族收尾）；② QA-0341/0353 产品拍板；③ 场景 A–L E2E 需 prod 重建+部署授权；④ 读面富化家族已第 14 例，建议把 `IDIn`/eager-load 之外的 O2M 关联加载（`WithMembers`/`QueryMembers` 裸边）纳入守卫检测面（本轮仅修单点，不扩面以免与在途守卫改动冲突）。

## 42. BPMN 候选审批组跨租成员泄漏（V7.6 r145 · 自动化触发，基准 `origin/main@cace9007c`，2026-12-21）

### 42.1 事实基线与九方向复核

- 基准：本轮开工 `git fetch` 后 `origin/main=cace9007c`（QA-0378/#367 合入），本地 main 落后 36 提交；开放 PR=0，隔离树 `.worktrees/r145-bpmn-group-tenant`。
- CI 终态：`gh run list --branch main` 9 个工作流（docs / api-contract-check / test-coverage-guard / Security Scan / pg-integration-guard / fresh-install-gate / backend-ci / docs-gate / ga-gate）在同一 SHA `cace9007c` 上均 `completed/success` → **交付级 P0=0**，不写「全绿」以外的推断。
- 九方向回源码复核：P0-01 工单生命周期、P0-02 空库首装、P0-03 菜单权限、SLA/CMDB/审计、AI 工具调用与高风险审批均无新干净未认领 P0。读面富化家族 QA-0377–0380 已合入；守卫例外清单仍登记 25 处待核验点，本轮取其中可证明工作流影响的 2 处。
- 排除的伪候选：`ticket_assignment_service.go::AssignTickets` 仅有测试调用（live 走 `handlers/ticket/service.go:799`），`CanUserAccessTicket` 亦无生产调用者——不能把死代码缺陷冒充 P0 交付阻断。

### 42.2 QA-0381 缺陷取证（P1，P0-01 待办归属 + P0-04 租户隔离）

- **根因**：`service/bpmn/bpmn_group_resolver.go::ExpandGroupsToUsers` 按 `group.TenantID(tenantID)` 过滤组，但 `WithMembers()` 只加载 M2M 关联用户、不带租户谓词；`ActiveGroupMembers` 只校验 `Active`。group_members 不保证成员与组同租，历史脏边会让 A 租户 userTask 的 `candidate_users` 包含 B 租户用户。`internal/services/bpmn_process_definition_service.go::approversForGroupName` 同型，发布期把该组判为「有审批人」，与运行时不一致。
- **消费面**：`bpmn_process_executor.go:1219`（任务实例化）、`approval_chain_evaluation.go:324`、`approval_service.go:661`、`ticket_workflow_service.go:1670` 四条真实路径，非孤立 helper。
- **与 QA-0380 的边界**：QA-0380 修的是组成员**展示**泄漏（`GET /groups/:id/members`），本项修同一条边的**工作流候选解析与发布判定**，代码路径与业务后果均不同，非重复修复。

### 42.3 修复与判别证据

- 修复：两处 `WithMembers()` 下推 `user.TenantIDEQ(tenantID)`，使其与组主查询同租；守卫例外清单 retire 2 条旧指纹（不新增）。零 schema/迁移/路由/权限码/API 契约/前端；C.6.4 388 不变。
- 红前置：`[]int{1,2} should not contain 2` + `"qa0381-LOCAL-A,qa0381-STRANGER-B" should not contain "STRANGER-B"`；发布判定 `Should be false` 且 reason 为空；正控制均绿。
- 绿后置：两条判别用例 PASS；反向注入 A/B 各只中和一处谓词（`MATCH_COUNT=1` 可编译），对应负例各自精确红且另一例仍绿；两文件 `cp`+`cmp` 逐字恢复 BYTE_IDENTICAL。
- 回归：`go test ./service/bpmn ./internal/services ./internal/layering ./handlers/group -count=1` 四包全 ok（5.871s / 99.196s / 3.245s / 1.793s）；`go build ./...` EXIT=0；富化守卫 18/18 Scanner + Ratchet 全绿。

### 42.4 交付与未闭合

- 业务 P0=0；交付级 P0=0（基线 main 九个工作流 success）。本轮 P1=1（QA-0381），PR 创建后不合并、不部署。
- 未闭合：场景 A–G / Playwright E2E / 真实 PG 并发 / 两租户 IDOR 全矩阵 / 备份恢复演练 NOT_RUN；Gate 3/5/6 不变，Gate 4 仅补工作流候选解析与发布判定两处单点。
- 下一轮候选：① 把 `WithMembers`/`QueryMembers` 裸边纳入富化守卫检测面（QA-0380/0381 已两次同源复发）；② 存量跨租成员只读扫描脚本；③ QA-0341 首单自动分配、QA-0353 幂等键语义仍需产品拍板。

## 43. 全量现状审计 + 团队成员富化跨租泄漏第 15 例（V7.7 r146 · 自动化触发，基准 `origin/main@cace9007c`，2026-12-21）

### 43.1 审计范围与事实基线
- 基准 `origin/main=cace9007c007`，较 §41 的 `7a083940e` 推进：#367（QA-0378 抄送富化）、#369（QA-0380 组成员富化）、#360/#362/#368/#361 历史安全族、#355/356/357/364 全部合并。开放 PR 仅 #370（QA-0381 BPMN 候选审批组跨租，MERGEABLE/base=main/BLOCKED 禁自批），Issue 0。
- 本地主树 `1c23e2e56` + 他人 WIP 全程只读；隔离树 `.worktrees/r146-team-tenant`（分支 `fix/v7.7-r146-team-tenant`）。账本 `2026-12-21-r146-team-tenant`；开工前回收 r145 孪生实例的僵死认领（PR #370 已开、commits=2、无活跃进程，租约未过期但交付已完成）。
- main HEAD `cace9007c` 的 required checks（Lint/Build/Test/Frontend）+ GA Gate + Docs Gate（C.6 hard）+ Ent drift + Swagger + API Contract + Secret Detection + Version Truth 全 success（唯一 skipped 的 Go Security Scan 属正常）→ **交付级 P0=0**。
- 审计方法：回源码独立核验，不照搬历史文档；核验一律 `git show origin/main:<path>`（工作树落后于 main，禁止据此判断 main 状态）。

### 43.2 九方向审计结论（P0/P1 清单与修复依赖）
| 方向 | 核验点（源码证据） | 结论 |
|:--|:--|:--|
| 工单/工作流状态机 | `applyUpdate` 同事务 CAS；状态四条写入口收敛；BPMN 发起人不被改写 | 无 P0/P1 |
| AI ExecuteTool / 委托权限 | RBAC+审批 CAS + 策略指纹复核在位（§37/§40 复核） | 无新缺口 |
| 基础设施故障伪装 | Login `ErrAuthInfrastructure` 503（QA-0360）在 `common/service.go` 在位 | 无新缺口 |
| 同一动作多写入口对称性 | 工单 applyUpdate / 变更 UpdateStatusCAS+SubmitApprovalRecordTx 事务幂等 | 无新缺口 |
| 初始化/升级幂等 | seeder checksum/fencing_token/ON CONFLICT（§38 复核） | 无新缺口 |
| 读面富化租户边界 | 第 1–14 例均已修；守卫例外清单 `handlers/common/repository_impl.go` 三条标注「团队成员投影，需核对成员表与主体授权」 | **P1：第 15 例（本轮修）** |
| Ent 工程化 / 迁移 | Ent drift check success；迁移 SQL 手写，无 generate 漂移 | 无新缺口 |
| 前端权限一致性 | 无本轮业务变更，沿用 §41 结论 | 无新缺口 |
| 商业化场景 E2E | 场景 A–L 需 prod 重建+部署授权 | NOT_RUN（非缺陷） |

**修复依赖关系**：唯一未认领 P0=0；唯一干净未认领 P1=QA-0382（团队成员富化第 15 例），无前置依赖，可独立修复；QA-0381 已被 #370 认领、不重复。按 r101/r122/r128 判据，不因任务书措辞虚构 P0；按 r145 判据，开工前查账本避免孪生实例冲突。

### 43.3 QA-0382：团队成员富化跨租身份泄漏（P1，读面富化家族第 15 例）
- **严重程度**：P1（P0-04 租户数据边界；只外泄身份标签 username/name/email，不篡改数据、不越权操作）。
- **影响范围**：`GET /api/v1/org/teams/:id`（团队详情）与 `GET /api/v1/org/teams`（团队列表）。两个 handler 经 `toTeamDomain → toTeamMembers` 把成员富化成 `TeamMember`（username/name/email）回显。
- **复现步骤**：① 建租户 A/B；② 在 B 下建用户 `b1-*`；③ 团队 members 是 `users.team_users` 单向外键（O2M，无租户约束），绕过 service 校验直接 `AddUserIDs` 构造「A 团队挂 B 用户」的历史脏边；④ 以 A 租户调详情/列表 → 修复前 API 200 回显 B 用户 username/name/email。
- **根因**：团队主查询按 `team.TenantID(tenantID)` 过滤正确，但成员加载 `WithUsers(withTeamMembers())` 的回调无租户谓词，回到「全局主键加载关联用户」旧习惯；**同文件 `attachManagerNames` 已显式带 `user.TenantID(tenantID)`**（负责人富化已修），两处对照是强遗漏证据。与 QA-0350/0352/0369/0373/0375/0378/0379/0380/0381 同族。**守卫例外清单（QA-0374）把三条 `repository_impl.go` WithUsers 标注为「团队成员投影，需核对成员表与主体授权」——本轮真实化。**
- **涉及代码**：仅 `itsm-backend/handlers/common/repository_impl.go`（`withTeamMembers` 加 tenantID 参数 + 两处调用点传参 + 注释）+ `handlers/common/team_member_test.go`（红前置回归并入既有文件，不新建）+ 守卫例外清单 3 行（2 指纹更新 + 1 行号更新）。零 schema/迁移/路由/权限码/API/前端变更。
- **修复**：`withTeamMembers(tenantID int)` 回调叠加 `q.Where(user.TenantID(tenantID))`，GetTeam/ListTeams 两处调用点传入 tenantID。查不到（他租/已删）自然留空 fail-closed，不回退裸加载；本租正控制成员身份照常显示。`teamOfUser` 的 `WithUsers(Select(ID))` 只取 ID 做归属判定、不回显身份，保持不动（避免扩大改动面）。
- **回归用例**：`TestTeamMemberProjectionDoesNotLeakForeignTenantUsers`，覆盖①详情接口②列表接口两条路径，各含他租身份 3 字段不回显 + 本租成员身份正常显示（防「一律留空」伪修复）。

### 43.4 验证矩阵
| 项 | 命令 | 结果 |
|:--|:--|:--|
| 红前置 | `go test ./handlers/common -run TestTeamMemberProjectionDoesNotLeakForeignTenantUsers` | FAIL（精确回显 `b1-*` 的 username/name/email） |
| 绿后置 | 同上 | PASS（0.132s） |
| 反向验证 | 中和谓词为恒真 `user.IDGT(0)` 后重跑负例 | FAIL（精确红，判别力真实）；恢复后复跑 PASS |
| 守卫 | `go test ./internal/layering -count=1` | PASS（例外清单 3 行同步：2 指纹更新 + 1 行号更新，指纹取自守卫实际输出非猜测） |
| 相关套件 | `go test ./handlers/common/ ./internal/layering/ -count=1` | PASS（common 1.515s / layering 3.534s） |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（零 schema/路由/前端变更，enttest SQLite 已覆盖跨租负例） |

### 43.5 交付与未闭合
- 业务代码仅 `handlers/common/repository_impl.go` + 回归测试并入既有 `team_member_test.go`。产出：本审计 §43 + backlog QA-0382 + changelog fragment `cl-20261221-8e4a2d17.yaml`。
- 创建 PR 供人工审查（不合并/不部署/不打 tag/不迁移）；回滚点 `cace9007c`。
- **安全检查**：未触碰凭据/secrets；`git diff --check` 净；敏感扫描 0。
- **数据库兼容性**：零 schema/迁移变更，无兼容性问题。
- 未闭合/下一轮：①#370 人工审批（读面富化族 BPMN 分支收尾）；② QA-0341/0353 产品拍板；③ 场景 A–L E2E 需 prod 重建+部署授权；④ 读面富化家族已第 15 例，建议把 `IDIn` 批量反查与 O2M 关联加载（`WithUsers`/`WithMembers` 裸边）纳入守卫检测面（本轮仅修单点，不扩面以免与在途守卫改动冲突）。

## 44. 全量现状审计 + 解除 #371 安全修复合并冲突（V7.9 r148 · 自动化触发，基准 `origin/main@a4c5d570c`，2026-12-21 16:0x）

### 44.1 事实基线与九方向复核
- 基准：`git fetch` 后 `origin/main=a4c5d570c`（较 §42/§43 的 `cace9007c` 推进 1 提交：#370 QA-0381 合入）。开放 PR 仅 #371（QA-0382 安全修复）、#372（r147 审计文档），均因 #370 合入后的段末同锚点冲突转为 `CONFLICTING`；Issue 0。
- 交付级 P0=0：main HEAD 的 check-runs 逐项实读——Lint/Build/Test/Frontend/GA Gate/Docs Gate(C.6 hard)/Ent drift/Swagger/API Contract/Secret Detection/Version Truth 全 success；Go Security Scan skipped（正常）、Test 在查询瞬间 in_progress（CI 负载，非失败信号）。历史 §22/23/34/36/37 双红早已闭环。
- 审计方法：回源码独立核验（`git show origin/main:<path>`），不照搬历史文档；工作树 `1c23e2e56` 落后 36 提交，全程只读。
- 九方向结论（真实 P0/P1 清单与依赖）：

| 方向 | 源码证据 | 结论 |
|:--|:--|:--|
| 工单/工作流状态机 | `applyUpdate` 同事务 CAS + `TxTicketLifecycleUpdater`；`AcceptTicket` version+status+tenant CAS；BPMN `VersionEQ` 乐观锁 + 幂等键（:896）；变更 `UpdateStatusCAS`+`SubmitApprovalRecordTx` 事务幂等 | 无 P0/P1 |
| AI ExecuteTool / 委托权限 | `handlers/ai/handler.go:60` 写工具走审批流；ExecuteTool RBAC+审批 CAS + 策略指纹复核在位 | 无新缺口 |
| 基础设施故障伪装 | Login `ErrAuthInfrastructure` 503（`common/service.go`）在 `service.go:104-125` 在位 | 无新缺口 |
| 同一动作多写入口对称性 | 工单四条写入口收敛 `applyUpdate`；变更动词式流转 + CAS | 无新缺口 |
| 初始化/升级幂等 | seeder `checksum`/`fencing_token`/`ON CONFLICT`（`pkg/seeder/industrial_template.go`）在位 | 无新缺口 |
| 读面富化租户边界 | 富化家族第 1–15 例均已修/在途；守卫例外清单剩余 `User.Get` 均为认证身份上下文（auth `SwitchTenant`/`GetUserTenants`/`LoadUserTenant`）或写审计留痕（BPMN actor 全取 `BPMNUserIDContextKey`）；全仓 `IDIn` 用户反查逐条核对均带 `TenantID`/`TenantIDEQ`；BPMN compensation `ActorUserID` 写审计不回显 API | 无干净未认领 P0/P1 |
| Ent 工程化 / 迁移 | Ent drift check success；迁移 SQL 手写，无 generate 漂移 | 无新缺口 |
| 前端权限一致性 | 无本轮业务变更，沿用 §42/§43 结论 | 无新缺口 |
| 商业化场景 E2E | 场景 A–L 需 prod 重建+部署授权 | NOT_RUN（非缺陷） |

- **结论**：业务 P0=0、交付级 P0=0，无干净未认领 P0/P1。读面富化家族（第 1–15 例）已覆盖全部历史裸主键反查路径，剩余例外均为认证/审计上下文或已收窄。按 r101/r122/r128/r134/r147 判据，不因任务书措辞虚构 P0。

### 44.2 本轮选择：解除 #371（QA-0382 P1 安全修复）的合并冲突
- **为何是最高商业交付价值**：#371 是真实 P1 安全修复（团队成员富化跨租身份泄漏，第 15 例），代码完整、28 项 CI 全绿、base=main，但因 #370 合入后 docs/TSV 段末同锚点冲突转为 `CONFLICTING`——人工审批也无法合并。交付瓶颈是流程不是缺功能，解除冲突让一个已验证的安全修复恢复 `MERGEABLE` 是本轮唯一可落地的交付增量。
- **冲突性质（纯机械，无语义冲突）**：
  - `docs/audit/product-audit.md`：#370 与 #371 各自追加 §42（BPMN / 团队），同号段末冲突 → 保留双方，main §42 在前、PR 顺延 §43。
  - `docs/quality/defect-backlog.md`：main QA-0381 + PR QA-0382，自动合并保留双方。
  - `user_enrichment_exceptions.tsv`：main（#370）retire 2 条 BPMN 指纹，#371 更新 3 条团队指纹（2 指纹 + 1 行号），自动合并双方生效。
  - `docs/quality/test-coverage-matrix.md`、BPMN 代码/测试、新 fragment：`origin/main` 快进合入，无冲突。
- **操作**：在 r146 干净 worktree 上 `git merge origin/main`（生成 merge commit，非 force-push、非历史改写）；按「保留双方 + 顺延编号」解 §42/§43；`git diff --cached --check` 净后提交 merge commit `274d72df2`。

### 44.3 验证矩阵
| 项 | 命令 | 结果 |
|:--|:--|:--|
| 富化守卫 | `go test ./internal/layering -run TestReadFaceEnrichment -count=1` | PASS（TSV 双方指纹生效后守卫一致） |
| QA-0382 回归 | `go test ./handlers/common -run TestTeamMemberProjectionDoesNotLeakForeignTenantUsers -count=1` | PASS |
| 受影响全套件 | `go test ./handlers/common ./internal/layering ./service/bpmn ./internal/services -count=1` | 见日报（后台运行） |
| 冲突残留 | `git diff --cached --check` + grep 冲突标记 | 0 |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（零业务代码变更、未部署） |

### 44.4 交付与未闭合
- 本轮零业务代码/schema/迁移/路由/权限码/API/前端变更；仅解除 #371 合并冲突（audit §42/§43 + backlog + TSV + 既有 merge 内容）+ 本审计 §44。未合并 PR、未部署、未打 tag、未迁移。
- 回滚点 `a4c5d570c`；#371 合入 merge commit 后应恢复 `MERGEABLE`（BLOCKED 仅因禁自批）。
- **安全检查**：未触碰凭据/secrets；暂存区敏感扫描 0；`git diff --check` 净。
- **数据库兼容性**：零 schema/迁移变更，无兼容性问题。
- 未闭合/下一轮：①#371/#372 人工审批（唯一交付瓶颈仍是审批非缺功能）；② QA-0341/0353 产品拍板；③ 场景 A–L E2E 需 prod 重建+部署授权；④ 建议把 O2M 裸边（`WithUsers`/`WithMembers`/`QueryMembers`）与 `IDIn` 批量反查纳入富化守卫检测面（家族已 15 例同源复发，本轮不扩面避免与在途守卫改动冲突）。

## 45. 域配置继承组织作用域与并发版本（V7.12 r152 · 自动化触发，基准 `origin/main@7df5c9312`，2026-12-21 23:1x）

### 45.1 审计结论（任务书 P0-C 配置继承）

| 级别 | 结论 |
|:--|:--|
| 业务 P0 | 0（无新增业务 P0；本轮为 P0-C 配置继承的确定性缺陷修复） |
| 新发现 | **QA-0385（P1）**：`SetConfig` 不校验部门/团队归属，`buildInheritanceChain`/`getDepartmentAncestors` 把任意传入的组织 ID 纳入继承链；并发保存读后盲写版本号导致丢更新 |

对 `itsm-backend/internal/services/config_inheritance_service.go` 逐函数核验（任务书 P0-C 重点检查项）：

| 检查项 | 现状 | 结论 |
|:--|:--|:--|
| 组织归属校验 | 写入口对 `departmentId`/`teamId` 零校验；解析链对部门先入链后查存在、对团队无条件入链 | **缺陷 → 本轮修复** |
| 配置版本 / 并发更新 | `UpdateOneID(id).SetVersion(existing.Version+1)` 无 CAS；并发创建撞唯一索引直接报错 | **缺陷 → 本轮修复** |
| 继承模式语义 | `inherit` 跳过、`override` 整段替换、`extend` 嵌套递归合并；写入口校验闭合枚举（handler + 本轮补 service 层） | 既有实现正确 |
| 跨租户隔离 | 配置行查询已带 `TenantIDEQ(tenantID)`，但作用域 ID 本身可为他租组织 | 随组织归属校验一并收口 |
| 字段级来源解释（#5） | 仅返回命中层级 `source`，无字段级来源 | 未做（需新增 API 字段 + swagger/docs 同批，另立切片） |
| 真实业务消费者（#6/#7） | 当前仅 `/domain-configs/effective` 预览接口消费；工单流程绑定/SLA/审批策略尚未读取域配置 | 未做（属产品能力接入，非本轮单点修复） |

### 45.2 QA-0385 修复闭环

- **写入口校验**：`SetConfig` 新增 `validateOrgScope`——`departmentId > 0` 必须命中 `department(id, tenant_id, deleted_at IS NULL)`，`teamId > 0` 必须命中 `team(id, tenant_id, deleted_at IS NULL)`；不存在/他租/已软删统一返回 `common.NewValidationError`（HTTP 400 / 业务码 4000，文案「部门/团队不存在或不属于当前租户」，不区分情形防探测）；负数 ID、非法 `inheritMode` 一并拒绝。
- **解析链收窄**：`getDepartmentAncestors` 改为先查存在再入链（NotFound 不再把悬空 ID 留在链里）；`buildInheritanceChain` 仅在部门作用域合法且 `team(id, tenant_id, deleted_at IS NULL)` 命中时才追加团队层级。
- **并发保存**：`SetConfig` 更新语句改为 `Update().Where(ID, TenantIDEQ, VersionEQ(existing.Version)).SetVersion(existing.Version+1)`；影响 0 行说明版本被并发推进 → 重读重试（上限 5 次）；`Create` 命中 `ent.IsConstraintError`（并发创建同作用域）→ 转为下一轮更新；用尽返回 409（`NewStateConflictError`），不覆盖他人更新。
- **既有测试 fixture 同步**：`domain_config_contract_test.go` 中 4 个作用域用例原先直接以不存在的部门/团队 ID 播种配置；按新契约先建真实 Department/Team 行再播种，断言口径（命中层级、值、深合并）不变。
- **零变更**：schema / 迁移 / 路由 / 权限码 / API 契约 / 前端；C.6.4 产物面 388 不变。

### 45.3 验证矩阵（全部实跑）

| 项 | 命令 | 结果 |
|:--|:--|:--|
| 红前置 | 新 4 用例 vs `git show HEAD` 原实现 | FAIL：5 子例 200/0、链测试命中他租/悬空组织、版本 2≠3、并发创建唯一约束错误；既有 4 作用域用例正控制 PASS |
| 绿后置 | `go test ./handlers/bpmn -run 'Test(GetEffectiveDomainConfig\|SetDomainConfig\|SetConfig)' -count=1 -v` | PASS 9/9（含表驱动 4 子例）（0.740s） |
| 反向注入 A/B1/B2/C/D | 各 `MATCH_COUNT=1` 可编译变异 | 各自仅红对应用例，判别力独立 |
| 逐字恢复 | `cp` + `cmp` vs FIXED 备份 | BYTE_IDENTICAL（sha256 `e16313bbed0f…`） |
| 包级回归 | `go test ./handlers/bpmn ./internal/layering ./internal/services -count=1` | PASS（3.286s / 3.432s / 100.436s） |
| 静态门禁 | `bash scripts/static-gates/check-repo-go-quality.sh` | PASS（gofumpt v0.7.0 / vet / build 两模块） |
| docs-gate | `CHANGELOG_BASE_REF=origin/main bash scripts/docs-gate/run-all.sh --strict` | PASS 9/9（amend 补 PR 号前后各一次） |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（零 schema/路由/前端变更） |

### 45.4 交付与未闭合

- 代码：`itsm-backend/internal/services/config_inheritance_service.go`；测试：`itsm-backend/handlers/bpmn/domain_config_contract_test.go`；文档：本 §45、`defect-backlog.md` QA-0385、`test-coverage-matrix.md` r152、`.changes/unreleased/cl-20261221-9b7e4d2c.yaml`。
- 未闭合：① 字段级来源解释；② 域配置接入真实业务消费链路（工单流程绑定/SLA/审批策略）；③ 场景 A–L、Playwright E2E、真实 PG 并发需 prod 重建 + 部署授权；④ #373（QA-0383）/ #374（QA-0384）人工审批。

## 46. 配置继承字段级来源与审批策略消费闭环（V7.12 r153 · 自动化触发，基准 `origin/main@7df5c9312` + QA-0385 `4abe8fda1`，2026-12-22 07:2x）

### 46.1 审计结论（任务书 P0-C 配置继承闭环）

| 级别 | 结论 |
|:--|:--|
| 业务 P0 | 0（无新增业务 P0；本轮补齐 P0-C 字段级可解释性与真实业务消费链路） |
| 新发现 | **QA-0386**：`/domain-configs/effective` 仅返回命中层级 `source`，无字段级来源/版本解释；域配置无任何真实业务消费者（仅预览接口），配置继承无法证明实际生效 |

### 46.2 QA-0386 落地闭环

- **QA-0386-A 字段级来源解释**：`ResolvedConfig` 新增 `fieldSources`，保留 `key/value/source/inheritMode/version`。按 `global → tenant → department 祖先链 → team` 解析时逐层跟踪每个叶子字段（嵌套对象展开为 `a.b` 路径）的来源：`value`、`sourceScope`（global/tenant/department/team）、`sourceConfigId`、`sourceVersion`、`inherited`（是否来自查询目标更上层）、`overridden`（是否覆盖父级已有值）、`inheritancePath`（global 到提供层的标签链）。`override` 整段替换并清理被替换字段来源；`extend` 递归合并、仅改写其声明字段来源；`inherit`/停用/未知模式脏记录不提供字段也不成为来源；跨租户或不存在组织在继承链构建阶段已排除，来源解释不含他租 ID/内容。全链路未命中保持 `data=null` 兼容，新增响应头 `X-Config-Source-Scope: default` / `X-Config-Default-Source: builtin` 声明默认值来源。
- **QA-0386-B 真实业务消费**：选择审批策略（既有 `approval_workflow` 配置类型 + `TicketService.CreateTicket` → `ApprovalService.TriggerApproval`）。`ApprovalService` 通过 `SetConfigResolver` 注入统一 `ConfigInheritanceService`（`internal/bootstrap/app.go` 生产装配），读取 `approval_workflow/<工单类型>` 的 `approval_required`：`false` 跳过审批；`true` 要求审批且无流程时返回错误；读取失败/字段非法时不跳过审批、回退既有租户内流程解析（不读跨租配置）并审计原因。作用域仅取认证租户与工单/申请人在库内归属，忽略调用方传入的部门/团队参数。每次评估写 `audit_logs`（`approval_config_evaluated`），记录决策与配置来源/版本/继承路径。
- **兼容与边界**：零 Ent Schema/迁移/路由/权限码变更；零新增 `internal/services` 文件（C.6.4=388 / L.1 不变）；Swagger 补端点与 DTO 定义并同步 API 文档；前端配置继承页展示字段来源表（旧字段兼容）。未新建平行规则引擎，审批人/流程解析仍沿用既有 ProcessBinding/ApprovalWorkflow。

### 46.3 验证矩阵

| 项 | 命令 | 结果 |
|:--|:--|:--|
| 字段来源契约 | `go test ./handlers/bpmn -run 'Test(GetEffectiveDomainConfig\|SetDomainConfig\|SetConfig)' -count=1 -v` | PASS 18/18 |
| 审批策略/创建闭环 | `go test ./internal/services -run 'TestApprovalPolicy\|TestTicketCreation_ConsumesApprovalPolicyEffectiveConfig\|TestApprovalService_TriggerApproval\|TestTriggerApproval' -count=1 -v` | PASS 9/9（含表驱动 4 子例） |
| 包级回归 | `go test ./handlers/bpmn ./internal/layering ./internal/services -count=1` | 见 test-coverage-matrix r153 |
| 前端 | `npx jest src/lib/api/__tests__/domain-config-api.test.ts --runInBand` + `npx tsc --noEmit` | PASS 11/11 / 干净 |
| 静态门禁 | `bash scripts/static-gates/check-repo-go-quality.sh --with-swagger` | 见 PR 检查项 |
| docs-gate | `CHANGELOG_BASE_REF=origin/main bash scripts/docs-gate/run-all.sh --strict` | 见 PR 检查项 |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（无 PG DSN 与部署授权；未伪造 E2E） |

### 46.4 交付与未闭合

- 代码：`dto/bpmn_config_inheritance_dto.go`、`internal/services/config_inheritance_service.go`、`handlers/bpmn/process_trigger.go`、`internal/services/approval_service.go`、`internal/bootstrap/app.go`；测试：`handlers/bpmn/domain_config_contract_test.go`、`internal/services/approval_service_test.go`；前端：`lib/api/domain-config-api.ts`、`app/(main)/admin/config-inheritance/page.tsx`；文档：本 §46、`defect-backlog.md` QA-0386、`test-coverage-matrix.md` r153、`docs/api-reference.md`、Swagger 三件、Changie 分片。
- 未闭合：真实 PG 并发、Playwright E2E、场景 A–L；SLA/工单流程绑定尚未消费域配置；`approval_workflow` 仅消费 `approval_required` 字段；未合并、未部署。

### 47.1 审计结论（V7.13 r156，PR 合并推进 + #386 合并前复核 findings）

| 级别 | 结论 |
|:--|:--|
| PR 队列 | #375（QA-0385）、#386（QA-0386）按依赖顺序合入 main：#375→`3b995f5bd`（merge commit，4abe8fda1 成为真实祖先），随后 #386 base 由 #375 分支改为 main 并复核 diff 仅剩 18 文件 +1664/−29，合并为 `95cdbdf3a` |
| 新发现 | **QA-0388**：codex 在 #386 的两个未解决 findings 经独立复核成立（P1 审批硬失败被吞成半完成工单；P2 override 形状变化时 `overridden` 漏报） |

### 47.2 QA-0388 落地闭环

- **P1**：`TriggerApproval` 的 `require_without_workflow` 错误改以 `%w` 包装 `ErrApprovalRequiredWithoutWorkflow`；新增只读 `PreflightApprovalRequirement`（复用既有策略评估与流程解析、作用域仍只取认证租户与库内业务对象），在 `CreateTicket` 事务前 fail-closed；`TriggerApproval` 调用处对哨兵做竞态兜底，其余瞬时失败仍告警。避免「工单已落库、审批静默缺失」，且预检不写审计以免伪造决策记录。
- **P2**：override 分支 `overridden` 改用 `configFieldConflicts` 前缀冲突判定，与 extend 分支一致；标量替换对象、对象替换标量两种形状变化均正确标记覆盖。
- **兼容与边界**：零 Ent Schema / Migration / 路由 / 权限码 / API 契约 / 前端 / Swagger 变更；零新增 `internal/services` 文件（C.6.4 / L.1 不变）；未新建平行规则引擎，未放宽任何校验或守卫。

### 47.3 验证矩阵

| 项 | 命令 | 结果 |
|:--|:--|:--|
| 判别性用例 | 4 个新用例（P1 事务边界 + 哨兵；P2 两种形状冲突） | 修复前 FAIL 4/4 → 修复后 PASS 4/4 |
| 反向验证 | 三处中和（保持可编译）+ `cp`/`cmp` 逐字恢复 | FAIL 4/4 → 二次正向 PASS |
| 包级回归 | `go test ./handlers/bpmn ./internal/services -count=1` | PASS |
| 静态门禁 | `go vet` / `go build ./...` / `gofumpt -l` | PASS |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（无 PG DSN 与部署授权，未伪造 E2E） |

### 47.4 交付与未闭合

- 代码：`internal/services/ticket_service.go`、`internal/services/approval_service.go`、`internal/services/config_inheritance_service.go`；测试：`handlers/bpmn/domain_config_contract_test.go`、`internal/services/approval_service_test.go`；文档：本 §47、`defect-backlog.md` QA-0388、`test-coverage-matrix.md` r156、Changie 分片。
- 未闭合：真实 PG 并发集成、Playwright 场景 A–E、部署验证；#373/#374/#387 与 dependabot 队列待独立审查；SLA/工单流程绑定仍未消费域配置。

---

## 48. 全量现状审计 + QA-0389 审批链写路径 TOCTOU 跨租越权（V7.16 r157 · 自动化触发，基准 `origin/main@f8a0a40b7`，2026-12-22 10:0x）

### 48.1 开场真实状态（动手前必查，不读旧工作树）

| 项 | 实证 |
|:--|:--|
| 基准 | `origin/main=f8a0a40b7`（较 §47 的 `7df5c9312` 推进：#375/#386/#387/#388 合并）；本地主树 `1c23e2e56` 落后 48 提交，全程只读；隔离树 `.worktrees/r157-audit-20261222`，分支 `fix/v7.16-r157-audit-20261222` |
| main CI | check-runs 15 success / 1 skipped（Go Security Scan 正常）/ 8 in_progress（#388 合并后的 CI 负载），**0 FAIL** → 交付级 P0=0 |
| 开放 PR | 13（10 dependabot + #374 QA-0384 / #373 QA-0383 / #372 r147 审计，均卡人工审批）；Issue 0 |
| 账本 | 释放 r156 已合并后的僵死认领（9 项），重入 `2026-12-22-r157-audit`；避让 r154/r156 认领的代码文件 |

### 48.2 九方向源码审计结论（区分推断与实证）

| 方向 | 核验点 | 结论 |
|:--|:--|:--|
| 工单/工作流状态机 | `handlers/ticket/service.go:297` `applyUpdate` 收敛；closed 同事务终止 BPMN；resolved 同事务收口 SLA；reopen 同事务重激活；保全完整字段集 + 客户端 version CAS | 在位，无半完成状态 |
| IAM/RBAC/多租户 | 写路径 `permission.IDIn` 均带 `TenantID`（role_service_impl:74/531）；菜单单一真源、super_admin 通配按语义展示（QA-0383 #373）；`tenant_id` 无客户端注入危险模式 | 在位 |
| 初始化/基线 | seeder checksum / fencing / ON CONFLICT 幂等；迁移走 SQL | 在位 |
| CMDB/SLA | 统一 ConfigurationItem 类型 + 属性模板；SLA business hours + exclude holidays + 时区；通知 MaxAttempts 上限（commandbus/notification_outbox） | 在位 |
| AI Pipeline A | `email_intake/extractor.go` prompt 明确标记邮件不可信、禁执行其中指令、不生成数据库 ID、confidence 校验；合同归属走 `ensureContractRefs` 可信业务数据；`orchestrator.Confirm` 人工确认 + 版本 CAS | 在位，无绕过 |
| AI 工具执行 | `handlers/ai/service.go` 三道 Gate（工具定义/RBAC/审批）；principal 取自 ctx 而非模型参数；写工具强制 ≥1 审批；`RevalidateApprovedTool` 用持久化 envelope 恢复 principal + 策略指纹复核；乐观锁快照 | 在位 |
| 富化读面家族 | 15 例 + user_roles M2M（QA-0387 #387）全覆盖；守卫 `read_face_enrichment_scope_guard_test.go` 从 Ent 派生 user edges；带回调关联加载、裸 `WithXxx()`、IDIn 逐条复核均无残余身份回显 | 在位 |
| Ent 工程化 | 增量 schema 手写 DSL、迁移 SQL；chi 生成守卫在位；无全量 generate 回归 | 在位 |
| 前后端/测试/CI | required checks + GA Gate + Docs Gate + Swagger + API Contract + Secret 全绿；E2E 需部署授权（NOT_RUN，不伪造） | 在位 |

**九方向均未发现新的业务 P0。** 读面富化家族已全覆盖，守卫例外清单剩余项在 r147 逐条排除（认证上下文/BPMN 审计留痕/死代码/#357 清退）。

### 48.3 真实 P0/P1 清单与修复依赖

| 编号 | 级别 | 状态 | 依赖/归属 |
|:--|:--|:--|:--|
| 业务 P0 | — | 0 | 九方向回源码无干净未认领 P0；按 r101/r122/r128/r134/r147 判据不虚构 |
| 交付级 P0 | — | 0 | main CI 0 FAIL；瓶颈是 PR 人工审批（#373/#374/#372 + #387/#388 队列），非缺功能 |
| QA-0384 | P1 | 在途 #374（代码无冲突、CI 27 success、卡段末文档冲突+禁自批） | group 域写路径 TOCTOU；**不抢认领、不重复开 PR** |
| QA-0383 | P1 | 在途 #373（纯前端展示语义） | 超管通配权限列显示，已实现 |
| **QA-0389** | **P1** | **本轮新增并修复** | **审批链写路径 TOCTOU，与 QA-0384 同族但不同文件（`approval_chain_service.go` 未被 #374 触及、未被任何会话认领）** |

依赖关系：QA-0384（group）与 QA-0389（approval chain）是同一根因模式（"先读校验租户 → 裸主键写"）在不同域的两次出现，互不阻塞；均独立于审批链/工单状态机。

### 48.4 QA-0389 问题复现 / 根因 / 影响范围

- **复现（红前置，真实执行）**：新增 `TestUpdateApprovalChainWriteCarriesTenantScope` 与 `TestDeleteApprovalChainWriteCarriesTenantScope`，用 `baseent.Interceptor` 拦截 `ApprovalChainQuery`，在其 `Only`/`Exist` 命中目标行后把该审批链搬到他租，精确模拟 TOCTOU 窗口。未修复代码在两条测试上均 `An error is expected but got nil`（越权成功）。
- **具体位置**：`internal/services/approval_chain_service.go` `UpdateApprovalChain`（原 :232）与 `DeleteApprovalChain`（原 :301）；真实 handler 入口 `handlers/approval_chain/handler.go:150`（PUT）、`:172`（DELETE）。
- **根因**：`Only`/`Exist` 带 `TenantIDEQ(tenantID)` 读校验，但后续 `UpdateOneID(id)` / `DeleteOneID(id)` 无租户谓词。读校验通过后、写之前若行归属变化（跨租重装、历史脏数据、并发写），本租请求即改写/删除他租审批链。
- **影响范围**：全部能调用 PUT/DELETE `/approval-chains/:id` 的租户主体；审批链控制审批流转，篡改可导致审批被绕过或被挟持。API 返回 200，无错误信号。
- **严重程度**：P1（跨租户写越权，租户隔离红线）。

### 48.5 修复方案与依赖关系（最小可行）

零 Ent Schema / Migration / 路由 / 权限码 / API 契约 / 前端变更：
1. `UpdateApprovalChain` 的 `UpdateOneID(id)` 叠加 `Where(approvalchain.TenantIDEQ(tenantID))`；`Save` 的 `ent.IsNotFound` 与读校验同口径返回「审批链不存在」（不泄漏存在性）。
2. `DeleteApprovalChain` 的 `DeleteOneID(id)` 同样叠加租户谓词，`ent.IsNotFound` 同口径处理。

测试并入既有 `approval_chain_service_test.go`（不新建 `_test.go`，避免破 C.6.4 `shared_services_go_files` 棘轮）。与 QA-0384/#374 不冲突（不同文件、不同在途 PR）。

### 48.6 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 命令 | 结果 |
|:--|:--|:--|
| 红前置 | 两条回归测试（未修复代码） | FAIL 2/2（精确红在「期望 error 但 got nil」，拦截器真实 fired） |
| 绿后置 | 两条回归测试（修复后） | PASS 2/2 |
| 反向验证 | 分别中和 Update/Delete 写谓词为恒真 `approvalchain.IDGT(0)`（保持可编译） | 各自精确红、另一条仍绿（判别力独立）；`cp`/`cmp` 逐字恢复 BYTE_IDENTICAL，哨兵 0 |
| 域回归 | `go test ./internal/services/ -run ApprovalChain` | PASS |
| 守卫 | `go test ./internal/layering/` | PASS |
| 静态 | `gofmt -l` / `go vet ./internal/services/` | 净 |
| 门禁 | `gate-at-head.sh` | 0 FAIL / 0 WARN；棘轮基线不变（388/71/173） |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（无 PG DSN 与部署授权，不伪造 E2E） |

### 48.7 代码变更与未闭合

- 代码：`internal/services/approval_chain_service.go`；测试：`internal/services/approval_chain_service_test.go`；文档：本 §48、`defect-backlog.md` QA-0389、`test-coverage-matrix.md` r157、Changie 分片 `cl-20261222-68d9ca32.yaml`。
- 未闭合：QA-0384/#374 人工审批合并（唯一交付瓶颈仍为审批非缺功能）；真实 PG 跨租并发复验、Playwright 场景 A–L 需部署授权；合并时注意 §47/§48 与在途 PR 审计段的段末同锚点冲突（保留双方即可）。

---

## 49. 全量审计 + QA-0390 审批工作流删除写路径 TOCTOU 跨租越权（V7.17 r158 · 自动化触发，基准 `origin/main@1a5931c9e`，2026-12-22）

### 49.1 现状核验（main 真实状态）

- 基准 `origin/main = 1a5931c9e50f7aeb3d9ebf2656531d3b6030519f`（较 §48 的 `f8a0a40b7` 推进：#389 QA-0389 审批链写路径 TOCTOU、#382 dependabot axios 合并）。本地主树 `1c23e2e56` 落后 49 提交 + 他人 WIP，全程只读；隔离树 `.worktrees/r158-audit-20261222`（分支 `fix/v7.17-r158-audit-20261222`）。
- **交付级 P0 = 0**：main HEAD 的 required checks（Lint/Build/Test/Frontend）中 `Frontend` success，backend-ci workflow（`f4bdaeee3`）success、GA Gate success、Docs Gate success、Version Truth/Secret Detection success；`Trivy Gate (High and Critical)` 为 `failure` 但非 required 且属依赖漏洞时间驱动门禁；`Go Security Scan` skipped 为正常。开放 PR 12（10 dependabot + #374 QA-0384 + #373 QA-0383 + #372 r147 审计），开放 Issue 0。
- **业务 P0 = 0**：九方向回源码核验，历史判据指向的关键不变量均在位——工单状态机（`ticket_lifecycle_service.go` 的 `UpdateTicketStatus`/`SyncTicketStatusWithWorkflow`/`IsValidTicketStatusTransition` 白名单，状态更新走同事务 CAS）；AI 审批三道 Gate（`ai_generator.go`:138-142 `RequirePermission` + `PreflightApprovalRequirement` fail-closed + 策略指纹复核）；租户上下文覆盖（认证中间件 ctx 取 tenant）；seeder 幂等（`pkg/seeder` 的 reconcile/manifest_digest/tenant_scope/fencing 机制）；SLA 工作日历/时区（`bpmn_sla_service.go`/`sla_policy_service.go`/`sla_timezone_e2e_test.go`）；通知 `MaxAttempts` 上限（`notification_outbox.go:52`）；CMDB 统一 CI 类型（`dto/cmdb_dto.go` 含 `BusinessService`/`RuntimeInstance`/`IndustrialEquipment`）。Ent 142 个 schema 采用增量生成方案（未恢复全量生成）。按 r101/r122/r128/r134/r147/r157 判据，不虚构 P0。

### 49.2 P1 问题清单与修复依赖关系

| ID | 问题 | 严重程度 | 依赖/同族 | 本轮处理 |
|:--|:--|:--|:--|:--|
| QA-0390 | `ApprovalService.DeleteWorkflow` 先 `TenantIDEQ` 读校验 → 裸 `DeleteOneID(id)`，TOCTOU 可删他租审批工作流 | P1 | 与 QA-0384(group)/QA-0389(approval_chain) 同根因不同文件；无在途 PR 认领 | **本轮修复 + PR** |
| QA-0384 | group 域写路径 TOCTOU（在途 #374，CONFLICTING） | P1 | 同族，待人工审批/解冲突 | 不动（在途） |
| QA-0383 | 超管权限数量列展示（在途 #373） | P1 | 前端展示层 | 不动（在途） |

- 发现方式：`UpdateWorkflow` 已用 `Update().Where(IDEQ, TenantIDEQ)` 收窄，同文件 `DeleteWorkflow` 却用「读校验 + 裸主键写」——同类操作不对称即强遗漏信号（沿用 r59/r95 横切判据）。
- 为何是商业交付最大 P0/P1 切片：审批工作流直接决定工单审批流转，跨租删除可破坏/绕过他租审批链，属租户隔离红线（P1）；且在途 PR 均未触及，可干净交付。业务 P0 为 0，故如实取此 P1 作为本轮纵向切片，不虚构 P0。

### 49.3 问题复现 / 根因 / 修复 / 回归

- **复现**：`baseent.Interceptor` 拦截 `ApprovalWorkflowQuery`，在 `Only` 命中后把工作流搬到他租；修复前 `TestDeleteApprovalWorkflowWriteCarriesTenantScope` 精确红（期望 error 但 got nil，他租工作流被删），对照用例（同租删除成功、跨租直删拒绝）通过。
- **根因**：`Query().Where(IDEQ, TenantIDEQ).Only(ctx)` 读校验与 `DeleteOneID(id)` 之间无租户谓词约束，行归属可变（历史脏边/并发写/跨租重装）时越权。
- **修复**：`DeleteOneID(id).Where(approvalworkflow.TenantIDEQ(tenantID)).Exec(ctx)`；`ent.IsNotFound` 归一化为「workflow not found」不泄漏存在性。零 schema/迁移/路由/权限码/API/前端变更。
- **回归**：三条用例并入既有 `approval_service_test.go`（不新建 `_test.go`，避免破 C.6.4 `shared_services_go_files` 棘轮）。

### 49.4 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 命令 | 结果 |
|:--|:--|:--|
| 红前置 | `go test ./internal/services -run TestDeleteApprovalWorkflow -count=1 -v`（未修复） | FAIL 1/1（精确红在「error expected but got nil」，拦截器 fired）+ 对照 2/2 PASS |
| 绿后置 | 同上（修复后） | PASS 3/3 |
| 反向验证 | 中和写谓词为恒真 `approvalworkflow.IDGT(0)`（保持可编译） | TOCTOU 用例精确红、对照仍绿；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL，哨兵 0 |
| 域回归 | `go test ./internal/services/ -count=1`（102s）/ `./internal/layering/` | PASS |
| 静态 | `gofmt -l` / `go vet ./internal/services/` / `git diff --check` | 净 |
| 门禁 | `gate-at-head.sh` / docs-gate / C.9 / 敏感扫描 | 0 FAIL/0 WARN（388/71/173）/ 9/9 / PASS(sha256=b5845bd) / 0 |
| CI（head a2f930146） | GitHub API 实读 29 项 | 25 completed（关键 guard 全绿，含 Real PG integration guards / Fresh install / Lint / Docs Gate C.6 / API Contract / Secret Detection 均 success）、4 in_progress（Build/Test/GA Gate/Frontend，Test 全量套件 CI 负载）、1 failure = `Trivy Gate (High and Critical)`（非 required、与 main 同款、依赖漏洞时间驱动，非本 PR 引入）；不预判 Test 为 pass |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（无 DSN 与部署授权，不伪造 E2E；CI 的 Real PG guards 为既有守卫，非本轮新用例） |

### 49.5 代码变更与未闭合

- 代码：`internal/services/approval_service.go`（DeleteWorkflow 叠加租户谓词）；测试：`internal/services/approval_service_test.go`（3 条回归）；文档：本 §49、`defect-backlog.md` QA-0390、Changie 分片 `cl-20261222-13ba6dae.yaml`。
- 未闭合：QA-0384/#374 等历史安全修复人工审批（唯一交付瓶颈为审批非缺功能）；真实 PG 跨租并发复验与 Playwright 场景 A–L 需部署授权；合并时注意 §47/§48/§49 与在途 PR 审计段的段末同锚点冲突（保留双方即可）。

## 50. V8.0 专项 r159：横切审计（首选切片未命中→扩大到 CMDB 命中）+ QA-0391 CI 标签/关联边 TOCTOU 跨租越权（基准 `origin/main@1a5931c9e`，2026-12-22）

### 50.1 本轮审计过程（如实记录未命中）

- 用户 2026-12-22 确认按 V8.0 专项启动第一轮（「是的」）。首选切片 = 横切 `knowledge_service` / `user_service` 的裸主键写。**核验结果：全部写点已带租户谓词或 ID 来自已验证上下文，未命中**——`knowledge_service.go` 4 处（UpdateArticle/DeleteArticle 带 `TenantID+DeletedAtIsNil`；LikeArticle 计数器更新先 Exist 校验）；`user_service.go` 8 处（6 处带 `TenantIDEQ`，2 处 SyncUserRoles 的 M2M 边替换有「角色全部属本租」校验 + 调用方 UpdateUser 先租户读校验）。
- 按同族判据扩大横切面：`internal/services` 全部 44 个文件的裸 `UpdateOneID/DeleteOneID` 写点逐一读上下文。**结果：绝大多数已收窄**（incident 12 处全部带 `TenantIDEQ+VersionEQ` 乐观锁；ticket_workflow 12 处走 `getTicket` 前序校验 + 主写带谓词；ci_type/ci_attribute_definition/ci_relationship/ci_tag/ticket_tag/automation_rule/ticket_template 均带谓词；tenant_service 3 处为平台管理面按 tenantID 主键自更新，入口挂 `tenant write` 权限；bpmn_* 各处经 `requireBPMNTenantContext`/前序租户查询）。**命中 3 处同族遗漏**（见 50.2）。
- 交付级 P0=0、业务 P0=0 维持（main required checks 与上轮一致；`Trivy Gate` failure 为非 required 依赖漏洞时间驱动）。

### 50.2 QA-0391：CMDB CI 标签/关联边写路径 TOCTOU

| 写点 | 文件:行 | 真实入口 | 链路 |
|:--|:--|:--|:--|
| AddTagsToCI 挂标签边 | configuration_item_service.go:1023 | `POST /api/v1/cmdb/cis/:id/tags`（cmdb write） | handlers/cmdb/production_service.go → ciService |
| RemoveTagsFromCI 摘标签边 | configuration_item_service.go:1068 | `DELETE /api/v1/cmdb/cis/:id/tags`（cmdb write） | 同上 |
| SetConfigurationItems 清旧边 | ticketassociationservice.go:491 | `POST /api/v1/alerts/sources/:source/ingest`（alert write） | connector/alert Ingest → alertpromotion promoter → 工单 CI 重建 |

- 根因与修复：见缺陷台账 QA-0391。`linkUpdateMutation` 同文件注释明文要求写路径钉租户谓词，清旧边违反自身规范——同类操作不对称强遗漏信号（写路径 TOCTOU 家族第 4 例：QA-0384/0389/0390/0391）。
- 为何是商业交付最大可交付切片：CMDB CI 归属租户资产边界，跨租边注入直接破坏资产隔离；告警提升链路（Pipeline B 智能事件处理）经 SetConfigurationItems 落 CI 关联，属 V8.0 专项 §Pipeline B 的关键路径。三写点均无在途 PR/会话认领。

### 50.3 测试报告（PASS/FAIL/BLOCKED/NOT_RUN）

| 项 | 命令 | 结果 |
|:--|:--|:--|
| 红前置 | `go test ./internal/services -run 'TestAddTagsToCI|TestSetConfigurationItemsClearEdge'`（修复前） | FAIL 2/2 精确红（TOCTOU 越权成功 err==nil）+ 对照 2/2 PASS |
| 绿后置 | 同上（修复后） | PASS 4/4 |
| 反向验证 | 中和为恒真 `configurationitem.IDGT(0)`（保持可编译） | TOCTOU 精确红；`cp`+`cmp` BYTE_IDENTICAL 恢复、哨兵 0 |
| 全量域回归 | `go test ./internal/services/ -count=1` + `./internal/layering/` | 见提交前验证记录（gate-at-head 同步执行） |
| 静态 | gofmt / go vet / `git diff --check` | 净 |
| 门禁 | docs-gate 9/9、gate-at-head、C.9、敏感扫描 | 提交前执行 |
| 真实 PG / Playwright / 部署 | — | BLOCKED / NOT_RUN（无部署授权，不伪造 E2E） |

### 50.4 变更清单与未闭合

- 代码：`configuration_item_service.go`（2 写点）、`ticketassociationservice.go`（1 写点）；测试：并入 `configuration_item_lifecycle_test.go`（3 条）、`ticketassociationservice_test.go`（1 条）；文档：本 §50、台账 QA-0391、Changie 分片。
- 未闭合：#390/#374/#373/#372 人工审批队列；真实 PG 并发复验与场景 A–L E2E 需部署授权（BLOCKED）；写路径 TOCTOU 家族建议纳入静态守卫检测面（「读校验带 TenantIDEQ → 同函数裸 UpdateOneID/DeleteOneID」AST 模式），本轮不扩面。

## 51. 全量现状审计 + QA-0392 SSO 提供方写路径 TOCTOU 跨租越权（V8.1 r161 · 自动化触发，基准 `origin/main@1a5931c9e`，2026-12-22 14:0x）

### 51.1 开场真实状态（动手前必查，不读旧工作树）

- 基准 `origin/main=1a5931c9e`（本地主树 1c23e2e56 落后 53 提交，全程只读）；隔离树 `.worktrees/r161-audit-20261222`（分支 `fix/v8.1-r161-audit-20261222`），账本 `2026-12-22-r161-audit-20261222`。开工前释放僵死会话 `r160-tenant-guard`（13:47 enter、claim 仅 `pending-audit` 占位、0 提交、无进程、无远端分支）。
- 开放 PR 5（非 dependabot）：#391/#390（在途安全修复，MERGEABLE）、#374/#373/#372（CONFLICTING 段末文档冲突）、Issue 0。
- **交付级 P0=0**：main HEAD check-runs 逐项实读，required = Frontend success、backend-ci 最近 main run（f4bdaeee3）success；GA Gate · Approved / Docs Gate(C.6) / Version Truth / Secret Detection / Go Vulnerability Check / pnpm Lockfile Guard / NPM Security Audit 全 success；唯一 failure = Trivy Gate (High and Critical)，非 required、依赖漏洞库时间驱动（历史已知）。

### 51.2 九方向源码审计结论（区分推断与实证）

| 方向 | 核验点 | 结论 |
|:--|:--|:--|
| 工单/工作流状态机 | `handlers/ticket/service.go:297` `applyUpdate` 收敛；closed 同事务终止 BPMN、resolved 收口 SLA、reopen 重激活；保全完整字段集 + 客户端 version CAS；重复解决/关闭有 ConflictCode 拒绝 | 在位 |
| IAM/RBAC/多租户 | router 敏感写路径带 `RequirePermission`；tenant 取认证上下文；菜单单一真源；super_admin 通配按语义展示（QA-0383） | 在位 |
| 初始化/基线 | seeder checksum / fencing / ON CONFLICT 幂等；迁移走 SQL | 在位 |
| CMDB/SLA/通知 | 统一 CI 类型 + 属性模板；SLA business hours + exclude holidays + 时区；通知 MaxAttempts + 幂等键（notification_outbox） | 在位 |
| AI Pipeline | `email_intake/extractor.go` prompt injection 防护 + 合同可信校验；`handlers/ai/service.go` 工具执行三道 Gate + RevalidateApprovedTool 策略指纹 + principal 从 ctx | 在位 |
| 富化读面家族 | 15 例 + user_roles M2M（QA-0387）全覆盖；eager-load/裸 `WithXxx()`/IDIn 逐条复核 | 在位 |
| 写路径 TOCTOU 家族 | 已修 group(#374)/approval_chain(#389)/approval_workflow(#390)/CI 标签边(#391)/ticket_view/change_review/problem/email_intake/project | 在位，但 **SSO 域遗漏**（见 51.3） |
| Ent 工程化 | 增量 schema 手写 DSL、迁移 SQL；chi 生成守卫在位 | 在位 |
| 前后端/测试/CI | required checks + GA Gate + Docs Gate 全绿；E2E 需部署授权（NOT_RUN，不伪造） | 在位 |

**九方向除 SSO 写路径外无新的业务 P0。** 独立审计代理交叉复核确认业务 P0=0，并定位 6 组同族未认领 P1（SSO / 知识文章 / 资产 / CMDB 保存视图 / 变更 PIR / OnCall），本轮取危害最大的 SSO（账号接管面）。

### 51.3 真实 P0/P1 清单与修复依赖

| 编号 | 级别 | 状态 | 依赖/归属 |
|:--|:--|:--|:--|
| 业务 P0 | — | 0 | 九方向回源码无干净未认领 P0；按 r101/r122/r128/r134/r147 判据不虚构 |
| 交付级 P0 | — | 0 | main CI 0 required FAIL；瓶颈是 PR 人工审批（#390/#391/#374/#373/#372），非缺功能 |
| **QA-0392** | **P1（安全红线，等同 P0 危害）** | **本轮新增并修复** | SSO 提供方写路径 TOCTOU；跨租改写 issuer/client_secret = OIDC 登录劫持/账号接管；`sso_provider_admin.go` 未被任何在途 PR 或活跃会话认领，干净 |

依赖关系：QA-0392 与 QA-0384(group)/QA-0389(approval_chain)/QA-0390(approval_workflow)/QA-0391(CI 边) 是同一根因模式（"先读校验租户 → 裸主键写"）在不同域的出现，互不阻塞；与在途 3 个安全修复 PR 零文件交集，merge-tree 不冲突。

### 51.4 QA-0392 问题复现 / 根因 / 影响范围

- **复现（红前置，真实执行）**：新增 `TestSSOUpdateProviderWriteCarriesTenantScope` 与 `TestSSODeleteProviderWriteCarriesTenantScope`，用 `baseent.Interceptor` 拦截 `SSOProviderQuery`，在其 `Only` 命中目标行后把该 provider 搬到他租，精确模拟 TOCTOU 窗口。未修复代码两条均 `An error is expected but got nil`（越权成功）。
- **具体位置**：`handlers/auth/sso_provider_admin.go` `UpdateProvider`（原 :197 `UpdateOneID`）与 `DeleteProvider`（原 :302 `DeleteOneID` + :301 `SSOIdentity.Delete(ProviderID)`）；真实入口 `router/sso_routes.go:51-52`（`RequirePermission("sso","write")`）→ `handlers/auth/sso_handler.go:286-298/318-330`（tenant 取 ctx）。
- **根因**：`Query().Where(TenantIDEQ).Only` 读校验通过，但后续 `UpdateOneID(provider.ID)` / `DeleteOneID(provider.ID)` 及其身份绑定删除无租户谓词。读校验通过后、写之前若行归属变化（跨租重装、历史脏数据、并发写），本租请求即改写/删除他租 SSO 提供方且 API 200。
- **影响范围**：全部持 `sso:write` 的租户主体。issuer / client_secret / 端点被改写可劫持他租 OIDC 登录实现账号接管；删除可导致他租 SSO 登录中断、用户被锁在"能登录但解绑不了"状态。API 返回 200，无错误信号。
- **严重程度**：P1 安全红线（跨租户写越权 + 身份系统接管面，危害等同 P0）。
- **排除项**：`handlers/auth/service.go:196/230` 为令牌绑定/改密按设计非租户作用域；`GetProvider`/`ListProviders` 读路径已带租户谓词。

### 51.5 修复方案与依赖关系（最小可行）

零 Ent Schema / Migration / 路由 / 权限码 / API 契约 / 前端变更：
1. `UpdateProvider` 的 `UpdateOneID(provider.ID)` 叠加 `Where(ssoprovider.TenantIDEQ(tenantID))`；`ent.IsNotFound` 与读校验同口径返回「提供方不存在」（不泄漏存在性）。
2. `DeleteProvider` 事务内 `SSOIdentity.Delete()` 与 `SSOProvider.DeleteOneID()` 均叠加 `Where(TenantIDEQ(tenantID))`；`ent.IsNotFound` 同口径处理。

测试并入既有 `handlers/auth/sso_service_test.go`（不新建 `_test.go`，遵守 C.6.4 棘轮）。与在途 3 个安全修复 PR 不同文件、不同域，merge-tree 0 冲突。

### 51.6 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 命令 | 结果 |
|:--|:--|:--|
| 红前置 | 两条回归测试（未修复代码） | FAIL 2/2（精确红在「期望 error 但 got nil」，拦截器真实 fired） |
| 绿后置 | 四条测试（含两条存量租户隔离） | PASS 4/4 |
| 反向验证 | 分别中和 Update / Delete 写谓词为恒真 `IDGT(0)`（保持可编译） | 各自精确红、另一条仍绿（判别力独立）；`cp`/`cmp` 逐字恢复 BYTE_IDENTICAL，哨兵 0 |
| 域回归 | `go test ./handlers/auth/ -count=1` | PASS（4.075s） |
| 守卫 | `go test ./internal/layering/ -count=1` | PASS（3.585s） |
| 静态 | `gofumpt v0.7.0`（CI 同款） / `go vet ./handlers/auth/` / `git diff --check` | 净（首次 CI Lint 曾报 gofumpt drift：第三方 import `entgo.io/ent` 分组，已用 gofumpt -w 修复并单独 commit `e7035d4d6` 推送） |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（无 PG DSN 与部署授权，不伪造 E2E） |

### 51.7 代码变更与未闭合

- 代码：`handlers/auth/sso_provider_admin.go`；测试：`handlers/auth/sso_service_test.go`；文档：本 §51、`defect-backlog.md` QA-0392、Changie 分片 `cl-20261222-2fb5549b.yaml`。
- 未闭合：另 5 组同族 P1（知识文章发布 / 资产写 / CMDB 保存视图 / 变更 PIR / OnCall 班次）按「一轮一切片」纪律留待后续；#390/#391/#374/#373/#372 人工审批合并（唯一交付瓶颈为审批非缺功能）；真实 PG 并发复验与 Playwright E2E 需部署授权；合并时注意 §49/§50/§51 与在途 PR 审计段的段末同锚点冲突（保留双方即可）。

## 52. 全量现状审计 + QA-0393 通知偏好写路径 TOCTOU 跨租越权（V8.2 r162 · 自动化触发，基准 `origin/main@4298ec203`，2026-12-22 16:0x）

### 52.1 开场真实状态（动手前必查，不读旧工作树）

- 基准 `origin/main=4298ec203`（#392 QA-0392 SSO 写路径修复已合并；本地主树 1c23e2e56 落后 53 提交 + 他人 WIP，全程只读）；隔离树 `.worktrees/r162-audit-20261222`（分支 `fix/v8.2-r162-audit-20261222`），账本 `2026-12-22-r162-audit`。开工确认无 r162 孪生会话、无 r162 worktree/分支。
- 开放 PR 13（10 dependabot + #391/#390/#374/#373/#372）、Issue 0。**交付级 P0=0**：main HEAD check-runs 21 success / 1 skipped（Go Security Scan 正常）/ 3 in_progress（CI 负载）/ 唯一 failure = Trivy Gate（非 required、依赖漏洞库时间驱动）；required checks 全绿。
- 全量审计工具 `go run ./cmd/tenant-write-audit`：scanned roots = handlers + internal/services，findings=122、baseline=131、**new findings=2**（唯一基线外新增真实候选见 52.3）。

### 52.2 九方向源码审计结论（区分推断与实证）

| 方向 | 核验点 | 结论 |
|:--|:--|:--|
| 工单/工作流状态机 | `repository/ticket/repository_impl.go:286/374` Update 与 UpdateWithTxHook 均带 `TenantIDEQ + DeletedAtIsNil + VersionEQ` 乐观锁；同事务 hook 保 outbox | 在位 |
| IAM/RBAC/多租户 | 敏感写路径带 `RequirePermission`；tenant 取 ctx；菜单单一真源；super_admin 通配语义展示（QA-0383） | 在位 |
| 初始化/基线 | seeder checksum / fencing / ON CONFLICT 幂等；迁移走 SQL；`root_cause_analysis_service.go:379` 编号回填为同事务刚建行（审计工具误报） | 在位 |
| CMDB/SLA/通知 | 统一 CI 类型 + 属性模板；`cmdb/repository_impl.go:199/324/956` 写均带 `TenantID(cs.TenantID)`；SLA business hours + exclude holidays + 时区；通知 MaxAttempts | 在位 |
| AI Pipeline | 三道 Gate + 策略指纹重验 + principal 从 ctx；email_intake prompt injection 防护 + 合同可信校验 | 在位 |
| 富化读面家族 | 15 例 + user_roles M2M（QA-0387）全覆盖；BPMN 审计留痕 actor 取 BPMNUserIDContextKey 认证本人 | 在位 |
| 写路径 TOCTOU 家族 | group(#374)/approval_chain(#389)/approval_workflow(#390)/CI 边(#391)/SSO(#392) 已修；r161 遗留 5 组候选本轮逐一核验均安全（见 52.3） | 在位，但 **通知偏好域遗漏**（见 52.3） |
| Ent 工程化 | 增量 schema 手写 DSL、迁移 SQL；生成守卫在位 | 在位 |
| 前后端/测试/CI | required checks + GA Gate + Docs Gate 全绿；E2E 需部署授权（NOT_RUN，不伪造） | 在位 |

**九方向无新的业务 P0。** 按 r101/r122/r128/r134/r147/r157/r161 判据不虚构 P0。

### 52.3 真实 P0/P1 清单与修复依赖（含 r161 遗留 5 组候选的逐条排除）

| 编号 | 级别 | 状态 | 依赖/归属 |
|:--|:--|:--|:--|
| 业务 P0 | — | 0 | 九方向回源码无干净未认领 P0 |
| 交付级 P0 | — | 0 | main CI 0 required FAIL；瓶颈是 PR 人工审批，非缺功能 |
| r161 遗留候选①知识文章发布 | P1 | 排除 | `handlers/knowledge/service.go:363` `s.repo.Update(ctx, a)` 基于已读实体，非裸主键写 |
| r161 遗留候选②资产写 | P1 | 排除 | `handlers/asset/service.go` 全部 `assetEntity.Update()` 基于已读实体；`:50/62/74` 关联校验带 TenantIDEQ |
| r161 遗留候选③CMDB 保存视图 | P1 | 排除 | `saved_view_service.go:144/220` 写均 `UpdateOne(view)`/`DeleteOne(view)` 基于已读实体，且前置 `Where(TenantID+CreatorID)` |
| r161 遗留候选④变更 PIR | P1 | 排除 | `change/pir_service.go:245/297` `pir.Update()`/`DeleteOne(pir)` 基于已读实体，前置 `Where(ID+TenantID)` |
| r161 遗留候选⑤OnCall 班次 | P1 | 排除 | `handlers/on_call/acknowledgement_service.go` 无裸主键写匹配 |
| **QA-0393** | **P1（安全红线）** | **本轮新增并修复** | 审计工具唯一基线外新增真实候选；通知偏好写路径 TOCTOU；`preference_service.go` 未被任何在途 PR 或会话认领，干净 |

**关键判据**：r161 声称遗留的 5 组候选经本轮回源码逐一核验**全部安全**（多为基于已读实体的 `Update()`/`DeleteOne(entity)`，非裸主键写家族）——如实记录，不虚构问题。本轮真正的干净候选来自审计工具新发现的通知偏好写路径。

依赖关系：QA-0393 与 QA-0384/0389/0390/0391/0392 同一根因模式（先租户读校验 → 裸主键写）在不同域的出现，互不阻塞；与在途 13 个 PR 零文件交集，merge-tree 不冲突。

### 52.4 QA-0393 问题复现 / 根因 / 影响范围

- **复现（红前置，真实执行）**：新增 `TestCreateOrUpdatePreferenceWriteCarriesTenantScope`，用 `baseent.Interceptor` 拦截 `NotificationPreferenceQuery`，在其 Only 命中目标行后把该偏好搬到他租，精确模拟 TOCTOU 窗口。未修复代码 `An error is expected but got nil`（越权成功、HTTP 200）。
- **具体位置**：`handlers/notification/preference_service.go:125` `createOrUpdatePreferenceWithClient` 更新分支 `UpdateOneID(existing.ID)`；真实入口 `router/common_system_routes.go:214` `POST /api/v1/notification-preferences`（`RequirePermission("notification","create")`）→ bulk 与单条共用同一实现。
- **根因**：`Where(UserID+TenantID+EventType).Only(ctx)` 读校验通过，但后续 `UpdateOneID(existing.ID)` 无租户谓词；两步之间若行归属变化（跨租重装 / 历史脏边 / 并发写），本租请求即改写他租用户的通知偏好且 API 200。**强遗漏信号**：同函数读校验带 TenantID，同文件 `DeletePreference`/`ResetToDefaults` 均带 `Where(TenantID)`，唯独此处裸写。
- **影响范围**：全部持 `notification:create` 的租户主体可借 TOCTOU 窗口改写他租用户的通知渠道开关（email/sms/inapp/push、frequency、timezone）。危害低于 SSO 账号接管，但仍属跨租户写越权红线。
- **严重程度**：P1（跨租户写越权，租户隔离红线）。
- **排除项**：`root_cause_analysis_service.go:379`（同事务刚建行回填编号，误报）；`ticket_notification_service.go:148`（刚 Create 的 notification.ID 立即标记 sent，无跨租语义）。

### 52.5 修复方案与依赖关系（最小可行）

零 Ent Schema / Migration / 路由 / 权限码 / API 契约 / 前端变更：
1. `UpdateOneID(existing.ID)` 叠加 `Where(TenantID(tenantID), UserID(userID))`，与读校验同口径；`ent.IsNotFound` 归一为「通知偏好不存在」，不泄漏存在性。

测试并入既有 `handlers/notification/preference_bulk_atomicity_test.go`（不新建 `_test.go`，遵守 C.6.4 棘轮）。

### 52.6 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 命令 | 结果 |
|:--|:--|:--|
| 红前置 | `TestCreateOrUpdatePreferenceWriteCarriesTenantScope`（未修复代码） | FAIL（精确红在「期望 error 但 got nil」，拦截器真实 fired） |
| 绿后置 | 两条 QA-0393 用例（含同租正向对照） | PASS 2/2 |
| 反向验证 | 中和写谓词为恒真 `IDGT(0)`（保持可编译） | TOCTOU 用例精确红、同租对照仍绿（判别力独立）；`cp`/`cmp` 逐字恢复 BYTE_IDENTICAL，哨兵 0 |
| 域回归 | `go test ./handlers/notification/ -count=1` | PASS（1.143s） |
| 守卫 | `go test ./internal/layering/ -count=1` | PASS（3.574s） |
| 静态 | `gofumpt v0.7.0`（CI 同款） / `go vet ./handlers/notification/` | 净 |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（无 PG DSN 与部署授权，不伪造 E2E） |

### 52.7 代码变更与未闭合

- 代码：`handlers/notification/preference_service.go`；测试：`handlers/notification/preference_bulk_atomicity_test.go`；文档：本 §52、`defect-backlog.md` QA-0393、Changie 分片。
- 未闭合：#391/#390/#374/#373/#372 及本轮新 PR 人工审批（唯一交付瓶颈为审批非缺功能）；真实 PG 并发复验与 Playwright E2E 需部署授权；合并时注意 §52 与在途 PR 审计段的段末同锚点冲突（保留双方即可）。

## 53. 知识文章发布写路径 TOCTOU 跨租越权（V8.3 r163 · 自动化触发，基准 `origin/main@695f81061`，2026-12-22 19:1x）

### 53.1 开场真实状态

- 基准 `origin/main=695f81061`（r161 #392 SSO 与 r162 #393 通知偏好均已合并）；主树 1c23e2e56 落后 54+ 只读；隔离树 `.worktrees/r163-knowledge-publish-tenant`（分支 `fix/v8.3-r163-knowledge-publish-tenant`），账本 `2026-12-22-r163-knowledge-publish-tenant`。
- 开工释放 r162-audit 的 docs 认领（其 PR #393 已合并进 main、两 commit 均为 main 祖先、无运行进程）。在途 PR #391/#390/#374/#373/#372 均不触及 `handlers/knowledge/`。
- 交付级 P0=0、业务 P0=0（九方向判据延续 r161/r162 结论）。

### 53.2 r162 §52 排除理由的核验与纠正

r162 §52 将 r161 遗留候选①「知识文章发布」判为**排除**，理由是「`service.go:363 s.repo.Update(ctx, a)` 基于已读实体，非裸主键写」。该理由**只核验了在线更新（PUT）路径，遗漏了真正的发布指针路径**：

- 真实靶子在 `handlers/knowledge/repository_impl.go` 的 `publishWithPointerTx`（:738 起）：读校验 `Query().Where(ID(id), TenantID(tenantID), DeletedAtIsNil).Only` 通过后，写用裸 `UpdateOneID(id)`（原 :753）**无租户谓词**——与 QA-0392 SSO `UpdateProvider` 完全同构。
- 对照：同文件 `unpublishWithPointerTx`（撤回）**已带** `Where(TenantID, DeletedAtIsNil)`；`updateTx`/`TransitionReview`/`MarkReviewed`/`Delete` 亦均带谓词。**同文件一处钉谓词一处裸写 = 最强遗漏信号**（与 r157/r158/r159 判据一致）。

### 53.3 QA-0394 真实调用链与攻击成立条件

- **调用链**：`POST /api/v1/knowledge/articles/:id/publish`（`router/knowledge_routes.go:23`，`RequirePermission("knowledge","write")`）→ `handlers/knowledge/handler.go PublishArticle` → `service.SetArticlePublished`（`ensureArticleReadable` 读校验 + review_status=approved 门禁）→ `setPublishedWithVectorOutbox`（outbox 开启，默认路径）或 `repo.PublishWithPointer` → **`publishWithPointerTx`**（读校验带租户 → 裸 `UpdateOneID(id)` 写）。
- **攻击成立条件**：持 `knowledge:write` 的本租主体对某 articleID 发起 publish；读校验通过后、写之前该行归属变化（跨租重装 / 历史脏数据 / 并发写）。此时裸写改写**他租**文章的 `is_published=true` 与 `published_version` 指针，API 返回 200。危害：他租知识被本租发布进 RAG 可见面（内容注入）；`published_version` 指针被改写 = 线上版本身份被劫持，审计「线上是哪一版」失真。
- **严重程度**：P1 安全红线（跨租写越权 + RAG 可见面污染 + 版本身份劫持）。与 QA-0392/0393 同根因模式、不同文件，`repository_impl.go` 未被任何在途 PR 或活跃会话认领，干净。

### 53.4 修复（最小可行）

零 Schema / Migration / 路由 / 权限码 / API 契约 / 前端变更：`publishWithPointerTx` 的 `UpdateOneID(id)` 叠加 `Where(knowledgearticle.TenantID(tenantID), knowledgearticle.DeletedAtIsNil())`（与读校验完全同口径）；`ent.IsNotFound` 与读校验 `Only` 的 `NotFoundError` 同类型同口径返回，调用方 404 语义一致、不泄漏存在性。零新增测试文件（并入既有 `published_version_pointer_test.go`，C.6.4 棘轮不变）。

### 53.5 测试报告

| 项 | 命令/方式 | 结果 |
|:--|:--|:--|
| 红前置 | `TestPublishWriteCarriesTenantScope`（未修复代码，`baseent.Interceptor` 在读校验命中后把文章搬到他租） | FAIL（精确红「An error is expected but got nil」，`takeover.fired` 真实命中；同租对照 PASS） |
| 绿后置 | 同两条 + `TestPublishSameTenantStillWorks` | PASS 2/2 |
| 反向验证 | 中和写谓词为恒真 `IDGT(0)`（保持可编译） | TOCTOU 用例精确红、同租对照仍绿；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0、二次正向 PASS |
| 域回归 | `go test ./handlers/knowledge/ -count=1` | PASS（2.642s） |
| 守卫 | `go test ./internal/layering/ -count=1` | PASS |
| 静态 | `gofumpt -l` / `go vet ./handlers/knowledge/` / `check-repo-go-quality.sh --format-only` / `git diff --check` | 净 |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（无 DSN 与部署授权，不伪造 E2E） |

**测试方法说明（可复用判据）**：`repo.PublishWithPointer` 与 `setPublishedWithVectorOutbox` 均在事务内，interceptor 的搬运 Save 用根 client 会撞 SQLite 事务锁（首轮红前置因此假红在「拦截器自身失败」而非「越权成功」）。改直调非事务核心 `publishWithPointerTx(ctx, client, …)`（与 interceptor 同用根 client）后得到有效红。TOCTOU 靶子是「读校验→裸写」窗口，与是否开事务无关；正常事务路径由 `TestPublishSameTenantStillWorks` 覆盖。

### 53.6 代码变更与未闭合

- 代码：`itsm-backend/handlers/knowledge/repository_impl.go`（+1 谓词行 +5 注释）；测试：`published_version_pointer_test.go`（+1 拦截器 +2 用例）；文档：本 §53、`defect-backlog.md` QA-0394、Changie 分片 `cl-20261222-27606466.yaml`。
- 未闭合：另 4 组 r161 遗留候选（资产 / CMDB 保存视图 / 变更 PIR / OnCall）按「一轮一切片」留待后续，且**须按本轮判据回源码逐条核验 r162 的排除理由**（r162 对知识文章的排除即因只查了一条路径）；在途 5 PR 人工审批（瓶颈仍是审批非缺功能）；真实 PG 并发复验与 Playwright E2E 需部署授权。

## 54. 全量现状审计 + QA-0404 前端生产依赖高危代码注入阻断供应链门禁（V8.12 r173 · 自动化触发，基准 `origin/main@299a5e9ab`，2026-12-23）

### 54.1 开场真实状态（Inspect）

- 基准 `origin/main = 299a5e9ab`（#394 QA-0394 知识文章发布写路径合并）；主树 `1c23e2e56` 落后 69+ 且含他人 WIP，全程只读；隔离树 `.worktrees/r173-audit-20261223`（分支 `fix/v8.12-r173-audit-20261223`），账本 `r173-audit-20261223`（认领 `docs/audit/product-audit.md`、`docs/quality/defect-backlog.md`）。
- 开放 PR 19（10 dependabot + #399/#398/#397/#396/#395/#391/#390/#374/#373/#372），开放 Issue 0。
- `origin/main@299a5e9ab` check-runs 逐项实读：27 success / 1 skipped（Go Security Scan 正常）/ 1 failure（`Trivy Gate (High and Critical)`，非 required、时间驱动）；分支保护 required 四项（`Lint`/`Build`/`Test`/`Frontend`）全 success。
- 额外对 PR 实际触发的 `Security Scan / NPM Security Audit`（`.github/workflows/security.yml:149-167`）逐条读日志：于 `itsm-frontend` 执行 `npm ci --legacy-peer-deps` + `npm audit --omit=dev --audit-level=high`，**真实 FAILURE**，唯一 HIGH 为 `es-toolkit@1.45.1`（GHSA-mc5p-3gj7-h877）。这与 main 的 Trivy Gate 红一起构成当前全部时间驱动供应链红。

### 54.2 九方向回源码审计结论与真实 P0/P1 清单（不虚构 P0）

| 方向 | 回源码核验点 | 结论 |
|:--|:--|:--|
| 工单/工作流状态机 | `handlers/ticket/service.go:304` `TxTicketLifecycleUpdater`、`handlers/ticket/contracts.go:75` 同事务完整字段+CAS | 在位，无 P0 |
| IAM/RBAC/多租户 | `go run ./cmd/tenant-write-audit` 120 findings / 131 基线 / 仅 1 条基线外新增（`root_cause_analysis_service.go:379` 同事务刚建行回填，误报）；`handlers/on_call/service.go` 写路径全带 TenantID | 无新增裸主键写 P0/P1 |
| 初始化/基线幂等 | r157/r162/r163 已核验 seeder checksum + fencing，本轮未发现回退 | 在位 |
| SLA 工作日历 | `internal/services/sla_policy_service_test.go` BusinessHours/ExcludeHolidays 与实现 | 在位 |
| 通知可靠性 | `handlers/notification/delivery_handler.go:302` MaxAttempts | 在位 |
| CMDB 统一 CI | `handlers/cmdb/` 统一 ConfigurationItem + 属性模板 + 关系 | 在位 |
| AI 三道 Gate | `handlers/ai/handler.go:60` ExecuteTool 写工具走审批/权限 | 在位 |
| Ent 工程化 | 142 schema 增量生成、`Ent generated code drift` success | 在位 |
| 前端状态/权限 | 菜单基线 101 条解析 + gate-at-head 0 FAIL/0 WARN | 在位 |

**r161 遗留 4 组「写路径 TOCTOU」候选逐条复核（按 r163 判据「只查一条路径不算排除」）**：

1. **OnCall**：`handlers/on_call/service.go` 全部 `UpdateOneID`/`Delete()` 均带 `TenantIDEQ` → **安全，排除**。
2. **CMDB 保存视图**：`handlers/cmdb/saved_view_service.go:161/238` 用 `UpdateOne(view)` / `DeleteOne(view)`（实体对象，非裸主键写）；`handlers/ticket_view/service.go:178/240/277` 三处均显式带 `Where(ticketview.TenantID)` → **按现行判据排除**。
3. **资产/许可证**：`handlers/asset/service.go:207/302` 为 `assetEntity.Update()` 实体写，`DeleteAsset` 带 `Where(ID, TenantID)`；`handlers/asset/license_service.go:191/493/516/306` 均带 `Where(TenantID)`（含 CAS）；`CheckAndUpdateLicenseStatus` 跨租全表扫描仅按各行自身到期日回写自身状态，不构成跨租篡改 → **按现行判据排除**。
4. **变更 PIR**：`handlers/change/pir_service.go:245` `pir.Update()` 基于已读实体（Ent 生成 `UpdateOne(entity)`，仅按主键定位，理论上与裸 `UpdateOneID` 同样存在读校验→写之间行归属变化的窗口）→ **观察项（不构成新增可复现越权，因行归属变更本身需要另一处跨租写）；本轮不虚构 P1，留待架构层统一判定「实体对象写是否必须钉租户谓词」**。

**真实 P0/P1 清单与依赖关系**：

| 编号 | 级别 | 问题 | 位置 | 依赖/状态 |
|:--|:--|:--|:--|:--|
| QA-0404 | **P0 供应链交付门禁**（HIGH CVE） | `es-toolkit@1.45.1` compat.template 代码注入；`NPM Security Audit` FAIL | `itsm-frontend/package-lock.json:9718` | **本轮修复**；与 #399 不同锁文件、互不阻塞 |
| — | P0 供应链交付门禁（时间驱动） | `http-cache-semantics@4.2.0` CVE-2026-93750；main `Trivy Gate` FAIL | `itsm-cli/package-lock.json` | 在途 **#399**（已全绿、待人工审查），本轮不重复 |
| QA-0384/0389/0390/0391/0392/0393/0394 | P1 写路径 TOCTOU 家族（7 例，均已修） | 先租户读校验→裸主键写 | 各域 service/repository | 已合并或在途 #390/#391/#374，等待人工审批 |
| QA-0403 | P1 工单更新 category_id 跨租引用写入 | 在途分支 `fix/v8.5-r167-bpmn-requester-sod` 等 | `handlers/ticket/` | 在途 r171 已修，本轮不重复 |

**核心判断**：业务/交付 required 级 P0 = 0（不虚构业务 P0）；影响商业交付最大的**当前可复现红**是 QA-0404 前端生产依赖 HIGH 代码注入，使每条 PR 的 `NPM Security Audit` 失败。选其作为本轮唯一纵向切片：复现 → 最小锁文件修复 → 验证 → PR。

### 54.3 QA-0404 复现 / 根因 / 影响范围

- **复现方式**：`cd itsm-frontend && npm audit --registry=https://registry.npmjs.org --omit=dev --audit-level=high` 退出码 1，输出 `es-toolkit >=1.26.0 <1.53.1 / Severity: high / GHSA-mc5p-3gj7-h877`；CI 同命令在 `Security Scan / NPM Security Audit` 真实 FAILURE。
- **具体位置**：`itsm-frontend/package-lock.json:9718-9722` `node_modules/es-toolkit`（版本 1.45.1，resolved npmmirror）；上游声明 `es-toolkit: ^1.39.3`（`package-lock.json:18092`）。
- **根因**：`package-lock.json` 钉死有漏洞的传递依赖旧版 1.45.1；新披露漏洞 `GHSA-mc5p-3gj7-h877` 指出 `compat.template` 将攻击者可控 options 编译为可执行源码（三处注入点）。时间驱动的 CVE，非本次提交引入。
- **影响范围**：生产依赖树（`--omit=dev` 仍命中）；所有 PR 的 `NPM Security Audit` 非 required 门禁失败；商业交付中前端构建/托管镜像携带高危代码注入面。
- **严重程度**：P0（供应链安全 + 交付门禁阻断）。
- **不重复范围**：#399 处理 `itsm-cli/package-lock.json` 的 Trivy Gate；3 个 moderate（`next`/`semver`/`terser`）不触发 `--audit-level=high`，留待独立评估。

### 54.4 修复方案与依赖关系（最小可行）

零 `package.json` / 业务代码 / API / Schema / Migration / 路由 / 权限码 / 前端组件变更：仅将 `itsm-frontend/package-lock.json` 中 `es-toolkit` 的 `version` / `resolved` / `integrity` 三行升级至 `1.53.1`（满足上游 `^1.39.3`；npmmirror 与 npmjs 官方源 integrity 一致 `sha512-VhMc6IXme…`）。与在途 #399/#395–#398 零文件交集，merge-tree 0 冲突。

### 54.5 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 命令 | 结果 |
|:--|:--|:--|
| 红前置 | `npm audit --registry=https://registry.npmjs.org --omit=dev --audit-level=high`（未修复锁文件） | **FAIL**（1 high / 3 moderate，GHSA-mc5p-3gj7-h877） |
| 绿后置 | 同命令（修复至 1.53.1） | **PASS**（退出码 0，仅 3 moderate） |
| 全新安装 | `npm ci --legacy-peer-deps` + `require('es-toolkit/package.json').version` | **PASS**（退出码 0，解析为 `1.53.1`） |
| 类型/lint | `npm run type-check`、`npm run lint:antd` | **PASS**（均退出码 0） |
| 前端全量 Jest（默认 10s 超时） | `npm test -- --watchAll=false` | **FAIL 11 suites / 17 tests**（全部为 `Exceeded timeout of 10000 ms`，本机负载所致，非断言失败） |
| 前端全量 Jest（30s 超时归因复跑） | `npm test -- --watchAll=false --testTimeout=30000` | **PASS**（364/364 suites，3814 passed / 6 skipped，0 failed）——证明上行为本机负载 flaky |
| 门禁 | `bash scripts/parallel/gate-at-head.sh` | **PASS**（0 FAIL / 0 WARN，C.6 判定行一致，棘轮 388/71/173 不变） |
| 真实 PG / Playwright E2E / 部署 | — | **NOT_RUN**（无 DSN 与部署授权，不伪造） |

### 54.6 安全检查与数据库兼容性

- 敏感信息扫描：变更仅含锁文件三行与文档，无凭据/令牌/私钥；`git diff --check` 净。
- 供应链：升级在 semver 范围内，零新增依赖；`npm ci` 完整性校验通过。
- 数据库兼容性：**无影响**（零 schema / 迁移 / SQL / 初始化数据变更；无回滚数据风险，回滚点 `299a5e9ab`）。

### 54.7 代码变更、PR、未解决问题与下一轮建议

- 变更：`itsm-frontend/package-lock.json`（3 行）、`docs/audit/product-audit.md` §54、`docs/quality/defect-backlog.md` QA-0404、`.changes/unreleased/cl-20261223-84fbb1ec.yaml`。
- 未闭合：#399（Trivy Gate）与 #390/#391/#374/#373/#372/#395–#398 人工审批（瓶颈仍是审批非缺功能）；3 个 moderate 依赖漏洞；QA-0404 观察项「实体对象写是否必须钉租户谓词」需架构统一；真实 PG 并发复验与 Playwright E2E 需部署授权。
- 下一轮建议：①合并 #399 + 本 PR 后复核 main 的 Security Scan 全绿终态；②将「先租户读校验→写（含实体对象 `UpdateOne`/`DeleteOne`）必须钉租户谓词」纳入 `tenant-write-audit` 检测面，一次覆盖 QA-0403/0404 之外的未来回归；③在获得授权后做场景 A–L 的真实 PG + Playwright 验收。

- **PR #400 head CI 实读（`794d4831a`）**：关键目标 `NPM Security Audit` = **success**（红→绿实证）；`Docs Gate (C.6 hard)` / `Script Guard Tests` / `Go Vulnerability Check` / `pnpm Lockfile Guard` / `Secret Detection` / `Version Truth` 均 success；唯一 failure = `Trivy Gate (High and Critical)`（main 基线既有红，由在途 #399 处理，非本 PR 引入）；`Frontend`/`Lint`/`GA Gate` 在 CI 负载队列中，不预判结论。

---

## 55. 审批组四条写路径租户谓词收口（V7.11 r151 · 自动化触发，基准 `origin/main@7df5c9312`，2026-12-21 22:xx）

### 55.1 事实基线与审计结论
- 基准：`git fetch` 后 `origin/main=7df5c9312`（#371 QA-0382 团队成员富化收窄已合入）。开放 PR：#373（r149 QA-0383 超管权限数量展示，全部 required checks success，因 #371 合入后 docs 段末同锚点冲突转 `CONFLICTING`）、#372（r147 审计文档，`CONFLICTING`）。
- 并行会话在途认领（开工 22:19 实读 ledger）：`r150-enrichment-guard-o2m`（团队成员成员端点 + O2M 守卫扩面，工作树仅改测试尚未触及产品代码）、`r150-bpmn-cond-body`（BPMN 条件体，主树 WIP）。本轮代码范围全程避开其文件；其 docs 认领自 22:18 起 38 分钟无任何写入/进程/日志活动，按账本「僵死会话」口径回收 4 条 docs 认领（保留其守卫测试认领），随后按正常认领流程提交。
- 业务 P0=0；读面富化家族（第 1–15 例）已由 #371 收口。本轮转向**写路径越权面**（QA-0376 同族）：逐函数扫描 `handlers/`、`internal/services/`、`service/` 的 `UpdateOneID`/`DeleteOneID`，核验租户谓词是否钉在写语句本身，而非只做读校验。
- 审计命中：`handlers/group/service.go` 四条写路径读校验带租户谓词、写语句按全局主键执行 → **QA-0384（P1）**。其余 `UpdateOneID/DeleteOneID` 抽样核对均已把租户谓词写在写语句上（email_intake、ticket_view、ticket_category、project 等）或属身份/平台上下文（auth 改密与 sso provider 管理、平台配置）。

### 55.2 QA-0384 修复闭环（复现→根因→修复→回归）
- **复现**：ent Query 拦截器在首次 `GroupQuery` 命中目标组后把该组迁到租户 B（确定性 TOCTOU，不依赖 goroutine 时序）；随后以租户 A 调用 `UpdateGroup` / `DeleteGroup` / `AddUserToGroup` / `RemoveUserFromGroup` → 修复前四条路径全部返回 nil（HTTP 200），B 租组的描述被改写、组被删除、成员被增删。本租正控制绿。
- **根因**：四条写路径都先 `Query().Where(ID, TenantID).Only/Exist` 读校验，随后 `UpdateOneID(id)` / `DeleteOneID(id)` 不带租户谓词；读与写之间行归属变化（跨租重装 / 历史脏数据 / 并发写）时，本租请求按全局主键命中他租行。与 QA-0376 同族。
- **ent 语义发现**：`UpdateOneID(groupID).Where(tenant).AddMembers(u)` 这类**纯边更新**在 `sqlgraph.updater.node` 中因 `update.Empty()` 跳过带谓词的 UPDATE、直接改边，谓词形同虚设（探针 E 实测假绿）。因此两条边写路径同时 `SetUpdatedAt(time.Now())`，强制带租户谓词的 UPDATE 真实执行，0 行命中时 `ensureExists` 按同一谓词判定 NotFound。
- **修复**：四条写语句把 `group.TenantIDEQ(tenantID)` 钉在 UPDATE/DELETE 上；写侧 `ent.IsNotFound` 返回与读校验相同的「组不存在或无权访问」，不新增状态码、不改 API 契约；边写路径叠加 `SetUpdatedAt(time.Now())`。新增 `time` import 使守卫例外清单 `ListGroups WithMembers` 行号由 75:3 移至 76:3（TSV 同步 1 行）。
- **回归**：新增 `handlers/group/write_path_tenant_guard_test.go` 5 例（四条写路径各一负例 + 本租正控制），断言「返回 error + 他租行外部事实未变（描述未改/组仍在/成员未增删）」。

### 55.3 验证矩阵
| 项 | 命令 | 结果 |
|:--|:--|:--|
| 红前置（修复前） | `go test ./handlers/group -run 'Test(UpdateGroup\|DeleteGroup\|AddUserToGroup\|RemoveUserFromGroup)WriteCarriesTenantScope' -count=1 -v` | FAIL（4 例精确红 `An error is expected but got nil`；正控制绿） |
| 绿后置 | 同命令 + `TestGroupWritesSameTenantStillSucceed` | PASS（5/5，0.36s） |
| 反向注入 A/B/C/D | 各只摘一处写侧谓词（`MATCH_COUNT=1` 可编译） | 各自仅对应负例红、其余绿（判别力独立） |
| 探针 E | 保留 `Where` 仅摘 `SetUpdatedAt` | PASS（假绿 → 证明 ent 纯边更新跳过谓词） |
| 逐字恢复 | `cp`+`cmp` vs FIXED 备份 | BYTE_IDENTICAL，SHA256 `5720da3a…` |
| 整包回归 | `go test ./handlers/group ./internal/layering -count=1` | PASS（2.098s / 4.062s） |
| 全 handler 包回归 | `go test ./handlers/... -count=1` | PASS（EXIT=0，12m22s） |
| 静态门禁 | `bash scripts/static-gates/check-repo-go-quality.sh` | PASS（gofumpt v0.7.0 / vet / build 两模块） |
| 真实 PG / Playwright / 部署 | — | NOT_RUN（零 schema/迁移/路由/前端变更；enttest SQLite 已覆盖 TOCTOU 负例） |

### 55.4 交付与未闭合
- 业务代码仅 `handlers/group/service.go`（四处写语句）+ 新增 `write_path_tenant_guard_test.go` + TSV 行号 1 行；产出：本审计 §55 + backlog QA-0384 + 测试矩阵 r151 + changelog fragment `cl-20261221-3f9c2a71.yaml`。
- PR [#374](https://github.com/heidsoft/itsm/pull/374) 供人工审查（不合并/不部署/不打 tag/不迁移）；回滚点 `7df5c9312`。
- **安全检查**：未触碰凭据/secrets；`git diff --check` 净；敏感扫描 0。
- **数据库兼容性**：零 schema/迁移变更，无兼容性问题。
- 未闭合/下一轮：①#373/#372 解除 `CONFLICTING`（#373 是已全绿的 P0-B 修复，仅 docs 段末同锚点冲突）；②并行会话 r150 的团队成员成员端点第 16 例与 O2M 守卫扩面；③ QA-0341/0353 产品拍板；④ 场景 A–L E2E 需 prod 重建+部署授权。

## 56. 全量现状审计 + P0/P1 清单与依赖关系核验（V7.8 r147 · 自动化触发，基准 `origin/main@cace9007c`，2026-12-21 14:0x）

### 56.1 审计范围与方法
本轮为自动化触发的全量现状审计，遵循 Inspect → Reproduce → Design → Implement → Test → Review → Report 循环。基准 `origin/main = cace9007c007601f663119a2bedbec8c5fa78560`（本地主树 `1c23e2e56` 落后 36 提交，含他人 WIP，全程只读未碰；所有核验一律 `git show origin/main:<path>` 或 `git grep ... origin/main`，不读工作树）。隔离树 `.worktrees/r147-audit-20261221`，账本 `2026-12-21-r147-audit`。开工开放 PR 2（#370 QA-0381、#371 QA-0382，均 OPEN/MERGEABLE/BLOCKED 禁自批）、Issue 0。

方法：九方向回源码独立核验（不照搬历史结论、不凭命名推断功能），并对守卫例外清单（QA-0374）中每一处「待验证」候选逐条判定是否为可复现的真实越权。用户任务书措辞要求「选一个 P0 修复」，但按 r101/r122/r128/r134 判据——**不得为满足任务虚构 P0**；无干净未认领缺陷时不制造代码改动。

### 56.2 交付级 P0 核验（main CI 终态）
对 `cace9007c` 的 check-runs 逐项取证（GitHub API 实读，非 PR 标题/head）：

| 结论 | 检查项 |
|:--|:--|
| success（27 项） | Lint / Build / Test / Frontend / API Contract Check / API Field Naming Check / Backend Route Registration Check / Build documentation / Dependency Review / Deploy GitHub Pages / Docs Gate (C.6 hard) / Script Guard Tests / Engineering Contract Guard / Ent generated code drift / Fresh install · empty volume / GA Gate · Approved / Go Vulnerability Check / NPM Security Audit / pnpm Lockfile Guard / Real PostgreSQL integration guards / Secret Detection / Source/Test Coverage Guard / Swagger Docs Freshness / Trivy Gate (High and Critical) / Trivy Vulnerability Report / Version Truth 等 |
| skipped（1 项，正常） | Go Security Scan（非 required，配置性跳过） |

**FAIL = 0 → 交付级 P0 = 0。** 历史 §22/§23/§34/§36/§37 反复记载的「main 双红 / ga-gate 红点」已在 #324/#354 合并后闭环（§38 取证）。「PR head 绿 ≠ main 绿」判据继续成立，本轮以 main 终态为准。

### 56.3 业务 P0 核验（九方向源码回读）
| 方向 | 真实代码事实（origin/main） | 结论 |
|:--|:--|:--|
| 前后端目录与模块边界 | 新逻辑落 `handlers/<domain>/`，`internal/layering/` 棘轮守卫在（C.6.4 产物面 388） | 无 P0 |
| Ent/Schema/Migration/Seed 职责 | 迁移 SQL 手写；seeder checksum/fencing_token/ON CONFLICT 幂等（§38 复核） | 无新缺口 |
| Next.js 路由/API Client/权限 | 无本轮业务变更，沿用 §40 结论 | 无新缺口 |
| 工单与工作流状态机 | `Update → applyUpdate → TxTicketLifecycleUpdater` 同事务收敛；`PUT /tickets/:id/status` 终态与 `CloseTicket` 同路径；`AcceptTicket` version+status+tenant CAS + first_response_at 幂等 | 无 P0 |
| 租户/组织/用户/角色/菜单 | 主角色 ctx + 权限码 handler 层判定；菜单单一真源 | 无新缺口 |
| CMDB 统一配置模型 | `business_service`/`application_environment`/`deployment`/`runtime_instance`/`industrial_equipment` 类型 + 属性模板已在 `pkg/seeder/manifest_definitions.go` 落地；CI 走 `dto.CreateCIRequest`（ciTypeId 动态） | 无 P0（增强项另列） |
| 系统初始化/升级 | 空库 Fresh install check success；基线数据幂等（§38） | 无新缺口 |
| 自动化测试/CI/部署 | 见 §54.2，全绿 | 无 P0 |
| AI Agent/LLM/工具/审计 | `bpmnAI.POST(/generate)` 带 `RequirePermission("workflow","write")`；ExecuteTool RBAC+审批 CAS（§37/§40 复核在位） | 无新缺口 |

### 56.4 守卫例外清单候选逐条排除（本轮核心增量）
QA-0374 读面富化守卫例外清单（`internal/layering/testdata/user_enrichment_exceptions.tsv`）中标注「待验证/待核对」的条目，是本族历史缺陷的金矿（第 11–15 例均由此发现）。本轮对剩余候选逐条独立判定：

| 候选（清单位置） | 源码判定 | 结论 |
|:--|:--|:--|
| MSP `WithMspUser`（allocation_service_impl.go:335/386） | 委派关系展示 MSP 主体；MSP operator/customer tenant 是设计内的跨租户语义，且 `allocationDTOFromEdges` 只取 Name 与 customerTenantID，属授权范围内的委派展示 | 设计内，非泄漏 |
| BPMN 审计留痕 `User.Get`（compensation.go:187/471、executor.go:150/450/548、lifecycle.go:385） | actorID 一律取 `ctx.Value(bpmn.BPMNUserIDContextKey)`（认证操作人本人）或 `req.ActorUserID`（本人），反查 Name 仅填审计 UserName 字段；无跨主体输入 | 非泄漏 |
| `GetAssignRecommendations` 裸 `User.Get`（ticket_assignment_smart_service.go:205） | `availableUsers` 来自 `getAvailableUsers`，其查询已 `user.TenantIDEQ(req.TenantID)` + `ActiveEQ(true)`；req.TenantID 经 getTicket 同租户校验。裸 Get 是本租富化 | 非泄漏 |
| `CanUserAccessTicket` 裸 `User.Get`（ticket_workflow_service.go:1472） | 仅测试调用（`git grep` 全仓仅 `_test.go`），无生产入口；工单侧 `getTicket(ticketID, tenantID)` 已收窄 | 死代码，非 live |
| `TicketCoreService.validateAssignee` 缺 ActiveEQ（ticket_core_service.go:521） | `TicketCoreService` 全仓仅自身文件定义/调用，无 router/handler 装配；change/problem 域同名函数带在职校验 | 死代码，非 live |
| `TicketAssignmentService.AssignTickets`（:584） | 仅测试调用，live 走 `handlers/ticket/service.go:799` | 死代码，非 live |
| 通知三处 `User.Get`（ticket_notification_service.go:160/752/794） | 历史已随 #357 清退；清单标注「违规邮件随 #357 清退」 | 已处置 |
| group/common/bpmn-resolver 三族 | 已由 #369（r144）/#371（r146）/#370（r145）修复或在途 | 已修/在途 |

**本轮无干净未认领的可复现越权。** 守卫盲区（O2M 裸边 `WithMembers`/`QueryMembers`、`IDIn` 批量反查）已在 §41/§42 建议纳入检测面，本轮不扩面以免与在途守卫改动冲突。

### 56.5 P0/P1 清单与修复依赖关系
- **P0（业务）= 0；P0（交付级）= 0。** 无干净未认领 P0。
- **P1（干净未认领、可复现）= 0。** 富化泄漏家族第 1–15 例（QA-0352/0366/0368/0370/0373/0375/0377/0378/0379/0380/0381/0382 等）已全部修复或在途 PR。
- **P2 增强方向（路线图，非缺陷，不虚构为 P1）**：①排班独立建模（DutyRoster/OnCallSchedule/EscalationPolicy 无独立 ent schema）；②AI Pipeline 完整 Execution Trace / Tool Allowlist / HITL 编排；③商业化场景二/三 E2E 需真实 WMS/MES 接口或模拟适配器。均需产品拍板或部署授权，非本轮可做切片。
- **依赖关系**：唯一交付瓶颈是**人工审批**——#370/#371 待审（BLOCKED 仅因禁自批），合并后 main 需复核 CI 终态；QA-0341（首单自动分配）/QA-0353（幂等键语义）待产品决策；场景 A–L E2E 需 prod 重建+授权。

### 56.6 证据链与验证矩阵
| 项 | 命令/证据 | 结果 |
|:--|:--|:--|
| 交付级 P0 | `gh api repos/heidsoft/itsm/commits/cace9007c/check-runs` | 27 success / 1 skipped / 0 FAIL |
| 基线真实性 | `git fetch origin` + `git rev-parse origin/main` + `git rev-list --count HEAD..origin/main` | origin/main=cace9007c；主树落后 36 |
| 状态机/AI 权限 | `git show origin/main:handlers/ticket/service.go`（applyUpdate 收敛）、`handlers/bpmn/ai_generator.go`（RequirePermission） | 在位 |
| 守卫候选排除 | `git grep ... origin/main`（CanUserAccessTicket/TicketCoreService/AssignTickets 调用点）、`git show origin/main:...`（各富化点） | 全部排除 |
| CMDB/SLA 落地 | `git show origin/main:pkg/seeder/manifest_definitions.go`、`git grep LoadTenantLocation/ExcludeHolidays` | 在位 |
| 真实 PG / Playwright | 本轮零业务变更、未部署 | NOT_RUN（非缺陷） |

### 56.7 未解决问题与下一轮建议
1. **#370/#371 人工审批**（唯一交付瓶颈，瓶颈是审批不是缺功能）；合并后最新 main 复核 required checks + GA Gate 终态。
2. QA-0341/0353 产品拍板；场景 A–L E2E 需 prod 重建+部署授权。
3. 建议把 O2M 裸边（`WithMembers`/`QueryMembers`/`WithUsers`）与 `IDIn` 批量反查纳入 `TestReadFaceEnrichment` 守卫检测面（本轮不扩面；由在途守卫改动收口后评估）。
4. 本轮零业务代码/schema/路由/权限码/API/前端变更；产物仅本审计 §54 + fragment。回滚点 `cace9007c`。

## 57. V7.2 收敛专项 r149：P0-A 超管权限数量列显示 0（基准 `origin/main@a4c5d570c`，2026-12-21）

### 57.1 专项背景与审计基准
- 任务书来自资料库《CloudMesh ITSM V7.2 产品功能收敛与核心能力正式化专项》（V7.1 协议继承，P0-A/B/C/D 优先，验收=真实业务闭环非报告篇幅）。
- 基准 `origin/main@a4c5d570c`；开放 PR 2（#371 MERGEABLE 待审批、#372 CONFLICTING 审计文档）；Issue 0；账本无同日冲突认领。
- 主树 HEAD `1c23e2e56` 落后 36 提交且含他人 WIP，全程只读；操作树 `.worktrees/r149-superadmin-perm`（新分支 `fix/v7.9-r149-superadmin-perm`）。

### 57.2 P0 四方向真实现状（不虚构缺口）
| 方向 | 现状 | 依据 |
|:--|:--|:--|
| P0-A 超管权限显示 0 | **真实存在，本轮修复** | 前端 render `permissions?.length \|\| 0` vs 后端 super_admin 全局旁路（Login `["*"]`，DB 永不播种）——展示与生效语义背离 |
| P0-B 配置继承 | 已有 `internal/services/config_inheritance_service.go` 实现与专项 | 源码在位，无本轮新证据的缺口；不重复审计 |
| P0-C BPMN 正式化 | 大量在位（设计器/发布/绑定/会签/补偿/退回）且 15 轮富化家族已收口 | `handlers/bpmn/` 40+ 文件含各异常路径测试；近期 QA-0381 修复覆盖候选组解析 |
| P0-D 服务目录人工履约 | `service_catalog` + `provisioning` 域在位（人工履约与自动交付成熟度分离已在注释中体现） | 源码结构；无用户可见失败报告 |

按任务书「不虚构」与 r101/r122/r128/r134 判据，P0-A 是唯一「任务书点名 + 源码可复现 + 无在途修复」的干净 P1 级切片，选定为本轮纵向闭环。

### 57.3 根因链（复现 → 根因 → 修复 → 回归）
- **复现**：角色列表 super_admin 行「权限数量」= 0，而该账号实际持全量权限。
- **根因**：后端 `userPermissions`（`auth/service.go`）对 super_admin 返回 `["*"]` 全局旁路；`role_permission_guard_test.go` 契约明确豁免其 DB 播种；`getRolePermissionsByIDs` 按 DB 查询正确返回空。缺陷纯在前端 render 把「DB 无行」渲染成「0 权限」。
- **修复**：新增导出纯函数 `permissionCountDisplay(permissions, roleCode, t)`——super_admin 展示 i18n 键 `roles.wildcardPermission`（「全部权限（通配授权）/All Permissions (Wildcard Grant)」），其余角色真实计数。零后端变更（后端口径本就正确）。
- **回归**：`role-permission-display.test.ts` 并入 3 断言（超管非 0 且命中 i18n / 英文不暴露 key / 其余角色真实计数）；**反向验证**：中和 `if (false && roleCode === 'super_admin')` → 2 例精确红（判别力确认）；恢复后 11/11 绿。

### 57.4 验证矩阵（全部实跑）
| 项 | 命令 | 结果 |
|:--|:--|:--|
| 专项回归 | `npx jest role-permission-display --testTimeout=30000` | PASS 11/11 |
| 反向验证 | 中和 super_admin 分支 | 2 例精确红 → 恢复 BYTE_IDENTICAL |
| 类型 | `npm run type-check` | PASS（0 error） |
| 组件规范 | `npm run lint:antd` | PASS（存量基线内 0 新增） |
| 真实浏览器/多租户/部署 | — | NOT_RUN（纯前端展示层修复，验收见 §56.5 浏览器步骤） |

### 57.5 交付与未闭合
- 变更：前端 3 文件（page.tsx / 测试 / translations.ts）+ backlog QA-0383 + changie 分片 `cl-20261221-7a00941f.yaml` + 本审计节。零后端/schema/迁移/路由/权限码/API 变更。
- 浏览器验收步骤（可操作）：以任意租户管理员登录 → 管理 → 角色管理 → super_admin 行权限数量列应显示「全部权限（通配授权）」而其他角色显示数字。
- 未闭合：#371/#372 人工审批（交付瓶颈仍是审批非缺功能）；QA-0341/0353 产品拍板；P0-B/C/D 深度专项验收（本轮只核实在位性）。
- 下一轮优先（≤3）：① P0-C BPMN「界面新建流程→发布→绑定→工单→待办→归档」全旅程 Playwright 实测（任务书 §7）；② P0-B 配置继承回归测试补齐（继承/恢复继承/非法覆盖/安全策略不可降级四象限）；③ #371/#372 审批跟进。

## 58. 全量现状审计 + QA-0411 CLI 锁文件 es-toolkit 高危代码注入阻断 Trivy Gate（V8.19 r179 · 自动化触发，基准 `origin/main@64b493f1b`，2026-12-23）

### 58.1 开场真实状态（Inspect）

- 基准 `origin/main = 64b493f1b`（已合并 #399 `http-cache-semantics`、#400 前端 `es-toolkit`、#390 审批工作流写路径）；主树 `1c23e2e56` 落后 70+ 且含他人 WIP，全程只读；隔离树 `.worktrees/r179-audit-20261223`（分支 `fix/v8.19-r179-audit-20261223`），账本 `r179-audit-20261223`。
- 开放 PR 18（10 dependabot + #401/#398/#397/#396/#395/#391/#374/#373/#372），开放 Issue 0；并行活跃会话 `r177-bpmn-assignee-tenant`、`r178-ticket-priority-vocab`、`r168-qa0386-pg-closure` 各自认领避让。
- `origin/main@64b493f1b` 分支保护 required 四项（`Lint`/`Build`/`Test`/`Frontend`）与核心门禁（Docs Gate C.6 / API Contract / Swagger Freshness / Secret Detection / Version Truth / NPM Security Audit / Go Vulnerability Check）逐项实读均 success。
- **唯一真实 red**：`Security Scan / Trivy Gate (High and Critical)`（run `51261995375` / job `158346056834`）FAILURE。日志实读：`Total: 1 (HIGH: 1, CRITICAL: 0)`，`es-toolkit 1.45.1 → 1.53.1`，`CVE-2026-144776`，即 GHSA-mc5p-3gj7-h877 高危代码注入。`.trivyignore` 仅豁免 `CVE-2026-48779`（ws 误报）。这不是历史遗留描述：**#400 只修了 `itsm-frontend/package-lock.json`，同源漏洞仍留在 `itsm-cli/package-lock.json`**。

### 58.2 九方向回源码审计与真实 P0/P1 清单（不虚构 P0）

| 方向 | 回源码核验点 | 结论 |
|:--|:--|:--|
| 工单/工作流状态机 | `handlers/ticket/service.go:297` `applyUpdate` → `TxTicketLifecycleUpdater`；`handlers/ticket/contracts.go:75` 同事务完整字段集 + 客户端 version CAS | 在位，无新增 P0 |
| IAM/RBAC/多租户 | `go run ./cmd/tenant-write-audit`：119 findings / 131 基线 / 1 条同事务回填误报（`root_cause_analysis_service.go:379`）；另手工横切 `UpdateOneID`/`DeleteOneID` 93 处 | 无干净未认领新增越权 P0 |
| 初始化/基线幂等 | `internal/initialization/engine.go` checksum + fence | 在位 |
| SLA 工作日历 | `internal/services/sla_policy_service.go:40/58/159/291` BusinessHours / ExcludeHolidays / 窗口提取 | 在位 |
| 通知可靠性 | `handlers/notification/delivery_handler.go:302` MaxAttempts | 在位 |
| CMDB 统一 CI | `handlers/cmdb/` + 统一 ConfigurationItem / 属性模板 | 在位 |
| AI 三道 Gate | `handlers/ai/handler.go:60` ExecuteTool 按角色过滤工具 + 写工具审批 | 在位 |
| Ent 工程化 | 142 schema、增量生成、`Ent generated code drift` success | 在位 |
| 前端状态/权限 | 菜单基线与权限码守卫在位 | 在位 |

**真实 P0/P1 清单与修复依赖关系**：

| 编号 | 级别 | 问题 | 位置 | 依赖 / 状态 |
|:--|:--|:--|:--|:--|
| **QA-0411** | **P0 供应链交付门禁**（HIGH CVE） | `es-toolkit@1.45.1` `compat.template` 代码注入（CVE-2026-144776 / GHSA-mc5p-3gj7-h877），令 main 与每条 PR 的 `Trivy Gate` 真实 FAIL | `itsm-cli/package-lock.json:310-313` | **本轮唯一纵向切片**；与 #400（前端锁文件）互补、零冲突 |
| QA-0405 | P0 职责分离（BPMN 首个待办归属提交人） | `bpmn_process_executor.go:1337` 分配优先级错误 | `internal/services/` | 在途 **#401**，待人工审批；本轮不重复 |
| QA-0407 / QA-0408 | P1 BPMN 流程变量裸写入 | 分配节点写他租/停用处理人、升级动作写词表外优先级 | `service/bpmn/ticket_handler.go` | 并行会话 r177 / r178 在途，本轮避让 |
| QA-0384/0389/0390/0391/0392/0393/0394 | P1 写路径 TOCTOU 家族（7 例） | 先租户读校验→裸主键写 | 各域 service/repository | 已合并或在途 #391/#374，等待人工审批 |
| QA-0409 / 模板 taskPurpose | P2 观察项 | 活动日志操作者归因、21 个老模板缺显式 taskPurpose（桥接层有语义推断兜底） | `internal/services/ticket_service.go:1963`、`internal/bpmntemplates/` | 不阻断商业交付，留待后续切片 |

**核心判断**：业务交付级 required P0 = 0（不虚构业务 P0）；当前对商业交付影响最大的**可复现 P0** 是残留于 CLI 锁文件的高危代码注入，它使 `Trivy Gate` 在 main 与全部 PR 上持续红灯。按「一轮一个纵向切片」选中 QA-0411。

### 58.3 QA-0411 复现 / 根因 / 影响范围

- **复现方式**：`cd itsm-cli && npm audit --registry=https://registry.npmjs.org --omit=dev --audit-level=high` 退出码 1，报 `es-toolkit >=1.26.0 <1.53.1 / Severity: high / GHSA-mc5p-3gj7-h877`；CI 侧 `Trivy Gate (High and Critical)` 同步 FAIL，`Total: 1 (HIGH: 1)`。
- **具体位置**：`itsm-cli/package-lock.json:310-313` `node_modules/es-toolkit`（`1.45.1`，resolved npmmirror）；上游 `@inklint/...` 声明 `es-toolkit: ^1.39.10`（`package-lock.json:438`）。
- **根因**：#400 仅升级前端锁文件，CLI 锁文件独立钉死旧版 `1.45.1`；`compat.template` 将攻击者可控的 options 编译为可执行源码（三处注入点）。时间驱动 CVE，非本轮提交引入。
- **影响范围**：`itsm-cli` 依赖树（Trivy `fs` 全仓扫描 `scan-ref: '.'`，不看 dev/prod）；`Trivy Gate` 对 main 及全部 PR 红灯，阻塞商业化安全交付门禁。
- **严重程度**：P0（供应链安全 + 交付门禁阻断）。
- **不重复范围**：#399 已处理 `itsm-cli/package-lock.json` 的 `http-cache-semantics@4.2.0`；#400 已处理前端锁文件；本轮只改 CLI 锁文件 `es-toolkit` 三行，与两者零行交集。

### 58.4 修复方案与依赖关系（最小可行）

零 `package.json` / 业务代码 / API / Schema / Migration / 路由 / 权限码变更：仅将 `itsm-cli/package-lock.json` 中 `es-toolkit` 的 `version` / `resolved` / `integrity` 三行升到 `1.53.1`（满足上游 `^1.39.10`；npmmirror 与 npmjs 官方源 integrity 一致 `sha512-VhMc6IXmexu8iYFfL2aaAww6IvJTdHlqBLruLoEUs33YD4IcP5DdZcLOybMsMmmLsiy1c8PsiLsrM0DdIuuRUA==`）。

### 58.5 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 命令 | 结果 |
|:--|:--|:--|
| 红前置 | `cd itsm-cli && npm audit --registry=https://registry.npmjs.org --omit=dev --audit-level=high` | **FAIL**（1 high，GHSA-mc5p-3gj7-h877）；CI Trivy Gate 同步 FAIL |
| 绿后置 | 同命令（修复至 `1.53.1`） | **PASS**（退出码 0，`found 0 vulnerabilities`） |
| 全新安装 | `npm ci --legacy-peer-deps --no-audit --ignore-scripts` + `require('es-toolkit/package.json').version` | **PASS**（解析 `1.53.1`，integrity 校验通过） |
| CLI 类型/构建 | `npm run typecheck`、`npm run build`、`test -f dist/index.js` | **PASS** |
| CLI 测试套件 | `npm test`（build + `node --test tests/*.test.mjs`） | **PASS**（108/108，0 fail） |
| 门禁 | `bash scripts/parallel/gate-at-head.sh`、`bash scripts/docs-gate/run-all.sh` | 提交前实跑记录见 PR 描述 |
| Trivy Gate 远端复验 | GitHub Actions `Security Scan`（run `51263716907`，head `ff3e2183e`） | **PASS**（`Trivy Gate (High and Critical)` = **success**，红→绿实证；同 run 的 `NPM Security Audit` / `Go Vulnerability Check` / `Secret Detection` / `pnpm Lockfile Guard` 均 success，`Go Security Scan` 正常 skipped） |
| 真实 PG / Playwright E2E / 部署 | — | **NOT_RUN**（零业务变更、无 DSN 与部署授权，不伪造） |

### 58.6 安全检查与数据库兼容性

- 敏感信息扫描：变更仅含锁文件三行与文档，无凭据/令牌/私钥；`git diff --check` 净。
- 供应链：升级在 semver 范围内，零新增依赖；`npm ci` integrity 校验通过。
- 数据库兼容性：**无影响**（零 schema / 迁移 / SQL / 初始化数据变更；无回滚数据风险，回滚点 `64b493f1b`）。

### 58.7 代码变更、PR、未解决问题与下一轮建议

- 变更：`itsm-cli/package-lock.json`（3 行）、`docs/audit/product-audit.md` §58、`docs/quality/defect-backlog.md` QA-0411、`.changes/unreleased/cl-20261223-0411f0a9.yaml`。
- 未闭合：#401/#398/#397/#396/#395/#391/#374/#373/#372 人工审批（唯一交付瓶颈仍是审批非缺功能）；QA-0409 活动日志操作者与老模板 taskPurpose 属 P2；真实 PG 并发复验与 Playwright 场景验收需部署授权。
- 下一轮建议：①本 PR 合并后复核 main 的 `Trivy Gate` 终态转绿（全仓供应链门禁闭环）；②合并 #401 后按序处理 #396 rebase，再推进 r177/r178 的 BPMN 流程变量写入收口；③将「先租户读校验→裸主键写」纳入静态守卫检测面，一次覆盖未来回归。

## 59. 全量现状审计 + QA-0405 BPMN 首个待办归属提交人（P0 职责分离）修复（V8.16 r176 · 自动化触发，基准 `origin/main@299a5e9ab`，2026-12-23）

### 59.1 基线与交付状态

- `origin/main=299a5e9ab`（r173 审计与 #394 合并后基线）；主树 `1c23e2e56` 落后 70+ 且带他人 WIP，全程只读。隔离树 `.worktrees/r176-audit-20261223`（分支 `fix/v8.16-r176-audit-20261223`），账本 `r176-audit-20261223`。
- 开工开放 PR 20、Issue 0；main HEAD check-runs 27 success / 1 skipped（Go Security Scan 正常）/ 1 failure（`Trivy Gate (High and Critical)`，非 required、时间驱动，`http-cache-semantics@4.2.0` 命中 CVE-2026-93750，在途 #399 已修未合并；#400 修 `es-toolkit@1.45.1` GHSA-mc5p-3gj7-h877 未合并）。活跃认领仅 `r175-automation-write-validation`（5 项，避让）。
- 与 r173 相同：`go run ./cmd/tenant-write-audit` 120 findings / 131 基线 / 仅 1 条同事务回填编号误报（`root_cause_analysis_service.go:379`），无新增跨租裸写。

### 59.2 九方向真实代码审计结论（均在 `origin/main@299a5e9ab` 回源码核验）

| 方向 | 证据（文件:位置） | 判定 |
|:--|:--|:--|
| Handler 直接操作 DB | `handlers/ticket/handler.go` 无 `client.` 调用；数据访问经 `repository_impl.go` | 符合分层 |
| 业务逻辑分散 / 双实现 | `internal/services/ticket_service.go:1852`、`ticket_lifecycle_service.go:144` 仍存两份不可达 `EscalateTicket` 与硬编码 `1/2/3` 的 `getEscalationAssignee`（见 §P2-2） | 技术债，非 live |
| 前端状态枚举一致性 | 工单/流程状态枚举由 API DTO 驱动，无独立状态机复刻 | 未见新增漂移 |
| 权限仅前端 | 路由 `RequirePermission` + `rbac_precheck_gen.go` 由 `cmd/authz-gen` 同步；AI `ExecuteTool` 走 RBAC + 审批 Gate（`handlers/ai/handler.go:60-100`） | 服务端授权在位 |
| 租户过滤重复 | `tenant-write-audit` 120/131 基线，无新增；历史 TOCTOU 家族已修 7 例（#374/#389/#390/#391/#392/#393/#394），剩余同族候选见 §57.3 | 见 P1 清单 |
| 事务边界 / 状态一致性 | 工单审批 `ticket_workflow_service.go:704-760` 已把 BPMN 桥接 + 业务写入收进同一事务 CAS；**但起流首个待办归属错误**（P0-1） | **P0-1 本轮修复** |
| Ent 生成 / 迁移 | `Makefile:281-294` 增量隔离暂存 + `--check` 漂移守卫；142 schema；迁移为手写 SQL，与 seed 分离 | 符合现状约束 |
| 初始化 / 基线数据 | `internal/bootstrap/app.go` 按 checksum 幂等 seed（`app.go:1180`），fresh-install 门禁 success | 未见 P0 |
| SLA / 通知 / CMDB / AI | `service/sla/engine.go` 支持 business hours + exclude holidays；通知 `MaxAttempts`；CMDB 统一 CI 类型与属性模板；AI 三道 Gate + principal 从认证上下文 | 无干净未认领 P0 |

### 59.3 真实 P0/P1 问题清单（含复现、根因、影响、修复方案与回归方法）

| ID | 严重度 | 文件路径与位置 | 复现 / 根因 / 影响 | 修复方案与回归测试 | 状态 |
|:--|:--|:--|:--|:--|:--|
| **QA-0405** | **P0** | `internal/services/bpmn_process_executor.go:1211-1215,1337-1354`；`ticket_workflow_service.go:2300-2312`；`bpmn_approval_bridge_service.go:90-113` | `POST /api/v1/tickets` 以 `end_user` 建单后，`GET /api/v1/bpmn/tasks?status=created` 返回自己工单的「任务分配」待办（`assignee=requester_id`）；`requester_id` 排在分派规则与 `assignee_id` 之前，且 `normalizeTaskPurpose("")` 默认 `work` 使 21 个模板中的 20 个审批节点也失效。违反 SoD、服务台队列为空、管理员规则被静默绕过（商业场景 A 跑不通） | 显式派单 `assignee_id` → 租户分派规则 → 仅显式声明 `taskPurpose` 才允许发起人兜底；未声明用途节点留 `unassigned(requester_self_assignment_filtered)`；审批用途复用 `inferredTaskPurposeFromNode`；接受/分配同步写 `assignee_id`。回归：4 条新用例 + 6 条既有断言按新语义校准 + 3 路反向中和 | **本轮修复（§57.5）** |
| QA-0406 | P1 | `internal/services/ticket_workflow_service.go:831,840,963,971` | `ApproveTicket` 先 `getTicket(tenantID)` + `TicketApproval` 租户读校验，再在事务内裸 `UpdateOneID(req.TicketID).SetStatus("approved"/"rejected")`；与 QA-0384/0389/0390/0391/0392/0393/0394 同族 TOCTOU 写越权 | 四处写叠加 `ticket.TenantID(tenantID)` 与 `IsNotFound` 同口径；`baseent.Interceptor` 搬家复现 + 反向中和 | 未修（下一轮候选） |
| QA-0407 | P1 | `handlers/ticket/repository_impl.go:574`（#397 已修）、`dto/ticket_dto.go:307` | `POST /tickets/:id/escalate` Swagger 承诺升优先级且 `reason` 必填，实现只改 `status=in_progress`；实测 priority 不动、SLA 档位不变 | #397 按 `low→medium→high→urgent→critical` 同 CAS 升一档；真实 HTTP+DB 复现已录 | **#397 在途，待审批** |
| QA-0408 | P1 | `itsm-cli/package-lock.json`（#399）、`itsm-frontend/package-lock.json`（#400） | 时间驱动高危 CVE 使 `Trivy Gate`/`NPM Security Audit` 对每条 PR 真红，阻塞全部在途 PR 的 UNSTABLE→CLEAN | 锁文件定点升级，零业务代码；#399/#400 均已实测红→绿 | **在途，待审批** |
| QA-0409 | P1 | `internal/services/ticket_service.go:2015-2026` | `first_response/resolved/closed` 活动日志 `user_id=0`，`assigned` 把受理人当操作者；历史页无法回答「谁解决的」 | 需先定事实来源（`audit_logs` 含真实 `user_id`）并评估 `resolved_by/closed_by` 持久语义 | 未修（需产品拍板） |
| QA-0410 | P2 | `internal/bpmntemplates/bpmn/*.bpmn`（1/21 声明 `taskPurpose`） | 20 个模板未声明用途，是 P0-1 的放大因子；补声明需同时处理存量租户库已固化 XML | 独立批次 + 存量定义迁移策略，不与引擎改动混装 | 未修（依赖 P0-1） |

### 59.4 修复依赖关系

```
#399 (http-cache-semantics) + #400 (es-toolkit) ──► 供应链门禁转绿、在途 PR 解 UNSTABLE
        │
        ▼
#396 (QA-0388 分配规则复用 txc) ──► QA-0405 (本轮 P0-1，同 resolveTaskAssignment 区域，需按序合并)
        │                                  │
        ▼                                  ▼
#397 (escalate 升优先级)          QA-0410 (21 模板补 taskPurpose + 存量迁移)
QA-0406 (审批写路径 TOCTOU) ──► 与 #389/#390/#391 同静态守卫检测面
QA-0409 (活动日志操作者) ──► 需先决定事实来源与 schema 扩展
```

**与 #396 的合并指引**：#396 把 `getDefaultAssignee` 签名改为 `(ctx, txc, instance, task)` 并改了 `resolveTaskAssignment` 中两处调用；本轮在 `resolveTaskAssignment` 新增显式派单分支与一处 `getDefaultAssignee` 调用。合并时保留双方语义：审批分支 + 非审批分支所有 `getDefaultAssignee` 调用统一传 `txc`（`txc==nil` 时 fail-closed），并保持 `assignee_id → assignment_rule → 显式用途 requester 兜底` 顺序。先合 #396 再 rebase 本 PR 可零手工解冲突。

### 59.5 本轮修复（QA-0405 最小可行切片）

- **代码**：`bpmn_process_executor.go` `resolveTaskAssignment` 重排优先级并新增 `declaredPurpose` 准入；`bpmn_approval_bridge_service.go` 抽出 `inferredTaskPurposeFromNode` 作为业务桥接与引擎共用的唯一用途推断判据；`ticket_workflow_service.go` `advanceTicketWorkflowSteer` 同事务 CAS 写 `assignee_id` 与 `requester_id`。
- **测试**：新增 4 条判别用例（`bpmn_process_executor_assignment_test.go`）；按新语义校准 6 条把旧回退行为当基线的既有断言（`ticket_workflow_assign_steer_test.go`、`ticket_type_workflow_e2e_test.go`、`handlers/bpmn/instance_tasks_and_start_owner_test.go`），保留其原本保护的不变量（身份认证不可变、跨租读隔离、显式认领不可回收、实例任务全量返回）。
- **零变更面**：零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端 / 新增生产文件（C.6.4 棘轮 388/71/173 不变）。

### 59.6 测试与安全检查报告

| 项 | 命令 / 方式 | 结果 |
|:--|:--|:--|
| 红前置 | 4 条新用例在未修复代码上运行 | **FAIL 4/4**（精确红：`requester_id` 抢占 `assignee_id`/规则/审批节点） |
| 绿后置 | 同上 + 全部既有分派/推进用例 | **PASS** |
| 反向验证 A | 中和 `inferredTaskPurposeFromNode` 推断 | 推断审批用例精确红；`cp`+`cmp` BYTE_IDENTICAL 恢复 |
| 反向验证 B | 中和优先级顺序（ requester_id 插到最前） | 3 条新用例精确红；BYTE_IDENTICAL 恢复 |
| 反向验证 C | 中和 `vars["assignee_id"] = steer` | 接单/分配归属 2 条精确红；BYTE_IDENTICAL 恢复 |
| 域回归 | `go test ./internal/services/ ./handlers/ticket/ ./handlers/bpmn/ ./handlers/change/ ./handlers/release/ ./internal/layering/ -count=1` | **PASS**（详见验收报告） |
| 静态 / 安全 | `gofumpt -l` / `go vet` / `git diff --check` / 暂存区敏感扫描 / `gate-at-head.sh` / `docs-gate` | 见本轮 PR 与日报 |
| 真实 PG / Playwright / 部署 | — | **NOT_RUN**（无 DSN 与部署授权，不伪造 E2E） |

### 59.7 未解决问题与下一轮建议

1. 唯一交付瓶颈仍是 **PR 审批队列**（20 个开放 PR，含 #399/#400 供应链门禁与 #396/#397）；无干净未认领业务 P0，按「不虚构问题」原则本轮只切 QA-0405。
2. 下一轮建议按依赖顺序：先合 #396 → 合 #399/#400 解门禁 → QA-0406 审批写路径 TOCTOU（可与 #390/#391 合并为静态守卫检测面）→ QA-0407 活动日志操作者（需产品拍板持久语义）。
3. 商业场景 A–L 真实浏览器/PG E2E 仍 BLOCKED（需 prod 重建与授权），本轮未伪造通过结论。

---

## 60. 全量现状审计 + 解除 QA-0405（P0 职责分离）PR #401 合并冲突（V8.21 r181 · 自动化触发，基准 `origin/main@85f5c510e`，2026-12-23 16:0x）

### 60.1 开场真实状态（Inspect）

- 基准 `origin/main = 85f5c510e1566a592f7304bc13de0396a0887ff2`（已合并 #373 超管权限展示、#372 审计、#374 审批组写路径、#391 CMDB CI 标签/关联边、#390 审批工作流删路径）；主树 `1c23e2e56` 落后 70+ 且含他人 WIP，全程只读；隔离树 `.worktrees/r181-audit-20261223`（分支 `fix/v8.21-r181-audit-20261223`），账本 `r181-audit-20261223`。
- 开放 PR 16（10 dependabot + #402/#401/#398/#397/#396/#395），开放 Issue 0；并行活跃认领 `r180-sla-seed-priority-vocab`（`.changes/unreleased/`、`docs/quality/defect-backlog.md`、seeder 三个文件）全程避让。
- `main@85f5c510e` check-runs 逐项实读：20 success / 1 skipped（`Go Security Scan` 正常）/ 1 failure = `Trivy Gate (High and Critical)`（job `158387976955`：`Total: 1 (HIGH: 1)`，`es-toolkit 1.45.1 → 1.53.1`，`CVE-2026-144776`；根因 `itsm-cli/package-lock.json:310-313` 未修，#402 已修但同因文档段末冲突转 `CONFLICTING`）。required 四项全绿。
- `go run ./cmd/tenant-write-audit` 实跑：112 findings / 131 基线 / 1 条基线外新增（`root_cause_analysis_service.go:379` 同事务刚建行回填编号，已由 r162/r173 判为误报），无新增跨租裸写。

### 60.2 九方向回源码审计（均基于 `origin/main@85f5c510e`）

| 方向 | 真实证据（文件:位置） | 结论 |
|:--|:--|:--|
| 目录与模块边界 | `handlers/<domain>/` + `internal/services/` + `service/` 共享层；`handlers/ticket/handler.go` 内 `client.` 调用 0 处 | 符合分层不变量 |
| Ent / Migration / Seed | 142 schema；`Makefile` 增量隔离暂存生成 + `Ent generated code drift` success；迁移手写 SQL，与 seed 分离；`internal/bootstrap/app.go:1180` checksum 幂等 seed | 符合现状约束，无 P0 |
| Next.js 路由 / 组件 / 权限 | 菜单与权限码由 `rbac_precheck_gen.go` + `cmd/authz-gen` 同步；#373 已修超管通配授权展示 | 未见新增漂移 |
| 工单 / 工作流状态机 | `internal/services/ticket_workflow_service.go:705/738/789/815` 审批与业务写入收进同一事务 CAS；**但 `bpmn_process_executor.go:1337-1354` `resolveTaskAssignment` 把 `requester_id` 排在 `assignee_id` 与分派规则之前，`normalizeTaskPurpose("")` 默认 `work`** | **QA-0405 P0 仍在 main** |
| 租户 / 组织 / 用户 / 角色 / 权限 | `tenant-write-audit` 112/131 基线；写路径 TOCTOU 家族已修 7 例（#374/#389/#390/#391/#392/#393/#394）；读面富化泄漏家族 15 例已全收口 | 无干净未认领新增越权 |
| CMDB 统一 CI 与关系 | `handlers/cmdb/` + `internal/services/configuration_item_service.go` 统一 CI 类型/属性模板/关系边，租户谓词在位 | 在位 |
| 系统初始化 / 升级 | 幂等 checksum + fencing；fresh-install 门禁 success | 在位 |
| 自动化测试 / CI / 部署 | required 全绿；唯一 red 为时间驱动供应链门禁（见 60.1） | 见 P0-2 |
| AI Agent / LLM / 工具调用 | `handlers/ai/handler.go:36-100` 身份守卫 + `HasResourcePermission` 工具过滤 + 写工具审批 Gate；principal 取认证上下文 | 在位 |

### 60.3 真实 P0/P1 问题清单与修复依赖关系

| 编号 | 级别 | 位置与复现 | 根因 / 影响 | 修复方案与回归方法 | 依赖 / 状态 |
|:--|:--|:--|:--|:--|:--|
| **QA-0405** | **P0（业务职责分离）** | `internal/services/bpmn_process_executor.go:1337-1354`、`ticket_workflow_service.go:2300-2312`、`bpmn_approval_bridge_service.go:90-113`。**本轮在 `main@85f5c510e` 实测复现**：把 #401 的 4 条判别用例投入未修复源码，`go test ./internal/services -run TestResolveTaskAssignment` **FAIL 4/4**（`expected assignment_rule, actual requester_id`；`expected unassigned, actual assigned`） | `requester_id` 排在显式派单与租户分派规则之前，且 `normalizeTaskPurpose("")` 默认 `work` 使 20/21 内置模板未声明用途节点（含 `ticket_general_flow` 任务分配与审批）把发起人写成自己的待办；服务台队列为空、管理员分派规则静默失效、审批节点可自批；直接破坏任务书「BPMN 首个待办不会错误地归属提交人」与商业场景 A | 优先级重排 `assignee_id → 分派规则 → 仅显式声明 taskPurpose 才允许 requester 兜底`；抽 `inferredTaskPurposeFromNode` 供业务桥接与引擎共用；`advanceTicketWorkflowSteer` 同事务 CAS 写 `assignee_id` 与 `requester_id`。回归：4 条新用例 + 6 条既有断言校准 + 3 路反向中和 | **本轮解除 #401 段末同锚点冲突并保留双方审计（§57 顺延 §59、本轮 §60）**，PR #401 恢复 MERGEABLE；待人工审批 |
| **QA-0411** | **P0（供应链交付门禁）** | `itsm-cli/package-lock.json:310-313` `es-toolkit@1.45.1`；`npm audit --registry=https://registry.npmjs.org --omit=dev --audit-level=high` 退出码 1；CI `Trivy Gate` `Total: 1 (HIGH: 1)` | #400 只修前端锁文件，CLI 锁文件残留 CVE-2026-144776 / GHSA-mc5p-3gj7-h877 高危代码注入；`.trivyignore` 仅豁免 `ws`，使 main 与全部 PR 的 Trivy Gate 红灯 | 锁文件 3 行升 `1.53.1`（满足 `^1.39.10`）；#402 已实测红→绿（head `ff3e2183e` Security Scan run `51263716907` 实读 Trivy Gate success） | 在途 **#402**，因 docs/audit 与 defect-backlog 段末同锚点冲突转 CONFLICTING；本轮避让 `r180` 认领的 backlog 与 `.changes/unreleased/`，未在途重复修复 |
| QA-0406 | P1 | `internal/services/ticket_workflow_service.go:831,840,963,971` | `ApproveTicket` 读校验带租户谓词、事务内写工单状态裸 `UpdateOneID`，TOCTOU 写路径越权同族第 8 例 | 四处写叠加 `ticket.TenantID(tenantID)` + `IsNotFound` 同口径；`baseent.Interceptor` 搬家复现 + 反向中和 | 未修；依赖 #401 合并后开工，避免同文件竞争 |
| QA-0407 / QA-0408 | P1 | `handlers/ticket/repository_impl.go`、`service/bpmn/ticket_handler.go` | BPMN 流程变量写入缺租户/词表收口（升级动作优先级梯子、分配节点处理人） | 在途 #397 / r177 / r178 | 待人工审批，本轮不重复 |
| QA-0409 / 老模板 taskPurpose | P2 | `internal/services/ticket_service.go:1963`、`internal/bpmntemplates/` | 活动日志操作者归因、老模板未显式声明 `taskPurpose`（桥接层有 `inferredTaskPurposeFromNode` 兜底） | 需产品拍板/模板批量治理 | 观察项，不阻断商业交付 |

**依赖关系（优先级从高到低）**：
1. **QA-0405（#401）** → 业务 P0，解除冲突后即可人工审批合并；是场景 A 全链路的前提。
2. **QA-0411（#402）** → 交付 P0，解除冲突后可使 main 与全部 PR 的 Trivy Gate 转绿；与 #401 不同锁文件/不同代码面，可并行审批。
3. **QA-0406** → 依赖 #401 合并（同 `ticket_workflow_service.go`），随后按「读校验→裸主键写」静态守卫一次覆盖。
4. 商业场景 A–L 真实 PG / Playwright E2E → 依赖部署授权与上述 P0 合并，当前 **BLOCKED**。

### 60.4 本轮选定切片与实现（Reproduce → Design → Implement）

- 选定 **QA-0405**：任务书明确要求「BPMN 首个待办不会错误地归属提交人」，且本轮在 `main@85f5c510e` 亲自复现 4/4 精确红，是对商业交付影响最大的真实业务 P0。
- #401 的代码修复完整且经 r176 三路反向中和验证，但因 #373/#372/#374/#391/#390 合入造成 `docs/audit/product-audit.md` 段末同锚点冲突（§54/§57 撞号），`mergeable=CONFLICTING` 使人工审批也无法合并。
- 本轮在隔离树用 `git merge --no-ff origin/fix/v8.16-r176-audit-20261223` 合入 main：唯一冲突为 `docs/audit/product-audit.md`；按「保留双方 + 顺延编号」解决——main 的 §54/§55/§56/§57 在前，#401 的 QA-0405 章节顺延为 §59（避开在途 #402 的 §58），并在末尾追加本 §60。随后将合并提交快进推送到 #401 分支（无 force、无历史改写），PR #401 恢复 `MERGEABLE`。
- **零变更面**：零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端 / 新增生产文件；本轮未新增 changie 分片（#401 已带 `cl-20261223-a176b0c1.yaml`，且 `r180` 正认领 `.changes/unreleased/`）。

### 60.5 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 命令 / 证据 | 结果 |
|:--|:--|:--|
| 红前置（main 复现） | `go test -count=1 ./internal/services -run TestResolveTaskAssignment`（main 源码 + #401 判别用例） | **FAIL 4/4**（精确红：`assignment_rule`→`requester_id`、`unassigned`→`assigned`） |
| 绿后置（#401 修复） | r176 实测记录：4 条新用例 + 6 条既有断言校准 + 3 路反向中和 + 6 包全量（`services 100.221s` 等） | **PASS**（本轮合并不改任何 Go 代码） |
| 冲突解除后编译/静态 | 合并树 `go vet` / `gofumpt -l` / `git diff --check` / `gate-at-head.sh` / `docs-gate` | 见 PR #401 与 §60.6 |
| 真实 PG / Playwright E2E / 部署 | — | **NOT_RUN**（无 DSN 与部署授权，不伪造通过） |

### 60.6 安全检查、数据库兼容性与交付

- 敏感信息扫描：本轮仅审计文档与合并既有已审查代码，无凭据/令牌/私钥；`git diff --check` 净。
- 数据库兼容性：**无影响**（零 schema / 迁移 / SQL / 初始化数据变更，无生产数据风险；回滚点 `85f5c510e`）。
- PR：**#401**（`fix/v8.16-r176-audit-20261223`，合并提交快进推送后 `MERGEABLE`）；未合并、未部署、未打 tag、未执行迁移。
- 未解决问题：#401/#402 及 #398/#397/#396/#395 人工审批仍是唯一交付瓶颈；QA-0406 与写路径静态守卫扩面留待下一轮；商业场景 A–L E2E BLOCKED（需部署授权）。
- 下一轮建议：①优先审批合并 #401（业务 P0）与 #402（供应链 P0）；②随后解除 #402 段末冲突使 main `Trivy Gate` 转绿；③以 QA-0406 为起点把「先租户读校验→裸主键写」纳入静态守卫；④获得授权后执行场景 A 全链路真实 PG + Playwright 验收。

### 60.7 PR #401 合并提交 CI 归因（`b84ff204a`）

- 推送后 `gh pr view 401` 实读：`MERGEABLE` / `base=main` / 与 main `merge-tree` 0 冲突；CI 逐项进行中（14 in_progress / 1 queued / 8 success / 1 skipped / 1 failure），不预判未结束项。
- 唯一 failure = `Trivy Gate (High and Critical)`（run `51284050007` / job `158418484031`），日志实读 `Total: 1 (HIGH: 1, CRITICAL: 0)`、`es-toolkit 1.45.1 → 1.53.1`、`CVE-2026-144776`，与 `main@85f5c510e` 的 job `158387976955` 完全同源（QA-0411 / 在途 #402），**非本 PR 引入**；本 PR 零依赖与锁文件变更。

## 61. 全量现状审计 + QA-0406 工单审批写路径 TOCTOU 跨租越权修复（V8.22 r182 · 自动化触发，基准 `origin/main@85f5c510e`，2026-12-23 18:0x）

### 61.1 开场真实状态（Inspect）

- 基准 `origin/main = 85f5c510e1566a592f7304bc13de0396a0887ff2`（与本日 16:0x r181 基准一致，期间无新合并）；主树 `1c23e2e56` 落后 93 提交且含他人 WIP，全程只读；隔离树 `.worktrees/r182-audit-20261223`（分支 `fix/v8.22-r182-audit-20261223`），账本 `r182-audit-20261223`。
- 开放 PR 16（10 dependabot + #402/#401/#398/#397/#396/#395），开放 Issue 0；活跃认领 `r180-sla-seed-priority-vocab`（`.changes/unreleased/`、`docs/quality/defect-backlog.md`、seeder 三文件）全程避让，本轮不写这些路径。
- `main@85f5c510e` check-runs 逐项实读：20 success / 1 skipped（`Go Security Scan` 正常）/ 1 failure = `Trivy Gate (High and Critical)`（`es-toolkit 1.45.1`，`CVE-2026-144776`），required 四项全绿。
- 在途 P0 状态复核：#402（QA-0411 CLI 锁文件升级）本轮开场时已由并行会话解除冲突并同步 main（`head=87d05b7fd`，`mergeable=MERGEABLE`，`Trivy Gate (High and Critical)`=**success**）；#401（QA-0405 BPMN 首个待办归属提交人）`head=dca662d9b`、`MERGEABLE/UNSTABLE`，唯一 failure 为基线 Trivy Gate 与 `GA Gate · Approved`（8:23 旧结论）。两者均无冲突，**不重复开 PR**。
- `go run ./cmd/tenant-write-audit` 实跑：112 findings / 131 基线 / 1 条基线外新增（`root_cause_analysis_service.go:379` 同事务刚建行回填编号，已由 r162/r173 判为误报）。
- **执行期间进展**：#402 于本轮测试阶段合入 main（`64b54ce38`），交付级 P0（Trivy Gate）已闭环；本分支随后 rebase 到 `64b54ce38`，审计文档段末同锚点冲突按「保留双方、main §58 在前、本轮 §61 在后」解决。

### 61.2 九方向回源码审计（`origin/main@85f5c510e`）

| 方向 | 真实证据（文件:位置） | 结论 |
|:--|:--|:--|
| 目录与模块边界 | `handlers/<domain>/`（71 域）+ `internal/services/` + `service/` 共享层；`handlers/ticket/handler.go` 无 `client.` 直连 | 符合分层不变量 |
| Ent / Migration / Seed | 142 schema；`Makefile` 增量隔离暂存生成 + `Ent generated code drift` success；迁移手写 SQL；`internal/bootstrap/app.go:1180` checksum 幂等 seed | 符合现状约束 |
| Next.js 路由 / 组件 / 权限 | 菜单与权限码由 `rbac_precheck_gen.go` + `cmd/authz-gen` 同步；前后端工单状态词表 `common/constants.go:49-58` ↔ `src/lib/constants/taxonomy.ts` 一致；`workflow-state-machine.ts` 对 `rejected` 目标迁移比后端窄（仅审批端点写 rejected，UI 逐项拦截属刻收窄，不立项） | 未见新增漂移 |
| 工单 / 工作流状态机 | `handlers/ticket/service.go:297-359 applyUpdate` 收敛到 `TxTicketLifecycleUpdater`（重开/解决/关闭同事务 CAS）；`internal/services/ticket_workflow_service.go:608-680 ApproveTicket` 读校验带 `TenantIDEQ`，但 `approveTicketLegacy:831,840` 与 `updateTicketStatusFromBPMN:963,971` 四条 `Ticket.UpdateOneID` 裸写 | **QA-0406 P1 命中** |
| 租户 / 组织 / 用户 / 角色 / 权限 | 写路径 TOCTOU 家族已修 7 例（#374/#389/#390/#391/#392/#393/#394）；读面富化泄漏家族 15 例收口；横切 37 处「同函数读带租户谓词→裸主键写」候选，逐条核对后除 QA-0406 外均为同源 ID 派生或系统级动作 | 无干净未认领高危越权 |
| CMDB 统一 CI 与关系 | `handlers/cmdb/` + `internal/services/configuration_item_service.go` 统一 CI 类型/属性模板/关系边 | 在位 |
| 系统初始化 / 升级 | 幂等 checksum + fencing；`Fresh install · empty volume` success | 在位 |
| 自动化测试 / CI / 部署 | required 全绿；唯一 red 为时间驱动供应链门禁（#402 已修且 Trivy Gate 转绿） | 见 P0-2 |
| AI Agent / LLM / 工具调用 | `handlers/ai/service.go:269 evaluateToolCall` / `399 ExecuteTool` / `234 RevalidateApprovedTool` 三道 Gate；`handlers/email_intake/extractor.go:79` prompt injection 防护 + 可信客户合同表 | 在位 |

### 61.3 真实 P0/P1 问题清单与修复依赖关系

| 编号 | 级别 | 位置与复现 | 根因 / 影响 | 修复方案与回归方法 | 依赖 / 状态 |
|:--|:--|:--|:--|:--|:--|
| **QA-0405** | **P0（业务职责分离）** | `internal/services/bpmn_process_executor.go:1337-1354` | `requester_id` 排在派单与规则之前，提交人成为自己工单首个待办 | #401 已重排优先级并同步 CAS 写 `assignee_id`；r176 4 条判别用例 + r181 main 红前置 4/4 实证 | 在途 **#401** MERGEABLE，待人工审批；本轮不重复 |
| **QA-0411** | **P0（供应链交付门禁）** | `itsm-cli/package-lock.json:310-313` `es-toolkit 1.45.1` | 高危代码注入使 main 与全部 PR `Trivy Gate` 红 | #402 锁文件升 `1.53.1`；本轮实读其 head `Trivy Gate`=success | 在途 **#402** MERGEABLE，待人工审批；本轮不重复 |
| **QA-0406** | **P1（跨租越权 / 审批写路径）** | `internal/services/ticket_workflow_service.go:831,840,963,971`。本轮红前置实证：4 条 TOCTOU 用例投入未修复源码，`TestTicketApprovalWritePaths_TenantTakeover` **FAIL 4/4**（`An error is expected but got nil`，拦截器 fired） | `ApproveTicket` 用 `getTicket(TenantIDEQ)` 读校验后，事务内四条 `Ticket.UpdateOneID(req.TicketID)` 无租户谓词；窗口内行归属漂移可让本租审批人改写他租工单 `approved/rejected` 状态且 API 200，污染他租 SLA、BPMN 与审计 | 抽 `updateTicketStatusTenantScoped` 统一写侧 `Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil())`，`ent.IsNotFound` 映射 `NotFoundCode`「工单不存在」；4 条 TOCTOU + 4 条同租正向回归 + 反向中和 | **本轮修复**，PR 待创建；不依赖 #401 的 hunk（#401 仅改同文件 2289-2310，可自动合流） |
| QA-0407/0408 | P1 | `handlers/ticket/repository_impl.go`、`service/bpmn/ticket_handler.go` | 升级动作优先级梯子、分配节点处理人 | 在途 #397 / r177 / r178 | 待审批，本轮不重复 |
| QA-0409 / 老模板 taskPurpose | P2 | `internal/services/ticket_service.go:1963`、`internal/bpmntemplates/` | 活动日志操作者归因、模板用途声明 | 需产品拍板 / 模板治理 | 观察项 |

**依赖关系（优先级从高到低）**：① #402 审批合并 → main Trivy Gate 转绿；② #401 审批合并 → 业务 P0 职责分离落地（场景 A 前提）；③ QA-0406 本轮 PR 与 #401 不同 hunk，合并时按段末同锚点保留双方 §59/§60/§61；④ 商业场景 A–L 真实 PG / Playwright E2E 依赖部署授权，当前 BLOCKED。

### 61.4 本轮选定切片（Reproduce → Design → Implement）

- 两个 main P0 均已有 MERGEABLE PR，按「不重复立项」原则选择依赖链下一环、危害最高的干净未认领 P1 **QA-0406**（审批写路径跨租越权，等同业务状态篡改）。
- **复现**：新增 `TestTicketApprovalWritePaths_TenantTakeover`（`baseent.Interceptor` 在 `TicketApproval` 读校验后把工单行搬到租户 B）与 `TestTicketApprovalWritePaths_SameTenantSuccess`，覆盖 `approveTicketLegacy(approve/reject)` 与 `updateTicketStatusFromBPMN(approve/reject)` 四条写路径。未修复源码 **FAIL 4/4**（精确红，同租对照 4/4 PASS）。
- **修复**：抽 `updateTicketStatusTenantScoped(ctx, client, ticketID, tenantID, status, statusLabel)`，四条写统一钉 `Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil())`，`ent.IsNotFound` 按 `NotFoundCode`「工单不存在」掩码。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增 `internal/services` 生产文件（C.6.4 棘轮 388/71/173 不变）；测试并入既有 `ticket_workflow_service_test.go`。
- **反向中和**：把写谓词替换为恒真 `ticket.IDGT(0)`（保持可编译）→ 4/4 TOCTOU 精确红、4/4 同租对照绿；`cp` + `cmp` 逐字恢复 `BYTE_IDENTICAL`。

### 61.5 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 命令 / 证据 | 结果 |
|:--|:--|:--|
| 红前置 | `go test -count=1 ./internal/services -run TestTicketApprovalWritePaths_`（未修复源码） | **FAIL 4/4**（精确红：`An error is expected but got nil`；对照 4/4 PASS） |
| 绿后置 | 同上（修复后） | **PASS 8/8** |
| 反向中和 | `Where(ticket.IDGT(0))` 恒真替换 | **FAIL 4/4**（精确红）+ 对照 4/4 PASS → `cp`+`cmp` BYTE_IDENTICAL |
| 全量服务包 / 分层 | `go test -count=1 ./internal/services ./internal/layering`（含 TSV 行号同步后复跑） | **PASS**（`services 100.001s` / `layering 0.634s`） |
| 静态与文档门禁 | `go vet` / `gofumpt -l` / `git diff --check` / `gate-at-head.sh` / `docs-gate`（9/9）/ C.9 `--base` | **PASS**（0 FAIL / 0 WARN；棘轮 388/71/173 不变；生成 sha256=b5845bd） |
| 真实 PG / Playwright E2E / 部署 | — | **NOT_RUN**（无 DSN 与部署授权，如实标注） |

### 61.6 安全检查、数据库兼容性与交付

- 安全检查：零密钥/口令/令牌写入；写路径租户谓词与读校验同口径，错误口径 not-found 不泄漏存在性；`git diff --check` 与敏感信息扫描见本轮交付摘要。
- 数据库兼容性：仅 Ent 查询谓词收窄，零 DDL、零迁移、零数据删除；无需回滚脚本，回退代码即恢复原行为（但会重新暴露 QA-0406）。
- 未闭合：#402/#401/#398/#397/#396/#395 人工审批（唯一瓶颈仍是审批非缺功能）；同族写路径「读校验→裸主键写」静态守卫扩面建议；场景 A–L E2E 需 prod 重建与授权。

## 62. 全量现状审计 + QA-0412 内置 BPMN 模板 service task 动作失配运行期死信修复（V8.5 r165 · 自动化触发，基准 `origin/main@9961890a6`，2026-12-23 22:0x）

### 62.1 开场真实状态（Inspect）

- 基准 `origin/main = 9961890a6`（Merge PR #403，含 r181/r182 审计与 #401 职责分离修复）；主树 `1c23e2e56` 落后且含他人 WIP，全程只读；隔离树 `/private/tmp/itsm-r165-commercial-audit`（分支 `fix/v8.5-r165-commercial-audit`），账本 `2026-12-22-r165-bpmn-action`。
- `go run ./cmd/tenant-write-audit`（扫描范围仅 `handlers` + `internal/services`）在基线实跑：findings=121 / baseline=131 / new=1（`root_cause_analysis_service.go:379` 同事务新建行回填编号，判定误报）；未覆盖 `itsm-backend/service/` 等目录，结论按真实扫描范围表述。
- 审计九方向（真实证据）：
  - 模块边界/目录：`handlers/<domain>/` 为唯一目标架构，`router/` 接线，本轮修改仅落在 `service/bpmn/`、`internal/services/`、`internal/bpmntemplates/bpmn/`、`internal/layering/`。
  - 工单/工作流状态机：状态词表 `TicketStatus` / `WorkflowInstanceStatus` / `WorkflowTaskStatus` / `ApprovalStatus` 与前端 `taxonomy.ts` 一致；BPMN 节点名不充作工单状态。BPMN service task 执行链路 `ProcessExecutor` 读 `variables["action"]` → handler `switch`。
  - CMDB / 租户 IAM / 初始化 / AI 审计 / CI：与 §61 审计一致，本轮未发现新的干净未认领 P0/P1 安全越权（最近安全修复 #394/#401/#403 均在位）。
- **本轮命中 P0（商业交付业务闭环）**：内置 BPMN 模板若干 service task 声明的 `action` 不在对应 handler 支持集中，而部署期 `BPMNLintService` 只校验「action 非空」不校验动作合法性；模板可成功部署，运行期每次执行都落入 handler `default` 分支报错，重试 8 次后进 `dead_letter`。受影响模板：`incident_emergency_flow_cn.bpmn`（`auto_assign` / `escalate_to_l2` / `escalate_to_l3` / `major_incident_escalate` 四个 `incident_task` 动作），`ticket_assignment_flow.bpmn`（`auto_assign`、`notify_assignee` / `sla_warning` 三个 `ticket_task` 动作）；且 `ticket_assignment_flow` 两个排他网关无 `default` 分支、成功分配未输出网关判据变量，通知节点缺省无文案。`notification_task` / `webhook_task` 的 `default` 分支原为静默降级（分别执行 in-app 通知 / 调 webhook），未知动作会伪装成功；`service_request_task` / `notification_task` / `webhook_task` 的 `Validate` 恒返回 nil。
- **独立保留的高危根因（未在本轮重写）**：`service/bpmn/generic_handler.go:37-53` 的 `GenericServiceTaskHandler.Execute` 忽略模板声明的 `action` 恒返回成功，29 个内置模板节点（`change_normal_flow_cn` 通知驳回、`release_approval_flow_cn` 的 `staging_deploy`/`canary_deploy`/`auto_rollback`/`hotfix_deploy`/`full_deploy`、`problem_management_flow_cn` 建变更/知识、`service_request_flow_cn` 开权限/装软件/采购等）当前**不产生任何业务副作用**。本轮将其在部署期 lint 暴露为 **warning**（不阻断既有 21 模板门禁），作为下一轮 P1 立项，不虚构为已实现。

### 62.2 本轮选定切片（Reproduce → Design → Implement）

- **唯一纵向切片**：QA-0412「内置 BPMN 模板 service task action 与 handler 动作集不一致 + lint 放行 → 运行期死信」。全部 21 个内置模板此前通过 `TestBuiltinTemplates_Gate`（0 error），证明 lint 无法拦截失配。
- **设计**：
  1. `service/bpmn/service_task_action.go` 导出唯一事实源 `serviceTaskActionCatalog` / `SupportedServiceTaskActions()` / `IsActionBasedServiceTaskType()`，覆盖六个 action-based handler（`incident_task` / `ticket_task` / `change_task` / `service_request_task` / `notification_task` / `webhook_task`），lint 与各 handler 的 `Validate`/`Execute` 错误信息共用，杜绝两份清单分叉。
  2. `BPMNLintService` 规则组 7 从白名单派生 `actionRequiringServiceTaskTypes`：action 为空报 error；action 不在白名单报 error（附可选值）；`generic_task` 声明非空 action 报 warning（空转可见）。保留对 `generic_task` 的既有门禁兼容性。
  3. 三个 handler 补齐 `Validate` 与 `default` 分支：`notification_task`（4 动作）与 `webhook_task`（2 动作）未知 action 不再静默降级；`service_request_task`（8 动作）补 `Validate`。
  4. 修正两个内置模板：`incident_emergency_flow_cn.bpmn` 动作映射为 `assign_incident` / `escalate_incident`，版本 `2.0.0`→`2.0.1`；`ticket_assignment_flow.bpmn` 动作映射为 `assign` / `notify_handler`，`Gateway_AssignResult` default=`Flow_ManualAssign`、`Gateway_SLA` default=`Flow_Complete` 并移除 default 流条件表达式，版本 `1.0.0`→`1.0.1`。
  5. `ticket_handler.assignTicket` 成功输出 `OutputVars{"assign_success": true}` 供 `Gateway_AssignResult` 路由；`notifyRequester` / `notifyHandler` 缺省 content 生成默认文案。
  6. 同步更新 `internal/layering/bpmn_template_embed_ownership_test.go` 内置模板摘要锚点为 `68f1d74fafaa668709ca9f59fb1e35de7d1579f19c021b5d5abf990ae105fa54`（模板内容按声明 patch 升级）。
- **零变更面**：零 Ent Schema / Migration / Seed、零路由 / 权限码 / API 契约 / 前端 / Swagger 变更；模板升级走声明 patch 版本，重新部署由 `resolveTemplateDeployVersion` 触发自动升级。

### 62.3 真实 P0/P1 问题清单与修复依赖关系（承接 §61，更新）

| 编号 | 级别 | 位置与复现 | 根因 / 影响 | 修复方案与回归方法 | 依赖 / 状态 |
|:--|:--|:--|:--|:--|:--|
| **QA-0412** | **P0（商业流程闭环 / 运行期死信）** | `internal/bpmntemplates/bpmn/incident_emergency_flow_cn.bpmn`、`ticket_assignment_flow.bpmn` + `internal/services/bpmn_lint_service.go:285` | 模板 action 不在 handler 支持集，lint 只检非空放行；部署成功但事件/派单流程服务节点执行必败，重试 8 次进 dead_letter；未知 action 在 notification/webhook 静默假成功 | 本轮修复（见 §62.2）；新增 lint 未知动作 error / generic_task warning / 内置模板动作支持集断言 / handler 未知动作与 `assign_success` 回归；反向中和 lint 判定与 `assign_success` 输出各精确红后逐字恢复 | **本轮 PR 待创建**（分支 `fix/v8.5-r165-commercial-audit`）；不依赖在途 PR，与 main 无冲突 |
| **QA-0413（新发现，下一轮）** | **P1（流程空转 / 业务副作用缺失）** | `service/bpmn/generic_handler.go:37-53`；29 个内置 `generic_task` 节点（见 §62.1） | `GenericServiceTaskHandler.Execute` 忽略 `action` 恒成功，模板看似执行实则无副作用（部署动作、建变更/知识、开权限、通知等全部空转） | 需按动作逐个实现真实 handler 或改绑已有 handler；本轮仅 lint warning 暴露，不重写 | 下一轮立项，依赖产品对 29 个动作的业务验收标准 |
| QA-0405 | P0 | 见 §61 | 职责分离 | #401 已合并 main（`9961890a6`） | **已合入**，场景验收待执行 |
| QA-0411 / QA-0404 | P0 | 见 §58/§54 | 供应链门禁 | #402/#400 已合并 | **已闭环** |
| QA-0406 | P1 | 见 §61 | 审批写路径跨租越权 | #403 已合并 main | **已合入** |
| QA-0407/0408 | P1 | `handlers/ticket/repository_impl.go`、`service/bpmn/ticket_handler.go` | 升级动作优先级梯子、分配节点处理人 | 在途 #397 / r177 / r178 | 待审批，本轮不重复 |

**依赖关系（优先级从高到低）**：① QA-0412 本轮 PR 人工审批合并 → 内置事件/派单模板可真实跑通；② QA-0413（generic_task 空转）需产品定义 29 个动作的业务契约后分切片实现，是「模板看起来能跑」与「商业场景真实闭环」之间的剩余鸿沟；③ 场景 A–L 真实 PG / Playwright E2E 依赖部署授权与真实 WMS/MES/PLC 适配器（当前无真实接口，仅可明确标注的模拟适配器），保持 BLOCKED。

### 62.4 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 命令 / 证据 | 结果 |
|:--|:--|:--|
| 红前置（lint 放行） | 修复前 21 个内置模板 `TestBuiltinTemplates_Gate` 0 error 通过；新增 `TestBPMNLint_ServiceTaskUnsupportedActionIsError` 与逐模板动作支持集断言 | **FAIL**（确认修复前未知 action 无 error） |
| 绿后置（lint + 模板） | `go test ./internal/services -run 'TestBuiltinTemplates_Gate\|TestBPMNLint_ValidTemplate\|TestServiceTaskAction\|TestBPMNLint_ServiceTaskUnsupportedActionIsError\|TestBPMNLint_GenericTaskWithActionWarns' -count=1` | **PASS** |
| 绿后置（handler） | `go test ./service/bpmn -run 'TestTicket\|TestIncident\|TestNotification\|TestWebhook\|TestServiceRequest\|TestChange\|TestServiceTaskActionCatalog' -count=1` | **PASS** |
| 反向中和 A（lint 动作校验） | 中和 `!containsString(allowed, action)` 条件（保持可编译） | **FAIL** 精确三例（`wantError=true`，实际 issues `[]`）；`cp`+`cmp` BYTE_IDENTICAL，复跑 PASS |
| 反向中和 B（`assign_success` 输出） | 移除 `assignTicket` 的 `OutputVars`（保持可编译） | **FAIL** 精确两子例（期望 `true` 实际 `<nil>`）；`cp`+`cmp` BYTE_IDENTICAL，复跑 PASS |
| 包级回归 | `go test ./service/bpmn/ ./internal/services/ ./internal/layering/ -count=1` | **PASS**（5.525s / 95.870s / 3.656s） |
| 嵌入式模板单源 | `go test ./internal/layering -run TestBTEEmbeddedTemplatesAreSingleSource -count=1` | **PASS**（摘要锚点已更新） |
| 静态 | `go vet ./service/bpmn/ ./internal/services/ ./internal/layering/`、`GOFLAGS=-p=1 GOMAXPROCS=2 go build ./...`、`git diff --check` | **PASS**（无输出 / BUILD_OK） |
| 文档与 Changelog 门禁 | `bash scripts/docs-gate/run-all.sh`、`bash scripts/static-gates/run-all.sh`、`node scripts/changelog/validate.js --base origin/main` | 见交付摘要补记 |
| 真实 PG / Playwright E2E / 部署 | — | **NOT_RUN**（无 DSN 与部署授权，如实标注） |

### 62.5 安全检查、数据库兼容性与交付

- 安全检查：零密钥/口令/令牌写入；`notification_task`/`webhook_task`/`service_request_task` 未知 action 由静默降级改为显式报错（不再把错误动作伪装成功）；模板路由不引入越权路径；`git diff --check` 与敏感信息扫描见交付摘要。
- 数据库兼容性：零 Schema / Migration / Seed 变更，零数据删除；模板版本为声明 patch（`2.0.1` / `1.0.1`），重新部署触发自动升级，无需手工 SQL；回退代码即恢复旧模板版本（但会重新暴露 QA-0412）。
- 未闭合：QA-0413 `generic_task` 29 节点空转（下一轮）；在途 PR 人工审批（唯一瓶颈仍是审批）；场景 A–L 真实 PG / Playwright E2E 与 WMS/MES/PLC 真实适配器需部署授权与外部系统对接，明确 NOT_RUN/BLOCKED。
## 62. BPMN generic_task 忽略 action 且恒返回成功修复（QA-0413，V8.6 r166 · 专项 · 基准 `origin/main@9961890a6`，2026-12-23）

### 62.1 Inspect：内置模板 `generic_task` 逐节点盘点（21 个模板，共 30 个节点）

分类口径：A=已有完整真实实现可复用/本轮落地；B=已有域 Service/工具/队列但尚未绑定到 `generic_task` action（部分实现）；C=无真实实现，必须显式拒绝；D=外部系统动作，必须先有适配器（幂等+审计+HITL）；E=纯流程控制，不应伪装业务副作用。所有 action 均回源码核对 handler/Service/工具注册表，不凭名称推断。

| # | 模板 | 流程 (version) | element id | name | action | 其他元数据 / 真实实现证据 | 分类 |
|:--|:--|:--|:--|:--|:--|:--|:--|
| 1 | change_normal_flow_cn.bpmn | change_normal_flow_cn (2.0.0) | Activity_NotifyRejection | 通知申请被拒绝 | `notify_rejection` | notify_roles=requester; reason_required=true；通知能力见 B | B |
| 2 | cloud_security_scan_flow.bpmn | cloud_security_scan (1.1) | Task_AutoScan | 自动安全扫描 | `cloud_security_scan` | 本轮补显式 action（原缺 action）；未发现对应扫描 worker/tool | C |
| 3 | ddl_ai_approval_flow.bpmn | ddl_ai_approval_flow (0.1.0-skeleton) | Activity_AIAnalyze | 变更分析 | `analyze_ddl` | principal=agent; tool_code=analyze_ddl; permission_code=ai:triage；`internal/services/tool_registry.go:1028` 有工具实现，未绑定 generic_task | B |
| 4 | ddl_ai_approval_flow.bpmn | ddl_ai_approval_flow (0.1.0-skeleton) | Activity_AIClassify | 变更分类 | `classify_ddl` | tool_code=classify_ddl；`tool_registry.go:1035` 有工具实现 | B |
| 5 | ddl_ai_approval_flow.bpmn | ddl_ai_approval_flow (0.1.0-skeleton) | Activity_AIGenerateSOP | 起草SOP | `generate_sop` | tool_code=generate_sop；`tool_registry.go:1042` 有工具入口但依赖 RAG/外部模型，需权限与审计接线 | B |
| 6 | ddl_ai_approval_flow.bpmn | ddl_ai_approval_flow (0.1.0-skeleton) | Activity_AIRefineSOP | 修订SOP | `refine_sop` | tool_code=refine_sop；`tool_registry.go:1061` 有工具实现 | B |
| 7 | incident_emergency_flow.bpmn | incident_emergency_flow (1.1.0) | Activity_Notify | 通知相关方 | `notify` | NotificationHandler 支持 notification_task 的 send_email/send_sms/send_in_app/send_webhook + `notification.deliver` outbox，未绑定 generic_task | B |
| 8 | incident_emergency_flow_cn.bpmn | incident_emergency_flow_cn (2.0.0) | Activity_InstantNotify | 即时通知 | `instant_notify` | notification_channel=sms,wechat,email; notify_roles=manager,agent; timeout_seconds=30；通知能力见 B | B |
| 9 | incident_emergency_flow_cn.bpmn | incident_emergency_flow_cn (2.0.0) | Activity_NotifyStakeholders | 通知相关方 | `notify_stakeholders` | notify_roles=reporter,manager,audit; report_required=true；通知能力见 B | B |
| 10 | incident_emergency_flow_v1.1.bpmn | incident_emergency_flow (1.1.0) | Activity_Notify | 通知相关方 | `notify` | Camunda inputParameter action；通知能力见 B | B |
| 11 | problem_management_flow.bpmn | problem_management_flow (1.0.0) | Activity_KnowledgeBase | 更新知识库 | `update_kb` | knowledge 域存在；未绑定 generic_task | B |
| 12 | problem_management_flow_cn.bpmn | problem_management_flow_cn (2.0.0) | Activity_AutoClassify | 自动分类 | `classify_problem` | ai_enabled=true; category=hardware,software,network,process,other；无真实分类执行器 | C |
| 13 | problem_management_flow_cn.bpmn | problem_management_flow_cn (2.0.0) | Activity_RootCausePendingNotify | 通知相关人 | `notify_root_cause_pending` | notify_roles=it_admin,manager；通知能力见 B | B |
| 14 | problem_management_flow_cn.bpmn | problem_management_flow_cn (2.0.0) | Activity_CreateRFC | 创建变更请求 | `create_change_request` | link_problem=true；change 域存在但问题→变更桥接未实现 | B |
| 15 | problem_management_flow_cn.bpmn | problem_management_flow_cn (2.0.0) | Activity_CreateKBArticle | 创建知识库 | `create_knowledge_article` | article_type=problem_solution; auto_publish=true；`handlers/problem/service.go:296 PromoteToKnowledge` + knowledge 域可复用，未绑定 generic_task | B |
| 16 | problem_management_flow_cn.bpmn | problem_management_flow_cn (2.0.0) | Activity_TriggerPrevention | 启动预防措施 | `trigger_prevention_measures` | actions=monitoring_update,process_improvement,training；无真实执行器 | C |
| 17 | release_approval_flow_cn.bpmn | release_approval_flow_cn (2.0.0) | Activity_HotfixDeploy | 热修复部署 | `hotfix_deploy` | auto_rollback=true; timeout_minutes=30; monitoring_enabled=true；ReleaseService 仅元数据/状态机，无部署适配器 | D |
| 18 | release_approval_flow_cn.bpmn | release_approval_flow_cn (2.0.0) | Activity_StagingDeploy | 预发布部署 | `staging_deploy` | timeout_hours=2；无部署适配器 | D |
| 19 | release_approval_flow_cn.bpmn | release_approval_flow_cn (2.0.0) | Activity_StagingDeploy_Major | 预发布部署 | `staging_deploy` | timeout_hours=4；无部署适配器 | D |
| 20 | release_approval_flow_cn.bpmn | release_approval_flow_cn (2.0.0) | Activity_CanaryDeploy | 灰度发布(10%) | `canary_deploy` | initial_percentage=10; monitoring_enabled=true; auto_rollback=true；无灰度适配器 | D |
| 21 | release_approval_flow_cn.bpmn | release_approval_flow_cn (2.0.0) | Activity_AutoRollback | 自动回滚 | `auto_rollback` | notify_roles=manager,technician；`release_service.go:566 RollbackRelease` 仅改发布单状态，无真实部署回滚适配器 | D |
| 22 | release_approval_flow_cn.bpmn | release_approval_flow_cn (2.0.0) | Activity_FullDeploy | 全量发布 | `full_deploy` | maintenance_window_check=true; timeout_hours=4；无部署适配器 | D |
| 23 | service_request_flow.bpmn | service_request_flow (2.1.0) | Activity_RejectNotify | 驳回通知 | `notify_rejection` | 通知能力见 B | B |
| 24 | service_request_flow.bpmn | service_request_flow (2.1.0) | Activity_Complete | 服务完成 | `complete_service` | **本轮纵向切片实现（A）**：租户隔离查询 + 终态守卫 + 乐观锁 CAS + 幂等重放 + 结构化输出 | A |
| 25 | service_request_flow_cn.bpmn | service_request_flow_cn (2.0.0) | Activity_AutoCategorize | 请求分类 | `auto_categorize_request` | ai_enabled=true; confidence_threshold=0.8；无真实分类执行器 | C |
| 26 | service_request_flow_cn.bpmn | service_request_flow_cn (2.0.0) | Activity_GrantAccess | 授权执行 | `grant_system_access` | auto_provision=true; timeout_hours=1; notification_required=true；需外部 IAM 适配器；ProvisioningService 仅支持 ECS 云资源且未绑定该 action | D |
| 27 | service_request_flow_cn.bpmn | service_request_flow_cn (2.0.0) | Activity_SoftwareProvision | 软件部署 | `provision_software` | auto_install=true; timeout_hours=8；需软件分发/外部系统适配器 | D |
| 28 | service_request_flow_cn.bpmn | service_request_flow_cn (2.0.0) | Activity_SoftwarePurchase | 采购申请 | `initiate_purchase_request` | notify_roles=manager,finance; timeout_hours=24；需采购外部系统适配器 | D |
| 29 | service_request_flow_cn.bpmn | service_request_flow_cn (2.0.0) | Activity_HardwareProvision | 硬件准备 | `prepare_hardware` | timeout_days=5; delivery_tracking=true；需硬件/资产外部系统适配器 | D |
| 30 | service_request_flow_cn.bpmn | service_request_flow_cn (2.0.0) | Activity_NotifyRequester | 通知申请人 | `notify_requester` | notify_channel=email,wechat；ticket_handler 有工单域 notify_requester，但未按服务请求目标解析 | B |

E=无（纯流程控制应由 userTask/approval_task/gateway 承担，不应在 generic_task 中伪装业务副作用）。

### 62.2 真实缺陷（QA-0413）

- **根因**：`service/bpmn/generic_handler.go` 原 `Execute` 只读取 `variables["operation"]`，不读 `action`，还始终返回 `Success:true` 并把全部输入原样透传为 `OutputVars`；`Validate` 恒返回 nil。结果所有内置模板的 30 个 `generic_task` 节点（部署 `staging_deploy`、通知、知识沉淀、服务完成等）都会「流程推进成功、业务实际未发生」，且失败/未实现动作无法暴露。
- **影响**：流程状态与业务状态系统性不一致（流程成功但业务未成功）；无租户校验、无幂等、无审计、无真实副作用验证；部署期 lint 还把 `generic_task` 排除在 action 必填集合外，缺 action 的模板（`cloud_security_scan_flow.bpmn:Task_AutoScan`）直接漏过门禁。
- **修复范围**：只落一个纵向切片 `complete_service` 并建立统一执行契约；其余 action 一律显式拒绝，不再静默成功。

### 62.3 Reproduce（修复前精确红）与反向验证

- 判别测试 9 个顶层用例（`service/bpmn/generic_handler_test.go` 7 个 + 并入既有 `internal/services/bpmn_service_task_action_test.go` 的 2 个端到端），覆盖：缺 action、5 类未知/未实现 action、Validate、成功写库、缺租户/缺 request_id/非法类型/租户变量冲突、跨租拒绝、cancelled/rejected 终态拒绝、delivered 缺 completed_at 失败关闭、delivered 幂等重放、BPMN 端到端成功推进、未实现动作失败不推进。
- **反向中和**：将 `generic_handler.go` 临时替换为 `HEAD` 版本运行 `go test ./service/bpmn -run TestGenericHandler_ -count=1`：**7/7 顶层用例 FAIL**（精确红：缺 action/未实现 action/Validate 均返回 `An error is expected but got nil`；`complete_service` 返回「通用任务  执行完成」、不写库 `expected delivered actual submitted`、`completed_at` 为空、version 1 未递增、输入原样透传含 `secret_input`/`completion_note`、无结构化输出）；恢复后 `cmp` 校验 **BYTE_IDENTICAL**。
- 端到端修复前在旧 handler 下同样因 `notify_rejection` 静默成功而推进流程；修复后 `TestBPMNGenericTask_UnimplementedActionFailsWithoutAdvancingFlow` 精确断言实例不 completed、变量不写伪造结果、SR 保持 submitted/version 1。

### 62.4 Design / Implement（统一执行契约 + 纵向切片）

- **契约**：`genericTaskActions` 注册表作为 action 白名单与唯一事实源；`SupportedGenericTaskActions()` / `IsGenericTaskActionImplemented()` 供运行期与部署期 lint 共用；`Execute` 依次做非空 action → 注册表查找 → 参数 Validate → 真实执行器 → 结果必须 `Success=true` 才允许推进；`Validate` 对缺 action/未知/未实现与参数类型返回明确错误。`complete_service` 的 `Validate` 校验 `completion_note` 必须为字符串、`request_id` 若存在必须正整数；执行器强制 `ResolveTenantID`（缺上下文/变量冲突拒绝）、严格解析正整数 `request_id`、租户隔离查询 SR。
- **业务副作用**：复用服务请求域既有终态词表与 CAS，抽 `writableSRUpdateFor(client, id, tenantID)`（`writableSRUpdate` 委派同一实现，不造第二套语义）以租户谓词 + `StatusNotIn(rejected/delivered/cancelled)` + `AddVersion(1)` 更新 `status=delivered`、`completed_at=now`、`completion_note=note`。
- **幂等/失败**：`delivered` 且 `completed_at` 非空 → 幂等成功 `service_request_idempotent=true`，不改 version/时间/备注；`delivered` 缺 `completed_at` → 数据不一致失败关闭；`cancelled/rejected` → 拒绝复活；不存在/跨租 → 明确错误且零副作用。
- **结构化输出**：仅返回 `service_request_id`、`service_request_status`、`service_request_completed`、`service_request_idempotent`，不再回灌输入变量；流程引擎既有命令层继续负责流程变量回写与失败不推进，不新建第二套引擎。
- **部署期 lint**：`internal/services/bpmn_lint_service.go` 将 `generic_task` 纳入 action 必填 error 集合；对已声明但未实现 action 报 warning 并列出当前已实现动作，避免阻断 21 个既有内置模板但明确暴露未实现风险；内置模板 `cloud_security_scan_flow.bpmn` 的 `Task_AutoScan` 补 `<metaData name="action">cloud_security_scan</metaData>`，版本 `versionTag 1.0→1.1` 并按锚点纪律同步 `bteMigratedDigest`（模板集合仍 21 个）。
- **变更文件**：`itsm-backend/service/bpmn/generic_handler.go`、`service/bpmn/service_request_handler.go`（共享 `writableSRUpdateFor`）、`service/bpmn/generic_handler_test.go`、`internal/services/bpmn_lint_service.go`、`internal/services/bpmn_service_task_action_test.go`（并入 2 个端到端回归，不新增 `internal/services` 文件以保持 C.6.4 棘轮 388）、`internal/bpmntemplates/bpmn/cloud_security_scan_flow.bpmn`、`internal/layering/bpmn_template_embed_ownership_test.go`、`.changes/unreleased/cl-20261223-c949581c.yaml`。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。

### 62.5 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 项 | 命令 / 证据 | 结果 |
|:--|:--|:--|
| 反向中和（修复前） | `cp` 备份 → `git show HEAD:itsm-backend/service/bpmn/generic_handler.go > service/bpmn/generic_handler.go` → `go test ./service/bpmn -run TestGenericHandler_ -count=1` | **FAIL 7/7** 顶层用例（精确红，见 62.3） |
| 逐字恢复 | `cp` 回新文件 + `cmp` | **BYTE_IDENTICAL** |
| 窄回归（修复后） | `go test ./service/bpmn -run 'TestGenericHandler_' -count=1 -v` | **PASS 7/7** 顶层（含 13 子用例） |
| BPMN 端到端 + lint/gate | `go test ./internal/services -run 'TestBPMNGenericTask_\|TestBPMNLint_ServiceTaskMissingActionIsError\|TestBuiltinTemplates_Gate\|TestServiceTaskAction_' -count=1 -v` | **PASS**（2 端到端 + 既有 action/lint/内置模板门禁全绿） |
| 受影响包全量 | `go test ./service/bpmn ./internal/services ./internal/layering -count=1` | **PASS**（7.781s / 115.764s / 4.072s） |
| 编译 / Vet | `GOFLAGS=-p=1 GOMAXPROCS=2 go build ./...` + `go vet ./service/bpmn ./internal/services ./internal/layering` | **PASS**（`BUILD_VET_OK`） |
| 格式 / 空白 | `gofmt -l <改动 Go 文件>`、`git diff --check` | **PASS**（净） |
| 产品门禁 / docs-gate / static-gates / C.9 | `gate-at-head.sh`；`CHANGELOG_BASE_REF=origin/main bash scripts/docs-gate/run-all.sh --strict`；`bash scripts/static-gates/run-all.sh`；`CHANGIE_BIN=... node scripts/changelog/validate.js --base origin/main` | **PASS**（gate-at-head 判定行一致；docs-gate 9/9、0 FAIL；static-gates 8/8、0 failed；C.9 PASS；C.6.4 棘轮 71/0/388/173 不变） |
| 真实 PostgreSQL / 浏览器 E2E / WMS-MES-PLC 外部系统 | — | **BLOCKED / NOT_RUN**（无 DSN / 部署授权 / 外部环境；不伪造通过） |

### 62.6 安全检查、数据库兼容性与交付

- **安全检查**：租户上下文缺失与变量冲突 fail-closed；先租户隔离查询再带租户谓词的 CAS 更新，跨租 SR 拒绝；结构化输出不回灌输入，避免敏感输入泄漏到流程变量；终态不可复活；无密钥/令牌/口令写入；无新权限通道，未放宽任何 RBAC/CI/PR 门禁。语义说明：`complete_service` 复用既有服务任务命令层的租户认证与审计链路，不新增审计表，但避免把未实现动作记为成功。
- **数据库兼容性**：**无 schema / 迁移 / SQL DDL / 初始化数据变更**；复用既有 `service_request` 字段与乐观锁 `version`；回滚点 `9961890a6`，回退代码即恢复旧行为（会重新暴露 QA-0413）。
- **模板兼容性**：内置模板节点 ID 不变；`cloud_security_scan_flow.bpmn` 仅补 action 元数据并升级 `versionTag`，`TestBuiltinTemplates_Gate` 保持通过；其余未实现 action 运行期显式失败而非假成功，是预期安全行为，需在后续切片补齐真实实现/适配器。
- **交付**：分支 `fix/v8.6-r166-generic-task`，独立 PR 待人工审批；不合并、不部署、不打 tag、不执行迁移。
- **未解决 / 下一轮建议**：①29 个未实现 `generic_task` action 仍会在运行期显式失败（这是本轮安全收敛结果，不是回归），建议按 B→D 顺序分片：通知族复用 `notification.deliver` outbox；知识沉淀复用 `PromoteToKnowledge`；DDL 工具桥接需补 `ai:triage` 权限、审计与幂等；发布/交付外部动作（部署、IAM、采购、硬件）先建适配器 + HITL + 幂等审计再绑定；②`cloud_security_scan` 需落实真实扫描 worker 或改为人工任务；③补真实 PostgreSQL 并发/回放与浏览器端 BPMN 触发的 E2E 验收（当前 BLOCKED/NOT_RUN）。
