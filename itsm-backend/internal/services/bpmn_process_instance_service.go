package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/processexecutionhistory"
	"itsm-backend/ent/processinstance"

	"go.uber.org/zap"
)

// ---------------------------------------------------------------------------
// bpmn_process_instance_service.go — 流程实例查询与变量管理
//
// 职责：流程实例的查询（单个/列表）、变量读写、执行历史、统计。
// 不包含实例的生命周期流转（启动/暂停/恢复/终止在 bpmn_process_engine.go）。
//
// 社区贡献者只需理解此文件即可掌握实例的读取面。
// ---------------------------------------------------------------------------

// Request/Response DTOs

// ListProcessInstancesRequest 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type ListProcessInstancesRequest = dto.ListProcessInstancesRequest

// InstanceStatisticsRequest 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type InstanceStatisticsRequest = dto.InstanceStatisticsRequest

// InstanceStatistics 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type InstanceStatistics = dto.InstanceStatistics

// Service struct

type bpmnProcessInstanceService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

// Queries

// GetProcessInstance 读取流程实例。
//
// 主寻址键是 BPMN processInstanceId（PI-* 业务键，schema 全局唯一），
// suspend/resume/terminate/approval-history 与 monitoring 表面都以该键寻址。
// 列表响应的 id 是数字 Ent ID：调用方（CLI/MCP/agent）天然会拿列表里的 id
// 再调详情，只认 PI-* 会让这个 id 变成「必 404」的陷阱。因此数字形态在
// 租户内按主键兜底解析；非数字或查不到仍返回 not found。
func (s *bpmnProcessInstanceService) GetProcessInstance(ctx context.Context, processInstanceID string) (*ent.ProcessInstance, error) {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	instance, err := s.client.ProcessInstance.Query().
		Where(processinstance.ProcessInstanceID(processInstanceID), processinstance.TenantID(tenantID)).
		First(ctx)
	if err == nil {
		return instance, nil
	}
	if !ent.IsNotFound(err) {
		return nil, fmt.Errorf("获取流程实例失败: %w", err)
	}

	numericID, convErr := strconv.Atoi(processInstanceID)
	if convErr != nil || numericID <= 0 {
		return nil, fmt.Errorf("获取流程实例失败: %w", err)
	}
	instance, byIDErr := s.client.ProcessInstance.Query().
		Where(processinstance.IDEQ(numericID), processinstance.TenantID(tenantID)).
		First(ctx)
	if byIDErr != nil {
		return nil, fmt.Errorf("获取流程实例失败: %w", byIDErr)
	}
	return instance, nil
}

func (s *bpmnProcessInstanceService) ListProcessInstances(ctx context.Context, req *ListProcessInstancesRequest) ([]*ent.ProcessInstance, int, error) {
	ctxTenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, 0, err
	}
	tenantID := ctxTenantID
	if req.TenantID > 0 && req.TenantID != ctxTenantID {
		return nil, 0, fmt.Errorf("请求租户 %d 与上下文租户 %d 不一致，已拒绝", req.TenantID, ctxTenantID)
	}

	query := s.client.ProcessInstance.Query().
		Where(processinstance.TenantID(tenantID))

	if req.ProcessDefinitionKey != "" {
		query = query.Where(processinstance.ProcessDefinitionKey(req.ProcessDefinitionKey))
	}
	if req.Status != "" {
		query = query.Where(processinstance.Status(req.Status))
	}
	if req.BusinessKey != "" {
		query = query.Where(processinstance.BusinessKey(req.BusinessKey))
	}

	total, err := query.Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("获取流程实例总数失败: %w", err)
	}

	// 分页归一化是 SQL 上界的唯一入口：service 直调方可能不设分页（0 会
	// 跳过整个 LIMIT 分支=全量拉取）或传超大页长。缺省 1/20，超上限夹紧。
	req.Page, req.PageSize = common.ValidatePagination(req.Page, req.PageSize)
	offset := (req.Page - 1) * req.PageSize
	query = query.Offset(offset).Limit(req.PageSize)

	instances, err := query.Order(ent.Desc(processinstance.FieldStartTime)).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("获取流程实例列表失败: %w", err)
	}

	return instances, total, nil
}

