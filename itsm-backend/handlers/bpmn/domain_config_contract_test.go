package bpmn

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/domainconfig"
	"itsm-backend/ent/enttest"
	"itsm-backend/internal/services"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// GET /api/v1/domain-configs/effective 契约回归：
//   - 作用域参数是 camelCase departmentId / teamId。历史实现读取 snake_case，
//     导致部门/团队作用域静默退化为租户级。
//   - 全链路未命中配置是合法空结果，必须返回 code=0 + 空 data，
//     而不是 500/5001。
//   - 租户上下文 fail-closed。

func newDomainConfigTestRouter(t *testing.T, client *ent.Client, tenantID int) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	logger := zaptest.NewLogger(t).Sugar()
	configSvc := service.NewConfigInheritanceService(client, logger)
	handler := NewProcessTriggerHandler(nil, nil, configSvc)

	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(func(c *gin.Context) {
		// 与生产 TenantMiddleware 一致：TenantIDOrUnauthorized 读取的是
		// middleware.TenantContext，而不是裸 tenant_id 整数。
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenantID})
		c.Set("tenant_id", tenantID)
		c.Set("user_id", 1)
		// 路由级 RequirePermission 需要 role + client 两个上下文键。
		// 本测试库未跑 seeder（角色表为空 = DBOnly unconfigured），
		// 判定回落到 middleware.RolePermissions["admin"]，即真实鉴权链路而非绕过。
		c.Set("role", "admin")
		c.Set("client", client)
		c.Next()
	})
	group := r.Group("/api/v1")
	handler.RegisterRoutes(group)
	return r
}

func seedDomainConfig(t *testing.T, client *ent.Client, tenantID, departmentID, teamID int, value map[string]interface{}, mode string) {
	t.Helper()
	err := client.DomainConfig.Create().
		SetConfigType("sla_rule").
		SetConfigKey("response_time").
		SetConfigValue(value).
		SetInheritMode(mode).
		SetTenantID(tenantID).
		SetDepartmentID(departmentID).
		SetTeamID(teamID).
		SetIsActive(true).
		Exec(context.Background())
	require.NoError(t, err)
}

// 组织必须真实存在才会进入继承链：以下 helper 建真实 Department / Team 行。
func seedDepartment(t *testing.T, client *ent.Client, tenantID int, name string) *ent.Department {
	t.Helper()
	dept, err := client.Department.Create().
		SetName(name).
		SetCode(name + "-code").
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return dept
}

func seedTeam(t *testing.T, client *ent.Client, tenantID int, name string) *ent.Team {
	t.Helper()
	teamRow, err := client.Team.Create().
		SetName(name).
		SetCode(name + "-code").
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return teamRow
}

// data 使用指针：响应在「未命中」时省略 data 字段（Response.Data 带 omitempty），
// 指针形态能同时表达 absent 与 null 两种空结果。
type effectiveEnvelope struct {
	Code    int                     `json:"code"`
	Message string                  `json:"message"`
	Data    *service.ResolvedConfig `json:"data"`
}

func getEffective(t *testing.T, r *gin.Engine, query string) (int, effectiveEnvelope) {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/domain-configs/effective?"+query, nil))

	var env effectiveEnvelope
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), w.Body.String())
	return w.Code, env
}

func postDomainConfig(t *testing.T, r *gin.Engine, body string) (int, map[string]interface{}) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/domain-configs", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var env map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), w.Body.String())
	return w.Code, env
}

func TestGetEffectiveDomainConfig_HonorsCamelCaseDepartmentScope(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_effective_dept?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	dept := seedDepartment(t, client, 1, "研发部")
	// 租户级基线 + 部门级覆盖：只有 departmentId 真正参与解析，
	// 结果才会命中 department 层。
	seedDomainConfig(t, client, 1, 0, 0, map[string]interface{}{"targetMinutes": float64(60)}, "override")
	seedDomainConfig(t, client, 1, dept.ID, 0, map[string]interface{}{"targetMinutes": float64(15)}, "override")

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, fmt.Sprintf("configType=sla_rule&configKey=response_time&departmentId=%d", dept.ID))

	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, 0, env.Code)
	require.NotNil(t, env.Data)
	assert.Equal(t, fmt.Sprintf("department:%d", dept.ID), env.Data.Source)
	assert.Equal(t, float64(15), env.Data.Value["targetMinutes"])
}

