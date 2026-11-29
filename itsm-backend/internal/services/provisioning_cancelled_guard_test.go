package service

import (
	"context"
	"testing"

	"itsm-backend/domain/provisioning"
	domainSR "itsm-backend/domain/servicerequest"
	"itsm-backend/ent"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/ent/provisioningtask"
	entsr "itsm-backend/ent/servicerequest"
	"itsm-backend/internal/commandbus"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// V3.0 第 12 轮回归锁：撤回的服务申请不得被交付链路复活。
//
// 根因：SR 撤回（cancelled）只终止审批流程实例，不会取消已创建的 provisioning_task。
// ExecuteTask 只按任务自身状态领取，领取后无条件把 SR 拉回 provisioning 并调用 provider，
// 于是已撤回申请会真实创建云资源；ResolveTaskManually 同样可把已撤回 SR 判成 delivered。
// 这两条都是「撤回绕过 + 数据损坏」，且会产生真实费用。

// seedCancelledDeliveryTask 构造 SR=cancelled + task=failed 的组合（撤回后的遗留任务），
// 并支持指定 SR 状态以覆盖终态/可交付态两条路径。
func seedCancelledDeliveryTask(t *testing.T, client *ent.Client, ctx context.Context, tenantID, requesterID int, srStatus string) (*ent.ServiceRequest, *ent.ProvisioningTask) {
	t.Helper()
	req, task := seedProvisioningTask(t, client, ctx, tenantID, requesterID, provisioning.TaskFailed, 1, nil, nil)
	_, err := client.ServiceRequest.Update().
		Where(entsr.IDEQ(req.ID), entsr.TenantIDEQ(tenantID)).
		SetStatus(srStatus).
		Save(ctx)
	require.NoError(t, err)
	updated, err := client.ServiceRequest.Query().Where(entsr.IDEQ(req.ID)).Only(ctx)
	require.NoError(t, err)
	return updated, task
}

// TestExecuteTaskRefusesCancelledServiceRequest：撤回后再次执行交付任务必须被拒绝，
// 且不得领取任务（attempt_count 不变）、不得复活 SR、不得入箱新的执行命令。
func TestExecuteTaskRefusesCancelledServiceRequest(t *testing.T) {
	for _, terminal := range []string{
		domainSR.StatusCancelled,
		domainSR.StatusRejected,
		domainSR.StatusDelivered,
	} {
		t.Run(terminal, func(t *testing.T) {
			client, ctx, tenantID, requesterID := newRecoveryFixture(t)
			svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
			req, task := seedCancelledDeliveryTask(t, client, ctx, tenantID, requesterID, terminal)

			_, err := svc.ExecuteTask(ctx, task.ID, tenantID, requesterID)

			require.ErrorIs(t, err, ErrProvisioningRequestNotActive,
				"SR=%s 时必须拒绝交付而不是复活申请", terminal)
			require.Contains(t, err.Error(), terminal, "诊断应带出实际 SR 状态")

			taskAfter, err := client.ProvisioningTask.Query().Where(
				provisioningtask.IDEQ(task.ID)).Only(ctx)
			require.NoError(t, err)
			require.Equal(t, string(provisioning.TaskFailed), taskAfter.Status, "被拒时不得领取任务")
			require.Equal(t, 1, taskAfter.AttemptCount, "被拒时不得消耗尝试次数")

			srAfter, err := client.ServiceRequest.Query().Where(entsr.IDEQ(req.ID)).Only(ctx)
			require.NoError(t, err)
			require.Equal(t, terminal, srAfter.Status, "被拒时不得复活已撤回的申请")

			cmds, err := client.OperationalCommand.Query().Where(
				operationalcommand.AggregateTypeEQ("provisioning_task"),
				operationalcommand.AggregateIDEQ(task.ID),
				operationalcommand.CommandTypeEQ(commandbus.CommandExecuteProvisioningTask),
			).All(ctx)
			require.NoError(t, err)
			require.Empty(t, cmds, "被拒时不得入箱新的执行命令")
		})
	}
}

// TestExecuteTaskAllowsFailedServiceRequest：失败态 SR 是合法的重试场景，必须放行，
// 防止守卫退化成「凡有 SR 状态就一律拒绝」的假安全。
func TestExecuteTaskAllowsFailedServiceRequest(t *testing.T) {
	client, ctx, tenantID, requesterID := newRecoveryFixture(t)
	svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
	_, task := seedCancelledDeliveryTask(t, client, ctx, tenantID, requesterID, domainSR.StatusFailed)

	done, err := svc.ExecuteTask(ctx, task.ID, tenantID, requesterID)
	require.NoError(t, err)
	require.Equal(t, string(provisioning.TaskSucceeded), done.Status, "失败态的重试应正常完成")
}

// TestResolveTaskManuallyRefusesCancelledServiceRequest：撤回后人工判定也不得
// 把 SR 改写成 delivered/failed，否则撤回同样形同虚设。
func TestResolveTaskManuallyRefusesCancelledServiceRequest(t *testing.T) {
	for _, outcome := range []string{"delivered", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			client, ctx, tenantID, requesterID := newRecoveryFixture(t)
			svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
			req, task := seedCancelledDeliveryTask(t, client, ctx, tenantID, requesterID, domainSR.StatusCancelled)

			_, err := svc.ResolveTaskManually(ctx, task.ID, tenantID, requesterID, outcome, "人工判定")

			require.ErrorIs(t, err, ErrProvisioningRequestNotActive)
			srAfter, err := client.ServiceRequest.Query().Where(entsr.IDEQ(req.ID)).Only(ctx)
			require.NoError(t, err)
			require.Equal(t, domainSR.StatusCancelled, srAfter.Status, "人工判定不得改写已撤回申请")

			taskAfter, err := client.ProvisioningTask.Query().Where(provisioningtask.IDEQ(task.ID)).Only(ctx)
			require.NoError(t, err)
			require.Equal(t, string(provisioning.TaskFailed), taskAfter.Status, "被拒时任务状态不变")
		})
	}
}
