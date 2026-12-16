package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/hook"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/incidentalert"
	"itsm-backend/ent/incidentevent"
	"itsm-backend/ent/incidentmetric"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/ent/problem"
	"itsm-backend/ent/slastate"
	"itsm-backend/internal/commandbus"
	"itsm-backend/service/sla"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// ==================== 测试设置辅助函数 ====================

func setupIncidentTest(t *testing.T) (*ent.Client, *IncidentService, context.Context) {
	client := enttest.Open(t, "sqlite3", testDSN())
	logger := zaptest.NewLogger(t).Sugar()
	service := NewIncidentService(client, logger, nil)
	ctx := context.Background()
	return client, service, ctx
}

func createIncidentTestTenant(ctx context.Context, client *ent.Client, suffix string) (*ent.Tenant, error) {
	return client.Tenant.Create().
		SetName("Test Tenant " + suffix).
		SetCode("test" + suffix).
		SetDomain("test" + suffix + ".com").
		SetStatus("active").
		Save(ctx)
}

func createIncidentTestUser(ctx context.Context, client *ent.Client, tenantID int, suffix string) (*ent.User, error) {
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

// ==================== 创建事件测试 ====================

func TestIncidentService_CreateIncident_Success(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	// 创建测试租户和用户
	testTenant, err := createIncidentTestTenant(ctx, client, "create")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "create")
	require.NoError(t, err)

	// 测试创建事件
	req := &dto.CreateIncidentRequest{
		Title:       "测试事件",
		Description: "这是一个测试事件的描述",
		Priority:    "high",
		Severity:    "medium",
		Category:    "performance",
		Source:      "manual",
	}

	response, err := service.CreateIncident(ctx, req, testTenant.ID, testUser.ID)
	require.NoError(t, err)
	assert.NotNil(t, response)
	assert.Equal(t, req.Title, response.Title)
	assert.Equal(t, req.Priority, response.Priority)
	assert.Equal(t, req.Severity, response.Severity)
	assert.Equal(t, "new", response.Status)
	assert.Nil(t, response.AssigneeID)
	assert.Nil(t, response.ConfigurationItemID)
	assert.NotEmpty(t, response.IncidentNumber)
	assert.Contains(t, response.IncidentNumber, "INC-")
	assert.Equal(t, testTenant.ID, response.TenantID)
}

func TestIncidentService_CreateIncidentPersistsWorkflowCommand(t *testing.T) {
	client, incidentService, ctx := setupIncidentTest(t)
	defer client.Close()
	incidentService.EnableWorkflowOutbox()
	incidentService.EnableRulesOutbox()
	tenant, err := createIncidentTestTenant(ctx, client, "outbox")
	require.NoError(t, err)
	user, err := createIncidentTestUser(ctx, client, tenant.ID, "outbox")
	require.NoError(t, err)

	response, err := incidentService.CreateIncident(ctx, &dto.CreateIncidentRequest{
		Title: "数据库不可用", Description: "生产告警", Priority: "high", Severity: "high", Category: "database", Source: "monitoring",
	}, tenant.ID, user.ID)
	require.NoError(t, err)
	workflowCmd, err := client.OperationalCommand.Query().Where(
		operationalcommand.TenantIDEQ(tenant.ID),
		operationalcommand.CommandTypeEQ(commandbus.CommandStartBPMN),
		operationalcommand.AggregateTypeEQ("incident"),
		operationalcommand.AggregateIDEQ(response.ID),
	).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "pending", workflowCmd.Status)
	rulesCmd, err := client.OperationalCommand.Query().Where(
		operationalcommand.TenantIDEQ(tenant.ID),
		operationalcommand.CommandTypeEQ(commandbus.CommandExecuteIncidentRules),
		operationalcommand.AggregateIDEQ(response.ID),
	).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "pending", rulesCmd.Status)
}

func TestIncidentService_CreateFromEmailIsIdempotentAndRechecksContract(t *testing.T) {
	client, incidentService, ctx := setupIncidentTest(t)
	defer client.Close()
	tenant, err := createIncidentTestTenant(ctx, client, "email")
	require.NoError(t, err)
	reporter, err := createIncidentTestUser(ctx, client, tenant.ID, "email")
	require.NoError(t, err)
	customer := client.ServiceCustomer.Create().SetTenantID(tenant.ID).SetName("客户").SetNormalizedName("客户").SaveX(ctx)
	contract := client.SupportContract.Create().SetTenantID(tenant.ID).SetCustomerID(customer.ID).
		SetContractNumber("SUP-1").SetNormalizedContractNumber("sup1").SetStatus("active").SaveX(ctx)
	conversation := client.EmailConversation.Create().SetTenantID(tenant.ID).SetConversationToken("email-token").SaveX(ctx)

	command := EmailIncidentCommand{ConversationID: conversation.ID, SupportContractID: contract.ID, ReporterUserID: reporter.ID, Title: "线路中断", Description: "MPLS down"}
	created, err := incidentService.CreateFromEmail(ctx, tenant.ID, command)
	require.NoError(t, err)
	require.True(t, created.IsAutomated)
	require.Equal(t, "email", created.Source)
	require.NotNil(t, created.EmailConversationID)

	again, err := incidentService.CreateFromEmail(ctx, tenant.ID, command)
	require.NoError(t, err)
	require.Equal(t, created.ID, again.ID)

	otherConversation := client.EmailConversation.Create().SetTenantID(tenant.ID).SetConversationToken("email-token-2").SaveX(ctx)
	client.SupportContract.UpdateOneID(contract.ID).SetStatus("terminated").SaveX(ctx)
	command.ConversationID = otherConversation.ID
	_, err = incidentService.CreateFromEmail(ctx, tenant.ID, command)
	require.ErrorIs(t, err, ErrEmailContractNotActive)
}

func TestIncidentService_CreateIncident_WithOptionalFields(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "optional")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "optional")
	require.NoError(t, err)

	assignee, err := createIncidentTestUser(ctx, client, testTenant.ID, "assignee")
	require.NoError(t, err)

	detectedAt := time.Now().Add(-1 * time.Hour)

	req := &dto.CreateIncidentRequest{
		Title:       "带可选字段的事件",
		Description: "描述",
		Priority:    "critical",
		Severity:    "high",
		Category:    "security",
		Subcategory: "intrusion",
		AssigneeID:  &assignee.ID,
		Source:      "monitoring",
		DetectedAt:  &detectedAt,
		Metadata: map[string]interface{}{
			"source_ip": "192.168.1.100",
			"alert_id":  "ALT-001",
			"automated": true,
		},
	}

	response, err := service.CreateIncident(ctx, req, testTenant.ID, testUser.ID)
	require.NoError(t, err)
	assert.NotNil(t, response)
	assert.Equal(t, "security", response.Category)
	assert.NotNil(t, response.AssigneeID)
	assert.Equal(t, assignee.ID, *response.AssigneeID)
}

func TestIncidentService_CreateIncidentRejectsCrossTenantAssigneeAtomically(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()
	tenantA, err := createIncidentTestTenant(ctx, client, "create-boundary-a")
	require.NoError(t, err)
	tenantB, err := createIncidentTestTenant(ctx, client, "create-boundary-b")
	require.NoError(t, err)
	reporter, err := createIncidentTestUser(ctx, client, tenantA.ID, "create-boundary-a")
	require.NoError(t, err)
	foreignAssignee, err := createIncidentTestUser(ctx, client, tenantB.ID, "create-boundary-b")
	require.NoError(t, err)

	_, err = service.CreateIncident(ctx, &dto.CreateIncidentRequest{
		Title: "Cross tenant assignment", AssigneeID: &foreignAssignee.ID,
	}, tenantA.ID, reporter.ID)
	require.ErrorContains(t, err, "assignee not found or inactive")
	count, err := client.Incident.Query().Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, count)
	eventCount, err := client.IncidentEvent.Query().Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, eventCount)
}

