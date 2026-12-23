package bpmn

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	domainServiceRequest "itsm-backend/domain/servicerequest"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/servicerequest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

var genericHandlerTestDBCounter int64

func newGenericHandlerTestClient(t *testing.T) (*ent.Client, *GenericServiceTaskHandler) {
	t.Helper()
	dsn := fmt.Sprintf("file:generic_handler_%d?mode=memory&cache=shared&_fk=1",
		atomic.AddInt64(&genericHandlerTestDBCounter, 1))
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	return client, NewGenericServiceTaskHandler(client, zaptest.NewLogger(t).Sugar())
}

func createGenericTestSR(t *testing.T, client *ent.Client, tenantID int, status string) *ent.ServiceRequest {
	t.Helper()
	create := client.ServiceRequest.Create().
		SetTenantID(tenantID).
		SetCatalogID(1).
		SetRequesterID(10).
		SetTitle("通用任务切片测试").
		SetStatus(status).
		SetCurrentLevel(1).
		SetTotalLevels(1)
	if status == domainServiceRequest.StatusDelivered {
		create = create.SetCompletedAt(time.Now()).SetCompletionNote("历史交付")
	}
	sr, err := create.Save(context.Background())
	require.NoError(t, err)
	return sr
}

func genericTestCtx(tenantID int) context.Context {
	return context.WithValue(context.Background(), BPMNTenantIDContextKey, tenantID)
}

func readGenericSR(t *testing.T, client *ent.Client, id int) *ent.ServiceRequest {
	t.Helper()
	sr, err := client.ServiceRequest.Query().Where(servicerequest.ID(id)).Only(context.Background())
	require.NoError(t, err)
	return sr
}

// TestGenericHandler_MissingActionIsRejected：generic_task 必须依赖 action 白名单，
// 缺少 action 时不得再用「恒成功 + 透传输入」伪装执行。
func TestGenericHandler_MissingActionIsRejected(t *testing.T) {
	_, handler := newGenericHandlerTestClient(t)
	result, err := handler.Execute(context.Background(), nil, map[string]interface{}{})
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "缺少 action")
	assert.Contains(t, err.Error(), "complete_service", "错误信息必须列出已实现动作")
}

// TestGenericHandler_UnknownAndUnimplementedActionsAreRejected：未实现动作（部署、
// 通知、知识沉淀等）和未知动作都必须显式失败，不能静默返回 Success=true。
func TestGenericHandler_UnknownAndUnimplementedActionsAreRejected(t *testing.T) {
	actions := []string{
		"staging_deploy",
		"hotfix_deploy",
		"notify_rejection",
		"create_knowledge_article",
		"totally_unknown_action",
	}
	for _, action := range actions {
		t.Run(action, func(t *testing.T) {
			client, handler := newGenericHandlerTestClient(t)
			sr := createGenericTestSR(t, client, 1, domainServiceRequest.StatusSubmitted)
			result, err := handler.Execute(genericTestCtx(1), nil, map[string]interface{}{
				"action":     action,
				"request_id": sr.ID,
			})
			require.Error(t, err)
			assert.Nil(t, result)
			assert.Contains(t, err.Error(), action)
			assert.Contains(t, err.Error(), "尚未实现")
			assert.Contains(t, err.Error(), "已实现动作", "必须告诉调用方当前可用的真实动作集")

			stored := readGenericSR(t, client, sr.ID)
			assert.Equal(t, domainServiceRequest.StatusSubmitted, stored.Status)
			assert.True(t, stored.CompletedAt.IsZero(), "拒绝的动作不得产生任何业务副作用")
			assert.Equal(t, 1, stored.Version)
		})
	}
}

