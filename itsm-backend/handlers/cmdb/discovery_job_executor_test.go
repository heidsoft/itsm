package cmdb

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	entsql "entgo.io/ent/dialect/sql"
	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/internal/commandbus"
	"itsm-backend/internal/services"
	"itsm-backend/service/cloud"

	_ "github.com/mattn/go-sqlite3"
)

// 云发现任务面已从 fail-closed（503）转正：创建入队 / 列表 / 详情 / 取消 / 重试
// 的真实契约。「来源校验 + 事务入队」的服务层契约见 service_test.go 的
// CreateDiscoveryJob 子测试；本文件锁 handler 信封与执行器端到端行为。

func TestDiscoveryJobsHandler_ServiceNotWiredFailsClosed(t *testing.T) {
	// svc 未装配（NewHandler(nil)）时必须显式 503，不能 nil 指针 panic。
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/jobs", NewHandler(nil).CreateDiscoveryJob)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/jobs", bytes.NewBufferString(`{"sourceId":"ds-1"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

// fakeDiscoveryAdapter 返回固定资源序列，供执行器端到端测试。
type fakeDiscoveryAdapter struct {
	provider          string
	serviceCode       string
	regions           []string
	resources         []cloud.DiscoveredResource
	resourcesByRegion map[string][]cloud.DiscoveredResource
	discoverErrRegion map[string]error
}

func (f *fakeDiscoveryAdapter) Provider() string    { return f.provider }
func (f *fakeDiscoveryAdapter) ServiceCode() string { return f.serviceCode }
func (f *fakeDiscoveryAdapter) InitClients(_ context.Context, _ *ent.CloudAccount, regions []string) (map[string]cloud.Client, error) {
	clients := make(map[string]cloud.Client, len(regions))
	for _, region := range regions {
		clients[region] = &stubCloudClient{}
	}
	return clients, nil
}

func (f *fakeDiscoveryAdapter) ListRegions(_ context.Context, _ *ent.CloudAccount) ([]string, error) {
	return f.regions, nil
}

func (f *fakeDiscoveryAdapter) DiscoverRegion(_ context.Context, _ *ent.CloudAccount, region string, _ cloud.Client, nextToken string) (*cloud.PageResult, error) {
	if err, ok := f.discoverErrRegion[region]; ok && err != nil {
		return nil, err
	}
	if nextToken != "" {
		return &cloud.PageResult{Resources: nil}, nil
	}
	if f.resourcesByRegion != nil {
		return &cloud.PageResult{Resources: f.resourcesByRegion[region]}, nil
	}
	return &cloud.PageResult{Resources: f.resources}, nil
}
func (f *fakeDiscoveryAdapter) Close() {}
func (f *fakeDiscoveryAdapter) ValidateCredential(_ context.Context, _ *ent.CloudAccount) error {
	return nil
}

type stubCloudClient struct{}

func (c *stubCloudClient) Close() error { return nil }

type fakeRegistry struct{ adapter cloud.CloudDiscoveryAdapter }

func (f *fakeRegistry) Get(provider, serviceCode string) (cloud.CloudDiscoveryAdapter, bool) {
	if f.adapter == nil {
		return nil, false
	}
	if f.adapter.Provider() == provider && f.adapter.ServiceCode() == serviceCode {
		return f.adapter, true
	}
	return nil, false
}

type fakeResolver struct{}

func (f *fakeResolver) Resolve(_ context.Context, _ int, _ string) (string, error) {
	return `{"type":"ak","accessKeyId":"k","accessKeySecret":"s"}`, nil
}

func nopLogger() *zap.SugaredLogger { return zap.NewNop().Sugar() }

// seedDiscoveryEnv 建租户/账号/服务定义/发现源的最小可执行环境。
func seedDiscoveryEnv(t *testing.T, repo Repository, code string) (tenantID, accountID, sourceID int) {
	t.Helper()
	ctx := context.Background()
	tenant, err := repo.(*EntRepository).client.Tenant.Create().SetName("T").SetCode(code).
		SetDomain(code + ".example.com").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	account, err := repo.(*EntRepository).client.CloudAccount.Create().SetTenantID(tenant.ID).SetProvider("aliyun").
		SetAccountID("acc-" + code).SetAccountName("账号").SetCredentialRef("secret://test").
		SetIsActive(true).Save(ctx)
	require.NoError(t, err)
	_, err = repo.(*EntRepository).client.CloudService.Create().SetTenantID(tenant.ID).SetProvider("aliyun").
		SetCategory("compute").SetServiceCode("ecs").SetServiceName("弹性计算").
		SetResourceTypeCode("instance").SetResourceTypeName("实例").SetAPIVersion("2014-05-26").
		SetIsActive(true).Save(ctx)
	require.NoError(t, err)
	source, err := repo.CreateDiscoverySource(ctx, &DiscoverySource{
		ID: "ds-" + code, Name: "测试源", SourceType: "api", Provider: "aliyun",
		CloudAccountID: account.ID, ServiceCodes: []string{"ecs"}, Regions: []string{"cn-hangzhou"},
		ReconcilePolicy: "discovered_wins", StaleThreshold: 2, IsActive: true, TenantID: tenant.ID,
	})
	require.NoError(t, err)
	return tenant.ID, account.ID, len(source.ID)
}

// 执行器端到端（sqlite）：创建入队 → 执行 → CloudResource/DiscoveryResult 落库 →
// 复跑 unchanged/update → 资源消失推进 missing_count → 超阈值置 stale → 终态幂等。
func TestDiscoveryJobExecutor_EndToEnd(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:discovery_exec?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)

	tenantID, accountID, _ := seedDiscoveryEnv(t, repo, "disc-exec")

	// 服务层创建任务（真实事务入队路径）。
	svc := NewService(repo, nil, nopLogger())
	created, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-disc-exec"})
	require.NoError(t, err)
	require.Equal(t, DiscoveryJobQueued, created.Status)

	// 命令已入队且 payload 携带 jobID。
	cmd, err := client.OperationalCommand.Query().
		Where(operationalcommand.CommandType(commandbus.CommandRunCMDBCloudDiscovery)).
		Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "pending", cmd.Status)
	require.EqualValues(t, created.ID, cmd.Payload["discoveryJobId"])

	adapter := &fakeDiscoveryAdapter{
		provider: "aliyun", serviceCode: "ecs", regions: []string{"cn-hangzhou"},
		resources: []cloud.DiscoveredResource{
			{
				BaseResource:     cloud.BaseResource{ResourceID: "i-1", ResourceName: "web-1", Region: "cn-hangzhou", Status: "Running"},
				CloudServiceCode: "ecs",
			},
			{
				BaseResource:     cloud.BaseResource{ResourceID: "i-2", ResourceName: "db-1", Region: "cn-hangzhou", Status: "Stopped"},
				CloudServiceCode: "ecs",
			},
		},
	}
	executor := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, nil, nopLogger())

	require.NoError(t, executor.Execute(ctx, tenantID, created.ID))

	job, err := repo.GetDiscoveryJob(ctx, tenantID, created.ID)
	require.NoError(t, err)
	require.Equal(t, DiscoveryJobSucceeded, job.Status)
	require.Equal(t, 100, job.Progress)
	require.EqualValues(t, 2, job.Summary["discovered"])
	require.EqualValues(t, 2, job.Summary["created"])

	// CloudResource 落库 + 溯源。
	resources, err := repo.ListCloudResourcesByAccountService(ctx, tenantID, accountID, "ecs")
	require.NoError(t, err)
	require.Len(t, resources, 2)
	for _, r := range resources {
		assert.NotEmpty(t, r.IdentityHash)
		assert.Equal(t, "ds-disc-exec", r.SourceID)
		assert.NotEmpty(t, r.SourceFingerprint)
		assert.Equal(t, 0, r.MissingCount)
		assert.Equal(t, "active", r.LifecycleState)
		assert.NotNil(t, r.LastSeenAt)
	}

	// DiscoveryResult：两条 create。
	results, _, err := repo.ListDiscoveryResults(ctx, tenantID, created.ID, 1, 100)
	require.NoError(t, err)
	require.Len(t, results, 2)
	for _, r := range results {
		assert.Equal(t, "create", r.Action)
		assert.Equal(t, "applied", r.Status)
	}

	// 第二轮：i-1 改名（update diff）、i-2 不变（unchanged）。
	adapter.resources = []cloud.DiscoveredResource{
		{
			BaseResource:     cloud.BaseResource{ResourceID: "i-1", ResourceName: "web-1-renamed", Region: "cn-hangzhou", Status: "Running"},
			CloudServiceCode: "ecs",
		},
		{
			BaseResource:     cloud.BaseResource{ResourceID: "i-2", ResourceName: "db-1", Region: "cn-hangzhou", Status: "Stopped"},
			CloudServiceCode: "ecs",
		},
	}
	second, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-disc-exec"})
	require.NoError(t, err)
	require.NoError(t, executor.Execute(ctx, tenantID, second.ID))

	job2, err := repo.GetDiscoveryJob(ctx, tenantID, second.ID)
	require.NoError(t, err)
	require.Equal(t, DiscoveryJobSucceeded, job2.Status)
	require.EqualValues(t, 1, job2.Summary["updated"])
	require.EqualValues(t, 1, job2.Summary["unchanged"])

	// 第三轮：资源全部消失 → missing_count 推进（阈值 2，第一轮缺失）。
	adapter.resources = nil
	third, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-disc-exec"})
	require.NoError(t, err)
	require.NoError(t, executor.Execute(ctx, tenantID, third.ID))
	afterMissing, err := repo.ListCloudResourcesByAccountService(ctx, tenantID, accountID, "ecs")
	require.NoError(t, err)
	for _, r := range afterMissing {
		assert.Equal(t, 1, r.MissingCount)
		assert.Equal(t, "active", r.LifecycleState)
	}

	// 第四轮：再次缺失 → 达到阈值置 stale。
	fourth, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-disc-exec"})
	require.NoError(t, err)
	require.NoError(t, executor.Execute(ctx, tenantID, fourth.ID))
	afterStale, err := repo.ListCloudResourcesByAccountService(ctx, tenantID, accountID, "ecs")
	require.NoError(t, err)
	for _, r := range afterStale {
		assert.Equal(t, 2, r.MissingCount)
		assert.Equal(t, "stale", r.LifecycleState)
	}

	// 终态任务重复投递幂等跳过。
	require.NoError(t, executor.Execute(ctx, tenantID, created.ID))

	// 来源的最近成功时间已更新。
	updatedSource, err := repo.GetDiscoverySource(ctx, tenantID, "ds-disc-exec")
	require.NoError(t, err)
	require.NotNil(t, updatedSource.LastSuccessAt)
}

func TestDiscoveryJobExecutor_MultiRegionMissingScanIsRegionScoped(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:discovery_multiregion?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)

	tenantID, accountID, _ := seedDiscoveryEnv(t, repo, "disc-multiregion")
	require.NoError(t, client.DiscoverySource.UpdateOneID("ds-disc-multiregion").
		SetRegions([]string{"cn-hangzhou", "cn-beijing"}).Exec(ctx))
	svc := NewService(repo, nil, nopLogger())

	adapter := &fakeDiscoveryAdapter{
		provider: "aliyun", serviceCode: "ecs",
		regions: []string{"cn-hangzhou", "cn-beijing"},
		resourcesByRegion: map[string][]cloud.DiscoveredResource{
			"cn-hangzhou": {{BaseResource: cloud.BaseResource{ResourceID: "hz-1", Region: "cn-hangzhou", Status: "Running"}, CloudServiceCode: "ecs"}},
			"cn-beijing":  {{BaseResource: cloud.BaseResource{ResourceID: "bj-1", Region: "cn-beijing", Status: "Running"}, CloudServiceCode: "ecs"}},
		},
	}
	executor := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, nil, nopLogger())

	first, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-disc-multiregion"})
	require.NoError(t, err)
	require.NoError(t, executor.Execute(ctx, tenantID, first.ID))

	// 第二轮北京资源确实缺失，但杭州资源仍存在。缺失扫描只能推进北京资源。
	adapter.resourcesByRegion["cn-beijing"] = nil
	second, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-disc-multiregion"})
	require.NoError(t, err)
	require.NoError(t, executor.Execute(ctx, tenantID, second.ID))

	resources, err := repo.ListCloudResourcesByAccountService(ctx, tenantID, accountID, "ecs")
	require.NoError(t, err)
	require.Len(t, resources, 2)
	for _, resource := range resources {
		switch resource.ResourceID {
		case "hz-1":
			require.Zero(t, resource.MissingCount, "杭州资源不得因北京 scope 被判缺失")
			require.Equal(t, "active", resource.LifecycleState)
		case "bj-1":
			require.Equal(t, 1, resource.MissingCount)
			require.Equal(t, "active", resource.LifecycleState)
		default:
			t.Fatalf("unexpected resource %s", resource.ResourceID)
		}
	}
}

// 取消与重试语义：queued 可直接取消；终态再取消 409；failed 可派生重试任务。
func TestDiscoveryJobCancelAndRetry(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:discovery_cancel?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)

	tenantID, _, _ := seedDiscoveryEnv(t, repo, "disc-cancel")
	svc := NewService(repo, nil, nopLogger())

	// queued → cancel 直接终态。
	job, err := svc.CreateDiscoveryJob(ctx, tenantID, 1, &dto.DiscoveryJobRequest{SourceID: "ds-disc-cancel"})
	require.NoError(t, err)
	cancelled, err := svc.CancelDiscoveryJob(ctx, tenantID, job.ID)
	require.NoError(t, err)
	require.Equal(t, DiscoveryJobCancelled, cancelled.Status)

	// 终态再取消 → 409。
	_, err = svc.CancelDiscoveryJob(ctx, tenantID, job.ID)
	require.Error(t, err)
	appErr, ok := err.(*common.AppError)
	require.True(t, ok)
	require.Equal(t, common.ErrCodeConflict, appErr.Code)

	// succeeded → retry 409。
	_, err = svc.RetryDiscoveryJob(ctx, tenantID, 1, job.ID)
	require.Error(t, err)

	// failed → retry 生成新任务（parent_job_id 溯源）。
	failed, err := svc.CreateDiscoveryJob(ctx, tenantID, 1, &dto.DiscoveryJobRequest{SourceID: "ds-disc-cancel"})
	require.NoError(t, err)
	fetched, err := repo.GetDiscoveryJob(ctx, tenantID, failed.ID)
	require.NoError(t, err)
	now := time.Now()
	_, err = ClaimDiscoveryJob(fetched, "worker-1", now, time.Minute)
	require.NoError(t, err)
	require.NoError(t, TransitionDiscoveryJob(fetched, DiscoveryJobFailed, now))
	fetched.ErrorMessage = "模拟失败"
	require.NoError(t, repo.UpdateDiscoveryJob(ctx, fetched))

	retried, err := svc.RetryDiscoveryJob(ctx, tenantID, 1, failed.ID)
	require.NoError(t, err)
	require.Equal(t, DiscoveryJobQueued, retried.Status)
	require.Equal(t, failed.ID, retried.ParentJobID)
	require.NotEqual(t, failed.ID, retried.ID)
}

// 幂等键：同键重复创建 409 并携带既有任务 ID。
func TestDiscoveryJobIdempotencyConflict(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:discovery_idem?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)
	tenantID, _, _ := seedDiscoveryEnv(t, repo, "disc-idem")
	svc := NewService(repo, nil, nopLogger())

	first, err := svc.CreateDiscoveryJob(ctx, tenantID, 1, &dto.DiscoveryJobRequest{SourceID: "ds-disc-idem", IdempotencyKey: "key-1"})
	require.NoError(t, err)

	_, err = svc.CreateDiscoveryJob(ctx, tenantID, 1, &dto.DiscoveryJobRequest{SourceID: "ds-disc-idem", IdempotencyKey: "key-1"})
	require.Error(t, err)
	appErr, ok := err.(*common.AppError)
	require.True(t, ok)
	require.Equal(t, common.ErrCodeConflict, appErr.Code)
	require.Contains(t, appErr.Message, "job=", "用户可见文案要带上已存在的任务，便于排查")
	require.NotEqual(t, 0, first.ID)
}

// createExtraDiscoverySource 在同一账号下建第二个来源，用于多地域/不同对账策略场景。
func createExtraDiscoverySource(t *testing.T, repo Repository, tenantID, accountID int, id string, regions []string, policy string) {
	t.Helper()
	_, err := repo.CreateDiscoverySource(context.Background(), &DiscoverySource{
		ID: id, Name: "测试源 " + id, SourceType: "api", Provider: "aliyun",
		CloudAccountID: accountID, ServiceCodes: []string{"ecs"}, Regions: regions,
		ReconcilePolicy: policy, StaleThreshold: 2, IsActive: true, TenantID: tenantID,
	})
	require.NoError(t, err)
}

// identityFailingRepo 只让指定身份的资源读取失败，模拟发现过程中数据库抖动。
type identityFailingRepo struct {
	Repository
	failHash string
}

func (r *identityFailingRepo) GetCloudResourceByIdentity(ctx context.Context, tenantID int, identityHash string) (*CloudResource, error) {
	if identityHash == r.failHash {
		return nil, errors.New("db temporarily unavailable")
	}
	return r.Repository.GetCloudResourceByIdentity(ctx, tenantID, identityHash)
}

// 单个 scope 失败必须把稳定错误码与净化后的原因落进任务摘要：生产 LOG_LEVEL=error
// 时 Warn 日志根本不写，此前只剩 failedScopes 的「服务/地域」无法排障。
func TestDiscoveryJobExecutor_RecordsFailedScopeReason(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:discovery_scope_fail?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)
	tenantID, accountID, _ := seedDiscoveryEnv(t, repo, "scope-fail")
	createExtraDiscoverySource(t, repo, tenantID, accountID, "ds-extra-scope-fail", []string{"cn-hangzhou", "cn-beijing"}, "discovered_wins")

	svc := NewService(repo, nil, nopLogger())
	job, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-extra-scope-fail"})
	require.NoError(t, err)

	adapter := &fakeDiscoveryAdapter{
		provider: "aliyun", serviceCode: "ecs",
		resourcesByRegion: map[string][]cloud.DiscoveredResource{
			"cn-hangzhou": {{
				BaseResource:     cloud.BaseResource{ResourceID: "i-1", ResourceName: "web-1", Region: "cn-hangzhou", Status: "Running"},
				CloudServiceCode: "ecs",
			}},
		},
		discoverErrRegion: map[string]error{"cn-beijing": errors.New("dial tcp: i/o timeout")},
	}
	executor := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, nil, nopLogger())
	require.NoError(t, executor.Execute(ctx, tenantID, job.ID))

	got, err := repo.GetDiscoveryJob(ctx, tenantID, job.ID)
	require.NoError(t, err)
	require.Equal(t, DiscoveryJobPartialFailed, got.Status)
	require.Equal(t, []string{"ecs/cn-beijing"}, got.FailedScopes)
	require.EqualValues(t, 1, got.Summary["created"])

	details, ok := got.Summary["failedScopeDetails"].([]interface{})
	require.True(t, ok, "failedScopeDetails 必须作为数组落库")
	require.Len(t, details, 1)
	first := details[0].(map[string]interface{})
	require.Equal(t, "ecs", first["serviceCode"])
	require.Equal(t, "cn-beijing", first["region"])
	require.Equal(t, "discover_region_failed", first["errorCode"])
	require.Contains(t, first["message"], "i/o timeout")
}

// 所有 scope 都失败时，errorCode/errorMessage 也要带上首个失败原因，而不是空着。
func TestDiscoveryJobExecutor_AllScopesFailedCarriesReason(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:discovery_all_scope_fail?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)
	tenantID, accountID, _ := seedDiscoveryEnv(t, repo, "all-scope-fail")
	createExtraDiscoverySource(t, repo, tenantID, accountID, "ds-all-fail", []string{"cn-beijing"}, "discovered_wins")

	svc := NewService(repo, nil, nopLogger())
	job, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-all-fail"})
	require.NoError(t, err)

	adapter := &fakeDiscoveryAdapter{
		provider: "aliyun", serviceCode: "ecs",
		discoverErrRegion: map[string]error{"cn-beijing": errors.New("signature mismatch")},
	}
	executor := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, nil, nopLogger())
	require.NoError(t, executor.Execute(ctx, tenantID, job.ID))

	got, err := repo.GetDiscoveryJob(ctx, tenantID, job.ID)
	require.NoError(t, err)
	require.Equal(t, DiscoveryJobFailed, got.Status)
	require.Equal(t, "discover_region_failed", got.ErrorCode)
	require.Contains(t, got.ErrorMessage, "signature mismatch")
}

// 回写失败不能把「本轮确实看到」的资源推进 missing_count，否则连续几轮写失败
// 会把资源误标 stale。
func TestDiscoveryJobExecutor_ApplyFailureDoesNotMarkMissing(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:discovery_apply_fail?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)
	tenantID, _, _ := seedDiscoveryEnv(t, repo, "apply-fail")

	adapter := &fakeDiscoveryAdapter{
		provider: "aliyun", serviceCode: "ecs",
		resources: []cloud.DiscoveredResource{{
			BaseResource:     cloud.BaseResource{ResourceID: "i-1", ResourceName: "web-1", Region: "cn-hangzhou", Status: "Running"},
			CloudServiceCode: "ecs",
		}},
	}
	svc := NewService(repo, nil, nopLogger())
	first, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-apply-fail"})
	require.NoError(t, err)
	require.NoError(t, NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, nil, nopLogger()).Execute(ctx, tenantID, first.ID))

	resource, err := repo.GetCloudResourceByIdentity(ctx, tenantID, resourceIdentityHash(tenantID, "aliyun", "acc-apply-fail", "cn-hangzhou", "ecs", "instance", "i-1"))
	require.NoError(t, err)
	require.NotZero(t, resource.ID)

	second, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-apply-fail"})
	require.NoError(t, err)
	failing := &identityFailingRepo{Repository: repo, failHash: resource.IdentityHash}
	require.NoError(t, NewDiscoveryJobExecutor(failing, &fakeRegistry{adapter: adapter}, &fakeResolver{}, nil, nopLogger()).Execute(ctx, tenantID, second.ID))

	job, err := repo.GetDiscoveryJob(ctx, tenantID, second.ID)
	require.NoError(t, err)
	require.Equal(t, DiscoveryJobSucceeded, job.Status)
	require.EqualValues(t, 1, job.Summary["applyFailed"])

	after, err := repo.GetCloudResourceByIdentity(ctx, tenantID, resource.IdentityHash)
	require.NoError(t, err)
	require.Zero(t, after.MissingCount, "本轮见过的资源不得被缺失扫描计数")
	require.Equal(t, "active", after.LifecycleState)
	require.EqualValues(t, 0, job.Summary["missing"])
}

// manual 对账下资源指纹在人工应用前不前进，同一差异会被逐轮重算；必须只保留
// 一条待决结果，否则 inbox 无限堆积同一件事。
func TestDiscoveryJobExecutor_ManualPolicyDeduplicatesPendingResult(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:discovery_manual_dedup?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)
	tenantID, accountID, _ := seedDiscoveryEnv(t, repo, "manual-dedup")
	createExtraDiscoverySource(t, repo, tenantID, accountID, "ds-manual", []string{"cn-hangzhou"}, "manual")

	adapter := &fakeDiscoveryAdapter{
		provider: "aliyun", serviceCode: "ecs",
		resources: []cloud.DiscoveredResource{{
			BaseResource:     cloud.BaseResource{ResourceID: "i-1", ResourceName: "web-1", Region: "cn-hangzhou", Status: "Running"},
			CloudServiceCode: "ecs",
		}},
	}
	svc := NewService(repo, nil, nopLogger())
	executor := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, nil, nopLogger())

	first, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-manual"})
	require.NoError(t, err)
	require.NoError(t, executor.Execute(ctx, tenantID, first.ID))

	adapter.resources[0].ResourceName = "web-1-renamed"
	second, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-manual"})
	require.NoError(t, err)
	require.NoError(t, executor.Execute(ctx, tenantID, second.ID))
	job2, err := repo.GetDiscoveryJob(ctx, tenantID, second.ID)
	require.NoError(t, err)
	require.Equal(t, DiscoveryJobSucceeded, job2.Status)
	require.EqualValues(t, 1, job2.Summary["pending"])
	require.EqualValues(t, 0, job2.Summary["pendingDuplicates"])

	third, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-manual"})
	require.NoError(t, err)
	require.NoError(t, executor.Execute(ctx, tenantID, third.ID))
	job3, err := repo.GetDiscoveryJob(ctx, tenantID, third.ID)
	require.NoError(t, err)
	require.EqualValues(t, 0, job3.Summary["pending"])
	require.EqualValues(t, 1, job3.Summary["pendingDuplicates"])

	results, _, err := repo.ListDiscoveryResults(ctx, tenantID, third.ID, 1, 100)
	require.NoError(t, err)
	require.Empty(t, results, "重复发现不得再落一条 pending 差异")

	all, _, err := repo.ListDiscoveryResults(ctx, tenantID, 0, 1, 100)
	require.NoError(t, err)
	pending := 0
	for _, r := range all {
		if r.Action == "update" && r.Status == DiscoveryResultPending {
			pending++
		}
	}
	require.Equal(t, 1, pending)
}

// 地域拼错被账号白名单剔除时，任务不得只报「serviceCodes 与可用适配器无交集」：
// 那句话把配置错误指向了适配器装配，而真实原因是白名单。
func TestDiscoveryJobExecutor_WhitelistExcludedRegionNamesWhitelist(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:discovery_whitelist_reason?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)
	tenantID, accountID, _ := seedDiscoveryEnv(t, repo, "whitelist-reason")
	_, err := client.CloudAccount.UpdateOneID(accountID).SetRegionWhitelist([]string{"cn-beijing"}).Save(ctx)
	require.NoError(t, err)
	createExtraDiscoverySource(t, repo, tenantID, accountID, "ds-typo-region", []string{"cn-not-a-region"}, "discovered_wins")

	svc := NewService(repo, nil, nopLogger())
	job, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-typo-region"})
	require.NoError(t, err)
	adapter := &fakeDiscoveryAdapter{provider: "aliyun", serviceCode: "ecs", regions: []string{"cn-beijing"}}
	require.NoError(t, NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, nil, nopLogger()).Execute(ctx, tenantID, job.ID))

	got, err := repo.GetDiscoveryJob(ctx, tenantID, job.ID)
	require.NoError(t, err)
	require.Equal(t, DiscoveryJobFailed, got.Status)
	require.Equal(t, "no_scopes", got.ErrorCode)
	require.Contains(t, got.ErrorMessage, "regionWhitelist(cn-beijing)")
	require.Contains(t, got.ErrorMessage, "ecs/cn-not-a-region")
	require.NotContains(t, got.ErrorMessage, "适配器无交集")
}

func TestDiscoveryJobExecutor_EmptyScopeReasons(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:discovery_empty_reason?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	repo := NewEntRepository(client)
	adapter := &fakeDiscoveryAdapter{provider: "aliyun", serviceCode: "ecs"}
	executor := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, nil, nopLogger())
	ctx := context.Background()

	tests := []struct {
		name     string
		source   *DiscoverySource
		account  *ent.CloudAccount
		expected string
	}{
		{
			name:     "未配置 serviceCodes",
			source:   &DiscoverySource{Provider: "aliyun", Regions: []string{"cn-hangzhou"}},
			account:  &ent.CloudAccount{},
			expected: "发现源未配置 serviceCodes",
		},
		{
			name:     "serviceCodes 全为空白",
			source:   &DiscoverySource{Provider: "aliyun", ServiceCodes: []string{"", "  "}, Regions: []string{"cn-hangzhou"}},
			account:  &ent.CloudAccount{},
			expected: "发现源未配置 serviceCodes",
		},
		{
			name:     "地域被白名单剔除",
			source:   &DiscoverySource{Provider: "aliyun", ServiceCodes: []string{"ecs"}, Regions: []string{"cn-shanghai"}},
			account:  &ent.CloudAccount{RegionWhitelist: []string{"cn-beijing"}},
			expected: "regionWhitelist(cn-beijing)",
		},
		{
			name:     "未声明地域且 provider 查不到地域",
			source:   &DiscoverySource{Provider: "aliyun", ServiceCodes: []string{"ecs"}},
			account:  &ent.CloudAccount{},
			expected: "provider 未返回可用地域: ecs",
		},
		{
			name:     "regions 全为空白",
			source:   &DiscoverySource{Provider: "aliyun", ServiceCodes: []string{"ecs"}, Regions: []string{"  "}},
			account:  &ent.CloudAccount{},
			expected: "未得到有效 serviceCode × region 组合",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scopes, reason, err := executor.resolveScopes(ctx, tt.source, tt.account)
			require.NoError(t, err)
			require.Empty(t, scopes)
			require.Contains(t, reason, tt.expected)
		})
	}
}

func TestReconciliationRetirementReview(t *testing.T) {
	ctx := t.Context()
	db := enttest.Open(t, "sqlite3", "file:retirement_review?mode=memory&cache=shared&_fk=1")
	defer db.Close()
	repo := NewEntRepository(db)
	tenant, account, _ := seedDiscoveryEnv(t, repo, "review")
	svc := NewService(repo, nil, nopLogger())
	adapter := &fakeDiscoveryAdapter{provider: "aliyun", serviceCode: "ecs", regions: []string{"cn-hangzhou"}}
	exec := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, nil, nopLogger())
	run := func(source string) {
		t.Helper()
		job, err := svc.CreateDiscoveryJob(ctx, tenant, 9, &dto.DiscoveryJobRequest{SourceID: source})
		require.NoError(t, err)
		require.NoError(t, exec.Execute(ctx, tenant, job.ID))
	}
	seen := []cloud.DiscoveredResource{{BaseResource: cloud.BaseResource{ResourceID: "vm-1", Region: "cn-hangzhou", Status: "Running"}, CloudServiceCode: "ecs"}}
	adapter.resources = seen
	run("ds-review")
	resource := db.CloudResource.Query().OnlyX(ctx)
	typ := db.CIType.Create().SetName("Server").SetTenantID(tenant).SaveX(ctx)
	owner := db.User.Create().SetUsername("owner").SetName("Owner").SetEmail("review@example.test").SetPasswordHash("h").SetTenantID(tenant).SaveX(ctx)
	ci := db.ConfigurationItem.Create().SetTenantID(tenant).SetName("支付主机").SetCiTypeID(typ.ID).SetOwnerID(owner.ID).SetLifecycleStatus(common.CILifecycleStatusOnline).SetCloudResourceRefID(resource.ID).SaveX(ctx)
	_, err := repo.CreateDiscoverySource(ctx, &DiscoverySource{ID: "other-source", Name: "second", SourceType: "api", Provider: "aliyun", CloudAccountID: account, ServiceCodes: []string{"ecs"}, Regions: []string{"cn-hangzhou"}, ReconcilePolicy: "discovered_wins", StaleThreshold: 2, IsActive: true, TenantID: tenant})
	require.NoError(t, err)
	adapter.resources = nil
	run("other-source")
	require.Zero(t, db.CloudResource.GetX(ctx, resource.ID).MissingCount)
	db.DiscoverySource.UpdateOneID("ds-review").SetRegions([]string{"cn-hangzhou", " CN-HANGZHOU "}).ExecX(ctx)
	check := func(scope, count int) {
		t.Helper()
		r := gin.New()
		r.Use(withTestTenant(scope))
		r.GET("/api/v1/cmdb/reconciliation", NewHandler(svc).GetReconciliation)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/cmdb/reconciliation?tenantId=1", nil))
		require.Equal(t, 200, w.Code)
		var envelope struct {
			Code *int `json:"code"`
			Data struct {
				Reviews []map[string]any `json:"retirementReviews"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
		require.NotNil(t, envelope.Code)
		require.Zero(t, *envelope.Code)
		require.NotNil(t, envelope.Data.Reviews)
		require.Len(t, envelope.Data.Reviews, count)
		require.NotContains(t, w.Body.String(), "secret://")
		if count > 0 {
			row := envelope.Data.Reviews[0]
			require.EqualValues(t, ci.ID, row["ciId"])
			require.EqualValues(t, 2, row["missingCount"])
			require.Equal(t, "vm-1", row["resourceId"])
			require.NotContains(t, row, "metadata")
		}
	}
	run("ds-review")
	require.Equal(t, 1, db.CloudResource.GetX(ctx, resource.ID).MissingCount)
	check(tenant, 0)
	run("ds-review")
	check(tenant, 1)
	stale, err := repo.GetCloudResourceByIdentity(ctx, tenant, resource.IdentityHash)
	require.NoError(t, err)
	require.NotNil(t, stale.LastSeenAt)
	require.True(t, resource.LastSeenAt.Equal(*stale.LastSeenAt), "missing scans cannot move lastSeenAt")
	check(tenant+1, 0)
	require.Equal(t, common.CILifecycleStatusOnline, db.ConfigurationItem.GetX(ctx, ci.ID).LifecycleStatus)
	db.DiscoverySource.UpdateOneID("ds-review").SetStaleThreshold(3).ExecX(ctx)
	check(tenant, 0)
	db.DiscoverySource.UpdateOneID("ds-review").SetStaleThreshold(2).ExecX(ctx)
	adapter.resources = seen
	run("ds-review")
	stale.MissingCount++
	require.Error(t, repo.UpdateDiscoveredCloudResource(ctx, stale))
	current := db.CloudResource.GetX(ctx, resource.ID)
	require.Zero(t, current.MissingCount)
	require.Equal(t, "active", current.LifecycleState)
	check(tenant, 0)
}

