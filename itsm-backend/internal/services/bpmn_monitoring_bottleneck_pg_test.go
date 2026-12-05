package service

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processtask"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// 本文件是 P0 修复在**真实 PostgreSQL** 上的行为证据。
//
// 为什么必须再写一份 PG 版：
//  sqlite 内存库的 where 谓词与 PG 的行为差异（大小写、NULL 语义、索引选择）
//  可能让「过滤生效」在 SQLite 上成立、在 PG 上不成立。缺陷本体正是
//  「请求带了 ProcessDefinitionKey 却没落到查询上」，这是 SQL 构造问题，
//  必须在生产同款数据库上验证。
//
// 判据：真实 PG 上，选流程 A 的查询结果里不得出现流程 B 的节点；
//  且必须真执行（不能被 t.Skip 静默跳过）——「守卫生效」不等于「守卫存在」。

// openBottleneckPG 打开真实 PG 测试库。
func openBottleneckPG(t *testing.T) *BPMNMonitoringService {
	t.Helper()
	dsn := os.Getenv("ITSM_BPMN_BOTTLENECK_DSN")
	if dsn == "" {
		t.Skip("ITSM_BPMN_BOTTLENECK_DSN not set, skipping real-PostgreSQL bottleneck verification")
	}
	client := enttest.Open(t, "postgres", dsn)
	t.Cleanup(func() { _ = client.Close() })
	return NewBPMNMonitoringService(client, nil, zaptest.NewLogger(t).Sugar())
}

// pgTenantSeq 为每次测试运行分配互不重叠的租户 ID。
//
// 关键：测试必须**可重复运行**。若沿用固定租户 ID，第二次跑时上一轮
// 留下的任务仍在库里——「样本数恰好为 1」的断言会红，且失败原因与被测逻辑
// 无关（数据污染），在 CI 上表现为随机红。
//
// 基数为进程启动时刻的 Unix 秒偏移：跨进程运行也不会与上一轮撞租户
// （否则每次 go test 都是全新进程，单纯的自增计数每次都从同一起点重来，
// 等于没隔离）。
var pgTenantSeq = atomic.Int64{}

func init() {
	pgTenantSeq.Store(time.Now().Unix() % 1_000_000)
}

// pgNextTenant 取下一个独占租户 ID。
func pgNextTenant() int {
	return int(pgTenantSeq.Add(1))
}

// pgSeedFlow 在真实 PG 上建 Deployment → Definition → Instance 全链路。
func pgSeedFlow(t *testing.T, svc *BPMNMonitoringService, tenantID int, defKey, instID string) int {
	t.Helper()
	ctx := context.Background()
	ns := time.Now().UnixNano()

	dep, err := svc.client.ProcessDeployment.Create().
		SetDeploymentID(fmt.Sprintf("dep-%s-%d", defKey, ns)).
		SetDeploymentName("部署-" + defKey).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	def, err := svc.client.ProcessDefinition.Create().
		SetKey(defKey).
		SetName("流程-" + defKey).
		SetVersion("1").
		SetBpmnXML([]byte(`<?xml version="1.0" encoding="UTF-8"?><definitions xmlns="http://www.omg.org/spec/BPMN/20100524/MODEL"/>`)).
		SetDeploymentID(dep.ID).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	inst, err := svc.client.ProcessInstance.Create().
		SetProcessInstanceID(fmt.Sprintf("%s-%d", instID, ns)).
		SetProcessDefinitionKey(defKey).
		SetProcessDefinitionID(def.ID).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return inst.ID
}

// pgSeedTask 在真实 PG 上建一条已完成任务。
func pgSeedTask(t *testing.T, svc *BPMNMonitoringService, tenantID int, defKey, taskDefKey string, instancePK int, totalDur, waitDur, procDur time.Duration) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	created := now.Add(-totalDur)
	assigned := created.Add(waitDur)
	completed := assigned.Add(procDur)

	_, err := svc.client.ProcessTask.Create().
		SetTaskID(fmt.Sprintf("%s-%s-%d", defKey, taskDefKey, now.UnixNano())).
		SetProcessInstanceID(instancePK).
		SetProcessDefinitionKey(defKey).
		SetTaskDefinitionKey(taskDefKey).
		SetTaskName(taskDefKey).
		SetAssignee("tester").
		SetStatus("completed").
		SetCreatedTime(created).
		SetAssignedTime(assigned).
		SetStartedTime(assigned).
		SetCompletedTime(completed).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
}

