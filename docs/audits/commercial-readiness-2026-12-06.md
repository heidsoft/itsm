# CloudMesh 商业交付成熟度复核 · 2026-12-06

基线为 `9ae181fff`（`v1.6.72-49-g9ae181fff`）。等级是按仓库证据估计的保守下限。L0 尚无实现证据，L1 原型或模型，L2 基础数据操作，L3 业务链路，L4 权限、审计、异常和自动验证，L5 客户交付验收。本轮没有客户签收证据。

| 模块 | 当前 → 目标 | 源码或测试锚点 | 差距与验收 |
|---|---|---|---|
| 工单 | L3 → L4 | `router/ticket_routes.go`、`ticket_approval_ownership_route_test.go` | 验证解决入口 SLA 一致、关闭后评价与知识沉淀 |
| 事件 | L3 → L4 | `router/incident_routes.go`、`incident_report_route_test.go` | 接单、恢复、确认、跨租户拒绝与升级历史在同一旅程验证 |
| 请求与目录 | L3 → L4 | `service_request_routes.go`、`service_request_sla_route_test.go`、`service_catalog_routes.go` | 从目录提交、审批、履行、确认，验证 SLA 和未授权访问 |
| 问题与已知错误 | L3 → L4 | `problem_routes.go`、`problem_investigation_routes.go`、`problem_knowledge_route_test.go` | 验证事件关联、根因、已知错误与知识可见范围 |
| 变更、CAB、PIR | L3 → L4 | `change_routes.go`、`change_review_routes.go`、`change_pir_route_test.go` | 指定评审人从列表进入并审批，读回应有审计记录，拒绝不产生副作用 |
| 发布 | L3 → L4 | `release_routes.go`、`handlers/release` | 对审批、实施、回滚和重复提交跑完整旅程 |
| SLA 与满意度 | L3 → L4 | `sla_routes.go`、`survey_routes.go`、`survey_route_test.go` | 暂停恢复、接近违约、升级及评价关联到真实请求 |
| 服务台工作台 | L2 → L4 | `workbench_routes.go`、`handlers/workbench/domain_permission_test.go`、`workbench/page.tsx` | 同一角色核对待办、团队范围和聚合数字，验收值班和客户记录可达性 |
| 值班与通知 | L2 → L4 | `on_call_routes.go`、`on_call_routes_test.go`、`internal/commandbus` | 使用确定性时钟验证确认、重试、升级和停止条件 |
| IAM、组织及 MSP | L3 → L4 | `middleware`、`internal/authz`、`msp_routes.go`、`acl-gate.yml` | 从角色撤权到下一请求及审批候选人均生效，双租户验证 |
| 基线初始化 | L3 → L4 | `internal/initialization`、`ent/schema`、`migrations`、`fresh-install-gate.sh` | 空库安装、重复初始化、历史快照升级与自定义配置保留 |
| BPMN | L3 → L4 | `handlers/bpmn`、`internal/bpmntemplates`、`internal/bpmncontracts` | 草稿、版本、发布、绑定与执行历史同链路验证 |
| CMDB | L3 → L4 | `cmdb_routes.go`、`cmdb_cloud_authz_route_test.go`、`cmdb_governance_route_test.go` | 真实云账户完成发现、对账、拓扑及回溯 |
| 知识库和 RAG | L3 → L4 | `knowledge_routes.go`、`internal/knowledgeaccess`、`internal/vectorstore` | 已发布版本、引用、知识可见性、撤权后检索负例 |
| 连接器与邮件报障 | L2 → L4 | `connector_routes.go`、`feishu_inbound_ticket_route_test.go` | 用实际租户验证凭据、入站幂等、客户与合同归属 |
| 制造、物流与 IT 服务商模板 | L1 → L3 | 行业需求设计 `docs/product/industry-verticals-analysis-2026-08-01.md`，资源能力参照 CMDB 与 MSP 行 | 独立验证设备恢复、订单影响、合同核验三个旅程，等级为方案证据 |
| AI 分诊、检索、技能 | L2 → L4 | `ai_routes.go`、`internal/knowledgeaccess`、`internal/toolapproval` | 使用脱敏样本评估准确率、回退、低权限拒绝、成本和证据引用 |
| 治理与 Agent Runtime | L1 → L4 | `itsm-agent/internal`、`internal/toolapproval`、`internal/decisionbinding` | 审批绑定参数及期限，验证执行、取消、恢复和审计 |
| 部署与商业交付 | L3 → L5 | `docker-compose.prod.yml`、`fresh-install-gate.yml`、`release.yml`、`UPGRADE.md` | 需要客户隔离 PoC、历史升级、备份恢复及性能报告 |

## 十项商业交付风险与验收顺序

