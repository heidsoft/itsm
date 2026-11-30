# CloudMesh 行业需求与产品能力差距分析（2026-11-29）

## 0. 范围、事实边界与证据纪律

本轮按《CloudMesh 行业需求驱动与商业化产品研发补充规范》第 14 条执行，只做差距分析，不改代码、不改基线、不新建实体/菜单/微服务。

**已核对的来源**

- 本地仓库源码（Ent schema、handlers、router、seeder、internal/services）、`itsm-frontend/src/app` 页面目录。
- 产品文档：`ROADMAP.md`、`docs/product/current-state.md`、`docs/product/itsm-commercial-capability-contract.md`、`docs/product/industry-verticals-analysis-2026-08-01.md`、`docs/product/cloudmesh-industrial-service-gap-analysis.md`（未跟踪 WIP）。
- 开放 PR：#155、#154、#153（均为权限/审批链安全修复）。
- WorkBuddy 资料库（产品工作台）语义检索：两次查询均返回空结果。

**未取得的研究资料（明确记录缺失，不补写结论）**

规范第 2 条列出的 10 类资料在仓库内、相邻 `research/` 目录及已授权资料库中均未找到：

`CloudMesh_market_to_product_backlog_v1.md`、`cloudmesh_yangtze_hunan_demand_matrix.xlsx`、`CloudMesh_商业化战略与开源运营指导手册_V1.0.md`、工业数字化商机雷达研究报告、上市公司年报研究报告、物流仓储行业研究报告、制造业数字化研究报告、客户需求访谈记录、招标采购需求分析、客户 PoC 与验收记录。

另有 `docs/product/cloudmesh-industrial-service-gap-analysis.md:3` 引用的《CloudMesh 工业服务管理 — 市场需求转产品开发任务 V1.0》（E01–E07 证据编号来源）也不在可读范围内。因此该文档的 E01–E07 **不可作为已验证证据采信**，本文只用其任务编号（IND-001…）作索引。

**结论边界**：本次分析中所有行业需求来源均为规范输入本身（战略方向），**没有一条达到 E1/E2/E3**。按规范第 11 条，缺少市场证据的重型功能先做需求验证，不进入大规模研发。

**工作树状态**：HEAD 为 `cff06f981`，工作树含大量并行会话 WIP。`ROADMAP.md:109` 已把「工业服务模板首版（IND-002）」标为 `[x]`，但实现文件 `itsm-backend/pkg/seeder/industrial_template.go`、`industrial_template_test.go`、`templates/industrial/`、`cmd/initialize/main.go` 的对应改动均为**未提交**状态（`git ls-files` 确认模板文件未入库），Postgres 生命周期测试在无 `ITSM_INDUSTRIAL_TEST_DSN` 时跳过（`industrial_template_test.go:41-47`）。**不得把本文或 ROADMAP 的陈述当作该能力已发布。**

---

## 1. 行业需求证据矩阵

> 字段全部按规范第 4 条列出。凡资料未提供即写「未提供」，不以行业常识填充。所有条目均为 **E0（未经验证的产品假设）**。

