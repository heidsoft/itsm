// Package datascope 提供跨域复用的行级数据权限（DataScope）原语。
//
// 该模式最初在 ticket 域落地（repository/ticket，阻断8 修复）：普通角色
// 只能看到本人创建或分配给自己的单据，管理角色可见全租户。此处将其抽离为
// 共享包，供 change/incident/problem/release/service_request 等域统一接入，
// 避免每个域各写一份枚举与角色判定。
package datascope

import (
	"itsm-backend/domain/role"
	"itsm-backend/ent"
	"itsm-backend/ent/ticket"
)

// DataScope 行级数据权限范围。
type DataScope int

const (
	// DataScopeAll 全租户可见（词表见 domain/role.IsAdminLike）。
	DataScopeAll DataScope = iota
	// DataScopeDepartment 仅可见本部门数据（需部门树查询支持）。
	DataScopeDepartment
	// DataScopeOwnedOrAssigned 仅可见本人创建或分配给本人的单据（end_user/agent）。
	DataScopeOwnedOrAssigned
	// DataScopeOwnedOrAssignedOrUnclaimed 在 OwnedOrAssigned 之上放开本租户的
	// **未分配**单据（assignee_id IS NULL）。
	//
	// 为什么需要这一档（2026-12-08）：工单列表用 OwnedOrAssigned 收窄是对的
	// （他人正在处理的单据不该随便看），但它把「还没人接的单子」也一起挡掉了。
	// 结果是坐席在标准流程里**全程无单可接**——列表里没有、流程待办里没有、
	// 「待领取」也没有，一线接单角色成了旁观者。这不是权限收紧，是权限过紧：
	// 它保护的是「归属」，而无人归属的单子恰恰是需要被认领的那一半。
	//
	// 适用条件（调用方负责）：当前主体必须持有 ticket:assign（即「可以接单」），
	// 由 datascope.ClaimableScope 统一判定，不要在各域自行推断。
	// 未分配单据不含任何人的归属信息，因此放开它不会让别人正在处理的单据暴露；
	// 「他人已认领」仍然落在 OwnedOrAssigned 的可见范围内，边界不变。
	DataScopeOwnedOrAssignedOrUnclaimed
)

// MaxReportTickets 是报表读面单次查询的工单上限。此前该常量只定义在
// service/analytics_service.go，域包迁入 SLA 预测能力后若各自复制一份，
// 两处上限会悄悄漂移（一边放宽即绕过内存保护）；此处作为唯一源，共享层与
// 域包都引用同一常量。
const MaxReportTickets = 50000

// ViewerTicketScope 把「全租户可见 / 按角色收窄」的看板口径解析为 DataScope。
// 与 MaxReportTickets 同理：service/dashboard_service.go 的 ticketScope 与
// handlers/sla 的预测读面必须共用同一判定，避免两个读面权限口径分叉。
func ViewerTicketScope(scopeAll bool, role string) DataScope {
	if scopeAll {
		return DataScopeAll
	}
	return ForTicketReader(role)
}

// ParseDataScope 从 ent Role 的 data_scope 字段解析 DataScope 常量。
// 未知值默认返回 DataScopeOwnedOrAssigned（安全收窄）。
func ParseDataScope(dataScope string) DataScope {
	switch dataScope {
	case "all":
		return DataScopeAll
	case "department":
		return DataScopeDepartment
	case "owner":
		return DataScopeOwnedOrAssigned
	default:
		// 未知值安全收窄
		return DataScopeOwnedOrAssigned
	}
}

// FromRoleEntity 从 ent Role 实体获取 DataScope。
func FromRoleEntity(r *ent.Role) DataScope {
	if r == nil {
		return DataScopeOwnedOrAssigned
	}
	// role.DataScope 是 role.DataScope 类型，转换为 string 再解析
	return ParseDataScope(string(r.DataScope))
}

// IsDataScopeAllRole 判断角色是否拥有全租户可见权限（DataScopeAll）。
// 管理角色（super_admin/admin/manager/sysadmin/audit_admin）可见全租户数据，
// 其余角色（end_user/agent 等）只能查看本人创建或分配给自己的数据。
// 未知/空角色按非全量处理（安全默认：收窄而非放宽）。
// 词表单一源：domain/role.IsAdminLike。
func IsDataScopeAllRole(r string) bool {
	return role.IsAdminLike(r)
}

// department 档只由 Role.data_scope 字段显式配置（见 ParseDataScope），
// 不从角色码推断：主角色词表是封闭的，部门范围属于租户级配置。

// ForTicketReader 返回某角色读取工单数据时的行级范围，是「谁能看到哪些工单」的唯一判定。
//
// 工单列表、工单统计卡片与工作台 KPI 必须共用它：三处口径不一致时，坐席会看到
// 「待处理 12」却在下钻列表里找不到这 12 张单（2026-10-20 生产实测）。
func ForTicketReader(role string) DataScope {
	if IsDataScopeAllRole(role) {
		return DataScopeAll
	}
	return DataScopeOwnedOrAssigned
}

