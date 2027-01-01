package bpmn

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processdefinition"
	"itsm-backend/internal/services"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// exportCloneValidBPMN 是能被 NewBPMNParser().ParseXML 通过的最小合法流程。
// CloneProcessDefinition 走 CreateProcessDefinition，后者会 ParseXML 校验，
// 因此克隆夹具必须用合法 XML，否则会 400 而非走到版本寻址逻辑。
const exportCloneValidBPMN = `<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL"
                  id="Definitions_export_clone" targetNamespace="http://bpmn.io/schema/bpmn">
  <bpmn:process id="Process_export_clone" name="ExportClone" isExecutable="true">
    <bpmn:startEvent id="StartEvent_1" name="Start"/>
    <bpmn:endEvent id="EndEvent_1" name="End"/>
    <bpmn:sequenceFlow id="Flow_1" sourceRef="StartEvent_1" targetRef="EndEvent_1"/>
  </bpmn:process>
</bpmn:definitions>`

// exportCloneFixture 建立同一 key 下的两个真实版本：1.0.0（旧，非最新）与
// 1.1.0（新，IsLatest=true）。两版的 name 与 BPMN 注释串可区分，便于断言
// 导出/克隆到底取了哪一版。单版本夹具对缺省版本错误是盲的：
// Number("1.0.0")||1 在只有一版时恰好等于 1，测试会假绿。
type exportCloneFixture struct {
	t      *testing.T
	client *ent.Client
	router *gin.Engine
	key    string
}

func newExportCloneFixture(t *testing.T) *exportCloneFixture {
	t.Helper()
	dsn := "file:export_clone_latest_" + t.Name() + "?mode=memory&cache=shared&_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	deployment := client.ProcessDeployment.Create().
		SetDeploymentID("deploy-export-clone").
		SetDeploymentName("export-clone-deploy").
		SetDeploymentTime(time.Now()).
		SetDeployedBy("test").
		SetTenantID(1).
		SaveX(ctx)

	key := "export-clone-process"
	client.ProcessDefinition.Create().
		SetKey(key).SetName("老版本名称").SetVersion("1.0.0").
		SetBpmnXML([]byte("<!-- OLD-VERSION-MARKER -->\n" + exportCloneValidBPMN)).
		SetDeploymentID(deployment.ID).SetDeployedAt(time.Now()).
		SetIsLatest(false).SetTenantID(1).SaveX(ctx)
	client.ProcessDefinition.Create().
		SetKey(key).SetName("新版本名称").SetVersion("1.1.0").
		SetBpmnXML([]byte("<!-- NEW-VERSION-MARKER -->\n" + exportCloneValidBPMN)).
		SetDeploymentID(deployment.ID).SetDeployedAt(time.Now()).
		SetIsLatest(true).SetTenantID(1).SaveX(ctx)

	handler := NewWorkflowHandler(service.NewCustomProcessEngine(client, zaptest.NewLogger(t).Sugar()), nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", 1)
		c.Set("user_id", 7)
		c.Set("role", "admin")
		c.Set("client", client)
	})
	handler.RegisterRoutes(r.Group("/api/v1"))
	return &exportCloneFixture{t: t, client: client, router: r, key: key}
}

func decodeExportData(t *testing.T, w *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var envelope struct {
		Code int                    `json:"code"`
		Data map[string]interface{} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope), w.Body.String())
	require.Equal(t, 0, envelope.Code, w.Body.String())
	return envelope.Data
}

// TestExportProcessDefinition_DefaultUsesLatest 锁定缺陷：前端导出不传 version，
// 必须导出最新版本（1.1.0）。旧代码硬编码 1.0.0 → 取到老版本名称，精确红。
func TestExportProcessDefinition_DefaultUsesLatest(t *testing.T) {
	f := newExportCloneFixture(t)
	w := doAuthedRequest(t, f.router, http.MethodGet,
		"/api/v1/bpmn/process-definitions/"+f.key+"/export", nil, 1, 7)
	data := decodeExportData(t, w)
	workflow, ok := data["workflow"].(map[string]interface{})
	require.True(t, ok, "export data.workflow missing: %v", data)
	assert.Equal(t, "新版本名称", workflow["name"], "缺省导出必须取最新版本 1.1.0")
	assert.Equal(t, "1.1.0", workflow["version"])
}

