// Package wsnotify bridges WebSocket notification pushes across processes.
//
// Production runs the HTTP/WebSocket server (ITSM_PROCESS_MODE=api) and the
// command-bus worker (ITSM_PROCESS_MODE=worker) in separate processes. Each
// process builds its own in-memory service.WebSocketHub, and only the api
// process has connected clients. The in_app notification delivery command runs
// in the worker process, so pushing straight into the worker's local hub
// reaches nobody: the notification row is committed, unread count is right, but
// the online user never receives a realtime frame until a page refresh.
//
// Fanout publishes every push to a Redis channel and every process that serves
// WebSocket clients subscribes and delivers to its own local hub. When Redis is
// absent the fanout degrades to process-local delivery, which is exactly the
// previous behaviour for single-process (mode=all) deployments.
//
// Redis 已配置但暂时不可达时不再永久降级（QA-0492）：api/all 进程的订阅在后台
// 按指数退避重建直到成功，worker 进程周期探测发布链路；生命周期状态机把
// disabled / unavailable / ready / recovering 分开暴露给健康检查与指标。
package wsnotify

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"sync"
	"time"

	service "itsm-backend/internal/services"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

const (
	// Channel is the Redis pub/sub channel carrying per-user WebSocket pushes.
	Channel = "itsm:ws:user-notify"

	// publishTimeout bounds a single PUBLISH so a degraded Redis can never
	// stall the notification command worker.
	publishTimeout = 2 * time.Second

	// subscribeConfirmTimeout 是单次订阅确认的等待上界；超时视为本次尝试失败，
	// 交给退避循环重建。
	subscribeConfirmTimeout = 5 * time.Second

	// subscribeIdleTimeout 是订阅连接空闲读超时的上界。读超时本身不是故障：
	// 它给循环一个周期性醒来的机会做 PING 健康探测。若上一个 PING 整整一个
	// 空闲周期都没有回 PONG，说明订阅连接已静默失效（对端消失、无 FIN），
	// 主动关闭并重建订阅。
	subscribeIdleTimeout = 5 * time.Second

	// reconnectBackoffMin / reconnectBackoffMax 是订阅重建的指数退避区间。
	reconnectBackoffMin = 250 * time.Millisecond
	reconnectBackoffMax = 5 * time.Second

	// publishProbeInterval 是 worker（发布侧）探测 Redis 连通性的周期。
	publishProbeInterval = 10 * time.Second

	// probeTimeout 是单次发布侧探测（PING）的耗时上界。
	probeTimeout = 2 * time.Second

	// logThrottle 是通道类告警日志的最小间隔：Redis 长时间不可用时不能每条
	// 通知都打一行告警（日志风暴比缺实时帧更难排查）。
	logThrottle = 30 * time.Second
)

// State 是跨进程实时通知通道的生命周期状态。
type State string

const (
	// StateDisabled：未配置 Redis（单进程部署），推送回退为进程内投递。
	StateDisabled State = "disabled"
	// StateUnavailable：已配置 Redis，但尚未建立可用通道（启动期不可用 / 持续失败）。
	StateUnavailable State = "unavailable"
	// StateReady：通道可用（订阅已确认 / 发布成功 / 发布侧探测成功）。
	StateReady State = "ready"
	// StateRecovering：通道此前就绪，现在连接失败，正在按退避策略重建。
	StateRecovering State = "recovering"
)

// Status 是通道状态的可观测快照。它只包含状态机与计数，不含租户/用户身份、
// 通知正文等敏感或高基数数据，可安全暴露给健康端点与日志。
type Status struct {
	State                State     `json:"state"`
	Configured           bool      `json:"configured"`
	Subscribed           bool      `json:"subscribed"`
	ConsecutiveFailures  uint64    `json:"consecutiveFailures"`
	SubscriberReconnects uint64    `json:"subscriberReconnects"`
	UpdatedAt            time.Time `json:"updatedAt"`
}

// Envelope is the JSON payload exchanged on Channel. TenantID + UserID are
// mandatory: the receiving hub delivers strictly inside that tenant boundary
// (SendToTenantUser), never as a tenant-wide broadcast.
type Envelope struct {
	TenantID int                      `json:"tenantId"`
	UserID   int                      `json:"userId"`
	Message  service.WebSocketMessage `json:"message"`
}

