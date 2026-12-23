package notification

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	baseent "entgo.io/ent"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"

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

// ==================== QA-0393：通知偏好写路径 TOCTOU 跨租越权 ====================

// notificationPrefTenantTakeover 在第一次 NotificationPreferenceQuery 命中目标行后，
// 把该偏好行搬到他租，精确模拟「租户校验读」与「主键写」之间的 TOCTOU 窗口。
// 夹具在挂载拦截器前全部建好；拦截器只在被测调用期间触发一次。
// 它不修改产品代码、不复制业务逻辑，只改变 DB 在两步之间的事实。
type notificationPrefTenantTakeover struct {
	client   *ent.Client
	armed    bool
	fired    bool
	targetID int
	toTenant int
}

func (i *notificationPrefTenantTakeover) Intercept() baseent.Interceptor {
	return baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			value, err := next.Query(ctx, q)
			if err != nil || !i.armed || i.fired {
				return value, err
			}
			if _, ok := q.(*ent.NotificationPreferenceQuery); !ok {
				return value, err
			}
			hit := false
			switch v := value.(type) {
			case *ent.NotificationPreference:
				hit = v != nil && v.ID == i.targetID
			case []*ent.NotificationPreference:
				for _, p := range v {
					if p != nil && p.ID == i.targetID {
						hit = true
					}
				}
			}
			if !hit {
				return value, err
			}
			i.fired = true
			_, moveErr := i.client.NotificationPreference.UpdateOneID(i.targetID).
				SetTenantID(i.toTenant).Save(ctx)
			if moveErr != nil {
				return value, moveErr
			}
			return value, nil
		})
	})
}

func newPreferenceWriteGuardFixture(t *testing.T) (*ent.Client, *preferenceService, int, int, int, int) {
	t.Helper()
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:notif_pref_write_guard_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { _ = client.Close() })

	tenantA := client.Tenant.Create().SetName("npg A").SetCode("npg-a").
		SetDomain("npg-a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("npg B").SetCode("npg-b").
		SetDomain("npg-b.example.com").SetStatus("active").SaveX(ctx)
	userA := client.User.Create().
		SetUsername("npg-owner-a").SetEmail("npg-a@example.com").SetName("Owner A").
		SetPasswordHash("hash").SetRole("admin").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	pref := client.NotificationPreference.Create().
		SetUserID(userA.ID).SetTenantID(tenantA.ID).SetEventType("ticket_created").
		SetEmailEnabled(true).SetInAppEnabled(true).SetSmsEnabled(false).
		SetPushEnabled(false).SetFrequency("immediate").SetTimezone("UTC").SaveX(ctx)
	return client, NewPreferenceService(client, zaptest.NewLogger(t).Sugar()), userA.ID, pref.ID, tenantA.ID, tenantB.ID
}

// QA-0393：CreateOrUpdatePreference 的租户读校验与主键更新之间有窗口时，
// 裸 UpdateOneID 会改写已迁到他租的通知偏好（本租 200 + 他租用户偏好被篡改）。
func TestCreateOrUpdatePreferenceWriteCarriesTenantScope(t *testing.T) {
	client, _, userA, prefID, tenantA, toTenant := newPreferenceWriteGuardFixture(t)
	ctx := context.Background()

	takeover := &notificationPrefTenantTakeover{client: client, targetID: prefID, toTenant: toTenant}
	client.Intercept(takeover.Intercept())
	armedSvc := NewPreferenceService(client, zaptest.NewLogger(t).Sugar())
	takeover.armed = true

	falseFlag := false
	_, err := armedSvc.CreateOrUpdatePreference(ctx, userA, tenantA, &dto.NotificationPreferenceRequest{
		EventType: "ticket_created", EmailEnabled: &falseFlag,
	})
	// 修复后：写带租户谓词，行已迁到他租 → 不匹配 → 拒绝。
	require.Error(t, err, "读校验后归属已变，写必须重新按租户收窄并拒绝")
	require.True(t, takeover.fired, "TOCTOU 拦截器必须真实触发，否则用例无判别力")

	after, getErr := client.NotificationPreference.Get(ctx, prefID)
	require.NoError(t, getErr)
	require.Equal(t, toTenant, after.TenantID)
	require.True(t, after.EmailEnabled, "他租偏好不得被本租请求改写")
}

// QA-0393 正向对照：无 TOCTOU（归属未变）时，本租用户的正常更新必须照常生效。
func TestCreateOrUpdatePreferenceSameTenantStillWorks(t *testing.T) {
	client, svc, userA, prefID, tenantA, _ := newPreferenceWriteGuardFixture(t)
	ctx := context.Background()

	falseFlag := false
	resp, err := svc.CreateOrUpdatePreference(ctx, userA, tenantA, &dto.NotificationPreferenceRequest{
		EventType: "ticket_created", EmailEnabled: &falseFlag,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)

	after, getErr := client.NotificationPreference.Get(ctx, prefID)
	require.NoError(t, getErr)
	require.False(t, after.EmailEnabled, "同租正常更新必须生效")
}
