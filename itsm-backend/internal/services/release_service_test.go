package service

import (
	"context"
	"testing"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	entrelease "itsm-backend/ent/release"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func TestReleaseService_CreateRelease(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	releaseService := NewReleaseService(client, logger)

	ctx := context.Background()

	// 创建测试租户
	testTenant, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	// 创建测试用户
	testUser, err := client.User.Create().
		SetUsername("testuser").
		SetEmail("test@example.com").
		SetName("Test User").
		SetPasswordHash("hashedpassword").
		SetRole("admin").
		SetActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	tests := []struct {
		name          string
		request       *dto.CreateReleaseRequest
		tenantID      int
		createdBy     int
		expectedError bool
	}{
		{
			// release_number 现由服务端生成（避免越权/冲突编号），不信任
			// 客户端传入值。故创建成功的断言改为"服务端生成了 REL- 前缀的编号"，
			// 客户传入的 ReleaseNumber 被安全忽略。
			name: "成功创建发布",
			request: &dto.CreateReleaseRequest{
				ReleaseNumber: "REL-20260222-001", // 客户端输入，服务端忽略
				Title:         "测试发布",
				Description:   "这是一个测试发布",
				Type:          "minor",
				Environment:   "staging",
				Severity:      "medium",
			},
			tenantID:      testTenant.ID,
			createdBy:     testUser.ID,
			expectedError: false,
		},
		{
			// 旧实期望客户端必须提供非空 ReleaseNumber，否则报错。
			// 新实服务端总是生成编号，客户端传空也是合法的（服务端会填上）。
			name: "发布编号为空（由服务端自动生成）",
			request: &dto.CreateReleaseRequest{
				ReleaseNumber: "",
				Title:         "测试发布",
			},
			tenantID:      testTenant.ID,
			createdBy:     testUser.ID,
			expectedError: false,
		},
		{
			name: "标题为空",
			request: &dto.CreateReleaseRequest{
				ReleaseNumber: "REL-001",
				Title:         "",
			},
			tenantID:      testTenant.ID,
			createdBy:     testUser.ID,
			expectedError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			release, err := releaseService.CreateRelease(ctx, tt.request, tt.createdBy, tt.tenantID)

			if tt.expectedError {
				assert.Error(t, err)
				assert.Nil(t, release)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, release)
				assert.Equal(t, tt.request.Title, release.Title)
				// release_number 由服务端生成，不信任客户端输入。
				// 断言仅校验"服务端生成的编号符合 REL-YYYYMMDD- 格式契约"，不再
				// 硬编码某个具体值，也不再与请求中的 ReleaseNumber 字段强比对。
				assert.Regexp(t, `^REL-\d{8}-[A-Za-z0-9]+$`, release.ReleaseNumber,
					"服务端应该生成 REL-YYYYMMDD-token 格式的发布编号")
				assert.NotEqual(t, "", release.ReleaseNumber, "服务端不应返回空 release_number")
			}
		})
	}
}

func TestReleaseService_GetReleaseByID(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	releaseService := NewReleaseService(client, logger)

	ctx := context.Background()

	// 创建测试数据
	testTenant, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	testUser, err := client.User.Create().
		SetUsername("testuser").
		SetEmail("test@example.com").
		SetName("Test User").
		SetPasswordHash("hashedpassword").
		SetRole("admin").
		SetActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// 创建测试发布
	release, err := releaseService.CreateRelease(ctx, &dto.CreateReleaseRequest{
		ReleaseNumber: "REL-001", // 客户端输入，服务端忽略
		Title:         "测试发布",
		Type:          "minor",
	}, testUser.ID, testTenant.ID)
	require.NoError(t, err)
	require.NotEmpty(t, release.ReleaseNumber, "服务端应生成 release_number")
	originalNumber := release.ReleaseNumber

	// 测试获取发布
	t.Run("获取存在的发布", func(t *testing.T) {
		result, err := releaseService.GetReleaseByID(ctx, release.ID, testTenant.ID)
		assert.NoError(t, err)
		assert.NotNil(t, result)
		// 服务端生成的 release_number 不应与客户端传入值强绑定。
		// 断言该编号与创建响应一致，并符合 REL-YYYYMMDD-token 格式。
		assert.Equal(t, originalNumber, result.ReleaseNumber,
			"重复获取同一发布的 release_number 应稳定")
		assert.Regexp(t, `^REL-\d{8}-[A-Za-z0-9]+$`, result.ReleaseNumber)
	})

	// 测试获取不存在的发布
	t.Run("获取不存在的发布", func(t *testing.T) {
		result, err := releaseService.GetReleaseByID(ctx, 9999, testTenant.ID)
		assert.NoError(t, err)
		assert.Nil(t, result)
	})
}

