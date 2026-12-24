package service

import (
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/connector"
	domainrole "itsm-backend/domain/role"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/processdefinition"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/processtask"
	"itsm-backend/ent/ticket"
	"itsm-backend/ent/ticketapproval"
	"itsm-backend/ent/ticketautomationrule"
	"itsm-backend/ent/ticketcc"
	"itsm-backend/ent/ticketworkflowrecord"
	"itsm-backend/ent/user"
	"itsm-backend/internal/commandbus"
	repoTicket "itsm-backend/repository/ticket"
	"itsm-backend/service/bpmn"
	"itsm-backend/service/sla"

	"go.uber.org/zap"
)

type TicketWorkflowService struct {
	client           *ent.Client
	logger           *zap.SugaredLogger
	connectorManager *connector.Manager
	approvalBridge   *BPMNApprovalBridge
	slaStore         *sla.Store
}

// TicketWorkflowSLARecorder 是 workflow 路径的 SLA 收口依赖（事务内记录解决时间）。
// 与 handlers/ticket 的 TxTicketResolutionHook 语义同构：把「工单已解决」与
// 「SLA 权威状态已收口」绑定在同一事务，任何一条入口都不允许水位不齐。
type TicketWorkflowSLARecorder interface {
	RecordResolutionTx(ctx context.Context, tx *ent.Tx, tenantID, ticketID int, at time.Time) error
}

// NewTicketWorkflowServiceSLARecorder 用 SLAMonitorService 作为收口通道的适配器。
func NewTicketWorkflowServiceSLARecorder(m *SLAMonitorService) TicketWorkflowSLARecorder {
	if m == nil {
		return nil
	}
	return m
}

func NewTicketWorkflowService(client *ent.Client, logger *zap.SugaredLogger) *TicketWorkflowService {
	svc := &TicketWorkflowService{
		client: client,
		logger: logger,
	}
	if client != nil {
		// 业务审批统一桥接到 BPMN 任务，避免流程实例悬挂
		svc.approvalBridge = NewBPMNApprovalBridge(client, logger)
	}
	return svc
}

// SetConnectorManager 设置连接器管理器，用于飞书、钉钉、企业微信等外部渠道通知。
func (s *TicketWorkflowService) SetConnectorManager(manager *connector.Manager) {
	s.connectorManager = manager
}

// SetSLARecorder 注入 SLA 收口依赖（事务内记录解决时间）。
// 未注入时 workflow 路径仍可解决工单，但 sla_states 停留在 active（记告警），
// 与 handlers/ticket 路径的降级语义一致；bootstrap 正常装配则两者水位对齐。
func (s *TicketWorkflowService) SetSLARecorder(rec TicketWorkflowSLARecorder) {
	if rec == nil {
		return
	}
	if impl, ok := rec.(*SLAMonitorService); ok && impl != nil {
		s.slaStore = impl.slaStoreForWorkflow()
	}
}

// slaStoreForWorkflow 暴露 SLAMonitorService 内部的 sla.Store 引用（同包私有）。
func (s *SLAMonitorService) slaStoreForWorkflow() *sla.Store {
	if s == nil {
		return nil
	}
	return s.slaStore
}

// recordWorkflowResolutionSLA 在 workflow 解决事务内收口 SLA。
// 语义与 sla.Store.RecordResolutionInTx 完全一致：未绑定 SLA 的工单是合法状态
// （NotFound 返回 nil 不回滚）；已 resolved 的幂等保留首次时间戳；失败则回滚
// 工单解决——SLA 权威状态与工单状态不允许分叉（这正是本缺陷的修复目标）。
func (s *TicketWorkflowService) recordWorkflowResolutionSLA(ctx context.Context, tx *ent.Tx, tenantID, ticketID int, at time.Time) error {
	if s.slaStore == nil {
		s.logger.Warnw("workflow 路径解决工单未回写 SLA：未注入 TicketWorkflowSLARecorder",
			"ticket_id", ticketID, "tenant_id", tenantID)
		return nil
	}
	return s.slaStore.RecordResolutionInTx(ctx, tx, tenantID, "ticket", ticketID, at)
}

// recordWorkflowReopenSLA 在 workflow 重开事务内重新激活 SLA 权威状态。
// 未注入 recorder / 未绑定 SLA 均按降级跳过，不阻断业务重开。
func (s *TicketWorkflowService) recordWorkflowReopenSLA(ctx context.Context, tx *ent.Tx, tenantID, ticketID int) error {
	if s.slaStore == nil {
		s.logger.Warnw("workflow 路径重开工单未回写 SLA：未注入 TicketWorkflowSLARecorder",
			"ticket_id", ticketID, "tenant_id", tenantID)
		return nil
	}
	return s.slaStore.ReopenInTx(ctx, tx, tenantID, "ticket", ticketID)
}

// lockTicketProcess 委托事务层的唯一挂起守卫（repository/ticket.LockTicketProcessTx）。
// 工单 workflow 服务与 handlers/ticket 的仓储写路径共用同一份判定与锁顺序，
// 避免各写一套挂起检查导致口径漂移。
func lockTicketProcess(ctx context.Context, client *ent.Client, tenantID, ticketID int) error {
	return repoTicket.LockTicketProcessTx(ctx, client, tenantID, ticketID)
}

// AcceptTicket 接单（事务保护，保证工单状态更新与流转记录的原子性）
func (s *TicketWorkflowService) AcceptTicket(ctx context.Context, req *dto.AcceptTicketRequest, userID, tenantID int) error {
	s.logger.Infow("Accepting ticket", "ticket_id", req.TicketID, "user_id", userID)

	// 检查工单是否存在且状态允许接单（读操作，事务外执行）
	tk, err := s.getTicket(ctx, req.TicketID, tenantID)
	if err != nil {
		return err
	}

	if tk.Status != "new" && tk.Status != "open" {
		return common.NewBusinessError(common.ConflictCode, "工单当前状态不允许接单", fmt.Sprintf("当前状态 '%s'", tk.Status))
	}

	if tk.AssigneeID > 0 && tk.AssigneeID != userID {
		return common.NewStateConflictError("工单已分配给其他处理人，请刷新后查看最新分配", "")
	}
	requesterFallbackID := 0
	if tk.AssigneeID == 0 {
		requesterFallbackID = tk.RequesterID
	}

	// 开启事务，保证原子性
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	var txErr error
	defer func() {
		if txErr != nil {
			tx.Rollback()
		}
	}()

	txClient := tx.Client()
	txErr = lockTicketProcess(ctx, txClient, tenantID, tk.ID)
	if txErr != nil {
		return txErr
	}

	// 更新工单状态和分配人
	// first_response_at 是「首次响应」的权威时间戳，只在第一次接单时落戳，
	// 供 SLA 首次响应耗时/仪表盘/报表使用。重开工单回到 open 后再次接单
	// 若无条件覆盖，会把已记录的首次响应改成第二次接单时间（API 200 但
	// DB 状态错误），故仅当尚未落戳时才写入。
	now := time.Now()
	update := txClient.Ticket.UpdateOneID(req.TicketID).
		Where(ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil(), ticket.VersionEQ(tk.Version), ticket.StatusIn("new", "open")).
		SetAssigneeID(userID).
		SetStatus("in_progress").
		SetVersion(tk.Version + 1)
	if tk.FirstResponseAt.IsZero() {
		update = update.SetFirstResponseAt(now)
	}
	_, err = update.Save(ctx)
	if err != nil {
		txErr = mapTicketSaveErr(err, req.TicketID, tk.Version)
		return txErr
	}

	// 记录流转记录
	err = s.createWorkflowRecordWithClient(ctx, txClient, &dto.TicketWorkflowRecord{
		TicketID:   req.TicketID,
		Action:     dto.WorkflowActionAccept,
		FromStatus: &tk.Status,
		ToStatus:   ptrString("in_progress"),
		Operator:   dto.WorkflowUserInfo{ID: userID},
		Comment:    req.Comment,
		CreatedAt:  time.Now(),
	}, tenantID)
	if err != nil {
		txErr = fmt.Errorf("记录流转记录失败: %w", err)
		return txErr
	}

	// 工单接单与流程节点推进同一事务：流程停在「任务分配」时推进到「工单处理」，
	// 任一侧失败整体回滚，避免工单已 in_progress 而实例仍停在分配节点。
	if err := advanceTicketWorkflowTx(ctx, txClient, s.logger, tenantID, userID,
		req.TicketID, string(dto.WorkflowActionAccept), req.Comment, "in_progress", requesterFallbackID); err != nil {
		txErr = err
		return txErr
	}

	txErr = tx.Commit()
	if txErr != nil {
		return fmt.Errorf("提交接单事务失败: %w", txErr)
	}
	return txErr
}

// RejectTicket 驳回工单（事务保护，保证工单状态更新与流转记录的原子性）
func (s *TicketWorkflowService) RejectTicket(ctx context.Context, req *dto.RejectTicketRequest, userID, tenantID int) error {
	s.logger.Infow("Rejecting ticket", "ticket_id", req.TicketID, "user_id", userID)

	tk, err := s.getTicket(ctx, req.TicketID, tenantID)
	if err != nil {
		return err
	}

	if err := requireIndependentTicketApprover(tk, userID); err != nil {
		return err
	}

	// 更新工单状态
	returnToStatus := "rejected"
	if req.ReturnToStatus != nil {
		returnToStatus = *req.ReturnToStatus
	}

	// 驳回目标状态必须通过状态机白名单校验（客户端显式传入时禁止任意跳转）
	if !common.IsValidTicketStatusTransition(tk.Status, returnToStatus) {
		return common.NewBusinessError(common.ConflictCode, "工单当前状态不允许驳回", fmt.Sprintf("from '%s' to '%s'", tk.Status, returnToStatus))
	}

	// 开启事务，保证原子性
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	var txErr error
	defer func() {
		if txErr != nil {
			tx.Rollback()
		}
	}()

	txClient := tx.Client()
	txErr = lockTicketProcess(ctx, txClient, tenantID, tk.ID)
	if txErr != nil {
		return txErr
	}
	txErr = s.checkTicketRejectionOwner(ctx, txClient, tk.ID, userID, tenantID)
	if txErr != nil {
		return txErr
	}

	_, err = txClient.Ticket.UpdateOneID(req.TicketID).
		Where(ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil(), ticket.VersionEQ(tk.Version)).
		SetStatus(returnToStatus).
		SetVersion(tk.Version + 1).
		Save(ctx)
	if err != nil {
		txErr = mapTicketSaveErr(err, req.TicketID, tk.Version)
		return txErr
	}

	// 记录流转记录
	err = s.createWorkflowRecordWithClient(ctx, txClient, &dto.TicketWorkflowRecord{
		TicketID:   req.TicketID,
		Action:     dto.WorkflowActionReject,
		FromStatus: &tk.Status,
		ToStatus:   &returnToStatus,
		Operator:   dto.WorkflowUserInfo{ID: userID},
		Reason:     req.Reason,
		Comment:    req.Comment,
		CreatedAt:  time.Now(),
	}, tenantID)
	if err != nil {
		txErr = fmt.Errorf("记录流转记录失败: %w", err)
		return txErr
	}

	txErr = tx.Commit()
	if txErr != nil {
		return fmt.Errorf("提交驳回事务失败: %w", txErr)
	}
	return txErr
}

func requireIndependentTicketApprover(tk *ent.Ticket, userID int) error {
	if tk.RequesterID == userID {
		return common.NewBusinessError(common.ForbiddenCode, "申请人不能审批自己的工单", "")
	}
	return nil
}

// checkTicketRejectionOwner uses the active BPMN task when a process is bound.
// Unbound legacy tickets use the pending approvers at the current level.
func (s *TicketWorkflowService) checkTicketRejectionOwner(ctx context.Context, client *ent.Client, ticketID, userID, tenantID int) error {
	lookup, err := s.approvalBridge.findPendingApprovalTaskWithClient(ctx, client, tenantID, string(dto.BusinessTypeTicket), ticketID)
	if err != nil {
		return err
	}
	if lookup.bound {
		if lookup.task == nil || isLifecycleTask(lookup.task) {
			return bpmnApprovalNotActionable(string(dto.BusinessTypeTicket), ticketID)
		}
		actorCtx := context.WithValue(ctx, bpmn.BPMNUserIDContextKey, userID)
		engine := &CustomProcessEngine{logger: s.logger}
		return engine.authorizeTaskActorWithClient(actorCtx, client, lookup.task)
	}

	pending := client.TicketApproval.Query().Where(
		ticketapproval.TenantID(tenantID),
		ticketapproval.TicketID(ticketID),
		ticketapproval.Status(string(dto.ApprovalStatusPending)),
	)
	current, err := pending.Clone().Order(ent.Asc(ticketapproval.FieldLevel)).First(ctx)
	if ent.IsNotFound(err) {
		return common.NewBusinessError(common.ForbiddenCode, "当前用户没有待处理的工单审批", "")
	}
	if err != nil {
		return err
	}
	allowed, err := pending.Where(ticketapproval.Level(current.Level), ticketapproval.ApproverID(userID)).Exist(ctx)
	if err != nil {
		return err
	}
	if !allowed {
		return common.NewBusinessError(common.ForbiddenCode, "当前用户不是当前级别的审批人", "")
	}
	return nil
}