// TestExportProcessDefinition_ExplicitVersionStillHonored 反向保护：显式 version
// 必须精确取该版本，防止「一律取最新」的假修复。
func TestExportProcessDefinition_ExplicitVersionStillHonored(t *testing.T) {
	f := newExportCloneFixture(t)
	w := doAuthedRequest(t, f.router, http.MethodGet,
		"/api/v1/bpmn/process-definitions/"+f.key+"/export?version=1.0.0", nil, 1, 7)
	data := decodeExportData(t, w)
	workflow, ok := data["workflow"].(map[string]interface{})
	require.True(t, ok, "export data.workflow missing: %v", data)
	assert.Equal(t, "老版本名称", workflow["name"], "显式 version 必须精确取 1.0.0")
	assert.Equal(t, "1.0.0", workflow["version"])
}

// TestCloneProcessDefinition_DefaultUsesLatest 锁定缺陷：管理页克隆不传 version，
// 必须以最新版本（1.1.0）为蓝本。旧代码硬编码 1.0.0 → 克隆出的 XML 带 OLD 标记，精确红。
func TestCloneProcessDefinition_DefaultUsesLatest(t *testing.T) {
	f := newExportCloneFixture(t)
	w := doAuthedRequest(t, f.router, http.MethodPost,
		"/api/v1/bpmn/process-definitions/"+f.key+"/clone",
		map[string]interface{}{"newKey": "export-clone-result", "newName": "克隆结果"}, 1, 7)
	data := decodeExportData(t, w)
	// 响应是 ToBPMNProcessDefinitionResponse，bpmnXml 字段取自被克隆定义。
	bpmnXML, _ := data["bpmnXml"].(string)
	assert.Contains(t, bpmnXML, "NEW-VERSION-MARKER", "缺省克隆必须以最新版本为蓝本")
	assert.NotContains(t, bpmnXML, "OLD-VERSION-MARKER")

	// 数据库落库也核对一次：返回值与持久化一致，防「返回新内容但存旧内容」假绿。
	created, err := f.client.ProcessDefinition.Query().
		Where(processdefinition.Key("export-clone-result"), processdefinition.TenantID(1)).Only(context.Background())
	require.NoError(t, err)
	assert.Contains(t, string(created.BpmnXML), "NEW-VERSION-MARKER")
}

func TestDesignerVersionConfiguration(t *testing.T) {
	f := newExportCloneFixture(t)
	path := "/api/v1/bpmn/process-definitions/" + f.key + "?version="
	call := func(method, version, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path+version, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		return w
	}
	for _, method := range []string{"PUT", "GET"} {
		data := decodeExportData(t, call(method, "1.0.0", `{"approvalConfig":{"requireApproval":true,"approvalType":"parallel","approvers":[]},"slaConfig":{"responseTimeHours":6}}`))
		require.Equal(t, "1.0.0", data["version"])
		require.Equal(t, map[string]any{"requireApproval": true, "approvalType": "parallel", "approvers": []any{}}, data["approvalConfig"])
		require.Equal(t, map[string]any{"responseTimeHours": float64(6)}, data["slaConfig"])
	}
	newer := decodeExportData(t, call("GET", "1.1.0", ""))
	require.Nil(t, newer["approvalConfig"])
	require.Nil(t, newer["slaConfig"])
	ctx := context.Background()
	own := f.client.Tenant.Create().SetName("own").SetCode("own").SetDomain("own.test").SaveX(ctx)
	other := f.client.Tenant.Create().SetName("other").SetCode("other").SetDomain("other.test").SaveX(ctx)
	require.Equal(t, 1, own.ID)
	foreign := f.client.User.Create().SetTenantID(other.ID).SetUsername("other").SetEmail("other@example.test").SetPasswordHash("fixture").SetName("Other").SetActive(true).SaveX(context.Background())
	bad := call("PUT", "1.0.0", fmt.Sprintf(`{"approvalConfig":{"approvers":[%d]}}`, foreign.ID))
	require.Equal(t, http.StatusBadRequest, bad.Code, bad.Body.String())
	var failure struct{ Code int }
	require.NoError(t, json.Unmarshal(bad.Body.Bytes(), &failure))
	require.NotZero(t, failure.Code)
	require.NotContains(t, bad.Body.String(), "other@example.test")
	require.Equal(t, "parallel", decodeExportData(t, call("GET", "1.0.0", ""))["approvalConfig"].(map[string]any)["approvalType"])
	local := f.client.User.Create().SetTenantID(own.ID).SetUsername("local").SetEmail("local@example.test").SetPasswordHash("fixture").SetName("Local").SetActive(true).SaveX(ctx)
	decodeExportData(t, call("PUT", "1.0.0", fmt.Sprintf(`{"approvalConfig":{"requireApproval":false,"approvalType":"single","approvers":[%d]}}`, local.ID)))
	saved := decodeExportData(t, call("GET", "1.0.0", ""))["approvalConfig"].(map[string]any)
	require.Equal(t, []any{float64(local.ID)}, saved["approvers"])
	require.Equal(t, false, saved["requireApproval"])
}

