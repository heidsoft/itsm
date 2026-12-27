package ticket

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	service "itsm-backend/internal/services"
	ticketrepo "itsm-backend/repository/ticket"
	"itsm-backend/service/sla"
)

func TestEscalateRepricesSLAFromCreation(t *testing.T) {
	for _, status := range []string{"active", "paused", "met"} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			logger := zap.NewNop().Sugar()
			client, tenant, user, tk, state := escalateReopenFixture(t, "deadline-"+status)
			start := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
			initial := client.SLADefinition.Create().SetTenantID(tenant.ID).SetName("P1").
				SetServiceType("incident").SetPriority("high").SetIsActive(true).
				SetResponseTime(30).SetResolutionTime(480).SaveX(ctx)
			target := client.SLADefinition.Create().SetTenantID(tenant.ID).SetName("P0").
				SetServiceType("incident").SetPriority("critical").SetIsActive(true).
				SetResponseTime(15).SetResolutionTime(120).SaveX(ctx)
			first := start.Add(time.Minute)
			ticketWrite := client.Ticket.UpdateOneID(tk.ID).SetCreatedAt(start).SetSLADefinitionID(initial.ID)
			stateWrite := client.SLAState.UpdateOneID(state.ID).SetStatus(status).SetSLADefinitionID(initial.ID).
				SetFirstResponseAt(first).SetPausedDurationSeconds(1800)
			if status != "met" {
				ticketWrite.SetStatus("in_progress").ClearResolvedAt()
				stateWrite.ClearResolvedAt()
			}
			if status == "paused" {
				stateWrite.SetPausedAt(start.Add(2 * time.Hour)).SetPauseReason("manual")
			}
			ticketWrite.SaveX(ctx)
			stateWrite.SaveX(ctx)
			monitor := service.NewSLAMonitorService(client, logger)
			monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
			h := NewHandler(NewService(NewEntRepository(ticketrepo.NewEntRepository(client, logger), client), nil, monitor, logger))
			r := escalateRouter(h, tenant, user)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/escalate", tk.ID), strings.NewReader(`{"reason":"P0"}`)))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			got := client.SLAState.GetX(ctx, state.ID)
			fresh := client.Ticket.GetX(ctx, tk.ID)
			require.Equal(t, target.ID, got.SLADefinitionID)
			require.Equal(t, target.ID, fresh.SLADefinitionID)
			require.Equal(t, 1800, got.PausedDurationSeconds)
			require.True(t, got.FirstResponseAt.Equal(first))
			require.True(t, got.ResponseDeadline.Equal(start.Add(15*time.Minute+1800*time.Second)))
			require.True(t, got.ResolutionDeadline.Equal(time.Date(2026, 12, 27, 11, 30, 0, 0, time.UTC)))
			require.True(t, got.ResponseDeadline.Equal(fresh.SLAResponseDeadline))
			require.True(t, got.ResolutionDeadline.Equal(fresh.SLAResolutionDeadline))
			if status == "paused" {
				require.Equal(t, "paused", got.Status)
				require.Equal(t, "manual", got.PauseReason)
				require.True(t, got.PausedAt.Equal(start.Add(2*time.Hour)))
			} else {
				require.Equal(t, "active", got.Status)
			}
		})
	}
}

// 组合场景（v13-sla-semantics-decision.md §5）：09:00 起算、09:30-10:00 暂停 30 分钟、
// 10:15 升级到解决时限 2 小时的策略 → 截止时间 11:30；重复升级/读取不得再次累加暂停时长。
func TestEscalateAfterPendingPreservesSinglePauseDuration(t *testing.T) {
	ctx := context.Background()
	logger := zap.NewNop().Sugar()
	client, tenant, user, tk, state := escalateReopenFixture(t, "combined")
	start := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	initial := client.SLADefinition.Create().SetTenantID(tenant.ID).SetName("P1").
		SetServiceType("incident").SetPriority("high").SetIsActive(true).
		SetResponseTime(30).SetResolutionTime(480).SaveX(ctx)
	target := client.SLADefinition.Create().SetTenantID(tenant.ID).SetName("P0").
		SetServiceType("incident").SetPriority("critical").SetIsActive(true).
		SetResponseTime(15).SetResolutionTime(120).SaveX(ctx)
	client.Ticket.UpdateOneID(tk.ID).SetCreatedAt(start).SetStatus("in_progress").
		ClearResolvedAt().SetSLADefinitionID(initial.ID).
		SetSLAResponseDeadline(start.Add(30*time.Minute + 30*time.Minute)).
		SetSLAResolutionDeadline(start.Add(480*time.Minute + 30*time.Minute)).SaveX(ctx)
	// 09:30-10:00 暂停已恢复后的权威行：累计暂停 1800 秒且截止时间已顺延 30 分钟。
	client.SLAState.UpdateOneID(state.ID).SetStatus("active").SetSLADefinitionID(initial.ID).
		SetResponseDeadline(start.Add(60 * time.Minute)).
		SetResolutionDeadline(start.Add(480*time.Minute + 30*time.Minute)).
		ClearResolvedAt().ClearPausedAt().SetPausedDurationSeconds(1800).SaveX(ctx)

	monitor := service.NewSLAMonitorService(client, logger)
	monitor.SetSLAStore(sla.NewStore(client, sla.NewEngine(nil)))
	r := escalateRouter(NewHandler(NewService(NewEntRepository(ticketrepo.NewEntRepository(client, logger), client), nil, monitor, logger)), tenant, user)
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/escalate", tk.ID), strings.NewReader(`{"reason":"P0"}`)))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		got := client.SLAState.GetX(ctx, state.ID)
		require.Equal(t, target.ID, got.SLADefinitionID)
		require.Equal(t, 1800, got.PausedDurationSeconds, "第 %d 次升级不得重复累加暂停时长", i+1)
		require.True(t, got.ResponseDeadline.Equal(start.Add(45*time.Minute)))
		require.True(t, got.ResolutionDeadline.Equal(time.Date(2026, 12, 27, 11, 30, 0, 0, time.UTC)))
	}
}
