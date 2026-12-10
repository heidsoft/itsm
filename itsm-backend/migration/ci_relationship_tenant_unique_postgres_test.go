package migration

import (
	"context"
	"database/sql"
	"sort"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	"itsm-backend/ent"
	"itsm-backend/ent/migrate"
)

// This file is the measured proof for P0-4: the ci_relationships dedupe key
// moves from (source_ci_id, target_ci_id, relationship_type) to include
// tenant_id, so the uniqueness contract matches the tenant isolation model.
//
// It runs the real bytes of migrations/20261206_ci_relationship_tenant_unique.sql
// (and its _down) against throwaway PostgreSQL schemas, so a typo in either
// file cannot pass review. Harness helpers live in
// user_username_tenant_unique_postgres_test.go and require
// ITSM_INITIALIZATION_TEST_DSN to point at itsm_init_test_<name>.

const (
	ciRelationshipTenantUniqueVersion = "20261206_ci_relationship_tenant_unique"
	// ciRelationshipTenantUniqueIndex must stay <= 63 bytes (PostgreSQL's
	// identifier limit) and be byte-identical to the StorageKey in
	// ent/schema/ci_relationship.go; MatchesGeneratedEntSchema asserts both.
	ciRelationshipTenantUniqueIndex = "cirelationship_tenant_source_target_type"
)

// legacyCIRelationshipDDL reproduces the pre-fix shape: relationship unique key
// without tenant_id, tenant_id nullable (as left by 20260614), and FKs to the
// CIs that the relationship connects.
const legacyCIRelationshipDDL = `
CREATE TABLE configuration_items (
	id serial PRIMARY KEY,
	tenant_id integer NOT NULL
);
CREATE TABLE ci_relationships (
	id serial PRIMARY KEY,
	tenant_id integer NULL,
	relationship_type text NOT NULL,
	source_ci_id integer NOT NULL REFERENCES configuration_items (id),
	target_ci_id integer NOT NULL REFERENCES configuration_items (id)
);
CREATE UNIQUE INDEX cirelationship_source_ci_id_target_ci_id_relationship_type
	ON ci_relationships (source_ci_id, target_ci_id, relationship_type)`

func createCI(t *testing.T, ctx context.Context, db *sql.DB, id, tenantID int) {
	t.Helper()
	_, err := db.ExecContext(ctx,
		`INSERT INTO configuration_items (id, tenant_id) VALUES ($1, $2)`, id, tenantID)
	require.NoError(t, err)
}

func insertCIRelationship(t *testing.T, ctx context.Context, db *sql.DB, tenantID, sourceID, targetID int, relationshipType string) error {
	t.Helper()
	_, err := db.ExecContext(ctx,
		`INSERT INTO ci_relationships (tenant_id, source_ci_id, target_ci_id, relationship_type)
		 VALUES ($1, $2, $3, $4)`, tenantID, sourceID, targetID, relationshipType)
	return err
}

// uniqueCIRelationshipIndexes returns index name -> definition for every
// unique index on ci_relationships in the throwaway schema.
func uniqueCIRelationshipIndexes(t *testing.T, ctx context.Context, db *sql.DB, schema string) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `
		SELECT ci.relname, pg_get_indexdef(x.indexrelid)
		FROM pg_index x
		JOIN pg_class ct ON ct.oid = x.indrelid
		JOIN pg_namespace n ON n.oid = ct.relnamespace
		JOIN pg_class ci ON ci.oid = x.indexrelid
		WHERE n.nspname = $1 AND ct.relname = 'ci_relationships' AND x.indisunique
		  AND NOT x.indisprimary`, schema)
	require.NoError(t, err)
	defer rows.Close()

	indexes := map[string]string{}
	for rows.Next() {
		var name, def string
		require.NoError(t, rows.Scan(&name, &def))
		indexes[name] = def
	}
	require.NoError(t, rows.Err())
	return indexes
}

