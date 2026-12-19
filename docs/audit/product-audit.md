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

## 24. 全量审计复核 + 最高优先级 P0 合流态验证（V4.0 r109，基准 `origin/main = 8f6f90c11`，2026-12-18）

> 章节号说明：#324 在途分支已占用 §23（尚未合入 main）。本节基于不含 §23 的 `origin/main@8f6f90c11`，编号 §24 避让在途章节；两 PR 合并时采用段末追加、人工保留双方（见 §24.6）。

### 24.1 审计方法与范围

按任务书第一阶段要求，读取 main 分支真实代码、最近提交、开放 PR、CI 结论与项目文档，**不凭命名推断功能**。证据来源三类，全部回 `origin/main`（非可能停在旧分支的工作树）核验：

1. **CI 实证**：`gh api repos/heidsoft/itsm/actions/runs` 取 main 分支 workflow run 的 `status`/`conclusion`；`gh pr checks 324` 取 PR 头检查终态。
2. **代码核验**：对候选缺口用 `git show origin/main:<path>` / `grep` 逐项确认「代码是否真的缺失」，而非看文档声称。
3. **合流态验证**：在隔离工作树 `.worktrees/r109-audit`（detached `origin/main@8f6f90c11`）用 CI 同源命令复现红、再套用修复验证绿。

审计覆盖任务书九大方向（前后端边界、Ent 分层、Next.js 路由与权限、工单/工作流状态机、租户-组织-用户-角色链、CMDB 模型、初始化基线、测试/CI/部署、AI 治理）与 12 项架构问题清单；主树 9 项他人 WIP 全程只读未碰。

### 24.2 当前真实状态（P0 / P1 清单）

| 项 | 状态 | 证据 |
|:---|:---|:---|
| **开放 P0（业务功能）** | **0** | 历史 QA-0303/0326/0342-entgen 全部核实已合 main（重复历史 r95/r101/r105 结论，未反复重做） |
| **QA-0349 main 两处 required check 红** | **已修复，PR #324 待人工审批** | main run `50040502419`（api-contract-check）、`50040502265`（backend-ci）conclusion=failure；PR #324 head `5b23abb74` MERGEABLE/base=main，CI **28 pass / 2 skip**（`Lint`/`Swagger Docs Freshness`/`Test`/`Build`/`Frontend`/`GA Gate` 全 success），BLOCKED 仅因 required review=1（仓库禁自批） |
| 开放 Issue | 0 | `gh issue list --state open` 返回空 |
| 开放 PR | 4 | #324（P0 修复，待批）、#325（预览租户隔离加固，MERGEABLE）、#320/#322（CONFLICTING，需作者 rebase） |

**依赖关系（本轮复核更新）**：

```
QA-0349 main 双红修复（PR #324，HEAD 绿）
  └─ 人工审批合并 → main 转绿            ← 本轮验证：合流态双红均可消除（§24.3）
      └─ 在途 PR #320/#322 解除 CONFLICTING → 可进入审查
          └─ QA-0305 场景 A–G E2E（前置：prod 重建 + 部署授权）
QA-0341 优先级矩阵（待产品拍板，独立，不阻塞上述链路）
```

### 24.3 本轮核心增量：PR #324 合流态转绿验证

历史 r100 教训指出「PR head 绿 ≠ main 绿」，此前只能在合并后复核。本轮用隔离树**在合并前**模拟合流态，给出前瞻证据。

**方法**：隔离树基于 `origin/main@8f6f90c11`，先复现红前置，再仅检出 #324 的 5 个修复文件（`docs/{docs.go,swagger.json,swagger.yaml}` + 两个 gofumpt 文件），用 CI 同源命令验证转绿。不 cherry-pick #324 的文档 commit（避免把 §23 夹带进本审计 PR）。

| 验证项 | CI 同源命令 | 红前置（main 态） | 绿后置（套用 #324 修复） |
|:---|:---|:---|:---|
| Swagger Docs Freshness | `swag init` 后 `git diff --exit-code -- docs/{swagger.json,swagger.yaml,docs.go}` | **FAIL**：重生成后 3 文件漂移，逐字命中 `-"/api/v1/analytics/export"` → `+"/api/v1/tickets/analytics/export"`（90+/90−） | **PASS**：drift check exit=0，无漂移 |
| gofumpt 格式 | `gofumpt v0.7.0 -l <两文件>` | **FAIL**：`conversation_tenant_guard_test.go`、`report_export_service.go` 两文件均被列出 | **PASS**：无文件名输出 |

