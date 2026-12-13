package learning

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/learningdataset"
	"itsm-backend/ent/learningjob"
	"itsm-backend/ent/skillcandidate"
	"itsm-backend/ent/skillevaluation"
	"itsm-backend/ent/skillversion"
)

// Actor 是一次调用的认证身份。
//
// 所有字段都来自认证中间件上下文，**不接受请求体自报**。学习闭环里
// created_by / approved_by 是两人原则的判据，一旦可被请求体伪造，
// 「自产自批」就重新成立了。
type Actor struct {
	TenantID  int
	UserID    int
	Role      string
	RequestID string
	IP        string
	Path      string
	Method    string
}

// Subject 返回稳定的操作者标识，写入 created_by / approved_by。
func (a Actor) Subject() string {
	if a.UserID > 0 {
		return fmt.Sprintf("user:%d", a.UserID)
	}
	// 无用户身份时退化为角色标识，但**仍然不可用于发布**：publish 会
	// 显式拒绝空 Subject 与 creator 相等的情况。
	if a.Role != "" {
		return "role:" + a.Role
	}
	return ""
}

// Service 是学习控制面的业务规则唯一所有者。
type Service struct {
	client *ent.Client
	now    func() time.Time
}

// NewService 构造服务。now 可注入，便于租约/预算的确定性测试。
func NewService(client *ent.Client) *Service {
	return &Service{client: client, now: time.Now}
}

// ---------------------------------------------------------------------------
// 技能版本（不可变）
// ---------------------------------------------------------------------------

// CreateSkillVersion 注册一条不可变版本。
//
// 不存在 UpdateSkillVersion —— 这不是遗漏，而是设计：版本的正文一旦写入
// 就不能改，否则「回滚到某版本」将指向一个已被改写的对象，回滚失去意义。
// 需要变更正文时创建新版本，并用 parentVersionId 记录血缘。
func (s *Service) CreateSkillVersion(ctx context.Context, actor Actor, req CreateSkillVersionRequest) (*SkillVersionResponse, error) {
	code := strings.TrimSpace(req.SkillCode)
	version := strings.TrimSpace(req.Version)
	content := req.Content
	if code == "" || version == "" || strings.TrimSpace(content) == "" {
		return nil, common.NewValidationError("skillCode / version / content 均为必填", nil)
	}
	status := strings.TrimSpace(req.Status)
	if status == "" {
		status = VersionStatusDraft
	}
	if !validVersionStatus(status) {
		return nil, common.NewValidationError("非法的版本状态 "+status, nil)
	}

	// 父版本必须存在且属于同一租户：否则可以把别的租户的版本 ID 写进血缘。
	if req.ParentVersionID > 0 {
		if _, err := s.client.SkillVersion.Query().
			Where(skillversion.IDEQ(req.ParentVersionID), skillversion.TenantIDEQ(actor.TenantID)).
			Only(ctx); err != nil {
			if ent.IsNotFound(err) {
				return nil, common.NewNotFoundError("父技能版本")
			}
			return nil, err
		}
	}

	row, err := s.client.SkillVersion.Create().
		SetTenantID(actor.TenantID).
		SetSkillCode(code).
		SetVersion(version).
		SetContent(content).
		SetChecksum(sha256Hex(content)).
		SetStatus(status).
		SetParentVersionID(req.ParentVersionID).
		SetCreatedBy(actor.Subject()).
		Save(ctx)
	if ent.IsConstraintError(err) {
		return nil, common.NewConflictError("技能版本",
			fmt.Sprintf("%s@%s 已存在；版本不可变，请使用新版本号", code, version))
	}
	if err != nil {
		return nil, fmt.Errorf("create skill version: %w", err)
	}
	return toSkillVersionResponse(row), nil
}

// GetSkillVersion 读取版本并校验 checksum。
//
// 校验失败按内部错误处理而不是返回内容：返回一个 checksum 对不上的正文，
// 等于让下游在「不知情」的情况下用被篡改的技能训练/发布。
func (s *Service) GetSkillVersion(ctx context.Context, tenantID, id int) (*SkillVersionResponse, error) {
	row, err := s.client.SkillVersion.Query().
		Where(skillversion.IDEQ(id), skillversion.TenantIDEQ(tenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError("技能版本")
		}
		return nil, err
	}
	if got := sha256Hex(row.Content); got != row.Checksum {
		return nil, common.NewInternalError("技能版本 checksum 校验失败", nil).
			WithDetail(fmt.Sprintf("version=%d stored=%s actual=%s", row.ID, row.Checksum, got))
	}
	return toSkillVersionResponse(row), nil
}

// ListSkillVersions 分页列出租户内版本。
func (s *Service) ListSkillVersions(ctx context.Context, tenantID int, skillCode, status string, page, pageSize int) ([]*SkillVersionResponse, int, error) {
	page, pageSize = normalizePagination(page, pageSize)
	q := s.client.SkillVersion.Query().Where(skillversion.TenantIDEQ(tenantID))
	if code := strings.TrimSpace(skillCode); code != "" {
		q = q.Where(skillversion.SkillCodeEQ(code))
	}
	if st := strings.TrimSpace(status); st != "" {
		q = q.Where(skillversion.StatusEQ(st))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := q.Order(ent.Desc(skillversion.FieldCreatedAt)).
		Offset((page - 1) * pageSize).Limit(pageSize).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	out := make([]*SkillVersionResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, toSkillVersionResponse(row))
	}
	return out, total, nil
}

// ---------------------------------------------------------------------------
// 数据集
// ---------------------------------------------------------------------------

