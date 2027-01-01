package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"itsm-backend/dto"

	"itsm-backend/ent"
	"itsm-backend/ent/approvalchain"
	"itsm-backend/ent/changereviewmember"
	entrole "itsm-backend/ent/role"
	"itsm-backend/ent/schema"
	"itsm-backend/ent/user"
	"itsm-backend/service/approver"
	"itsm-backend/service/bpmn"

	"go.uber.org/zap"
)

// ============================================================
// 审批链 fallback 求值引擎
// 解决审计标记的「ApprovalChain 仅 CRUD，无量级/层级/会签/或签/fallback 求值」。
// 设计：
//   - 层级(level)：steps 按 level 升序分组，逐级顺序审批（层级 = 顺序审批）。
//   - 会签/或签：同层内多个 step 合并为候选审批人集合；
//   ApprovalType=parallel|all 表示会签(AND，阈值默认=审批人数)，
//   ApprovalType=serial|or|"" 表示或签/单人(阈值=1)。
//   - fallback：必需层解析不到任何审批人时触发兜底策略
//   (block 失败关闭 / auto_approve / escalate / auto_reject)。
//   - 租户隔离：所有审批人解析均按 TenantID 过滤，显式 ApproverID 也校验租户归属，
//   直接堵住「无审批人时自审批」「跨租户注入」类缺陷。
//   默认 fallback 为 block（失败关闭），绝不默认自审批。
// ============================================================

// 兜底策略
const (
	FallbackBlock       = "block"        // 失败关闭：阻塞，需人工介入（默认）
	FallbackAutoApprove = "auto_approve" // 自动通过该层
	FallbackEscalate    = "escalate"     // 升级到兜底审批人(FallbackApproverID)/角色(FallbackRole)
	FallbackAutoReject  = "auto_reject"  // 自动拒绝
)

// ApprovalEvalContext 值类型唯一实现在 dto 包；此处保留同名别名以保持 service 包公开 API。
type ApprovalEvalContext = dto.ApprovalEvalContext

// ApprovalLevelEval 值类型唯一实现在 dto 包；此处保留同名别名以保持 service 包公开 API。
type ApprovalLevelEval = dto.ApprovalLevelEval

// ApprovalChainEvaluation 值类型唯一实现在 dto 包；此处保留同名别名以保持 service 包公开 API。
type ApprovalChainEvaluation = dto.ApprovalChainEvaluation

// approvalResolverInfraError 标记审批人解析过程中的基础设施异常（数据库查询失败、
// 上下文取消/超时等），与「配置中无可用审批人」严格区分。
//
// 内核不变量：基础设施异常必须失败关闭并返回 error，绝不能被当作「该层无人可审」
// 交给 fallback=auto_approve 静默放行；配置/业务不可用才允许按链上策略触发 fallback。
type approvalResolverInfraError struct {
	err error
}

func (e *approvalResolverInfraError) Error() string { return e.err.Error() }
func (e *approvalResolverInfraError) Unwrap() error { return e.err }

func infraResolverError(err error) error {
	if err == nil {
		return nil
	}
	return &approvalResolverInfraError{err: err}
}

