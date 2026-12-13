package service

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// metricsTenant 创建仪表盘测试租户与部署
func metricsTenant(t *testing.T, client *ent.Client) (*ent.Tenant, *ent.ProcessDeployment) {
	t.Helper()
	ctx := context.Background()
	tenant, err := client.Tenant.Create().
		SetName("Metrics Tenant").
		SetCode("METRICS-" + fmt.Sprint(time.Now().UnixNano())).
		SetDomain("metrics.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	deployment, err := client.ProcessDeployment.Create().
		SetDeploymentID("DEP-METRICS-" + fmt.Sprint(time.Now().UnixNano())).
		SetDeploymentName("Metrics Deployment").
		SetDeploymentSource("test").
		SetTenantID(tenant.ID).
		SetIsActive(true).
		Save(ctx)
	require.NoError(t, err)
	return tenant, deployment
}

// metricsDef 在同一租户下创建带 SLA 配置的流程定义
func metricsDef(t *testing.T, client *ent.Client, tenant *ent.Tenant, deployment *ent.ProcessDeployment, key string, deadlineMinutes, warningMinutes float64) *ent.ProcessDefinition {
	t.Helper()
	def, err := client.ProcessDefinition.Create().
		SetKey(key).
		SetName(key).
		SetVersion("1.0.0").
		SetTenantID(tenant.ID).
		SetDeploymentID(deployment.ID).
		SetBpmnXML([]byte(testBPMNXML)).
		SetProcessVariables(map[string]interface{}{
			"sla": map[string]interface{}{
				"deadline_minutes":    deadlineMinutes,
				"warning_minutes":     warningMinutes,
				"business_hours_only": false,
			},
		}).
		Save(context.Background())
	require.NoError(t, err)
	return def
}

func TestRound1(t *testing.T) {
	assert.Equal(t, 97.1, round1(97.14285714285714))
	assert.Equal(t, 4.8, round1(4.761904761904762))
	assert.Equal(t, 0.0, round1(0))
	assert.Equal(t, 100.0, round1(100))
}

// TestBPMNSLAService_ZeroSampleHonestRate 无样本时不得报成 100% 合规
func TestBPMNSLAService_ZeroSampleHonestRate(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	slaService := NewBPMNSLAService(client, zaptest.NewLogger(t).Sugar())
	rate, compliant, total, err := slaService.GetSLAComplianceRate(
		context.Background(), "no_such_process", time.Now().Add(-24*time.Hour), time.Now(), 1)
	require.NoError(t, err)
	assert.Equal(t, 0.0, rate)
	assert.Equal(t, 0, compliant)
	assert.Equal(t, 0, total)
}

// TestBPMNMetricsService_DashboardZeroSample 仪表盘聚合：无任何已完成样本时合规率为 0，
// 而不是把每个定义伪装成 100% 后取平均。
func TestBPMNMetricsService_DashboardZeroSample(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	ctx := context.Background()
	svc := NewBPMNMetricsService(client, zaptest.NewLogger(t).Sugar())

	tenant, deployment := metricsTenant(t, client)
	metricsDef(t, client, tenant, deployment, "dash_zero_sample", 480, 360)

	metrics, err := svc.GetDashboardMetrics(ctx, tenant.ID, time.Now().AddDate(0, 0, -7), time.Now())
	require.NoError(t, err)
	assert.Equal(t, 0.0, metrics.SLAComplianceRate)
}

// TestBPMNMetricsService_DashboardWeightedRate 仪表盘合规率按已完成实例加权聚合：
// 单个超时样本 => 0%。
func TestBPMNMetricsService_DashboardWeightedRate(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	ctx := context.Background()
	svc := NewBPMNMetricsService(client, zaptest.NewLogger(t).Sugar())

	tenant, deployment := metricsTenant(t, client)
	def := metricsDef(t, client, tenant, deployment, "dash_weighted", 60, 45)

	// 已完成但严重超时（deadline=60min，30小时前启动）=> breached
	_, err := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-DASH-W-001").
		SetBusinessKey("dash-w-1").
		SetProcessDefinitionKey(def.Key).
		SetProcessDefinitionID(def.ID).
		SetStatus("completed").
		SetTenantID(tenant.ID).
		SetStartTime(time.Now().Add(-30 * time.Hour)).
		SetEndTime(time.Now().Add(-30 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	metrics, err := svc.GetDashboardMetrics(ctx, tenant.ID, time.Now().AddDate(0, 0, -7), time.Now())
	require.NoError(t, err)
	assert.Equal(t, 0.0, metrics.SLAComplianceRate)

	// 直接验证单定义合规率：全部超时 => 0
	rate, compliant, total, err := svc.slaService.GetSLAComplianceRate(ctx, def.Key, time.Now().AddDate(0, 0, -7), time.Now(), tenant.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Equal(t, 0, compliant)
	assert.Equal(t, 0.0, rate)
}

// TestBPMNMetricsService_HealthScoreRounded 健康度评分保留一位小数。
// 7 健康 + 1 警告 + 1 严重 => (700+50)/9 = 83.333… => 83.3；
// 启动时间以当天 09:00 为基准偏移，避开营业时间跨天造成的时刻依赖。
func TestBPMNMetricsService_HealthScoreRounded(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	ctx := context.Background()
	svc := NewBPMNMetricsService(client, zaptest.NewLogger(t).Sugar())

	tenant, deployment := metricsTenant(t, client)
	now := time.Now()
	// 基准日取“最近一个工作日（含今天）的 09:00”：周末运行时营业时间截止会顺延到
	// 下一个工作日，固定在当前时刻的日期会让分类随星期漂移
	baseDay := now
	for baseDay.Weekday() == time.Saturday || baseDay.Weekday() == time.Sunday {
		baseDay = baseDay.AddDate(0, 0, -1)
	}
	base := time.Date(baseDay.Year(), baseDay.Month(), baseDay.Day(), 9, 0, 0, 0, now.Location())
	healthyDef := metricsDef(t, client, tenant, deployment, "dash_health_healthy", 600, 540)
	warningDef := metricsDef(t, client, tenant, deployment, "dash_health_warning", 50, 40)
	breachedDef := metricsDef(t, client, tenant, deployment, "dash_health_breached", 10, 5)

	createInstance := func(def *ent.ProcessDefinition, prefix string, start time.Time) {
		_, err := client.ProcessInstance.Create().
			SetProcessInstanceID(fmt.Sprintf("PI-DASH-%s-%03d", prefix, len(prefix)+int(start.Unix())%1000)).
			SetBusinessKey(prefix).
			SetProcessDefinitionKey(def.Key).
			SetProcessDefinitionID(def.ID).
			SetStatus("running").
			SetTenantID(tenant.ID).
			SetStartTime(start).
			Save(ctx)
		require.NoError(t, err)
	}

	for i := 0; i < 7; i++ {
		createInstance(healthyDef, fmt.Sprintf("HH%d", i), base.Add(5*time.Minute))
	}
	createInstance(warningDef, "HW", base.Add(45*time.Minute))
	createInstance(breachedDef, "HB", base.Add(20*time.Minute))

	health := svc.calculateProcessHealth(ctx, tenant.ID)
	require.NotNil(t, health)
	// 营业日历会把周末的截止时间顺延，分类数量随运行日变化；
	// 评分必须等于按公式加权后的舍入值。
	sampled := health.Healthy + health.Warning + health.Critical
	require.Equal(t, 9, sampled, "全部实例都应被分类")
	expected := round1(float64(health.Healthy*100+health.Warning*50) / float64(sampled))
	assert.Equal(t, expected, health.HealthScore)
	assert.InDelta(t, math.Round(health.HealthScore*10), health.HealthScore*10, 1e-6,
		"健康度评分最多保留一位小数")
	if health.Warning+health.Critical > 0 {
		assert.NotEqual(t, 100.0, health.HealthScore, "存在非健康实例时不得满分")
	}
}

// TestBPMNMetricsService_TaskDistributionRounded 任务分布占比保留一位小数：
// 20 created + 1 completed => 1/21 = 4.7619… => 4.8
func TestBPMNMetricsService_TaskDistributionRounded(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	ctx := context.Background()
	svc := NewBPMNMetricsService(client, zaptest.NewLogger(t).Sugar())

	tenant, deployment := metricsTenant(t, client)
	def := metricsDef(t, client, tenant, deployment, "dash_task_dist", 480, 360)
	instance, err := client.ProcessInstance.Create().
		SetProcessInstanceID("PI-DASH-TD-001").
		SetBusinessKey("td").
		SetProcessDefinitionKey(def.Key).
		SetProcessDefinitionID(def.ID).
		SetStatus("running").
		SetTenantID(tenant.ID).
		SetStartTime(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	createMetricsTask := func(status string, i int) {
		_, err := client.ProcessTask.Create().
			SetTaskID(fmt.Sprintf("TASK-DASH-TD-%s-%03d", status, i)).
			SetTaskDefinitionKey("Task_1").
			SetTaskName("任务").
			SetTaskType("user_task").
			SetProcessDefinitionKey(def.Key).
			SetProcessInstanceID(instance.ID).
			SetStatus(status).
			SetTenantID(tenant.ID).
			Save(ctx)
		require.NoError(t, err)
	}
	for i := 0; i < 20; i++ {
		createMetricsTask("created", i)
	}
	createMetricsTask("completed", 0)

	dist := svc.getTaskDistribution(ctx, tenant.ID)
	require.Len(t, dist, 2)
	for _, d := range dist {
		if d.Status == "completed" {
			assert.Equal(t, 4.8, d.Percent)
		} else {
			assert.Equal(t, 95.2, d.Percent)
		}
	}
}

// TestBPMNMetricsService_ProcessMetricsWindowAndScope 锁住单流程指标的两个口径：
// 进行中数量必须与总实例数共用同一时间窗（否则出现「总实例数 0 / 进行中 5」），
// 平均完成时间必须只统计当前流程（否则单流程卡片展示的是全租户均值）。
func TestBPMNMetricsService_ProcessMetricsWindowAndScope(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	ctx := context.Background()
	svc := NewBPMNMetricsService(client, zaptest.NewLogger(t).Sugar())

	tenant, deployment := metricsTenant(t, client)
	defA := metricsDef(t, client, tenant, deployment, "proc_window_a", 60, 45)
	defB := metricsDef(t, client, tenant, deployment, "proc_window_b", 60, 45)

	now := time.Now()
	start := now.Add(-time.Hour)
	end := now.Add(time.Minute)

	createInstance := func(id, key string, defID int, status string, started, ended time.Time) {
		t.Helper()
		builder := client.ProcessInstance.Create().
			SetProcessInstanceID(id).
			SetBusinessKey(id).
			SetProcessDefinitionKey(key).
			SetProcessDefinitionID(defID).
			SetStatus(status).
			SetTenantID(tenant.ID).
			SetStartTime(started)
		if !ended.IsZero() {
			builder = builder.SetEndTime(ended)
		}
		_, err := builder.Save(ctx)
		require.NoError(t, err)
	}

	// 窗口外启动、至今仍在运行：不得计入窗口内的进行中实例。
	createInstance("PI-WIN-A-RUN-OUT", defA.Key, defA.ID, "running", now.Add(-48*time.Hour), time.Time{})
	// 窗口内启动的运行中实例。
	createInstance("PI-WIN-A-RUN-IN", defA.Key, defA.ID, "running", now.Add(-30*time.Minute), time.Time{})
	// 窗口内完成、耗时 5 分钟的实例。
	createInstance("PI-WIN-A-DONE", defA.Key, defA.ID, "completed", now.Add(-10*time.Minute), now.Add(-5*time.Minute))
	// 另一流程的已完成实例耗时 9 分钟，不得稀释 defA 的平均完成时间。
	createInstance("PI-WIN-B-DONE", defB.Key, defB.ID, "completed", now.Add(-10*time.Minute), now.Add(-time.Minute))

	metrics, err := svc.GetProcessMetrics(ctx, defA.Key, tenant.ID, start, end)
	require.NoError(t, err)
	assert.Equal(t, 2, metrics.TotalInstances)
	assert.Equal(t, 1, metrics.RunningInstances, "窗口外启动的运行中实例不得计入")
	assert.Equal(t, 1, metrics.CompletedInstances)
	assert.Equal(t, 50.0, metrics.CompletionRate)
	assert.Equal(t, 5.0, metrics.AvgCompletionTime, "平均完成时间只统计当前流程")
}

// TestBPMNMetricsService_ProcessMetricsExposesSLASamples 单定义指标必须带出合规样本量。
//
// 为什么这条比「少两个字段」严重：GetProcessMetrics 在零样本时如实返回
// SLAComplianceRate=0，但调用方只看得到一个 0——它与「真实 0% 合规」在报表上
// 完全一样，而两者的管理动作方向相反（前者该去配 SLA / 等流程跑完，后者该去
// 查超时）。DashboardMetrics 早已带出 slaCompliantSamples/slaTotalSamples，
// 单定义这条路径此前把它丢掉了（`slaRate, _, _, err :=`），于是 /workflow/sla
// 只能把零样本画成红色 0%。
func TestBPMNMetricsService_ProcessMetricsExposesSLASamples(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	ctx := context.Background()
	svc := NewBPMNMetricsService(client, zaptest.NewLogger(t).Sugar())

	tenant, deployment := metricsTenant(t, client)
	def := metricsDef(t, client, tenant, deployment, "proc_sla_samples", 60, 45)
	start := time.Now().AddDate(0, 0, -7)
	end := time.Now()

	t.Run("零样本时样本量为0且合规率为0", func(t *testing.T) {
		metrics, err := svc.GetProcessMetrics(ctx, def.Key, tenant.ID, start, end)
		require.NoError(t, err)
		assert.Equal(t, 0.0, metrics.SLAComplianceRate)
		assert.Equal(t, 0, metrics.SLATotalSamples, "无已完成实例时样本量必须为 0，供调用方识别暂无数据")
		assert.Equal(t, 0, metrics.SLACompliantSamples)
	})

	t.Run("有样本时样本量与合规率同源", func(t *testing.T) {
		// 已完成但严重超时（deadline=60min，30 小时前启动）=> breached，不计入达标。
		_, err := client.ProcessInstance.Create().
			SetProcessInstanceID("PI-PROC-SLA-001").
			SetBusinessKey("proc-sla-1").
			SetProcessDefinitionKey(def.Key).
			SetProcessDefinitionID(def.ID).
			SetStatus("completed").
			SetTenantID(tenant.ID).
			SetStartTime(time.Now().Add(-30 * time.Hour)).
			SetEndTime(time.Now().Add(-30 * time.Hour)).
			Save(ctx)
		require.NoError(t, err)

		metrics, err := svc.GetProcessMetrics(ctx, def.Key, tenant.ID, start, end)
		require.NoError(t, err)
		// 真实 0% 合规：与零样本的 rate 相同，样本量是唯一可区分信号。
		assert.Equal(t, 0.0, metrics.SLAComplianceRate)
		assert.Equal(t, 1, metrics.SLATotalSamples, "有已完成实例时样本量必须非 0")
		assert.Equal(t, 0, metrics.SLACompliantSamples)

		// 与底层 SLA 服务同源，防止指标层自行编造样本量。
		rate, compliant, total, err := svc.slaService.GetSLAComplianceRate(ctx, def.Key, start, end, tenant.ID)
		require.NoError(t, err)
		assert.Equal(t, rate, metrics.SLAComplianceRate)
		assert.Equal(t, compliant, metrics.SLACompliantSamples)
		assert.Equal(t, total, metrics.SLATotalSamples)
	})
}