| ID | 行业 | 企业类型 | 需求来源 | 原始资料 URL | 发布时间 | 原始业务问题 | 当前解决方式 | 现有系统 | 受影响岗位 | 业务损失 | 需求频率 | 决策人 | 预算归属 | 采购可能性 | CloudMesh 能力映射 | 验证状态 |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| L-01 | 物流仓储 | 第三方物流/自动化仓库 | 本次规范 §6 | 未提供 | 2026-11-29 | WMS 接口异常导致出库任务受阻 | 未提供 | WMS/WCS/TMS/RCS/ERP（规范描述，未核实） | 仓库作业、运维 | 未提供 | 未提供 | 未提供 | 未提供 | 未提供 | Alert ingest → Incident/Ticket → SLA → 通知 | E0／未验证 |
| L-02 | 物流仓储 | 自动化仓库 | 本次规范 §6 | 未提供 | 2026-11-29 | 告警分散、重复告警难聚合 | 未提供 | 监控系统（未核实） | 运维值班 | 未提供 | 未提供 | 未提供 | 未提供 | 未提供 | `StandardAlert` + `ConnectorInboundDedup` | E0／未验证 |
| L-03 | 物流仓储 | 自动化仓库设备厂商 | 本次规范 §6 | 未提供 | 2026-11-29 | 系统/设备依赖不清，影响面难判断 | 未提供 | 未提供 | 运维、业务主管 | 未提供 | 未提供 | 未提供 | 未提供 | 未提供 | `CIRelationship` 13 类关系 + 影响分析 | E0／未验证 |
| L-04 | 物流仓储 | 第三方物流 | 本次规范 §6 | 未提供 | 2026-11-29 | 跨团队派工与业务恢复确认无闭环 | 未提供 | 未提供 | 跨团队运维、业务人员 | 未提供 | 未提供 | 未提供 | 未提供 | 未提供 | 工单分派 + SLA + 状态机 | E0／未验证 |
| L-05 | 物流仓储 | WMS/WCS 软件服务商 | 本次规范 §6 | 未提供 | 2026-11-29 | 缺运营服务报表与故障复盘 | 未提供 | 未提供 | 运营管理者 | 未提供 | 未提供 | 未提供 | 未提供 | 未提供 | Reports/Analytics + RCA | E0／未验证 |
| I-01 | 工业制造 | 硬质合金/轨交/工程机械厂商 | 本次规范 §7 | 未提供 | 2026-11-29 | 客户设备报修入口分散、服务期限难核验 | 电话/邮件（规范描述，未核实） | 未提供 | 客户、售后内勤 | 未提供 | 未提供 | 未提供 | 未提供 | 未提供 | `ServiceCustomer`/`CustomerBranch`/`SupportContract` + email intake | E0／未验证 |
| I-02 | 工业制造 | 工业机器人/自动化设备厂商 | 本次规范 §7 | 未提供 | 2026-11-29 | 设备型号/序列号与服务履历不关联 | 未提供 | 未提供 | 售后工程师 | 未提供 | 未提供 | 未提供 | 未提供 | 未提供 | `ConfigurationItem.serial_number/model` + `Asset.ci_id` | E0／未验证 |
| I-03 | 工业制造 | 工业设备维修服务商 | 本次规范 §7 | 未提供 | 2026-11-29 | 现场维修过程、照片、备件消耗无统一记录 | 未提供 | 未提供 | 售后工程师 | 未提供 | 未提供 | 未提供 | 未提供 | 未提供 | `TicketAttachment` + 工单自定义字段 | E0／未验证 |
| I-04 | 工业制造 | 机械加工设备厂商 | 本次规范 §7 | 未提供 | 2026-11-29 | 客户验收与返修缺少明确责任边界 | 未提供 | 未提供 | 客户、售后经理 | 未提供 | 未提供 | 未提供 | 未提供 | 未提供 | Ticket 状态机 + BPMN（需新增验收语义） | E0／未验证 |
| I-05 | 工业制造 | 工业设备售后服务商 | 本次规范 §7 | 未提供 | 2026-11-29 | 缺故障知识库与售后服务报表 | 未提供 | 未提供 | 售后管理者 | 未提供 | 未提供 | 未提供 | 未提供 | 未提供 | Knowledge/RAG + Reports | E0／未验证 |

**证据等级跃迁条件**：L-01/I-01 需至少 3 家目标企业访谈纪要或真实需求文档方可升 E2；付费 PoC 或采购记录方可升 E3。当前无一条满足。

---

## 2. 当前产品能力矩阵

### 2.1 平台能力域（文档口径 + 代码复核）

| 能力域 | 契约文档口径 | 对两个行业 MVP 的可用性 | 关键源码依据 |
|---|---|---|---|
| 工单/事件 | GA 候选 | **可直接复用**，含状态机、TicketType 动态字段、流程绑定 | `ent/schema/ticket.go:26-108`、`ticket_type.go:16-52`、`common/constants.go:49-54,170-179` |
| CMDB | GA 核心 + Pilot 发现 | **可复用**，CI/类型/关系/拓扑/影响分析；已有 8 个通用 CI 类型，`WMS/WCS/设备` 类型缺 | `ent/schema/configurationitem.go`、`ci_relationship.go`、`pkg/seeder/manifest_definitions.go:156-166` |
| SLA | GA 候选 | **可复用**，多态 `sla_states` 覆盖 ticket/incident/problem/service_request；CI 维度未绑定 | `ent/schema/sla_state.go:23-49`、`sladefinition.go` |
| 通知/连接器 | 通知 GA / 连接器 Pilot | **可复用**，webhook/email/Feishu/WeCom/DingTalk；入站告警已有 ingest 端点 | `router/alert_routes.go:12`、`connector/alert/contract.go:24-42` |
| 知识/RAG | Pilot | **可复用（基础）**，设备维度筛选缺 | `knowledge_routes.go`、`KnowledgeArticle` |
| AI | Pilot | **可复用（基础）**，分诊/摘要/RCA/RAG；输入多为工单文本，非设备/合同 | `ai_routes.go:14-57`、`internal/services/triage_service.go:104-371` |
| BPMN/审批 | Pilot | **可复用但需签字闭环**；跨域实例级 E2E 已有脚本，人工签字栏为空 | `itsm-commercial-capability-contract.md:33` |
| 报表/运营 | Pilot | **可复用（通用维度）**，缺站点/设备/WMS 维度 | `handlers/analytics/handler.go:75-81`、`reports/` 13 页 |
| 初始化/基线 | Partial | **可复用骨架**，lease/fencing/校验和已有；行业模板安装尚未提交 | `internal/initialization/engine.go:47-52,161-223` |
| RBAC/多租户/审计 | GA 候选 | **可直接复用**，勿另建权限体系 | `middleware/tenant.go`、`middleware/rbac.go`、`ent/schema/auditlog.go` |

