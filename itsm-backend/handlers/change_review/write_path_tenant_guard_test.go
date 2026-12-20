package change_review_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	baseent "entgo.io/ent"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	cr "itsm-backend/handlers/change_review"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// tenantTakeover 在第一次 ChangeReviewMemberQuery 成功返回后，把目标成员行搬到他租，
// 精确模拟「租户校验读」与「主键写」之间的 TOCTOU 窗口。
//
// 夹具在挂载拦截器之前全部建好；拦截器只在被测调用期间工作，且只触发一次。
// 它不修改产品代码、不复制业务逻辑，只改变 DB 在两步之间的事实，
// 从而让「读校验是唯一防线」的写法在测试里确定性地暴露出来。
type tenantTakeover struct {
	client   *ent.Client
	armed    bool
	fired    bool
	targetID int
	toTenant int
}

func (i *tenantTakeover) Intercept() baseent.Interceptor {
	return baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			value, err := next.Query(ctx, q)
			if err != nil || !i.armed || i.fired {
				return value, err
			}
			if _, ok := q.(*ent.ChangeReviewMemberQuery); !ok {
				return value, err
			}
			rows, ok := value.([]*ent.ChangeReviewMember)
			if !ok || len(rows) == 0 {
				return value, err
			}
			i.fired = true
			_, moveErr := i.client.ChangeReviewMember.UpdateOneID(i.targetID).
				SetTenantID(i.toTenant).Save(ctx)
			if moveErr != nil {
				return value, moveErr
			}
			return value, nil
		})
	})
}

func newWriteGuardFixture(t *testing.T) (*ent.Client, *cr.ChangeReviewService, int, int, int) {
	t.Helper()
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:cr_write_guard_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })

	tenantA := client.Tenant.Create().SetName("write A").SetCode("wr-a").
		SetDomain("wr-a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("write B").SetCode("wr-b").
		SetDomain("wr-b.example.com").SetStatus("active").SaveX(ctx)
	userA := client.User.Create().SetUsername("wr-a-owner").SetEmail("wr-a@example.com").
		SetName("Owner A").SetPasswordHash("hash").SetRole("super_admin").
		SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	member := client.ChangeReviewMember.Create().
		SetUserID(userA.ID).SetType("REVIEW").SetRole("member").
		SetIsActive(true).SetTenantID(tenantA.ID).SaveX(ctx)

	logger := zaptest.NewLogger(t).Sugar()
	return client, cr.NewChangeReviewService(client, logger), member.ID, tenantA.ID, tenantB.ID
}

// QA-0376：DELETE /api/v1/change-review/members/:id 的租户校验读与主键删除之间有窗口时，
// 裸 DeleteOneID 会跨租删掉已迁到他租的行（HTTP 200 + 他租数据被销毁）。
func TestRemoveMemberWriteCarriesTenantScope(t *testing.T) {
	client, svc, memberID, tenantA, tenantB := newWriteGuardFixture(t)
	ctx := context.Background()
	takeover := &tenantTakeover{client: client, targetID: memberID, toTenant: tenantB}
	client.Intercept(takeover.Intercept())
	takeover.armed = true

	err := svc.RemoveMember(ctx, memberID, tenantA)
	require.Error(t, err, "租户校验读之后行已迁走，主键裸删除必须失败而不是静默删他租行")
	require.True(t, takeover.fired, "拦截器必须恰好在被测读路径触发，否则本例是假绿")

	// 他租行必须仍然存在：这是「外部事实」，不是仅看返回码。
	stored, err := client.ChangeReviewMember.Get(ctx, memberID)
	require.NoError(t, err, "被跨租删除的行应仍在库")
	require.Equal(t, tenantB, stored.TenantID)
}

// QA-0376：PUT /api/v1/change-review/members/:id 同类窗口——主键裸更新会改写他租行。
func TestUpdateMemberWriteCarriesTenantScope(t *testing.T) {
	client, svc, memberID, tenantA, tenantB := newWriteGuardFixture(t)
	ctx := context.Background()
	takeover := &tenantTakeover{client: client, targetID: memberID, toTenant: tenantB}
	client.Intercept(takeover.Intercept())
	takeover.armed = true

	_, err := svc.UpdateMember(ctx, memberID, tenantA, "chair", false)
	require.Error(t, err, "租户校验读之后行已迁走，主键裸更新必须失败而不是静默写他租行")
	require.True(t, takeover.fired, "拦截器必须恰好在被测读路径触发，否则本例是假绿")

	stored, err := client.ChangeReviewMember.Get(ctx, memberID)
	require.NoError(t, err)
	require.Equal(t, tenantB, stored.TenantID, "行归属不得被本租请求改写")
	require.Equal(t, "member", stored.Role, "他租行的角色不得被本租请求改写")
	require.True(t, stored.IsActive, "他租行的激活状态不得被本租请求改写")
}

// 本租正控制：没有 TOCTOU 时，合法写仍必须成功（防止「一律拒绝」式伪修复）。
func TestWriteGuardSameTenantStillSucceeds(t *testing.T) {
	client, svc, memberID, tenantA, _ := newWriteGuardFixture(t)
	ctx := context.Background()

	updated, err := svc.UpdateMember(ctx, memberID, tenantA, "chair", true)
	require.NoError(t, err)
	require.Equal(t, "chair", updated.Role)

	require.NoError(t, svc.RemoveMember(ctx, memberID, tenantA))
	_, err = client.ChangeReviewMember.Get(ctx, memberID)
	require.True(t, ent.IsNotFound(err), "本租删除应真实生效")
}
