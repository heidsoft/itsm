package ticket

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/database"
	"itsm-backend/ent"
	"itsm-backend/ent/predicate"
	"itsm-backend/ent/slastate"
	"itsm-backend/ent/ticket"
	"itsm-backend/internal/datascope"
	"itsm-backend/repository/base"

	"go.uber.org/zap"
)

// SequenceProvider 工单号生成接口（避免循环依赖）
type SequenceProvider interface {
	GetNextSequenceWithExpiry(ctx context.Context, key string, expiredAt time.Time) (int64, error)
}

// sequenceServiceAdapter SequenceService 适配器
type sequenceServiceAdapter struct {
	logger *zap.SugaredLogger
	client *ent.Client
}

// NewSequenceServiceAdapter 创建适配器
func NewSequenceServiceAdapter(logger *zap.SugaredLogger, client *ent.Client) *sequenceServiceAdapter {
	return &sequenceServiceAdapter{logger: logger, client: client}
}

// EntRepository Ent 实现的工单仓储
type EntRepository struct {
	*base.EntRepository
	logger          *zap.SugaredLogger
	sequenceService SequenceProvider
	rawDB           *sql.DB // for transactional SELECT FOR UPDATE
	numberRepo      *ticketNumberRepository
}

// NewEntRepository 创建 Ent 工单仓储
func NewEntRepository(client *ent.Client, logger *zap.SugaredLogger) *EntRepository {
	return &EntRepository{
		EntRepository: base.NewEntRepository(client),
		logger:        logger,
	}
}

// SetSequenceService 设置序列服务（用于 Redis 工单号生成）
func (r *EntRepository) SetSequenceService(seqSvc SequenceProvider) {
	// A typed nil pointer stored in an interface is not equal to nil. Redis
	// initialization returns (*SequenceService)(nil) when unavailable; without
	// this guard the repository attempts to call it and panics instead of using
	// the database sequence fallback.
	if seqSvc == nil || (reflect.ValueOf(seqSvc).Kind() == reflect.Ptr && reflect.ValueOf(seqSvc).IsNil()) {
		r.sequenceService = nil
		return
	}
	r.sequenceService = seqSvc
}

// SetRawDB 设置原生数据库连接（用于事务性编号生成）
func (r *EntRepository) SetRawDB(db *sql.DB) {
	r.rawDB = db
	r.numberRepo = newTicketNumberRepository(db)
}

// Create 创建工单
func (r *EntRepository) Create(ctx context.Context, params *CreateParams, tenantID int) (*Ticket, error) {
	for attempt := 0; attempt < 3; attempt++ {
		ticketNumber, err := r.GenerateTicketNumber(ctx, tenantID)
		if err != nil {
			return nil, fmt.Errorf("generate ticket number: %w", err)
		}

		builder := r.Client().Ticket.Create().
			SetTitle(params.Title).
			SetDescription(params.Description).
			SetType(string(params.Type)).
			SetPriority(string(params.Priority)).
			SetTicketNumber(ticketNumber).
			SetRequesterID(params.RequesterID).
			SetTenantID(tenantID).
			SetStatus(string(StatusNew))
		if params.FormFields == nil {
			params.FormFields = map[string]interface{}{}
		}
		builder.SetFormFields(params.FormFields)
		if params.TicketTypeID != nil {
			builder.SetTicketTypeID(*params.TicketTypeID)
		}
		if params.TicketTypeCode != "" {
			builder.SetTicketTypeCodeSnapshot(params.TicketTypeCode)
		}
		if params.TicketTypeName != "" {
			builder.SetTicketTypeNameSnapshot(params.TicketTypeName)
		}

		if params.AssigneeID != nil {
			builder.SetAssigneeID(*params.AssigneeID)
		}
		if params.CategoryID != nil {
			builder.SetCategoryID(*params.CategoryID)
		}
		if params.TemplateID != nil {
			builder.SetTemplateID(*params.TemplateID)
		}
		if params.ParentTicketID != nil {
			builder.SetParentTicketID(*params.ParentTicketID)
		}
		if len(params.TagIDs) > 0 {
			builder.AddTagIDs(params.TagIDs...)
		}

		entity, err := builder.Save(ctx)
		if err == nil {
			return toDomainModel(entity), nil
		}

		if ent.IsConstraintError(err) || strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "23505") {
			r.logger.Warnw("ticket number collision detected during create, retrying",
				"ticket_number", ticketNumber,
				"tenant_id", tenantID,
				"attempt", attempt+1,
				"error", err)
			continue
		}

		return nil, fmt.Errorf("create ticket: %w", err)
	}

	return nil, fmt.Errorf("create ticket: ticket number collision persisted after retries")
}

// ErrTicketNumberConflict 工单号撞上 tickets 表唯一索引。
//
// 这不是「重试一次就好」的软错误。PostgreSQL 遇到唯一约束冲突会把**整条事务**标记为
// aborted(SQLSTATE 25P02)，此后该事务内的任何语句——包括 COMMIT——都会失败。
// 因此在本事务内捕获冲突后再 INSERT 一次必然失败，还会把同事务内的通知入箱等写入
// 连坐回滚（历史上这正是 CreateWithTx 复制 Create 的重试循环引入的缺陷）。
//
// 正确处置：调用方 rollback 后**重开事务**，用新工单号重试。
var ErrTicketNumberConflict = errors.New("ticket number conflict")

