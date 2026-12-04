package menubaseline_test

import (
	"strings"
	"testing"

	domainrole "itsm-backend/domain/role"
	"itsm-backend/internal/authz"
	"itsm-backend/pkg/menubaseline"
)

// 菜单过滤（service/menu_service.go filterMenusByPermission）按权限码精确/别名匹配，
// 且 seeder 会把基线码写进已有行的 permission_code。
// 因此一个不在码空间的菜单码等价于「该入口永远不可见」，必须在基线层拦住。
func TestMenuBaseline_CodesExistInCatalog(t *testing.T) {
	defined := make(map[string]bool, len(authz.Definitions()))
	for _, d := range authz.Definitions() {
		defined[d.Code] = true
	}

	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.PermissionCode == "" {
			continue
		}
		if _, _, ok := authz.SplitPermissionCode(spec.PermissionCode); !ok {
			t.Errorf("菜单 %q (%s) 的权限码 %q 不是 resource:action 形态", spec.Name, spec.Path, spec.PermissionCode)
			continue
		}
		if !defined[spec.PermissionCode] {
			t.Errorf("菜单 %q (%s) 使用了码空间未定义的权限码 %q", spec.Name, spec.Path, spec.PermissionCode)
		}
	}
}

// 审批待办视图的菜单归属与去重。
//
// /approvals 页面只消费 GET /bpmn/tasks（task:read）+ 工单/变更/服务请求的 pending 列表，
// 实测无任何 approval:* 调用；approval:read 属于审批记录与流程定义配置面。
// /approvals/pending 是 redirect 到 /approvals 的兼容壳，不得再作为菜单：
// 一个目的地两个菜单会让用户在「待我审批」「审批中心」两处看到同一份待办
// （审计 3.3-③ 四入口问题的去重）。
func TestMenuBaseline_ApprovalTodoMenuIsSingleEntry(t *testing.T) {
	codes := map[string]string{}
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.Path == "/approvals" || spec.Path == "/approvals/pending" {
			codes[spec.Path] = spec.PermissionCode
		}
	}
	if code, ok := codes["/approvals/pending"]; ok {
		t.Errorf("/approvals/pending 仍是菜单（权限码 %q）：它是 redirect 壳，菜单应只保留 /approvals", code)
	}
	code, ok := codes["/approvals"]
	if !ok {
		t.Fatalf("菜单基线缺少 /approvals 条目")
	}
	if code != "task:read" {
		t.Errorf("菜单 /approvals 的权限码是 %q，应为 task:read（页面数据源 GET /bpmn/tasks 的码）", code)
	}

	// 码改了还要真的有人能看到：待办处理人角色必须持有 task:read。
	roles := authz.BuiltinRolePermissionCodes()
	for _, role := range []string{domainrole.Agent, domainrole.Manager, domainrole.EndUser, domainrole.Technician} {
		found := false
		for _, c := range roles[role] {
			if c == "task:read" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("角色 %q 不持有 task:read，审批待办菜单对其不可见", role)
		}
	}
}

// 工单统计是唯一入口，工单仪表盘不得再作为菜单存在。
//
// /tickets/dashboard 与 /tickets/analytics 展示同一批指标（总量/待处理/已解决/SLA/优先级分布），
// 且前者满是假控件（时间范围选择器不进请求、SLA 阈值 Rate 只存组件 state、趋势图渲染
// 「共 N 个数据点」文字）。2026-11-01 决定页面删除、菜单退役，端点保留给其他消费方。
// 基线补齐与 seedMenus 都是 add-only，不会删存量行，因此存量库由
// migrations/20261101_retire_ticket_dashboard_menu.sql 停用；两端要同时锁住，
// 否则下次有人「顺手补个仪表盘菜单」又会回到两个入口一个目的地。
func TestMenuBaseline_TicketDashboardMenuRetired(t *testing.T) {
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.Path == "/tickets/dashboard" {
			t.Errorf("菜单基线仍有 /tickets/dashboard（%q）：该页面已退役，工单统计是唯一入口", spec.Name)
		}
	}

	var analyticsCode string
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.Path == "/tickets/analytics" {
			analyticsCode = spec.PermissionCode
		}
	}
	if analyticsCode == "" {
		t.Fatalf("菜单基线缺少 /tickets/analytics 条目，退役仪表盘后工单域没有任何统计入口")
	}
}

