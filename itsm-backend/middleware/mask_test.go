package middleware

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// 审计脱敏回归锁。
//
// 缺陷（2026-11-05 白盒审查）：白名单只写下划线写法，而 DTO 的 json tag 是
// 驼峰 `newPassword`，于是改密请求的明文新密码原样写进 audit_logs。
// 下面按「命名变体 × 嵌套结构」逐类锁死，避免以后新增 DTO 再漏。

func TestMaskSensitiveFields_MasksPasswordCamelCase(t *testing.T) {
	// 这是 ChangePassword 接口的真实请求体形状（见 dto/user_dto.go:98-104）。
	body := `{"oldPassword":"OldPass2026!","newPassword":"NewPass2026!","confirmPassword":"NewPass2026!"}`

	masked := MaskSensitiveFields(body)

	require.NotContains(t, masked, "NewPass2026!")
	require.NotContains(t, masked, "OldPass2026!")
	require.Contains(t, masked, `"newPassword":"***"`)
	require.Contains(t, masked, `"oldPassword":"***"`)
}

func TestMaskSensitiveFields_MasksAllNamingVariants(t *testing.T) {
	cases := map[string]string{
		"snake_case":  `{"new_password":"x1"}`,
		"kebab-case":  `{"new-password":"x1"}`,
		"camelCase":   `{"newPassword":"x1"}`,
		"PascalCase":  `{"NewPassword":"x1"}`,
		"upper snake": `{"NEW_PASSWORD":"x1"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			require.NotContains(t, MaskSensitiveFields(body), "x1", "键名变体必须同样被脱敏")
		})
	}
}

func TestMaskSensitiveFields_MasksCredentialKeys(t *testing.T) {
	values := map[string]string{
		"accessToken":      "tok-a",
		"refresh_token":    "tok-r",
		"csrfToken":        "csrf-v",
		"idToken":          "id-v",
		"clientSecret":     "sec-v",
		"app_secret":       "sec-a",
		"x-api-key":        "key-v",
		"apiKey":           "key-a",
		"privateKey":       "pk-v",
		"authorization":    "Bearer abc",
		"session_token":    "sess-v",
		"bot_token":        "bot-v",
		"db_password":      "db-v",
		"encrypt_key":      "enc-v",
		"encoding_aes_key": "aes-v",
		"encodingAesKey":   "aes-camel-v",
		"feishu_token":     "fs-v",
	}
	for key, value := range values {
		t.Run(key, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{key: value})
			require.NoError(t, err)

			masked := MaskSensitiveFields(string(body))
			require.NotContains(t, masked, value, "键 %s 的值必须被脱敏", key)
		})
	}
}

func TestMaskSensitiveFields_MasksNestedAndArrays(t *testing.T) {
	body := `{"user":{"profile":{"newPassword":"deep-secret"},"contacts":[{"email":"a@b.com","phone":"13800138000"}]},"items":[{"accessToken":"arr-token"}]}`

	masked := MaskSensitiveFields(body)

	require.NotContains(t, masked, "deep-secret")
	require.NotContains(t, masked, "a@b.com")
	require.NotContains(t, masked, "13800138000")
	require.NotContains(t, masked, "arr-token")
	require.True(t, json.Valid([]byte(masked)), "脱敏后必须仍是合法 JSON：%s", masked)
}

func TestMaskSensitiveFields_LeavesOrdinaryFieldsAlone(t *testing.T) {
	body := `{"title":"无法登录","status":"open","priority":"high","ticketId":42,"count":3,"enabled":true,"note":null}`

	require.Equal(t, body, MaskSensitiveFields(body), "普通业务字段不应被改写，否则审计失去排查价值")
}

func TestMaskSensitiveFields_MasksNonStringScalars(t *testing.T) {
	// 少数接入方把 token 直接写成数字，字符串规则会漏掉。
	require.NotContains(t, MaskSensitiveFields(`{"cardNumber":4111111111111111}`), "4111111111111111")
	require.NotContains(t, MaskSensitiveFields(`{"password":123456}`), "123456")
}

func TestMaskSensitiveFields_HandlesEscapedQuotes(t *testing.T) {
	body := `{"password":"a\"b","title":"ok"}`

	masked := MaskSensitiveFields(body)

	require.NotContains(t, masked, `a\"b`)
	require.Contains(t, masked, `"title":"ok"`)
}

func TestMaskSensitiveFields_IsIdempotent(t *testing.T) {
	body := `{"newPassword":"x","title":"t"}`
	once := MaskSensitiveFields(body)

	require.Equal(t, once, MaskSensitiveFields(once), "重复脱敏不得继续变化")
}

func TestMaskSensitiveFields_NonJSONPassesThrough(t *testing.T) {
	body := "not a json body"
	require.Equal(t, body, MaskSensitiveFields(body))
	require.Equal(t, "", MaskSensitiveFields(""))
}

func TestMaskSensitiveFields_MasksPasswordConfirm(t *testing.T) {
	// PasswordResetRequest（dto/auth_dto.go:130-135）的真实请求体形状。
	// 归一化后 passwordConfirm → "passwordconfirm"：既不以 password 结尾
	// （它以 confirm 结尾），也不在精确名单里，于是明文副本原样落进审计正文。
	// 这是「同一份明文的第二个副本」——password 被脱敏而 confirm 没有，
	// 脱敏等于完全失效。
	body := `{"token":"abc123","email":"a@b.com","password":"PlainPass2026!","passwordConfirm":"PlainPass2026!"}`

	masked := MaskSensitiveFields(body)

	require.NotContains(t, masked, "PlainPass2026!", "两次输入的密码是同一份明文，漏一个等于全漏")
	require.Contains(t, masked, `"password":"***"`)
	require.Contains(t, masked, `"passwordConfirm":"***"`)
	require.True(t, json.Valid([]byte(masked)), "脱敏后必须仍是合法 JSON：%s", masked)
	// token / email 同属该请求体，也必须脱敏（既有规则已覆盖，此处一并锁定）。
	require.NotContains(t, masked, "abc123")
	require.NotContains(t, masked, "a@b.com")
}

func TestIsSensitiveFieldKey(t *testing.T) {
	sensitive := []string{"password", "newPassword", "old_password", "passwd", "pwd", "accessToken", "jwt", "clientSecret", "x-api-key", "cookie", "Set-Cookie", "cvv", "idNumber", "passwordConfirm", "confirmPassword", "PasswordConfirmation"}
	for _, key := range sensitive {
		require.True(t, IsSensitiveFieldKey(key), "%s 应判定为敏感", key)
	}

	// 反向：带 password 字样但语义是「展示/状态描述」的字段不得脱敏，
	// 否则审计正文里最有用的排查线索会被一起抹掉。
	// passwordUpdatedAtHint 曾在本批被 contains("password") 误伤（既有用例打红才暴露），
	// 故保留它作为这条边界的哨兵。
	safe := []string{"title", "status", "priority", "tokenType", "passwordUpdatedAtHint", "tenantId", "userId", "description"}
	for _, key := range safe {
		require.False(t, IsSensitiveFieldKey(key), "%s 不应判定为敏感", key)
	}
}

func TestMaskSensitiveFields_DecodesJSONKeys(t *testing.T) {
	cases := map[string]string{
		"lowercase":     `{"pass\u0077ord":"secret-value"}`,
		"uppercase":     `{"pass\u0057ord":"secret-value"}`,
		"nested":        `{"profile":{"pass\u0077ord":"secret-value"}}`,
		"array":         `[{"pass\u0077ord":"secret-value"}]`,
		"escaped_quote": `{"prefix\"pass\u0077ord":"secret-value"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			masked := MaskSensitiveFields(body)
			require.NotContains(t, masked, "secret-value", "合法转义不能绕过敏感键判定")
			require.True(t, json.Valid([]byte(masked)))
			require.Equal(t, masked, MaskSensitiveFields(masked))
		})
	}
}

func TestMaskSensitiveFields_InvalidKeyEscapeFallsBack(t *testing.T) {
	// 非法 JSON 仍可能含可识别的敏感后缀，解码失败不能短路脱敏。
	require.Equal(t, `{"\qpassword":"***"}`, MaskSensitiveFields(`{"\qpassword":"secret-value"}`))
	// 原始串也没有敏感后缀时仍无法识别；非法转义不是有效业务键名，保留此边界。
	body := `{"pass\qword":"secret-value"}`
	require.Equal(t, body, MaskSensitiveFields(body))
}

// OAuth 授权码按端点上下文脱敏（V4.0 r13）。
// SSOBindRequest（dto/sso_dto.go）的 code 是一次性授权码；同为 code 键名，
// 在业务端点却是 tenant/provider/country/response code，绝不能全局掩码。
func TestMaskSensitiveFieldsForAudit_SSOEndpointsMaskCode(t *testing.T) {
	body := `{"provider":"corp-oidc","state":"forged-state","code":"forged-code"}`
	for _, path := range []string{
		"/api/v1/auth/sso/bind",
		"/api/v1/auth/sso/unbind",
		"/api/v1/auth/sso/callback",
	} {
		t.Run(path, func(t *testing.T) {
			masked := MaskSensitiveFieldsForAudit(body, path)
			require.NotContains(t, masked, "forged-code", "授权码必须脱敏")
			require.Contains(t, masked, `"code":"***"`, "保留键名便于审计定位")
			require.Contains(t, masked, "corp-oidc", "非敏感字段保留")
			require.True(t, json.Valid([]byte(masked)))
		})
	}
}

func TestMaskSensitiveFieldsForAudit_NonSSOEndpointsKeepCode(t *testing.T) {
	// 反向保护：全仓大量 DTO 用 code 表示业务编码，非 SSO 端点原样保留，
	// 否则审计正文里最关键的定位线索被抹掉（这正是「不能全局加 code」的原因）。
	cases := map[string]string{
		"/api/v1/tenants":            `{"code":"TENANT-001","name":"租户A"}`,
		"/api/v1/auth/sso/providers": `{"code":"corp-oidc","enabled":true}`,
		"/api/v1/changes":            `{"code":"CHG-2026-001","risk":"high"}`,
	}
	for path, body := range cases {
		t.Run(path, func(t *testing.T) {
			require.Equal(t, body, MaskSensitiveFieldsForAudit(body, path),
				"业务端点 code 不得被误伤")
		})
	}
}

func TestMaskSensitiveFieldsForAudit_CodeVariantsAndIdempotent(t *testing.T) {
	// 键名大小写/转义变体与通用名单走同一归一化路径。
	cases := []string{
		`{"Code":"secret-code"}`,
		`{"CODE":"secret-code"}`,
		`{"co\u0064e":"secret-code"}`,
	}
	for _, body := range cases {
		t.Run(body, func(t *testing.T) {
			once := MaskSensitiveFieldsForAudit(body, "/api/v1/auth/sso/bind")
			require.NotContains(t, once, "secret-code")
			require.Equal(t, once, MaskSensitiveFieldsForAudit(once, "/api/v1/auth/sso/bind"),
				"重复脱敏不得继续变化")
		})
	}
}

func TestMaskSensitiveFieldsForAudit_SSOEndpointKeepsGenericMasking(t *testing.T) {
	// 上下文脱敏是在通用名单之上叠加，不得削弱既有 password/token 脱敏。
	body := `{"code":"auth-code","password":"PlainPass2026!","accessToken":"tok-v","title":"绑定失败"}`
	masked := MaskSensitiveFieldsForAudit(body, "/api/v1/auth/sso/bind")
	require.NotContains(t, masked, "auth-code")
	require.NotContains(t, masked, "PlainPass2026!")
	require.NotContains(t, masked, "tok-v")
	require.Contains(t, masked, `"title":"绑定失败"`)
	require.True(t, json.Valid([]byte(masked)))
}

func TestIsSensitiveFieldKey_UsesHumanWrittenKey(t *testing.T) {
	require.True(t, IsSensitiveFieldKey("passWord"))
	require.False(t, IsSensitiveFieldKey(`pass\u0077ord`))
}
