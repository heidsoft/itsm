package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/ciattributedefinition"
	"itsm-backend/ent/citype"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"go.uber.org/zap"
)

// CIAttributeDefinitionService CI属性定义服务
type CIAttributeDefinitionService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

// NewCIAttributeDefinitionService 创建CI属性定义服务
func NewCIAttributeDefinitionService(client *ent.Client, logger *zap.SugaredLogger) *CIAttributeDefinitionService {
	return &CIAttributeDefinitionService{
		client: client,
		logger: logger,
	}
}

// CreateCIAttributeDefinition 创建CI属性定义
func (s *CIAttributeDefinitionService) CreateCIAttributeDefinition(ctx context.Context, req *dto.CreateCIAttributeDefinitionRequest, tenantID int) (*dto.CIAttributeDefinitionResponse, error) {
	exists, err := s.client.CIType.Query().
		Where(citype.IDEQ(req.CiTypeID), citype.TenantIDEQ(tenantID)).
		Exist(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to validate CI type: %w", err)
	}
	if !exists {
		return nil, fmt.Errorf("CI type not found")
	}
	if err := validateDefinitionRules(req.Type, req.EnumValues, req.ValidationRules); err != nil {
		return nil, err
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	txc := tx.Client()

	attr, err := txc.CIAttributeDefinition.Create().
		SetName(req.Name).
		SetDisplayName(req.DisplayName).
		SetDescription(req.Description).
		SetType(req.Type).
		SetRequired(req.Required).
		SetUnique(req.Unique).
		SetDefaultValue(req.DefaultValue).
		SetValidationRules(req.ValidationRules).
		SetEnumValues(req.EnumValues).
		SetReferenceType(req.ReferenceType).
		SetDisplayOrder(req.DisplayOrder).
		SetGroupName(req.GroupName).
		SetPlaceholder(req.Placeholder).
		SetHelpText(req.HelpText).
		SetIsSearchable(req.IsSearchable).
		SetCiTypeID(req.CiTypeID).
		SetTenantID(tenantID).
		Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create CI attribute definition", "error", err, "tenant_id", tenantID, "name", req.Name)
		return nil, fmt.Errorf("failed to create CI attribute definition: %w", err)
	}
	if err := syncCITypeAttributeSchemaTx(ctx, txc, req.CiTypeID, tenantID); err != nil {
		s.logger.Errorw("Failed to sync CI type attribute schema", "error", err, "tenant_id", tenantID, "ci_type_id", req.CiTypeID)
		return nil, fmt.Errorf("failed to sync CI type attribute schema: %w", err)
	}
	if err := tx.Commit(); err != nil {
		s.logger.Errorw("Failed to commit CI attribute definition", "error", err, "tenant_id", tenantID, "name", req.Name)
		return nil, fmt.Errorf("failed to commit CI attribute definition: %w", err)
	}

	s.logger.Infow("CI attribute definition created successfully", "attr_id", attr.ID, "tenant_id", tenantID, "name", attr.Name)
	return dto.ToCIAttributeDefinitionResponse(attr), nil
}

// GetCIAttributeDefinitionByID 根据ID获取CI属性定义
func (s *CIAttributeDefinitionService) GetCIAttributeDefinitionByID(ctx context.Context, id, tenantID int) (*dto.CIAttributeDefinitionResponse, error) {
	attr, err := s.client.CIAttributeDefinition.Query().
		Where(ciattributedefinition.IDEQ(id), ciattributedefinition.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}
		s.logger.Errorw("Failed to get CI attribute definition", "error", err, "attr_id", id)
		return nil, fmt.Errorf("failed to get CI attribute definition: %w", err)
	}

	return dto.ToCIAttributeDefinitionResponse(attr), nil
}

