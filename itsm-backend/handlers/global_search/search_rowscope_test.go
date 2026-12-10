package global_search

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"itsm-backend/common"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// createSearchProblem / createSearchChange 建最小可用单据：created_by 为归属人。
func createSearchProblem(t *testing.T, client *ent.Client, tenantID, createdBy int, title string) *ent.Problem {
	t.Helper()
	item, err := client.Problem.Create().
		SetTitle(title).
		SetDescription("问题描述-" + title).
		SetProblemNumber(fmt.Sprintf("PRB-%d-%s", tenantID, title)).
		SetCreatedBy(createdBy).
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return item
}

func createSearchChange(t *testing.T, client *ent.Client, tenantID, createdBy int, title string) *ent.Change {
	t.Helper()
	item, err := client.Change.Create().
		SetTitle(title).
		SetDescription("变更描述-" + title).
		SetChangeNumber(fmt.Sprintf("CHG-%d-%s", tenantID, title)).
		SetCreatedBy(createdBy).
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return item
}

// TestGlobalSearchRowScope_普通角色只看本人创建或受理的单据
//
// 这是 P1 越权的红前置：修复前 Search 只按 tenant_id 过滤，普通角色
// 能一次搜到同租户他人四域单据的标题与描述正文。修复后只能看到本人单据。
func TestGlobalSearchRowScope_OwnedOnly(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:gs_rowscope_owned?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenantID, userA := createSearchTenantAndUser(t, client, "rowscope-a")
	_, userB := createSearchTenantAndUser(t, client, "rowscope-b")

	const kw = "行级越权探针"
	// 用户 A（搜索者）自己的四域单据
	mineTicket := createSearchTicket(t, client, tenantID, userA, kw+"-我的工单", "mine")
	mineIncident := createSearchIncident(t, client, tenantID, userA, kw+"-我的事件", "mine")
	mineProblem := createSearchProblem(t, client, tenantID, userA, kw+"-我的问题")
	mineChange := createSearchChange(t, client, tenantID, userA, kw+"-我的变更")
	// 用户 B（他人）的同关键词四域单据：修复前会一并出现在 A 的搜索结果里
	otherTicket := createSearchTicket(t, client, tenantID, userB, kw+"-他人工单", "other")
	otherIncident := createSearchIncident(t, client, tenantID, userB, kw+"-他人事件", "other")
	otherProblem := createSearchProblem(t, client, tenantID, userB, kw+"-他人问题")
	otherChange := createSearchChange(t, client, tenantID, userB, kw+"-他人变更")

	// 普通角色持有四域读权限（end_user 基线即如此），但非管理角色。
	reader := seedSearchRole(t, client, tenantID, "gs-rowscope-reader", []string{
		"ticket:read", "incident:read", "problem:read", "change:read",
	})
	resp, err := NewService(client).Search(ctx, tenantID, kw, []string{reader}, userA)
	require.NoError(t, err)

	gotIDs := map[string]map[int]bool{}
	for _, r := range resp.Results {
		if gotIDs[r.Type] == nil {
			gotIDs[r.Type] = map[int]bool{}
		}
		gotIDs[r.Type][r.ID] = true
	}

	// 反保护：本人四域单据仍可见
	assert.True(t, gotIDs["ticket"][mineTicket.ID], "本人创建工单应可见")
	assert.True(t, gotIDs["incident"][mineIncident.ID], "本人报告事件应可见")
	assert.True(t, gotIDs["problem"][mineProblem.ID], "本人创建问题应可见")
	assert.True(t, gotIDs["change"][mineChange.ID], "本人创建变更应可见")

	// 核心断言：他人四域单据一律不可见（标题/描述正文/单号都不能外泄）
	assert.False(t, gotIDs["ticket"][otherTicket.ID], "他人工单不得被搜到")
	assert.False(t, gotIDs["incident"][otherIncident.ID], "他人事件不得被搜到")
	assert.False(t, gotIDs["problem"][otherProblem.ID], "他人问题不得被搜到")
	assert.False(t, gotIDs["change"][otherChange.ID], "他人变更不得被搜到")
}

