package service_request

import (
	"context"
	"testing"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// manualDeliverySetup 建一个带 requester 的租户与一个 provisioning 状态的 SR。
// 不注入 SLA/审批桥——本组用例聚焦交付前置守卫本身（SLA 联动语义由
// service_request_delivery_link_test.go 覆盖）。
func manualDeliverySetup(t *testing.T) (*Service, *ent.Client, *ServiceRequest) {
	t.Helper()
	dsn := "file:manual_delivery_guard_test?mode=memory&cache=shared&_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("ManualDeliveryTenant").
		SetCode("MDG-1").
		SetDomain("mdg.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	requester, err := client.User.Create().
		SetUsername("mdg-user").
		SetEmail("mdg-user@example.com").
		SetName("MDG User").
		SetPasswordHash("hash").
		SetRole("manager").
		SetDepartment("IT").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	catalog := client.ServiceCatalog.Create().SetTenantID(tenant.ID).SetName("人工履约").
		SetServiceType("custom").SetDeliveryTime(1).SetApprovalLevel(1).SetPrice(0).SetUnit("次").SaveX(ctx)
	created, err := client.ServiceRequest.Create().
		SetTenantID(tenant.ID).
		SetCatalogID(catalog.ID).
		SetRequesterID(requester.ID).
		SetTitle("手工交付守卫测试").
		SetStatus(SRStatusProvisioning).
		Save(ctx)
	require.NoError(t, err)

	repo := NewEntRepository(client)
	svc := newTestService(repo, nil, nil, client, zaptest.NewLogger(t).Sugar(), nil)
	req := &ServiceRequest{
		ID: created.ID, TenantID: created.TenantID,
		RequesterID: created.RequesterID, Status: created.Status,
		Version: created.Version,
	}
	return svc, client, req
}

// mdCreateTask 给当前 SR 建一条指定状态的交付任务。
func mdCreateTask(t *testing.T, client *ent.Client, req *ServiceRequest, status string) *ent.ProvisioningTask {
	t.Helper()
	task, err := client.ProvisioningTask.Create().
		SetTenantID(req.TenantID).
		SetServiceRequestID(req.ID).
		SetStatus(status).
		Save(context.Background())
	require.NoError(t, err)
	return task
}

// mdReloadSR 重新读 SR 的当前状态与版本。
func mdReloadSR(t *testing.T, client *ent.Client, req *ServiceRequest) (string, int) {
	t.Helper()
	sr, err := client.ServiceRequest.Get(context.Background(), req.ID)
	require.NoError(t, err)
	return sr.Status, sr.Version
}

// TestManualDeliveryBlockedWhileTaskPending 手工交付在任务排队/执行中被拒：
// worker 还会回写自己的结果，手工 delivered 会与之矛盾且污染 SLA/流程事实。
func TestManualDeliveryBlockedWhileTaskPending(t *testing.T) {
	svc, client, req := manualDeliverySetup(t)
	ctx := context.Background()
	task := mdCreateTask(t, client, req, "pending")

	err := svc.UpdateStatus(ctx, req.ID, req.TenantID, req.RequesterID, RoleAgent, SRStatusDelivered)
	require.Error(t, err)
	require.Contains(t, err.Error(), "尚未收口", "应给出任务未收口的具体诊断")
	require.Contains(t, err.Error(), "pending")

	status, version := mdReloadSR(t, client, req)
	require.Equal(t, SRStatusProvisioning, status, "拒绝时 SR 状态必须零变更")
	require.Equal(t, req.Version, version, "拒绝时零写入（版本不推进）")
	reloaded, err := client.ProvisioningTask.Get(ctx, task.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", reloaded.Status, "任务状态不得被守卫改写")
}

// TestManualDeliveryBlockedWhileTaskRunning 执行中的任务同样阻断。
func TestManualDeliveryBlockedWhileTaskRunning(t *testing.T) {
	svc, client, req := manualDeliverySetup(t)
	mdCreateTask(t, client, req, "running")

	err := svc.UpdateStatus(context.Background(), req.ID, req.TenantID, req.RequesterID, RoleAgent, SRStatusDelivered)
	require.Error(t, err)
	require.Contains(t, err.Error(), "running")
	status, _ := mdReloadSR(t, client, req)
	require.Equal(t, SRStatusProvisioning, status)
}

// TestManualDeliveryBlockedWhenTasksFailedOnly 只有失败记录时不得凭空交付：
// 交付从未真实发生，须走重试/人工判定。
func TestManualDeliveryBlockedWhenTasksFailedOnly(t *testing.T) {
	svc, client, req := manualDeliverySetup(t)
	mdCreateTask(t, client, req, "failed")

	err := svc.UpdateStatus(context.Background(), req.ID, req.TenantID, req.RequesterID, RoleAgent, SRStatusDelivered)
	require.Error(t, err)
	require.Contains(t, err.Error(), "无成功记录")
	status, _ := mdReloadSR(t, client, req)
	require.Equal(t, SRStatusProvisioning, status)
}

// TestManualDeliveryAllowedWhenTaskSucceeded 任务已真实交付（completeTask 后 SR 回写
// 失败的修复态）：手工补正是把状态对齐事实，必须放行。
func TestManualDeliveryAllowedWhenTaskSucceeded(t *testing.T) {
	svc, client, req := manualDeliverySetup(t)
	mdCreateTask(t, client, req, "succeeded")

	err := svc.UpdateStatus(context.Background(), req.ID, req.TenantID, req.RequesterID, RoleAgent, SRStatusDelivered)
	require.NoError(t, err)
	status, _ := mdReloadSR(t, client, req)
	require.Equal(t, SRStatusDelivered, status)
}

// TestManualDeliveryAllowedWithoutTasks 零任务的人工履约形态：手工交付是唯一路径，放行。
func TestManualDeliveryAllowedWithoutTasks(t *testing.T) {
	svc, client, req := manualDeliverySetup(t)

	err := svc.UpdateStatus(context.Background(), req.ID, req.TenantID, req.RequesterID, RoleAgent, SRStatusDelivered)
	require.NoError(t, err)
	status, _ := mdReloadSR(t, client, req)
	require.Equal(t, SRStatusDelivered, status)
}

// TestManualDeliveryMixedSucceededAndPending succeeded + pending 混合：仍有任务未收口，
// 一刀切拒绝（宁严勿松——pending 任务可能属于重试批次，回写仍会与手工交付矛盾）。
func TestManualDeliveryMixedSucceededAndPending(t *testing.T) {
	svc, client, req := manualDeliverySetup(t)
	mdCreateTask(t, client, req, "succeeded")
	mdCreateTask(t, client, req, "pending")

	err := svc.UpdateStatus(context.Background(), req.ID, req.TenantID, req.RequesterID, RoleAgent, SRStatusDelivered)
	require.Error(t, err)
	require.Contains(t, err.Error(), "尚未收口")
}

// TestManualDeliveryFailClosedOnTaskLookupError 查询任务失败时拒绝交付：
// fail-closed，不把「查不到」当「零任务」放行。直接调守卫函数并把 client 关闭，
// 绕过 UpdateStatus 前置的 SR 读取（否则错误会被 404 分支截胡，测不到守卫语义）。
func TestManualDeliveryFailClosedOnTaskLookupError(t *testing.T) {
	svc, _, req := manualDeliverySetup(t)
	svc.client.Close()

	err := svc.assertManualDeliveryBacked(context.Background(), req)
	require.Error(t, err)
	require.Contains(t, err.Error(), "拒绝手工交付", "查询失败必须 fail-closed 而非放行")
}
