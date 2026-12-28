package service_request

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	baseent "entgo.io/ent"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	entuser "itsm-backend/ent/user"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

type leFixture struct {
	t        *testing.T
	client   *ent.Client
	handler  *Handler
	scSvc    *service_catalog.Service
	tenantA  int
	tenantB  int
	catalogA int
	catalogB int

	reqA     *ent.User
	approvA  *ent.User
	adminA   *ent.User
	reqB     *ent.User
	approvB  *ent.User
	adminB   *ent.User
	reqAData int
	reqBData int
}

func leCreateUser(t *testing.T, client *ent.Client, tenantID int, username, name, role, dept string) *ent.User {
	t.Helper()
	u, err := client.User.Create().
		SetUsername(username).
		SetEmail(username + "@example.com").
		SetName(name).
		SetPasswordHash("hash").
		SetRole(entuser.Role(role)).
		SetDepartment(dept).
		SetActive(true).
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return u
}

func leCreateTenant(t *testing.T, client *ent.Client, name string) int {
	t.Helper()
	tenant, err := client.Tenant.Create().
		SetName(name).
		SetCode("LE" + srUID()).
		SetDomain("le.test").
		SetStatus("active").
		Save(context.Background())
	require.NoError(t, err)
	return tenant.ID
}

func leRouter(h *Handler, tenantID, actorID int, role, dept string) *gin.Engine {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		c.Set("tenant_id", tenantID)
		c.Set("user_id", actorID)
		c.Set("role", role)
		c.Set("department", dept)
		c.Next()
	})
	r.POST("/api/v1/service-requests", h.Create)
	r.GET("/api/v1/service-requests", h.List)
	r.GET("/api/v1/service-requests/me", h.List)
	r.GET("/api/v1/service-requests/approvals/pending", h.ListPending)
	r.GET("/api/v1/service-requests/:id", h.Get)
	return r
}

func leNewFixture(t *testing.T) *leFixture {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "sr_enrich.db") + "?_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	scRepo := service_catalog.NewEntRepository(client)
	scSvc := service_catalog.NewService(scRepo, logger)
	svc := newTestService(NewEntRepository(client), scRepo, cmdb.NewEntRepository(client), client, logger, nil)
	h := NewHandler(svc)

	f := &leFixture{t: t, client: client, handler: h, scSvc: scSvc}
	f.tenantA = leCreateTenant(t, client, "Tenant A")
	f.tenantB = leCreateTenant(t, client, "Tenant B")

	catA, err := createServiceCatalogForTest(ctx, scSvc, "VPN 权限申请", "network", "申请企业 VPN 访问权限", 1, f.tenantA, "enabled", 0, 0)
	require.NoError(t, err)
	catB, err := createServiceCatalogForTest(ctx, scSvc, "数据库权限申请", "security", "申请生产库只读权限", 2, f.tenantB, "enabled", 0, 0)
	require.NoError(t, err)
	f.catalogA, f.catalogB = catA.ID, catB.ID

	uid := srUID()
	f.reqA = leCreateUser(t, client, f.tenantA, "le-req-a-"+uid, "张三", "end_user", "Sales")
	f.approvA = leCreateUser(t, client, f.tenantA, "le-mgr-a-"+uid, "李四", "manager", "Sales")
	f.adminA = leCreateUser(t, client, f.tenantA, "le-admin-a-"+uid, "王管理", "admin", "IT")
	leCreateUser(t, client, f.tenantA, "le-it-a-"+uid, "赵IT", "it_admin", "IT")
	leCreateUser(t, client, f.tenantA, "le-sec-a-"+uid, "钱安全", "security_admin", "IT")

	f.reqB = leCreateUser(t, client, f.tenantB, "le-req-b-"+uid, "孙乙", "end_user", "Finance")
	f.approvB = leCreateUser(t, client, f.tenantB, "le-mgr-b-"+uid, "周经理", "manager", "Finance")
	f.adminB = leCreateUser(t, client, f.tenantB, "le-admin-b-"+uid, "吴管理", "admin", "IT")
	leCreateUser(t, client, f.tenantB, "le-it-b-"+uid, "郑IT", "it_admin", "IT")
	leCreateUser(t, client, f.tenantB, "le-sec-b-"+uid, "冯安全", "security_admin", "IT")

	// 通过真实 HTTP 入口创建两条请求，确保租户 A/B 各有一条待审批申请。
	rA := leRouter(h, f.tenantA, f.reqA.ID, "end_user", "Sales")
	respA := srDoReq(t, rA, http.MethodPost, "/api/v1/service-requests", dto.CreateServiceRequestRequest{
		CatalogID: f.catalogA, Title: "VPN for 张三", Reason: "远程办公", ComplianceAck: true,
	})
	require.Equal(t, common.SuccessCode, respA.Code, "body=%s", srStr(respA))
	f.reqAData = int(respA.Data.(map[string]interface{})["id"].(float64))

	rB := leRouter(h, f.tenantB, f.reqB.ID, "end_user", "Finance")
	respB := srDoReq(t, rB, http.MethodPost, "/api/v1/service-requests", dto.CreateServiceRequestRequest{
		CatalogID: f.catalogB, Title: "数据库只读权限", Reason: "排障", ComplianceAck: true,
	})
	require.Equal(t, common.SuccessCode, respB.Code, "body=%s", srStr(respB))
	f.reqBData = int(respB.Data.(map[string]interface{})["id"].(float64))

	return f
}

