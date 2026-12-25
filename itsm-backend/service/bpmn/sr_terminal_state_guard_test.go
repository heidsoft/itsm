package bpmn

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	domainProvisioning "itsm-backend/domain/provisioning"
	domainServiceRequest "itsm-backend/domain/servicerequest"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/servicerequest"
	"itsm-backend/ent/user"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

var srTerminalGuardDBCounter int64

// newSRGuardFixture 建一个指定初始状态的服务请求（version 默认 1），
// 返回 client / 租户 / ID。DSN 逐例独立，避免共享内存库互相污染。
func newSRGuardFixture(t *testing.T, status string) (*ent.Client, int, int) {
	t.Helper()
	return newSRGuardFixtureLevels(t, status, 1, 3)
}

func newSRGuardFixtureLevels(t *testing.T, status string, currentLevel, totalLevels int) (*ent.Client, int, int) {
	t.Helper()
	dsn := fmt.Sprintf("file:sr_terminal_guard_%d?mode=memory&cache=shared&_fk=1",
		atomic.AddInt64(&srTerminalGuardDBCounter, 1))
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	tenant := client.Tenant.Create().SetName("sr-guard").SetCode("sr-guard").SaveX(context.Background())
	tenantID := tenant.ID
	// assign_request 现在校验处理人存在、同租户且启用；夹具提供同租启用处理人。
	client.User.Create().
		SetUsername("sr-guard-active").
		SetEmail("sr-guard-active@example.com").
		SetName("sr-guard-active").
		SetPasswordHash("x").
		SetRole("agent").
		SetTenantID(tenantID).
		SetActive(true).
		SaveX(context.Background())
	sr := client.ServiceRequest.Create().
		SetTenantID(tenantID).
		SetCatalogID(1).
		SetRequesterID(10).
		SetTitle("终态守卫测试").
		SetStatus(status).
		SetCurrentLevel(currentLevel).
		SetTotalLevels(totalLevels).
		SaveX(context.Background())
	return client, tenantID, sr.ID
}

// srGuardActiveUserID 返回 newSRGuardFixture 预置的同租启用用户 ID。
func srGuardActiveUserID(t *testing.T, client *ent.Client) int {
	t.Helper()
	u, err := client.User.Query().Where(user.UsernameEQ("sr-guard-active")).Only(context.Background())
	require.NoError(t, err)
	return u.ID
}

func srGuardHandler(t *testing.T, client *ent.Client) *ServiceRequestServiceTaskHandler {
	t.Helper()
	return NewServiceRequestServiceTaskHandler(client, zaptest.NewLogger(t).Sugar())
}

func readSRGuardState(t *testing.T, client *ent.Client, id int) (string, int) {
	t.Helper()
	sr, err := client.ServiceRequest.Query().Where(servicerequest.ID(id)).Only(context.Background())
	require.NoError(t, err)
	return sr.Status, sr.Version
}

