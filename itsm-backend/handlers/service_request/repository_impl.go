package service_request

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/ent"
	entrole "itsm-backend/ent/role"
	"itsm-backend/ent/servicecatalog"
	"itsm-backend/ent/servicerequest"
	"itsm-backend/ent/servicerequestapproval"
	"itsm-backend/ent/user"
	"itsm-backend/internal/commandbus"
	"itsm-backend/internal/datascope"
)

type EntRepository struct {
	client *ent.Client
}

func NewEntRepository(client *ent.Client) *EntRepository {
	return &EntRepository{client: client}
}

// toDomain converts Ent model to Domain entity
func (r *EntRepository) toDomain(req *ent.ServiceRequest) *ServiceRequest {
	if req == nil {
		return nil
	}
	return &ServiceRequest{
		ID:                 req.ID,
		TenantID:           req.TenantID,
		CatalogID:          req.CatalogID,
		RequesterID:        req.RequesterID,
		RequestKey:         req.RequestKey,
		CiID:               req.CiID,
		Status:             req.Status,
		Title:              req.Title,
		Reason:             req.Reason,
		FormData:           req.FormData,
		CostCenter:         req.CostCenter,
		DataClassification: req.DataClassification,
		Priority:           req.Priority,
		NeedsPublicIP:      req.NeedsPublicIP,
		SourceIPWhitelist:  req.SourceIPWhitelist,
		ExpireAt:           itemOrNil(req.ExpireAt),
		ComplianceAck:      req.ComplianceAck,
		CurrentLevel:       req.CurrentLevel,
		TotalLevels:        req.TotalLevels,
		Version:            req.Version,
		ProcessorID:        optionalInt(req.ProcessorID),
		ApprovedAt:         itemOrNil(req.ApprovedAt),
		StartedAt:          itemOrNil(req.StartedAt),
		CompletedAt:        itemOrNil(req.CompletedAt),
		CompletionNote:     req.CompletionNote,
		LastError:          req.LastError,
		CreatedAt:          req.CreatedAt,
		UpdatedAt:          req.UpdatedAt,
	}
}

func itemOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func optionalInt(value int) *int {
	if value == 0 {
		return nil
	}
	return &value
}

// toDomainApproval converts Ent approval model to Domain entity
func (r *EntRepository) toDomainApproval(app *ent.ServiceRequestApproval) *ServiceRequestApproval {
	if app == nil {
		return nil
	}
	return &ServiceRequestApproval{
		ID:               app.ID,
		TenantID:         app.TenantID,
		ServiceRequestID: app.ServiceRequestID,
		Level:            app.Level,
		Step:             app.Step,
		Status:           app.Status,
		ApproverID:       app.ApproverID,
		ApproverName:     app.ApproverName,
		Comment:          app.Comment,
		Action:           app.Action,
		TimeoutHours:     app.TimeoutHours,
		DueAt:            itemOrNil(app.DueAt),
		ProcessedAt:      itemOrNil(app.ProcessedAt),
		Node:             app.Node,
		Version:          app.Version,
		CreatedAt:        app.CreatedAt,
		// UpdatedAt not in ent schema
	}
}

// GetByRequestKey 按提交幂等键回查既有申请。严格限定 tenant_id + requester_id + request_key；
// 空 key 不查（未提交幂等键的旧客户端不进入此路径）。
func (r *EntRepository) GetByRequestKey(ctx context.Context, tenantID, requesterID int, requestKey string) (*ServiceRequest, error) {
	if requestKey == "" {
		return nil, nil
	}
	existing, err := r.client.ServiceRequest.Query().
		Where(
			servicerequest.TenantIDEQ(tenantID),
			servicerequest.RequesterIDEQ(requesterID),
			servicerequest.RequestKeyEQ(requestKey),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("query by request key: %w", err)
	}
	return r.toDomain(existing), nil
}

// idempotentLookup 在唯一约束命中时从事务外回查既有行。
// 必须在 tx.Rollback() 之后调用：PG 在事务内撞唯一约束后会把事务标记为 aborted(25P02)，
// 同事务无法继续查询；回滚后用一个全新的只读查询拿到并发赢家写入的那一行。
func (r *EntRepository) idempotentLookup(ctx context.Context, req *ServiceRequest) (*ServiceRequest, error) {
	if req.RequestKey == nil || *req.RequestKey == "" {
		return nil, fmt.Errorf("idempotent conflict without request key")
	}
	return r.GetByRequestKey(ctx, req.TenantID, req.RequesterID, *req.RequestKey)
}