func isInfraResolverError(err error) bool {
	var target *approvalResolverInfraError
	return errors.As(err, &target) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

// EvaluateApprovalChain 对一条审批链求值。
// approvals 为「level -> 已批准该层的用户ID列表」；传 nil 表示尚未有任何批准（用于生成审批计划）。
func EvaluateApprovalChain(ctx context.Context, client *ent.Client, logger *zap.SugaredLogger, chain *ent.ApprovalChain, evalCtx ApprovalEvalContext, approvals map[int][]int) (*ApprovalChainEvaluation, error) {
	if chain == nil {
		return nil, fmt.Errorf("审批链为空")
	}

	// 按 level 升序分组
	levelMap := map[int][]schema.ApprovalChainStep{}
	var order []int
	for _, step := range chain.Chain {
		lvl := step.Level
		if lvl < 1 {
			lvl = 1
		}
		if _, ok := levelMap[lvl]; !ok {
			order = append(order, lvl)
		}
		levelMap[lvl] = append(levelMap[lvl], step)
	}
	sort.Ints(order)

	result := &ApprovalChainEvaluation{ChainID: chain.ID}
	blocked := false

	for _, lvl := range order {
		steps := levelMap[lvl]

		levelRequired := false
		approvalType := "serial"
		threshold := 0
		fallbackAction := FallbackBlock
		fallbackApproverID := 0
		fallbackRole := ""
		var allApprovers []int
		var allNames []string

		// i3 P0 动态适配：当任一 step 配置了条件且条件与上下文不匹配时，
		// 整个 level 被视为跳过（满足但无需审批），PendingLevel 跳过该层。
		// 所有 step 的条件用「或」语义合并（任一匹配即可应用本层）。
		applyLevel := true
		var skipReason string
		hasAnyCondition := false
		for _, st := range steps {
			if len(st.ConditionPriorities) > 0 || st.ConditionAmountMin > 0 || st.ConditionAmountMax > 0 {
				hasAnyCondition = true
				if match, reason := stepAppliesToContext(st, evalCtx); !match {
					applyLevel = false
					skipReason = reason
				} else {
					// 任一 step 条件匹配即视为本层适用
					applyLevel = true
					skipReason = ""
					break
				}
			}
		}
		if hasAnyCondition && !applyLevel {
			// 整个 level 因上下文不匹配被跳过：直接计入 satisfied，不进入审批人解析。
			result.Levels = append(result.Levels, ApprovalLevelEval{
				Level:        lvl,
				Status:       dto.ApprovalLevelStatusSatisfied,
				Skipped:      true,
				SkipReason:   skipReason,
				ApprovalType: "serial",
				Threshold:    0,
			})
			continue
		}
		for _, st := range steps {
			if st.IsRequired {
				levelRequired = true
			}
			if st.ApprovalType == "parallel" || st.ApprovalType == "all" {
				approvalType = st.ApprovalType
			}
			if st.Threshold > threshold {
				threshold = st.Threshold
			}
			if st.FallbackAction != "" {
				fallbackAction = st.FallbackAction
			}
			if st.FallbackApproverID > 0 {
				fallbackApproverID = st.FallbackApproverID
			}
			if st.FallbackRole != "" {
				fallbackRole = st.FallbackRole
			}
			ids, names, err := resolveChainApprovers(ctx, client, logger, st, evalCtx)
			if err != nil {
				// 基础设施异常（DB 故障/ctx 取消）必须失败关闭，不得被 fallback
				// 特别是 auto_approve 静默降级为自动审批。
				if isInfraResolverError(err) || ctx.Err() != nil {
					if logger != nil {
						logger.Errorw("审批链步骤审批人解析基础设施异常，求值失败关闭",
							"level", lvl, "role", st.Role, "err", err)
					}
					return nil, fmt.Errorf("审批链第 %d 层审批人解析失败（基础设施异常），求值失败关闭: %w", lvl, err)
				}
				// 配置/业务不可用（如指定审批人停用、角色不存在）视为无审批人，
				// 按链上 fallback 策略处理，仅记录不中断。
				if logger != nil {
					logger.Warnw("审批链步骤审批人解析失败", "level", lvl, "role", st.Role, "err", err)
				}
				continue
			}
			allApprovers = append(allApprovers, ids...)
			allNames = append(allNames, names...)
		}
		allApprovers = dedupeInts(allApprovers)
		allNames = dedupeStrings(allNames)

		lv := ApprovalLevelEval{
			Level:         lvl,
			Required:      levelRequired,
			ApprovalType:  approvalType,
			Threshold:     threshold,
			ApproverIDs:   allApprovers,
			ApproverNames: allNames,
		}

		switch {
		case len(allApprovers) == 0 && levelRequired:
			// 必需层却无人可审 → 触发 fallback
			lv.FallbackTriggered = true
			lv.FallbackAction = fallbackAction
			switch fallbackAction {
			case FallbackAutoApprove:
				lv.Status = dto.ApprovalLevelStatusSatisfied
			case FallbackEscalate:
				escIDs, escNames, eerr := resolveFallbackApprovers(ctx, client, logger, fallbackApproverID, fallbackRole, evalCtx)
				if eerr != nil && (isInfraResolverError(eerr) || ctx.Err() != nil) {
					return nil, fmt.Errorf("审批链第 %d 层兜底审批人解析失败（基础设施异常），求值失败关闭: %w", lvl, eerr)
				}
				if eerr == nil && len(escIDs) > 0 {
					lv.ApproverIDs = escIDs
					lv.ApproverNames = escNames
					lv.Status = dto.ApprovalLevelStatusPending
				} else {
					lv.Status = dto.ApprovalLevelStatusBlocked
					blocked = true
				}
			default: // block / auto_reject / 未知 → 失败关闭
				lv.Status = dto.ApprovalLevelStatusBlocked
				blocked = true
			}
		case len(allApprovers) == 0 && !levelRequired:
			// 非必需层且无审批人 → 视为自动通过
			lv.Status = dto.ApprovalLevelStatusSatisfied
		default:
			// 计算阈值
			if approvalType == "parallel" || approvalType == "all" {
				if lv.Threshold <= 0 {
					lv.Threshold = len(allApprovers)
				}
			} else {
				lv.Threshold = 1 // serial / or
			}
			approved := 0
			if approvals != nil {
				for _, a := range approvals[lvl] {
					if intInSlice(a, allApprovers) {
						approved++
					}
				}
			}
			if approved >= lv.Threshold {
				lv.Status = dto.ApprovalLevelStatusSatisfied
			} else {
				lv.Status = dto.ApprovalLevelStatusPending
			}
		}

		result.Levels = append(result.Levels, lv)
	}

	// 汇总整体状态
	result.Blocked = blocked
	passed := true
	pending := 0
	for _, lv := range result.Levels {
		if lv.Status == dto.ApprovalLevelStatusBlocked {
			passed = false
			if pending == 0 {
				pending = lv.Level
			}
			break
		}
		if lv.Status != dto.ApprovalLevelStatusSatisfied {
			passed = false
			if pending == 0 {
				pending = lv.Level
			}
		}
	}
	result.Passed = passed
	result.PendingLevel = pending

	return result, nil
}

// Evaluate 是 ApprovalChainService 上的便捷封装。
//
// Deprecated: 独立调用路径。新代码应通过 BPMN Service Task（approval_chain_task / resolve_plan）
// 在流程编排中消费审批链配置，参见 service/bpmn/approval_chain_handler.go。
// 保留仅供已有 change / service_request 的直接调用过渡，迁移完成后移除这些调用方。
func (s *ApprovalChainService) Evaluate(ctx context.Context, chain *ent.ApprovalChain, evalCtx ApprovalEvalContext, approvals map[int][]int) (*ApprovalChainEvaluation, error) {
	return EvaluateApprovalChain(ctx, s.client, s.logger, chain, evalCtx, approvals)
}

// FindActiveChainByEntityType 查找租户内某实体类型的激活审批链（最新创建优先）。
// 找不到时返回 (nil, nil)，调用方据此决定走默认审批或拒绝。
//
// Deprecated: 独立调用路径。BPMN Service Task 路径通过 ApprovalChainResolverAdapter 间接调用此方法，
// 外部不应直接消费。参见 service/bpmn/approval_chain_handler.go。
func (s *ApprovalChainService) FindActiveChainByEntityType(ctx context.Context, tenantID int, entityType string) (*ent.ApprovalChain, error) {
	chain, err := s.client.ApprovalChain.Query().
		Where(
			approvalchain.TenantIDEQ(tenantID),
			approvalchain.EntityTypeEQ(entityType),
			approvalchain.StatusEQ("active"),
		).
		Order(ent.Desc(approvalchain.FieldCreatedAt)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return chain, nil
}

// ResolveApprovalPlan 查找匹配链并立即求值，返回可直接用于生成审批记录的计划。
// 这是消费审批链求值引擎的统一入口：无审批人时不得自审批，层级不得硬编码。
//
// Deprecated: 直接调用路径。新代码应通过 BPMN Service Task（approval_chain_task / resolve_plan）
// 在流程编排中消费审批链配置。已有调用方（change/service_request）待迁移。
// BPMN 路径通过 ApprovalChainResolverAdapter → ResolveApprovalPlan 间接使用此方法。
func (s *ApprovalChainService) ResolveApprovalPlan(ctx context.Context, tenantID int, entityType string, evalCtx ApprovalEvalContext, approvals map[int][]int) (*ApprovalChainEvaluation, error) {
	evalCtx.TenantID = tenantID
	evalCtx.EntityType = entityType
	chain, err := s.FindActiveChainByEntityType(ctx, tenantID, entityType)
	if err != nil {
		return nil, err
	}
	if chain == nil {
		return nil, fmt.Errorf("未找到实体类型 %s 的激活审批链（租户 %d）", entityType, tenantID)
	}
	return s.Evaluate(ctx, chain, evalCtx, approvals)
}

// GetChainByID 按 ID 取一条属于本租户的审批链。
//
// 目录级审批策略（service_catalogs.approval_chain_id）需要精确取链，
// 不能沿用 FindActiveChainByEntityType 的「按实体类型取最新激活链」——
// 那会忽略目录管理员的显式绑定，让两个目录无法使用不同审批链。
//
// 租户隔离：查询带 TenantIDEQ 谓词，跨租户链查不到即视为不存在。
// 返回错误而不是 (nil, nil)：调用方据此失败关闭，不得回退到别的链。
func (s *ApprovalChainService) GetChainByID(ctx context.Context, tenantID, chainID int) (*ent.ApprovalChain, error) {
	if chainID <= 0 || tenantID <= 0 {
		return nil, fmt.Errorf("审批链 ID 与租户上下文均必须为正数")
	}
	chain, err := s.client.ApprovalChain.Query().
		Where(
			approvalchain.ID(chainID),
			approvalchain.TenantIDEQ(tenantID),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("审批链 %d 不存在于租户 %d", chainID, tenantID)
		}
		return nil, err
	}
	return chain, nil
}

// ResolvePlanForChain 对指定的一条审批链求值产出审批计划。
//
// 与 ResolveApprovalPlan 的区别只在「链从哪来」：前者用调用方给定的链（目录绑定链），
// 后者按实体类型取租户激活链。求值逻辑（审批人解析、会签阈值、fallback、条件跳过）
// 完全共用同一实现，不存在第二套审批策略。
func (s *ApprovalChainService) ResolvePlanForChain(ctx context.Context, tenantID int, chain *ent.ApprovalChain, evalCtx ApprovalEvalContext) (*ApprovalChainEvaluation, error) {
	if chain == nil {
		return nil, fmt.Errorf("审批链为空")
	}
	if chain.TenantID != tenantID {
		return nil, fmt.Errorf("审批链 %d 不属于租户 %d", chain.ID, tenantID)
	}
	evalCtx.TenantID = tenantID
	evalCtx.EntityType = chain.EntityType
	return s.Evaluate(ctx, chain, evalCtx, nil)
}

// resolveChainApprovers 把一个 step 解析为「候选审批人(全量，用于会签)」,
// 全程按 tenantID 过滤，显式 ApproverID 也校验租户归属。
func resolveChainApprovers(ctx context.Context, client *ent.Client, logger *zap.SugaredLogger, step schema.ApprovalChainStep, evalCtx ApprovalEvalContext) ([]int, []string, error) {
	if step.ApproverID > 0 {
		// 显式 ID 与 usersByRole / ActiveGroupMembers 同口径：停用用户不得作为审批人。
		// 停用账号无法登录，指派给它会造成永久无人可批的死锁 + 抬高会签阈值。
		u, err := client.User.Query().
			Where(user.ID(step.ApproverID), user.TenantIDEQ(evalCtx.TenantID), user.Active(true)).
			Only(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				return nil, nil, fmt.Errorf("审批人 %d 不可用（不属于租户 %d 或已停用）", step.ApproverID, evalCtx.TenantID)
			}
			return nil, nil, infraResolverError(fmt.Errorf("查询指定审批人 %d 失败: %w", step.ApproverID, err))
		}
		if u == nil {
			return nil, nil, fmt.Errorf("审批人 %d 不可用（不属于租户 %d 或已停用）", step.ApproverID, evalCtx.TenantID)
		}
		return []int{u.ID}, []string{u.Name}, nil
	}
	if step.Role == "" {
		return nil, nil, nil
	}

	assigneeType := step.Role
	assigneeValue := step.Role
	if idx := strings.Index(step.Role, ":"); idx > 0 {
		assigneeType = step.Role[:idx]
		assigneeValue = step.Role[idx+1:]
	}

	switch assigneeType {
	case "role":
		return usersByRole(ctx, client, evalCtx.TenantID, assigneeValue)
	case "group":
		ids, names, err := bpmn.NewGroupResolver(client).ExpandGroupsToUsers(ctx, evalCtx.TenantID, assigneeValue)
		if err != nil {
			return nil, nil, infraResolverError(err)
		}
		return ids, names, nil
	case "dept_manager", "team_leader", "project_manager", "temp_team_leader":
		scopeID, err := strconv.Atoi(assigneeValue)
		if err != nil {
			return nil, nil, fmt.Errorf("无效的审批人范围ID: %s", assigneeValue)
		}
		appCtx := &approver.ApproverContext{TenantID: evalCtx.TenantID}
		switch assigneeType {
		case "dept_manager":
			appCtx.DepartmentID = scopeID
		case "team_leader", "temp_team_leader":
			appCtx.TeamID = scopeID
		case "project_manager":
			appCtx.ProjectID = scopeID
		}
		registry := approver.NewResolverRegistry(logger)
		registry.Register(approver.NewDeptManagerResolver())
		registry.Register(approver.NewTeamLeaderResolver())
		registry.Register(approver.NewProjectMgrResolver())
		registry.Register(approver.NewTempTeamResolver())
		infos, err := registry.Resolve(ctx, client, assigneeType, appCtx)
		if err != nil {
			return nil, nil, wrapResolverError(ctx, err)
		}
		return approverInfosToIDs(infos)
	case "amount_based":
		thresholds, err := parseAmountThresholds(assigneeValue)
		if err != nil {
			return nil, nil, err
		}
		registry := approver.NewResolverRegistry(logger)
		registry.Register(approver.NewAmountResolver(thresholds))
		infos, err := registry.Resolve(ctx, client, "amount_based", &approver.ApproverContext{
			TenantID: evalCtx.TenantID,
			Amount:   evalCtx.Amount,
		})
		if err != nil {
			return nil, nil, wrapResolverError(ctx, err)
		}
		return approverInfosToIDs(infos)
	case "review":
		// 评审组成员，租户隔离、仅活跃成员。使「评审组必须审批」成为
		// 审批链上普通一步，自动获得引擎的租户隔离 + 会签/或签 + fallback。
		return resolveReviewMembers(ctx, client, evalCtx.TenantID, assigneeValue)
	default:
		// 当作纯角色名处理
		return usersByRole(ctx, client, evalCtx.TenantID, assigneeType)
	}
}

