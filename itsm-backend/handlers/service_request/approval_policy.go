package service_request

import (
	"context"

	"itsm-backend/dto"
)

// 审批策略来源。解析结果必须能明确区分这四种来源——只有知道「这次审批人是谁
// 按哪条规则定的」才能在配置变更后解释历史申请为何走了某条链。
const (
	// ApprovalPolicySourceCatalog 表示策略来自服务目录专属审批链绑定
	// （service_catalogs.approval_chain_id）。
	ApprovalPolicySourceCatalog = "catalog"
	// ApprovalPolicySourceTenantDefault 表示策略来自当前租户针对 service_request
	// 的激活审批链（目录未绑定专属链）。
	ApprovalPolicySourceTenantDefault = "tenant_default"
	// ApprovalPolicySourceSystemDefault 表示策略来自系统内置的默认三级审批兜底
	// （租户也没有激活链）。
	ApprovalPolicySourceSystemDefault = "system_default"
	// ApprovalPolicySourceNoApproval 表示该服务目录声明免审批，直接进入履约门禁。
	ApprovalPolicySourceNoApproval = "no_approval"
)

// approvalPolicy 是服务请求审批策略的解析结果。
//
// 三个字段共同表达「这次申请按什么规则、找谁批」：
//   - Source：策略来源（catalog / tenant_default / system_default / no_approval）。
//   - ChainID：命中的审批链 ID；system_default 与 no_approval 时为 0。
//   - Plan：求值后的审批计划；system_default 与 no_approval 时为 nil。
type approvalPolicy struct {
	Source  string
	ChainID int
	Plan    *dto.ApprovalChainEvaluation
}

// resolveApprovalPolicy 按「目录绑定 > 租户激活链 > 系统默认策略」的优先级解析
// 服务请求的审批策略。
//
// priority 是审批求值上下文的可信业务数据：审批链步骤的 ConditionPriorities
// 是跨聚合通用语义，服务请求不传 priority 时，带优先级条件的必需层会被
// 按「不匹配」跳过（等于绕过该层审批）。因此这里必须把请求自身的优先级
// 原样送进求值上下文，不得留空、不得用固定默认值顶替。
//
// 严格失败关闭：只有「上一级确实未配置」才允许进入下一级。以下情况一律拒绝，
// 不得静默降级：
//   - 目录显式绑定了链，但链不存在 / 已停用 / 属于他租户 / 实体类型不符；
//   - 链读取或求值出现基础设施异常；
//   - 绑定的链存在但必需层无合格审批人（链阻塞）。
//
// 静默降级等于绕过管理员配置：管理员在目录上绑定了「财务链」，运行时却回退到
// 默认三级，看起来审批还在走，实际绕开了配置的层级与指定审批人。
func (s *Service) resolveApprovalPolicy(ctx context.Context, tenantID, requesterID int, catalogApprovalChainID int, priority string) (*approvalPolicy, error) {
	evalCtx := dto.ApprovalEvalContext{
		TenantID:    tenantID,
		EntityType:  "service_request",
		RequesterID: requesterID,
		Priority:    priority,
	}

	// 第一级：目录专属审批链绑定。
	if catalogApprovalChainID > 0 {
		chain, err := s.approvalChain.GetChainByID(ctx, tenantID, catalogApprovalChainID)
		if err != nil {
			// 链不存在 / 跨租户 / 读取异常，一律失败关闭。
			return nil, errApprovalChainUnavailable
		}
		if chain.Status != "active" {
			// 已停用的链不得用于新申请：绑定仍然存在，管理员期望走这条链，
			// 静默回退会让实际审批人与配置不一致。
			return nil, errApprovalChainUnavailable
		}
		if chain.EntityType != "service_request" {
			return nil, errApprovalChainUnavailable
		}
		plan, err := s.approvalChain.ResolvePlanForChain(ctx, tenantID, chain, evalCtx)
		if err != nil {
			return nil, errApprovalChainUnavailable
		}
		if plan.Blocked {
			return nil, errApprovalChainBlocked
		}
		return &approvalPolicy{Source: ApprovalPolicySourceCatalog, ChainID: chain.ID, Plan: plan}, nil
	}

	// 第二级：租户针对 service_request 的激活审批链。
	// 区分「租户无激活链」与「解析基础设施异常」：前者可继续回退系统默认，
	// 后者必须失败关闭（数据库抖动不得静默绕过已配置审批）。
	chain, err := s.approvalChain.FindActiveChainByEntityType(ctx, tenantID, "service_request")
	if err != nil {
		return nil, errApprovalChainUnavailable
	}
	if chain == nil {
		// 租户无激活链：进入第三级系统默认策略。
		return &approvalPolicy{Source: ApprovalPolicySourceSystemDefault}, nil
	}

	plan, err := s.approvalChain.ResolveApprovalPlan(ctx, tenantID, "service_request", evalCtx, nil)

	// 影子双轨：新路径（BPMN Service Task）影子执行并对比，差异写日志。
	s.approvalChain.ShadowCompare(ctx, tenantID, "service_request", evalCtx, nil, plan, err)

	if err != nil {
		// 求值异常（含两次查询间链被并发删除）：失败关闭，不降级默认链。
		return nil, errApprovalChainUnavailable
	}
	if plan.Blocked {
		return nil, errApprovalChainBlocked
	}
	return &approvalPolicy{Source: ApprovalPolicySourceTenantDefault, ChainID: chain.ID, Plan: plan}, nil
}