func leListItems(t *testing.T, resp *common.Response) []map[string]interface{} {
	t.Helper()
	data, ok := resp.Data.(map[string]interface{})
	require.True(t, ok, "data is not an object: %s", srStr(resp))
	raw, ok := data["items"].([]interface{})
	require.True(t, ok, "items missing: %s", srStr(resp))
	out := make([]map[string]interface{}, 0, len(raw))
	for _, item := range raw {
		out = append(out, item.(map[string]interface{}))
	}
	return out
}

func leAssertEnriched(t *testing.T, item map[string]interface{}, wantCatalogName, wantCatalogCategory, wantRequesterName string) {
	t.Helper()
	catalog, ok := item["catalog"].(map[string]interface{})
	require.True(t, ok, "catalog missing: %v", item)
	assert.Equal(t, wantCatalogName, catalog["name"])
	assert.Equal(t, wantCatalogCategory, catalog["category"])

	requester, ok := item["requester"].(map[string]interface{})
	require.True(t, ok, "requester missing: %v", item)
	assert.Equal(t, wantRequesterName, requester["name"])
	assert.NotEmpty(t, requester["username"])
}

// 审批待办与我的请求列表必须带出目录名与申请人姓名：
// 前端列表按 catalog/requester 渲染，缺字段时会退化成「服务 #N / 用户 #N / 未知服务」。
func TestServiceRequestListsIncludeCatalogAndRequester(t *testing.T) {
	f := leNewFixture(t)

	t.Run("approvals pending enriches catalog and requester", func(t *testing.T) {
		r := leRouter(f.handler, f.tenantA, f.approvA.ID, "manager", "Sales")
		resp := srDoReq(t, r, http.MethodGet, "/api/v1/service-requests/approvals/pending", nil)
		require.Equal(t, common.SuccessCode, resp.Code, "body=%s", srStr(resp))
		items := leListItems(t, resp)
		require.Len(t, items, 1)
		leAssertEnriched(t, items[0], "VPN 权限申请", "network", "张三")
		assert.EqualValues(t, f.reqAData, items[0]["id"])
		assert.NotContains(t, srStr(resp), "password")
	})

	t.Run("my requests enriches catalog and requester", func(t *testing.T) {
		r := leRouter(f.handler, f.tenantA, f.reqA.ID, "end_user", "Sales")
		resp := srDoReq(t, r, http.MethodGet, "/api/v1/service-requests/me", nil)
		require.Equal(t, common.SuccessCode, resp.Code, "body=%s", srStr(resp))
		items := leListItems(t, resp)
		require.Len(t, items, 1)
		leAssertEnriched(t, items[0], "VPN 权限申请", "network", "张三")
		assert.NotContains(t, srStr(resp), "password")
	})

	t.Run("admin list enriches catalog and requester", func(t *testing.T) {
		r := leRouter(f.handler, f.tenantA, f.adminA.ID, "admin", "IT")
		resp := srDoReq(t, r, http.MethodGet, "/api/v1/service-requests", nil)
		require.Equal(t, common.SuccessCode, resp.Code, "body=%s", srStr(resp))
		items := leListItems(t, resp)
		require.Len(t, items, 1)
		leAssertEnriched(t, items[0], "VPN 权限申请", "network", "张三")
	})

	t.Run("detail enriches requester", func(t *testing.T) {
		r := leRouter(f.handler, f.tenantA, f.adminA.ID, "admin", "IT")
		resp := srDoReq(t, r, http.MethodGet, fmt.Sprintf("/api/v1/service-requests/%d", f.reqAData), nil)
		require.Equal(t, common.SuccessCode, resp.Code, "body=%s", srStr(resp))
		item := resp.Data.(map[string]interface{})
		requester, ok := item["requester"].(map[string]interface{})
		require.True(t, ok, "requester missing on detail: %s", srStr(resp))
		assert.Equal(t, "张三", requester["name"])
		assert.NotContains(t, srStr(resp), "password")
	})
}

