// Package assignment_smart 的规则协议写面 HTTP 回归（B9.1）。
//
// 读面信封与推荐/分配推荐契约已由 router/ticket_rule_attachment_list_route_test.go
// 覆盖；本文件聚焦**写面与错误语义**：
//   - 规则 CRUD 经真实 ticket 路由（/api/v1/tickets/assignment-rules*），
//     权限码 assignment_rule:{read,write}（§1.41）与 ticket:assign（动作面）。
//   - [Z1 已修复] DELETE /tickets/assignment-rules/{id} 条件删除验 affected
//     rows，不存在/跨租户/重复删除 → 404/4004。
//   - [Z2 已修复] POST /tickets/assignment-rules/test 的 rule 跨租户/不存在 →
//     404/4004（sentinel ErrAssignmentRuleNotFound）。
//   - [Z3 已修复] 同接口的 ticketId 补租户谓词：他租工单不再被读取匹配；
//     跨租户工单 → 404/4004（sentinel ErrTestTicketNotFound）。
//   - UpdateAssignmentRule 用 UpdateOneID().Where(tenant) 条件更新，
//     0 行命中返回 *ent.NotFoundError → classifyError 404/4004。
package assignment_smart_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/ticketassignmentrule"
	assignmentSmartHandler "itsm-backend/handlers/assignment_smart"
	"itsm-backend/internal/services"
	"itsm-backend/middleware"
	"itsm-backend/router"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

type fixture struct {
	engine  *gin.Engine
	client  *ent.Client
	secret  string
	tenantA *ent.Tenant
	tenantB *ent.Tenant
	userA   *ent.User
	endUser *ent.User
	ruleA   *ent.TicketAssignmentRule
	ruleB   *ent.TicketAssignmentRule
	ticketA *ent.Ticket
	ticketB *ent.Ticket
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:assignment_rule_http_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenantA := client.Tenant.Create().SetName("Rule A").SetCode("rule-a").SetDomain("rule-a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("Rule B").SetCode("rule-b").SetDomain("rule-b.example.com").SetStatus("active").SaveX(ctx)

	userA := client.User.Create().SetUsername("rule-a-owner").SetEmail("rule-a@example.com").SetName("Owner A").
		SetPasswordHash("hash").SetRole("super_admin").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	endUser := client.User.Create().SetUsername("rule-a-enduser").SetEmail("rule-a-end@example.com").SetName("EndUser A").
		SetPasswordHash("hash").SetRole("end_user").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)

	mkRule := func(name string, tenant *ent.Tenant) *ent.TicketAssignmentRule {
		return client.TicketAssignmentRule.Create().
			SetName(name).
			SetPriority(10).
			SetConditions(nil).
			SetActions(map[string]interface{}{"type": "user", "value": float64(userA.ID)}).
			SetIsActive(true).
			SetTenantID(tenant.ID).
			SaveX(ctx)
	}
	ruleA := mkRule("租户A规则", tenantA)
	ruleB := mkRule("租户B规则", tenantB)

	mkTicket := func(number, title string, tenant *ent.Tenant, priority string) *ent.Ticket {
		return client.Ticket.Create().
			SetTicketNumber(number).
			SetTitle(title).
			SetStatus("open").
			SetPriority(priority).
			SetRequesterID(userA.ID).
			SetTenantID(tenant.ID).
			SaveX(ctx)
	}
	ticketA := mkTicket("TK-A-001", "租户A工单", tenantA, "high")
	ticketB := mkTicket("TK-B-001", "租户B工单", tenantB, "high")

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	const secret = "assignment-rule-secret"
	ruleSvc := service.NewTicketAssignmentRuleService(client, logger)
	smartSvc := service.NewTicketAssignmentSmartService(client, logger, service.NewTicketAssignmentService(client, logger), ruleSvc)
	router.SetupRoutes(engine, &router.RouterConfig{
		JWTSecret:                    secret,
		Logger:                       logger,
		Client:                       client,
		TicketAssignmentSmartHandler: assignmentSmartHandler.NewHandler(smartSvc, ruleSvc, logger),
	})

	return &fixture{
		engine: engine, client: client, secret: secret,
		tenantA: tenantA, tenantB: tenantB,
		userA: userA, endUser: endUser,
		ruleA: ruleA, ruleB: ruleB,
		ticketA: ticketA, ticketB: ticketB,
	}
}

