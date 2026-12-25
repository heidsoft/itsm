package integration

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/change"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/problem"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/processtask"
	"itsm-backend/ent/release"
	"itsm-backend/ent/servicerequest"
	"itsm-backend/ent/ticket"
	services "itsm-backend/internal/services"
	"itsm-backend/service/bpmn"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// V10.4 P0-A：六域真实 PostgreSQL 双事务并发一致性守卫。
// 仅允许连接 itsm_v104_ 前缀的隔离测试库；未设置 DSN 时明确 SKIP（BLOCKED）。
func v104PGDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_V104_CONSISTENCY_DSN")
	if dsn == "" {
		t.Skip("ITSM_V104_CONSISTENCY_DSN not set: real PostgreSQL dual-transaction consistency is BLOCKED")
	}
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	require.Contains(t, []string{"postgres", "postgresql"}, parsed.Scheme)
	require.False(t, parsed.Query().Has("dbname"), "database overrides are not allowed")
	dbName := strings.TrimPrefix(parsed.Path, "/")
	require.True(t, strings.HasPrefix(dbName, "itsm_v104_"),
		"V10.4 PostgreSQL guard 只允许连接 itsm_v104_ 前缀的隔离测试库，当前=%q", dbName)
	return dsn
}

const v104UserTaskBPMN = `<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL" id="Def_V104" targetNamespace="http://bpmn.io/schema/bpmn">
  <bpmn:process id="Proc_V104" isExecutable="true">
    <bpmn:startEvent id="Start_1" name="开始"/>
    <bpmn:userTask id="Task_1" name="处理"/>
    <bpmn:endEvent id="End_1" name="结束"/>
    <bpmn:sequenceFlow id="F_1" sourceRef="Start_1" targetRef="Task_1"/>
    <bpmn:sequenceFlow id="F_2" sourceRef="Task_1" targetRef="End_1"/>
  </bpmn:process>
</bpmn:definitions>`

type v104AggregateCase struct {
	aggregate     string
	initialStatus string
	terminal      string
	seed          func(ctx context.Context, tx *ent.Tx, tenantID, userID int) (int, error)
	markTerminal  func(ctx context.Context, tx *ent.Tx, id int) error
	statusOf      func(ctx context.Context, client *ent.Client, id int) (string, error)
}