// ==================== 获取事件测试 ====================

func TestIncidentService_GetIncident_Success(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "get")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "get")
	require.NoError(t, err)

	// 创建测试事件
	testIncident, err := client.Incident.Create().
		SetTitle("Test Incident").
		SetDescription("Test description").
		SetStatus("new").
		SetPriority("high").
		SetSeverity("medium").
		SetIncidentNumber("INC-202401-000001").
		SetReporterID(testUser.ID).
		SetTenantID(testTenant.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 测试获取事件
	response, err := service.GetIncident(ctx, testIncident.ID, testTenant.ID)
	require.NoError(t, err)
	assert.Equal(t, testIncident.ID, response.ID)
	assert.Equal(t, testIncident.Title, response.Title)
	assert.Equal(t, testIncident.Status, response.Status)
}

func TestIncidentService_GetIncident_NotFound(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "notfound")
	require.NoError(t, err)

	// 测试获取不存在的事件
	_, err = service.GetIncident(ctx, 99999, testTenant.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "incident not found")
}

func TestIncidentService_GetIncident_TenantMismatch(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant1, err := createIncidentTestTenant(ctx, client, "tenant1")
	require.NoError(t, err)

	testTenant2, err := createIncidentTestTenant(ctx, client, "tenant2")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant1.ID, "tenant")
	require.NoError(t, err)

	// 在 tenant1 下创建事件
	testIncident, err := client.Incident.Create().
		SetTitle("Test Incident").
		SetDescription("Test description").
		SetStatus("new").
		SetPriority("high").
		SetSeverity("medium").
		SetIncidentNumber("INC-TENANT-001").
		SetReporterID(testUser.ID).
		SetTenantID(testTenant1.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 尝试用 tenant2 获取事件，应该失败
	_, err = service.GetIncident(ctx, testIncident.ID, testTenant2.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "incident not found")
}

func TestIncidentService_AssignIncident_ValidatesAssigneeAndReturnsUpdatedIncident(t *testing.T) {
	client, incidentService, ctx := setupIncidentTest(t)
	defer client.Close()

	tenant, err := createIncidentTestTenant(ctx, client, "assign")
	require.NoError(t, err)
	reporter, err := createIncidentTestUser(ctx, client, tenant.ID, "assign-reporter")
	require.NoError(t, err)
	assignee, err := createIncidentTestUser(ctx, client, tenant.ID, "assign-agent")
	require.NoError(t, err)

	incidentEntity, err := client.Incident.Create().
		SetTitle("Assign incident").
		SetDescription("desc").
		SetStatus("new").
		SetPriority("high").
		SetSeverity("medium").
		SetIncidentNumber("INC-ASSIGN-001").
		SetReporterID(reporter.ID).
		SetTenantID(tenant.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	response, err := incidentService.AssignIncident(ctx, incidentEntity.ID, assignee.ID, tenant.ID)
	require.NoError(t, err)
	require.NotNil(t, response.AssigneeID)
	assert.Equal(t, assignee.ID, *response.AssigneeID)
	assert.Equal(t, incidentEntity.Version+1, response.Version)

	otherTenant, err := createIncidentTestTenant(ctx, client, "assign-other")
	require.NoError(t, err)
	otherUser, err := createIncidentTestUser(ctx, client, otherTenant.ID, "assign-other")
	require.NoError(t, err)
	_, err = incidentService.AssignIncident(ctx, incidentEntity.ID, otherUser.ID, tenant.ID)
	require.ErrorContains(t, err, "assignee not found or inactive")

	inactive, err := createIncidentTestUser(ctx, client, tenant.ID, "assign-inactive")
	require.NoError(t, err)
	_, err = inactive.Update().SetActive(false).Save(ctx)
	require.NoError(t, err)
	_, err = incidentService.AssignIncident(ctx, incidentEntity.ID, inactive.ID, tenant.ID)
	require.ErrorContains(t, err, "assignee not found or inactive")
}

// ==================== 列出事件测试 ====================

func TestIncidentService_ListIncidents_Pagination(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "list")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "list")
	require.NoError(t, err)

	// 创建多个测试事件
	for i := 0; i < 15; i++ {
		_, err := client.Incident.Create().
			SetTitle(fmt.Sprintf("Test Incident %d", i+1)).
			SetDescription("Test description").
			SetStatus("new").
			SetPriority("medium").
			SetSeverity("low").
			SetIncidentNumber(fmt.Sprintf("INC-LIST-%03d", i+1)).
			SetReporterID(testUser.ID).
			SetTenantID(testTenant.ID).
			SetDetectedAt(time.Now()).
			Save(ctx)
		require.NoError(t, err)
	}

	// 测试第一页
	responses, total, err := service.ListIncidents(ctx, testTenant.ID, 1, 10, map[string]interface{}{})
	require.NoError(t, err)
	assert.Equal(t, 15, total)
	assert.Len(t, responses, 10)

	// 测试第二页
	responses, total, err = service.ListIncidents(ctx, testTenant.ID, 2, 10, map[string]interface{}{})
	require.NoError(t, err)
	assert.Equal(t, 15, total)
	assert.Len(t, responses, 5)
}

func TestIncidentService_ListIncidents_Filters(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "filter")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "filter")
	require.NoError(t, err)

	// 创建不同状态和优先级的事件
	statuses := []string{"new", "in_progress", "resolved"}
	priorities := []string{"low", "medium", "high"}

	for i, status := range statuses {
		for j, priority := range priorities {
			_, err := client.Incident.Create().
				SetTitle(fmt.Sprintf("Incident %s-%s", status, priority)).
				SetDescription("Test description").
				SetStatus(status).
				SetPriority(priority).
				SetSeverity("medium").
				SetIncidentNumber(fmt.Sprintf("INC-FLT-%d%d", i, j)).
				SetReporterID(testUser.ID).
				SetTenantID(testTenant.ID).
				SetDetectedAt(time.Now()).
				Save(ctx)
			require.NoError(t, err)
		}
	}

	// 测试状态过滤
	responses, total, err := service.ListIncidents(ctx, testTenant.ID, 1, 10, map[string]interface{}{
		"status": "new",
	})
	require.NoError(t, err)
	assert.Equal(t, 3, total) // 3 个优先级 × 1 个状态
	assert.Len(t, responses, 3)

	// 测试优先级过滤
	_, total, err = service.ListIncidents(ctx, testTenant.ID, 1, 10, map[string]interface{}{
		"priority": "high",
	})
	require.NoError(t, err)
	assert.Equal(t, 3, total) // 3 个状态 × 1 个优先级

	// 测试组合过滤
	_, total, err = service.ListIncidents(ctx, testTenant.ID, 1, 10, map[string]interface{}{
		"status":   "in_progress",
		"priority": "high",
	})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
}

