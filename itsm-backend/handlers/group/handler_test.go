package group

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/group"
	"itsm-backend/middleware"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// groupEnvelope 对应 common.Response 的 {code,message,data} 包裹结构。
type groupEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// setupGroupTest 在内存 SQLite + 全量 ent schema 上组装 group handler，
// 并为 tenantA/tenantB 各建若干组。不同测试用独立 DSN 隔离。
func setupGroupTest(t *testing.T) (*Handler, *ent.Client, int, int) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", strings.ReplaceAll(t.Name(), "/", "-"))
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := ent.NewClient(ent.Driver(entsql.OpenDB("sqlite3", db)))
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(context.Background()))

	ctx := context.Background()
	const tenantA, tenantB = 1, 2

	for _, name := range []string{"A-运维组", "A-服务台"} {
		_, err := client.Group.Create().SetName(name).SetTenantID(tenantA).Save(ctx)
		require.NoError(t, err)
	}
	for _, name := range []string{"B-财务组", "B-法务组", "B-研发组"} {
		_, err := client.Group.Create().SetName(name).SetTenantID(tenantB).Save(ctx)
		require.NoError(t, err)
	}

	h := NewHandler(NewGroupService(client), zaptest.NewLogger(t).Sugar())
	return h, client, tenantA, tenantB
}

// doGroupList 走真实 gin 路由发起 GET /groups，返回 HTTP 状态与响应包裹。
// tenantID<=0 时不注入租户上下文，用于验证 fail-closed 分支。
func doGroupList(t *testing.T, h *Handler, tenantID int, query string) (int, groupEnvelope) {
	t.Helper()
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if tenantID > 0 {
			c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		}
		c.Next()
	})
	router.GET("/groups", h.ListGroups)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/groups"+query, nil))

	var env groupEnvelope
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
	return w.Code, env
}

func decodeGroups(t *testing.T, env groupEnvelope) *dto.PagedGroupsResponse {
	t.Helper()
	var resp dto.PagedGroupsResponse
	require.NoError(t, json.Unmarshal(env.Data, &resp))
	return &resp
}

// TestListGroups_IgnoresTenantIDQueryParam 挡的是跨租户 IDOR。
//
// 租户身份只能来自认证上下文，查询参数必须被完全忽略：service 直接以 req.TenantID
// 作查询谓词，handler 只要「优先使用查询参数」的 tenantId，任意登录用户传
// ?tenantId=2 就能读取他租户的组。
func TestListGroups_IgnoresTenantIDQueryParam(t *testing.T) {
	h, _, tenantA, tenantB := setupGroupTest(t)

	// 伪造他租户 tenantId，结果必须与不带参数完全一致
	spoofedStatus, spoofedEnv := doGroupList(t, h, tenantA, fmt.Sprintf("?tenantId=%d", tenantB))
	require.Equal(t, http.StatusOK, spoofedStatus)
	spoofed := decodeGroups(t, spoofedEnv)

	baselineStatus, baselineEnv := doGroupList(t, h, tenantA, "")
	require.Equal(t, http.StatusOK, baselineStatus)
	baseline := decodeGroups(t, baselineEnv)

	assert.Equal(t, int64(2), spoofed.Total, "只能看到本租户的 2 个组")
	assert.Equal(t, baseline.Total, spoofed.Total)
	assert.Equal(t, len(baseline.Items), len(spoofed.Items))

	seen := make(map[string]bool, len(spoofed.Items))
	for _, g := range spoofed.Items {
		assert.Equal(t, tenantA, g.TenantID, "响应中不得出现他租户的组")
		assert.True(t, strings.HasPrefix(g.Name, "A-"), "只应返回 tenantA 的组: %s", g.Name)
		seen[g.Name] = true
	}
	assert.True(t, seen["A-运维组"] && seen["A-服务台"])
}

// TestListGroups_MissingTenantContextFailsClosed 缺少租户上下文必须 fail closed，
// 禁止退化为无租户谓词的全表查询或默认租户。
func TestListGroups_MissingTenantContextFailsClosed(t *testing.T) {
	h, client, _, _ := setupGroupTest(t)

	status, env := doGroupList(t, h, 0, "")

	// middleware.TenantIDOrUnauthorized 的契约：HTTP 401 + AuthFailedCode(2001)
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, common.AuthFailedCode, env.Code)
	assert.Empty(t, env.Data, "未授权分支不得返回任何组数据")

	total, err := client.Group.Query().Count(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 5, total, "前置数据应包含两个租户共 5 个组")
}

