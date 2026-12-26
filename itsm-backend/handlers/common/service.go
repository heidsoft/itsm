package common

import (
	"context"
	"errors"
	"fmt"

	domainrole "itsm-backend/domain/role"
	"itsm-backend/ent"
	enttenant "itsm-backend/ent/tenant"
	entuser "itsm-backend/ent/user"
	"itsm-backend/middleware"

	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
)

// ErrLoginTenantRequired 表示用户名在多个租户下各有一个账号，调用方必须指明租户。
// username 的唯一键是 (tenant_id, username)，每个租户都有自己的 admin，
// 未指定租户时无法确定登录对象；此时只能要求消歧，禁止任选一个租户。
var ErrLoginTenantRequired = errors.New("login tenant is required")

// ErrAuthInfrastructure 表示登录链路的数据库基础设施故障（连接断开、驱动报错等）。
// 它必须与「凭证错误」严格区分：后者返回 401 防用户枚举，前者必须返回 503，
// 否则运维会把数据库宕机误判为撞库/输错密码，掩盖真实故障根因（QA-0360）。
var ErrAuthInfrastructure = errors.New("authentication infrastructure unavailable")

// ErrLoginTenantInactive 表示用户所属租户处于非 active 生命周期状态
// （deleted/suspended/expired）。P0-B1 缺陷 C：登录此前不校验租户状态，
// 已删除租户的用户可正常取得 token，凭证有效性与租户生命周期脱钩；
// 业务 API 虽被 TenantMiddleware fail-closed，但不经租户中间件的端点
// （如 /auth/me）仍可读。handler 据此返回 403 可行动文案。
var ErrLoginTenantInactive = errors.New("login tenant is not active")

type Service struct {
	repo      Repository
	jwtSecret string
	logger    *zap.SugaredLogger
	client    *ent.Client // For legacy integrations if needed
}

func NewService(repo Repository, jwtSecret string, logger *zap.SugaredLogger, client *ent.Client) *Service {
	return &Service{
		repo:      repo,
		jwtSecret: jwtSecret,
		logger:    logger,
		client:    client,
	}
}

// Auth

// permissionCodes 返回会话权限码：主角色 + 附加角色，走与 RequirePermission
// 完全相同的加载路径，避免「接口放行但前端隐藏入口」或反向的展示分叉。
func (s *Service) permissionCodes(ctx context.Context, userID, tenantID int, primaryRole string) []string {
	roles := s.effectiveRoles(ctx, userID, tenantID, primaryRole)
	return middleware.EffectivePermissionCodes(ctx, s.client, roles, tenantID)
}

// effectiveRoles 返回用户全部生效角色：主角色 + 附加角色。
// 附加角色过滤规则与 RBACMiddleware 物化上下文时一致（启用、同租户、不可叠加超管），
// 否则会话投影与真实授权面会出现分叉。
func (s *Service) effectiveRoles(ctx context.Context, userID, tenantID int, primaryRole string) []string {
	roles := []string{primaryRole}
	if s.client == nil {
		return roles
	}
	u, err := s.client.User.Query().
		Where(entuser.ID(userID), entuser.TenantID(tenantID)).
		WithRoles().
		Only(ctx)
	if err != nil || u == nil {
		return roles
	}
	for _, r := range u.Edges.Roles {
		if r != nil && r.IsActive && r.TenantID == tenantID && r.Code != domainrole.SuperAdmin {
			roles = append(roles, r.Code)
		}
	}
	return roles
}

