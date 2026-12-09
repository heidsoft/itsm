package change

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	domainrole "itsm-backend/domain/role"
	"itsm-backend/ent"
	"itsm-backend/ent/change"
	"itsm-backend/ent/department"
	"itsm-backend/ent/predicate"
	entuser "itsm-backend/ent/user"
	"itsm-backend/internal/commandbus"
	"itsm-backend/internal/datascope"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
)

type EntRepository struct {
	client          *ent.Client
	db              *sql.DB
	stats           *statsRepository
	approvalRecords *changeApprovalRecordRepository
	approvalChains  *changeApprovalChainRepository
	riskAssessments *changeRiskAssessmentRepository
	rollbackSteps   *changeRollbackStepRepository
	statusTx        *changeStatusTxRepository
}

func NewEntRepository(client *ent.Client, db *sql.DB) *EntRepository {
	return &EntRepository{
		client:          client,
		db:              db,
		stats:           newStatsRepository(client),
		approvalRecords: newChangeApprovalRecordRepository(db),
		approvalChains:  newChangeApprovalChainRepository(db),
		riskAssessments: newChangeRiskAssessmentRepository(db),
		rollbackSteps:   newChangeRollbackStepRepository(db),
		statusTx:        newChangeStatusTxRepository(),
	}
}

// affectedCIsToStrings 把 edge 加载到的 CI 实体还原为领域层约定的 ID 字符串。
// 领域/API 契约保持 []string 不变（前端按数字 ID 字符串传入），只有存储层收敛为 M2M edge。
func affectedCIsToStrings(cis []*ent.ConfigurationItem) []string {
	if len(cis) == 0 {
		return nil
	}
	out := make([]string, 0, len(cis))
	for _, ci := range cis {
		out = append(out, strconv.Itoa(ci.ID))
	}
	return out
}

