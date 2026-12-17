package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"itsm-backend/connector"
	"itsm-backend/connector/marketplace"
	"itsm-backend/dto"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// 连接器健康检查把第三方原始错误直接下发给前端。
//
// 根因（真实缺陷）：三家 IM 连接器与 webhook / email 连接器的 HealthCheck 在失败时
// 直接写 `Message: err.Error()`，handler 的 Health / Lifecycle / 配置列表再把 Message
// 原样下发。第三方 SDK 与标准库的错误文本里常含内部细节：
//   - IMAP 认证失败带服务器主机名与登录用户名；
//   - 飞书 / 企微 / 钉钉的 SDK 错误带请求 URL 与 app secret / token 片段；
//   - webhook 拨号失败带内网地址与端口。
// 这些内容对运营者没有可操作性，却扩大了内部拓扑与凭据片段的暴露面。
//
// 本文件用「会泄密的桩连接器」做负证明：响应里不得出现原始错误文本，
// 同时保留可安全下发的固定运维文案。

// leakyHealthStub 模拟一个健康检查失败时回显敏感细节的连接器。
type leakyHealthStub struct {
	message string
	extra   map[string]interface{}
}

func (s *leakyHealthStub) Manifest() connector.Manifest {
	return connector.Manifest{
		Name:                "leaky-health-stub",
		Version:             "1.0.0",
		Title:               "泄密健康桩",
		Provider:            "leaky",
		Type:                connector.TypeCustom,
		Capabilities:        []connector.Capability{connector.CapHealthCheck},
		RequiredPermissions: []string{"connector.read"},
	}
}

func (s *leakyHealthStub) Init(_ context.Context, _ connector.Config) error { return nil }

func (s *leakyHealthStub) Send(_ context.Context, _ *connector.Message) error { return nil }

func (s *leakyHealthStub) HealthCheck(_ context.Context) connector.HealthStatus {
	return connector.HealthStatus{
		OK:        false,
		Message:   s.message,
		CheckedAt: time.Now(),
		Extra:     s.extra,
	}
}

func (s *leakyHealthStub) Close() error { return nil }

// newLeakyHealthFixture 装配一个会泄密的连接器实例，返回 handler。
func newLeakyHealthFixture(t *testing.T, message string, extra map[string]interface{}) *Handler {
	t.Helper()
	reg := connector.NewRegistry()
	reg.Register(func() connector.Connector {
		return &leakyHealthStub{message: message, extra: extra}
	})

	mgr := connector.NewManager(reg, zap.NewNop().Sugar())
	err := mgr.Provision(context.Background(), connector.Config{
		TenantID: 1,
		Name:     "leaky-health-stub",
		Provider: "leaky",
		Enabled:  true,
		Settings: map[string]interface{}{},
	})
	require.NoError(t, err)
	return NewHandler(mgr, reg, marketplace.New(), zap.NewNop().Sugar(), nil)
}

// 调用健康检查并解码响应。
func callHealth(t *testing.T, h *Handler) dto.ConnectorHealthResponse {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/connectors/health", nil)
	c.Set("tenant_id", 1)
	c.Set("user_id", 7)
	h.Health(c)

	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())

	var resp struct {
		Code int                         `json:"code"`
		Data dto.ConnectorHealthResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp.Data
}

// 负证明：第三方原始错误不得出现在健康检查响应里。
func TestHealth_RedactsRawProviderError(t *testing.T) {
	// 模拟 IMAP / SDK 的典型错误文本：含主机名、用户名、请求 URL 与 token 片段。
	leaky := "dial tcp 10.0.3.17:993: read: connection refused " +
		"(user=svc-itsm@corp.internal, token=abc123secret, url=https://open.feishu.cn/open-apis/auth/v3/tenant_access_token/internal)"

	h := newLeakyHealthFixture(t, leaky, nil)
	data := callHealth(t, h)

	require.Len(t, data.Items, 1)
	item := data.Items[0]

	assert.False(t, item.OK, "失败态不得被改写成成功")
	assert.NotContains(t, item.Message, "10.0.3.17", "响应不得包含内网主机地址")
	assert.NotContains(t, item.Message, "svc-itsm@corp.internal", "响应不得包含登录用户名")
	assert.NotContains(t, item.Message, "abc123secret", "响应不得包含 token 片段")
	assert.NotContains(t, item.Message, "open.feishu.cn", "响应不得包含第三方请求 URL")
	assert.Contains(t, item.Message, "脱敏", "失败文案应替换为可操作提示而非原始错误")
}

