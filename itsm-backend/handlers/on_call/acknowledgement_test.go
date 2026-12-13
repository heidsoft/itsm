package on_call

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	// 注册 database/sql 的 PostgreSQL 驱动（lib/pq，驱动名 "postgres"）。
	_ "github.com/lib/pq"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
)

// QA-0303 值班人员确认回执（真实 PostgreSQL）。
//
// 缺陷形态（能力缺口，非单点 bug）：on_call 域此前只有排班
// (on_call_schedules / on_call_shifts)，没有任何"值班人是否已知晓派单"的
// 责任凭证。值班人被派单后无确认/拒绝/超时升级入口，SLA 责任边界悬空，
// 商业验收（docs/quality/customer-acceptance.md）把 QA-0303 列为阻断项。
//
// 本守卫覆盖契约 docs/engineering/qa-0303-oncall-ack-contract.md 的核心不变量：
//  1. 四态闭集 + 合法转换白名单（纯函数，无需 DB）
//  2. 幂等：同一 (tenant, target_type, target_id) 只有一条回执
//  3. 乐观锁：并发双确认只有一个成功，另一个 409
//  4. 行级隔离：跨租户读/写与不存在同形态（404 / ErrAckNotFound）
//  5. 边级隔离：非被指派人不可确认
//  6. 终态不可改写：迟到回调不得把 acknowledged 改掉
//  7. 拒绝必须有原因
//
// DSN 未设置时跳过；但 CI 里 pg-integration-guard.yml 接了真实 PG 并统计
// SKIP，出现跳过即 job 变红（零静默跳过哨兵）。
const ackTestDBPrefix = "itsm_init_test_on_call_ack"

func validateAckTestDatabase(dsn string) error {
	name := dsn
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	if idx := strings.Index(name, "?"); idx >= 0 {
		name = name[:idx]
	}
	if !strings.HasPrefix(name, ackTestDBPrefix) {
		return errors.New("this regression requires a database named " + ackTestDBPrefix + "...")
	}
	return nil
}

// ackTestDB 打开真实 PG 连接并建好回执表。
//
// 本守卫用原生 SQL（仓储层），所以表由迁移 SQL 建，不走 ent 的
// client.Schema.Create——那会把 ent schema 之外的东西漏掉。
func ackTestDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	dsn := os.Getenv("ITSM_ON_CALL_ACK_DSN")
	if dsn == "" {
		t.Skip("ITSM_ON_CALL_ACK_DSN not set; skipping real PostgreSQL on-call acknowledgement test")
	}
	require.NoError(t, validateAckTestDatabase(dsn),
		"DSN 指向的库不满足 %s 前缀护栏——拒绝连接（守卫会建表写入，配错会破坏目标库）",
		ackTestDBPrefix)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db, dsn
}

