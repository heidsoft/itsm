package change

// 本文件锁定状态转换的两类语义契约：
//   1. 并发安全：多个请求同时推进同一变更状态时，恰好一个成功，
//      其余必须收到 ErrConcurrentModification（而非全部返回 200）。
//   2. 错误分类：业务规则拒绝（状态机非法 / 非审批人 / 记录不存在）
//      必须可与系统内部故障区分，以便 HTTP 层映射为 409/403/404 而非 500。
//
// TransitionStatus 若走「读状态 → 校验 → 写状态」的非原子流程，并发请求会同时读到同一
// 旧状态并各自写入成功；失败统一包装为 500 时，客户端也无法区分"重试"与"故障"。

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"itsm-backend/common"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// newTransitionTestService 构造一个仅依赖 mock 仓储的服务实例。
// entClient 传 nil 时不会装配 BPMN 审批桥接，审批走纯业务路径，
// 便于隔离验证状态机与并发语义本身。
func newTransitionTestService(t *testing.T) (*Service, *mockRepository) {
	t.Helper()
	repo := newMockRepository()
	return newTestService(repo, nil, zaptest.NewLogger(t).Sugar(), nil), repo
}

// seedPendingChange 创建一个处于 pending 且指定用户为待办审批人的变更。
// dc5fbf97 契约：审批人校验数据源 = 审批链成员资格（ApprovalChain），
// 审批决定从 ProcessApprovalDecision 读取；ApprovalRecord 仅作为业务侧快照保留。
func seedPendingChange(t *testing.T, repo *mockRepository, tenantID, approverID int) *Change {
	t.Helper()
	c := createTestChange(repo, tenantID, approverID+1000)
	c.Status = "pending"
	_, err := repo.CreateApprovalRecord(context.Background(), &ApprovalRecord{
		ChangeID:   c.ID,
		ApproverID: approverID,
		Status:     "pending",
	})
	require.NoError(t, err)
	// 审批链必须包含待办审批人，否则 isApprover 校验会误拒（→403）
	require.NoError(t, repo.ReplaceApprovalChain(context.Background(), c.ID, tenantID, []*ApprovalChain{{
		ID: 1, ChangeID: c.ID, TenantID: tenantID, Level: 1,
		ApproverID: approverID, Role: "approver", Status: "pending",
		IsRequired: true, ApprovalType: "serial", Threshold: 1,
		CreatedAt: time.Now(),
	}}))
	return c
}

// TestTransitionStatus_ConcurrentApprovals_ExactlyOneWins 并发审批必须只有一个成功。
// TOCTOU 竞态下 10 个并发请求会有多个返回成功，客户端与审计无法判断谁真正推进了状态。
func TestTransitionStatus_ConcurrentApprovals_ExactlyOneWins(t *testing.T) {
	svc, repo := newTransitionTestService(t)
	ctx := context.Background()
	const (
		tenantID   = 1
		approverID = 100
		workers    = 10
	)
	c := seedPendingChange(t, repo, tenantID, approverID)

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		succeeded int
		conflicts int
		otherErrs []error
	)

	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start // 尽量同时发起，放大竞态窗口
			_, err := svc.TransitionStatus(ctx, c.ID, tenantID, approverID, "approved", "并发审批", "agent")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, ErrConcurrentModification):
				// 抢先者已提交：CAS 谓词未命中，或审批记录已被消费 → 兜底拦截
				conflicts++
			case errors.Is(err, ErrInvalidTransition):
				// 落后者读到终态 approved，状态机先于 CAS 拦截
				conflicts++
			default:
				otherErrs = append(otherErrs, err)
			}
		}()
	}
	close(start)
	wg.Wait()

	assert.Empty(t, otherErrs, "除并发冲突外不应出现其他错误")
	assert.Equal(t, 1, succeeded, "并发审批必须恰好一个成功（乐观锁生效）")
	assert.Equal(t, workers-1, conflicts, "其余请求必须收到并发冲突错误")
}

