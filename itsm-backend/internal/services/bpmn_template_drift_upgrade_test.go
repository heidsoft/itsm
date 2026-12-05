package service

import (
	"context"
	"os"
	"strings"
	"testing"

	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processdefinition"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 2026-12-05 部署验证回归锁（与 bpmn_template_upgrade_test.go 的既有 9 例并存，
// 本例用生产实测的旧网关拓扑构造漂移行，锁定「补丁版本追加 + 旧行降级」语义）：
// 内嵌模板内容变化而声明版本未提升时，
// LoadAndDeployTemplates 必须把存量租户的漂移行升级为内嵌版本。
// 升级语义为「同 key 同版本原地覆写」：definition id 与 is_latest 保持稳定
// （绑定表与存量引用不受影响），bpmn_xml 替换为内嵌内容。
// 种子行使用本地 prod 实测抓取的旧拓扑 XML（need_escalate 条件错挂在
// Flow_Reject / Flow_EscalateBack 上，升级网关两条出边均无条件导致死循环），
// 与生产事故数据同源；修复该事故时此测试在未修改代码上先红（行未被升级）。
func TestLoadAndDeployTemplates_UpgradesDriftedSeededRowWithRealTopology(t *testing.T) {
	embedded, err := os.ReadFile("../bpmntemplates/bpmn/ticket_general_flow.bpmn")
	require.NoError(t, err)
	// 按生产实测的旧拓扑构造漂移行：need_escalate 条件错挂在 Flow_Reject /
	// Flow_EscalateBack 上，升级网关两条出边（Flow_4 / Flow_Resolve）均无条件，
	// 引擎默认走第一条出边 → 恒走升级分支 → 工单处理↔升级处理死循环。
	drifted := string(embedded)
	drifted = strings.Replace(drifted, `    <bpmn:sequenceFlow id="Flow_4" sourceRef="Gateway_Escalate" targetRef="Activity_Escalate">
      <bpmn:conditionExpression xsi:type="bpmn:tExpression">
        <bpmn:body>${variables['need_escalate'] == true}</bpmn:body>
      </bpmn:conditionExpression>
    </bpmn:sequenceFlow>`,
		`    <bpmn:sequenceFlow id="Flow_4" sourceRef="Gateway_Escalate" targetRef="Activity_Escalate" />`, 1)
	drifted = strings.Replace(drifted, `    <bpmn:sequenceFlow id="Flow_Resolve" sourceRef="Gateway_Escalate" targetRef="Activity_Resolve">
      <bpmn:conditionExpression xsi:type="bpmn:tExpression">
        <bpmn:body>${variables['need_escalate'] != true}</bpmn:body>
      </bpmn:conditionExpression>
    </bpmn:sequenceFlow>`,
		`    <bpmn:sequenceFlow id="Flow_Resolve" sourceRef="Gateway_Escalate" targetRef="Activity_Resolve" />`, 1)
	drifted = strings.Replace(drifted,
		`    <bpmn:sequenceFlow id="Flow_Reject" sourceRef="Gateway_ApprovalResult" targetRef="Activity_Handle" />`,
		`    <bpmn:sequenceFlow id="Flow_Reject" sourceRef="Gateway_ApprovalResult" targetRef="Activity_Handle">
      <bpmn:conditionExpression xsi:type="bpmn:tExpression">
        <bpmn:body>${variables['need_escalate'] == true}</bpmn:body>
      </bpmn:conditionExpression>
    </bpmn:sequenceFlow>`, 1)
	drifted = strings.Replace(drifted,
		`    <bpmn:sequenceFlow id="Flow_EscalateBack" sourceRef="Activity_Escalate" targetRef="Activity_Handle" />`,
		`    <bpmn:sequenceFlow id="Flow_EscalateBack" sourceRef="Activity_Escalate" targetRef="Activity_Handle">
      <bpmn:conditionExpression xsi:type="bpmn:tExpression">
        <bpmn:body>${variables['need_escalate'] != true}</bpmn:body>
      </bpmn:conditionExpression>
    </bpmn:sequenceFlow>`, 1)
	require.NotEqual(t, drifted, string(embedded), "前置基线：构造出的漂移行必须与内嵌模板不同")
	driftedXML := []byte(drifted)

	client := enttest.Open(t, "sqlite3", testDSN())
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()

	tenant, err := client.Tenant.Create().SetName("模板升级验证").SetCode("template-upgrade-e2e").
		SetDomain("tpl.e2e").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	deployment, err := client.ProcessDeployment.Create().SetDeploymentID("dep-template-upgrade-e2e").
		SetDeploymentName("Template Upgrade E2E").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	_, err = client.ProcessDefinition.Create().SetKey("ticket_general_flow").
		SetName("通用工单流程").SetVersion("1.0.0").SetBpmnXML(driftedXML).
		SetDeploymentID(deployment.ID).SetTenantID(tenant.ID).
		SetIsActive(true).SetIsLatest(true).Save(ctx)
	require.NoError(t, err)

	svc := NewBPMNTemplateService(client)
	_, err = svc.LoadAndDeployTemplates(ctx, tenant.ID)
	require.NoError(t, err)

	// 升级语义：追加补丁版本行（1.0.1）并降级旧行 is_latest，而不是覆写。
	rows, err := client.ProcessDefinition.Query().
		Where(
			processdefinition.KeyEQ("ticket_general_flow"),
			processdefinition.TenantIDEQ(tenant.ID),
		).
		Order(processdefinition.ByID()).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 2, "内容漂移必须追加补丁版本行：旧行保留、新行生效")

	latest := rows[len(rows)-1]
	assert.NotEqual(t, "1.0.0", latest.Version, "新行必须是补丁递增版本（如 1.0.1）")
	assert.True(t, latest.IsLatest, "新行必须是 is_latest")
	assert.True(t, latest.IsActive, "新行必须 active")
	assert.Equal(t, string(embedded), string(latest.BpmnXML),
		"新行 XML 必须与内嵌模板逐字一致（修复后网关拓扑）")

	assert.False(t, rows[0].IsLatest, "旧拓扑行必须降级 is_latest=false（解析器不再取到旧内容）")
}