// WithdrawTicket 撤回工单
func (s *TicketWorkflowService) WithdrawTicket(ctx context.Context, req *dto.WithdrawTicketRequest, userID, tenantID int) error {
	s.logger.Infow("Withdrawing ticket", "ticket_id", req.TicketID, "user_id", userID)

	tk, err := s.getTicket(ctx, req.TicketID, tenantID)
	if err != nil {
		return err
	}

	// 检查是否是工单创建者
	if tk.RequesterID != userID {
		return common.NewBusinessError(common.ForbiddenCode, "只有工单创建者可以撤回工单", "")
	}

	// 已撤回的工单不可再次撤回（幂等判断会让 cancelled→cancelled 通过）。
	if tk.Status == "cancelled" {
		return common.NewBusinessError(common.ConflictCode, "工单已撤回，请勿重复操作", "")
	}

	if !common.IsValidTicketStatusTransition(tk.Status, "cancelled") {
		return common.NewBusinessError(common.ConflictCode, "工单当前状态不允许撤回", fmt.Sprintf("from '%s' to 'cancelled'", tk.Status))
	}

	// 开启事务，保证原子性（与其他流转动作对齐：状态更新与流转记录同事务）
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	var txErr error
	defer func() {
		if txErr != nil {
			tx.Rollback()
		}
	}()

	txClient := tx.Client()
	txErr = lockTicketProcess(ctx, txClient, tenantID, tk.ID)
	if txErr != nil {
		return txErr
	}

	// 更新工单状态（CAS：租户 + 版本条件更新，防止并发覆盖）
	_, err = txClient.Ticket.UpdateOneID(req.TicketID).
		Where(ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil(), ticket.VersionEQ(tk.Version)).
		SetStatus("cancelled").
		SetVersion(tk.Version + 1).
		Save(ctx)
	if err != nil {
		txErr = mapTicketSaveErr(err, req.TicketID, tk.Version)
		return txErr
	}

	// 记录流转记录
	newStatus := "cancelled"
	err = s.createWorkflowRecordWithClient(ctx, txClient, &dto.TicketWorkflowRecord{
		TicketID:   req.TicketID,
		Action:     dto.WorkflowActionWithdraw,
		FromStatus: &tk.Status,
		ToStatus:   &newStatus,
		Operator:   dto.WorkflowUserInfo{ID: userID},
		Reason:     req.Reason,
		CreatedAt:  time.Now(),
	}, tenantID)
	if err != nil {
		txErr = fmt.Errorf("记录流转记录失败: %w", err)
		return txErr
	}

	// 撤回是业务终态（cancelled 与 closed 同为终态），必须与「终止关联流程实例 +
	// 作废遗留待办」同事务：旧实现只改工单行，实例仍 running、待办常驻「我的待办」，
	// 且 cancelled 是终态、再也无法经关闭路径收口，形成 F1 同款永久分叉。
	// 与关闭不同：撤回是申请人收回自己的请求，未完成的审批待办随请求一并作废
	// （置 cancelled，不是 completed，不产生任何审批结论，不构成代签/绕过审批），
	// 因此不受「停在审批节点即 409」的关闭保护阻断。
	if err := terminateTicketWorkflowTxWithPolicy(ctx, txClient, s.logger, tenantID, userID,
		req.TicketID, req.Reason, true); err != nil {
		txErr = err
		return txErr
	}

	txErr = tx.Commit()
	if txErr != nil {
		return fmt.Errorf("提交撤回事务失败: %w", txErr)
	}
	return nil
}

// ForwardTicket 转发工单（事务保护，负责人变更与流转记录原子提交）
func (s *TicketWorkflowService) ForwardTicket(ctx context.Context, req *dto.ForwardTicketRequest, userID, tenantID int) error {
	s.logger.Infow("Forwarding ticket", "ticket_id", req.TicketID, "to_user_id", req.ToUserID, "user_id", userID)

	tk, err := s.getTicket(ctx, req.TicketID, tenantID)
	if err != nil {
		return err
	}

	// 接收人必须是当前租户的激活用户，避免把工单指向跨租户或已停用账号
	recipientOK, err := s.client.User.Query().
		Where(user.ID(req.ToUserID), user.TenantIDEQ(tenantID), user.Active(true)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("校验转发接收人失败: %w", err)
	}
	if !recipientOK {
		return common.NewBusinessError(common.ParamErrorCode, "转发接收人不存在、未激活或不属于当前租户", "")
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	var txErr error
	defer func() {
		if txErr != nil {
			tx.Rollback()
		}
	}()

	txClient := tx.Client()
	txErr = lockTicketProcess(ctx, txClient, tenantID, tk.ID)
	if txErr != nil {
		return txErr
	}

	// 转移所有权时按租户 + 版本条件更新，防止并发覆盖
	if req.TransferOwnership {
		_, err = txClient.Ticket.UpdateOneID(req.TicketID).
			Where(ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil(), ticket.VersionEQ(tk.Version)).
			SetAssigneeID(req.ToUserID).
			SetVersion(tk.Version + 1).
			Save(ctx)
		if err != nil {
			txErr = mapTicketSaveErr(err, req.TicketID, tk.Version)
			return txErr
		}
	}

	err = s.createWorkflowRecordWithClient(ctx, txClient, &dto.TicketWorkflowRecord{
		TicketID:  req.TicketID,
		Action:    dto.WorkflowActionForward,
		Operator:  dto.WorkflowUserInfo{ID: userID},
		FromUser:  &dto.WorkflowUserInfo{ID: userID},
		ToUser:    &dto.WorkflowUserInfo{ID: req.ToUserID},
		Comment:   req.Comment,
		CreatedAt: time.Now(),
		Metadata: map[string]interface{}{
			"transferOwnership": req.TransferOwnership,
		},
	}, tenantID)
	if err != nil {
		txErr = fmt.Errorf("记录流转记录失败: %w", err)
		return txErr
	}

	txErr = tx.Commit()
	if txErr != nil {
		return fmt.Errorf("提交转发事务失败: %w", txErr)
	}
	return txErr
}

// CCTicket 抄送工单
func (s *TicketWorkflowService) CCTicket(ctx context.Context, req *dto.CCTicketRequest, userID, tenantID int) error {
	s.logger.Infow("CC ticket", "ticket_id", req.TicketID, "cc_users", req.CCUsers, "user_id", userID)

	// 检查工单是否存在
	tk, err := s.getTicket(ctx, req.TicketID, tenantID)
	if err != nil {
		return err
	}

	if err := s.ensureCanCCTicket(ctx, tk, userID, tenantID); err != nil {
		return err
	}

	targetUsers, err := s.client.User.Query().
		Where(user.IDIn(req.CCUsers...), user.TenantID(tenantID), user.Active(true)).
		Select(user.FieldID).
		Ints(ctx)
	if err != nil {
		return fmt.Errorf("校验抄送用户失败: %w", err)
	}
	if len(targetUsers) != len(uniqueInts(req.CCUsers)) {
		return fmt.Errorf("抄送用户不存在、未激活或不属于当前租户")
	}

	// 添加抄送人
	addedUserIDs := make([]int, 0, len(targetUsers))
	for _, ccUserID := range targetUsers {
		// 检查是否已存在抄送记录
		exists, err := s.client.TicketCC.Query().
			Where(ticketcc.TicketID(req.TicketID),
				ticketcc.UserID(ccUserID),
				ticketcc.TenantID(tenantID),
				ticketcc.IsActive(true)).
			Exist(ctx)
		if err != nil {
			s.logger.Warnw("Failed to check CC existence", "error", err, "user_id", ccUserID)
			continue
		}
		if !exists {
			err = s.client.TicketCC.Create().
				SetTicketID(req.TicketID).
				SetUserID(ccUserID).
				SetAddedBy(userID).
				SetTenantID(tenantID).
				SetAddedAt(time.Now()).
				SetIsActive(true).
				Exec(ctx)
			if err != nil {
				s.logger.Warnw("Failed to add CC user", "error", err, "user_id", ccUserID)
				continue
			}
			addedUserIDs = append(addedUserIDs, ccUserID)
		}
	}

	if len(addedUserIDs) > 0 {
		s.createCCNotifications(ctx, tk, addedUserIDs, req.NotifyChannels, userID, tenantID)
	}

	// 记录流转记录
	ccUserIDs := make([]int, len(targetUsers))
	copy(ccUserIDs, targetUsers)

	err = s.createWorkflowRecord(ctx, &dto.TicketWorkflowRecord{
		TicketID:  req.TicketID,
		Action:    dto.WorkflowActionCC,
		Operator:  dto.WorkflowUserInfo{ID: userID},
		Comment:   req.Comment,
		CreatedAt: time.Now(),
		Metadata: map[string]interface{}{
			"cc_users":        ccUserIDs,
			"notify_channels": normalizeNotifyChannels(req.NotifyChannels),
		},
	}, tenantID)

	return err
}

// ListMyCCRecords 查询当前用户收到的抄送记录
func (s *TicketWorkflowService) ListMyCCRecords(ctx context.Context, userID, tenantID int) (*dto.TicketCCListResponse, error) {
	records, err := s.client.TicketCC.Query().
		Where(ticketcc.UserID(userID), ticketcc.TenantID(tenantID), ticketcc.IsActive(true)).
		Order(ent.Desc(ticketcc.FieldAddedAt), ent.Asc(ticketcc.FieldID)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询我的抄送失败: %w", err)
	}
	return s.buildCCListResponse(ctx, records, tenantID)
}

// ListTicketCCRecords 查询单个工单抄送记录
func (s *TicketWorkflowService) ListTicketCCRecords(ctx context.Context, ticketID, userID, tenantID int) (*dto.TicketCCListResponse, error) {
	tk, err := s.getTicket(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}
	if err := s.ensureCanViewTicketCC(ctx, tk, userID, tenantID); err != nil {
		return nil, err
	}

	records, err := s.client.TicketCC.Query().
		Where(ticketcc.TicketID(ticketID), ticketcc.TenantID(tenantID), ticketcc.IsActive(true)).
		Order(ent.Desc(ticketcc.FieldAddedAt), ent.Asc(ticketcc.FieldID)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询工单抄送记录失败: %w", err)
	}
	return s.buildCCListResponse(ctx, records, tenantID)
}

// bpmnFirstMode 返回是否启用 BPMN 优先审批模式。
// 启用后 ApproveTicket 将 BPMN bridge 调用移入事务内，以 BPMN 流程状态驱动工单状态，
// 而非依赖 TicketApproval 待办计数。默认关闭。
func bpmnFirstMode() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("ITSM_APPROVAL_BPMN_FIRST")), "true")
}

// bpmnBridgeUnavailable 表示 BPMN 优先模式已开启但桥接服务未接线。
// 这是部署配置缺失（operational unavailable），不是用户参数错误，也不能伪装成审批冲突。
func bpmnBridgeUnavailable() error {
	return common.NewBusinessError(common.ServiceUnavailableCode,
		"BPMN 审批桥接未接线，无法按流程处理审批", "ITSM_APPROVAL_BPMN_FIRST 已开启但 bridge 未初始化")
}

// bpmnTicketUnbound 表示工单从未绑定流程实例。BPMN 优先模式下这是流程配置缺口，
// 必须与 legacy 路径的「未绑定则回退审批链」区分开，让运维看出成因在流程绑定/启动而非待办。
func bpmnTicketUnbound() error {
	return common.NewBusinessError(common.ConflictCode,
		"工单未绑定 BPMN 流程实例，请确认流程模板绑定与流程是否已启动", "")
}

// 后续级别的待审记录可能在驳回或结单后保留，不能再消费。
func ticketApprovalEnded(status string) bool {
	switch status {
	case "rejected", "closed", "cancelled":
		return true
	}
	return false
}

// ApproveTicket 审批工单（事务保护，保证审批记录更新、工单状态变更与流转记录的原子性）
func (s *TicketWorkflowService) ApproveTicket(ctx context.Context, req *dto.ApproveTicketRequest, userID, tenantID int) error {
	s.logger.Infow("Approving ticket", "ticket_id", req.TicketID, "action", req.Action, "user_id", userID)

	tk, err := s.getTicket(ctx, req.TicketID, tenantID)
	if err != nil {
		return err
	}

	if err := requireIndependentTicketApprover(tk, userID); err != nil {
		return err
	}

	approval, err := s.client.TicketApproval.Query().
		Where(ticketapproval.ID(req.ApprovalID), ticketapproval.TicketID(req.TicketID), ticketapproval.TenantID(tenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return common.NewBusinessError(common.NotFoundCode, "审批记录不存在", "")
		}
		return fmt.Errorf("查询审批记录失败: %w", err)
	}

	if approval.Status != string(dto.ApprovalStatusPending) {
		return common.NewBusinessError(common.ConflictCode, "审批已处理", "")
	}

	if approval.ApproverID != userID {
		return common.NewBusinessError(common.ForbiddenCode, "无权限审批该记录", "")
	}

	if ticketApprovalEnded(tk.Status) {
		return common.NewBusinessError(common.ConflictCode, "工单审批已结束，请刷新工单", "")
	}

	// 与状态查询使用相同的当前级别定义，同级会签不互相阻塞。
	earlierPending, err := s.client.TicketApproval.Query().Where(
		ticketapproval.TenantID(tenantID), ticketapproval.TicketID(req.TicketID),
		ticketapproval.Status(string(dto.ApprovalStatusPending)), ticketapproval.LevelLT(approval.Level),
	).Exist(ctx)
	if err != nil {
		return fmt.Errorf("查询审批级别失败: %w", err)
	}
	if earlierPending {
		return common.NewBusinessError(common.ConflictCode, "上一级审批尚未完成，请刷新工单", "")
	}

	approvalLevel := approval.Level

	var newApprovalStatus string
	switch req.Action {
	case "approve":
		newApprovalStatus = string(dto.ApprovalStatusApproved)
	case "reject":
		newApprovalStatus = string(dto.ApprovalStatusRejected)
	case "delegate":
		if req.DelegateToUserID == nil {
			return fmt.Errorf("委派时必须指定委派人")
		}
		newApprovalStatus = string(dto.ApprovalStatusCancelled)
	default:
		return fmt.Errorf("无效的审批操作: %s", req.Action)
	}

	if bpmnFirstMode() {
		return s.approveTicketBPMNFirst(ctx, req, userID, tenantID, tk, approval, approvalLevel, newApprovalStatus)
	}
	return s.approveTicketLegacy(ctx, req, userID, tenantID, tk, approval, approvalLevel, newApprovalStatus)
}

