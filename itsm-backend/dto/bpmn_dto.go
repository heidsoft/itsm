package dto

import (
	"fmt"
	"strings"
	"time"

	"itsm-backend/ent"
)

// BPMNProcessDefinitionResponse BPMN流程定义响应（camelCase JSON，供前端使用）
//
// 字段说明:
//   - ID: 数据库主键
//   - Key: 流程定义Key，BPMN标准
//   - Name: 流程定义名称
//   - Description: 流程描述
//   - Version: 版本号
//   - Category: 流程分类
//   - BpmnXML: BPMN XML定义内容
//   - ProcessVariables: 流程变量定义
//   - IsActive: 是否激活
//   - IsLatest: 是否最新版本
//   - DeploymentID: 部署ID
//   - DeploymentName: 部署名称
//   - DeployedAt: 部署时间
//   - TenantID: 租户ID
//   - CreatedAt: 创建时间
//   - UpdatedAt: 更新时间
type BPMNProcessDefinitionResponse struct {
	ApprovalConfig   *DesignerApprovalConfig `json:"approvalConfig,omitempty"`
	SLAConfig        map[string]interface{}  `json:"slaConfig,omitempty"`
	ID               int                     `json:"id"`
	Key              string                  `json:"key"`
	Name             string                  `json:"name"`
	Description      string                  `json:"description"`
	Version          string                  `json:"version"`
	Category         string                  `json:"category"`
	BpmnXML          string                  `json:"bpmnXml"`
	ProcessVariables map[string]interface{}  `json:"processVariables"`
	IsActive         bool                    `json:"isActive"`
	IsLatest         bool                    `json:"isLatest"`
	DeploymentID     int                     `json:"deploymentId"`
	DeploymentName   string                  `json:"deploymentName"`
	DeployedAt       time.Time               `json:"deployedAt,omitempty"`
	TenantID         int                     `json:"tenantId"`
	CreatedAt        time.Time               `json:"createdAt"`
	UpdatedAt        time.Time               `json:"updatedAt"`
}

// ToBPMNProcessDefinitionResponse 将 ent.ProcessDefinition 转换为 BPMNProcessDefinitionResponse
func ToBPMNProcessDefinitionResponse(p *ent.ProcessDefinition) *BPMNProcessDefinitionResponse {
	if p == nil {
		return nil
	}
	var approval *DesignerApprovalConfig
	if a := p.ApprovalConfig; a != nil {
		approval = &DesignerApprovalConfig{RequireApproval: a.RequireApproval, ApprovalType: a.ApprovalType, Approvers: append([]int{}, a.Approvers...)}
	}
	return &BPMNProcessDefinitionResponse{
		ApprovalConfig: approval, SLAConfig: p.SLAConfig,
		ID:               p.ID,
		Key:              p.Key,
		Name:             p.Name,
		Description:      p.Description,
		Version:          p.Version,
		Category:         p.Category,
		BpmnXML:          string(p.BpmnXML),
		ProcessVariables: p.ProcessVariables,
		IsActive:         p.IsActive,
		IsLatest:         p.IsLatest,
		DeploymentID:     p.DeploymentID,
		DeploymentName:   p.DeploymentName,
		DeployedAt:       p.DeployedAt,
		TenantID:         p.TenantID,
		CreatedAt:        p.CreatedAt,
		UpdatedAt:        p.UpdatedAt,
	}
}

// ToBPMNProcessDefinitionListResponse 批量转换
//
// 列表项不携带 BPMN XML：单份十几 KB，一页 20 条就是几百 KB，而预览/设计器
// 都按 key 走详情接口取 XML，列表载荷没有任何消费者（前端 admin/workflows
// 详情按需 getWorkflow、workflow-api 的 getWorkflows 注释均按此契约适配）。
func ToBPMNProcessDefinitionListResponse(definitions []*ent.ProcessDefinition) []*BPMNProcessDefinitionResponse {
	if definitions == nil {
		return []*BPMNProcessDefinitionResponse{}
	}
	result := make([]*BPMNProcessDefinitionResponse, 0, len(definitions))
	for _, p := range definitions {
		item := ToBPMNProcessDefinitionResponse(p)
		if item != nil {
			item.BpmnXML = ""
			item.ApprovalConfig = nil
			item.SLAConfig = nil
		}
		result = append(result, item)
	}
	return result
}

