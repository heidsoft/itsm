package database

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"

	"itsm-backend/common/tenantctx"
)

// 本文件锁 WithTenantSQLTx 的两条契约：
//
//  1. 它**不**从连接池借连接——调用方已经握着事务连接，再借一条就是自锁。
//     判据用「池容量=1 + 事务已开启」：任何二次借连接都会永久阻塞。
//  2. 租户一致性仍然强制：ctx 里的租户与参数不一致时拒绝执行，不能因为
//     「复用了调用方连接」就放松隔离校验。
//
// 这两条必须一起守：只保证第 1 条会退化成「无租户校验的裸 tx.Query」，
// 只保证第 2 条则会退化成 WithTenantSQL（正是要消灭的那个自锁形态）。

func openTxGuardDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", strings.ReplaceAll(t.Name(), "/", "-"))
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.ExecContext(context.Background(), `CREATE TABLE tx_guard_probe (id INTEGER PRIMARY KEY, tenant_id INTEGER NOT NULL)`)
	require.NoError(t, err)
	_, err = db.ExecContext(context.Background(), `INSERT INTO tx_guard_probe (id, tenant_id) VALUES (1, 7), (2, 8)`)
	require.NoError(t, err)
	return db
}

// TestWithTenantSQLTx_DoesNotBorrowSecondConnection 是「事务内读」的最小判别点：
// 池容量=1 时任何二次借连接都会挂死，因此「能返回」本身就是复用同一连接的证据。
func TestWithTenantSQLTx_DoesNotBorrowSecondConnection(t *testing.T) {
	db := openTxGuardDB(t)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	ctx := tenantctx.WithTenantID(context.Background(), 7)

	type result struct {
		count int
		err   error
	}
	done := make(chan result, 1)
	go func() {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			done <- result{err: err}
			return
		}
		defer tx.Rollback()
		count, err := WithTenantSQLTx(ctx, tx, 7, func(q SQLExecutor) (int, error) {
			var n int
			err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM tx_guard_probe WHERE tenant_id = $1`, 7).Scan(&n)
			return n, err
		})
		done <- result{count: count, err: err}
	}()

	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, 1, got.count)
	case <-time.After(5 * time.Second):
		t.Fatal("WithTenantSQLTx 在单连接池 + 事务内挂死：它从池里又借了一条连接")
	}
}

// TestWithTenantSQLTx_RejectsTenantMismatch 锁租户校验不被「复用调用方连接」绕过。
func TestWithTenantSQLTx_RejectsTenantMismatch(t *testing.T) {
	db := openTxGuardDB(t)
	ctx := tenantctx.WithTenantID(context.Background(), 7)
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()

	called := false
	_, err = WithTenantSQLTx(ctx, tx, 8, func(SQLExecutor) (int, error) {
		called = true
		return 0, nil
	})
	require.Error(t, err, "ctx 租户 7 与参数租户 8 不一致时必须拒绝")
	require.False(t, called, "校验失败不得执行回调（否则隔离校验形同虚设）")
}

// TestWithTenantSQLTx_RequiresPositiveTenant 锁「租户 0 = 未指定」不被当成通配。
func TestWithTenantSQLTx_RequiresPositiveTenant(t *testing.T) {
	db := openTxGuardDB(t)
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	defer tx.Rollback()

	_, err = WithTenantSQLTx(context.Background(), tx, 0, func(SQLExecutor) (int, error) { return 0, nil })
	require.Error(t, err)
}

// TestWithTenantSQLTx_RequiresTx 锁 nil 事务不被当成「直连执行」。
func TestWithTenantSQLTx_RequiresTx(t *testing.T) {
	_, err := WithTenantSQLTx[int](context.Background(), nil, 7, func(SQLExecutor) (int, error) { return 0, nil })
	require.Error(t, err)
}
