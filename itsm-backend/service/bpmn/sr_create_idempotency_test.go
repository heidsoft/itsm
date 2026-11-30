package bpmn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/servicerequest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

var srCreateTestDBCounter int64

// srCreateTestSetup 建一个真实 ent SQLite（带 request_key 唯一索引），返回 handler 与独立 DSN。
func srCreateTestSetup(t *testing.T) (*ServiceRequestServiceTaskHandler, string) {
	t.Helper()
	dsn := fmt.Sprintf("file:sr_create_idem_%d?mode=memory&cache=shared&_fk=1&_busy_timeout=10000",
		atomic.AddInt64(&srCreateTestDBCounter, 1))
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	return NewServiceRequestServiceTaskHandler(client, zaptest.NewLogger(t).Sugar()), dsn
}

// srCreateVars 构造一次 BPMN create_request 的变量快照；idempotencyKey 为空表示旧调用（无命令层）。
func srCreateVars(tenantID, requesterID int, idempotencyKey string) map[string]interface{} {
	vars := map[string]interface{}{
		"action":       "create_request",
		"title":        "BPMN 幂等申请",
		"catalog_id":   7,
		"requester_id": requesterID,
		"reason":       "测试重放语义",
		"tenant_id":    tenantID,
	}
	if idempotencyKey != "" {
		vars["_idempotencyKey"] = idempotencyKey
	}
	return vars
}

func srCreateCtx(tenantID int) context.Context {
	return context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
}

func srCountForTenant(t *testing.T, handler *ServiceRequestServiceTaskHandler, tenantID int) int {
	t.Helper()
	n, err := handler.client.ServiceRequest.Query().Where(servicerequest.TenantIDEQ(tenantID)).Count(context.Background())
	require.NoError(t, err)
	return n
}

// TestSRCreateReplayUsesSameRequest 根因行为：命令层崩溃重放同一 _idempotencyKey，
// 必须只落一条 SR，两次 Execute 返回同一个 request_id（下游审批/履约作用于同一条申请）。
func TestSRCreateReplayUsesSameRequest(t *testing.T) {
	handler, _ := srCreateTestSetup(t)
	ctx := srCreateCtx(11)
	vars := srCreateVars(11, 101, "11:workflow.service_task:55:create_sr_node:1")

	first, err := handler.Execute(ctx, nil, vars)
	require.NoError(t, err)
	require.NotNil(t, first)
	firstID, ok := first.OutputVars["request_id"].(int)
	require.True(t, ok, "request_id 必须是 int，实际 %T", first.OutputVars["request_id"])

	// 重放使用全新的变量 map，模拟 worker 重启后从实例重新注入同名同值键。
	second, err := handler.Execute(ctx, nil, srCreateVars(11, 101, "11:workflow.service_task:55:create_sr_node:1"))
	require.NoError(t, err)
	require.NotNil(t, second)
	require.Equal(t, firstID, second.OutputVars["request_id"], "重放必须复用同一条 SR 的 ID")
	require.Contains(t, second.Message, "已存在")

	require.Equal(t, 1, srCountForTenant(t, handler, 11), "重放后只能有一条 SR")

	stored, err := handler.client.ServiceRequest.Query().Only(context.Background())
	require.NoError(t, err)
	require.NotNil(t, stored.RequestKey)
	require.Equal(t, "bpmn:11:workflow.service_task:55:create_sr_node:1", *stored.RequestKey,
		"幂等键必须带 bpmn: 命名空间，与客户端 requestId 分区")
}

