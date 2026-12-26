package service

import (
	"context"
	"fmt"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"itsm-backend/common"
	"itsm-backend/common/tenantctx"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/tenant"
	"itsm-backend/ent/ticket"
	"itsm-backend/ent/user"
	"itsm-backend/internal/commandbus"

	"go.uber.org/zap"
)

type TenantService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

func NewTenantService(client *ent.Client, logger *zap.SugaredLogger) *TenantService {
	return &TenantService{
		client: client,
		logger: logger,
	}
}

// BaselineSystemAccountPrefix 标识产品基线安装的归属账号（不可登录）。
// 租户生命周期（如删除守卫）需要把它与真实用户区分开。
const BaselineSystemAccountPrefix = "system-baseline-"

// validateTenantStatusChange 是租户生命周期统一状态机（P0-B1，V13.1）。
//
// 契约（HTTP 语义）：
//   - target == deleted → 409：经普通更新入口发起删除 = 走错门的删除请求，
//     与「删除必须经 DELETE /tenants/:id（带仍有用户守卫+审计）」的资源状态冲突，
//     与 DELETE 用户守卫同为 409。此前 UpdateTenant（PUT /tenants/:id）对 status
//     无白名单，DTO binding 又允许 deleted，导致有真实用户的租户被普通 PUT
//     直接软删除（守卫被绕过）。
//   - target 为其它非法值 → 400：纯参数错误（HTTP 边界 binding 通常先拦，
//     这里是 service 层纵深防御）。
//   - current == deleted → 409：deleted 是终态，已删除租户禁止任何状态变更
//     （普通 PUT 与专用 status 接口此前均可把 deleted 租户改回 active，非法恢复）。
//
// 返回 BusinessError，handler 经 FailWithErr/classifyError 透传状态码。
func validateTenantStatusChange(current, target string) error {
	if target == "deleted" {
		return common.NewBusinessError(common.ConflictCode,
			"删除租户请走 DELETE /tenants/:id（普通更新入口禁止直写 deleted）", target)
	}
	switch target {
	case "active", "suspended", "expired":
	default:
		return common.NewBusinessError(common.ParamErrorCode,
			fmt.Sprintf("无效的租户状态: %s（允许值: active/suspended/expired）", target), target)
	}
	if current == "deleted" {
		return common.NewBusinessError(common.ConflictCode,
			"租户已删除，禁止变更状态（终态不可恢复）", fmt.Sprintf("currentStatus=%s", current))
	}
	return nil
}

