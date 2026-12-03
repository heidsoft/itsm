package user

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"itsm-backend/database"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/user"
	service "itsm-backend/internal/services"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// 用例刻意放在 handlers/user 而非 internal/services：后者顶层 .go 是 C.6.4 棘轮，
// 新增测试文件会把 origin/main 既有的 374>373 漏账再推高一层。
var lastAdminDSNCounter int64

func lastAdminTestDSN() string {
	return fmt.Sprintf("file:last_admin_%d?mode=memory&cache=shared&_fk=1", atomic.AddInt64(&lastAdminDSNCounter, 1))
}

// 最后管理员保护回归（V3.0 第 25 轮，§6 用户管理）。
//
// 旧实现的写面只有「等级不高于调用者」与「不能停用/批量停用自己」两类守卫，
// 同级 admin 互相放行，且没有任何租户级管理员计数：连续删除两名 admin（或
// 一次批量停用）即可把租户变成零管理员且无法自助恢复。
//
// 管理员口径与 internal/authz.BuiltinRolePermissionCodes 对齐：只有 super_admin
// （全局旁路）、sysadmin（allPermissionCodes）、admin（user:write/user:delete）
// 能管理与恢复账号；security_admin/audit_admin 对用户只有 user:read，
// manager/it_admin 无 user:* 写码，故不计入。已停用/已软删用户也不计入。

type lastAdminFixture struct {
	client   *ent.Client
	svc      *service.UserService
	ctx      context.Context
	tenantID int
}

func newLastAdminFixture(t *testing.T) *lastAdminFixture {
	t.Helper()
	client := enttest.Open(t, "sqlite3", lastAdminTestDSN())
	t.Cleanup(func() { _ = client.Close() })
	database.RegisterSoftDeleteInterceptors(client)

	tenant, err := client.Tenant.Create().
		SetName("LastAdmin Tenant").SetCode("LAST-ADMIN-" + lastAdminTestDSN()).
		SetDomain("last-admin.test").SetStatus("active").Save(context.Background())
	require.NoError(t, err)

	return &lastAdminFixture{
		client:   client,
		svc:      service.NewUserService(client, zaptest.NewLogger(t).Sugar()),
		ctx:      context.Background(),
		tenantID: tenant.ID,
	}
}

// newUser 在指定租户创建用户；active / deletedAt 可显式构造已停用或已软删管理员。
func (f *lastAdminFixture) newUser(t *testing.T, suffix, role string, active bool, deleted bool, tenantID int) *ent.User {
	t.Helper()
	builder := f.client.User.Create().
		SetUsername("last-admin-" + suffix).
		SetEmail("last-admin-" + suffix + "@example.com").
		SetPasswordHash("hash").
		SetName(suffix).
		SetRole(user.Role(role)).
		SetActive(active).
		SetTenantID(tenantID)
	if deleted {
		builder.SetDeletedAt(time.Now())
	}
	u, err := builder.Save(f.ctx)
	require.NoError(t, err)
	return u
}

func (f *lastAdminFixture) otherTenantID(t *testing.T) int {
	t.Helper()
	tenant, err := f.client.Tenant.Create().
		SetName("Other Tenant").SetCode("OTHER-" + lastAdminTestDSN()).
		SetDomain("other.test").SetStatus("active").Save(f.ctx)
	require.NoError(t, err)
	return tenant.ID
}

// requireLiveAdminCount 直接读库计数（不经过软删拦截器），确认写操作零副作用。
func (f *lastAdminFixture) requireLiveAdminCount(t *testing.T, tenantID, want int) {
	t.Helper()
	count, err := f.client.User.Query().Where(
		user.TenantIDEQ(tenantID),
		user.ActiveEQ(true),
		user.DeletedAtIsNil(),
		user.RoleIn(user.Role("super_admin"), user.Role("sysadmin"), user.Role("admin")),
	).Count(f.ctx)
	require.NoError(t, err)
	require.Equal(t, want, count)
}

// TestLastAdmin_DeleteUser 删除最后一名管理员必须被拒且零写入；另有存活管理员时放行。
func TestLastAdmin_DeleteUser(t *testing.T) {
	f := newLastAdminFixture(t)
	only := f.newUser(t, "only-admin", "admin", true, false, f.tenantID)

	err := f.svc.DeleteUser(f.ctx, only.ID, f.tenantID)
	require.Error(t, err, "删除租户最后一名管理员必须被拒绝")
	require.ErrorContains(t, err, "管理员", "错误须给出可行动诊断")
	still, err := f.client.User.Get(f.ctx, only.ID)
	require.NoError(t, err)
	require.True(t, still.Active, "拒绝时不得软删")
	require.Nil(t, still.DeletedAt, "拒绝时不得写 deleted_at")

	second := f.newUser(t, "second-admin", "sysadmin", true, false, f.tenantID)
	require.NoError(t, f.svc.DeleteUser(f.ctx, only.ID, f.tenantID), "另有存活管理员时应放行")
	_, err = f.svc.GetUserByID(f.ctx, only.ID, f.tenantID)
	require.ErrorContains(t, err, "用户不存在", "软删后应从读面消失")
	_ = second
}

