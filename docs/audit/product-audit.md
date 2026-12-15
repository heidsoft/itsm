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