**结论**：#324 的两处修复在合流态下均能让对应 required check 转绿，证据支持人工审批合并。此为本轮真实增量——合并前即给出「main 转绿」的可复现证据，而非仅依赖 PR head 的远端 CI。

### 24.4 候选缺口排查（诚实记录为何不构成新 P0）

本轮按任务书关注点对多个候选逐项回代码核验，**未发现可独立验收、未认领的新 P0/P1**，逐条说明如下（避免为凑数虚构问题）：

| 候选 | 核验结论 | 处置理由 |
|:---|:---|:---|
| 运维命令取消入口断链（后端有 `/commands/:id/cancel` + `/bulk-cancel`，前端 service/页面无入口） | 真实断链 | 已被并行 worktree `fix/audit-ui-actions-1216` 认领，按协议避开，不重复 |
| 响应 DTO 无 json tag（扫描出 `cloudsignal`/`service_catalog`/`change`/`problem` 等大量结构体） | **非真实断裂** | `service_catalog` 等经 `toDTO()` 转换为带 tag 的 Response 再序列化；`cloudsignal` 由多个 worktree 认领；r102 已修 on_call 同族。不凭「无 tag」虚构 |
| change 域事务内裸 SQL 连接池自锁（历史登记遗留） | 已修 | `git show origin/main` 确认 `service.go` 事务内全走 `tx.Client()`（1228–1533 行），无根 client 自锁 |
| AUDIT-003 `check-release-claims.sh` 未接 workflow | 已过时 | 脚本已接入 `scripts/docs-gate/run-all.sh:69`（C.4 release claims）；`release.yml:180` 有 `Verify release notes quality`，分工已在脚本注释写明 |
| QA-0341 优先级矩阵未装配 | 真实但需产品拍板 | 前端 create 页 impact/urgency/priority 均 required，是否启用属产品决策，按任务书「不虚构需决策模块」不擅自做 |
| 工单/事件提交幂等（仅 SR 历史修过） | 真实但非本轮最小切片 | 需 schema + 前端联动，影响面大；且未被任何审计登记为 P0，单独立项更稳妥 |

**任务书点名的三个历史 P0 关注点**（首任务归属 / SLA 暂停恢复 / 停用用户分派）：历史 r90/r95 已逐项回代码排除为「不成立」；本轮抽查分派 active 谓词仍在设计（`assignee_tenant_test.go` 等夹具均 `SetActive(true)`），未发现回归。不重复全量审计。

### 24.5 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 检查 | 执行方式 | 结论 | 说明 |
|:---|:---|:---:|:---|
| Swagger drift 红前置复现 | 本地隔离树 CI 同源 | **PASS** | 精确复现 `/analytics/export` → `/tickets/analytics/export` 漂移 |
| Swagger freshness 绿后置 | 本地隔离树 CI 同源 | **PASS** | 套用 #324 修复后 drift=0 |
| gofumpt 红前置/绿后置 | gofumpt v0.7.0（CI 同版） | **PASS** | main 两文件被列出 → 修复后无输出 |
| 全量 `go test ./...` | 未执行 | **NOT_RUN** | 本轮零业务代码变更；本机多会话并发编译内存紧张，避免无谓 OOM |
| 真实 PostgreSQL 集成 / Playwright E2E | 未执行 | **NOT_RUN** | 纯审计 + 合流态验证，零行为变化、分支未部署 |
| main 上两处 required check 最终转绿 | 待人工合并后复核 | **BLOCKED** | 仓库禁自批，#324 需人工审批；本轮已给出合流态前瞻证据（§24.3） |

本轮未发现 FAIL 项。

### 24.6 未解决与下一轮建议