// Fanout is a userMessageSink for the notification delivery handler. It
// publishes pushes to Redis (so whichever process holds the client delivers
// them) and subscribes to that channel to feed the local WebSocketHub.
type Fanout struct {
	hub    *service.WebSocketHub
	pub    *redis.Client
	logger *zap.SugaredLogger

	now            func() time.Time
	backoffMin     time.Duration
	backoffMax     time.Duration
	probeInterval  time.Duration
	idleTimeout    time.Duration
	confirmTimeout time.Duration
	throttle       time.Duration

	mu             sync.Mutex
	state          State
	subscribed     bool
	everReady      bool
	consecFailures uint64
	reconnects     uint64
	lastWarnAt     time.Time
	updatedAt      time.Time
}

// New builds a Fanout over the process-local hub. pub may be nil: pushes are
// then delivered to the local hub directly (single-process fallback, state
// stays "disabled"). With a Redis client the initial state is "unavailable"
// until the subscriber is confirmed or a publish/probe succeeds.
func New(hub *service.WebSocketHub, pub *redis.Client, logger *zap.SugaredLogger) *Fanout {
	if logger == nil {
		logger = zap.NewNop().Sugar()
	}
	initial := StateUnavailable
	if pub == nil {
		initial = StateDisabled
	}
	now := time.Now
	f := &Fanout{
		hub:            hub,
		pub:            pub,
		logger:         logger,
		now:            now,
		backoffMin:     reconnectBackoffMin,
		backoffMax:     reconnectBackoffMax,
		probeInterval:  publishProbeInterval,
		idleTimeout:    subscribeIdleTimeout,
		confirmTimeout: subscribeConfirmTimeout,
		throttle:       logThrottle,
		state:          initial,
		updatedAt:      now(),
	}
	setStateGauge(initial)
	return f
}

// State 返回当前通道状态。
func (f *Fanout) State() State {
	if f == nil {
		return StateDisabled
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}

// Subscribed 报告当前进程是否持有已确认的频道订阅。
func (f *Fanout) Subscribed() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.subscribed
}

