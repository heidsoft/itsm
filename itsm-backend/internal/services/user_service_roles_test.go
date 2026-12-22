package service

import (
	"context"
	"path/filepath"
	"testing"

	"itsm-backend/dto"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// TestUserService_SyncUserRoles 验证 M2M 角色边写入：整体替换语义 + 跨租户角色拒绝。
// 只写 users.role 枚举而不写 user_roles 边时，按 M2M 解析角色的链路
// （抄送、审批人解析）收不到人。
func TestUserService_SyncUserRoles(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "user_roles_sync.db") + "?_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	defer client.Close()
	ctx := context.Background()
	svc := NewUserService(client, zaptest.NewLogger(t).Sugar())

	tenantA, err := client.Tenant.Create().SetName("A").SetCode("A-URS").SetDomain("a.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().SetName("B").SetCode("B-URS").SetDomain("b.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	r1, err := client.Role.Create().SetCode("manager").SetName("经理").SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)
	r2, err := client.Role.Create().SetCode("it_admin").SetName("IT管理").SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)
	rForeign, err := client.Role.Create().SetCode("agent").SetName("坐席B").SetTenantID(tenantB.ID).Save(ctx)
	require.NoError(t, err)

	u, err := client.User.Create().
		SetUsername("urs-user").
		SetEmail("urs@test.com").
		SetName("URS").
		SetPasswordHash("hash").
		SetRole("end_user").
		SetActive(true).
		SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)

	roleIDsOf := func(t *testing.T) []int {
		t.Helper()
		roles, err := client.User.QueryRoles(u).All(ctx)
		require.NoError(t, err)
		ids := make([]int, 0, len(roles))
		for _, r := range roles {
			ids = append(ids, r.ID)
		}
		return ids
	}

	t.Run("写入多角色", func(t *testing.T) {
		require.NoError(t, svc.SyncUserRoles(ctx, u.ID, tenantA.ID, []int{r1.ID, r2.ID}))
		assert.ElementsMatch(t, []int{r1.ID, r2.ID}, roleIDsOf(t))
	})

	t.Run("整体替换", func(t *testing.T) {
		require.NoError(t, svc.SyncUserRoles(ctx, u.ID, tenantA.ID, []int{r2.ID}))
		assert.ElementsMatch(t, []int{r2.ID}, roleIDsOf(t), "重复同步应替换而非累积")
	})

	t.Run("清空", func(t *testing.T) {
		require.NoError(t, svc.SyncUserRoles(ctx, u.ID, tenantA.ID, []int{}))
		assert.Empty(t, roleIDsOf(t))
	})

	t.Run("跨租户角色拒绝", func(t *testing.T) {
		err := svc.SyncUserRoles(ctx, u.ID, tenantA.ID, []int{rForeign.ID})
		require.Error(t, err, "挂他租户角色必须被拒绝（防提权）")
		assert.Empty(t, roleIDsOf(t), "拒绝后不得留下半写状态")
	})
}

// TestUserService_CreateUser_SyncsPrimaryRoleToM2M 验证创建用户时主角色同步到 user_roles 边。
func TestUserService_CreateUser_SyncsPrimaryRoleToM2M(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "user_create_roles.db") + "?_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	defer client.Close()
	ctx := context.Background()
	svc := NewUserService(client, zaptest.NewLogger(t).Sugar())

	tenantA, err := client.Tenant.Create().SetName("A").SetCode("A-UCR").SetDomain("a.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	_, err = client.Role.Create().SetCode("manager").SetName("经理").SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)

	req := &dto.CreateUserRequest{
		Username: "ucr-user",
		Email:    "ucr@test.com",
		Name:     "UCR",
		Password: "Abcdefgh!23456",
		Role:     "manager",
	}
	_, err = svc.CreateUser(ctx, req, tenantA.ID)
	require.NoError(t, err)

	u, err := client.User.Query().Where(user.UsernameEQ("ucr-user")).Only(ctx)
	require.NoError(t, err)
	roles, err := client.User.QueryRoles(u).All(ctx)
	require.NoError(t, err)
	require.Len(t, roles, 1, "主角色应同步写入 user_roles 边")
	assert.Equal(t, "manager", roles[0].Code)
}

// TestUserService_ListUsersDoesNotLeakForeignTenantRoles 回归 QA-0387（读面富化第 16 例）：
// user_roles 是不带租户约束的 M2M 裸边，写路径 SyncUserRoles 会拒绝跨租角色，
// 但历史迁移/直接 SQL/并发仍可留下「本租用户挂他租角色」的脏边（与 QA-0380/0382 同族）。
// ListUsers 的 WithRoles 必须叠加租户谓词：只回显本租角色 ID/Name，查不到留空 fail-closed。
func TestUserService_ListUsersDoesNotLeakForeignTenantRoles(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "user_roles_readface.db") + "?_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	defer client.Close()
	ctx := context.Background()
	svc := NewUserService(client, zaptest.NewLogger(t).Sugar())

	tenantA, err := client.Tenant.Create().SetName("A").SetCode("A-R154").SetDomain("a-r154.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().SetName("B").SetCode("B-R154").SetDomain("b-r154.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	localRole, err := client.Role.Create().SetCode("local_ops").SetName("本租运维").SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)
	foreignRole, err := client.Role.Create().SetCode("foreign_admin").SetName("他租角色-LEAK").SetTenantID(tenantB.ID).Save(ctx)
	require.NoError(t, err)

	u, err := client.User.Create().
		SetUsername("r154-readface").
		SetEmail("r154@a.test").
		SetName("R154").
		SetPasswordHash("hash").
		SetRole("end_user").
		SetActive(true).
		SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)

	// 模拟历史脏边：Ent 的 M2M 边本身不带租户约束。
	_, err = client.User.UpdateOneID(u.ID).AddRoleIDs(localRole.ID, foreignRole.ID).Save(ctx)
	require.NoError(t, err)

	resp, err := svc.ListUsers(ctx, &dto.ListUsersRequest{Page: 1, PageSize: 20}, tenantA.ID)
	require.NoError(t, err)
	require.Len(t, resp.Items, 1)
	item := resp.Items[0]
	assert.Equal(t, []int{localRole.ID}, item.RoleIDs, "列表读面不得回显他租角色 ID")
	assert.NotContains(t, item.RoleNames, "他租角色-LEAK", "列表读面不得回显他租角色名")
	assert.Contains(t, item.RoleNames, "本租运维", "本租正控制必须照常回显")
}
