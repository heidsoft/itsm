package change

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/change"
	"itsm-backend/ent/changepir"
	"itsm-backend/ent/cirelationship"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/processapprovaldecision"
	entuser "itsm-backend/ent/user"
	"itsm-backend/internal/datascope"

	"go.uber.org/zap"
)

// 领域级哨兵错误：用于让 HTTP 层把「业务规则拒绝」与「系统内部故障」区分开。
// TransitionStatus 的失败若统一包装成 500，状态机冲突、非审批人越权等预期内的业务拒绝
// 会被误报为服务端故障，污染告警且客户端无法据此重试。调用方请用 errors.Is 判定。
var (
	// ErrChangeNotFound 变更不存在或不属于当前租户（→ 404）。
	ErrChangeNotFound = errors.New("change not found")
	// ErrInvalidTransition 状态机不允许该转换（→ 409 Conflict）。
	ErrInvalidTransition = errors.New("invalid state transition")
	// ErrNotApprover 当前用户不是该变更的待办审批人（→ 403）。
	ErrNotApprover = errors.New("user is not an approver of this change")
	// ErrConcurrentModification 状态已被并发请求抢先修改（→ 409 Conflict）。
	ErrConcurrentModification = errors.New("change was modified concurrently")
	// ErrQuorumRequiresWorkflow 审批链要求会签/阈值，但该变更没有绑定运行中的
	// 流程实例，审批决定无处落库、票数无法累积（→ 409 Conflict，需运维配置）。
	ErrQuorumRequiresWorkflow = errors.New("approval quorum requires a running workflow instance")
	// ErrOutcomeNoteRequired 实施失败/回滚未填写原因（Validation 语义，前端按可行动校验呈现）。
	ErrOutcomeNoteRequired = errors.New("change outcome note is required")
	// ErrPIRRequiredBeforeClose 关闭变更时缺少实施后复盘（PIR）记录（→ 422 Validation）。
	ErrPIRRequiredBeforeClose = errors.New("change close requires a PIR record")
	// ErrPIRUnavailable 关闭前无法查询 PIR 在场情况（→ 503，失败关闭）。
	ErrPIRUnavailable = errors.New("PIR record unavailable")
)

type Service struct {
	repo           Repository
	logger         *zap.SugaredLogger
	entClient      *ent.Client
	pirService     *ChangePIRService
	approvalBridge ChangeApprovalBridge
	// approvalChain 审批链求值引擎：提交变更时按实体类型 "change" 解析租户级激活链，
	// 以解析出的审批人（租户隔离、含 fallback）覆盖调用方传入的审批人，
	// 堵住「无审批人时自审」与越权自选审批人；链阻塞则失败关闭。
	approvalChain ApprovalChainResolver
	// closeApprovalChains 收口变更终态时残留的 pending 审批链节点。
	// 共享层对应实现是包级函数（走全局 DB handle），无法下沉为窄接口，
	// 故以函数类型由组合根注入；未注入时退化为「记日志待人工收口」。
	closeApprovalChains ApprovalChainCloser
}

type workflowCommandCreator interface {
	CreateWithWorkflowCommand(context.Context, *Change) (*Change, error)
}

type atomicApprovalSubmitter interface {
	SubmitForApprovalWithWorkflow(context.Context, int, int, []ApprovalLevelPlan, string, func(*ent.Client) error) error
}

// NewService 构造变更域服务。
//
// approvalChain 是审批链求值窄契约（组合根注入共享层引擎的具体指针，
// 隐式满足）；bridge 是 BPMN 流程桥接窄契约，由组合根显式注入——
// 本域不构造共享层对象（与 problem 域 WorkflowBridge 同一口径）；closers 是
// 审批链收口函数（共享层包级函数走全局 DB handle，无法下沉为窄接口）。
// 未注入时（单测/旧组装）本域照常流转，流程实例不随动——未接线不是阻断项，
// 分叉由盘点工具暴露。
func NewService(repo Repository, entClient *ent.Client, logger *zap.SugaredLogger, approvalChain ApprovalChainResolver, opts ...ServiceOption) *Service {
	svc := &Service{
		repo:          repo,
		entClient:     entClient,
		logger:        logger,
		approvalChain: approvalChain,
	}
	// Initialize PIR service
	svc.pirService = NewChangePIRService(entClient, logger)
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	return svc
}

// Change methods
func (s *Service) CreateChange(ctx context.Context, c *Change) (*Change, error) {
	s.logger.Infow("Creating change", "title", c.Title, "tenant_id", c.TenantID)
	// 写入前校验受影响 CI 的归属：affected_cis 是 M2M edge，外键只保证「CI 存在」，
	// 不保证「属于本租户」。跨租户 CI ID 会被 AddAffectedCiIDs 直接接进关联表，
	// 于是 A 租户的变更单把 B 租户的资产写进自己的影响面（跨租户数据泄漏），
	// 而影响摘要查询按 tenant_id 过滤后总数对不上，界面上表现为「关联了却看不到」。
	if err := s.validateAffectedCIs(ctx, c); err != nil {
		return nil, err
	}
	if creator, ok := s.repo.(workflowCommandCreator); ok {
		return creator.CreateWithWorkflowCommand(ctx, c)
	}
	return s.repo.Create(ctx, c)
}

// validateAffectedCIs 确保 AffectedCIs 里每个可解析的 ID 都属于当前租户。
//
// 非数字项（如标准变更模板里以名称书写的 "服务器"）本就无法建关系，
// parseAffectedCIIDs 会跳过，这里同样跳过——不新增静默行为。
//
// 租户归属不符按 422 返回（而非 404）：调用方传的是本单的受影响 CI 列表，
// 需要知道"这单里有 CI 不属于你"，而不是"某个资源不存在"。
// 回退是失败关闭——查询报错时拒绝写入，避免把未校验的关系落库。
func (s *Service) validateAffectedCIs(ctx context.Context, c *Change) error {
	if len(c.AffectedCIs) == 0 || s.entClient == nil {
		return nil
	}
	ids := parseAffectedCIIDs(c.AffectedCIs)
	if len(ids) == 0 {
		return nil
	}

	owned, err := s.entClient.ConfigurationItem.Query().
		Where(
			configurationitem.TenantID(c.TenantID),
			configurationitem.IDIn(ids...),
		).
		Select(configurationitem.FieldID).
		All(ctx)
	if err != nil {
		s.logger.Errorw("validateAffectedCIs: 查询受影响CI失败，拒绝写入",
			"error", err, "tenant_id", c.TenantID, "count", len(ids))
		return common.NewBusinessError(common.ConflictCode,
			"受影响配置项校验失败，请稍后重试", err.Error())
	}

	ownedIDs := make(map[int]struct{}, len(owned))
	for _, ci := range owned {
		ownedIDs[ci.ID] = struct{}{}
	}
	unknown := make([]string, 0, len(ids)-len(ownedIDs))
	for _, id := range ids {
		if _, ok := ownedIDs[id]; !ok {
			unknown = append(unknown, strconv.Itoa(id))
		}
	}
	if len(unknown) > 0 {
		return common.NewValidationError(
			fmt.Sprintf("以下受影响 CI 不属于当前租户或不存在：%s。请刷新 CI 列表后重新选择",
				strings.Join(unknown, "、")),
			ErrAffectedCIsNotOwned,
		)
	}
	return nil
}

// validateAssignee 校验受指人属于当前租户且在职（QA-0342）。
//
// 与 ticket/incident/problem 三域的 ValidateAssignee 同一口径：查询带
// TenantIDEQ + ActiveEQ(true)，查询失败 fail-closed。仅在 requested 与 stored
// 不同（或首次指派、stored 为 nil）时才校验——避免历史脏数据/后来停用的老受理人
// 让无关字段编辑永久失败。entClient 为 nil 属 legacy/单测装配，跳过校验。
func (s *Service) validateAssignee(ctx context.Context, requested, stored *int, tenantID int) error {
	if requested == nil || *requested <= 0 {
		// 清空/不指定受理人是合法状态，不触发校验。
		return nil
	}
	if stored != nil && *stored == *requested {
		return nil
	}
	if s.entClient == nil {
		return nil
	}
	ok, err := s.entClient.User.Query().
		Where(entuser.ID(*requested), entuser.TenantIDEQ(tenantID), entuser.ActiveEQ(true)).
		Exist(ctx)
	if err != nil {
		s.logger.Errorw("validateAssignee: 查询受指人失败，拒绝写入",
			"error", err, "tenant_id", tenantID, "assignee_id", *requested)
		return common.NewBusinessError(common.ConflictCode,
			"处理人校验失败，请稍后重试", err.Error())
	}
	if !ok {
		return common.NewValidationError(
			fmt.Sprintf("处理人 %d 不存在、不属于当前租户或已停用，请刷新人员列表后重新选择", *requested),
			nil)
	}
	return nil
}

func (s *Service) GetChange(ctx context.Context, id int, tenantID int) (*Change, error) {
	return s.repo.Get(ctx, id, tenantID)
}

// ListChanges 列出变更单。推广 ticket 的 DataScope 行级权限：
// 管理角色（super_admin/admin/manager/sysadmin）可见全租户，其余角色仅可见
// 本人创建或分配给自己的变更单。currentUserID/currentRole 由 handler 从
// 鉴权中间件注入的 user_id/role 取得。
func (s *Service) ListChanges(ctx context.Context, tenantID int, page, size int, status, search, riskLevel string, currentUserID int, currentRole string) ([]*Change, int, error) {
	dataScope := datascope.DataScopeAll
	if !datascope.IsDataScopeAllRole(currentRole) {
		dataScope = datascope.DataScopeOwnedOrAssigned
	}
	return s.repo.List(ctx, tenantID, page, size, status, search, riskLevel, dataScope, currentUserID)
}

