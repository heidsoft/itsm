package commandbus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"itsm-backend/common"
	"itsm-backend/common/tenantctx"
	"itsm-backend/ent"
	"itsm-backend/ent/operationalcommand"

	"go.uber.org/zap"
)

// ChangeRoutingDepartmentKey stores the creator department snapshot for change routing.
const ChangeRoutingDepartmentKey = "routingDepartmentId"

const (
	StatusPending    = "pending"
	StatusProcessing = "processing"
	StatusSucceeded  = "succeeded"
	StatusDeadLetter = "dead_letter"
	StatusCancelled  = "cancelled"

	CommandStartBPMN               = "workflow.start"
	CommandExecuteBPMNServiceTask  = "workflow.service_task.execute"
	CommandDeliverNotification     = "notification.deliver"
	CommandProcessCMDBImport       = "cmdb.import.process"
	CommandProcessCMDBExport       = "cmdb.export.process"
	CommandRunCMDBCloudDiscovery   = "cmdb.cloud_discovery.run"
	CommandExecuteTicketRules      = "ticket.rules.execute"
	CommandSyncTicketFeishu        = "ticket.feishu.sync"
	CommandExecuteIncidentRules    = "incident.rules.execute"
	CommandDeliverIncidentAlert    = "incident.alert.deliver"
	CommandExecuteProvisioningTask = "provisioning.task.execute"
	CommandDeliverServiceRequest   = "service_request.fulfillment.deliver"
	// CommandFinalizeServiceRequestDelivery 是交付事务提交后的幂等收口补偿命令：
	// 覆盖 SLA 首响/解决写入与流程作业任务推进，失败由 worker 自动重试，
	// 重试耗尽进 dead_letter 并复用 handlers/operations 的可见运营重放入口。
	CommandFinalizeServiceRequestDelivery = "service_request.delivery.finalize"
	CommandSendIntakeEmail                = "email_intake.email.send"
	CommandProcessIntakeEmail             = "email_intake.message.process"
	CommandSyncKnowledgeVector            = "knowledge.vector.sync"
	CommandTenantBootstrapInstall         = "tenant.bootstrap.install"
	CommandExecuteAITool                  = "ai.tool.execute"
)

var errHandlerFinished = errors.New("command handler finished")

var ErrLeaseLost = errors.New("operational command lease lost")

type Handler func(context.Context, *ent.OperationalCommand) error

type Registry struct {
	mu       sync.RWMutex
	handlers map[string]Handler
}

func NewRegistry() *Registry { return &Registry{handlers: make(map[string]Handler)} }

func ValidateStorage(ctx context.Context, client *ent.Client) error {
	if client == nil {
		return fmt.Errorf("operational command storage client is required")
	}
	systemCtx := tenantctx.SystemContext(ctx, "commandbus:readiness", "verify durable command storage before serving traffic")
	if _, err := client.OperationalCommand.Query().Limit(1).All(systemCtx); err != nil {
		return fmt.Errorf("operational command storage is not ready: %w", err)
	}
	if _, err := client.NotificationDelivery.Query().Limit(1).All(systemCtx); err != nil {
		return fmt.Errorf("notification delivery audit storage is not ready: %w", err)
	}
	return nil
}