1. **首要**：#324 需人工审批合并（唯一交付瓶颈，仓库禁自批）。合并后在**最新 main** 上复核 `Lint` 与 `Swagger Docs Freshness` 转绿（合流态前瞻证据见 §24.3，但 PR head 绿 ≠ main 绿的纪律仍需最终确认）。
2. **文档冲突预案**：本 PR 追加 §24 到 `product-audit.md` 段末；#324 追加 §23 到同文件段末。两者合并时按历史 r27/r101 先例保留双方（§23 在前、`---` + §24 在后），不丢条目、不改措辞。CHANGELOG / 台账均段末追加。
3. #320/#322 长期 CONFLICTING（CHANGELOG 同锚点 + 基线过旧），需作者 rebase；#324 合并不改变其状态。
4. 下一轮可选真实切片：工单/事件提交幂等（需单独评估 schema 影响面）→ QA-0305 场景 A–G E2E（前置 prod 重建 + 部署授权）→ QA-0341 待产品拍板。
5. **方法论沉淀**：「PR head 绿 ≠ main 绿」此前只能在合并后验证，本轮证明可用隔离树在合并前套用修复文件给出前瞻证据——建议纳入审计轮标准动作（尤其 required check 红的 P0）。

---

## 26. 在途 PR 收敛 + 不可合并 P0 安全修复合流态恢复（V5.0 第 1 轮，基准 `origin/main = 8f6f90c11`，2026-12-18）

### 26.1 现状核验（动手前事实，非推断）

| 项目 | 实测 | 说明 |
|:---|:---|:---|
| `origin/main` | `8f6f90c11`（本地 main 同步，`HEAD..origin/main` 与反向均为 0） | 两次 fetch 未推进 |
| 分支保护 | required checks = `Lint / Build / Test / Frontend`；`required_approving_review_count = 1`；`enforce_admins = false` | 「检查全绿仍 BLOCKED」真因是 review，不是检查 |
| main CI | `backend-ci`(50040502265) 与 `api-contract-check`(50040502419) 仍 `completed/failure`；其余 10 条 run success | 两处 required/契约红未消除，PR#324 修复未合并 |
| 开放 PR / Issue | 8 个开放 PR，0 个开放 Issue | 超「在途 ≤ 3」红线，瓶颈是人工审批不是缺功能 |
| 本地 worktree / WIP | 60+ worktree；主树 9 项他人 WIP（`handlers/bpmn/ai_generator.go` + 3 新测试 + 2 验收脚本等）全程只读未碰 | 并行会话正在做 AI generator 加固，本轮避开该域 |
| 实际运行版本 | **NOT_RUN**（本轮未部署、未核验运行栈） | 不虚构 prod 版本；旧镜像信息仅作历史线索 |

### 26.2 八个历史在途 PR 重新核验（head 级，非记忆）

| PR | head | mergeable | head CI 结论 | 合流态 merge-tree（合入 main） |
|:---|:---|:---|:---|:---|
| #324 | `5b23abb74` | MERGEABLE | **28 pass / 2 skip**，含 Lint / Swagger Freshness / Test / Build / Frontend 全 success | 0 冲突 |
| #325 | `eca52b07e` | MERGEABLE | Lint / Swagger Freshness = failure（基线既有红） | 0 冲突 |
| #326 | `f25594676` | MERGEABLE | Lint = failure（基线既有红） | 0 冲突 |
| #327 | `755b0a56c` | MERGEABLE | Lint / Swagger Freshness = failure（基线既有红） | 0 冲突 |
| #328 | `efeaf894c` | MERGEABLE | Lint / Swagger Freshness = failure（基线既有红） | 0 冲突 |
| #329 | `91b7d21da` | MERGEABLE | Lint / Swagger Freshness = failure（基线既有红） | 0 冲突 |
| #320 | `ad132a17c` → **本轮 `0b458ea7e`** | CONFLICTING/DIRTY → **true** | 旧 head 全绿（但 CONFLICTING 时 CI 绿不算数） | 冲突 `CHANGELOG.md` → **0 冲突** |
| #322 | `34656e80c` → **本轮 `e53ace431`** | CONFLICTING/DIRTY → **true** | 旧 head 多项 failure（过期基线，见 26.5 归因） | 冲突 `CHANGELOG.md` → **0 冲突** |

