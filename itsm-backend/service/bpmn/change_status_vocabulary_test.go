package bpmn

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	baseent "entgo.io/ent"
	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/change"
	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

var changeVocabFixtureSeq int64

func newChangeVocabClient(t *testing.T) *ent.Client {
	t.Helper()
	dsn := fmt.Sprintf("file:change_status_vocab_%d?mode=memory&cache=shared&_fk=1", atomic.AddInt64(&changeVocabFixtureSeq, 1))
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// newChangeStatusFixture 建一个 in_progress 态的变更，供各 action 直接改写状态。
func newChangeStatusFixture(t *testing.T) (*ent.Client, int, int) {
	t.Helper()
	client := newChangeVocabClient(t)
	const tenantID = 1
	c := client.Change.Create().
		SetTenantID(tenantID).
		SetCreatedBy(10).
		SetTitle("词表对齐测试").
		SetStatus("in_progress").
		SaveX(context.Background())
	return client, tenantID, c.ID
}

// newChangeFixtureFor 构造带指定起始状态、类型、租户及软删标记的变更。
func newChangeFixtureFor(t *testing.T, status, changeType string, tenantID int, deleted bool) (*ent.Client, *ent.Change) {
	t.Helper()
	client := newChangeVocabClient(t)
	create := client.Change.Create().
		SetTenantID(tenantID).
		SetCreatedBy(10).
		SetTitle("变更状态机守卫测试").
		SetStatus(change.Status(status)).
		SetType(changeType)
	if deleted {
		create.SetDeletedAt(time.Now())
	}
	return client, create.SaveX(context.Background())
}

func execChangeAction(t *testing.T, client *ent.Client, tenantID, changeID int, action string, vars map[string]interface{}) (*dto.ServiceTaskResult, error) {
	t.Helper()
	if vars == nil {
		vars = map[string]interface{}{}
	}
	vars["action"] = action
	vars["change_id"] = changeID
	ctx := context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
	return changeStatusHandler(t, client).Execute(ctx, nil, vars)
}

func readChangeRecord(t *testing.T, client *ent.Client, id int) *ent.Change {
	t.Helper()
	c, err := client.Change.Query().Where(change.ID(id)).Only(context.Background())
	require.NoError(t, err)
	return c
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
	// from 取各 action 在普通变更状态机下的合法源状态，
	// 使本例继续守住「落库状态永远在数据库 CHECK 词表内」这一原有不变量。
	cases := []struct {
		from   string
		action string
		vars   map[string]interface{}
	}{
		{"draft", "approve_change", nil},
		{"pending", "reject_change", map[string]interface{}{"reject_reason": "no"}},
		{"approved", "schedule_change", nil},
		{"scheduled", "implement_change", nil},
		{"in_progress", "verify_change", map[string]interface{}{"verification_result": "passed"}},
		{"in_progress", "verify_change", map[string]interface{}{"verification_result": "failed"}},
		{"completed", "close_change", nil},
	}
	for _, tc := range cases {
		name := tc.from + "_" + tc.action
		if tc.vars != nil {
			name = fmt.Sprintf("%s_%v", name, tc.vars)
		}
		t.Run(name, func(t *testing.T) {
			client, tenantID, id := newChangeStatusFixture(t)
			require.NoError(t, client.Change.UpdateOneID(id).SetStatus(change.Status(tc.from)).Exec(context.Background()))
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
		from   string
		action string
		vars   map[string]interface{}
		want   string
	}{
		{"draft", "approve_change", nil, "pending"},
		{"in_progress", "verify_change", map[string]interface{}{"verification_result": "passed"}, "completed"},
		{"in_progress", "verify_change", map[string]interface{}{"verification_result": "failed"}, "failed"},
	}
	for _, tc := range cases {
		name := tc.from + "_" + tc.action
		if tc.vars != nil {
			name = fmt.Sprintf("%s_%v", name, tc.vars)
		}
		t.Run(name, func(t *testing.T) {
			client, tenantID, id := newChangeStatusFixture(t)
			require.NoError(t, client.Change.UpdateOneID(id).SetStatus(change.Status(tc.from)).Exec(context.Background()))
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

// changeTenantTakeover 在 getChangeByIDWithTenant 的读校验返回后、服务任务写入前，
// 把目标变更行搬到他租，确定性模拟 TOCTOU 窗口。
type changeTenantTakeover struct {
	client   *ent.Client
	armed    bool
	fired    bool
	targetID int
	toTenant int
}

func (i *changeTenantTakeover) Intercept() baseent.Interceptor {
	return baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			value, err := next.Query(ctx, q)
			if err != nil || !i.armed || i.fired {
				return value, err
			}
			if _, ok := q.(*ent.ChangeQuery); !ok {
				return value, err
			}
			hasTarget := false
			switch rows := value.(type) {
			case []*ent.Change:
				for _, row := range rows {
					if row.ID == i.targetID {
						hasTarget = true
					}
				}
			case *ent.Change:
				hasTarget = rows != nil && rows.ID == i.targetID
			}
			if !hasTarget {
				return value, err
			}
			i.fired = true
			if _, moveErr := i.client.Change.UpdateOneID(i.targetID).SetTenantID(i.toTenant).Save(ctx); moveErr != nil {
				return value, moveErr
			}
			return value, nil
		})
	})
}

// TestBPMNChangeServiceTaskRejectsTerminalRevival 锁死终态变更不可复活/改写：
// rejected / cancelled / closed 在 dto.ChangeBaseTransitions 中出边为空集合，
// 任何 BPMN 服务任务都不得把它们改成非终态，也不得写其他字段。
func TestBPMNChangeServiceTaskRejectsTerminalRevival(t *testing.T) {
	actions := []struct {
		action string
		vars   map[string]interface{}
	}{
		{"approve_change", nil},
		{"reject_change", map[string]interface{}{"reject_reason": "late"}},
		{"schedule_change", nil},
		{"implement_change", nil},
		{"verify_change", map[string]interface{}{"verification_result": "passed"}},
		{"close_change", nil},
		{"update_change", map[string]interface{}{"status": "draft", "title": "revived"}},
		{"assess_risk", nil},
	}
	for _, from := range []string{"rejected", "cancelled", "closed"} {
		for _, tc := range actions {
			if tc.action == "close_change" && from == "closed" {
				continue
			}
			t.Run(from+"_"+tc.action, func(t *testing.T) {
				client, c := newChangeFixtureFor(t, from, "normal", 1, false)
				_, err := execChangeAction(t, client, 1, c.ID, tc.action, tc.vars)
				require.Error(t, err, "终态 %q 不得被 %s 改写", from, tc.action)
				stored := readChangeRecord(t, client, c.ID)
				assert.Equal(t, from, string(stored.Status), "失败不得改写状态")
				assert.Equal(t, c.Title, stored.Title, "失败不得改写标题")
			})
		}
	}
}

// TestBPMNChangeServiceTaskEnforcesStateMachine 双向核验变更状态机单一事实源：
// 非法迁移必须失败保持原状态，合法迁移必须成功落到目标状态。
func TestBPMNChangeServiceTaskEnforcesStateMachine(t *testing.T) {
	illegal := []struct {
		from   string
		typ    string
		action string
		vars   map[string]interface{}
	}{
		{"draft", "normal", "reject_change", map[string]interface{}{"reject_reason": "no"}},
		{"draft", "normal", "schedule_change", nil},
		{"draft", "normal", "verify_change", map[string]interface{}{"verification_result": "passed"}},
		{"pending", "normal", "implement_change", nil},
		{"approved", "normal", "verify_change", map[string]interface{}{"verification_result": "passed"}},
		{"in_progress", "normal", "approve_change", nil},
		{"in_progress", "normal", "schedule_change", nil},
		{"in_progress", "normal", "close_change", nil},
		{"completed", "normal", "implement_change", nil},
		{"approved", "normal", "approve_change", nil},
		{"in_progress", "normal", "update_change", map[string]interface{}{"status": "approved"}},
		{"draft", "emergency", "close_change", nil},
	}
	for _, tc := range illegal {
		t.Run("illegal_"+tc.from+"_"+tc.typ+"_"+tc.action, func(t *testing.T) {
			client, c := newChangeFixtureFor(t, tc.from, tc.typ, 1, false)
			_, err := execChangeAction(t, client, 1, c.ID, tc.action, tc.vars)
			require.Error(t, err, "非法迁移 %s -> %s(%s, action=%s) 必须拒绝", tc.from, tc.action, tc.typ, tc.action)
			assert.Equal(t, tc.from, string(readChangeRecord(t, client, c.ID).Status), "失败不得改写状态")
		})
	}
	legal := []struct {
		from   string
		typ    string
		action string
		vars   map[string]interface{}
		want   string
	}{
		{"draft", "normal", "approve_change", nil, "pending"},
		{"pending", "normal", "reject_change", map[string]interface{}{"reject_reason": "no"}, "rejected"},
		{"approved", "normal", "schedule_change", nil, "scheduled"},
		{"scheduled", "normal", "implement_change", nil, "in_progress"},
		{"in_progress", "normal", "verify_change", map[string]interface{}{"verification_result": "passed"}, "completed"},
		{"in_progress", "normal", "verify_change", map[string]interface{}{"verification_result": "failed"}, "failed"},
		{"completed", "normal", "close_change", nil, "closed"},
		{"failed", "normal", "schedule_change", nil, "scheduled"},
		{"in_progress", "normal", "update_change", map[string]interface{}{"status": "completed"}, "completed"},
		{"draft", "emergency", "implement_change", nil, "in_progress"},
	}
	for _, tc := range legal {
		t.Run("legal_"+tc.from+"_"+tc.typ+"_"+tc.action, func(t *testing.T) {
			client, c := newChangeFixtureFor(t, tc.from, tc.typ, 1, false)
			_, err := execChangeAction(t, client, 1, c.ID, tc.action, tc.vars)
			require.NoError(t, err, "合法迁移 %s -> %s(%s) 必须成功", tc.from, tc.want, tc.action)
			assert.Equal(t, tc.want, string(readChangeRecord(t, client, c.ID).Status))
		})
	}
}

// TestBPMNChangeWriteCarriesTenantScope 复现读校验与主键裸写之间的 TOCTOU：
// 行在窗口内迁往他租后，写入必须带租户谓词并失败，绝不跨租改写状态。
func TestBPMNChangeWriteCarriesTenantScope(t *testing.T) {
	for _, tc := range []struct {
		action string
		vars   map[string]interface{}
	}{
		{"implement_change", nil},
		{"close_change", nil},
		{"assess_risk", nil},
	} {
		t.Run(tc.action, func(t *testing.T) {
			from := "approved"
			if tc.action == "close_change" {
				from = "completed"
			}
			client, c := newChangeFixtureFor(t, from, "normal", 1, false)
			takeover := &changeTenantTakeover{client: client, targetID: c.ID, toTenant: 2}
			client.Intercept(takeover.Intercept())
			takeover.armed = true
			_, err := execChangeAction(t, client, 1, c.ID, tc.action, tc.vars)
			require.Error(t, err, "读校验后行已迁到租户 2，写入必须失败")
			require.True(t, takeover.fired, "拦截器必须在实际读路径触发，否则本例是假绿")
			stored := readChangeRecord(t, client, c.ID)
			assert.Equal(t, 2, stored.TenantID, "他租行归属不变")
			assert.Equal(t, from, string(stored.Status), "他租行状态不得被跨租改写")
		})
	}
}

// TestBPMNChangeServiceTaskRejectsSoftDeleted 软删除变更不可被流程服务任务写回。
func TestBPMNChangeServiceTaskRejectsSoftDeleted(t *testing.T) {
	client, c := newChangeFixtureFor(t, "pending", "normal", 1, true)
	_, err := execChangeAction(t, client, 1, c.ID, "approve_change", nil)
	require.Error(t, err, "软删除变更必须拒绝写入")
	assert.Equal(t, "pending", string(readChangeRecord(t, client, c.ID).Status))
}
