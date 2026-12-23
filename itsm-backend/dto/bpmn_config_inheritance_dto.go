package dto

import "errors"

// ErrConfigNotFound 表示全局 → 租户 → 部门 → 团队 各层级均未命中配置。
// 这是合法的空结果而非内部错误：调用方必须用 errors.Is 区分，并映射为
// data=null 的成功响应，不能返回 500/5001。
// 下沉说明：共享层保留同名别名，保证 errors.Is 包装链与空结果语义不变。
var ErrConfigNotFound = errors.New("config not found")

// 域配置继承模式是闭合枚举。写入口必须校验，解析入口遇到脏数据只能记日志跳过，
// 不能静默当成 inherit（历史上会让「新增配置」看起来保存成功却永远不生效）。
const (
	InheritModeInherit  = "inherit"
	InheritModeOverride = "override"
	InheritModeExtend   = "extend"
)

// IsValidInheritMode 报告 mode 是否为受支持的继承模式。
func IsValidInheritMode(mode string) bool {
	switch mode {
	case InheritModeInherit, InheritModeOverride, InheritModeExtend:
		return true
	default:
		return false
	}
}

// ConfigFieldSource 解释单个最终生效字段的来源。字段路径用 "." 连接嵌套对象
// （例如 "sla.resolution"），数组/标量视为叶子字段。
//
// 语义约定：
//   - SourceScope 是提供该字段的配置所在层级：global / tenant / department / team；
//     只表示真实提供了最终值的层级，inherit 模式的记录或未包含该字段的 extend
//     记录不会被记作来源。
//   - Inherited 表示该字段来自比本次查询目标作用域更上层（父级）的配置；
//     目标作用域自身提供的字段为 false。
//   - Overridden 表示该字段覆盖了父级已有值；父级从未定义该字段时为 false。
//   - InheritancePath 是从 global 到提供该字段层级为止的作用域标签链，
//     标签格式与 ResolvedConfig.Source 一致（如 department:12）。
type ConfigFieldSource struct {
	Value           interface{} `json:"value"`
	SourceScope     string      `json:"sourceScope"`
	SourceConfigID  int         `json:"sourceConfigId"`
	SourceVersion   int         `json:"sourceVersion"`
	Inherited       bool        `json:"inherited"`
	Overridden      bool        `json:"overridden"`
	InheritancePath []string    `json:"inheritancePath"`
}

// ResolvedConfig represents a fully resolved configuration
type ResolvedConfig struct {
	Key         string                 `json:"key"`
	Value       map[string]interface{} `json:"value"`
	Source      string                 `json:"source"`
	InheritMode string                 `json:"inheritMode"`
	Version     int                    `json:"version"`
	// FieldSources 是字段级来源解释（键为字段路径）。仅在确实解析到配置时返回；
	// 既有字段全部保留，旧调用方无需改动。
	FieldSources map[string]ConfigFieldSource `json:"fieldSources,omitempty"`
}
