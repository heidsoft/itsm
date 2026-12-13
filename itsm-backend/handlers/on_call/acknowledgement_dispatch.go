// Package on_call 的派单接线与超时升级（QA-0303 Slice C）。
//
// 契约见 docs/engineering/qa-0303-oncall-ack-contract.md §2/§3：
//   - 派单成功即创建 pending 回执（同一派单事件一条，重复派单幂等）
//   - 超时未回执 → escalated；迟到的人工确认不得改写终态
//
// 为什么不在事件创建事务里建回执：回执表走原生 SQL（不进 ent schema），
// 而事件创建走 ent 事务——两者无法共享同一个 tx handle。若强行"同事务"，
// 只能靠「先建事件、提交后再建回执」，那就不是同事务了；反过来先建回执
// 再建事件，事件失败会留下孤儿回执。因此本文件采用**幂等补偿**语义：
// 回执由唯一键 (tenant_id, target_type, target_id) 保证不重复，事件失败时
// 回执被删除（补偿），或标记为无效。
//
// 实际取舍：这里选择「事件成功后建回执 + 建回执失败不阻断事件主流程」
// ——理由是回执是**责任凭证**而不是业务主键：回执写不进去时事件已经受理，
// 若因此让事件创建失败，反而造成「派单失败」的真实故障。回执缺失会被
// 监控发现（列表面查不到 pending），且派单重试会补建（幂等）。
package on_call

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.uber.org/zap"
)

// AckDispatcher 是派单接线与超时升级的领域入口。
type AckDispatcher struct {
	svc    *AckService
	logger *zap.SugaredLogger
	now    func() time.Time
}

// NewAckDispatcher 创建派单接线器。
//
// svc 为 nil 或仓储未装配时返回 nil（派单路径据此跳过回执建立）。
func NewAckDispatcher(svc *AckService) *AckDispatcher {
	if svc == nil || !svc.Enabled() {
		return nil
	}
	return &AckDispatcher{svc: svc, logger: zap.NewNop().Sugar(), now: time.Now}
}

// SetLogger 注入日志器；未注入时用 nop（不打印但不影响行为）。
func (d *AckDispatcher) SetLogger(logger *zap.SugaredLogger) {
	if d == nil {
		return
	}
	if logger != nil {
		d.logger = logger
	}
}

// DispatchRecords 为一次成功派单建立 pending 回执。
//
// 幂等：同一 (tenant, target_type, target_id) 已有回执时返回既有回执，
// 不报错、不产生第二条（契约 §3.1）。这让派单路径可以安全重试。
//
// targetID <= 0 或 assigneeID <= 0 时不建回执（没有明确责任人的派单
// 建不出有意义的回执）——返回 nil, nil 表示"无需回执"，不是错误。
func (d *AckDispatcher) DispatchRecords(ctx context.Context, tenantID int, targetType string, targetID, assigneeID int, policyVersion, traceID string) (*Acknowledgement, error) {
	if d == nil || d.svc == nil {
		return nil, nil
	}
	if targetID <= 0 || assigneeID <= 0 {
		return nil, nil
	}
	ack, err := d.svc.CreatePending(ctx, AckInput{
		TenantID:      tenantID,
		TargetType:    targetType,
		TargetID:      targetID,
		AssigneeID:    assigneeID,
		PolicyVersion: policyVersion,
		TraceID:       traceID,
	})
	if err != nil {
		// 派单主流程不应因凭证写失败而失败（回执是凭证不是业务主键），
		// 但必须留下可观察信号——否则"值班人从未收到确认请求"会静默发生。
		d.logger.Warnw("Failed to create on-call acknowledgement for dispatch",
			"tenant_id", tenantID, "target_type", targetType, "target_id", targetID,
			"assignee_id", assigneeID, "error", err)
		return nil, fmt.Errorf("create on-call acknowledgement for dispatch: %w", err)
	}
	return ack, nil
}

// EscalationResult 是一次超时升级扫描的结果。
type EscalationResult struct {
	Scanned   int
	Escalated int
}

