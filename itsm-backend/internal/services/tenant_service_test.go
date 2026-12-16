package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"itsm-backend/common/tenantctx"
	"itsm-backend/database"

	_ "github.com/mattn/go-sqlite3"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/tenant"
	"itsm-backend/ent/user"
	"itsm-backend/internal/commandbus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// ==================== 测试设置辅助函数 ====================

// setupTenantTest 返回的客户端注册了与生产完全相同的安全拦截器
// （软删除 + 租户写护栏）。测试必须跑在真实护栏下，否则跨租户写类缺陷会被漏掉。
func setupTenantTest(t *testing.T) (*ent.Client, *TenantService, context.Context) {
	t.Helper()
	client := enttest.Open(t, "sqlite3", testDSN())
	// 生产 web 运行时同款：连接层装写守卫，web 入口显式装软删过滤。
	database.RegisterTenantWriteGuard(client)
	database.RegisterSoftDeleteInterceptors(client)
	logger := zaptest.NewLogger(t).Sugar()
	service := NewTenantService(client, logger)
	ctx := context.Background()
	return client, service, ctx
}

// ==================== 创建租户测试 ====================

// 基线安装是租户可用性的前提：命令必须与租户创建同事务入队，
// 入队失败必须回滚租户，不能留下"存在但无基线"的孤儿租户。
func TestTenantService_CreateTenant_EnqueuesBaselineInstall(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	created, err := service.CreateTenant(ctx, &dto.CreateTenantRequest{
		Name: "Outbox Tenant", Code: "OUTBOX-TENANT", Type: "standard",
	})
	require.NoError(t, err)

	command, err := client.OperationalCommand.Query().Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, commandbus.CommandTenantBootstrapInstall, command.CommandType)
	assert.Equal(t, "tenant", command.AggregateType)
	assert.Equal(t, created.ID, command.AggregateID)
	assert.Equal(t, created.ID, command.TenantID)
	assert.Equal(t, fmt.Sprintf("tenant:%d:bootstrap:install:initial", created.ID), command.IdempotencyKey)
	assert.Equal(t, "pending", command.Status)

	// 幂等身份必须稳定：再次创建别的租户产生新的身份，不复用旧 key。
	second, err := service.CreateTenant(ctx, &dto.CreateTenantRequest{
		Name: "Outbox Tenant 2", Code: "OUTBOX-TENANT-2", Type: "standard",
	})
	require.NoError(t, err)
	assert.NotEqual(t, command.IdempotencyKey, fmt.Sprintf("tenant:%d:bootstrap:install:initial", second.ID))
	total, err := client.OperationalCommand.Query().Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, total)
}

// 注册租户写护栏后，outbox 命令行归属目标租户，而创建请求运行在操作者租户上下文
// 里，直接入队会被护栏按跨租户插入拦截，导致 POST /api/v1/tenants 整体 500。
// 基线安装是 bootstrap/seed 类跨租户任务，必须走显式 system context（带审计）。
func TestTenantService_CreateTenant_EnqueueSurvivesTenantWriteGuard(t *testing.T) {
	client, service, _ := setupTenantTest(t)
	defer client.Close()
	operatorCtx := tenantctx.WithTenantID(context.Background(), 55)

	_, err := client.OperationalCommand.Create().
		SetTenantID(1).SetCommandType("guard-probe").SetAggregateType("tenant").
		SetAggregateID(1).SetIdempotencyKey("guard-probe").Save(operatorCtx)
	require.ErrorContains(t, err, "cross-tenant insert blocked", "护栏必须在位，否则本测试无意义")

	created, err := service.CreateTenant(operatorCtx, &dto.CreateTenantRequest{
		Name: "Guarded Tenant", Code: "GUARDED-TENANT", Type: "standard",
	})
	require.NoError(t, err, "基线安装命令的入队必须通过租户写护栏")

	command, err := client.OperationalCommand.Query().Only(context.Background())
	require.NoError(t, err)
	assert.Equal(t, commandbus.CommandTenantBootstrapInstall, command.CommandType)
	assert.Equal(t, created.ID, command.TenantID, "命令归属目标租户")
	assert.Equal(t, created.ID, command.AggregateID)
}

