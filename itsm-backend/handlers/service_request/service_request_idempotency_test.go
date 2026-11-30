package service_request

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/ent/servicerequest"
	"itsm-backend/ent/servicerequestapproval"
)

// idemSetup 建两个租户（各一个申请人），返回 repo/client 与租户/用户 ID。
func idemSetup(t *testing.T) (*EntRepository, *ent.Client, int, int, int, int) {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "sr_idem_test.db") + "?_fk=1"
	client := enttest.Open(t, "sqlite3", dsn)
	ctx := context.Background()

	mkTenant := func(name string) (int, int) {
		tenant, err := client.Tenant.Create().
			SetName(name).
			SetCode(fmt.Sprintf("IDEM-%s-%d", name, time.Now().UnixNano())).
			SetDomain(name + ".idem.test").
			SetStatus("active").
			Save(ctx)
		require.NoError(t, err)
		u, err := client.User.Create().
			SetUsername(name + "-user").
			SetEmail(fmt.Sprintf("%s-%d@idem.test", name, time.Now().UnixNano())).
			SetName(name + " User").
			SetPasswordHash("hash").
			SetRole("manager").
			SetDepartment("IT").
			SetActive(true).
			SetTenantID(tenant.ID).
			Save(ctx)
		require.NoError(t, err)
		return tenant.ID, u.ID
	}
	t1, u1 := mkTenant("TenantA")
	t2, u2 := mkTenant("TenantB")
	return NewEntRepository(client), client, t1, u1, t2, u2
}

func idemReq(tenantID, requesterID int, requestKey *string) (*ServiceRequest, []*ServiceRequestApproval) {
	expireAt := time.Now().Add(72 * time.Hour)
	req := &ServiceRequest{
		TenantID: tenantID, CatalogID: 1, RequesterID: requesterID,
		RequestKey: requestKey,
		Status:     SRStatusSubmitted, Title: "Idempotent Request",
		DataClassification: "internal", ComplianceAck: true,
		ExpireAt: &expireAt, CurrentLevel: 1, TotalLevels: 3,
	}
	approvals := []*ServiceRequestApproval{
		{TenantID: tenantID, Level: 1, Step: ApprovalStepManager, Status: ApprovalStatusPending, TimeoutHours: 24},
	}
	return req, approvals
}

// TestCreate_IdempotentSameRequestKey 核心不变量：同一 (tenant, requester, requestKey) 两次提交
// 只落一行、返回同一 ID、审批链与 outbox 命令都只有一份。
func TestCreateWithWorkflowCommand_IdempotentSameRequestKey(t *testing.T) {
	repo, client, tenantID, requesterID, _, _ := idemSetup(t)
	ctx := context.Background()

	key := "req-idem-abc123"
	req1, approvals := idemReq(tenantID, requesterID, &key)
	first, err := repo.CreateWithWorkflowCommand(ctx, req1, approvals)
	require.NoError(t, err)

	// 第二次：全新请求对象、同一 requestKey
	req2, approvals2 := idemReq(tenantID, requesterID, &key)
	second, err := repo.CreateWithWorkflowCommand(ctx, req2, approvals2)
	require.NoError(t, err)

	require.Equal(t, first.ID, second.ID, "重复提交必须返回同一条申请 ID")

	srCount, err := client.ServiceRequest.Query().Where(servicerequest.TenantIDEQ(tenantID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, srCount, "只应落一行 service request")

	approvalCount, err := client.ServiceRequestApproval.Query().Where(
		servicerequestapproval.ServiceRequestIDEQ(first.ID),
	).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, approvalCount, "命中幂等不应产生第二条审批链")

	cmdCount, err := client.OperationalCommand.Query().Where(
		operationalcommand.AggregateTypeEQ("service_request"),
	).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, cmdCount, "命中幂等不应产生第二个 outbox 命令")
}

// TestCreate_ConcurrentSameRequestKey 并发双击场景：N 个并发提交同一 requestKey
// 只落一行、所有调用返回同一 ID、审批链/outbox 各一份。
// 这是「先查后插」会双插的场景，唯一约束兜底必须生效。
func TestCreate_ConcurrentSameRequestKey(t *testing.T) {
	repo, client, tenantID, requesterID, _, _ := idemSetup(t)
	ctx := context.Background()

	key := "req-concurrent-key"
	const n = 8
	results := make([]*ServiceRequest, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req, approvals := idemReq(tenantID, requesterID, &key)
			results[idx], errs[idx] = repo.CreateWithWorkflowCommand(ctx, req, approvals)
		}(i)
	}
	wg.Wait()

	for i := 0; i < n; i++ {
		require.NoError(t, errs[i], "并发提交 %d 不应报错", i)
		require.NotNil(t, results[i], "并发提交 %d 应返回申请", i)
		require.Equal(t, results[0].ID, results[i].ID, "所有并发提交应返回同一 ID")
	}

	srCount, err := client.ServiceRequest.Query().Where(servicerequest.TenantIDEQ(tenantID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, srCount, "并发提交只应落一行")

	cmdCount, err := client.OperationalCommand.Query().Where(operationalcommand.AggregateTypeEQ("service_request")).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, cmdCount, "并发提交只应有一个 outbox 命令")
}

