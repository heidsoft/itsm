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

// ==================== QA-0386-A 字段级来源解释 ====================

func seedDomainConfigRow(
	t *testing.T,
	client *ent.Client,
	tenantID, departmentID, teamID int,
	configType, configKey string,
	value map[string]interface{},
	mode string,
	active bool,
) *ent.DomainConfig {
	t.Helper()
	row, err := client.DomainConfig.Create().
		SetConfigType(configType).
		SetConfigKey(configKey).
		SetConfigValue(value).
		SetInheritMode(mode).
		SetTenantID(tenantID).
		SetDepartmentID(departmentID).
		SetTeamID(teamID).
		SetIsActive(active).
		Save(context.Background())
	require.NoError(t, err)
	return row
}

func requireFieldSource(t *testing.T, sources map[string]dto.ConfigFieldSource, path string) dto.ConfigFieldSource {
	t.Helper()
	src, ok := sources[path]
	require.True(t, ok, "missing field source for %q in %#v", path, sources)
	return src
}

// 字段级来源必须能解释 global → tenant → department → team 每层提供的字段：
// 值、作用域类型、配置 ID、配置版本、是否继承、是否覆盖、继承路径。
func TestGetEffectiveDomainConfig_FieldSourcesExplainFullChain(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_fields_chain?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	dept := seedDepartment(t, client, 1, "研发部")
	teamRow := seedTeam(t, client, 1, "平台组")

	globalRow := seedDomainConfigRow(t, client, 0, 0, 0, "sla_rule", "response_time",
		map[string]interface{}{
			"approval_required": false,
			"shared":            "global",
			"nested":            map[string]interface{}{"a": float64(1), "b": float64(2)},
		}, dto.InheritModeOverride, true)
	tenantRow := seedDomainConfigRow(t, client, 1, 0, 0, "sla_rule", "response_time",
		map[string]interface{}{"shared": "tenant", "tenantOnly": true}, dto.InheritModeExtend, true)
	deptRow := seedDomainConfigRow(t, client, 1, dept.ID, 0, "sla_rule", "response_time",
		map[string]interface{}{"approval_required": true, "nested": map[string]interface{}{"a": float64(10)}}, dto.InheritModeExtend, true)
	teamConfigRow := seedDomainConfigRow(t, client, 1, dept.ID, teamRow.ID, "sla_rule", "response_time",
		map[string]interface{}{"teamOnly": "team"}, dto.InheritModeExtend, true)

	r := newDomainConfigTestRouter(t, client, 1)

	// 1) 租户级查询：global 字段 inherited=true，tenant 字段 inherited=false。
	status, env := getEffective(t, r, "configType=sla_rule&configKey=response_time")
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, env.Data)
	require.NotNil(t, env.Data.FieldSources)

	shared := requireFieldSource(t, env.Data.FieldSources, "shared")
	assert.Equal(t, "tenant", shared.Value)
	assert.Equal(t, "tenant", shared.SourceScope)
	assert.Equal(t, tenantRow.ID, shared.SourceConfigID)
	assert.Equal(t, tenantRow.Version, shared.SourceVersion)
	assert.False(t, shared.Inherited)
	assert.True(t, shared.Overridden)
	assert.Equal(t, []string{"global", "tenant"}, shared.InheritancePath)

	nestedB := requireFieldSource(t, env.Data.FieldSources, "nested.b")
	assert.Equal(t, float64(2), nestedB.Value)
	assert.Equal(t, "global", nestedB.SourceScope)
	assert.Equal(t, globalRow.ID, nestedB.SourceConfigID)
	assert.Equal(t, globalRow.Version, nestedB.SourceVersion)
	assert.True(t, nestedB.Inherited)
	assert.False(t, nestedB.Overridden)
	assert.Equal(t, []string{"global"}, nestedB.InheritancePath)

	// 2) 部门级查询：部门字段 inherited=false，继承路径包含部门标签。
	status, env = getEffective(t, r, fmt.Sprintf(
		"configType=sla_rule&configKey=response_time&departmentId=%d", dept.ID))
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, env.Data)

	approval := requireFieldSource(t, env.Data.FieldSources, "approval_required")
	assert.Equal(t, true, approval.Value)
	assert.Equal(t, "department", approval.SourceScope)
	assert.Equal(t, deptRow.ID, approval.SourceConfigID)
	assert.Equal(t, deptRow.Version, approval.SourceVersion)
	assert.False(t, approval.Inherited)
	assert.True(t, approval.Overridden)
	assert.Equal(t, []string{"global", "tenant", fmt.Sprintf("department:%d", dept.ID)}, approval.InheritancePath)

	nestedA := requireFieldSource(t, env.Data.FieldSources, "nested.a")
	assert.Equal(t, float64(10), nestedA.Value)
	assert.Equal(t, "department", nestedA.SourceScope)
	assert.Equal(t, deptRow.ID, nestedA.SourceConfigID)
	assert.False(t, nestedA.Inherited)
	assert.True(t, nestedA.Overridden)

	// 部门未覆盖的字段仍归属各自父级来源。
	assert.Equal(t, "global", requireFieldSource(t, env.Data.FieldSources, "nested.b").SourceScope)
	assert.Equal(t, "tenant", requireFieldSource(t, env.Data.FieldSources, "tenantOnly").SourceScope)

	// 3) 团队级查询：团队字段 inherited=false，部门字段变为 inherited=true。
	status, env = getEffective(t, r, fmt.Sprintf(
		"configType=sla_rule&configKey=response_time&departmentId=%d&teamId=%d", dept.ID, teamRow.ID))
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, env.Data)

	teamOnly := requireFieldSource(t, env.Data.FieldSources, "teamOnly")
	assert.Equal(t, "team", teamOnly.Value)
	assert.Equal(t, "team", teamOnly.SourceScope)
	assert.Equal(t, teamConfigRow.ID, teamOnly.SourceConfigID)
	assert.Equal(t, teamConfigRow.Version, teamOnly.SourceVersion)
	assert.False(t, teamOnly.Inherited)
	assert.False(t, teamOnly.Overridden)
	assert.Equal(t, []string{"global", "tenant", fmt.Sprintf("department:%d", dept.ID), fmt.Sprintf("team:%d", teamRow.ID)}, teamOnly.InheritancePath)

	approval = requireFieldSource(t, env.Data.FieldSources, "approval_required")
	assert.Equal(t, "department", approval.SourceScope)
	assert.True(t, approval.Inherited, "团队查询时部门提供的字段属于继承")
	assert.True(t, approval.Overridden)
}