func (s *Service) UpdateChange(ctx context.Context, c *Change, actorID int, actorRole string) (*Change, error) {
	// Guard governance fields. Changes must be in draft status to freely edit fields that
	// feed review approval / risk snapshot. Reject silent post-submission mutations and force the
	// caller to return to draft for re-approval instead.
	existing, err := s.repo.Get(ctx, c.ID, c.TenantID)
	if err != nil || existing == nil {
		return nil, common.NewBusinessError(common.NotFoundCode, "变更不存在或已被删除", "")
	}
	// 写权限 ⊆ 读权限：普通角色仅可修改本人创建或受理的变更单。
	if !datascope.CanWriteResource(actorID, actorRole, existing.CreatedBy, existing.AssigneeID) {
		return nil, common.NewForbiddenError("无权限修改该变更单：仅创建人、受理人或管理员可操作")
	}
	if existing.Status != "draft" {
		if blocked := governanceFieldDiffs(existing, c); len(blocked) > 0 {
			return nil, fmt.Errorf(
				"当前变更状态为 %q，不允许直接修改治理字段 %v。请先将变更退回 draft 后再修改并重新提审",
				existing.Status, blocked,
			)
		}
	}

	// 常规更新不是状态推进入口：状态的唯一写路径是 TransitionStatus（+ BPMN 桥接）。
	// 这里把待写状态钉死为读取时看到的当前值，一是杜绝调用方用陈旧快照把审批
	// 刚推进的状态覆盖回去，二是让仓储的 StatusEQ 谓词成为真正的乐观锁
	// （change 无 version 列，状态即版本号）。
	c.Status = existing.Status

	// 受影响 CI 变更同样要校验租户归属：更新路径会 replace 整个关联表，
	// 不校验等于从「创建时能不能塞」变成「更新时能不能换一批塞」。
	if err := s.validateAffectedCIs(ctx, c); err != nil {
		return nil, err
	}

	// 受指人校验（QA-0342）：assignee_id 是无 FK edge 的裸整数，AssignChange
	// 把请求体 ID 原样写入。与 ticket/incident/problem 三域同口径——受指人必须
	// 属于当前租户且在职，否则变更单（含方案/回滚计划）可被静默指给别家租户员工，
	// 或指派给已停用账号使变更永久悬空。仅在受指人确实变化时校验：未变化的历史
	// 值（如后来停用的老受理人）不阻断无关字段编辑。entClient 缺省属 legacy/单测
	// 装配，生产恒非 nil（组合根注入）。
	if err := s.validateAssignee(ctx, c.AssigneeID, existing.AssigneeID, c.TenantID); err != nil {
		return nil, err
	}

	updated, err := s.repo.Update(ctx, c)
	if err != nil {
		// 仓储的 StatusEQ 未命中：并发的状态推进（审批/驳回/撤回）抢在本更新之前
		// 落库。这不是「记录不存在」，而是版本冲突——报 404 会让调用方误以为单子
		// 被删了，从而发起重试或错误清理。
		var notFound *ent.NotFoundError
		if errors.As(err, &notFound) {
			return nil, common.NewStateConflictError(
				fmt.Sprintf("变更单状态已由 %q 变为其他值（可能正被审批推进），请刷新后重试", existing.Status),
				"status moved under update")
		}
		return nil, err
	}
	return updated, nil
}

// governanceFieldsAlwaysEditable 列示即使在已提审状态下也允许修改的字段（运营类非治理字段）。
// 其余字段若发生变化，将被视为治理字段修改并被拒绝。
var governanceFieldsAlwaysEditable = map[string]struct{}{
	"Title":            {},
	"Description":      {},
	"PlannedStartDate": {},
	"PlannedEndDate":   {},
	"RelatedTickets":   {},
}

// governanceFieldDiffs 返回 existing 与 requested 之间存在差异且不属于
// governanceFieldsAlwaysEditable 的字段名，用于告知调用方被拒绝修改的治理字段。
func governanceFieldDiffs(existing, requested *Change) []string {
	var blocked []string
	check := func(name string, equal bool) {
		if _, ok := governanceFieldsAlwaysEditable[name]; ok {
			return
		}
		if !equal {
			blocked = append(blocked, name)
		}
	}
	check("Type", existing.Type == requested.Type)
	check("Priority", existing.Priority == requested.Priority)
	check("ImpactScope", existing.ImpactScope == requested.ImpactScope)
	check("RiskLevel", existing.RiskLevel == requested.RiskLevel)
	check("Justification", existing.Justification == requested.Justification)
	check("ImplementationPlan", existing.ImplementationPlan == requested.ImplementationPlan)
	check("RollbackPlan", existing.RollbackPlan == requested.RollbackPlan)
	// AffectedCIs 是风险快照输入，修改会改变审批依据
	existingCIs, requestedCIs := existing.AffectedCIs, requested.AffectedCIs
	ciEqual := len(existingCIs) == len(requestedCIs)
	if ciEqual {
		for i := range existingCIs {
			if existingCIs[i] != requestedCIs[i] {
				ciEqual = false
				break
			}
		}
	}
	check("AffectedCIs", ciEqual)
	// 租户/创建人/ID 等不可变字段不属于用户可编辑字段，这里不关心
	return blocked
}

// DeleteChange 删除变更单，受行级写权限约束（写权限 ⊆ 读权限）。
func (s *Service) DeleteChange(ctx context.Context, id int, tenantID int, actorID int, actorRole string) error {
	existing, err := s.repo.Get(ctx, id, tenantID)
	if err != nil || existing == nil {
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		// 用 AppError(404) 而不是裸 fmt.Errorf：裸错误未分类，RespondError 会
		// 按内部错误返回 500，于是「删除一条不存在的变更」在监控里表现为服务端
		// 故障，前端也会提示重试——这是客户端错误，必须是 404。
		return common.NewNotFoundError("变更单")
	}
	if !datascope.CanWriteResource(actorID, actorRole, existing.CreatedBy, existing.AssigneeID) {
		return common.NewForbiddenError("无权限删除该变更单：仅创建人、受理人或管理员可操作")
	}
	return s.repo.Delete(ctx, id, tenantID)
}

func (s *Service) GetStats(ctx context.Context, tenantID int) (*Stats, error) {
	return s.repo.GetStats(ctx, tenantID)
}

// GetCalendarView 获取日历视图数据
func (s *Service) GetCalendarView(ctx context.Context, tenantID int, startDate, endDate, status string) (*dto.ChangeCalendarResponse, error) {
	changes, err := s.repo.ListByDateRange(ctx, tenantID, startDate, endDate, status)
	if err != nil {
		return nil, err
	}

	items := make([]dto.ChangeCalendarItem, 0, len(changes))
	for _, c := range changes {
		var plannedStart, plannedEnd time.Time
		if c.PlannedStartDate != nil {
			plannedStart = *c.PlannedStartDate
		}
		if c.PlannedEndDate != nil {
			plannedEnd = *c.PlannedEndDate
		}

		changeNumber := c.ChangeNumber
		if changeNumber == "" {
			// 存量数据无编号时回退展示 ID
			changeNumber = fmt.Sprintf("C-%d", c.ID)
		}

		items = append(items, dto.ChangeCalendarItem{
			ID:           c.ID,
			Title:        c.Title,
			ChangeNumber: changeNumber,
			Status:       c.Status,
			RiskLevel:    c.RiskLevel,
			Category:     c.Type,
			PlannedStart: plannedStart,
			PlannedEnd:   plannedEnd,
		})
	}

	return &dto.ChangeCalendarResponse{
		Items: items,
		Total: len(items),
	}, nil
}

// ErrSubmitGateBlocked 变更提交被影响分析门禁拦截（→ 422 Validation 语义）。
// 拦截条件：变更绑定了受影响 CI（存在实施风险）但实施计划/回滚计划缺失。
var ErrSubmitGateBlocked = errors.New("change submit blocked by impact analysis gate")

// ErrAffectedCIsNotOwned 受影响 CI 列表里有不属于当前租户（或已不存在）的 ID。
// 关联表 change_affected_cis 无 tenant_id，外键只保证「CI 存在」——不校验归属时，
// A 租户的变更单可以把 B 租户的资产写进自己的影响面。
var ErrAffectedCIsNotOwned = errors.New("affected CI not owned by tenant")

// ErrImpactSummaryUnavailable 表示提交前无法取得权威 CMDB 影响摘要。
var ErrImpactSummaryUnavailable = errors.New("CMDB impact summary unavailable")

// validateImpactGate 影响摘要消费门禁（2026-10-21 收口「影响摘要尚未成为提交审批的
// 后端门禁」）：关键 CI 命中或存在关联开放事件（RequiresReview）时，必须显式声明
// high 风险等级——影响摘要此前只进 WorkflowHints 提示文案，风险分析与提交流程断链。
// entClient 为 nil 时保留纯 legacy/单测装配；生产摘要查询失败必须阻断提交。

func (s *Service) validateImpactGate(ctx context.Context, changeID, tenantID int, c *Change) error {
	if s.entClient == nil {
		return nil
	}
	summary, sumErr := s.GetCMDBImpactSummary(ctx, changeID, tenantID)
	if sumErr != nil {
		s.logger.Warnw("validateImpactGate: 影响摘要查询失败，阻断提交",
			"error", sumErr, "change_id", changeID, "tenant_id", tenantID)
		return common.NewAppError(common.ErrCodeDatabaseError,
			"CMDB 影响摘要暂不可用，无法提交审批；请先修复 CMDB 影响数据查询后重试", http.StatusServiceUnavailable, ErrImpactSummaryUnavailable)
	}
	if summary.RequiresReview && c.RiskLevel != "high" {
		return common.NewValidationError(
			fmt.Sprintf("该变更命中高风险特征（关键 CI %d 个、关联未关闭事件 %d 个），风险等级必须显式设为 high 才能提交审批；当前为 '%s'。请先在变更详情中完成风险评估",
				summary.CriticalCICount, summary.OpenIncidentCount, c.RiskLevel),
			fmt.Errorf("impact review required: %w", ErrSubmitGateBlocked),
		)
	}
	return nil
}

// requiresBackoutPlan 判定该变更是否必须携带实施/回滚计划。
//
// 触发条件（任一成立即强制，失败关闭）：
//
//  1. 绑定了受影响 CI —— 受影响面已具象到具体配置项，实施动作可能直接改生产对象，
//     没有计划等于「现场即兴操作」。
//  2. 风险等级为 high/critical —— 这是 ITIL 变更管理最基础的一条硬规则，与「有没有绑定
//     CI」无关。此前机制只看 AffectedCIs，导致一条 risk_level=critical 但未绑 CI 的变更
//     可以零回滚计划直接提交审批（商业契约「高风险变更必须回滚计划」在代码中不成立）。
//     真实场景很常见：影响面尚未完成 CMDB 建模的紧急变更，风险等级已由人工评估为高，
//     正是最需要回滚计划的那一类。
//
// 纯文档型（无 CI）且低/中风险的变更不拦截。
func requiresBackoutPlan(c *Change) bool {
	if len(c.AffectedCIs) > 0 {
		return true
	}
	switch c.RiskLevel {
	case common.RiskLevelHigh, common.RiskLevelCritical:
		return true
	}
	return false
}

// validateSubmitGate 提交前影响分析门禁。
//
// GetCMDBImpactSummary 产出的 RequiresReview / RequiresBackoutPlan 推荐若只用于前端展示
// （WorkflowHints）而不被 SubmitChange 消费，绑定受影响 CI 的变更在实施/回滚计划为空时
// 照样提交成功，风险分析与提交流程断链。
//
// 门禁规则（失败关闭，宁严勿松）：requiresBackoutPlan 为真 ⇒ 实施计划与回滚计划都必须非空。
//
// 返回 *AppError（Validation/422），由 handler 的 RespondError 语义分流。
func (s *Service) validateSubmitGate(c *Change) error {
	if !requiresBackoutPlan(c) {
		return nil
	}
	var missing []string
	if strings.TrimSpace(c.ImplementationPlan) == "" {
		missing = append(missing, "实施计划（implementationPlan）")
	}
	if strings.TrimSpace(c.RollbackPlan) == "" {
		missing = append(missing, "回滚计划（rollbackPlan）")
	}
	if len(missing) == 0 {
		return nil
	}
	reason := fmt.Sprintf("该变更关联了 %d 个受影响 CI", len(c.AffectedCIs))
	if len(c.AffectedCIs) == 0 {
		reason = fmt.Sprintf("该变更风险等级为 '%s'", c.RiskLevel)
	}
	return common.NewValidationError(
		fmt.Sprintf("%s，提交审批前必须补齐：%s。请先在变更详情中完善计划（高风险变更的回滚计划不可省略）",
			reason, strings.Join(missing, "、")),
		ErrSubmitGateBlocked,
	)
}