// TestIncidentService_ListIncidents_MajorIncidentFilter 验证 NOC 工作台依赖的
// is_major_incident 过滤：只返回重大事件，传 false 时反向过滤，未传时不过滤。
func TestIncidentService_ListIncidents_MajorIncidentFilter(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "major")
	require.NoError(t, err)
	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "major")
	require.NoError(t, err)

	for i, isMajor := range []bool{true, false, false} {
		_, err := client.Incident.Create().
			SetTitle(fmt.Sprintf("Major filter incident %d", i)).
			SetDescription("test").
			SetStatus("in_progress").
			SetPriority("high").
			SetSeverity("critical").
			SetIsMajorIncident(isMajor).
			SetIncidentNumber(fmt.Sprintf("INC-MAJ-%d", i)).
			SetReporterID(testUser.ID).
			SetTenantID(testTenant.ID).
			SetDetectedAt(time.Now()).
			Save(ctx)
		require.NoError(t, err)
	}

	_, total, err := service.ListIncidents(ctx, testTenant.ID, 1, 10, map[string]interface{}{
		"is_major_incident": true,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, total, "只应返回 1 条重大事件")

	_, total, err = service.ListIncidents(ctx, testTenant.ID, 1, 10, map[string]interface{}{
		"is_major_incident": false,
	})
	require.NoError(t, err)
	assert.Equal(t, 2, total, "false 应反向过滤出非重大事件")

	_, total, err = service.ListIncidents(ctx, testTenant.ID, 1, 10, map[string]interface{}{})
	require.NoError(t, err)
	assert.Equal(t, 3, total, "未传参数时不应施加重大事件过滤")
}

func TestIncidentService_ListIncidents_KeywordSearch(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "search")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "search")
	require.NoError(t, err)

	// 创建带有关键词的事件
	_, err = client.Incident.Create().
		SetTitle("数据库连接失败").
		SetDescription("生产环境数据库无法连接").
		SetStatus("new").
		SetPriority("critical").
		SetSeverity("high").
		SetIncidentNumber("INC-DB-001").
		SetReporterID(testUser.ID).
		SetTenantID(testTenant.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.Incident.Create().
		SetTitle("网络延迟问题").
		SetDescription("用户反馈网络响应缓慢").
		SetStatus("new").
		SetPriority("medium").
		SetSeverity("medium").
		SetIncidentNumber("INC-NET-001").
		SetReporterID(testUser.ID).
		SetTenantID(testTenant.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 搜索关键词 "数据库"
	responses, total, err := service.ListIncidents(ctx, testTenant.ID, 1, 10, map[string]interface{}{
		"keyword": "数据库",
	})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Contains(t, responses[0].Title, "数据库")

	// 搜索关键词 "网络"
	responses, total, err = service.ListIncidents(ctx, testTenant.ID, 1, 10, map[string]interface{}{
		"keyword": "网络",
	})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Contains(t, responses[0].Title, "网络")
}

// ==================== 更新事件测试 ====================

func TestIncidentService_UpdateIncident_Success(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "update")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "update")
	require.NoError(t, err)

	testIncident, err := client.Incident.Create().
		SetTitle("Original Title").
		SetDescription("Original description").
		SetStatus("new").
		SetPriority("low").
		SetSeverity("low").
		SetIncidentNumber("INC-UPD-001").
		SetReporterID(testUser.ID).
		SetTenantID(testTenant.ID).
		SetVersion(1).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 测试更新
	newTitle := "Updated Title"
	newPriority := "high"

	response, err := service.UpdateIncident(ctx, testIncident.ID, &dto.UpdateIncidentRequest{
		Title:    &newTitle,
		Priority: &newPriority,
		Version:  0, // 跳过版本检查
	}, testTenant.ID)

	require.NoError(t, err)
	assert.Equal(t, newTitle, response.Title)
	assert.Equal(t, newPriority, response.Priority)
	assert.Equal(t, 2, response.Version) // 版本号自动 +1
}

// ==================== 乐观锁版本控制测试 ====================

func TestIncidentService_UpdateIncident_VersionControl(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "version")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "version")
	require.NoError(t, err)

	testIncident, err := client.Incident.Create().
		SetTitle("Version Test").
		SetDescription("Test description").
		SetStatus("new").
		SetPriority("medium").
		SetSeverity("medium").
		SetIncidentNumber("INC-VER-001").
		SetReporterID(testUser.ID).
		SetTenantID(testTenant.ID).
		SetVersion(1).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	t.Run("版本匹配时更新成功", func(t *testing.T) {
		newTitle := "Updated with correct version"
		response, err := service.UpdateIncident(ctx, testIncident.ID, &dto.UpdateIncidentRequest{
			Title:   &newTitle,
			Version: 1, // 匹配当前版本
		}, testTenant.ID)

		require.NoError(t, err)
		assert.Equal(t, newTitle, response.Title)
		assert.Equal(t, 2, response.Version) // 版本号自动 +1
	})

	t.Run("版本不匹配时返回冲突错误", func(t *testing.T) {
		// 当前版本应该是 2
		newTitle := "Should fail"
		_, err := service.UpdateIncident(ctx, testIncident.ID, &dto.UpdateIncidentRequest{
			Title:   &newTitle,
			Version: 1, // 使用旧版本号
		}, testTenant.ID)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "版本冲突")

		// 检查是否是 VersionConflictError 类型
		var conflictErr *common.VersionConflictError
		assert.ErrorAs(t, err, &conflictErr)
		assert.Equal(t, testIncident.ID, conflictErr.ResourceID)
		assert.Equal(t, 1, conflictErr.CurrentVersion)
		assert.Equal(t, 2, conflictErr.ServerVersion)
	})

	t.Run("Force死字段已删除_旧版本号恒被版本锁拦截", func(t *testing.T) {
		// P2 #27：DTO 的 Force 死字段已删除（无 HTTP 链路可达 + force-update 权限
		// 从未授予任何角色），版本乐观锁恒生效——旧版本号必须稳定返回冲突。
		newTitle := "Force Update"
		_, err := service.UpdateIncident(ctx, testIncident.ID, &dto.UpdateIncidentRequest{
			Title:   &newTitle,
			Version: 1, // 旧版本号
		}, testTenant.ID)
		require.Error(t, err)
		var conflictErr *common.VersionConflictError
		require.ErrorAs(t, err, &conflictErr)
	})

	t.Run("Version=0 跳过版本检查", func(t *testing.T) {
		newTitle := "No Version Check"
		response, err := service.UpdateIncident(ctx, testIncident.ID, &dto.UpdateIncidentRequest{
			Title:   &newTitle,
			Version: 0, // 跳过版本检查
		}, testTenant.ID)

		require.NoError(t, err)
		assert.Equal(t, newTitle, response.Title)
	})
}

// ==================== 状态转换测试 ====================

