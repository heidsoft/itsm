package service

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"
	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/group"
	"itsm-backend/ent/processdefinition"
	"itsm-backend/ent/processdeployment"
	"itsm-backend/ent/processinstance"
	entrole "itsm-backend/ent/role"
	"itsm-backend/ent/schema"
	"itsm-backend/ent/user"
	"itsm-backend/internal/bpmncontracts"
	"itsm-backend/service/bpmn"
)

// ---------------------------------------------------------------------------
// bpmn_process_definition_service.go — 流程定义 CRUD 与发布
//
// 职责：流程定义的创建、版本管理、查询、更新、发布、删除、激活/停用。
// 包含发布前的 BPMN lint 校验和候选策略校验。
//
// 社区贡献者只需理解此文件即可掌握流程定义的生命周期。
// ---------------------------------------------------------------------------

// Request DTOs

// CreateProcessDefinitionRequest 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type CreateProcessDefinitionRequest = dto.CreateProcessDefinitionRequest

// UpdateProcessDefinitionRequest 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type UpdateProcessDefinitionRequest = dto.UpdateProcessDefinitionRequest

// ListProcessDefinitionsRequest 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type ListProcessDefinitionsRequest = dto.ListProcessDefinitionsRequest

// Service struct

type bpmnProcessDefinitionService struct {
	client *ent.Client
	logger *zap.SugaredLogger
	// timerStore 可选：发布/停用流程定义时同步 start timer 时间表。
	// 为 nil 时行为与历史版本一致（不注册定时启动）。
	timerStore TimerStore
}

// SetTimerStore 注入 TimerStore（由 CustomProcessEngine.SetTimerServices 传播）。
func (s *bpmnProcessDefinitionService) SetTimerStore(store TimerStore) {
	s.timerStore = store
}

// designerApproval 在持久化前校验引用。自动审批不属于设计器的可编辑字段。
func designerApproval(ctx context.Context, client *ent.Client, tenantID int, input *dto.DesignerApprovalConfig, prior *schema.ApprovalConfig) (*schema.ApprovalConfig, error) {
	if input == nil {
		return nil, nil
	}
	if tenantID <= 0 {
		return nil, common.NewForbiddenError("缺少流程租户")
	}
	if len(input.Approvers) > 0 {
		count, err := client.User.Query().Where(user.TenantIDEQ(tenantID), user.ActiveEQ(true), user.DeletedAtIsNil(), user.IDIn(input.Approvers...)).Count(ctx)
		if err != nil {
			return nil, fmt.Errorf("审批人校验失败: %w", err)
		}
		if count != len(input.Approvers) {
			return nil, common.NewValidationError("请选择当前租户内有效且不重复的审批人", nil)
		}
	}
	var cfg schema.ApprovalConfig
	if prior != nil {
		cfg = *prior
	}
	cfg.RequireApproval = input.RequireApproval
	cfg.ApprovalType = input.ApprovalType
	cfg.Approvers = input.Approvers
	return &cfg, nil
}

// CRUD