func v104AggregateCases() []v104AggregateCase {
	return []v104AggregateCase{
		{
			aggregate: "ticket", initialStatus: "new", terminal: "closed",
			seed: func(ctx context.Context, tx *ent.Tx, tenantID, userID int) (int, error) {
				r, err := tx.Ticket.Create().SetTicketNumber("V104-TKT-" + fmt.Sprint(tenantID)).SetTitle("V104 ticket").
					SetType("incident").SetPriority("medium").SetStatus("new").
					SetRequesterID(userID).SetTenantID(tenantID).Save(ctx)
				if err != nil {
					return 0, err
				}
				return r.ID, nil
			},
			markTerminal: func(ctx context.Context, tx *ent.Tx, id int) error {
				return tx.Ticket.UpdateOneID(id).SetStatus("closed").Exec(ctx)
			},
			statusOf: func(ctx context.Context, client *ent.Client, id int) (string, error) {
				r, err := client.Ticket.Query().Where(ticket.IDEQ(id)).Only(ctx)
				if err != nil {
					return "", err
				}
				return r.Status, nil
			},
		},
		{
			aggregate: "service_request", initialStatus: "submitted", terminal: "delivered",
			seed: func(ctx context.Context, tx *ent.Tx, tenantID, userID int) (int, error) {
				cat, err := tx.ServiceCatalog.Create().SetName("V104 catalog " + fmt.Sprint(tenantID)).
					SetCategory("access").SetStatus("active").SetTenantID(tenantID).Save(ctx)
				if err != nil {
					return 0, err
				}
				r, err := tx.ServiceRequest.Create().SetTenantID(tenantID).SetCatalogID(cat.ID).
					SetRequesterID(userID).SetTitle("V104 SR").SetStatus("submitted").Save(ctx)
				if err != nil {
					return 0, err
				}
				return r.ID, nil
			},
			markTerminal: func(ctx context.Context, tx *ent.Tx, id int) error {
				return tx.ServiceRequest.UpdateOneID(id).SetStatus("delivered").Exec(ctx)
			},
			statusOf: func(ctx context.Context, client *ent.Client, id int) (string, error) {
				r, err := client.ServiceRequest.Query().Where(servicerequest.IDEQ(id)).Only(ctx)
				if err != nil {
					return "", err
				}
				return r.Status, nil
			},
		},
		{
			aggregate: "problem", initialStatus: "open", terminal: "closed",
			seed: func(ctx context.Context, tx *ent.Tx, tenantID, userID int) (int, error) {
				r, err := tx.Problem.Create().SetTitle("V104 problem").SetStatus("open").
					SetCreatedBy(userID).SetTenantID(tenantID).Save(ctx)
				if err != nil {
					return 0, err
				}
				return r.ID, nil
			},
			markTerminal: func(ctx context.Context, tx *ent.Tx, id int) error {
				return tx.Problem.UpdateOneID(id).SetStatus("closed").Exec(ctx)
			},
			statusOf: func(ctx context.Context, client *ent.Client, id int) (string, error) {
				r, err := client.Problem.Query().Where(problem.IDEQ(id)).Only(ctx)
				if err != nil {
					return "", err
				}
				return r.Status, nil
			},
		},
		{
			aggregate: "incident", initialStatus: "new", terminal: "closed",
			seed: func(ctx context.Context, tx *ent.Tx, tenantID, userID int) (int, error) {
				r, err := tx.Incident.Create().SetTitle("V104 incident").SetIncidentNumber("INC-V104-" + fmt.Sprint(tenantID)).
					SetStatus("new").SetReporterID(userID).SetTenantID(tenantID).Save(ctx)
				if err != nil {
					return 0, err
				}
				return r.ID, nil
			},
			markTerminal: func(ctx context.Context, tx *ent.Tx, id int) error {
				return tx.Incident.UpdateOneID(id).SetStatus("closed").Exec(ctx)
			},
			statusOf: func(ctx context.Context, client *ent.Client, id int) (string, error) {
				r, err := client.Incident.Query().Where(incident.IDEQ(id)).Only(ctx)
				if err != nil {
					return "", err
				}
				return r.Status, nil
			},
		},
		{
			aggregate: "change", initialStatus: "pending", terminal: "closed",
			seed: func(ctx context.Context, tx *ent.Tx, tenantID, userID int) (int, error) {
				r, err := tx.Change.Create().SetTitle("V104 change").SetChangeNumber("CHG-V104-" + fmt.Sprint(tenantID)).
					SetStatus("pending").SetCreatedBy(userID).SetTenantID(tenantID).Save(ctx)
				if err != nil {
					return 0, err
				}
				return r.ID, nil
			},
			markTerminal: func(ctx context.Context, tx *ent.Tx, id int) error {
				return tx.Change.UpdateOneID(id).SetStatus("closed").Exec(ctx)
			},
			statusOf: func(ctx context.Context, client *ent.Client, id int) (string, error) {
				r, err := client.Change.Query().Where(change.IDEQ(id)).Only(ctx)
				if err != nil {
					return "", err
				}
				return string(r.Status), nil
			},
		},
		{
			aggregate: "release", initialStatus: "scheduled", terminal: "completed",
			seed: func(ctx context.Context, tx *ent.Tx, tenantID, userID int) (int, error) {
				r, err := tx.Release.Create().SetTitle("V104 release").SetReleaseNumber("REL-V104-" + fmt.Sprint(tenantID)).
					SetStatus("scheduled").SetCreatedBy(userID).SetTenantID(tenantID).Save(ctx)
				if err != nil {
					return 0, err
				}
				return r.ID, nil
			},
			markTerminal: func(ctx context.Context, tx *ent.Tx, id int) error {
				return tx.Release.UpdateOneID(id).SetStatus("completed").Exec(ctx)
			},
			statusOf: func(ctx context.Context, client *ent.Client, id int) (string, error) {
				r, err := client.Release.Query().Where(release.IDEQ(id)).Only(ctx)
				if err != nil {
					return "", err
				}
				return string(r.Status), nil
			},
		},
	}
}

