package router

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/schema"
	"itsm-backend/handlers/service_catalog"
	"itsm-backend/middleware"
)

const serviceCatalogApprovalChainSecret = "service-catalog-approval-chain-secret"

// catalogApprovalChainWire 是目录审批链绑定的 HTTP 契约形状。
// 字段名按 camelCase 断言——契约错一半就是前端拿不到字段。
type catalogApprovalChainWire struct {
	ID                  int      `json:"id"`
	Name                string   `json:"name"`
	RequiresApproval    bool     `json:"requiresApproval"`
	ApprovalChainID     int      `json:"approvalChainId"`
	ApprovalChainStatus string   `json:"approvalChainStatus"`
	ApprovalChainName   string   `json:"approvalChainName"`
	ApprovalLevel       int      `json:"approvalLevel"`
	Approvers           []int    `json:"approvers"`
	AvailableRegions    []string `json:"availableRegions"`
	AvailableSpecs      []string `json:"availableSpecs"`
}

type catalogApprovalChainEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// catalogApprovalChainFixture 承载租户、两条审批链与真实路由。
type catalogApprovalChainFixture struct {
	r          *gin.Engine
	client     *ent.Client
	tenantID   int
	otherTID   int
	adminID    int
	adminName  string
	chainA     int
	chainB     int
	otherChain int
}

