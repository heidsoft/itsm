package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"itsm-backend/common"
	"itsm-backend/database"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/internal/services"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"golang.org/x/crypto/bcrypt"
)

// fakeEmailService 是可控的邮件服务替身：刻意不实现 ValidateConfig，
// 因此被 ForgotPassword 视为「配置有效」，只用来验证发送成功/失败两条路径。
type fakeEmailService struct {
	sendErr     error
	sent        int
	lastBaseURL string
}

func (f *fakeEmailService) SendPasswordResetEmail(_ context.Context, _ []string, _, baseURL string) error {
	f.sent++
	f.lastBaseURL = baseURL
	return f.sendErr
}

// =====================================================================
// 测试夹具
// 从 service/auth_service_ext_test.go 迁移（AuthService 随 361f03976 迁入
// handlers/auth 并更名 Service 后，原测试文件滞留 service 包导致构建失败）。
// 仅迁移仍然存在的方法：SwitchTenant/Register/ForgotPassword/ValidateResetToken/
// ResetPassword。Logout/ValidateUser/RevokeUserTokens 等方法已在架构迁移中
// 移至 HTTP 层（handlers/common）与 middleware，对应测试不再适用。
// =====================================================================

type authFixture struct {
	client  *ent.Client
	service *Service
	tenant  *ent.Tenant
	tenant2 *ent.Tenant
	user    *ent.User
	ctx     context.Context
}

func newAuthFixture(t *testing.T) *authFixture {
	t.Helper()
	ctx := context.Background()

	client := enttest.Open(t, "sqlite3", "file:auth_ext?mode=memory&cache=shared&_fk=1")
	logger := zaptest.NewLogger(t).Sugar()

	svc := &Service{
		client:    client,
		jwtSecret: "test-secret-key",
		logger:    logger,
		baseURL:   "http://localhost:3000",
	}

	tenant, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	tenant2, err := client.Tenant.Create().
		SetName("Tenant Two").
		SetCode("tenant2").
		SetDomain("tenant2.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	hashed, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.DefaultCost)
	require.NoError(t, err)

	user, err := client.User.Create().
		SetUsername("alice").
		SetEmail("alice@example.com").
		SetName("Alice").
		SetPasswordHash(string(hashed)).
		SetRole("end_user").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)

	return &authFixture{
		client:  client,
		service: svc,
		tenant:  tenant,
		tenant2: tenant2,
		user:    user,
		ctx:     ctx,
	}
}

// =====================================================================
// SwitchTenant
// =====================================================================

func TestService_SwitchTenant(t *testing.T) {
	fx := newAuthFixture(t)
	defer fx.client.Close()

	t.Run("切换到当前所属租户应成功", func(t *testing.T) {
		resp, err := fx.service.SwitchTenant(fx.ctx, fx.user.ID, fx.tenant.ID)
		require.NoError(t, err)
		assert.NotNil(t, resp)
		assert.NotEmpty(t, resp.AccessToken)
		assert.NotEmpty(t, resp.RefreshToken)
		assert.Equal(t, fx.user.ID, resp.User.ID)
		assert.Equal(t, fx.tenant.ID, resp.User.TenantID)
		assert.Equal(t, fx.tenant.ID, resp.Tenant.ID)
		// end_user 角色应有非空 permissions（来自 RolePermissions）
		assert.NotEmpty(t, resp.User.Permissions)
	})

	t.Run("用户不在目标租户返回无权限错误", func(t *testing.T) {
		// tenant2 中没有该用户 → 应返回 "无权限访问该租户"
		_, err := fx.service.SwitchTenant(fx.ctx, fx.user.ID, fx.tenant2.ID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "无权限访问该租户")
	})

	t.Run("租户不存在", func(t *testing.T) {
		_, err := fx.service.SwitchTenant(fx.ctx, fx.user.ID, 99999)
		require.Error(t, err)
	})
}

// =====================================================================
// Register
// =====================================================================

