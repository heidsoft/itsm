package migration

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	"itsm-backend/ent"
	"itsm-backend/ent/migrate"
)

// This file is the measured proof for P0-3: users.email moves from a
// table-wide unique key (which lets a soft-deleted row occupy the address
// forever) to a partial unique index that only covers live rows.
//
// It runs the real bytes of migrations/20261206_users_email_active_unique.sql
// (and its _down) against throwaway PostgreSQL schemas, so a typo in either
// file cannot pass review. The harness helpers live in
// user_username_tenant_unique_postgres_test.go and require
// ITSM_INITIALIZATION_TEST_DSN to point at an isolated itsm_init_test_<name>
// database; without it these tests skip.

const userEmailActiveUniqueVersion = "20261206_users_email_active_unique"

// legacyUsersEmailDDL mirrors the production shape before this migration:
// email carries an inline UNIQUE constraint, PostgreSQL names it
// users_email_key, and soft-delete is expressed by a nullable deleted_at.
const legacyUsersEmailDDL = `
CREATE TABLE users (
	id serial PRIMARY KEY,
	username text NOT NULL UNIQUE,
	email text NOT NULL UNIQUE,
	name text NOT NULL,
	password_hash text NOT NULL,
	active boolean NOT NULL DEFAULT true,
	tenant_id integer NOT NULL,
	deleted_at timestamptz NULL
)`

func migrationDownSQL(t *testing.T, version string) string {
	t.Helper()
	migs, err := FilesystemMigrations("../migrations")
	require.NoError(t, err)
	for _, m := range migs {
		if m.Version == version {
			require.NotEmpty(t, m.RollbackSQL, "%s must carry rollback SQL", version)
			return m.RollbackSQL
		}
	}
	t.Fatalf("migration %s not discovered on disk", version)
	return ""
}

func insertUserEmail(t *testing.T, ctx context.Context, db *sql.DB, tenantID int, username, email string, deleted bool) error {
	t.Helper()
	if deleted {
		_, err := db.ExecContext(ctx,
			`INSERT INTO users (username, email, name, password_hash, tenant_id, deleted_at)
			 VALUES ($1, $2, $3, 'x', $4, now())`,
			username, email, username, tenantID)
		return err
	}
	_, err := db.ExecContext(ctx,
		`INSERT INTO users (username, email, name, password_hash, tenant_id)
		 VALUES ($1, $2, $3, 'x', $4)`,
		username, email, username, tenantID)
	return err
}

