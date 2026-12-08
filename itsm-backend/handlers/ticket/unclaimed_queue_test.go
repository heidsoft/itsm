package ticket

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/internal/datascope"
	"itsm-backend/middleware"
	ticketrepo "itsm-backend/repository/ticket"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// 本文件锁的是 #12「坐席待分配队列」的行为边界。
//
// 缺陷背景（docs/product/qa-multitenant-findings-2026-12-05.md §3 第 12 条）：
// datascope 的 OwnedOrAssigned 把「还没人接的单子」和「别人的单子」一起挡掉了，
// 于是坐席在标准流程里全程无单可接——agent 视角 total=0。这不是过度保护「归属」，
// 而是漏掉了最该被看见的那一半：无人归属的待领取单。
//
// 放宽必须带三个约束，每个约束对应本文件的一组断言：
//  1. 只在**显式请求** unassigned=true 时放宽，默认列表口径不变
//     （否则统计卡片与列表读数会分叉，2026-10-20 生产实测过这类事故）；
//  2. 只有持有 ticket:assign 的主体才放宽（看得见却点不动「认领」比看不见更糟）；
//  3. 放宽不得越过租户边界，且「未分配」必须用 IS NULL 判定。

// splitPermCode 把 "ticket:assign" 拆成 resource/action。
func splitPermCode(t *testing.T, code string) (string, string) {
	t.Helper()
	i := strings.IndexByte(code, ':')
	if i <= 0 || i == len(code)-1 {
		t.Fatalf("权限码缺少冒号分隔：%q", code)
	}
	return code[:i], code[i+1:]
}

// seedClaimRole 建一个角色并授予指定权限码，返回角色 code。
// 授权判定走真实 RBAC 表（middleware.AuthorizeResource 读 role_permissions），
// 因此必须建真实的 role/permission/role_permission 三行，不能用内存替身——
// 否则「附加角色能否带来 ticket:assign」这条根本没被验到。
func seedClaimRole(t *testing.T, ctx context.Context, client *ent.Client, tenantID int, code string, permCodes []string) string {
	t.Helper()
	r, err := client.Role.Create().
		SetName(code).
		SetCode(code).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	for _, permCode := range permCodes {
		resource, action := splitPermCode(t, permCode)
		p, err := client.Permission.Create().
			SetCode(permCode).
			SetName(permCode).
			SetResource(resource).
			SetAction(action).
			SetTenantID(tenantID).
			Save(ctx)
		require.NoError(t, err)
		_, err = client.RolePermission.Create().
			SetRoleID(r.ID).
			SetPermissionID(p.ID).
			SetTenantID(tenantID).
			Save(ctx)
		require.NoError(t, err)
	}
	return code
}

// seedUnclaimedTicket 写一张工单；assigneeID 为 nil 表示未分配（库里存 NULL）。
// 未分配必须传 nil 而不是 0：列是 Optional，0 会写成「分配给用户 0」的非空值，
// 让 IS NULL 谓词永远不命中，待领取队列静默返回空集。
func seedUnclaimedTicket(t *testing.T, ctx context.Context, client *ent.Client, tenantID int, number string, requesterID int, assigneeID *int) {
	t.Helper()
	b := client.Ticket.Create().
		SetTicketNumber(number).
		SetTitle(number).
		SetDescription("desc").
		SetPriority("medium").
		SetStatus("new").
		SetType("incident").
		SetRequesterID(requesterID).
		SetTenantID(tenantID)
	if assigneeID != nil {
		b.SetAssigneeID(*assigneeID)
	}
	_, err := b.Save(ctx)
	require.NoError(t, err)
}

// ticketListFixture 是一个可复用的路由夹具。
type ticketListFixture struct {
	t      *testing.T
	client *ent.Client
	h      *Handler
}

