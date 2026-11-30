package seeder

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"itsm-backend/common/tenantctx"
	"itsm-backend/config"
	"itsm-backend/ent"
	"itsm-backend/ent/citype"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/ent/processdefinition"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/processtask"
	"itsm-backend/ent/role"
	"itsm-backend/ent/rolepermission"
	"itsm-backend/ent/tickettype"
	"itsm-backend/ent/user"
	ticketHandler "itsm-backend/handlers/ticket"
	"itsm-backend/internal/authz"
	"itsm-backend/internal/commandbus"
	"itsm-backend/internal/initialization"
	services "itsm-backend/internal/services"
	"itsm-backend/middleware"
	"itsm-backend/migration"
)

func TestPostgresIndustrialTemplateLifecycle(t *testing.T) {
	dsn := os.Getenv("ITSM_INDUSTRIAL_TEST_DSN")
	if dsn == "" {
		t.Skip("set ITSM_INDUSTRIAL_TEST_DSN to a fresh isolated industrial integration database")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	ctx := tenantctx.SystemContext(context.Background(), "test", "industrial template test")
	var dbName string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&dbName))
	require.Equal(t, "itsm_init_test_industrial", dbName)
	var existingTables int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM pg_tables WHERE schemaname=current_schema()").Scan(&existingTables))
	require.Zero(t, existingTables, "requires a fresh database")
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	require.NoError(t, client.Schema.Create(ctx))
	_, err = db.ExecContext(ctx, migration.GetMigrationSQL("008_add_initialization_ledger"))
	require.NoError(t, err)
	assembly, err := NewProductionAssembly(db, client, zap.NewNop().Sugar(), &config.Config{})
	require.NoError(t, err)

	newTenant := func(code string, withPermissions bool) int {
		t.Helper()
		id, err := client.Tenant.Create().SetName(code).SetCode(code).SetDomain(code + ".example").SetStatus("active").Save(ctx)
		require.NoError(t, err)
		require.NoError(t, client.User.Create().SetTenantID(id.ID).SetUsername("admin").
			SetEmail(code+"@example.test").SetName("Admin").SetPasswordHash("test").SetRole("admin").Exec(ctx))
		if withPermissions {
			for _, p := range authz.Definitions() {
				require.NoError(t, client.Permission.Create().SetTenantID(id.ID).SetCode(p.Code).SetName(p.Name).
					SetResource(p.Resource).SetAction(p.Action).Exec(ctx))
			}
		}
		return id.ID
	}
	a := newTenant("industrial-a", true)
	b := newTenant("industrial-b", false)
	run := func(id int, disable bool) error {
		t.Helper()
		_, err := assembly.ApplyIndustrialTemplate(ctx, id, "industrial-test", "test", disable)
		return err
	}
	ticket := func(id int) *ent.TicketType {
		t.Helper()
		record, err := client.TicketType.Query().Where(tickettype.TenantIDEQ(int64(id)), tickettype.CodeEQ(industrialTicketCode)).Only(ctx)
		require.NoError(t, err)
		return record
	}
	require.NoError(t, run(a, false))
	first := ticket(a)
	require.Equal(t, industrialTicketCode, first.WorkflowDefinitionKey)
	require.Contains(t, first.CustomFields, "faultSymptom")
	roles, err := client.Role.Query().Where(role.TenantIDEQ(a)).All(ctx)
	require.NoError(t, err)
	require.Len(t, roles, 2)
	for _, configured := range roles {
		grants, err := client.RolePermission.Query().Where(rolepermission.TenantIDEQ(a), rolepermission.RoleIDEQ(configured.ID)).Count(ctx)
		require.NoError(t, err)
		require.Positive(t, grants)
	}
	flow, err := client.ProcessDefinition.Query().Where(processdefinition.TenantIDEQ(a), processdefinition.KeyEQ(industrialTicketCode)).Only(ctx)
	require.NoError(t, err)
	require.True(t, flow.IsActive)
	verifyIndustrialTicketHTTP(t, ctx, client, a, b, first.ID)

	require.NoError(t, run(a, false))
	require.Equal(t, first.ID, ticket(a).ID)
	require.ErrorContains(t, run(b, false), "permission catalog")
	afterRollback, err := client.CIType.Query().Where(citype.TenantIDEQ(b)).Count(ctx)
	require.NoError(t, err)
	require.Zero(t, afterRollback)
	require.ErrorContains(t, run(b, true), "not installed")
	require.Equal(t, "active", ticket(a).Status)

	require.NoError(t, run(a, true))
	require.NoError(t, run(a, true))
	require.Equal(t, "inactive", ticket(a).Status)
	instances, err := client.ProcessInstance.Query().Where(processinstance.TenantIDEQ(a)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, instances, "deactivation must retain the running workflow")
	require.NoError(t, run(a, false))
	require.Equal(t, "active", ticket(a).Status)

	// Exercise a subsequent manifest version through the same fenced engine.
	next, err := newIndustrialTemplate(assembly.Seeder, false)
	require.NoError(t, err)
	next.version = "1.1.0"
	next.fields["serviceNote"] = map[string]any{"id": "serviceNote", "name": "serviceNote", "label": "维修备注", "type": "textarea", "order": 2}
	next.checksum = strings.Repeat("a", 64)
	engine, err := initialization.NewEngine(assembly.Store, []initialization.Initializer{next}, productionLeaseTTL)
	require.NoError(t, err)
	req, err := PlatformRequest("industrial-test", "test", false)
	require.NoError(t, err)
	req.Scope = initialization.Scope{Type: "tenant", ID: int64(a)}
	req.TargetVersion = next.version
	require.NoError(t, ticket(a).Update().SetName("租户自定义").Exec(ctx))
	_, err = engine.Apply(ctx, req)
	require.ErrorContains(t, err, "customized")
	require.Equal(t, "租户自定义", ticket(a).Name)
	require.NoError(t, ticket(a).Update().SetName(first.Name).Exec(ctx))
	_, err = engine.Apply(ctx, req)
	require.NoError(t, err)
	records, err := assembly.Store.ListManagedRecords(ctx, req.Scope)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, next.version, records[0].SourceVersion)
	require.Contains(t, ticket(a).CustomFields, "serviceNote")
	require.ErrorContains(t, run(a, false), "cannot be replaced")

	require.NoError(t, ticket(a).Update().SetName("租户自定义").Exec(ctx))
	next.disable = true
	_, err = engine.Apply(ctx, req)
	require.ErrorContains(t, err, "customized")
	require.Equal(t, "租户自定义", ticket(a).Name)
}

