package role

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestIsUserAdministrator 锁定「最后管理员保护」的权威口径。
//
// 口径与 internal/authz.BuiltinRolePermissionCodes 一致：只有能创建/恢复管理员的
// 角色才算数。刻意与 IsAdminLike（数据视野口径）不同：manager/audit_admin 在数据
// 视野里是「管理类」，但对用户只有只读，不能在租户失去管理员后自助恢复。
func TestIsUserAdministrator(t *testing.T) {
	for _, code := range []string{SuperAdmin, SysAdmin, Admin} {
		require.True(t, IsUserAdministrator(code), "%s 持有用户管理权", code)
	}
	for _, code := range []string{
		SecurityAdmin, AuditAdmin, ITAdmin, Manager, Agent, Technician, EndUser,
		ChangeManager, CmdbAdmin, ServiceCatalogAdmin,
		MspViewer, MspTech, MspSpecialist, MspManager, MspAdmin,
		"", "unknown", "security",
	} {
		require.False(t, IsUserAdministrator(code), "%s 不具备用户管理权，不得凑管理员计数", code)
	}

	// 与权限映射的交叉校验：admin 条目必须真的有 user:write，security/audit 必须没有。
	// 这里只断言常量集合本身，避免 domain 反向依赖 internal/authz 形成环。
	require.NotEqual(t, IsUserAdministrator(Manager), IsAdminLike(Manager),
		"manager 在数据视野算管理类，但不属于用户管理口径")
	require.NotEqual(t, IsUserAdministrator(AuditAdmin), IsAdminLike(AuditAdmin),
		"audit_admin 在数据视野算管理类，但只有 user:read")
}
