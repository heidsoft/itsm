package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/approvalchain"
	"itsm-backend/ent/schema"

	"go.uber.org/zap"
)

type ApprovalChainService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

func NewApprovalChainService(client *ent.Client, logger *zap.SugaredLogger) *ApprovalChainService {
	return &ApprovalChainService{
		client: client,
		logger: logger,
	}
}

// validateApprovalChainReadiness 在审批链写库前校验 chain[].Role 中 group:<name> 步骤能否解析出审批人。
//
// 判据与流程定义发布守卫 validatePublishApprovalReadiness 同源：复用 approversForGroupName，
// 严格对齐运行时 ExpandGroupsToUsers（组存在只取成员、不回退角色；组不存在才同名角色回退）。
// 只在目标状态为 active 时校验——运行时 FindActiveChainByEntityType 只加载 active 链，
// inactive 草稿允许先保存后补成员。查询报错一律失败关闭，不因异常而放行。
func validateApprovalChainReadiness(ctx context.Context, client *ent.Client, tenantID int, steps []schema.ApprovalChainStep) error {
	if client == nil || tenantID <= 0 {
		return nil
	}
	var parts []string
	for _, step := range steps {
		role := step.Role
		// 判定口径与运行时 resolveChainApprovers 严格一致：按首个冒号拆 type/value，
		// 只认 type=="group"，不做整体 TrimSpace。此前用 TrimSpace+HasPrefix 会把
		// " group:x" 这类 type 带空格的写法误判为组引用并放行，而运行时按 type=" group"
		// 走 default 当角色名解析出 0 审批人 —— 守卫「假就绪」缺口（V3.0 第 8 轮审计发现）。
		idx := strings.Index(role, ":")
		if idx <= 0 {
			continue // 无 type: 前缀（纯角色名/空值），与运行时 default 分支一致，非组引用
		}
		assigneeType, assigneeValue := role[:idx], role[idx+1:]
		if assigneeType != "group" {
			// type 因首尾空格不匹配（如 " group" / "group "）时，运行时无法当组解析，
			// 明确拦截并给出可操作诊断，避免链生效后静默死锁；其他 type（role/dept_manager 等）
			// 保持既有「非组步骤跳过」语义，不误伤按角色配置的审批链。
			trimmedType := strings.TrimSpace(assigneeType)
			if trimmedType == "group" {
				parts = append(parts, fmt.Sprintf(
					"第 %d 级审批人写法 [%s] 的组标识含多余空格，运行时无法识别为组引用，请改为 group:<组名>",
					step.Level, role,
				))
			} else if strings.EqualFold(trimmedType, "group") {
				// V3.0 第 20 轮：大小写变形（Group:/GROUP:/gRoUp:）与空格畸形同源——
				// 运行时 switch assigneeType 精确匹配 "group"，大小写不符走 default
				// 当角色名解析出 0 审批人；旧守卫 TrimSpace 也不匹配于是跳过，假就绪。
				parts = append(parts, fmt.Sprintf(
					"第 %d 级审批人写法 [%s] 的组标识大小写不符，运行时无法识别为组引用，请改为 group:<组名>",
					step.Level, role,
				))
			}
			continue
		}
		names := splitApprovalCSVTokens(assigneeValue)
		if len(names) == 0 {
			// V3.0 第 20 轮：group: 后没有任何有效组名时 token 列表为空，
			// 旧守卫的 for range 直接跳过整级 → 放行；运行时展开同样拿到 0 人，
			// 链生效后必填层静默死锁。这里按同一「假就绪」口径显式 409。
			parts = append(parts, fmt.Sprintf(
				"第 %d 级审批人写法 [%s] 的 group: 后未指定有效组名，运行时无法解析出审批人",
				step.Level, role,
			))
			continue
		}
		for _, name := range names {
			hasApprover, reason, err := approversForGroupName(ctx, client, tenantID, name)
			if err != nil {
				return common.NewAppError(
					common.ErrCodeConflict,
					"审批链审批人就绪校验失败："+err.Error()+"；请修正审批链后重试。",
					http.StatusConflict, nil,
				)
			}
			if hasApprover {
				continue
			}
			parts = append(parts, fmt.Sprintf("第 %d 级候选组 [%s] 解析不到任何审批人（%s）", step.Level, name, reason))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return common.NewAppError(
		common.ErrCodeConflict,
		fmt.Sprintf("审批链审批人就绪校验失败：%s。请为该组添加成员，或改用有成员的角色/组后再启用。", strings.Join(parts, "；")),
		http.StatusConflict, nil,
	)
}

// CreateApprovalChain 创建审批链
func (s *ApprovalChainService) CreateApprovalChain(ctx context.Context, req *dto.ApprovalChainRequest, tenantID int) (*ent.ApprovalChain, error) {
	// Convert DTO steps to schema steps
	chainSteps := make([]schema.ApprovalChainStep, len(req.Chain))
	for i, step := range req.Chain {
		chainSteps[i] = schema.ApprovalChainStep{
			Level:               step.Level,
			ApproverID:          step.ApproverID,
			Role:                step.Role,
			Name:                step.Name,
			IsRequired:          step.IsRequired,
			ApprovalType:        step.ApprovalType,
			Threshold:           step.Threshold,
			FallbackAction:      step.FallbackAction,
			FallbackApproverID:  step.FallbackApproverID,
			FallbackRole:        step.FallbackRole,
			ConditionPriorities: step.ConditionPriorities,
			ConditionAmountMin:  step.ConditionAmountMin,
			ConditionAmountMax:  step.ConditionAmountMax,
		}
	}

	status := "active"
	if req.Status != "" {
		status = req.Status
	}

	// 激活态审批链会被 FindActiveChainByEntityType 选中并进入运行时解析；
	// 空审批组在此刻必须阻断，否则任务创建后永远无人可批且无报错。
	if status == "active" {
		if err := validateApprovalChainReadiness(ctx, s.client, tenantID, chainSteps); err != nil {
			return nil, err
		}
	}

	entity, err := s.client.ApprovalChain.Create().
		SetName(req.Name).
		SetDescription(req.Description).
		SetEntityType(req.EntityType).
		SetChain(chainSteps).
		SetStatus(status).
		SetTenantID(tenantID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		s.logger.Errorf("创建审批链失败: %v", err)
		return nil, fmt.Errorf("创建审批链失败: %w", err)
	}

	return entity, nil
}

// GetApprovalChain 获取审批链
func (s *ApprovalChainService) GetApprovalChain(ctx context.Context, id int, tenantID int) (*ent.ApprovalChain, error) {
	entity, err := s.client.ApprovalChain.Query().
		Where(approvalchain.ID(id)).
		Where(approvalchain.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("审批链不存在: %d", id)
		}
		s.logger.Errorf("获取审批链失败: %v", err)
		return nil, fmt.Errorf("获取审批链失败: %w", err)
	}
	return entity, nil
}

// ListApprovalChains 获取审批链列表
func (s *ApprovalChainService) ListApprovalChains(ctx context.Context, tenantID int, entityType, status, name string, page, pageSize int) ([]*ent.ApprovalChain, int, error) {
	query := s.client.ApprovalChain.Query().
		Where(approvalchain.TenantIDEQ(tenantID))

	if entityType != "" {
		query = query.Where(approvalchain.EntityTypeEQ(entityType))
	}
	if status != "" {
		query = query.Where(approvalchain.StatusEQ(status))
	}
	if name != "" {
		query = query.Where(approvalchain.NameContainsFold(name))
	}

	total, err := query.Count(ctx)
	if err != nil {
		s.logger.Errorf("获取审批链总数失败: %v", err)
		return nil, 0, fmt.Errorf("获取审批链总数失败: %w", err)
	}

	entities, err := query.
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		Order(ent.Desc(approvalchain.FieldUpdatedAt)).
		All(ctx)
	if err != nil {
		s.logger.Errorf("获取审批链列表失败: %v", err)
		return nil, 0, fmt.Errorf("获取审批链列表失败: %w", err)
	}

	return entities, total, nil
}

// UpdateApprovalChain 更新审批链
func (s *ApprovalChainService) UpdateApprovalChain(ctx context.Context, id int, req *dto.ApprovalChainRequest, tenantID int) (*ent.ApprovalChain, error) {
	// 取出库中现有链：更新可能只改 status（激活）或只改 chain，
	// 守卫必须按「最终落库状态」判定，而不是只看本次请求带了哪些字段。
	existing, err := s.client.ApprovalChain.Query().
		Where(approvalchain.ID(id)).
		Where(approvalchain.TenantIDEQ(tenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("审批链不存在: %d", id)
		}
		s.logger.Errorf("检查审批链失败: %v", err)
		return nil, fmt.Errorf("检查审批链失败: %w", err)
	}

	effectiveChain := existing.Chain
	effectiveStatus := existing.Status

	// 租户谓词钉在写语句上：上面的 Only 只是读校验，读与写之间行归属可能变化
	// （跨租重装 / 历史脏数据 / 并发写）。裸 UpdateOneID 会改写已迁到他租的审批链，
	// 形成「本租 200、他租审批链被篡改」——审批链控制审批流转，危害尤甚。
	update := s.client.ApprovalChain.UpdateOneID(id).
		Where(approvalchain.TenantIDEQ(tenantID)).
		SetUpdatedAt(time.Now())

	if req.Name != "" {
		update = update.SetName(req.Name)
	}
	if req.Description != "" {
		update = update.SetDescription(req.Description)
	}
	if req.EntityType != "" {
		update = update.SetEntityType(req.EntityType)
	}
	if len(req.Chain) > 0 {
		chainSteps := make([]schema.ApprovalChainStep, len(req.Chain))
		for i, step := range req.Chain {
			chainSteps[i] = schema.ApprovalChainStep{
				Level:               step.Level,
				ApproverID:          step.ApproverID,
				Role:                step.Role,
				Name:                step.Name,
				IsRequired:          step.IsRequired,
				ApprovalType:        step.ApprovalType,
				Threshold:           step.Threshold,
				FallbackAction:      step.FallbackAction,
				FallbackApproverID:  step.FallbackApproverID,
				FallbackRole:        step.FallbackRole,
				ConditionPriorities: step.ConditionPriorities,
				ConditionAmountMin:  step.ConditionAmountMin,
				ConditionAmountMax:  step.ConditionAmountMax,
			}
		}
		effectiveChain = chainSteps
		update = update.SetChain(chainSteps)
	}
	if req.Status != "" {
		effectiveStatus = req.Status
		update = update.SetStatus(req.Status)
	}

	// 激活态（含本次从 inactive 激活）必须过就绪守卫；停用草稿不做拦截。
	if effectiveStatus == "active" {
		if err := validateApprovalChainReadiness(ctx, s.client, tenantID, effectiveChain); err != nil {
			return nil, err
		}
	}

	entity, err := update.Save(ctx)
	if err != nil {
		// 写时租户谓词未命中（读校验后归属变化）与「不存在」同口径，不泄漏存在性。
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("审批链不存在: %d", id)
		}
		s.logger.Errorf("更新审批链失败: %v", err)
		return nil, fmt.Errorf("更新审批链失败: %w", err)
	}

	return entity, nil
}

