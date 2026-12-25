package service

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	domainServiceRequest "itsm-backend/domain/servicerequest"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/change"
	"itsm-backend/ent/department"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/problem"
	"itsm-backend/ent/processbinding"
	"itsm-backend/ent/processdefinition"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/release"
	"itsm-backend/ent/servicerequest"
	"itsm-backend/ent/servicerequestapproval"
	"itsm-backend/ent/ticket"
	"itsm-backend/internal/commandbus"

	"go.uber.org/zap"
)

// WorkflowStartCommandHandler starts BPMN processes idempotently for durable commands.
type WorkflowStartCommandHandler struct {
	client   *ent.Client
	trigger  ProcessTriggerServiceInterface
	resolver *ProcessResolver
	logger   *zap.SugaredLogger
}

func NewWorkflowStartCommandHandler(client *ent.Client, trigger ProcessTriggerServiceInterface, resolver *ProcessResolver, logger *zap.SugaredLogger) *WorkflowStartCommandHandler {
	return &WorkflowStartCommandHandler{client: client, trigger: trigger, resolver: resolver, logger: logger}
}

func (h *WorkflowStartCommandHandler) Handle(ctx context.Context, cmd *ent.OperationalCommand) error {
	if cmd == nil || cmd.TenantID <= 0 || cmd.AggregateID <= 0 {
		return fmt.Errorf("invalid workflow command")
	}
	businessKey := fmt.Sprintf("%s:%d", cmd.AggregateType, cmd.AggregateID)
	exists, err := h.client.ProcessInstance.Query().
		Where(processinstance.TenantIDEQ(cmd.TenantID), processinstance.BusinessKeyEQ(businessKey)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("check existing workflow: %w", err)
	}
	if exists {
		h.logger.Infow("workflow start command already applied", "command_id", cmd.ID, "business_key", businessKey)
		return nil
	}

	var req *dto.ProcessTriggerRequest
	switch cmd.AggregateType {
	case "ticket":
		tkt, err := h.client.Ticket.Query().Where(ticket.IDEQ(cmd.AggregateID), ticket.TenantIDEQ(cmd.TenantID), ticket.DeletedAtIsNil()).Only(ctx)
		if err != nil {
			return fmt.Errorf("load ticket for workflow: %w", err)
		}
		// 工单关闭/取消是状态机终态（common.ticketStatusTransitions 出边为空）。
		// workflow.start 与工单创建同事务入队，但异步消费可能晚于生命周期终结；
		// 消费侧必须按租户重读终态并忽略过期命令，禁止补建 running 实例与遗留待办。
		switch tkt.Status {
		case common.TicketStatusClosed, common.TicketStatusCancelled:
			h.logger.Infow("ticket already terminal; workflow start obsolete",
				"tenant_id", cmd.TenantID, "ticket_id", tkt.ID, "command_id", cmd.ID, "status", tkt.Status)
			return nil
		}
		processKey, _ := cmd.Payload["workflowDefinitionKey"].(string)
		// 工单类型/分类的绑定可能在流程定义被停用或删除后仍保留，直接用它会让
		// workflow.start 反复重试并卡住工单生命周期；视为未配置，回落到路由表与
		// 内置兜底并告警（与变更域同一处理）。
		if processKey != "" {
			available, derr := h.definitionAvailable(ctx, cmd.TenantID, processKey)
			if derr != nil {
				return fmt.Errorf("check ticket process definition: %w", derr)
			}
			if !available {
				h.logger.Warnw("ticket workflow binding points to a missing or inactive process definition, falling back to routing",
					"command_id", cmd.ID, "ticket_id", cmd.AggregateID, "tenant_id", cmd.TenantID, "bound_key", processKey)
				processKey = ""
			}
		}
		if processKey == "" && h.resolver != nil {
			processKey, err = h.resolver.ResolveWithPriority(ctx, tkt, "")
			if err != nil {
				return fmt.Errorf("resolve ticket workflow: %w", err)
			}
		}
		if processKey == "" {
			processKey = "ticket_general_flow"
		}
		// 解析器（尤其 ResolveWithPriority 的 ticket_urgent_flow 兜底）与绑定表都可能
		// 指向租户未部署的 key；统一在此校验并回退通用工单流程，避免 workflow.start
		// 反复重试后进死信、工单永远没有流程实例。
		processKey, err = h.pickExistingDefinition(ctx, cmd.TenantID, processKey, "ticket_general_flow", "ticket_assignment_flow")
		if err != nil {
			return err
		}
		// 类型/分类绑定可能指向别的域的流程——默认种子里就有 ticket/incident →
		// incident_emergency_flow。那类流程的服务任务按 incident_id/change_id 写库，
		// 工单聚合只会读到 0 并在 8 次重试后进死信；ID 恰好撞号时还会改到另一个域的单据。
		if category, found, cerr := h.definitionCategory(ctx, cmd.TenantID, processKey); cerr != nil {
			return cerr
		} else if found && !ticketProcessCategories[strings.ToLower(strings.TrimSpace(category))] {
			h.logger.Warnw("ticket workflow resolved to a non-ticket process definition, falling back",
				"command_id", cmd.ID, "ticket_id", tkt.ID, "tenant_id", cmd.TenantID,
				"resolved_key", processKey, "definition_category", category)
			processKey, err = h.pickExistingDefinition(ctx, cmd.TenantID, "ticket_general_flow", "ticket_assignment_flow")
			if err != nil {
				return err
			}
		}
		variables := map[string]interface{}{
			"ticket_id": tkt.ID, "ticket_number": tkt.TicketNumber, "title": tkt.Title,
			"description": tkt.Description, "priority": tkt.Priority, "status": tkt.Status,
			"requester_id": tkt.RequesterID,
		}
		if tkt.AssigneeID > 0 {
			variables["assignee_id"] = tkt.AssigneeID
		}
		req = &dto.ProcessTriggerRequest{
			BusinessType: dto.BusinessTypeTicket, BusinessID: tkt.ID, ProcessDefinitionKey: processKey,
			Variables: variables, TriggeredBy: fmt.Sprintf("%d", tkt.RequesterID), TriggeredAt: time.Now(), TenantID: cmd.TenantID,
		}
	case "incident":
		inc, err := h.client.Incident.Query().Where(incident.IDEQ(cmd.AggregateID), incident.TenantIDEQ(cmd.TenantID), incident.DeletedAtIsNil()).Only(ctx)
		if err != nil {
			return fmt.Errorf("load incident for workflow: %w", err)
		}
		processKey := "incident_emergency_flow"
		req = &dto.ProcessTriggerRequest{
			BusinessType: dto.BusinessTypeIncident, BusinessID: inc.ID, ProcessDefinitionKey: processKey,
			Variables: map[string]interface{}{
				"incident_id": inc.ID, "incident_number": inc.IncidentNumber, "title": inc.Title,
				"description": inc.Description, "priority": inc.Priority, "severity": inc.Severity,
				"status": inc.Status, "category": inc.Category, "reporter_id": inc.ReporterID, "assignee_id": inc.AssigneeID,
			},
			TriggeredBy: fmt.Sprintf("%d", inc.ReporterID), TriggeredAt: time.Now(), TenantID: cmd.TenantID,
		}
	case "problem":
		item, err := h.client.Problem.Query().Where(problem.IDEQ(cmd.AggregateID), problem.TenantIDEQ(cmd.TenantID), problem.DeletedAtIsNil()).Only(ctx)
		if err != nil {
			return fmt.Errorf("load problem for workflow: %w", err)
		}
		if item.Status == "closed" {
			return nil
		}
		req, err = problemWorkflowRequest(ctx, h.client, h.logger, item)
		if err != nil || req == nil {
			return err
		}
	case "change":
		ch, err := h.client.Change.Query().Where(change.IDEQ(cmd.AggregateID), change.TenantIDEQ(cmd.TenantID)).Only(ctx)
		if err != nil {
			return fmt.Errorf("load change for workflow: %w", err)
		}
		fallbackKey := "change_normal_flow"
		if ch.Type == "emergency" {
			fallbackKey = "change_emergency_flow"
		}
		processKey, _ := cmd.Payload["workflowDefinitionKey"].(string)
		if processKey == "" && h.resolver != nil {
			// P1（issue #92）：变更域接入流程路由——payload 显式指定 >
			// process_bindings 路由（按变更类型/风险等级）> 内置兜底。
			var departmentID int
			if snapshot, ok := cmd.Payload[commandbus.ChangeRoutingDepartmentKey].(string); ok {
				if id, parseErr := strconv.Atoi(snapshot); parseErr == nil && id > 0 {
					exists, queryErr := h.client.Department.Query().
						Where(department.IDEQ(id), department.TenantIDEQ(ch.TenantID), department.DeletedAtIsNil()).
						Exist(ctx)
					if queryErr != nil {
						return fmt.Errorf("validate change routing department: %w", queryErr)
					}
					if exists {
						departmentID = id
					}
				}
			}
			routed, rerr := h.resolver.ResolveForChange(ctx, ch, departmentID)
			if rerr != nil {
				return fmt.Errorf("resolve change workflow: %w", rerr)
			}
			processKey = routed
		}
		if processKey == "" {
			processKey = fallbackKey
		}
		// 路由/显式指定可能指向租户未部署的自定义流程定义，内置 key 也可能被租户
		// 停用——两种都统一校验：不存在则回退（emergency 先试 change_emergency_flow，
		// 再退 change_normal_flow），避免 workflow.start 反复重试卡死变更生命周期。
		processKey, err = h.pickExistingDefinition(ctx, cmd.TenantID, processKey, fallbackKey, "change_normal_flow")
		if err != nil {
			return err
		}
		req = &dto.ProcessTriggerRequest{
			BusinessType: dto.BusinessTypeChange, BusinessID: ch.ID, ProcessDefinitionKey: processKey,
			Variables: map[string]interface{}{
				"change_id": ch.ID, "title": ch.Title, "description": ch.Description, "type": ch.Type,
				"priority": ch.Priority, "status": ch.Status, "impact_scope": ch.ImpactScope,
				"risk_level": ch.RiskLevel, "created_by": ch.CreatedBy, "assignee_id": ch.AssigneeID,
				"need_approval": ch.Type != "emergency",
			},
			TriggeredBy: fmt.Sprintf("%d", ch.CreatedBy), TriggeredAt: time.Now(), TenantID: cmd.TenantID,
		}
	case "service_request":
		sr, err := h.client.ServiceRequest.Query().Where(
			servicerequest.IDEQ(cmd.AggregateID),
			servicerequest.TenantIDEQ(cmd.TenantID),
			servicerequest.DeletedAtIsNil(),
		).Only(ctx)
		if err != nil {
			return fmt.Errorf("load service request for workflow: %w", err)
		}
		// 创建命令可能晚于履约或撤销落库。终态请求不补建流程，也不代签审批或用户确认。
		switch sr.Status {
		case domainServiceRequest.StatusDelivered, domainServiceRequest.StatusCancelled, domainServiceRequest.StatusRejected:
			h.logger.Infow("service request already terminal; workflow start obsolete",
				"tenant_id", cmd.TenantID, "request_id", sr.ID, "command_id", cmd.ID, "status", sr.Status)
			return nil
		}
		// 审批人来自落库的审批记录，而不是创建时的一次性快照：审批链解析、
		// 角色兜底、部门匹配的最终结果都在 service_request_approvals.node 里。
		approvals, err := h.client.ServiceRequestApproval.Query().
			Where(
				servicerequestapproval.TenantIDEQ(cmd.TenantID),
				servicerequestapproval.ServiceRequestIDEQ(sr.ID),
			).
			Order(ent.Asc(servicerequestapproval.FieldLevel)).
			All(ctx)
		if err != nil {
			return fmt.Errorf("load service request approvals for workflow: %w", err)
		}
		plan := make([]interface{}, 0, len(approvals))
		for _, approval := range approvals {
			ids := []interface{}{}
			threshold := 1
			if approval.Node != nil {
				if raw, ok := approval.Node["approver_ids"].([]interface{}); ok {
					ids = raw
				}
				if raw, ok := approval.Node["quorum_threshold"].(float64); ok && int(raw) > 0 {
					threshold = int(raw)
				}
			}
			plan = append(plan, map[string]interface{}{
				"level":        approval.Level,
				"step":         approval.Step,
				"approver_ids": ids,
				"threshold":    threshold,
			})
		}
		totalLevels := sr.TotalLevels
		if totalLevels <= 0 || totalLevels > len(approvals) {
			totalLevels = len(approvals)
		}
		req = &dto.ProcessTriggerRequest{
			BusinessType: dto.BusinessTypeServiceRequest, BusinessID: sr.ID,
			ProcessDefinitionKey: "service_request_flow",
			Variables: map[string]interface{}{
				"service_request_id": sr.ID, "title": sr.Title, "reason": sr.Reason,
				"status": sr.Status, "requester_id": sr.RequesterID, "catalog_id": sr.CatalogID,
				"current_level": sr.CurrentLevel, "total_levels": totalLevels,
				// 没有审批记录时直接进入履约，避免流程停在无人可审的节点上。
				"need_approval": len(approvals) > 0,
				"approval_plan": plan,
			},
			TriggeredBy: fmt.Sprintf("%d", sr.RequesterID), TriggeredAt: time.Now(), TenantID: cmd.TenantID,
		}
	case "release":
		rel, err := h.client.Release.Query().Where(release.IDEQ(cmd.AggregateID), release.TenantIDEQ(cmd.TenantID)).Only(ctx)
		if err != nil {
			return fmt.Errorf("load release for workflow: %w", err)
		}
		// 发布域无路由绑定 resolver，固定走默认绑定 release → release_approval_flow
		//（见 bpmn_process_binding_service.go 默认绑定表）；与 problem 分支同口径。
		// 发布创建即进入审批流：未显式指定时按默认绑定启动，使 /approve 的 BPMN
		// 任务完成桥接（ApplyReleaseApproval）有流程实例可落。
		req = &dto.ProcessTriggerRequest{
			BusinessType: dto.BusinessTypeRelease, BusinessID: rel.ID, ProcessDefinitionKey: "release_approval_flow",
			Variables: map[string]interface{}{
				"release_id": rel.ID, "release_number": rel.ReleaseNumber, "title": rel.Title,
				"description": rel.Description, "type": rel.Type, "severity": rel.Severity,
				"environment": rel.Environment, "status": string(rel.Status), "created_by": rel.CreatedBy,
				"requires_approval": rel.RequiresApproval, "is_emergency": rel.IsEmergency,
			},
			TriggeredBy: fmt.Sprintf("%d", rel.CreatedBy), TriggeredAt: time.Now(), TenantID: cmd.TenantID,
		}
	default:
		return fmt.Errorf("unsupported workflow aggregate type %q", cmd.AggregateType)
	}
	if _, err := h.trigger.TriggerProcess(ctx, req); err != nil {
		return fmt.Errorf("start %s workflow: %w", cmd.AggregateType, err)
	}
	return nil
}