// TestListGroups_TenantBSeesOnlyOwnGroups 反向验证隔离对称：
// 以 tenantB 身份请求同样无法通过参数读到 tenantA 的组。
// TestListGroups_ExposesMemberCount 锁住列表响应的成员数契约。
// 历史前端读 record.members?.length，而列表接口从不返回 members[]，
// 组管理页的成员数徽标恒为 0；现在由 memberCount 直接提供。
func TestListGroups_ExposesMemberCount(t *testing.T) {
	h, _, tenantA, _ := setupGroupTest(t)

	status, env := doGroupList(t, h, tenantA, "")
	require.Equal(t, http.StatusOK, status)

	var raw struct {
		Items []map[string]interface{} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(env.Data, &raw))
	require.Len(t, raw.Items, 2)
	for _, item := range raw.Items {
		count, ok := item["memberCount"]
		assert.True(t, ok, "列表响应必须带 memberCount 字段")
		assert.Equal(t, float64(0), count, "未添加成员时应为 0")
	}
}

func TestListGroups_TenantBSeesOnlyOwnGroups(t *testing.T) {
	h, _, tenantA, tenantB := setupGroupTest(t)

	status, env := doGroupList(t, h, tenantB, fmt.Sprintf("?tenantId=%d", tenantA))
	require.Equal(t, http.StatusOK, status)
	resp := decodeGroups(t, env)

	assert.Equal(t, int64(3), resp.Total)
	assert.Equal(t, 1, resp.Page)
	assert.Equal(t, 10, resp.PageSize)
	assert.Equal(t, 1, resp.TotalPages)

	var raw map[string]interface{}
	require.NoError(t, json.Unmarshal(env.Data, &raw))
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	assert.ElementsMatch(t, []string{"items", "total", "page", "pageSize", "totalPages"}, keys)

	for _, g := range resp.Items {
		assert.Equal(t, tenantB, g.TenantID)
		assert.True(t, strings.HasPrefix(g.Name, "B-"), "只应返回 tenantB 的组: %s", g.Name)
	}
}

// --- QA-0380: 组成员富化跨租身份泄漏回归（读面富化家族第 14 例）---

// injectCrossTenantMember 模拟历史脏数据/迁移/并发留下的越租户组成员边：
// 把 tenantB 的用户加入 tenantA 的组（members 是裸 M2M 边，无租户约束）。
// 正常写路径 AddUserToGroup 会校验租户，但富化读面必须 fail-closed，
// 不能因一次历史脏引用就把他租用户的身份字段回显给本租调用方。
func injectCrossTenantMember(t *testing.T, client *ent.Client, groupID int, stranger *ent.User) {
	t.Helper()
	_, err := client.Group.UpdateOneID(groupID).AddMembers(stranger).Save(context.Background())
	require.NoError(t, err)
}

// createStrangerUser 在 tenantB 下建一个带可识别身份字段的用户。
// User 的 tenant edge 是 Required（FK→tenants），测试夹具必须先建租户行，
// 否则 Save 阶段 SQLite FK 校验失败。
func createStrangerUser(t *testing.T, client *ent.Client, tenantA, tenantB int) *ent.User {
	t.Helper()
	ctx := context.Background()
	// 独立 DSN 自增从 1 开始：第一次建 tenantA→id=1，第二次建 tenantB→id=2，
	// 与 setupGroupTest 的 tenantA/tenantB 常量一致。
	for _, id := range []int{tenantA, tenantB} {
		_ = client.Tenant.Create().
			SetName(fmt.Sprintf("tenant-%d", id)).
			SetCode(fmt.Sprintf("tenant-%d", id)).
			Exec(ctx)
	}
	u, err := client.User.Create().
		SetUsername("stranger_b_qa0380").
		SetEmail("stranger-b-qa0380@example.com").
		SetName("Stranger-B-LEAK-QA0380").
		SetPasswordHash("not-a-real-hash").
		SetTenantID(tenantB).
		Save(ctx)
	require.NoError(t, err)
	return u
}

// createOwnUser 在本租建一个正常成员，用于正控制：验证修复不是「一律留空」的伪修复。
func createOwnUser(t *testing.T, client *ent.Client, tenantA int) *ent.User {
	t.Helper()
	u, err := client.User.Create().
		SetUsername("own_a_qa0380").
		SetEmail("own-a-qa0380@example.com").
		SetName("Own-A-Normal").
		SetPasswordHash("not-a-real-hash").
		SetTenantID(tenantA).
		Save(context.Background())
	require.NoError(t, err)
	return u
}

