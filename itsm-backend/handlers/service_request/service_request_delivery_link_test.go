package service_request

import (
	"context"
	"testing"
	"time"

	"itsm-backend/internal/services"
	"itsm-backend/service/sla"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func newDeliveryLinkService(t *testing.T) (*Service, *sla.Store, int, int) {
	t.Helper()
	repo, client, tenantID := srOutboxSetup(t)
	ctx := context.Background()
	requester, err := client.User.Query().First(ctx)
	require.NoError(t, err)

	slaSvc := service.NewTicketSLAService(client, zaptest.NewLogger(t).Sugar())
	store := sla.NewStore(client, sla.NewEngine(nil))
	slaSvc.SetSLAStore(store)

	svc := newTestService(repo, nil, nil, client, zaptest.NewLogger(t).Sugar(), nil)
	svc.SetSLAService(slaSvc)
	return svc, store, tenantID, requester.ID
}

func createProvisioningServiceRequest(t *testing.T, svc *Service, tenantID, requesterID int, status string) *ServiceRequest {
	t.Helper()
	ctx := context.Background()
	catalog := svc.client.ServiceCatalog.Create().SetTenantID(tenantID).SetName("人工履约").
		SetServiceType("custom").SetDeliveryTime(1).SetApprovalLevel(1).SetPrice(0).SetUnit("次").SaveX(ctx)
	created, err := svc.client.ServiceRequest.Create().
		SetTenantID(tenantID).
		SetCatalogID(catalog.ID).
		SetRequesterID(requesterID).
		SetTitle("交付联动测试").
		SetStatus(status).
		Save(ctx)
	require.NoError(t, err)
	return &ServiceRequest{ID: created.ID, TenantID: created.TenantID, RequesterID: created.RequesterID, Status: created.Status}
}

func TestProvisioningLifecycleRecordsSLAFirstResponseAndResolution(t *testing.T) {
	svc, store, tenantID, requesterID := newDeliveryLinkService(t)
	ctx := context.Background()
	req := createProvisioningServiceRequest(t, svc, tenantID, requesterID, SRStatusProvisioning)

	err := store.SaveDeadlines(ctx, tenantID, "service_request", req.ID, 0, nil, nil)
	require.NoError(t, err)

	svc.OnProvisioningStarted(ctx, tenantID, req.ID, requesterID)
	state, err := store.GetState(ctx, tenantID, "service_request", req.ID)
	require.NoError(t, err)
	require.False(t, state.FirstResponseAt.IsZero(), "开始交付即视为首次响应")
	firstResponse := state.FirstResponseAt

	// 重复通知不得把响应时间越改越晚。
	svc.OnProvisioningStarted(ctx, tenantID, req.ID, requesterID)
	state, err = store.GetState(ctx, tenantID, "service_request", req.ID)
	require.NoError(t, err)
	require.True(t, firstResponse.Equal(state.FirstResponseAt), "首次响应只记一次")

	svc.OnProvisioningFinished(ctx, tenantID, req.ID, requesterID, true, "")
	state, err = store.GetState(ctx, tenantID, "service_request", req.ID)
	require.NoError(t, err)
	require.False(t, state.ResolvedAt.IsZero(), "交付成功必须记录解决时间")
	require.Equal(t, "met", state.Status)
}

func TestProvisioningFailureKeepsSLAUnresolved(t *testing.T) {
	svc, store, tenantID, requesterID := newDeliveryLinkService(t)
	ctx := context.Background()
	req := createProvisioningServiceRequest(t, svc, tenantID, requesterID, SRStatusProvisioning)

	err := store.SaveDeadlines(ctx, tenantID, "service_request", req.ID, 0, nil, nil)
	require.NoError(t, err)

	svc.OnProvisioningFinished(ctx, tenantID, req.ID, requesterID, false, "云 API 失败")
	state, err := store.GetState(ctx, tenantID, "service_request", req.ID)
	require.NoError(t, err)
	require.True(t, state.ResolvedAt.IsZero(), "交付失败不是解决，SLA 必须保持未结")
	require.Equal(t, "active", state.Status)
}

func TestUpdateStatusDeliveredResolvesSLA(t *testing.T) {
	svc, store, tenantID, requesterID := newDeliveryLinkService(t)
	ctx := context.Background()
	req := createProvisioningServiceRequest(t, svc, tenantID, requesterID, SRStatusProvisioning)

	err := store.SaveDeadlines(ctx, tenantID, "service_request", req.ID, 0, nil, nil)
	require.NoError(t, err)

	require.NoError(t, svc.UpdateStatus(ctx, req.ID, tenantID, requesterID, RoleAgent, SRStatusDelivered))

	state, err := store.GetState(ctx, tenantID, "service_request", req.ID)
	require.NoError(t, err)
	require.False(t, state.ResolvedAt.IsZero())
	require.WithinDuration(t, time.Now(), state.ResolvedAt, time.Minute)
}

// TestTerminalServiceRequestsSettleSLA 验证「业务终态 + SLA 权威态」最终一致：
// 驳回（rejected）与取消（cancelled）都是不可逆转终态，流程实例与待审批行会被
// 收口，因此 sla_states 不得继续停留在 active / resolved_at=NULL。
//
// 与 QA-0503（工单终态同事务收口 SLA）、QA-0506（事件取消终态收口 SLA）同口径，
// 但服务请求此前只在 delivered 分支调用 markSLAResolved，驳回与取消两条终态路径
// 遗漏了 SLA 收口。
func TestTerminalServiceRequestsSettleSLA(t *testing.T) {
	t.Run("cancelled", func(t *testing.T) {
		svc, store, tenantID, requesterID := newDeliveryLinkService(t)
		ctx := context.Background()
		req := createProvisioningServiceRequest(t, svc, tenantID, requesterID, SRStatusSubmitted)
		require.NoError(t, store.SaveDeadlines(ctx, tenantID, "service_request", req.ID, 0, nil, nil))

		require.NoError(t, svc.UpdateStatus(ctx, req.ID, tenantID, requesterID, RoleManager, SRStatusCancelled))
		state, err := store.GetState(ctx, tenantID, "service_request", req.ID)
		require.NoError(t, err)
		require.False(t, state.ResolvedAt.IsZero(), "取消属于终态，SLA 必须收口 resolved_at")
		require.Contains(t, []string{"met", "breached"}, state.Status, "终态 SLA 不得停留在 active")
		require.False(t, state.FirstResponseAt.IsZero(), "取消收口应补齐首次响应，避免半截事实")
	})

	t.Run("rejected", func(t *testing.T) {
		svc, store, tenantID, requesterID := newDeliveryLinkService(t)
		ctx := context.Background()
		client := svc.client

		approver, err := client.User.Create().
			SetUsername("sr-terminal-approver").
			SetEmail("sr-terminal-approver@example.com").
			SetName("Terminal Approver").
			SetPasswordHash("hash").
			SetRole(RoleManager).
			SetDepartment("IT").
			SetActive(true).
			SetTenantID(tenantID).
			Save(ctx)
		require.NoError(t, err)

		catalog := client.ServiceCatalog.Create().SetTenantID(tenantID).SetName("终态驳回").
			SetServiceType("custom").SetDeliveryTime(1).SetApprovalLevel(1).SetPrice(0).SetUnit("次").SaveX(ctx)
		created, err := client.ServiceRequest.Create().
			SetTenantID(tenantID).
			SetCatalogID(catalog.ID).
			SetRequesterID(requesterID).
			SetTitle("驳回收口测试").
			SetStatus(SRStatusSubmitted).
			SetCurrentLevel(1).
			SetTotalLevels(1).
			Save(ctx)
		require.NoError(t, err)
		_, err = client.ServiceRequestApproval.Create().
			SetTenantID(tenantID).
			SetServiceRequestID(created.ID).
			SetLevel(1).
			SetStep(ApprovalStepManager).
			SetStatus(ApprovalStatusPending).
			SetTimeoutHours(24).
			Save(ctx)
		require.NoError(t, err)
		require.NoError(t, store.SaveDeadlines(ctx, tenantID, "service_request", created.ID, 0, nil, nil))
		srCreateBPMNFixture(t, client, tenantID, "terminal_reject", created.ID, approver.ID)

		rejected, _, err := svc.ApplyApproval(ctx, created.ID, tenantID, approver.ID, "reject", "不符合合规要求", RoleManager, "IT")
		require.NoError(t, err)
		require.Equal(t, SRStatusRejected, rejected.Status)

		state, err := store.GetState(ctx, tenantID, "service_request", created.ID)
		require.NoError(t, err)
		require.False(t, state.ResolvedAt.IsZero(), "驳回属于终态，SLA 必须收口 resolved_at")
		require.Contains(t, []string{"met", "breached"}, state.Status, "终态 SLA 不得停留在 active")
		require.False(t, state.FirstResponseAt.IsZero(), "审批动作已是首次响应")
	})
}
