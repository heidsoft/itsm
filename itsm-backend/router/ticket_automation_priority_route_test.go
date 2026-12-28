// 自动化规则写面的真实路由回归（V104T-03）。
//
// 覆盖生产路由 POST/PUT /api/v1/tickets/automation-rules*（router/ticket_routes.go，
// 权限码 automation_rule:write）：
//   - 词表外 set_priority 必须 400/4000 + 领域文案可操作（点名动作与字段），坏规则不落库；
//   - 合法档位（含 urgent）必须照常 200，响应保持 camelCase 且无 snake_case 泄漏；
//   - 他租规则不得被本租更新改写（租户谓词 fail closed，正控制性质）。
package router

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent/enttest"
	"itsm-backend/ent/ticketautomationrule"
	"itsm-backend/middleware"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func TestAutomationRulePriorityWriteRouteHonesty(t *testing.T) {
	ctx := context.Background()
	dsn := fmt.Sprintf("file:router_auto_prio_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { client.Close() })

	logger := zaptest.NewLogger(t).Sugar()
	r := setupTicketRuleListRouter(t, client, logger)
	tenantA := seedTicketRuleTenant(ctx, t, client, "autoprio-a", 0)
	tenantB := seedTicketRuleTenant(ctx, t, client, "autoprio-b", 0)

	base := "/api/v1/tickets/automation-rules"
	doAs := func(t *testing.T, tenant ticketRuleListTenant, method, path, payload string) *httptest.ResponseRecorder {
		t.Helper()
		token, err := middleware.GenerateAccessToken(
			tenant.userID, tenant.username, "super_admin", tenant.tenantID, ticketRuleListSecret, time.Hour)
		require.NoError(t, err)
		req := httptest.NewRequest(method, path, strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// 1. 词表外动作：修复前 200 落库 + 执行期假成功，修复后必须 400 且不落库。
	w := doAs(t, tenantA, http.MethodPost, base,
		`{"name":"坏优先级规则","priority":10,"conditions":[],"actions":[{"type":"set_priority","priority":"critcial"}],"isActive":true}`)
	assert.Equal(t, http.StatusBadRequest, w.Code, "词表外动作修复前会 200 落库: body=%s", w.Body.String())
	var badEnv struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &badEnv), "body=%s", w.Body.String())
	assert.Equal(t, 4000, badEnv.Code, "body=%s", w.Body.String())
	assert.Contains(t, badEnv.Message, "set_priority", "错误文案必须点名失败的动作: %s", badEnv.Message)
	assert.Equal(t, 0, client.TicketAutomationRule.Query().
		Where(ticketautomationrule.TenantID(tenantA.tenantID)).CountX(ctx),
		"被拒规则不得落库")

	// 2. 正控制：词表内 urgent（升档阶梯的第 4 档）必须可创建，响应保持 camelCase。
	w = doAs(t, tenantA, http.MethodPost, base,
		`{"name":"紧急档位规则","priority":10,"conditions":[],"actions":[{"type":"set_priority","priority":"urgent"}],"isActive":true}`)
	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
	var okEnv struct {
		Code int `json:"code"`
		Data struct {
			ID             int `json:"id"`
			ExecutionCount int `json:"executionCount"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &okEnv), "body=%s", w.Body.String())
	assert.Equal(t, 0, okEnv.Code)
	require.NotZero(t, okEnv.Data.ID, "body=%s", w.Body.String())
	assert.NotContains(t, w.Body.String(), `"execution_count"`, "响应不得泄漏 snake_case 键")

	// 3. 更新面同样拒绝词表外动作，且不得改动存量动作。
	w = doAs(t, tenantA, http.MethodPut, fmt.Sprintf("%s/%d", base, okEnv.Data.ID),
		`{"actions":[{"type":"set_priority","priority":"banana"}]}`)
	assert.Equal(t, http.StatusBadRequest, w.Code, "更新面词表外动作修复前会 200 覆盖存量: body=%s", w.Body.String())
	stored := client.TicketAutomationRule.GetX(ctx, okEnv.Data.ID)
	require.Len(t, stored.Actions, 1)
	assert.Equal(t, "urgent", stored.Actions[0]["priority"], "被拒更新不得改动存量动作")

	// 4. 他租用户不得改写本租规则（租户谓词 fail closed）。
	w = doAs(t, tenantB, http.MethodPut, fmt.Sprintf("%s/%d", base, okEnv.Data.ID),
		`{"actions":[{"type":"set_priority","priority":"high"}]}`)
	assert.NotEqual(t, http.StatusOK, w.Code, "跨租更新不得成功: body=%s", w.Body.String())
	assert.Equal(t, "urgent", client.TicketAutomationRule.GetX(ctx, okEnv.Data.ID).Actions[0]["priority"],
		"跨租请求不得改动租户 A 的规则")
}