func TestIncidentService_UpdateIncident_StatusTransition(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "status")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "status")
	require.NoError(t, err)

	t.Run("有效状态转换 new -> in_progress", func(t *testing.T) {
		testIncident, err := client.Incident.Create().
			SetTitle("Status Test 1").
			SetDescription("Test description").
			SetStatus("new").
			SetPriority("medium").
			SetSeverity("medium").
			SetIncidentNumber("INC-ST-001").
			SetReporterID(testUser.ID).
			SetTenantID(testTenant.ID).
			SetDetectedAt(time.Now()).
			Save(ctx)
		require.NoError(t, err)

		newStatus := "in_progress"
		response, err := service.UpdateIncident(ctx, testIncident.ID, &dto.UpdateIncidentRequest{
			Status:  &newStatus,
			Version: 0,
		}, testTenant.ID)

		require.NoError(t, err)
		assert.Equal(t, newStatus, response.Status)
	})

	t.Run("有效状态转换 in_progress -> resolved", func(t *testing.T) {
		testIncident, err := client.Incident.Create().
			SetTitle("Status Test 2").
			SetDescription("Test description").
			SetStatus("in_progress").
			SetPriority("medium").
			SetSeverity("medium").
			SetIncidentNumber("INC-ST-002").
			SetReporterID(testUser.ID).
			SetTenantID(testTenant.ID).
			SetDetectedAt(time.Now()).
			Save(ctx)
		require.NoError(t, err)

		// resolved/closed 必须通过专用动作而非 UpdateIncident 状态字段完成
		err = service.ResolveIncident(ctx, testIncident.ID, testUser.ID, testTenant.ID, "resolved via dedicated action", "root cause")
		require.NoError(t, err)

		updated, err := client.Incident.Get(ctx, testIncident.ID)
		require.NoError(t, err)
		assert.Equal(t, "resolved", updated.Status)
		assert.NotNil(t, updated.ResolvedAt)
	})

	t.Run("有效状态转换 resolved -> closed", func(t *testing.T) {
		resolvedAt := time.Now().Add(-1 * time.Hour)
		testIncident, err := client.Incident.Create().
			SetTitle("Status Test 3").
			SetDescription("Test description").
			SetStatus("resolved").
			SetPriority("medium").
			SetSeverity("medium").
			SetIncidentNumber("INC-ST-003").
			SetReporterID(testUser.ID).
			SetTenantID(testTenant.ID).
			SetDetectedAt(time.Now()).
			SetResolvedAt(resolvedAt).
			Save(ctx)
		require.NoError(t, err)

		err = service.CloseIncident(ctx, testIncident.ID, testUser.ID, testTenant.ID, "closed via dedicated action")
		require.NoError(t, err)

		updated, err := client.Incident.Get(ctx, testIncident.ID)
		require.NoError(t, err)
		assert.Equal(t, "closed", updated.Status)
		assert.NotNil(t, updated.ClosedAt)
	})

	t.Run("无效状态转换", func(t *testing.T) {
		testIncident, err := client.Incident.Create().
			SetTitle("Status Test 4").
			SetDescription("Test description").
			SetStatus("new").
			SetPriority("medium").
			SetSeverity("medium").
			SetIncidentNumber("INC-ST-004").
			SetReporterID(testUser.ID).
			SetTenantID(testTenant.ID).
			SetDetectedAt(time.Now()).
			Save(ctx)
		require.NoError(t, err)

		newStatus := "closed" // new 不能直接到 closed
		_, err = service.UpdateIncident(ctx, testIncident.ID, &dto.UpdateIncidentRequest{
			Status:  &newStatus,
			Version: 0,
		}, testTenant.ID)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid status transition")
	})

	t.Run("重开 resolved 事件必须走专用动作", func(t *testing.T) {
		incidentEntity, err := client.Incident.Create().
			SetTitle("Status Test 5").
			SetDescription("Test description").
			SetStatus("resolved").
			SetPriority("medium").
			SetSeverity("medium").
			SetIncidentNumber("INC-ST-005").
			SetReporterID(testUser.ID).
			SetTenantID(testTenant.ID).
			SetResolvedAt(time.Now()).
			SetDetectedAt(time.Now()).
			Save(ctx)
		require.NoError(t, err)

		newStatus := "in_progress"
		_, err = service.UpdateIncident(ctx, incidentEntity.ID, &dto.UpdateIncidentRequest{
			Status:  &newStatus,
			Version: 0,
		}, testTenant.ID)
		require.Error(t, err, "通用更新不得绕过专用重开动作（SLA 回写会失联）")
		assert.Contains(t, err.Error(), "dedicated reopen action")
	})

	t.Run("状态未变化不重写解决时间", func(t *testing.T) {
		resolvedAt := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
		incidentEntity, err := client.Incident.Create().
			SetTitle("Status Test 6").
			SetDescription("Test description").
			SetStatus("resolved").
			SetPriority("medium").
			SetSeverity("medium").
			SetIncidentNumber("INC-ST-006").
			SetReporterID(testUser.ID).
			SetTenantID(testTenant.ID).
			SetResolvedAt(resolvedAt).
			SetDetectedAt(time.Now()).
			Save(ctx)
		require.NoError(t, err)

		sameStatus := "resolved"
		newTitle := "改标题保留解决时间"
		_, err = service.UpdateIncident(ctx, incidentEntity.ID, &dto.UpdateIncidentRequest{
			Title:   &newTitle,
			Status:  &sameStatus,
			Version: 0,
		}, testTenant.ID)
		require.NoError(t, err)

		stored, err := client.Incident.Get(ctx, incidentEntity.ID)
		require.NoError(t, err)
		assert.True(t, stored.ResolvedAt.Equal(resolvedAt), "状态未变化的更新不得重写 resolved_at")
		assert.Equal(t, newTitle, stored.Title)
	})
}