func TestServiceRequestListEnrichmentStaysTenantScoped(t *testing.T) {
	f := leNewFixture(t)

	aAdmin := leRouter(f.handler, f.tenantA, f.adminA.ID, "admin", "IT")
	aResp := srDoReq(t, aAdmin, http.MethodGet, "/api/v1/service-requests", nil)
	require.Equal(t, common.SuccessCode, aResp.Code, "body=%s", srStr(aResp))
	aItems := leListItems(t, aResp)
	require.Len(t, aItems, 1)
	leAssertEnriched(t, aItems[0], "VPN 权限申请", "network", "张三")
	assert.EqualValues(t, f.reqAData, aItems[0]["id"])

	aApprov := leRouter(f.handler, f.tenantA, f.approvA.ID, "manager", "Sales")
	aPending := srDoReq(t, aApprov, http.MethodGet, "/api/v1/service-requests/approvals/pending", nil)
	require.Equal(t, common.SuccessCode, aPending.Code, "body=%s", srStr(aPending))
	aPendingItems := leListItems(t, aPending)
	require.Len(t, aPendingItems, 1)
	assert.EqualValues(t, f.reqAData, aPendingItems[0]["id"])
	leAssertEnriched(t, aPendingItems[0], "VPN 权限申请", "network", "张三")

	bAdmin := leRouter(f.handler, f.tenantB, f.adminB.ID, "admin", "IT")
	bResp := srDoReq(t, bAdmin, http.MethodGet, "/api/v1/service-requests", nil)
	require.Equal(t, common.SuccessCode, bResp.Code, "body=%s", srStr(bResp))
	bItems := leListItems(t, bResp)
	require.Len(t, bItems, 1)
	leAssertEnriched(t, bItems[0], "数据库权限申请", "security", "孙乙")
	assert.EqualValues(t, f.reqBData, bItems[0]["id"])

	bApprov := leRouter(f.handler, f.tenantB, f.approvB.ID, "manager", "Finance")
	bPending := srDoReq(t, bApprov, http.MethodGet, "/api/v1/service-requests/approvals/pending", nil)
	require.Equal(t, common.SuccessCode, bPending.Code, "body=%s", srStr(bPending))
	bPendingItems := leListItems(t, bPending)
	require.Len(t, bPendingItems, 1)
	assert.EqualValues(t, f.reqBData, bPendingItems[0]["id"])
	leAssertEnriched(t, bPendingItems[0], "数据库权限申请", "security", "孙乙")

	// 即使请求行引用了别家租户的 catalog_id / requester_id，富化查询也必须按认证租户
	// 收敛：不能把别家目录名或申请人姓名带出来。
	ctx := context.Background()
	_, err := f.client.ServiceRequest.UpdateOneID(f.reqAData).
		SetCatalogID(f.catalogB).
		SetRequesterID(f.reqB.ID).
		Save(ctx)
	require.NoError(t, err)
	crossResp := srDoReq(t, aAdmin, http.MethodGet, "/api/v1/service-requests", nil)
	require.Equal(t, common.SuccessCode, crossResp.Code, "body=%s", srStr(crossResp))
	crossItems := leListItems(t, crossResp)
	require.Len(t, crossItems, 1)
	assert.EqualValues(t, f.reqAData, crossItems[0]["id"])
	assert.NotContains(t, crossItems[0], "catalog", "跨租户目录项不得被带出")
	assert.NotContains(t, crossItems[0], "requester", "跨租户申请人不得被带出")
	assert.NotContains(t, srStr(crossResp), "数据库权限申请")
	assert.NotContains(t, srStr(crossResp), "孙乙")
}