// TestCreate_NonOutboxIdempotent 非 outbox Create 路径同样幂等。
func TestCreate_NonOutboxIdempotent(t *testing.T) {
	repo, client, tenantID, requesterID, _, _ := idemSetup(t)
	ctx := context.Background()

	key := "req-plain-xyz"
	req1, approvals := idemReq(tenantID, requesterID, &key)
	first, err := repo.Create(ctx, req1, approvals)
	require.NoError(t, err)

	req2, approvals2 := idemReq(tenantID, requesterID, &key)
	second, err := repo.Create(ctx, req2, approvals2)
	require.NoError(t, err)

	require.Equal(t, first.ID, second.ID)
	srCount, err := client.ServiceRequest.Query().Where(servicerequest.TenantIDEQ(tenantID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, srCount)
}

// TestCreate_IdempotencyTenantAndRequesterIsolation 幂等键跨租户/跨申请人隔离：
// 同 requestKey 但不同 tenant 或不同 requester 必须各自独立创建。
func TestCreate_IdempotencyTenantAndRequesterIsolation(t *testing.T) {
	repo, client, t1, u1, t2, u2 := idemSetup(t)
	ctx := context.Background()

	key := "req-shared-key"
	// 第二租户需要第二个 user（u1 属于 t1），用 u2 作为 t2 的申请人。
	rT1, a1 := idemReq(t1, u1, &key)
	first, err := repo.Create(ctx, rT1, a1)
	require.NoError(t, err)

	rT2, a2 := idemReq(t2, u2, &key)
	crossTenant, err := repo.Create(ctx, rT2, a2)
	require.NoError(t, err)
	require.NotEqual(t, first.ID, crossTenant.ID, "跨租户同 requestKey 应独立创建")

	// 同租户内另一个申请人（造一个 user 属 t1）
	u1b, err := client.User.Create().
		SetUsername("tenant-a-user-b").SetEmail(fmt.Sprintf("u1b-%d@idem.test", time.Now().UnixNano())).
		SetName("User B").SetPasswordHash("hash").SetRole("manager").
		SetDepartment("IT").SetActive(true).SetTenantID(t1).Save(ctx)
	require.NoError(t, err)
	rOther, a3 := idemReq(t1, u1b.ID, &key)
	crossRequester, err := repo.Create(ctx, rOther, a3)
	require.NoError(t, err)
	require.NotEqual(t, first.ID, crossRequester.ID, "跨申请人同 requestKey 应独立创建")

	srCount, err := client.ServiceRequest.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 3, srCount)
}

// TestCreate_NoRequestKeyKeepsLegacyBehavior 不带 requestId 的旧客户端行为不变：两次提交两行。
func TestCreate_NoRequestKeyKeepsLegacyBehavior(t *testing.T) {
	repo, client, tenantID, requesterID, _, _ := idemSetup(t)
	ctx := context.Background()

	req1, a1 := idemReq(tenantID, requesterID, nil)
	first, err := repo.CreateWithWorkflowCommand(ctx, req1, a1)
	require.NoError(t, err)
	req2, a2 := idemReq(tenantID, requesterID, nil)
	second, err := repo.CreateWithWorkflowCommand(ctx, req2, a2)
	require.NoError(t, err)

	require.NotEqual(t, first.ID, second.ID, "无 requestKey 时两次提交应各建一行")
	srCount, err := client.ServiceRequest.Query().Where(servicerequest.TenantIDEQ(tenantID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, srCount)
	cmdCount, err := client.OperationalCommand.Query().Where(operationalcommand.AggregateTypeEQ("service_request")).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, cmdCount, "无 requestKey 时 outbox 键仍按各自 ID 区分")
}

// TestGetByRequestKey 回查方法的租户/申请人隔离与空 key 语义。
func TestGetByRequestKey(t *testing.T) {
	repo, _, t1, u1, t2, _ := idemSetup(t)
	ctx := context.Background()

	key := "lookup-key"
	req, a := idemReq(t1, u1, &key)
	created, err := repo.Create(ctx, req, a)
	require.NoError(t, err)

	got, err := repo.GetByRequestKey(ctx, t1, u1, key)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, created.ID, got.ID)

	// 跨租户/跨申请人查不到
	got, err = repo.GetByRequestKey(ctx, t2, u1, key)
	require.NoError(t, err)
	require.Nil(t, got)
	got, err = repo.GetByRequestKey(ctx, t1, 99999, key)
	require.NoError(t, err)
	require.Nil(t, got)
	// 空 key 不查
	got, err = repo.GetByRequestKey(ctx, t1, u1, "")
	require.NoError(t, err)
	require.Nil(t, got)
}
