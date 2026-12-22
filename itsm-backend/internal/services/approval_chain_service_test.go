package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	baseent "entgo.io/ent"
	_ "github.com/mattn/go-sqlite3"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/schema"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// ==================== 测试设置辅助函数 ====================

func setupApprovalChainTest(t *testing.T) (*ent.Client, *ApprovalChainService, context.Context) {
	client := enttest.Open(t, "sqlite3", "file:ent_approval_chain?mode=memory&cache=shared&_fk=1")
	logger := zaptest.NewLogger(t).Sugar()
	service := NewApprovalChainService(client, logger)
	ctx := context.Background()
	return client, service, ctx
}

func createApprovalChainTestTenant(ctx context.Context, client *ent.Client, suffix string) (*ent.Tenant, error) {
	return client.Tenant.Create().
		SetName("Test Tenant " + suffix).
		SetCode("test" + suffix).
		SetDomain("test" + suffix + ".com").
		SetStatus("active").
		Save(ctx)
}

func createApprovalChainTestUser(ctx context.Context, client *ent.Client, tenantID int, suffix string) (*ent.User, error) {
	return client.User.Create().
		SetUsername("testuser" + suffix).
		SetEmail("test" + suffix + "@example.com").
		SetName("Test User").
		SetPasswordHash("hashedpassword").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
}

// ==================== 创建审批链测试 ====================

func TestApprovalChainService_CreateApprovalChain_Success(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "create")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant.ID, "create")
	require.NoError(t, err)

	req := &dto.ApprovalChainRequest{
		Name:        "技术审批链",
		Description: "用于技术评审的审批流程",
		EntityType:  "change",
		Status:      "active",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level:      1,
				ApproverID: testUser.ID,
				Role:       "tech_lead",
				Name:       "技术负责人",
				IsRequired: true,
			},
			{
				Level:      2,
				ApproverID: 0,
				Role:       "manager",
				Name:       "部门经理",
				IsRequired: true,
			},
		},
	}

	response, err := service.CreateApprovalChain(ctx, req, testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, response)
	assert.Equal(t, req.Name, response.Name)
	assert.Equal(t, req.Description, response.Description)
	assert.Equal(t, req.EntityType, response.EntityType)
	assert.Equal(t, "active", response.Status)
	assert.Equal(t, testTenant.ID, response.TenantID)
	assert.Len(t, response.Chain, 2)
}

func TestApprovalChainService_CreateApprovalChain_WithDefaultStatus(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "default_status")
	require.NoError(t, err)

	req := &dto.ApprovalChainRequest{
		Name:        "默认状态审批链",
		Description: "测试默认状态",
		EntityType:  "ticket",
		Status:      "", // 空状态应该默认为 active
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level:      1,
				ApproverID: 1,
				Role:       "approver",
				Name:       "审批人",
				IsRequired: true,
			},
		},
	}

	response, err := service.CreateApprovalChain(ctx, req, testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, response)
	assert.Equal(t, "active", response.Status)
}

func TestApprovalChainService_CreateApprovalChain_MultipleSteps(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "multi_steps")
	require.NoError(t, err)

	testUser1, err := createApprovalChainTestUser(ctx, client, testTenant.ID, "step1")
	require.NoError(t, err)

	testUser2, err := createApprovalChainTestUser(ctx, client, testTenant.ID, "step2")
	require.NoError(t, err)

	req := &dto.ApprovalChainRequest{
		Name:        "多级审批链",
		Description: "包含多个审批级别的审批流程",
		EntityType:  "incident",
		Status:      "active",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level:      1,
				ApproverID: testUser1.ID,
				Role:       "l1_support",
				Name:       "一线支持",
				IsRequired: true,
			},
			{
				Level:      2,
				ApproverID: testUser2.ID,
				Role:       "l2_support",
				Name:       "二线支持",
				IsRequired: true,
			},
			{
				Level:      3,
				ApproverID: 0,
				Role:       "manager",
				Name:       "经理审批",
				IsRequired: false,
			},
		},
	}

	response, err := service.CreateApprovalChain(ctx, req, testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, response)
	assert.Len(t, response.Chain, 3)
}

// ==================== 获取审批链测试 ====================