func (s *bpmnProcessDefinitionService) CreateProcessDefinition(ctx context.Context, req *CreateProcessDefinitionRequest) (*ent.ProcessDefinition, error) {
	if req.Publish {
		if err := validateActivatableBPMNXML(req.BPMNXML); err != nil {
			// BPMN XML 不合法是「调用方输入问题」，不是服务端故障。
			// 返回带 400 语义的 AppError，让 common.RespondError 分流成 4000 而不是兜底 500。
			return nil, common.NewValidationError("BPMN XML 校验失败", err)
		}
	} else if _, err := NewBPMNParser().ParseXML([]byte(req.BPMNXML)); err != nil {
		return nil, common.NewValidationError("BPMN XML 校验失败", err)
	}
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("开始流程定义事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	approval, err := designerApproval(ctx, client, req.TenantID, req.ApprovalConfig, nil)
	if err != nil {
		return nil, err
	}

	var deployment *ent.ProcessDeployment
	existingDeployments, err := client.ProcessDeployment.Query().
		Where(processdeployment.TenantID(req.TenantID)).
		Order(ent.Desc("created_at")).
		Limit(1).
		All(ctx)

	if err == nil && len(existingDeployments) > 0 {
		deployment = existingDeployments[0]
	} else {
		deployment, err = client.ProcessDeployment.Create().
			SetDeploymentID(fmt.Sprintf("deploy-%d", time.Now().UnixNano())).
			SetDeploymentName(req.Name + "-deployment").
			SetDeploymentSource("api").
			SetTenantID(req.TenantID).
			Save(ctx)
		if err != nil {
			return nil, fmt.Errorf("创建部署记录失败: %w", err)
		}
	}

	nextVersion := s.getNextVersionWithClient(ctx, client, req.Key, req.TenantID)

	existing, err := client.ProcessDefinition.Query().
		Where(processdefinition.Key(req.Key)).
		Where(processdefinition.IsLatest(true)).
		Where(processdefinition.TenantID(req.TenantID)).
		First(ctx)

	if err == nil && existing != nil {
		_, err = client.ProcessDefinition.UpdateOne(existing).
			SetIsLatest(false).
			Save(ctx)
		if err != nil {
			return nil, fmt.Errorf("更新旧版本失败: %w", err)
		}
	}

	definition, err := client.ProcessDefinition.Create().
		SetKey(req.Key).
		SetName(req.Name).
		SetDescription(req.Description).
		SetCategory(req.Category).
		SetBpmnXML([]byte(req.BPMNXML)).
		SetProcessVariables(req.ProcessVariables).
		SetApprovalConfig(approval).
		SetSLAConfig(req.SLAConfig).
		SetVersion(nextVersion).
		SetIsActive(req.Publish).
		SetIsLatest(true).
		SetTenantID(req.TenantID).
		SetDeploymentID(deployment.ID).
		SetDeploymentName(deployment.DeploymentName).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("创建流程定义失败: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交流程定义事务失败: %w", err)
	}
	return definition, nil
}

func (s *bpmnProcessDefinitionService) GetProcessDefinition(ctx context.Context, key string, version string) (*ent.ProcessDefinition, error) {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	definition, err := s.client.ProcessDefinition.Query().
		Where(
			processdefinition.Key(key),
			processdefinition.Version(version),
			processdefinition.TenantID(tenantID),
		).
		First(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取流程定义失败: %w", err)
	}

	return definition, nil
}

func (s *bpmnProcessDefinitionService) GetProcessDefinitionByID(ctx context.Context, id int) (*ent.ProcessDefinition, error) {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	definition, err := s.client.ProcessDefinition.Query().
		Where(processdefinition.ID(id), processdefinition.TenantID(tenantID)).
		First(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取流程定义失败: %w", err)
	}

	return definition, nil
}

// GetDefinitionSummaries 仅投影实例展示字段，包含已停用的历史版本。
func (s *bpmnProcessDefinitionService) GetDefinitionSummaries(ctx context.Context, ids []int) ([]*ent.ProcessDefinition, error) {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	defs, err := s.client.ProcessDefinition.Query().
		Where(processdefinition.TenantID(tenantID), processdefinition.IDIn(ids...)).
		Select(processdefinition.FieldID, processdefinition.FieldKey, processdefinition.FieldName, processdefinition.FieldVersion).
		All(ctx)
	if err != nil && s.logger != nil {
		s.logger.Warnw("failed to read bound process definitions", "tenantID", tenantID, "error", err)
	}
	return defs, err
}

func (s *bpmnProcessDefinitionService) GetLatestProcessDefinition(ctx context.Context, key string) (*ent.ProcessDefinition, error) {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	definition, err := s.client.ProcessDefinition.Query().
		Where(
			processdefinition.Key(key),
			processdefinition.IsLatest(true),
			processdefinition.TenantID(tenantID),
		).
		First(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取最新流程定义失败: %w", err)
	}

	return definition, nil
}