// TestSRCreateDifferentKeysCreateDistinctRequests 不同 occurrence / 不同节点是不同的合法建单。
func TestSRCreateDifferentKeysCreateDistinctRequests(t *testing.T) {
	handler, _ := srCreateTestSetup(t)
	ctx := srCreateCtx(12)

	first, err := handler.Execute(ctx, nil, srCreateVars(12, 102, "12:workflow.service_task:60:create_sr_node:1"))
	require.NoError(t, err)
	second, err := handler.Execute(ctx, nil, srCreateVars(12, 102, "12:workflow.service_task:60:create_sr_node:2"))
	require.NoError(t, err)
	require.NotEqual(t, first.OutputVars["request_id"], second.OutputVars["request_id"])
	require.Equal(t, 2, srCountForTenant(t, handler, 12))
}

// TestSRCreateKeyIsolatedAcrossTenantAndRequester 唯一键含 tenant+requester：
// 跨租户/跨申请人同键各自独立创建；且跨租户申请不能读到对方的 SR。
func TestSRCreateKeyIsolatedAcrossTenantAndRequester(t *testing.T) {
	handler, _ := srCreateTestSetup(t)
	key := "21:workflow.service_task:70:create_sr_node:1"

	first, err := handler.Execute(srCreateCtx(21), nil, srCreateVars(21, 201, key))
	require.NoError(t, err)
	// 第二租户：context 租户与变量一致，键串相同也必须独立建单。
	crossTenant, err := handler.Execute(srCreateCtx(22), nil, srCreateVars(22, 201, key))
	require.NoError(t, err)
	require.NotEqual(t, first.OutputVars["request_id"], crossTenant.OutputVars["request_id"],
		"跨租户同键必须独立建单")
	// 同租户不同申请人：唯一键含 requester_id。
	crossRequester, err := handler.Execute(srCreateCtx(21), nil, srCreateVars(21, 202, key))
	require.NoError(t, err)
	require.NotEqual(t, first.OutputVars["request_id"], crossRequester.OutputVars["request_id"],
		"跨申请人同键必须独立建单")

	require.Equal(t, 2, srCountForTenant(t, handler, 21))
	require.Equal(t, 1, srCountForTenant(t, handler, 22))
}

// TestSRCreateTenantMismatchStillRejected 幂等不能削弱既有跨租户守卫。
func TestSRCreateTenantMismatchStillRejected(t *testing.T) {
	handler, _ := srCreateTestSetup(t)
	vars := srCreateVars(31, 301, "31:workflow.service_task:80:create_sr_node:1")
	vars["tenant_id"] = 99 // 流程变量伪造为另一租户

	_, err := handler.Execute(srCreateCtx(31), nil, vars)
	require.Error(t, err)
	require.Contains(t, err.Error(), "冲突")
	require.Equal(t, 0, srCountForTenant(t, handler, 31))
}

// TestSRCreateWithoutCommandKeyKeepsLegacyBehavior 没有 durable command 键的旧调用逐字不变：两次两行。
func TestSRCreateWithoutCommandKeyKeepsLegacyBehavior(t *testing.T) {
	handler, _ := srCreateTestSetup(t)
	ctx := srCreateCtx(41)

	first, err := handler.Execute(ctx, nil, srCreateVars(41, 401, ""))
	require.NoError(t, err)
	second, err := handler.Execute(ctx, nil, srCreateVars(41, 401, ""))
	require.NoError(t, err)
	require.NotEqual(t, first.OutputVars["request_id"], second.OutputVars["request_id"])
	require.Equal(t, 2, srCountForTenant(t, handler, 41))
}

// TestSRCreateLongKeyIsStable 超长幂等键按 sha256 确定性截断，仍可重放复用且不超 schema 长度。
func TestSRCreateLongKeyIsStable(t *testing.T) {
	handler, _ := srCreateTestSetup(t)
	ctx := srCreateCtx(61)
	longKey := "61:workflow.service_task:" + strings.Repeat("x", 200) + ":create_sr_node:1"

	first, err := handler.Execute(ctx, nil, srCreateVars(61, 601, longKey))
	require.NoError(t, err)
	second, err := handler.Execute(ctx, nil, srCreateVars(61, 601, longKey))
	require.NoError(t, err)
	require.Equal(t, first.OutputVars["request_id"], second.OutputVars["request_id"])
	require.Equal(t, 1, srCountForTenant(t, handler, 61))

	stored, err := handler.client.ServiceRequest.Query().Only(context.Background())
	require.NoError(t, err)
	require.NotNil(t, stored.RequestKey)
	require.LessOrEqual(t, len(*stored.RequestKey), maxBPMNRequestKeyLen)
	sum := sha256.Sum256([]byte(longKey))
	require.Equal(t, bpmnRequestKeyPrefix+hex.EncodeToString(sum[:]), *stored.RequestKey)
}

