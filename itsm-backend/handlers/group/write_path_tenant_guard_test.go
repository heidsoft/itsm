package group

import (
	"context"
	"fmt"
	"testing"
	"time"

	baseent "entgo.io/ent"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/group"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// groupTenantTakeover 在第一次 GroupQuery 命中目标行（Only 返回实体或 Exist 返回计数 > 0）后，
// 把该组搬到他租，精确模拟「租户校验读」与「主键写」之间的 TOCTOU 窗口。
//
// 夹具在挂载拦截器之前全部建好；拦截器只在被测调用期间工作，且只触发一次。
// 它不修改产品代码、不复制业务逻辑，只改变 DB 在两步之间的事实，
// 从而让「读校验是唯一防线」的写法在测试里确定性地暴露出来。
type groupTenantTakeover struct {
	client   *ent.Client
	armed    bool
	fired    bool
	targetID int
	toTenant int
}

func (i *groupTenantTakeover) Intercept() baseent.Interceptor {
	return baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			value, err := next.Query(ctx, q)
			if err != nil || !i.armed || i.fired {
				return value, err
			}
			if _, ok := q.(*ent.GroupQuery); !ok {
				return value, err
			}
			hit := false
			switch v := value.(type) {
			case []*ent.Group:
				for _, g := range v {
					if g != nil && g.ID == i.targetID {
						hit = true
					}
				}
			case int:
				hit = v > 0
			case []int:
				// Exist → FirstID → IDs()，返回命中行的 ID 切片。
				for _, id := range v {
					if id == i.targetID {
						hit = true
					}
				}
			}
			if !hit {
				return value, err
			}
			i.fired = true
			_, moveErr := i.client.Group.UpdateOneID(i.targetID).
				SetTenantID(i.toTenant).Save(ctx)
			if moveErr != nil {
				return value, moveErr
			}
			return value, nil
		})
	})
}

func newGroupWriteGuardFixture(t *testing.T) (*ent.Client, *GroupService, int, int, int, int) {
	t.Helper()
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:group_write_guard_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })

	// user.tenant_id 是指向 tenants 的必填外键，先建租户行再建用户。
	tenantA := client.Tenant.Create().SetName("gw A").SetCode("gw-a").
		SetDomain("gw-a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("gw B").SetCode("gw-b").
		SetDomain("gw-b.example.com").SetStatus("active").SaveX(ctx)
	userA := client.User.Create().
		SetUsername("gw-owner-a").
		SetEmail("gw-a@example.com").
		SetName("Owner A").
		SetPasswordHash("hash").
		SetRole("admin").
		SetActive(true).
		SetTenantID(tenantA.ID).
		SaveX(ctx)
	g := client.Group.Create().
		SetName("GW-运维组").
		SetDescription("原始描述").
		SetTenantID(tenantA.ID).
		SaveX(ctx)

	return client, NewGroupService(client), g.ID, userA.ID, tenantA.ID, tenantB.ID
}

// QA-0384：PUT /api/v1/groups/:id 的租户校验读与主键更新之间有窗口时，
// 裸 UpdateOneID 会改写已迁到他租的组（本租 200 + 他租数据被改）。
func TestUpdateGroupWriteCarriesTenantScope(t *testing.T) {
	client, svc, groupID, _, tenantA, tenantB := newGroupWriteGuardFixture(t)
	ctx := context.Background()
	takeover := &groupTenantTakeover{client: client, targetID: groupID, toTenant: tenantB}
	client.Intercept(takeover.Intercept())
	takeover.armed = true

	_, err := svc.UpdateGroup(ctx, groupID, &dto.UpdateGroupRequest{Description: "跨租写入"}, tenantA)
	require.True(t, takeover.fired, "拦截器必须恰好在被测读路径触发，否则本例是假绿")
	require.Error(t, err, "租户校验读之后行已迁走，主键裸更新必须失败而不是静默改写他租组")

	stored, err := client.Group.Get(ctx, groupID)
	require.NoError(t, err, "被跨租改写的组应仍在库")
	require.Equal(t, tenantB, stored.TenantID)
	require.Equal(t, "原始描述", stored.Description, "他租组的描述不得被本租请求改写")
}