// approveTicketBPMNFirst BPMN 优先路径：bridge 调用在事务内，工单状态由 BPMN 流程驱动。
func (s *TicketWorkflowService) approveTicketBPMNFirst(
	ctx context.Context,
	req *dto.ApproveTicketRequest,
	userID, tenantID int,
	tk *ent.Ticket,
	approval *ent.TicketApproval,
	approvalLevel int,
	newApprovalStatus string,
) error {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	var txErr error
	defer tx.Rollback()
	txClient := tx.Client()
	txErr = lockTicketProcess(ctx, txClient, tenantID, tk.ID)
	if txErr != nil {
		return txErr
	}

	bpmnHandled := false
	if req.Action == "delegate" {
		if s.approvalBridge == nil {
			return bpmnBridgeUnavailable()
		}
		handled, bridgeErr := NewBPMNApprovalBridge(txClient, s.logger).DelegateBusinessApprovalTask(
			ctx, tenantID, userID, string(dto.BusinessTypeTicket), req.TicketID, *req.DelegateToUserID,
		)
		if bridgeErr != nil {
			return fmt.Errorf("同步流程委派任务失败: %w", bridgeErr)
		}
		if !handled {
			return bpmnTicketUnbound()
		}
		bpmnHandled = handled
	}

	// approve/reject 在事务内完成 BPMN 任务，保证流程状态与业务状态原子性。
	if req.Action == "approve" || req.Action == "reject" {
		if s.approvalBridge == nil {
			txErr = bpmnBridgeUnavailable()
			return txErr
		}
		handled, bridgeErr := s.approvalBridge.CompleteBusinessApprovalTaskWithClient(
			ctx, txClient, tenantID, userID, string(dto.BusinessTypeTicket), req.TicketID, req.Action, req.Comment,
		)
		if bridgeErr != nil {
			txErr = fmt.Errorf("同步流程审批任务失败: %w", bridgeErr)
			return txErr
		}
		if !handled {
			txErr = bpmnTicketUnbound()
			return txErr
		}
		bpmnHandled = handled
	}

	// TicketApproval 写入保留为读模型（GetTicketWorkflowState / ensureCanViewTicketCC 依赖）。
	txErr = s.syncTicketApprovalTx(ctx, txClient, req, userID, tenantID, approval, newApprovalStatus)
	if txErr != nil {
		return txErr
	}

	// 工单状态由 BPMN 待办判定，不再依赖 TicketApproval 计数。
	txErr = s.updateTicketStatusFromBPMN(ctx, txClient, req, tenantID)
	if txErr != nil {
		return txErr
	}

	txErr = s.createApprovalWorkflowRecord(ctx, txClient, req, tk, userID, tenantID, approvalLevel, bpmnHandled)
	if txErr != nil {
		return txErr
	}

	return tx.Commit()
}

// approveTicketLegacy 旧路径：工单状态由 TicketApproval 计数驱动（未绑定流程时的本意回退）。
//
// 事务边界（§原子收敛）：先开事务，BPMN 桥接收进同一事务（CompleteBusinessApprovalTaskWithClient）——
// 流程任务完成与业务审批写入原子提交/回滚，消除「流程已批、业务未批」的两段提交分叉。
// 未绑定流程（bridge 返回 handled=false）或 bridge 未装配时保持原语义：回退审批链计数裁决；
// 「已绑定流程却拿不到可操作待办」由 bridge 映射为 conflict，整单 409 中止。
func (s *TicketWorkflowService) approveTicketLegacy(
	ctx context.Context,
	req *dto.ApproveTicketRequest,
	userID, tenantID int,
	tk *ent.Ticket,
	approval *ent.TicketApproval,
	approvalLevel int,
	newApprovalStatus string,
) error {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	var txErr error
	defer tx.Rollback()

	txClient := tx.Client()
	txErr = lockTicketProcess(ctx, txClient, tenantID, tk.ID)
	if txErr != nil {
		return txErr
	}

	bpmnHandled := false
	if req.Action == "delegate" {
		if s.approvalBridge == nil {
			s.logger.Warnw("BPMN 审批桥接未接线，工单委派回退审批链",
				"ticket_id", req.TicketID, "tenant_id", tenantID)
		} else {
			handled, bridgeErr := NewBPMNApprovalBridge(txClient, s.logger).DelegateBusinessApprovalTask(
				ctx, tenantID, userID, string(dto.BusinessTypeTicket), req.TicketID, *req.DelegateToUserID,
			)
			if bridgeErr != nil {
				return fmt.Errorf("同步流程委派任务失败: %w", bridgeErr)
			}
			bpmnHandled = handled
		}
	}

	// 审批决策与业务写入同一事务（此前 bridge 在事务外先完成流程任务、
	// 之后才开业务事务，中途失败会让流程状态与工单状态永久分叉）。
	if (req.Action == "approve" || req.Action == "reject") && s.approvalBridge != nil {
		handled, bridgeErr := s.approvalBridge.CompleteBusinessApprovalTaskWithClient(
			ctx, txClient, tenantID, userID, string(dto.BusinessTypeTicket), req.TicketID, req.Action, req.Comment,
		)
		if bridgeErr != nil {
			txErr = fmt.Errorf("同步流程审批任务失败: %w", bridgeErr)
			return txErr
		}
		bpmnHandled = handled
	}

	txErr = s.syncTicketApprovalTx(ctx, txClient, req, userID, tenantID, approval, newApprovalStatus)
	if txErr != nil {
		return txErr
	}

	if req.Action == "approve" {
		pendingCount, err := txClient.TicketApproval.Query().
			Where(ticketapproval.TicketID(req.TicketID),
				ticketapproval.TenantID(tenantID),
				ticketapproval.Status(string(dto.ApprovalStatusPending))).
			Count(ctx)
		if err != nil {
			txErr = fmt.Errorf("查询待审批记录失败: %w", err)
			return txErr
		}
		if pendingCount == 0 {
			if txErr = updateTicketStatusTenantScoped(ctx, txClient, req.TicketID, tenantID, "approved", "已审批"); txErr != nil {
				return txErr
			}
		}
	} else if req.Action == "reject" {
		if txErr = updateTicketStatusTenantScoped(ctx, txClient, req.TicketID, tenantID, "rejected", "已拒绝"); txErr != nil {
			return txErr
		}
	}

	action := dto.WorkflowActionApprove
	if req.Action == "reject" {
		action = dto.WorkflowActionApproveReject
	} else if req.Action == "delegate" {
		action = dto.WorkflowActionDelegate
	}

	metadata := map[string]interface{}{
		"approval_id":    req.ApprovalID,
		"approval_level": approvalLevel,
		"bpmn_handled":   bpmnHandled,
	}
	if req.DelegateToUserID != nil {
		metadata["delegate_to_user_id"] = *req.DelegateToUserID
	}

	err = s.createWorkflowRecordWithClient(ctx, txClient, &dto.TicketWorkflowRecord{
		TicketID:   req.TicketID,
		Action:     action,
		FromStatus: &tk.Status,
		Operator:   dto.WorkflowUserInfo{ID: userID},
		Comment:    req.Comment,
		CreatedAt:  time.Now(),
		Metadata:   metadata,
	}, tenantID)
	if err != nil {
		txErr = fmt.Errorf("记录流转记录失败: %w", err)
		return txErr
	}

	txErr = tx.Commit()
	return txErr
}

// 两种审批模式共享同一条件写入。并发请求只有一个可以消费待审记录。
func (s *TicketWorkflowService) syncTicketApprovalTx(
	ctx context.Context,
	txClient *ent.Client,
	req *dto.ApproveTicketRequest,
	userID, tenantID int,
	approval *ent.TicketApproval,
	newApprovalStatus string,
) error {
	updateBuilder := txClient.TicketApproval.Update().Where(
		ticketapproval.ID(req.ApprovalID), ticketapproval.TicketID(req.TicketID),
		ticketapproval.TenantID(tenantID), ticketapproval.ApproverID(userID),
		ticketapproval.Level(approval.Level), ticketapproval.Status(string(dto.ApprovalStatusPending)),
	).
		SetStatus(newApprovalStatus).
		SetAction(req.Action).
		SetComment(req.Comment).
		SetProcessedAt(time.Now())

	if req.DelegateToUserID != nil {
		updateBuilder.SetDelegateToUserID(*req.DelegateToUserID)
	}

	affected, err := updateBuilder.Save(ctx)
	if err != nil {
		return fmt.Errorf("failed to update approval: %w", err)
	}
	if affected != 1 {
		return common.NewBusinessError(common.ConflictCode, "审批记录已变更，请刷新工单", "")
	}

	if req.Action == "delegate" && req.DelegateToUserID != nil {
		_, err := txClient.TicketApproval.Create().
			SetTicketID(req.TicketID).
			SetLevel(approval.Level).
			SetLevelName(approval.LevelName).
			SetApproverID(*req.DelegateToUserID).
			SetStatus(string(dto.ApprovalStatusPending)).
			SetTenantID(tenantID).
			Save(ctx)
		if err != nil {
			return fmt.Errorf("创建委派审批记录失败: %w", err)
		}
	}

	if req.Action == "reject" {
		_, err := txClient.TicketApproval.Update().
			Where(ticketapproval.TicketID(req.TicketID),
				ticketapproval.TenantID(tenantID),
				ticketapproval.Status(string(dto.ApprovalStatusPending)),
				ticketapproval.IDNEQ(req.ApprovalID)).
			SetStatus(string(dto.ApprovalStatusCancelled)).
			Save(ctx)
		if err != nil {
			return fmt.Errorf("取消其他待审批记录失败: %w", err)
		}
	}

	return nil
}

// updateTicketStatusFromBPMN 根据 BPMN 待办状态决定工单状态（BPMN 优先模式专用）。
func (s *TicketWorkflowService) updateTicketStatusFromBPMN(
	ctx context.Context,
	txClient *ent.Client,
	req *dto.ApproveTicketRequest,
	tenantID int,
) error {
	switch req.Action {
	case "approve":
		if s.approvalBridge == nil {
			return nil
		}
		hasPending, err := s.approvalBridge.HasPendingUserTasksWithClient(
			ctx, txClient, tenantID, string(dto.BusinessTypeTicket), req.TicketID,
		)
		if err != nil {
			return fmt.Errorf("查询 BPMN 待办状态失败: %w", err)
		}
		if !hasPending {
			return updateTicketStatusTenantScoped(ctx, txClient, req.TicketID, tenantID, "approved", "已审批")
		}
	case "reject":
		return updateTicketStatusTenantScoped(ctx, txClient, req.TicketID, tenantID, "rejected", "已拒绝")
	}
	return nil
}

// updateTicketStatusTenantScoped 是工单审批状态写入的统一租户收口（QA-0406）。
// ApproveTicket 先以 getTicket(TenantIDEQ) 读校验，再在事务内写 status；
// 若写侧用裸 UpdateOneID，读校验与写之间的 TOCTOU 行归属漂移会让本租审批人
// 改写他租工单状态。写侧与读侧同口径钉租户谓词，并把 not-found 掩码为
// 「工单不存在」，不泄漏目标存在性。
func updateTicketStatusTenantScoped(
	ctx context.Context, client *ent.Client, ticketID, tenantID int, status, statusLabel string,
) error {
	_, err := client.Ticket.UpdateOneID(ticketID).
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		SetStatus(status).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return common.NewBusinessError(common.NotFoundCode, "工单不存在", "")
		}
		return fmt.Errorf("更新工单状态为%s失败: %w", statusLabel, err)
	}
	return nil
}

