# CloudMesh ITSM 当前产品现状（证据基线）

> Status: current · 基线日期：2026-11-23 · **最近复核：2026-11-27（v1.6.61 发布后 + 快进到 `origin/main`）** · 仓库 HEAD：`830efdd98`（`origin/main`，含 v1.6.61 tag 及其后的能力矩阵修复）
>
> **证据模式**：§1–§9 为 2026-11-23 静态代码/测试审阅快照（保留原样，未改写）；§10 为 11-24 版本对账；**§11 为 2026-11-27 的实测复核**——首次引入真实 CI 运行数据、真实门禁失败日志与 git 索引级事实，并修正 §1/§3 中三处引用错误。凡标注「本轮实测」的结论有命令与输出可复核。
>
> **工作树边界**：本轮先在隔离工作树 `itsm-v1611-ci`（基于 tag 提交 `87cf29416`）上修复与验证；其后发现 `origin/main` 已前推到 `830efdd98`（+30 提交），遂**快进到新基线并作废一项重复提交**（详见 §11.2 归属更正）。主工作树 `/Users/heidsoft/Downloads/research/itsm` 全程只读未触碰（其 14 项改动经逐文件比对，12 项已与 `origin/main` 逐字相同，仅 `CHANGELOG.md` 与 `scripts/docs-gate/product-surface-baseline.txt` 因本地落后而不同）。

---

## 0. 结论摘要

CloudMesh 已不是早期原型，而是一个**工程底座显著强于商业交付能力**的成熟代码库：

- **强项**：核心 ITIL 主链路（工单/事件/问题/变更/服务请求/SLA/CMDB/知识）具备真实状态机、租户谓词、CAS 乐观锁、事务型 outbox；AI 工具调用治理（Gate 2.5 零信任主体 + 强制人工审批 + 执行期重校验）达到企业级设计水准；命令总线具备 fencing / 退避 / 死信 / 重放全套语义并有回归测试。
- **弱项**：**没有一个被客户验证的付费需求**；社区版/企业版边界是文档里明确记录的开放问题（7 项全部 `待决策`）；销售与定价文档明确标注「禁止对外报价」；版本口径已在 11-24 对账收敛，但**发版流程本身仍会踩红门禁**（§11.2 实例：v1.6.61 两条门禁红）；K8s 仅为脚手架；入站 IM 消息到工单目前只打通**飞书一个渠道**（企微/钉钉仍只 ACK，§11.4）；RLS 数据库层隔离**仍未生效**（生产 `RLS_MODE=off`，§11.5）。
- **一句话判断**：**产品深度足够支撑 PoC 与技术评审，但尚不足以支撑可承诺、可收费、可复制交付。**

按用户要求的状态词表（Implemented / Partial / Missing / Broken / Unknown）逐域判定见第 3 节。

---

## 1. 可复核的度量基线

> **口径修正（2026-11-27 实测）**：11-23 版本的「Go 源文件 4,681」是 `find` 直接计数，把主工作树的 `itsm-backend/.cache/entgen/runs/<stage>/` 生成缓存目录一并算入（该目录含整套 ent 生成物副本，占 2,931 个文件）。以 **git 跟踪**口径测同一棵 `87cf29416` 树为：非 ent 文件 **1,786**（其中生产 **843**、测试 **943**），ent **1,118**。两者不是"文件变少了"，而是前者含未入库缓存。后续统计一律用 `git ls-files` 口径，避免缓存污染。

| 指标 | 数值（git 跟踪口径，`830efdd98`） | 复核方式 |
|:---|:---|:---|
| Go 源文件（不含 `ent/`） | 1,786（生产 844 / 测试 943） | `git ls-tree -r --name-only HEAD \| grep '^itsm-backend/.*\.go$' \| grep -v '/ent/'` |
| Ent 生成代码 | 1,118 | `… \| grep -c '^itsm-backend/ent/.*\.go$'` |
| Ent schema | 137 | `… \| grep -c '^itsm-backend/ent/schema/.*\.go$'` |
| SQL 迁移脚本 | 99 | `… \| grep -c '^itsm-backend/migrations/.*\.sql$'` |
| `handlers/<domain>/` 业务域包 | 69 | `… \| grep -c '^itsm-backend/handlers/[^/]+/handler\.go$'`；`handlers/` 下共 70 个目录，除去 `shared/`（共享包，无 `handler.go`） |

> **域包口径（2026-11-27 晚复核）**：`docs-gate` L.4 报告「域包 70 个」，是按 `handlers/` 下**目录**计数（含 `shared/`）；本表 69 是**有 `handler.go` 的业务域**。两者不矛盾，差的就是 `shared`。引用时须写明口径，否则会与门禁输出看起来打架。
| 路由文件（`router/`） | 92 | `… \| grep -c '^itsm-backend/router/.*\.go$'` |
| 前端页面（`page.tsx`） | 173 | `… \| grep -c '^itsm-frontend/src/app/.*page\.tsx$'` |
| 前端单测（`src/**/__tests__/`） | 323 | `… \| grep -c '^itsm-frontend/src/.*__tests__/'` |
| 前端 E2E 用例（Playwright `*.spec.ts`） | 68 | `… \| grep -cE '^itsm-frontend/tests/e2e/.*\.(test\|spec)\.(ts\|tsx)$'` |
| 前端测试文件（全口径 `*.test/spec.ts(x)`） | 393 | `… \| grep -cE '^itsm-frontend/.*\.(test\|spec)\.(ts\|tsx)$'` |
| 后端测试文件 | 943 | `… \| grep -c '^itsm-backend/.*_test\.go$'` |
| CI 工作流 | 17 | `ls .github/workflows/*.yml \| wc -l` |
| 能力登记表 registry key | **28**（GA 15 / Pilot 13） | `grep -o 'key: "[a-zA-Z.]*"' handlers/capability/handler.go \| wc -l`；成熟度逐行计数 |
| 最新 tag / CHANGELOG 已发布版 | `v1.6.61` / `1.6.61`（2026-11-27） | `git tag --sort=-v:refname`、`CHANGELOG.md` |
| `acceptanceVersion`（能力矩阵对账日） | `2026.12.17` | `handlers/capability/handler.go:17`（v1.6.74 发版复核） |

