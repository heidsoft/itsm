package auth

// TestSSOAtomicCallbackPostgres — PR #451（7cbf183f9，SSO 回调原子提交+租户行锁）的真实 PostgreSQL 复验。
//
// Callback 的租户行锁仅在 dialect.Postgres 分支生效（sso_service.go：sel.ForUpdate()
// 包裹在 sel.Dialect() == dialect.Postgres 判断内），SQLite 路径不产生行锁，
// 因此以下不变式只能在真实 PG 上证明：
//
//  1. 拒绝路径零副作用：租户暂停/过期/删除/超期/绑定失败/停用账号 → 401，
//     用户与绑定零增量（事务贯穿：开户与绑定同生共死）。
//  2. 租户行锁串行化：同一租户并发回调不产生重复开户（第二个事务的
//     SELECT ... FOR UPDATE 等待第一个提交后按既有绑定链接同一用户）。
//  3. 暂停与回调竞争的两种合法交错均成立：先锁→200+1用户+1绑定（暂停随后
//     生效）；先暂停→401+零写入。任何交错下不允许部分写入或 5xx。
//  4. 连接池自锁不成立（BPMN ReassignTask 缺陷类）：MaxOpenConns=1 时单次
//     与并发回调均能完成——事务内不混用根 client 查询。
//
// 门控：ITSM_SSO_ATOMIC_PG_DSN 未设置则整组跳过（与 pg-integration-guard
// 既有守卫同款约定，无真实 PG 环境不假绿）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/ssoidentity"
	"itsm-backend/ent/user"
	"itsm-backend/middleware"
)

const (
	ssoPgRequestTimeout = 15 * time.Second
	ssoPgTestSecretKey  = "test-encryption-key-16bytes"
	ssoPgTestJWTSecret  = "sso-test-secret"
)

func ssoPGAdminDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ITSM_SSO_ATOMIC_PG_DSN")
	if dsn == "" {
		t.Skip("ITSM_SSO_ATOMIC_PG_DSN not set, skipping real-PostgreSQL SSO atomic test")
	}
	return dsn
}

