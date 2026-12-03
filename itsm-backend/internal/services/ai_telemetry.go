package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"itsm-backend/common/tenantctx"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/auditlog"
	"itsm-backend/internal/decisionbinding"
	"itsm-backend/middleware"

	"go.uber.org/zap"
)

// AITelemetryService AI 遥测指标服务。
//
// 写路径（ObserveLLMCall / SaveFeedback）：调用 aiTelemetryRepository（封装层）。
// 读路径（GetMetrics 中的 AI 调用次数）：
//   - audit_logs 已经具备 Ent schema → 走 ent.AuditLog.Query()；
//   - ai_feedbacks / ai_llm_calls 没有 Ent → 走 aiTelemetryRepository。
//
// 所有 SQL 集中在 ai_telemetry_repository.go，未来表结构变更只改一处。
//
// db / repo 双字段保留：repo 承载写/聚合方法（ObserveLLMCall/SaveFeedback/
// AggregateFeedback/CountAIAuditLogs/AggregateTenantLLMStats），db 给 ai_evaluator.go
// 的若干读路径（loadFeedbackSamples / loadPlatformStats / listFeedback / countFeedback）
// 提供直连，这些读路径不再额外拆一层 repository。
type AITelemetryService struct {
	db   *sql.DB
	repo *aiTelemetryRepository
	// skillRegistry 是可选的技能注册表读面（由 bootstrap 在服务组装阶段注入，
	// 类型为 dto.SkillMetadataSource 窄端口）。
	// 设置后，Evaluate 会把 AIScenarioEval.Kind 映射到 Skill.code/Skill.name，
	// 并额外生成 bySkill 维度的健康分；为 nil 时仍按旧"kind"维度聚合，向后兼容。
	skillRegistry dto.SkillMetadataSource
	// entClient 可选；为 nil 时 GetMetrics 的 audit_logs 聚合回退到 sql 计数。
	entClient *ent.Client
	// quota 可选（AIQuotaService）；注入后 GetMetrics 附带配额用量与成本口径。
	// 为 nil 时 metrics 不含 quota/cost 字段——是「未装配」，如实省略。
	quota *AIQuotaService
}

// NewAITelemetryService 创建 AI 遥测服务。
func NewAITelemetryService(db *sql.DB) *AITelemetryService {
	return &AITelemetryService{db: db, repo: newAITelemetryRepository(db)}
}

// SetAIQuotaService 注入配额服务（bootstrap 装配）。
func (s *AITelemetryService) SetAIQuotaService(q *AIQuotaService) {
	s.quota = q
}

// SetEntClient 注入 Ent client，供 GetMetrics 中 audit_logs 聚合使用。
func (s *AITelemetryService) SetEntClient(client *ent.Client) {
	s.entClient = client
}

// SetSkillRegistry 注入技能注册表读面（dto.SkillMetadataSource 窄端口，
// 组合根传 *skill.SkillRegistry 具体实现），使 AI 评估报告能够按 Skill 维度聚合。
// 该方法在 bootstrap 期间调用；调用后 Evaluate 输出的 bySkill 字段将包含
// Skill 元数据（code/name）与子健康分（HealthScore）。可在测试中保持 nil 以
// 验证旧契约，向后兼容。
func (s *AITelemetryService) SetSkillRegistry(reg dto.SkillMetadataSource) {
	s.skillRegistry = reg
}

// LLMObserver implements the LLMGateway Observer interface. Every gateway call
// (success, rate-limited or failed) is recorded into ai_llm_calls with the
// tenant/request attribution recovered from the call context, so that
// GetMetrics can report a tenant-scoped avg_response_time_seconds and token
// cost instead of a platform-wide constant-mixed number. Calls without a
// tenant context (system jobs, background prompts) keep tenant_id=0 and are
// excluded from tenant aggregates — honest empty beats fake attribution.
type LLMObserver struct {
	repo   *aiTelemetryRepository
	logger *zap.SugaredLogger
}

// NewLLMObserver 创建 LLM 观察者。
func NewLLMObserver(db *sql.DB, logger *zap.SugaredLogger) *LLMObserver {
	return &LLMObserver{repo: newAITelemetryRepository(db), logger: logger}
}