重复修复排查：`#320` 的 `validateDepartment` 与 `#322` 的 `GetRatingStats` 两处租户内富化，在 `origin/main` 上 grep 均**零命中**（`ticket_rating/service.go:183` 仍是裸 `User.Get`、`:291` 仍是裸 `User.Get`），修复未进 main，两 PR 非重复、非倒退；`git diff --name-only origin/main...<pr>` 各 4 文件、无删除文件，且 `#322` 的 4 行删除是同函数内实现替换，不构成对 main 的回退。

### 26.3 PR 依赖关系、文件冲突矩阵与合并优先级

逐个 `git merge-tree --write-tree origin/main <pr>` 的结构结论见上表。进一步用「累积树」模拟串行合并（每步把合并结果 `commit-tree` 成临时节点，下一步以它为 ours，merge-base 自动仍为 main）：

| 顺序 | 冲突文件 |
|:---|:---|
| #324 | 无 |
| #325 | 无 |
| #326 | `CHANGELOG.md`, `docs/audit/product-audit.md`, `docs/quality/defect-backlog.md` |
| #327 | `CHANGELOG.md` |
| #328 | `CHANGELOG.md`, `docs/quality/defect-backlog.md` |
| #329 | `CHANGELOG.md`, `docs/audit/product-audit.md`, `docs/quality/defect-backlog.md` |
| #320 | `CHANGELOG.md` |
| #322 | `CHANGELOG.md` |

两两实测：`#326+#329` 3 冲突、`#328+#329` 2 冲突、`#320+#322` 2 冲突；`#324+#327`、`#324+#325`、`#325+#326`、`#327+#328`、`#327+#329` 均 0 冲突。**根因同历史 r27/r101/r111**：多个 PR 都往 `CHANGELOG [Unreleased]` / audit / backlog **段末**追加，逐个 merge-tree 零冲突 ≠ 串行零冲突。解法恒为「合并 main 进 PR 分支 → 保留双方条目（main 在前、本 PR 在后）→ 不按固定行号定位」。

**合并优先级**：① #324（唯一让 main 两条红转绿，CI 全绿、零冲突）→ ② 五个跨租读面富化 PR #327/#328/#329/#320/#322（同族安全修复，按上表逐个解段末冲突）→ ③ #325 → ④ #326 纯文档（与本 §26 同分支）。全部 BLOCKED 仅因 GitHub 禁自批，**本轮未合并任何 PR、未绕过分支保护**。

### 26.4 本轮修复：两个 CONFLICTING 的 P0 安全修复恢复可合流态

按任务书第一阶段「优先解决主分支 CI 失败及不可合并 PR」与「每个 PR 必须基于最新 main 完成合流态验证」，在两个独立隔离 worktree（`.worktrees/r112-pr320`、`.worktrees/r112-pr322`，建在主树工作区内避开 `/private/tmp` 清理坑）对单提交分支执行 `git rebase origin/main`：

- 冲突**仅** `CHANGELOG.md`（段首同锚点）；解法 = 保留 main 侧全部条目，把本 PR 条目移到 `[Unreleased]` **段末**，去掉冲突标记与多余空行。**生产代码、回归测试、台账条目零改动**（与 r27 先例一致）。
- 结果：`#320` HEAD `0b458ea7e`（4 文件 +174）、`#322` HEAD `e53ace431`（4 文件 +110/−4），均基于 `8f6f90c11`；`--force-with-lease=<远端旧 sha>` 显式快进推送，无强推越权、无合并、无部署、无 tag、无迁移。
- 未改动这两个 PR 的修复语义：`#320` 仍是 `validateDepartment`（`ID + TenantID + DeletedAtIsNil`，fail-closed，create/update 双写入口）；`#322` 仍是 `GetRatingStats` 两处姓名富化改 `ID + TenantIDEQ` 的租户内查询。

### 26.5 合流态验证与 CI 归因

| 验证 | #320 | #322 |
|:---|:---:|:---:|
| `merge-tree --write-tree origin/main HEAD` | 0 冲突 | 0 冲突 |
| `go test ./handlers/ticket_category/ -count=1` | **PASS**（1.208s） | — |
| `go test ./handlers/ticket_rating/ -count=1` | — | **PASS**（0.639s，本机冷缓存编译排队 10m26s 后完成，非断言失败） |
| gofumpt v0.7.0（CI 同版）改动文件 | 0 命中 | 0 命中 |
| `git diff --check` | 干净 | 干净 |
| `make docs-gate` | 8/8 全绿 | 8/8 全绿 |
| `gate-at-head.sh` | C.6 0 FAIL / 0 WARN（shared_services=388、frontend_pages=173） | 同左 |
| 账本 `push-guard` | 领先 1 提交、可 push（隔离树启发式 WARN 属已知误报） | 同左 |
| 远端 CI（新 head） | 19 项 success、2 项 failure | 19 项 success、2 项 failure |

