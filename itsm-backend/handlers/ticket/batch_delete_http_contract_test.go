package ticket

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/ticket"
	"itsm-backend/middleware"
	ticketrepo "itsm-backend/repository/ticket"
)

// QA-0440 的 HTTP 层契约：批量删除被拒绝时，客户端必须拿到
//   - 409 + 业务码 4090（可预期的前置条件失败，不是 500「操作失败」），
//   - 真实文案「请求 N 条，实际删除 M 条」（曾被 FailWithErr 兜底文案吞掉），
//   - 零业务副作用（曾被部分软删，API 却报整体失败），
//   - 不泄露他租户资源是否存在。
//
// 这里必须走真实 Handler + Router + Ent 仓储，只测 Service 无法证明
// failTicketOperation 的路由与文案透传确实生效。

type batchDeleteHTTPLayer struct {
	client  *ent.Client
	ctx     context.Context
	router  *gin.Engine
	tenantA int
	tenantB int
	userA   int
	userB   int
}

func newBatchDeleteHTTPLayer(t *testing.T) *batchDeleteHTTPLayer {
	t.Helper()
	gin.SetMode(gin.TestMode)
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:batch_delete_http_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	tenantA := client.Tenant.Create().SetName("A").SetCode("bd-a").SetDomain("a.test").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("B").SetCode("bd-b").SetDomain("b.test").SetStatus("active").SaveX(ctx)
	adminA := client.User.Create().SetUsername("bd-a-admin").SetEmail("a@bd.test").SetName("A Admin").
		SetPasswordHash("h").SetRole("super_admin").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	agentB := client.User.Create().SetUsername("bd-b-agent").SetEmail("b@bd.test").SetName("B Agent").
		SetPasswordHash("h").SetRole("agent").SetActive(true).SetTenantID(tenantB.ID).SaveX(ctx)

	h := NewHandler(NewService(
		NewEntRepository(ticketrepo.NewEntRepository(client, logger), client),
		nil, nil, logger,
	))
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenantA.ID)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantA.ID})
		c.Set("user_id", adminA.ID)
		// gin.GetString 只做 string 断言；Ent 的 user.Role 是有名类型，
		// 直接塞进去会让 handler 读到空角色、走进行级归属分支。
		c.Set("role", string(adminA.Role))
	})
	// 与 router/ticket_routes.go 同一条注册路径，只是权限中间件由上游门禁覆盖。
	r.POST("/api/v1/tickets/batch-delete", h.BatchDeleteTickets)

	return &batchDeleteHTTPLayer{
		client: client, ctx: ctx, router: r,
		tenantA: tenantA.ID, tenantB: tenantB.ID, userA: adminA.ID, userB: agentB.ID,
	}
}

func (fx *batchDeleteHTTPLayer) create(t *testing.T, tenantID int, number string) int {
	t.Helper()
	requester := fx.userA
	if tenantID == fx.tenantB {
		requester = fx.userB
	}
	row, err := fx.client.Ticket.Create().
		SetTitle(number).SetTicketNumber(number).SetType("incident").
		SetPriority("medium").SetStatus("open").
		SetRequesterID(requester).SetTenantID(tenantID).
		Save(fx.ctx)
	require.NoError(t, err)
	return row.ID
}

type batchDeleteResponse struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

func (fx *batchDeleteHTTPLayer) post(t *testing.T, ids ...int) (int, batchDeleteResponse, string) {
	t.Helper()
	body := `{"ticketIds":[` + strings.Trim(joinInts(ids), ",") + `]}`
	w := httptest.NewRecorder()
	fx.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/tickets/batch-delete",
		strings.NewReader(body)))
	var parsed batchDeleteResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &parsed), "响应必须是统一信封：%s", w.Body.String())
	return w.Code, parsed, w.Body.String()
}

func joinInts(ids []int) string {
	var sb strings.Builder
	for _, id := range ids {
		sb.WriteString(fmt.Sprintf("%d,", id))
	}
	return sb.String()
}