> **测试口径分离（2026-11-27 晚复核）**：原表「前端测试文件 323」只数 `src/**/__tests__/`，不含 Playwright E2E。全口径 393 的构成已逐项对齐：**323**（`src/__tests__/` 单测）+ **68**（`tests/e2e/` 下 `*.test/spec.ts` 用例）+ **2**（`src/app/**/page.test.tsx` 与根级 `prod-button-test.spec.ts`）= 393。`tests/e2e/` 目录本身有 85 个文件，其中 17 个是 `fixtures/`、`harness.ts`、`auth-utils.ts`、`BEST_PRACTICES.md` 等辅助件，**不是用例**——直接 `grep -c tests/e2e` 会把它们计入而虚高。本表按「用例」而非「文件」分列出数。

> 路由数为静态文本计数，含测试辅助注册之外的真实方法注册；与运行时实际生效路由数可能有少量差异。

**能力登记表统计口径说明**：`grep '	{key:'` 只能匹配到 15 条行首定义，另有 13 条使用 `key:` 缩进写法——两种写法合起来才是完整的 28 个 key（`domain_mapping_test.go:85` 硬断言 `len(registry) != 28` 即报错）。统计必须按 `key: "..."` 模式计数，否则会得到 15/13 的错误分布。

---

## 2. 判定方法

遵循仓库 `AGENTS.md` 与本任务的证据纪律：

1. **禁止按文件名、菜单名、接口名或文档宣称推断完成度。**
2. 对每个域追踪生产调用链：`Router → Handler → Service → Repository`，确认真实 HTTP 入口与中间件（Auth/RBAC/Tenant/Audit）。
3. 至少读到一个业务规则实现（状态机校验、租户谓词、事务边界、幂等键）才算 Implemented 候选。
4. 有测试但只覆盖孤立 helper、生产路由未接线 → 不得判 Implemented。
5. 证据不足则明确标 `Unknown`，不用推测填充。

状态定义：

| 状态 | 含义 |
|:---|:---|
| Implemented | 代码存在、生产接线、有业务规则与回归测试证据 |
| Partial | 存在真实实现但缺关键闭环、或部分路径仍为骨架/未接线 |
| Missing | 仓库内未发现对应实现 |
| Broken | 有实现但存在明确缺陷/自相矛盾，导致不可用或不可信 |
| Unknown | 本轮未取得足够证据，需进一步验证 |

---

## 3. 目标能力地图逐域现状

### A. ITSM Core

| 能力 | 状态 | 最强证据 |
|:---|:---|:---|
| 工单 Service Desk | **Implemented** | `handlers/ticket/{handler,service,repository,repository_impl,contracts,stats}.go`；`router/ticket_routes.go:15-72`；`service.go:201,364,377,417,464,771` 调 `common.IsValidTicketStatusTransition`；`repository_impl.go:440-442` CAS + tx hook；`handlers/ticket/handler_test.go` + `router/ticket_*_route_test.go` |
| 事件管理 Incident | **Implemented** | `router/incident_routes.go:12-33`（escalate/ack/resolve/close/reopen/assign）；`service.go:410` 状态机；`service.go:204-205` `client.Tx` + `:276` `commandbus.EnqueueTx`；`repository.go:22` id+tenant+version |
| 服务请求 Service Request | **Implemented** | `router/service_request_routes.go:15-49`；`service.go:1390-1405` 操作态白名单；`repository_impl.go:105,188,263` tx + EnqueueTx；`service_request_cas_conflict_test.go`、`service_request_outbox_test.go` |
| 问题管理 Problem | **Implemented** | `router/problem_routes.go:12-36`；`service.go:717-732` `problemStatusTransitions` 单一来源；`problem_status_machine_test.go`、`knowledge_visibility_test.go` |
| 变更管理 Change | **Implemented** | `router/change_routes.go:12-56`（submit/approve/schedule/start/complete/rollback/cancel、approval/risk/PIR）；`repository.go:21` `UpdateStatusCAS(id, tenantID, expected, target)`；`approval_quorum_gate_test.go`、`update_status_cas_test.go` |
| 发布管理 Release | **Implemented（分层偏离）** | `handlers/release/` 仅 `handler.go`/`contracts.go`，业务逻辑在 `internal/services/release_service.go:449-492`（状态白名单 + 行级 guard + CAS）；`router/release_routes.go:12-23` |
| SLA 管理 | **Implemented** | `router/sla_routes.go:13-58`；`service/sla/engine.go` 权威时间引擎；`handlers/sla/compliance_violation_test.go`；违规按权威记录计算（见 ROADMAP 2026-11-08） |
| 知识管理 Knowledge | **Implemented** | `router/knowledge_routes.go:13-48`；`repository.go:17-31` tenant + visibility；`outbox.go:31-62` 向量同步事务；`publish_bypass_test.go` 堵住旁路 |
| 服务目录 Service Catalog | **Implemented** | `router/service_catalog_routes.go:12-25`；tenant-scoped `repository.go:9-13`； CRUD/search/stats 测试齐全 |
| CMDB / 配置管理 | **Implemented（深度不足）** | `router/cmdb_routes.go:19-204`（CI/类型/属性/视图/导入导出/关系/云账号/对账/认证）；`repository_impl.go:1114-1149` tx + EnqueueTx。但类模型/IRE/业务服务语义缺失，见 `docs/product/servicenow-gap-analysis.md` |
| 资产管理 Asset | **Implemented（分层偏离）** | `handlers/asset/routes.go:12-26`；`service.go:37-46,77` 直接用 Ent（无 repository 层）；`cross_tenant_http_test.go` |
| 审批中心 Approval | **Partial** | `handlers/approval/` 无 service/repository，逻辑在 `internal/services/approval_service.go:39-49,92`；路由挂在 `router/ticket_routes.go:206-233`；`handlers/approval/routes.go` 是 handler 方法而非路由注册（命名误导） |
| 通知 Notification | **Implemented** | `router/common_system_routes.go:203-227`；`internal/services/notification_outbox.go:25-62`；`notification_delivery.go` schema 一命令一投递；`notification_delivery_command_handler.go:60-65` 去重、`:272-339` 脱敏 |

