package service

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "github.com/lib/pq"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processtask"
	"itsm-backend/service/bpmn"
)

func TestGetDefaultAssignee_FromVariables(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	engine := &CustomProcessEngine{
		client:     client,
		logger:     logger,
		exprEngine: NewExpressionEngine(),
	}

	tests := []struct {
		name      string
		variables map[string]interface{}
		want      string
	}{
		{
			name:      "string assignee",
			variables: map[string]interface{}{"assignee": "42"},
			want:      "42",
		},
		{
			name:      "int assignee",
			variables: map[string]interface{}{"assignee": 7},
			want:      "7",
		},
		{
			name:      "float64 assignee",
			variables: map[string]interface{}{"assignee": float64(3)},
			want:      "3",
		},
		{
			name:      "empty string ignored",
			variables: map[string]interface{}{"assignee": ""},
			want:      "",
		},
		{
			name:      "zero string ignored",
			variables: map[string]interface{}{"assignee": "0"},
			want:      "",
		},
		{
			name:      "zero int ignored",
			variables: map[string]interface{}{"assignee": 0},
			want:      "",
		},
		{
			name:      "no assignee key",
			variables: map[string]interface{}{"other": "value"},
			want:      "",
		},
		{
			name:      "nil variables",
			variables: nil,
			want:      "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instance := (&processInstanceStub{variables: tt.variables}).toEnt()
			task := &BPMNUserTask{Name: "审批任务"}

			got := engine.getDefaultAssignee(context.Background(), client, instance, task)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGetDefaultAssignee_NoChineseKeywordFallback(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	engine := &CustomProcessEngine{
		client:     client,
		logger:     logger,
		exprEngine: NewExpressionEngine(),
	}

	instance := (&processInstanceStub{variables: nil, tenantID: 1}).toEnt()

	task := &BPMNUserTask{Name: "审批任务"}
	got := engine.getDefaultAssignee(context.Background(), client, instance, task)
	require.Empty(t, got, "中文关键词兜底已移除，应返回空字符串")

	task2 := &BPMNUserTask{Name: "处理工单"}
	got2 := engine.getDefaultAssignee(context.Background(), client, instance, task2)
	require.Empty(t, got2, "中文关键词兜底已移除，应返回空字符串")
}

type processInstanceStub struct {
	variables map[string]interface{}
	tenantID  int
}

func (s *processInstanceStub) toEnt() *ent.ProcessInstance {
	inst := &ent.ProcessInstance{
		TenantID: s.tenantID,
	}
	if s.variables != nil {
		inst.Variables = s.variables
	}
	return inst
}

// QA-0388: CompleteTask 在事务内创建下一节点待办时，分配规则必须走同一个
// txc。旧实现用 e.client 再借一条连接；池容量=1 时事务内读会被自己占住的连接
// 饿死，表现为「审批通过卡死、工单与实例状态同时停在半路」。压池后能在
// 3s 内完成并落到规则指定的处理人，才证明没有二次借连接。
func TestQa0388CompleteTaskUsesTxClientForAssignmentRule(t *testing.T) {
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1",
		strings.ReplaceAll(t.Name(), "/", "-"))
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, db)))
	t.Cleanup(func() { _ = client.Close() })

	seedCtx := context.Background()
	require.NoError(t, client.Schema.Create(seedCtx))
	ctx, tenantID := bizTenantCtx(t, client, "qa0388-tx-scope")

	_, err = client.TicketAssignmentRule.Create().
		SetName("QA-0388 第二步规则").
		SetPriority(10).
		SetConditions([]map[string]interface{}{
			{"field": "task_name", "operator": "equals", "value": "第二步"},
		}).
		SetActions(map[string]interface{}{"assignee_id": float64(200)}).
		SetIsActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	bizDeploy(t, ctx, client, tenantID, "qa0388_tx_scope", bizBPMNMultiTaskChain)
	logger := zaptest.NewLogger(t).Sugar()
	engine := NewCustomProcessEngine(client, logger).(*CustomProcessEngine)

	instance, err := engine.StartProcess(ctx, "qa0388_tx_scope", "ticket:qa0388-tx-scope", nil)
	require.NoError(t, err)
	task := bizFindTask(t, ctx, client, instance.ID, "step1")

	// 种子和启动完成后再压池：种子阶段本身需要多条连接，先压池会挂死夹具。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	completeCtx, cancel := context.WithTimeout(bpmn.WithBPMNSystemAdvance(ctx), 3*time.Second)
	defer cancel()
	require.NoError(t, engine.CompleteTask(completeCtx, task.TaskID, nil),
		"CompleteTask 不得在事务内通过根客户端二次借连接查分配规则")

	next, err := client.ProcessTask.Query().
		Where(
			processtask.ProcessInstanceID(instance.ID),
			processtask.TaskDefinitionKey("step2"),
		).
		Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "200", next.Assignee, "下一节点必须按分配规则落到指定处理人")
}

// QA-0388 真实 PostgreSQL 版本：用 17.x 隔离库 + 单连接池验证同一事务不变量。
// 无 DSN 时明确 SKIP，不用 SQLite 冒充 PG 证据。
func TestQa0388PostgresCompleteTaskUsesTxClientForAssignmentRule(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ITSM_BPMN_ASSIGNEE_DSN"))
	if dsn == "" {
		t.Skip("ITSM_BPMN_ASSIGNEE_DSN not set; skipping real PostgreSQL transaction-scope test")
	}

	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	// 专用隔离库，重跑前清空，避免上一轮残留影响唯一键。
	_, err = db.Exec("DROP SCHEMA public CASCADE; CREATE SCHEMA public;")
	require.NoError(t, err)

	client := ent.NewClient(ent.Driver(entsql.OpenDB("postgres", db)))
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(context.Background()))

	ctx, tenantID := bizTenantCtx(t, client, "qa0388-pg")
	_, err = client.TicketAssignmentRule.Create().
		SetName("QA-0388 PG 第二步规则").
		SetPriority(10).
		SetConditions([]map[string]interface{}{
			{"field": "task_name", "operator": "equals", "value": "第二步"},
		}).
		SetActions(map[string]interface{}{"assignee_id": float64(200)}).
		SetIsActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)

	bizDeploy(t, ctx, client, tenantID, "qa0388_tx_scope_pg", bizBPMNMultiTaskChain)
	engine := NewCustomProcessEngine(client, zaptest.NewLogger(t).Sugar()).(*CustomProcessEngine)
	instance, err := engine.StartProcess(ctx, "qa0388_tx_scope_pg", "ticket:qa0388-tx-scope-pg", nil)
	require.NoError(t, err)
	task := bizFindTask(t, ctx, client, instance.ID, "step1")

	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	completeCtx, cancel := context.WithTimeout(bpmn.WithBPMNSystemAdvance(ctx), 10*time.Second)
	defer cancel()
	require.NoError(t, engine.CompleteTask(completeCtx, task.TaskID, nil))

	next, err := client.ProcessTask.Query().
		Where(
			processtask.ProcessInstanceID(instance.ID),
			processtask.TaskDefinitionKey("step2"),
		).
		Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "200", next.Assignee)
}
