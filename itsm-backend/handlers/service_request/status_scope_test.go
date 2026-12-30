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
	"itsm-backend/middleware"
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
		name                             string
		tenant, actor, processor         int
		role, current, next, catalogType string
		httpCode, code                   int
		expectProcessorAfterSuccess      bool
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
		{
			name: "vm cannot deliver without task", tenant: 1, actor: 12, processor: 12, role: "technician",
			catalogType: "vm", current: SRStatusProvisioning, next: SRStatusDelivered,
			httpCode: http.StatusConflict, code: common.ConflictCode,
		},
		{
			name: "unknown delivery mode", tenant: 1, actor: 12, processor: 12, role: "technician",
			catalogType: "unrecognized", current: SRStatusProvisioning, next: SRStatusDelivered,
			httpCode: http.StatusConflict, code: common.ConflictCode,
		},
		{
			name: "foreign manual catalog", tenant: 1, actor: 12, processor: 12, role: "technician",
			catalogType: "foreign", current: SRStatusProvisioning, next: SRStatusDelivered,
			httpCode: http.StatusConflict, code: common.ConflictCode,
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
		// 管理角色（已确认语义，docs/api-reference.md）：管理员可管理全租户申请，
		// 包括接管/推进他人已受理的申请；普通服务台不能抢单的差异正在于此。
		{
			name: "admin overrides request owned by another", tenant: 1, actor: 16, processor: 12, role: "admin",
			current: SRStatusProvisioning, next: SRStatusDelivered,
			httpCode: http.StatusOK, code: common.SuccessCode,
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
			kind, owner := tc.catalogType, 1
			if kind == "" {
				kind = "network"
			}
			if kind == "foreign" {
				kind, owner = "custom", 2
			}
			catalog := client.ServiceCatalog.Create().SetTenantID(owner).SetName(tc.name).
				SetServiceType(kind).SetDeliveryTime(1).SetApprovalLevel(1).SetPrice(0).SetUnit("次").SaveX(ctx)
			create := client.ServiceRequest.Create().SetTenantID(1).SetCatalogID(catalog.ID).SetRequesterID(11).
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
			t.Logf("before=%s/v%d after=%s/v%d", req.Status, req.Version, after.Status, after.Version)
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

// ---------------------------------------------------------------------------
// 服务台待受理队列的读面可见性（V17 §4 P0-B）
//
// 缺陷形态：service_request 的 catalog_id 指向 service_catalogs 表，目录项才有
// service_type；而「服务类型 / 服务项 / 申请时间 / 未受理」是服务台队列的必需过滤维度。
//
// 修复前：列表读面硬编码 OwnedOrAssigned（仅本人创建或本人处理的单据），
// 而受理动作本身会写入 processor_id —— 于是「尚未受理」的申请既不属于申请人、
// 也不属于任何受理人，服务台运维在列表里看不到任何可受理的对象
// （写路径能受理但列表无入口 = 一线坐席全程无单可接，与 2026-12-08 工单域同形态）。
//
// 修复后：持有 service_request:provision 的角色可见本租户内无人受理的申请
// （DataScopeOwnedOrAssignedOrUnclaimed），并支持按服务类型/服务项/申请时间/
// 未受理过滤。越权边界不变：普通用户看不到别人的未受理单据。
// ---------------------------------------------------------------------------

// srQueueAuth 认证中间件：注入 client 与多角色（AuthorizeResource 需要）。
func srQueueAuth(tid, uid int, role string, roles []string, client *ent.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tid})
		c.Set("tenant_id", tid)
		c.Set("user_id", uid)
		c.Set("role", role)
		c.Set("roles", roles)
		c.Set("client", client)
		c.Next()
	}
}

// srQueueItems 取出响应里的列表项。
func srQueueItems(t *testing.T, resp *common.Response) []map[string]interface{} {
	t.Helper()
	data, ok := resp.Data.(map[string]interface{})
	require.True(t, ok, "响应 data 不是对象: %#v", resp.Data)
	items, ok := data["items"].([]interface{})
	require.True(t, ok, "响应 data.items 不是数组: %#v", data)
	out := make([]map[string]interface{}, 0, len(items))
	for _, it := range items {
		m, ok := it.(map[string]interface{})
		require.True(t, ok)
		out = append(out, m)
	}
	return out
}

func srQueueIDs(items []map[string]interface{}) []int {
	ids := make([]int, 0, len(items))
	for _, it := range items {
		if v, ok := it["id"].(float64); ok {
			ids = append(ids, int(v))
		}
	}
	return ids
}