func TestApprovalChainService_GetApprovalChain_Success(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "get")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant.ID, "get")
	require.NoError(t, err)

	// 先创建一个审批链
	created, err := client.ApprovalChain.Create().
		SetName("待获取审批链").
		SetDescription("测试获取功能").
		SetEntityType("ticket").
		SetChain([]schema.ApprovalChainStep{
			{Level: 1, ApproverID: testUser.ID, Role: "test", Name: "测试", IsRequired: true},
		}).
		SetStatus("active").
		SetTenantID(testTenant.ID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 测试获取
	response, err := service.GetApprovalChain(ctx, created.ID, testTenant.ID)
	require.NoError(t, err)
	assert.Equal(t, created.ID, response.ID)
	assert.Equal(t, "待获取审批链", response.Name)
}

func TestApprovalChainService_GetApprovalChain_NotFound(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "notfound")
	require.NoError(t, err)

	_, err = service.GetApprovalChain(ctx, 99999, testTenant.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "审批链不存在")
}

func TestApprovalChainService_GetApprovalChain_TenantMismatch(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant1, err := createApprovalChainTestTenant(ctx, client, "tenant1")
	require.NoError(t, err)

	testTenant2, err := createApprovalChainTestTenant(ctx, client, "tenant2")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant1.ID, "cross_tenant")
	require.NoError(t, err)

	// 在租户1中创建审批链
	created, err := client.ApprovalChain.Create().
		SetName("租户1审批链").
		SetDescription("测试跨租户访问").
		SetEntityType("ticket").
		SetChain([]schema.ApprovalChainStep{
			{Level: 1, ApproverID: testUser.ID, Role: "test", Name: "测试", IsRequired: true},
		}).
		SetStatus("active").
		SetTenantID(testTenant1.ID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 租户2无法访问租户1的审批链
	_, err = service.GetApprovalChain(ctx, created.ID, testTenant2.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "审批链不存在")
}

// ==================== 列表查询审批链测试 ====================

func TestApprovalChainService_ListApprovalChains_Success(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "list")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant.ID, "list")
	require.NoError(t, err)

	// 创建多个审批链
	for i := 1; i <= 3; i++ {
		_, err = client.ApprovalChain.Create().
			SetName("审批链" + string(rune('A'+i-1))).
			SetDescription("测试列表查询").
			SetEntityType("ticket").
			SetChain([]schema.ApprovalChainStep{
				{Level: 1, ApproverID: testUser.ID, Role: "test", Name: "测试", IsRequired: true},
			}).
			SetStatus("active").
			SetTenantID(testTenant.ID).
			SetCreatedAt(time.Now()).
			SetUpdatedAt(time.Now()).
			Save(ctx)
		require.NoError(t, err)
	}

	// 测试列表查询
	chains, total, err := service.ListApprovalChains(ctx, testTenant.ID, "", "", "", 1, 100)
	require.NoError(t, err)
	assert.Equal(t, 3, total)
	assert.Len(t, chains, 3)
}

func TestApprovalChainService_ListApprovalChains_NameFilterIsTenantScoped(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant1, err := createApprovalChainTestTenant(ctx, client, "namefilter1")
	require.NoError(t, err)

	testTenant2, err := createApprovalChainTestTenant(ctx, client, "namefilter2")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant1.ID, "namefilter")
	require.NoError(t, err)

	for _, tc := range []struct {
		tenantID int
		name     string
	}{
		{testTenant1.ID, "Network Change Approval"},
		{testTenant1.ID, "Database Access Request"},
		{testTenant2.ID, "Network Change Approval"},
	} {
		_, err = client.ApprovalChain.Create().
			SetName(tc.name).
			SetEntityType("ticket").
			SetChain([]schema.ApprovalChainStep{
				{Level: 1, ApproverID: testUser.ID, Role: "test", Name: "测试", IsRequired: true},
			}).
			SetStatus("active").
			SetTenantID(tc.tenantID).
			SetCreatedAt(time.Now()).
			SetUpdatedAt(time.Now()).
			Save(ctx)
		require.NoError(t, err)
	}

	// 大小写不敏感的子串匹配，且只返回当前租户的记录
	chains, total, err := service.ListApprovalChains(ctx, testTenant1.ID, "", "", "network change", 1, 100)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	require.Len(t, chains, 1)
	assert.Equal(t, "Network Change Approval", chains[0].Name)

	// 相同名称在另一租户下也应被检索到，但只暴露本租户的记录
	chains, total, err = service.ListApprovalChains(ctx, testTenant2.ID, "", "", "network change", 1, 100)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	require.Len(t, chains, 1)
	assert.Equal(t, testTenant2.ID, chains[0].TenantID)

	// 无匹配时返回空列表而不是错误
	chains, total, err = service.ListApprovalChains(ctx, testTenant1.ID, "", "", "no-such-chain", 1, 100)
	require.NoError(t, err)
	assert.Equal(t, 0, total)
	assert.Len(t, chains, 0)
}