// CreateTenant 创建租户，并在同一事务中投递产品基线安装命令。
// 命令入队失败必须回滚租户创建：否则会留下一个"存在但不可用"的租户
// （无角色/权限/菜单），且没有可追踪的补装入口。
func (s *TenantService) CreateTenant(ctx context.Context, req *dto.CreateTenantRequest) (*ent.Tenant, error) {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		s.logger.Errorf("开启租户创建事务失败: %v", err)
		return nil, fmt.Errorf("开启租户创建事务失败: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	// 查重在事务内做：原先在事务外 Exist，查重通过后另一并发请求可插入同 code，
	// Save 撞 tenants_code_key 唯一索引被 handler 分类成 500。事务内重查消灭常见
	// 窗口，残余并发窗口由 Save 的 ConstraintError 显式映射为 409。
	exists, err := tx.Tenant.Query().
		Where(tenant.CodeEQ(req.Code)).
		Exist(ctx)
	if err != nil {
		s.logger.Errorf("检查租户代码失败: %v", err)
		return nil, fmt.Errorf("检查租户代码失败: %w", err)
	}
	if exists {
		return nil, common.NewBusinessError(common.ConflictCode, "租户代码已存在", req.Code)
	}

	// 创建租户
	// P0-B1：创建即删除（status=deleted）必须拒绝——删除只能经 DeleteTenant
	// 专用路径，否则绕过「仍有用户拒绝删除」守卫与审计语义（与更新入口同源收口）。
	if defaultTenantStatus(req.Status) == "deleted" {
		return nil, common.NewBusinessError(common.ParamErrorCode,
			"租户不得以 deleted 状态创建；删除请通过 DELETE /tenants/:id 执行", req.Code)
	}
	tenantEntity, err := tx.Tenant.
		Create().
		SetName(req.Name).
		SetCode(req.Code).
		SetNillableDomain(req.Domain).
		SetType(tenant.Type(req.Type)).
		SetStatus(defaultTenantStatus(req.Status)).
		SetNillableExpiresAt(req.ExpiresAt).
		SetNillableParentTenantID(req.ParentTenantID).
		SetNillableMspProviderID(req.MSPProviderID).
		SetNillablePlanCode(req.PlanCode).
		SetNillableBillingEnabled(req.BillingEnabled).
		SetNillableCostCenterCode(req.CostCenterCode).
		SetNillableLegalEntityCode(req.LegalEntityCode).
		SetNillableCurrency(req.Currency).
		SetNillableServiceTier(req.ServiceTier).
		SetNillableOwnerContact(req.OwnerContact).
		Save(ctx)
	if err != nil {
		s.logger.Errorf("创建租户失败: %v", err)
		if ent.IsConstraintError(err) {
			return nil, common.NewBusinessError(common.ConflictCode, "租户代码已存在", req.Code)
		}
		return nil, fmt.Errorf("创建租户失败: %w", err)
	}

	// 幂等键以租户创建事件为身份：每个租户只安装一次产品基线，
	// 重复请求会被 outbox 去重，而不是绕过重复保护再装一遍。
	// 命令行归属目标租户，而本请求运行在操作者租户上下文里：这是
	// 跨租户系统任务，必须用显式 system context 并留审计（否则租户写
	// 护栏按跨租户插入拦截，开通接口整体 500）。
	enqueueCtx := tenantctx.SystemContext(
		ctx,
		"tenant:create",
		fmt.Sprintf("enqueue baseline install command for tenant %s (%d)", tenantEntity.Code, tenantEntity.ID),
	)
	if _, err := commandbus.EnqueueTx(enqueueCtx, tx, commandbus.EnqueueRequest{
		TenantID:       tenantEntity.ID,
		CommandType:    commandbus.CommandTenantBootstrapInstall,
		AggregateType:  "tenant",
		AggregateID:    tenantEntity.ID,
		IdempotencyKey: fmt.Sprintf("tenant:%d:bootstrap:install:initial", tenantEntity.ID),
		Payload:        map[string]interface{}{"occurrence": "initial"},
		MaxAttempts:    5,
	}); err != nil {
		s.logger.Errorf("入队租户基线安装命令失败: %v", err)
		return nil, fmt.Errorf("入队租户基线安装命令失败: %w", err)
	}

	if err := tx.Commit(); err != nil {
		s.logger.Errorf("提交租户创建事务失败: %v", err)
		return nil, fmt.Errorf("提交租户创建事务失败: %w", err)
	}
	committed = true

	s.logger.Infof("成功创建租户: %s (%s)，产品基线安装已入队", tenantEntity.Name, tenantEntity.Code)
	return tenantEntity, nil
}

// GetTenantByCode 根据代码获取租户
func (s *TenantService) GetTenantByCode(ctx context.Context, code string) (*ent.Tenant, error) {
	tenantEntity, err := s.client.Tenant.
		Query().
		Where(tenant.CodeEQ(code)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("租户不存在: %s", code)
		}
		s.logger.Errorf("查询租户失败: %v", err)
		return nil, fmt.Errorf("查询租户失败: %w", err)
	}
	return tenantEntity, nil
}

// lockTenantRowTx 在事务内以 SELECT ... FOR UPDATE 锁定租户行并加载当前实体。
//
// P0-B2 统一并发控制协议的串行化点：删除、状态变更、恢复与「守卫资源（用户）
// 创建」都先取同一把租户行锁，再在锁内复检生命周期状态，最后在同一事务提交。
// 行级锁等待在 pg_locks 里是 transactionid/tuple 锁——即删除守卫与终写之间的
// 竞争窗口被锁跨度闭合，check-then-act 不再可能被并发插入穿透。
//
// SQLite（单元测试内存库）不支持 FOR UPDATE，与 process_guard.go 同款按
// Dialect 门控：单测走普通读，真实 PG 守卫（tenant_lifecycle_concurrency_postgres_test.go）
// 验证锁语义。
func lockTenantRowTx(ctx context.Context, txClient *ent.Client, tenantID int) (*ent.Tenant, error) {
	return txClient.Tenant.Query().
		Where(tenant.ID(tenantID), func(sel *entsql.Selector) {
			if sel.Dialect() == dialect.Postgres {
				sel.ForUpdate()
			}
		}).
		First(ctx)
}