// definitionAvailable 判断流程定义在本租户是否存在且处于启用状态。
func (h *WorkflowStartCommandHandler) definitionAvailable(ctx context.Context, tenantID int, key string) (bool, error) {
	return h.client.ProcessDefinition.Query().Where(
		processdefinition.TenantIDEQ(tenantID),
		processdefinition.IsActive(true),
		processdefinition.Key(key),
	).Exist(ctx)
}

// ticketProcessCategories 是能承载统一工单聚合的流程类别。工单与 incident/change/... 是
// 独立领域：域流程的服务任务按各自域表的 ID 写库，工单聚合跑它们只会读到 0 并死信。
var ticketProcessCategories = map[string]bool{"": true, "default": true, "ticket": true}

// definitionCategory 返回租户下该流程定义最新启用版本的类别；定义不存在时 found=false。
func (h *WorkflowStartCommandHandler) definitionCategory(ctx context.Context, tenantID int, key string) (category string, found bool, err error) {
	def, err := h.client.ProcessDefinition.Query().
		Where(
			processdefinition.TenantIDEQ(tenantID),
			processdefinition.IsActive(true),
			processdefinition.Key(key),
		).
		Order(ent.Desc(processdefinition.FieldIsLatest)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("load process definition %s: %w", key, err)
	}
	return def.Category, true, nil
}

