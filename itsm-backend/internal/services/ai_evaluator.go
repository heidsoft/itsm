package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
)

// ==================== AI 评估器 ====================
// 基于 ai_feedbacks（用户对 AI 建议的 useful/score=confidence×100 标签）与
// ai_llm_calls（平台级 LLM 调用观测）输出评估报告：
//   - 按场景(kind)的有用率与平均置信度
//   - 按 Skill（skillCode）聚合的有用率与健康分（与 byScenario 一致，但走 Skill 标识）
//   - 置信度校准：将 confidence 分桶，比较每桶有用率与桶中点，量化“高置信≠被接受”的偏差
//   - 平台级 LLM 成功率与延迟
//
// 时间边界由 Go 计算后以参数传入，SQL 不依赖 NOW()/INTERVAL，保证 sqlite 测试可用。

const (
	auditBucketCount = 5
)

// AIEvaluationReport 是 /api/v1/ai/evaluation 的返回契约（camelCase）。
//
// 字段兼容性说明：
//   - ByScenario 保留为旧契约，内部字段已扩展 SkillCode / SkillName。
//   - BySkill 是新字段，结构与 ByScenario 一致，便于前端按"技能"维度渲染。
//   - BySkillAlias 是 ByScenario 的反别名（统一返回两个字段，前端可任选）。
//   - 旧 kind 字段（如 "triage"）会通过 scenarioToSkillCode 映射到 ai.triage。

// AIScenarioEval 单个 AI 场景（triage/summarize/analyze/rag_search/...）的评估。
//
// 字段兼容性：保留 Kind（字段名同前），并新增 SkillCode / SkillName。
// 旧"triage" → 新"ai.triage"由 scenarioToSkillCode 推导。

// AISkillEval 按 Skill 维度的评估（来自 SkillRegistry 的 SkillEntity）。
//
// 与 AIScenarioEval 的区别：
//   - 字段名固定为 SkillCode（不再保留 Kind）；
//   - 增加 HealthScore 字段，按 manifest.eval.successThreshold 与校准误差
//     给出 0-100 的子健康分；
//   - 配合 AIEvaluationReport.HealthScore 形成"总-分"健康分。

// AICalibrationBucket 置信度分桶：中点=桶内置信度均值（评分校准的目标值），
// CalibrationError = |实际有用率 - 中点|，越小说明置信度越可信。

// LLMPlatformStats 平台级 LLM 调用统计（ai_llm_calls，无租户维度）。

// AI 评估/审计值类型已下沉 dto；同名别名保持调用点零改动。
type (
	AIEvaluationReport  = dto.AIEvaluationReport
	AIScenarioEval      = dto.AIScenarioEval
	AISkillEval         = dto.AISkillEval
	AICalibrationBucket = dto.AICalibrationBucket
	LLMPlatformStats    = dto.LLMPlatformStats
	AIAuditEntry        = dto.AIAuditEntry
)

// scenarioToSkillCode 把旧"kind"（scenarios）映射到 Skill 标识。
//
// 映射规则：
//   - "triage"          → "ai.triage"
//   - "summarize"       → "ai.summarize"
//   - "analyze"         → "ai.analyze"
//   - "rag_search"      → "ai.knowledge_search"
//   - "chat"            → "ai.chat"
//   - "analytics"       → "ai.analytics"
//   - "prediction"      → "ai.trend_prediction"
//   - "create_ticket"   → "ai.create_ticket"
//   - "agent_tool"      → "ai.agent_tool"
//   - "metrics"         → "ai.metrics"
//   - "feedback"        → "ai.feedback"
//   - 其它              → "ai." + 原 kind（兼容未来扩展）
func scenarioToSkillCode(kind string) string {
	switch kind {
	case "triage":
		return "ai.triage"
	case "summarize":
		return "ai.summarize"
	case "analyze":
		return "ai.analyze"
	case "rag_search":
		return "ai.knowledge_search"
	case "chat":
		return "ai.chat"
	case "analytics":
		return "ai.analytics"
	case "prediction":
		return "ai.trend_prediction"
	case "create_ticket":
		return "ai.create_ticket"
	case "agent_tool":
		return "ai.agent_tool"
	case "metrics":
		return "ai.metrics"
	case "feedback":
		return "ai.feedback"
	}
	if kind == "" {
		return ""
	}
	return "ai." + kind
}

const minHealthDecisions = 10

