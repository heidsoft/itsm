package systemconfig

import (
	"context"
	"errors"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/systemconfig"
)

// PUT /api/v1/system-configs/batch 旧实现吞掉每条写入的错误并继续，
// 最终返回 200 + 只含成功项的数组。管理员看到的「批量保存成功」与库内事实分叉：
// 未落库的配置没有任何可见失败信号，重试也不知道哪一条失败。
func newBatchConfigClient(t *testing.T) *ent.Client {
	t.Helper()
	client := enttest.Open(t, "sqlite3", "file:sc_batch_"+t.Name()+"?mode=memory&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestBatchUpdateSystemConfigs_FailsClosedOnItemError(t *testing.T) {
	client := newBatchConfigClient(t)
	ctx := context.Background()
	const tenantID = 7

	client.SystemConfig.Create().
		SetKey("sessionTimeout").SetValue("30").SetValueType("number").
		SetTenantID(tenantID).SaveX(ctx)

	injected := errors.New("injected config write failure")
	client.SystemConfig.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
			if mutation.Type() == "SystemConfig" && mutation.Op().Is(ent.OpCreate) {
				if m, ok := mutation.(*ent.SystemConfigMutation); ok {
					if key, exists := m.Key(); exists && key == "smtpHost" {
						return nil, injected
					}
				}
			}
			return next.Mutate(ctx, mutation)
		})
	})

	svc := NewSystemConfigService(client, zaptest.NewLogger(t).Sugar())
	got, err := svc.BatchUpdateSystemConfigs(ctx, []dto.UpdateSystemConfigRequest{
		{Key: "sessionTimeout", Value: configText("60"), ValueType: configText("number")},
		{Key: "smtpHost", Value: configText("mail.internal"), ValueType: configText("string")},
	}, tenantID)

	require.ErrorIs(t, err, injected, "任一条写入失败都必须让批量操作失败，不得返回 200 假成功")
	require.Nil(t, got)

	// 同一批次的先前成功项也必须回滚，否则「失败后可重试」会变成重复部分写入。
	require.Equal(t, "30", client.SystemConfig.Query().
		Where(systemconfig.TenantIDEQ(tenantID), systemconfig.KeyEQ("sessionTimeout")).OnlyX(ctx).Value)
	exists, err := client.SystemConfig.Query().
		Where(systemconfig.TenantIDEQ(tenantID), systemconfig.KeyEQ("smtpHost")).Exist(ctx)
	require.NoError(t, err)
	require.False(t, exists)
}

func TestBatchUpdateSystemConfigs_AllItemsApplied(t *testing.T) {
	client := newBatchConfigClient(t)
	ctx := context.Background()
	const tenantID = 7

	svc := NewSystemConfigService(client, zaptest.NewLogger(t).Sugar())
	got, err := svc.BatchUpdateSystemConfigs(ctx, []dto.UpdateSystemConfigRequest{
		{Key: "sessionTimeout", Value: configText("45"), ValueType: configText("number")},
		{Key: "smtpHost", Value: configText("mail.example.com"), ValueType: configText("string")},
	}, tenantID)

	require.NoError(t, err)
	require.Len(t, got, 2, "全部写入成功时必须返回完整结果，不能少报")
	require.Equal(t, "45", client.SystemConfig.Query().
		Where(systemconfig.TenantIDEQ(tenantID), systemconfig.KeyEQ("sessionTimeout")).OnlyX(ctx).Value)
	require.Equal(t, "mail.example.com", client.SystemConfig.Query().
		Where(systemconfig.TenantIDEQ(tenantID), systemconfig.KeyEQ("smtpHost")).OnlyX(ctx).Value)
}

func TestBatchUpdateSystemConfigs_DoesNotTouchForeignTenantRow(t *testing.T) {
	client := newBatchConfigClient(t)
	ctx := context.Background()
	const (
		ownTenant     = 7
		foreignTenant = 8
	)

	client.SystemConfig.Create().SetKey("sharedKey").SetValue("foreign").
		SetTenantID(foreignTenant).SaveX(ctx)
	client.SystemConfig.Create().SetKey("sharedKey").SetValue("own").
		SetTenantID(ownTenant).SaveX(ctx)

	svc := NewSystemConfigService(client, zaptest.NewLogger(t).Sugar())
	_, err := svc.BatchUpdateSystemConfigs(ctx, []dto.UpdateSystemConfigRequest{
		{Key: "sharedKey", Value: configText("updated")},
	}, ownTenant)
	require.NoError(t, err)

	require.Equal(t, "foreign", client.SystemConfig.Query().
		Where(systemconfig.TenantIDEQ(foreignTenant), systemconfig.KeyEQ("sharedKey")).OnlyX(ctx).Value)
	require.Equal(t, "updated", client.SystemConfig.Query().
		Where(systemconfig.TenantIDEQ(ownTenant), systemconfig.KeyEQ("sharedKey")).OnlyX(ctx).Value)
}

func configText(s string) *string { return &s }