func TestInstanceBoundDefinition(t *testing.T) {
	f := newExportCloneFixture(t)
	ctx := context.Background()
	defs := f.client.ProcessDefinition.Query().Order(ent.Asc(processdefinition.FieldVersion)).AllX(ctx)
	require.Len(t, defs, 2)
	const path = "/api/v1/bpmn/process-instances"
	for i, d := range defs {
		id := fmt.Sprintf("bound-%d", i)
		f.client.ProcessInstance.Create().
			SetProcessInstanceID(id).SetProcessDefinitionKey(f.key).SetProcessDefinitionID(d.ID).
			SetTenantID(1).SetStartTime(time.Now()).SetStatus("running").SetVersion(18).SaveX(ctx)
		data := decodeExportData(t, doAuthedRequest(t, f.router, http.MethodGet, path+"/"+id, nil, 1, 7))
		assert.Equal(t, d.Name, data["processDefinitionName"])
		assert.Equal(t, d.Version, data["processDefinitionVersion"])
		assert.EqualValues(t, 18, data["version"])
		bound := decodeExportData(t, doAuthedRequest(t, f.router, http.MethodGet, "/api/v1/bpmn/process-definitions/"+f.key+"?version="+d.Version, nil, 1, 7))
		assert.Equal(t, string(d.BpmnXML), bound["bpmnXml"])
	}
	page := decodeExportData(t, doAuthedRequest(t, f.router, http.MethodGet, path, nil, 1, 7))
	rows := page["items"].([]interface{})
	require.Len(t, rows, 2)
	for _, row := range rows {
		data := row.(map[string]interface{})
		assert.Equal(t, map[string]string{"bound-0": "1.0.0", "bound-1": "1.1.0"}[data["instanceId"].(string)], data["processDefinitionVersion"])
	}
}

func TestInstanceUnresolvableDefinition(t *testing.T) {
	f := newExportCloneFixture(t)
	ctx := context.Background()
	original := f.client.ProcessDefinition.Query().Where(processdefinition.IsLatest(false)).OnlyX(ctx)
	foreign := f.client.ProcessDefinition.Create().SetKey(f.key).SetName("其他租户").SetVersion("2.0.0").
		SetTenantID(2).SetDeploymentID(original.DeploymentID).SetBpmnXML(original.BpmnXML).SetDeployedAt(time.Now()).SaveX(ctx)
	for _, tc := range []struct {
		id, key string
		defID   int
	}{
		{"foreign", f.key, foreign.ID},
		{"mismatch", "other-flow", original.ID},
	} {
		f.client.ProcessInstance.Create().SetProcessInstanceID(tc.id).SetProcessDefinitionKey(tc.key).
			SetProcessDefinitionID(tc.defID).SetTenantID(1).SetStartTime(time.Now()).SetStatus("running").SaveX(ctx)
		data := decodeExportData(t, doAuthedRequest(t, f.router, http.MethodGet, "/api/v1/bpmn/process-instances/"+tc.id, nil, 1, 7))
		assert.NotContains(t, data, "processDefinitionName")
		assert.NotContains(t, data, "processDefinitionVersion")
	}
}
