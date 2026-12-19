package change

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/change"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/hook"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// ============================================================
// PIR 状态门禁
//
// PIR 是「实施后回顾」：只有真正实施过的变更才有可回顾的事实。
// 此前 CreatePIR 只校验变更存在与"是否已有 PIR"，草稿/待审批的变更也能建 PIR，
// 于是 PIR 列表里混着还没开始的单，"实施成功率 / 目标是否达成"这类指标直接失真。
// ============================================================

// mkPIRChange 建一个指定状态的变更（PIR 门禁只关心 status/tenant）。
func mkPIRChange(t *testing.T, client *ent.Client, tenantID int, status change.Status, title string) int {
	t.Helper()
	c, err := client.Change.Create().
		SetChangeNumber("CHG-PIR-" + title).
		SetTitle(title).
		SetType("normal").
		SetStatus(status).
		SetPriority("medium").
		SetImpactScope("low").
		SetRiskLevel("low").
		SetCreatedBy(1).
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return c.ID
}

// TestCreatePIR_RejectsUnimplementedChange 草稿/待审批/已批准但未实施完成的变更不能建 PIR。
func TestCreatePIR_RejectsUnimplementedChange(t *testing.T) {
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:pir_%s?mode=memory&cache=shared&_fk=1", t.Name()))
	defer client.Close()
	svc := NewChangePIRService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()
	const tenantID = 1

	for _, status := range []change.Status{
		change.StatusDraft,
		change.StatusPending,
		change.StatusApproved,
		change.StatusScheduled,
		change.StatusInProgress,
	} {
		changeID := mkPIRChange(t, client, tenantID, status, string(status))
		_, err := svc.CreatePIR(ctx, &dto.CreateChangePIRRequest{
			ChangeID:           changeID,
			OverallResult:      "successful",
			ObjectivesAchieved: true,
		}, 7, tenantID)

		require.Error(t, err, "状态 %s 不应允许创建 PIR", status)
		assert.ErrorIs(t, err, ErrPIRRequiresImplementedChange)
		assert.Contains(t, err.Error(), "尚未实施完成", "错误必须说明原因，便于使用者判断该等什么")
	}
}

// TestCreatePIR_AllowsImplementedChange completed / rolled_back / failed 三种"已发生实施事实"
// 的状态都必须能建 PIR——包括失败与回滚，那正是最需要复盘的两类结果。
func TestCreatePIR_AllowsImplementedChange(t *testing.T) {
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:pir_%s?mode=memory&cache=shared&_fk=1", t.Name()))
	defer client.Close()
	svc := NewChangePIRService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()
	const tenantID = 1

	for _, status := range []change.Status{
		change.StatusCompleted,
		change.StatusRolledBack,
		change.StatusFailed,
	} {
		changeID := mkPIRChange(t, client, tenantID, status, string(status))
		pir, err := svc.CreatePIR(ctx, &dto.CreateChangePIRRequest{
			ChangeID:           changeID,
			OverallResult:      "successful",
			ObjectivesAchieved: true,
		}, 7, tenantID)

		require.NoError(t, err, "状态 %s 应允许创建 PIR", status)
		require.NotNil(t, pir)
		assert.Equal(t, changeID, pir.ChangeID)
	}
}

// ============================================================
// PIR 审查身份与写入完整性（QA-0367）
//
// CreatePIR 接收 reviewerID 却只写日志不落库：PIR 的审查人字段恒为 0，
// 事后无法从 PIR 追溯到「谁签的实施后结论」。可选字段又走第二次 UPDATE，
// 失败只 Warn 不上抛——接口 200 但库里只剩必填项，复盘证据链静默丢失。
// ============================================================

// TestCreatePIR_PersistsReviewerIdentity 审查人必须落到数据库与响应。
func TestCreatePIR_PersistsReviewerIdentity(t *testing.T) {
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:pir_%s?mode=memory&cache=shared&_fk=1", t.Name()))
	defer client.Close()
	svc := NewChangePIRService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()
	const tenantID, reviewerID = 1, 7

	changeID := mkPIRChange(t, client, tenantID, change.StatusCompleted, "reviewer-identity")
	pir, err := svc.CreatePIR(ctx, &dto.CreateChangePIRRequest{
		ChangeID: changeID, OverallResult: "successful", ObjectivesAchieved: true,
	}, reviewerID, tenantID)
	require.NoError(t, err)
	require.NotNil(t, pir)
	assert.Equal(t, reviewerID, pir.ReviewerID, "响应必须回显真实审查人，而不是 0")

	stored, err := client.ChangePIR.Get(ctx, pir.ID)
	require.NoError(t, err)
	assert.Equal(t, reviewerID, stored.ReviewerID, "数据库必须持久化审查人身份")
}

// TestCreatePIR_OptionalFieldsSurviveFailedSecondWrite 第二次写入失败不得伪装成功。
func TestCreatePIR_OptionalFieldsSurviveFailedSecondWrite(t *testing.T) {
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:pir_%s?mode=memory&cache=shared&_fk=1", t.Name()))
	defer client.Close()
	svc := NewChangePIRService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()
	const tenantID, reviewerID = 1, 9

	// 故障注入：任何 PIR 的二次 UPDATE 都失败。修复后 PIR 只在一次 CREATE
	// 中写完，这个 hook 不应被触发。
	injected := errors.New("injected second-write failure")
	client.ChangePIR.Use(func(next ent.Mutator) ent.Mutator {
		return hook.ChangePIRFunc(func(ctx context.Context, m *ent.ChangePIRMutation) (ent.Value, error) {
			if m.Op().Is(ent.OpUpdateOne) || m.Op().Is(ent.OpUpdate) {
				return nil, injected
			}
			return next.Mutate(ctx, m)
		})
	})

	start := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	end := start.Add(45 * time.Minute)
	summary, issues, lessons, recs, rollbackReason := "顺利", "无", "留痕", "补齐检查", "未回滚"
	changeID := mkPIRChange(t, client, tenantID, change.StatusCompleted, "atomic-write")
	pir, err := svc.CreatePIR(ctx, &dto.CreateChangePIRRequest{
		ChangeID:                   changeID,
		OverallResult:              "successful",
		ObjectivesAchieved:         true,
		SuccessSummary:             &summary,
		IssuesEncountered:          &issues,
		LessonsLearned:             &lessons,
		ImprovementRecommendations: &recs,
		ActualStartTime:            &start,
		ActualEndTime:              &end,
		RollbackPerformed:          false,
		RollbackReason:             &rollbackReason,
	}, reviewerID, tenantID)

	require.NoError(t, err, "可选字段写失败不能返回成功")
	require.NotNil(t, pir)
	require.NotNil(t, pir.SuccessSummary, "响应必须包含已落库的可选字段")
	assert.Equal(t, summary, *pir.SuccessSummary, "响应必须包含已落库的可选字段")

	stored, err := client.ChangePIR.Get(ctx, pir.ID)
	require.NoError(t, err)
	assert.Equal(t, reviewerID, stored.ReviewerID)
	assert.Equal(t, summary, stored.SuccessSummary, "可选字段必须在首次写入时落库")
	assert.Equal(t, issues, stored.IssuesEncountered)
	assert.Equal(t, lessons, stored.LessonsLearned)
	assert.Equal(t, recs, stored.ImprovementRecommendations)
	assert.Equal(t, rollbackReason, stored.RollbackReason)
	assert.True(t, stored.ActualStartTime.Equal(start), "实际开始时间必须落库")
	assert.True(t, stored.ActualEndTime.Equal(end), "实际结束时间必须落库")
	assert.Equal(t, 45, stored.ActualDurationMinutes)
}
