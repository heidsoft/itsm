package service

import (
	"context"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/dto"
	"itsm-backend/ent/enttest"
)

// release 的关联变更/负责人引用必须同租户，防跨租户引用注入。
func TestCreateRelease_RejectsCrossTenantChangeReference(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, testDSN())
	defer client.Close()
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenant1, err := client.Tenant.Create().
		SetName("R1").SetCode("rel-r1").SetDomain("rel-r1.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	tenant2, err := client.Tenant.Create().
		SetName("R2").SetCode("rel-r2").SetDomain("rel-r2.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	actor, err := client.User.Create().
		SetUsername("rel-actor").SetEmail("rel-actor@test.com").SetName("发布人").
		SetPasswordHash("hash").SetRole("agent").SetActive(true).SetTenantID(tenant1.ID).
		Save(ctx)
	require.NoError(t, err)
	foreignOwner, err := client.User.Create().
		SetUsername("rel-other").SetEmail("rel-other@test.com").SetName("他租户负责人").
		SetPasswordHash("hash").SetRole("agent").SetActive(true).SetTenantID(tenant2.ID).
		Save(ctx)
	require.NoError(t, err)

	foreignChange, err := client.Change.Create().
		SetTitle("他租户变更").SetChangeNumber("CHG-REL-OTHER").SetStatus("draft").
		SetDescription("d").SetCreatedBy(foreignOwner.ID).SetTenantID(tenant2.ID).
		Save(ctx)
	require.NoError(t, err)

	svc := NewReleaseService(client, logger)

	foreignID := foreignChange.ID
	_, err = svc.CreateRelease(ctx, &dto.CreateReleaseRequest{
		Title:    "跨租户引用回归",
		Type:     "normal",
		ChangeID: &foreignID,
	}, actor.ID, tenant1.ID)
	require.ErrorContains(t, err, "关联变更不存在或不属于当前租户")

	count, err := client.Release.Query().Count(ctx)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestCreateRelease_RejectsCrossTenantOwnerReference(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, testDSN())
	defer client.Close()
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenant1, err := client.Tenant.Create().
		SetName("O1").SetCode("rel-o1").SetDomain("rel-o1.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	tenant2, err := client.Tenant.Create().
		SetName("O2").SetCode("rel-o2").SetDomain("rel-o2.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	actor, err := client.User.Create().
		SetUsername("own-actor").SetEmail("own-actor@test.com").SetName("发布人").
		SetPasswordHash("hash").SetRole("agent").SetActive(true).SetTenantID(tenant1.ID).
		Save(ctx)
	require.NoError(t, err)
	foreignUser, err := client.User.Create().
		SetUsername("own-other").SetEmail("own-other@test.com").SetName("他租户用户").
		SetPasswordHash("hash").SetRole("agent").SetActive(true).SetTenantID(tenant2.ID).
		Save(ctx)
	require.NoError(t, err)

	svc := NewReleaseService(client, logger)

	foreignID := foreignUser.ID
	_, err = svc.CreateRelease(ctx, &dto.CreateReleaseRequest{
		Title:   "跨租户负责人回归",
		Type:    "normal",
		OwnerID: &foreignID,
	}, actor.ID, tenant1.ID)
	require.ErrorContains(t, err, "负责人不存在或不属于当前租户")

	// 同租户负责人必须放行，证明谓词不是无差别拒绝。
	ownID := actor.ID
	rel, err := svc.CreateRelease(ctx, &dto.CreateReleaseRequest{
		Title:   "同租户负责人",
		Type:    "normal",
		OwnerID: &ownID,
	}, actor.ID, tenant1.ID)
	require.NoError(t, err)
	require.NotNil(t, rel)
}

// QA-0368：GetReleaseByID 的创建人/负责人姓名富化必须限定请求租户。
// created_by/owner_id 是指向 User 主键的裸整数字段（无租户约束），历史跨租
// 写入/主键复用可留下「tenant_id=A 但 created_by/owner_id=他租用户」的发布单；
// 同租读者读取时不得看到他租用户姓名/邮箱/登录名。
func TestGetReleaseByID_NoCrossTenantNameLeak(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, testDSN())
	defer client.Close()
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenantA, err := client.Tenant.Create().
		SetName("A").SetCode("rel-leak-a").SetDomain("rel-leak-a.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().
		SetName("B").SetCode("rel-leak-b").SetDomain("rel-leak-b.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	// 他租用户，带可判别身份标记。
	stranger, err := client.User.Create().
		SetUsername("rel-leak-stranger").SetEmail("rel-leak-b@example.com").SetName("LEAK-Stranger-B").
		SetPasswordHash("hash").SetRole("agent").SetActive(true).SetTenantID(tenantB.ID).
		Save(ctx)
	require.NoError(t, err)
	own, err := client.User.Create().
		SetUsername("rel-leak-own").SetEmail("rel-leak-a@example.com").SetName("OWN-Name-A").
		SetPasswordHash("hash").SetRole("agent").SetActive(true).SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)

	// 直接以裸 FK 落库，模拟历史跨租脏数据：发布单属租户 A，但创建人/负责人指向租户 B。
	dirtyRelease, err := client.Release.Create().
		SetReleaseNumber("REL-LEAK-DIRTY").SetTitle("跨租脏引用").SetType("minor").
		SetCreatedBy(stranger.ID).SetOwnerID(stranger.ID).SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)
	// 同租正控制：创建人/负责人均为租户 A 用户。
	cleanRelease, err := client.Release.Create().
		SetReleaseNumber("REL-LEAK-CLEAN").SetTitle("同租正常").SetType("minor").
		SetCreatedBy(own.ID).SetOwnerID(own.ID).SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)

	svc := NewReleaseService(client, logger)

	// 负例：他租身份不得泄漏。
	leaked, err := svc.GetReleaseByID(ctx, dirtyRelease.ID, tenantA.ID)
	require.NoError(t, err)
	require.NotNil(t, leaked)
	require.Empty(t, leaked.CreatedByName, "createdByName must not expose cross-tenant user name")
	if leaked.OwnerName != nil {
		require.Empty(t, *leaked.OwnerName, "ownerName must not expose cross-tenant user name")
	}

	// 正控制：同租身份仍须正常富化，证明谓词不是无差别拒绝。
	clean, err := svc.GetReleaseByID(ctx, cleanRelease.ID, tenantA.ID)
	require.NoError(t, err)
	require.NotNil(t, clean)
	require.Equal(t, "OWN-Name-A", clean.CreatedByName)
	require.NotNil(t, clean.OwnerName)
	require.Equal(t, "OWN-Name-A", *clean.OwnerName)
}
