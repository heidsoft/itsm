package service

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/processauditlog"
	"itsm-backend/ent/processdefinition"
	"itsm-backend/ent/processinstance"

	"go.uber.org/zap"
)

// BPMNAuditService BPMN审计服务
type BPMNAuditService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

// NewBPMNAuditService 创建BPMN审计服务
func NewBPMNAuditService(client *ent.Client, logger *zap.SugaredLogger) *BPMNAuditService {
	return &BPMNAuditService{
		client: client,
		logger: logger,
	}
}

// clampBPMNAuditWindow 把审计查询窗口收进 [end-maxWindow, end]。
//
// HTTP 入口 handlers/bpmn/dashboard.go 的 startTime/endTime 完全由 query 决定，
// 默认 7 天但可传 100 年。这里刻意选择「夹紧 + WARN」而不是返回 400：
// 该 handler 的错误出口是 failInternal（统一 500），service 抛 AppError 会被
// 兜底成 500，反而比收窄窗口更糟。夹紧不改变已有正常请求的语义，超限一律留痕。
func (s *BPMNAuditService) clampBPMNAuditWindow(start, end time.Time, caller string) (time.Time, time.Time) {
	maxWindow := time.Duration(maxBPMNAuditWindowDays) * 24 * time.Hour
	if end.IsZero() {
		end = time.Now()
	}
	if start.IsZero() {
		start = end.Add(-maxWindow)
	}
	if end.Before(start) {
		s.warnAuditWindow(caller, "inverted", start, end)
		start = end
	}
	if end.Sub(start) > maxWindow {
		s.warnAuditWindow(caller, "over_limit", start, end)
		start = end.Add(-maxWindow)
	}
	return start, end
}

func (s *BPMNAuditService) warnAuditWindow(caller, reason string, start, end time.Time) {
	if s.logger == nil {
		return
	}
	s.logger.Warnw("BPMN audit query window clamped",
		"caller", caller, "reason", reason,
		"original_start", start, "end", end,
		"max_days", maxBPMNAuditWindowDays, "max_rows", maxBPMNAuditRows)
}

// BPMN 审计读面的无界防护（L9）。
// 时间线/用户活动/活动统计曾经裸 .All(ctx)，客户端把 endTime 传到 100 年后
// 就能把整张 process_audit_logs 拉进内存。这里统一夹窗口 + 加行数上限。
const (
	maxBPMNAuditRows       = 5000
	maxBPMNAuditWindowDays = 366
)

// AuditAction 审计操作类型
const (
	AuditActionProcessStarted    = "started"
	AuditActionProcessCompleted  = "completed"
	AuditActionProcessSuspended  = "suspended"
	AuditActionProcessResumed    = "resumed"
	AuditActionProcessTerminated = "terminated"
	AuditActionTaskAssigned      = "assigned"
	AuditActionTaskUnassigned    = "unassigned"
	AuditActionTaskClaimed       = "claimed"
	AuditActionTaskCompleted     = "completed"
	AuditActionTaskCancelled     = "cancelled"
	AuditActionTaskEscalated     = "escalated"
	AuditActionCompensated       = "compensated"
	AuditActionTaskReassigned    = "reassigned"
	AuditActionVariableChanged   = "variable_changed"
	AuditActionActivityStarted   = "activity_started"
	AuditActionActivityCompleted = "activity_completed"
)

// ActivityType 活动类型
const (
	ActivityTypeStartEvent        = "startEvent"
	ActivityTypeEndEvent          = "endEvent"
	ActivityTypeUserTask          = "userTask"
	ActivityTypeServiceTask       = "serviceTask"
	ActivityTypeScriptTask        = "scriptTask"
	ActivityTypeManualTask        = "manualTask"
	ActivityTypeGateway           = "gateway"
	ActivityTypeSubProcess        = "subProcess"
	ActivityTypeIntermediateEvent = "intermediateEvent"
)

// AuditContext 审计上下文
type AuditContext struct {
	ProcessInstanceID    int    // ProcessInstance 表的数据库整数主键（instance.ID）
	ProcessInstanceKey   string // BPMN 流程实例业务键（instance.ProcessInstanceID，例如 PI-change-123）
	ProcessDefinitionKey string
	ProcessDefinitionID  int
	ActivityID           string
	ActivityName         string
	ActivityType         string
	Action               string
	UserID               int
	UserName             string
	AssigneeID           int
	AssigneeName         string
	VariablesBefore      map[string]interface{}
	VariablesAfter       map[string]interface{}
	Comment              string
	IPAddress            string
	UserAgent            string
	TenantID             int
	DurationMs           int
	Metadata             map[string]interface{}
}