// ClaimableScope 在 ForTicketReader 的结果上叠加「可接单」能力，得到工单读取范围。
//
// 只有同时满足「非全量」且「持有 ticket:assign」的角色才升到
// DataScopeOwnedOrAssignedOrUnclaimed——也就是 agent 这类一线接单角色。
//
// 为什么不直接改 ForTicketReader：那个函数只按角色码推断，而 ticket:assign
// 是**权限码**（可由租户在 RBAC 后台授予/撤销，附加角色也能带来）。按角色码
// 硬编码「agent 可见未分配」会让租户撤销 agent 的 assign 权限后，坐席仍然看得见
// 待领取队列却点不动「认领」——列表里有一堆自己没权限处理的单子，比看不见更糟。
// 因此本函数必须拿到**运行期判定结果**，而不是靠角色名猜。
//
// canClaim=false（含判定不可读）时退回 OwnedOrAssigned：能力读不出来就不放宽，
// 与 datascope 其余入口的 fail-closed 方向保持一致。
func ClaimableScope(role string, canClaim bool) DataScope {
	base := ForTicketReader(role)
	if base == DataScopeAll {
		// 管理角色本来就看全租户，无需叠加。
		return DataScopeAll
	}
	// 空角色一律不放宽：身份不完整不构成可见性依据。
	//
	// 今天的生产调用方（handlers/ticket.canClaimTicket）走 AuthorizeResource，
	// 它对空 roles 已返回 false，所以这行在当前接线上是冗余的。仍然显式写出，
	// 是因为本函数是**可被任意调用方复用的公共原语**：只要有一个调用方直接传
	// canClaim=true 而忘了校验角色，就会在本租户内放开未分配单。宁可让这里
	// 冗余一次，也不要把「越权」寄托在调用方的自觉上。
	if role == "" {
		return base
	}
	if !canClaim {
		return base
	}
	return DataScopeOwnedOrAssignedOrUnclaimed
}

// ForCIReader 返回某角色读取 CI（配置项）时的行级范围。
//
// 与 ForTicketReader 同构但刻意分开命名：工单与资产的角色判定今天是同一套
// （管理角色全量、其余收窄），但二者的收窄依据完全不同——工单靠创建人/受理人，
// CI 靠 owner_id/department_id。合成一个函数会让「改工单口径顺手改了资产口径」
// 这类跨域误伤无法被 review 拦住；分开命名后，任何一侧的调整都必须显式改名。
//
// 治理看板不调用本函数（用户拍板：治理是全局质量视图，见 ListCIsForGovernance），
// 只有业务读面（列表/拓扑/影响分析）用它。
func ForCIReader(role string) DataScope {
	if IsDataScopeAllRole(role) {
		return DataScopeAll
	}
	return DataScopeOwnedOrAssigned
}

// CanWriteResource 判定 actor 是否可对单据执行写/删操作（行级写权限）。
//
// 原则：写权限 ⊆ 读权限。DataScope 决定读不到的单据，同样不允许写/删：
//   - 管理角色（IsDataScopeAllRole → domain/role.IsAdminLike）全租户可写；
//   - 其余角色仅 owner（创建人/报告人）或当前受理人可写。
//
// ownerID 为单据的归属人字段（ticket.RequesterID / change.CreatedBy /
// problem.CreatedBy / incident.ReporterID）；assigneeID 可为 nil（未分配）。
// actorID <= 0 视为无有效身份，按拒绝处理（安全收窄）。
func CanWriteResource(actorID int, actorRole string, ownerID int, assigneeID *int) bool {
	if IsDataScopeAllRole(actorRole) {
		return true
	}
	if actorID <= 0 {
		return false
	}
	if actorID == ownerID {
		return true
	}
	if assigneeID != nil && *assigneeID > 0 && actorID == *assigneeID {
		return true
	}
	return false
}

// ApplyTicketFilter 将 DataScope 过滤器应用到 ticket 查询。
// query 为 ent Ticket 查询，userID 为当前用户 ID，departmentID 为用户所属部门。
//
// 示例:
//
//	query := client.Ticket.Query()
//	query = datascope.ApplyTicketFilter(query, 123, 456, DataScopeOwnedOrAssigned)
func ApplyTicketFilter(query *ent.TicketQuery, userID, departmentID int, ds DataScope) *ent.TicketQuery {
	switch ds {
	case DataScopeAll:
		// 无过滤，全量
		return query
	case DataScopeDepartment:
		// 本人创建 或 本部门
		if userID <= 0 {
			return query.Where(ticket.IDEQ(-1)) // 安全收窄
		}
		return query.Where(ticket.Or(
			ticket.RequesterID(userID),
			ticket.DepartmentID(departmentID),
		))
	case DataScopeOwnedOrAssigned:
		// 本人创建 或 分配给本人
		if userID <= 0 {
			return query.Where(ticket.IDEQ(-1)) // 安全收窄
		}
		return query.Where(ticket.Or(
			ticket.RequesterID(userID),
			ticket.AssigneeID(userID),
		))
	default:
		// 未知 scope 安全收窄
		return query.Where(ticket.IDEQ(-1))
	}
}
