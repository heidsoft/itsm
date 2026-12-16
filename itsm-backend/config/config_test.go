package config

import (
	"os"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// inBackendRoot 把工作目录切到 itsm-backend（LoadConfig 从 "." 与 "./config" 找 config.yaml）。
func inBackendRoot(t *testing.T) {
	t.Helper()
	old, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(".."))
	t.Cleanup(func() {
		_ = os.Chdir(old)
		viper.Reset()
	})
	viper.Reset()
}

// TestPublicBaseURLFromEnv 锁住「配置先行」链路：PUBLIC_BASE_URL 覆盖 config.yaml，
// 且尾部斜杠被归一，避免生成 https://host//reset-password。
func TestPublicBaseURLFromEnv(t *testing.T) {
	inBackendRoot(t)
	t.Setenv("PUBLIC_BASE_URL", "https://itsm.cloudmesh.top/")

	cfg, err := LoadConfig()
	require.NoError(t, err)
	require.Equal(t, "https://itsm.cloudmesh.top", cfg.PublicBaseURL,
		"PUBLIC_BASE_URL 必须覆盖默认值并归一尾部斜杠")
}

// TestPublicBaseURLDefault 空环境时用 config.yaml 的 localhost 默认，本地二进制直跑仍可用。
func TestPublicBaseURLDefault(t *testing.T) {
	inBackendRoot(t)
	t.Setenv("PUBLIC_BASE_URL", "")

	cfg, err := LoadConfig()
	require.NoError(t, err)
	require.Equal(t, "http://localhost:3000", cfg.PublicBaseURL,
		"未注入 PUBLIC_BASE_URL 时应回落到 config.yaml 默认值")
}