// QA-0384：DELETE /api/v1/groups/:id 同类窗口——裸 DeleteOneID 会销毁已迁到他租的组。
func TestDeleteGroupWriteCarriesTenantScope(t *testing.T) {
	client, svc, groupID, _, tenantA, tenantB := newGroupWriteGuardFixture(t)
	ctx := context.Background()
	takeover := &groupTenantTakeover{client: client, targetID: groupID, toTenant: tenantB}
	client.Intercept(takeover.Intercept())
	takeover.armed = true

	err := svc.DeleteGroup(ctx, groupID, tenantA)
	require.True(t, takeover.fired, "拦截器必须恰好在被测读路径触发，否则本例是假绿")
	require.Error(t, err, "租户校验读之后行已迁走，主键裸删除必须失败而不是静默删他租组")

	stored, err := client.Group.Get(ctx, groupID)
	require.NoError(t, err, "被跨租删除的组应仍在库")
	require.Equal(t, tenantB, stored.TenantID)
}

// QA-0384：POST /api/v1/groups/:id/members 同类窗口——Exist 读校验后裸 UpdateOneID
// 会把本租用户挂进已迁到他租的组。
func TestAddUserToGroupWriteCarriesTenantScope(t *testing.T) {
	client, svc, groupID, userID, tenantA, tenantB := newGroupWriteGuardFixture(t)
	ctx := context.Background()
	takeover := &groupTenantTakeover{client: client, targetID: groupID, toTenant: tenantB}
	client.Intercept(takeover.Intercept())
	takeover.armed = true

	err := svc.AddUserToGroup(ctx, groupID, userID, tenantA)
	require.True(t, takeover.fired, "拦截器必须恰好在被测读路径触发，否则本例是假绿")
	require.Error(t, err, "租户校验读之后行已迁走，主键裸更新必须失败而不是往他租组挂成员")

	members, err := client.Group.Query().Where(group.IDEQ(groupID)).QueryMembers().All(ctx)
	require.NoError(t, err)
	require.Empty(t, members, "他租组的成员列表不得被本租请求改写")
}

// QA-0384：DELETE /api/v1/groups/:id/members 同类窗口——裸 UpdateOneID 会把
// 已迁到他租的组里的成员移除。
func TestRemoveUserFromGroupWriteCarriesTenantScope(t *testing.T) {
	client, svc, groupID, userID, tenantA, tenantB := newGroupWriteGuardFixture(t)
	ctx := context.Background()
	u, err := client.User.Get(ctx, userID)
	require.NoError(t, err)
	require.NoError(t, client.Group.UpdateOneID(groupID).AddMembers(u).Exec(ctx))

	takeover := &groupTenantTakeover{client: client, targetID: groupID, toTenant: tenantB}
	client.Intercept(takeover.Intercept())
	takeover.armed = true

	err = svc.RemoveUserFromGroup(ctx, groupID, userID, tenantA)
	require.True(t, takeover.fired, "拦截器必须恰好在被测读路径触发，否则本例是假绿")
	require.Error(t, err, "租户校验读之后行已迁走，主键裸更新必须失败而不是改动他租组成员")

	members, err := client.Group.Query().Where(group.IDEQ(groupID)).QueryMembers().All(ctx)
	require.NoError(t, err)
	require.Len(t, members, 1, "他租组既有成员不得被本租请求移除")
	require.Equal(t, userID, members[0].ID)
}

// 本租正控制：没有 TOCTOU 时，四条合法写路径仍必须真实生效（防止「一律拒绝」式伪修复）。
func TestGroupWritesSameTenantStillSucceed(t *testing.T) {
	client, svc, groupID, userID, tenantA, _ := newGroupWriteGuardFixture(t)
	ctx := context.Background()

	updated, err := svc.UpdateGroup(ctx, groupID, &dto.UpdateGroupRequest{Description: "新描述"}, tenantA)
	require.NoError(t, err)
	require.Equal(t, "新描述", updated.Description)

	require.NoError(t, svc.AddUserToGroup(ctx, groupID, userID, tenantA))
	members, err := client.Group.Query().Where(group.IDEQ(groupID)).QueryMembers().All(ctx)
	require.NoError(t, err)
	require.Len(t, members, 1)

	require.NoError(t, svc.RemoveUserFromGroup(ctx, groupID, userID, tenantA))
	members, err = client.Group.Query().Where(group.IDEQ(groupID)).QueryMembers().All(ctx)
	require.NoError(t, err)
	require.Empty(t, members)

	require.NoError(t, svc.DeleteGroup(ctx, groupID, tenantA))
	_, err = client.Group.Get(ctx, groupID)
	require.True(t, ent.IsNotFound(err), "本租删除应真实生效")
}