// DeleteApprovalChain 删除审批链
func (s *ApprovalChainService) DeleteApprovalChain(ctx context.Context, id int, tenantID int) error {
	exists, err := s.client.ApprovalChain.Query().
		Where(approvalchain.ID(id)).
		Where(approvalchain.TenantIDEQ(tenantID)).
		Exist(ctx)
	if err != nil {
		s.logger.Errorf("检查审批链失败: %v", err)
		return fmt.Errorf("检查审批链失败: %w", err)
	}
	if !exists {
		return fmt.Errorf("审批链不存在: %d", id)
	}

	// 与 UpdateApprovalChain 同口径：租户谓词钉在 DELETE 上，防止Exist 读校验
	// 与主键删除之间归属变化让本租请求销毁他租审批链。
	err = s.client.ApprovalChain.DeleteOneID(id).
		Where(approvalchain.TenantIDEQ(tenantID)).
		Exec(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("审批链不存在: %d", id)
		}
		s.logger.Errorf("删除审批链失败: %v", err)
		return fmt.Errorf("删除审批链失败: %w", err)
	}

	return nil
}

// ShadowCompare 影子双轨比较：旧路径（直接调用 ResolveApprovalPlan）已执行，
// 新路径（经 ApprovalChainResolverAdapter）影子执行并对比结果，差异写日志。
// 返回影子路径的结果供调用方审计。
func (s *ApprovalChainService) ShadowCompare(
	ctx context.Context,
	tenantID int,
	entityType string,
	evalCtx ApprovalEvalContext,
	approvals map[int][]int,
	directPlan *ApprovalChainEvaluation,
	directErr error,
) *ShadowResult {
	adapter := NewApprovalChainResolverAdapter(s.client, s.logger, s)
	comparator := NewApprovalChainShadowComparator(adapter, s.logger)
	result := comparator.Compare(ctx, tenantID, entityType, evalCtx.RequesterID, evalCtx.Priority, evalCtx.Amount, approvals, directPlan, directErr)
	return &result
}

// GetApprovalChainStats 获取审批链统计
func (s *ApprovalChainService) GetApprovalChainStats(ctx context.Context, tenantID int) (*dto.ApprovalChainStats, error) {
	chains, err := s.client.ApprovalChain.Query().
		Where(approvalchain.TenantIDEQ(tenantID)).
		All(ctx)
	if err != nil {
		s.logger.Errorf("获取审批链列表失败: %v", err)
		return nil, fmt.Errorf("获取审批链列表失败: %w", err)
	}

	total := len(chains)
	active := 0
	inactive := 0
	totalSteps := 0

	for _, chain := range chains {
		if chain.Status == "active" {
			active++
		} else {
			inactive++
		}

		// 直接使用 chain 字段获取步骤数
		if chain.Chain != nil {
			totalSteps += len(chain.Chain)
		}
	}

	avgSteps := 0.0
	if total > 0 {
		avgSteps = float64(totalSteps) / float64(total)
	}

	return &dto.ApprovalChainStats{
		Total:            total,
		Active:           active,
		Inactive:         inactive,
		TotalSteps:       totalSteps,
		AvgStepsPerChain: avgSteps,
	}, nil
}
