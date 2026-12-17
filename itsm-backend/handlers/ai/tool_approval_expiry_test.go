package ai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/handlers/ai"
	"itsm-backend/internal/commandbus"
)

func createAgedPendingInvocation(t *testing.T, client *ent.Client, tenantID, userID int, age time.Duration) *ent.ToolInvocation {
	t.Helper()
	inv, err := client.ToolInvocation.Create().
		SetTenantID(tenantID).
		SetUserID(userID).
		SetToolName("update_ticket").
		SetArguments(`{"ticketId":1}`).
		SetStatus("pending").
		SetNeedsApproval(true).
		SetApprovalState("pending").
		SetCreatedAt(time.Now().Add(-age)).
		Save(context.Background())
	require.NoError(t, err)
	return inv
}

// 待决调用超过有效期后，放行票必须被拒，状态落成 expired，且不产生执行命令。
func TestApproveToolRejectsExpiredPendingInvocation(t *testing.T) {
	client, tenantID, userID, svc := newToolDecisionFixture(t)
	ctx := context.Background()
	inv := createAgedPendingInvocation(t, client, tenantID, userID, 25*time.Hour)

	_, err := svc.ApproveTool(ctx, inv.ID, tenantID, userID, "super_admin", true, "过期后批准")
	require.Error(t, err)
	var bizErr *common.BusinessError
	require.True(t, errors.As(err, &bizErr))
	require.Equal(t, common.ConflictCode, bizErr.Code)
	require.Contains(t, bizErr.Message, "有效期")

	stored, err := client.ToolInvocation.Get(ctx, inv.ID)
	require.NoError(t, err)
	require.Equal(t, "expired", stored.ApprovalState)
	require.Zero(t, stored.ApprovedBy, "过期请求不得记录批准人")
	require.Contains(t, stored.ApprovalReason, "有效期")

	require.Zero(t, client.OperationalCommand.Query().
		Where(
			operationalcommand.TenantIDEQ(tenantID),
			operationalcommand.AggregateIDEQ(inv.ID),
		).
		CountX(ctx), "过期审批不得入箱执行")
}

// 有效期内的待决调用仍应正常放行，防止把「过期」实现成「一律拒绝」。
func TestApproveToolAllowsInvocationInsideWindow(t *testing.T) {
	client, tenantID, userID, svc := newToolDecisionFixture(t)
	ctx := context.Background()
	inv := createAgedPendingInvocation(t, client, tenantID, userID, time.Hour)

	state, err := svc.ApproveTool(ctx, inv.ID, tenantID, userID, "super_admin", true, "及时批准")
	require.NoError(t, err)
	require.Equal(t, "approved", state)

	stored := client.ToolInvocation.GetX(ctx, inv.ID)
	require.Equal(t, "approved", stored.ApprovalState)
	require.Equal(t, 1, client.OperationalCommand.Query().
		Where(
			operationalcommand.CommandTypeEQ(commandbus.CommandExecuteAITool),
			operationalcommand.AggregateIDEQ(inv.ID),
		).
		CountX(ctx))
}

// 拒绝票不受有效期限制：叫停一个已过期的请求是安全方向，也允许清理待办。
func TestRejectExpiredInvocationStillAllowed(t *testing.T) {
	client, tenantID, userID, svc := newToolDecisionFixture(t)
	ctx := context.Background()
	inv := createAgedPendingInvocation(t, client, tenantID, userID, 25*time.Hour)

	state, err := svc.ApproveTool(ctx, inv.ID, tenantID, userID, "super_admin", false, "清理过期请求")
	require.NoError(t, err)
	require.Equal(t, "rejected", state)
	require.Zero(t, client.OperationalCommand.Query().CountX(ctx))
}

// 双人审批：首审通过后超过有效期，第二票不得补上。
// 否则「双人复核」会退化成「迟早会通过」。
func TestSecondApproverCannotCompleteExpiredAwaitingSecond(t *testing.T) {
	client, tenantID, userID, svc := newToolDecisionFixture(t)
	ctx := context.Background()

	firstApprover := client.User.Create().
		SetUsername("first-approver").SetEmail("first@example.com").SetName("First").
		SetPasswordHash("hash").SetActive(true).SetTenantID(tenantID).
		SaveX(ctx)
	secondApprover := client.User.Create().
		SetUsername("second-approver").SetEmail("second@example.com").SetName("Second").
		SetPasswordHash("hash").SetActive(true).SetTenantID(tenantID).
		SaveX(ctx)

	inv := client.ToolInvocation.Create().
		SetTenantID(tenantID).
		SetUserID(userID).
		SetToolName("update_ticket").
		SetArguments(`{"ticketId":1}`).
		SetStatus("pending").
		SetNeedsApproval(true).
		SetApprovalState("awaiting_second").
		SetApprovedBy(firstApprover.ID).
		SetApprovedAt(time.Now().Add(-25 * time.Hour)).
		SetCreatedAt(time.Now().Add(-26 * time.Hour)).
		SaveX(ctx)

	_, err := svc.ApproveTool(ctx, inv.ID, tenantID, secondApprover.ID, "super_admin", true, "补第二票")
	require.Error(t, err)
	var bizErr *common.BusinessError
	require.True(t, errors.As(err, &bizErr))
	require.Equal(t, common.ConflictCode, bizErr.Code)
	require.Contains(t, bizErr.Message, "有效期")

	stored := client.ToolInvocation.GetX(ctx, inv.ID)
	require.Equal(t, "expired", stored.ApprovalState)
	require.Zero(t, client.OperationalCommand.Query().CountX(ctx), "过期复审不得入箱执行")
}

// HTTP 契约：过期审批对调用方表现为 409 + 明确文案，而不是 500 或静默成功。
func TestApproveExpiredToolHTTPContract(t *testing.T) {
	client, tenantID, userID, svc := newToolDecisionFixture(t)
	handler := ai.NewHandler(svc)
	router := gin.New()
	router.POST("/api/v1/agent/tools/:id/approve", func(c *gin.Context) {
		c.Set("tenant_id", tenantID)
		c.Set("user_id", userID)
		c.Set("role", "super_admin")
		handler.ApproveTool(c)
	})

	inv := createAgedPendingInvocation(t, client, tenantID, userID, 25*time.Hour)
	req := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/v1/agent/tools/%d/approve", inv.ID),
		bytes.NewBufferString(`{"approve":true,"reason":"ok"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusConflict, rec.Code)
	var response struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Equal(t, common.ConflictCode, response.Code)
	require.Contains(t, response.Message, "有效期")
}
