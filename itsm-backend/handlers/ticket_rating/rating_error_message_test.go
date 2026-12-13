// Package ticket_rating 的评分面错误文案回归（QA-0329）。
//
// 缺陷形态（需求 #9：错误信息不能帮助用户完成下一步操作）：
// SubmitRating 服务层对三类业务违规返回带可操作文案的 BusinessError：
//   - 待解决工单评分 → "只能对已解决或已关闭的工单进行评分"
//   - 非申请人评分     → "只有申请人可以评分"
//   - 重复评分         → "该工单已经评分过了"
//
// 但 handler 用 FailWithErr(c, err, "操作失败")，classifyError 虽已提取领域文案，
// FailWithErr 却丢弃它、只写 publicMsg="操作失败"。用户看到「操作失败」无从知道
// 该换已解决工单、该换申请人账号、还是该直接查看已有评分——业务拒绝退化成无信息盖章。
//
// 正解是 RespondError：分类成功时透出领域安全文案，未分类（驱动错误等）仍回落
// fallback 且不泄漏 err.Error()。本测试锁定「文案必须到达响应体」这一契约。
package ticket_rating_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSubmitRatingSurfacesActionableDomainMessage(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()

	t.Run("待解决工单评分透出可操作原因", func(t *testing.T) {
		pending := fx.createTicket(t, ctx, "RT-ERR-PENDING", "open", fx.tenantA.ID, fx.requesterA.ID)
		w := fx.do(t, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/rating", pending.ID),
			fx.requesterA, `{"rating":5}`)
		require.Equal(t, http.StatusBadRequest, w.Code, "body=%s", w.Body.String())
		require.Equal(t, 1001, decodeEnvelope(t, w).Code)
		require.Contains(t, decodeEnvelope(t, w).Message, "只能对已解决或已关闭的工单进行评分",
			"业务拒绝必须告诉用户下一步做什么，body=%s", w.Body.String())
	})

	t.Run("非申请人评分透出可操作原因", func(t *testing.T) {
		resolved := fx.createTicket(t, ctx, "RT-ERR-FORBIDDEN", "resolved", fx.tenantA.ID, fx.requesterA.ID)
		w := fx.do(t, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/rating", resolved.ID),
			fx.endUser, `{"rating":2}`)
		require.Equal(t, http.StatusForbidden, w.Code, "body=%s", w.Body.String())
		require.Equal(t, 2003, decodeEnvelope(t, w).Code)
		require.Contains(t, decodeEnvelope(t, w).Message, "只有申请人可以评分",
			"body=%s", w.Body.String())
	})

	t.Run("重复评分透出可操作原因", func(t *testing.T) {
		resolved := fx.createTicket(t, ctx, "RT-ERR-DUP", "resolved", fx.tenantA.ID, fx.requesterA.ID)
		// 第一次成功落评，制造真实的「已评分」权威态。
		first := fx.do(t, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/rating", resolved.ID),
			fx.requesterA, `{"rating":5}`)
		require.Equal(t, http.StatusOK, first.Code, "body=%s", first.Body.String())
		second := fx.do(t, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/rating", resolved.ID),
			fx.requesterA, `{"rating":4}`)
		require.Equal(t, http.StatusConflict, second.Code, "body=%s", second.Body.String())
		require.Equal(t, 4090, decodeEnvelope(t, second).Code)
		require.Contains(t, decodeEnvelope(t, second).Message, "该工单已经评分过了",
			"body=%s", second.Body.String())
	})
}

// 未分类错误仍必须回落 generic 文案、不得泄漏 err.Error() 内部串——
// 防止「为了透出文案」把 RespondError 改成裸 c.JSON(err.Error()) 的假绿。
func TestSubmitRatingDoesNotLeakInternalError(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	// 不存在的工单：ent.NotFoundError 被包装成 "ticket not found: %w"，
	// classifyError 归为 404，领域文案不应泄漏内部实体名。
	missing := fx.createTicket(t, ctx, "RT-MISSING", "resolved", fx.tenantA.ID, fx.requesterA.ID)
	// 用一个不存在的 ID（远大于已创建的最大 ID）触发 not found。
	require.NotNil(t, missing)
	w := fx.do(t, http.MethodPost, "/api/v1/tickets/99999999/rating",
		fx.requesterA, `{"rating":5}`)
	require.Equal(t, http.StatusNotFound, w.Code, "body=%s", w.Body.String())
	require.Equal(t, 4004, decodeEnvelope(t, w).Code)
	body := w.Body.String()
	require.NotContains(t, body, "ticket not found", "不得泄漏内部错误串")
	require.NotContains(t, body, "ent:", "不得泄漏 ent 内部实体名")
}
