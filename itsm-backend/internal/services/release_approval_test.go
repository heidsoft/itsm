package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/ent/processapprovaldecision"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/processtask"
	entrelease "itsm-backend/ent/release"
	"itsm-backend/internal/commandbus"
	"itsm-backend/service/bpmn"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	_ "github.com/mattn/go-sqlite3"
)

func newReleaseApprovalTestClient(t *testing.T, dbName string) *ent.Client {
	t.Helper()
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", dbName))
	t.Cleanup(func() { client.Close() })
	return client
}

// setupReleaseApprovalFixture 创建租户、创建人、审批人和一条草稿态发布
func setupReleaseApprovalFixture(t *testing.T, client *ent.Client, code string) (tenantID, creatorID, approverID, releaseID int) {
	t.Helper()
	ctx := context.Background()
	tenant, err := client.Tenant.Create().
		SetName("Release Tenant " + code).
		SetCode("rel-" + code).
		SetDomain("rel-" + code + ".example.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	creator, err := client.User.Create().
		SetUsername("rel-creator-" + code).
		SetEmail("rel-creator-" + code + "@example.com").
		SetName("Release Creator " + code).
		SetPasswordHash("hash").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	approver, err := client.User.Create().
		SetUsername("rel-approver-" + code).
		SetEmail("rel-approver-" + code + "@example.com").
		SetName("Release Approver " + code).
		SetPasswordHash("hash").
		SetRole("manager").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	releaseEntity, err := client.Release.Create().
		SetReleaseNumber("REL-" + code).
		SetTitle("Release " + code).
		SetStatus("draft").
		SetCreatedBy(creator.ID).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	return tenant.ID, creator.ID, approver.ID, releaseEntity.ID
}

func TestApplyReleaseApproval_ApproveMovesDraftToScheduled(t *testing.T) {
	client := newReleaseApprovalTestClient(t, "rel_approve_ok")
	tenantID, _, approverID, releaseID := setupReleaseApprovalFixture(t, client, "aok")
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "aok", fmt.Sprintf("release:%d", releaseID), approverID)
	svc := NewReleaseService(client, zaptest.NewLogger(t).Sugar())

	resp, err := svc.ApplyReleaseApproval(context.Background(), releaseID, tenantID, approverID, "approve", "同意发布")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "scheduled", resp.Status)
	task, err := client.ProcessTask.Get(context.Background(), taskID)
	require.NoError(t, err)
	require.Equal(t, "completed", task.Status)
	require.Equal(t, "approved", task.TaskVariables["approvalResult"])
	decision, err := client.ProcessApprovalDecision.Query().Only(context.Background())
	require.NoError(t, err)
	require.Equal(t, approverID, decision.ActorID)
}

func TestApplyReleaseApproval_RejectMovesDraftToCancelled(t *testing.T) {
	client := newReleaseApprovalTestClient(t, "rel_reject_ok")
	tenantID, _, approverID, releaseID := setupReleaseApprovalFixture(t, client, "rok")
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "rok", fmt.Sprintf("release:%d", releaseID), approverID)
	svc := NewReleaseService(client, zaptest.NewLogger(t).Sugar())

	resp, err := svc.ApplyReleaseApproval(context.Background(), releaseID, tenantID, approverID, "reject", "风险过高")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "cancelled", resp.Status)
	task, err := client.ProcessTask.Get(context.Background(), taskID)
	require.NoError(t, err)
	require.Equal(t, "completed", task.Status)
	require.Equal(t, "rejected", task.TaskVariables["approvalResult"])
	decision, err := client.ProcessApprovalDecision.Query().Only(context.Background())
	require.NoError(t, err)
	require.Equal(t, approverID, decision.ActorID)
}

// Serialize persisted fields, excluding Ent's non-comparable driver/log config.
func releaseApprovalSnapshot(t *testing.T, rows ...any) []byte {
	t.Helper()
	data, err := json.Marshal(rows)
	require.NoError(t, err)
	return data
}