// Status 返回通道状态快照（供健康检查与测试断言）。
func (f *Fanout) Status() Status {
	if f == nil {
		return Status{State: StateDisabled}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return Status{
		State:                f.state,
		Configured:           f.pub != nil,
		Subscribed:           f.subscribed,
		ConsecutiveFailures:  f.consecFailures,
		SubscriberReconnects: f.reconnects,
		UpdatedAt:            f.updatedAt,
	}
}

// SendToUser delivers only in the current process. It exists to satisfy the
// handler's minimal sink contract; the realtime path always uses
// SendToTenantUser so the tenant boundary is enforced on both sides.
func (f *Fanout) SendToUser(userID int, message service.WebSocketMessage) {
	if f == nil || f.hub == nil {
		return
	}
	f.hub.SendToUser(userID, message)
}

// SendToTenantUser publishes the push for tenantID/userID. On any publish
// failure it falls back to local delivery and records the failure (throttled
// warning + state/metric): the persisted notification row stays authoritative
// and the WS frame is best-effort.
func (f *Fanout) SendToTenantUser(tenantID, userID int, message service.WebSocketMessage) {
	if f == nil || f.hub == nil || tenantID <= 0 || userID <= 0 {
		return
	}
	if f.pub == nil {
		fanoutPublishTotal.WithLabelValues("disabled").Inc()
		f.hub.SendToTenantUser(tenantID, userID, message)
		return
	}
	payload, err := json.Marshal(Envelope{TenantID: tenantID, UserID: userID, Message: message})
	if err != nil {
		fanoutPublishTotal.WithLabelValues("publish_failed").Inc()
		f.markFailed("marshal_failed", err)
		f.hub.SendToTenantUser(tenantID, userID, message)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	if err := f.pub.Publish(ctx, Channel, payload).Err(); err != nil {
		fanoutPublishTotal.WithLabelValues("publish_failed").Inc()
		f.markFailed("publish_failed", err)
		f.hub.SendToTenantUser(tenantID, userID, message)
		return
	}
	fanoutPublishTotal.WithLabelValues("published").Inc()
	f.markReady("publish_ok")
}

// Run 在承载 WebSocket 连接的进程（api/all）中维护跨进程订阅：订阅确认后状态
// 置为 ready；连接或确认失败时置为 recovering（此前就绪过）或 unavailable，并按
// 指数退避重建，直到 ctx 取消（订阅生命周期由应用退出上下文统一收口）。
// 未配置 Redis（pub 为 nil）时立即返回：单进程行为不变。
func (f *Fanout) Run(ctx context.Context) {
	if f == nil || f.pub == nil || f.hub == nil {
		return
	}
	backoff := f.backoffMin
	for {
		if ctx.Err() != nil {
			return
		}
		confirmed, err := f.subscribeOnce(ctx)
		if ctx.Err() != nil {
			// 应用退出：订阅连接已在 subscribeOnce 内关闭，清掉 subscribed 标志，
			// 避免退出后状态快照仍声称持有订阅。
			f.setUnsubscribed()
			return
		}
		f.setUnsubscribed()
		f.recordReconnect()
		if err == nil {
			err = errSubscriptionLost
		}
		f.markFailed("subscribe_failed", err)

		wait := backoff
		if confirmed {
			// 本次连接曾确认成功：快速恢复（退避回到起点），故障持续时间不会把
			// 恢复延迟拖到最大退避。
			backoff = f.backoffMin
			wait = f.backoffMin
		} else {
			backoff *= 2
			if backoff > f.backoffMax {
				backoff = f.backoffMax
			}
		}
		if !sleepCtx(ctx, wait) {
			return
		}
	}
}

// RunPublisher 在只承担发布职责的 worker 进程中维护通道状态：周期性 PING Redis
// （不订阅频道，订阅只属于 api/all），让「Redis 不可达 / 恢复」在健康与指标上
// 可见。Publish 本身是懒连接，这里只做状态探测；ctx 取消即退出。
func (f *Fanout) RunPublisher(ctx context.Context) {
	if f == nil || f.pub == nil {
		return
	}
	backoff := f.backoffMin
	for {
		if ctx.Err() != nil {
			return
		}
		probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
		err := f.pub.Ping(probeCtx).Err()
		cancel()
		if ctx.Err() != nil {
			return
		}
		wait := f.probeInterval
		if err != nil {
			f.markFailed("publish_probe_failed", err)
			wait = backoff
			backoff *= 2
			if backoff > f.backoffMax {
				backoff = f.backoffMax
			}
		} else {
			f.markReady("publish_probe_ok")
			backoff = f.backoffMin
		}
		if !sleepCtx(ctx, wait) {
			return
		}
	}
}

// subscribeOnce 建立一次订阅并转发消息，阻塞直到连接/订阅失败或 ctx 取消。
// confirmed 表示本次调用期间至少确认过一次订阅（用于重置退避）。
func (f *Fanout) subscribeOnce(ctx context.Context) (confirmed bool, err error) {
	pubsub := f.pub.Subscribe(ctx, Channel)
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	defer func() { _ = pubsub.Close() }()

	// Receive 阻塞期间不会响应 ctx 取消：由 watcher 关闭 pubsub 解除阻塞，
	// 保证应用退出时订阅 goroutine 不滞留。
	go func() {
		select {
		case <-ctx.Done():
			_ = pubsub.Close()
		case <-stopWatch:
		}
	}()

	confirmCtx, cancel := context.WithTimeout(ctx, f.confirmTimeout)
	_, err = pubsub.Receive(confirmCtx)
	cancel()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, ctxErr
		}
		return false, err
	}
	confirmed = true
	f.markSubscribed()

	pingOutstanding := false
	for {
		msg, recvErr := pubsub.ReceiveTimeout(ctx, f.idleTimeout)
		if recvErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return confirmed, ctxErr
			}
			if isReceiveTimeout(recvErr) {
				// 空闲超时不是故障：发一次 PING 确认订阅连接还活着。上一个
				// PING 在整整一个空闲周期内都没回 PONG，就判定连接已静默失效。
				if pingOutstanding {
					return confirmed, errSubscriptionStale
				}
				pingCtx, pingCancel := context.WithTimeout(ctx, probeTimeout)
				pingErr := pubsub.Ping(pingCtx)
				pingCancel()
				if pingErr != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return confirmed, ctxErr
					}
					return confirmed, pingErr
				}
				pingOutstanding = true
				continue
			}
			return confirmed, recvErr
		}
		pingOutstanding = false
		switch m := msg.(type) {
		case *redis.Message:
			f.deliverEnvelope([]byte(m.Payload))
		case *redis.Subscription:
			// go-redis 重连后会重新下发订阅确认：仍然是通道就绪的证据。
			f.markSubscribed()
		case *redis.Pong:
		}
	}
}