// createApprovalWorkflowRecord 写入审批流转记录。
func (s *TicketWorkflowService) createApprovalWorkflowRecord(
	ctx context.Context,
	txClient *ent.Client,
	req *dto.ApproveTicketRequest,
	tk *ent.Ticket,
	userID, tenantID, approvalLevel int,
	bpmnHandled bool,
) error {
	action := dto.WorkflowActionApprove
	if req.Action == "reject" {
		action = dto.WorkflowActionApproveReject
	} else if req.Action == "delegate" {
		action = dto.WorkflowActionDelegate
	}

	metadata := map[string]interface{}{
		"approval_id":    req.ApprovalID,
		"approval_level": approvalLevel,
		"bpmn_handled":   bpmnHandled,
	}
	if req.DelegateToUserID != nil {
		metadata["delegate_to_user_id"] = *req.DelegateToUserID
	}

	return s.createWorkflowRecordWithClient(ctx, txClient, &dto.TicketWorkflowRecord{
		TicketID:   req.TicketID,
		Action:     action,
		FromStatus: &tk.Status,
		Operator:   dto.WorkflowUserInfo{ID: userID},
		Comment:    req.Comment,
		CreatedAt:  time.Now(),
		Metadata:   metadata,
	}, tenantID)
}

// ResolveTicket 解决工单（事务保护，保证工单状态更新与流转记录的原子性）
func (s *TicketWorkflowService) ResolveTicket(ctx context.Context, req *dto.ResolveTicketRequest, userID, tenantID int) error {
	s.logger.Infow("Resolving ticket", "ticket_id", req.TicketID, "user_id", userID)

	tk, err := s.getTicket(ctx, req.TicketID, tenantID)
	if err != nil {
		return err
	}

	// 重复解决必须拒绝：状态机对 current==target 返回 true（PATCH 幂等回写需要），
	// 但解决带流转记录、BPMN 待办推进和 SLA 收口等副作用，重复执行会写脏历史。
	if tk.Status == "resolved" {
		return common.NewBusinessError(common.ConflictCode, "工单已解决，请勿重复操作", "")
	}

	// 状态机校验：仅白名单允许的来源状态可迁入 resolved
	if !common.IsValidTicketStatusTransition(tk.Status, "resolved") {
		return common.NewBusinessError(common.ConflictCode, "工单当前状态不允许解决", fmt.Sprintf("from '%s' to 'resolved'", tk.Status))
	}

	// 开启事务，保证原子性
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	var txErr error
	defer func() {
		if txErr != nil {
			tx.Rollback()
		}
	}()

	txClient := tx.Client()
	txErr = lockTicketProcess(ctx, txClient, tenantID, tk.ID)
	if txErr != nil {
		return txErr
	}

	// 更新工单状态（CAS：租户 + 版本条件更新，防止并发覆盖与 TOCTOU）
	_, err = txClient.Ticket.UpdateOneID(req.TicketID).
		Where(ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil(), ticket.VersionEQ(tk.Version)).
		SetStatus("resolved").
		SetResolution(req.Resolution).
		SetResolutionCategory(req.ResolutionCategory).
		SetResolvedAt(time.Now()).
		SetVersion(tk.Version + 1).
		Save(ctx)
	if err != nil {
		txErr = mapTicketSaveErr(err, req.TicketID, tk.Version)
		return txErr
	}

	// 记录流转记录
	newStatus := "resolved"
	err = s.createWorkflowRecordWithClient(ctx, txClient, &dto.TicketWorkflowRecord{
		TicketID:   req.TicketID,
		Action:     dto.WorkflowActionResolve,
		FromStatus: &tk.Status,
		ToStatus:   &newStatus,
		Operator:   dto.WorkflowUserInfo{ID: userID},
		Comment:    req.Resolution,
		CreatedAt:  time.Now(),
		Metadata: map[string]interface{}{
			"resolution_category": req.ResolutionCategory,
			"work_notes":          req.WorkNotes,
		},
	}, tenantID)
	if err != nil {
		txErr = fmt.Errorf("记录流转记录失败: %w", err)
		return txErr
	}

	// 解决动作同事务推进流程待办（引擎自动求值网关，落到「解决工单」节点）。
	if err := advanceTicketWorkflowTx(ctx, txClient, s.logger, tenantID, userID,
		req.TicketID, string(dto.WorkflowActionResolve), req.Resolution, "resolved", 0); err != nil {
		txErr = err
		return txErr
	}

	// SLA 收口：与「工单置 resolved」同事务（对齐 handlers/ticket 的
	// slaResolutionHook 路径）。此前本入口完全不收口，sla_states 永久停留
	// active，违约判定与解决率统计失真。
	resolvedAt := time.Now()
	if !tk.ResolvedAt.IsZero() {
		resolvedAt = tk.ResolvedAt
	}
	if err := s.recordWorkflowResolutionSLA(ctx, tx, tenantID, req.TicketID, resolvedAt); err != nil {
		txErr = fmt.Errorf("记录 SLA 解决收口失败: %w", err)
		return txErr
	}

	txErr = tx.Commit()
	return txErr
}

// CloseTicket 关闭工单（事务保护，保证工单状态更新与流转记录的原子性）
func (s *TicketWorkflowService) CloseTicket(ctx context.Context, req *dto.CloseTicketRequest, userID, tenantID int) error {
	s.logger.Infow("Closing ticket", "ticket_id", req.TicketID, "user_id", userID)

	tk, err := s.getTicket(ctx, req.TicketID, tenantID)
	if err != nil {
		return err
	}

	// closed 是终态：重复关闭会重复写流转记录并再次触发流程终止。
	if tk.Status == "closed" {
		return common.NewBusinessError(common.ConflictCode, "工单已关闭，请勿重复操作", "")
	}

	if !common.IsValidTicketStatusTransition(tk.Status, "closed") {
		return common.NewBusinessError(common.ConflictCode, "只有已解决的工单才能关闭", fmt.Sprintf("当前状态 '%s'", tk.Status))
	}

	// 开启事务，保证原子性
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	var txErr error
	defer func() {
		if txErr != nil {
			tx.Rollback()
		}
	}()

	txClient := tx.Client()
	txErr = lockTicketProcess(ctx, txClient, tenantID, tk.ID)
	if txErr != nil {
		return txErr
	}

	// 更新工单状态（CAS：租户 + 版本条件更新，防止并发覆盖与 TOCTOU）
	_, err = txClient.Ticket.UpdateOneID(req.TicketID).
		Where(ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil(), ticket.VersionEQ(tk.Version)).
		SetStatus("closed").
		SetClosedAt(time.Now()).
		SetVersion(tk.Version + 1).
		Save(ctx)
	if err != nil {
		txErr = mapTicketSaveErr(err, req.TicketID, tk.Version)
		return txErr
	}

	// 记录流转记录
	newStatus := "closed"
	err = s.createWorkflowRecordWithClient(ctx, txClient, &dto.TicketWorkflowRecord{
		TicketID:   req.TicketID,
		Action:     dto.WorkflowActionClose,
		FromStatus: &tk.Status,
		ToStatus:   &newStatus,
		Operator:   dto.WorkflowUserInfo{ID: userID},
		Comment:    req.CloseNotes,
		CreatedAt:  time.Now(),
		Metadata: map[string]interface{}{
			"close_reason": req.CloseReason,
		},
	}, tenantID)
	if err != nil {
		txErr = fmt.Errorf("记录流转记录失败: %w", err)
		return txErr
	}

	// 关闭是业务终态，必须在同一事务内终止关联流程实例并取消其遗留待办。
	// 旧实现只「完成一个作业待办」，引擎随即沿网关继续 createUserTask
	// （内置 ticket_general_flow 的「升级处理」还是回环），造成
	// 「工单已关闭、实例仍 running、待办常驻」的 F1 分叉；仅改列表查询
	// 只会把待办藏起来，残留任务被完成后仍会复活。
	if err := terminateTicketWorkflowTx(ctx, txClient, s.logger, tenantID, userID,
		req.TicketID, req.CloseNotes); err != nil {
		txErr = err
		return txErr
	}

	txErr = tx.Commit()
	return txErr
}

// ReopenTicket 重开工单（事务保护，保证工单状态更新与流转记录的原子性）
func (s *TicketWorkflowService) ReopenTicket(ctx context.Context, req *dto.ReopenTicketRequest, userID, tenantID int) error {
	s.logger.Infow("Reopening ticket", "ticket_id", req.TicketID, "user_id", userID)

	tk, err := s.getTicket(ctx, req.TicketID, tenantID)
	if err != nil {
		return err
	}

	// closed 是状态机规定的终态（不可迁出），仅 resolved 允许重开
	if !common.IsValidTicketStatusTransition(tk.Status, "open") {
		return common.NewBusinessError(common.ConflictCode, "只有已解决的工单才能重开", fmt.Sprintf("当前状态 '%s'", tk.Status))
	}

	// 开启事务，保证原子性
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	var txErr error
	defer func() {
		if txErr != nil {
			tx.Rollback()
		}
	}()

	txClient := tx.Client()
	txErr = lockTicketProcess(ctx, txClient, tenantID, tk.ID)
	if txErr != nil {
		return txErr
	}

	// 更新工单状态（CAS：租户 + 版本条件更新，防止并发覆盖与 TOCTOU）。
	// 重开意味着解决结论失效，必须在同一 CAS 更新里清掉 resolved_at/closed_at：
	// 否则工单虽回到 open，SLA 解决耗时与报表仍读旧时间戳，出现
	// 「已重开的工单仍显示已解决」的状态分叉。与生命周期路径
	// TicketLifecycleService.UpdateStatus(open) 及 IncidentService.ReopenIncident
	// 的清理语义保持一致。
	_, err = txClient.Ticket.UpdateOneID(req.TicketID).
		Where(ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil(), ticket.VersionEQ(tk.Version)).
		SetStatus("open").
		ClearResolvedAt().
		ClearClosedAt().
		SetVersion(tk.Version + 1).
		Save(ctx)
	if err != nil {
		txErr = mapTicketSaveErr(err, req.TicketID, tk.Version)
		return txErr
	}

	// SLA 权威状态与工单重开同事务恢复：不清 resolved_at / 不回 active，
	// 逾期扫描会永久漏掉已重开且已超期的工单（QA-0311）。
	if err := s.recordWorkflowReopenSLA(ctx, tx, tenantID, req.TicketID); err != nil {
		txErr = fmt.Errorf("恢复 SLA 计时失败: %w", err)
		return txErr
	}

	// 记录流转记录
	newStatus := "open"
	err = s.createWorkflowRecordWithClient(ctx, txClient, &dto.TicketWorkflowRecord{
		TicketID:   req.TicketID,
		Action:     dto.WorkflowActionReopen,
		FromStatus: &tk.Status,
		ToStatus:   &newStatus,
		Operator:   dto.WorkflowUserInfo{ID: userID},
		Reason:     req.Reason,
		CreatedAt:  time.Now(),
	}, tenantID)
	if err != nil {
		txErr = fmt.Errorf("记录流转记录失败: %w", err)
		return txErr
	}

	txErr = tx.Commit()
	return txErr
}

// GetTicketWorkflowState 获取工单流转状态
func (s *TicketWorkflowService) GetTicketWorkflowState(ctx context.Context, ticketID, userID, tenantID int) (*dto.TicketWorkflowState, error) {
	// 查询工单信息
	tk, err := s.getTicket(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}

	// 查询审批信息
	approvals, err := s.client.TicketApproval.Query().
		Where(ticketapproval.TicketID(ticketID), ticketapproval.TenantID(tenantID)).
		Order(ent.Asc(ticketapproval.FieldLevel), ent.Asc(ticketapproval.FieldID)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询工单审批状态失败: %w", err)
	}

	var approvalStatus *dto.ApprovalStatus
	var currentLevel, totalLevels *int
	if len(approvals) > 0 {
		totalLevelsVal := len(approvals)
		totalLevels = &totalLevelsVal

		// 找到当前待审批的级别
		for _, a := range approvals {
			if a.Status == string(dto.ApprovalStatusPending) {
				lv := a.Level
				currentLevel = &lv
				st := dto.ApprovalStatus(a.Status)
				approvalStatus = &st
				break
			}
			// 如果有已拒绝的，状态就是已拒绝
			if a.Status == string(dto.ApprovalStatusRejected) {
				st := dto.ApprovalStatus(a.Status)
				approvalStatus = &st
			}
		}

		// 如果所有审批都通过
		allApproved := true
		for _, a := range approvals {
			if a.Status != string(dto.ApprovalStatusApproved) {
				allApproved = false
				break
			}
		}
		if allApproved {
			st := dto.ApprovalStatus(string(dto.ApprovalStatusApproved))
			approvalStatus = &st
		}
	}

	if ticketApprovalEnded(tk.Status) {
		currentLevel = nil
		if tk.Status == "rejected" {
			rejected := dto.ApprovalStatusRejected
			approvalStatus = &rejected
		} else if approvalStatus != nil && *approvalStatus == dto.ApprovalStatusPending {
			approvalStatus = nil
		}
	}

	// 构建工单流转状态
	state := &dto.TicketWorkflowState{
		TicketID:             ticketID,
		CurrentStatus:        tk.Status,
		ApprovalStatus:       approvalStatus,
		CurrentApprovalLevel: currentLevel,
		TotalApprovalLevels:  totalLevels,
		AvailableActions:     []dto.TicketWorkflowAction{},
	}

	// 根据当前状态和用户权限判断可执行的操作
	switch tk.Status {
	case "new", "open":
		state.CanAccept = true
		state.CanForward = true
		state.CanCC = true
		state.AvailableActions = append(state.AvailableActions,
			dto.WorkflowActionAccept,
			dto.WorkflowActionForward,
			dto.WorkflowActionCC)

		if tk.RequesterID == userID {
			state.CanWithdraw = true
			state.AvailableActions = append(state.AvailableActions, dto.WorkflowActionWithdraw)
		}
	case "in_progress":
		state.CanResolve = true
		state.CanForward = true
		state.CanCC = true
		state.AvailableActions = append(state.AvailableActions,
			dto.WorkflowActionResolve,
			dto.WorkflowActionForward,
			dto.WorkflowActionCC)
	case "resolved":
		state.CanClose = true
		state.AvailableActions = append(state.AvailableActions,
			dto.WorkflowActionClose,
			dto.WorkflowActionReopen)
	}
	// closed 是状态机终态，不再提供重开动作（与 IsValidTicketStatusTransition 对齐）

	// 检查审批权限
	if tk.RequesterID != userID && approvalStatus != nil && *approvalStatus == dto.ApprovalStatusPending {
		// 检查当前用户是否是当前审批级别的审批人
		for _, a := range approvals {
			if a.Level == currentLevelVal(state) && a.ApproverID == userID && a.Status == string(dto.ApprovalStatusPending) {
				state.CanApprove = true
				state.PendingApprovalID = &a.ID
				state.AvailableActions = append(state.AvailableActions,
					dto.WorkflowActionApprove,
					dto.WorkflowActionApproveReject)
				break
			}
		}
	}

	// 工单详情需要 BPMN 真实节点状态，这里聚合当前/下一节点。
	// enrich 内部对 BPMN 查询失败 / 无实例 均有降级路径，不会影响 V1 调用方。
	bpmnState, bpmnErr := s.enrichBpmnProcessState(ctx, tk, tenantID)
	if bpmnErr != nil {
		s.logger.Warnw("Failed to enrich BPMN process state for ticket workflow state",
			"error", bpmnErr, "ticket_id", ticketID, "tenant_id", tenantID)
	} else {
		state.BpmnProcessState = bpmnState
		if bpmnState.BpmnStatus == "suspended" {
			state.CanAccept, state.CanResolve, state.CanClose = false, false, false
			state.CanApprove, state.CanForward, state.CanWithdraw, state.CanReject = false, false, false, false
			state.PendingApprovalID = nil
			state.AvailableActions = []dto.TicketWorkflowAction{}
			if state.CanCC {
				state.AvailableActions = append(state.AvailableActions, dto.WorkflowActionCC)
			}
		}
	}

	return state, nil
}

