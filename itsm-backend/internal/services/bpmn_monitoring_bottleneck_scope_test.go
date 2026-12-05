package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processinstance"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// 本文件是「节点瓶颈分析恒空」缺陷的回归锁。
//
// 缺陷本体（改造前）：
//  1. identifyBottleneckTasks 只按 TenantID 过滤，不按 ProcessDefinitionKey 过滤。
//     请求带了流程 Key 却没落到查询上 → 选中流程 A，页面展示流程 B 的瓶颈节点。
//  2. 样本数 < 5 的节点直接 continue 丢弃 → 小样本流程的瓶颈恒为空，
//     页面显示「暂无瓶颈任务」，用户误以为没有瓶颈。
//  3. 只有绝对阈值（P95 处理 > 30 分钟 / 等待 > 15 分钟 / 排队 > 10）。
//     秒级完成的快流程永远不满足 → 瓶颈恒空，且这不是「没有瓶颈」。
//
// 判据设计（按「断言验值不验 key 存在」的纪律）：
//  · 流程隔离用例断言「结果里不含流程 B 的节点 Key」，而不是断言数组非空；
//  · 相对瓶颈用例断言具体瓶颈类型与影响分区间；
//  · 小样本用例断言结果仍含该节点，且建议文案带低置信度标注。
// 每条断言都必须能区分修复前/修复后。

// newBPMNBottleneckClient 建内存库客户端。
func newBPMNBottleneckClient(t *testing.T) *BPMNMonitoringService {
	t.Helper()
	dsn := fmt.Sprintf("file:bpmn_bottleneck_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	return NewBPMNMonitoringService(client, nil, zaptest.NewLogger(t).Sugar())
}

// seedBPMNDefinitionChain 补齐外键链：Deployment → Definition → Instance → Task。
// ProcessTask.process_instance_id 指向 ProcessInstance（主键 id），
// ProcessInstance.process_definition_id 指向 ProcessDefinition，
// ProcessDefinition.deployment_id 指向 ProcessDeployment，三层外键都必须真实存在。
func seedBPMNDefinitionChain(t *testing.T, svc *BPMNMonitoringService, tenantID int, defKey, instID string) {
	t.Helper()
	ctx := context.Background()

	dep, err := svc.client.ProcessDeployment.Create().
		SetDeploymentID("dep-" + defKey).
		SetDeploymentName("部署-" + defKey).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err, "建流程部署失败")

	def, err := svc.client.ProcessDefinition.Create().
		SetKey(defKey).
		SetName("流程-" + defKey).
		SetBpmnXML([]byte(`<?xml version="1.0" encoding="UTF-8"?><definitions xmlns="http://www.omg.org/spec/BPMN/20100524/MODEL"/>`)).
		SetDeploymentID(dep.ID).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err, "建流程定义失败")

	_, err = svc.client.ProcessInstance.Create().
		SetProcessInstanceID(instID).
		SetProcessDefinitionKey(defKey).
		SetProcessDefinitionID(def.ID).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err, "建流程实例失败")
}

// seedBPMNTask 建一条已完成任务。totalDur 为「创建→完成」总耗时。
func seedBPMNTask(t *testing.T, svc *BPMNMonitoringService, tenantID int, defKey, instID, taskDefKey, taskName string, totalDur, waitDur, procDur time.Duration) {
	t.Helper()
	ctx := context.Background()

	// 任务外键指向 ProcessInstance 的数据库主键 id，不是业务 id 字符串。
	inst, err := svc.client.ProcessInstance.Query().
		Where(processinstance.ProcessInstanceID(instID)).
		Only(ctx)
	require.NoError(t, err, "查流程实例主键失败")

	now := time.Now()
	created := now.Add(-totalDur)
	assigned := created.Add(waitDur)
	started := assigned
	completed := started.Add(procDur)
	_, err = svc.client.ProcessTask.Create().
		SetTaskID(fmt.Sprintf("%s-%s-%d", instID, taskDefKey, now.UnixNano())).
		SetProcessInstanceID(inst.ID).
		SetProcessDefinitionKey(defKey).
		SetTaskDefinitionKey(taskDefKey).
		SetTaskName(taskName).
		SetAssignee("tester").
		SetStatus("completed").
		SetCreatedTime(created).
		SetAssignedTime(assigned).
		SetStartedTime(started).
		SetCompletedTime(completed).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err, "建流程任务失败")
}

