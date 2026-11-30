package email_intake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/emailconversation"
	"itsm-backend/ent/inboundemailmessage"
	"itsm-backend/ent/supportcontract"
)

const (
	// IntentRepairRequest 是 AI 抽取器新增的报修意图。
	IntentRepairRequest = "repair_request"
	// StatusRepairTicketCreated 与 INCIDENT_CREATED 平级，避免报修会话被误当成事件单已建。
	StatusRepairTicketCreated = "REPAIR_TICKET_CREATED"

	repairTicketType = "service_request"
)

var errRepairContractInvalid = errors.New("repair request: support contract is not valid")

// validateRepairContract 在确认建单时重新校验合同归属、状态与有效期。
// 分析阶段 Resolver 已校验过一次；这里再校验是为了覆盖「分析后合同到期/终止」
// 以及人工修正 canonicalData 后确认的时差，避免把过期服务承诺写进维修工单。
func validateRepairContract(ctx context.Context, client *ent.Client, tenantID, contractID, customerID, branchID int, now time.Time, override bool) error {
	if client == nil {
		return fmt.Errorf("%w: contract store unavailable", errRepairContractInvalid)
	}
	if contractID <= 0 || tenantID <= 0 {
		return fmt.Errorf("%w: contract id or tenant id is missing", errRepairContractInvalid)
	}
	contract, err := client.SupportContract.Query().Where(
		supportcontract.IDEQ(contractID), supportcontract.TenantIDEQ(tenantID),
	).Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("%w: contract not found in tenant", errRepairContractInvalid)
		}
		return fmt.Errorf("query repair contract: %w", err)
	}
	if contract.CustomerID != customerID {
		return fmt.Errorf("%w: contract belongs to another customer", errRepairContractInvalid)
	}
	if contract.BranchID != nil && branchID != 0 && *contract.BranchID != branchID {
		return fmt.Errorf("%w: contract belongs to another branch", errRepairContractInvalid)
	}
	// Override 是人工显式越权路径：仍需校验合同归属与租户，但允许跳过有效期，
	// 决策由 OverrideReason / actorID 承载审计，不能在票据里伪造「合同有效」。
	if !override {
		if contract.Status != "active" {
			return fmt.Errorf("%w: contract is not active", errRepairContractInvalid)
		}
		if contract.StartAt != nil && contract.StartAt.After(now) {
			return fmt.Errorf("%w: contract has not started", errRepairContractInvalid)
		}
		if contract.EndAt != nil && !contract.EndAt.After(now) {
			return fmt.Errorf("%w: contract has expired", errRepairContractInvalid)
		}
	}
	return nil
}

// buildRepairTicketRequest 构造维修工单：复用 Ticket + TicketType 表达维修业务，
// 不新增 WorkOrder 实体，也不把事件类分类（network）硬编码进报修场景。
func buildRepairTicketRequest(fields IntakeFields, resolution Resolution, conversationID, reporterID int, assigneeID *int) *dto.CreateTicketRequest {
	lines := []string{"客户邮件报修自动创建维修工单。"}
	description := strings.TrimSpace(fields.Description)
	if description != "" {
		lines = append(lines, "", description)
	}
	lines = append(lines, "", fmt.Sprintf("服务合同 ID：%d", resolution.SupportContractID))
	if fields.OccurredAt != nil {
		lines = append(lines, "故障发生时间："+fields.OccurredAt.Format(time.RFC3339))
	}

	formFields := map[string]interface{}{
		"intake_kind":            IntentRepairRequest,
		"email_conversation_id":  conversationID,
		"customer_id":            resolution.CustomerID,
		"branch_id":              resolution.BranchID,
		"support_contract_id":    resolution.SupportContractID,
		"source_organization_id": resolution.SourceOrganizationID,
		"ai_confidence":          fields.Confidence,
	}

	request := &dto.CreateTicketRequest{
		Title:       limitRunes(defaultString(fields.Title, "客户邮件报修"), 200),
		Description: limitRunes(strings.Join(lines, "\n"), 4000),
		Type:        repairTicketType,
		Priority:    repairTicketPriority(fields.Impact),
		RequesterID: reporterID,
		FormFields:  formFields,
	}
	if assigneeID != nil {
		request.AssigneeID = *assigneeID
	}
	return request
}