// listAs 以指定身份发起 GET /api/v1/tickets，返回工单号列表（有序）。
//
// 每种身份建一个独立 router，而不是靠 header/query 传身份：身份必须由
// 中间件注入 gin context，从请求里取身份会让测试通过一条生产不存在的路径。
func (f *ticketListFixture) listAs(tenantID, userID int, primaryRole string, extraRoles []string, query string) []string {
	f.t.Helper()

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/v1/tickets", func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		c.Set("tenant_id", tenantID)
		c.Set("user_id", userID)
		c.Set("role", primaryRole)
		if len(extraRoles) > 0 {
			c.Set("roles", extraRoles)
		}
		c.Set("client", f.client)
		c.Next()
	}, f.h.ListTickets)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/tickets"+query, nil))
	require.Equal(f.t, http.StatusOK, w.Code, "body=%s", w.Body.String())

	var env struct {
		Data struct {
			Items []struct {
				TicketNumber string `json:"ticketNumber"`
			} `json:"items"`
			Total int `json:"total"`
		} `json:"data"`
	}
	require.NoError(f.t, json.Unmarshal(w.Body.Bytes(), &env))

	numbers := make([]string, 0, len(env.Data.Items))
	for _, it := range env.Data.Items {
		numbers = append(numbers, it.TicketNumber)
	}
	require.Len(f.t, numbers, env.Data.Total, "信封 total 与 items 必须一致")
	sort.Strings(numbers)
	return numbers
}