// TestBPMNBottleneck_ScopedToRequestedProcess 锁死「选流程 A 不出现流程 B 的瓶颈」。
//
// 改造前只按租户过滤，两个流程的任务混在一起；本用例里流程 B 的节点耗时
// 远超绝对阈值（60 分钟），若过滤器失效，流程 B 的节点必定出现在结果中。
func TestBPMNBottleneck_ScopedToRequestedProcess(t *testing.T) {
	svc := newBPMNBottleneckClient(t)
	ctx := context.Background()
	const tenantID = 7

	seedBPMNDefinitionChain(t, svc, tenantID, "flow-a", "inst-a")
	seedBPMNDefinitionChain(t, svc, tenantID, "flow-b", "inst-b")

	// 流程 A：一个快节点（5 分钟），远达不到任何绝对阈值。
	seedBPMNTask(t, svc, tenantID, "flow-a", "inst-a", "task-a-fast", "A快速节点",
		5*time.Minute, time.Minute, 4*time.Minute)
	// 流程 B：一个慢节点（60 分钟处理），必然命中绝对阈值。
	seedBPMNTask(t, svc, tenantID, "flow-b", "inst-b", "task-b-slow", "B慢节点",
		60*time.Minute, 5*time.Minute, 55*time.Minute)

	req := &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "flow-a",
		TenantID:             tenantID,
	}

	result, err := svc.identifyBottleneckTasks(ctx, req)
	require.NoError(t, err)

	for _, b := range result {
		require.NotEqual(t, "task-b-slow", b.TaskID,
			"选中流程 flow-a 却出现流程 flow-b 的瓶颈节点——流程过滤未生效")
		require.NotEqual(t, "B慢节点", b.TaskName,
			"选中流程 flow-a 却出现流程 flow-b 的节点名——流程过滤未生效")
	}

	// 反向对照：显式查 flow-b 时，必须能看到它自己的慢节点。
	// 若这条红了，说明不是「过滤过头」而是「过滤器写反了/整体失效」。
	reqB := &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "flow-b",
		TenantID:             tenantID,
	}
	resultB, err := svc.identifyBottleneckTasks(ctx, reqB)
	require.NoError(t, err)

	foundB := false
	for _, b := range resultB {
		if b.TaskID == "task-b-slow" {
			foundB = true
		}
	}
	require.True(t, foundB,
		"显式查询 flow-b 时应能看到 flow-b 自身的瓶颈节点；查不到说明过滤条件写错而非写反")
}

// TestBPMNBottleneck_RelativeBottleneckFoundInFastProcess 锁死「快流程也能给出相对最慢节点」。
//
// 改造前只有绝对阈值，一个 2 分钟的流程无论哪个节点多慢都不会被判为瓶颈。
// 本用例构造一个 4 节点的快流程：3 个节点各 2 分钟，1 个节点 20 分钟。
// 20 分钟 / 中位数 2 分钟 = 10 倍，远超 3 倍相对阈值，应被识别为相对瓶颈。
func TestBPMNBottleneck_RelativeBottleneckFoundInFastProcess(t *testing.T) {
	svc := newBPMNBottleneckClient(t)
	ctx := context.Background()
	const tenantID = 9

	seedBPMNDefinitionChain(t, svc, tenantID, "fast-flow", "inst-fast")

	// 三个 2 分钟的快节点。
	for _, key := range []string{"task-fast-1", "task-fast-2", "task-fast-3"} {
		seedBPMNTask(t, svc, tenantID, "fast-flow", "inst-fast", key, key,
			2*time.Minute, 30*time.Second, 90*time.Second)
	}
	// 一个 20 分钟的慢节点（绝对阈值仍未到：处理 < 30 分钟、等待 < 15 分钟）。
	seedBPMNTask(t, svc, tenantID, "fast-flow", "inst-fast", "task-slow", "相对慢节点",
		20*time.Minute, time.Minute, 19*time.Minute)

	req := &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "fast-flow",
		TenantID:             tenantID,
	}

	result, err := svc.identifyBottleneckTasks(ctx, req)
	require.NoError(t, err)

	var slow *BottleneckTask
	for _, b := range result {
		if b.TaskID == "task-slow" {
			slow = b
		}
	}
	require.NotNil(t, slow,
		"快流程中相对最慢的节点应被识别为相对瓶颈；结果为空说明仍在用绝对阈值硬判")

	require.Equal(t, "relative", slow.BottleneckType,
		"未达绝对阈值的慢节点应标记为 relative 瓶颈类型")
	require.Greater(t, slow.ImpactScore, float64(0),
		"相对瓶颈影响分不应为 0（渲染出来像「没有影响」）")
	require.LessOrEqual(t, slow.ImpactScore, float64(100),
		"影响分不应超过 100")
	require.Contains(t, slow.Recommendation, "中位数",
		"相对瓶颈的建议文案应说明依据是同流程中位数，不能沿用「性能正常」的绝对口径")

	// 快节点不应被误判为瓶颈。
	for _, b := range result {
		require.NotEqual(t, "task-fast-1", b.TaskID, "快节点不应被判为瓶颈")
		require.NotEqual(t, "task-fast-2", b.TaskID, "快节点不应被判为瓶颈")
		require.NotEqual(t, "task-fast-3", b.TaskID, "快节点不应被判为瓶颈")
	}
}

