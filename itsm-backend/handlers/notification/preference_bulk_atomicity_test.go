package notification

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/hook"
	"itsm-backend/ent/notificationpreference"
)

// newBulkPreferenceFixture 返回共享同一份 SQLite 内存库的偏好服务与客户端。
// cache=shared + _fk=1：FK 真实生效（user_id 必须指向真实用户），与生产约束一致。
func newBulkPreferenceFixture(t *testing.T) (*preferenceService, *ent.Client) {
	t.Helper()
	dsn := fmt.Sprintf("file:notif-pref-bulk-%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	return NewPreferenceService(client, zap.NewNop().Sugar()), client
}

// mustTenant 建一条真实租户行：users.tenant_id 是必填 FK edge，不能只写整数。
func mustTenant(t *testing.T, client *ent.Client, code string) *ent.Tenant {
	t.Helper()
	tenant, err := client.Tenant.Create().
		SetName("批量偏好测试租户").SetCode(code).SetStatus("active").Save(context.Background())
	require.NoError(t, err)
	return tenant
}

func bulkPrefRequest(eventTypes ...string) *dto.BulkNotificationPreferenceRequest {
	req := &dto.BulkNotificationPreferenceRequest{}
	for _, eventType := range eventTypes {
		req.Preferences = append(req.Preferences, dto.NotificationPreferenceRequest{EventType: eventType})
	}
	return req
}

// TestBulkUpdatePreferences_WriteFailureMustRollbackAll 锁定批量偏好的事务语义。
//
// 缺陷形态（QA-0334）：PUT /api/v1/notification-preferences 逐条吞掉写入错误并
// continue，handler 用 nil error + 只含成功项的数组回 200。用户看到「保存成功」，
// 但失败项的偏好从未落库；重试又会把已落库项重复写一遍，审计链与界面不一致。
// 与 handlers/systemconfig 批量保存的修复口径一致：任一条失败整批回滚并上报。
func TestBulkUpdatePreferences_WriteFailureMustRollbackAll(t *testing.T) {
	svc, client := newBulkPreferenceFixture(t)
	ctx := context.Background()

	tenant := mustTenant(t, client, "bulk-pref-tenant")
	user, err := client.User.Create().
		SetUsername("bulk-pref-user").SetName("批量偏好用户").
		SetEmail("bulk-pref@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	// 故障注入：第二条偏好（ticket_assigned）落库失败；第一条已成功。
	// 在根 client 注册 hook——事务 client 继承同一份 hook 配置。
	injectedErr := errors.New("injected create failure for ticket_assigned")
	client.NotificationPreference.Use(func(next ent.Mutator) ent.Mutator {
		return hook.NotificationPreferenceFunc(func(ctx context.Context, m *ent.NotificationPreferenceMutation) (ent.Value, error) {
			if m.Op().Is(ent.OpCreate) {
				if eventType, ok := m.EventType(); ok && eventType == "ticket_assigned" {
					return nil, injectedErr
				}
			}
			return next.Mutate(ctx, m)
		})
	})

	resp, err := svc.BulkUpdatePreferences(ctx, user.ID, tenant.ID,
		bulkPrefRequest("ticket_created", "ticket_assigned"))

	// 修复前：err=nil、resp 只含第一条 —— 两断言精确红。
	require.ErrorIs(t, err, injectedErr, "任一条写入失败必须整批报错，不能 200 假成功")
	require.Empty(t, resp, "失败时不应返回部分成功数据")
	require.ErrorContains(t, err, "ticket_assigned", "错误文案必须带事件类型，用户才知道哪一条没保存")

	// 关键数据库验证：整批回滚后一条都不应落库。
	count, err := client.NotificationPreference.Query().
		Where(notificationpreference.UserID(user.ID), notificationpreference.TenantID(tenant.ID)).Count(ctx)
	require.NoError(t, err)
	require.Zero(t, count, "失败批次不得留下部分写入")
}

// TestBulkUpdatePreferences_AllSuccessPersistsAll 正控制：全部成功时行为不变。
func TestBulkUpdatePreferences_AllSuccessPersistsAll(t *testing.T) {
	svc, client := newBulkPreferenceFixture(t)
	ctx := context.Background()

	tenant := mustTenant(t, client, "bulk-pref-ok-tenant")
	user, err := client.User.Create().
		SetUsername("bulk-pref-ok-user").SetName("批量偏好用户").
		SetEmail("bulk-pref-ok@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	resp, err := svc.BulkUpdatePreferences(ctx, user.ID, tenant.ID,
		bulkPrefRequest("ticket_created", "sla_warning"))
	require.NoError(t, err)
	require.Len(t, resp, 2)

	count, err := client.NotificationPreference.Query().
		Where(notificationpreference.UserID(user.ID), notificationpreference.TenantID(tenant.ID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, count)
}

// TestBulkUpdatePreferences_UpdateFailureKeepsOldValue 更新分支同样必须可回滚：
// 第一条已存在的偏好被改成新值、第二条失败时，旧值必须原样保留。
func TestBulkUpdatePreferences_UpdateFailureKeepsOldValue(t *testing.T) {
	svc, client := newBulkPreferenceFixture(t)
	ctx := context.Background()

	tenant := mustTenant(t, client, "bulk-pref-upd-tenant")
	user, err := client.User.Create().
		SetUsername("bulk-pref-upd-user").SetName("批量偏好用户").
		SetEmail("bulk-pref-upd@example.com").SetPasswordHash("x").SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	_, err = client.NotificationPreference.Create().
		SetUserID(user.ID).SetTenantID(tenant.ID).SetEventType("ticket_created").
		SetEmailEnabled(true).SetInAppEnabled(true).SetSmsEnabled(false).
		SetPushEnabled(false).SetFrequency("immediate").SetTimezone("UTC").Save(ctx)
	require.NoError(t, err)

	injectedErr := errors.New("injected create failure after update")
	client.NotificationPreference.Use(func(next ent.Mutator) ent.Mutator {
		return hook.NotificationPreferenceFunc(func(ctx context.Context, m *ent.NotificationPreferenceMutation) (ent.Value, error) {
			if m.Op().Is(ent.OpCreate) {
				if eventType, ok := m.EventType(); ok && eventType == "sla_warning" {
					return nil, injectedErr
				}
			}
			return next.Mutate(ctx, m)
		})
	})

	falseFlag := false
	_, err = svc.BulkUpdatePreferences(ctx, user.ID, tenant.ID, &dto.BulkNotificationPreferenceRequest{
		Preferences: []dto.NotificationPreferenceRequest{
			{EventType: "ticket_created", EmailEnabled: &falseFlag},
			{EventType: "sla_warning"},
		},
	})
	require.ErrorIs(t, err, injectedErr)

	fresh, err := client.NotificationPreference.Query().
		Where(notificationpreference.UserID(user.ID), notificationpreference.TenantID(tenant.ID),
			notificationpreference.EventType("ticket_created")).Only(ctx)
	require.NoError(t, err)
	require.True(t, fresh.EmailEnabled, "失败批次的更新必须回滚到旧值（初始为 true）")
}
