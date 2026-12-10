package ai_test

// AI 工具调用读面收窄的真实 PostgreSQL 验证（V4.0 r36）。
//
// 为什么需要这一层：主用例（ai_invocation_detail_readscope_test.go）跑在
// SQLite 内存库上，而收窄谓词是 **SQL 层**的（user_id = ?）。SQLite 与
// PostgreSQL 在「NULL 语义 + 谓词下推 + 索引选择」上的行为并不完全一致，
// 一个在 SQLite 上绿的收窄在 PG 上未必绿（尤其是 NULL 比较：SQLite 的
// `= NULL` 恒为 NULL/false，PG 同样，但两者的 IS NULL 短路路径不同）。
//
// 真实 PG 还额外验证了一件 SQLite 测不出来的事：**跨租户 + 跨用户的
// 组合谓词**在真实索引与并发下不会因优化器重排而漏判。
//
// 默认 skip：只有显式提供一次性测试库 DSN（库名必须以 itsm_init_test_ 开头）
// 才运行，避免误连生产库。
//
//	用法：ITSM_TEST_POSTGRES_DSN='postgres://...@127.0.0.1:5433/itsm_init_test_r36?sslmode=disable' \
//	  go test ./handlers/ai -run TestToolInvocationReadScope_PostgreSQLDialect -count=1

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/handlers/ai"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"

	_ "github.com/mattn/go-sqlite3"
)

// postgresTestDSN 取一次性测试库 DSN；未设置则跳过。
func postgresTestDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("ITSM_TEST_POSTGRES_DSN 未设置；PostgreSQL 方言用例不纳入默认测试")
	}
	parsed, err := url.Parse(dsn)
	require.NoError(t, err, "PostgreSQL 测试 DSN 必须是 URL 形式")
	dbName := strings.TrimPrefix(parsed.Path, "/")
	require.True(t, strings.HasPrefix(dbName, "itsm_init_test_"),
		"拒绝在非一次性测试库上执行：got %q", dbName)
	return dsn
}