// UpdateTenantStatus 更新租户状态。
// P0-B1：白名单并入统一状态机 validateTenantStatusChange——目标值仅
// active/suspended/expired（deleted 必须走 DeleteTenant 守卫路径），
// 且 deleted 是终态，非 active 租户不得经此接口恢复。
// P0-B2：事务 + 租户行锁 + 锁内复检——「First 快照合法 → 删除并发提交 →
// 恢复覆盖复活」的窗口被锁跨度闭合。
func (s *TenantService) UpdateTenantStatus(ctx context.Context, tenantID int, status string) error {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		s.logger.Errorf("开启租户状态变更事务失败: %v", err)
		return fmt.Errorf("开启租户状态变更事务失败: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	existing, err := lockTenantRowTx(ctx, tx.Client(), tenantID)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("租户不存在: %d", tenantID)
		}
		s.logger.Errorf("检查租户失败: %v", err)
		return fmt.Errorf("检查租户失败: %w", err)
	}
	if err := validateTenantStatusChange(existing.Status, status); err != nil {
		return err
	}

	if err := tx.Tenant.
		UpdateOneID(tenantID).
		SetStatus(status).
		SetUpdatedAt(time.Now()).
		Exec(ctx); err != nil {
		s.logger.Errorf("更新租户状态失败: %v", err)
		return fmt.Errorf("更新租户状态失败: %w", err)
	}

	if err := tx.Commit(); err != nil {
		s.logger.Errorf("提交租户状态变更失败: %v", err)
		return fmt.Errorf("提交租户状态变更失败: %w", err)
	}
	committed = true

	s.logger.Infof("成功更新租户状态: %d -> %s", tenantID, status)
	return nil
}

// ListTenants 获取租户列表
func (s *TenantService) ListTenants(ctx context.Context, req *dto.ListTenantsRequest) ([]*ent.Tenant, int, error) {
	query := s.client.Tenant.Query()

	// 状态过滤
	if req.Status != "" {
		query = query.Where(tenant.StatusEQ(req.Status))
	}

	// 类型过滤
	if req.Type != "" {
		query = query.Where(tenant.TypeEQ(tenant.Type(req.Type)))
	}

	// 搜索过滤
	if req.Search != "" {
		query = query.Where(
			tenant.Or(
				tenant.NameContains(req.Search),
				tenant.CodeContains(req.Search),
				tenant.DomainContains(req.Search),
			),
		)
	}

	// 获取总数
	total, err := query.Count(ctx)
	if err != nil {
		s.logger.Errorf("获取租户总数失败: %v", err)
		return nil, 0, fmt.Errorf("获取租户总数失败: %w", err)
	}

	// 分页查询
	tenants, err := query.
		Offset((req.Page-1)*req.PageSize).
		Limit(req.PageSize).
		Order(ent.Desc(tenant.FieldCreatedAt), ent.Desc(tenant.FieldID)).
		All(ctx)
	if err != nil {
		s.logger.Errorf("获取租户列表失败: %v", err)
		return nil, 0, fmt.Errorf("获取租户列表失败: %w", err)
	}

	return tenants, total, nil
}

// TenantUsageStats 批量返回若干租户的资源使用读数（缺陷 O8）。
//
// 背景：`/admin/tenants` 的「资源使用 N 用户 N 工单」列此前恒为 0——前端读了
// `userCount` / `ticketCount` 两个字段，但后端 DTO 里根本没有这两个字段，
// 列表服务也只查 tenants 表、不做任何聚合，前端 `|| 0` 把 undefined 吞成 0。
//
// 口径与实现要点：
//  1. 按租户分组一次查出，**不是**每个租户两次 COUNT——租户表通常只有个位数到
//     几十行，但 N 租户 × 2 查询在列表轮询下会放大成 N×2 次往返。
//  2. 用户数排除软删（`users.deleted_at` 非空 = 已删除，见 database/softdelete.go）；
//     停用（active=false）仍计入「资源使用」，因为它占着席位。
//  3. 工单数同样受软删拦截器约束，与列表页看到的工单口径一致。
//  4. 返回 map 只包含**查到了数据**的租户；调用方不得把缺失当成 0——
//     那正是本轮要修的口径错误。聚合失败整体返回 error，由调用方决定是否降级为
//     「不披露」（而不是伪造 0）。
func (s *TenantService) TenantUsageStats(ctx context.Context, tenantIDs []int) (map[int]dto.TenantUsageStat, error) {
	stats := make(map[int]dto.TenantUsageStat, len(tenantIDs))
	if len(tenantIDs) == 0 {
		return stats, nil
	}

	// 用户数：按 tenant_id 分组计数
	type userGroupRow struct {
		TenantID int `json:"tenant_id"`
		Count    int `json:"count"`
	}
	userRows := make([]userGroupRow, 0, len(tenantIDs))
	err := s.client.User.Query().
		Where(user.TenantIDIn(tenantIDs...)).
		GroupBy(user.FieldTenantID).
		Aggregate(ent.Count()).
		Scan(ctx, &userRows)
	if err != nil {
		s.logger.Errorf("聚合租户用户数失败: %v", err)
		return nil, fmt.Errorf("聚合租户用户数失败: %w", err)
	}
	for _, row := range userRows {
		stat := stats[row.TenantID]
		stat.UserCount = row.Count
		stats[row.TenantID] = stat
	}

	// 工单数：按 tenant_id 分组计数
	type ticketGroupRow struct {
		TenantID int `json:"tenant_id"`
		Count    int `json:"count"`
	}
	ticketRows := make([]ticketGroupRow, 0, len(tenantIDs))
	err = s.client.Ticket.Query().
		Where(ticket.TenantIDIn(tenantIDs...)).
		GroupBy(ticket.FieldTenantID).
		Aggregate(ent.Count()).
		Scan(ctx, &ticketRows)
	if err != nil {
		s.logger.Errorf("聚合租户工单数失败: %v", err)
		return nil, fmt.Errorf("聚合租户工单数失败: %w", err)
	}
	for _, row := range ticketRows {
		stat := stats[row.TenantID]
		stat.TicketCount = row.Count
		stats[row.TenantID] = stat
	}

	return stats, nil
}

