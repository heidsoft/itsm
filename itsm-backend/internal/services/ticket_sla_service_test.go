package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/auditlog"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/slastate"
	ticketrepo "itsm-backend/repository/ticket"
	"itsm-backend/service/sla"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func TestTicketSLAService_GetTicketSLAInfo(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	slaService := NewTicketSLAService(client, logger)

	ctx := context.Background()

	// 创建测试数据
	testTenant, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	testUser, err := client.User.Create().
		SetUsername("testuser").
		SetEmail("test@example.com").
		SetName("Test User").
		SetPasswordHash("hashedpassword").
		SetRole("end_user").
		SetActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	testTicket, err := client.Ticket.Create().
		SetTitle("测试工单").
		SetDescription("测试工单描述").
		SetPriority("medium").
		SetStatus("open").
		SetTicketNumber("TICKET-001").
		SetRequesterID(testUser.ID).
		SetTenantID(testTenant.ID).
		SetCreatedAt(time.Now().Add(-2 * time.Hour)). // 2小时前创建
		Save(ctx)
	require.NoError(t, err)

	tests := []struct {
		name          string
		ticketID      int
		tenantID      int
		expectedError bool
		checkResult   func(*testing.T, *TicketSLAInfoResult)
	}{
		{
			name:          "获取工单SLA信息",
			ticketID:      testTicket.ID,
			tenantID:      testTenant.ID,
			expectedError: false,
			checkResult: func(t *testing.T, result *TicketSLAInfoResult) {
				assert.Equal(t, testTicket.ID, result.TicketID)
				assert.Equal(t, "medium", result.Priority)
				assert.Greater(t, result.ResponseTimeUsed, 0)
				assert.Greater(t, result.ResolutionTimeUsed, 0)
			},
		},
		{
			name:          "工单不存在",
			ticketID:      99999,
			tenantID:      testTenant.ID,
			expectedError: true,
			checkResult:   nil,
		},
		{
			name:          "租户不匹配",
			ticketID:      testTicket.ID,
			tenantID:      99999,
			expectedError: true,
			checkResult:   nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := slaService.GetTicketSLAInfo(ctx, tt.ticketID, tt.tenantID)

			if tt.expectedError {
				assert.Error(t, err)
				assert.Nil(t, result)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, result)
				if tt.checkResult != nil {
					tt.checkResult(t, result)
				}
			}
		})
	}
}

func TestTicketSLAService_GetTicketStats(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	slaService := NewTicketSLAService(client, logger)

	ctx := context.Background()

	// 创建测试数据
	testTenant, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	testUser, err := client.User.Create().
		SetUsername("testuser").
		SetEmail("test@example.com").
		SetName("Test User").
		SetPasswordHash("hashedpassword").
		SetRole("end_user").
		SetActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// 创建不同状态的工单
	statuses := []string{"open", "open", "in_progress", "in_progress", "resolved", "closed"}
	for i, status := range statuses {
		_, err := client.Ticket.Create().
			SetTitle("工单 " + string(rune('0'+i))).
			SetDescription("描述").
			SetPriority("medium").
			SetStatus(status).
			SetTicketNumber("TICKET-00" + string(rune('1'+i))).
			SetRequesterID(testUser.ID).
			SetTenantID(testTenant.ID).
			Save(ctx)
		require.NoError(t, err)
	}
	_, err = client.Ticket.Create().
		SetTitle("已删除工单").
		SetDescription("不应计入统计").
		SetPriority("medium").
		SetStatus("open").
		SetTicketNumber("TICKET-DELETED").
		SetRequesterID(testUser.ID).
		SetTenantID(testTenant.ID).
		SetDeletedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	stats, err := slaService.GetTicketStats(ctx, testTenant.ID)

	assert.NoError(t, err)
	assert.NotNil(t, stats)
	assert.Equal(t, 6, stats.TotalTickets)
	assert.Equal(t, 2, stats.OpenTickets)
	assert.Equal(t, 2, stats.InProgressTickets)
	assert.Equal(t, 1, stats.ResolvedTickets)
	assert.Equal(t, 1, stats.ClosedTickets)
}