// 产品基线安装的归属账号（system-baseline-*）不可登录、只是模板行审计归属：
// 不得阻止租户删除，否则开通过基线的租户永远删不掉；真实用户仍必须阻止。
func TestTenantService_DeleteTenant_IgnoresBaselineSystemAccount(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	created, err := service.CreateTenant(ctx, &dto.CreateTenantRequest{
		Name: "Deletable", Code: "DELETABLE-TENANT", Type: "standard",
	})
	require.NoError(t, err)
	_, err = client.User.Create().
		SetUsername(BaselineSystemAccountPrefix + strconv.Itoa(created.ID)).
		SetEmail(BaselineSystemAccountPrefix + strconv.Itoa(created.ID) + "@tenant.invalid").
		SetName("系统基线账号").SetPasswordHash("!").
		SetRole(user.RoleEndUser).SetActive(false).SetTenantID(created.ID).Save(ctx)
	require.NoError(t, err)

	require.NoError(t, service.DeleteTenant(ctx, created.ID), "基线归属账号不得阻止删除")

	kept, err := service.CreateTenant(ctx, &dto.CreateTenantRequest{
		Name: "Kept", Code: "KEPT-TENANT", Type: "standard",
	})
	require.NoError(t, err)
	_, err = client.User.Create().
		SetUsername("real-user-" + strconv.Itoa(kept.ID)).
		SetEmail("real-user-" + strconv.Itoa(kept.ID) + "@example.com").
		SetName("真实用户").SetPasswordHash("x").
		SetRole(user.RoleEndUser).SetActive(true).SetTenantID(kept.ID).Save(ctx)
	require.NoError(t, err)

	require.ErrorContains(t, service.DeleteTenant(ctx, kept.ID), "租户下还有用户", "真实用户仍必须阻止删除")
}

func TestTenantService_CreateTenant_RollsBackWhenEnqueueFails(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	enqueueErr := errors.New("injected enqueue failure")
	client.OperationalCommand.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
			if mutation.Op() == ent.OpCreate {
				return nil, enqueueErr
			}
			return next.Mutate(ctx, mutation)
		})
	})

	_, err := service.CreateTenant(ctx, &dto.CreateTenantRequest{
		Name: "Rollback Tenant", Code: "ROLLBACK-TENANT", Type: "standard",
	})
	require.ErrorIs(t, err, enqueueErr)

	_, err = client.Tenant.Query().Where(tenant.CodeEQ("ROLLBACK-TENANT")).Only(ctx)
	require.True(t, ent.IsNotFound(err), "入队失败必须连同租户创建一起回滚")
	commands, err := client.OperationalCommand.Query().Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, commands)
}

func TestTenantService_CreateTenant_Success(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	req := &dto.CreateTenantRequest{
		Name: "测试公司",
		Code: "TEST-COMP",
		Type: "standard",
	}

	tenant, err := service.CreateTenant(ctx, req)
	require.NoError(t, err)
	assert.NotNil(t, tenant)
	assert.Equal(t, req.Name, tenant.Name)
	assert.Equal(t, req.Code, tenant.Code)
	assert.Equal(t, "active", tenant.Status)
}

func TestTenantService_CreateTenant_WithDomain(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	domain := "test-company.com"
	req := &dto.CreateTenantRequest{
		Name:   "测试公司",
		Code:   "TEST-DOMAIN",
		Type:   "standard",
		Domain: &domain,
	}

	tenant, err := service.CreateTenant(ctx, req)
	require.NoError(t, err)
	assert.NotNil(t, tenant)
	assert.Equal(t, domain, tenant.Domain)
}

func TestTenantService_CreateTenant_DuplicateCode(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	req := &dto.CreateTenantRequest{
		Name: "第一个租户",
		Code: "DUP-CODE",
		Type: "standard",
	}

	_, err := service.CreateTenant(ctx, req)
	require.NoError(t, err)

	// 尝试创建相同代码的租户
	req2 := &dto.CreateTenantRequest{
		Name: "第二个租户",
		Code: "DUP-CODE",
		Type: "standard",
	}

	_, err = service.CreateTenant(ctx, req2)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "租户代码已存在")
}

func TestTenantService_CreateTenant_WithExpiry(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	expiresAt := time.Now().Add(30 * 24 * time.Hour) // 30天后过期
	req := &dto.CreateTenantRequest{
		Name:      "试用租户",
		Code:      "TRIAL-001",
		Type:      "msp",
		ExpiresAt: &expiresAt,
	}

	tenant, err := service.CreateTenant(ctx, req)
	require.NoError(t, err)
	assert.NotNil(t, tenant)
	assert.NotNil(t, tenant.ExpiresAt)
}