func TestReleaseService_UpdateReleaseStatus(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	releaseService := NewReleaseService(client, logger)

	ctx := context.Background()

	// 创建测试数据
	testTenant, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	testUser, err := client.User.Create().
		SetUsername("testuser").
		SetEmail("test@example.com").
		SetName("Test User").
		SetPasswordHash("hashedpassword").
		SetRole("admin").
		SetActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// 创建测试发布
	release, err := releaseService.CreateRelease(ctx, &dto.CreateReleaseRequest{
		ReleaseNumber: "REL-001",
		Title:         "测试发布",
		Type:          "minor",
	}, testUser.ID, testTenant.ID)
	require.NoError(t, err)

	// 测试更新状态
	// draft→scheduled 是审批等效动作，只能经 ApplyReleaseApproval（release:approve）发生；
	// UpdateReleaseStatus（release:write）直达会让持 write 权限的人绕过审批门禁。
	t.Run("draft->scheduled 经 status 路由被拒绝（须走审批）", func(t *testing.T) {
		result, err := releaseService.UpdateReleaseStatus(ctx, release.ID, testTenant.ID, "scheduled", testUser.ID, "admin")
		assert.Error(t, err)
		assert.Nil(t, result)
		rel, qErr := client.Release.Get(ctx, release.ID)
		require.NoError(t, qErr)
		assert.Equal(t, entrelease.StatusDraft, rel.Status)
	})

	t.Run("draft->cancelled 允许（write 可取消草稿）", func(t *testing.T) {
		result, err := releaseService.UpdateReleaseStatus(ctx, release.ID, testTenant.ID, "cancelled", testUser.ID, "admin")
		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.Equal(t, "cancelled", result.Status)
		// 复位为 draft 以便后续链路测试
		_, _ = client.Release.UpdateOneID(release.ID).SetStatus("draft").Save(ctx)
	})

	// scheduled / in-progress / completed 链路：先直接置 scheduled 作为"已审批"基线
	t.Run("scheduled->in-progress", func(t *testing.T) {
		_, _ = client.Release.UpdateOneID(release.ID).SetStatus("scheduled").Save(ctx)
		result, err := releaseService.UpdateReleaseStatus(ctx, release.ID, testTenant.ID, "in-progress", testUser.ID, "admin")
		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.Equal(t, "in-progress", result.Status)
	})

	t.Run("in-progress->completed", func(t *testing.T) {
		result, err := releaseService.UpdateReleaseStatus(ctx, release.ID, testTenant.ID, "completed", testUser.ID, "admin")
		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.Equal(t, "completed", result.Status)
		assert.NotNil(t, result.ActualReleaseDate)
	})
}

// TestReleaseService_RollbackRequiresDedicatedEntry 锁定回滚的特权性。
//
// 2026-12-15 codex 审计 P1-02：通用 UpdateReleaseStatus（PUT /releases/:id/status，
// 仅 release:write）此前允许 rolled_back 目标，于是持 release:write 的人能绕开
// release:rollback 权限门禁、且不填回滚原因就完成回滚——回滚是留痕要求最高的动作。
// 现在：通用入口一律拒绝 rolled_back；回滚只能走 RollbackRelease（专用端点，
// 已过 release:rollback RBAC 与必填原因校验）。
func TestReleaseService_RollbackRequiresDedicatedEntry(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	releaseService := NewReleaseService(client, logger)
	ctx := context.Background()

	testTenant, err := client.Tenant.Create().
		SetName("Rollback Tenant").SetCode("rb").SetDomain("rb.com").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	testUser, err := client.User.Create().
		SetUsername("rbuser").SetEmail("rb@example.com").SetName("RB User").
		SetPasswordHash("hashedpassword").SetRole("admin").SetActive(true).
		SetTenantID(testTenant.ID).Save(ctx)
	require.NoError(t, err)

	release, err := releaseService.CreateRelease(ctx, &dto.CreateReleaseRequest{
		ReleaseNumber: "REL-RB-001", Title: "回滚测试发布", Type: "minor",
	}, testUser.ID, testTenant.ID)
	require.NoError(t, err)

	t.Run("通用状态入口拒绝 rolled_back（即便调用者是 owner）", func(t *testing.T) {
		_, _ = client.Release.UpdateOneID(release.ID).SetStatus("in-progress").Save(ctx)
		result, err := releaseService.UpdateReleaseStatus(ctx, release.ID, testTenant.ID, "rolled_back", testUser.ID, "admin")
		require.Error(t, err, "通用入口不得执行回滚")
		assert.Nil(t, result)
		var appErr *common.AppError
		require.ErrorAs(t, err, &appErr)
		assert.Equal(t, common.ErrCodeForbidden, appErr.Code)
		rel, qErr := client.Release.Get(ctx, release.ID)
		require.NoError(t, qErr)
		assert.Equal(t, entrelease.StatusInProgress, rel.Status, "被拒后状态必须未被改动")
	})

	t.Run("专用回滚接口要求非空原因", func(t *testing.T) {
		result, err := releaseService.RollbackRelease(ctx, release.ID, testTenant.ID, testUser.ID, "admin", "   ")
		require.Error(t, err, "回滚原因不得为空")
		assert.Nil(t, result)
		rel, qErr := client.Release.Get(ctx, release.ID)
		require.NoError(t, qErr)
		assert.Equal(t, entrelease.StatusInProgress, rel.Status)
	})

	t.Run("专用回滚接口正常回滚", func(t *testing.T) {
		result, err := releaseService.RollbackRelease(ctx, release.ID, testTenant.ID, testUser.ID, "admin", "发布后出现严重缺陷，需回滚")
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, "rolled_back", result.Status)
	})
}

