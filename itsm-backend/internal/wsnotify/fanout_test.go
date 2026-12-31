package wsnotify

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	service "itsm-backend/internal/services"

	"github.com/gorilla/websocket"
	"github.com/prometheus/client_golang/prometheus/testutil"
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

func redisTestTarget(t *testing.T) (addr, password string) {
	t.Helper()
	addr = os.Getenv("ITSM_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set ITSM_TEST_REDIS_ADDR (and ITSM_TEST_REDIS_PASSWORD if required) to run the Redis-backed fanout e2e against a throwaway Redis")
	}
	return addr, os.Getenv("ITSM_TEST_REDIS_PASSWORD")
}

func redisTestClient(t *testing.T) *redis.Client {
	t.Helper()
	addr, password := redisTestTarget(t)
	client := redis.NewClient(&redis.Options{Addr: addr, Password: password})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, client.Ping(ctx).Err(), "ITSM_TEST_REDIS_ADDR 必须指向可达的一次性 Redis")
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// proxiedRedisClient 指向可启停的 TCP 转发器，而不是真实 Redis 地址：连接
// 中断 / 恢复 / 静默丢包都可以在测试里确定性触发。
func proxiedRedisClient(t *testing.T, addr, password string) *redis.Client {
	t.Helper()
	client := redis.NewClient(&redis.Options{
		Addr:         addr,
		Password:     password,
		DialTimeout:  500 * time.Millisecond,
		ReadTimeout:  500 * time.Millisecond,
		WriteTimeout: 500 * time.Millisecond,
		MaxRetries:   -1,
	})
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// tcpProxy 是可启停、可静默丢包的本地 TCP 转发器：
//   - Stop：关监听并杀掉在途连接（客户端看到 EOF，等价于 Redis 进程被杀）；
//   - Start：在同一地址重新监听（等价于 Redis 恢复可达）；
//   - Blackhole / Unblock：连接保持打开但双向数据被丢弃（等价于对端静默消失、
//     没有 FIN/RST），用于验证订阅侧的空闲 PING 健康探测。
type tcpProxy struct {
	target string

	mu        sync.Mutex
	addr      string
	ln        net.Listener
	conns     map[net.Conn]struct{}
	closed    bool
	blackhole bool
}

func newTCPProxy(t *testing.T, target string) *tcpProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &tcpProxy{target: target, addr: ln.Addr().String(), ln: ln, conns: map[net.Conn]struct{}{}}
	go p.serve(ln)
	t.Cleanup(p.Stop)
	return p
}

func (p *tcpProxy) Addr() string { return p.addr }

func (p *tcpProxy) isBlackholed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.blackhole
}

func (p *tcpProxy) serve(ln net.Listener) {
	for {
		client, err := ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			_ = client.Close()
			return
		}
		p.conns[client] = struct{}{}
		p.mu.Unlock()
		go p.forward(client)
	}
}

func (p *tcpProxy) forward(client net.Conn) {
	upstream, err := net.DialTimeout("tcp", p.target, 2*time.Second)
	if err != nil {
		_ = client.Close()
		p.mu.Lock()
		delete(p.conns, client)
		p.mu.Unlock()
		return
	}
	p.mu.Lock()
	p.conns[upstream] = struct{}{}
	closed := p.closed
	p.mu.Unlock()
	if closed {
		p.drop(client, upstream)
		return
	}
	pipe := func(dst, src net.Conn) {
		buf := make([]byte, 32*1024)
		for {
			n, readErr := src.Read(buf)
			if n > 0 && !p.isBlackholed() {
				if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
					return
				}
			}
			if readErr != nil {
				return
			}
		}
	}
	done := make(chan struct{}, 2)
	go func() { pipe(upstream, client); done <- struct{}{} }()
	go func() { pipe(client, upstream); done <- struct{}{} }()
	<-done
	p.drop(client, upstream)
}

func (p *tcpProxy) drop(conns ...net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
		delete(p.conns, c)
	}
}

// Stop 关闭监听并切断所有在途连接。
func (p *tcpProxy) Stop() {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
	}
	ln := p.ln
	p.ln = nil
	conns := make([]net.Conn, 0, len(p.conns))
	for c := range p.conns {
		conns = append(conns, c)
		delete(p.conns, c)
	}
	p.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
}

