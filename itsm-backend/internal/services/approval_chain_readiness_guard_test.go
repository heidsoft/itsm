package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/approvalchain"
)

// 本文件验证「审批链写路径审批就绪守卫」。
//
// 真实缺陷：审批链不随流程定义发布，Create 默认即 active、Update 可 SetStatus 激活，
// 而这两条写路径此前没有任何审批人就绪校验。于是引用空组的链可以直接生效，运行时
// FindActiveChainByEntityType 会选中它、resolveChainApprovers 展开出空审批人并落入
// fallback（永远无人可批且无报错）。
//
// 判定走真实 ent 查询与同包 approversForGroupName，不手抄判定逻辑副本；断言同时覆盖
// 「零写入」与 409 领域诊断，确保守卫不是空转。

func chainReadinessSetup(t *testing.T) (*ent.Client, *ApprovalChainService, context.Context, int) {
	t.Helper()
	client, service, ctx := setupApprovalChainTest(t)
	tenant, err := createApprovalChainTestTenant(ctx, client, "chainrdy-"+t.Name())
	require.NoError(t, err)
	return client, service, ctx, tenant.ID
}

func chainReadinessReq(name, role, status string) *dto.ApprovalChainRequest {
	return &dto.ApprovalChainRequest{
		Name:       name,
		EntityType: "ticket",
		Status:     status,
		Chain: []dto.ApprovalChainStepDTO{
			{Level: 1, Role: role, Name: "审批人", IsRequired: true},
		},
	}
}

func chainReadinessCount(t *testing.T, client *ent.Client, ctx context.Context, tenantID int) int {
	t.Helper()
	n, err := client.ApprovalChain.Query().Where(approvalchain.TenantIDEQ(tenantID)).Count(ctx)
	require.NoError(t, err)
	return n
}

// 1. 空组 + active → 409 且零写入；诊断含层级、组名与原因。
func TestApprovalChainReadiness_CreateEmptyGroupActiveBlocked(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()
	readinessGroup(t, ctx, client, tenantID, "chain-empty-l1")

	_, err := service.CreateApprovalChain(ctx, chainReadinessReq("空组链", "group:chain-empty-l1", "active"), tenantID)

	requireReadinessConflict(t, err, "第 1 级", "chain-empty-l1", "解析不到任何审批人")
	assert.Equal(t, 0, chainReadinessCount(t, client, ctx, tenantID), "被拒绝的创建必须零写入")
}

// 2. 空组 + inactive 草稿 → 放行，允许先建后补成员。
func TestApprovalChainReadiness_CreateEmptyGroupInactiveAllowed(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()
	readinessGroup(t, ctx, client, tenantID, "chain-empty-draft")

	chain, err := service.CreateApprovalChain(ctx, chainReadinessReq("草稿链", "group:chain-empty-draft", "inactive"), tenantID)

	require.NoError(t, err, "inactive 草稿不进入运行时选链，不应被拦截")
	assert.Equal(t, "inactive", chain.Status)
}

// 3. Status 留空时默认 active，同样受守卫保护。
func TestApprovalChainReadiness_DefaultActiveStatusBlocked(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()
	readinessGroup(t, ctx, client, tenantID, "chain-empty-default")

	_, err := service.CreateApprovalChain(ctx, chainReadinessReq("默认态链", "group:chain-empty-default", ""), tenantID)

	requireReadinessConflict(t, err, "chain-empty-default")
	assert.Equal(t, 0, chainReadinessCount(t, client, ctx, tenantID))
}

// 4. 组有成员 → 放行；证明守卫不误伤正常审批组。
func TestApprovalChainReadiness_GroupWithMembersAllowed(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()
	member := readinessUser(t, ctx, client, tenantID, "chain-member")
	readinessGroup(t, ctx, client, tenantID, "chain-staffed", member.ID)

	chain, err := service.CreateApprovalChain(ctx, chainReadinessReq("正常链", "group:chain-staffed", "active"), tenantID)

	require.NoError(t, err)
	assert.Equal(t, "active", chain.Status)
}

// 5. 组不存在但同名 role.code 有活跃用户 → 放行，严格对齐运行时角色回退。
func TestApprovalChainReadiness_RoleCodeFallbackAllowed(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()
	role := readinessRole(t, ctx, client, tenantID, "chain-fallback-role")
	user := readinessUser(t, ctx, client, tenantID, "chain-fallback-user")
	_, err := client.User.UpdateOneID(user.ID).AddRoleIDs(role.ID).Save(ctx)
	require.NoError(t, err)

	chain, err := service.CreateApprovalChain(ctx, chainReadinessReq("回退链", "group:chain-fallback-role", "active"), tenantID)

	require.NoError(t, err, "无同名组但有同名角色活跃用户时，运行时可解析出审批人")
	assert.Equal(t, "active", chain.Status)
}