func TestIncidentService_DedicatedLifecyclePersistsAuditAndTimestamps(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()
	tenant, err := createIncidentTestTenant(ctx, client, "dedicated-lifecycle")
	require.NoError(t, err)
	user, err := createIncidentTestUser(ctx, client, tenant.ID, "dedicated-lifecycle")
	require.NoError(t, err)
	entity, err := client.Incident.Create().
		SetTitle("Lifecycle incident").
		SetStatus("in_progress").
		SetPriority("high").
		SetSeverity("high").
		SetIncidentNumber("INC-LIFECYCLE-001").
		SetReporterID(user.ID).
		SetTenantID(tenant.ID).
		SetDetectedAt(time.Now().Add(-time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	require.NoError(t, service.ResolveIncident(ctx, entity.ID, user.ID, tenant.ID, "Restarted affected service", "Memory leak"))
	resolved, err := client.Incident.Get(ctx, entity.ID)
	require.NoError(t, err)
	assert.Equal(t, "resolved", resolved.Status)
	assert.False(t, resolved.ResolvedAt.IsZero())
	assert.Equal(t, "Memory leak", resolved.RootCause["rootCause"])
	require.NotEmpty(t, resolved.ResolutionSteps)
	assert.Equal(t, entity.Version+1, resolved.Version)

	require.NoError(t, service.CloseIncident(ctx, entity.ID, user.ID, tenant.ID, "Observed stable for 30 minutes"))
	closed, err := client.Incident.Get(ctx, entity.ID)
	require.NoError(t, err)
	assert.Equal(t, "closed", closed.Status)
	assert.False(t, closed.ClosedAt.IsZero())
	assert.Equal(t, resolved.Version+1, closed.Version)
	events, err := client.IncidentEvent.Query().Where(incidentevent.IncidentIDEQ(entity.ID)).All(ctx)
	require.NoError(t, err)
	assert.Len(t, events, 2)
}

func TestIncidentService_ResolveRollsBackWhenAuditEventFails(t *testing.T) {
	client, incidentService, ctx := setupIncidentTest(t)
	defer client.Close()
	tenant, err := createIncidentTestTenant(ctx, client, "lifecycle-rollback")
	require.NoError(t, err)
	reporter, err := createIncidentTestUser(ctx, client, tenant.ID, "lifecycle-rollback")
	require.NoError(t, err)
	entity, err := client.Incident.Create().SetTitle("Rollback incident").SetStatus("in_progress").
		SetPriority("high").SetSeverity("high").SetIncidentNumber("INC-ROLLBACK-001").
		SetReporterID(reporter.ID).SetTenantID(tenant.ID).SetDetectedAt(time.Now()).Save(ctx)
	require.NoError(t, err)

	err = incidentService.ResolveIncident(ctx, entity.ID, 999999, tenant.ID, "temporary recovery", "unknown")
	require.Error(t, err)
	unchanged, err := client.Incident.Get(ctx, entity.ID)
	require.NoError(t, err)
	assert.Equal(t, "in_progress", unchanged.Status)
	assert.True(t, unchanged.ResolvedAt.IsZero())
	count, err := client.IncidentEvent.Query().Where(incidentevent.IncidentIDEQ(entity.ID)).Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, count)
}

func TestIncidentService_ResolveRequiresResolutionAndStatusMachineFailsClosed(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()
	tenant, err := createIncidentTestTenant(ctx, client, "resolution-required")
	require.NoError(t, err)
	user, err := createIncidentTestUser(ctx, client, tenant.ID, "resolution-required")
	require.NoError(t, err)
	entity, err := client.Incident.Create().
		SetTitle("Resolution required").
		SetStatus("in_progress").
		SetPriority("medium").
		SetSeverity("medium").
		SetIncidentNumber("INC-RESOLUTION-REQUIRED").
		SetReporterID(user.ID).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	err = service.ResolveIncident(ctx, entity.ID, user.ID, tenant.ID, "  ", "")
	require.ErrorContains(t, err, "resolution is required")
	assert.False(t, isValidIncidentStatusTransition("legacy", "resolved"))
	assert.False(t, isValidIncidentStatusTransition("in_progress", "closed"))
}

func TestRootCauseAnalysisService_ConvertIncidentToProblemTransactionAndTenantIsolation(t *testing.T) {
	client, _, ctx := setupIncidentTest(t)
	defer client.Close()
	tenantA, err := createIncidentTestTenant(ctx, client, "convert-a")
	require.NoError(t, err)
	tenantB, err := createIncidentTestTenant(ctx, client, "convert-b")
	require.NoError(t, err)
	userA, err := createIncidentTestUser(ctx, client, tenantA.ID, "convert-a")
	require.NoError(t, err)
	userB, err := createIncidentTestUser(ctx, client, tenantB.ID, "convert-b")
	require.NoError(t, err)
	incidentEntity, err := client.Incident.Create().
		SetTitle("Repeated API outage").
		SetDescription("API repeatedly becomes unavailable").
		SetStatus("resolved").
		SetPriority("critical").
		SetSeverity("critical").
		SetCategory("application").
		SetIncidentNumber("INC-CONVERT-001").
		SetReporterID(userA.ID).
		SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)
	rootCauseService := NewRootCauseAnalysisService(client)

	_, err = rootCauseService.CreateProblemFromIncident(
		ctx, incidentEntity.ID, userB.ID, tenantB.ID, &dto.ConvertIncidentToProblemRequest{},
	)
	require.ErrorContains(t, err, "incident not found")
	count, err := client.Problem.Query().Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, count)

	created, err := rootCauseService.CreateProblemFromIncident(
		ctx, incidentEntity.ID, userA.ID, tenantA.ID,
		&dto.ConvertIncidentToProblemRequest{
			Title: "API stability problem", Description: "Recurring API availability degradation", RootCause: "Connection exhaustion",
		},
	)
	require.NoError(t, err)
	assert.Equal(t, tenantA.ID, created.TenantID)
	assert.Equal(t, "API stability problem", created.Title)
	assert.Equal(t, "Connection exhaustion", created.RootCause)
	linkedIncident, err := client.Problem.Query().Where(problem.IDEQ(created.ID)).QueryIncidents().Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, incidentEntity.ID, linkedIncident.ID)
	events, err := client.IncidentEvent.Query().Where(incidentevent.IncidentIDEQ(incidentEntity.ID)).All(ctx)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, tenantA.ID, events[0].TenantID)
}

// ==================== 删除事件测试 ====================

func TestIncidentService_DeleteIncident_Success(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "delete")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "delete")
	require.NoError(t, err)

	testIncident, err := client.Incident.Create().
		SetTitle("To Be Deleted").
		SetDescription("Test description").
		SetStatus("new").
		SetPriority("medium").
		SetSeverity("medium").
		SetIncidentNumber("INC-DEL-001").
		SetReporterID(testUser.ID).
		SetTenantID(testTenant.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 创建关联的事件记录
	_, err = client.IncidentEvent.Create().
		SetIncidentID(testIncident.ID).
		SetEventType("creation").
		SetEventName("事件创建").
		SetDescription("Test event created").
		SetStatus("active").
		SetSeverity("info").
		SetTenantID(testTenant.ID).
		SetOccurredAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 测试删除
	err = service.DeleteIncident(ctx, testIncident.ID, testTenant.ID)
	require.NoError(t, err)

	// 验证已软删除，标准查询不可见但审计数据仍保留
	stored, err := client.Incident.Get(ctx, testIncident.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.DeletedAt)
	_, err = service.GetIncident(ctx, testIncident.ID, testTenant.ID)
	require.ErrorContains(t, err, "incident not found")

	// 审计事件必须保留
	events, err := client.IncidentEvent.Query().
		Where(incidentevent.IncidentIDEQ(testIncident.ID)).
		All(ctx)
	require.NoError(t, err)
	assert.Len(t, events, 1)
}

func TestIncidentService_DeleteIncident_NotFound(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "delnotfound")
	require.NoError(t, err)

	// 测试删除不存在的事件
	err = service.DeleteIncident(ctx, 99999, testTenant.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "incident not found")
}

