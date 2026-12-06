package dingtalk

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"itsm-backend/connector"
)

func dingtalkTestConfig(baseURL string) connector.Config {
	settings := map[string]interface{}{}
	if baseURL != "" {
		settings["base_url"] = baseURL
	}
	return connector.Config{
		TenantID:    1,
		Name:        "dingtalk",
		Provider:    "dingtalk",
		Enabled:     true,
		Credentials: map[string]string{"app_key": "ak", "app_secret": "secret"},
		Settings:    settings,
	}
}

// TestInitRejectsUnsafeBaseURL 锁死凭据外带防线：钉钉 Token 刷新把
// appsecret 拼进 URL query，Init 必须拒绝任何非官方域名。
func TestInitRejectsUnsafeBaseURL(t *testing.T) {
	bad := []string{
		"http://127.0.0.1:8080",
		"http://169.254.169.254/latest/meta-data",
		"http://172.17.0.1",
		"https://evil.example.com",
		"https://oapi.dingtalk.com.evil.com",
		"file:///etc/passwd",
	}
	for _, raw := range bad {
		t.Run(raw, func(t *testing.T) {
			err := New().Init(context.Background(), dingtalkTestConfig(raw))
			require.Error(t, err, "Init 必须拒绝恶意 base_url %s", raw)
			require.True(t, errors.Is(err, connector.ErrUnsafeEndpoint), "错误必须可被识别为端点不安全: %v", err)
		})
	}
}

func TestInitAllowsOfficialAndDefaultBaseURL(t *testing.T) {
	require.NoError(t, New().Init(context.Background(), dingtalkTestConfig("")))
	require.NoError(t, New().Init(context.Background(), dingtalkTestConfig("https://oapi.dingtalk.com")))
	require.NoError(t, New().Init(context.Background(), dingtalkTestConfig("https://eco.taobao.com")))
}