// doGroupGet 走真实 gin 路由发起 GET /groups/:id。
func doGroupGet(t *testing.T, h *Handler, tenantID, groupID int) (int, groupEnvelope) {
	t.Helper()
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if tenantID > 0 {
			c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		}
		c.Next()
	})
	router.GET("/groups/:id", h.GetGroup)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/groups/%d", groupID), nil))
	var env groupEnvelope
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
	return w.Code, env
}

// doGroupMembers 走真实 gin 路由发起 GET /groups/:id/members。
func doGroupMembers(t *testing.T, h *Handler, tenantID, groupID int) (int, groupEnvelope) {
	t.Helper()
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if tenantID > 0 {
			c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		}
		c.Next()
	})
	router.GET("/groups/:id/members", h.GetGroupMembers)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/groups/%d/members", groupID), nil))
	var env groupEnvelope
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
	return w.Code, env
}

// assertMemberScoping 同时断言三点：①他租成员身份不回显；②本租成员身份正常显示
// （防「一律留空」伪修复）；③他租成员如仍出现在结果中，其身份字段必须为空。
func assertMemberScoping(t *testing.T, members []*dto.UserDTO, strangerID, ownID int) {
	t.Helper()
	ownSeen := false
	for _, m := range members {
		switch m.ID {
		case strangerID:
			assert.Empty(t, m.Username, "他租成员 username 不得回显")
			assert.Empty(t, m.Name, "他租成员姓名不得回显")
			assert.Empty(t, m.Email, "他租成员邮箱不得回显")
			assert.Empty(t, m.Role, "他租成员角色不得回显")
		case ownID:
			ownSeen = true
			assert.Equal(t, "own_a_qa0380", m.Username, "本租成员 username 应正常显示")
			assert.Equal(t, "Own-A-Normal", m.Name, "本租成员姓名应正常显示")
			assert.Equal(t, "own-a-qa0380@example.com", m.Email, "本租成员邮箱应正常显示")
		default:
			assert.NotEqual(t, "stranger_b_qa0380", m.Username, "他租成员 username 不得回显")
			assert.NotEqual(t, "Stranger-B-LEAK-QA0380", m.Name, "他租成员姓名不得回显")
		}
	}
	assert.True(t, ownSeen, "本租正控制成员必须出现在结果中")
}

// TestGetGroup_CrossTenantMemberNotLeaked 覆盖组详情读面：组按租户过滤正确，
// 但成员 WithMembers() 无租户谓词，历史脏边会把 tenantB 用户身份以 200 回显。
func TestGetGroup_CrossTenantMemberNotLeaked(t *testing.T) {
	h, client, tenantA, tenantB := setupGroupTest(t)
	stranger := createStrangerUser(t, client, tenantA, tenantB)
	own := createOwnUser(t, client, tenantA)

	groupA, err := client.Group.Query().Where(group.TenantIDEQ(tenantA)).First(context.Background())
	require.NoError(t, err)
	injectCrossTenantMember(t, client, groupA.ID, stranger)
	injectCrossTenantMember(t, client, groupA.ID, own)

	status, env := doGroupGet(t, h, tenantA, groupA.ID)
	require.Equal(t, http.StatusOK, status)
	var resp dto.GroupDetailResponse
	require.NoError(t, json.Unmarshal(env.Data, &resp))
	assertMemberScoping(t, resp.Members, stranger.ID, own.ID)
}

// TestGetGroupMembers_CrossTenantMemberNotLeaked 覆盖组成员列表读面：
// QueryMembers() 无租户谓词，同样会回显他租成员身份。
func TestGetGroupMembers_CrossTenantMemberNotLeaked(t *testing.T) {
	h, client, tenantA, tenantB := setupGroupTest(t)
	stranger := createStrangerUser(t, client, tenantA, tenantB)
	own := createOwnUser(t, client, tenantA)

	groupA, err := client.Group.Query().Where(group.TenantIDEQ(tenantA)).First(context.Background())
	require.NoError(t, err)
	injectCrossTenantMember(t, client, groupA.ID, stranger)
	injectCrossTenantMember(t, client, groupA.ID, own)

	status, env := doGroupMembers(t, h, tenantA, groupA.ID)
	require.Equal(t, http.StatusOK, status)
	var resp dto.GroupMembersResponse
	require.NoError(t, json.Unmarshal(env.Data, &resp))
	assertMemberScoping(t, resp.Items, stranger.ID, own.ID)
}