// TestIncidentService_DeleteIncident_CascadeTenantIsolation verifies that
// tenant 2 cannot delete an incident belonging to tenant 1 (cross-tenant access denied)
func TestIncidentService_DeleteIncident_CascadeTenantIsolation(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant1, err := createIncidentTestTenant(ctx, client, "cascade1")
	require.NoError(t, err)

	testTenant2, err := createIncidentTestTenant(ctx, client, "cascade2")
	require.NoError(t, err)

	testUser1, err := createIncidentTestUser(ctx, client, testTenant1.ID, "cascade1")
	require.NoError(t, err)

	testIncident, err := client.Incident.Create().
		SetTitle("Tenant 1 Incident").
		SetDescription("Should not be deletable by Tenant 2").
		SetStatus("new").
		SetPriority("medium").
		SetSeverity("medium").
		SetIncidentNumber("INC-CASCADE-001").
		SetReporterID(testUser1.ID).
		SetTenantID(testTenant1.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// Create cascade records (IncidentEvent, IncidentAlert, IncidentMetric)
	_, err = client.IncidentEvent.Create().
		SetIncidentID(testIncident.ID).
		SetEventType("creation").
		SetEventName("事件创建").
		SetDescription("Test event").
		SetStatus("active").
		SetSeverity("info").
		SetTenantID(testTenant1.ID).
		SetOccurredAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.IncidentAlert.Create().
		SetIncidentID(testIncident.ID).
		SetAlertType("warning").
		SetAlertName("Test Alert").
		SetMessage("Test alert message").
		SetStatus("triggered").
		SetSeverity("medium").
		SetTenantID(testTenant1.ID).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.IncidentMetric.Create().
		SetIncidentID(testIncident.ID).
		SetMetricType("test").
		SetMetricName("test_metric").
		SetMetricValue(100.0).
		SetTenantID(testTenant1.ID).
		Save(ctx)
	require.NoError(t, err)

	// Tenant 2 tries to delete Tenant 1's incident - should fail with cross-tenant error
	err = service.DeleteIncident(ctx, testIncident.ID, testTenant2.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cross-tenant access denied", "Expected cross-tenant access denied error")

	// Verify incident still exists (not deleted)
	incident, err := client.Incident.Get(ctx, testIncident.ID)
	require.NoError(t, err)
	assert.Equal(t, testTenant1.ID, incident.TenantID, "Incident should still belong to Tenant 1")

	// Verify cascade records still exist
	events, err := client.IncidentEvent.Query().Where(incidentevent.IncidentIDEQ(testIncident.ID)).All(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, events, "IncidentEvent should not be deleted")

	alerts, err := client.IncidentAlert.Query().Where(incidentalert.IncidentIDEQ(testIncident.ID)).All(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, alerts, "IncidentAlert should not be deleted")

	metrics, err := client.IncidentMetric.Query().Where(incidentmetric.IncidentIDEQ(testIncident.ID)).All(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, metrics, "IncidentMetric should not be deleted")
}

// ==================== 事件活动记录测试 ====================

func TestIncidentService_CreateIncidentEvent_Success(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "event")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "event")
	require.NoError(t, err)

	testIncident, err := client.Incident.Create().
		SetTitle("Event Test").
		SetDescription("Test description").
		SetStatus("new").
		SetPriority("medium").
		SetSeverity("medium").
		SetIncidentNumber("INC-EVT-001").
		SetReporterID(testUser.ID).
		SetTenantID(testTenant.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// 创建事件记录
	response, err := service.CreateIncidentEvent(ctx, &dto.CreateIncidentEventRequest{
		IncidentID:  testIncident.ID,
		EventType:   "status_change",
		EventName:   "状态变更",
		Description: "事件状态从 new 变更为 in_progress",
		Status:      "active",
		Severity:    "info",
		Source:      "system",
		Data: map[string]interface{}{
			"old_status": "new",
			"new_status": "in_progress",
		},
	}, testTenant.ID)

	require.NoError(t, err)
	assert.NotNil(t, response)
	assert.Equal(t, testIncident.ID, response.IncidentID)
	assert.Equal(t, "status_change", response.EventType)
	assert.Equal(t, "状态变更", response.EventName)
}

// TestIncidentService_CreateIncidentEvent_ActorBelongsToTenant 锁定活动操作者的租户归属校验。
//
// 2026-12-15 codex 审计 P1-06：请求体的 userId 此前直接落库为活动操作者，不校验
// 租户归属——活动可被归到任意用户（含其他租户用户 ID），破坏调查归因。
// 现在要求：传入的 userId 必须是本租户活跃用户。
func TestIncidentService_CreateIncidentEvent_ActorBelongsToTenant(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "actor")
	require.NoError(t, err)
	otherTenant, err := createIncidentTestTenant(ctx, client, "actor-other")
	require.NoError(t, err)

	ownUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "actor-own")
	require.NoError(t, err)
	// 另一个租户的用户：ID 存在，但不属于当前租户
	foreignUser, err := createIncidentTestUser(ctx, client, otherTenant.ID, "actor-foreign")
	require.NoError(t, err)
	// 本租户但已停用的用户
	inactiveUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "actor-inactive")
	require.NoError(t, err)
	_, err = client.User.UpdateOneID(inactiveUser.ID).SetActive(false).Save(ctx)
	require.NoError(t, err)

	testIncident, err := client.Incident.Create().
		SetTitle("Actor Test").
		SetDescription("desc").
		SetStatus("new").
		SetPriority("medium").
		SetSeverity("medium").
		SetIncidentNumber("INC-ACTOR-001").
		SetReporterID(ownUser.ID).
		SetTenantID(testTenant.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	newReq := func(userID *int) *dto.CreateIncidentEventRequest {
		return &dto.CreateIncidentEventRequest{
			IncidentID:  testIncident.ID,
			EventType:   "status_change",
			EventName:   "状态变更",
			Description: "desc",
			Status:      "active",
			Severity:    "info",
			Source:      "system",
			UserID:      userID,
		}
	}

	t.Run("本租户活跃用户可作为操作者", func(t *testing.T) {
		resp, err := service.CreateIncidentEvent(ctx, newReq(&ownUser.ID), testTenant.ID)
		require.NoError(t, err)
		require.NotNil(t, resp)
	})

	t.Run("跨租户用户不得作为操作者", func(t *testing.T) {
		_, err := service.CreateIncidentEvent(ctx, newReq(&foreignUser.ID), testTenant.ID)
		require.Error(t, err, "跨租户用户 ID 不得成为活动操作者")
	})

	t.Run("本租户停用用户不得作为操作者", func(t *testing.T) {
		_, err := service.CreateIncidentEvent(ctx, newReq(&inactiveUser.ID), testTenant.ID)
		require.Error(t, err, "已停用用户不得成为活动操作者")
	})

	t.Run("不传操作者时按系统活动落库", func(t *testing.T) {
		resp, err := service.CreateIncidentEvent(ctx, newReq(nil), testTenant.ID)
		require.NoError(t, err)
		require.NotNil(t, resp)
	})
}

// ==================== 事件统计测试 ====================

func TestIncidentService_GetIncidentStats(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "stats")
	require.NoError(t, err)

	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "stats")
	require.NoError(t, err)

	// 创建不同状态的事件
	statuses := []struct {
		status   string
		priority string
		severity string
		count    int
	}{
		{"new", "critical", "critical", 2},
		{"in_progress", "high", "high", 3},
		{"resolved", "medium", "medium", 4},
		{"closed", "low", "low", 1},
	}

	for _, s := range statuses {
		for i := 0; i < s.count; i++ {
			incidentBuilder := client.Incident.Create().
				SetTitle(fmt.Sprintf("Stats Test %s %d", s.status, i)).
				SetDescription("Test description").
				SetStatus(s.status).
				SetPriority(s.priority).
				SetSeverity(s.severity).
				SetIncidentNumber(fmt.Sprintf("INC-STATS-%s-%d", s.status, i)).
				SetReporterID(testUser.ID).
				SetTenantID(testTenant.ID).
				SetDetectedAt(time.Now())

			if s.status == "resolved" {
				incidentBuilder.SetResolvedAt(time.Now())
			} else if s.status == "closed" {
				incidentBuilder.SetResolvedAt(time.Now().Add(-1 * time.Hour))
				incidentBuilder.SetClosedAt(time.Now())
			}

			_, err := incidentBuilder.Save(ctx)
			require.NoError(t, err)
		}
	}

	// 获取统计
	stats, err := service.GetIncidentStats(ctx, testTenant.ID)
	require.NoError(t, err)
	assert.NotNil(t, stats)

	// 验证统计数据
	totalExpected := 2 + 3 + 4 + 1 // 10
	assert.Equal(t, totalExpected, stats.TotalIncidents)

	// open incidents = new + in_progress
	openExpected := 2 + 3 // 5
	assert.Equal(t, openExpected, stats.OpenIncidents)

	// critical incidents
	assert.Equal(t, 2, stats.CriticalIncidents)
}

// ==================== 升级为重大事件测试 ====================