// CreateDataset 注册数据集并做泄漏校验。
//
// 泄漏即拒绝：允许创建一份「有交集」的数据集会污染后续所有验证结论，
// 而结论一旦写进 CHANGELOG/报告就很难撤回。失败关闭比事后纠正便宜。
func (s *Service) CreateDataset(ctx context.Context, actor Actor, req CreateDatasetRequest) (*DatasetResponse, error) {
	name := strings.TrimSpace(req.Name)
	version := strings.TrimSpace(req.Version)
	if name == "" || version == "" {
		return nil, common.NewValidationError("name / version 均为必填", nil)
	}
	manifest, err := normalizeSplitManifest(req.SplitManifest)
	if err != nil {
		return nil, err
	}
	ok, report := checkLeakage(manifest)
	if !ok {
		return nil, common.NewValidationError("数据集泄漏校验未通过："+report, nil).
			WithDetail("train/val/test 必须两两互斥；请重新切分后重试")
	}

	taskType := strings.TrimSpace(req.TaskType)
	if taskType == "" {
		taskType = "ticket_classification"
	}
	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = "cloudmesh_ticket"
	}

	row, err := s.client.LearningDataset.Create().
		SetTenantID(actor.TenantID).
		SetName(name).
		SetVersion(version).
		SetTaskType(taskType).
		SetSource(source).
		SetTrainCount(len(manifest[SplitTrain])).
		SetValCount(len(manifest[SplitVal])).
		SetTestCount(len(manifest[SplitTest])).
		SetSplitManifest(manifest).
		SetContentChecksum(contentChecksum(manifest)).
		SetLeakageChecked(true).
		SetLeakageReport(report).
		SetStatus(DatasetStatusReady).
		SetCreatedBy(actor.Subject()).
		Save(ctx)
	if ent.IsConstraintError(err) {
		return nil, common.NewConflictError("数据集", fmt.Sprintf("%s@%s 已存在", name, version))
	}
	if err != nil {
		return nil, fmt.Errorf("create dataset: %w", err)
	}
	return toDatasetResponse(row), nil
}

// GetDataset 读取数据集（租户隔离）。
func (s *Service) GetDataset(ctx context.Context, tenantID, id int) (*DatasetResponse, error) {
	row, err := s.client.LearningDataset.Query().
		Where(learningdataset.IDEQ(id), learningdataset.TenantIDEQ(tenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError("数据集")
		}
		return nil, err
	}
	return toDatasetResponse(row), nil
}

// ListDatasets 分页列出数据集。
func (s *Service) ListDatasets(ctx context.Context, tenantID int, status string, page, pageSize int) ([]*DatasetResponse, int, error) {
	page, pageSize = normalizePagination(page, pageSize)
	q := s.client.LearningDataset.Query().Where(learningdataset.TenantIDEQ(tenantID))
	if st := strings.TrimSpace(status); st != "" {
		q = q.Where(learningdataset.StatusEQ(st))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := q.Order(ent.Desc(learningdataset.FieldCreatedAt)).
		Offset((page - 1) * pageSize).Limit(pageSize).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	out := make([]*DatasetResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, toDatasetResponse(row))
	}
	return out, total, nil
}

// ---------------------------------------------------------------------------
// 训练任务
// ---------------------------------------------------------------------------

// CreateJob 创建训练任务（幂等）。
//
// 幂等键命中时返回既有任务且不报错：前端重试与 Webhook 重放都应该拿到
// 同一个任务，而不是「已存在」的错误——后者会诱导调用方换一个 key 重试，
// 从而真的产生第二个任务并双倍烧预算。
func (s *Service) CreateJob(ctx context.Context, actor Actor, req CreateJobRequest) (*JobResponse, bool, error) {
	key := strings.TrimSpace(req.IdempotencyKey)
	if key == "" {
		return nil, false, common.NewValidationError("idempotencyKey 为必填（幂等是预算安全的前提）", nil)
	}
	budget, err := req.Budget.normalize()
	if err != nil {
		return nil, false, err
	}
	maxAttempts := req.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = defaultMaxAttempts
	}
	if maxAttempts < 1 || maxAttempts > maxMaxAttempts {
		return nil, false, common.NewValidationError(
			fmt.Sprintf("maxAttempts 必须在 [1,%d] 之间", maxMaxAttempts), nil)
	}

	// 幂等快速路径。
	if existing, err := s.client.LearningJob.Query().
		Where(learningjob.TenantIDEQ(actor.TenantID), learningjob.IdempotencyKeyEQ(key)).
		Only(ctx); err == nil {
		return toJobResponse(existing), false, nil
	} else if !ent.IsNotFound(err) {
		return nil, false, err
	}

	// 数据集必须 ready 且已通过泄漏校验。
	ds, err := s.client.LearningDataset.Query().
		Where(learningdataset.IDEQ(req.DatasetID), learningdataset.TenantIDEQ(actor.TenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, false, common.NewNotFoundError("数据集")
		}
		return nil, false, err
	}
	if ds.Status != DatasetStatusReady || !ds.LeakageChecked {
		return nil, false, common.NewStateConflictError(
			"数据集未就绪或未通过泄漏校验，不能用于训练",
			fmt.Sprintf("dataset=%d status=%s leakageChecked=%v", ds.ID, ds.Status, ds.LeakageChecked))
	}

	base, err := s.client.SkillVersion.Query().
		Where(skillversion.IDEQ(req.BaseSkillVersionID), skillversion.TenantIDEQ(actor.TenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, false, common.NewNotFoundError("基线技能版本")
		}
		return nil, false, err
	}

	cfg := req.Config
	if cfg == nil {
		cfg = map[string]interface{}{}
	}
	row, err := s.client.LearningJob.Create().
		SetTenantID(actor.TenantID).
		SetDatasetID(ds.ID).
		SetBaseSkillVersionID(base.ID).
		SetSkillCode(base.SkillCode).
		SetStatus(JobStatusPending).
		SetIdempotencyKey(key).
		SetBudgetMaxTokens(budget.MaxTokens).
		SetBudgetMaxRuntimeSeconds(budget.MaxRuntimeSeconds).
		SetBudgetMaxCostMicros(budget.MaxCostMicros).
		SetMaxAttempts(maxAttempts).
		SetConfig(cfg).
		SetCreatedBy(actor.Subject()).
		Save(ctx)
	if ent.IsConstraintError(err) {
		// 并发输家：另一个请求刚用同一个 key 建好了任务。
		existing, qerr := s.client.LearningJob.Query().
			Where(learningjob.TenantIDEQ(actor.TenantID), learningjob.IdempotencyKeyEQ(key)).
			Only(ctx)
		if qerr == nil {
			return toJobResponse(existing), false, nil
		}
		return nil, false, common.NewConflictError("训练任务", "幂等键冲突")
	}
	if err != nil {
		return nil, false, fmt.Errorf("create learning job: %w", err)
	}
	s.audit(ctx, actor, "learning_job", "create", row.ID, map[string]interface{}{
		"datasetId": ds.ID, "baseVersionId": base.ID, "skillCode": base.SkillCode,
		"idempotencyKey": key, "budgetMaxTokens": budget.MaxTokens,
	})
	return toJobResponse(row), true, nil
}