func TestGetEffectiveDomainConfig_HonorsCamelCaseTeamScope(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_effective_team?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	dept := seedDepartment(t, client, 1, "运维部")
	teamRow := seedTeam(t, client, 1, "平台组")
	seedDomainConfig(t, client, 1, 0, 0, map[string]interface{}{"targetMinutes": float64(60)}, "override")
	seedDomainConfig(t, client, 1, dept.ID, teamRow.ID, map[string]interface{}{"targetMinutes": float64(5)}, "override")

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, fmt.Sprintf("configType=sla_rule&configKey=response_time&departmentId=%d&teamId=%d", dept.ID, teamRow.ID))

	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, 0, env.Code)
	require.NotNil(t, env.Data)
	assert.Equal(t, fmt.Sprintf("team:%d", teamRow.ID), env.Data.Source)
	assert.Equal(t, float64(5), env.Data.Value["targetMinutes"])
}

func TestGetEffectiveDomainConfig_MissingConfigReturnsEmptySuccess(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_effective_empty?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, "configType=sla_rule&configKey=absent")

	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, 0, env.Code)
	assert.Nil(t, env.Data)
}

func TestGetEffectiveDomainConfig_RejectsNonNumericScope(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_effective_badscope?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, "configType=sla_rule&configKey=response_time&departmentId=abc")

	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, 1001, env.Code)
}

func TestGetEffectiveDomainConfig_CrossTenantScopeFailsClosed(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_effective_tenant?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	// 仅租户 2 存在该部门的配置；租户 1 传入同一个 departmentId 不得读到。
	deptB := seedDepartment(t, client, 2, "他租部门")
	seedDomainConfig(t, client, 2, deptB.ID, 0, map[string]interface{}{"targetMinutes": float64(15)}, "override")

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, fmt.Sprintf("configType=sla_rule&configKey=response_time&departmentId=%d", deptB.ID))

	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, 0, env.Code)
	assert.Nil(t, env.Data)
}

// 未显式指定 inheritMode 的新增配置必须能独立生效。历史默认 inherit 会让该
// 层级在解析时被整条跳过，用户看到「配置已保存」但有效配置始终未命中。
func TestSetDomainConfig_DefaultsToOverrideAndResolves(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_default_override?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	r := newDomainConfigTestRouter(t, client, 1)
	status, _ := postDomainConfig(t, r,
		`{"configType":"sla_rule","configKey":"response_time","configValue":{"targetMinutes":30}}`)
	require.Equal(t, http.StatusOK, status)

	code, env := getEffective(t, r, "configType=sla_rule&configKey=response_time")
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, env.Data)
	assert.Equal(t, dto.InheritModeOverride, env.Data.InheritMode)
	assert.Equal(t, float64(30), env.Data.Value["targetMinutes"])
}

func TestSetDomainConfig_RejectsUnknownInheritMode(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_invalid_mode?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := postDomainConfig(t, r,
		`{"configType":"sla_rule","configKey":"response_time","configValue":{"x":1},"inheritMode":"merge"}`)

	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, float64(1001), env["code"])
}

// extend 必须在嵌套对象上递归合并：子级只改一个字段不应抹掉父级的兄弟字段。
func TestGetEffectiveDomainConfig_ExtendDeepMergesNestedObjects(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_extend_nested?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	dept := seedDepartment(t, client, 1, "研发部")
	seedDomainConfig(t, client, 1, 0, 0,
		map[string]interface{}{"sla": map[string]interface{}{"firstResponse": float64(30), "resolution": float64(240)}},
		dto.InheritModeOverride)
	seedDomainConfig(t, client, 1, dept.ID, 0,
		map[string]interface{}{"sla": map[string]interface{}{"resolution": float64(60)}},
		dto.InheritModeExtend)

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, fmt.Sprintf("configType=sla_rule&configKey=response_time&departmentId=%d", dept.ID))

	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, env.Data)
	merged, ok := env.Data.Value["sla"].(map[string]interface{})
	require.True(t, ok, "nested sla object must survive the merge: %#v", env.Data.Value)
	assert.Equal(t, float64(30), merged["firstResponse"])
	assert.Equal(t, float64(60), merged["resolution"])
}

