package bpmn

import (
	"context"
	"testing"

	"itsm-backend/common"
	domainServiceRequest "itsm-backend/domain/servicerequest"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/servicerequest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// newSRStatusFixture 建一个已提交态的服务请求，供各 action 直接改写状态。
func newSRStatusFixture(t *testing.T) (*ent.Client, int, int) {
	t.Helper()
	client := enttest.Open(t, "sqlite3", "file:sr_status_vocab?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	const tenantID = 1
	sr := client.ServiceRequest.Create().
		SetTenantID(tenantID).
		SetCatalogID(1).
		SetRequesterID(10).
		SetTitle("词表对齐测试").
		SetStatus(domainServiceRequest.StatusSubmitted).
		SaveX(context.Background())
	return client, tenantID, sr.ID
}

func srStatusHandler(t *testing.T, client *ent.Client) *ServiceRequestServiceTaskHandler {
	return NewServiceRequestServiceTaskHandler(client, zaptest.NewLogger(t).Sugar())
}

func readSRStatus(t *testing.T, client *ent.Client, id int) string {
	t.Helper()
	sr, err := client.ServiceRequest.Query().Where(servicerequest.ID(id)).Only(context.Background())
	require.NoError(t, err)
	return sr.Status
}

// TestBPMNSRStatusAlwaysInVocabulary 是核心回归：8 个 action 真实执行后，
// 落库 status 必须全部落在 9 值词表内。SQLite 无 Postgres 的 CHECK 约束，
// 旧实现写入 approved/in_progress/completed 会在此"假绿"——本测试用
// common.StatusValueAllowed 直接断言，把生产约束前置到测试层。
func TestBPMNSRStatusAlwaysInVocabulary(t *testing.T) {
	cases := []struct {
		action string
		vars   map[string]interface{}
	}{
		{"assign_request", map[string]interface{}{"request_id": 0, "assignee_id": 11}},
		{"provision_resource", map[string]interface{}{"request_id": 0, "resource_type": "ecs"}},
		{"complete_request", map[string]interface{}{"request_id": 0, "completion_note": "done"}},
		{"reject_request", map[string]interface{}{"request_id": 0, "reject_reason": "no"}},
		{"cancel_request", map[string]interface{}{"request_id": 0, "cancel_reason": "user"}},
		{"approve_request", map[string]interface{}{"request_id": 0}},
		{"update_request", map[string]interface{}{"request_id": 0, "title": "renamed"}},
		{"create_request", map[string]interface{}{"title": "new", "catalog_id": 1, "requester_id": 10}},
	}
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			client, tenantID, id := newSRStatusFixture(t)
			vars := map[string]interface{}{"action": tc.action}
			for k, v := range tc.vars {
				if k == "request_id" {
					vars[k] = id
				} else {
					vars[k] = v
				}
			}
			ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
			h := srStatusHandler(t, client)
			result, err := h.Execute(ctx, nil, vars)
			require.NoError(t, err, "action=%s 不应因词表外状态失败", tc.action)
			require.NotNil(t, result)
			status := readSRStatus(t, client, id)
			assert.True(t, common.StatusValueAllowed("service_requests", "status", status),
				"action=%s 落库了词表外状态 %q", tc.action, status)
		})
	}
}

// TestBPMNSRActionStatusMapping 锁死每个 action 的目标状态，防止
// 「全部改成同一个合法值」这类假修复（例如把 complete 也写成 provisioning）。
func TestBPMNSRActionStatusMapping(t *testing.T) {
	cases := []struct {
		action string
		vars   map[string]interface{}
		want   string
	}{
		{"assign_request", map[string]interface{}{"assignee_id": 11}, domainServiceRequest.StatusProvisioning},
		{"provision_resource", map[string]interface{}{"resource_type": "ecs"}, domainServiceRequest.StatusProvisioning},
		{"complete_request", map[string]interface{}{"completion_note": "done"}, domainServiceRequest.StatusDelivered},
		{"reject_request", map[string]interface{}{"reject_reason": "no"}, domainServiceRequest.StatusRejected},
		{"cancel_request", map[string]interface{}{"cancel_reason": "user"}, domainServiceRequest.StatusCancelled},
	}
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			client, tenantID, id := newSRStatusFixture(t)
			vars := map[string]interface{}{"request_id": id, "action": tc.action}
			for k, v := range tc.vars {
				vars[k] = v
			}
			ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
			_, err := srStatusHandler(t, client).Execute(ctx, nil, vars)
			require.NoError(t, err)
			assert.Equal(t, tc.want, readSRStatus(t, client, id))
		})
	}
}