// validatePIRBeforeClose 关闭前强制实施后复盘（PIR）在场。
//
// 详见 TransitionStatus 中 closed 分支的调用注释。返回 *AppError（422 Validation），
// 由 handler 的 RespondError 语义分流；PIR 查询失败走 503（与 validateImpactGate
// 对「权威数据不可用」的处理保持一致——不可用不等于不存在，不能静默放行）。
func (s *Service) validatePIRBeforeClose(ctx context.Context, c *Change, tenantID int) error {
	// 标准/紧急变更保留跳过通道（理由见调用点）。
	if c.Type == string(dto.ChangeTypeStandard) || c.Type == string(dto.ChangeTypeEmergency) {
		if s.logger != nil {
			existed, _ := s.pirExists(ctx, c.ID, tenantID)
			s.logger.Warnw("TransitionStatus: 标准/紧急变更关闭时未强制 PIR",
				"change_id", c.ID, "tenant_id", tenantID, "change_type", c.Type,
				"pir_exists", existed)
		}
		return nil
	}
	if s.entClient == nil {
		// 纯 legacy/单测装配（与 validateImpactGate 同一防御点）：无 ent 句柄无法查 PIR，
		// 保留历史行为，不把装配形态变成业务阻断。
		return nil
	}
	existed, err := s.pirExists(ctx, c.ID, tenantID)
	if err != nil {
		s.logger.Errorw("validatePIRBeforeClose: PIR 查询失败，阻断关闭",
			"error", err, "change_id", c.ID, "tenant_id", tenantID)
		return common.NewAppError(common.ErrCodeDatabaseError,
			"实施后复盘（PIR）记录暂不可查，无法确认复盘是否已完成；请先修复后重试",
			http.StatusServiceUnavailable, ErrPIRUnavailable)
	}
	if !existed {
		return common.NewValidationError(
			"关闭变更前必须先完成实施后复盘（PIR）：该变更尚未提交 PIR 记录。"+
				"请先在变更详情中填写 PIR（实施结果、目标达成情况、经验教训）后再关闭；"+
				"标准变更与紧急变更可按各自流程允许跳过",
			ErrPIRRequiredBeforeClose,
		)
	}
	return nil
}

// pirExists 查询该变更是否已有 PIR。返回 (是否存在, 查询错误)。
//
// 双谓词（change 边本租户 + PIR 行本租户）：只判 change 边不够——PIR 行自带
// tenant_id，历史脏数据或越权写入可能留下「change 属本租户、PIR 记在别家」的行，
// 那种行不能当作本租户的复盘证据。
func (s *Service) pirExists(ctx context.Context, changeID, tenantID int) (bool, error) {
	if s.entClient == nil {
		return false, nil
	}
	return s.entClient.ChangePIR.Query().
		Where(
			changepir.TenantID(tenantID),
			changepir.HasChangeWith(change.IDEQ(changeID), change.TenantIDEQ(tenantID)),
		).
		Exist(ctx)
}

// checkWindowConflict 排期窗口冲突检查。
//
// 场景：同一租户内两个变更的排期窗口（PlannedStart/PlannedEnd）重叠且
// AffectedCIs 有交集时，存在同 CI 双变更并行实施风险（A 的实施动作可能
// 破坏 B 的回滚前提）。只有日历展示（GetCalendarView）时，冲突全靠人工肉眼核对，没有拦截。
//
// 拦截规则（失败关闭）：
//   - 变更自身必须已排期（两个 Planned 字段齐全），否则不检查。
//   - 时间窗重叠 + CI 交集非空 ⇒ 拒绝提交（422），并列出冲突单据。
//   - 仅 pending/approved/scheduled/in_progress 参与冲突（draft 不拦，
//     终态窗口已释放）；审核中（pending）同样拦截——冲突应在审批前暴露。
//
// 查询失败降级放行（best-effort，不阻塞提交主链路）但留 Warn 日志。
func (s *Service) checkWindowConflict(ctx context.Context, c *Change) error {
	if c.PlannedStartDate == nil || c.PlannedEndDate == nil || len(c.AffectedCIs) == 0 {
		return nil
	}
	if !c.PlannedStartDate.Before(*c.PlannedEndDate) {
		// 非法窗口（start >= end）不在此处理：由数据校验负责，这里跳过
		return nil
	}
	others, err := s.repo.FindOverlappingScheduled(ctx, c.TenantID, c.ID, *c.PlannedStartDate, *c.PlannedEndDate)
	if err != nil {
		// 冲突检查属 best-effort 增强门禁：查询故障不应阻断合法提交，
		// 但必须可观测（静默吞错违反静默失败治理纪律）。
		s.logger.Warnw("checkWindowConflict: 查询重叠排期失败，降级放行",
			"error", err, "change_id", c.ID, "tenant_id", c.TenantID)
		return nil
	}

	conflicts := make([]string, 0, len(others))
	for _, o := range others {
		if hasCIIntersection(c.AffectedCIs, o.AffectedCIs) {
			num := o.ChangeNumber
			if num == "" {
				num = fmt.Sprintf("C-%d", o.ID)
			}
			conflicts = append(conflicts, fmt.Sprintf("%s「%s」(%s~%s)",
				num, o.Title,
				o.PlannedStartDate.Format("01-02 15:04"),
				o.PlannedEndDate.Format("01-02 15:04"),
			))
		}
	}
	if len(conflicts) == 0 {
		return nil
	}
	return common.NewValidationError(
		fmt.Sprintf("排期窗口与以下活跃变更冲突（时间重叠且涉及相同 CI），请调整排期或复核受影响 CI：%s",
			strings.Join(conflicts, "；")),
		fmt.Errorf("window conflict: %w", ErrSubmitGateBlocked),
	)
}

// hasCIIntersection 判定两个 CI 集合是否有交集（字符串精确匹配，
// CI 编号/ID 均以字符串形态存储于 AffectedCIs）。
func hasCIIntersection(a, b []string) bool {
	set := make(map[string]struct{}, len(a))
	for _, v := range a {
		set[v] = struct{}{}
	}
	for _, v := range b {
		if _, ok := set[v]; ok {
			return true
		}
	}
	return false
}

// SubmitChange submits a change for approval
// Transitions status from 'draft' to 'pending' and creates approval records for specified approvers
func (s *Service) SubmitChange(ctx context.Context, changeID, tenantID, submitterID int, req *dto.SubmitChangeRequest) (*Change, error) {
	// 1. Get the change
	c, err := s.repo.Get(ctx, changeID, tenantID)
	if err != nil {
		return nil, common.NewBusinessError(common.NotFoundCode, "变更不存在或已被删除", "")
	}

	// 2. Check if change is in draft status
	if c.Status != "draft" {
		// 业务拒绝必须自带业务码：裸 fmt.Errorf 会被 RespondError 兜底成 500/5001，
		// 前端重试与告警会把「重复提交」误判为服务端故障。
		return nil, common.NewBusinessError(common.ConflictCode,
			"只有草稿状态的变更可以提交审批",
			fmt.Sprintf("currentStatus=%s", c.Status))
	}

	// 2.5 影响分析门禁：绑定受影响 CI 的变更必须先补齐实施/回滚计划。
	if gateErr := s.validateSubmitGate(c); gateErr != nil {
		return nil, gateErr
	}

	// 2.55 影响摘要消费门禁（2026-10-21 收口「影响摘要尚未成为提交审批的后端门禁」）。
	if gateErr := s.validateImpactGate(ctx, changeID, tenantID, c); gateErr != nil {
		return nil, gateErr
	}

	// 2.6 排期窗口冲突检查：同 CI 时间重叠的活跃变更拦截。
	if gateErr := s.checkWindowConflict(ctx, c); gateErr != nil {
		return nil, gateErr
	}

	// 3. 解析审批计划（引擎层级 + quorum）。
	//     命中激活 "change" 链时以引擎解析结果（保留每层 approval_type/threshold）覆盖
	//     调用方传入审批人，杜绝「无审批人自审」与越权自选审批人；链阻塞（必需层无审批人
	//     且策略为阻断）→ 失败关闭；无激活链 → 回退旧逻辑（调用方传入 / 默认创建人）。
	var plan []ApprovalLevelPlan
	if s.approvalChain != nil {
		chainPlan, cerr := s.resolveChangeChainPlan(ctx, tenantID, c.ID, c.CreatedBy, c.Priority)
		if cerr != nil {
			return nil, common.NewBusinessError(common.ConflictCode,
				"变更审批链未就绪或解析失败，无法提交", cerr.Error())
		}
		plan = chainPlan
	}

	if len(plan) == 0 {
		// 无激活审批链时的审批人来源，按优先级：
		//   1. 调用方显式指定 approverIds；
		//   2. 租户内持有 change:approve 权限的活跃用户（排除创建人）。
		// 旧实现缺省回落到 c.CreatedBy，等于允许创建人自审自己的变更。
		ids := req.ApproverIDs
		if len(ids) == 0 {
			candidates, cerr := s.repo.ListEligibleApprovers(ctx, tenantID, "change:approve", c.CreatedBy)
			if cerr != nil {
				s.logger.Warnw("Failed to resolve default change approvers", "error", cerr, "change_id", changeID)
				return nil, common.NewBusinessError(common.InternalErrorCode,
					"无法确定变更审批人，请稍后重试或联系管理员配置审批链", cerr.Error())
			}
			ids = candidates
		} else {
			// 显式指定了创建人：直接拒绝，不静默替换成别人。
			// 静默替换会让调用方以为「我指定的审批人接了单」，实际接单的是另一个人，
			// 审批责任被悄悄转移——这比报错更难发现。
			for _, approverID := range ids {
				if approverID == c.CreatedBy {
					return nil, common.NewBusinessError(common.ConflictCode,
						"创建人不能审批自己提交的变更，请指定其他审批人",
						fmt.Sprintf("changeId=%d creatorId=%d", changeID, c.CreatedBy))
				}
			}
		}
		ids = excludeChangeApprover(ids, c.CreatedBy)
		if len(ids) == 0 {
			// BusinessError.Detail 不会进入响应体（common.writeClassified 只回 message），
			// 可行动指引必须写进 Message，否则用户只看到「没有审批人」却不知道怎么办。
			//
			// 指引必须指向**UI 上真实可达**的角色：change:approve 由 sysadmin /
			// change_manager / admin 持有（internal/authz/roles.go），其中 sysadmin 与
			// admin 就在「用户管理 → 主角色」下拉里，变更经理是附加角色。
			// 旧文案只点名「变更经理」——它是实践角色，只出现在附加角色下拉，
			// 全新租户的用户在主角色下拉里找不到它，自救路径在 UI 上走不通。
			return nil, common.NewBusinessError(common.ConflictCode,
				"没有可用的变更审批人，缺少独立风险评估人员，禁止创建人自审：请在租户内为具备 change:approve 权限的角色配置用户（主角色选「系统运维」或「系统管理员」，附加角色可选「变更经理」），或在提交审批时直接指定审批人",
				fmt.Sprintf("changeId=%d creatorId=%d", changeID, c.CreatedBy))
		}
		s.logger.Infow("Change resolved approver chain without active approval chain",
			"change_id", changeID, "creator_id", c.CreatedBy, "approver_count", len(ids))
		for _, approverID := range ids {
			valid, verr := s.repo.ValidateApproverBelongsToTenant(ctx, approverID, tenantID)
			if verr != nil {
				s.logger.Warnw("Failed to validate approver", "error", verr, "approver_id", approverID)
				return nil, common.NewBusinessError(common.BadRequestCode, "审批人校验失败，请更换审批人后重试", "")
			}
			if !valid {
				s.logger.Warnw("Approver does not belong to tenant", "approver_id", approverID, "tenant_id", tenantID)
				return nil, common.NewBusinessError(common.BadRequestCode,
					fmt.Sprintf("审批人 %d 不属于当前租户", approverID), "")
			}
		}
		plan = []ApprovalLevelPlan{{Level: 1, ApprovalType: "serial", Threshold: 1, Required: true, ApproverIDs: ids}}
	}

	// 提交只刷新评估候选人，评估必须由独立人员显式完成。
	var submitErr error
	if submitter, ok := s.repo.(atomicApprovalSubmitter); ok && s.approvalBridge != nil {
		submitErr = submitter.SubmitForApprovalWithWorkflow(ctx, changeID, tenantID, plan, req.Comment, func(txc *ent.Client) error {
			return s.approvalBridge.PrepareChangeAssessment(ctx, txc, tenantID, changeID)
		})
	} else {
		submitErr = s.repo.SubmitForApproval(ctx, changeID, tenantID, plan, req.Comment)
	}
	if submitErr != nil {
		s.logger.Warnw("Failed to atomically submit change", "error", submitErr, "change_id", changeID)
		return nil, fmt.Errorf("提交变更审批失败: %w", submitErr)
	}

	// 审批记录、审批链和 notification.deliver 命令已由仓储在同一事务提交。
	s.logger.Infow("Change submitted for approval", "change_id", changeID, "submitter_id", submitterID, "levels", len(plan))

	c.Status = "pending"
	return c, nil
}