// ssoPGScenarioDB 为每个场景建独立库（与 pg-integration-guard「每守卫独立库」
// 同款约定），避免跨场景的租户编码/邮箱串扰。返回该库的 DSN。
func ssoPGScenarioDB(t *testing.T, tag string) string {
	t.Helper()
	base := ssoPGAdminDSN(t)
	u, err := url.Parse(base)
	require.NoError(t, err)
	// PG 将未加引号的标识符小写化：CREATE DATABASE sso_pg_PastDeadline 实际建成
	// sso_pg_pastdeadline，而 DSN 按字面大小写连接——必须统一小写。
	dbName := "sso_pg_" + strings.ToLower(tag)

	admin, err := sql.Open("postgres", base)
	require.NoError(t, err)
	defer func() { _ = admin.Close() }()

	_, err = admin.Exec(fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", dbName))
	require.NoError(t, err, "drop scenario database %s", dbName)
	_, err = admin.Exec("CREATE DATABASE " + dbName)
	require.NoError(t, err, "create scenario database %s", dbName)

	u.Path = "/" + dbName
	return u.String()
}

type ssoPGFixture struct {
	client       *ent.Client
	service      *SSOService
	tenant       *ent.Tenant
	ctx          context.Context
	providerCode string
}

// newSSOPGFixture 与 SQLite 版 newSSOFixture 同构：独立 ent 库 + 内存 state store。
func newSSOPGFixture(t *testing.T, tag, email, subject string) *ssoPGFixture {
	t.Helper()
	ctx := context.Background()
	dsn := ssoPGScenarioDB(t, tag)
	client := enttest.Open(t, "postgres", dsn)

	tenant, providerCode := newSSOPGTenantAndProvider(t, client, ctx, tag)
	svc := newSSOPGService(t, client, pgAtomicIDP{email: email, subject: subject})
	return &ssoPGFixture{client: client, service: svc, tenant: tenant, ctx: ctx, providerCode: providerCode}
}

func newSSOPGTenantAndProvider(t *testing.T, client *ent.Client, ctx context.Context, tag string) (*ent.Tenant, string) {
	t.Helper()
	tenant, err := client.Tenant.Create().
		SetName("SSO PG Tenant " + tag).
		SetCode("sso-pg-" + tag).
		SetDomain("sso-pg-" + tag + ".example.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	providerCode := "atomic-" + tag
	provider, err := client.SSOProvider.Create().
		SetTenantID(tenant.ID).
		SetCode(providerCode).
		SetName("Provider " + providerCode).
		SetProtocol("oidc").
		SetClientID("client-" + providerCode).
		SetClientSecretEncrypted("encrypted-secret").
		SetIssuer("https://idp.example.com/" + providerCode).
		SetAuthorizationEndpoint("https://idp.example.com/" + providerCode + "/authorize").
		SetTokenEndpoint("https://idp.example.com/" + providerCode + "/token").
		SetUserinfoEndpoint("https://idp.example.com/" + providerCode + "/userinfo").
		SetJwksURI("https://idp.example.com/" + providerCode + "/jwks").
		SetRedirectURI("https://itsm.example.com/sso/callback").
		SetAutoProvision(true).
		SetDefaultRole("agent").
		SetEnabled(true).
		Save(ctx)
	require.NoError(t, err)
	// 与 SQLite 版同款：置空 client secret 跳过解密（假密文无法被测试密钥解开，
	// 解密失败会让所有回调在 exchange 前就 401）。
	require.NoError(t, provider.Update().SetClientSecretEncrypted("").Exec(ctx))
	return tenant, providerCode
}

func newSSOPGService(t *testing.T, client *ent.Client, idp pgAtomicIDP) *SSOService {
	t.Helper()
	logger := zaptest.NewLogger(t).Sugar()
	states := NewSSOStateStore(nil)
	encryption := middleware.NewEncryptionService(ssoPgTestSecretKey)
	svc := NewSSOService(client, ssoPgTestJWTSecret, logger, encryption, states)
	svc.oidc.httpClient.Transport = idp
	return svc
}

// pgAtomicIDP 固定应答的外部 IdP（与 SQLite 版 atomicIDP 同构，邮箱可参数化）。
type pgAtomicIDP struct {
	email   string
	subject string
}

func (p pgAtomicIDP) RoundTrip(r *http.Request) (*http.Response, error) {
	var data string
	// provider code 按 tag 参数化（atomic-<tag>），端点路径按后缀匹配。
	switch {
	case strings.HasSuffix(r.URL.Path, "/token"):
		data = `{"access_token":"fixture","token_type":"Bearer"}`
	case strings.HasSuffix(r.URL.Path, "/userinfo"):
		data = fmt.Sprintf(`{"sub":%q,"email":%q,"email_verified":true}`, p.subject, p.email)
	default:
		return nil, fmt.Errorf("unexpected endpoint %s", r.URL.Path)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(data))}, nil
}

type ssoPGCallbackResult struct {
	httpStatus int
	code       int
	cookies    int
}

func runSSOPGCallback(f *ssoPGFixture, state string) ssoPGCallbackResult {
	router := gin.New()
	router.POST("/api/v1/auth/sso/callback", (&Handler{sso: f.service}).SSOCallback)

	ctx, cancel := context.WithTimeout(f.ctx, ssoPgRequestTimeout)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sso/callback?provider="+f.providerCode,
		strings.NewReader(fmt.Sprintf(`{"code":"fixture","state":%q}`, state))).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")

	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	var res struct {
		Code int `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	return ssoPGCallbackResult{httpStatus: w.Code, code: res.Code, cookies: len(w.Header().Values("Set-Cookie"))}
}

func ssoPGTenantCounts(f *ssoPGFixture) (users, bindings int) {
	users = f.client.User.Query().Where(user.TenantIDEQ(f.tenant.ID)).CountX(f.ctx)
	bindings = f.client.SSOIdentity.Query().Where(ssoidentity.TenantIDEQ(f.tenant.ID)).CountX(f.ctx)
	return users, bindings
}

// TestSSOAtomicCallbackPostgres 按 SQLite 版九场景逐一在真实 PG 上复跑。
func TestSSOAtomicCallbackPostgres(t *testing.T) {
	for _, scenario := range []string{"active", "suspended", "expired", "deleted", "pastDeadline", "bindingFailure", "existingFailure", "inactiveUser", "existing"} {
		t.Run(scenario, func(t *testing.T) {
			f := newSSOPGFixture(t, scenario, fmt.Sprintf("atomic-%s@example.com", scenario), "atomic")

			start, err := f.service.Initiate(f.ctx, f.providerCode, "", 0, 0)
			require.NoError(t, err)

			if scenario == "existingFailure" || scenario == "inactiveUser" || scenario == "existing" {
				require.NoError(t, f.client.User.Create().SetUsername("legacy").SetEmail(fmt.Sprintf("atomic-%s@example.com", scenario)).SetName("Legacy").SetPasswordHash("unused").SetTenantID(f.tenant.ID).SetActive(scenario != "inactiveUser").Exec(f.ctx))
			}
			before, _ := ssoPGTenantCounts(f)
			switch scenario {
			case "suspended", "expired", "deleted":
				require.NoError(t, f.tenant.Update().SetStatus(scenario).Exec(f.ctx))
			case "pastDeadline":
				require.NoError(t, f.tenant.Update().SetExpiresAt(time.Now().Add(-time.Hour)).Exec(f.ctx))
			case "bindingFailure", "existingFailure":
				// PG 版拒绝触发器：plpgsql 函数 + BEFORE INSERT 行级触发器（SQLite 语法不通用）。
				tx, err := f.client.Tx(f.ctx)
				require.NoError(t, err)
				_, err = tx.ExecContext(f.ctx, "CREATE FUNCTION sso_reject_binding() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'binding failed'; END $$")
				require.NoError(t, err)
				_, err = tx.ExecContext(f.ctx, "CREATE TRIGGER reject_binding BEFORE INSERT ON sso_identities FOR EACH ROW EXECUTE FUNCTION sso_reject_binding()")
				require.NoError(t, err)
				require.NoError(t, tx.Commit())
			}

			res := runSSOPGCallback(f, start.State)
			users, bindings := ssoPGTenantCounts(f)
			t.Logf("scenario=%s http=%d code=%d cookies=%d users=%d bindings=%d", scenario, res.httpStatus, res.code, res.cookies, users, bindings)

			if scenario == "active" || scenario == "existing" {
				require.Equal(t, 200, res.httpStatus)
				require.Equal(t, common.SuccessCode, res.code)
				require.Equal(t, 2, res.cookies)
				require.Equal(t, 1, users)
				require.Equal(t, 1, bindings)
				return
			}
			require.Equal(t, 401, res.httpStatus)
			require.Equal(t, common.AuthFailedCode, res.code)
			require.Zero(t, res.cookies)
			require.Equal(t, before, users)
			require.Zero(t, bindings)
		})
	}
}

// TestSSOAtomicPGConcurrentDuplicateCallback 并发双 state 回调：租户行锁串行化后
// 第二个事务按既有绑定链接同一用户——不产生重复开户/重复绑定。
func TestSSOAtomicPGConcurrentDuplicateCallback(t *testing.T) {
	f := newSSOPGFixture(t, "dup", "atomic-dup@example.com", "atomic")

	s1, err := f.service.Initiate(f.ctx, f.providerCode, "", 0, 0)
	require.NoError(t, err)
	s2, err := f.service.Initiate(f.ctx, f.providerCode, "", 0, 0)
	require.NoError(t, err)

	var (
		wg      sync.WaitGroup
		results = make([]ssoPGCallbackResult, 2)
	)
	wg.Add(2)
	for i, state := range []string{s1.State, s2.State} {
		go func(idx int, st string) {
			defer wg.Done()
			results[idx] = runSSOPGCallback(f, st)
		}(i, state)
	}
	wg.Wait()

	users, bindings := ssoPGTenantCounts(f)
	t.Logf("http=%d/%d cookies=%d/%d users=%d bindings=%d",
		results[0].httpStatus, results[1].httpStatus, results[0].cookies, results[1].cookies, users, bindings)
	require.Equal(t, 200, results[0].httpStatus)
	require.Equal(t, 200, results[1].httpStatus)
	require.Equal(t, 1, users, "并发回调必须只开通一个用户")
	require.Equal(t, 1, bindings, "并发回调必须只落一条绑定")
}

// TestSSOAtomicPGRaceSuspend 暂停与回调的两种交错（均为确定性先手 + 300ms 迟到方）：
// 先锁→200+1用户+1绑定（暂停被行锁阻塞至回调提交后生效）；先暂停→401 零写入。
// 任何交错下不允许部分写入、5xx 或挂死。
func TestSSOAtomicPGRaceSuspend(t *testing.T) {
	f := newSSOPGFixture(t, "race", "atomic-race@example.com", "atomic")
	ctx := f.ctx

	saw200, saw401 := 0, 0
	for i := 0; i < 12; i++ {
		tag := fmt.Sprintf("race-%02d", i)
		tenant, providerCode := newSSOPGTenantAndProvider(t, f.client, ctx, tag)

		iterSvc := newSSOPGService(t, f.client, pgAtomicIDP{email: fmt.Sprintf("atomic-%s@example.com", tag), subject: "atomic"})
		iterF := &ssoPGFixture{client: f.client, service: iterSvc, tenant: tenant, ctx: ctx, providerCode: providerCode}

		start, err := iterF.service.Initiate(ctx, providerCode, "", 0, 0)
		require.NoError(t, err)

		// 奇数轮：回调先手，暂停 300ms 后才到（暂停被租户行锁阻塞至回调提交后生效 → 200）；
		// 偶数轮：暂停先手，回调 300ms 后才到（读到已提交的 suspended → 401 零写入）。
		callbackDelay, suspendDelay := time.Duration(0), time.Duration(0)
		if i%2 == 1 {
			suspendDelay = 300 * time.Millisecond
		} else {
			callbackDelay = 300 * time.Millisecond
		}

		var (
			wg        sync.WaitGroup
			res       ssoPGCallbackResult
			suspendNA int
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			time.Sleep(suspendDelay)
			updated, err := tenant.Update().SetStatus("suspended").Save(ctx)
			if err == nil && updated != nil {
				suspendNA = 1
			}
		}()
		go func() {
			defer wg.Done()
			time.Sleep(callbackDelay)
			res = runSSOPGCallback(iterF, start.State)
		}()
		wg.Wait()

		users, bindings := ssoPGTenantCounts(iterF)
		t.Logf("iter=%02d http=%d cookies=%d users=%d bindings=%d suspendAffected=%d",
			i, res.httpStatus, res.cookies, users, bindings, suspendNA)

		require.NotEqual(t, 500, res.httpStatus, "竞态不得产生 5xx")
		switch {
		case res.httpStatus == 200:
			require.Equal(t, common.SuccessCode, res.code)
			require.Equal(t, 2, res.cookies)
			require.Equal(t, 1, users, "成功回调恰好落 1 用户（轮 %d）", i)
			require.Equal(t, 1, bindings, "成功回调恰好落 1 绑定（轮 %d）", i)
			saw200++
		case res.httpStatus == 401:
			require.Zero(t, res.cookies)
			require.Zero(t, users, "拒绝回调必须零开户（轮 %d）", i)
			require.Zero(t, bindings, "拒绝回调必须零绑定（轮 %d）", i)
			saw401++
		default:
			t.Fatalf("iter=%02d 非法 HTTP 状态 %d（既非 200 也非 401）", i, res.httpStatus)
		}
	}
	require.Greater(t, saw200, 0, "竞态轮中至少应出现一次成功路径")
	require.Greater(t, saw401, 0, "竞态轮中至少应出现一次拒绝路径")
}

// TestSSOAtomicPGPoolSingleConn 连接池自锁不成立（BPMN ReassignTask 缺陷类对照）：
// MaxOpenConns=1 时单次回调与并发双回调均能完成——事务内不混用根 client 查询。
func TestSSOAtomicPGPoolSingleConn(t *testing.T) {
	// 独立库：默认池建 schema 与夹具，被测服务走受限池（两段式，与 BPMN 守卫同款）。
	dsn := ssoPGScenarioDB(t, "pool1")
	client := enttest.Open(t, "postgres", dsn)
	ctx := context.Background()

	tenant, providerCode := newSSOPGTenantAndProvider(t, client, ctx, "pool1")
	svc := newSSOPGService(t, client, pgAtomicIDP{email: "atomic-pool1@example.com", subject: "atomic"})
	f := &ssoPGFixture{client: client, service: svc, tenant: tenant, ctx: ctx, providerCode: providerCode}

	// 受限池 client：MaxOpenConns=1。
	drv, err := entsql.Open(dialect.Postgres, dsn)
	require.NoError(t, err)
	db := drv.DB()
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(5 * time.Minute)
	restricted := ent.NewClient(ent.Driver(drv))
	defer func() { _ = restricted.Close() }()

	restrictedSvc := newSSOPGService(t, restricted, pgAtomicIDP{email: "atomic-pool1@example.com", subject: "atomic"})
	poolF := &ssoPGFixture{client: client, service: restrictedSvc, tenant: tenant, ctx: ctx, providerCode: providerCode}

	// 单次回调：事务全程独占唯一连接，不得自锁。
	start, err := poolF.service.Initiate(poolF.ctx, providerCode, "", 0, 0)
	require.NoError(t, err)
	res := runSSOPGCallback(poolF, start.State)
	users, bindings := ssoPGTenantCounts(f)
	t.Logf("single http=%d code=%d cookies=%d users=%d bindings=%d", res.httpStatus, res.code, res.cookies, users, bindings)
	require.Equal(t, 200, res.httpStatus)
	require.Equal(t, 1, users)
	require.Equal(t, 1, bindings)

	// 并发双回调（maxOpen=1）：按池串行完成，均 200，仍只有 1 用户 1 绑定。
	s2, err := poolF.service.Initiate(poolF.ctx, providerCode, "", 0, 0)
	require.NoError(t, err)
	s3, err := poolF.service.Initiate(poolF.ctx, providerCode, "", 0, 0)
	require.NoError(t, err)
	var (
		wg      sync.WaitGroup
		results = make([]ssoPGCallbackResult, 2)
	)
	wg.Add(2)
	for i, state := range []string{s2.State, s3.State} {
		go func(idx int, st string) {
			defer wg.Done()
			results[idx] = runSSOPGCallback(poolF, st)
		}(i, state)
	}
	wg.Wait()
	users, bindings = ssoPGTenantCounts(f)
	t.Logf("dup http=%d/%d users=%d bindings=%d", results[0].httpStatus, results[1].httpStatus, users, bindings)
	require.Equal(t, 200, results[0].httpStatus)
	require.Equal(t, 200, results[1].httpStatus)
	require.Equal(t, 1, users)
	require.Equal(t, 1, bindings)
}
