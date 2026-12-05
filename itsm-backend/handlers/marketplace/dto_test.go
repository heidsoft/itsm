package marketplace

import (
	"encoding/json"
	"testing"

	// 触发内置 provider 注册，MissingConnectorCredentials 只认 manifest 声明。
	_ "itsm-backend/connector/builtin/wecom"
	"itsm-backend/ent"
	"itsm-backend/ent/marketplaceitem"

	"github.com/stretchr/testify/require"
)

func TestMaskSensitiveConfigRedactsNestedSecretsAndKeepsStructure(t *testing.T) {
	config := map[string]interface{}{
		"credentials": map[string]interface{}{
			"appId":             "cli_123",
			"appSecret":         "real-secret",
			"verificationToken": "real-token",
		},
		"oauth": map[string]interface{}{
			"access_token":  "real-access",
			"refresh_token": "real-refresh",
			"expires_in":    float64(7200),
		},
		"settings": map[string]interface{}{
			"region": "cn-north",
		},
	}

	masked := MaskSensitiveConfig(config)

	require.Equal(t, "***", masked["credentials"].(map[string]interface{})["appSecret"])
	require.Equal(t, "***", masked["credentials"].(map[string]interface{})["verificationToken"])
	require.Equal(t, "cli_123", masked["credentials"].(map[string]interface{})["appId"])
	require.Equal(t, "***", masked["oauth"].(map[string]interface{})["access_token"])
	require.Equal(t, "***", masked["oauth"].(map[string]interface{})["refresh_token"])
	require.Equal(t, float64(7200), masked["oauth"].(map[string]interface{})["expires_in"])
	require.Equal(t, "cn-north", masked["settings"].(map[string]interface{})["region"])

	serialized, _ := json.Marshal(masked)
	require.NotContains(t, string(serialized), "real-secret")
	require.NotContains(t, string(serialized), "real-access")
	require.NotContains(t, string(serialized), "real-refresh")
}

func TestMaskSensitiveConfigRedactsWeComEncodingAESKey(t *testing.T) {
	config := map[string]interface{}{
		"credentials": map[string]interface{}{
			"corp_id":          "ww_1",
			"corp_secret":      "real-secret",
			"encoding_aes_key": "real-aes-key",
		},
	}

	masked := MaskSensitiveConfig(config)
	credentials := masked["credentials"].(map[string]interface{})

	require.Equal(t, "ww_1", credentials["corp_id"])
	require.Equal(t, "***", credentials["corp_secret"])
	require.Equal(t, "***", credentials["encoding_aes_key"], "回调解密密钥不能随配置接口回传明文")

	serialized, _ := json.Marshal(masked)
	require.NotContains(t, string(serialized), "real-aes-key")
}

func TestMaskSensitiveConfigHandlesNilAndNonMapValues(t *testing.T) {
	require.Nil(t, MaskSensitiveConfig(nil))
	masked := MaskSensitiveConfig(map[string]interface{}{"count": float64(3)})
	require.Equal(t, float64(3), masked["count"])
}

func wecomInstallationWithConfig(config map[string]interface{}) *ent.TenantInstallation {
	return &ent.TenantInstallation{
		Config: config,
		Edges: ent.TenantInstallationEdges{
			Item: &ent.MarketplaceItem{
				Name: "wecom-connector",
				Type: marketplaceitem.TypeConnector,
			},
		},
	}
}

func TestMissingCredentialsComesFromProviderManifestOnly(t *testing.T) {
	// 缺凭据时只暴露键名；errorMessage 里的文案不参与分类。
	in := wecomInstallationWithConfig(nil)
	in.ErrorMessage = `connector runtime is not ready: connector "wecom" init failed: wecom: credentials.corp_id and corp_secret are required`
	resp := ToInstallationResponse(in)
	require.Equal(t, []string{"corp_id", "corp_secret"}, resp.MissingCredentials)

	// 已填的密钥只能以掩码出现在响应里，missingCredentials 不携带任何值。
	in = wecomInstallationWithConfig(map[string]interface{}{
		"credentials": map[string]interface{}{"corp_secret": "super-secret-value"},
	})
	resp = ToInstallationResponse(in)
	require.Equal(t, []string{"corp_id"}, resp.MissingCredentials)
	serialized, err := json.Marshal(resp)
	require.NoError(t, err)
	require.NotContains(t, string(serialized), "super-secret-value")
	require.Contains(t, string(serialized), `"missingCredentials":["corp_id"]`)
}

func TestMissingCredentialsHonorsNormalizedAndPartialConfig(t *testing.T) {
	// 存量 camelCase 键由服务边界归一后算「已填」；只报真正缺的键。
	in := wecomInstallationWithConfig(map[string]interface{}{
		"credentials": map[string]interface{}{
			"corpId":     "ww_123",
			"corpSecret": "",
		},
	})
	require.Equal(t, []string{"corp_secret"}, ToInstallationResponse(in).MissingCredentials)

	// 掩码形态代表库里有值，不能误报成「待配置」。
	in = wecomInstallationWithConfig(map[string]interface{}{
		"credentials": map[string]interface{}{
			"corp_id":     "ww_123",
			"corp_secret": "***",
		},
	})
	require.Empty(t, ToInstallationResponse(in).MissingCredentials)
}

func TestMissingCredentialsFailsClosedForUnknownOrNonConnector(t *testing.T) {
	// 没有 manifest 声明时宁可不分类，也不能把真故障显示成「待配置」。
	in := &ent.TenantInstallation{
		Edges: ent.TenantInstallationEdges{
			Item: &ent.MarketplaceItem{Name: "unknown-connector", Type: marketplaceitem.TypeConnector},
		},
	}
	require.Nil(t, ToInstallationResponse(in).MissingCredentials)

	in.Edges.Item = &ent.MarketplaceItem{Name: "wecom-connector", Type: marketplaceitem.TypeSkill}
	require.Nil(t, ToInstallationResponse(in).MissingCredentials)
}