// TestV104_P0A_TerminalCommitDuringWorkflowStartGuard_RealPG:
// 通过 pg_blocking_pids 确认终结事务与真实引擎起流事务在业务行上互斥。
// 若 terminalBusinessStart 的终态 SELECT 无行锁，则 PG READ COMMITTED 下重验读到旧快照，
// 最终 DB 同时出现「业务终态 + running 流程实例 + 活动待办」（核心 P0）。
func TestV104_P0A_TerminalCommitDuringWorkflowStartGuard_RealPG(t *testing.T) {
	dsn := v104PGDSN(t)
	observer, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer observer.Close()
	label := fmt.Sprintf("v104_%d", time.Now().UnixNano())
	named := func(role string) string {
		u, err := url.Parse(dsn)
		require.NoError(t, err)
		q := u.Query()
		q.Set("application_name", label+role)
		u.RawQuery = q.Encode()
		return u.String()
	}
	clientA := enttest.Open(t, "postgres", named("_business"))
	defer clientA.Close()
	for _, tc := range v104AggregateCases() {
		t.Run(tc.aggregate, func(t *testing.T) {
			scenarios := []string{"commit", "rollback", "start_first"}
			if tc.aggregate == "ticket" {
				scenarios = append(scenarios, "terminate_first", "complete_first")
			}
			for _, scenario := range scenarios {
				t.Run(scenario, func(t *testing.T) {
					runV104Scenario(t, tc, scenario, clientA, observer, named("_start"), label)
				})
			}
		})
	}
}