// flakyCIWriter 前 N 次 CreateCI / UpdateCI 注入失败，之后转交真实 CI 域——复现
// 「一次性失败留下孤儿、后续轮次应自愈」的场景。
type flakyCIWriter struct {
	inner          DiscoveryCIWriter
	failures       int
	updateFailures int
}

func (f *flakyCIWriter) CreateCI(ctx context.Context, req *dto.CreateCIRequest, tenantID int) (*dto.CIResponse, error) {
	if f.failures > 0 {
		f.failures--
		return nil, errors.New("injected transient create failure")
	}
	return f.inner.CreateCI(ctx, req, tenantID)
}

func (f *flakyCIWriter) UpdateCI(ctx context.Context, id, tenantID int, req *dto.UpdateCIRequest) (*dto.CIResponse, error) {
	if f.updateFailures > 0 {
		f.updateFailures--
		return nil, errors.New("injected transient update failure")
	}
	return f.inner.UpdateCI(ctx, id, tenantID, req)
}

// TestDiscoveryJobExecutor_ProjectionFailureRecordedOnResult 钉住「投影失败必须在
// discovery_result 上留痕」：status=applied 说的是云上事实已落库，CI 回写是否成功是
// 另一件事。失败原因不写进 error_code/error_message，运营只看得到 applied + 空 ci_id，
// 无从定位哪台资源、为什么没建账——任务汇总的聚合计数按资源定位不了。
func TestDiscoveryJobExecutor_ProjectionFailureRecordedOnResult(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:disc_proj_fail_record?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)
	tenantID, _, _ := seedDiscoveryEnv(t, repo, "disc-pfr")
	_, err := client.CIType.Create().SetName("cloud_vm").SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)

	writer := &fakeCIWriter{createErr: errors.New("injected projection create failure")}
	projector := NewDiscoveryCIProjector(repo, writer, nil, nopLogger())
	svc := NewService(repo, nil, nopLogger())
	adapter := &fakeDiscoveryAdapter{
		provider: "aliyun", serviceCode: "ecs", regions: []string{"cn-hangzhou"},
		resources: []cloud.DiscoveredResource{
			{
				BaseResource:     cloud.BaseResource{ResourceID: "i-pfr-1", ResourceName: "web-pfr", Region: "cn-hangzhou", Status: "Running"},
				CloudServiceCode: "ecs",
			},
		},
	}
	executor := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, projector, nopLogger())

	created, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-disc-pfr"})
	require.NoError(t, err)
	require.NoError(t, executor.Execute(ctx, tenantID, created.ID))
	job, err := repo.GetDiscoveryJob(ctx, tenantID, created.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, job.Summary["ciFailed"], "正控制：聚合计数应记录失败")

	results, _, err := repo.ListDiscoveryResults(ctx, tenantID, created.ID, 1, 100)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.Equal(t, "applied", results[0].Status)
	require.Zero(t, results[0].CIID)
	require.Equal(t, "ci_projection_failed", results[0].ErrorCode,
		"投影失败必须写稳定错误码，否则 applied 行伪装成全量成功")
	require.Contains(t, results[0].ErrorMessage, "injected projection create failure",
		"失败原因必须持久化，运营才能定位到资源与根因")
}

