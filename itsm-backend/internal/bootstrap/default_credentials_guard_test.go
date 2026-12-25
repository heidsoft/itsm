package bootstrap

import (
	"context"
	"os"
	"strings"
	"testing"

	"itsm-backend/config"
	"itsm-backend/ent/enttest"
	_ "itsm-backend/ent/runtime"
	"itsm-backend/middleware"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGuardDefaultCredentialsRejectsProductionDefaults(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "admin123")
	t.Setenv("JWT_SECRET", "your-jwt-secret")
	t.Setenv("DB_PASSWORD", "postgres")

	risks := GuardDefaultCredentials("saas")

	assertRisk := func(code, severity string) {
		t.Helper()
		for _, risk := range risks {
			if risk.Code == code {
				assert.Equal(t, severity, risk.Severity)
				return
			}
		}
		t.Errorf("expected risk %s", code)
	}
	assertRisk("DEFAULT_ADMIN_PASSWORD", "fatal")
	assertRisk("DEFAULT_JWT_SECRET", "fatal")
	assertRisk("WEAK_DB_PASSWORD", "warning")
}

func TestGuardDefaultCredentialsRejectsPrivateProductionDefaults(t *testing.T) {
	t.Setenv("ENV", "")
	t.Setenv("ADMIN_PASSWORD", "admin123")
	t.Setenv("JWT_SECRET", "your-jwt-secret")
	t.Setenv("DB_PASSWORD", "postgres")

	assert.NotEmpty(t, GuardDefaultCredentials("private"))
}

func TestGuardDefaultCredentialsAllowsExplicitDevelopment(t *testing.T) {
	t.Setenv("ENV", "development")
	t.Setenv("ADMIN_PASSWORD", "admin123")
	t.Setenv("JWT_SECRET", "your-jwt-secret")
	t.Setenv("DB_PASSWORD", "postgres")

	assert.Empty(t, GuardDefaultCredentials("private"))
}

func TestGuardDefaultCredentialsAcceptsStrongProductionCredentials(t *testing.T) {
	t.Setenv("ENV", "")
	t.Setenv("ADMIN_PASSWORD", "A-unique-bootstrap-password-2026!")
	t.Setenv("JWT_SECRET", "86eab260e28f4e13b9121cbf6c916cf8fba27c1907dd4d84")
	t.Setenv("DB_PASSWORD", "database-password-from-secret-manager")

	assert.Empty(t, GuardDefaultCredentials("saas_msp"))
}

func TestGuardRuntimeCredentialsDoesNotRequireConsumedAdminSecret(t *testing.T) {
	t.Setenv("ENV", "production")
	t.Setenv("ADMIN_PASSWORD", "")
	t.Setenv("JWT_SECRET", "86eab260e28f4e13b9121cbf6c916cf8fba27c1907dd4d84")
	t.Setenv("DB_PASSWORD", "database-password-from-secret-manager")

	assert.Empty(t, GuardRuntimeCredentials(
		"private",
		"86eab260e28f4e13b9121cbf6c916cf8fba27c1907dd4d84",
		"database-password-from-secret-manager",
	))
	assert.NotEmpty(t, GuardBootstrapAdminCredentials("private", ""))
}

func TestGuardRuntimeCredentialsUsesEffectiveConfiguration(t *testing.T) {
	t.Setenv("ENV", "production")
	t.Setenv("JWT_SECRET", "")
	t.Setenv("DB_PASSWORD", "")

	strong := GuardRuntimeCredentials(
		"private",
		"86eab260e28f4e13b9121cbf6c916cf8fba27c1907dd4d84",
		"database-password-from-config-file",
	)
	assert.Empty(t, strong)

	weak := GuardRuntimeCredentials("private", "your-jwt-secret", "postgres")
	assert.Len(t, weak, 2)
}

func TestNeedsBootstrapAdminTracksPersistedAdministrator(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:bootstrap-admin?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	needsAdmin, err := needsBootstrapAdmin(ctx, client)
	require.NoError(t, err)
	assert.True(t, needsAdmin)

	rootTenant, err := client.Tenant.Create().
		SetName("Platform").
		SetCode("default").
		Save(ctx)
	require.NoError(t, err)

	needsAdmin, err = needsBootstrapAdmin(ctx, client)
	require.NoError(t, err)
	assert.True(t, needsAdmin)

	_, err = client.User.Create().
		SetUsername("admin").
		SetEmail("admin@example.com").
		SetName("Platform Admin").
		SetRole("super_admin").
		SetPasswordHash("already-hashed").
		SetTenantID(rootTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	needsAdmin, err = needsBootstrapAdmin(ctx, client)
	require.NoError(t, err)
	assert.False(t, needsAdmin)
}

func TestValidateWebStartupConfigRejectsMutationFlags(t *testing.T) {
	for _, tc := range []struct {
		name        string
		autoMigrate bool
		autoSeed    bool
	}{
		{name: "auto migrate", autoMigrate: true},
		{name: "auto seed", autoSeed: true},
		{name: "both", autoMigrate: true, autoSeed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Deployment: config.DeploymentConfig{
				AutoMigrate: tc.autoMigrate,
				AutoSeed:    tc.autoSeed,
			}}
			assert.Error(t, ValidateWebStartupConfig(cfg))
		})
	}

	assert.NoError(t, ValidateWebStartupConfig(&config.Config{}))
}

func TestConfigurePermissionModeFailsClosedByDefault(t *testing.T) {
	original := middleware.PermissionConfig.Mode
	t.Cleanup(func() { middleware.PermissionConfig.Mode = original })

	configurePermissionMode("")
	require.Equal(t, middleware.PermissionConfigModeDBOnly, middleware.PermissionConfig.Mode)

	configurePermissionMode("production")
	require.Equal(t, middleware.PermissionConfigModeDBOnly, middleware.PermissionConfig.Mode)

	configurePermissionMode("development")
	require.Equal(t, middleware.PermissionConfigModeFallback, middleware.PermissionConfig.Mode)
}

// TestLLMProductionStartupDegradesWithoutAPIKey 锁死 V11.0 P1：
// 生产后端未配置 LLM_API_KEY（或为占位符）时不得终止启动，核心 ITSM 必须独立可用；
// 判定函数必须接在 NewApplication 的真实启动点，且不得靠伪造密钥绕过。
func TestLLMProductionStartupDegradesWithoutAPIKey(t *testing.T) {
	cases := []struct {
		name                 string
		environment, ginMode string
		apiKey               string
		degraded, production bool
	}{
		{"production_empty", "production", "", "", true, true},
		{"release_gin_empty", "", "release", "", true, true},
		{"production_placeholder", "production", "", "sk-your-api-key", true, true},
		{"production_real_key", "production", "", "sk-real-provider-key-2026", false, false},
		{"development_empty", "development", "", "", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			degraded, production := llmStartupDegraded(tc.environment, tc.ginMode, tc.apiKey)
			assert.Equal(t, tc.degraded, degraded)
			assert.Equal(t, tc.production, production)
		})
	}

	raw, err := os.ReadFile("app.go")
	require.NoError(t, err)
	src := string(raw)
	require.Contains(t, src, `llmStartupDegraded(resolveEnvironment(), os.Getenv("GIN_MODE"), llmConfig.APIKey)`,
		"NewApplication 必须在真实启动点接线 LLM 降级判定")
	require.False(t, strings.Contains(src, "LLM API Key 未配置：生产环境必须设置真实的 LLM_API_KEY"),
		"生产环境不得再因 LLM_API_KEY 缺失终止核心 ITSM 启动")
}
