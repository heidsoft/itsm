// Package learning 是 Agent Learning Plane 的控制面（批次 A）。
//
// 职责边界（与 Python Worker 的分工是硬边界，不是建议）：
//
//   - Go 负责：租户隔离、不可变版本、数据集泄漏校验、任务幂等/预算/租约、
//     候选 Diff 与评价结果持久化、**发布审批门禁**、审计。
//   - Python Worker 负责：SkillOpt 算法执行（rollout / reflect / update /
//     evaluate），只通过本包暴露的 HTTP 契约读任务、上报进度与结果。
//
// 为什么算法不放在 Go：SkillOpt 是 Python 生态（openai/yaml/numpy），在 Go 里
// 重写等于维护第二套实现；而控制面（谁能跑、能花多少、能不能发布）必须在
// Go 侧收口，因为那是权限与审计的真源。两边只交换「任务 + 候选 + 评价」三类
// 数据，Worker 无权直接写技能注册表。
//
// 安全基线（本包全部强制）：
//  1. 任何查询都带 tenant_id；跨租户一律 404（不暴露存在性）。
//  2. 技能版本正文不可变：无更新入口，读取时校验 checksum。
//  3. 训练任务幂等：同 (tenant, idempotencyKey) 返回既有任务。
//  4. 预算三重上限（token/时长/金额），超限由服务层判 failed。
//  5. 发布必须 gate 通过 + test split 评价通过 + ai:approve + 两人原则。
//  6. 候选正文校验 checksum 后才能发布，防「审阅的是 A、发布的是 B」。
package learning

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"itsm-backend/common"
)

// ---------------------------------------------------------------------------
// 状态与枚举
// ---------------------------------------------------------------------------

// 任务状态。唯一所有者是本域 service；Handler 不得自行改写。
const (
	JobStatusPending   = "pending"
	JobStatusRunning   = "running"
	JobStatusSucceeded = "succeeded"
	JobStatusFailed    = "failed"
	JobStatusCancelled = "cancelled"
)

// 候选状态。
const (
	CandidateStatusProposed   = "proposed"
	CandidateStatusEvaluating = "evaluating"
	CandidateStatusAccepted   = "accepted"
	CandidateStatusRejected   = "rejected"
	CandidateStatusPublished  = "published"
)

// 技能版本状态。
const (
	VersionStatusDraft     = "draft"
	VersionStatusCandidate = "candidate"
	VersionStatusApproved  = "approved"
	VersionStatusPublished = "published"
	VersionStatusRetired   = "retired"
)

// 数据集状态。
const (
	DatasetStatusDraft    = "draft"
	DatasetStatusReady    = "ready"
	DatasetStatusArchived = "archived"
)

// 评价切分。train 只用于训练，val 用于门禁选择，test 用于最终对比。
const (
	SplitTrain = "train"
	SplitVal   = "val"
	SplitTest  = "test"
)

// ---------------------------------------------------------------------------
// 预算与租约策略（硬上限，不可由请求体突破）
// ---------------------------------------------------------------------------

const (
	// defaultBudgetTokens 默认 token 预算。取值参考一次小规模 SkillOpt 运行：
	// 数百次目标模型调用 + 数十次优化器调用，单次平均 < 1k token。
	defaultBudgetTokens = 500_000
	// maxBudgetTokens 硬上限。请求超过它直接 400，而不是「按上限截断」——
	// 截断会让调用方以为自己的预算被采纳了。
	maxBudgetTokens = 2_000_000

	defaultBudgetRuntimeSeconds = 1_800
	maxBudgetRuntimeSeconds     = 7_200

	defaultBudgetCostMicros = 2_000_000 // $2
	maxBudgetCostMicros     = 5_000_000 // $5

	// 租约：Worker 必须在到期前 heartbeat，否则任务可被其他 Worker 抢占。
	defaultLeaseSeconds = 300
	minLeaseSeconds     = 30
	maxLeaseSeconds     = 3_600

	defaultMaxAttempts = 3
	maxMaxAttempts     = 10

	// 分页上限沿用平台口径。
	defaultPageSize = 20
	maxPageSize     = 100
)

