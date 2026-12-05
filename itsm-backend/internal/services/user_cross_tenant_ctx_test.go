package service

import (
	"context"
	"testing"

	"itsm-backend/common/tenantctx"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 2026-12-05 多租户实测回归锁：super_admin 跨租户开户（req.TenantID ≠ 上下文租户）
// 此前被写路径租户守卫按「实体租户 ≠ 上下文租户」拦成 5001。修复后服务层对
// 跨租户创建注入审计型系统上下文（SystemContext），同租户路径不受影响。
func TestWithCrossTenantProvisioningCtx(t *testing.T) {
	base := tenantctx.WithTenantID(context.Background(), 1)

	cross := withCrossTenantProvisioningCtx(base, 2)
	require.True(t, tenantctx.IsSystemBypass(cross), "跨租户开户必须携带审计型系统上下文")

	same := withCrossTenantProvisioningCtx(base, 1)
	require.False(t, tenantctx.IsSystemBypass(same), "同租户创建不得引入系统绕过")

	noTenant := withCrossTenantProvisioningCtx(context.Background(), 2)
	assert.False(t, tenantctx.IsSystemBypass(noTenant),
		"无租户上下文（后台作业）不在此函数职责内，保持原样")
}
