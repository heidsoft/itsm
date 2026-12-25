package bpmn

import (
	"context"
	"fmt"
	"testing"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// 本文件锁住 incident_task 服务任务的真实业务后置条件：
//   - 终态（closed/cancelled）事件不得被服务任务改写/复活；
//   - 所有状态写入必须通过 common.IsValidIncidentStatusTransition 单一事实源；
//   - 处理人必须同租户且启用；
//   - 每次写入走版本 CAS（version+1），不得静默覆盖并发更新；
//   - 软删除事件不可被流程写回。
//
// 背景：内置 incident_emergency_flow_cn 模板的 assign_incident / escalate_incident
// 直接 SetStatus/Save，绕过 HTTP 侧状态机、处理人校验与版本条件更新；已关闭事件
// 会被改回 assigned/escalated，已取消事件可被「复活」，跨租/停用用户也可被写成处理人。

type incidentTransitionFixture struct {
	ctx            context.Context
	client         *ent.Client
	handler        *IncidentServiceTaskHandler
	tenantID       int
	activeUserID   int
	activeUser2ID  int
	inactiveUserID int
	foreignUserID  int
	seq            int
}

func newIncidentTransitionFixture(t *testing.T) *incidentTransitionFixture {
	t.Helper()
	dsn := fmt.Sprintf("file:incident_transition_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	tenant, err := client.Tenant.Create().SetName("incident-guard").SetCode("incident-guard").Save(ctx)
	require.NoError(t, err)
	foreignTenant, err := client.Tenant.Create().SetName("incident-foreign").SetCode("incident-foreign").Save(ctx)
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
	active := mkUser("active", tenant.ID, true)
	active2 := mkUser("active2", tenant.ID, true)
	inactive := mkUser("inactive", tenant.ID, false)
	foreign := mkUser("foreign", foreignTenant.ID, true)

	ctx = context.WithValue(ctx, BPMNTenantIDContextKey, tenant.ID)
	return &incidentTransitionFixture{
		ctx:            ctx,
		client:         client,
		handler:        NewIncidentServiceTaskHandler(client, zaptest.NewLogger(t).Sugar()),
		tenantID:       tenant.ID,
		activeUserID:   active.ID,
		activeUser2ID:  active2.ID,
		inactiveUserID: inactive.ID,
		foreignUserID:  foreign.ID,
	}
}

func (f *incidentTransitionFixture) createIncident(t *testing.T, status string) *ent.Incident {
	t.Helper()
	f.seq++
	inc, err := f.client.Incident.Create().
		SetTitle("状态机守卫测试").
		SetDescription("incident_task 后置条件").
		SetStatus(status).
		SetPriority("high").
		SetSeverity("high").
		SetIncidentNumber(fmt.Sprintf("INC-GUARD-%06d", f.seq)).
		SetReporterID(f.activeUserID).
		SetTenantID(f.tenantID).
		SetDetectedAt(time.Now()).
		Save(f.ctx)
	require.NoError(t, err)
	return inc
}

func (f *incidentTransitionFixture) exec(t *testing.T, incidentID int, action string, vars map[string]interface{}) (*dto.ServiceTaskResult, error) {
	t.Helper()
	if vars == nil {
		vars = map[string]interface{}{}
	}
	vars["action"] = action
	vars["incident_id"] = incidentID
	vars["tenant_id"] = f.tenantID
	return f.handler.Execute(f.ctx, nil, vars)
}

func (f *incidentTransitionFixture) reload(t *testing.T, id int) *ent.Incident {
	t.Helper()
	inc, err := f.client.Incident.Get(f.ctx, id)
	require.NoError(t, err)
	return inc
}

func incidentSnapshot(inc *ent.Incident) string {
	return fmt.Sprintf("status=%s version=%d assignee=%d title=%s category=%s level=%d resolved=%v closed=%v",
		inc.Status, inc.Version, inc.AssigneeID, inc.Title, inc.Category, inc.EscalationLevel,
		inc.ResolvedAt.IsZero(), inc.ClosedAt.IsZero())
}

// TestIncidentServiceTask_TerminalIncidentIsNotWritable 终态事件不得被任何服务任务改写。
func TestIncidentServiceTask_TerminalIncidentIsNotWritable(t *testing.T) {
	cases := []struct {
		name   string
		action string
		vars   func(f *incidentTransitionFixture) map[string]interface{}
	}{
		{"assign", "assign_incident", func(f *incidentTransitionFixture) map[string]interface{} {
			return map[string]interface{}{"assignee_id": f.activeUser2ID}
		}},
		{"escalate", "escalate_incident", func(f *incidentTransitionFixture) map[string]interface{} {
			return map[string]interface{}{"escalation_level": 3, "escalation_reason": "revive"}
		}},
		{"resolve", "resolve_incident", func(f *incidentTransitionFixture) map[string]interface{} {
			return map[string]interface{}{"resolution": "revive"}
		}},
		{"acknowledge", "acknowledge_incident", func(f *incidentTransitionFixture) map[string]interface{} {
			return map[string]interface{}{}
		}},
		{"categorize", "categorize_incident", func(f *incidentTransitionFixture) map[string]interface{} {
			return map[string]interface{}{"category": "network", "subcategory": "vpn"}
		}},
		{"update_status_new", "update_incident", func(f *incidentTransitionFixture) map[string]interface{} {
			return map[string]interface{}{"status": "new", "title": "revived"}
		}},
		{"update_status_assigned", "update_incident", func(f *incidentTransitionFixture) map[string]interface{} {
			return map[string]interface{}{"status": "assigned"}
		}},
		{"update_status_bogus", "update_incident", func(f *incidentTransitionFixture) map[string]interface{} {
			return map[string]interface{}{"status": "bogus"}
		}},
		{"update_fields_only", "update_incident", func(f *incidentTransitionFixture) map[string]interface{} {
			return map[string]interface{}{"title": "mutated"}
		}},
	}

	for _, terminal := range []string{common.IncidentStatusClosed, common.IncidentStatusCancelled} {
		for _, tc := range cases {
			t.Run(terminal+"/"+tc.name, func(t *testing.T) {
				f := newIncidentTransitionFixture(t)
				inc := f.createIncident(t, terminal)
				before := incidentSnapshot(inc)

				result, err := f.exec(t, inc.ID, tc.action, tc.vars(f))
				require.Error(t, err, "终态事件 %s 的 %s 动作必须被拒绝", terminal, tc.action)
				assert.Nil(t, result)
				assert.Contains(t, err.Error(), "终态")

				after := f.reload(t, inc.ID)
				assert.Equal(t, before, incidentSnapshot(after), "拒绝后事件不得有任何写入")
			})
		}
	}

	t.Run("close_on_cancelled_rejected", func(t *testing.T) {
		f := newIncidentTransitionFixture(t)
		inc := f.createIncident(t, common.IncidentStatusCancelled)
		before := incidentSnapshot(inc)

		result, err := f.exec(t, inc.ID, "close_incident", map[string]interface{}{"feedback": "x"})
		require.Error(t, err)
		assert.Nil(t, result)
		assert.Equal(t, before, incidentSnapshot(f.reload(t, inc.ID)))
	})

	t.Run("close_on_closed_is_idempotent_noop", func(t *testing.T) {
		f := newIncidentTransitionFixture(t)
		inc := f.createIncident(t, common.IncidentStatusClosed)
		_, err := f.client.Incident.UpdateOneID(inc.ID).
			SetClosedAt(time.Now().Add(-time.Hour)).Save(f.ctx)
		require.NoError(t, err)
		before, err := f.client.Incident.Get(f.ctx, inc.ID)
		require.NoError(t, err)

		result, err := f.exec(t, inc.ID, "close_incident", map[string]interface{}{"feedback": "again"})
		require.NoError(t, err, "已关闭事件重复 close 幂等成功，不重新写时间戳")
		require.NotNil(t, result)
		assert.True(t, result.Success)

		after := f.reload(t, inc.ID)
		assert.Equal(t, before.Version, after.Version, "幂等 no-op 不得递增版本")
		assert.True(t, before.ClosedAt.Equal(after.ClosedAt), "幂等 no-op 不得改写 closed_at")
	})
}

// TestIncidentServiceTask_StatusMachineGuard 非终态也必须走权威状态机。
func TestIncidentServiceTask_StatusMachineGuard(t *testing.T) {
	illegal := []struct {
		name   string
		status string
		action string
		vars   map[string]interface{}
	}{
		{"resolve_from_new", common.IncidentStatusNew, "resolve_incident", map[string]interface{}{"resolution": "skip"}},
		{"resolve_from_assigned", common.IncidentStatusAssigned, "resolve_incident", map[string]interface{}{"resolution": "skip"}},
		{"close_from_in_progress", common.IncidentStatusInProgress, "close_incident", map[string]interface{}{"feedback": "skip"}},
		{"close_from_new", common.IncidentStatusNew, "close_incident", map[string]interface{}{"feedback": "skip"}},
		{"acknowledge_from_in_progress", common.IncidentStatusInProgress, "acknowledge_incident", map[string]interface{}{}},
		{"update_bogus_status", common.IncidentStatusNew, "update_incident", map[string]interface{}{"status": "bogus"}},
		{"update_direct_close", common.IncidentStatusInProgress, "update_incident", map[string]interface{}{"status": "closed"}},
		{"update_direct_resolve", common.IncidentStatusInProgress, "update_incident", map[string]interface{}{"status": "resolved"}},
		{"update_illegal_transition", common.IncidentStatusNew, "update_incident", map[string]interface{}{"status": "resolved"}},
		{"escalate_resolved", common.IncidentStatusResolved, "escalate_incident", map[string]interface{}{"escalation_level": 2}},
		{"update_resolved_to_in_progress", common.IncidentStatusResolved, "update_incident", map[string]interface{}{"status": "in_progress"}},
	}
	for _, tc := range illegal {
		t.Run("illegal/"+tc.name, func(t *testing.T) {
			f := newIncidentTransitionFixture(t)
			inc := f.createIncident(t, tc.status)
			before := incidentSnapshot(inc)

			result, err := f.exec(t, inc.ID, tc.action, tc.vars)
			require.Error(t, err, "%s 必须被拒绝", tc.name)
			assert.Nil(t, result)
			assert.Equal(t, before, incidentSnapshot(f.reload(t, inc.ID)), "失败不得部分写入")
		})
	}

	legal := []struct {
		name       string
		status     string
		action     string
		vars       map[string]interface{}
		wantStatus string
		check      func(t *testing.T, after *ent.Incident, versionBefore int)
	}{
		{
			name:       "assign_new_to_assigned",
			status:     common.IncidentStatusNew,
			action:     "assign_incident",
			wantStatus: common.IncidentStatusAssigned,
			check: func(t *testing.T, after *ent.Incident, versionBefore int) {
				assert.Equal(t, versionBefore+1, after.Version)
			},
		},
		{
			name:       "acknowledge_new",
			status:     common.IncidentStatusNew,
			action:     "acknowledge_incident",
			wantStatus: common.IncidentStatusAcknowledged,
			check: func(t *testing.T, after *ent.Incident, versionBefore int) {
				assert.Equal(t, versionBefore+1, after.Version)
			},
		},
		{
			name:       "resolve_in_progress",
			status:     common.IncidentStatusInProgress,
			action:     "resolve_incident",
			wantStatus: common.IncidentStatusResolved,
			check: func(t *testing.T, after *ent.Incident, versionBefore int) {
				assert.Equal(t, versionBefore+1, after.Version)
				assert.False(t, after.ResolvedAt.IsZero(), "resolved_at 必须落库")
			},
		},
		{
			name:       "close_resolved",
			status:     common.IncidentStatusResolved,
			action:     "close_incident",
			wantStatus: common.IncidentStatusClosed,
			check: func(t *testing.T, after *ent.Incident, versionBefore int) {
				assert.Equal(t, versionBefore+1, after.Version)
				assert.False(t, after.ClosedAt.IsZero(), "closed_at 必须落库")
			},
		},
		{
			name:       "escalate_assigned",
			status:     common.IncidentStatusAssigned,
			action:     "escalate_incident",
			wantStatus: common.IncidentStatusEscalated,
			check: func(t *testing.T, after *ent.Incident, versionBefore int) {
				assert.Equal(t, versionBefore+1, after.Version)
				assert.Equal(t, 2, after.EscalationLevel)
				assert.False(t, after.EscalatedAt.IsZero(), "escalated_at 必须落库")
			},
		},
		{
			name:       "update_assigned_to_in_progress",
			status:     common.IncidentStatusAssigned,
			action:     "update_incident",
			vars:       map[string]interface{}{"status": common.IncidentStatusInProgress},
			wantStatus: common.IncidentStatusInProgress,
			check: func(t *testing.T, after *ent.Incident, versionBefore int) {
				assert.Equal(t, versionBefore+1, after.Version)
				assert.Equal(t, "新标题", after.Title)
			},
		},
	}
	for _, tc := range legal {
		t.Run("legal/"+tc.name, func(t *testing.T) {
			f := newIncidentTransitionFixture(t)
			inc := f.createIncident(t, tc.status)
			vars := tc.vars
			if vars == nil {
				vars = map[string]interface{}{}
			}
			vars["assignee_id"] = f.activeUser2ID
			vars["escalation_level"] = 2
			vars["title"] = "新标题"
			versionBefore := inc.Version

			result, err := f.exec(t, inc.ID, tc.action, vars)
			require.NoError(t, err)
			require.NotNil(t, result)
			assert.True(t, result.Success)

			after := f.reload(t, inc.ID)
			assert.Equal(t, tc.wantStatus, after.Status)
			if tc.action == "assign_incident" {
				assert.Equal(t, f.activeUser2ID, after.AssigneeID)
			}
			tc.check(t, after, versionBefore)
		})
	}

	t.Run("legal/assign_in_progress_preserves_status", func(t *testing.T) {
		f := newIncidentTransitionFixture(t)
		inc := f.createIncident(t, common.IncidentStatusInProgress)
		versionBefore := inc.Version

		result, err := f.exec(t, inc.ID, "assign_incident", map[string]interface{}{"assignee_id": f.activeUser2ID})
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.True(t, result.Success)

		after := f.reload(t, inc.ID)
		assert.Equal(t, common.IncidentStatusInProgress, after.Status, "非法迁移不得回退为 assigned")
		assert.Equal(t, f.activeUser2ID, after.AssigneeID, "分配处理人仍然生效")
		assert.Equal(t, versionBefore+1, after.Version)
	})
}

// TestIncidentServiceTask_AssignValidatesAssignee 处理人必须存在、同租户且启用。
func TestIncidentServiceTask_AssignValidatesAssignee(t *testing.T) {
	cases := []struct {
		name       string
		assigneeID func(f *incidentTransitionFixture) int
	}{
		{"cross_tenant", func(f *incidentTransitionFixture) int { return f.foreignUserID }},
		{"inactive", func(f *incidentTransitionFixture) int { return f.inactiveUserID }},
		{"nonexistent", func(f *incidentTransitionFixture) int { return 999999 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newIncidentTransitionFixture(t)
			inc := f.createIncident(t, common.IncidentStatusNew)
			before := incidentSnapshot(inc)

			result, err := f.exec(t, inc.ID, "assign_incident", map[string]interface{}{"assignee_id": tc.assigneeID(f)})
			require.Error(t, err, "非法处理人必须拒绝")
			assert.Nil(t, result)
			assert.Equal(t, before, incidentSnapshot(f.reload(t, inc.ID)), "拒绝后不得写入处理人/状态/版本")
		})
	}

	t.Run("valid_active_same_tenant", func(t *testing.T) {
		f := newIncidentTransitionFixture(t)
		inc := f.createIncident(t, common.IncidentStatusNew)
		result, err := f.exec(t, inc.ID, "assign_incident", map[string]interface{}{"assignee_id": f.activeUser2ID})
		require.NoError(t, err)
		require.NotNil(t, result)
		after := f.reload(t, inc.ID)
		assert.Equal(t, f.activeUser2ID, after.AssigneeID)
		assert.Equal(t, common.IncidentStatusAssigned, after.Status)
	})
}

// TestIncidentServiceTask_SoftDeletedIncidentRejected 软删除事件不得被流程写回。
func TestIncidentServiceTask_SoftDeletedIncidentRejected(t *testing.T) {
	f := newIncidentTransitionFixture(t)
	inc := f.createIncident(t, common.IncidentStatusNew)
	_, err := f.client.Incident.UpdateOneID(inc.ID).SetDeletedAt(time.Now()).Save(f.ctx)
	require.NoError(t, err)
	before, err := f.client.Incident.Get(f.ctx, inc.ID)
	require.NoError(t, err)

	result, err := f.exec(t, inc.ID, "assign_incident", map[string]interface{}{"assignee_id": f.activeUserID})
	require.Error(t, err, "软删除事件不得被服务任务改写")
	assert.Nil(t, result)
	after := f.reload(t, inc.ID)
	assert.Equal(t, incidentSnapshot(before), incidentSnapshot(after))
}