// 6. 把 active 链的 chain 改成空组 → 409，库中 chain 不变。
func TestApprovalChainReadiness_UpdateActiveChainToEmptyGroupBlocked(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()
	readinessGroup(t, ctx, client, tenantID, "chain-empty-update")
	baseline, err := service.CreateApprovalChain(ctx, chainReadinessReq("基线链", "manager", "active"), tenantID)
	require.NoError(t, err)

	_, err = service.UpdateApprovalChain(ctx, baseline.ID, chainReadinessReq("被改链", "group:chain-empty-update", "active"), tenantID)

	requireReadinessConflict(t, err, "chain-empty-update")
	stored, getErr := client.ApprovalChain.Get(ctx, baseline.ID)
	require.NoError(t, getErr)
	require.Len(t, stored.Chain, 1)
	assert.Equal(t, "manager", stored.Chain[0].Role, "被拒绝的更新不得改写 chain")
}

//  7. 只改 status 激活一条含空组的 inactive 链 → 409，库中仍为 inactive。
//     这是「按最终落库态判定」的关键用例：请求体不带 chain，守卫必须回读库中 chain。
func TestApprovalChainReadiness_ActivateInactiveChainWithEmptyGroupBlocked(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()
	readinessGroup(t, ctx, client, tenantID, "chain-empty-activate")
	draft, err := service.CreateApprovalChain(ctx, chainReadinessReq("待激活链", "group:chain-empty-activate", "inactive"), tenantID)
	require.NoError(t, err)

	_, err = service.UpdateApprovalChain(ctx, draft.ID, &dto.ApprovalChainRequest{Status: "active"}, tenantID)

	requireReadinessConflict(t, err, "chain-empty-activate")
	stored, getErr := client.ApprovalChain.Get(ctx, draft.ID)
	require.NoError(t, getErr)
	assert.Equal(t, "inactive", stored.Status, "被拒绝的激活不得翻转 status")
}

// 8. group: a,b 带空格写法按 CSV token 判定，两个空组都要报出。
func TestApprovalChainReadiness_CSVTokenWithSpacesBlocked(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()
	readinessGroup(t, ctx, client, tenantID, "chain-csv-a")
	readinessGroup(t, ctx, client, tenantID, "chain-csv-b")

	_, err := service.CreateApprovalChain(ctx, chainReadinessReq("多组链", "group: chain-csv-a, chain-csv-b", "active"), tenantID)

	requireReadinessConflict(t, err, "chain-csv-a", "chain-csv-b")
}

// 9. 跨租户：他租户同名组有成员，也不能充当本租户的审批人。
func TestApprovalChainReadiness_CrossTenantGroupNotCounted(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()
	otherTenant, err := createApprovalChainTestTenant(ctx, client, "chainrdy-other")
	require.NoError(t, err)
	otherMember := readinessUser(t, ctx, client, otherTenant.ID, "other-member")
	readinessGroup(t, ctx, client, otherTenant.ID, "shared-approvers", otherMember.ID)
	readinessGroup(t, ctx, client, tenantID, "shared-approvers")

	_, err = service.CreateApprovalChain(ctx, chainReadinessReq("跨租户链", "group:shared-approvers", "active"), tenantID)

	requireReadinessConflict(t, err, "shared-approvers")
	assert.Equal(t, 0, chainReadinessCount(t, client, ctx, tenantID))
}

// 10. 非 group: 步骤不受影响，避免误伤既有按角色配置的审批链。
func TestApprovalChainReadiness_NonGroupRoleAllowed(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()

	chain, err := service.CreateApprovalChain(ctx, chainReadinessReq("角色链", "tech_lead", "active"), tenantID)

	require.NoError(t, err)
	assert.Equal(t, "tech_lead", chain.Chain[0].Role)
}

// 11-12. V3.0 第 8 轮审计缺口：type 含空格的畸形写法（" group:x" / "group :x"）在运行时
// 按 type=" group"/"group " 走 default 当角色名解析 0 审批人；旧守卫 TrimSpace 后误判为
// 组引用、组有成员即放行（假就绪）。这里刻意让组**有成员**，确保用例能区分新旧实现：
// 旧实现会错误放行，修复后必须 409 拦截并给出可操作诊断。
func TestApprovalChainReadiness_SpacedGroupTypeBlocked(t *testing.T) {
	cases := []struct {
		name        string
		role        string
		groupSuffix string
	}{
		{"前导空格", " group:space-l1", "space-l1"},
		{"type尾空格", "group :space-l2", "space-l2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, service, ctx, tenantID := chainReadinessSetup(t)
			defer client.Close()
			member := readinessUser(t, ctx, client, tenantID, "space-member-"+tc.groupSuffix)
			readinessGroup(t, ctx, client, tenantID, tc.groupSuffix, member.ID)

			_, err := service.CreateApprovalChain(ctx, chainReadinessReq("空格类型链", tc.role, "active"), tenantID)

			requireReadinessConflict(t, err, "第 1 级", "多余空格", "运行时无法识别")
			assert.Equal(t, 0, chainReadinessCount(t, client, ctx, tenantID), "被拒绝的创建必须零写入")
		})
	}
}

