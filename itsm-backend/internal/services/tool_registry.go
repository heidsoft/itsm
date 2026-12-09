package service

import (
	"context"
	"fmt"
	"strings"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/citype"
	"itsm-backend/ent/ticket"
	"itsm-backend/internal/datascope"
)

type ToolDefinition = dto.ToolDefinition

// ErrRAGUnavailable 表示 RAG 检索服务未装配，SOP 起草等依赖知识库的工具须明确失败，
// 而不是解引用 nil 崩溃。与 handlers/ai 的同名 sentinel 各自独立（跨包同名不共享 errors.Is）。
var ErrRAGUnavailable = fmt.Errorf("rag retrieval service unavailable")

type ToolRegistry struct {
	rag            *RAGService
	incident       *IncidentService
	cmdb           *ConfigurationItemService
	ciRelationship *CIRelationshipService
	client         *ent.Client
	ticket         *TicketService
	ticketType     *TicketTypeService
	impactExplain  *ImpactExplanationService
}

func NewToolRegistry(rag *RAGService, incident *IncidentService, cmdb *ConfigurationItemService, client *ent.Client) *ToolRegistry {
	return &ToolRegistry{rag: rag, incident: incident, cmdb: cmdb, client: client}
}

// SetTicketService / SetTicketTypeService 注入写工具所需的领域服务。
// 采用 setter 而非构造函数参数，避免破坏既有 NewToolRegistry(nil,...) 测试调用，
// 也便于在 bootstrap 中按依赖就绪顺序分别装配（ticketType 在 ticket 之后构造）。
func (t *ToolRegistry) SetTicketService(s *TicketService)         { t.ticket = s }
func (t *ToolRegistry) SetTicketTypeService(s *TicketTypeService) { t.ticketType = s }
func (t *ToolRegistry) SetCIRelationshipService(s *CIRelationshipService) {
	t.ciRelationship = s
}

// SetImpactExplainer 注入影响分析 AI 解释服务（可选注入，未注入时不报错）
func (t *ToolRegistry) SetImpactExplainer(s *ImpactExplanationService) { t.impactExplain = s }

// GetTool 按名称查找工具定义，找不到返回 nil
// AI 工具 RBAC 校验入口需要查询 ToolDefinition.Resource/Action
func (t *ToolRegistry) GetTool(name string) *ToolDefinition {
	for _, td := range t.ListTools() {
		if td.Name == name {
			tdCopy := td
			return &tdCopy
		}
	}
	return nil
}

// canExecuteWriteTool 判断某工具的领域依赖是否已注入。
// 写工具要求对应领域服务就绪；未注入时工具执行会明确失败，而不是静默成功。
func (t *ToolRegistry) canExecuteWriteTool(name string) bool {
	td := t.GetTool(name)
	if td == nil || td.ReadOnly {
		return false
	}
	switch name {
	case "create_ticket", "update_ticket":
		return t.ticket != nil
	case "create_ticket_type":
		return t.ticketType != nil
	case "link_ticket_ci":
		return t.cmdb != nil
	case "create_ci_relationship", "delete_ci_relationship":
		return t.cmdb != nil && t.ciRelationship != nil
	default:
		return true
	}
}

// ListToolsForTenant 返回按租户动态化的工具清单。
// list_cis 的 ciType 枚举不再硬编码 5 值，
// 而是从该租户的 CIType 表实时读取——租户自定义类型（如 serverless）对 Agent 可见。
// 查询失败或无类型时静默回落到静态清单（fail-open 仅影响参数提示，不影响执行校验）。
func (t *ToolRegistry) ListToolsForTenant(ctx context.Context, tenantID int) []ToolDefinition {
	tools := t.ListTools()
	if t.client == nil {
		return tools
	}
	types, err := t.client.CIType.Query().
		Where(citype.TenantIDEQ(tenantID), citype.IsActiveEQ(true)).
		Order(ent.Asc(citype.FieldName)).
		Limit(50).
		All(ctx)
	if err != nil || len(types) == 0 {
		if err != nil {
			// 仅影响参数 schema 提示质量，降级为静态枚举
			// logger 未注入 ToolRegistry，保持静默（与 ListTools 同等约束）
			_ = err
		}
		return tools
	}
	enumVals := make([]any, 0, len(types))
	for _, ty := range types {
		enumVals = append(enumVals, ty.Name)
	}
	for i := range tools {
		if tools[i].Name != "list_cis" {
			continue
		}
		props, ok := tools[i].ArgsSchema["properties"].(map[string]interface{})
		if !ok {
			continue
		}
		if ct, ok := props["ciType"].(map[string]interface{}); ok {
			ct["enum"] = enumVals
		}
	}
	return tools
}