// TestDiscoveryJobExecutor_UnchangedRetriesFailedProjection 钉住「指纹未变的轮次必须
// 重试未建账资源的投影」：create 失败时 CloudResource 已落库、指纹已前进，若 unchanged
// 短路不再回写，这台资源就成为永久孤儿——不进待补全队列（必填项齐全）、重跑发现也不再
// 重试，唯一痕迹是任务汇总的聚合计数。
func TestDiscoveryJobExecutor_UnchangedRetriesFailedProjection(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:disc_proj_retry?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)
	tenantID, _, _ := seedDiscoveryEnv(t, repo, "disc-retry")
	_, err := client.CIType.Create().SetName("cloud_vm").SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)

	ciSvc := service.NewConfigurationItemService(client, nopLogger(),
		service.NewCIHistoryService(client, nopLogger()), service.NewCITagService(client, nopLogger()))
	writer := &flakyCIWriter{inner: ciSvc, failures: 1}
	projector := NewDiscoveryCIProjector(repo, writer, ciSvc, nopLogger())
	svc := NewService(repo, nil, nopLogger())
	adapter := &fakeDiscoveryAdapter{
		provider: "aliyun", serviceCode: "ecs", regions: []string{"cn-hangzhou"},
		resources: []cloud.DiscoveredResource{
			{
				BaseResource:     cloud.BaseResource{ResourceID: "i-retry-1", ResourceName: "web-retry", Region: "cn-hangzhou", Status: "Running"},
				CloudServiceCode: "ecs",
			},
		},
	}
	executor := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, projector, nopLogger())
	runJob := func() *DiscoveryJob {
		t.Helper()
		created, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-disc-retry"})
		require.NoError(t, err)
		require.NoError(t, executor.Execute(ctx, tenantID, created.ID))
		job, err := repo.GetDiscoveryJob(ctx, tenantID, created.ID)
		require.NoError(t, err)
		return job
	}

	// 第一轮：注入一次性失败 → 资源落库但 CI 未建，结果行留失败痕迹。
	job1 := runJob()
	require.EqualValues(t, 1, job1.Summary["ciFailed"])
	cis, err := client.ConfigurationItem.Query().Where(configurationitem.TenantIDEQ(tenantID)).All(ctx)
	require.NoError(t, err)
	require.Empty(t, cis, "第一轮注入失败，不应建账")
	results1, _, err := repo.ListDiscoveryResults(ctx, tenantID, job1.ID, 1, 100)
	require.NoError(t, err)
	require.Len(t, results1, 1)
	require.Equal(t, "ci_projection_failed", results1[0].ErrorCode)

	// 第二轮：资源指纹未变（unchanged），但失败必须被重试——冲突消除后建账成功。
	job2 := runJob()
	require.EqualValues(t, 1, job2.Summary["unchanged"])
	cis, err = client.ConfigurationItem.Query().Where(configurationitem.TenantIDEQ(tenantID)).All(ctx)
	require.NoError(t, err)
	require.Len(t, cis, 1, "指纹未变的轮次必须重试投影，否则失败资源永久孤儿")
	require.Equal(t, "i-retry-1", cis[0].CloudResourceID)

	// 第三轮：已建账资源不再重复建账。
	runJob()
	cis, err = client.ConfigurationItem.Query().Where(configurationitem.TenantIDEQ(tenantID)).All(ctx)
	require.NoError(t, err)
	require.Len(t, cis, 1, "已链接资源不得重复建账")
}