`docs/product/current-state.md:131` 对行业方案的判定仍为 **Missing（产品化）/ Hypothesis（需求）**：无行业包、无行业模板、无客户验证。该判定对**已提交代码**成立；未提交的工业模板 WIP 不改变这一事实。

### 2.2 候选领域模型盘点

Ent schema 现有约 143 个实体。候选概念对照如下（"领域概念"不等于必须建表）：

| 候选概念 | 状态 | 复用载体 / 缺口 |
|---|---|---|
| Customer | EXISTS（异名） | `ServiceCustomer`（`service_customer.go:15-36`） |
| Site / Location | ABSENT（仅字段） | CI/Asset 的 `location` 文本；无站点实体与层级 |
| Equipment | ABSENT（用 CI/Asset 表达） | `configurationitem.go:50-61`（序列号/型号/厂商）、`asset.go:43-76`（`ci_id`、保修/支持到期） |
| ConfigurationItem | EXISTS | `configurationitem.go`，含租户、状态、生命周期、关系边 |
| Application | EXISTS | `application.go`，但 `type` 仅 web/mobile/backend/desktop，无 WMS/WCS 语义 |
| ServiceContract | EXISTS（两种） | `SupportContract`（客户/网点/有效期）与 `Contract`（供应商合同）；均无设备覆盖范围与 SLA 引用 |
| Incident / Ticket | EXISTS | `incident.go`、`ticket.go` |
| WorkOrder | **ABSENT**（无实体/路由/handler） | 不应新增；用 `Ticket + TicketType + 动态字段` 承载维修工单 |
| Engineer | ABSENT（部分） | `EngineerSkill`（技能/负载/在岗）+ `User`；无现场拜访概念 |
| ServiceRecord / InspectionPlan / MaintenancePlan / AcceptanceRecord | **ABSENT** | 服务履历用 CI→工单反查（当前也只有工单→CI，`ticket_routes.go:121-128`）；验收/计划无实体 |

**统一资源事实/状态/审批/审计的落点**： CI 作统一资源事实、`Ticket` 状态机作统一业务状态、BPMN + `TicketApproval` 作统一审批、`AuditLog` + `ProcessAuditLog` 作统一审计。不新增平行状态机。

### 2.3 开放 PR 的影响

开放 PR #155（ResetPassword 角色层级守卫）、#154（审批组引用守卫）、#153（空审批组引用拦截）均为 V3.0 权限/审批链 P0 安全修复。按规范第 11 条，P0 优先于行业新功能；本轮分析不触碰这些文件，行业开发不应在这些 PR 合入前并行改动相同权限路径。

---

## 3. 行业需求 → 产品能力映射

分类遵循规范第 5 条：REUSE / CONFIGURE / EXTEND / INTEGRATE / BUILD / REJECT。

