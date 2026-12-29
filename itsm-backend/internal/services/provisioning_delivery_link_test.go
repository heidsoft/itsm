package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"itsm-backend/domain/provisioning"
	domainSR "itsm-backend/domain/servicerequest"
	"itsm-backend/ent"
	"itsm-backend/ent/auditlog"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/user"
	"itsm-backend/infrastructure/cloud"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "github.com/lib/pq"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

type recordingDeliveryListener struct {
	started  int
	finished []bool
	details  []string
}

func (r *recordingDeliveryListener) OnProvisioningStarted(_ context.Context, tenantID, serviceRequestID, actorUserID int) {
	r.started++
}

func (r *recordingDeliveryListener) OnProvisioningFinished(_ context.Context, tenantID, serviceRequestID, actorUserID int, delivered bool, detail string) {
	r.finished = append(r.finished, delivered)
	r.details = append(r.details, detail)
}

type recordingCIProjector struct {
	requests []ProvisioningCIProjectionRequest
	result   ProvisioningCIProjectionResult
}

func (r *recordingCIProjector) ProjectProvisionedResource(_ context.Context, req ProvisioningCIProjectionRequest) ProvisioningCIProjectionResult {
	r.requests = append(r.requests, req)
	return r.result
}

func TestCreateTaskFromServiceRequestRejectsUnsupportedResourceType(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, "file:prov-unsupported-resource?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	tenantID, requesterID := seedProvisioningPrerequisites(t, ctx, client)

	catalog, err := client.ServiceCatalog.Create().
		SetTenantID(tenantID).
		SetName("provisioning").
		SetServiceType("vm").
		SetStatus("enabled").
		Save(ctx)
	require.NoError(t, err)

	req, err := client.ServiceRequest.Create().
		SetTenantID(tenantID).
		SetCatalogID(catalog.ID).
		SetRequesterID(requesterID).
		SetTitle("Need OSS").
		SetStatus(domainSR.StatusSecurityApproved).
		SetFormData(map[string]any{"resource_type": "oss"}).
		Save(ctx)
	require.NoError(t, err)

	svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
	_, err = svc.CreateTaskFromServiceRequest(ctx, req.ID, tenantID, requesterID)
	require.Error(t, err)
	require.Contains(t, err.Error(), "暂不支持交付资源类型 oss")

	taskCount, err := client.ProvisioningTask.Query().Count(ctx)
	require.NoError(t, err)
	require.Zero(t, taskCount, "不支持的类型必须在建任务前拒绝")
	reloaded, err := client.ServiceRequest.Get(ctx, req.ID)
	require.NoError(t, err)
	require.Equal(t, domainSR.StatusSecurityApproved, reloaded.Status)
}

func TestCreateTaskFromServiceRequestNotifiesDeliveryStarted(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, "file:prov-start-listener?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	tenantID, requesterID := seedProvisioningPrerequisites(t, ctx, client)

	catalog, err := client.ServiceCatalog.Create().
		SetTenantID(tenantID).
		SetName("provisioning").
		SetServiceType("vm").
		SetStatus("enabled").
		Save(ctx)
	require.NoError(t, err)
	req, err := client.ServiceRequest.Create().
		SetTenantID(tenantID).
		SetCatalogID(catalog.ID).
		SetRequesterID(requesterID).
		SetTitle("Need ECS").
		SetStatus(domainSR.StatusSecurityApproved).
		Save(ctx)
	require.NoError(t, err)

	listener := &recordingDeliveryListener{}
	svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
	svc.SetDeliveryListener(listener)
	_, err = svc.CreateTaskFromServiceRequest(ctx, req.ID, tenantID, requesterID)
	require.NoError(t, err)

	require.Equal(t, 1, listener.started)
	require.Empty(t, listener.finished, "建任务只是开始，不能提前通知完成")
}

func TestExecuteTaskRejectsUnsupportedResourceType(t *testing.T) {
	fixture := newCloudDeliveryFixture(t, []string{"cn-hangzhou"}, false, func(ctx context.Context, client *ent.Client, tenantID int, ref string) {
		seedSingleAliyunAccount(t, client, ctx, tenantID, ref)
	})
	ctx := context.Background()
	_, err := fixture.client.ProvisioningTask.UpdateOneID(fixture.task.ID).SetResourceType("oss").Save(ctx)
	require.NoError(t, err)

	provider := &fakeCloudProvider{requiresAccount: true}
	listener := &recordingDeliveryListener{}
	svc := NewProvisioningService(fixture.client, zaptest.NewLogger(t).Sugar())
	svc.SetProvider(provider)
	svc.SetCloudRuntime(&fakeSecretResolver{values: map[string]string{}})
	svc.SetDeliveryListener(listener)

	_, err = svc.ExecuteTask(ctx, fixture.task.ID, fixture.tenantID, fixture.requester)
	require.ErrorIs(t, err, ErrProvisioningNotExecutable)
	require.Empty(t, provider.calls, "不支持的类型不得发起云 API 调用")
	require.Equal(t, 1, listener.started)
	require.Equal(t, []bool{false}, listener.finished)

	failed, err := fixture.client.ProvisioningTask.Get(ctx, fixture.task.ID)
	require.NoError(t, err)
	require.Equal(t, "failed", failed.Status)
	require.Contains(t, failed.ErrorMessage, "暂不支持交付资源类型 oss")
}