func (r *Registry) Register(commandType string, handler Handler) error {
	if commandType == "" || handler == nil {
		return fmt.Errorf("command type and handler are required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.handlers[commandType]; exists {
		return fmt.Errorf("handler already registered for %s", commandType)
	}
	r.handlers[commandType] = handler
	return nil
}

func (r *Registry) Get(commandType string) (Handler, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	h, ok := r.handlers[commandType]
	return h, ok
}

type EnqueueRequest struct {
	TenantID       int
	CommandType    string
	AggregateType  string
	AggregateID    int
	IdempotencyKey string
	Payload        map[string]interface{}
	MaxAttempts    int
}

// validateEnqueueRequest 校验命令身份，并在上下文携带租户时拒绝跨租户入箱。
// 原生 SQL 路径绕过了 ent 的写守卫，这里补齐同等约束。
func validateEnqueueRequest(ctx context.Context, req EnqueueRequest) error {
	if req.TenantID <= 0 || req.AggregateID <= 0 || req.CommandType == "" || req.AggregateType == "" || req.IdempotencyKey == "" {
		return fmt.Errorf("invalid operational command")
	}
	if tid, ok := tenantctx.TenantID(ctx); ok && !tenantctx.IsSystemBypass(ctx) && tid != req.TenantID {
		return fmt.Errorf("tenant guard: enqueue command for tenant %d in tenant %d context (cross-tenant enqueue blocked)", req.TenantID, tid)
	}
	return nil
}

func Enqueue(ctx context.Context, client *ent.Client, req EnqueueRequest) (*ent.OperationalCommand, error) {
	return enqueue(ctx, client.OperationalCommand.Create(), req)
}

func EnqueueTx(ctx context.Context, tx *ent.Tx, req EnqueueRequest) (*ent.OperationalCommand, error) {
	return enqueue(ctx, tx.OperationalCommand.Create(), req)
}

// EnqueueTxIdempotent 在 *ent.Tx 内入箱命令；幂等键已存在是正常返回，不是错误。
//
// operational_commands 上有 (tenant_id, command_type, idempotency_key) 唯一索引。
// 事务内先查后插挡不住并发：两个未提交事务都查不到行时会同时 INSERT，输的一方撞
// 唯一约束，PostgreSQL 随即把整条事务标记为 aborted(25P02)，同事务内的业务写入
// （SLA 违规记录、预警历史、审批链）会被连坐回滚。
// 因此这里用单条 INSERT ... ON CONFLICT DO NOTHING 做原子判重：冲突在语句级被
// 吞掉，事务保持可用，RowsAffected==0 即表示命令已存在。
//
// 返回值：命令实体、是否已存在（true 表示命中幂等、本次未插入）、错误。
func EnqueueTxIdempotent(ctx context.Context, tx *ent.Tx, req EnqueueRequest) (*ent.OperationalCommand, bool, error) {
	if tx == nil {
		return nil, false, fmt.Errorf("EnqueueTxIdempotent requires non-nil tx")
	}
	if err := validateEnqueueRequest(ctx, req); err != nil {
		return nil, false, err
	}
	payload, err := json.Marshal(req.Payload)
	if err != nil {
		return nil, false, fmt.Errorf("marshal operational command payload: %w", err)
	}
	maxAttempts := req.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 8
	}
	now := time.Now()
	// 原生语句不经过 ent 的租户写守卫，validateEnqueueRequest 已先行校验上下文租户。
	result, err := tx.ExecContext(ctx, `
		INSERT INTO operational_commands
			(tenant_id, command_type, aggregate_type, aggregate_id, idempotency_key, payload,
			 status, attempt, max_attempts, available_at, fencing_token, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'pending', 0, $7, $8, 0, $8, $8)
		ON CONFLICT (tenant_id, command_type, idempotency_key) DO NOTHING
	`, req.TenantID, req.CommandType, req.AggregateType, req.AggregateID, req.IdempotencyKey, string(payload), maxAttempts, now)
	if err != nil {
		return nil, false, fmt.Errorf("insert operational command: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return nil, false, fmt.Errorf("inspect operational command insert: %w", err)
	}
	if inserted == 0 {
		return nil, true, nil
	}
	cmd, err := tx.OperationalCommand.Query().
		Where(
			operationalcommand.TenantIDEQ(req.TenantID),
			operationalcommand.CommandTypeEQ(req.CommandType),
			operationalcommand.IdempotencyKeyEQ(req.IdempotencyKey),
		).
		Only(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("load enqueued operational command: %w", err)
	}
	return cmd, false, nil
}

// EnqueueSQLTx lets domain repositories that already own a database/sql
// transaction participate in the same durable outbox without opening a second
// Ent transaction. The business write and command therefore commit or roll
// back together.
func EnqueueSQLTx(ctx context.Context, tx *sql.Tx, req EnqueueRequest) error {
	if tx == nil {
		return fmt.Errorf("operational command SQL transaction is required")
	}
	if err := validateEnqueueRequest(ctx, req); err != nil {
		return err
	}
	maxAttempts := req.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 8
	}
	payload, err := json.Marshal(req.Payload)
	if err != nil {
		return fmt.Errorf("marshal operational command payload: %w", err)
	}
	now := time.Now()
	// 幂等键重复必须是正常返回：裸 INSERT 撞唯一约束会让调用方整条事务 aborted，
	// 审批链、变更状态等业务写入被连坐回滚。ON CONFLICT 在语句级吞掉重复。
	_, err = tx.ExecContext(ctx, `
		INSERT INTO operational_commands
			(tenant_id, command_type, aggregate_type, aggregate_id, idempotency_key, payload,
			 status, attempt, max_attempts, available_at, fencing_token, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'pending', 0, $7, $8, 0, $8, $8)
		ON CONFLICT (tenant_id, command_type, idempotency_key) DO NOTHING
	`, req.TenantID, req.CommandType, req.AggregateType, req.AggregateID, req.IdempotencyKey, string(payload), maxAttempts, now)
	if err != nil {
		return fmt.Errorf("insert operational command: %w", err)
	}
	return nil
}