func TestTicketSLAService_GetOverdueTicketsUsesPersistedDeadline(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	ctx := context.Background()
	tenant, err := client.Tenant.Create().
		SetName("SLA Tenant").SetCode("sla").SetDomain("sla.example.com").SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	requester, err := client.User.Create().
		SetUsername("sla-user").SetEmail("sla@example.com").SetName("SLA User").
		SetPasswordHash("hash").SetRole("end_user").SetActive(true).SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	overdue, err := client.Ticket.Create().
		SetTitle("逾期").SetDescription("逾期工单").SetPriority("high").SetStatus("open").
		SetTicketNumber("SLA-OVERDUE").SetRequesterID(requester.ID).SetTenantID(tenant.ID).
		SetSLAResolutionDeadline(time.Now().Add(-time.Minute)).Save(ctx)
	require.NoError(t, err)
	active, err := client.Ticket.Create().
		SetTitle("未逾期").SetDescription("未逾期工单").SetPriority("high").SetStatus("open").
		SetTicketNumber("SLA-ACTIVE").SetRequesterID(requester.ID).SetTenantID(tenant.ID).
		SetSLAResolutionDeadline(time.Now().Add(time.Hour)).Save(ctx)
	require.NoError(t, err)

	// GetOverdueTickets 以 sla_states 为权威源，工单内嵌 deadline 只是 inline 回退。
	_, err = client.SLAState.Create().
		SetTenantID(tenant.ID).SetAggregateType("ticket").SetAggregateID(overdue.ID).
		SetStatus("active").SetResolutionDeadline(time.Now().Add(-time.Minute)).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.SLAState.Create().
		SetTenantID(tenant.ID).SetAggregateType("ticket").SetAggregateID(active.ID).
		SetStatus("active").SetResolutionDeadline(time.Now().Add(time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	service := NewTicketSLAService(client, zaptest.NewLogger(t).Sugar())
	service.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	tickets, err := service.GetOverdueTickets(ctx, tenant.ID)
	require.NoError(t, err)
	require.Len(t, tickets, 1)
	assert.Equal(t, overdue.ID, tickets[0].ID)
}

func TestTicketSLAService_CalculateSLADeadline(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	slaService := NewTicketSLAService(client, logger)

	ctx := context.Background()

	// 创建测试数据
	testTenant, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	// 创建 SLA 定义
	_, err = client.SLADefinition.Create().
		SetName("测试 SLA").
		SetServiceType("incident").
		SetPriority("high").
		SetResponseTime(30).    // 30分钟
		SetResolutionTime(120). // 2小时
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	result, err := slaService.CalculateSLADeadline(ctx, testTenant.ID, "incident", "high")

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.NotNil(t, result.ResponseDeadline)
	assert.NotNil(t, result.ResolutionDeadline)
}

func TestTicketSLAService_CalculateSLADeadlineFromRequest(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	slaService := NewTicketSLAService(client, logger)

	ctx := context.Background()

	// 创建测试数据
	testTenant, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	// 精确档位定义：请求 incident/medium 时必须命中它，不得借用其它档位。
	slaDef, err := client.SLADefinition.Create().
		SetName("测试 SLA").
		SetServiceType("incident").
		SetPriority("medium").
		SetResponseTime(60).    // 60分钟
		SetResolutionTime(480). // 8小时
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// 未标优先级的通用定义：仅当请求档位无精确命中时才允许兜底到它。
	genericDef, err := client.SLADefinition.Create().
		SetName("通用 SLA").
		SetServiceType("change").
		SetResponseTime(120).
		SetResolutionTime(960).
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	tests := []struct {
		name          string
		tenantID      int
		ticketType    string
		priority      string
		expectedError bool
		checkResult   func(*testing.T, *SLADeadlineResult)
	}{
		{
			name:          "使用精确匹配的SLA定义",
			tenantID:      testTenant.ID,
			ticketType:    "incident",
			priority:      "medium",
			expectedError: false,
			checkResult: func(t *testing.T, result *SLADeadlineResult) {
				assert.Equal(t, slaDef.ID, result.SLADefinitionID)
				assert.NotNil(t, result.ResponseDeadline)
				assert.NotNil(t, result.ResolutionDeadline)
			},
		},
		{
			// QA-0450：旧兜底会任取该服务类型的任意定义。本例旧实现恰好也命中 generic，
			// 属非判别回归锁——钉住「兜底须按 serviceType 且只取未标优先级的定义」。
			name:          "无精确档位时兜底到未标优先级的通用定义",
			tenantID:      testTenant.ID,
			ticketType:    "change",
			priority:      "low",
			expectedError: false,
			checkResult: func(t *testing.T, result *SLADeadlineResult) {
				assert.Equal(t, genericDef.ID, result.SLADefinitionID)
				assert.NotNil(t, result.ResponseDeadline)
				assert.NotNil(t, result.ResolutionDeadline)
			},
		},
		{
			// 完全无可用定义：SLA 未配置必须如实上报（ID=0），但截止时间仍要给出，
			// 不能因未配置而让整个建单/升级链路失败。
			name:          "无任何可用定义时按未配置上报且保留截止时间",
			tenantID:      testTenant.ID,
			ticketType:    "unknown_type",
			priority:      "low",
			expectedError: false,
			checkResult: func(t *testing.T, result *SLADeadlineResult) {
				assert.Zero(t, result.SLADefinitionID)
				assert.NotNil(t, result.ResponseDeadline)
				assert.NotNil(t, result.ResolutionDeadline)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := slaService.CalculateSLADeadlineFromRequest(ctx, tt.tenantID, tt.ticketType, tt.priority)

			if tt.expectedError {
				assert.Error(t, err)
				assert.Nil(t, result)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, result)
				if tt.checkResult != nil {
					tt.checkResult(t, result)
				}
			}
		})
	}
}

func TestTicketSLAService_AdjustToBusinessHours(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	slaService := NewTicketSLAService(client, logger)

	tests := []struct {
		name        string
		inputTime   time.Time
		checkResult func(*testing.T, time.Time)
	}{
		{
			name:      "工作时间内的周五",
			inputTime: time.Date(2024, time.January, 5, 10, 0, 0, 0, time.UTC), // 2024-01-05 是周五
			checkResult: func(t *testing.T, result time.Time) {
				// 应该保持原时间
				assert.Equal(t, 10, result.Hour())
			},
		},
		{
			name:      "周六调整到周一",
			inputTime: time.Date(2024, time.January, 6, 10, 0, 0, 0, time.UTC), // 2024-01-06 是周六
			checkResult: func(t *testing.T, result time.Time) {
				// 应该调整到周一
				assert.Equal(t, time.Monday, result.Weekday())
				assert.Equal(t, 9, result.Hour())
			},
		},
		{
			name:      "周日调整到周一",
			inputTime: time.Date(2024, time.January, 7, 10, 0, 0, 0, time.UTC), // 2024-01-07 是周日
			checkResult: func(t *testing.T, result time.Time) {
				// 应该调整到周一
				assert.Equal(t, time.Monday, result.Weekday())
				assert.Equal(t, 9, result.Hour())
			},
		},
		{
			name:      "早于工作时间调整到9点",
			inputTime: time.Date(2024, time.January, 8, 7, 0, 0, 0, time.UTC), // 2024-01-08 是周一
			checkResult: func(t *testing.T, result time.Time) {
				// 应该调整到9点
				assert.Equal(t, 9, result.Hour())
			},
		},
		{
			name:      "晚于工作时间调整到次日9点",
			inputTime: time.Date(2024, time.January, 8, 20, 0, 0, 0, time.UTC), // 2024-01-08 20:00 是周一
			checkResult: func(t *testing.T, result time.Time) {
				// 应该调整到次日9点
				assert.Equal(t, 9, result.Hour())
				assert.Equal(t, time.Tuesday, result.Weekday())
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := slaService.AdjustToBusinessHours(tt.inputTime)
			if tt.checkResult != nil {
				tt.checkResult(t, result)
			}
		})
	}
}

func TestTicketSLAService_getSLADefinition(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	slaService := NewTicketSLAService(client, logger)

	ctx := context.Background()

	// 创建测试数据
	testTenant, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	// 创建精确匹配的SLA定义
	exactMatch, err := client.SLADefinition.Create().
		SetName("精确匹配 SLA").
		SetServiceType("incident").
		SetPriority("critical").
		SetResponseTime(15).
		SetResolutionTime(60).
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// 创建只匹配类型的SLA定义
	typeMatch, err := client.SLADefinition.Create().
		SetName("类型匹配 SLA").
		SetServiceType("service_request").
		SetResponseTime(240).
		SetResolutionTime(1440).
		SetIsActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	tests := []struct {
		name                   string
		ticketType             string
		priority               string
		expectedResponseTime   int
		expectedResolutionTime int
	}{
		{
			name:                   "精确匹配",
			ticketType:             "incident",
			priority:               "critical",
			expectedResponseTime:   exactMatch.ResponseTime,
			expectedResolutionTime: exactMatch.ResolutionTime,
		},
		{
			name:                   "类型匹配",
			ticketType:             "service_request",
			priority:               "low",
			expectedResponseTime:   typeMatch.ResponseTime,
			expectedResolutionTime: typeMatch.ResolutionTime,
		},
		{
			name:                   "默认SLA",
			ticketType:             "unknown_type",
			priority:               "low",
			expectedResponseTime:   60,
			expectedResolutionTime: 480,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			slaDef, err := slaService.getSLADefinition(ctx, testTenant.ID, tt.ticketType, tt.priority)

			assert.NoError(t, err)
			assert.NotNil(t, slaDef)
			assert.Equal(t, tt.expectedResponseTime, slaDef.ResponseTime)
			assert.Equal(t, tt.expectedResolutionTime, slaDef.ResolutionTime)
		})
	}
}

