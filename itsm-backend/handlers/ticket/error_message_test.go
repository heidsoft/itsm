package ticket

import (
	"context"
	"encoding/json"
	"errors"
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
	"itsm-backend/middleware"
	ticketrepo "itsm-backend/repository/ticket"
)

// QA-0462（V104Q-05）：工单生命周期写入口的错误出口必须保留领域安全文案。
//
// 修复前 failTicketOperation 只对 403 与 BusinessError 调 RespondError，其余
// 错误（版本冲突 VersionConflictError、跨租/不存在 ent.NotFoundError）落入
// FailWithErr 被兜底串覆盖：
//   - 并发升级被拒侧返回 409/4090「操作失败」，客户端不知道刷新重试；
//   - 跨租升级返回 404/4004「操作失败」，与「服务端故障」无法区分。
//
// 修复后统一走 RespondError：分类错误保留安全文案，未分类内部错误仍 500 +
// 兜底文案且不泄漏原始错误字符串。用例走真实 Router + Handler + Service +
// Ent 仓储，仅用 Ent 拦截器确定性地制造并发版本推进窗口。

type ticketErrorMessageLayer struct {
	client  *ent.Client
	ctx     context.Context
	router  *gin.Engine
	tenantA int
	tenantB int
	adminA  int
	userB   int
}

func newTicketErrorMessageLayer(t *testing.T, repo Repository) *ticketErrorMessageLayer {
	t.Helper()
	gin.SetMode(gin.TestMode)
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:ticket_err_msg_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	logger := zap.NewNop().Sugar()

	tenantA := client.Tenant.Create().SetName("A").SetCode("em-a").SetDomain("em-a.test").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("B").SetCode("em-b").SetDomain("em-b.test").SetStatus("active").SaveX(ctx)
	adminA := client.User.Create().SetUsername("em-a-admin").SetEmail("a@em.test").SetName("A Admin").
		SetPasswordHash("h").SetRole("super_admin").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	userB := client.User.Create().SetUsername("em-b-user").SetEmail("b@em.test").SetName("B User").
		SetPasswordHash("h").SetRole("super_admin").SetActive(true).SetTenantID(tenantB.ID).SaveX(ctx)

	if repo == nil {
		repo = NewEntRepository(ticketrepo.NewEntRepository(client, logger), client)
	}
	h := NewHandler(NewService(repo, nil, nil, logger))
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenantA.ID)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantA.ID})
		c.Set("user_id", adminA.ID)
		c.Set("role", string(adminA.Role))
	})
	r.POST("/api/v1/tickets/:id/escalate", h.EscalateTicket)
	r.DELETE("/api/v1/tickets/:id", h.DeleteTicket)

	return &ticketErrorMessageLayer{
		client: client, ctx: ctx, router: r,
		tenantA: tenantA.ID, tenantB: tenantB.ID, adminA: adminA.ID, userB: userB.ID,
	}
}

func (fx *ticketErrorMessageLayer) createTicket(t *testing.T, tenantID, requesterID int, number string) int {
	t.Helper()
	row, err := fx.client.Ticket.Create().
		SetTitle(number).SetTicketNumber(number).SetType("incident").
		SetPriority("medium").SetStatus("open").
		SetRequesterID(requesterID).SetTenantID(tenantID).
		Save(fx.ctx)
	require.NoError(t, err)
	return row.ID
}

type ticketErrorResponse struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

func (fx *ticketErrorMessageLayer) escalate(t *testing.T, id int) (int, ticketErrorResponse, string) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/escalate", id),
		strings.NewReader(`{"reason":"SLA 违约风险"}`))
	req.Header.Set("Content-Type", "application/json")
	fx.router.ServeHTTP(w, req)
	var parsed ticketErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &parsed), "响应必须是统一信封：%s", w.Body.String())
	return w.Code, parsed, w.Body.String()
}

// ticketQueryVersionBumper 在第 n 次命中目标工单的 Ticket 查询返回后，把该工单
// 版本号 +1，模拟另一个并发写者在「读当前版本」与「按版本 CAS 写入」之间提交。
type ticketQueryVersionBumper struct {
	client   *ent.Client
	armed    bool
	fired    bool
	hits     int
	bumpAt   int
	targetID int
}

func (b *ticketQueryVersionBumper) Intercept() ent.Interceptor {
	return ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			value, err := next.Query(ctx, q)
			if err != nil || !b.armed || b.fired {
				return value, err
			}
			if _, ok := q.(*ent.TicketQuery); !ok {
				return value, err
			}
			var hit *ent.Ticket
			switch v := value.(type) {
			case *ent.Ticket:
				if v != nil && v.ID == b.targetID {
					hit = v
				}
			case []*ent.Ticket:
				for _, row := range v {
					if row != nil && row.ID == b.targetID {
						hit = row
						break
					}
				}
			}
			if hit == nil {
				return value, err
			}
			b.hits++
			if b.hits != b.bumpAt {
				return value, err
			}
			b.fired = true
			_, bumpErr := b.client.Ticket.UpdateOneID(b.targetID).
				SetVersion(hit.Version + 1).Save(ctx)
			if bumpErr != nil {
				return value, bumpErr
			}
			return value, nil
		})
	})
}

