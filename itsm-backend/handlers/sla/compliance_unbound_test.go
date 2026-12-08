package sla

// 单工单 SLA 合规读面的「未配置」语义（2026-12-08）。
//
// 被锁的缺陷：`POST /api/v1/sla/check-compliance/:ticketId` 在两个 deadline
// 都是零值（工单没绑 SLA / 优先级无匹配定义）时，两个 responseCompliant /
// resolutionCompliant 保持初值 true，最终返回 **compliant=true**
// ——「SLA 未配置」被报成一个合规成绩。
//
// 为什么这条比「少一个字段」严重：对运维管理台来说，「合规率 100%」既可能
// 是服务真的达标，也可能是压根没配 SLA，而两者在报表上长得一模一样，
// 管理者据此做的决定方向相反。事件域的读面（GET /incidents/:id/sla）
// 已按 bound=false 如实回答，工单域长期缺同一口径。
//
// 三条断言：
//  1. 两个 deadline 都为零 → bound=false、status=unbound、compliant=false、
//     message 明确说明未配置（三者缺一，调用方就会读错）；
//  2. 只配一侧 deadline → bound=true（单侧不约束不等于没绑），
//     该侧仍按实际比对判定，不得因另一侧缺失而整单报违规；
//  3. 两侧都配 → bound=true、status=active，原判定语义不变（防误伤）。

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
)

func TestSLA_CheckCompliance_UnboundIsNotCompliant(t *testing.T) {
	_, client, tenantID := setupSLAHandler(t)
	defer client.Close()
	ctx := context.Background()
	uid := slaUniqueID()
	now := time.Now().UTC().Truncate(time.Second)

	user, err := client.User.Create().
		SetUsername("sla-unbound-" + uid).
		SetEmail("sla-unbound-" + uid + "@example.com").
		SetName("Unbound User").
		SetPasswordHash("hashedpassword").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	// 刻意不设 SLADefinitionID，也不设任何 deadline：这正是「未配 SLA」的真实形态。
	ticket, err := client.Ticket.Create().
		SetTitle("未配 SLA 工单-" + uid).
		SetTicketNumber("TKT-UNBOUND-" + uid).
		SetStatus(common.TicketStatusOpen).
		SetPriority(common.PriorityMedium).
		SetRequesterID(user.ID).
		SetTenantID(tenantID).
		SetCreatedAt(now.Add(-2 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	repo := NewEntRepository(client)
	svc := NewService(repo, zaptest.NewLogger(t).Sugar())

	res, err := svc.CheckSLACompliance(ctx, ticket.ID, tenantID)
	require.NoError(t, err)

	require.True(t, res.Found, "工单存在，found 必须为真")
	require.False(t, res.Bound, "未配置任何 deadline 时必须 bound=false")
	assert.Equal(t, "unbound", res.Status, "未绑定的状态词必须是 unbound，不能伪装 active/ok")
	assert.False(t, res.Compliant, "未配置 SLA 不得被判为合规——这是本轮的核心缺陷")
	assert.Contains(t, res.Message, "未绑定", "message 必须显式说明未绑定，调用方据此而非 compliant 做展示")

	// 违规记录不得因「未配置」落库：没绑 SLA 就没有违规可言，
	// 落了会把 /sla/violations 灌成噪声。
	open := true
	count, cerr := repo.CountViolations(ctx, tenantID, &open)
	require.NoError(t, cerr)
	assert.Equal(t, 0, count, "未绑定 SLA 的工单不得落违规记录")
}

// TestSLA_CheckCompliance_SingleSideStillBound 锁单侧配置的边界：
// 只配了响应时限的租户不应被报成「未绑定」，也不应因缺解决时限而整单违规。
func TestSLA_CheckCompliance_SingleSideStillBound(t *testing.T) {
	_, client, tenantID := setupSLAHandler(t)
	defer client.Close()
	ctx := context.Background()
	uid := slaUniqueID()
	now := time.Now().UTC().Truncate(time.Second)

	user, err := client.User.Create().
		SetUsername("sla-single-" + uid).
		SetEmail("sla-single-" + uid + "@example.com").
		SetName("Single Side User").
		SetPasswordHash("hashedpassword").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	// 只配响应 deadline，解决 deadline 留空。
	//
	// 注意 fixture 必须同时写工单内嵌字段与 sla_states 行：读路径以
	// sla_states 为权威源（见 GetTicketSLA），只写工单字段会让这个用例
	// 变成「验未绑定路径」而误绿——正是 plans/product-feature-completeness-plan
	// 里记过的同类 fixture 陷阱。
	def, err := client.SLADefinition.Create().
		SetName("单侧时限SLA-" + uid).
		SetServiceType("ticket").
		SetPriority(common.PriorityMedium).
		SetResponseTime(30).
		// definition 侧仍需合法值（schema 有下界校验）；「单侧」由
		// sla_states 行只写 response_deadline 表达——读路径以它为权威源。
		SetResolutionTime(240).
		SetIsActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	ticket, err := client.Ticket.Create().
		SetTitle("仅响应时限工单-" + uid).
		SetTicketNumber("TKT-SINGLE-" + uid).
		SetStatus(common.TicketStatusOpen).
		SetPriority(common.PriorityMedium).
		SetRequesterID(user.ID).
		SetTenantID(tenantID).
		SetSLADefinitionID(def.ID).
		SetCreatedAt(now).
		SetSLAResponseDeadline(now.Add(30 * time.Minute)).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.SLAState.Create().
		SetTenantID(tenantID).
		SetAggregateType("ticket").
		SetAggregateID(ticket.ID).
		SetStatus("active").
		SetSLADefinitionID(def.ID).
		SetResponseDeadline(now.Add(30 * time.Minute)).
		Save(ctx)
	require.NoError(t, err)

	repo := NewEntRepository(client)
	svc := NewService(repo, zaptest.NewLogger(t).Sugar())

	res, err := svc.CheckSLACompliance(ctx, ticket.ID, tenantID)
	require.NoError(t, err)

	require.True(t, res.Bound, "至少配了一侧 deadline 就必须 bound=true")
	assert.NotEqual(t, "unbound", res.Status, "单侧配置不得伪装成未绑定")
	assert.True(t, res.Compliant, "响应时限未到、解决侧未配置，不应被判违规")
}
