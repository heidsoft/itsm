// Package on_call 的回执应用服务：把「派单 → 确认/拒绝 → 升级」的业务编排
// 与审计落库放在一处，状态机判定本身在 acknowledgement.go（唯一事实源）。
//
// 契约见 docs/engineering/qa-0303-oncall-ack-contract.md §4/§6。
//
// 关于 SLA：本轮按契约 §5 **方案 A** 实施——回执只做责任凭证，
// 不改 SLA 起算点（现状是"创建即启动"）。因此本文件不触碰 sla.Store，
// 零报表口径变更。方案 B（未确认不计时）需产品签字后单独立项。
package on_call

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AckAuditSink 是回执审计的落库边界。
//
// 实现必须写 AuditLog，resource 形如 "on_call_acknowledgement:<id>"，
// 并在 request_body 中带上契约 §4 要求的字段：actor_id / actor_role /
// target_type / target_id / from_status / to_status / expected_version /
// actual_version / policy_version / decided_at / reason / trace_id。
type AckAuditSink interface {
	// RecordAckTransition 落一条状态转换审计。实现不应吞掉错误。
	RecordAckTransition(ctx context.Context, entry AckAuditEntry) error
	// RecordAckTransitionTx 在同一事务内落审计（R79-2 原子性边界）。
	// 实现必须用传入的 tx 执行写入，不得另开连接——否则回滚时审计不会被撤销，
	// "状态回滚但审计残留"与"状态落库但审计缺失"同样是半完成。
	RecordAckTransitionTx(ctx context.Context, tx *sql.Tx, entry AckAuditEntry) error
}

// AckAuditEntry 是一次回执状态转换的审计载荷。
type AckAuditEntry struct {
	TenantID          int
	ActorID           int
	ActorRole         string
	AcknowledgementID int
	TargetType        string
	TargetID          int
	FromStatus        string
	ToStatus          string
	ExpectedVersion   int
	ActualVersion     int
	PolicyVersion     string
	TraceID           string
	Reason            string
	DecidedAt         time.Time
}

// AckService 是回执的应用服务。
type AckService struct {
	repo  AcknowledgementRepository
	audit AckAuditSink
}

// NewAckService 创建回执服务。
//
// repo 为 nil 时返回**非 nil** 的服务，但其所有方法一律 fail-closed 返回
// ErrAckNotFound（仓储缺失 → 查不到任何回执）。这样"是否装配"的判定由
// 组合根负责（装配层决定要不要建 handler），而不是藏在构造函数里——
// 构造函数返回 nil 会让「路由表面」无法在测试里被验证。
func NewAckService(repo AcknowledgementRepository, audit AckAuditSink) *AckService {
	return &AckService{repo: repo, audit: audit}
}

// Enabled 报告回执仓储是否已装配。组合根用它决定是否注册回执路由。
func (s *AckService) Enabled() bool {
	return s != nil && s.repo != nil
}

// CreatePending 为一次派单创建 pending 回执。
//
// 幂等：同一 (tenant, target_type, target_id) 已有回执时返回既有回执，
// 不报错、不产生第二条（契约 §3.1）。这让派单路径可以安全地"重试即幂等"。
func (s *AckService) CreatePending(ctx context.Context, in AckInput) (*Acknowledgement, error) {
	if s == nil || s.repo == nil {
		return nil, ErrAckNotFound
	}
	if in.TenantID <= 0 {
		return nil, fmt.Errorf("invalid on-call acknowledgement tenant")
	}
	if strings.TrimSpace(in.TargetType) == "" || in.TargetID <= 0 {
		return nil, fmt.Errorf("invalid on-call acknowledgement target")
	}
	if in.AssigneeID <= 0 {
		return nil, fmt.Errorf("invalid on-call acknowledgement assignee")
	}
	ack, err := s.repo.CreatePending(ctx, in)
	if err == nil {
		return ack, nil
	}
	if !errors.Is(err, ErrAckAlreadyExists) {
		return nil, err
	}
	// 已存在 → 读回既有回执（租户内），实现读幂等。
	existing, listErr := s.repo.List(ctx, in.TenantID, "", 0)
	if listErr != nil {
		return nil, listErr
	}
	for _, candidate := range existing {
		if candidate.TargetType == in.TargetType && candidate.TargetID == in.TargetID {
			return candidate, nil
		}
	}
	return nil, ErrAckNotFound
}