// override 是整段替换：被替换掉的父级字段不得残留在最终值或 fieldSources 中。
func TestGetEffectiveDomainConfig_FieldSourcesOverrideReplacesWholeObject(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_fields_override?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	dept := seedDepartment(t, client, 1, "研发部")
	globalRow := seedDomainConfigRow(t, client, 0, 0, 0, "sla_rule", "response_time",
		map[string]interface{}{"a": float64(1), "b": float64(2)}, dto.InheritModeOverride, true)
	deptRow := seedDomainConfigRow(t, client, 1, dept.ID, 0, "sla_rule", "response_time",
		map[string]interface{}{"a": float64(3), "c": float64(4)}, dto.InheritModeOverride, true)

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, fmt.Sprintf(
		"configType=sla_rule&configKey=response_time&departmentId=%d", dept.ID))
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, env.Data)

	assert.Equal(t, float64(3), env.Data.Value["a"])
	assert.Equal(t, float64(4), env.Data.Value["c"])
	_, hasB := env.Data.Value["b"]
	assert.False(t, hasB, "override 后父级独有字段必须消失")
	_, hasBSource := env.Data.FieldSources["b"]
	assert.False(t, hasBSource, "已消失字段不得残留来源解释")

	a := requireFieldSource(t, env.Data.FieldSources, "a")
	assert.Equal(t, deptRow.ID, a.SourceConfigID)
	assert.Equal(t, "department", a.SourceScope)
	assert.True(t, a.Overridden, "override 覆盖了 global 的同名字段")

	c := requireFieldSource(t, env.Data.FieldSources, "c")
	assert.Equal(t, deptRow.ID, c.SourceConfigID)
	assert.False(t, c.Overridden, "父级未定义该字段时不应标记为覆盖")

	global := requireFieldSource(t, env.Data.FieldSources, "a")
	assert.NotEqual(t, globalRow.ID, global.SourceConfigID)
}

