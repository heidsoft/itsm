package bpmn

import (
	"context"
	"testing"

	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func TestIncidentServiceTaskHandler_UnknownAction(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:incident_unknown?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	handler := NewIncidentServiceTaskHandler(client, logger)

	result, err := handler.Execute(context.Background(), nil, map[string]interface{}{
		"action": "nonexistent_action",
	})
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "未知的服务任务动作")
}

func TestChangeServiceTaskHandler_UnknownAction(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:change_unknown?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	handler := NewChangeServiceTaskHandler(client, logger)

	result, err := handler.Execute(context.Background(), nil, map[string]interface{}{
		"action": "nonexistent_action",
	})
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "未知的服务任务动作")
}

func TestServiceRequestServiceTaskHandler_UnknownAction(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:sr_unknown?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	handler := NewServiceRequestServiceTaskHandler(client, logger)

	result, err := handler.Execute(context.Background(), nil, map[string]interface{}{
		"action": "nonexistent_action",
	})
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "未知的服务任务动作")
}

func TestNotificationHandler_UnknownAction(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:notif_unknown?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	handler := NewNotificationHandler(client, zaptest.NewLogger(t).Sugar())
	result, err := handler.Execute(context.Background(), nil, map[string]interface{}{
		"action": "nonexistent_action",
	})
	require.Error(t, err, "未知 action 不得再静默降级为 send_in_app 假成功")
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "未知的服务任务动作")
}

func TestWebhookHandler_UnknownAction(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:webhook_unknown?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	handler := NewWebhookHandler(client, zaptest.NewLogger(t).Sugar())
	result, err := handler.Execute(context.Background(), nil, map[string]interface{}{
		"action": "nonexistent_action",
	})
	require.Error(t, err, "未知 action 不得再静默降级为 call_webhook 假成功")
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "未知的服务任务动作")
}

// TestServiceTaskActionCatalog_MatchesHandlers 锁住唯一事实源：
// 白名单里的每个 task_type 都是真实 handler，且每个动作都能通过 handler.Validate，
// 白名单外的动作必须被拒绝。新增 handler/action 漏改清单时这里会失败。
func TestServiceTaskActionCatalog_MatchesHandlers(t *testing.T) {
	catalog := SupportedServiceTaskActions()
	handlers := map[string]ServiceTaskHandlerInterface{
		"incident_task":        &IncidentServiceTaskHandler{},
		"ticket_task":          &TicketServiceTaskHandler{},
		"change_task":          &ChangeServiceTaskHandler{},
		"service_request_task": &ServiceRequestServiceTaskHandler{},
		"notification_task":    NewNotificationHandler(nil, zaptest.NewLogger(t).Sugar()),
		"webhook_task":         NewWebhookHandler(nil, zaptest.NewLogger(t).Sugar()),
	}
	if len(catalog) != len(handlers) {
		t.Fatalf("动作白名单 handler 数=%d，期望 %d: %+v", len(catalog), len(handlers), catalog)
	}
	for taskType, actions := range handlers {
		if actions.GetTaskType() != taskType {
			t.Errorf("handler GetTaskType()=%q，期望 %q", actions.GetTaskType(), taskType)
		}
		allowed, ok := catalog[taskType]
		if !ok {
			t.Fatalf("白名单缺少 handler %s", taskType)
		}
		for _, action := range allowed {
			if err := actions.Validate(context.Background(), map[string]interface{}{"action": action}); err != nil {
				t.Errorf("%s 白名单动作 %q 未通过 handler.Validate: %v", taskType, action, err)
			}
		}
		if err := actions.Validate(context.Background(), map[string]interface{}{"action": "__unsupported__"}); err == nil {
			t.Errorf("%s 应拒绝白名单外动作", taskType)
		}
	}
}

func TestTicketServiceTaskHandler_UnknownAction(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:ticket_unknown?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	handler := NewTicketServiceTaskHandler(client, logger)

	result, err := handler.Execute(context.Background(), nil, map[string]interface{}{
		"action":      "nonexistent_action",
		"business_id": 1,
	})
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "未知的服务任务动作")
}