func TestTicketSLAService_calculateDeadlineWithBusinessHours_EmptyCalendarUses24x7(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	slaService := NewTicketSLAService(client, logger)

	startTime := time.Date(2024, time.January, 8, 9, 0, 0, 0, time.UTC) // 2024-01-08 是周一

	result := slaService.calculateDeadlineWithBusinessHours(context.Background(), 1, startTime, 60, nil)

	// 应该正好是1小时后
	assert.Equal(t, startTime.Add(1*time.Hour), result)
}

// QA-0387：SLA 策略必须消费统一域配置服务，作用域只取库内工单归属，
// 来源/版本/继承路径可审计，失败时落到有限的安全默认值。

func qa0387Tenant(t *testing.T, client *ent.Client, suffix string) *ent.Tenant {
	t.Helper()
	tn, err := client.Tenant.Create().
		SetName("QA0387 Tenant " + suffix).
		SetCode("qa0387-" + suffix).
		SetStatus("active").
		SetType("internal").
		SetBillingEnabled(false).
		Save(context.Background())
	require.NoError(t, err)
	return tn
}

func qa0387Department(t *testing.T, client *ent.Client, ctx context.Context, tenantID int, name string) *ent.Department {
	t.Helper()
	dept, err := client.Department.Create().
		SetName(name).
		SetCode(name + "-code").
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return dept
}