// GetJob 读取任务（租户隔离）。
func (s *Service) GetJob(ctx context.Context, tenantID, id int) (*JobResponse, error) {
	row, err := s.client.LearningJob.Query().
		Where(learningjob.IDEQ(id), learningjob.TenantIDEQ(tenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError("训练任务")
		}
		return nil, err
	}
	return toJobResponse(row), nil
}

// ListJobs 分页列出任务。
func (s *Service) ListJobs(ctx context.Context, tenantID int, status string, page, pageSize int) ([]*JobResponse, int, error) {
	page, pageSize = normalizePagination(page, pageSize)
	q := s.client.LearningJob.Query().Where(learningjob.TenantIDEQ(tenantID))
	if st := strings.TrimSpace(status); st != "" {
		q = q.Where(learningjob.StatusEQ(st))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := q.Order(ent.Desc(learningjob.FieldCreatedAt)).
		Offset((page - 1) * pageSize).Limit(pageSize).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	out := make([]*JobResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, toJobResponse(row))
	}
	return out, total, nil
}

// ClaimJob 让 Worker 原子抢占一个任务。
//
// 没有可抢占任务时返回 (nil, nil)：这是正常空结果，不是错误。把它当 404
// 会让 Worker 的重试逻辑把「队列空」记成失败并触发告警。
func (s *Service) ClaimJob(ctx context.Context, actor Actor, req ClaimJobRequest) (*JobResponse, error) {
	workerID := strings.TrimSpace(req.WorkerID)
	if workerID == "" {
		return nil, common.NewValidationError("workerId 为必填", nil)
	}
	lease := req.LeaseSeconds
	if lease == 0 {
		lease = defaultLeaseSeconds
	}
	if lease < minLeaseSeconds || lease > maxLeaseSeconds {
		return nil, common.NewValidationError(
			fmt.Sprintf("leaseSeconds 必须在 [%d,%d] 之间", minLeaseSeconds, maxLeaseSeconds), nil)
	}
	now := s.now()
	expires := now.Add(time.Duration(lease) * time.Second)

	claimable := s.client.LearningJob.Query().
		Where(
			learningjob.TenantIDEQ(actor.TenantID),
			learningjob.CancelRequestedEQ(false),
			learningjob.Or(
				learningjob.StatusEQ(JobStatusPending),
				learningjob.And(
					learningjob.StatusEQ(JobStatusRunning),
					learningjob.LeaseExpiresAtLT(now),
				),
			),
		).
		Order(ent.Asc(learningjob.FieldCreatedAt)).
		Limit(5)

	candidates, err := claimable.All(ctx)
	if err != nil {
		return nil, err
	}
	for _, cand := range candidates {
		// 尝试次数用尽：进入终态而不是无限重入队。
		if cand.Attempts >= cand.MaxAttempts {
			if _, ferr := s.client.LearningJob.Update().
				Where(
					learningjob.IDEQ(cand.ID),
					learningjob.TenantIDEQ(actor.TenantID),
					learningjob.StatusEQ(JobStatusRunning),
				).
				SetStatus(JobStatusFailed).
				SetErrorClass("lease_exhausted").
				SetErrorMessage("租约过期且尝试次数已用尽").
				SetLeaseOwner("").
				ClearLeaseExpiresAt().
				SetFinishedAt(now).
				Save(ctx); ferr != nil {
				return nil, ferr
			}
			continue
		}

		n, err := s.client.LearningJob.Update().
			Where(
				learningjob.IDEQ(cand.ID),
				learningjob.TenantIDEQ(actor.TenantID),
				learningjob.Or(
					learningjob.StatusEQ(JobStatusPending),
					learningjob.And(
						learningjob.StatusEQ(JobStatusRunning),
						learningjob.LeaseExpiresAtLT(now),
					),
				),
			).
			SetStatus(JobStatusRunning).
			SetLeaseOwner(workerID).
			SetLeaseExpiresAt(expires).
			AddAttempts(1).
			SetStartedAt(startedAtOrNow(cand.StartedAt, now)).
			Save(ctx)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			// 被其他 Worker 抢走了：继续看下一个，不是错误。
			continue
		}
		row, err := s.client.LearningJob.Query().
			Where(learningjob.IDEQ(cand.ID), learningjob.TenantIDEQ(actor.TenantID)).
			Only(ctx)
		if err != nil {
			return nil, err
		}
		return toJobResponse(row), nil
	}
	return nil, nil
}