// CreateWithTx 在调用方提供的 *ent.Tx 内创建工单；与 Create 逻辑一致但不管理 tx 生命周期，
// 因此 ticket INSERT 与 operational_command 写入同生同死。
//
// 与 Create 的关键差异：**不做撞号重试**。Create 每次重试都是无事务上下文的独立语句，
// 撞 23505 只影响那一条；而本函数在调用方事务内，撞约束即 aborted，重试毫无意义。
// 撞号时返回 ErrTicketNumberConflict，由调用方回滚并重开事务。
//
// 推荐调用方通过 params.TicketNumber 在事务外预生成号码（同时避免事务内 Redis 往返）。
// GenerateTicketNumber 走 Redis 路径，不依赖数据库 tx——但生成的号撞上 DB 唯一索引时，
// 脏的仍然是 DB 事务。
func (r *EntRepository) CreateWithTx(ctx context.Context, tx *ent.Tx, params *CreateParams, tenantID int) (*Ticket, error) {
	if tx == nil {
		return nil, fmt.Errorf("CreateWithTx requires non-nil tx")
	}
	{
		ticketNumber := params.TicketNumber
		if ticketNumber == "" {
			var err error
			ticketNumber, err = r.GenerateTicketNumber(ctx, tenantID)
			if err != nil {
				return nil, fmt.Errorf("generate ticket number: %w", err)
			}
		}

		builder := tx.Ticket.Create().
			SetTitle(params.Title).
			SetDescription(params.Description).
			SetType(string(params.Type)).
			SetPriority(string(params.Priority)).
			SetTicketNumber(ticketNumber).
			SetRequesterID(params.RequesterID).
			SetTenantID(tenantID).
			SetStatus(string(StatusNew))
		if params.FormFields == nil {
			params.FormFields = map[string]interface{}{}
		}
		builder.SetFormFields(params.FormFields)
		if params.TicketTypeID != nil {
			builder.SetTicketTypeID(*params.TicketTypeID)
		}
		if params.TicketTypeCode != "" {
			builder.SetTicketTypeCodeSnapshot(params.TicketTypeCode)
		}
		if params.TicketTypeName != "" {
			builder.SetTicketTypeNameSnapshot(params.TicketTypeName)
		}

		if params.AssigneeID != nil {
			builder.SetAssigneeID(*params.AssigneeID)
		}
		if params.CategoryID != nil {
			builder.SetCategoryID(*params.CategoryID)
		}
		if params.TemplateID != nil {
			builder.SetTemplateID(*params.TemplateID)
		}
		if params.ParentTicketID != nil {
			builder.SetParentTicketID(*params.ParentTicketID)
		}
		if len(params.TagIDs) > 0 {
			builder.AddTagIDs(params.TagIDs...)
		}

		entity, err := builder.Save(ctx)
		if err == nil {
			return toDomainModel(entity), nil
		}

		if ent.IsConstraintError(err) || strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "23505") {
			r.logger.Warnw("ticket number conflict inside caller transaction; caller must rollback and retry",
				"ticket_number", ticketNumber,
				"tenant_id", tenantID,
				"pre_generated", params.TicketNumber != "",
				"error", err)
			return nil, fmt.Errorf("%w: %s", ErrTicketNumberConflict, ticketNumber)
		}

		return nil, fmt.Errorf("create ticket (tx): %w", err)
	}
}

// GetByID 根据 ID 获取工单
func (r *EntRepository) GetByID(ctx context.Context, id int, tenantID int) (*Ticket, error) {
	entity, err := r.Client().Ticket.Query().
		Where(
			ticket.ID(id),
			ticket.TenantID(tenantID),
			ticket.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("ticket not found: %w", err)
		}
		return nil, fmt.Errorf("get ticket: %w", err)
	}

	return toDomainModel(entity), nil
}

// GetByNumber 根据工单编号获取工单
func (r *EntRepository) GetByNumber(ctx context.Context, ticketNumber string, tenantID int) (*Ticket, error) {
	entity, err := r.Client().Ticket.Query().
		Where(
			ticket.TicketNumber(ticketNumber),
			ticket.TenantID(tenantID),
			ticket.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("ticket not found: %w", err)
		}
		return nil, fmt.Errorf("get ticket by number: %w", err)
	}

	return toDomainModel(entity), nil
}

// Update 更新工单
func (r *EntRepository) Update(ctx context.Context, id int, params *UpdateParams, tenantID int) (*Ticket, error) {
	// 先获取当前工单（包含版本号）
	current, err := r.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}

	// 乐观锁检查：冲突必须以类型化 VersionConflictError 上抛，
	// handler/classifyError 依赖它映射为 409(4090)，裸字符串会掉进 500 兜底。
	if current.Version != params.Version {
		return nil, common.NewVersionConflictError("工单", id, params.Version, current.Version)
	}

	// 事务层统一锁定工单关联的流程实例并校验挂起：所有 handlers/ticket 的
	// 生命周期写（resolve / close / PUT status / PUT /:id / 分配 / 升级 …
	// 经本方法或 UpdateWithTxHook 收敛）共用这一处，避免逐个 handler 打补丁。
	// 锁顺序恒为「流程实例行 → 工单行」，与 SuspendProcess / 终止器一致，不成环。
	// 引擎自身回写（txClient.Ticket.UpdateOneID）与 SLA 监控（sla_states）不经过
	// 本方法，因此不会被误拦。
	tx, err := r.Client().Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin ticket update transaction: %w", err)
	}
	defer tx.Rollback()
	if err := LockTicketProcessTx(ctx, tx.Client(), tenantID, id); err != nil {
		return nil, err
	}

	builder := tx.Client().Ticket.UpdateOneID(id).
		Where(ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil(), ticket.VersionEQ(params.Version)).
		SetVersion(current.Version + 1) // 版本号递增

	if params.Title != nil {
		builder.SetTitle(*params.Title)
	}
	if params.Description != nil {
		builder.SetDescription(*params.Description)
	}
	if params.Status != nil {
		builder.SetStatus(string(*params.Status))
		switch *params.Status {
		case StatusResolved:
			builder.SetResolvedAt(time.Now()).ClearClosedAt()
		case StatusClosed:
			builder.SetClosedAt(time.Now())
		case StatusNew, StatusOpen, StatusInProgress, StatusPending:
			builder.ClearResolvedAt().ClearClosedAt()
		}
	}
	if params.Type != nil {
		builder.SetType(string(*params.Type))
	}
	if params.Priority != nil {
		builder.SetPriority(string(*params.Priority))
	}
	if params.AssigneeID != nil {
		builder.SetAssigneeID(*params.AssigneeID)
	}
	if params.CategoryID != nil {
		if *params.CategoryID == 0 {
			builder.ClearCategoryID()
		} else {
			builder.SetCategoryID(*params.CategoryID)
		}
	}
	if params.ReplaceTags {
		builder.ClearTags()
		if len(params.TagIDs) > 0 {
			builder.AddTagIDs(params.TagIDs...)
		}
	}
	if params.Resolution != nil {
		builder.SetResolution(*params.Resolution)
	}
	if params.FormFields != nil {
		builder.SetFormFields(*params.FormFields)
	}

	entity, err := builder.Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			// 条件更新 predicate 未命中：大概率是并发下版本已被推进（小概率是并发软删）。
			// 重读区分两者：仍存在且满足租户过滤 → 类型化版本冲突(409)；
			// 已消失/软删 → 归一为 "ticket not found"，让 handler 映射 404，
			// 不允许以裸字符串落进 500 兜底。
			latest, lerr := tx.Client().Ticket.Query().
				Where(ticket.IDEQ(id), ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil()).
				Only(ctx)
			if lerr == nil {
				return nil, common.NewVersionConflictError("工单", id, params.Version, latest.Version)
			}
			return nil, fmt.Errorf("ticket not found: %w", lerr)
		}
		return nil, fmt.Errorf("update ticket: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit ticket update: %w", err)
	}
	return toDomainModel(entity), nil
}