func TestApprovalChainService_ListApprovalChains_Empty(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "empty")
	require.NoError(t, err)

	chains, total, err := service.ListApprovalChains(ctx, testTenant.ID, "", "", "", 1, 100)
	require.NoError(t, err)
	assert.Equal(t, 0, total)
	assert.Len(t, chains, 0)
}

func TestApprovalChainService_ListApprovalChains_TenantIsolation(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant1, err := createApprovalChainTestTenant(ctx, client, "list_tenant1")
	require.NoError(t, err)

	testTenant2, err := createApprovalChainTestTenant(ctx, client, "list_tenant2")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant1.ID, "list_iso")
	require.NoError(t, err)

	// 在租户1中创建审批链
	_, err = client.ApprovalChain.Create().
		SetName("租户1独有审批链").
		SetDescription("测试租户隔离").
		SetEntityType("ticket").
		SetChain([]schema.ApprovalChainStep{
			{Level: 1, ApproverID: testUser.ID, Role: "test", Name: "测试", IsRequired: true},
		}).
		SetStatus("active").
		SetTenantID(testTenant1.ID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 租户2应该看不到租户1的审批链
	chains, total, err := service.ListApprovalChains(ctx, testTenant2.ID, "", "", "", 1, 100)
	require.NoError(t, err)
	assert.Equal(t, 0, total)
	assert.Len(t, chains, 0)

	// 租户1可以看到自己的审批链
	chains, total, err = service.ListApprovalChains(ctx, testTenant1.ID, "", "", "", 1, 100)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Len(t, chains, 1)
}

// ==================== 更新审批链测试 ====================

func TestApprovalChainService_UpdateApprovalChain_Success(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "update")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant.ID, "update")
	require.NoError(t, err)

	// 先创建一个审批链
	created, err := client.ApprovalChain.Create().
		SetName("待更新审批链").
		SetDescription("原描述").
		SetEntityType("ticket").
		SetChain([]schema.ApprovalChainStep{
			{Level: 1, ApproverID: testUser.ID, Role: "test", Name: "测试", IsRequired: true},
		}).
		SetStatus("active").
		SetTenantID(testTenant.ID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 更新请求
	updateReq := &dto.ApprovalChainRequest{
		Name:        "更新后的审批链",
		Description: "新描述",
		EntityType:  "change",
		Status:      "inactive",
		Chain: []dto.ApprovalChainStepDTO{
			{
				Level:      1,
				ApproverID: testUser.ID,
				Role:       "updated_role",
				Name:       "更新后的审批人",
				IsRequired: true,
			},
			{
				Level:      2,
				ApproverID: testUser.ID,
				Role:       "another_role",
				Name:       "第二个审批人",
				IsRequired: false,
			},
		},
	}

	response, err := service.UpdateApprovalChain(ctx, created.ID, updateReq, testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, response)
	assert.Equal(t, "更新后的审批链", response.Name)
	assert.Equal(t, "新描述", response.Description)
	assert.Equal(t, "change", response.EntityType)
	assert.Equal(t, "inactive", response.Status)
	assert.Len(t, response.Chain, 2)
}

func TestApprovalChainService_UpdateApprovalChain_NotFound(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "update_notfound")
	require.NoError(t, err)

	updateReq := &dto.ApprovalChainRequest{
		Name:       "不存在的更新",
		EntityType: "ticket",
		Chain:      []dto.ApprovalChainStepDTO{},
	}

	_, err = service.UpdateApprovalChain(ctx, 99999, updateReq, testTenant.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "审批链不存在")
}