func setupCatalogApprovalChainRoutes(t *testing.T) *catalogApprovalChainFixture {
	t.Helper()
	dsn := fmt.Sprintf("file:router_catalog_approval_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	ctx := t.Context()

	tenant, err := client.Tenant.Create().
		SetName("CatalogApprovalTenant").
		SetCode(fmt.Sprintf("CAT%d", time.Now().UnixNano()%100000)).
		SetDomain("catalog-approval.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	other, err := client.Tenant.Create().
		SetName("CatalogApprovalOther").
		SetCode(fmt.Sprintf("CAO%d", time.Now().UnixNano()%100000)).
		SetDomain("catalog-approval-other.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	admin, err := client.User.Create().
		SetUsername(fmt.Sprintf("cat-approval-admin-%d", time.Now().UnixNano())).
		SetEmail(fmt.Sprintf("cat-approval-admin-%d@example.com", time.Now().UnixNano())).
		SetName("Catalog Approval Admin").
		SetPasswordHash("hash").
		SetRole("super_admin").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	mkChain := func(name, entityType string, tenantID int) int {
		chain, cerr := client.ApprovalChain.Create().
			SetName(name).
			SetEntityType(entityType).
			SetStatus("active").
			SetTenantID(tenantID).
			SetChain([]schema.ApprovalChainStep{{
				Level: 1, Role: "manager", Name: "一级审批", IsRequired: true,
			}}).
			Save(ctx)
		require.NoError(t, cerr)
		return chain.ID
	}

	logger := zaptest.NewLogger(t).Sugar()
	svc := service_catalog.NewService(service_catalog.NewEntRepository(client), logger)

	// 走真实 SetupRoutes：鉴权 + 权限码 + 路由注册全部是生产接线，
	// 只测 handler 直挂会漏掉「路由没接」与「权限码没注册」这类缺陷。
	gin.SetMode(gin.TestMode)
	r := gin.New()
	SetupRoutes(r, &RouterConfig{
		JWTSecret:             serviceCatalogApprovalChainSecret,
		Logger:                logger,
		Client:                client,
		ServiceCatalogHandler: service_catalog.NewHandler(svc),
	})

	f := &catalogApprovalChainFixture{
		r:          r,
		client:     client,
		tenantID:   tenant.ID,
		otherTID:   other.ID,
		adminID:    admin.ID,
		adminName:  admin.Name,
		chainA:     mkChain("RouteChainA", "service_request", tenant.ID),
		chainB:     mkChain("RouteChainB", "service_request", tenant.ID),
		otherChain: mkChain("RouteOtherTenantChain", "service_request", other.ID),
	}

	return f
}

// doCatalogApprovalChainRequest 走真实 HTTP 入口（含鉴权），返回状态码与响应信封。
func (f *catalogApprovalChainFixture) doCatalogApprovalChainRequest(t *testing.T, method, path string, body interface{}) (int, catalogApprovalChainEnvelope) {
	t.Helper()
	token, err := middleware.GenerateAccessToken(f.adminID, f.adminName, "super_admin", f.tenantID, serviceCatalogApprovalChainSecret, time.Hour)
	require.NoError(t, err)

	var reader *bytes.Reader
	if body != nil {
		b, merr := json.Marshal(body)
		require.NoError(t, merr)
		reader = bytes.NewReader(b)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req)

	var env catalogApprovalChainEnvelope
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), "body=%s", w.Body.String())
	return w.Code, env
}

func decodeCatalogApprovalChain(t *testing.T, env catalogApprovalChainEnvelope) catalogApprovalChainWire {
	t.Helper()
	var wire catalogApprovalChainWire
	require.NoError(t, json.Unmarshal(env.Data, &wire), "data=%s", string(env.Data))
	return wire
}

// TestRoute_CatalogApprovalChainBinding 覆盖目录级审批链绑定的真实 HTTP 契约。
//
// 覆盖点（AGENTS.md §9：Handler 契约测试断言 HTTP status、业务 code、camelCase DTO）：
//   - 创建时带 approvalChainId → 落库且响应回显 camelCase 字段；
//   - 更新时改绑 → 回读一致；
//   - 更新时显式传 0 → 清除绑定（PATCH 语义：缺席保持原值、0 才是清除）；
//   - 绑定跨租户链 → HTTP 400 + 字段级中文文案；
//   - 绑定不存在的链 → HTTP 400；
//   - 绑定已停用链 → HTTP 400；
//   - 读面回显绑定状态（ok）与失效状态（如实披露，不静默清零）。
func TestRoute_CatalogApprovalChainBinding(t *testing.T) {
	f := setupCatalogApprovalChainRoutes(t)

	// 1) 创建目录时绑定 chainA。
	status, env := f.doCatalogApprovalChainRequest(t, http.MethodPost, "/api/v1/service-catalogs", map[string]interface{}{
		"name":             "目录A",
		"category":         "software",
		"requiresApproval": true,
		"approvalChainId":  f.chainA,
	})
	require.Equal(t, http.StatusOK, status, "body=%s", env.Message)
	created := decodeCatalogApprovalChain(t, env)
	require.Equal(t, f.chainA, created.ApprovalChainID, "创建响应必须回显绑定的链")
	require.Equal(t, "ok", created.ApprovalChainStatus, "有效绑定的状态必须是 ok")
	require.Equal(t, "RouteChainA", created.ApprovalChainName, "有效绑定必须回显链名称")
	require.True(t, created.RequiresApproval)
	// 契约：数组字段恒为数组，不能是 null。
	require.NotNil(t, created.Approvers, "approvers 恒为数组")
	require.NotNil(t, created.AvailableRegions, "availableRegions 恒为数组")
	require.NotNil(t, created.AvailableSpecs, "availableSpecs 恒为数组")

	// 2) GET 读面回显绑定。
	status, env = f.doCatalogApprovalChainRequest(t, http.MethodGet, fmt.Sprintf("/api/v1/service-catalogs/%d", created.ID), nil)
	require.Equal(t, http.StatusOK, status, "body=%s", env.Message)
	got := decodeCatalogApprovalChain(t, env)
	require.Equal(t, f.chainA, got.ApprovalChainID)
	require.Equal(t, "ok", got.ApprovalChainStatus)

	// 3) 改绑到 chainB。
	status, env = f.doCatalogApprovalChainRequest(t, http.MethodPut, fmt.Sprintf("/api/v1/service-catalogs/%d", created.ID), map[string]interface{}{
		"approvalChainId": f.chainB,
	})
	require.Equal(t, http.StatusOK, status, "body=%s", env.Message)
	updated := decodeCatalogApprovalChain(t, env)
	require.Equal(t, f.chainB, updated.ApprovalChainID, "改绑后必须回显新链")
	require.Equal(t, "ok", updated.ApprovalChainStatus)

	// 4) 显式清除绑定（PATCH 语义：0 才是清除，缺席是保持原值）。
	status, env = f.doCatalogApprovalChainRequest(t, http.MethodPut, fmt.Sprintf("/api/v1/service-catalogs/%d", created.ID), map[string]interface{}{
		"approvalChainId": 0,
	})
	require.Equal(t, http.StatusOK, status, "body=%s", env.Message)
	cleared := decodeCatalogApprovalChain(t, env)
	require.Equal(t, 0, cleared.ApprovalChainID, "显式 0 必须清除绑定")
	require.Empty(t, cleared.ApprovalChainStatus, "未绑定时状态为空串")

	// 5) 缺席保持原值（不能被当成清除）。
	_, env = f.doCatalogApprovalChainRequest(t, http.MethodPut, fmt.Sprintf("/api/v1/service-catalogs/%d", created.ID), map[string]interface{}{
		"approvalChainId": f.chainA,
	})
	require.Equal(t, common.SuccessCode, env.Code, "成功响应的业务码必须是 common.SuccessCode（值为 0）")
	_, env = f.doCatalogApprovalChainRequest(t, http.MethodPut, fmt.Sprintf("/api/v1/service-catalogs/%d", created.ID), map[string]interface{}{
		"name": "目录A-改名",
	})
	require.Equal(t, common.SuccessCode, env.Code, "成功响应的业务码必须是 common.SuccessCode（值为 0）")
	kept := decodeCatalogApprovalChain(t, env)
	require.Equal(t, f.chainA, kept.ApprovalChainID, "字段缺席必须保持原绑定，不得被当成清除")

	// 6) 跨租户审批链绑定被拒绝（HTTP 400 + 字段级中文文案）。
	status, env = f.doCatalogApprovalChainRequest(t, http.MethodPut, fmt.Sprintf("/api/v1/service-catalogs/%d", created.ID), map[string]interface{}{
		"approvalChainId": f.otherChain,
	})
	require.Equal(t, http.StatusBadRequest, status, "跨租户绑定必须 HTTP 400")
	require.Equal(t, common.ParamErrorCode, env.Code, "业务码必须是参数错误")
	require.Contains(t, env.Message, "租户", "跨租户文案必须点明租户归属问题")

	// 7) 不存在的审批链绑定被拒绝。
	status, env = f.doCatalogApprovalChainRequest(t, http.MethodPut, fmt.Sprintf("/api/v1/service-catalogs/%d", created.ID), map[string]interface{}{
		"approvalChainId": 987654,
	})
	require.Equal(t, http.StatusBadRequest, status, "绑定不存在的链必须 HTTP 400")
	require.Contains(t, env.Message, "不存在")

	// 8) 已停用的审批链绑定被拒绝。
	require.NoError(t, f.client.ApprovalChain.UpdateOneID(f.chainB).SetStatus("inactive").Exec(t.Context()))
	status, env = f.doCatalogApprovalChainRequest(t, http.MethodPut, fmt.Sprintf("/api/v1/service-catalogs/%d", created.ID), map[string]interface{}{
		"approvalChainId": f.chainB,
	})
	require.Equal(t, http.StatusBadRequest, status, "绑定已停用链必须 HTTP 400")
	require.Contains(t, env.Message, "停用")

	// 9) 实体类型不符的审批链绑定被拒绝（工单链不能绑到服务目录）。
	ticketChain, err := f.client.ApprovalChain.Create().
		SetName("RouteTicketChain").
		SetEntityType("ticket").
		SetStatus("active").
		SetTenantID(f.tenantID).
		SetChain([]schema.ApprovalChainStep{{
			Level: 1, Role: "manager", Name: "工单审批", IsRequired: true,
		}}).
		Save(t.Context())
	require.NoError(t, err)
	status, env = f.doCatalogApprovalChainRequest(t, http.MethodPut, fmt.Sprintf("/api/v1/service-catalogs/%d", created.ID), map[string]interface{}{
		"approvalChainId": ticketChain.ID,
	})
	require.Equal(t, http.StatusBadRequest, status, "绑定实体类型不符的链必须 HTTP 400")
	require.Contains(t, env.Message, "service_request")

	// 10) 失效绑定在读面如实披露，不静默清零。
	require.NoError(t, f.client.ApprovalChain.UpdateOneID(f.chainA).SetStatus("inactive").Exec(t.Context()))
	status, env = f.doCatalogApprovalChainRequest(t, http.MethodGet, fmt.Sprintf("/api/v1/service-catalogs/%d", created.ID), nil)
	require.Equal(t, http.StatusOK, status)
	invalid := decodeCatalogApprovalChain(t, env)
	require.Equal(t, f.chainA, invalid.ApprovalChainID, "失效绑定不得被静默清零")
	require.Equal(t, "inactive", invalid.ApprovalChainStatus, "失效绑定必须在读面如实披露")
	require.Equal(t, "RouteChainA", invalid.ApprovalChainName, "失效绑定仍应回显原链名，便于定位")
}