func enqueue(ctx context.Context, create *ent.OperationalCommandCreate, req EnqueueRequest) (*ent.OperationalCommand, error) {
	if req.TenantID <= 0 || req.AggregateID <= 0 || req.CommandType == "" || req.AggregateType == "" || req.IdempotencyKey == "" {
		return nil, fmt.Errorf("invalid operational command")
	}
	maxAttempts := req.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 8
	}
	return create.
		SetTenantID(req.TenantID).
		SetCommandType(req.CommandType).
		SetAggregateType(req.AggregateType).
		SetAggregateID(req.AggregateID).
		SetIdempotencyKey(req.IdempotencyKey).
		SetPayload(req.Payload).
		SetMaxAttempts(maxAttempts).
		Save(ctx)
}

type Worker struct {
	client       *ent.Client
	registry     *Registry
	logger       *zap.SugaredLogger
	owner        string
	leaseTTL     time.Duration
	pollInterval time.Duration
	now          func() time.Time

	// heartbeatHook 是消费循环的活体信号：每轮迭代与每次租约续期都会调用，
	// 供 worker 健康面区分「在消费」与「卡死」。必须在 Run 之前设置。
	heartbeatHook func()
}

func NewWorker(client *ent.Client, registry *Registry, logger *zap.SugaredLogger, owner string) *Worker {
	return &Worker{
		client: client, registry: registry, logger: logger, owner: owner,
		leaseTTL: time.Minute, pollInterval: time.Second, now: time.Now,
	}
}

// SetHeartbeatHook 设置消费循环进度回调（每轮迭代与每次租约续期调用一次）。
// 回调会被并发调用（主循环与租约续期 goroutine），实现必须并发安全。
// 必须在 Run 之前设置；传 nil 表示关闭回调。
func (w *Worker) SetHeartbeatHook(fn func()) {
	w.heartbeatHook = fn
}

func (w *Worker) beat() {
	if w.heartbeatHook != nil {
		w.heartbeatHook()
	}
}

func (w *Worker) Run(ctx context.Context) {
	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()
	for {
		processed, err := w.RunOnce(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			w.logger.Errorw("operational command worker iteration failed", "error", err, "owner", w.owner)
		}
		// 一轮迭代结束即代表消费循环仍在推进（无论本轮是否有命令）。
		w.beat()
		if processed {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	now := w.now()
	systemCtx := tenantctx.SystemContext(ctx, "commandbus:claim", "claim one due command across tenants")
	candidate, err := w.client.OperationalCommand.Query().
		Where(
			operationalcommand.AvailableAtLTE(now),
			operationalcommand.Or(
				operationalcommand.StatusEQ(StatusPending),
				operationalcommand.And(
					operationalcommand.StatusEQ(StatusProcessing),
					operationalcommand.LeaseExpiresAtLT(now),
				),
			),
		).
		Order(ent.Asc(operationalcommand.FieldAvailableAt), ent.Asc(operationalcommand.FieldID)).
		First(systemCtx)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	claimed, err := w.client.OperationalCommand.UpdateOneID(candidate.ID).
		Where(
			operationalcommand.FencingTokenEQ(candidate.FencingToken),
			operationalcommand.Or(
				operationalcommand.StatusEQ(StatusPending),
				operationalcommand.And(operationalcommand.StatusEQ(StatusProcessing), operationalcommand.LeaseExpiresAtLT(now)),
			),
		).
		SetStatus(StatusProcessing).
		SetLeaseOwner(w.owner).
		SetLeaseExpiresAt(now.Add(w.leaseTTL)).
		AddFencingToken(1).
		AddAttempt(1).
		Save(systemCtx)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	handler, ok := w.registry.Get(claimed.CommandType)
	if !ok {
		return true, w.fail(systemCtx, claimed, fmt.Errorf("no handler registered for %s", claimed.CommandType))
	}
	handlerCtx, cancelHandler := context.WithCancelCause(tenantctx.WithTenantID(ctx, claimed.TenantID))
	heartbeatDone := make(chan error, 1)
	go w.heartbeat(handlerCtx, claimed, cancelHandler, heartbeatDone)
	handlerErr := handler(handlerCtx, claimed)
	cancelHandler(errHandlerFinished)
	heartbeatErr := <-heartbeatDone
	if heartbeatErr != nil {
		return true, heartbeatErr
	}
	if handlerErr != nil {
		return true, w.fail(systemCtx, claimed, handlerErr)
	}
	_, err = w.client.OperationalCommand.UpdateOneID(claimed.ID).
		Where(operationalcommand.StatusEQ(StatusProcessing), operationalcommand.LeaseOwnerEQ(w.owner), operationalcommand.FencingTokenEQ(claimed.FencingToken)).
		SetStatus(StatusSucceeded).
		SetCompletedAt(w.now()).
		ClearLeaseOwner().
		ClearLeaseExpiresAt().
		ClearLastError().
		Save(systemCtx)
	if ent.IsNotFound(err) {
		return true, ErrLeaseLost
	}
	return true, err
}

func (w *Worker) heartbeat(ctx context.Context, cmd *ent.OperationalCommand, cancel context.CancelCauseFunc, done chan<- error) {
	interval := w.leaseTTL / 3
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			done <- nil
			return
		case <-ticker.C:
			// 长耗时命令执行期间主循环阻塞在 handler 内，租约续期成功同样证明
			// 消费循环存活（续期失败会在下方走 ErrLeaseLost / err 路径）。
			w.beat()
			systemCtx := tenantctx.SystemContext(ctx, "commandbus:heartbeat", "extend an owned operational command lease")
			_, err := w.client.OperationalCommand.UpdateOneID(cmd.ID).
				Where(operationalcommand.StatusEQ(StatusProcessing), operationalcommand.LeaseOwnerEQ(w.owner), operationalcommand.FencingTokenEQ(cmd.FencingToken)).
				SetLeaseExpiresAt(w.now().Add(w.leaseTTL)).Save(systemCtx)
			if ent.IsNotFound(err) {
				cancel(ErrLeaseLost)
				done <- ErrLeaseLost
				return
			}
			if err != nil {
				// RunOnce stops the heartbeat when the handler returns. An interrupted
				// renewal in that case must still reach the fenced final update.
				if errors.Is(err, context.Canceled) && context.Cause(ctx) == errHandlerFinished {
					done <- nil
					return
				}
				cancel(err)
				done <- err
				return
			}
		}
	}
}

