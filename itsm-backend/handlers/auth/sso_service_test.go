package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	baseent "entgo.io/ent"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/ssoidentity"
	"itsm-backend/ent/ssoprovider"
	"itsm-backend/middleware"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

type ssoFixture struct {
	client  *ent.Client
	service *SSOService
	states  SSOStateStore
	tenant  *ent.Tenant
	ctx     context.Context
}

func newSSOFixture(t *testing.T) *ssoFixture {
	t.Helper()
	ctx := context.Background()
	// 每个测试独立内存库：cache=shared 的库名在同一进程内跨测试复用会撞
	// tenants.code 唯一键（fixture 每次新建同编码租户）。
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:sso_%s?mode=memory&cache=shared&_fk=1", t.Name()))
	logger := zaptest.NewLogger(t).Sugar()

	states := NewSSOStateStore(nil)
	encryption := middleware.NewEncryptionService("test-encryption-key-16bytes")
	service := NewSSOService(client, "sso-test-secret", logger, encryption, states)

	tenant, err := client.Tenant.Create().
		SetName("SSO Tenant").
		SetCode("sso-tenant").
		SetDomain("sso.example.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	return &ssoFixture{client: client, service: service, states: states, tenant: tenant, ctx: ctx}
}

func (f *ssoFixture) createProvider(t *testing.T, code string, autoProvision bool, defaultRole string) *ent.SSOProvider {
	t.Helper()
	provider, err := f.client.SSOProvider.Create().
		SetTenantID(f.tenant.ID).
		SetCode(code).
		SetName("Provider " + code).
		SetProtocol("oidc").
		SetClientID("client-" + code).
		SetClientSecretEncrypted("encrypted-secret").
		SetIssuer("https://idp.example.com/" + code).
		SetAuthorizationEndpoint("https://idp.example.com/" + code + "/authorize").
		SetTokenEndpoint("https://idp.example.com/" + code + "/token").
		SetUserinfoEndpoint("https://idp.example.com/" + code + "/userinfo").
		SetJwksURI("https://idp.example.com/" + code + "/jwks").
		SetRedirectURI("https://itsm.example.com/sso/callback").
		SetAutoProvision(autoProvision).
		SetDefaultRole(defaultRole).
		SetEnabled(true).
		Save(f.ctx)
	require.NoError(t, err)
	return provider
}

func TestSSOInitiate_GeneratesPKCEChallengeAndSingleUseState(t *testing.T) {
	f := newSSOFixture(t)
	f.createProvider(t, "okta", true, "end_user")

	response, err := f.service.Initiate(f.ctx, "okta", "", 0, 0)
	require.NoError(t, err)
	require.NotEmpty(t, response.RedirectURL)
	require.NotEmpty(t, response.State)
	assert.Contains(t, response.RedirectURL, "code_challenge_method=S256")
	assert.Contains(t, response.RedirectURL, "response_type=code")
	assert.Contains(t, response.RedirectURL, "state="+response.State)
	assert.Contains(t, response.RedirectURL, "nonce=")

	// state 单次消费：第二次 Consume 必须失败（重放防护）。
	record, err := f.states.Consume(f.ctx, response.State)
	require.NoError(t, err)
	assert.Equal(t, "login", record.Mode)
	assert.NotEmpty(t, record.Verifier)
	assert.NotEmpty(t, record.Nonce)

	_, err = f.states.Consume(f.ctx, response.State)
	assert.ErrorIs(t, err, ErrSSOStateNotFound, "state 必须单次消费")
}

func TestSSOInitiate_BindModeRecordsUser(t *testing.T) {
	f := newSSOFixture(t)
	f.createProvider(t, "bind-idp", true, "end_user")

	user, err := f.client.User.Create().
		SetUsername("bind-user").SetEmail("bind@example.com").SetName("Bind User").
		SetPasswordHash("unused").SetTenantID(f.tenant.ID).SetActive(true).Save(f.ctx)
	require.NoError(t, err)

	response, err := f.service.Initiate(f.ctx, "bind-idp", "", user.ID, f.tenant.ID)
	require.NoError(t, err)
	record, err := f.states.Consume(f.ctx, response.State)
	require.NoError(t, err)
	assert.Equal(t, "bind", record.Mode)
	assert.Equal(t, user.ID, record.BindUserID)
}

func TestSSOInitiate_UnknownOrDisabledProviderRejected(t *testing.T) {
	f := newSSOFixture(t)
	provider := f.createProvider(t, "disabled-idp", true, "end_user")
	_, err := f.client.SSOProvider.UpdateOneID(provider.ID).SetEnabled(false).Save(f.ctx)
	require.NoError(t, err)

	_, err = f.service.Initiate(f.ctx, "disabled-idp", "", 0, 0)
	assert.Error(t, err, "停用的提供方不得发起登录")

	_, err = f.service.Initiate(f.ctx, "missing-idp", "", 0, 0)
	assert.Error(t, err, "不存在的提供方必须失败")
}

func TestSSOInitiate_AmbiguousCodeFailsClosed(t *testing.T) {
	f := newSSOFixture(t)
	// 第二个租户启用同编码提供方：不带租户编码时必须拒绝，绝不任选一个。
	tenantB, err := f.client.Tenant.Create().
		SetName("Tenant B").SetCode("tenant-b").SetDomain("b.example.com").SetStatus("active").Save(f.ctx)
	require.NoError(t, err)
	_, err = f.client.SSOProvider.Create().
		SetTenantID(tenantB.ID).SetCode("shared").SetName("Shared B").SetProtocol("oidc").
		SetClientID("client-b").SetIssuer("https://idp.example.com/b").
		SetAuthorizationEndpoint("https://idp.example.com/b/authorize").
		SetTokenEndpoint("https://idp.example.com/b/token").
		SetJwksURI("https://idp.example.com/b/jwks").
		SetRedirectURI("https://itsm.example.com/sso/callback").
		SetAutoProvision(true).SetDefaultRole("end_user").SetEnabled(true).Save(f.ctx)
	require.NoError(t, err)
	f.createProvider(t, "shared", true, "end_user")

	_, err = f.service.Initiate(f.ctx, "shared", "", 0, 0)
	assert.Error(t, err, "跨租户同编码必须 fail-closed")

	response, err := f.service.Initiate(f.ctx, "shared", "sso-tenant", 0, 0)
	require.NoError(t, err)
	assert.Equal(t, "shared", response.Provider)
}

func TestSSOResolveUser_BindingBeatsEmail(t *testing.T) {
	f := newSSOFixture(t)
	provider := f.createProvider(t, "binding-idp", true, "end_user")

	boundUser, err := f.client.User.Create().
		SetUsername("bound").SetEmail("bound@example.com").SetName("Bound").
		SetPasswordHash("unused").SetTenantID(f.tenant.ID).SetActive(true).Save(f.ctx)
	require.NoError(t, err)
	_, err = f.client.SSOIdentity.Create().
		SetTenantID(f.tenant.ID).SetProviderID(provider.ID).SetUserID(boundUser.ID).
		SetSubject("sub-bound").Save(f.ctx)
	require.NoError(t, err)

	// 邮箱与绑定账号不同（模拟用户先在 IdP 改了邮箱）：已有绑定仍必须优先，
	// 不得被按邮箱匹配到的另一个账号抢走。注意这里不能用「同邮箱的第二个
	// 活跃账号」构造——users.email 的唯一性只约束未删除行（P0-3 的
	// partial unique），两个活跃账号同邮箱在数据库层就是非法的。
	otherUser, err := f.client.User.Create().
		SetUsername("other").SetEmail("other@example.com").SetName("Other").
		SetPasswordHash("unused").SetTenantID(f.tenant.ID).SetActive(true).Save(f.ctx)
	require.NoError(t, err)

	user, provisioned, err := f.service.resolveUser(f.ctx, provider, &oidcIdentity{
		Subject: "sub-bound", Email: "other@example.com", EmailVerified: true,
	})
	require.NoError(t, err)
	assert.False(t, provisioned)
	assert.Equal(t, boundUser.ID, user.ID, "已有绑定必须优先于邮箱匹配")
	assert.NotEqual(t, otherUser.ID, user.ID)
}

func TestSSOResolveUser_VerifiedEmailLinksExistingAccount(t *testing.T) {
	f := newSSOFixture(t)
	provider := f.createProvider(t, "link-idp", true, "end_user")

	existing, err := f.client.User.Create().
		SetUsername("legacy").SetEmail("legacy@example.com").SetName("Legacy").
		SetPasswordHash("unused").SetTenantID(f.tenant.ID).SetActive(true).Save(f.ctx)
	require.NoError(t, err)

	user, provisioned, err := f.service.resolveUser(f.ctx, provider, &oidcIdentity{
		Subject: "sub-legacy", Email: "legacy@example.com", EmailVerified: true,
	})
	require.NoError(t, err)
	assert.False(t, provisioned)
	assert.Equal(t, existing.ID, user.ID)

	binding, err := f.client.SSOIdentity.Query().
		Where(ssoidentity.ProviderIDEQ(provider.ID), ssoidentity.SubjectEQ("sub-legacy")).Only(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, existing.ID, binding.UserID, "已验证邮箱必须落绑定关系")
}

func TestSSOResolveUser_UnverifiedEmailNeverLinks(t *testing.T) {
	f := newSSOFixture(t)
	provider := f.createProvider(t, "unverified-idp", false, "end_user")

	_, err := f.client.User.Create().
		SetUsername("victim").SetEmail("victim@example.com").SetName("Victim").
		SetPasswordHash("unused").SetTenantID(f.tenant.ID).SetActive(true).Save(f.ctx)
	require.NoError(t, err)

	_, _, err = f.service.resolveUser(f.ctx, provider, &oidcIdentity{
		Subject: "sub-attacker", Email: "victim@example.com", EmailVerified: false,
	})
	assert.Error(t, err, "未验证邮箱不得链接他人账号；auto_provision 关闭时必须失败")
}

func TestSSOResolveUser_JITProvision(t *testing.T) {
	f := newSSOFixture(t)
	provider := f.createProvider(t, "jit-idp", true, "agent")

	user, provisioned, err := f.service.resolveUser(f.ctx, provider, &oidcIdentity{
		Subject: "sub-new", Email: "new.user@example.com", PreferredUsername: "New.User", Name: "New User",
	})
	require.NoError(t, err)
	assert.True(t, provisioned)
	assert.Equal(t, "new.user", user.Username, "用户名应来自 preferred_username 并小写化")
	assert.Equal(t, "agent", string(user.Role))
	assert.Equal(t, f.tenant.ID, user.TenantID)
	assert.True(t, user.Active)
	assert.NotEmpty(t, user.PasswordHash, "JIT 账号密码为随机值，不得为空")

	binding, err := f.client.SSOIdentity.Query().
		Where(ssoidentity.ProviderIDEQ(provider.ID), ssoidentity.SubjectEQ("sub-new")).Only(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, user.ID, binding.UserID)
}

func TestSSOResolveUser_JITRejectsPrivilegedDefaultRole(t *testing.T) {
	f := newSSOFixture(t)
	// default_role=admin 的提供方（模拟历史脏配置）绝不允许 JIT 提权。
	provider := f.createProvider(t, "priv-idp", true, "admin")

	_, _, err := f.service.resolveUser(f.ctx, provider, &oidcIdentity{
		Subject: "sub-priv", Email: "priv@example.com",
	})
	assert.Error(t, err, "JIT 不得授予 admin 及以上角色")
}

func TestSSOResolveUser_EmailDomainWhitelist(t *testing.T) {
	f := newSSOFixture(t)
	provider := f.createProvider(t, "domain-idp", true, "end_user")
	_, err := f.client.SSOProvider.UpdateOneID(provider.ID).SetAllowedEmailDomains("corp.example.com, partner.com").Save(f.ctx)
	require.NoError(t, err)
	// 重新读取：resolveUser 消费的是传入的结构体，更新后的字段必须重新加载。
	provider, err = f.client.SSOProvider.Get(f.ctx, provider.ID)
	require.NoError(t, err)

	_, _, err = f.service.resolveUser(f.ctx, provider, &oidcIdentity{
		Subject: "sub-domain", Email: "user@gmail.com", EmailVerified: true,
	})
	assert.Error(t, err, "白名单之外的邮箱域必须拒绝")

	user, _, err := f.service.resolveUser(f.ctx, provider, &oidcIdentity{
		Subject: "sub-domain-ok", Email: "user@corp.example.com", EmailVerified: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "user@corp.example.com", user.Email)
}

func TestSSOCallback_InvalidStateRejected(t *testing.T) {
	f := newSSOFixture(t)
	f.createProvider(t, "cb-idp", true, "end_user")

	_, err := f.service.Callback(f.ctx, "cb-idp", "some-code", "bogus-state")
	assert.Error(t, err, "未知 state 必须失败，不得建立会话")
}

func TestSSOBind_RequiresMatchingSession(t *testing.T) {
	f := newSSOFixture(t)
	f.createProvider(t, "bind-flow", true, "end_user")

	user, err := f.client.User.Create().
		SetUsername("binder").SetEmail("binder@example.com").SetName("Binder").
		SetPasswordHash("unused").SetTenantID(f.tenant.ID).SetActive(true).Save(f.ctx)
	require.NoError(t, err)

	response, err := f.service.Initiate(f.ctx, "bind-flow", "", user.ID, f.tenant.ID)
	require.NoError(t, err)

	// state 是 bind 模式，但 Callback（登录语义）必须拒绝，防止绑定流程被当成登录。
	_, err = f.service.Callback(f.ctx, "bind-flow", "code", response.State)
	assert.Error(t, err)

	// 会话用户与 state 记录不一致必须拒绝。
	other, err := f.client.User.Create().
		SetUsername("other-binder").SetEmail("other-binder@example.com").SetName("Other").
		SetPasswordHash("unused").SetTenantID(f.tenant.ID).SetActive(true).Save(f.ctx)
	require.NoError(t, err)
	response2, err := f.service.Initiate(f.ctx, "bind-flow", "", user.ID, f.tenant.ID)
	require.NoError(t, err)
	err = f.service.Bind(f.ctx, f.tenant.ID, other.ID, "bind-flow", "code", response2.State)
	assert.Error(t, err, "会话与绑定请求不匹配必须拒绝")
}

func TestSSOProviderAdmin_ValidationAndLifecycle(t *testing.T) {
	f := newSSOFixture(t)

	// http 回调（非 localhost）拒绝
	_, err := f.service.CreateProvider(f.ctx, f.tenant.ID, ssoCreateRequest("okta", "https://itsm.example.com/sso/callback"))
	require.NoError(t, err)
	_, err = f.service.CreateProvider(f.ctx, f.tenant.ID, ssoCreateRequest("insecure", "http://itsm.example.com/sso/callback"))
	assert.Error(t, err, "非 localhost 的 http 回调必须拒绝")

	// localhost http 放行（本地开发）
	_, err = f.service.CreateProvider(f.ctx, f.tenant.ID, ssoCreateRequest("local", "http://localhost:3000/sso/callback"))
	require.NoError(t, err)

	// admin 默认角色拒绝
	_, err = f.service.CreateProvider(f.ctx, f.tenant.ID, ssoCreateRequestWithRole("admin-idp", "https://itsm.example.com/sso/callback", "admin"))
	assert.Error(t, err, "默认角色不允许 admin")

	// 重复编码拒绝
	_, err = f.service.CreateProvider(f.ctx, f.tenant.ID, ssoCreateRequest("okta", "https://itsm.example.com/sso/callback"))
	assert.Error(t, err, "同租户重复编码必须拒绝")

	// 更新：secret 留空保持原值，传新值即轮换
	created, err := f.service.GetProvider(f.ctx, f.tenant.ID, mustProviderID(t, f, "okta"))
	require.NoError(t, err)
	assert.True(t, created.HasClientSecret)
	assert.NotContains(t, mustMarshalJSON(t, created), "secret-value", "响应不得回显 secret 原文或密文")

	newName := "Renamed"
	updated, err := f.service.UpdateProvider(f.ctx, f.tenant.ID, mustProviderID(t, f, "okta"), &dto.SSOUpdateProviderRequest{Name: &newName})
	require.NoError(t, err)
	assert.Equal(t, "Renamed", updated.Name)
	assert.True(t, updated.HasClientSecret, "secret 留空时必须保持原值")

	rotated := "rotated-secret"
	_, err = f.service.UpdateProvider(f.ctx, f.tenant.ID, mustProviderID(t, f, "okta"), &dto.SSOUpdateProviderRequest{ClientSecret: &rotated})
	require.NoError(t, err)
	stored, err := f.client.SSOProvider.Query().Where(ssoprovider.TenantIDEQ(f.tenant.ID), ssoprovider.CodeEQ("okta")).Only(f.ctx)
	require.NoError(t, err)
	assert.NotEqual(t, "encrypted-secret", stored.ClientSecretEncrypted, "轮换后密文必须变化")
	decrypted, decErr := f.service.encryption.Decrypt(stored.ClientSecretEncrypted)
	require.NoError(t, decErr)
	assert.Equal(t, "rotated-secret", decrypted)

	// 删除：提供方与绑定一并清除
	user, err := f.client.User.Create().
		SetUsername("del-user").SetEmail("del@example.com").SetName("Del").
		SetPasswordHash("unused").SetTenantID(f.tenant.ID).SetActive(true).Save(f.ctx)
	require.NoError(t, err)
	_, err = f.client.SSOIdentity.Create().
		SetTenantID(f.tenant.ID).SetProviderID(stored.ID).SetUserID(user.ID).SetSubject("sub-del").Save(f.ctx)
	require.NoError(t, err)

	require.NoError(t, f.service.DeleteProvider(f.ctx, f.tenant.ID, stored.ID))
	count, err := f.client.SSOIdentity.Query().Where(ssoidentity.ProviderIDEQ(stored.ID)).Count(f.ctx)
	require.NoError(t, err)
	assert.Zero(t, count, "删除提供方必须连带清理身份绑定")
}

func TestSSOProviderAdmin_TenantIsolation(t *testing.T) {
	f := newSSOFixture(t)
	provider := f.createProvider(t, "iso-idp", true, "end_user")

	otherTenant, err := f.client.Tenant.Create().
		SetName("Other").SetCode("other").SetDomain("other.example.com").SetStatus("active").Save(f.ctx)
	require.NoError(t, err)

	_, err = f.service.GetProvider(f.ctx, otherTenant.ID, provider.ID)
	assert.Error(t, err, "跨租户读取必须 404")
	_, err = f.service.UpdateProvider(f.ctx, otherTenant.ID, provider.ID, &dto.SSOUpdateProviderRequest{})
	assert.Error(t, err, "跨租户更新必须拒绝")
	assert.Error(t, f.service.DeleteProvider(f.ctx, otherTenant.ID, provider.ID), "跨租户删除必须拒绝")
}

func TestSSOStateStore_MemorySingleUse(t *testing.T) {
	store := newMemorySSOStateStore()
	record := &SSOStateRecord{ProviderID: 1, Mode: "login", Nonce: "n", Verifier: "v"}
	require.NoError(t, store.Save(context.Background(), "state-1", record, SSOStateTTL))

	consumed, err := store.Consume(context.Background(), "state-1")
	require.NoError(t, err)
	assert.Equal(t, "login", consumed.Mode)

	_, err = store.Consume(context.Background(), "state-1")
	assert.ErrorIs(t, err, ErrSSOStateNotFound)
}

func TestSSOStateStore_MemoryCollisionRejected(t *testing.T) {
	store := newMemorySSOStateStore()
	record := &SSOStateRecord{ProviderID: 1, Mode: "login"}
	require.NoError(t, store.Save(context.Background(), "state-x", record, SSOStateTTL))
	err := store.Save(context.Background(), "state-x", record, SSOStateTTL)
	assert.Error(t, err, "state 碰撞不得覆盖已有记录")
}

// ---------------------------------------------------------------------
// 测试辅助
// ---------------------------------------------------------------------

func ssoCreateRequest(code, redirectURI string) *dto.SSOCreateProviderRequest {
	autoProvision := true
	enabled := true
	return &dto.SSOCreateProviderRequest{
		Code:                  code,
		Name:                  "Provider " + code,
		ClientID:              "client-" + code,
		ClientSecret:          "secret-value",
		Issuer:                "https://idp.example.com/" + code,
		AuthorizationEndpoint: "https://idp.example.com/" + code + "/authorize",
		TokenEndpoint:         "https://idp.example.com/" + code + "/token",
		UserinfoEndpoint:      "https://idp.example.com/" + code + "/userinfo",
		JWKSURI:               "https://idp.example.com/" + code + "/jwks",
		RedirectURI:           redirectURI,
		AutoProvision:         &autoProvision,
		Enabled:               &enabled,
	}
}

func ssoCreateRequestWithRole(code, redirectURI, role string) *dto.SSOCreateProviderRequest {
	req := ssoCreateRequest(code, redirectURI)
	req.DefaultRole = role
	return req
}

func mustProviderID(t *testing.T, f *ssoFixture, code string) int {
	t.Helper()
	provider, err := f.client.SSOProvider.Query().
		Where(ssoprovider.TenantIDEQ(f.tenant.ID), ssoprovider.CodeEQ(code)).Only(f.ctx)
	require.NoError(t, err)
	return provider.ID
}

func mustMarshalJSON(t *testing.T, v interface{}) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw)
}