// TestBPMNBottleneck_SmallSampleNotSilentlyDropped 锁死「小样本不被静默丢弃」。
//
// 改造前 len(taskList) < 5 直接 continue —— 只有 1 个样本的节点被整组丢弃，
// 页面显示「暂无瓶颈任务」。本用例要求：结果仍含该节点，且建议文案标注低置信度。
func TestBPMNBottleneck_SmallSampleNotSilentlyDropped(t *testing.T) {
	svc := newBPMNBottleneckClient(t)
	ctx := context.Background()
	const tenantID = 11

	seedBPMNDefinitionChain(t, svc, tenantID, "small-flow", "inst-small")

	// 单样本、耗时 40 分钟（命中绝对阈值）。
	seedBPMNTask(t, svc, tenantID, "small-flow", "inst-small", "task-only", "单样本节点",
		40*time.Minute, 2*time.Minute, 38*time.Minute)

	req := &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "small-flow",
		TenantID:             tenantID,
	}

	result, err := svc.identifyBottleneckTasks(ctx, req)
	require.NoError(t, err)

	var only *BottleneckTask
	for _, b := range result {
		if b.TaskID == "task-only" {
			only = b
		}
	}
	require.NotNil(t, only,
		"单样本节点不应被静默丢弃——丢弃会让用户误以为该流程没有瓶颈")
	require.Equal(t, 1, only.SampleCount, "样本数应如实回传")
	require.Contains(t, only.Recommendation, "低置信度",
		"小样本结论必须在建议文案里标注低置信度，不能当成统计结论")
	require.Contains(t, only.Recommendation, "1",
		"低置信度标注应带上实际样本数，让用户判断结论强度")
}

// TestBPMNBottleneck_EmptyKeyKeepsTenantAggregation 锁死「空流程 Key = 租户级聚合」的原有语义。
//
// 过滤条件不能把「不带流程 Key」的空值语义改掉——那是租户级汇总入口。
func TestBPMNBottleneck_EmptyKeyKeepsTenantAggregation(t *testing.T) {
	svc := newBPMNBottleneckClient(t)
	ctx := context.Background()
	const tenantID = 13

	seedBPMNDefinitionChain(t, svc, tenantID, "flow-x", "inst-x")
	seedBPMNDefinitionChain(t, svc, tenantID, "flow-y", "inst-y")

	seedBPMNTask(t, svc, tenantID, "flow-x", "inst-x", "task-x", "X节点",
		50*time.Minute, 3*time.Minute, 47*time.Minute)
	seedBPMNTask(t, svc, tenantID, "flow-y", "inst-y", "task-y", "Y节点",
		50*time.Minute, 3*time.Minute, 47*time.Minute)

	req := &dto.ProcessMetricsRequest{TenantID: tenantID}

	result, err := svc.identifyBottleneckTasks(ctx, req)
	require.NoError(t, err)

	keys := map[string]bool{}
	for _, b := range result {
		keys[b.TaskID] = true
	}
	require.True(t, keys["task-x"], "空流程 Key 时应包含 flow-x 的节点")
	require.True(t, keys["task-y"], "空流程 Key 时应包含 flow-y 的节点")
}

