package on_call

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// QA-0303 Slice C：派单接线与超时升级（真实 PostgreSQL）。
//
// 覆盖契约 §2/§3 的两条关键不变量：
//  1. 派单成功即建 pending 回执；重复派单幂等（不产生第二条）
//  2. 超时未回执 → escalated；**迟到的人工确认不得改写 escalated 终态**
//
// 第 2 条是本域最容易漏的：调度器扫描与值班人点击确认是并发的两个动作，
// 若升级后 ack 还能成功，责任凭证就会被"确认"覆盖掉升级事实。
func TestAckDispatcher_Postgres(t *testing.T) {
	db, _ := ackTestDB(t)
	applyAckMigration(t, db)
	truncateAckTable(t, db)

	repo := NewAcknowledgementRepository(db)
	require.NotNil(t, repo)
	audit := &recordingAckAudit{}
	svc := NewAckService(repo, audit)
	require.NotNil(t, svc)
	dispatcher := NewAckDispatcher(svc)
	require.NotNil(t, dispatcher)

	ctx := context.Background()
	const tenantA = 9401
	const assignee = 7401

	t.Run("派单建立 pending 回执", func(t *testing.T) {
		truncateAckTable(t, db)
		ack, err := dispatcher.DispatchRecords(ctx, tenantA, AckTargetIncident, 901, assignee, "v1", "trace-901")
		require.NoError(t, err)
		require.NotNil(t, ack)
		require.Equal(t, AckStatusPending, ack.Status)
		require.Equal(t, assignee, ack.AssigneeID)
	})

	t.Run("重复派单幂等不产生第二条", func(t *testing.T) {
		truncateAckTable(t, db)
		first, err := dispatcher.DispatchRecords(ctx, tenantA, AckTargetIncident, 902, assignee, "v1", "trace-902")
		require.NoError(t, err)
		second, err := dispatcher.DispatchRecords(ctx, tenantA, AckTargetIncident, 902, assignee, "v1", "trace-902")
		require.NoError(t, err)
		require.Equal(t, first.ID, second.ID, "重复派单必须复用同一条回执")
	})

	t.Run("无责任人时不建回执", func(t *testing.T) {
		truncateAckTable(t, db)
		ack, err := dispatcher.DispatchRecords(ctx, tenantA, AckTargetIncident, 903, 0, "v1", "trace-903")
		require.NoError(t, err)
		require.Nil(t, ack, "没有责任人的派单建不出有意义的回执")
	})

	t.Run("超时未回执被升级为 escalated", func(t *testing.T) {
		truncateAckTable(t, db)
		ack, err := dispatcher.DispatchRecords(ctx, tenantA, AckTargetIncident, 904, assignee, "v1", "trace-904")
		require.NoError(t, err)
		// 把 created_at 拨到过去，模拟超过 ack 时限。
		_, err = db.Exec(`UPDATE on_call_acknowledgements SET created_at = NOW() - INTERVAL '2 hours' WHERE id = $1`, ack.ID)
		require.NoError(t, err)

		result, err := dispatcher.EscalateOverdue(ctx, tenantA, time.Hour, 100)
		require.NoError(t, err)
		require.GreaterOrEqual(t, result.Escalated, 1, "超时回执必须被升级")

		current, err := svc.Get(ctx, tenantA, ack.ID)
		require.NoError(t, err)
		require.Equal(t, AckStatusEscalated, current.Status)
	})

	t.Run("R79-2 升级审计失败不得留下半完成终态", func(t *testing.T) {
		truncateAckTable(t, db)
		failing := &recordingAckAudit{err: errors.New("audit sink down")}
		svcFail := NewAckService(repo, failing)
		dispatchFail := NewAckDispatcher(svcFail)
		require.NotNil(t, dispatchFail)
		ack, err := dispatchFail.DispatchRecords(ctx, tenantA, AckTargetIncident, 909, assignee, "v1", "trace-909")
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE on_call_acknowledgements SET created_at = NOW() - INTERVAL '2 hours' WHERE id = $1`, ack.ID)
		require.NoError(t, err)

		// 审计 sink 失败 → 升级动作必须整笔失败（worker 下一轮会重试）。
		_, err = dispatchFail.EscalateOverdue(ctx, tenantA, time.Hour, 100)
		require.Error(t, err, "升级审计失败必须让整次升级失败")

		current, err := svcFail.Get(ctx, tenantA, ack.ID)
		require.NoError(t, err)
		require.Equal(t, AckStatusPending, current.Status,
			"审计失败不得让升级停留在 escalated 终态（R79-2）")
		require.Equal(t, ack.Version, current.Version,
			"回滚后版本必须回到发起时刻")

		// sink 恢复后，同一 version 的升级必须能成功。
		good := &recordingAckAudit{}
		svcGood := NewAckService(repo, good)
		updated, err := svcGood.Escalate(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: ack.Version,
		}, "system_escalation")
		require.NoError(t, err)
		require.Equal(t, AckStatusEscalated, updated.Status)
		require.Len(t, good.entries, 1)
	})

	t.Run("迟到的人工确认不得改写 escalated 终态", func(t *testing.T) {
		truncateAckTable(t, db)
		ack, err := dispatcher.DispatchRecords(ctx, tenantA, AckTargetIncident, 905, assignee, "v1", "trace-905")
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE on_call_acknowledgements SET created_at = NOW() - INTERVAL '2 hours' WHERE id = $1`, ack.ID)
		require.NoError(t, err)

		_, err = dispatcher.EscalateOverdue(ctx, tenantA, time.Hour, 100)
		require.NoError(t, err)

		// 值班人事后点确认（用的是升级前的版本号）→ 必须被拒。
		_, err = svc.Acknowledge(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: ack.Version,
		}, "on_call_engineer")
		require.Error(t, err, "迟到确认不得把 escalated 改回 acknowledged")
		require.True(t, errors.Is(err, ErrAckTerminal), "期望 ErrAckTerminal，实得 %v", err)

		current, err := svc.Get(ctx, tenantA, ack.ID)
		require.NoError(t, err)
		require.Equal(t, AckStatusEscalated, current.Status, "终态必须保持 escalated")
	})

	t.Run("未超时的回执不被升级", func(t *testing.T) {
		truncateAckTable(t, db)
		ack, err := dispatcher.DispatchRecords(ctx, tenantA, AckTargetIncident, 906, assignee, "v1", "trace-906")
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE on_call_acknowledgements SET created_at = NOW() - INTERVAL '2 hours' WHERE id = $1`, ack.ID)
		require.NoError(t, err)
		// ack 时限设为 5 小时 → 2 小时前建的还没超时。
		result, err := dispatcher.EscalateOverdue(ctx, tenantA, 5*time.Hour, 100)
		require.NoError(t, err)
		require.Equal(t, 0, result.Escalated)
		current, err := svc.Get(ctx, tenantA, ack.ID)
		require.NoError(t, err)
		require.Equal(t, AckStatusPending, current.Status)
	})

	t.Run("已被人工确认的回执不被重复升级", func(t *testing.T) {
		truncateAckTable(t, db)
		ack, err := dispatcher.DispatchRecords(ctx, tenantA, AckTargetIncident, 907, assignee, "v1", "trace-907")
		require.NoError(t, err)
		_, err = svc.Acknowledge(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: ack.Version,
		}, "on_call_engineer")
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE on_call_acknowledgements SET created_at = NOW() - INTERVAL '2 hours' WHERE id = $1`, ack.ID)
		require.NoError(t, err)

		// 扫描器看到的是 acknowledged（不在 pending 列表里）→ 不该升级。
		result, err := dispatcher.EscalateOverdue(ctx, tenantA, time.Hour, 100)
		require.NoError(t, err)
		require.Equal(t, 0, result.Escalated)
		current, err := svc.Get(ctx, tenantA, ack.ID)
		require.NoError(t, err)
		require.Equal(t, AckStatusAcknowledged, current.Status)
	})

	t.Run("跨租户扫描不误伤他租户回执", func(t *testing.T) {
		truncateAckTable(t, db)
		const tenantB = 9402
		ack, err := dispatcher.DispatchRecords(ctx, tenantB, AckTargetIncident, 908, assignee, "v1", "trace-908")
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE on_call_acknowledgements SET created_at = NOW() - INTERVAL '2 hours' WHERE id = $1`, ack.ID)
		require.NoError(t, err)

		result, err := dispatcher.EscalateOverdue(ctx, tenantA, time.Hour, 100)
		require.NoError(t, err)
		require.Equal(t, 0, result.Escalated, "本租户扫描器不得升级他租户回执")
		current, err := svc.Get(ctx, tenantB, ack.ID)
		require.NoError(t, err)
		require.Equal(t, AckStatusPending, current.Status, "他租户回执不得被本租户扫描器升级")
	})
}

// workerFakeRepo 是不依赖 PG 的最小仓储，仅用于验证 RunEscalationWorker 的
// 调度语义：逐枚举租户、把超时回执推到 escalated、并在取消后干净退出。
type workerFakeRepo struct {
	mu     sync.Mutex
	listed []int
	ack    *Acknowledgement
}

func (r *workerFakeRepo) CreatePending(_ context.Context, _ AckInput) (*Acknowledgement, error) {
	return nil, ErrAckAlreadyExists
}

func (r *workerFakeRepo) Get(_ context.Context, tenantID, id int) (*Acknowledgement, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ack == nil || r.ack.ID != id || r.ack.TenantID != tenantID {
		return nil, ErrAckNotFound
	}
	cp := *r.ack
	return &cp, nil
}

func (r *workerFakeRepo) List(_ context.Context, tenantID int, status string, _ int) ([]*Acknowledgement, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listed = append(r.listed, tenantID)
	if r.ack != nil && r.ack.TenantID == tenantID && r.ack.Status == status {
		cp := *r.ack
		return []*Acknowledgement{&cp}, nil
	}
	return nil, nil
}

func (r *workerFakeRepo) Decide(_ context.Context, _ AckDecision, to string) (*Acknowledgement, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ack == nil || r.ack.Status != AckStatusPending {
		return nil, ErrAckTerminal
	}
	r.ack.Status = to
	r.ack.Version++
	cp := *r.ack
	return &cp, nil
}

// DecideWithAudit 在假仓储上保持与 Decide 相同的语义；worker 调度测试注入的
// svc 不带审计 sink，事务回调不会被执行。这里仍保留回调入口以证明接口一致。
func (r *workerFakeRepo) DecideWithAudit(ctx context.Context, d AckDecision, to string, audit func(tx *sql.Tx, updated *Acknowledgement) error) (*Acknowledgement, error) {
	updated, err := r.Decide(ctx, d, to)
	if err != nil {
		return nil, err
	}
	if audit != nil {
		if auditErr := audit(nil, updated); auditErr != nil {
			return nil, auditErr
		}
	}
	return updated, nil
}

// TestAckDispatcher_RunEscalationWorker 证明超时升级已接入可运行循环，
// 而不是只有一个没人调用的 EscalateOverdue 方法（"接口存在 ≠ 功能生效"）。
func TestAckDispatcher_RunEscalationWorker(t *testing.T) {
	repo := &workerFakeRepo{ack: &Acknowledgement{
		ID: 1, TenantID: 2001, TargetType: AckTargetIncident, TargetID: 7001,
		AssigneeID: 31, Status: AckStatusPending, Version: 1,
		CreatedAt: time.Now().Add(-2 * time.Hour),
	}}
	d := NewAckDispatcher(NewAckService(repo, nil))
	require.NotNil(t, d)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		d.RunEscalationWorker(ctx, func(context.Context) ([]int, error) {
			return []int{2001, 2002}, nil
		}, 10*time.Millisecond, time.Hour, 10)
		close(done)
	}()

	require.Eventually(t, func() bool {
		repo.mu.Lock()
		defer repo.mu.Unlock()
		return repo.ack.Status == AckStatusEscalated
	}, 2*time.Second, 10*time.Millisecond, "worker 应把超时 pending 回执升级为 escalated")

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunEscalationWorker 在 context 取消后未退出")
	}

	repo.mu.Lock()
	defer repo.mu.Unlock()
	require.Contains(t, repo.listed, 2002, "worker 必须逐租户枚举，而非只扫单一租户")
}
