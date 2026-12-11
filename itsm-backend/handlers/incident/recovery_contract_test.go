package incident

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/incidentevent"
	service "itsm-backend/internal/services"
)

type recoveryFixture struct {
	client   *ent.Client
	tenantID int
	userID   int
	incident *ent.Incident
	handler  *IncidentHandler
}

func newRecoveryFixture(t *testing.T, status string, metadata map[string]interface{}) *recoveryFixture {
	t.Helper()
	placeholder := &recordingProduction{}
	f := newRecoveryFixtureWithProduction(t, status, metadata, placeholder)
	placeholder.IncidentProductionService = service.NewIncidentService(f.client, zap.NewNop().Sugar(), nil)
	return f
}

func newRecoveryFixtureWithProduction(t *testing.T, status string, metadata map[string]interface{}, production IncidentProductionService) *recoveryFixture {
	t.Helper()
	dsn := "file:recovery-" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared&_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	tenant := client.Tenant.Create().SetName("Recovery").SetCode("recovery").SetDomain("recovery.test").SaveX(ctx)
	user := client.User.Create().SetUsername("reporter").SetName("Reporter").SetEmail("reporter@example.com").SetPasswordHash("hash").SetTenantID(tenant.ID).SaveX(ctx)
	inc := client.Incident.Create().
		SetTitle("WMS 出库异常").SetIncidentNumber("INC-recovery-" + strconv.Itoa(tenant.ID)).
		SetStatus(status).SetReporterID(user.ID).SetTenantID(tenant.ID).
		SetMetadata(metadata).SaveX(ctx)

	h := NewHandler(NewService(NewEntRepository(client), nil, production, nil, nil, nil, nil, zap.NewNop().Sugar()))
	return &recoveryFixture{client: client, tenantID: tenant.ID, userID: user.ID, incident: inc, handler: h}
}

// recordingProduction 只覆盖 ConfirmRecovery 会调用的两个生命周期方法，其余方法
// 由嵌入接口委托给真实服务。failResolve / failClose 用于精确注入瞬时失败。
type recordingProduction struct {
	IncidentProductionService
	failResolve bool
	failClose   bool
}

func (p *recordingProduction) ResolveIncident(ctx context.Context, id, userID, tenantID int, resolution, rootCause string) error {
	if p.failResolve {
		return errors.New("injected resolve failure")
	}
	return p.IncidentProductionService.ResolveIncident(ctx, id, userID, tenantID, resolution, rootCause)
}

func (p *recordingProduction) CloseIncident(ctx context.Context, id, userID, tenantID int, closeNotes string) error {
	if p.failClose {
		return errors.New("injected close failure")
	}
	return p.IncidentProductionService.CloseIncident(ctx, id, userID, tenantID, closeNotes)
}

func (f *recoveryFixture) post(t *testing.T, tenantID, userID int, body string) (int, map[string]interface{}) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("tenant_id", tenantID)
		c.Set("user_id", userID)
	})
	r.POST("/api/v1/incidents/:id/confirm-recovery", f.handler.ConfirmRecovery)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/incidents/"+strconv.Itoa(f.incident.ID)+"/confirm-recovery", strings.NewReader(body)))
	var response map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &response)
	return w.Code, response
}

func TestConfirmRecoveryClosesIncidentAndRecordsConfirmation(t *testing.T) {
	f := newRecoveryFixture(t, "in_progress", map[string]interface{}{"ticketId": float64(77), "alertId": "wms-err-1"})

	status, response := f.post(t, f.tenantID, f.userID, `{"note":"出库任务已恢复"}`)
	require.Equal(t, http.StatusOK, status, response)
	require.Equal(t, float64(0), response["code"])

	ctx := context.Background()
	saved := f.client.Incident.GetX(ctx, f.incident.ID)
	require.Equal(t, "closed", saved.Status)
	require.NotNil(t, saved.ClosedAt)
	require.True(t, saved.Metadata["recoveryConfirmed"].(bool))
	require.Equal(t, float64(f.userID), saved.Metadata["recoveryConfirmedBy"])
	require.Equal(t, "出库任务已恢复", saved.Metadata["recoveryNote"])
	require.NotEmpty(t, saved.Metadata["recoveryConfirmedAt"])
	require.Equal(t, "wms-err-1", saved.Metadata["alertId"], "原有 metadata 不得丢失")
	require.Equal(t, float64(77), saved.Metadata["ticketId"], "跟进工单关联不得丢失")

	events := f.client.IncidentEvent.Query().Where(incidentevent.IncidentIDEQ(f.incident.ID)).AllX(ctx)
	types := map[string]bool{}
	for _, event := range events {
		types[event.EventType] = true
	}
	require.True(t, types["resolution"], "解决必须经权威生命周期并留事件")
	require.True(t, types["closure"], "关闭必须经权威生命周期并留事件")
}

func TestConfirmRecoveryRejectsBlankNote(t *testing.T) {
	f := newRecoveryFixture(t, "in_progress", map[string]interface{}{"ticketId": 77})
	status, response := f.post(t, f.tenantID, f.userID, `{"note":"   "}`)
	require.Equal(t, http.StatusBadRequest, status, response)
	require.Equal(t, float64(1001), response["code"])
	require.Equal(t, "in_progress", f.client.Incident.GetX(context.Background(), f.incident.ID).Status)
}

