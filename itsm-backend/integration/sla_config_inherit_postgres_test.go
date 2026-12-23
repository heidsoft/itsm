package integration

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/auditlog"
	"itsm-backend/ent/domainconfig"
	"itsm-backend/ent/enttest"
	services "itsm-backend/internal/services"
)

// QA-0387 真实 PostgreSQL 验收：SLA 策略经统一配置服务继承，配置并发更新
// 不丢版本，业务读取始终得到有限截止时间，审计可追溯，事务回滚与唯一索引生效。
//
// 未设置 ITSM_QA0387_SLA_DSN 时明确 SKIP（BLOCKED），不用 SQLite 冒充并发验收。
func qa0387PGDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_QA0387_SLA_DSN")
	if dsn == "" {
		t.Skip("ITSM_QA0387_SLA_DSN not set: real PostgreSQL SLA config closure is BLOCKED")
	}
	return dsn
}

func TestQA0387_PostgresSLAConfigClosure(t *testing.T) {
	dsn := qa0387PGDSN(t)
	client := enttest.Open(t, "postgres", dsn)
	defer client.Close()
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	// 专用测试库：清理上一轮同 key 配置，保证用例可重复执行。
	_, err := client.DomainConfig.Delete().
		Where(domainconfig.ConfigTypeEQ(services.SLAConfigType), domainconfig.ConfigKeyEQ("incident")).
		Exec(ctx)
	require.NoError(t, err)

	tn, err := client.Tenant.Create().
		SetName("QA0387 PG Tenant " + suffix).
		SetCode("qa0387-pg-" + suffix).
		SetStatus("active").
		SetType("internal").
		SetBillingEnabled(false).
		Save(ctx)
	require.NoError(t, err)
	dept, err := client.Department.Create().
		SetName("qa0387-pg-dept-" + suffix).
		SetCode("qa0387-pg-dept-" + suffix).
		SetTenantID(tn.ID).
		Save(ctx)
	require.NoError(t, err)
	u, err := client.User.Create().
		SetUsername("qa0387-pg-user-" + suffix).
		SetEmail("qa0387-pg-" + suffix + "@example.test").
		SetName("QA0387 PG User").
		SetPasswordHash("hashed").
		SetRole("end_user").
		SetActive(true).
		SetTenantID(tn.ID).
		SetDepartmentID(dept.ID).
		Save(ctx)
	require.NoError(t, err)
	tk, err := client.Ticket.Create().
		SetTitle("QA0387 PG SLA config ticket").
		SetDescription("real PostgreSQL SLA config closure").
		SetPriority("high").
		SetType("incident").
		SetStatus("open").
		SetTicketNumber("QA0387-PG-" + suffix).
		SetTenantID(tn.ID).
		SetRequesterID(u.ID).
		SetDepartmentID(dept.ID).
		Save(ctx)
	require.NoError(t, err)

	seed := func(tenantID, deptID int, value map[string]interface{}, mode string) *ent.DomainConfig {
		t.Helper()
		row, err := client.DomainConfig.Create().
			SetConfigType(services.SLAConfigType).
			SetConfigKey("incident").
			SetConfigValue(value).
			SetInheritMode(mode).
			SetTenantID(tenantID).
			SetDepartmentID(deptID).
			SetTeamID(0).
			SetIsActive(true).
			Save(ctx)
		require.NoError(t, err)
		return row
	}
	globalRow := seed(0, 0, map[string]interface{}{
		"response_time": 60, "resolution_time": 480,
	}, dto.InheritModeOverride)
	tenantRow := seed(tn.ID, 0, map[string]interface{}{"response_time": 30}, dto.InheritModeExtend)
	deptRow := seed(tn.ID, dept.ID, map[string]interface{}{"response_time": 15}, dto.InheritModeExtend)

	logger := zaptest.NewLogger(t).Sugar()
	configSvc := services.NewConfigInheritanceService(client, logger)
	slaSvc := services.NewTicketSLAService(client, logger)
	slaSvc.SetConfigResolver(configSvc)

	// 顺序验收：global → tenant → department 字段级继承。
	result, err := slaSvc.CalculateSLADeadlineForTicket(ctx, tn.ID, tk.ID, 0, 0, 0, "incident", "high")
	require.NoError(t, err)
	require.NotNil(t, result.ResponseDeadline)
	require.NotNil(t, result.ResolutionDeadline)
	assert.WithinDuration(t, time.Now().Add(15*time.Minute), *result.ResponseDeadline, 5*time.Second)
	assert.WithinDuration(t, time.Now().Add(480*time.Minute), *result.ResolutionDeadline, 5*time.Second)

	resolved, err := configSvc.GetEffectiveConfig(ctx, tn.ID, dept.ID, 0, services.SLAConfigType, "incident")
	require.NoError(t, err)
	assert.Equal(t, "department", resolved.FieldSources["response_time"].SourceScope)
	assert.Equal(t, deptRow.ID, resolved.FieldSources["response_time"].SourceConfigID)
	assert.Equal(t, "global", resolved.FieldSources["resolution_time"].SourceScope)
	assert.Equal(t, globalRow.ID, resolved.FieldSources["resolution_time"].SourceConfigID)
	assert.Contains(t, resolved.FieldSources["response_time"].InheritancePath, "tenant")
	assert.NotEqual(t, tenantRow.ID, resolved.FieldSources["response_time"].SourceConfigID)

	// 并发验收：4 个版本更新 + 8 个业务读取，全部在真实 PG 上执行。
	errCh := make(chan error, 16)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if err := configSvc.SetConfig(ctx, tn.ID, dept.ID, 0, services.SLAConfigType, "incident",
				map[string]interface{}{"response_time": 20 + n}, dto.InheritModeExtend, "concurrent update"); err != nil {
				errCh <- fmt.Errorf("concurrent SetConfig: %w", err)
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := slaSvc.CalculateSLADeadlineForTicket(ctx, tn.ID, tk.ID, 0, 0, 0, "incident", "high")
			if err != nil {
				errCh <- fmt.Errorf("concurrent SLA read: %w", err)
				return
			}
			if res.ResponseDeadline == nil || res.ResolutionDeadline == nil ||
				res.ResponseDeadline.Before(time.Now().Add(-time.Hour)) ||
				res.ResolutionDeadline.Before(time.Now().Add(-time.Hour)) {
				errCh <- fmt.Errorf("concurrent SLA read produced non-finite deadline: %+v", res)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	updated, err := client.DomainConfig.Query().
		Where(
			domainconfig.TenantIDEQ(tn.ID),
			domainconfig.DepartmentIDEQ(dept.ID),
			domainconfig.ConfigTypeEQ(services.SLAConfigType),
			domainconfig.ConfigKeyEQ("incident"),
		).
		Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, deptRow.Version+4, updated.Version, "乐观锁不得静默丢更新")

	auditCount, err := client.AuditLog.Query().
		Where(
			auditlog.TenantIDEQ(tn.ID),
			auditlog.ActionEQ("sla_config_evaluated"),
			auditlog.ResourceEQ(fmt.Sprintf("ticket:%d", tk.ID)),
		).
		Count(ctx)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, auditCount, 9, "每次 SLA 配置评估都必须留审计（1 次顺序 + 8 次并发读取）")

	// 事务回滚：事务内创建的配置不得对外可见。
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	_, err = tx.DomainConfig.Create().
		SetConfigType(services.SLAConfigType).
		SetConfigKey("problem").
		SetConfigValue(map[string]interface{}{"response_time": 1, "resolution_time": 1}).
		SetInheritMode(dto.InheritModeOverride).
		SetTenantID(tn.ID).
		SetDepartmentID(dept.ID).
		SetIsActive(true).
		Save(ctx)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	_, err = client.DomainConfig.Query().
		Where(
			domainconfig.TenantIDEQ(tn.ID),
			domainconfig.DepartmentIDEQ(dept.ID),
			domainconfig.ConfigTypeEQ(services.SLAConfigType),
			domainconfig.ConfigKeyEQ("problem"),
		).
		Only(ctx)
	assert.True(t, ent.IsNotFound(err), "回滚后配置必须不可见")

	// 唯一索引：同作用域重复配置必须被数据库拒绝。
	_, err = client.DomainConfig.Create().
		SetConfigType(services.SLAConfigType).
		SetConfigKey("incident").
		SetConfigValue(map[string]interface{}{"response_time": 1, "resolution_time": 1}).
		SetInheritMode(dto.InheritModeOverride).
		SetTenantID(tn.ID).
		SetDepartmentID(dept.ID).
		SetIsActive(true).
		Save(ctx)
	assert.Error(t, err, "唯一索引应阻止同作用域重复配置")

	// 跨租隔离：他租配置不得进入本租来源解释。
	other, err := client.Tenant.Create().
		SetName("QA0387 PG Other " + suffix).
		SetCode("qa0387-pg-other-" + suffix).
		SetStatus("active").
		SetType("internal").
		SetBillingEnabled(false).
		Save(ctx)
	require.NoError(t, err)
	_ = seed(other.ID, 0, map[string]interface{}{"response_time": 1, "resolution_time": 1}, dto.InheritModeOverride)
	own, err := configSvc.GetEffectiveConfig(ctx, tn.ID, dept.ID, 0, services.SLAConfigType, "incident")
	require.NoError(t, err)
	assert.NotEqual(t, 1, own.FieldSources["response_time"].Value)
}
