package integration

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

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
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	return []v104AggregateCase{
		{
			aggregate: "ticket", initialStatus: "new", terminal: "closed",
			seed: func(ctx context.Context, tx *ent.Tx, tenantID, userID int) (int, error) {
				r, err := tx.Ticket.Create().SetTicketNumber("V104-TKT-" + suffix).SetTitle("V104 ticket").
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
				cat, err := tx.ServiceCatalog.Create().SetName("V104 catalog " + suffix).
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
				r, err := tx.Incident.Create().SetTitle("V104 incident").SetIncidentNumber("INC-V104-" + suffix).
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
				r, err := tx.Change.Create().SetTitle("V104 change").SetChangeNumber("CHG-V104-" + suffix).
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
				r, err := tx.Release.Create().SetTitle("V104 release").SetReleaseNumber("REL-V104-" + suffix).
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
// 确定性同步屏障构造「Worker 事务内终态重验已通过、实例 INSERT 之前，业务终结事务提交」。
// 若 terminalBusinessStart 的终态 SELECT 无行锁，则 PG READ COMMITTED 下重验读到旧快照，
// 最终 DB 同时出现「业务终态 + running 流程实例 + 活动待办」（核心 P0）。
func TestV104_P0A_TerminalCommitDuringWorkflowStartGuard_RealPG(t *testing.T) {
	dsn := v104PGDSN(t)
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	for _, tc := range v104AggregateCases() {
		t.Run(tc.aggregate, func(t *testing.T) {
			// 每域独立 schema 前缀不可行（同库），改用独立租户 + 独立聚合行 + 独立流程定义。
			clientA := enttest.Open(t, "postgres", dsn)
			defer clientA.Close()
			clientB, err := ent.Open("postgres", dsn)
			require.NoError(t, err)
			defer clientB.Close()

			// 注册生产事务级终态守卫（与 NewWorkflowStartCommandHandler 完全一致）。
			services.NewWorkflowStartCommandHandler(clientB, nil, nil, logger)

			tenant, err := clientA.Tenant.Create().
				SetName("V104 PG Tenant " + tc.aggregate).
				SetCode("v104-pg-" + tc.aggregate + "-" + fmt.Sprintf("%d", time.Now().UnixNano())).
				SetStatus("active").SetType("internal").SetBillingEnabled(false).Save(ctx)
			require.NoError(t, err)
			user, err := clientA.User.Create().
				SetUsername("v104_" + tc.aggregate).SetEmail("v104-" + tc.aggregate + "@example.com").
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
			guardEntered := make(chan struct{})
			guardReturned := make(chan struct{})

			// 在独立连接 clientB 上观测终态守卫的业务查询何时进入/返回：
			// 无行锁时查询立即返回旧快照；有 FOR UPDATE 时查询阻塞至业务终结事务提交。
			installV104Barrier(t, clientB, tc.aggregate, guardEntered, guardReturned)

			// T1：业务终结事务（持有行锁但尚未提交）。
			businessTx, err := clientA.Tx(ctx)
			require.NoError(t, err)
			require.NoError(t, tc.markTerminal(ctx, businessTx, aggID))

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

			select {
			case <-guardEntered:
			case <-time.After(25 * time.Second):
				_ = businessTx.Rollback()
				t.Fatal("deterministic barrier never reached: guard terminal check did not execute")
			}
			// 判别窗口：无行锁时守卫查询立刻读到旧快照并返回；有 FOR UPDATE 时
			// 守卫查询等待业务终结事务提交（不会返回）。等待有界时间以区分两种行为，
			// 随后提交业务终结并让 Worker 继续，不以 sleep 猜测竞态顺序。
			blockedOnRowLock := false
			select {
			case <-guardReturned:
			case <-time.After(3 * time.Second):
				blockedOnRowLock = true
			}
			require.NoError(t, businessTx.Commit(), "业务终结事务提交")
			t.Logf("V104 P0-A %s: guard_blocked_on_row_lock=%v", tc.aggregate, blockedOnRowLock)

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
			require.Equal(t, tc.terminal, status, "业务终结事务提交后状态必须为终态")
			if len(instances) > 0 {
				t.Errorf("P0 RACE REPRODUCED: %s business=%s + process_instance=%d status=%s active_tasks=%d",
					tc.aggregate, status, instances[0].ID, instances[0].Status, len(tasks))
			}
			require.Empty(t, tasks, "终态业务不得遗留活动待办")
		})
	}
}

func installV104Barrier(t *testing.T, client *ent.Client, aggregate string, entered, returned chan struct{}) {
	t.Helper()
	intercept := func(register func(ent.Interceptor)) {
		register(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
			return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
				select {
				case <-entered:
				default:
					close(entered)
				}
				v, err := next.Query(ctx, q)
				select {
				case <-returned:
				default:
					close(returned)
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