// TestBPMNApproveRequestUsesSingleSourceMapping 验证 approve 多级映射与
// domain 单一事实源逐值一致，且 current_level 推进与 handlers 同口径。
func TestBPMNApproveRequestUsesSingleSourceMapping(t *testing.T) {
	cases := []struct {
		level int
		total int
	}{
		{1, 1}, {1, 3}, {2, 3}, {3, 3},
	}
	for _, tc := range cases {
		t.Run("level"+string(rune('0'+tc.level))+"of"+string(rune('0'+tc.total)), func(t *testing.T) {
			client, tenantID, id := newSRStatusFixture(t)
			client.ServiceRequest.UpdateOneID(id).
				SetCurrentLevel(tc.level).
				SetTotalLevels(tc.total).
				SaveX(context.Background())
			ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
			_, err := srStatusHandler(t, client).Execute(ctx, nil, map[string]interface{}{"request_id": id, "action": "approve_request"})
			require.NoError(t, err)
			wantStatus := domainServiceRequest.LevelApprovedStatus(tc.level, tc.total)
			assert.Equal(t, wantStatus, readSRStatus(t, client, id))
			sr, err := client.ServiceRequest.Query().Where(servicerequest.ID(id)).Only(context.Background())
			require.NoError(t, err)
			wantLevel := tc.level
			if tc.level < tc.total {
				wantLevel = tc.level + 1
			}
			assert.Equal(t, wantLevel, sr.CurrentLevel)
		})
	}
}

// TestBPMNUpdateRequestRejectsOutOfVocabularyStatus 验证变量透传被守住：
// 词表外值拒绝且状态不变（旧实现直接落库）。
func TestBPMNUpdateRequestRejectsOutOfVocabularyStatus(t *testing.T) {
	for _, bad := range []string{"approved", "in_progress", "completed", "bogus", "DONE"} {
		t.Run(bad, func(t *testing.T) {
			client, tenantID, id := newSRStatusFixture(t)
			ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
			result, err := srStatusHandler(t, client).Execute(ctx, nil, map[string]interface{}{
				"action":     "update_request",
				"request_id": id,
				"status":     bad,
			})
			require.Error(t, err)
			assert.Nil(t, result)
			assert.Contains(t, err.Error(), "非法的服务请求状态")
			assert.Equal(t, domainServiceRequest.StatusSubmitted, readSRStatus(t, client, id),
				"拒绝时状态必须不变")
		})
	}
}

// TestBPMNUpdateRequestAllowsInVocabularyStatus 防止「一律拒绝」的假安全。
func TestBPMNUpdateRequestAllowsInVocabularyStatus(t *testing.T) {
	client, tenantID, id := newSRStatusFixture(t)
	ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
	_, err := srStatusHandler(t, client).Execute(ctx, nil, map[string]interface{}{
		"action":     "update_request",
		"request_id": id,
		"status":     domainServiceRequest.StatusFailed,
	})
	require.NoError(t, err)
	assert.Equal(t, domainServiceRequest.StatusFailed, readSRStatus(t, client, id))
}

// TestBPMNSRStatusCrossTenantRejected 跨租户请求被 getRequestByIDWithTenant 拒绝，
// 不发生任何写入（词表守卫不得成为绕过租户隔离的新路径）。
func TestBPMNSRStatusCrossTenantRejected(t *testing.T) {
	client, _, id := newSRStatusFixture(t)
	ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, 2) // SR 属于 tenant 1
	_, err := srStatusHandler(t, client).Execute(ctx, nil, map[string]interface{}{
		"action":          "complete_request",
		"request_id":      id,
		"tenant_id":       2,
		"completion_note": "hostile",
	})
	require.Error(t, err)
	assert.Equal(t, domainServiceRequest.StatusSubmitted, readSRStatus(t, client, id))
}