// UpdateWithTxHook applies the same optimistic-lock semantics as Update and
// invokes hook before commit so domain outbox commands cannot be lost between
// the business update and command persistence.
func (r *EntRepository) UpdateWithTxHook(ctx context.Context, id int, params *UpdateParams, tenantID int, hook func(*ent.Tx, *Ticket) error) (*Ticket, error) {
	tx, err := r.Client().Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin ticket update transaction: %w", err)
	}
	defer tx.Rollback()

	// 与 Update 同一处事务层守卫：先锁流程实例行再写工单行，挂起时整事务回滚，
	// hook（SLA 收口 / 流程终止 / 流转记录）绝不会在挂起态下执行。
	if err := LockTicketProcessTx(ctx, tx.Client(), tenantID, id); err != nil {
		return nil, err
	}

	currentEntity, err := tx.Ticket.Query().Where(ticket.IDEQ(id), ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil()).Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("get ticket for update: %w", err)
	}
	if currentEntity.Version != params.Version {
		return nil, common.NewVersionConflictError("工单", id, params.Version, currentEntity.Version)
	}
	builder := tx.Ticket.UpdateOneID(id).
		Where(ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil(), ticket.VersionEQ(params.Version)).
		SetVersion(currentEntity.Version + 1)
	if params.Title != nil {
		builder.SetTitle(*params.Title)
	}
	if params.Description != nil {
		builder.SetDescription(*params.Description)
	}
	if params.Status != nil {
		builder.SetStatus(string(*params.Status))
		switch *params.Status {
		case StatusResolved:
			builder.SetResolvedAt(time.Now()).ClearClosedAt()
		case StatusClosed:
			builder.SetClosedAt(time.Now())
		case StatusNew, StatusOpen, StatusInProgress, StatusPending:
			builder.ClearResolvedAt().ClearClosedAt()
		}
	}
	if params.Type != nil {
		builder.SetType(string(*params.Type))
	}
	if params.Priority != nil {
		builder.SetPriority(string(*params.Priority))
	}
	if params.AssigneeID != nil {
		builder.SetAssigneeID(*params.AssigneeID)
	}
	if params.CategoryID != nil {
		if *params.CategoryID == 0 {
			builder.ClearCategoryID()
		} else {
			builder.SetCategoryID(*params.CategoryID)
		}
	}
	if params.FormFields != nil {
		builder.SetFormFields(*params.FormFields)
	}
	if params.ReplaceTags {
		builder.ClearTags()
		if len(params.TagIDs) > 0 {
			builder.AddTagIDs(params.TagIDs...)
		}
	}
	if params.Resolution != nil {
		builder.SetResolution(*params.Resolution)
	}
	updatedEntity, err := builder.Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			// 同 Update：predicate 未命中时重读区分并发冲突(409)与工件已消失(404)。
			latest, lerr := tx.Ticket.Query().
				Where(ticket.IDEQ(id), ticket.TenantIDEQ(tenantID), ticket.DeletedAtIsNil()).
				Only(ctx)
			if lerr == nil {
				return nil, common.NewVersionConflictError("工单", id, params.Version, latest.Version)
			}
			return nil, fmt.Errorf("ticket not found: %w", lerr)
		}
		return nil, fmt.Errorf("update ticket: %w", err)
	}
	updated := toDomainModel(updatedEntity)
	if hook != nil {
		if err := hook(tx, updated); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit ticket update transaction: %w", err)
	}
	return updated, nil
}

// Delete 软删除工单，保留审计和关联记录。
func (r *EntRepository) Delete(ctx context.Context, id int, tenantID int) error {
	affected, err := r.Client().Ticket.Update().
		Where(
			ticket.ID(id),
			ticket.TenantID(tenantID),
			ticket.DeletedAtIsNil(),
		).
		SetDeletedAt(time.Now()).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("delete ticket: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("ticket not found")
	}
	return nil
}