// 跨租升级：修复前 404/4004 文案是「操作失败」，修复后必须给出分类安全文案，
// 且不泄漏他租工单是否存在。
func TestEscalateTicket_CrossTenantNotFoundKeepsMessage(t *testing.T) {
	fx := newTicketErrorMessageLayer(t, nil)
	ticketID := fx.createTicket(t, fx.tenantB, fx.userB, "TKT-EM-B-1")

	status, resp, raw := fx.escalate(t, ticketID)
	require.Equal(t, http.StatusNotFound, status, raw)
	require.Equal(t, common.NotFoundCode, resp.Code, raw)
	require.NotEqual(t, "操作失败", resp.Message, "分类错误不得被兜底文案覆盖：%s", raw)
	require.Contains(t, resp.Message, "不存在", raw)
}

// 并发升级 CAS 冲突：修复前 409/4090 文案是「操作失败」，修复后必须说明版本冲突
// 并携带 currentVersion/serverVersion 供客户端刷新重试。
func TestEscalateTicket_VersionConflictKeepsMessage(t *testing.T) {
	fx := newTicketErrorMessageLayer(t, nil)
	ticketID := fx.createTicket(t, fx.tenantA, fx.adminA, "TKT-EM-A-1")

	bumper := &ticketQueryVersionBumper{client: fx.client, targetID: ticketID, bumpAt: 2}
	fx.client.Intercept(bumper.Intercept())
	bumper.armed = true

	status, resp, raw := fx.escalate(t, ticketID)
	require.True(t, bumper.fired, "版本推进拦截器必须真实触发，否则用例无判别力")
	require.Equal(t, http.StatusConflict, status, raw)
	require.Equal(t, common.ConflictCode, resp.Code, raw)
	require.NotEqual(t, "操作失败", resp.Message, "版本冲突不得被兜底文案覆盖：%s", raw)
	require.Contains(t, resp.Message, "版本冲突", raw)
	require.EqualValues(t, 2, resp.Data["serverVersion"], "冲突响应必须携带服务端当前版本：%s", raw)
}

// 跨租删除：DeleteTicket 曾单独写 `if isForbiddenErr { RespondError } else FailWithErr`，
// 404 同样被吞成「操作失败」；统一收敛后必须给出分类安全文案。
func TestDeleteTicket_CrossTenantNotFoundKeepsMessage(t *testing.T) {
	fx := newTicketErrorMessageLayer(t, nil)
	ticketID := fx.createTicket(t, fx.tenantB, fx.userB, "TKT-EM-B-2")

	w := httptest.NewRecorder()
	fx.router.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/v1/tickets/%d", ticketID), nil))
	var resp ticketErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp), "响应必须是统一信封：%s", w.Body.String())
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.Equal(t, common.NotFoundCode, resp.Code, w.Body.String())
	require.NotEqual(t, "操作失败", resp.Message, "分类错误不得被兜底文案覆盖：%s", w.Body.String())
	require.Contains(t, resp.Message, "不存在", w.Body.String())
}

// 负向控制：未分类的内部错误仍返回 500 + 兜底文案，且不得把原始错误串透给客户端。
type rawErrTicketRepo struct {
	Repository
	err error
}

func (r *rawErrTicketRepo) GetByID(context.Context, int, int) (*Ticket, error) {
	return nil, r.err
}

func TestEscalateTicket_UnclassifiedErrorStaysOpaque500(t *testing.T) {
	fx := newTicketErrorMessageLayer(t, nil)
	repo := &rawErrTicketRepo{
		Repository: NewEntRepository(ticketrepo.NewEntRepository(fx.client, zap.NewNop().Sugar()), fx.client),
		err:        errors.New("db down: secret-internal-dsn"),
	}
	// 重新装配一个使用故障仓储的 Router，其余上下文与真实入口一致。
	fx2 := newTicketErrorMessageLayerWithRepo(t, fx, repo)

	status, resp, raw := fx2.escalate(t, 1)
	require.Equal(t, http.StatusInternalServerError, status, raw)
	require.Equal(t, common.InternalErrorCode, resp.Code, raw)
	require.Equal(t, "操作失败", resp.Message, "未分类错误保留兜底文案：%s", raw)
	require.NotContains(t, raw, "secret-internal-dsn", "不得泄漏原始错误串：%s", raw)
}

func newTicketErrorMessageLayerWithRepo(t *testing.T, base *ticketErrorMessageLayer, repo Repository) *ticketErrorMessageLayer {
	t.Helper()
	h := NewHandler(NewService(repo, nil, nil, zap.NewNop().Sugar()))
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", base.tenantA)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: base.tenantA})
		c.Set("user_id", base.adminA)
		c.Set("role", "super_admin")
	})
	r.POST("/api/v1/tickets/:id/escalate", h.EscalateTicket)
	return &ticketErrorMessageLayer{
		client: base.client, ctx: base.ctx, router: r,
		tenantA: base.tenantA, tenantB: base.tenantB, adminA: base.adminA, userB: base.userB,
	}
}