// Start 在原地址重新监听。地址被占用时返回错误（测试用 require 断言）。
func (p *tcpProxy) Start() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		return nil
	}
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		return err
	}
	p.ln = ln
	p.closed = false
	go p.serve(ln)
	return nil
}

// Blackhole 让所有在途与新建连接保持打开但丢弃双向数据。
func (p *tcpProxy) Blackhole() {
	p.mu.Lock()
	p.blackhole = true
	p.mu.Unlock()
}

// Unblock 恢复双向转发。
func (p *tcpProxy) Unblock() {
	p.mu.Lock()
	p.blackhole = false
	p.mu.Unlock()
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

// waitForFrame 重发直到 probe 收到一帧并断言 payload.probe 等于 want；收到的
// 重复帧会被清空，避免污染后续负向断言。
func waitForFrame(t *testing.T, probe *wsProbe, send func(), want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		send()
		if raw, ok := probe.waitMessage(150 * time.Millisecond); ok {
			require.Equal(t, want, decodeNotificationFrame(t, raw)["probe"])
			probe.drain(150 * time.Millisecond)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("在 %s 内没有收到期望的推送帧 %q", timeout, want)
		}
	}
}

// 未配置 Redis（单进程部署）：状态恒为 disabled，Run/RunPublisher 立即返回，
// 不产生任何后台订阅或探测 goroutine。
func TestFanoutDisabledWithoutRedis(t *testing.T) {
	hub := service.NewWebSocketHub(zap.NewNop().Sugar())
	fanout := New(hub, nil, zap.NewNop().Sugar())

	require.Equal(t, StateDisabled, fanout.State())
	status := fanout.Status()
	require.False(t, status.Configured)
	require.False(t, status.Subscribed)
	require.Equal(t, float64(1), testutil.ToFloat64(fanoutStateGauge.WithLabelValues(string(StateDisabled))))
	require.Equal(t, float64(0), testutil.ToFloat64(fanoutStateGauge.WithLabelValues(string(StateReady))))

	done := make(chan struct{})
	go func() {
		fanout.Run(context.Background())
		fanout.RunPublisher(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("未配置 Redis 时 Run / RunPublisher 必须立即返回")
	}
}

// 已配置 Redis 但不可达：初始状态是 unavailable（Configured=true），订阅循环
// 持续重试并保持 unavailable（从未就绪过就不能谎报 ready），ctx 取消后及时退出。
func TestFanoutUnavailableUntilRedisReachable(t *testing.T) {
	hub := service.NewWebSocketHub(zap.NewNop().Sugar())
	badRedis := redis.NewClient(&redis.Options{
		Addr:         "127.0.0.1:1",
		DialTimeout:  100 * time.Millisecond,
		MaxRetries:   -1,
		ReadTimeout:  100 * time.Millisecond,
		WriteTimeout: 100 * time.Millisecond,
	})
	t.Cleanup(func() { _ = badRedis.Close() })

	fanout := New(hub, badRedis, zap.NewNop().Sugar())
	fanout.backoffMin = 20 * time.Millisecond
	fanout.backoffMax = 80 * time.Millisecond
	require.Equal(t, StateUnavailable, fanout.State())
	require.True(t, fanout.Status().Configured)
	require.Equal(t, float64(1), testutil.ToFloat64(fanoutStateGauge.WithLabelValues(string(StateUnavailable))))
	require.Equal(t, float64(0), testutil.ToFloat64(fanoutStateGauge.WithLabelValues(string(StateReady))))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		fanout.Run(ctx)
	}()

	require.Eventually(t, func() bool {
		s := fanout.Status()
		return s.State == StateUnavailable && !s.Subscribed &&
			s.ConsecutiveFailures >= 2 && s.SubscriberReconnects >= 2
	}, 3*time.Second, 20*time.Millisecond, "Redis 不可达期间必须保持 unavailable 并持续重试")

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后订阅循环没有退出")
	}
	require.False(t, fanout.Subscribed())
}

