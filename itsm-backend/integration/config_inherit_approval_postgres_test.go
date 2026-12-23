package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/auditlog"
	"itsm-backend/ent/domainconfig"
	"itsm-backend/ent/enttest"
	services "itsm-backend/internal/services"
	ticketrepo "itsm-backend/repository/ticket"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

// QA-0386 真实 PostgreSQL 验收：字段级配置来源解释（global → tenant →
// department 祖先链 → team）与审批策略真实业务消费链路。
//
// SQLite 单测已覆盖语义；本守卫补齐 QA-0386 遗留的 NOT_RUN 项：
//   - 真实 PG 上 JSONB 配置的字段级来源（value/scope/configId/version/
//     inherited/overridden/inheritancePath）与 override/extend/inherit/脏记录语义；
//   - 真实 TicketService.CreateTicket → ApprovalService.TriggerApproval 链路消费
//     有效配置并写审计（来源与版本可追溯）；
//   - 真实 PG 并发写入的乐观锁 CAS（版本不丢更新、值/描述不被撕裂）；
//   - 跨租组织作用域拒绝与来源不可见。
//
// 未设置 ITSM_QA0386_CONFIG_DSN 时明确 SKIP（BLOCKED），且仅允许连接
// `itsm_init_test_` 前缀的隔离测试库，避免误连生产/共享库。

const qa0386ConfigKey = "incident"

func qa0386PGDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_QA0386_CONFIG_DSN")
	if dsn == "" {
		t.Skip("ITSM_QA0386_CONFIG_DSN not set: real PostgreSQL config-inheritance closure is BLOCKED")
	}
	parsed, err := url.Parse(dsn)
	require.NoError(t, err, "ITSM_QA0386_CONFIG_DSN 必须可解析")
	dbName := strings.TrimPrefix(parsed.Path, "/")
	require.True(t, strings.HasPrefix(dbName, "itsm_init_test_"),
		"QA-0386 PostgreSQL guard 只允许连接 itsm_init_test_ 前缀的隔离测试库，当前=%q", dbName)
	return dsn
}

func newQA0386PGClient(t *testing.T) (*ent.Client, context.Context, *zap.SugaredLogger) {
	t.Helper()
	dsn := qa0386PGDSN(t)
	client := enttest.Open(t, "postgres", dsn)
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()
	return client, ctx, logger
}

// resetQA0386ApprovalConfig 清掉本守卫使用的 approval_workflow/incident 配置，
// 保证同一隔离库重复执行时全局/租户作用域不残留上一轮夹具。
func resetQA0386ApprovalConfig(t *testing.T, client *ent.Client, ctx context.Context) {
	t.Helper()
	_, err := client.DomainConfig.Delete().
		Where(
			domainconfig.ConfigTypeEQ(services.ApprovalPolicyConfigType),
			domainconfig.ConfigKeyEQ(qa0386ConfigKey),
		).
		Exec(ctx)
	require.NoError(t, err)
}

func seedQA0386Tenant(t *testing.T, client *ent.Client, ctx context.Context, suffix string) *ent.Tenant {
	t.Helper()
	row, err := client.Tenant.Create().
		SetName("QA0386 PG Tenant " + suffix).
		SetCode("qa0386-pg-" + suffix).
		SetStatus("active").
		SetType("internal").
		SetBillingEnabled(false).
		Save(ctx)
	require.NoError(t, err)
	return row
}

func seedQA0386Dept(t *testing.T, client *ent.Client, ctx context.Context, tenantID int, name string, parentID int) *ent.Department {
	t.Helper()
	create := client.Department.Create().
		SetName("qa0386-" + name).
		SetCode("qa0386-" + name).
		SetTenantID(tenantID)
	if parentID > 0 {
		create = create.SetParentID(parentID)
	}
	row, err := create.Save(ctx)
	require.NoError(t, err)
	return row
}

func seedQA0386Team(t *testing.T, client *ent.Client, ctx context.Context, tenantID int, name string) *ent.Team {
	t.Helper()
	row, err := client.Team.Create().
		SetName("qa0386-" + name).
		SetCode("qa0386-" + name).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return row
}