func (s *bpmnProcessDefinitionService) UpdateProcessDefinition(ctx context.Context, key string, version string, req *UpdateProcessDefinitionRequest) (*ent.ProcessDefinition, error) {
	definition, err := s.GetProcessDefinition(ctx, key, version)
	if err != nil {
		return nil, err
	}

	// P1-10：已发布/已有实例的定义内容不可变。必须先于激活 lint 判定——
	// 「换图」请求要拿到明确 409（去建新版本），而不是被 lint 语义掩盖。
	if err := rejectImmutableXMLChange(ctx, s.client.ProcessInstance, definition, req.BPMNXML); err != nil {
		return nil, err
	}

	willBeActive := definition.IsActive
	if req.IsActive != nil {
		willBeActive = *req.IsActive
	}
	if willBeActive {
		bpmnXML := req.BPMNXML
		if bpmnXML == "" {
			bpmnXML = string(definition.BpmnXML)
		}
		if err := validateActivatableBPMNXML(bpmnXML); err != nil {
			return nil, err
		}
	}

	update := s.client.ProcessDefinition.UpdateOne(definition).Where(processdefinition.TenantID(definition.TenantID), processdefinition.UpdatedAtEQ(definition.UpdatedAt))

	if req.Name != "" {
		update.SetName(req.Name)
	}
	if req.Description != "" {
		update.SetDescription(req.Description)
	}
	if req.Category != "" {
		update.SetCategory(req.Category)
	}
	if req.BPMNXML != "" {
		update.SetBpmnXML([]byte(req.BPMNXML))
	}
	if req.ProcessVariables != nil {
		update.SetProcessVariables(req.ProcessVariables)
	}
	if req.ApprovalConfig != nil {
		approval, err := designerApproval(ctx, s.client, definition.TenantID, req.ApprovalConfig, definition.ApprovalConfig)
		if err != nil {
			return nil, err
		}
		update.SetApprovalConfig(approval)
	}
	if req.SLAConfig != nil {
		update.SetSLAConfig(req.SLAConfig)
	}
	if req.IsActive != nil {
		update.SetIsActive(*req.IsActive)
	}

	updated, err := update.Save(ctx)
	if ent.IsNotFound(err) {
		return nil, common.NewAppError(common.ErrCodeConflict, "流程定义已变更，请刷新后重试", http.StatusConflict, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("更新流程定义失败: %w", err)
	}

	return updated, nil
}

// PublishProcessDefinition atomically persists the draft contents and makes the
// selected immutable version the sole active/latest version for the key.
func (s *bpmnProcessDefinitionService) PublishProcessDefinition(ctx context.Context, key string, version string, req *UpdateProcessDefinitionRequest) (*ent.ProcessDefinition, error) {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.BPMNXML) == "" {
		return nil, common.NewValidationError("发布流程必须包含 BPMN XML", nil)
	}
	if err := validateActivatableBPMNXML(req.BPMNXML); err != nil {
		return nil, err
	}
	if err := validateCandidateDefinition(req.CandidateDefinition); err != nil {
		// 候选策略校验失败是调用方输入问题：400 语义，且具体缺失项必须进
		// 响应文案（classifyError 只回显最外层 AppError.Message）。
		return nil, common.NewValidationError(fmt.Sprintf("候选流程策略校验失败: %v", err), nil)
	}
	// 空审批组引用必须在开事务前阻断：被引用组零成员时流程照常发布、任务照常
	// 创建，但 ExpandGroupsToUsers 恒返回空 → 永远无人可批且无报错。
	if err := validatePublishApprovalReadiness(ctx, s.client, tenantID, req.BPMNXML); err != nil {
		return nil, err
	}
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("开始发布事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	definition, err := tx.ProcessDefinition.Query().Where(
		processdefinition.Key(key), processdefinition.Version(version), processdefinition.TenantID(tenantID),
	).Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取待发布流程定义失败: %w", err)
	}
	// P1-10：已发布行重发布只允许幂等保存（XML 一致）；换图必须创建新版本。
	// 必须在停用旧版本之前拦截——拒绝时零写入（defer rollback 兜底）。
	if err := rejectImmutableXMLChange(ctx, tx.ProcessInstance, definition, req.BPMNXML); err != nil {
		return nil, err
	}
	if _, err = tx.ProcessDefinition.Update().Where(
		processdefinition.Key(key), processdefinition.TenantID(tenantID),
	).SetIsActive(false).SetIsLatest(false).Save(ctx); err != nil {
		return nil, fmt.Errorf("停用旧流程版本失败: %w", err)
	}
	update := tx.ProcessDefinition.UpdateOne(definition).
		SetBpmnXML([]byte(req.BPMNXML)).SetIsActive(true).SetIsLatest(true).SetDeployedAt(time.Now())
	if req.Name != "" {
		update.SetName(req.Name)
	}
	if req.Description != "" {
		update.SetDescription(req.Description)
	}
	if req.Category != "" {
		update.SetCategory(req.Category)
	}
	if req.ProcessVariables != nil {
		update.SetProcessVariables(req.ProcessVariables)
	}
	// 发布语义 = 整体替换草稿内容：配置字段随发布落库。
	if req.ApprovalConfig != nil {
		approval, err := designerApproval(ctx, tx.Client(), definition.TenantID, req.ApprovalConfig, definition.ApprovalConfig)
		if err != nil {
			return nil, err
		}
		update.SetApprovalConfig(approval)
	}
	if req.SLAConfig != nil {
		update.SetSLAConfig(req.SLAConfig)
	}
	published, err := update.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("保存发布版本失败: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交发布事务失败: %w", err)
	}

	// 发布即激活时间表——同步 Timer Start Event（cron/cycle 按租户时区）。
	// 时间表同步在事务提交后执行（定时器只需 process_key + tenant，不依赖版本行）。
	// 失败仅告警不阻断：定义已发布，重新发布即可重建时间表；不告警则问题不可见。
	if _, err := SyncStartTimers(ctx, s.client, s.timerStore, []byte(req.BPMNXML), key, tenantID); err != nil {
		s.logger.Warnw("failed to sync timer-start schedule on publish",
			"error", err, "process_key", key, "tenant_id", tenantID)
	}

	return published, nil
}

