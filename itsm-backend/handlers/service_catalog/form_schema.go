package service_catalog

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// FormSchema 是服务目录申请表单的持久化配置（form_schema JSONB）。
//
// 兼容策略（schema 版本与历史数据）：
//   - version=1 为唯一受支持版本；空对象 / nil 表示旧目录未配置自定义表单，
//     既不校验也不改变现有通用合规字段的提交链路。
//   - 已提交服务请求只保存当时的 formData 快照，不随目录 formSchema 变更而改写；
//     管理员更新 schema 只影响之后的新申请。
//   - 自定义字段 key 不得与通用合规字段冲突，避免新旧字段互相覆盖。
const (
	FormSchemaVersion      = 1
	FormSchemaMaxFields    = 50
	FormSchemaMaxOptions   = 50
	FormSchemaMaxLengthCap = 4000
)

var formSchemaFieldKeyPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

var formSchemaFieldTypes = map[string]bool{
	"text": true, "number": true, "select": true, "date": true, "textarea": true,
}

// ReservedFormDataKeys 是通用合规与申请元数据占用的 formData 键；
// 目录自定义表单不得复用，否则会与 handler 的既有映射逻辑争用同一键。
var ReservedFormDataKeys = map[string]bool{
	"title": true, "reason": true, "quantity": true,
	"expectedAt": true, "expected_at": true,
	"costCenter": true, "cost_center": true,
	"dataClassification": true, "data_classification": true,
	"needsPublicIp": true, "needs_public_ip": true,
	"sourceIpWhitelist": true, "source_ip_whitelist": true,
	"complianceAck": true, "compliance_ack": true,
	"expireAt": true, "expire_at": true,
	"requesterName": true, "requester_name": true,
	"requesterEmail": true, "requester_email": true,
	// priority 是审批求值上下文的内置字段（QA-0499 / QA-0507）：申请表单内置
	// 「优先级」选择器，自定义表单复用同名 key 会让两个 Form.Item 注册同一个
	// 表单值 —— 目录自定义值覆盖用户选择的优先级，审批条件按错误优先级求值。
	"priority": true,
}

