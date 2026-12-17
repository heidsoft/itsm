package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"itsm-backend/common"
	"itsm-backend/dto"
	"testing"

	"itsm-backend/ent/enttest"

	"github.com/stretchr/testify/require"
)

// 会话读面/写面的**所有权边界**守卫。
//
// 此前 GetConversation 只校验 tenant_id、GetMessages 更是连租户谓词都没有
// （message 表按 conversation_id 过滤即可）。会话是用户私有的对话内容
// （ListConversations 本来就按 userID 过滤），于是同租户内 A 用户只要
// 拿到 B 用户的 conversation_id，就能读到对方的整段对话——租户是资源边界，
// 用户是所有权边界，两者都要校验。
//
// 这些断言用真实 ent 内存库跑：谓词写错时 mock 测不出来（mock 直接返回
// 零值），必须让 SQL 真的执行。

func newConversationGuardRepo(t *testing.T) (*EntRepository, int, int, int) {
	t.Helper()
	client := enttest.Open(t, "sqlite3", "file:ai_conversation_guard?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenantA, err := client.Tenant.Create().SetName("tenant-a").SetCode("tenant-a").Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().SetName("tenant-b").SetCode("tenant-b").Save(ctx)
	require.NoError(t, err)

	userA1, err := client.User.Create().SetUsername("a1").SetName("a1").
		SetEmail("a1@example.com").SetPasswordHash("x").SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)
	userA2, err := client.User.Create().SetUsername("a2").SetName("a2").
		SetEmail("a2@example.com").SetPasswordHash("x").SetTenantID(tenantA.ID).Save(ctx)
	require.NoError(t, err)
	// 租户 B 的用户存在即可（会话归属在 tenant 维度校验，不需要他的 id）。
	_, err = client.User.Create().SetUsername("b1").SetName("b1").
		SetEmail("b1@example.com").SetPasswordHash("x").SetTenantID(tenantB.ID).Save(ctx)
	require.NoError(t, err)

	repo := NewEntRepository(client)
	return repo, tenantA.ID, userA1.ID, userA2.ID
}

// TestGetConversationRejectsOtherUserInSameTenant 锁同租户跨用户不可读。
func TestGetConversationRejectsOtherUserInSameTenant(t *testing.T) {
	ctx := context.Background()
	repo, tenantA, userA1, userA2 := newConversationGuardRepo(t)

	conv, err := repo.CreateConversation(ctx, &Conversation{
		Title: "a1 的私密对话", UserID: userA1, TenantID: tenantA,
	})
	require.NoError(t, err)
	_, err = repo.CreateMessage(ctx, &Message{
		ConversationID: conv.ID, Role: "user", Content: "只有 a1 能看的敏感内容",
	})
	require.NoError(t, err)

	// 属主可读。
	got, err := repo.GetConversation(ctx, conv.ID, tenantA, userA1)
	require.NoError(t, err)
	require.Equal(t, conv.ID, got.ID)

	// 同租户的另一用户不可读。
	_, err = repo.GetConversation(ctx, conv.ID, tenantA, userA2)
	require.Error(t, err, "同租户内他人会话不得可读")
}

// TestGetMessagesRejectsOtherTenant 锁跨租户不可读消息。
//
// message 表自身没有 tenant_id 字段，租户过滤必须经 conversation 边做。
func TestGetMessagesRejectsOtherTenant(t *testing.T) {
	ctx := context.Background()
	repo, tenantA, userA1, _ := newConversationGuardRepo(t)

	conv, err := repo.CreateConversation(ctx, &Conversation{
		Title: "tenant-a 的对话", UserID: userA1, TenantID: tenantA,
	})
	require.NoError(t, err)
	_, err = repo.CreateMessage(ctx, &Message{
		ConversationID: conv.ID, Role: "user", Content: "tenant-a 的内容",
	})
	require.NoError(t, err)

	// 本租户可读。
	msgs, err := repo.GetMessages(ctx, conv.ID, tenantA)
	require.NoError(t, err)
	require.Len(t, msgs, 1)

	// 别的租户即便知道 conversation_id 也读不到。
	msgs, err = repo.GetMessages(ctx, conv.ID, tenantA+999)
	require.NoError(t, err)
	require.Empty(t, msgs, "跨租户不得读到任何消息")
}