func TestApplyReleaseApproval_NoBPMNDoesNotWrite(t *testing.T) {
	for _, state := range []string{"noInstance", "noPendingTask"} {
		for _, action := range []string{"approve", "reject"} {
			t.Run(state+"/"+action, func(t *testing.T) {
				client := newReleaseApprovalTestClient(t, "release-"+state+"-"+action)
				tenantID, _, approverID, releaseID := setupReleaseApprovalFixture(t, client, "absent")
				ctx := context.Background()
				if state == "noPendingTask" {
					_, taskID := createBridgeProcessFixture(t, client, tenantID, "absent", fmt.Sprintf("release:%d", releaseID), approverID)
					_, err := client.ProcessTask.UpdateOneID(taskID).SetStatus("completed").Save(ctx)
					require.NoError(t, err)
				}
				before, err := client.Release.Get(ctx, releaseID)
				require.NoError(t, err)
				tasksBefore, err := client.ProcessTask.Query().All(ctx)
				require.NoError(t, err)
				instancesBefore, err := client.ProcessInstance.Query().All(ctx)
				require.NoError(t, err)
				svc := NewReleaseService(client, zaptest.NewLogger(t).Sugar())
				for attempt := 0; attempt < 2; attempt++ {
					resp, err := svc.ApplyReleaseApproval(ctx, releaseID, tenantID, approverID, action, "decision")
					var businessErr *common.BusinessError
					require.ErrorAs(t, err, &businessErr)
					require.Equal(t, common.ConflictCode, businessErr.Code)
					require.Nil(t, resp)
					after, err := client.Release.Get(ctx, releaseID)
					require.NoError(t, err)
					tasksAfter, err := client.ProcessTask.Query().All(ctx)
					require.NoError(t, err)
					instancesAfter, err := client.ProcessInstance.Query().All(ctx)
					require.NoError(t, err)
					require.Equal(t, releaseApprovalSnapshot(t, before, tasksBefore, instancesBefore),
						releaseApprovalSnapshot(t, after, tasksAfter, instancesAfter))
					decisions, err := client.ProcessApprovalDecision.Query().Count(ctx)
					require.NoError(t, err)
					require.Zero(t, decisions)
					audits, err := client.ProcessAuditLog.Query().Count(ctx)
					require.NoError(t, err)
					require.Zero(t, audits)
				}
			})
		}
	}
}

func TestApplyReleaseApproval_CreatorCannotSelfApprove(t *testing.T) {
	client := newReleaseApprovalTestClient(t, "rel_self")
	tenantID, creatorID, _, releaseID := setupReleaseApprovalFixture(t, client, "self")
	svc := NewReleaseService(client, zaptest.NewLogger(t).Sugar())

	_, err := svc.ApplyReleaseApproval(context.Background(), releaseID, tenantID, creatorID, "approve", "")
	require.Error(t, err, "发布创建人不能审批自己的发布")

	// 状态未被改动
	releaseEntity, gerr := client.Release.Get(context.Background(), releaseID)
	require.NoError(t, gerr)
	assert.Equal(t, entrelease.StatusDraft, releaseEntity.Status)
}

func TestApplyReleaseApproval_NonDraftStatusRejected(t *testing.T) {
	client := newReleaseApprovalTestClient(t, "rel_nondraft")
	tenantID, _, approverID, releaseID := setupReleaseApprovalFixture(t, client, "nd")
	ctx := context.Background()
	_, err := client.Release.UpdateOneID(releaseID).SetStatus("scheduled").Save(ctx)
	require.NoError(t, err)
	svc := NewReleaseService(client, zaptest.NewLogger(t).Sugar())

	_, err = svc.ApplyReleaseApproval(ctx, releaseID, tenantID, approverID, "approve", "")
	require.Error(t, err, "非草稿态发布不允许重复审批")
}

func TestApplyReleaseApproval_InvalidApproverForbidden(t *testing.T) {
	for _, identity := range []string{"foreign", "inactive", "unknown"} {
		for _, action := range []string{"approve", "reject"} {
			t.Run(identity+"/"+action, func(t *testing.T) {
				client := newReleaseApprovalTestClient(t, "rel_invalid_actor_"+identity+"_"+action)
				tenantID, _, approverID, releaseID := setupReleaseApprovalFixture(t, client, "local")
				ctx := context.Background()
				switch identity {
				case "foreign":
					_, _, approverID, _ = setupReleaseApprovalFixture(t, client, "foreign")
				case "inactive":
					_, err := client.User.UpdateOneID(approverID).SetActive(false).Save(ctx)
					require.NoError(t, err)
				case "unknown":
					approverID += 9999
				}
				mutations := 0
				client.Use(func(next ent.Mutator) ent.Mutator {
					return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
						mutations++
						return next.Mutate(ctx, mutation)
					})
				})
				svc := NewReleaseService(client, zaptest.NewLogger(t).Sugar())
				for attempt := 0; attempt < 2; attempt++ {
					resp, err := svc.ApplyReleaseApproval(ctx, releaseID, tenantID, approverID, action, "decision")
					var appErr *common.AppError
					require.ErrorAs(t, err, &appErr)
					require.Equal(t, common.ErrCodeForbidden, appErr.Code)
					require.Equal(t, "审批人不存在或已停用", appErr.Message)
					require.Nil(t, resp)
				}
				require.Zero(t, mutations)
			})
		}
	}
}