// TestBPMNBottleneck_TenantIsolation 锁死「跨租户不串数据」。
func TestBPMNBottleneck_TenantIsolation(t *testing.T) {
	svc := newBPMNBottleneckClient(t)
	ctx := context.Background()

	seedBPMNDefinitionChain(t, svc, 21, "shared-flow", "inst-t21")
	seedBPMNDefinitionChain(t, svc, 22, "shared-flow", "inst-t22")

	// 租户 21 的慢节点
	seedBPMNTask(t, svc, 21, "shared-flow", "inst-t21", "task-t21", "租户21慢节点",
		60*time.Minute, 5*time.Minute, 55*time.Minute)
	// 租户 22 的快节点
	seedBPMNTask(t, svc, 22, "shared-flow", "inst-t22", "task-t22", "租户22快节点",
		2*time.Minute, 30*time.Second, 90*time.Second)

	req := &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "shared-flow",
		TenantID:             22,
	}

	result, err := svc.identifyBottleneckTasks(ctx, req)
	require.NoError(t, err)

	for _, b := range result {
		require.NotEqual(t, "task-t21", b.TaskID, "租户 22 的查询混入了租户 21 的任务")
	}
}

// seedBPMNTaskWithoutStartedTime 建一条已完成任务，**不写 started_time**。
// 这复现真实库形态：process_tasks.started_time 在生产写路径上从未被写过。
func seedBPMNTaskWithoutStartedTime(t *testing.T, svc *BPMNMonitoringService, tenantID int, defKey, instID, taskDefKey string, totalDur, waitDur, procDur time.Duration) {
	t.Helper()
	ctx := context.Background()

	inst, err := svc.client.ProcessInstance.Query().
		Where(processinstance.ProcessInstanceID(instID)).
		Only(ctx)
	require.NoError(t, err, "查流程实例主键失败")

	now := time.Now()
	created := now.Add(-totalDur)
	assigned := created.Add(waitDur)
	completed := assigned.Add(procDur)
	_, err = svc.client.ProcessTask.Create().
		SetTaskID(fmt.Sprintf("%s-%s-%d", instID, taskDefKey, now.UnixNano())).
		SetProcessInstanceID(inst.ID).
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
	require.NoError(t, err, "建流程任务失败")
}

// seedBPMNTaskWithExplicitStartedTime 建一条已完成任务，并显式写 started_time。
// startedAtAfterCreated 为「created_time 之后多久开始处理」。
func seedBPMNTaskWithExplicitStartedTime(t *testing.T, svc *BPMNMonitoringService, tenantID int, defKey, instID, taskDefKey string, totalDur, waitDur, startedAtAfterCreated, procDur time.Duration) {
	t.Helper()
	ctx := context.Background()

	inst, err := svc.client.ProcessInstance.Query().
		Where(processinstance.ProcessInstanceID(instID)).
		Only(ctx)
	require.NoError(t, err, "查流程实例主键失败")

	now := time.Now()
	created := now.Add(-totalDur)
	assigned := created.Add(waitDur)
	started := created.Add(startedAtAfterCreated)
	completed := started.Add(procDur)
	_, err = svc.client.ProcessTask.Create().
		SetTaskID(fmt.Sprintf("%s-%s-%d", instID, taskDefKey, now.UnixNano())).
		SetProcessInstanceID(inst.ID).
		SetProcessDefinitionKey(defKey).
		SetTaskDefinitionKey(taskDefKey).
		SetTaskName(taskDefKey).
		SetAssignee("tester").
		SetStatus("completed").
		SetCreatedTime(created).
		SetAssignedTime(assigned).
		SetStartedTime(started).
		SetCompletedTime(completed).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err, "建流程任务失败")
}

// TestBPMNBottleneck_StartedTimeNullStillAnalyzed 锁死第 4 层根因：
// process_tasks.started_time 在生产写路径上从未被写过（ent 生成代码之外零
// SetStartedTime 调用点），真实库该列全为 NULL。此前统计要求
// started_time 非空 → completedCount 恒为 0 → 整个节点组被跳过 →
// 瓶颈分析对**任何**真实流程恒空。
//
// 真实库实测：tenant 1 的 ticket_general_flow 有 17 条任务、3 个节点、
// 6 条 completed，接口仍返回空 bottleneckAnalysis。
//
// 判据：started_time 全为 NULL 的数据仍须产出瓶颈结果，且总时长口径正确。
func TestBPMNBottleneck_StartedTimeNullStillAnalyzed(t *testing.T) {
	svc := newBPMNBottleneckClient(t)
	ctx := context.Background()
	const tenantID = 17

	seedBPMNDefinitionChain(t, svc, tenantID, "null-start-flow", "inst-null-start")

	// 三个 2 分钟的快节点 + 一个 20 分钟的慢节点。
	// started_time 全部留空（复现真实库）。
	for _, key := range []string{"task-ns-1", "task-ns-2", "task-ns-3"} {
		seedBPMNTaskWithoutStartedTime(t, svc, tenantID, "null-start-flow", "inst-null-start", key,
			2*time.Minute, 30*time.Second, 90*time.Second)
	}
	seedBPMNTaskWithoutStartedTime(t, svc, tenantID, "null-start-flow", "inst-null-start", "task-ns-slow",
		20*time.Minute, time.Minute, 19*time.Minute)

	result, err := svc.identifyBottleneckTasks(ctx, &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "null-start-flow",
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
		"started_time 全为 NULL 时仍应产出瓶颈结果；为空说明统计又退回到「必须非空」的老口径")
	require.Equal(t, "relative", slow.BottleneckType,
		"started_time 缺失场景下相对瓶颈判定仍应生效")
	// 总时长口径 = completed_time - created_time，与 started_time 无关。
	require.Equal(t, int((20 * time.Minute).Seconds()), slow.TotalDurationSeconds,
		"总时长应按 completed_time - created_time 计算")
}

