package workerhealth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestTracker(clock *fakeClock) *Tracker {
	return NewTracker(Options{
		Mode:                 "worker",
		Now:                  clock.Now,
		DependencyTimeout:    100 * time.Millisecond,
		DependencyStaleAfter: 30 * time.Second,
	})
}

func TestLivenessRequiresRuntimeStarted(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.RegisterTask("command-worker", TaskOptions{MaxSilence: 45 * time.Second})

	live, reasons := tracker.Liveness()
	require.False(t, live, "运行期未启动前不得报 live")
	require.Contains(t, strings.Join(reasons, ";"), "runtime has not started")

	tracker.MarkRuntimeStarted()
	live, reasons = tracker.Liveness()
	require.True(t, live, "任务运行中应 live: %v", reasons)
	require.Empty(t, reasons)
}

func TestLivenessFailsWhenTaskPanics(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	task := tracker.RegisterTask("command-worker", TaskOptions{MaxSilence: 45 * time.Second})

	task.Fail(errors.New("panic: boom"))

	live, reasons := tracker.Liveness()
	require.False(t, live)
	require.Contains(t, strings.Join(reasons, ";"), "task command-worker failed: panic: boom")

	snapshot := tracker.Snapshot()
	require.False(t, snapshot.Ready)
	equalTaskState(t, snapshot, "command-worker", TaskFailed)
}

func equalTaskState(t *testing.T, snapshot Snapshot, name string, want TaskState) {
	t.Helper()
	for _, task := range snapshot.Tasks {
		if task.Name == name {
			require.Equal(t, want, task.State)
			return
		}
	}
	t.Fatalf("task %s not found in snapshot", name)
}

func TestLivenessFailsWhenLongRunningTaskExitsEarly(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	task := tracker.RegisterTask("sla-monitor-escalation", TaskOptions{})

	task.Finish(false) // ctx 未取消却提前返回

	live, reasons := tracker.Liveness()
	require.False(t, live, "常驻任务运行期意外退出必须让 liveness 失败")
	require.Contains(t, strings.Join(reasons, ";"), "exited unexpectedly")
}

func TestOneShotTaskCompletionIsHealthy(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	tracker.RegisterTask("command-worker", TaskOptions{MaxSilence: 45 * time.Second})
	repair := tracker.RegisterTask("service-request-approval-repair", TaskOptions{OneShot: true})

	repair.Finish(false)

	live, reasons := tracker.Liveness()
	require.True(t, live, "一次性自愈任务完成不应让 liveness 失败: %v", reasons)
	snapshot := tracker.Snapshot()
	require.True(t, snapshot.Ready, "完成的一次性任务不阻断 readiness: %v", snapshot.Reasons)
	equalTaskState(t, snapshot, "service-request-approval-repair", TaskCompleted)
}

func TestTaskExitDuringShutdownIsNotFailure(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	task := tracker.RegisterTask("command-worker", TaskOptions{MaxSilence: 45 * time.Second})

	task.Finish(true) // 关停期间退出

	live, reasons := tracker.Liveness()
	require.True(t, live, "关停期间退出不算故障: %v", reasons)
	equalTaskState(t, tracker.Snapshot(), "command-worker", TaskStopped)
}

func TestReadinessFailsWhenCommandLoopHeartbeatStale(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	task := tracker.RegisterTask("command-worker", TaskOptions{MaxSilence: 45 * time.Second})

	tracker.ProbeDependencies(context.Background()) // 无依赖 → 全通过
	require.True(t, tracker.Snapshot().Ready)

	clock.Advance(46 * time.Second)
	snapshot := tracker.Snapshot()
	require.True(t, snapshot.Live, "心跳过期属于 readiness 失败而非 liveness 失败")
	require.False(t, snapshot.Ready)
	require.Contains(t, strings.Join(snapshot.Reasons, ";"), "command-worker heartbeat is stale")

	task.Touch()
	snapshot = tracker.Snapshot()
	require.True(t, snapshot.Ready, "心跳恢复后应重新 ready: %v", snapshot.Reasons)
}

func TestReadinessFailsBeforeFirstDependencyProbe(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	tracker.RegisterTask("command-worker", TaskOptions{})
	tracker.AddDependency("database", func(context.Context) error { return nil })

	snapshot := tracker.Snapshot()
	require.False(t, snapshot.Ready, "依赖尚未探测不得报 ready")
	require.Contains(t, strings.Join(snapshot.Reasons, ";"), "dependency database has not been probed yet")
}

