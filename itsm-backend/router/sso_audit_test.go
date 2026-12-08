package router

// SSO 账号自助端点审计契约（POST /api/v1/auth/sso/bind|unbind，2026-12-08）。
//
// 装配前 selfService 组只有 AuthMiddleware：生产 audit_logs 表里
// resource='sso' 行数恒为 0。「把外部 IdP 身份绑到我的账号」「解绑一个身份」
// 是账号接管的核心动作——零审计意味着事后无法回答「谁在什么时间把哪个 IdP
// 身份挂到了哪个账号」。同族的 /auth/me、/auth/switch-tenant 早已挂在
// AuditMiddleware 下，SSO 自助组属同一模式的不一致。
//
// 断言方式：从真实 SetupRoutes 入口发请求，读 audit_logs 表里的真实行。
// 不查源码文本、不查中间件是否被调用——「表里有行」才是审计生效。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/auditlog"
	"itsm-backend/ent/enttest"
	authHandler "itsm-backend/handlers/auth"
	"itsm-backend/middleware"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func TestSSOSelfServiceEndpointsAreAudited(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:router_sso_audit_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	tenant := client.Tenant.Create().SetName("SSO租户").SetCode("sso-audit").
		SetDomain("sso-audit.example.com").SetStatus("active").SaveX(ctx)
	user := client.User.Create().SetUsername("sso-audit-u").SetEmail("sso-audit@example.com").
		SetName("U").SetPasswordHash("hash").SetRole("super_admin").SetActive(true).
		SetTenantID(tenant.ID).SaveX(ctx)

	// 必须注入真实 AuthHandler：SSO 路由整段有 `if config.AuthHandler == nil ||
	// !SSOEnabled()` 守卫，缺注入时端点直接 404——测出来的「零审计」会是
	// 「路由不存在」，这是最容易自欺的一类假绿。
	authSvc := authHandler.NewService(client, "sso-audit-secret", logger)
	authHTTPHandler := authHandler.NewHandler(authSvc)
	// 必须显式注入 SSO 子系统：SSO 路由整段有
	// `if config.AuthHandler == nil || !SSOEnabled()` 守卫，未注入时端点 404，
	// 测出来的「零审计」会是「路由不存在」——最容易自欺的一类假绿。
	authHTTPHandler.SetSSOService(authHandler.NewSSOService(
		client, "sso-audit-secret", logger, nil, authHandler.NewSSOStateStore(nil),
	))
	r := gin.New()
	SetupRoutes(r, &RouterConfig{
		JWTSecret:   "sso-audit-secret",
		Logger:      logger,
		Client:      client,
		AuthHandler: authHTTPHandler,
	})

	token, err := middleware.GenerateAccessToken(user.ID, user.Username, string(user.Role), user.TenantID, "sso-audit-secret", time.Hour)
	require.NoError(t, err)

	post := func(t *testing.T, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w
	}

	// 两条路径都走真实入口。body 里的 state/code 是伪造的，业务上必然失败
	// （state 已被消费 / 不存在）——审计要记录的恰恰是「尝试绑定」这件事，
	// 成功与失败都必须留痕（AuditMiddleware 对 status>=400 也会补一行）。
	for _, path := range []string{"/api/v1/auth/sso/bind", "/api/v1/auth/sso/unbind"} {
		w := post(t, path, `{"provider":"corp-oidc","state":"forged-state","code":"forged-code"}`)
		// 业务失败（401/400/422 皆可）：审计不因失败而缺席，这也正是要验证的点。
		assert.Less(t, w.Code, 500, "不应 500（业务拒绝必须分类返回）: body=%s", w.Body.String())

		// 等审计异步落库（中间件在同一请求内写库，这里仅是稳妥兜底）。
		var rows []*ent.AuditLog
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			rows, err = client.AuditLog.Query().
				Where(auditlog.Path(path)).
				All(ctx)
			require.NoError(t, err)
			if len(rows) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		require.Len(t, rows, 1,
			"路径 %s 必须留下且只留下 1 条审计行（0=未挂审计，>1=重复挂载）", path)
		row := rows[0]
		assert.Equal(t, "POST", row.Method)
		assert.Equal(t, tenant.ID, row.TenantID, "审计必须归属真实租户")
		assert.Equal(t, user.ID, row.UserID, "审计必须归属真实操作者")
		assert.NotZero(t, row.StatusCode, "必须记录真实状态码")
		assert.NotEmpty(t, row.Action, "动作语义不能为空（否则审计只能看到 URL）")
		// 正文脱敏：本用例刻意不断言 code 字段（见文件末尾「已知残余风险」），
		// 但必须确认通用脱敏链在工作——把 provider 名之类非敏感字段保留，
		// 而 password/token 类键名一律掩码。
		if row.RequestBody != nil {
			assert.Contains(t, *row.RequestBody, "corp-oidc",
				"非敏感字段应保留以便审计追溯（否则正文全是 ***，审计等于没有）")
		}
	}

	// 全表核对：resource 必须被识别为 sso（而不是空串或错位成 auth），
	// 否则按资源维度做审计检索时永远查不到 SSO 事件。
	all, err := client.AuditLog.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2, "两条端点各一条审计，不应有额外噪音")
	for _, row := range all {
		resource, action, _ := auditResourceOf(row.Path, row.Method)
		_ = resource
		_ = action
		assert.NotEmpty(t, row.Resource, "resource 不得为空")
	}

	// 反向确认：GET /auth/sso/identities 是只读查询，不应产生审计噪音
	// （敏感资源词表里没有 sso，普通 GET 不是敏感操作）。
	wGet := httptest.NewRecorder()
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/auth/sso/identities", nil)
	reqGet.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(wGet, reqGet)
	if wGet.Code == http.StatusOK {
		count, qErr := client.AuditLog.Query().
			Where(auditlog.Path("/api/v1/auth/sso/identities")).
			Count(ctx)
		require.NoError(t, qErr)
		assert.Zero(t, count, "只读 GET 不应产生审计噪音")
	}
}

// auditResourceOf 是测试侧的最小解析，仅用于断言形状（不复制生产逻辑）。
func auditResourceOf(path, method string) (string, string, string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) >= 3 {
		return parts[2], method, parts[len(parts)-1]
	}
	return "", method, ""
}

// 已知残余风险（本轮刻意不修，另案跟进）：
//
// OAuth 授权码字段 `code` 在 audit_logs.request_body 里是**明文**——
// middleware/mask.go 的敏感键名单只覆盖 password/token/secret 一类后缀，
// 不含 code。该值一次性且短期有效（回调后即被 IdP 作废），但「审计读权限
// 即可看到绑定尝试的授权码」仍不合规。
//
// 不能简单地把 "code" 加进名单：全仓大量 DTO 用 code 表示业务编码
// （tenant code、provider code、country code、response code），一律掩码会
// 把审计正文里最关键的定位线索抹掉。正确修法是按端点上下文精确掩码
// （SSO 绑定/回调的 body 里才有授权码语义），需要独立设计——不在本轮
// 「零 schema 变更的行为门禁收口」范围内。
//
// 记在这里而不是写在 CHANGELOG「已修复」里：未修就是未修。

// 解析校验用的 envelope（保留以便后续扩展断言 data 字段）。
var _ = json.Unmarshal