| 需求 | 客户场景与角色 | 现有能力 | 缺失能力 | 分类 | 现有代码模块 | 测试/验收口径 |
|---|---|---|---|---|---|---|
| L-01 异常事件接入 | WMS 接口异常；运维值班 | `POST /alerts/sources/:source/ingest`、`StandardAlert` | 告警不生成事件/工单；无聚合 | **EXTEND + INTEGRATE** | `connector/alert/`、`router/alert_routes.go` | 一次 WMS 告警 → 一条 Incident + 一条 Ticket，重复事件不重复建单 |
| L-02 去重聚合 | 监控洪泛；运维 | `ConnectorInboundDedup`（生产验证）、`(tenant,source,external_alert_id)` 唯一键 | 去重器未接入告警链路；无窗口聚合 | **EXTEND** | `connector/inbound_dedup.go:49-166`、`ent/schema/alert.go:38-41` | 同事件重投 3 次只建一单；不同事件不误合并 |
| L-03 依赖/影响识别 | 仓库停机评估；业务主管 | 13 类 CI 关系、CI 影响分析 | WMS/WCS/设备类型与仓库层级未配置 | **CONFIGURE + EXTEND** | `ci_relationship.go`、`handlers/cmdb/production_service.go:841-877` | 告警关联仓库/WMS/数据库 CI，影响面可展示 |
| L-04 派工与恢复确认 | 跨团队协同；值班经理/业务人员 | 分派规则、轮询、SLA、工单状态机 | 无"业务恢复确认"语义与角色 | **EXTEND** | `ticket_assignment_rule_service.go:295-330`、`ticket_routes.go` | 工程师处置后须业务角色确认才允许关闭 |
| L-05 复盘与报表 | 运营改进；管理者 | RCA、Reports/Analytics、导出 | 缺物流维度与故障复盘载体 | **CONFIGURE + EXTEND** | `root_cause_analysis.go`、`reports/` | 按仓库/设备/时间生成报表口径一致 |
| I-01 报修入口 | 客户报修；售后内勤 | `ServiceCustomer`/`CustomerBranch`/`SupportContract`、邮件解析 | 邮件解析产出 Incident 且 `Category` 写死 `network`；无公开报修入口 | **EXTEND + INTEGRATE** | `handlers/email_intake/orchestrator.go:187,316` | 邮件 → 维修类型工单，按合同/期限匹配，越租户拒绝 |
| I-02 设备身份 | 设备建档；售后工程师 | CI 序列号/型号、Asset `ci_id`、租户唯一约束 | 无设备类型模板；客户设备编号策略未定 | **CONFIGURE** | `configurationitem.go:50-61,213,223` | 扫码/编号可定位唯一设备且在授权范围内 |
| I-03 维修过程 | 现场维修；工程师 | `TicketAttachment`、工单自定义字段 | 备件消耗无数据来源；无现场拜访字段 | **EXTEND（备件暂缓）** | `ticket_attachment.go:15-45`、`ticket_type.go:31` | 照片/故障原因入工单；备件仅作自由文本，不建库存 |
| I-04 客户验收 | 验收；客户/售后经理 | Ticket 状态机、BPMN 任务 | 无验收实体/角色判定；`workflow/accept` 是工程师接单不是客户验收 | **EXTEND** | `ticket_routes.go:244-252`、`templates/industrial/maintenance.bpmn`（WIP） | 验收角色确认后关闭；未验收关闭被拒 |
| I-05 履历/知识/报表 | 服务质量；售后管理者 | Knowledge/RAG、Reports | 无 CI→工单履历入口；知识无设备维度 | **EXTEND** | `knowledge_routes.go`、`reports/` | 按设备序列号查完整服务履历与报表 |

---

## 4. 物流行业 MVP 缺口

MVP 场景（规范 §6）：WMS 接口异常 → 接收异常事件 → 关联仓库/WMS/数据库/设备 → 生成工单 → 通知 → 业务确认出库恢复 → 关闭 → 复盘/报表。

| 环节 | 状态 | 缺口与最小动作 |
|---|---|---|
| 仓库与站点档案 | PARTIAL | 无 Site 实体；用 CI 类型 `warehouse/site` + CIRelationship 表达，不建实体 |
| 物流业务系统档案 | ABSENT | 默认种子仅 8 个通用 CI 类型；需配置 `wms/wcs/tms/rcs/erp` CI 类型（CONFIGURE） |
| 自动化设备档案与依赖 | PARTIAL | CI/Asset + 13 类关系已有，缺仓储设备类型与仓库归属关系（CONFIGURE） |
| 异常事件接入 | PARTIAL | ingest 端点已有，但**不产生 Incident/Ticket**（核心断点） |
| 去重与聚合 | PARTIAL | 唯一键去重已有；`ConnectorInboundDedup` 未接入告警；时间窗聚合缺 |
| 业务影响识别 | PARTIAL | CI 影响分析已有；无 CI→业务服务→工单链路（`ServiceCatalog` 是服务请求目录，与事件无关联） |
| 事件与工单关联 | **ABSENT** | `Incident` 无 Ticket 边（`incident.go:169-193`），仅 `convert-to-problem`（`incident_routes.go:26`）；需新增转换契约 |
| 跨团队派工 | PARTIAL | 规则/轮询/技能负载已有；`load_balance` 是注释桩；无显式跨团队交接 |
| SLA 跟踪 | EXISTS | 多态 SLA 已覆盖 incident/ticket；需绑定物流优先级口径 |
| 处理过程记录 | EXISTS | 工单评论/附件/工作流记录已有 |
| 业务恢复确认 | **ABSENT** | 无任何"业务确认"步骤或角色；需经 TicketType + BPMN 验收任务实现，不建新实体 |
| 故障复盘 | PARTIAL | `RootCauseAnalysis` 绑定 Ticket 而非 Incident；`ChangePIR` 仅变更域 |
| 运营服务报表 | PARTIAL | 通用报表/导出已有，缺仓库/设备/WMS 维度与口径定义 |