func (t *ToolRegistry) ListTools() []ToolDefinition {
	return []ToolDefinition{
		{
			Name:        "get_incident_stats",
			Description: "获取当前租户的事件统计",
			ReadOnly:    true,
			Resource:    "incident",
			Action:      "read",
			ArgsSchema: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{},
			},
			ResultSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"totalIncidents":    map[string]interface{}{"type": "integer"},
					"openIncidents":     map[string]interface{}{"type": "integer"},
					"resolvedIncidents": map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "list_kb",
			Description: "按关键词检索知识库文章（RAG 简化）",
			ReadOnly:    true,
			Resource:    "knowledge",
			Action:      "read",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"q":     map[string]interface{}{"type": "string"},
					"limit": map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 20},
				},
				"required": []string{"q"},
			},
			ResultSchema: map[string]interface{}{
				"type": "array",
			},
		},
		{
			Name: "get_kb_article",
			Description: "读取知识库文章的完整正文。检索结果只给片段（正文被截断），" +
				"当片段末尾带「...」或问题需要具体步骤/参数/例外条件时，用检索结果里的 id 调用本工具取全文。",
			ReadOnly: true,
			Resource: "knowledge",
			Action:   "read",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{
						"type":        "integer",
						"description": "文章 ID，来自 list_kb 或检索结果的 id 字段",
						"minimum":     1,
					},
				},
				"required": []string{"id"},
			},
			ResultSchema: map[string]interface{}{
				"type": "object",
			},
		},
		{
			Name:        "list_tickets",
			Description: "列出当前租户的工单（分页，按创建时间倒序）",
			ReadOnly:    true,
			Resource:    "ticket",
			Action:      "read",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"page":     map[string]interface{}{"type": "integer", "minimum": 1},
					"pageSize": map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 100},
				},
			},
			ResultSchema: map[string]interface{}{
				"type": "array",
			},
		},
		{
			Name:        "list_cis",
			Description: "列出配置项（CMDB）。支持按 CI 编号精确定位、按名称/资产标签/序列号模糊搜索与按类型过滤，用于定位受影响 IT 资产。ciType 枚举以 GET /cmdb/ontology 返回的租户实际类型为准",
			ReadOnly:    true,
			Resource:    "cmdb",
			Action:      "read",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"search":   map[string]interface{}{"type": "string", "description": "按名称/资产标签/序列号/厂商/云资源ID模糊搜索"},
					"ciNumber": map[string]interface{}{"type": "string", "description": "CI唯一编号精确匹配（如 CI-202609-000001），优先于 search，多轮对话间用它稳定定位同一资产"},
					"ciType":   map[string]interface{}{"type": "string", "description": "CI类型（租户自定义类型见 /cmdb/ontology）", "enum": []any{"cmdb_ci_server", "cmdb_ci_database", "cmdb_ci_vm_instance", "cmdb_ci_ip_switch", "cmdb_ci_ip_firewall", "cmdb_ci_kubernetes", "cmdb_ci_business_service"}},
					"limit":    map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 100},
					"offset":   map[string]interface{}{"type": "integer", "minimum": 0},
				},
			},
			ResultSchema: map[string]interface{}{
				"type": "array",
			},
		},
		{
			Name:        "get_ci_tickets",
			Description: "查询某个配置项（CI）上已关联的工单列表，用于影响面分析与重复报障判断：先用 list_cis 定位 ciId，再查该资产上的历史/在办工单",
			ReadOnly:    true,
			Resource:    "cmdb",
			Action:      "read",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"ciId":  map[string]interface{}{"type": "integer", "description": "配置项ID，先用 list_cis 定位"},
					"limit": map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 100},
				},
				"required": []string{"ciId"},
			},
			ResultSchema: map[string]interface{}{
				"type": "array",
			},
		},
		{
			Name:        "link_ticket_ci",
			Description: "将已存在的工单关联到 CMDB 配置项（需审批）：补建「工单 ↔ 受影响资产」本体关系，用于工单创建后才定位到具体设备的场景",
			ReadOnly:    false,
			Resource:    "cmdb",
			Action:      "write",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"ticketId": map[string]interface{}{"type": "integer", "description": "工单ID"},
					"ciId":     map[string]interface{}{"type": "integer", "description": "配置项ID，先用 list_cis 定位"},
				},
				"required": []string{"ticketId", "ciId"},
			},
			ResultSchema: map[string]interface{}{
				"type": "object",
			},
		},
		{
			Name:        "create_ticket",
			Description: "创建工单（需审批）。可传入 ciId 将工单关联到 CMDB 中受影响的配置项；ciId 应先通过 list_cis 定位",
			ReadOnly:    false,
			Resource:    "ticket",
			Action:      "write",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"title":        map[string]interface{}{"type": "string", "description": "工单标题"},
					"description":  map[string]interface{}{"type": "string", "description": "工单描述"},
					"priority":     map[string]interface{}{"type": "string", "enum": []any{"low", "medium", "high", "critical", "urgent"}, "description": "优先级，默认 medium"},
					"type":         map[string]interface{}{"type": "string", "description": "工单类型（如 incident/request/change）"},
					"category":     map[string]interface{}{"type": "string", "description": "工单分类"},
					"requesterId":  map[string]interface{}{"type": "integer", "description": "请求人用户 ID，缺省为当前调用者"},
					"assigneeId":   map[string]interface{}{"type": "integer", "description": "处理人用户 ID"},
					"ticketTypeId": map[string]interface{}{"type": "integer", "description": "工单类型配置 ID（见 /ticket-types）"},
					"ciId":         map[string]interface{}{"type": "integer", "description": "关联的配置项ID（CMDB 本体链路），先用 list_cis 定位"},
				},
				"required": []string{"title"},
			},
			ResultSchema: map[string]interface{}{
				"type": "object",
			},
		},
		{
			Name:        "update_ticket",
			Description: "更新工单（需审批）：按 ticketId 更新状态、优先级、处理人或解决说明",
			ReadOnly:    false,
			Resource:    "ticket",
			Action:      "write",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"ticketId":   map[string]interface{}{"type": "integer", "description": "工单 ID"},
					"status":     map[string]interface{}{"type": "string", "enum": []any{"new", "open", "assigned", "in_progress", "pending", "resolved", "closed", "cancelled", "approved", "rejected"}, "description": "目标状态；迁移合法性由服务端校验"},
					"priority":   map[string]interface{}{"type": "string", "enum": []any{"low", "medium", "high", "critical", "urgent"}},
					"resolution": map[string]interface{}{"type": "string", "description": "解决说明"},
					"assigneeId": map[string]interface{}{"type": "integer", "description": "处理人用户 ID"},
					"version":    map[string]interface{}{"type": "integer", "description": "工单版本号（乐观锁基线）。缺省时由服务端按发起时刻的当前版本补一份快照；显式提供则以你给的为准。该版本即审批与执行之间的 CAS 基线，工单在此期间被他人推进则执行报版本冲突并拒绝（不静默覆盖）"},
				},
				"required": []string{"ticketId"},
			},
			ResultSchema: map[string]interface{}{
				"type": "object",
			},
		},
		{
			Name:        "create_ticket_type",
			Description: "创建工单类型（需审批）：新增 ITSM 工单分类（如通用事件、数据库变更、账号权限申请），需提供 code 与 name",
			ReadOnly:    false,
			Resource:    "ticket_type",
			Action:      "write",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"code":            map[string]interface{}{"type": "string", "description": "工单类型编码，小写字母/数字/下划线，如 general_incident"},
					"name":            map[string]interface{}{"type": "string", "description": "工单类型名称，如 通用事件"},
					"description":     map[string]interface{}{"type": "string", "description": "类型说明"},
					"defaultPriority": map[string]interface{}{"type": "string", "enum": []any{"low", "medium", "high", "critical", "urgent"}},
					"icon":            map[string]interface{}{"type": "string"},
					"color":           map[string]interface{}{"type": "string"},
				},
				"required": []string{"code", "name"},
			},
			ResultSchema: map[string]interface{}{
				"type": "object",
			},
		},
		// ============================================================
		// CMDB AI 工具扩展 （get_ci / get_ci_relationships /
		//   create_ci_relationship / delete_ci_relationship / get_ci_impact）
		// 全部围绕 CI 业务编号（自然键）或多轮稳定的 ciId 提供，让 Agent
		// 能完整驱动 CMDB 拓扑编辑与影响面分析。
		// ============================================================
		{
			Name:        "get_ci",
			Description: "按 CI 编号或 ID 精确获取一个配置项（含完整字段与 1 跳关系摘要）。多轮对话中用 ciNumber 稳定定位同一资产，先 list_cis 拿到 ciNumber 再 get_ci 取详情最稳妥",
			ReadOnly:    true,
			Resource:    "cmdb",
			Action:      "read",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"ciNumber":      map[string]interface{}{"type": "string", "description": "CI 唯一业务编号（如 CI-202609-000001），与 ciId 二选一"},
					"ciId":          map[string]interface{}{"type": "integer", "description": "CI 数据库 ID，先用 list_cis 定位"},
					"withRelations": map[string]interface{}{"type": "boolean", "description": "是否返回 1 跳关系摘要（默认 true）"},
				},
			},
			ResultSchema: map[string]interface{}{
				"type": "object",
			},
		},
		{
			Name:        "get_ci_relationships",
			Description: "获取某 CI 的所有关系（出边 + 入边 + 类型汇总）。用于回答「这个资产依赖什么 / 被谁依赖」类问题",
			ReadOnly:    true,
			Resource:    "cmdb",
			Action:      "read",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"ciNumber":  map[string]interface{}{"type": "string", "description": "CI 唯一业务编号"},
					"ciId":      map[string]interface{}{"type": "integer", "description": "CI 数据库 ID"},
					"direction": map[string]interface{}{"type": "string", "enum": []any{"outgoing", "incoming", "both"}, "description": "出边/入边/双向，默认 both"},
				},
			},
			ResultSchema: map[string]interface{}{
				"type": "object",
			},
		},
		{
			Name:        "create_ci_relationship",
			Description: "在两个 CI 之间创建一条关系（需审批）。关系类型见 GET /cmdb/ontology#relationshipTypes 单一源；创建前必须先 list_cis 拿到 source/target 的 ciId。系统会自动判环（wouldCreateCycle）",
			ReadOnly:    false,
			Resource:    "cmdb",
			Action:      "write",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"sourceCiId":       map[string]interface{}{"type": "integer", "description": "源 CI ID"},
					"targetCiId":       map[string]interface{}{"type": "integer", "description": "目标 CI ID"},
					"relationshipType": map[string]interface{}{"type": "string", "description": "关系类型枚举（如 depends_on/hosts/connects_to/...）"},
					"strength":         map[string]interface{}{"type": "string", "enum": []any{"critical", "high", "medium", "low"}, "description": "关系强度（四级词表，与 DB enum 同源；默认 medium）"},
					"description":      map[string]interface{}{"type": "string", "description": "备注"},
				},
				"required": []string{"sourceCiId", "targetCiId", "relationshipType"},
			},
			ResultSchema: map[string]interface{}{
				"type": "object",
			},
		},
		{
			Name:        "delete_ci_relationship",
			Description: "删除一条 CI 关系（需审批）。仅传 relationshipId（先用 get_ci_relationships 查）",
			ReadOnly:    false,
			Resource:    "cmdb",
			Action:      "write",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"relationshipId": map[string]interface{}{"type": "integer", "description": "关系 ID"},
				},
				"required": []string{"relationshipId"},
			},
			ResultSchema: map[string]interface{}{
				"type": "object",
			},
		},
		{
			Name:        "get_ci_impact",
			Description: "对指定 CI 做影响分析（多跳上下游遍历）：返回上下游节点/距离/关系类型/风险等级/受影响工单与事件，用于回答「这个 CI 故障会影响哪些资产与服务」。hops=1 表示直接依赖与被依赖，hops=3 推荐用于深度分析（max=10）",
			ReadOnly:    true,
			Resource:    "cmdb",
			Action:      "read",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"ciNumber": map[string]interface{}{"type": "string", "description": "CI 唯一业务编号"},
					"ciId":     map[string]interface{}{"type": "integer", "description": "CI 数据库 ID"},
					"hops":     map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 10, "description": "BFS 跳数（默认 3）"},
				},
			},
			ResultSchema: map[string]interface{}{
				"type": "object",
			},
		},
		// -----------------------------------------------------------------
		// Phase B3'（2026-11-17）：DDL 审批流 AI 节点工具（骨架）。
		// 四个工具全部 ReadOnly=true：只读分析/分类/起草，不写业务状态，
		// 因此按 D4 决策免人工审批（RiskForAction(readOnly)=low→0 审批），
		// 但每次调用仍落 ToolInvocation 审计（含 ticketId/changeId 强关联）。
		// 纯规则分析不消耗 LLM；SOP 起草复用 RAG 检索既有知识库。
		// 文本入参，不依赖工单自定义字段值（DDL 业务载体尚未落地）。
		// -----------------------------------------------------------------
		{
			Name:        "analyze_ddl",
			Description: "分析一段 DDL/DML SQL 的变更风险：识别语句类型、是否含破坏性操作（DROP/TRUNCATE/无 WHERE 的 UPDATE-DELETE）、是否缺备份与回滚信号，返回结构化风险提示。只读，不改数据库",
			ReadOnly:    true,
			Resource:    "ai",
			Action:      "triage",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"sqlText":         map[string]interface{}{"type": "string", "description": "待分析的 SQL 文本"},
					"ticketId":        map[string]interface{}{"type": "integer", "description": "关联工单 ID（可选，用于审计强关联）"},
					"backupConfirmed": map[string]interface{}{"type": "boolean", "description": "是否已确认备份（可选）"},
					"hasRollbackPlan": map[string]interface{}{"type": "boolean", "description": "是否有回滚方案（可选）"},
				},
				"required": []string{"sqlText"},
			},
			ResultSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "classify_ddl",
			Description: "对一段 DDL SQL 分类：表/列/索引/约束/视图/其他，并标注变更对象名与建议审批级别。只读，不改数据库",
			ReadOnly:    true,
			Resource:    "ai",
			Action:      "triage",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"sqlText":  map[string]interface{}{"type": "string", "description": "待分类的 SQL 文本"},
					"ticketId": map[string]interface{}{"type": "integer", "description": "关联工单 ID（可选）"},
				},
				"required": []string{"sqlText"},
			},
			ResultSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "generate_sop",
			Description: "基于知识库检索结果，为给定主题起草一份 SOP 草稿（步骤/注意事项/回滚要点）。只读起草，须人工确认后才生效",
			ReadOnly:    true,
			Resource:    "ai",
			Action:      "triage",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"topic":    map[string]interface{}{"type": "string", "description": "SOP 主题，如「数据库变更回滚」"},
					"ticketId": map[string]interface{}{"type": "integer", "description": "关联工单 ID（可选）"},
				},
				"required": []string{"topic"},
			},
			ResultSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "refine_sop",
			Description: "根据人工反馈为 SOP 草稿生成迭代稿，标注待人工确认。只读起草，不直接覆盖已发布 SOP",
			ReadOnly:    true,
			Resource:    "ai",
			Action:      "triage",
			ArgsSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"sopDraft": map[string]interface{}{"type": "string", "description": "当前 SOP 草稿"},
					"feedback": map[string]interface{}{"type": "string", "description": "人工反馈"},
					"ticketId": map[string]interface{}{"type": "integer", "description": "关联工单 ID（可选）"},
				},
				"required": []string{"sopDraft", "feedback"},
			},
			ResultSchema: map[string]interface{}{"type": "object"},
		},
	}
}