// TestTransitionStatus_RepeatedApproval_Rejected 同一状态重复推进第二次必须被拒，
// 保证串行场景下的幂等语义与并发场景一致。
func TestTransitionStatus_RepeatedApproval_Rejected(t *testing.T) {
	svc, repo := newTransitionTestService(t)
	ctx := context.Background()
	const tenantID, approverID = 1, 101
	c := seedPendingChange(t, repo, tenantID, approverID)

	updated, err := svc.TransitionStatus(ctx, c.ID, tenantID, approverID, "approved", "同意", "agent")
	require.NoError(t, err)
	assert.Equal(t, "approved", updated.Status)

	_, err = svc.TransitionStatus(ctx, c.ID, tenantID, approverID, "approved", "重复审批", "agent")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrInvalidTransition) || errors.Is(err, ErrConcurrentModification),
		"重复审批应被识别为状态机非法或并发冲突，实际: %v", err)
}

// TestTransitionStatus_InvalidTransition_IsSentinel 状态机不允许的转换必须返回哨兵错误，
// 以便 HTTP 层映射为 409 而不是 500。
func TestTransitionStatus_InvalidTransition_IsSentinel(t *testing.T) {
	svc, repo := newTransitionTestService(t)
	ctx := context.Background()
	const tenantID, approverID = 1, 102
	c := createTestChange(repo, tenantID, approverID)
	c.Status = "draft" // draft → completed 非状态机允许的边

	_, err := svc.TransitionStatus(ctx, c.ID, tenantID, approverID, "completed", "越级推进", "agent")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrInvalidTransition),
		"非法状态转换必须返回 ErrInvalidTransition，实际: %v", err)
}

// TestTransitionStatus_NotApprover_IsSentinel 非审批人执行审批必须返回哨兵错误（→403），
// 且不得改变变更状态。
func TestTransitionStatus_NotApprover_IsSentinel(t *testing.T) {
	svc, repo := newTransitionTestService(t)
	ctx := context.Background()
	const tenantID, realApprover, intruder = 1, 103, 999
	c := seedPendingChange(t, repo, tenantID, realApprover)

	_, err := svc.TransitionStatus(ctx, c.ID, tenantID, intruder, "approved", "非审批人尝试审批", "agent")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrNotApprover),
		"非审批人必须返回 ErrNotApprover，实际: %v", err)

	got, getErr := repo.Get(ctx, c.ID, tenantID)
	require.NoError(t, getErr)
	assert.Equal(t, "pending", got.Status, "越权审批不得改变变更状态")
}

// TestTransitionStatus_NotFound_IsSentinel 记录不存在或跨租户访问必须返回哨兵错误（→404）。
func TestTransitionStatus_NotFound_IsSentinel(t *testing.T) {
	svc, repo := newTransitionTestService(t)
	ctx := context.Background()
	c := createTestChange(repo, 1, 104)
	c.Status = "pending"

	_, err := svc.TransitionStatus(ctx, c.ID, 9999, 104, "approved", "跨租户审批", "agent")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrChangeNotFound),
		"跨租户/不存在的变更必须返回 ErrChangeNotFound，实际: %v", err)
}

// TestUpdateStatusCAS_OnlyMatchesExpectedStatus 直接验证 CAS 原语：
// 期望状态不匹配时不得写入。
func TestUpdateStatusCAS_OnlyMatchesExpectedStatus(t *testing.T) {
	repo := newMockRepository()
	ctx := context.Background()
	c := createTestChange(repo, 1, 105)
	c.Status = "pending"

	ok, err := repo.UpdateStatusCAS(ctx, c.ID, 1, "approved", "completed")
	require.NoError(t, err)
	assert.False(t, ok, "期望状态不匹配时 CAS 必须失败")

	got, _ := repo.Get(ctx, c.ID, 1)
	assert.Equal(t, "pending", got.Status, "失败的 CAS 不得修改状态")

	ok, err = repo.UpdateStatusCAS(ctx, c.ID, 1, "pending", "approved")
	require.NoError(t, err)
	assert.True(t, ok, "期望状态匹配时 CAS 必须成功")

	got, _ = repo.Get(ctx, c.ID, 1)
	assert.Equal(t, "approved", got.Status)
}