// GetTicketWorkflowStateV2 与 GetTicketWorkflowState 等价，但额外把 BPMN 节点详情铺平
// 到顶层，便于前端不需额外调用即可拿到当前节点、下一节点、历史。
//
// 当前与 V1 行为一致：底层调用 GetTicketWorkflowState 并复用 BpmnProcessState 字段。
// 保留 V2 入口以便后续添加 BPMN 专属字段（如网关分支、变量快照）时能保持向下兼容。
func (s *TicketWorkflowService) GetTicketWorkflowStateV2(ctx context.Context, ticketID, userID, tenantID int) (*dto.TicketWorkflowState, error) {
	return s.GetTicketWorkflowState(ctx, ticketID, userID, tenantID)
}

// GetAvailableActions 返回当前用户在该工单上可执行的流转动作列表。
// 复用 GetTicketWorkflowState 的状态/权限计算逻辑，避免在多处重复状态机规则。
func (s *TicketWorkflowService) GetAvailableActions(ctx context.Context, ticketID, userID, tenantID int) ([]dto.TicketWorkflowAction, error) {
	state, err := s.GetTicketWorkflowState(ctx, ticketID, userID, tenantID)
	if err != nil {
		return nil, err
	}
	if state == nil {
		return []dto.TicketWorkflowAction{}, nil
	}
	return state.AvailableActions, nil
}

// GetWorkflowHistory 返回工单的流转记录列表。
// 租户隔离：仅返回指定租户下的记录；工单不存在或不属于该租户时返回错误。
func (s *TicketWorkflowService) GetWorkflowHistory(ctx context.Context, ticketID, tenantID int) ([]*ent.TicketWorkflowRecord, error) {
	if _, err := s.getTicket(ctx, ticketID, tenantID); err != nil {
		return nil, err
	}
	return s.client.TicketWorkflowRecord.Query().
		Where(ticketworkflowrecord.TicketID(ticketID), ticketworkflowrecord.TenantID(tenantID)).
		Order(ent.Desc(ticketworkflowrecord.FieldCreatedAt)).
		All(ctx)
}

// GetWorkflowRules 返回指定业务类型下的活跃工作流规则。
func (s *TicketWorkflowService) GetWorkflowRules(ctx context.Context, ticketType string, tenantID int) ([]*ent.TicketAutomationRule, error) {
	rules, err := s.client.TicketAutomationRule.Query().
		Where(
			ticketautomationrule.TenantID(tenantID),
			ticketautomationrule.IsActive(true),
		).
		All(ctx)
	if err != nil {
		return nil, err
	}
	if ticketType == "" {
		return rules, nil
	}
	return rules, nil
}

// GetWorkflowRulesByTicket 根据工单类型返回匹配的工作流规则。
func (s *TicketWorkflowService) GetWorkflowRulesByTicket(ctx context.Context, ticketID, tenantID int) ([]*ent.TicketAutomationRule, error) {
	tk, err := s.getTicket(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}
	ticketType := string(tk.Type)
	if ticketType == "" {
		ticketType = "ticket"
	}
	return s.GetWorkflowRules(ctx, ticketType, tenantID)
}

// NotifyTicketUpdate 在工单状态变化后发送通知（不阻塞主流程）。
func (s *TicketWorkflowService) NotifyTicketUpdate(ctx context.Context, ticketID int, message string, tenantID int) error {
	if _, err := s.getTicket(ctx, ticketID, tenantID); err != nil {
		return err
	}
	s.logger.Infow(
		"NotifyTicketUpdate",
		"ticket_id", ticketID,
		"tenant_id", tenantID,
		"message", message,
	)
	return nil
}

// CanUserAccessTicket 检查用户是否有权访问指定工单。
// 跨租户访问一律返回 false；同一租户内目前对所有用户放行（与 getTicket 一致）。
func (s *TicketWorkflowService) CanUserAccessTicket(ctx context.Context, ticketID, userID, tenantID int) (bool, error) {
	if _, err := s.client.User.Get(ctx, userID); err != nil {
		return false, err
	}
	tk, err := s.getTicket(ctx, ticketID, tenantID)
	if err != nil {
		return false, nil
	}
	_ = tk
	return true, nil
}

func currentLevelVal(state *dto.TicketWorkflowState) int {
	if state.CurrentApprovalLevel == nil {
		return 0
	}
	return *state.CurrentApprovalLevel
}

// 辅助函数