// 工单模板页的菜单归属。
//
// 页面数据源是 GET /api/v1/tickets/templates，接口要求 ticket_template:read；
// 菜单挂在 ticket:write 上时，只写自己工单的最终用户拿到入口后立刻 403
// （2026-10-18 本地生产栈实测 code 2003），而模板配置面本就不是他们的职责。
func TestMenuBaseline_TemplateMenuUsesTemplateRead(t *testing.T) {
	var code string
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.Path == "/tickets/templates" {
			code = spec.PermissionCode
		}
	}
	if code == "" {
		t.Fatalf("菜单基线缺少 /tickets/templates 条目")
	}
	if code != "ticket_template:read" {
		t.Errorf("菜单 /tickets/templates 的权限码是 %q，应为页面数据源要求的 ticket_template:read", code)
	}

	roles := authz.BuiltinRolePermissionCodes()
	holds := func(role, c string) bool {
		for _, x := range roles[role] {
			if x == c {
				return true
			}
		}
		return false
	}
	// 报障人不该有这个入口，也不该因为 ticket:write 的同义派生而拿到模板码。
	if holds(domainrole.EndUser, "ticket_template:read") {
		t.Errorf("end_user 持有 ticket_template:read，模板配置入口会回到报障人侧边栏")
	}
	// 真正维护模板的角色必须持字面码，否则菜单与接口同码但仍无人可见。
	for _, role := range []string{domainrole.Admin, domainrole.ITAdmin, domainrole.ServiceCatalogAdmin} {
		if !holds(role, "ticket_template:read") {
			t.Errorf("角色 %q 不持有 ticket_template:read，工单模板页对完全没有入口", role)
		}
	}
}

// 工单规则配置页的菜单归属。
//
// 三处入口曾分挂 ticket:read（人人有码，接口却拒绝）与 workflow:write（租管没有该码），
// 而接口要求 system_config:*：菜单可见性、读接口、写接口三套口径。
// 现在菜单码取该配置面的写码——这些页面是管理页，只读角色拿到入口后
// 每个增删改按钮都会 403，属于「菜单可见但接口拒绝」的老缺陷。
func TestMenuBaseline_RuleConfigMenusUseRuleCodes(t *testing.T) {
	want := map[string]string{
		"/workflow/automation":            "automation_rule:write",
		"/admin/tickets/automation-rules": "automation_rule:write",
		"/admin/tickets/assignment-rules": "assignment_rule:write",
	}
	menuCode := map[string]string{}
	for _, spec := range menubaseline.MenuDefinitions() {
		if _, ok := want[spec.Path]; ok {
			menuCode[spec.Path] = spec.PermissionCode
		}
	}
	for path, code := range want {
		got, ok := menuCode[path]
		if !ok {
			t.Fatalf("菜单基线缺少 %s 条目", path)
		}
		if got != code {
			t.Errorf("菜单 %s 的权限码是 %q，应为 %q", path, got, code)
		}
	}

	// 拿到管理页入口的角色必须同时能加载页面（列表接口用读码）。
	readOf := map[string]string{"automation_rule:write": "automation_rule:read", "assignment_rule:write": "assignment_rule:read"}
	for role, codes := range authz.BuiltinRolePermissionCodes() {
		holds := func(code string) bool {
			for _, c := range codes {
				if c == code {
					return true
				}
			}
			return false
		}
		for writeCode, readCode := range readOf {
			if holds(writeCode) && !holds(readCode) {
				t.Errorf("角色 %q 持有 %s 却缺少 %s，规则配置菜单可见但页面加载即 403", role, writeCode, readCode)
			}
		}
	}

	// 运营职责角色必须真的看得到：租管与 it_admin。
	roles := authz.BuiltinRolePermissionCodes()
	for _, role := range []string{domainrole.Admin, domainrole.ITAdmin} {
		for _, code := range []string{"automation_rule:write", "assignment_rule:write"} {
			found := false
			for _, c := range roles[role] {
				if c == code {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("角色 %q 不持有 %s，规则配置页面对其完全没有入口", role, code)
			}
		}
	}
}

// 工单统计页的菜单权限码。
//
// 主数据源已收敛为 GET /api/v1/tickets/stats（ticket:read，随登录者行级数据范围收窄），
// 但同页的「深度分析」与「导出」走 POST /tickets/analytics/{deep,export}
// （middleware/rbac_precheck_gen.go：report:read / ticket:export）。
// 菜单按页面最高要求的入口取 report:read：挂在 ticket:read 上时坐席看得到入口、
// 点进去深度分析就是 code 2003（2026-10-24 本地生产栈实测），页面再把 403 渲染成全 0。
// 坐席视角的统计入口是独立工作面（其数据范围本就只有本人可见工单），不在本条断言范围内。
func TestMenuBaseline_TicketAnalyticsMenuUsesReportRead(t *testing.T) {
	var code string
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.Path == "/tickets/analytics" {
			code = spec.PermissionCode
		}
	}
	if code == "" {
		t.Fatalf("菜单基线缺少 /tickets/analytics 条目")
	}
	if code != "report:read" {
		t.Errorf("菜单 /tickets/analytics 的权限码是 %q，应为页面数据源要求的 report:read", code)
	}

	holds := func(role, c string) bool {
		for _, x := range authz.BuiltinRolePermissionCodes()[role] {
			if x == c {
				return true
			}
		}
		return false
	}
	// 报表页要有真正的读者，否则改码等于把页面藏起来。
	for _, role := range []string{domainrole.Admin, domainrole.ITAdmin, domainrole.Manager} {
		if !holds(role, "report:read") {
			t.Errorf("角色 %q 不持有 report:read，工单统计页对其完全没有入口", role)
		}
	}
	// 反向锁：不要为了让坐席看得懂这个页面而给他们补 report:read——
	// 那会连带放开整个报表中心。坐席视角的统计入口是独立工作面，不在本条断言范围内。
	if holds(domainrole.Agent, "report:read") {
		t.Errorf("agent 持有 report:read，报表中心整套页面会一起进入坐席侧边栏")
	}
}

