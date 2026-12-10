package learning

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/skillcandidate"
	"itsm-backend/ent/skillversion"
)

// newRejectCASService 返回共享同一份内存库的两个 client：
//   - svc 跑被测的 RejectCandidate；
//   - second 在注入点模拟另一位审批人并发执行 PublishCandidate。
//
// cache=shared 让两条连接看到同一份 SQLite 内存库；用 c2 在窗口内落写，
// 确定性复现读-写竞态，无需 goroutine/栅栏。
func newRejectCASService(t *testing.T) (*Service, *ent.Client, *ent.Client) {
	t.Helper()
	dsn := fmt.Sprintf("file:learning-reject-cas-%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	c1 := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = c1.Close() })
	c2 := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = c2.Close() })
	return NewService(c1), c1, c2
}

func acceptedCandidate(t *testing.T, s *Service, a Actor) *CandidateResponse {
	t.Helper()
	ctx := context.Background()
	v := mustVersion(t, s, a, "ticket-classifier", "1.0.0", "base")
	d := mustDataset(t, s, a, "reject-cas-ds", validManifest())
	job, _, err := s.CreateJob(ctx, a, CreateJobRequest{DatasetID: d.ID, BaseSkillVersionID: v.ID, IdempotencyKey: "reject-cas"})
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
	return cand
}

// TestRejectCandidate_ConcurrentPublishMustNotBeOverwritten 锁定拒绝路径的
// 乐观锁语义：RejectCandidate 在 UPDATE 之外读到 accepted 后，另一位审批人
// 可能在写回前完成发布；此时拒绝必须失败，不能把已发布候选改回 rejected。
//
// 缺陷形态：API 200、rejection_reason 落库，但候选 status=rejected 与
// published_version_id / skill_versions 的已发布记录同时存在——HITL 发布结果
// 被静默覆盖，审计与技能市场读到的状态互相矛盾。
func TestRejectCandidate_ConcurrentPublishMustNotBeOverwritten(t *testing.T) {
	s, c1, c2 := newRejectCASService(t)
	ctx := context.Background()
	creator := actor(1, 100, "admin")
	reviewer := actor(1, 200, "admin")
	cand := acceptedCandidate(t, s, creator)

	// 注入点：RejectCandidate 已读完 accepted 快照，正在构造 UPDATE 时调用
	// s.now()。此刻用另一连接完成发布，精确命中「读-写」窗口。
	second := NewService(c2)
	injected := false
	realNow := s.now
	s.now = func() time.Time {
		if !injected {
			injected = true
			_, err := second.PublishCandidate(ctx, reviewer, cand.ID, PublishCandidateRequest{Version: "1.1.0"})
			require.NoError(t, err, "concurrent publish must succeed before reject writes")
		}
		return realNow()
	}

	_, err := s.RejectCandidate(ctx, reviewer, cand.ID, RejectCandidateRequest{Reason: "复核未通过"})
	require.True(t, injected, "race injection hook must have fired")
	require.Error(t, err, "拒绝已发布候选必须失败，不能返回成功")

	after, err := s.GetCandidate(ctx, 1, cand.ID)
	require.NoError(t, err)
	require.Equal(t, CandidateStatusPublished, after.Status, "拒绝不得覆盖已发布状态")
	require.NotZero(t, after.PublishedVersionID, "已发布版本引用必须保留")
	require.Empty(t, after.RejectionReason, "失败的拒绝不应写入拒绝原因")

	versions, err := c1.SkillVersion.Query().
		Where(skillversion.TenantIDEQ(1), skillversion.SkillCodeEQ("ticket-classifier"), skillversion.VersionEQ("1.1.0")).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, versions, 1, "已发布技能版本必须仍在")

	// 重复拒绝一个已落库 published 的候选，也必须被拒绝（非竞态路径）。
	_, err = s.RejectCandidate(ctx, reviewer, cand.ID, RejectCandidateRequest{Reason: "再次拒绝"})
	require.Error(t, err, "已发布候选的普通拒绝也必须失败")
	after2, err := s.GetCandidate(ctx, 1, cand.ID)
	require.NoError(t, err)
	require.Equal(t, CandidateStatusPublished, after2.Status)
	require.Empty(t, after2.RejectionReason)
}

// TestRejectCandidate_StillRejectsAccepted 证明 CAS 收紧没有削弱正常拒绝路径。
func TestRejectCandidate_StillRejectsAccepted(t *testing.T) {
	s, c1, _ := newRejectCASService(t)
	ctx := context.Background()
	a := actor(1, 100, "admin")
	cand := acceptedCandidate(t, s, a)

	got, err := s.RejectCandidate(ctx, actor(1, 200, "admin"), cand.ID, RejectCandidateRequest{Reason: "留出集复核未通过"})
	require.NoError(t, err)
	require.Equal(t, CandidateStatusRejected, got.Status)

	row, err := c1.SkillCandidate.Query().Where(skillcandidate.IDEQ(cand.ID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "留出集复核未通过", row.RejectionReason)
}
