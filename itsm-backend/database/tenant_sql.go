package database

import (
	"context"
	"database/sql"
	"fmt"

	"itsm-backend/common/tenantctx"
	"itsm-backend/database/rls"
)

// SQLExecutor is the deliberately small raw-SQL surface available to domain
// repositories. New code must obtain it through WithTenantSQL rather than
// retaining a process-global *sql.DB.
type SQLExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// WithTenantSQL runs fn with a connection scoped to tenantID when RLS is
// enabled. In the default/off mode it keeps the existing database/sql
// behavior, but still rejects an explicit context/argument tenant mismatch.
// Rows returned by fn must be fully consumed and closed before fn returns.
func WithTenantSQL[T any](ctx context.Context, db *sql.DB, tenantID int, fn func(SQLExecutor) (T, error)) (T, error) {
	var zero T
	if db == nil {
		return zero, fmt.Errorf("tenant SQL database is not configured")
	}
	if tenantID <= 0 {
		return zero, fmt.Errorf("tenant SQL requires a positive tenant ID")
	}
	if contextTenant, ok := tenantctx.TenantID(ctx); ok && contextTenant != tenantID {
		return zero, fmt.Errorf("tenant SQL context tenant %d does not match query tenant %d", contextTenant, tenantID)
	}

	driver := GetRLSDriver()
	if driver == nil || driver.Mode() == rls.ModeOff {
		return fn(db)
	}
	conn, err := rls.AcquireConn(ctx, db)
	if err != nil {
		return zero, err
	}
	defer rls.ReleaseConn(ctx, conn)
	return fn(conn)
}

// WithTenantSQLTx 是 WithTenantSQL 的「调用方已持有事务」版本。
//
// 存在理由：WithTenantSQL 会从连接池借一条**独立**连接。如果调用方已经开着
// 一个事务（例如变更审批链路把 BPMN 桥接 + 状态 CAS + change_approval_chains
// 收口放进同一个 WorkflowTx），再用 WithTenantSQL 读同一张表，就会在事务尚未
// 提交时向池里要第二条连接：
//   - 池容量=1 → 第二条永远借不到，请求**静默挂死**（无超时、无错误、无日志）；
//   - 池容量>1 → N 个并发请求把池占满后整体阻塞，症状退化为「偶发很慢」，
//     比挂死更难归因；
//   - 读到的还是事务外的快照，看不到本事务刚写入的行（会签求值读不到当前票）。
//
// 因此事务内读**必须**复用 tx 自身：租户一致性由 tenantID 参数与 ctx 的比对
// 保证，RLS 会话变量由开启事务的那条连接携带（SET SESSION 在事务内可见）。
// 这里不做 AcquireConn——那正是要避免的动作。
func WithTenantSQLTx[T any](ctx context.Context, tx *sql.Tx, tenantID int, fn func(SQLExecutor) (T, error)) (T, error) {
	var zero T
	if tx == nil {
		return zero, fmt.Errorf("tenant SQL transaction is not available")
	}
	if tenantID <= 0 {
		return zero, fmt.Errorf("tenant SQL requires a positive tenant ID")
	}
	if contextTenant, ok := tenantctx.TenantID(ctx); ok && contextTenant != tenantID {
		return zero, fmt.Errorf("tenant SQL context tenant %d does not match query tenant %d", contextTenant, tenantID)
	}
	return fn(tx)
}

// WithTenantTx is the transaction counterpart to WithTenantSQL. The callback
// must only perform database work; this helper commits on success and rolls
// back on every error, so callers cannot accidentally commit a transaction
// whose RLS session belongs to another pooled connection.
func WithTenantTx[T any](ctx context.Context, db *sql.DB, tenantID int, fn func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	if db == nil {
		return zero, fmt.Errorf("tenant SQL database is not configured")
	}
	if tenantID <= 0 {
		return zero, fmt.Errorf("tenant SQL requires a positive tenant ID")
	}
	if contextTenant, ok := tenantctx.TenantID(ctx); ok && contextTenant != tenantID {
		return zero, fmt.Errorf("tenant SQL context tenant %d does not match query tenant %d", contextTenant, tenantID)
	}

	var tx *sql.Tx
	var conn *sql.Conn
	var err error
	driver := GetRLSDriver()
	if driver == nil || driver.Mode() == rls.ModeOff {
		tx, err = db.BeginTx(ctx, nil)
	} else {
		conn, err = rls.AcquireConn(ctx, db)
		if err == nil {
			tx, err = conn.BeginTx(ctx, nil)
		}
	}
	if err != nil {
		if conn != nil {
			_ = rls.ReleaseConn(ctx, conn)
		}
		return zero, err
	}
	defer func() {
		_ = tx.Rollback()
		if conn != nil {
			_ = rls.ReleaseConn(ctx, conn)
		}
	}()

	value, err := fn(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return value, nil
}