func TestSSORejectsMismatchedTenantRecords(t *testing.T) {
	f := newSSOFixture(t)
	defer f.client.Close()
	p := f.createProvider(t, "isolated", true, "end_user")
	other := f.client.Tenant.Create().SetName("Other").SetCode("other").SetDomain("other.example.com").SetStatus("active").SaveX(f.ctx)
	u := f.client.User.Create().SetUsername("external").SetEmail("external@example.com").SetName("External").SetPasswordHash("unused").SetTenantID(other.ID).SetActive(true).SaveX(f.ctx)
	f.client.SSOIdentity.Create().SetTenantID(f.tenant.ID).SetProviderID(p.ID).SetUserID(u.ID).SetSubject("mismatch").SaveX(f.ctx)
	resolved, _, err := f.service.resolveUser(f.ctx, p, &oidcIdentity{Subject: "mismatch"})
	assert.Error(t, err)
	assert.Nil(t, resolved)
	require.NoError(t, f.states.Save(f.ctx, "wrong-scope", &SSOStateRecord{TenantID: other.ID, ProviderID: p.ID, Mode: "login"}, time.Minute))
	_, err = f.service.Callback(f.ctx, p.Code, "invalid", "wrong-scope")
	require.EqualError(t, err, "提供方不存在")
}