func (s *Service) Login(ctx context.Context, username, password string, tenantID int, tenantCode string) (*AuthResult, error) {
	// 租户定位：显式 tenantCode 必须解析成功，解析不到就当凭证错误，
	// 禁止回退到「跨租户按用户名匹配」——那是把拼错的租户名变成越权面。
	if tenantID == 0 && tenantCode != "" {
		t, err := s.client.Tenant.Query().Where(enttenant.CodeEQ(tenantCode)).First(ctx)
		if err != nil {
			// 租户确实不存在（NotFound）属于凭证类失败，保持 401 防枚举；
			// 其余错误（连接断开等驱动故障）是基础设施问题，必须暴露为 503。
			if ent.IsNotFound(err) {
				middleware.RecordLoginAudit(ctx, s.client, 0, tenantID, username, "LOGIN_FAILED", "租户不存在")
				return nil, fmt.Errorf("invalid credentials")
			}
			return nil, fmt.Errorf("%w: resolve tenant: %v", ErrAuthInfrastructure, err)
		}
		tenantID = t.ID
	}

	var u *User
	var entUser *ent.User
	var err error
	if tenantID == 0 {
		// 调用方没给租户：只有当用户名在全库唯一命中时才继续。
		// username 的唯一键已改为 (tenant_id, username)，同名 admin 会跨租户出现，
		// 此时必须让调用方消歧，不能猜一个——猜错就是跨租户登录。
		candidates, cerr := s.client.User.Query().
			Where(entuser.UsernameEQ(username)).
			All(ctx)
		if cerr != nil {
			// All() 的驱动错误不是「用户不存在」，区分开避免把 DB 故障伪装成凭证错误。
			return nil, fmt.Errorf("%w: lookup user by username: %v", ErrAuthInfrastructure, cerr)
		}
		if len(candidates) == 0 {
			middleware.RecordLoginAudit(ctx, s.client, 0, tenantID, username, "LOGIN_FAILED", "用户不存在")
			return nil, fmt.Errorf("invalid credentials")
		}
		if len(candidates) > 1 {
			middleware.RecordLoginAudit(ctx, s.client, 0, tenantID, username, "LOGIN_FAILED", "需要指定租户")
			return nil, ErrLoginTenantRequired
		}
		entUser = candidates[0]
		u = toUserDomain(entUser)
	} else {
		entUser, err = s.client.User.Query().
			Where(entuser.UsernameEQ(username), entuser.TenantID(tenantID)).
			Only(ctx)
		if err != nil {
			// Only() 在查无此人时返回 NotFoundError；其它错误是基础设施故障。
			if ent.IsNotFound(err) {
				middleware.RecordLoginAudit(ctx, s.client, 0, tenantID, username, "LOGIN_FAILED", "用户不存在")
				return nil, fmt.Errorf("invalid credentials")
			}
			return nil, fmt.Errorf("%w: lookup user in tenant: %v", ErrAuthInfrastructure, err)
		}
		u = toUserDomain(entUser)
	}

	// Set msp_role from ent user
	mspRoleStr := string(entUser.MspRole)
	if mspRoleStr != "" {
		u.MSPRole = &mspRoleStr
	}

	// Verify password
	if err := bcrypt.CompareHashAndPassword([]byte(entUser.PasswordHash), []byte(password)); err != nil {
		middleware.RecordLoginAudit(ctx, s.client, 0, entUser.TenantID, username, "LOGIN_FAILED", "密码错误")
		return nil, fmt.Errorf("invalid credentials")
	}

	if !u.Active {
		middleware.RecordLoginAudit(ctx, s.client, 0, entUser.TenantID, username, "LOGIN_FAILED", "账户锁定")
		return nil, fmt.Errorf("user account is inactive")
	}

	// P0-B1 缺陷 C：登录入口校验租户生命周期状态（fail-closed）。
	// 非 active（deleted/suspended/expired）租户的用户一律拒绝签发 token：
	// 与 TenantMiddleware 的运行时 fail-closed 组成完整防线，凭证签发
	// 与租户生命周期不再脱钩。NotFound 与基础设施故障分口径（QA-0360 同源）。
	entTenant, terr := s.client.Tenant.Query().Where(enttenant.ID(entUser.TenantID)).First(ctx)
	if terr != nil {
		if ent.IsNotFound(terr) {
			middleware.RecordLoginAudit(ctx, s.client, 0, entUser.TenantID, username, "LOGIN_FAILED", "租户不存在")
			return nil, fmt.Errorf("invalid credentials")
		}
		return nil, fmt.Errorf("%w: load tenant for lifecycle check: %v", ErrAuthInfrastructure, terr)
	}
	if entTenant.Status != "active" {
		middleware.RecordLoginAudit(ctx, s.client, 0, entUser.TenantID, username, "LOGIN_FAILED", "租户状态:"+entTenant.Status)
		return nil, fmt.Errorf("%w: tenant status %s", ErrLoginTenantInactive, entTenant.Status)
	}

	// 对于 MSP 用户，需要将 MSP 角色转换为 RBAC 角色
	// u.Role 是数据库中存储的 RBAC 角色（MSP 用户的 Role 是 admin）
	// 如果用户有 MSP 角色，则从 MSP 角色映射到正确的 RBAC 角色
	if mspRoleStr != "" {
		if mappedRole := middleware.GetMSPRBACRole(mspRoleStr); mappedRole != "" {
			u.Role = mappedRole
		}
	}

	// Generate tokens
	accessToken, err := middleware.GenerateAccessToken(u.ID, u.Username, u.Role, u.TenantID, s.jwtSecret, middleware.AccessTokenTTL)
	if err != nil {
		return nil, err
	}

	refreshToken, err := middleware.GenerateRefreshToken(u.ID, u.Username, u.Role, u.TenantID, s.jwtSecret, middleware.RefreshTokenTTL)
	if err != nil {
		return nil, err
	}

	// 获取用户权限（主角色 + 附加角色并集，与 RequirePermission 判定口径一致）
	u.Permissions = s.permissionCodes(ctx, entUser.ID, entUser.TenantID, u.Role)
	middleware.RecordLoginAudit(ctx, s.client, entUser.ID, entUser.TenantID, username, "LOGIN_SUCCESS", "")

	return &AuthResult{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		ExpiresIn:    int(middleware.AccessTokenTTL.Seconds()),
		User:         u,
	}, nil
}