// resolutionFromConversation 从已确认的会话字段重建解析结果，供 Override 路径复用；
// 合同有效性在 confirmRepair 中重新校验，不信任会话里的旧分析结论。
func resolutionFromConversation(contractID, customerID, branchID, sourceOrganizationID *int) Resolution {
	resolution := Resolution{Status: ResolutionVerified, MissingFields: nil, Reasons: nil}
	if contractID != nil {
		resolution.SupportContractID = *contractID
	}
	if customerID != nil {
		resolution.CustomerID = *customerID
	}
	if branchID != nil {
		resolution.BranchID = *branchID
	}
	if sourceOrganizationID != nil {
		resolution.SourceOrganizationID = *sourceOrganizationID
	}
	return resolution
}

// confirmRepair 创建维修工单并回写会话。失败时不改会话状态，重试可重新走确认；
// 成功后再写状态，避免「STATUS 已变但工单不存在」的假成功。
func (o *EmailIntakeOrchestrator) confirmRepair(ctx context.Context, tenantID, conversationID, version int, fields IntakeFields, resolution Resolution, runtimeConfig OrchestratorConfig, override bool, actorID int, reason string) (*ent.EmailConversation, error) {
	if o == nil || o.repairTickets == nil {
		return nil, errors.New("repair ticket creator is not configured")
	}
	if runtimeConfig.AutomationReporterUserID <= 0 {
		return nil, errors.New("repair automation reporter is not configured")
	}
	if resolution.SupportContractID <= 0 || resolution.CustomerID <= 0 {
		return nil, fmt.Errorf("%w: customer or contract is missing", errRepairContractInvalid)
	}
	if err := validateRepairContract(ctx, o.client, tenantID, resolution.SupportContractID, resolution.CustomerID, resolution.BranchID, time.Now(), override); err != nil {
		return nil, err
	}
	var assigneeID *int
	if runtimeConfig.DefaultAssignmentGroupID != nil {
		current, err := o.onCall.CurrentResolver(ctx, tenantID, *runtimeConfig.DefaultAssignmentGroupID, time.Now())
		if err != nil && !errors.Is(err, ErrNoOnCall) {
			return nil, err
		}
		if current != nil {
			assigneeID = &current.UserID
		}
	}
	request := buildRepairTicketRequest(fields, resolution, conversationID, runtimeConfig.AutomationReporterUserID, assigneeID)
	request.FormFields["repair_source"] = "email_intake"
	if override {
		request.FormFields["contract_override_by"] = actorID
		request.FormFields["contract_override_reason"] = reason
	}
	ticket, err := o.repairTickets.CreateTicket(ctx, request, tenantID)
	if err != nil {
		return nil, fmt.Errorf("create repair ticket from email: %w", err)
	}
	if ticket == nil || ticket.ID <= 0 {
		return nil, errors.New("ticket service returned an empty response")
	}

	updated, err := o.client.EmailConversation.UpdateOneID(conversationID).Where(
		emailconversation.TenantIDEQ(tenantID), emailconversation.VersionEQ(version),
	).SetStatus(StatusRepairTicketCreated).SetCustomerID(resolution.CustomerID).
		SetNillableBranchID(optionalInt(resolution.BranchID)).SetSupportContractID(resolution.SupportContractID).
		AddVersion(1).Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("persist repair ticket conversation status: %w", err)
	}
	message := o.latestMessage(ctx, tenantID, conversationID)
	if message != nil {
		body := fmt.Sprintf("您好，您的报修已受理。\n\n维修工单编号：%s\n当前状态：已创建\n\n会话编号：[%s]", ticket.TicketNumber, updated.ConversationToken)
		if err := o.enqueueReply(ctx, tenantID, updated, message, "repair_ticket_created", body); err != nil {
			return nil, err
		}
	}
	return updated, nil
}

func (o *EmailIntakeOrchestrator) latestMessage(ctx context.Context, tenantID, conversationID int) *ent.InboundEmailMessage {
	items, err := o.client.InboundEmailMessage.Query().Where(
		inboundemailmessage.TenantIDEQ(tenantID), inboundemailmessage.ConversationIDEQ(conversationID),
	).Order(ent.Desc(inboundemailmessage.FieldReceivedAt)).Limit(1).All(ctx)
	if err != nil || len(items) == 0 {
		return nil
	}
	return items[0]
}

// repairTicketPriority 把抽取器输出的四级影响度映射到工单优先级词表。
func repairTicketPriority(impact string) string {
	switch strings.ToLower(strings.TrimSpace(impact)) {
	case "critical":
		return "critical"
	case "high":
		return "high"
	case "low":
		return "low"
	default:
		return "medium"
	}
}