// 系统管理子树的权限码单轨。
//
// 菜单曾声明 system:write / system:read，而这两枚码只有 sysadmin 持有；其余角色
// 能看见这棵树全靠 menu_service 的 system→system_config 资源别名兜着——声明码与
// 真实可见性来源不一致（审计 3.2-⑤）。现在统一到租户配置域 system_config:*，
// 平台级运维端点（readiness/operations/timers）才继续用 system:*。
func TestMenuBaseline_SystemMenusUseConfigCodes(t *testing.T) {
	want := map[string]string{
		"/admin":               "system_config:read",
		"/admin/overview":      "system_config:read",
		"/admin/tenants":       "tenant:read",
		"/admin/system-config": "system_config:read",
		"/admin/vector-store":  "system_config:read",
		"/admin/tags":          "system_config:read",
		"/admin/capabilities":  "system_config:read",
		"/admin/menus":         "system_config:write",
	}
	got := map[string]string{}
	for _, spec := range menubaseline.MenuDefinitions() {
		if _, ok := want[spec.Path]; ok {
			got[spec.Path] = spec.PermissionCode
		}
	}
	for path, code := range want {
		if got[path] != code {
			t.Errorf("菜单 %s 的权限码是 %q，应为 %q", path, got[path], code)
		}
	}

	// 反向锁：基线里不得再出现 system:read / system:write —— 那是平台运维码，
	// 一旦回到菜单层，租管/it_admin 又会「看得到入口、点进去 403」。
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.PermissionCode == "system:read" || spec.PermissionCode == "system:write" {
			t.Errorf("菜单 %q (%s) 使用平台运维码 %q：租户配置页应使用 system_config:*", spec.Name, spec.Path, spec.PermissionCode)
		}
	}
}