// Get 读取回执。跨租户与不存在同形态（ErrAckNotFound）。
func (s *AckService) Get(ctx context.Context, tenantID, id int) (*Acknowledgement, error) {
	if s == nil || s.repo == nil {
		return nil, ErrAckNotFound
	}
	return s.repo.Get(ctx, tenantID, id)
}

// List 列出回执（租户内）。
func (s *AckService) List(ctx context.Context, tenantID int, status string, assigneeID int) ([]*Acknowledgement, error) {
	if s == nil || s.repo == nil {
		return nil, ErrAckNotFound
	}
	if status != "" && !IsValidAckStatus(status) {
		return nil, fmt.Errorf("invalid on-call acknowledgement status filter")
	}
	return s.repo.List(ctx, tenantID, status, assigneeID)
}

// Acknowledge 是值班人的确认动作。
//
// 约束：
//   - 只有当前被指派人（assignee_id == actor）可以确认（契约 §6.2）
//   - 必须携带 expected_version（乐观锁）
//   - 已终态的回执不得被改写（契约 §3.3）
func (s *AckService) Acknowledge(ctx context.Context, d AckDecision, actorRole string) (*Acknowledgement, error) {
	return s.decide(ctx, d, AckStatusAcknowledged, actorRole)
}

// Decline 是值班人的拒绝动作。reason 必填（契约 §2）。
func (s *AckService) Decline(ctx context.Context, d AckDecision, actorRole string) (*Acknowledgement, error) {
	if strings.TrimSpace(d.Reason) == "" {
		return nil, ErrAckReasonRequired
	}
	return s.decide(ctx, d, AckStatusDeclined, actorRole)
}

// decideAtomically 在单一事务内完成状态 CAS + 审计落库（R79-2）。
//
// current 是转换前从仓储读到的回执（供 FromStatus / 身份判定使用）；to 是目标
// 状态；actorRole 是操作者角色（人工确认或 system_escalation）。审计载荷在
// 回调里基于 updated（CAS 返回值）构造，确保 actual_version / decided_at 与
// 库中最终状态逐字一致。
//
// 关键语义：s.audit 非 nil 时走 DecideWithAudit——审计写失败则整个事务回滚，
// 状态回到 pending，调用方可安全重放；审计未装配（nil sink）时退化为单纯 CAS，
// 这是"未启用审计"的既有部署形态，行为保持不变。
func (s *AckService) decideAtomically(ctx context.Context, d AckDecision, current *Acknowledgement, to, actorRole string) (*Acknowledgement, error) {
	if s.audit == nil {
		return s.repo.Decide(ctx, d, to)
	}
	return s.repo.DecideWithAudit(ctx, d, to, func(tx *sql.Tx, updated *Acknowledgement) error {
		return s.audit.RecordAckTransitionTx(ctx, tx, AckAuditEntry{
			TenantID:          d.TenantID,
			ActorID:           d.ActorID,
			ActorRole:         actorRole,
			AcknowledgementID: updated.ID,
			TargetType:        updated.TargetType,
			TargetID:          updated.TargetID,
			FromStatus:        current.Status,
			ToStatus:          updated.Status,
			ExpectedVersion:   d.ExpectedVersion,
			ActualVersion:     updated.Version,
			PolicyVersion:     updated.PolicyVersion,
			TraceID:           updated.TraceID,
			Reason:            updated.Reason,
			DecidedAt:         time.Now(),
		})
	})
}

// Escalate 是超时自动升级（系统动作）。
//
// 与人工确认的差别：**不做 assignee 边校验**——升级是系统代替值班人
// 推进状态，不是「某个人在操作这条回执」。仍然必须满足：
//   - 回执存在且属于请求租户（行级隔离）
//   - 回执处于 pending（终态不可改写，契约 §3.3）
//   - 版本 CAS 匹配（并发扫描只有一个成功）
func (s *AckService) Escalate(ctx context.Context, d AckDecision, actorRole string) (*Acknowledgement, error) {
	if s == nil || s.repo == nil {
		return nil, ErrAckNotFound
	}
	current, err := s.repo.Get(ctx, d.TenantID, d.ID)
	if err != nil {
		return nil, err
	}
	if current.Status != AckStatusPending {
		return nil, ErrAckTerminal
	}
	if !CanTransitionAck(current.Status, AckStatusEscalated) {
		return nil, ErrAckInvalidTransition
	}
	return s.decideAtomically(ctx, d, current, AckStatusEscalated, actorRole)
}

