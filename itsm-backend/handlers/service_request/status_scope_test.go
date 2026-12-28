package service_request

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/handlers/cmdb"
	"itsm-backend/handlers/service_catalog"
)

func TestStatusRowScope(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:"+filepath.Join(t.TempDir(), "scope.db")+"?_fk=1")
	defer client.Close()
	checkStatusRowScope(t, client)
}

func TestPostgresStatusRowScope(t *testing.T) {
	client := openIdemPG(t)
	defer client.Close()
	checkStatusRowScope(t, client)
}

// checkStatusRowScope 覆盖服务请求状态写路径的行级授权。
//
// V16 语义修正（与 canOperateServiceRequest 对齐）：写面按「可操作资格」判定，
// 不复用读面可见性 canReadServiceRequest。服务台运维（agent / technician）
// 的职责就是处理**所有**待履约申请：他既不是申请人也不是审批人。若写面复用
// 读面口径，合法受理会被 404 掉（#467 引入的真实退化）。
//
// 保留并强化的安全属性：
//   - 跨租户仍 404（租户谓词在仓储层强制）；
//   - 非运维角色（end_user / manager）仍 403 且零写入；
//   - 已被他人受理的申请不许抢单 → 403 且零写入（V16 新增的归属边界）；
//   - 任何拒绝路径的状态、经办人、版本、审批版本全部不变（无副作用）。
func checkStatusRowScope(t *testing.T, client *ent.Client) {
	ctx := context.Background()
	h := NewHandler(newTestService(NewEntRepository(client), service_catalog.NewEntRepository(client), cmdb.NewEntRepository(client), client, zaptest.NewLogger(t).Sugar(), nil))
	// Observe every Ent mutation, including follow-up writes outside the request table.
	var writes []string
	client.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			writes = append(writes, m.Type())
			return next.Mutate(ctx, m)
		})
	})
	for _, tc := range []struct {
		name                        string
		tenant, actor, processor    int
		role, current, next         string
		httpCode, code              int
		expectProcessorAfterSuccess bool
	}{
		// 合法受理：未归属的申请，服务台运维可以受理（受理即建立归属）。
		{
			name: "agent accepts unassigned request", tenant: 1, actor: 13, processor: 0, role: "agent",
			current: SRStatusSecurityApproved, next: SRStatusProvisioning,
			httpCode: http.StatusOK, code: common.SuccessCode, expectProcessorAfterSuccess: true,
		},
		// 合法交付：经办人本人交付自己的申请。
		{
			name: "processor delivers own request", tenant: 1, actor: 12, processor: 12, role: "technician",
			current: SRStatusProvisioning, next: SRStatusDelivered,
			httpCode: http.StatusOK, code: common.SuccessCode, expectProcessorAfterSuccess: true,
		},
		// 管理角色可推进未归属申请。
		{
			name: "admin accepts unassigned request", tenant: 1, actor: 16, processor: 0, role: "admin",
			current: SRStatusSecurityApproved, next: SRStatusProvisioning,
			httpCode: http.StatusOK, code: common.SuccessCode, expectProcessorAfterSuccess: true,
		},
		// 归属边界：已被他人受理的申请，不许抢单 → 403 且零写入。
		{
			name: "agent cannot steal request owned by another", tenant: 1, actor: 13, processor: 12, role: "agent",
			current: SRStatusProvisioning, next: SRStatusDelivered,
			httpCode: http.StatusForbidden, code: common.ForbiddenCode,
		},
		// 状态机优先级：security_approved → delivered 是非法迁移，
		// 状态机在归属判定之前拒绝（409），不得跳过状态机硬推进。
		{
			name: "illegal transition is rejected before ownership check", tenant: 1, actor: 13, processor: 12, role: "agent",
			current: SRStatusSecurityApproved, next: SRStatusDelivered,
			httpCode: http.StatusConflict, code: common.ConflictCode,
		},
		// 非运维角色一律不可推进履约状态 → 403 且零写入。
		{
			name: "end_user cannot provision", tenant: 1, actor: 11, processor: 12, role: "end_user",
			current: SRStatusSecurityApproved, next: SRStatusProvisioning,
			httpCode: http.StatusForbidden, code: common.ForbiddenCode,
		},
		{
			name: "manager cannot provision", tenant: 1, actor: 15, processor: 12, role: "manager",
			current: SRStatusSecurityApproved, next: SRStatusProvisioning,
			httpCode: http.StatusForbidden, code: common.ForbiddenCode,
		},
		// 跨租户一律 404（租户谓词在仓储层强制），即使角色是管理员。
		{
			name: "cross tenant admin is 404", tenant: 2, actor: 12, processor: 12, role: "admin",
			current: SRStatusSecurityApproved, next: SRStatusProvisioning,
			httpCode: http.StatusNotFound, code: common.NotFoundCode,
		},
		// 取消仍限申请人本人或管理员：他人取消 → 403 且零写入。
		{
			name: "agent cannot cancel request of another", tenant: 1, actor: 13, processor: 12, role: "agent",
			current: SRStatusSecurityApproved, next: SRStatusCancelled,
			httpCode: http.StatusForbidden, code: common.ForbiddenCode,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			create := client.ServiceRequest.Create().SetTenantID(1).SetCatalogID(1).SetRequesterID(11).
				SetStatus(tc.current).SetComplianceAck(true).SetDataClassification("internal").
				SetExpireAt(time.Now().Add(time.Hour)).SetTitle("VPN")
			if tc.processor != 0 {
				create.SetProcessorID(tc.processor)
			}
			req := create.SaveX(ctx)
			approval := client.ServiceRequestApproval.Create().SetTenantID(1).SetServiceRequestID(req.ID).
				SetLevel(1).SetApproverID(15).SetStatus("approved").SaveX(ctx)
			path := fmt.Sprintf("/api/v1/service-requests/%d/status", req.ID)
			writes = nil
			r := gin.New()
			r.Use(_srAuthRole(tc.tenant, tc.actor, tc.role, "IT"))
			r.PUT("/api/v1/service-requests/:id/status", h.UpdateStatus)
			status, resp := srDoHTTPReq(t, r, http.MethodPut, path, map[string]string{"status": tc.next})
			t.Logf("tenant=%d actor=%d role=%s PUT %s target=%s HTTP=%d code=%d writes=%v", tc.tenant, tc.actor, tc.role, path, tc.next, status, resp.Code, writes)
			assert.Equal(t, tc.httpCode, status)
			assert.EqualValues(t, tc.code, resp.Code)
			after := client.ServiceRequest.GetX(ctx, req.ID)
			if tc.httpCode != http.StatusOK {
				// 拒绝路径必须零副作用：状态、经办人、版本、审批版本全部不变。
				assert.Empty(t, writes)
				assert.Equal(t, req.Status, after.Status)
				assert.Equal(t, req.Version, after.Version)
				assert.Equal(t, req.ProcessorID, after.ProcessorID)
				assert.Equal(t, approval.Version, client.ServiceRequestApproval.GetX(ctx, approval.ID).Version)
				// 拒绝响应不得泄漏申请标题。
				assert.NotContains(t, srStr(resp), "VPN")
			} else {
				require.Equal(t, tc.next, after.Status)
				require.Equal(t, req.Version+1, after.Version)
				if tc.expectProcessorAfterSuccess {
					// 受理/交付成功的运维即为该申请的经办人。
					require.Equal(t, tc.actor, after.ProcessorID)
				}
				require.Equal(t, tc.next, resp.Data.(map[string]interface{})["status"])
			}
		})
	}
}
