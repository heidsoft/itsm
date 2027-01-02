package bpmn

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"itsm-backend/common"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/processauditlog"
	"itsm-backend/internal/services"
	"itsm-backend/middleware"
)

func TestTaskReassignRoutes(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", "file:reassign_route?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { client.Close() })
	f := newReassignPoolFixture(t, client)
	other := newReassignPoolFixture(t, client)
	engine := service.NewCustomProcessEngine(client, zap.NewNop().Sugar())
	h := NewHandler(NewWorkflowHandler(engine, nil), nil, nil, nil, nil, nil, nil, nil)
	for _, prefix := range []string{"workflow", "bpmn"} {
		t.Run(prefix, func(t *testing.T) {
			task := f.newAssignedTask(t, client, prefix)
			logs := client.ProcessAuditLog.Query().Where(processauditlog.ProcessInstanceIDEQ(task.ProcessInstanceID))
			call := func(role string, target int, reason string) (int, int) {
				t.Helper()
				router := gin.New()
				router.Use(func(c *gin.Context) {
					c.Set("role", role)
					c.Set("tenant_id", f.tenantID)
					c.Set("user_id", f.actorID)
					c.Set("client", client)
					c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: f.tenantID})
				})
				h.RegisterRoutes(router.Group("/api/v1"))
				body := fmt.Sprintf(`{"newAssigneeId":%d,"reason":%q}`, target, reason)
				req := httptest.NewRequest(http.MethodPut, "/api/v1/"+prefix+"/tasks/"+task.TaskID+"/reassign", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				require.NotEqual(t, http.StatusNotFound, w.Code, w.Body.String())
				var reply struct {
					Code *int `json:"code"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
				require.NotNil(t, reply.Code)
				return w.Code, *reply.Code
			}
			unchanged := func() {
				t.Helper()
				got := client.ProcessTask.GetX(ctx, task.ID)
				require.Equal(t, task.Assignee, got.Assignee)
				require.Equal(t, task.Status, got.Status)
				require.Equal(t, task.TaskVariables, got.TaskVariables)
				require.Equal(t, task.AssignedTime, got.AssignedTime)
				require.Zero(t, logs.Clone().CountX(ctx))
			}
			status, code := call("no_task_permission", f.targetID, "休假交接")
			require.Equal(t, http.StatusForbidden, status)
			require.Equal(t, common.ForbiddenCode, code)
			unchanged()
			status, code = call("super_admin", f.targetID, "")
			require.Equal(t, http.StatusBadRequest, status)
			require.Equal(t, common.ParamErrorCode, code)
			unchanged()
			status, code = call("super_admin", other.targetID, "休假交接")
			require.NotEqual(t, http.StatusOK, status)
			require.NotZero(t, code)
			unchanged()
			status, code = call("super_admin", f.targetID, "休假交接")
			require.Equal(t, http.StatusOK, status)
			require.Zero(t, code)
			got := client.ProcessTask.GetX(ctx, task.ID)
			require.Equal(t, strconv.Itoa(f.targetID), got.Assignee)
			require.Equal(t, common.ProcessTaskStatusAssigned, got.Status)
			log := logs.Clone().OnlyX(ctx)
			require.Equal(t, "reassigned", log.Action)
			require.Equal(t, f.tenantID, log.TenantID)
			require.Equal(t, f.actorID, log.UserID)
			require.Equal(t, f.targetID, log.AssigneeID)
			require.Equal(t, "休假交接", log.Comment)
			require.Equal(t, task.Assignee, log.VariablesBefore["assignee"])
			require.Equal(t, got.Assignee, log.VariablesAfter["assignee"])
		})
	}
}