func TestApplyReleaseApproval_TenantIsolation(t *testing.T) {
	client := newReleaseApprovalTestClient(t, "rel_tenant_iso")
	_, _, _, releaseID := setupReleaseApprovalFixture(t, client, "tiA")
	tenantB, _, approverB, _ := setupReleaseApprovalFixture(t, client, "tiB")
	svc := NewReleaseService(client, zaptest.NewLogger(t).Sugar())

	// 租户 B 审批租户 A 的发布：按未找到处理（返回 nil, nil）
	resp, err := svc.ApplyReleaseApproval(context.Background(), releaseID, tenantB, approverB, "approve", "")
	require.NoError(t, err)
	assert.Nil(t, resp, "跨租户不得命中其他租户的发布")
}

func TestApplyReleaseApproval_BridgesBPMNTask(t *testing.T) {
	client := newReleaseApprovalTestClient(t, "rel_bridge")
	tenantID, _, approverID, releaseID := setupReleaseApprovalFixture(t, client, "br")
	// 关联运行中的 BPMN 审批流程，待办任务指派给审批人
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "relbr1",
		fmt.Sprintf("release:%d", releaseID), approverID)
	svc := NewReleaseService(client, zaptest.NewLogger(t).Sugar())

	resp, err := svc.ApplyReleaseApproval(context.Background(), releaseID, tenantID, approverID, "approve", "同意")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "scheduled", resp.Status)

	// BPMN 待办任务应被桥接完成
	task, err := client.ProcessTask.Get(context.Background(), taskID)
	require.NoError(t, err)
	assert.Equal(t, "completed", task.Status)
}

func TestApplyReleaseApproval_BridgeFailClosedForUnauthorizedActor(t *testing.T) {
	client := newReleaseApprovalTestClient(t, "rel_bridge_fc")
	tenantID, _, approverID, releaseID := setupReleaseApprovalFixture(t, client, "fc")
	// BPMN 任务指派给其他人：审批人不是流程任务审批人，必须 fail-closed
	createBridgeProcessFixture(t, client, tenantID, "relfc1",
		fmt.Sprintf("release:%d", releaseID), approverID+1000)
	svc := NewReleaseService(client, zaptest.NewLogger(t).Sugar())

	_, err := svc.ApplyReleaseApproval(context.Background(), releaseID, tenantID, approverID, "approve", "")
	require.Error(t, err, "BPMN 任务审批人不匹配时必须中止业务侧审批")

	// 发布状态未被改动
	releaseEntity, gerr := client.Release.Get(context.Background(), releaseID)
	require.NoError(t, gerr)
	assert.Equal(t, entrelease.StatusDraft, releaseEntity.Status)
}

// 审批成功后再次审批必须被拒绝，状态与流程均不得变化。
func TestApplyReleaseApproval_DuplicateApprovalRejected(t *testing.T) {
	client := newReleaseApprovalTestClient(t, "rel_dup")
	tenantID, _, approverID, releaseID := setupReleaseApprovalFixture(t, client, "dup")
	ctx := context.Background()
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "dup1",
		fmt.Sprintf("release:%d", releaseID), approverID)
	svc := NewReleaseService(client, zaptest.NewLogger(t).Sugar())

	resp, err := svc.ApplyReleaseApproval(ctx, releaseID, tenantID, approverID, "approve", "同意")
	require.NoError(t, err)
	require.Equal(t, "scheduled", resp.Status)

	snapAfterFirst := releaseApprovalSnapshot(t,
		mustRelease(t, client, releaseID),
		mustTask(t, client, taskID))

	for _, action := range []string{"approve", "reject"} {
		t.Run(action, func(t *testing.T) {
			resp2, err2 := svc.ApplyReleaseApproval(ctx, releaseID, tenantID, approverID, action, "重复")
			require.Error(t, err2, "已审批的发布不得再次审批")
			require.Nil(t, resp2)
			require.Equal(t, snapAfterFirst, releaseApprovalSnapshot(t,
				mustRelease(t, client, releaseID),
				mustTask(t, client, taskID)))
		})
	}
}

