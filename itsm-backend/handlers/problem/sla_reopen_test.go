package problem

import (
	"context"
	"testing"
	"time"

	"itsm-backend/dto"
	"itsm-backend/service/sla"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// problemSLAReopenTestSvc 只提供真实 sla.Store；截止时间计算不在本例路径上。
type problemSLAReopenTestSvc struct {
	store *sla.Store
}

func (s *problemSLAReopenTestSvc) CalculateSLADeadlineFromRequest(_ context.Context, _ int, _, _ string) (*dto.SLADeadlineResult, error) {
	return nil, nil
}

func (s *problemSLAReopenTestSvc) SLAStore() *sla.Store { return s.store }

// QA-0320：PUT /api/v1/problems/:id 把 resolved 改回 investigating 时，
// 业务侧清了 resolved_at/closed_at，但 sla_states 仍停 met/breached+resolved_at。
// FindOverdueAggregateIDs 只扫 active → 已重开且超期的问题永久退出逾期列表，
// 下次解决又被 RecordResolution 的 resolved_at 早退吞掉。
func TestProblemService_ReopenReactivatesSLAState(t *testing.T) {
	client, svc, ctx := setupProblemHandlerTest(t)
	defer client.Close()

	tenant := createProblemHandlerTenant(t, ctx, client, "sla-reopen")
	user := createProblemHandlerUser(t, ctx, client, tenant.ID, "sla-reopen")

	store := sla.NewStore(client, sla.NewEngine(nil))
	svc.SetSLAService(&problemSLAReopenTestSvc{store: store})

	p := createProblemHandlerProblem(t, ctx, svc, tenant.ID, user.ID)

	// 模拟解决后的 SLA 权威态：met + resolved_at 已写 + 截止时间已过。
	past := time.Now().Add(-2 * time.Hour)
	_, err := client.SLAState.Create().
		SetTenantID(tenant.ID).
		SetAggregateType("problem").
		SetAggregateID(p.ID).
		SetStatus("met").
		SetResolvedAt(time.Now().Add(-30 * time.Minute)).
		SetResponseDeadline(past).
		SetResolutionDeadline(past).
		Save(ctx)
	require.NoError(t, err)

	_, err = svc.Update(ctx, tenant.ID, p.ID, &Problem{Status: "investigating"}, user.ID, "agent")
	require.NoError(t, err)
	_, err = svc.Update(ctx, tenant.ID, p.ID, &Problem{Status: "resolved"}, user.ID, "agent")
	require.NoError(t, err)

	reopened, err := svc.Update(ctx, tenant.ID, p.ID, &Problem{Status: "investigating"}, user.ID, "agent")
	require.NoError(t, err)
	require.Nil(t, reopened.ResolvedAt, "业务侧重开必须清 resolved_at")

	state, err := store.GetState(ctx, tenant.ID, "problem", p.ID)
	require.NoError(t, err)
	assert.Equal(t, "active", state.Status, "重开后 SLA 权威状态必须回 active")
	assert.True(t, state.ResolvedAt.IsZero(), "重开后必须清 SLA resolved_at")

	ids, err := store.FindOverdueAggregateIDs(ctx, tenant.ID, "problem", time.Now())
	require.NoError(t, err)
	assert.Contains(t, ids, p.ID, "重开且已超期的问题必须重新进入逾期扫描")
}

func TestProblemService_ReopenWithoutSLABinding(t *testing.T) {
	client, svc, ctx := setupProblemHandlerTest(t)
	defer client.Close()

	tenant := createProblemHandlerTenant(t, ctx, client, "sla-nobinding")
	user := createProblemHandlerUser(t, ctx, client, tenant.ID, "sla-nobinding")
	store := sla.NewStore(client, sla.NewEngine(nil))
	svc.SetSLAService(&problemSLAReopenTestSvc{store: store})

	p := createProblemHandlerProblem(t, ctx, svc, tenant.ID, user.ID)
	_, err := svc.Update(ctx, tenant.ID, p.ID, &Problem{Status: "investigating"}, user.ID, "agent")
	require.NoError(t, err)
	_, err = svc.Update(ctx, tenant.ID, p.ID, &Problem{Status: "resolved"}, user.ID, "agent")
	require.NoError(t, err)
	_, err = svc.Update(ctx, tenant.ID, p.ID, &Problem{Status: "investigating"}, user.ID, "agent")
	require.NoError(t, err, "未绑定 SLA 的问题重开不得失败")
}
