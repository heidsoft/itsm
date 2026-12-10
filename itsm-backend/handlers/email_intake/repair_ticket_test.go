package email_intake

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/internal/commandbus"
	repositoryTicket "itsm-backend/repository/ticket"
)

var repairTestDSNSeq atomic.Int64

func repairTestClient(t *testing.T) *ent.Client {
	t.Helper()
	dsn := fmt.Sprintf("file:email-repair-%d-%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano(), repairTestDSNSeq.Add(1))
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

type recordingRepairTickets struct {
	calls []*dto.CreateTicketRequest
	err   error
}

func (r *recordingRepairTickets) CreateTicket(_ context.Context, req *dto.CreateTicketRequest, _ int) (*repositoryTicket.Ticket, error) {
	if r.err != nil {
		return nil, r.err
	}
	r.calls = append(r.calls, req)
	return &repositoryTicket.Ticket{ID: len(r.calls), TicketNumber: fmt.Sprintf("REP-%04d", len(r.calls))}, nil
}

func repairCustomerName(tenantID int) string   { return fmt.Sprintf("客户%d", tenantID) }
func repairContractNumber(tenantID int) string { return fmt.Sprintf("SUP-REPAIR-%d", tenantID) }

func repairFixture(t *testing.T, contractStatus string, startAt, endAt *time.Time) (*ent.Client, int, int, int) {
	t.Helper()
	client := repairTestClient(t)
	ctx := context.Background()
	tenant := client.Tenant.Create().SetName(fmt.Sprintf("tenant-%d", repairTestDSNSeq.Load())).SetCode(fmt.Sprintf("repair-%d", repairTestDSNSeq.Load())).SaveX(ctx)
	tenantID := tenant.ID
	reporter := client.User.Create().SetTenantID(tenantID).SetUsername(fmt.Sprintf("reporter-%d", tenantID)).
		SetEmail(fmt.Sprintf("reporter-%d@example.com", tenantID)).SetPasswordHash("x").SetName("自动化").SetActive(true).SaveX(ctx)
	customer := client.ServiceCustomer.Create().SetTenantID(tenantID).SetName(fmt.Sprintf("客户%d", tenantID)).
		SetNormalizedName(fmt.Sprintf("客户%d", tenantID)).SaveX(ctx)
	contract := client.SupportContract.Create().SetTenantID(tenantID).SetCustomerID(customer.ID).
		SetContractNumber(repairContractNumber(tenantID)).SetNormalizedContractNumber(NormalizeContractNumber(repairContractNumber(tenantID))).
		SetStatus(contractStatus).SetNillableStartAt(startAt).SetNillableEndAt(endAt).SaveX(ctx)
	return client, tenantID, reporter.ID, contract.ID
}

func repairEmail(uid uint64) ReceivedEmail {
	return ReceivedEmail{
		SenderAuthenticated: true, Provider: "imap", MailboxInstanceKey: "repair-box",
		UIDValidity: 1, UID: uid, ExternalMessageID: fmt.Sprintf("<repair-%d@example.com>", uid),
		FromAddress: "customer@example.com", ToAddresses: []string{"service@example.com"},
		Subject: "设备报修", PlainText: "设备无法启动，请安排工程师上门", RawMIME: []byte("raw-repair"),
	}
}

func repairLLM(tenantID int) *fakeEmailLLM {
	return &fakeEmailLLM{output: fmt.Sprintf(`{"intent":"repair_request","sourceOrganizationName":"","customerName":%q,"branchName":"","reportedContractNumber":%q,"title":"设备无法启动报修","description":"设备无法启动，请安排工程师上门","occurredAt":"","impact":"high","urgency":"high","missingFields":[],"confidence":0.95}`, repairCustomerName(tenantID), repairContractNumber(tenantID))}
}

func TestValidateRepairContract(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	past := now.Add(-48 * time.Hour)
	future := now.Add(48 * time.Hour)

	t.Run("active within period", func(t *testing.T) {
		client, tenantID, _, contractID := repairFixture(t, "active", &past, &future)
		require.NoError(t, validateRepairContract(ctx, client, tenantID, contractID, 1, 0, now, false))
	})
	t.Run("expired", func(t *testing.T) {
		client, tenantID, _, contractID := repairFixture(t, "active", &past, &past)
		err := validateRepairContract(ctx, client, tenantID, contractID, 1, 0, now, false)
		require.ErrorIs(t, err, errRepairContractInvalid)
		require.Contains(t, err.Error(), "expired")
	})
	t.Run("not started", func(t *testing.T) {
		client, tenantID, _, contractID := repairFixture(t, "active", &future, nil)
		err := validateRepairContract(ctx, client, tenantID, contractID, 1, 0, now, false)
		require.ErrorIs(t, err, errRepairContractInvalid)
		require.Contains(t, err.Error(), "not started")
	})
	t.Run("inactive", func(t *testing.T) {
		client, tenantID, _, contractID := repairFixture(t, "terminated", nil, nil)
		err := validateRepairContract(ctx, client, tenantID, contractID, 1, 0, now, false)
		require.ErrorIs(t, err, errRepairContractInvalid)
		require.Contains(t, err.Error(), "not active")
	})
	t.Run("cross tenant rejected", func(t *testing.T) {
		client, tenantID, _, contractID := repairFixture(t, "active", nil, nil)
		err := validateRepairContract(ctx, client, tenantID+99, contractID, 1, 0, now, false)
		require.ErrorIs(t, err, errRepairContractInvalid)
		require.Contains(t, err.Error(), "not found in tenant")
	})
	t.Run("override skips period but keeps tenant and ownership", func(t *testing.T) {
		client, tenantID, _, contractID := repairFixture(t, "terminated", &past, &past)
		require.NoError(t, validateRepairContract(ctx, client, tenantID, contractID, 1, 0, now, true))
		err := validateRepairContract(ctx, client, tenantID+1, contractID, 1, 0, now, true)
		require.ErrorIs(t, err, errRepairContractInvalid)
	})
}

func TestOrchestratorRepairCreatesTicketNotIncident(t *testing.T) {
	ctx := context.Background()
	client, tenantID, reporterID, _ := repairFixture(t, "active", nil, nil)
	tickets := &recordingRepairTickets{}
	orchestrator := NewEmailIntakeOrchestrator(client, NewEmailIntakeExtractor(repairLLM(tenantID), "test"), nil, OrchestratorConfig{
		Mode: ModeAutoCreate, AutomationReporterUserID: reporterID,
	})
	orchestrator.SetRepairTicketCreator(tickets)

	conversation, err := orchestrator.Ingest(ctx, tenantID, repairEmail(101))
	require.NoError(t, err)
	require.Equal(t, StatusRepairTicketCreated, conversation.Status)
	require.Len(t, tickets.calls, 1)
	require.Equal(t, repairTicketType, tickets.calls[0].Type)
	require.Equal(t, reporterID, tickets.calls[0].RequesterID)
	require.Equal(t, "high", tickets.calls[0].Priority)
	require.Equal(t, IntentRepairRequest, tickets.calls[0].FormFields["intake_kind"])
	require.Equal(t, 0, client.Incident.Query().Where(incident.TenantIDEQ(tenantID)).CountX(ctx))
	require.Equal(t, 1, client.OperationalCommand.Query().Where(operationalcommand.CommandTypeEQ(commandbus.CommandSendIntakeEmail)).CountX(ctx))

	// 幂等重投：同一会话不再建第二张维修工单。
	duplicate, err := orchestrator.Ingest(ctx, tenantID, repairEmail(101))
	require.NoError(t, err)
	require.Equal(t, conversation.ID, duplicate.ID)
	require.Len(t, tickets.calls, 1)
}

func TestOrchestratorRepairFailsClosedWithoutCreator(t *testing.T) {
	ctx := context.Background()
	client, tenantID, reporterID, _ := repairFixture(t, "active", nil, nil)
	orchestrator := NewEmailIntakeOrchestrator(client, NewEmailIntakeExtractor(repairLLM(tenantID), "test"), nil, OrchestratorConfig{
		Mode: ModeAutoCreate, AutomationReporterUserID: reporterID,
	})
	_, err := orchestrator.Ingest(ctx, tenantID, repairEmail(102))
	require.Error(t, err)
	require.Contains(t, err.Error(), "repair ticket creator is not configured")
}

func TestOrchestratorRepairRejectsExpiredContractAndAllowsAuditedOverride(t *testing.T) {
	ctx := context.Background()
	client, tenantID, reporterID, _ := repairFixture(t, "active", nil, nil)
	contract := client.SupportContract.Query().OnlyX(ctx)
	past := time.Now().Add(-time.Hour)
	client.SupportContract.UpdateOneID(contract.ID).SetEndAt(past).ExecX(ctx)

	tickets := &recordingRepairTickets{}
	orchestrator := NewEmailIntakeOrchestrator(client, NewEmailIntakeExtractor(repairLLM(tenantID), "test"), nil, OrchestratorConfig{
		Mode: ModeManualConfirm, AutomationReporterUserID: reporterID,
	})
	orchestrator.SetRepairTicketCreator(tickets)
	conversation, err := orchestrator.Ingest(ctx, tenantID, repairEmail(103))
	require.NoError(t, err)
	require.Equal(t, ResolutionRejected, conversation.Status)

	_, err = orchestrator.Confirm(ctx, tenantID, conversation.ID, conversation.Version)
	require.ErrorIs(t, err, errRepairContractInvalid)
	require.Empty(t, tickets.calls)

	overrideReason := "渠道经理确认客户已续签，合同记录待同步"
	updated, err := orchestrator.Override(ctx, tenantID, conversation.ID, conversation.Version, reporterID, overrideReason)
	require.NoError(t, err)
	require.Equal(t, StatusRepairTicketCreated, updated.Status)
	require.Len(t, tickets.calls, 1)
	require.Equal(t, reporterID, tickets.calls[0].FormFields["contract_override_by"])
	require.Equal(t, overrideReason, tickets.calls[0].FormFields["contract_override_reason"])
}

func TestRepairTicketCreateFailureKeepsConversationConfirmable(t *testing.T) {
	ctx := context.Background()
	client, tenantID, reporterID, _ := repairFixture(t, "active", nil, nil)
	tickets := &recordingRepairTickets{err: errors.New("ticket backend unavailable")}
	orchestrator := NewEmailIntakeOrchestrator(client, NewEmailIntakeExtractor(repairLLM(tenantID), "test"), nil, OrchestratorConfig{
		Mode: ModeManualConfirm, AutomationReporterUserID: reporterID,
	})
	orchestrator.SetRepairTicketCreator(tickets)
	conversation, err := orchestrator.Ingest(ctx, tenantID, repairEmail(104))
	require.NoError(t, err)
	require.Equal(t, ResolutionVerified, conversation.Status)

	_, err = orchestrator.Confirm(ctx, tenantID, conversation.ID, conversation.Version)
	require.Error(t, err)
	require.Equal(t, ResolutionVerified, client.EmailConversation.GetX(ctx, conversation.ID).Status)

	tickets.err = nil
	updated, err := orchestrator.Confirm(ctx, tenantID, conversation.ID, conversation.Version)
	require.NoError(t, err)
	require.Equal(t, StatusRepairTicketCreated, updated.Status)
	require.Len(t, tickets.calls, 1)
}