// Heartbeat 上报累计消耗并执行预算/取消判定。
//
// 判定顺序：先写消耗，再判超限。反过来会在「本次上报刚好越界」时漏判，
// 因为越界值没有被持久化。
func (s *Service) Heartbeat(ctx context.Context, actor Actor, jobID int, req HeartbeatRequest) (*JobResponse, error) {
	row, err := s.client.LearningJob.Query().
		Where(learningjob.IDEQ(jobID), learningjob.TenantIDEQ(actor.TenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError("训练任务")
		}
		return nil, err
	}
	if row.Status != JobStatusRunning {
		return nil, common.NewStateConflictError("任务不在运行中，无法上报进度",
			fmt.Sprintf("job=%d status=%s", row.ID, row.Status))
	}
	if row.LeaseOwner != strings.TrimSpace(req.WorkerID) {
		return nil, common.NewStateConflictError("租约不属于该 Worker（可能已过期并被其他 Worker 接管）",
			fmt.Sprintf("job=%d leaseOwner=%s caller=%s", row.ID, row.LeaseOwner, req.WorkerID))
	}

	// 累计值取 max：重试上报不会让消耗倒退，也不会重复累加。
	tokens := maxInt(row.ConsumedTokens, req.ConsumedTokens)
	runtimeSec := maxInt(row.ConsumedRuntimeSeconds, req.ConsumedRuntimeSeconds)
	cost := maxInt(row.ConsumedCostMicros, req.ConsumedCostMicros)

	lease := req.LeaseSeconds
	if lease == 0 {
		lease = defaultLeaseSeconds
	}
	if lease < minLeaseSeconds || lease > maxLeaseSeconds {
		return nil, common.NewValidationError(
			fmt.Sprintf("leaseSeconds 必须在 [%d,%d] 之间", minLeaseSeconds, maxLeaseSeconds), nil)
	}
	now := s.now()
	update := s.client.LearningJob.Update().
		Where(
			learningjob.IDEQ(row.ID),
			learningjob.TenantIDEQ(actor.TenantID),
			learningjob.StatusEQ(JobStatusRunning),
			learningjob.LeaseOwnerEQ(row.LeaseOwner),
		).
		SetConsumedTokens(tokens).
		SetConsumedRuntimeSeconds(runtimeSec).
		SetConsumedCostMicros(cost)

	// 超预算：直接判 failed，而不是「让 Worker 自己停」。Worker 是外部进程，
	// 服务端不能假设它会遵守预算；预算的可信性必须由服务端状态机保证。
	if overBudget(row, tokens, runtimeSec, cost) {
		if _, err := update.
			SetStatus(JobStatusFailed).
			SetErrorClass("budget_exceeded").
			SetErrorMessage("预算超限，任务已终止").
			SetLeaseOwner("").
			ClearLeaseExpiresAt().
			SetFinishedAt(now).
			Save(ctx); err != nil {
			return nil, err
		}
		return nil, common.NewStateConflictError("训练任务超出预算，已终止",
			fmt.Sprintf("job=%d tokens=%d/%d runtime=%d/%d cost=%d/%d",
				row.ID, tokens, row.BudgetMaxTokens, runtimeSec, row.BudgetMaxRuntimeSeconds,
				cost, row.BudgetMaxCostMicros))
	}

	// 协作式取消：服务端置位后，Worker 在心跳时被明确告知并终止。
	if row.CancelRequested {
		if _, err := update.
			SetStatus(JobStatusCancelled).
			SetErrorClass("cancelled").
			SetErrorMessage("任务被取消").
			SetLeaseOwner("").
			ClearLeaseExpiresAt().
			SetFinishedAt(now).
			Save(ctx); err != nil {
			return nil, err
		}
		return nil, common.NewStateConflictError("训练任务已被取消", fmt.Sprintf("job=%d", row.ID))
	}

	if _, err := update.SetLeaseExpiresAt(now.Add(time.Duration(lease) * time.Second)).Save(ctx); err != nil {
		return nil, err
	}
	updated, err := s.client.LearningJob.Query().
		Where(learningjob.IDEQ(row.ID), learningjob.TenantIDEQ(actor.TenantID)).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	return toJobResponse(updated), nil
}

// CompleteJob 提交候选与评价，并把任务置为 succeeded。
//
// 候选与评价在同一事务内写入：只写候选不写评价，会让发布门禁失去依据；
// 只写评价不写候选，会让评价成为孤儿记录。
func (s *Service) CompleteJob(ctx context.Context, actor Actor, jobID int, req CompleteJobRequest) (*CandidateResponse, error) {
	content := req.CandidateContent
	if strings.TrimSpace(content) == "" {
		return nil, common.NewValidationError("candidateContent 不得为空", nil)
	}
	workerID := strings.TrimSpace(req.WorkerID)
	if workerID == "" {
		return nil, common.NewValidationError("workerId 为必填", nil)
	}
	// 评价切分必须合法：允许缺省（Worker 可能只跑了 val），但出现未知 split 一律拒绝。
	for _, ev := range req.Evaluations {
		switch strings.ToLower(strings.TrimSpace(ev.Split)) {
		case SplitTrain, SplitVal, SplitTest:
		default:
			return nil, common.NewValidationError("未知的评价切分 "+ev.Split, nil)
		}
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	job, err := tx.LearningJob.Query().
		Where(learningjob.IDEQ(jobID), learningjob.TenantIDEQ(actor.TenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError("训练任务")
		}
		return nil, err
	}
	if job.Status != JobStatusRunning {
		return nil, common.NewStateConflictError("任务不在运行中，无法提交结果",
			fmt.Sprintf("job=%d status=%s", job.ID, job.Status))
	}
	if job.LeaseOwner != workerID {
		return nil, common.NewStateConflictError("租约不属于该 Worker，拒绝提交结果",
			fmt.Sprintf("job=%d leaseOwner=%s caller=%s", job.ID, job.LeaseOwner, workerID))
	}

	// 候选唯一键 (tenant, job, baseVersion)：重复提交返回既有候选（幂等）。
	if existing, qerr := tx.SkillCandidate.Query().
		Where(
			skillcandidate.TenantIDEQ(actor.TenantID),
			skillcandidate.JobIDEQ(job.ID),
			skillcandidate.BaseVersionIDEQ(job.BaseSkillVersionID),
		).Only(ctx); qerr == nil {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return s.GetCandidate(ctx, actor.TenantID, existing.ID)
	} else if !ent.IsNotFound(qerr) {
		return nil, qerr
	}

	checksum := sha256Hex(content)
	status := CandidateStatusRejected
	if req.GatePassed {
		status = CandidateStatusAccepted
	}
	cand, err := tx.SkillCandidate.Create().
		SetTenantID(actor.TenantID).
		SetJobID(job.ID).
		SetBaseVersionID(job.BaseSkillVersionID).
		SetSkillCode(job.SkillCode).
		SetContent(content).
		SetChecksum(checksum).
		SetDiff(req.Diff).
		SetStatus(status).
		SetBaselineScore(req.BaselineScore).
		SetCandidateScore(req.CandidateScore).
		SetScoreDelta(req.CandidateScore - req.BaselineScore).
		SetGatePassed(req.GatePassed).
		SetGateReason(truncate(req.GateReason, 1000)).
		SetCreatedBy(job.CreatedBy).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("create skill candidate: %w", err)
	}
	if !req.GatePassed && strings.TrimSpace(req.GateReason) == "" {
		if _, err := tx.SkillCandidate.UpdateOneID(cand.ID).
			Where(skillcandidate.TenantIDEQ(actor.TenantID)).
			SetRejectionReason("未通过留出验证集门禁").
			Save(ctx); err != nil {
			return nil, err
		}
	}

	for _, ev := range req.Evaluations {
		split := strings.ToLower(strings.TrimSpace(ev.Split))
		metrics := ev.Metrics
		if metrics == nil {
			metrics = map[string]float64{}
		}
		evaluator := strings.TrimSpace(ev.EvaluatorVersion)
		if evaluator == "" {
			evaluator = "ticket-evaluator-v1"
		}
		if _, err := tx.SkillEvaluation.Create().
			SetTenantID(actor.TenantID).
			SetCandidateID(cand.ID).
			SetJobID(job.ID).
			SetSplit(split).
			SetSampleCount(ev.SampleCount).
			SetBaselineScore(ev.BaselineScore).
			SetCandidateScore(ev.CandidateScore).
			SetScoreDelta(ev.CandidateScore - ev.BaselineScore).
			SetMetrics(metrics).
			SetPassed(ev.Passed).
			SetTokenCost(ev.TokenCost).
			SetRuntimeMs(ev.RuntimeMs).
			SetEvaluatorVersion(evaluator).
			SetDetail(truncate(ev.Detail, 2000)).
			Save(ctx); err != nil {
			if ent.IsConstraintError(err) {
				return nil, common.NewConflictError("技能评价", "同一候选同一 split 只能有一条评价")
			}
			return nil, fmt.Errorf("create skill evaluation: %w", err)
		}
	}

	now := s.now()
	if _, err := tx.LearningJob.Update().
		Where(learningjob.IDEQ(job.ID), learningjob.TenantIDEQ(actor.TenantID)).
		SetStatus(JobStatusSucceeded).
		SetLeaseOwner("").
		ClearLeaseExpiresAt().
		SetFinishedAt(now).
		Save(ctx); err != nil {
		return nil, err
	}
	s.auditTx(ctx, tx.Client(), actor, "skill_candidate", "propose", cand.ID, map[string]interface{}{
		"jobId": job.ID, "skillCode": job.SkillCode, "gatePassed": req.GatePassed,
		"baselineScore": req.BaselineScore, "candidateScore": req.CandidateScore,
	})
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetCandidate(ctx, actor.TenantID, cand.ID)
}