**最小闭环判定**：还缺 3 个必需件——①告警→事件/工单转换；②事件→工单关联；③业务恢复确认。其余为配置或增强。

---

## 5. 工业设备售后 MVP 缺口

MVP 场景（规范 §7）：扫码报修 → 识别设备/客户/合同/服务期限 → 创建维修工单 → 指派工程师 → 记录维修与备件 → 客户验收 → 生成服务履历。

| 环节 | 状态 | 缺口与最小动作 |
|---|---|---|
| 客户及分支机构 | PARTIAL | `ServiceCustomer`/`CustomerBranch` 已有；无厂区/车间层级与地址语义 |
| 工厂与设备站点 | ABSENT | 无 Site；用 CI 层级表达 |
| 产品型号与序列号 | PARTIAL | CI/Asset 字段齐备；客户设备编号保存策略未定 |
| 设备安装档案 | PARTIAL | CI 关系可表达；无安装日期/服务站点专属字段 |
| 维保合同 | PARTIAL | `SupportContract` 有客户/网点/有效期；**无设备覆盖范围、无 SLA 引用**（`support_contract.go:14-36`） |
| 二维码报修 | ABSENT | 全仓无 QR 生成/扫描；公开路由组仅认证/健康（`router.go:368-406`），无匿名报修入口 |
| 邮件报修 | PARTIAL | 解析与合同匹配已有，但产出 Incident 且 `Category="network"`（`orchestrator.go:316`）；需改为维修 TicketType |
| 故障登记与派工 | PARTIAL | 工单创建、分派、技能负载已有；工单创建 DTO 无设备关联字段，需在同事务写入 |
| 现场维修与照片 | PARTIAL | 附件已有；无现场拜访实体，用自定义字段 |
| 备件使用记录 | ABSENT | 无备件/库存实体与写入方；**先按自由文本记录，不建库存**（无数据源证据） |
| 客户验收 | ABSENT | 无验收实体/角色；`workflow/accept` 语义是工程师接单；WIP BPMN 已加验收任务但未提交 |
| 设备服务履历 | ABSENT | 只有工单→CI 反查（`ticket_routes.go:121-128`），无 CI→工单履历入口 |
| 巡检与保养 | ABSENT（文档级） | 仅 `industry-verticals-analysis:52`、`production-readiness-industry-blueprint:63` 提及；无计划实体/消费者 |
| 故障知识库与报表 | PARTIAL | 基础已有，缺设备维度与售后口径 |

**最小闭环判定**：还缺 4 个必需件——①设备↔工单双向关联；②邮件/扫码入口产出维修工单；③客户验收语义；④CI→工单履历。QR 与备件库存属可延后项（QR 需公开入口与安全评审；备件无数据源）。

---

## 6. 可复用模块清单

| 模块 | 复用点 | 代码依据 |
|---|---|---|
| 工单与 TicketType | 统一工单、动态表单、流程键、SLA 开关、权限配置 | `ent/schema/ticket.go`、`ticket_type.go:16-52` |
| 事件与状态机 | incident/ticket 状态转换与 409 语义 | `common/constants.go:49-54,120-128,170-179` |
| CMDB/CI 与关系 | 设备/系统建模、13 类依赖、拓扑、影响分析 | `configurationitem.go`、`ci_relationship.go:12-105`、`production_service.go:841-877` |
| 告警接入与去重 | `StandardAlert` 规范化、签名校验、唯一键去重 | `connector/alert/contract.go:24-42,47-75`、`alert.go:38-41`、`connector/inbound_dedup.go:49-166` |
| 告警→事件先例 | 云监控告警提升为 Incident 的现有桥接 | `handlers/cloudsignal/incident_bridge.go:51,118-166` |
| 分派与值班 | 规则/轮询/技能负载、Team、OnCall | `ticket_assignment_rule_service.go:295-330`、`engineer_skill.go`、`on_call_schedule.go` |
| SLA | 多态绑定、暂停/恢复、违规与预警 | `sla_state.go`、`sladefinition.go`、`sla_routes.go` |
| 通知与连接器 | 多渠道投递、幂等、审计、入站回调去重 | `notification/`、`connector/`、`handlers/email_intake/` |
| 附件与评论 | 维修照片、处理过程留痕 | `ticket_attachment.go`、`ticket_comment.go` |
| 知识/RAG、AI | 案例检索、分诊、摘要、RCA（需业务化输入） | `knowledge_routes.go`、`ai_routes.go:14-57` |
| 报表/导出 | 通用指标与 CSV/Excel | `handlers/analytics/handler.go:75-81`、`reports/` |
| 初始化引擎与租户安装 | lease/fencing/校验和、租户安装账本 | `internal/initialization/engine.go`、`tenant_installation.go:21-64` |
| RBAC/租户/审计 | 权限码、租户谓词、审计链 | `middleware/rbac.go`、`middleware/tenant.go`、`auditlog.go` |