// 13. 反向保护：value 侧空格由 CSV trim 消化（与运行时 splitCSV 一致），不应被误判为畸形 type。
// 这防止修复退化成「一律拒绝含空格的 role」，那样会误伤 group: a,b 等合法写法。
func TestApprovalChainReadiness_ValueSpacesStillAllowed(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()
	member := readinessUser(t, ctx, client, tenantID, "value-space-member")
	readinessGroup(t, ctx, client, tenantID, "value-space-staffed", member.ID)

	chain, err := service.CreateApprovalChain(ctx, chainReadinessReq("value空格链", "group:  value-space-staffed  ", "active"), tenantID)

	require.NoError(t, err, "value 两侧空格由 splitApprovalCSVTokens trim，与运行时一致")
	assert.Equal(t, "active", chain.Status)
}

// 14. V3.0 第 20 轮：group: 后没有任何有效组名时，运行时 ExpandGroupsToUsers
// 拿到空 token 列表 → 0 审批人；但旧守卫的 for range 对空切片直接跳过，链被判就绪。
// 这里刻意造一个真实有成员的组，确保用例区分「空 value 恒 0 人」与「组真的空」两条路径。
func TestApprovalChainReadiness_EmptyGroupValueBlocked(t *testing.T) {
	cases := []struct {
		name string
		role string
	}{
		{"完全空", "group:"},
		{"全空格", "group:   "},
		{"逗号空项", "group:,  ,"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, service, ctx, tenantID := chainReadinessSetup(t)
			defer client.Close()
			member := readinessUser(t, ctx, client, tenantID, "empty-value-member")
			readinessGroup(t, ctx, client, tenantID, "empty-value-staffed", member.ID)

			_, err := service.CreateApprovalChain(ctx, chainReadinessReq("空组名链", tc.role, "active"), tenantID)

			requireReadinessConflict(t, err, "第 1 级", "未指定有效组名")
			assert.Equal(t, 0, chainReadinessCount(t, client, ctx, tenantID), "被拒绝的创建必须零写入")
		})
	}
}

// 15. V3.0 第 20 轮：type 大小写变形与空格畸形同源——运行时 resolveChainApprovers
// 用 switch assigneeType 精确匹配 "group"，Group:/GROUP:/gRoUp: 全落 default 当角色名，
// 解析出 0 审批人；旧守卫 TrimSpace 仍不等 "group" 于是跳过、链被判就绪。
// 同样让目标组**有成员**，确保旧实现放行、新实现 409。
func TestApprovalChainReadiness_CaseVariantGroupTypeBlocked(t *testing.T) {
	cases := []struct {
		name   string
		role   string
		suffix string
	}{
		{"首字母大写", "Group:case-l1", "case-l1"},
		{"全大写", "GROUP:case-l2", "case-l2"},
		{"混合大小写", "gRoUp:case-l3", "case-l3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, service, ctx, tenantID := chainReadinessSetup(t)
			defer client.Close()
			member := readinessUser(t, ctx, client, tenantID, "case-member-"+tc.suffix)
			readinessGroup(t, ctx, client, tenantID, tc.suffix, member.ID)

			_, err := service.CreateApprovalChain(ctx, chainReadinessReq("大小写类型链", tc.role, "active"), tenantID)

			requireReadinessConflict(t, err, "第 1 级", "大小写不符", "运行时无法识别")
			assert.Equal(t, 0, chainReadinessCount(t, client, ctx, tenantID), "被拒绝的创建必须零写入")
		})
	}
}

// 16. 反向保护：合法的小写非 group type（role:）仍按既有语义放行，
// 防止「一律拒绝带冒号的非 group type」的假修复误伤既有角色审批链。
func TestApprovalChainReadiness_LowercaseRoleTypeStillAllowed(t *testing.T) {
	client, service, ctx, tenantID := chainReadinessSetup(t)
	defer client.Close()

	chain, err := service.CreateApprovalChain(ctx, chainReadinessReq("角色类型链", "role:tech_lead", "active"), tenantID)

	require.NoError(t, err, "role: 是既有的非组写法，不属于大小写畸形")
	assert.Equal(t, "role:tech_lead", chain.Chain[0].Role)
}