**两处 failure 严格归因基线既有红，非本轮引入**：`Lint` 红在 `gofumpt -l .`（main 的 `handlers/ai/conversation_tenant_guard_test.go` + `internal/services/report_export_service.go`）；`Swagger Docs Freshness` 红在 `/api/v1/analytics/export` → `/api/v1/tickets/analytics/export` 漂移，日志与 main run 50040502419 逐字一致。两者正是 #324 修复的内容，且 #324 head 上这两个检查均 success。按「CI 归因五问」第 ④ 条（`git show origin/main:<文件>` 仍存在 → 基线红），本轮 PR 零触碰相关文件，判定为**基线过旧**而非自身真红。

**连带效应（本轮新增系统级判据）**：`.github/workflows/backend-ci.yml` 中 `build` / `test` 均 `needs: lint`，`entgen-drift` 又 `needs: [lint, build, test]`。因此 main 基线 `Lint` 红会让**所有在途 PR**的 `Build` / `Test` / `Ent generated code drift` 一起变成 `skipped`——实测 #320 / #322 / #326 三个新 head 全部如此（`Lint=failure`、`Build=skipped`、`Test=skipped`）。也就是说被拖住的 required checks 不止 `Lint` 一条，`#324` 的合并优先级因此进一步前置；在 #324 合并前，任何 PR 都无法取得 `Build` / `Test` 的 success 结论。这也解释了为什么「远端同 diff 的 Test job success 可等价替代本机」在本轮不成立——本地两包 `go test` 实测 PASS 是唯一的测试结论来源。

### 26.6 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 检查 | 结论 | 说明 |
|:---|:---:|:---|
| rebase 后两个 PR 合流态 merge-tree | **PASS** | 均 0 冲突，基于最新 main |
| #320 目标包回归 | **PASS** | `go test ./handlers/ticket_category/ -count=1` EXIT=0 |
| #322 目标包回归 | **PASS** | `go test ./handlers/ticket_rating/ -count=1` EXIT=0（0.639s）；远端 `backend-ci/Test` 因 `needs: lint` 被 skip，结论取本机实测 |
| 静态门禁（gofumpt / diff --check / docs-gate / gate-at-head） | **PASS** | 两树全绿 |
| 远端 CI 19 项 success | **PASS** | 含 API Contract / Engineering Contract Guard / Secret Detection / GA Gate / Version Truth / Fresh install |
| 远端 `Lint` / `Swagger Docs Freshness` | **FAIL（基线既有）** | #324 修复待人工合并，逐字归因见 26.5 |
| main 两处 required check 转绿 | **BLOCKED** | 需人工审批合并 #324 后再在最新 main 复核 |
| 真实 PostgreSQL 集成 / Playwright E2E / 场景 A–L | **NOT_RUN** | 分支未部署、无部署授权、无运行栈改动；不伪造 E2E |
| 合并 PR / 部署后端 / 破坏性迁移 | **NOT_RUN** | 未经人工授权，按协议不执行 |

### 26.7 未解决与下一轮最重要的三个研发任务

1. **#324 人工审批合并**（唯一能解 main `Lint` 双红的动作；合并后必须在最新 main 上复核 `Lint` 与 `Swagger Docs Freshness` 转绿，并复跑同命令）。
2. **五个跨租读面富化 PR 的串行合并冲突处置**（#327/#328/#329/#320/#322）：按 26.3 顺序逐个「merge main 进 PR 分支、保留双方段末条目」，每次合并后重跑合流态验证；本轮已把 #320/#322 从 CONFLICTING 恢复为 MERGEABLE。
3. **QA-0305 场景 A–L E2E**（需 prod 重建 + 部署授权）与 QA-0341 优先级矩阵产品拍板；其余如「运维取消入口断链」「横切排查其它域裸 `User.Get` 展示富化」动手前必须回 `origin/main` 核验并避开已认领 worktree。