func seedQA0386User(t *testing.T, client *ent.Client, ctx context.Context, tenantID, departmentID int, suffix string) *ent.User {
	t.Helper()
	row, err := client.User.Create().
		SetUsername("qa0386-pg-user-" + suffix).
		SetEmail("qa0386-pg-" + suffix + "@example.test").
		SetName("QA0386 PG User " + suffix).
		SetPasswordHash("hashed").
		SetRole("end_user").
		SetActive(true).
		SetTenantID(tenantID).
		SetDepartmentID(departmentID).
		Save(ctx)
	require.NoError(t, err)
	return row
}

func seedQA0386ApprovalWorkflow(t *testing.T, client *ent.Client, ctx context.Context, tenantID int) {
	t.Helper()
	_, err := client.ApprovalWorkflow.Create().
		SetName("QA0386 Policy Workflow").
		SetTicketType(qa0386ConfigKey).
		SetPriority("medium").
		SetIsActive(true).
		SetTenantID(tenantID).
		SetNodes([]map[string]interface{}{{
			"level":        1,
			"name":         "L1",
			"approverType": "role",
			"approverIds":  []int{1},
			"approvalMode": "any",
		}}).
		Save(ctx)
	require.NoError(t, err)
}

func createQA0386ConfigRow(
	t *testing.T,
	client *ent.Client,
	ctx context.Context,
	tenantID, departmentID, teamID int,
	value map[string]interface{},
	mode string,
) *ent.DomainConfig {
	t.Helper()
	row, err := client.DomainConfig.Create().
		SetConfigType(services.ApprovalPolicyConfigType).
		SetConfigKey(qa0386ConfigKey).
		SetConfigValue(value).
		SetInheritMode(mode).
		SetTenantID(tenantID).
		SetDepartmentID(departmentID).
		SetTeamID(teamID).
		SetIsActive(true).
		Save(ctx)
	require.NoError(t, err)
	return row
}

func getQA0386ConfigRow(t *testing.T, client *ent.Client, ctx context.Context, tenantID, departmentID, teamID int) *ent.DomainConfig {
	t.Helper()
	row, err := client.DomainConfig.Query().
		Where(
			domainconfig.TenantIDEQ(tenantID),
			domainconfig.DepartmentIDEQ(departmentID),
			domainconfig.TeamIDEQ(teamID),
			domainconfig.ConfigTypeEQ(services.ApprovalPolicyConfigType),
			domainconfig.ConfigKeyEQ(qa0386ConfigKey),
		).
		Only(ctx)
	require.NoError(t, err)
	return row
}

func requireQA0386FieldSource(t *testing.T, resolved *dto.ResolvedConfig, path string) dto.ConfigFieldSource {
	t.Helper()
	require.NotNil(t, resolved)
	require.NotNil(t, resolved.FieldSources, "fieldSources 必须存在")
	source, ok := resolved.FieldSources[path]
	require.True(t, ok, "缺少字段来源: %s（现有: %v）", path, resolved.FieldSources)
	return source
}

func createQA0386TicketViaService(t *testing.T, ticketSvc *services.TicketService, ctx context.Context, tenantID, requesterID int, title string) *ticketrepo.Ticket {
	t.Helper()
	created, err := ticketSvc.CreateTicket(ctx, &dto.CreateTicketRequest{
		Title:       title,
		Description: "QA-0386 PostgreSQL approval policy closure",
		Priority:    "medium",
		Type:        qa0386ConfigKey,
		RequesterID: requesterID,
	}, tenantID)
	require.NoError(t, err)
	require.NotNil(t, created)
	return created
}

func latestQA0386ApprovalPolicyAudit(t *testing.T, client *ent.Client, ctx context.Context, tenantID, ticketID int) map[string]interface{} {
	t.Helper()
	row, err := client.AuditLog.Query().
		Where(
			auditlog.TenantIDEQ(tenantID),
			auditlog.ActionEQ("approval_config_evaluated"),
			auditlog.ResourceEQ(fmt.Sprintf("ticket:%d", ticketID)),
		).
		Order(ent.Desc(auditlog.FieldID)).
		First(ctx)
	require.NoError(t, err, "必须写入审批配置策略审计")
	require.NotNil(t, row.RequestBody)
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(*row.RequestBody), &body))
	return body
}

