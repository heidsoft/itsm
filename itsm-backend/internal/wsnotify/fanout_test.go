package wsnotify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	service "itsm-backend/internal/services"

	"github.com/gorilla/websocket"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// wsProbe 是一个真实 WebSocket 客户端：读循环独占连接（gorilla 的连接在
// 读超时后不可再读），测试通过 channel 观察到达的帧，用来验证「客户端真的
// 收到了推送」而不是检查 hub 内部状态。
type wsProbe struct {
	conn *websocket.Conn
	msgs chan []byte
}

func (p *wsProbe) waitMessage(wait time.Duration) ([]byte, bool) {
	select {
	case msg, ok := <-p.msgs:
		return msg, ok
	case <-time.After(wait):
		return nil, false
	}
}

func (p *wsProbe) drain(idle time.Duration) {
	for {
		if _, ok := p.waitMessage(idle); !ok {
			return
		}
	}
}

func newLocalWSClient(t *testing.T, tenantID, userID int) (*service.WebSocketService, *wsProbe) {
	t.Helper()
	svc := service.NewWebSocketService(zap.NewNop().Sugar())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		svc.HandleWebSocket(w, r, userID, tenantID)
	}))
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)

	probe := &wsProbe{conn: conn, msgs: make(chan []byte, 32)}
	go func() {
		defer close(probe.msgs)
		for {
			_, data, readErr := conn.ReadMessage()
			if readErr != nil {
				return
			}
			probe.msgs <- data
		}
	}()
	t.Cleanup(func() { _ = conn.Close() })
	return svc, probe
}

// decodeNotificationFrame 断言帧是 type=notification 的 WS 消息并返回 payload。
func decodeNotificationFrame(t *testing.T, raw []byte) map[string]interface{} {
	t.Helper()
	var got service.WebSocketMessage
	require.NoError(t, json.Unmarshal(raw, &got))
	require.Equal(t, "notification", got.Type)
	payload, ok := got.Payload.(map[string]interface{})
	require.True(t, ok, "payload 必须是 JSON 对象")
	return payload
}

// 未配置 Redis（单进程部署）时必须保持原有进程内投递行为。
func TestFanoutWithoutRedisDeliversToLocalHub(t *testing.T) {
	svc, probe := newLocalWSClient(t, 7, 42)
	fanout := New(svc.GetHub(), nil, zap.NewNop().Sugar())
	msg := service.WebSocketMessage{Type: "notification", Payload: map[string]interface{}{"id": 101}}

	// 客户端注册经 hub 的 register channel 异步生效：重发到收到第一帧为止。
	deadline := time.Now().Add(2 * time.Second)
	for {
		fanout.SendToTenantUser(7, 42, msg)
		if raw, ok := probe.waitMessage(150 * time.Millisecond); ok {
			payload := decodeNotificationFrame(t, raw)
			require.EqualValues(t, 101, payload["id"])
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("进程内回退投递没有到达客户端")
		}
	}
}

// Redis 不可达时 PUBLISH 失败不能把通知吞掉：必须回退到本进程 hub 投递并告警。
func TestFanoutPublishFailureFallsBackToLocalDelivery(t *testing.T) {
	svc, probe := newLocalWSClient(t, 7, 42)
	badRedis := redis.NewClient(&redis.Options{
		Addr:         "127.0.0.1:1",
		DialTimeout:  100 * time.Millisecond,
		MaxRetries:   -1,
		ReadTimeout:  100 * time.Millisecond,
		WriteTimeout: 100 * time.Millisecond,
	})
	t.Cleanup(func() { _ = badRedis.Close() })

	fanout := New(svc.GetHub(), badRedis, zap.NewNop().Sugar())
	msg := service.WebSocketMessage{Type: "notification", Payload: map[string]interface{}{"id": 202}}

	deadline := time.Now().Add(4 * time.Second)
	for {
		fanout.SendToTenantUser(7, 42, msg)
		if raw, ok := probe.waitMessage(500 * time.Millisecond); ok {
			payload := decodeNotificationFrame(t, raw)
			require.EqualValues(t, 202, payload["id"])
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("PUBLISH 失败后没有回退到本进程投递")
		}
	}
}