// pickExistingDefinition 返回 key 与 fallbacks 中第一个在租户下真实存在且启用的流程 key。
//
// 为什么需要这道闸（2026-10-24 本地生产栈实测）：
//
//	ProcessTriggerService.TriggerProcess 在定义缺失时只返回普通 error，
//	commandbus 一律视为可重试（默认 8 次）后进 dead_letter。而业务单据此时
//	已经创建成功——用户看到「工单建了但永远没有流程」，运维看到一条既无单据
//	也无可操作建议的死信。两处真实故障都是这条路径：
//	  · ticket 高/紧急优先级 → ProcessResolver.ResolveWithPriority 兜底
//	    ticket_urgent_flow，而内置模板目录下从来没有这个模板；
//	  · 紧急变更 → ResolveForChange 兜底 change_emergency_flow，同样没有模板
//	    （本轮已补 bpmn/change_emergency_flow.bpmn，但租户可能自行停用/删除，
//	     仍需兜底）。
//
// 语义：只有「解析出的 key 与所有 fallback 都不可用」才算真失败；此时返回的
// error 会列出全部候选 key 与租户，让死信本身具备可操作性，而不是重复 8 次
// 同一句「流程定义 X 不存在」。
func (h *WorkflowStartCommandHandler) pickExistingDefinition(ctx context.Context, tenantID int, key string, fallbacks ...string) (string, error) {
	candidates := make([]string, 0, len(fallbacks)+1)
	seen := make(map[string]bool, len(fallbacks)+1)
	for _, candidate := range append([]string{key}, fallbacks...) {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no workflow definition key resolved for tenant %d", tenantID)
	}

	for _, candidate := range candidates {
		available, err := h.definitionAvailable(ctx, tenantID, candidate)
		if err != nil {
			return "", fmt.Errorf("check process definition %s: %w", candidate, err)
		}
		if available {
			if candidate != key {
				h.logger.Warnw("workflow definition unavailable, falling back to builtin",
					"tenant_id", tenantID, "resolved_key", key, "fallback_key", candidate)
			}
			return candidate, nil
		}
	}
	return "", fmt.Errorf(
		"tenant %d 没有任何可用的流程定义（候选 %v 均不存在或已停用）："+
			"请确认内置模板已部署（启动日志 bpmn-template-bootstrap-deploy），或为该业务类型配置 process_bindings",
		tenantID, candidates,
	)
}