func (s *AckService) decide(ctx context.Context, d AckDecision, to, actorRole string) (*Acknowledgement, error) {
	if s == nil || s.repo == nil {
		return nil, ErrAckNotFound
	}
	if d.ActorID <= 0 {
		return nil, ErrAckNotAssignee
	}
	// 边级隔离：先读回执校验操作者是被指派人。租户谓词在仓储层，
	// 这里再叠一层 assignee 判定——两层缺一不可（行级 + 边级）。
	current, err := s.repo.Get(ctx, d.TenantID, d.ID)
	if err != nil {
		return nil, err
	}
	if current.AssigneeID != d.ActorID {
		return nil, ErrAckNotAssignee
	}
	if current.Status != AckStatusPending {
		// 终态不可改写：迟到回调必须失败而不是静默成功。
		return nil, ErrAckTerminal
	}
	if !CanTransitionAck(current.Status, to) {
		return nil, ErrAckInvalidTransition
	}
	return s.decideAtomically(ctx, d, current, to, actorRole)
}

// ─── 审计实现 ───────────────────────────────────────────────────────

// EntAckAuditSink 是审计落库实现。它持有与回执仓储同一个 *sql.DB
// （生产装配里 ent.Client 也由它包装而来，见 database.InitDatabase*），
// 因此审计既能独立落库，也能在状态转换事务里与 CAS 同生共死。
type EntAckAuditSink struct {
	db *sql.DB
}

// NewEntAckAuditSink 创建审计落库器。db 为 nil 时返回 nil（不装配）。
func NewEntAckAuditSink(db *sql.DB) AckAuditSink {
	if db == nil {
		return nil
	}
	return &EntAckAuditSink{db: db}
}

// ackAuditExecer 是 *sql.DB 与 *sql.Tx 的公共 Exec 能力。
// 审计写入既能在自动提交连接上执行（独立落库），也能在状态转换事务内执行
// （R79-2：与 CAS 同生共死）。
type ackAuditExecer interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
}

// RecordAckTransition 写一条 audit_logs 记录（独立事务）。
//
// resource 形如 "on_call_acknowledgement:12"（与仓库既有 "ticket:123" 范式一致）。
// 审计只做证据链，不当状态存储（契约 §4）。
func (s *EntAckAuditSink) RecordAckTransition(ctx context.Context, entry AckAuditEntry) error {
	return recordAckAudit(ctx, s.db, entry)
}

// RecordAckTransitionTx 在给定事务内写审计——供 DecideWithAudit 调用。
func (s *EntAckAuditSink) RecordAckTransitionTx(ctx context.Context, tx *sql.Tx, entry AckAuditEntry) error {
	return recordAckAudit(ctx, tx, entry)
}

// recordAckAudit 是两种审计入口共用的唯一 SQL 实现，避免两条写入漂移。
func recordAckAudit(ctx context.Context, exec ackAuditExecer, entry AckAuditEntry) error {
	body, err := json.Marshal(map[string]interface{}{
		"actor_id":         entry.ActorID,
		"actor_role":       entry.ActorRole,
		"target_type":      entry.TargetType,
		"target_id":        entry.TargetID,
		"from_status":      entry.FromStatus,
		"to_status":        entry.ToStatus,
		"expected_version": entry.ExpectedVersion,
		"actual_version":   entry.ActualVersion,
		"policy_version":   entry.PolicyVersion,
		"trace_id":         entry.TraceID,
		"reason":           entry.Reason,
		"decided_at":       entry.DecidedAt.UTC().Format(time.RFC3339),
	})
	if err != nil {
		body = []byte("{}")
	}
	_, err = exec.ExecContext(ctx, `
		INSERT INTO audit_logs
			(tenant_id, user_id, resource, action, path, method, status_code, request_body, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		entry.TenantID, entry.ActorID,
		fmt.Sprintf("on_call_acknowledgement:%d", entry.AcknowledgementID),
		"on_call.acknowledgement."+entry.ToStatus,
		"on-call/acknowledgements", "POST", 200, string(body), entry.DecidedAt,
	)
	return err
}