func (fx *fixture) do(t *testing.T, method, path string, user *ent.User, payload ...string) *httptest.ResponseRecorder {
	t.Helper()
	token, err := middleware.GenerateAccessToken(user.ID, user.Username, string(user.Role), user.TenantID, fx.secret, time.Hour)
	require.NoError(t, err)
	var reader io.Reader
	if len(payload) > 0 {
		reader = strings.NewReader(payload[0])
	}
	req := httptest.NewRequest(method, path, reader)
	if len(payload) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	fx.engine.ServeHTTP(w, req)
	return w
}

type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func decodeEnvelope(t *testing.T, w *httptest.ResponseRecorder) envelope {
	t.Helper()
	var env envelope
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), "body=%s", w.Body.String())
	return env
}

// QA-0335（P1）：管理员可把任意 JSON 存进规则 actions，但执行侧只认三种
// 固定形态且用 unchecked type assertion。写面必须 400 + 可操作文案，
// 历史脏规则在试运行/自动分派时必须返回错误原因而不是 panic→500。
func TestAssignmentRuleMalformedActionsHttpHonesty(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	base := "/api/v1/tickets/assignment-rules"

	w := fx.do(t, http.MethodPost, base, fx.userA,
		`{"name":"畸形规则","priority":10,"conditions":[],"actions":{"type":"round_robin","value":7},"isActive":true}`)
	require.Equal(t, http.StatusBadRequest, w.Code, "body=%s", w.Body.String())
	env := decodeEnvelope(t, w)
	require.Equal(t, 4000, env.Code, "body=%s", w.Body.String())
	require.Contains(t, env.Message, "value", "message=%s", env.Message)

	// 历史已落库的坏配置：试运行不得 panic/500，必须把原因回给操作员。
	legacy := fx.client.TicketAssignmentRule.Create().
		SetName("历史坏规则").SetPriority(20).
		SetActions(map[string]interface{}{"type": "user", "value": []interface{}{float64(fx.userA.ID)}}).
		SetIsActive(true).SetTenantID(fx.tenantA.ID).SaveX(ctx)
	var testW *httptest.ResponseRecorder
	require.NotPanics(t, func() {
		testW = fx.do(t, http.MethodPost, base+"/test", fx.userA,
			fmt.Sprintf(`{"ruleId":%d,"ticketId":%d}`, legacy.ID, fx.ticketA.ID))
	}, "legacy malformed rule must not panic the HTTP handler")
	require.Equal(t, http.StatusOK, testW.Code, "body=%s", testW.Body.String())
	require.Contains(t, decodeEnvelope(t, testW).Message, "success")
	var outcome struct {
		Data struct {
			Matched bool   `json:"matched"`
			Reason  string `json:"reason"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(testW.Body.Bytes(), &outcome))
	require.True(t, outcome.Data.Matched)
	require.Contains(t, outcome.Data.Reason, "动作配置", "reason=%s", outcome.Data.Reason)
}

func TestAssignmentRuleLifecycle(t *testing.T) {
	fx := newFixture(t)
	base := "/api/v1/tickets/assignment-rules"
	ctx := context.Background()

	t.Run("同租创建规则正控制camelCase", func(t *testing.T) {
		payload := `{"name":"新规则","priority":5,"conditions":[{"field":"priority","operator":"eq","value":"high"}],"actions":{"type":"user","value":` + fmt.Sprint(fx.userA.ID) + `},"isActive":true}`
		w := fx.do(t, http.MethodPost, base, fx.userA, payload)
		require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
		env := decodeEnvelope(t, w)
		require.Equal(t, 0, env.Code)
		require.Contains(t, w.Body.String(), `"isActive"`, "字段必须是 camelCase")
		require.Contains(t, w.Body.String(), `"executionCount"`)
		require.NotContains(t, w.Body.String(), `"is_active"`, "不得出现 snake_case 字段")
	})

	t.Run("本租Update正控制且跨租Update被条件谓词拦截", func(t *testing.T) {
		w := fx.do(t, http.MethodPut, fmt.Sprintf("%s/%d", base, fx.ruleA.ID), fx.userA, `{"name":"改名A"}`)
		require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
		require.Contains(t, w.Body.String(), `"name":"改名A"`)

		// 跨租户更新：UpdateOneID().Where(tenant) 命中 0 行 → *ent.NotFoundError
		// → classifyError 404/4004；对端规则名不得改变。
		w = fx.do(t, http.MethodPut, fmt.Sprintf("%s/%d", base, fx.ruleB.ID), fx.userA, `{"name":"越权改名"}`)
		require.Equal(t, http.StatusNotFound, w.Code, "body=%s", w.Body.String())
		require.Equal(t, 4004, decodeEnvelope(t, w).Code)
		b, err := fx.client.TicketAssignmentRule.Get(ctx, fx.ruleB.ID)
		require.NoError(t, err)
		require.Equal(t, "租户B规则", b.Name, "跨租户更新不得触碰对端")
	})

	t.Run("跨租户Delete是404掩码且零副作用", func(t *testing.T) {
		w := fx.do(t, http.MethodDelete, fmt.Sprintf("%s/%d", base, fx.ruleB.ID), fx.userA)
		require.Equal(t, http.StatusNotFound, w.Code, "body=%s", w.Body.String())
		require.Equal(t, 4004, decodeEnvelope(t, w).Code)
		n, err := fx.client.TicketAssignmentRule.Query().Where(ticketassignmentrule.TenantIDEQ(fx.tenantB.ID)).Count(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, n, "跨租户删除不得注销对端行")
	})

	t.Run("跨租户Test规则是404掩码", func(t *testing.T) {
		payload := `{"ruleId":` + fmt.Sprint(fx.ruleB.ID) + `,"ticketId":` + fmt.Sprint(fx.ticketA.ID) + `}`
		w := fx.do(t, http.MethodPost, base+"/test", fx.userA, payload)
		require.Equal(t, http.StatusNotFound, w.Code, "body=%s", w.Body.String())
		require.Equal(t, 4004, decodeEnvelope(t, w).Code)
	})

	t.Run("跨租户Test工单是404掩码零读取", func(t *testing.T) {
		payload := `{"ruleId":` + fmt.Sprint(fx.ruleA.ID) + `,"ticketId":` + fmt.Sprint(fx.ticketB.ID) + `}`
		w := fx.do(t, http.MethodPost, base+"/test", fx.userA, payload)
		require.Equal(t, http.StatusNotFound, w.Code, "body=%s", w.Body.String())
		require.Equal(t, 4004, decodeEnvelope(t, w).Code)
	})

	t.Run("auto-assign与recommendations跨租户工单404", func(t *testing.T) {
		// 预先钉好的语义（service 已用 NewBusinessError 404），锁定防回归。
		for _, probe := range []struct {
			method, path string
		}{
			{http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/auto-assign", fx.ticketB.ID)},
			{http.MethodGet, fmt.Sprintf("/api/v1/tickets/assign-recommendations/%d", fx.ticketB.ID)},
		} {
			w := fx.do(t, probe.method, probe.path, fx.userA)
			require.Equal(t, http.StatusNotFound, w.Code, "path=%s body=%s", probe.path, w.Body.String())
			require.Equal(t, 4004, decodeEnvelope(t, w).Code)
		}
	})

	t.Run("同租重复删除第二次是404不再假装成功", func(t *testing.T) {
		rule := fx.client.TicketAssignmentRule.Create().SetName("待删规则").SetIsActive(true).SetTenantID(fx.tenantA.ID).SaveX(ctx)
		w := fx.do(t, http.MethodDelete, fmt.Sprintf("%s/%d", base, rule.ID), fx.userA)
		require.Equal(t, http.StatusOK, w.Code)
		w = fx.do(t, http.MethodDelete, fmt.Sprintf("%s/%d", base, rule.ID), fx.userA)
		require.Equal(t, http.StatusNotFound, w.Code, "body=%s", w.Body.String())
		require.Equal(t, 4004, decodeEnvelope(t, w).Code)
	})

	t.Run("规则面权限码403禁拒", func(t *testing.T) {
		// §1.41：规则读取需 assignment_rule:read（end_user 不持有）。
		w := fx.do(t, http.MethodGet, base, fx.endUser)
		require.Equal(t, http.StatusForbidden, w.Code, "body=%s", w.Body.String())
		require.Equal(t, 2003, decodeEnvelope(t, w).Code)

		// 指派动作面 ticket:assign：end_user 也不持有。
		w = fx.do(t, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/auto-assign", fx.ticketA.ID), fx.endUser)
		require.Equal(t, http.StatusForbidden, w.Code, "body=%s", w.Body.String())
		require.Equal(t, 2003, decodeEnvelope(t, w).Code)
	})
}

// QA-0499（P1）：分派规则的数字型条件（category_id / department_id）永远匹配不上。
// case 里 conditions 来自 JSON（数字解码为 float64），而 compareValue 用 interface ==
// 比较：int(3) == float64(3) 恒为 false，导致「分类/部门 equals」规则保存成功、试运行
// 回「条件不匹配」、绑定到工单类型的自动分派也永不命中。
// 走真实 HTTP 写入 + 试运行端点 + 绑定规则自动分派落库三条路径判别。
func TestAssignmentRuleNumericConditionMatchHttp(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	base := "/api/v1/tickets/assignment-rules"

	category := fx.client.TicketCategory.Create().
		SetName("网络故障").SetCode("network").
		SetTenantID(fx.tenantA.ID).SaveX(ctx)
	department := fx.client.Department.Create().
		SetName("网络运维部").SetCode("netops").
		SetTenantID(fx.tenantA.ID).SaveX(ctx)
	ticket := fx.client.Ticket.Create().
		SetTicketNumber("TK-A-CAT-001").SetTitle("分类条件工单").
		SetStatus("open").SetPriority("high").
		SetRequesterID(fx.userA.ID).
		SetCategoryID(category.ID).SetDepartmentID(department.ID).
		SetTenantID(fx.tenantA.ID).SaveX(ctx)

	createRule := func(name, conditions string) int {
		t.Helper()
		payload := `{"name":"` + name + `","priority":5,"conditions":` + conditions +
			`,"actions":{"type":"user","value":` + fmt.Sprint(fx.userA.ID) + `},"isActive":true}`
		w := fx.do(t, http.MethodPost, base, fx.userA, payload)
		require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
		require.Equal(t, 0, decodeEnvelope(t, w).Code, "body=%s", w.Body.String())
		var created struct {
			Data struct {
				ID int `json:"id"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created), "body=%s", w.Body.String())
		require.NotZero(t, created.Data.ID)
		return created.Data.ID
	}
	testRule := func(ruleID int) (bool, string) {
		t.Helper()
		w := fx.do(t, http.MethodPost, base+"/test", fx.userA,
			fmt.Sprintf(`{"ruleId":%d,"ticketId":%d}`, ruleID, ticket.ID))
		require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
		var outcome struct {
			Data struct {
				Matched bool   `json:"matched"`
				Reason  string `json:"reason"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &outcome), "body=%s", w.Body.String())
		return outcome.Data.Matched, outcome.Data.Reason
	}

	t.Run("分类ID等值条件应命中", func(t *testing.T) {
		ruleID := createRule("分类等值规则",
			fmt.Sprintf(`[{"field":"category_id","operator":"equals","value":%d}]`, category.ID))
		matched, reason := testRule(ruleID)
		require.True(t, matched, "category_id equals %d 应命中，实际 reason=%s", category.ID, reason)
	})

	t.Run("部门ID等值条件应命中", func(t *testing.T) {
		ruleID := createRule("部门等值规则",
			fmt.Sprintf(`[{"field":"department_id","operator":"equals","value":%d}]`, department.ID))
		matched, reason := testRule(ruleID)
		require.True(t, matched, "department_id equals %d 应命中，实际 reason=%s", department.ID, reason)
	})

	t.Run("分类ID不等值条件不应命中", func(t *testing.T) {
		ruleID := createRule("分类不等值规则",
			fmt.Sprintf(`[{"field":"category_id","operator":"not_equals","value":%d}]`, category.ID))
		matched, reason := testRule(ruleID)
		require.False(t, matched, "category_id not_equals %d 不应命中，实际 reason=%s", category.ID, reason)
	})

	t.Run("优先级等值条件正控制", func(t *testing.T) {
		ruleID := createRule("优先级等值规则", `[{"field":"priority","operator":"equals","value":"high"}]`)
		matched, reason := testRule(ruleID)
		require.True(t, matched, "priority equals high 应命中，实际 reason=%s", reason)
	})

	t.Run("绑定规则自动分派真实落库", func(t *testing.T) {
		ruleID := createRule("自动分派分类规则",
			fmt.Sprintf(`[{"field":"category_id","operator":"equals","value":%d}]`, category.ID))
		logger := zaptest.NewLogger(t).Sugar()
		ruleSvc := service.NewTicketAssignmentRuleService(fx.client, logger)
		smartSvc := service.NewTicketAssignmentSmartService(fx.client, logger,
			service.NewTicketAssignmentService(fx.client, logger), ruleSvc)
		resp, err := smartSvc.AutoAssignWithRule(ctx, ticket.ID, fx.tenantA.ID, ruleID)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.NotNil(t, resp.AssignedTo)
		require.Equal(t, fx.userA.ID, *resp.AssignedTo)
		updated, err := fx.client.Ticket.Get(ctx, ticket.ID)
		require.NoError(t, err)
		require.NotZero(t, updated.AssigneeID, "自动分派必须真正写入 assignee_id")
		require.Equal(t, fx.userA.ID, updated.AssigneeID)
	})
}