// 报表中心的权限码。
//
// dashboard:read 是全角色基线（服务台落地页需要它），拿它当报表菜单码等于
// 把整套报表入口发给最终用户（审计遗留项 6）。报表是管理/分析面，取 report:read，
// 与 /reports/* 接口同码。
func TestMenuBaseline_ReportsMenuUsesReportRead(t *testing.T) {
	var code string
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.Path == "/reports" {
			code = spec.PermissionCode
		}
	}
	if code == "" {
		t.Fatalf("菜单基线缺少 /reports 条目")
	}
	if code != "report:read" {
		t.Errorf("菜单 /reports 的权限码是 %q，应为 report:read", code)
	}

	holds := func(role, c string) bool {
		for _, x := range authz.BuiltinRolePermissionCodes()[role] {
			if x == c {
				return true
			}
		}
		return false
	}
	if holds(domainrole.EndUser, "report:read") {
		t.Errorf("end_user 持有 report:read，报表中心会回到最终用户侧边栏")
	}
	if holds(domainrole.Technician, "report:read") {
		t.Errorf("technician 持有 report:read，二线技术员侧边栏会出现整套报表入口")
	}
	for _, role := range []string{domainrole.Admin, domainrole.ITAdmin, domainrole.Manager} {
		if !holds(role, "report:read") {
			t.Errorf("角色 %q 不持有 report:read，报表中心对其完全没有入口", role)
		}
	}
}

// 工作流子菜单按「配置面 → 监控面」聚簇（2026-11-19 引导式收敛）。
//
// 配置面（工作流配置/流程设计器/版本管理/审批链配置/流程触发器）的 SortOrder
// 必须整体落在监控面（监控仪表盘/流程实例/节点瓶颈/流程 SLA 监控/操作日志）之前，
// 避免两类入口再次交错，让用户在侧边栏先看到「怎么配」再看到「怎么看」。
func TestMenuBaseline_WorkflowConfigBeforeMonitoring(t *testing.T) {
	configPaths := map[string]bool{
		"/admin/workflows":       true,
		"/workflow/designer":     true,
		"/workflow/versions":     true,
		"/admin/approval-chains": true,
		"/workflow/automation":   true,
	}
	monitorPaths := map[string]bool{
		"/workflow/dashboard":   true,
		"/workflow/instances":   true,
		"/workflow/bottlenecks": true,
		"/workflow/sla":         true,
		"/workflow/audit":       true,
	}
	maxConfig := -1
	minMonitor := 1 << 30
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.ParentPath != "/workflow" {
			continue
		}
		if configPaths[spec.Path] && spec.SortOrder > maxConfig {
			maxConfig = spec.SortOrder
		}
		if monitorPaths[spec.Path] && spec.SortOrder < minMonitor {
			minMonitor = spec.SortOrder
		}
	}
	if maxConfig < 0 || minMonitor == 1<<30 {
		t.Fatalf("工作流配置面或监控面菜单缺失（maxConfig=%d minMonitor=%d）", maxConfig, minMonitor)
	}
	if maxConfig >= minMonitor {
		t.Errorf("工作流配置面最大 SortOrder %d 应小于监控面最小 SortOrder %d（配置应先于监控）", maxConfig, minMonitor)
	}
}

// 「客户与合同」的父子语义。
//
// 父级曾是「邮件报障」（AI 报障入口），子项却是客户资料/支持合同/来源组织/值班排班。
// 现在父级改名「客户与合同」只承载客户主数据；值班排班归事件管理（响应排班）。
func TestMenuBaseline_CustomerContractChildren(t *testing.T) {
	children := map[string]string{} // path -> parent path
	names := map[string]string{}
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.ParentPath == "/email-intake" {
			children[spec.Path] = spec.ParentPath
			names[spec.Path] = spec.Name
		}
	}
	// 客户主数据子页使用语义化顶级 URL（/customers /support-contracts /source-organizations），
	// 仍挂在「客户与合同」父菜单下，避免 /email-intake/xxx 把客户主数据藏进报障入口。
	// 2026-11-23 低风险收敛：MSP 客户管理（/msp）与其分配页（/msp/management）平铺到同一父级，
	// 二者 path 前缀 /msp 仍受 filterMSPMenus 门控，与非 MSP 租户无关。
	want := []string{
		"/customers", "/support-contracts", "/source-organizations",
		"/msp", "/msp/management",
	}
	if len(children) != len(want) {
		t.Errorf("/email-intake 下有 %d 个子项（%v），应为 %d 个（3 客户主数据 + 2 MSP 平铺）", len(children), names, len(want))
	}
	for _, p := range want {
		if _, ok := children[p]; !ok {
			t.Errorf("/email-intake 缺少子项 %s", p)
		}
	}
	if _, ok := children["/on-call"]; ok {
		t.Errorf("值班排班仍挂在客户主数据下：它是事件响应排班，应归事件管理")
	}

	var onCallParent string
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.Path == "/on-call" {
			onCallParent = spec.ParentPath
		}
	}
	if onCallParent != "/incidents" {
		t.Errorf("值班排班的父菜单是 %q，应为 /incidents", onCallParent)
	}
}

