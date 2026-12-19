package change

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/change"
	"itsm-backend/ent/changepir"

	"go.uber.org/zap"
)

// ErrPIRRequiresImplementedChange 变更尚未实施完成就创建 PIR（→ 422）。
var ErrPIRRequiresImplementedChange = errors.New("PIR requires an implemented change")

// ChangePIRService 变更实施后审查服务
type ChangePIRService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

// NewChangePIRService 创建PIR服务
func NewChangePIRService(client *ent.Client, logger *zap.SugaredLogger) *ChangePIRService {
	return &ChangePIRService{
		client: client,
		logger: logger,
	}
}

// CreatePIR 创建实施后审查
func (s *ChangePIRService) CreatePIR(ctx context.Context, req *dto.CreateChangePIRRequest, reviewerID, tenantID int) (*dto.ChangePIRResponse, error) {
	s.logger.Infow("Creating PIR", "change_id", req.ChangeID, "reviewer_id", reviewerID, "tenant_id", tenantID)

	// 验证变更存在且属于该租户
	changeEntity, err := s.client.Change.Query().
		Where(change.ID(req.ChangeID), change.TenantID(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("变更不存在")
		}
		return nil, fmt.Errorf("获取变更失败: %w", err)
	}

	// PIR 是「实施后回顾」：只有真正实施过的变更才有可回顾的事实。
	// 此前不校验状态，草稿/待审批的变更也能建 PIR，于是 PIR 列表里混着
	// 还没开始的单，"实施成功率/是否达成目标"这类指标直接失去意义。
	// 允许的入口状态：completed（实施完成）、rolled_back（已回滚）、failed（实施失败）。
	switch string(changeEntity.Status) {
	case common.ChangeStatusCompleted, string(dto.ChangeStatusRolledBack), common.ChangeStatusFailed:
	default:
		return nil, common.NewAppError(
			common.ErrCodeConflict,
			fmt.Sprintf("变更当前状态为 '%s'，尚未实施完成，不能做实施后回顾（PIR）。"+
				"请等变更进入 completed / rolled_back / failed 之后再创建", changeEntity.Status),
			http.StatusConflict,
			ErrPIRRequiresImplementedChange,
		)
	}

	// 检查该变更是否已有PIR (使用HasChangeWith查询)
	existingPIR, err := s.client.ChangePIR.Query().
		Where(changepir.HasChangeWith(change.ID(req.ChangeID))).
		Exist(ctx)
	if err != nil {
		return nil, fmt.Errorf("检查PIR失败: %w", err)
	}
	if existingPIR {
		return nil, fmt.Errorf("该变更已存在PIR，请使用更新接口")
	}

	// 计算实际持续时间
	var durationMinutes int
	if req.ActualStartTime != nil && req.ActualEndTime != nil {
		durationMinutes = int(req.ActualEndTime.Sub(*req.ActualStartTime).Minutes())
	}

	// 创建PIR记录并关联变更。审查人身份与所有可选字段必须在同一次 CREATE
	// 中落库：旧实现先建必填行、再单独 UPDATE 可选字段并吞掉失败，既不落
	// 审查人（reviewer_id 恒为 0），又会在 UPDATE 失败时拿着 nil 实体解引用。
	create := s.client.ChangePIR.Create().
		SetChange(changeEntity).
		SetReviewerID(reviewerID).
		SetOverallResult(req.OverallResult).
		SetObjectivesAchieved(req.ObjectivesAchieved).
		SetTenantID(tenantID).
		SetReviewDate(time.Now()).
		SetActualDurationMinutes(durationMinutes).
		SetRollbackPerformed(req.RollbackPerformed)
	if req.SuccessSummary != nil {
		create.SetSuccessSummary(*req.SuccessSummary)
	}
	if req.IssuesEncountered != nil {
		create.SetIssuesEncountered(*req.IssuesEncountered)
	}
	if req.LessonsLearned != nil {
		create.SetLessonsLearned(*req.LessonsLearned)
	}
	if req.ImprovementRecommendations != nil {
		create.SetImprovementRecommendations(*req.ImprovementRecommendations)
	}
	if req.ActualStartTime != nil {
		create.SetActualStartTime(*req.ActualStartTime)
	}
	if req.ActualEndTime != nil {
		create.SetActualEndTime(*req.ActualEndTime)
	}
	if req.RollbackReason != nil {
		create.SetRollbackReason(*req.RollbackReason)
	}
	pir, err := create.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create PIR", "error", err, "change_id", req.ChangeID)
		return nil, fmt.Errorf("创建PIR失败: %w", err)
	}

	s.logger.Infow("PIR created successfully", "pir_id", pir.ID, "change_id", req.ChangeID)
	return s.buildPIRResponse(ctx, pir, changeEntity.Title, tenantID, req.ChangeID)
}