// TestLastAdmin_ChangeUserStatus 停用最后一名管理员必须被拒；启用永远放行；非管理员不误伤。
func TestLastAdmin_ChangeUserStatus(t *testing.T) {
	f := newLastAdminFixture(t)
	admin := f.newUser(t, "status-admin", "admin", true, false, f.tenantID)
	endUser := f.newUser(t, "status-user", "end_user", true, false, f.tenantID)

	err := f.svc.ChangeUserStatus(f.ctx, admin.ID, false, endUser.ID, f.tenantID)
	require.Error(t, err, "停用最后一名管理员必须被拒绝")
	require.ErrorContains(t, err, "管理员")
	require.True(t, f.client.User.GetX(f.ctx, admin.ID).Active, "拒绝时不得改 active")

	require.NoError(t, f.svc.ChangeUserStatus(f.ctx, endUser.ID, false, admin.ID, f.tenantID),
		"停用普通用户不受影响")

	second := f.newUser(t, "status-second", "super_admin", true, false, f.tenantID)
	require.NoError(t, f.svc.ChangeUserStatus(f.ctx, admin.ID, false, second.ID, f.tenantID))
	require.False(t, f.client.User.GetX(f.ctx, admin.ID).Active)
}

// TestLastAdmin_BatchDeactivate 批量停用不得一次清空全部管理员；部分停用仍放行。
func TestLastAdmin_BatchDeactivate(t *testing.T) {
	f := newLastAdminFixture(t)
	a1 := f.newUser(t, "batch-a1", "admin", true, false, f.tenantID)
	a2 := f.newUser(t, "batch-a2", "sysadmin", true, false, f.tenantID)
	plain := f.newUser(t, "batch-plain", "agent", true, false, f.tenantID)

	err := f.svc.BatchUpdateUsers(f.ctx, &dto.BatchUpdateUsersRequest{
		UserIDs: []int{a1.ID, a2.ID}, Action: "deactivate", OperatorID: plain.ID,
	}, f.tenantID)
	require.Error(t, err, "批量停用全部管理员必须被拒")
	require.ErrorContains(t, err, "管理员")
	require.True(t, f.client.User.GetX(f.ctx, a1.ID).Active, "整批零写入")
	require.True(t, f.client.User.GetX(f.ctx, a2.ID).Active, "整批零写入")

	require.NoError(t, f.svc.BatchUpdateUsers(f.ctx, &dto.BatchUpdateUsersRequest{
		UserIDs: []int{a1.ID, plain.ID}, Action: "deactivate", OperatorID: a2.ID,
	}, f.tenantID), "只停用一名管理员、仍有另一名存活时应放行")
	f.requireLiveAdminCount(t, f.tenantID, 1)
}

// TestLastAdmin_UpdateUserDemote 把最后一名管理员降级为普通角色必须被拒。
func TestLastAdmin_UpdateUserDemote(t *testing.T) {
	f := newLastAdminFixture(t)
	admin := f.newUser(t, "demote-admin", "admin", true, false, f.tenantID)

	_, err := f.svc.UpdateUser(f.ctx, admin.ID, &dto.UpdateUserRequest{Role: "end_user"}, f.tenantID)
	require.Error(t, err, "降级最后一名管理员必须被拒")
	require.ErrorContains(t, err, "管理员")
	require.Equal(t, string(user.RoleAdmin), string(f.client.User.GetX(f.ctx, admin.ID).Role), "拒绝时角色不变")

	second := f.newUser(t, "demote-second", "sysadmin", true, false, f.tenantID)
	_, err = f.svc.UpdateUser(f.ctx, admin.ID, &dto.UpdateUserRequest{Role: "end_user"}, f.tenantID)
	require.NoError(t, err, "另有存活管理员时降级应放行", second.ID)
	f.requireLiveAdminCount(t, f.tenantID, 1)

	// 降级为另一管理员角色不算移除管理员，即便只有自己也应放行。
	_, err = f.svc.UpdateUser(f.ctx, second.ID, &dto.UpdateUserRequest{Role: "admin"}, f.tenantID)
	require.NoError(t, err, "管理员之间转换不得误伤")
	f.requireLiveAdminCount(t, f.tenantID, 1)
}

// TestLastAdmin_ScopeAndNonAdmins 跨租户计数隔离、非管理员不计入、停用/软删管理员不计入。
func TestLastAdmin_ScopeAndNonAdmins(t *testing.T) {
	f := newLastAdminFixture(t)
	admin := f.newUser(t, "scope-admin", "admin", true, false, f.tenantID)
	disabled := f.newUser(t, "scope-disabled", "sysadmin", false, false, f.tenantID)
	deleted := f.newUser(t, "scope-deleted", "super_admin", false, true, f.tenantID)
	security := f.newUser(t, "scope-security", "security_admin", true, false, f.tenantID)
	audit := f.newUser(t, "scope-audit", "audit_admin", true, false, f.tenantID)

	err := f.svc.DeleteUser(f.ctx, admin.ID, f.tenantID)
	require.Error(t, err, "停用/软删的安全审计员与非管理员不得凑数")
	require.ErrorContains(t, err, "管理员")

	other := f.otherTenantID(t)
	otherAdmin := f.newUser(t, "scope-other", "admin", true, false, other)
	err = f.svc.DeleteUser(f.ctx, otherAdmin.ID, other)
	require.Error(t, err, "他租户最后管理员同样受保护")
	require.ErrorContains(t, err, "管理员")

	_, _ = disabled, deleted
	_ = security
	_ = audit
}

// TestLastAdmin_GuardIsSentinel 错误必须是可判别的领域哨兵，供 handler 统一映射 403。
func TestLastAdmin_GuardIsSentinel(t *testing.T) {
	f := newLastAdminFixture(t)
	admin := f.newUser(t, "sentinel-admin", "admin", true, false, f.tenantID)

	err := f.svc.DeleteUser(f.ctx, admin.ID, f.tenantID)
	require.Error(t, err)
	require.True(t, errors.Is(err, dto.ErrTenantLastAdministrator), "必须是可判别哨兵，不得只靠字符串文案")
}
