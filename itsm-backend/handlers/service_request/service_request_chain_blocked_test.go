package service_request

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent/schema"
	entuser "itsm-backend/ent/user"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
	"itsm-backend/internal/services"
)

// TestServiceRequest_Create_ChainBlockedFailsClosed 锁定审批绕过缺口：
// 租户内存在 entity_type=service_request 的激活审批链，但其必需层绑定了租户内
// 不存在的角色（解析不到审批人），引擎默认 fallback=block → plan.Blocked=true。
// 服务目录要求审批时，Create 必须失败关闭（对齐 change 域 SubmitChange），
// 不得把「链阻塞」吞成 warning 后降级为默认三级审批——那会绕过配置的审批层级、
// 指定审批人、会签阈值与 fallback 策略，是实质性的审批绕过。
func TestServiceRequest_Create_ChainBlockedFailsClosed(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	// 必需层绑定租户内不存在的角色 → 解析不到审批人 → 默认 fallback=block → 阻塞
	chainReq := &dto.ApprovalChainRequest{
		Name:       "Blocking SR Chain",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{Level: 1, Role: "no_such_role_xyz", Name: "L1", IsRequired: true, ApprovalType: "serial"},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	requester := mkChainUser(t, client, tenantID, "end_user", "IT")
	before := approvalWriteSnapshot(t, client)

	created, err := svc.Create(ctx, tenantID, requester, catalogID, chainReqData("Blocked SR"))
	require.Error(t, err, "链阻塞必须失败关闭，不得降级默认三级审批（审批绕过）")
	var businessErr *common.BusinessError
	require.ErrorAs(t, err, &businessErr, "必须返回可透传诊断的 BusinessError")
	require.Equal(t, common.ConflictCode, businessErr.Code)
	require.Contains(t, businessErr.Message, "审批人", "诊断应指向配置审批人")
	require.Nil(t, created, "阻塞时不得创建服务申请")
	require.Equal(t, before, approvalWriteSnapshot(t, client), "阻塞时零写入：不落 SR / 审批行 / 流程实例")
}

// TestServiceRequest_Create_NoChainStillFallsBackToDefault 防「一律拒绝」假修复：
// 未配置任何激活链时，服务目录要求审批的申请仍须走存量默认三级（manager/it/security）。
// 这是被 TestCreate_DefaultApprovalLevelsCarrySingleApproverThreshold 保护的存量契约，
// 修复只能拒绝「链存在但阻塞」，不能拒绝「无链」。
func TestServiceRequest_Create_NoChainStillFallsBackToDefault(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()
	// 不创建任何审批链

	requester := mkChainUser(t, client, tenantID, "end_user", "IT")
	created, err := svc.Create(ctx, tenantID, requester, catalogID, chainReqData("No chain SR"))
	require.NoError(t, err, "无激活链属存量合法路径，必须保留默认三级降级")
	require.Equal(t, 3, created.TotalLevels)

	_, approvals, err := svc.Get(ctx, created.ID, tenantID)
	require.NoError(t, err)
	require.Len(t, approvals, 3, "无链时应生成默认三级审批行")
}

// TestServiceRequest_Create_FallbackAutoApproveNotBlocked 防误伤显式配置：
// 必需层无审批人但显式配置 fallback=auto_approve 时，引擎置该层 satisfied、
// plan.Blocked=false，属于明确的产品语义，不得被 fail-closed 修复一并拒绝。
func TestServiceRequest_Create_FallbackAutoApproveNotBlocked(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	chainReq := &dto.ApprovalChainRequest{
		Name:       "Auto Approve SR Chain",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level: 1, Role: "no_such_role_xyz", Name: "L1", IsRequired: true,
				ApprovalType: "serial", FallbackAction: "auto_approve",
			},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	requester := mkChainUser(t, client, tenantID, "end_user", "IT")
	created, err := svc.Create(ctx, tenantID, requester, catalogID, chainReqData("Auto approve SR"))
	require.NoError(t, err, "显式 auto_approve 是配置语义，不应被当作阻塞拒绝")
	require.NotNil(t, created)
}

// TestServiceRequest_Create_AutoApproveLevelNotProjected 锁定内核契约
// dto.ApprovalChainEvaluation.ActionableLevels：只有 Status=pending 的层级
// 需要生成人工审批工作项。L1 因 fallback=auto_approve 已 satisfied，不得被
// 投影成待审批行——否则会被默认角色 enrich 成真实待办，把「引擎已放行」反转成
// 「必须由 manager 人工批准」，并让 TotalLevels 多算一级。
func TestServiceRequest_Create_AutoApproveLevelNotProjected(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	chainReq := &dto.ApprovalChainRequest{
		Name:       "Auto Approve Then Agent SR Chain",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level: 1, Role: "no_such_role_xyz", Name: "L1 自动通过", IsRequired: true,
				ApprovalType: "serial", FallbackAction: "auto_approve",
			},
			{Level: 2, Role: "agent", Name: "L2 agent", IsRequired: true, ApprovalType: "serial"},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	// 为默认角色准备真实用户：若 L1 被错误投影为待审批，会被 enrich 成 manager 的真实待办。
	_ = mkChainUser(t, client, tenantID, "manager", "IT")
	agent := mkChainUser(t, client, tenantID, "agent", "IT")
	requester := mkChainUser(t, client, tenantID, "end_user", "IT")

	created, err := svc.Create(ctx, tenantID, requester, catalogID, chainReqData("Auto approve level not projected"))
	require.NoError(t, err)
	require.Equal(t, 1, created.TotalLevels, "auto_approve 的 satisfied 层不得计入待审批级数")

	_, approvals, err := svc.Get(ctx, created.ID, tenantID)
	require.NoError(t, err)
	require.Len(t, approvals, 1, "satisfied 层不得生成待审批行")
	require.Equal(t, ApprovalStatusPending, approvals[0].Status)
	require.Equal(t, []int{agent}, nodeApproverIDs(approvals[0].Node),
		"唯一待审批应为 L2 的 agent，而不是 L1 兜底默认角色")
}

// TestServiceRequest_Create_ConditionSkippedLevelNotProjected 锁定条件跳过语义：
// L1 仅 critical 优先级适用，服务请求求值上下文无该优先级 → 引擎判定 skipped+
// satisfied。该层不得生成待审批行，也不得把 L2 顶成第 2 级。
func TestServiceRequest_Create_ConditionSkippedLevelNotProjected(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	chainReq := &dto.ApprovalChainRequest{
		Name:       "Conditional Skip SR Chain",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level: 1, Role: "manager", Name: "L1 critical only", IsRequired: true,
				ApprovalType: "serial", ConditionPriorities: []string{"critical"},
			},
			{Level: 2, Role: "agent", Name: "L2 agent", IsRequired: true, ApprovalType: "serial"},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	manager := mkChainUser(t, client, tenantID, "manager", "IT")
	agent := mkChainUser(t, client, tenantID, "agent", "IT")
	requester := mkChainUser(t, client, tenantID, "end_user", "IT")

	created, err := svc.Create(ctx, tenantID, requester, catalogID, chainReqData("Condition skipped level not projected"))
	require.NoError(t, err)
	require.Equal(t, 1, created.TotalLevels, "条件跳过的 satisfied 层不得计入待审批级数")

	_, approvals, err := svc.Get(ctx, created.ID, tenantID)
	require.NoError(t, err)
	require.Len(t, approvals, 1, "条件跳过的 satisfied 层不得生成待审批行")
	require.Equal(t, 1, approvals[0].Level, "剩余待审批层应从 1 级起连续编号")
	require.Equal(t, []int{agent}, nodeApproverIDs(approvals[0].Node),
		"待审批人应为 L2 的 agent，而不是被跳过层的 manager")
	require.NotContains(t, nodeApproverIDs(approvals[0].Node), manager)
}

// TestServiceRequest_Create_AllLevelsSatisfiedAutoApproved 锁定全层满足语义：
// 链上唯一必需层显式 auto_approve → 无可执行审批动作。不得生成审批行，也不得
// 落入「approvals 为空 → 默认三级兜底」分支，必须像免审批目录一样直接进入履约门禁。
func TestServiceRequest_Create_AllLevelsSatisfiedAutoApproved(t *testing.T) {
	svc, client, tenantID, catalogID := setupApprovalChainTest(t)
	ctx := context.Background()

	chainReq := &dto.ApprovalChainRequest{
		Name:       "All Satisfied SR Chain",
		EntityType: "service_request",
		Status:     "active",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level: 1, Role: "no_such_role_xyz", Name: "L1 自动通过", IsRequired: true,
				ApprovalType: "serial", FallbackAction: "auto_approve",
			},
		},
	}
	acs := service.NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	_, err := acs.CreateApprovalChain(ctx, chainReq, tenantID)
	require.NoError(t, err)

	requester := mkChainUser(t, client, tenantID, "end_user", "IT")
	created, err := svc.Create(ctx, tenantID, requester, catalogID, chainReqData("All levels satisfied"))
	require.NoError(t, err)
	require.Equal(t, SRStatusSecurityApproved, created.Status, "全部层级 satisfied 应直接进入履约门禁")
	require.Equal(t, 0, created.TotalLevels, "无待审批层时 TotalLevels 必须为 0")
	require.Equal(t, 0, created.CurrentLevel, "无待审批层时 CurrentLevel 必须为 0")
	require.NotNil(t, created.ApprovedAt, "全层满足应记录自动通过时间")

	_, approvals, err := svc.Get(ctx, created.ID, tenantID)
	require.NoError(t, err)
	require.Empty(t, approvals, "不得生成审批行，也不得落入默认三级兜底")
}

