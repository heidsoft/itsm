package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"itsm-backend/ent/schema"
	"itsm-backend/ent/user"
)

// 本文件锁「role: 前缀与纯角色名在运行时的角色解析口径 = M2M ∪ 主角色」。
//
// 真实缺陷（V3.0 第 22 轮，探针实测）：usersByRole 只查 user.RoleEQ 主角色枚举，
// 而 Tier 2 实践角色（change_manager 等）/ Tier 3 MSP 角色只能通过 user_roles
// M2M 边授予，不进 users.role 枚举 → role:<code> 运行时恒 0 审批人，
// 与同引擎 group:<name> 角色回退（resolveRoleUsers，M2M ∪ 主角色）口径分裂。
// 管理员在审批链 UI 角色下拉选中实践角色保存后，链生效该层必走 fallback。
//
// 判定直接调运行时 resolveChainApprovers（同包生产函数，非手抄副本），
// 断言落在「解析出 M2M-only 用户」，确保不是守卫侧的自说自话。

//  1. role:<Tier2 code> + M2M-only 用户（主角色 technician）→ 运行时解析出该用户。
//     旧代码（仅 RoleEQ）此处解析 0 人，本用例先红后绿。
func TestResolveChainApprovers_RolePrefixM2MOnlyUserResolved(t *testing.T) {
	client, _, ctx := setupApprovalChainTest(t)
	defer client.Close()
	tenant, err := createApprovalChainTestTenant(ctx, client, "role-m2m-l1")
	require.NoError(t, err)

	role := readinessRole(t, ctx, client, tenant.ID, "change_manager")
	member := readinessUser(t, ctx, client, tenant.ID, "role-m2m-user")
	_, err = client.User.UpdateOneID(member.ID).AddRoleIDs(role.ID).Save(ctx)
	require.NoError(t, err)
	_, err = client.User.UpdateOneID(member.ID).SetRole(user.RoleTechnician).Save(ctx)
	require.NoError(t, err)

	step := schema.ApprovalChainStep{Level: 1, Role: "role:change_manager", Name: "审批人", IsRequired: true}
	evalCtx := ApprovalEvalContext{TenantID: tenant.ID, RequesterID: member.ID}

	ids, _, err := resolveChainApprovers(ctx, client, nil, step, evalCtx)

	require.NoError(t, err)
	assert.Equal(t, []int{member.ID}, ids,
		"role: 前缀必须与 group: 角色回退同口径（M2M ∪ 主角色），否则 Tier2 实践角色恒 0 人")
}

// 2. 纯角色名（default 分支）+ M2M-only 用户 → 同一 usersByRole 修复自动受益。
func TestResolveChainApprovers_BareRoleNameM2MOnlyUserResolved(t *testing.T) {
	client, _, ctx := setupApprovalChainTest(t)
	defer client.Close()
	tenant, err := createApprovalChainTestTenant(ctx, client, "role-m2m-l2")
	require.NoError(t, err)

	role := readinessRole(t, ctx, client, tenant.ID, "problem_manager")
	member := readinessUser(t, ctx, client, tenant.ID, "bare-role-user")
	_, err = client.User.UpdateOneID(member.ID).AddRoleIDs(role.ID).Save(ctx)
	require.NoError(t, err)
	_, err = client.User.UpdateOneID(member.ID).SetRole(user.RoleAgent).Save(ctx)
	require.NoError(t, err)

	step := schema.ApprovalChainStep{Level: 1, Role: "problem_manager", Name: "审批人", IsRequired: true}
	evalCtx := ApprovalEvalContext{TenantID: tenant.ID, RequesterID: member.ID}

	ids, _, err := resolveChainApprovers(ctx, client, nil, step, evalCtx)

	require.NoError(t, err)
	assert.Equal(t, []int{member.ID}, ids, "纯角色名走同一 usersByRole，M2M-only 用户应可解析")
}

