package seeder

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"golang.org/x/mod/semver"

	"itsm-backend/common/tenantctx"
	"itsm-backend/database"
	"itsm-backend/database/rls"
	"itsm-backend/ent"
	"itsm-backend/ent/citype"
	"itsm-backend/ent/group"
	"itsm-backend/ent/permission"
	"itsm-backend/ent/processdefinition"
	"itsm-backend/ent/role"
	"itsm-backend/ent/tickettype"
	"itsm-backend/internal/initialization"
	services "itsm-backend/internal/services"
)

const (
	industrialComponent  = "industrial-service"
	industrialVersion    = "1.0.0"
	industrialTicketCode = "industrial_maintenance"
	industrialCIName     = "工业设备"
)

//go:embed templates/industrial/maintenance.bpmn
var industrialWorkflowXML string

var industrialRoles = []struct {
	Code, Name  string
	Permissions []string
}{
	{"industrial_technician", "工业维修工程师", []string{"cmdb:read", "ticket:read", "ticket:update", "task:read", "task:update"}},
	{"industrial_reviewer", "工业维修验收员", []string{"cmdb:read", "ticket:read", "task:read", "task:update"}},
}

func industrialFields() map[string]any {
	return map[string]any{
		"faultSymptom":    map[string]any{"id": "faultSymptom", "name": "faultSymptom", "label": "故障现象", "type": "textarea", "required": true, "order": 0},
		"equipmentNumber": map[string]any{"id": "equipmentNumber", "name": "equipmentNumber", "label": "设备编号", "type": "text", "required": false, "order": 1},
	}
}

type industrialInstallation struct {
	Version           string `json:"version"`
	TicketTypeID      int    `json:"ticketTypeId"`
	TicketFingerprint string `json:"ticketFingerprint"`
	Disabled          bool   `json:"disabled"`
}

type industrialTemplate struct {
	seeder   *Seeder
	disable  bool
	version  string
	xml      []byte
	fields   map[string]any
	checksum string
}

// ApplyIndustrialTemplate operates on one explicitly selected tenant.
func (a *ProductionAssembly) ApplyIndustrialTemplate(ctx context.Context, tenantID int, requestedBy, releaseVersion string, disable bool) (int64, error) {
	request, err := PlatformRequest(strings.TrimSpace(requestedBy), releaseVersion, false)
	if err != nil {
		return 0, err
	}
	request.Scope = initialization.Scope{Type: "tenant", ID: int64(tenantID)}
	request.TargetVersion = industrialVersion
	if err := initialization.ValidateScope(request.Scope); err != nil {
		return 0, err
	}
	component, err := newIndustrialTemplate(a.Seeder, disable)
	if err != nil {
		return 0, err
	}
	engine, err := initialization.NewEngine(a.Store, []initialization.Initializer{component}, productionLeaseTTL)
	if err != nil {
		return 0, err
	}
	return engine.Apply(ctx, request)
}

func newIndustrialTemplate(seeder *Seeder, disable bool) (*industrialTemplate, error) {
	xml := []byte(industrialWorkflowXML)
	fields := industrialFields()
	checksum, err := industrialFingerprint([]any{industrialVersion, industrialCIName, industrialTicketCode, fields, industrialRoles, xml})
	if err != nil {
		return nil, err
	}
	return &industrialTemplate{seeder: seeder, disable: disable, version: industrialVersion, xml: xml, fields: fields, checksum: checksum}, nil
}