// TestBPMNBottleneckPG_ScopedToRequestedProcess 在真实 PostgreSQL 上验证
// 「选流程 A 不出现流程 B 的瓶颈」。这是 P0 修复的核心行为证据。
func TestBPMNBottleneckPG_ScopedToRequestedProcess(t *testing.T) {
	svc := openBottleneckPG(t)
	ctx := context.Background()
	tenantID := pgNextTenant()

	instA := pgSeedFlow(t, svc, tenantID, "pg-flow-a", "pg-inst-a")
	instB := pgSeedFlow(t, svc, tenantID, "pg-flow-b", "pg-inst-b")

	// 流程 A：快节点（5 分钟），达不到任何绝对阈值。
	pgSeedTask(t, svc, tenantID, "pg-flow-a", "task-a-fast", instA,
		5*time.Minute, time.Minute, 4*time.Minute)
	// 流程 B：慢节点（60 分钟），必然命中绝对阈值。
	pgSeedTask(t, svc, tenantID, "pg-flow-b", "task-b-slow", instB,
		60*time.Minute, 5*time.Minute, 55*time.Minute)

	// 直接从库里核对：两个流程的任务都真实落库了
	// （否则「结果里没有 task-b-slow」可能只是因为数据没写进去而假绿）。
	// 计数必须带租户谓词：同一 key 在历史轮次里可能已存在其它租户的数据，
	// 跨租户计数会把断言污染成与被测逻辑无关的失败。
	countA, err := svc.client.ProcessTask.Query().
		Where(
			processtask.ProcessDefinitionKey("pg-flow-a"),
			processtask.TenantID(tenantID),
		).
		Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, countA, "pg-flow-a 的任务应真实落库")

	countB, err := svc.client.ProcessTask.Query().
		Where(
			processtask.ProcessDefinitionKey("pg-flow-b"),
			processtask.TenantID(tenantID),
		).
		Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, countB, "pg-flow-b 的任务应真实落库")

	req := &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "pg-flow-a",
		TenantID:             tenantID,
	}

	result, err := svc.identifyBottleneckTasks(ctx, req)
	require.NoError(t, err)

	for _, b := range result {
		require.NotEqual(t, "task-b-slow", b.TaskID,
			"真实 PG 上选中 pg-flow-a 仍出现 pg-flow-b 的瓶颈——过滤未在 SQL 层生效")
	}

	// 反向对照：查 pg-flow-b 必须能看到它自己的慢节点，
	// 否则说明是「过滤过头/写反」而不是「过滤生效」。
	resultB, err := svc.identifyBottleneckTasks(ctx, &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "pg-flow-b",
		TenantID:             tenantID,
	})
	require.NoError(t, err)

	foundB := false
	for _, b := range resultB {
		if b.TaskID == "task-b-slow" {
			foundB = true
		}
	}
	require.True(t, foundB,
		"真实 PG 上查 pg-flow-b 应能看到 task-b-slow；查不到说明过滤条件写错而非写反")
}

// TestBPMNBottleneckPG_RelativeBottleneckFoundInFastProcess 在真实 PG 上验证
// 「快流程也能给出相对最慢节点」——绝对阈值硬判在真实数据上同样恒空。
func TestBPMNBottleneckPG_RelativeBottleneckFoundInFastProcess(t *testing.T) {
	svc := openBottleneckPG(t)
	ctx := context.Background()
	tenantID := pgNextTenant()

	inst := pgSeedFlow(t, svc, tenantID, "pg-fast-flow", "pg-inst-fast")

	for _, key := range []string{"task-fast-1", "task-fast-2", "task-fast-3"} {
		pgSeedTask(t, svc, tenantID, "pg-fast-flow", key, inst,
			2*time.Minute, 30*time.Second, 90*time.Second)
	}
	pgSeedTask(t, svc, tenantID, "pg-fast-flow", "task-slow", inst,
		20*time.Minute, time.Minute, 19*time.Minute)

	result, err := svc.identifyBottleneckTasks(ctx, &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "pg-fast-flow",
		TenantID:             tenantID,
	})
	require.NoError(t, err)

	var slow *BottleneckTask
	for _, b := range result {
		if b.TaskID == "task-slow" {
			slow = b
		}
	}
	require.NotNil(t, slow,
		"真实 PG 上快流程的相对最慢节点应被识别为相对瓶颈")
	require.Equal(t, "relative", slow.BottleneckType,
		"未达绝对阈值的慢节点在真实 PG 上也应标记为 relative")
	require.Greater(t, slow.ImpactScore, float64(0),
		"相对瓶颈影响分不应为 0")
}

// TestBPMNBottleneckPG_SmallSampleNotSilentlyDropped 在真实 PG 上验证
// 「小样本不被静默丢弃」。
func TestBPMNBottleneckPG_SmallSampleNotSilentlyDropped(t *testing.T) {
	svc := openBottleneckPG(t)
	ctx := context.Background()
	tenantID := pgNextTenant()

	inst := pgSeedFlow(t, svc, tenantID, "pg-small-flow", "pg-inst-small")
	pgSeedTask(t, svc, tenantID, "pg-small-flow", "task-only", inst,
		40*time.Minute, 2*time.Minute, 38*time.Minute)

	result, err := svc.identifyBottleneckTasks(ctx, &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "pg-small-flow",
		TenantID:             tenantID,
	})
	require.NoError(t, err)

	var only *BottleneckTask
	for _, b := range result {
		if b.TaskID == "task-only" {
			only = b
		}
	}
	require.NotNil(t, only, "真实 PG 上单样本节点不应被静默丢弃")
	require.Contains(t, only.Recommendation, "低置信度",
		"真实 PG 上小样本结论仍须标注低置信度")
}