// List 列表查询工单
func (r *EntRepository) List(ctx context.Context, tenantID int, filters *FilterParams, pagination *base.QueryParams) (*base.ListResult[Ticket], error) {
	query := r.Client().Ticket.Query().
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil())

	// 应用过滤条件
	if filters != nil {
		if filters.Status != nil {
			query = query.Where(ticket.StatusEQ(string(*filters.Status)))
		}
		if filters.Priority != nil {
			query = query.Where(ticket.PriorityEQ(string(*filters.Priority)))
		}
		if filters.Type != nil {
			query = query.Where(ticket.TypeEQ(string(*filters.Type)))
		}
		if filters.RequesterID != nil {
			query = query.Where(ticket.RequesterID(*filters.RequesterID))
		}
		if filters.AssigneeID != nil {
			query = query.Where(ticket.AssigneeID(*filters.AssigneeID))
		}
		if filters.Unassigned {
			// 未分配 = assignee_id IS NULL。**不可**写成 AssigneeID(0)：
			// 该列 Optional，库里是 NULL，等值比较永不命中，待领取队列会
			// 永远返回 0 条却没有任何报错（最难发现的一类失效）。
			query = query.Where(ticket.AssigneeIDIsNil())
		}
		if filters.CategoryID != nil {
			query = query.Where(ticket.CategoryID(*filters.CategoryID))
		}
		if filters.ParentTicketID != nil {
			query = query.Where(ticket.ParentTicketID(*filters.ParentTicketID))
		}
		if filters.TemplateID != nil {
			query = query.Where(ticket.TemplateID(*filters.TemplateID))
		}
		if filters.IsOverdue {
			// Two-phase: find overdue aggregate IDs from sla_states, then filter tickets
			now := time.Now()
			slaStates, slaErr := r.Client().SLAState.Query().
				Where(
					slastate.TenantIDEQ(tenantID),
					slastate.AggregateTypeEQ("ticket"),
					slastate.ResolutionDeadlineNotNil(),
					slastate.ResolutionDeadlineLT(now),
					slastate.StatusEQ("active"),
				).
				All(ctx)
			if slaErr != nil {
				return nil, fmt.Errorf("list tickets: query overdue SLA states: %w", slaErr)
			}
			if len(slaStates) == 0 {
				// No overdue SLA states means no overdue tickets; force empty result
				query = query.Where(ticket.IDEQ(-1))
			} else {
				aggIDs := make([]int, len(slaStates))
				for i, s := range slaStates {
					aggIDs[i] = s.AggregateID
				}
				query = query.Where(
					ticket.IDIn(aggIDs...),
					ticket.StatusNotIn(string(StatusResolved), string(StatusClosed), string(StatusCancelled)),
				)
			}
		}
		if filters.Keyword != "" {
			query = query.Where(ticket.Or(
				ticket.TitleContains(filters.Keyword),
				ticket.DescriptionContains(filters.Keyword),
			))
		}
		if filters.DateFrom != nil {
			query = query.Where(ticket.CreatedAtGTE(*filters.DateFrom))
		}
		if filters.DateTo != nil {
			query = query.Where(ticket.CreatedAtLTE(*filters.DateTo))
		}
		// 行级数据权限。
		query = query.Where(DataScopePredicates(filters.DataScope, filters.CurrentUserID)...)
	}

	// 获取总数
	total, err := query.Count(ctx)
	if err != nil {
		return nil, fmt.Errorf("count tickets: %w", err)
	}

	// 排序
	if pagination != nil && pagination.OrderBy != "" {
		orderField := toEntField(pagination.OrderBy)
		if pagination.OrderDir == "asc" {
			query = query.Order(ent.Asc(orderField))
		} else {
			query = query.Order(ent.Desc(orderField))
		}
	} else {
		query = query.Order(ent.Desc(ticket.FieldCreatedAt))
	}

	// 分页
	if pagination != nil {
		query = query.Offset(pagination.CalculateOffset()).Limit(pagination.GetLimit())
	}

	entities, err := query.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list tickets: %w", err)
	}

	result := &base.ListResult[Ticket]{
		Data:  make([]*Ticket, len(entities)),
		Total: total,
	}

	for i, e := range entities {
		result.Data[i] = toDomainModel(e)
	}

	return result, nil
}

// BatchDeleteWithCount 批量软删除工单，全有或全无（QA-0440）。
//
// UPDATE 带 TenantID / DeletedAtIsNil 谓词会静默跳过越权、不存在、已软删和重复的 ID。
// 修复前直接把这条语句的影响行数交给上层：上层据此报 409「整体失败」，可那部分合法行
// 已经随语句提交 —— API 说失败、数据库删了一半，运维无从回退，客户端重试又会再删一批。
// 现在把 UPDATE 放进事务，affected rows 与请求条数不符即回滚，让「拒绝」真的等于零写入。
//
// 不需要 SELECT FOR UPDATE：拒绝靠回滚保证零副作用，命中行的锁由 UPDATE 自己取得；
// 并发对手先提交时谓词不再命中，affected rows 变小，同样落到回滚分支。
// 返回值只会是 0（被拒绝）或 len(ids)（全部删除），调用方可直接据此判定。
func (r *EntRepository) BatchDeleteWithCount(ctx context.Context, ids []int, tenantID int) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	tx, err := r.Client().Tx(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin batch delete tickets: %w", err)
	}
	rb := func(cause string) {
		if rbErr := tx.Rollback(); rbErr != nil {
			r.logger.Errorf("rollback batch delete tickets (%s): %v", cause, rbErr)
		}
	}

	n, err := tx.Client().Ticket.Update().
		Where(
			ticket.IDIn(ids...),
			ticket.TenantID(tenantID),
			ticket.DeletedAtIsNil(),
		).
		SetDeletedAt(time.Now()).
		Save(ctx)
	if err != nil {
		rb("save failed")
		return 0, fmt.Errorf("batch delete tickets: %w", err)
	}
	if n != len(ids) {
		rb("partial match")
		return 0, nil
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit batch delete tickets: %w", err)
	}
	return n, nil
}

// BatchDelete 批量软删除工单（只关心错误、不关心影响行数的调用方）。
//
// 被 QA-0440 的全有或全无拒绝拦下时这里同样返回 nil —— 调用方拿不到行数，
// 无法如实反馈。需要诚实结果的入口必须用 BatchDeleteWithCount。
func (r *EntRepository) BatchDelete(ctx context.Context, ids []int, tenantID int) error {
	_, err := r.BatchDeleteWithCount(ctx, ids, tenantID)
	return err
}