func TestApprovalChainService_UpdateApprovalChain_TenantMismatch(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant1, err := createApprovalChainTestTenant(ctx, client, "up_tenant1")
	require.NoError(t, err)

	testTenant2, err := createApprovalChainTestTenant(ctx, client, "up_tenant2")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant1.ID, "up_mismatch")
	require.NoError(t, err)

	// 在租户1中创建审批链
	created, err := client.ApprovalChain.Create().
		SetName("租户1审批链").
		SetDescription("测试").
		SetEntityType("ticket").
		SetChain([]schema.ApprovalChainStep{
			{Level: 1, ApproverID: testUser.ID, Role: "test", Name: "测试", IsRequired: true},
		}).
		SetStatus("active").
		SetTenantID(testTenant1.ID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 租户2尝试更新租户1的审批链
	updateReq := &dto.ApprovalChainRequest{
		Name:       "跨租户更新",
		EntityType: "ticket",
		Chain:      []dto.ApprovalChainStepDTO{},
	}

	_, err = service.UpdateApprovalChain(ctx, created.ID, updateReq, testTenant2.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "审批链不存在")
}

// ==================== 删除审批链测试 ====================

func TestApprovalChainService_DeleteApprovalChain_Success(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "delete")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant.ID, "delete")
	require.NoError(t, err)

	// 先创建一个审批链
	created, err := client.ApprovalChain.Create().
		SetName("待删除审批链").
		SetDescription("测试删除").
		SetEntityType("ticket").
		SetChain([]schema.ApprovalChainStep{
			{Level: 1, ApproverID: testUser.ID, Role: "test", Name: "测试", IsRequired: true},
		}).
		SetStatus("active").
		SetTenantID(testTenant.ID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 测试删除
	err = service.DeleteApprovalChain(ctx, created.ID, testTenant.ID)
	require.NoError(t, err)

	// 验证已删除
	_, err = service.GetApprovalChain(ctx, created.ID, testTenant.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "审批链不存在")
}

func TestApprovalChainService_DeleteApprovalChain_NotFound(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "del_notfound")
	require.NoError(t, err)

	err = service.DeleteApprovalChain(ctx, 99999, testTenant.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "审批链不存在")
}

func TestApprovalChainService_DeleteApprovalChain_TenantMismatch(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant1, err := createApprovalChainTestTenant(ctx, client, "del_tenant1")
	require.NoError(t, err)

	testTenant2, err := createApprovalChainTestTenant(ctx, client, "del_tenant2")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant1.ID, "del_mismatch")
	require.NoError(t, err)

	// 在租户1中创建审批链
	created, err := client.ApprovalChain.Create().
		SetName("租户1审批链").
		SetDescription("测试").
		SetEntityType("ticket").
		SetChain([]schema.ApprovalChainStep{
			{Level: 1, ApproverID: testUser.ID, Role: "test", Name: "测试", IsRequired: true},
		}).
		SetStatus("active").
		SetTenantID(testTenant1.ID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 租户2尝试删除租户1的审批链
	err = service.DeleteApprovalChain(ctx, created.ID, testTenant2.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "审批链不存在")
}

// ==================== 审批链统计测试 ====================

func TestApprovalChainService_GetApprovalChainStats_Success(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "stats")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant.ID, "stats")
	require.NoError(t, err)

	// 创建不同状态的审批链
	statuses := []string{"active", "active", "inactive"}
	for i, status := range statuses {
		_, err = client.ApprovalChain.Create().
			SetName("审批链统计" + string(rune('A'+i))).
			SetDescription("测试统计").
			SetEntityType("ticket").
			SetChain([]schema.ApprovalChainStep{
				{Level: 1, ApproverID: testUser.ID, Role: "test", Name: "测试", IsRequired: true},
			}).
			SetStatus(status).
			SetTenantID(testTenant.ID).
			SetCreatedAt(time.Now()).
			SetUpdatedAt(time.Now()).
			Save(ctx)
		require.NoError(t, err)
	}

	// 测试统计
	stats, err := service.GetApprovalChainStats(ctx, testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, stats)
	assert.Equal(t, 3, stats.Total)
}

// ==================== 边界情况测试 ====================