// 恢复继承：部门记录仍存在但 inheritMode=inherit，最终字段与来源必须回落到上级，
// 不能因为部门存在一条配置记录就把来源算到部门头上。
func TestGetEffectiveDomainConfig_FieldSourcesRestoreInherit(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_fields_restore?mode=memory&cache=shared&_fk=1")
	defer client.Close()
	ctx := context.Background()

	dept := seedDepartment(t, client, 1, "研发部")
	globalRow := seedDomainConfigRow(t, client, 0, 0, 0, "sla_rule", "response_time",
		map[string]interface{}{"a": float64(1)}, dto.InheritModeOverride, true)
	deptRow := seedDomainConfigRow(t, client, 1, dept.ID, 0, "sla_rule", "response_time",
		map[string]interface{}{"a": float64(2)}, dto.InheritModeOverride, true)

	svc := service.NewConfigInheritanceService(client, zaptest.NewLogger(t).Sugar())
	// 恢复继承：把部门配置改回 inherit（记录保留，版本 +1）。
	require.NoError(t, svc.SetConfig(ctx, 1, dept.ID, 0, "sla_rule", "response_time",
		map[string]interface{}{"a": float64(2)}, dto.InheritModeInherit, "恢复继承"))
	deptRow = client.DomainConfig.GetX(ctx, deptRow.ID)
	require.Equal(t, dto.InheritModeInherit, deptRow.InheritMode)

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, fmt.Sprintf(
		"configType=sla_rule&configKey=response_time&departmentId=%d", dept.ID))
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, env.Data)

	assert.Equal(t, float64(1), env.Data.Value["a"])
	a := requireFieldSource(t, env.Data.FieldSources, "a")
	assert.Equal(t, globalRow.ID, a.SourceConfigID, "inherit 记录不得被当作来源")
	assert.Equal(t, globalRow.Version, a.SourceVersion)
	assert.Equal(t, "global", a.SourceScope)
	assert.True(t, a.Inherited)
	assert.False(t, a.Overridden)
}

// 历史脏配置（非法 inheritMode / is_active=false）与未提供值的 inherit 记录
// 不得进入来源解释；最终值必须来自真实提供值的层级。
func TestGetEffectiveDomainConfig_FieldSourcesExcludeDirtyConfigs(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_fields_dirty?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	dept := seedDepartment(t, client, 1, "研发部")
	teamRow := seedTeam(t, client, 1, "平台组")

	globalRow := seedDomainConfigRow(t, client, 0, 0, 0, "sla_rule", "response_time",
		map[string]interface{}{"a": float64(1)}, dto.InheritModeOverride, true)
	// 脏数据：未知模式、停用记录、inherit 模式记录。
	dirtyTeam := seedDomainConfigRow(t, client, 1, dept.ID, teamRow.ID, "sla_rule", "response_time",
		map[string]interface{}{"a": float64(77)}, "merge", true)
	inactiveTenant := seedDomainConfigRow(t, client, 1, 0, 0, "sla_rule", "response_time",
		map[string]interface{}{"a": float64(88)}, dto.InheritModeOverride, false)
	inheritDept := seedDomainConfigRow(t, client, 1, dept.ID, 0, "sla_rule", "response_time",
		map[string]interface{}{"a": float64(99)}, dto.InheritModeInherit, true)

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, fmt.Sprintf(
		"configType=sla_rule&configKey=response_time&departmentId=%d&teamId=%d", dept.ID, teamRow.ID))
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, env.Data)

	assert.Equal(t, float64(1), env.Data.Value["a"])
	a := requireFieldSource(t, env.Data.FieldSources, "a")
	assert.Equal(t, globalRow.ID, a.SourceConfigID)
	assert.Equal(t, globalRow.Version, a.SourceVersion)
	assert.Equal(t, "global", a.SourceScope)
	for _, dirtyID := range []int{dirtyTeam.ID, inactiveTenant.ID, inheritDept.ID} {
		assert.NotEqual(t, dirtyID, a.SourceConfigID, "脏/停用/inherit 记录不得成为字段来源")
	}
	assert.Len(t, env.Data.FieldSources, 1, "来源解释只应包含真实提供最终值的字段")
}

// 跨租户来源不可见：他租组织配置与绑定他租组织的脏配置既不能进入值，
// 也不能出现在 fieldSources 的配置 ID/作用域中。
func TestGetEffectiveDomainConfig_FieldSourcesDoNotLeakForeignTenant(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_fields_cross?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	deptB := seedDepartment(t, client, 2, "租户B部门")
	foreignConfig := seedDomainConfigRow(t, client, 2, deptB.ID, 0, "sla_rule", "response_time",
		map[string]interface{}{"secret": "tenant-b-only"}, dto.InheritModeOverride, true)
	// 租户 1 自己绑定他租部门的脏配置（历史遗留）同样不得参与解析。
	dirtyConfig := seedDomainConfigRow(t, client, 1, deptB.ID, 0, "sla_rule", "response_time",
		map[string]interface{}{"leak": "dirty"}, dto.InheritModeOverride, true)
	ownRow := seedDomainConfigRow(t, client, 1, 0, 0, "sla_rule", "response_time",
		map[string]interface{}{"own": "ok"}, dto.InheritModeOverride, true)

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, fmt.Sprintf(
		"configType=sla_rule&configKey=response_time&departmentId=%d", deptB.ID))
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, env.Data, "跨租部门不得命中他租配置，应回落到本租户配置")

	assert.Equal(t, "ok", env.Data.Value["own"])
	_, hasSecret := env.Data.Value["secret"]
	assert.False(t, hasSecret)
	_, hasLeak := env.Data.Value["leak"]
	assert.False(t, hasLeak)

	own := requireFieldSource(t, env.Data.FieldSources, "own")
	assert.Equal(t, ownRow.ID, own.SourceConfigID)
	assert.Equal(t, "tenant", own.SourceScope)
	for _, src := range env.Data.FieldSources {
		assert.NotEqual(t, foreignConfig.ID, src.SourceConfigID, "不得暴露他租配置 ID")
		assert.NotEqual(t, dirtyConfig.ID, src.SourceConfigID, "绑定他租组织的脏配置不得成为来源")
		assert.NotEqual(t, deptB.ID, src.SourceConfigID)
	}
}

