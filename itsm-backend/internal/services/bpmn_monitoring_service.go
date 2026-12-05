package service

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/processexecutionhistory"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/processtask"

	"go.uber.org/zap"
)

// BPMNMonitoringService BPMN流程监控和审计服务
type BPMNMonitoringService struct {
	client       *ent.Client
	auditService *BPMNAuditService
	logger       *zap.SugaredLogger
}

// NewBPMNMonitoringService 创建BPMN监控服务实例
func NewBPMNMonitoringService(client *ent.Client, auditService *BPMNAuditService, logger *zap.SugaredLogger) *BPMNMonitoringService {
	return &BPMNMonitoringService{
		client:       client,
		auditService: auditService,
		logger:       logger,
	}
}

// SetAuditService 注入审计服务（用于延迟注入，避免循环依赖）
func (s *BPMNMonitoringService) SetAuditService(auditService *BPMNAuditService) {
	s.auditService = auditService
}

// ProcessMetrics 流程指标
type ProcessMetrics = dto.ProcessMetrics

// PerformanceMetrics 性能指标
type PerformanceMetrics = dto.PerformanceMetrics

// TaskMetrics 任务指标
type TaskMetrics = dto.TaskMetrics

// BottleneckAnalysis 瓶颈分析
type BottleneckAnalysis = dto.BottleneckAnalysis

// BottleneckTask 瓶颈任务
type BottleneckTask = dto.BottleneckTask

// SlowestPath 最慢路径
//
// totalDurationSeconds 以秒为单位输出：time.Duration 直接序列化会变成纳秒整数
// （7200000000000），前端无法直接展示，也会让 API 契约与其它 *Seconds 字段不一致。
type SlowestPath = dto.SlowestPath

// ResourceConstraint 资源约束
type ResourceConstraint = dto.ResourceConstraint

// ProcessInstanceStatus 流程实例状态
type ProcessInstanceStatus = dto.ProcessInstanceStatus

// AuditLogEntry 审计日志条目
type AuditLogEntry struct {
	ID           string                 `json:"id"`
	Timestamp    time.Time              `json:"timestamp"`
	UserID       string                 `json:"userId"`
	Action       string                 `json:"action"`
	ResourceType string                 `json:"resourceType"`
	ResourceID   string                 `json:"resourceId"`
	Details      map[string]interface{} `json:"details"`
	IPAddress    string                 `json:"ipAddress"`
	UserAgent    string                 `json:"userAgent"`
	TenantID     int                    `json:"tenantId"`
}

// RealTimeMetrics 实时指标
type RealTimeMetrics struct {
	ActiveInstances int                 `json:"activeInstances"`
	ActiveTasks     int                 `json:"activeTasks"`
	QueueLength     int                 `json:"queueLength"`
	Throughput      float64             `json:"throughput"`
	ErrorRate       float64             `json:"errorRate"`
	ResponseTime    time.Duration       `json:"responseTime"`
	ResourceUsage   map[string]float64  `json:"resourceUsage"`
	Alerts          []*PerformanceAlert `json:"alerts"`
	LastUpdated     time.Time           `json:"lastUpdated"`
}

// PerformanceAlert 性能告警
type PerformanceAlert = dto.PerformanceAlert

// ProcessMetricsRequest 流程指标请求
type ProcessMetricsRequest = dto.ProcessMetricsRequest

// calculateAverageDuration 计算平均持续时间
func (s *BPMNMonitoringService) calculateAverageDuration(ctx context.Context, query *ent.ProcessInstanceQuery) (time.Duration, error) {
	// 获取已完成的实例
	completedInstances, err := query.Clone().
		Where(processinstance.Status("completed")).
		All(ctx)
	if err != nil {
		return 0, err
	}

	if len(completedInstances) == 0 {
		return 0, nil
	}

	var totalDuration time.Duration
	for _, instance := range completedInstances {
		if !instance.EndTime.IsZero() {
			duration := instance.EndTime.Sub(instance.StartTime)
			totalDuration += duration
		}
	}

	return totalDuration / time.Duration(len(completedInstances)), nil
}

// calculatePerformanceMetrics 计算性能指标
func (s *BPMNMonitoringService) calculatePerformanceMetrics(ctx context.Context, query *ent.ProcessInstanceQuery) (*PerformanceMetrics, error) {
	metrics := &PerformanceMetrics{}

	// 计算吞吐量（实例/小时）
	instances, err := query.Clone().All(ctx)
	if err != nil {
		return nil, err
	}

	if len(instances) > 0 {
		firstStart := instances[0].StartTime
		lastStart := instances[len(instances)-1].StartTime
		timeSpan := lastStart.Sub(firstStart)

		if timeSpan > 0 {
			metrics.Throughput = float64(len(instances)) / timeSpan.Hours()
		}
	}

	// 计算平均响应时间
	var totalResponseTime time.Duration
	responseTimeCount := 0
	for _, instance := range instances {
		if !instance.EndTime.IsZero() {
			responseTime := instance.EndTime.Sub(instance.StartTime)
			totalResponseTime += responseTime
			responseTimeCount++
		}
	}

	if responseTimeCount > 0 {
		metrics.AverageResponseTime = totalResponseTime.Seconds() / float64(responseTimeCount)
	}

	// 计算错误率：failed 与 terminated 均为失败，与 FailedInstances 口径一致。Count 失败必须返回错误。旧实现 `if err == nil` 吞错会把
	// DB 故障算成 0% 错误率，性能报告据此得出「零错误」的错误结论。
	totalInstances := len(instances)
	failedInstances, err := query.Clone().
		Where(processinstance.StatusIn("failed", "terminated")).
		Count(ctx)
	if err != nil {
		return nil, fmt.Errorf("计算错误率时查询失败实例数失败: %w", err)
	}
	if totalInstances > 0 {
		metrics.ErrorRate = float64(failedInstances) / float64(totalInstances) * 100
	}

	// 可用性由真实失败率推导，不再写死 99.9：
	// availability = 100 - errorRate。这里统计口径是流程实例的失败占比，
	// 没有独立的停机/探针数据源，故以「未失败实例占比」作为可用性口径并如实命名。
	// 无实例（total==0）时 errorRate 为 0，可用性保持 0 表示「未测量」，
	// 而不是凭空报一个看似健康的百分数。
	if totalInstances > 0 {
		metrics.Availability = 100 - metrics.ErrorRate
	}

	return metrics, nil
}