// Exists 检查工单是否存在
func (r *EntRepository) Exists(ctx context.Context, id int, tenantID int) (bool, error) {
	return r.Client().Ticket.Query().
		Where(
			ticket.ID(id),
			ticket.TenantID(tenantID),
			ticket.DeletedAtIsNil(),
		).
		Exist(ctx)
}

// FindByAssignee 根据处理人查询工单
func (r *EntRepository) FindByAssignee(ctx context.Context, assigneeID int, tenantID int) ([]*Ticket, error) {
	entities, err := r.Client().Ticket.Query().
		Where(
			ticket.AssigneeID(assigneeID),
			ticket.TenantID(tenantID),
			ticket.DeletedAtIsNil(),
			ticket.StatusNotIn(string(StatusClosed), string(StatusCancelled)),
		).
		Order(ent.Desc(ticket.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("find tickets by assignee: %w", err)
	}

	return toDomainModels(entities), nil
}

// FindByRequester 根据申请人查询工单
func (r *EntRepository) FindByRequester(ctx context.Context, requesterID int, tenantID int) ([]*Ticket, error) {
	entities, err := r.Client().Ticket.Query().
		Where(
			ticket.RequesterID(requesterID),
			ticket.TenantID(tenantID),
			ticket.DeletedAtIsNil(),
		).
		Order(ent.Desc(ticket.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("find tickets by requester: %w", err)
	}

	return toDomainModels(entities), nil
}

// overdueTicketPredicates 是逾期工单的权威口径：SLA 已过期且工单仍未终结。
// 分页与非分页查询必须共用，否则 total 与实际列表会各说一套。
func (r *EntRepository) overdueTicketPredicates(ctx context.Context, tenantID int) ([]predicate.Ticket, error) {
	now := time.Now()
	slaStates, err := r.Client().SLAState.Query().
		Where(
			slastate.TenantIDEQ(tenantID),
			slastate.AggregateTypeEQ("ticket"),
			slastate.ResolutionDeadlineNotNil(),
			slastate.ResolutionDeadlineLT(now),
			slastate.StatusEQ("active"),
		).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("find overdue SLA states: %w", err)
	}
	if len(slaStates) == 0 {
		return nil, nil
	}
	aggIDs := make([]int, len(slaStates))
	for i, s := range slaStates {
		aggIDs[i] = s.AggregateID
	}

	return []predicate.Ticket{
		ticket.TenantID(tenantID),
		ticket.DeletedAtIsNil(),
		ticket.IDIn(aggIDs...),
		ticket.StatusNotIn(string(StatusClosed), string(StatusCancelled), string(StatusResolved)),
	}, nil
}

// FindOverdue 查询逾期工单
func (r *EntRepository) FindOverdue(ctx context.Context, tenantID int) ([]*Ticket, error) {
	preds, err := r.overdueTicketPredicates(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if preds == nil {
		return []*Ticket{}, nil
	}

	entities, err := r.Client().Ticket.Query().
		Where(preds...).
		Order(ent.Asc(ticket.FieldCreatedAt), ent.Asc(ticket.FieldID)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("find overdue tickets: %w", err)
	}

	return toDomainModels(entities), nil
}

// FindOverduePage 查询逾期工单分页；ID 作为次序键保证翻页结果稳定。
//
// scope/viewerID 与 List 使用同一套行级数据范围：逾期列表是「工单列表的一个
// 过滤视图」，而不是一条新的读取通道。此前它只带租户+SLA 谓词，普通角色可
// 通过 /tickets/overdue 读到全租户逾期工单，与 /tickets 列表口径直接矛盾。
func (r *EntRepository) FindOverduePage(ctx context.Context, tenantID int, page, size int, scope datascope.DataScope, viewerID int) ([]*Ticket, int, error) {
	preds, err := r.overdueTicketPredicates(ctx, tenantID)
	if err != nil {
		return nil, 0, err
	}
	if preds == nil {
		return []*Ticket{}, 0, nil
	}
	// 收窄为「当前可见范围内」的逾期工单。DataScopeAll 返回 nil（不加过滤）；
	// 身份缺失（viewerID<=0）时 DataScopePredicates 返回 IDEQ(-1) 收窄为空集。
	preds = append(preds, DataScopePredicates(scope, viewerID)...)

	query := r.Client().Ticket.Query().Where(preds...)
	total, err := query.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("count overdue tickets: %w", err)
	}

	entities, err := query.
		Order(ent.Asc(ticket.FieldCreatedAt), ent.Asc(ticket.FieldID)).
		Offset((page - 1) * size).
		Limit(size).
		All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("find overdue tickets: %w", err)
	}

	return toDomainModels(entities), total, nil
}

// DataScopePredicates 返回行级数据权限谓词，供 List、统计与导出共用。
//
// 导出必须走同一个函数：导出是「另一个读取通道」，若单独拼查询，
// 普通角色就能把 DataScope 之外（他人创建、未分配给本人）的工单连同
// 描述正文一起下载走。任何新的读面都从这里取谓词，不要各写一份。
// 仓储层只实现三档：All、OwnedOrAssigned、OwnedOrAssignedOrUnclaimed。
// 除 All 外一律按最窄档起步（新增枚举值时不会静默放宽权限）；
// 身份缺失同样返回空集而非全量。
//
// 「未分配」判定用 AssigneeIDIsNil 而非 AssigneeIDEQ(0)：该列是 Optional（可空），
// 未分配在库里是 NULL 不是 0。用 ==0 会恒不命中，于是「待领取队列」永远是空的
// ——这是最容易写错、且测试若只写 0 值夹具也会跟着假绿的地方。
func DataScopePredicates(scope datascope.DataScope, viewerID int) []predicate.Ticket {
	if scope == datascope.DataScopeAll {
		return nil
	}
	if viewerID <= 0 {
		return []predicate.Ticket{ticket.IDEQ(-1)}
	}
	ownedOrAssigned := ticket.Or(
		ticket.RequesterIDEQ(viewerID),
		ticket.AssigneeIDEQ(viewerID),
	)
	if scope == datascope.DataScopeOwnedOrAssignedOrUnclaimed {
		// 再放开「本租户内无人认领」的单子。租户谓词由调用方在 query 上
		// 已带上（TenantID），这里不重复拼，避免出现两处租户条件的口径分叉。
		return []predicate.Ticket{
			ticket.Or(ownedOrAssigned, ticket.AssigneeIDIsNil()),
		}
	}
	return []predicate.Ticket{ownedOrAssigned}
}