// RecordAudit 记录审计日志
func (s *BPMNAuditService) RecordAudit(ctx context.Context, auditCtx *AuditContext) error {
	return s.RecordAuditWithClient(ctx, s.client, auditCtx)
}

// RecordAuditWithClient 在调用方提供的客户端（可为事务客户端）内写入审计日志。
// 用于需要与业务写入同事务提交的场景，保证审计与业务状态原子一致。
func (s *BPMNAuditService) RecordAuditWithClient(ctx context.Context, client *ent.Client, auditCtx *AuditContext) error {
	startTime := time.Now()

	// 构建审计日志
	create := client.ProcessAuditLog.Create().
		SetProcessInstanceID(auditCtx.ProcessInstanceID).
		SetProcessInstanceKey(auditCtx.ProcessInstanceKey).
		SetProcessDefinitionKey(auditCtx.ProcessDefinitionKey).
		SetProcessDefinitionID(auditCtx.ProcessDefinitionID).
		SetActivityID(auditCtx.ActivityID).
		SetActivityName(auditCtx.ActivityName).
		SetActivityType(auditCtx.ActivityType).
		SetAction(auditCtx.Action).
		SetUserID(auditCtx.UserID).
		SetUserName(auditCtx.UserName).
		SetAssigneeID(auditCtx.AssigneeID).
		SetAssigneeName(auditCtx.AssigneeName).
		SetVariablesBefore(auditCtx.VariablesBefore).
		SetVariablesAfter(auditCtx.VariablesAfter).
		SetComment(auditCtx.Comment).
		SetIPAddress(auditCtx.IPAddress).
		SetUserAgent(auditCtx.UserAgent).
		SetTenantID(auditCtx.TenantID).
		SetTimestamp(time.Now()).
		SetMetadata(auditCtx.Metadata)

	// 如果没有设置durationMs，在保存后计算
	if auditCtx.DurationMs > 0 {
		create.SetDurationMs(auditCtx.DurationMs)
	} else {
		create.SetDurationMs(int(time.Since(startTime).Milliseconds()))
	}

	_, err := create.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to record audit log", "error", err, "action", auditCtx.Action)
		return fmt.Errorf("记录审计日志失败: %w", err)
	}

	s.logger.Debugw("Audit log recorded", "action", auditCtx.Action, "processInstanceKey", auditCtx.ProcessInstanceKey)
	return nil
}

// RecordProcessStarted 记录流程启动
func (s *BPMNAuditService) RecordProcessStarted(ctx context.Context, instance *ent.ProcessInstance, userID int, userName string, variables map[string]interface{}) error {
	return s.RecordAudit(ctx, &AuditContext{
		ProcessInstanceID:    instance.ID,
		ProcessInstanceKey:   instance.ProcessInstanceID,
		ProcessDefinitionKey: instance.ProcessDefinitionKey,
		ProcessDefinitionID:  instance.ProcessDefinitionID,
		ActivityID:           "start",
		ActivityName:         "流程开始",
		ActivityType:         ActivityTypeStartEvent,
		Action:               AuditActionProcessStarted,
		UserID:               userID,
		UserName:             userName,
		VariablesBefore:      nil,
		VariablesAfter:       variables,
		TenantID:             instance.TenantID,
	})
}

// RecordProcessCompleted 记录流程完成
func (s *BPMNAuditService) RecordProcessCompleted(ctx context.Context, instance *ent.ProcessInstance, userID int, userName string, variables map[string]interface{}) error {
	return s.RecordAudit(ctx, &AuditContext{
		ProcessInstanceID:    instance.ID,
		ProcessInstanceKey:   instance.ProcessInstanceID,
		ProcessDefinitionKey: instance.ProcessDefinitionKey,
		ProcessDefinitionID:  instance.ProcessDefinitionID,
		ActivityID:           "end",
		ActivityName:         "流程结束",
		ActivityType:         ActivityTypeEndEvent,
		Action:               AuditActionProcessCompleted,
		UserID:               userID,
		UserName:             userName,
		VariablesBefore:      instance.Variables,
		VariablesAfter:       variables,
		TenantID:             instance.TenantID,
	})
}

