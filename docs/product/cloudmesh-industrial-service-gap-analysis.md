# CloudMesh 工业服务管理 IND-001 现状与差距

盘点日期为 2026-11-29。源码基线为本地工作区，HEAD 为 `9f4718dbd`，工作区含既有修改。市场证据编号沿用《CloudMesh 工业服务管理 — 市场需求转产品开发任务 V1.0》。E01–E06 为附件引用的行业信号，E07 为待核实的采购线索。客户流程、采购意向和预算仍待 IND-011 验证。

## P0 复用与缺口

| 任务与证据 | 已接线能力及源码依据 | 工业场景的验收缺口 |
|---|---|---|
| IND-002 / PR-01、PR-02 / E01、E02、E05、E07 | `pkg/seeder/production_engine.go` 通过 `internal/initialization/engine.go` 应用并复核基线。已有组件清单校验和、租户工单类型补齐测试。Ent `TicketType` 支持租户级编码、动态字段、流程键和 SLA 配置。管理入口为 `/api/v1/ticket-types` 与 `/tickets/types`。 | 增加显式选择的工业模板和版本记录，定义设备 CI、维修类型、表单、角色权限及流程绑定，验证升级保留租户定制和停用策略。 |
| IND-003 / PR-01 / E01、E02、E03、E05 | `/api/v1/cmdb/cis` → `CMDBHandler` → `cmdb.Service` → `ProductionService` → CI 服务。CMDB 页面为 `/cmdb/cis`。`ConfigurationItem` 已有型号、供应商、序列号、位置、自定义属性、租户和版本。另有 `Asset` 台账，可通过 `ci_id` 关联，资产路由由 `handlers/asset` 注册。 | 以 CI 作为维修对象，定义客户站点与厂区/车间归属和可引用权限。CI 的 `ci_number` 是系统分配的全局唯一编号，序列号已有租户级唯一约束。若需沿用客户设备编号，先确定保存字段及同租户查重规则。 |
| IND-004 / PR-02 / E02、E07 | 已有 `/cmdb/cis/[id]`、`/tickets/create`、受保护的 CI 详情与工单创建接口。Ent 已有工单与 CI 的关联，工单侧有 `GET /api/v1/tickets/:id/configuration-items`。 | 统一扫码目标与登录后跳转。工单创建 DTO 没有设备关联字段，需确认关联写入在同一事务完成，并验证失效设备、越权读取和重复提交。 |
| IND-005 / PR-02 / E02、E07 | `POST /api/v1/tickets` → `ticket.Handler.CreateTicket` → `ticket.Service.Create` → 工单仓储。复用 `Ticket`、`TicketType`、附件和工单详情。现有路由提供分派、关闭及工单流转操作。 | 工业类型需要故障现象、维修记录与验收结果，以及后端可执行的状态表和权限校验。验收前关闭、退回重修及取消需要独立回归。 |
| IND-006 / PR-03 / E01、E02、E04、E07 | `router.go` → `EmailIntakeHandler.RegisterRoutes` → 客户、网点和服务合同 handler/service。入口为 `/api/v1/email-intake/{customers,branches,support-contracts}`，对应 `/customers`、`/support-contracts`。`ServiceCustomer`、`CustomerBranch`、`SupportContract` 已记录租户、客户归属和有效期，邮件解析器已有有效合同、网点及跨租户拒绝测试。 | 将网点语义与工业站点对齐。合同需补设备覆盖范围和 SLA 引用，客户侧需按授权范围读取。核对期限与覆盖时分别给出提示。 |
| IND-007 / PR-02、PR-03 / E02、E07 | 工单路由已提供 `assign`、`workflow/accept`、`workflow/forward` 和关闭操作。SLA 定义注册在 `router/sla_routes.go`，`Ticket` 已有首次响应、解决和关闭时刻。 | 当前工单领取动作与维修完工验收对应不同业务事件。需定义验收角色、退回权限、审计、重试幂等与 SLA 计时规则。 |
| IND-008 / PR-01、PR-02 / E01、E02、E03、E05、E07 | 已有 `/tickets` 列表、工单视图、CI 详情及 CI 变更历史，工单查询 CI 时使用同租户谓词。 | 补工业维修列表和按 CI 反查维修履历的分页入口，统一客户、站点、设备及状态筛选。 |
| IND-009 / PR-04 / E02、E05 | 有工单、SLA 报表页面和工单导出路由。工单提供 `created_at`、`first_response_at`、`resolved_at` 及 SLA 字段。 | 先明确定义积压快照、响应和恢复时间差、达标率分母以及未完成记录处理，再共享站点、设备、时间筛选与导出口径。 |
| IND-010 / PR-01–04 / E01–E05、E07 | 仓库有 CMDB 路由分页、工单关系租户隔离、合同解析和报表目录测试可复用。 | 依赖工业模板与业务闭环。需用隔离演示租户走通建档至报表，验证权限、重试、审计及恢复，保留运行结果。 |
| IND-011 / PR-01–04 / E01–E07 | 现有源码可支持准备访谈提纲与 PoC 验收脚本。 | 企业访谈和试点授权需要真实客户反馈，目前待验证。 |

迁移盘点涵盖 `20260610_cmdb_tenant_id_backfill.sql`、`20260614_ci_relationship_tenant_id.sql`、`20260824_email_intake_poc.sql`、`20261028_rls_core_tables.sql` 和 `20261119_ci_owner_fk_and_certification.sql`。客户和合同模型以 Ent schema 为证据，目标部署中这三张表的实际建表路径及版本覆盖仍需在 IND-006 用隔离 PostgreSQL 核实。