// 业务更新失败时 BPMN 任务完成必须回滚，防止"流程已批、业务未批"的不一致。
func TestApplyReleaseApproval_AtomicCommit_RollbackOnBusinessFailure(t *testing.T) {
	client := newReleaseApprovalTestClient(t, "rel_rollback")
	tenantID, _, approverID, releaseID := setupReleaseApprovalFixture(t, client, "rb")
	ctx := context.Background()
	_, taskID := createBridgeProcessFixture(t, client, tenantID, "rb1",
		fmt.Sprintf("release:%d", releaseID), approverID)

	failReleaseUpdates := true
	client.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
			if _, ok := mutation.(*ent.ReleaseMutation); ok && failReleaseUpdates {
				return nil, fmt.Errorf("simulated release update failure")
			}
			return next.Mutate(ctx, mutation)
		})
	})

	svc := NewReleaseService(client, zaptest.NewLogger(t).Sugar())
	resp, err := svc.ApplyReleaseApproval(ctx, releaseID, tenantID, approverID, "approve", "同意")
	require.Error(t, err, "业务更新失败时审批必须失败")
	require.Nil(t, resp)

	rel, gerr := client.Release.Get(ctx, releaseID)
	require.NoError(t, gerr)
	assert.Equal(t, entrelease.StatusDraft, rel.Status, "发布状态不得变更")

	task, terr := client.ProcessTask.Get(ctx, taskID)
	require.NoError(t, terr)
	assert.Equal(t, "assigned", task.Status, "BPMN 任务必须回滚到原始状态")

	failReleaseUpdates = false
	resp2, err2 := svc.ApplyReleaseApproval(ctx, releaseID, tenantID, approverID, "approve", "重试")
	require.NoError(t, err2)
	require.NotNil(t, resp2)
	assert.Equal(t, "scheduled", resp2.Status)

	task2, terr2 := client.ProcessTask.Get(ctx, taskID)
	require.NoError(t, terr2)
	assert.Equal(t, "completed", task2.Status)
}

func mustRelease(t *testing.T, client *ent.Client, id int) *ent.Release {
	t.Helper()
	r, err := client.Release.Get(context.Background(), id)
	require.NoError(t, err)
	return r
}

func mustTask(t *testing.T, client *ent.Client, id int) *ent.ProcessTask {
	t.Helper()
	task, err := client.ProcessTask.Get(context.Background(), id)
	require.NoError(t, err)
	return task
}

