package service_request

import (
	"context"
	"testing"

	"itsm-backend/dto"
	service "itsm-backend/internal/services"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// TestServiceRequest_Create_ChainOriginalLevelBeyondThreeRejected 锁定审批链
// 「原始层级」与「待审批层数」两个口径不得混用。
//
// 服务请求的步骤标签（manager/it/security）只有三档，按链的**原始层级**
// (lv.Level) 分配；审批行的 Level 则是从 1 起连续的推进序号。层级上限校验
// 若误用过滤后的待审批层数 (len(levels))，则「链有 4 层但前几层被条件跳过」
// 的链会通过校验，随后在标签分配处用 lv.Level=4 越界访问三档标签表。
//
// 本用例锁定该场景必须表现为**明确拒绝**（业务错误 409），而不是：
//   - panic（越界访问）；或
//   - 静默丢弃第 4 层（审批绕过）；或
//   - 标签错位（第四层拿到三档标签之一，导致该层审批人被判无资格）。
//
// 复现前提：链 L1 带 priority=critical 条件（priority=low 时被跳过），
// L2/L3/L4 恒适用 → 待审批层数 3（恰好未超上限），但原始层级最大为 4。
func TestServiceRequest_Create_ChainOriginalLevelBeyondThreeRejected(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	chainReq := &dto.ApprovalChainRequest{
		Name:       "SR Four Level Chain",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level: 1, Role: "manager", Name: "CriticalMgr", IsRequired: true,
				ApprovalType: "serial", ConditionPriorities: []string{"critical"},
			},
			{Level: 2, Role: "manager", Name: "L2", IsRequired: true, ApprovalType: "serial"},
			{Level: 3, Role: "agent", Name: "L3", IsRequired: true, ApprovalType: "serial"},
			{Level: 4, Role: "agent", Name: "L4", IsRequired: true, ApprovalType: "serial"},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	mkChainUser(t, client, tenantID, "manager", "IT")
	mkChainUser(t, client, tenantID, "agent", "IT")
	requester := mkChainUser(t, client, tenantID, "end_user", "IT")

	// priority=low → L1 条件不匹配被跳过，待审批层 = L2/L3/L4 共 3 层，
	// 恰好不超过 srMaxApprovalChainLevels(3)，但原始层级最大为 4。
	reqData := chainReqData("Four Level SR")
	reqData.Priority = "low"

	created, err := svc.Create(ctx, tenantID, requester, catalogID, reqData)
	require.Error(t, err, "链原始层级为 4 时必须拒绝提交，不得静默丢弃第四层")
	require.Nil(t, created, "拒绝路径不得返回半成品请求")
	require.Contains(t, err.Error(), "超出服务请求支持范围",
		"错误信息应说明层级超限，实际: %v", err)
}

// TestServiceRequest_Create_StepLabelFollowsOriginalChainLevel 锁定 Step 与
// Level 的分工：
//   - Step（manager/it/security）表示**原始审批层级**对应的业务语义，决定
//     审批资格（checkEligibility 按标签匹配角色）。必须按链原层级分配，
//     不能按过滤后的下标分配——按下标分配时，条件跳过的层会让后续层拿到
//     靠前的标签（如链上 L3 拿到 manager），该层实际配置的审批人会被判无
//     资格，形成「无人可批」死锁。
//   - Level 表示**连续执行序号**，必须从 1 起连续——审批执行按 CurrentLevel
//     匹配待批行，状态推进按 srLevelApprovedStatus(level, total) 计算；用链
//     原层级编号会让待批行永远匹配不上，流程卡死。
//
// 场景：链 L1 带 priority=critical 条件（priority=low 跳过），L2=agent、
// L3=security_admin 恒适用。过滤后待审批层为 L2/L3。
//   - 期望 Level = 1, 2（连续推进序号）
//   - 期望 Step  = it, security（按原始层级 L2/L3 分配，不得按下标取
//     manager/it）
func TestServiceRequest_Create_StepLabelFollowsOriginalChainLevel(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	chainReq := &dto.ApprovalChainRequest{
		Name:       "SR Step Level Chain",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level: 1, Role: "manager", Name: "CriticalMgr", IsRequired: true,
				ApprovalType: "serial", ConditionPriorities: []string{"critical"},
			},
			{Level: 2, Role: "agent", Name: "L2Agent", IsRequired: true, ApprovalType: "serial"},
			{Level: 3, Role: "security_admin", Name: "L3Sec", IsRequired: true, ApprovalType: "serial"},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	agent := mkChainUser(t, client, tenantID, "agent", "IT")
	sec := mkChainUser(t, client, tenantID, "security_admin", "IT")
	requester := mkChainUser(t, client, tenantID, "end_user", "IT")

	reqData := chainReqData("Step Level SR")
	reqData.Priority = "low"

	created, err := svc.Create(ctx, tenantID, requester, catalogID, reqData)
	require.NoError(t, err)
	require.NotNil(t, created)

	_, approvals, err := svc.Get(ctx, created.ID, tenantID)
	require.NoError(t, err)
	require.Len(t, approvals, 2, "条件跳过的 L1 不得产生待办")

	// Level = 连续推进序号（1 起），不是链原层级（2/3）。
	require.Equal(t, 1, approvals[0].Level)
	require.Equal(t, 2, approvals[1].Level)

	// Step = 按链原层级分配：L2 → it，L3 → security。
	require.Equal(t, ApprovalStepIT, approvals[0].Step,
		"链 L2 必须拿到 it 标签；按下标分配会错误地拿到 manager")
	require.Equal(t, ApprovalStepSecurity, approvals[1].Step,
		"链 L3 必须拿到 security 标签；按下标分配会错误地拿到 it")

	// 审批人按链内角色解析，与标签分工解耦。
	require.Equal(t, []int{agent}, nodeApproverIDs(approvals[0].Node))
	require.Equal(t, []int{sec}, nodeApproverIDs(approvals[1].Node))
}