// 字段级来源解释：真实 PG JSONB 配置上的五级继承链、字段级部分继承、
// 记录存在但不提供值的 inherit 记录、非法模式脏记录、软删组织与非法作用域。
func TestQA0386_PostgresFieldSourcesExplainInheritanceChain(t *testing.T) {
	client, ctx, logger := newQA0386PGClient(t)
	resetQA0386ApprovalConfig(t, client, ctx)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	tenant := seedQA0386Tenant(t, client, ctx, "chain-"+suffix)
	root := seedQA0386Dept(t, client, ctx, tenant.ID, "root-"+suffix, 0)
	child := seedQA0386Dept(t, client, ctx, tenant.ID, "child-"+suffix, root.ID)
	teamRow := seedQA0386Team(t, client, ctx, tenant.ID, "team-"+suffix)
	ghostDept := seedQA0386Dept(t, client, ctx, tenant.ID, "ghost-"+suffix, 0)
	dirtyDept := seedQA0386Dept(t, client, ctx, tenant.ID, "dirty-"+suffix, 0)
	softDeletedDept := seedQA0386Dept(t, client, ctx, tenant.ID, "deleted-"+suffix, 0)

	configSvc := services.NewConfigInheritanceService(client, logger)

	globalRow := createQA0386ConfigRow(t, client, ctx, 0, 0, 0, map[string]interface{}{
		"approval_required": false,
		"shared":            "global",
		"policy":            map[string]interface{}{"sla_hours": 24, "escalate": true},
	}, dto.InheritModeOverride)

	require.NoError(t, configSvc.SetConfig(ctx, tenant.ID, 0, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{
			"approval_required": true,
			"shared":            "tenant",
			"policy":            map[string]interface{}{"sla_hours": 8},
		}, dto.InheritModeExtend, "tenant override"))
	tenantRow := getQA0386ConfigRow(t, client, ctx, tenant.ID, 0, 0)

	require.NoError(t, configSvc.SetConfig(ctx, tenant.ID, root.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"policy": map[string]interface{}{"escalate": false}}, dto.InheritModeExtend, "root"))
	rootRow := getQA0386ConfigRow(t, client, ctx, tenant.ID, root.ID, 0)

	require.NoError(t, configSvc.SetConfig(ctx, tenant.ID, child.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"policy": map[string]interface{}{"sla_hours": 4}}, dto.InheritModeExtend, "child"))
	childRow := getQA0386ConfigRow(t, client, ctx, tenant.ID, child.ID, 0)

	require.NoError(t, configSvc.SetConfig(ctx, tenant.ID, child.ID, teamRow.ID, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"approval_required": false, "teamOnly": "yes"}, dto.InheritModeExtend, "team"))
	teamConfigRow := getQA0386ConfigRow(t, client, ctx, tenant.ID, child.ID, teamRow.ID)

	// 1) 团队作用域：五级链上每个字段都能解释真实来源。
	resolved, err := configSvc.GetEffectiveConfig(ctx, tenant.ID, child.ID, teamRow.ID, services.ApprovalPolicyConfigType, qa0386ConfigKey)
	require.NoError(t, err)
	require.NotNil(t, resolved)

	assert.Equal(t, false, resolved.Value["approval_required"])
	assert.Equal(t, "tenant", resolved.Value["shared"])
	assert.Equal(t, "yes", resolved.Value["teamOnly"])
	policyValue, ok := resolved.Value["policy"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, float64(4), policyValue["sla_hours"])
	assert.Equal(t, false, policyValue["escalate"])

	approval := requireQA0386FieldSource(t, resolved, "approval_required")
	assert.Equal(t, false, approval.Value)
	assert.Equal(t, "team", approval.SourceScope)
	assert.Equal(t, teamConfigRow.ID, approval.SourceConfigID)
	assert.Equal(t, teamConfigRow.Version, approval.SourceVersion)
	assert.False(t, approval.Inherited, "团队作用域自身提供的字段不算继承")
	assert.True(t, approval.Overridden, "覆盖了租户级 true")
	assert.Equal(t, []string{
		"global",
		"tenant",
		fmt.Sprintf("department:%d", root.ID),
		fmt.Sprintf("department:%d", child.ID),
		fmt.Sprintf("team:%d", teamRow.ID),
	}, approval.InheritancePath)

	slaHours := requireQA0386FieldSource(t, resolved, "policy.sla_hours")
	assert.Equal(t, float64(4), slaHours.Value)
	assert.Equal(t, "department", slaHours.SourceScope)
	assert.Equal(t, childRow.ID, slaHours.SourceConfigID)
	assert.Equal(t, childRow.Version, slaHours.SourceVersion)
	assert.True(t, slaHours.Inherited, "团队查询时部门提供的字段属于继承")
	assert.True(t, slaHours.Overridden)
	assert.Equal(t, []string{
		"global",
		"tenant",
		fmt.Sprintf("department:%d", root.ID),
		fmt.Sprintf("department:%d", child.ID),
	}, slaHours.InheritancePath)

	escalate := requireQA0386FieldSource(t, resolved, "policy.escalate")
	assert.Equal(t, false, escalate.Value)
	assert.Equal(t, "department", escalate.SourceScope)
	assert.Equal(t, rootRow.ID, escalate.SourceConfigID)
	assert.Equal(t, rootRow.Version, escalate.SourceVersion)
	assert.True(t, escalate.Inherited)
	assert.True(t, escalate.Overridden)
	assert.Equal(t, []string{
		"global",
		"tenant",
		fmt.Sprintf("department:%d", root.ID),
	}, escalate.InheritancePath)

	shared := requireQA0386FieldSource(t, resolved, "shared")
	assert.Equal(t, "tenant", shared.Value)
	assert.Equal(t, "tenant", shared.SourceScope)
	assert.Equal(t, tenantRow.ID, shared.SourceConfigID)
	assert.Equal(t, tenantRow.Version, shared.SourceVersion)
	assert.True(t, shared.Inherited)
	assert.True(t, shared.Overridden)
	assert.Equal(t, []string{"global", "tenant"}, shared.InheritancePath)

	teamOnly := requireQA0386FieldSource(t, resolved, "teamOnly")
	assert.Equal(t, "yes", teamOnly.Value)
	assert.Equal(t, "team", teamOnly.SourceScope)
	assert.Equal(t, teamConfigRow.ID, teamOnly.SourceConfigID)
	assert.False(t, teamOnly.Inherited)
	assert.False(t, teamOnly.Overridden, "父级从未定义该字段，不属于覆盖")
	assert.Equal(t, approval.InheritancePath, teamOnly.InheritancePath)

	// 2) 部门作用域查询：团队记录不参与，approval_required 回到租户级来源。
	deptResolved, err := configSvc.GetEffectiveConfig(ctx, tenant.ID, child.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey)
	require.NoError(t, err)
	_, hasTeamOnly := deptResolved.FieldSources["teamOnly"]
	assert.False(t, hasTeamOnly, "部门查询不得出现团队字段")
	deptApproval := requireQA0386FieldSource(t, deptResolved, "approval_required")
	assert.Equal(t, true, deptApproval.Value)
	assert.Equal(t, "tenant", deptApproval.SourceScope)
	assert.Equal(t, tenantRow.ID, deptApproval.SourceConfigID)
	assert.True(t, deptApproval.Inherited)
	assert.True(t, deptApproval.Overridden, "租户级 true 覆盖了全局 false")
	assert.Equal(t, []string{"global", "tenant"}, deptApproval.InheritancePath)

	// 3) 配置记录存在但 inheritMode=inherit：不提供字段，不能成为来源。
	require.NoError(t, configSvc.SetConfig(ctx, tenant.ID, ghostDept.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"ghost": true, "approval_required": false}, dto.InheritModeInherit, "ghost inherit record"))
	ghostRow := getQA0386ConfigRow(t, client, ctx, tenant.ID, ghostDept.ID, 0)
	ghostResolved, err := configSvc.GetEffectiveConfig(ctx, tenant.ID, ghostDept.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey)
	require.NoError(t, err)
	_, hasGhost := ghostResolved.FieldSources["ghost"]
	assert.False(t, hasGhost, "inherit 记录不得提供字段")
	ghostApproval := requireQA0386FieldSource(t, ghostResolved, "approval_required")
	assert.Equal(t, "tenant", ghostApproval.SourceScope)
	assert.Equal(t, tenantRow.ID, ghostApproval.SourceConfigID)
	assert.NotEqual(t, ghostRow.ID, ghostApproval.SourceConfigID, "记录存在≠它提供了最终字段值")
	assert.Equal(t, true, ghostApproval.Value)

	// 4) 历史脏配置（未知 inheritMode）不能进入来源解释，也不能让解析报错。
	dirtyRow := createQA0386ConfigRow(t, client, ctx, tenant.ID, dirtyDept.ID, 0,
		map[string]interface{}{"dirty": true, "approval_required": false}, "bogus_mode")
	dirtyResolved, err := configSvc.GetEffectiveConfig(ctx, tenant.ID, dirtyDept.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey)
	require.NoError(t, err)
	_, hasDirty := dirtyResolved.FieldSources["dirty"]
	assert.False(t, hasDirty, "脏配置不得提供字段")
	dirtyApproval := requireQA0386FieldSource(t, dirtyResolved, "approval_required")
	assert.Equal(t, "tenant", dirtyApproval.SourceScope)
	assert.NotEqual(t, dirtyRow.ID, dirtyApproval.SourceConfigID)
	assert.Equal(t, true, dirtyApproval.Value)

	// 5) 软删组织不进入继承链；写入口拒绝已删除组织。
	deletedRow := createQA0386ConfigRow(t, client, ctx, tenant.ID, softDeletedDept.ID, 0,
		map[string]interface{}{"deletedOnly": true, "approval_required": false}, dto.InheritModeOverride)
	require.NoError(t, client.Department.UpdateOneID(softDeletedDept.ID).SetDeletedAt(time.Now()).Exec(ctx))
	deletedResolved, err := configSvc.GetEffectiveConfig(ctx, tenant.ID, softDeletedDept.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey)
	require.NoError(t, err)
	_, hasDeletedOnly := deletedResolved.FieldSources["deletedOnly"]
	assert.False(t, hasDeletedOnly, "软删部门的配置不得进入继承链")
	deletedApproval := requireQA0386FieldSource(t, deletedResolved, "approval_required")
	assert.Equal(t, "tenant", deletedApproval.SourceScope)
	assert.NotEqual(t, deletedRow.ID, deletedApproval.SourceConfigID)
	assert.Equal(t, true, deletedApproval.Value)

	err = configSvc.SetConfig(ctx, tenant.ID, softDeletedDept.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"approval_required": false}, dto.InheritModeOverride, "deleted dept")
	require.Error(t, err, "软删部门不得作为配置作用域写入")

	// 6) 非法作用域写入被拒绝：负数 ID、不存在部门、非法继承模式。
	require.Error(t, configSvc.SetConfig(ctx, tenant.ID, -1, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"approval_required": false}, dto.InheritModeOverride, "negative dept"))
	require.Error(t, configSvc.SetConfig(ctx, tenant.ID, 0, -1, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"approval_required": false}, dto.InheritModeOverride, "negative team"))
	require.Error(t, configSvc.SetConfig(ctx, tenant.ID, 999999, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"approval_required": false}, dto.InheritModeOverride, "missing dept"))
	require.Error(t, configSvc.SetConfig(ctx, tenant.ID, 0, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"approval_required": false}, "bogus", "invalid mode"))

	_ = globalRow
}