func TestIncidentService_EscalateIncident_AtomicallyCreatesEventAndAlert(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()
	tenant, err := createIncidentTestTenant(ctx, client, "escalate")
	require.NoError(t, err)
	reporter, err := createIncidentTestUser(ctx, client, tenant.ID, "escalate")
	require.NoError(t, err)
	inc, err := client.Incident.Create().SetTitle("事件升级").SetDescription("desc").SetStatus("in_progress").
		SetPriority("high").SetSeverity("high").SetIncidentNumber("INC-ESCALATE-ATOMIC").
		SetReporterID(reporter.ID).SetTenantID(tenant.ID).SetDetectedAt(time.Now()).Save(ctx)
	require.NoError(t, err)

	response, err := service.EscalateIncident(ctx, &dto.IncidentEscalationRequest{
		IncidentID: inc.ID, EscalationLevel: 2, Reason: "影响范围扩大",
	}, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 2, response.EscalationLevel)
	updated, err := client.Incident.Get(ctx, inc.ID)
	require.NoError(t, err)
	require.Equal(t, 2, updated.EscalationLevel)
	events, err := client.IncidentEvent.Query().Where(incidentevent.IncidentIDEQ(inc.ID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, events)
	alerts, err := client.IncidentAlert.Query().Where(incidentalert.IncidentIDEQ(inc.ID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, alerts)
}

func TestIncidentService_EscalateIncident_RejectsResolvedState(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()
	tenant, err := createIncidentTestTenant(ctx, client, "escalateresolved")
	require.NoError(t, err)
	reporter, err := createIncidentTestUser(ctx, client, tenant.ID, "escalateresolved")
	require.NoError(t, err)
	inc, err := client.Incident.Create().SetTitle("已解决事件").SetDescription("desc").SetStatus("resolved").
		SetPriority("high").SetSeverity("high").SetIncidentNumber("INC-ESCALATE-RESOLVED").
		SetReporterID(reporter.ID).SetTenantID(tenant.ID).SetDetectedAt(time.Now()).Save(ctx)
	require.NoError(t, err)

	_, err = service.EscalateIncident(ctx, &dto.IncidentEscalationRequest{
		IncidentID: inc.ID, EscalationLevel: 2, Reason: "不应允许升级",
	}, tenant.ID)
	require.ErrorIs(t, err, ErrIncidentTerminal)
	unchanged, err := client.Incident.Get(ctx, inc.ID)
	require.NoError(t, err)
	require.Equal(t, 0, unchanged.EscalationLevel)
}

func TestIncidentService_EscalateIncident_RollsBackWhenAlertCreationFails(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()
	tenant, err := createIncidentTestTenant(ctx, client, "escalaterollback")
	require.NoError(t, err)
	reporter, err := createIncidentTestUser(ctx, client, tenant.ID, "escalaterollback")
	require.NoError(t, err)
	inc, err := client.Incident.Create().SetTitle("升级回滚").SetDescription("desc").SetStatus("in_progress").
		SetPriority("high").SetSeverity("high").SetIncidentNumber("INC-ESCALATE-ROLLBACK").
		SetReporterID(reporter.ID).SetTenantID(tenant.ID).SetDetectedAt(time.Now()).Save(ctx)
	require.NoError(t, err)
	client.IncidentAlert.Use(func(next ent.Mutator) ent.Mutator {
		return hook.IncidentAlertFunc(func(context.Context, *ent.IncidentAlertMutation) (ent.Value, error) {
			return nil, errors.New("injected alert persistence failure")
		})
	})

	_, err = service.EscalateIncident(ctx, &dto.IncidentEscalationRequest{
		IncidentID: inc.ID, EscalationLevel: 2, Reason: "触发事务回滚",
	}, tenant.ID)
	require.ErrorContains(t, err, "injected alert persistence failure")
	unchanged, err := client.Incident.Get(ctx, inc.ID)
	require.NoError(t, err)
	require.Equal(t, inc.Version, unchanged.Version)
	require.Equal(t, inc.EscalationLevel, unchanged.EscalationLevel)
	events, err := client.IncidentEvent.Query().Where(incidentevent.IncidentIDEQ(inc.ID)).Count(ctx)
	require.NoError(t, err)
	require.Zero(t, events)
	alerts, err := client.IncidentAlert.Query().Where(incidentalert.IncidentIDEQ(inc.ID)).Count(ctx)
	require.NoError(t, err)
	require.Zero(t, alerts)
}

func TestIncidentService_EscalateIncident_RejectsCrossTenantAndVersionConflict(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()
	tenantA, err := createIncidentTestTenant(ctx, client, "escalatescopea")
	require.NoError(t, err)
	tenantB, err := createIncidentTestTenant(ctx, client, "escalatescopeb")
	require.NoError(t, err)
	reporter, err := createIncidentTestUser(ctx, client, tenantA.ID, "escalatescopea")
	require.NoError(t, err)
	inc, err := client.Incident.Create().SetTitle("升级租户隔离").SetDescription("desc").SetStatus("in_progress").
		SetPriority("high").SetSeverity("high").SetIncidentNumber("INC-ESCALATE-SCOPE").
		SetReporterID(reporter.ID).SetTenantID(tenantA.ID).SetDetectedAt(time.Now()).Save(ctx)
	require.NoError(t, err)
	req := &dto.IncidentEscalationRequest{IncidentID: inc.ID, EscalationLevel: 2, Reason: "验证隔离"}

	_, err = service.EscalateIncident(ctx, req, tenantB.ID)
	require.ErrorIs(t, err, ErrIncidentNotFound)

	client.Incident.Use(func(next ent.Mutator) ent.Mutator {
		return hook.IncidentFunc(func(ctx context.Context, mutation *ent.IncidentMutation) (ent.Value, error) {
			if mutation.Op().Is(ent.OpUpdateOne) {
				return nil, &ent.NotFoundError{}
			}
			return next.Mutate(ctx, mutation)
		})
	})
	_, err = service.EscalateIncident(ctx, req, tenantA.ID)
	require.ErrorIs(t, err, ErrIncidentVersionConflict)
	unchanged, err := client.Incident.Query().Where(incident.IDEQ(inc.ID), incident.TenantIDEQ(tenantA.ID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, inc.Version, unchanged.Version)
	require.Equal(t, inc.EscalationLevel, unchanged.EscalationLevel)
}

func TestIncidentService_EscalateToMajorIncident_Success(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "major")
	require.NoError(t, err)
	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "major")
	require.NoError(t, err)

	inc, err := client.Incident.Create().
		SetTitle("数据库主从切换失败").
		SetDescription("desc").
		SetStatus("in_progress").
		SetPriority("high").
		SetSeverity("high").
		SetIncidentNumber("INC-MAJOR-001").
		SetReporterID(testUser.ID).
		SetTenantID(testTenant.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	req := &dto.EscalateMajorIncidentRequest{
		ImpactScope:       "critical",
		BusinessImpact:    "核心交易链路不可用，影响全部线上用户",
		CommunicationPlan: "拉通应急群，每30分钟同步进展",
	}
	err = service.EscalateToMajorIncident(ctx, inc.ID, testUser.ID, testTenant.ID, req)
	require.NoError(t, err)

	updated, err := client.Incident.Get(ctx, inc.ID)
	require.NoError(t, err)
	assert.True(t, updated.IsMajorIncident)
	assert.Equal(t, "critical", updated.Severity)
	assert.Equal(t, 1, updated.EscalationLevel)
	assert.False(t, updated.EscalatedAt.IsZero())
	assert.Equal(t, inc.Version+1, updated.Version)

	majorInfo, ok := updated.ImpactAnalysis["majorIncident"].(map[string]interface{})
	require.True(t, ok, "impact_analysis 应包含 majorIncident 评估信息")
	assert.Equal(t, "critical", majorInfo["impactScope"])
	assert.Equal(t, req.BusinessImpact, majorInfo["businessImpact"])

	// 审计事件已记录
	eventCount, err := client.IncidentEvent.Query().
		Where(incidentevent.EventTypeEQ("major_incident_escalation")).
		Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, eventCount)
}

func TestIncidentService_EscalateToMajorIncident_Rejections(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	testTenant, err := createIncidentTestTenant(ctx, client, "majorrej")
	require.NoError(t, err)
	testUser, err := createIncidentTestUser(ctx, client, testTenant.ID, "majorrej")
	require.NoError(t, err)

	req := &dto.EscalateMajorIncidentRequest{
		ImpactScope:    "high",
		BusinessImpact: "影响评估描述足够长度",
	}

	tests := []struct {
		name    string
		status  string
		isMajor bool
		wantErr string
	}{
		{"已是重大事件", "in_progress", true, "already a major incident"},
		{"已解决事件", "resolved", false, "cannot be escalated"},
		{"已关闭事件", "closed", false, "cannot be escalated"},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inc, err := client.Incident.Create().
				SetTitle("拒绝场景 " + tt.name).
				SetDescription("desc").
				SetStatus(tt.status).
				SetPriority("high").
				SetSeverity("high").
				SetIncidentNumber(fmt.Sprintf("INC-MAJOR-REJ-%d", i)).
				SetReporterID(testUser.ID).
				SetTenantID(testTenant.ID).
				SetIsMajorIncident(tt.isMajor).
				SetDetectedAt(time.Now()).
				Save(ctx)
			require.NoError(t, err)

			err = service.EscalateToMajorIncident(ctx, inc.ID, testUser.ID, testTenant.ID, req)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}

	// 跨租户访问必须失败（fail closed）
	otherTenant, err := createIncidentTestTenant(ctx, client, "majorother")
	require.NoError(t, err)
	inc, err := client.Incident.Create().
		SetTitle("跨租户事件").
		SetDescription("desc").
		SetStatus("in_progress").
		SetPriority("high").
		SetSeverity("high").
		SetIncidentNumber("INC-MAJOR-CROSS").
		SetReporterID(testUser.ID).
		SetTenantID(testTenant.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)
	err = service.EscalateToMajorIncident(ctx, inc.ID, testUser.ID, otherTenant.ID, req)
	require.Error(t, err)
}

func TestIncidentService_EscalateToMajorIncident_RollsBackWhenAuditActorIsInvalid(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	tenant, err := createIncidentTestTenant(ctx, client, "majorrollback")
	require.NoError(t, err)
	reporter, err := createIncidentTestUser(ctx, client, tenant.ID, "majorrollback")
	require.NoError(t, err)
	otherTenant, err := createIncidentTestTenant(ctx, client, "majorrollbackother")
	require.NoError(t, err)
	foreignActor, err := createIncidentTestUser(ctx, client, otherTenant.ID, "majorrollbackother")
	require.NoError(t, err)

	inc, err := client.Incident.Create().
		SetTitle("重大事件事务回滚").SetDescription("desc").SetStatus("in_progress").
		SetPriority("high").SetSeverity("high").SetIncidentNumber("INC-MAJOR-ROLLBACK").
		SetReporterID(reporter.ID).SetTenantID(tenant.ID).SetDetectedAt(time.Now()).Save(ctx)
	require.NoError(t, err)

	err = service.EscalateToMajorIncident(ctx, inc.ID, foreignActor.ID, tenant.ID, &dto.EscalateMajorIncidentRequest{
		ImpactScope: "critical", BusinessImpact: "核心业务中断", CommunicationPlan: "通知应急组",
	})
	require.Error(t, err)

	unchanged, err := client.Incident.Get(ctx, inc.ID)
	require.NoError(t, err)
	assert.False(t, unchanged.IsMajorIncident)
	assert.Equal(t, inc.Version, unchanged.Version)
	eventCount, err := client.IncidentEvent.Query().Where(incidentevent.IncidentIDEQ(inc.ID)).Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, eventCount)
}

