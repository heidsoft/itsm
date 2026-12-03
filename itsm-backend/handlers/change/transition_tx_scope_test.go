package change

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"itsm-backend/database"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 事务自锁回归锁（变更审批路径）。
//
// 根因（2026-12-03 实测）：TransitionStatus 原先在「审批人校验」之前就
// BeginWorkflowTx，随后校验块里的 s.repo.GetApprovalChain（原生 SQL）、
// GetBPMNApprovalDecisions（全局 entClient）、s.repo.Get（仓储 client）全部
// 走事务外句柄 —— 事务持有一条连接、这些读再要第二条。池=1 时永久阻塞；
// 池=25 时并发审批把池占死（与 service_request 仓储 Create 的约束冲突回查同源）。
//
// 修法：只读校验全部完成后才开事务，并把审批链快照复用到会签门禁。
// 该用例把池压到 1，让「多要一条连接」变成确定性超时。
// 反向验证：把 tx 开启位置挪回审批人校验之前，本用例 10s 超时失败。
func TestTransitionStatus_ApprovalDoesNotSelfLockWithSingleConnection(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	approver := mkChangeUser(t, client, tenantID, "manager")
	creator := mkChangeUser(t, client, tenantID, "end_user")
	changeID := mkChangeDraft(t, client, tenantID, creator)
	plan := []ApprovalLevelPlan{{
		Level: 1, ApprovalType: "serial", Threshold: 1, Required: true,
		ApproverIDs: []int{approver},
	}}
	require.NoError(t, svc.repo.SubmitForApproval(ctx, changeID, tenantID, plan, "submit"))
	require.Equal(t, "pending", queryChangeStatus(t, client, changeID))

	// 自锁的充分条件：池里只有一条连接。种子数据已就绪，此后压池不影响准备步骤。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() {
		db.SetMaxOpenConns(0)
		db.SetMaxIdleConns(2)
	})

	done := make(chan error, 1)
	go func() {
		_, err := svc.TransitionStatus(ctx, changeID, tenantID, approver, "approved", "同意", "manager")
		done <- err
	}()

	select {
	case err := <-done:
		require.NoError(t, err, "单连接池下审批必须正常完成")
		assert.Equal(t, "approved", queryChangeStatus(t, client, changeID))
	case <-time.After(10 * time.Second):
		t.Fatalf("单连接池下审批 10s 未返回：事务开启后又向池里要了第二条连接（自锁）")
	}
}

// poolChainGuardRepo 装饰真实 EntRepository，用来证明审批链读取走的是事务句柄：
//   - GetApprovalChain（池路径）一旦被调用就计数并立刻报错；
//   - GetApprovalChainWithQuerier / BeginWorkflowTx（事务路径）透传给真实仓储。
//
// 这是「注入缺陷会不会仍然 PASS」的确定性接缝：把 service 改回
// s.repo.GetApprovalChain，本用例立即因 poolReads>0 失败，而不是等 10s 超时。
type poolChainGuardRepo struct {
	Repository
	inner     *EntRepository
	poolReads int32
}

func (r *poolChainGuardRepo) GetApprovalChain(ctx context.Context, changeID, tenantID int) ([]*ApprovalChain, error) {
	atomic.AddInt32(&r.poolReads, 1)
	return nil, errors.New("pool-based GetApprovalChain must not be called during approval transitions")
}

func (r *poolChainGuardRepo) GetApprovalChainWithQuerier(
	ctx context.Context, q database.SQLExecutor, changeID, tenantID int,
) ([]*ApprovalChain, error) {
	return r.inner.GetApprovalChainWithQuerier(ctx, q, changeID, tenantID)
}

func (r *poolChainGuardRepo) BeginWorkflowTx(ctx context.Context) (*WorkflowTx, error) {
	return r.inner.BeginWorkflowTx(ctx)
}