// taskAuditInstanceEnrichment 只负责从「任务所属租户」内回填实例业务键与定义 ID。
// 审计归属（TenantID）必须取自已通过对象级归属校验的 task.TenantID，不能取自
// 无租户谓词查到的实例：process_instance_id 是无 FK edge 的整数字段，历史导入 /
// 跨租户主键复用可让它指向他租实例，旧实现会把操作人身份与变量写进对方审计流；
// 实例行缺失时 tenantID 还会落成 0，使审计在所有租户查询中不可见。
func taskAuditInstanceEnrichment(ctx context.Context, client *ent.Client, task *ent.ProcessTask) (string, int) {
	if task == nil {
		return "unavailable", 1
	}
	instance, err := client.ProcessInstance.Query().
		Where(
			processinstance.ID(task.ProcessInstanceID),
			processinstance.TenantID(task.TenantID),
		).
		Only(ctx)
	if err != nil {
		// process_instance_key 是 NotEmpty、process_definition_id 是 Positive：
		// 不能返回空值让审计写入校验失败（等于丢审计）。业务键用固定占位，
		// 定义 ID 优先从任务所属租户内按 task.ProcessDefinitionKey 解析，
		// 完全查不到时用占位 1；绝不采用他租实例带过来的 ID。
		const unavailableInstanceKey = "unavailable"
		const unavailableDefinitionID = 1
		definition, defErr := client.ProcessDefinition.Query().
			Where(
				processdefinition.Key(task.ProcessDefinitionKey),
				processdefinition.TenantID(task.TenantID),
			).
			Order(ent.Desc(processdefinition.FieldID)).
			First(ctx)
		if defErr == nil {
			return unavailableInstanceKey, definition.ID
		}
		return unavailableInstanceKey, unavailableDefinitionID
	}
	return instance.ProcessInstanceID, instance.ProcessDefinitionID
}

// RecordTaskAssigned 记录任务分配
func (s *BPMNAuditService) RecordTaskAssigned(ctx context.Context, task *ent.ProcessTask, assignee *ent.User, assignerID int, assignerName string) error {
	assigneeName := ""
	assigneeID := 0
	if assignee != nil {
		assigneeName = assignee.Name
		assigneeID = assignee.ID
	}

	processInstanceKey, processDefinitionID := taskAuditInstanceEnrichment(ctx, s.client, task)

	return s.RecordAudit(ctx, &AuditContext{
		ProcessInstanceID:    task.ProcessInstanceID,
		ProcessInstanceKey:   processInstanceKey,
		ProcessDefinitionKey: task.ProcessDefinitionKey,
		ProcessDefinitionID:  processDefinitionID,
		ActivityID:           task.TaskDefinitionKey,
		ActivityName:         task.TaskName,
		ActivityType:         task.TaskType,
		Action:               AuditActionTaskAssigned,
		UserID:               assignerID,
		UserName:             assignerName,
		AssigneeID:           assigneeID,
		AssigneeName:         assigneeName,
		TenantID:             task.TenantID,
	})
}

// RecordTaskClaimed 记录任务签收
func (s *BPMNAuditService) RecordTaskClaimed(ctx context.Context, task *ent.ProcessTask, userID int, userName string) error {
	return s.RecordTaskClaimedWithClient(ctx, s.client, task, userID, userName, "")
}

// RecordTaskClaimedWithClient 在调用方提供的事务客户端内写入「任务领取」审计。
//
// 领取是最高频的归属变更路径，必须与归属写入同事务提交：审计写不进去时整笔领取
// 回滚，避免出现「任务已归属某人但无领取事实」的状态（与 RecordTaskCompletedWithClient
// 同一约定）。previousAssignee 是变更前的责任人（未指派时为空串），事实形状与
// reassign 对齐，运行历史可直接读出「从谁 → 到谁」。
func (s *BPMNAuditService) RecordTaskClaimedWithClient(ctx context.Context, client *ent.Client, task *ent.ProcessTask, userID int, userName, previousAssignee string) error {
	processInstanceKey, processDefinitionID := taskAuditInstanceEnrichment(ctx, client, task)

	return s.RecordAuditWithClient(ctx, client, &AuditContext{
		ProcessInstanceID:    task.ProcessInstanceID,
		ProcessInstanceKey:   processInstanceKey,
		ProcessDefinitionKey: task.ProcessDefinitionKey,
		ProcessDefinitionID:  processDefinitionID,
		ActivityID:           task.TaskDefinitionKey,
		ActivityName:         task.TaskName,
		ActivityType:         task.TaskType,
		Action:               AuditActionTaskClaimed,
		UserID:               userID,
		UserName:             userName,
		AssigneeID:           userID,
		AssigneeName:         userName,
		VariablesBefore:      map[string]interface{}{"assignee": previousAssignee},
		VariablesAfter:       map[string]interface{}{"assignee": strconv.Itoa(userID)},
		Metadata:             map[string]interface{}{"taskId": task.TaskID, "ownershipAction": "claim"},
		TenantID:             task.TenantID,
	})
}