// ==================== 获取租户测试 ====================

func TestTenantService_GetTenantByCode_Success(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	req := &dto.CreateTenantRequest{
		Name: "测试租户",
		Code: "GET-BY-CODE",
		Type: "standard",
	}

	_, err := service.CreateTenant(ctx, req)
	require.NoError(t, err)

	tenant, err := service.GetTenantByCode(ctx, "GET-BY-CODE")
	require.NoError(t, err)
	assert.Equal(t, "测试租户", tenant.Name)
}

func TestTenantService_GetTenantByCode_NotFound(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	_, err := service.GetTenantByCode(ctx, "NOT-EXIST")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "租户不存在")
}

func TestTenantService_GetTenant_Success(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	req := &dto.CreateTenantRequest{
		Name: "测试租户",
		Code: "GET-BY-ID",
		Type: "standard",
	}

	created, err := service.CreateTenant(ctx, req)
	require.NoError(t, err)

	tenant, err := service.GetTenant(ctx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, created.ID, tenant.ID)
	assert.Equal(t, "测试租户", tenant.Name)
}

func TestTenantService_GetTenant_NotFound(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	_, err := service.GetTenant(ctx, 99999)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "租户不存在")
}

// ==================== 更新租户状态测试 ====================

func TestTenantService_UpdateTenantStatus_Success(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	req := &dto.CreateTenantRequest{
		Name: "状态测试租户",
		Code: "STATUS-TEST",
		Type: "standard",
	}

	tenant, err := service.CreateTenant(ctx, req)
	require.NoError(t, err)

	err = service.UpdateTenantStatus(ctx, tenant.ID, "suspended")
	require.NoError(t, err)

	// 验证状态已更新
	updated, err := service.GetTenant(ctx, tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, "suspended", updated.Status)
}

// ==================== 列出租户测试 ====================

