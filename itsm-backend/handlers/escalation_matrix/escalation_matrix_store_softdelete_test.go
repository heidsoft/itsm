package escalation_matrix

import (
	"context"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/systemconfig"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestEscalationMatrixStore_ReSaveAfterSoftDelete 锁定「配置保存后必须可读回」的闭环。
//
// 缺陷形态（r32 / QA-0307）：Load 过滤 DeletedAtIsNil，但 Save 的「存在性」查询
// 不过滤。管理员经 system-configs 通用端点软删该行后，PUT 升级矩阵会命中软删行、
// 只更新 value 而不清 deleted_at —— API 返回成功，但下一次 Load 仍看不到配置、
// 回落默认矩阵。这是「API 成功但数据库状态不正确」的商业交付阻断。
//
// 判别性：若把 Save 的查询改回不过滤 deleted_at，本用例的 Load 断言精确变红。
func TestEscalationMatrixStore_ReSaveAfterSoftDelete(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	store := NewSystemConfigEscalationMatrixStore(client, zap.NewNop().Sugar())
	const tenantID = 42

	initial := EscalationMatrix{
		"critical": {{Level: 1, AfterMinutes: 5, NotifyRoles: []string{"manager"}}},
	}
	require.NoError(t, store.Save(ctx, tenantID, initial), "初次保存应成功")
	loaded, err := store.Load(ctx, tenantID)
	require.NoError(t, err)
	require.Equal(t, initial, loaded, "初次保存后应能读回")

	// 模拟通用 system-configs 删除端点：软删升级矩阵所在行（不清空 value）。
	row, err := client.SystemConfig.Query().
		Where(systemconfig.KeyEQ(escalationMatrixConfigKey), systemconfig.TenantIDEQ(tenantID)).
		Only(ctx)
	require.NoError(t, err)
	_, err = client.SystemConfig.UpdateOneID(row.ID).
		Where(systemconfig.TenantIDEQ(tenantID), systemconfig.DeletedAtIsNil()).
		SetDeletedAt(time.Now()).Save(ctx)
	require.NoError(t, err)

	// 软删后 Load 应按约定回落默认（nil），这是缺陷的前提条件。
	loaded, err = store.Load(ctx, tenantID)
	require.NoError(t, err)
	require.Nil(t, loaded, "软删后 Load 应回落默认矩阵")

	// 再次通过 API 保存自定义矩阵——修复前命中软删行，state 不变。
	updated := EscalationMatrix{
		"critical": {{Level: 1, AfterMinutes: 7, NotifyRoles: []string{"it_admin"}}},
	}
	require.NoError(t, store.Save(ctx, tenantID, updated), "软删后再次保存应成功")

	loaded, err = store.Load(ctx, tenantID)
	require.NoError(t, err)
	require.Equal(t, updated, loaded, "软删后再次保存的配置必须可读回，不得静默回落默认")
}

// TestEscalationMatrixStore_DeleteIgnoresSoftDeletedRow 锁定 Delete 的幂等边界：
// 已经软删的行不应被 Delete 当作「现存配置」硬删除；它只应清理可见行。
func TestEscalationMatrixStore_DeleteIgnoresSoftDeletedRow(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	store := NewSystemConfigEscalationMatrixStore(client, zap.NewNop().Sugar())
	const tenantID = 77

	require.NoError(t, store.Save(ctx, tenantID, EscalationMatrix{
		"high": {{Level: 1, AfterMinutes: 10}},
	}))
	row, err := client.SystemConfig.Query().
		Where(systemconfig.KeyEQ(escalationMatrixConfigKey), systemconfig.TenantIDEQ(tenantID)).
		Only(ctx)
	require.NoError(t, err)

	// 软删同一行后 Delete 应幂等返回 nil（视为已删除）。
	_, err = client.SystemConfig.UpdateOneID(row.ID).SetDeletedAt(time.Now()).Save(ctx)
	require.NoError(t, err)
	require.NoError(t, store.Delete(ctx, tenantID), "对仅剩软删行的租户删除应幂等成功")

	// 软删行本身不应被硬删（历史留存）；用 Ent 直接查询验证。
	count, err := client.SystemConfig.Query().
		Where(systemconfig.ID(row.ID), systemconfig.DeletedAtNotNil()).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count, "Delete 不应物理清除软删历史行")
}

// TestEscalationMatrixStore_TenantIsolation 锁定租户边界：
// A 租户软删/重存不得影响 B 租户的升级矩阵。
func TestEscalationMatrixStore_TenantIsolation(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	store := NewSystemConfigEscalationMatrixStore(client, zap.NewNop().Sugar())

	matrixA := EscalationMatrix{"critical": {{Level: 1, AfterMinutes: 3}}}
	matrixB := EscalationMatrix{"critical": {{Level: 1, AfterMinutes: 99}}}
	require.NoError(t, store.Save(ctx, 1, matrixA))
	require.NoError(t, store.Save(ctx, 2, matrixB))

	rowA, err := client.SystemConfig.Query().
		Where(systemconfig.KeyEQ(escalationMatrixConfigKey), systemconfig.TenantIDEQ(1)).Only(ctx)
	require.NoError(t, err)
	_, err = client.SystemConfig.UpdateOneID(rowA.ID).SetDeletedAt(time.Now()).Save(ctx)
	require.NoError(t, err)
	require.NoError(t, store.Save(ctx, 1, matrixA))

	loadedB, err := store.Load(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, matrixB, loadedB, "租户 A 的软删/重存不得影响租户 B")

	// 防编译期 unused import：确保 *ent.Client 类型被显式引用。
	var _ *ent.Client = client
}
