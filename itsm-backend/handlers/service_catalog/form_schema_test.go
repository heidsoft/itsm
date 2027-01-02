package service_catalog

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseFormSchema_LegacyAndVersion(t *testing.T) {
	schema, err := ParseFormSchema(nil)
	require.NoError(t, err)
	assert.Nil(t, schema)

	schema, err = ParseFormSchema(map[string]interface{}{})
	require.NoError(t, err)
	assert.Nil(t, schema)

	_, err = ParseFormSchema(map[string]interface{}{"version": 2.0, "fields": []interface{}{}})
	require.ErrorContains(t, err, "不支持的表单 schema 版本")

	_, err = ParseFormSchema(map[string]interface{}{"fields": "not-an-array"})
	require.ErrorContains(t, err, "fields 必须是数组")
}

func TestParseFormSchema_FieldTypesAndConstraints(t *testing.T) {
	raw := map[string]interface{}{
		"version": 1.0,
		"fields": []interface{}{
			map[string]interface{}{"key": "vpnAccount", "label": "VPN 账号", "type": "text", "required": true, "maxLength": 50.0},
			map[string]interface{}{
				"key": "accessScope", "label": "访问网段", "type": "select", "required": true,
				"options": []interface{}{"研发网", "测试网"},
			},
			map[string]interface{}{"key": "durationDays", "label": "申请时长（天）", "type": "number", "min": 1.0, "max": 90.0},
			map[string]interface{}{"key": "effectiveDate", "label": "生效日期", "type": "date"},
			map[string]interface{}{"key": "reasonDetail", "label": "访问用途说明", "type": "textarea", "maxLength": 500.0},
		},
	}
	schema, err := ParseFormSchema(raw)
	require.NoError(t, err)
	require.NotNil(t, schema)
	assert.Equal(t, FormSchemaVersion, schema.Version)
	require.Len(t, schema.Fields, 5)
	assert.Equal(t, "vpnAccount", schema.Fields[0].Key)
	assert.True(t, schema.Fields[0].Required)
	assert.Equal(t, 50, *schema.Fields[0].MaxLength)
	assert.Equal(t, []string{"研发网", "测试网"}, schema.Fields[1].Options)
	assert.Equal(t, 1.0, *schema.Fields[2].Min)
	assert.Equal(t, 90.0, *schema.Fields[2].Max)
}

func TestParseFormSchema_RejectsReservedKeysAndInvalidDefinitions(t *testing.T) {
	cases := []struct {
		name string
		raw  map[string]interface{}
		want string
	}{
		{
			name: "reserved compliance key",
			raw: map[string]interface{}{"fields": []interface{}{
				map[string]interface{}{"key": "title", "label": "标题", "type": "text"},
			}},
			want: "通用合规字段保留",
		},
		{
			// priority 是审批求值上下文的内置字段（QA-0499 / QA-0507）：
			// 服务请求申请表单内置「优先级」选择器，自定义表单若复用同名 key，
			// 两个 Ant Design Form.Item 会注册同一个表单值 —— 目录自定义值会
			// 覆盖用户选择的优先级，导致审批条件按错误优先级求值。
			name: "reserved priority key",
			raw: map[string]interface{}{"fields": []interface{}{
				map[string]interface{}{"key": "priority", "label": "紧急程度", "type": "text"},
			}},
			want: "通用合规字段保留",
		},
		{
			name: "duplicate key",
			raw: map[string]interface{}{"fields": []interface{}{
				map[string]interface{}{"key": "fieldA", "label": "A", "type": "text"},
				map[string]interface{}{"key": "fieldA", "label": "B", "type": "text"},
			}},
			want: "重复",
		},
		{
			name: "select without options",
			raw: map[string]interface{}{"fields": []interface{}{
				map[string]interface{}{"key": "scope", "label": "网段", "type": "select"},
			}},
			want: "select 类型必须配置 options",
		},
		{
			name: "min greater than max",
			raw: map[string]interface{}{"fields": []interface{}{
				map[string]interface{}{"key": "days", "label": "天数", "type": "number", "min": 10.0, "max": 1.0},
			}},
			want: "min 不能大于 max",
		},
		{
			name: "unknown type",
			raw: map[string]interface{}{"fields": []interface{}{
				map[string]interface{}{"key": "arbitrary", "label": "任意", "type": "script"},
			}},
			want: "type 必须是",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseFormSchema(tc.raw)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestValidateFormSubmission_AllTypesAndCompatibility(t *testing.T) {
	assert.Empty(t, ValidateFormSubmission(nil, map[string]interface{}{}), "旧目录无 schema 时不拦截任何通用字段")

	schema, err := ParseFormSchema(map[string]interface{}{
		"version": 1.0,
		"fields": []interface{}{
			map[string]interface{}{"key": "vpnAccount", "label": "VPN 账号", "type": "text", "required": true, "maxLength": 8.0},
			map[string]interface{}{
				"key": "accessScope", "label": "访问网段", "type": "select", "required": true,
				"options": []interface{}{"研发网", "测试网"},
			},
			map[string]interface{}{"key": "durationDays", "label": "申请时长（天）", "type": "number", "min": 1.0, "max": 90.0},
			map[string]interface{}{"key": "effectiveDate", "label": "生效日期", "type": "date"},
			map[string]interface{}{"key": "reasonDetail", "label": "访问用途说明", "type": "textarea", "maxLength": 20.0},
		},
	})
	require.NoError(t, err)

	valid := map[string]interface{}{
		"vpnAccount":    "zhangsan",
		"accessScope":   "研发网",
		"durationDays":  30.0,
		"effectiveDate": "2026-12-30",
		"reasonDetail":  "远程研发访问",
		"title":         "通用标题",
		"reason":        "通用理由",
	}
	assert.Empty(t, ValidateFormSubmission(schema, valid), "合法自定义字段与通用合规字段共存")

	errs := ValidateFormSubmission(schema, map[string]interface{}{
		"vpnAccount":    "way_too_long_account",
		"accessScope":   "未授权网段",
		"durationDays":  999.0,
		"effectiveDate": "not-a-date",
		"reasonDetail":  "这是一段明显超过二十个字符限制的访问用途说明文本",
	})
	assert.Len(t, errs, 5)
	assert.Contains(t, errs[0], "长度不能超过")
	assert.Contains(t, errs[1], "不在允许选项中")
	assert.Contains(t, errs[2], "不能大于")

	missing := ValidateFormSubmission(schema, map[string]interface{}{})
	assert.Len(t, missing, 2, "仅 schema 声明的必填项拦截，通用字段由既有 handler 校验")
	assert.Contains(t, missing[0], "为必填项")
}
