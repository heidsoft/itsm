package middleware

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// 限流配置环境变量与默认值。
// 单位:次/分钟/IP。时间窗口固定 1 分钟(RateLimitWindow)。
// 默认值与历史行为一致(全局 500、登录 10);配置仅在启动期读取,运行期不生效变更。
const (
	// RateLimitEnv 全局每分钟每 IP 请求上限(Redis 与内存两条路径共用)。
	RateLimitEnv = "RATE_LIMIT"
	// LoginRateLimitEnv 登录类端点每分钟每 IP 尝试上限(/auth/login、register、
	// forgot/reset-password、validate-reset-token、SSO initiate/callback 各自独立计数)。
	LoginRateLimitEnv = "LOGIN_RATE_LIMIT"

	// DefaultGlobalRateLimitPerMinute 未配置时的全局默认,与历史行为一致。
	DefaultGlobalRateLimitPerMinute = 500
	// DefaultLoginRateLimitPerMinute 未配置时的登录默认,与历史行为一致。
	// 注意 ulule 语义(见 rate_limiter.go)下实际放行预算为 limit+1。
	DefaultLoginRateLimitPerMinute = 10
	// DefaultRedisFallbackRateLimitPerMinute Redis 故障时内存回退的严格上限(fail-closed)。
	DefaultRedisFallbackRateLimitPerMinute = 10

	// MaxRateLimitPerMinute 启动护栏:超出视为溢出/不合理配置,拒绝启动。
	MaxRateLimitPerMinute = 1_000_000

	// RateLimitWindow 固定时间窗口。
	RateLimitWindow = time.Minute
)

// RateLimitFromEnv 解析「次/分钟」限流配置。
// 未设置(或纯空白)返回默认值;设置了但非法(非整数、<=0、超过护栏上限)
// 返回 error,调用方必须在启动期 fail-fast,不得静默回落。
func RateLimitFromEnv(name string, def int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s=%q 不是合法整数: %w", name, raw, err)
	}
	if n <= 0 {
		return 0, fmt.Errorf("%s=%d 必须为正整数", name, n)
	}
	if n > MaxRateLimitPerMinute {
		return 0, fmt.Errorf("%s=%d 超过护栏上限 %d", name, n, MaxRateLimitPerMinute)
	}
	return n, nil
}

// mustRateLimitFromEnv 启动期无退路的解析:非法配置直接 panic(启动失败),
// 用于无法返回 error 的中间件构造路径。
func mustRateLimitFromEnv(name string, def int) int {
	limit, err := RateLimitFromEnv(name, def)
	if err != nil {
		panic("rate limit config: " + err.Error())
	}
	return limit
}
