// Package on_call 的值班确认回执领域内核（QA-0303）。
//
// 本文件是回执状态机的**唯一事实源**：所有合法转换、非法转换的判定口径、
// 版本 CAS 语义都在这里，别处不允许再写一份 if/switch。
//
// 契约见 docs/engineering/qa-0303-oncall-ack-contract.md：
//   - 四态闭集：pending / acknowledged / declined / escalated
//   - 终态 acknowledged；declined / escalated 通过「改派 → 新建 pending 回执」
//     重入循环，不在原回执上做状态回退（避免一次回执多次确认的历史污染）
//   - 幂等：业务唯一键 (tenant_id, target_type, target_id)
//   - 并发：version 乐观锁，ack/decline 必须携带 expected_version
//
// 为什么走原生 SQL 而非 Ent：本仓纪律是「禁跑 ent codegen，新表一律走原生
// SQL 迁移」。表由 migrations/20261213_create_on_call_acknowledgements.sql 建立，
// 仓储层用 database/sql 直连，与 handlers/cmdb/scope_state_repository.go 同范式。
package on_call

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ─── 状态闭集 ───────────────────────────────────────────────────────

// 回执状态闭集。契约 §2 规定禁止扩展别名——任何新状态都必须先改契约。
const (
	AckStatusPending      = "pending"
	AckStatusAcknowledged = "acknowledged"
	AckStatusDeclined     = "declined"
	AckStatusEscalated    = "escalated"
)

// 目标类型闭集。契约 §2：当前首选 incident，字段保持开放以承接后续。
const (
	AckTargetIncident = "incident"
	AckTargetTicket   = "ticket"
)

// ErrAckNotFound 表示回执不存在或不属于请求租户。
//
// 跨租户与不存在返回**同一个**错误（契约 §6.3）：不泄漏存在性。
var ErrAckNotFound = errors.New("on-call acknowledgement not found")

// ErrAckVersionConflict 表示乐观锁失配：期望版本与库内当前版本不一致。
// 典型场景是并发双确认——只有一个成功，另一个拿到本错误。
var ErrAckVersionConflict = errors.New("on-call acknowledgement version conflict")

// ErrAckInvalidTransition 表示不允许的状态转换（契约 §2.1）。
// 非法组合一律 fail-closed 返回 409，不得静默成功。
var ErrAckInvalidTransition = errors.New("on-call acknowledgement invalid status transition")

// ErrAckNotAssignee 表示操作者不是该回执当前被指派人。
var ErrAckNotAssignee = errors.New("on-call acknowledgement actor is not the current assignee")

// ErrAckReasonRequired 表示拒绝（decline）时未提供原因。
var ErrAckReasonRequired = errors.New("on-call acknowledgement decline reason is required")

// ErrAckTerminal 表示回执已处于终态，不可再被改写。
//
// 契约 §3.3：超时升级与人工确认竞争时，若 ack 先落库，scheduler 的 timeout
// 必须识别终态并跳过；迟到回调不得改写 acknowledged。
var ErrAckTerminal = errors.New("on-call acknowledgement is already in a terminal state")

// ackStatusSet 是状态闭集，供校验与守卫使用。
var ackStatusSet = map[string]bool{
	AckStatusPending:      true,
	AckStatusAcknowledged: true,
	AckStatusDeclined:     true,
	AckStatusEscalated:    true,
}

// IsValidAckStatus 报告 status 是否属于四态闭集。
func IsValidAckStatus(status string) bool {
	return ackStatusSet[strings.TrimSpace(status)]
}

// ackTransitionAllowed 定义合法的状态转换（契约 §2.1）。
//
//	pending --ack(actor=assignee)--> acknowledged
//	pending --decline(actor=assignee, reason)--> declined
//	pending --timeout(scheduler)--> escalated
//
// 注意：这里是**从状态出发的白名单**，不是散落的 if。终态 acknowledged
// 不出现在任何出边上，因此 acknowledged → declined 之类的非法组合一律
// 被拒绝——这正是契约要防的"一次回执多次确认"。
var ackTransitionAllowed = map[string]map[string]bool{
	AckStatusPending: {
		AckStatusAcknowledged: true,
		AckStatusDeclined:     true,
		AckStatusEscalated:    true,
	},
	AckStatusAcknowledged: {},
	AckStatusDeclined:     {},
	AckStatusEscalated:    {},
}