func (t *ToolRegistry) Execute(ctx context.Context, tenantID int, name string, args map[string]interface{}) (interface{}, error) {
	switch name {
	case "get_incident_stats":
		// 使用ListIncidents来获取统计信息
		incidents, _, err := t.incident.ListIncidents(ctx, tenantID, 1, 1000, map[string]interface{}{})
		if err != nil {
			return nil, err
		}

		stats := map[string]interface{}{
			"totalIncidents":    len(incidents),
			"openIncidents":     0,
			"resolvedIncidents": 0,
		}

		for _, incident := range incidents {
			switch incident.Status {
			case "new", "in_progress":
				stats["openIncidents"] = stats["openIncidents"].(int) + 1
			case "resolved", "closed":
				stats["resolvedIncidents"] = stats["resolvedIncidents"].(int) + 1
			}
		}

		return stats, nil
	case "list_kb":
		q := ""
		if v, ok := args["q"].(string); ok {
			q = v
		}
		limit := 5
		if v, ok := args["limit"].(float64); ok {
			limit = int(v)
		}
		return t.rag.Ask(ctx, tenantID, q, limit)
	case "get_kb_article":
		id := 0
		switch v := args["id"].(type) {
		case float64:
			id = int(v)
		case int:
			id = v
		}
		if id <= 0 {
			return nil, fmt.Errorf("get_kb_article 需要正整数 id")
		}
		// 准入规则由 RAGService.GetArticleFull 统一承担（与检索同一套过滤：
		// 租户/未软删/已发布/时效/分类可见性），工具层不重复实现——两处
		// 各自实现必然漂移。
		return t.rag.GetArticleFull(ctx, tenantID, id)
	case "list_tickets":
		page := 1
		if v, ok := args["page"].(float64); ok {
			page = int(v)
		}
		if page < 1 {
			page = 1
		}
		pageSize := 20
		if v, ok := args["pageSize"].(float64); ok {
			pageSize = int(v)
		}
		// pageSize clamp [1,100]，防止模型传入超大分页拖垮查询
		if pageSize < 1 {
			pageSize = 1
		}
		if pageSize > 100 {
			pageSize = 100
		}
		// 业务读面必须与 /tickets 页面同一行级范围：actor 由服务器在鉴权后
		// 写入 context，模型参数无法伪造。缺失 actor → fail-closed（返回明确错误），
		// 不再退回「租户全量」——此前 AI/MCP 可借工具绕过 DataScope 读他人单据。
		actor, ok := datascope.ActorFromContext(ctx, tenantID)
		if !ok {
			return nil, fmt.Errorf("list_tickets: authenticated actor context is missing or tenant mismatch")
		}
		query := t.client.Ticket.Query().
			Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil())
		query = datascope.ApplyTicketFilter(query, actor.UserID, actor.DepartmentID, datascope.ForTicketReader(actor.Role))
		tickets, err := query.
			Order(ent.Desc(ticket.FieldCreatedAt)).
			Offset((page - 1) * pageSize).
			Limit(pageSize).
			All(ctx)
		if err != nil {
			return nil, err
		}
		// 返回 DTO，不直接暴露 ent 模型
		return dto.ToTicketResponseList(tickets), nil
	case "list_cis":
		limit := 10
		offset := 0
		if v, ok := args["limit"].(float64); ok {
			limit = int(v)
		}
		if v, ok := args["offset"].(float64); ok {
			offset = int(v)
		}
		search, _ := args["search"].(string)
		ciType, _ := args["ciType"].(string)
		ciNumber, _ := args["ciNumber"].(string)
		// limit/offset 来自模型构造的工具参数，可能是 0 或负数：limit=0 会让下面的
		// offset/limit 直接除零 panic，负 offset 会算出负 OFFSET。在工具边界收敛，不留给
		// 服务层静默兜（服务层的归一只负责页长语义，不负责这个工具的参数语义）。
		if limit <= 0 {
			limit = 10
		}
		if offset < 0 {
			offset = 0
		}
		page := offset/limit + 1
		// 与 CI 业务页面同一行级范围。actor 缺失 → fail-closed，禁止借工具
		// 以 ScopeConfigured=false 的旧语义取得全租户资产。
		actor, ok := datascope.ActorFromContext(ctx, tenantID)
		if !ok {
			return nil, fmt.Errorf("list_cis: authenticated actor context is missing or tenant mismatch")
		}
		result, err := t.cmdb.ListCIs(ctx, tenantID, &dto.ListCIRequest{
			Page: page, PageSize: limit, Search: search, CIType: ciType, CINumber: ciNumber,
			ScopeConfigured:   true,
			ScopeUserID:       actor.UserID,
			ScopeDepartmentID: actor.DepartmentID,
			ScopeAll:          datascope.ForCIReader(actor.Role) == datascope.DataScopeAll,
		})
		if err != nil {
			return nil, err
		}
		return result.Items, nil
	case "get_ci_tickets":
		if t.cmdb == nil {
			return nil, fmt.Errorf("cmdb service not initialized")
		}
		ciID := 0
		if v, ok := args["ciId"].(float64); ok {
			ciID = int(v)
		}
		if ciID <= 0 {
			return nil, fmt.Errorf("get_ci_tickets: ciId is required")
		}
		limit := 20
		if v, ok := args["limit"].(float64); ok {
			limit = int(v)
		}
		return t.cmdb.ListCITickets(ctx, tenantID, ciID, limit)
	case "link_ticket_ci":
		if t.cmdb == nil {
			return nil, fmt.Errorf("cmdb service not initialized")
		}
		ciID := 0
		if v, ok := args["ciId"].(float64); ok {
			ciID = int(v)
		}
		linkTicketID := 0
		if v, ok := args["ticketId"].(float64); ok {
			linkTicketID = int(v)
		}
		if ciID <= 0 || linkTicketID <= 0 {
			return nil, fmt.Errorf("link_ticket_ci: ticketId and ciId are required")
		}
		if err := t.cmdb.LinkTicketToCI(ctx, tenantID, ciID, linkTicketID); err != nil {
			return nil, err
		}
		return map[string]interface{}{"ticketId": linkTicketID, "ciId": ciID, "ciLinked": true}, nil
	case "create_ticket":
		if t.ticket == nil {
			return nil, fmt.Errorf("ticket service not initialized")
		}
		title, _ := args["title"].(string)
		if strings.TrimSpace(title) == "" {
			return nil, fmt.Errorf("create_ticket: title is required")
		}
		priority, _ := args["priority"].(string)
		if priority == "" {
			priority = "medium"
		}
		desc, _ := args["description"].(string)
		typ, _ := args["type"].(string)
		category, _ := args["category"].(string)
		var requesterID int
		if v, ok := args["requesterId"].(float64); ok {
			requesterID = int(v)
		} else if v, ok := args["userId"].(float64); ok {
			requesterID = int(v)
		}
		var assigneeID int
		if v, ok := args["assigneeId"].(float64); ok {
			assigneeID = int(v)
		}
		var ticketTypeID *int
		if v, ok := args["ticketTypeId"].(float64); ok {
			i := int(v)
			ticketTypeID = &i
		}
		// CMDB 本体链路：ciId 走 ConfigurationItem.tickets 真实外键边绑定，
		// 不塞 form_fields —— form_fields 会被工单类型的「未定义字段」校验拒绝。
		var ciID int
		if v, ok := args["ciId"].(float64); ok && int(v) > 0 {
			ciID = int(v)
		}
		req := &dto.CreateTicketRequest{
			Title:        title,
			Description:  desc,
			Priority:     priority,
			Type:         typ,
			Category:     category,
			RequesterID:  requesterID,
			AssigneeID:   assigneeID,
			TicketTypeID: ticketTypeID,
		}
		created, err := t.ticket.CreateTicket(ctx, req, tenantID)
		if err != nil {
			return nil, err
		}
		resp := dto.ToTicketResponse(t.ticket.toEntTicket(created))
		if ciID > 0 && t.cmdb != nil {
			// 绑定失败不回滚工单：工单已是有效交付物，仅降级提示 AI 补充关联。
			if linkErr := t.cmdb.LinkTicketToCI(ctx, tenantID, ciID, created.ID); linkErr != nil {
				return map[string]interface{}{
					"ticket":     resp,
					"ciId":       ciID,
					"ciLinked":   false,
					"ciLinkWarn": linkErr.Error(),
				}, nil
			}
			return map[string]interface{}{
				"ticket":   resp,
				"ciId":     ciID,
				"ciLinked": true,
			}, nil
		}
		return resp, nil
	case "update_ticket":
		if t.ticket == nil {
			return nil, fmt.Errorf("ticket service not initialized")
		}
		// 写路径必须与 HTTP 更新同一行级范围：actor 只能来自服务器在鉴权后
		// 写入的 context，模型参数里的 userId/role 不得参与判定；缺失或租户
		// 不匹配时 fail-closed，禁止再以 (0, "") 走「系统操作」跳过 DataScope。
		actor, ok := datascope.ActorFromContext(ctx, tenantID)
		if !ok {
			return nil, fmt.Errorf("update_ticket: authenticated actor context is missing or tenant mismatch")
		}
		ticketID := 0
		if v, ok := args["ticketId"].(float64); ok {
			ticketID = int(v)
		}
		if ticketID == 0 {
			return nil, fmt.Errorf("update_ticket: ticketId is required")
		}
		status, _ := args["status"].(string)
		priority, _ := args["priority"].(string)
		resolution, _ := args["resolution"].(string)
		var assigneeID int
		if v, ok := args["assigneeId"].(float64); ok {
			assigneeID = int(v)
		}
		// 乐观锁版本必须由调用方显式携带（= 发起/审批时看到的工单快照版本）。
		//
		// 为什么不能「缺省就读当前版本再 CAS」：AI 写工具要走人工审批，审批人批准的是
		// 「把工单 X 改为状态 S」，而审批与执行之间工单可能已被他人推进。若执行时用
		// 「执行瞬间」的版本做 CAS，冲突永远不会暴露，被批准的变更会被强加在已经变化的
		// 资源上——审批形同虚设。TicketService.UpdateTicket 也明令「禁止回退到
		// current.Version 绕过检查」，这里曾是该禁令的唯一漏网路径。
		//
		// 缺 version 即拒绝（fail-closed）：宁可让调用方重发并带上版本，也不静默
		// 改写一个未经审批人确认的状态基线。
		//
		// 校验顺序：行级范围由 TicketService.UpdateTicket 内的 enforceTicketRowScope
		// 判定，发生在真正写库时；此处先校验参数完整性，参数缺失的调用不会到达行级
		// 判定——但错误文案必须让调用方一眼看出是「缺 version」而不是「没权限」。
		version := 0
		switch v := args["version"].(type) {
		case float64:
			version = int(v)
		case int:
			version = v
		case int64:
			version = int(v)
		}
		if version <= 0 {
			return nil, fmt.Errorf("update_ticket: version is required")
		}
		req := &dto.UpdateTicketRequest{
			Status:     status,
			Priority:   priority,
			Resolution: resolution,
			AssigneeID: assigneeID,
			Version:    version,
		}
		updated, err := t.ticket.UpdateTicket(ctx, ticketID, req, tenantID, actor.UserID, actor.Role)
		if err != nil {
			return nil, err
		}
		return dto.ToTicketResponse(t.ticket.toEntTicket(updated)), nil
	case "create_ticket_type":
		if t.ticketType == nil {
			return nil, fmt.Errorf("ticket type service not initialized")
		}
		code, _ := args["code"].(string)
		name, _ := args["name"].(string)
		if strings.TrimSpace(code) == "" || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("create_ticket_type: code and name are required")
		}
		desc, _ := args["description"].(string)
		defaultPriority, _ := args["defaultPriority"].(string)
		if defaultPriority == "" {
			defaultPriority = "medium"
		}
		icon, _ := args["icon"].(string)
		color, _ := args["color"].(string)
		var userID int
		if v, ok := args["userId"].(float64); ok {
			userID = int(v)
		}
		req := &dto.CreateTicketTypeRequest{
			Code:            code,
			Name:            name,
			Description:     desc,
			DefaultPriority: defaultPriority,
			Icon:            icon,
			Color:           color,
		}
		created, err := t.ticketType.CreateTicketType(ctx, req, tenantID, userID)
		if err != nil {
			return nil, err
		}
		return created, nil

	// ============================================================
	// CMDB AI 工具实现
	// ============================================================
	case "get_ci":
		if t.cmdb == nil {
			return nil, fmt.Errorf("cmdb service not initialized")
		}
		ciNumber, _ := args["ciNumber"].(string)
		var ciID int
		if v, ok := args["ciId"].(float64); ok {
			ciID = int(v)
		}
		if ciID == 0 && ciNumber == "" {
			return nil, fmt.Errorf("get_ci: ciNumber or ciId is required")
		}
		withRelations := true
		if v, ok := args["withRelations"].(bool); ok {
			withRelations = v
		}
		// ciNumber 解析：用 list_cis 路径（避免新增 GetCIByNumber，list 已有 ciNumber 精确过滤）
		if ciID == 0 {
			listResp, err := t.cmdb.ListCIs(ctx, tenantID, &dto.ListCIRequest{Page: 1, PageSize: 1, CINumber: ciNumber})
			if err != nil {
				return nil, fmt.Errorf("get_ci: lookup by ciNumber failed: %w", err)
			}
			if len(listResp.Items) == 0 {
				return map[string]interface{}{"found": false, "ciNumber": ciNumber}, nil
			}
			ciID = listResp.Items[0].ID
		}
		ci, err := t.cmdb.GetCIByID(ctx, ciID, tenantID, withRelations)
		if err != nil {
			return nil, err
		}
		if ci == nil {
			return map[string]interface{}{"found": false, "ciId": ciID}, nil
		}
		return map[string]interface{}{"found": true, "ci": ci}, nil

	case "get_ci_relationships":
		if t.ciRelationship == nil {
			return nil, fmt.Errorf("ci relationship service not initialized")
		}
		ciNumber, _ := args["ciNumber"].(string)
		var ciID int
		if v, ok := args["ciId"].(float64); ok {
			ciID = int(v)
		}
		if ciID == 0 && ciNumber == "" {
			return nil, fmt.Errorf("get_ci_relationships: ciNumber or ciId is required")
		}
		if ciID == 0 {
			listResp, err := t.cmdb.ListCIs(ctx, tenantID, &dto.ListCIRequest{Page: 1, PageSize: 1, CINumber: ciNumber})
			if err != nil {
				return nil, fmt.Errorf("get_ci_relationships: lookup failed: %w", err)
			}
			if len(listResp.Items) == 0 {
				return map[string]interface{}{"found": false, "ciNumber": ciNumber}, nil
			}
			ciID = listResp.Items[0].ID
		}
		direction, _ := args["direction"].(string)
		if direction == "" {
			direction = "both"
		}
		outgoing, err := t.ciRelationship.ListCIRelationshipsByCIID(ctx, ciID, tenantID, "outgoing")
		if err != nil {
			return nil, fmt.Errorf("get_ci_relationships: outgoing failed: %w", err)
		}
		incoming, err := t.ciRelationship.ListCIRelationshipsByCIID(ctx, ciID, tenantID, "incoming")
		if err != nil {
			return nil, fmt.Errorf("get_ci_relationships: incoming failed: %w", err)
		}
		out := outgoing
		in := incoming
		if direction == "outgoing" {
			in = nil
		}
		if direction == "incoming" {
			out = nil
		}
		return map[string]interface{}{
			"ciId":     ciID,
			"outgoing": out,
			"incoming": in,
			"total":    len(out) + len(in),
		}, nil

	case "create_ci_relationship":
		if t.cmdb == nil || t.ciRelationship == nil {
			return nil, fmt.Errorf("cmdb relationship service not initialized")
		}
		var sourceID, targetID int
		if v, ok := args["sourceCiId"].(float64); ok {
			sourceID = int(v)
		}
		if v, ok := args["targetCiId"].(float64); ok {
			targetID = int(v)
		}
		if sourceID <= 0 || targetID <= 0 {
			return nil, fmt.Errorf("create_ci_relationship: sourceCiId and targetCiId are required")
		}
		relType, _ := args["relationshipType"].(string)
		if relType == "" {
			return nil, fmt.Errorf("create_ci_relationship: relationshipType is required (see /cmdb/ontology#relationshipTypes)")
		}
		strength, _ := args["strength"].(string)
		if strength == "" {
			strength = "medium"
		}
		description, _ := args["description"].(string)

		req := &dto.CreateCIRelationshipRequest{
			SourceCIID:       sourceID,
			TargetCIID:       targetID,
			RelationshipType: dto.CIRelationshipType(relType),
			Strength:         dto.RelationshipStrength(strength),
			Description:      description,
		}
		created, err := t.ciRelationship.CreateCIRelationship(ctx, req, tenantID)
		if err != nil {
			return nil, err
		}
		return created, nil

	case "delete_ci_relationship":
		if t.ciRelationship == nil {
			return nil, fmt.Errorf("ci relationship service not initialized")
		}
		var relID int
		if v, ok := args["relationshipId"].(float64); ok {
			relID = int(v)
		}
		if relID <= 0 {
			return nil, fmt.Errorf("delete_ci_relationship: relationshipId is required")
		}
		if err := t.ciRelationship.DeleteCIRelationship(ctx, relID, tenantID); err != nil {
			return nil, err
		}
		return map[string]interface{}{"deleted": true, "relationshipId": relID}, nil

	case "get_ci_impact":
		if t.cmdb == nil || t.ciRelationship == nil {
			return nil, fmt.Errorf("cmdb relationship service not initialized")
		}
		ciNumber, _ := args["ciNumber"].(string)
		var ciID int
		if v, ok := args["ciId"].(float64); ok {
			ciID = int(v)
		}
		if ciID == 0 && ciNumber == "" {
			return nil, fmt.Errorf("get_ci_impact: ciNumber or ciId is required")
		}
		if ciID == 0 {
			listResp, err := t.cmdb.ListCIs(ctx, tenantID, &dto.ListCIRequest{Page: 1, PageSize: 1, CINumber: ciNumber})
			if err != nil {
				return nil, fmt.Errorf("get_ci_impact: lookup failed: %w", err)
			}
			if len(listResp.Items) == 0 {
				return map[string]interface{}{"found": false, "ciNumber": ciNumber}, nil
			}
			ciID = listResp.Items[0].ID
		}
		hops := 3
		if v, ok := args["hops"].(float64); ok {
			hops = int(v)
		}
		if hops < 1 {
			hops = 1
		}
		if hops > 10 {
			hops = 10
		}
		impact, err := t.ciRelationship.GetCIImpactAnalysis(ctx, ciID, tenantID, hops)
		if err != nil {
			return nil, err
		}
		// 影响分析 AI 解释层（fail-open，未注入 / LLM 失败时返回 nil）
		var explain map[string]interface{}
		if t.impactExplain != nil && impact != nil {
			if ie, _ := t.impactExplain.ExplainImpact(ctx, tenantID, ciID, hops, impact); ie != nil {
				explain = map[string]interface{}{
					"summary":     ie.Summary,
					"rootCauses":  ie.RootCauses,
					"slaRisks":    ie.SLARisks,
					"suggestions": ie.Suggestions,
					"generatedAt": ie.GeneratedAt,
					"model":       ie.Model,
				}
			}
		}
		return map[string]interface{}{
			"impact":     impact,
			"hops":       hops,
			"ciId":       ciID,
			"explain_ai": explain,
		}, nil

	// Phase B3'：DDL 审批流 AI 节点工具（骨架，纯规则/知识库，确定性）。
	case "analyze_ddl":
		sqlText := stringArg(args, "sqlText")
		if strings.TrimSpace(sqlText) == "" {
			return nil, fmt.Errorf("analyze_ddl 需要非空 sqlText")
		}
		return analyzeDDLRisk(sqlText, boolArg(args, "backupConfirmed"), boolArg(args, "hasRollbackPlan")), nil

	case "classify_ddl":
		sqlText := stringArg(args, "sqlText")
		if strings.TrimSpace(sqlText) == "" {
			return nil, fmt.Errorf("classify_ddl 需要非空 sqlText")
		}
		return classifyDDL(sqlText), nil

	case "generate_sop":
		topic := stringArg(args, "topic")
		if strings.TrimSpace(topic) == "" {
			return nil, fmt.Errorf("generate_sop 需要非空 topic")
		}
		if t.rag == nil {
			return nil, ErrRAGUnavailable
		}
		articles, err := t.rag.Ask(ctx, tenantID, topic, 5)
		if err != nil {
			return nil, err
		}
		return map[string]interface{}{
			"topic":       topic,
			"references":  articles,
			"status":      "draft",
			"needsReview": true,
		}, nil

	case "refine_sop":
		draft := stringArg(args, "sopDraft")
		feedback := stringArg(args, "feedback")
		if strings.TrimSpace(draft) == "" || strings.TrimSpace(feedback) == "" {
			return nil, fmt.Errorf("refine_sop 需要非空 sopDraft 与 feedback")
		}
		return map[string]interface{}{
			"sopDraft":    draft,
			"feedback":    feedback,
			"status":      "draft",
			"needsReview": true,
		}, nil

	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