// TestBPMNTerminalSRIsImmutable 是核心回归：rejected/delivered/cancelled 已明确终结，
// 任何 BPMN UPDATE action 不得改写。两类真实数据损坏：
//   - cancelled/rejected 被 complete/assign/provision/approve 复活 → 真实开机器/计费
//   - delivered 被 reject/cancel 回退 → 抹掉交付事实，污染 SLA 与流程审计
func TestBPMNTerminalSRIsImmutable(t *testing.T) {
	cases := []struct {
		name   string
		source string
		action string
		vars   map[string]interface{}
	}{
		{"cancelled_complete", domainServiceRequest.StatusCancelled, "complete_request", map[string]interface{}{"completion_note": "revive"}},
		{"cancelled_assign", domainServiceRequest.StatusCancelled, "assign_request", map[string]interface{}{"assignee_id": 11}},
		{"cancelled_provision", domainServiceRequest.StatusCancelled, "provision_resource", map[string]interface{}{"resource_type": "ecs"}},
		{"cancelled_approve", domainServiceRequest.StatusCancelled, "approve_request", map[string]interface{}{}},
		{"rejected_provision", domainServiceRequest.StatusRejected, "provision_resource", map[string]interface{}{"resource_type": "ecs"}},
		{"rejected_complete", domainServiceRequest.StatusRejected, "complete_request", map[string]interface{}{"completion_note": "revive"}},
		{"delivered_reject", domainServiceRequest.StatusDelivered, "reject_request", map[string]interface{}{"reject_reason": "undo"}},
		{"delivered_cancel", domainServiceRequest.StatusDelivered, "cancel_request", map[string]interface{}{"cancel_reason": "undo"}},
		{"cancelled_update", domainServiceRequest.StatusCancelled, "update_request", map[string]interface{}{"status": domainServiceRequest.StatusDelivered}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, tenantID, id := newSRGuardFixture(t, tc.source)
			statusBefore, versionBefore := readSRGuardState(t, client, id)
			vars := map[string]interface{}{"action": tc.action, "request_id": id}
			for k, v := range tc.vars {
				vars[k] = v
			}
			ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
			result, err := srGuardHandler(t, client).Execute(ctx, nil, vars)
			require.Error(t, err, "终态 %s 不得被 %s 改写", tc.source, tc.action)
			assert.Nil(t, result)
			assert.Contains(t, err.Error(), "终态", "诊断必须说明是终态拒绝，不能只报不存在")
			statusAfter, versionAfter := readSRGuardState(t, client, id)
			assert.Equal(t, statusBefore, statusAfter, "落库状态必须保持终态不变")
			assert.Equal(t, versionBefore, versionAfter, "拒绝改写时 version 不得递增")
		})
	}
}

// TestBPMNNonTerminalSRStillWritable 防止「一律拒绝」的假安全：
// 非终态（submitted/manager_approved/it_approved/provisioning/failed/security_approved）
// 上的合法审批推进与履约迁移必须照常成功，且 version 递增（乐观锁生效）。
// 注：原 `submitted_complete`（跳过审批直接交付）已按 QA-0424 状态机校准为非法迁移，
// 正向对照改由 security_approved_provision / it_approved_approve 覆盖。
func TestBPMNNonTerminalSRStillWritable(t *testing.T) {
	cases := []struct {
		name         string
		source       string
		currentLevel int
		totalLevels  int
		action       string
		vars         map[string]interface{}
		want         string
	}{
		{"submitted_reject", domainServiceRequest.StatusSubmitted, 1, 3, "reject_request", map[string]interface{}{"reject_reason": "no"}, domainServiceRequest.StatusRejected},
		{"submitted_cancel", domainServiceRequest.StatusSubmitted, 1, 3, "cancel_request", map[string]interface{}{"cancel_reason": "user"}, domainServiceRequest.StatusCancelled},
		{"provisioning_complete", domainServiceRequest.StatusProvisioning, 3, 3, "complete_request", map[string]interface{}{"completion_note": "done"}, domainServiceRequest.StatusDelivered},
		{"failed_back_to_provisioning", domainServiceRequest.StatusFailed, 3, 3, "update_request", map[string]interface{}{"status": domainServiceRequest.StatusProvisioning}, domainServiceRequest.StatusProvisioning},
		{"security_approved_provision", domainServiceRequest.StatusSecurityApproved, 3, 3, "provision_resource", map[string]interface{}{"resource_type": "ecs"}, domainServiceRequest.StatusProvisioning},
		{"security_approved_assign", domainServiceRequest.StatusSecurityApproved, 3, 3, "assign_request", nil, domainServiceRequest.StatusProvisioning},
		{"it_approved_approve", domainServiceRequest.StatusITApproved, 3, 3, "approve_request", map[string]interface{}{}, domainServiceRequest.StatusSecurityApproved},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, tenantID, id := newSRGuardFixtureLevels(t, tc.source, tc.currentLevel, tc.totalLevels)
			_, versionBefore := readSRGuardState(t, client, id)
			vars := map[string]interface{}{"action": tc.action, "request_id": id}
			if tc.action == "assign_request" {
				vars["assignee_id"] = srGuardActiveUserID(t, client)
			}
			for k, v := range tc.vars {
				vars[k] = v
			}
			ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
			result, err := srGuardHandler(t, client).Execute(ctx, nil, vars)
			require.NoError(t, err, "非终态 %s 上的 %s 必须放行", tc.source, tc.action)
			require.NotNil(t, result)
			statusAfter, versionAfter := readSRGuardState(t, client, id)
			assert.Equal(t, tc.want, statusAfter)
			assert.Equal(t, versionBefore+1, versionAfter, "合法写入必须递增 version")
		})
	}
}