// FailJob 由 Worker 上报失败（进入终态，保留错误分类）。
func (s *Service) FailJob(ctx context.Context, actor Actor, jobID int, req FailJobRequest) (*JobResponse, error) {
	workerID := strings.TrimSpace(req.WorkerID)
	class := strings.TrimSpace(req.ErrorClass)
	if workerID == "" || class == "" {
		return nil, common.NewValidationError("workerId / errorClass 均为必填", nil)
	}
	now := s.now()
	n, err := s.client.LearningJob.Update().
		Where(
			learningjob.IDEQ(jobID),
			learningjob.TenantIDEQ(actor.TenantID),
			learningjob.StatusEQ(JobStatusRunning),
			learningjob.LeaseOwnerEQ(workerID),
		).
		SetStatus(JobStatusFailed).
		SetErrorClass(truncate(class, 64)).
		SetErrorMessage(truncate(sanitizeErrorMessage(req.ErrorMessage), 1000)).
		SetLeaseOwner("").
		ClearLeaseExpiresAt().
		SetFinishedAt(now).
		Save(ctx)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, common.NewStateConflictError("任务不在运行中或租约不属于该 Worker",
			fmt.Sprintf("job=%d worker=%s", jobID, workerID))
	}
	row, err := s.client.LearningJob.Query().
		Where(learningjob.IDEQ(jobID), learningjob.TenantIDEQ(actor.TenantID)).Only(ctx)
	if err != nil {
		return nil, err
	}
	return toJobResponse(row), nil
}

// CancelJob 请求取消任务。
//
// pending 直接进入 cancelled；running 只置 cancel_requested（协作式），
// 由 Worker 在下一个心跳看到并退出。服务端不去「杀进程」——跨机器没有
// 杀进程这回事，假装能杀只会留下一个状态与实际不一致的任务。
func (s *Service) CancelJob(ctx context.Context, actor Actor, jobID int) (*JobResponse, error) {
	row, err := s.client.LearningJob.Query().
		Where(learningjob.IDEQ(jobID), learningjob.TenantIDEQ(actor.TenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError("训练任务")
		}
		return nil, err
	}
	switch row.Status {
	case JobStatusSucceeded, JobStatusFailed, JobStatusCancelled:
		return nil, common.NewStateConflictError("任务已终态，无法取消",
			fmt.Sprintf("job=%d status=%s", row.ID, row.Status))
	case JobStatusPending:
		if _, err := s.client.LearningJob.Update().
			Where(learningjob.IDEQ(row.ID), learningjob.TenantIDEQ(actor.TenantID), learningjob.StatusEQ(JobStatusPending)).
			SetStatus(JobStatusCancelled).
			SetErrorClass("cancelled").
			SetErrorMessage("任务在排队阶段被取消").
			SetFinishedAt(s.now()).
			Save(ctx); err != nil {
			return nil, err
		}
	case JobStatusRunning:
		if _, err := s.client.LearningJob.Update().
			Where(learningjob.IDEQ(row.ID), learningjob.TenantIDEQ(actor.TenantID), learningjob.StatusEQ(JobStatusRunning)).
			SetCancelRequested(true).
			Save(ctx); err != nil {
			return nil, err
		}
	}
	s.audit(ctx, actor, "learning_job", "cancel", row.ID, map[string]interface{}{
		"previousStatus": row.Status,
	})
	return s.GetJob(ctx, actor.TenantID, row.ID)
}

// ---------------------------------------------------------------------------
// 候选技能
// ---------------------------------------------------------------------------