// RecordTaskCompleted 记录任务完成
func (s *BPMNAuditService) RecordTaskCompleted(ctx context.Context, task *ent.ProcessTask, userID int, userName string, variablesBefore, variablesAfter map[string]interface{}) error {
	return s.RecordTaskCompletedWithClient(ctx, s.client, task, userID, userName, variablesBefore, variablesAfter)
}

// RecordTaskCompletedWithClient 在调用方提供的事务客户端内写入任务完成审计。
// 用于 CompleteTask 事务内保证"任务完成 + 审计"原子性，避免审计丢失。
func (s *BPMNAuditService) RecordTaskCompletedWithClient(ctx context.Context, client *ent.Client, task *ent.ProcessTask, userID int, userName string, variablesBefore, variablesAfter map[string]interface{}) error {
	processInstanceKey, processDefinitionID := taskAuditInstanceEnrichment(ctx, client, task)

	return s.RecordAuditWithClient(ctx, client, &AuditContext{
		ProcessInstanceID:    task.ProcessInstanceID,
		ProcessInstanceKey:   processInstanceKey,
		ProcessDefinitionKey: task.ProcessDefinitionKey,
		ProcessDefinitionID:  processDefinitionID,
		ActivityID:           task.TaskDefinitionKey,
		ActivityName:         task.TaskName,
		ActivityType:         task.TaskType,
		Action:               AuditActionTaskCompleted,
		UserID:               userID,
		UserName:             userName,
		VariablesBefore:      variablesBefore,
		VariablesAfter:       variablesAfter,
		TenantID:             task.TenantID,
	})
}

// RecordVariableChanged 记录变量变更
func (s *BPMNAuditService) RecordVariableChanged(ctx context.Context, instance *ent.ProcessInstance, userID int, userName string, varName string, oldValue, newValue interface{}) error {
	variablesBefore := map[string]interface{}{varName: oldValue}
	variablesAfter := map[string]interface{}{varName: newValue}

	return s.RecordAudit(ctx, &AuditContext{
		ProcessInstanceID:    instance.ID,
		ProcessInstanceKey:   instance.ProcessInstanceID,
		ProcessDefinitionKey: instance.ProcessDefinitionKey,
		ProcessDefinitionID:  instance.ProcessDefinitionID,
		ActivityID:           "variable",
		ActivityName:         "变量变更: " + varName,
		ActivityType:         ActivityTypeServiceTask,
		Action:               AuditActionVariableChanged,
		UserID:               userID,
		UserName:             userName,
		VariablesBefore:      variablesBefore,
		VariablesAfter:       variablesAfter,
		TenantID:             instance.TenantID,
	})
}