// 写入口必须校验组织归属：跨租户 / 不存在 / 已软删的部门与团队不得写入配置，
// 否则这些组织 id 会进入继承链被后续解析命中。
func TestSetDomainConfig_RejectsForeignOrMissingOrgScope(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_write_org_scope?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	deptA := seedDepartment(t, client, 1, "租户A部门")
	teamA := seedTeam(t, client, 1, "租户A团队")
	deptB := seedDepartment(t, client, 2, "租户B部门")
	teamB := seedTeam(t, client, 2, "租户B团队")
	deletedDept := seedDepartment(t, client, 1, "已删除部门")
	require.NoError(t, client.Department.UpdateOneID(deletedDept.ID).SetDeletedAt(time.Now()).Exec(context.Background()))

	r := newDomainConfigTestRouter(t, client, 1)

	cases := []struct {
		name    string
		body    string
		wantMsg string
	}{
		{
			name:    "跨租户部门",
			body:    fmt.Sprintf(`{"configType":"sla_rule","configKey":"k_cross_dept","configValue":{"x":1},"departmentId":%d}`, deptB.ID),
			wantMsg: "部门不存在或不属于当前租户",
		},
		{
			name:    "跨租户团队",
			body:    fmt.Sprintf(`{"configType":"sla_rule","configKey":"k_cross_team","configValue":{"x":1},"teamId":%d}`, teamB.ID),
			wantMsg: "团队不存在或不属于当前租户",
		},
		{
			name:    "不存在部门",
			body:    `{"configType":"sla_rule","configKey":"k_missing_dept","configValue":{"x":1},"departmentId":99999}`,
			wantMsg: "部门不存在或不属于当前租户",
		},
		{
			name:    "不存在团队",
			body:    `{"configType":"sla_rule","configKey":"k_missing_team","configValue":{"x":1},"teamId":99999}`,
			wantMsg: "团队不存在或不属于当前租户",
		},
		{
			name:    "已软删部门",
			body:    fmt.Sprintf(`{"configType":"sla_rule","configKey":"k_deleted_dept","configValue":{"x":1},"departmentId":%d}`, deletedDept.ID),
			wantMsg: "部门不存在或不属于当前租户",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, env := postDomainConfig(t, r, tc.body)
			assert.Equal(t, http.StatusBadRequest, status)
			assert.Equal(t, float64(4000), env["code"])
			assert.Contains(t, env["message"], tc.wantMsg)
		})
	}

	count, err := client.DomainConfig.Query().Count(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, count, "被拒绝的配置不得落库")

	// 正控制：本租户真实组织可以保存并解析到团队层级。
	status, env := postDomainConfig(t, r, fmt.Sprintf(
		`{"configType":"sla_rule","configKey":"response_time","configValue":{"targetMinutes":5},"departmentId":%d,"teamId":%d}`,
		deptA.ID, teamA.ID))
	require.Equal(t, http.StatusOK, status, "%v", env)

	code, resolved := getEffective(t, r, fmt.Sprintf(
		"configType=sla_rule&configKey=response_time&departmentId=%d&teamId=%d", deptA.ID, teamA.ID))
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, resolved.Data)
	assert.Equal(t, fmt.Sprintf("team:%d", teamA.ID), resolved.Data.Source)
}

// 历史脏配置（绕过写入口或跨租遗留）引用了跨租/不存在的组织时，
// 这些组织不得进入继承链，其配置也不得被解析命中。
func TestGetEffectiveDomainConfig_ExcludesForeignOrMissingOrgFromChain(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_chain_org_scope?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	deptB := seedDepartment(t, client, 2, "租户B部门")
	teamB := seedTeam(t, client, 2, "租户B团队")
	// 租户 1 的配置分别绑定租户 2 的部门、租户 2 的团队、不存在的部门。
	seedDomainConfig(t, client, 1, deptB.ID, 0, map[string]interface{}{"targetMinutes": float64(15)}, dto.InheritModeOverride)
	seedDomainConfig(t, client, 1, 0, teamB.ID, map[string]interface{}{"targetMinutes": float64(5)}, dto.InheritModeOverride)
	seedDomainConfig(t, client, 1, 99999, 0, map[string]interface{}{"targetMinutes": float64(7)}, dto.InheritModeOverride)

	r := newDomainConfigTestRouter(t, client, 1)
	for _, query := range []string{
		fmt.Sprintf("configType=sla_rule&configKey=response_time&departmentId=%d", deptB.ID),
		fmt.Sprintf("configType=sla_rule&configKey=response_time&teamId=%d", teamB.ID),
		"configType=sla_rule&configKey=response_time&departmentId=99999",
	} {
		status, env := getEffective(t, r, query)
		require.Equal(t, http.StatusOK, status)
		assert.Nil(t, env.Data, "跨租户/不存在组织不得参与继承: %s", query)
	}

	// 正控制：本租户真实组织配置仍可解析。
	deptA := seedDepartment(t, client, 1, "租户A部门")
	teamA := seedTeam(t, client, 1, "租户A团队")
	seedDomainConfig(t, client, 1, deptA.ID, teamA.ID, map[string]interface{}{"targetMinutes": float64(5)}, dto.InheritModeOverride)
	status, env := getEffective(t, r, fmt.Sprintf(
		"configType=sla_rule&configKey=response_time&departmentId=%d&teamId=%d", deptA.ID, teamA.ID))
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, env.Data)
	assert.Equal(t, fmt.Sprintf("team:%d", teamA.ID), env.Data.Source)
}