func qa0387User(t *testing.T, client *ent.Client, ctx context.Context, tenantID, deptID int, suffix string) *ent.User {
	t.Helper()
	u, err := client.User.Create().
		SetUsername("qa0387-user-" + suffix).
		SetEmail("qa0387-" + suffix + "@example.test").
		SetName("QA0387 User " + suffix).
		SetPasswordHash("hashed").
		SetRole("end_user").
		SetActive(true).
		SetTenantID(tenantID).
		SetDepartmentID(deptID).
		Save(ctx)
	require.NoError(t, err)
	return u
}

func qa0387Ticket(t *testing.T, client *ent.Client, ctx context.Context, tenantID, deptID, requesterID int, number string) *ent.Ticket {
	t.Helper()
	tk, err := client.Ticket.Create().
		SetTitle("QA0387 ticket " + number).
		SetDescription("SLA config inheritance regression").
		SetPriority("high").
		SetType("incident").
		SetStatus("open").
		SetTicketNumber(number).
		SetTenantID(tenantID).
		SetRequesterID(requesterID).
		SetDepartmentID(deptID).
		Save(ctx)
	require.NoError(t, err)
	return tk
}

func qa0387Config(t *testing.T, client *ent.Client, ctx context.Context, tenantID, deptID, teamID int, value map[string]interface{}, mode string) *ent.DomainConfig {
	t.Helper()
	row, err := client.DomainConfig.Create().
		SetConfigType(SLAConfigType).
		SetConfigKey("incident").
		SetConfigValue(value).
		SetInheritMode(mode).
		SetTenantID(tenantID).
		SetDepartmentID(deptID).
		SetTeamID(teamID).
		SetIsActive(true).
		Save(ctx)
	require.NoError(t, err)
	return row
}

func qa0387Audit(t *testing.T, client *ent.Client, ctx context.Context, tenantID, ticketID int) map[string]interface{} {
	t.Helper()
	row, err := client.AuditLog.Query().
		Where(
			auditlog.TenantIDEQ(tenantID),
			auditlog.ActionEQ("sla_config_evaluated"),
			auditlog.ResourceEQ(fmt.Sprintf("ticket:%d", ticketID)),
		).
		Order(ent.Desc(auditlog.FieldID)).
		First(ctx)
	require.NoError(t, err, "必须写入 SLA 配置评估审计")
	require.NotNil(t, row.RequestBody)
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(*row.RequestBody), &body))
	return body
}

func qa0387Service(t *testing.T, client *ent.Client) *TicketSLAService {
	t.Helper()
	logger := zaptest.NewLogger(t).Sugar()
	svc := NewTicketSLAService(client, logger)
	svc.SetConfigResolver(NewConfigInheritanceService(client, logger))
	svc.withNowFunc(func() time.Time { return time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC) })
	return svc
}

