package service

import (
	"context"
	"testing"

	"itsm-backend/domain/provisioning"
	domainSR "itsm-backend/domain/servicerequest"
	"itsm-backend/ent"
	"itsm-backend/ent/auditlog"
	"itsm-backend/ent/provisioningtask"
	entsr "itsm-backend/ent/servicerequest"
	"itsm-backend/infrastructure/cloud"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// V3.0 第 19 轮回归锁：交付异步回写必须带源状态谓词。
//
// r12（PR#156）只在 ExecuteTask / ResolveTaskManually 的执行前加了读时闸门，
// 但闸门与最终状态回写之间有最长 5 分钟的 worker 窗口。窗口内用户撤回 SR，
// 回写点仍以 Where(ID, TenantID) 无条件把终态改成 provisioning/delivered/failed
// ——撤回绕过 + 真实云资源费用 + SLA/BPMN 事实污染。
//
// 本组用例全部调用生产实现，不用手抄算法副本。

// cancellationProvider 在 provider.Execute 内把 SR 置为 cancelled，
// 确定性复现「闸门已放行、回写前状态被改写」的时序窗口。
type cancellationProvider struct {
	client *ent.Client
	srID   int
	calls  int
}

func (p *cancellationProvider) Name() string               { return "test-cancel-midflight" }
func (p *cancellationProvider) RequiresCloudAccount() bool { return false }
func (p *cancellationProvider) Execute(ctx context.Context, _ cloud.ExecuteRequest) (*cloud.ExecuteResult, error) {
	p.calls++
	_, err := p.client.ServiceRequest.Update().
		Where(entsr.IDEQ(p.srID)).
		SetStatus(domainSR.StatusCancelled).
		Save(ctx)
	if err != nil {
		return nil, err
	}
	return &cloud.ExecuteResult{Resources: map[string]string{"instance_id": "i-midflight"}}, nil
}

// 1. markServiceRequestStatus 不得把 cancelled 拉回 provisioning。
func TestMarkServiceRequestStatusRespectsSourceState(t *testing.T) {
	for _, terminal := range []string{
		domainSR.StatusCancelled,
		domainSR.StatusRejected,
		domainSR.StatusDelivered,
	} {
		t.Run(terminal, func(t *testing.T) {
			client, ctx, tenantID, requesterID := newRecoveryFixture(t)
			svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
			req, task := seedCancelledDeliveryTask(t, client, ctx, tenantID, requesterID, terminal)
			before, err := client.ServiceRequest.Get(ctx, req.ID)
			require.NoError(t, err)

			svc.markServiceRequestStatus(ctx, tenantID, req.ID, domainSR.StatusProvisioning, "")

			after, err := client.ServiceRequest.Get(ctx, req.ID)
			require.NoError(t, err)
			require.Equal(t, terminal, after.Status, "终态不得被异步回写复活")
			require.Equal(t, before.Version, after.Version, "未发生写入时 version 不得变化")
			_ = task
		})
	}
}

// 2. completeTask 不得在 SR 被撤回后写 delivered，但任务仍须如实记录云交付成功。
func TestCompleteTaskDoesNotOverwriteTerminalServiceRequest(t *testing.T) {
	client, ctx, tenantID, requesterID := newRecoveryFixture(t)
	svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
	req, task := seedCancelledDeliveryTask(t, client, ctx, tenantID, requesterID, domainSR.StatusCancelled)

	_, err := svc.completeTask(ctx, tenantID, task, requesterID,
		&cloud.ExecuteResult{Resources: map[string]string{"instance_id": "i-after-cancel"}})
	require.NoError(t, err, "云资源已真实创建，任务本身仍应成功")

	srAfter, err := client.ServiceRequest.Get(ctx, req.ID)
	require.NoError(t, err)
	require.Equal(t, domainSR.StatusCancelled, srAfter.Status, "已撤回申请不得被写成 delivered")

	taskAfter, err := client.ProvisioningTask.Query().Where(provisioningtask.IDEQ(task.ID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, string(provisioning.TaskSucceeded), taskAfter.Status)

	logs, err := client.AuditLog.Query().Where(
		auditlog.TenantIDEQ(tenantID),
		auditlog.ActionEQ("provision.sr.writeback_conflict"),
	).All(ctx)
	require.NoError(t, err)
	require.Len(t, logs, 1, "必须有且仅有一条回写冲突审计")
	require.NotNil(t, logs[0].RequestBody)
	require.Contains(t, *logs[0].RequestBody, "cancelled")
	require.Contains(t, *logs[0].RequestBody, "delivered")
}

// 3. 闸门通过后、回写前撤回：ExecuteTask 全流程确定性复现。
func TestExecuteTaskMidflightCancellationDoesNotOverwriteSR(t *testing.T) {
	client, ctx, tenantID, requesterID := newRecoveryFixture(t)
	svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
	req, task := seedCancelledDeliveryTask(t, client, ctx, tenantID, requesterID, domainSR.StatusFailed)
	provider := &cancellationProvider{client: client, srID: req.ID}
	svc.SetProvider(provider)

	done, err := svc.ExecuteTask(ctx, task.ID, tenantID, requesterID)
	require.NoError(t, err)
	require.Equal(t, 1, provider.calls)
	require.Equal(t, string(provisioning.TaskSucceeded), done.Status)

	srAfter, err := client.ServiceRequest.Get(ctx, req.ID)
	require.NoError(t, err)
	require.Equal(t, domainSR.StatusCancelled, srAfter.Status,
		"闸门后撤回的 SR 不得被 markServiceRequestStatus/completeTask 复活")

	logs, err := client.AuditLog.Query().Where(
		auditlog.TenantIDEQ(tenantID),
		auditlog.ActionEQ("provision.sr.writeback_conflict"),
	).All(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, logs, "冲突必须有审计证据")
}

// 4. 合法重试路径必须畅通，防「一律拒绝」假修复。
func TestWritebackGuardAllowsLegitimateFailedRetry(t *testing.T) {
	client, ctx, tenantID, requesterID := newRecoveryFixture(t)
	svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
	req, task := seedCancelledDeliveryTask(t, client, ctx, tenantID, requesterID, domainSR.StatusFailed)
	before, err := client.ServiceRequest.Get(ctx, req.ID)
	require.NoError(t, err)

	done, err := svc.ExecuteTask(ctx, task.ID, tenantID, requesterID)
	require.NoError(t, err)
	require.Equal(t, string(provisioning.TaskSucceeded), done.Status)

	after, err := client.ServiceRequest.Get(ctx, req.ID)
	require.NoError(t, err)
	require.Equal(t, domainSR.StatusDelivered, after.Status, "合法重试必须正常交付")
	require.Greater(t, after.Version, before.Version, "异步回写必须推进 version，使 HTTP 乐观锁可见")
}

// 5. 跨租户回写不得影响他租户 SR。
func TestWritebackGuardTenantIsolation(t *testing.T) {
	client, ctx, tenantID, requesterID := newRecoveryFixture(t)
	svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
	req, _ := seedCancelledDeliveryTask(t, client, ctx, tenantID, requesterID, domainSR.StatusFailed)

	svc.markServiceRequestStatus(ctx, tenantID+9999, req.ID, domainSR.StatusProvisioning, "")

	after, err := client.ServiceRequest.Get(ctx, req.ID)
	require.NoError(t, err)
	require.Equal(t, domainSR.StatusFailed, after.Status, "错误租户不得改写 SR 状态")
}
