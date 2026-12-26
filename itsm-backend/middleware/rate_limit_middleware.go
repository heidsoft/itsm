package middleware

import (
	"context"

	"github.com/gin-gonic/gin"

	"itsm-backend/common"
)

// DistributedRateLimiter 抽象分布式限流器(供回退中间件与测试注入)。
// 与 router 包的 RateLimiterInterface 同一契约;router 侧类型保持不动。
type DistributedRateLimiter interface {
	Allow(ctx context.Context, clientIP string) (bool, error)
}

// RateLimiterFallbackLogger Redis 故障切换到内存回退时的告警回调(透传结构化日志字段)。
type RateLimiterFallbackLogger func(msg string, keysAndValues ...interface{})

// RedisRateLimitMiddlewareWithFallback 以分布式限流为主,Redis 故障时切换到
// 更严格的进程内回退限流器 —— fail-closed,禁止故障放行。
// 回退期间为「每实例独立计数」,多实例部署时该窗口的一致性由部署形态保障
// (见 docs/audits/2026-12-26-v13-g1-qa0435-rate-limit.md);恢复后自动回到共享 Redis 窗口。
func RedisRateLimitMiddlewareWithFallback(
	primary DistributedRateLimiter,
	fallback *RateLimiter,
	onFallback RateLimiterFallbackLogger,
) gin.HandlerFunc {
	return func(c *gin.Context) {
		clientIP := c.ClientIP()
		allowed, err := primary.Allow(c.Request.Context(), clientIP)
		if err != nil {
			if onFallback != nil {
				onFallback("Redis rate limiter unavailable, using strict in-memory fallback", "error", err)
			}
			allowed = fallback.Allow(clientIP)
		}
		if !allowed {
			common.Fail(c, common.RateLimitCode, "请求过于频繁，请稍后再试")
			c.Abort()
			return
		}
		c.Next()
	}
}