// 3. 反向保护：主角色命中的既有语义不回归（manager 主角色用户仍解析出）。
func TestResolveChainApprovers_PrimaryRoleStillResolved(t *testing.T) {
	client, _, ctx := setupApprovalChainTest(t)
	defer client.Close()
	tenant, err := createApprovalChainTestTenant(ctx, client, "role-m2m-l3")
	require.NoError(t, err)

	member := readinessUser(t, ctx, client, tenant.ID, "primary-role-user")
	_, err = client.User.UpdateOneID(member.ID).SetRole(user.RoleManager).Save(ctx)
	require.NoError(t, err)

	step := schema.ApprovalChainStep{Level: 1, Role: "role:manager", Name: "审批人", IsRequired: true}
	evalCtx := ApprovalEvalContext{TenantID: tenant.ID, RequesterID: member.ID}

	ids, _, err := resolveChainApprovers(ctx, client, nil, step, evalCtx)

	require.NoError(t, err)
	assert.Equal(t, []int{member.ID}, ids, "主角色枚举命中是既有语义，不得因口径合并回归")
}

// 4. 租户隔离：他租户同 code 角色的 M2M 用户不得串进本租户候选名单。
func TestResolveChainApprovers_RoleM2MTenantIsolation(t *testing.T) {
	client, _, ctx := setupApprovalChainTest(t)
	defer client.Close()
	tenant, err := createApprovalChainTestTenant(ctx, client, "role-m2m-t1")
	require.NoError(t, err)
	other, err := createApprovalChainTestTenant(ctx, client, "role-m2m-t2")
	require.NoError(t, err)

	otherRole := readinessRole(t, ctx, client, other.ID, "change_manager")
	otherMember := readinessUser(t, ctx, client, other.ID, "other-tenant-user")
	_, err = client.User.UpdateOneID(otherMember.ID).AddRoleIDs(otherRole.ID).Save(ctx)
	require.NoError(t, err)

	// 本租户也有同名 code 角色且有人（防止「组不存在」路径掩盖谓词问题），
	// 但断言重点是：他租户成员绝不出现在本租户解析结果里。
	localRole := readinessRole(t, ctx, client, tenant.ID, "change_manager")
	localMember := readinessUser(t, ctx, client, tenant.ID, "local-tenant-user")
	_, err = client.User.UpdateOneID(localMember.ID).AddRoleIDs(localRole.ID).Save(ctx)
	require.NoError(t, err)

	step := schema.ApprovalChainStep{Level: 1, Role: "role:change_manager", Name: "审批人", IsRequired: true}
	evalCtx := ApprovalEvalContext{TenantID: tenant.ID, RequesterID: localMember.ID}

	ids, _, err := resolveChainApprovers(ctx, client, nil, step, evalCtx)

	require.NoError(t, err)
	assert.Equal(t, []int{localMember.ID}, ids,
		"M2M 谓词必须带租户过滤：他租户同 code 角色成员不得串入")
}

// 5. QA-0387：userRolesInTenant 供 auto_approve_roles 的自动审批判定消费。
// WithRoles 未叠加租户谓词时，历史脏边指向的他租角色 code 会进入「租户内角色集合」，
// 命中自动审批名单 → 系统身份自动通过审批（比读面回显更严重）。
// 断言直接调生产函数 userRolesInTenant（真实装配点），不手抄判定副本。
func TestUserRolesInTenant_ExcludesForeignTenantRole(t *testing.T) {
	client, _, ctx := setupApprovalChainTest(t)
	defer client.Close()
	tenant, err := createApprovalChainTestTenant(ctx, client, "r154-u1")
	require.NoError(t, err)
	other, err := createApprovalChainTestTenant(ctx, client, "r154-u2")
	require.NoError(t, err)

	localRole := readinessRole(t, ctx, client, tenant.ID, "local_approver")
	foreignRole := readinessRole(t, ctx, client, other.ID, "auto_approve_hit")
	member := readinessUser(t, ctx, client, tenant.ID, "r154-requester")
	_, err = client.User.UpdateOneID(member.ID).AddRoleIDs(localRole.ID, foreignRole.ID).Save(ctx)
	require.NoError(t, err)

	engine := &CustomProcessEngine{}
	roles := engine.userRolesInTenant(ctx, client, tenant.ID, member.ID)

	assert.True(t, roles[strings.ToLower(localRole.Code)], "本租角色必须保留")
	assert.False(t, roles[strings.ToLower(foreignRole.Code)], "他租角色不得进入自动审批角色集合")
	assert.True(t, roles[strings.ToLower(string(member.Role))], "主角色仍按既有语义保留")
}