func (fx *batchDeleteHTTPLayer) deletedAt(t *testing.T, id int) *time.Time {
	t.Helper()
	row, err := fx.client.Ticket.Query().Where(ticket.IDEQ(id)).Only(fx.ctx)
	require.NoError(t, err, "软删行仍在表内，必须能读回工单 %d", id)
	return row.DeletedAt
}

// 拒绝路径：HTTP 状态、业务码、文案、零副作用四项同时成立。
func TestBatchDeleteHTTP_RejectedBatchReportsConflictWithRealMessage(t *testing.T) {
	fx := newBatchDeleteHTTPLayer(t)
	own := fx.create(t, fx.tenantA, "TKT-BD-A-1")

	status, resp, raw := fx.post(t, own, 98765432)

	require.Equal(t, http.StatusConflict, status,
		"整批拒绝必须是 409 前置条件失败，不能兜底成 500：%s", raw)
	require.Equal(t, common.ConflictCode, resp.Code)
	require.Contains(t, resp.Message, "批量删除未完成",
		"真实语义文案必须透传，不能只剩「操作失败」：%s", resp.Message)
	require.Contains(t, resp.Message, "请求 2 条，实际删除 0 条")
	require.Nil(t, fx.deletedAt(t, own), "被拒绝的批次必须零业务副作用")
}

// 跨租户拒绝：既不删任何行，也不通过响应暴露他租工单是否存在。
func TestBatchDeleteHTTP_CrossTenantRejectionLeaksNothing(t *testing.T) {
	fx := newBatchDeleteHTTPLayer(t)
	own := fx.create(t, fx.tenantA, "TKT-BD-A-2")
	foreign := fx.create(t, fx.tenantB, "TKT-BD-SECRET-9527")

	status, resp, raw := fx.post(t, own, foreign)

	require.Equal(t, http.StatusConflict, status, "夹带他租 ID 必须整批拒绝：%s", raw)
	require.Equal(t, common.ConflictCode, resp.Code)
	require.Contains(t, resp.Message, "批量删除未完成", "跨租拒绝同样必须给出真实文案：%s", resp.Message)
	require.NotContains(t, raw, "TKT-BD-SECRET-9527", "响应不得回显他租户工单编号")

	// 存在性探针必须不可区分：他租 ID 与根本不存在的 ID 得到同一段文案，
	// 否则调用方能靠差异枚举出其他租户有哪些工单。
	_, probe, probeRaw := fx.post(t, own, 98765432)
	require.Equal(t, resp.Message, probe.Message,
		"跨租拒绝与不存在拒绝的文案必须一致，否则构成存在性oracle：%s / %s", resp.Message, probeRaw)

	require.Nil(t, fx.deletedAt(t, own), "本租户行不得因被拒批次被软删")
	require.Nil(t, fx.deletedAt(t, foreign), "他租户行更不得被软删")
}

// 成功路径 + 重试语义：首次真实落库，重发同一批次报「零删除」而非假成功。
func TestBatchDeleteHTTP_SuccessThenRetryReportsZero(t *testing.T) {
	fx := newBatchDeleteHTTPLayer(t)
	ids := []int{fx.create(t, fx.tenantA, "TKT-BD-A-3"), fx.create(t, fx.tenantA, "TKT-BD-A-4")}

	status, resp, raw := fx.post(t, ids...)
	require.Equal(t, http.StatusOK, status, "全合法批次应成功：%s", raw)
	require.Equal(t, common.SuccessCode, resp.Code)
	require.EqualValues(t, len(ids), resp.Data["deletedCount"], "deletedCount 必须等于真实删除条数")
	for _, id := range ids {
		require.NotNil(t, fx.deletedAt(t, id), "成功批次必须真实软删工单 %d", id)
	}

	retryStatus, retryResp, _ := fx.post(t, ids...)
	require.Equal(t, http.StatusConflict, retryStatus, "重试已删除批次必须报拒绝，不能返回 200 假成功")
	require.Contains(t, retryResp.Message, "请求 2 条，实际删除 0 条")
}