// dsnDBName 从 DSN 末段解析库名（postgres://user@host:5432/dbname?sslmode=disable）。
func dsnDBName(t *testing.T, dsn string) string {
	t.Helper()
	name := dsn
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	if idx := strings.Index(name, "?"); idx >= 0 {
		name = name[:idx]
	}
	require.NotEmpty(t, name, "无法从 DSN 解析库名")
	return name
}

// TestPostgresDiscoveryProjectionRetryOnUnchanged 在真实 PostgreSQL 上验证
// 投影失败留痕与指纹未变轮次的自愈重试（V17.2 §10）。库名必须以 itsm_init_test_
// 前缀开头（fail-closed 防误连），未设 DSN 时 t.Skip（配合零 SKIP 哨兵）。
func TestPostgresDiscoveryProjectionRetryOnUnchanged(t *testing.T) {
	dsn := os.Getenv("ITSM_V172_PROJ_RETRY_DSN")
	if dsn == "" {
		t.Skip("ITSM_V172_PROJ_RETRY_DSN not set, skipping real-PostgreSQL projection retry test")
	}
	require.True(t, strings.HasPrefix(dsnDBName(t, dsn), "itsm_init_test_"),
		"DSN 指向的库不满足 itsm_init_test_ 前缀护栏——拒绝连接（配错会破坏目标库）")
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := ent.NewClient(ent.Driver(entsql.OpenDB("postgres", db)))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	require.NoError(t, client.Schema.Create(ctx))

	// 真实 PG 是共享测试库：租户 code / 资源 ID 带 UnixNano 后缀，避免唯一约束冲突。
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	repo := NewEntRepository(client)
	tenantID, _, _ := seedDiscoveryEnv(t, repo, "pgrt"+suffix)
	_, err = client.CIType.Create().SetName("cloud_vm").SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)

	ciSvc := service.NewConfigurationItemService(client, nopLogger(),
		service.NewCIHistoryService(client, nopLogger()), service.NewCITagService(client, nopLogger()))
	writer := &flakyCIWriter{inner: ciSvc, failures: 1}
	projector := NewDiscoveryCIProjector(repo, writer, ciSvc, nopLogger())
	svc := NewService(repo, nil, nopLogger())
	resourceID := "i-pgrt-" + suffix
	adapter := &fakeDiscoveryAdapter{
		provider: "aliyun", serviceCode: "ecs", regions: []string{"cn-hangzhou"},
		resources: []cloud.DiscoveredResource{
			{
				BaseResource:     cloud.BaseResource{ResourceID: resourceID, ResourceName: "web-pgrt", Region: "cn-hangzhou", Status: "Running"},
				CloudServiceCode: "ecs",
			},
		},
	}
	executor := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, projector, nopLogger())
	runJob := func() *DiscoveryJob {
		t.Helper()
		created, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-pgrt" + suffix})
		require.NoError(t, err)
		require.NoError(t, executor.Execute(ctx, tenantID, created.ID))
		job, err := repo.GetDiscoveryJob(ctx, tenantID, created.ID)
		require.NoError(t, err)
		return job
	}

	// 第一轮：注入一次性失败 → 资源落库但 CI 未建，结果行留失败痕迹。
	job1 := runJob()
	require.EqualValues(t, 1, job1.Summary["ciFailed"])
	cis, err := client.ConfigurationItem.Query().Where(configurationitem.TenantIDEQ(tenantID)).All(ctx)
	require.NoError(t, err)
	require.Empty(t, cis, "第一轮注入失败，不应建账")
	results1, _, err := repo.ListDiscoveryResults(ctx, tenantID, job1.ID, 1, 100)
	require.NoError(t, err)
	require.Len(t, results1, 1)
	require.Equal(t, "ci_projection_failed", results1[0].ErrorCode)
	require.Contains(t, results1[0].ErrorMessage, "injected transient create failure")

	// 第二轮：指纹未变也必须重试投影 → 建账成功。
	job2 := runJob()
	require.EqualValues(t, 1, job2.Summary["unchanged"])
	cis, err = client.ConfigurationItem.Query().Where(configurationitem.TenantIDEQ(tenantID)).All(ctx)
	require.NoError(t, err)
	require.Len(t, cis, 1, "真实 PG 上指纹未变的轮次同样必须重试投影")
	require.Equal(t, resourceID, cis[0].CloudResourceID)

	// 第三轮：已建账资源不再重复建账。
	runJob()
	cis, err = client.ConfigurationItem.Query().Where(configurationitem.TenantIDEQ(tenantID)).All(ctx)
	require.NoError(t, err)
	require.Len(t, cis, 1, "已链接资源不得重复建账")
}