func (r *EntRepository) Create(ctx context.Context, req *ServiceRequest, approvals []*ServiceRequestApproval) (*ServiceRequest, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback()

	// 1. Create Service Request
	create := tx.ServiceRequest.Create().
		SetTenantID(req.TenantID).
		SetCatalogID(req.CatalogID).
		SetRequesterID(req.RequesterID).
		SetNillableRequestKey(req.RequestKey).
		SetStatus(req.Status).
		SetCurrentLevel(req.CurrentLevel).
		SetTotalLevels(req.TotalLevels).
		SetComplianceAck(req.ComplianceAck).
		SetNeedsPublicIP(req.NeedsPublicIP).
		SetDataClassification(req.DataClassification).
		SetPriority(req.Priority)

	if req.Title != "" {
		create.SetTitle(req.Title)
	}
	if req.Reason != "" {
		create.SetReason(req.Reason)
	}
	if req.FormData != nil {
		create.SetFormData(req.FormData)
	}
	if req.CostCenter != "" {
		create.SetCostCenter(req.CostCenter)
	}
	if req.SourceIPWhitelist != nil {
		create.SetSourceIPWhitelist(req.SourceIPWhitelist)
	}
	if req.ExpireAt != nil {
		create.SetExpireAt(*req.ExpireAt)
	}
	if req.ApprovedAt != nil {
		create.SetApprovedAt(*req.ApprovedAt)
	}
	if req.CiID > 0 {
		create.SetCiID(req.CiID)
	}

	savedReq, err := create.Save(ctx)
	if err != nil {
		// 提交幂等：唯一键 (tenant, requester, request_key) 命中说明并发/串行重复提交。
		// 回滚当前事务后从事务外回查既有行；命中即返回同一条申请，零审批链/零副作用。
		// 注意 defer tx.Rollback() 已覆盖回滚，这里只做回查；无 requestKey 时按原错误返回。
		if ent.IsConstraintError(err) && req.RequestKey != nil && *req.RequestKey != "" {
			existing, lookupErr := r.idempotentLookup(ctx, req)
			if lookupErr != nil {
				return nil, fmt.Errorf("creating service request: %w (idempotent lookup failed: %v)", err, lookupErr)
			}
			if existing != nil {
				return existing, nil
			}
		}
		return nil, fmt.Errorf("creating service request: %w", err)
	}

	// 2. Create Approvals
	if len(approvals) > 0 {
		bulk := make([]*ent.ServiceRequestApprovalCreate, len(approvals))
		for i, app := range approvals {
			bulk[i] = tx.ServiceRequestApproval.Create().
				SetTenantID(req.TenantID).
				SetServiceRequestID(savedReq.ID).
				SetLevel(app.Level).
				SetStep(app.Step).
				SetStatus(app.Status).
				SetTimeoutHours(app.TimeoutHours)

			if app.DueAt != nil {
				bulk[i].SetDueAt(*app.DueAt)
			}
			if app.Node != nil {
				bulk[i].SetNode(app.Node)
			}
		}
		if _, err := tx.ServiceRequestApproval.CreateBulk(bulk...).Save(ctx); err != nil {
			return nil, fmt.Errorf("creating approvals: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing transaction: %w", err)
	}

	return r.toDomain(savedReq), nil
}

// CreateWithWorkflowCommand atomically persists the service request, its approval
// steps, and a CommandStartBPMN outbox command in a single transaction.
func (r *EntRepository) CreateWithWorkflowCommand(ctx context.Context, req *ServiceRequest, approvals []*ServiceRequestApproval) (*ServiceRequest, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("starting transaction: %w", err)
	}
	rollback := func(cause error) (*ServiceRequest, error) {
		if rbErr := tx.Rollback(); rbErr != nil {
			return nil, fmt.Errorf("%w; rollback: %v", cause, rbErr)
		}
		return nil, cause
	}

	create := tx.ServiceRequest.Create().
		SetTenantID(req.TenantID).
		SetCatalogID(req.CatalogID).
		SetRequesterID(req.RequesterID).
		SetNillableRequestKey(req.RequestKey).
		SetStatus(req.Status).
		SetCurrentLevel(req.CurrentLevel).
		SetTotalLevels(req.TotalLevels).
		SetComplianceAck(req.ComplianceAck).
		SetNeedsPublicIP(req.NeedsPublicIP).
		SetDataClassification(req.DataClassification).
		SetPriority(req.Priority)

	if req.Title != "" {
		create.SetTitle(req.Title)
	}
	if req.Reason != "" {
		create.SetReason(req.Reason)
	}
	if req.FormData != nil {
		create.SetFormData(req.FormData)
	}
	if req.CostCenter != "" {
		create.SetCostCenter(req.CostCenter)
	}
	if req.SourceIPWhitelist != nil {
		create.SetSourceIPWhitelist(req.SourceIPWhitelist)
	}
	if req.ExpireAt != nil {
		create.SetExpireAt(*req.ExpireAt)
	}
	if req.ApprovedAt != nil {
		create.SetApprovedAt(*req.ApprovedAt)
	}
	if req.CiID > 0 {
		create.SetCiID(req.CiID)
	}

	saved, err := create.Save(ctx)
	if err != nil {
		// 提交幂等（outbox 路径）：唯一键命中说明重复提交。先 rollback 显式丢弃
		// 已 aborted 的事务（PG 25P02），再从事务外回查并发赢家写入的既有行。
		if ent.IsConstraintError(err) && req.RequestKey != nil && *req.RequestKey != "" {
			if rbErr := tx.Rollback(); rbErr != nil {
				return nil, fmt.Errorf("creating service request: %w; rollback: %v", err, rbErr)
			}
			existing, lookupErr := r.idempotentLookup(ctx, req)
			if lookupErr != nil {
				return nil, fmt.Errorf("creating service request: %w (idempotent lookup failed: %v)", err, lookupErr)
			}
			if existing != nil {
				return existing, nil
			}
			// 约束错误但没有既有行（理论上不该发生）：按原错误返回，不能再 rollback（已回滚）。
			return nil, fmt.Errorf("creating service request: %w", err)
		}
		return rollback(fmt.Errorf("creating service request: %w", err))
	}

	if len(approvals) > 0 {
		bulk := make([]*ent.ServiceRequestApprovalCreate, len(approvals))
		for i, app := range approvals {
			bulk[i] = tx.ServiceRequestApproval.Create().
				SetTenantID(req.TenantID).
				SetServiceRequestID(saved.ID).
				SetLevel(app.Level).
				SetStep(app.Step).
				SetStatus(app.Status).
				SetTimeoutHours(app.TimeoutHours)

			if app.DueAt != nil {
				bulk[i].SetDueAt(*app.DueAt)
			}
			if app.Node != nil {
				bulk[i].SetNode(app.Node)
			}
		}
		if _, err := tx.ServiceRequestApproval.CreateBulk(bulk...).Save(ctx); err != nil {
			return rollback(fmt.Errorf("creating approvals: %w", err))
		}
	}

	_, err = commandbus.EnqueueTx(ctx, tx, commandbus.EnqueueRequest{
		TenantID:       req.TenantID,
		CommandType:    commandbus.CommandStartBPMN,
		AggregateType:  "service_request",
		AggregateID:    saved.ID,
		IdempotencyKey: fmt.Sprintf("service_request:%d:workflow:start", saved.ID),
		Payload:        map[string]interface{}{"businessType": "service_request", "businessId": saved.ID},
	})
	if err != nil {
		return rollback(fmt.Errorf("enqueue service request workflow: %w", err))
	}

	if err := tx.Commit(); err != nil {
		return rollback(fmt.Errorf("committing transaction: %w", err))
	}

	return r.toDomain(saved), nil
}