---

## 27. 真实运行环境产品验收（V5.0 第 2 轮 · 自动化触发，基准 `origin/main = 8f6f90c11`，2026-12-18）

前 26 节的 E2E 一律记为 NOT_RUN（无运行栈/无部署授权）。本轮起该缺口被关闭：本机已存在一套**基于当前 main SHA 构建**的独立验收栈 `itsm-accept-*`，本轮只读复用它执行真实浏览器与真实 HTTP 验收，**未创建、未清理、未重启任何容器**。

### 27.1 验收基准（可追溯）

| 项 | 实测值 | 采集方式 |
|:---|:---|:---|
| Git SHA | `8f6f90c11`（= `origin/main`，本地同步） | `git rev-parse origin/main` |
| 镜像 | `itsm-backend:v1.6.79-8f6f90c11` / `itsm-frontend:v1.6.79-8f6f90c11` / `itsm-ai-service:v1.6.79-8f6f90c11` | `docker ps --format` |
| 后端镜像 ID | `sha256:acae5dfdac6af8dcccbe59de628e9e1ac2f98f3562a221fc9fe0a8a1be226888`（created 2026-12-17T23:24Z） | `docker inspect` |
| 栈构成 | nginx(18080) + frontend + backend(18090) + worker + postgres(pg17,15433) + redis(16380) + ai-service + init | `docker ps -a` |
| 健康状态 | 8 个容器中 7 个 `Up (healthy)`，`itsm-init` `Exited (0)`（初始化成功退出） | `docker ps` |
| 数据库 | PostgreSQL + pgvector（pg17 镜像），库名 `itsm_accept` | 容器 env + psql |
| 迁移 | `schema_migrations` **102 条全部 applied**，applied_at 同一批次 `2026-12-18 04:37:2x`（全新安装） | psql |
| 测试时间 | 2026-12-18 13:13–13:20 (GMT+8) | 脚本时间戳 |
| 栈归属 | 由并行会话 worktree `itsm-wt-r110` 以 `docker-compose.prod.yml` + `.acceptance/compose.override.yml` 创建 | `docker inspect` labels |

栈健康与版本**同时满足**「镜像 tag 尾部 SHA == 当前 `origin/main`」，因此本轮结论对当前 main 成立，不属「用历史镜像冒充最新代码」。

### 27.2 页面可用性验收（真实浏览器 Playwright，非 API 调用）

方法：`chromium` headless，viewport 1440×900，`baseURL=http://127.0.0.1:18080`，走**页面表单真实登录**（非手工种 cookie），逐页 `goto → networkidle → 截图 + body 文本 + 标题 + 错误态正则`。采集全页 `response.status>=400` 与 `requestfailed` 的 `/api/v1/*` 请求。脚本 `/tmp/itsm-accept-r113.mjs`，产物 `output/acceptance-r113/`（32 张截图 + `acceptance-report.json`）。

| 验收面 | 结果 |
|:---|:---|
| 待验收页面 | **30 个**（覆盖任务书 4.4 全部指定管理界面 + 业务闭环页） |
| 页面 HTTP 200 | **30/30** |
| 空白页 / 错误态正则命中 | **0** |
| 登录（页面表单） | **PASS**：2 个输入框 → 提交 → 落地 `/dashboard`，会话生效 |
| 跨页面 API 失败（≥400 或 requestfailed） | **0 条** |
| 截图 | 32 张，105–262 KB，非空白 |

覆盖清单：`/login /dashboard /tickets /tickets/create /incidents /problems /changes /knowledge /service-catalog /service-requests /cmdb /cmdb/ci-types /cmdb/cis /cmdb/relationships /cmdb/topology /sla-dashboard /admin/sla-definitions /admin/users /admin/roles /admin/permissions /admin/menus /admin/departments /admin/tenants /admin/workflows /workflow/designer /workflow/instances /audit-logs /admin/system-config /notifications /reports`。

抽样语义核验（非仅渲染）：`/tickets` 标题为「工单管理」、`/admin/menus` body 文本 2225 字符（菜单树真实渲染）、`/audit-logs` 1959 字符、`/admin/workflows` 1776 字符。

### 27.3 核心业务闭环验收（场景 C：工单完整生命周期，真实 HTTP）

