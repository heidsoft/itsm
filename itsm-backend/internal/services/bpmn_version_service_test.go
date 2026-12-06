package service

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/ent/enttest"
)

type versionFixture struct {
	svc      *BPMNVersionService
	client   interface{ Close() error }
	tenantID int
}

func setupVersionFixture(t *testing.T) versionFixture {
	t.Helper()
	client := enttest.Open(t, dialect.SQLite, testDSN())
	logger := zaptest.NewLogger(t).Sugar()
	svc := &BPMNVersionService{client: client, logger: logger}
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("Ver Tenant").SetCode("ver-test").SetDomain("ver.test").SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	// changelog.created_by 有指向 users 的外键，测试用 CreatedBy="1" 需要真实用户
	_, err = client.User.Create().
		SetUsername("version-admin").SetEmail("version-admin@test.com").SetName("版本管理员").
		SetPasswordHash("hash").SetRole("agent").SetActive(true).SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	return versionFixture{svc: svc, client: client, tenantID: tenant.ID}
}

// versionValidBPMN 生成能通过 activate lint 门禁的最小合法 BPMN（P1-10 后
// ActivateVersion 必过 validateActivatableBPMNXML：命名空间 + 起止事件 + 连线齐全）。
func versionValidBPMN(processID string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL" targetNamespace="http://test">
  <bpmn:process id="%s" name="%s" isExecutable="true">
    <bpmn:startEvent id="start_%s"/>
    <bpmn:endEvent id="end_%s"/>
    <bpmn:sequenceFlow id="flow_%s" sourceRef="start_%s" targetRef="end_%s"/>
  </bpmn:process>
</bpmn:definitions>`, processID, processID, processID, processID, processID, processID, processID)
}

func seedDefinition(t *testing.T, f versionFixture, key, version string) int {
	t.Helper()
	return seedDefinitionWithXML(t, f, key, version,
		"<definitions><process id=\"p1\" name=\"proc\"></process></definitions>")
}

func seedDefinitionWithXML(t *testing.T, f versionFixture, key, version, bpmnXML string) int {
	t.Helper()
	ctx := context.Background()
	deployment, err := f.svc.client.ProcessDeployment.Create().
		SetDeploymentID(fmt.Sprintf("DEP-%s-%s", key, version)).
		SetDeploymentName(fmt.Sprintf("%s v%s", key, version)).
		SetIsActive(true).SetTenantID(f.tenantID).
		Save(ctx)
	require.NoError(t, err)

	// "1" 是历史遗留的纯整数版本，等价于首个版本；两种写法都视为激活态夹具。
	first := version == "1" || version == "1.0.0"
	def, err := f.svc.client.ProcessDefinition.Create().
		SetKey(key).SetName(fmt.Sprintf("%s v%s", key, version)).
		SetVersion(version).
		SetIsLatest(first).SetIsActive(first).
		SetBpmnXML([]byte(bpmnXML)).
		SetDeploymentID(deployment.ID).SetTenantID(f.tenantID).
		Save(ctx)
	require.NoError(t, err)
	return def.ID
}

func TestBPMNVersion_CreateVersion_AutoIncrements(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "order_flow", "1")

	got, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
		ProcessDefinitionKey: "order_flow",
		Name:                 "Order Flow V2",
		Description:          "second version",
		BPMNXML:              "<definitions><process id=\"p2\" name=\"proc2\"><userTask id=\"t1\" name=\"task1\"/></process></definitions>",
		ChangeLog:            "added task1",
		TenantID:             f.tenantID,
		CreatedBy:            "1",
	})
	require.NoError(t, err)
	// 与设计器同一规则：major.minor.0，minor 递增。历史遗留的 "1" 解析为 1.0.0，
	// 因此下一个版本是 1.1.0 而不是纯整数 "2"。
	assert.Equal(t, "1.1.0", got.Version)
	assert.Equal(t, "order_flow", got.ProcessDefinitionKey)
	assert.Equal(t, "Order Flow V2", got.Name)
	assert.False(t, got.IsActive, "新版本默认不激活")

	got2, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
		ProcessDefinitionKey: "order_flow",
		Name:                 "Order Flow V3",
		BPMNXML:              "<definitions/>",
		TenantID:             f.tenantID,
		CreatedBy:            "1",
	})
	require.NoError(t, err)
	assert.Equal(t, "1.2.0", got2.Version)
}

func TestBPMNVersion_CreateVersion_NoExistingDefinitionFails(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	_, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
		ProcessDefinitionKey: "nonexistent_key",
		Name:                 "First",
		BPMNXML:              "<definitions/>",
		TenantID:             f.tenantID,
	})
	require.Error(t, err, "没有已有定义时 CreateVersion 应失败")
	assert.Contains(t, err.Error(), "获取当前版本失败")
}

func TestBPMNVersion_GetVersion(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "get_test", "1")

	got, err := f.svc.GetVersion(ctx, "get_test", "1", f.tenantID)
	require.NoError(t, err)
	assert.Equal(t, "1", got.Version, "版本号必须原样透传，不得归一化成主版本号")
	assert.Equal(t, "get_test", got.ProcessDefinitionKey)
	assert.Equal(t, f.tenantID, got.TenantID)
}

func TestBPMNVersion_GetVersion_NotFound(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	_, err := f.svc.GetVersion(ctx, "no_such_key", "1", f.tenantID)
	require.Error(t, err)
}

func TestBPMNVersion_GetVersion_TenantIsolation(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "tenant_test", "1")

	_, err := f.svc.GetVersion(ctx, "tenant_test", "1", f.tenantID+999)
	require.Error(t, err, "跨租户不应能读取版本")
}

func TestBPMNVersion_ListVersions(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "list_test", "1")

	for i := 0; i < 2; i++ {
		_, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
			ProcessDefinitionKey: "list_test",
			Name:                 fmt.Sprintf("list_test v%d", i+2),
			BPMNXML:              fmt.Sprintf("<definitions id=\"%d\"/>", i+2),
			TenantID:             f.tenantID,
			CreatedBy:            "1",
		})
		require.NoError(t, err)
	}

	versions, err := f.svc.ListVersions(ctx, "list_test", f.tenantID)
	require.NoError(t, err)
	assert.Len(t, versions, 3)

	assert.Positive(t, compareVersionStrings(versions[0].Version, versions[1].Version), "应按版本号降序排列")
	assert.Positive(t, compareVersionStrings(versions[1].Version, versions[2].Version))
}

func TestBPMNVersion_ListVersions_TenantIsolation(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "list_tenant", "1")

	versions, err := f.svc.ListVersions(ctx, "list_tenant", f.tenantID+999)
	require.NoError(t, err)
	assert.Empty(t, versions)
}

// P2-07：version 是字符串列，SQL 字符串 DESC 的字典序是 "9" > "2" > "10"，
// 数值感知必须返回 [10, 9, 2]。
func TestBPMNVersion_ListVersions_NumericDescending(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "numeric_order", "2")
	seedDefinition(t, f, "numeric_order", "9")
	seedDefinition(t, f, "numeric_order", "10")

	versions, err := f.svc.ListVersions(ctx, "numeric_order", f.tenantID)
	require.NoError(t, err)
	require.Len(t, versions, 3)
	got := []string{versions[0].Version, versions[1].Version, versions[2].Version}
	assert.Equal(t, []string{"10", "9", "2"}, got, "版本列表必须按数值降序，字符串 DESC 会把 9 排在 10 前")
}

// 回归：同一 key 下的 1.0.0 与 1.1.0 必须在列表里是两个不同版本号，且各自能被
// 精确寻址。此前 ProcessVersion.Version 是 int、ParseVersionNumber 只取主版本号，
// 两行都会变成 1：列表显示成两个 v1，而写路径按 "1" 精确匹配又一行都查不到。
//
// 单版本夹具对这类口径错误是盲的——只有一版时任何归一化都恰好等于自身。
func TestBPMNVersion_ListVersions_DistinguishesSemver(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinitionWithXML(t, f, "semver_key", "1.0.0", versionValidBPMN("v100"))
	seedDefinitionWithXML(t, f, "semver_key", "1.1.0", versionValidBPMN("v110"))

	versions, err := f.svc.ListVersions(ctx, "semver_key", f.tenantID)
	require.NoError(t, err)
	require.Len(t, versions, 2)
	assert.Equal(t, []string{"1.1.0", "1.0.0"}, []string{versions[0].Version, versions[1].Version},
		"两个 semver 版本必须是两个不同字符串，不能被压成同一个主版本号")

	// 写路径必须按字符串命中：1.1.0 存在，被压平后的 "1" 不存在。
	got, err := f.svc.GetVersion(ctx, "semver_key", "1.1.0", f.tenantID)
	require.NoError(t, err)
	assert.Contains(t, got.BPMNXML, "v110")

	_, err = f.svc.GetVersion(ctx, "semver_key", "1", f.tenantID)
	require.Error(t, err, "版本列存的是 1.1.0，用归一化后的 1 去查必须查不到（而不是命中别的行）")
}

// P2-07：CreateVersion 的编号必须按数值取最高版本，否则 "9"/"2.0.0" 被当成最高，
// 新版本撞出重复编号；同时编号规则必须与设计器 getNextVersionWithClient 一致。
func TestBPMNVersion_CreateVersion_UsesNumericLatest(t *testing.T) {
	tests := []struct {
		name     string
		seeded   []string
		wantNext string
	}{
		{"纯整数双位数", []string{"9", "10"}, "10.1.0"},
		{"semver 主版本双位数", []string{"2.0.0", "10.0.0"}, "10.1.0"},
		{"semver minor 双位数", []string{"1.9.0", "1.10.0"}, "1.11.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := setupVersionFixture(t)
			defer f.client.Close()
			ctx := context.Background()
			for _, v := range tt.seeded {
				seedDefinition(t, f, "num_latest", v)
			}

			got, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
				ProcessDefinitionKey: "num_latest",
				Name:                 "num_latest next",
				BPMNXML:              "<definitions/>",
				TenantID:             f.tenantID,
				CreatedBy:            "1",
			})
			require.NoError(t, err)
			assert.Equal(t, tt.wantNext, got.Version, "最高版本号必须按分段数值取（字符串 DESC 会取到 9 / 2.0.0）")
		})
	}
}

// P2-07 伴生口径：不可解析的版本行不得阻断版本生成。生成规则与设计器共用
// nextProcessVersion，脏行的三段都解析为 0，因此只影响编号起点、不影响可用性。
func TestBPMNVersion_CreateVersion_SkipsUnparseableVersions(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "dirty_latest", "abc")
	seedDefinition(t, f, "dirty_latest", "5")

	got, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
		ProcessDefinitionKey: "dirty_latest",
		Name:                 "dirty_latest next",
		BPMNXML:              "<definitions/>",
		TenantID:             f.tenantID,
		CreatedBy:            "1",
	})
	require.NoError(t, err, "单条脏版本行不应阻断版本生成")
	assert.Equal(t, "5.1.0", got.Version, "应取数值最大的可解析行（脏行按 0 参与比较）")
}

func TestBPMNVersion_ActivateVersion(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "activate_test", "1")

	var created []string
	for i := 0; i < 2; i++ {
		got, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
			ProcessDefinitionKey: "activate_test",
			Name:                 fmt.Sprintf("activate v%d", i+2),
			BPMNXML:              versionValidBPMN(fmt.Sprintf("act_v%d", i+2)),
			TenantID:             f.tenantID,
			CreatedBy:            "1",
		})
		require.NoError(t, err)
		created = append(created, got.Version)
	}
	require.Equal(t, []string{"1.1.0", "1.2.0"}, created)

	err := f.svc.ActivateVersion(ctx, "activate_test", created[1], f.tenantID)
	require.NoError(t, err)

	activated, err := f.svc.GetVersion(ctx, "activate_test", created[1], f.tenantID)
	require.NoError(t, err)
	assert.True(t, activated.IsActive)

	v1, err := f.svc.GetVersion(ctx, "activate_test", "1", f.tenantID)
	require.NoError(t, err)
	assert.False(t, v1.IsActive, "旧版本应被停用")

	v2, err := f.svc.GetVersion(ctx, "activate_test", created[0], f.tenantID)
	require.NoError(t, err)
	assert.False(t, v2.IsActive, "其他版本也应被停用")
}

// 回归：激活必须命中参数指定的那一行。此前版本被归一化成 int，1.0.0 与 1.1.0
// 都变成 1，激活 1.1.0 实际会去查 "1" 而报「目标版本不存在」。
func TestBPMNVersion_ActivateVersion_TargetsExactSemver(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinitionWithXML(t, f, "activate_semver", "1.0.0", versionValidBPMN("a100"))
	seedDefinitionWithXML(t, f, "activate_semver", "1.1.0", versionValidBPMN("a110"))

	require.NoError(t, f.svc.ActivateVersion(ctx, "activate_semver", "1.1.0", f.tenantID))

	newer, err := f.svc.GetVersion(ctx, "activate_semver", "1.1.0", f.tenantID)
	require.NoError(t, err)
	assert.True(t, newer.IsActive, "激活 1.1.0 必须命中 1.1.0 那一行")

	older, err := f.svc.GetVersion(ctx, "activate_semver", "1.0.0", f.tenantID)
	require.NoError(t, err)
	assert.False(t, older.IsActive, "1.0.0 必须被停用")
}

func TestBPMNVersion_CompareVersions_Identical(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	xml := "<definitions><process id=\"p1\" name=\"proc\"></process></definitions>"
	seedDefinitionWithXML(t, f, "cmp_test", "1", xml)

	created, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
		ProcessDefinitionKey: "cmp_test",
		Name:                 "cmp v2",
		BPMNXML:              xml,
		TenantID:             f.tenantID,
		CreatedBy:            "1",
	})
	require.NoError(t, err)

	comparison, err := f.svc.CompareVersions(ctx, "cmp_test", "1", created.Version, f.tenantID)
	require.NoError(t, err)
	assert.Equal(t, "identical", comparison.Compatibility)
	assert.Empty(t, comparison.Changes)
}

func TestBPMNVersion_CompareVersions_TaskCountChanged(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	xml1 := "<definitions><process id=\"p1\" name=\"proc\"><userTask id=\"t1\" name=\"task1\"/></process></definitions>"
	xml2 := "<definitions><process id=\"p1\" name=\"proc\"><userTask id=\"t1\" name=\"task1\"/><userTask id=\"t2\" name=\"task2\"/></process></definitions>"

	seedDefinitionWithXML(t, f, "cmp_tasks", "1", xml1)

	created, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
		ProcessDefinitionKey: "cmp_tasks",
		Name:                 "cmp_tasks v2",
		BPMNXML:              xml2,
		TenantID:             f.tenantID,
		CreatedBy:            "1",
	})
	require.NoError(t, err)

	comparison, err := f.svc.CompareVersions(ctx, "cmp_tasks", "1", created.Version, f.tenantID)
	require.NoError(t, err)
	assert.Equal(t, "risky", comparison.Compatibility, "task 数量变化应为 high impact → risky")
	assert.NotEmpty(t, comparison.Changes)
	assert.Contains(t, comparison.Changes[0].Description, "Task count changed")
}

func TestBPMNVersion_CompareVersions_ContentChangedNoStructuralDiff(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	xml1 := "<definitions><process id=\"p1\" name=\"proc\"></process></definitions>"
	xml2 := "<definitions><process id=\"p1\" name=\"different_name\"></process></definitions>"

	seedDefinitionWithXML(t, f, "cmp_content", "1", xml1)

	created, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
		ProcessDefinitionKey: "cmp_content",
		Name:                 "cmp_content v2",
		BPMNXML:              xml2,
		TenantID:             f.tenantID,
		CreatedBy:            "1",
	})
	require.NoError(t, err)

	comparison, err := f.svc.CompareVersions(ctx, "cmp_content", "1", created.Version, f.tenantID)
	require.NoError(t, err)
	assert.Equal(t, "unknown", comparison.Compatibility, "内容变化但未做全量结构分析 → 只能给 unknown（P2-07）")
	assert.Len(t, comparison.Changes, 1)
	assert.Equal(t, "medium", comparison.Changes[0].Impact)
}

func TestBPMNVersion_RollbackToVersion(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	xml1 := versionValidBPMN("original")
	seedDefinitionWithXML(t, f, "rollback_test", "1", xml1)

	for i := 0; i < 2; i++ {
		_, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
			ProcessDefinitionKey: "rollback_test",
			Name:                 fmt.Sprintf("rollback v%d", i+2),
			BPMNXML:              fmt.Sprintf("<definitions><process id=\"p%d\" name=\"v%d\"></process></definitions>", i+2, i+2),
			TenantID:             f.tenantID,
			CreatedBy:            "1",
		})
		require.NoError(t, err)
	}

	err := f.svc.RollbackToVersion(ctx, "rollback_test", "1", f.tenantID, "production bug")
	require.NoError(t, err)

	versions, err := f.svc.ListVersions(ctx, "rollback_test", f.tenantID)
	require.NoError(t, err)
	assert.Len(t, versions, 4, "回滚应创建新版本")

	latest := versions[0]
	assert.Equal(t, "1.3.0", latest.Version, "回滚版本沿用同一 semver 递增规则")
	assert.True(t, latest.IsActive, "回滚版本应被激活")
	assert.Contains(t, latest.BPMNXML, "original", "回滚版本应复制目标版本的 XML")
}

func TestBPMNVersion_RollbackToVersion_TargetNotExist(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "rollback_miss", "1")

	err := f.svc.RollbackToVersion(ctx, "rollback_miss", "99", f.tenantID, "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "目标版本不存在")
}

func TestBPMNVersion_GetChangeLogsByProcessKey(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "changelog_test", "1")

	_, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
		ProcessDefinitionKey: "changelog_test",
		Name:                 "changelog v2",
		BPMNXML:              "<definitions id=\"2\"/>",
		ChangeLog:            "added new gateway",
		TenantID:             f.tenantID,
		CreatedBy:            "1",
	})
	require.NoError(t, err)

	logs, err := f.svc.GetChangeLogsByProcessKey(ctx, "changelog_test", f.tenantID)
	require.NoError(t, err)
	assert.NotEmpty(t, logs)
	assert.Equal(t, "added new gateway", logs[0].ChangeLog)
	assert.Equal(t, "1.1.0", logs[0].Version, "变更日志的 version 必须与定义行的版本号同口径")
}

// 回归：变更说明必须真的落库。此前 handler 用 GetString 取 int 型 user_id 得到空串，
// recordVersionChangeLog 把它解析成 0，SetCreatedBy(0) 撞 schema 的 Positive() 校验，
// 写入失败只留一条 WARN——用户填了说明、接口返回成功，审计表里却没有这一行。
func TestBPMNVersion_CreateVersion_PersistsChangeLog(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "changelog_persist", "1")

	_, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
		ProcessDefinitionKey: "changelog_persist",
		Name:                 "changelog_persist v2",
		BPMNXML:              "<definitions id=\"2\"/>",
		ChangeLog:            "调整审批节点顺序",
		TenantID:             f.tenantID,
		CreatedBy:            "1",
	})
	require.NoError(t, err)

	logs, err := f.svc.GetChangeLogsByProcessKey(ctx, "changelog_persist", f.tenantID)
	require.NoError(t, err)
	require.Len(t, logs, 1, "变更说明必须落库，不能只返回 200")
	assert.Equal(t, "调整审批节点顺序", logs[0].ChangeLog)
	assert.Equal(t, 1, logs[0].CreatedBy, "created_by 必须是真实用户 ID")
}

// 系统来源（回滚）没有用户 ID：created_by 必须留空（NULL），不能塞 0——塞 0 会
// 命中 Positive() 校验，整条日志写入失败。
func TestBPMNVersion_RollbackToVersion_LeavesCreatedByNull(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinitionWithXML(t, f, "rollback_sys", "1", versionValidBPMN("sys"))

	require.NoError(t, f.svc.RollbackToVersion(ctx, "rollback_sys", "1", f.tenantID, "线上故障"))

	logs, err := f.svc.GetChangeLogsByProcessKey(ctx, "rollback_sys", f.tenantID)
	require.NoError(t, err)
	require.Len(t, logs, 1, "回滚也必须留下变更日志")
	assert.Zero(t, logs[0].CreatedBy, "系统回滚没有用户 ID，created_by 应为 NULL 而非 0")
}

func TestBPMNVersion_GetChangeLogsByProcessKey_NotFound(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	_, err := f.svc.GetChangeLogsByProcessKey(ctx, "no_such_key", f.tenantID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "流程定义不存在")
}

func TestBPMNVersion_GetChangeLogsByProcessDefinitionID(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()
	ctx := context.Background()

	seedDefinition(t, f, "changelog_id", "1")

	created, err := f.svc.CreateVersion(ctx, &CreateVersionRequest{
		ProcessDefinitionKey: "changelog_id",
		Name:                 "changelog_id v2",
		BPMNXML:              "<definitions id=\"2\"/>",
		ChangeLog:            "second version change",
		TenantID:             f.tenantID,
		CreatedBy:            "1",
	})
	require.NoError(t, err)

	// 变更日志记录在新建版本的定义 ID 上，而非原版本
	createdDefID, err := strconv.Atoi(created.ID)
	require.NoError(t, err)
	logs, err := f.svc.GetChangeLogsByProcessDefinitionID(ctx, createdDefID, f.tenantID)
	require.NoError(t, err)
	assert.NotEmpty(t, logs)
}

func TestBPMNVersion_AssessCompatibility(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()

	tests := []struct {
		name            string
		changes         []ChangeDetail
		breakingChanges []string
		analyzed        bool
		want            string
	}{
		{"no breaking, no changes", nil, nil, true, "identical"},
		{"breaking changes", []ChangeDetail{{Impact: "low"}}, []string{"removed field"}, true, "incompatible"},
		{"high impact", []ChangeDetail{{Impact: "high"}}, nil, true, "risky"},
		{"critical impact", []ChangeDetail{{Impact: "critical"}}, nil, true, "risky"},
		{"medium impact only", []ChangeDetail{{Impact: "medium"}}, nil, true, "compatible"},
		{"low impact only", []ChangeDetail{{Impact: "low"}}, nil, true, "compatible"},
		// P2-07：差异未被分析器覆盖时，任何 impact 都只是猜测 → 只能给 unknown
		{"unanalyzed medium change", []ChangeDetail{{Impact: "medium"}}, nil, false, "unknown"},
		{"unanalyzed high change", []ChangeDetail{{Impact: "high"}}, nil, false, "unknown"},
		{"breaking beats unanalyzed", []ChangeDetail{{Impact: "medium"}}, []string{"removed"}, false, "incompatible"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := f.svc.assessCompatibility(tt.changes, tt.breakingChanges, tt.analyzed)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestBPMNVersion_CompareBPMNXML(t *testing.T) {
	f := setupVersionFixture(t)
	defer f.client.Close()

	t.Run("identical XML", func(t *testing.T) {
		xml := "<definitions><process id=\"p1\"/></definitions>"
		changes, breaking, analyzed := f.svc.compareBPMNXML(xml, xml)
		assert.Empty(t, changes)
		assert.Empty(t, breaking)
		assert.True(t, analyzed, "字节全等是已检查结论")
	})

	t.Run("task count differs", func(t *testing.T) {
		base := "<definitions><process id=\"p1\" name=\"proc\"><userTask id=\"t1\" name=\"a\"/></process></definitions>"
		target := "<definitions><process id=\"p1\" name=\"proc\"><userTask id=\"t1\" name=\"a\"/><userTask id=\"t2\" name=\"b\"/></process></definitions>"
		changes, _, analyzed := f.svc.compareBPMNXML(base, target)
		require.Len(t, changes, 1)
		assert.Equal(t, "high", changes[0].Impact)
		assert.Contains(t, changes[0].Description, "Task count changed from 1 to 2")
		assert.True(t, analyzed, "userTask 数量对比完成 → 结构变更已确认")
	})

	t.Run("content differs but same task count", func(t *testing.T) {
		base := "<definitions><process id=\"p1\" name=\"short\"/></definitions>"
		target := "<definitions><process id=\"p1\" name=\"much_longer_name\"/></definitions>"
		changes, _, analyzed := f.svc.compareBPMNXML(base, target)
		require.Len(t, changes, 1)
		assert.Equal(t, "medium", changes[0].Impact)
		assert.Equal(t, "BPMN XML content has changed", changes[0].Description)
		assert.False(t, analyzed, "只落了通用描述、未做全量结构分析 → 不能推 compatible")
	})

	t.Run("invalid XML falls back to generic change", func(t *testing.T) {
		changes, _, analyzed := f.svc.compareBPMNXML("not-xml", "<also bad")
		require.Len(t, changes, 1)
		assert.Equal(t, "medium", changes[0].Impact)
		assert.False(t, analyzed, "解析失败 → 未分析")
	})
}
