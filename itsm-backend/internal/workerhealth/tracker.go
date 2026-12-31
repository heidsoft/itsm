// Package workerhealth 提供 Worker 进程的真实健康信号。
//
// Worker 模式不监听 Web API 端口（8090），因此后端镜像默认的
// `curl http://localhost:8090/api/v1/health` 探针在 worker 容器里永远失败，
// 容器长期显示 unhealthy；而 `kill -0 1` 只证明 PID 还在，命令消费循环卡死
// 或 PostgreSQL / Redis 不可用时仍然报 healthy。这两种做法都把真实状态失真。
//
// 本包把三类信号分开暴露（均由进程内跟踪，不新增独立进程或 sidecar）：
//
//   - liveness：worker 运行期已启动，且没有任何后台任务 goroutine 崩溃或
//     在运行期意外退出（一次性自愈任务正常完成不算失败）；
//   - readiness：liveness 成立 + 全部常驻任务仍在运行 + 设置了静默上限的
//     消费循环心跳未过期 + 全部关键依赖（PostgreSQL / Redis / 命令存储）
//     最近一次探测成功且未过期；
//   - dependency health：每个关键依赖独立的探测结果、耗时与错误原因。
package workerhealth

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// TaskState 是后台任务在健康面中的状态。
type TaskState string

const (
	// TaskRunning 表示任务 goroutine 正在运行（一次性任务为启动后尚未结束）。
	TaskRunning TaskState = "running"
	// TaskCompleted 表示一次性任务正常完成。
	TaskCompleted TaskState = "completed"
	// TaskStopped 表示任务因进程关停（ctx 取消）而正常退出。
	TaskStopped TaskState = "stopped"
	// TaskFailed 表示任务崩溃（panic）或在运行期意外退出。
	TaskFailed TaskState = "failed"
)

const (
	// DefaultDependencyTimeout 是单个依赖探测的耗时上界：探针必须快速失败。
	DefaultDependencyTimeout = 3 * time.Second
	// DefaultDependencyStaleAfter 是依赖探测结果的过期阈值。
	DefaultDependencyStaleAfter = 45 * time.Second
)

// TaskOptions 描述后台任务参与健康判定的方式。
type TaskOptions struct {
	// MaxSilence > 0 时，任务必须在窗口内至少推进一次心跳；超过窗口
	// 视为消费循环卡死，readiness 失败。
	MaxSilence time.Duration
	// OneShot 表示一次性任务（如启动自愈）：正常结束记为 completed，
	// 不计为运行期意外退出。
	OneShot bool
}

// TaskStatus 是单个后台任务在快照中的只读状态。
type TaskStatus struct {
	Name                string     `json:"name"`
	State               TaskState  `json:"state"`
	MaxSilenceSeconds   float64    `json:"maxSilenceSeconds,omitempty"`
	LastHeartbeatAt     *time.Time `json:"lastHeartbeatAt,omitempty"`
	HeartbeatAgeSeconds *float64   `json:"heartbeatAgeSeconds,omitempty"`
	Error               string     `json:"error,omitempty"`
}

// DependencyStatus 是单个关键依赖在快照中的只读状态。
type DependencyStatus struct {
	Name          string     `json:"name"`
	OK            bool       `json:"ok"`
	CheckedAt     *time.Time `json:"checkedAt,omitempty"`
	LatencyMillis int64      `json:"latencyMillis,omitempty"`
	Error         string     `json:"error,omitempty"`
}

// Snapshot 是健康面的完整快照，序列化后同时服务 /readyz 与运维排查。
type Snapshot struct {
	Status         string             `json:"status"`
	Mode           string             `json:"mode"`
	Live           bool               `json:"live"`
	Ready          bool               `json:"ready"`
	RuntimeStarted bool               `json:"runtimeStarted"`
	StartedAt      time.Time          `json:"startedAt"`
	Reasons        []string           `json:"reasons,omitempty"`
	Tasks          []TaskStatus       `json:"tasks"`
	Dependencies   []DependencyStatus `json:"dependencies"`
}

