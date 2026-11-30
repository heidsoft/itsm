package bpmn

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/servicerequest"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// TestPostgresBPMNSRCreateReplayIdempotent 在真实 PostgreSQL 上验证 BPMN 建单幂等的三件 PG 特有语义：
//  1. 唯一索引 (tenant, requester, request_key) 真存在，同键第二次 INSERT 会撞 23505；
//  2. 崩溃重放（串行同键 Execute）只落一行，返回同一 request_id；
//  3. 并发同键的赢家由唯一索引裁定，输家走「约束冲突后回查」而非报错重试。
//
// SQLite 内存库的并发会被串行化且 UNIQUE 行为与 PG 不完全一致，故必须有本测试兜底。
func TestPostgresBPMNSRCreateReplayIdempotent(t *testing.T) {
	dsn := os.Getenv("ITSM_BPMN_SR_IDEM_DSN")
	if dsn == "" {
		t.Skip("ITSM_BPMN_SR_IDEM_DSN not set, skipping real-PostgreSQL BPMN idempotency test")
	}
	client := enttest.Open(t, "postgres", dsn)
	defer client.Close()
	ctx := context.Background()
	_, err := client.ServiceRequest.Delete().Exec(ctx)
	require.NoError(t, err)

	// 1) 直接 INSERT 同一 (tenant, requester, bpmn:key) 必须撞 PG 唯一约束（23505）。
	key := "bpmn:71:workflow.service_task:100:create_sr_node:1"
	_, err = client.ServiceRequest.Create().
		SetTenantID(71).SetCatalogID(7).SetRequesterID(701).
		SetStatus("submitted").SetTitle("PG BPMN idem").SetRequestKey(key).Save(ctx)
	require.NoError(t, err)
	_, err = client.ServiceRequest.Create().
		SetTenantID(71).SetCatalogID(7).SetRequesterID(701).
		SetStatus("submitted").SetTitle("PG BPMN idem duplicate").SetRequestKey(key).Save(ctx)
	require.Error(t, err)
	require.True(t, ent.IsConstraintError(err), "PG 下期望唯一约束错误，实际: %v", err)

	// 2) 清空后由 handler 走真实链路：串行重放两次。
	_, err = client.ServiceRequest.Delete().Exec(ctx)
	require.NoError(t, err)
	handler := NewServiceRequestServiceTaskHandler(client, zaptest.NewLogger(t).Sugar())
	first, err := handler.Execute(srCreateCtx(71), nil, srCreateVars(71, 701, "71:workflow.service_task:100:create_sr_node:1"))
	require.NoError(t, err)
	second, err := handler.Execute(srCreateCtx(71), nil, srCreateVars(71, 701, "71:workflow.service_task:100:create_sr_node:1"))
	require.NoError(t, err)
	require.Equal(t, first.OutputVars["request_id"], second.OutputVars["request_id"])
	count, err := client.ServiceRequest.Query().Where(servicerequest.TenantIDEQ(71)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	// 3) 并发同键：PG 下多事务真实竞争，赢家由唯一索引裁定，输家走约束冲突回查。
	_, err = client.ServiceRequest.Delete().Exec(ctx)
	require.NoError(t, err)
	const n = 6
	ids := make([]int, n)
	errs := make([]error, n)
	start := make(chan struct{}) // 齐发屏障：确保 N 路同时过快速路径查询后竞争唯一索引。
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res, execErr := handler.Execute(srCreateCtx(72), nil, srCreateVars(72, 702, "72:workflow.service_task:101:create_sr_node:1"))
			errs[i] = execErr
			if res != nil {
				ids[i], _ = res.OutputVars["request_id"].(int)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 0; i < n; i++ {
		require.NoError(t, errs[i], "PG 并发执行 %d 不得报错", i)
		require.NotZero(t, ids[i])
		require.Equal(t, ids[0], ids[i], "PG 并发所有调用必须返回同一 SR ID")
	}
	count, err = client.ServiceRequest.Query().Where(servicerequest.TenantIDEQ(72)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count, "PG 并发同键只能落一行")

	fmt.Fprintln(os.Stderr, "[PG] bpmn create_request replay + concurrent idempotency verified")
}