// isReceiveTimeout 识别 PubSub 读超时错误。go-redis 在 allowTimeout=true 时
// 把网络超时视为连接仍可用（isBadConn 返回 false），所以超时不会导致底层
// 连接被丢弃，可以继续在同一连接上 Receive。
func isReceiveTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// deliverEnvelope delivers one raw channel payload to the local hub. Malformed
// or unscoped payloads are dropped (fail closed) and reported.
func (f *Fanout) deliverEnvelope(payload []byte) bool {
	var env Envelope
	if err := json.Unmarshal(payload, &env); err != nil {
		fanoutEnvelopesDroppedTotal.WithLabelValues("malformed").Inc()
		f.warnThrottled("websocket fanout dropped malformed payload", err)
		return false
	}
	if env.TenantID <= 0 || env.UserID <= 0 {
		fanoutEnvelopesDroppedTotal.WithLabelValues("unscoped").Inc()
		f.warnThrottled("websocket fanout dropped payload without tenant/user scope", nil)
		return false
	}
	f.hub.SendToTenantUser(env.TenantID, env.UserID, env.Message)
	fanoutEnvelopesDeliveredTotal.Inc()
	return true
}

var errSubscriptionLost = &subscriptionLostError{}

type subscriptionLostError struct{}

func (*subscriptionLostError) Error() string {
	return "redis notification subscription lost"
}

var errSubscriptionStale = &subscriptionStaleError{}

type subscriptionStaleError struct{}

func (*subscriptionStaleError) Error() string {
	return "redis notification subscription connection is stale (no pong)"
}

// markSubscribed 记录订阅确认：状态推进到 ready，清空连续失败计数。
func (f *Fanout) markSubscribed() {
	f.mu.Lock()
	prev := f.state
	f.subscribed = true
	f.consecFailures = 0
	changed := prev != StateReady
	if changed {
		f.state = StateReady
		f.everReady = true
		f.updatedAt = f.now()
	}
	f.mu.Unlock()
	if changed {
		setStateGauge(StateReady)
		f.logger.Infow("websocket notification fanout subscriber ready", "from", string(prev))
	}
}

func (f *Fanout) setUnsubscribed() {
	f.mu.Lock()
	f.subscribed = false
	f.mu.Unlock()
}

func (f *Fanout) recordReconnect() {
	f.mu.Lock()
	f.reconnects++
	f.mu.Unlock()
	fanoutSubscriberReconnectsTotal.Inc()
}

// markReady 记录一次成功证据（发布成功 / 发布侧探测成功），把状态推进到 ready。
func (f *Fanout) markReady(event string) {
	f.mu.Lock()
	prev := f.state
	f.consecFailures = 0
	changed := prev != StateReady
	if changed {
		f.state = StateReady
		f.everReady = true
		f.updatedAt = f.now()
	}
	f.mu.Unlock()
	if changed {
		setStateGauge(StateReady)
		f.logger.Infow("websocket notification fanout ready", "event", event, "from", string(prev))
	}
}

// markFailed 记录一次失败证据：此前就绪过进入 recovering（按退避重建），从未
// 就绪则保持 unavailable。告警日志按 throttle 节流，且只带事件名、状态与错误，
// 不记录租户/用户身份或通知正文。
func (f *Fanout) markFailed(event string, err error) {
	f.mu.Lock()
	prev := f.state
	f.consecFailures++
	next := StateUnavailable
	if f.everReady {
		next = StateRecovering
	}
	changed := prev != next
	if changed {
		f.state = next
		f.updatedAt = f.now()
	}
	logNow := f.lastWarnAt.IsZero() || f.now().Sub(f.lastWarnAt) >= f.throttle
	if logNow {
		f.lastWarnAt = f.now()
	}
	f.mu.Unlock()
	if changed {
		setStateGauge(next)
	}
	if logNow {
		if err != nil {
			f.logger.Warnw("websocket notification fanout degraded",
				"event", event, "state", string(next), "error", err)
		} else {
			f.logger.Warnw("websocket notification fanout degraded",
				"event", event, "state", string(next))
		}
	}
}

// warnThrottled 按 throttle 节流输出告警，避免异常载荷或长时间故障造成日志风暴。
func (f *Fanout) warnThrottled(msg string, err error) {
	f.mu.Lock()
	logNow := f.lastWarnAt.IsZero() || f.now().Sub(f.lastWarnAt) >= f.throttle
	if logNow {
		f.lastWarnAt = f.now()
	}
	f.mu.Unlock()
	if !logNow {
		return
	}
	if err != nil {
		f.logger.Warnw(msg, "error", err)
		return
	}
	f.logger.Warnw(msg)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
