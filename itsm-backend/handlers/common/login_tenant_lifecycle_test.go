package common

// V13.1 P0-B1 缺陷 C：登录入口必须校验租户生命周期状态（fail-closed）。
//
// 复现证据（真实 PG + HTTP，itsm-v13-mainline 栈，修复前）：
//   已删除租户的真实用户 POST /api/v1/auth/login 返回 200 并签发 token ——
//   凭证有效性与租户生命周期脱钩；业务 API 虽被 TenantMiddleware fail-closed（403/2003），
//   但挂载在 r 层、不经租户中间件的端点（如 /auth/me）对已删除租户会话仍返回 200。
//
// 本文件按「修复后行为」断言：非 active 租户的用户登录一律拒绝（ErrLoginTenantInactive）；
// active 租户登录不受影响（控制组）。沿 login_tenant_scope_test.go 先例走 service 层真库断言。

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLogin_RejectsUserOfNonActiveTenant 已删除/暂停/过期租户的用户登录必须拒绝。
func TestLogin_RejectsUserOfNonActiveTenant(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
	}{
		{name: "deleted", status: "deleted"},
		{name: "suspended", status: "suspended"},
		{name: "expired", status: "expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := openLoginDB(t)
			ctx := context.Background()
			tenant := newLoginTenant(t, client, ctx, "lc-"+tc.name)
			// 直接置非 active 状态（构造生命周期前置态）
			updated, err := client.Tenant.UpdateOneID(tenant.ID).SetStatus(tc.status).Save(ctx)
			require.NoError(t, err)
			require.Equal(t, tc.status, updated.Status)
			user := newLoginUser(t, client, ctx, tenant.ID, "admin", "pw-"+tc.name)

			svc := loginService(client)
			res, err := svc.Login(ctx, user.Username, "pw-"+tc.name, 0, "")

			require.Nil(t, res, "非 active 租户的用户登录不得签发 token")
			require.Error(t, err, "非 active 租户（%s）的用户登录必须失败", tc.status)
			assert.True(t, errors.Is(err, ErrLoginTenantInactive),
				"必须以 ErrLoginTenantInactive 哨兵返回（handler 据此给 403），实际 err=%v", err)
		})
	}
}

// 控制组：active 租户用户登录不受状态机误伤。
func TestLogin_ActiveTenantUserStillSucceeds(t *testing.T) {
	client := openLoginDB(t)
	ctx := context.Background()
	tenant := newLoginTenant(t, client, ctx, "lc-active-ok")
	user := newLoginUser(t, client, ctx, tenant.ID, "admin", "pw-active")

	svc := loginService(client)
	res, err := svc.Login(ctx, user.Username, "pw-active", 0, "")

	require.NoError(t, err, "active 租户用户登录必须成功，不得被生命周期校验误伤")
	require.NotNil(t, res)
	assert.NotEmpty(t, res.AccessToken)
}