// TestGenericHandler_Validate：Validate 必须做 action 白名单与静态参数类型校验，
// 不能再恒返回 nil。
func TestGenericHandler_Validate(t *testing.T) {
	_, handler := newGenericHandlerTestClient(t)
	ctx := context.Background()

	require.Error(t, handler.Validate(ctx, nil))
	require.Error(t, handler.Validate(ctx, map[string]interface{}{"action": "  "}))
	err := handler.Validate(ctx, map[string]interface{}{"action": "staging_deploy"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "staging_deploy")
	assert.Contains(t, err.Error(), "尚未实现")

	require.NoError(t, handler.Validate(ctx, map[string]interface{}{"action": "complete_service"}))
	require.NoError(t, handler.Validate(ctx, map[string]interface{}{
		"action": "complete_service", "completion_note": "done",
	}))
	require.Error(t, handler.Validate(ctx, map[string]interface{}{
		"action": "complete_service", "completion_note": 123,
	}), "completion_note 非字符串必须在执行前拒绝")
}

// TestGenericHandler_CompleteService_DeliversServiceRequest：本轮纵向切片的业务验收：
// 从 submitted 真实推进到 delivered，落库 completed_at/completion_note/version，
// 并返回结构化输出变量供流程引擎验证与回传。
func TestGenericHandler_CompleteService_DeliversServiceRequest(t *testing.T) {
	client, handler := newGenericHandlerTestClient(t)
	sr := createGenericTestSR(t, client, 7, domainServiceRequest.StatusSubmitted)

	result, err := handler.Execute(genericTestCtx(7), nil, map[string]interface{}{
		"action":          "complete_service",
		"request_id":      sr.ID,
		"completion_note": "已交付并验收",
		"secret_input":    "must-not-leak",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Success)
	assert.Contains(t, result.Message, "已完成")

	require.NotNil(t, result.OutputVars)
	assert.Equal(t, sr.ID, result.OutputVars["service_request_id"])
	assert.Equal(t, domainServiceRequest.StatusDelivered, result.OutputVars["service_request_status"])
	assert.Equal(t, true, result.OutputVars["service_request_completed"])
	assert.Equal(t, false, result.OutputVars["service_request_idempotent"])
	assert.NotContains(t, result.OutputVars, "secret_input", "结构化结果不得继续透传全部输入")
	assert.NotContains(t, result.OutputVars, "completion_note", "输入参数不应原样回灌为流程输出")

	stored := readGenericSR(t, client, sr.ID)
	assert.Equal(t, domainServiceRequest.StatusDelivered, stored.Status)
	assert.False(t, stored.CompletedAt.IsZero(), "completed_at 必须真实落库")
	assert.Equal(t, "已交付并验收", stored.CompletionNote)
	assert.Equal(t, 2, stored.Version, "合法写入必须递增乐观锁版本")
}

// TestGenericHandler_CompleteService_RequiresAuthenticatedTenantAndRequestID：
// 缺少认证租户、缺少 request_id、参数类型不合法时都必须在写库前失败。
func TestGenericHandler_CompleteService_RequiresAuthenticatedTenantAndRequestID(t *testing.T) {
	client, handler := newGenericHandlerTestClient(t)
	sr := createGenericTestSR(t, client, 1, domainServiceRequest.StatusSubmitted)

	cases := []struct {
		name string
		ctx  context.Context
		vars map[string]interface{}
	}{
		{"missing_tenant_context", context.Background(), map[string]interface{}{
			"action": "complete_service", "request_id": sr.ID,
		}},
		{"missing_request_id", genericTestCtx(1), map[string]interface{}{
			"action": "complete_service",
		}},
		{"invalid_request_id", genericTestCtx(1), map[string]interface{}{
			"action": "complete_service", "request_id": "abc",
		}},
		{"bad_completion_note_type", genericTestCtx(1), map[string]interface{}{
			"action": "complete_service", "request_id": sr.ID, "completion_note": 42,
		}},
		{"tenant_variable_conflict", genericTestCtx(1), map[string]interface{}{
			"action": "complete_service", "request_id": sr.ID, "tenant_id": 2,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := handler.Execute(tc.ctx, nil, tc.vars)
			require.Error(t, err)
			assert.Nil(t, result)
			stored := readGenericSR(t, client, sr.ID)
			assert.Equal(t, domainServiceRequest.StatusSubmitted, stored.Status)
			assert.True(t, stored.CompletedAt.IsZero())
			assert.Equal(t, 1, stored.Version)
		})
	}
}

// TestGenericHandler_CompleteService_CrossTenantRejected：真实租户查询必须隔离，
// 跨租户 SR 不得被完成，也不得因「动作已实现」绕过租户边界。
func TestGenericHandler_CompleteService_CrossTenantRejected(t *testing.T) {
	client, handler := newGenericHandlerTestClient(t)
	sr := createGenericTestSR(t, client, 1, domainServiceRequest.StatusSubmitted)

	result, err := handler.Execute(genericTestCtx(2), nil, map[string]interface{}{
		"action":          "complete_service",
		"request_id":      sr.ID,
		"completion_note": "hostile",
	})
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "不存在或不属于当前租户")

	stored := readGenericSR(t, client, sr.ID)
	assert.Equal(t, domainServiceRequest.StatusSubmitted, stored.Status)
	assert.True(t, stored.CompletedAt.IsZero())
	assert.Equal(t, 1, stored.Version)
}

// TestGenericHandler_CompleteService_RejectsHardTerminalStates：cancelled/rejected 已终结，
// 不得被完成动作复活成 delivered；delivered 缺失 completed_at 属不一致数据必须失败关闭。
func TestGenericHandler_CompleteService_RejectsHardTerminalStates(t *testing.T) {
	for _, status := range []string{domainServiceRequest.StatusCancelled, domainServiceRequest.StatusRejected} {
		t.Run(status, func(t *testing.T) {
			client, handler := newGenericHandlerTestClient(t)
			sr := createGenericTestSR(t, client, 3, status)
			result, err := handler.Execute(genericTestCtx(3), nil, map[string]interface{}{
				"action": "complete_service", "request_id": sr.ID, "completion_note": "revive",
			})
			require.Error(t, err)
			assert.Nil(t, result)
			assert.Contains(t, err.Error(), "终态")
			stored := readGenericSR(t, client, sr.ID)
			assert.Equal(t, status, stored.Status)
			assert.True(t, stored.CompletedAt.IsZero())
			assert.Equal(t, 1, stored.Version)
		})
	}

	t.Run("delivered_without_completed_at", func(t *testing.T) {
		client, handler := newGenericHandlerTestClient(t)
		sr := createGenericTestSR(t, client, 3, domainServiceRequest.StatusDelivered)
		// 故意抹掉 completed_at 构造不一致数据。
		_, err := client.ServiceRequest.UpdateOneID(sr.ID).ClearCompletedAt().Save(context.Background())
		require.NoError(t, err)

		result, execErr := handler.Execute(genericTestCtx(3), nil, map[string]interface{}{
			"action": "complete_service", "request_id": sr.ID,
		})
		require.Error(t, execErr)
		assert.Nil(t, result)
		assert.Contains(t, strings.ToLower(execErr.Error()), "completed_at", "必须说明数据不一致字段")
	})
}

// TestGenericHandler_CompleteService_DeliveredReplayIsIdempotent：崩溃恢复重放同一
// 完成动作时，已 delivered + completed_at 必须返回幂等成功且不改写已完成事实，
// 避免「业务成功但流程卡在 ServiceTask」。
func TestGenericHandler_CompleteService_DeliveredReplayIsIdempotent(t *testing.T) {
	client, handler := newGenericHandlerTestClient(t)
	sr := createGenericTestSR(t, client, 5, domainServiceRequest.StatusDelivered)
	before := readGenericSR(t, client, sr.ID)
	require.False(t, before.CompletedAt.IsZero())

	result, err := handler.Execute(genericTestCtx(5), nil, map[string]interface{}{
		"action":          "complete_service",
		"request_id":      sr.ID,
		"completion_note": "replay-note",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Success)
	assert.Equal(t, true, result.OutputVars["service_request_completed"])
	assert.Equal(t, true, result.OutputVars["service_request_idempotent"])
	assert.Equal(t, domainServiceRequest.StatusDelivered, result.OutputVars["service_request_status"])

	after := readGenericSR(t, client, sr.ID)
	assert.Equal(t, domainServiceRequest.StatusDelivered, after.Status)
	assert.Equal(t, before.Version, after.Version, "幂等重放不得再次递增版本")
	require.False(t, after.CompletedAt.IsZero())
	assert.True(t, before.CompletedAt.Equal(after.CompletedAt), "幂等重放不得改写 completed_at")
	assert.Equal(t, before.CompletionNote, after.CompletionNote, "幂等重放不得改写 completion_note")
}