func industrialFingerprint(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func industrialTicketFingerprint(ticket ent.TicketType) (string, error) {
	ticket.CreatedAt = time.Time{}
	ticket.UpdatedAt = time.Time{}
	ticket.UsageCount = 0
	ticket.Edges = ent.TicketTypeEdges{}
	return industrialFingerprint(ticket)
}

func (i *industrialTemplate) Name() string           { return industrialComponent }
func (i *industrialTemplate) Dependencies() []string { return nil }

// industrialTemplateClient 组装工业模板专用 ent 客户端。
//
// 种子/初始化客户端**只装写守卫，不装软删读过滤**（保持全量可见），
// 这正是 P0 硬化把 RegisterSecurityInterceptors 拆成两个函数的原因，
// 见 database/security.go 的 RegisterTenantWriteGuard 注释。
// Apply 路径的 ctx 已由 IsSystemBypass 校验为审计型系统上下文，写守卫放行；
// 但装配仍必须显式装上——否则这条种子路径就成了绕过 tenant guard 的通道，
// 且「漏装」在编译期完全不可见（旧函数名曾被别处引用，拆分后此处漏改
// 只会编译报错一次、修完即长期静默）。
//
// 抽成独立函数是为了让回归测试能直接调用**真实装配点**，
// 而不是在自己的测试里复刻一份（复刻式测试无法捕获本函数被改坏）。
func industrialTemplateClient(secureDriver dialect.Driver) *ent.Client {
	client := ent.NewClient(ent.Driver(secureDriver))
	database.RegisterTenantWriteGuard(client)
	return client
}

func (i *industrialTemplate) Plan(_ context.Context, scope initialization.Scope) (initialization.Plan, error) {
	if scope.Type != "tenant" {
		return initialization.Plan{}, fmt.Errorf("industrial template requires tenant scope")
	}
	action := "install-or-upgrade"
	if i.disable {
		action = "disable"
	}
	return initialization.Plan{TargetVersion: i.version, SourceChecksum: i.checksum, Actions: []initialization.Action{{Type: action, SourceKey: industrialComponent, Summary: action}}}, nil
}

func (i *industrialTemplate) Apply(ctx context.Context, scope initialization.Scope, _ initialization.Plan, driver dialect.Driver) (initialization.Result, error) {
	if scope.Type != "tenant" || scope.ID <= 0 || !tenantctx.IsSystemBypass(ctx) || driver == nil {
		return initialization.Result{}, fmt.Errorf("industrial template requires a tenant and an audited system transaction")
	}
	mode := "off"
	if i.seeder.appConfig != nil {
		mode = i.seeder.appConfig.RLS.Mode
	}
	secureDriver, err := rls.From(driver, mode, i.seeder.sugar)
	if err != nil {
		return initialization.Result{}, err
	}
	client := industrialTemplateClient(secureDriver)
	tenantID := int(scope.ID)
	if _, err := client.Tenant.Get(ctx, tenantID); err != nil {
		return initialization.Result{}, fmt.Errorf("load industrial template tenant: %w", err)
	}
	var rows entsql.Rows
	if err := driver.Query(ctx, `SELECT last_applied_values, manifest_checksum FROM initialization_managed_records
		WHERE scope_type = 'tenant' AND scope_id = $1 AND component = $2 AND source_key = $2`,
		[]any{tenantID, industrialComponent}, &rows); err != nil {
		return initialization.Result{}, err
	}
	var data []byte
	var previousChecksum string
	if rows.Next() {
		err = rows.Scan(&data, &previousChecksum)
	}
	if err == nil {
		err = rows.Err()
	}
	closeErr := rows.Close()
	if err != nil {
		return initialization.Result{}, err
	}
	if closeErr != nil {
		return initialization.Result{}, closeErr
	}

	var state industrialInstallation
	switch {
	case len(data) == 0 && i.disable:
		return initialization.Result{}, fmt.Errorf("industrial template is not installed")
	case len(data) == 0:
		state, err = i.install(ctx, client, tenantID)
	default:
		if err = json.Unmarshal(data, &state); err == nil {
			if state.Version == i.version && previousChecksum != i.checksum {
				return initialization.Result{}, fmt.Errorf("industrial template %s manifest changed without a version increment", i.version)
			}
			err = i.update(ctx, client, tenantID, &state)
		}
	}
	if err != nil {
		return initialization.Result{}, err
	}
	return initialization.Result{Summary: map[string]any{
		"version": state.Version, "ticketTypeId": state.TicketTypeID,
		"ticketFingerprint": state.TicketFingerprint, "disabled": state.Disabled,
	}}, nil
}

func (i *industrialTemplate) Verify(ctx context.Context, scope initialization.Scope, _ initialization.Plan) error {
	_, err := i.seeder.client.TicketType.Query().
		Where(tickettype.TenantIDEQ(scope.ID), tickettype.CodeEQ(industrialTicketCode)).Only(ctx)
	return err
}

func (i *industrialTemplate) update(ctx context.Context, client *ent.Client, tenantID int, state *industrialInstallation) error {
	ticket, err := client.TicketType.Query().Where(tickettype.IDEQ(state.TicketTypeID), tickettype.TenantIDEQ(int64(tenantID))).Only(ctx)
	if err != nil {
		return err
	}
	fingerprint, err := industrialTicketFingerprint(*ticket)
	if err != nil {
		return err
	}
	if !semver.IsValid("v"+state.Version) || semver.Compare("v"+state.Version, "v"+i.version) > 0 {
		return fmt.Errorf("industrial template version %q cannot be replaced by %s", state.Version, i.version)
	}
	status := "active"
	if i.disable {
		status = "inactive"
	}
	if i.disable && state.Version != i.version {
		return fmt.Errorf("install template version %s before disabling it", i.version)
	}
	if state.Disabled == i.disable && state.Version == i.version && ticket.Status == status {
		return nil
	}
	if state.TicketFingerprint != fingerprint {
		return fmt.Errorf("industrial ticket type was customized; preserve it and resolve the conflict before changing the template")
	}
	update := ticket.Update().Where(tickettype.TenantIDEQ(int64(tenantID)), tickettype.UpdatedAtEQ(ticket.UpdatedAt)).SetStatus(status).SetUpdatedAt(time.Now())
	if !i.disable && state.Version != i.version {
		update.SetCustomFields(i.fields)
	}
	ticket, err = update.Save(ctx)
	if err != nil {
		return fmt.Errorf("update industrial ticket type: %w", err)
	}
	state.TicketFingerprint, err = industrialTicketFingerprint(*ticket)
	state.Disabled = i.disable
	if !i.disable {
		state.Version = i.version
	}
	return err
}

func (i *industrialTemplate) install(ctx context.Context, client *ent.Client, tenantID int) (industrialInstallation, error) {
	creator, err := i.seeder.withClient(client).baselineCreator(ctx, tenantID)
	if err != nil {
		return industrialInstallation{}, err
	}

	// A pre-existing object can carry entirely different business rules.
	// Abort the install transaction before adopting any tenant-owned object.
	ciExists, err := client.CIType.Query().Where(citype.TenantIDEQ(tenantID), citype.NameEQ(industrialCIName)).Exist(ctx)
	if err != nil {
		return industrialInstallation{}, err
	}
	typeExists, err := client.TicketType.Query().Where(tickettype.TenantIDEQ(int64(tenantID)), tickettype.CodeEQ(industrialTicketCode)).Exist(ctx)
	if err != nil {
		return industrialInstallation{}, err
	}
	flowExists, err := client.ProcessDefinition.Query().Where(processdefinition.TenantIDEQ(tenantID), processdefinition.KeyEQ(industrialTicketCode)).Exist(ctx)
	if err != nil {
		return industrialInstallation{}, err
	}
	if ciExists || typeExists || flowExists {
		return industrialInstallation{}, fmt.Errorf("industrial template conflicts with an existing CI type, ticket type or workflow")
	}
	if err := client.CIType.Create().SetTenantID(tenantID).SetName(industrialCIName).
		SetDescription("工业售后和维修服务管理设备").Exec(ctx); err != nil {
		return industrialInstallation{}, fmt.Errorf("install industrial CI type: %w", err)
	}
	if err := installIndustrialRoles(ctx, client, tenantID); err != nil {
		return industrialInstallation{}, err
	}
	deployment := services.NewBPMNDeploymentService(client)
	if _, err := deployment.DeployProcessDefinition(ctx, &services.DeployProcessDefinitionRequest{
		Name: "工业设备维修", Description: "工业服务模板的维修与验收流程", BPMNXML: string(i.xml), TenantID: tenantID,
	}); err != nil {
		return industrialInstallation{}, fmt.Errorf("install industrial workflow: %w", err)
	}
	ticket, err := client.TicketType.Create().SetTenantID(int64(tenantID)).SetCreatedBy(int64(creator.ID)).
		SetCode(industrialTicketCode).SetName("工业设备维修").SetWorkflowDefinitionKey(industrialTicketCode).
		SetDescription("工业设备报修、维修与验收").SetIcon("Tool").SetColor("#2563eb").
		SetCustomFields(i.fields).SetApprovalChain([]any{}).SetAssignmentRules([]any{}).
		SetNotificationConfig(map[string]any{}).SetPermissionConfig(map[string]any{}).
		SetCreatedAt(time.Now()).SetUpdatedAt(time.Now()).Save(ctx)
	if err != nil {
		return industrialInstallation{}, fmt.Errorf("install industrial ticket type: %w", err)
	}
	fingerprint, err := industrialTicketFingerprint(*ticket)
	return industrialInstallation{Version: i.version, TicketTypeID: ticket.ID, TicketFingerprint: fingerprint}, err
}

func installIndustrialRoles(ctx context.Context, client *ent.Client, tenantID int) error {
	for _, definition := range industrialRoles {
		exists, err := client.Role.Query().Where(role.TenantIDEQ(tenantID), role.CodeEQ(definition.Code)).Exist(ctx)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("industrial role %s already exists", definition.Code)
		}
		shadowed, err := client.Group.Query().Where(group.TenantIDEQ(tenantID), group.NameEQ(definition.Code)).Exist(ctx)
		if err != nil {
			return err
		}
		if shadowed {
			return fmt.Errorf("industrial role %s conflicts with an existing workflow group", definition.Code)
		}
		permissions, err := client.Permission.Query().Where(permission.TenantIDEQ(tenantID), permission.CodeIn(definition.Permissions...)).All(ctx)
		if err != nil {
			return err
		}
		permissionIDs := make(map[string]int, len(permissions))
		for _, p := range permissions {
			if _, duplicate := permissionIDs[p.Code]; duplicate {
				return fmt.Errorf("duplicate tenant permission %s", p.Code)
			}
			permissionIDs[p.Code] = p.ID
		}
		if len(permissionIDs) != len(definition.Permissions) {
			return fmt.Errorf("tenant permission catalog is incomplete for %s", definition.Code)
		}
		created, err := client.Role.Create().SetTenantID(tenantID).SetCode(definition.Code).SetName(definition.Name).
			SetDataScope(role.DataScopeOwner).Save(ctx)
		if err != nil {
			return fmt.Errorf("install role %s: %w", definition.Code, err)
		}
		for _, code := range definition.Permissions {
			if err := client.RolePermission.Create().SetTenantID(tenantID).SetRoleID(created.ID).SetPermissionID(permissionIDs[code]).Exec(ctx); err != nil {
				return fmt.Errorf("grant industrial role %s: %w", definition.Code, err)
			}
		}
	}
	return nil
}