// excludeChangeApprover 剔除创建人并去重（保序），用于无激活审批链时的显式审批人。
// 创建人不得进入自己的审批链；调用方若把创建人混在 approverIds 里也应静默剔除，
// 而不是让职责分离校验在审批阶段才失败。
func excludeChangeApprover(ids []int, creatorID int) []int {
	out := make([]int, 0, len(ids))
	seen := make(map[int]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || id == creatorID || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// resolveChangeChainPlan 解析租户内 "change" 类型的激活审批链，按引擎层级结构
// 输出审批计划（含每层的 approval_type / threshold / required / approver_ids）。
// 返回 (nil, nil) 表示无激活链（调用方应回退旧逻辑）；
// 返回 (nil, err) 表示链存在但被阻塞（必需层无审批人且策略为阻断）**或解析基础设施
// 异常**，调用方应失败关闭。
//
// 错误分类（V17.2 P0-A 对齐 service_request 域口径）：共享层
// ResolveApprovalPlan 对「租户无链」返回 error（与基础设施异常混淆），消费方
// 无法区分。此前两者都落进「降级为旧逻辑」分支——数据库抖动即静默绕过已配置
// 审批链，调用方自选的 ApproverIDs 直接生效（实测 PROBE 复现）。与
// service_request 域修复的 P0-A 缺陷 C 同构。现在先单独调
// FindActiveChainByEntityType 区分：无链 (nil,nil) 回退旧逻辑；链存在但
// 查询/求值异常 → 失败关闭，不降级。
func (s *Service) resolveChangeChainPlan(ctx context.Context, tenantID, changeID, submitterID int, priority string) ([]ApprovalLevelPlan, error) {
	evalCtx := dto.ApprovalEvalContext{
		TenantID:    tenantID,
		EntityType:  "change",
		RequesterID: submitterID,
		Priority:    priority,
	}
	// 先区分「租户无激活链」与「解析基础设施异常」：
	// 无链 → (nil, nil) 走旧逻辑兜底；查询异常 → 失败关闭。
	chain, err := s.approvalChain.FindActiveChainByEntityType(ctx, tenantID, "change")
	if err != nil {
		s.logger.Errorw("变更审批链查询失败，提交失败关闭", "error", err, "change_id", changeID, "tenant_id", tenantID)
		return nil, common.NewBusinessError(common.InternalErrorCode,
			"变更审批链查询失败，无法确认审批配置，已拒绝提交以避免绕过已配置的审批", err.Error())
	}
	if chain == nil {
		// 租户未配置 change 审批链：合法的业务配置状态，回退旧逻辑。
		return nil, nil
	}

	plan, err := s.approvalChain.ResolveApprovalPlan(ctx, tenantID, "change", evalCtx, nil)

	// 影子双轨：新路径（BPMN Service Task）影子执行并对比，差异写日志
	s.approvalChain.ShadowCompare(ctx, tenantID, "change", evalCtx, nil, plan, err)

	if err != nil {
		// 链存在但求值异常（含两次查询间链被并发删除）：失败关闭，不降级默认链。
		// 降级的实际后果（修复前实测）：调用方自选 ApproverIDs 直接生效，
		// 审批层级/阈值/审批人约束全部丢失。
		s.logger.Errorw("变更审批链求值失败，提交失败关闭", "error", err, "change_id", changeID, "tenant_id", tenantID)
		return nil, common.NewBusinessError(common.InternalErrorCode,
			"变更审批链解析失败，已拒绝提交以避免绕过已配置的审批", err.Error())
	}
	if plan.Blocked {
		return nil, common.NewBusinessError(common.ConflictCode,
			"审批链存在阻塞层级（必需层缺少审批人），请先配置审批人", "")
	}
	out := make([]ApprovalLevelPlan, 0, len(plan.Levels))
	// 公共契约（dto.ApprovalChainEvaluation.ActionableLevels）：只有 Status=pending
	// 的层需要生成审批动作。satisfied 层（条件跳过 / 非必需层无审批人 /
	// 显式 fallback=auto_approve）不得投影为待审批层级；与 service_request 共用
	// 同一判据，不得再用「ApproverIDs 是否为空」自行推断。
	for _, lv := range plan.ActionableLevels() {
		if len(lv.ApproverIDs) == 0 {
			// pending 层理论上必有审批人（引擎仅在有候选人时产出 pending）；
			// 防御异常求值结果，不生成无人可审的层级。
			continue
		}
		at := lv.ApprovalType
		if at == "" {
			at = "serial"
		}
		thr := lv.Threshold
		if thr <= 0 {
			// serial/or 默认 1；parallel/all 在引擎已置为候选人数。
			if at == "serial" || at == "or" {
				thr = 1
			} else {
				thr = len(lv.ApproverIDs)
			}
		}
		out = append(out, ApprovalLevelPlan{
			Level:        lv.Level,
			ApprovalType: at,
			Threshold:    thr,
			Required:     lv.Required,
			ApproverIDs:  lv.ApproverIDs,
		})
	}
	return out, nil
}

// Approval methods
//
// 审批记录写入与变更状态推进（draft → pending）合并到同一 sql.Tx，
// 由 repository.SubmitApprovalRecordTx 通过条件 UPDATE 统一保证原子性与幂等性。
// 旧逻辑先 CreateApprovalRecord 再用非 CAS 的 repo.Update 改 status，
// 存在"审批记录已写入但状态推进失败"或"状态推进成功但没有审批记录"的部分失败窗口。
func (s *Service) SubmitApproval(ctx context.Context, record *ApprovalRecord, tenantID int) (*ApprovalRecord, error) {
	// Custom business logic: when submitting, we check if change exists
	c, err := s.repo.Get(ctx, record.ChangeID, tenantID)
	if err != nil {
		return nil, common.NewBusinessError(common.NotFoundCode, "变更不存在或已被删除", "")
	}

	// 审批人来源只能取自本变更的审批链（change_approval_chains），
	// 禁止请求体任意指定。否则持 change:write 的用户可注入以自己为审批人的
	// pending 记录再调用 /transition 直接 approved，绕过评审 / quorum / 标准
	// 变更门禁。
	// 1) 审批人必须属于本租户。
	belongs, err := s.repo.ValidateApproverBelongsToTenant(ctx, record.ApproverID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("校验审批人失败: %w", err)
	}
	if !belongs {
		return nil, common.NewBusinessError(common.BadRequestCode,
			fmt.Sprintf("审批人 %d 不属于租户 %d，无权作为该变更审批人", record.ApproverID, tenantID), "")
	}
	// 2) 审批人必须是该变更审批链中指定的审批人。
	chain, err := s.repo.GetApprovalChain(ctx, record.ChangeID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("获取审批链失败: %w", err)
	}
	designated := make(map[int]struct{}, len(chain))
	for _, node := range chain {
		designated[node.ApproverID] = struct{}{}
	}
	if _, ok := designated[record.ApproverID]; !ok {
		return nil, common.NewBusinessError(common.ForbiddenCode,
			fmt.Sprintf("用户 %d 不是变更 %d 的指定审批人，无法提交审批", record.ApproverID, record.ChangeID), "")
	}

	// 3) 在同一 *sql.Tx 中"写审批记录 + CAS 推进 draft→pending"。
	// 仓储负责事务边界与条件 UPDATE；service 不再调用非 CAS 的 Update(c)。
	// 当变更已处于 pending/approved 等状态时仍允许追加审批记录（不同审批人
	// 分轮次提交），返回 promoted=false 表示本轮没有推进状态。
	// rec 已在本事务内 RETURNING 出 ID/CreatedAt，service 直接复用作为响应，
	// 不再二次 CreateApprovalRecord 造成重复写入。
	now := time.Now()
	comment := ""
	if record.Comment != nil {
		comment = *record.Comment
	}
	rec, promoted, err := s.repo.SubmitApprovalRecordTx(ctx, record.ChangeID, tenantID, record.ApproverID, comment, now)
	if err != nil {
		s.logger.Errorw("SubmitApproval: atomic submit failed", "error", err, "change_id", c.ID, "approver_id", record.ApproverID)
		return nil, fmt.Errorf("提交审批失败: %w", err)
	}
	s.logger.Infow("SubmitApproval: atomic submit succeeded",
		"change_id", c.ID, "approver_id", record.ApproverID, "tenant_id", tenantID, "promoted", promoted)
	return rec, nil
}

// 审批决定的写路径唯一化为 TransitionStatus + BPMN 桥接。
// 此前还有一个无路由的 ProcessApproval（legacy）：它先改 change_approvals、
// 再单独改 changes.status、提交后再收口审批链，三段各自成事务且失败只记日志，
// 会留下"审批记录已落定、变更状态未推进"的半写状态；同时绕过桥接，与流程
// 权威状态分叉。2026-10-22 收敛删除，quorum 求值统一走 evaluateApprovalQuorum。
//
// 2026-10-23 进一步删除其配套复核器 checkAndTransitionChange：它虽无生产路由，
// 但自带「读状态 → 校验 → 独立 CAS」的第二条状态写路径（无事务、无 BPMN 桥接、
// 不收口审批链），只差一个调用方就会复活并复现上述半写状态。会签票的累积与
// 求值唯一入口是 TransitionStatus：最后一票经桥接落审计行后，在同一事务内按
// evaluateApprovalQuorum 求值并推进状态（见本文件终态/非终态分支）。

func (s *Service) ConfigureWorkflow(ctx context.Context, changeID, tenantID int, items []*ApprovalChain) error {
	// Clear existing and set new
	if _, err := s.repo.Get(ctx, changeID, tenantID); err != nil {
		return common.NewBusinessError(common.NotFoundCode, "变更不存在或已被删除", "")
	}
	for _, item := range items {
		item.ChangeID = changeID
		item.TenantID = tenantID
	}
	if err := s.repo.ReplaceApprovalChain(ctx, changeID, tenantID, items); err != nil {
		s.logger.Errorw("ConfigureWorkflow: failed to replace approval chain", "error", err, "change_id", changeID)
		return fmt.Errorf("failed to replace approval chain: %w", err)
	}
	return nil
}

func (s *Service) GetApprovalSummary(ctx context.Context, changeID, tenantID int) (interface{}, error) {
	chain, err := s.repo.GetApprovalChain(ctx, changeID, tenantID)
	if err != nil {
		s.logger.Warnw("GetApprovalSummary: failed to get approval chain", "error", err, "change_id", changeID)
		return nil, fmt.Errorf("failed to get approval chain: %w", err)
	}
	history, err := s.repo.GetApprovalHistory(ctx, changeID, tenantID)
	if err != nil {
		s.logger.Warnw("GetApprovalSummary: failed to get approval history", "error", err, "change_id", changeID)
		return nil, fmt.Errorf("failed to get approval history: %w", err)
	}

	return map[string]interface{}{
		"chain":   chain,
		"history": history,
	}, nil
}

// Risk Assessment
func (s *Service) AssessRisk(ctx context.Context, ra *RiskAssessment) (*RiskAssessment, error) {
	return s.repo.CreateRiskAssessment(ctx, ra)
}

func (s *Service) GetRisk(ctx context.Context, changeID int, tenantID int) (*RiskAssessment, error) {
	return s.repo.GetRiskAssessment(ctx, changeID, tenantID)
}

// UpdateRisk 录入或更新变更风险评估。
//
// 职责分离（V16 修复，V15.1 已确认业务规则 3「变更风险评估必须由非申请人完成」）：
// 变更的申请人是 changes.created_by（创建者，由认证上下文写入，非请求体）。
// 评估人必须是**非申请人**——自己给自己的变更定风险等级，等于让申请人对自己的
// 变更做审批前置，风险评估形同虚设。
//
// 判定口径：
//   - actorID <= 0（身份缺失）→ 拒绝，fail-closed；
//   - actorID == change.CreatedBy（申请人自评）→ 403 拒绝；
//   - 其余合法用户（含管理员）→ 放行。
//
// 为什么不在此加「评估人」字段：change_risk_assessments 表当前没有 assessed_by
// 列，新增列属于改数据模型（需 SQL 迁移 + Ent Schema 变更）。职责分离的**安全
// 属性**（申请人不得评估自己的变更）在写入时刻判定即可完整保证，无需持久化
// 评估人身份。若后续需要「谁评估的」可追溯，再单独立项加列。
func (s *Service) UpdateRisk(ctx context.Context, ra *RiskAssessment, actorID int) (*RiskAssessment, error) {
	changeEntity, err := s.repo.Get(ctx, ra.ChangeID, ra.TenantID)
	if err != nil || changeEntity == nil {
		return nil, common.NewBusinessError(common.NotFoundCode, "变更不存在或已被删除", "")
	}
	// 职责分离：申请人不得为自己的变更做风险评估。
	if actorID <= 0 {
		return nil, common.NewBusinessError(common.ForbiddenCode, "无法确认操作人身份，风险评估被拒绝", "")
	}
	if actorID == changeEntity.CreatedBy {
		return nil, common.NewBusinessError(common.ForbiddenCode, "变更申请人不能为自身变更完成风险评估，请由其他授权人员评估", "")
	}
	existing, err := s.repo.GetRiskAssessment(ctx, ra.ChangeID, ra.TenantID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return s.repo.CreateRiskAssessment(ctx, ra)
	}
	return s.repo.UpdateRiskAssessment(ctx, ra)
}

func (s *Service) GetCMDBImpactSummary(ctx context.Context, changeID, tenantID int) (*dto.ChangeCMDBImpactSummary, error) {
	if s.entClient == nil {
		return nil, fmt.Errorf("CMDB impact summary unavailable")
	}

	changeEntity, err := s.repo.Get(ctx, changeID, tenantID)
	if err != nil {
		return nil, common.NewBusinessError(common.NotFoundCode, "变更不存在或已被删除", "")
	}

	ciIDs := make([]int, 0, len(changeEntity.AffectedCIs))
	for _, raw := range changeEntity.AffectedCIs {
		id, err := strconv.Atoi(raw)
		if err != nil || id <= 0 {
			continue
		}
		ciIDs = append(ciIDs, id)
	}

	summary := &dto.ChangeCMDBImpactSummary{
		ChangeID:               changeID,
		AffectedCIs:            ciIDs,
		WorkflowHints:          []string{},
		ITILPractices:          []string{"service_configuration_management", "change_enablement"},
		RecommendedRiskLevel:   "low",
		RecommendedImpactScope: "low",
	}

	if len(ciIDs) == 0 {
		summary.WorkflowHints = append(summary.WorkflowHints, "当前变更未绑定 CI，建议在提交流程前关联受影响配置项。")
		return summary, nil
	}

	cis, err := s.entClient.ConfigurationItem.Query().
		Where(
			configurationitem.TenantID(tenantID),
			configurationitem.IDIn(ciIDs...),
		).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询受影响CI失败: %w", err)
	}

	summary.TotalAffectedCIs = len(cis)
	for _, ci := range cis {
		if ci.Criticality == "high" || ci.Criticality == "critical" {
			summary.CriticalCICount++
		}
	}

	// 关系计数与开放事件计数必须失败关闭。
	//
	// 旧实现写成 `if err == nil { summary.X = count }` —— 查询失败时字段保持 Go
	// 零值 0，等于把「算不出来」汇报成「风险为零」。这条语义方向是错的：CMDB 是
	// 变更风险判断的数据依据，数据库读不出来时推荐风险会从 high 掉到 low、
	// RequiresReview 变成 false、提交门禁随之放行，高风险变更被当成低风险变更。
	//
	// 返回错误后由提交门禁阻断审批，而不是伪造一个「看起来正常」的摘要。
	relCount, err := s.entClient.CIRelationship.Query().
		Where(
			cirelationship.TenantID(tenantID),
			cirelationship.IsActive(true),
			cirelationship.Or(
				cirelationship.SourceCiIDIn(ciIDs...),
				cirelationship.TargetCiIDIn(ciIDs...),
			),
			cirelationship.Or(
				cirelationship.StrengthEQ(cirelationship.StrengthHigh),
				cirelationship.StrengthEQ(cirelationship.StrengthCritical),
				cirelationship.ImpactLevelEQ(cirelationship.ImpactLevelHigh),
				cirelationship.ImpactLevelEQ(cirelationship.ImpactLevelCritical),
			),
		).
		Count(ctx)
	if err != nil {
		s.logger.Errorw("GetCMDBImpactSummary: 查询高等级依赖失败，拒绝输出摘要",
			"error", err, "change_id", changeID, "tenant_id", tenantID, "ci_count", len(ciIDs))
		return nil, fmt.Errorf("查询高风险依赖失败: %w", err)
	}
	summary.HighRiskDependencyCount = relCount

	openIncidentCount, err := s.entClient.Incident.Query().
		Where(
			incident.TenantID(tenantID),
			incident.ConfigurationItemIDIn(ciIDs...),
			incident.StatusNotIn("resolved", "closed"),
		).
		Count(ctx)
	if err != nil {
		s.logger.Errorw("GetCMDBImpactSummary: 查询关联开放事件失败，拒绝输出摘要",
			"error", err, "change_id", changeID, "tenant_id", tenantID, "ci_count", len(ciIDs))
		return nil, fmt.Errorf("查询关联开放事件失败: %w", err)
	}
	summary.OpenIncidentCount = openIncidentCount

	summary.RecommendedRiskLevel = recommendRiskLevel(
		summary.TotalAffectedCIs,
		summary.CriticalCICount,
		summary.HighRiskDependencyCount,
		summary.OpenIncidentCount,
		changeEntity.Type,
	)
	summary.RecommendedImpactScope = recommendImpactScope(
		summary.TotalAffectedCIs,
		summary.CriticalCICount,
		summary.HighRiskDependencyCount,
	)
	summary.RequiresReview = summary.RecommendedRiskLevel == "high" || changeEntity.Type == "emergency" || summary.CriticalCICount > 0
	summary.RequiresBackoutPlan = summary.TotalAffectedCIs > 0
	summary.WorkflowHints = buildWorkflowHints(summary, changeEntity.Type)
	summary.ITILPractices = append(summary.ITILPractices, inferITILPractices(summary)...)

	return summary, nil
}

func recommendRiskLevel(totalCIs, criticalCIs, highRiskDependencies, openIncidents int, changeType string) string {
	switch {
	case changeType == "emergency":
		return "high"
	case criticalCIs > 0:
		return "high"
	case highRiskDependencies >= 4:
		return "high"
	case openIncidents >= 2:
		return "high"
	case totalCIs >= 5 || highRiskDependencies > 0 || openIncidents > 0:
		return "medium"
	default:
		return "low"
	}
}

func recommendImpactScope(totalCIs, criticalCIs, highRiskDependencies int) string {
	switch {
	case criticalCIs > 0 || totalCIs >= 5 || highRiskDependencies >= 3:
		return "high"
	case totalCIs >= 2 || highRiskDependencies > 0:
		return "medium"
	default:
		return "low"
	}
}

func buildWorkflowHints(summary *dto.ChangeCMDBImpactSummary, changeType string) []string {
	hints := make([]string, 0, 6)
	if summary.TotalAffectedCIs == 0 {
		hints = append(hints, "补充受影响 CI 后再发起审批，以便自动执行风险分流。")
	}
	if summary.CriticalCICount > 0 {
		hints = append(hints, "命中关键 CI，建议走评审组审批并校验变更窗口。")
	}
	if summary.OpenIncidentCount > 0 {
		hints = append(hints, "受影响 CI 当前存在未关闭事件，建议先做冲突检查和实施前健康确认。")
	}
	if summary.HighRiskDependencyCount > 0 {
		hints = append(hints, "存在高风险依赖，建议在工作流中增加影响确认和回滚演练节点。")
	}
	if changeType == "emergency" {
		hints = append(hints, "紧急变更建议启用快速审批路径，并在实施后自动创建 PIR 任务。")
	}
	if summary.RequiresBackoutPlan {
		hints = append(hints, "建议在提交流程前强制校验回滚计划与实施计划完整性。")
	}
	return hints
}

func inferITILPractices(summary *dto.ChangeCMDBImpactSummary) []string {
	practices := []string{}
	if summary.OpenIncidentCount > 0 {
		practices = append(practices, "incident_management")
	}
	if summary.HighRiskDependencyCount > 0 {
		practices = append(practices, "risk_management")
	}
	if summary.RequiresReview {
		practices = append(practices, "change_enablement")
	}
	if summary.CriticalCICount > 0 {
		practices = append(practices, "monitoring_and_event_management")
	}
	return practices
}

// TransitionStatus 迁移变更状态；approve/reject 需要操作人是对应审批人。
// 非审批分支（schedule/start/complete/close/cancel）只有 change:write RBAC，
// 因此同样补行级 owner 校验（写权限 ⊆ 读权限）；rollback 除外，回滚由独立的
// change:rollback 授权约束。
func (s *Service) TransitionStatus(ctx context.Context, id, tenantID, userID int, targetStatus, comment, actorRole string) (*Change, error) {
	c, err := s.repo.Get(ctx, id, tenantID)
	if err != nil {
		return nil, fmt.Errorf("%w: id=%d", ErrChangeNotFound, id)
	}

	if targetStatus != "approved" && targetStatus != "rejected" && targetStatus != "rolled_back" {
		if !datascope.CanWriteResource(userID, actorRole, c.CreatedBy, c.AssigneeID) {
			return nil, common.NewForbiddenError("无权限操作该变更单：仅创建人、受理人或管理员可执行状态流转")
		}
	}

	// Validate state transition (使用 service 包的 canonical 状态机，保证与 legacy service 一致)
	if !dto.IsValidChangeStatusTransition(c.Status, targetStatus, c.Type) {
		return nil, fmt.Errorf("%w: 从 '%s' 到 '%s'", ErrInvalidTransition, c.Status, targetStatus)
	}

	// 回滚门禁：清单存在则必须逐项确认（2026-10-22，链路 C「失败可回退」）。
	//
	// 此前 rolled_back 只需一次状态翻转：回滚计划写了几步、走到哪一步、
	// 每步成没成，系统一概不知；审计只能看到「从 in_progress 变成 rolled_back」，
	// PIR 里「影响是否已复原」只能靠人凭记忆填。有了行级清单之后，
	// 「已回滚」才第一次意味着「清单上的每一步都被某个具体的人确认过」。
	// 清单为空时放行（应急回滚不能被"你还没编排清单"挡住）。
	if targetStatus == "rolled_back" {
		// 必须在开启 WorkflowTx **之前**校验：回滚清单是原生 SQL 读，若放到事务内
		// 就会二次借连接（池容量=1 时挂死，见 database.WithTenantSQLTx 注释）；
		// 而它是纯前置校验、不读事务内刚写入的行，前置执行既安全又不会自锁。
		if gateErr := s.validateRollbackChecklist(ctx, id, tenantID); gateErr != nil {
			return nil, gateErr
		}
	}

	// 实施结果说明（outcome_note）。
	//
	// failed / rolled_back 必须写原因：这两个状态都表示"没按计划做成"，没有原因的
	// 记录在事后审计里无法区分"技术方案不成立"、"实施步骤走错"还是"窗口不够"，
	// 也就无法反哺风险评估；回滚还要据此判断影响范围是否已复原。
	// completed 的原因是可选的完成说明（有就存，便于复盘）。
	// approve/reject 不走这里：它们的理由由审批桥接写进 ProcessApprovalDecision。
	outcomeNote := strings.TrimSpace(comment)
	if outcomeNote == "" && (targetStatus == "failed" || targetStatus == "rolled_back") {
		return nil, common.NewValidationError(
			fmt.Sprintf("把变更标记为 '%s' 必须填写原因（请求体 reason 或 comment）："+
				"该原因会写入实施结果说明并进入 PIR 与审计，用于判断影响是否已复原、是否需要重新排期", targetStatus),
			ErrOutcomeNoteRequired,
		)
	}

	// scheduled 转换复查排期窗口冲突（2026-10-21 收口）：排期时间可在提交审批后
	// 通过 Update 修改，提交时（SubmitChange）的冲突检查拦不住「批后排期改动」，
	// 所以进入 scheduled 时用实体当前窗口再查一次。查询失败降级放行（同口径）。
	if targetStatus == "scheduled" {
		if gateErr := s.checkWindowConflict(ctx, c); gateErr != nil {
			return nil, gateErr
		}
	}

	// PIR 缺席门禁（2026-12-08）。
	//
	// 商业契约把「PIR 不可跳过」列为变更上线门禁，但此前只有 PIR 创建侧收紧
	// （须 completed/rolled_back/failed），关闭侧完全不管：实施完成 → 点关闭，
	// 中间没有 PIR 也合法，于是 PIR 事实上可永久缺席，变更复盘链路整条断裂。
	// 关闭是变更生命周期的最后一步，正是唯一能强制「先复盘再归档」的时点
	// （在 complete 处强制会让还没到复盘窗口的变更卡住）。
	//
	// 口径：
	//   - 正常变更（normal）关闭前必须有 PIR —— 严格 ITIL 流程不允许跳过复盘。
	//   - 标准/紧急变更保留跳过通道：这两类以「快速恢复」为第一目标，强加复盘
	//     会诱导操作人把紧急变更改标成 normal 之后再操作，反而制造更差的记录。
	//     跳过时留 Warn 日志，让审计能定位「谁在什么单上跳过了复盘」。
	//   - 已有 PIR 则放行；PIR 查询失败按失败关闭（宁严勿松，不可用不等于不存在）。
	if targetStatus == common.ChangeStatusClosed {
		if gateErr := s.validatePIRBeforeClose(ctx, c, tenantID); gateErr != nil {
			return nil, gateErr
		}
	}

	// 桥接与业务状态写入收敛到同一事务：流程推进不可逆，若桥接先独立提交而
	// 后续业务 CAS 失败（并发冲突/DB 错误），会留下「流程已批、业务未批」的
	// 永久分叉。事务内任一步失败，defer Rollback 连同桥接写入一起撤销。
	// entClient 为 nil 属纯 legacy/单测装配（与本文件 GetBPMNApprovalDecisions
	// 防御点一致）：无桥接也无 ent 事务，状态 CAS 退回 repo 承担。
	//
	// 事务句柄优先取仓储的 WorkflowTx（原生 *sql.Tx + 绑定 ent client）：
	// 只有它能在同一事务里同时做 ent 写（桥接/状态）与原生 SQL 写
	// （change_approval_chains 无 ent schema），终态收口才具备原子性。
	// 仓储没有原生句柄时（mock/legacy 装配）退化为纯 ent 事务。
	var tx *WorkflowTx
	if s.entClient != nil {
		if starter, ok := s.repo.(workflowTxStarter); ok {
			var txErr error
			tx, txErr = starter.BeginWorkflowTx(ctx)
			if txErr != nil {
				return nil, fmt.Errorf("开启事务失败: %w", txErr)
			}
		} else {
			entTx, txErr := s.entClient.Tx(ctx)
			if txErr != nil {
				return nil, fmt.Errorf("开启事务失败: %w", txErr)
			}
			tx = wrapEntTx(entTx)
		}
		defer tx.Rollback()
	}

	// approvalDecidedByBridge 标记本次审批是否被 BPMN 桥接真正消费（写成
	// ProcessApprovalDecision 审计事实）。会签门禁只在这个前提下求值：
	// 未绑定流程时审批决定不落库，任何"求值"都看不到这一票，强行按链判定
	// 会把单级审批永久卡在 pending（见 api-reference「审批与状态流转」）。
	approvalDecidedByBridge := false

	// For approval actions, verify user is the approver
	if targetStatus == "approved" || targetStatus == "rejected" {
		if userID == c.CreatedBy {
			return nil, ErrNotApprover
		}
		chain, err := s.getApprovalChainInTx(ctx, tx, id, tenantID)
		if err != nil {
			s.logger.Errorw("TransitionStatus: failed to get approval chain", "error", err, "change_id", id, "tenant_id", tenantID)
			return nil, fmt.Errorf("failed to get approval chain")
		}
		// 必须用事务绑定的 client：审批决定是 ent 读，走 s.entClient 会向连接池
		// 再借一条连接（当前事务正占着一条）——池容量=1 时请求永久挂死，池容量>1
		// 时并发审批把池占满，且读不到本事务内刚写入的决策。tx 为 nil（纯 legacy
		// 装配）时退回全局 client，与改造前一致。
		var decisionsClient *ent.Client = s.entClient
		if tx != nil {
			decisionsClient = tx.Client()
		}
		decisions, err := s.bpmnApprovalDecisionsWithClient(ctx, decisionsClient, id, tenantID)
		if err != nil {
			s.logger.Errorw("TransitionStatus: failed to get approval decisions", "error", err, "change_id", id, "tenant_id", tenantID)
			return nil, fmt.Errorf("failed to get approval decisions")
		}
		decidedActors := map[int]struct{}{}
		for _, d := range decisions {
			decidedActors[d.ApproverID] = struct{}{}
		}
		isApprover := false
		for _, c := range chain {
			if c.ApproverID == userID {
				if _, decided := decidedActors[userID]; !decided {
					isApprover = true
					break
				}
			}
		}
		if !isApprover {
			// 找不到该用户的待办审批有两种截然不同的成因，必须区分：
			//  1. 用户确实不是审批人，或已经审批过 → 403（ErrNotApprover）
			//  2. 并发场景下审批已被抢先者消费 → 409（ErrConcurrentModification）
			// 判据：重新读取变更状态。若与本次校验时的快照不同，说明状态已被
			// 其他请求推进，此时返回"不是审批人"会误导调用方（用户其实是审批人，
			// 只是来晚了），也会让运维误判为权限配置问题。
			if fresh, getErr := s.repo.Get(ctx, id, tenantID); getErr == nil && fresh.Status != c.Status {
				return nil, fmt.Errorf("%w: 审批已被并发处理（状态 '%s' → '%s'）",
					ErrConcurrentModification, c.Status, fresh.Status)
			}
			return nil, fmt.Errorf("%w: user_id=%d", ErrNotApprover, userID)
		}

		// 审批先桥接完成对应的 BPMN 待办任务（以流程任务为权威审批来源）。
		// 三态语义：无关联流程实例 → 回退纯业务审批；已绑定但无可操作待办 → bridge 返回
		// conflict 并中止，避免业务状态与流程状态分叉。
		if s.approvalBridge != nil {
			action := "approve"
			if targetStatus == "rejected" {
				action = "reject"
			}
			handled, bridgeErr := s.approvalBridge.CompleteBusinessApprovalTaskWithClient(
				ctx, tx.Client(), tenantID, userID, string(dto.BusinessTypeChange), id, action, comment,
			)
			if bridgeErr != nil {
				return nil, fmt.Errorf("同步流程审批任务失败: %w", bridgeErr)
			}
			approvalDecidedByBridge = handled
			if !handled {
				s.logger.Infow("变更未绑定运行中流程，按审批链直接业务审批",
					"change_id", id, "tenant_id", tenantID, "actor_user_id", userID)
			}
		}
	}

	// 业务生命周期动作同步推进 BPMN 流程，避免业务状态与流程状态分叉。
	// 各动作推进的步数按 change_normal_flow 模板节点编排：
	//   rejected  → 驳回收尾（Activity_Reject → 结束）；
	//   scheduled → 完成排期任务（Activity_Schedule → 实施）；
	//   in_progress → 完成实施任务（Activity_Implement → 验证）；
	//   completed → 完成验证（verify_passed=true）+ 关闭变更两步收尾。
	if s.approvalBridge != nil {
		switch targetStatus {
		case "rejected":
			if _, bridgeErr := s.approvalBridge.AdvanceBusinessWorkflowWithClient(
				ctx, tx.Client(), tenantID, userID, string(dto.BusinessTypeChange), id, nil, 2,
			); bridgeErr != nil {
				return nil, fmt.Errorf("同步流程驳回任务失败: %w", bridgeErr)
			}
		case "scheduled":
			if _, bridgeErr := s.approvalBridge.AdvanceBusinessWorkflowWithClient(
				ctx, tx.Client(), tenantID, userID, string(dto.BusinessTypeChange), id, nil, 1,
			); bridgeErr != nil {
				return nil, fmt.Errorf("同步流程排期任务失败: %w", bridgeErr)
			}
		case "in_progress":
			if _, bridgeErr := s.approvalBridge.AdvanceBusinessWorkflowWithClient(
				ctx, tx.Client(), tenantID, userID, string(dto.BusinessTypeChange), id, nil, 1,
			); bridgeErr != nil {
				return nil, fmt.Errorf("同步流程实施任务失败: %w", bridgeErr)
			}
		case "completed":
			if _, bridgeErr := s.approvalBridge.AdvanceBusinessWorkflowWithClient(
				ctx, tx.Client(), tenantID, userID, string(dto.BusinessTypeChange), id,
				map[string]interface{}{"verify_passed": true}, 4,
			); bridgeErr != nil {
				return nil, fmt.Errorf("同步流程验证任务失败: %w", bridgeErr)
			}
		}
	}

	// 审批决定已由 BPMN bridge 写入 ProcessApprovalDecision（不可变审计表），
	// 无需再回写 legacy change_approvals 表。

	// 会签/阈值门禁：批准必须由审批链求值决定，而不是"当前这一票"。
	//
	// 此前 /transition approved 在桥接完成后直接把状态 CAS 成 approved，会签
	// （parallel/all）、N of M 阈值和多级链的语义只写在无路由的 legacy 入口里，
	// 生产上等于"一个人批掉整单"（两人会签的变更，第一票即 approved）。
	// 现在按链求值：
	//   · 出现必需层驳回票 → 409（已被否决，不能再通过）
	//   · 未达阈值 → 提交事务保留本次决策与流程推进，变更状态保持不变，
	//     返回当前快照（调用方按"已记录、等待其他审批人"处理）
	//   · 达阈值 → 继续走 approved 状态推进
	// 求值读的是 tx.Client() 的决策表：本次审批刚由桥接写入同一事务，若读出
	// 事务外连接会看不到这一票，导致最后一票永远无法达标。
	if targetStatus == "approved" && tx != nil && approvalDecidedByBridge {
		chain, chainErr := s.getApprovalChainInTx(ctx, tx, id, tenantID)
		if chainErr != nil {
			return nil, fmt.Errorf("failed to get approval chain: %w", chainErr)
		}
		decisions, decErr := s.bpmnApprovalDecisionsWithClient(ctx, tx.Client(), id, tenantID)
		if decErr != nil {
			return nil, fmt.Errorf("failed to get approval decisions: %w", decErr)
		}
		// 决策表不带层级，必须由审批链派生，否则 (approver, level) 计票落空。
		applyChainLevels(chain, decisions)
		outcome := evaluateApprovalQuorum(chain, decisions)
		if outcome.Rejected {
			return nil, fmt.Errorf("%w: 审批链已出现驳回票，不能再通过", ErrInvalidTransition)
		}
		if !outcome.ChainEmpty && !outcome.AllRequiredMet {
			if commitErr := tx.Commit(); commitErr != nil {
				return nil, fmt.Errorf("提交事务失败: %w", commitErr)
			}
			s.logger.Infow("TransitionStatus: 审批决策已记录，会签未集齐，状态保持不变",
				"change_id", id, "tenant_id", tenantID, "actor_user_id", userID,
				"approved_votes", outcome.ApprovedVotes, "required_votes", outcome.RequiredVotes,
				"missing_levels", outcome.MissingLevels)
			// 状态未变：单票不足以放行，调用方按"已记录、等待其他审批人"处理。
			return c, nil
		}
	}

	// 纯业务回退路径的会签门禁：未绑定运行中流程实例（approvalBridge 为 nil 或
	// 桥接返回 handled=false）时，审批决定没有落库位置——ProcessApprovalDecision
	// 的 process_instance_id / process_task_id / process_node_key 都是流程事实，
	// 凭空造一个等于往「不可变审计表」里写假账，所以不能补写决策行。
	// 后果是这一路径的会签票永远无法累积，此时只能认「当前这一票」：
	//   · 单审批人链 / 或签 / 当前票已够阈值 → 继续放行（见下方状态推进）；
	//   · 会签、N of M、多级链未集齐 → 失败关闭（409 + 可行动指引）。
	// 此前该路径在桥接后无条件 CAS approved，等于让会签/阈值链在缺少流程模板时
	// 静默退化成「一个人批掉整单」——与其在文档里写一句"请配置模板"，不如让
	// 缺失配置当场报错（与主路径 2026-10-22 修复的缺陷同源）。
	if targetStatus == "approved" && !approvalDecidedByBridge {
		chain, chainErr := s.getApprovalChainInTx(ctx, tx, id, tenantID)
		if chainErr != nil {
			return nil, fmt.Errorf("failed to get approval chain: %w", chainErr)
		}
		// 用本票合成一次审批历史：够阈值就放行，不够就拒绝，不依赖任何持久化。
		thisVote := []*ApprovalRecord{{ApproverID: userID, Status: "approved"}}
		applyChainLevels(chain, thisVote)
		fallback := evaluateApprovalQuorum(chain, thisVote)
		if !fallback.ChainEmpty && !fallback.AllRequiredMet {
			s.logger.Warnw("TransitionStatus: 会签链未绑定流程实例，审批无法累积，拒绝放行",
				"change_id", id, "tenant_id", tenantID, "actor_user_id", userID,
				"required_votes", fallback.RequiredVotes, "missing_levels", fallback.MissingLevels)
			return nil, fmt.Errorf(
				"%w: 该变更未绑定运行中的审批流程实例，审批决定无法持久化，会签票无法累积"+
					"（该链需要 %d 票，本次仅 1 票，未达标层级 %v）；"+
					"请为该变更类型配置审批流程模板后重新提交，或将审批链改为单审批人",
				ErrQuorumRequiresWorkflow, fallback.RequiredVotes, fallback.MissingLevels)
		}
	}

	// 终态（rejected/completed/cancelled/rolled_back/failed）需要事务化：写 change +
	// 收口 pending chains；非终态直接更新。
	// failed 是「实施失败」的如实落点：状态机一直允许 in_progress/failed → failed，
	// 但此前没有任何 API 入口能写它，实施失败的变更只能被报成 completed 或直接
	// rolled_back——统计口径与 PIR 结论都随之失真。
	isTerminal := targetStatus == "rejected" || targetStatus == "completed" ||
		targetStatus == "cancelled" || targetStatus == "rolled_back" ||
		targetStatus == "failed" || targetStatus == "closed"
	if isTerminal {
		if tx == nil {
			// 退化路径（entClient==nil 的 mock/legacy 装配）：无事务可依托，但
			// 「状态与结果说明」仍应合成一次条件 UPDATE——分开写会在两次写之间
			// 崩溃时留下「状态已 failed、原因为空」的窗口。仓储实现了组合写
			// （statusNoteUpdater）就用它；未实现（旧 mock）退回两段写，
			// 与历史行为一致。
			if noted, canNote := s.repo.(statusNoteUpdater); canNote {
				ok, casErr := noted.UpdateStatusCASWithNote(ctx, c.ID, tenantID, c.Status, targetStatus, outcomeNote)
				if casErr != nil {
					return nil, fmt.Errorf("failed to update change status: %w", casErr)
				}
				if !ok {
					return nil, fmt.Errorf("%w: 期望 '%s' → '%s'，但状态已被其他请求修改",
						ErrConcurrentModification, c.Status, targetStatus)
				}
			} else {
				ok, casErr := s.repo.UpdateStatusCAS(ctx, c.ID, tenantID, c.Status, targetStatus)
				if casErr != nil {
					return nil, fmt.Errorf("failed to update change status: %w", casErr)
				}
				if !ok {
					return nil, fmt.Errorf("%w: 期望 '%s' → '%s'，但状态已被其他请求修改",
						ErrConcurrentModification, c.Status, targetStatus)
				}
				if outcomeNote != "" {
					// 无事务退化路径里状态已推进，结果说明单独落库。失败仅记日志，
					// 不把已成功的状态推进报成失败（重试会撞 409 而非补写原因）。
					if noteErr := s.repo.SetOutcomeNote(ctx, c.ID, tenantID, outcomeNote); noteErr != nil {
						s.logger.Errorw("TransitionStatus: 记录实施结果说明失败（退化路径）",
							"error", noteErr, "change_id", id, "tenant_id", tenantID)
					}
				}
			}
			// 无事务句柄的装配（mock/legacy）没有原子性可依托，仍需收口，
			// 否则终态变更的审批链会永远停在 pending。失败重试一次后升级日志：
			// 状态已经写入终态，此时报错会让调用方误以为可以重试。
			s.closeChainsDegraded(ctx, id, tenantID)
			c.Status = targetStatus
			c.OutcomeNote = outcomeNote
			return c, nil
		}
		terminalUpdate := tx.Client().Change.UpdateOneID(c.ID).
			Where(change.TenantIDEQ(tenantID), change.StatusEQ(change.Status(c.Status))).
			SetStatus(change.Status(targetStatus))
		// 结果说明与状态推进同一条 UPDATE：分开写会留下"状态已是 failed、原因是空"的
		// 窗口（进程崩溃或后续语句失败），而解释失败原因正是本次改动的目的。
		if outcomeNote != "" {
			terminalUpdate = terminalUpdate.SetOutcomeNote(outcomeNote)
		}
		if _, updateErr := terminalUpdate.Save(ctx); updateErr != nil {
			// StatusEQ 未命中 → 状态已被并发请求抢先推进，属预期内的业务冲突。
			if ent.IsNotFound(updateErr) {
				return nil, fmt.Errorf("%w: 期望 '%s' → '%s'，但状态已被其他请求修改",
					ErrConcurrentModification, c.Status, targetStatus)
			}
			return nil, fmt.Errorf("failed to update change status: %w", updateErr)
		}
		// 审批链收口必须在提交**之前**、且与状态写入同一事务：先提交再收口
		// （旧实现用全局 rawDB，失败只记日志）会留下「变更已终态、审批链仍
		// pending」的半写状态，审批人继续在待办里看到该单。
		rawTxAvailable := true
		if closeErr := tx.ClosePendingApprovalChains(ctx, id, tenantID); closeErr != nil {
			if !errors.Is(closeErr, errRawTxUnavailable) {
				return nil, fmt.Errorf("收口审批链失败: %w", closeErr)
			}
			rawTxAvailable = false
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return nil, fmt.Errorf("提交事务失败: %w", commitErr)
		}
		if !rawTxAvailable {
			// 纯 ent 事务（无 *sql.DB 句柄）：退化为提交后收口并记日志。
			s.closeChainsDegraded(ctx, id, tenantID)
		}
		c.Status = targetStatus
		c.OutcomeNote = outcomeNote
		return c, nil
	}

	// 非终态：CAS 推进状态（乐观锁）。
	// 直接 repo.Update 是 read-then-unconditional-write：并发请求读到同一旧状态、
	// 各自通过状态机校验后都能写入成功，N 个请求全部返回 200，客户端与审计无法
	// 区分"谁真正推进了状态"。CAS 把并发窗口收敛到一次条件更新，抢先者成功、
	// 落后者收到 409；与桥接同事务，CAS 落败时已完成的流程任务一并回滚。
	if tx == nil {
		ok, casErr := s.repo.UpdateStatusCAS(ctx, c.ID, tenantID, c.Status, targetStatus)
		if casErr != nil {
			return nil, fmt.Errorf("failed to update change status: %w", casErr)
		}
		if !ok {
			return nil, fmt.Errorf("%w: 期望 '%s' → '%s'，但状态已被其他请求修改",
				ErrConcurrentModification, c.Status, targetStatus)
		}
	} else {
		affected, err := tx.Client().Change.Update().
			Where(change.IDEQ(c.ID), change.TenantIDEQ(tenantID), change.StatusEQ(change.Status(c.Status))).
			SetStatus(change.Status(targetStatus)).
			Save(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to update change status: %w", err)
		}
		if affected == 0 {
			return nil, fmt.Errorf("%w: 期望 '%s' → '%s'，但状态已被其他请求修改",
				ErrConcurrentModification, c.Status, targetStatus)
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return nil, fmt.Errorf("提交事务失败: %w", commitErr)
		}
	}

	// 注意：此处绝不能再 `c.Status = targetStatus; return s.repo.Update(ctx, c)`——
	// 那是用陈旧快照把 CAS 刚写好的状态又一次全列无条件覆盖（title/description/
	// affected_cis 全量替换都按读取时旧值回写，并发提交的其他字段编辑会被静默
	// 卡掉，CAS 等于白做）。转换只改变 status 一个字段，与上方终态分支一致：
	// 直接返回携带新状态的内存快照，不做任何二次落库。
	c.Status = targetStatus
	return c, nil
}

// getApprovalChainInTx 在事务内读取审批链。
//
// 事务内**禁止**走 repo.GetApprovalChain：那会经 database.WithTenantSQL 从连接池
// 再借一条连接，而当前事务正占着一条——池容量=1 时请求永久挂死（无超时、无错误、
// 无日志，前端表现为「点审批一直转圈」），池容量>1 时并发审批把池占满后整体阻塞，
// 并且读到的是事务外快照（会签求值看不到本事务刚写入的那一票）。
//
// 事务句柄优先取原生 *sql.Tx；仓储不支持（mock/legacy 装配）时退回池路径——
// 那里不存在「事务占着唯一连接」的前提，与改造前语义一致。
func (s *Service) getApprovalChainInTx(ctx context.Context, tx *WorkflowTx, changeID, tenantID int) ([]*ApprovalChain, error) {
	if tx != nil {
		if reader, ok := s.repo.(approvalChainTxReader); ok {
			return reader.GetApprovalChainTx(ctx, tx, changeID, tenantID)
		}
	}
	return s.repo.GetApprovalChain(ctx, changeID, tenantID)
}

// approvalChainTxReader 由具备事务内审批链读能力的仓储实现（EntRepository）。
// 用可选接口而不是加进 Repository 接口：mock 仓储没有原生句柄，强行加入会让
// 所有既有 mock 编译失败，且语义上并不成立。
type approvalChainTxReader interface {
	GetApprovalChainTx(ctx context.Context, tx *WorkflowTx, changeID int, tenantID int) ([]*ApprovalChain, error)
}

// closeChainsDegraded 无事务句柄时的审批链收口兜底（mock/legacy 装配才可达：
// 生产 EntRepository 恒有原生句柄，收口在事务内完成）。此路径上变更状态已
// 写入终态，收口失败不能上抛（调用方会误以为可以重试，实际重试必撞 409），
// 只能重试一次后升级日志，交给运维/补偿任务人工收口。
func (s *Service) closeChainsDegraded(ctx context.Context, id, tenantID int) {
	if s.closeApprovalChains == nil {
		s.logger.Warnw("TransitionStatus: 未注入审批链收口函数，残留 pending 审批链需人工收口",
			"change_id", id, "tenant_id", tenantID)
		return
	}
	if closeErr := s.closeApprovalChains(ctx, id, tenantID); closeErr != nil {
		s.logger.Warnw("TransitionStatus: 收口审批链首次失败（无事务退化路径），重试一次",
			"error", closeErr, "change_id", id, "tenant_id", tenantID)
		if retryErr := s.closeApprovalChains(ctx, id, tenantID); retryErr != nil {
			s.logger.Errorw("TransitionStatus: 收口审批链失败（无事务退化路径，已重试）——"+
				"变更已终态但审批链可能仍 pending，需要人工收口",
				"error", retryErr, "change_id", id, "tenant_id", tenantID)
		}
	}
}

// GetApprovalHistory returns approval records for a change.
// Migration: Uses ProcessApprovalDecision as the authoritative source (written by
// BPMN bridge) instead of legacy change_approvals table. Levels field is still
// populated from change_approval_chains for frontend approval timeline display.
func (s *Service) GetApprovalHistory(ctx context.Context, changeID int, tenantID int) ([]*ApprovalRecord, error) {
	decisions, err := s.GetBPMNApprovalDecisions(ctx, changeID, tenantID)
	if err != nil {
		return nil, err
	}
	chain, err := s.repo.GetApprovalChain(ctx, changeID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("get approval chain for levels: %w", err)
	}
	applyChainLevels(chain, decisions)
	return decisions, nil
}

// GetBPMNApprovalDecisions queries the authoritative ProcessApprovalDecision table
// for all approval decisions related to a change. Results are mapped to
// ApprovalRecord for compatibility with quorum evaluation and the approval
// timeline. ProcessApprovalDecision is the single source of truth for approval
// decisions once the BPMN bridge writes them; change_approvals is legacy.
func (s *Service) GetBPMNApprovalDecisions(ctx context.Context, changeID int, tenantID int) ([]*ApprovalRecord, error) {
	return s.bpmnApprovalDecisionsWithClient(ctx, s.entClient, changeID, tenantID)
}

// bpmnApprovalDecisionsWithClient 用指定 ent 客户端读取审批决定。
// 传入事务内 client 时能读到本事务刚由 BPMN 桥接写入的决策——会签求值必须
// 读得到"当前这一票"，否则最后一票永远无法把整单推过阈值。
func (s *Service) bpmnApprovalDecisionsWithClient(ctx context.Context, client *ent.Client, changeID int, tenantID int) ([]*ApprovalRecord, error) {
	// 未装配 BPMN 桥接（entClient 为 nil，如纯 legacy 部署/单测构造）时视为无决策，
	// 与本文件其他 entClient 防御点一致；调用方按空审批历史处理，走 legacy 审批链语义。
	if client == nil {
		return []*ApprovalRecord{}, nil
	}
	businessID := strconv.Itoa(changeID)
	decisions, err := client.ProcessApprovalDecision.Query().
		Where(
			processapprovaldecision.BusinessType("change"),
			processapprovaldecision.BusinessID(businessID),
			processapprovaldecision.TenantID(tenantID),
		).
		Order(ent.Asc(processapprovaldecision.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("query BPMN approval decisions: %w", err)
	}

	records := make([]*ApprovalRecord, 0, len(decisions))
	for _, d := range decisions {
		comment := d.Comment
		var commentPtr *string
		if comment != "" {
			commentPtr = &comment
		}
		approvedAt := d.CreatedAt
		records = append(records, &ApprovalRecord{
			ID:           d.ID,
			ChangeID:     changeID,
			TenantID:     d.TenantID,
			ApproverID:   d.ActorID,
			ApproverName: d.ActorName,
			Status:       d.Decision,
			Comment:      commentPtr,
			ApprovedAt:   &approvedAt,
			CreatedAt:    d.CreatedAt,
		})
	}
	return records, nil
}

// ==================== PIR (Post-Implementation Review) Methods ====================

func (s *Service) CreatePIR(ctx context.Context, req *dto.CreateChangePIRRequest, reviewerID, tenantID int) (*dto.ChangePIRResponse, error) {
	s.logger.Infow("Creating PIR", "change_id", req.ChangeID, "reviewer_id", reviewerID)
	if s.pirService != nil {
		return s.pirService.CreatePIR(ctx, req, reviewerID, tenantID)
	}
	return nil, fmt.Errorf("PIR service not initialized")
}

func (s *Service) GetPIRByChange(ctx context.Context, changeID, tenantID int) (*dto.ChangePIRResponse, error) {
	if s.pirService != nil {
		return s.pirService.GetPIRByChange(ctx, changeID, tenantID)
	}
	return nil, fmt.Errorf("PIR service not initialized")
}

func (s *Service) ListPIRs(ctx context.Context, tenantID int, page, pageSize int, result string) (*dto.ChangePIRListResponse, error) {
	if s.pirService != nil {
		return s.pirService.ListPIRs(ctx, tenantID, page, pageSize, result)
	}
	return nil, fmt.Errorf("PIR service not initialized")
}

func (s *Service) UpdatePIR(ctx context.Context, pirID int, req *dto.UpdateChangePIRRequest, tenantID int) (*dto.ChangePIRResponse, error) {
	if s.pirService != nil {
		return s.pirService.UpdatePIR(ctx, pirID, req, tenantID)
	}
	return nil, fmt.Errorf("PIR service not initialized")
}

func (s *Service) DeletePIR(ctx context.Context, pirID, tenantID int) error {
	if s.pirService != nil {
		return s.pirService.DeletePIR(ctx, pirID, tenantID)
	}
	return fmt.Errorf("PIR service not initialized")
}
