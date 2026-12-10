package learning

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/hook"
	"itsm-backend/ent/skillcandidate"
	"itsm-backend/ent/skillversion"
)

// newCASService 返回共享同一份内存库的两个 client：
//   - svc 用 c1 跑被测业务；
//   - c2 在 hook 里模拟「另一个审批人」在事务窗口内落下的并发写。
//
// cache=shared 让两条连接看到同一份 SQLite 内存库；这与真实 PG 下两连接
// 并发写同一行的语义一致，但完全确定、无需 goroutine/栅栏。
func newCASService(t *testing.T) (*Service, *ent.Client, *ent.Client) {
	t.Helper()
	dsn := fmt.Sprintf("file:learning-publish-cas-%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	c1 := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = c1.Close() })
	c2 := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = c2.Close() })
	return NewService(c1), c1, c2
}

// TestPublishCandidate_ConcurrentRejectionMustNotBePublished 锁定发布门禁的
// CAS 语义：六道门禁在事务外读快照判定，但真正写 status=published 时必须在
// 同一个 UPDATE 上以 status=accepted 做乐观锁。
//
// 缺陷形态：审批人在 GetCandidate 看到 accepted 后，另一位审批人先 RejectCandidate
// 把候选置 rejected；PublishCandidate 随后用只带 IDEQ+TenantIDEQ 的 UPDATE 写
// published，把拒绝结果静默覆盖，并凭空产出一条已发布技能版本——
// 「接口 200 但数据库状态被污染」，双人审批形同虚设。
func TestPublishCandidate_ConcurrentRejectionMustNotBePublished(t *testing.T) {
	s, c1, c2 := newCASService(t)
	ctx := context.Background()
	a := actor(1, 100, "admin")
	reviewer := actor(1, 200, "admin")

	v := mustVersion(t, s, a, "ticket-classifier", "1.0.0", "base")
	d := mustDataset(t, s, a, "ds", validManifest())
	job, _, err := s.CreateJob(ctx, a, CreateJobRequest{DatasetID: d.ID, BaseSkillVersionID: v.ID, IdempotencyKey: "cas"})
	require.NoError(t, err)
	_, err = s.ClaimJob(ctx, a, ClaimJobRequest{WorkerID: "w1"})
	require.NoError(t, err)
	cand, err := s.CompleteJob(ctx, a, job.ID, CompleteJobRequest{
		WorkerID: "w1", CandidateContent: "IMPROVED", Diff: "-base\n+IMPROVED",
		BaselineScore: 0.5, CandidateScore: 0.9, GatePassed: true, GateReason: "strict improvement",
		Evaluations: []EvaluationInput{
			{Split: SplitVal, SampleCount: 10, BaselineScore: 0.5, CandidateScore: 0.9, Passed: true},
			{Split: SplitTest, SampleCount: 10, BaselineScore: 0.5, CandidateScore: 0.9, Passed: true},
		},
	})
	require.NoError(t, err)
	require.Equal(t, CandidateStatusAccepted, cand.Status)

	// 竞态注入点：PublishCandidate 在事务内创建 SkillVersion 时触发本 hook，
	// 此时「事务外六门禁读」已完成，而「候选状态写入」尚未执行。用 c2 在此刻
	// 落下并发拒绝——精确复现 TOCTOU 窗口。
	injected := false
	c1.SkillVersion.Use(func(next ent.Mutator) ent.Mutator {
		return hook.SkillVersionFunc(func(ctx context.Context, m *ent.SkillVersionMutation) (ent.Value, error) {
			if injected {
				return next.Mutate(ctx, m)
			}
			injected = true
			n, e := c2.SkillCandidate.Update().
				Where(skillcandidate.IDEQ(cand.ID), skillcandidate.TenantIDEQ(1)).
				SetStatus(CandidateStatusRejected).
				SetRejectionReason("并发拒绝：留出集复核未通过").
				Save(context.Background())
			if e != nil {
				return nil, e
			}
			if n != 1 {
				return nil, fmt.Errorf("race injection affected %d rows, want 1", n)
			}
			return next.Mutate(ctx, m)
		})
	})

	_, err = s.PublishCandidate(ctx, reviewer, cand.ID, PublishCandidateRequest{Version: "1.1.0"})
	require.True(t, injected, "race injection hook must have fired")
	require.Error(t, err, "被并发拒绝的候选必须发布失败，不能返回成功")

	after, err := s.GetCandidate(ctx, 1, cand.ID)
	require.NoError(t, err)
	require.Equal(t, CandidateStatusRejected, after.Status, "拒绝结果不得被过期 accepted 快照覆盖")
	require.Zero(t, after.PublishedVersionID, "不得记录已发布版本")

	versions, err := c1.SkillVersion.Query().
		Where(skillversion.TenantIDEQ(1), skillversion.SkillCodeEQ("ticket-classifier"), skillversion.VersionEQ("1.1.0")).
		All(ctx)
	require.NoError(t, err)
	require.Empty(t, versions, "发布事务必须整体回滚，不得残留已发布技能版本")
}
