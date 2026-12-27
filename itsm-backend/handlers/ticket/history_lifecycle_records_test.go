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
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/ticketworkflowrecord"
	service "itsm-backend/internal/services"
	"itsm-backend/middleware"
	ticketrepo "itsm-backend/repository/ticket"
	"itsm-backend/service/sla"
)

// QA-0439 复验三项 FAIL 的 HTTP 链路级回归：
//
//	① POST /tickets/:id/escalate 真实升级不入历史（补写只在 internal/services 版本，HTTP 直达 repo）；
//	② POST /tickets/:id/resolve、/close 不落 workflow_records，历史只剩 uid=0 的空名合成条目；
//	③ repository/ticket toDomainModel 漏映射 RatedAt/RatedBy/Rating/RatingComment，
//	   已落库的评价永远不出现在 /history。
//
// 断言全部走真实 Router/Handler → Service → EntRepository → SQLite，不 mock 服务层。

type historyLifecycleFixture struct {
	client    *ent.Client
	tenant    *ent.Tenant
	requester *ent.User
	agent     *ent.User
	router    *gin.Engine
}

// newHistoryLifecycleFixture 建两个同租用户（申请人/坐席）与一个真实 Handler，
// 历史读面走生产装配的 internal/services.TicketService.GetTicketActivity。
func newHistoryLifecycleFixture(t *testing.T, name string) *historyLifecycleFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:ticket_history_%s_%d?mode=memory&cache=shared&_fk=1", name, time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })

	tenant := client.Tenant.Create().
		SetName("hist-" + name).SetCode("hist-" + name).SetDomain("hist-" + name + ".test").SetStatus("active").
		SaveX(ctx)
	requester := client.User.Create().
		SetUsername("requester-" + name).SetName("申请人-" + name).
		SetEmail("requester-" + name + "@example.com").SetPasswordHash("hash").
		SetTenantID(tenant.ID).SetActive(true).SaveX(ctx)
	agent := client.User.Create().
		SetUsername("agent-" + name).SetName("坐席-" + name).
		SetEmail("agent-" + name + "@example.com").SetPasswordHash("hash").
		SetTenantID(tenant.ID).SetActive(true).SaveX(ctx)

	monitor := service.NewSLAMonitorService(client, logger)
	monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	productionSvc := service.NewTicketServiceForTest(client, logger)
	repo := NewEntRepository(ticketrepo.NewEntRepository(client, logger), client)
	h := NewHandler(NewService(repo, productionSvc, monitor, logger))

	// 以坐席身份（非申请人）操作，便于断言操作者不是申请人兜底值。
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenant.ID)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant.ID})
		c.Set("user_id", agent.ID)
		c.Set("role", "admin")
	})
	r.POST("/api/v1/tickets/:id/escalate", h.EscalateTicket)
	r.POST("/api/v1/tickets/:id/resolve", h.ResolveTicket)
	r.POST("/api/v1/tickets/:id/close", h.CloseTicket)
	r.PUT("/api/v1/tickets/:id/status", h.UpdateTicketStatus)
	r.PUT("/api/v1/tickets/:id", h.UpdateTicket)
	r.GET("/api/v1/tickets/:id/history", h.GetTicketActivity)

	return &historyLifecycleFixture{client: client, tenant: tenant, requester: requester, agent: agent, router: r}
}

func (f *historyLifecycleFixture) makeTicket(t *testing.T, number, status string) *ent.Ticket {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(time.Hour)
	tk := f.client.Ticket.Create().
		SetTitle("历史链路工单 " + number).
		SetTicketNumber("T-HIST-" + number).
		SetDescription("desc").
		SetPriority("high").
		SetType("incident").
		SetStatus(status).
		SetRequesterID(f.requester.ID).
		SetAssigneeID(f.agent.ID).
		SetTenantID(f.tenant.ID).
		SetSLAResolutionDeadline(deadline).
		SaveX(ctx)
	f.client.SLAState.Create().
		SetTenantID(f.tenant.ID).SetAggregateType("ticket").SetAggregateID(tk.ID).
		SetResolutionDeadline(deadline).SetStatus("active").SaveX(ctx)
	return tk
}

func (f *historyLifecycleFixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	f.router.ServeHTTP(w, req)
	return w
}

type historyActivity struct {
	Action   string      `json:"action"`
	Details  string      `json:"details"`
	UserID   interface{} `json:"userId"`
	UserName string      `json:"userName"`
}

