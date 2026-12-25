//go:build integration

package change

import (
	"context"
	"database/sql"
	"fmt"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/ent"
	"itsm-backend/ent/processtask"
	workflow "itsm-backend/handlers/bpmn"
	"itsm-backend/internal/bpmntemplates"
	service "itsm-backend/internal/services"
	"itsm-backend/middleware"
	"itsm-backend/service/bpmn"
)

// Run against a disposable database. Hold a task row lock until both claims reach PostgreSQL.
func TestChangeAssessmentPostgresHTTP(t *testing.T) {
	dsn := os.Getenv("ITSM_CHANGE_ASSESSMENT_DSN")
	require.NotEmpty(t, dsn)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	client := ent.NewClient(ent.Driver(entsql.OpenDB("postgres", db)))
	ctx := context.Background()
	var dbName string
	require.NoError(t, db.QueryRow("SELECT current_database()").Scan(&dbName))
	require.Equal(t, "itsm_qa414_pg", dbName)
	require.NoError(t, client.Schema.Create(ctx))
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS change_approval_chains (
id bigserial PRIMARY KEY, change_id bigint NOT NULL, tenant_id bigint NOT NULL,
level int NOT NULL, approver_id bigint NOT NULL, role text NOT NULL, status text NOT NULL,
is_required boolean NOT NULL, approval_type text NOT NULL DEFAULT 'serial', threshold int NOT NULL DEFAULT 1, created_at timestamp)`)
	require.NoError(t, err)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	tenant := client.Tenant.Create().SetName(suffix).SetCode(suffix).SetDomain(suffix + ".example.com").SetStatus("active").SaveX(ctx).ID
	mk := func(name string) int {
		return client.User.Create().SetUsername(name + suffix).SetEmail(name + suffix + "@example.com").SetName(name).SetPasswordHash("hash").SetRole("super_admin").SetActive(true).SetTenantID(tenant).SaveX(ctx).ID
	}
	creator := mk("creator")
	item := client.Change.Create().SetTitle("assessment").SetDescription("test").SetStatus("draft").SetCreatedBy(creator).SetTenantID(tenant).SaveX(ctx)
	xml, err := bpmntemplates.FS().ReadFile("bpmn/change_normal_flow.bpmn")
	require.NoError(t, err)
	deployment := client.ProcessDeployment.Create().SetDeploymentID(suffix).SetDeploymentName("assessment").SetDeploymentTime(time.Now()).SetDeployedBy("test").SetIsActive(true).SetTenantID(tenant).SaveX(ctx)
	client.ProcessDefinition.Create().SetKey("change_normal_flow").SetName("normal").SetVersion("1").SetIsActive(true).SetIsLatest(true).SetBpmnXML(xml).SetDeploymentID(deployment.ID).SetDeployedAt(time.Now()).SetTenantID(tenant).SaveX(ctx)
	logger := zaptest.NewLogger(t).Sugar()
	engine := service.NewCustomProcessEngine(client, logger)
	ctx = context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenant)
	instance, err := engine.StartProcess(ctx, "change_normal_flow", fmt.Sprintf("change:%d", item.ID), map[string]interface{}{"business_type": "change", "business_id": fmt.Sprint(item.ID), "triggered_by": fmt.Sprint(creator), "need_approval": true})
	require.NoError(t, err)
	task := client.ProcessTask.Query().Where(processtask.TenantID(tenant), processtask.ProcessInstanceID(instance.ID)).OnlyX(ctx)
	require.Equal(t, "Activity_Assessment", task.TaskDefinitionKey)
	h := NewHandler(newTestService(NewEntRepository(client, db), client, logger, nil))
	w := workflow.NewWorkflowHandler(engine, nil)
	route := gin.New()
	route.Use(func(c *gin.Context) {
		actor, _ := strconv.Atoi(c.Param("actor"))
		c.Set("user_id", actor)
		c.Set("tenant_id", tenant)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant})
	})
	route.POST("/:actor/changes/:id/submit", h.SubmitChange)
	route.POST("/:actor/changes/:id/approve", h.TransitionStatus)
	route.PUT("/:actor/tasks/:id/claim", w.ClaimTask)
	route.PUT("/:actor/tasks/:id/assign", w.AssignTask)
	route.PUT("/:actor/tasks/:id/complete", w.CompleteTask)
	post := func(actor int, path, body string) *httptest.ResponseRecorder {
		method := "POST"
		if strings.HasPrefix(path, "tasks/") {
			method = "PUT"
		}
		r := httptest.NewRequest(method, fmt.Sprintf("/%d/%s", actor, path), strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		route.ServeHTTP(rec, r)
		return rec
	}
	check := func(actor int, path, body string, status int) {
		t.Helper()
		rec := post(actor, path, body)
		require.Equal(t, status, rec.Code, rec.Body.String())
	}
	changePath := fmt.Sprintf("changes/%d/", item.ID)
	taskPath := "tasks/" + task.TaskID + "/"
	unqualified := mk("unqualified")
	client.User.UpdateOneID(unqualified).SetRole("end_user").ExecX(ctx)
	foreign := client.Tenant.Create().SetName("other" + suffix).SetCode("b" + suffix).SetDomain("b" + suffix + ".example.com").SetStatus("active").SaveX(ctx)
	outsider := mk("foreign")
	client.User.UpdateOneID(outsider).SetTenantID(foreign.ID).ExecX(ctx)
	check(creator, changePath+"submit", fmt.Sprintf(`{"approverIds":[%d]}`, unqualified), 409)
	require.Equal(t, "draft", string(client.Change.GetX(ctx, item.ID).Status))
	approver := mk("approver")
	late, err := NewEntRepository(client, db).CreateWithWorkflowCommand(ctx, &Change{Title: "late workflow", Description: "test", Type: "normal", Status: "draft", CreatedBy: creator, TenantID: tenant, Priority: "medium", RiskLevel: "low", ImpactScope: "low"})
	require.NoError(t, err)
	latePath := fmt.Sprintf("changes/%d/", late.ID)
	check(creator, latePath+"submit", fmt.Sprintf(`{"approverIds":[%d]}`, approver), 200)
	check(approver, latePath+"approve", "{}", 409)
	require.Equal(t, "pending", string(client.Change.GetX(ctx, late.ID).Status))
	assessor := mk("assessor")
	other := mk("other")
	check(creator, changePath+"submit", fmt.Sprintf(`{"approverIds":[%d]}`, approver), 200)
	require.Equal(t, "created", client.ProcessTask.GetX(ctx, task.ID).Status)
	before := client.ProcessAuditLog.Query().CountX(ctx)
	decisions := client.ProcessApprovalDecision.Query().CountX(ctx)
	check(unqualified, taskPath+"claim", "{}", 403)
	check(outsider, taskPath+"claim", "{}", 403)
	check(creator, taskPath+"claim", "{}", 403)
	check(creator, fmt.Sprintf("tasks/%d/claim", task.ID), "{}", 403)
	check(creator, taskPath+"assign", fmt.Sprintf(`{"assignee":"%d"}`, creator), 403)
	check(assessor, taskPath+"assign", fmt.Sprintf(`{"assignee":"creator%s"}`, suffix), 403)
	check(creator, taskPath+"complete", "{}", 403)
	check(approver, changePath+"approve", "{}", 409)
	require.Equal(t, before, client.ProcessAuditLog.Query().CountX(ctx))
	require.Empty(t, client.ProcessTask.GetX(ctx, task.ID).Assignee)
	require.Equal(t, "pending", string(client.Change.GetX(ctx, item.ID).Status))
	require.Equal(t, decisions, client.ProcessApprovalDecision.Query().CountX(ctx))
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	var pid int
	require.NoError(t, tx.QueryRow("SELECT pg_backend_pid() FROM process_tasks WHERE id=$1 FOR UPDATE", task.ID).Scan(&pid))
	results := make(chan int, 2)
	for _, actor := range []int{assessor, other} {
		go func() { results <- post(actor, taskPath+"claim", "{}").Code }()
	}
	require.Eventually(t, func() bool {
		var n int
		return db.QueryRow("SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query ILIKE '%UPDATE%process_tasks%' AND pid<>$1", pid).Scan(&n) == nil && n == 2
	}, 5*time.Second, 20*time.Millisecond)
	require.NoError(t, tx.Commit())
	require.ElementsMatch(t, []int{200, 409}, []int{<-results, <-results})
	winner, err := strconv.Atoi(client.ProcessTask.GetX(ctx, task.ID).Assignee)
	require.NoError(t, err)
	check(creator, taskPath+"complete", "{}", 403)
	check(winner, taskPath+"complete", `{"variables":{"need_approval":false}}`, 200)
	require.Equal(t, "Activity_CABApproval", client.ProcessInstance.GetX(ctx, instance.ID).CurrentActivityID)
	require.Equal(t, decisions, client.ProcessApprovalDecision.Query().CountX(ctx))
	cab := client.ProcessTask.Query().Where(processtask.ProcessInstanceID(instance.ID), processtask.TenantID(tenant), processtask.TaskDefinitionKey("Activity_CABApproval")).OnlyX(ctx)
	check(creator, "tasks/"+cab.TaskID+"/complete", "{}", 403)
	check(winner, "tasks/"+cab.TaskID+"/complete", "{}", 403)
	check(creator, changePath+"approve", "{}", 403)
	check(approver, changePath+"approve", "{}", 200)
	require.Equal(t, "approved", string(client.Change.GetX(ctx, item.ID).Status))
	require.Equal(t, "Activity_Schedule", client.ProcessInstance.GetX(ctx, instance.ID).CurrentActivityID)
	require.Equal(t, decisions+1, client.ProcessApprovalDecision.Query().CountX(ctx))
}
