package alert

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"itsm-backend/common"
	"itsm-backend/connector"
)

type promotionTestSource struct{}

func (promotionTestSource) Manifest() AlertSourceManifest {
	return AlertSourceManifest{Name: "wms-test", Version: "1.0.0", RequiredPermissions: []string{"alert:write"}}
}
func (promotionTestSource) ValidatePayload(map[string]interface{}) bool { return true }
func (promotionTestSource) Normalize(_ context.Context, tenantID int, _ map[string]interface{}) (*StandardAlert, error) {
	return &StandardAlert{
		AlertID: "wms-err-1", Source: "wms-test", TenantID: tenantID,
		Name: "WMS 出库异常", Severity: SeverityP1, Status: "firing", FiredAt: time.Now(),
	}, nil
}
func (promotionTestSource) Acknowledge(context.Context, string) error { return ErrNotSupportedInstance }
func (promotionTestSource) Resolve(context.Context, string) error     { return ErrNotSupportedInstance }
func (promotionTestSource) Close() error                              { return nil }

type promotionTestRepo struct{}

func (promotionTestRepo) Store(context.Context, int, *StandardAlert) (int64, bool, error) {
	return 1, true, nil
}

type promotionTestPromoter struct {
	result PromotionResult
	err    error
	called int
}

func (p *promotionTestPromoter) Promote(_ context.Context, _ int, _ *StandardAlert, _ []byte) (PromotionResult, error) {
	p.called++
	return p.result, p.err
}

func newPromotionHandler(promoter Promoter) *Handler {
	registry := &Registry{items: map[string]Factory{}}
	registry.Register(func() AlertSource { return promotionTestSource{} })
	h := &Handler{
		registry:         registry,
		connectorManager: new(connector.Manager),
		repository:       promotionTestRepo{},
		promoter:         promoter,
		envIsDevelopment: true,
	}
	return h
}

func promotionContext(body string) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/alerts/sources/wms-test/ingest", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "source", Value: "wms-test"}}
	c.Set("tenant_id", 1)
	return c, recorder
}

func TestIngestReturnsPromotionResult(t *testing.T) {
	gin.SetMode(gin.TestMode)
	promoter := &promotionTestPromoter{result: PromotionResult{Applied: true, IncidentID: 41, TicketID: 77}}
	h := newPromotionHandler(promoter)
	c, recorder := promotionContext(`{"alert_id":"wms-err-1"}`)

	h.Ingest(c)

	require.Equal(t, http.StatusOK, recorder.Code)
	var response common.Response
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, common.SuccessCode, response.Code)
	data, ok := response.Data.(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, float64(41), data["incident_id"])
	assert.Equal(t, float64(77), data["ticket_id"])
	assert.Equal(t, 1, promoter.called)
}

func TestIngestFailsClosedOnPromotionError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	promoter := &promotionTestPromoter{err: errors.New("ticket service unavailable")}
	h := newPromotionHandler(promoter)
	c, recorder := promotionContext(`{"alert_id":"wms-err-1"}`)

	h.Ingest(c)

	require.Equal(t, http.StatusUnprocessableEntity, recorder.Code)
	var response common.Response
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, common.UnprocessableEntityCode, response.Code)
	assert.Contains(t, response.Message, "告警转事件工单失败")
}

func TestIngestWithoutPromoterKeepsLegacyBehavior(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newPromotionHandler(nil)
	c, recorder := promotionContext(`{"alert_id":"wms-err-1"}`)

	h.Ingest(c)

	require.Equal(t, http.StatusOK, recorder.Code)
	var response common.Response
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	data, ok := response.Data.(map[string]interface{})
	require.True(t, ok)
	assert.Nil(t, data["incident_id"])
}