// DeleteProcessDefinition 物理删除一个流程定义版本。
//
// process_instances.process_definition_id 是指向本行的必填外键，因此有历史实例的版本
// 不能物理删除（删除会把实例历史变成悬空引用）。这里按活跃/历史分别返回 conflict，
// 而不是让数据库约束错误兜底成 500/5001。
func (s *bpmnProcessDefinitionService) DeleteProcessDefinition(ctx context.Context, key string, version string) error {
	definition, err := s.GetProcessDefinition(ctx, key, version)
	if err != nil {
		return err
	}
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return err
	}

	liveCount, err := s.client.ProcessInstance.Query().
		Where(
			processinstance.ProcessDefinitionID(definition.ID),
			processinstance.TenantID(tenantID),
			processinstance.StatusIn("running", "suspended"),
		).
		Count(ctx)
	if err != nil {
		return fmt.Errorf("检查流程实例失败: %w", err)
	}
	if liveCount > 0 {
		return common.NewAppError(
			common.ErrCodeConflict,
			fmt.Sprintf("该流程定义还有 %d 个活跃实例（running/suspended），请先终止或完成后再删除", liveCount),
			http.StatusConflict, nil,
		)
	}

	historicalCount, err := s.client.ProcessInstance.Query().
		Where(
			processinstance.ProcessDefinitionID(definition.ID),
			processinstance.TenantID(tenantID),
		).
		Count(ctx)
	if err != nil {
		return fmt.Errorf("检查流程实例失败: %w", err)
	}
	if historicalCount > 0 {
		return common.NewAppError(
			common.ErrCodeConflict,
			fmt.Sprintf("该流程定义有 %d 个历史实例，删除会破坏流程实例历史，请改用停用或发布新版本", historicalCount),
			http.StatusConflict, nil,
		)
	}

	return s.client.ProcessDefinition.DeleteOne(definition).Exec(ctx)
}

func (s *bpmnProcessDefinitionService) ListProcessDefinitions(ctx context.Context, req *ListProcessDefinitionsRequest) ([]*ent.ProcessDefinition, int, error) {
	ctxTenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, 0, err
	}
	tenantID := ctxTenantID
	if req.TenantID > 0 && req.TenantID != ctxTenantID {
		return nil, 0, fmt.Errorf("请求租户 %d 与上下文租户 %d 不一致，已拒绝", req.TenantID, ctxTenantID)
	}

	query := s.client.ProcessDefinition.Query().
		Where(processdefinition.TenantID(tenantID))

	if req.Key != "" {
		query = query.Where(processdefinition.Key(req.Key))
	}
	if req.Category != "" {
		query = query.Where(processdefinition.Category(req.Category))
	}
	if req.IsActive != nil {
		query = query.Where(processdefinition.IsActive(*req.IsActive))
	}

	total, err := query.Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("获取流程定义总数失败: %w", err)
	}

	// 分页归一化是 SQL 上界的唯一入口：service 直调方可能不设分页（0 会
	// 跳过整个 LIMIT 分支=全量拉取）或传超大页长。缺省 1/20，超上限夹紧。
	req.Page, req.PageSize = common.ValidatePagination(req.Page, req.PageSize)
	offset := (req.Page - 1) * req.PageSize
	query = query.Offset(offset).Limit(req.PageSize)

	definitions, err := query.Order(ent.Desc(processdefinition.FieldCreatedAt), ent.Desc(processdefinition.FieldID)).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("获取流程定义列表失败: %w", err)
	}

	return definitions, total, nil
}