// 订阅端对脏载荷失败关闭：格式错误或缺 tenant/user 边界的消息直接丢弃。
func TestFanoutDeliverEnvelopeRejectsInvalidPayloads(t *testing.T) {
	hub := service.NewWebSocketHub(zap.NewNop().Sugar())
	fanout := New(hub, nil, zap.NewNop().Sugar())

	require.False(t, fanout.deliverEnvelope([]byte("not-json")))
	require.False(t, fanout.deliverEnvelope([]byte(`{"tenantId":0,"userId":42,"message":{"type":"notification"}}`)))
	require.False(t, fanout.deliverEnvelope([]byte(`{"tenantId":7,"userId":0,"message":{"type":"notification"}}`)))
	require.False(t, fanout.deliverEnvelope([]byte(`{"tenantId":-1,"userId":-1,"message":{"type":"notification"}}`)))

	valid, err := json.Marshal(Envelope{
		TenantID: 7, UserID: 42,
		Message: service.WebSocketMessage{Type: "notification", Payload: map[string]interface{}{"id": 1}},
	})
	require.NoError(t, err)
	require.True(t, fanout.deliverEnvelope(valid))
}

func redisTestClient(t *testing.T) *redis.Client {
	t.Helper()
	addr := os.Getenv("ITSM_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set ITSM_TEST_REDIS_ADDR (and ITSM_TEST_REDIS_PASSWORD if required) to run the cross-process fanout e2e against a throwaway Redis")
	}
	client := redis.NewClient(&redis.Options{Addr: addr, Password: os.Getenv("ITSM_TEST_REDIS_PASSWORD")})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, client.Ping(ctx).Err(), "ITSM_TEST_REDIS_ADDR 必须指向可达的一次性 Redis")
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// TestFanoutCrossProcessDeliveryViaRedis 锁住 QA-0491 的真实缺陷形态：
// 客户端连接挂在 api 进程的 hub 上，通知投递（command-worker）发生在另一个
// 进程、另一个 hub —— 只有经 Redis 频道桥接，帧才能到达 api 进程的连接；
// 并且必须仍在租户+用户边界内单播（非收件人不得收到）。
func TestFanoutCrossProcessDeliveryViaRedis(t *testing.T) {
	rdb := redisTestClient(t)
	logger := zap.NewNop().Sugar()
	const tenantID, userID = 990701, 4242

	// api 进程：持有客户端连接并订阅频道。
	apiSvc, probe := newLocalWSClient(t, tenantID, userID)
	apiFanout := New(apiSvc.GetHub(), rdb, logger)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go apiFanout.Run(ctx)

	// worker 进程：没有任何 WebSocket 客户端，只把投递结果发布到频道。
	workerSvc := service.NewWebSocketService(logger)
	workerFanout := New(workerSvc.GetHub(), rdb, logger)

	msg := service.WebSocketMessage{Type: "notification", Payload: map[string]interface{}{"probe": "cross-process"}}

	// 订阅确认 + hub 注册都是异步的：重发到 api 侧客户端收到为止。
	deadline := time.Now().Add(6 * time.Second)
	for {
		workerFanout.SendToTenantUser(tenantID, userID, msg)
		if raw, ok := probe.waitMessage(200 * time.Millisecond); ok {
			payload := decodeNotificationFrame(t, raw)
			require.Equal(t, "cross-process", payload["probe"])
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("api 进程的客户端在 6s 内没有收到 worker 进程经 Redis 发布的推送")
		}
	}
	// 清掉重发期间可能仍在途的重复帧，再做负向断言。
	probe.drain(400 * time.Millisecond)

	// 负向：别的用户、别的租户都不得收到这条单播。
	workerFanout.SendToTenantUser(tenantID, userID+1, msg)
	workerFanout.SendToTenantUser(tenantID+1, userID, msg)
	if extra, ok := probe.waitMessage(800 * time.Millisecond); ok {
		t.Fatalf("非收件人的推送泄漏到了目标连接: %s", string(extra))
	}
}
