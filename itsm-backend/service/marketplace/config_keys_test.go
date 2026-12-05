package marketplace

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeConnectorConfigKeysUsesProviderKeyNames(t *testing.T) {
	cases := []struct {
		name      string
		incoming  map[string]interface{}
		container string
		key       string
		want      string
	}{
		{
			name:      "feishu app id",
			incoming:  map[string]interface{}{"credentials": map[string]interface{}{"appId": "cli_1"}},
			container: "credentials",
			key:       "app_id",
			want:      "cli_1",
		},
		{
			name:      "feishu verification token",
			incoming:  map[string]interface{}{"credentials": map[string]interface{}{"verificationToken": "vtok"}},
			container: "credentials",
			key:       "verification_token",
			want:      "vtok",
		},
		{
			name:      "wecom corp id",
			incoming:  map[string]interface{}{"credentials": map[string]interface{}{"corpId": "ww_1"}},
			container: "credentials",
			key:       "corp_id",
			want:      "ww_1",
		},
		{
			name:      "wecom encoding aes key",
			incoming:  map[string]interface{}{"credentials": map[string]interface{}{"encodingAesKey": "aes-1"}},
			container: "credentials",
			key:       "encoding_aes_key",
			want:      "aes-1",
		},
		{
			name:      "settings base url",
			incoming:  map[string]interface{}{"settings": map[string]interface{}{"baseUrl": "https://example.test"}},
			container: "settings",
			key:       "base_url",
			want:      "https://example.test",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			normalized := NormalizeConnectorConfigKeys(tc.incoming)
			container := normalized[tc.container].(map[string]interface{})
			require.Equal(t, tc.want, container[tc.key])
			require.Len(t, container, 1, "归一后不应残留 camelCase 副本")
		})
	}
}

func TestNormalizeConnectorConfigKeysKeepsCanonicalKeysAndOtherMaps(t *testing.T) {
	config := map[string]interface{}{
		"credentials": map[string]interface{}{"app_id": "cli_1", "app_secret": "sec"},
		"settings":    map[string]interface{}{"region": "cn"},
		"oauth":       map[string]interface{}{"access_token": "keep_snake_case"},
		"version":     float64(2),
	}

	normalized := NormalizeConnectorConfigKeys(config)

	credentials := normalized["credentials"].(map[string]interface{})
	require.Equal(t, "cli_1", credentials["app_id"])
	require.Equal(t, "sec", credentials["app_secret"])
	require.Len(t, credentials, 2, "canonical 键不能被重复复制")
	require.Equal(t, "keep_snake_case", normalized["oauth"].(map[string]interface{})["access_token"])
	require.Equal(t, float64(2), normalized["version"])
	require.Equal(t, "cli_1", config["credentials"].(map[string]interface{})["app_id"], "原 map 不应被就地修改")
}

func TestNormalizeThenRestoreMaskedConfigKeepsRealSecret(t *testing.T) {
	// 回归：前端把出站掩码原样回写时，必须先归一键再还原，否则真实密钥被 "***" 覆盖。
	stored := map[string]interface{}{
		"credentials": map[string]interface{}{"corp_id": "ww_1", "corp_secret": "real-secret"},
	}
	incoming := map[string]interface{}{
		"credentials": map[string]interface{}{"corpId": "ww_1", "corpSecret": "***"},
	}

	restored := RestoreMaskedConfig(NormalizeConnectorConfigKeys(incoming), NormalizeConnectorConfigKeys(stored))

	require.Equal(t, "real-secret", restored["credentials"].(map[string]interface{})["corp_secret"])
}
