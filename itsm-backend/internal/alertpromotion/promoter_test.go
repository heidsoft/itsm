package alertpromotion

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"itsm-backend/common"
	"itsm-backend/connector/alert"
	"itsm-backend/dto"
	repositoryTicket "itsm-backend/repository/ticket"
)

type fakeIncidents struct {
	resp *dto.IncidentResponse
	err  error
	req  *dto.CreateIncidentRequest
}

func (f *fakeIncidents) CreateAutomatedIncident(_ context.Context, req *dto.CreateIncidentRequest, _ int, _ int) (*dto.IncidentResponse, error) {
	f.req = req
	return f.resp, f.err
}

type fakeIncidentUpdater struct {
	req *dto.UpdateIncidentRequest
	err error
}

func (f *fakeIncidentUpdater) UpdateIncident(_ context.Context, _ int, req *dto.UpdateIncidentRequest, _ int) (*dto.IncidentResponse, error) {
	f.req = req
	return nil, f.err
}

type fakeTickets struct {
	resp *repositoryTicket.Ticket
	err  error
	req  *dto.CreateTicketRequest
}

func (f *fakeTickets) CreateTicket(_ context.Context, req *dto.CreateTicketRequest, _ int) (*repositoryTicket.Ticket, error) {
	f.req = req
	return f.resp, f.err
}

type fakeCIs struct {
	calls int
	err   error
}

func (f *fakeCIs) SetConfigurationItems(_ context.Context, _ int, _ []int, _ int) error {
	f.calls++
	return f.err
}

type fakeDedup struct {
	duplicate   bool
	registerErr error
	markErr     error
	forgetErr   error
	registered  int
	marked      int
	forgotten   int
	status      string
}

func (f *fakeDedup) HandleBeforeProcess(_ context.Context, _ int, _ string, _ string, _ []byte) (bool, error) {
	f.registered++
	return f.duplicate, f.registerErr
}

func (f *fakeDedup) MarkProcessed(_ context.Context, _ int, _ string, _ string, status string) error {
	f.marked++
	f.status = status
	return f.markErr
}

func (f *fakeDedup) Forget(_ context.Context, _ int, _ string, _ string) error {
	f.forgotten++
	return f.forgetErr
}

type fakeCILookup struct {
	ids []int
	err error
}

func (f *fakeCILookup) FindCIIDs(_ context.Context, _ int, _ map[string]string) ([]int, error) {
	return f.ids, f.err
}

func testAlert() *alert.StandardAlert {
	fired := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	return &alert.StandardAlert{
		AlertID:     "wms-outbound-api-500",
		Source:      "wms-webhook",
		Name:        "WMS 出库接口异常",
		Description: "出库任务创建失败",
		Severity:    alert.SeverityP1,
		Status:      "firing",
		Labels:      map[string]string{"ci_number": "WMS-01"},
		Service:     "wms",
		FiredAt:     fired,
	}
}

func newHarness() (*Promoter, *fakeIncidents, *fakeIncidentUpdater, *fakeTickets, *fakeCIs, *fakeDedup, *fakeCILookup) {
	incidents := &fakeIncidents{resp: &dto.IncidentResponse{ID: 41, IncidentNumber: "INC-000041", Version: 1, Metadata: map[string]interface{}{"alertId": "wms-outbound-api-500"}}}
	updater := &fakeIncidentUpdater{}
	tickets := &fakeTickets{resp: &repositoryTicket.Ticket{ID: 77}}
	cis := &fakeCIs{}
	dedup := &fakeDedup{}
	lookup := &fakeCILookup{ids: []int{3, 5}}
	p := New(incidents, updater, tickets, cis, dedup, lookup, 9, nil)
	return p, incidents, updater, tickets, cis, dedup, lookup
}