// wrapResolverError 保留 approver 解析器的业务错误语义（如部门不存在、金额档位未命中，
// 仍可由链上 fallback 处理），只把上下文取消/超时提升为基础设施异常。
func wrapResolverError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil || isInfraResolverError(err) {
		return infraResolverError(err)
	}
	return err
}

// resolveReviewMembers 按评审组类型（REVIEW/EREVIEW）解析活跃成员用户，租户隔离。
func resolveReviewMembers(ctx context.Context, client *ent.Client, tenantID int, boardType string) ([]int, []string, error) {
	if boardType != "REVIEW" && boardType != "EREVIEW" {
		return nil, nil, fmt.Errorf("无效的评审组类型: %s", boardType)
	}
	members, err := client.ChangeReviewMember.Query().
		Where(changereviewmember.Type(boardType), changereviewmember.TenantID(tenantID), changereviewmember.IsActive(true)).
		All(ctx)
	if err != nil {
		return nil, nil, infraResolverError(err)
	}
	ids := make([]int, 0, len(members))
	names := make([]string, 0, len(members))
	for _, m := range members {
		// 成员行的 user_id 是无 FK edge 的整数字段，历史脏数据 / 用户跨租户重装后
		// 主键复用都可能让它指向他租用户；停用的成员用户同样无法登录、不能审批。
		// 与同文件 resolveFallbackApprovers / handlers/change_review.ListMembers 同口径：
		// 用户详情读取必须带租户谓词 + active，缺失则静默跳过而不是回显他租身份。
		u, uerr := client.User.Query().
			Where(user.ID(m.UserID), user.TenantIDEQ(tenantID), user.Active(true)).
			Only(ctx)
		if uerr != nil {
			if ent.IsNotFound(uerr) {
				continue
			}
			return nil, nil, infraResolverError(uerr)
		}
		if u == nil {
			continue
		}
		ids = append(ids, u.ID)
		names = append(names, u.Name)
	}
	return ids, names, nil
}