---

## 7. 需要完善的模块清单（按优先级）

| 优先级 | 模块 | 完善内容 | 分类 |
|---|---|---|---|
| P0-1 | `connector/alert` → `incident`/`ticket` | 告警转事件/工单契约、幂等、租户校验；复用 `ConnectorInboundDedup` | EXTEND |
| P0-2 | `incident` ↔ `ticket` | 建立事件到工单的关联与转换（现仅 convert-to-problem） | EXTEND |
| P0-3 | 权限/审批链开放 PR #153/#154/#155 | 先合入 P0 安全修复，避免行业改动叠加权限路径 | FIX（他人在途） |
| P1-1 | 恢复/验收语义 | 用 TicketType + BPMN 任务表达"业务恢复确认"与"客户验收"，含角色与未验收拦截 | EXTEND |
| P1-2 | 邮件报修 | `email_intake` 产出维修 TicketType 工单，替换写死 `Category="network"` | EXTEND |
| P1-3 | CI↔工单双向关联 | 工单创建事务内写设备关联；补 CI→工单履历查询 | EXTEND |
| P1-4 | 行业配置资产 | `warehouse/site/wms/wcs/设备` 等 CI 类型、维修 TicketType、表单、角色、SLA、通知模板（CONFIGURE） | CONFIGURE |
| P1-5 | 工业模板 WIP 收口 | 将未提交模板走评审、补齐 Postgres 生命周期测试与定制保护验证，再决定合入；当前 ROADMAP 口径已领先代码 | VERIFY |
| P2-1 | 报表维度 | 仓库/站点/设备/WMS 维度与口径定义，业务价值指标先定义再实现 | EXTEND |
| P2-2 | 知识设备维度 | 故障案例按设备型号/序列号匹配与降级 | EXTEND |
| P2-3 | 去重聚合 | 时间窗聚合、告警组语义（现仅精确去重） | EXTEND |
| P2-4 | QR 报修 | 公开入口 + 安全/越权评审后设计，不先行开发 | BUILD（待评审） |

---

## 8. 暂不开发的功能清单

**REJECT（偏离定位，不应开发）**

- 另建一套物流工单系统或独立报修系统——必须复用 Ticket/Incident。
- 重新开发 WMS/WCS/TMS/RCS/ERP、MES/ERP/EAM 的专业能力。
- 新增 `WorkOrder` 实体与平行状态机；用 `Ticket + TicketType` 表达维修工单。
- 新增 `AcceptanceRecord`/`MaintenancePlan`/`InspectionPlan` 实体，除非先有真实客户数据来源与审批。
- 为展示 AI 新增独立聊天页面；AI 必须嵌入报修/处置/复盘流程。
- 为两个行业各建独立代码分支或微服务；差异用模板配置表达。
- 机床联网、PLC 接入（规范 §7 明确首期不要求）。

**DEFER（证据不足或依赖未就绪，先验证）**

- QR 报修：E0 且需公开入口安全评审。
- 备件库存管理：全仓无库存实体与生产写入方，先用工单文本记录。
- 巡检/保养计划：仅文档级提及，无数据源与验收口径。
- 行业通知模板/报表模板实体：现有系统配置与报表页可先承载。
- 行业收入百分比承诺：无客户真实基线，禁止承诺。

---

## 9. 商业化研发 Backlog

排序因素按规范 §11：证据等级、严重度、频率、付费价值、跨行业复用、适配度、开发/交付成本、外部依赖、风险。因所有需求均为 E0，**频率与付费价值标记为"待验证"**，不得虚构排序依据。