func (w *Worker) fail(ctx context.Context, cmd *ent.OperationalCommand, cause error) error {
	status := StatusPending
	// 三类终态分支：
	//  1) 耗尽重试次数（Attempt >= MaxAttempts）或确定性拒绝（common.TerminalError）：进 dead_letter
	//     供人工排查——这部分是「值得告警」的死信。确定性拒绝重试必然得到同一结果，却会让
	//     业务副作用随退避叠加（工单自动化 escalate 实测把 low 连抬到 urgent），故首次即终态。
	//  2) 目标聚合已不存在（被删除）：outbox 模式下命令与业务同事务写入，执行时聚合不可见即意味着
	//     已删除，重试毫无意义。这类命令直接置为 cancelled（终态、与人工取消同义），不再污染
	//     死信队列、不再触发死信告警（prod 曾因此一次性制造 200+ 条死信）。
	if cmd.Attempt >= cmd.MaxAttempts || common.IsTerminalError(cause) {
		status = StatusDeadLetter
	} else if isAggregateGone(cause) {
		status = StatusCancelled
	}
	delay := time.Duration(math.Min(math.Pow(2, float64(cmd.Attempt)), 300)) * time.Second
	update := w.client.OperationalCommand.UpdateOneID(cmd.ID).
		Where(operationalcommand.StatusEQ(StatusProcessing), operationalcommand.LeaseOwnerEQ(w.owner), operationalcommand.FencingTokenEQ(cmd.FencingToken)).
		SetStatus(status).
		SetLastError(truncateError(cause)).
		ClearLeaseOwner().
		ClearLeaseExpiresAt()
	if status == StatusPending {
		update.SetAvailableAt(w.now().Add(delay))
	} else {
		update.SetCompletedAt(w.now())
	}
	if _, err := update.Save(ctx); ent.IsNotFound(err) {
		return ErrLeaseLost
	} else if err != nil {
		return err
	}
	w.logger.Warnw("operational command failed", "command_id", cmd.ID, "command_type", cmd.CommandType,
		"tenant_id", cmd.TenantID, "attempt", cmd.Attempt, "status", status, "error", cause)
	return nil
}

func truncateError(err error) string {
	if err == nil {
		return ""
	}
	// PostgreSQL text rejects NUL and invalid UTF-8. Keep the Ent byte
	// limit without splitting a rune or allocating for an unbounded error.
	const limit = 2000
	message := err.Error()
	var out strings.Builder
	out.Grow(min(len(message), limit))
	for _, r := range message {
		if r == 0 {
			r = utf8.RuneError
		}
		if out.Len()+utf8.RuneLen(r) > limit {
			break
		}
		out.WriteRune(r)
	}
	return out.String()
}

// isAggregateGone 判断命令失败是否因为目标聚合已不存在（被删除）。
// 命中即视为命令已无意义，worker 应直接置为 cancelled 而非 dead_letter。
// 覆盖两类错误：ent 原生 *ent.NotFoundError，以及领域层 common.NewNotFoundError
// 返回的 *common.AppError（ErrCodeNotFound）——后者是 handler 在聚合缺失时的实际返回，
// 之前因未被 errors.As 识别而走满 8 次重试才进死信，正是缺陷①的根因。
func isAggregateGone(err error) bool {
	var notFound *ent.NotFoundError
	if errors.As(err, &notFound) {
		return true
	}
	var appErr *common.AppError
	if errors.As(err, &appErr) && appErr.Code == common.ErrCodeNotFound {
		return true
	}
	return false
}
