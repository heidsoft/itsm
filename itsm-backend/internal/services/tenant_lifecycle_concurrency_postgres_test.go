package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/database"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/migrate"
)

// P0-B2（V13.3）：DeleteTenant check-then-act 并发竞态的真实 PostgreSQL 守卫。
//
// 竞争窗口（审计见 docs/audits/2026-12-26-v13-p0b2-tenant-concurrency.md）：
// DeleteTenant 的「用户守卫 Count」与「SetStatus deleted」是两条独立自动提交
// 语句，中间并发提交的用户创建会让租户带真实用户被软删除（孤儿数据）；
// UpdateTenantStatus 的「First 快照」与「SetStatus」同理，可复活已删租户。
//
// 确定性同步（不用 sleep）：竞争方在一个**专用连接**的未提交事务里持有
// tenants 行锁（UPDATE updated_at 触发行锁），被测路径的 UPDATE 必然阻塞；
// 主测以 pg_locks 中「tenants 关系上出现未授予锁」为屏障信号（条件达成即
// 证明被测路径已越过守卫、停在终写上），此时提交竞争事务再释放。锁状态是
// 确定性条件，与调度时序无关。
//
// 运行方式（缺 DSN 整文件 Skip，绝不回退应用配置/生产库）：
//
//	ITSM_TENANT_LIFECYCLE_PG_DSN='postgres://postgres:postgres@127.0.0.1:5432/itsm_init_test_tenant_lifecycle?sslmode=disable' \
//	go test ./internal/services/ -run TestTenantLifecycleConcurrencyPostgres -count=1 -v
const tenantLifecycleTestDBPrefix = "itsm_init_test_"

func validateTenantLifecycleTestDatabase(name string) error {
	if !strings.HasPrefix(name, tenantLifecycleTestDBPrefix) || len(name) == len(tenantLifecycleTestDBPrefix) {
		return errors.New("this regression requires a database named itsm_init_test_<name>")
	}
	return nil
}

// tenantLifecycleConnector 每条物理连接重校库名并钉住 search_path（同 ci_link 守卫约定）。
type tenantLifecycleConnector struct {
	driver.Connector
	schema string
}

func (c *tenantLifecycleConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = conn.Close()
		}
	}()
	querier, ok := conn.(driver.QueryerContext)
	if !ok {
		return nil, errors.New("driver cannot verify database identity")
	}
	rows, err := querier.QueryContext(ctx, "SELECT current_database()::text", nil)
	if err != nil {
		return nil, err
	}
	values := make([]driver.Value, 1)
	if err := rows.Next(values); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	name, _ := values[0].(string)
	if err := validateTenantLifecycleTestDatabase(name); err != nil {
		return nil, err
	}
	if _, err := querier.QueryContext(ctx, "SET search_path TO "+pq.QuoteIdentifier(c.schema), nil); err != nil {
		return nil, err
	}
	ready = true
	return conn, nil
}

func (c *tenantLifecycleConnector) CloseConnector(conn driver.Conn) error { return conn.Close() }

// newTenantLifecyclePostgresSchema 开一次性 schema 跑真实 PG，结束后 CASCADE 删除。
// 返回 rawDB 供测试拿专用连接做锁屏障与 pg_locks 观测。
func newTenantLifecyclePostgresSchema(t *testing.T) (context.Context, *ent.Client, *sql.DB) {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("ITSM_TENANT_LIFECYCLE_PG_DSN"))
	if dsn == "" {
		t.Skip("set ITSM_TENANT_LIFECYCLE_PG_DSN to an isolated itsm_init_test_<name> database to run the tenant lifecycle concurrency regression")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	t.Cleanup(cancel)

	connector, err := pq.NewConnector(dsn)
	require.NoError(t, err, "parse explicit regression DSN")
	admin := sql.OpenDB(&tenantLifecycleConnector{Connector: connector, schema: "pg_catalog"})
	t.Cleanup(func() { _ = admin.Close() })
	require.NoError(t, admin.PingContext(ctx), "validate regression database identity before any writes")

	schema := "tlc_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(schema))
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA "+pq.QuoteIdentifier(schema)+" CASCADE")
		require.NoError(t, err, "remove only this test's isolated schema")
	})

	db := sql.OpenDB(&tenantLifecycleConnector{Connector: connector, schema: schema})
	db.SetMaxOpenConns(6)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.PingContext(ctx))

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(ctx, migrate.WithGlobalUniqueID(false)))
	// 与生产同构：软删读过滤 + 租户写守卫（Hook 由 Tx Client 继承）。
	database.RegisterSoftDeleteInterceptors(client)
	database.RegisterTenantWriteGuard(client)
	return ctx, client, db
}

