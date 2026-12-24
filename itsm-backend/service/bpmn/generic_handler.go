package bpmn

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	domainServiceRequest "itsm-backend/domain/servicerequest"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/servicerequest"

	"go.uber.org/zap"
)

// GenericServiceTaskHandler 通用服务任务处理器。
//
// 契约（QA-0413）：generic_task 不再「读 operation、恒成功、透传输入」。
// 每个 action 必须显式注册到 genericTaskActions，并绑定一个具备真实业务
// 副作用、参数校验与可验证结果的执行器：
//   - 缺少 action：拒绝执行；
//   - 未注册 action：显式拒绝（不得静默成功或伪造副作用）；
//   - 已注册 action：先 Validate 参数类型，再委派真实执行器；
//   - 执行成功时只返回结构化输出变量，不再把全部输入变量原样回灌。
type GenericServiceTaskHandler struct {
	HandlerBase
	client *ent.Client
	logger *zap.SugaredLogger
}

// GenericTaskActionCompleteService 是 generic_task 当前唯一真实实现的纵向切片：
// 把服务请求推进到 delivered，并回传可验证的流程输出变量。
const GenericTaskActionCompleteService = "complete_service"

type genericTaskActionSpec struct {
	validate func(config map[string]interface{}) error
	execute  func(h *GenericServiceTaskHandler, ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error)
}

// genericTaskActions 是 generic_task 的动作白名单与真实执行器注册表。
// 新增 action 必须同时提供参数校验与真实业务执行器，并补测试；
// 未在此注册的动作一律显式失败，禁止回落到「假成功」。
var genericTaskActions = map[string]genericTaskActionSpec{
	GenericTaskActionCompleteService: {
		validate: validateCompleteServiceVars,
		execute:  (*GenericServiceTaskHandler).completeService,
	},
}

// SupportedGenericTaskActions 返回当前 generic_task 已真实实现的动作（排序后），
// 供运行期报错信息与部署期 lint 共用，避免两份清单漂移。
func SupportedGenericTaskActions() []string {
	actions := make([]string, 0, len(genericTaskActions))
	for name := range genericTaskActions {
		actions = append(actions, name)
	}
	sort.Strings(actions)
	return actions
}

// IsGenericTaskActionImplemented 报告 action 是否已在 generic_task 注册表中
// 绑定真实执行器。供部署期 lint 与调用方共享唯一事实源。
func IsGenericTaskActionImplemented(action string) bool {
	_, ok := genericTaskActions[strings.TrimSpace(action)]
	return ok
}

// NewGenericServiceTaskHandler 创建通用处理器
func NewGenericServiceTaskHandler(client *ent.Client, logger *zap.SugaredLogger) *GenericServiceTaskHandler {
	return &GenericServiceTaskHandler{
		client: client,
		logger: logger,
	}
}

func (h *GenericServiceTaskHandler) GetTaskType() string {
	return "generic_task"
}

func (h *GenericServiceTaskHandler) GetHandlerID() string {
	return "generic_service_handler"
}

func genericTaskMissingActionError() error {
	return fmt.Errorf(
		"服务任务缺少 action 配置（handler=generic_task）：当前已实现动作 [%s]，拒绝执行",
		strings.Join(SupportedGenericTaskActions(), ", "),
	)
}

func genericTaskUnsupportedActionError(action string) error {
	return fmt.Errorf(
		"generic_task 动作 %q 尚未实现（当前已实现动作 [%s]），拒绝以透传输入伪装执行成功",
		action, strings.Join(SupportedGenericTaskActions(), ", "),
	)
}

// parseGenericIntVar 严格解析整型流程变量：拒绝非整数、非正数与非法类型，
// 避免 GetIntFromVars 把字符串/小数静默折算成 0 后落到错误对象上。
func parseGenericIntVar(variables map[string]interface{}, key string) (int, bool, error) {
	value, ok := variables[key]
	if !ok || value == nil {
		return 0, false, nil
	}
	switch v := value.(type) {
	case int:
		return v, true, nil
	case int64:
		return int(v), true, nil
	case float64:
		if math.Trunc(v) != v {
			return 0, true, fmt.Errorf("%s 必须为整数，实际为 %v", key, v)
		}
		return int(v), true, nil
	default:
		return 0, true, fmt.Errorf("%s 必须为整型，实际类型为 %T", key, value)
	}
}

// validateCompleteServiceVars 做静态参数校验（不依赖 DB 与租户上下文），
// 可在部署/配置阶段被 Validate 调用。request_id 为可选：BPMN 节点配置通常
// 不写死 ID，而由流程变量在运行时注入。
func validateCompleteServiceVars(config map[string]interface{}) error {
	if err := validateCompletionNote(config); err != nil {
		return err
	}
	id, present, err := parseGenericIntVar(config, "request_id")
	if err != nil {
		return err
	}
	if present && id <= 0 {
		return fmt.Errorf("request_id 必须为正整数")
	}
	return nil
}

func validateCompletionNote(config map[string]interface{}) error {
	value, ok := config["completion_note"]
	if !ok || value == nil {
		return nil
	}
	if _, ok := value.(string); !ok {
		return fmt.Errorf("completion_note 必须为字符串，实际类型为 %T", value)
	}
	return nil
}