func TestReadinessReflectsDependencyOutageAndRecovery(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	tracker.RegisterTask("command-worker", TaskOptions{MaxSilence: 45 * time.Second})

	var mu sync.Mutex
	failDB := false
	tracker.AddDependency("database", func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if failDB {
			return errors.New("dial tcp 10.0.0.1:5432: connect: connection refused")
		}
		return nil
	})
	tracker.AddDependency("redis", func(context.Context) error { return nil })

	tracker.ProbeDependencies(context.Background())
	require.True(t, tracker.Snapshot().Ready)

	mu.Lock()
	failDB = true
	mu.Unlock()
	tracker.ProbeDependencies(context.Background())

	snapshot := tracker.Snapshot()
	require.True(t, snapshot.Live)
	require.False(t, snapshot.Ready)
	require.Contains(t, strings.Join(snapshot.Reasons, ";"), "dependency database is unhealthy")
	depOK, depReasons, deps := tracker.DependencySnapshot()
	require.False(t, depOK)
	require.Contains(t, strings.Join(depReasons, ";"), "dependency database is unhealthy")
	require.Len(t, deps, 2)
	require.False(t, deps[0].OK)
	require.True(t, deps[1].OK)

	mu.Lock()
	failDB = false
	mu.Unlock()
	tracker.ProbeDependencies(context.Background())
	require.True(t, tracker.Snapshot().Ready, "依赖恢复后应重新 ready")
}

func TestDependencyProbeStaleResultFailsReadiness(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	tracker.RegisterTask("command-worker", TaskOptions{})
	tracker.AddDependency("database", func(context.Context) error { return nil })
	tracker.ProbeDependencies(context.Background())
	require.True(t, tracker.Snapshot().Ready)

	clock.Advance(31 * time.Second)

	snapshot := tracker.Snapshot()
	require.False(t, snapshot.Ready, "依赖探测结果过期不得继续报 ready")
	require.Contains(t, strings.Join(snapshot.Reasons, ";"), "dependency database probe is stale")
}

func TestDependencyProbeTimesOutWithoutBlocking(t *testing.T) {
	clock := newFakeClock()
	tracker := NewTracker(Options{
		Mode:                 "worker",
		Now:                  clock.Now,
		DependencyTimeout:    20 * time.Millisecond,
		DependencyStaleAfter: 30 * time.Second,
	})
	tracker.MarkRuntimeStarted()
	tracker.RegisterTask("command-worker", TaskOptions{})
	tracker.AddDependency("database", func(ctx context.Context) error {
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
		return ctx.Err()
	})

	start := time.Now()
	tracker.ProbeDependencies(context.Background())
	require.Less(t, time.Since(start), time.Second, "探测必须受超时约束，不能被依赖卡死")

	ok, reasons, deps := tracker.DependencySnapshot()
	require.False(t, ok)
	require.Len(t, deps, 1)
	require.False(t, deps[0].OK)
	require.NotEmpty(t, deps[0].Error)
	require.NotEmpty(t, reasons)
}

func TestDependencyProbePanicIsIsolated(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	tracker.RegisterTask("command-worker", TaskOptions{})
	tracker.AddDependency("redis", func(context.Context) error { panic("client is nil") })

	tracker.ProbeDependencies(context.Background())

	ok, _, deps := tracker.DependencySnapshot()
	require.False(t, ok)
	require.Len(t, deps, 1)
	require.Contains(t, deps[0].Error, "dependency check panicked")
}

func TestRunDependencyProbesRunsImmediatelyAndStops(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	tracker.RegisterTask("command-worker", TaskOptions{})

	var count int32
	var mu sync.Mutex
	tracker.AddDependency("database", func(context.Context) error {
		mu.Lock()
		count++
		mu.Unlock()
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		tracker.RunDependencyProbes(ctx, 10*time.Millisecond)
		close(done)
	}()

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return count >= 2
	}, time.Second, 5*time.Millisecond, "RunDependencyProbes 必须立即探测并周期续探")

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RunDependencyProbes 未在 ctx 取消后退出")
	}
}
