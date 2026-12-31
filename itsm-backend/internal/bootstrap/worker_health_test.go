package bootstrap

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"itsm-backend/internal/workerhealth"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestResolveWorkerHealthPort(t *testing.T) {
	port, err := resolveWorkerHealthPort("")
	require.NoError(t, err)
	require.Equal(t, defaultWorkerHealthPort, port)

	port, err = resolveWorkerHealthPort(" 9101 ")
	require.NoError(t, err)
	require.Equal(t, 9101, port)

	for _, bad := range []string{"0", "65536", "-1", "abc", "80.9"} {
		_, err := resolveWorkerHealthPort(bad)
		require.Errorf(t, err, "非法端口 %q 必须 fail-fast", bad)
	}
}

// TestWorkerHealthWiringInBootstrap 锁定 worker 健康面在组合根的接线：
// 少了任一处都会退化成 V19.2 里的「worker 无健康信号 / kill -0 1 假健康」。
func TestWorkerHealthWiringInBootstrap(t *testing.T) {
	source, err := os.ReadFile("app.go")
	require.NoError(t, err)
	run := functionSource(t, source, "Run")
	worker := functionSource(t, source, "startBackgroundTasks")

	// worker 模式必须真正启动并优雅关闭健康监听，且监听失败 fail-fast。
	require.Contains(t, run, "app.startWorkerHealthRuntime(rootCtx, mode)")
	require.Contains(t, run, "app.startWorkerHealthServer()")
	require.Contains(t, run, "worker health endpoint failed to start")
	require.Contains(t, run, "app.shutdownWorkerHealthServer(healthServer)")

	// 消费循环必须接心跳，全部任务登记完成后才允许报 liveness。
	require.Contains(t, worker, "app.CommandWorker.SetHeartbeatHook(commandTask.Touch)")
	require.Contains(t, worker, "workerCommandLoopMaxSilence")
	require.Contains(t, worker, "app.workerHealth.MarkRuntimeStarted()")

	// 一次性自愈任务不能被当成常驻任务（否则它正常结束会让 liveness 失败）。
	require.Contains(t, worker, `safeGoOneShot("service-request-approval-repair"`)
	require.NotContains(t, worker, `safeGo("service-request-approval-repair"`)
}

func TestStartBackgroundTaskRecordsPanicAsLivenessFailure(t *testing.T) {
	tracker := workerhealth.NewTracker(workerhealth.Options{Mode: "worker"})
	tracker.MarkRuntimeStarted()
	app := &Application{Logger: zap.NewNop().Sugar(), workerHealth: tracker}

	app.startBackgroundTask(context.Background(), "panicky", workerhealth.TaskOptions{}, func() {
		panic("boom")
	})
	app.backgroundWG.Wait()

	live, reasons := tracker.Liveness()
	require.False(t, live)
	require.Contains(t, strings.Join(reasons, ";"), "task panicky failed: panic: boom")
}

func TestStartBackgroundTaskRecordsEarlyReturnAsFailure(t *testing.T) {
	tracker := workerhealth.NewTracker(workerhealth.Options{Mode: "worker"})
	tracker.MarkRuntimeStarted()
	app := &Application{Logger: zap.NewNop().Sugar(), workerHealth: tracker}

	app.startBackgroundTask(context.Background(), "looping", workerhealth.TaskOptions{}, func() {})
	app.backgroundWG.Wait()

	live, reasons := tracker.Liveness()
	require.False(t, live, "常驻任务在 ctx 未取消时退出必须判为失败")
	require.Contains(t, strings.Join(reasons, ";"), "task looping failed: task exited unexpectedly")
}

func TestStartBackgroundTaskExitOnShutdownIsNotFailure(t *testing.T) {
	tracker := workerhealth.NewTracker(workerhealth.Options{Mode: "worker"})
	tracker.MarkRuntimeStarted()
	app := &Application{Logger: zap.NewNop().Sugar(), workerHealth: tracker}

	ctx, cancel := context.WithCancel(context.Background())
	app.startBackgroundTask(ctx, "looping", workerhealth.TaskOptions{}, func() {
		<-ctx.Done()
	})
	time.Sleep(10 * time.Millisecond)
	cancel()
	app.backgroundWG.Wait()

	live, reasons := tracker.Liveness()
	require.True(t, live, "关停期间正常退出不应触发 liveness 失败: %v", reasons)
}

func TestStartBackgroundTaskOneShotCompletionIsHealthy(t *testing.T) {
	tracker := workerhealth.NewTracker(workerhealth.Options{Mode: "worker"})
	tracker.MarkRuntimeStarted()
	app := &Application{Logger: zap.NewNop().Sugar(), workerHealth: tracker}

	app.startBackgroundTask(context.Background(), "repair", workerhealth.TaskOptions{OneShot: true}, func() {})
	app.backgroundWG.Wait()

	live, reasons := tracker.Liveness()
	require.True(t, live, "一次性任务正常完成不应触发 liveness 失败: %v", reasons)
}