func TestReleaseLifecyclePostgres(t *testing.T) {
	dsn := os.Getenv("ITSM_RELEASE_LIFECYCLE_DSN")
	if dsn == "" {
		t.Skip("ITSM_RELEASE_LIFECYCLE_DSN required for PostgreSQL integration")
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	require.Equal(t, "postgres", u.Scheme)
	require.True(t, strings.HasPrefix(u.Path, "/itsm_v106_") && !u.Query().Has("dbname"))
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	stamp := fmt.Sprint(time.Now().UnixNano())
	named := func(name string) string {
		q := u.Query()
		q.Set("application_name", name+stamp)
		u.RawQuery = q.Encode()
		return u.String()
	}
	a := enttest.Open(t, "postgres", named("cancel"))
	defer a.Close()
	for _, scenario := range []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K", "L_reject", "L_rollback", "L_complete", "CAS"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, stop := context.WithTimeout(context.Background(), 35*time.Second)
			b, err := ent.Open("postgres", named("engine"))
			require.NoError(t, err)
			defer b.Close()
			defer stop()
			log := zaptest.NewLogger(t).Sugar()
			code := scenario + stamp
			tenant, actor, reviewer, id := setupReleaseApprovalFixture(t, a, code)
			key := fmt.Sprintf("release:%d", id)
			svc := NewReleaseService(a, log)
			cancel := func() error {
				r, err := svc.UpdateReleaseStatus(ctx, id, tenant, "cancelled", actor, "admin")
				if err == nil && (r == nil || r.Status != "cancelled") {
					return errors.New("cancel did not return cancelled")
				}
				return err
			}
			trigger := &fakeWorkflowTrigger{}
			handler := NewWorkflowStartCommandHandler(b, trigger, nil, log)
			engine := NewCustomProcessEngine(b, log).(*CustomProcessEngine)
			c := context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenant)
			c = context.WithValue(c, bpmn.BPMNUserIDContextKey, reviewer)
			if scenario == "B" || scenario == "G" {
				if scenario == "G" {
					require.NoError(t, cancel())
				}
				cmd, err := createReleaseWorkflowCommand(ctx, a, tenant, id)
				require.NoError(t, err)
				if scenario == "B" {
					require.NoError(t, cancel())
					require.Equal(t, "cancelled", a.OperationalCommand.GetX(ctx, cmd.ID).Status)
				}
				for range 2 {
					require.NoError(t, handler.Handle(ctx, cmd))
				}
				require.Empty(t, trigger.reqs)
				require.Zero(t, a.ProcessInstance.Query().Where(processinstance.TenantID(tenant)).CountX(ctx))
				return
			}
			// Hold a production mutation after its SQL write, before the transaction commits.
			reached, resume := make(chan struct{}), make(chan struct{})
			pause := func(next ent.Mutator) ent.Mutator {
				return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
					v, err := next.Mutate(ctx, m)
					if err == nil {
						select {
						case <-reached:
						default:
							close(reached)
						}
						select {
						case <-resume:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					return v, err
				})
			}
			waitLock := func(waiter, holder string) {
				require.Eventually(t, func() bool {
					var blocked bool
					err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity w JOIN pg_stat_activity h ON h.pid=ANY(pg_blocking_pids(w.pid)) WHERE w.application_name=$1 AND h.application_name=$2 AND w.wait_event_type='Lock')`, waiter+stamp, holder+stamp).Scan(&blocked)
					return err == nil && blocked
				}, 8*time.Second, 20*time.Millisecond, "expected release transaction to wait")
				t.Logf("pg_blocking_pids: %s%s waits for %s%s", waiter, stamp, holder, stamp)
			}
			if scenario == "F" {
				stopper, err := ent.Open("postgres", named("cancel"))
				require.NoError(t, err)
				defer stopper.Close()
				stopper.ProcessInstance.Use(pause)
				svc = NewReleaseService(stopper, log)
				interleave := func(finish func()) {
					result := make(chan error, 1)
					go func() { result <- cancel() }()
					select {
					case <-reached:
					case err := <-result:
						t.Fatalf("cancel missed barrier: %v", err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
					finish()
					waitLock("engine", "cancel")
					close(resume)
					require.NoError(t, <-result)
				}
				raceReleaseWorker(t, c, b, engine, tenant, key, code, interleave)
				return
			}
			pi, tid := createBridgeProcessFixture(t, a, tenant, code, key, reviewer)
			inst := a.ProcessInstance.GetX(ctx, pi)
			task := a.ProcessTask.GetX(ctx, tid)
			check := func(i, j int, wantPI, wantTask string) {
				require.Equal(t, wantPI, a.ProcessInstance.GetX(ctx, i).Status)
				require.Equal(t, wantTask, a.ProcessTask.GetX(ctx, j).Status)
			}
			switch scenario {
			case "C", "D", "E", "CAS":
				var first func() error
				switch scenario {
				case "C":
					b.ProcessInstance.Use(pause)
					first = func() error { _, e := engine.StartProcess(c, inst.ProcessDefinitionKey, key, nil); return e }
				case "D":
					b.ProcessTask.Use(pause)
					first = func() error {
						return engine.CompleteTask(c, task.TaskID, map[string]any{"approvalAction": "approve", "approvalResult": "approved"})
					}
				case "E":
					b.ProcessInstance.Use(pause)
					first = func() error { return engine.TerminateProcess(c, inst.ProcessInstanceID, "manual") }
				case "CAS":
					b.Release.Use(pause)
					first = func() error {
						tx, e := b.Tx(ctx)
						if e != nil {
							return e
						}
						defer tx.Rollback()
						if e = tx.Release.UpdateOneID(id).SetTitle("concurrent edit").Exec(ctx); e != nil {
							return e
						}
						return tx.Commit()
					}
				}
				done, other := make(chan error, 1), make(chan error, 1)
				go func() { done <- first() }()
				select {
				case <-reached:
				case err := <-done:
					t.Fatalf("first operation missed barrier: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				go func() { other <- cancel() }()
				waitLock("cancel", "engine")
				close(resume)
				require.NoError(t, <-done)
				cancelErr := <-other
				if scenario == "CAS" {
					var conflict *common.BusinessError
					require.ErrorAs(t, cancelErr, &conflict)
					require.Equal(t, common.ConflictCode, conflict.Code)
					check(pi, tid, "running", task.Status)
					return
				}
				require.NoError(t, cancelErr)
				if scenario == "D" {
					check(pi, tid, "completed", "completed")
					return
				}
				if scenario == "C" {
					require.Equal(t, 2, a.ProcessInstance.Query().Where(processinstance.TenantID(tenant), processinstance.Status("terminated")).CountX(ctx))
				}
			case "H":
				require.NoError(t, cancel())
				prior := releaseApprovalSnapshot(t, a.Release.GetX(ctx, id), a.ProcessInstance.GetX(ctx, pi), a.ProcessTask.GetX(ctx, tid))
				require.NoError(t, cancel())
				require.Equal(t, prior, releaseApprovalSnapshot(t, a.Release.GetX(ctx, id), a.ProcessInstance.GetX(ctx, pi), a.ProcessTask.GetX(ctx, tid)))
			case "I":
				fail := errors.New("injected audit failure")
				b.ProcessAuditLog.Use(func(next ent.Mutator) ent.Mutator {
					return ent.MutateFunc(func(context.Context, ent.Mutation) (ent.Value, error) { return nil, fail })
				})
				cmd, err := createReleaseWorkflowCommand(ctx, a, tenant, id)
				require.NoError(t, err)
				_, err = NewReleaseService(b, log).UpdateReleaseStatus(ctx, id, tenant, "cancelled", actor, "admin")
				require.ErrorIs(t, err, fail)
				require.Equal(t, "draft", string(a.Release.GetX(ctx, id).Status))
				require.Equal(t, "pending", a.OperationalCommand.GetX(ctx, cmd.ID).Status)
				check(pi, tid, "running", task.Status)
				return
			case "J":
				r, err := svc.UpdateReleaseStatus(ctx, id, tenant+10000, "cancelled", actor, "admin")
				require.NoError(t, err)
				require.Nil(t, r)
				require.Equal(t, "draft", string(a.Release.GetX(ctx, id).Status))
				check(pi, tid, "running", task.Status)
				foreign, ft := createBridgeProcessFixture(t, a, tenant+10000, "foreign"+code, key, reviewer)
				before := releaseApprovalSnapshot(t, a.ProcessInstance.GetX(ctx, foreign), a.ProcessTask.GetX(ctx, ft))
				require.NoError(t, cancel())
				require.Equal(t, before, releaseApprovalSnapshot(t, a.ProcessInstance.GetX(ctx, foreign), a.ProcessTask.GetX(ctx, ft)))
			case "K":
				timer := a.ProcessTimer.Create().SetTenantID(tenant).SetTimerID(code).SetTimerType("boundary").SetProcessInstanceID(pi).SetProcessDefinitionKey(inst.ProcessDefinitionKey).SetTimerExpression("PT1H").SetExpressionType("duration").SetFireAt(time.Now().Add(time.Hour)).SetIdempotencyKey(code).SaveX(ctx)
				second, st := createBridgeProcessFixture(t, a, tenant, "extra"+code, key, reviewer)
				a.ProcessInstance.UpdateOneID(second).SetStatus("suspended").ExecX(ctx)
				extra := a.ProcessTask.Create().SetTaskID("parallel" + code).SetProcessInstanceID(second).SetProcessDefinitionKey(inst.ProcessDefinitionKey).SetTaskDefinitionKey("parallel").SetTaskName("parallel").SetTaskType("userTask").SetTenantID(tenant).SetStatus("assigned").SaveX(ctx)
				require.NoError(t, cancel())
				check(second, st, "terminated", "cancelled")
				check(second, extra.ID, "terminated", "cancelled")
				require.Equal(t, "cancelled", a.ProcessTimer.GetX(ctx, timer.ID).Status)
			case "L_reject", "L_rollback", "L_complete":
				action := "approve"
				if scenario == "L_reject" {
					action = "reject"
				}
				r, err := svc.ApplyReleaseApproval(ctx, id, tenant, reviewer, action, "review")
				require.NoError(t, err)
				dec := a.ProcessApprovalDecision.Query().Where(processapprovaldecision.TenantID(tenant)).OnlyX(ctx)
				if action == "reject" {
					require.Equal(t, "cancelled", r.Status)
					require.Equal(t, "rejected", dec.Decision)
					check(pi, tid, "completed", "completed")
					return
				}
				require.Equal(t, "scheduled", r.Status)
				require.Equal(t, "approved", dec.Decision)
				_, err = svc.UpdateReleaseStatus(ctx, id, tenant, string(dto.ReleaseStatusInProgress), actor, "admin")
				require.NoError(t, err)
				if scenario == "L_complete" {
					_, err = svc.UpdateReleaseStatus(ctx, id, tenant, "completed", actor, "admin")
					require.NoError(t, err)
				} else {
					second, st := createBridgeProcessFixture(t, a, tenant, "rollback"+code, key, reviewer)
					r, err = svc.RollbackRelease(ctx, id, tenant, actor, "admin", "rollback reason")
					require.NoError(t, err)
					require.Equal(t, "rolled_back", r.Status)
					check(second, st, "terminated", "cancelled")
				}
				check(pi, tid, "completed", "completed")
				require.Equal(t, releaseApprovalSnapshot(t, dec), releaseApprovalSnapshot(t, a.ProcessApprovalDecision.GetX(ctx, dec.ID)))
				return
			default:
				require.NoError(t, cancel())
			}
			require.Equal(t, "cancelled", string(a.Release.GetX(ctx, id).Status))
			check(pi, tid, "terminated", "cancelled")
			require.Zero(t, a.ProcessTask.Query().Where(processtask.TenantID(tenant), processtask.StatusNotIn("completed", "cancelled")).CountX(ctx))
		})
	}
}

type pausedReleaseHandler struct {
	durableTestHandler
	entered, resume chan struct{}
}

func (h *pausedReleaseHandler) Execute(ctx context.Context, task *ent.ProcessTask, vars map[string]any) (*dto.ServiceTaskResult, error) {
	close(h.entered)
	select {
	case <-h.resume:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return h.durableTestHandler.Execute(ctx, task, vars)
}

func raceReleaseWorker(t *testing.T, ctx context.Context, b *ent.Client, engine *CustomProcessEngine, tenant int, key, code string, interleave func(func())) {
	dep := b.ProcessDeployment.Create().SetDeploymentID("dep" + code).SetDeploymentName(code).SetTenantID(tenant).SaveX(ctx)
	b.ProcessDefinition.Create().SetKey(code).SetName(code).SetBpmnXML([]byte(durableServiceTaskBPMN)).SetDeploymentID(dep.ID).SetTenantID(tenant).SetIsActive(true).SetIsLatest(true).SaveX(ctx)
	h := &pausedReleaseHandler{entered: make(chan struct{}), resume: make(chan struct{})}
	engine.callbackRegistry.RegisterHandler(h)
	inst, err := engine.StartProcess(ctx, code, key, nil)
	require.NoError(t, err)
	cmd := b.OperationalCommand.Query().Where(operationalcommand.TenantID(tenant), operationalcommand.AggregateID(inst.ID)).OnlyX(ctx)
	// Ensure this fixture is the oldest due command on repeated runs.
	b.OperationalCommand.UpdateOne(cmd).SetAvailableAt(time.Unix(1, 0)).ExecX(ctx)
	registry := commandbus.NewRegistry()
	require.NoError(t, registry.Register(commandbus.CommandExecuteBPMNServiceTask, engine.HandleBPMNServiceTaskCommand))
	worker := commandbus.NewWorker(b, registry, zaptest.NewLogger(t).Sugar(), "v106")
	done := make(chan error, 1)
	go func() { _, err := worker.RunOnce(ctx); done <- err }()
	select {
	case <-h.entered:
	case err := <-done:
		t.Fatalf("missed handler: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cmd = b.OperationalCommand.GetX(ctx, cmd.ID)
	require.Equal(t, commandbus.StatusProcessing, cmd.Status)
	require.Positive(t, cmd.FencingToken)
	interleave(func() { close(h.resume) })
	require.ErrorIs(t, <-done, commandbus.ErrLeaseLost)
	require.Equal(t, "cancelled", b.OperationalCommand.GetX(ctx, cmd.ID).Status)
	current := b.ProcessInstance.GetX(ctx, inst.ID)
	require.Equal(t, "terminated", current.Status)
	require.NotContains(t, current.Variables, "serviceResult")
	require.Error(t, engine.HandleBPMNServiceTaskCommand(ctx, cmd))
	require.Equal(t, 1, h.calls)
}