// GetPIR 获取PIR详情
func (s *ChangePIRService) GetPIR(ctx context.Context, id, tenantID int) (*dto.ChangePIRResponse, error) {
	pir, err := s.client.ChangePIR.Query().
		Where(changepir.ID(id), changepir.TenantID(tenantID)).
		WithChange().
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("PIR不存在")
		}
		return nil, fmt.Errorf("获取PIR失败: %w", err)
	}

	changeTitle := ""
	changeID := 0
	if pir.Edges.Change != nil {
		changeTitle = pir.Edges.Change.Title
		changeID = pir.Edges.Change.ID
	}

	return s.buildPIRResponseFull(ctx, pir, changeTitle, changeID)
}

// GetPIRByChange 获取变更关联的PIR
func (s *ChangePIRService) GetPIRByChange(ctx context.Context, changeID, tenantID int) (*dto.ChangePIRResponse, error) {
	pir, err := s.client.ChangePIR.Query().
		Where(changepir.TenantID(tenantID), changepir.HasChangeWith(change.ID(changeID))).
		WithChange().
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("该变更无PIR记录")
		}
		return nil, fmt.Errorf("获取PIR失败: %w", err)
	}

	changeTitle := ""
	if pir.Edges.Change != nil {
		changeTitle = pir.Edges.Change.Title
	}

	return s.buildPIRResponseFull(ctx, pir, changeTitle, changeID)
}

// ListPIRs 获取PIR列表
func (s *ChangePIRService) ListPIRs(ctx context.Context, tenantID int, page, pageSize int, result string) (*dto.ChangePIRListResponse, error) {
	query := s.client.ChangePIR.Query().
		Where(changepir.TenantID(tenantID))

	// 分页参数必须先归一再落到 Offset/Limit：pageSize=0 在 Ent 里是 Limit(0)
	// （等价于不加 LIMIT，整表返回），page<=0 会算出负 Offset，两者都让响应和请求不一致。
	page, pageSize = common.ValidatePagination(page, pageSize)

	// 结果筛选
	if result != "" && result != "全部" {
		query = query.Where(changepir.OverallResult(result))
	}

	// 获取总数
	total, err := query.Count(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取PIR总数失败: %w", err)
	}

	// 分页查询
	// review_date 不是唯一列，同一天录入的 PIR 在页边界归属不确定，用 ID 兜底成全序。
	pirs, err := query.
		WithChange().
		Order(ent.Desc(changepir.FieldReviewDate), ent.Asc(changepir.FieldID)).
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取PIR列表失败: %w", err)
	}

	// 构建响应列表
	items := make([]*dto.ChangePIRResponse, 0, len(pirs))
	for _, pir := range pirs {
		changeTitle := ""
		changeID := 0
		if pir.Edges.Change != nil {
			changeTitle = pir.Edges.Change.Title
			changeID = pir.Edges.Change.ID
		}
		response, err := s.buildPIRResponseFull(ctx, pir, changeTitle, changeID)
		if err != nil {
			s.logger.Warnw("Failed to build PIR response", "error", err, "pir_id", pir.ID)
			continue
		}
		items = append(items, response)
	}

	// 页码/页长/共几页由 common 的同一个算法算出，避免除零与四舍五入在这里各写一份。
	pagination := common.NewPaginationResponse(page, pageSize, int64(total))
	return &dto.ChangePIRListResponse{
		Items:      items,
		Total:      int(pagination.Total),
		Page:       pagination.Page,
		PageSize:   pagination.PageSize,
		TotalPages: pagination.TotalPages,
	}, nil
}

// UpdatePIR 更新PIR
func (s *ChangePIRService) UpdatePIR(ctx context.Context, id int, req *dto.UpdateChangePIRRequest, tenantID int) (*dto.ChangePIRResponse, error) {
	// 获取PIR记录
	pir, err := s.client.ChangePIR.Query().
		Where(changepir.ID(id), changepir.TenantID(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("PIR不存在")
		}
		return nil, fmt.Errorf("获取PIR失败: %w", err)
	}

	// 构建更新
	update := pir.Update()
	if req.OverallResult != nil {
		update.SetOverallResult(*req.OverallResult)
	}
	if req.ObjectivesAchieved != nil {
		update.SetObjectivesAchieved(*req.ObjectivesAchieved)
	}
	if req.SuccessSummary != nil {
		update.SetSuccessSummary(*req.SuccessSummary)
	}
	if req.IssuesEncountered != nil {
		update.SetIssuesEncountered(*req.IssuesEncountered)
	}
	if req.LessonsLearned != nil {
		update.SetLessonsLearned(*req.LessonsLearned)
	}
	if req.ImprovementRecommendations != nil {
		update.SetImprovementRecommendations(*req.ImprovementRecommendations)
	}

	pir, err = update.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update PIR", "error", err, "pir_id", id)
		return nil, fmt.Errorf("更新PIR失败: %w", err)
	}

	s.logger.Infow("PIR updated successfully", "pir_id", id)

	// 获取变更标题
	changeTitle := ""
	changeID := 0
	if pir.Edges.Change != nil {
		changeTitle = pir.Edges.Change.Title
		changeID = pir.Edges.Change.ID
	}

	return s.buildPIRResponseFull(ctx, pir, changeTitle, changeID)
}