// TestPostgres_CatalogApprovalChainBinding_ActionableLevels 在真实 PostgreSQL 上验证
// ActionableLevels 公共契约经 JSONB 往返后仍然成立：satisfied 的 auto_approve
// 层不落 service_request_approvals 行，TotalLevels 只统计 pending 层。
//
// 复用目录级审批链 PG 夹具的隔离库（ITSM_V19_CATALOG_APPROVAL_DSN），每个用例
// 开头清空本包涉及的表。函数名沿用 TestPostgres_CatalogApprovalChainBinding 前缀，
// 使 pg-integration-guard.yml 既有批处理步骤（-run 未加锚点）自动纳入本用例，
// 由零 SKIP 哨兵保证真实执行；无需为此新增工作流接线。
func TestPostgres_CatalogApprovalChainBinding_ActionableLevels(t *testing.T) {
	client := openCatalogPolicyPG(t)
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	for _, del := range []func() error{
		func() error { _, err := client.ServiceRequestApproval.Delete().Exec(ctx); return err },
		func() error { _, err := client.ServiceRequest.Delete().Exec(ctx); return err },
		func() error { _, err := client.ServiceCatalog.Delete().Exec(ctx); return err },
		func() error { _, err := client.ApprovalChain.Delete().Exec(ctx); return err },
		func() error { _, err := client.User.Delete().Exec(ctx); return err },
		func() error { _, err := client.Tenant.Delete().Exec(ctx); return err },
	} {
		require.NoError(t, del())
	}

	tenant, err := client.Tenant.Create().
		SetName("PgActionableTenant").
		SetCode("PA" + srUID()).
		SetDomain("pg-actionable.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	scRepo := service_catalog.NewEntRepository(client)
	scSvc := service_catalog.NewService(scRepo, logger)
	cat, err := scSvc.Create(ctx, &service_catalog.ServiceCatalog{
		Name:             "PgActionableCatalog",
		Category:         "software",
		Description:      "PG actionable level contract",
		DeliveryTime:     1,
		TenantID:         tenant.ID,
		Status:           "enabled",
		RequiresApproval: true,
	})
	require.NoError(t, err)

	mkUser := func(role string) int {
		u, uerr := client.User.Create().
			SetUsername("pg-act-" + role + "-" + srUID()).
			SetEmail("pg-act-" + role + "-" + srUID() + "@example.com").
			SetName("Pg Actionable " + role).
			SetPasswordHash("hash").
			SetRole(entuser.Role(role)).
			SetDepartment("IT").
			SetActive(true).
			SetTenantID(tenant.ID).
			Save(ctx)
		require.NoError(t, uerr)
		return u.ID
	}
	_ = mkUser("manager") // 若 L1 被错误投影，默认 manager 会变成真实待办审批人
	agent := mkUser("agent")
	requester := mkUser("end_user")

	_, err = client.ApprovalChain.Create().
		SetName("PgActionableChain-" + srUID()).
		SetEntityType("service_request").
		SetStatus("active").
		SetTenantID(tenant.ID).
		SetChain([]schema.ApprovalChainStep{
			{Level: 1, Role: "no_such_role_xyz", Name: "L1 自动通过", IsRequired: true, ApprovalType: "serial", FallbackAction: service.FallbackAutoApprove},
			{Level: 2, Role: "agent", Name: "L2 agent", IsRequired: true, ApprovalType: "serial"},
		}).
		Save(ctx)
	require.NoError(t, err)

	repo := NewEntRepository(client)
	svc := newTestService(repo, scRepo, cmdb.NewEntRepository(client), client, logger, service.NewApprovalChainService(client, logger))
	created, err := svc.Create(ctx, tenant.ID, requester, cat.ID, chainReqData("PG actionable plan"))
	require.NoError(t, err)
	require.Equal(t, 1, created.TotalLevels, "TotalLevels 只统计 pending 层")

	_, approvals, err := svc.Get(ctx, created.ID, tenant.ID)
	require.NoError(t, err)
	require.Len(t, approvals, 1, "satisfied 层不得在 PG 落待审批行")
	require.Equal(t, ApprovalStatusPending, approvals[0].Status)
	require.Equal(t, []int{agent}, nodeApproverIDs(approvals[0].Node),
		"JSONB 往返后 approver_ids 仍应只指向 L2 的 agent")
}
