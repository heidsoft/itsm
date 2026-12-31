package service_request

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common/tenantctx"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/ent/servicerequest"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
	"itsm-backend/internal/commandbus"
)

func srOutboxSetup(t *testing.T) (*EntRepository, *ent.Client, int) {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "sr_outbox_test.db") + "?_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("SROutboxTenant").
		SetCode(fmt.Sprintf("SROB-%d", time.Now().UnixNano())).
		SetDomain("sr-outbox.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	_, err = client.User.Create().
		SetUsername("sr-outbox-user").
		SetEmail(fmt.Sprintf("sr-outbox-%d@example.com", time.Now().UnixNano())).
		SetName("Outbox User").
		SetPasswordHash("hash").
		SetRole("manager").
		SetDepartment("IT").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	repo := NewEntRepository(client)
	return repo, client, tenant.ID
}

func TestCreateWithWorkflowCommand_EnqueuesOutbox(t *testing.T) {
	repo, client, tenantID := srOutboxSetup(t)
	ctx := context.Background()

	expireAt := time.Now().Add(72 * time.Hour)
	req := &ServiceRequest{
		TenantID:           tenantID,
		CatalogID:          1,
		RequesterID:        1,
		Status:             SRStatusSubmitted,
		Title:              "Outbox Test Request",
		Reason:             "testing outbox enqueue",
		DataClassification: "internal",
		ComplianceAck:      true,
		ExpireAt:           &expireAt,
		CurrentLevel:       1,
		TotalLevels:        3,
	}
	approvals := []*ServiceRequestApproval{
		{TenantID: tenantID, Level: 1, Step: ApprovalStepManager, Status: ApprovalStatusPending, TimeoutHours: 24},
	}

	created, err := repo.CreateWithWorkflowCommand(ctx, req, approvals)
	require.NoError(t, err)
	require.NotNil(t, created)
	require.Greater(t, created.ID, 0)

	cmds, err := client.OperationalCommand.Query().
		Where(
			operationalcommand.AggregateTypeEQ("service_request"),
			operationalcommand.AggregateIDEQ(created.ID),
		).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, cmds, 1, "expected exactly one outbox command for service_request")

	cmd := cmds[0]
	require.Equal(t, commandbus.CommandStartBPMN, cmd.CommandType)
	require.Equal(t, fmt.Sprintf("service_request:%d:workflow:start", created.ID), cmd.IdempotencyKey)
	require.Equal(t, tenantID, cmd.TenantID)

	srCount, err := client.ServiceRequest.Query().
		Where(servicerequest.IDEQ(created.ID)).
		Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, srCount)
}

func TestCreateWithWorkflowCommand_MultipleCreatesProduceDistinctCommands(t *testing.T) {
	repo, client, tenantID := srOutboxSetup(t)
	ctx := context.Background()

	expireAt := time.Now().Add(72 * time.Hour)
	approvals := []*ServiceRequestApproval{
		{TenantID: tenantID, Level: 1, Step: ApprovalStepManager, Status: ApprovalStatusPending, TimeoutHours: 24},
	}

	req1 := &ServiceRequest{
		TenantID: tenantID, CatalogID: 1, RequesterID: 1,
		Status: SRStatusSubmitted, Title: "First Request",
		DataClassification: "internal", ComplianceAck: true,
		ExpireAt: &expireAt, CurrentLevel: 1, TotalLevels: 3,
	}
	first, err := repo.CreateWithWorkflowCommand(ctx, req1, approvals)
	require.NoError(t, err)

	req2 := &ServiceRequest{
		TenantID: tenantID, CatalogID: 2, RequesterID: 1,
		Status: SRStatusSubmitted, Title: "Second Request",
		DataClassification: "internal", ComplianceAck: true,
		ExpireAt: &expireAt, CurrentLevel: 1, TotalLevels: 3,
	}
	second, err := repo.CreateWithWorkflowCommand(ctx, req2, approvals)
	require.NoError(t, err)

	cmds, err := client.OperationalCommand.Query().
		Where(operationalcommand.AggregateTypeEQ("service_request")).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, cmds, 2, "each create should produce its own outbox command")

	require.Equal(t,
		fmt.Sprintf("service_request:%d:workflow:start", first.ID),
		cmds[0].IdempotencyKey)
	require.Equal(t,
		fmt.Sprintf("service_request:%d:workflow:start", second.ID),
		cmds[1].IdempotencyKey)
	require.NotEqual(t, cmds[0].IdempotencyKey, cmds[1].IdempotencyKey,
		"idempotency keys must be distinct per aggregate")
}

