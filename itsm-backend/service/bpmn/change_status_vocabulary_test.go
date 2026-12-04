package bpmn

import (
	"context"
	"fmt"
	"testing"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/change"
	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// newChangeStatusFixture 建一个 in_progress 态的变更，供各 action 直接改写状态。
func newChangeStatusFixture(t *testing.T) (*ent.Client, int, int) {
	t.Helper()
	client := enttest.Open(t, "sqlite3", "file:change_status_vocab?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	const tenantID = 1
	c := client.Change.Create().
		SetTenantID(tenantID).
		SetCreatedBy(10).
		SetTitle("词表对齐测试").
		SetStatus("in_progress").
		SaveX(context.Background())
	return client, tenantID, c.ID
}

func changeStatusHandler(t *testing.T, client *ent.Client) *ChangeServiceTaskHandler {
	return NewChangeServiceTaskHandler(client, zaptest.NewLogger(t).Sugar())
}

func readChangeStatus(t *testing.T, client *ent.Client, id int) string {
	t.Helper()
	c, err := client.Change.Query().Where(change.ID(id)).Only(context.Background())
	require.NoError(t, err)
	return string(c.Status)
}

// TestBPMNChangeStatusAlwaysInVocabulary 是核心回归：所有写状态的 action 执行后，
// 落库 status 必须落在 changes.status 的 CHECK 词表内。SQLite 无 Postgres 的
// CHECK 约束，旧实现写 pending_approval / verification_passed / verification_failed
// 会在此"假绿"——本测试用 common.StatusValueAllowed 直接断言，把生产约束前置到测试层。
func TestBPMNChangeStatusAlwaysInVocabulary(t *testing.T) {
	cases := []struct {
		action string
		vars   map[string]interface{}
	}{
		{"approve_change", nil},
		{"reject_change", map[string]interface{}{"reject_reason": "no"}},
		{"schedule_change", nil},
		{"implement_change", nil},
		{"verify_change", map[string]interface{}{"verification_result": "passed"}},
		{"verify_change", map[string]interface{}{"verification_result": "failed"}},
		{"close_change", nil},
	}
	for _, tc := range cases {
		name := tc.action
		if tc.vars != nil {
			name = fmt.Sprintf("%s_%v", tc.action, tc.vars)
		}
		t.Run(name, func(t *testing.T) {
			client, tenantID, id := newChangeStatusFixture(t)
			vars := map[string]interface{}{"action": tc.action, "change_id": id}
			for k, v := range tc.vars {
				vars[k] = v
			}
			ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
			result, err := changeStatusHandler(t, client).Execute(ctx, nil, vars)
			require.NoError(t, err, "action=%s 不应因词表外状态失败", tc.action)
			require.NotNil(t, result)
			status := readChangeStatus(t, client, id)
			assert.True(t, common.StatusValueAllowed("changes", "status", status),
				"action=%s 落库了词表外状态 %q", tc.action, status)
		})
	}
}

// TestBPMNChangeActionStatusMapping 锁死每个 action 的目标状态，防止
// "全部改成同一个合法值"这类假修复（例如把 verify 也写成 approved）。
func TestBPMNChangeActionStatusMapping(t *testing.T) {
	cases := []struct {
		action string
		vars   map[string]interface{}
		want   string
	}{
		{"approve_change", nil, "pending"},
		{"verify_change", map[string]interface{}{"verification_result": "passed"}, "completed"},
		{"verify_change", map[string]interface{}{"verification_result": "failed"}, "failed"},
	}
	for _, tc := range cases {
		name := tc.action
		if tc.vars != nil {
			name = fmt.Sprintf("%s_%v", tc.action, tc.vars)
		}
		t.Run(name, func(t *testing.T) {
			client, tenantID, id := newChangeStatusFixture(t)
			vars := map[string]interface{}{"action": tc.action, "change_id": id}
			for k, v := range tc.vars {
				vars[k] = v
			}
			ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
			_, err := changeStatusHandler(t, client).Execute(ctx, nil, vars)
			require.NoError(t, err)
			assert.Equal(t, tc.want, readChangeStatus(t, client, id))
		})
	}
}

// TestBPMNUpdateChangeRejectsOutOfVocabularyStatus 验证变量透传被守住：
// 词表外值拒绝且状态不变（旧实现直接落库，生产库撞 23514）。
func TestBPMNUpdateChangeRejectsOutOfVocabularyStatus(t *testing.T) {
	for _, bad := range []string{"pending_approval", "verification_passed", "bogus", "DONE"} {
		t.Run(bad, func(t *testing.T) {
			client, tenantID, id := newChangeStatusFixture(t)
			ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
			_, err := changeStatusHandler(t, client).Execute(ctx, nil, map[string]interface{}{
				"action":    "update_change",
				"change_id": id,
				"status":    bad,
			})
			require.Error(t, err, "词表外状态 %q 必须被拒绝", bad)
			assert.Equal(t, "in_progress", readChangeStatus(t, client, id), "失败不得改写状态")
		})
	}
}