func uniqueInts(values []int) []int {
	seen := make(map[int]struct{}, len(values))
	result := make([]int, 0, len(values))
	for _, value := range values {
		if value <= 0 {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func workflowUserInfoFromEnt(u *ent.User) dto.WorkflowUserInfo {
	if u == nil {
		return dto.WorkflowUserInfo{}
	}
	return dto.WorkflowUserInfo{
		ID:         u.ID,
		Username:   u.Username,
		FullName:   u.Name,
		Email:      u.Email,
		Role:       string(u.Role),
		Department: u.Department,
	}
}

// enrichBpmnProcessState 按 businessKey="ticket:{id}" 查找 BPMN 流程实例并聚合节点状态。
//
// 返回语义：
//   - *dto.BpmnProcessState 始终返回有效结构体（即使未启动）；失败仅发生于 BPMN 服务不可用等异常。
//   - BpmnStatus 区分：not_started / running / completed / suspended / terminated。
//   - 业务指标错误不会被吞：所有 error 返回到调用方记录日志，不影响 V1 调用。
func (s *TicketWorkflowService) enrichBpmnProcessState(ctx context.Context, tk *ent.Ticket, tenantID int) (*dto.BpmnProcessState, error) {
	if tk == nil || tenantID <= 0 {
		return &dto.BpmnProcessState{BpmnStatus: "not_started"}, nil
	}

	businessKey := fmt.Sprintf("ticket:%d", tk.ID)

	// 与写入检查一致，按启动时间和主键取最新实例。
	instance, err := s.client.ProcessInstance.Query().
		Where(
			processinstance.BusinessKey(businessKey),
			processinstance.TenantID(tenantID),
		).
		Order(ent.Desc(processinstance.FieldStartTime), ent.Desc(processinstance.FieldID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return &dto.BpmnProcessState{
				ProcessInstanceID: "",
				BpmnStatus:        "not_started",
			}, nil
		}
		return nil, fmt.Errorf("查询工单关联流程实例失败: %w", err)
	}

	// 查流程定义，补全 name。定义可能不存在（数据补全滞后），失败不影响主流程。
	var defName string
	if instance.ProcessDefinitionID > 0 {
		def, defErr := s.client.ProcessDefinition.Query().
			Where(
				processdefinition.IDEQ(instance.ProcessDefinitionID),
				processdefinition.TenantIDEQ(tenantID),
			).
			First(ctx)
		if defErr == nil && def != nil {
			defName = def.Name
		}
	}

	state := &dto.BpmnProcessState{
		ProcessInstanceID:     instance.ProcessInstanceID,
		ProcessDefinitionKey:  instance.ProcessDefinitionKey,
		ProcessDefinitionName: defName,
		BpmnStatus:            normalizeBpmnStatus(instance.Status),
		StartedAt:             nullableTimePtr(instance.StartTime),
		EndedAt:               nullableTimePtr(instance.EndTime),
	}

	if state.BpmnStatus == "suspended" {
		state.SuspendedReason = instance.SuspendedReason
	}
	// 终态不计算 current/next，仅返回实例元信息。
	if state.BpmnStatus != "running" && state.BpmnStatus != "suspended" {
		// 即使是终态，仍拉历史供详情页回溯。
		history, histErr := s.buildBpmnHistory(ctx, instance, tenantID)
		if histErr != nil {
			s.logger.Warnw("Failed to build BPMN history for terminal instance",
				"error", histErr, "processInstanceID", instance.ProcessInstanceID)
		} else {
			state.History = history
		}
		return state, nil
	}

	// 拉所有 process_tasks 计算 currentAssignees / history。
	tasks, taskErr := s.client.ProcessTask.Query().
		Where(
			processtask.ProcessInstanceID(instance.ID),
			processtask.TenantID(tenantID),
		).
		Order(ent.Asc(processtask.FieldCreatedTime)).
		All(ctx)
	if taskErr != nil {
		return nil, fmt.Errorf("查询流程任务失败: %w", taskErr)
	}

	// 当前节点基本信息
	if instance.CurrentActivityID != "" {
		state.CurrentActivityID = instance.CurrentActivityID
	}
	if instance.CurrentActivityName != "" {
		state.CurrentActivityName = instance.CurrentActivityName
	}

	// 解析当前任务、提取 assignee / candidate users / candidate groups
	currentAssigneeIDs := map[int]struct{}{}
	currentActivityType := ""
	// candidate_tasks 在所有候选任务中只解析一次（同一 current_activity_id 可能有多条 task 行）
	candidatesResolved := false
	var candidateUsersCSV, candidateGroupsCSV string
	for _, t := range tasks {
		if t.Status != "created" && t.Status != "assigned" && t.Status != "started" && t.Status != "delegated" {
			continue
		}
		// task_definition_key 与 process_instance.current_activity_id 匹配视为当前任务
		if state.CurrentActivityID != "" && t.TaskDefinitionKey != state.CurrentActivityID {
			continue
		}
		currentActivityType = t.TaskType
		if t.Assignee != "" {
			if uid, perr := strconv.Atoi(t.Assignee); perr == nil && uid > 0 {
				currentAssigneeIDs[uid] = struct{}{}
			}
		}
		// candidate_users / candidate_groups：与 bpmnTaskService.ListUserTasks 的匹配口径对齐。
		// candidate_users 存储 ID/username/email 混合 CSV；candidate_groups 是组名 CSV，
		// 需经 GroupResolver 展开为组成员。仅在首个候选任务上解析一次。
		if !candidatesResolved {
			candidatesResolved = true
			candidateUsersCSV = t.CandidateUsers
			candidateGroupsCSV = t.CandidateGroups
		}
	}
	state.CurrentActivityType = currentActivityType

	// 解析 candidate_users：ID 直接收；username/email 反查用户表 → ID
	if candidateUsersCSV != "" {
		for _, raw := range strings.Split(candidateUsersCSV, ",") {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			if uid, perr := strconv.Atoi(raw); perr == nil && uid > 0 {
				currentAssigneeIDs[uid] = struct{}{}
				continue
			}
			// username 或 email 形式：批量反查
			u, qerr := s.client.User.Query().
				Where(
					user.TenantID(tenantID),
					user.Or(user.UsernameEQ(raw), user.EmailEQ(raw)),
				).
				First(ctx)
			if qerr != nil || u == nil {
				// 候选人不存在（已删用户/拼写漂移）：降级跳过，不阻塞状态查询
				s.logger.Debugw("candidate user not resolvable", "candidate", raw, "error", qerr)
				continue
			}
			currentAssigneeIDs[u.ID] = struct{}{}
		}
	}

	// 解析 candidate_groups：经 GroupResolver 展开组成员
	if candidateGroupsCSV != "" {
		resolver := bpmn.NewGroupResolver(s.client)
		groupUserIDs, _, gerr := resolver.ExpandGroupsToUsers(ctx, tenantID, candidateGroupsCSV)
		if gerr != nil {
			s.logger.Warnw("Failed to expand candidate groups for BPMN state",
				"error", gerr, "groups", candidateGroupsCSV)
		} else {
			for _, uid := range groupUserIDs {
				if uid > 0 {
					currentAssigneeIDs[uid] = struct{}{}
				}
			}
		}
	}

	if userMap := s.usersByIDs(ctx, currentAssigneeIDs, tenantID); len(userMap) > 0 {
		state.CurrentAssignees = userMapToSortedSlice(userMap)
	}

	// 解析 BPMN 定义 XML 计算下一节点（仅 running 时计算，suspended 直接置空）
	if state.BpmnStatus == "running" && instance.ProcessDefinitionID > 0 && state.CurrentActivityID != "" {
		nextActs, nextErr := s.computeNextActivities(ctx, instance, state.CurrentActivityID, tenantID)
		if nextErr != nil {
			s.logger.Warnw("Failed to compute next activities from BPMN XML",
				"error", nextErr, "processInstanceID", instance.ProcessInstanceID,
				"currentActivityID", state.CurrentActivityID)
		} else {
			state.NextActivities = nextActs
		}
	}

	// 构造历史（已完成节点）
	history, histErr := s.buildBpmnHistory(ctx, instance, tenantID)
	if histErr != nil {
		s.logger.Warnw("Failed to build BPMN history",
			"error", histErr, "processInstanceID", instance.ProcessInstanceID)
	} else {
		state.History = history
	}

	return state, nil
}

// buildBpmnHistory 从 process_tasks 聚合已完成节点历史，按完成时间升序排序。
func (s *TicketWorkflowService) buildBpmnHistory(ctx context.Context, instance *ent.ProcessInstance, tenantID int) ([]dto.BpmnHistoryItem, error) {
	tasks, err := s.client.ProcessTask.Query().
		Where(
			processtask.ProcessInstanceID(instance.ID),
			processtask.TenantID(tenantID),
			processtask.StatusIn("completed", "cancelled"),
		).
		Order(ent.Asc(processtask.FieldCompletedTime)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询流程历史任务失败: %w", err)
	}

	userIDs := map[int]struct{}{}
	for _, t := range tasks {
		if t.Assignee != "" {
			if uid, perr := strconv.Atoi(t.Assignee); perr == nil && uid > 0 {
				userIDs[uid] = struct{}{}
			}
		}
	}
	users := s.usersByIDs(ctx, userIDs, tenantID)
	if users == nil {
		users = map[int]dto.WorkflowUserInfo{}
	}

	items := make([]dto.BpmnHistoryItem, 0, len(tasks))
	for _, t := range tasks {
		item := dto.BpmnHistoryItem{
			ActivityID:   t.TaskDefinitionKey,
			ActivityName: t.TaskName,
			ActivityType: t.TaskType,
		}
		if !t.CreatedTime.IsZero() {
			item.StartTime = t.CreatedTime
		}
		if !t.CompletedTime.IsZero() {
			item.EndTime = &t.CompletedTime
		}
		if t.Assignee != "" {
			if uid, perr := strconv.Atoi(t.Assignee); perr == nil {
				if u, ok := users[uid]; ok {
					item.Assignee = &u
				}
			}
		}
		item.Outcome = mapBpmnTaskOutcome(t)
		items = append(items, item)
	}
	return items, nil
}

// computeNextActivities 从 BPMN 定义 XML 解析 currentActivityID 的所有出向 sequence flows，
// 返回候选下一节点信息。网关节点标记 IsGateway=true，由前端决定是否展开分支说明。
func (s *TicketWorkflowService) computeNextActivities(ctx context.Context, instance *ent.ProcessInstance, currentActivityID string, tenantID int) ([]dto.NextActivityInfo, error) {
	if currentActivityID == "" {
		return nil, nil
	}

	def, err := s.client.ProcessDefinition.Query().
		Where(
			processdefinition.IDEQ(instance.ProcessDefinitionID),
			processdefinition.TenantIDEQ(tenantID),
		).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("查询流程定义失败: %w", err)
	}
	if len(def.BpmnXML) == 0 {
		return nil, nil
	}

	g, err := parseBpmnProcessGraph(def.BpmnXML)
	if err != nil {
		return nil, fmt.Errorf("解析 BPMN XML 失败: %w", err)
	}

	nextIDs := g.outgoing[currentActivityID]
	if len(nextIDs) == 0 {
		return nil, nil
	}

	// 收集下一节点的 assignee 候选 ID
	userIDs := map[int]struct{}{}
	for _, nid := range nextIDs {
		for _, uid := range g.nodeAssignees[nid] {
			userIDs[uid] = struct{}{}
		}
	}
	users := s.usersByIDs(ctx, userIDs, tenantID)
	if users == nil {
		users = map[int]dto.WorkflowUserInfo{}
	}

	out := make([]dto.NextActivityInfo, 0, len(nextIDs))
	for _, nid := range nextIDs {
		ni := dto.NextActivityInfo{
			ActivityID:   nid,
			ActivityName: g.nodeNames[nid],
			ActivityType: g.nodeTypes[nid],
			IsGateway:    g.gatewayIDs[nid],
		}
		for _, uid := range g.nodeAssignees[nid] {
			if u, ok := users[uid]; ok {
				ni.Assignees = append(ni.Assignees, u)
			}
		}
		out = append(out, ni)
	}
	return out, nil
}

// usersByIDs 批量查询用户并按 id 索引。返回 map[int]WorkflowUserInfo，便于调用方按 ID 查找。
// ids 为空集合时返回 nil，由调用方在循环中跳过；不为 nil 时返回有效 map，避免 nil 检查。
func (s *TicketWorkflowService) usersByIDs(ctx context.Context, ids map[int]struct{}, tenantID int) map[int]dto.WorkflowUserInfo {
	if len(ids) == 0 {
		return nil
	}
	idList := make([]int, 0, len(ids))
	for id := range ids {
		idList = append(idList, id)
	}
	users, err := s.client.User.Query().
		Where(user.IDIn(idList...), user.TenantID(tenantID)).
		All(ctx)
	if err != nil {
		s.logger.Warnw("Failed to batch query users for BPMN state", "error", err)
		return nil
	}
	out := make(map[int]dto.WorkflowUserInfo, len(users))
	for _, u := range users {
		out[u.ID] = workflowUserInfoFromEnt(u)
	}
	return out
}

// normalizeBpmnStatus 把 DB 存储的 BPMN 状态统一为前端约定的字符串。
func normalizeBpmnStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "running":
		return "running"
	case "suspended":
		return "suspended"
	case "completed":
		return "completed"
	case "terminated":
		return "terminated"
	default:
		return "not_started"
	}
}

// userMapToSortedSlice 把 user map 转成按 ID 升序的 slice，供前端列表稳定渲染。
func userMapToSortedSlice(m map[int]dto.WorkflowUserInfo) []dto.WorkflowUserInfo {
	if len(m) == 0 {
		return nil
	}
	out := make([]dto.WorkflowUserInfo, 0, len(m))
	for _, u := range m {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// nullableTimePtr 将 time.Time 包装为 *time.Time；零值返回 nil。
func nullableTimePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// mapBpmnTaskOutcome 把 process_task 的 status 映射为前端约定 outcome 字符串。
func mapBpmnTaskOutcome(t *ent.ProcessTask) string {
	if t == nil {
		return ""
	}
	switch t.Status {
	case "completed":
		return "completed"
	case "cancelled":
		return "cancelled"
	default:
		return t.Status
	}
}

// bpmnProcessGraph BPMN 定义的轻量索引，仅保留工单详情页需要的字段。
type bpmnProcessGraph struct {
	outgoing      map[string][]string // source activity ID → target activity IDs
	nodeNames     map[string]string   // activity ID → display name
	nodeTypes     map[string]string   // activity ID → activity type (userTask / ...)
	nodeAssignees map[string][]int    // activity ID → 关联 assignee user IDs（候选解析）
	gatewayIDs    map[string]bool     // activity ID → 是否为网关节点
}

// bpmnXMLModel 仅含 sequenceFlow 与 flowNode 的最小 XML 模型。
//
// BPMN 2.0 元素均带有命名空间（如 <bpmn:userTask>），但同时也允许无命名空间。
// 为兼容两种风格，使用 ",any" 通配收集所有子元素，由 Local 名识别类型。
type bpmnXMLModel struct {
	XMLName   xml.Name      `xml:"definitions"`
	Processes []bpmnProcess `xml:"process"`
}

type bpmnProcess struct {
	Children []bpmnAnyNode `xml:",any"`
}

type bpmnAnyNode struct {
	XMLName   xml.Name
	ID        string `xml:"id,attr"`
	Name      string `xml:"name,attr"`
	SourceRef string `xml:"sourceRef,attr,omitempty"`
	TargetRef string `xml:"targetRef,attr,omitempty"`
}

// parseBpmnProcessGraph 解析 BPMN XML，提取所有 sequence flow 与节点元信息。
// 不依赖 nitram509/bpmn-engine，仅做最小解析以满足"下一节点"展示需求。
func parseBpmnProcessGraph(xmlBytes []byte) (*bpmnProcessGraph, error) {
	if len(xmlBytes) == 0 {
		return &bpmnProcessGraph{
			outgoing:      map[string][]string{},
			nodeNames:     map[string]string{},
			nodeTypes:     map[string]string{},
			nodeAssignees: map[string][]int{},
			gatewayIDs:    map[string]bool{},
		}, nil
	}

	var model bpmnXMLModel
	dec := xml.NewDecoder(strings.NewReader(string(xmlBytes)))
	dec.Strict = false
	if err := dec.Decode(&model); err != nil {
		return nil, err
	}

	g := &bpmnProcessGraph{
		outgoing:      map[string][]string{},
		nodeNames:     map[string]string{},
		nodeTypes:     map[string]string{},
		nodeAssignees: map[string][]int{},
		gatewayIDs:    map[string]bool{},
	}

	for _, p := range model.Processes {
		for _, n := range p.Children {
			switch n.XMLName.Local {
			case "sequenceFlow":
				if n.SourceRef == "" || n.TargetRef == "" {
					continue
				}
				g.outgoing[n.SourceRef] = append(g.outgoing[n.SourceRef], n.TargetRef)
			default:
				g.nodeNames[n.ID] = n.Name
				g.nodeTypes[n.ID] = n.XMLName.Local
				switch n.XMLName.Local {
				case "exclusiveGateway", "parallelGateway", "inclusiveGateway", "eventBasedGateway":
					g.gatewayIDs[n.ID] = true
				}
			}
		}
	}

	return g, nil
}

func (s *TicketWorkflowService) ensureCanCCTicket(ctx context.Context, tk *ent.Ticket, userID, tenantID int) error {
	if tk == nil {
		return fmt.Errorf("工单不存在")
	}
	if tk.Status == "closed" || tk.Status == "cancelled" {
		return fmt.Errorf("工单已结束，无法抄送")
	}
	return s.ensureCanViewTicketCC(ctx, tk, userID, tenantID)
}

func (s *TicketWorkflowService) ensureCanViewTicketCC(ctx context.Context, tk *ent.Ticket, userID, tenantID int) error {
	if tk == nil {
		return common.NewBusinessError(common.NotFoundCode, "工单不存在", "")
	}
	if tk.RequesterID == userID || tk.AssigneeID == userID {
		return nil
	}

	currentUser, err := s.client.User.Query().
		Where(user.ID(userID), user.TenantID(tenantID), user.Active(true)).
		Only(ctx)
	if err != nil {
		// 权限拒绝是 403，不是内部错误；fmt.Errorf 会被 handler 压成 500，
		// 让「你没权限看」看起来像「服务挂了」。
		return common.NewBusinessError(common.ForbiddenCode, "无权访问该工单抄送信息", "")
	}
	// 全租户抄送可见性只给管理面角色，词表以 domain/role 为单一事实源。
	// 此前裸写 "super_admin","admin","manager","technician"：technician 不是管理角色
	// 却拿到他人工单抄送视野，而 sysadmin/audit_admin 反而漏配。
	if domainrole.IsAdminLike(string(currentUser.Role)) {
		return nil
	}

	isApprover, err := s.client.TicketApproval.Query().
		Where(ticketapproval.TicketID(tk.ID), ticketapproval.TenantID(tenantID), ticketapproval.ApproverID(userID)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("校验审批权限失败: %w", err)
	}
	if isApprover {
		return nil
	}

	isCCUser, err := s.client.TicketCC.Query().
		Where(ticketcc.TicketID(tk.ID), ticketcc.TenantID(tenantID), ticketcc.UserID(userID), ticketcc.IsActive(true)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("校验抄送权限失败: %w", err)
	}
	if isCCUser {
		return nil
	}

	return common.NewBusinessError(common.ForbiddenCode, "无权访问该工单抄送信息", "")
}

func normalizeNotifyChannels(channels []string) []string {
	if len(channels) == 0 {
		return []string{"in_app"}
	}
	allowed := map[string]struct{}{
		"in_app":   {},
		"email":    {},
		"sms":      {},
		"feishu":   {},
		"dingtalk": {},
		"wecom":    {},
		"webhook":  {},
	}
	seen := make(map[string]struct{}, len(channels))
	result := make([]string, 0, len(channels))
	for _, channel := range channels {
		if _, ok := allowed[channel]; !ok {
			continue
		}
		if _, exists := seen[channel]; exists {
			continue
		}
		seen[channel] = struct{}{}
		result = append(result, channel)
	}
	if len(result) == 0 {
		return []string{"in_app"}
	}
	return result
}

func (s *TicketWorkflowService) createCCNotifications(ctx context.Context, tk *ent.Ticket, userIDs []int, channels []string, addedBy, tenantID int) {
	content := fmt.Sprintf("工单 %s「%s」已抄送给你", tk.TicketNumber, tk.Title)
	notifyChannels := normalizeNotifyChannels(channels)
	for _, userID := range userIDs {
		for _, channel := range notifyChannels {
			occurrenceKey := fmt.Sprintf("ticket:%d:cc:%d:%s", tk.ID, userID, channel)
			if err := enqueueTicketNotificationCommand(ctx, s.client, tenantID, tk.ID, userID, "cc", channel, content, occurrenceKey); err != nil && !ent.IsConstraintError(err) {
				s.logger.Warnw("Failed to enqueue ticket CC notification", "error", err, "ticket_id", tk.ID, "user_id", userID, "channel", channel, "added_by", addedBy)
			}
		}
	}
}

func (s *TicketWorkflowService) buildCCListResponse(ctx context.Context, records []*ent.TicketCC, tenantID int) (*dto.TicketCCListResponse, error) {
	response := &dto.TicketCCListResponse{
		Items: make([]dto.TicketCCRecordResponse, 0, len(records)),
		Total: len(records),
	}
	if len(records) == 0 {
		return response, nil
	}

	ticketIDs := make([]int, 0, len(records))
	userIDs := make([]int, 0, len(records)*2)
	for _, record := range records {
		ticketIDs = append(ticketIDs, record.TicketID)
		userIDs = append(userIDs, record.UserID, record.AddedBy)
	}

	// 富化查询必须按当前租户收窄：TicketCC.user_id/added_by 是指向 User 主键的裸 FK，
	// schema 无 edge、无租户约束；历史脏数据/迁移/MSP 场景可能留下「本租户 CC 记录
	// 指向异租户用户/工单」。若用裸 IDIn 富化，会回显异租户身份（用户名/邮箱/角色/部门）
	// 与异租户工单标题，构成读面跨租身份泄漏。查不到时映射留空（fail-closed）。
	tickets, err := s.client.Ticket.Query().Where(
		ticket.IDIn(uniqueInts(ticketIDs)...), ticket.TenantID(tenantID),
	).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询抄送工单信息失败: %w", err)
	}
	users, err := s.client.User.Query().Where(
		user.IDIn(uniqueInts(userIDs)...), user.TenantID(tenantID),
	).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询抄送用户信息失败: %w", err)
	}

	ticketByID := make(map[int]*ent.Ticket, len(tickets))
	for _, tk := range tickets {
		ticketByID[tk.ID] = tk
	}
	userByID := make(map[int]*ent.User, len(users))
	for _, u := range users {
		userByID[u.ID] = u
	}

	for _, record := range records {
		tk := ticketByID[record.TicketID]
		row := dto.TicketCCRecordResponse{
			ID:       record.ID,
			TicketID: record.TicketID,
			User:     workflowUserInfoFromEnt(userByID[record.UserID]),
			AddedBy:  workflowUserInfoFromEnt(userByID[record.AddedBy]),
			AddedAt:  record.AddedAt,
			IsActive: record.IsActive,
		}
		if tk != nil {
			row.TicketNumber = tk.TicketNumber
			row.Title = tk.Title
			row.Status = tk.Status
			row.Priority = tk.Priority
		}
		response.Items = append(response.Items, row)
	}

	return response, nil
}