func TestService_EnableWorkflowOutbox_UsesOutboxPath(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "sr_svc_outbox_test.db") + "?_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	logger := zaptest.NewLogger(t).Sugar()
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("SvcOutboxTenant").
		SetCode(fmt.Sprintf("SVC-OB-%d", time.Now().UnixNano())).
		SetDomain("svc-outbox.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	user, err := client.User.Create().
		SetUsername("svc-outbox-user").
		SetEmail(fmt.Sprintf("svc-outbox-%d@example.com", time.Now().UnixNano())).
		SetName("Svc Outbox User").
		SetPasswordHash("hash").
		SetRole("manager").
		SetDepartment("IT").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// 提交人不能同时是唯一可审批人：创建阶段要求每一级都有另一名审批角色用户。
	srSeedApprover(t, ctx, client, tenant.ID, "IT")

	scRepo := service_catalog.NewEntRepository(client)
	scSvc := service_catalog.NewService(scRepo, logger)
	cat, err := scSvc.Create(ctx, &service_catalog.ServiceCatalog{
		Name: "OutboxCatalog", Category: "software", Description: "for outbox test",
		DeliveryTime: 0, TenantID: tenant.ID, Status: "enabled", RequiresApproval: true,
	})
	require.NoError(t, err)

	repo := NewEntRepository(client)
	cmdbRepo := cmdb.NewEntRepository(client)
	svc := newTestService(repo, scRepo, cmdbRepo, client, logger, nil)
	svc.EnableWorkflowOutbox()

	expireAt := time.Now().Add(72 * time.Hour)
	created, err := svc.Create(ctx, tenant.ID, user.ID, cat.ID, &ServiceRequest{
		Title:              "Service Outbox Test",
		Reason:             "testing service-level outbox",
		DataClassification: "internal",
		ComplianceAck:      true,
		NeedsPublicIP:      false,
		ExpireAt:           &expireAt,
	})
	require.NoError(t, err)
	require.NotNil(t, created)

	cmds, err := client.OperationalCommand.Query().
		Where(operationalcommand.AggregateTypeEQ("service_request")).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, cmds, 1, "service-level outbox should enqueue exactly one command")
	require.Equal(t, commandbus.CommandStartBPMN, cmds[0].CommandType)
}

// ---------------------------------------------------------------------------
// V17.2 P1-A：履约异常恢复——交付后副作用失败必须有持久化恢复记录
//
// OnProvisioningFinished 的 SLA 写入与流程作业推进此前失败只 Warnw，
// 业务已 delivered 却永久停留在流程/SLA 不一致状态，无持久化待办、无
// 运营恢复入口。复用既有 Command Bus outbox（持久化状态、幂等键、重试、
// dead_letter + handlers/operations 重放入口），禁止重复造可靠性框架。
// ---------------------------------------------------------------------------

// failingWorkBridge 模拟交付后推进流程作业任务失败（BPMN 基础设施异常）。
type failingWorkBridge struct{ err error }

func (f *failingWorkBridge) CompleteBusinessWorkTasks(ctx context.Context, tenantID, actorUserID int, businessType string, businessID int, variables map[string]interface{}, maxSteps int) (int, error) {
	return 0, f.err
}

func (f *failingWorkBridge) CompleteBusinessApprovalTaskWithClient(ctx context.Context, txc *ent.Client, tenantID, actorUserID int, businessType string, businessID int, action, comment string) (bool, error) {
	return false, nil
}

func (f *failingWorkBridge) CheckActionableApprovalTask(ctx context.Context, tenantID int, businessType string, businessID int) (bool, error) {
	return false, nil
}

func (f *failingWorkBridge) TerminateBusinessWorkflow(ctx context.Context, tenantID, actorUserID int, businessType string, businessID int, reason string) error {
	return nil
}