// GetCandidate 读取候选（含评价与发布阻塞项）。
func (s *Service) GetCandidate(ctx context.Context, tenantID, id int) (*CandidateResponse, error) {
	row, err := s.client.SkillCandidate.Query().
		Where(skillcandidate.IDEQ(id), skillcandidate.TenantIDEQ(tenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError("候选技能")
		}
		return nil, err
	}
	evals, err := s.client.SkillEvaluation.Query().
		Where(skillevaluation.TenantIDEQ(tenantID), skillevaluation.CandidateIDEQ(id)).
		Order(ent.Asc(skillevaluation.FieldSplit)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	resp := toCandidateResponse(row)
	resp.Evaluations = make([]EvaluationResponse, 0, len(evals))
	for _, ev := range evals {
		resp.Evaluations = append(resp.Evaluations, toEvaluationResponse(ev))
	}
	resp.EvaluationSummary = summarizeEvaluations(evals, row.CreatedBy, "")
	// 只读预览：列出除「审批人身份」外的阻塞项（审批人在 publish 时才提供）。
	resp.PublishBlockers = previewBlockers(row, evals)
	return resp, nil
}

// ListCandidates 分页列出候选。
func (s *Service) ListCandidates(ctx context.Context, tenantID int, skillCode, status string, page, pageSize int) ([]*CandidateResponse, int, error) {
	page, pageSize = normalizePagination(page, pageSize)
	q := s.client.SkillCandidate.Query().Where(skillcandidate.TenantIDEQ(tenantID))
	if code := strings.TrimSpace(skillCode); code != "" {
		q = q.Where(skillcandidate.SkillCodeEQ(code))
	}
	if st := strings.TrimSpace(status); st != "" {
		q = q.Where(skillcandidate.StatusEQ(st))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := q.Order(ent.Desc(skillcandidate.FieldCreatedAt)).
		Offset((page - 1) * pageSize).Limit(pageSize).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	out := make([]*CandidateResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, toCandidateResponse(row))
	}
	return out, total, nil
}

// RejectCandidate 人工拒绝候选。
func (s *Service) RejectCandidate(ctx context.Context, actor Actor, id int, req RejectCandidateRequest) (*CandidateResponse, error) {
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		return nil, common.NewValidationError("拒绝原因不得为空（审计需要可解释的结论）", nil)
	}
	row, err := s.client.SkillCandidate.Query().
		Where(skillcandidate.IDEQ(id), skillcandidate.TenantIDEQ(actor.TenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError("候选技能")
		}
		return nil, err
	}
	if row.Status == CandidateStatusPublished {
		return nil, common.NewStateConflictError("候选已发布，不能拒绝",
			fmt.Sprintf("candidate=%d status=%s", row.ID, row.Status))
	}
	// 发布可能在上面的快照读取之后、此处写回之前完成；把「未发布」收紧到
	// UPDATE 本身，避免并发拒绝覆盖已发布结果（API 200 但 DB 自相矛盾）。
	n, err := s.client.SkillCandidate.Update().
		Where(
			skillcandidate.IDEQ(row.ID),
			skillcandidate.TenantIDEQ(actor.TenantID),
			skillcandidate.StatusNEQ(CandidateStatusPublished),
		).
		SetStatus(CandidateStatusRejected).
		SetRejectionReason(truncate(reason, 1000)).
		SetApprovedBy(actor.Subject()).
		SetApprovedAt(s.now()).
		SetApprovalNote(truncate(reason, 1000)).
		Save(ctx)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, common.NewStateConflictError("候选已发布，不能拒绝",
			fmt.Sprintf("candidate=%d status=%s", row.ID, CandidateStatusPublished))
	}
	s.audit(ctx, actor, "skill_candidate", "reject", row.ID, map[string]interface{}{
		"reason": reason, "skillCode": row.SkillCode,
	})
	return s.GetCandidate(ctx, actor.TenantID, row.ID)
}