func (s *bpmnProcessDefinitionService) SetProcessDefinitionActive(ctx context.Context, key string, version string, active bool) error {
	definition, err := s.GetProcessDefinition(ctx, key, version)
	if err != nil {
		return err
	}
	if active {
		if err := validateActivatableBPMNXML(string(definition.BpmnXML)); err != nil {
			return err
		}
		tenantID, err := requireBPMNTenantContext(ctx)
		if err != nil {
			return err
		}
		// 与发布共用同一守卫：停用后重新激活同样不能放过空审批组引用。
		if err := validatePublishApprovalReadiness(ctx, s.client, tenantID, string(definition.BpmnXML)); err != nil {
			return err
		}
	}

	_, err = s.client.ProcessDefinition.UpdateOne(definition).
		SetIsActive(active).
		Save(ctx)
	if err != nil {
		return err
	}

	// 停用流程必须同时下线其 start timer 时间表，否则定时器照常触发，
	// 而 StartProcess 查不到 active+latest 定义 → 报错 → 重试风暴。
	if !active {
		tenantID, ctxErr := requireBPMNTenantContext(ctx)
		if ctxErr == nil {
			if cancelled, cErr := CancelStartTimers(ctx, s.client, key, tenantID); cErr != nil {
				s.logger.Warnw("failed to cancel timer-start schedule on deactivate",
					"error", cErr, "process_key", key, "tenant_id", tenantID)
			} else if cancelled > 0 {
				s.logger.Infow("cancelled timer-start schedule on deactivate",
					"process_key", key, "tenant_id", tenantID, "cancelled", cancelled)
			}
		}
	}

	return nil
}

// Version helpers

// getNextVersion 获取下一个版本号（major.minor.0）。约定与部署服务一致：递增 minor、patch 归零、minor 不封顶。
// 旧实现用 Order(Desc("version")) 对字符串版本号做字典序排序，多位数版本（如 1.10.0 vs 1.9.0）会被误判大小；
// 此处改为在 Go 侧解析取最大 minor 后递增，避免字典序陷阱。
//
//lint:ignore U1000 Deprecated: see function comment
func (s *bpmnProcessDefinitionService) getNextVersion(ctx context.Context, key string, tenantID int) string {
	return s.getNextVersionWithClient(ctx, s.client, key, tenantID)
}

// getNextVersionWithClient 读取同 key 全部版本后交给 nextProcessVersion 生成下一个
// 版本号。生成规则只在 nextProcessVersion 一处，版本管理接口（CreateVersion）复用
// 同一函数，避免两套生成器把 "1.1.0" 与 "2" 混存进同一个 key。
func (s *bpmnProcessDefinitionService) getNextVersionWithClient(ctx context.Context, client *ent.Client, key string, tenantID int) string {
	defs, err := client.ProcessDefinition.Query().
		Where(processdefinition.Key(key)).
		Where(processdefinition.TenantID(tenantID)).
		All(ctx)
	if err != nil {
		return "1.0.0"
	}
	return nextProcessVersion(defs)
}

// parseSemver 解析 "major.minor.patch" / "major" / "major.minor" 为三段整数。
func parseSemver(v string) (int, int, int) {
	var maj, min, pat int
	parts := strings.Split(v, ".")
	if len(parts) > 0 {
		fmt.Sscanf(strings.TrimSpace(parts[0]), "%d", &maj)
	}
	if len(parts) > 1 {
		fmt.Sscanf(strings.TrimSpace(parts[1]), "%d", &min)
	}
	if len(parts) > 2 {
		fmt.Sscanf(strings.TrimSpace(parts[2]), "%d", &pat)
	}
	return maj, min, pat
}