**核心结论**：12 个核心域中 11 个 Implemented、1 个 Partial。C.6.3 门禁（`scripts/docs-gate/check-product-drift.sh:318-410`）当前无豁免、扫描结果 0 个未接线域包。

### B. IT Operations（目标能力，非现状承诺）

| 能力 | 状态 | 证据与边界 |
|:---|:---|:---|
| 监控告警接入 | **Partial / Unknown** | 存在 `router/alert_routes.go`、`handlers/cloudsignal/`；未核实到从告警源到事件/工单的稳定闭环与生产验收 |
| 事件聚合与关联 | **Partial** | ROADMAP 2026-11-07 记录 BPMN 自动建事件收敛单一发号器、事件根因分析 Tab 接权威契约；端到端效果未运行验证 |
| 自动化巡检 / 运维任务执行 | **Partial** | `handlers/automation_rule/`、`handlers/operations/`、`handlers/provisioning/` 与 durable command 存在；具体任务种类与真实环境执行未核实 |
| 数据库运维治理 | **Partial（骨架）** | CHANGELOG 2026-11-17 明确 DDL 流程为“权限骨架与工具注册，不是端到端可用”，G1 未完成 |
| 多云资源管理 | **Partial** | `handlers/cmdb/` 云账号/发现/对账 + `connector/` 有实现；ROADMAP 记录发现水位线与新鲜度校验；生产多账号验收未知 |
| 应用部署与运行环境 | **Unknown** | `handlers/application/` 存在，但本轮未核实到部署执行闭环 |

> 该节整体证据强度低于 A 节。按证据纪律标记为 **Unknown 优先**，不得当作已具备的产品能力对外承诺。

### C. AI-Native

| 能力 | 状态 | 最强证据 |
|:---|:---|:---|
| LLM Gateway | **Implemented** | `internal/services/llm_gateway.go:32-66,118-139,149-249,256,283,332`；`:126-139` 拒绝伪造模型名；每消费者有确定性降级 |
| RAG / 知识检索 | **Implemented（v2 Partial）** | `rag_service.go:440,532,714,765,859` 全路径 tenant + 发布态；`:658,723,785-801` 向量结果二次可见性过滤；`:811-844` 分类拒绝 fail-closed。缺 chunking / 真重排（ROADMAP:203-209，“hybrid”是开关而非 BM25 融合） |
| AI Evaluator | **Partial** | 4 指标阈值在 `ai/eval/eval_test.go:362,379,409,430`（triage top1≥0.85、summarize ROUGE-L≥0.6、RAG hit≥0.8、prediction AUC≥0.75），CI step `backend-ci.yml:300-310`；真实模型档是手工命令 `cmd/ai-eval/main.go:28`，CI 不消费。ROADMAP:142 仍写 hit≥0.7（漂移） |
| Skill Registry | **Implemented** | `handlers/skill/handler.go:593,685,724`：manifest 权限校验 + 市场授权 + 决策审计（含失败）；内置 12 技能 `builtin_skills.go:25-38` |
| Tool Execution / HITL 治理 | **Implemented（最强项）** | `handlers/ai/service.go:251-348` Gate 2 + Gate 2.5；`:298-299` 提示词注入改不了 DB 权限；`:334-346` 写工具强制审批、双审批人不可自批；`repository_impl.go:400-402` `EnqueueTxIdempotent`；**`internal/services/tool_executor.go:69-139`** 执行期重验主体与策略指纹（★ 路径修正：11-23 版误写为 `handlers/ai/tool_executor.go`，该文件自 `4381775c9` 起位于 `internal/services/`） |
| Agent Runtime / Registry | **Partial** | 生产侧是固定 12 技能集 + `maxToolRounds=5` 的有界工具循环（`rag_service.go:1170-1293`），不是通用 Agent 注册表；`itsm-agent/` 是独立的 GitHub issue→PR 开发机器人，不接后端 router/worker；`itsm-skill/index.js` 是 60 行开发 CLI |
| Agent Memory | **Missing** | `itsm-backend/memory/` 仅含遗留 Python venv，无源码 |
| Agent Observability | **Partial** | `handlers/ai/control_plane.go:15-34,148-235` 汇总工具面/队列/策略/拒绝；审计字段 `entity.go:43-72` 含 `permissionCheck`/`roleSnapshot`/`policyVersion`/`runId`；无统一 Trace 产品面 |
| Context Engineering / ActionFlow | **Partial** | 阶段散落在 `investigation.go:17-31`（Context→Agent→Policy→Suggestion→Audit）与 durable outbox；无统一声明式 Trigger→Verification 编排器；触发器是 HTTP 请求而非事件 |
| Auto-triage 产品化 | **Partial** | 建议接受度有遥测，ROADMAP:217 仍未勾选 human-in-the-loop auto-triage |

### D. Governance