// windowPredicates 把可选统计窗口翻译成与 List 完全相同的 created_at 谓词，
// 保证「统计卡片」与「列表页同筛选」读数一致。nil 表示不限窗口。
func windowPredicates(window *StatsWindow) []predicate.Ticket {
	if window == nil {
		return nil
	}
	return []predicate.Ticket{
		ticket.CreatedAtGTE(window.From),
		ticket.CreatedAtLTE(window.To),
	}
}

// CountByStatus 按状态统计工单数量
func (r *EntRepository) CountByStatus(ctx context.Context, tenantID int, scope datascope.DataScope, viewerID int, window *StatsWindow) (map[Status]int, error) {
	// 使用 Ent 的聚合功能
	type statusCount struct {
		Status string `json:"status"`
		Count  int    `json:"count"`
	}

	var results []statusCount
	err := r.Client().Ticket.Query().
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		Where(DataScopePredicates(scope, viewerID)...).
		Where(windowPredicates(window)...).
		GroupBy(ticket.FieldStatus).
		Aggregate(ent.Count()).
		Scan(ctx, &results)
	if err != nil {
		return nil, fmt.Errorf("count by status: %w", err)
	}

	counts := make(map[Status]int)
	for _, r := range results {
		counts[Status(r.Status)] = r.Count
	}

	return counts, nil
}

// CountByPriority 按优先级统计工单数量
func (r *EntRepository) CountByPriority(ctx context.Context, tenantID int, scope datascope.DataScope, viewerID int, window *StatsWindow) (map[Priority]int, error) {
	type priorityCount struct {
		Priority string `json:"priority"`
		Count    int    `json:"count"`
	}

	var results []priorityCount
	err := r.Client().Ticket.Query().
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		Where(DataScopePredicates(scope, viewerID)...).
		Where(windowPredicates(window)...).
		GroupBy(ticket.FieldPriority).
		Aggregate(ent.Count()).
		Scan(ctx, &results)
	if err != nil {
		return nil, fmt.Errorf("count by priority: %w", err)
	}

	counts := make(map[Priority]int)
	for _, r := range results {
		counts[Priority(r.Priority)] = r.Count
	}

	return counts, nil
}

// TrendByDay 按天返回窗口内的新建数与解决数。
//
// 只 Select 时间列并在 Go 侧落桶，而不是逐日发 Count 查询：30 天窗口按天循环是
// 60 次查询，而按 date 函数分组需要在 Postgres 与 SQLite 之间维护两套方言
// （Ent 的 GroupBy 不接受表达式）。落桶的代价只是窗口内的时间列本身。
//
// created 序列按 created_at、resolved 序列按 resolved_at 各自落桶，两者都受同一
// 租户谓词与行级数据范围约束；resolved 独立落桶，因此窗口前创建、本窗口内解决的
// 工单仍会出现在 resolved 序列上。
func (r *EntRepository) TrendByDay(ctx context.Context, tenantID int, scope datascope.DataScope, viewerID int, window StatsWindow) ([]TrendPoint, error) {
	steps := int(window.To.Sub(window.From).Hours()/24) + 1
	if steps < 1 {
		steps = 1
	}
	if steps > maxTrendDays {
		return nil, fmt.Errorf("trend window too large: %d days (max %d)", steps, maxTrendDays)
	}

	type createdRow struct {
		CreatedAt time.Time `json:"created_at"`
	}
	type resolvedRow struct {
		ResolvedAt time.Time `json:"resolved_at"`
	}

	baseQuery := func() *ent.TicketQuery {
		return r.Client().Ticket.Query().
			Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
			Where(DataScopePredicates(scope, viewerID)...)
	}

	var createdRows []createdRow
	if err := baseQuery().
		Where(ticket.CreatedAtGTE(window.From), ticket.CreatedAtLTE(window.To)).
		Select(ticket.FieldCreatedAt).
		Scan(ctx, &createdRows); err != nil {
		return nil, fmt.Errorf("trend created query: %w", err)
	}
	createdCounts := make(map[string]int, len(createdRows))
	for _, row := range createdRows {
		createdCounts[row.CreatedAt.Format("2006-01-02")]++
	}

	var resolvedRows []resolvedRow
	if err := baseQuery().
		Where(ticket.ResolvedAtNotNil(), ticket.ResolvedAtGTE(window.From), ticket.ResolvedAtLTE(window.To)).
		Select(ticket.FieldResolvedAt).
		Scan(ctx, &resolvedRows); err != nil {
		return nil, fmt.Errorf("trend resolved query: %w", err)
	}
	resolvedCounts := make(map[string]int, len(resolvedRows))
	for _, row := range resolvedRows {
		resolvedCounts[row.ResolvedAt.Format("2006-01-02")]++
	}

	// 按窗口逐日补零：图表横轴缺日会让「今天没人提单」和「今天没取到数」看起来一样。
	points := make([]TrendPoint, 0, steps)
	for i := 0; i < steps; i++ {
		day := window.From.AddDate(0, 0, i).Format("2006-01-02")
		points = append(points, TrendPoint{
			Date:     day,
			Created:  createdCounts[day],
			Resolved: resolvedCounts[day],
		})
	}
	return points, nil
}

