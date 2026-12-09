package change

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent"

	entsql "entgo.io/ent/dialect/sql"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// 本文件锁一条与「租户隔离」无关、但会直接造成生产不可用的连接归属缺陷：
//
//	TransitionStatus 开启 WorkflowTx（持有唯一一条物理连接）之后，仍在事务内
//	调用原生 SQL 仓储的只读方法，而这些方法经 database.WithTenantSQL 自行从
//	连接池借连接。池容量=1 时第二段借连接永远等不到 → 请求挂死（无超时、无
//	错误、无日志），持 change:approve 的审批人点「通过」页面无限转圈。
//
// 为什么必须用「池=1」来证明：这是让「事务内二次借连接」从「偶发慢」变成
// 「确定性挂死」的最便宜手段。生产默认池容量 >1，症状退化为并发审批时
// 连接被占满后整体阻塞——同样是不可用，只是更难归因。
//
// 为什么必须压测在种子数据之后：种子阶段本身要多次借连接，先压池会让夹具
// 自己挂死，测不到被测代码。

// setupWorkflowTxPoolGuardRepo 构造带审批链裸表的 ent 仓储，并返回种子完成后的 db。
// 调用方在种子全部写入后再 SetMaxOpenConns(1)，把「事务内二次借连接」变成确定性挂死。
func setupWorkflowTxPoolGuardRepo(t *testing.T) (*ent.Client, *sql.DB, int) {
	t.Helper()
	ctx := context.Background()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", strings.ReplaceAll(t.Name(), "/", "-"))
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := ent.NewClient(ent.Driver(entsql.OpenDB("sqlite3", db)))
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(ctx))
	_, err = db.ExecContext(ctx, `
		CREATE TABLE change_approvals (
			id INTEGER PRIMARY KEY AUTOINCREMENT, change_id INTEGER NOT NULL, tenant_id INTEGER NOT NULL,
			approver_id INTEGER NOT NULL, status TEXT NOT NULL, comment TEXT, created_at DATETIME, updated_at DATETIME
		);
		CREATE TABLE change_approval_chains (
			id INTEGER PRIMARY KEY AUTOINCREMENT, change_id INTEGER NOT NULL, tenant_id INTEGER NOT NULL,
			level INTEGER NOT NULL, approver_id INTEGER NOT NULL, role TEXT NOT NULL, status TEXT NOT NULL,
			is_required BOOLEAN NOT NULL, approval_type TEXT NOT NULL DEFAULT 'serial', threshold INTEGER NOT NULL DEFAULT 1, created_at DATETIME
		);
	`)
	require.NoError(t, err)

	tenant, err := client.Tenant.Create().SetName("pool guard tenant").SetCode("pool-guard").
		SetDomain("pool-guard.example.com").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	return client, db, tenant.ID
}

// runWithDeadline 在 goroutine 中执行 fn，超时即判定为「连接池自锁」。
// 必须用 goroutine + select：直接调用会挂住整个测试进程，超时断言本身无法执行。
func runWithDeadline(t *testing.T, limit time.Duration, fn func() error) (error, bool) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err, false
	case <-time.After(limit):
		return nil, true
	}
}