// GetTenant 获取租户详情
func (s *TenantService) GetTenant(ctx context.Context, tenantID int) (*ent.Tenant, error) {
	tenantEntity, err := s.client.Tenant.
		Query().
		Where(tenant.ID(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("租户不存在: %d", tenantID)
		}
		s.logger.Errorf("查询租户失败: %v", err)
		return nil, fmt.Errorf("查询租户失败: %w", err)
	}
	return tenantEntity, nil
}

// UpdateTenant 更新租户。
// P0-B1：deleted 是终态，已删除租户的一切写操作拒绝；status 变更必须过
// 统一状态机（目标白名单 + 终态守卫），堵住普通更新入口绕过专用删除守卫的路径。
// P0-B2：事务 + 租户行锁 + 锁内复检，与删除/恢复同协议（同一把锁、同一顺序）。
func (s *TenantService) UpdateTenant(ctx context.Context, tenantID int, req *dto.UpdateTenantRequest) (*ent.Tenant, error) {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		s.logger.Errorf("开启租户更新事务失败: %v", err)
		return nil, fmt.Errorf("开启租户更新事务失败: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	// 加载并锁定当前实体：状态机需要 current；锁内复检消除 deleted 拒改守卫的
	// check-then-act 窗口。
	tenantEntity, err := lockTenantRowTx(ctx, tx.Client(), tenantID)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("租户不存在: %d", tenantID)
		}
		s.logger.Errorf("检查租户失败: %v", err)
		return nil, fmt.Errorf("检查租户失败: %w", err)
	}
	if tenantEntity.Status == "deleted" {
		return nil, common.NewBusinessError(common.ConflictCode,
			"租户已删除，禁止修改", fmt.Sprintf("tenantId=%d", tenantID))
	}
	if req.Status != nil && *req.Status != "" {
		if err := validateTenantStatusChange(tenantEntity.Status, *req.Status); err != nil {
			return nil, err
		}
	}

	// 构建更新操作
	update := tx.Client().Tenant.UpdateOneID(tenantID).SetUpdatedAt(time.Now())

	if req.Name != nil && *req.Name != "" {
		update = update.SetName(*req.Name)
	}
	if req.Domain != nil {
		update = update.SetNillableDomain(req.Domain)
	}
	if req.Type != nil && *req.Type != "" {
		update = update.SetType(tenant.Type(*req.Type))
	}
	if req.Status != nil && *req.Status != "" {
		update = update.SetStatus(*req.Status)
	}
	if req.ExpiresAt != nil {
		update = update.SetNillableExpiresAt(req.ExpiresAt)
	}
	if req.ParentTenantID != nil {
		update = update.SetNillableParentTenantID(req.ParentTenantID)
	}
	if req.MSPProviderID != nil {
		update = update.SetNillableMspProviderID(req.MSPProviderID)
	}
	if req.PlanCode != nil {
		update = update.SetNillablePlanCode(req.PlanCode)
	}
	if req.BillingEnabled != nil {
		update = update.SetNillableBillingEnabled(req.BillingEnabled)
	}
	if req.CostCenterCode != nil {
		update = update.SetNillableCostCenterCode(req.CostCenterCode)
	}
	if req.LegalEntityCode != nil {
		update = update.SetNillableLegalEntityCode(req.LegalEntityCode)
	}
	if req.Currency != nil {
		update = update.SetNillableCurrency(req.Currency)
	}
	if req.ServiceTier != nil {
		update = update.SetNillableServiceTier(req.ServiceTier)
	}
	if req.OwnerContact != nil {
		update = update.SetNillableOwnerContact(req.OwnerContact)
	}

	tenantEntity, err = update.Save(ctx)
	if err != nil {
		s.logger.Errorf("更新租户失败: %v", err)
		return nil, fmt.Errorf("更新租户失败: %w", err)
	}

	if err := tx.Commit(); err != nil {
		s.logger.Errorf("提交租户更新失败: %v", err)
		return nil, fmt.Errorf("提交租户更新失败: %w", err)
	}
	committed = true

	s.logger.Infof("成功更新租户: %d", tenantID)
	return tenantEntity, nil
}