func (o *LLMObserver) Observe(ctx context.Context, provider string, model string, tokens int, latency time.Duration, err error) {
	success := err == nil
	tenantID, _ := tenantctx.TenantID(ctx)
	requestID, _ := middleware.RequestIDFromContext(ctx)
	// WithoutCancel：调用方超时/取消不能让观测行写不进库，但 ctx 里的
	// tenant/request 归属必须保留（旧实现用 context.Background() 丢掉了归属值）。
	writeCtx := context.WithoutCancel(ctx)
	if obsErr := o.repo.ObserveLLMCall(writeCtx, tenantID, requestID, provider, model, tokens, latency.Milliseconds(), success); obsErr != nil {
		safeLog(o.logger, "failed to record LLM call metric", "error", obsErr, "provider", provider, "tenant_id", tenantID)
	}
}

// SaveFeedback saves user feedback on AI suggestions.
//
// accepted 是 item_type='ai_audit' 专属的 accept/reject
// 决策，与 useful（操作者对答案的赞踩）解耦。其他 item_type 传 nil。
func (s *AITelemetryService) SaveFeedback(ctx context.Context, tenantID, userID int, reqID, kind, query, itemType string, itemID *int, useful bool, score *int, notes *string, accepted *bool) error {
	return s.repo.SaveFeedback(ctx, tenantID, userID, reqID, kind, query, itemType, itemID, useful, score, notes, accepted)
}

// UpdateAuditAccepted 翻转 ai_feedbacks.accepted 并绑定决策者身份。
// actorID 是做出 accept/reject 决策的用户 ID（V3.0 §10 决策绑定），
// 由 handler 从认证上下文取出传入。
// expectedFingerprint 是决策方读到的内容指纹（V3.0 §10 内容绑定）：
// 与服务端重算的当前指纹失配时拒绝决策（内容已变，须重新评估后再批）。
// 详见 repository。
func (s *AITelemetryService) UpdateAuditAccepted(ctx context.Context, tenantID int, id int64, actorID int, accepted bool, expectedFingerprint string) error {
	return s.repo.UpdateFeedbackAccepted(ctx, int64(tenantID), id, actorID, accepted, expectedFingerprint)
}

// RecordDecisionAudit 写一条服务端 AI 决策底账并返回行 ID。
//
// 与 handler 的 RecordAudit（POST /ai/audit，客户端自报 model/promptVersion）
// 相对，本方法由服务端在产出 AI 建议时调用：confidence 由调用方保证 ∈ [0,1]
// （超出按 0 处理并钳制 score），notes JSON 键名与 RecordAudit 的写读契约一致
// （camelCase，见 audit_notes_contract_test.go）。accepted 保持 NULL=未决策，
// 由操作者经 PATCH /ai/audit-logs/:id 翻转。
//
// V3.0 §10 内容绑定：suggestionBody 是**被审批的建议本体**（如摘要正文、
// 分诊结论、预测明细、调查建议动作），与 suggestion（面向读面的元数据摘要）
// 分开：前者是「批的是哪一份内容」，后者是「这条记录是什么类型」。
// suggestionBody 非空时算稳定指纹一并落库，作为「审批后内容变化须重新
// 审批」的判据（决策入口回传指纹，服务端比对失配即拒绝）。
func (s *AITelemetryService) RecordDecisionAudit(ctx context.Context, tenantID, userID int, reqID, scenario, inputRef, promptVersion, model string, confidence float64, suggestion map[string]interface{}, suggestionBody string) (int64, error) {
	if s == nil || s.repo == nil {
		return 0, fmt.Errorf("ai telemetry service not initialized")
	}
	if confidence < 0 || confidence > 1 {
		confidence = 0
	}
	notePayload := map[string]interface{}{
		"promptVersion": promptVersion,
		"model":         model,
		"confidence":    confidence,
		"suggestion":    suggestion,
		"notes":         "server-generated decision ledger",
	}
	noteBytes, err := json.Marshal(notePayload)
	if err != nil {
		return 0, fmt.Errorf("marshal ai audit notes: %w", err)
	}
	// 指纹只对**有内容**的底账计算：无内容的行保持空串，让决策入口能区分
	// 「这行没有可比对的内容」与「这行有内容且指纹相同」。
	fingerprint := ""
	if suggestionBody != "" {
		fingerprint, err = decisionbinding.ContentFingerprint(suggestionBody)
		if err != nil {
			return 0, fmt.Errorf("fingerprint ai audit suggestion body: %w", err)
		}
	}
	score := int(confidence * 100)
	return s.repo.SaveAuditLedger(ctx, tenantID, userID, reqID, scenario, inputRef, string(noteBytes), score, suggestionBody, fingerprint)
}