// usersByRole 返回租户内某角色的全部有效用户（会签需要全量）。
//
// 角色解析口径 = M2M 边 ∪ 主角色枚举，与 group: 前缀的角色回退
// （ExpandGroupsToUsers → resolveRoleUsers）、发布/写守卫（approversForGroupName）
// 保持同一判据。Tier 2 实践角色（change_manager 等）与 Tier 3 MSP 角色只通过
// user_roles M2M 边授予、不进 users.role 枚举（domain/role 词表分层），
// 此前仅 RoleEQ 主角色会把 role:<实践角色> 恒解析为 0 审批人（V3.0 第 22 轮）。
func usersByRole(ctx context.Context, client *ent.Client, tenantID int, role string) ([]int, []string, error) {
	users, err := client.User.Query().
		Where(
			user.TenantIDEQ(tenantID),
			user.Active(true),
			user.Or(
				user.RoleEQ(user.Role(role)),
				user.HasRolesWith(
					entrole.TenantIDEQ(tenantID),
					entrole.CodeEQ(role),
				),
			),
		).
		All(ctx)
	if err != nil {
		return nil, nil, infraResolverError(err)
	}
	ids := make([]int, 0, len(users))
	names := make([]string, 0, len(users))
	for _, u := range users {
		ids = append(ids, u.ID)
		names = append(names, u.Name)
	}
	return ids, names, nil
}

