package service_request

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/servicerequest"
)

// openIdemPG 打开真实 PostgreSQL（ITSM_SR_IDEM_DSN），未设置则跳过。
// 用独立测试库，避免污染其他 PG 集成测试的 schema。
func openIdemPG(t *testing.T) *ent.Client {
	t.Helper()
	dsn := os.Getenv("ITSM_SR_IDEM_DSN")
	if dsn == "" {
		t.Skip("ITSM_SR_IDEM_DSN not set, skipping real-PostgreSQL idempotency test")
	}
	client := enttest.Open(t, "postgres", dsn)
	return client
}

// TestPostgres_IdempotencyUniqueConstraint 在真实 PostgreSQL 上验证三个 PG 特有语义：
//  1. ent Schema.Create 建出 (tenant_id, requester_id, request_key) 唯一索引；
//  2. 多行 request_key=NULL 不冲突（存量数据兼容，加索引不需要回填）；
//  3. 相同 (tenant, requester, key) 第二次插入撞唯一约束，且回滚事务后回查能拿到同一行
//     ——这是 repository 幂等兜底在 PG 25P02 语义下成立的关键证据（SQLite 可能假绿）。
func TestPostgres_IdempotencyUniqueConstraint(t *testing.T) {
	client := openIdemPG(t)
	ctx := context.Background()

	// 清空本测试用的表（独立测试库，可安全 TRUNCATE）。
	_, err := client.ServiceRequest.Delete().Exec(ctx)
	require.NoError(t, err)

	expire := time.Now().Add(72 * time.Hour)
	key := "pg-idem-key"
	base := func(k *string) *ent.ServiceRequestCreate {
		c := client.ServiceRequest.Create().
			SetTenantID(1).SetCatalogID(1).SetRequesterID(1).
			SetStatus(SRStatusSubmitted).SetComplianceAck(true).
			SetDataClassification("internal").SetExpireAt(expire).SetTitle("PG idem").
			SetNillableRequestKey(k)
		return c
	}

	// 1) 第一次插入带 key，成功。
	first, err := base(&key).Save(ctx)
	require.NoError(t, err)

	// 2) 第二次同 key 在 PG 下撞唯一约束（23505 → ent.IsConstraintError）。
	_, err = base(&key).Save(ctx)
	require.Error(t, err)
	require.True(t, ent.IsConstraintError(err), "期望唯一约束错误，实际: %v", err)

	// 3) 回滚一个已 aborted 的事务后，从事务外回查能拿到同一行（repository 兜底的实际路径）。
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	_, err = tx.ServiceRequest.Create().
		SetTenantID(1).SetCatalogID(1).SetRequesterID(1).
		SetStatus(SRStatusSubmitted).SetRequestKey(key).Save(ctx)
	require.Error(t, err)
	_ = tx.Rollback()

	repo := NewEntRepository(client)
	found, err := repo.GetByRequestKey(ctx, 1, 1, key)
	require.NoError(t, err)
	require.NotNil(t, found)
	require.Equal(t, first.ID, found.ID, "PG 下回查应拿到第一次写入的同一行")

	// 4) 多行 NULL 不冲突（存量兼容）。
	_, err = base(nil).Save(ctx)
	require.NoError(t, err)
	_, err = base(nil).Save(ctx)
	require.NoError(t, err)
	nullCount, err := client.ServiceRequest.Query().
		Where(servicerequest.TenantIDEQ(1), servicerequest.RequestKeyIsNil()).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, nullCount, "PG UNIQUE 下多个 NULL 应共存")

	// 5) 跨申请人同 key 独立创建。
	_, err = client.ServiceRequest.Create().
		SetTenantID(1).SetCatalogID(1).SetRequesterID(2).
		SetStatus(SRStatusSubmitted).SetRequestKey(key).Save(ctx)
	require.NoError(t, err)
	crossCount, err := client.ServiceRequest.Query().
		Where(servicerequest.RequestKeyEQ(key)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, crossCount, "不同 requester 同 key 应各自独立")

	fmt.Fprintln(os.Stderr, "[PG] idempotency unique constraint + null compatibility + rollback lookup verified")
}
