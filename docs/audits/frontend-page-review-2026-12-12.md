# 前端逐页体验检查表 · 2026-12-12

从主应用目录枚举 165 个入口，其中 22 个为跳转入口。动态参数沿用 Next.js 文件名。覆盖标记按已执行的证据填写，尚未在登录后的 Docker 环境逐页验收。

## 按业务流程梳理

入口数含跳转页，按一级路径归类。下表列出联动检查重点，未注明已测的步骤仍需验收。

| 业务流程 | 入口数 | 一级路径 | 核对重点 |
|---|---:|---|---|
| 服务申请与履约 | 10 | /service-catalog、/service-requests、/my-requests | 服务详情、申请失败重试已测。待验证审批后请求详情与履约记录是否同步。 |
| 流程设计与任务办理 | 15 | /workflow、/workflows、/approvals、/templates | 同一节点撤销、批量混选已测。待验证部署后分派及跨页处理冲突。 |
| 服务台与故障处理 | 21 | /workbench、/tickets、/incidents、/problems、/email-intake | 核对工单转事件、关联问题、关闭后记录回溯。 |
| 变更与发布 | 14 | /changes、/standard-changes、/releases、/improvements | 核对审批后变更窗口、发布失败与回退结果。 |
| 配置、资产与合同 | 26 | /cmdb、/assets、/licenses、/support-contracts、/applications | 核对拓扑跳转、关系方向、资产与配置项身份。 |
| 监控与运营 | 20 | /dashboard、/noc、/on-call、/sla、/sla-dashboard、/sla-monitor、/reports | 核对时间范围、告警详情、列表与导出统计。 |
| 知识与智能辅助 | 9 | /knowledge、/ai | 核对检索引用、版本可见范围、建议采纳与撤回。 |
| 组织、租户与平台管理 | 46 | /admin、/audit-logs、/customers、/enterprise、/installations、/marketplace、/msp、/source-organizations、/system、/teams | 核对切换组织后的数据范围、权限变更和操作记录。 |
| 个人工作与偏好 | 4 | /notifications、/profile、/projects、/settings | 核对通知深链接、返回位置与偏好保存。 |

## 复杂交互回归

以下为页面组件和模拟接口测试，真实写入与跨账号验证须在测试租户完成。

- 服务目录详情与申请。通过 ServiceCatalogApi.getService 加载服务。停用时禁止申请，公网 IP 需要来源白名单，过期时间必须晚于当前时间。取消公网选项后请求不携带隐藏的地址。模拟提交失败，再次提交保留 requestId，成功后进入 /my-requests。提交路径为 POST /api/v1/service-requests → Handler.Create → Service.Create → Create 或 CreateWithWorkflowCommand。
- 批量任务。勾选普通工作任务时显示“批量完成”，确认框展示任务编号、名称和流程实例。混选审批任务后禁用批量操作。通过 useBatchTaskDecision → WorkflowApi.submitTaskDecision → POST /api/v1/bpmn/tasks/:id/decisions → SubmitTaskDecision。部分失败后复核仍在待办列表内的失败项。
- 节点属性。WorkflowDesigner → WorkflowNodeInspector → onUpdateProperties。输入名称后在防抖时间内模拟画布回传撤销结果，等待 350 毫秒后应保持原名。再次输入并失焦应立即提交新名称。

## 已检查的办理路径

| 入口 | 验证范围 | 复查步骤 |
|---|---|---|
| `/cmdb/topology` | useTopologyGraphQuery → CIRelationshipAPI.getTopologyGraph | 选择配置项，切换深度，检查详情关闭；区分关系为空和接口失败，再重试。 |
| `/workflow/designer` | WorkflowNodeInspector → UserApi.getUsers → onUpdateProperties | 选择用户任务，按姓名或账号搜索并选择处理人，保存后重开核对节点属性。 |
| `/service-catalog` | ServiceCatalogApi.getAllServices | 普通用户刷新、检索、清空条件，核对新建入口仅对有写权限的用户显示。 |
| `/approvals` | UserApi.getUsers → WorkflowApi.submitTaskDecision | 在转办和加签中搜索，确认候选人排除自己和停用账号，取消后不提交。 |
| `/knowledge` | POST /api/v1/ai/rag/search → KnowledgeSearch | 更换关键词时清除旧结果，模拟失败后重试，连续回车只发一次请求。 |
| `/sla` | SLAApi.getSLAStats、getSLAComplianceReport、getSLAAlerts | 刷新时模拟单项失败，核对其余指标保留，汇总数据不齐时无法导出。 |
| `/reports` | AdvancedReporting → AdvancedReportingView | 输入指标名称，清空恢复列表，区分加载失败和无匹配。 |
| `/admin/users` | departmentService.getDepartmentTree → GetDepartmentTree | 用户列表为空时搜索下级部门，检查筛选、新建和编辑使用相同部门范围。 |
| `/tickets/create` | 页面或组件测试 | 键盘选择类型，修改专属字段后取消清除，核对保留值和分类失败提示。 |
| `/incidents/create` | 页面或组件测试 | 搜索配置项并写入描述，核对创建请求中的影响和紧急程度。人员查询失败仍可不指派。 |
| `/problems/new` | 页面或组件测试 | 只填写标题与现象，保留默认优先级和分类，验证可在调查前登记。 |
| `/changes/new` | 页面或组件测试 | 搜索 VPN 网关，选择结果，核对保存草稿时 affectedCis 为数字 ID 字符串数组。 |
| `/changes/[id]/edit` | 页面或组件测试 | 已审批时回显且只读，待审批保存时请求体不包含风险、配置项和实施方案。 |
| `/changes` | 页面或组件测试 | 带关键词和风险条件打开空列表，进入日历再返回，清空条件后回到第一页。 |
| `/workflow/designer` | 页面或组件测试 | 点击比例复位，核对部署确认、取消和异常阻断。画布引擎在单测中使用替身。 |
| `/incidents` | 源码与共享组件 | 筛选条件重置与查询，筛选面板只有一处搜索入口。 |
| `/problems` | 源码与共享组件 | 清空搜索和筛选，按当前列表或看板刷新。 |
| `/tickets/[ticketId]` | 源码与共享组件 | 分配和抄送时检查人员目录不可用提示。 |

