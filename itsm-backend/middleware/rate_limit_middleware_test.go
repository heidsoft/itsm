package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// stubPrimary 可编程的分布式限流器替身。
type stubPrimary struct {
	ret bool
	err error
}

func (s *stubPrimary) Allow(_ context.Context, _ string) (bool, error) {
	return s.ret, s.err
}

func newFallbackTestRouter(primary DistributedRateLimiter, onFallback RateLimiterFallbackLogger) (*gin.Engine, *RateLimiter) {
	gin.SetMode(gin.TestMode)
	fallback := NewRateLimiter(1, time.Minute)
	r := gin.New()
	r.GET("/api", RedisRateLimitMiddlewareWithFallback(primary, fallback, onFallback), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	return r, fallback
}

func doGet(r *gin.Engine, ip string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api", nil)
	req.RemoteAddr = ip
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestRedisFallbackMiddlewarePrimaryAllows 主路径正常:直接放行,不触回退。
func TestRedisFallbackMiddlewarePrimaryAllows(t *testing.T) {
	fallbackCalled := false
	r, _ := newFallbackTestRouter(&stubPrimary{ret: true}, func(string, ...interface{}) { fallbackCalled = true })

	if got := doGet(r, "10.4.0.1:1").Code; got != http.StatusOK {
		t.Fatalf("主限流器放行应 200,实际 %d", got)
	}
	if fallbackCalled {
		t.Fatal("主限流器正常时不应触 发回退告警")
	}
}

// TestRedisFallbackMiddlewarePrimaryDenies 主限流器明确拒绝:429,不触回退。
func TestRedisFallbackMiddlewarePrimaryDenies(t *testing.T) {
	r, _ := newFallbackTestRouter(&stubPrimary{ret: false}, nil)

	w := doGet(r, "10.4.0.2:1")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("主限流器拒绝应 429,实际 %d", w.Code)
	}
	if body := w.Body.String(); !strings.Contains(body, "请求过于频繁") {
		t.Fatalf("429 响应体应含限流文案,实际 %q", body)
	}
}

// TestRedisFallbackMiddlewareOnRedisError Redis 故障:必须走内存严格回退,
// 回退预算独立生效(fail-closed,禁止故障放行)。
func TestRedisFallbackMiddlewareOnRedisError(t *testing.T) {
	var logged []interface{}
	r, _ := newFallbackTestRouter(
		&stubPrimary{err: errors.New("redis connection refused")},
		func(msg string, kv ...interface{}) {
			logged = append(logged, msg)
		},
	)

	// 回退内存限流器预算=1(>= 语义):第 1 发经回退放行,第 2 发被回退拒绝。
	if got := doGet(r, "10.4.0.3:1").Code; got != http.StatusOK {
		t.Fatalf("回退首请求应放行,实际 %d", got)
	}
	if got := doGet(r, "10.4.0.3:1").Code; got != http.StatusTooManyRequests {
		t.Fatalf("回退预算耗尽后应 429,实际 %d", got)
	}
	if len(logged) == 0 {
		t.Fatal("回退触发时必须产生告警日志")
	}
}

// TestRedisFallbackMiddlewareFallbackIsPerIP 回退限流按 IP 独立计数。
func TestRedisFallbackMiddlewareFallbackIsPerIP(t *testing.T) {
	r, _ := newFallbackTestRouter(&stubPrimary{err: errors.New("redis down")}, nil)

	if got := doGet(r, "10.4.0.4:1").Code; got != http.StatusOK {
		t.Fatalf("IP-A 经回退应放行,实际 %d", got)
	}
	if got := doGet(r, "10.4.0.5:1").Code; got != http.StatusOK {
		t.Fatalf("IP-B 独立预算应放行,实际 %d", got)
	}
}