// TestBPMNTerminalGuardKeepsTenantIsolation 确认写时终态谓词不削弱租户隔离：
// 跨租户请求依旧被拒，终态 SR 状态不变。
func TestBPMNTerminalGuardKeepsTenantIsolation(t *testing.T) {
	client, _, id := newSRGuardFixture(t, domainServiceRequest.StatusCancelled)
	ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, 2)
	_, err := srGuardHandler(t, client).Execute(ctx, nil, map[string]interface{}{
		"action": "complete_request", "request_id": id, "tenant_id": 2, "completion_note": "hostile",
	})
	require.Error(t, err)
	status, version := readSRGuardState(t, client, id)
	assert.Equal(t, domainServiceRequest.StatusCancelled, status)
	assert.Equal(t, 1, version)
}

// ---- QA-0424: service_request_task 状态机 / 处理人租户校验 / 交付证据 ----

type srTaskFixture struct {
	ctx            context.Context
	client         *ent.Client
	handler        *ServiceRequestServiceTaskHandler
	tenantID       int
	activeUserID   int
	activeUser2ID  int
	inactiveUserID int
	foreignUserID  int
	seq            int
}

func newSRTaskFixture(t *testing.T) *srTaskFixture {
	t.Helper()
	dsn := fmt.Sprintf("file:sr_task_state_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	tenant, err := client.Tenant.Create().SetName("sr-task-guard").SetCode("sr-task-guard").Save(ctx)
	require.NoError(t, err)
	foreignTenant, err := client.Tenant.Create().SetName("sr-task-foreign").SetCode("sr-task-foreign").Save(ctx)
	require.NoError(t, err)

	mkUser := func(username string, tenantID int, active bool) *ent.User {
		u, uerr := client.User.Create().
			SetUsername(username).
			SetEmail(username + "@example.com").
			SetName(username).
			SetPasswordHash("x").
			SetRole("agent").
			SetTenantID(tenantID).
			SetActive(active).
			Save(ctx)
		require.NoError(t, uerr)
		return u
	}
	active := mkUser("sr-active", tenant.ID, true)
	active2 := mkUser("sr-active2", tenant.ID, true)
	inactive := mkUser("sr-inactive", tenant.ID, false)
	foreign := mkUser("sr-foreign", foreignTenant.ID, true)

	return &srTaskFixture{
		ctx:            context.WithValue(ctx, BPMNTenantIDContextKey, tenant.ID),
		client:         client,
		handler:        NewServiceRequestServiceTaskHandler(client, zaptest.NewLogger(t).Sugar()),
		tenantID:       tenant.ID,
		activeUserID:   active.ID,
		activeUser2ID:  active2.ID,
		inactiveUserID: inactive.ID,
		foreignUserID:  foreign.ID,
	}
}

func (f *srTaskFixture) createSR(t *testing.T, status string, currentLevel, totalLevels int) *ent.ServiceRequest {
	t.Helper()
	f.seq++
	sr, err := f.client.ServiceRequest.Create().
		SetTenantID(f.tenantID).
		SetCatalogID(1).
		SetRequesterID(f.activeUserID).
		SetTitle(fmt.Sprintf("服务任务状态机守卫 %d", f.seq)).
		SetStatus(status).
		SetCurrentLevel(currentLevel).
		SetTotalLevels(totalLevels).
		Save(f.ctx)
	require.NoError(t, err)
	return sr
}

func (f *srTaskFixture) createProvisioningTask(t *testing.T, srID int, status string) *ent.ProvisioningTask {
	t.Helper()
	task, err := f.client.ProvisioningTask.Create().
		SetTenantID(f.tenantID).
		SetServiceRequestID(srID).
		SetStatus(status).
		Save(f.ctx)
	require.NoError(t, err)
	return task
}

func (f *srTaskFixture) exec(t *testing.T, srID int, action string, vars map[string]interface{}) (*dto.ServiceTaskResult, error) {
	t.Helper()
	if vars == nil {
		vars = map[string]interface{}{}
	}
	vars["action"] = action
	vars["request_id"] = srID
	vars["tenant_id"] = f.tenantID
	return f.handler.Execute(f.ctx, nil, vars)
}

func (f *srTaskFixture) reload(t *testing.T, id int) *ent.ServiceRequest {
	t.Helper()
	sr, err := f.client.ServiceRequest.Query().Where(servicerequest.ID(id)).Only(f.ctx)
	require.NoError(t, err)
	return sr
}

// TestBPMNServiceTaskSRStateMachine 锁住服务请求服务任务的状态机边界：
// 未过审批不得直接进入履约/交付，已进入履约不得回退审批态或直接驳回/取消。
// 修复前这些非法迁移全部落库成功（submitted→delivered 凭空交付、submitted→provisioning
// 跳过审批、provisioning→rejected 回退终态）。
func TestBPMNServiceTaskSRStateMachine(t *testing.T) {
	cases := []struct {
		name         string
		source       string
		currentLevel int
		totalLevels  int
		action       string
		vars         map[string]interface{}
	}{
		{"submitted_complete", domainServiceRequest.StatusSubmitted, 1, 3, "complete_request", map[string]interface{}{"completion_note": "skip approval"}},
		{"submitted_assign", domainServiceRequest.StatusSubmitted, 1, 3, "assign_request", nil},
		{"submitted_provision", domainServiceRequest.StatusSubmitted, 1, 3, "provision_resource", map[string]interface{}{"resource_type": "ecs"}},
		{"submitted_update_to_delivered", domainServiceRequest.StatusSubmitted, 1, 3, "update_request", map[string]interface{}{"status": domainServiceRequest.StatusDelivered}},
		{"manager_approved_complete", domainServiceRequest.StatusManagerApproved, 2, 3, "complete_request", map[string]interface{}{"completion_note": "skip"}},
		{"security_approved_complete", domainServiceRequest.StatusSecurityApproved, 3, 3, "complete_request", map[string]interface{}{"completion_note": "skip provisioning"}},
		{"provisioning_reject", domainServiceRequest.StatusProvisioning, 3, 3, "reject_request", map[string]interface{}{"reject_reason": "undo"}},
		{"provisioning_cancel", domainServiceRequest.StatusProvisioning, 3, 3, "cancel_request", map[string]interface{}{"cancel_reason": "undo"}},
		{"provisioning_approve_regression", domainServiceRequest.StatusProvisioning, 3, 3, "approve_request", nil},
		{"failed_complete", domainServiceRequest.StatusFailed, 3, 3, "complete_request", map[string]interface{}{"completion_note": "skip retry"}},
		{"failed_reject", domainServiceRequest.StatusFailed, 3, 3, "reject_request", map[string]interface{}{"reject_reason": "undo"}},
		{"security_approved_approve_regression", domainServiceRequest.StatusSecurityApproved, 1, 3, "approve_request", nil},
		{"submitted_approve_straight_to_it", domainServiceRequest.StatusSubmitted, 2, 3, "approve_request", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSRTaskFixture(t)
			sr := f.createSR(t, tc.source, tc.currentLevel, tc.totalLevels)
			vars := map[string]interface{}{}
			if tc.action == "assign_request" {
				vars["assignee_id"] = f.activeUserID
			}
			for k, v := range tc.vars {
				vars[k] = v
			}
			result, err := f.exec(t, sr.ID, tc.action, vars)
			require.Error(t, err, "非法迁移 %s -> %s (%s) 必须被拒绝", tc.source, tc.action, tc.name)
			assert.Nil(t, result)
			assert.Contains(t, err.Error(), "非法", "诊断必须说明是非法状态转换，而不是笼统失败")
			after := f.reload(t, sr.ID)
			assert.Equal(t, tc.source, after.Status, "拒绝后状态不得变化")
			assert.Equal(t, sr.Version, after.Version, "拒绝写入时 version 不得递增")
			assert.Zero(t, after.ProcessorID, "拒绝写入时不得写入处理人")
		})
	}
}