PR-05 可复用 `router/knowledge_routes.go`、知识库页面、`KnowledgeArticle` 和 `KnowledgeArticleVersion`，设备维度筛选与引用降级留待 IND-013。PR-06、PR-07 和 PR-08 分别由 IND-012、IND-014 和 IND-015 的访谈及只读接入条件驱动。

## IND-002 候选实施范围

- 从 `pkg/seeder/production_engine.go`、`pkg/seeder/baseline_creator.go` 和 `internal/initialization/engine.go` 核定租户级选择、组件依赖和安装入口。复用现有初始化与运行记录。
- 将首版模板声明为四类配置：设备 CI 类型、维修 TicketType 及动态表单、角色权限、工作流绑定。以稳定编码识别模板资产，并用已有版本和校验机制追踪变更。
- 测试空库安装、已有租户选择安装、重复执行、版本升级、同编码租户自定义、停用和其他租户隔离。停用应保留业务记录和历史流程引用。
- 最先确认设备编号策略、工单验收的流程绑定以及模板的显式启用方式。这三个决定分别影响 IND-003 的索引、IND-005 的状态约束及存量租户兼容性。

## 盘点验证

在 `itsm-backend` 运行以下命令，三个包均通过。路由测试覆盖 CMDB 分页、工单关系租户范围及报表目录，另有合同解析和基线补齐测试。工业端到端验收留待 IND-010。

```sh
go test ./router ./handlers/email_intake ./pkg/seeder -run 'Test(CMDBListRoutesEnvelopeAndPagination|TicketRelationsRoutesTenantScope|ReportsCatalog|Resolver_|ComponentChecksumCoversInCodeManifests|SeedTicketTypesReconcilesPartialSet)'
```

## IND-002 源码评审结论

**建议通过实施范围评审。** 首版按租户显式安装，使用现有初始化引擎的运行记录、租约、fencing token 和事务。工业模板采用独立版本与清单校验和。现有 `ProductionInitializers` 会参与系统启动与默认租户开通，工业组件应由独立组装入口显式选择。首版候选入口为受控运维命令，由命令执行器提供审计身份并验证目标租户及基础能力。

| 决策 | 实施与验收 |
|---|---|
| 配置所有权 | 首装记录创建对象及其基线指纹。遇到已有同标识对象时保持原值并报告冲突，避免后续升级或停用误改租户配置。CI 类型当前按租户和名称唯一，所有权记录应保存实际对象 ID，以支持租户改名。 |
| 版本升级 | 按已安装版本及对象基线指纹决定变更。升级只替换与前版基线一致的模板配置，保留租户修改并报告跳过项。失败回滚配置与版本记录，重复或并发执行保持一致。 |
| 维修角色 | 配置维修工程师和验收角色候选权限。安装时只创建角色配置，用户授权由租户管理员显式完成。 |
| 流程绑定 | 复用 `TicketType.workflowDefinitionKey`。生产调用链为 `POST /api/v1/tickets` → `ticket.Handler.CreateTicket` → `ticket.Service.Create` → 生产工单服务与事务 outbox。验收需经真实路由确认创建后选中租户内流程。工单创建允许显式流程覆盖，关闭另有领域入口，维修验收强制约束在 IND-005/007 覆盖这些生产入口。 |
| 停用与恢复 | 停止新业务使用模板持有的入口。保留工单、已运行流程实例及其历史引用；租户自定义配置保留。验证重复停用与再次启用可恢复使用。 |
| 发布验证 | 在隔离 PostgreSQL 场景覆盖安装、失败回滚、并发重试、升级保留定制、停用复启及双租户隔离。再用已安装模板通过生产接口创建维修类型工单，验证动态字段和流程启动记录。 |

## IND-002 运维说明

完成目标租户的平台基线初始化后，从 `itsm-backend` 目录执行。将示例中的租户 ID、操作人和发布版本替换为本次实际值。

```sh
go run ./cmd/initialize -action install-industrial -target-tenant-id 123 -requested-by operator@example.com -release-version v1.6.60
go run ./cmd/initialize -action disable-industrial -target-tenant-id 123 -requested-by operator@example.com -release-version v1.6.60
```

- 首版安装工业设备 CI 类型、工业设备维修工单类型、故障现象必填与设备编号选填字段、维修和验收角色以及 BPMN 流程。租户管理员为指定人员分别分配维修与验收角色后，再开始处理业务。
- 重复运行安装命令保持幂等。未来发布可通过同一命令升级表单，已定制的工单类型会使该次变更报告冲突并保留原值。首版版本迁移覆盖工单表单，CI、角色和 BPMN 的变更需随对应模板版本定义迁移规则。
- 停用将维修工单类型设为不可用于新建。历史工单、运行中的流程、角色与 CI 类型保留。再次执行安装命令可恢复模板入口。已定制的工单类型需由租户管理员处理冲突。
- CLI 输出运行 ID，初始化账本保存目标租户、运行状态、版本、校验和与配置指纹。首装发现同名或同编码配置会回滚，安装失败时可根据错误处理冲突后重试。
- 首版设备编号为表单文本。设备关系及工单关闭前的强制验收分别由 IND-003/004 和 IND-005/007 承接。