func TestApprovalChainService_CreateApprovalChain_EmptyChain(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "empty_chain")
	require.NoError(t, err)

	req := &dto.ApprovalChainRequest{
		Name:        "空审批链",
		Description: "测试空审批步骤",
		EntityType:  "ticket",
		Status:      "active",
		Chain:       []dto.ApprovalChainStepDTO{}, // 空链
	}

	response, err := service.CreateApprovalChain(ctx, req, testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, response)
	assert.Len(t, response.Chain, 0)
}

func TestApprovalChainService_CreateApprovalChain_AllEntityTypes(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "entity_types")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant.ID, "entity_types")
	require.NoError(t, err)

	entityTypes := []string{"ticket", "incident", "change", "problem", "service_request"}

	for _, entityType := range entityTypes {
		req := &dto.ApprovalChainRequest{
			Name:        "审批链-" + entityType,
			Description: "测试实体类型",
			EntityType:  entityType,
			Status:      "active",
			Chain: []dto.ApprovalChainStepDTO{
				{
					Level:      1,
					ApproverID: testUser.ID,
					Role:       "test",
					Name:       "测试",
					IsRequired: true,
				},
			},
		}

		response, err := service.CreateApprovalChain(ctx, req, testTenant.ID)
		require.NoError(t, err)
		assert.Equal(t, entityType, response.EntityType)
	}
}

func TestApprovalChainService_UpdateApprovalChain_PartialUpdate(t *testing.T) {
	client, service, ctx := setupApprovalChainTest(t)
	defer client.Close()

	testTenant, err := createApprovalChainTestTenant(ctx, client, "partial")
	require.NoError(t, err)

	testUser, err := createApprovalChainTestUser(ctx, client, testTenant.ID, "partial")
	require.NoError(t, err)

	// 先创建一个审批链
	created, err := client.ApprovalChain.Create().
		SetName("原始名称").
		SetDescription("原始描述").
		SetEntityType("ticket").
		SetChain([]schema.ApprovalChainStep{
			{Level: 1, ApproverID: testUser.ID, Role: "original", Name: "原始审批人", IsRequired: true},
		}).
		SetStatus("active").
		SetTenantID(testTenant.ID).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 部分更新 - 只更新名称
	updateReq := &dto.ApprovalChainRequest{
		Name:        "更新后的名称",
		Description: "",  // 空值 - 不更新描述
		EntityType:  "",  // 空值 - 不更新实体类型
		Status:      "",  // 空值 - 不更新状态
		Chain:       nil, // nil - 不更新审批链
	}

	response, err := service.UpdateApprovalChain(ctx, created.ID, updateReq, testTenant.ID)
	require.NoError(t, err)
	assert.Equal(t, "更新后的名称", response.Name)
	// 其他字段保持不变
	assert.Equal(t, "原始描述", response.Description)
	assert.Equal(t, "ticket", response.EntityType)
	assert.Equal(t, "active", response.Status)
}

// ==================== QA-0389：审批链写路径租户收窄（TOCTOU 回归） ====================

// approvalChainTenantTakeover 在第一次 ApprovalChainQuery 命中目标行（Only 返回实体
// 或 Exist 返回命中）后，把该审批链搬到他租，精确模拟「租户校验读」与「主键写」之间
// 的 TOCTOU 窗口。夹具在挂载拦截器前全部建好；拦截器只在被测调用期间触发一次。
// 它不修改产品代码、不复制业务逻辑，只改变 DB 在两步之间的事实。
type approvalChainTenantTakeover struct {
	client   *ent.Client
	armed    bool
	fired    bool
	targetID int
	toTenant int
}

func (i *approvalChainTenantTakeover) Intercept() baseent.Interceptor {
	return baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			value, err := next.Query(ctx, q)
			if err != nil || !i.armed || i.fired {
				return value, err
			}
			if _, ok := q.(*ent.ApprovalChainQuery); !ok {
				return value, err
			}
			hit := false
			switch v := value.(type) {
			case []*ent.ApprovalChain:
				for _, c := range v {
					if c != nil && c.ID == i.targetID {
						hit = true
					}
				}
			case *ent.ApprovalChain:
				hit = v != nil && v.ID == i.targetID
			case int:
				hit = v > 0
			case []int:
				for _, id := range v {
					if id == i.targetID {
						hit = true
					}
				}
			}
			if !hit {
				return value, err
			}
			i.fired = true
			_, moveErr := i.client.ApprovalChain.UpdateOneID(i.targetID).
				SetTenantID(i.toTenant).Save(ctx)
			if moveErr != nil {
				return value, moveErr
			}
			return value, nil
		})
	})
}

