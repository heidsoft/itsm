package bootstrap

import (
	"context"
	"fmt"
	"strings"
	"time"

	"itsm-backend/config"
	"itsm-backend/internal/wsnotify"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

const (
	// wsFanoutRedisDialTimeout 是单次拨号的耗时上界：启动期不可达时快速失败，
	// 交给 Fanout 的退避循环重建，不阻塞进程启动。
	wsFanoutRedisDialTimeout = 2 * time.Second
	// wsFanoutRedisIOTimeout 是单条命令的读写上界（PUBLISH 另有 2s ctx 超时兜底）。
	wsFanoutRedisIOTimeout = 2 * time.Second
)

// newWSFanoutRedisClient builds the Redis client that bridges WebSocket pushes
// between the api process (which owns the client connections) and the worker
// process (which runs the notification delivery command).
//
// 配置了 REDIS_HOST 就总是返回客户端：启动期 Redis 暂不可达时不再丢弃客户端
// （丢弃会让 Fanout 永久退化为进程内投递，Redis 恢复后必须重启进程才能恢复
// 跨进程推送，QA-0492）。连接由 wsnotify.Fanout 的生命周期维护——api/all 进程
// 的订阅按指数退避重建，worker 进程的发布侧探测周期刷新状态。
// 只有未配置 REDIS_HOST（单进程部署）时才返回 nil，推送回退为进程内投递。
func newWSFanoutRedisClient(cfg *config.Config, logger *zap.SugaredLogger) *redis.Client {
	if logger == nil {
		logger = zap.NewNop().Sugar()
	}
	if cfg == nil || strings.TrimSpace(cfg.Redis.Host) == "" {
		logger.Warn("REDIS_HOST is empty: websocket notification fanout stays process-local; " +
			"clients connected to another api process will not receive pushed notifications")
		return nil
	}
	logger.Infow("websocket notification fanout configured",
		"redis_addr", fmt.Sprintf("%s:%d", cfg.Redis.Host, cfg.Redis.Port), "channel", wsnotify.Channel)
	return redis.NewClient(&redis.Options{
		Addr:            fmt.Sprintf("%s:%d", cfg.Redis.Host, cfg.Redis.Port),
		Password:        cfg.Redis.Password,
		DB:              cfg.Redis.DB,
		DialTimeout:     wsFanoutRedisDialTimeout,
		ReadTimeout:     wsFanoutRedisIOTimeout,
		WriteTimeout:    wsFanoutRedisIOTimeout,
		MaxRetries:      1,
		MinRetryBackoff: 50 * time.Millisecond,
		MaxRetryBackoff: 500 * time.Millisecond,
	})
}

// startWSFanout runs the cross-process fanout subscriber in processes that
// serve WebSocket clients (api and all). The subscription is rebuilt with
// backoff after a failure and stops when ctx is cancelled (app exit context).
func (app *Application) startWSFanout(ctx context.Context) {
	if app.WSFanout == nil {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				app.Logger.Errorw("websocket fanout subscriber panicked", "panic", r)
			}
		}()
		app.WSFanout.Run(ctx)
	}()
}

// startWSFanoutPublisher runs the fanout publish-path probe in the worker
// process (publish-only role: it never subscribes). Redis reachability and
// recovery are reflected in the fanout state for health and metrics.
func (app *Application) startWSFanoutPublisher(ctx context.Context) {
	if app.WSFanout == nil {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				app.Logger.Errorw("websocket fanout publisher probe panicked", "panic", r)
			}
		}()
		app.WSFanout.RunPublisher(ctx)
	}()
}