| 能力 | 状态 | 最强证据 |
|:---|:---|:---|
| 身份与租户上下文 | **Implemented** | `middleware/auth.go:166-224,349-359` 身份只来自签名 claims；`middleware/tenant.go:25-30,144-157` 忽略 `X-Tenant-ID`，任何提示来源必须等于 JWT tenant，缺失 401 fail-closed |
| RBAC / 权限目录 | **Implemented** | `middleware/rbac.go:657-724`；`router/router.go:435-438` 全局挂载；`route_permission_guard_test.go:144-261` AST 扫描所有读写路由；`permission_code_catalog_guard_test.go:30-119` 保证权限码在目录中 |
| 多租户隔离 | **Implemented（应用层）/ Partial（RLS 未生效）** | 约 119 个仓库文件带 tenant 谓词；`itsm-backend/tests/scenarios/scenario6_tenant_isolation_test.go:29-198`、`itsm-backend/tests/rbac/cross_tenant_test.go:37-571`、`itsm-backend/tests/multi_tenant/rls_matrix_test.go:1-25`（★ 路径修正：11-23 版三处均漏写 `itsm-backend/` 前缀）。**RLS 现状比 11-23 描述更差**：见 §11.5——生产 `RLS_MODE=off`，双连接池未接线，`AppDSN()`/`AdminDSN()` 零调用方，试点策略迁移只能靠手工 `docker cp` |
| 审计 | **Implemented（有边界）** | `middleware/audit.go:362-405,230-237` 审计置于链首，覆盖写操作与 4xx/5xx，4KB 截断 + `MaskSensitiveFields`；但审计写是独立事务，失败只计数与降级日志，不阻断业务（`:340-350`） |
| MSP | **Implemented** | `router/msp_routes.go` + `msp_route_registration_test.go`；`handlers/msp/allocation_service_impl.go:170` 审计 |
| SSO / OIDC | **Implemented** | `router/sso_routes.go:22-48`、`handlers/auth/sso_oidc.go`（Discovery/JWKS/PKCE/state/nonce）；`sso_routes_test.go:175-426` 端到端 mock IdP。缺 nonce 按设计仅告警 |
| 初始化 / 基线 | **Partial** | 版本化+lease/fencing+校验和+凭据保护已实现（`internal/initialization/engine.go:20-34,141-223`、`sql_store.go:43-115,365-400`、`default_credentials_guard.go`）；但字段级三方合并未实现（`itsm-backend/docs/initialization-data-classification.md:79-81`），6 个基线 schema 仍属“第三阶段待确认”（`docs/engineering/system-baseline-design.md:161`） |
| 升级与迁移 | **Partial** | `UPGRADE.md` + 93 个 SQL 迁移 + `cmd/migration-lint`；但 `UPGRADE.md:5` 称稳定版 1.6.20，与 HEAD/tag 漂移 |

### E. Industry Solutions

| 行业方案 | 状态 | 证据 |
|:---|:---|:---|
| 物流仓储 / 制造 IT-OT / 电商 / MSP NOC / 园区设施 | **Missing（产品化）/ Hypothesis（需求）** | 仅有 `docs/product/industry-verticals-analysis-2026-08-01.md` 的能力基线与购买动机假设；无行业包、无行业模板、无客户验证 |

---

## 4. 已核实的生产调用链

```
itsm-backend/main.go
  → internal/bootstrap/app.go                  # gin.New() :1396, handlers :418-1335
    → router/router.go:288 SetupRoutes
      → /api/v1 public group :362 / auth group :425
        → Auth → RBAC → CSRF :435-443
          → TenantMiddleware :533
            → RequirePermission（逐路由）
              → handlers/<domain>/handler.go
                → handlers/<domain>/service.go（或 internal/services/<x>_service.go）
                  → handlers/<domain>/repository_impl.go
                    → Ent / PostgreSQL
```

典型实例：

- **工单**：`router/ticket_routes.go:17` `POST /tickets` → `handlers/ticket/handler.go` → `service.go:201/364/...` 状态机 → `repository_impl.go:440-442` CAS。
- **AI 工具调用**：`handlers/skill/handler.go:593` `POST /:code/invoke` → manifest 权限 → `handlers/ai/service.go:251-348` 双闸门 → `EnqueueTxIdempotent` → worker 执行期重验。
- **通知**：业务事务内 `notification_outbox.go:25-62` → `operational_commands` → delivery handler 去重与投递。

**分层偏离登记**（不是重复实现，但需收敛）：`release`、`approval`、`notification` 的业务逻辑仍在 `internal/services/`；`asset` service 直接用 Ent；`service_request` 无 repository 接口。旧的扁平 `service/` 已是 8 个子目录、97 个文件的 `service/{approver,marketplace,lifecycle,common,scenario,bpmn,cloud,sla}`，不是与 handlers 并行的第二套实现。

---

## 5. 质量与交付现状

### 5.1 CI 与测试

- 17 个工作流；`backend-ci.yml:49-140` lint 实际用 **gofumpt + staticcheck**（不是 golangci-lint；后者只在 `Makefile:112` 出现）。
- `backend-ci.yml:242-323` 测试含 AI evaluator gate（`:300-310`，显式处理 `PIPESTATUS[0]` 防止 `tee` 掩盖绿），之后跑全量 coverage。
- `frontend-ci.yml:48-67` 跑 lint/type-check/Jest/build，**不含 E2E**；E2E 只在 `ga-gate.yml:106` 跑单个 `ticket-type-full-chain.spec.ts`。
- 仓库内真实 Playwright 用户流存在：`tests/e2e/happy-path.spec.ts:39-82` 覆盖建单→接受→解决→关闭并断言 `status==='closed'`。
- **历史证据快照**：`output/github-ci-review-2026-11-14.md:27` 记录最近 100 次 Actions = 56 success / **39 failure** / 5 cancelled；`:32-45` 列明 gofumpt 90 文件、Swagger 陈旧、2 个 Jest 断言、RLS 角色断言、Trivy HIGH CVE、star-history 直推失败。该报告是 2026-11-14 快照，其中“main 领先 7 个提交”已过时（当前领先 3）。
- 仓库内测试产物：`itsm-frontend/junit.xml:2` 3,363 tests / 0 failures，但时间戳 **2026-08-16**（陈旧）；`test-results/junit.xml:2` 6 tests / 0 failures（2026-11-23 局部）；`ticket-type-full-chain.xml:2` 1 test / 1 failure（2026-10-03）。
- `CHANGELOG.md:10-37` 自报“后端 126 包 ok；前端 3467 pass”，同时明确登记 **7 个后端 / 9 个前端存量失败**（在干净 HEAD 可复现）。
- `docs/testing/coverage-baseline.json:2-3` Go 13.6% / Jest 0.47%，来自 v1.1，文档自述为历史下限而非当前测量。

### 5.2 部署

- Docker Compose 体系完整：dev(19)/prod(25)/demo(2)/e2e(14)/fresh-gate(3) + saas(15)；`Dockerfile.prod` 多阶段、非 root、固定镜像。
- K8s 为**起步脚手架**：`deploy/k8s/README.md:1-10,32-45` 明示未覆盖 AI sidecar、MinIO、监控、HPA/PDB、多副本 Postgres/Redis；无 ITSM Helm/Kustomize（仅 OpenViking 自带 vendored chart）。
- 升级路径实质存在（`UPGRADE.md` 285KB + 迁移脚本），但版本口径漂移。

