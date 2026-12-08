package incident

// 回归：事件→问题关联此前只存在于 problem 侧（problem 详情列出 incidents），
// 事件详情 IncidentResponse 没有任何 problems 字段，也没有 /incidents/:id/problems
// 端点。运维在事件详情里看不到「这个事件升级成了哪个问题」，ITIL 事件→问题
// 闭环在事件侧断裂。本用例走真实 SetupHandler + ent 关联边，断言详情下发
// problems，并锁死跨租户问题不得出现在事件详情里。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	service "itsm-backend/internal/services"
	"itsm-backend/middleware"
	"itsm-backend/service/sla"
)

type problemLinkFixture struct {
	router   *gin.Engine
	client   *ent.Client
	tenantID int
	userID   int
}

func newProblemLinkFixture(t *testing.T) problemLinkFixture {
	t.Helper()

	client := enttest.Open(t, "sqlite3", "file:incident_problem_link?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	tenant := client.Tenant.Create().SetName("ProblemLink").SetCode("problem-link").SetDomain("problem-link.test").SaveX(ctx)
	user := client.User.Create().
		SetUsername("linker").SetName("linker").
		SetEmail("linker@example.com").SetPasswordHash("hash").
		SetTenantID(tenant.ID).SaveX(ctx)

	production := service.NewIncidentService(client, zap.NewNop().Sugar(), nil)
	repo := NewEntRepository(client)
	slaMonitor := service.NewSLAMonitorService(client, zap.NewNop().Sugar())
	slaMonitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	h := NewHandler(NewService(repo, nil, production, nil, nil, nil, slaMonitor, zap.NewNop().Sugar()))

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant.ID})
		c.Set("tenant_id", tenant.ID)
		c.Set("user_id", user.ID)
	})
	r.GET("/api/v1/incidents/:id", h.Get)

	return problemLinkFixture{router: r, client: client, tenantID: tenant.ID, userID: user.ID}
}

func (f problemLinkFixture) seedIncident(t *testing.T, ctx context.Context) int {
	t.Helper()
	return f.client.Incident.Create().
		SetTitle("服务不可用").
		SetIncidentNumber("INC-problem-link").
		SetStatus("in_progress").
		SetReporterID(f.userID).
		SetTenantID(f.tenantID).
		SaveX(ctx).ID
}

func (f problemLinkFixture) detail(t *testing.T, id int) map[string]interface{} {
	t.Helper()
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		"/api/v1/incidents/"+strconv.Itoa(id), nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var envelope struct {
		Code int                    `json:"code"`
		Data map[string]interface{} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope), w.Body.String())
	require.Equal(t, 0, envelope.Code, w.Body.String())
	return envelope.Data
}

func TestIncidentDetail_ExposesAssociatedProblems(t *testing.T) {
	f := newProblemLinkFixture(t)
	ctx := context.Background()
	incID := f.seedIncident(t, ctx)

	p := f.client.Problem.Create().
		SetTitle("CPU 高根因分析").
		SetProblemNumber("PRB-20261208-0001").
		SetStatus("investigating").
		SetCreatedBy(f.userID).
		SetTenantID(f.tenantID).
		SaveX(ctx)
	f.client.Problem.UpdateOneID(p.ID).AddIncidentIDs(incID).ExecX(ctx)

	data := f.detail(t, incID)
	raw, ok := data["problems"]
	require.True(t, ok, "事件详情必须下发 problems 字段（事件→问题闭环在事件侧可见）: %v", data)

	problems, ok := raw.([]interface{})
	require.True(t, ok, "problems 必须是数组: %#v", raw)
	require.Len(t, problems, 1)
	got, ok := problems[0].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, float64(p.ID), got["id"])
	assert.Equal(t, "CPU 高根因分析", got["title"])
	assert.Equal(t, "investigating", got["status"])
	assert.Equal(t, "PRB-20261208-0001", got["number"])
}

func TestIncidentDetail_ProblemLinkIsTenantScoped(t *testing.T) {
	f := newProblemLinkFixture(t)
	ctx := context.Background()
	incID := f.seedIncident(t, ctx)

	// 本租户的问题。
	own := f.client.Problem.Create().
		SetTitle("本租户问题").SetProblemNumber("PRB-own").SetCreatedBy(f.userID).
		SetTenantID(f.tenantID).SaveX(ctx)
	f.client.Problem.UpdateOneID(own.ID).AddIncidentIDs(incID).ExecX(ctx)

	// 异租户问题也挂到同一条事件上（模拟关联写路径被绕过时的存储状态）。
	otherTenant := f.client.Tenant.Create().
		SetName("Other").SetCode("other").SetDomain("other.test").SaveX(ctx)
	otherUser := f.client.User.Create().
		SetUsername("other").SetName("other").SetEmail("other@example.com").
		SetPasswordHash("hash").SetTenantID(otherTenant.ID).SaveX(ctx)
	foreign := f.client.Problem.Create().
		SetTitle("异租户问题（不得泄露）").SetProblemNumber("PRB-foreign").
		SetCreatedBy(otherUser.ID).SetTenantID(otherTenant.ID).SaveX(ctx)
	f.client.Problem.UpdateOneID(foreign.ID).AddIncidentIDs(incID).ExecX(ctx)

	data := f.detail(t, incID)
	problems, ok := data["problems"].([]interface{})
	require.True(t, ok, "problems 必须是数组: %#v", data["problems"])
	require.Len(t, problems, 1, "异租户问题不得出现在事件详情里")
	got := problems[0].(map[string]interface{})
	assert.Equal(t, "本租户问题", got["title"])
	assert.NotEqual(t, "异租户问题（不得泄露）", got["title"])
}

func TestIncidentDetail_NoProblemLinkReturnsEmptyArray(t *testing.T) {
	f := newProblemLinkFixture(t)
	ctx := context.Background()
	incID := f.seedIncident(t, ctx)

	data := f.detail(t, incID)
	problems, ok := data["problems"].([]interface{})
	require.True(t, ok, "无关联时 problems 必须是空数组而非 null（前端契约）: %#v", data["problems"])
	assert.Empty(t, problems)
}
