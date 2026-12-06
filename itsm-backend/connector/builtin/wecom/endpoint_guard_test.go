package wecom

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"itsm-backend/connector"
)

func wecomTestConfig(baseURL string) connector.Config {
	settings := map[string]interface{}{}
	if baseURL != "" {
		settings["base_url"] = baseURL
	}
	return connector.Config{
		TenantID:    1,
		Name:        "wecom",
		Provider:    "wecom",
		Enabled:     true,
		Credentials: map[string]string{"corp_id": "corp", "corp_secret": "secret"},
		Settings:    settings,
	}
}

// TestInitRejectsUnsafeBaseURL 锁死凭据外带防线：Init 必须拒绝任何
// 非官方域名的 base_url。企微 Token 刷新把 corp_secret 拼进 URL query，
// 若 base_url 可控，GET /connectors/health（仅 connector:read）即可外带凭据。
func TestInitRejectsUnsafeBaseURL(t *testing.T) {
	bad := []string{
		"http://127.0.0.1:8080",
		"http://169.254.169.254/latest/meta-data",
		"http://192.168.1.10",
		"https://evil.example.com",
		"https://qyapi.weixin.qq.com.evil.com",
		"file:///etc/passwd",
	}
	for _, raw := range bad {
		t.Run(raw, func(t *testing.T) {
			err := New().Init(context.Background(), wecomTestConfig(raw))
			require.Error(t, err, "Init 必须拒绝恶意 base_url %s", raw)
			require.True(t, errors.Is(err, connector.ErrUnsafeEndpoint), "错误必须可被识别为端点不安全: %v", err)
		})
	}
}

func TestInitAllowsOfficialAndDefaultBaseURL(t *testing.T) {
	require.NoError(t, New().Init(context.Background(), wecomTestConfig("")))
	require.NoError(t, New().Init(context.Background(), wecomTestConfig("https://qyapi.weixin.qq.com")))
	require.NoError(t, New().Init(context.Background(), wecomTestConfig("https://QYAPI.WEIXIN.QQ.COM")))
}