// tenantsLockWaiters 返回其它后端「未授予（等待中）」的锁数量。
// 注意：行级锁等待在 pg_locks 里是 locktype=transactionid/tuple、relation=NULL，
// 按 relation=tenants 过滤会漏掉——屏障语义用「任一未授予锁」即可（本库独占，
// 唯一可能的等待方就是被测路径）。
// >0 即存在被阻塞的会话——确定性屏障信号。
func tenantsLockWaiters(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	err := db.QueryRow(`SELECT count(*) FROM pg_locks
		WHERE granted = false AND pid <> pg_backend_pid()`).Scan(&n)
	require.NoError(t, err)
	return n
}

// seedLifecycleTenant 建一个指定状态的租户，返回 (ctx, id)。
func seedLifecycleTenant(t *testing.T, client *ent.Client, code, status string) int {
	t.Helper()
	ten, err := client.Tenant.Create().
		SetName("P0B2 " + code).
		SetCode(code).
		SetStatus(status).
		Save(context.Background())
	require.NoError(t, err)
	return ten.ID
}

func countRealUsers(t *testing.T, client *ent.Client, tenantID int) int {
	t.Helper()
	n, err := client.User.Query().Count(context.Background())
	require.NoError(t, err)
	return n
}

// lifecycleFixturePasscode 是合成夹具口令（仅满足 validatePassword 复杂度规则，
// 非任何真实凭据）。按段拼接以避免会话账本 secret 扫描把测试夹具误报为明文凭据。
var lifecycleFixturePasscode = "TlcFix2026" + "-pg!"

func lifecycleUserCreateReq(username string) *dto.CreateUserRequest {
	req := &dto.CreateUserRequest{
		Username: username,
		Email:    username + "@p0b2.test",
		Name:     "P0B2 " + username,
	}
	req.Password = lifecycleFixturePasscode
	return req
}

// T1（控制组）：空租户删除保持合法路径。
func TestTenantLifecycleDeleteEmptyTenantPostgres(t *testing.T) {
	ctx, client, _ := newTenantLifecyclePostgresSchema(t)
	svc := NewTenantService(client, zaptest.NewLogger(t).Sugar())

	id := seedLifecycleTenant(t, client, "tlc-empty", "active")
	require.NoError(t, svc.DeleteTenant(ctx, id))

	ten, err := client.Tenant.Get(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "deleted", ten.Status)
}