func TestPromoteCreatesIncidentAndTicket(t *testing.T) {
	p, incidents, updater, tickets, cis, dedup, _ := newHarness()

	result, err := p.Promote(context.Background(), 1, testAlert(), []byte(`{"alert_id":"wms-outbound-api-500"}`))
	require.NoError(t, err)
	assert.True(t, result.Applied)
	assert.False(t, result.Duplicate)
	assert.Equal(t, 41, result.IncidentID)
	assert.Equal(t, 77, result.TicketID)

	assert.Equal(t, 1, dedup.registered)
	assert.Equal(t, 1, dedup.marked)
	assert.Equal(t, "ok", dedup.status)
	assert.Equal(t, 0, dedup.forgotten)

	require.NotNil(t, incidents.req)
	assert.Equal(t, "critical", incidents.req.Priority)
	assert.Equal(t, []int{3, 5}, incidents.req.ConfigurationItemIDs)
	assert.Equal(t, "alert-ingest", incidents.req.Metadata["promotion"])
	assert.Equal(t, "wms-outbound-api-500", incidents.req.Metadata["alertId"])

	require.NotNil(t, tickets.req)
	assert.Equal(t, 9, tickets.req.RequesterID, "跟进工单必须有自动化账号作为申请人")
	assert.Equal(t, 41, tickets.req.FormFields["incident_id"])
	assert.Equal(t, "INC-000041", tickets.req.FormFields["incident_number"])
	assert.Equal(t, "wms-outbound-api-500", tickets.req.FormFields["alert_id"])

	assert.Equal(t, 1, cis.calls)
	require.NotNil(t, updater.req)
	assert.Equal(t, 77, updater.req.Metadata["ticketId"])
	assert.Equal(t, "wms-outbound-api-500", updater.req.Metadata["alertId"], "原有 metadata 不能被覆盖丢失")
	assert.Equal(t, 1, updater.req.Version)
}

func TestPromoteDuplicateIsNoop(t *testing.T) {
	p, incidents, _, tickets, _, dedup, _ := newHarness()
	dedup.duplicate = true

	result, err := p.Promote(context.Background(), 1, testAlert(), nil)
	require.NoError(t, err)
	assert.True(t, result.Duplicate)
	assert.False(t, result.Applied)
	assert.Nil(t, incidents.req)
	assert.Nil(t, tickets.req)
	assert.Equal(t, 0, dedup.marked)
}

func TestPromoteFailureReleasesDedup(t *testing.T) {
	p, _, _, tickets, _, dedup, _ := newHarness()
	tickets.err = errors.New("ticket service unavailable")

	result, err := p.Promote(context.Background(), 1, testAlert(), nil)
	require.Error(t, err)
	assert.False(t, result.Applied)
	assert.Equal(t, 41, result.IncidentID, "事件已创建，反馈给调用方便于排障")
	assert.Equal(t, 0, result.TicketID)
	assert.Equal(t, 1, dedup.forgotten, "失败必须释放去重登记，允许上游重投接管")
	assert.Equal(t, 0, dedup.marked)
}

func TestPromoteMarkProcessedFailureKeepsDedup(t *testing.T) {
	// QA-0315: MarkProcessed 是去重记账的收尾步骤，此时事件与工单均已建成。
	// 若记账瞬时失败，去重登记必须保留，否则上游重投会重复建单。
	p, _, _, _, _, dedup, _ := newHarness()
	dedup.markErr = errors.New("dedup store temporarily unavailable")

	result, err := p.Promote(context.Background(), 1, testAlert(), []byte("first"))
	require.Error(t, err, "记账失败必须如实上抛")
	assert.False(t, result.Applied)
	assert.Equal(t, 41, result.IncidentID, "事件已建成，反馈给调用方便于排障")
	assert.Equal(t, 77, result.TicketID, "工单已建成，反馈给调用方便于排障")
	assert.Equal(t, 1, dedup.marked)
	assert.Equal(t, 0, dedup.forgotten, "业务单据已落地，去重登记不得释放")
}

func TestPromoteWithoutReporterFailsClosed(t *testing.T) {
	p, _, _, _, _, dedup, _ := newHarness()
	p.reporterID = 0

	_, err := p.Promote(context.Background(), 1, testAlert(), nil)
	assert.ErrorIs(t, err, ErrReporterUnconfigured)
	assert.Equal(t, 0, dedup.registered)
}

// fakeIncidentMetadataReader 模拟事件域最新读面：CAS 冲突后返回推进过的 metadata/version。
type fakeIncidentMetadataReader struct {
	metadata map[string]interface{}
	version  int
	calls    int
}