// Evaluate 输出租户在 lookbackDays 窗口内的 AI 评估报告。
func (s *AITelemetryService) Evaluate(ctx context.Context, tenantID int, lookbackDays int) (*AIEvaluationReport, error) {
	if lookbackDays <= 0 {
		lookbackDays = 30
	}
	since := time.Now().AddDate(0, 0, -lookbackDays)
	report := &AIEvaluationReport{
		GeneratedAt:           time.Now().Format(time.RFC3339),
		LookbackDays:          lookbackDays,
		MinHealthDecisions:    minHealthDecisions,
		ConfidenceCalibration: make([]AICalibrationBucket, 0, auditBucketCount),
		ByScenario:            make([]AIScenarioEval, 0),
		BySkill:               make([]AISkillEval, 0),
	}

	// 1) 窗口内所有反馈样本（含审计记录），一次取回后在内存聚合，保证跨库兼容。
	rows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(useful, false), COALESCE(score, 0), COALESCE(kind, ''), COALESCE(item_type, ''), accepted
		FROM ai_feedbacks
		WHERE tenant_id = $1 AND created_at >= $2
	`, tenantID, since)
	if err != nil {
		return nil, fmt.Errorf("failed to load feedback samples: %w", err)
	}
	defer rows.Close()

	type sample struct {
		useful   bool
		score    int
		kind     string
		itemType string
		accepted sql.NullBool
	}
	var samples []sample
	for rows.Next() {
		var s sample
		if err := rows.Scan(&s.useful, &s.score, &s.kind, &s.itemType, &s.accepted); err != nil {
			return nil, fmt.Errorf("failed to scan feedback sample: %w", err)
		}
		samples = append(samples, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed iterating feedback samples: %w", err)
	}

	if len(samples) == 0 {
		// 无反馈时保留空采纳率和健康分，前端展示空态。
		report.Platform = s.loadPlatformStats(ctx, lookbackDays)
		return report, nil
	}
	report.HasData = true
	report.TotalFeedback = len(samples)

	var overall kindAgg
	byKind := map[string]*kindAgg{}
	bySkillCode := map[string]*kindAgg{}
	for _, smp := range samples {
		isAudit := smp.itemType == "ai_audit"
		overall.record(smp.useful, smp.score, isAudit, smp.accepted)
		recordEvaluationSample(byKind, smp.kind, smp.useful, smp.score, isAudit, smp.accepted)
		if code := scenarioToSkillCode(smp.kind); code != "" {
			recordEvaluationSample(bySkillCode, code, smp.useful, smp.score, isAudit, smp.accepted)
		}
	}
	report.UsefulRate = round4(float64(overall.usefulCount) / float64(overall.count))
	report.AvgConfidence = round4(float64(overall.scoreSum) / float64(overall.count) / 100)
	report.AIDecisionMetrics = overall.decisions()

	// 3) 按场景分解。每个 AIScenarioEval 同时填上 SkillCode（来自
	// scenarioToSkillCode 的稳定映射），与 SkillName（如果 SkillRegistry 已注入）。
	for kind, agg := range byKind {
		scenario := AIScenarioEval{
			Kind:              kind,
			AIDecisionMetrics: agg.decisions(),
			SkillCode:         scenarioToSkillCode(kind),
			Count:             agg.count,
			UsefulRate:        round4(float64(agg.usefulCount) / float64(agg.count)),
			AvgConfidence:     round4(float64(agg.scoreSum) / float64(agg.count) / 100.0),
		}
		if scenario.SkillCode != "" && s.skillRegistry != nil {
			if sk, err := s.skillRegistry.Get(scenario.SkillCode); err == nil {
				scenario.SkillName = sk.Name()
			}
		}
		report.ByScenario = append(report.ByScenario, scenario)
	}
	sortScenariosByCount(report.ByScenario)

	// 4) 按 Skill 维度分解。
	//	与 byScenario 互为同构表达，但 key 固定为 skill.code。
	//	HealthScore 子分 = usefulRate*40 + acceptedRate*30 + (1.0 - |usefulRate-avgConfidence|)*30
	//	  即"用户满意度" 40 + "被采纳度" 30 + "置信度校准" 30。
	//	IsPilot 由 SkillRegistry 注入；未注入时按 false 输出，保留稳定字段。
	report.BySkill = make([]AISkillEval, 0, len(bySkillCode))
	for code, agg := range bySkillCode {
		skill := AISkillEval{
			SkillCode:         code,
			Count:             agg.count,
			UsefulRate:        round4(float64(agg.usefulCount) / float64(agg.count)),
			AIDecisionMetrics: agg.decisions(),
			AvgConfidence:     round4(float64(agg.scoreSum) / float64(agg.count) / 100.0),
		}
		if agg.acceptedCount+agg.rejectedCount >= minHealthDecisions {
			calibrationError := absFloat(skill.UsefulRate - skill.AvgConfidence)
			score := round4(skill.UsefulRate*40 + *skill.AcceptedRate*30 + (1-calibrationError)*30)
			skill.HealthScore = &score
		}
		// 名称 / IsPilot 由 SkillRegistry 注入。
		if s.skillRegistry != nil {
			if sk, err := s.skillRegistry.Get(code); err == nil {
				skill.SkillName = sk.Name()
				skill.IsPilot = strings.EqualFold(sk.Manifest().Category, "pilot")
			}
		}
		report.BySkill = append(report.BySkill, skill)
	}
	sortSkillsByCount(report.BySkill)

	// 5) 置信度校准：score(0-100) 均分为 5 桶，比较桶内有用率与置信度中点。
	bucketAggs := make([]*calibrationAgg, auditBucketCount)
	for i := range bucketAggs {
		bucketAggs[i] = &calibrationAgg{}
	}
	for _, smp := range samples {
		idx := smp.score / 20
		if idx < 0 {
			idx = 0
		}
		if idx >= auditBucketCount {
			idx = auditBucketCount - 1
		}
		bucketAggs[idx].count++
		bucketAggs[idx].usefulCount += boolToInt(smp.useful)
		bucketAggs[idx].scoreSum += smp.score
	}
	for i, agg := range bucketAggs {
		low := i * 20
		high := low + 20
		bucket := AICalibrationBucket{
			Bucket:   fmt.Sprintf("%d-%d%%", low, high),
			Midpoint: float64(low+high) / 2.0 / 100.0,
			Count:    agg.count,
		}
		if agg.count > 0 {
			usefulRate := float64(agg.usefulCount) / float64(agg.count)
			bucket.UsefulRate = round4(usefulRate)
			bucket.CalibrationError = round4(absFloat(usefulRate - bucket.Midpoint))
		}
		report.ConfidenceCalibration = append(report.ConfidenceCalibration, bucket)
	}

	// 6) 健康分（0-100）：有用率 40% + 被采纳率 30% + LLM 成功率 30%。
	report.Platform = s.loadPlatformStats(ctx, lookbackDays)
	if overall.acceptedCount+overall.rejectedCount >= minHealthDecisions {
		score := round4(report.UsefulRate*40 + *report.AcceptedRate*30 + report.Platform.SuccessRate*30)
		report.HealthScore = &score
	}
	return report, nil
}

// loadPlatformStats 读取平台级 LLM 调用统计（成功率和平均延迟）。
func (s *AITelemetryService) loadPlatformStats(ctx context.Context, lookbackDays int) LLMPlatformStats {
	since := time.Now().AddDate(0, 0, -lookbackDays)
	stats := LLMPlatformStats{}
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(AVG(CASE WHEN success THEN 1 ELSE 0 END), 0), COALESCE(AVG(latency_ms), 0)
		FROM ai_llm_calls
		WHERE created_at >= $1
	`, since).Scan(&stats.LLMCallCount, &stats.SuccessRate, &stats.AvgLatencyMs)
	if err != nil {
		// 平台统计失败不阻塞评估报告主体。
		return stats
	}
	stats.SuccessRate = round4(stats.SuccessRate)
	stats.AvgLatencyMs = round2(stats.AvgLatencyMs)
	return stats
}