// ListCIAttributeDefinitionsByCITypeID 根据CI类型ID获取属性定义列表
func (s *CIAttributeDefinitionService) ListCIAttributeDefinitionsByCITypeID(ctx context.Context, ciTypeID, tenantID int) ([]*dto.CIAttributeDefinitionResponse, error) {
	typeChain, err := s.resolveTypeChain(ctx, ciTypeID, tenantID)
	if err != nil {
		return nil, err
	}

	byName := make(map[string]*ent.CIAttributeDefinition)
	order := make([]string, 0)
	for _, typeID := range typeChain {
		attrs, queryErr := s.client.CIAttributeDefinition.Query().
			Where(
				ciattributedefinition.CiTypeIDEQ(typeID),
				ciattributedefinition.TenantIDEQ(tenantID),
				ciattributedefinition.IsActiveEQ(true),
			).
			Order(ent.Asc(ciattributedefinition.FieldDisplayOrder), ent.Asc(ciattributedefinition.FieldName)).
			All(ctx)
		if queryErr != nil {
			return nil, fmt.Errorf("failed to list CI attribute definitions: %w", queryErr)
		}
		for _, attr := range attrs {
			if _, seen := byName[attr.Name]; !seen {
				order = append(order, attr.Name)
			}
			byName[attr.Name] = attr
		}
	}

	result := make([]*dto.CIAttributeDefinitionResponse, 0, len(order))
	for _, name := range order {
		result = append(result, dto.ToCIAttributeDefinitionResponse(byName[name]))
	}
	return result, nil
}

func (s *CIAttributeDefinitionService) resolveTypeChain(ctx context.Context, ciTypeID, tenantID int) ([]int, error) {
	visited := make(map[int]struct{})
	reversed := make([]int, 0, 4)
	currentID := ciTypeID
	for currentID != 0 {
		if _, exists := visited[currentID]; exists {
			return nil, fmt.Errorf("CI type inheritance cycle detected")
		}
		visited[currentID] = struct{}{}
		current, err := s.client.CIType.Query().
			Where(citype.IDEQ(currentID), citype.TenantIDEQ(tenantID)).
			First(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				return nil, fmt.Errorf("CI type not found")
			}
			return nil, fmt.Errorf("failed to resolve CI type inheritance: %w", err)
		}
		reversed = append(reversed, current.ID)
		if current.ParentTypeID == nil {
			break
		}
		currentID = *current.ParentTypeID
	}
	chain := make([]int, len(reversed))
	for i := range reversed {
		chain[len(reversed)-1-i] = reversed[i]
	}
	return chain, nil
}

// UpdateCIAttributeDefinition 更新CI属性定义
func (s *CIAttributeDefinitionService) UpdateCIAttributeDefinition(ctx context.Context, id, tenantID int, req *dto.UpdateCIAttributeDefinitionRequest) (*dto.CIAttributeDefinitionResponse, error) {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	txc := tx.Client()

	current, err := txc.CIAttributeDefinition.Query().Where(ciattributedefinition.IDEQ(id), ciattributedefinition.TenantIDEQ(tenantID)).Only(ctx)
	if err != nil {
		return nil, err
	}
	kind, enums, rules := current.Type, current.EnumValues, current.ValidationRules
	if req.Type != nil {
		kind = *req.Type
	}
	if req.EnumValues != nil {
		enums = *req.EnumValues
	}
	if req.ValidationRules != nil {
		rules = *req.ValidationRules
	}
	if err := validateDefinitionRules(kind, enums, rules); err != nil {
		return nil, err
	}

	update := txc.CIAttributeDefinition.UpdateOneID(id).
		Where(ciattributedefinition.TenantIDEQ(tenantID))

	if req.DisplayName != nil {
		update.SetDisplayName(*req.DisplayName)
	}
	if req.Description != nil {
		update.SetDescription(*req.Description)
	}
	if req.Type != nil {
		update.SetType(*req.Type)
	}
	if req.Required != nil {
		update.SetRequired(*req.Required)
	}
	if req.Unique != nil {
		update.SetUnique(*req.Unique)
	}
	if req.DefaultValue != nil {
		update.SetDefaultValue(*req.DefaultValue)
	}
	if req.ValidationRules != nil {
		update.SetValidationRules(*req.ValidationRules)
	}
	if req.EnumValues != nil {
		update.SetEnumValues(*req.EnumValues)
	}
	if req.ReferenceType != nil {
		update.SetReferenceType(*req.ReferenceType)
	}
	if req.DisplayOrder != nil {
		update.SetDisplayOrder(*req.DisplayOrder)
	}
	if req.GroupName != nil {
		update.SetGroupName(*req.GroupName)
	}
	if req.Placeholder != nil {
		update.SetPlaceholder(*req.Placeholder)
	}
	if req.HelpText != nil {
		update.SetHelpText(*req.HelpText)
	}
	if req.IsSearchable != nil {
		update.SetIsSearchable(*req.IsSearchable)
	}
	if req.IsActive != nil {
		update.SetIsActive(*req.IsActive)
	}

	attr, err := update.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update CI attribute definition", "error", err, "attr_id", id)
		return nil, fmt.Errorf("failed to update CI attribute definition: %w", err)
	}
	if err := syncCITypeAttributeSchemaTx(ctx, txc, current.CiTypeID, tenantID); err != nil {
		s.logger.Errorw("Failed to sync CI type attribute schema", "error", err, "tenant_id", tenantID, "ci_type_id", current.CiTypeID)
		return nil, fmt.Errorf("failed to sync CI type attribute schema: %w", err)
	}
	if err := tx.Commit(); err != nil {
		s.logger.Errorw("Failed to commit CI attribute definition update", "error", err, "attr_id", id)
		return nil, fmt.Errorf("failed to commit CI attribute definition update: %w", err)
	}

	s.logger.Infow("CI attribute definition updated successfully", "attr_id", attr.ID, "tenant_id", tenantID)
	return dto.ToCIAttributeDefinitionResponse(attr), nil
}

