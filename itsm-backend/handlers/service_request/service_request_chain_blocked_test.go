package service_request

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/internal/services"
)

// TestServiceRequest_Create_ChainBlockedFailsClosed 锁定审批绕过缺口：
// 租户内存在 entity_type=service_request 的激活审批链，但其必需层绑定了租户内
// 不存在的角色（解析不到审批人），引擎默认 fallback=block → plan.Blocked=true。
// 服务目录要求审批时，Create 必须失败关闭（对齐 change 域 SubmitChange），
// 不得把「链阻塞」吞成 warning 后降级为默认三级审批——那会绕过配置的审批层级、
// 指定审批人、会签阈值与 fallback 策略，是实质性的审批绕过。
func TestServiceRequest_Create_ChainBlockedFailsClosed(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	// 必需层绑定租户内不存在的角色 → 解析不到审批人 → 默认 fallback=block → 阻塞
	chainReq := &dto.ApprovalChainRequest{
		Name:       "Blocking SR Chain",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{Level: 1, Role: "no_such_role_xyz", Name: "L1", IsRequired: true, ApprovalType: "serial"},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	requester := mkChainUser(t, client, tenantID, "end_user", "IT")
	before := approvalWriteSnapshot(t, client)

	created, err := svc.Create(ctx, tenantID, requester, catalogID, chainReqData("Blocked SR"))
	require.Error(t, err, "链阻塞必须失败关闭，不得降级默认三级审批（审批绕过）")
	var businessErr *common.BusinessError
	require.ErrorAs(t, err, &businessErr, "必须返回可透传诊断的 BusinessError")
	require.Equal(t, common.ConflictCode, businessErr.Code)
	require.Contains(t, businessErr.Message, "审批人", "诊断应指向配置审批人")
	require.Nil(t, created, "阻塞时不得创建服务申请")
	require.Equal(t, before, approvalWriteSnapshot(t, client), "阻塞时零写入：不落 SR / 审批行 / 流程实例")
}

// TestServiceRequest_Create_NoChainStillFallsBackToDefault 防「一律拒绝」假修复：
// 未配置任何激活链时，服务目录要求审批的申请仍须走存量默认三级（manager/it/security）。
// 这是被 TestCreate_DefaultApprovalLevelsCarrySingleApproverThreshold 保护的存量契约，
// 修复只能拒绝「链存在但阻塞」，不能拒绝「无链」。
func TestServiceRequest_Create_NoChainStillFallsBackToDefault(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()
	// 不创建任何审批链

	requester := mkChainUser(t, client, tenantID, "end_user", "IT")
	created, err := svc.Create(ctx, tenantID, requester, catalogID, chainReqData("No chain SR"))
	require.NoError(t, err, "无激活链属存量合法路径，必须保留默认三级降级")
	require.Equal(t, 3, created.TotalLevels)

	_, approvals, err := svc.Get(ctx, created.ID, tenantID)
	require.NoError(t, err)
	require.Len(t, approvals, 3, "无链时应生成默认三级审批行")
}

// TestServiceRequest_Create_FallbackAutoApproveNotBlocked 防误伤显式配置：
// 必需层无审批人但显式配置 fallback=auto_approve 时，引擎置该层 satisfied、
// plan.Blocked=false，属于明确的产品语义，不得被 fail-closed 修复一并拒绝。
func TestServiceRequest_Create_FallbackAutoApproveNotBlocked(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	chainReq := &dto.ApprovalChainRequest{
		Name:       "Auto Approve SR Chain",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level: 1, Role: "no_such_role_xyz", Name: "L1", IsRequired: true,
				ApprovalType: "serial", FallbackAction: "auto_approve",
			},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	requester := mkChainUser(t, client, tenantID, "end_user", "IT")
	created, err := svc.Create(ctx, tenantID, requester, catalogID, chainReqData("Auto approve SR"))
	require.NoError(t, err, "显式 auto_approve 是配置语义，不应被当作阻塞拒绝")
	require.NotNil(t, created)
}