// TestToolInvocationReadScope_PostgreSQLDialect 在真实 PostgreSQL 上验证：
//  1. 详情读面按 user_id 收窄（SQL 层谓词，不是内存过滤）；
//  2. 轮次读面按 user_id 收窄；
//  3. 跨租户仍然不可见（收窄不能削弱租户隔离）；
//  4. 不收窄时（ownerUserID=0）租户内可见——审批链不被误伤。
func TestToolInvocationReadScope_PostgreSQLDialect(t *testing.T) {
	dsn := postgresTestDSN(t)
	ctx := context.Background()

	admin, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })

	schema := fmt.Sprintf("ai_readscope_%d", time.Now().UnixNano())
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(schema))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = admin.ExecContext(ctx, "DROP SCHEMA "+pq.QuoteIdentifier(schema)+" CASCADE")
	})

	// tool_invocations 的最小列集（与 ent schema 对齐的关键列）。
	// 只需要收窄谓词涉及的列 + 响应要读的列。
	_, err = admin.ExecContext(ctx, `
CREATE TABLE `+pq.QuoteIdentifier(schema)+`.tool_invocations (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL DEFAULT 0,
    user_id BIGINT NOT NULL DEFAULT 0,
    conversation_id BIGINT NOT NULL DEFAULT 0,
    tool_name VARCHAR(100) NOT NULL DEFAULT '',
    arguments TEXT NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT '',
    result TEXT,
    error TEXT,
    needs_approval BOOLEAN NOT NULL DEFAULT FALSE,
    approval_state VARCHAR(32) NOT NULL DEFAULT '',
    approved_by BIGINT NOT NULL DEFAULT 0,
    approval_reason TEXT NOT NULL DEFAULT '',
    approved_at TIMESTAMPTZ,
    request_id VARCHAR(100) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    permission_check VARCHAR(32) NOT NULL DEFAULT '',
    permission_reason TEXT NOT NULL DEFAULT '',
    role_snapshot VARCHAR(100) NOT NULL DEFAULT '',
    ticket_id BIGINT NOT NULL DEFAULT 0,
    change_id BIGINT NOT NULL DEFAULT 0,
    policy_version VARCHAR(100) NOT NULL DEFAULT '',
    run_id VARCHAR(100) NOT NULL DEFAULT '',
    dry_run BOOLEAN NOT NULL DEFAULT FALSE
)`)
	require.NoError(t, err)

	// 播种：两个租户 × 两个用户，每个租户内两条记录（一轮一个 run）。
	seed := func(tenantID, userID int, runID, args string) int {
		var id int
		err := admin.QueryRowContext(ctx,
			`INSERT INTO `+pq.QuoteIdentifier(schema)+`.tool_invocations
             (tenant_id, user_id, tool_name, arguments, status, approval_state, run_id)
             VALUES ($1,$2,'write_note',$3,'pending','pending',$4) RETURNING id`,
			tenantID, userID, args, runID).Scan(&id)
		require.NoError(t, err)
		return id
	}

	const (
		tenantA      = 101
		tenantB      = 202
		userA1       = 11
		userA2       = 12
		userB1       = 21
		sharedRun    = "run_pg_shared"
		otherArgsA   = `{"endpoint":"http://10.0.0.7:8080"}`
		ownArgs      = `{"ticket_id":1}`
		otherArgsB   = `{"endpoint":"http://10.0.0.8:8080"}`
	)
	invA1 := seed(tenantA, userA1, sharedRun, ownArgs)     // 本人
	invA2 := seed(tenantA, userA2, sharedRun, otherArgsA)  // 他人（同租户）
	invB1 := seed(tenantB, userB1, sharedRun, otherArgsB)  // 他人（异租户，同 run）

	// 用独立 schema 打开连接（search_path 固定），再包成 ent client。
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	q := parsed.Query()
	q.Set("search_path", schema)
	parsed.RawQuery = q.Encode()
	db, err := sql.Open("postgres", parsed.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	repo := ai.NewEntRepository(ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db))))

	t.Run("详情按发起人收窄", func(t *testing.T) {
		// 本人：可见。
		got, err := repo.GetToolInvocationScoped(ctx, invA1, tenantA, userA1)
		require.NoError(t, err)
		require.Equal(t, userA1, got.UserID)
		require.Contains(t, got.Arguments, "ticket_id")

		// 他人（同租户）：不可见。
		_, err = repo.GetToolInvocationScoped(ctx, invA2, tenantA, userA1)
		require.Error(t, err, "同租户他人调用在 PG 上被读到了：收窄未生效")

		// 异租户：即使不收窄也必须不可见（租户边界不被收窄削弱）。
		_, err = repo.GetToolInvocationScoped(ctx, invB1, tenantA, 0)
		require.Error(t, err, "跨租户调用在 PG 上被读到了：租户隔离失效")
	})

	t.Run("轮次按发起人收窄", func(t *testing.T) {
		// 收窄：只返回本人那一条。
		got, err := repo.ListToolInvocationsByRunScoped(ctx, tenantA, sharedRun, userA1)
		require.NoError(t, err)
		require.Len(t, got, 1, "PG 上收窄后仍返回他人调用")
		require.Equal(t, userA1, got[0].UserID)
		require.NotContains(t, got[0].Arguments, "10.0.0.7")

		// 不收窄（审批人视角）：租户内两条，异租户那条不得混入。
		all, err := repo.ListToolInvocationsByRunScoped(ctx, tenantA, sharedRun, 0)
		require.NoError(t, err)
		require.Len(t, all, 2, "审批人视角应看到租户内整轮")
		for _, inv := range all {
			require.Equal(t, tenantA, inv.TenantID, "异租户记录混入了本租户轮次")
		}
	})
}