// DeletePIR 删除PIR
func (s *ChangePIRService) DeletePIR(ctx context.Context, id, tenantID int) error {
	// 检查PIR存在
	pir, err := s.client.ChangePIR.Query().
		Where(changepir.ID(id), changepir.TenantID(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("PIR不存在")
		}
		return fmt.Errorf("获取PIR失败: %w", err)
	}

	err = s.client.ChangePIR.DeleteOne(pir).Exec(ctx)
	if err != nil {
		return fmt.Errorf("删除PIR失败: %w", err)
	}

	s.logger.Infow("PIR deleted successfully", "pir_id", id)
	return nil
}

// buildPIRResponse 构建PIR响应（基础信息）
func (s *ChangePIRService) buildPIRResponse(ctx context.Context, pir *ent.ChangePIR, changeTitle string, tenantID, changeID int) (*dto.ChangePIRResponse, error) {
	// 转换指针字段
	var successSummary, issuesEncountered, lessonsLearned, improvementRecs, rollbackReason *string
	if pir.SuccessSummary != "" {
		successSummary = &pir.SuccessSummary
	}
	if pir.IssuesEncountered != "" {
		issuesEncountered = &pir.IssuesEncountered
	}
	if pir.LessonsLearned != "" {
		lessonsLearned = &pir.LessonsLearned
	}
	if pir.ImprovementRecommendations != "" {
		improvementRecs = &pir.ImprovementRecommendations
	}
	if pir.RollbackReason != "" {
		rollbackReason = &pir.RollbackReason
	}

	var actualStartTime, actualEndTime *time.Time
	if !pir.ActualStartTime.IsZero() {
		actualStartTime = &pir.ActualStartTime
	}
	if !pir.ActualEndTime.IsZero() {
		actualEndTime = &pir.ActualEndTime
	}

	return &dto.ChangePIRResponse{
		ID:                         pir.ID,
		ChangeID:                   changeID,
		ChangeTitle:                changeTitle,
		ReviewerID:                 pir.ReviewerID,
		ReviewerName:               "", // 从reviewer_id字段获取
		OverallResult:              pir.OverallResult,
		ObjectivesAchieved:         pir.ObjectivesAchieved,
		SuccessSummary:             successSummary,
		IssuesEncountered:          issuesEncountered,
		LessonsLearned:             lessonsLearned,
		ImprovementRecommendations: improvementRecs,
		ActualStartTime:            actualStartTime,
		ActualEndTime:              actualEndTime,
		ActualDurationMinutes:      pir.ActualDurationMinutes,
		RollbackPerformed:          pir.RollbackPerformed,
		RollbackReason:             rollbackReason,
		TenantID:                   tenantID,
		ReviewDate:                 pir.ReviewDate,
		CreatedAt:                  pir.CreatedAt,
		UpdatedAt:                  pir.UpdatedAt,
	}, nil
}

// buildPIRResponseFull 构建完整的PIR响应（包含关联信息）
func (s *ChangePIRService) buildPIRResponseFull(ctx context.Context, pir *ent.ChangePIR, changeTitle string, changeID int) (*dto.ChangePIRResponse, error) {
	// 转换指针字段
	var successSummary, issuesEncountered, lessonsLearned, improvementRecs, rollbackReason *string
	if pir.SuccessSummary != "" {
		successSummary = &pir.SuccessSummary
	}
	if pir.IssuesEncountered != "" {
		issuesEncountered = &pir.IssuesEncountered
	}
	if pir.LessonsLearned != "" {
		lessonsLearned = &pir.LessonsLearned
	}
	if pir.ImprovementRecommendations != "" {
		improvementRecs = &pir.ImprovementRecommendations
	}
	if pir.RollbackReason != "" {
		rollbackReason = &pir.RollbackReason
	}

	var actualStartTime, actualEndTime *time.Time
	if !pir.ActualStartTime.IsZero() {
		actualStartTime = &pir.ActualStartTime
	}
	if !pir.ActualEndTime.IsZero() {
		actualEndTime = &pir.ActualEndTime
	}

	return &dto.ChangePIRResponse{
		ID:                         pir.ID,
		ChangeID:                   changeID,
		ChangeTitle:                changeTitle,
		ReviewerID:                 pir.ReviewerID,
		ReviewerName:               "", // 从reviewer_id字段获取
		OverallResult:              pir.OverallResult,
		ObjectivesAchieved:         pir.ObjectivesAchieved,
		SuccessSummary:             successSummary,
		IssuesEncountered:          issuesEncountered,
		LessonsLearned:             lessonsLearned,
		ImprovementRecommendations: improvementRecs,
		ActualStartTime:            actualStartTime,
		ActualEndTime:              actualEndTime,
		ActualDurationMinutes:      pir.ActualDurationMinutes,
		RollbackPerformed:          pir.RollbackPerformed,
		RollbackReason:             rollbackReason,
		TenantID:                   pir.TenantID,
		ReviewDate:                 pir.ReviewDate,
		CreatedAt:                  pir.CreatedAt,
		UpdatedAt:                  pir.UpdatedAt,
	}, nil
}