### 5.3 文档门禁

- `scripts/docs-gate/run-all.sh:4-27` 共 **8 道门**（C.1–C.8）。C.6/C.7 默认 hard，C.1–C.5 默认 advisory（`--strict` 才 hard）。
- `.github/workflows/docs.yml:58-62` 以 `strict: false` 调用；`docs-gate.yml:198` 文案仍写“All 6 gates block”（与 8 道门不符）。
- `output/github-ci-review-2026-11-14.md:14-16` 记录分支保护仅 4 个必需检查（backend-ci lint/build/test、frontend-ci Frontend），**docs-gate 不在其中**，因此“hard”门实际不阻断合并。

### 5.4 版本口径漂移（Broken）

| 表面 | 声称版本 |
|:---|:---|
| `git tag` 最大值 / CHANGELOG 最新发布 | `v1.6.60` / `1.6.60`（2026-11-22） |
| `ROADMAP.md:31` | tag 账本停在 v1.6.37、prod 部署 v1.6.48 |
| `UPGRADE.md:5` | 稳定 1.6.20 |
| `docs/documentation-governance.md:25` | 最新 v1.6.9 |
| `scripts/version-drift-baseline.json:3-10` | 规范 v1.6.59，其他表面 1.6.8/1.6.9/1.6.19 |
| `.env.prod:76` / `output/build-v1.6.71-20261123.log` | v1.6.70 / 构建 v1.6.71 |
| `README.md:9` Go 徽章 1.25.13 vs `go.mod:3` | 1.25.13 / **1.26.10** |

2026-11-22 的守卫只登记历史漂移、阻止新增，未做对账。

---

## 6. 商业化现状

| 维度 | 现状 | 证据 |
|:---|:---|:---|
| Community / Enterprise / Industry 边界 | **未定义** | `docs/product/itsm-commercial-capability-contract.md:213-214` 明确把“开源版 vs 商业版边界”“社区版/企业版分界”列为 OPEN QUESTION #6/#7 |
| 首个目标客户 / 部署形态 / 首个 IM 渠道 | **未决策** | 同文件 `:209-211` 问题 #1/#2/#3 |
| 销售与定价物料 | **占位符** | `docs/business/{SALES_PLAYBOOK,POC_PLAYBOOK,IDEAL_CUSTOMER_PROFILE,PRICING_AND_PACKAGING}.md:4` 均写“PLACEHOLDER — 不得虚构客户/价格”；建议测试价私有化 10–30 万起、PoC 1.5–3 万，仅为建议 |
| 付费需求证据 | **无** | 全仓未发现客户名、LOI、签署 PoC 或付费承诺；所有相关表述均为“不得虚构”红线 |
| 官网 | 静态定位页 | `website/index.html:295-296,394-408` 为 Apache-2.0 定位 + 联系方式，无版本/定价矩阵（本轮只读）。产品站 `cloudmesh.top` 的实际线上内容本轮未抓取 |
| ServiceNow 差距 | **仅 CMDB** | `docs/product/servicenow-gap-analysis.md` 只覆盖 CMDB：无类模型/CSDM、无 IRE、生命周期状态未分、关系缺业务服务语义、数据质量未闭环 |

**需求证据等级**：本轮全部候选需求只能归为 `Observed Problem`（仓库内有缺陷/缺口证据）或 `Hypothesis`（行业分析假设）。**没有任何一条可归为 `Verified Demand`。**

---

## 7. 关键矛盾与事实漂移

| # | 矛盾 | 影响 |
|:---|:---|:---|
| 1 | 版本号 7 个表面互相矛盾（§5.4） | 客户无法判断该部署哪个版本；升级承诺不可信 |
| 2 | ROADMAP 称 tag 停 v1.6.37、prod v1.6.48，实际 tag 到 v1.6.60 | 路线图进度失真，发布判断不可依赖 |
| 3 | docs-gate C.6/C.7“hard”但不在分支保护必需检查 | 文档漂移可合入 |
| 4 | ROADMAP RAG hit≥0.7 vs 测试 ≥0.8 | 评测门槛表述错误 |
| 5 | ROADMAP 称 workflow 维持 Preview，但 CHANGELOG 多处描述“全绿/可用”；跨域人工签字栏全空 | 成熟度结论不能由脚本代替人工签字 |
| 6 | README Go 1.25.13 vs go.mod 1.26.10 | 开发环境与构建环境不一致 |
| 7 | `docs/product/README.md:16` 声明本目录不维护并行总控计划，根目录 `ROADMAP.md` 为唯一事实源 | 本轮新增的 `docs/product/roadmap.md` 必须定位为“ subordinate 四周执行计划”，不得复制根路线图 |

---

## 8. 本轮未验证项（Unknown 清单）

1. **运行时行为**：未启动服务、未跑任何测试套件；所有 Implemented 结论为静态证据结论。
2. **真实租户跨域验收**：`docs/acceptance/workflow-cross-domain-signoff.md` 9 个签字字段为空，当前库仅 1 租户 / 1 admin，不具备双租户验收条件。
3. **生产连接器的真实租户交付**：飞书/企微/钉钉只完成验签/解密/去重，未与真实租户做生产验收（capability pilotReason 明确记录）。
4. **数据库 RLS 全覆盖**：仅 2 表试点，生产隔离依赖应用层谓词。
5. **性能 / 容量 / 灾备**：未做压测、未验证 pg 灾难恢复演练结果。
6. **官网线上内容**：未访问 `https://cloudmesh.top/`。
7. **B 节 IT Operations 多项能力**：只有 handler/route 存在性证据，无端到端闭环证据。

---

## 9. 主要证据索引