// TestDiscoveryJobExecutor_LinkedCIUpdateFailureRecoversOnUnchanged 钉住
// 「已链接 CI 的更新失败必须在指纹未变的轮次自愈」：云资源属性变更触发 update 回写，
// 失败时云事实已落库、指纹已前进、结果行已留痕；但下一轮指纹相等走 unchanged 短路，
// QA-0483 的自愈条件只覆盖未建账资源（findLinkedCI == nil），已链接的账永远不再重试，
// 云上新属性就永久无法回写 CI。
func TestDiscoveryJobExecutor_LinkedCIUpdateFailureRecoversOnUnchanged(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:disc_linked_update_recover?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()
	repo := NewEntRepository(client)
	tenantID, accountID, _ := seedDiscoveryEnv(t, repo, "disc-lur")
	_, err := client.CIType.Create().SetName("cloud_vm").SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)

	ciSvc := service.NewConfigurationItemService(client, nopLogger(),
		service.NewCIHistoryService(client, nopLogger()), service.NewCITagService(client, nopLogger()))
	writer := &flakyCIWriter{inner: ciSvc}
	projector := NewDiscoveryCIProjector(repo, writer, ciSvc, nopLogger())
	svc := NewService(repo, nil, nopLogger())
	resource := cloud.DiscoveredResource{
		BaseResource:     cloud.BaseResource{ResourceID: "i-lur-1", ResourceName: "web-lur-1", Region: "cn-hangzhou", Status: "Running"},
		CloudServiceCode: "ecs",
	}
	adapter := &fakeDiscoveryAdapter{
		provider: "aliyun", serviceCode: "ecs", regions: []string{"cn-hangzhou"},
		resources: []cloud.DiscoveredResource{resource},
	}
	executor := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, projector, nopLogger())
	runJob := func() *DiscoveryJob {
		t.Helper()
		created, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-disc-lur"})
		require.NoError(t, err)
		require.NoError(t, executor.Execute(ctx, tenantID, created.ID))
		job, err := repo.GetDiscoveryJob(ctx, tenantID, created.ID)
		require.NoError(t, err)
		return job
	}
	loadCI := func() *ent.ConfigurationItem {
		t.Helper()
		cis, err := client.ConfigurationItem.Query().Where(configurationitem.TenantIDEQ(tenantID)).All(ctx)
		require.NoError(t, err)
		require.Len(t, cis, 1, "任何轮次都不得重复建账")
		return cis[0]
	}

	// 第一轮：正常建账。
	job1 := runJob()
	require.EqualValues(t, 1, job1.Summary["ciCreated"])
	require.Equal(t, "web-lur-1", loadCI().Name)

	// 第二轮：云上属性变更 + 注入 UpdateCI 失败 → 云事实落库、指纹前进、留痕，
	// 但 CI 仍是旧状态（失败控制组）。
	resource.ResourceName = "web-lur-2"
	adapter.resources = []cloud.DiscoveredResource{resource}
	writer.updateFailures = 1
	job2 := runJob()
	require.EqualValues(t, 1, job2.Summary["updated"])
	require.EqualValues(t, 1, job2.Summary["ciFailed"], "正控制：注入的回写失败必须进聚合计数")
	resources, err := repo.ListCloudResourcesByAccountService(ctx, tenantID, accountID, "ecs")
	require.NoError(t, err)
	require.Len(t, resources, 1)
	require.Equal(t, "web-lur-2", resources[0].ResourceName, "云事实必须先落库")
	results2, _, err := repo.ListDiscoveryResults(ctx, tenantID, job2.ID, 1, 100)
	require.NoError(t, err)
	require.Len(t, results2, 1)
	require.Equal(t, "update", results2[0].Action)
	require.Equal(t, "ci_projection_failed", results2[0].ErrorCode)
	require.Equal(t, "web-lur-1", loadCI().Name, "失败控制组：CI 尚未回写")

	// 第三轮：指纹未变 + 故障解除 → CI 必须恢复到云上新状态。
	job3 := runJob()
	require.EqualValues(t, 1, job3.Summary["unchanged"])
	require.EqualValues(t, 1, job3.Summary["ciUpdated"], "指纹未变的轮次必须重试已链接 CI 的失败更新")
	require.Equal(t, "web-lur-2", loadCI().Name, "解除故障后 CI 必须恢复到正确状态")

	// 恢复必须留一条收口行，否则失败留痕会驱动下一轮再次重试。
	results3, _, err := repo.ListDiscoveryResults(ctx, tenantID, job3.ID, 1, 100)
	require.NoError(t, err)
	require.Len(t, results3, 1)
	require.Equal(t, "update", results3[0].Action)
	require.Equal(t, DiscoveryResultApplied, results3[0].Status)
	require.Empty(t, results3[0].ErrorCode)
	require.Positive(t, results3[0].CIID)

	// 第四轮：收口后不再重复回写（不放大写入）。
	job4 := runJob()
	require.EqualValues(t, 1, job4.Summary["unchanged"])
	require.EqualValues(t, 0, job4.Summary["ciUpdated"], "恢复之后不得每轮无谓刷新")
	results4, _, err := repo.ListDiscoveryResults(ctx, tenantID, job4.ID, 1, 100)
	require.NoError(t, err)
	require.Empty(t, results4, "恢复之后的静默轮次不得再写结果行")
	require.Equal(t, "web-lur-2", loadCI().Name)
}