// Budget 是训练任务的预算上限（请求体）。
type Budget struct {
	MaxTokens         int `json:"maxTokens"`
	MaxRuntimeSeconds int `json:"maxRuntimeSeconds"`
	MaxCostMicros     int `json:"maxCostMicros"`
}

// normalize 填充默认值并校验硬上限。
//
// 负数是调用方错误（不是「用默认值」）：把 -1 当成「不限」会让预算机制
// 在最需要它的地方失效。因此负数一律拒绝。
func (b Budget) normalize() (Budget, error) {
	out := b
	if out.MaxTokens < 0 || out.MaxRuntimeSeconds < 0 || out.MaxCostMicros < 0 {
		return out, common.NewValidationError("预算不得为负数", nil)
	}
	if out.MaxTokens == 0 {
		out.MaxTokens = defaultBudgetTokens
	}
	if out.MaxRuntimeSeconds == 0 {
		out.MaxRuntimeSeconds = defaultBudgetRuntimeSeconds
	}
	if out.MaxCostMicros == 0 {
		out.MaxCostMicros = defaultBudgetCostMicros
	}
	if out.MaxTokens > maxBudgetTokens {
		return out, common.NewValidationError(
			fmt.Sprintf("token 预算超过硬上限 %d", maxBudgetTokens), nil)
	}
	if out.MaxRuntimeSeconds > maxBudgetRuntimeSeconds {
		return out, common.NewValidationError(
			fmt.Sprintf("运行时长预算超过硬上限 %d 秒", maxBudgetRuntimeSeconds), nil)
	}
	if out.MaxCostMicros > maxBudgetCostMicros {
		return out, common.NewValidationError(
			fmt.Sprintf("金额预算超过硬上限 %d 微美元", maxBudgetCostMicros), nil)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// 技能版本
// ---------------------------------------------------------------------------

// CreateSkillVersionRequest 注册一条不可变技能版本。
type CreateSkillVersionRequest struct {
	SkillCode       string `json:"skillCode" binding:"required"`
	Version         string `json:"version" binding:"required"`
	Content         string `json:"content" binding:"required"`
	ParentVersionID int    `json:"parentVersionId"`
	Status          string `json:"status"`
}

// SkillVersionResponse 技能版本对外视图。
type SkillVersionResponse struct {
	ID              int    `json:"id"`
	TenantID        int    `json:"tenantId"`
	SkillCode       string `json:"skillCode"`
	Version         string `json:"version"`
	Content         string `json:"content"`
	Checksum        string `json:"checksum"`
	Status          string `json:"status"`
	ParentVersionID int    `json:"parentVersionId"`
	SourceJobID     int    `json:"sourceJobId"`
	CreatedBy       string `json:"createdBy"`
	CreatedAt       string `json:"createdAt"`
}

// ---------------------------------------------------------------------------
// 数据集
// ---------------------------------------------------------------------------

// CreateDatasetRequest 注册数据集。
//
// SplitManifest 的值是**条目指纹**（客户端对 item 规范化后取 SHA-256）。
// 服务端不接触原始工单正文，因此泄漏校验可以在不落敏感数据的前提下完成。
type CreateDatasetRequest struct {
	Name          string              `json:"name" binding:"required"`
	Version       string              `json:"version" binding:"required"`
	TaskType      string              `json:"taskType"`
	Source        string              `json:"source"`
	SplitManifest map[string][]string `json:"splitManifest" binding:"required"`
}

// DatasetResponse 数据集对外视图。
type DatasetResponse struct {
	ID              int                 `json:"id"`
	TenantID        int                 `json:"tenantId"`
	Name            string              `json:"name"`
	Version         string              `json:"version"`
	TaskType        string              `json:"taskType"`
	Source          string              `json:"source"`
	TrainCount      int                 `json:"trainCount"`
	ValCount        int                 `json:"valCount"`
	TestCount       int                 `json:"testCount"`
	SplitManifest   map[string][]string `json:"splitManifest"`
	ContentChecksum string              `json:"contentChecksum"`
	LeakageChecked  bool                `json:"leakageChecked"`
	LeakageReport   string              `json:"leakageReport"`
	Status          string              `json:"status"`
	CreatedBy       string              `json:"createdBy"`
	CreatedAt       string              `json:"createdAt"`
}

// ---------------------------------------------------------------------------
// 训练任务
// ---------------------------------------------------------------------------

// CreateJobRequest 创建训练任务。
type CreateJobRequest struct {
	DatasetID          int                    `json:"datasetId" binding:"required"`
	BaseSkillVersionID int                    `json:"baseSkillVersionId" binding:"required"`
	IdempotencyKey     string                 `json:"idempotencyKey" binding:"required"`
	Budget             Budget                 `json:"budget"`
	Config             map[string]interface{} `json:"config"`
	MaxAttempts        int                    `json:"maxAttempts"`
}

// JobResponse 训练任务对外视图。
type JobResponse struct {
	ID                     int                    `json:"id"`
	TenantID               int                    `json:"tenantId"`
	DatasetID              int                    `json:"datasetId"`
	BaseSkillVersionID     int                    `json:"baseSkillVersionId"`
	SkillCode              string                 `json:"skillCode"`
	Status                 string                 `json:"status"`
	IdempotencyKey         string                 `json:"idempotencyKey"`
	BudgetMaxTokens        int                    `json:"budgetMaxTokens"`
	BudgetMaxRuntimeSecond int                    `json:"budgetMaxRuntimeSeconds"`
	BudgetMaxCostMicros    int                    `json:"budgetMaxCostMicros"`
	ConsumedTokens         int                    `json:"consumedTokens"`
	ConsumedRuntimeSeconds int                    `json:"consumedRuntimeSeconds"`
	ConsumedCostMicros     int                    `json:"consumedCostMicros"`
	Attempts               int                    `json:"attempts"`
	MaxAttempts            int                    `json:"maxAttempts"`
	LeaseOwner             string                 `json:"leaseOwner"`
	LeaseExpiresAt         string                 `json:"leaseExpiresAt,omitempty"`
	Config                 map[string]interface{} `json:"config"`
	ErrorClass             string                 `json:"errorClass"`
	ErrorMessage           string                 `json:"errorMessage"`
	CancelRequested        bool                   `json:"cancelRequested"`
	StartedAt              string                 `json:"startedAt,omitempty"`
	FinishedAt             string                 `json:"finishedAt,omitempty"`
	CreatedBy              string                 `json:"createdBy"`
	CreatedAt              string                 `json:"createdAt"`
	UpdatedAt              string                 `json:"updatedAt"`
}

// ClaimJobRequest Worker 抢占任务。
type ClaimJobRequest struct {
	WorkerID     string `json:"workerId" binding:"required"`
	LeaseSeconds int    `json:"leaseSeconds"`
}

// HeartbeatRequest Worker 上报累计消耗。
//
// 传累计值而不是增量：增量在重试/重放时会重复累加，累计值是幂等的
// （取 max 后写入），这是让「预算」在不可靠网络上仍然可信的前提。
type HeartbeatRequest struct {
	WorkerID               string `json:"workerId" binding:"required"`
	ConsumedTokens         int    `json:"consumedTokens"`
	ConsumedRuntimeSeconds int    `json:"consumedRuntimeSeconds"`
	ConsumedCostMicros     int    `json:"consumedCostMicros"`
	LeaseSeconds           int    `json:"leaseSeconds"`
}

// EvaluationInput 单个 split 的评价结果（Worker 上报）。
type EvaluationInput struct {
	Split            string             `json:"split" binding:"required"`
	SampleCount      int                `json:"sampleCount"`
	BaselineScore    float64            `json:"baselineScore"`
	CandidateScore   float64            `json:"candidateScore"`
	Metrics          map[string]float64 `json:"metrics"`
	Passed           bool               `json:"passed"`
	TokenCost        int                `json:"tokenCost"`
	RuntimeMs        int                `json:"runtimeMs"`
	EvaluatorVersion string             `json:"evaluatorVersion"`
	Detail           string             `json:"detail"`
}

// CompleteJobRequest Worker 完成任务并提交候选。
type CompleteJobRequest struct {
	WorkerID         string            `json:"workerId" binding:"required"`
	CandidateContent string            `json:"candidateContent" binding:"required"`
	Diff             string            `json:"diff"`
	BaselineScore    float64           `json:"baselineScore"`
	CandidateScore   float64           `json:"candidateScore"`
	GatePassed       bool              `json:"gatePassed"`
	GateReason       string            `json:"gateReason"`
	Evaluations      []EvaluationInput `json:"evaluations"`
}

// FailJobRequest Worker 上报失败。
type FailJobRequest struct {
	WorkerID     string `json:"workerId" binding:"required"`
	ErrorClass   string `json:"errorClass" binding:"required"`
	ErrorMessage string `json:"errorMessage"`
}

// ---------------------------------------------------------------------------
// 候选技能
// ---------------------------------------------------------------------------

// CandidateResponse 候选技能对外视图（含 Diff，供人工审阅）。
type CandidateResponse struct {
	ID                 int                      `json:"id"`
	TenantID           int                      `json:"tenantId"`
	JobID              int                      `json:"jobId"`
	BaseVersionID      int                      `json:"baseVersionId"`
	SkillCode          string                   `json:"skillCode"`
	Content            string                   `json:"content"`
	Checksum           string                   `json:"checksum"`
	Diff               string                   `json:"diff"`
	Status             string                   `json:"status"`
	BaselineScore      float64                  `json:"baselineScore"`
	CandidateScore     float64                  `json:"candidateScore"`
	ScoreDelta         float64                  `json:"scoreDelta"`
	GatePassed         bool                     `json:"gatePassed"`
	GateReason         string                   `json:"gateReason"`
	RejectionReason    string                   `json:"rejectionReason"`
	ApprovedBy         string                   `json:"approvedBy"`
	ApprovedAt         string                   `json:"approvedAt,omitempty"`
	ApprovalNote       string                   `json:"approvalNote"`
	PublishedVersionID int                      `json:"publishedVersionId"`
	PublishedAt        string                   `json:"publishedAt,omitempty"`
	CreatedBy          string                   `json:"createdBy"`
	CreatedAt          string                   `json:"createdAt"`
	UpdatedAt          string                   `json:"updatedAt"`
	Evaluations        []EvaluationResponse     `json:"evaluations,omitempty"`
	PublishBlockers    []string                 `json:"publishBlockers,omitempty"`
	EvaluationSummary  *EvaluationSummary       `json:"evaluationSummary,omitempty"`
}

// EvaluationSummary 是发布门禁所依赖的聚合结论。
type EvaluationSummary struct {
	HasVal          bool    `json:"hasVal"`
	HasTest         bool    `json:"hasTest"`
	ValDelta        float64 `json:"valDelta"`
	TestDelta       float64 `json:"testDelta"`
	TestPassed      bool    `json:"testPassed"`
	GateSatisfied   bool    `json:"gateSatisfied"`
	TwoPersonRuleOK bool    `json:"twoPersonRuleOk"`
}

// EvaluationResponse 单个 split 的评价视图。
type EvaluationResponse struct {
	ID               int                `json:"id"`
	CandidateID      int                `json:"candidateId"`
	Split            string             `json:"split"`
	SampleCount      int                `json:"sampleCount"`
	BaselineScore    float64            `json:"baselineScore"`
	CandidateScore   float64            `json:"candidateScore"`
	ScoreDelta       float64            `json:"scoreDelta"`
	Metrics          map[string]float64 `json:"metrics"`
	Passed           bool               `json:"passed"`
	TokenCost        int                `json:"tokenCost"`
	RuntimeMs        int                `json:"runtimeMs"`
	EvaluatorVersion string             `json:"evaluatorVersion"`
	Detail           string             `json:"detail"`
	CreatedAt        string             `json:"createdAt"`
}

// RejectCandidateRequest 拒绝候选。
type RejectCandidateRequest struct {
	Reason string `json:"reason" binding:"required"`
}

// PublishCandidateRequest 发布候选（人工审批通过后）。
type PublishCandidateRequest struct {
	Version string `json:"version" binding:"required"`
	Note    string `json:"note"`
}

// ---------------------------------------------------------------------------
// 工具函数
// ---------------------------------------------------------------------------

// sha256Hex 计算内容摘要。
func sha256Hex(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// normalizeSplitManifest 规范化指纹：去空白、转小写、排序、去重检查。
//
// 小写化是刻意的：同一 item 以 `ABC` 和 `abc` 出现时，若按原样比较会被判为
// 不重叠，从而把泄漏放过去。指纹本应是十六进制摘要，小写化不损失信息。
func normalizeSplitManifest(in map[string][]string) (map[string][]string, error) {
	out := map[string][]string{SplitTrain: {}, SplitVal: {}, SplitTest: {}}
	for rawSplit, items := range in {
		split := strings.ToLower(strings.TrimSpace(rawSplit))
		if split != SplitTrain && split != SplitVal && split != SplitTest {
			return nil, common.NewValidationError(
				fmt.Sprintf("未知的数据集切分 %q（只允许 train/val/test）", rawSplit), nil)
		}
		seen := make(map[string]struct{}, len(items))
		normalized := make([]string, 0, len(items))
		for _, item := range items {
			fp := strings.ToLower(strings.TrimSpace(item))
			if fp == "" {
				continue
			}
			if _, dup := seen[fp]; dup {
				return nil, common.NewValidationError(
					fmt.Sprintf("%s 切分内存在重复条目指纹 %s", split, fp), nil)
			}
			seen[fp] = struct{}{}
			normalized = append(normalized, fp)
		}
		sort.Strings(normalized)
		out[split] = normalized
	}
	if len(out[SplitTrain]) == 0 {
		return nil, common.NewValidationError("训练集不得为空", nil)
	}
	if len(out[SplitVal]) == 0 {
		return nil, common.NewValidationError("验证集不得为空（门禁需要留出集）", nil)
	}
	if len(out[SplitTest]) == 0 {
		return nil, common.NewValidationError("测试集不得为空（最终对比需要留出集）", nil)
	}
	return out, nil
}

// checkLeakage 校验 train/val/test 两两互斥。
//
// 返回交集明细而不是 bool：运维需要知道「哪几条重叠」才能修数据。
// 明细里只出现指纹前缀（12 字符）——指纹本身不敏感，但完整列表会把
// 一次校验失败变成一屏噪音。
func checkLeakage(manifest map[string][]string) (bool, string) {
	toSet := func(items []string) map[string]struct{} {
		m := make(map[string]struct{}, len(items))
		for _, it := range items {
			m[it] = struct{}{}
		}
		return m
	}
	pairs := [][2]string{
		{SplitTrain, SplitVal},
		{SplitTrain, SplitTest},
		{SplitVal, SplitTest},
	}
	var problems []string
	for _, pair := range pairs {
		a, b := toSet(manifest[pair[0]]), toSet(manifest[pair[1]])
		var overlap []string
		for fp := range a {
			if _, ok := b[fp]; ok {
				overlap = append(overlap, shortFP(fp))
			}
		}
		if len(overlap) > 0 {
			sort.Strings(overlap)
			if len(overlap) > 10 {
				overlap = overlap[:10]
			}
			problems = append(problems,
				fmt.Sprintf("%s∩%s=%d 条（示例 %s）", pair[0], pair[1], len(overlap), strings.Join(overlap, ",")))
		}
	}
	if len(problems) == 0 {
		return true, "train/val/test 两两互斥"
	}
	return false, "数据集泄漏：" + strings.Join(problems, "; ")
}

// shortFP 截断指纹用于展示。
func shortFP(fp string) string {
	if len(fp) <= 12 {
		return fp
	}
	return fp[:12]
}

// contentChecksum 计算数据集内容摘要（三份指纹合并排序后的 SHA-256）。
func contentChecksum(manifest map[string][]string) string {
	var all []string
	for _, split := range []string{SplitTrain, SplitVal, SplitTest} {
		for _, fp := range manifest[split] {
			all = append(all, split+":"+fp)
		}
	}
	sort.Strings(all)
	return sha256Hex(strings.Join(all, "\n"))
}

// formatTime 统一时间输出；零值返回空串（前端据此显示「未开始」）。
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}