// uniqueEmailIndexes returns every unique index on users(email), with the
// index definition so partial predicates can be asserted instead of assumed.
func uniqueEmailIndexes(t *testing.T, ctx context.Context, db *sql.DB, schema string) map[string]string {
	t.Helper()
	// Join through the index OID instead of matching index names across
	// schemas: sibling throwaway schemas can carry the same index name.
	rows, err := db.QueryContext(ctx, `
		SELECT ci.relname, pg_get_indexdef(x.indexrelid)
		FROM pg_index x
		JOIN pg_class ct ON ct.oid = x.indrelid
		JOIN pg_namespace n ON n.oid = ct.relnamespace
		JOIN pg_class ci ON ci.oid = x.indexrelid
		JOIN pg_attribute a ON a.attrelid = ct.oid AND a.attnum = ANY (x.indkey)
		WHERE n.nspname = $1 AND ct.relname = 'users' AND x.indisunique
		  AND a.attname = 'email'`, schema)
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

// TestUserEmailActiveUniqueMigration_AllowsReuseAfterSoftDelete 是核心证明：
// 迁移前墓碑永久占用邮箱；迁移后活跃账号仍互斥，但软删账号不再占位。
func TestUserEmailActiveUniqueMigration_AllowsReuseAfterSoftDelete(t *testing.T) {
	ctx, db := newUserUniqueTestSchema(t)
	schema := schemaOfTestDB(t, ctx, db)

	_, err := db.ExecContext(ctx, legacyUsersEmailDDL)
	require.NoError(t, err)

	require.NoError(t, insertUserEmail(t, ctx, db, 1, "alice-old", "alice@example.com", false))
	_, err = db.ExecContext(ctx, `UPDATE users SET deleted_at = now() WHERE username = 'alice-old'`)
	require.NoError(t, err)

	// Pre-fix behaviour, asserted rather than assumed: even a tombstone blocks
	// the address, which is the defect this migration removes.
	requireUniqueViolation(t, insertUserEmail(t, ctx, db, 1, "alice-new", "alice@example.com", false),
		"legacy global email key must still block reuse after soft delete")

	_, err = db.ExecContext(ctx, migrationSQL(t, userEmailActiveUniqueVersion))
	require.NoError(t, err, "migration must apply cleanly to the legacy shape")

	// Re-registering the address now works because the tombstone is excluded.
	require.NoError(t, insertUserEmail(t, ctx, db, 1, "alice-new", "alice@example.com", false),
		"a soft-deleted account must not occupy its email forever")
	// ... while two live accounts still cannot share one address.
	requireUniqueViolation(t, insertUserEmail(t, ctx, db, 2, "alice-other", "alice@example.com", false),
		"active email uniqueness must still be enforced across the whole platform")

	indexes := uniqueEmailIndexes(t, ctx, db, schema)
	require.NotContains(t, indexes, "users_email_key", "the legacy table-wide key must be gone")
	def, ok := indexes["users_email_active_unique"]
	require.True(t, ok, "partial unique index must exist after migration")
	require.Contains(t, def, "WHERE (deleted_at IS NULL)",
		"email uniqueness must only cover live rows")
}

// TestUserEmailActiveUniqueMigration_RefusesActiveDuplicates locks the
// "detect first, never silently deduplicate" rule.
func TestUserEmailActiveUniqueMigration_RefusesActiveDuplicates(t *testing.T) {
	ctx, db := newUserUniqueTestSchema(t)
	schema := schemaOfTestDB(t, ctx, db)

	_, err := db.ExecContext(ctx, legacyUsersEmailDDL)
	require.NoError(t, err)
	// Two live rows can only share an email once the legacy key is gone, so
	// drop it by hand to reach the state the guard must catch.
	_, err = db.ExecContext(ctx, `ALTER TABLE users DROP CONSTRAINT users_email_key`)
	require.NoError(t, err)
	require.NoError(t, insertUserEmail(t, ctx, db, 1, "dup-1", "dup@example.com", false))
	require.NoError(t, insertUserEmail(t, ctx, db, 2, "dup-2", "dup@example.com", false))

	_, err = db.ExecContext(ctx, migrationSQL(t, userEmailActiveUniqueVersion))
	require.Error(t, err, "duplicate active emails must abort the migration")
	require.Contains(t, err.Error(), "active email group")
	// The guard runs before any DDL, and the migration runs in one transaction,
	// so a failing run must not leave a half-applied index set behind.
	require.NotContains(t, uniqueEmailIndexes(t, ctx, db, schema), "users_email_active_unique")
}

// TestUserEmailActiveUniqueMigration_MatchesGeneratedEntSchema 防止两套真相：
// ent 自动建表不得再声明 email 全表唯一，版本化迁移必须可重复执行且与 schema 收敛。
func TestUserEmailActiveUniqueMigration_MatchesGeneratedEntSchema(t *testing.T) {
	ctx, db := newUserUniqueTestSchema(t)
	schema := schemaOfTestDB(t, ctx, db)

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	require.NoError(t, client.Schema.Create(ctx))

	require.False(t, usersEmailColumnUniqueFromGeneratedSchema(t),
		"ent schema must not re-declare a table-wide unique key on users.email")

	script := migrationSQL(t, userEmailActiveUniqueVersion)
	for round := 1; round <= 2; round++ {
		_, err := db.ExecContext(ctx, script)
		require.NoErrorf(t, err, "migration must be idempotent on an ent-managed database (round %d)", round)
	}

	indexes := uniqueEmailIndexes(t, ctx, db, schema)
	require.Contains(t, indexes["users_email_active_unique"], "WHERE (deleted_at IS NULL)")

	// Drive the writes through ent so created_at/updated_at keep their
	// generated defaults and the FK to tenants is satisfied. Production
	// creates users this way, not with hand-written INSERTs.
	tenant, err := client.Tenant.Create().
		SetName("email-unique").SetCode("email-unique").Save(ctx)
	require.NoError(t, err)

	createUser := func(username string) (*ent.User, error) {
		return client.User.Create().
			SetUsername(username).
			SetEmail("ent@example.com").
			SetName(username).
			SetPasswordHash("x").
			SetTenantID(tenant.ID).
			Save(ctx)
	}

	old, err := createUser("ent-old")
	require.NoError(t, err)
	require.NoError(t, client.User.UpdateOneID(old.ID).SetDeletedAt(time.Now()).Exec(ctx), "soft delete the first account")
	_, err = createUser("ent-new")
	require.NoError(t, err, "a soft-deleted account must not occupy its email")

	_, err = createUser("ent-dup")
	requireUniqueViolation(t, err, "two live rows with the same email must still be rejected")
}

// TestUserEmailActiveUniqueMigration_DownRequiresNoDuplicateEmails 证明回滚是
// 有前提的：只要还存在 active/墓碑共用 email，就必须显式失败；清理后才能恢复
// 全表唯一。
func TestUserEmailActiveUniqueMigration_DownRequiresNoDuplicateEmails(t *testing.T) {
	ctx, db := newUserUniqueTestSchema(t)
	schema := schemaOfTestDB(t, ctx, db)

	_, err := db.ExecContext(ctx, legacyUsersEmailDDL)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, migrationSQL(t, userEmailActiveUniqueVersion))
	require.NoError(t, err)

	require.NoError(t, insertUserEmail(t, ctx, db, 1, "keep", "shared@example.com", false))
	require.NoError(t, insertUserEmail(t, ctx, db, 1, "gone", "shared@example.com", true))

	_, err = db.ExecContext(ctx, migrationDownSQL(t, userEmailActiveUniqueVersion))
	require.Error(t, err, "down must refuse while active and tombstone rows share an email")
	require.Contains(t, err.Error(), "shared across active/soft-deleted")

	// Once the tombstone is removed, the rollback is legal again.
	_, err = db.ExecContext(ctx, `DELETE FROM users WHERE deleted_at IS NOT NULL`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, migrationDownSQL(t, userEmailActiveUniqueVersion))
	require.NoError(t, err)

	indexes := uniqueEmailIndexes(t, ctx, db, schema)
	require.Contains(t, indexes, "users_email_key", "rollback must restore the table-wide unique key")
	require.NotContains(t, indexes, "users_email_active_unique")
	requireUniqueViolation(t, insertUserEmail(t, ctx, db, 1, "again", "shared@example.com", true),
		"after rollback even a tombstone must occupy the email again")
}

func usersEmailColumnUniqueFromGeneratedSchema(t *testing.T) bool {
	t.Helper()
	for _, c := range migrate.UsersColumns {
		if c.Name == "email" {
			return c.Unique
		}
	}
	t.Fatal("generated ent schema has no users.email column")
	return false
}
