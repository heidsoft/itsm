package migration

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// QA-0504 静态守卫：sla_violations 多态身份迁移必须被自发现器捡到且成对可回滚，
// 且 SQL 语义正确（去外键 + 按 tenant_id/ticket_type 重建未解决唯一索引）。
// 真实 PostgreSQL 行为由 internal/services/sla_violation_persistence_postgres_test.go
// 与 CI pg-integration-guard 的 QA-0504 步骤守卫。
func TestSLAViolationsPolymorphicIdentityMigration_DiscoveredAndPaired(t *testing.T) {
	migs, err := FilesystemMigrations("../migrations")
	require.NoError(t, err)

	var found *Migration
	for i := range migs {
		if migs[i].Version == "20270101_sla_violations_polymorphic_identity" {
			found = &migs[i]
			break
		}
	}
	require.NotNil(t, found, "迁移文件必须被目录自发现器识别（文件名 = 版本号）")

	up := strings.ToLower(found.SQLContent)
	assert.Contains(t, up, "drop constraint if exists sla_violations_tickets_sla_violations",
		"必须删除 ticket_id 上指向 tickets(id) 的单表外键（多态列不能绑定单表）")
	assert.Contains(t, up, "drop index if exists sla_violation_unique_open_idx",
		"IF NOT EXISTS 不会改变已有索引定义，必须先删旧索引再重建")
	assert.Contains(t, up, "(tenant_id, ticket_type, ticket_id, violation_type)",
		"未解决唯一索引必须按租户与聚合根类型隔离")

	require.NotEmpty(t, found.RollbackSQL, "迁移必须有 _down.sql 配对")
	down := strings.ToLower(found.RollbackSQL)
	assert.Contains(t, down, "(ticket_id, violation_type)",
		"回滚必须恢复旧未解决唯一索引定义")
	assert.NotContains(t, down, "add constraint sla_violations_tickets_sla_violations",
		"回滚不得盲目恢复 ticket_id 外键（修复后的事件/问题违约没有同 ID 工单行）")
}