// TestDeleteConversationRejectsOtherUser 锁删除同样是所有权操作。
func TestDeleteConversationRejectsOtherUser(t *testing.T) {
	ctx := context.Background()
	repo, tenantA, userA1, userA2 := newConversationGuardRepo(t)

	conv, err := repo.CreateConversation(ctx, &Conversation{
		Title: "a1 的对话", UserID: userA1, TenantID: tenantA,
	})
	require.NoError(t, err)

	require.NoError(t, repo.DeleteConversation(ctx, conv.ID, tenantA, userA2),
		"同租户他人不得删除会话")

	// 属主删除成功。
	require.NoError(t, repo.DeleteConversation(ctx, conv.ID, tenantA, userA1))
	_, err = repo.GetConversation(ctx, conv.ID, tenantA, userA1)
	require.Error(t, err, "属主删除后不得再读到")
}

type guardedChatRAG struct {
	fakeRAGChat
	streams int
	failure error
	toolErr error
}

func (r *guardedChatRAG) AskWithLLMStreamWithToolsMulti(_ context.Context, _ int, _ string, _ []string, _ dto.LLMGatewayPort, _ int, _ []dto.LLMTool, _ func([]map[string]any), delta func(string), execute func(string, map[string]any) (any, error), _ []map[string]any) error {
	r.streams++
	if r.failure != nil {
		return r.failure
	}
	_, r.toolErr = execute("unlisted_tool", nil)
	delta("answer")
	return nil
}

func TestChatContinuationOwnership(t *testing.T) {
	repo, tenant, owner, other := newConversationGuardRepo(t)
	conv, err := repo.CreateConversation(t.Context(), &Conversation{Title: "private", TenantID: tenant, UserID: owner})
	require.NoError(t, err)
	rag := &guardedChatRAG{}
	h := NewHandler(NewService(repo, zap.NewNop().Sugar(), rag, nil, nil, nil, nil, nil, nil, nil))
	request := func(path string, tid, uid, cid int) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("tenant_id", tid); c.Set("user_id", uid); c.Set("role", "end_user") })
		r.POST("/api/v1/ai/chat", h.Chat)
		r.POST("/api/v1/ai/chat/stream", h.ChatStream)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(fmt.Sprintf(`{"query":"private prompt","conversationId":%d}`, cid))))
		return w
	}
	for _, path := range []string{"/api/v1/ai/chat", "/api/v1/ai/chat/stream"} {
		for _, tc := range []struct{ tid, uid, cid, status, code int }{{tenant, other, conv.ID, 404, common.NotFoundCode}, {tenant + 1, owner, conv.ID, 404, common.NotFoundCode}, {tenant, 0, conv.ID, 401, common.AuthFailedCode}, {tenant, owner, -1, 400, common.ParamErrorCode}} {
			w := request(path, tc.tid, tc.uid, tc.cid)
			require.Equal(t, tc.status, w.Code)
			require.Contains(t, w.Header().Get("Content-Type"), "application/json")
			var res map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
			require.EqualValues(t, tc.code, res["code"])
			require.NotContains(t, w.Body.String(), "private")
		}
	}
	require.Zero(t, rag.askedMulti+rag.streams)
	require.Zero(t, repo.client.Message.Query().CountX(t.Context()))
	w := request("/api/v1/ai/chat", tenant, owner, conv.ID)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), fmt.Sprintf(`"conversationId":%d`, conv.ID))
	w = request("/api/v1/ai/chat/stream", tenant, owner, conv.ID)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "event: done")
	require.ErrorIs(t, rag.toolErr, ErrToolPermissionDenied)
	require.Equal(t, 4, repo.client.Message.Query().CountX(t.Context()))
	rag.failure = fmt.Errorf("private upstream detail")
	w = request("/api/v1/ai/chat/stream", tenant, owner, conv.ID)
	require.Contains(t, w.Body.String(), "event: error")
	require.NotContains(t, w.Body.String(), "private upstream detail")
	require.NotContains(t, w.Body.String(), "event: done")
	require.Equal(t, 4, repo.client.Message.Query().CountX(t.Context()))
}