func TestQA0387_SLAConfigInheritanceChainAndAudit(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()

	tenant := qa0387Tenant(t, client, "chain")
	deptA := qa0387Department(t, client, ctx, tenant.ID, "qa0387-a")
	deptB := qa0387Department(t, client, ctx, tenant.ID, "qa0387-b")
	userA := qa0387User(t, client, ctx, tenant.ID, deptA.ID, "a")
	userB := qa0387User(t, client, ctx, tenant.ID, deptB.ID, "b")
	ticketA := qa0387Ticket(t, client, ctx, tenant.ID, deptA.ID, userA.ID, "QA0387-CHAIN-A")
	ticketB := qa0387Ticket(t, client, ctx, tenant.ID, deptB.ID, userB.ID, "QA0387-CHAIN-B")

	globalRow := qa0387Config(t, client, ctx, 0, 0, 0, map[string]interface{}{
		"response_time":   60,
		"resolution_time": 480,
		"business_hours":  map[string]interface{}{"is_24_7": true},
	}, dto.InheritModeOverride)
	tenantRow := qa0387Config(t, client, ctx, tenant.ID, 0, 0, map[string]interface{}{
		"response_time": 30,
	}, dto.InheritModeExtend)
	deptRow := qa0387Config(t, client, ctx, tenant.ID, deptA.ID, 0, map[string]interface{}{
		"response_time": 15,
	}, dto.InheritModeExtend)
	// 他租配置即使 ID 更大/值更激进，也不能参与本租计算或来源解释。
	foreignTenant := qa0387Tenant(t, client, "foreign")
	foreignRow := qa0387Config(t, client, ctx, foreignTenant.ID, 0, 0, map[string]interface{}{
		"response_time": 1, "resolution_time": 1,
	}, dto.InheritModeOverride)

	svc := qa0387Service(t, client)
	// 不可信调用方参数：即便传入他租部门/团队和错误定义 ID，也不能改变作用域。
	resultA, err := svc.CalculateSLADeadlineForTicket(ctx, tenant.ID, ticketA.ID, 987654, 987654, 999999, "incident", "high")
	require.NoError(t, err)
	require.NotNil(t, resultA.ResponseDeadline)
	require.NotNil(t, resultA.ResolutionDeadline)
	assert.Equal(t, 15*time.Minute, resultA.ResponseDeadline.Sub(time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)))
	assert.Equal(t, 480*time.Minute, resultA.ResolutionDeadline.Sub(time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)))
	assert.True(t, resultA.BusinessHoursOnly, "global 配置的工作日历必须随继承生效")

	auditA := qa0387Audit(t, client, ctx, tenant.ID, ticketA.ID)
	assert.Equal(t, "applied", auditA["decision"])
	assert.Equal(t, "department", auditA["sourceScope"])
	assert.Equal(t, float64(deptRow.ID), auditA["sourceConfigId"])
	assert.Equal(t, float64(deptRow.Version), auditA["sourceVersion"])
	assert.Equal(t, false, auditA["inherited"])
	assert.Contains(t, auditA["inheritancePath"], "global")
	assert.Contains(t, auditA["inheritancePath"], "tenant")
	assert.NotEqual(t, float64(foreignRow.ID), auditA["sourceConfigId"])

	resultB, err := svc.CalculateSLADeadlineForTicket(ctx, tenant.ID, ticketB.ID, deptA.ID, 0, 0, "incident", "high")
	require.NoError(t, err)
	assert.Equal(t, 30*time.Minute, resultB.ResponseDeadline.Sub(time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)),
		"部门 A 的覆盖不得影响部门 B")
	auditB := qa0387Audit(t, client, ctx, tenant.ID, ticketB.ID)
	assert.Equal(t, "tenant", auditB["sourceScope"])
	assert.Equal(t, float64(tenantRow.ID), auditB["sourceConfigId"])
	assert.NotEqual(t, float64(globalRow.ID), auditB["sourceConfigId"])
}