- 入口与路由：`itsm-backend/main.go`、`internal/bootstrap/app.go`、`router/router.go`
- 核心域：`itsm-backend/handlers/{ticket,incident,problem,change,service_request,sla,cmdb,knowledge}/`
- AI 治理：`itsm-backend/handlers/ai/service.go`、**`itsm-backend/internal/services/tool_executor.go`**、`itsm-backend/handlers/skill/handler.go`、`itsm-backend/handlers/mcp/service.go`
- 可靠性：`itsm-backend/internal/commandbus/commandbus.go`、`ent/schema/operational_command.go`、`internal/services/timer_scheduler.go`、`internal/services/notification_delivery_command_handler.go`
- 初始化：`itsm-backend/internal/initialization/engine.go`、`internal/initialization/sql_store.go`、`itsm-backend/docs/initialization-data-classification.md`
- 质量：`output/github-ci-review-2026-11-14.md`、`CHANGELOG.md`、`scripts/docs-gate/run-all.sh`
- 商业：`docs/product/itsm-commercial-capability-contract.md`、`docs/business/`、`docs/product/industry-verticals-analysis-2026-08-01.md`

---

## 10. 2026-11-24 跟进：版本口径对账（Slice A）

第 5.4 节是 2026-11-23 的基线快照。2026-11-24 已执行 Slice A，以下表面已统一到 **v1.6.60**：`git tag`、CHANGELOG 最新发布、`.env.prod.example`、`router.defaultAppVersion`、`handlers/mcp/adapters.go` 兜底、`router/ga_readiness.go`、`main.go` swagger `@version`（含重生成的 `docs/{docs.go,swagger.json,swagger.yaml}`）、`itsm-frontend/package.json` 与 lock、`docs/documentation-governance.md`、`UPGRADE.md`、`ROADMAP.md`、`deploy/k8s/*` 示例标签；README 与 README.en 的 Go 徽章对齐 `go.mod` 的 1.26.10；ROADMAP 的 RAG 阈值表述改为 ≥0.8；`docs-gate.yml` 的“6 gates”改为“8 gates”。

守卫已扩展为 10 个版本表面 + 2 个 Go 徽章，`node scripts/check-version-consistency.js --canonical=v1.6.60 --strict` 通过，5 个测试（含逐表面反向注入）全绿。

**仍未解决 / 不由本批控制**：

1. 本地未入库的 `.env.prod` 仍为 `VERSION=v1.6.70`，`output/build-v1.6.71-20261123.log` 构建 v1.6.71 —— 需发布负责人按部署流程人工确认，本批未触碰（属人工审批边界）。
2. `docs-gate` C.6/C.8 仍因并行会话 WIP 红灯；分支保护必需检查仍只有 4 项，`docs-gate` 与新增的 `Version Truth` 作业需在 GitHub 仓库设置中人工加入，本批无法远程配置。
3. `CHANGELOG.md` 被并行会话暂存，本批未写入 `[Unreleased]` 条目，需在并行会话提交后补记（不得把两个主题混进同一 commit）。

---

## 11. 2026-11-27 实测复核：v1.6.61 发布后

本节与前文的区别是**证据等级**：§1–§10 是静态审阅与仓库产物核对；本节有真实 CI 运行记录、真实失败日志、git 索引事实与可复跑命令。基线 `87cf29416`（tag `v1.6.61`，2026-11-27 09:34）。

### 11.1 CI 真实结论（最近 60 次运行）

| 结论 | 数量 | 说明 |
|:---|:---|:---|
| success | 42 | — |
| cancelled | 14 | 几乎全是 `concurrency: cancel-in-progress` 导致：同一分支连续 push，前一次被动取消 |
| failure | 2 | `backend-ci`（Test 作业）、`Sync Labels` |
| in_progress | 1 | — |

> `cancelled` 占比 23% 不代表质量恶化，而是**并发策略的正常产物**；但它掩盖了一个真问题：`docs-gate` 在 `main` 上的独立运行 7 次全 cancelled（§11.3）。11-23 版记录的「39/100 失败」是 11-14 快照，已不适用——当前真实失败收敛到 2 项，且两项都可归因（§11.2、§11.3）。
>
> **状态更新（同日 13:22 合并后）**：上表 2 项 failure 均已闭合。`Sync Labels` 随 PR #138 修复执行位后，`main` push 运行 `45945434239` 首次 `success`（§11.3 末条）；`backend-ci` 的 `Test` 作业在 PR #137 修掉空壳 `ent.Client` 空指针后转绿并合并。上表数字保留为**修复前快照**，不回填。

**关键观察**：`backend-ci` 的 `Test` 作业失败发生在**发版提交** `87cf29416` 上（不是某个 WIP 分支），且 `Lint`/`Build`/`Dependency Review` 全绿。这意味着一件事：`Test` 是唯一能拦住这次发版的作业，而它拦住了（红灯在 main 上）。

### 11.2 已修复（非本轮）：v1.6.61 发版未复核能力矩阵（真实门禁红）

> **归属更正（2026-11-27 晚复核）**：本节修复**由仓库维护者独立完成**，落地为 `origin/main` 提交 `830efdd98`（"fix(capability): v1.6.61 发版后同步能力矩阵验收基线"）。本轮工作树基于 `87cf29416` 时曾独立做出同样的改动（本地提交 `ef5b098ef`），但在快进到最新 `origin/main` 后**该提交已作废为重复劳动**，未 push。以下结论描述的是**这项缺陷本身**，不是本轮的修复成果。

