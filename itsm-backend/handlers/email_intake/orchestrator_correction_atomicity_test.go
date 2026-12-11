package email_intake

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"itsm-backend/ent"
)

// seedCorrectionConversation 建一条带 AI 分析记录的待人工修正会话。
// 不建 ServiceCustomer：故意让校正字段缺 customerName，Resolver 走 NEED_INFO，
// 这样用例只验证「人工修正的三处写入是否原子」，不依赖客户主数据。
func seedCorrectionConversation(t *testing.T, client *ent.Client) (*ent.EmailConversation, *ent.EmailIntakeAnalysis) {
	t.Helper()
	ctx := context.Background()
	const tenantID = 7

	conversation := client.EmailConversation.Create().
		SetTenantID(tenantID).
		SetConversationToken("correction-atomicity").
		SetStatus("MANUAL_REVIEW").
		SetFieldSources(map[string]interface{}{"title": "ai"}).
		SetVersion(1).
		SaveX(ctx)

	message := client.InboundEmailMessage.Create().
		SetTenantID(tenantID).
		SetConversationID(conversation.ID).
		SetMailboxInstanceKey("mailbox-1").
		SetUIDValidity(1).
		SetUID(1).
		SetFromAddress("reporter@example.com").
		SetRawSha256("sha256-correction-atomicity").
		SetReceivedAt(time.Now()).
		SaveX(ctx)

	analysis := client.EmailIntakeAnalysis.Create().
		SetTenantID(tenantID).
		SetConversationID(conversation.ID).
		SetMessageID(message.ID).
		SetPromptVersion("v1").
		SetStatus("pending").
		SaveX(ctx)

	return conversation, analysis
}

// 人工修正失败必须在会话主记录落库前整体回滚：否则会话版本已推进，
// 操作员按页面提示重试只会拿到「已被他人修改」，审计里的 AI 分析也永远停在 pending。
func TestApplyCorrections_AnalysisWriteFailureRollsBackConversation(t *testing.T) {
	client := newEmailIntakeClient(t)
	ctx := context.Background()
	conversation, analysis := seedCorrectionConversation(t, client)
	orchestrator := NewEmailIntakeOrchestrator(client, nil, nil, OrchestratorConfig{})

	injected := errors.New("injected analysis write failure")
	client.EmailIntakeAnalysis.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
			if mutation.Type() == "EmailIntakeAnalysis" && mutation.Op().Is(ent.OpUpdateOne) {
				return nil, injected
			}
			return next.Mutate(ctx, mutation)
		})
	})

	updated, err := orchestrator.ApplyCorrections(ctx, conversation.TenantID, conversation.ID,
		1, 42, IntakeFields{Title: "corrected title", Confidence: 0.9})
	require.ErrorIs(t, err, injected)
	require.Nil(t, updated)

	after := client.EmailConversation.GetX(ctx, conversation.ID)
	require.Equal(t, 1, after.Version, "失败后版本不得推进，否则页面重试永久冲突")
	require.Equal(t, "MANUAL_REVIEW", after.Status, "失败后状态不得变成本次修正的目标状态")
	require.Equal(t, "ai", after.FieldSources["title"], "失败后字段来源不得被改成 human")
	require.Equal(t, "pending", client.EmailIntakeAnalysis.GetX(ctx, analysis.ID).Status)
}

// 三处写入都成功时，会话、字段来源与 AI 分析修订记录必须同时可见。
func TestApplyCorrections_CommitsAllReviewStateTogether(t *testing.T) {
	client := newEmailIntakeClient(t)
	ctx := context.Background()
	conversation, analysis := seedCorrectionConversation(t, client)
	orchestrator := NewEmailIntakeOrchestrator(client, nil, nil, OrchestratorConfig{})

	updated, err := orchestrator.ApplyCorrections(ctx, conversation.TenantID, conversation.ID,
		1, 42, IntakeFields{Title: "corrected title", Confidence: 0.9})
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.Equal(t, 2, updated.Version)
	require.Equal(t, ResolutionNeedInfo, updated.Status)

	after := client.EmailConversation.GetX(ctx, conversation.ID)
	require.Equal(t, 2, after.Version)
	require.Equal(t, "human", after.FieldSources["title"])

	stored := client.EmailIntakeAnalysis.GetX(ctx, analysis.ID)
	require.Equal(t, "corrected", stored.Status)
	require.NotNil(t, stored.ReviewedBy)
	require.Equal(t, 42, *stored.ReviewedBy)
	require.Equal(t, "corrected title", stored.Corrections["title"])
}
