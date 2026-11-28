package service

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"itsm-backend/dto"

	"go.uber.org/zap"
)

// aiTelemetryRepository 封装 AI 遥测相关 raw SQL。
//
// 设计原因：ai_feedbacks / ai_llm_calls 两张表暂无 Ent schema，保留 raw SQL
// 但集中在一个 repository 内，便于：
//  1. 强制时间窗口与聚合口径一致（ai_llm_calls 自 20261026 迁移起带
//     tenant_id/request_id，租户归因只在这一个写入口落地）；
//  2. 表结构变更只改本文件；
//  3. 单元测试只需 mock 本仓储。
type aiTelemetryRepository struct {
	db *sql.DB
}

func newAITelemetryRepository(db *sql.DB) *aiTelemetryRepository {
	if db == nil {
		return nil
	}
	return &aiTelemetryRepository{db: db}
}

// ObserveLLMCall 在 ai_llm_calls 写一条 LLM 调用记录。
//
// tenantID<=0 落哨兵值 0（系统调用/无法归属的请求）；requestID 为空落 ”。
// 按租户聚合的读路径排除 0，见 migrations/20261026_add_ai_llm_calls_tenant_request.sql。
func (r *aiTelemetryRepository) ObserveLLMCall(ctx context.Context, tenantID int, requestID, provider, model string, tokens int, latencyMs int64, success bool) error {
	const query = `
		INSERT INTO ai_llm_calls (tenant_id, request_id, provider, model, tokens, latency_ms, success)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`
	attributedTenant := tenantID
	if attributedTenant < 0 {
		attributedTenant = 0
	}
	if _, err := r.db.ExecContext(ctx, query, attributedTenant, requestID, provider, model, tokens, latencyMs, success); err != nil {
		return fmt.Errorf("observe llm call: %w", err)
	}
	return nil
}

// SaveFeedback 在 ai_feedbacks 写一条用户反馈。
//
// item_type='ai_audit' 时 accepted 是操作者 accept/reject 决策，不复用 useful；
// 其他 item_type 时 useful 是操作者对答案的赞踩。两者互不覆盖，运营中可以分别
// 读两个维度。
func (r *aiTelemetryRepository) SaveFeedback(ctx context.Context, tenantID, userID int, requestID, kind, query, itemType string, itemID *int, useful bool, score *int, notes *string, accepted *bool) error {
	const sqlStr = `
		INSERT INTO ai_feedbacks (tenant_id, user_id, request_id, kind, query, item_type, item_id, useful, score, notes, accepted)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
	`
	if _, err := r.db.ExecContext(ctx, sqlStr,
		tenantID, userID, requestID, kind, query, itemType,
		nullableInt(itemID), useful, nullableInt(score), nullableString(notes),
		nullableBool(accepted),
	); err != nil {
		return fmt.Errorf("save ai feedback: %w", err)
	}
	return nil
}

// SaveAuditLedger 写一条服务端 AI 决策底账（item_type='ai_audit'）并返回行 ID。
//
// 与 SaveFeedback（客户端自报）相对：底账由服务端在产出 AI 建议时自动落，
// accepted 列保持 NULL 表示「尚未决策」，操作者后续经 PATCH /ai/audit-logs/:id
// 翻转。RETURNING id 让响应能携带 auditId，前端采纳/拒绝直接翻转底账，
// 不再需要伪造 model 字段二次 POST。
func (r *aiTelemetryRepository) SaveAuditLedger(ctx context.Context, tenantID, userID int, requestID, kind, inputRef, notes string, score int) (int64, error) {
	const sqlStr = `
		INSERT INTO ai_feedbacks (tenant_id, user_id, request_id, kind, query, item_type, item_id, useful, score, notes, accepted)
		VALUES ($1, $2, $3, $4, $5, 'ai_audit', NULL, false, $6, $7, NULL)
		RETURNING id
	`
	var id int64
	if err := r.db.QueryRowContext(ctx, sqlStr, tenantID, userID, requestID, kind, inputRef, score, notes).Scan(&id); err != nil {
		return 0, fmt.Errorf("save ai audit ledger: %w", err)
	}
	return id, nil
}

// UpdateFeedbackAccepted 翻转一条 ai_audit 记录的 accept/reject 决策。
// 幂等：同值重复调用无副作用。仅对 item_type='ai_audit' 生效。
//
// 占位符编号必须与它在 SQL 文本中的**首次出现顺序**一致：SQLite 按出现顺序
// 分配参数索引，而 mattn/go-sqlite3 按位置序号绑定；两者不一致时参数会
// 落到错误的占位符上（曾致 UPDATE 影响 0 行 → 误报 ErrFeedbackNotFound）。
// PostgreSQL 按编号绑定，重排编号对生产语义等价。
func (r *aiTelemetryRepository) UpdateFeedbackAccepted(ctx context.Context, tenantID int64, id int64, accepted bool) error {
	const sqlStr = `
		UPDATE ai_feedbacks
		SET accepted = $1
		WHERE id = $2 AND tenant_id = $3 AND item_type = 'ai_audit'
	`
	res, err := r.db.ExecContext(ctx, sqlStr, accepted, id, tenantID)
	if err != nil {
		return fmt.Errorf("update ai feedback accepted: %w", err)
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return ErrFeedbackNotFound
	}
	return nil
}