// maxTrendDays 限制趋势窗口，避免调用方传一年区间把整表时间列拉进内存。
const maxTrendDays = 366

// GenerateTicketNumber 生成工单编号
// 格式: TKT-YYYYMM-XXXXXX
// 优先使用 Redis 序列服务（原子递增，避免并发重复）；否则使用数据库回退
func (r *EntRepository) GenerateTicketNumber(ctx context.Context, tenantID int) (string, error) {
	now := time.Now()
	year := now.Year()
	month := int(now.Month())

	// 计算本月最后一天作为过期时间
	expiredAt := time.Date(year, time.Month(month)+1, 1, 0, 0, 0, 0, time.UTC)

	// 优先使用 Redis 序列服务
	if r.sequenceService != nil {
		return r.generateTicketNumberWithRedis(ctx, tenantID, year, month, expiredAt)
	}

	// 备用方案：数据库查询
	return r.generateTicketNumberWithDB(ctx, tenantID, year, month)
}

// generateTicketNumberWithRedis 使用 Redis INCR 生成工单编号
func (r *EntRepository) generateTicketNumberWithRedis(ctx context.Context, tenantID, year, month int, expiredAt time.Time) (string, error) {
	key := fmt.Sprintf("sequence:ticket:%d:%d%02d", tenantID, year, month)

	// 获取序列号（带过期时间）
	seq, err := r.sequenceService.GetNextSequenceWithExpiry(ctx, key, expiredAt)
	if err != nil {
		r.logger.Warnw("Redis sequence failed for ticket, fallback to DB", "error", err)
		return r.generateTicketNumberWithDB(ctx, tenantID, year, month)
	}

	return fmt.Sprintf("TKT-%04d%02d-%06d", year, month, seq), nil
}

// generateTicketNumberWithDB 使用数据库事务+SELECT FOR UPDATE NOWAIT 生成工单编号（备用方案）
// 重试机制（最多3次）解决并发竞态：当编号已存在时重新查询并生成
func (r *EntRepository) generateTicketNumberWithDB(ctx context.Context, tenantID int, year, month int) (string, error) {
	prefix := fmt.Sprintf("TKT-%04d%02d-", year, month)

	for attempt := 0; attempt < 3; attempt++ {
		var candidate string

		// 路径1：有 numberRepo，优先使用事务 + NOWAIT
		if r.numberRepo != nil {
			lockedCandidate, lockErr := database.WithTenantTx(ctx, r.rawDB, tenantID, func(tx *sql.Tx) (string, error) {
				maxTicketNum, err := r.numberRepo.queryMaxLocked(ctx, tx, tenantID, prefix+"%")
				if err != nil {
					return "", err
				}
				seq := parseSequenceSuffix(maxTicketNum)
				if seq == 0 {
					return fmt.Sprintf("TKT-%04d%02d-%06d", year, month, 1), nil
				}
				return fmt.Sprintf("TKT-%04d%02d-%06d", year, month, seq+1), nil
			})
			if lockErr != nil {
				r.logger.Warnw("NOWAIT transaction failed, trying Ent fallback", "error", lockErr, "attempt", attempt+1)
			} else {
				candidate = lockedCandidate
				if exists, checkErr := r.numberRepo.existsNumber(ctx, tenantID, candidate); checkErr == nil && exists {
					r.logger.Warnw("Ticket number collision detected, retrying", "number", candidate, "attempt", attempt+1)
					continue
				}
				return candidate, nil
			}
		}

		// 路径2：Ent ORM fallback（没有 numberRepo 或 numberRepo 路径失败）
		tickets, err := r.Client().Ticket.Query().
			Where(
				ticket.TenantID(tenantID),
				ticket.TicketNumberContains(prefix[:len(prefix)-1]),
			).
			Order(ent.Desc(ticket.FieldTicketNumber)).
			Limit(1).
			All(ctx)

		var seq int
		if err != nil || len(tickets) == 0 {
			seq = 1
		} else {
			maxNum := tickets[0].TicketNumber
			if parsed := parseSequenceSuffix(maxNum); parsed > 0 {
				seq = parsed + 1
			} else {
				seq = 1
			}
		}

		candidate = fmt.Sprintf("TKT-%04d%02d-%06d", year, month, seq)
		r.logger.Infow("Ent fallback generated ticket number",
			"number", candidate, "tenant", tenantID, "attempt", attempt+1)

		// 如果有 numberRepo，再验证一次（双重保险）
		if r.numberRepo != nil {
			if exists, checkErr := r.numberRepo.existsNumber(ctx, tenantID, candidate); checkErr == nil && exists {
				r.logger.Warnw("Ent fallback ticket number collision, retrying", "number", candidate, "attempt", attempt+1)
				continue
			}
		}

		return candidate, nil
	}

	return "", fmt.Errorf("failed to generate unique ticket number after 3 attempts")
}

// _uniqueFallbackSuffix 生成唯一后缀（用于当月第一条记录的回退）
//
//lint:ignore U1000 utility for ticket number generation
func _uniqueFallbackSuffix() string {
	// 使用时间戳+随机数生成唯一后缀
	n := time.Now().UnixNano()
	return fmt.Sprintf("%010d", n)[2:]
}

// UpdateStatus 更新工单状态
func (r *EntRepository) UpdateStatus(ctx context.Context, id int, status Status, tenantID int) (*Ticket, error) {
	current, err := r.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}
	return r.Update(ctx, id, &UpdateParams{Status: &status, Version: current.Version}, tenantID)
}

// AssignTicket 分配工单
func (r *EntRepository) AssignTicket(ctx context.Context, id int, assigneeID int, tenantID int) (*Ticket, error) {
	current, err := r.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}
	if err := current.Assign(assigneeID); err != nil {
		return nil, err
	}
	status := current.Status
	return r.Update(ctx, id, &UpdateParams{
		AssigneeID: &assigneeID,
		Status:     &status,
		Version:    current.Version,
	}, tenantID)
}