func (s *Service) RefreshToken(ctx context.Context, refreshToken string) (*AuthResult, error) {
	claims, err := middleware.ValidateRefreshToken(refreshToken, s.jwtSecret)
	if err != nil {
		return nil, fmt.Errorf("invalid refresh token")
	}
	if claims.ExpiresAt == nil || claims.IssuedAt == nil {
		return nil, fmt.Errorf("invalid refresh token")
	}

	// 吊销状态只有一份真相（middleware 的共享存储）：无 Redis 时退化为进程内存储，
	// 但绝不再静默跳过检查——那会让单副本部署的旧 refresh token 可以无限重放。
	revoked, err := middleware.IsRefreshTokenRevoked(ctx, refreshToken)
	if err != nil {
		s.logger.Errorw("refresh token revocation check failed, deny by default", "user_id", claims.UserID, "error", err)
		return nil, fmt.Errorf("refresh token validation failed")
	}
	if revoked {
		s.logger.Warnw("refresh token replay detected", "user_id", claims.UserID)
		return nil, fmt.Errorf("refresh token has been revoked")
	}

	// 改密/停用/降权后的签发约束同样适用于 refresh token，否则 7 天凭证可以绕过重新登录。
	minIAT, err := middleware.UserTokenMinIssuedAt(ctx, claims.UserID)
	if err != nil {
		s.logger.Errorw("refresh token min issued-at check failed, deny by default", "user_id", claims.UserID, "error", err)
		return nil, fmt.Errorf("refresh token validation failed")
	}
	if !minIAT.IsZero() && claims.IssuedAt.Time.Before(minIAT) {
		s.logger.Warnw("refresh token issued before account change, rejected",
			"user_id", claims.UserID, "issued_at", claims.IssuedAt.Time, "min_issued_at", minIAT)
		return nil, fmt.Errorf("账号信息已变更，请重新登录")
	}

	user, err := s.repo.GetUserByID(ctx, claims.UserID, claims.TenantID)
	if err != nil {
		return nil, fmt.Errorf("user not found")
	}
	if !user.Active {
		return nil, fmt.Errorf("user account is inactive")
	}

	// 原子认领旧 token：并发续签里只有第一个请求能完成 rotation，
	// 第二个即使拿着同一个 token 也只能失败。
	claimed, err := middleware.RevokeRefreshToken(ctx, refreshToken, claims.ExpiresAt.Time)
	if err != nil {
		s.logger.Errorw("failed to revoke old refresh token during rotation", "user_id", user.ID, "error", err)
		return nil, fmt.Errorf("refresh token revocation unavailable")
	}
	if !claimed {
		s.logger.Warnw("refresh token rotation race detected", "user_id", user.ID)
		return nil, fmt.Errorf("refresh token has been revoked")
	}

	// regenerate tokens
	accessToken, err := middleware.GenerateAccessToken(user.ID, user.Username, user.Role, user.TenantID, s.jwtSecret, middleware.AccessTokenTTL)
	if err != nil {
		return nil, err
	}

	newRefresh, err := middleware.GenerateRefreshToken(user.ID, user.Username, user.Role, user.TenantID, s.jwtSecret, middleware.RefreshTokenTTL)
	if err != nil {
		return nil, err
	}

	return &AuthResult{
		AccessToken:  accessToken,
		RefreshToken: newRefresh,
		ExpiresIn:    int(middleware.AccessTokenTTL.Seconds()),
		User:         user,
	}, nil
}

// User Management

// GetUser 获取用户信息（/auth/me 数据源）。
// 前端刷新页面后由 AuthGuard 重建 user，若此处不带 permissions，
// hasPermission 会全部返回 false，导致 Sidebar 管理功能区等权限驱动 UI 消失。
// 权限必须与 RequirePermission 同口径（主角色 + 附加角色并集），
// 否则附加角色能把接口放行，但前端会把对应入口隐藏掉。
func (s *Service) GetUser(ctx context.Context, id int, tenantID int) (*User, error) {
	u, err := s.repo.GetUserByID(ctx, id, tenantID)
	if err != nil {
		return nil, err
	}
	if len(u.Permissions) == 0 {
		u.Permissions = s.permissionCodes(ctx, id, tenantID, u.Role)
	}
	return u, nil
}