// ==================== QA-0392：SSO 提供方写路径租户收窄（TOCTOU 回归） ====================

// ssoProviderTenantTakeover 在第一次 SSOProviderQuery 命中目标行（Only 返回实体）
// 后，把该 provider 搬到他租，精确模拟「租户校验读」与「主键写」之间的 TOCTOU 窗口。
// 夹具在挂载拦截器前全部建好；拦截器只在被测调用期间触发一次。它不修改产品代码、
// 不复制业务逻辑，只改变 DB 在两步之间的事实。
type ssoProviderTenantTakeover struct {
	client   *ent.Client
	armed    bool
	fired    bool
	targetID int
	toTenant int
}

func (i *ssoProviderTenantTakeover) Intercept() baseent.Interceptor {
	return baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			value, err := next.Query(ctx, q)
			if err != nil || !i.armed || i.fired {
				return value, err
			}
			if _, ok := q.(*ent.SSOProviderQuery); !ok {
				return value, err
			}
			hit := false
			switch v := value.(type) {
			case *ent.SSOProvider:
				hit = v != nil && v.ID == i.targetID
			case []*ent.SSOProvider:
				for _, p := range v {
					if p != nil && p.ID == i.targetID {
						hit = true
					}
				}
			}
			if !hit {
				return value, err
			}
			i.fired = true
			_, moveErr := i.client.SSOProvider.UpdateOneID(i.targetID).
				SetTenantID(i.toTenant).Save(ctx)
			if moveErr != nil {
				return value, moveErr
			}
			return value, nil
		})
	})
}