// UpdateSLADeadlines 更新 SLA 截止时间
func (r *EntRepository) UpdateSLADeadlines(ctx context.Context, id int, responseDeadline, resolutionDeadline *time.Time, slaDefinitionID *int, tenantID int) error {
	builder := r.Client().Ticket.UpdateOneID(id).
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil())

	if responseDeadline != nil {
		builder.SetSLAResponseDeadline(*responseDeadline)
	}
	if resolutionDeadline != nil {
		builder.SetSLAResolutionDeadline(*resolutionDeadline)
	}
	if slaDefinitionID != nil {
		builder.SetSLADefinitionID(*slaDefinitionID)
	}

	_, err := builder.Save(ctx)
	if err != nil {
		return fmt.Errorf("update sla deadlines: %w", err)
	}

	return nil
}

// MarkFirstResponse 标记首次响应
func (r *EntRepository) MarkFirstResponse(ctx context.Context, id int, tenantID int) error {
	now := time.Now()
	_, err := r.Client().Ticket.UpdateOneID(id).
		Where(ticket.TenantID(tenantID), ticket.DeletedAtIsNil()).
		SetFirstResponseAt(now).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("mark first response: %w", err)
	}
	return nil
}

// GetVersion 获取工单版本号
func (r *EntRepository) GetVersion(ctx context.Context, id int, tenantID int) (int, error) {
	entity, err := r.Client().Ticket.Query().
		Where(
			ticket.ID(id),
			ticket.TenantID(tenantID),
			ticket.DeletedAtIsNil(),
		).
		Select(ticket.FieldVersion).
		Only(ctx)
	if err != nil {
		return 0, fmt.Errorf("get ticket version: %w", err)
	}

	return entity.Version, nil
}

// ==================== 辅助函数 ====================

// toDomainModel 将 Ent 实体转换为领域模型
func toDomainModel(e *ent.Ticket) *Ticket {
	if e == nil {
		return nil
	}

	t := &Ticket{
		ID:             e.ID,
		TicketNumber:   e.TicketNumber,
		Title:          e.Title,
		Description:    e.Description,
		Status:         Status(e.Status),
		Type:           Type(e.Type),
		TicketTypeCode: e.TicketTypeCodeSnapshot,
		TicketTypeName: e.TicketTypeNameSnapshot,
		FormFields:     e.FormFields,
		Priority:       Priority(e.Priority),
		RequesterID:    e.RequesterID,
		TenantID:       e.TenantID,
		Version:        e.Version,
		IsManagedByMSP: e.IsManagedByMsp,
		CreatedAt:      e.CreatedAt,
		UpdatedAt:      e.UpdatedAt,
	}

	// 可选字段
	if e.AssigneeID != 0 {
		t.AssigneeID = &e.AssigneeID
	}
	if e.TicketTypeID != 0 {
		t.TicketTypeID = &e.TicketTypeID
	}
	if e.TemplateID != 0 {
		t.TemplateID = &e.TemplateID
	}
	if e.CategoryID != 0 {
		t.CategoryID = &e.CategoryID
	}
	if e.DepartmentID != 0 {
		t.DepartmentID = &e.DepartmentID
	}
	if e.ParentTicketID != 0 {
		t.ParentTicketID = &e.ParentTicketID
	}
	if e.SLADefinitionID != 0 {
		t.SLADefinitionID = &e.SLADefinitionID
	}

	// 时间字段
	if !e.SLAResponseDeadline.IsZero() {
		t.SLAResponseDeadline = &e.SLAResponseDeadline
	}
	if !e.SLAResolutionDeadline.IsZero() {
		t.SLAResolutionDeadline = &e.SLAResolutionDeadline
	}
	if !e.FirstResponseAt.IsZero() {
		t.FirstResponseAt = &e.FirstResponseAt
	}
	if !e.ResolvedAt.IsZero() {
		t.ResolvedAt = &e.ResolvedAt
	}
	if e.Resolution != "" {
		t.Resolution = &e.Resolution
	}
	if e.ClosedAt != nil {
		t.ClosedAt = e.ClosedAt
	}
	// QA-0439：满意度评价字段同样必须映射——GetTicketActivity 依赖 RatedAt 判定
	// rated 历史条目，漏映射会让已落库的评价永远不出现在 /tickets/:id/history。
	if e.Rating != 0 {
		t.Rating = &e.Rating
	}
	if e.RatingComment != "" {
		t.RatingComment = &e.RatingComment
	}
	if !e.RatedAt.IsZero() {
		t.RatedAt = &e.RatedAt
	}
	if e.RatedBy != 0 {
		t.RatedBy = &e.RatedBy
	}
	if e.DeletedAt != nil {
		t.DeletedAt = e.DeletedAt
	}

	// MSP 相关
	if e.MspProviderID != 0 {
		t.MSPProviderID = &e.MspProviderID
	}
	if e.ManagedByUserID != 0 {
		t.ManagedByUserID = &e.ManagedByUserID
	}
	if e.MspTicketID != "" {
		t.MSPTicketID = &e.MspTicketID
	}

	return t
}

// toDomainModels 批量转换
func toDomainModels(entities []*ent.Ticket) []*Ticket {
	result := make([]*Ticket, len(entities))
	for i, e := range entities {
		result[i] = toDomainModel(e)
	}
	return result
}

// toEntField 将字段名转换为 Ent 字段
func toEntField(field string) string {
	fieldMap := map[string]string{
		"created_at":    ticket.FieldCreatedAt,
		"updated_at":    ticket.FieldUpdatedAt,
		"title":         ticket.FieldTitle,
		"status":        ticket.FieldStatus,
		"priority":      ticket.FieldPriority,
		"ticket_number": ticket.FieldTicketNumber,
	}

	if entField, ok := fieldMap[field]; ok {
		return entField
	}
	return ticket.FieldCreatedAt
}