// TestFanoutSubscriberRecoversAfterConnectionLoss 锁住 QA-0492 的核心缺陷形态：
// 已配置 Redis 的 api 侧 Fanout 在连接中断（Redis 重启 / 不可达）后必须自动进入
// recovering，按指数退避重建订阅；Redis 恢复后无需重启进程即可重新收到跨进程
// 推送。同时覆盖「订阅就绪」的显式验收条件与首帧 / 恢复后帧投递。
func TestFanoutSubscriberRecoversAfterConnectionLoss(t *testing.T) {
	addr, password := redisTestTarget(t)
	rdb := redisTestClient(t)
	logger := zap.NewNop().Sugar()
	proxy := newTCPProxy(t, addr)
	apiRedis := proxiedRedisClient(t, proxy.Addr(), password)

	const tenantID, userID = 990702, 4242
	apiSvc, probe := newLocalWSClient(t, tenantID, userID)
	apiFanout := New(apiSvc.GetHub(), apiRedis, logger)
	apiFanout.backoffMin = 50 * time.Millisecond
	apiFanout.backoffMax = 200 * time.Millisecond
	apiFanout.idleTimeout = 200 * time.Millisecond

	workerFanout := New(service.NewWebSocketService(logger).GetHub(), rdb, logger)
	msg := func(tag string) service.WebSocketMessage {
		return service.WebSocketMessage{Type: "notification", Payload: map[string]interface{}{"probe": tag}}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		apiFanout.Run(ctx)
	}()

	// 订阅就绪 = 频道订阅确认已被 go-redis 处理：state=ready 且 subscribed=true。
	require.Eventually(t, func() bool {
		return apiFanout.State() == StateReady && apiFanout.Subscribed()
	}, 5*time.Second, 25*time.Millisecond, "订阅确认后应进入 ready")

	// 首帧投递：订阅就绪后 worker 经真实 Redis 发布的帧到达 api 侧客户端。
	waitForFrame(t, probe, func() {
		workerFanout.SendToTenantUser(tenantID, userID, msg("before-loss"))
	}, "before-loss", 5*time.Second)

	// 连接中断：关监听并杀掉在途连接，客户端立刻看到 EOF。
	proxy.Stop()
	require.Eventually(t, func() bool {
		s := apiFanout.Status()
		return s.State == StateRecovering && !s.Subscribed &&
			s.ConsecutiveFailures >= 1 && s.SubscriberReconnects >= 1
	}, 5*time.Second, 20*time.Millisecond, "连接中断后必须进入 recovering 并重建订阅")

	// 重试持续失败期间保持 recovering，不得谎报 ready。
	require.Eventually(t, func() bool {
		return apiFanout.Status().ConsecutiveFailures >= 3
	}, 3*time.Second, 20*time.Millisecond)
	require.Equal(t, StateRecovering, apiFanout.State())
	require.Equal(t, float64(1), testutil.ToFloat64(fanoutStateGauge.WithLabelValues(string(StateRecovering))))

	// 故障期间实时帧收不到（持久化由通知表负责，实时推送尽力而为）。
	probe.drain(200 * time.Millisecond)
	workerFanout.SendToTenantUser(tenantID, userID, msg("during-outage"))
	if raw, ok := probe.waitMessage(300 * time.Millisecond); ok {
		t.Fatalf("连接中断期间不应收到实时帧: %s", string(raw))
	}

	// Redis 恢复可达：无需重启进程，退避循环自动重建订阅并恢复推送。
	require.NoError(t, proxy.Start())
	require.Eventually(t, func() bool {
		return apiFanout.State() == StateReady && apiFanout.Subscribed()
	}, 5*time.Second, 25*time.Millisecond, "Redis 恢复后应自动回到 ready")

	waitForFrame(t, probe, func() {
		workerFanout.SendToTenantUser(tenantID, userID, msg("after-recovery"))
	}, "after-recovery", 5*time.Second)

	// 进程退出：ctx 取消让订阅循环与连接及时收口。
	cancel()
	select {
	case <-runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后订阅循环没有退出")
	}
	require.False(t, apiFanout.Subscribed())
}

