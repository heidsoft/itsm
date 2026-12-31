package bootstrap

import (
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	"itsm-backend/config"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestWSFanoutWiringInBootstrap 锁定跨进程通知扇出在组合根的接线：
// 任何一处退回「直接把 wsService.GetHub() 交给通知投递处理器」都会让
// api/worker 分离部署时实时推送再次静默丢失（QA-0491）。
func TestWSFanoutWiringInBootstrap(t *testing.T) {
	source, err := os.ReadFile("app.go")
	require.NoError(t, err)
	build := functionSource(t, source, "NewApplication")
	run := functionSource(t, source, "Run")

	// 投递处理器必须拿到经 Redis 扇出的 sink，而不是 worker 进程的本地 hub。
	require.Contains(t, build, "wsFanout := wsnotify.New(wsService.GetHub(), newWSFanoutRedisClient(cfg, sugar), sugar)")
	require.Contains(t, build, "service.NewNotificationDeliveryCommandHandler(client, connectorManager, sugar, wsFanout)")
	require.NotContains(t, build, "NewNotificationDeliveryCommandHandler(client, connectorManager, sugar, wsService.GetHub())")

	// api/all 进程必须真正启动订阅，且订阅绑定可取消的 rootCtx（优雅退出）。
	require.Contains(t, run, "app.startWSFanout(rootCtx)")
	require.Contains(t, build, "WSFanout:")
	// 订阅必须在 worker 模式提前返回之后启动：只有承载 WebSocket 连接的 api/all
	// 进程需要订阅；若被挪进 startBackgroundTasks（仅 worker/all 执行）则 api 进程
	// 永远收不到广播。
	require.Less(t, strings.Index(run, "if mode == ProcessModeWorker {"), strings.Index(run, "app.startWSFanout(rootCtx)"),
		"扇出订阅必须在 worker 模式提前返回之后启动")
	require.NotContains(t, functionSource(t, source, "startBackgroundTasks"), "startWSFanout")
}

// 未配置 Redis 时必须返回 nil（退化为进程内投递），而不是构造一个连不上的
// 客户端让每条推送都先走一次失败的 PUBLISH。
func TestNewWSFanoutRedisClientWithoutRedisHost(t *testing.T) {
	require.Nil(t, newWSFanoutRedisClient(&config.Config{}, zap.NewNop().Sugar()))
	require.Nil(t, newWSFanoutRedisClient(nil, zap.NewNop().Sugar()))
}

// 配置了 Redis、但启动阶段暂时不可达时，必须保留客户端交给 Fanout 的订阅重试/
// 发布探测在退避策略下自动重连；返回 nil 会让实时通道永久退化为进程内投递，
// Redis 恢复后必须重启进程才能恢复跨进程推送（QA-0492）。
func TestNewWSFanoutRedisClientKeepsClientWhenRedisUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close()) // 端口已关闭：模拟启动期 Redis 暂不可达

	host, portStr, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	port, err := strconv.Atoi(portStr)
	require.NoError(t, err)

	client := newWSFanoutRedisClient(&config.Config{
		Redis: config.RedisConfig{Host: host, Port: port},
	}, zap.NewNop().Sugar())
	require.NotNil(t, client, "Redis 已配置但暂不可达时必须返回客户端，由 Fanout 退避重试而不是永久降级")
	t.Cleanup(func() { _ = client.Close() })
}

// TestWSNotifyLifecycleWiringInBootstrap 锁定 QA-0492 的生命周期接线：
// api/all 与 worker 都必须有后台扇出任务，且健康面暴露扇出状态；任何一处
// 断线都会让「Redis 启动期不可达 → 恢复」重新变成永久降级或不可观测。
func TestWSNotifyLifecycleWiringInBootstrap(t *testing.T) {
	source, err := os.ReadFile("app.go")
	require.NoError(t, err)
	build := functionSource(t, source, "NewApplication")
	run := functionSource(t, source, "Run")

	// /health、/healthz 的 wsNotify 字段来自 Fanout.Status() 快照。
	require.Contains(t, build, "return wsFanout.Status()")
	require.Contains(t, build, "WSNotifyHealth:               wsNotifyHealth")

	// worker 进程（只发布不订阅）在等待退出信号前启动发布侧探测；api/all 的
	// 订阅仍只由 startWSFanout 启动。
	workerBranch := run[strings.Index(run, "if mode == ProcessModeWorker {"):strings.Index(run, "<-rootCtx.Done()")]
	require.Contains(t, workerBranch, "app.startWSFanoutPublisher(rootCtx)")
	require.Contains(t, workerBranch, "app.startWorkerHealthServer()")
	require.NotContains(t, workerBranch, "app.startWSFanout(rootCtx)")
	require.NotContains(t, functionSource(t, source, "startBackgroundTasks"), "startWSFanoutPublisher")
}