// 审批链读取必须走事务句柄，且整条审批路径只需要一条连接。
//
// 背景：R5 把 BeginWorkflowTx 推迟到只读校验之后，消除了「事务内跨句柄读」；
// 但审批链快照与事务之间仍有窗口——链被并发改写时，授权判定/会签求值基于
// 失效快照。R6 给审批链仓储加了 querier 参数，把读收进事务。
//
// 反向验证：把 TransitionStatus 里的 GetApprovalChainWithQuerier 改回
// s.repo.GetApprovalChain，poolReads 立刻 >0，本用例失败。
func TestTransitionStatus_ApprovalChainReadUsesTransactionHandle(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	guard := &poolChainGuardRepo{Repository: svc.repo, inner: svc.repo.(*EntRepository)}
	svc.repo = guard

	approver := mkChangeUser(t, client, tenantID, "manager")
	creator := mkChangeUser(t, client, tenantID, "end_user")
	changeID := mkChangeDraft(t, client, tenantID, creator)
	plan := []ApprovalLevelPlan{{
		Level: 1, ApprovalType: "serial", Threshold: 1, Required: true,
		ApproverIDs: []int{approver},
	}}
	require.NoError(t, svc.repo.SubmitForApproval(ctx, changeID, tenantID, plan, "submit"))
	require.Equal(t, "pending", queryChangeStatus(t, client, changeID))

	// 一条连接就够：若事务内还有任何跨句柄读，这里会直接挂死（或被 guard 拦下）。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() {
		db.SetMaxOpenConns(0)
		db.SetMaxIdleConns(2)
	})

	done := make(chan error, 1)
	go func() {
		_, err := svc.TransitionStatus(ctx, changeID, tenantID, approver, "approved", "同意", "manager")
		done <- err
	}()

	select {
	case err := <-done:
		require.NoError(t, err, "单连接池下审批必须正常完成")
		assert.Equal(t, "approved", queryChangeStatus(t, client, changeID))
		assert.Zero(t, atomic.LoadInt32(&guard.poolReads),
			"审批链必须用事务句柄读取，不能回退到池路径")
	case <-time.After(10 * time.Second):
		t.Fatalf("单连接池下审批 10s 未返回：事务内又向池里要了第二条连接（自锁）")
	}
}

// 非审批人的拒绝路径同样在事务内完成：授权判定失败后重读当前状态，
// 该重读必须走事务句柄（否则事务持连接再向池里要一条，池=1 时挂死）。
func TestTransitionStatus_NonApproverRejectionStaysOnTransactionHandle(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	guard := &poolChainGuardRepo{Repository: svc.repo, inner: svc.repo.(*EntRepository)}
	svc.repo = guard

	approver := mkChangeUser(t, client, tenantID, "manager")
	outsider := mkChangeUser(t, client, tenantID, "end_user")
	creator := mkChangeUser(t, client, tenantID, "agent")
	changeID := mkChangeDraft(t, client, tenantID, creator)
	plan := []ApprovalLevelPlan{{
		Level: 1, ApprovalType: "serial", Threshold: 1, Required: true,
		ApproverIDs: []int{approver},
	}}
	require.NoError(t, svc.repo.SubmitForApproval(ctx, changeID, tenantID, plan, "submit"))

	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() {
		db.SetMaxOpenConns(0)
		db.SetMaxIdleConns(2)
	})

	done := make(chan error, 1)
	go func() {
		_, err := svc.TransitionStatus(ctx, changeID, tenantID, outsider, "approved", "同意", "end_user")
		done <- err
	}()

	select {
	case err := <-done:
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrNotApprover)
		assert.Equal(t, "pending", queryChangeStatus(t, client, changeID))
		assert.Zero(t, atomic.LoadInt32(&guard.poolReads),
			"非审批人路径也不得回退到池路径读取审批链")
	case <-time.After(10 * time.Second):
		t.Fatalf("单连接池下拒绝路径 10s 未返回：授权判定后的状态重读走了池连接（自锁）")
	}
}