// stringArg / boolArg 统一工具入参取值（JSON 数字经反序列化为 float64，
// 字符串与布尔按类型断言）；骨架工具只用字符串与布尔，不在此重复数字解析。
func stringArg(args map[string]interface{}, key string) string {
	if v, ok := args[key].(string); ok {
		return v
	}
	return ""
}

func boolArg(args map[string]interface{}, key string) bool {
	if v, ok := args[key].(bool); ok {
		return v
	}
	return false
}

// analyzeDDLRisk 是纯规则的 DDL 风险分析（确定性、零外部依赖）。
// 只做文本信号识别，给出风险等级与提示，绝不声称已执行或校验通过 SQL。
func analyzeDDLRisk(sqlText string, backupConfirmed, hasRollbackPlan bool) map[string]interface{} {
	upper := strings.ToUpper(sqlText)
	signals := []string{}
	level := "low"

	destructive := []string{"DROP TABLE", "DROP DATABASE", "TRUNCATE", "DROP COLUMN", "RENAME TABLE"}
	for _, kw := range destructive {
		if strings.Contains(upper, kw) {
			signals = append(signals, "含破坏性操作: "+kw)
			level = "high"
		}
	}
	if strings.Contains(upper, "UPDATE") && !strings.Contains(upper, "WHERE") {
		signals = append(signals, "UPDATE 缺少 WHERE 条件")
		level = "high"
	}
	if strings.Contains(upper, "DELETE") && !strings.Contains(upper, "WHERE") {
		signals = append(signals, "DELETE 缺少 WHERE 条件")
		level = "high"
	}
	if !backupConfirmed {
		signals = append(signals, "未确认备份")
		if level != "high" {
			level = "medium"
		}
	}
	if !hasRollbackPlan {
		signals = append(signals, "缺少回滚方案")
		if level != "high" {
			level = "medium"
		}
	}
	if len(signals) == 0 {
		signals = append(signals, "未识别到明显风险信号（仍需人工复核 SQL 语义）")
	}
	return map[string]interface{}{
		"riskLevel":       level,
		"signals":         signals,
		"backupConfirmed": backupConfirmed,
		"hasRollbackPlan": hasRollbackPlan,
		"needsReview":     true,
	}
}