// resolveFallbackApprovers escalate 时解析兜底审批人。
func resolveFallbackApprovers(ctx context.Context, client *ent.Client, logger *zap.SugaredLogger, fallbackApproverID int, fallbackRole string, evalCtx ApprovalEvalContext) ([]int, []string, error) {
	if fallbackApproverID > 0 {
		// 与主审批人同口径：停用的兜底审批人不得作为审批人。
		u, err := client.User.Query().
			Where(user.ID(fallbackApproverID), user.TenantIDEQ(evalCtx.TenantID), user.Active(true)).
			Only(ctx)
		if err == nil && u != nil {
			return []int{u.ID}, []string{u.Name}, nil
		}
	}
	if fallbackRole != "" {
		return resolveChainApprovers(ctx, client, logger, schema.ApprovalChainStep{Role: fallbackRole}, evalCtx)
	}
	return nil, nil, fmt.Errorf("无可用兜底审批人")
}

// approverInfosToIDs 把 ApproverInfo 列表转换为 ID/Name 切片。
func approverInfosToIDs(infos []*approver.ApproverInfo) ([]int, []string, error) {
	ids := make([]int, 0, len(infos))
	names := make([]string, 0, len(infos))
	for _, a := range infos {
		ids = append(ids, a.UserID)
		names = append(names, a.UserName)
	}
	return ids, names, nil
}

