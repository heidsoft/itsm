package service_request

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/schema"
	"itsm-backend/ent/servicerequestapproval"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
	"itsm-backend/internal/services"
)

// openCatalogPolicyPG 打开真实 PostgreSQL（ITSM_V19_CATALOG_APPROVAL_DSN）。
//
// 未设置 DSN 时跳过；DSN 指向的库名必须以 itsm_init_test_ 前缀开头，
// 否则 fail-fast 拒连——防止误连生产库或共享库（共享库会撞唯一约束 23505）。
func openCatalogPolicyPG(t *testing.T) *ent.Client {
	t.Helper()
	dsn := os.Getenv("ITSM_V19_CATALOG_APPROVAL_DSN")
	if dsn == "" {
		t.Skip("ITSM_V19_CATALOG_APPROVAL_DSN not set, skipping real-PostgreSQL catalog approval policy test")
	}
	// 库名护栏：只允许隔离测试库前缀。
	if !strings.Contains(dsn, "itsm_init_test_") {
		t.Fatalf("拒绝连接：DSN 指向的库名不含 itsm_init_test_ 前缀（隔离库要求）：%s", dsn)
	}
	return enttest.Open(t, "postgres", dsn)
}

// TestPostgres_CatalogApprovalChainBinding 在真实 PostgreSQL 上验证目录级审批链
// 绑定的完整写读链路与租户隔离。
//
// SQLite 无法证明的 PG 语义点：
//  1. ent Schema.Create 在真实 PG 上建出 approval_chain_id 列（含可空语义）；
//  2. 跨租户审批链绑定在真实租户谓词下确实被拒绝（不是 SQLite 的宽松行为）；
//  3. 两个目录绑定不同审批链后，各自提交的服务申请由各自链的审批人审批——
//     这是本轮缺陷的核心闭环，必须在真实 PG 上成立。
func TestPostgres_CatalogApprovalChainBinding(t *testing.T) {
	client := openCatalogPolicyPG(t)
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	// 独立测试库：清空本测试涉及的表。
	_, err := client.ServiceRequestApproval.Delete().Exec(ctx)
	require.NoError(t, err)
	_, err = client.ServiceRequest.Delete().Exec(ctx)
	require.NoError(t, err)
	_, err = client.ServiceCatalog.Delete().Exec(ctx)
	require.NoError(t, err)
	_, err = client.ApprovalChain.Delete().Exec(ctx)
	require.NoError(t, err)
	_, err = client.User.Delete().Exec(ctx)
	require.NoError(t, err)
	_, err = client.Tenant.Delete().Exec(ctx)
	require.NoError(t, err)

	suffix := time.Now().UnixNano()
	tenantA, err := client.Tenant.Create().
		SetName("PgCatalogTenantA").
		SetCode("PGA" + strings.TrimSpace(strings.ReplaceAll(srUID(), "-", ""))).
		SetDomain("pg-catalog-a.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().
		SetName("PgCatalogTenantB").
		SetCode("PGB" + strings.TrimSpace(strings.ReplaceAll(srUID(), "-", ""))).
		SetDomain("pg-catalog-b.test").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	scRepo := service_catalog.NewEntRepository(client)
	scSvc := service_catalog.NewService(scRepo, logger)

	// 两个服务目录（租户 A）。
	newCatalog := func(name string) int {
		cat, cerr := scSvc.Create(ctx, &service_catalog.ServiceCatalog{
			Name: name, Category: "software", Description: "PG 目录级审批策略验收",
			DeliveryTime: 1, TenantID: tenantA.ID, Status: "enabled", RequiresApproval: true,
		})
		require.NoError(t, cerr)
		return cat.ID
	}
	catA := newCatalog("PgCatA")
	catB := newCatalog("PgCatB")

	requester, err := client.User.Create().
		SetUsername("pg-cat-req-" + srUID()).
		SetEmail("pg-cat-req-" + srUID() + "@example.com").
		SetName("Pg Catalog Requester").
		SetPasswordHash("hash").
		SetRole("agent").
		SetDepartment("IT").
		SetActive(true).
		SetTenantID(tenantA.ID).
		Save(ctx)
	require.NoError(t, err)

	mkApprover := func(tag string) int {
		u, uerr := client.User.Create().
			SetUsername("pg-cat-" + tag + "-" + srUID()).
			SetEmail("pg-cat-" + tag + "-" + srUID() + "@example.com").
			SetName("Pg Catalog " + tag).
			SetPasswordHash("hash").
			SetRole("manager").
			SetDepartment("IT").
			SetActive(true).
			SetTenantID(tenantA.ID).
			Save(ctx)
		require.NoError(t, uerr)
		return u.ID
	}
	approverA := mkApprover("apprA")
	approverB := mkApprover("apprB")

	mkChain := func(name string, tenantID, approverID int) int {
		chain, cerr := client.ApprovalChain.Create().
			SetName(name).
			SetEntityType("service_request").
			SetStatus("active").
			SetTenantID(tenantID).
			SetChain([]schema.ApprovalChainStep{{
				Level: 1, ApproverID: approverID, Name: "一级审批", IsRequired: true,
			}}).
			Save(ctx)
		require.NoError(t, cerr)
		return chain.ID
	}
	chainA := mkChain("PgChainA-"+srUID(), tenantA.ID, approverA)
	chainB := mkChain("PgChainB-"+srUID(), tenantA.ID, approverB)
	chainOtherTenant := mkChain("PgChainOther-"+srUID(), tenantB.ID, approverB)

	// 1) 跨租户审批链绑定在真实 PG 上被拒绝。
	otherChainID := chainOtherTenant
	_, err = scSvc.Update(ctx, tenantA.ID, catA, &service_catalog.CatalogPatch{ApprovalChainID: &otherChainID})
	require.Error(t, err, "跨租户审批链绑定必须被拒绝")
	require.Contains(t, err.Error(), "租户")

	// 2) 绑定各自专属审批链成功，且回显一致（数据库写入与 API 回显一致）。
	bind := func(catalogID, chainID int) {
		t.Helper()
		id := chainID
		_, uerr := scSvc.Update(ctx, tenantA.ID, catalogID, &service_catalog.CatalogPatch{ApprovalChainID: &id})
		require.NoError(t, uerr)
		got, gerr := scSvc.Get(ctx, tenantA.ID, catalogID)
		require.NoError(t, gerr)
		require.Equal(t, chainID, got.ApprovalChainID, "绑定后回读必须一致")
	}
	bind(catA, chainA)
	bind(catB, chainB)

	// 3) 两个目录提交服务申请，审批人分别来自各自链。
	repo := NewEntRepository(client)
	cmdbRepo := cmdb.NewEntRepository(client)
	resolver := service.NewApprovalChainService(client, logger)
	svc := newTestService(repo, scRepo, cmdbRepo, client, logger, resolver)

	submit := func(catalogID int) int {
		t.Helper()
		created, cerr := svc.Create(ctx, tenantA.ID, requester.ID, catalogID, &ServiceRequest{
			Title:              "PG catalog policy " + srUID(),
			Reason:             "verify",
			ComplianceAck:      true,
			DataClassification: "internal",
			ExpireAt:           ptrTime(time.Now().Add(72 * time.Hour)),
		})
		require.NoError(t, cerr)
		return created.ID
	}

	reqA := submit(catA)
	reqB := submit(catB)

	appsA, err := client.ServiceRequestApproval.Query().
		Where(servicerequestapproval.ServiceRequestIDEQ(reqA)).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, appsA, 1)
	require.Equal(t, []interface{}{float64(approverA)}, appsA[0].Node["approver_ids"],
		"目录 A 必须由 chainA 的审批人审批")

	appsB, err := client.ServiceRequestApproval.Query().
		Where(servicerequestapproval.ServiceRequestIDEQ(reqB)).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, appsB, 1)
	require.Equal(t, []interface{}{float64(approverB)}, appsB[0].Node["approver_ids"],
		"目录 B 必须由 chainB 的审批人审批")

	// 4) 列存在性：ent Schema.Create 在真实 PG 上建出了 approval_chain_id 列。
	// 证据：步骤 2 已证明「绑定后回读得到 chainID」——若列不存在，ent 的
	// SetApprovalChainID / 字段扫描都会直接报错，回读不可能拿到值。
	// 这里再补一条写入侧断言：把绑定清零后回读必须是 0（可空列在 PG 上语义正确）。
	zero := 0
	_, uerr := scSvc.Update(ctx, tenantA.ID, catA, &service_catalog.CatalogPatch{ApprovalChainID: &zero})
	require.NoError(t, uerr)
	cleared, cerr := scSvc.Get(ctx, tenantA.ID, catA)
	require.NoError(t, cerr)
	require.Equal(t, 0, cleared.ApprovalChainID, "清除绑定后 PG 回读必须是 0")
	_ = suffix
}

// ptrTime 返回时间指针（测试用）。
func ptrTime(t time.Time) *time.Time { return &t }