// TestTransitionStatus_RejectWithSingleConnPool 复现：驳回是终态流转，事务内既写
// 状态、又收口审批链，还（在审批人校验阶段）读审批链——全程必须只用事务自己
// 那条连接。
func TestTransitionStatus_RejectWithSingleConnPool(t *testing.T) {
	ctx := context.Background()
	client, db, tenantID := setupWorkflowTxPoolGuardRepo(t)

	creator, err := client.User.Create().SetUsername("pool-creator").SetEmail("pool-creator@example.com").
		SetName("Pool Creator").SetPasswordHash("hash").SetRole("manager").SetActive(true).
		SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)
	approver, err := client.User.Create().SetUsername("pool-approver").SetEmail("pool-approver@example.com").
		SetName("Pool Approver").SetPasswordHash("hash").SetRole("manager").SetActive(true).
		SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)
	changeEntity, err := client.Change.Create().SetTitle("pool guard reject").SetDescription("test").
		SetType("normal").SetStatus("pending").SetCreatedBy(creator.ID).SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
		INSERT INTO change_approval_chains (change_id, tenant_id, level, approver_id, role, status, is_required, approval_type, threshold, created_at)
		VALUES (?, ?, 1, ?, 'approver', 'pending', 1, 'serial', 1, ?)
	`, changeEntity.ID, tenantID, approver.ID, time.Now())
	require.NoError(t, err)

	repo := NewEntRepository(client, db)
	svc := newTestService(repo, client, zaptest.NewLogger(t).Sugar(), nil)

	// 种子完成后压池：此后任何「事务外再借一条连接」都会永久阻塞。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	runErr, hung := runWithDeadline(t, 8*time.Second, func() error {
		_, transitionErr := svc.TransitionStatus(ctx, changeEntity.ID, tenantID, approver.ID, "rejected", "风险不可接受", "manager")
		return transitionErr
	})
	if hung {
		t.Fatalf("TransitionStatus 在单连接池下挂死：事务内二次借连接（拒绝须与事务同连接完成）")
	}
	require.NoError(t, runErr)

	fresh, err := client.Change.Get(ctx, changeEntity.ID)
	require.NoError(t, err)
	require.Equal(t, "rejected", string(fresh.Status))
	var chainStatus string
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT status FROM change_approval_chains WHERE change_id = ? AND tenant_id = ?`,
		changeEntity.ID, tenantID).Scan(&chainStatus))
	require.Equal(t, "obsolete", chainStatus, "终态必须同事务收口审批链")
}

// TestListApprovalChain_InsideTxWithSingleConnPool 直接锁仓储原语：事务内读审批链
// 必须复用调用方句柄，而不是从池里再借一条。
//
// 这是上一用例的「最小判别点」——它不经过 service 的任何分支判断，因此不会被
// 「本单未绑定流程」之类的路径差异掩盖。
func TestListApprovalChain_InsideTxWithSingleConnPool(t *testing.T) {
	ctx := context.Background()
	client, db, tenantID := setupWorkflowTxPoolGuardRepo(t)

	creator, err := client.User.Create().SetUsername("chain-creator").SetEmail("chain-creator@example.com").
		SetName("Chain Creator").SetPasswordHash("hash").SetRole("manager").SetActive(true).
		SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)
	approver, err := client.User.Create().SetUsername("chain-approver").SetEmail("chain-approver@example.com").
		SetName("Chain Approver").SetPasswordHash("hash").SetRole("manager").SetActive(true).
		SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)
	changeEntity, err := client.Change.Create().SetTitle("chain in tx").SetDescription("test").
		SetType("normal").SetStatus("pending").SetCreatedBy(creator.ID).SetTenantID(tenantID).Save(ctx)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
		INSERT INTO change_approval_chains (change_id, tenant_id, level, approver_id, role, status, is_required, approval_type, threshold, created_at)
		VALUES (?, ?, 1, ?, 'approver', 'pending', 1, 'serial', 1, ?)
	`, changeEntity.ID, tenantID, approver.ID, time.Now())
	require.NoError(t, err)

	repo := NewEntRepository(client, db)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	var chain []*ApprovalChain
	runErr, hung := runWithDeadline(t, 5*time.Second, func() error {
		tx, txErr := repo.BeginWorkflowTx(ctx)
		if txErr != nil {
			return txErr
		}
		defer tx.Rollback()
		var listErr error
		chain, listErr = repo.GetApprovalChainTx(ctx, tx, changeEntity.ID, tenantID)
		return listErr
	})
	if hung {
		t.Fatalf("GetApprovalChainTx 在单连接池下挂死：事务内读审批链又借了一条池连接")
	}
	require.NoError(t, runErr)
	require.Len(t, chain, 1)
	require.Equal(t, approver.ID, chain[0].ApproverID)
}