// TestPostgresDiscoveryLinkedCIUpdateRecovery 在真实 PostgreSQL 上验证已链接 CI
// 更新失败的指纹未变自愈（V18 P1-C）。库名必须以 itsm_init_test_ 前缀开头
// （fail-closed 防误连），未设 DSN 时 t.Skip（配合零 SKIP 哨兵）。
func TestPostgresDiscoveryLinkedCIUpdateRecovery(t *testing.T) {
	dsn := os.Getenv("ITSM_V18_P1C_DSN")
	if dsn == "" {
		t.Skip("ITSM_V18_P1C_DSN not set, skipping real-PostgreSQL linked CI update recovery test")
	}
	require.True(t, strings.HasPrefix(dsnDBName(t, dsn), "itsm_init_test_"),
		"DSN 指向的库不满足 itsm_init_test_ 前缀护栏——拒绝连接（配错会破坏目标库）")
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := ent.NewClient(ent.Driver(entsql.OpenDB("postgres", db)))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	require.NoError(t, client.Schema.Create(ctx))

	// 真实 PG 是共享测试库：租户 code / 资源 ID 带 UnixNano 后缀，避免唯一约束冲突。
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	repo := NewEntRepository(client)
	tenantID, _, _ := seedDiscoveryEnv(t, repo, "pgrt"+suffix)
	_, err = client.CIType.Create().SetName("cloud_vm").SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)

	ciSvc := service.NewConfigurationItemService(client, nopLogger(),
		service.NewCIHistoryService(client, nopLogger()), service.NewCITagService(client, nopLogger()))
	writer := &flakyCIWriter{inner: ciSvc}
	projector := NewDiscoveryCIProjector(repo, writer, ciSvc, nopLogger())
	svc := NewService(repo, nil, nopLogger())
	resourceID := "i-pgrt-" + suffix
	resource := cloud.DiscoveredResource{
		BaseResource:     cloud.BaseResource{ResourceID: resourceID, ResourceName: "web-pgrt-1", Region: "cn-hangzhou", Status: "Running"},
		CloudServiceCode: "ecs",
	}
	adapter := &fakeDiscoveryAdapter{
		provider: "aliyun", serviceCode: "ecs", regions: []string{"cn-hangzhou"},
		resources: []cloud.DiscoveredResource{resource},
	}
	executor := NewDiscoveryJobExecutor(repo, &fakeRegistry{adapter: adapter}, &fakeResolver{}, projector, nopLogger())
	runJob := func() *DiscoveryJob {
		t.Helper()
		created, err := svc.CreateDiscoveryJob(ctx, tenantID, 9, &dto.DiscoveryJobRequest{SourceID: "ds-pgrt" + suffix})
		require.NoError(t, err)
		require.NoError(t, executor.Execute(ctx, tenantID, created.ID))
		job, err := repo.GetDiscoveryJob(ctx, tenantID, created.ID)
		require.NoError(t, err)
		return job
	}
	loadCI := func() *ent.ConfigurationItem {
		t.Helper()
		cis, err := client.ConfigurationItem.Query().Where(configurationitem.TenantIDEQ(tenantID)).All(ctx)
		require.NoError(t, err)
		require.Len(t, cis, 1, "任何轮次都不得重复建账")
		return cis[0]
	}

	// 第一轮：正常建账。
	job1 := runJob()
	require.EqualValues(t, 1, job1.Summary["ciCreated"])
	require.Equal(t, "web-pgrt-1", loadCI().Name)

	// 第二轮：云上属性变更 + 注入 UpdateCI 失败 → 留痕、指纹前进，CI 仍旧。
	resource.ResourceName = "web-pgrt-2"
	adapter.resources = []cloud.DiscoveredResource{resource}
	writer.updateFailures = 1
	job2 := runJob()
	require.EqualValues(t, 1, job2.Summary["ciFailed"])
	results2, _, err := repo.ListDiscoveryResults(ctx, tenantID, job2.ID, 1, 100)
	require.NoError(t, err)
	require.Len(t, results2, 1)
	require.Equal(t, "ci_projection_failed", results2[0].ErrorCode)
	require.Equal(t, "web-pgrt-1", loadCI().Name, "失败控制组：CI 尚未回写")

	// 第三轮：指纹未变 + 故障解除 → CI 恢复。
	job3 := runJob()
	require.EqualValues(t, 1, job3.Summary["unchanged"])
	require.EqualValues(t, 1, job3.Summary["ciUpdated"], "真实 PG 上指纹未变的轮次同样必须重试失败更新")
	require.Equal(t, "web-pgrt-2", loadCI().Name, "解除故障后 CI 必须恢复到正确状态")
	results3, _, err := repo.ListDiscoveryResults(ctx, tenantID, job3.ID, 1, 100)
	require.NoError(t, err)
	require.Len(t, results3, 1)
	require.Empty(t, results3[0].ErrorCode)

	// 第四轮：收口后静默。
	job4 := runJob()
	require.EqualValues(t, 0, job4.Summary["ciUpdated"])
	results4, _, err := repo.ListDiscoveryResults(ctx, tenantID, job4.ID, 1, 100)
	require.NoError(t, err)
	require.Empty(t, results4, "恢复之后的静默轮次不得再写结果行")
	require.Equal(t, "web-pgrt-2", loadCI().Name)
}
