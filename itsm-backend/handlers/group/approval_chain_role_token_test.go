package group

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestApprovalChainRoleReferencesGroup 锁定守卫与运行时 resolveChainApprovers 的解析口径一致。
//
// 运行时（internal/services/approval_chain_evaluation.go:resolveChainApprovers）对
// chain[].role 的处理：按首个冒号拆 type/value，type=="group" 才把 value 交给
// GroupResolver.ExpandGroupsToUsers；后者按 splitCSV（逗号分隔 + TrimSpace + 丢空项）
// 拆成组名列表再 group.NameIn 精确查组。
//
// 旧守卫用 st.Role == "group:"+groupName 精确相等，只能识别无空格的单组写法；
// 带空格或 CSV 多组的写法运行时真实解析到组、守卫却漏报 → 改名/删组后审批人静默变空。
func TestApprovalChainRoleReferencesGroup(t *testing.T) {
	const groupName = "approvers-l1"

	cases := []struct {
		name string
		role string
		want bool
	}{
		// —— 必须识别：运行时会解析到本组 ——
		{"单组无空格", "group:approvers-l1", true},
		{"value 前导空格", "group: approvers-l1", true},
		{"value 尾随空格", "group:approvers-l1 ", true},
		{"value 两侧空格", "group:  approvers-l1  ", true},
		{"CSV 多组首位", "group:approvers-l1,approvers-l2", true},
		{"CSV 多组次位", "group:approvers-l2,approvers-l1", true},
		{"CSV 多组带空格", "group: approvers-l2 , approvers-l1 , security", true},
		{"重复组名", "group:approvers-l1,approvers-l1", true},

		// —— 必须不识别：运行时不解析到本组 ——
		{"纯角色名", "approvers-l1", false},
		{"role 前缀", "role:approvers-l1", false},
		{"组名前缀子串不误报", "group:approvers-l1x", false},
		{"组名后缀子串不误报", "group:xapprovers-l1", false},
		{"其他组名", "group:approvers-l2", false},
		{"空 value", "group:", false},
		{"value 全空格", "group:   ", false},
		{"前缀大小写不同", "Group:approvers-l1", false},
		{"空 role", "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, approvalChainRoleReferencesGroup(tc.role, groupName),
				"role=%q groupName=%q", tc.role, groupName)
		})
	}
}

// TestApprovalChainRoleReferencesGroup_空组名 防止空 groupName 被"group:"前缀误命中。
func TestApprovalChainRoleReferencesGroup_空组名(t *testing.T) {
	assert.False(t, approvalChainRoleReferencesGroup("group:", ""))
	assert.False(t, approvalChainRoleReferencesGroup("group:whatever", ""))
}