// TestUpdateStatusCAS_TenantIsolated CAS 必须带租户谓词，防止跨租户状态推进。
func TestUpdateStatusCAS_TenantIsolated(t *testing.T) {
	repo := newMockRepository()
	ctx := context.Background()
	c := createTestChange(repo, 1, 106)
	c.Status = "pending"

	ok, err := repo.UpdateStatusCAS(ctx, c.ID, 2, "pending", "approved")
	require.NoError(t, err)
	assert.False(t, ok, "跨租户的 CAS 必须失败")

	got, _ := repo.Get(ctx, c.ID, 1)
	assert.Equal(t, "pending", got.Status, "跨租户 CAS 不得修改状态")
}

// 保证 time 包被使用（seedPendingChange 中 CreatedAt 依赖），避免导入被误删。
var _ = time.Now

// TestTransitionStatus_NonApproval_RowLevelGuard 锁定 P2 #27 行级守卫：
// schedule/start/complete/close/cancel 走 change:write RBAC，但非 owner
// 普通角色操作他入变更单必须 403 Forbidden AppError；owner 放行；
// rollback 因属授权动作（独立 change:rollback RBAC）排除在行级守卫外。
func TestTransitionStatus_NonApproval_RowLevelGuard(t *testing.T) {
	svc, repo := newTransitionTestService(t)
	ctx := context.Background()
	const tenantID, ownerID = 1, 201

	t.Run("非owner普通角色_schedule被拒403", func(t *testing.T) {
		c := createTestChange(repo, tenantID, ownerID)
		c.Status = "pending"
		_, err := svc.TransitionStatus(ctx, c.ID, tenantID, 999, "scheduled", "", "agent")
		require.Error(t, err)
		var appErr *common.AppError
		require.ErrorAs(t, err, &appErr)
		assert.Equal(t, common.ErrCodeForbidden, appErr.Code)
		assert.Contains(t, appErr.Message, "仅创建人、受理人或管理员")
	})

	t.Run("owner_schedule放行", func(t *testing.T) {
		// 非终态路径不走 ent 事务（mock 场景可用）。pending→scheduled 状态机
		// 不允许，先造 approved 状态变更，owner（agent）走 approved→scheduled。
		c := createTestChange(repo, tenantID, ownerID)
		c.Status = "approved"
		updated, err := svc.TransitionStatus(ctx, c.ID, tenantID, ownerID, "scheduled", "", "agent")
		require.NoError(t, err)
		assert.Equal(t, "scheduled", updated.Status)
	})

	t.Run("非owner_rollback不触发行级守卫", func(t *testing.T) {
		// 陌生人 + agent 对他人变更 rollback：守卫必须放行（授权动作，独立
		// change:rollback RBAC 门禁），错误若出现只能是状态机/事务层语义而非 403。
		// mock 无 entClient 时终态收口会 nil panic，故仅验证 draft 状态下
		// rolled_back 被状态机拒绝（ErrInvalidTransition）而非 403 AppError。
		c := createTestChange(repo, tenantID, ownerID)
		c.Status = "draft"
		_, err := svc.TransitionStatus(ctx, c.ID, tenantID, 999, "rolled_back", "", "agent")
		require.Error(t, err)
		var appErr *common.AppError
		assert.NotErrorAs(t, err, &appErr, "rollback 不得触发行级守卫 403")
		assert.True(t, errors.Is(err, ErrInvalidTransition),
			"draft→rolled_back 应被状态机拒绝, 实际: %v", err)
	})
}

func TestTransitionStatus_RejectsCreatorOnLegacyApprovalChain(t *testing.T) {
	svc, repo := newTransitionTestService(t)
	c := seedPendingChange(t, repo, 1, 101)
	c.CreatedBy = 101
	_, err := svc.TransitionStatus(context.Background(), c.ID, 1, 101, "approved", "不能自审", "admin")
	require.ErrorIs(t, err, ErrNotApprover)
	require.Equal(t, "pending", c.Status)
}
