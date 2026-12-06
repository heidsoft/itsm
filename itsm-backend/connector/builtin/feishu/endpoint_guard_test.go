package feishu

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"itsm-backend/connector"
)

func feishuTestConfig(baseURL string) connector.Config {
	settings := map[string]interface{}{}
	if baseURL != "" {
		settings["base_url"] = baseURL
	}
	return connector.Config{
		TenantID:    1,
		Name:        "feishu",
		Provider:    "feishu",
		Enabled:     true,
		Credentials: map[string]string{"app_id": "app", "app_secret": "secret"},
		Settings:    settings,
	}
}

// TestInitRejectsUnsafeBaseURL 锁死凭据外带防线：飞书 Token 刷新把
// app_secret 放进请求体发往 base_url，Init 必须拒绝任何非官方域名。
func TestInitRejectsUnsafeBaseURL(t *testing.T) {
	bad := []string{
		"http://127.0.0.1:8080",
		"http://169.254.169.254",
		"http://10.1.2.3",
		"https://evil.example.com",
		"https://open.feishu.cn.evil.com",
		"ftp://open.feishu.cn",
	}
	for _, raw := range bad {
		t.Run(raw, func(t *testing.T) {
			err := New().Init(context.Background(), feishuTestConfig(raw))
			require.Error(t, err, "Init 必须拒绝恶意 base_url %s", raw)
			require.True(t, errors.Is(err, connector.ErrUnsafeEndpoint), "错误必须可被识别为端点不安全: %v", err)
		})
	}
}

func TestInitAllowsOfficialAndDefaultBaseURL(t *testing.T) {
	require.NoError(t, New().Init(context.Background(), feishuTestConfig("")))
	require.NoError(t, New().Init(context.Background(), feishuTestConfig("https://open.feishu.cn")))
	require.NoError(t, New().Init(context.Background(), feishuTestConfig("https://open.larksuite.com")))
}