// TestBPMNRequestKeyNilWithoutCommandKey 派生函数单元测试：空键返回 nil，不污染存量语义。
func TestBPMNRequestKeyNilWithoutCommandKey(t *testing.T) {
	require.Nil(t, bpmnRequestKey(map[string]interface{}{"action": "create_request"}))
	require.Nil(t, bpmnRequestKey(map[string]interface{}{"_idempotencyKey": ""}))
	require.Nil(t, bpmnRequestKey(map[string]interface{}{"_idempotencyKey": 12345}))
	key := bpmnRequestKey(map[string]interface{}{"_idempotencyKey": "abc"})
	require.NotNil(t, key)
	require.Equal(t, "bpmn:abc", *key)
}

// TestSRCreateConstraintConflictReusesWinner 确定性强制走唯一约束兜底分支：
// 用 ent hook 在 handler 的第一次 INSERT 到达数据库前，抢先写入同一 (tenant, requester, key) 的行，
// 使 handler 的 INSERT 必定撞唯一约束。此时必须回查到抢先行并返回同一个 ID，而不是报错重试。
// 这排除了并发测试依赖调度时序的假绿：无论 goroutine 如何调度，本例恒走冲突回查。
func TestSRCreateConstraintConflictReusesWinner(t *testing.T) {
	handler, _ := srCreateTestSetup(t)
	ctx := srCreateCtx(81)
	rawKey := "81:workflow.service_task:110:create_sr_node:1"
	expectedKey := "bpmn:" + rawKey

	// 相位机确保：抢先行真实落库（phase=1 放行自身），handler 的原始 INSERT 也真实执行并撞约束
	// （phase=2 放行），避免 hook 短路掉 handler 的 INSERT 造成假绿。
	const (
		phaseNone    = iota
		phaseSeeding // 抢先写入进行中，放行抢先行的 INSERT
		phaseSeeded  // 抢先行已落库，放行 handler 的原始 INSERT（必撞唯一约束）
	)
	var phase int32
	var winnerID int
	handler.client.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if m.Type() == "ServiceRequest" && m.Op().Is(ent.OpCreate) && atomic.LoadInt32(&phase) == phaseNone {
				atomic.StoreInt32(&phase, phaseSeeding)
				sr, err := handler.client.ServiceRequest.Create().
					SetTenantID(81).SetCatalogID(7).SetRequesterID(801).
					SetStatus("submitted").SetTitle("并发赢家").SetRequestKey(expectedKey).Save(ctx)
				if err == nil {
					winnerID = sr.ID
				}
				atomic.StoreInt32(&phase, phaseSeeded)
				if err != nil {
					return nil, err
				}
				// 不短路：继续走 next.Mutate 让 handler 的原始 INSERT 真正撞约束。
			}
			return next.Mutate(ctx, m)
		})
	})

	result, err := handler.Execute(ctx, nil, srCreateVars(81, 801, rawKey))
	require.NoError(t, err, "约束冲突必须走回查复用，不得报错")
	require.NotNil(t, result)
	require.NotZero(t, winnerID, "hook 抢先行必须成功创建")
	require.Equal(t, winnerID, result.OutputVars["request_id"],
		"约束冲突后必须回查复用赢家写入的同一条 SR")
	require.Equal(t, 1, srCountForTenant(t, handler, 81), "冲突回查后只能有一条 SR")
}