// DeleteCIAttributeDefinition 删除CI属性定义
func (s *CIAttributeDefinitionService) DeleteCIAttributeDefinition(ctx context.Context, id, tenantID int) error {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	txc := tx.Client()

	current, err := txc.CIAttributeDefinition.Query().Where(ciattributedefinition.IDEQ(id), ciattributedefinition.TenantIDEQ(tenantID)).Only(ctx)
	if err != nil {
		if !ent.IsNotFound(err) {
			s.logger.Errorw("Failed to load CI attribute definition before delete", "error", err, "attr_id", id)
			return fmt.Errorf("failed to load CI attribute definition: %w", err)
		}
		return err
	}

	err = txc.CIAttributeDefinition.DeleteOneID(id).
		Where(ciattributedefinition.TenantIDEQ(tenantID)).
		Exec(ctx)
	if err != nil {
		s.logger.Errorw("Failed to delete CI attribute definition", "error", err, "attr_id", id)
		return fmt.Errorf("failed to delete CI attribute definition: %w", err)
	}
	if err := syncCITypeAttributeSchemaTx(ctx, txc, current.CiTypeID, tenantID, current.Name); err != nil {
		s.logger.Errorw("Failed to sync CI type attribute schema", "error", err, "tenant_id", tenantID, "ci_type_id", current.CiTypeID)
		return fmt.Errorf("failed to sync CI type attribute schema: %w", err)
	}
	if err := tx.Commit(); err != nil {
		s.logger.Errorw("Failed to commit CI attribute definition delete", "error", err, "attr_id", id)
		return fmt.Errorf("failed to commit CI attribute definition delete: %w", err)
	}

	s.logger.Infow("CI attribute definition deleted successfully", "attr_id", id, "tenant_id", tenantID)
	return nil
}

// ciAttributeSchemaField 是 ci_types.attribute_schema.fields 的字段投影。
// 字段名与类型词表是前端属性模板编辑器 / 建项表单 / CI 类型页「属性模板」列的既有契约
// （itsm-frontend/src/app/(main)/admin/cmdb-types/attributeSchemaUtils.ts），不得在此发明新类型。
type ciAttributeSchemaField struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Type        string   `json:"type"`
	Options     []string `json:"options,omitempty"`
	Required    bool     `json:"required"`
	Placeholder string   `json:"placeholder,omitempty"`
}

// attributeSchemaType 把属性定义 dataType 映射为 attribute_schema 字段类型词表。
func attributeSchemaType(definitionType string) string {
	switch strings.ToLower(strings.TrimSpace(definitionType)) {
	case "enum":
		return "select"
	case "int", "integer", "float", "number":
		return "number"
	case "bool", "boolean":
		return "boolean"
	case "date", "datetime":
		return "date"
	default:
		return "string"
	}
}