事件创建接口目前不保存配置项关系、独立事件类型和附件。查询配置项后只会将名称插入描述。变更创建接口保存草稿，送审在详情页单独执行。

## 逐页浏览器验收

逐项以有权账号、只读账号检查。先在桌面宽度完成一次操作，再以窄屏和键盘复查。记录按钮原文、预期结果、实际请求和页面反馈。涉及创建、发布和删除的场景请使用隔离测试数据。

### 工作入口与个人办理

按用户角色比对待办数量和可执行操作，处理完成后返回原筛选范围。

- [ ] `/approvals`
- [ ] `/dashboard`
- [ ] `/my-requests`
- [ ] `/my-requests/[requestId]`
- [ ] `/notifications`
- [ ] `/profile`
- [ ] `/workbench`

### 工单与服务申请

核对类型名称、必填信息、审批提示与实际提交结果；修改动态表单后切换类型。

- [ ] `/service-catalog`
- [ ] `/service-catalog/approvals`
- [ ] `/service-catalog/detail/[id]`
- [ ] `/service-catalog/edit/[id]`
- [ ] `/service-catalog/request/[id]`
- [ ] `/service-requests`
- [ ] `/service-requests/[id]`
- [ ] `/service-requests/new`
- [ ] `/tickets`
- [ ] `/tickets/[ticketId]`
- [ ] `/tickets/ai-create`
- [ ] `/tickets/analytics`
- [ ] `/tickets/cc`
- [ ] `/tickets/create`
- [ ] `/tickets/templates`
- [ ] `/tickets/templates/[id]`
- [ ] `/tickets/types`

### 事件、问题和运维响应

核对来源、处理人、影响范围和时间；区分登记、接单、恢复与关闭。

- [ ] `/email-intake`
- [ ] `/incidents`
- [ ] `/incidents/[id]`
- [ ] `/incidents/[id]/edit`
- [ ] `/incidents/create`
- [ ] `/noc`
- [ ] `/on-call`
- [ ] `/problems`
- [ ] `/problems/[id]`
- [ ] `/problems/[id]/edit`
- [ ] `/problems/known-errors`
- [ ] `/problems/new`
- [ ] `/problems/trends`

### 变更、发布与持续改进

区分保存、送审和执行；核对时间窗口、审批依据、回滚操作与实施后评审。

- [ ] `/changes`
- [ ] `/changes/[id]`
- [ ] `/changes/[id]/edit`
- [ ] `/changes/[id]/pir`
- [ ] `/changes/new`
- [ ] `/changes/pirs`
- [ ] `/improvements`
- [ ] `/improvements/[id]`
- [ ] `/improvements/new`
- [ ] `/releases`
- [ ] `/releases/[id]`
- [ ] `/releases/[id]/edit`
- [ ] `/releases/new`
- [ ] `/standard-changes`

### 配置与资产

查找同名配置项，核对 ID 和归属。拓扑页检查连线方向、缩放、选中对象和无关系状态。

- [ ] `/applications`
- [ ] `/assets`
- [ ] `/assets/[id]`
- [ ] `/assets/[id]/edit`
- [ ] `/assets/new`
- [ ] `/cmdb`
- [ ] `/cmdb/certification`
- [ ] `/cmdb/cis`
- [ ] `/cmdb/cis/[id]`
- [ ] `/cmdb/cis/[id]/edit`
- [ ] `/cmdb/cis/create`
- [ ] `/cmdb/cloud-accounts`
- [ ] `/cmdb/cloud-resources`
- [ ] `/cmdb/cloud-services`
- [ ] `/cmdb/cloud-signals`
- [ ] `/cmdb/reconciliation`
- [ ] `/cmdb/registry`
- [ ] `/cmdb/relationships`
- [ ] `/cmdb/topology`
- [ ] `/installations`
- [ ] `/licenses`
- [ ] `/licenses/[id]`
- [ ] `/licenses/[id]/edit`
- [ ] `/licenses/new`