func TestConfirmRecoveryRequiresLinkedTicket(t *testing.T) {
	f := newRecoveryFixture(t, "in_progress", map[string]interface{}{"alertId": "wms-err-1"})
	status, response := f.post(t, f.tenantID, f.userID, `{"note":"已恢复"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, response)
	require.Equal(t, float64(4220), response["code"])
}

func TestConfirmRecoveryRejectsForeignTenant(t *testing.T) {
	f := newRecoveryFixture(t, "in_progress", map[string]interface{}{"ticketId": 77})
	status, response := f.post(t, f.tenantID+99, f.userID, `{"note":"已恢复"}`)
	require.Equal(t, http.StatusNotFound, status, response)
	require.Equal(t, float64(4004), response["code"])
}

func TestConfirmRecoveryRejectsNonOwner(t *testing.T) {
	f := newRecoveryFixture(t, "in_progress", map[string]interface{}{"ticketId": 77})
	ctx := context.Background()
	other := f.client.User.Create().SetUsername("other").SetName("Other").SetEmail("other@example.com").SetPasswordHash("hash").SetTenantID(f.tenantID).SaveX(ctx)

	status, response := f.post(t, f.tenantID, other.ID, `{"note":"已恢复"}`)
	require.Equal(t, http.StatusForbidden, status, response)
	require.Equal(t, float64(2003), response["code"])
	require.Equal(t, "in_progress", f.client.Incident.GetX(ctx, f.incident.ID).Status)
}

func TestConfirmRecoveryRejectsTerminalAndDuplicate(t *testing.T) {
	f := newRecoveryFixture(t, "closed", map[string]interface{}{"ticketId": 77})
	status, response := f.post(t, f.tenantID, f.userID, `{"note":"已恢复"}`)
	require.Equal(t, http.StatusConflict, status, response)
	require.Equal(t, float64(4090), response["code"])

	ctx := context.Background()
	confirmed := f.client.Incident.UpdateOneID(f.incident.ID).
		SetStatus("in_progress").
		SetMetadata(map[string]interface{}{"ticketId": 77, "recoveryConfirmed": true}).
		SaveX(ctx)
	_ = confirmed
	status, response = f.post(t, f.tenantID, f.userID, `{"note":"已恢复"}`)
	require.Equal(t, http.StatusConflict, status, response)
}

// QA-0314: 生命周期写失败后不得把事件永久钉在「已确认但未关闭」的不可重试状态。
func TestConfirmRecoveryResolveFailureRemainsRetryable(t *testing.T) {
	production := &recordingProduction{failResolve: true}
	f := newRecoveryFixtureWithProduction(t, "in_progress", map[string]interface{}{"ticketId": float64(77), "alertId": "wms-err-retry"}, production)
	production.IncidentProductionService = service.NewIncidentService(f.client, zap.NewNop().Sugar(), nil)

	status, response := f.post(t, f.tenantID, f.userID, `{"note":"出库任务已恢复"}`)
	require.NotEqual(t, http.StatusOK, status, response)
	ctx := context.Background()
	afterFailure := f.client.Incident.GetX(ctx, f.incident.ID)
	require.Equal(t, "in_progress", afterFailure.Status)
	require.NotEqual(t, true, afterFailure.Metadata["recoveryConfirmed"], "生命周期失败后不得落正式确认标记")

	production.failResolve = false
	status, response = f.post(t, f.tenantID, f.userID, `{"note":"出库任务已恢复"}`)
	require.Equal(t, http.StatusOK, status, response)
	saved := f.client.Incident.GetX(ctx, f.incident.ID)
	require.Equal(t, "closed", saved.Status)
	require.Equal(t, true, saved.Metadata["recoveryConfirmed"])
	require.Equal(t, "出库任务已恢复", saved.Metadata["recoveryNote"])
	require.Equal(t, "wms-err-retry", saved.Metadata["alertId"])
}

func TestConfirmRecoveryCloseFailureRemainsRetryable(t *testing.T) {
	production := &recordingProduction{failClose: true}
	f := newRecoveryFixtureWithProduction(t, "resolved", map[string]interface{}{"ticketId": float64(88)}, production)
	production.IncidentProductionService = service.NewIncidentService(f.client, zap.NewNop().Sugar(), nil)

	status, response := f.post(t, f.tenantID, f.userID, `{"note":"分拣线已恢复"}`)
	require.NotEqual(t, http.StatusOK, status, response)
	ctx := context.Background()
	afterFailure := f.client.Incident.GetX(ctx, f.incident.ID)
	require.Equal(t, "resolved", afterFailure.Status)
	require.NotEqual(t, true, afterFailure.Metadata["recoveryConfirmed"], "关闭失败后不得落正式确认标记")

	production.failClose = false
	status, response = f.post(t, f.tenantID, f.userID, `{"note":"分拣线已恢复"}`)
	require.Equal(t, http.StatusOK, status, response)
	saved := f.client.Incident.GetX(ctx, f.incident.ID)
	require.Equal(t, "closed", saved.Status)
	require.Equal(t, true, saved.Metadata["recoveryConfirmed"])
	require.Equal(t, "分拣线已恢复", saved.Metadata["recoveryNote"])
}