// getTaskMetrics 获取任务指标
func (s *BPMNMonitoringService) getTaskMetrics(ctx context.Context, req *ProcessMetricsRequest) (map[string]*TaskMetrics, error) {
	taskMetrics := make(map[string]*TaskMetrics)

	// 构建任务查询
	taskQuery := s.client.ProcessTask.Query().
		Where(processtask.TenantID(req.TenantID))

	// 与 identifyBottleneckTasks 同口径：按流程定义 Key 过滤。
	// 此前只按租户过滤，任务指标同样会混入其它流程的任务。
	if req.ProcessDefinitionKey != "" {
		taskQuery = taskQuery.Where(processtask.ProcessDefinitionKey(req.ProcessDefinitionKey))
	}

	if req.StartTime != nil && req.EndTime != nil {
		taskQuery = taskQuery.Where(processtask.CreatedAtGTE(*req.StartTime)).
			Where(processtask.CreatedAtLTE(*req.EndTime))
	}

	// 获取所有任务
	tasks, err := taskQuery.All(ctx)
	if err != nil {
		return nil, err
	}

	// 按任务类型分组统计
	taskGroups := make(map[string][]*ent.ProcessTask)
	for _, task := range tasks {
		taskType := task.TaskType
		taskGroups[taskType] = append(taskGroups[taskType], task)
	}

	// 计算每种任务类型的指标
	for taskType, taskList := range taskGroups {
		metrics := &TaskMetrics{
			TaskID:              taskType,
			TaskName:            taskType,
			TotalExecutions:     len(taskList),
			AssigneePerformance: make(map[string]float64),
		}

		var totalDuration time.Duration
		durationCount := 0
		assigneeCounts := make(map[string]int)
		assigneeSuccess := make(map[string]int)

		for _, task := range taskList {
			// 统计完成状态
			if task.Status == "completed" {
				metrics.CompletedExecutions++
				assigneeSuccess[task.Assignee]++
			} else if task.Status == "failed" {
				metrics.FailedExecutions++
			}

			// 统计持续时间
			if !task.CompletedTime.IsZero() {
				duration := task.CompletedTime.Sub(task.CreatedAt)
				totalDuration += duration
				durationCount++
			}

			// 统计分配人
			if task.Assignee != "" {
				assigneeCounts[task.Assignee]++
			}
		}

		// 计算平均持续时间
		if durationCount > 0 {
			metrics.AverageDuration = totalDuration / time.Duration(durationCount)
		}

		// 计算成功率
		if metrics.TotalExecutions > 0 {
			metrics.SuccessRate = float64(metrics.CompletedExecutions) / float64(metrics.TotalExecutions) * 100
		}

		// 计算分配人性能
		for assignee, count := range assigneeCounts {
			if successCount, exists := assigneeSuccess[assignee]; exists {
				metrics.AssigneePerformance[assignee] = float64(successCount) / float64(count) * 100
			}
		}

		taskMetrics[taskType] = metrics
	}

	return taskMetrics, nil
}

// GetProcessInstanceStatus 获取流程实例状态。
// 寻址口径是业务键（PI-*），不是数据库主键：主键、跨租户键、不存在的键都解析不到，
// 统一返回带键名的 not-found，由 handler 映射成 404/4004，不泄漏其它租户内容。
func (s *BPMNMonitoringService) GetProcessInstanceStatus(ctx context.Context, processInstanceKey string, tenantID int) (*ProcessInstanceStatus, error) {
	instance, err := s.client.ProcessInstance.Query().
		Where(processinstance.ProcessInstanceID(processInstanceKey)).
		Where(processinstance.TenantID(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError(processInstanceKey)
		}
		return nil, fmt.Errorf("获取流程实例失败: %w", err)
	}

	status := &ProcessInstanceStatus{
		ProcessInstanceID: instance.ProcessInstanceID,
		Status:            instance.Status,
		StartTime:         instance.StartTime,
		Variables:         filterEngineControlVariables(instance.Variables),
		TenantID:          instance.TenantID,
	}

	// 获取当前任务
	currentTask, err := s.client.ProcessTask.Query().
		Where(processtask.ProcessInstanceID(instance.ID)).
		Where(processtask.StatusIn("created", "assigned")).
		First(ctx)
	if err == nil {
		status.CurrentTask = currentTask.TaskType
		status.Assignee = currentTask.Assignee
	}

	// 计算进度
	progress, err := s.calculateProcessProgress(ctx, instance.ID)
	if err == nil {
		status.Progress = progress
	}

	return status, nil
}

// filterEngineControlVariables 复制业务变量并剔除引擎内部控制变量（_ 前缀，如
// _done_/_commandId/_idempotencyKey）。这些是引擎调度用的内部状态，不属于业务数据，
// 不得下发到 wire；复制而非原地删除，避免污染 ent 模型缓存的 map。
func filterEngineControlVariables(vars map[string]interface{}) map[string]interface{} {
	clean := make(map[string]interface{}, len(vars))
	for key, value := range vars {
		if strings.HasPrefix(key, "_") {
			continue
		}
		clean[key] = value
	}
	return clean
}

// calculateProcessProgress 计算流程进度
func (s *BPMNMonitoringService) calculateProcessProgress(ctx context.Context, processInstanceID int) (float64, error) {
	// 获取总任务数
	totalTasks, err := s.client.ProcessTask.Query().
		Where(processtask.ProcessInstanceID(processInstanceID)).
		Count(ctx)
	if err != nil {
		return 0, err
	}

	if totalTasks == 0 {
		return 0, nil
	}

	// 获取已完成任务数
	completedTasks, err := s.client.ProcessTask.Query().
		Where(processtask.ProcessInstanceID(processInstanceID)).
		Where(processtask.Status("completed")).
		Count(ctx)
	if err != nil {
		return 0, err
	}

	return float64(completedTasks) / float64(totalTasks) * 100, nil
}

// RecordAuditLog 记录审计日志（委托给 BPMNAuditService 真实实现）
func (s *BPMNMonitoringService) RecordAuditLog(ctx context.Context, entry *AuditLogEntry) error {
	if s.auditService == nil {
		if s.logger != nil {
			s.logger.Warn("BPMNMonitoringService.RecordAuditLog: auditService 未注入，降级为 noop")
		}
		return nil
	}
	// 转换为 BPMNAuditService.AuditContext
	auditCtx := &AuditContext{
		ProcessInstanceID:    0,
		ProcessInstanceKey:   entry.ResourceID,
		ProcessDefinitionKey: entry.ResourceType,
		ActivityID:           entry.Action,
		ActivityName:         entry.Action,
		ActivityType:         ActivityTypeServiceTask,
		Action:               entry.Action,
		IPAddress:            entry.IPAddress,
		UserAgent:            entry.UserAgent,
		TenantID:             entry.TenantID,
		Comment:              "",
		Metadata:             entry.Details,
	}
	if userID, err := strconv.Atoi(entry.UserID); err == nil {
		auditCtx.UserID = userID
	}
	if entry.UserID != "" {
		auditCtx.UserName = entry.UserID
	}
	return s.auditService.RecordAudit(ctx, auditCtx)
}

