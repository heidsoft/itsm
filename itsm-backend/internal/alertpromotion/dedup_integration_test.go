package alertpromotion

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"itsm-backend/connector"
	"itsm-backend/connector/alert"
	"itsm-backend/dto"
	"itsm-backend/ent/enttest"
	repositoryTicket "itsm-backend/repository/ticket"

	_ "github.com/mattn/go-sqlite3"
)

func TestPromoteWithRealDedupRejectsRedelivery(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:alert-promotion-"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	incidents := &countingIncidents{}
	tickets := &countingTickets{}
	p := New(incidents, nil, tickets, nil, connector.NewInboundDeduper(client, 5*time.Minute), nil, 9, nil)
	ctx := context.Background()
	a := testAlert()

	for i := 0; i < 3; i++ {
		result, err := p.Promote(ctx, 1, a, []byte(`{"alert_id":"wms-outbound-api-500"}`))
		require.NoError(t, err)
		if i == 0 {
			assert.True(t, result.Applied)
		} else {
			assert.True(t, result.Duplicate, "第 %d 次重投必须判为重复", i+1)
		}
	}
	assert.Equal(t, 1, incidents.created)
	assert.Equal(t, 1, tickets.created)

	status, found, err := connector.NewInboundDeduper(client, time.Minute).LookupStatus(ctx, 1, "alert:wms-webhook", a.AlertID)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "ok", status)
}

func TestPromoteWithRealDedupRecoversAfterFailure(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:alert-promotion-"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	dedup := connector.NewInboundDeduper(client, 5*time.Minute)
	incidents := &countingIncidents{}
	tickets := &countingTickets{failFirst: true}
	p := New(incidents, nil, tickets, nil, dedup, nil, 9, nil)
	ctx := context.Background()
	a := testAlert()

	_, err := p.Promote(ctx, 1, a, []byte("first"))
	require.Error(t, err, "首次建工单失败必须上抛")
	result, err := p.Promote(ctx, 1, a, []byte("retry"))
	require.NoError(t, err)
	assert.True(t, result.Applied, "失败释放去重后，重投必须能够接管")
	assert.Equal(t, 2, incidents.created, "失败路径下的事件重建是已知限制，验收脚本需记录")
	assert.Equal(t, 1, tickets.created)
}

// flakyMarkDedup 包装真实去重器，仅让 MarkProcessed 第一次失败，
// 用于复现「记账瞬时失败后上游重投」而不改业务步骤。
type flakyMarkDedup struct {
	inner    *connector.InboundDedup
	failNext bool
}

func (f *flakyMarkDedup) HandleBeforeProcess(ctx context.Context, tenantID int, connectorName, eventID string, payload []byte) (bool, error) {
	return f.inner.HandleBeforeProcess(ctx, tenantID, connectorName, eventID, payload)
}

func (f *flakyMarkDedup) MarkProcessed(ctx context.Context, tenantID int, connectorName, eventID, status string) error {
	if f.failNext {
		f.failNext = false
		return assert.AnError
	}
	return f.inner.MarkProcessed(ctx, tenantID, connectorName, eventID, status)
}

func (f *flakyMarkDedup) Forget(ctx context.Context, tenantID int, connectorName, eventID string) error {
	return f.inner.Forget(ctx, tenantID, connectorName, eventID)
}

// QA-0315 判别用例：MarkProcessed 失败后去重登记必须保留，
// 上游原样重投应判为重复，不得再建第二套事件+工单。
func TestPromoteWithRealDedupMarkFailureKeepsDedupOnRedelivery(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:alert-promotion-"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	dedup := &flakyMarkDedup{inner: connector.NewInboundDeduper(client, 5*time.Minute), failNext: true}
	incidents := &countingIncidents{}
	tickets := &countingTickets{}
	p := New(incidents, nil, tickets, nil, dedup, nil, 9, nil)
	ctx := context.Background()
	a := testAlert()

	_, err := p.Promote(ctx, 1, a, []byte("first"))
	require.Error(t, err, "记账失败必须上抛")

	result, err := p.Promote(ctx, 1, a, []byte("retry"))
	require.NoError(t, err)
	assert.True(t, result.Duplicate, "记账失败后去重登记必须保留，重投判重复")
	assert.False(t, result.Applied)
	assert.Equal(t, 1, incidents.created, "不得重复建事件")
	assert.Equal(t, 1, tickets.created, "不得重复建工单")
}

type countingIncidents struct {
	created int
}

func (c *countingIncidents) CreateAutomatedIncident(_ context.Context, _ *dto.CreateIncidentRequest, _ int, _ int) (*dto.IncidentResponse, error) {
	c.created++
	return &dto.IncidentResponse{ID: c.created, IncidentNumber: "INC-" + string(rune('0'+c.created)), Version: 1, Metadata: map[string]interface{}{}}, nil
}

type countingTickets struct {
	created   int
	attempts  int
	failFirst bool
}

func (c *countingTickets) CreateTicket(_ context.Context, _ *dto.CreateTicketRequest, _ int) (*repositoryTicket.Ticket, error) {
	c.attempts++
	if c.failFirst && c.attempts == 1 {
		return nil, assert.AnError
	}
	c.created++
	return &repositoryTicket.Ticket{ID: c.created}, nil
}

var _ alert.Promoter = (*Promoter)(nil)