// 「AI 中心」一级导航退役与三个 AI 能力页按业务归位（2026-11-21 方案 A）。
//
// 一级导航按技术（AI）而非业务任务组织，且与顶栏全局「AI 助手」指向同一
// /ai/chat 页面，属于重复入口。三个真实能力页按使用者与业务对象挂回
// /tickets、/approvals、/audit-logs，权限码 ai:read 与页面路由零改动。
// 存量库旧一级行由 migrations/20261121_retire_ai_center_menu.sql 停用，
// 三行子菜单的更名与重挂由 upsertBaselineMenu 按 (tenantID,path) 自动完成。
func TestMenuBaseline_AICenterRetiredAndCapabilitiesRehomed(t *testing.T) {
	byPath := map[string]menubaseline.MenuSpec{}
	for _, spec := range menubaseline.MenuDefinitions() {
		if _, dup := byPath[spec.Path]; dup {
			t.Errorf("菜单基线出现重复 path %s", spec.Path)
		}
		byPath[spec.Path] = spec
	}
	if spec, ok := byPath["/ai/chat"]; ok {
		t.Errorf("菜单基线仍有 /ai/chat（%q）：一级技术聚合入口已退役，问答只保留顶栏全局入口", spec.Name)
	}

	want := map[string]struct{ name, parent string }{
		"/tickets/ai-create": {name: "AI 创建工单", parent: "/tickets"},
		"/ai/approval":       {name: "工具调用审批", parent: "/approvals"},
		"/ai/audit":          {name: "AI 效果评估", parent: "/audit-logs"},
	}
	for path, w := range want {
		spec, ok := byPath[path]
		if !ok {
			t.Errorf("菜单基线缺少 %s：AI 能力页归位后不应丢失入口", path)
			continue
		}
		if spec.Name != w.name {
			t.Errorf("菜单 %s 的名称是 %q，应为 %q", path, spec.Name, w.name)
		}
		if spec.ParentPath != w.parent {
			t.Errorf("菜单 %s 的父级是 %q，应为 %q（按业务归位，不是技术聚合）", path, spec.ParentPath, w.parent)
		}
		if spec.PermissionCode != "ai:read" {
			t.Errorf("菜单 %s 的权限码是 %q，应保持不变 ai:read", path, spec.PermissionCode)
		}
	}

	// 反向锁：三个业务父级必须真实存在于基线，否则重挂会得到悬挂父级。
	for _, parent := range []string{"/tickets", "/approvals", "/audit-logs"} {
		if _, ok := byPath[parent]; !ok {
			t.Errorf("业务父级菜单 %s 不存在，子菜单重挂后不可达", parent)
		}
	}
}

// 菜单收敛棘轮（2026-11-23）：顶级菜单从 29 收敛到 22，防止再次平铺膨胀。
//
// 收敛只改 ParentPath、不改 path：存量库靠 upsertBaselineMenu 按 (tenantID, path)
// 自动重挂，无需 SQL 迁移。因此这里锁三件事——
//  1. 顶级数量与总数：22 顶级 / 101 总条目；
//  2. 前端只渲染两级（MenuItems.tsx renderMenuItems 的 child 无 children），
//     任何 ParentPath 都必须是顶级菜单，杜绝三级菜单静默消失；
//  3. path 唯一，避免 upsert 按 path 覆盖导致两处入口指向同一行。
func TestMenuBaseline_ConsolidationRatchet(t *testing.T) {
	specs := menubaseline.MenuDefinitions()
	const wantTotal = 101
	const wantTopLevel = 22
	if len(specs) != wantTotal {
		t.Errorf("菜单基线共 %d 条，应为 %d 条（收敛只改归属，不增删条目）", len(specs), wantTotal)
	}

	byPath := make(map[string]menubaseline.MenuSpec, len(specs))
	for _, spec := range specs {
		if _, dup := byPath[spec.Path]; dup {
			t.Errorf("菜单基线出现重复 path %s", spec.Path)
		}
		byPath[spec.Path] = spec
	}

	topLevel := make(map[string]bool)
	for _, spec := range specs {
		if spec.ParentPath == "" {
			topLevel[spec.Path] = true
		}
	}
	if len(topLevel) != wantTopLevel {
		t.Errorf("顶级菜单共 %d 棵，应为 %d 棵（收敛棘轮）", len(topLevel), wantTopLevel)
	}

	for _, spec := range specs {
		if spec.ParentPath == "" {
			continue
		}
		if !topLevel[spec.ParentPath] {
			t.Errorf("菜单 %s 的父级 %s 不是顶级菜单（前端只渲染两级，三级会被静默丢弃）", spec.Path, spec.ParentPath)
		}
		if spec.ParentPath == spec.Path {
			t.Errorf("菜单 %s 的父级指向自身", spec.Path)
		}
	}
}

