package bootstrap

import (
	"os"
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