func TestServiceRequestListEnrichmentQueriesInBatches(t *testing.T) {
	f := leNewFixture(t)
	ctx := context.Background()
	reqARouter := leRouter(f.handler, f.tenantA, f.reqA.ID, "end_user", "Sales")

	for i := 0; i < 2; i++ {
		cat, err := createServiceCatalogForTest(ctx, f.scSvc, fmt.Sprintf("补充目录 %d", i), "software", "目录批量富化", 1, f.tenantA, "enabled", 0, 0)
		require.NoError(t, err)
		resp := srDoReq(t, reqARouter, http.MethodPost, "/api/v1/service-requests", dto.CreateServiceRequestRequest{
			CatalogID: cat.ID, Title: fmt.Sprintf("补充申请 %d", i), Reason: "批量富化", ComplianceAck: true,
		})
		require.Equal(t, common.SuccessCode, resp.Code, "body=%s", srStr(resp))
	}

	req2 := leCreateUser(t, f.client, f.tenantA, "le-req-a2-"+srUID(), "李雷", "end_user", "Sales")
	req2Router := leRouter(f.handler, f.tenantA, req2.ID, "end_user", "Sales")
	resp2 := srDoReq(t, req2Router, http.MethodPost, "/api/v1/service-requests", dto.CreateServiceRequestRequest{
		CatalogID: f.catalogA, Title: "同目录第二申请人", Reason: "批量富化", ComplianceAck: true,
	})
	require.Equal(t, common.SuccessCode, resp2.Code, "body=%s", srStr(resp2))

	var catalogQueries, userQueries int
	f.client.Intercept(baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			switch q.(type) {
			case *ent.ServiceCatalogQuery:
				catalogQueries++
			case *ent.UserQuery:
				userQueries++
			}
			return next.Query(ctx, q)
		})
	}))

	admin := leRouter(f.handler, f.tenantA, f.adminA.ID, "admin", "IT")
	resp := srDoReq(t, admin, http.MethodGet, "/api/v1/service-requests", nil)
	require.Equal(t, common.SuccessCode, resp.Code, "body=%s", srStr(resp))
	items := leListItems(t, resp)
	require.Len(t, items, 4)

	names := make(map[string]bool)
	for _, item := range items {
		catalog, ok := item["catalog"].(map[string]interface{})
		require.True(t, ok, "catalog missing: %v", item)
		names[catalog["name"].(string)] = true
		requester, ok := item["requester"].(map[string]interface{})
		require.True(t, ok, "requester missing: %v", item)
		assert.NotEmpty(t, requester["name"])
	}
	assert.True(t, names["VPN 权限申请"])
	assert.True(t, names["补充目录 0"])
	assert.True(t, names["补充目录 1"])
	assert.Equal(t, 1, catalogQueries, "本页多个不同目录项必须一次批量查询，不能逐条 N+1")
	assert.Equal(t, 1, userQueries, "本页多个不同申请人必须一次批量查询")
}