func TestExecuteTaskProjectsCIAndNotifiesDeliveryFinished(t *testing.T) {
	fixture := newCloudDeliveryFixture(t, []string{"cn-hangzhou"}, false, func(ctx context.Context, client *ent.Client, tenantID int, ref string) {
		seedSingleAliyunAccount(t, client, ctx, tenantID, ref)
	})
	ctx := context.Background()

	provider := &fakeCloudProvider{
		requiresAccount: true,
		result: &cloud.ExecuteResult{Resources: map[string]string{
			"instance_id": "i-abc123",
			"account_id":  "1234567890123456",
			"region_id":   "cn-hangzhou",
		}},
	}
	resolver := &fakeSecretResolver{values: map[string]string{
		fixture.accountRef: `{"type":"ak","access_key_id":"ak-test","access_key_secret":"sk-test"}`,
	}}
	listener := &recordingDeliveryListener{}
	projector := &recordingCIProjector{result: ProvisioningCIProjectionResult{
		Status: ProvisioningCIProjectionCreated,
		CIID:   501,
	}}
	svc := NewProvisioningService(fixture.client, zaptest.NewLogger(t).Sugar())
	svc.SetProvider(provider)
	svc.SetCloudRuntime(resolver)
	svc.SetDeliveryListener(listener)
	svc.SetCIProjector(projector)

	executed, err := svc.ExecuteTask(ctx, fixture.task.ID, fixture.tenantID, fixture.requester)
	require.NoError(t, err)
	require.Equal(t, 1, listener.started)
	require.Equal(t, []bool{true}, listener.finished)
	require.Len(t, projector.requests, 1)
	require.Equal(t, fixture.tenantID, projector.requests[0].TenantID)
	require.Equal(t, fixture.request.ID, projector.requests[0].ServiceRequestID)
	require.Equal(t, fixture.task.ID, projector.requests[0].ProvisioningTaskID)
	require.Equal(t, "i-abc123", projector.requests[0].Resources["instance_id"])

	projection, ok := executed.Result["cmdbProjection"].(map[string]any)
	require.True(t, ok, "投影结果必须写回任务结果供运维排查")
	require.Equal(t, ProvisioningCIProjectionCreated, projection["status"])

	reloaded, err := fixture.client.ServiceRequest.Get(ctx, fixture.request.ID)
	require.NoError(t, err)
	require.Equal(t, 501, reloaded.CiID, "首次交付出的 CI 必须挂到服务请求上")

	audits, err := fixture.client.AuditLog.Query().
		Where(auditlog.TenantID(fixture.tenantID), auditlog.ActionEQ("provision.ci.projected")).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, audits, 1)
}

// TestExecuteTaskCIProjectionOutcomeAndServiceRequestLinkAreAtomic 验证交付后的
// SR→CI 关联与 CMDB 投影结果/审计必须同事务原子提交（QA-0481）。
//
// 注入「投影审计写入失败」模拟投影持久化事务在提交前失败：主交付结论已落库，
// 不得回滚交付，但也不允许留下「SR 已挂 CI、任务结果与审计却缺失」的半提交。
func TestExecuteTaskCIProjectionOutcomeAndServiceRequestLinkAreAtomic(t *testing.T) {
	runCIProjectionAtomicityCase(t, func(t *testing.T, dsn string) *ent.Client {
		t.Helper()
		client := enttest.Open(t, dialect.SQLite, dsn)
		t.Cleanup(func() { client.Close() })
		return client
	})
}

// TestPostgresExecuteTaskCIProjectionOutcomeAndServiceRequestLinkAreAtomic 在真实
// PostgreSQL 上验证同一事务原子性（V17.2 §10）。未设 ITSM_PROV_CI_LINK_DSN 时 t.Skip
// （配合零 SKIP 哨兵，不静默假绿）。
func TestPostgresExecuteTaskCIProjectionOutcomeAndServiceRequestLinkAreAtomic(t *testing.T) {
	dsn := os.Getenv("ITSM_PROV_CI_LINK_DSN")
	if dsn == "" {
		t.Skip("ITSM_PROV_CI_LINK_DSN not set, skipping real-PostgreSQL projection atomicity test")
	}
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	dbName := strings.TrimPrefix(parsed.Path, "/")
	require.True(t, strings.HasPrefix(dbName, "itsm_init_test_"),
		"refuse to run real-PostgreSQL test against non-isolated database %q", dbName)
	runCIProjectionAtomicityCase(t, func(t *testing.T, _ string) *ent.Client {
		t.Helper()
		db, err := sql.Open("postgres", dsn)
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		client := ent.NewClient(ent.Driver(entsql.OpenDB("postgres", db)))
		t.Cleanup(func() { _ = client.Close() })
		require.NoError(t, client.Schema.Create(context.Background()))
		return client
	})
}