| ID | 任务 | 分类 | 证据 | 优先级 | 选择理由 | 退出条件 |
|---|---|---|---|---|---|---|
| BL-01 | 告警→事件/工单闭环（含幂等去重、CI 关联） | EXTEND+INTEGRATE | E0（规范 L-01/L-02） | **P1（本轮已落地代码）** | 两个行业共用同一断点；复用度最高；无新实体；可在现有栈演示 | 单测/路由测试已通过；端到端演示脚本已提供但**未执行**，见 §10 |
| BL-02 | 业务恢复确认与事件关闭 | EXTEND | E0（L-04） | **P1（本轮已落地代码）** | BL-01 的下游闭环，物流 MVP 最后一环 | 单测 6 例通过；端到端演示脚本已扩展但**未执行** |
| BL-03 | 邮件报修→维修工单 + 合同期限校验 | EXTEND | E0（I-01） | **P1（本轮已落地代码）** | 复用 email intake，改动集中在产出类型 | 单测 11 例通过；端到端演示脚本已提供但**未执行** |
| BL-04 | 设备↔工单双向关联与服务履历 | EXTEND | E0（I-02） | P1 | 复用 CI，无新实体 | CI→工单履历可查、关联事务一致 |
| BL-05 | 客户验收语义（TicketType+BPMN） | EXTEND | E0（I-04） | P1 | 依赖 BL-03/04 | 验收角色与未验收拦截回归 |
| BL-06 | 物流/工业 CI 类型与表单/角色配置包 | CONFIGURE | E0 | P1 | 不写行业代码分支 | 幂等安装、升级保留定制、双租户隔离 |
| BL-07 | 工业模板 WIP 评审与测试收口 | VERIFY | 代码 WIP | P1（前置） | 文档已领先代码，须先消除事实漂移 | 提交入库 + DSN 生命周期测试通过 |
| BL-08 | 报表维度与指标口径 | EXTEND | E0 | P2 | 依赖 BL-01~05 的业务数据 | 口径定义文档 + 验收签字 |
| BL-09 | 客户访谈与需求证据升级 | RESEARCH | — | **P0（并行非主线）** | 无 E1+ 证据不得承诺收益 | ≥3 家访谈纪要，需求升 E2 |
| BL-10 | QR 报修 / 备件 / 巡检计划 | BUILD | E0 | DEFER | 无数据源、无验收口径 | 证据升级后重新评审 |

> 注：开放 PR #153–#155 属 P0 安全修复，由现有会话负责，不并入本 Backlog 的开发项。

---

## 10. 下一轮唯一主要研发任务

**BL-01：打通"外部异常事件 → 事件/工单"闭环，以物流 WMS 接口异常为首个验收场景。**

**范围（只在现有模块内扩展）**

1. 在 `POST /api/v1/alerts/sources/:source/ingest` 之后，按来源配置将 `StandardAlert` 提升为 Incident 并生成关联 Ticket；复用 `handlers/cloudsignal/incident_bridge.go` 的既有桥接形态，不新建模。
2. 接入 `ConnectorInboundDedup` 做时间窗幂等；保留现有 `(tenant, source, external_alert_id)` 唯一键，重投只登记不重复建单。
3. 告警标签映射到已有 CI（仓库/WMS/数据库/设备），关系写入走 `CIRelationship`；不新增 Site/Warehouse 实体。
4. 通知负责人走现有 Notification/Connector；SLA 走多态 `sla_states`。
5. 交付一个可重复运行的演示脚本与隔离演示租户数据。

**明确不做**：新实体、新菜单、新微服务、告警聚合算法、业务恢复确认（BL-02）、工业模板合入（BL-07）、QR/备件/巡检。

**验收条件**

- 单测/路由测试：同一 `external_alert_id` 重投 3 次只生成 1 条 Incident + 1 条 Ticket；不同 ID 不误合并；跨租户事件被拒。
- 集成验证：WMS 异常事件 → 关联 3 类 CI → 生成工单 → 通知发送记录 → SLA 绑定记录，全链路审计可查。
- 演示：隔离租户从事件接入到工单生成可重复演示；输出运行证据文件。
- 回归：现有告警 ingest 契约不破坏；不改动开放 PR #153–#155 涉及的权限/审批链文件。

**实施状态（2026-11-29 本轮）**