// TestOnProvisioningFinished_EnqueuesFinalizeCommandOnFailure 验证：交付成功
// 但后续流程推进失败时，必须入队一条幂等的持久化补偿命令，供 worker 自动
// 重试与运营 dead_letter 重放；修复前不入队，业务永久不一致。
func TestOnProvisioningFinished_EnqueuesFinalizeCommandOnFailure(t *testing.T) {
	repo, client, tenantID := srOutboxSetup(t)
	svc := NewService(repo, service_catalog.NewEntRepository(client), cmdb.NewEntRepository(client),
		client, zaptest.NewLogger(t).Sugar(), nil,
		WithApprovalBridge(&failingWorkBridge{err: errors.New("bpmn work task advance unavailable")}))
	ctx := tenantctx.WithTenantID(context.Background(), tenantID)

	svc.OnProvisioningFinished(ctx, tenantID, 42, 7, true, "delivered")

	cmds, err := client.OperationalCommand.Query().
		Where(operationalcommand.TenantIDEQ(tenantID)).All(ctx)
	require.NoError(t, err)
	require.Len(t, cmds, 1, "交付后副作用失败必须入队持久化补偿命令")
	require.Equal(t, "service_request.delivery.finalize", cmds[0].CommandType)
	require.Equal(t, "service_request", cmds[0].AggregateType)
	require.Equal(t, 42, cmds[0].AggregateID)
	require.Equal(t, "sr-delivery-finalize:42", cmds[0].IdempotencyKey)
	require.Equal(t, commandbus.StatusPending, cmds[0].Status)
}

// countingWorkBridge 记录流程作业推进次数，用于验证补偿执行与幂等收敛。
type countingWorkBridge struct {
	err   error
	calls int
}

func (f *countingWorkBridge) CompleteBusinessWorkTasks(ctx context.Context, tenantID, actorUserID int, businessType string, businessID int, variables map[string]interface{}, maxSteps int) (int, error) {
	f.calls++
	if f.err != nil {
		return 0, f.err
	}
	return 1, nil
}

func (f *countingWorkBridge) CompleteBusinessApprovalTaskWithClient(ctx context.Context, txc *ent.Client, tenantID, actorUserID int, businessType string, businessID int, action, comment string) (bool, error) {
	return false, nil
}

func (f *countingWorkBridge) CheckActionableApprovalTask(ctx context.Context, tenantID int, businessType string, businessID int) (bool, error) {
	return false, nil
}

func (f *countingWorkBridge) TerminateBusinessWorkflow(ctx context.Context, tenantID, actorUserID int, businessType string, businessID int, reason string) error {
	return nil
}

// TestDeliveryFinalizeCommand_WorkerRecoversAndIsIdempotent 用真实 Command Bus
// Worker 执行补偿命令，验证「交付成功→副作用失败→入队→worker 恢复→命令成功→
// 重复回调不再入队」的完整闭环，避免只测入队不复原的假绿。
func TestDeliveryFinalizeCommand_WorkerRecoversAndIsIdempotent(t *testing.T) {
	repo, client, tenantID := srOutboxSetup(t)
	bridge := &countingWorkBridge{err: errors.New("bpmn temporarily unavailable")}
	svc := NewService(repo, service_catalog.NewEntRepository(client), cmdb.NewEntRepository(client),
		client, zaptest.NewLogger(t).Sugar(), nil, WithApprovalBridge(bridge))
	ctx := tenantctx.WithTenantID(context.Background(), tenantID)

	// 1. 交付成功但流程推进失败 → 入队一条 pending 补偿命令。
	svc.OnProvisioningFinished(ctx, tenantID, 77, 9, true, "delivered")
	cmds, err := client.OperationalCommand.Query().Where(
		operationalcommand.TenantIDEQ(tenantID),
		operationalcommand.CommandTypeEQ(commandbus.CommandFinalizeServiceRequestDelivery),
	).All(ctx)
	require.NoError(t, err)
	require.Len(t, cmds, 1)
	require.Equal(t, commandbus.StatusPending, cmds[0].Status)
	require.Equal(t, 1, bridge.calls)

	// 2. 基础设施恢复后由真实 worker 执行该命令（与 bootstrap 同一注册契约）。
	bridge.err = nil
	registry := commandbus.NewRegistry()
	require.NoError(t, registry.Register(commandbus.CommandFinalizeServiceRequestDelivery, svc.HandleFinalizeDeliveryFollowups))
	worker := commandbus.NewWorker(client, registry, zaptest.NewLogger(t).Sugar(), "test-worker")
	processed, err := worker.RunOnce(ctx)
	require.NoError(t, err)
	require.True(t, processed)
	require.Equal(t, 2, bridge.calls, "worker 必须实际执行收口副作用，而非仅标记命令成功")

	recovered, err := client.OperationalCommand.Get(ctx, cmds[0].ID)
	require.NoError(t, err)
	require.Equal(t, commandbus.StatusSucceeded, recovered.Status)

	// 3. 重复交付回调：副作用成功且幂等键命中，不得新增补偿命令。
	svc.OnProvisioningFinished(ctx, tenantID, 77, 9, true, "delivered")
	cmds, err = client.OperationalCommand.Query().Where(
		operationalcommand.TenantIDEQ(tenantID),
		operationalcommand.CommandTypeEQ(commandbus.CommandFinalizeServiceRequestDelivery),
	).All(ctx)
	require.NoError(t, err)
	require.Len(t, cmds, 1, "重复回调不得产生重复补偿命令")

	// 4. 成功路径本身不产生补偿噪声。
	svc.OnProvisioningFinished(ctx, tenantID, 88, 9, true, "delivered")
	cmds, err = client.OperationalCommand.Query().Where(
		operationalcommand.TenantIDEQ(tenantID),
		operationalcommand.AggregateIDEQ(88),
	).All(ctx)
	require.NoError(t, err)
	require.Empty(t, cmds, "收口成功时不应入队补偿命令")
}