方法：登录 → 取 CSRF → 取 `general` 工单类型 → 创建 → 逐跳调用专用动作端点并**每跳回读详情**核对状态，最后打一个非法迁移负例。产物 `output/acceptance-r113/lifecycle-report.json`。

| 跳 | 端点 | HTTP/code | 回读状态 |
|:---|:---|:---|:---|
| 1 创建 | `POST /api/v1/tickets` | 200 / 0 | `new` |
| 2 受理 | `POST /api/v1/tickets/workflow/accept` | 200 / 0 | `in_progress` |
| 3 分派 | `POST /api/v1/tickets/:id/assign` | 200 / 0 | assignee=1 |
| 4 处理中 | `PUT /api/v1/tickets/:id/status` | 200 / 0 | `in_progress` |
| 5 解决 | `POST /api/v1/tickets/:id/resolve` | 200 / 0 | `resolved` |
| 6 关闭 | `POST /api/v1/tickets/:id/close` | 200 / 0 | `closed` |
| 7 **负例** | `PUT /api/v1/tickets/:id/status {in_progress}`（已 closed） | **409 / 4090**「当前工单状态不允许此操作」 | 仍 `closed` |

状态序列 `new → in_progress → in_progress → in_progress → resolved → closed`，**闭环 PASS**；终态负例证明状态机对非法迁移是 fail-closed 的（拒绝且不改状态），不是静默放行。

**契约发现（非缺陷，记录以免后人重复踩）**：`POST /tickets` 连续调用首次成功后，后续写操作一律 `403 CSRF token mismatch`。回读 `middleware/csrf.go` 第 6 步——**每次成功写操作后 `GenerateCSRFToken` 轮换 cookie（防重放）**；前端 `http-client.ts:258 invalidateCSRFToken()` 与 403 自动重取已处理该语义。验收脚本按「每次写前重新 `GET /csrf-token`」后全链路通过。**这不是缺陷**，但属于「API 面必须遵守的调用契约」，README 只取一次 token 的示例无法支撑连续多次写操作。

### 27.4 初始化与基线数据验收（任务书 3.3，全新安装环境 A）

`itsm_accept` 空库首装，102 迁移全 applied（含 `rollback_sql`/`checksum`/`release_version` 字段的迁移账本）。逐表实测：

| 基线项 | 实测 | 结论 |
|:---|---:|:---|
| roles / permissions / role_permissions | 40 / 348 / 1500 | PASS |
| menus | 202 | PASS |
| ticket_types / ticket_categories | 24 / 16 | PASS |
| service_catalogs | 44 | PASS |
| sla_definitions | 12 | PASS |
| workflow_templates | 12 | PASS |
| departments / ci_types / tenants / users | 29 / 28 / 2 / 6 | PASS |
| 通知模板 | 以 `system_configs` 键承载（25 条配置，含 `systemNotificationTemplate`） | PASS（**非**独立表，属模型设计） |
| `ci_attribute_definitions` | **0** | **FAIL → QA-0332 实测确认未修** |

**与任务书期望模型的两处差异（如实记录，不判为缺陷）**：

1. 任务书写 `Tenant → Organization → Department → User` 四级，实际无独立 `organizations` 表；组织语义由 `departments.parent_id` 层级树表达（`ent/schema/department.go` 含 `parent_id`/`manager_id`/`tenant_id`）。库内 `source_organizations` 是邮件接入的**外部来源组织**，与内部组织非同一概念。
2. 任务书列「通知模板」为独立基线表，实际落在 `system_configs`（`handlers/systemconfig/service.go:284`）。基线存在，形态不同。

### 27.5 本轮新发现 / 实测确认的问题

