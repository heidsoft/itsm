package seeder

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"itsm-backend/internal/authz"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The version ledger must notice an in-code manifest edit: a menu, permission,
// ticket type or BPMN template change cannot leave the recorded checksum
// unchanged.
func TestComponentChecksumCoversInCodeManifests(t *testing.T) {
	payload, err := json.Marshal(getProductDefaultConfig())
	require.NoError(t, err)

	for _, component := range ProductionComponentNames {
		baseline, err := componentChecksum(payload, component)
		require.NoError(t, err, component)
		require.Len(t, baseline, 64, component)

		repeat, err := componentChecksum(payload, component)
		require.NoError(t, err)
		assert.Equal(t, baseline, repeat, "checksum must be deterministic")

		inputs, err := manifestDigestInputs(component)
		require.NoError(t, err)
		if len(inputs) == 0 {
			// extension-core seeds purely from the JSON manifest.
			assert.Equal(t, configOnlyChecksum(payload, component), baseline, component)
			continue
		}
		assert.NotEqual(t, configOnlyChecksum(payload, component), baseline,
			"%s checksum must include in-code manifest inputs", component)
	}

	_, err = manifestDigestInputs("not-a-component")
	require.ErrorContains(t, err, `unknown component "not-a-component"`)
}

func TestManifestDigestInputsCoverTheirComponents(t *testing.T) {
	identity, err := manifestDigestInputs("identity-rbac")
	require.NoError(t, err)
	require.NotEmpty(t, identity)
	assert.Contains(t, identity, "permission=ticket:read")
	assert.True(t, hasPrefixFrom(identity, "menu=/dashboard|"))
	assert.True(t, hasPrefixFrom(identity, "role="))
	assert.True(t, hasPrefixFrom(identity, "group=approvers-"))
	assert.True(t, hasPrefixFrom(identity, "grant=sysadmin|"))
	// 退役清单必须进入 identity-rbac 摘要：只登记撤销、不动内置码集的改动
	// 否则不会让校验和变化，既有安装上的旧授权永远收不回来。
	for role, codes := range authz.RetiredRolePermissionCodes() {
		require.NotEmpty(t, codes, "退役清单角色 %s 为空条目", role)
		assert.True(t, hasPrefixFrom(identity, "retire="+role+"|"),
			"退役角色 %s 未进入 identity-rbac 摘要", role)
	}

	itil, err := manifestDigestInputs("itil-core")
	require.NoError(t, err)
	assert.Len(t, itil, len(ticketTypeDefinitions())+len(standardChangeDefinitions())+
		len(incidentCategoryDefinitions())+len(ticketTagDefinitions()))

	cmdb, err := manifestDigestInputs("cmdb-core")
	require.NoError(t, err)
	// QA-0332：带内置属性模板的类型各额外贡献一条 ci-attr-schema-default 摘要。
	withTemplate := 0
	for _, def := range ciTypeDefinitions() {
		if def.AttributeSchema != "" {
			withTemplate++
		}
	}
	assert.Len(t, cmdb, len(ciTypeDefinitions())+len(cloudServiceTypeDefinitions())+withTemplate)
	// 发现基线必须进摘要：只加 seed helper 不改校验和的话，存量安装的
	// cmdb-core 会被判成「已按同一版本装好」，新租户能建账号但发现任务
	// 永远在 load cloud service 处失败。
	assert.True(t, hasPrefixFrom(cmdb, "cloud-service-type-default="),
		"云服务类型基线未进入 cmdb-core 摘要")

	workflow, err := manifestDigestInputs("workflow-core")
	require.NoError(t, err)
	assert.True(t, hasPrefixFrom(workflow, "seed-bpmn-digest="))
	assert.True(t, hasPrefixFrom(workflow, "deployed-bpmn-digest="))

	sla, err := manifestDigestInputs("sla-core")
	require.NoError(t, err)
	require.NotEmpty(t, sla)
}

// Appending one menu entry must change the digest, which is what a real
// manifest edit does at build time.
func TestHashComponentInputsIsSensitiveToSingleEntry(t *testing.T) {
	base := hashComponentInputs([]byte("payload"), "identity-rbac", []string{"menu=/a", "permission=x:read"})
	added := hashComponentInputs([]byte("payload"), "identity-rbac", []string{"menu=/a", "permission=x:read", "permission=y:read"})
	changed := hashComponentInputs([]byte("payload"), "identity-rbac", []string{"menu=/a", "permission=x:write"})
	other := hashComponentInputs([]byte("payload"), "itil-core", []string{"menu=/a", "permission=x:read"})

	assert.NotEqual(t, base, added)
	assert.NotEqual(t, base, changed)
	assert.NotEqual(t, base, other)
	assert.Equal(t, base, hashComponentInputs([]byte("payload"), "identity-rbac", []string{"menu=/a", "permission=x:read"}))
}