// 配置全链路未命中时响应体保持 data=null 兼容契约，但必须通过响应头明确
// 默认值来源（调用方内置默认值），不能含糊地什么都不说明。
func TestGetEffectiveDomainConfig_MissingConfigDeclaresDefaultSource(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_fields_default?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	r := newDomainConfigTestRouter(t, client, 1)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		"/api/v1/domain-configs/effective?configType=sla_rule&configKey=absent", nil))

	require.Equal(t, http.StatusOK, w.Code)
	var env effectiveEnvelope
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), w.Body.String())
	assert.Equal(t, 0, env.Code)
	assert.Nil(t, env.Data)
	assert.Equal(t, "default", w.Header().Get("X-Config-Source-Scope"))
	assert.Equal(t, "builtin", w.Header().Get("X-Config-Default-Source"))
}

// QA-0388-P2：override 是整段替换，标量替换父级对象时 overridden 必须与 extend
// 分支一致地按前缀冲突判定，不能只做 leaf 路径精确键匹配。
func TestGetEffectiveDomainConfig_OverrideScalarReplacesObjectMarksOverridden(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_fields_scalar_replaces_object?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	dept := seedDepartment(t, client, 1, "研发部")
	seedDomainConfigRow(t, client, 0, 0, 0, "sla_rule", "shape_case",
		map[string]interface{}{"sla": map[string]interface{}{"resolution": float64(60), "response": float64(30)}},
		dto.InheritModeOverride, true)
	deptRow := seedDomainConfigRow(t, client, 1, dept.ID, 0, "sla_rule", "shape_case",
		map[string]interface{}{"sla": float64(0)}, dto.InheritModeOverride, true)

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, fmt.Sprintf(
		"configType=sla_rule&configKey=shape_case&departmentId=%d", dept.ID))
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, env.Data)
	assert.Equal(t, float64(0), env.Data.Value["sla"])

	sla := requireFieldSource(t, env.Data.FieldSources, "sla")
	assert.Equal(t, "department", sla.SourceScope)
	assert.Equal(t, deptRow.ID, sla.SourceConfigID)
	assert.True(t, sla.Overridden, "标量替换父级对象覆盖了父字段，必须标记 overridden")
	assert.Len(t, env.Data.FieldSources, 1, "被整段替换的父级子字段不得残留")
}

// QA-0388-P2 对称场景：对象替换父级标量时，新的子字段同样必须标记 overridden。
func TestGetEffectiveDomainConfig_OverrideObjectReplacesScalarMarksOverridden(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:dc_fields_object_replaces_scalar?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	dept := seedDepartment(t, client, 1, "研发部")
	seedDomainConfigRow(t, client, 0, 0, 0, "sla_rule", "shape_case",
		map[string]interface{}{"sla": float64(60)}, dto.InheritModeOverride, true)
	deptRow := seedDomainConfigRow(t, client, 1, dept.ID, 0, "sla_rule", "shape_case",
		map[string]interface{}{"sla": map[string]interface{}{"resolution": float64(15)}},
		dto.InheritModeOverride, true)

	r := newDomainConfigTestRouter(t, client, 1)
	status, env := getEffective(t, r, fmt.Sprintf(
		"configType=sla_rule&configKey=shape_case&departmentId=%d", dept.ID))
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, env.Data)

	resolution := requireFieldSource(t, env.Data.FieldSources, "sla.resolution")
	assert.Equal(t, float64(15), resolution.Value)
	assert.Equal(t, "department", resolution.SourceScope)
	assert.Equal(t, deptRow.ID, resolution.SourceConfigID)
	assert.True(t, resolution.Overridden, "对象替换父级标量覆盖了父字段，必须标记 overridden")
	assert.Len(t, env.Data.FieldSources, 1)
}