func (s *Service) ListUsers(ctx context.Context, tenantID int) ([]*User, error) {
	return s.repo.ListUsers(ctx, tenantID)
}

// Organization Management

func (s *Service) GetDepartment(ctx context.Context, id int, tenantID int) (*Department, error) {
	return s.repo.GetDepartment(ctx, id, tenantID)
}

func (s *Service) GetDepartmentTree(ctx context.Context, tenantID int) ([]*Department, error) {
	return s.repo.GetDepartmentTree(ctx, tenantID)
}

func (s *Service) ListDepartments(ctx context.Context, tenantID int) ([]*Department, error) {
	return s.repo.ListDepartments(ctx, tenantID)
}

func (s *Service) CreateDepartment(ctx context.Context, d *Department) (*Department, error) {
	return s.repo.CreateDepartment(ctx, d)
}

func (s *Service) UpdateDepartment(ctx context.Context, d *Department) (*Department, error) {
	return s.repo.UpdateDepartment(ctx, d)
}

func (s *Service) DeleteDepartment(ctx context.Context, id int, tenantID int) error {
	return s.repo.DeleteDepartment(ctx, id, tenantID)
}

func (s *Service) ListTeams(ctx context.Context, tenantID int, page int, pageSize int, search string) ([]*Team, int, error) {
	return s.repo.ListTeams(ctx, tenantID, page, pageSize, search)
}

func (s *Service) GetTeam(ctx context.Context, id int, tenantID int) (*Team, error) {
	return s.repo.GetTeam(ctx, id, tenantID)
}

func (s *Service) CreateTeam(ctx context.Context, t *Team) (*Team, error) {
	return s.repo.CreateTeam(ctx, t)
}

func (s *Service) UpdateTeam(ctx context.Context, t *Team) (*Team, error) {
	return s.repo.UpdateTeam(ctx, t)
}

func (s *Service) DeleteTeam(ctx context.Context, id int, tenantID int) error {
	return s.repo.DeleteTeam(ctx, id, tenantID)
}

func (s *Service) ListTeamMembers(ctx context.Context, teamID int, tenantID int, page int, pageSize int) ([]*TeamMember, int, error) {
	return s.repo.ListTeamMembers(ctx, teamID, tenantID, page, pageSize)
}

func (s *Service) AddTeamMember(ctx context.Context, teamID int, userID int, tenantID int) error {
	return s.repo.AddTeamMember(ctx, teamID, userID, tenantID)
}

func (s *Service) RemoveTeamMember(ctx context.Context, teamID int, userID int, tenantID int) error {
	return s.repo.RemoveTeamMember(ctx, teamID, userID, tenantID)
}

// Tags

func (s *Service) ListTags(ctx context.Context, tenantID int) ([]*Tag, error) {
	return s.repo.ListTags(ctx, tenantID)
}

func (s *Service) CreateTag(ctx context.Context, t *Tag) (*Tag, error) {
	return s.repo.CreateTag(ctx, t)
}

// Auditing

func (s *Service) LogActivity(ctx context.Context, log *AuditLog) error {
	return s.repo.CreateAuditLog(ctx, log)
}

func (s *Service) GetAuditLogs(ctx context.Context, tenantID int, userID int) ([]*AuditLog, error) {
	return s.repo.ListAuditLogs(ctx, tenantID, userID, 100)
}

// GetUserTenants 获取用户可访问的租户列表。
func (s *Service) GetUserTenants(ctx context.Context, userID int) ([]TenantBrief, error) {
	// 直接使用 ent client 查询用户关联的租户
	user, err := s.client.User.Get(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("user not found: %w", err)
	}

	// 通过 tenant_id 直接查询租户
	tenant, err := s.client.Tenant.Get(ctx, user.TenantID)
	if err != nil {
		return nil, fmt.Errorf("failed to get tenant: %w", err)
	}

	return []TenantBrief{{
		ID:     tenant.ID,
		Name:   tenant.Name,
		Code:   tenant.Code,
		Type:   string(tenant.Type),
		Status: tenant.Status,
	}}, nil
}

// GetSession 组装「当前会话」的唯一后端真相。
// 身份与权限复用 GetUser，避免前端再拼第二个探活请求；accessExpiresIn 由调用方
// 从已认证 token 的服务端签发时间给出，禁止前端用浏览器时钟推算。
func (s *Service) GetSession(ctx context.Context, userID int, tenantID int, accessExpiresIn int) (*SessionResponse, error) {
	u, err := s.GetUser(ctx, userID, tenantID)
	if err != nil {
		return nil, err
	}
	tenants, err := s.GetUserTenants(ctx, userID)
	if err != nil {
		return nil, err
	}
	return &SessionResponse{
		User:      u,
		Tenants:   tenants,
		ExpiresIn: accessExpiresIn,
	}, nil
}