// ErrFeedbackNotFound 当 UpdateFeedbackAccepted 没找到匹配行（id 错、
// 租户错、或 item_type 不是 ai_audit）。
var ErrFeedbackNotFound = dto.ErrFeedbackNotFound

// FeedbackAggregate 是按租户聚合的反馈指标。
type FeedbackAggregate struct {
	TotalFeedback  int
	UsefulFeedback int
	ByKind         map[string]int
	LookbackDays   int
}

// CountFeedbacks 返回按 kind 聚合的反馈计数与 useful 计数。
func (r *aiTelemetryRepository) AggregateFeedback(ctx context.Context, tenantID, lookbackDays int) (*FeedbackAggregate, error) {
	const summaryQuery = `
		SELECT COUNT(*), COUNT(CASE WHEN useful THEN 1 END)
		FROM ai_feedbacks
		WHERE tenant_id = $1 AND created_at >= NOW() - INTERVAL '1 day' * $2
	`
	const byKindQuery = `
		SELECT kind, COUNT(*)
		FROM ai_feedbacks
		WHERE tenant_id = $1 AND created_at >= NOW() - INTERVAL '1 day' * $2
		GROUP BY kind
	`

	agg := &FeedbackAggregate{
		ByKind:       map[string]int{},
		LookbackDays: lookbackDays,
	}
	if err := r.db.QueryRowContext(ctx, summaryQuery, tenantID, lookbackDays).Scan(&agg.TotalFeedback, &agg.UsefulFeedback); err != nil {
		return nil, fmt.Errorf("aggregate feedback summary: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, byKindQuery, tenantID, lookbackDays)
	if err != nil {
		return nil, fmt.Errorf("aggregate feedback by kind: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var count int
		if scanErr := rows.Scan(&kind, &count); scanErr != nil {
			return nil, fmt.Errorf("scan feedback by kind: %w", scanErr)
		}
		agg.ByKind[kind] = count
	}
	return agg, nil
}

// TenantLLMStats 单租户窗口内的 LLM 调用统计。
type TenantLLMStats struct {
	CallCount         int
	SuccessCount      int
	TotalTokens       int
	AvgLatencySeconds float64
}

// AggregateTenantLLMStats 计算指定租户自 since 起的 LLM 调用统计。
// tenant_id=0 是「系统调用/无法归属」哨兵值，任何传入的真实租户都 >0，
// 因此哨兵行天然被排除；租户无归因行时返回全零 + ok 结果，由调用方按
// responseTimeAvailable=false 如实降级，不得回退到平台均值冒充。
func (r *aiTelemetryRepository) AggregateTenantLLMStats(ctx context.Context, tenantID int, since time.Time) (*TenantLLMStats, error) {
	const query = `
		SELECT COUNT(*),
		       COUNT(CASE WHEN success THEN 1 END),
		       COALESCE(SUM(latency_ms), 0),
		       COALESCE(SUM(tokens), 0)
		FROM ai_llm_calls
		WHERE tenant_id = $1 AND created_at >= $2
	`
	out := &TenantLLMStats{}
	var sumLatencyMs int64
	if err := r.db.QueryRowContext(ctx, query, tenantID, since).
		Scan(&out.CallCount, &out.SuccessCount, &sumLatencyMs, &out.TotalTokens); err != nil {
		return nil, fmt.Errorf("aggregate tenant llm stats: %w", err)
	}
	if out.CallCount > 0 {
		out.AvgLatencySeconds = float64(sumLatencyMs) / float64(out.CallCount) / 1000.0
	}
	return out, nil
}

// CountAIAuditLogs 通过 audit_logs 在指定租户下统计"近 lookbackDays 内、含 ai 动作"的条数。
// 优先由调用方走 Ent，仅在 entClient 不可用时回退到本方法。
func (r *aiTelemetryRepository) CountAIAuditLogs(ctx context.Context, tenantID, lookbackDays int) (int, error) {
	const query = `
		SELECT COUNT(*) FROM audit_logs
		WHERE tenant_id = $1 AND action LIKE '%ai%'
		AND created_at >= NOW() - INTERVAL '1 day' * $2
	`
	var total int
	if err := r.db.QueryRowContext(ctx, query, tenantID, lookbackDays).Scan(&total); err != nil {
		return 0, fmt.Errorf("count ai audit logs: %w", err)
	}
	return total, nil
}

func nullableInt(p *int) interface{} {
	if p == nil {
		return nil
	}
	return *p
}

func nullableString(p *string) interface{} {
	if p == nil {
		return nil
	}
	return *p
}

func nullableBool(p *bool) interface{} {
	if p == nil {
		return nil
	}
	return *p
}

// safeLog 防止 nil logger 时 panic；调用方要么传 zap.NewN() 进来，要么允许 nil。
func safeLog(logger *zap.SugaredLogger, msg string, kv ...interface{}) {
	if logger == nil {
		return
	}
	logger.Warnw(msg, kv...)
}