// CanTransitionAck 报告 from → to 是否为合法转换。
func CanTransitionAck(from, to string) bool {
	allowed, ok := ackTransitionAllowed[strings.TrimSpace(from)]
	if !ok {
		return false
	}
	return allowed[strings.TrimSpace(to)]
}

// ─── 领域对象 ───────────────────────────────────────────────────────

// Acknowledgement 是一行值班确认回执。
//
// JSON tag 是 HTTP 契约的一部分：前端 OnCallAcknowledgement 类型
// （itsm-frontend/src/lib/services/emailIntakeService.ts）全用 camelCase 读取。
// 缺少 tag 时 Go 默认输出 PascalCase（ID/TargetType/AssigneeID...），前端
// 读到 undefined —— 值班回执列表在 UI 上退化为 "#"/"用户#undefined"/"—"
// 且无「确认受理」按钮（QA-0333 / QA-0305 场景 B）。新增或修改字段必须
// 同步前端类型与 acknowledgement_json_contract_test.go。
type Acknowledgement struct {
	ID            int        `json:"id"`
	TenantID      int        `json:"tenantId"`
	TargetType    string     `json:"targetType"`
	TargetID      int        `json:"targetId"`
	AssigneeID    int        `json:"assigneeId"`
	Status        string     `json:"status"`
	Version       int        `json:"version"`
	Reason        string     `json:"reason"`
	DecidedAt     *time.Time `json:"decidedAt,omitempty"`
	PolicyVersion string     `json:"policyVersion,omitempty"`
	TraceID       string     `json:"traceId,omitempty"`
	EscalatedTo   *int       `json:"escalatedTo,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
}

// AckInput 是创建一条 pending 回执的入参。
type AckInput struct {
	TenantID      int
	TargetType    string
	TargetID      int
	AssigneeID    int
	PolicyVersion string
	TraceID       string
}

// AckDecision 是一次人工决策（ack / decline）的入参。
type AckDecision struct {
	TenantID        int
	ID              int
	ActorID         int
	ExpectedVersion int
	Reason          string
}

// ─── 仓储 ───────────────────────────────────────────────────────────

// AcknowledgementRepository 是回执的持久化边界。
//
// 实现必须保证：
//   - 所有读写带 tenant_id 谓词（行级隔离在 SQL 层，不在内存过滤）
//   - 写路径用 version 条件更新实现 CAS，失配返回 ErrAckVersionConflict
type AcknowledgementRepository interface {
	// CreatePending 创建一条 pending 回执。同一 (tenant, target_type, target_id)
	// 重复创建必须返回 ErrAckAlreadyExists（唯一键冲突），不得产生第二条。
	CreatePending(ctx context.Context, in AckInput) (*Acknowledgement, error)
	// Get 返回回执。跨租户与不存在同形态：ErrAckNotFound。
	Get(ctx context.Context, tenantID, id int) (*Acknowledgement, error)
	// List 按条件列出回执（租户内）。status 为空则不限状态。
	List(ctx context.Context, tenantID int, status string, assigneeID int) ([]*Acknowledgement, error)
	// Decide 执行一次状态转换（ack / decline）。
	//
	// 实现必须在同一条 UPDATE 里同时带上 version 条件与 tenant_id 条件，
	// 受影响行数为 0 时区分「不存在/跨租户」（ErrAckNotFound）与
	// 「版本失配」（ErrAckVersionConflict）。
	Decide(ctx context.Context, d AckDecision, to string) (*Acknowledgement, error)
	// DecideWithAudit 在**同一个数据库事务**内完成状态 CAS 与审计落库。
	//
	// audit 回调在 CAS 成功之后、事务提交之前执行，且只能使用传入的 *sql.Tx
	// 写审计——任何一步失败都整笔回滚，状态不会停留在终态而审计缺失。
	// 这是 QA-0303 责任凭证的原子性边界（R79-2）：没有审计的确认等于没确认。
	DecideWithAudit(ctx context.Context, d AckDecision, to string, audit func(tx *sql.Tx, updated *Acknowledgement) error) (*Acknowledgement, error)
}

// ErrAckAlreadyExists 表示同一派单事件已有回执（唯一键冲突）。
var ErrAckAlreadyExists = errors.New("on-call acknowledgement already exists for target")

// ackRepo 是基于 database/sql 的仓储实现。
type ackRepo struct {
	db *sql.DB
}

// NewAcknowledgementRepository 创建回执仓储。db 为 nil 时返回 nil（未装配）。
func NewAcknowledgementRepository(db *sql.DB) AcknowledgementRepository {
	if db == nil {
		return nil
	}
	return &ackRepo{db: db}
}

const ackColumns = `id, tenant_id, target_type, target_id, assignee_id, status,
	version, reason, decided_at, policy_version, trace_id, escalated_to, created_at, updated_at`

func (r *ackRepo) CreatePending(ctx context.Context, in AckInput) (*Acknowledgement, error) {
	if in.TenantID <= 0 || in.TargetID <= 0 || in.AssigneeID <= 0 {
		return nil, fmt.Errorf("invalid on-call acknowledgement input")
	}
	if !IsValidAckStatus(AckStatusPending) {
		return nil, fmt.Errorf("invalid on-call acknowledgement initial status")
	}
	row := r.db.QueryRowContext(ctx, `
		INSERT INTO on_call_acknowledgements
			(tenant_id, target_type, target_id, assignee_id, status, version, policy_version, trace_id)
		VALUES ($1, $2, $3, $4, $5, 1, $6, $7)
		RETURNING `+ackColumns,
		in.TenantID, in.TargetType, in.TargetID, in.AssigneeID, AckStatusPending, in.PolicyVersion, in.TraceID,
	)
	ack, err := scanAck(row)
	if err != nil {
		// 唯一键冲突 → 同一派单事件已有回执。返回哨兵错误而不是包装成
		// 通用错误，让调用方能区分「重复派单」（幂等跳过）与「真失败」。
		if isUniqueViolation(err) {
			return nil, ErrAckAlreadyExists
		}
		return nil, fmt.Errorf("create on-call acknowledgement: %w", err)
	}
	return ack, nil
}

func (r *ackRepo) Get(ctx context.Context, tenantID, id int) (*Acknowledgement, error) {
	return ackGetOn(ctx, r.db, tenantID, id)
}

func (r *ackRepo) List(ctx context.Context, tenantID int, status string, assigneeID int) ([]*Acknowledgement, error) {
	query := `SELECT ` + ackColumns + ` FROM on_call_acknowledgements WHERE tenant_id = $1`
	args := []interface{}{tenantID}
	if status != "" {
		args = append(args, status)
		query += fmt.Sprintf(" AND status = $%d", len(args))
	}
	if assigneeID > 0 {
		args = append(args, assigneeID)
		query += fmt.Sprintf(" AND assignee_id = $%d", len(args))
	}
	query += " ORDER BY id ASC"
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list on-call acknowledgements: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*Acknowledgement
	for rows.Next() {
		ack, err := scanAck(rows)
		if err != nil {
			return nil, fmt.Errorf("scan on-call acknowledgement: %w", err)
		}
		out = append(out, ack)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate on-call acknowledgements: %w", err)
	}
	return out, nil
}

func (r *ackRepo) Decide(ctx context.Context, d AckDecision, to string) (*Acknowledgement, error) {
	return decideOn(ctx, r.db, d, to)
}

// DecideWithAudit 把状态 CAS 与审计写入放在同一事务里：任一步失败整笔回滚，
// 杜绝「状态已终态、审计却缺失」的半完成凭证（R79-2）。
//
// 审计 sink 走 ent.Client，而 ent 的 driver 由同一 *sql.DB（entsql.OpenDB）
// 构造，因此审计写入可以使用本事务的 *sql.Tx，与 CAS 同生共死。
func (r *ackRepo) DecideWithAudit(ctx context.Context, d AckDecision, to string, audit func(tx *sql.Tx, updated *Acknowledgement) error) (*Acknowledgement, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin acknowledgement transition tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	updated, err := decideOn(ctx, tx, d, to)
	if err != nil {
		return nil, err
	}
	if audit != nil {
		if auditErr := audit(tx, updated); auditErr != nil {
			// 审计失败必须让状态转换一起回滚——没有审计的责任凭证等于没有凭证。
			return nil, fmt.Errorf("record on-call acknowledgement audit: %w", auditErr)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit acknowledgement transition tx: %w", err)
	}
	committed = true
	return updated, nil
}

// ackRowQueryer 是 *sql.DB 与 *sql.Tx 的公共 QueryRow 能力，
// 让 CAS 语句既能在自动提交连接上执行，也能在显式事务内执行。
type ackRowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}

// decideOn 是 CAS 状态转换的唯一实现。q 为 *sql.DB（Decide）或 *sql.Tx
// （DecideWithAudit），两条入口共用同一份判定与错误映射，避免语义漂移。
func decideOn(ctx context.Context, q ackRowQueryer, d AckDecision, to string) (*Acknowledgement, error) {
	if d.ExpectedVersion <= 0 {
		return nil, ErrAckVersionConflict
	}
	if !CanTransitionAck(AckStatusPending, to) {
		return nil, ErrAckInvalidTransition
	}
	var reason interface{}
	if strings.TrimSpace(d.Reason) != "" {
		reason = strings.TrimSpace(d.Reason)
	}
	// CAS：WHERE 同时带 id / tenant_id / version / status=pending。
	// status 谓词让"迟到回调不改写终态"在 SQL 层成立，而不是靠应用层
	// 先读后写（那有 TOCTOU 窗口）。
	row := q.QueryRowContext(ctx, `
		UPDATE on_call_acknowledgements
		SET status = $1, version = version + 1, reason = $2, decided_at = NOW(), updated_at = NOW()
		WHERE id = $3 AND tenant_id = $4 AND version = $5 AND status = 'pending'
		RETURNING `+ackColumns,
		to, reason, d.ID, d.TenantID, d.ExpectedVersion,
	)
	ack, err := scanAck(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// 区分「不存在/跨租户」与「版本/状态失配」。
			existing, getErr := ackGetOn(ctx, q, d.TenantID, d.ID)
			if getErr != nil {
				if errors.Is(getErr, ErrAckNotFound) {
					return nil, ErrAckNotFound
				}
				return nil, getErr
			}
			if existing.Status != AckStatusPending {
				return nil, ErrAckTerminal
			}
			return nil, ErrAckVersionConflict
		}
		return nil, fmt.Errorf("decide on-call acknowledgement: %w", err)
	}
	return ack, nil
}

// ackGetOn 与 decideOn 共用同一句柄（*sql.DB 或 *sql.Tx）读取回执。
func ackGetOn(ctx context.Context, q ackRowQueryer, tenantID, id int) (*Acknowledgement, error) {
	row := q.QueryRowContext(ctx,
		`SELECT `+ackColumns+` FROM on_call_acknowledgements WHERE tenant_id = $1 AND id = $2`,
		tenantID, id)
	ack, err := scanAck(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrAckNotFound
		}
		return nil, fmt.Errorf("load on-call acknowledgement: %w", err)
	}
	return ack, nil
}

// rowScanner 抽象 *sql.Row 与 *sql.Rows 的公共 Scan 能力。
type rowScanner interface {
	Scan(dest ...interface{}) error
}

func scanAck(row rowScanner) (*Acknowledgement, error) {
	ack := &Acknowledgement{}
	var reason, policyVersion, traceID sql.NullString
	var decidedAt sql.NullTime
	var escalatedTo sql.NullInt64
	err := row.Scan(
		&ack.ID, &ack.TenantID, &ack.TargetType, &ack.TargetID, &ack.AssigneeID, &ack.Status,
		&ack.Version, &reason, &decidedAt, &policyVersion, &traceID, &escalatedTo,
		&ack.CreatedAt, &ack.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	ack.Reason = reason.String
	ack.PolicyVersion = policyVersion.String
	ack.TraceID = traceID.String
	if decidedAt.Valid {
		t := decidedAt.Time
		ack.DecidedAt = &t
	}
	if escalatedTo.Valid {
		v := int(escalatedTo.Int64)
		ack.EscalatedTo = &v
	}
	return ack, nil
}

// isUniqueViolation 判断错误是否为 PostgreSQL 唯一键冲突（SQLSTATE 23505）。
func isUniqueViolation(err error) bool {
	type sqlStater interface{ SQLState() string }
	var stater sqlStater
	if errors.As(err, &stater) {
		return stater.SQLState() == "23505"
	}
	return false
}