// ==================== AI 审计日志查询 ====================

// AIAuditEntry 是 /api/v1/ai/audit-logs 列表项（camelCase）。
// notes 字段为 JSON（promptVersion/model/confidence/suggestion/notes），
// 由 RecordAudit 写入 ai_feedbacks.notes，此处解析为结构化字段。

// ListAuditLogs 分页查询租户的 AI 审计记录（item_type='ai_audit'）。
// 保持历史签名（非 HTTP 调用方/内部聚合沿用租户全量视图）；HTTP 读面收口
// 走 ListAuditLogsForUser，按 ownerUserID 收窄到本人。
// kind 过滤通过占位符参数化，查询骨架为固定字符串，不拼接用户输入。
func (s *AITelemetryService) ListAuditLogs(ctx context.Context, tenantID int, page, pageSize int, kind string, lookbackDays int) ([]AIAuditEntry, int, error) {
	return s.listAuditLogs(ctx, tenantID, 0, page, pageSize, kind, lookbackDays)
}

// ListAuditLogsForUser 是 /api/v1/ai/audit-logs 的读面收口入口。
// ownerUserID > 0 时只返回该用户自己产生的审计行（SQL 层收窄，total 同步收窄，
// 不是查全量后在内存里丢弃——后者会让分页与 total 口径分叉，且他人正文已经
// 越过 DB 边界进了进程）。ownerUserID=0 表示不按发起人过滤（管理视图/内部调用）。
//
// 收窄谓词写成 `AND ($N = 0 OR user_id = $N)` 并整体参数化：ownerUserID 来自
// 认证上下文（int），不接受用户输入拼接；0 值让同一条 SQL 兼容两种视图，
// 避免为两种口径维护两套骨架而漂移。
func (s *AITelemetryService) ListAuditLogsForUser(ctx context.Context, tenantID, ownerUserID int, page, pageSize int, kind string, lookbackDays int) ([]AIAuditEntry, int, error) {
	return s.listAuditLogs(ctx, tenantID, ownerUserID, page, pageSize, kind, lookbackDays)
}