// 本次低风险收敛的归属锁定：只并同权限码 / 同能力门控的近亲，防止后续会话把
// 跨权限或跨桶的菜单塞进同一父级，制造「看得到点不动」或能力未就绪时的空入口。
func TestMenuBaseline_LowRiskRehomeAssignments(t *testing.T) {
	want := map[string]string{
		"/workbench":        "/dashboard",        // 同 dashboard:read
		"/my-requests":      "/service-requests", // 同 service_request:read
		"/noc":              "/incidents",        // 同 incident:read，事件运营视图
		"/improvements":     "/problems",         // 同 problem:read，问题驱动改进
		"/standard-changes": "/changes",          // 同 change:read，变更模板
		"/installations":    "/marketplace",      // 同 marketplace:read + 同 marketplace capability
		"/msp":              "/email-intake",     // 客户主数据域；MSP 过滤按 path 前缀，与层级无关
		"/msp/management":   "/email-intake",     // 平铺避免三级
	}
	for _, spec := range menubaseline.MenuDefinitions() {
		if expected, ok := want[spec.Path]; ok && spec.ParentPath != expected {
			t.Errorf("菜单 %s 的父级是 %q，应为 %q（低风险收敛锁定）", spec.Path, spec.ParentPath, expected)
		}
	}
	for path := range want {
		found := false
		for _, spec := range menubaseline.MenuDefinitions() {
			if spec.Path == path {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("收敛目标菜单 %s 已不存在", path)
		}
	}
}

// 页面名与真实内容对齐（2026-11-24）：/cmdb/registry 此前叫「服务图谱」，但页面
// 实际是发现源 / 云服务 / 云账号 / 发现历史 / 待建账资源的登记表，既没有服务，
// 也没有图谱。「服务图谱」这个名字把运维引向拓扑页找不到的东西，属于名实不符。
//
// 真正的图在 /cmdb/relationships（关系管理）与 /cmdb/topology（拓扑图）。
// 这里钉住新名与描述，并断言旧名不再复活——改名走 (tenantID,path) upsert 自动
// 传播到存量库，因此不需要 SQL 迁移。
func TestMenuBaseline_DiscoveryRegistryNaming(t *testing.T) {
	var found bool
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.Path != "/cmdb/registry" {
			continue
		}
		found = true
		if spec.Name != "发现注册中心" {
			t.Errorf("/cmdb/registry 的菜单名是 %q，应为 %q（页面是发现源/云账号登记表，非图谱）", spec.Name, "发现注册中心")
		}
		if spec.ParentPath != "/cmdb" {
			t.Errorf("/cmdb/registry 的父级是 %q，应为 /cmdb", spec.ParentPath)
		}
		if spec.PermissionCode != "cmdb:read" {
			t.Errorf("/cmdb/registry 的权限码是 %q，应保持 cmdb:read", spec.PermissionCode)
		}
	}
	if !found {
		t.Fatal("菜单基线缺少 /cmdb/registry")
	}

	// 旧名不得复活（含同义的技术腔「Service Graph」）
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.Name == "服务图谱" || strings.Contains(spec.Name, "Service Graph") {
			t.Errorf("菜单 %s 仍使用名实不符的旧名 %q", spec.Path, spec.Name)
		}
	}
}

