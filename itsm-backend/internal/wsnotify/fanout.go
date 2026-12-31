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
// absent or unreachable the fanout degrades to process-local delivery, which is
// exactly the previous behaviour for single-process (mode=all) deployments.
package wsnotify

import (
	"context"
	"encoding/json"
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
)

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
}

// New builds a Fanout over the process-local hub. pub may be nil: pushes are
// then delivered to the local hub directly (single-process fallback).
func New(hub *service.WebSocketHub, pub *redis.Client, logger *zap.SugaredLogger) *Fanout {
	if logger == nil {
		logger = zap.NewNop().Sugar()
	}
	return &Fanout{hub: hub, pub: pub, logger: logger}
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
// failure it falls back to local delivery and logs a warning: the persisted
// notification row stays authoritative and the WS frame is best-effort.
func (f *Fanout) SendToTenantUser(tenantID, userID int, message service.WebSocketMessage) {
	if f == nil || f.hub == nil || tenantID <= 0 || userID <= 0 {
		return
	}
	if f.pub == nil {
		f.hub.SendToTenantUser(tenantID, userID, message)
		return
	}
	payload, err := json.Marshal(Envelope{TenantID: tenantID, UserID: userID, Message: message})
	if err != nil {
		f.logger.Warnw("websocket fanout marshal failed; delivering to local clients only",
			"tenant_id", tenantID, "user_id", userID, "error", err)
		f.hub.SendToTenantUser(tenantID, userID, message)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	if err := f.pub.Publish(ctx, Channel, payload).Err(); err != nil {
		f.logger.Warnw("websocket fanout publish failed; delivering to local clients only",
			"channel", Channel, "tenant_id", tenantID, "user_id", userID, "error", err)
		f.hub.SendToTenantUser(tenantID, userID, message)
	}
}

// Run subscribes to Channel until ctx is cancelled. go-redis PubSub reconnects
// and resubscribes on its own; a frame lost during a reconnect window is
// acceptable because the notification row + unread count remain authoritative.
// With no Redis client Run returns immediately.
func (f *Fanout) Run(ctx context.Context) {
	if f == nil || f.pub == nil || f.hub == nil {
		return
	}
	pubsub := f.pub.Subscribe(ctx, Channel)
	defer func() { _ = pubsub.Close() }()

	// Block until the subscription is confirmed so the first pushes after
	// startup are not dropped on a not-yet-subscribed connection.
	if _, err := pubsub.Receive(ctx); err != nil {
		if ctx.Err() != nil {
			return
		}
		f.logger.Warnw("websocket fanout subscribe confirmation failed; will keep receiving",
			"channel", Channel, "error", err)
	}

	ch := pubsub.Channel()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			f.deliverEnvelope([]byte(msg.Payload))
		}
	}
}

// deliverEnvelope delivers one raw channel payload to the local hub. Malformed
// or unscoped payloads are dropped (fail closed) and reported.
func (f *Fanout) deliverEnvelope(payload []byte) bool {
	var env Envelope
	if err := json.Unmarshal(payload, &env); err != nil {
		f.logger.Warnw("websocket fanout dropped malformed payload", "error", err)
		return false
	}
	if env.TenantID <= 0 || env.UserID <= 0 {
		f.logger.Warnw("websocket fanout dropped payload without tenant/user scope",
			"tenant_id", env.TenantID, "user_id", env.UserID)
		return false
	}
	f.hub.SendToTenantUser(env.TenantID, env.UserID, env.Message)
	return true
}