// Options 构造 Tracker 的可配置项。
type Options struct {
	Mode                 string
	Now                  func() time.Time
	DependencyTimeout    time.Duration
	DependencyStaleAfter time.Duration
}

type taskState struct {
	name       string
	maxSilence time.Duration
	oneShot    bool
	state      TaskState
	lastBeat   time.Time
	err        string
}

type dependencyState struct {
	name      string
	check     func(context.Context) error
	hasResult bool
	ok        bool
	lastErr   string
	checkedAt time.Time
	latency   time.Duration
}

// Tracker 汇聚后台任务与关键依赖的真实状态，供 HTTP 健康端点读取。
type Tracker struct {
	mu      sync.Mutex
	mode    string
	now     func() time.Time
	started time.Time

	runtimeStarted bool
	depTimeout     time.Duration
	depStaleAfter  time.Duration

	tasks    []*taskState
	taskByID map[string]*taskState
	deps     []*dependencyState
	depByID  map[string]*dependencyState
}

// NewTracker 创建健康跟踪器。
func NewTracker(opts Options) *Tracker {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	timeout := opts.DependencyTimeout
	if timeout <= 0 {
		timeout = DefaultDependencyTimeout
	}
	stale := opts.DependencyStaleAfter
	if stale <= 0 {
		stale = DefaultDependencyStaleAfter
	}
	started := now()
	return &Tracker{
		mode:          opts.Mode,
		now:           now,
		started:       started,
		depTimeout:    timeout,
		depStaleAfter: stale,
		taskByID:      make(map[string]*taskState),
		depByID:       make(map[string]*dependencyState),
	}
}

// Mode 返回运行模式（worker / all 等），用于响应标识。
func (t *Tracker) Mode() string { return t.mode }

// MarkRuntimeStarted 标记调度运行期已启动（后台任务已注册完毕）。
// 在此之前 liveness 为 false：端口在监听但还没真正开始消费，不能报健康。
func (t *Tracker) MarkRuntimeStarted() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.runtimeStarted = true
}

// TaskHandle 是单个后台任务的心跳与退出句柄。
type TaskHandle struct {
	tracker *Tracker
	state   *taskState
}

// RegisterTask 登记一个后台任务，返回用于心跳/退出上报的句柄。
// 同名任务重复登记返回既有句柄（幂等），不会产生重复条目。
func (t *Tracker) RegisterTask(name string, opts TaskOptions) *TaskHandle {
	t.mu.Lock()
	defer t.mu.Unlock()
	if existing, ok := t.taskByID[name]; ok {
		return &TaskHandle{tracker: t, state: existing}
	}
	now := t.now()
	st := &taskState{
		name:       name,
		maxSilence: opts.MaxSilence,
		oneShot:    opts.OneShot,
		state:      TaskRunning,
		lastBeat:   now,
	}
	t.tasks = append(t.tasks, st)
	t.taskByID[name] = st
	return &TaskHandle{tracker: t, state: st}
}

// Touch 记录一次任务进展（消费循环每轮/每次租约续期调用）。
func (h *TaskHandle) Touch() {
	if h == nil || h.tracker == nil || h.state == nil {
		return
	}
	t := h.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	if h.state.state == TaskRunning {
		h.state.lastBeat = t.now()
	}
}

// Fail 标记任务失败（panic 或致命错误）。可重复调用，保留首个原因。
func (h *TaskHandle) Fail(err error) {
	if h == nil || h.tracker == nil || h.state == nil {
		return
	}
	t := h.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	if h.state.state == TaskFailed {
		return
	}
	h.state.state = TaskFailed
	if err != nil {
		h.state.err = err.Error()
	} else {
		h.state.err = "task failed"
	}
}