// TestBPMNBottleneck_StartedTimePresentPreferred 锁死：started_time 有真实值时
// 必须优先采用它，而不是被回退口径覆盖。
func TestBPMNBottleneck_StartedTimePresentPreferred(t *testing.T) {
	svc := newBPMNBottleneckClient(t)
	ctx := context.Background()
	const tenantID = 18

	seedBPMNDefinitionChain(t, svc, tenantID, "has-start-flow", "inst-has-start")

	// 对照组：两个 2 分钟的快节点（提供横向基准，让相对判定能触发）。
	for _, key := range []string{"task-hs-fast1", "task-hs-fast2"} {
		seedBPMNTaskWithoutStartedTime(t, svc, tenantID, "has-start-flow", "inst-has-start", key,
			2*time.Minute, 30*time.Second, 90*time.Second)
	}

	// started_time = created_time + 1 分钟，completed_time = created + 10 分钟。
	// 处理时间应为 9 分钟（用 started_time），而非 10 分钟（回退口径会算 created→completed）。
	seedBPMNTaskWithExplicitStartedTime(t, svc, tenantID, "has-start-flow", "inst-has-start",
		"task-hs", 10*time.Minute, time.Minute, time.Minute, 9*time.Minute)

	result, err := svc.identifyBottleneckTasks(ctx, &dto.ProcessMetricsRequest{
		ProcessDefinitionKey: "has-start-flow",
		TenantID:             tenantID,
	})
	require.NoError(t, err)

	var target *BottleneckTask
	for _, b := range result {
		if b.TaskID == "task-hs" {
			target = b
		}
	}
	require.NotNil(t, target, "应产出该节点的结果")
	require.Equal(t, int((9 * time.Minute).Seconds()), target.ProcessingTimeSeconds,
		"started_time 有值时处理时间必须用它算（completed-started），不得被回退口径覆盖")
}

// TestMedianDuration 单元锁死中位数计算（偶数取中间两个平均）。
func TestMedianDuration(t *testing.T) {
	require.Equal(t, time.Duration(0), medianDuration(nil), "空输入应返 0")
	require.Equal(t, 3*time.Second, medianDuration([]time.Duration{3 * time.Second}), "单元素应返自身")
	require.Equal(t, 2*time.Second, medianDuration([]time.Duration{3 * time.Second, 1 * time.Second}), "偶数取平均")
	require.Equal(t, 3*time.Second, medianDuration([]time.Duration{5 * time.Second, 1 * time.Second, 3 * time.Second}), "奇数取正中")
	// 输入不应被就地排序污染。
	in := []time.Duration{5 * time.Second, 1 * time.Second}
	medianDuration(in)
	require.Equal(t, 5*time.Second, in[0], "medianDuration 不应修改入参顺序")
}

// TestRelativeImpactScore 锁死相对影响分的取值区间。
func TestRelativeImpactScore(t *testing.T) {
	require.Equal(t, float64(0), relativeImpactScore(time.Minute, time.Minute), "等于中位数应为 0")
	require.Equal(t, float64(0), relativeImpactScore(time.Minute, 2*time.Minute), "低于中位数应为 0")
	require.Equal(t, float64(0), relativeImpactScore(time.Minute, 0), "中位数为 0 应返 0")

	// 3 倍 → 恰好达阈值，下限 30。
	score := relativeImpactScore(3*time.Minute, time.Minute)
	require.GreaterOrEqual(t, score, float64(30), "达阈值倍数时不应低于 30 分下限")
	require.LessOrEqual(t, score, float64(100), "影响分不应超 100")
}