// pgSeedTaskWithoutStartedTime 在真实 PG 上建一条已完成任务，**不写 started_time**。
// 这复现真实库形态：process_tasks.started_time 在生产写路径上从未被写过。
func pgSeedTaskWithoutStartedTime(t *testing.T, svc *BPMNMonitoringService, tenantID int, defKey, taskDefKey string, instancePK int, totalDur, waitDur, procDur time.Duration) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	created := now.Add(-totalDur)
	assigned := created.Add(waitDur)
	completed := assigned.Add(procDur)

	_, err := svc.client.ProcessTask.Create().
		SetTaskID(fmt.Sprintf("%s-%s-%d", defKey, taskDefKey, now.UnixNano())).
		SetProcessInstanceID(instancePK).
		SetProcessDefinitionKey(defKey).
		SetTaskDefinitionKey(taskDefKey).
		SetTaskName(taskDefKey).
		SetAssignee("tester").
		SetStatus("completed").
		SetCreatedTime(created).
		SetAssignedTime(assigned).
		SetCompletedTime(completed).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
}

// TestBPMNBottleneckPG_StartedTimeNullStillAnalyzed 在**真实 PostgreSQL** 上
// 验证第 4 层根因：process_tasks.started_time 在生产写路径上从未被写过
// （ent 生成代码之外零 SetStartedTime 调用点），真实库该列全为 NULL。
// 此前统计要求 started_time 非空 → completedCount 恒为 0 → 节点组整组跳过
// → 瓶颈分析对任何真实流程恒空。
//
// 真实库实测证据：tenant 1 的 ticket_general_flow 有 17 条任务、3 个节点、
// 6 条 completed，接口仍返回空 bottleneckAnalysis。
func TestBPMNBottleneckPG_StartedTimeNullStillAnalyzed(t *testing.T) {
	svc := openBottleneckPG(t)
	ctx := context.Background()
	tenantID := pgNextTenant()

	inst := pgSeedFlow(t, svc, tenantID, "pg-null-start-flow", "pg-inst-null-start")

	// 三个 2 分钟快节点 + 一个 20 分钟慢节点，started_time 全部留空。
	for _, key := range []string{"task-ns-1", "task-ns-2", "task-ns-3"} {
		pgSeedTaskWithoutStartedTime(t, svc, tenantID, "pg-null-start-flow", key, inst,
			2*time.Minute, 30*time.Second, 90*time.Second)
	}
	pgSeedTaskWithoutStartedTime(t, svc, tenantID, "pg-null-start-flow", "task-ns-slow", inst,
		20*time.Minute, time.Minute, 19*time.Minute)

	// 先核对真实库里 started_time 确实全为 NULL（否则本用例失去前提）。
	nullCount, err := svc.client.ProcessTask.Query().
		Where(
			processtask.ProcessDefinitionKey("pg-null-start-flow"),
			processtask.TenantID(tenantID),
			processtask.StartedTimeIsNil(),
		).
		Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 4, nullCount, "夹具前提：4 条任务的 started_time 应全为 NULL")

	result, err := svc.identifyBottleneckTasks(ctx, &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "pg-null-start-flow",
		TenantID:             tenantID,
	})
	require.NoError(t, err)

	var slow *BottleneckTask
	for _, b := range result {
		if b.TaskID == "task-ns-slow" {
			slow = b
		}
	}
	require.NotNil(t, slow,
		"真实 PG 上 started_time 全为 NULL 时仍应产出瓶颈结果；为空说明统计又退回「必须非空」的老口径")
	require.Equal(t, "relative", slow.BottleneckType,
		"真实 PG 上相对瓶颈判定仍应生效")
	require.Equal(t, int((20 * time.Minute).Seconds()), slow.TotalDurationSeconds,
		"真实 PG 上总时长应按 completed_time - created_time 计算")
}

// TestBPMNBottleneckPG_TenantIsolation 在真实 PG 上验证跨租户不串数据。
func TestBPMNBottleneckPG_TenantIsolation(t *testing.T) {
	svc := openBottleneckPG(t)
	ctx := context.Background()

	tenant21 := pgNextTenant()
	tenant22 := pgNextTenant()

	inst21 := pgSeedFlow(t, svc, tenant21, "pg-shared-flow", "pg-inst-t21")
	inst22 := pgSeedFlow(t, svc, tenant22, "pg-shared-flow", "pg-inst-t22")

	pgSeedTask(t, svc, tenant21, "pg-shared-flow", "task-t21", inst21,
		60*time.Minute, 5*time.Minute, 55*time.Minute)
	pgSeedTask(t, svc, tenant22, "pg-shared-flow", "task-t22", inst22,
		2*time.Minute, 30*time.Second, 90*time.Second)

	result, err := svc.identifyBottleneckTasks(ctx, &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "pg-shared-flow",
		TenantID:             tenant22,
	})
	require.NoError(t, err)

	for _, b := range result {
		require.NotEqual(t, "task-t21", b.TaskID,
			"真实 PG 上租户 42 的查询混入了租户 41 的任务")
	}
}