func (f *fakeIncidentMetadataReader) GetIncidentMetadata(_ context.Context, _, _ int) (map[string]interface{}, int, error) {
	f.calls++
	return f.metadata, f.version, nil
}

// flakyIncidentUpdater 第一次写回抛版本冲突（事件创建后规则/工作流可能同步改版本），
// 之后成功；同时实现 reader，验证冲突后按最新 metadata 重试而不是覆盖并发写入。
type flakyIncidentUpdater struct {
	reqs         []*dto.UpdateIncidentRequest
	reader       *fakeIncidentMetadataReader
	permanentErr error
}

func (f *flakyIncidentUpdater) UpdateIncident(_ context.Context, id int, req *dto.UpdateIncidentRequest, _ int) (*dto.IncidentResponse, error) {
	f.reqs = append(f.reqs, req)
	if f.permanentErr != nil {
		return nil, f.permanentErr
	}
	if len(f.reqs) == 1 {
		return nil, common.NewVersionConflictError("事件", id, req.Version, f.reader.version)
	}
	return nil, nil
}

func (f *flakyIncidentUpdater) GetIncidentMetadata(ctx context.Context, id, tenantID int) (map[string]interface{}, int, error) {
	return f.reader.GetIncidentMetadata(ctx, id, tenantID)
}

// QA-0321 判别用例 1：事件创建后版本被并发推进，回写 ticketId 必须重试且保留最新 metadata。
func TestPromoteRelinksTicketAfterIncidentVersionConflict(t *testing.T) {
	p, incidents, _, _, _, dedup, _ := newHarness()
	incidents.resp.Version = 1
	reader := &fakeIncidentMetadataReader{
		metadata: map[string]interface{}{"alertId": "wms-outbound-api-500", "workflowInstanceId": 902},
		version:  2,
	}
	updater := &flakyIncidentUpdater{reader: reader}
	p.incidentUpd = updater

	result, err := p.Promote(context.Background(), 1, testAlert(), nil)
	require.NoError(t, err)
	assert.True(t, result.Applied)
	require.Len(t, updater.reqs, 2, "版本冲突后必须按最新版本重试回写")
	assert.Equal(t, 1, updater.reqs[0].Version)
	assert.Equal(t, 2, updater.reqs[1].Version, "重试必须使用服务端最新版本")
	assert.Equal(t, 77, updater.reqs[1].Metadata["ticketId"])
	assert.Equal(t, 902, updater.reqs[1].Metadata["workflowInstanceId"], "重试必须基于最新 metadata，不能覆盖并发写入")
	assert.Equal(t, "wms-outbound-api-500", updater.reqs[1].Metadata["alertId"])
	assert.Equal(t, 1, reader.calls)
	assert.Equal(t, 0, dedup.forgotten)
}

// QA-0321 判别用例 2：关联写最终失败必须如实上抛；事件与工单已建成，去重登记不得释放。
func TestPromoteFailsClosedWhenIncidentTicketLinkCannotBeWritten(t *testing.T) {
	p, _, _, _, _, dedup, _ := newHarness()
	p.incidentUpd = &flakyIncidentUpdater{permanentErr: errors.New("incident store unavailable")}

	result, err := p.Promote(context.Background(), 1, testAlert(), nil)
	require.Error(t, err, "关联写失败必须上抛，不能 API 200 但事件永远无法确认业务恢复")
	assert.Equal(t, 41, result.IncidentID)
	assert.Equal(t, 77, result.TicketID)
	assert.Equal(t, 0, dedup.forgotten, "业务单据已落地，去重登记不得释放（重投判重复）")
	assert.Equal(t, 0, dedup.marked, "关联未建成时不得记为处理完成")
}

func TestPromoteCILookupErrorDoesNotBlock(t *testing.T) {
	p, incidents, _, _, cis, _, lookup := newHarness()
	lookup.err = errors.New("cmdb unavailable")

	result, err := p.Promote(context.Background(), 1, testAlert(), nil)
	require.NoError(t, err)
	assert.True(t, result.Applied)
	assert.Empty(t, incidents.req.ConfigurationItemIDs)
	assert.Equal(t, 0, cis.calls)
}
