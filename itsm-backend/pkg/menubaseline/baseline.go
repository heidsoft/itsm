// Package menubaseline provides the canonical menu baseline shared by seeder and runtime services.
// 菜单基线是系统菜单的单一事实来源，供种子数据初始化和运行时导出/对比使用。
package menubaseline

// MenuSpec 菜单规格：ParentPath 为父菜单的 Path（用于反查父菜单 ID）。
type MenuSpec struct {
	Name           string
	Path           string
	Icon           string
	ParentPath     string
	PermissionCode string
	SortOrder      int
	Description    string
}

// MenuDefinitions 返回完整菜单基线。
// 菜单完全由数据库驱动：seeder/ProvisionTenant 把本基线写入各租户 menus 表，
// 前端经 GET /api/v1/auth/menus 消费，不再维护静态菜单配置。
// 主桶/管理桶的划分见 service/menu_service.go 的 isAdminMenu（按顶级路径 /admin、/system、/workflow）。
func MenuDefinitions() []MenuSpec {
	return []MenuSpec{
		// ===== 顶级主菜单（parent_path 为空） =====
		{Name: "服务台", Path: "/dashboard", Icon: "LayoutDashboard", PermissionCode: "dashboard:read", SortOrder: 10, Description: "服务台概览"},
		// 个人工作台：页面早已存在（数据源 GET /api/v1/workbench，要求 dashboard:read）。
		// 2026-11-23 低风险收敛：作为「服务台」子项（同 dashboard:read、同无 cap 门控），
		// 两个「台」不再平级并存，消除审计报告 3.3-①「三个台」病灶。path 不变。
		{Name: "我的工作台", Path: "/workbench", Icon: "List", ParentPath: "/dashboard", PermissionCode: "dashboard:read", SortOrder: 12, Description: "个人工作台"},
		{Name: "服务请求", Path: "/service-requests", Icon: "FileText", ParentPath: "", PermissionCode: "service_request:read", SortOrder: 20, Description: "服务请求管理"},
		{Name: "工单管理", Path: "/tickets", Icon: "FileText", ParentPath: "", PermissionCode: "ticket:read", SortOrder: 23, Description: "工单管理"},
		// 2026-11-23 低风险收敛：与「服务请求」同 permission code（service_request:read），
		// 挂为其子项后两者共用 serviceRequest capability 门控，path 不变。
		{Name: "我的请求", Path: "/my-requests", Icon: "User", ParentPath: "/service-requests", PermissionCode: "service_request:read", SortOrder: 25, Description: "我的服务请求"},
		{Name: "事件管理", Path: "/incidents", Icon: "AlertCircle", ParentPath: "", PermissionCode: "incident:read", SortOrder: 30, Description: "事件管理"},
		// 名称与页面标题统一为「重大事件」。此前菜单叫「NOC 作战室」、页面标题叫
		// 「NOC 工作台」、Description 又是第三种说法，三个名字指向同一页；「作战室」
		// 属装饰性比喻，不能说明这一页做什么。该页的实际功能是按 priority=重大
		// 过滤事件、看处置进展与当前负责人（incident_service_test 的
		// MajorIncidentFilter 用例即锁此语义），故统一用「重大事件」。
		// 2026-11-23 低风险收敛：与「事件管理」同 permission code（incident:read），
		// 它本就是事件域的运营视图（值班/重大事件），挂为事件子项，path 不变。
		{Name: "重大事件", Path: "/noc", Icon: "Activity", ParentPath: "/incidents", PermissionCode: "incident:read", SortOrder: 35, Description: "按重大优先级筛选的事件处置进展与当前负责人"},
		{Name: "问题管理", Path: "/problems", Icon: "HelpCircle", ParentPath: "", PermissionCode: "problem:read", SortOrder: 40, Description: "问题管理"},
		// 2026-11-23 低风险收敛：持续改进由问题管理驱动（问题→已知错误→改进），
		// 与「问题管理」同 problem:read，作为其子项。门控随之收紧为 problem capability（见测试锁定）。path 不变。
		{Name: "持续改进", Path: "/improvements", Icon: "TrendingUp", ParentPath: "/problems", PermissionCode: "problem:read", SortOrder: 155, Description: "持续改进跟踪"},
		// 图标用 GitPullRequest：变更域语义（分支合入）；原 BarChart3 与工单统计/瓶颈分析撞车（审计报告 3.3-⑧）。
		{Name: "变更管理", Path: "/changes", Icon: "GitPullRequest", ParentPath: "", PermissionCode: "change:read", SortOrder: 50, Description: "变更管理"},
		{Name: "知识库", Path: "/knowledge", Icon: "Book", ParentPath: "", PermissionCode: "knowledge:read", SortOrder: 60, Description: "知识库管理"},
		// 父级是「AI 邮件报障」工作台，子项却是客户资料/支持合同/来源组织（客户主数据）——
		// 父子语义不符（审计 3.3-⑨）。改名「客户与合同」：落地页仍是报障工作台
		// （页内 Tab 即涵盖客户/合同/来源组织/排班），父级名与其下主数据子项自洽。
		{Name: "客户与合同", Path: "/email-intake", Icon: "Inbox", ParentPath: "", PermissionCode: "email_intake:read", SortOrder: 65, Description: "AI 邮件报障工作台与客户主数据"},
		{Name: "服务目录", Path: "/service-catalog", Icon: "BookOpen", ParentPath: "", PermissionCode: "service_catalog:read", SortOrder: 70, Description: "服务目录"},
		{Name: "配置管理", Path: "/cmdb", Icon: "Database", ParentPath: "", PermissionCode: "cmdb:read", SortOrder: 75, Description: "配置管理数据库（CMDB）"},
		{Name: "资产管理", Path: "/assets", Icon: "Monitor", ParentPath: "", PermissionCode: "asset:read", SortOrder: 80, Description: "IT 资产管理"},
		{Name: "SLA 管理", Path: "/sla", Icon: "Calendar", ParentPath: "", PermissionCode: "sla:read", SortOrder: 90, Description: "SLA 监控与配置"},
		{Name: "工作流", Path: "/workflow", Icon: "GitMerge", ParentPath: "", PermissionCode: "bpmn:read", SortOrder: 100, Description: "工作流自动化"},
		// 2026-11-21 方案 A：原一级「AI 中心」(/ai/chat) 已下线。
		// 它按技术聚合了 4 个业务上互不相干的能力，且与顶栏全局「AI 助手」指向同一页面
		// （重复入口）。问答只保留顶栏全局入口；三个业务能力页见下方「AI 能力按业务归位」。
		// 旧一级行由 migrations/20261121_retire_ai_center_menu.sql 停用，勿再补回。
		// 审批待办只保留一个入口：/approvals/pending 是 redirect 到 /approvals 的兼容壳，
		// 菜单直接指向 /approvals，避免「待我审批」「审批中心」两个菜单一个目的地。
		// 页面只消费 GET /bpmn/tasks（实测无任何 approval:* 调用），故按数据源取 task:read。
		// 旧码 approval:read 只授配置角色，且 /approvals 挂在 /workflow 下会落进 admin 桶
		// （前端只给管理角色渲染），导致 agent/manager/end_user 这些真正的待办处理人没有入口。
		{Name: "我的待办", Path: "/approvals", Icon: "CheckCircle", ParentPath: "", PermissionCode: "task:read", SortOrder: 115, Description: "待我审批与待办任务"},
		// 2026-11-23 低风险收敛：MSP 客户管理归入「客户与合同」业务域（同属客户主数据），
		// 子项 /msp/management 一并平铺到父级，避免三级菜单前端不渲染。
		// MSP 可见性由 filterMSPMenus 按 path 前缀 /msp 判定，与层级无关，行为不变。path 不变。
		{Name: "客户管理", Path: "/msp", Icon: "Building", ParentPath: "/email-intake", PermissionCode: "msp:read", SortOrder: 120, Description: "客户管理 (MSP)"},
		{Name: "发布管理", Path: "/releases", Icon: "Rocket", ParentPath: "", PermissionCode: "release:read", SortOrder: 130, Description: "发布管理"},

		// ===== 顶级扩展业务菜单 =====
		// 报表中心是管理/分析面：菜单与 /reports/* 接口同取 report:read。
		// 曾用 dashboard:read（该码是全角色基线，为了让服务台落地页可用），
		// 结果最终用户侧边栏也出现整套报表入口（审计遗留项 6）。
		{Name: "报表中心", Path: "/reports", Icon: "PieChart", ParentPath: "", PermissionCode: "report:read", SortOrder: 140, Description: "ITSM 业务报表中心"},
		// 2026-11-23 低风险收敛：标准变更库是变更域的模板子类型，与「变更管理」同 change:read，
		// 作为其子项。门控随之收紧为 change capability。path 不变。
		{Name: "标准变更库", Path: "/standard-changes", Icon: "BookCopy", ParentPath: "/changes", PermissionCode: "change:read", SortOrder: 150, Description: "标准变更模板库"},
		{Name: "应用市场", Path: "/marketplace", Icon: "Store", ParentPath: "", PermissionCode: "marketplace:read", SortOrder: 160, Description: "连接器 / 技能 / 插件市场"},
		// 2026-11-23 低风险收敛：「我的应用」是应用市场的已安装视图，与父级同 marketplace:read
		// 且同受 marketplace capability 门控，降级不改变可见性。path 不变。
		{Name: "我的应用", Path: "/installations", Icon: "Package", ParentPath: "/marketplace", PermissionCode: "marketplace:read", SortOrder: 165, Description: "已安装的扩展应用"},
		{Name: "项目管理", Path: "/projects", Icon: "GanttChart", ParentPath: "", PermissionCode: "project:read", SortOrder: 170, Description: "项目管理"},
		{Name: "应用与服务", Path: "/applications", Icon: "Layers", ParentPath: "", PermissionCode: "application:read", SortOrder: 175, Description: "应用系统与微服务管理"},

		// ===== 子菜单：应用市场 · 配置面（2026-10-25 从系统管理归位）=====
		{Name: "连接器与插件", Path: "/admin/connectors", Icon: "Plug", ParentPath: "/marketplace", PermissionCode: "connector:write", SortOrder: 10},
		{Name: "技能注册表", Path: "/admin/skills", Icon: "Wand2", ParentPath: "/marketplace", PermissionCode: "marketplace:write", SortOrder: 20, Description: "AI 技能清单与 manifest 管理"},
		// 商品目录管理：marketplace_catalog:read 只授予 sysadmin。目录是全局表
		// （无 tenant_id），租户 admin 的 marketplace:read/write 只能安装/卸载，
		// 不能上架——所以这条菜单对租户管理员不出现，而不是出现了点进去 403。
		// 与父级「应用市场」区分：这条是平台上架/版本管理控制台，不是浏览市场（D34-4）。
		{Name: "应用上架管理", Path: "/admin/marketplace", Icon: "Store", ParentPath: "/marketplace", PermissionCode: "marketplace_catalog:read", SortOrder: 30, Description: "扩展商品上架、下架与版本管理（平台级）"},

		// ===== 顶级独立业务条线菜单 =====
		{Name: "审计日志", Path: "/audit-logs", Icon: "Shield", ParentPath: "", PermissionCode: "audit:read", SortOrder: 210, Description: "审计日志"},
		{Name: "通知中心", Path: "/notifications", Icon: "Bell", ParentPath: "", PermissionCode: "notification:read", SortOrder: 212, Description: "查看个人通知和管理通知偏好"},

		// ===== 子菜单：工单管理 =====
		// 这是工单类型**配置页**（新建/启停/归档），菜单闸必须是 manage：
		// 早先用 read 会把只持 read 的坐席/最终用户也带进一个写操作全 403 的空壳页。
		// 类型列表 GET /ticket-types 另按 read 授权（建单页下拉与配置页共用）。
		{Name: "工单类型", Path: "/tickets/types", Icon: "ClipboardList", ParentPath: "/tickets", PermissionCode: "ticket_type:manage", SortOrder: 21},
		// 页面主数据源是 GET /api/v1/tickets/stats（ticket:read，随登录者行级数据范围收窄），
		// 但同页的「深度分析」与「导出」走 POST /tickets/analytics/{deep,export}（report:read /
		// ticket:export）。菜单按最高要求的入口取 report:read：挂在 ticket:read 上时坐席
		// 点进来就是 403（实测 code 2003），页面再把 403 渲染成全 0。
		// 原「工单仪表盘」(/tickets/dashboard) 与本条目功能重复且满是假控件，已于
		// 2026-11-01 退役；存量库由 migrations/20261101_retire_ticket_dashboard_menu.sql 停用。
		{Name: "工单统计", Path: "/tickets/analytics", Icon: "BarChart3", ParentPath: "/tickets", PermissionCode: "report:read", SortOrder: 22, Description: "工单统计视图"},
		{Name: "我的抄送", Path: "/tickets/cc", Icon: "Mail", ParentPath: "/tickets", PermissionCode: "ticket:read", SortOrder: 24, Description: "抄送给我的工单"},
		// 页面数据源是 GET /api/v1/tickets/templates，接口要求 ticket_template:read。
		// 挂在 ticket:write 上让只写自己工单的最终用户拿到入口后立刻 403（实测 code 2003）。
		{Name: "工单模板", Path: "/tickets/templates", Icon: "Copy", ParentPath: "/tickets", PermissionCode: "ticket_template:read", SortOrder: 25, Description: "工单模板管理"},

		// ===== 子菜单：工单管理 · 配置面（2026-10-25 从系统管理归位）=====
		{Name: "工单分类", Path: "/admin/ticket-categories", Icon: "Tag", ParentPath: "/tickets", PermissionCode: "ticket_category:update", SortOrder: 30},
		{Name: "工单分配规则", Path: "/admin/tickets/assignment-rules", Icon: "GitBranch", ParentPath: "/tickets", PermissionCode: "assignment_rule:write", SortOrder: 35},
		{Name: "工单自动化规则", Path: "/admin/tickets/automation-rules", Icon: "Zap", ParentPath: "/tickets", PermissionCode: "automation_rule:write", SortOrder: 40},

		// ===== 子菜单：事件管理 =====
		{Name: "新建事件", Path: "/incidents/create", Icon: "Plus", ParentPath: "/incidents", PermissionCode: "incident:write", SortOrder: 32},
		// 值班排班从「客户与合同」归位：排班对象是事件响应的支持组，属事件域运营视图
		// （数据源 GET /on-call/schedules 要求 on_call:read）。
		{Name: "值班排班", Path: "/on-call", Icon: "Clock", ParentPath: "/incidents", PermissionCode: "on_call:read", SortOrder: 33, Description: "支持组值班排班"},

		// ===== 子菜单：问题管理 =====
		// 页面 /problems/new 早已存在；其余六域（事件/变更/发布/资产/CI/知识）都有
		// 「新建X」快捷入口，问题域缺失会让从菜单建问题这条路径不可达。
		{Name: "新建问题", Path: "/problems/new", Icon: "Plus", ParentPath: "/problems", PermissionCode: "problem:write", SortOrder: 41},
		{Name: "已知错误", Path: "/problems/known-errors", Icon: "AlertCircle", ParentPath: "/problems", PermissionCode: "problem:read", SortOrder: 42},
		{Name: "问题趋势", Path: "/problems/trends", Icon: "TrendingUp", ParentPath: "/problems", PermissionCode: "problem:read", SortOrder: 43, Description: "问题趋势分析"},

		// ===== 子菜单：变更管理 =====
		{Name: "新建变更", Path: "/changes/new", Icon: "Plus", ParentPath: "/changes", PermissionCode: "change:write", SortOrder: 52},
		{Name: "实施后审查", Path: "/changes/pirs", Icon: "ClipboardCheck", ParentPath: "/changes", PermissionCode: "change:read", SortOrder: 53, Description: "变更实施后审查 (PIR)"},
		// ===== 子菜单：变更管理 · 配置面（2026-10-25 从系统管理归位）=====
		{Name: "评审组管理", Path: "/admin/change-review", Icon: "Users", ParentPath: "/changes", PermissionCode: "change:read", SortOrder: 60},

		// ===== 子菜单：知识库 =====
		{Name: "新建文章", Path: "/knowledge/articles/new", Icon: "Plus", ParentPath: "/knowledge", PermissionCode: "knowledge:write", SortOrder: 63},
		{Name: "知识审核", Path: "/knowledge/reviews", Icon: "CheckSquare", ParentPath: "/knowledge", PermissionCode: "knowledge:write", SortOrder: 64, Description: "知识库文章审核"},

		// ===== 子菜单：客户与合同 =====
		// 值班排班已移出：它回答「谁在值班」，是事件响应排班，不是客户主数据
		// （审计 3.3-⑨ 的父子语义问题）。
		// URL 用业务名（/customers、/support-contracts、/source-organizations），
		// 不再挂在邮件报障技术路径下；旧路径由 next.config 重定向 + seeder 路径迁移兜底（D34-2）。
		{Name: "客户资料", Path: "/customers", Icon: "Users", ParentPath: "/email-intake", PermissionCode: "customer_master:read", SortOrder: 652},
		{Name: "支持合同", Path: "/support-contracts", Icon: "FileText", ParentPath: "/email-intake", PermissionCode: "support_contract:read", SortOrder: 653},
		{Name: "来源组织", Path: "/source-organizations", Icon: "Globe", ParentPath: "/email-intake", PermissionCode: "customer_master:read", SortOrder: 654},

		// ===== 子菜单：服务目录 =====
		// 「-目录」补丁式后缀不专业（审计报告 3.3-②）；父菜单即服务目录，子项名「目录审批」语义自明。
		{Name: "目录审批", Path: "/service-catalog/approvals", Icon: "CheckCircle", ParentPath: "/service-catalog", PermissionCode: "service_request:read", SortOrder: 72},
		// ===== 子菜单：服务目录 · 配置面（2026-10-25 从系统管理归位）=====
		// 管理端配置页走写码闸：service_catalog:read 是终端用户浏览目录的
		// 只读码（roles.go 明确授予 end_user），用它闸管理页会让最终用户
		// 看到管理菜单（页内写操作全部 403）。
		{Name: "服务目录管理", Path: "/admin/service-catalogs", Icon: "Boxes", ParentPath: "/service-catalog", PermissionCode: "service_catalog:write", SortOrder: 80},

		// ===== 子菜单：CMDB =====
		{Name: "配置项列表", Path: "/cmdb/cis", Icon: "Server", ParentPath: "/cmdb", PermissionCode: "cmdb:read", SortOrder: 751},
		{Name: "新建配置项", Path: "/cmdb/cis/create", Icon: "Plus", ParentPath: "/cmdb", PermissionCode: "cmdb:write", SortOrder: 752},
		{Name: "关系管理", Path: "/cmdb/relationships", Icon: "GitBranch", ParentPath: "/cmdb", PermissionCode: "cmdb:read", SortOrder: 753},
		{Name: "拓扑图", Path: "/cmdb/topology", Icon: "Share2", ParentPath: "/cmdb", PermissionCode: "cmdb:read", SortOrder: 754},
		{Name: "云账号管理", Path: "/cmdb/cloud-accounts", Icon: "Cloud", ParentPath: "/cmdb", PermissionCode: "cmdb:write", SortOrder: 755, Description: "云平台账号管理"},
		{Name: "云资源列表", Path: "/cmdb/cloud-resources", Icon: "CloudLightning", ParentPath: "/cmdb", PermissionCode: "cmdb:read", SortOrder: 756, Description: "已发现云资源"},
		{Name: "云服务目录", Path: "/cmdb/cloud-services", Icon: "CloudDrizzle", ParentPath: "/cmdb", PermissionCode: "cmdb:read", SortOrder: 757, Description: "云服务产品目录"},
		{Name: "发现注册中心", Path: "/cmdb/registry", Icon: "Compass", ParentPath: "/cmdb", PermissionCode: "cmdb:read", SortOrder: 758, Description: "云发现源、云服务、云账号的接入与建账登记"},
		{Name: "云资源核对", Path: "/cmdb/reconciliation", Icon: "RefreshCw", ParentPath: "/cmdb", PermissionCode: "cmdb:write", SortOrder: 759, Description: "云资源与 CI 核对"},
		// 数据认证：CMDB Health 的 Compliance 维度。运维按任务清单核对「这条资产还准不准」，
		// 逾期待办持续暴露。与云资源核对区分：对账比的是「云上有、库里没有」，
		// 认证问的是「库里有的，人确认过没有」。
		{Name: "数据认证", Path: "/cmdb/certification", Icon: "ShieldCheck", ParentPath: "/cmdb", PermissionCode: "cmdb:read", SortOrder: 760, Description: "配置项数据认证与确认新鲜度"},
		// ===== 子菜单：CMDB · 配置面（2026-10-25 从系统管理归位）=====
		{Name: "配置项类型", Path: "/admin/cmdb-types", Icon: "Database", ParentPath: "/cmdb", PermissionCode: "cmdb:write", SortOrder: 770},

		// ===== 子菜单：资产管理 =====
		{Name: "新建资产", Path: "/assets/new", Icon: "Plus", ParentPath: "/assets", PermissionCode: "asset:write", SortOrder: 82},
		{Name: "软件许可证", Path: "/licenses", Icon: "Key", ParentPath: "/assets", PermissionCode: "license:read", SortOrder: 83},

		// ===== 子菜单：SLA =====
		{Name: "SLA 监控", Path: "/sla-monitor", Icon: "Activity", ParentPath: "/sla", PermissionCode: "sla:read", SortOrder: 92},
		// ===== 子菜单：SLA · 配置面（2026-10-25 从系统管理归位）=====
		// 2026-11-21 合并收敛：「升级规则」与「升级矩阵」本质是同一超时处理流程的两阶段
		// （规则=按 SLA 百分比发告警；矩阵=超时后按优先级逐级上报），拆两个菜单让用户
		// 分不清。现合并为「超时升级」一页双 Tab（/admin/escalation-rules），旧「升级矩阵」
		// 页面已整体删除（不留重定向），存量菜单行由迁移 20261121_merge_escalation_menus.sql 停用。
		{Name: "超时升级", Path: "/admin/escalation-rules", Icon: "Timer", ParentPath: "/sla", PermissionCode: "sla:write", SortOrder: 100},
		{Name: "SLA 模板", Path: "/admin/sla-templates", Icon: "Layers", ParentPath: "/sla", PermissionCode: "sla:write", SortOrder: 110},
		{Name: "SLA 定义", Path: "/admin/sla-definitions", Icon: "Clock", ParentPath: "/sla", PermissionCode: "sla:write", SortOrder: 115},

		// ===== 子菜单：工作流 =====
		// 排序按「配置面 101-105 → 监控面 110-114」两段聚簇（2026-11-19 引导式收敛）：
		// 配置面（工作流配置/流程设计器/版本管理/审批链配置/流程触发器）相邻，监控面
		// （监控仪表盘/流程实例/节点瓶颈/流程 SLA 监控/操作日志）相邻，减少配置与监控
		// 交错带来的「页面多、不知道先点哪个」。文件行序为历史顺序，显示序由 SortOrder 决定。
		// 菜单码与页面消费对齐（2026-11-17 审计）：工作流子页消费
		// /bpmn/process-definitions|instances|stats|tasks|versions（守卫
		// bpmn:read/write），旧 workflow:read/write 仅守 /bpmn/ai/templates，
		// 曾导致持 bpmn 码的角色菜单不可见、持 workflow 码的 end_user
		// 菜单可见但页面 403。同组「流程 SLA 监控」此前已用 bpmn:read。
		{Name: "流程设计器", Path: "/workflow/designer", Icon: "Edit", ParentPath: "/workflow", PermissionCode: "bpmn:write", SortOrder: 102},
		{Name: "流程实例", Path: "/workflow/instances", Icon: "Play", ParentPath: "/workflow", PermissionCode: "bpmn:read", SortOrder: 111},
		{Name: "流程版本", Path: "/workflow/versions", Icon: "History", ParentPath: "/workflow", PermissionCode: "bpmn:read", SortOrder: 103},
		{Name: "监控仪表盘", Path: "/workflow/dashboard", Icon: "Activity", ParentPath: "/workflow", PermissionCode: "bpmn:read", SortOrder: 110},
		// 图标用 Gauge（瓶颈仪表语义），消除与工单统计的 BarChart3 撞车（审计报告 3.3-⑧）。
		{Name: "节点瓶颈分析", Path: "/workflow/bottlenecks", Icon: "Gauge", ParentPath: "/workflow", PermissionCode: "bpmn:read", SortOrder: 112},
		// 与 /admin/tickets/automation-rules 是同一个配置面的两个入口，按管理面取
		// automation_rule:write：只读角色拿到菜单后每个写按钮都会 403。
		{Name: "工单自动化与试运行", Path: "/workflow/automation", Icon: "Zap", ParentPath: "/workflow", PermissionCode: "automation_rule:write", SortOrder: 105, Description: "配置并测试工单分配、路由和升级规则"},
		// 该页读的是 BPMN 实例 SLA 指标与违规（/bpmn/sla/*，bpmn:read），
		// 不是 SLA 配置；挂在 SLA 菜单下曾让「SLA 配置」指向监控页（D34-3）。
		{Name: "流程 SLA 监控", Path: "/workflow/sla", Icon: "Activity", ParentPath: "/workflow", PermissionCode: "bpmn:read", SortOrder: 113, Description: "BPMN 流程 SLA 指标与违规告警"},
		// 审批中心菜单已删除：与顶级「我的待办」同一页面（/approvals），一个目的地两个菜单
		// 会让用户在两处看到同一份待办（审计 3.3-③ 四入口问题的去重动作）。
		{Name: "流程操作日志", Path: "/workflow/audit", Icon: "ClipboardList", ParentPath: "/workflow", PermissionCode: "bpmn:read", SortOrder: 114},
		// ===== 子菜单：工作流 · 配置面（2026-10-25 从系统管理归位）=====
		{Name: "工作流配置", Path: "/admin/workflows", Icon: "GitBranch", ParentPath: "/workflow", PermissionCode: "bpmn:write", SortOrder: 101},
		// 「审批链」易与顶级「我的待办」混淆；此页是审批链定义/节点的配置面，
		// 与「工作流配置」同轴，改名点明配置语义（审计 3.3-③）。
		{Name: "审批链配置", Path: "/admin/approval-chains", Icon: "Link", ParentPath: "/workflow", PermissionCode: "approval:write", SortOrder: 104},

		// ===== AI 能力按业务归位（2026-11-21 方案 A）=====
		// 原一级「AI 中心」(/ai/chat) 以技术而非业务任务组织导航，且顶栏已有全局
		// 「AI 助手」直达同一页面（重复入口）。现取消该一级行，三个真实能力页按
		// 使用者与业务对象挂回各自业务域；权限码 ai:read 与页面路由均不变。
		// 名称按 §12.2 验收 6 问收敛：「AI 创建工单」是真实能力名，保留；
		// 「AI 评估与审计」→「AI 效果评估」（页面是近 30 天按场景的效果评估）；
		// 「AI 审批」→「工具调用审批」（页面是 AI 工具调用的审批队列，去掉 AI 仍准确）。
		// 存量库：旧一级行由 migrations/20261121_retire_ai_center_menu.sql 停用，
		// 三行子菜单由 upsertBaselineMenu 按 (tenantID,path) 自动更名并重挂父级。
		{Name: "AI 创建工单", Path: "/tickets/ai-create", Icon: "Sparkles", ParentPath: "/tickets", PermissionCode: "ai:read", SortOrder: 26, Description: "用自然语言生成并提交工单"},
		{Name: "工具调用审批", Path: "/ai/approval", Icon: "ShieldAlert", ParentPath: "/approvals", PermissionCode: "ai:read", SortOrder: 116, Description: "待审批的 AI 工具调用"},
		{Name: "AI 效果评估", Path: "/ai/audit", Icon: "ShieldCheck", ParentPath: "/audit-logs", PermissionCode: "ai:read", SortOrder: 211, Description: "AI 能力近 30 天按场景的效果评估"},

		// ===== 子菜单：MSP 客户管理 =====
		// 该页是 MSP 把客户分配给服务人员/团队（客户分配），不是「子页」占位（D34-1）。
		// 2026-11-23：父级 /msp 从顶级降为「客户与合同」子项，本项一并平铺到同一父级，
		// 否则会变成三级菜单而前端 MenuItems.tsx 不渲染（只支持两级）。path 不变。
		{Name: "客户分配", Path: "/msp/management", Icon: "Settings", ParentPath: "/email-intake", PermissionCode: "msp:write", SortOrder: 122, Description: "MSP 客户与服务人员的分配关系"},

		// ===== 子菜单：发布管理 =====
		{Name: "新建发布", Path: "/releases/new", Icon: "Plus", ParentPath: "/releases", PermissionCode: "release:write", SortOrder: 132},

		// ===== 顶级管理菜单 =====
		// 权限码统一到 system_config:*（审计 3.2-⑤ 双轨码）：菜单曾声明 system:write，
		// 而该码只有 sysadmin 持有，其余角色能看见这棵树全靠 menu_service 的
		// system→system_config 别名兜着——声明码与真实可见性来源不一致。
		// system:* 从此只用于平台级运维端点（readiness/operations/timers）。
		{Name: "系统管理", Path: "/admin", Icon: "Settings", ParentPath: "", PermissionCode: "system_config:read", SortOrder: 200, Description: "系统管理"},

		// ===== 子菜单：系统管理（组织/权限/平台配置，2026-10-25 精简）=====
		{Name: "系统概览", Path: "/admin/overview", Icon: "LayoutDashboard", ParentPath: "/admin", PermissionCode: "system_config:read", SortOrder: 201},
		{Name: "用户管理", Path: "/admin/users", Icon: "Users", ParentPath: "/admin", PermissionCode: "user:read", SortOrder: 210},
		{Name: "角色管理", Path: "/admin/roles", Icon: "Shield", ParentPath: "/admin", PermissionCode: "role:read", SortOrder: 220},
		{Name: "组管理", Path: "/admin/groups", Icon: "Users", ParentPath: "/admin", PermissionCode: "group:read", SortOrder: 230},
		{Name: "租户管理", Path: "/admin/tenants", Icon: "Building", ParentPath: "/admin", PermissionCode: "tenant:read", SortOrder: 235},
		{Name: "部门管理", Path: "/admin/departments", Icon: "Building", ParentPath: "/admin", PermissionCode: "department:read", SortOrder: 240},
		// 页面主数据源 GET /api/v1/departments/:id/processes（department:read）；
		// 页面还会列 /api/v1/process-bindings（bpmn:read），与租管持码集重合。
		{Name: "部门流程", Path: "/admin/department-processes", Icon: "Workflow", ParentPath: "/admin", PermissionCode: "department:read", SortOrder: 245, Description: "部门级流程配置"},
		{Name: "团队管理", Path: "/admin/teams", Icon: "Users", ParentPath: "/admin", PermissionCode: "team:read", SortOrder: 250},
		{Name: "角色权限", Path: "/admin/permissions", Icon: "Lock", ParentPath: "/admin", PermissionCode: "role:write", SortOrder: 280},
		{Name: "向量存储配置", Path: "/admin/vector-store", Icon: "Database", ParentPath: "/admin", PermissionCode: "system_config:read", SortOrder: 290},
		{Name: "系统配置", Path: "/admin/system-config", Icon: "Settings", ParentPath: "/admin", PermissionCode: "system_config:read", SortOrder: 295},
		// 域配置继承视图：数据源 GET /api/v1/domain-configs 与 /effective（均为 bpmn:read）。
		{Name: "配置继承", Path: "/admin/config-inheritance", Icon: "ArrowLeftRight", ParentPath: "/admin", PermissionCode: "bpmn:read", SortOrder: 296, Description: "域流程配置继承关系"},
		{Name: "全局标签", Path: "/admin/tags", Icon: "Tags", ParentPath: "/admin", PermissionCode: "system_config:read", SortOrder: 298, Description: "全局标签管理"},
		// 能力矩阵控制台：/api/v1/capabilities 本身是 AUTH_ONLY，但页面是运营/售前
		// 用来核对「哪些能力还不能对外承诺」的管理视图，与系统配置同域（system:read），
		// 不给一线角色挂入口——它回答的是发布决策，不是日常作业信息。
		{Name: "能力矩阵", Path: "/admin/capabilities", Icon: "Target", ParentPath: "/admin", PermissionCode: "system_config:read", SortOrder: 300, Description: "能力成熟度、部署就绪与健康信号"},
		// 菜单管理页的读接口是 system_config:read、增删改是 system_config:write；
		// 菜单码取写码（管理页只读角色拿到入口后每个按钮都会 403）。
		{Name: "菜单管理", Path: "/admin/menus", Icon: "Menu", ParentPath: "/admin", PermissionCode: "system_config:write", SortOrder: 345},
	}
}