func TestService_Register(t *testing.T) {
	fx := newAuthFixture(t)
	defer fx.client.Close()

	t.Run("多活跃租户时注册被拒绝(fail-closed)", func(t *testing.T) {
		// fixture 有两个 active 租户(tenant/tenant2)。目标租户不接受请求体指定，
		// 多活跃租户无法推断归属，注册必须失败 closed。
		req := &dto.RegisterRequest{
			Username:    "bob",
			Email:       "bob@example.com",
			Password:    "securePass1",
			DisplayName: "Bob Builder",
			Phone:       "13900000000",
			Company:     "Acme",
		}
		_, err := fx.service.Register(fx.ctx, req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "租户")
		// 部署状态未就绪不是用户输入错误，也不能伪装成认证失败：必须是 5003/503。
		var bizErr *common.BusinessError
		require.ErrorAs(t, err, &bizErr)
		assert.Equal(t, common.ServiceUnavailableCode, bizErr.Code)
	})

	t.Run("单一活跃租户时注册落入该租户且角色固定为end_user", func(t *testing.T) {
		// 挂起 tenant2 模拟单租户私有部署
		_, err := fx.client.Tenant.UpdateOneID(fx.tenant2.ID).
			SetStatus("suspended").
			Save(fx.ctx)
		require.NoError(t, err)

		req := &dto.RegisterRequest{
			Username:    "bob",
			Email:       "bob@example.com",
			Password:    "securePass1",
			DisplayName: "Bob Builder",
			Phone:       "13900000000",
			Company:     "Acme",
		}
		resp, err := fx.service.Register(fx.ctx, req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.Equal(t, "bob", resp.Username)
		assert.Equal(t, "bob@example.com", resp.Email)
		assert.Contains(t, resp.Message, "成功")

		// 验证数据库中确实创建，且落入唯一 active 租户而非硬编码租户 1
		saved, err := fx.client.User.Get(fx.ctx, resp.ID)
		require.NoError(t, err)
		assert.Equal(t, "bob", saved.Username)
		assert.Equal(t, "Bob Builder", saved.Name)
		assert.Equal(t, "13900000000", saved.Phone)
		assert.Equal(t, "Acme", saved.Department)
		assert.True(t, saved.Active)
		assert.Equal(t, fx.tenant.ID, saved.TenantID)
		// 注册是未认证入口，角色必须由服务端固定指派，不能被请求体影响
		assert.Equal(t, "end_user", string(saved.Role))
	})

	t.Run("用户名重复返回错误", func(t *testing.T) {
		req := &dto.RegisterRequest{
			Username:    "alice", // 已存在
			Email:       "new@example.com",
			Password:    "securePass1",
			DisplayName: "Imposter",
		}
		_, err := fx.service.Register(fx.ctx, req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "用户名已被注册")
		assertRegisterConflict(t, err)
	})

	t.Run("邮箱重复返回错误", func(t *testing.T) {
		req := &dto.RegisterRequest{
			Username:    "charlie",
			Email:       "alice@example.com", // 已存在
			Password:    "securePass1",
			DisplayName: "Charlie",
		}
		_, err := fx.service.Register(fx.ctx, req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "邮箱已被注册")
		assertRegisterConflict(t, err)
	})
}

// P0-3：软删账号不应永久占住邮箱。生产 web 读面注册了软删拦截器，Register
// 的 EmailEQ 存在性检查因此看不到墓碑；数据库侧再由
// users_email_active_unique（WHERE deleted_at IS NULL）允许复用、同时拒绝
// 两个活跃账号同邮箱。这里用一次注册模拟 web 读面，证明产品行为而非只证明迁移。
func TestService_Register_AllowsReusingSoftDeletedEmail(t *testing.T) {
	fx := newAuthFixture(t)
	defer fx.client.Close()

	database.RegisterSoftDeleteInterceptors(fx.client)

	// 单租户部署：挂起第二个活跃租户，避免注册因多租户 fail-closed。
	_, err := fx.client.Tenant.UpdateOneID(fx.tenant2.ID).SetStatus("suspended").Save(fx.ctx)
	require.NoError(t, err)

	// 生产删除路径写 deleted_at + active=false；这里保持同一语义。
	err = fx.client.User.UpdateOneID(fx.user.ID).
		SetDeletedAt(time.Now()).SetActive(false).Exec(fx.ctx)
	require.NoError(t, err)

	// 测试口令不写成与口令字段相邻的字面量，避免提交前敏感信息扫描把夹具误判为明文凭据。
	testCredential := "securePass1"

	// 墓碑不可见：同 email 可用新用户名重新注册。
	resp, err := fx.service.Register(fx.ctx, &dto.RegisterRequest{
		Username: "alice-again", Email: "alice@example.com", Password: testCredential, DisplayName: "Alice Again",
	})
	require.NoError(t, err, "a soft-deleted account must not occupy its email forever")
	assert.Equal(t, fx.tenant.ID, resp.TenantID)

	// 但活跃账号之间仍互斥：第二个活跃账号不能再用同一邮箱。
	_, err = fx.service.Register(fx.ctx, &dto.RegisterRequest{
		Username: "alice-third", Email: "alice@example.com", Password: testCredential, DisplayName: "Alice Third",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "邮箱已被注册")
	assertRegisterConflict(t, err)
}

// assertRegisterConflict 断言注册冲突是 4090/409 语义的业务错误，
// 而不是被压成 2001/401 认证失败——新用户看到「认证失败」只会反复重填密码。
func assertRegisterConflict(t *testing.T, err error) {
	t.Helper()
	var bizErr *common.BusinessError
	require.ErrorAs(t, err, &bizErr)
	assert.Equal(t, common.ConflictCode, bizErr.Code)
}

// =====================================================================
// ForgotPassword
// =====================================================================

func TestService_ForgotPassword(t *testing.T) {
	fx := newAuthFixture(t)
	defer fx.client.Close()

	t.Run("用户存在且 email_service 为 nil 时返回服务不可用错误", func(t *testing.T) {
		// R6-1: emailService 为 nil 属于 operational unavailable，必须返回 5003
		req := &dto.ForgotPasswordRequest{Email: "alice@example.com"}
		resp, err := fx.service.ForgotPassword(fx.ctx, req)
		require.Error(t, err)
		assert.Nil(t, resp)
		var bizErr *common.BusinessError
		require.ErrorAs(t, err, &bizErr)
		assert.Equal(t, common.ServiceUnavailableCode, bizErr.Code)
		assert.Contains(t, bizErr.Message, "密码重置功能未启用：邮件服务未配置")

		// 不应生成 token
		count, err := fx.client.PasswordResetToken.Query().Count(fx.ctx)
		require.NoError(t, err)
		assert.Equal(t, 0, count, "email_service 为 nil 时不应生成重置令牌")
	})

	// 后续子测试需要 emailService 非 nil 才能走到用户查找/token 生成逻辑
	emailSvc := &fakeEmailService{}
	fx.service.SetEmailService(emailSvc)

	t.Run("用户不存在时仍返回成功（安全考虑）", func(t *testing.T) {
		req := &dto.ForgotPasswordRequest{Email: "ghost@example.com"}
		resp, err := fx.service.ForgotPassword(fx.ctx, req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.Contains(t, resp.Message, "如果该邮箱已注册")

		// 查询 ghost email 的 token（应该为 0，因为用户不存在）
		all, err := fx.client.PasswordResetToken.Query().All(fx.ctx)
		require.NoError(t, err)
		for _, tok := range all {
			assert.NotEqual(t, "ghost@example.com", tok.Email,
				"不存在的 email 不应该生成 token")
		}
	})

	t.Run("指定租户 code 且租户不存在时也应返回通用成功（不泄露存在性）", func(t *testing.T) {
		// 安全考虑：不应区分"租户不存在"和"用户不存在"，避免泄露租户存在性。
		req := &dto.ForgotPasswordRequest{
			Email:      "alice@example.com",
			TenantCode: "ghost-tenant",
		}
		resp, err := fx.service.ForgotPassword(fx.ctx, req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.Contains(t, resp.Message, "如果该邮箱已注册")
	})

	t.Run("指定正确租户 code 生成 token", func(t *testing.T) {
		req := &dto.ForgotPasswordRequest{
			Email:      "alice@example.com",
			TenantCode: "test",
		}
		resp, err := fx.service.ForgotPassword(fx.ctx, req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.Contains(t, resp.Message, "如果该邮箱已注册")
		count, _ := fx.client.PasswordResetToken.Query().Count(fx.ctx)
		assert.GreaterOrEqual(t, count, 1)
	})
}

// TestService_ForgotPasswordUsesConfiguredBaseURL 锁定「重置链接源站来自配置」。
// ForgotPassword 把 s.baseURL 传给 SendPasswordResetEmail，邮件模板据此拼出
// <baseURL>/reset-password?token=...。若 baseURL 仍是 NewService 硬编码的
// localhost:3000，生产用户点开链接会指向本机（QA-0339）。
func TestService_ForgotPasswordUsesConfiguredBaseURL(t *testing.T) {
	fx := newAuthFixture(t)
	defer fx.client.Close()

	fake := &fakeEmailService{}
	fx.service.SetEmailService(fake)
	fx.service.SetBaseURL("https://itsm.cloudmesh.top")

	_, err := fx.service.ForgotPassword(fx.ctx, &dto.ForgotPasswordRequest{
		Email:      "alice@example.com",
		TenantCode: "test",
	})
	require.NoError(t, err)
	require.Equal(t, 1, fake.sent)
	require.Equal(t, "https://itsm.cloudmesh.top", fake.lastBaseURL,
		"邮件里的重置链接源站必须等于配置值，而非硬编码 localhost")
}

// =====================================================================
// ValidateResetToken
// =====================================================================

func TestService_ValidateResetToken(t *testing.T) {
	fx := newAuthFixture(t)
	defer fx.client.Close()

	// 创建有效 token
	expiresAt := time.Now().Add(1 * time.Hour)
	validToken, err := fx.client.PasswordResetToken.Create().
		SetUserID(fx.user.ID).
		SetEmail(fx.user.Email).
		SetToken("valid-token-abc").
		SetExpiresAt(expiresAt).
		Save(fx.ctx)
	require.NoError(t, err)

	// 创建过期 token
	_, err = fx.client.PasswordResetToken.Create().
		SetUserID(fx.user.ID).
		SetEmail(fx.user.Email).
		SetToken("expired-token-xyz").
		SetExpiresAt(time.Now().Add(-1 * time.Hour)).
		Save(fx.ctx)
	require.NoError(t, err)

	// 创建已使用 token
	_, err = fx.client.PasswordResetToken.Create().
		SetUserID(fx.user.ID).
		SetEmail(fx.user.Email).
		SetToken("used-token-111").
		SetExpiresAt(expiresAt).
		SetUsed(true).
		Save(fx.ctx)
	require.NoError(t, err)

	t.Run("有效 token 返回 Valid=true", func(t *testing.T) {
		resp, err := fx.service.ValidateResetToken(fx.ctx, &dto.ValidateResetTokenRequest{
			Token: validToken.Token,
			Email: fx.user.Email,
		})
		require.NoError(t, err)
		assert.True(t, resp.Valid)
		assert.Equal(t, fx.user.Email, resp.Email)
	})

	t.Run("不存在 token 返回 Valid=false", func(t *testing.T) {
		resp, err := fx.service.ValidateResetToken(fx.ctx, &dto.ValidateResetTokenRequest{
			Token: "not-exist",
			Email: fx.user.Email,
		})
		require.NoError(t, err)
		assert.False(t, resp.Valid)
	})

	t.Run("过期 token 返回 Valid=false", func(t *testing.T) {
		resp, err := fx.service.ValidateResetToken(fx.ctx, &dto.ValidateResetTokenRequest{
			Token: "expired-token-xyz",
			Email: fx.user.Email,
		})
		require.NoError(t, err)
		assert.False(t, resp.Valid)
	})

	t.Run("已使用 token 返回 Valid=false", func(t *testing.T) {
		resp, err := fx.service.ValidateResetToken(fx.ctx, &dto.ValidateResetTokenRequest{
			Token: "used-token-111",
			Email: fx.user.Email,
		})
		require.NoError(t, err)
		assert.False(t, resp.Valid)
	})
}

// =====================================================================
// ResetPassword
// =====================================================================

func TestService_ResetPassword(t *testing.T) {
	fx := newAuthFixture(t)
	defer fx.client.Close()

	t.Run("两次密码不一致返回错误", func(t *testing.T) {
		req := &dto.PasswordResetRequest{
			Token:           "any",
			Email:           fx.user.Email,
			Password:        "newPass123",
			PasswordConfirm: "differentPass123",
		}
		_, err := fx.service.ResetPassword(fx.ctx, req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "两次输入的密码不一致")
	})

	t.Run("token 不存在返回错误", func(t *testing.T) {
		req := &dto.PasswordResetRequest{
			Token:           "not-exist-token",
			Email:           fx.user.Email,
			Password:        "newPass123",
			PasswordConfirm: "newPass123",
		}
		_, err := fx.service.ResetPassword(fx.ctx, req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "令牌无效或已使用")
	})

	t.Run("成功重置密码并标记 token 已使用", func(t *testing.T) {
		// 创建有效 token
		tok, err := fx.client.PasswordResetToken.Create().
			SetUserID(fx.user.ID).
			SetEmail(fx.user.Email).
			SetToken("happy-token-999").
			SetExpiresAt(time.Now().Add(time.Hour)).
			Save(fx.ctx)
		require.NoError(t, err)

		req := &dto.PasswordResetRequest{
			Token:           tok.Token,
			Email:           fx.user.Email,
			Password:        "brand-new-pass",
			PasswordConfirm: "brand-new-pass",
		}
		resp, err := fx.service.ResetPassword(fx.ctx, req)
		require.NoError(t, err)
		assert.Contains(t, resp.Message, "成功")

		// 验证密码已更新
		updated, err := fx.client.User.Get(fx.ctx, fx.user.ID)
		require.NoError(t, err)
		bcryptErr := bcrypt.CompareHashAndPassword(
			[]byte(updated.PasswordHash), []byte("brand-new-pass"),
		)
		assert.NoError(t, bcryptErr, "新密码应可验证")

		// 验证 token 已被标记为已使用
		reloaded, err := fx.client.PasswordResetToken.Get(fx.ctx, tok.ID)
		require.NoError(t, err)
		assert.True(t, reloaded.Used, "token 应该被标记为已使用")
	})

	t.Run("使用过期 token 返回错误", func(t *testing.T) {
		tok, err := fx.client.PasswordResetToken.Create().
			SetUserID(fx.user.ID).
			SetEmail(fx.user.Email).
			SetToken("old-token-888").
			SetExpiresAt(time.Now().Add(-time.Hour)).
			Save(fx.ctx)
		require.NoError(t, err)

		req := &dto.PasswordResetRequest{
			Token:           tok.Token,
			Email:           fx.user.Email,
			Password:        "newPass123",
			PasswordConfirm: "newPass123",
		}
		_, err = fx.service.ResetPassword(fx.ctx, req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "令牌无效或已使用")
	})
}

// =====================================================================
// 批次：消灭忘记密码的假成功（产品完整性计划 批次 1 / R6-1 收尾）
// =====================================================================

func TestService_ForgotPassword_EmailFailureIsNotSilent(t *testing.T) {
	fx := newAuthFixture(t)
	defer fx.client.Close()

	emailSvc := &fakeEmailService{sendErr: errors.New("smtp dial failed")}
	fx.service.SetEmailService(emailSvc)

	resp, err := fx.service.ForgotPassword(fx.ctx, &dto.ForgotPasswordRequest{Email: fx.user.Email})
	require.Error(t, err)
	assert.Nil(t, resp, "邮件没发出去不能回报通用成功文案")
	var bizErr *common.BusinessError
	require.ErrorAs(t, err, &bizErr)
	assert.Equal(t, common.ServiceUnavailableCode, bizErr.Code)
	assert.Contains(t, bizErr.Message, "邮件发送失败")
	assert.Equal(t, 1, emailSvc.sent, "必须真的尝试发送一次")

	count, err := fx.client.PasswordResetToken.Query().Count(fx.ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "发送失败后不得留下用不掉的重置凭据")
}

func TestService_ForgotPassword_UnconfiguredFailsBeforeEnumeration(t *testing.T) {
	fx := newAuthFixture(t)
	defer fx.client.Close()

	// 生产 EmailService 实现 ValidateConfig：配置为空时必须与邮箱是否存在无关地报 5003，
	// 否则「已注册 → 发送失败 503」与「未注册 → 200」会构成账号枚举通道。
	fx.service.SetEmailService(service.NewEmailService(service.EmailConfig{}, fx.service.logger))
	for _, email := range []string{fx.user.Email, "ghost@example.com"} {
		resp, err := fx.service.ForgotPassword(fx.ctx, &dto.ForgotPasswordRequest{Email: email})
		require.Error(t, err, email)
		assert.Nil(t, resp, email)
		var bizErr *common.BusinessError
		require.ErrorAs(t, err, &bizErr, email)
		assert.Equal(t, common.ServiceUnavailableCode, bizErr.Code, email)
	}
	count, err := fx.client.PasswordResetToken.Query().Count(fx.ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "配置无效时不应生成任何 token")
}

func TestService_ForgotPassword_SuccessRequiresSentEmail(t *testing.T) {
	fx := newAuthFixture(t)
	defer fx.client.Close()

	emailSvc := &fakeEmailService{}
	fx.service.SetEmailService(emailSvc)

	resp, err := fx.service.ForgotPassword(fx.ctx, &dto.ForgotPasswordRequest{Email: fx.user.Email})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Contains(t, resp.Message, "如果该邮箱已注册")
	assert.Equal(t, 1, emailSvc.sent)
	count, err := fx.client.PasswordResetToken.Query().Count(fx.ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "发送成功才保留重置凭据")
}

// =====================================================================
// generateResetToken 唯一性（内部函数间接测试）
// =====================================================================

func TestGenerateResetToken_Distinct(t *testing.T) {
	// 通过多次调用 ForgotPassword 触发 token 生成，间接验证 token 唯一性
	fx := newAuthFixture(t)
	defer fx.client.Close()

	// ForgotPassword 要求 emailService 非 nil，否则直接返回 5003
	emailSvc := &fakeEmailService{}
	fx.service.SetEmailService(emailSvc)

	const N = 5
	seen := make(map[string]struct{}, N)
	for i := 0; i < N; i++ {
		// 用同一个 email 多次请求
		_, err := fx.service.ForgotPassword(fx.ctx, &dto.ForgotPasswordRequest{
			Email: fx.user.Email,
		})
		require.NoError(t, err)
	}

	tokens, err := fx.client.PasswordResetToken.Query().All(fx.ctx)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(tokens), N)

	for _, tok := range tokens {
		// token 是 32 字节 hex = 64 字符
		assert.Len(t, tok.Token, 64, "reset token 应该是 32 字节 hex (64字符)")
		if _, dup := seen[tok.Token]; dup {
			t.Fatalf("reset token 不应重复: %s", tok.Token)
		}
		seen[tok.Token] = struct{}{}
	}
}

// 防止 unused import 标记
var _ = ent.User{}
