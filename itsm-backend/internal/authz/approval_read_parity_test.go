package authz_test

import (
	"testing"

	"itsm-backend/internal/authz"

	"github.com/stretchr/testify/assert"
)

// 2026-12-05 工作流域实测回归锁（W1）：
// 审批链配置页菜单闸 approval:write、列表/统计接口闸 approval:read，
// 租户管理员只授 write 时会「菜单可见、页面 403」。
// write⇒read 必须由同义补齐派生出来，而不是靠逐个角色手写 read。
func TestApprovalWriteImpliesRead(t *testing.T) {
	codes := authz.BuiltinRolePermissionCodes()

	admin := codes["admin"]
	assert.Contains(t, admin, "approval:write", "前置基线：租户管理员持有 approval:write")
	assert.Contains(t, admin, "approval:read",
		"持有 approval:write 的角色必须派生 approval:read（审批链配置页列表/统计接口闸）")

	// 反向：没有 write 的角色不得因此获得 read。
	for role, roleCodes := range codes {
		hasWrite := false
		hasRead := false
		for _, c := range roleCodes {
			if c == "approval:write" {
				hasWrite = true
			}
			if c == "approval:read" {
				hasRead = true
			}
		}
		if !hasWrite {
			continue
		}
		assert.True(t, hasRead, "角色 %s 持 approval:write 却没有 approval:read", role)
	}
}