| 编号 | 严重度 | 问题 | 证据 |
|:---|:---:|:---|:---|
| **QA-0353** | P2 | `POST /api/v1/tickets` **无服务端幂等键**：同一 payload 串行两次产生 2 张独立工单（本轮实测 keyword 命中 3 张 = 3 次脚本运行各 1 张，含重复提交测试那一发）。前端 `tickets/create/page.tsx:144,299` 有 `submittingRef` 防双击，故用户路径受保护；但网络重试、多标签页、API/CLI 直调仍会建重复单。对照：CMDB discovery job 已有 `idempotencyKey`（`dto/cmdb_dto.go:448`）、工单通知 DTO 已有（`dto/ticket_notification_dto.go:39`），**工单创建本身没有**。 | `lifecycle-report.json:duplicateSubmit`；`git grep idempotency` 于 `origin/main` |
| **QA-0332** | P1 | CI 属性模板**零种子**：`ci_attribute_definitions = 0`（实测），`git grep CIAttributeDefinition … seed` 于 `origin/main` 零命中 → 台账原条目「既无种子也无前端入口，留作下一轮独立切片」**至今未修**，CMDB 类型是空壳（连带 QA-0331 商业场景 B/C 无落点）。 | psql 计数 + `git grep` |

**明确不新建修复 PR 的理由**（按任务书第四阶段 WIP 纪律）：开放 PR 已 8 个（>3 红线），当前真实 P0 = main 双红（已有 #324 全绿待审批，非缺修复）；QA-0353 为 P2、QA-0332 为 P1 且属功能补全而非阻断性缺陷 → 本轮以**验收**为切片，不新增非紧急 PR，避免扩大交付积压。

### 27.6 测试报告（PASS / FAIL / BLOCKED / NOT_RUN）

| 验收项 | 结论 | 说明 |
|:---|:---:|:---|
| 验收栈可用性与版本同源 | **PASS** | 7 healthy + init Exit(0)；镜像 tag SHA == `origin/main` |
| 后端健康端点 | **PASS** | `GET /api/v1/health` → 200 `{"status":"ok"}`（`/health`、`/healthz` 为 4004，非注册路径） |
| 登录态 API 面（17 端点） | **PASS 13 / 4 个我方路径猜错** | 404 的 `/sla-policies`、`/workflow/definitions`、`/organizations`、`/tickets/analytics/overview` 经回路由真源核对**属验收脚本猜错组前缀**（真实为 `/sla/definitions` 等），非产品缺陷 —— 按「静态差集不能定案」纪律不计入失败 |
| 真实浏览器页面可用性（30 页） | **PASS** | 30/30 200、0 空白、0 错误态、0 API 失败、32 截图 |
| 场景 C 工单全生命周期 | **PASS** | 6 跳状态正确同步 + 终态非法迁移 409 fail-closed |
| 初始化 / 迁移 / 基线数据 | **PASS**（1 项除外） | 102 迁移全 applied；15/16 项基线齐备，`ci_attribute_definitions=0` 记 QA-0332 |
| CSRF 写操作契约 | **PASS** | 轮换语义已由前端 invalidate 处理；验收脚本适配后全绿 |
| 场景 A 首次安装（克隆→README 全程） | **BLOCKED** | 本轮栈由并行会话构建，未由我从 README 步骤独立复现；需下一轮按 README 逐条走查 |
| 场景 B 存量升级（历史数据保留升级） | **NOT_RUN** | 无历史版本数据库可用；需独立升级环境 |
| 场景 E 多租户隔离浏览器验收 | **NOT_RUN** | 本轮仅 admin 单租户正向路径；跨租反向测试属既有 PG 集成守卫范围，本轮未跑 |
| 场景 H AI 辅助运维 | **NOT_RUN** | 需 AI 服务联调与 HITL 授权 |
| 合并 PR / 部署 / 打 tag / 破坏性迁移 | **NOT_RUN** | 未经人工授权，按协议不执行 |

### 27.7 未解决与下一轮

1. **#324 人工审批合并**（解 main `Lint` 双红；合并后在最新 main 复核 `Lint` + `Swagger Freshness` 转绿）—— 仍是全局瓶颈。
2. **场景 A 从 README 逐条走查首次安装**（本轮 BLOCKED 的唯一真缺口）：新建干净 worktree + 按 README 步骤独立装一遍，记录每步耗时与失败点。
3. **QA-0332 CI 属性模板种子**（P1，台账已有 5 点修复建议，未被认领）—— 若下一轮无 P0 且 WIP ≤ 3，建议作为首个修复切片。
4. **QA-0353 工单创建幂等键**（P2）—— 需先定幂等键语义（header vs 字段）与重复判定窗口，再评估。
5. 场景 B/E/G（存量升级、多租户浏览器验收）需独立环境与授权。