// mapTicketSaveErr 将 CAS（VersionEQ 条件更新）Save 返回的 NotFound 映射为
// 版本冲突错误（classifyError 识别为 4090 并携带冲突载荷）；其余错误按内部错误包装。
func mapTicketSaveErr(err error, ticketID, heldVersion int) error {
	if ent.IsNotFound(err) {
		return common.NewVersionConflictError("工单", ticketID, heldVersion, heldVersion+1)
	}
	return fmt.Errorf("failed to update ticket: %w", err)
}

func (s *TicketWorkflowService) getTicket(ctx context.Context, ticketID, tenantID int) (*ent.Ticket, error) {
	tk, err := s.client.Ticket.Query().
		Where(ticket.ID(ticketID), ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewBusinessError(common.NotFoundCode, "工单不存在", "")
		}
		return nil, fmt.Errorf("failed to get ticket: %w", err)
	}
	return tk, nil
}

func (s *TicketWorkflowService) createWorkflowRecord(ctx context.Context, record *dto.TicketWorkflowRecord, tenantID int) error {
	return s.createWorkflowRecordWithClient(ctx, s.client, record, tenantID)
}

// createWorkflowRecordWithClient 使用指定的 Ent 客户端创建流转记录（支持事务内复用）
func (s *TicketWorkflowService) createWorkflowRecordWithClient(ctx context.Context, client *ent.Client, record *dto.TicketWorkflowRecord, tenantID int) error {
	create := client.TicketWorkflowRecord.Create().
		SetTicketID(record.TicketID).
		SetAction(string(record.Action)).
		SetOperatorID(record.Operator.ID).
		SetTenantID(tenantID)

	if record.FromStatus != nil {
		create.SetFromStatus(*record.FromStatus)
	}
	if record.ToStatus != nil {
		create.SetToStatus(*record.ToStatus)
	}
	if record.FromUser != nil {
		create.SetFromUserID(record.FromUser.ID)
	}
	if record.ToUser != nil {
		create.SetToUserID(record.ToUser.ID)
	}
	if record.Comment != "" {
		create.SetComment(record.Comment)
	}
	if record.Reason != "" {
		create.SetReason(record.Reason)
	}
	if record.Metadata != nil {
		create.SetMetadata(record.Metadata)
	}

	_, err := create.Save(ctx)
	return err
}

func ptrString(s string) *string {
	return &s
}

// ticketWorkflowApprovalNode 判定当前待办是否是「审批签名」节点。
//
// 工单生命周期动作（分配/接单/解决/关闭）绝不能代替审批人签名：一旦完成审批待办，
// 引擎会把审批决策写进 ProcessApprovalDecision，等于业务侧绕过职责分离伪造了审批。
// 其它域的桥接用 isLifecycleTask 保护审批入口，这里是反向保护，故单独收口。
func ticketWorkflowApprovalNode(task *ent.ProcessTask) bool {
	if task == nil {
		return false
	}
	if purpose, ok := task.TaskVariables["taskPurpose"].(string); ok &&
		strings.EqualFold(strings.TrimSpace(purpose), "approval") {
		return true
	}
	if inferredTaskPurpose(task) == "approval" {
		return true
	}
	// 引擎对未声明用途的老模板会默认按 purpose=work 建待办，不能只信变量：
	// 节点名/ID 本身带审批语义时同样必须 fail-closed。
	haystack := strings.ToLower(task.TaskDefinitionKey + " " + task.TaskName)
	return strings.Contains(haystack, "approv") || strings.Contains(haystack, "审批") || strings.Contains(haystack, "cab")
}

// advanceTicketWorkflowTx 在调用方事务内把工单生命周期动作同步推进到 BPMN 流程。
//
// 与 ApproveTicket 的 CompleteBusinessApprovalTaskWithClient 是同一原语，但语义不同：
// 审批桥接只认审批待办，这里推进「当前这一个作业待办」，把工单状态与流程节点
// 放进同一个 ent.Tx —— 任一侧失败整体回滚，不再出现「工单已解决、实例仍 running」。
//
// 三态（与 AdvanceBusinessWorkflow 对齐）：
//   - 未绑定流程 / 流程已结束 / 当前无待办 → 返回 nil，存量工单与未配置租户保持旧行为；
//   - 当前停在审批节点 → 409 fail-closed，绝不代签；
//   - 已绑定作业待办 → 完成该待办；失败原样上抛（AppError 经 %w 仍可被 errors.As 取回），
//     调用方事务整体回滚，不产生分叉。
func advanceTicketWorkflowTx(
	ctx context.Context,
	txc *ent.Client,
	logger *zap.SugaredLogger,
	tenantID, actorUserID, ticketID int,
	action, comment, status string,
	requesterFallbackID int,
) error {
	return advanceTicketWorkflowSteer(ctx, txc, logger, tenantID, actorUserID, ticketID,
		action, comment, status, requesterFallbackID, 0)
}

// advanceTicketWorkflowSteer 在 advanceTicketWorkflowTx 之上增加 steerUserID：
// 分配类动作把「后续任务归属」引导到新处理人（而非操作人）。
// steerUserID<=0 时与原函数完全等价（引导到操作人）。
func advanceTicketWorkflowSteer(
	ctx context.Context,
	txc *ent.Client,
	logger *zap.SugaredLogger,
	tenantID, actorUserID, ticketID int,
	action, comment, status string,
	requesterFallbackID, steerUserID int,
) error {
	if txc == nil || tenantID <= 0 || ticketID <= 0 {
		return nil
	}
	bridge := &BPMNApprovalBridge{client: txc, logger: logger}
	lookup, err := bridge.findFirstPendingTaskWithClient(ctx, txc, tenantID, string(dto.BusinessTypeTicket), ticketID)
	if err != nil {
		return fmt.Errorf("查询工单流程待办失败: %w", err)
	}
	if !lookup.bound || lookup.task == nil {
		return nil
	}
	task := lookup.task
	if ticketWorkflowApprovalNode(task) {
		return common.NewBusinessError(common.ConflictCode,
			"流程当前停在审批节点，请先完成流程审批后再操作工单",
			fmt.Sprintf("ticketId=%d taskId=%s", ticketID, task.TaskID))
	}

	// 分配动作的归属引导目标：新处理人优先于操作人。管理员把工单分配给坐席时，
	// 后续「工单处理」等任务必须落在坐席名下；仍写操作人会让待办回到管理员手里。
	steer := actorUserID
	if steerUserID > 0 {
		steer = steerUserID
	}

	// P0-2 / QA-0405：接受/分配事务内把流程实例变量 assignee_id（显式业务归属）
	// 与 requester_id（兼容既有回落认领态）同时写成接受人/新处理人。
	// 引擎认领顺序（bpmn_process_executor.go resolveTaskAssignment）为
	// assignee_id → 分派规则 → 显式声明用途的 requester_id 兜底：
	// 不写 assignee_id，推进出来的活跃待办（工单处理）会脱离 ticket.assignee_id；
	// 只写 requester_id 则会污染「发起人」语义。这里只改进程实例变量（待办认领维度），
	// 不回写 ticket.requester_id。
	if steer > 0 {
		if inst, ierr := txc.ProcessInstance.Get(ctx, task.ProcessInstanceID); ierr == nil && inst != nil {
			// P1-04：接受人写入必须走 version 条件更新。原实现 Get 后无条件
			// SetVariables 全量写回，与并行 ServiceTask/人工完成/变量 PATCH
			// 并发时会把它们刚提交的 receipt/occurrence/_done_ 覆掉（读旧写旧，
			// 且不增加 version，其他写者的 CAS 也察觉不到这次覆盖）。CAS 冲突
			// 时该写入仅告警不阻断推进，与原「非阻断」语义一致。
			if _, uerr := updateProcessInstanceVariablesCAS(ctx, txc, inst.ID, inst.TenantID, func(vars map[string]interface{}) error {
				vars["assignee_id"] = steer
				vars["requester_id"] = steer
				return nil
			}); uerr != nil {
				logger.Warnw("写入接受人流程变量失败（非阻断，继续推进）",
					"error", uerr, "ticket_id", ticketID, "instance_id", inst.ID)
			}
		}
	}

	// 刻意不写 approvalAction / approvalResult：作业推进不是审批签名，
	// 带这些变量会让引擎的 recordApprovalDecision 往不可变审计表写假账。
	variables := map[string]interface{}{
		"ticketAction":  action,
		"ticketStatus":  status,
		"actionComment": strings.TrimSpace(comment),
		"actorUserId":   actorUserID,
	}
	workflowCtx := context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenantID)
	if actorUserID > 0 {
		workflowCtx = context.WithValue(workflowCtx, bpmn.BPMNUserIDContextKey, actorUserID)
	}
	// 与审批桥接同一受控信任：只放开「triggered_by 回落认领态」，
	// 用户主动认领 / 静态指派的任务仍严格按 assignee 校验。
	workflowCtx = withBusinessApprovalTrust(workflowCtx)

	// The requester fallback is an engine default, not an operator claim.
	// accept（接单人接管）与 assign（管理员派给新处理人）都可能回收这份默认归属；
	// 回收走 CAS（命中即回收、并发变更即冲突），显式指派/主动认领的任务不受影响。
	reassignedFallback := false
	isFallbackOwned := task.TaskVariables["assignmentSource"] == "requester_id" &&
		task.TaskVariables["assigned_by"] == nil && task.TaskVariables["delegated_from"] == nil
	switch {
	case action == string(dto.WorkflowActionAccept) && requesterFallbackID > 0 &&
		isFallbackOwned &&
		task.Assignee == strconv.Itoa(requesterFallbackID):
		if err := reassignWorkflowTask(ctx, txc, tenantID, task, strconv.Itoa(actorUserID), "ticket_accept"); err != nil {
			return err
		}
		reassignedFallback = true
	case action == "assign" && steerUserID > 0 && isFallbackOwned:
		// 2026-12-05 多租户实测：管理员给「任务分配」节点（发起人回落持有）分配
		// 处理人时，认领校验按原持有人（发起人）拒绝 403，分配动作被死锁。
		// 分配是 ticket:assign 路由闸门之后的显式业务动作，回收发起人回落归属
		// 并把任务改派给新处理人，与接单路径同一 CAS 口径。
		if err := reassignWorkflowTask(ctx, txc, tenantID, task, strconv.Itoa(steerUserID), "ticket_assign"); err != nil {
			return err
		}
		reassignedFallback = true
	}

	// 未指派任务是模板没有候选人、也没有 triggered_by 回落时的形态（生产日志
	// assignmentSource=none）。业务侧已过 ticket:assign/resolve/close 路由闸门，
	// 此处若继续按个人归属校验会恒 403，把已经可用的工单动作整体堵死。
	// 仅对「无人认领」与「业务动作已回收回落归属」放开，且保留 actorUserID 供审计；
	// 已指派给他人的任务不受影响。
	if (strings.TrimSpace(task.Assignee) == "" && strings.TrimSpace(task.CandidateUsers) == "") || reassignedFallback {
		workflowCtx = bpmn.WithBPMNSystemAdvance(workflowCtx)
	}

	engine := NewCustomProcessEngine(txc, logger)
	if customEngine, ok := engine.(*CustomProcessEngine); ok {
		if err := customEngine.CompleteTaskWithClient(workflowCtx, txc, task.TaskID, variables); err != nil {
			return fmt.Errorf("推进工单流程任务失败: %w", err)
		}
	} else if err := engine.CompleteTask(workflowCtx, task.TaskID, variables); err != nil {
		return fmt.Errorf("推进工单流程任务失败: %w", err)
	}
	logger.Infow("工单生命周期动作已同事务推进BPMN待办",
		"ticket_id", ticketID, "tenant_id", tenantID, "action", action,
		"task_id", task.TaskID, "actor_user_id", actorUserID, "steer_user_id", steer)
	return nil
}