func TestQA0387_SLAConfigRestoreInheritAndSnapshot(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()

	tenant := qa0387Tenant(t, client, "restore")
	dept := qa0387Department(t, client, ctx, tenant.ID, "qa0387-restore")
	user := qa0387User(t, client, ctx, tenant.ID, dept.ID, "restore")
	ticket := qa0387Ticket(t, client, ctx, tenant.ID, dept.ID, user.ID, "QA0387-RESTORE")
	svc := qa0387Service(t, client)
	configSvc := NewConfigInheritanceService(client, zaptest.NewLogger(t).Sugar())
	fixed := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)

	// 无配置：明确安全默认，而不是无限期 SLA。
	result, err := svc.CalculateSLADeadlineForTicket(ctx, tenant.ID, ticket.ID, 0, 0, 0, "incident", "high")
	require.NoError(t, err)
	assert.Equal(t, 60*time.Minute, result.ResponseDeadline.Sub(fixed))
	assert.Equal(t, 480*time.Minute, result.ResolutionDeadline.Sub(fixed))
	audit := qa0387Audit(t, client, ctx, tenant.ID, ticket.ID)
	assert.Equal(t, "default", audit["decision"])
	assert.Equal(t, "default", audit["sourceScope"])

	globalRow := qa0387Config(t, client, ctx, 0, 0, 0, map[string]interface{}{
		"response_time": 90, "resolution_time": 600,
	}, dto.InheritModeOverride)
	tenantRow := qa0387Config(t, client, ctx, tenant.ID, 0, 0, map[string]interface{}{
		"response_time": 20, "resolution_time": 120,
	}, dto.InheritModeOverride)

	result, err = svc.CalculateSLADeadlineForTicket(ctx, tenant.ID, ticket.ID, 0, 0, 0, "incident", "high")
	require.NoError(t, err)
	assert.Equal(t, 20*time.Minute, result.ResponseDeadline.Sub(fixed))
	audit = qa0387Audit(t, client, ctx, tenant.ID, ticket.ID)
	assert.Equal(t, float64(tenantRow.ID), audit["sourceConfigId"])

	// 恢复继承：租户记录仍在，但不再提供字段，必须回落到全局配置。
	require.NoError(t, configSvc.SetConfig(ctx, tenant.ID, 0, 0, SLAConfigType, "incident",
		map[string]interface{}{"response_time": 20, "resolution_time": 120}, dto.InheritModeInherit, "恢复继承"))
	result, err = svc.CalculateSLADeadlineForTicket(ctx, tenant.ID, ticket.ID, 0, 0, 0, "incident", "high")
	require.NoError(t, err)
	assert.Equal(t, 90*time.Minute, result.ResponseDeadline.Sub(fixed))
	assert.Equal(t, 600*time.Minute, result.ResolutionDeadline.Sub(fixed))
	audit = qa0387Audit(t, client, ctx, tenant.ID, ticket.ID)
	assert.Equal(t, "global", audit["sourceScope"])
	assert.Equal(t, float64(globalRow.ID), audit["sourceConfigId"])

	// 快照策略：已落库的 sla_states 截止时间不随配置变更漂移，新工单才用新值。
	store := sla.NewStore(client, svc.engine)
	require.NoError(t, store.SaveDeadlines(ctx, tenant.ID, "ticket", ticket.ID, 0, result.ResponseDeadline, result.ResolutionDeadline))
	before, err := store.GetState(ctx, tenant.ID, "ticket", ticket.ID)
	require.NoError(t, err)
	require.NotNil(t, before.ResponseDeadline)

	require.NoError(t, client.DomainConfig.UpdateOneID(globalRow.ID).
		SetConfigValue(map[string]interface{}{"response_time": 5, "resolution_time": 10}).
		SetVersion(globalRow.Version+1).Exec(ctx))
	newTicket := qa0387Ticket(t, client, ctx, tenant.ID, dept.ID, user.ID, "QA0387-RESTORE-NEW")
	newResult, err := svc.CalculateSLADeadlineForTicket(ctx, tenant.ID, newTicket.ID, 0, 0, 0, "incident", "high")
	require.NoError(t, err)
	assert.Equal(t, 5*time.Minute, newResult.ResponseDeadline.Sub(fixed))

	after, err := client.SLAState.Query().
		Where(slastate.TenantIDEQ(tenant.ID), slastate.AggregateTypeEQ("ticket"), slastate.AggregateIDEQ(ticket.ID)).
		Only(ctx)
	require.NoError(t, err)
	assert.True(t, before.ResponseDeadline.Equal(after.ResponseDeadline), "已有工单 SLA 采用落库快照")
}

type qa0387FailingResolver struct{ err error }

func (r qa0387FailingResolver) GetEffectiveConfig(context.Context, int, int, int, string, string) (*dto.ResolvedConfig, error) {
	return nil, r.err
}