// listAuditLogs 是两种视图共用的唯一查询实现。
func (s *AITelemetryService) listAuditLogs(ctx context.Context, tenantID, ownerUserID int, page, pageSize int, kind string, lookbackDays int) ([]AIAuditEntry, int, error) {
	// 页长只有 common 一个所有者：这里只兜非 HTTP 调用方，不再自建 20/200 字面量。
	page, pageSize = common.ValidatePagination(page, pageSize)
	if lookbackDays <= 0 {
		lookbackDays = 90
	}
	since := time.Now().AddDate(0, 0, -lookbackDays)

	// owner 过滤占位符位置：无 kind 时 $3，有 kind 时 $4（kind 占用 $3）。
	const ownerPred = " AND ($3 = 0 OR user_id = $3)"
	const ownerPredKind = " AND ($4 = 0 OR user_id = $4)"
	countSQL := "SELECT COUNT(*) FROM ai_feedbacks WHERE tenant_id = $1 AND item_type = 'ai_audit' AND created_at >= $2" + ownerPred
	countSQLKind := "SELECT COUNT(*) FROM ai_feedbacks WHERE tenant_id = $1 AND item_type = 'ai_audit' AND created_at >= $2 AND kind = $3" + ownerPredKind
	colsSQL := "SELECT id, created_at, tenant_id, user_id, request_id, kind, COALESCE(query, ''), accepted, COALESCE(score, 0), COALESCE(notes, ''), decided_by, decided_at, COALESCE(suggestion_body, ''), COALESCE(suggestion_fingerprint, '') FROM ai_feedbacks WHERE tenant_id = $1 AND item_type = 'ai_audit' AND created_at >= $2"
	listSQL := colsSQL + ownerPred + " ORDER BY created_at DESC, id DESC LIMIT $4 OFFSET $5"
	listSQLKind := colsSQL + " AND kind = $3" + ownerPredKind + " ORDER BY created_at DESC, id DESC LIMIT $5 OFFSET $6"

	var total int
	var err error
	if kind != "" {
		err = s.db.QueryRowContext(ctx, countSQLKind, tenantID, since, kind, ownerUserID).Scan(&total)
	} else {
		err = s.db.QueryRowContext(ctx, countSQL, tenantID, since, ownerUserID).Scan(&total)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count audit logs: %w", err)
	}

	var rows interface {
		Next() bool
		Scan(...interface{}) error
		Err() error
		Close() error
	}
	if kind != "" {
		rows, err = s.db.QueryContext(ctx, listSQLKind, tenantID, since, kind, ownerUserID, pageSize, (page-1)*pageSize)
	} else {
		rows, err = s.db.QueryContext(ctx, listSQL, tenantID, since, ownerUserID, pageSize, (page-1)*pageSize)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list audit logs: %w", err)
	}
	defer rows.Close()

	entries := make([]AIAuditEntry, 0)
	for rows.Next() {
		var e AIAuditEntry
		var createdAt time.Time
		var score int
		var notes string
		var decidedBy sql.NullInt64
		var decidedAt sql.NullTime
		if err := rows.Scan(&e.ID, &createdAt, &e.TenantID, &e.UserID, &e.RequestID, &e.Scenario, &e.InputRef, &e.Accepted, &score, &notes, &decidedBy, &decidedAt, &e.SuggestionBody, &e.SuggestionFingerprint); err != nil {
			return nil, 0, fmt.Errorf("failed to scan audit log: %w", err)
		}
		e.CreatedAt = createdAt.Format(time.RFC3339)
		e.Confidence = round4(float64(score) / 100.0)
		e.Notes = notes
		// 决策绑定回显：decided_by/decided_at 与 accepted 同一次 PATCH 写入；
		// 存量行（迁移 024 之前已决策的）没有这两列值，保持 NULL 展示
		// 「历史决策，决策者未记录」——不能拿行作者 user_id 冒充决策者。
		if decidedBy.Valid {
			v := int(decidedBy.Int64)
			e.DecidedBy = &v
		}
		if decidedAt.Valid {
			e.DecidedAt = decidedAt.Time.Format(time.RFC3339)
		}
		// notes 中冗余了 confidence 等字段；解析时仅提取结构化元数据，原始 notes 保留展示。
		// 键名必须与 handlers/ai RecordAudit 写入库的 payload 一致（camelCase）。
		if notes != "" {
			var meta struct {
				PromptVersion string                 `json:"promptVersion"`
				Model         string                 `json:"model"`
				Suggestion    map[string]interface{} `json:"suggestion"`
			}
			if err := json.Unmarshal([]byte(notes), &meta); err == nil {
				e.PromptVersion = meta.PromptVersion
				e.Model = meta.Model
				e.Suggestion = meta.Suggestion
			}
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("failed iterating audit logs: %w", err)
	}
	return entries, total, nil
}

// ==================== 内部聚合工具 ====================

type kindAgg struct {
	count         int
	usefulCount   int
	rejectedCount int
	pendingCount  int
	acceptedCount int
	scoreSum      int
}

func (a *kindAgg) decisions() dto.AIDecisionMetrics {
	metrics := dto.AIDecisionMetrics{AcceptedCount: a.acceptedCount, RejectedCount: a.rejectedCount, PendingCount: a.pendingCount}
	if decided := a.acceptedCount + a.rejectedCount; decided > 0 {
		rate := round4(float64(a.acceptedCount) / float64(decided))
		metrics.AcceptedRate = &rate
	}
	return metrics
}

func (a *kindAgg) record(useful bool, score int, isAudit bool, accepted sql.NullBool) {
	a.count++
	a.usefulCount += boolToInt(useful)
	a.scoreSum += score
	if !isAudit {
		return
	}
	switch {
	case !accepted.Valid:
		a.pendingCount++
	case accepted.Bool:
		a.acceptedCount++
	default:
		a.rejectedCount++
	}
}

func recordEvaluationSample(groups map[string]*kindAgg, key string, useful bool, score int, isAudit bool, accepted sql.NullBool) {
	if groups[key] == nil {
		groups[key] = &kindAgg{}
	}
	groups[key].record(useful, score, isAudit, accepted)
}

type calibrationAgg struct {
	count       int
	usefulCount int
	scoreSum    int
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func round4(f float64) float64 {
	return float64(int(f*10000+0.5)) / 10000.0
}

func round2(f float64) float64 {
	return float64(int(f*100+0.5)) / 100.0
}

func absFloat(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

func sortScenariosByCount(scenarios []AIScenarioEval) {
	for i := 1; i < len(scenarios); i++ {
		for j := i; j > 0 && scenarios[j].Count > scenarios[j-1].Count; j-- {
			scenarios[j], scenarios[j-1] = scenarios[j-1], scenarios[j]
		}
	}
}

// sortSkillsByCount 按调用次数降序排列 bySkill 列表，与 sortScenariosByCount
// 保持一致的口径：次数多的排前，便于前端在健康看板中优先展示高频 Skill。
func sortSkillsByCount(skills []AISkillEval) {
	for i := 1; i < len(skills); i++ {
		for j := i; j > 0 && skills[j].Count > skills[j-1].Count; j-- {
			skills[j], skills[j-1] = skills[j-1], skills[j]
		}
	}
}
