package middleware

import (
	"math"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ulule/limiter/v3"
	memoryStore "github.com/ulule/limiter/v3/drivers/store/memory"
	"itsm-backend/common"
)

// LoginRateLimiter middleware for login endpoint
// 默认 10 次/分钟/IP(经 LOGIN_RATE_LIMIT 环境变量可调,启动期读取)。
//
// ulule 语义说明:本中间件先 Peek(只读)后 Get(自增),memory store 的
// Reached 判据为 count > limit(见 drivers/store/common/context.go,
// `reached = !(count <= limit)`)。因此第 k 次请求在第 k-1 > limit 时被拒,
// **有效放行预算 = limit + 1**(默认配置实测 11 次/min/IP,第 12 次 429)。
// 注释里的 limit 值是配置语义,不是精确放行数;历史行为保持不变。
// 命中时返回 retry_after_seconds,前端可展示倒计时;同时设 Retry-After HTTP 头。
func LoginRateLimiter() gin.HandlerFunc {
	return newLoginRateLimiterWithRate(limiter.Rate{
		Limit:  int64(mustRateLimitFromEnv(LoginRateLimitEnv, DefaultLoginRateLimitPerMinute)),
		Period: RateLimitWindow,
	})
}

// newLoginRateLimiterWithRate 按给定速率构造登录限流中间件。
// 独立成构造器是为了测试可注入秒级窗口,做确定性的预算与恢复断言,
// 不必依赖整分钟的墙钟等待。
func newLoginRateLimiterWithRate(rate limiter.Rate) gin.HandlerFunc {
	store := memoryStore.NewStore()
	limiterInstance := limiter.New(store, rate)

	return func(c *gin.Context) {
		key := c.ClientIP() // Use IP address as the key

		// Peek checks without incrementing (to check if already limited)
		ctx, err := limiterInstance.Peek(c.Request.Context(), key)
		if err != nil {
			common.Fail(c, common.InternalErrorCode, "限流服务异常")
			c.Abort()
			return
		}

		if ctx.Reached {
			resetAt := time.Unix(ctx.Reset, 0)
			retryAfter := int(math.Ceil(time.Until(resetAt).Seconds()))
			if retryAfter < 1 {
				retryAfter = 1
			}
			c.Header("Retry-After", itoa(retryAfter))
			common.FailWithData(c, common.RateLimitCode, "登录请求过于频繁，请稍后再试", gin.H{
				"retryAfterSeconds": retryAfter,
			})
			c.Abort()
			return
		}

		// Actually increment the counter for this valid request
		if _, err := limiterInstance.Get(c.Request.Context(), key); err != nil {
			common.Fail(c, common.InternalErrorCode, "限流服务异常")
			c.Abort()
			return
		}

		c.Next()
	}
}

// itoa 避免 strconv 依赖（ulule/limiter 已经传递 time.Time Reset，简化返回整数秒）
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