// classifyDDL 按首关键字对 DDL 分类（确定性规则），标注建议审批级别。
func classifyDDL(sqlText string) map[string]interface{} {
	upper := strings.ToUpper(strings.TrimSpace(sqlText))
	category := "other"
	switch {
	case strings.Contains(upper, "CREATE TABLE") || strings.Contains(upper, "ALTER TABLE") || strings.Contains(upper, "DROP TABLE"):
		category = "table"
	case strings.Contains(upper, "ADD COLUMN") || strings.Contains(upper, "DROP COLUMN") || strings.Contains(upper, "MODIFY COLUMN") || strings.Contains(upper, "CHANGE COLUMN"):
		category = "column"
	case strings.Contains(upper, "INDEX"):
		category = "index"
	case strings.Contains(upper, "CONSTRAINT") || strings.Contains(upper, "FOREIGN KEY") || strings.Contains(upper, "PRIMARY KEY"):
		category = "constraint"
	case strings.Contains(upper, "CREATE VIEW") || strings.Contains(upper, "DROP VIEW"):
		category = "view"
	}
	suggestedApprovals := 1
	if category == "table" || strings.Contains(upper, "DROP") {
		suggestedApprovals = 2
	}
	return map[string]interface{}{
		"category":           category,
		"suggestedApprovals": suggestedApprovals,
		"needsReview":        true,
	}
}