// Variables

func (s *bpmnProcessInstanceService) GetProcessInstanceVariables(ctx context.Context, processInstanceID string) (map[string]interface{}, error) {
	instance, err := s.GetProcessInstance(ctx, processInstanceID)
	if err != nil {
		return nil, err
	}

	return instance.Variables, nil
}

func (s *bpmnProcessInstanceService) SetProcessInstanceVariables(ctx context.Context, processInstanceID string, variables map[string]interface{}) error {
	instance, err := s.GetProcessInstance(ctx, processInstanceID)
	if err != nil {
		return err
	}

	if err := rejectStarterVariableChanges(variables); err != nil {
		return err
	}
	_, err = updateProcessInstanceVariablesCAS(ctx, s.client, instance.ID, instance.TenantID, func(vars map[string]interface{}) error {
		for key := range variables {
			if strings.HasPrefix(key, "_") {
				return common.NewBadRequestError(fmt.Sprintf("流程内部变量 %s 不允许通过 API 覆盖", key), nil)
			}
			// 身份键只由后端生成（实例行 tenant_id 才是权威）；PATCH 改写它会让
			// ServiceTask handler 的变量租户与实例租户分叉（codex 审计 P1-01）。
			if key == "tenant_id" {
				return common.NewBadRequestError("租户身份变量 tenant_id 不允许通过 API 覆盖", nil)
			}
		}
		for key, value := range variables {
			vars[key] = value
		}
		return nil
	})
	return err
}

// History

func (s *bpmnProcessInstanceService) GetProcessInstanceHistory(ctx context.Context, processInstanceID string) ([]*ent.ProcessExecutionHistory, error) {
	// 历史表按数字实例 ID 存外键，但对外寻址键与 GetProcessInstance 一致（PI 业务键），
	// 先经租户谓词解析实例，再以实例 ID 读历史。
	instance, err := s.GetProcessInstance(ctx, processInstanceID)
	if err != nil {
		return nil, err
	}
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}

	query := s.client.ProcessExecutionHistory.Query().
		Where(
			processexecutionhistory.ProcessInstanceID(instance.ID),
			processexecutionhistory.TenantID(tenantID),
		)

	history, err := query.Order(ent.Asc(processexecutionhistory.FieldTimestamp)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取流程实例历史失败: %w", err)
	}

	return history, nil
}

// Statistics

// GetInstanceStatistics 获取实例统计
func (s *bpmnProcessInstanceService) GetInstanceStatistics(ctx context.Context, req *InstanceStatisticsRequest) (*InstanceStatistics, error) {
	ctxTenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	tenantID := ctxTenantID
	if req.TenantID > 0 && req.TenantID != ctxTenantID {
		return nil, fmt.Errorf("请求租户 %d 与上下文租户 %d 不一致，已拒绝", req.TenantID, ctxTenantID)
	}

	query := s.client.ProcessInstance.Query().
		Where(processinstance.TenantID(tenantID))

	if req.ProcessDefinitionKey != "" {
		query = query.Where(processinstance.ProcessDefinitionKey(req.ProcessDefinitionKey))
	}
	if req.StartDate != nil {
		query = query.Where(processinstance.StartTimeGTE(*req.StartDate))
	}
	if req.EndDate != nil {
		query = query.Where(processinstance.StartTimeLTE(*req.EndDate))
	}

	instances, err := query.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取实例统计失败: %w", err)
	}

	stats := &InstanceStatistics{
		Total:      len(instances),
		Running:    0,
		Completed:  0,
		Suspended:  0,
		Terminated: 0,
	}

	for _, inst := range instances {
		switch inst.Status {
		case "running":
			stats.Running++
		case "completed":
			stats.Completed++
		case "suspended":
			stats.Suspended++
		case "terminated":
			stats.Terminated++
		}
	}

	if req.Status != "" {
		stats.Total = 0
		switch req.Status {
		case "running":
			stats.Total = stats.Running
		case "completed":
			stats.Total = stats.Completed
		case "suspended":
			stats.Total = stats.Suspended
		case "terminated":
			stats.Total = stats.Terminated
		}
	}

	return stats, nil
}
