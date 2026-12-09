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
	"itsm-backend/ent"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/migrate"
)

// 本文件是 ci_ticket_link_tenant_test.go 的 PostgreSQL 实跑对照。
//
// SQLite 与 PostgreSQL 对「UPDATE ... WHERE 谓词落空」的**返回语义不同**：
// SQLite 的 rowcount 与 PG 一致，但 ent 的 NotFoundError 映射走的是
// sqlgraph.UpdateNode 的 RowsAffected 判定，两个驱动都会返回 0 行；真正需要
// PG 验证的是「同一 id 在不同租户下并存时，谓词能否精确区分」——SQLite 的内存库
// 每个用例全新，天然没有「同 id 跨租户」的形态，只有真实 PG 的序列主键 + 连续
// 插入才能构造出「A 的 id=1、B 的 id=2」以及「先建后跨租户尝试」的真实现场。
//
// 运行方式（与 migration 包同一约定，默认跳过）：
//
//	ITSM_CI_LINK_TEST_DSN='postgres://itsm:pwd@127.0.0.1:5433/itsm_ci_link_test?sslmode=disable&search_path=pg_catalog' \
//	go test ./internal/services/ -run TestCITicketLinkTenantPostgres -count=1 -v
const ciLinkTestDBPrefix = "itsm_ci_link_test_"

func validateCILinkTestDatabase(name string) error {
	if !strings.HasPrefix(name, ciLinkTestDBPrefix) || len(name) == len(ciLinkTestDBPrefix) {
		return errors.New("this regression requires a database named itsm_ci_link_test_<name>")
	}
	return nil
}

// ciLinkTestConnector 每条物理连接都重新校验库名并钉住 search_path，
// 避免连接池里的一条连接把写入落到真实 schema。
type ciLinkTestConnector struct {
	driver.Connector
	schema string
}

func (c *ciLinkTestConnector) Connect(ctx context.Context) (driver.Conn, error) {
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
	err = rows.Next(values)
	closeErr := rows.Close()
	if err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}
	name, ok := values[0].(string)
	if !ok {
		return nil, errors.New("unexpected database identity type")
	}
	if err := validateCILinkTestDatabase(name); err != nil {
		return nil, err
	}
	execer, ok := conn.(driver.ExecerContext)
	if !ok {
		return nil, errors.New("driver cannot pin an isolated search_path")
	}
	if _, err := execer.ExecContext(ctx,
		`SELECT set_config('search_path', $1, false), set_config('statement_timeout', '20000', false)`,
		[]driver.NamedValue{{Ordinal: 1, Value: pq.QuoteIdentifier(c.schema)}}); err != nil {
		return nil, err
	}
	ready = true
	return conn, nil
}

// newCILinkPostgresSchema 开一个一次性 schema 跑真实 PG，结束后 CASCADE 删除。
// 未设 DSN 时整文件跳过：绝不回退到应用配置或本机生产库。
func newCILinkPostgresSchema(t *testing.T) (context.Context, *ent.Client) {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("ITSM_CI_LINK_TEST_DSN"))
	if dsn == "" {
		t.Skip("set ITSM_CI_LINK_TEST_DSN to an isolated itsm_ci_link_test_<name> database to run the Postgres association regression")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	t.Cleanup(cancel)

	connector, err := pq.NewConnector(dsn)
	require.NoError(t, err, "parse explicit regression DSN")
	admin := sql.OpenDB(&ciLinkTestConnector{Connector: connector, schema: "pg_catalog"})
	t.Cleanup(func() { require.NoError(t, admin.Close()) })
	// Ping 在任何 DDL 之前跑只读身份守卫。
	require.NoError(t, admin.PingContext(ctx), "validate regression database identity before any writes")

	schema := "cilink_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(schema))
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA "+pq.QuoteIdentifier(schema)+" CASCADE")
		require.NoError(t, err, "remove only this test's isolated schema")
	})

	db := sql.OpenDB(&ciLinkTestConnector{Connector: connector, schema: schema})
	db.SetMaxOpenConns(4)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.PingContext(ctx))

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	require.NoError(t, client.Schema.Create(ctx, migrate.WithGlobalUniqueID(false)))
	return ctx, client
}

