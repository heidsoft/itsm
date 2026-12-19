package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"itsm-backend/ent/enttest"

	baseent "entgo.io/ent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// dashboardAllFault 让第 nth 次 All 查询失败，其余查询正常。
func dashboardAllFault(nth int) baseent.Interceptor {
	seen := 0
	return baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			qc := baseent.QueryFromContext(ctx)
			if qc != nil && qc.Op == baseent.OpQueryAll {
				seen++
				if seen == nth {
					return nil, fmt.Errorf("injected dashboard All failure #%d", nth)
				}
			}
			return next.Query(ctx, q)
		})
	})
}

func newDashboardGetterFaultService(t *testing.T, inters ...baseent.Interceptor) *DashboardService {
	t.Helper()
	dsn := fmt.Sprintf("file:dash_getter_fault_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	client.Intercept(inters...)
	return &DashboardService{client: client, logger: zaptest.NewLogger(t).Sugar()}
}

// TestDashboardGetters_FailClosedOnQueryError 锁住看板子分析的 fail-closed 契约：
// GetDashboardOverview 会把子分析的错误上抛（与 KPI/趋势/SLA 同口径），因此每个
// getter 自身必须在 DB 查询失败时返回 error，而不能吞掉后返回空数组——「查询故障」
// 被伪装成「最近无活动 / 无满意度 / 无响应时间分布 / 无团队负载 / 无高峰数据」。
// responseTime/teamWorkload/peakHours 旧实现已上抛；recentActivities 与 satisfaction
// 旧实现 `return []..., nil` 吞错，是本次修复点。
func TestDashboardGetters_FailClosedOnQueryError(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(*DashboardService) error
	}{
		{"recentActivities", func(s *DashboardService) error {
			_, err := s.getRecentActivitiesForDashboard(context.Background(), 1, 10)
			return err
		}},
		{"satisfaction", func(s *DashboardService) error {
			_, err := s.getSatisfactionDataForDashboard(context.Background(), 1, 4)
			return err
		}},
		{"responseTimeDistribution", func(s *DashboardService) error {
			_, err := s.getResponseTimeDistribution(context.Background(), 1)
			return err
		}},
		{"teamWorkload", func(s *DashboardService) error {
			_, err := s.getTeamWorkload(context.Background(), 1)
			return err
		}},
		{"peakHours", func(s *DashboardService) error {
			_, err := s.getPeakHours(context.Background(), 1)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := newDashboardGetterFaultService(t, dashboardAllFault(1))
			err := tc.call(svc)
			require.Error(t, err, "%s 查询失败必须上抛，不得伪装成空数据", tc.name)
			assert.Contains(t, err.Error(), "injected dashboard All failure")
		})
	}
}

// TestDashboardTeamWorkload_NoCrossTenantAssigneeName 锁住团队负载「处理人姓名」富化的租户边界（QA-0369）。
//
// getTeamWorkload 的主查询按 ticket.tenant_id 限定，但历史脏数据/跨租重装可让
// ticket.assignee_id（无租户约束的裸整数 FK edge）指向他租用户。旧实现用裸
// User.Get(ctx, assigneeID) 富化姓名，使他租真实姓名出现在租户 A 的看板（API 200）。
//
// 负例：他租受指人姓名/用户名不得以任何形式出现在结果中；
// 正控制：本租受指人姓名必须正常展示（避免「一律清空」式假修）。
func TestDashboardTeamWorkload_NoCrossTenantAssigneeName(t *testing.T) {
	dsn := fmt.Sprintf("file:dash_team_tenant_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	svc := NewDashboardService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tenantA, err := createDashboardTestTenant(ctx, client, "team-a")
	require.NoError(t, err)
	tenantB, err := createDashboardTestTenant(ctx, client, "team-b")
	require.NoError(t, err)

	requesterA, err := createDashboardTestUser(ctx, client, tenantA.ID, "team-requester")
	require.NoError(t, err)
	ownAssignee, err := createDashboardTestUser(ctx, client, tenantA.ID, "team-own")
	require.NoError(t, err)
	require.NoError(t, client.User.UpdateOne(ownAssignee).SetName("Own-Assignee-A").Exec(ctx))

	strangerB, err := createDashboardTestUser(ctx, client, tenantB.ID, "team-stranger")
	require.NoError(t, err)
	require.NoError(t, client.User.UpdateOne(strangerB).SetName("LEAK-Stranger-B").Exec(ctx))

	// 租户 A 的两张工单：一张指向他租用户（脏引用），一张指向本租用户（正控制）。
	_, err = client.Ticket.Create().
		SetTitle("cross-tenant assignee").
		SetTicketNumber("DASH-TEAM-CROSS").
		SetRequesterID(requesterA.ID).
		SetAssigneeID(strangerB.ID).
		SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.Ticket.Create().
		SetTitle("same-tenant assignee").
		SetTicketNumber("DASH-TEAM-OWN").
		SetRequesterID(requesterA.ID).
		SetAssigneeID(ownAssignee.ID).
		SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)

	workload, err := svc.getTeamWorkload(ctx, tenantA.ID)
	require.NoError(t, err)

	var names []string
	for _, row := range workload {
		names = append(names, row.Assignee)
		assert.NotContains(t, row.Assignee, "LEAK-Stranger-B", "他租处理人姓名不得出现在团队负载")
		assert.NotContains(t, row.Assignee, "dashboarduserteam-stranger", "他租处理人用户名不得出现在团队负载")
	}
	assert.Contains(t, names, "Own-Assignee-A", "本租处理人姓名必须正常展示")
}