// TestFanoutSubscriberDetectsSilentConnection 验证对端静默消失（连接保持打开但
// 没有任何数据 / FIN）时，空闲 PING 健康探测能发现失联并重建订阅，而不是无限
// 阻塞在 Receive 上。
func TestFanoutSubscriberDetectsSilentConnection(t *testing.T) {
	addr, password := redisTestTarget(t)
	rdb := redisTestClient(t)
	logger := zap.NewNop().Sugar()
	proxy := newTCPProxy(t, addr)
	apiRedis := proxiedRedisClient(t, proxy.Addr(), password)

	const tenantID, userID = 990703, 4242
	apiSvc, probe := newLocalWSClient(t, tenantID, userID)
	apiFanout := New(apiSvc.GetHub(), apiRedis, logger)
	apiFanout.backoffMin = 30 * time.Millisecond
	apiFanout.backoffMax = 120 * time.Millisecond
	apiFanout.idleTimeout = 150 * time.Millisecond
	apiFanout.confirmTimeout = 200 * time.Millisecond

	workerFanout := New(service.NewWebSocketService(logger).GetHub(), rdb, logger)
	send := func() {
		workerFanout.SendToTenantUser(tenantID, userID,
			service.WebSocketMessage{Type: "notification", Payload: map[string]interface{}{"probe": "silent"}})
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		apiFanout.Run(ctx)
	}()

	require.Eventually(t, func() bool {
		return apiFanout.State() == StateReady && apiFanout.Subscribed()
	}, 5*time.Second, 25*time.Millisecond)
	waitForFrame(t, probe, send, "silent", 5*time.Second)

	// 对端静默消失：连接不关，只是不再有任何回包。
	proxy.Blackhole()
	require.Eventually(t, func() bool {
		s := apiFanout.Status()
		return s.State == StateRecovering && !s.Subscribed && s.SubscriberReconnects >= 1
	}, 5*time.Second, 25*time.Millisecond, "静默失联必须在空闲 PING 探测后被识别并转入 recovering")

	// 恢复转发后重建订阅并恢复推送。
	proxy.Unblock()
	require.Eventually(t, func() bool {
		return apiFanout.State() == StateReady && apiFanout.Subscribed()
	}, 5*time.Second, 25*time.Millisecond, "恢复转发后应自动回到 ready")
	waitForFrame(t, probe, send, "silent", 5*time.Second)

	cancel()
	select {
	case <-runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后订阅循环没有退出")
	}
}

// TestFanoutPublisherReportsRedisState 验证只承担发布职责的 worker 侧：
// RunPublisher 周期探测 Redis 可达性，状态按 unavailable/ready/recovering 变化，
// 且永远不持有订阅（subscribed=false）。
func TestFanoutPublisherReportsRedisState(t *testing.T) {
	addr, password := redisTestTarget(t)
	logger := zap.NewNop().Sugar()
	proxy := newTCPProxy(t, addr)
	client := proxiedRedisClient(t, proxy.Addr(), password)

	fanout := New(service.NewWebSocketService(logger).GetHub(), client, logger)
	fanout.probeInterval = 80 * time.Millisecond
	fanout.backoffMin = 30 * time.Millisecond
	fanout.backoffMax = 120 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fanout.RunPublisher(ctx)
	}()

	require.Eventually(t, func() bool {
		s := fanout.Status()
		return s.State == StateReady && !s.Subscribed && s.ConsecutiveFailures == 0
	}, 5*time.Second, 20*time.Millisecond, "发布侧探测成功后应进入 ready 且不持有订阅")
	require.Equal(t, float64(1), testutil.ToFloat64(fanoutStateGauge.WithLabelValues(string(StateReady))))

	proxy.Stop()
	require.Eventually(t, func() bool {
		s := fanout.Status()
		return s.State == StateRecovering && s.ConsecutiveFailures >= 2
	}, 5*time.Second, 20*time.Millisecond, "Redis 不可达时发布侧必须进入 recovering")
	require.Equal(t, float64(1), testutil.ToFloat64(fanoutStateGauge.WithLabelValues(string(StateRecovering))))

	require.NoError(t, proxy.Start())
	require.Eventually(t, func() bool {
		s := fanout.Status()
		return s.State == StateReady && s.ConsecutiveFailures == 0
	}, 5*time.Second, 20*time.Millisecond, "Redis 恢复后发布侧应自动回到 ready")

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后发布侧探测没有退出")
	}
}