// EscalateOverdue 把超过 ack 时限仍未回执的 pending 回执升级为 escalated。
//
// 幂等与并发：状态转换走同一套 CAS（status='pending' + version 谓词），
// 多 worker 并发扫描时只有一个能把某条回执从 pending 推到 escalated
// ——其余的收到 ErrAckTerminal / ErrAckVersionConflict 并跳过。
//
// ackAfter 是「派单后多久仍未回执即升级」的时限。
func (d *AckDispatcher) EscalateOverdue(ctx context.Context, tenantID int, ackAfter time.Duration, limit int) (*EscalationResult, error) {
	if d == nil || d.svc == nil {
		return nil, nil
	}
	if ackAfter <= 0 || limit <= 0 {
		return nil, fmt.Errorf("invalid on-call escalation parameters")
	}
	deadline := d.now().Add(-ackAfter)
	pending, err := d.svc.List(ctx, tenantID, AckStatusPending, 0)
	if err != nil {
		return nil, fmt.Errorf("list pending on-call acknowledgements: %w", err)
	}
	result := &EscalationResult{}
	for _, ack := range pending {
		if result.Scanned >= limit {
			break
		}
		if ack.CreatedAt.After(deadline) {
			continue
		}
		result.Scanned++
		escalated, err := d.svc.Escalate(ctx, AckDecision{
			TenantID:        tenantID,
			ID:              ack.ID,
			ActorID:         ack.AssigneeID,
			ExpectedVersion: ack.Version,
		}, "system_escalation")
		if err != nil {
			// 已被人工确认（终态）或被其它 worker 抢先升级 → 跳过，不算失败。
			// 这是「超时与人工竞争」的标准结局（契约 §3.3）。
			if isBenignEscalationSkip(err) {
				continue
			}
			return result, fmt.Errorf("escalate on-call acknowledgement %d: %w", ack.ID, err)
		}
		if escalated != nil {
			result.Escalated++
		}
	}
	return result, nil
}

// isBenignEscalationSkip 判断升级失败是否属于「良性跳过」。
//
// 良性 = 有人抢先做了（人工已确认 → 终态；另一 worker 已升级 → 版本冲突）。
// 这两种情况都说明回执已有确定状态，扫描器不该报错。
func isBenignEscalationSkip(err error) bool {
	return errors.Is(err, ErrAckTerminal) || errors.Is(err, ErrAckVersionConflict)
}

// AckTenantLister 枚举需要扫描的租户 ID。
//
// 跨租户枚举由调用方在 SystemContext 下完成（与 SLA watcher、
// service-request approval repair 同范式）；本包只消费租户 ID 列表，
// 不持有 ent.Client，便于用假 lister 做确定性测试。
type AckTenantLister func(ctx context.Context) ([]int, error)

// RunEscalationWorker 启动超时升级的定时扫描循环。
//
// 幂等与并发沿用 EscalateOverdue 的 CAS 语义：多实例部署时只有一个 worker
// 能把某条回执从 pending 推到 escalated，其余实例拿到 ErrAckTerminal /
// ErrAckVersionConflict 后良性跳过，不会重复升级。
//
// tenants 为 nil 或 dispatcher 未装配时直接返回——"回执能力未启用"的部署
// 形态行为不变。interval / ackAfter / limit 非正时取保守默认值，避免配置
// 缺失导致"不扫描"或"无限扫"这两种 silence failure。
func (d *AckDispatcher) RunEscalationWorker(ctx context.Context, tenants AckTenantLister, interval, ackAfter time.Duration, limit int) {
	if d == nil || d.svc == nil || tenants == nil {
		return
	}
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	if ackAfter <= 0 {
		ackAfter = 15 * time.Minute
	}
	if limit <= 0 {
		limit = 100
	}
	d.logger.Infow("Starting on-call acknowledgement escalation worker",
		"interval", interval.String(), "ack_after", ackAfter.String(), "limit", limit)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			d.logger.Info("On-call acknowledgement escalation worker stopped")
			return
		case <-ticker.C:
		}

		ids, err := tenants(ctx)
		if err != nil {
			d.logger.Warnw("Failed to list tenants for on-call ack escalation", "error", err)
			continue
		}
		for _, tenantID := range ids {
			if tenantID <= 0 {
				continue
			}
			result, err := d.EscalateOverdue(ctx, tenantID, ackAfter, limit)
			if err != nil {
				d.logger.Warnw("On-call ack escalation scan failed", "tenant_id", tenantID, "error", err)
				continue
			}
			if result != nil && result.Escalated > 0 {
				d.logger.Infow("On-call ack escalated", "tenant_id", tenantID, "escalated", result.Escalated)
			}
		}
	}
}