// PublishCandidate 发布候选技能（人工审批门禁）。
//
// 六道门禁缺一不可：
//  1. status == accepted（未被拒绝、未重复发布）
//  2. gatePassed == true（留出验证集严格提升）
//  3. 存在 test split 评价且 passed（最终对比通过）
//  4. 正文 checksum 与记录一致（防「审阅 A、发布 B」）
//  5. 审批人 ≠ 候选创建人（两人原则）
//  6. 调用方持有 ai:approve（在路由层强制）
func (s *Service) PublishCandidate(ctx context.Context, actor Actor, id int, req PublishCandidateRequest) (*CandidateResponse, error) {
	version := strings.TrimSpace(req.Version)
	if version == "" {
		return nil, common.NewValidationError("发布必须指定新版本号", nil)
	}
	approver := actor.Subject()
	if approver == "" {
		return nil, common.NewForbiddenError("缺少审批人身份，禁止发布")
	}

	row, err := s.client.SkillCandidate.Query().
		Where(skillcandidate.IDEQ(id), skillcandidate.TenantIDEQ(actor.TenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError("候选技能")
		}
		return nil, err
	}
	evals, err := s.client.SkillEvaluation.Query().
		Where(skillevaluation.TenantIDEQ(actor.TenantID), skillevaluation.CandidateIDEQ(id)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	if blockers := publishBlockers(row, evals, approver); len(blockers) > 0 {
		return nil, common.NewStateConflictError(
			"候选未满足发布条件："+strings.Join(blockers, "；"),
			fmt.Sprintf("candidate=%d", row.ID))
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := s.now()
	newVersion, err := tx.SkillVersion.Create().
		SetTenantID(actor.TenantID).
		SetSkillCode(row.SkillCode).
		SetVersion(version).
		SetContent(row.Content).
		SetChecksum(row.Checksum).
		SetStatus(VersionStatusPublished).
		SetParentVersionID(row.BaseVersionID).
		SetSourceJobID(row.JobID).
		SetCreatedBy(approver).
		Save(ctx)
	if ent.IsConstraintError(err) {
		return nil, common.NewConflictError("技能版本", fmt.Sprintf("%s@%s 已存在", row.SkillCode, version))
	}
	if err != nil {
		return nil, fmt.Errorf("publish skill version: %w", err)
	}
	// 六道门禁在事务外读快照判定，写回时必须在同一条 UPDATE 上以
	// status=accepted 做乐观锁：否则「读 accepted → 并发 RejectCandidate →
	// 本请求覆盖写 published」会把拒绝结果静默冲掉，并凭空产出已发布版本。
	// 0 行命中即状态已在窗口内改变，返回冲突并让 defer 回滚整笔（含新建版本）。
	n, err := tx.SkillCandidate.Update().
		Where(
			skillcandidate.IDEQ(row.ID),
			skillcandidate.TenantIDEQ(actor.TenantID),
			skillcandidate.StatusEQ(CandidateStatusAccepted),
		).
		SetStatus(CandidateStatusPublished).
		SetApprovedBy(approver).
		SetApprovedAt(now).
		SetApprovalNote(truncate(req.Note, 1000)).
		SetPublishedVersionID(newVersion.ID).
		SetPublishedAt(now).
		Save(ctx)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, common.NewStateConflictError(
			"候选状态在审批期间已变更，发布未生效，请刷新后重试",
			fmt.Sprintf("candidate=%d", row.ID))
	}
	s.auditTx(ctx, tx.Client(), actor, "skill_candidate", "publish", row.ID, map[string]interface{}{
		"skillCode": row.SkillCode, "version": version, "newVersionId": newVersion.ID,
		"approver": approver, "creator": row.CreatedBy, "scoreDelta": row.ScoreDelta,
	})
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetCandidate(ctx, actor.TenantID, row.ID)
}

// ---------------------------------------------------------------------------
// 内部工具
// ---------------------------------------------------------------------------

// publishBlockers 计算发布阻塞项（空 = 可发布）。
//
// 抽成纯函数是为了让「哪一条门禁没过」可被单测直接断言，而不必构造
// 一整套 HTTP 请求。发布门禁是本模块最重要的安全属性，必须有独立的可测单元。
func publishBlockers(cand *ent.SkillCandidate, evals []*ent.SkillEvaluation, approver string) []string {
	blockers := make([]string, 0, 6)
	if cand.Status != CandidateStatusAccepted {
		blockers = append(blockers, "候选状态必须为 accepted（当前 "+cand.Status+"）")
	}
	if !cand.GatePassed {
		blockers = append(blockers, "未通过留出验证集门禁")
	}
	if got := sha256Hex(cand.Content); got != cand.Checksum {
		blockers = append(blockers, "候选正文 checksum 与记录不一致（疑似被篡改）")
	}
	var testEval *ent.SkillEvaluation
	for _, ev := range evals {
		if ev.Split == SplitTest {
			testEval = ev
			break
		}
	}
	if testEval == nil {
		blockers = append(blockers, "缺少 test split 的独立评价")
	} else if !testEval.Passed {
		blockers = append(blockers, "test split 评价未通过")
	} else if testEval.CandidateScore <= testEval.BaselineScore {
		blockers = append(blockers, "test split 上候选未严格优于基线")
	}
	if approver == "" {
		blockers = append(blockers, "缺少审批人身份")
	} else if approver == cand.CreatedBy {
		blockers = append(blockers, "两人原则：审批人不得是候选创建人")
	}
	return blockers
}

// previewBlockers 是发布阻塞项的**只读预览**：不含审批人身份这一项。
// 审批人尚未给出时，无法判断两人原则，因此预览只报告候选自身的不足。
func previewBlockers(cand *ent.SkillCandidate, evals []*ent.SkillEvaluation) []string {
	// 用一个不可能等于 creator 的哨兵审批人跑同一套门禁，再剔除与审批人相关的项。
	blockers := publishBlockers(cand, evals, "\x00preview")
	// 拷贝一份返回：blockers 的底层数组属本次调用，但显式拷贝可避免调用方就地追加时
	// 意外改动发布门禁链表（后续若把预览结果与真实结果合并会踩到）。
	return append(make([]string, 0, len(blockers)), blockers...)
}

// summarizeEvaluations 汇总门禁相关结论（只读展示，不参与判定）。
func summarizeEvaluations(evals []*ent.SkillEvaluation, creator, approver string) *EvaluationSummary {
	sum := &EvaluationSummary{}
	for _, ev := range evals {
		switch ev.Split {
		case SplitVal:
			sum.HasVal = true
			sum.ValDelta = ev.ScoreDelta
		case SplitTest:
			sum.HasTest = true
			sum.TestDelta = ev.ScoreDelta
			sum.TestPassed = ev.Passed
		}
	}
	sum.GateSatisfied = sum.HasTest && sum.TestPassed && sum.TestDelta > 0
	sum.TwoPersonRuleOK = approver != "" && approver != creator
	return sum
}

func overBudget(job *ent.LearningJob, tokens, runtimeSec, cost int) bool {
	if job.BudgetMaxTokens > 0 && tokens > job.BudgetMaxTokens {
		return true
	}
	if job.BudgetMaxRuntimeSeconds > 0 && runtimeSec > job.BudgetMaxRuntimeSeconds {
		return true
	}
	if job.BudgetMaxCostMicros > 0 && cost > job.BudgetMaxCostMicros {
		return true
	}
	return false
}

func validVersionStatus(s string) bool {
	switch s {
	case VersionStatusDraft, VersionStatusCandidate, VersionStatusApproved, VersionStatusPublished, VersionStatusRetired:
		return true
	}
	return false
}

func normalizePagination(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > maxPageSize {
		pageSize = defaultPageSize
	}
	return page, pageSize
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func startedAtOrNow(existing *time.Time, now time.Time) time.Time {
	if existing == nil || existing.IsZero() {
		return now
	}
	return *existing
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// sanitizeErrorMessage 净化 Worker 上报的错误文本。
//
// Worker 是外部进程，其错误信息可能包含 provider 返回的完整请求（含 key）、
// 或工单正文。落库前做保守截断与密钥样式打码，避免把敏感内容写进控制面。
func sanitizeErrorMessage(msg string) string {
	msg = strings.TrimSpace(msg)
	lower := strings.ToLower(msg)
	for _, marker := range []string{"sk-", "bearer ", "api_key", "apikey", "authorization:"} {
		if strings.Contains(lower, marker) {
			return "worker reported a provider error (details redacted)"
		}
	}
	return msg
}

// audit 写入审计行（独立事务）。
func (s *Service) audit(ctx context.Context, actor Actor, resource, action string, id int, extra map[string]interface{}) {
	body := map[string]interface{}{"id": id}
	for k, v := range extra {
		body[k] = v
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return
	}
	text := string(raw)
	_, _ = s.client.AuditLog.Create().
		SetTenantID(actor.TenantID).
		SetUserID(actor.UserID).
		SetRequestID(actor.RequestID).
		SetIP(actor.IP).
		SetResource(resource).
		SetAction(action).
		SetPath(actor.Path).
		SetMethod(actor.Method).
		SetStatusCode(200).
		SetNillableRequestBody(&text).
		Save(ctx)
}

// auditTx 在给定事务内写审计（与业务写入同生共死）。
func (s *Service) auditTx(ctx context.Context, tx *ent.Client, actor Actor, resource, action string, id int, extra map[string]interface{}) {
	body := map[string]interface{}{"id": id}
	for k, v := range extra {
		body[k] = v
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return
	}
	text := string(raw)
	_, _ = tx.AuditLog.Create().
		SetTenantID(actor.TenantID).
		SetUserID(actor.UserID).
		SetRequestID(actor.RequestID).
		SetIP(actor.IP).
		SetResource(resource).
		SetAction(action).
		SetPath(actor.Path).
		SetMethod(actor.Method).
		SetStatusCode(200).
		SetNillableRequestBody(&text).
		Save(ctx)
}

// ---------------------------------------------------------------------------
// Mapper
// ---------------------------------------------------------------------------

func toSkillVersionResponse(row *ent.SkillVersion) *SkillVersionResponse {
	if row == nil {
		return nil
	}
	return &SkillVersionResponse{
		ID: row.ID, TenantID: row.TenantID, SkillCode: row.SkillCode, Version: row.Version,
		Content: row.Content, Checksum: row.Checksum, Status: row.Status,
		ParentVersionID: row.ParentVersionID, SourceJobID: row.SourceJobID,
		CreatedBy: row.CreatedBy, CreatedAt: formatTime(row.CreatedAt),
	}
}

func toDatasetResponse(row *ent.LearningDataset) *DatasetResponse {
	if row == nil {
		return nil
	}
	return &DatasetResponse{
		ID: row.ID, TenantID: row.TenantID, Name: row.Name, Version: row.Version,
		TaskType: row.TaskType, Source: row.Source,
		TrainCount: row.TrainCount, ValCount: row.ValCount, TestCount: row.TestCount,
		SplitManifest: row.SplitManifest, ContentChecksum: row.ContentChecksum,
		LeakageChecked: row.LeakageChecked, LeakageReport: row.LeakageReport,
		Status: row.Status, CreatedBy: row.CreatedBy, CreatedAt: formatTime(row.CreatedAt),
	}
}

func toJobResponse(row *ent.LearningJob) *JobResponse {
	if row == nil {
		return nil
	}
	resp := &JobResponse{
		ID: row.ID, TenantID: row.TenantID, DatasetID: row.DatasetID,
		BaseSkillVersionID: row.BaseSkillVersionID, SkillCode: row.SkillCode,
		Status: row.Status, IdempotencyKey: row.IdempotencyKey,
		BudgetMaxTokens: row.BudgetMaxTokens, BudgetMaxRuntimeSecond: row.BudgetMaxRuntimeSeconds,
		BudgetMaxCostMicros: row.BudgetMaxCostMicros,
		ConsumedTokens:      row.ConsumedTokens, ConsumedRuntimeSeconds: row.ConsumedRuntimeSeconds,
		ConsumedCostMicros: row.ConsumedCostMicros,
		Attempts:           row.Attempts, MaxAttempts: row.MaxAttempts,
		LeaseOwner: row.LeaseOwner, Config: row.Config,
		ErrorClass: row.ErrorClass, ErrorMessage: row.ErrorMessage,
		CancelRequested: row.CancelRequested,
		CreatedBy:       row.CreatedBy,
		CreatedAt:       formatTime(row.CreatedAt),
		UpdatedAt:       formatTime(row.UpdatedAt),
	}
	if row.LeaseExpiresAt != nil {
		resp.LeaseExpiresAt = formatTime(*row.LeaseExpiresAt)
	}
	if row.StartedAt != nil {
		resp.StartedAt = formatTime(*row.StartedAt)
	}
	if row.FinishedAt != nil {
		resp.FinishedAt = formatTime(*row.FinishedAt)
	}
	return resp
}

func toCandidateResponse(row *ent.SkillCandidate) *CandidateResponse {
	if row == nil {
		return nil
	}
	resp := &CandidateResponse{
		ID: row.ID, TenantID: row.TenantID, JobID: row.JobID,
		BaseVersionID: row.BaseVersionID, SkillCode: row.SkillCode,
		Content: row.Content, Checksum: row.Checksum, Diff: row.Diff, Status: row.Status,
		BaselineScore: row.BaselineScore, CandidateScore: row.CandidateScore,
		ScoreDelta: row.ScoreDelta, GatePassed: row.GatePassed, GateReason: row.GateReason,
		RejectionReason: row.RejectionReason, ApprovedBy: row.ApprovedBy,
		ApprovalNote: row.ApprovalNote, PublishedVersionID: row.PublishedVersionID,
		CreatedBy: row.CreatedBy, CreatedAt: formatTime(row.CreatedAt),
		UpdatedAt: formatTime(row.UpdatedAt),
	}
	if row.ApprovedAt != nil {
		resp.ApprovedAt = formatTime(*row.ApprovedAt)
	}
	if row.PublishedAt != nil {
		resp.PublishedAt = formatTime(*row.PublishedAt)
	}
	return resp
}

func toEvaluationResponse(row *ent.SkillEvaluation) EvaluationResponse {
	return EvaluationResponse{
		ID: row.ID, CandidateID: row.CandidateID, Split: row.Split,
		SampleCount: row.SampleCount, BaselineScore: row.BaselineScore,
		CandidateScore: row.CandidateScore, ScoreDelta: row.ScoreDelta,
		Metrics: row.Metrics, Passed: row.Passed, TokenCost: row.TokenCost,
		RuntimeMs: row.RuntimeMs, EvaluatorVersion: row.EvaluatorVersion,
		Detail: row.Detail, CreatedAt: formatTime(row.CreatedAt),
	}
}