// 负证明：Extra 里的非白名单字段不得下发。
func TestHealth_RedactsNonAllowlistedExtra(t *testing.T) {
	leaky := "boom"
	extra := map[string]interface{}{
		"started_at": time.Now(),
		"uptime_s":   42,
		"token":      "super-secret-token",
		"endpoint":   "https://internal.corp.local/hook",
		"app_secret": "s3cr3t-value",
	}

	h := newLeakyHealthFixture(t, leaky, extra)
	data := callHealth(t, h)

	require.Len(t, data.Items, 1)
	item := data.Items[0]

	assert.NotContains(t, item.Extra, "token", "Extra 不得下发 token")
	assert.NotContains(t, item.Extra, "endpoint", "Extra 不得下发内部端点")
	assert.NotContains(t, item.Extra, "app_secret", "Extra 不得下发凭据")
	assert.Contains(t, item.Extra, "started_at", "白名单诊断字段应保留")
	assert.Contains(t, item.Extra, "uptime_s", "白名单诊断字段应保留")
}

// 正控制：不含敏感细节的固定运维文案应原样保留（不能一律抹掉，否则运营者无从判断）。
func TestHealth_KeepsSafeOperationalMessages(t *testing.T) {
	for _, safe := range []string{
		"not initialized",
		"settings.url missing",
		"HTTP 502",
	} {
		t.Run(safe, func(t *testing.T) {
			h := newLeakyHealthFixture(t, safe, nil)
			data := callHealth(t, h)
			require.Len(t, data.Items, 1)
			assert.Equal(t, safe, data.Items[0].Message, "安全运维文案必须原样保留")
		})
	}
}

// 负证明：Lifecycle 视图的 lastError 同样不得回显原始错误。
func TestLifecycle_RedactsRawProviderError(t *testing.T) {
	leaky := "dial tcp 10.0.3.17:993: read: connection refused (user=svc-itsm@corp.internal)"

	h := newLeakyHealthFixture(t, leaky, nil)

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/connectors/lifecycle", nil)
	c.Set("tenant_id", 1)
	c.Set("user_id", 7)
	h.Lifecycle(c)

	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
	body := w.Body.String()

	assert.NotContains(t, body, "10.0.3.17", "Lifecycle 响应不得包含内网主机地址")
	assert.NotContains(t, body, "svc-itsm@corp.internal", "Lifecycle 响应不得包含登录用户名")
	assert.True(t, strings.Contains(body, "脱敏") || !strings.Contains(body, "connection refused"),
		"原始错误不得出现在 Lifecycle 响应里")
}

// 单元级：脱敏函数本身的边界行为。
func TestSanitizeHealthMessage_Boundaries(t *testing.T) {
	assert.Equal(t, "", sanitizeHealthMessage("", false))
	assert.Equal(t, "", sanitizeHealthMessage("   ", true), "空白文案归一为空串")

	// 成功态的固定文案原样保留。
	assert.Equal(t, "tenant_access_token valid", sanitizeHealthMessage("tenant_access_token valid", true))

	// 失败态：非白名单文案一律脱敏。
	assert.Contains(t, sanitizeHealthMessage("connection refused", false), "脱敏")
	assert.Contains(t, sanitizeHealthMessage("HTTP 500 Internal Server Error", false), "脱敏",
		"带非数字后缀的 HTTP 文案不是白名单形态")

	// 白名单形态。
	assert.Equal(t, "HTTP 502", sanitizeHealthMessage("HTTP 502", false))
	assert.Equal(t, "HTTP 404", sanitizeHealthMessage("HTTP 404", false))
	assert.Contains(t, sanitizeHealthMessage("HTTP 502oops", false), "脱敏")
}

func TestSanitizeHealthExtra_Boundaries(t *testing.T) {
	assert.Nil(t, sanitizeHealthExtra(nil))
	assert.Nil(t, sanitizeHealthExtra(map[string]interface{}{}))
	assert.Nil(t, sanitizeHealthExtra(map[string]interface{}{"token": "x"}))

	// uptime_s 只接受数值形态。
	out := sanitizeHealthExtra(map[string]interface{}{"uptime_s": 42})
	assert.Equal(t, map[string]interface{}{"uptime_s": 42}, out)

	// 字符串形态的 uptime_s 必须丢弃。
	out = sanitizeHealthExtra(map[string]interface{}{"uptime_s": "42"})
	assert.Nil(t, out, "非数值 uptime_s 不得下发")

	// started_at 接受 time.Time 与字符串。
	now := time.Now()
	out = sanitizeHealthExtra(map[string]interface{}{"started_at": now})
	assert.Contains(t, out, "started_at")

	out = sanitizeHealthExtra(map[string]interface{}{"started_at": "2026-12-17T00:00:00Z"})
	assert.Contains(t, out, "started_at")

	// 其他形态丢弃。
	out = sanitizeHealthExtra(map[string]interface{}{"started_at": 12345})
	assert.Nil(t, out)
}

// 格式输出检查：确保脱敏后的文案不会把结构化字段弄坏。
func TestSanitizeHealthMessage_PreservesPlainText(t *testing.T) {
	msg := "connect refused"
	got := sanitizeHealthMessage(msg, false)
	assert.True(t, strings.HasPrefix(got, "连接器健康检查失败"), "got=%q", got)
	assert.False(t, strings.Contains(got, "%s"), "脱敏文案不得含格式化占位符残留")
	assert.NotEmpty(t, fmt.Sprintf("%s", got))
}