// projectCIAttributeDefinition 将一条生效的属性定义投影为 attribute_schema 字段。
func projectCIAttributeDefinition(def *ent.CIAttributeDefinition) ciAttributeSchemaField {
	field := ciAttributeSchemaField{
		Key:         def.Name,
		Label:       def.DisplayName,
		Type:        attributeSchemaType(def.Type),
		Required:    def.Required,
		Placeholder: def.Placeholder,
	}
	if field.Label == "" {
		field.Label = def.Name
	}
	if field.Type == "select" {
		options := append([]string(nil), def.EnumValues...)
		if len(options) == 0 {
			if rules, err := parseValidationRules(def.ValidationRules); err == nil {
				options = stringListFromRule(rules, "enum_values")
			}
		}
		if len(options) == 0 {
			// 前端契约要求 select 必须带非空 options；缺枚举的脏定义退化为文本字段，
			// 不生成编辑器会拒绝加载的模板。
			field.Type = "string"
		} else {
			field.Options = options
		}
	}
	return field
}

// mergeCITypeAttributeSchema 生成新的 attribute_schema 文本：
// 既有模板里不是由属性定义投影而来的字段（如内置种子模板 / 租户在类型页手工维护的字段）原样保留，
// 与属性定义同名的字段以定义投影为准（不产生重复字段）；其余顶层键保持不变。
func mergeCITypeAttributeSchema(existing string, definitionNames map[string]struct{}, projected []ciAttributeSchemaField) (string, error) {
	merged := make(map[string]any)
	fields := make([]any, 0, len(projected))
	if strings.TrimSpace(existing) != "" {
		// 不把手工字段或扩展配置里的大整数转换成 float64。
		decoder := json.NewDecoder(strings.NewReader(existing))
		decoder.UseNumber()
		if err := decoder.Decode(&merged); err != nil || merged == nil || !json.Valid([]byte(existing)) {
			return "", common.NewBadRequestError("属性模板必须是 JSON 对象", err)
		}
		if raw, exists := merged["fields"]; exists {
			items, ok := raw.([]any)
			if !ok {
				return "", common.NewBadRequestError("属性模板 fields 必须是数组", nil)
			}
			for _, item := range items {
				field, ok := item.(map[string]any)
				if !ok {
					return "", common.NewBadRequestError("属性模板字段必须是对象", nil)
				}
				key, _ := field["key"].(string)
				if key == "" {
					key, _ = field["name"].(string)
				}
				if _, overridden := definitionNames[key]; !overridden {
					fields = append(fields, field)
				}
			}
		}
	}
	for _, field := range projected {
		fields = append(fields, field)
	}
	delete(merged, "fields")
	if len(fields) > 0 {
		merged["fields"] = fields
	} else if len(merged) == 0 {
		return "", nil
	}
	encoded, err := json.Marshal(merged)
	return string(encoded), err
}

// syncCITypeAttributeSchemaTx 把该 CI 类型当前生效的属性定义投影回 ci_types.attribute_schema。
//
// 属性定义（ci_attribute_definitions）是 CI 校验的唯一事实源；attribute_schema 是前端属性模板
// 编辑器、建项表单与 CI 类型页「属性模板」列消费的投影。定义变更必须在同一事务内重算投影，
// 否则出现「API 已配置且校验生效，类型页仍显示未配置、建项表单不渲染字段」的双轨分叉（QA-0414）。
//
// removedNames 是本次事务内刚被删除的定义名：删除后库里已无该行，必须显式传入，
// 否则它会被误当成「非定义投影的手工字段」继续留在模板里。
func syncCITypeAttributeSchemaTx(ctx context.Context, client *ent.Client, ciTypeID, tenantID int, removedNames ...string) error {
	// 先写单条定义，再锁所属类型，最后单独查询定义集合。READ COMMITTED
	// 下等待者在下一条语句看到前一事务的提交。NO KEY UPDATE 与插入定义时
	// 外键检查持有的 KEY SHARE 兼容，避免两个创建事务相互等待锁升级。
	ciType, err := lockCITypeForProjection(ctx, client, ciTypeID, tenantID)
	if err != nil {
		return fmt.Errorf("load CI type for attribute schema sync: %w", err)
	}
	next, err := projectedCITypeSchema(ctx, client, ciTypeID, tenantID, ciType.AttributeSchema, removedNames...)
	if err != nil {
		return err
	}
	if next == ciType.AttributeSchema {
		return nil
	}
	if _, err := client.CIType.UpdateOneID(ciTypeID).
		Where(citype.TenantIDEQ(tenantID)).
		SetAttributeSchema(next).
		Save(ctx); err != nil {
		return fmt.Errorf("update CI type attribute schema: %w", err)
	}
	return nil
}