// Finish 在任务 goroutine 退出时调用。
//
// shutdown 表示进程是否正处于关停（ctx 已取消）：关停期间退出记为 stopped；
// 运行期退出对一次性任务是正常完成，对常驻任务则是意外退出（记为 failed，
// 让 liveness 失败，由编排层重启）。已标记 failed 的任务不会被覆盖。
func (h *TaskHandle) Finish(shutdown bool) {
	if h == nil || h.tracker == nil || h.state == nil {
		return
	}
	t := h.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	st := h.state
	if st.state == TaskFailed {
		return
	}
	switch {
	case st.oneShot:
		st.state = TaskCompleted
	case shutdown:
		st.state = TaskStopped
	default:
		st.state = TaskFailed
		st.err = "task exited unexpectedly while the worker was running"
	}
}

// AddDependency 登记一个关键依赖探测函数。
func (t *Tracker) AddDependency(name string, check func(context.Context) error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.depByID[name]; ok {
		return
	}
	dep := &dependencyState{name: name, check: check}
	t.deps = append(t.deps, dep)
	t.depByID[name] = dep
}

type probeResult struct {
	ok      bool
	err     string
	latency time.Duration
}

// probeOne 执行单个依赖探测；带超时与 panic 隔离，探测不能被依赖卡死。
func (t *Tracker) probeOne(ctx context.Context, check func(context.Context) error) probeResult {
	if check == nil {
		return probeResult{err: "dependency check is not configured"}
	}
	probeCtx, cancel := context.WithTimeout(ctx, t.depTimeout)
	defer cancel()
	start := t.now()
	done := make(chan probeResult, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- probeResult{err: fmt.Sprintf("dependency check panicked: %v", r)}
			}
		}()
		err := check(probeCtx)
		if err != nil {
			done <- probeResult{err: err.Error()}
			return
		}
		done <- probeResult{ok: true}
	}()
	select {
	case res := <-done:
		res.latency = t.now().Sub(start)
		return res
	case <-probeCtx.Done():
		return probeResult{err: fmt.Sprintf("probe timed out after %s", t.depTimeout)}
	}
}

// ProbeDependencies 执行一轮依赖探测并记录结果。
// 父 context 已取消时不写入（避免关停过程被误报为依赖故障）。
func (t *Tracker) ProbeDependencies(ctx context.Context) {
	t.mu.Lock()
	deps := append([]*dependencyState(nil), t.deps...)
	t.mu.Unlock()
	for _, dep := range deps {
		if ctx.Err() != nil {
			return
		}
		res := t.probeOne(ctx, dep.check)
		now := t.now()
		t.mu.Lock()
		dep.hasResult = true
		dep.ok = res.ok
		dep.lastErr = res.err
		dep.checkedAt = now
		dep.latency = res.latency
		t.mu.Unlock()
	}
}

// RunDependencyProbes 立即探测一轮，之后每隔 interval 探测一轮，直到 ctx 取消。
func (t *Tracker) RunDependencyProbes(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	t.ProbeDependencies(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t.ProbeDependencies(ctx)
		}
	}
}

// Liveness 返回 liveness 判定与失败原因。
// liveness 只看进程/运行期/任务 goroutine 存活，不访问任何外部依赖，
// 避免数据库抖动引发无意义的重启风暴。
func (t *Tracker) Liveness() (bool, []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	reasons := t.livenessReasonsLocked()
	return len(reasons) == 0, reasons
}

func (t *Tracker) livenessReasonsLocked() []string {
	var reasons []string
	if !t.runtimeStarted {
		reasons = append(reasons, "worker runtime has not started")
	}
	for _, task := range t.tasks {
		if task.state == TaskFailed {
			reasons = append(reasons, fmt.Sprintf("task %s failed: %s", task.name, task.err))
		}
	}
	return reasons
}