func verifyIndustrialTicketHTTP(t *testing.T, ctx context.Context, client *ent.Client, tenantID, otherTenantID, typeID int) {
	t.Helper()
	logger := zap.NewNop().Sugar()
	production := services.NewTicketServiceForTest(client, logger)
	production.EnableWorkflowOutbox()
	handler := ticketHandler.NewHandler(ticketHandler.NewService(nil, production, nil, logger))
	create := func(asTenant int, form string) *httptest.ResponseRecorder {
		t.Helper()
		actor, err := client.User.Query().Where(user.TenantIDEQ(asTenant), user.UsernameEQ("admin")).Only(ctx)
		require.NoError(t, err)
		engine := gin.New()
		engine.POST("/api/v1/tickets", func(c *gin.Context) {
			c.Request = c.Request.WithContext(tenantctx.WithTenantID(c.Request.Context(), asTenant))
			c.Set("tenant_id", asTenant)
			c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: asTenant})
			c.Set("user_id", actor.ID)
			handler.CreateTicket(c)
		})
		body := fmt.Sprintf(`{"title":"设备故障","description":"设备无法启动，请维修工程师检查","type":"incident","priority":"medium","ticketTypeId":%d,"formFields":%s}`, typeID, form)
		request := httptest.NewRequest(http.MethodPost, "/api/v1/tickets", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		return response
	}
	response := create(tenantID, `{"faultSymptom":"无法启动"}`)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"code":0`)
	require.Contains(t, response.Body.String(), `"ticketTypeId":`)
	require.NotContains(t, response.Body.String(), "passwordHash")
	command, err := client.OperationalCommand.Query().Where(operationalcommand.TenantIDEQ(tenantID),
		operationalcommand.CommandTypeEQ(commandbus.CommandStartBPMN)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, industrialTicketCode, command.Payload["workflowDefinitionKey"])
	engine := services.NewCustomProcessEngine(client, logger)
	worker := services.NewWorkflowStartCommandHandler(client, services.NewProcessTriggerService(client, engine), nil, logger)
	require.NoError(t, worker.Handle(tenantctx.WithTenantID(ctx, tenantID), command))
	instance, err := client.ProcessInstance.Query().Where(processinstance.TenantIDEQ(tenantID),
		processinstance.BusinessKeyEQ(fmt.Sprintf("ticket:%d", command.AggregateID))).Only(ctx)
	require.NoError(t, err)
	task, err := client.ProcessTask.Query().Where(processtask.ProcessInstanceIDEQ(instance.ID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "industrial_technician", task.CandidateGroups)
	response = create(tenantID, `{}`)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"code":1001`)
	response = create(otherTenantID, `{"faultSymptom":"无法启动"}`)
	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"code":4004`)
}