func TestTenantService_ListTenants_Success(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	// 创建多个租户
	for i := 0; i < 5; i++ {
		req := &dto.CreateTenantRequest{
			Name: fmt.Sprintf("租户%d", i),
			Code: fmt.Sprintf("LIST-%03d", i),
			Type: "standard",
		}
		_, err := service.CreateTenant(ctx, req)
		require.NoError(t, err)
	}

	req := &dto.ListTenantsRequest{
		Page:     1,
		PageSize: 10,
	}

	tenants, total, err := service.ListTenants(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	assert.Len(t, tenants, 5)
}

func TestTenantService_ListTenants_Pagination(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	// 创建15个租户
	for i := 0; i < 15; i++ {
		req := &dto.CreateTenantRequest{
			Name: fmt.Sprintf("分页租户%d", i),
			Code: fmt.Sprintf("PAGE-%03d", i),
			Type: "standard",
		}
		_, err := service.CreateTenant(ctx, req)
		require.NoError(t, err)
	}

	// 测试第一页
	req := &dto.ListTenantsRequest{
		Page:     1,
		PageSize: 10,
	}

	tenants, total, err := service.ListTenants(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, 15, total)
	assert.Len(t, tenants, 10)

	// 测试第二页
	req.Page = 2
	tenants, total, err = service.ListTenants(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, 15, total)
	assert.Len(t, tenants, 5)
}

func TestTenantService_ListTenants_FilterByStatus(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	// 创建租户并设置不同状态
	for i := 0; i < 3; i++ {
		req := &dto.CreateTenantRequest{
			Name: fmt.Sprintf("状态租户%d", i),
			Code: fmt.Sprintf("STATUS-F-%d", i),
			Type: "standard",
		}
		tenant, err := service.CreateTenant(ctx, req)
		require.NoError(t, err)

		if i == 1 {
			err = service.UpdateTenantStatus(ctx, tenant.ID, "suspended")
			require.NoError(t, err)
		}
	}

	req := &dto.ListTenantsRequest{
		Page:     1,
		PageSize: 10,
		Status:   "suspended",
	}

	tenants, total, err := service.ListTenants(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Len(t, tenants, 1)
}

func TestTenantService_ListTenants_FilterByType(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	// 创建不同类型的租户
	types := []string{"standard", "msp", "standard"}
	for i, tenantType := range types {
		req := &dto.CreateTenantRequest{
			Name: fmt.Sprintf("类型租户%d", i),
			Code: fmt.Sprintf("TYPE-F-%d", i),
			Type: tenantType,
		}
		_, err := service.CreateTenant(ctx, req)
		require.NoError(t, err)
	}

	req := &dto.ListTenantsRequest{
		Page:     1,
		PageSize: 10,
		Type:     "msp",
	}

	tenants, total, err := service.ListTenants(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Len(t, tenants, 1)
}

func TestTenantService_ListTenants_Search(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	// 创建租户
	domain := "branch.example.test"
	req1 := &dto.CreateTenantRequest{
		Domain: &domain,
		Name:   "科技公司",
		Code:   "TECH-CO",
		Type:   "standard",
	}
	_, err := service.CreateTenant(ctx, req1)
	require.NoError(t, err)

	req2 := &dto.CreateTenantRequest{
		Name: "金融公司",
		Code: "FIN-CO",
		Type: "standard",
	}
	_, err = service.CreateTenant(ctx, req2)
	require.NoError(t, err)

	// 搜索包含"科技"的租户
	req := &dto.ListTenantsRequest{
		Page:     1,
		PageSize: 10,
		Search:   "科技",
	}

	tenants, total, err := service.ListTenants(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Len(t, tenants, 1)
	assert.Equal(t, "科技公司", tenants[0].Name)
	req.Search = "branch.example"
	matches, n, err := service.ListTenants(ctx, req)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Len(t, matches, 1)
	require.Equal(t, domain, matches[0].Domain)
}

// ==================== 更新租户测试 ====================

func TestTenantService_UpdateTenant_Success(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	req := &dto.CreateTenantRequest{
		Name: "原名称",
		Code: "UPDATE-TEST",
		Type: "standard",
	}

	tenant, err := service.CreateTenant(ctx, req)
	require.NoError(t, err)

	newName := "新名称"
	newStatus := "suspended"
	updateReq := &dto.UpdateTenantRequest{
		Name:   &newName,
		Status: &newStatus,
	}

	updated, err := service.UpdateTenant(ctx, tenant.ID, updateReq)
	require.NoError(t, err)
	assert.Equal(t, newName, updated.Name)
	assert.Equal(t, newStatus, updated.Status)
}

func TestTenantService_UpdateTenant_NotFound(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	name := "测试"
	req := &dto.UpdateTenantRequest{
		Name: &name,
	}

	_, err := service.UpdateTenant(ctx, 99999, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "租户不存在")
}

func TestTenantService_UpdateTenant_PartialUpdate(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	req := &dto.CreateTenantRequest{
		Name: "原名称",
		Code: "PARTIAL-TEST",
		Type: "standard",
	}

	tenant, err := service.CreateTenant(ctx, req)
	require.NoError(t, err)

	// 只更新名称
	newName := "仅更新名称"
	updateReq := &dto.UpdateTenantRequest{
		Name: &newName,
	}

	updated, err := service.UpdateTenant(ctx, tenant.ID, updateReq)
	require.NoError(t, err)
	assert.Equal(t, newName, updated.Name)
	assert.Equal(t, "active", updated.Status) // 状态保持不变
}

// ==================== 删除租户测试 ====================

func TestTenantService_DeleteTenant_Success(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	req := &dto.CreateTenantRequest{
		Name: "待删除租户",
		Code: "DEL-TEST",
		Type: "standard",
	}

	tenant, err := service.CreateTenant(ctx, req)
	require.NoError(t, err)

	err = service.DeleteTenant(ctx, tenant.ID)
	require.NoError(t, err)

	// 软删除：记录保留但 status="deleted",便于审计追溯。
	got, err := service.GetTenant(ctx, tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, "deleted", got.Status,
		"软删除后记录必须保留且 status=deleted,不能从数据库消失")
}

func TestTenantService_DeleteTenant_NotFound(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	err := service.DeleteTenant(ctx, 99999)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "租户不存在")
}

func TestTenantService_DeleteTenant_WithUsers(t *testing.T) {
	client, service, ctx := setupTenantTest(t)
	defer client.Close()

	// 创建租户
	req := &dto.CreateTenantRequest{
		Name: "有用户租户",
		Code: "HAS-USERS",
		Type: "standard",
	}

	tenant, err := service.CreateTenant(ctx, req)
	require.NoError(t, err)

	// 创建用户
	_, err = client.User.Create().
		SetUsername("testuser").
		SetEmail("test@example.com").
		SetName("Test User").
		SetPasswordHash("hash").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// 尝试删除有用户的租户
	err = service.DeleteTenant(ctx, tenant.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "租户下还有用户")
}