// TestBPMNServiceTaskSRValidTransitions 正向对照：合法审批推进与履约迁移照常成功并递增版本。
func TestBPMNServiceTaskSRValidTransitions(t *testing.T) {
	cases := []struct {
		name         string
		source       string
		currentLevel int
		totalLevels  int
		action       string
		vars         map[string]interface{}
		want         string
	}{
		{"submitted_approve_level1", domainServiceRequest.StatusSubmitted, 1, 3, "approve_request", nil, domainServiceRequest.StatusManagerApproved},
		{"manager_approved_approve_level2", domainServiceRequest.StatusManagerApproved, 2, 3, "approve_request", nil, domainServiceRequest.StatusITApproved},
		{"it_approved_approve_level3", domainServiceRequest.StatusITApproved, 3, 3, "approve_request", nil, domainServiceRequest.StatusSecurityApproved},
		{"submitted_approve_single_level", domainServiceRequest.StatusSubmitted, 1, 1, "approve_request", nil, domainServiceRequest.StatusSecurityApproved},
		{"submitted_reject", domainServiceRequest.StatusSubmitted, 1, 3, "reject_request", map[string]interface{}{"reject_reason": "no"}, domainServiceRequest.StatusRejected},
		{"manager_approved_cancel", domainServiceRequest.StatusManagerApproved, 2, 3, "cancel_request", map[string]interface{}{"cancel_reason": "user"}, domainServiceRequest.StatusCancelled},
		{"security_approved_provision", domainServiceRequest.StatusSecurityApproved, 3, 3, "provision_resource", map[string]interface{}{"resource_type": "ecs"}, domainServiceRequest.StatusProvisioning},
		{"failed_provision_retry", domainServiceRequest.StatusFailed, 3, 3, "provision_resource", map[string]interface{}{"resource_type": "ecs"}, domainServiceRequest.StatusProvisioning},
		{"failed_update_to_provisioning", domainServiceRequest.StatusFailed, 3, 3, "update_request", map[string]interface{}{"status": domainServiceRequest.StatusProvisioning}, domainServiceRequest.StatusProvisioning},
		{"failed_cancel", domainServiceRequest.StatusFailed, 3, 3, "cancel_request", map[string]interface{}{"cancel_reason": "abandon"}, domainServiceRequest.StatusCancelled},
		{"provisioning_complete_no_tasks", domainServiceRequest.StatusProvisioning, 3, 3, "complete_request", map[string]interface{}{"completion_note": "manual"}, domainServiceRequest.StatusDelivered},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSRTaskFixture(t)
			sr := f.createSR(t, tc.source, tc.currentLevel, tc.totalLevels)
			result, err := f.exec(t, sr.ID, tc.action, tc.vars)
			require.NoError(t, err, "合法迁移 %s 上的 %s 必须放行", tc.source, tc.action)
			require.NotNil(t, result)
			after := f.reload(t, sr.ID)
			assert.Equal(t, tc.want, after.Status)
			assert.Equal(t, sr.Version+1, after.Version, "合法写入必须递增 version")
		})
	}
}

