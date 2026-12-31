package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"itsm-backend/config"
	"itsm-backend/database"
	"itsm-backend/internal/commandbus"
	"itsm-backend/internal/workerhealth"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
)

const (
	// defaultWorkerHealthPort 是 worker 健康端点默认端口（仅 worker 模式监听，
	// 只读、不对外发布端口；与 Web API 的 8090 分离）。
	defaultWorkerHealthPort = 8091
	// workerDependencyProbeInterval 是关键依赖的探测周期。
	workerDependencyProbeInterval = 10 * time.Second
	// workerDependencyProbeTimeout 是单次依赖探测的耗时上界（快速失败）。
	workerDependencyProbeTimeout = 3 * time.Second
	// workerCommandLoopMaxSilence 是命令消费循环的最大静默时长：空闲时每
	// pollInterval（1s）上报一次，长耗时命令执行期间由租约续期（leaseTTL/3
	// = 20s）上报；超过 45s 无进展说明消费循环卡死。
	workerCommandLoopMaxSilence = 45 * time.Second
)

// resolveWorkerHealthPort 解析 ITSM_WORKER_HEALTH_PORT，留空用默认 8091，
// 非法值 fail-fast（不静默回落到默认端口，否则探针打到错误端口）。
func resolveWorkerHealthPort(raw string) (int, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return defaultWorkerHealthPort, nil
	}
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid ITSM_WORKER_HEALTH_PORT %q: expected 1-65535", raw)
	}
	return port, nil
}

// newWorkerHealthRedisClient 只为健康探测创建 Redis 客户端（Ping），
// 不参与业务读写；未配置 REDIS_HOST 时返回 nil，由依赖检查报为不可用。
func newWorkerHealthRedisClient(cfg *config.Config) *redis.Client {
	if cfg == nil || strings.TrimSpace(cfg.Redis.Host) == "" {
		return nil
	}
	return redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%d", cfg.Redis.Host, cfg.Redis.Port),
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	})
}

// startWorkerHealthRuntime 创建健康跟踪器，并启动关键依赖周期探测。
// 必须在 startBackgroundTasks 之前调用：后台任务会登记到该 tracker 上。
func (app *Application) startWorkerHealthRuntime(ctx context.Context, mode ProcessMode) {
	app.workerHealthRedis = newWorkerHealthRedisClient(app.Cfg)
	app.workerHealth = app.newWorkerHealthTracker(mode, app.workerHealthRedis)
	go app.workerHealth.RunDependencyProbes(ctx, workerDependencyProbeInterval)
}

// closeWorkerHealthRuntime 释放健康探测用的 Redis 连接。
func (app *Application) closeWorkerHealthRuntime() {
	if app.workerHealthRedis != nil {
		_ = app.workerHealthRedis.Close()
		app.workerHealthRedis = nil
	}
}

// newWorkerHealthTracker 装配 worker 健康跟踪器：PostgreSQL、命令总线存储
// 与 Redis 是 worker 消费的关键依赖，任一不可用都让 readiness 失败；
// 依赖探测使用独立短超时，结果过期同样按不可用处理。
func (app *Application) newWorkerHealthTracker(mode ProcessMode, redisClient *redis.Client) *workerhealth.Tracker {
	tracker := workerhealth.NewTracker(workerhealth.Options{
		Mode:                 string(mode),
		DependencyTimeout:    workerDependencyProbeTimeout,
		DependencyStaleAfter: 3 * workerDependencyProbeInterval,
	})
	tracker.AddDependency("database", func(ctx context.Context) error {
		db := database.GetRawDB()
		if db == nil {
			return errors.New("database connection is not initialized")
		}
		return db.PingContext(ctx)
	})
	tracker.AddDependency("command_bus_storage", func(ctx context.Context) error {
		if app.DBClient == nil {
			return errors.New("command storage client is not initialized")
		}
		return commandbus.ValidateStorage(ctx, app.DBClient)
	})
	tracker.AddDependency("redis", func(ctx context.Context) error {
		if redisClient == nil {
			return errors.New("redis is not configured (REDIS_HOST is empty)")
		}
		return redisClient.Ping(ctx).Err()
	})
	return tracker
}

// startBackgroundTask 启动 panic-safe 的后台 goroutine，并登记到健康跟踪器：
// panic 或运行期意外退出会让 liveness 失败（编排层据此重启），一次性任务的
// 正常完成不算失败。ctx 取消后的退出记为 stopped，不触发重启。
func (app *Application) startBackgroundTask(ctx context.Context, name string, opts workerhealth.TaskOptions, fn func()) *workerhealth.TaskHandle {
	var handle *workerhealth.TaskHandle
	if app.workerHealth != nil {
		handle = app.workerHealth.RegisterTask(name, opts)
	}
	app.backgroundWG.Add(1)
	go func() {
		defer app.backgroundWG.Done()
		defer func() {
			if r := recover(); r != nil {
				handle.Fail(fmt.Errorf("panic: %v", r))
				app.Logger.Errorw("background task panicked, recovered",
					"task", name,
					"panic", r,
					"stack", string(debug.Stack()),
				)
				return
			}
			handle.Finish(ctx.Err() != nil)
		}()
		fn()
	}()
	return handle
}

// startWorkerHealthServer 在 worker 进程内启动只读健康监听（默认 :8091）：
// /healthz liveness、/readyz readiness（含依赖健康）、/healthz/dependencies
// 依赖明细。端口被占用等启动失败直接返回错误，由调用方 fail-fast。
func (app *Application) startWorkerHealthServer() (*http.Server, error) {
	port, err := resolveWorkerHealthPort(os.Getenv("ITSM_WORKER_HEALTH_PORT"))
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, fmt.Errorf("listen on worker health port %d: %w", port, err)
	}
	handler := workerhealth.NewHandler(app.workerHealth)
	if os.Getenv("METRICS_REQUIRE_AUTH") == "false" {
		// 与 API 进程 /metrics 同口径：默认不暴露，只有显式设置
		// METRICS_REQUIRE_AUTH=false 时才在只读健康端口挂载。worker 是通知的
		// 发布侧，发布成功/失败与扇出状态指标只存在于 worker 进程内（QA-0492）；
		// 8091 不对外发布，安全边界与健康探针一致。
		mux := http.NewServeMux()
		mux.Handle("/metrics", promhttp.Handler())
		mux.Handle("/", handler)
		handler = mux
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if serveErr := server.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			// 健康端口不可达等同于 worker 不可观测：直接退出进程，交由编排层重启。
			app.Logger.Fatalw("worker health server failed", "error", serveErr)
		}
	}()
	app.Logger.Infow("worker health endpoints listening",
		"port", port, "liveness", "/healthz", "readiness", "/readyz", "dependencies", "/healthz/dependencies")
	return server, nil
}

// shutdownWorkerHealthServer 在 worker 收到关停信号后停止健康监听。
func (app *Application) shutdownWorkerHealthServer(server *http.Server) {
	if server == nil {
		return
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		app.Logger.Warnw("worker health server shutdown failed", "error", err)
	}
}