// TestPostgresDeliveryFinalizeCommand_WorkerRecovers 在真实 PostgreSQL 上验证
// 交付后收口补偿闭环（V17.2 §10）。复用 CI 既有 ITSM_SR_IDEM_DSN 约定；
// 未设 DSN 时 t.Skip（配合零 SKIP 哨兵口径，不静默假绿）。
func TestPostgresDeliveryFinalizeCommand_WorkerRecovers(t *testing.T) {
	client := openIdemPG(t)
	ctx := context.Background()
	require.NoError(t, client.Schema.Create(ctx))

	// 共享测试库：租户 code / domain 带 UnixNano 后缀规避唯一约束冲突。
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	tenant, err := client.Tenant.Create().SetName("PGFinalize" + suffix).
		SetCode("pgfinalize" + suffix).SetDomain("pgfinalize" + suffix + ".test").
		SetStatus("active").Save(ctx)
	require.NoError(t, err)

	repo := NewEntRepository(client)
	bridge := &countingWorkBridge{err: errors.New("bpmn temporarily unavailable")}
	svc := NewService(repo, service_catalog.NewEntRepository(client), cmdb.NewEntRepository(client),
		client, zaptest.NewLogger(t).Sugar(), nil, WithApprovalBridge(bridge))
	tctx := tenantctx.WithTenantID(ctx, tenant.ID)

	svc.OnProvisioningFinished(tctx, tenant.ID, 77, 9, true, "delivered")
	cmds, err := client.OperationalCommand.Query().Where(
		operationalcommand.TenantIDEQ(tenant.ID),
		operationalcommand.CommandTypeEQ(commandbus.CommandFinalizeServiceRequestDelivery),
	).All(tctx)
	require.NoError(t, err)
	require.Len(t, cmds, 1, "真实 PG 上交付后副作用失败必须入队持久化补偿命令")

	bridge.err = nil
	registry := commandbus.NewRegistry()
	require.NoError(t, registry.Register(commandbus.CommandFinalizeServiceRequestDelivery, svc.HandleFinalizeDeliveryFollowups))
	worker := commandbus.NewWorker(client, registry, zaptest.NewLogger(t).Sugar(), "pg-test-worker")
	processed, err := worker.RunOnce(tctx)
	require.NoError(t, err)
	require.True(t, processed)
	require.Equal(t, 2, bridge.calls, "真实 PG 上 worker 必须实际执行收口副作用")

	recovered, err := client.OperationalCommand.Get(tctx, cmds[0].ID)
	require.NoError(t, err)
	require.Equal(t, commandbus.StatusSucceeded, recovered.Status)
}

// manualDeliveryFinalizeFixture 建一个人工履约目录（custom）下已受理的 SR 与履约操作人。
func manualDeliveryFinalizeFixture(t *testing.T) (*ent.Client, int, int, int) {
	t.Helper()
	repo, client, tenantID := srOutboxSetup(t)
	ctx := context.Background()

	operator, err := client.User.Create().
		SetUsername("md-finalize-agent").
		SetEmail(fmt.Sprintf("md-finalize-%d@example.com", time.Now().UnixNano())).
		SetName("Manual Delivery Agent").
		SetPasswordHash("hash").
		SetRole(RoleAgent).
		SetDepartment("IT").
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	catalog, err := client.ServiceCatalog.Create().
		SetTenantID(tenantID).
		SetName("人工履约-补偿收口").
		SetServiceType("custom").
		SetDeliveryTime(1).
		SetApprovalLevel(1).
		SetPrice(0).
		SetUnit("次").
		SetStatus("enabled").
		Save(ctx)
	require.NoError(t, err)

	created, err := client.ServiceRequest.Create().
		SetTenantID(tenantID).
		SetCatalogID(catalog.ID).
		SetRequesterID(operator.ID).
		SetTitle("手工交付补偿收口测试").
		SetStatus(SRStatusProvisioning).
		Save(ctx)
	require.NoError(t, err)
	_ = repo
	return client, tenantID, created.ID, operator.ID
}