// TestBPMNServiceTaskSRAssigneeTenantScope 处理人必须存在、同租户且启用；
// 修复前 assign_request 把任意 assignee_id 直接写入 processor_id（跨租/停用/不存在均成功）。
func TestBPMNServiceTaskSRAssigneeTenantScope(t *testing.T) {
	t.Run("foreign_tenant_assignee_rejected", func(t *testing.T) {
		f := newSRTaskFixture(t)
		sr := f.createSR(t, domainServiceRequest.StatusSecurityApproved, 3, 3)
		_, err := f.exec(t, sr.ID, "assign_request", map[string]interface{}{"assignee_id": f.foreignUserID})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "处理人")
		after := f.reload(t, sr.ID)
		assert.Equal(t, domainServiceRequest.StatusSecurityApproved, after.Status)
		assert.Zero(t, after.ProcessorID, "跨租处理人不得写入 processor_id")
		assert.Equal(t, sr.Version, after.Version)
	})
	t.Run("inactive_assignee_rejected", func(t *testing.T) {
		f := newSRTaskFixture(t)
		sr := f.createSR(t, domainServiceRequest.StatusSecurityApproved, 3, 3)
		_, err := f.exec(t, sr.ID, "assign_request", map[string]interface{}{"assignee_id": f.inactiveUserID})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "处理人")
		after := f.reload(t, sr.ID)
		assert.Zero(t, after.ProcessorID)
		assert.Equal(t, sr.Version, after.Version)
	})
	t.Run("missing_assignee_rejected", func(t *testing.T) {
		f := newSRTaskFixture(t)
		sr := f.createSR(t, domainServiceRequest.StatusSecurityApproved, 3, 3)
		_, err := f.exec(t, sr.ID, "assign_request", map[string]interface{}{"assignee_id": 999999})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "处理人")
		after := f.reload(t, sr.ID)
		assert.Zero(t, after.ProcessorID)
	})
	t.Run("same_tenant_active_assignee_accepted", func(t *testing.T) {
		f := newSRTaskFixture(t)
		sr := f.createSR(t, domainServiceRequest.StatusSecurityApproved, 3, 3)
		result, err := f.exec(t, sr.ID, "assign_request", map[string]interface{}{"assignee_id": f.activeUserID})
		require.NoError(t, err)
		require.NotNil(t, result)
		after := f.reload(t, sr.ID)
		assert.Equal(t, domainServiceRequest.StatusProvisioning, after.Status)
		assert.Equal(t, f.activeUserID, after.ProcessorID)
		assert.Equal(t, sr.Version+1, after.Version)
	})
	t.Run("provisioning_reassign_accepted", func(t *testing.T) {
		f := newSRTaskFixture(t)
		sr := f.createSR(t, domainServiceRequest.StatusProvisioning, 3, 3)
		_, err := f.exec(t, sr.ID, "assign_request", map[string]interface{}{"assignee_id": f.activeUser2ID})
		require.NoError(t, err, "履约中改派同租启用处理人属于合法字段更新")
		after := f.reload(t, sr.ID)
		assert.Equal(t, domainServiceRequest.StatusProvisioning, after.Status)
		assert.Equal(t, f.activeUser2ID, after.ProcessorID)
	})
}