func runV104Scenario(t *testing.T, tc v104AggregateCase, scenario string, clientA *ent.Client, observer *sql.DB, startDSN, label string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	logger := zaptest.NewLogger(t).Sugar()
	clientB, err := ent.Open("postgres", startDSN)
	require.NoError(t, err)
	defer clientB.Close()
	defer cancel()

	// 注册生产事务级终态守卫（与 NewWorkflowStartCommandHandler 完全一致）。
	services.NewWorkflowStartCommandHandler(clientB, nil, nil, logger)

	tenant, err := clientA.Tenant.Create().
		SetName("V104 PG Tenant " + tc.aggregate).
		SetCode("v104-pg-" + tc.aggregate + "-" + fmt.Sprintf("%d", time.Now().UnixNano())).
		SetStatus("active").SetType("internal").SetBillingEnabled(false).Save(ctx)
	require.NoError(t, err)
	user, err := clientA.User.Create().
		SetUsername(fmt.Sprintf("v104_%d", tenant.ID)).SetEmail(fmt.Sprintf("v104-%d@example.com", tenant.ID)).
		SetName("V104 User").SetPasswordHash("hash").SetRole("end_user").
		SetActive(true).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	dep, err := clientA.ProcessDeployment.Create().
		SetDeploymentID("v104-dep-" + tc.aggregate + "-" + fmt.Sprintf("%d", tenant.ID)).
		SetDeploymentName("V104 " + tc.aggregate).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)
	defKey := "v104_" + tc.aggregate + "_flow"
	def, err := clientA.ProcessDefinition.Create().
		SetKey(defKey).SetName("V104 " + tc.aggregate).SetVersion("1.0").
		SetBpmnXML([]byte(v104UserTaskBPMN)).SetIsActive(true).SetIsLatest(true).
		SetDeploymentID(dep.ID).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	seedTx, err := clientA.Tx(ctx)
	require.NoError(t, err)
	aggID, err := tc.seed(ctx, seedTx, tenant.ID, user.ID)
	require.NoError(t, err)
	require.NoError(t, seedTx.Commit())

	businessKey := fmt.Sprintf("%s:%d", tc.aggregate, aggID)
	if scenario == "terminate_first" || scenario == "complete_first" {
		c := context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenant.ID)
		first := services.NewCustomProcessEngine(clientB, logger)
		second := services.NewCustomProcessEngine(clientA, logger)
		inst, err := first.StartProcess(c, defKey, businessKey, nil)
		require.NoError(t, err)
		task, err := clientA.ProcessTask.Query().Where(processtask.TenantID(tenant.ID), processtask.ProcessInstanceID(inst.ID)).Only(ctx)
		require.NoError(t, err)
		raceV105Lifecycle(t, bpmn.WithBPMNSystemAdvance(c), observer, label, clientB, first, second, inst, task, scenario)
		return
	}
	original, err := tc.statusOf(ctx, clientA, aggID)
	require.NoError(t, err)
	require.Equal(t, tc.initialStatus, original)
	businessTx, err := clientA.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = businessTx.Rollback() }()
	locked, resume := make(chan struct{}), make(chan struct{})
	if scenario == "start_first" {
		installV104Barrier(t, clientB, tc.aggregate, locked, resume)
	} else {
		require.NoError(t, tc.markTerminal(ctx, businessTx, aggID))
	}
	// T2：Worker 在独立连接上启动流程（StartProcessWithVersion 内部事务）。
	type startResult struct {
		inst *ent.ProcessInstance
		err  error
	}
	resultCh := make(chan startResult, 1)
	go func() {
		bpmnCtx := context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenant.ID)
		engine := services.NewCustomProcessEngine(clientB, logger)
		starter, ok := engine.(services.VersionedProcessStarter)
		if !ok {
			resultCh <- startResult{err: fmt.Errorf("engine does not implement VersionedProcessStarter")}
			return
		}
		inst, serr := starter.StartProcessWithVersion(bpmnCtx, defKey, "1.0", businessKey, nil)
		resultCh <- startResult{inst: inst, err: serr}
	}()

	if scenario == "start_first" {
		// Pause after the production guard has read the row, before INSERT.
		select {
		case <-locked:
		case early := <-resultCh:
			t.Fatalf("guard not reached: %v", early.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		write := make(chan error, 1)
		go func() { write <- tc.markTerminal(ctx, businessTx, aggID) }()
		waitV104Lock(t, ctx, observer, label+"_business", label+"_start")
		close(resume)
		require.NoError(t, <-write)
		// A raw fixture update cannot stand in for domain lifecycle cleanup.
		require.NoError(t, businessTx.Rollback())
	} else {
		waitV104Lock(t, ctx, observer, label+"_start", label+"_business")
		if scenario == "commit" {
			require.NoError(t, businessTx.Commit())
		} else {
			require.NoError(t, businessTx.Rollback())
		}
	}
	var res startResult
	select {
	case res = <-resultCh:
	case <-time.After(30 * time.Second):
		t.Fatal("worker start did not finish")
	}

	status, err := tc.statusOf(ctx, clientA, aggID)
	require.NoError(t, err)
	instances, err := clientA.ProcessInstance.Query().Where(
		processinstance.TenantIDEQ(tenant.ID), processinstance.BusinessKeyEQ(businessKey),
	).All(ctx)
	require.NoError(t, err)
	tasks, err := clientA.ProcessTask.Query().Where(processtask.TenantIDEQ(tenant.ID)).All(ctx)
	require.NoError(t, err)

	t.Logf("V104 P0-A %s: business=%s startErr=%v instances=%d tasks=%d def=%d",
		tc.aggregate, status, res.err, len(instances), len(tasks), def.ID)
	if scenario != "commit" {
		require.NoError(t, res.err)
		require.NotNil(t, res.inst)
		require.Equal(t, original, status)
		require.Len(t, instances, 1)
		require.Equal(t, "running", instances[0].Status)
		require.Len(t, tasks, 1)
		require.Equal(t, instances[0].ID, tasks[0].ProcessInstanceID)
		require.NotContains(t, []string{"completed", "cancelled"}, tasks[0].Status)
		return
	}
	require.ErrorContains(t, res.err, "business aggregate already terminal")
	require.Nil(t, res.inst)
	require.Equal(t, tc.terminal, status)
	if len(instances) > 0 {
		t.Errorf("P0 RACE REPRODUCED: %s business=%s + process_instance=%d status=%s active_tasks=%d",
			tc.aggregate, status, instances[0].ID, instances[0].Status, len(tasks))
	}
	require.Empty(t, tasks, "终态业务不得遗留活动待办")
}

// Observe the actual waiter/blocker edge. A slow query or missing lock must fail.
func waitV104Lock(t *testing.T, ctx context.Context, db *sql.DB, waiter, holder string) {
	t.Helper()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT FROM pg_stat_activity w JOIN pg_stat_activity h ON h.pid = ANY(pg_blocking_pids(w.pid))
 WHERE w.application_name=$1 AND h.application_name=$2 AND w.wait_event_type='Lock'
 AND w.datname=current_database() AND h.datname=current_database())`, waiter, holder).Scan(&blocked)
		return err == nil && blocked
	}, 8*time.Second, 25*time.Millisecond, "missing PostgreSQL lock edge %s -> %s", waiter, holder)
	t.Logf("pg_blocking_pids: %s waits for %s", waiter, holder)
}

func installV104Barrier(t *testing.T, client *ent.Client, aggregate string, locked, resume chan struct{}) {
	t.Helper()
	intercept := func(register func(ent.Interceptor)) {
		register(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
			return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
				v, err := next.Query(ctx, q)
				if err == nil {
					select {
					case <-locked:
					default:
						close(locked)
					}
					select {
					case <-resume:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return v, err
			})
		}))
	}
	switch aggregate {
	case "ticket":
		intercept(func(i ent.Interceptor) { client.Ticket.Intercept(i) })
	case "service_request":
		intercept(func(i ent.Interceptor) { client.ServiceRequest.Intercept(i) })
	case "problem":
		intercept(func(i ent.Interceptor) { client.Problem.Intercept(i) })
	case "incident":
		intercept(func(i ent.Interceptor) { client.Incident.Intercept(i) })
	case "change":
		intercept(func(i ent.Interceptor) { client.Change.Intercept(i) })
	case "release":
		intercept(func(i ent.Interceptor) { client.Release.Intercept(i) })
	default:
		t.Fatalf("unknown aggregate %s", aggregate)
	}
}

// Hold the winner immediately after its first instance update. The loser must
// wait without holding a task lock, then reject the stale action as a conflict.
func raceV105Lifecycle(t *testing.T, ctx context.Context, observer *sql.DB, label string, client *ent.Client,
	first, second services.ProcessEngine, inst *ent.ProcessInstance, task *ent.ProcessTask, scenario string,
) {
	t.Helper()
	locked, resume := make(chan struct{}), make(chan struct{})
	client.ProcessInstance.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			v, err := next.Mutate(ctx, m)
			if err == nil && m.Op() == ent.OpUpdateOne {
				select {
				case <-locked:
				default:
					close(locked)
				}
				select {
				case <-resume:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return v, err
		})
	})
	complete := func(e services.ProcessEngine) error { return e.CompleteTask(ctx, task.TaskID, nil) }
	terminate := func(e services.ProcessEngine) error {
		return e.TerminateProcess(ctx, inst.ProcessInstanceID, "V105 manual termination")
	}
	win, lose := terminate, complete
	wantInstance, wantTask := "terminated", "cancelled"
	if scenario == "complete_first" {
		win, lose = complete, terminate
		wantInstance, wantTask = "completed", "completed"
	}
	winner, loser := make(chan error, 1), make(chan error, 1)
	go func() { winner <- win(first) }()
	select {
	case <-locked:
	case err := <-winner:
		t.Fatalf("instance update not reached: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() { loser <- lose(second) }()
	waitV104Lock(t, ctx, observer, label+"_business", label+"_start")
	close(resume)
	winErr, loseErr := <-winner, <-loser
	require.NoError(t, winErr)
	if scenario == "complete_first" {
		var conflict *common.AppError
		require.ErrorAs(t, loseErr, &conflict)
		require.Equal(t, common.ErrCodeConflict, conflict.Code)
	} else {
		var conflict *common.BusinessError
		require.ErrorAs(t, loseErr, &conflict)
		require.Equal(t, common.ConflictCode, conflict.Code)
	}
	current, err := client.ProcessInstance.Query().Where(processinstance.ID(inst.ID), processinstance.TenantID(inst.TenantID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, wantInstance, current.Status)
	result, err := client.ProcessTask.Query().Where(processtask.ProcessInstanceID(inst.ID), processtask.TenantID(inst.TenantID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, wantTask, result.Status)
}
