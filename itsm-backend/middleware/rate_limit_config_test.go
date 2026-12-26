package middleware

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ulule/limiter/v3"
)

// newLoginTestRouter 构造挂 LoginRateLimiter 的最小路由(调用方用固定 RemoteAddr 发请求)。
func newLoginTestRouter(limitMiddleware gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/login", limitMiddleware, func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	return r
}

func doLoginRequest(r *gin.Engine, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	req.RemoteAddr = remoteAddr
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestLoginRateLimiterEnvOverrideBudget 红前置:LOGIN_RATE_LIMIT 必须真实生效。
// 设 LOGIN_RATE_LIMIT=2,ulule 语义(Reached = count > limit,先 Peek 后 Get)
// 下有效预算 = limit+1 = 3 次/min/IP,第 4 次 429。
func TestLoginRateLimiterEnvOverrideBudget(t *testing.T) {
	t.Setenv("LOGIN_RATE_LIMIT", "2")

	r := newLoginTestRouter(LoginRateLimiter())
	const ip = "10.1.1.1:12345"

	statuses := make([]int, 0, 5)
	for i := 0; i < 5; i++ {
		statuses = append(statuses, doLoginRequest(r, ip).Code)
	}

	for i, code := range statuses[:3] {
		if code != http.StatusOK {
			t.Fatalf("第 %d 次请求期望放行(预算内),实际 %d;全部状态 %v", i+1, code, statuses)
		}
	}
	if statuses[3] != http.StatusTooManyRequests {
		t.Fatalf("第 4 次请求期望 429(超出 LOGIN_RATE_LIMIT=2 的有效预算 3),实际 %d;全部状态 %v", statuses[3], statuses)
	}
	if statuses[4] != http.StatusTooManyRequests {
		t.Fatalf("第 5 次请求期望继续 429,实际 %d;全部状态 %v", statuses[4], statuses)
	}
}

// TestLoginRateLimiterPerIPIsolation 不同来源 IP 独立预算,互不挤占。
// 注意 ulule 语义(Reached = count > limit)下有效预算 = limit+1:
// LOGIN_RATE_LIMIT=1 时每 IP 放行 2 次,第 3 次才 429。
func TestLoginRateLimiterPerIPIsolation(t *testing.T) {
	t.Setenv("LOGIN_RATE_LIMIT", "1")

	r := newLoginTestRouter(LoginRateLimiter())
	const ipA = "10.2.0.1:1000"
	const ipB = "10.2.0.2:2000"

	// 各自预算内:每 IP 前 2 次放行
	for i, ip := range []string{ipA, ipB, ipA, ipB} {
		if got := doLoginRequest(r, ip).Code; got != http.StatusOK {
			t.Fatalf("第 %d 发(%s)应放行(独立预算内),实际 %d", i+1, ip, got)
		}
	}
	// 各自第 3 次:独立触发 429
	for _, ip := range []string{ipA, ipB} {
		if got := doLoginRequest(r, ip).Code; got != http.StatusTooManyRequests {
			t.Fatalf("%s 超预算后应 429,实际 %d", ip, got)
		}
	}
}

// TestRateLimitFromEnv 表驱动:未配置回落默认;非法配置必须显式报错(启动期 fail-fast)。
func TestRateLimitFromEnv(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		want    int
		wantErr bool
	}{
		{"未设置回落默认", "", 500, false},
		{"纯空白视为未设置", "   ", 500, false},
		{"合法正整数", "123", 123, false},
		{"前后空白被裁剪", " 456 ", 456, false},
		{"非整数报错", "abc", 0, true},
		{"浮点报错", "12.5", 0, true},
		{"零报错", "0", 0, true},
		{"负数报错", "-5", 0, true},
		{"护栏上限内合法", "1000000", 1000000, false},
		{"超护栏报错", "1000001", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.value != "" || tt.name == "纯空白视为未设置" {
				os.Setenv(RateLimitEnv, tt.value)
				t.Cleanup(func() { os.Unsetenv(RateLimitEnv) })
			} else {
				os.Unsetenv(RateLimitEnv)
				t.Cleanup(func() { os.Unsetenv(RateLimitEnv) })
			}
			got, err := RateLimitFromEnv(RateLimitEnv, 500)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("期望报错,实际 got=%d err=nil", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("期望成功,实际 err=%v", err)
			}
			if got != tt.want {
				t.Fatalf("期望 %d,实际 %d", tt.want, got)
			}
		})
	}
}

// TestLoginRateLimiterRecoversAfterWindow 秒级窗口注入:预算耗尽 429 后,
// 窗口滑动即恢复可用(确定性,不依赖整分钟墙钟)。
func TestLoginRateLimiterRecoversAfterWindow(t *testing.T) {
	r := newLoginTestRouter(newLoginRateLimiterWithRate(limiter.Rate{
		Limit:  2,
		Period: time.Second,
	}))
	const ip = "10.3.0.1:3000"

	for i := 0; i < 3; i++ {
		if got := doLoginRequest(r, ip).Code; got != http.StatusOK {
			t.Fatalf("窗口内第 %d 次应放行(预算=limit+1=3),实际 %d", i+1, got)
		}
	}
	if got := doLoginRequest(r, ip).Code; got != http.StatusTooManyRequests {
		t.Fatalf("第 4 次应 429,实际 %d", got)
	}
	time.Sleep(1200 * time.Millisecond)
	if got := doLoginRequest(r, ip).Code; got != http.StatusOK {
		t.Fatalf("窗口滑动后应恢复放行,实际 %d", got)
	}
}