func TestQA0387_SLAConfigFailureUsesFiniteSafeDefault(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()

	tenant := qa0387Tenant(t, client, "failure")
	dept := qa0387Department(t, client, ctx, tenant.ID, "qa0387-failure")
	user := qa0387User(t, client, ctx, tenant.ID, dept.ID, "failure")
	ticket := qa0387Ticket(t, client, ctx, tenant.ID, dept.ID, user.ID, "QA0387-FAILURE")
	fixed := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)

	svc := qa0387Service(t, client)
	svc.SetConfigResolver(qa0387FailingResolver{err: errors.New("config db unavailable")})
	result, err := svc.CalculateSLADeadlineForTicket(ctx, tenant.ID, ticket.ID, 0, 0, 0, "incident", "high")
	require.NoError(t, err, "配置读取失败不得中断工单创建")
	assert.Equal(t, 60*time.Minute, result.ResponseDeadline.Sub(fixed))
	assert.Equal(t, 480*time.Minute, result.ResolutionDeadline.Sub(fixed))
	audit := qa0387Audit(t, client, ctx, tenant.ID, ticket.ID)
	assert.Equal(t, "config_read_error_fallback", audit["decision"])
	assert.Equal(t, "config_read_error", audit["reason"])
	assert.NotEmpty(t, audit["error"])

	// 非法配置同样不得产生无限期 SLA。
	svc = qa0387Service(t, client)
	qa0387Config(t, client, ctx, tenant.ID, 0, 0, map[string]interface{}{
		"response_time": "not-a-number", "resolution_time": 480,
	}, dto.InheritModeOverride)
	result, err = svc.CalculateSLADeadlineForTicket(ctx, tenant.ID, ticket.ID, 0, 0, 0, "incident", "high")
	require.NoError(t, err)
	assert.Equal(t, 60*time.Minute, result.ResponseDeadline.Sub(fixed))
	audit = qa0387Audit(t, client, ctx, tenant.ID, ticket.ID)
	assert.Equal(t, "invalid_config_fallback", audit["decision"])
	assert.Equal(t, "default", audit["sourceScope"], "非法配置不得伪造来源")
}

func TestQA0387_TicketCreationConsumesSLAConfig(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	ctx := context.Background()

	tenant := qa0387Tenant(t, client, "creation")
	dept := qa0387Department(t, client, ctx, tenant.ID, "qa0387-creation")
	user := qa0387User(t, client, ctx, tenant.ID, dept.ID, "creation")
	qa0387Config(t, client, ctx, 0, 0, 0, map[string]interface{}{
		"response_time": 12, "resolution_time": 34,
	}, dto.InheritModeOverride)
	qa0387Config(t, client, ctx, tenant.ID, dept.ID, 0, map[string]interface{}{
		"response_time": 7,
	}, dto.InheritModeExtend)

	logger := zaptest.NewLogger(t).Sugar()
	approvalSvc := NewApprovalService(client, logger)
	slaSvc := qa0387Service(t, client)
	slaSvc.SetSLAStore(sla.NewStore(client, slaSvc.engine))
	svc := NewTicketService(&TicketServiceConfig{
		Repository:      ticketrepo.NewEntRepository(client, logger),
		Client:          client,
		Logger:          logger,
		ApprovalService: approvalSvc,
		SLAService:      slaSvc,
	})

	created, err := svc.CreateTicket(ctx, &dto.CreateTicketRequest{
		Title:       "QA0387 配置继承工单",
		Description: "验证创建链路消费 SLA 域配置",
		Priority:    "high",
		Type:        "incident",
		RequesterID: user.ID,
	}, tenant.ID)
	require.NoError(t, err)
	require.NotNil(t, created)

	audit := qa0387Audit(t, client, ctx, tenant.ID, created.ID)
	assert.Equal(t, "applied", audit["decision"])
	assert.Equal(t, "department", audit["sourceScope"])
	assert.Equal(t, "incident", audit["configKey"])
	assert.NotEmpty(t, audit["sourceConfigId"])

	stored := client.Ticket.GetX(ctx, created.ID)
	assert.False(t, stored.SLAResponseDeadline.IsZero())
	assert.False(t, stored.SLAResolutionDeadline.IsZero())
	state, err := client.SLAState.Query().
		Where(slastate.TenantIDEQ(tenant.ID), slastate.AggregateTypeEQ("ticket"), slastate.AggregateIDEQ(created.ID)).
		Only(ctx)
	require.NoError(t, err, "SLA 权威状态必须随工单创建落库")
	assert.False(t, state.ResponseDeadline.IsZero())
	assert.False(t, state.ResolutionDeadline.IsZero())
}