func configOnlyChecksum(payload []byte, component string) string {
	sum := sha256.Sum256(append(append([]byte(nil), payload...), []byte(":"+component)...))
	return hex.EncodeToString(sum[:])
}

func hasPrefixFrom(values []string, prefix string) bool {
	for _, value := range values {
		if len(value) >= len(prefix) && value[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

// The unified CI abstraction must ship as a product baseline. A fresh install
// has to offer the whole vocabulary an operator needs to model an application
// topology (service → application → environment → deployment → runtime) and
// an industrial estate, otherwise the CMDB can only hold ad-hoc device rows
// and the commercial scenarios B/C have nothing to hang their incidents on.
//
// The baseline is the in-code ciTypeDefinitions() list (already part of the
// cmdb-core digest), so adding a type here also makes existing deployments
// replay the cmdb-core component and receive the new type.
func TestBuiltinCITypesCoverUnifiedCIabstraction(t *testing.T) {
	definitions := ciTypeDefinitions()
	require.NotEmpty(t, definitions)

	byName := make(map[string]CITypeSeed, len(definitions))
	for _, def := range definitions {
		_, duplicated := byName[def.Name]
		require.False(t, duplicated, "duplicate CI type %q", def.Name)
		byName[def.Name] = def
	}

	// The 13-type unified CI abstraction the product contract commits to.
	// Code names follow the shipped vocabulary (server/cloud_vm/kubernetes/network
	// are the long-standing codes that the discovery projection and the ci_type
	// column default depend on; they carry the host / virtual machine /
	// kubernetes cluster / network device semantics).
	required := []string{
		"business_service",
		"application",
		"application_environment",
		"deployment",
		"runtime_instance",
		"server",
		"cloud_vm",
		"container",
		"kubernetes",
		"database",
		"network",
		"storage",
		"industrial_equipment",
	}
	for _, name := range required {
		def, ok := byName[name]
		require.True(t, ok, "CI type baseline missing %q", name)
		require.NotEmpty(t, def.Description, "CI type %q must carry a description", name)
		require.NotEmpty(t, def.Icon, "CI type %q must carry an icon", name)
		require.NotEmpty(t, def.Color, "CI type %q must carry a color", name)
	}
}

// The seeded baseline must not drift away from the built-in list: default.json
// is a tenant override layer, and the merge semantics for ci_types replace the
// whole list (expectedCITypes returns the JSON list whenever it is non-empty).
// So the shipped file is what actually installs — if it disagrees with the
// in-code baseline in either direction, one of the two promises is silently
// broken: a JSON-only entry installs a type the product baseline does not
// describe, and a baseline-only entry never reaches any deployment.
func TestShippedDefaultJSONCITypesMatchBuiltinBaseline(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "seed", "default.json"))
	require.NoError(t, err)

	var shipped struct {
		CITypes []CITypeSeed `json:"ci_types"`
	}
	require.NoError(t, json.Unmarshal(raw, &shipped))
	require.NotEmpty(t, shipped.CITypes, "shipped default.json must carry a CI type baseline")

	builtin := make(map[string]CITypeSeed, len(ciTypeDefinitions()))
	for _, def := range ciTypeDefinitions() {
		builtin[def.Name] = def
	}
	shippedNames := make(map[string]CITypeSeed, len(shipped.CITypes))
	for _, def := range shipped.CITypes {
		_, duplicated := shippedNames[def.Name]
		require.False(t, duplicated, "duplicate CI type %q in shipped default.json", def.Name)
		shippedNames[def.Name] = def

		expected, ok := builtin[def.Name]
		require.True(t, ok, "shipped default.json declares CI type %q that the built-in baseline does not define", def.Name)
		assert.Equal(t, expected.Description, def.Description, "CI type %q description drifted", def.Name)
		assert.Equal(t, expected.Icon, def.Icon, "CI type %q icon drifted", def.Name)
		assert.Equal(t, expected.Color, def.Color, "CI type %q color drifted", def.Name)
	}

	for name := range builtin {
		_, ok := shippedNames[name]
		assert.True(t, ok, "built-in CI type %q is missing from shipped default.json and would never be installed", name)
	}
}

// QA-0332 回归锁（V4.0 r90）：13 类统一 CI 抽象命中后，商业场景 C（制造企业设备维护）
// 与场景 B（物流仓储运维）需要的内置属性模板仍缺席——seeder 只写 name/description/icon/color，
// CIType.attributeSchema 始终为空。前端 CI 创建/编辑/详情表单以 attributeSchema 为权威来源
// （ci-editor-shared.ts normalizeSchemaFields / CIBasicInfo.tsx），因此空模板 = 工业设备没有
// 设备编号/厂商/位置/运行状态/维保计划字段，应用拓扑没有副本数/镜像/端口字段。
// 这里把模板作为「产品基线」锁进 builtin 清单与 shipped default.json 双向一致。
func TestBuiltinCITypesCarryCommercialAttributeTemplates(t *testing.T) {
	definitions := ciTypeDefinitions()
	byName := make(map[string]CITypeSeed, len(definitions))
	for _, def := range definitions {
		byName[def.Name] = def
	}

	// 每类必须给出的字段键：覆盖任务书场景 B/C 与应用拓扑链的关键扩展属性。
	requiredFields := map[string][]string{
		"industrial_equipment":    {"asset_code", "manufacturer", "location", "operating_status", "maintenance_plan"},
		"runtime_instance":        {"replica_count", "image", "port", "health_status"},
		"application_environment": {"environment_type", "region", "cluster"},
		"deployment":              {"deploy_platform", "version", "deployed_at"},
		"business_service":        {"service_owner", "service_tier"},
	}
	for name, fields := range requiredFields {
		def, ok := byName[name]
		require.True(t, ok, "CI type baseline missing %q", name)
		require.NotEmpty(t, def.AttributeSchema, "CI type %q must carry a built-in attribute template (QA-0332)", name)

		var schema struct {
			Fields []map[string]interface{} `json:"fields"`
		}
		require.NoError(t, json.Unmarshal([]byte(def.AttributeSchema), &schema),
			"CI type %q attribute template must be valid JSON", name)
		keys := make(map[string]bool, len(schema.Fields))
		for _, field := range schema.Fields {
			if key, ok := field["key"].(string); ok {
				keys[key] = true
			}
		}
		for _, field := range fields {
			assert.True(t, keys[field], "CI type %q attribute template missing field %q", name, field)
		}
	}
}

// 与 CI 类型基线同理：default.json 是租户覆盖层，ci_types 整体替换内置清单。
// 属性模板必须在两处同步，否则「内置有、shipped 无」的模板永不到达任何部署。
func TestShippedDefaultJSONAttributeTemplatesMatchBuiltin(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "seed", "default.json"))
	require.NoError(t, err)

	var shipped struct {
		CITypes []CITypeSeed `json:"ci_types"`
	}
	require.NoError(t, json.Unmarshal(raw, &shipped))

	builtin := make(map[string]CITypeSeed, len(ciTypeDefinitions()))
	for _, def := range ciTypeDefinitions() {
		builtin[def.Name] = def
	}
	templated := 0
	for _, def := range shipped.CITypes {
		expected, ok := builtin[def.Name]
		require.True(t, ok, "shipped default.json declares unknown CI type %q", def.Name)
		assert.Equal(t, expected.AttributeSchema, def.AttributeSchema,
			"CI type %q attribute template drifted between builtin and shipped default.json (would never be installed)", def.Name)
		if expected.AttributeSchema != "" {
			templated++
			assert.NotEmpty(t, def.AttributeSchema,
				"CI type %q built-in template is missing from shipped default.json", def.Name)
		}
	}
	require.GreaterOrEqual(t, templated, 5, "shipped default.json must carry the commercial attribute templates")
}

// 组件摘要必须覆盖属性模板：否则存量部署的 cmdb-core 校验和不变，
// 升级时组件不重放，已装好的租户永远拿不到新模板。
func TestCMDBCoreDigestCoversAttributeTemplates(t *testing.T) {
	inputs, err := manifestDigestInputs("cmdb-core")
	require.NoError(t, err)
	joined := strings.Join(inputs, "\n")
	assert.Contains(t, joined, "ci-attr-schema-default=industrial_equipment|",
		"cmdb-core digest must include CI attribute templates so upgrades replay the component")
}