// TestBPMNServiceTaskSRDeliveryEvidence 与服务请求运营接口同口径的交付证据守卫：
// 存在未收口/全部失败的交付任务时不得置为 delivered（修复前无证据也直接交付，污染 SLA 与交付事实）。
func TestBPMNServiceTaskSRDeliveryEvidence(t *testing.T) {
	cases := []struct {
		name       string
		taskStatus string
	}{
		{"pending_task_blocks_delivery", string(domainProvisioning.TaskPending)},
		{"running_task_blocks_delivery", string(domainProvisioning.TaskRunning)},
		{"failed_only_task_blocks_delivery", string(domainProvisioning.TaskFailed)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSRTaskFixture(t)
			sr := f.createSR(t, domainServiceRequest.StatusProvisioning, 3, 3)
			f.createProvisioningTask(t, sr.ID, tc.taskStatus)
			_, err := f.exec(t, sr.ID, "complete_request", map[string]interface{}{"completion_note": "premature"})
			require.Error(t, err, "交付任务 %s 时不得置为已交付", tc.taskStatus)
			assert.Contains(t, err.Error(), "交付")
			after := f.reload(t, sr.ID)
			assert.Equal(t, domainServiceRequest.StatusProvisioning, after.Status)
			assert.Equal(t, sr.Version, after.Version)
		})
	}
	t.Run("succeeded_task_allows_delivery", func(t *testing.T) {
		f := newSRTaskFixture(t)
		sr := f.createSR(t, domainServiceRequest.StatusProvisioning, 3, 3)
		f.createProvisioningTask(t, sr.ID, string(domainProvisioning.TaskSucceeded))
		_, err := f.exec(t, sr.ID, "complete_request", map[string]interface{}{"completion_note": "done"})
		require.NoError(t, err)
		after := f.reload(t, sr.ID)
		assert.Equal(t, domainServiceRequest.StatusDelivered, after.Status)
	})
	t.Run("mixed_succeeded_and_pending_blocks_delivery", func(t *testing.T) {
		f := newSRTaskFixture(t)
		sr := f.createSR(t, domainServiceRequest.StatusProvisioning, 3, 3)
		f.createProvisioningTask(t, sr.ID, string(domainProvisioning.TaskSucceeded))
		f.createProvisioningTask(t, sr.ID, string(domainProvisioning.TaskPending))
		_, err := f.exec(t, sr.ID, "complete_request", map[string]interface{}{"completion_note": "partial"})
		require.Error(t, err, "仍有未收口交付任务时不得置为已交付")
		after := f.reload(t, sr.ID)
		assert.Equal(t, domainServiceRequest.StatusProvisioning, after.Status)
	})
}