// Validation helpers

func validateActivatableBPMNXML(bpmnXML string) error {
	lint := NewBPMNLintService()
	lint.publishing = true
	result, err := lint.LintBPMNXML([]byte(bpmnXML))
	if err != nil {
		// lint 失败通常是 XML 解析错误（调用方输入问题）。本函数的调用面
		// （Update/Publish/SetActive）直接把返回值交给 RespondError，必须带
		// 400 类型，否则会兜底成 5001；解析原因进 Message 供用户定位。
		return common.NewValidationError(fmt.Sprintf("BPMN 发布校验失败: %v", err), nil)
	}
	if !result.HasErrors {
		return nil
	}

	messages := make([]string, 0, result.ErrorCount)
	for _, issue := range result.Issues {
		if issue.Severity != "error" {
			continue
		}
		if issue.ElementID != "" {
			messages = append(messages, fmt.Sprintf("[%s] %s", issue.ElementID, issue.Message))
			continue
		}
		messages = append(messages, issue.Message)
	}
	if len(messages) == 0 {
		return common.NewValidationError("BPMN 发布校验失败", nil)
	}
	// 具体问题必须进 Message：classifyError 只回显最外层 AppError.Message，
	// 放进 Err 会让用户只看到「校验失败」而不知道改哪里。
	return common.NewValidationError(fmt.Sprintf("BPMN 发布校验失败: %s", strings.Join(messages, "；")), nil)
}

// ---------------------------------------------------------------------------
// 发布期审批人就绪守卫
//
// 组名是审批人解析键而非展示名：BPMN userTask 的 candidateGroups 在流程实例化时
// 落库到 process_task.candidate_groups，运行时由 service/bpmn.GroupResolver 的
// ExpandGroupsToUsers 按组名精确展开。组存在但零成员（成员可被单独移除，不触发
// 组级改名/删除守卫）或成员全被禁用（active=false）时展开结果为空，流程照常发布、
// 任务照常创建，却永远无人可批。
//
// 这里做与运行时逐条对齐的反向诊断：待发布 XML 里每个显式声明候选组的 userTask，
// 是否至少能解析出一个审批人。判定口径见 approversForGroupName 的注释；不另立
// 一套「谁算审批人」的规则，否则会误拦可审批流程或漏放空审批人流程。
// ---------------------------------------------------------------------------

// approvalReadinessIssue 描述一个解析不到审批人的候选组引用。
type approvalReadinessIssue struct {
	NodeID    string
	GroupName string
	Reason    string
}