// applyAckMigration 在测试库里建回执表（幂等，等价于迁移执行器的效果）。
func applyAckMigration(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS on_call_acknowledgements (
		id                BIGSERIAL PRIMARY KEY,
		tenant_id         BIGINT      NOT NULL,
		target_type       VARCHAR(32) NOT NULL,
		target_id         BIGINT      NOT NULL,
		assignee_id       BIGINT      NOT NULL,
		status            VARCHAR(24) NOT NULL DEFAULT 'pending',
		version           INTEGER     NOT NULL DEFAULT 1,
		reason            TEXT,
		decided_at        TIMESTAMPTZ,
		policy_version    VARCHAR(64),
		trace_id          VARCHAR(128),
		escalated_to      BIGINT,
		created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS on_call_ack_tenant_target_unique
		ON on_call_acknowledgements (tenant_id, target_type, target_id)`)
	require.NoError(t, err)
	_, err = db.Exec(`ALTER TABLE on_call_acknowledgements
		DROP CONSTRAINT IF EXISTS on_call_ack_status_check`)
	require.NoError(t, err)
	_, err = db.Exec(`ALTER TABLE on_call_acknowledgements
		ADD CONSTRAINT on_call_ack_status_check
		CHECK (status IN ('pending', 'acknowledged', 'declined', 'escalated'))`)
	require.NoError(t, err)
}

// truncateAckTable 清空回执表，让每个用例从干净状态开始。
//
// 为什么必须清：唯一键是 (tenant_id, target_type, target_id)，用例之间的
// target ID 若不隔离，第二次跑（-count=2、CI 重跑、本地复跑）会撞唯一键
// 报 "already exists"——那是测试自身不幂等，不是被测代码的缺陷。
// 守卫必须可重复执行，否则「第一次绿、第二次红」会被误判成回归。
func truncateAckTable(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`TRUNCATE TABLE on_call_acknowledgements RESTART IDENTITY`)
	require.NoError(t, err)
}

// 记录审计调用的假 sink。
type recordingAckAudit struct {
	entries []AckAuditEntry
	err     error
}

func (r *recordingAckAudit) RecordAckTransition(_ context.Context, e AckAuditEntry) error {
	if r.err != nil {
		return r.err
	}
	r.entries = append(r.entries, e)
	return nil
}

// RecordAckTransitionTx 让假 sink 满足新接口；事务句柄对内存假实现无意义。
func (r *recordingAckAudit) RecordAckTransitionTx(ctx context.Context, _ *sql.Tx, e AckAuditEntry) error {
	return r.RecordAckTransition(ctx, e)
}

// ─── 纯函数层：状态机闭集 ──────────────────────────────────────────

func TestAckStatusMachine_ClosedSet(t *testing.T) {
	// 四态闭集：契约 §2 规定禁止扩展别名。
	require.True(t, IsValidAckStatus(AckStatusPending))
	require.True(t, IsValidAckStatus(AckStatusAcknowledged))
	require.True(t, IsValidAckStatus(AckStatusDeclined))
	require.True(t, IsValidAckStatus(AckStatusEscalated))
	// 常见误写必须被拒：confirmed / accepted / done / 空串。
	for _, bad := range []string{"confirmed", "accepted", "done", "closed", "", "PENDING"} {
		require.False(t, IsValidAckStatus(bad), "状态 %q 不应属于闭集", bad)
	}
}

func TestAckStatusMachine_LegalTransitions(t *testing.T) {
	// 契约 §2.1 的三条合法边。
	require.True(t, CanTransitionAck(AckStatusPending, AckStatusAcknowledged))
	require.True(t, CanTransitionAck(AckStatusPending, AckStatusDeclined))
	require.True(t, CanTransitionAck(AckStatusPending, AckStatusEscalated))
	// 终态无出边：一次回执不得多次确认。
	require.False(t, CanTransitionAck(AckStatusAcknowledged, AckStatusDeclined))
	require.False(t, CanTransitionAck(AckStatusAcknowledged, AckStatusPending))
	require.False(t, CanTransitionAck(AckStatusDeclined, AckStatusAcknowledged))
	require.False(t, CanTransitionAck(AckStatusEscalated, AckStatusAcknowledged))
	// 自转换不合法。
	require.False(t, CanTransitionAck(AckStatusPending, AckStatusPending))
	// 未知状态 fail-closed。
	require.False(t, CanTransitionAck("bogus", AckStatusAcknowledged))
	require.False(t, CanTransitionAck(AckStatusPending, "bogus"))
}

// ─── 持久化层：真实 PostgreSQL ─────────────────────────────────────

func TestAckRepository_Postgres(t *testing.T) {
	db, _ := ackTestDB(t)
	applyAckMigration(t, db)
	truncateAckTable(t, db)

	repo := NewAcknowledgementRepository(db)
	require.NotNil(t, repo)
	ctx := context.Background()

	const tenantA = 9001
	const tenantB = 9002
	const assignee = 7001

	t.Run("创建回执后状态为 pending 且版本为 1", func(t *testing.T) {
		ack, err := repo.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 501,
			AssigneeID: assignee, PolicyVersion: "v1", TraceID: "trace-501",
		})
		require.NoError(t, err)
		require.Equal(t, AckStatusPending, ack.Status)
		require.Equal(t, 1, ack.Version)
		require.Equal(t, tenantA, ack.TenantID)
		require.Equal(t, assignee, ack.AssigneeID)
		require.Equal(t, "v1", ack.PolicyVersion)
	})

	t.Run("同一派单事件重复创建被唯一键拒绝", func(t *testing.T) {
		_, err := repo.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 501,
			AssigneeID: assignee,
		})
		require.Error(t, err)
		require.True(t, errors.Is(err, ErrAckAlreadyExists), "期望 ErrAckAlreadyExists，实得 %v", err)
	})

	t.Run("不同租户的同一 target 不受唯一键牵连", func(t *testing.T) {
		ack, err := repo.CreatePending(ctx, AckInput{
			TenantID: tenantB, TargetType: AckTargetIncident, TargetID: 501,
			AssigneeID: assignee,
		})
		require.NoError(t, err, "唯一键含 tenant_id，跨租户同 target 应可各自建单")
		require.Equal(t, tenantB, ack.TenantID)
	})

	t.Run("跨租户读取与不存在同形态", func(t *testing.T) {
		ack, err := repo.Get(ctx, tenantA, 1)
		require.NoError(t, err)
		_, err = repo.Get(ctx, tenantB, ack.ID)
		require.Error(t, err)
		require.True(t, errors.Is(err, ErrAckNotFound), "跨租户读取必须与不存在同形态，实得 %v", err)
		_, err = repo.Get(ctx, tenantA, 999999)
		require.Error(t, err)
		require.True(t, errors.Is(err, ErrAckNotFound))
	})

	t.Run("版本失配返回 ErrAckVersionConflict", func(t *testing.T) {
		ack, err := repo.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 502,
			AssigneeID: assignee,
		})
		require.NoError(t, err)
		_, err = repo.Decide(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: 99,
		}, AckStatusAcknowledged)
		require.Error(t, err)
		require.True(t, errors.Is(err, ErrAckVersionConflict), "期望 ErrAckVersionConflict，实得 %v", err)
	})

	t.Run("正确版本转换成功且版本递增", func(t *testing.T) {
		ack, err := repo.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 503,
			AssigneeID: assignee,
		})
		require.NoError(t, err)
		updated, err := repo.Decide(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: 1,
		}, AckStatusAcknowledged)
		require.NoError(t, err)
		require.Equal(t, AckStatusAcknowledged, updated.Status)
		require.Equal(t, 2, updated.Version)
		require.NotNil(t, updated.DecidedAt)
	})

	t.Run("迟到回调不得改写终态", func(t *testing.T) {
		ack, err := repo.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 504,
			AssigneeID: assignee,
		})
		require.NoError(t, err)
		_, err = repo.Decide(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: 1,
		}, AckStatusAcknowledged)
		require.NoError(t, err)
		// 再用同版本号改写 → 终态不可改写。
		_, err = repo.Decide(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: 1,
		}, AckStatusEscalated)
		require.Error(t, err)
		require.True(t, errors.Is(err, ErrAckTerminal), "期望 ErrAckTerminal，实得 %v", err)
		current, err := repo.Get(ctx, tenantA, ack.ID)
		require.NoError(t, err)
		require.Equal(t, AckStatusAcknowledged, current.Status)
	})
}

// TestAckService_Postgres 覆盖应用层：边级隔离、审计、原因必填、幂等。
func TestAckService_Postgres(t *testing.T) {
	db, _ := ackTestDB(t)
	applyAckMigration(t, db)
	truncateAckTable(t, db)

	repo := NewAcknowledgementRepository(db)
	require.NotNil(t, repo)
	audit := &recordingAckAudit{}
	svc := NewAckService(repo, audit)
	require.NotNil(t, svc)
	ctx := context.Background()

	const tenantA = 9101
	const assignee = 7101
	const other = 7102

	t.Run("非被指派人不能确认", func(t *testing.T) {
		ack, err := svc.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 601,
			AssigneeID: assignee,
		})
		require.NoError(t, err)
		_, err = svc.Acknowledge(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: other, ExpectedVersion: ack.Version,
		}, "end_user")
		require.Error(t, err)
		require.True(t, errors.Is(err, ErrAckNotAssignee), "期望 ErrAckNotAssignee，实得 %v", err)
		require.Empty(t, audit.entries, "被拒绝的动作不得留下审计")
	})

	t.Run("拒绝缺原因被拒", func(t *testing.T) {
		ack, err := svc.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 602,
			AssigneeID: assignee,
		})
		require.NoError(t, err)
		_, err = svc.Decline(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: ack.Version,
		}, "end_user")
		require.Error(t, err)
		require.True(t, errors.Is(err, ErrAckReasonRequired), "期望 ErrAckReasonRequired，实得 %v", err)
	})

	t.Run("确认成功并留下审计", func(t *testing.T) {
		ack, err := svc.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 603,
			AssigneeID: assignee, PolicyVersion: "v1", TraceID: "trace-603",
		})
		require.NoError(t, err)
		updated, err := svc.Acknowledge(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: ack.Version,
		}, "on_call_engineer")
		require.NoError(t, err)
		require.Equal(t, AckStatusAcknowledged, updated.Status)
		require.Len(t, audit.entries, 1)
		entry := audit.entries[0]
		require.Equal(t, AckStatusPending, entry.FromStatus)
		require.Equal(t, AckStatusAcknowledged, entry.ToStatus)
		require.Equal(t, assignee, entry.ActorID)
		require.Equal(t, "on_call_engineer", entry.ActorRole)
		require.Equal(t, 1, entry.ExpectedVersion)
		require.Equal(t, 2, entry.ActualVersion)
	})

	t.Run("审计失败必须让整个动作失败", func(t *testing.T) {
		failing := &recordingAckAudit{err: errors.New("audit sink down")}
		svc2 := NewAckService(repo, failing)
		ack, err := svc2.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 604,
			AssigneeID: assignee,
		})
		require.NoError(t, err)
		_, err = svc2.Acknowledge(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: ack.Version,
		}, "on_call_engineer")
		require.Error(t, err, "没有审计的责任凭证等于没有凭证——动作必须失败")
	})

	t.Run("R79-2 审计失败不得留下半完成终态，且可安全重放", func(t *testing.T) {
		failing := &recordingAckAudit{err: errors.New("audit sink down")}
		svcFail := NewAckService(repo, failing)
		ack, err := svcFail.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 606,
			AssigneeID: assignee, PolicyVersion: "v1", TraceID: "trace-606",
		})
		require.NoError(t, err)

		_, err = svcFail.Acknowledge(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: ack.Version,
		}, "on_call_engineer")
		require.Error(t, err, "审计失败必须让整个动作失败")

		// 判别断言 1：审计失败后状态必须仍是 pending、版本未推进——
		// 否则「状态已终态但审计缺失」就是半完成责任凭证。
		current, err := repo.Get(ctx, tenantA, ack.ID)
		require.NoError(t, err)
		require.Equal(t, AckStatusPending, current.Status,
			"审计失败不得让回执停留在终态（R79-2 半完成）")
		require.Equal(t, ack.Version, current.Version,
			"审计失败回滚后版本必须回到发起时刻，供调用方用同一 version 重放")

		// 判别断言 2：审计 sink 恢复后，持同一 expected_version 重放必须成功，
		// 不得被误判为终态/版本冲突；且恰写一条审计。
		good := &recordingAckAudit{}
		svcGood := NewAckService(repo, good)
		updated, err := svcGood.Acknowledge(ctx, AckDecision{
			TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: ack.Version,
		}, "on_call_engineer")
		require.NoError(t, err, "审计恢复后同一 version 重放必须成功")
		require.Equal(t, AckStatusAcknowledged, updated.Status)
		require.Equal(t, ack.Version+1, updated.Version)
		require.Len(t, good.entries, 1, "一次成功确认恰写一条审计")
		require.Empty(t, failing.entries, "失败的那次不得留下审计条目")
	})

	t.Run("重复派单读幂等", func(t *testing.T) {
		first, err := svc.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 605,
			AssigneeID: assignee,
		})
		require.NoError(t, err)
		second, err := svc.CreatePending(ctx, AckInput{
			TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 605,
			AssigneeID: assignee,
		})
		require.NoError(t, err, "重复派单必须幂等而不是报错")
		require.Equal(t, first.ID, second.ID)
	})

	t.Run("列表按状态过滤且跨租户隔离", func(t *testing.T) {
		all, err := svc.List(ctx, tenantA, "", 0)
		require.NoError(t, err)
		require.NotEmpty(t, all)
		for _, ack := range all {
			require.Equal(t, tenantA, ack.TenantID)
		}
		pending, err := svc.List(ctx, tenantA, AckStatusPending, 0)
		require.NoError(t, err)
		for _, ack := range pending {
			require.Equal(t, AckStatusPending, ack.Status)
		}
		// 非法状态过滤必须被拒。
		_, err = svc.List(ctx, tenantA, "bogus", 0)
		require.Error(t, err)
	})
}

// TestAckConcurrentDecide_Postgres 验证并发双确认只有一个成功。
func TestAckConcurrentDecide_Postgres(t *testing.T) {
	db, _ := ackTestDB(t)
	applyAckMigration(t, db)
	truncateAckTable(t, db)

	repo := NewAcknowledgementRepository(db)
	require.NotNil(t, repo)
	ctx := context.Background()

	const tenantA = 9201
	const assignee = 7201

	ack, err := repo.CreatePending(ctx, AckInput{
		TenantID: tenantA, TargetType: AckTargetIncident, TargetID: 701,
		AssigneeID: assignee,
	})
	require.NoError(t, err)

	type outcome struct {
		err error
	}
	results := make(chan outcome, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := repo.Decide(ctx, AckDecision{
				TenantID: tenantA, ID: ack.ID, ActorID: assignee, ExpectedVersion: 1,
			}, AckStatusAcknowledged)
			results <- outcome{err: err}
		}()
	}
	var successes, conflicts int
	for i := 0; i < 2; i++ {
		select {
		case res := <-results:
			switch {
			case res.err == nil:
				successes++
			case errors.Is(res.err, ErrAckVersionConflict), errors.Is(res.err, ErrAckTerminal):
				conflicts++
			default:
				t.Fatalf("并发决策出现意外错误：%v", res.err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("并发决策超时")
		}
	}
	require.Equal(t, 1, successes, "并发双确认必须只有一个成功")
	require.Equal(t, 1, conflicts, "另一个必须是版本冲突或终态冲突")
}

// TestAckAuditSink_Postgres 验证审计确实落进 audit_logs。
func TestAckAuditSink_Postgres(t *testing.T) {
	dsn := os.Getenv("ITSM_ON_CALL_ACK_DSN")
	if dsn == "" {
		t.Skip("ITSM_ON_CALL_ACK_DSN not set; skipping real PostgreSQL on-call acknowledgement audit test")
	}
	require.NoError(t, validateAckTestDatabase(dsn))

	enttest.Open(t, "postgres", dsn)
	drv, err := entsql.Open(dialect.Postgres, dsn)
	require.NoError(t, err)
	client := ent.NewClient(ent.Driver(drv))
	t.Cleanup(func() { _ = client.Close() })

	rawDB, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = rawDB.Close() })

	sink := NewEntAckAuditSink(rawDB)
	require.NotNil(t, sink)

	ctx := context.Background()
	const tenantA = 9301
	require.NoError(t, sink.RecordAckTransition(ctx, AckAuditEntry{
		TenantID: tenantA, ActorID: 7301, ActorRole: "on_call_engineer",
		AcknowledgementID: 42, TargetType: AckTargetIncident, TargetID: 801,
		FromStatus: AckStatusPending, ToStatus: AckStatusAcknowledged,
		ExpectedVersion: 1, ActualVersion: 2, PolicyVersion: "v1",
		TraceID: "trace-801", DecidedAt: time.Now(),
	}))

	count, err := client.AuditLog.Query().Count(ctx)
	require.NoError(t, err)
	require.GreaterOrEqual(t, count, 1, "审计必须真实落库")

	// 原生 SQL 写入必须保留 ent builder 之前的字段口径（resource/action/body）。
	row := rawDB.QueryRowContext(ctx, `
		SELECT resource, action, request_body FROM audit_logs
		WHERE tenant_id = $1 AND resource = $2 ORDER BY created_at DESC LIMIT 1`,
		tenantA, "on_call_acknowledgement:42")
	var resource, action, body string
	require.NoError(t, row.Scan(&resource, &action, &body))
	require.Equal(t, "on_call_acknowledgement:42", resource)
	require.Equal(t, "on_call.acknowledgement.acknowledged", action)
	require.Contains(t, body, "trace-801")
	require.Contains(t, body, "on_call_engineer")
}