// TestBPMNServiceTaskSRIdempotentReplay 已达成目标态的重放必须幂等成功且不改写版本/时间戳，
// 与同族 incident_task 的幂等 no-op 口径一致；修复前重复执行报「终态」错误会让命令重试死信。
func TestBPMNServiceTaskSRIdempotentReplay(t *testing.T) {
	cases := []struct {
		name   string
		status string
		action string
		vars   map[string]interface{}
	}{
		{"delivered_complete", domainServiceRequest.StatusDelivered, "complete_request", map[string]interface{}{"completion_note": "replay"}},
		{"rejected_reject", domainServiceRequest.StatusRejected, "reject_request", map[string]interface{}{"reject_reason": "replay"}},
		{"cancelled_cancel", domainServiceRequest.StatusCancelled, "cancel_request", map[string]interface{}{"cancel_reason": "replay"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSRTaskFixture(t)
			sr := f.createSR(t, tc.status, 3, 3)
			before := f.reload(t, sr.ID)
			result, err := f.exec(t, sr.ID, tc.action, tc.vars)
			require.NoError(t, err, "已处于目标态 %s 的重放必须幂等成功", tc.status)
			require.NotNil(t, result)
			assert.True(t, result.Success)
			after := f.reload(t, sr.ID)
			assert.Equal(t, tc.status, after.Status)
			assert.Equal(t, before.Version, after.Version, "幂等重放不得递增 version")
			assert.Equal(t, before.CompletedAt, after.CompletedAt, "幂等重放不得改写完成时间")
		})
	}
}
