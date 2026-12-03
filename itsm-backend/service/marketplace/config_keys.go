package marketplace

import (
	"regexp"
	"strings"
)

// 连接器动态配置 map 的键由各 provider 的实现直接读取（例如
// connector/builtin/feishu 读 credentials["app_id"]，wecom 读
// credentials["corp_id"]），不是 DTO 字段。
//
// 前端 httpClient 统一把请求体键名转成 camelCase，因此 "我的应用" 配置面
// 写入的是 appId/corpId/encodingAesKey。若原样落库，运行态取不到任何
// snake_case 键，配置保存后连接器仍然起不来。这里在 marketplace 的服务
// 边界把这两个动态 map 的键归一到 provider 使用的 canonical 形式：
// camelCase -> snake_case，已经是 snake_case 的键保持不变。
//
// 只处理 credentials/settings 两个容器；顶层 DTO 字段、其他动态 map
// （oauth、metadata 等）不受影响，避免把外部协议字段误改。
var camelKeyBoundary = regexp.MustCompile(`([a-z0-9])([A-Z])`)

func canonicalConfigKey(key string) string {
	return strings.ToLower(camelKeyBoundary.ReplaceAllString(key, "${1}_${2}"))
}

func normalizeConfigMap(m map[string]interface{}) map[string]interface{} {
	if m == nil {
		return nil
	}
	out := make(map[string]interface{}, len(m))
	for key, value := range m {
		out[canonicalConfigKey(key)] = value
	}
	return out
}

// NormalizeConnectorConfigKeys 把 credentials/settings 的键归一为 snake_case。
// 返回值是新 map，不修改调用方传入的 installation.Config。
func NormalizeConnectorConfigKeys(config map[string]interface{}) map[string]interface{} {
	if config == nil {
		return nil
	}
	out := make(map[string]interface{}, len(config))
	for key, value := range config {
		switch key {
		case "credentials", "settings":
			nested, ok := value.(map[string]interface{})
			if ok {
				out[key] = normalizeConfigMap(nested)
				continue
			}
		}
		out[key] = value
	}
	return out
}