// DeleteTenant 删除租户
// 安全约束：走软删除以保留审计痕迹，状态置为 deleted。下游数据由后台清理任务接管，
// 业务要求 上层调用在执行前必须确保租户已处于无活跃用户的状态，否则拒绝。
func (s *TenantService) DeleteTenant(ctx context.Context, tenantID int) error {
	// P0-B2：事务 + 租户行锁 + 锁内复检。此前「Count 用户守卫」与「SetStatus
	// deleted」是两条独立自动提交语句，守卫通过后、终写之前并发提交的用户创建
	// 会造成「带真实用户的已删除租户」（孤儿数据）。锁跨度闭合该窗口：并发开户
	// 路径（UserService.createUser）在同一协议下先取同一把租户行锁。
	tx, err := s.client.Tx(ctx)
	if err != nil {
		s.logger.Errorf("开启租户删除事务失败: %v", err)
		return fmt.Errorf("开启租户删除事务失败: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	// 锁定并加载当前实体：deleted 是终态，重复删除幂等拒绝（不再二次刷审计）。
	tenantEntity, err := lockTenantRowTx(ctx, tx.Client(), tenantID)
	if err != nil {
		if ent.IsNotFound(err) {
			return common.NewBusinessError(common.NotFoundCode, "租户不存在或已被删除", fmt.Sprintf("tenantId=%d", tenantID))
		}
		s.logger.Errorf("检查租户失败: %v", err)
		return fmt.Errorf("检查租户失败: %w", err)
	}
	if tenantEntity.Status == "deleted" {
		return common.NewBusinessError(common.ConflictCode,
			"租户已删除，无需重复删除", fmt.Sprintf("tenantId=%d", tenantID))
	}

	// 检查租户下是否有真实用户（锁内复检）。产品基线安装的 system-baseline-* 账号
	// 不可登录，只是模板行的审计归属，不应阻止租户删除（否则开通过基线的
	// 租户永远删不掉）。
	userCount, err := tx.Client().User.Query().
		Where(
			user.TenantIDEQ(tenantID),
			user.Not(user.UsernameHasPrefix(BaselineSystemAccountPrefix)),
		).
		Count(ctx)
	if err != nil {
		s.logger.Errorf("检查租户用户失败: %v", err)
		return fmt.Errorf("检查租户用户失败: %w", err)
	}
	if userCount > 0 {
		// 业务拒绝（仍有真实用户）必须具备 4xx 语义，否则 API 会把可预期的
		// 前置条件失败报成 500「操作失败」，运维无法区分配置问题与服务端故障。
		return common.NewBusinessError(common.ConflictCode, "租户下还有用户，无法删除", fmt.Sprintf("userCount=%d", userCount))
	}

	if err := tx.Tenant.UpdateOneID(tenantID).
		SetStatus("deleted").
		SetUpdatedAt(time.Now()).
		Exec(ctx); err != nil {
		s.logger.Errorf("软删除租户失败: %v", err)
		return fmt.Errorf("删除租户失败: %w", err)
	}

	if err := tx.Commit(); err != nil {
		s.logger.Errorf("提交租户删除失败: %v", err)
		return fmt.Errorf("删除租户失败: %w", err)
	}
	committed = true

	s.logger.Infow(
		"tenant soft-deleted",
		"tenant_id", tenantID,
		"action", "tenant.delete",
	)
	return nil
}

func defaultTenantStatus(status *string) string {
	if status == nil || *status == "" {
		return "active"
	}
	return *status
}