func runCIProjectionAtomicityCase(t *testing.T, openClient func(*testing.T, string) *ent.Client) {
	t.Helper()
	dsn := "file:prov-ci-atomic-" + strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()) + "?mode=memory&cache=shared&_fk=1"
	client := openClient(t, dsn)
	ctx := context.Background()

	// 投影审计写入点注入可编译失败，精确命中投影持久化事务的提交前路径。
	client.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if create, ok := m.(*ent.AuditLogMutation); ok {
				if action, exists := create.Action(); exists && action == "provision.ci.projected" {
					return nil, errors.New("injected projection audit failure")
				}
			}
			return next.Mutate(ctx, m)
		})
	})

	// 真实 PG 是共享测试库：租户 code / 用户名 / 云账号 ID 带 UnixNano 后缀，
	// 规避 tenants_code_key / users_username_key 唯一约束冲突（同库连跑三轮）。
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	tenant, err := client.Tenant.Create().
		SetName("prov-ci-atomic-" + suffix).
		SetCode("prov-ci-atomic-" + suffix).
		Save(ctx)
	require.NoError(t, err)
	tenantID := tenant.ID
	requester, err := client.User.Create().
		SetTenantID(tenantID).
		SetUsername("requester-" + suffix).
		SetEmail("requester-" + suffix + "@example.com").
		SetName("requester").
		SetPasswordHash("x").
		SetActive(true).
		SetRole(user.RoleAdmin).
		Save(ctx)
	require.NoError(t, err)
	requesterID := requester.ID
	ref := fmt.Sprintf("secret://tenant-%d/aliyun-prod-%s", tenantID, suffix)
	_, err = client.CloudAccount.Create().
		SetTenantID(tenantID).
		SetProvider("aliyun").
		SetAccountID("1234567890123456" + suffix).
		SetAccountName("prod-hangzhou-" + suffix).
		SetCredentialRef(ref).
		SetRegionWhitelist([]string{"cn-hangzhou"}).
		SetIsActive(true).
		Save(ctx)
	require.NoError(t, err)
	catalog, err := client.ServiceCatalog.Create().
		SetTenantID(tenantID).
		SetName("ecs-delivery").
		SetServiceType("vm").
		SetStatus("enabled").
		SetAvailableRegions([]string{"cn-hangzhou"}).
		Save(ctx)
	require.NoError(t, err)
	form := map[string]any{
		"regionId":        "cn-hangzhou",
		"imageId":         "aliyun_3_x64_20G_alibase_20240819.vhd",
		"instanceType":    "ecs.e-c1m1.large",
		"securityGroupId": "sg-test",
		"vSwitchId":       "vsw-test",
	}
	req, err := client.ServiceRequest.Create().
		SetTenantID(tenantID).
		SetCatalogID(catalog.ID).
		SetRequesterID(requesterID).
		SetTitle("Need ECS").
		SetStatus(domainSR.StatusProvisioning).
		SetFormData(form).
		Save(ctx)
	require.NoError(t, err)
	task, err := client.ProvisioningTask.Create().
		SetTenantID(tenantID).
		SetServiceRequestID(req.ID).
		SetProvider(string(provisioning.ProviderAlicloud)).
		SetResourceType(string(provisioning.ResourceECS)).
		SetStatus(string(provisioning.TaskPending)).
		SetPayload(form).
		Save(ctx)
	require.NoError(t, err)

	provider := &fakeCloudProvider{
		requiresAccount: true,
		result: &cloud.ExecuteResult{Resources: map[string]string{
			"instance_id": "i-abc123-" + suffix,
			"account_id":  "1234567890123456" + suffix,
			"region_id":   "cn-hangzhou",
		}},
	}
	resolver := &fakeSecretResolver{values: map[string]string{
		ref: `{"type":"ak","access_key_id":"ak-test","access_key_secret":"sk-test"}`,
	}}
	projector := &recordingCIProjector{result: ProvisioningCIProjectionResult{
		Status: ProvisioningCIProjectionCreated,
		CIID:   501,
	}}
	svc := NewProvisioningService(client, zaptest.NewLogger(t).Sugar())
	svc.SetProvider(provider)
	svc.SetCloudRuntime(resolver)
	svc.SetCIProjector(projector)

	executed, err := svc.ExecuteTask(ctx, task.ID, tenantID, requesterID)
	require.NoError(t, err, "主交付已成功，投影事务失败不得改判交付结论")
	require.Equal(t, string(provisioning.TaskSucceeded), executed.Status)

	reloaded, err := client.ServiceRequest.Get(ctx, req.ID)
	require.NoError(t, err)
	require.Zero(t, reloaded.CiID, "投影结果未落库时不得留下悬空的 SR→CI 引用")

	stored, err := client.ProvisioningTask.Get(ctx, task.ID)
	require.NoError(t, err)
	_, hasProjection := stored.Result["cmdbProjection"]
	require.False(t, hasProjection, "投影事务回滚后任务结果不得残留 cmdbProjection")

	audits, err := client.AuditLog.Query().
		Where(auditlog.TenantID(tenantID), auditlog.ActionEQ("provision.ci.projected")).
		Count(ctx)
	require.NoError(t, err)
	require.Zero(t, audits)
}