// 审批策略真实业务消费闭环：真实 TicketService.CreateTicket → ApprovalService
// 读取有效配置 → 审计记录来源/版本；全局变更传播、部门覆盖隔离、恢复继承、
// 跨租组织拒绝写入且不参与继承、运行时值与有效配置字段来源一致。
func TestQA0386_PostgresApprovalConsumerClosedLoop(t *testing.T) {
	client, ctx, logger := newQA0386PGClient(t)
	resetQA0386ApprovalConfig(t, client, ctx)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	tenantA := seedQA0386Tenant(t, client, ctx, "consumer-a-"+suffix)
	tenantB := seedQA0386Tenant(t, client, ctx, "consumer-b-"+suffix)
	deptA1 := seedQA0386Dept(t, client, ctx, tenantA.ID, "a1-"+suffix, 0)
	deptA2 := seedQA0386Dept(t, client, ctx, tenantA.ID, "a2-"+suffix, 0)
	deptB := seedQA0386Dept(t, client, ctx, tenantB.ID, "b-"+suffix, 0)
	userA1 := seedQA0386User(t, client, ctx, tenantA.ID, deptA1.ID, "a1-"+suffix)
	userA2 := seedQA0386User(t, client, ctx, tenantA.ID, deptA2.ID, "a2-"+suffix)
	seedQA0386ApprovalWorkflow(t, client, ctx, tenantA.ID)

	configSvc := services.NewConfigInheritanceService(client, logger)
	approvalSvc := services.NewApprovalService(client, logger)
	approvalSvc.SetConfigResolver(configSvc)
	ticketSvc := services.NewTicketService(&services.TicketServiceConfig{
		Repository:      ticketrepo.NewEntRepository(client, logger),
		Client:          client,
		Logger:          logger,
		ApprovalService: approvalSvc,
	})

	globalRow := createQA0386ConfigRow(t, client, ctx, 0, 0, 0,
		map[string]interface{}{"approval_required": false}, dto.InheritModeOverride)
	require.Equal(t, 1, globalRow.Version)

	// 1) 无部门覆盖的 A2：继承全局 false → 跳过审批，审计记录 global v1。
	ticketA2v1 := createQA0386TicketViaService(t, ticketSvc, ctx, tenantA.ID, userA2.ID, "QA0386 PG A2 v1")
	audit := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenantA.ID, ticketA2v1.ID)
	assert.Equal(t, "skip_by_config", audit["decision"])
	assert.Equal(t, "global", audit["sourceScope"])
	assert.Equal(t, float64(globalRow.ID), audit["sourceConfigId"])
	assert.Equal(t, float64(1), audit["sourceVersion"])
	assert.Equal(t, true, audit["inherited"])

	// 2) 修改全局配置为 true 并推进版本到 2：下级继承配置随之变化。
	affected, err := client.DomainConfig.Update().
		Where(domainconfig.IDEQ(globalRow.ID), domainconfig.VersionEQ(1)).
		SetConfigValue(map[string]interface{}{"approval_required": true}).
		SetVersion(2).
		Save(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, affected)

	ticketA2v2 := createQA0386TicketViaService(t, ticketSvc, ctx, tenantA.ID, userA2.ID, "QA0386 PG A2 v2")
	audit = latestQA0386ApprovalPolicyAudit(t, client, ctx, tenantA.ID, ticketA2v2.ID)
	assert.Equal(t, "require_by_config", audit["decision"])
	assert.Equal(t, "global", audit["sourceScope"])
	assert.Equal(t, float64(2), audit["sourceVersion"])
	assert.Equal(t, true, audit["inherited"])

	// 3) 部门 A1 覆盖 false：只影响 A1，不影响 A2。
	require.NoError(t, configSvc.SetConfig(ctx, tenantA.ID, deptA1.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"approval_required": false}, dto.InheritModeOverride, "部门豁免"))
	deptRow := getQA0386ConfigRow(t, client, ctx, tenantA.ID, deptA1.ID, 0)

	ticketA1 := createQA0386TicketViaService(t, ticketSvc, ctx, tenantA.ID, userA1.ID, "QA0386 PG A1 override")
	audit = latestQA0386ApprovalPolicyAudit(t, client, ctx, tenantA.ID, ticketA1.ID)
	assert.Equal(t, "skip_by_config", audit["decision"])
	assert.Equal(t, "department", audit["sourceScope"])
	assert.Equal(t, float64(deptRow.ID), audit["sourceConfigId"])
	assert.Equal(t, float64(deptRow.Version), audit["sourceVersion"])
	assert.Equal(t, false, audit["inherited"])
	assert.Equal(t, true, audit["overridden"])
	assert.Equal(t, []interface{}{"global", "tenant", fmt.Sprintf("department:%d", deptA1.ID)}, audit["inheritancePath"])

	ticketA2v3 := createQA0386TicketViaService(t, ticketSvc, ctx, tenantA.ID, userA2.ID, "QA0386 PG A2 unaffected")
	audit = latestQA0386ApprovalPolicyAudit(t, client, ctx, tenantA.ID, ticketA2v3.ID)
	assert.Equal(t, "require_by_config", audit["decision"], "部门 A1 的覆盖不得影响部门 A2")
	assert.Equal(t, "global", audit["sourceScope"])
	assert.Equal(t, float64(2), audit["sourceVersion"])

	// 4) 恢复继承：A1 重新读取全局 v2（true → require）。
	require.NoError(t, configSvc.SetConfig(ctx, tenantA.ID, deptA1.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"approval_required": false}, dto.InheritModeInherit, "恢复继承"))
	restoredRow := getQA0386ConfigRow(t, client, ctx, tenantA.ID, deptA1.ID, 0)
	assert.Equal(t, deptRow.Version+1, restoredRow.Version)

	ticketA1Restored := createQA0386TicketViaService(t, ticketSvc, ctx, tenantA.ID, userA1.ID, "QA0386 PG A1 restored")
	audit = latestQA0386ApprovalPolicyAudit(t, client, ctx, tenantA.ID, ticketA1Restored.ID)
	assert.Equal(t, "require_by_config", audit["decision"], "恢复继承后应重新读取上级配置")
	assert.Equal(t, "global", audit["sourceScope"])
	assert.Equal(t, float64(2), audit["sourceVersion"])
	assert.Equal(t, true, audit["inherited"])

	// 5) 业务运行时使用的值与最终有效配置的字段来源完全一致。
	effective, err := configSvc.GetEffectiveConfig(ctx, tenantA.ID, deptA1.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey)
	require.NoError(t, err)
	field := requireQA0386FieldSource(t, effective, "approval_required")
	assert.Equal(t, field.Value, audit["approvalRequired"])
	assert.Equal(t, field.SourceScope, audit["sourceScope"])
	assert.Equal(t, float64(field.SourceConfigID), audit["sourceConfigId"])
	assert.Equal(t, float64(field.SourceVersion), audit["sourceVersion"])
	assert.Equal(t, field.Inherited, audit["inherited"])
	assert.Equal(t, field.Overridden, audit["overridden"])
	assert.Equal(t, "approval_workflow", audit["configType"])
	assert.Equal(t, qa0386ConfigKey, audit["configKey"])

	// 6) 跨租组织不能写入配置，也不能参与本租继承。
	foreignRow := createQA0386ConfigRow(t, client, ctx, tenantB.ID, deptB.ID, 0,
		map[string]interface{}{"approval_required": false, "tenantBOnly": true}, dto.InheritModeOverride)
	err = configSvc.SetConfig(ctx, tenantA.ID, deptB.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
		map[string]interface{}{"approval_required": false}, dto.InheritModeOverride, "cross-tenant dept")
	require.Error(t, err, "跨租部门作用域写入必须被拒绝")
	assert.Contains(t, err.Error(), "部门不存在或不属于当前租户")

	foreignEffective, err := configSvc.GetEffectiveConfig(ctx, tenantA.ID, deptB.ID, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey)
	require.NoError(t, err)
	_, leaked := foreignEffective.FieldSources["tenantBOnly"]
	assert.False(t, leaked, "他租字段不得进入本租有效配置")
	foreignApproval := requireQA0386FieldSource(t, foreignEffective, "approval_required")
	assert.Equal(t, "global", foreignApproval.SourceScope)
	assert.Equal(t, globalRow.ID, foreignApproval.SourceConfigID)
	assert.NotEqual(t, foreignRow.ID, foreignApproval.SourceConfigID)

	// 7) 调用方传入被篡改的他租部门/团队 ID：作用域仍取工单/申请人可信归属，
	// 审计不暴露他租配置 ID。
	records, err := approvalSvc.TriggerApproval(ctx, &services.ApprovalTriggerRequest{
		TicketID:     ticketA2v3.ID,
		TicketNumber: ticketA2v3.TicketNumber,
		TicketTitle:  ticketA2v3.Title,
		TicketType:   qa0386ConfigKey,
		Priority:     "medium",
		RequesterID:  userA2.ID,
		TenantID:     tenantA.ID,
		DepartmentID: deptB.ID,
		TeamID:       99999,
	})
	require.NoError(t, err)
	assert.Empty(t, records)
	tamperedAudit := latestQA0386ApprovalPolicyAudit(t, client, ctx, tenantA.ID, ticketA2v3.ID)
	assert.Equal(t, "require_by_config", tamperedAudit["decision"], "他租部门配置不得让本租工单跳过审批")
	assert.Equal(t, "global", tamperedAudit["sourceScope"])
	assert.NotEqual(t, float64(foreignRow.ID), tamperedAudit["sourceConfigId"])
	assert.NotEqual(t, float64(foreignRow.ID), tamperedAudit["configVersion"])
	assert.NotEqual(t, "department", tamperedAudit["sourceScope"])
}

