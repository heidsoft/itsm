package change

import (
	"context"
	"testing"

	"itsm-backend/internal/datascope"

	"github.com/stretchr/testify/require"
)

// TestListChanges_IncludesDesignatedApprover 锁定 UIQA-06：
// 指定评审人能从详情批准，但变更列表此前只按 CreatedBy/AssigneeID 收窄，
// 导致该单在其列表中永远不出现。审批人范围必须来自 change_approval_chains，
// 且严格按 tenant_id 隔离；无关用户与非法用户仍看不到。
func TestListChanges_IncludesDesignatedApprover(t *testing.T) {
	svc, client, db, tenantID := setupChangeChainTest(t)
	ctx := context.Background()

	creator := mkChangeUser(t, client, tenantID, "end_user")
	approver := mkChangeUser(t, client, tenantID, "manager")
	outsider := mkChangeUser(t, client, tenantID, "technician")
	changeID := mkChangeDraft(t, client, tenantID, creator)

	_, err := db.ExecContext(ctx, `
		INSERT INTO change_approval_chains
			(change_id, tenant_id, level, approver_id, role, status, is_required, approval_type, threshold, created_at)
		VALUES ($1, $2, 1, $3, 'manager', 'pending', 1, 'serial', 1, CURRENT_TIMESTAMP)
	`, changeID, tenantID, approver)
	require.NoError(t, err)

	// 跨租户诱饵：同一个 user_id 在别的租户是另一张单的审批人，不得扩大本租户可见集合。
	_, err = db.ExecContext(ctx, `
		INSERT INTO change_approval_chains
			(change_id, tenant_id, level, approver_id, role, status, is_required, approval_type, threshold, created_at)
		VALUES (999999, $1, 1, $2, 'manager', 'pending', 1, 'serial', 1, CURRENT_TIMESTAMP)
	`, tenantID+1000, approver)
	require.NoError(t, err)

	visibleIDs := func(userID int) []int {
		t.Helper()
		list, total, err := svc.repo.List(ctx, tenantID, 1, 50, "", "", "", datascope.DataScopeOwnedOrAssigned, userID)
		require.NoError(t, err)
		require.Equal(t, len(list), total)
		ids := make([]int, 0, len(list))
		for _, c := range list {
			ids = append(ids, c.ID)
		}
		return ids
	}

	require.Contains(t, visibleIDs(approver), changeID, "指定评审人必须能在变更列表看到该单")
	require.Contains(t, visibleIDs(creator), changeID, "创建人仍应看到自己的单")
	require.NotContains(t, visibleIDs(outsider), changeID, "无关用户不得看到该单")
	require.NotContains(t, visibleIDs(approver), 999999, "跨租户审批链不得扩大可见范围")
	require.Empty(t, visibleIDs(0), "user_id<=0 必须 fail-closed 返回空集")
}