需求来自本次项目任务与仓库历史审计。行业流程属于待验证假设，客户现场反馈和签收资料未提供。

1. **P0 租户隔离与软删除。** PR #203 开放中；以双租户真实入口验证作为合并条件。
2. **P0 工单解决与 SLA 一致性。** PR #202 开放中；覆盖正常入口和兼容入口、失败回滚。
3. **P0 工作流版本管理。** PR #204 开放中，观测到 frontend-ci、docs-gate 失败；必须查明并复跑。
4. **P0 首装与升级复验。** 当前基线远端空库门禁通过；历史快照升级待复验。
5. **P1 指定评审人无法从列表发现变更。** 基线包含 UIQA-06 修复；本轮核对真实路由和列表行级隔离，浏览器验收另记录。
6. **P1 权限变更后的有效范围。** UIQA-08 历史报告缺撤权和跨租户验收。
7. **P1 服务台响应升级。** 需要验证人员确认、停止与重试上限，而电话渠道可用性仍待验。
8. **P1 云资源对账。** UIQA-07 待真实发现数据、重复应用及审计验证。
9. **P1 客户身份与合同。** 邮件开单的归属、重复及人工核验缺现场证据。
10. **P2 受控 AI。** AI 写操作需要端到端审批、低权限拒绝与评测记录。

## 本轮业务切片

选择 UIQA-06。前三项已存在开放修复 PR，且本轮启动隔离栈同时为首装风险补取证据。目标用户是受指派的变更评审人，需求来源为 `remediation-backlog.md` 的历史实测记录。生产入口为 `GET /api/v1/changes` → `SetupChangeRoutes` → `Handler.ListChanges` → `Service.ListChanges` → `EntRepository.List` → 按租户读取 `change_approval_chains`。已有 repository 回归，本轮补上真实路由测试，确保审批指派影响标准分页响应且异租户链不能扩大范围。改动限测试和报告，回滚可撤销对应提交。数据库结构、权限码和 API 契约均无变更。

完整验收还要求申请人提交、指定评审人从列表进入、提交意见、界面刷新审批记录，并验证无关操作者不能完成审批。

## 已取得的验证证据

- 既有执行记录 `cm-auto-20261127-ci-attribution-01` 曾记录 PR #142 的 17 项通过和 4 项跳过。近一轮 UIQA-06 的 repository 回归已随 `418c26c6d` 合入，历史验收单仍要求新镜像和真实浏览器复验。
- 本基线的远端空库门禁成功，见 [fresh-install-gate 47645114055](https://github.com/heidsoft/itsm/actions/runs/47645114055)。
- 本地专用后端镜像 `itsm-e2e-backend:cm1206-review` 构建成功。隔离栈 `itsm-e2e-cm1206-review` 的 `itsm-init` 退出码为 0，后端健康检查通过。
- 隔离栈真实 HTTP API 通过。申请人创建并提交，指定评审人指派后才能在列表查到该记录，无关坐席查询结果为 0，审批返回 HTTP 403 / 业务码 2003，状态保持 `pending`。指定评审人随后审批得到 HTTP 200 / 业务码 0，申请人读回 `approved`，审批记录接口可读取。
- 容器前端在 420 秒内未通过登录就绪探针。本地 Next.js 代理替代方案能启动服务，登录页编译期间两次 Chromium 导航超时。浏览器审批闭环为 BLOCKED，前端生产镜像与本地 Go 路由回归为 UNVERIFIED，均缺少完成结果。
- `make docs-gate` 通过 8 项。C.3 仍报告历史文档中开发者机器绝对链接的告警。
- Python 守卫测试 16 项通过。Node 脚本守卫有 1 项失败，镜像守卫将既有 Dockerfile 的内部阶段 `FROM deps AS dev-deps` 识别为未固定版本。PR #205 CI 复现同一断言，该 Dockerfile 和守卫相对基线无差异。
- 本轮未改生产逻辑、DB 迁移或权限策略。历史数据库升级、全量压测及客户 PoC 属于独立验收项。

草稿 [PR #205](https://github.com/heidsoft/itsm/pull/205) 包含路由回归、验收报告及运行清单。服务台评审人无需预先知道变更详情地址即可发现待办，真实 API 已验证。UI、历史升级和客户现场证据仍不足以签收 PoC。

## 下一轮优先级

1. P0 合并前核验 #203 的双租户隔离和软删除范围。数据边界影响每个客户部署。
2. P0 完成 #202 两个工单解决入口的 SLA 验收。工单与 SLA 口径直接影响服务报告和履约。
3. P0 定位 #204 的 CI 红项并复验流程版本管理。租户流程变更依赖可保存、可发布、可回溯的版本。
