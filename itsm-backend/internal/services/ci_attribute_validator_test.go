package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "github.com/lib/pq"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// createTestAttrDefinition 创建属性定义测试夹具
func createTestAttrDefinition(
	ctx context.Context, client *ent.Client, tenantID, ciTypeID int,
	name, displayName, attrType string,
	required, unique bool, defaultValue, validationRules string,
) (*ent.CIAttributeDefinition, error) {
	create := client.CIAttributeDefinition.Create().
		SetName(name).
		SetDisplayName(displayName).
		SetType(attrType).
		SetRequired(required).
		SetUnique(unique).
		SetCiTypeID(ciTypeID).
		SetTenantID(tenantID)
	if defaultValue != "" {
		create.SetDefaultValue(defaultValue)
	}
	if validationRules != "" {
		create.SetValidationRules(validationRules)
	}
	return create.Save(ctx)
}

func TestNormalizeAttributesTableDriven(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:attr_validator_table?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()

	tenant, err := createCMDBTestTenant(ctx, client, "Attr Tenant", "attr-tenant", "attr.example.com")
	if err != nil {
		t.Fatal(err)
	}
	ciType, err := createTestCIType(ctx, client, tenant.ID, "服务器")
	if err != nil {
		t.Fatal(err)
	}

	// owner：必填字符串；cpu_cores：整数 + 数值范围；env：枚举；tier：带默认值
	if _, err := createTestAttrDefinition(ctx, client, tenant.ID, ciType.ID,
		"owner", "负责人", "string", true, false, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := createTestAttrDefinition(ctx, client, tenant.ID, ciType.ID,
		"cpu_cores", "CPU核数", "integer", false, false, "", `{"min":1,"max":128}`); err != nil {
		t.Fatal(err)
	}
	if _, err := createTestAttrDefinition(ctx, client, tenant.ID, ciType.ID,
		"env", "环境", "string", false, false, "", `{"enum_values":["prod","staging"]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := createTestAttrDefinition(ctx, client, tenant.ID, ciType.ID,
		"tier", "层级", "string", false, false, "standard", ""); err != nil {
		t.Fatal(err)
	}

	validator := NewCIAttributeValidator(client)

	tests := []struct {
		name       string
		attributes map[string]interface{}
		wantErr    string
		check      func(t *testing.T, got map[string]interface{})
	}{
		{
			name:       "必填属性缺失",
			attributes: map[string]interface{}{},
			wantErr:    "必填",
		},
		{
			name:       "必填属性为空白字符串",
			attributes: map[string]interface{}{"owner": "   "},
			wantErr:    "必填",
		},
		{
			name:       "整数字符串强转为整数",
			attributes: map[string]interface{}{"owner": "张三", "cpu_cores": "8"},
			check: func(t *testing.T, got map[string]interface{}) {
				if got["cpu_cores"] != 8 {
					t.Fatalf("cpu_cores = %#v, want int 8", got["cpu_cores"])
				}
			},
		},
		{
			name:       "整数类型非法",
			attributes: map[string]interface{}{"owner": "张三", "cpu_cores": "abc"},
			wantErr:    "需要整数",
		},
		{
			name:       "数值超出范围",
			attributes: map[string]interface{}{"owner": "张三", "cpu_cores": 999},
			wantErr:    "不能大于",
		},
		{
			name:       "枚举值合法",
			attributes: map[string]interface{}{"owner": "张三", "env": "prod"},
		},
		{
			name:       "枚举值非法",
			attributes: map[string]interface{}{"owner": "张三", "env": "dev"},
			wantErr:    "不在允许范围内",
		},
		{
			name:       "默认值自动填充",
			attributes: map[string]interface{}{"owner": "张三"},
			check: func(t *testing.T, got map[string]interface{}) {
				if got["tier"] != "standard" {
					t.Fatalf("tier = %#v, want standard", got["tier"])
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := validator.NormalizeAttributes(ctx, tenant.ID, ciType.ID, tt.attributes, 0)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want contains %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tt.check != nil {
				tt.check(t, got)
			}
		})
	}
}

func TestNormalizeAttributesUnique(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:attr_validator_unique?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()

	tenant, err := createCMDBTestTenant(ctx, client, "Unique Tenant", "unique-tenant", "unique.example.com")
	if err != nil {
		t.Fatal(err)
	}
	ciType, err := createTestCIType(ctx, client, tenant.ID, "服务器")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := createTestAttrDefinition(ctx, client, tenant.ID, ciType.ID,
		"serial", "序列号", "string", false, true, "", ""); err != nil {
		t.Fatal(err)
	}

	existing, err := client.ConfigurationItem.Create().
		SetName("已有CI").SetCiType(ciType.Name).SetCiTypeID(ciType.ID).
		SetStatus("active").SetTenantID(tenant.ID).
		SetAttributes(map[string]interface{}{"serial": "SN-001"}).
		Save(ctx)
	if err != nil {
		t.Fatal(err)
	}

	validator := NewCIAttributeValidator(client)

	// 创建场景：与已有 CI 属性值冲突
	if _, err := validator.NormalizeAttributes(ctx, tenant.ID, ciType.ID,
		map[string]interface{}{"serial": "SN-001"}, 0); err == nil || !strings.Contains(err.Error(), "唯一") {
		t.Fatalf("err = %v, want unique violation", err)
	}
	// 更新场景：排除自身后不冲突
	if _, err := validator.NormalizeAttributes(ctx, tenant.ID, ciType.ID,
		map[string]interface{}{"serial": "SN-001"}, existing.ID); err != nil {
		t.Fatalf("self-exclusion failed: %v", err)
	}
	// 不同值不冲突
	if _, err := validator.NormalizeAttributes(ctx, tenant.ID, ciType.ID,
		map[string]interface{}{"serial": "SN-002"}, 0); err != nil {
		t.Fatalf("distinct value rejected: %v", err)
	}
}

func TestNormalizeAttributesInheritance(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:attr_validator_inherit?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()

	tenant, err := createCMDBTestTenant(ctx, client, "Inherit Tenant", "inherit-tenant", "inherit.example.com")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := createTestCIType(ctx, client, tenant.ID, "计算资源")
	if err != nil {
		t.Fatal(err)
	}
	child, err := client.CIType.Create().
		SetName("物理服务器").SetTenantID(tenant.ID).SetParentTypeID(parent.ID).
		Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 必填定义挂在父类型上，子类型应继承
	if _, err := createTestAttrDefinition(ctx, client, tenant.ID, parent.ID,
		"owner", "负责人", "string", true, false, "", ""); err != nil {
		t.Fatal(err)
	}

	validator := NewCIAttributeValidator(client)

	if _, err := validator.NormalizeAttributes(ctx, tenant.ID, child.ID,
		map[string]interface{}{}, 0); err == nil || !strings.Contains(err.Error(), "必填") {
		t.Fatalf("err = %v, want inherited required violation", err)
	}
	if _, err := validator.NormalizeAttributes(ctx, tenant.ID, child.ID,
		map[string]interface{}{"owner": "张三"}, 0); err != nil {
		t.Fatalf("inherited attribute rejected: %v", err)
	}
}

// TestRequiredAttributesSharesNormalizeSemantics 钉住「必填项事实来源只有一份」：
// RequiredAttributes 必须走与 NormalizeAttributes 相同的继承链合并（子覆盖父、租户覆盖全局），
// 否则待补全队列会告诉运营「缺 A」，CreateCI 却按另一套规则打回。
func TestRequiredAttributesSharesNormalizeSemantics(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:attr_validator_required?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()

	// 全局定义租户是 1；测试租户必须避开 1，否则「租户覆盖全局」同名合并无从验证
	if _, err := client.Tenant.Create().SetName("Global").SetCode("global").
		SetDomain("global.example.com").SetStatus("active").Save(ctx); err != nil {
		t.Fatal(err)
	}
	tenant, err := createCMDBTestTenant(ctx, client, "Req Tenant", "req-tenant", "req.example.com")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := createTestCIType(ctx, client, tenant.ID, "req-parent")
	if err != nil {
		t.Fatal(err)
	}
	child, err := client.CIType.Create().
		SetName("req-child").SetTenantID(tenant.ID).SetParentTypeID(parent.ID).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// 父层：全局 owner（非必填）先入表，租户同名 owner（必填）覆盖——与 NormalizeAttributes 同口径
	if _, err := createTestAttrDefinition(ctx, client, globalAttributeDefinitionTenantID, parent.ID,
		"owner", "全局负责人", "string", false, false, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := createTestAttrDefinition(ctx, client, tenant.ID, parent.ID,
		"owner", "租户负责人", "string", true, false, "", ""); err != nil {
		t.Fatal(err)
	}
	// 父层必填、displayOrder 更大，排后面
	if _, err := createTestAttrDefinition(ctx, client, tenant.ID, parent.ID,
		"responsible", "负责人", "string", true, false, "", ""); err != nil {
		t.Fatal(err)
	}
	// 子层：枚举必填带可选值；非必填 note 不应出现；带默认值的 region 必填但可自动满足
	envDef, err := createTestAttrDefinition(ctx, client, tenant.ID, child.ID,
		"env", "环境", "enum", true, false, "", `{"enum_values":["prod","dev"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := envDef.Update().SetDisplayOrder(1).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := createTestAttrDefinition(ctx, client, tenant.ID, child.ID,
		"note", "备注", "string", false, false, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := createTestAttrDefinition(ctx, client, tenant.ID, child.ID,
		"region", "地域", "string", true, false, "cn-hangzhou", ""); err != nil {
		t.Fatal(err)
	}

	validator := NewCIAttributeValidator(client)
	got, err := validator.RequiredAttributes(ctx, tenant.ID, child.ID)
	if err != nil {
		t.Fatal(err)
	}

	names := make([]string, 0, len(got))
	for _, req := range got {
		names = append(names, req.Name)
	}
	// 排序按 displayOrder 再按 name：owner/responsible/region 均为 0（name 升序），env 为 1 排最后
	want := []string{"owner", "region", "responsible", "env"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("required names = %v, want %v", names, want)
	}
	byName := map[string]CIAttributeRequirement{}
	for _, req := range got {
		byName[req.Name] = req
	}
	if byName["owner"].DisplayName != "租户负责人" {
		t.Fatalf("owner 覆盖语义漂移: %+v", byName["owner"])
	}
	if byName["region"].DefaultValue != "cn-hangzhou" {
		t.Fatalf("region 默认值未透传: %+v", byName["region"])
	}
	if strings.Join(byName["env"].EnumValues, ",") != "prod,dev" {
		t.Fatalf("env 枚举可选值未解析: %+v", byName["env"].EnumValues)
	}

	// 与 CreateCI 行为对齐：按队列补全（缺省项填值、带默认值的留空）应能通过校验
	supplied := map[string]interface{}{"owner": "张三", "responsible": "李四", "env": "prod"}
	if _, err := validator.NormalizeAttributes(ctx, tenant.ID, child.ID, supplied, 0); err != nil {
		t.Fatalf("按 RequiredAttributes 补全后 NormalizeAttributes 仍打回: %v", err)
	}
}

// TestCreateCIRejectsInvalidAttributes 校验接入线上路径：CreateCI 前置属性校验
func TestCreateCIRejectsInvalidAttributes(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:attr_validator_createci?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenant, err := createCMDBTestTenant(ctx, client, "CreateCI Tenant", "createci-tenant", "createci.example.com")
	if err != nil {
		t.Fatal(err)
	}
	ciType, err := createTestCIType(ctx, client, tenant.ID, "服务器")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := createTestAttrDefinition(ctx, client, tenant.ID, ciType.ID,
		"owner", "负责人", "string", true, false, "", ""); err != nil {
		t.Fatal(err)
	}

	historySvc := NewCIHistoryService(client, logger)
	tagSvc := NewCITagService(client, logger)
	svc := NewConfigurationItemService(client, logger, historySvc, tagSvc)

	// 缺失必填属性应被拒绝
	_, err = svc.CreateCI(ctx, &dto.CreateCIRequest{
		Name:     "web-01",
		CITypeID: ciType.ID,
		Status:   "active",
	}, tenant.ID)
	if err == nil || !strings.Contains(err.Error(), "必填") {
		t.Fatalf("err = %v, want required attribute violation", err)
	}

	// 合法属性创建成功且属性完成归一化
	resp, err := svc.CreateCI(ctx, &dto.CreateCIRequest{
		Name:       "web-01",
		CITypeID:   ciType.ID,
		Status:     "active",
		Attributes: map[string]interface{}{"owner": "张三"},
	}, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Attributes["owner"] != "张三" {
		t.Fatalf("owner = %#v, want 张三", resp.Attributes["owner"])
	}
}

func TestAttributeAuditEnumAndBlankRegression(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:attr_audit?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	tenant, err := createCMDBTestTenant(ctx, client, "Audit", "audit", "audit.example.com")
	if err != nil {
		t.Fatal(err)
	}
	typ, err := createTestCIType(ctx, client, tenant.ID, "audit")
	if err != nil {
		t.Fatal(err)
	}
	def, err := createTestAttrDefinition(ctx, client, tenant.ID, typ.ID, "env", "环境", "enum", true, false, "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.CIAttributeDefinition.UpdateOneID(def.ID).SetEnumValues([]string{"prod"}).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	validator := NewCIAttributeValidator(client)
	if _, err := validator.NormalizeAttributes(ctx, tenant.ID, typ.ID, map[string]interface{}{"env": "invalid"}, 0); err == nil {
		t.Error("enumValues-only definition must reject invalid value")
	}
	if _, err := validator.NormalizeAttributes(ctx, tenant.ID, typ.ID, map[string]interface{}{"env": "prod"}, 0); err != nil {
		t.Fatal(err)
	}
	// Historical conflict: canonical EnumValues wins over legacy rules.
	_, err = client.CIAttributeDefinition.UpdateOneID(def.ID).SetValidationRules(`{"enum_values":["legacy"]}`).Save(ctx)
	if err != nil {
		t.Error(err)
	}
	if _, err := validator.NormalizeAttributes(ctx, tenant.ID, typ.ID, map[string]interface{}{"env": "prod"}, 0); err != nil {
		t.Error(err)
	}
	for _, kind := range []string{"json", "list", "map"} {
		_, err = client.CIAttributeDefinition.UpdateOneID(def.ID).SetType(kind).SetEnumValues([]string{}).SetValidationRules("").Save(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range []interface{}{nil, "", " ", []interface{}{}, map[string]interface{}{}, []string{}} {
			if _, err := validator.NormalizeAttributes(ctx, tenant.ID, typ.ID, map[string]interface{}{"env": value}, 0); err == nil {
				t.Errorf("%s: empty %T must be missing", kind, value)
			}
		}
	}
}

func TestAttributeDefinitionAuditRuleStructure(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:attr_rule_audit?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	tenant, err := createCMDBTestTenant(ctx, client, "Rules", "rules", "rules.example.com")
	if err != nil {
		t.Fatal(err)
	}
	typ, err := createTestCIType(ctx, client, tenant.ID, "rules")
	if err != nil {
		t.Fatal(err)
	}
	svc := NewCIAttributeDefinitionService(client, zaptest.NewLogger(t).Sugar())
	for i, raw := range []string{`null`, `[]`, `{"pattern":1}`, `{"enum_values":"prod"}`, `{"min_length":-1}`, `{"min":5,"max":1}`, `{"enum_values":["dev"]}`} {
		_, err := svc.CreateCIAttributeDefinition(ctx, &dto.CreateCIAttributeDefinitionRequest{Name: fmt.Sprintf("bad%d", i), DisplayName: "bad", CiTypeID: typ.ID, Type: "enum", EnumValues: []string{"prod"}, ValidationRules: raw}, tenant.ID)
		if err == nil {
			t.Errorf("accepted malformed/conflicting rules %s", raw)
		}
	}
	valid, err := svc.CreateCIAttributeDefinition(ctx, &dto.CreateCIAttributeDefinitionRequest{Name: "valid", DisplayName: "valid", CiTypeID: typ.ID, Type: "enum", ValidationRules: `{"enum_values":["prod"]}`}, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	bad := `{"pattern":1}`
	if _, err := svc.UpdateCIAttributeDefinition(ctx, valid.ID, tenant.ID, &dto.UpdateCIAttributeDefinitionRequest{ValidationRules: &bad}); err == nil {
		t.Error("update accepted malformed rules")
	}
	if _, err := normalizeAttributeValue(&ent.CIAttributeDefinition{Type: "string", ValidationRules: `{"pattern":"a.*"}`}, "prefix a.* suffix"); err != nil {
		t.Fatal("pattern must keep literal substring semantics", err)
	}
}

// readCITypeSchemaFields 读取 CI 类型当前落库的 attribute_schema 字段数组（前端类型页/建项表单消费面）。
func readCITypeSchemaFields(t *testing.T, client *ent.Client, ciTypeID int) []map[string]interface{} {
	t.Helper()
	ct, err := client.CIType.Get(context.Background(), ciTypeID)
	if err != nil {
		t.Fatalf("get ci type %d: %v", ciTypeID, err)
	}
	if strings.TrimSpace(ct.AttributeSchema) == "" {
		return nil
	}
	var parsed struct {
		Fields []map[string]interface{} `json:"fields"`
	}
	if err := json.Unmarshal([]byte(ct.AttributeSchema), &parsed); err != nil {
		t.Fatalf("attribute_schema 不是合法 JSON: %q (%v)", ct.AttributeSchema, err)
	}
	return parsed.Fields
}

func schemaFieldByKey(fields []map[string]interface{}, key string) map[string]interface{} {
	for _, field := range fields {
		if field["key"] == key {
			return field
		}
	}
	return nil
}

// TestAttributeDefinitionWritesProjectIntoCITypeSchema 覆盖 QA-0414：
// 经 /api/v1/cmdb/attributes（CIAttributeDefinitionService）维护的属性定义是 CI 校验的唯一事实源，
// 创建/更新/停用/删除后必须同事务投影回 ci_types.attribute_schema，
// 否则 CI 类型页「属性模板」列仍显示「未配置」、建项表单也不渲染这些字段。
func TestAttributeDefinitionWritesProjectIntoCITypeSchema(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:attr_schema_projection?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	tenant, err := createCMDBTestTenant(ctx, client, "投影租户", "attr-projection", "projection.example.com")
	if err != nil {
		t.Fatal(err)
	}
	typ, err := createTestCIType(ctx, client, tenant.ID, "qa_svc")
	if err != nil {
		t.Fatal(err)
	}
	svc := NewCIAttributeDefinitionService(client, zaptest.NewLogger(t).Sugar())

	create := func(req *dto.CreateCIAttributeDefinitionRequest) *dto.CIAttributeDefinitionResponse {
		t.Helper()
		req.CiTypeID = typ.ID
		res, err := svc.CreateCIAttributeDefinition(ctx, req, tenant.ID)
		if err != nil {
			t.Fatalf("create definition %s: %v", req.Name, err)
		}
		return res
	}
	create(&dto.CreateCIAttributeDefinitionRequest{
		Name: "tier", DisplayName: "服务层级", Type: "string", Required: true,
		ValidationRules: `{"min_length":3,"max_length":12}`, DisplayOrder: 1,
	})
	create(&dto.CreateCIAttributeDefinitionRequest{
		Name: "port", DisplayName: "服务端口", Type: "integer", Required: true,
		ValidationRules: `{"min":1,"max":65535}`, DisplayOrder: 2,
	})
	create(&dto.CreateCIAttributeDefinitionRequest{
		Name: "env", DisplayName: "环境", Type: "enum", Required: false,
		EnumValues: []string{"prod", "staging"}, DisplayOrder: 3,
	})

	fields := readCITypeSchemaFields(t, client, typ.ID)
	if len(fields) != 3 {
		t.Fatalf("attribute_schema fields = %d (%v), want 3 projected from definitions", len(fields), fields)
	}
	if fields[0]["key"] != "tier" || fields[0]["type"] != "string" || fields[0]["label"] != "服务层级" || fields[0]["required"] != true {
		t.Fatalf("tier projection mismatch: %#v", fields[0])
	}
	if fields[1]["key"] != "port" || fields[1]["type"] != "number" || fields[1]["required"] != true {
		t.Fatalf("integer definition must project to number: %#v", fields[1])
	}
	envField := schemaFieldByKey(fields, "env")
	if envField == nil || envField["type"] != "select" {
		t.Fatalf("enum definition must project to select: %#v", envField)
	}
	options, ok := envField["options"].([]interface{})
	if !ok || len(options) != 2 || options[0] != "prod" || options[1] != "staging" {
		t.Fatalf("enum options mismatch: %#v", envField["options"])
	}

	// 更新：必填/显示名/提示/枚举选项都要重新投影
	required := false
	displayName := "服务等级"
	placeholder := "如 L1"
	// 通过列表接口拿到定义 ID（保持与生产同路径）
	defs, err := svc.ListCIAttributeDefinitionsByCITypeID(ctx, typ.ID, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]int{}
	for _, d := range defs {
		ids[d.Name] = d.ID
	}
	if _, err := svc.UpdateCIAttributeDefinition(ctx, ids["tier"], tenant.ID, &dto.UpdateCIAttributeDefinitionRequest{
		Required: &required, DisplayName: &displayName, Placeholder: &placeholder,
	}); err != nil {
		t.Fatal(err)
	}
	newEnums := []string{"prod", "staging", "dev"}
	if _, err := svc.UpdateCIAttributeDefinition(ctx, ids["env"], tenant.ID, &dto.UpdateCIAttributeDefinitionRequest{EnumValues: &newEnums}); err != nil {
		t.Fatal(err)
	}
	fields = readCITypeSchemaFields(t, client, typ.ID)
	tierField := schemaFieldByKey(fields, "tier")
	if tierField == nil || tierField["required"] != false || tierField["label"] != "服务等级" || tierField["placeholder"] != "如 L1" {
		t.Fatalf("updated definition not reprojected: %#v", tierField)
	}
	envField = schemaFieldByKey(fields, "env")
	options, _ = envField["options"].([]interface{})
	if len(options) != 3 || options[2] != "dev" {
		t.Fatalf("updated enum options not reprojected: %#v", envField["options"])
	}

	// 停用：字段从模板投影中移除（校验侧同样只看 active 定义）
	inactive := false
	if _, err := svc.UpdateCIAttributeDefinition(ctx, ids["port"], tenant.ID, &dto.UpdateCIAttributeDefinitionRequest{IsActive: &inactive}); err != nil {
		t.Fatal(err)
	}
	fields = readCITypeSchemaFields(t, client, typ.ID)
	if len(fields) != 2 || schemaFieldByKey(fields, "port") != nil {
		t.Fatalf("inactive definition still projected: %#v", fields)
	}

	// 删除：字段移除；删到最后一个后模板回到空（类型页显示「未配置」）
	if err := svc.DeleteCIAttributeDefinition(ctx, ids["env"], tenant.ID); err != nil {
		t.Fatal(err)
	}
	fields = readCITypeSchemaFields(t, client, typ.ID)
	if len(fields) != 1 || schemaFieldByKey(fields, "tier") == nil {
		t.Fatalf("deleted definition still projected: %#v", fields)
	}
	if err := svc.DeleteCIAttributeDefinition(ctx, ids["tier"], tenant.ID); err != nil {
		t.Fatal(err)
	}
	if fields = readCITypeSchemaFields(t, client, typ.ID); len(fields) != 0 {
		t.Fatalf("schema must be cleared after last definition removed: %#v", fields)
	}
}

// TestAttributeDefinitionProjectionKeepsSchemaOnlyFields 守护投影不是「整段覆盖」：
// 类型页/种子模板里手工维护、且没有同名属性定义的字段必须保留；同名时以属性定义为准，避免重复字段。
func TestAttributeDefinitionProjectionKeepsSchemaOnlyFields(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:attr_schema_preserve?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	tenant, err := createCMDBTestTenant(ctx, client, "保留租户", "attr-preserve", "preserve.example.com")
	if err != nil {
		t.Fatal(err)
	}
	typ, err := createTestCIType(ctx, client, tenant.ID, "business_service")
	if err != nil {
		t.Fatal(err)
	}
	existing := `{"fields":[{"key":"service_owner","label":"服务负责人","type":"string","required":true},{"key":"tier","label":"旧标签","type":"string","required":false}]}`
	if _, err := client.CIType.UpdateOneID(typ.ID).SetAttributeSchema(existing).Save(ctx); err != nil {
		t.Fatal(err)
	}
	svc := NewCIAttributeDefinitionService(client, zaptest.NewLogger(t).Sugar())
	created, err := svc.CreateCIAttributeDefinition(ctx, &dto.CreateCIAttributeDefinitionRequest{
		Name: "tier", DisplayName: "服务等级", Type: "enum", Required: true,
		EnumValues: []string{"L1", "L2"}, CiTypeID: typ.ID,
	}, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}

	fields := readCITypeSchemaFields(t, client, typ.ID)
	if len(fields) != 2 {
		t.Fatalf("schema fields = %d (%#v), want preserved service_owner + projected tier", len(fields), fields)
	}
	legacy := schemaFieldByKey(fields, "service_owner")
	if legacy == nil || legacy["label"] != "服务负责人" || legacy["type"] != "string" {
		t.Fatalf("schema-only field lost or rewritten: %#v", legacy)
	}
	tier := schemaFieldByKey(fields, "tier")
	if tier == nil || tier["label"] != "服务等级" || tier["type"] != "select" || tier["required"] != true {
		t.Fatalf("same-key schema field must follow the definition: %#v", tier)
	}

	// 删除定义后只移除它投影的字段，手工字段仍在
	if err := svc.DeleteCIAttributeDefinition(ctx, created.ID, tenant.ID); err != nil {
		t.Fatal(err)
	}
	fields = readCITypeSchemaFields(t, client, typ.ID)
	if len(fields) != 1 || schemaFieldByKey(fields, "service_owner") == nil {
		t.Fatalf("schema-only field must survive definition deletion: %#v", fields)
	}
}

// Run against a dedicated empty PostgreSQL database named itsm_qa414_pg.
func TestAttributeProjectionPostgres(t *testing.T) {
	dsn := os.Getenv("ITSM_QA414_DSN")
	if dsn == "" {
		t.Skip("set ITSM_QA414_DSN for the PostgreSQL projection gate")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var name, level string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database(), current_setting('transaction_isolation')").Scan(&name, &level))
	require.Equal(t, "itsm_qa414_pg", name)
	require.Equal(t, "read committed", level)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer client.Close()
	require.NoError(t, client.Schema.Create(ctx))
	suffix := fmt.Sprintf("qa%d", time.Now().UnixNano())
	tenant, err := createCMDBTestTenant(ctx, client, suffix, suffix, suffix+".example.org")
	require.NoError(t, err)
	other, err := createCMDBTestTenant(ctx, client, suffix+"b", suffix+"b", suffix+"b.example.org")
	require.NoError(t, err)
	typ, err := createTestCIType(ctx, client, tenant.ID, suffix)
	require.NoError(t, err)
	require.NoError(t, client.CIType.UpdateOne(typ).SetAttributeSchema(`{"fields":[{"key":"manual"},{"key":"seed"}]}`).Exec(ctx))
	svc := NewCIAttributeDefinitionService(client, zaptest.NewLogger(t).Sugar())
	create := func(key string, tid int) (*dto.CIAttributeDefinitionResponse, error) {
		return svc.CreateCIAttributeDefinition(ctx, &dto.CreateCIAttributeDefinitionRequest{CiTypeID: typ.ID, Name: key, DisplayName: key, Type: "string"}, tid)
	}
	fields := func() []map[string]interface{} { return readCITypeSchemaFields(t, client, typ.ID) }
	keys := func(want ...string) {
		t.Helper()
		var got []string
		for _, f := range fields() {
			got = append(got, f["key"].(string))
		}
		assert.Equal(t, append([]string{"manual", "seed"}, want...), got)
	}
	// Hold the parent row without blocking FK key-share checks. Release only
	// after observing each writer queued on a lock, in the requested order.
	race := func(first, second func() error) {
		t.Helper()
		gate, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer gate.Rollback()
		var id int
		require.NoError(t, gate.QueryRowContext(ctx, "SELECT id FROM ci_types WHERE id=$1 AND tenant_id=$2 FOR NO KEY UPDATE", typ.ID, tenant.ID).Scan(&id))
		done := make(chan error, 2)
		for i, write := range []func() error{first, second} {
			go func() { done <- write() }()
			require.Eventually(t, func() bool {
				var n int
				err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%ci_types%' AND cardinality(pg_blocking_pids(pid))>0`).Scan(&n)
				return err == nil && n == i+1
			}, 5*time.Second, 10*time.Millisecond)
		}
		require.NoError(t, gate.Commit())
		require.NoError(t, <-done)
		require.NoError(t, <-done)
	}
	a, err := create("alpha", tenant.ID)
	require.NoError(t, err)
	keys("alpha")
	enabled := false
	toggle := func(tid int) error {
		_, err := svc.UpdateCIAttributeDefinition(ctx, a.ID, tid, &dto.UpdateCIAttributeDefinitionRequest{IsActive: &enabled})
		return err
	}
	_, err = create("foreign", other.ID)
	require.Error(t, err)
	require.Error(t, toggle(other.ID))
	require.Error(t, svc.DeleteCIAttributeDefinition(ctx, a.ID, other.ID))
	keys("alpha")
	require.NoError(t, toggle(tenant.ID))
	keys()
	enabled = true
	require.NoError(t, toggle(tenant.ID))
	keys("alpha")
	// Freeze this fixture's projection so all three writes must roll back.
	constraint := fmt.Sprintf("qa414_%d", typ.ID)
	_, err = db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE ci_types ADD CONSTRAINT %s CHECK (id <> %d OR
 (attribute_schema LIKE '%%alpha%%' AND attribute_schema NOT LIKE '%%rollback_key%%'))`, constraint, typ.ID))
	require.NoError(t, err)
	_, err = create("rollback_key", tenant.ID)
	require.ErrorContains(t, err, constraint)
	enabled = false
	require.ErrorContains(t, toggle(tenant.ID), constraint)
	require.ErrorContains(t, svc.DeleteCIAttributeDefinition(ctx, a.ID, tenant.ID), constraint)
	_, err = db.ExecContext(ctx, "ALTER TABLE ci_types DROP CONSTRAINT "+constraint)
	require.NoError(t, err)
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM ci_attribute_definitions WHERE ci_type_id=$1 AND tenant_id=$2", typ.ID, tenant.ID).Scan(&count))
	require.Equal(t, 1, count)
	saved, err := svc.GetCIAttributeDefinitionByID(ctx, a.ID, tenant.ID)
	require.NoError(t, err)
	require.NotNil(t, saved)
	require.True(t, saved.IsActive)
	keys("alpha")
	b, err := create("beta", tenant.ID)
	require.NoError(t, err)
	label := "changed"
	race(func() error { return svc.DeleteCIAttributeDefinition(ctx, b.ID, tenant.ID) }, func() error {
		_, err := svc.UpdateCIAttributeDefinition(ctx, a.ID, tenant.ID, &dto.UpdateCIAttributeDefinitionRequest{DisplayName: &label})
		return err
	})
	keys("alpha")
	require.Equal(t, label, schemaFieldByKey(fields(), "alpha")["label"])
	race(func() error { _, err := create("delta", tenant.ID); return err }, func() error { _, err := create("gamma", tenant.ID); return err })
	keys("alpha", "delta", "gamma")
	types := NewCITypeService(client, zaptest.NewLogger(t).Sugar())
	stale := `{"fields":[{"key":"manual"},{"key":"seed"},{"key":"alpha","type":"number"}]}`
	saveTemplate := func() error {
		_, err := types.UpdateCIType(ctx, typ.ID, tenant.ID, &dto.UpdateCITypeRequest{AttributeSchema: &stale})
		return err
	}
	race(func() error { _, err := create("omega", tenant.ID); return err }, saveTemplate)
	keys("alpha", "delta", "gamma", "omega")
	require.Equal(t, label, schemaFieldByKey(fields(), "alpha")["label"])
	race(saveTemplate, func() error { _, err := create("zeta", tenant.ID); return err })
	keys("alpha", "delta", "gamma", "omega", "zeta")
	require.NoError(t, toggle(tenant.ID))
	require.NoError(t, saveTemplate())
	keys("delta", "gamma", "omega", "zeta")

	before := client.CIType.GetX(ctx, typ.ID)
	for _, invalid := range []string{`[]`, `{"fields":[null]}`, `{"fields":{}}`, `{}{}`} {
		_, err := types.UpdateCIType(ctx, typ.ID, tenant.ID, &dto.UpdateCITypeRequest{AttributeSchema: &invalid, Name: &label})
		require.Error(t, err)
		after := client.CIType.GetX(ctx, typ.ID)
		require.Equal(t, before.Name, after.Name)
		require.Equal(t, before.AttributeSchema, after.AttributeSchema)
	}
}