- **事实**：`itsm-backend/handlers/capability/handler_test.go:83` 的 `TestAcceptanceVersionIsNotBehindLatestRelease` 在 `87cf29416` 上失败，消息逐字为「能力矩阵验收基线 `2026.11.25` 早于最新发布 `2026-11-27`（1.6.61）：发版时必须复核矩阵并同批更新」。
- **根因**：发版只对齐了 10 个版本表面，没有同批复核能力矩阵。**这不是测试过严**——v1.6.60 发版时踩过完全一样的坑（CHANGELOG 记录：「v1.6.60 发版时未复核能力矩阵…基线停在 2026.11.08」），两版连踩。
- **复核结论**：实测 `git diff 76616ac1d 87cf29416 -- itsm-backend/handlers/capability/ README.md` 在成熟度范围内**零差异**（README 只有 Go 徽章一行改动），即**矩阵内容仍然成立**，缺的只是「发版时重新确认」这一动作。因此修复是把基线推到 `2026.11.27`（复核后的确认），不是为了让测试变绿而改数字。
- **修复**：`handler.go:17` 基线 → `2026.11.27`；`itsm-commercial-capability-contract.md`、`feishu-inbound-production-acceptance.md` 两处引用同批更新（后者若不同步，`TestAcceptanceVersionMatchesCommercialContract` 会红）。
- **v1.6.72 发版复核（2026-12-04）**：`TestAcceptanceVersionIsNotBehindLatestRelease` 再次变红（基线 `2026.11.27` 早于新发布日 `2026-12-04`）。这是该守卫第三次拦下发版（v1.6.60、v1.6.61、v1.6.72），说明「发版必复核矩阵」必须固化为流程动作，不能靠记忆。复核实测 `git diff 87cf29416 HEAD -- itsm-backend/handlers/capability/ README.md README.en.md`：**成熟度等级零变化**（工单与事件、变更管理等仍为「可用」），仅说明文本扩写（工作台阶段筛选、部门级变更路由）；能力域其余 19 条守卫全绿（含 `TestDomainMappingCoversReadme`、`TestReadmeStateDerivedFromRegistry`、`TestPilotReasonsAreCurrentAndActionable`、`TestUnprovenCapabilitiesAreNotDeclaredGA`）。故基线推进到 `2026.12.04`，商业契约引用同批更新；**未改动任何成熟度等级**——不是为了让测试变绿而改数字。
- **v1.6.73 发版复核（2026-12-08）**：守卫第四次拦下发版（基线 `2026.12.04` 早于新发布日 `2026-12-08`），根因同样是 v1.6.73 发布流程只对齐版本表面、未同批复核能力矩阵。复核实测 `git diff 765e0421d（v1.6.72 对齐提交）HEAD -- itsm-backend/handlers/capability/` **为空（0 行）**，registry 成熟度、pilotReason、GA 判定逐项零变化；商业契约 `itsm-commercial-capability-contract.md` 除基线日期外无成熟度描述改动；README/README.en 成熟度关键词无变化。capability 包 31 个守卫（含 `TestDomainMappingCoversRegistry`、`TestReadmeStateDerivedFromRegistry`、`TestUnprovenCapabilitiesAreNotDeclaredGA`、`TestPilotReasonsAreCurrentAndActionable`）除本守卫外全绿。v1.6.73 的 5 条门禁收口与 OAuth code 脱敏均在既有域内加固，事件 SLA 读端点与问题关联可见性是 API 契约新增字段，不构成成熟度晋升。故基线推进到 `2026.12.08`，三处同改（handler.go / 商业契约 / 本节表格）；**未改动任何成熟度等级、未放宽任何断言**。
- **验证**：`go test ./handlers/capability/ -count=1` 全包绿；反向验证把日期改回 `2026.12.04` 后该用例立即红在断言（`Should be false`）、恢复即绿。
- **v1.6.74 发版复核（2026-12-17）**：守卫第五次拦下发版（基线 `2026.12.08` 早于新发布日 `2026-12-17`），根因与前四次同构——发版 PR 只对齐 10 个版本表面，未同批复核能力矩阵。复核实测：`git diff v1.6.73..origin/main -- itsm-backend/handlers/capability/` 仅 `acceptanceVersion` 一行变化，registry 成熟度 / pilotReason / GA 判定逐项零变化；README.md 与 README.en.md 成熟度表 15 行逐行机械比对（按「| 能力 | 可用/预览 |」解析）**零等级变化**，仅说明文本扩写；商业契约除基线日期外无成熟度描述改动。v1.6.74 的实际内容是工单审批归属校验、知识评审分页与版本冲突保护、人工服务履约、工作流多版本配置、跨租户数据收窄，均属既有域内加固或 API 契约新增字段，**不构成成熟度晋升**。故基线推进到 `2026.12.17`，三处同改（handler.go / 商业契约 / 本节表格）；**未改动任何成熟度等级、未放宽任何断言**。
- **本轮把复发从「靠记忆」改为「机器检查」**：同一个坑在 v1.6.60 / v1.6.61 / v1.6.72 / v1.6.73 / v1.6.74 上复发五次，说明「发版必复核矩阵」写在 runbook 里不足以保证执行。新增 `scripts/check-release-completeness.js`：一个版本要算发版完成，必须同时满足 ①10 个版本表面对齐该版本 ②能力矩阵验收基线不早于该版本发布日（且与商业契约同源）③该版本 git tag 已存在。三条缺一即 fail-closed 并打印可操作文案。守卫测试 7 例（`scripts/__tests__/release-completeness.test.js`），三路反向中和各自精确红、互不干扰。

### 11.3 本轮修复：`Sync Labels` 四次全红——脚本执行位从未入库

- **事实**：`label-sync.yml:29` 直接 `run: ./scripts/init-labels.sh`，而该脚本在 git 索引里是 `100644`。GitHub Actions 直接执行不会回落 `bash`，实测日志 `line 1: ./scripts/init-labels.sh: Permission denied` / `exit code 126`。
- **该工作流触发 4 次（11-17 / 11-20 / 11-22 / 11-27），4 次全红**。也就是说这条自动化自 2026-11-14 落地起**从未成功过一次**；`docs/business/GAP_MATRIX.md:106` 的「✅ 已加 label-sync.yml」与运行事实相反，label 漂移一直靠人工跑脚本。
- **假绿形态**：本地工作树 `ls -l` 显示 `-rwx------`（历史上 chmod 过但从未入库），所以"本机看起来没问题"；只有干净 checkout 才暴露 644。这是本项目反复出现的同一类陷阱：**工作区状态 ≠ 版本库状态**。
- **修复**：`git update-index --chmod=+x`（写入索引，不依赖工作区权限位）；新增 `scripts/__tests__/workflow-script-mode.test.js` 锁死这一条——扫描全部 workflow 的 `run:` 指令（含 `run: |` 块、跳过注释），凡无解释器前缀直启 `scripts/x` 者，**索引 mode 必须 100755**。断言读 `git ls-files -s` 的 mode 而非文件系统权限，否则 macOS/Windows checkout 会让守卫失真。
- **验证**：`node --test scripts/__tests__/*.test.js` 106/106 通过；反向验证 `--chmod=-x` 后新测试红在 `label-sync.yml:29 … mode=100644`，恢复即绿。
- **提交**：`abdf14f64` → 经 PR #138 squash 合并为 `794ad38ef`（2026-11-27 05:22:35）。
- **真实 CI 验证（已闭合）**：`main` push 触发 `Sync Labels` run `45945434239` = **`success`**——这是该工作流自 2026-11-14 落地以来**第一次成功**；PR 分支侧 run `45943205675` 同样 `success`。对照历史 4 次全红：`v1.6.58` `43995497507` / `v1.6.59` `44645454975` / `v1.6.60` `44996312316` / `v1.6.61` `45923353964`。成功运行的日志包含脚本内部输出 `📦 Repository: heidsoft/itsm` 与 `🔍 Dry run: false`，证明执行到达脚本业务逻辑，而非在 `exit 126` 处提前终止——这正是「mode 修复真的生效」与「工作流被跳过」的区分判据。