// TestCITicketLinkTenantPostgres 真实 PG 上的跨租户关联写守卫。
func TestCITicketLinkTenantPostgres(t *testing.T) {
	ctx, client := newCILinkPostgresSchema(t)
	logger := zaptest.NewLogger(t).Sugar()

	tenantA := client.Tenant.Create().SetName("PG 租户A").SetCode("pg-ci-a").SetDomain("a.pg.test").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("PG 租户B").SetCode("pg-ci-b").SetDomain("b.pg.test").SetStatus("active").SaveX(ctx)
	userA := client.User.Create().SetUsername("pg-ci-a").SetEmail("a@pg.test").SetName("A").
		SetPasswordHash("h").SetRole("agent").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	userB := client.User.Create().SetUsername("pg-ci-b").SetEmail("b@pg.test").SetName("B").
		SetPasswordHash("h").SetRole("agent").SetActive(true).SetTenantID(tenantB.ID).SaveX(ctx)

	typeA := client.CIType.Create().SetName("PG服务器-A").SetTenantID(tenantA.ID).SaveX(ctx)
	typeB := client.CIType.Create().SetName("PG服务器-B").SetTenantID(tenantB.ID).SaveX(ctx)
	ciA := client.ConfigurationItem.Create().SetName("PG-A机").SetCiType("server").SetCiTypeID(typeA.ID).
		SetCriticality("medium").SetStatus("in_service").SetEnvironment("production").SetTenantID(tenantA.ID).SaveX(ctx)
	ciB := client.ConfigurationItem.Create().SetName("PG-B机").SetCiType("server").SetCiTypeID(typeB.ID).
		SetCriticality("medium").SetStatus("in_service").SetEnvironment("production").SetTenantID(tenantB.ID).SaveX(ctx)

	ticketA := client.Ticket.Create().SetTicketNumber("TKT-PG-A-1").SetTitle("A 工单").SetType("incident").
		SetPriority("high").SetStatus("open").SetRequesterID(userA.ID).SetTenantID(tenantA.ID).SaveX(ctx)
	ticketB := client.Ticket.Create().SetTicketNumber("TKT-PG-B-1").SetTitle("B 工单").SetType("incident").
		SetPriority("high").SetStatus("open").SetRequesterID(userB.ID).SetTenantID(tenantB.ID).SaveX(ctx)

	svc := NewConfigurationItemService(client, logger, NewCIHistoryService(client, logger), NewCITagService(client, logger))
	assoc := NewTicketAssociationService(client)

	countTickets := func(ciID int) int {
		n, err := client.ConfigurationItem.Query().Where(configurationitem.IDEQ(ciID)).QueryTickets().Count(ctx)
		require.NoError(t, err)
		return n
	}

	t.Run("跨租户关联拒绝且零副作用", func(t *testing.T) {
		err := svc.LinkTicketToCI(ctx, tenantA.ID, ciB.ID, ticketA.ID)
		require.Error(t, err)
		var biz *common.BusinessError
		require.ErrorAs(t, err, &biz, "必须是业务错误而不是 500")
		assert.Equal(t, common.NotFoundCode, biz.Code)
		assert.Zero(t, countTickets(ciB.ID), "跨租户写入不得落库")
	})

	t.Run("写入语句自身的租户谓词", func(t *testing.T) {
		// 绕过读校验，直接走「带租户谓词的 UPDATE」，验证谓词在真实 PG 上生效：
		// 目标行属于 tenantB，却用 tenantA 定位，边表不得新增行。
		//
		// 实测（PG 17 + ent v0.14.6）：带谓词的 UPDATE 落 0 行时，只有「该行
		// 不存在」会走 ensureExists() 静默通过；**行存在但谓词不匹配**会如实
		// 返回 ent.NotFoundError，边表零写入。因此这里可以同时断言错误与零写入。
		// 对照实测：去掉谓词后同一调用 err=nil 且边表 +1 行（见 PR 证据）。
		before := countTickets(ciB.ID)
		_, err := client.ConfigurationItem.UpdateOneID(ciB.ID).
			Where(configurationitem.TenantIDEQ(tenantA.ID)).
			AddTicketIDs(ticketA.ID).
			Save(ctx)
		require.Error(t, err, "谓词不匹配时 UPDATE 必须报错而不是静默成功")
		assert.True(t, ent.IsNotFound(err), "PG 上应映射为 ent.NotFoundError，实际: %v", err)
		assert.Equal(t, before, countTickets(ciB.ID), "谓词不匹配时边表不得新增行")
	})

	t.Run("跨租户解绑拒绝", func(t *testing.T) {
		require.NoError(t, svc.LinkTicketToCI(ctx, tenantB.ID, ciB.ID, ticketB.ID))
		require.Equal(t, 1, countTickets(ciB.ID))
		require.Error(t, svc.UnlinkTicketFromCI(ctx, tenantA.ID, ciB.ID, ticketB.ID))
		assert.Equal(t, 1, countTickets(ciB.ID), "越权解绑不得删除合法关联")
	})

	t.Run("工单关联服务双向拒绝", func(t *testing.T) {
		require.Error(t, assoc.AddConfigurationItem(ctx, ticketA.ID, ciB.ID, tenantA.ID))
		require.Error(t, assoc.AddConfigurationItem(ctx, ticketB.ID, ciA.ID, tenantA.ID))
		require.Error(t, assoc.RemoveConfigurationItem(ctx, ticketB.ID, ciB.ID, tenantA.ID))
		assert.Zero(t, countTickets(ciA.ID), "A 侧 CI 不得被跨租户挂单")
	})

	t.Run("同租户正控制", func(t *testing.T) {
		require.NoError(t, svc.LinkTicketToCI(ctx, tenantA.ID, ciA.ID, ticketA.ID))
		assert.Equal(t, 1, countTickets(ciA.ID))
	})
}
