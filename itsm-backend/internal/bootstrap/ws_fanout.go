package bootstrap

import (
	"context"
	"fmt"
	"time"

	"itsm-backend/config"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

const wsFanoutRedisPingTimeout = 2 * time.Second

// newWSFanoutRedisClient builds the Redis client that bridges WebSocket pushes
// between the api process (which owns the client connections) and the worker
// process (which runs the notification delivery command). It returns nil when
// Redis is not configured or unreachable at startup: the fanout then degrades
// to process-local delivery (single-process deployments keep working) and an
// explicit warning is logged instead of silently losing realtime pushes.
func newWSFanoutRedisClient(cfg *config.Config, logger *zap.SugaredLogger) *redis.Client {
	if logger == nil {
		logger = zap.NewNop().Sugar()
	}
	if cfg == nil || cfg.Redis.Host == "" {
		logger.Warn("REDIS_HOST is empty: websocket notification fanout stays process-local; " +
			"clients connected to another api process will not receive pushed notifications")
		return nil
	}
	client := redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%d", cfg.Redis.Host, cfg.Redis.Port),
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	})
	pingCtx, cancel := context.WithTimeout(context.Background(), wsFanoutRedisPingTimeout)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		logger.Warnw("redis is unreachable: websocket notification fanout stays process-local; "+
			"clients connected to another api process will not receive pushed notifications", "error", err)
		_ = client.Close()
		return nil
	}
	logger.Info("websocket notification fanout bridged via redis")
	return client
}

// startWSFanout runs the cross-process fanout subscriber in processes that
// serve WebSocket clients (api and all). Subscription reconnection is handled
// inside go-redis PubSub; the goroutine lives for the process lifetime.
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