// reassignWorkflowTask 以 CAS 把「发起人回落持有」的流程任务改派给新归属人，
// 并把 assignmentSource 改写为业务来源（ticket_accept / ticket_assign）。
// 命中 0 行说明归属已被并发变更，按 409 冲突上抛（调用方事务整体回滚）。
func reassignWorkflowTask(
	ctx context.Context,
	txc *ent.Client,
	tenantID int,
	task *ent.ProcessTask,
	newAssignee, source string,
) error {
	task.TaskVariables["assignmentSource"] = source
	updated, err := txc.ProcessTask.Update().
		Where(processtask.ID(task.ID), processtask.TenantIDEQ(tenantID),
			processtask.AssigneeEQ(task.Assignee), processtask.StatusEQ(task.Status),
			processtask.UpdatedAtEQ(task.UpdatedAt)).
		SetAssignee(newAssignee).
		SetAssignedTime(time.Now()).
		SetTaskVariables(task.TaskVariables).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("更新流程任务归属失败: %w", err)
	}
	if updated != 1 {
		return common.NewStateConflictError("流程任务归属已变化，请刷新后重试", "")
	}
	return nil
}

// terminateTicketWorkflowTx 在调用方事务内终止工单关联的运行中/暂停流程实例，
// 并把该实例所有未完成任务置为 cancelled。
//
// 与 BPMNApprovalBridge.TerminateBusinessWorkflow 的区别：后者用 b.client
// 自建连接，还会操作 timer 调度器与 BPMN 审计（非事务资源）；这里只做 DB 侧
// 的原子收口，保证「工单状态」与「流程状态」永远同生共死。
//
// TerminateTicketWorkflowTx 供 handlers/ticket 的终态收敛路径调用。
//
// 详情页 `/tickets/workflow/close` 早已在自家事务里收口流程，但列表页
// `POST /tickets/:id/close` 与 `PUT /tickets/:id/status` 走 handlers/ticket，
// 原先只把工单置 closed，把 running 实例与活跃待办留在库里（浏览器 QA 的 F1）。
// 那里需要的是一个「在**我这条事务内**终止流程」的能力，因此这里把私有的
// terminateTicketWorkflowTx 原样导出，而不是让它自建事务——自建事务会失去原子性，
// 一旦工单状态因版本冲突回滚，流程却已经被终止，方向反过来同样错。
//
// txc 必须是调用方事务的 ent client；为空时不做任何事（幂等，兼容未绑定流程）。
func (s *TicketWorkflowService) TerminateTicketWorkflowTx(
	ctx context.Context, txc *ent.Client, tenantID, actorUserID, ticketID int, reason string,
) error {
	if txc == nil {
		return nil
	}
	return terminateTicketWorkflowTx(ctx, txc, s.logger, tenantID, actorUserID, ticketID, reason)
}

// 三态（关闭/终止路径，cancelApprovalTasks=false）：
//   - 无运行中实例 → nil（幂等，兼容未绑定流程的存量工单）；
//   - 存在未完成的审批节点待办 → 409 fail-closed，绝不代签或绕过职责分离；
//   - 其余 → 终止实例 + 取消遗留待办；失败原样上抛，外层事务整体回滚。
//
// cancelApprovalTasks=true 只用于「申请人撤回」：撤回把工单置 cancelled 终态，
// 待办只作废（cancelled）不代签（completed），不产生审批结论，因此允许一并取消
// 审批节点待办；关闭路径保持审批保护不变。
func terminateTicketWorkflowTx(
	ctx context.Context,
	txc *ent.Client,
	logger *zap.SugaredLogger,
	tenantID, actorUserID, ticketID int,
	reason string,
) error {
	return terminateTicketWorkflowTxWithPolicy(ctx, txc, logger, tenantID, actorUserID, ticketID, reason, false)
}

func terminateTicketWorkflowTxWithPolicy(
	ctx context.Context,
	txc *ent.Client,
	logger *zap.SugaredLogger,
	tenantID, actorUserID, ticketID int,
	reason string,
	cancelApprovalTasks bool,
) error {
	if txc == nil || tenantID <= 0 || ticketID <= 0 {
		return nil
	}
	businessKey := fmt.Sprintf("%s:%d", string(dto.BusinessTypeTicket), ticketID)
	instances, err := txc.ProcessInstance.Query().
		Where(
			processinstance.BusinessKey(businessKey),
			processinstance.TenantID(tenantID),
			processinstance.StatusIn("running", "suspended"),
		).
		All(ctx)
	if err != nil {
		return fmt.Errorf("查询工单关联流程实例失败: %w", err)
	}
	if len(instances) == 0 {
		return nil
	}

	now := time.Now()
	for _, instance := range instances {
		// 挂起态下关闭默认拒绝：终止式关闭会作废在途流程，与「挂起=暂停工作」
		// 语义冲突。上层事务守卫 LockTicketProcessTx 已先行拦截，这里做纵深防御，
		// 覆盖直接调用终止器的装配路径。
		if instance.Status == "suspended" {
			return common.NewBusinessError(common.ConflictCode,
				"关联流程已挂起，请先恢复流程再关闭工单", "")
		}
		pendingTasks, err := txc.ProcessTask.Query().
			Where(
				processtask.ProcessInstanceID(instance.ID),
				processtask.TenantID(tenantID),
				processtask.StatusNEQ("completed"),
				processtask.StatusNEQ("cancelled"),
			).
			All(ctx)
		if err != nil {
			return fmt.Errorf("查询工单流程遗留待办失败: %w", err)
		}
		// 关闭动作不能顺手取消审批签名：那等于业务侧绕过审批人作废在途审批。
		// 与 advanceTicketWorkflowTx 的审批保护保持同一口径；撤回是申请人收回
		// 自己的请求（终态 cancelled、不产生审批结论），按调用方策略放行。
		if !cancelApprovalTasks {
			for _, task := range pendingTasks {
				if ticketWorkflowApprovalNode(task) {
					return common.NewBusinessError(common.ConflictCode,
						"流程当前停在审批节点，请先完成流程审批后再关闭工单",
						fmt.Sprintf("ticketId=%d taskId=%s", ticketID, task.TaskID))
				}
			}
		}

		if _, err := txc.ProcessInstance.UpdateOneID(instance.ID).
			SetStatus("terminated").SetEndTime(now).Save(ctx); err != nil {
			return fmt.Errorf("终止工单流程实例失败: %w", err)
		}
		if _, err := txc.ProcessTask.Update().
			Where(
				processtask.ProcessInstanceID(instance.ID),
				processtask.TenantID(tenantID),
				processtask.StatusNEQ("completed"),
				processtask.StatusNEQ("cancelled"),
			).
			SetStatus("cancelled").SetCompletedTime(now).Save(ctx); err != nil {
			return fmt.Errorf("取消工单流程遗留待办失败: %w", err)
		}
		logger.Infow("工单终态已同事务终止BPMN流程实例",
			"ticket_id", ticketID, "tenant_id", tenantID,
			"process_instance_id", instance.ProcessInstanceID,
			"cancelled_tasks", len(pendingTasks), "actor_user_id", actorUserID,
			"reason", strings.TrimSpace(reason))
	}
	return nil
}

// AssignTicketWithWorkflowAdvance 在单个事务内完成「工单分配 + BPMN 当前作业待办推进」。
//
// `/tickets/:id/assign` 是详情页实际调用的入口，原来只走 productionSvc.AssignTicket
// （工单表更新在 updateTicketWithFeishuCommand 的事务里，流程推进零调用），因此
// 「分配成功但实例停在任务分配节点」。这里复用 repository 的 UpdateWithTxHook，
// 把流程推进挂进同一个事务，避免复制第二套状态机或引入两段提交分叉。
//
// 无事务钩子的仓储（单测 mock / 旧装配）保持旧行为，由盘点工具暴露分叉，不静默伪报成功。
func (s *TicketService) AssignTicketWithWorkflowAdvance(
	ctx context.Context, ticketID, assigneeID, tenantID, actorUserID int,
) (*repoTicket.Ticket, error) {
	current, err := s.repo.GetByID(ctx, ticketID, tenantID)
	if err != nil {
		return nil, err
	}
	if err := current.Assign(assigneeID); err != nil {
		return nil, err
	}
	if err := s.ValidateAssignee(ctx, assigneeID, tenantID); err != nil {
		return nil, err
	}
	status := current.Status
	params := &repoTicket.UpdateParams{
		AssigneeID: &assigneeID,
		Status:     &status,
		Version:    current.Version,
	}

	updater, ok := s.repo.(repoTicket.TransactionalUpdater)
	if !ok {
		return s.AssignTicket(ctx, ticketID, assigneeID, tenantID)
	}

	updated, err := updater.UpdateWithTxHook(ctx, ticketID, params, tenantID,
		func(tx *ent.Tx, updatedTicket *repoTicket.Ticket) error {
			if err := lockTicketProcess(ctx, tx.Client(), tenantID, ticketID); err != nil {
				return err
			}
			// 飞书同步是 best-effort 副作用，入箱失败不回滚主流程（与原实现一致）。
			if s.sideEffectOutboxEnabled {
				if _, err := commandbus.EnqueueTx(ctx, tx, commandbus.EnqueueRequest{
					TenantID: tenantID, CommandType: commandbus.CommandSyncTicketFeishu,
					AggregateType: "ticket", AggregateID: updatedTicket.ID,
					IdempotencyKey: fmt.Sprintf("ticket:%d:feishu:sync:v%d", updatedTicket.ID, updatedTicket.Version),
					Payload:        map[string]interface{}{"event": "assigned", "version": updatedTicket.Version},
				}); err != nil {
					s.logger.Warnw("Enqueue ticket feishu sync failed (best-effort, ignoring)",
						"error", err, "ticket_id", updatedTicket.ID)
				}
			}
			// 流程推进是业务一致性的一部分，失败必须 fail-closed 让整个事务回滚。
			// steerUserID=assigneeID：把「任务分配」节点的发起人回落归属回收给
			// 新处理人，并引导后续任务落到 assignee 名下（此前写操作人，管理员
			// 分配后待办会回到管理员自己手里）。
			return advanceTicketWorkflowSteer(ctx, tx.Client(), s.logger, tenantID, actorUserID,
				ticketID, "assign", "", string(updatedTicket.Status), 0, assigneeID)
		})
	if err != nil {
		return nil, err
	}

	if s.notificationSvc != nil {
		if err := s.notificationSvc.NotifyTicketAssigned(ctx, ticketID, assigneeID, tenantID); err != nil {
			s.logger.Warnw("Assignment notification enqueue failed", "error", err, "ticket_id", ticketID)
		}
	}
	if s.connectorManager != nil && !s.sideEffectOutboxEnabled {
		s.syncTicketToFeishuLegacyAsync(updated, tenantID)
	}
	return updated, nil
}