- 已落地：`connector/alert/promotion.go`（窄契约）、`connector/alert/handler.go`（提升器接线与响应字段）、`internal/alertpromotion/{promoter,ci_lookup}.go`、`internal/bootstrap/alert_promotion_wiring.go`、`internal/bootstrap/app.go`（1 行调用）。未新增 Ent 实体、路由或微服务。
- 已验证：`go build ./...` 通过；`connector/alert` 3 例、`internal/alertpromotion` 7 例全绿（含真实 SQLite `InboundDedup` 的三次重投与失败释放后重投）。
- 未验证：端到端演示脚本 `scripts/acceptance/alert-to-ticket-acceptance.sh` 未执行——本机 8090 上运行的是旧构建（v1.6.71），本批改动未部署，且没有经过授权的隔离租户与 reporter 账号。不得据此宣称客户可演示或已验收。
- 已知限制：事件创建成功、工单创建失败时重投会新建第二条事件（跨领域服务无共享事务）。该窗口需独立对账任务收口，本轮不扩范围。

**BL-02 实施状态（2026-11-29 本轮）**

- 已落地：`POST /api/v1/incidents/:id/confirm-recovery`，复用 `incident:write` 与既有行级守卫；确认事实（人/时间/说明）写入事件 metadata，经 `ResolveIncident` + `CloseIncident` 权威生命周期关闭事件。新增 `handlers/incident/recovery_handler.go`、`recovery_contract_test.go`，修改 `handlers/incident/service.go`、`router/incident_routes.go`，扩展验收脚本。未新增实体、权限码或微服务。
- 已验证：`handlers/incident` 6 例全绿（成功闭环含 resolution/closure 事件、空说明、缺关联工单、跨租户、非归属人、终态/重复确认）；改动包构建通过。
- 未验证：端到端脚本仍**未执行**（同 BL-01，旧构建、无隔离租户数据）。
- 明确取舍：业务确认**不跨域强关跟进工单**——工单关闭必须走工单域自身的状态机与流程终止，业务角色未必是工单归属人，冒充处理人会绕过行级守卫与审计。因此物流闭环的产品口径是「事件由业务确认关闭，工单由处理流程关闭」，两者通过 `incident.metadata.ticketId` ↔ 工单 `formFields.incident_id` 关联。若客户要求单动作同时关单，需另行评审跨领域系统身份与审计口径。

**BL-03 实施状态（2026-11-30 本轮）**

- 已落地：`EmailIntakePromptVersion` 升 v2，意图词表新增 `repair_request`；`Intent` 写入 canonicalData、可被人工修正，空意图仍走既有事件路径。`Confirm`/`Override` 按意图分流到 `handlers/email_intake/repair_ticket.go`，以窄契约复用 `TicketService.CreateTicket` 产出 `service_request` 维修工单（不新增实体、菜单、权限码或微服务），会话状态 `REPAIR_TICKET_CREATED`，回执带维修工单编号。工单 `formFields` 记录报修来源、会话、客户/分部/合同与置信度。
- 合同校验：确认时按 `(tenant, contract)` 重新查询 `SupportContract`，校验客户/分部归属、状态与有效期；跨租户直接拒绝。人工 Override 仍校验租户与归属，仅跳过有效期，并记录 `contract_override_by/reason`。未注入工单服务、合同无效或建单失败时 fail-closed，不改会话状态、允许重试。
- 已验证：`handlers/email_intake`、`internal/layering`、`internal/bootstrap`、`router` 等改动包构建与回归全绿（新增 11 例覆盖抽取、合同有效/过期/未生效/停用/跨租户、审计覆盖、幂等重投、缺注入、建单失败恢复）。
- 未验证：端到端脚本 `scripts/acceptance/email-repair-acceptance.sh` **未执行**（本机后端为旧构建，且无真实报修会话、授权租户与工单 ID）。QR 报修入口、备件、巡检（BL-10）与客户验收语义（BL-05）仍不在本轮。

**每日研发自检（规范 §13）**

1. 行业/问题：物流仓储，WMS 接口异常阻断出库且告警不生成工单。
2. 来源/等级：规范 §6，E0（无客户证据）。
3. 复用：告警 ingest、去重、CI 关系、Incident/Ticket、SLA、通知、审计——全部复用为主。
4. 流程改善：异常发现到派工的断链被接通，减少人工转录。
5. 真实演示：可，隔离租户 + 可重复脚本。
6. 客户验收条件：仅内部可验证；客户验收清单需 BL-09 访谈后定义。
7. 商业化交付：提高复用底座的可交付性，不直接形成收入。
8. 过度开发检查：无新实体/菜单/微服务，未做无证据的重型功能。

---

## 附：本轮未做的事

- 未修改任何代码、路由、Ent schema、迁移或基线。
- 未更新 `ROADMAP.md` / `CHANGELOG.md` / 成熟度表（本文为分析产物，需人工评审后再决定是否回填）。
- 未合入或触碰开放 PR #153–#155，未触碰并行会话的工业模板 WIP 文件。
- 未承诺任何收益百分比；无客户真实基线。