// splitApprovalCSVTokens 按运行时 GroupResolver.splitCSV 的口径分割 CSV：
// 逗号分隔 + 逐项 TrimSpace + 丢弃空项。
func splitApprovalCSVTokens(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// approversForGroupName 判断 groupName 在本租户内能否解析出审批人，并给出不可解析的原因。
//
// 与运行时 ExpandGroupsToUsers 严格对齐：
//   - 组存在 → 只取运行时同一判据 bpmn.ActiveGroupMembers 过滤后的活跃成员（即使为空
//     也**不**回退角色，运行时 found[name]=true 会直接跳过角色分支）；成员全被禁用
//     与零成员分别给出原因，便于管理员定位；
//   - 组不存在 → 尝试同名 role.code 回退，活跃用户口径复刻 resolveRoleUsers：
//     user.ActiveEQ(true) ∧ (M2M HasRolesWith ∪ 主角色枚举 RoleEQ)。
//
// 严格限定 tenantID，避免他租户同名组/角色被误当作本租户的合格审批人。
func approversForGroupName(ctx context.Context, client *ent.Client, tenantID int, name string) (bool, string, error) {
	groups, err := client.Group.Query().
		Where(group.TenantID(tenantID), group.Name(name)).
		// 与运行时 ExpandGroupsToUsers 同口径：成员必须同租（QA-0381）。
		WithMembers(func(q *ent.UserQuery) { q.Where(user.TenantIDEQ(tenantID)) }).
		All(ctx)
	if err != nil {
		return false, "", fmt.Errorf("查询审批组 %s 失败: %w", name, err)
	}
	if len(groups) > 0 {
		for _, g := range groups {
			if len(bpmn.ActiveGroupMembers(g)) > 0 {
				return true, "", nil
			}
		}
		for _, g := range groups {
			if len(g.Edges.Members) > 0 {
				return false, "组存在但成员均被禁用（运行时不回退角色）", nil
			}
		}
		return false, "组存在但无成员（运行时不回退角色）", nil
	}

	roles, err := client.Role.Query().
		Where(entrole.TenantID(tenantID), entrole.Code(name)).
		All(ctx)
	if err != nil {
		return false, "", fmt.Errorf("查询回退角色 %s 失败: %w", name, err)
	}
	for _, r := range roles {
		users, err := client.User.Query().
			Where(
				user.TenantIDEQ(tenantID),
				user.ActiveEQ(true),
				user.Or(
					user.HasRolesWith(entrole.IDEQ(r.ID)),
					user.RoleEQ(user.Role(r.Code)),
				),
			).
			Select(user.FieldID).
			All(ctx)
		if err != nil {
			return false, "", fmt.Errorf("查询角色 %s 活跃用户失败: %w", name, err)
		}
		if len(users) > 0 {
			return true, "", nil
		}
	}
	return false, "组不存在，且无同名角色可回退或该角色无活跃用户", nil
}

// inspectPublishApprovalReadiness 反向诊断待发布 XML 的审批组就绪状态。
//
// 跳过三类节点（发布期无法静态判定或已有显式审批人，静态拦截会误伤）：
//  1. 显式 assignee 或 candidateUsers；
//  2. approvalLevel > 0（审批人运行时由 approval_plan 变量按层级解析）；
//  3. 未声明 candidateGroups（分配语义可能来自脚本/动态变量）。
//
// 失败关闭：XML 无法解析时返回 error，调用方必须拒绝发布，不能因解析失败而放行。
func inspectPublishApprovalReadiness(ctx context.Context, client *ent.Client, tenantID int, bpmnXML string) ([]approvalReadinessIssue, error) {
	if client == nil || tenantID <= 0 || strings.TrimSpace(bpmnXML) == "" {
		return nil, nil
	}
	var parsed bpmncontracts.BPMNDefinitions
	if err := xml.Unmarshal([]byte(bpmnXML), &parsed); err != nil {
		return nil, fmt.Errorf("审批人就绪校验无法解析 BPMN XML: %w", err)
	}

	var issues []approvalReadinessIssue
	seen := make(map[string]struct{})
	for _, proc := range parsed.Processes {
		if proc == nil {
			continue
		}
		for _, task := range proc.UserTasks {
			if task == nil {
				continue
			}
			if strings.TrimSpace(task.Assignee) != "" || strings.TrimSpace(task.CandidateUsers) != "" || task.ApprovalLevel > 0 {
				continue
			}
			for _, name := range splitApprovalCSVTokens(task.CandidateGroups) {
				hasApprover, reason, err := approversForGroupName(ctx, client, tenantID, name)
				if err != nil {
					return nil, err
				}
				if hasApprover {
					continue
				}
				key := task.ID + "\x00" + name
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
				issues = append(issues, approvalReadinessIssue{
					NodeID:    task.ID,
					GroupName: name,
					Reason:    reason,
				})
			}
		}
	}
	return issues, nil
}

// validatePublishApprovalReadiness 是发布/激活路径的统一守卫入口。
// 409 语义与同文件 DeleteProcessDefinition 的冲突口径一致；具体节点/组名/原因
// 进 AppError.Message，common.RespondError 会原样透传，用户侧可直接定位修复点。
func validatePublishApprovalReadiness(ctx context.Context, client *ent.Client, tenantID int, bpmnXML string) error {
	issues, err := inspectPublishApprovalReadiness(ctx, client, tenantID, bpmnXML)
	if err != nil {
		// 失败关闭：无法确认审批人是否为空时拒绝发布。
		return common.NewAppError(
			common.ErrCodeConflict,
			"发布前审批人就绪校验失败："+err.Error()+"；请修正流程定义后重试。",
			http.StatusConflict, nil,
		)
	}
	if len(issues) == 0 {
		return nil
	}
	parts := make([]string, 0, len(issues))
	for _, issue := range issues {
		parts = append(parts, fmt.Sprintf("节点 [%s] 候选组 [%s] 解析不到任何审批人（%s）", issue.NodeID, issue.GroupName, issue.Reason))
	}
	return common.NewAppError(
		common.ErrCodeConflict,
		fmt.Sprintf("发布前审批人就绪校验失败：%s。请为该组添加或启用成员，或改用有活跃成员的角色/组后再发布。", strings.Join(parts, "；")),
		http.StatusConflict, nil,
	)
}

// rejectImmutableXMLChange 拦截对「已发布或已被实例引用」的流程定义的原行 XML 替换。
//
// P1-10：运行中实例按 definition ID 加载图，原地换图会让进行中的实例在下一次
// 推进时读到新图（节点消失、审批路径改变）。锁定面有二：
//  1. 当前激活版本（StartProcess 只加载 active+latest，换图影响后续所有实例）；
//  2. 已被任意流程实例引用（含历史——实例按 ID 读图，换图破坏记录一致性）。
//
// 注意：schema 上 deployed_at 是 Default(time.Now)，行创建即非零，不能当
// 「首次发布」标记；IsActive 才是发布语义（发布=激活，StartProcess 也只认它）。
// 空 XML（不改内容）与完全相同的 XML（幂等保存/重发布）一律放行；既未激活也
// 无实例引用的行是惰性草稿，没有任何运行时读取方，允许原地编辑。
// instances 传 client 或 tx 的 ProcessInstance 访问器，保证发布路径在同事务内判定。
func rejectImmutableXMLChange(ctx context.Context, instances *ent.ProcessInstanceClient, definition *ent.ProcessDefinition, newXML string) error {
	if newXML == "" || newXML == string(definition.BpmnXML) {
		return nil
	}
	locked := definition.IsActive
	if !locked {
		exist, err := instances.Query().
			Where(processinstance.ProcessDefinitionID(definition.ID), processinstance.TenantID(definition.TenantID)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("检查流程实例失败: %w", err)
		}
		locked = exist
	}
	if !locked {
		return nil
	}
	return common.NewAppError(
		common.ErrCodeConflict,
		fmt.Sprintf("流程定义 %s v%s 已发布或已有流程实例引用，BPMN 内容不可原地修改，请创建新版本后发布", definition.Key, definition.Version),
		http.StatusConflict, nil,
	)
}

// validateCandidateDefinition is deliberately deterministic. AI output is
// advisory; publishing requires typed form fields and unambiguous approval
// rules, while an omitted candidate remains valid for legacy BPMN definitions.
// 返回裸错误；唯一生产调用点 PublishProcessDefinition 负责边界类型化
// （NewValidationError），裸错误不得越过该边界直接进 RespondError。
func validateCandidateDefinition(candidate map[string]interface{}) error {
	if len(candidate) == 0 {
		return nil
	}
	for _, section := range []string{"domain", "formSchema", "approvalPolicy", "ontologyBindings", "slaConfig"} {
		if _, ok := candidate[section]; !ok {
			return fmt.Errorf("缺少 %s", section)
		}
	}
	form, ok := candidate["formSchema"].(map[string]interface{})
	if !ok {
		return fmt.Errorf("formSchema 格式错误")
	}
	fields, ok := form["fields"].([]interface{})
	if !ok || len(fields) == 0 {
		return fmt.Errorf("formSchema.fields 不能为空")
	}
	for i, raw := range fields {
		f, ok := raw.(map[string]interface{})
		if !ok {
			return fmt.Errorf("字段 %d 格式错误", i)
		}
		if strings.TrimSpace(fmt.Sprint(f["name"])) == "" || strings.TrimSpace(fmt.Sprint(f["type"])) == "" {
			return fmt.Errorf("字段 %d 缺少 name/type", i)
		}
	}
	policy, ok := candidate["approvalPolicy"].(map[string]interface{})
	if !ok {
		return fmt.Errorf("approvalPolicy 格式错误")
	}
	if rules, exists := policy["rules"]; exists {
		if _, ok := rules.([]interface{}); !ok {
			return fmt.Errorf("approvalPolicy.rules 格式错误")
		}
	}
	return nil
}