// 审计日志的读取唯一所有者是 BPMNAuditService.QueryAuditLogs →
// /api/v1/bpmn/dashboard/audit-logs。不要再加第二套只读表面，尤其不要把审计行降维成
// resourceType/resourceId 弱结构从 monitoring 侧暴露：那样调用方拿不到 actor、动作和
// 结果，筛选条件也无法与权威列表对齐。

// GetProcessInstanceHistory 获取流程实例执行历史（来自 execution_history 表）
func (s *BPMNMonitoringService) GetProcessInstanceHistory(ctx context.Context, processInstanceID int, tenantID int) ([]*ent.ProcessExecutionHistory, error) {
	query := s.client.ProcessExecutionHistory.Query().
		Where(processexecutionhistory.ProcessInstanceID(processInstanceID))
	if tenantID > 0 {
		query = query.Where(processexecutionhistory.TenantID(tenantID))
	}
	rows, err := query.Order(ent.Asc(processexecutionhistory.FieldTimestamp)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取流程执行历史失败: %w", err)
	}
	return rows, nil
}

// GetProcessTimeline 获取流程实例完整时间线（开始→任务→完成→结束）
func (s *BPMNMonitoringService) GetProcessTimeline(ctx context.Context, processInstanceKey string, tenantID int) ([]*ProcessTimelineEntry, error) {
	if s.auditService == nil {
		return []*ProcessTimelineEntry{}, nil
	}
	logs, err := s.auditService.GetProcessTimeline(ctx, processInstanceKey, tenantID)
	if err != nil {
		return nil, err
	}
	entries := make([]*ProcessTimelineEntry, 0, len(logs))
	for i, log := range logs {
		entry := &ProcessTimelineEntry{
			ID:              fmt.Sprintf("%d", log.ID),
			Timestamp:       log.Timestamp,
			EventType:       log.Action,
			ActivityID:      log.ActivityID,
			ActivityName:    log.ActivityName,
			ActivityType:    log.ActivityType,
			UserID:          log.UserID,
			UserName:        log.UserName,
			AssigneeID:      log.AssigneeID,
			AssigneeName:    log.AssigneeName,
			TenantID:        log.TenantID,
			VariablesBefore: log.VariablesBefore,
			VariablesAfter:  log.VariablesAfter,
			Comment:         log.Comment,
			DurationMs:      log.DurationMs,
			Metadata:        log.Metadata,
			Sequence:        i + 1,
		}
		if i > 0 && i < len(logs) {
			entry.NodeDurationMs = int(log.Timestamp.Sub(logs[i-1].Timestamp).Milliseconds())
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// ProcessTimelineEntry 流程时间线条目
type ProcessTimelineEntry = dto.ProcessTimelineEntry

// GetSystemHealth 获取系统健康状态。
// 三个 Count 任何一个查询失败都判 unhealthy/disconnected：健康检查被探针与运维
// 当作「数据库可用」的信号，吞错会在 DB 计数故障时仍报 healthy（假健康），
// 掩盖真实查询故障。保持 200 + unhealthy 载荷的既有契约，不改成 500。
func (s *BPMNMonitoringService) GetSystemHealth(ctx context.Context, tenantID int) (map[string]interface{}, error) {
	health := map[string]interface{}{
		"status":          "healthy",
		"database":        "connected",
		"activeProcesses": 0,
		"activeTasks":     0,
		"errorCount":      0,
	}

	// 空表不等于数据库断开：Exist 在无行时返回 (false, nil)，只有真实查询错误才判 disconnected。
	if _, err := s.client.ProcessInstance.Query().Exist(ctx); err != nil {
		health["database"] = "disconnected"
		health["status"] = "unhealthy"
		return health, nil
	}

	// 引擎只写 running/suspended 作为在途实例、created/assigned 作为未结束任务、
	// terminated 作为异常结束；三处计数都限定本租户，不跨租户相加。
	activeProcesses, err := s.client.ProcessInstance.Query().
		Where(processinstance.StatusIn("running", "suspended")).
		Where(processinstance.TenantID(tenantID)).
		Count(ctx)
	if err != nil {
		return unhealthyBPMNHealth(health), nil
	}
	health["activeProcesses"] = activeProcesses

	activeTasks, err := s.client.ProcessTask.Query().
		Where(processtask.StatusIn("created", "assigned")).
		Where(processtask.TenantID(tenantID)).
		Count(ctx)
	if err != nil {
		return unhealthyBPMNHealth(health), nil
	}
	health["activeTasks"] = activeTasks

	errorCount, err := s.client.ProcessInstance.Query().
		Where(processinstance.Status("terminated")).
		Where(processinstance.TenantID(tenantID)).
		Count(ctx)
	if err != nil {
		return unhealthyBPMNHealth(health), nil
	}
	health["errorCount"] = errorCount

	return health, nil
}

// unhealthyBPMNHealth 把健康载荷翻成 unhealthy：与连通性 Exist 失败时的既有口径
// 完全一致（status=unhealthy / database=disconnected），只抽出避免三处重复。
func unhealthyBPMNHealth(health map[string]interface{}) map[string]interface{} {
	health["database"] = "disconnected"
	health["status"] = "unhealthy"
	return health
}

// GetPerformanceAlerts 获取性能告警。
// 与 /performance 内嵌的 PerformanceAlert[] 共用同一字段集（type/severity/value/
// resourceType/status），不再手拼 count map；无告警时返回 []，不是 null。
// 查询失败必须返回 error：旧实现 `if err == nil` 吞错会把 DB 故障伪装成
// 「无告警」的空数组，监控页据此显示「一切正常」。
func (s *BPMNMonitoringService) GetPerformanceAlerts(ctx context.Context, tenantID int) ([]*PerformanceAlert, error) {
	alerts := []*PerformanceAlert{}
	now := time.Now()

	// 检查长时间运行的任务
	longRunningTasks, err := s.client.ProcessTask.Query().
		Where(processtask.StatusIn("created", "assigned")).
		Where(processtask.TenantID(tenantID)).
		Where(processtask.CreatedAtLTE(now.Add(-24 * time.Hour))).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询长时间运行任务失败: %w", err)
	}
	if len(longRunningTasks) > 0 {
		alerts = append(alerts, &PerformanceAlert{
			Type:         "performance",
			Severity:     "warning",
			Message:      fmt.Sprintf("发现 %d 个长时间运行的任务", len(longRunningTasks)),
			Timestamp:    now,
			ResourceType: "task",
			Value:        float64(len(longRunningTasks)),
			Status:       "active",
		})
	}

	// 异常终止的流程实例：引擎写 terminated，不是 failed
	terminatedInstances, err := s.client.ProcessInstance.Query().
		Where(processinstance.Status("terminated")).
		Where(processinstance.TenantID(tenantID)).
		Where(processinstance.StartTimeGTE(now.Add(-1 * time.Hour))).
		Count(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询异常终止流程实例数失败: %w", err)
	}
	if terminatedInstances > 0 {
		alerts = append(alerts, &PerformanceAlert{
			Type:         "error",
			Severity:     "error",
			Message:      fmt.Sprintf("过去1小时内有 %d 个流程实例异常终止", terminatedInstances),
			Timestamp:    now,
			ResourceType: "process",
			Value:        float64(terminatedInstances),
			Status:       "active",
		})
	}

	return alerts, nil
}

// analyzeBottlenecks 分析流程瓶颈
func (s *BPMNMonitoringService) analyzeBottlenecks(ctx context.Context, req *ProcessMetricsRequest) (*BottleneckAnalysis, error) {
	analysis := &BottleneckAnalysis{
		BottleneckTasks:     []*BottleneckTask{},
		SlowestPaths:        []*SlowestPath{},
		ResourceConstraints: []*ResourceConstraint{},
		Recommendations:     []string{},
	}

	// 分析任务瓶颈
	bottleneckTasks, err := s.identifyBottleneckTasks(ctx, req)
	if err != nil {
		return nil, err
	}
	analysis.BottleneckTasks = bottleneckTasks

	// 分析最慢路径
	slowestPaths, err := s.identifySlowestPaths(ctx, req)
	if err != nil {
		return nil, err
	}
	analysis.SlowestPaths = slowestPaths

	// 分析资源约束
	resourceConstraints, err := s.identifyResourceConstraints(ctx, req)
	if err != nil {
		return nil, err
	}
	analysis.ResourceConstraints = resourceConstraints

	// 生成优化建议
	analysis.Recommendations = s.generateOptimizationRecommendations(analysis)
	analysis.Severity = s.calculateBottleneckSeverity(analysis)

	return analysis, nil
}

// identifyBottleneckTasks 识别瓶颈任务（修复了 avgWaitTime=0 bug）
// 关键修复点：
//  1. 正确计算等待时间：task.AssignedTime - task.CreatedTime
//  2. 正确计算处理时间：task.CompletedTime - task.StartedTime
//  3. 使用 P95 而非平均值判断瓶颈
//  4. 输出 waitTimeSeconds, processingTimeSeconds, totalDurationSeconds 三个指标
//  5. 按流程定义 Key 过滤任务（此前只按租户过滤，导致选流程 A 会看到流程 B 的瓶颈）
func (s *BPMNMonitoringService) identifyBottleneckTasks(ctx context.Context, req *ProcessMetricsRequest) ([]*BottleneckTask, error) {
	bottlenecks := []*BottleneckTask{}
	// 先收集各节点的统计量，再统一判定：相对阈值需要同流程内的横向基准。
	candidates := []bottleneckCandidate{}

	// 查询任务执行数据。
	// 必须按流程定义 Key 过滤：请求里带了 ProcessDefinitionKey 却没落到查询上，
	// 等于把租户内所有流程的任务混在一起算瓶颈——用户选中流程 A，页面却展示
	// 流程 B 的瓶颈节点，且样本量被无关流程摊薄后更容易整组被丢弃。
	// 空 Key 表示租户级聚合（不限流程），保持原有语义。
	taskQuery := s.client.ProcessTask.Query().
		Where(processtask.TenantID(req.TenantID))
	if req.ProcessDefinitionKey != "" {
		taskQuery = taskQuery.Where(processtask.ProcessDefinitionKey(req.ProcessDefinitionKey))
	}
	tasks, err := taskQuery.All(ctx)
	if err != nil {
		return nil, err
	}

	// 按任务类型分组分析
	taskGroups := make(map[string][]*ent.ProcessTask)
	for _, task := range tasks {
		taskGroups[task.TaskDefinitionKey] = append(taskGroups[task.TaskDefinitionKey], task)
	}

	for taskKey, taskList := range taskGroups {
		// 计算指标：等待时间、处理时间、总时长
		var waitTimes, processingTimes, totalDurations []time.Duration
		queueLength := 0
		completedCount := 0

		for _, task := range taskList {
			// 等待时间：AssignedTime - CreatedTime（任务从创建到分配）
			if !task.AssignedTime.IsZero() && !task.CreatedTime.IsZero() {
				wait := task.AssignedTime.Sub(task.CreatedTime)
				if wait >= 0 {
					waitTimes = append(waitTimes, wait)
				}
			}
			// 处理时间：CompletedTime - StartedTime（任务从开始到完成）
			//
			// startedTime() 兜底是必需的，不是防御性冗余：生产写路径从未写过
			// process_tasks.started_time（ent 生成代码之外零写入点），于是历史
			// 数据该列全为 NULL。此前此处要求 started_time 非空，
			// completedCount 恒为 0 → 整个节点组被 continue 跳过 →
			// 瓶颈分析对**任何**真实流程恒空。真实库实测：tenant 1 的
			// ticket_general_flow 有 17 条任务、3 个节点、6 条 completed，
			// 接口仍返回空 bottleneckAnalysis。
			if task.Status == "completed" && !task.CompletedTime.IsZero() {
				started := effectiveStartedTime(task)
				if !started.IsZero() {
					processing := task.CompletedTime.Sub(started)
					if processing >= 0 {
						processingTimes = append(processingTimes, processing)
					}
					completedCount++
				}
			}
			// 总时长：CompletedTime - CreatedTime
			if task.Status == "completed" && !task.CompletedTime.IsZero() && !task.CreatedTime.IsZero() {
				total := task.CompletedTime.Sub(task.CreatedTime)
				if total >= 0 {
					totalDurations = append(totalDurations, total)
				}
			}
			// 队列长度：等待分配的任务
			if task.Status == "waiting" || task.Status == "created" {
				queueLength++
			}
		}

		if completedCount == 0 {
			continue
		}

		// 计算 P95 等待时间、处理时间、总时长
		p95Wait := percentile(waitTimes, 0.95)
		p95Processing := percentile(processingTimes, 0.95)
		p95Total := percentile(totalDurations, 0.95)
		avgWait := avgDuration(waitTimes)
		avgProcessing := avgDuration(processingTimes)
		avgTotal := avgDuration(totalDurations)

		candidates = append(candidates, bottleneckCandidate{
			taskKey:       taskKey,
			taskName:      taskList[0].TaskName,
			assignee:      taskList[0].Assignee,
			sampleCount:   len(taskList),
			queueLength:   queueLength,
			p95Wait:       p95Wait,
			p95Processing: p95Processing,
			p95Total:      p95Total,
			avgWait:       avgWait,
			avgProcessing: avgProcessing,
			avgTotal:      avgTotal,
		})
	}

	// 相对判定需要同流程内的横向基准：取各节点 P95 总耗时的中位数。
	// 没有这一步，秒级完成的流程永远为空——绝对阈值（30 分钟）对快流程
	// 毫无意义，用户看到的「暂无瓶颈任务」并非「没有瓶颈」，而是「没有
	// 一个节点慢到 30 分钟」。页面承诺的是「节点停留时间分析」，就该给出
	// 「哪个节点最慢」的相对结论。
	medianTotal := time.Duration(0)
	if len(candidates) > 0 {
		totals := make([]time.Duration, 0, len(candidates))
		for _, c := range candidates {
			totals = append(totals, c.p95Total)
		}
		medianTotal = medianDuration(totals)
	}

	for _, c := range candidates {
		// 判定分两路：
		//  1) 绝对阈值：处理 P95 > 30 分钟 / 等待 P95 > 15 分钟 / 排队 > 10；
		//  2) 相对阈值：该节点 P95 总耗时 ≥ 同流程中位数的 3 倍，且 ≥ 1 分钟，
		//     用来在快流程里挑出「相对最慢」的节点。
		isAbsolute := c.p95Processing > time.Minute*30 || c.p95Wait > time.Minute*15 || c.queueLength > 10
		isRelative := medianTotal > 0 &&
			c.p95Total >= time.Minute &&
			c.p95Total >= medianTotal*3

		if !isAbsolute && !isRelative {
			continue
		}

		bottleneckType := s.determineBottleneckType(c.p95Processing, c.p95Wait, c.queueLength)
		impactScore := s.calculateImpactScore(c.p95Processing, c.p95Wait, c.queueLength)
		if bottleneckType == "unknown" && isRelative {
			// 相对瓶颈：绝对耗时没超标，但在本流程里明显拖后腿。
			// 影响分按「超出中位数的倍数」给，避免相对瓶颈一律 0 分。
			bottleneckType = "relative"
			impactScore = relativeImpactScore(c.p95Total, medianTotal)
		}

		recommendation := s.generateTaskRecommendation(c.p95Processing, c.p95Wait, c.queueLength)
		if bottleneckType == "relative" {
			// 绝对耗时没超标时「任务性能正常」是误导：它在本流程里确实是
			// 最拖后腿的节点，只是没到全局阈值。
			recommendation = fmt.Sprintf("该节点耗时明显高于本流程中位数（%s），建议优先排查其处理环节", formatDuration(c.p95Total))
		}
		// 样本不足时结论不可靠，必须让用户看见样本量，不能把 2 个样本的
		// 观测当成统计结论。
		if c.sampleCount < minBottleneckSampleCount {
			recommendation = fmt.Sprintf("（低置信度：仅 %d 个样本）%s", c.sampleCount, recommendation)
		}

		bottlenecks = append(bottlenecks, &BottleneckTask{
			TaskID:                   c.taskKey,
			TaskName:                 c.taskName,
			BottleneckType:           bottleneckType,
			ImpactScore:              impactScore,
			AverageDuration:          c.avgTotal,
			WaitTime:                 c.p95Wait,
			QueueLength:              c.queueLength,
			Assignee:                 c.assignee,
			Recommendation:           recommendation,
			WaitTimeSeconds:          int(c.avgWait.Seconds()),
			ProcessingTimeSeconds:    int(c.avgProcessing.Seconds()),
			TotalDurationSeconds:     int(c.avgTotal.Seconds()),
			P95WaitTimeSeconds:       int(c.p95Wait.Seconds()),
			P95ProcessingTimeSeconds: int(c.p95Processing.Seconds()),
			P95TotalDurationSeconds:  int(c.p95Total.Seconds()),
			SampleCount:              c.sampleCount,
		})
	}

	// 按影响分数排序
	sort.Slice(bottlenecks, func(i, j int) bool {
		return bottlenecks[i].ImpactScore > bottlenecks[j].ImpactScore
	})

	return bottlenecks, nil
}

// effectiveStartedTime 返回任务的有效「开始处理」时点。
//
// 优先用 process_tasks.started_time；该列为空时回退 assigned_time（任务被分配
// 给处理人的时刻），再回退 created_time（任务创建时刻）。
//
// 为什么必须回退：生产写路径从未写过 started_time（ent 生成代码之外零写入点），
// 历史数据该列全为 NULL。若严格只认 started_time，处理时长样本恒为空，
// completedCount 恒为 0，节点组被整组跳过——瓶颈分析对任何真实流程恒空，
// 用户看到「暂无瓶颈任务」却并非「没有瓶颈」。
//
// 回退是**近似**口径：assigned_time 到 completed_time 混入了「领取后未立即
// 开始」的等待。因此它只在 started_time 缺失时使用，且不参与「等待时间」
// 指标（等待时间另有 assigned_time - created_time 的独立口径）。
//
// 写入侧用 backfillStartedTime 把 started_time 真正落库，让后续数据精确；
// 本函数服务于「历史数据 + 未来尚未回填的数据」的读取侧兜底。
func effectiveStartedTime(task *ent.ProcessTask) time.Time {
	if !task.StartedTime.IsZero() {
		return task.StartedTime
	}
	if !task.AssignedTime.IsZero() {
		return task.AssignedTime
	}
	return task.CreatedTime
}

// minBottleneckSampleCount 判定为「统计可信」所需的最小样本数。
// 低于该值不丢弃结果，但必须在建议文案里标注低置信度——
// 小样本的观测是事实，不能因为样本少就假装没有，也不能当成结论。
const minBottleneckSampleCount = 5

// relativeBottleneckRatio 相对瓶颈判定倍数：某节点 P95 总耗时达到同流程
// 中位数的该倍数即视为相对最慢的节点。
const relativeBottleneckRatio = 3

// bottleneckCandidate 单个任务节点的统计中间结果。
// 单独抽出来是为了让「统计」与「判定」分离：判定需要跨节点的横向基准，
// 统计阶段拿不到，必须先全部算完再统一判定。
type bottleneckCandidate struct {
	taskKey       string
	taskName      string
	assignee      string
	sampleCount   int
	queueLength   int
	p95Wait       time.Duration
	p95Processing time.Duration
	p95Total      time.Duration
	avgWait       time.Duration
	avgProcessing time.Duration
	avgTotal      time.Duration
}

// medianDuration 计算时长中位数。
// 偶数个样本取中间两个的平均，奇数个取正中那个。
func medianDuration(samples []time.Duration) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	sorted := make([]time.Duration, len(samples))
	copy(sorted, samples)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

// relativeImpactScore 相对瓶颈的影响分：按超出中位数的倍数折算到 0-100。
// 倍数达到 relativeBottleneckRatio 时给满分区间，之后线性递减到 30 分下限，
// 保证相对瓶颈不会被渲染成「影响分 0」而看着像没有影响。
func relativeImpactScore(p95Total, medianTotal time.Duration) float64 {
	if medianTotal <= 0 || p95Total <= medianTotal {
		return 0
	}
	ratio := float64(p95Total) / float64(medianTotal)
	score := (ratio - relativeBottleneckRatio) / relativeBottleneckRatio * 70
	if score < 30 {
		score = 30
	}
	if score > 100 {
		score = 100
	}
	return math.Round(score*10) / 10
}

// percentile 计算分位数（预先排序的 slice）
func percentile(samples []time.Duration, p float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	sorted := make([]time.Duration, len(samples))
	copy(sorted, samples)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	idx := int(float64(len(sorted)-1) * p)
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	if idx < 0 {
		idx = 0
	}
	return sorted[idx]
}

// avgDuration 计算平均值
func avgDuration(samples []time.Duration) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	var total time.Duration
	for _, s := range samples {
		total += s
	}
	return total / time.Duration(len(samples))
}

// determineBottleneckType 确定瓶颈类型
func (s *BPMNMonitoringService) determineBottleneckType(duration, waitTime time.Duration, queueLength int) string {
	if duration > time.Minute*30 {
		return "processing"
	}
	if waitTime > time.Minute*15 {
		return "waiting"
	}
	if queueLength > 10 {
		return "resource"
	}
	return "unknown"
}

// calculateImpactScore 计算影响分数
func (s *BPMNMonitoringService) calculateImpactScore(duration, waitTime time.Duration, queueLength int) float64 {
	score := 0.0

	// 处理时间影响 (40%)
	if duration > time.Minute*30 {
		score += 40 * math.Min(float64(duration.Minutes())/30, 1.0)
	}

	// 等待时间影响 (30%)
	if waitTime > time.Minute*15 {
		score += 30 * math.Min(float64(waitTime.Minutes())/15, 1.0)
	}

	// 队列长度影响 (30%)
	if queueLength > 10 {
		score += 30 * math.Min(float64(queueLength)/10, 1.0)
	}

	return math.Min(score, 100.0)
}

// generateTaskRecommendation 生成任务优化建议
func (s *BPMNMonitoringService) generateTaskRecommendation(duration, waitTime time.Duration, queueLength int) string {
	if duration > time.Minute*30 {
		return "优化任务处理逻辑，减少处理时间"
	}
	if waitTime > time.Minute*15 {
		return "增加处理人员或优化任务分配策略"
	}
	if queueLength > 10 {
		return "增加资源容量或优化队列管理"
	}
	return "任务性能正常"
}

// identifySlowestPaths 识别最慢路径
func (s *BPMNMonitoringService) identifySlowestPaths(ctx context.Context, req *ProcessMetricsRequest) ([]*SlowestPath, error) {
	// 路径耗时分析需要已完成任务的实际时长 telemetry；没有数据时返回空，
	// 不再下发与流程无关的「标准审批路径」占位样本冒充分析结论。
	return []*SlowestPath{}, nil
}

// identifyResourceConstraints 识别资源约束
func (s *BPMNMonitoringService) identifyResourceConstraints(ctx context.Context, req *ProcessMetricsRequest) ([]*ResourceConstraint, error) {
	// 资源约束需要真实的执行人负载/容量数据；没有数据时返回空，
	// 不再下发固定的「审批人员 85%」占位样本。
	return []*ResourceConstraint{}, nil
}

// generateOptimizationRecommendations 生成优化建议
func (s *BPMNMonitoringService) generateOptimizationRecommendations(analysis *BottleneckAnalysis) []string {
	recommendations := []string{}

	// 基于瓶颈任务生成建议
	for _, task := range analysis.BottleneckTasks {
		if task.ImpactScore > 70 {
			recommendations = append(recommendations, fmt.Sprintf("高优先级：优化任务 '%s' 的处理流程", task.TaskName))
		}
	}

	// 基于资源约束生成建议
	for _, constraint := range analysis.ResourceConstraints {
		if constraint.Utilization > 80 {
			recommendations = append(recommendations, fmt.Sprintf("考虑增加 %s 的容量", constraint.ResourceName))
		}
	}

	// 通用建议
	if len(analysis.BottleneckTasks) > 3 {
		recommendations = append(recommendations, "建议进行全面的流程优化")
	}

	return recommendations
}

// calculateBottleneckSeverity 计算瓶颈严重程度
func (s *BPMNMonitoringService) calculateBottleneckSeverity(analysis *BottleneckAnalysis) string {
	highImpactCount := 0
	for _, task := range analysis.BottleneckTasks {
		if task.ImpactScore > 70 {
			highImpactCount++
		}
	}

	if highImpactCount > 5 {
		return "critical"
	} else if highImpactCount > 3 {
		return "high"
	} else if highImpactCount > 1 {
		return "medium"
	}
	return "low"
}

// GetRealTimeMetrics 获取实时指标
func (s *BPMNMonitoringService) GetRealTimeMetrics(ctx context.Context, tenantID int) (*RealTimeMetrics, error) {
	metrics := &RealTimeMetrics{
		ResourceUsage: make(map[string]float64),
		Alerts:        []*PerformanceAlert{},
		LastUpdated:   time.Now(),
	}

	// 获取活跃实例数量
	activeInstances, err := s.client.ProcessInstance.Query().
		Where(processinstance.TenantID(tenantID)).
		Where(processinstance.Status("running")).
		Count(ctx)
	if err != nil {
		return nil, err
	}
	metrics.ActiveInstances = activeInstances

	// 获取活跃任务数量
	activeTasks, err := s.client.ProcessTask.Query().
		Where(processtask.TenantID(tenantID)).
		Where(processtask.StatusIn("waiting", "in_progress")).
		Count(ctx)
	if err != nil {
		return nil, err
	}
	metrics.ActiveTasks = activeTasks

	// 获取队列长度
	queueLength, err := s.client.ProcessTask.Query().
		Where(processtask.TenantID(tenantID)).
		Where(processtask.Status("waiting")).
		Count(ctx)
	if err != nil {
		return nil, err
	}
	metrics.QueueLength = queueLength

	// 计算吞吐量（最近1小时）
	oneHourAgo := time.Now().Add(-time.Hour)
	recentInstances, err := s.client.ProcessInstance.Query().
		Where(processinstance.TenantID(tenantID)).
		Where(processinstance.StartTimeGTE(oneHourAgo)).
		Count(ctx)
	if err != nil {
		return nil, err
	}
	metrics.Throughput = float64(recentInstances)

	// 计算错误率
	totalInstances, err := s.client.ProcessInstance.Query().
		Where(processinstance.TenantID(tenantID)).
		Where(processinstance.StartTimeGTE(oneHourAgo)).
		Count(ctx)
	if err != nil {
		return nil, err
	}

	failedInstances, err := s.client.ProcessInstance.Query().
		Where(processinstance.TenantID(tenantID)).
		Where(processinstance.Status("failed")).
		Where(processinstance.StartTimeGTE(oneHourAgo)).
		Count(ctx)
	if err != nil {
		return nil, err
	}

	if totalInstances > 0 {
		metrics.ErrorRate = float64(failedInstances) / float64(totalInstances) * 100
	}

	// 生成性能告警
	metrics.Alerts = s.generatePerformanceAlerts(metrics)

	return metrics, nil
}

// generatePerformanceAlerts 生成性能告警
func (s *BPMNMonitoringService) generatePerformanceAlerts(metrics *RealTimeMetrics) []*PerformanceAlert {
	var alerts []*PerformanceAlert

	// 队列长度告警
	if metrics.QueueLength > 20 {
		alerts = append(alerts, &PerformanceAlert{
			ID:           fmt.Sprintf("queue-%d", time.Now().Unix()),
			Type:         "performance",
			Severity:     "warning",
			Message:      "任务队列长度过高",
			Timestamp:    time.Now(),
			ResourceType: "queue",
			Value:        float64(metrics.QueueLength),
			Threshold:    20,
			Status:       "active",
		})
	}

	// 错误率告警
	if metrics.ErrorRate > 5 {
		alerts = append(alerts, &PerformanceAlert{
			ID:           fmt.Sprintf("error-%d", time.Now().Unix()),
			Type:         "error",
			Severity:     "error",
			Message:      "流程错误率过高",
			Timestamp:    time.Now(),
			ResourceType: "process",
			Value:        metrics.ErrorRate,
			Threshold:    5,
			Status:       "active",
		})
	}

	return alerts
}

// GetProcessMetrics 获取流程指标（完整实现）
func (s *BPMNMonitoringService) GetProcessMetrics(ctx context.Context, req *ProcessMetricsRequest) (*ProcessMetrics, error) {
	metrics := &ProcessMetrics{
		ProcessDefinitionKey: req.ProcessDefinitionKey,
		TotalInstances:       0,
		RunningInstances:     0,
		CompletedInstances:   0,
		FailedInstances:      0,
		AverageDuration:      0,
		SuccessRate:          100.0,
		PerformanceMetrics: &PerformanceMetrics{
			Throughput:          0.0,
			AverageResponseTime: 0.0,
			PeakConcurrency:     0,
			ResourceUtilization: 0.0,
			ErrorRate:           0.0,
			Availability:        0.0, // 无实例时保持 0（未测量），不预置 99.9 假健康值
			LatencyPercentile95: 0.0,
			LatencyPercentile99: 0.0,
		},
		TaskMetrics: make(map[string]*TaskMetrics),
		BottleneckAnalysis: &BottleneckAnalysis{
			BottleneckTasks:     []*BottleneckTask{},
			SlowestPaths:        []*SlowestPath{},
			ResourceConstraints: []*ResourceConstraint{},
			Recommendations:     []string{},
			Severity:            "low",
		},
		TenantID:  req.TenantID,
		TimeRange: req.TimeRange,
	}

	// 1. 构建基础查询。租户 fail-closed：与 ListProcessInstancesStatus 同款，
	// 缺租户上下文时旧实现不加谓词，指标退化成全租户聚合（跨租户数据泄露到
	// 监控页），按 401 拒绝。
	if req.TenantID <= 0 {
		return nil, common.NewUnauthorizedError("缺少有效租户上下文")
	}
	query := s.client.ProcessInstance.Query().Where(processinstance.TenantID(req.TenantID))
	if req.ProcessDefinitionKey != "" {
		query = query.Where(processinstance.ProcessDefinitionKey(req.ProcessDefinitionKey))
	}
	if req.StartTime != nil {
		query = query.Where(processinstance.StartTimeGTE(*req.StartTime))
	}
	if req.EndTime != nil {
		query = query.Where(processinstance.StartTimeLTE(*req.EndTime))
	}

	// 2. 统计总数
	total, err := query.Clone().Count(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询流程实例总数失败: %w", err)
	}
	metrics.TotalInstances = total

	if total == 0 {
		return metrics, nil
	}

	// 3. 统计各状态数量（Status 是 string 类型）。
	// 这 5 个 Count 旧实现全部 `count, _ :=` 吞错：DB 故障时返回全 0 的状态
	// 实例数，SuccessRate 变成 0/0，监控页显示「零运行/零失败」的假象。
	// 任何一个 Count 失败都整单返回错误，由 handler 映射 500。
	statusCounts := make([]int, 5)
	for i, status := range []string{"running", "completed", "failed", "terminated", "suspended"} {
		count, countErr := query.Clone().Where(processinstance.Status(status)).Count(ctx)
		if countErr != nil {
			return nil, fmt.Errorf("查询 %s 状态流程实例数失败: %w", status, countErr)
		}
		statusCounts[i] = count
	}
	runningCount, completedCount, failedCount, terminatedCount, suspendedCount := statusCounts[0], statusCounts[1], statusCounts[2], statusCounts[3], statusCounts[4]

	metrics.RunningInstances = runningCount
	metrics.CompletedInstances = completedCount
	metrics.FailedInstances = failedCount + terminatedCount
	metrics.SuccessRate = float64(completedCount) / float64(total) * 100

	// 4~7. 平均时长 / 性能指标 / 任务指标 / 瓶颈分析：这些子分析内部的 DB 查询
	// 故障此前被 `if err == nil` 吞掉，导致 metrics 带着预置骨架（错误率 0%、
	// 空任务指标、空瓶颈分析）返回，把「查询失败」伪装成「没有数据」。
	// 任一子分析失败都整单返回错误，由 handler 映射 500。
	avgDuration, err := s.calculateAverageDuration(ctx, query.Clone())
	if err != nil {
		return nil, fmt.Errorf("计算平均持续时间失败: %w", err)
	}
	metrics.AverageDuration = avgDuration

	perf, err := s.calculatePerformanceMetrics(ctx, query.Clone())
	if err != nil {
		return nil, fmt.Errorf("计算性能指标失败: %w", err)
	}
	if perf != nil {
		metrics.PerformanceMetrics = perf
	}

	taskMetrics, err := s.getTaskMetrics(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("计算任务指标失败: %w", err)
	}
	if taskMetrics != nil {
		metrics.TaskMetrics = taskMetrics
	}

	bottleneck, err := s.analyzeBottlenecks(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("分析流程瓶颈失败: %w", err)
	}
	if bottleneck != nil {
		metrics.BottleneckAnalysis = bottleneck
	}

	// 8. 写入运行时信息
	metrics.PerformanceMetrics.PeakConcurrency = runningCount + suspendedCount

	return metrics, nil
}

// ListProcessInstanceStatusQuery 流程实例状态查询请求
type ListProcessInstanceStatusQuery = dto.ListProcessInstanceStatusQuery

// ListProcessInstancesStatus 批量查询流程实例状态（真实实现）
func (s *BPMNMonitoringService) ListProcessInstancesStatus(ctx context.Context, query *ListProcessInstanceStatusQuery) ([]*ProcessInstanceStatus, int, error) {
	if query == nil {
		return []*ProcessInstanceStatus{}, 0, nil
	}
	// 租户 fail-closed：旧实现 `TenantID > 0` 才加租户谓词，缺租户上下文时查询
	// 退化成全租户扫描——监控页展示所有租户的实例，total 也跨租户统计。
	// 缺租户上下文本质是认证问题，与 handler 层 tenantIDFromCtx 同口径返回 401。
	if query.TenantID <= 0 {
		return nil, 0, common.NewUnauthorizedError("缺少有效租户上下文")
	}

	dbQuery := s.client.ProcessInstance.Query().Where(processinstance.TenantID(query.TenantID))
	if query.ProcessKey != "" {
		dbQuery = dbQuery.Where(processinstance.ProcessDefinitionKey(query.ProcessKey))
	}
	if query.Status != "" {
		dbQuery = dbQuery.Where(processinstance.Status(query.Status))
	}
	if query.StartTime != nil {
		dbQuery = dbQuery.Where(processinstance.StartTimeGTE(*query.StartTime))
	}
	if query.EndTime != nil {
		dbQuery = dbQuery.Where(processinstance.StartTimeLTE(*query.EndTime))
	}
	// assignee 筛选下推：旧实现先 Count/分页、再在内存里按 currentTask.Assignee
	// 过滤，导致 total 是过滤前的总数（前端分页 total 与实际条数不一致），且
	// 过滤发生在分页之后，页内条数错乱。下推为 EXISTS 语义：该实例存在
	// assigned/in_progress 且 assignee 匹配的活动任务。
	// 原内存过滤取「第一条活动任务」的 Assignee 比较，而 First 无 ORDER BY、
	// 顺序本就不确定（多活动任务时行为漂移）；下推把它收敛为确定语义。
	if query.Assignee != "" {
		dbQuery = dbQuery.Where(processinstance.HasProcessTasksWith(
			processtask.Assignee(query.Assignee),
			processtask.StatusIn("assigned", "in_progress"),
		))
	}

	total, err := dbQuery.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("查询流程实例总数失败: %w", err)
	}

	// 分页：页长由 HTTP 入口的 common.GetPaginationFromQuery 决定，这里只兜非 HTTP
	// 调用方，这里不再自建缺省或上界，pageSize=5000 之类的越界值不会原样进 LIMIT。
	page, pageSize := common.ValidatePagination(query.Page, query.PageSize)
	dbQuery = dbQuery.Order(ent.Desc(processinstance.FieldStartTime)).
		Offset((page - 1) * pageSize).Limit(pageSize)

	instances, err := dbQuery.All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("查询流程实例失败: %w", err)
	}

	statuses := make([]*ProcessInstanceStatus, 0, len(instances))
	for _, inst := range instances {
		status := &ProcessInstanceStatus{
			ProcessInstanceID: inst.ProcessInstanceID,
			Status:            string(inst.Status),
			StartTime:         inst.StartTime,
			TenantID:          inst.TenantID,
			Variables:         inst.Variables,
			Progress:          0.0,
			RiskLevel:         "low",
		}

		// 期望结束时间 = 开始时间 + 默认 SLA（4 小时，按可配置调整）
		if !inst.StartTime.IsZero() {
			estimated := inst.StartTime.Add(4 * time.Hour)
			status.ExpectedEndTime = &estimated
			status.EstimatedDuration = time.Since(inst.StartTime)
			// 风险等级：超过期望时长则升级
			if time.Since(inst.StartTime) > 4*time.Hour {
				status.RiskLevel = "high"
			} else if time.Since(inst.StartTime) > 2*time.Hour {
				status.RiskLevel = "medium"
			}
		}

		// 查询当前任务（状态 assigned/in_progress）。NotFound = 该实例没有活动
		// 任务，属正常态，保持 CurrentTask 为空；其余错误上抛——旧实现
		// `if err == nil` 把 DB 故障静默成「无当前任务」，监控页把查询失败
		// 伪装成实例空闲。
		currentTask, taskErr := s.client.ProcessTask.Query().
			Where(processtask.ProcessInstanceID(inst.ID)).
			Where(processtask.StatusIn("assigned", "in_progress")).
			First(ctx)
		if taskErr != nil && !ent.IsNotFound(taskErr) {
			return nil, 0, fmt.Errorf("查询实例 %s 当前任务失败: %w", inst.ProcessInstanceID, taskErr)
		}
		if taskErr == nil && currentTask != nil {
			status.CurrentTask = currentTask.TaskType
			status.Assignee = currentTask.Assignee
		}

		// 计算进度。失败即上抛：旧实现 `err == nil` 把 DB 故障静默成 0% 进度，
		// 监控页把查询失败伪装成「流程零进度」。
		progress, progErr := s.calculateProcessProgress(ctx, inst.ID)
		if progErr != nil {
			return nil, 0, fmt.Errorf("计算实例 %s 进度失败: %w", inst.ProcessInstanceID, progErr)
		}
		status.Progress = progress

		statuses = append(statuses, status)
	}

	return statuses, total, nil
}