func (r *EntRepository) Get(ctx context.Context, id, tenantID int) (*ServiceRequest, error) {
	req, err := r.client.ServiceRequest.Query().
		Where(servicerequest.IDEQ(id), servicerequest.TenantIDEQ(tenantID), servicerequest.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	return r.toDomain(req), nil
}

func (r *EntRepository) GetWithApprovals(ctx context.Context, id, tenantID int) (*ServiceRequest, []*ServiceRequestApproval, error) {
	req, err := r.client.ServiceRequest.Query().
		Where(servicerequest.IDEQ(id), servicerequest.TenantIDEQ(tenantID), servicerequest.DeletedAtIsNil()).
		Only(ctx)
	if err != nil {
		return nil, nil, err
	}

	approvals, err := r.client.ServiceRequestApproval.Query().
		Where(servicerequestapproval.ServiceRequestIDEQ(id), servicerequestapproval.TenantIDEQ(tenantID)).
		Order(ent.Asc(servicerequestapproval.FieldLevel)).
		All(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("querying approvals: %w", err)
	}

	domainApprovals := make([]*ServiceRequestApproval, len(approvals))
	for i, app := range approvals {
		domainApprovals[i] = r.toDomainApproval(app)
	}

	return r.toDomain(req), domainApprovals, nil
}

func (r *EntRepository) List(ctx context.Context, tenantID int, filters ListFilters) ([]*ServiceRequest, int, error) {
	query := r.client.ServiceRequest.Query().
		Where(servicerequest.TenantID(tenantID), servicerequest.DeletedAtIsNil())

	if filters.Status != "" {
		query.Where(servicerequest.Status(filters.Status))
	}
	if keyword := strings.TrimSpace(filters.Keyword); keyword != "" {
		query.Where(servicerequest.Or(
			servicerequest.TitleContainsFold(keyword),
			servicerequest.ReasonContainsFold(keyword),
		))
	}
	if filters.UserID > 0 {
		query.Where(servicerequest.RequesterID(filters.UserID))
	}

	// 行级数据权限（推广自 ticket DataScope 模式）：
	// OwnedOrAssigned 时强制追加 Or(RequesterIDEQ(uid), ProcessorIDEQ(uid))，
	// 使普通用户只能看到自己创建或自己处理的请求单。
	// CurrentUserID<=0 时 fail-closed，返回空集而非全量。
	//
	// OwnedOrAssignedOrUnclaimed 在此之上放开本租户内**无人受理**的请求单，
	// 即服务台「待受理」队列。与 ticket 域同款判据：
	//
	// 为什么需要这一档（2026-12-28 V17）：受理动作本身会写入 processor_id
	// （见下方 UpdateStatus 的 SetProcessorID），所以「尚未受理」的申请在库里
	// 既不属于 requester 也不属于任何 processor。若读面只用 OwnedOrAssigned，
	// 服务台运维在列表里**看不到任何可受理的对象**——写路径能受理（V16 已把
	// 写面资格与读面可见性分开），但列表里没有入口，等于一线坐席全程无单可接。
	// 这与 2026-12-08 工单域的「坐席在标准流程里全程无单可接」是同一形态。
	//
	// 边界：放开的是**无人归属**的单子（不含任何人的归属信息），别人正在
	// 处理的单子仍然落在 OwnedOrAssigned 的可见范围内。租户谓词已由 query
	// 头部带上（TenantID），此处不重复拼，避免两处租户条件口径分叉。
	if filters.DataScope == datascope.DataScopeOwnedOrAssigned ||
		filters.DataScope == datascope.DataScopeOwnedOrAssignedOrUnclaimed {
		if filters.CurrentUserID <= 0 {
			query = query.Where(servicerequest.IDEQ(-1))
		} else {
			ownedOrAssigned := servicerequest.Or(
				servicerequest.RequesterIDEQ(filters.CurrentUserID),
				servicerequest.ProcessorIDEQ(filters.CurrentUserID),
			)
			if filters.DataScope == datascope.DataScopeOwnedOrAssignedOrUnclaimed {
				query = query.Where(servicerequest.Or(
					ownedOrAssigned,
					servicerequest.ProcessorIDIsNil(),
				))
			} else {
				query = query.Where(ownedOrAssigned)
			}
		}
	}

	// 待受理队列：只保留无人受理的请求单。
	// 与 DataScope 叠加生效——先按可见范围收窄，再取「无人受理」子集，
	// 因此不会把别人正在处理的单子混进队列。
	if filters.OnlyUnclaimed {
		query = query.Where(servicerequest.ProcessorIDIsNil())
	}

	// 按服务目录项过滤。
	if filters.CatalogID > 0 {
		query.Where(servicerequest.CatalogIDEQ(filters.CatalogID))
	}

	// 按服务类型过滤：service_request.catalog_id 指向 service_catalogs 表，
	// 服务类型（service_type）是目录项的属性而非请求单自身的属性。
	// SR 与目录项之间**没有 Ent edge**，所以这里用两段式：先取该租户下
	// 匹配 service_type 的 catalog_id 集合，再对请求单加 IN 谓词。
	// 过滤仍在 SQL 层完成（不是查全量后内存过滤）。
	if serviceType := strings.TrimSpace(filters.ServiceType); serviceType != "" {
		catalogIDs, err := r.client.ServiceCatalog.Query().
			Where(
				servicecatalog.TenantIDEQ(tenantID),
				servicecatalog.ServiceTypeEQ(serviceType),
			).
			IDs(ctx)
		if err != nil {
			return nil, 0, err
		}
		if len(catalogIDs) == 0 {
			// 该租户没有此类服务：返回空集而不是忽略过滤条件。
			return nil, 0, nil
		}
		query.Where(servicerequest.CatalogIDIn(catalogIDs...))
	}

	// 按申请时间过滤（含边界）。零值表示该侧不限。
	if !filters.CreatedFrom.IsZero() {
		query.Where(servicerequest.CreatedAtGTE(filters.CreatedFrom))
	}
	if !filters.CreatedTo.IsZero() {
		query.Where(servicerequest.CreatedAtLTE(filters.CreatedTo))
	}

	total, err := query.Count(ctx)
	if err != nil {
		return nil, 0, err
	}

	// HTTP 入口（common.GetPaginationFromQuery）已经把 filters 归一化过了，这里那道
	// 只是给非 HTTP 调用方保底（例如 repair.go 传 size=500，按平台 MaxPageSize 收敛）。
	filters.Page, filters.PageSize = common.ValidatePagination(filters.Page, filters.PageSize)
	query.Limit(filters.PageSize).Offset((filters.Page - 1) * filters.PageSize)

	// created_at 不是唯一列，同秒入库的请求单在页边界归属不确定，补 ID 并列键。
	rows, err := query.Order(
		ent.Desc(servicerequest.FieldCreatedAt),
		ent.Asc(servicerequest.FieldID),
	).All(ctx)
	if err != nil {
		return nil, 0, err
	}

	results := make([]*ServiceRequest, len(rows))
	for i, row := range rows {
		results[i] = r.toDomain(row)
	}

	return results, total, nil
}

func (r *EntRepository) UpdateStatus(ctx context.Context, req *ServiceRequest, status string, actorID int, comment ...string) error {
	// 受理（→ provisioning）会建立履约归属 processor_id，BPMN「执行服务」任务的
	// 责任人必须与之一致（V19 P0-B）。两者在同一事务内提交：任一失败整体回滚，
	// 不允许「业务已受理但待办仍挂在别人名下」的中间态落库。
	if status == SRStatusProvisioning {
		tx, err := r.client.Tx(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if err := buildStatusUpdate(tx.Client(), req, status, actorID, comment...).Exec(ctx); err != nil {
			return err
		}
		if err := syncServiceRequestFulfillmentTask(ctx, tx.Client(), req.TenantID, req.ID, actorID); err != nil {
			return err
		}
		return tx.Commit()
	}
	return buildStatusUpdate(r.client, req, status, actorID, comment...).Exec(ctx)
}

// buildStatusUpdate 构造带租户/软删/版本 CAS 的状态更新（唯一写入定义，事务内外共用）。
func buildStatusUpdate(client *ent.Client, req *ServiceRequest, status string, actorID int, comment ...string) *ent.ServiceRequestUpdateOne {
	update := client.ServiceRequest.UpdateOneID(req.ID).
		Where(
			servicerequest.TenantIDEQ(req.TenantID),
			servicerequest.DeletedAtIsNil(),
			servicerequest.VersionEQ(req.Version),
		).
		SetStatus(status).
		AddVersion(1)
	now := time.Now()
	switch status {
	case SRStatusProvisioning:
		update.SetProcessorID(actorID).SetStartedAt(now)
	case SRStatusDelivered:
		update.SetCompletedAt(now)
	case SRStatusCancelled:
		if len(comment) > 0 {
			if trimmed := strings.TrimSpace(comment[0]); trimmed != "" {
				formData := make(map[string]any, len(req.FormData)+1)
				for k, v := range req.FormData {
					formData[k] = v
				}
				formData["cancelReason"] = trimmed
				update.SetFormData(formData)
			}
		}
	}
	return update
}

// AssignProcessor 原子改写履约责任人。
//
// 与 UpdateStatus 共用同一套版本 CAS + 租户 + 软删栅栏，并额外钉住 status=provisioning：
// 分派/转派只能在受理之后进行，避免未受理单据先写 processor_id 导致服务台自锁无法受理；
// 两个坐席并发分派/转派时只有一个 CAS 成功，另一个由 Service.classifyWriteFailure 转 409。
// 责任人改写与 BPMN「执行服务」任务责任人同步在同一事务内完成（V19 P0-B）。
func (r *EntRepository) AssignProcessor(ctx context.Context, req *ServiceRequest, assigneeID int) error {
	if req == nil || assigneeID <= 0 {
		return common.NewBadRequestError("分派目标无效", nil)
	}
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.ServiceRequest.UpdateOneID(req.ID).
		Where(
			servicerequest.TenantIDEQ(req.TenantID),
			servicerequest.DeletedAtIsNil(),
			servicerequest.VersionEQ(req.Version),
			servicerequest.StatusEQ(SRStatusProvisioning),
		).
		SetProcessorID(assigneeID).
		AddVersion(1).
		Exec(ctx); err != nil {
		return err
	}
	if err := syncServiceRequestFulfillmentTask(ctx, tx.Client(), req.TenantID, req.ID, assigneeID); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *EntRepository) Update(ctx context.Context, req *ServiceRequest) error {
	update := r.client.ServiceRequest.UpdateOneID(req.ID).
		Where(
			servicerequest.TenantIDEQ(req.TenantID),
			servicerequest.DeletedAtIsNil(),
			servicerequest.VersionEQ(req.Version),
			servicerequest.StatusEQ(SRStatusSubmitted),
		).
		SetTitle(req.Title).
		SetReason(req.Reason).
		SetFormData(req.FormData).
		SetCostCenter(req.CostCenter).
		SetDataClassification(req.DataClassification).
		SetPriority(req.Priority).
		SetNeedsPublicIP(req.NeedsPublicIP).
		SetSourceIPWhitelist(req.SourceIPWhitelist).
		AddVersion(1)

	if req.ExpireAt != nil {
		update.SetExpireAt(*req.ExpireAt)
	}

	return update.Exec(ctx)
}

func (r *EntRepository) Delete(ctx context.Context, req *ServiceRequest) error {
	return r.client.ServiceRequest.UpdateOneID(req.ID).
		Where(
			servicerequest.TenantIDEQ(req.TenantID),
			servicerequest.DeletedAtIsNil(),
			servicerequest.VersionEQ(req.Version),
		).
		SetDeletedAt(time.Now()).
		AddVersion(1).
		Exec(ctx)
}

// GetApprovalWithClient 在事务内按「所属请求 + 层级 + pending」读取审批记录。
//
// tenantID 是纵深防御：调用点拿到的 requestID 来自已按租户收敛的请求，但审批
// 行本身带 tenant_id，带上该条件可避免上游一旦漏收敛就读到别家租户的审批记录
// （与同文件 UpdateApproval 的三守卫保持一致）。
//
// 非事务版 GetApproval 已删除：整个代码库只有本函数被使用，留一个不带租户条件
// 的同名变体只会让人误用。
func (r *EntRepository) GetApprovalWithClient(ctx context.Context, txc *ent.Client, requestID int, level int, tenantID int) (*ServiceRequestApproval, error) {
	app, err := txc.ServiceRequestApproval.Query().
		Where(servicerequestapproval.ServiceRequestIDEQ(requestID)).
		Where(servicerequestapproval.Level(level)).
		Where(servicerequestapproval.Status(ApprovalStatusPending)).
		Where(servicerequestapproval.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		return nil, err
	}
	return r.toDomainApproval(app), nil
}

// UpdateApproval 更新单条审批记录。补上租户隔离 + 所属请求 + pending 守卫，
// 与同文件 UpdateRequestAndApproval 的三守卫保持一致，避免越权/跨请求覆盖或重复标记。
func (r *EntRepository) UpdateApproval(ctx context.Context, approval *ServiceRequestApproval) error {
	update := r.client.ServiceRequestApproval.UpdateOneID(approval.ID).
		Where(
			servicerequestapproval.TenantIDEQ(approval.TenantID),
			servicerequestapproval.ServiceRequestIDEQ(approval.ServiceRequestID),
			servicerequestapproval.StatusEQ(ApprovalStatusPending),
			servicerequestapproval.VersionEQ(approval.Version),
		).
		SetStatus(approval.Status).
		SetAction(approval.Action).
		SetComment(approval.Comment).
		AddVersion(1)

	if approval.ApproverID != nil {
		update.SetApproverID(*approval.ApproverID)
	}
	if approval.ApproverName != "" {
		update.SetApproverName(approval.ApproverName)
	}
	if approval.ProcessedAt != nil {
		update.SetProcessedAt(*approval.ProcessedAt)
	}
	if approval.Node != nil {
		update.SetNode(approval.Node)
	}

	if err := update.Exec(ctx); err != nil {
		return approvalWriteResult(err)
	}
	return nil
}

func (r *EntRepository) UpdateApprovalWithClient(ctx context.Context, txc *ent.Client, approval *ServiceRequestApproval) error {
	update := txc.ServiceRequestApproval.UpdateOneID(approval.ID).
		Where(
			servicerequestapproval.TenantIDEQ(approval.TenantID),
			servicerequestapproval.ServiceRequestIDEQ(approval.ServiceRequestID),
			servicerequestapproval.StatusEQ(ApprovalStatusPending),
			servicerequestapproval.VersionEQ(approval.Version),
		).
		SetStatus(approval.Status).
		SetAction(approval.Action).
		SetComment(approval.Comment).
		AddVersion(1)

	if approval.ApproverID != nil {
		update.SetApproverID(*approval.ApproverID)
	}
	if approval.ApproverName != "" {
		update.SetApproverName(approval.ApproverName)
	}
	if approval.ProcessedAt != nil {
		update.SetProcessedAt(*approval.ProcessedAt)
	}
	if approval.Node != nil {
		update.SetNode(approval.Node)
	}

	if err := update.Exec(ctx); err != nil {
		return approvalWriteResult(err)
	}
	return nil
}

// ErrApprovalWriteConflict / ErrRequestWriteConflict：条件更新 0 行命中。
// 行在本事务内刚读过，命中失败几乎必然来自 version/status 谓词被并发推进，
// 调用方应重读合并（approval）或向调用者报冲突（request，涉 BPMN 不可自动重放）。
var (
	ErrApprovalWriteConflict = errors.New("approval row concurrently modified")
	ErrRequestWriteConflict  = errors.New("request row concurrently modified")
)

func approvalWriteResult(err error) error {
	if ent.IsNotFound(err) {
		return ErrApprovalWriteConflict
	}
	return err
}

func (r *EntRepository) UpdateRequestAndApproval(ctx context.Context, req *ServiceRequest, approval *ServiceRequestApproval) error {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Update Request
	reqUpdate := tx.ServiceRequest.UpdateOneID(req.ID).
		Where(
			servicerequest.TenantIDEQ(req.TenantID),
			servicerequest.DeletedAtIsNil(),
			servicerequest.VersionEQ(req.Version),
		).
		SetStatus(req.Status).
		SetCurrentLevel(req.CurrentLevel).
		AddVersion(1)
	if req.Status == SRStatusSecurityApproved {
		reqUpdate.SetApprovedAt(time.Now())
	}
	if err := reqUpdate.Exec(ctx); err != nil {
		if ent.IsNotFound(err) {
			return ErrRequestWriteConflict
		}
		return err
	}

	// Update Approval
	appUpdate := tx.ServiceRequestApproval.UpdateOneID(approval.ID).
		Where(
			servicerequestapproval.TenantIDEQ(req.TenantID),
			servicerequestapproval.ServiceRequestIDEQ(req.ID),
			servicerequestapproval.StatusEQ(ApprovalStatusPending),
			servicerequestapproval.VersionEQ(approval.Version),
		).
		SetStatus(approval.Status).
		SetAction(approval.Action).
		SetComment(approval.Comment).
		AddVersion(1)

	if approval.ApproverID != nil {
		appUpdate.SetApproverID(*approval.ApproverID)
	}
	if approval.ApproverName != "" {
		appUpdate.SetApproverName(approval.ApproverName)
	}
	if approval.ProcessedAt != nil {
		appUpdate.SetProcessedAt(*approval.ProcessedAt)
	}
	if approval.Node != nil {
		appUpdate.SetNode(approval.Node)
	}
	if err := appUpdate.Exec(ctx); err != nil {
		return approvalWriteResult(err)
	}

	return tx.Commit()
}

func (r *EntRepository) UpdateRequestAndApprovalWithClient(ctx context.Context, txc *ent.Client, req *ServiceRequest, approval *ServiceRequestApproval) error {
	reqUpdate := txc.ServiceRequest.UpdateOneID(req.ID).
		Where(
			servicerequest.TenantIDEQ(req.TenantID),
			servicerequest.DeletedAtIsNil(),
			servicerequest.VersionEQ(req.Version),
		).
		SetStatus(req.Status).
		SetCurrentLevel(req.CurrentLevel).
		AddVersion(1)
	if req.Status == SRStatusSecurityApproved {
		reqUpdate.SetApprovedAt(time.Now())
	}
	if err := reqUpdate.Exec(ctx); err != nil {
		if ent.IsNotFound(err) {
			return ErrRequestWriteConflict
		}
		return err
	}

	appUpdate := txc.ServiceRequestApproval.UpdateOneID(approval.ID).
		Where(
			servicerequestapproval.TenantIDEQ(req.TenantID),
			servicerequestapproval.ServiceRequestIDEQ(req.ID),
			servicerequestapproval.StatusEQ(ApprovalStatusPending),
			servicerequestapproval.VersionEQ(approval.Version),
		).
		SetStatus(approval.Status).
		SetAction(approval.Action).
		SetComment(approval.Comment).
		AddVersion(1)

	if approval.ApproverID != nil {
		appUpdate.SetApproverID(*approval.ApproverID)
	}
	if approval.ApproverName != "" {
		appUpdate.SetApproverName(approval.ApproverName)
	}
	if approval.ProcessedAt != nil {
		appUpdate.SetProcessedAt(*approval.ProcessedAt)
	}
	if approval.Node != nil {
		appUpdate.SetNode(approval.Node)
	}
	if err := appUpdate.Exec(ctx); err != nil {
		return approvalWriteResult(err)
	}
	return nil
}

// CancelPendingApprovals 作废请求下所有待审批步骤：请求取消后这些步骤不可能再被处理，
// 留着 pending 会让审批历史误显示为「仍在等待」。
func (r *EntRepository) CancelPendingApprovals(ctx context.Context, tenantID, requestID int) (int, error) {
	return r.client.ServiceRequestApproval.Update().
		Where(
			servicerequestapproval.TenantIDEQ(tenantID),
			servicerequestapproval.ServiceRequestIDEQ(requestID),
			servicerequestapproval.StatusEQ(ApprovalStatusPending),
		).
		SetStatus(ApprovalStatusCancelled).
		AddVersion(1).
		Save(ctx)
}

func (r *EntRepository) ListPendingApprovals(ctx context.Context, tenantID int, targetLevel int, requiredStatus, requesterDept string, page, size int) ([]*ServiceRequest, int, error) {
	approvalQuery := r.client.ServiceRequestApproval.Query().
		Where(
			servicerequestapproval.TenantIDEQ(tenantID),
			servicerequestapproval.StatusEQ(ApprovalStatusPending),
		)
	if targetLevel > 0 {
		approvalQuery = approvalQuery.Where(servicerequestapproval.LevelEQ(targetLevel))
	}
	pendingApprovals, err := approvalQuery.Select(servicerequestapproval.FieldServiceRequestID).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	requestIDs := make([]int, 0, len(pendingApprovals))
	seenRequestIDs := make(map[int]struct{}, len(pendingApprovals))
	for _, approval := range pendingApprovals {
		if _, exists := seenRequestIDs[approval.ServiceRequestID]; exists {
			continue
		}
		seenRequestIDs[approval.ServiceRequestID] = struct{}{}
		requestIDs = append(requestIDs, approval.ServiceRequestID)
	}
	if len(requestIDs) == 0 {
		return []*ServiceRequest{}, 0, nil
	}
	query := r.client.ServiceRequest.Query().
		Where(
			servicerequest.TenantID(tenantID),
			servicerequest.DeletedAtIsNil(),
			servicerequest.IDIn(requestIDs...),
		)
	// 页长归一的唯一所有者在 common：HTTP 侧已在入口夹紧，这里是 repair.go 这类
	// 非 HTTP 调用方的保底（其 size=500 同样按平台 MaxPageSize 收敛）。
	page, size = common.ValidatePagination(page, size)

	if targetLevel > 0 {
		query = query.Where(
			servicerequest.CurrentLevel(targetLevel),
			servicerequest.Status(requiredStatus),
		)
		if requesterDept != "" {
			users, err := r.client.User.Query().
				Where(user.TenantIDEQ(tenantID), user.ActiveEQ(true), user.DepartmentEQ(requesterDept)).
				Select(user.FieldID).
				All(ctx)
			if err != nil {
				return nil, 0, err
			}
			requesterIDs := make([]int, 0, len(users))
			for _, item := range users {
				requesterIDs = append(requesterIDs, item.ID)
			}
			if len(requesterIDs) == 0 {
				return []*ServiceRequest{}, 0, nil
			}
			query = query.Where(servicerequest.RequesterIDIn(requesterIDs...))
		}
	} else {
		// Admin/Super Admin: See all active pending states
		// This logic mimics the original service
		query = query.Where(servicerequest.StatusIn(
			"submitted",
			"manager_approved",
			"it_approved",
		))
	}

	total, err := query.Count(ctx)
	if err != nil {
		return nil, 0, err
	}

	rows, err := query.
		Order(
			ent.Desc(servicerequest.FieldCreatedAt),
			ent.Asc(servicerequest.FieldID),
		).
		Offset((page - 1) * size).
		Limit(size).
		All(ctx)
	if err != nil {
		return nil, 0, err
	}

	results := make([]*ServiceRequest, len(rows))
	for i, row := range rows {
		results[i] = r.toDomain(row)
	}
	return results, total, nil
}

// ListApproverPendingRequests 返回 actor 本人真正能审批的请求。
// 除管理员外不再按「角色→层级」猜测范围：逐条比对当前待审层 approver_ids，
// 名单缺失时才回退遗留的角色/部门兜底，口径与 checkEligibility 一致。
func (r *EntRepository) ListApproverPendingRequests(ctx context.Context, tenantID, actorID int, actorRole, actorDept string, page, size int) ([]*ServiceRequest, int, error) {
	approvals, err := r.client.ServiceRequestApproval.Query().
		Where(
			servicerequestapproval.TenantIDEQ(tenantID),
			servicerequestapproval.StatusEQ(ApprovalStatusPending),
		).
		All(ctx)
	if err != nil {
		return nil, 0, err
	}
	if len(approvals) == 0 {
		return []*ServiceRequest{}, 0, nil
	}

	requestIDs := make([]int, 0, len(approvals))
	seen := make(map[int]struct{}, len(approvals))
	for _, approval := range approvals {
		if _, exists := seen[approval.ServiceRequestID]; exists {
			continue
		}
		seen[approval.ServiceRequestID] = struct{}{}
		requestIDs = append(requestIDs, approval.ServiceRequestID)
	}

	rows, err := r.client.ServiceRequest.Query().
		Where(
			servicerequest.TenantID(tenantID),
			servicerequest.DeletedAtIsNil(),
			servicerequest.IDIn(requestIDs...),
		).
		All(ctx)
	if err != nil {
		return nil, 0, err
	}
	byID := make(map[int]*ent.ServiceRequest, len(rows))
	requesterIDs := make([]int, 0, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
		requesterIDs = append(requesterIDs, row.RequesterID)
	}
	deptByRequester, err := r.userDepartments(ctx, tenantID, requesterIDs)
	if err != nil {
		return nil, 0, err
	}

	matched := make([]*ent.ServiceRequest, 0, len(rows))
	added := make(map[int]struct{}, len(rows))
	for _, approval := range approvals {
		request := byID[approval.ServiceRequestID]
		if request == nil || request.CurrentLevel != approval.Level {
			continue
		}
		if request.Status != srApprovalStageStatus(approval.Level) {
			continue
		}
		if !approvalActionableBy(r.toDomainApproval(approval), actorID, actorRole, actorDept, deptByRequester[request.RequesterID]) {
			continue
		}
		if _, exists := added[request.ID]; exists {
			continue
		}
		added[request.ID] = struct{}{}
		matched = append(matched, request)
	}

	sort.Slice(matched, func(i, j int) bool {
		if matched[i].CreatedAt.Equal(matched[j].CreatedAt) {
			return matched[i].ID < matched[j].ID
		}
		return matched[i].CreatedAt.After(matched[j].CreatedAt)
	})

	page, size = common.ValidatePagination(page, size)
	total := len(matched)
	start := (page - 1) * size
	if start > total {
		start = total
	}
	end := start + size
	if end > total {
		end = total
	}
	results := make([]*ServiceRequest, 0, end-start)
	for _, row := range matched[start:end] {
		results = append(results, r.toDomain(row))
	}
	return results, total, nil
}

func (r *EntRepository) userDepartments(ctx context.Context, tenantID int, userIDs []int) (map[int]string, error) {
	out := make(map[int]string, len(userIDs))
	if len(userIDs) == 0 {
		return out, nil
	}
	users, err := r.client.User.Query().
		Where(user.TenantIDEQ(tenantID), user.IDIn(userIDs...)).
		Select(user.FieldID, user.FieldDepartment).
		All(ctx)
	if err != nil {
		return nil, err
	}
	for _, item := range users {
		out[item.ID] = item.Department
	}
	return out, nil
}

// approvalActionableBy 与 checkEligibility 同一口径：会签中已投票的人不再收到待办；
// approver_ids 非空时只认名单成员；名单缺失时才回退遗留「步骤→角色」兜底。
func approvalActionableBy(approval *ServiceRequestApproval, actorID int, actorRole, actorDept, requesterDept string) bool {
	if nodeUserListContains(approval.Node, "approved_ids", actorID) {
		return false
	}
	if approval.ApproverID != nil && *approval.ApproverID == actorID {
		return true
	}
	if ids, ok := approval.Node["approver_ids"].([]interface{}); ok && len(ids) > 0 {
		return nodeApproverContains(approval.Node, actorID)
	}
	switch approval.Step {
	case ApprovalStepManager:
		return actorRole == RoleManager && actorDept != "" && strings.EqualFold(actorDept, requesterDept)
	case ApprovalStepIT:
		return actorRole == RoleITAdmin || actorRole == RoleAgent || actorRole == RoleTechnician
	case ApprovalStepSecurity:
		return actorRole == RoleSecAdmin
	}
	return false
}

// Helper to get User department (needed for filtering)
// Note: This leaks abstraction slightly by querying User, but practical.
func (r *EntRepository) GetUserContext(ctx context.Context, userID, tenantID int) (string, string, error) {
	u, err := r.client.User.Query().
		Where(user.IDEQ(userID), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).
		Only(ctx)
	if err != nil {
		return "", "", err
	}
	return u.Department, u.Name, nil
}

// FindActiveUsersByRole 查找租户内指定角色的活跃用户；department 非空时优先返回同部门用户。
// 用于服务请求审批人自动分配。
// 角色匹配取双数据源并集：user_roles M2M 边（roles.code，与 cc_handler 对齐的
// 正确数据模型）∪ users.role 单字段枚举（存量主角色）。只查枚举时，
// it_admin/security_admin 等词表不在枚举内的角色恒查不到人，三级审批退回 super_admin。
func (r *EntRepository) FindActiveUsersByRole(ctx context.Context, tenantID int, role, department string) ([]int, error) {
	query := r.client.User.Query().
		Where(
			user.TenantIDEQ(tenantID),
			user.ActiveEQ(true),
			user.Or(
				user.RoleEQ(user.Role(role)),
				user.HasRolesWith(
					entrole.CodeEQ(role),
					entrole.TenantIDEQ(tenantID),
				),
			),
		)

	// 如果指定了部门，优先返回同部门用户
	if department != "" {
		query = query.Where(user.DepartmentEQ(department))
	}

	users, err := query.Select(user.FieldID).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("querying users by role: %w", err)
	}

	ids := make([]int, len(users))
	for i, u := range users {
		ids[i] = u.ID
	}
	return ids, nil
}