// TestGlobalSearchRowScope_AssignedToMe 验证受理人维度：他人创建但分配给我的单据可见。
func TestGlobalSearchRowScope_AssignedToMe(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:gs_rowscope_assign?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenantID, userA := createSearchTenantAndUser(t, client, "rowscope-assign-a")
	_, userB := createSearchTenantAndUser(t, client, "rowscope-assign-b")

	const kw = "分配给我探针"
	// 用户 B 创建、分配给用户 A 的单据：A 作为受理人应可见
	assigned, err := client.Ticket.Create().
		SetTitle(kw + "-分配给A").SetDescription("assigned").
		SetTicketNumber(fmt.Sprintf("T-%d-assign", tenantID)).
		SetRequesterID(userB).SetAssigneeID(userA).SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	reader := seedSearchRole(t, client, tenantID, "gs-assign-reader", []string{"ticket:read"})
	resp, err := NewService(client).Search(ctx, tenantID, kw, []string{reader}, userA)
	require.NoError(t, err)

	found := false
	for _, r := range resp.Results {
		if r.Type == "ticket" && r.ID == assigned.ID {
			found = true
		}
	}
	assert.True(t, found, "分配给本人的工单应可见（与列表读面同口径）")
}

// TestGlobalSearchRowScope_FullScopeAndFailClosed 验证两个边界：
// 管理角色仍看全量；普通角色 userID<=0 时 fail-closed 四域为空。
func TestGlobalSearchRowScope_FullScopeAndFailClosed(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:gs_rowscope_full?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenantID, userA := createSearchTenantAndUser(t, client, "rowscope-full-a")
	_, userB := createSearchTenantAndUser(t, client, "rowscope-full-b")

	const kw = "全量探针"
	createSearchTicket(t, client, tenantID, userA, kw+"-A工单", "a")
	createSearchTicket(t, client, tenantID, userB, kw+"-B工单", "b")
	createSearchIncident(t, client, tenantID, userB, kw+"-B事件", "b")

	// super_admin 看全量（他人单据可见）
	resp, err := NewService(client).Search(ctx, tenantID, kw, []string{"super_admin"}, userA)
	require.NoError(t, err)
	types := map[string]bool{}
	for _, r := range resp.Results {
		types[r.Type] = true
	}
	assert.True(t, types["ticket"])
	assert.True(t, types["incident"])

	// 普通角色 + userID<=0：四域 fail-closed 空集
	reader := seedSearchRole(t, client, tenantID, "gs-failclosed-reader", []string{
		"ticket:read", "incident:read", "problem:read", "change:read",
	})
	resp, err = NewService(client).Search(ctx, tenantID, kw, []string{reader}, 0)
	require.NoError(t, err)
	assert.Empty(t, resp.Results, "身份缺失时普通角色四域应 fail-closed 为空")
}

// newSearchRouterAs 构造带指定角色/用户身份的路由，走完整 RequirePermission
// → Service.Search 链路（真实 role_permissions 判定 + 行级收窄）。
func newSearchRouterAs(client *ent.Client, tenantID int, role string, userID int) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(ctx *gin.Context) {
		ctx.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		ctx.Set("role", role)
		ctx.Set("user_id", userID)
		ctx.Set("tenant_id", tenantID)
		ctx.Set("client", client)
		ctx.Next()
	})
	NewHandler(NewService(client)).RegisterRoutes(router.Group("/api/v1"))
	return router
}

// TestGlobalSearchHTTP_EndUserCannotSeeOthersBodies 是端到端读面安全证据：
// 普通 end_user 持 dashboard:read + ticket:read 经完整路由搜索，
// 响应体内不得出现他人单据的标题/描述正文/单号。
func TestGlobalSearchHTTP_EndUserCannotSeeOthersBodies(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:gs_http_rowscope?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })

	tenantID, userA := createSearchTenantAndUser(t, client, "rowscope-http-a")
	_, userB := createSearchTenantAndUser(t, client, "rowscope-http-b")

	const kw = "HTTP越权探针"
	mine := createSearchTicket(t, client, tenantID, userA, kw+"-我的", "我的描述正文")
	other := createSearchTicket(t, client, tenantID, userB, kw+"-他人", "绝密描述正文SECRET-CANARY")
	_ = mine

	reader := seedSearchRole(t, client, tenantID, "gs-http-reader", []string{
		"dashboard:read", "ticket:read",
	})
	router := newSearchRouterAs(client, tenantID, reader, userA)
	status, response := performSearch(t, router, "/api/v1/global-search?q="+kw)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, common.SuccessCode, response.Code)

	for _, r := range response.Data.Results {
		assert.NotEqual(t, other.ID, r.ID, "响应不得含他人工单 ID")
		assert.NotContains(t, r.Title, "他人", "响应不得含他人工单标题")
		assert.NotContains(t, r.Description, "SECRET-CANARY", "响应不得含他人描述正文")
	}
}