func newApprovalChainWriteGuardFixture(t *testing.T) (*ent.Client, *ApprovalChainService, int, int, int) {
	t.Helper()
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:approval_chain_write_guard_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })

	tenantA := client.Tenant.Create().SetName("ac A").SetCode("ac-a").
		SetDomain("ac-a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("ac B").SetCode("ac-b").
		SetDomain("ac-b.example.com").SetStatus("active").SaveX(ctx)
	userA := client.User.Create().
		SetUsername("ac-owner-a").SetEmail("ac-a@example.com").SetName("Owner A").
		SetPasswordHash("hash").SetRole("admin").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	chain := client.ApprovalChain.Create().
		SetName("原始审批链").SetDescription("raw").SetEntityType("change").
		SetChain([]schema.ApprovalChainStep{
			{Level: 1, ApproverID: userA.ID, Role: "lead", Name: "负责人", IsRequired: true},
		}).
		SetStatus("inactive").SetTenantID(tenantA.ID).
		SetCreatedAt(time.Now()).SetUpdatedAt(time.Now()).SaveX(ctx)
	return client, NewApprovalChainService(client, zaptest.NewLogger(t).Sugar()), chain.ID, tenantA.ID, tenantB.ID
}

// QA-0389：PUT /approval-chains/:id 的租户读校验与主键更新之间有窗口时，
// 裸 UpdateOneID 会改写已迁到他租的审批链（本租 200 + 他租审批链被篡改）。
func TestUpdateApprovalChainWriteCarriesTenantScope(t *testing.T) {
	client, svc, chainID, tenantA, tenantB := newApprovalChainWriteGuardFixture(t)
	ctx := context.Background()
	takeover := &approvalChainTenantTakeover{client: client, targetID: chainID, toTenant: tenantB}
	client.Intercept(takeover.Intercept())
	armedSvc := NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	takeover.armed = true

	updateReq := &dto.ApprovalChainRequest{Name: "越权改名", EntityType: "change"}
	_, err := armedSvc.UpdateApprovalChain(ctx, chainID, updateReq, tenantA)
	// 修复后：写带租户谓词，行已迁到他租 → NotFound → 拒绝。
	require.Error(t, err, "读校验后归属已变，写必须重新按租户收窄并拒绝")
	require.True(t, takeover.fired, "TOCTOU 拦截器必须真实触发，否则用例无判别力")

	after, getErr := client.ApprovalChain.Get(ctx, chainID)
	require.NoError(t, getErr)
	require.Equal(t, tenantB, after.TenantID)
	require.Equal(t, "原始审批链", after.Name, "他租审批链不得被本租请求改写")
	_ = svc
}

// QA-0389：DELETE /approval-chains/:id 同构——Exist 读校验后归属变化，
// 裸 DeleteOneID 会销毁他租审批链。
func TestDeleteApprovalChainWriteCarriesTenantScope(t *testing.T) {
	client, svc, chainID, tenantA, tenantB := newApprovalChainWriteGuardFixture(t)
	ctx := context.Background()
	takeover := &approvalChainTenantTakeover{client: client, targetID: chainID, toTenant: tenantB}
	client.Intercept(takeover.Intercept())
	armedSvc := NewApprovalChainService(client, zaptest.NewLogger(t).Sugar())
	takeover.armed = true

	err := armedSvc.DeleteApprovalChain(ctx, chainID, tenantA)
	require.Error(t, err, "读校验后归属已变，删除必须重新按租户收窄并拒绝")
	require.True(t, takeover.fired, "TOCTOU 拦截器必须真实触发，否则用例无判别力")

	after, getErr := client.ApprovalChain.Get(ctx, chainID)
	require.NoError(t, getErr, "他租审批链不得被本租请求删除")
	require.Equal(t, tenantB, after.TenantID)
	_ = svc
}