### 流程与智能辅助

核对画布选择与属性面板、撤销重做、版本切换；区分 AI 建议、采纳、保存和发布。

- [ ] `/ai/approval`
- [ ] `/ai/audit`
- [ ] `/ai/chat`
- [ ] `/workflow/audit`
- [ ] `/workflow/automation`
- [ ] `/workflow/bottlenecks`
- [ ] `/workflow/dashboard`
- [ ] `/workflow/designer`
- [ ] `/workflow/instances`
- [ ] `/workflow/instances/[id]`
- [ ] `/workflow/sla`
- [ ] `/workflow/versions`

### 知识与市场

核对草稿和已发布内容、检索与阅读权限、安装及启用条件。

- [ ] `/knowledge`
- [ ] `/knowledge/articles/[id]`
- [ ] `/knowledge/articles/[id]/edit`
- [ ] `/knowledge/articles/new`
- [ ] `/knowledge/reviews`
- [ ] `/marketplace`
- [ ] `/marketplace/[id]`

### 服务级别与报告

核对指标定义、时间范围、单位、筛选及导出；区分无数据、零值与加载失败。

- [ ] `/reports`
- [ ] `/reports/change-success`
- [ ] `/reports/cmdb-quality`
- [ ] `/reports/incident-trends`
- [ ] `/reports/problem-efficiency`
- [ ] `/reports/service-catalog-usage`
- [ ] `/reports/sla-performance`
- [ ] `/reports/tickets`
- [ ] `/sla`
- [ ] `/sla-monitor`
- [ ] `/sla/definitions/[id]`

### 组织、客户与项目

核对当前组织、客户范围、成员选择和返回路径；切换范围后清空旧候选。

- [ ] `/customers`
- [ ] `/msp`
- [ ] `/msp/management`
- [ ] `/projects`
- [ ] `/source-organizations`
- [ ] `/support-contracts`

### 管理与审计

核对配置对象、权限、变更生效范围与审计记录。检查空配置时的引导和失败后重试。

- [ ] `/admin`
- [ ] `/admin/approval-chains`
- [ ] `/admin/capabilities`
- [ ] `/admin/change-review`
- [ ] `/admin/cmdb-types`
- [ ] `/admin/config-inheritance`
- [ ] `/admin/connectors`
- [ ] `/admin/department-processes`
- [ ] `/admin/departments`
- [ ] `/admin/escalation-rules`
- [ ] `/admin/groups`
- [ ] `/admin/marketplace`
- [ ] `/admin/menus`
- [ ] `/admin/operations`
- [ ] `/admin/permissions`
- [ ] `/admin/process-routing`
- [ ] `/admin/roles`
- [ ] `/admin/service-catalogs`
- [ ] `/admin/skills`
- [ ] `/admin/sla-definitions`
- [ ] `/admin/sla-templates`
- [ ] `/admin/system-config`
- [ ] `/admin/tags`
- [ ] `/admin/teams`
- [ ] `/admin/tenants`
- [ ] `/admin/ticket-categories`
- [ ] `/admin/tickets/assignment-rules`
- [ ] `/admin/tickets/automation-rules`
- [ ] `/admin/users`
- [ ] `/admin/vector-store`
- [ ] `/admin/workflows`
- [ ] `/audit-logs`

### 旧入口与跳转

打开旧链接，检查最终页面、对象 ID、浏览器后退和菜单选中状态。

- [ ] `/admin/approvals` → `/admin/approval-chains`
- [ ] `/admin/overview` → `/admin`
- [ ] `/approvals/pending` → `/approvals`
- [ ] `/cmdb/ci` → `/cmdb/cis`
- [ ] `/cmdb/ci-types` → `/admin/cmdb-types`
- [ ] `/enterprise/departments` → `/admin/departments`
- [ ] `/enterprise/teams` → `/admin/teams`
- [ ] `/knowledge/[id]` → `/knowledge/articles/[id]`
- [ ] `/reports/catalog-usage` → `/reports/service-catalog-usage`
- [ ] `/reports/changes` → `/reports/change-success`
- [ ] `/reports/incidents` → `/reports/incident-trends`
- [ ] `/reports/problems` → `/reports/problem-efficiency`
- [ ] `/reports/sla` → `/reports/sla-performance`
- [ ] `/settings/approvals` → `/admin/workflows`
- [ ] `/sla-dashboard` → `/sla`
- [ ] `/system/organization` → `/admin/departments`
- [ ] `/system/users` → `/admin/users`
- [ ] `/teams` → `/admin/teams`
- [ ] `/templates` → `/tickets/templates`
- [ ] `/workflow` → `/workflow/dashboard`
- [ ] `/workflow/ticket-approval` → `/approvals`
- [ ] `/workflows` → `/admin/workflows`