// 并发写者在本事务读取版本之后推进了版本：SetConfig 必须基于最新版本重试，
// 不能把旧快照的 version+1 写回（那会覆盖他人更新且版本不递增）。
func TestSetConfig_ConcurrentVersionAdvanceRetriesInsteadOfOverwriting(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_concurrent_version?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()

	_, err := client.DomainConfig.Create().
		SetConfigType("sla_rule").
		SetConfigKey("response_time").
		SetConfigValue(map[string]interface{}{"targetMinutes": float64(30)}).
		SetInheritMode(dto.InheritModeOverride).
		SetTenantID(1).
		SetDepartmentID(0).
		SetTeamID(0).
		SetIsActive(true).
		Save(ctx)
	require.NoError(t, err)

	var injected atomic.Bool
	client.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			val, err := next.Query(ctx, q)
			if _, ok := q.(*ent.DomainConfigQuery); ok && err == nil && injected.CompareAndSwap(false, true) {
				// 在本次读取返回后、写回前，另一个并发写者提交了版本 2。
				_, uerr := client.DomainConfig.Update().
					Where(domainconfig.TenantIDEQ(1), domainconfig.ConfigKeyEQ("response_time")).
					SetConfigValue(map[string]interface{}{"targetMinutes": float64(45)}).
					SetVersion(2).
					Save(ctx)
				if uerr != nil {
					t.Errorf("注入并发写失败: %v", uerr)
				}
			}
			return val, err
		})
	}))

	svc := service.NewConfigInheritanceService(client, zaptest.NewLogger(t).Sugar())
	err = svc.SetConfig(ctx, 1, 0, 0, "sla_rule", "response_time",
		map[string]interface{}{"targetMinutes": float64(60)}, dto.InheritModeOverride, "并发写")
	require.NoError(t, err)

	row, err := client.DomainConfig.Query().
		Where(domainconfig.TenantIDEQ(1), domainconfig.ConfigKeyEQ("response_time")).
		Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, 3, row.Version, "并发写后版本必须递增到 3，不能丢更新")
	assert.Equal(t, float64(60), row.ConfigValue["targetMinutes"])
}

// 两个并发请求同时走新增分支：唯一索引冲突后必须转为更新并成功，
// 而不是把约束错误当成 500 抛给调用方。
func TestSetConfig_ConcurrentCreateRetriesAsUpdate(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_concurrent_create?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()

	var injected atomic.Bool
	client.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			val, err := next.Query(ctx, q)
			if _, ok := q.(*ent.DomainConfigQuery); ok && injected.CompareAndSwap(false, true) {
				// 读取返回 NotFound 之后、Create 之前，另一个并发写者创建了同作用域配置。
				_, cerr := client.DomainConfig.Create().
					SetConfigType("sla_rule").
					SetConfigKey("response_time").
					SetConfigValue(map[string]interface{}{"targetMinutes": float64(45)}).
					SetInheritMode(dto.InheritModeOverride).
					SetTenantID(1).
					SetDepartmentID(0).
					SetTeamID(0).
					SetIsActive(true).
					Save(ctx)
				if cerr != nil {
					t.Errorf("注入并发创建失败: %v", cerr)
				}
			}
			return val, err
		})
	}))

	svc := service.NewConfigInheritanceService(client, zaptest.NewLogger(t).Sugar())
	err := svc.SetConfig(ctx, 1, 0, 0, "sla_rule", "response_time",
		map[string]interface{}{"targetMinutes": float64(60)}, dto.InheritModeOverride, "并发创建")
	require.NoError(t, err)

	row, err := client.DomainConfig.Query().
		Where(domainconfig.TenantIDEQ(1), domainconfig.ConfigKeyEQ("response_time")).
		Only(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, row.Version, "并发创建后本次保存必须作为更新落到版本 2")
	assert.Equal(t, float64(60), row.ConfigValue["targetMinutes"])
}