func TestReleaseService_GetReleaseStats(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	releaseService := NewReleaseService(client, logger)

	ctx := context.Background()

	// 创建测试数据
	testTenant, err := client.Tenant.Create().
		SetName("Test Tenant").
		SetCode("test").
		SetDomain("test.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	testUser, err := client.User.Create().
		SetUsername("testuser").
		SetEmail("test@example.com").
		SetName("Test User").
		SetPasswordHash("hashedpassword").
		SetRole("admin").
		SetActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// 创建多个测试发布
	_, _ = releaseService.CreateRelease(ctx, &dto.CreateReleaseRequest{
		ReleaseNumber: "REL-001",
		Title:         "发布1",
		Type:          "minor",
	}, testUser.ID, testTenant.ID)

	_, _ = releaseService.CreateRelease(ctx, &dto.CreateReleaseRequest{
		ReleaseNumber: "REL-002",
		Title:         "发布2",
		Type:          "patch",
	}, testUser.ID, testTenant.ID)

	// 测试获取统计
	stats, err := releaseService.GetReleaseStats(ctx, testTenant.ID)
	assert.NoError(t, err)
	assert.NotNil(t, stats)
	assert.Equal(t, 2, stats.Total)
	assert.Equal(t, 2, stats.Draft)
}

// TestReleaseService_WritePath_RowLevelGuard 锁定 DataScope 行级写守卫（#27 release
// 域补齐）：UpdateRelease / UpdateReleaseStatus / DeleteRelease 三写路径对非 owner
// 普通角色一律 403 Forbidden AppError；owner / 受理人（OwnerID）/ admin-like 角色放行；
// DELETE 幂等语义保留（查不到 = 成功）。
// 测试角色遵循 E2E 铁律：agent 在 users.role 枚举内且不在 IsAdminLike 词表
// （manager 会被守卫放行，不能用作 403 受试者；it_admin 不是 users.role 枚举值）。
func TestReleaseService_WritePath_RowLevelGuard(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()

	logger := zaptest.NewLogger(t).Sugar()
	releaseService := NewReleaseService(client, logger)

	ctx := context.Background()

	testTenant, err := client.Tenant.Create().
		SetName("Guard Tenant").
		SetCode("guard").
		SetDomain("guard.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	// owner（创建人）
	owner, err := client.User.Create().
		SetUsername("owner1").
		SetEmail("owner@example.com").
		SetName("Owner User").
		SetPasswordHash("hashedpassword").
		SetRole("agent").
		SetActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// assignee（被 OwnerID 指派的人）
	assignee, err := client.User.Create().
		SetUsername("assignee1").
		SetEmail("assignee@example.com").
		SetName("Assignee User").
		SetPasswordHash("hashedpassword").
		SetRole("agent").
		SetActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	// 同租户非 owner 普通角色（RBAC 有 release:write，但既非 owner 也非 assignee）
	foreign, err := client.User.Create().
		SetUsername("foreign1").
		SetEmail("foreign@example.com").
		SetName("Foreign User").
		SetPasswordHash("hashedpassword").
		SetRole("agent").
		SetActive(true).
		SetTenantID(testTenant.ID).
		Save(ctx)
	require.NoError(t, err)

	created, err := releaseService.CreateRelease(ctx, &dto.CreateReleaseRequest{
		Title: "守卫测试发布",
		Type:  "minor",
	}, owner.ID, testTenant.ID)
	require.NoError(t, err)
	require.NotZero(t, created.ID)

	// 为 assignee 子测试准备一份指派给 assignee 的发布
	assigned, err := releaseService.CreateRelease(ctx, &dto.CreateReleaseRequest{
		Title:   "指派发布",
		Type:    "minor",
		OwnerID: &assignee.ID,
	}, owner.ID, testTenant.ID)
	require.NoError(t, err)

	newTitle := "越权改标题"

	t.Run("非owner普通角色Update被拒403", func(t *testing.T) {
		result, err := releaseService.UpdateRelease(ctx, created.ID, testTenant.ID, &dto.UpdateReleaseRequest{
			Title: &newTitle,
		}, foreign.ID, "agent")
		require.Error(t, err)
		assert.Nil(t, result)
		var appErr *common.AppError
		require.ErrorAs(t, err, &appErr)
		assert.Equal(t, common.ErrCodeForbidden, appErr.Code)
		// 单据未被改动
		rel, qErr := client.Release.Get(ctx, created.ID)
		require.NoError(t, qErr)
		assert.Equal(t, "守卫测试发布", rel.Title)
	})

	t.Run("非owner普通角色UpdateStatus被拒403", func(t *testing.T) {
		result, err := releaseService.UpdateReleaseStatus(ctx, created.ID, testTenant.ID, "cancelled", foreign.ID, "agent")
		require.Error(t, err)
		assert.Nil(t, result)
		var appErr *common.AppError
		require.ErrorAs(t, err, &appErr)
		assert.Equal(t, common.ErrCodeForbidden, appErr.Code)
		// 状态未被改动
		rel, qErr := client.Release.Get(ctx, created.ID)
		require.NoError(t, qErr)
		assert.Equal(t, entrelease.StatusDraft, rel.Status)
	})

	t.Run("非owner普通角色Delete被拒403且单据仍在", func(t *testing.T) {
		err := releaseService.DeleteRelease(ctx, created.ID, testTenant.ID, foreign.ID, "agent")
		require.Error(t, err)
		var appErr *common.AppError
		require.ErrorAs(t, err, &appErr)
		assert.Equal(t, common.ErrCodeForbidden, appErr.Code)
		_, qErr := client.Release.Get(ctx, created.ID)
		require.NoError(t, qErr, "403 拒绝后单据必须仍然存在")
	})

	t.Run("非owner对rolled_back目标同样403（无绕行门禁）", func(t *testing.T) {
		// 置为 in-progress 使 rolled_back 是合法状态机转换，从而区分 403（守卫）
		// 与 400（状态机白名单）——若守卫被错误排除 rolled_back，本例会落到 400。
		_, _ = client.Release.UpdateOneID(created.ID).SetStatus("in-progress").Save(ctx)
		result, err := releaseService.UpdateReleaseStatus(ctx, created.ID, testTenant.ID, "rolled_back", foreign.ID, "agent")
		require.Error(t, err)
		assert.Nil(t, result)
		var appErr *common.AppError
		require.ErrorAs(t, err, &appErr)
		assert.Equal(t, common.ErrCodeForbidden, appErr.Code, "rolled_back 不得绕过行级守卫（/status 路由仅 release:write）")
		// 复位为 draft 供后续子测试
		_, _ = client.Release.UpdateOneID(created.ID).SetStatus("draft").Save(ctx)
	})

	t.Run("owner放行", func(t *testing.T) {
		result, err := releaseService.UpdateRelease(ctx, created.ID, testTenant.ID, &dto.UpdateReleaseRequest{
			Title: &newTitle,
		}, owner.ID, "agent")
		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.Equal(t, newTitle, result.Title)
	})

	t.Run("assignee放行UpdateStatus", func(t *testing.T) {
		result, err := releaseService.UpdateReleaseStatus(ctx, assigned.ID, testTenant.ID, "cancelled", assignee.ID, "agent")
		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.Equal(t, "cancelled", result.Status)
	})

	t.Run("adminLike角色跨单放行", func(t *testing.T) {
		result, err := releaseService.UpdateRelease(ctx, created.ID, testTenant.ID, &dto.UpdateReleaseRequest{
			Title: &newTitle,
		}, foreign.ID, "manager")
		assert.NoError(t, err)
		assert.NotNil(t, result)
	})

	t.Run("Delete幂等语义保留（不存在视为成功）", func(t *testing.T) {
		err := releaseService.DeleteRelease(ctx, 99999, testTenant.ID, foreign.ID, "agent")
		assert.NoError(t, err, "查不到的单据按幂等成功处理，不泄露存在性")
	})

	t.Run("owner删除成功", func(t *testing.T) {
		err := releaseService.DeleteRelease(ctx, assigned.ID, testTenant.ID, owner.ID, "agent")
		assert.NoError(t, err)
		_, qErr := client.Release.Get(ctx, assigned.ID)
		assert.True(t, ent.IsNotFound(qErr), "owner 删除后单据应不存在")
	})
}

// createReleaseTestUserNO 建立独立租户/用户测试夹具。
func createReleaseTestUserNO(t *testing.T, ctx context.Context, client *ent.Client, tenantName, username string) (tenant *ent.Tenant, usr *ent.User) {
	t.Helper()
	tenant, err := client.Tenant.Create().
		SetName(tenantName).
		SetCode(tenantName).
		SetDomain(tenantName + ".com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	usr, err = client.User.Create().
		SetUsername(username).
		SetEmail(username + "@example.com").
		SetName(username).
		SetPasswordHash("hash").
		SetRole("admin").
		SetActive(true).
		SetTenantID(tenant.ID).
		Save(ctx)
	require.NoError(t, err)
	return tenant, usr
}

// TestReleaseService_ApprovalSemanticsTyped 回归：审批资格/状态违规曾是 plaintext
// error，RespondError 分类不到兜底 500；状态推进曾是读后无条件写（无 StatusEQ
// 守卫）。修复后这些语义必须类型化：
// ① 非 draft/failed 发布走 /approve → BusinessError(4090)；
// ② 创建人自审批 → BusinessError(4090)；
// ③ 正常状态推进必须真实落库（读取-校验-条件写不能破坏正常链路）。
func TestReleaseService_ApprovalSemanticsTyped(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	releaseService := NewReleaseService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tenantCreator, creator := createReleaseTestUserNO(t, ctx, client, "rel-sem", "rel-creator")
	_, approver := createReleaseTestUserNO(t, ctx, client, "rel-approver", "rel-approver")

	rel, err := releaseService.CreateRelease(ctx, &dto.CreateReleaseRequest{
		ReleaseNumber: "REL-CAS-1",
		Title:         "语义回归发布",
		Type:          "minor",
	}, creator.ID, tenantCreator.ID)
	require.NoError(t, err)

	// ① scheduled 状态走 approve → 当前状态不允许审批（typed 4090）。
	_, uErr := client.Release.UpdateOneID(rel.ID).SetStatus(entrelease.StatusInProgress).Save(ctx)
	require.NoError(t, uErr)
	_, err = releaseService.ApplyReleaseApproval(ctx, rel.ID, tenantCreator.ID, approver.ID, "approve", "ok")
	var bizErr *common.BusinessError
	require.ErrorAs(t, err, &bizErr, "审批状态违规必须类型化为 BusinessError")
	assert.Equal(t, common.ConflictCode, bizErr.Code)

	// ② 创建人自审批 → typed 4090（此前是 plaintext -> 500）。
	_, uErr = client.Release.UpdateOneID(rel.ID).SetStatus(entrelease.StatusDraft).Save(ctx)
	require.NoError(t, uErr)
	_, err = releaseService.ApplyReleaseApproval(ctx, rel.ID, tenantCreator.ID, creator.ID, "approve", "自己批自己")
	require.ErrorAs(t, err, &bizErr, "自审批必须类型化为 BusinessError")
	assert.Equal(t, common.ConflictCode, bizErr.Code)

	// ③ 正常推进链路不受 CAS 改造影响：scheduled -> in-progress -> completed。
	_, uErr = client.Release.UpdateOneID(rel.ID).SetStatus(entrelease.StatusScheduled).Save(ctx)
	require.NoError(t, uErr)
	res, err := releaseService.UpdateReleaseStatus(ctx, rel.ID, tenantCreator.ID, "in-progress", creator.ID, "admin")
	require.NoError(t, err)
	assert.Equal(t, "in-progress", res.Status)
	res, err = releaseService.UpdateReleaseStatus(ctx, rel.ID, tenantCreator.ID, "completed", creator.ID, "admin")
	require.NoError(t, err)
	assert.Equal(t, "completed", res.Status)
	assert.NotNil(t, res.ActualReleaseDate)
}