// ---- 小工具 ----

func dedupeInts(in []int) []int {
	if len(in) == 0 {
		return in
	}
	seen := make(map[int]struct{}, len(in))
	out := make([]int, 0, len(in))
	for _, v := range in {
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return in
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out
}

func intInSlice(v int, list []int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// stepAppliesToContext 判定一个 step 的条件是否与求值上下文匹配。
// 返回 (match, reason)。全部条件为空时永远匹配（与旧行为兼容）。
// 优先级匹配：大小写不敏感、白名单语义（工单优先级必须在列表中）。
// 金额匹配：[ConditionAmountMin, ConditionAmountMax] 闭区间；0 表示该侧无限制。
func stepAppliesToContext(step schema.ApprovalChainStep, evalCtx ApprovalEvalContext) (bool, string) {
	hasAny := len(step.ConditionPriorities) > 0 || step.ConditionAmountMin > 0 || step.ConditionAmountMax > 0
	if !hasAny {
		return true, ""
	}
	if len(step.ConditionPriorities) > 0 {
		matched := false
		for _, p := range step.ConditionPriorities {
			if strings.EqualFold(strings.TrimSpace(p), strings.TrimSpace(evalCtx.Priority)) {
				matched = true
				break
			}
		}
		if !matched {
			return false, "priority_not_match"
		}
	}
	if step.ConditionAmountMin > 0 && evalCtx.Amount < step.ConditionAmountMin {
		return false, "amount_below_min"
	}
	if step.ConditionAmountMax > 0 && evalCtx.Amount > step.ConditionAmountMax {
		return false, "amount_above_max"
	}
	return true, ""
}