func lockCITypeForProjection(ctx context.Context, client *ent.Client, ciTypeID, tenantID int) (*ent.CIType, error) {
	return client.CIType.Query().
		Where(citype.IDEQ(ciTypeID), citype.TenantIDEQ(tenantID), func(sel *entsql.Selector) {
			if sel.Dialect() == dialect.Postgres {
				sel.For(entsql.LockNoKeyUpdate)
			}
		}).
		Only(ctx)
}

// 调用方须先锁定同租户的类型行，再用独立查询读取已提交的定义。
func projectedCITypeSchema(ctx context.Context, client *ent.Client, ciTypeID, tenantID int, schema string, removedNames ...string) (string, error) {
	// 含已停用定义：它们曾经投影进模板，必须从既有模板里被替换掉，不能当手工字段保留。
	allDefs, err := client.CIAttributeDefinition.Query().
		Where(
			ciattributedefinition.CiTypeIDEQ(ciTypeID),
			ciattributedefinition.TenantIDEQ(tenantID),
		).
		Order(ent.Asc(ciattributedefinition.FieldDisplayOrder), ent.Asc(ciattributedefinition.FieldName)).
		All(ctx)
	if err != nil {
		return "", fmt.Errorf("load CI attribute definitions for schema sync: %w", err)
	}

	// 纯手工模板保留原文。删除最后一条定义时仍须剔除旧投影。
	if len(allDefs) == 0 && len(removedNames) == 0 {
		return schema, nil
	}
	definitionNames := make(map[string]struct{}, len(allDefs)+len(removedNames))
	for _, name := range removedNames {
		definitionNames[name] = struct{}{}
	}
	projected := make([]ciAttributeSchemaField, 0, len(allDefs))
	for _, def := range allDefs {
		definitionNames[def.Name] = struct{}{}
		if !def.IsActive {
			continue
		}
		projected = append(projected, projectCIAttributeDefinition(def))
	}
	return mergeCITypeAttributeSchema(schema, definitionNames, projected)
}

// validateDefinitionRules validates structure, not regular expressions: pattern is literal Contains.
func validateDefinitionRules(kind string, enums []string, raw string) error {
	rules, err := parseValidationRules(raw)
	invalid := func() error {
		return common.NewValidationError("属性验证规则结构无效或枚举定义不一致", nil)
	}
	if err != nil {
		return invalid()
	}
	for key, value := range rules {
		switch key {
		case "pattern":
			if _, ok := value.(string); !ok {
				return invalid()
			}
		case "enum_values":
			list, ok := value.([]interface{})
			if !ok {
				return invalid()
			}
			for _, item := range list {
				if _, ok := item.(string); !ok {
					return invalid()
				}
			}
		case "min", "max", "min_length", "max_length":
			n, ok := value.(float64)
			if !ok || ((key == "min_length" || key == "max_length") && (n < 0 || math.Trunc(n) != n)) {
				return invalid()
			}
		default:
			return invalid()
		}
	}
	legacy := stringListFromRule(rules, "enum_values")
	if _, hasLegacy := rules["enum_values"]; len(enums) > 0 && hasLegacy {
		a, b := append([]string(nil), enums...), append([]string(nil), legacy...)
		sort.Strings(a)
		sort.Strings(b)
		if !reflect.DeepEqual(a, b) {
			return invalid()
		}
	}
	for _, pair := range [][2]string{{"min", "max"}, {"min_length", "max_length"}} {
		lo, lok := numericRuleValue(rules, pair[0])
		hi, hik := numericRuleValue(rules, pair[1])
		if lok && hik && lo > hi {
			return invalid()
		}
	}
	if kind == "enum" && len(enums) == 0 && len(legacy) == 0 {
		return invalid()
	}
	return nil
}