// TestTicketSLAService_PrioritylessServiceRequestBindsSeededDefinition 锁定 P1-C：
// 服务请求领域没有 priority 字段，bindSLAOnCreate 以空优先级调用
// CalculateSLADeadlineFromRequest("service_request", "")；而空卷 seeder 与
// sql/init_sla.sql 为 service_request 建立的标准 SLA 定义带名义档位 priority='medium'。
// 若匹配链只接受 priority IS NULL，默认安装下所有服务请求都会静默 unbound
// （sla_states 0 行、bound=false），既不记录首响/解决时限，也不进入逾期检测。
func TestTicketSLAService_PrioritylessServiceRequestBindsSeededDefinition(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	slaService := NewTicketSLAService(client, zaptest.NewLogger(t).Sugar())
	slaService.SetSLAStore(sla.NewStore(client, slaService.engine))
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("V17 P1-C Tenant").
		SetCode("v17-p1c-sr-sla").
		SetDomain("v17-p1c-sr-sla.example.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	// 与 pkg/seeder/seeder.go / sql/init_sla.sql 同口径的种子定义。
	seeded, err := client.SLADefinition.Create().
		SetName("SLA-服务请求").
		SetServiceType("service_request").
		SetPriority("medium").
		SetResponseTime(480).
		SetResolutionTime(4320).
		SetIsActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// 正例：无优先级的 service_request 必须命中租户唯一可用的 service_request SLA 定义。
	result, err := slaService.CalculateSLADeadlineFromRequest(ctx, tenant.ID, "service_request", "")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, seeded.ID, result.SLADefinitionID, "服务请求无优先级，应命中租户唯一可用的 service_request SLA 定义")
	require.NotNil(t, result.ResponseDeadline)
	require.NotNil(t, result.ResolutionDeadline)
	assert.Equal(t, 3840*time.Minute, result.ResolutionDeadline.Sub(*result.ResponseDeadline),
		"解决时限 4320 分钟 - 响应时限 480 分钟")

	// 两条路径（计算截止时间 / 查询展示）结论必须一致，不得分叉。
	lookup, err := slaService.getSLADefinition(ctx, tenant.ID, "service_request", "")
	require.NoError(t, err)
	assert.Equal(t, seeded.ID, lookup.ID, "getSLADefinition 与 CalculateSLADeadlineFromRequest 必须命中同一定义")

	// 持久化路径：SaveDeadlines 写出的 sla_states 必须带真实 definitionID 与时限。
	store := slaService.SLAStore()
	require.NotNil(t, store)
	require.NoError(t, store.SaveDeadlines(ctx, tenant.ID, "service_request", 77,
		result.SLADefinitionID, result.ResponseDeadline, result.ResolutionDeadline))
	state, err := client.SLAState.Query().
		Where(slastate.TenantIDEQ(tenant.ID), slastate.AggregateTypeEQ("service_request"), slastate.AggregateIDEQ(77)).
		Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, seeded.ID, state.SLADefinitionID)
	assert.Equal(t, "active", state.Status)
	assert.False(t, state.ResponseDeadline.IsZero())
	assert.False(t, state.ResolutionDeadline.IsZero())

	// 反向控制 1：有优先级的工单类型不得借走 service_request 的定义（QA-0450 档位隔离不放松）。
	incidentResult, err := slaService.CalculateSLADeadlineFromRequest(ctx, tenant.ID, "incident", "critical")
	require.NoError(t, err)
	require.NotNil(t, incidentResult)
	assert.Zero(t, incidentResult.SLADefinitionID, "incident 不得跨服务类型命中 service_request 定义")

	// 反向控制 2：无可用 service_request 定义时仍须如实上报未绑定，不得伪造默认 SLA。
	emptyTenant, err := client.Tenant.Create().
		SetName("V17 P1-C Empty Tenant").
		SetCode("v17-p1c-sr-sla-empty").
		SetDomain("v17-p1c-sr-sla-empty.example.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	unbound, err := slaService.CalculateSLADeadlineFromRequest(ctx, emptyTenant.ID, "service_request", "")
	require.NoError(t, err)
	require.NotNil(t, unbound)
	assert.Zero(t, unbound.SLADefinitionID, "未配置 SLA 定义时不得伪造绑定")

	// 确定性：多条同类型定义时按 ID 升序取首条，不随查询计划漂移。
	_, err = client.SLADefinition.Create().
		SetName("SLA-服务请求-备选").
		SetServiceType("service_request").
		SetPriority("low").
		SetResponseTime(60).
		SetResolutionTime(600).
		SetIsActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	second, err := slaService.CalculateSLADeadlineFromRequest(ctx, tenant.ID, "service_request", "")
	require.NoError(t, err)
	assert.Equal(t, seeded.ID, second.SLADefinitionID, "多条候选必须按 ID 升序确定性取首条")
}