// AIMetrics 值类型唯一实现在 dto 包；此处保留同名别名以保持 service 包公开 API。
type AIMetrics = dto.AIMetrics

// GetMetrics retrieves AI usage metrics for a tenant.
//
// 响应固定走 AIMetrics 的 json tag：字段名由结构体定义，不会像 map[string]interface{}
// 那样在拼写漂移后让前端读到 undefined。
func (s *AITelemetryService) GetMetrics(ctx context.Context, tenantID int, lookbackDays int) (*AIMetrics, error) {
	out := &AIMetrics{}

	totalRequests, err := s.countAIAuditLogs(ctx, tenantID, lookbackDays)
	if err != nil {
		return nil, fmt.Errorf("failed to get total requests: %w", err)
	}
	out.TotalRequests = totalRequests

	feedback, err := s.repo.AggregateFeedback(ctx, tenantID, lookbackDays)
	if err != nil {
		return nil, err
	}
	out.TotalFeedback = feedback.TotalFeedback
	out.UsefulFeedback = feedback.UsefulFeedback
	if feedback.TotalFeedback > 0 {
		out.UsefulRate = float64(feedback.UsefulFeedback) / float64(feedback.TotalFeedback)
	} else {
		out.UsefulRate = 0.0
	}
	// byKind 在 repository 里是 map[string]int，转一层为 map[string]interface{}
	// 与 json 序列化兼容（int 在 JSON 序列化为 number）
	byKind := make(map[string]interface{}, len(feedback.ByKind))
	for k, v := range feedback.ByKind {
		byKind[k] = v
	}
	out.ByKind = byKind

	// Tenant-scoped LLM latency/cost from ai_llm_calls (rows attributed by
	// LLMObserver). Rows written before tenant attribution existed carry
	// tenant_id=0 and are excluded: a tenant with no attributed rows gets
	// responseTimeAvailable=false instead of another tenant's latency.
	stats, err := s.repo.AggregateTenantLLMStats(ctx, tenantID, time.Now().AddDate(0, 0, -lookbackDays))
	if err != nil {
		return nil, err
	}
	out.AvgResponseTimeSeconds = stats.AvgLatencySeconds
	out.LLMCallCount = stats.CallCount
	out.TotalTokens = stats.TotalTokens
	out.ResponseTimeAvailable = stats.CallCount > 0

	// 配额与成本（配额服务未装配时保持 nil——是「没配」，不是「零」）。
	if s.quota != nil {
		if usage, qErr := s.quota.Evaluate(ctx, tenantID); qErr == nil {
			out.Quota = usage
		}
		// 成本按同一 lookback 窗口的实际 token 用量估算，口径与上方统计一致。
		out.Cost = costPtr(s.quota.EstimateCost(int64(stats.TotalTokens)))
	}

	return out, nil
}

func costPtr(c CostEstimate) *CostEstimate { return &c }

// countAIAuditLogs 通过 Ent 在 audit_logs 中统计"近 lookbackDays 内、含 ai 动作"的条数。
// 当未注入 entClient 时回退到 aiTelemetryRepository（仅在新旧 bootstrap 共存期）。
func (s *AITelemetryService) countAIAuditLogs(ctx context.Context, tenantID, lookbackDays int) (int, error) {
	if s.entClient != nil {
		since := time.Now().AddDate(0, 0, -lookbackDays)
		return s.entClient.AuditLog.Query().
			Where(
				auditlog.TenantIDEQ(tenantID),
				auditlog.ActionContains("ai"),
				auditlog.CreatedAtGTE(since),
			).
			Count(ctx)
	}
	if s.repo == nil {
		return 0, fmt.Errorf("ai telemetry repository not initialised")
	}
	return s.repo.CountAIAuditLogs(ctx, tenantID, lookbackDays)
}