type FormField struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Type        string   `json:"type"`
	Required    bool     `json:"required,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Options     []string `json:"options,omitempty"`
	Min         *float64 `json:"min,omitempty"`
	Max         *float64 `json:"max,omitempty"`
	MaxLength   *int     `json:"maxLength,omitempty"`
}

type FormSchema struct {
	Version int         `json:"version"`
	Fields  []FormField `json:"fields"`
}

// ParseFormSchema 校验目录上保存的 schema 定义。
// 空/nil schema 返回 (nil, nil)，表示沿用旧目录行为；格式错误返回明确中文原因，
// 禁止静默忽略损坏的 schema。
func ParseFormSchema(raw map[string]interface{}) (*FormSchema, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	schema := &FormSchema{Version: FormSchemaVersion}
	if v, ok := raw["version"]; ok && v != nil {
		ver, err := toFloat64(v)
		if err != nil || ver != FormSchemaVersion || math.Trunc(ver) != ver {
			return nil, fmt.Errorf("不支持的表单 schema 版本，当前仅支持 version=%d", FormSchemaVersion)
		}
		schema.Version = int(ver)
	}
	rawFields, hasFields := raw["fields"]
	if !hasFields || rawFields == nil {
		return nil, fmt.Errorf("表单 schema 缺少 fields 定义")
	}
	fields, ok := rawFields.([]interface{})
	if !ok {
		return nil, fmt.Errorf("表单 schema 的 fields 必须是数组")
	}
	if len(fields) > FormSchemaMaxFields {
		return nil, fmt.Errorf("表单字段数量不能超过 %d 个", FormSchemaMaxFields)
	}
	seen := make(map[string]bool, len(fields))
	for i, item := range fields {
		m, ok := item.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("第 %d 个表单字段格式无效", i+1)
		}
		field, err := parseFormField(m)
		if err != nil {
			return nil, fmt.Errorf("第 %d 个表单字段：%w", i+1, err)
		}
		if seen[field.Key] {
			return nil, fmt.Errorf("表单字段 key 重复：%s", field.Key)
		}
		if ReservedFormDataKeys[field.Key] {
			return nil, fmt.Errorf("表单字段 key「%s」为通用合规字段保留，请改用其他名称", field.Key)
		}
		seen[field.Key] = true
		schema.Fields = append(schema.Fields, *field)
	}
	return schema, nil
}

func parseFormField(m map[string]interface{}) (*FormField, error) {
	key, _ := m["key"].(string)
	key = strings.TrimSpace(key)
	if !formSchemaFieldKeyPattern.MatchString(key) {
		return nil, fmt.Errorf("key 必须以字母开头，仅含字母/数字/下划线，最长 64 字符")
	}
	label, _ := m["label"].(string)
	label = strings.TrimSpace(label)
	if label == "" || utf8.RuneCountInString(label) > 100 {
		return nil, fmt.Errorf("label 不能为空且不超过 100 字符")
	}
	typ, _ := m["type"].(string)
	if !formSchemaFieldTypes[typ] {
		return nil, fmt.Errorf("type 必须是 text / number / select / date / textarea 之一")
	}
	f := &FormField{Key: key, Label: label, Type: typ}
	if v, ok := m["required"]; ok && v != nil {
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("required 必须是布尔值")
		}
		f.Required = b
	}
	if v, ok := m["placeholder"]; ok && v != nil {
		s, ok := v.(string)
		if !ok || utf8.RuneCountInString(s) > 200 {
			return nil, fmt.Errorf("placeholder 必须是字符串且不超过 200 字符")
		}
		f.Placeholder = s
	}
	if v, ok := m["options"]; ok && v != nil {
		arr, ok := v.([]interface{})
		if !ok || len(arr) == 0 || len(arr) > FormSchemaMaxOptions {
			return nil, fmt.Errorf("options 必须是 1 到 %d 项的数组", FormSchemaMaxOptions)
		}
		if typ != "select" {
			return nil, fmt.Errorf("只有 select 类型支持 options")
		}
		for _, o := range arr {
			s, ok := o.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("options 必须全部为非空字符串")
			}
			f.Options = append(f.Options, s)
		}
	} else if typ == "select" {
		return nil, fmt.Errorf("select 类型必须配置 options")
	}
	if typ == "number" {
		if v, ok := m["min"]; ok && v != nil {
			n, err := toFloat64(v)
			if err != nil {
				return nil, fmt.Errorf("min 必须是数字")
			}
			f.Min = &n
		}
		if v, ok := m["max"]; ok && v != nil {
			n, err := toFloat64(v)
			if err != nil {
				return nil, fmt.Errorf("max 必须是数字")
			}
			f.Max = &n
		}
		if f.Min != nil && f.Max != nil && *f.Min > *f.Max {
			return nil, fmt.Errorf("min 不能大于 max")
		}
	}
	if typ == "text" || typ == "textarea" {
		if v, ok := m["maxLength"]; ok && v != nil {
			n, err := toFloat64(v)
			if err != nil || n < 1 || n > FormSchemaMaxLengthCap || math.Trunc(n) != n {
				return nil, fmt.Errorf("maxLength 必须是 1 到 %d 的整数", FormSchemaMaxLengthCap)
			}
			i := int(n)
			f.MaxLength = &i
		}
	}
	return f, nil
}

// ValidateFormSubmission 按目录 schema 校验提交的 formData，返回可直接展示的中文错误清单。
// 仅校验 schema 声明的字段，其余通用合规字段继续由既有 handler 链路负责，保证旧目录兼容。
func ValidateFormSubmission(schema *FormSchema, formData map[string]interface{}) []string {
	if schema == nil || len(schema.Fields) == 0 {
		return nil
	}
	var errs []string
	for _, f := range schema.Fields {
		val, exists := formData[f.Key]
		if !exists || val == nil || isBlankValue(val) {
			if f.Required {
				errs = append(errs, fmt.Sprintf("「%s」为必填项", f.Label))
			}
			continue
		}
		switch f.Type {
		case "text", "textarea":
			s, ok := val.(string)
			if !ok {
				errs = append(errs, fmt.Sprintf("「%s」必须是文本", f.Label))
				continue
			}
			if f.MaxLength != nil && utf8.RuneCountInString(strings.TrimSpace(s)) > *f.MaxLength {
				errs = append(errs, fmt.Sprintf("「%s」长度不能超过 %d 字符", f.Label, *f.MaxLength))
			}
		case "number":
			n, err := toFloat64(val)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
				errs = append(errs, fmt.Sprintf("「%s」必须是数字", f.Label))
				continue
			}
			if f.Min != nil && n < *f.Min {
				errs = append(errs, fmt.Sprintf("「%s」不能小于 %v", f.Label, *f.Min))
			}
			if f.Max != nil && n > *f.Max {
				errs = append(errs, fmt.Sprintf("「%s」不能大于 %v", f.Label, *f.Max))
			}
		case "select":
			s, ok := val.(string)
			if !ok {
				errs = append(errs, fmt.Sprintf("「%s」必须是选项值", f.Label))
				continue
			}
			matched := false
			for _, opt := range f.Options {
				if s == opt {
					matched = true
					break
				}
			}
			if !matched {
				errs = append(errs, fmt.Sprintf("「%s」不在允许选项中", f.Label))
			}
		case "date":
			s, ok := val.(string)
			if !ok || !isValidFormDate(strings.TrimSpace(s)) {
				errs = append(errs, fmt.Sprintf("「%s」必须是有效的日期（YYYY-MM-DD 或 ISO 8601）", f.Label))
			}
		}
	}
	return errs
}

func isBlankValue(v interface{}) bool {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case []interface{}:
		return len(x) == 0
	case map[string]interface{}:
		return len(x) == 0
	default:
		return false
	}
}

func toFloat64(v interface{}) (float64, error) {
	switch x := v.(type) {
	case float64:
		return x, nil
	case float32:
		return float64(x), nil
	case int:
		return float64(x), nil
	case int64:
		return float64(x), nil
	case json.Number:
		return x.Float64()
	case string:
		return 0, fmt.Errorf("not a number")
	default:
		return 0, fmt.Errorf("not a number")
	}
}

func isValidFormDate(s string) bool {
	layouts := []string{
		time.RFC3339,
		"2006-01-02",
		"2006-01-02T15:04",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}
