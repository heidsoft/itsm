package dto

// AI 评估与审计读面的值类型（原定义在共享层 service/ai_evaluator.go）。
// 域侧只消费数据形状，service 包保留同名别名，JSON 契约由本包定义。

type AIDecisionMetrics struct {
	AcceptedCount int      `json:"acceptedCount"`
	RejectedCount int      `json:"rejectedCount"`
	PendingCount  int      `json:"pendingCount"`
	AcceptedRate  *float64 `json:"acceptedRate"`
}

type AIEvaluationReport struct {
	AIDecisionMetrics
	MinHealthDecisions    int                   `json:"minHealthDecisions"`
	GeneratedAt           string                `json:"generatedAt"`
	LookbackDays          int                   `json:"lookbackDays"`
	TotalFeedback         int                   `json:"totalFeedback"`
	UsefulRate            float64               `json:"usefulRate"`
	AvgConfidence         float64               `json:"avgConfidence"`
	HealthScore           *float64              `json:"healthScore"`
	HasData               bool                  `json:"hasData"`
	ByScenario            []AIScenarioEval      `json:"byScenario"`
	BySkill               []AISkillEval         `json:"bySkill"`
	ConfidenceCalibration []AICalibrationBucket `json:"confidenceCalibration"`
	Platform              LLMPlatformStats      `json:"platform"`
}

type AIScenarioEval struct {
	AIDecisionMetrics
	Kind          string  `json:"kind"`
	SkillCode     string  `json:"skillCode,omitempty"`
	SkillName     string  `json:"skillName,omitempty"`
	Count         int     `json:"count"`
	UsefulRate    float64 `json:"usefulRate"`
	AvgConfidence float64 `json:"avgConfidence"`
}

type AISkillEval struct {
	AIDecisionMetrics
	SkillCode     string   `json:"skillCode"`
	SkillName     string   `json:"skillName,omitempty"`
	Count         int      `json:"count"`
	UsefulRate    float64  `json:"usefulRate"`
	AvgConfidence float64  `json:"avgConfidence"`
	HealthScore   *float64 `json:"healthScore"`
	IsPilot       bool     `json:"isPilot"`
}

type AICalibrationBucket struct {
	Bucket           string  `json:"bucket"`
	Midpoint         float64 `json:"midpoint"`
	Count            int     `json:"count"`
	UsefulRate       float64 `json:"usefulRate"`
	CalibrationError float64 `json:"calibrationError"`
}

type LLMPlatformStats struct {
	LLMCallCount int     `json:"llmCallCount"`
	SuccessRate  float64 `json:"successRate"`
	AvgLatencyMs float64 `json:"avgLatencyMs"`
}

type AIAuditEntry struct {
	ID            int64   `json:"id"`
	CreatedAt     string  `json:"createdAt"`
	TenantID      int     `json:"tenantId"`
	UserID        int     `json:"userId"`
	RequestID     string  `json:"requestId"`
	Scenario      string  `json:"scenario"`
	InputRef      string  `json:"inputRef"`
	PromptVersion string  `json:"promptVersion"`
	Model         string  `json:"model"`
	Confidence    float64 `json:"confidence"`
	Accepted      *bool   `json:"accepted"`
	// DecidedBy / DecidedAt 是 accept/reject 决策的绑定字段（V3.0 §10）：
	// 与 Accepted 同一次 PATCH 写入，回答「谁在何时批的」。
	// NULL=尚未决策，与 Accepted 的 NULL 语义对齐。
	DecidedBy *int   `json:"decidedBy,omitempty"`
	DecidedAt string `json:"decidedAt,omitempty"`
	// SuggestionBody 是被审批的**建议本体**（V3.0 §10「绑定具体操作内容」）：
	// 审计据此能回答「批的是哪一份内容」，而不只是元数据摘要。
	// SuggestionFingerprint 是该本体的稳定指纹，决策入口回传它即可在
	// 「内容已变」时拒绝本次决策（重新评估后再批）。
	SuggestionBody        string                 `json:"suggestionBody,omitempty"`
	SuggestionFingerprint string                 `json:"suggestionFingerprint,omitempty"`
	Suggestion            map[string]interface{} `json:"suggestion"`
	Notes                 string                 `json:"notes"`
}