// TestTicketList_UnclaimedQueue 用真实 ent + 真实路由装配验证待领取队列的可见面。
//
// 租户 A 内三张单：A-UNCLAIMED（未分配）、A-AGENT-OWN（归 agent）、
// A-PLAIN-OWN（归 plain）。租户 B 单独一张 B-UNCLAIMED 验证跨租户不泄漏。
func TestTicketList_UnclaimedQueue(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:ticket_unclaimed_queue?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()

	tenantA, err := client.Tenant.Create().SetName("A").SetCode("ua").SetDomain("ua.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().SetName("B").SetCode("ub").SetDomain("ub.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	agentUser := mustCreateUser(t, ctx, client, tenantA.ID, "agent-a")
	plainUser := mustCreateUser(t, ctx, client, tenantA.ID, "plain-a")
	// reporter 是「提报人」：未分配单必须挂在**第三方**名下。
	// 若把未分配单的 requester 写成 plainUser，那张单会经 RequesterIDEQ 落进
	// plainUser 的 OwnedOrAssigned 范围，用例 2 便证不出「无 assign 看不到未分配单」。
	reporter := mustCreateUser(t, ctx, client, tenantA.ID, "reporter-a")
	strangerB := mustCreateUser(t, ctx, client, tenantB.ID, "agent-b")

	// 角色码与真实 RBAC 表一致：agent 持 ticket:assign，plain 只有 ticket:read。
	seedClaimRole(t, ctx, client, tenantA.ID, "agent", []string{"ticket:read", "ticket:assign"})
	seedClaimRole(t, ctx, client, tenantA.ID, "plain_reader", []string{"ticket:read"})

	seedUnclaimedTicket(t, ctx, client, tenantA.ID, "A-UNCLAIMED", reporter.ID, nil)
	seedUnclaimedTicket(t, ctx, client, tenantA.ID, "A-AGENT-OWN", reporter.ID, &agentUser.ID)
	seedUnclaimedTicket(t, ctx, client, tenantA.ID, "A-PLAIN-OWN", reporter.ID, &plainUser.ID)
	seedUnclaimedTicket(t, ctx, client, tenantB.ID, "B-UNCLAIMED", strangerB.ID, nil)

	repo := NewEntRepository(ticketrepo.NewEntRepository(client, zap.NewNop().Sugar()), client)
	svc := NewService(repo, nil, nil, zap.NewNop().Sugar())
	f := &ticketListFixture{t: t, client: client, h: NewHandler(svc)}

	// 1) 坐席显式要待领取队列：未分配单必须出现，且不混入他人正在处理的单。
	assert.Equal(t, []string{"A-UNCLAIMED"},
		f.listAs(tenantA.ID, agentUser.ID, "agent", nil, "?unassigned=true"),
		"持 ticket:assign 的坐席请求 unassigned=true 时必须看见本租户未分配单，且不得混入他人正在处理的单")

	// 2) 无 ticket:assign 的角色请求 unassigned=true：能力不足，退回最窄档。
	//    这里不是 403——请求本身是合法读操作，只是范围不放宽，结果为空。
	assert.Empty(t, f.listAs(tenantA.ID, plainUser.ID, "plain_reader", nil, "?unassigned=true"),
		"无 ticket:assign 的普通用户不得因加 unassigned=true 就看见未分配单（看得见却点不动认领比看不见更糟）")

	// 3) 默认列表不受影响：坐席不带 unassigned 时仍只看到自己的单。
	//    这是「统计与列表同口径」的护栏：若默认列表也放宽，
	//    GetStats 的卡片读数会与列表对不上（2026-10-20 生产事故）。
	assert.Equal(t, []string{"A-AGENT-OWN"},
		f.listAs(tenantA.ID, agentUser.ID, "agent", nil, ""),
		"默认列表口径必须与统计一致：坐席不带 unassigned 时只看到本人受理/创建的单")

	// 4) 跨租户：租户 B 的未分配单不得出现在租户 A 的待领取队列。
	assert.NotContains(t, f.listAs(tenantA.ID, agentUser.ID, "agent", nil, "?unassigned=true"),
		"B-UNCLAIMED", "待领取队列跨租户泄漏")

	// 5) 附加角色足以带来 ticket:assign：主角色只有 ticket:read，但 m2m 角色持 assign。
	//    这条专门锁「按主角色反推」的错误实现——那样写这个用例会拿到空列表。
	assert.Equal(t, []string{"A-UNCLAIMED"},
		f.listAs(tenantA.ID, plainUser.ID, "plain_reader", []string{"agent"}, "?unassigned=true"),
		"ticket:assign 由附加角色授予时也必须放开待领取队列：按主角色反推会静默漏掉这条授权")
}

// TestUnclaimedQueue_RequiresAssignPermission 直接锁 datascope 的档位判定：
// ClaimableScope 只在「非全量 + 确有 ticket:assign」时升档，且管理角色不叠加。
func TestUnclaimedQueue_RequiresAssignPermission(t *testing.T) {
	assert.Equal(t, datascope.DataScopeAll, datascope.ClaimableScope("admin", false),
		"管理角色本就看全租户，未持 assign 也不应降档")
	assert.Equal(t, datascope.DataScopeAll, datascope.ClaimableScope("admin", true),
		"管理角色不叠加新档位")

	assert.Equal(t, datascope.DataScopeOwnedOrAssigned, datascope.ClaimableScope("agent", false),
		"无 ticket:assign 时退回最窄档（fail-closed）")
	assert.Equal(t, datascope.DataScopeOwnedOrAssignedOrUnclaimed, datascope.ClaimableScope("agent", true),
		"持 ticket:assign 的坐席才升到含未分配单的档位")

	assert.Equal(t, datascope.DataScopeOwnedOrAssigned, datascope.ClaimableScope("", true),
		"空角色即使传入 canClaim=true 也不得放宽：身份不完整不构成可见性依据")
}

// TestUnclaimedPredicate_UsesIsNil 锁「未分配」的谓词实现：
// 用 assignee_id IS NULL，而不是等于 0。列是 Optional，0 值比较永不命中。
func TestUnclaimedPredicate_UsesIsNil(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:ticket_unclaimed_pred?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()

	tenant, err := client.Tenant.Create().SetName("P").SetCode("up").SetDomain("up.test").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	u := mustCreateUser(t, ctx, client, tenant.ID, "pred-user")

	seedUnclaimedTicket(t, ctx, client, tenant.ID, "P-NULL", u.ID, nil)
	seedUnclaimedTicket(t, ctx, client, tenant.ID, "P-ASSIGNED", u.ID, &u.ID)

	repo := NewEntRepository(ticketrepo.NewEntRepository(client, zap.NewNop().Sugar()), client)

	// DataScopeAll 让行级谓词不施加约束，断言只落在 Unassigned 这一个条件上。
	tickets, total, err := repo.List(ctx, tenant.ID, 1, 50,
		map[string]interface{}{"unassigned": true}, datascope.DataScopeAll, u.ID)
	require.NoError(t, err)
	require.Equal(t, 1, total, "未分配谓词必须恰好命中 IS NULL 的那一张")
	require.Len(t, tickets, 1)
	require.Equal(t, "P-NULL", tickets[0].TicketNumber,
		"未分配判定必须用 IS NULL：若写成 assignee_id = 0，这里会返回 0 条却不报错")
}