// QueryAuditLogs 查询审计日志
func (s *BPMNAuditService) QueryAuditLogs(ctx context.Context, req *QueryAuditLogsRequest) ([]*ent.ProcessAuditLog, int, error) {
	query := s.client.ProcessAuditLog.Query()

	// 构建查询条件
	// L9：客户端可传 100 年窗口，先夹紧再下推时间谓词，避免 Count 全表扫。
	if !req.StartTime.IsZero() || !req.EndTime.IsZero() {
		req.StartTime, req.EndTime = s.clampBPMNAuditWindow(req.StartTime, req.EndTime, "QueryAuditLogs")
	}
	if req.ProcessInstanceID > 0 {
		query = query.Where(processauditlog.ProcessInstanceID(req.ProcessInstanceID))
	}
	if req.ProcessInstanceKey != "" {
		query = query.Where(processauditlog.ProcessInstanceKey(req.ProcessInstanceKey))
	}
	if req.ProcessDefinitionKey != "" {
		query = query.Where(processauditlog.ProcessDefinitionKey(req.ProcessDefinitionKey))
	}
	if req.ActivityID != "" {
		query = query.Where(processauditlog.ActivityID(req.ActivityID))
	}
	if req.ActivityType != "" {
		query = query.Where(processauditlog.ActivityType(req.ActivityType))
	}
	if req.Action != "" {
		query = query.Where(processauditlog.Action(req.Action))
	}
	if req.UserID > 0 {
		query = query.Where(processauditlog.UserID(req.UserID))
	}
	if req.AssigneeID > 0 {
		query = query.Where(processauditlog.AssigneeID(req.AssigneeID))
	}
	if req.TenantID > 0 {
		query = query.Where(processauditlog.TenantID(req.TenantID))
	}
	if !req.StartTime.IsZero() {
		query = query.Where(processauditlog.TimestampGTE(req.StartTime))
	}
	if !req.EndTime.IsZero() {
		query = query.Where(processauditlog.TimestampLTE(req.EndTime))
	}

	// 获取总数
	total, err := query.Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("查询审计日志总数失败: %w", err)
	}

	// 分页：HTTP 入口由 common.GetPaginationFromQuery 单点决定页长，这里只兜非 HTTP
	// 调用方。`if req.Page > 0 && req.PageSize > 0 { Offset/Limit }` 这种条件式分页
	// 在页长为 0 或负值时整个分支不成立、LIMIT 子句被跳过，审计日志会按过滤条件
	// 整表读出；归一后任何取值都必然带 LIMIT。
	req.Page, req.PageSize = common.ValidatePagination(req.Page, req.PageSize)
	query = query.Offset((req.Page - 1) * req.PageSize).Limit(req.PageSize)

	// 排序
	if req.SortBy != "" {
		switch req.SortBy {
		case "timestamp":
			if req.SortOrder == "asc" {
				query = query.Order(ent.Asc(processauditlog.FieldTimestamp))
			} else {
				query = query.Order(ent.Desc(processauditlog.FieldTimestamp))
			}
		default:
			query = query.Order(ent.Desc(processauditlog.FieldTimestamp))
		}
	} else {
		query = query.Order(ent.Desc(processauditlog.FieldTimestamp))
	}

	logs, err := query.All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("查询审计日志失败: %w", err)
	}

	return logs, total, nil
}

// GetProcessTimeline 获取流程时间线
func (s *BPMNAuditService) GetProcessTimeline(ctx context.Context, processInstanceKey string, tenantID int) ([]*ent.ProcessAuditLog, error) {
	query := s.client.ProcessAuditLog.Query().
		Where(processauditlog.ProcessInstanceKey(processInstanceKey))

	if tenantID > 0 {
		query = query.Where(processauditlog.TenantID(tenantID))
	}

	logs, err := query.
		Order(ent.Asc(processauditlog.FieldTimestamp)).
		Limit(maxBPMNAuditRows).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取流程时间线失败: %w", err)
	}
	return logs, nil
}

// GetUserActivity 获取用户活动
func (s *BPMNAuditService) GetUserActivity(ctx context.Context, userID int, tenantID int, startTime, endTime time.Time) ([]*ent.ProcessAuditLog, error) {
	startTime, endTime = s.clampBPMNAuditWindow(startTime, endTime, "GetUserActivity")
	query := s.client.ProcessAuditLog.Query().
		Where(processauditlog.UserID(userID)).
		Where(processauditlog.TimestampGTE(startTime)).
		Where(processauditlog.TimestampLTE(endTime))

	if tenantID > 0 {
		query = query.Where(processauditlog.TenantID(tenantID))
	}

	return query.Order(ent.Desc(processauditlog.FieldTimestamp)).Limit(maxBPMNAuditRows).All(ctx)
}

// GetActivityStatistics 获取活动统计
func (s *BPMNAuditService) GetActivityStatistics(ctx context.Context, processDefinitionKey string, tenantID int, startTime, endTime time.Time) (map[string]int, error) {
	stats := make(map[string]int)

	startTime, endTime = s.clampBPMNAuditWindow(startTime, endTime, "GetActivityStatistics")
	query := s.client.ProcessAuditLog.Query().
		Where(processauditlog.ProcessDefinitionKey(processDefinitionKey)).
		Where(processauditlog.TimestampGTE(startTime)).
		Where(processauditlog.TimestampLTE(endTime))

	if tenantID > 0 {
		query = query.Where(processauditlog.TenantID(tenantID))
	}

	logs, err := query.Limit(maxBPMNAuditRows).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取活动统计失败: %w", err)
	}

	for _, log := range logs {
		action := log.Action
		stats[action]++
	}

	return stats, nil
}

// QueryAuditLogsRequest 查询审计日志请求
type QueryAuditLogsRequest = dto.QueryAuditLogsRequest