func newSSOWriteGuardFixture(t *testing.T) (*ent.Client, *SSOService, int, int, int) {
	t.Helper()
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:sso_write_guard_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { client.Close() })

	tenantA := client.Tenant.Create().SetName("sso A").SetCode("sso-a").
		SetDomain("sso-a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("sso B").SetCode("sso-b").
		SetDomain("sso-b.example.com").SetStatus("active").SaveX(ctx)
	provider := client.SSOProvider.Create().
		SetTenantID(tenantA.ID).SetCode("guard-idp").SetName("Guard IDP").
		SetProtocol("oidc").SetClientID("client-guard").SetClientSecretEncrypted("enc").
		SetIssuer("https://idp.example.com/guard").
		SetRedirectURI("https://itsm.example.com/callback").
		SetEnabled(true).SaveX(ctx)
	encryption := middleware.NewEncryptionService("test-encryption-key-16bytes")
	svc := NewSSOService(client, "sso-test-secret", zaptest.NewLogger(t).Sugar(), encryption, NewSSOStateStore(nil))
	return client, svc, provider.ID, tenantA.ID, tenantB.ID
}

// QA-0392：PUT /admin/sso/providers/:id 的租户读校验与主键更新之间有窗口时，
// 裸 UpdateOneID 会改写已迁到他租的提供方（本租 200 + 他租 OIDC 配置被劫持）。
func TestSSOUpdateProviderWriteCarriesTenantScope(t *testing.T) {
	client, svc, providerID, tenantA, tenantB := newSSOWriteGuardFixture(t)
	ctx := context.Background()
	takeover := &ssoProviderTenantTakeover{client: client, targetID: providerID, toTenant: tenantB}
	client.Intercept(takeover.Intercept())
	takeover.armed = true

	newIssuer := "https://evil.example.com/hijack"
	_, err := svc.UpdateProvider(ctx, tenantA, providerID, &dto.SSOUpdateProviderRequest{Issuer: &newIssuer})

	require.True(t, takeover.fired, "TOCTOU 拦截器必须真实命中读校验")
	require.Error(t, err, "读写之间归属变化后，本租更新必须失败（写必须带租户谓词）")

	moved := client.SSOProvider.GetX(ctx, providerID)
	assert.Equal(t, tenantB, moved.TenantID, "他租提供方不得被本租改写")
	assert.Equal(t, "https://idp.example.com/guard", moved.Issuer, "issuer 不得被劫持")
}

// QA-0392：DELETE /admin/sso/providers/:id 的租户读校验与主键删除之间有窗口时，
// 裸 DeleteOneID + 裸 SSOIdentity.Delete(ProviderID) 会删除已迁到他租的提供方。
func TestSSODeleteProviderWriteCarriesTenantScope(t *testing.T) {
	client, svc, providerID, tenantA, tenantB := newSSOWriteGuardFixture(t)
	ctx := context.Background()
	takeover := &ssoProviderTenantTakeover{client: client, targetID: providerID, toTenant: tenantB}
	client.Intercept(takeover.Intercept())
	takeover.armed = true

	err := svc.DeleteProvider(ctx, tenantA, providerID)

	require.True(t, takeover.fired, "TOCTOU 拦截器必须真实命中读校验")
	require.Error(t, err, "读写之间归属变化后，本租删除必须失败（写必须带租户谓词）")

	moved, getErr := client.SSOProvider.Get(ctx, providerID)
	require.NoError(t, getErr, "他租提供方不得被本租删除")
	assert.Equal(t, tenantB, moved.TenantID)
}