// parseAffectedCIIDs 把领域层 []string 解析为 CI ID。
// 非数字项（如标准变更模板里以名称书写的 "服务器"）无法构成关系，直接跳过 ——
// 与迁移前 GetCMDBImpactSummary 中 strconv.Atoi 失败的语义一致，不会新增静默行为。
func parseAffectedCIIDs(raw []string) []int {
	ids := make([]int, 0, len(raw))
	for _, s := range raw {
		id, err := strconv.Atoi(s)
		if err != nil || id <= 0 {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

// nilIfZeroInt 把 Ent 的非指针零值映射为 nil。
//
// Ent 的 Optional() 字段生成 Go 值类型（int），未设置时是 0；直接取址会让
// API 下发 assigneeId: 0。0 不是合法用户 ID，调用方会误判为「已分配给 0 号
// 用户」并继续反查姓名（结果恒为 null），也无法与「未分配」区分。
func nilIfZeroInt(v int) *int {
	if v <= 0 {
		return nil
	}
	return &v
}

// nilIfZeroTime 把 Ent 的非指针零值时间映射为 nil。
//
// Ent 的 Optional() Time 字段未设置时是 time.Time{}，直接取址会让 API 下发
// 0001-01-01T00:00:00Z —— 调用方无法区分「未排期」和「排在公元 1 年」，
// 日历/甘特视图会出现远古条目。
func nilIfZeroTime(v time.Time) *time.Time {
	if v.IsZero() {
		return nil
	}
	return &v
}

// Map ent entity to domain entity
func toDomain(ec *ent.Change) *Change {
	if ec == nil {
		return nil
	}
	return &Change{
		ID:                 ec.ID,
		ChangeNumber:       ec.ChangeNumber,
		Title:              ec.Title,
		Description:        ec.Description,
		Justification:      ec.Justification,
		Type:               ec.Type,
		Status:             string(ec.Status),
		Priority:           ec.Priority,
		ImpactScope:        ec.ImpactScope,
		RiskLevel:          ec.RiskLevel,
		AssigneeID:         nilIfZeroInt(ec.AssigneeID),
		CreatedBy:          ec.CreatedBy,
		TenantID:           ec.TenantID,
		PlannedStartDate:   nilIfZeroTime(ec.PlannedStartDate),
		PlannedEndDate:     nilIfZeroTime(ec.PlannedEndDate),
		ActualStartDate:    nilIfZeroTime(ec.ActualStartDate),
		ActualEndDate:      nilIfZeroTime(ec.ActualEndDate),
		ImplementationPlan: ec.ImplementationPlan,
		RollbackPlan:       ec.RollbackPlan,
		OutcomeNote:        ec.OutcomeNote,
		AffectedCIs:        affectedCIsToStrings(ec.Edges.AffectedCis),
		RelatedTickets:     ec.RelatedTickets,
		CreatedAt:          ec.CreatedAt,
		UpdatedAt:          ec.UpdatedAt,
	}
}

// assignChangeNumber 生成变更编号（CHG-YYYYMMDD-XXXX，租户内日序列）。
//
// 必须在创建变更的同一事务内调用：旧实现在事务提交之后才补写编号，且失败直接
// return（无日志、无补偿任务），会留下一条没有编号的变更单——列表编号为空白、
// 按编号检索永远命中不到，调用方却收到 200。现在编号写入失败会随事务一起回滚。
func (r *EntRepository) assignChangeNumber(ctx context.Context, client *ent.Client, ec *ent.Change) error {
	if ec == nil || ec.ChangeNumber != "" {
		return nil
	}
	number := fmt.Sprintf("CHG-%s-%04d", time.Now().Format("20060102"), ec.ID)
	if _, err := client.Change.UpdateOneID(ec.ID).SetChangeNumber(number).Save(ctx); err != nil {
		return fmt.Errorf("写入变更编号失败: %w", err)
	}
	ec.ChangeNumber = number
	return nil
}

// hydrateUsers loads all users referenced by the supplied changes in one
// tenant-scoped query. Change currently stores user IDs without Ent edges, so
// this provides the domain associations without introducing N+1 queries.
func (r *EntRepository) hydrateUsers(ctx context.Context, changes []*Change, tenantID int) error {
	userIDs := make(map[int]struct{})
	for _, c := range changes {
		if c == nil {
			continue
		}
		if c.CreatedBy > 0 {
			userIDs[c.CreatedBy] = struct{}{}
		}
		if c.AssigneeID != nil && *c.AssigneeID > 0 {
			userIDs[*c.AssigneeID] = struct{}{}
		}
	}
	if len(userIDs) == 0 {
		return nil
	}

	ids := make([]int, 0, len(userIDs))
	for id := range userIDs {
		ids = append(ids, id)
	}
	users, err := r.client.User.Query().
		Where(entuser.IDIn(ids...), entuser.TenantID(tenantID)).
		All(ctx)
	if err != nil {
		return err
	}

	usersByID := make(map[int]*User, len(users))
	for _, u := range users {
		usersByID[u.ID] = &User{ID: u.ID, Name: u.Name}
	}
	for _, c := range changes {
		if c == nil {
			continue
		}
		c.CreatedByUser = usersByID[c.CreatedBy]
		if c.AssigneeID != nil {
			c.Assignee = usersByID[*c.AssigneeID]
		}
	}
	return nil
}

func (r *EntRepository) Create(ctx context.Context, c *Change) (*Change, error) {
	// 编号与主体行同生共死（见 assignChangeNumber 注释），因此本方法也走事务。
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	rollback := func(cause error) (*Change, error) {
		if rbErr := tx.Rollback(); rbErr != nil {
			return nil, fmt.Errorf("%w; rollback: %v", cause, rbErr)
		}
		return nil, cause
	}

	ec, err := tx.Change.Create().
		SetTitle(c.Title).
		SetDescription(c.Description).
		SetJustification(c.Justification).
		SetType(c.Type).
		SetStatus(change.Status(c.Status)).
		SetPriority(c.Priority).
		SetImpactScope(c.ImpactScope).
		SetRiskLevel(c.RiskLevel).
		SetCreatedBy(c.CreatedBy).
		SetTenantID(c.TenantID).
		SetImplementationPlan(c.ImplementationPlan).
		SetRollbackPlan(c.RollbackPlan).
		SetNillablePlannedStartDate(c.PlannedStartDate).
		SetNillablePlannedEndDate(c.PlannedEndDate).
		SetRelatedTickets(c.RelatedTickets).
		// affected_cis 已由 JSON 字段收敛为 M2M edge（B2）；非数字项无法建关系，跳过。
		AddAffectedCiIDs(parseAffectedCIIDs(c.AffectedCIs)...).
		Save(ctx)
	if err != nil {
		return rollback(err)
	}
	if err := r.assignChangeNumber(ctx, tx.Client(), ec); err != nil {
		return rollback(err)
	}
	if err := tx.Commit(); err != nil {
		return rollback(err)
	}
	result := toDomain(ec)
	if err := r.hydrateUsers(ctx, []*Change{result}, c.TenantID); err != nil {
		return nil, err
	}
	return result, nil
}

// CreateWithWorkflowCommand atomically persists the change and its workflow command.
func (r *EntRepository) CreateWithWorkflowCommand(ctx context.Context, c *Change) (*Change, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	rollback := func(cause error) (*Change, error) {
		if rbErr := tx.Rollback(); rbErr != nil {
			return nil, fmt.Errorf("%w; rollback: %v", cause, rbErr)
		}
		return nil, cause
	}
	ec, err := tx.Change.Create().
		SetTitle(c.Title).SetDescription(c.Description).SetJustification(c.Justification).
		SetType(c.Type).SetStatus(change.Status(c.Status)).SetPriority(c.Priority).SetImpactScope(c.ImpactScope).
		SetRiskLevel(c.RiskLevel).SetCreatedBy(c.CreatedBy).SetTenantID(c.TenantID).
		SetImplementationPlan(c.ImplementationPlan).SetRollbackPlan(c.RollbackPlan).
		SetNillablePlannedStartDate(c.PlannedStartDate).SetNillablePlannedEndDate(c.PlannedEndDate).
		SetRelatedTickets(c.RelatedTickets).
		AddAffectedCiIDs(parseAffectedCIIDs(c.AffectedCIs)...).Save(ctx)
	if err != nil {
		return rollback(err)
	}
	payload := map[string]interface{}{"businessType": "change", "businessId": ec.ID}
	departmentID, err := tx.Department.Query().
		Where(department.TenantIDEQ(c.TenantID), department.DeletedAtIsNil(),
			department.HasUsersWith(entuser.IDEQ(c.CreatedBy), entuser.TenantIDEQ(c.TenantID))).
		OnlyID(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return rollback(err)
	}
	if departmentID > 0 {
		payload[commandbus.ChangeRoutingDepartmentKey] = strconv.Itoa(departmentID)
	}
	_, err = commandbus.EnqueueTx(ctx, tx, commandbus.EnqueueRequest{
		TenantID: c.TenantID, CommandType: commandbus.CommandStartBPMN,
		AggregateType: "change", AggregateID: ec.ID,
		IdempotencyKey: fmt.Sprintf("change:%d:workflow:start", ec.ID),
		Payload:        payload,
	})
	if err != nil {
		return rollback(err)
	}
	if err := r.assignChangeNumber(ctx, tx.Client(), ec); err != nil {
		return rollback(err)
	}
	if err := tx.Commit(); err != nil {
		return rollback(err)
	}
	result := toDomain(ec)
	if err := r.hydrateUsers(ctx, []*Change{result}, c.TenantID); err != nil {
		return nil, err
	}
	return result, nil
}

func (r *EntRepository) Get(ctx context.Context, id int, tenantID int) (*Change, error) {
	ec, err := r.client.Change.Query().
		Where(change.ID(id), change.TenantID(tenantID)).
		WithAffectedCis(). // affected_cis 现为 edge，显式预加载，避免 N+1
		First(ctx)
	if err != nil {
		return nil, err
	}
	result := toDomain(ec)
	if err := r.hydrateUsers(ctx, []*Change{result}, tenantID); err != nil {
		return nil, err
	}
	return result, nil
}

func (r *EntRepository) List(ctx context.Context, tenantID int, page, size int, status, search, riskLevel string, dataScope datascope.DataScope, currentUserID int) ([]*Change, int, error) {
	// DeletedAtIsNil：与 ticket 等域一致的显式软删过滤（纵深防御——全局拦截器
	// database.RegisterSoftDeleteInterceptors 已覆盖，这里显式声明不依赖装配点）。
	q := r.client.Change.Query().Where(change.TenantID(tenantID), change.DeletedAtIsNil())

	if status != "" && status != "全部" {
		q = q.Where(change.StatusEQ(change.Status(status)))
	}
	if riskLevel != "" && riskLevel != "全部" {
		q = q.Where(change.RiskLevel(riskLevel))
	}
	if search != "" {
		q = q.Where(change.Or(
			change.TitleContains(search),
			change.DescriptionContains(search),
		))
	}

	// 行级数据权限（推广自 ticket DataScope 模式，并补 UIQA-06）：
	// OwnedOrAssigned 时强制追加 Or(CreatedByEQ(uid), AssigneeIDEQ(uid), IDIn(审批链中被指定为该 uid 的 change))，
	// 使普通用户能看到自己创建、被分配或需要自己评审的变更单——否则指定评审人能从详情批准，
	// 却在任何变更列表里找不到该单。审批人范围来自 change_approval_chains（按 tenant_id 收窄），
	// 而非已废弃的 change_approvals；即使上层忘记传归属过滤，这里仍会兜底收窄。
	// CurrentUserID<=0 时 fail-closed，返回空集而非全量。
	if dataScope == datascope.DataScopeOwnedOrAssigned {
		if currentUserID <= 0 {
			q = q.Where(change.IDEQ(-1))
		} else {
			preds := []predicate.Change{
				change.CreatedByEQ(currentUserID),
				change.AssigneeIDEQ(currentUserID),
			}
			if r.approvalChains != nil {
				approverIDs, err := r.approvalChains.ChangeIDsByApprover(ctx, tenantID, currentUserID)
				if err != nil {
					return nil, 0, err
				}
				if len(approverIDs) > 0 {
					preds = append(preds, change.IDIn(approverIDs...))
				}
			}
			q = q.Where(change.Or(preds...))
		}
	}

	total, err := q.Count(ctx)
	if err != nil {
		return nil, 0, err
	}

	// created_at 不是唯一列：同一秒创建的变更在页边界归属不确定，用 ID 兜底成全序。
	ecs, err := q.Order(ent.Desc(change.FieldCreatedAt), ent.Asc(change.FieldID)).
		Offset((page - 1) * size).
		Limit(size).
		All(ctx)
	if err != nil {
		return nil, 0, err
	}

	var results []*Change
	for _, ec := range ecs {
		results = append(results, toDomain(ec))
	}
	if err := r.hydrateUsers(ctx, results, tenantID); err != nil {
		return nil, 0, err
	}
	return results, total, nil
}

// UpdateStatusCAS 用单条条件 UPDATE 实现状态推进，把「读状态—校验—写状态」
// 的竞态窗口收敛为一次原子比较交换。状态已被其他请求抢先修改时返回 false。
func (r *EntRepository) UpdateStatusCAS(ctx context.Context, id, tenantID int, expectedStatus, targetStatus string) (bool, error) {
	affected, err := r.client.Change.Update().
		Where(change.IDEQ(id), change.TenantIDEQ(tenantID), change.StatusEQ(change.Status(expectedStatus))).
		SetStatus(change.Status(targetStatus)).
		Save(ctx)
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// SetOutcomeNote 记录实施结果说明（失败原因 / 回滚原因 / 完成说明）。
// 仅在无事务句柄的退化装配（mock/legacy）里由 service 调用；有事务句柄时
// 结果说明与状态推进在同一条 UPDATE 里写入，避免"状态变了但原因丢了"。
func (r *EntRepository) SetOutcomeNote(ctx context.Context, id, tenantID int, note string) error {
	return r.client.Change.Update().
		Where(change.IDEQ(id), change.TenantIDEQ(tenantID)).
		SetOutcomeNote(note).
		Exec(ctx)
}

// UpdateStatusCASWithNote 状态 CAS 与结果说明合成同一条条件 UPDATE（见
// statusNoteUpdater 注释）。note 为空时只推进状态，语义与 UpdateStatusCAS 一致。
func (r *EntRepository) UpdateStatusCASWithNote(ctx context.Context, id, tenantID int, expectedStatus, targetStatus, note string) (bool, error) {
	update := r.client.Change.Update().
		Where(change.IDEQ(id), change.TenantIDEQ(tenantID), change.StatusEQ(change.Status(expectedStatus))).
		SetStatus(change.Status(targetStatus))
	if note != "" {
		update = update.SetOutcomeNote(note)
	}
	affected, err := update.Save(ctx)
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

func (r *EntRepository) Update(ctx context.Context, c *Change) (*Change, error) {
	// 写路径强制租户隔离，避免越权更新跨租户变更。
	// change 已补齐软删字段（见 Delete），读路径由全局拦截器屏蔽软删行；
	// 这里按 ID 定向更新，软删行被拦截器排除后自然表现为「不存在」。
	//
	// StatusEQ 是乐观锁：change schema 没有 version 列，状态即版本号。
	// 调用方（service.UpdateChange）把 c.Status 固定为读取时看到的当前状态，
	// 于是这条 UPDATE 只在本行状态自读取后未变时才命中；若期间被审批推进
	// （TransitionStatus）抢先改掉状态，affected==0，Save 返回 NotFoundError，
	// 由 service 翻译成 409 冲突——而不是用陈旧快照把刚推进的状态静默回退。
	update := r.client.Change.UpdateOneID(c.ID).
		Where(change.TenantIDEQ(c.TenantID), change.StatusEQ(change.Status(c.Status))).
		SetTitle(c.Title).
		SetDescription(c.Description).
		SetJustification(c.Justification).
		SetType(c.Type).
		SetStatus(change.Status(c.Status)).
		SetPriority(c.Priority).
		SetImpactScope(c.ImpactScope).
		SetRiskLevel(c.RiskLevel).
		SetImplementationPlan(c.ImplementationPlan).
		SetRollbackPlan(c.RollbackPlan).
		SetRelatedTickets(c.RelatedTickets).
		ClearAffectedCis()

	// affected_cis 已收敛为 M2M edge：更新语义为全量替换（先清空，再按请求重建）。
	if ids := parseAffectedCIIDs(c.AffectedCIs); len(ids) > 0 {
		update.AddAffectedCiIDs(ids...)
	}

	if c.AssigneeID != nil {
		update.SetAssigneeID(*c.AssigneeID)
	}
	if c.PlannedStartDate != nil {
		update.SetPlannedStartDate(*c.PlannedStartDate)
	}
	if c.PlannedEndDate != nil {
		update.SetPlannedEndDate(*c.PlannedEndDate)
	}
	if c.ActualStartDate != nil {
		update.SetActualStartDate(*c.ActualStartDate)
	}
	if c.ActualEndDate != nil {
		update.SetActualEndDate(*c.ActualEndDate)
	}

	ec, err := update.Save(ctx)
	if err != nil {
		return nil, err
	}
	result := toDomain(ec)
	if err := r.hydrateUsers(ctx, []*Change{result}, c.TenantID); err != nil {
		return nil, err
	}
	return result, nil
}

func (r *EntRepository) Delete(ctx context.Context, id int, tenantID int) error {
	// 软删除：写 deleted_at 而不是物理删。
	//
	// change 此前是全域唯一没有 deleted_at 的业务实体，物理删会让 PIR / 评审
	// 成员 / 回滚步骤 / 审批链成为孤儿（无级联、无清理），已用过的变更编号也
	// 可被复用——审计上「CHG-20261024-0031 被删过一次又重新出现」是硬伤。
	// 读路径由 database.RegisterSoftDeleteInterceptors 统一屏蔽，删除后列表与
	// 详情都不会再出现，语义与其余四个域一致。
	//
	// 幂等说明：重复删除同一条会再次写 deleted_at，但第一次之后该行已被读
	// 拦截器屏蔽，前置校验（见 service）会先命中「不存在」，不会二次生效。
	affected, err := r.client.Change.Update().
		Where(change.ID(id), change.TenantID(tenantID)).
		SetDeletedAt(time.Now()).
		Save(ctx)
	if err != nil {
		return err
	}
	if affected != 1 {
		return common.NewNotFoundError("变更单")
	}
	return nil
}

func (r *EntRepository) GetStats(ctx context.Context, tenantID int) (*Stats, error) {
	if r.stats == nil {
		return nil, fmt.Errorf("change stats repository not initialised")
	}
	return r.stats.GetStats(ctx, tenantID)
}

// Approval Records —— 已封装到 changeApprovalRecordRepository
func (r *EntRepository) CreateApprovalRecord(ctx context.Context, rec *ApprovalRecord) (*ApprovalRecord, error) {
	if r.approvalRecords == nil {
		return nil, fmt.Errorf("change approval record repository not initialised")
	}
	return r.approvalRecords.Create(ctx, rec)
}

func (r *EntRepository) SubmitForApproval(
	ctx context.Context,
	changeID, tenantID int,
	plan []ApprovalLevelPlan,
	comment string,
) error {
	return r.SubmitForApprovalWithWorkflow(ctx, changeID, tenantID, plan, comment, nil)
}

// SubmitApprovalRecordTx 把"写 change_approvals + CAS 推进 draft→pending"原子化在同一
// *sql.Tx 中，避免出现"有审批记录但状态未推进"或"状态推进但没有审批记录"的部分失败。
//
// 仓储内部开闭事务（使用 EntRepository.db），无需 service 传入 *sql.DB。
// 返回 rec 为本事务写入的审批记录（已回填 ID/CreatedAt），promoted 表示本轮
// 是否把变更从 draft 推进到 pending。
func (r *EntRepository) SubmitApprovalRecordTx(
	ctx context.Context,
	changeID, tenantID, approverID int,
	comment string,
	now time.Time,
) (*ApprovalRecord, bool, error) {
	if r.db == nil {
		return nil, false, fmt.Errorf("change approval transaction database is unavailable")
	}
	if r.approvalRecords == nil {
		return nil, false, fmt.Errorf("change approval record repository not initialised")
	}
	if r.statusTx == nil {
		return nil, false, fmt.Errorf("change status tx repository not initialised")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("begin SubmitApprovalRecordTx: %w", err)
	}
	defer tx.Rollback()

	// 1) 写审批记录（pending）并 RETURNING 回填 ID/CreatedAt；
	//    service 层直接复用 rec 返回前端，不再二次 CreateApprovalRecord。
	rec, err := r.approvalRecords.CreateReturningTx(ctx, tx, changeID, tenantID, approverID, comment, now)
	if err != nil {
		return nil, false, fmt.Errorf("write change approval record: %w", err)
	}

	// 2) 若变更仍处于 draft 则推进到 pending；否则保持当前状态不变。
	// PromoteDraftToPending 内部走条件 UPDATE，未匹配时返回 false（非错误）。
	promoted, err := r.statusTx.PromoteDraftToPending(ctx, tx, changeID, tenantID, now)
	if err != nil {
		return nil, false, fmt.Errorf("promote change draft to pending: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("commit SubmitApprovalRecordTx: %w", err)
	}
	return rec, promoted, nil
}

// SubmitForApprovalWithWorkflow 在同一底层数据库事务内推进 BPMN 并提交变更审批。
// workflow 收到的 Ent client 绑定到当前 sql.Tx，禁止在回调内自行提交事务。
//
// 拆解：变更状态推进 + 审批记录/审批链插入 + 通知 outbox 都委托到对应 repository，
// 事务边界仍由本函数独占管理（*sql.Tx），repository 只负责"对表做正确的事"。
func (r *EntRepository) SubmitForApprovalWithWorkflow(
	ctx context.Context,
	changeID, tenantID int,
	plan []ApprovalLevelPlan,
	comment string,
	workflow func(*ent.Client) error,
) error {
	if r.db == nil {
		return fmt.Errorf("change approval transaction database is unavailable")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if workflow != nil {
		dialectName, err := sqlDialect(r.db)
		if err != nil {
			return err
		}
		// 绑定已有 *sql.Tx 时必须用 nopTx 语义（对齐 ent/tx.go 的 txDriver）：
		// ent builder 的 sqlgraph.UpdateNode 会调用 drv.Tx()，若直接把 *sql.Tx
		// 塞进 entsql.Conn{ExecQuerier}，Driver.DB() 的 *sql.DB 类型断言会 panic
		// （interface conversion: sql.ExecQuerier is *sql.Tx, not *sql.DB）。
		// 包装后 Tx() 返回 nop 事务：Commit/Rollback 均为空操作，事务生命周期
		// 仍由本函数的 tx/defer tx.Rollback() 独占管理。
		txClient := ent.NewClient(ent.Driver(&nopTxDriver{
			drv: entsql.NewDriver(dialectName, entsql.Conn{ExecQuerier: tx}),
		}))
		if err := workflow(txClient); err != nil {
			return fmt.Errorf("advance BPMN workflow: %w", err)
		}
	}

	// 1) 把变更推进到 pending。条件 UPDATE 保证幂等：
	//    只有 status='draft' 时才能推进，避免覆盖别人已经提交/批准的状态。
	if r.statusTx == nil {
		return fmt.Errorf("change status tx repository not initialised")
	}
	promoted, err := r.statusTx.PromoteDraftToPending(ctx, tx, changeID, tenantID, time.Now())
	if err != nil {
		return err
	}
	if !promoted {
		return fmt.Errorf("change is not an editable draft")
	}

	// 2) 写审批链（按 (level, approver) 维度展开，用于 quorum 求值与前端时间线），
	// 并发送 in_app 通知 outbox。审批记录由 BPMN bridge 写入 ProcessApprovalDecision，
	// 不再写入 legacy change_approvals 表。
	now := time.Now()
	for _, lvl := range plan {
		seen := make(map[int]struct{}, len(lvl.ApproverIDs))
		for _, approverID := range lvl.ApproverIDs {
			if _, ok := seen[approverID]; ok {
				continue
			}
			seen[approverID] = struct{}{}

			if r.approvalChains == nil {
				return fmt.Errorf("change approval chain repository not initialised")
			}
			if err := r.approvalChains.InsertTx(ctx, tx,
				changeID, tenantID, lvl.Level, approverID, "approver",
				lvl.Required, lvl.ApprovalType, lvl.Threshold, now,
			); err != nil {
				return err
			}

			content := fmt.Sprintf("【变更审批】变更 #%d 等待您的审批（第 %d 级）", changeID, lvl.Level)
			occurrenceKey := fmt.Sprintf("change_approval_required:%d:%d:%d:%d", tenantID, changeID, lvl.Level, approverID)
			digest := sha256.Sum256([]byte(fmt.Sprintf("%d|change|%d|%d|%s|in_app|%s", tenantID, changeID, approverID, "change_approval_required", occurrenceKey)))
			if err := commandbus.EnqueueSQLTx(ctx, tx, commandbus.EnqueueRequest{
				TenantID: tenantID, CommandType: commandbus.CommandDeliverNotification,
				AggregateType: "change", AggregateID: changeID,
				IdempotencyKey: "notification:" + hex.EncodeToString(digest[:16]),
				Payload: map[string]interface{}{
					"resourceType": "change", "resourceId": changeID, "recipientId": approverID,
					"type": "change_approval_required", "channel": "in_app", "content": content,
				},
			}); err != nil {
				return fmt.Errorf("enqueue change approval notification: %w", err)
			}
		}
	}
	return tx.Commit()
}

func sqlDialect(db *sql.DB) (string, error) {
	driverType := fmt.Sprintf("%T", db.Driver())
	switch {
	case strings.Contains(driverType, "sqlite3"):
		return "sqlite3", nil
	case strings.Contains(driverType, "pq") || strings.Contains(driverType, "pgx"):
		return "postgres", nil
	default:
		return "", fmt.Errorf("unsupported database driver %s", driverType)
	}
}

// nopTxDriver 让绑定到 *sql.Tx 的 ent client 在事务内安全执行：
// Tx() 返回自身的 nop 包装（Commit/Rollback 无操作），与 ent 生成代码
// ent/tx.go 中 txDriver 的语义一致。真实的提交/回滚由外层事务管理者执行。
type nopTxDriver struct {
	drv *entsql.Driver
}

func (d *nopTxDriver) Exec(ctx context.Context, query string, args, v any) error {
	return d.drv.Exec(ctx, query, args, v)
}

func (d *nopTxDriver) Query(ctx context.Context, query string, args, v any) error {
	return d.drv.Query(ctx, query, args, v)
}

func (d *nopTxDriver) Tx(context.Context) (dialect.Tx, error) {
	return dialect.NopTx(d), nil
}

func (d *nopTxDriver) Close() error { return nil }

func (d *nopTxDriver) Dialect() string { return d.drv.Dialect() }

func (r *EntRepository) GetApprovalHistory(ctx context.Context, changeID int, tenantID int) ([]*ApprovalRecord, error) {
	if r.approvalRecords == nil {
		return nil, fmt.Errorf("change approval record repository not initialised")
	}
	if r.approvalChains == nil {
		return nil, fmt.Errorf("change approval chain repository not initialised")
	}
	records, err := r.approvalRecords.ListByChange(ctx, changeID, tenantID)
	if err != nil {
		return nil, err
	}
	levelsByApprover, err := r.approvalChains.LevelsByApprover(ctx, changeID, tenantID)
	if err != nil {
		return nil, err
	}
	for _, rec := range records {
		rec.Levels = levelsByApprover[rec.ApproverID]
	}
	return records, nil
}

// Approval Chain —— 已封装到 changeApprovalChainRepository
func (r *EntRepository) GetApprovalChain(ctx context.Context, changeID int, tenantID int) ([]*ApprovalChain, error) {
	if r.approvalChains == nil {
		return nil, fmt.Errorf("change approval chain repository not initialised")
	}
	return r.approvalChains.ListByChange(ctx, changeID, tenantID)
}

// GetApprovalChainTx 是 GetApprovalChain 的事务内版本：读审批链复用调用方的
// WorkflowTx 原生句柄，不再从连接池借第二条连接。
//
// 为什么必须有它：TransitionStatus 在开启 WorkflowTx 之后仍要读审批链（审批人
// 校验 + 会签求值两处）。走 GetApprovalChain 会二次借连接——池容量=1 时请求
// 静默挂死（无超时、无错误），池容量>1 时并发把池占满，且读到的是事务外快照。
func (r *EntRepository) GetApprovalChainTx(ctx context.Context, tx *WorkflowTx, changeID int, tenantID int) ([]*ApprovalChain, error) {
	if r.approvalChains == nil {
		return nil, fmt.Errorf("change approval chain repository not initialised")
	}
	if rawTx := tx.RawTx(); rawTx != nil {
		return r.approvalChains.ListByChangeTx(ctx, rawTx, changeID, tenantID)
	}
	// 纯 ent 事务（mock/legacy 装配）没有原生句柄，退回池路径：
	// 那里不存在"事务占着唯一连接"的前提，语义与改造前一致。
	return r.approvalChains.ListByChange(ctx, changeID, tenantID)
}

// ListRollbackStepsTx 是 ListRollbackSteps 的事务内版本：复用调用方的原生
// 事务句柄，不再二次借连接（rolled_back 是终态流转，校验发生在事务内）。
func (r *EntRepository) ListRollbackStepsTx(ctx context.Context, tx *WorkflowTx, changeID int, tenantID int) ([]*RollbackStep, error) {
	if r.rollbackSteps == nil {
		return nil, fmt.Errorf("change rollback step repository not initialised")
	}
	if rawTx := tx.RawTx(); rawTx != nil {
		return r.rollbackSteps.ListByChangeTx(ctx, rawTx, changeID, tenantID)
	}
	return r.rollbackSteps.ListByChange(ctx, changeID, tenantID)
}

func (r *EntRepository) DeleteApprovalChain(ctx context.Context, changeID int, tenantID int) error {
	if r.approvalChains == nil {
		return fmt.Errorf("change approval chain repository not initialised")
	}
	return r.approvalChains.DeleteByChange(ctx, changeID, tenantID)
}

func (r *EntRepository) ReplaceApprovalChain(
	ctx context.Context,
	changeID, tenantID int,
	chain []*ApprovalChain,
) error {
	if r.approvalChains == nil {
		return fmt.Errorf("change approval chain repository not initialised")
	}
	return r.approvalChains.Replace(ctx, changeID, tenantID, chain)
}

// Risk Assessment —— 已封装到 changeRiskAssessmentRepository
func (r *EntRepository) CreateRiskAssessment(ctx context.Context, ra *RiskAssessment) (*RiskAssessment, error) {
	if r.riskAssessments == nil {
		return nil, fmt.Errorf("change risk assessment repository not initialised")
	}
	return r.riskAssessments.Create(ctx, ra)
}

func (r *EntRepository) GetRiskAssessment(ctx context.Context, changeID int, tenantID int) (*RiskAssessment, error) {
	if r.riskAssessments == nil {
		return nil, fmt.Errorf("change risk assessment repository not initialised")
	}
	return r.riskAssessments.GetByChange(ctx, changeID, tenantID)
}

func (r *EntRepository) UpdateRiskAssessment(ctx context.Context, ra *RiskAssessment) (*RiskAssessment, error) {
	if r.riskAssessments == nil {
		return nil, fmt.Errorf("change risk assessment repository not initialised")
	}
	return r.riskAssessments.Update(ctx, ra)
}

// ValidateApproverBelongsToTenant validates that an approver belongs to the specified tenant
func (r *EntRepository) ValidateApproverBelongsToTenant(ctx context.Context, approverID, tenantID int) (bool, error) {
	exists, err := r.client.User.Query().
		Where(entuser.ID(approverID), entuser.TenantID(tenantID)).
		Exist(ctx)
	if err != nil {
		return false, err
	}
	return exists, nil
}

// ListEligibleApprovers 返回租户内持有指定权限码、且处于可用状态的用户 ID。
//
// 用途：变更提交在「无激活审批链 + 调用方未指定审批人」时需要一个默认审批人。
// 旧实现直接回落到创建人，等于允许自审自己的变更；这里改为从具备审批权限的
// 活跃用户里挑，并允许调用方排除指定用户（通常是创建人）。
//
// 权限判定覆盖三条授权路径：
//   - super_admin 旁路：该角色在 RBAC 里硬编码直通（middleware/rbac.go:717），
//     且**不落 role_permissions 表**，因此必须显式放行，否则单 admin 租户永远
//     找不到审批人、变更无法提交；
//   - 主角色：users.role → roles.code → role_permissions → permissions.code
//   - 多角色：user_roles → roles.code → role_permissions → permissions.code
//
// 主角色与多角色是两次独立查询而不是一条 OR：user_roles 是迁移建的裸关联表
// （无 ent schema），在只跑 ent schema 的测试库里并不存在，OR 会让整条查询
// 一起失败。多角色查询失败时只记日志并退回主角色结果，不影响提交。
func (r *EntRepository) ListEligibleApprovers(ctx context.Context, tenantID int, permissionCode string, excludeUserID int) ([]int, error) {
	if r.db == nil {
		return nil, fmt.Errorf("change repository raw database handle not initialised")
	}
	primary, err := r.queryApproversByPrimaryRole(ctx, tenantID, permissionCode, excludeUserID)
	if err != nil {
		return nil, err
	}
	seen := make(map[int]bool, len(primary))
	for _, id := range primary {
		seen[id] = true
	}

	extra, err := r.queryApproversByExtraRoles(ctx, tenantID, permissionCode, excludeUserID)
	if err != nil {
		// user_roles 缺失或查询失败：主角色结果仍然可用。
		return primary, nil
	}
	for _, id := range extra {
		if !seen[id] {
			seen[id] = true
			primary = append(primary, id)
		}
	}
	return primary, nil
}

func (r *EntRepository) queryApproversByPrimaryRole(ctx context.Context, tenantID int, permissionCode string, excludeUserID int) ([]int, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT u.id
		FROM users u
		JOIN roles r ON r.code = u.role AND r.tenant_id = u.tenant_id
		JOIN role_permissions rp ON rp.role_id = r.id AND rp.tenant_id = u.tenant_id
		JOIN permissions p ON p.id = rp.permission_id AND p.tenant_id = u.tenant_id
		WHERE u.tenant_id = $1
		  AND u.active = true
		  AND u.deleted_at IS NULL
		  AND p.code = $2
		  AND ($3 <= 0 OR u.id <> $3)
		ORDER BY u.id
	`, tenantID, permissionCode, excludeUserID)
	if err != nil {
		return nil, fmt.Errorf("query change approvers by primary role failed: %w", err)
	}
	ids, err := scanApproverIDs(rows)
	if err != nil {
		return nil, err
	}

	// super_admin 走 RBAC 硬编码直通，其权限码不在 role_permissions 里，
	// 必须单独放行（否则单 admin 租户变更永远无法提交）。
	superAdmins, err := r.querySuperAdmins(ctx, tenantID, excludeUserID)
	if err != nil {
		return nil, err
	}
	return append(ids, superAdmins...), nil
}

func (r *EntRepository) querySuperAdmins(ctx context.Context, tenantID int, excludeUserID int) ([]int, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT u.id
		FROM users u
		WHERE u.tenant_id = $1
		  AND u.role = $2
		  AND u.active = true
		  AND u.deleted_at IS NULL
		  AND ($3 <= 0 OR u.id <> $3)
		ORDER BY u.id
	`, tenantID, domainrole.SuperAdmin, excludeUserID)
	if err != nil {
		return nil, fmt.Errorf("query super admin approvers failed: %w", err)
	}
	return scanApproverIDs(rows)
}

func (r *EntRepository) queryApproversByExtraRoles(ctx context.Context, tenantID int, permissionCode string, excludeUserID int) ([]int, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT u.id
		FROM users u
		JOIN user_roles ur ON ur.user_id = u.id
		JOIN roles r ON r.id = ur.role_id AND r.tenant_id = u.tenant_id
		JOIN role_permissions rp ON rp.role_id = r.id AND rp.tenant_id = u.tenant_id
		JOIN permissions p ON p.id = rp.permission_id AND p.tenant_id = u.tenant_id
		WHERE u.tenant_id = $1
		  AND u.active = true
		  AND u.deleted_at IS NULL
		  AND p.code = $2
		  AND ($3 <= 0 OR u.id <> $3)
		ORDER BY u.id
	`, tenantID, permissionCode, excludeUserID)
	if err != nil {
		return nil, fmt.Errorf("query change approvers by extra roles failed: %w", err)
	}
	return scanApproverIDs(rows)
}

func scanApproverIDs(rows *sql.Rows) ([]int, error) {
	defer rows.Close()
	out := make([]int, 0, 4)
	for rows.Next() {
		var id int
		if scanErr := rows.Scan(&id); scanErr != nil {
			return nil, fmt.Errorf("scan eligible change approver failed: %w", scanErr)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate eligible change approvers failed: %w", err)
	}
	return out, nil
}

// ListByDateRange retrieves changes within a date range
func (r *EntRepository) ListByDateRange(ctx context.Context, tenantID int, startDate, endDate, status string) ([]*Change, error) {
	// Parse date range
	start, err1 := time.Parse("2006-01-02", startDate)
	end, err2 := time.Parse("2006-01-02", endDate)
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("invalid date format")
	}
	end = end.Add(24*time.Hour - time.Second) // End of day

	query := r.client.Change.Query().
		Where(
			change.TenantIDEQ(tenantID),
			change.PlannedStartDateLTE(end),
			change.PlannedEndDateGTE(start),
		)

	if status != "" {
		query = query.Where(change.StatusEQ(change.Status(status)))
	}

	ecs, err := query.All(ctx)
	if err != nil {
		return nil, err
	}

	result := make([]*Change, 0, len(ecs))
	for _, ec := range ecs {
		result = append(result, toDomain(ec))
	}
	return result, nil
}

// FindOverlappingScheduled 查询与给定时间窗重叠且处于活跃状态（未终态）的
// 其他变更，用于提交/排期前的窗口冲突检查。
//
// 重叠语义（半开区间相交）：existing.start < windowEnd && existing.end > windowStart。
// 状态过滤：draft（无排期约束）与终态/失败（窗口已释放）不参与冲突。
// 排除自身（excludeChangeID<=0 时不排除）。
func (r *EntRepository) FindOverlappingScheduled(ctx context.Context, tenantID int, excludeChangeID int, windowStart, windowEnd time.Time) ([]*Change, error) {
	query := r.client.Change.Query().
		Where(
			change.TenantIDEQ(tenantID),
			change.PlannedStartDateNotNil(),
			change.PlannedEndDateNotNil(),
			change.PlannedStartDateLT(windowEnd),
			change.PlannedEndDateGT(windowStart),
			change.StatusIn(
				"pending",
				"approved",
				"scheduled",
				"in_progress",
			),
		)
	if excludeChangeID > 0 {
		query = query.Where(change.IDNEQ(excludeChangeID))
	}

	ecs, err := query.All(ctx)
	if err != nil {
		return nil, err
	}

	result := make([]*Change, 0, len(ecs))
	for _, ec := range ecs {
		result = append(result, toDomain(ec))
	}
	return result, nil
}

// ---------------- 回滚清单 ----------------

func (r *EntRepository) ListRollbackSteps(ctx context.Context, changeID, tenantID int) ([]*RollbackStep, error) {
	if r.rollbackSteps == nil {
		return nil, fmt.Errorf("change rollback step repository not initialised")
	}
	return r.rollbackSteps.ListByChange(ctx, changeID, tenantID)
}

func (r *EntRepository) ReplaceRollbackSteps(ctx context.Context, changeID, tenantID int, steps []*RollbackStep) error {
	if r.rollbackSteps == nil {
		return fmt.Errorf("change rollback step repository not initialised")
	}
	return r.rollbackSteps.Replace(ctx, changeID, tenantID, steps)
}

func (r *EntRepository) ResolveRollbackStep(ctx context.Context, stepID, changeID, tenantID, actorID int, status, note string, now time.Time) (bool, error) {
	if r.rollbackSteps == nil {
		return false, fmt.Errorf("change rollback step repository not initialised")
	}
	return r.rollbackSteps.Resolve(ctx, stepID, changeID, tenantID, actorID, status, note, now)
}