// QA-0318（P1，事件重开后 SLA 计时失联）：事件从 resolved/closed 重开时，
// 权威 SLA 状态也必须同事务回到 active 并清 resolved_at。
//
// 与 QA-0311（工单重开，SLA 未回写）同构：ReopenIncident 只清事件侧的
// resolved_at/closed_at，不动 sla_states。于是 sla_states 仍停在 met/breached
// 且 resolved_at 非空，而 FindOverdueAggregateIDs 只扫描 status=active 的行
// ——重开且早已越过解决截止时间的事件永久退出逾期列表、看板分母与超期过滤。
// 后续再次解决时，RecordResolutionInTx 的「已 resolved 幂等早退」还会把
// 这次真正的解决吞掉，resolved_at 停在第一次的旧时间戳上。
func TestIncidentService_ReopenIncident_ReactivatesSLAState(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	tenant, err := createIncidentTestTenant(ctx, client, "reopen-sla")
	require.NoError(t, err)
	user, err := createIncidentTestUser(ctx, client, tenant.ID, "reopen-sla")
	require.NoError(t, err)

	resolvedAt := time.Now().Add(-10 * time.Minute)
	inc, err := client.Incident.Create().
		SetTitle("重复上报的设备故障").
		SetDescription("设备故障已解决但随后复发").
		SetStatus(common.IncidentStatusResolved).
		SetPriority("high").
		SetSeverity("medium").
		SetIncidentNumber("INC-REOPEN-SLA-001").
		SetReporterID(user.ID).
		SetTenantID(tenant.ID).
		SetDetectedAt(resolvedAt).
		SetResolvedAt(resolvedAt).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.SLAState.Create().
		SetTenantID(tenant.ID).
		SetAggregateType("incident").
		SetAggregateID(inc.ID).
		SetStatus("met").
		SetResolvedAt(resolvedAt).
		SetResolutionDeadline(resolvedAt.Add(-time.Minute)).
		Save(ctx)
	require.NoError(t, err)

	store := sla.NewStore(client, nil)
	service.slaSvc = NewTicketSLAService(client, service.logger)
	service.slaSvc.SetSLAStore(store)

	// 复现前提：met 行不在逾期扫描结果里，重开前该事件确实「消失」了。
	before, err := store.FindOverdueAggregateIDs(ctx, tenant.ID, "incident", time.Now())
	require.NoError(t, err)
	assert.NotContains(t, before, inc.ID)

	require.NoError(t, service.ReopenIncident(ctx, inc.ID, user.ID, tenant.ID))

	state, err := client.SLAState.Query().
		Where(slastate.TenantID(tenant.ID), slastate.AggregateType("incident"), slastate.AggregateID(inc.ID)).
		Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, "active", state.Status, "重开后 SLA 权威状态必须回到 active")
	assert.True(t, state.ResolvedAt.IsZero(), "重开后必须清空 resolved_at，否则下次解决会被幂等早退吞掉")

	after, err := store.FindOverdueAggregateIDs(ctx, tenant.ID, "incident", time.Now())
	require.NoError(t, err)
	assert.Contains(t, after, inc.ID, "已超期的重开事件必须重新进入逾期扫描")
}

// 未绑定 SLA 的事件重开不应失败：与 RecordResolutionInTx 的降级语义一致，
// 无 sla_state 是合法状态，不能因为补了 SLA 收口就把普通事件重开变成 500。
func TestIncidentService_ReopenIncident_WithoutSLABinding(t *testing.T) {
	client, service, ctx := setupIncidentTest(t)
	defer client.Close()

	tenant, err := createIncidentTestTenant(ctx, client, "reopen-sla-none")
	require.NoError(t, err)
	user, err := createIncidentTestUser(ctx, client, tenant.ID, "reopen-sla-none")
	require.NoError(t, err)

	inc, err := client.Incident.Create().
		SetTitle("未绑定 SLA 的事件").
		SetDescription("没有 sla_state 行").
		SetStatus(common.IncidentStatusClosed).
		SetPriority("medium").
		SetSeverity("low").
		SetIncidentNumber("INC-REOPEN-SLA-NONE-001").
		SetReporterID(user.ID).
		SetTenantID(tenant.ID).
		SetDetectedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	service.slaSvc = NewTicketSLAService(client, service.logger)
	service.slaSvc.SetSLAStore(sla.NewStore(client, nil))

	require.NoError(t, service.ReopenIncident(ctx, inc.ID, user.ID, tenant.ID))

	fresh, err := client.Incident.Get(ctx, inc.ID)
	require.NoError(t, err)
	assert.Equal(t, common.IncidentStatusInProgress, fresh.Status)
}
