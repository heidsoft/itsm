package seeder

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"

	"itsm-backend/internal/authz"
	"itsm-backend/internal/services"
)

// componentChecksum hashes the JSON seed manifest together with the in-code
// definitions that produce this component's records.
func componentChecksum(payload []byte, component string) (string, error) {
	inputs, err := manifestDigestInputs(component)
	if err != nil {
		return "", err
	}
	return hashComponentInputs(payload, component, inputs), nil
}

func hashComponentInputs(payload []byte, component string, inputs []string) string {
	digest := sha256.New()
	digest.Write(payload)
	for _, input := range inputs {
		digest.Write([]byte{0})
		digest.Write([]byte(input))
	}
	digest.Write([]byte(":" + component))
	return hex.EncodeToString(digest.Sum(nil))
}

// manifestDigestInputs lists the in-code definitions that shape a component's
// records. They are invisible to the JSON seed config, so without them the
// version ledger could not notice a menu, permission or template edit.
func manifestDigestInputs(component string) ([]string, error) {
	switch component {
	case "identity-rbac":
		inputs := make([]string, 0, 256)
		for _, code := range AllDefinedPermissionCodes() {
			inputs = append(inputs, "permission="+code)
		}
		for _, spec := range menuDefinitions() {
			inputs = append(inputs, fmt.Sprintf("menu=%s|%s|%s|%s|%s|%d|%s",
				spec.Path, spec.Name, spec.ParentPath, spec.Icon, spec.PermissionCode, spec.SortOrder, spec.Description))
		}
		for _, role := range BuiltinRoles() {
			inputs = append(inputs, fmt.Sprintf("role=%s|%s|%s", role.Code, role.Name, role.Description))
		}
		for _, role := range PracticeRoles() {
			inputs = append(inputs, fmt.Sprintf("role=%s|%s|%s", role.Code, role.Name, role.Description))
		}
		for _, group := range BuiltinGroups() {
			inputs = append(inputs, "group="+group.Name)
		}
		inputs = append(inputs, grantDigests("grant", authz.BuiltinRolePermissionCodes())...)
		// 退役清单独立入摘要：只登记退役而不动内置码集时，既有安装也必须重放 identity-rbac，
		// 否则撤销永远不会落地。
		inputs = append(inputs, grantDigests("retire", authz.RetiredRolePermissionCodes())...)
		return inputs, nil

	case "itil-core":
		inputs := make([]string, 0, len(ticketTypeDefinitions()))
		for _, tt := range ticketTypeDefinitions() {
			inputs = append(inputs, fmt.Sprintf("ticket-type=%s|%s|%s|%s|%s",
				tt.Code, tt.Name, tt.Description, tt.Icon, tt.Color))
		}
		for _, sc := range standardChangeDefinitions() {
			inputs = append(inputs, "standard-change-default="+sc.Title)
		}
		for _, category := range incidentCategoryDefinitions() {
			inputs = append(inputs, "incident-category-default="+category.Code)
		}
		for _, ticketTag := range ticketTagDefinitions() {
			inputs = append(inputs, "ticket-tag-default="+ticketTag.Code)
		}
		return inputs, nil

	case "workflow-core":
		inputs := make([]string, 0, 16)
		for _, tpl := range workflowTemplateDefinitions() {
			inputs = append(inputs, fmt.Sprintf("workflow-template=%s|%s|%s|%s|%s",
				tpl.key, tpl.name, tpl.desc, tpl.domain, tpl.bpmnFile))
		}
		embedded, err := embedFSManifestDigest(seedWorkflowTemplateFS, "templates")
		if err != nil {
			return nil, fmt.Errorf("hash embedded workflow templates: %w", err)
		}
		inputs = append(inputs, "seed-bpmn-digest="+embedded)
		deployed, err := service.EmbeddedBPMNDigest()
		if err != nil {
			return nil, fmt.Errorf("hash deployed BPMN templates: %w", err)
		}
		inputs = append(inputs, "deployed-bpmn-digest="+deployed)
		return inputs, nil

	case "sla-core":
		inputs := make([]string, 0, len(defaultSLAPolicySeeds()))
		for _, policy := range defaultSLAPolicySeeds() {
			encoded := fmt.Sprintf("%+v", policy)
			inputs = append(inputs, "sla-policy-default="+encoded)
		}
		return inputs, nil

	case "cmdb-core":
		inputs := make([]string, 0, len(ciTypeDefinitions())+len(cloudServiceTypeDefinitions()))
		for _, ciType := range ciTypeDefinitions() {
			inputs = append(inputs, fmt.Sprintf("ci-type-default=%s|%s|%s|%s",
				ciType.Name, ciType.Description, ciType.Icon, ciType.Color))
			// QA-0332：属性模板必须入摘要，否则模板变更不改变 cmdb-core 校验和，
			// 已初始化租户升级时组件不重放，空壳类型永远拿不到内置模板。
			if ciType.AttributeSchema != "" {
				inputs = append(inputs, fmt.Sprintf("ci-attr-schema-default=%s|%s",
					ciType.Name, ciType.AttributeSchema))
			}
		}
		// 云服务类型入摘要：否则已初始化的部署看到的 cmdb-core 校验和不变，
		// 新补的发现基线永远不会落到存量租户上。
		for _, svc := range cloudServiceTypeDefinitions() {
			inputs = append(inputs, fmt.Sprintf("cloud-service-type-default=%s|%s|%s|%s|%s|%s|%s",
				svc.Provider, svc.Category, svc.ServiceCode, svc.ServiceName,
				svc.ResourceTypeCode, svc.ResourceTypeName, svc.APIVersion))
		}
		return inputs, nil

	case "extension-core":
		// Extension core writes exclusively from the JSON seed manifest.
		return nil, nil

	case "marketplace-items":
		// Marketplace 商品目录种子来自 in-code 默认（飞书/钉钉/WeCom/AI/Jira），
		// 而非 JSON 配置：商品是全局（无 tenant），name 唯一，JSON seed 主要承载
		// 私有商品覆盖；因此把 in-code 列表当作 version ledger 的事实来源。
		inputs := make([]string, 0, len(marketplaceItemDefinitions()))
		for _, item := range marketplaceItemDefinitions() {
			// status 与 manifest_path 必须入摘要：退役一个内置商品、或修正技能
			// 定位符，都不改 latest_version；漏掉这两段，已初始化的部署看到的
			// 校验和不变，停用与定位符修复永远不会重放到存量库。
			inputs = append(inputs, fmt.Sprintf("marketplace-item-default=%s|%s|%s|%s|%s|%s|%t|%t|%s|%s|%s",
				item.Name, item.Type, item.Title, item.Provider, item.LatestVersion,
				item.MinSystemVersion, item.IsOfficial, item.IsFree, item.License,
				item.Status, item.ManifestPath))
		}
		return inputs, nil

	default:
		return nil, fmt.Errorf("unknown component %q", component)
	}
}

func grantDigests(label string, grants map[string][]string) []string {
	roles := make([]string, 0, len(grants))
	for code := range grants {
		roles = append(roles, code)
	}
	sort.Strings(roles)
	inputs := make([]string, 0, len(roles))
	for _, role := range roles {
		codes := append([]string(nil), grants[role]...)
		sort.Strings(codes)
		for _, code := range codes {
			inputs = append(inputs, label+"="+role+"|"+code)
		}
	}
	return inputs
}

func embedFSManifestDigest(fsys fs.FS, dir string) (string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)

	digest := sha256.New()
	for _, name := range names {
		content, err := fs.ReadFile(fsys, dir+"/"+name)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(digest, "%s\x00%d\x00", name, len(content))
		digest.Write(content)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