func (f *historyLifecycleFixture) history(t *testing.T, ticketID int) []historyActivity {
	t.Helper()
	w := f.do(t, http.MethodGet, fmt.Sprintf("/api/v1/tickets/%d/history", ticketID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var env struct {
		Data []historyActivity `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), w.Body.String())
	return env.Data
}

func activitiesWithDetails(list []historyActivity, details string) []historyActivity {
	out := make([]historyActivity, 0, 1)
	for _, a := range list {
		if a.Details == details {
			out = append(out, a)
		}
	}
	return out
}

// ① 真实 escalate 必须落 workflow_records 并以真实操作者出现在 /history。
func TestEscalateRecordsWorkflowHistoryHTTP(t *testing.T) {
	ctx := context.Background()
	fx := newHistoryLifecycleFixture(t, "escalate")
	tk := fx.makeTicket(t, "ESC-1", "in_progress")

	w := fx.do(t, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/escalate", tk.ID),
		`{"reason":"VIP 客户追加要求"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	records, err := fx.client.TicketWorkflowRecord.Query().
		Where(
			ticketworkflowrecord.TicketIDEQ(tk.ID),
			ticketworkflowrecord.TenantIDEQ(fx.tenant.ID),
			ticketworkflowrecord.ActionEQ("escalate"),
		).All(ctx)
	require.NoError(t, err)
	require.Len(t, records, 1, "POST /tickets/:id/escalate 必须落一条 escalate workflow_record")
	require.Equal(t, fx.agent.ID, records[0].OperatorID, "操作者必须是认证上下文中的真实升级人")
	require.Equal(t, "VIP 客户追加要求", records[0].Reason)
	require.Equal(t, "in_progress", records[0].ToStatus)

	list := fx.history(t, tk.ID)
	matched := activitiesWithDetails(list, "升级工单")
	require.Len(t, matched, 1, "history 必须包含且仅包含一条升级条目，实际 %+v", list)
	require.Equal(t, float64(fx.agent.ID), matched[0].UserID)
	require.Equal(t, fx.agent.Name, matched[0].UserName, "升级条目必须富化真实操作者姓名")
}

// ② POST /tickets/:id/resolve 必须落 resolve record，且历史不再出现 uid=0 的合成重复条目。
func TestResolveRecordsWorkflowHistoryHTTP(t *testing.T) {
	ctx := context.Background()
	fx := newHistoryLifecycleFixture(t, "resolve")
	tk := fx.makeTicket(t, "RES-1", "in_progress")

	w := fx.do(t, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/resolve", tk.ID),
		`{"resolution":"已重启服务并验证"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	records, err := fx.client.TicketWorkflowRecord.Query().
		Where(
			ticketworkflowrecord.TicketIDEQ(tk.ID),
			ticketworkflowrecord.ActionEQ("resolve"),
		).All(ctx)
	require.NoError(t, err)
	require.Len(t, records, 1, "POST /tickets/:id/resolve 必须落一条 resolve workflow_record")
	require.Equal(t, fx.agent.ID, records[0].OperatorID)
	require.Equal(t, "已重启服务并验证", records[0].Comment)

	list := fx.history(t, tk.ID)
	matched := activitiesWithDetails(list, "工单已解决")
	require.Len(t, matched, 1, "解决条目只能有一条（record 优先，合成兜底须让位），实际 %+v", list)
	require.Equal(t, float64(fx.agent.ID), matched[0].UserID, "解决条目必须携带真实操作者，不能是 uid=0")
	require.Equal(t, fx.agent.Name, matched[0].UserName)
}

// ② 续 POST /tickets/:id/close 必须落 close record 并带真实操作者。
func TestCloseRecordsWorkflowHistoryHTTP(t *testing.T) {
	ctx := context.Background()
	fx := newHistoryLifecycleFixture(t, "close")
	tk := fx.makeTicket(t, "CLS-1", "resolved")
	fx.client.Ticket.UpdateOneID(tk.ID).SetResolvedAt(time.Now().Add(-time.Minute)).ExecX(ctx)

	w := fx.do(t, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/close", tk.ID), `{"closeNotes":"用户确认"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	records, err := fx.client.TicketWorkflowRecord.Query().
		Where(
			ticketworkflowrecord.TicketIDEQ(tk.ID),
			ticketworkflowrecord.ActionEQ("close"),
		).All(ctx)
	require.NoError(t, err)
	require.Len(t, records, 1, "POST /tickets/:id/close 必须落一条 close workflow_record")
	require.Equal(t, fx.agent.ID, records[0].OperatorID)

	list := fx.history(t, tk.ID)
	matched := activitiesWithDetails(list, "工单已关闭")
	require.Len(t, matched, 1, "关闭条目只能有一条，实际 %+v", list)
	require.Equal(t, float64(fx.agent.ID), matched[0].UserID)
	require.Equal(t, fx.agent.Name, matched[0].UserName)
}

// ② 续 PUT /tickets/:id/status 写 resolved 是解决的第二可达入口，同样必须留痕。
func TestUpdateStatusResolvedRecordsWorkflowHistoryHTTP(t *testing.T) {
	ctx := context.Background()
	fx := newHistoryLifecycleFixture(t, "status-resolve")
	tk := fx.makeTicket(t, "STS-1", "in_progress")

	w := fx.do(t, http.MethodPut, fmt.Sprintf("/api/v1/tickets/%d/status", tk.ID), `{"status":"resolved"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	records, err := fx.client.TicketWorkflowRecord.Query().
		Where(
			ticketworkflowrecord.TicketIDEQ(tk.ID),
			ticketworkflowrecord.ActionEQ("resolve"),
		).All(ctx)
	require.NoError(t, err)
	require.Len(t, records, 1, "PUT /tickets/:id/status 写 resolved 必须落 resolve workflow_record")
	require.Equal(t, fx.agent.ID, records[0].OperatorID)

	list := fx.history(t, tk.ID)
	matched := activitiesWithDetails(list, "工单已解决")
	require.Len(t, matched, 1, "解决条目只能有一条，实际 %+v", list)
	require.Equal(t, float64(fx.agent.ID), matched[0].UserID)
	require.Equal(t, fx.agent.Name, matched[0].UserName)
}

// ③ 已落库的满意度评价必须经 repo 领域映射出现在 /history（rated 条目带评价人）。
func TestHistoryRatedEntryFromPersistedRating(t *testing.T) {
	ctx := context.Background()
	fx := newHistoryLifecycleFixture(t, "rated")
	tk := fx.makeTicket(t, "RAT-1", "closed")
	ratedAt := time.Now().Add(-10 * time.Minute)
	fx.client.Ticket.UpdateOneID(tk.ID).
		SetRating(5).SetRatingComment("处理很快，问题已解决").
		SetRatedAt(ratedAt).SetRatedBy(fx.requester.ID).
		SetResolvedAt(ratedAt.Add(-20 * time.Minute)).
		SetClosedAt(ratedAt.Add(-5 * time.Minute)).
		ExecX(ctx)

	list := fx.history(t, tk.ID)
	matched := activitiesWithDetails(list, "满意度评价")
	require.Len(t, matched, 1, "已评价工单的 /history 必须包含 rated 条目，实际 %+v", list)
	require.Equal(t, float64(fx.requester.ID), matched[0].UserID, "rated 条目必须带评价人 ID")
	require.Equal(t, fx.requester.Name, matched[0].UserName, "rated 条目必须富化评价人姓名")

	// 无 records 兜底仍生效：closed 合成条目存在（防映射修复把兜底一并抹掉）。
	require.Len(t, activitiesWithDetails(list, "工单已关闭"), 1)
}

// ② 续 PUT /tickets/:id 是详情页/看板写 resolved、closed 的第三个入口，同样必须留痕。
func TestUpdateTicketLifecycleRecordsHistoryHTTP(t *testing.T) {
	t.Run("resolved", func(t *testing.T) {
		ctx := context.Background()
		fx := newHistoryLifecycleFixture(t, "put-resolve")
		tk := fx.makeTicket(t, "PUT-RES-1", "in_progress")

		w := fx.do(t, http.MethodPut, fmt.Sprintf("/api/v1/tickets/%d", tk.ID),
			fmt.Sprintf(`{"status":"resolved","resolution":"已处理","version":%d}`, tk.Version))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		records, err := fx.client.TicketWorkflowRecord.Query().
			Where(
				ticketworkflowrecord.TicketIDEQ(tk.ID),
				ticketworkflowrecord.ActionEQ("resolve"),
			).All(ctx)
		require.NoError(t, err)
		require.Len(t, records, 1, "PUT /tickets/:id 写 resolved 必须落 resolve workflow_record")
		require.Equal(t, fx.agent.ID, records[0].OperatorID)

		list := fx.history(t, tk.ID)
		matched := activitiesWithDetails(list, "工单已解决")
		require.Len(t, matched, 1, "解决条目只能有一条，实际 %+v", list)
		require.Equal(t, float64(fx.agent.ID), matched[0].UserID)
		require.Equal(t, fx.agent.Name, matched[0].UserName)
	})

	t.Run("closed", func(t *testing.T) {
		ctx := context.Background()
		fx := newHistoryLifecycleFixture(t, "put-close")
		tk := fx.makeTicket(t, "PUT-CLS-1", "resolved")
		fx.client.Ticket.UpdateOneID(tk.ID).SetResolvedAt(time.Now().Add(-time.Minute)).ExecX(ctx)

		w := fx.do(t, http.MethodPut, fmt.Sprintf("/api/v1/tickets/%d", tk.ID),
			fmt.Sprintf(`{"status":"closed","version":%d}`, tk.Version))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		records, err := fx.client.TicketWorkflowRecord.Query().
			Where(
				ticketworkflowrecord.TicketIDEQ(tk.ID),
				ticketworkflowrecord.ActionEQ("close"),
			).All(ctx)
		require.NoError(t, err)
		require.Len(t, records, 1, "PUT /tickets/:id 写 closed 必须落 close workflow_record")
		require.Equal(t, fx.agent.ID, records[0].OperatorID)

		list := fx.history(t, tk.ID)
		matched := activitiesWithDetails(list, "工单已关闭")
		require.Len(t, matched, 1, "关闭条目只能有一条，实际 %+v", list)
		require.Equal(t, float64(fx.agent.ID), matched[0].UserID)
		require.Equal(t, fx.agent.Name, matched[0].UserName)
	})
}
