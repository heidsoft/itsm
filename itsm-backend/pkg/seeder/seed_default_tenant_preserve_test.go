package seeder

import (
	"testing"

	"itsm-backend/ent/tenant"
	"itsm-backend/pkg/tenantmode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSeedDefaultTenantPreservesOperatorConfig 锁定"初始化不得覆盖客户配置"。
//
// 根因：seedDefaultTenant 在 default 租户已存在时无条件 SetName/SetDomain/
// SetStatus/SetType/SetBillingEnabled。运维通过 PUT /api/v1/tenants/:id
// （dto.UpdateTenantRequest 明确允许改 name/domain/type/status/billingEnabled）
// 调整平台租户后，下一次进程启动或组件初始化重放会把这些字段静默改回基线，
// 造成域名、租户类型、计费开关等配置丢失（违反 §13「禁止初始化脚本无条件覆盖客户配置」）。
//
// 预期语义：
//   - 运维可改字段（name/domain/type/billingEnabled）一旦被改，重放必须保留；
//   - status 例外：系统默认租户不允许锁定（handler.blockIfLockingSystemTenant），
//     保持 active 是自愈语义，不是覆盖客户配置，予以保留；
//   - 全新初始化仍必须写入完整基线值。
func TestSeedDefaultTenantPreservesOperatorConfig(t *testing.T) {
	seeder, ctx := newTestSeeder(t, tenantmode.DeploymentModePrivate)

	// 首次初始化：写入基线。
	root := seeder.seedDefaultTenant(ctx)
	require.NotNil(t, root)
	require.Equal(t, "Default Tenant", root.Name)
	require.Equal(t, "localhost", root.Domain)
	require.Equal(t, tenantmode.TenantTypeInternal, string(root.Type))

	// 模拟运维通过租户管理 API 修改平台租户的可配置字段。
	customDomain := "itsm.customer.example.com"
	updated, err := seeder.client.Tenant.UpdateOneID(root.ID).
		SetName("生产平台租户（运维改名）").
		SetDomain(customDomain).
		SetType(tenant.Type(tenantmode.TenantTypeMSPProvider)).
		SetBillingEnabled(false).
		SetCurrency("USD").
		Save(ctx)
	require.NoError(t, err)

	// 再次初始化（重启/组件重放）：不得覆盖运维配置。
	replayed := seeder.seedDefaultTenant(ctx)
	require.NotNil(t, replayed)
	require.Equal(t, root.ID, replayed.ID, "重放不得新建 default 租户")

	assert.Equal(t, "生产平台租户（运维改名）", replayed.Name, "name 被初始化覆盖")
	assert.Equal(t, customDomain, replayed.Domain, "domain 被初始化覆盖")
	assert.Equal(t, tenantmode.TenantTypeMSPProvider, string(replayed.Type), "type 被初始化覆盖")
	assert.False(t, replayed.BillingEnabled, "billingEnabled 被初始化覆盖")
	assert.Equal(t, "USD", replayed.Currency, "未被 seedDefaultTenant 托管的字段不应被触碰")

	// status 例外：系统默认租户保持 active 自愈。
	assert.Equal(t, "active", replayed.Status, "系统租户 status 应保持自愈为 active")

	// 数据库真实落库值也须一致（不只看返回值）。
	persisted, err := seeder.client.Tenant.Get(ctx, root.ID)
	require.NoError(t, err)
	assert.Equal(t, "生产平台租户（运维改名）", persisted.Name)
	assert.Equal(t, customDomain, persisted.Domain)
	assert.Equal(t, tenantmode.TenantTypeMSPProvider, string(persisted.Type))
	assert.False(t, persisted.BillingEnabled)

	// 已更新对象保持可辨识（防止有人用"跳过更新"实现时误改了 defaulT 标识）。
	assert.Equal(t, "default", persisted.Code)
	require.NotNil(t, updated)
}

// TestSeedDefaultTenantStillSeedsBaselineOnFreshDB 反向保护：新库首次初始化仍写入完整基线，
// 防止"为保护配置而整个跳过写入"的假修复把全新安装搞坏。
func TestSeedDefaultTenantStillSeedsBaselineOnFreshDB(t *testing.T) {
	seeder, ctx := newTestSeeder(t, tenantmode.DeploymentModeSaaSMSP)

	root := seeder.seedDefaultTenant(ctx)
	require.NotNil(t, root)
	assert.Equal(t, "MSP Provider Tenant", root.Name)
	assert.Equal(t, tenantmode.TenantTypeMSPProvider, string(root.Type))
	assert.Equal(t, "localhost", root.Domain)
	assert.Equal(t, "active", root.Status)
	assert.True(t, root.BillingEnabled)
	assert.Equal(t, "CNY", root.Currency)
	assert.Equal(t, "enterprise", root.ServiceTier)
}