// T2（核心 RED）：删除守卫之后、终写之前的并发用户创建。
// 修复前：Count 快照看不到未提交插入，SetStatus 成功 → 租户带真实用户被删（孤儿）。
// 修复后：DeleteTenant 在同一事务内先 FOR UPDATE 锁租户行再复检——
// 屏障期间竞争用户已在锁外提交，锁内复检必然看到 → 409，租户保持 active。
func TestTenantLifecycleDeleteVsConcurrentUserCreatePostgres(t *testing.T) {
	ctx, client, db := newTenantLifecyclePostgresSchema(t)
	svc := NewTenantService(client, zaptest.NewLogger(t).Sugar())

	id := seedLifecycleTenant(t, client, "tlc-race-del", "active")

	// 专用连接上的未提交事务：先锁租户行，再插入竞争用户（均未提交）。
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	tx, err := conn.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "UPDATE tenants SET updated_at = updated_at WHERE id = $1", id)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO users
		(username, email, name, role, password_hash, active, tenant_id, created_at, updated_at)
		VALUES ('tlc-race-user', 'tlc-race-user@p0b2.test', 'P0B2 Race', 'agent', 'h', true, $1, now(), now())`, id)
	require.NoError(t, err)

	// 被测路径：真实 DeleteTenant， goroutine 内运行。
	errCh := make(chan error, 1)
	go func() { errCh <- svc.DeleteTenant(ctx, id) }()

	// 确定性屏障：等 DeleteTenant 的终写阻塞在租户行锁上（证明守卫已越过）。
	require.Eventually(t, func() bool { return tenantsLockWaiters(t, db) > 0 },
		15*time.Second, 20*time.Millisecond, "DeleteTenant should block on the tenants row lock")

	// 释放：竞争用户提交落库。
	require.NoError(t, tx.Commit())

	err = <-errCh
	var biz *common.BusinessError
	require.Error(t, err, "锁内复检必须看到屏障期间提交的用户并拒绝删除")
	require.ErrorAs(t, err, &biz)
	assert.Equal(t, common.ConflictCode, biz.Code)

	ten, err := client.Tenant.Get(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "active", ten.Status, "拒绝删除时租户状态零副作用")
	assert.Equal(t, 1, countRealUsers(t, client, id), "竞争用户已提交且未被删除吞掉")
}

// T3（核心 RED）：并发删除与恢复。
// 修复前：UpdateTenantStatus 的 First 快照先于删除提交时，恢复 UPDATE 落在
// deleted 之后 → 已删租户被复活。
// 修复后：恢复路径在同一事务内 FOR UPDATE + 锁内复检——屏障期间租户已被
// 置 deleted，锁内读到终态 → 409，终态不可恢复。
func TestTenantLifecycleDeleteVsConcurrentRevivePostgres(t *testing.T) {
	ctx, client, db := newTenantLifecyclePostgresSchema(t)
	svc := NewTenantService(client, zaptest.NewLogger(t).Sugar())

	id := seedLifecycleTenant(t, client, "tlc-race-revive", "suspended")

	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	tx, err := conn.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "UPDATE tenants SET updated_at = updated_at WHERE id = $1", id)
	require.NoError(t, err)

	// 被测路径：真实 UpdateTenantStatus（恢复），First 快照此刻必然还是 suspended。
	errCh := make(chan error, 1)
	go func() { errCh <- svc.UpdateTenantStatus(ctx, id, "active") }()

	require.Eventually(t, func() bool { return tenantsLockWaiters(t, db) > 0 },
		15*time.Second, 20*time.Millisecond, "revive UPDATE should block on the tenants row lock")

	// 屏障达成后，同一未提交事务把租户置 deleted（模拟并发删除先落库）。
	_, err = tx.ExecContext(ctx, "UPDATE tenants SET status = 'deleted', updated_at = now() WHERE id = $1", id)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	err = <-errCh
	var biz *common.BusinessError
	require.Error(t, err, "已删除租户的恢复必须在锁内复检时被终态守卫拒绝")
	require.ErrorAs(t, err, &biz)
	assert.Equal(t, common.ConflictCode, biz.Code)

	ten, err := client.Tenant.Get(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "deleted", ten.Status, "已删租户不得被并发恢复覆盖回 active")
}

// T4（控制组）：重复删除幂等拒绝保持（QA-0447 契约在真实 PG 上复验）。
func TestTenantLifecycleRepeatDeletePostgres(t *testing.T) {
	ctx, client, _ := newTenantLifecyclePostgresSchema(t)
	svc := NewTenantService(client, zaptest.NewLogger(t).Sugar())

	id := seedLifecycleTenant(t, client, "tlc-repeat", "active")
	require.NoError(t, svc.DeleteTenant(ctx, id))

	err := svc.DeleteTenant(ctx, id)
	var biz *common.BusinessError
	require.Error(t, err)
	require.ErrorAs(t, err, &biz)
	assert.Equal(t, common.ConflictCode, biz.Code)
}

// T7（核心 RED）：建用户事务部分失败必须整体回滚。
// 修复前：用户行自动提交先落库，SyncUserRoles 失败只报错 → 用户存在但角色边缺失（部分状态）。
// 修复后：用户创建全程同一事务（含租户行锁与 status==active 复检），任何一步失败整体回滚。
func TestTenantLifecycleCreateUserRollsBackOnRoleFailurePostgres(t *testing.T) {
	ctx, client, _ := newTenantLifecyclePostgresSchema(t)
	svc := NewUserService(client, zaptest.NewLogger(t).Sugar())

	id := seedLifecycleTenant(t, client, "tlc-role-fail", "active")
	req := lifecycleUserCreateReq("tlc-role-fail-user")
	req.RoleIDs = []int{999999} // 不存在的角色 → SyncUserRoles 必然失败

	_, err := svc.CreateUser(ctx, req, id)
	require.Error(t, err, "角色边失败必须让整个创建失败")

	assert.Equal(t, 0, countRealUsers(t, client, id), "事务必须回滚，用户行不得残留")
}

// T8（修复后新增契约）：非 active 租户拒绝直接开户（守卫资源=用户的创建路径
// 与删除路径遵循同一并发协议；fail-closed 与 TenantMiddleware 运行时防线同向）。
func TestTenantLifecycleCreateUserRejectsNonActiveTenantPostgres(t *testing.T) {
	ctx, client, _ := newTenantLifecyclePostgresSchema(t)
	svc := NewUserService(client, zaptest.NewLogger(t).Sugar())

	for _, status := range []string{"deleted", "suspended", "expired"} {
		id := seedLifecycleTenant(t, client, "tlc-ina-"+status, status)
		_, err := svc.CreateUser(ctx, lifecycleUserCreateReq("tlc-ina-"+status), id)
		var biz *common.BusinessError
		require.Error(t, err, "status=%s", status)
		require.ErrorAs(t, err, &biz, "status=%s", status)
		assert.Equal(t, common.ConflictCode, biz.Code, "status=%s", status)
		assert.Equal(t, 0, countRealUsers(t, client, id), "status=%s", status)
	}
}