// 普通问题通过表单闭环。只识别原始安装绑定和逐字节匹配的内置定义，
// 自定义绑定、审批链和修改后的模板仍交给路由服务按指定版本启动。
func problemWorkflowRequest(ctx context.Context, c *ent.Client, logger *zap.SugaredLogger, item *ent.Problem) (*dto.ProcessTriggerRequest, error) {
	req := &dto.ProcessTriggerRequest{
		BusinessType: dto.BusinessTypeProblem, BusinessID: item.ID, Category: item.Category,
		Variables: map[string]interface{}{
			"problem_id": item.ID, "title": item.Title, "description": item.Description,
			"priority": item.Priority, "status": item.Status, "category": item.Category,
			"root_cause": item.RootCause, "impact": item.Impact, "created_by": item.CreatedBy,
		},
		TriggeredBy: fmt.Sprintf("%d", item.CreatedBy), TriggeredAt: time.Now(), TenantID: item.TenantID,
	}

	route, err := NewProcessRoutingService(c, logger).FindBestRoute(ctx, &RoutingContext{
		BusinessType: "problem", TenantID: item.TenantID, Category: item.Category, Variables: req.Variables,
	})
	if err != nil || route == nil {
		return nil, err
	}
	const key = "problem_management_flow"
	if route.ProcessDefinitionKey != key || route.ApprovalChainID != "" {
		return req, nil
	}
	binding, err := c.ProcessBinding.Query().Where(processbinding.TenantID(item.TenantID), processbinding.ID(route.MatchedRuleID)).Only(ctx)
	if err != nil {
		return nil, err
	}
	// 清单初始化使用默认优先级，不写版本覆盖。服务启动会按版本创建绑定，
	// 再次初始化时还会清除原绑定的 is_default，不能用该标志识别审批要求。
	manifest := binding.Priority == 0 && len(binding.Overrides) == 0
	bootstrap := binding.Priority == 10 && len(binding.Overrides) == 1 && route.ProcessDefinitionVersion == "1.0.0"
	if (!manifest && !bootstrap) || binding.ProcessVersion != 1 || binding.Category != "" ||
		binding.BusinessSubType != "" || binding.Scenario != "" || binding.TeamID != 0 ||
		binding.DepartmentID != 0 || len(binding.Conditions) > 0 || binding.SLAPolicyID != "" {
		return req, nil
	}
	def, err := c.ProcessDefinition.Query().Where(
		processdefinition.TenantID(item.TenantID), processdefinition.Key(key),
		processdefinition.IsLatest(true), processdefinition.IsActive(true)).Only(ctx)
	if err != nil {
		return nil, err
	}
	if def.Version != "1.0.0" {
		return req, nil
	}
	original, err := bpmnTemplates.ReadFile("bpmn/" + key + ".bpmn")
	if err != nil {
		return nil, err
	}
	if def.ApprovalConfig != nil || !bytes.Equal(original, def.BpmnXML) {
		return req, nil
	}
	return nil, nil
}