// Execute 执行通用服务任务
func (h *GenericServiceTaskHandler) Execute(ctx context.Context, task *ent.ProcessTask, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	action := strings.TrimSpace(GetStringFromVars(variables, "action"))
	if action == "" {
		return nil, genericTaskMissingActionError()
	}
	spec, ok := genericTaskActions[action]
	if !ok {
		return nil, genericTaskUnsupportedActionError(action)
	}
	if spec.validate != nil {
		if err := spec.validate(variables); err != nil {
			return nil, fmt.Errorf("generic_task 动作 %s 参数校验失败: %w", action, err)
		}
	}
	if spec.execute == nil {
		return nil, fmt.Errorf("generic_task 动作 %q 未绑定真实执行器，拒绝执行", action)
	}
	result, err := spec.execute(h, ctx, variables)
	if err != nil {
		return nil, err
	}
	if result == nil || !result.Success {
		return nil, fmt.Errorf("generic_task 动作 %q 未返回成功执行结果，拒绝推进流程", action)
	}
	return result, nil
}

// Validate 验证配置：action 必须在白名单内，参数类型必须合法。
func (h *GenericServiceTaskHandler) Validate(ctx context.Context, config map[string]interface{}) error {
	_ = ctx
	action := strings.TrimSpace(GetStringFromVars(config, "action"))
	if action == "" {
		return genericTaskMissingActionError()
	}
	spec, ok := genericTaskActions[action]
	if !ok {
		return genericTaskUnsupportedActionError(action)
	}
	if spec.validate != nil {
		return spec.validate(config)
	}
	return nil
}

// completeService 是 complete_service 的真实执行器：复用服务请求域的
// 租户隔离查询与终态守卫更新（writableSRUpdateFor），把服务请求推进到
// delivered 并落库 completed_at/completion_note，同时返回结构化流程输出。
//
// 幂等语义：崩溃恢复重放时，若 SR 已是 delivered 且 completed_at 非空，
// 返回幂等成功且不再改写版本/完成时间/备注；若 delivered 却缺 completed_at，
// 属不一致数据，失败关闭；cancelled/rejected 终态一律拒绝复活。
func (h *GenericServiceTaskHandler) completeService(ctx context.Context, variables map[string]interface{}) (*dto.ServiceTaskResult, error) {
	tenantID, err := ResolveTenantID(ctx, variables)
	if err != nil {
		return nil, fmt.Errorf("完成服务请求失败: %w", err)
	}

	requestID, present, err := parseGenericIntVar(variables, "request_id")
	if err != nil {
		return nil, fmt.Errorf("完成服务请求失败: %w", err)
	}
	if !present || requestID <= 0 {
		return nil, fmt.Errorf("完成服务请求失败: 缺少或无效的 request_id")
	}

	note, _ := variables["completion_note"].(string)

	sr, err := h.client.ServiceRequest.Query().
		Where(
			servicerequest.ID(requestID),
			servicerequest.TenantID(tenantID),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("服务请求不存在或不属于当前租户: %d (tenant=%d)", requestID, tenantID)
	}

	switch sr.Status {
	case domainServiceRequest.StatusDelivered:
		if sr.CompletedAt.IsZero() {
			return nil, fmt.Errorf(
				"完成服务请求失败: 服务请求 %d 状态为 delivered 但缺少 completed_at，数据不一致，拒绝幂等确认",
				requestID,
			)
		}
		h.logger.Infow("ServiceRequest complete_service replay is idempotent",
			"request_id", requestID, "tenant_id", tenantID)
		return genericCompleteServiceResult(requestID, true), nil
	case domainServiceRequest.StatusRejected, domainServiceRequest.StatusCancelled:
		return nil, fmt.Errorf(
			"完成服务请求失败: 服务请求 %d 已处于终态(%s)，BPMN 服务任务不得改写已结束的申请",
			requestID, sr.Status,
		)
	}

	if _, err := writableSRUpdateFor(h.client, requestID, tenantID).
		SetStatus(domainServiceRequest.StatusDelivered).
		SetCompletedAt(time.Now()).
		SetCompletionNote(note).
		Save(ctx); err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf(
				"完成服务请求失败: 服务请求 %d 已处于终态(rejected/delivered/cancelled)，BPMN 服务任务不得改写已结束的申请",
				requestID,
			)
		}
		return nil, fmt.Errorf("完成服务请求失败: %w", err)
	}

	h.logger.Infow("ServiceRequest completed via generic_task complete_service",
		"request_id", requestID, "note", note, "tenant_id", tenantID)

	return genericCompleteServiceResult(requestID, false), nil
}

func genericCompleteServiceResult(requestID int, idempotent bool) *dto.ServiceTaskResult {
	return &dto.ServiceTaskResult{
		Success: true,
		Message: fmt.Sprintf("服务请求 %d 已完成", requestID),
		OutputVars: map[string]interface{}{
			"service_request_id":         requestID,
			"service_request_status":     domainServiceRequest.StatusDelivered,
			"service_request_completed":  true,
			"service_request_idempotent": idempotent,
		},
	}
}

// 确保 GenericServiceTaskHandler 实现了 ServiceTaskHandlerInterface
var _ ServiceTaskHandlerInterface = (*GenericServiceTaskHandler)(nil)