func uniqueCIRelationshipIndexNames(t *testing.T, ctx context.Context, db *sql.DB, schema string) []string {
	t.Helper()
	indexes := uniqueCIRelationshipIndexes(t, ctx, db, schema)
	names := make([]string, 0, len(indexes))
	for name := range indexes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// TestCIRelationshipTenantUniqueMigration_ReplacesGlobalKeyWithTenantScope 证明
// 迁移把唯一键替换为带 tenant_id 的版本：两个租户可以各自建模同一条逻辑关系，
// 同租户重复关系仍被拒绝。
func TestCIRelationshipTenantUniqueMigration_ReplacesGlobalKeyWithTenantScope(t *testing.T) {
	ctx, db := newUserUniqueTestSchema(t)
	schema := schemaOfTestDB(t, ctx, db)

	_, err := db.ExecContext(ctx, legacyCIRelationshipDDL)
	require.NoError(t, err)
	createCI(t, ctx, db, 101, 1)
	createCI(t, ctx, db, 102, 1)
	createCI(t, ctx, db, 201, 2)
	createCI(t, ctx, db, 202, 2)

	require.NoError(t, insertCIRelationship(t, ctx, db, 1, 101, 102, "depends_on"))
	// Pre-fix behaviour, asserted rather than assumed.
	requireUniqueViolation(t, insertCIRelationship(t, ctx, db, 1, 101, 102, "depends_on"),
		"the legacy global relationship key must still reject a same-tenant duplicate")
	require.Equal(t, []string{"cirelationship_source_ci_id_target_ci_id_relationship_type"},
		uniqueCIRelationshipIndexNames(t, ctx, db, schema))

	_, err = db.ExecContext(ctx, migrationSQL(t, ciRelationshipTenantUniqueVersion))
	require.NoError(t, err, "migration must apply cleanly to the legacy shape")

	// Each tenant can model the same logical relation with its own CIs.
	require.NoError(t, insertCIRelationship(t, ctx, db, 2, 201, 202, "depends_on"))
	// ... and same-tenant duplicates are still rejected by the new key.
	requireUniqueViolation(t, insertCIRelationship(t, ctx, db, 1, 101, 102, "depends_on"),
		"per-tenant relationship uniqueness must still be enforced")

	indexes := uniqueCIRelationshipIndexes(t, ctx, db, schema)
	require.NotContains(t, indexes, "cirelationship_source_ci_id_target_ci_id_relationship_type",
		"the legacy global index must be gone")
	def, ok := indexes[ciRelationshipTenantUniqueIndex]
	require.True(t, ok, "tenant-scoped unique index must exist after migration")
	require.Contains(t, def, "(tenant_id, source_ci_id, target_ci_id, relationship_type)",
		"the unique key must start with tenant_id")
}

// TestCIRelationshipTenantUniqueMigration_RefusesCrossTenantRows 锁定「先校验
// 租户归属再建索引」：relationship 的 tenant 与 source/target CI 的 tenant 不一致
// 属于越界数据，必须让迁移显式失败，而不是把越界关系纳入新唯一键。
func TestCIRelationshipTenantUniqueMigration_RefusesCrossTenantRows(t *testing.T) {
	ctx, db := newUserUniqueTestSchema(t)
	schema := schemaOfTestDB(t, ctx, db)

	_, err := db.ExecContext(ctx, legacyCIRelationshipDDL)
	require.NoError(t, err)
	createCI(t, ctx, db, 101, 1)
	createCI(t, ctx, db, 102, 1)
	createCI(t, ctx, db, 202, 2)

	// Source belongs to tenant 1, target to tenant 2: a cross-tenant edge the
	// legacy unique index happily accepts.
	require.NoError(t, insertCIRelationship(t, ctx, db, 1, 101, 202, "depends_on"))

	_, err = db.ExecContext(ctx, migrationSQL(t, ciRelationshipTenantUniqueVersion))
	require.Error(t, err, "tenant mismatch between relationship and CIs must abort the migration")
	require.Contains(t, err.Error(), "disagrees with the source or target CI tenant")
	require.NotContains(t, uniqueCIRelationshipIndexes(t, ctx, db, schema),
		ciRelationshipTenantUniqueIndex)

	// After the edge is removed, the same migration applies.
	_, err = db.ExecContext(ctx, `DELETE FROM ci_relationships WHERE source_ci_id = 101 AND target_ci_id = 202`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, migrationSQL(t, ciRelationshipTenantUniqueVersion))
	require.NoError(t, err)
}

// TestCIRelationshipTenantUniqueMigration_RefusesNullTenantRows 覆盖 20260614
// 回填的真实残留：source CI 已缺失时 tenant_id 会留在 NULL，而 NULL 在唯一索引
// 里互不相等、相当于绕过租户唯一键。迁移必须把这类行也算作越界并拒绝。
func TestCIRelationshipTenantUniqueMigration_RefusesNullTenantRows(t *testing.T) {
	ctx, db := newUserUniqueTestSchema(t)
	schema := schemaOfTestDB(t, ctx, db)

	_, err := db.ExecContext(ctx, legacyCIRelationshipDDL)
	require.NoError(t, err)
	createCI(t, ctx, db, 101, 1)
	createCI(t, ctx, db, 102, 1)

	_, err = db.ExecContext(ctx,
		`INSERT INTO ci_relationships (tenant_id, source_ci_id, target_ci_id, relationship_type)
		 VALUES (NULL, 101, 102, 'depends_on')`)
	require.NoError(t, err)

	_, err = db.ExecContext(ctx, migrationSQL(t, ciRelationshipTenantUniqueVersion))
	require.Error(t, err, "a NULL tenant_id would silently escape the tenant-scoped unique key")
	require.Contains(t, err.Error(), "disagrees with the source or target CI tenant")
	require.NotContains(t, uniqueCIRelationshipIndexes(t, ctx, db, schema),
		ciRelationshipTenantUniqueIndex)
}

// TestCIRelationshipTenantUniqueMigration_RefusesExistingDuplicates 锁定
// 「先检测再建索引」：同租户重复关系必须让迁移报错，且不留下新索引。
func TestCIRelationshipTenantUniqueMigration_RefusesExistingDuplicates(t *testing.T) {
	ctx, db := newUserUniqueTestSchema(t)
	schema := schemaOfTestDB(t, ctx, db)

	_, err := db.ExecContext(ctx, legacyCIRelationshipDDL)
	require.NoError(t, err)
	createCI(t, ctx, db, 101, 1)
	createCI(t, ctx, db, 102, 1)
	// Duplicates under the legacy key can only exist once that key is gone.
	_, err = db.ExecContext(ctx, `DROP INDEX cirelationship_source_ci_id_target_ci_id_relationship_type`)
	require.NoError(t, err)
	require.NoError(t, insertCIRelationship(t, ctx, db, 1, 101, 102, "depends_on"))
	require.NoError(t, insertCIRelationship(t, ctx, db, 1, 101, 102, "depends_on"))

	_, err = db.ExecContext(ctx, migrationSQL(t, ciRelationshipTenantUniqueVersion))
	require.Error(t, err, "duplicate (tenant_id, source, target, type) rows must abort the migration")
	require.Contains(t, err.Error(), "duplicated")
	require.NotContains(t, uniqueCIRelationshipIndexes(t, ctx, db, schema),
		ciRelationshipTenantUniqueIndex,
		"the failing migration must not leave a half-applied index")
}

// TestCIRelationshipTenantUniqueMigration_MatchesGeneratedEntSchema 防止两套真相：
// ent 自动建表与版本化迁移必须收敛到同一个索引名与列顺序，迁移可重复执行。
func TestCIRelationshipTenantUniqueMigration_MatchesGeneratedEntSchema(t *testing.T) {
	ctx, db := newUserUniqueTestSchema(t)
	schema := schemaOfTestDB(t, ctx, db)

	// Assert the generated Ent schema first: the DB introspection below must
	// agree with what migrate/schema.go says, not only with the SQL file.
	generatedName, generatedColumns := ciRelationshipUniqueIndexFromGeneratedSchema(t)
	require.Equal(t, []string{"tenant_id", "source_ci_id", "target_ci_id", "relationship_type"}, generatedColumns,
		"ent schema must declare tenant_id first in the ci_relationships unique key")
	require.Equal(t, ciRelationshipTenantUniqueIndex, generatedName,
		"generated index name must match the migration byte for byte")
	require.LessOrEqual(t, len(generatedName), 63,
		"index name must fit PostgreSQL's 63-byte identifier limit, otherwise ent and raw SQL truncate differently")

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	require.NoError(t, client.Schema.Create(ctx))

	require.Equal(t, []string{generatedName}, uniqueCIRelationshipIndexNames(t, ctx, db, schema),
		"ent must generate exactly the tenant-scoped unique index")
	require.Contains(t, uniqueCIRelationshipIndexes(t, ctx, db, schema)[generatedName],
		"(tenant_id, source_ci_id, target_ci_id, relationship_type)",
		"the index must actually cover the tenant-scoped columns in order, not just carry the right name")

	script := migrationSQL(t, ciRelationshipTenantUniqueVersion)
	for round := 1; round <= 2; round++ {
		_, err := db.ExecContext(ctx, script)
		require.NoErrorf(t, err, "migration must be idempotent on an ent-managed database (round %d)", round)
	}
	require.Equal(t, []string{generatedName}, uniqueCIRelationshipIndexNames(t, ctx, db, schema))
}

// TestCIRelationshipTenantUniqueMigration_DownRequiresNoCrossTenantDuplicates 证明
// 回滚是有前提的：只要还有跨租户的 (source, target, type) 重复，就必须显式失败；
// 清理后才能恢复旧的全局唯一索引。
func TestCIRelationshipTenantUniqueMigration_DownRequiresNoCrossTenantDuplicates(t *testing.T) {
	ctx, db := newUserUniqueTestSchema(t)
	schema := schemaOfTestDB(t, ctx, db)

	_, err := db.ExecContext(ctx, legacyCIRelationshipDDL)
	require.NoError(t, err)
	createCI(t, ctx, db, 101, 1)
	createCI(t, ctx, db, 102, 1)
	_, err = db.ExecContext(ctx, migrationSQL(t, ciRelationshipTenantUniqueVersion))
	require.NoError(t, err)

	// Same CI pair recorded under two tenants: legal under the tenant-scoped
	// key, illegal under the legacy global key.
	require.NoError(t, insertCIRelationship(t, ctx, db, 1, 101, 102, "depends_on"))
	require.NoError(t, insertCIRelationship(t, ctx, db, 2, 101, 102, "depends_on"))

	_, err = db.ExecContext(ctx, migrationDownSQL(t, ciRelationshipTenantUniqueVersion))
	require.Error(t, err, "down must refuse while tenants share one relationship triple")
	require.Contains(t, err.Error(), "spanning multiple tenants")

	_, err = db.ExecContext(ctx, `DELETE FROM ci_relationships WHERE tenant_id = 2`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, migrationDownSQL(t, ciRelationshipTenantUniqueVersion))
	require.NoError(t, err)

	indexes := uniqueCIRelationshipIndexes(t, ctx, db, schema)
	require.Contains(t, indexes, "cirelationship_source_ci_id_target_ci_id_relationship_type",
		"rollback must restore the legacy global index")
	require.NotContains(t, indexes, ciRelationshipTenantUniqueIndex)
	requireUniqueViolation(t, insertCIRelationship(t, ctx, db, 2, 101, 102, "depends_on"),
		"after rollback any tenant duplicate must be rejected again")
}

// ciRelationshipUniqueIndexFromGeneratedSchema reads the unique index Ent
// generated for ci_relationships straight out of migrate/schema.go.
func ciRelationshipUniqueIndexFromGeneratedSchema(t *testing.T) (string, []string) {
	t.Helper()
	for _, idx := range migrate.CiRelationshipsTable.Indexes {
		if !idx.Unique || len(idx.Columns) != 4 {
			continue
		}
		columns := make([]string, 0, len(idx.Columns))
		for _, col := range idx.Columns {
			columns = append(columns, col.Name)
		}
		return idx.Name, columns
	}
	t.Fatal("generated ent schema has no unique 4-column index on ci_relationships")
	return "", nil
}