// DependencySnapshot 只返回依赖健康判定、原因与明细。
func (t *Tracker) DependencySnapshot() (bool, []string, []DependencyStatus) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	reasons, statuses := t.dependencyStatusLocked(now)
	return len(reasons) == 0, reasons, statuses
}

func (t *Tracker) dependencyStatusLocked(now time.Time) ([]string, []DependencyStatus) {
	var reasons []string
	statuses := make([]DependencyStatus, 0, len(t.deps))
	for _, dep := range t.deps {
		status := DependencyStatus{
			Name: dep.name,
			OK:   dep.hasResult && dep.ok,
		}
		if dep.hasResult {
			checkedAt := dep.checkedAt
			status.CheckedAt = &checkedAt
			status.LatencyMillis = dep.latency.Milliseconds()
			status.Error = dep.lastErr
			if !dep.ok {
				reasons = append(reasons, fmt.Sprintf("dependency %s is unhealthy: %s", dep.name, dep.lastErr))
			} else if age := now.Sub(dep.checkedAt); age > t.depStaleAfter {
				status.OK = false
				status.Error = fmt.Sprintf("probe is stale (last checked %s ago)", age.Round(time.Second))
				reasons = append(reasons, fmt.Sprintf("dependency %s probe is stale (last checked %s ago)", dep.name, age.Round(time.Second)))
			}
		} else {
			status.Error = "not probed yet"
			reasons = append(reasons, fmt.Sprintf("dependency %s has not been probed yet", dep.name))
		}
		statuses = append(statuses, status)
	}
	return reasons, statuses
}

// Snapshot 返回完整健康快照（liveness + readiness + 任务 + 依赖）。
func (t *Tracker) Snapshot() Snapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()

	liveReasons := t.livenessReasonsLocked()
	live := len(liveReasons) == 0

	readyReasons := append([]string(nil), liveReasons...)
	tasks := make([]TaskStatus, 0, len(t.tasks))
	for _, task := range t.tasks {
		status := TaskStatus{
			Name:  task.name,
			State: task.state,
		}
		if task.maxSilence > 0 {
			status.MaxSilenceSeconds = task.maxSilence.Seconds()
		}
		if task.state == TaskRunning {
			beat := task.lastBeat
			status.LastHeartbeatAt = &beat
			age := now.Sub(task.lastBeat)
			ageSeconds := age.Seconds()
			status.HeartbeatAgeSeconds = &ageSeconds
		}
		status.Error = task.err
		tasks = append(tasks, status)

		if task.state == TaskFailed {
			continue // 已在 liveness 原因中
		}
		if task.oneShot {
			if task.state != TaskRunning && task.state != TaskCompleted {
				readyReasons = append(readyReasons, fmt.Sprintf("task %s is not running (state=%s)", task.name, task.state))
			}
			continue
		}
		if task.state != TaskRunning {
			readyReasons = append(readyReasons, fmt.Sprintf("task %s is not running (state=%s)", task.name, task.state))
			continue
		}
		if task.maxSilence > 0 {
			if age := now.Sub(task.lastBeat); age > task.maxSilence {
				readyReasons = append(readyReasons, fmt.Sprintf(
					"task %s heartbeat is stale (last beat %s ago, limit %s)",
					task.name, age.Round(time.Millisecond), task.maxSilence))
			}
		}
	}
	if len(t.tasks) == 0 {
		readyReasons = append(readyReasons, "no worker tasks registered")
	}

	depReasons, deps := t.dependencyStatusLocked(now)
	readyReasons = append(readyReasons, depReasons...)

	ready := len(readyReasons) == 0
	status := "unavailable"
	if ready {
		status = "ok"
	}
	return Snapshot{
		Status:         status,
		Mode:           t.mode,
		Live:           live,
		Ready:          ready,
		RuntimeStarted: t.runtimeStarted,
		StartedAt:      t.started,
		Reasons:        readyReasons,
		Tasks:          tasks,
		Dependencies:   deps,
	}
}
