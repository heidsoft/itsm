package bpmn

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	domainServiceRequest "itsm-backend/domain/servicerequest"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/servicerequest"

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
	dsn := fmt.Sprintf("file:sr_terminal_guard_%d?mode=memory&cache=shared&_fk=1",
		atomic.AddInt64(&srTerminalGuardDBCounter, 1))
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	const tenantID = 1
	sr := client.ServiceRequest.Create().
		SetTenantID(tenantID).
		SetCatalogID(1).
		SetRequesterID(10).
		SetTitle("终态守卫测试").
		SetStatus(status).
		SetCurrentLevel(1).
		SetTotalLevels(3).
		SaveX(context.Background())
	return client, tenantID, sr.ID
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
// 非终态（submitted/it_approved/provisioning/failed/security_approved）上的合法推进
// 必须照常成功，且 version 递增（乐观锁生效）。
func TestBPMNNonTerminalSRStillWritable(t *testing.T) {
	cases := []struct {
		name   string
		source string
		action string
		vars   map[string]interface{}
		want   string
	}{
		{"submitted_complete", domainServiceRequest.StatusSubmitted, "complete_request", map[string]interface{}{"completion_note": "done"}, domainServiceRequest.StatusDelivered},
		{"submitted_reject", domainServiceRequest.StatusSubmitted, "reject_request", map[string]interface{}{"reject_reason": "no"}, domainServiceRequest.StatusRejected},
		{"submitted_cancel", domainServiceRequest.StatusSubmitted, "cancel_request", map[string]interface{}{"cancel_reason": "user"}, domainServiceRequest.StatusCancelled},
		{"provisioning_complete", domainServiceRequest.StatusProvisioning, "complete_request", map[string]interface{}{"completion_note": "done"}, domainServiceRequest.StatusDelivered},
		{"failed_back_to_provisioning", domainServiceRequest.StatusFailed, "update_request", map[string]interface{}{"status": domainServiceRequest.StatusProvisioning}, domainServiceRequest.StatusProvisioning},
		{"security_approved_assign", domainServiceRequest.StatusSecurityApproved, "assign_request", map[string]interface{}{"assignee_id": 12}, domainServiceRequest.StatusProvisioning},
		{"it_approved_approve", domainServiceRequest.StatusITApproved, "approve_request", map[string]interface{}{}, domainServiceRequest.StatusManagerApproved},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, tenantID, id := newSRGuardFixture(t, tc.source)
			_, versionBefore := readSRGuardState(t, client, id)
			vars := map[string]interface{}{"action": tc.action, "request_id": id}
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