### 11.4 渠道覆盖的准确口径：只有飞书打通

11-23 版 §B 记「入站 IM 消息到工单的业务派发未实现」已过时。当前事实：

| 渠道 | 入站业务派发 | 证据 |
|:---|:---|:---|
| 飞书 | **已实现（Pilot，默认旁路观察）** | `handlers/feishu/inbound_ticket.go:35-40`（`inboundModeObserveOnly` 默认值 + `feishu_message` 持久去重）；`docs/acceptance/feishu-inbound-production-acceptance.md` 验收准备包（签字栏空白） |
| 企微 | **未实现** | `handlers/wecom/handler.go` 仍只验签+ACK |
| 钉钉 | **未实现** | `handlers/dingtalk/handler.go` 仍只验签+ACK |

飞书的默认配置是 `observe_only`——**外部来一条消息不会自动建单**，必须租户显式设 `auto_create`。这是正确的 fail-safe 默认，但也意味着「演示能建单」需要额外一步配置。真实租户验收未做，能力维持 `pilot`。

### 11.5 RLS：文档口径需下调（比 11-23 描述更差）

11-23 版写「RLS 仅 `changes`/`vectors` 两表试点」。实测分三层，实情更不乐观：

1. **策略层比文档写的多**：`itsm-backend/migrations/` 有 9 个迁移执行 `ENABLE ROW LEVEL SECURITY`，覆盖 15 张表（`tickets`/`incidents`/`problems`/`changes`/`configuration_items`/`alerts`/`sso_providers`/`sso_identities`/`knowledge_article_reviews`/`ai_analysis_result` 等）。`20261028_rls_core_tables.sql` 明确把五张核心事务表补进"策略姿态"。
2. **但策略不生效**：`docker-compose.prod.yml:144,212,396` 三处 `RLS_MODE=off`（默认）。`RLS_MODE=enforce` 会**拒绝启动**（`database/rls/driver.go:80` 对未知值报错），而 enforce 的前置条件——双连接池——**尚未接线**：`config.AppDSN()`/`AdminDSN()` 全仓**零调用方**。
3. **试点迁移不在迁移链里**：`database/rls/migrations/002_pilot_policies.sql` 不被任何迁移执行器消费，唯一引用是 `scripts/rebuild_and_verify.sh:169` 里的手工 `docker cp`。

**结论**：数据库层隔离当前**完全没有生效**，全部依赖应用层 tenant 谓词。这不影响功能正确性（应用层谓词是主防线且有回归），但影响**等保/合规类交付承诺**——不能对外说"已启用数据库行级隔离"。修复的前置代码工作是双连接池（`docs/operations/rls-rollout.md` §3 已写明），仍属独立批次。

### 11.6 商业边界：从「占位符」升级为「决策记录，全部待决策」

11-23 版记「销售与定价文档是占位符」。11-25 的 Slice C 已把 7 个开放问题改写为**结构化决策记录**（`itsm-commercial-capability-contract.md:204-218`），每条含状态/建议选项/证据等级/决策人角色/所需输入/影响模块/下一步，**全部保持 `待决策`**；`PRICING_AND_PACKAGING.md` 改为「待商业决策 — 禁止对外报价」。

这是进步（从「没有结构」到「有结构但未决策」），但**没有改变商业化阻塞的本质**：Verified Demand 仍为 **0**。文档现在明确禁止把建议当决定，这一点保持得很好。

### 11.7 本轮未验证项（诚实边界）

1. **全量 `go test` 已由 CI 完成（本地未独立复跑）**：合并后 `main` 的 `backend-ci` run 全绿（含 `Test` 作业、133 个包）；本轮本地只定向跑了 `handlers/ai`、`middleware`、`handlers/rbac`、`handlers/common`、`handlers/msp` 五包与 `handlers/capability` 全包。口径区别如实写明：**绿度证据来自 CI，不是本地全量复跑**。
2. **未执行 `npm test` / Playwright E2E**（本地）：本批两个 PR 均未改动 `itsm-frontend/`，故合并后 `main` 未触发 `frontend-ci`；最近一次运行为 2026-11-27 01:34 的 `success`。PR #137/#138 各自的 `Frontend` 必需检查均为 `SUCCESS`。
3. **已推送并合并**：`fix/release-gate-guard`（含 `abdf14f64` 执行位修复 + `df9e54a42` 产品文档复核）已作为 PR #138 合并进 `origin/main`（squash 提交 `794ad38ef`）；组织与权限域批次 `fix/org-authz-audit-20261126` 已作为 PR #137 合并（`651091f4a`）。两条分支的远端引用已删除。
4. **真实租户验收**：飞书生产收发、死信重放、workflow 跨域签字均未执行（签字栏空白）。
5. **`Sync Labels` 修复已由真实 CI 验证成立**：`main` push 触发 run `45945434239` = `success`（历史首次；此前 v1.6.58/59/60/61 连续 4 次 `failure`），日志含脚本内部输出 `📦 Repository: heidsoft/itsm`，证明未在 `exit 126` 处提前死亡。该项从「待验证」转为「已闭合」。
