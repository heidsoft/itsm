package ticket

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"itsm-backend/ent/enttest"
	"itsm-backend/internal/services"
	"itsm-backend/middleware"
	ticketrepo "itsm-backend/repository/ticket"
)

// QA-0403：工单更新路径的 category_id 跨租引用写入。
//
// 创建路径（TicketCoreService.Create）用 ticketcategory.IDEQ + TenantIDEQ 校验分类归属，
// 更新路径（Service.Update → repository.Update / UpdateWithTxHook）直接 SetCategoryID，
// 且 ticket.category_id 没有外键约束（ent/schema/ticket.go 只有索引），
// 因此 PUT/PATCH /api/v1/tickets/:id 可以把工单指向他租分类主键并落库成功。
//
// 断言必须落在「行内容」而不只是 HTTP 状态：返回 4xx 但已经写过一次分类，
// 或返回 200 但分类未变，都不能算守住。
func TestUpdate_RejectsCrossTenantCategory(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:ticket_update_category_tenant?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	tenantA, err := client.Tenant.Create().SetName("A").SetCode("t-a-cat").Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().SetName("B").SetCode("t-b-cat").Save(ctx)
	require.NoError(t, err)
	requester, err := client.User.Create().
		SetUsername("req-cat").SetEmail("req-cat@example.com").SetName("Req").
		SetPasswordHash("h").SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)

	catA, err := client.TicketCategory.Create().
		SetName("本租分类").SetCode("cat-a").SetTenantID(tenantA.ID).SetIsActive(true).Save(ctx)
	require.NoError(t, err)
	catB, err := client.TicketCategory.Create().
		SetName("他租分类").SetCode("cat-b").SetTenantID(tenantB.ID).SetIsActive(true).Save(ctx)
	require.NoError(t, err)

	// 两个租户的主键必须错开：若 catB.ID 恰好等于 catA.ID，
	// 「没校验」与「校验通过」在断言上不可区分，本文件会变成假绿。
	require.NotEqual(t, catA.ID, catB.ID, "跨租分类主键必须不同，否则本回归无意义")

	tk, err := client.Ticket.Create().
		SetTitle("更新路径跨租分类回归").SetTicketNumber("TK-CAT-1").SetStatus("open").
		SetRequesterID(requester.ID).SetTenantID(tenantA.ID).
		SetCategoryID(catA.ID).Save(ctx)
	require.NoError(t, err)

	svc := NewService(
		NewEntRepository(ticketrepo.NewEntRepository(client, logger), client),
		service.NewTicketServiceForTest(client, logger),
		nil, logger,
	)

	crossID := catB.ID
	_, err = svc.Update(ctx, tenantA.ID, tk.ID, &UpdateParams{CategoryID: &crossID}, requester.ID, "super_admin")
	// 文案被 isUserInputUpdateError 的模式表依赖：改掉它会把 400 静默退化成 500。
	require.ErrorContains(t, err, "工单分类不存在或不可用")

	reloaded, err := client.Ticket.Get(ctx, tk.ID)
	require.NoError(t, err)
	require.Equal(t, catA.ID, reloaded.CategoryID, "拒绝后工单必须仍指向本租分类")

	// 正向对照：同租户分类必须照常写入，避免「一律拒绝」式的假修复。
	catOwn, err := client.TicketCategory.Create().
		SetName("本租第二分类").SetCode("cat-a2").SetTenantID(tenantA.ID).SetIsActive(true).Save(ctx)
	require.NoError(t, err)
	ownID := catOwn.ID

	updated, err := svc.Update(ctx, tenantA.ID, tk.ID, &UpdateParams{CategoryID: &ownID}, requester.ID, "super_admin")
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.Equal(t, ownID, client.Ticket.GetX(ctx, tk.ID).CategoryID)
}

// 同一缺口经生产路由入口（PUT /api/v1/tickets/:id，权限 ticket:update）可达，
// 且子任务更新复用同一 Service.Update，因此 HTTP 面必须一并锁住。
func TestUpdateTicketHandler_CrossTenantCategoryNotPersisted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client := enttest.Open(t, "sqlite3", "file:ticket_handler_category_tenant?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	tenantA, err := client.Tenant.Create().SetName("A").SetCode("t-a-hcat").Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().SetName("B").SetCode("t-b-hcat").Save(ctx)
	require.NoError(t, err)
	requester, err := client.User.Create().
		SetUsername("req-hcat").SetEmail("req-hcat@example.com").SetName("Req").
		SetPasswordHash("h").SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)

	catA, err := client.TicketCategory.Create().
		SetName("本租分类").SetCode("hcat-a").SetTenantID(tenantA.ID).SetIsActive(true).Save(ctx)
	require.NoError(t, err)
	catB, err := client.TicketCategory.Create().
		SetName("他租分类").SetCode("hcat-b").SetTenantID(tenantB.ID).SetIsActive(true).Save(ctx)
	require.NoError(t, err)
	require.NotEqual(t, catA.ID, catB.ID)

	tk, err := client.Ticket.Create().
		SetTitle("HTTP 更新路径跨租分类回归").SetTicketNumber("TK-CAT-2").SetStatus("open").
		SetRequesterID(requester.ID).SetTenantID(tenantA.ID).
		SetCategoryID(catA.ID).Save(ctx)
	require.NoError(t, err)

	h := NewHandler(NewService(
		NewEntRepository(ticketrepo.NewEntRepository(client, logger), client),
		service.NewTicketServiceForTest(client, logger),
		nil, logger,
	))

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenantA.ID)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantA.ID})
		c.Set("user_id", requester.ID)
		c.Set("role", "super_admin")
	})
	r.PUT("/api/v1/tickets/:id", h.UpdateTicket)
	r.PATCH("/api/v1/tickets/:id", h.UpdateTicket)

	call := func(method, path, body string) (int, int) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		var resp struct {
			Code int `json:"code"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return w.Code, resp.Code
	}

	body := `{"categoryId":` + strconv.Itoa(catB.ID) + `,"version":` + strconv.Itoa(tk.Version) + `}`
	status, code := call(http.MethodPut, "/api/v1/tickets/"+strconv.Itoa(tk.ID), body)
	require.Equal(t, http.StatusBadRequest, status, "跨租分类是用户输入错误，必须是 400 而不是 500")
	require.Equal(t, 1001, code)
	require.Equal(t, catA.ID, client.Ticket.GetX(ctx, tk.ID).CategoryID, "拒绝后工单必须仍指向本租分类")

	status, code = call(http.MethodPatch, "/api/v1/tickets/"+strconv.Itoa(tk.ID), body)
	require.Equal(t, http.StatusBadRequest, status, "PATCH 与 PUT 共用 buildUpdateParams，必须同样拒绝")
	require.Equal(t, 1001, code)
	require.Equal(t, catA.ID, client.Ticket.GetX(ctx, tk.ID).CategoryID)

	// 正向对照：同租户分类经 HTTP 必须真的写入。
	version := client.Ticket.GetX(ctx, tk.ID).Version
	ownBody := `{"categoryId":` + strconv.Itoa(catA.ID) + `,"version":` + strconv.Itoa(version) + `}`
	status, code = call(http.MethodPut, "/api/v1/tickets/"+strconv.Itoa(tk.ID), ownBody)
	require.Equal(t, http.StatusOK, status, "同租户分类必须成功，避免一律拒绝式假修复")
	require.Equal(t, 0, code)
	require.Equal(t, catA.ID, client.Ticket.GetX(ctx, tk.ID).CategoryID)
}