// TestManualDeliveryFinalizeEnqueuesCompensationAndRecovers 验证手工交付
// （provisioning → delivered）与自动交付走同一幂等收口路径：交付事务提交后，
// 若流程推进失败，业务已 delivered 不回滚，但必须入队持久化补偿命令，
// 由真实 Command Bus Worker 在基础设施恢复后完成流程作业任务收敛。
func TestManualDeliveryFinalizeEnqueuesCompensationAndRecovers(t *testing.T) {
	client, tenantID, requestID, actorID := manualDeliveryFinalizeFixture(t)
	bridge := &countingWorkBridge{err: errors.New("bpmn work task advance unavailable")}
	repo := NewEntRepository(client)
	svc := NewService(repo, service_catalog.NewEntRepository(client), cmdb.NewEntRepository(client),
		client, zaptest.NewLogger(t).Sugar(), nil, WithApprovalBridge(bridge))
	ctx := tenantctx.WithTenantID(context.Background(), tenantID)

	require.NoError(t, svc.UpdateStatus(ctx, requestID, tenantID, actorID, RoleAgent, SRStatusDelivered),
		"交付结论已提交，不得因收口副作用失败而回退给用户")

	sr, err := client.ServiceRequest.Get(ctx, requestID)
	require.NoError(t, err)
	require.Equal(t, SRStatusDelivered, sr.Status, "交付业务状态必须保持 delivered")

	cmds, err := client.OperationalCommand.Query().Where(
		operationalcommand.TenantIDEQ(tenantID),
		operationalcommand.CommandTypeEQ(commandbus.CommandFinalizeServiceRequestDelivery),
		operationalcommand.AggregateTypeEQ("service_request"),
		operationalcommand.AggregateIDEQ(requestID),
	).All(ctx)
	require.NoError(t, err)
	require.Len(t, cmds, 1, "手工交付收口失败必须入队持久化补偿命令，禁止静默丢失流程/SLA 收口")
	require.Equal(t, fmt.Sprintf("sr-delivery-finalize:%d", requestID), cmds[0].IdempotencyKey)
	require.Equal(t, commandbus.StatusPending, cmds[0].Status)
	require.Equal(t, 1, bridge.calls)

	// 基础设施恢复：真实 worker 消费补偿命令，流程作业任务被实际推进。
	bridge.err = nil
	registry := commandbus.NewRegistry()
	require.NoError(t, registry.Register(commandbus.CommandFinalizeServiceRequestDelivery, svc.HandleFinalizeDeliveryFollowups))
	worker := commandbus.NewWorker(client, registry, zaptest.NewLogger(t).Sugar(), "manual-delivery-worker")
	processed, err := worker.RunOnce(ctx)
	require.NoError(t, err)
	require.True(t, processed)
	require.Equal(t, 2, bridge.calls, "worker 必须实际执行收口副作用，而非仅把命令标记成功")

	recovered, err := client.OperationalCommand.Get(ctx, cmds[0].ID)
	require.NoError(t, err)
	require.Equal(t, commandbus.StatusSucceeded, recovered.Status)
}

// TestManualDeliveryFinalizeSuccessNoCompensation 是正控制：收口成功时不得制造补偿噪声。
func TestManualDeliveryFinalizeSuccessNoCompensation(t *testing.T) {
	client, tenantID, requestID, actorID := manualDeliveryFinalizeFixture(t)
	bridge := &countingWorkBridge{}
	repo := NewEntRepository(client)
	svc := NewService(repo, service_catalog.NewEntRepository(client), cmdb.NewEntRepository(client),
		client, zaptest.NewLogger(t).Sugar(), nil, WithApprovalBridge(bridge))
	ctx := tenantctx.WithTenantID(context.Background(), tenantID)

	require.NoError(t, svc.UpdateStatus(ctx, requestID, tenantID, actorID, RoleAgent, SRStatusDelivered))
	require.Equal(t, 1, bridge.calls)
	cmds, err := client.OperationalCommand.Query().Where(
		operationalcommand.TenantIDEQ(tenantID),
		operationalcommand.CommandTypeEQ(commandbus.CommandFinalizeServiceRequestDelivery),
	).All(ctx)
	require.NoError(t, err)
	require.Empty(t, cmds, "收口成功时不应产生补偿命令")
}