// checkQueueVisibility 覆盖服务台待受理队列的读面可见性与过滤维度。
func checkQueueVisibility(t *testing.T, client *ent.Client) {
	ctx := context.Background()
	h := NewHandler(newTestService(NewEntRepository(client), service_catalog.NewEntRepository(client), cmdb.NewEntRepository(client), client, zaptest.NewLogger(t).Sugar(), nil))

	// 目录项：两个服务类型，供「按服务类型过滤」用。
	catVPN := client.ServiceCatalog.Create().SetTenantID(1).SetName("VPN开通").
		SetStatus("enabled").SetServiceType("network").
		SetDeliveryTime(1).SetApprovalLevel(1).SetRequiresApproval(true).SetPrice(0).SetUnit("次").SaveX(ctx)
	catVM := client.ServiceCatalog.Create().SetTenantID(1).SetName("虚拟机申请").
		SetStatus("enabled").SetServiceType("vm").
		SetDeliveryTime(1).SetApprovalLevel(1).SetRequiresApproval(true).SetPrice(0).SetUnit("次").SaveX(ctx)

	mk := func(catalogID int, requester int, processor int, status string, createdAt time.Time) int {
		c := client.ServiceRequest.Create().SetTenantID(1).SetCatalogID(catalogID).
			SetRequesterID(requester).SetStatus(status).SetComplianceAck(true).
			SetDataClassification("internal").SetExpireAt(time.Now().Add(time.Hour)).
			SetTitle("队列用例").SetCreatedAt(createdAt).SetUpdatedAt(createdAt)
		if processor != 0 {
			c.SetProcessorID(processor)
		}
		return c.SaveX(ctx).ID
	}

	now := time.Now()
	// 场景数据（全部租户 1）：
	//   A 未受理（network 目录，10 天前申请）
	//   B 未受理（vm 目录，现在申请）
	//   C 已由 12 号受理（vm 目录）
	//   D 异租户未受理（租户 2，绝不可见）
	idA := mk(catVPN.ID, 11, 0, SRStatusSecurityApproved, now.Add(-10*24*time.Hour))
	idB := mk(catVM.ID, 11, 0, SRStatusSecurityApproved, now)
	idC := mk(catVM.ID, 11, 12, SRStatusProvisioning, now)
	other := client.ServiceRequest.Create().SetTenantID(2).SetCatalogID(catVM.ID).
		SetRequesterID(11).SetStatus(SRStatusSecurityApproved).SetComplianceAck(true).
		SetDataClassification("internal").SetExpireAt(now.Add(time.Hour)).
		SetTitle("异租户").SaveX(ctx)

	// 权限判定需要真实角色行存在与否都能工作：DBOnly 模式下未配置角色时
	// 兜底用编译期默认权限（agent/technician/it_admin/admin/sysadmin 持有
	// service_request:provision）。
	cases := []struct {
		name      string
		role      string
		roles     []string
		query     string
		expectIDs []int
		expectNot []int
	}{
		{
			name: "agent sees unclaimed requests in own tenant", role: "agent",
			roles:     []string{"agent"},
			query:     "/api/v1/service-requests?unclaimed=true",
			expectIDs: []int{idA, idB},
			expectNot: []int{idC, other.ID},
		},
		{
			// 默认列表**不放宽**：口径必须与统计/搜索严格一致
			// （ticket 域 2026-10-20 生产实测：坐席默认列表被塞进未分配单后，
			// 与 GetStats 读数对不上，坐席找不到卡片指向的那批单子）。
			name: "agent default list is not widened to unclaimed", role: "agent",
			roles:     []string{"agent"},
			query:     "/api/v1/service-requests",
			expectIDs: []int{},
			expectNot: []int{idA, idB, idC, other.ID},
		},
		{
			name: "end_user cannot see others unclaimed requests", role: "end_user",
			roles:     []string{"end_user"},
			query:     "/api/v1/service-requests?unclaimed=true",
			expectIDs: []int{},
			expectNot: []int{idA, idB, idC, other.ID},
		},
		{
			name: "technician with extra role sees unclaimed", role: "end_user",
			roles:     []string{"end_user", "technician"},
			query:     "/api/v1/service-requests?unclaimed=true",
			expectIDs: []int{idA, idB},
			expectNot: []int{other.ID},
		},
		{
			// 管理角色可见全租户，unclaimed 过滤在这里才有独立作用：
			// 不加过滤时 admin 会看到**全部**单据（含已受理的）。
			name: "admin unclaimed filter narrows to unassigned only", role: "admin",
			roles:     []string{"admin"},
			query:     "/api/v1/service-requests?unclaimed=true",
			expectIDs: []int{idA, idB},
			expectNot: []int{idC, other.ID},
		},
		{
			name: "admin default list sees assigned requests too", role: "admin",
			roles:     []string{"admin"},
			query:     "/api/v1/service-requests",
			expectIDs: []int{idA, idB, idC},
			expectNot: []int{other.ID},
		},
		{
			name: "filter by service type", role: "agent", roles: []string{"agent"},
			query:     "/api/v1/service-requests?unclaimed=true&serviceType=vm",
			expectIDs: []int{idB},
			expectNot: []int{idA, idC},
		},
		{
			name: "filter by catalog id", role: "agent", roles: []string{"agent"},
			query:     fmt.Sprintf("/api/v1/service-requests?unclaimed=true&catalogId=%d", catVPN.ID),
			expectIDs: []int{idA},
			expectNot: []int{idB},
		},
		{
			name: "filter by created time window excludes old", role: "agent", roles: []string{"agent"},
			query:     "/api/v1/service-requests?unclaimed=true&createdFrom=" + now.Add(-24*time.Hour).Format(time.RFC3339),
			expectIDs: []int{idB},
			expectNot: []int{idA},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.Use(srQueueAuth(1, 13, tc.role, tc.roles, client))
			r.GET("/api/v1/service-requests", h.List)
			status, resp := srDoHTTPReq(t, r, http.MethodGet, tc.query, nil)
			require.Equal(t, http.StatusOK, status, srStr(resp))
			ids := srQueueIDs(srQueueItems(t, resp))
			for _, want := range tc.expectIDs {
				assert.Contains(t, ids, want, "应可见 %d，实际 %v", want, ids)
			}
			for _, notWant := range tc.expectNot {
				assert.NotContains(t, ids, notWant, "不应可见 %d，实际 %v", notWant, ids)
			}
		})
	}
}

func TestQueueVisibility(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:"+filepath.Join(t.TempDir(), "queue.db")+"?_fk=1")
	defer client.Close()
	checkQueueVisibility(t, client)
}

func TestPostgresQueueVisibility(t *testing.T) {
	client := openIdemPG(t)
	defer client.Close()
	checkQueueVisibility(t, client)
}