// 真实 PostgreSQL 并发写入：乐观锁 CAS 不丢版本、不撕裂值与描述、
// 并发读始终得到有效配置。
func TestQA0386_PostgresConcurrentConfigWritesKeepVersions(t *testing.T) {
	client, ctx, logger := newQA0386PGClient(t)
	resetQA0386ApprovalConfig(t, client, ctx)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	tenant := seedQA0386Tenant(t, client, ctx, "concurrent-"+suffix)
	configSvc := services.NewConfigInheritanceService(client, logger)

	const writers = 4
	var createWG sync.WaitGroup
	createErrs := make(chan error, writers)
	start := make(chan struct{})
	for i := 0; i < writers; i++ {
		createWG.Add(1)
		go func(idx int) {
			defer createWG.Done()
			<-start
			createErrs <- configSvc.SetConfig(ctx, tenant.ID, 0, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
				map[string]interface{}{"approval_required": idx%2 == 0, "writer": idx},
				dto.InheritModeOverride, fmt.Sprintf("writer-%d", idx))
		}(i)
	}
	close(start)
	createWG.Wait()
	close(createErrs)
	for err := range createErrs {
		require.NoError(t, err, "并发创建/更新不应因重试耗尽而失败")
	}

	row := getQA0386ConfigRow(t, client, ctx, tenant.ID, 0, 0)
	assert.Equal(t, writers, row.Version, "并发创建+更新必须让版本恰好推进 writers 次，不得丢更新")

	rawWriter, ok := row.ConfigValue["writer"]
	require.True(t, ok, "最终配置值必须是某个写者的完整写入")
	writerIdx := int(rawWriter.(float64))
	assert.Equal(t, fmt.Sprintf("writer-%d", writerIdx), row.Description, "值与描述必须来自同一次写入")
	assert.Equal(t, writerIdx%2 == 0, row.ConfigValue["approval_required"])

	const updaters = 4
	const readers = 8
	const readsPerReader = 4
	var wg sync.WaitGroup
	updateErrs := make(chan error, updaters)
	readErrs := make(chan error, readers*readsPerReader)
	start2 := make(chan struct{})
	for i := 0; i < updaters; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start2
			updateErrs <- configSvc.SetConfig(ctx, tenant.ID, 0, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey,
				map[string]interface{}{"approval_required": idx%2 == 1, "writer": idx},
				dto.InheritModeOverride, fmt.Sprintf("update-%d", idx))
		}(i)
	}
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start2
			for j := 0; j < readsPerReader; j++ {
				resolved, err := configSvc.GetEffectiveConfig(ctx, tenant.ID, 0, 0, services.ApprovalPolicyConfigType, qa0386ConfigKey)
				if err != nil {
					readErrs <- err
					continue
				}
				if resolved == nil {
					readErrs <- fmt.Errorf("并发读得到空配置")
					continue
				}
				if _, ok := resolved.Value["approval_required"].(bool); !ok {
					readErrs <- fmt.Errorf("并发读得到非法 approval_required: %v", resolved.Value["approval_required"])
				}
			}
		}()
	}
	close(start2)
	wg.Wait()
	close(updateErrs)
	close(readErrs)
	for err := range updateErrs {
		require.NoError(t, err, "并发更新不应失败")
	}
	for err := range readErrs {
		require.NoError(t, err, "并发读不应失败或读到半成品")
	}

	finalRow := getQA0386ConfigRow(t, client, ctx, tenant.ID, 0, 0)
	assert.Equal(t, writers+updaters, finalRow.Version, "并发更新必须让版本恰好再推进 updaters 次")
}