// BPMNProcessInstanceResponse BPMN流程实例响应（camelCase JSON，供前端使用）
//
// 字段说明:
//   - ID: 数据库主键 UUID
//   - InstanceID: 流程实例唯一标识（用于外部引用）
//   - BusinessKey: 业务键（如工单号），用于关联业务实体
//   - ProcessDefinitionKey: 流程定义键（如 incident_workflow）
//   - ProcessDefinitionID: 流程定义版本ID
//   - Status: 实例状态（pending/running/completed/terminated/suspended）
//   - CurrentActivityID: 当前活动节点ID
//   - CurrentActivityName: 当前活动节点名称
//   - Variables: 流程变量（JSON对象）
//   - StartTime: 开始时间
//   - EndTime: 结束时间（完成后填充）
//   - SuspendedTime: 挂起时间（暂停时填充）
//   - SuspendedReason: 挂起原因
//   - TenantID: 租户ID（多租户隔离）
//   - Version: 实例修订号，流程定义版本见 ProcessDefinitionVersion
//   - Initiator: 发起人用户名
//   - ParentProcessInstanceID: 父流程实例ID（用于子流程）
//   - RootProcessInstanceID: 根流程实例ID（用于嵌套子流程追溯）
type BPMNProcessInstanceResponse struct {
	ID                   string `json:"id"`
	InstanceID           string `json:"instanceId"`
	BusinessKey          string `json:"businessKey"`
	ProcessDefinitionKey string `json:"processDefinitionKey"`
	// 定义版本和名称按实例绑定 ID 批量回填，缺失时留空。
	ProcessDefinitionVersion string                 `json:"processDefinitionVersion,omitempty"`
	ProcessDefinitionName    string                 `json:"processDefinitionName,omitempty"`
	ProcessDefinitionID      int                    `json:"processDefinitionId"`
	Status                   string                 `json:"status"`
	CurrentActivityID        string                 `json:"currentActivityId"`
	CurrentActivityName      string                 `json:"currentActivityName"`
	Variables                map[string]interface{} `json:"variables"`
	StartTime                time.Time              `json:"startTime"`
	EndTime                  *time.Time             `json:"endTime,omitempty"`
	SuspendedTime            *time.Time             `json:"suspendedTime,omitempty"`
	SuspendedReason          string                 `json:"suspendedReason"`
	TenantID                 int                    `json:"tenantId"`
	Version                  int                    `json:"version"`
	Initiator                string                 `json:"initiator"`
	ParentProcessInstanceID  string                 `json:"parentProcessInstanceId"`
	RootProcessInstanceID    string                 `json:"rootProcessInstanceId"`
	CreatedAt                time.Time              `json:"createdAt"`
	UpdatedAt                time.Time              `json:"updatedAt"`
}

// BPMNProcessInstanceListResponse 流程实例列表响应
type BPMNProcessInstanceListResponse struct {
	Items      []*BPMNProcessInstanceResponse `json:"items"`
	Total      int64                          `json:"total"`
	Page       int                            `json:"page"`
	PageSize   int                            `json:"pageSize"`
	TotalPages int                            `json:"totalPages"`
}

// ToBPMNProcessInstanceResponse 将 ent.ProcessInstance 转换为 BPMNProcessInstanceResponse
func ToBPMNProcessInstanceResponse(p *ent.ProcessInstance) *BPMNProcessInstanceResponse {
	if p == nil {
		return nil
	}
	return &BPMNProcessInstanceResponse{
		ID:                      fmt.Sprintf("%d", p.ID),
		InstanceID:              p.ProcessInstanceID,
		BusinessKey:             p.BusinessKey,
		ProcessDefinitionKey:    p.ProcessDefinitionKey,
		ProcessDefinitionID:     p.ProcessDefinitionID,
		Status:                  p.Status,
		CurrentActivityID:       p.CurrentActivityID,
		CurrentActivityName:     p.CurrentActivityName,
		Variables:               filterEngineControlVariables(p.Variables),
		StartTime:               p.StartTime,
		EndTime:                 timeToPtr(p.EndTime),
		SuspendedTime:           timeToPtr(p.SuspendedTime),
		SuspendedReason:         p.SuspendedReason,
		TenantID:                p.TenantID,
		Version:                 p.Version,
		Initiator:               p.Initiator,
		ParentProcessInstanceID: p.ParentProcessInstanceID,
		RootProcessInstanceID:   p.RootProcessInstanceID,
		CreatedAt:               p.CreatedAt,
		UpdatedAt:               p.UpdatedAt,
	}
}

// filterEngineControlVariables 去掉引擎控制命名空间（_ 前缀，如 _done_/_commandId）。
// 这些键是引擎推进的内部状态，不属于对外契约；库里保留，响应里剔除。
func filterEngineControlVariables(vars map[string]interface{}) map[string]interface{} {
	if vars == nil {
		return nil
	}
	clean := make(map[string]interface{}, len(vars))
	for key, value := range vars {
		if strings.HasPrefix(key, "_") {
			continue
		}
		clean[key] = value
	}
	return clean
}

// ToBPMNProcessInstanceListResponse 批量转换
func ToBPMNProcessInstanceListResponse(instances []*ent.ProcessInstance) []*BPMNProcessInstanceResponse {
	if instances == nil {
		return nil
	}
	result := make([]*BPMNProcessInstanceResponse, 0, len(instances))
	for _, p := range instances {
		result = append(result, ToBPMNProcessInstanceResponse(p))
	}
	return result
}