// TestMenuBaseline_MajorIncidentNaming 锁住 /noc 的名称与页面标题一致。
//
// 此前该页有三个名字：菜单「NOC 作战室」、页面标题「NOC 工作台」、
// Description「重大事件作战室」。三者指向同一页，且「作战室」是装饰性比喻，
// 读不出这一页到底做什么。页面实际行为是按 priority=重大 过滤事件、
// 展示处置进展与当前负责人（internal/services/incident_service_test.go 的
// MajorIncidentFilter 用例锁此语义），故统一为「重大事件」。
func TestMenuBaseline_MajorIncidentNaming(t *testing.T) {
	var found bool
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.Path != "/noc" {
			continue
		}
		found = true
		if spec.Name != "重大事件" {
			t.Errorf("/noc 的菜单名是 %q，应为 %q（与页面标题一致）", spec.Name, "重大事件")
		}
		if strings.Contains(spec.Name, "作战室") {
			t.Errorf("/noc 的菜单名 %q 含装饰性比喻「作战室」", spec.Name)
		}
		if spec.ParentPath != "/incidents" {
			t.Errorf("/noc 的父级是 %q，应为 /incidents（事件域的运营视图）", spec.ParentPath)
		}
		if spec.PermissionCode != "incident:read" {
			t.Errorf("/noc 的权限码是 %q，应保持 incident:read", spec.PermissionCode)
		}
	}
	if !found {
		t.Fatal("菜单基线缺少 /noc")
	}

	// 整个菜单词表里不得再有「作战室」——这条对新增菜单同样生效，
	// 避免同类装饰词从别处再漏进来。
	for _, spec := range menubaseline.MenuDefinitions() {
		if strings.Contains(spec.Name, "作战室") || strings.Contains(spec.Description, "作战室") {
			t.Errorf("菜单 %s（%q）仍在文案里使用「作战室」", spec.Path, spec.Name)
		}
	}
}

// 工单类型配置页的「菜单闸」与「接口闸」必须各归其位（AUDIT-010 回归）：
//   - 菜单 /tickets/types 是配置面（新建/启停/归档），用 ticket_type:manage，
//     只读角色不该看到一个写操作全 403 的空壳页；
//   - 类型列表/详情 GET /ticket-types 用 ticket_type:read，服务目录管理员
//     （有 manage 无 ticket:read）才能加载自己的配置页；
//   - 持 ticket:read 的建单角色必须同时持 ticket_type:read，否则建单页
//     类型下拉变空、保存时类型恒未选。
//
// 菜单隐藏与接口禁止是两件事：这里只对齐「谁能看到入口」与「谁能读到那份数据」，
// 绝不通过放宽接口权限来迁就菜单，也不通过隐藏菜单来替代接口鉴权。
func TestMenuBaseline_TicketTypeConfigMenuAndReadCodes(t *testing.T) {
	var menuCode string
	for _, spec := range menubaseline.MenuDefinitions() {
		if spec.Path == "/tickets/types" {
			menuCode = spec.PermissionCode
		}
	}
	if menuCode != "ticket_type:manage" {
		t.Errorf("菜单 /tickets/types 的权限码是 %q，应为配置面读写入口 ticket_type:manage", menuCode)
	}

	roles := authz.BuiltinRolePermissionCodes()
	holds := func(role, code string) bool {
		for _, c := range roles[role] {
			if c == code {
				return true
			}
		}
		return false
	}

	if holds(string(domainrole.EndUser), "ticket_type:manage") {
		t.Error("end_user 持有 ticket_type:manage：工单类型配置页会回到报障人侧边栏")
	}
	for role, codes := range roles {
		hasManage := holds(role, "ticket_type:manage")
		if hasManage && !holds(role, "ticket_type:read") {
			t.Errorf("角色 %q 持 manage 却缺 read：配置页菜单可见但列表接口 403", role)
		}
		for _, c := range codes {
			if c == "ticket:read" && !holds(role, "ticket_type:read") {
				t.Errorf("角色 %q 持 ticket:read 却缺 ticket_type:read：建单页类型下拉会变空", role)
			}
		}
	}
}
