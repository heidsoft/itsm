package user

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"itsm-backend/dto"
	"itsm-backend/ent"
	entuser "itsm-backend/ent/user"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"
)

// rankGuardService 独立最小 mock（不复用 handler_test.go 的 mockUserService，避免与
// 其在途改动耦合），仅实现 rank 防护路径触达的四个方法。
type rankGuardService struct {
	Service // 嵌入接口，未实现的方法被调用即 panic（测试不应触达）

	target             *ent.User
	targetsByID        map[int]*ent.User
	getUserErr         error
	deleteCalled       bool
	changeStatusCall   bool
	resetPasswordCall  bool
	resetPasswordValue string
	batchUpdateCalled  bool
}

// targetsByID 支持批量守卫按 ID 返回不同角色；未命中时回退到 target（兼容既有单用户用例）。
func (m *rankGuardService) GetUserByID(ctx context.Context, id, tenantID int) (*ent.User, error) {
	if m.getUserErr != nil {
		return nil, m.getUserErr
	}
	if u, ok := m.targetsByID[id]; ok {
		return u, nil
	}
	return m.target, nil
}

func (m *rankGuardService) DeleteUser(ctx context.Context, id, tenantID int) error {
	m.deleteCalled = true
	return nil
}

func (m *rankGuardService) ChangeUserStatus(ctx context.Context, id int, active bool, currentUserID, tenantID int) error {
	m.changeStatusCall = true
	return nil
}

func (m *rankGuardService) ResetPassword(ctx context.Context, id int, newPassword string, tenantID int) error {
	m.resetPasswordCall = true
	m.resetPasswordValue = newPassword
	return nil
}

func (m *rankGuardService) BatchUpdateUsers(ctx context.Context, req *dto.BatchUpdateUsersRequest, tenantID int) error {
	m.batchUpdateCalled = true
	return nil
}

func newRankGuardHandler(svc Service) *UserHandler {
	gin.SetMode(gin.TestMode)
	return NewHandler(svc, zap.NewNop().Sugar())
}

func doRankGuardJSON(h *UserHandler, method, body, callerRole string, callerTenant int) (*httptest.ResponseRecorder, *gin.Context) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, "/api/v1/users/1/status", bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("user_id", 100)
	c.Set("role", callerRole)
	c.Set("tenant_id", callerTenant)
	c.Params = gin.Params{{Key: "id", Value: "1"}}
	return w, c
}

// TestDeleteUser_RejectsHigherRankTarget 修复回归：admin 不得删除同租户三员/超管账号——
// 此前 DeleteUser 无 rank 防护。
func TestDeleteUser_RejectsHigherRankTarget(t *testing.T) {
	for _, targetRole := range []string{"super_admin", "sysadmin", "security_admin", "audit_admin"} {
		svc := &rankGuardService{target: &ent.User{ID: 1, TenantID: 1, Role: entuser.Role(targetRole), Active: true}}
		h := newRankGuardHandler(svc)

		w, c := doRankGuardJSON(h, http.MethodDelete, "", "admin", 1)
		h.DeleteUser(c)

		assert.Equal(t, http.StatusForbidden, w.Code, "admin 删除 %s 应被拒绝", targetRole)
		assert.False(t, svc.deleteCalled, "删除 %s 时不得触达 service", targetRole)
	}
}

// TestChangeUserStatus_RejectsHigherRankTarget admin 停用 sysadmin 同样必须 403。
func TestChangeUserStatus_RejectsHigherRankTarget(t *testing.T) {
	svc := &rankGuardService{target: &ent.User{ID: 1, TenantID: 1, Role: entuser.Role("sysadmin"), Active: true}}
	h := newRankGuardHandler(svc)

	w, c := doRankGuardJSON(h, http.MethodPut, `{"active":false}`, "admin", 1)
	h.ChangeUserStatus(c)

	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.False(t, svc.changeStatusCall, "停用 sysadmin 时不得触达 service")
}

// TestDeleteUser_AllowsLowerRankTarget 同级/低级目标照常放行（admin 删 agent）。
func TestDeleteUser_AllowsLowerRankTarget(t *testing.T) {
	svc := &rankGuardService{target: &ent.User{ID: 1, TenantID: 1, Role: entuser.Role("agent"), Active: true}}
	h := newRankGuardHandler(svc)

	w, c := doRankGuardJSON(h, http.MethodDelete, "", "admin", 1)
	h.DeleteUser(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.True(t, svc.deleteCalled)
}

// TestResetPassword_RejectsHigherRankTarget 本轮修复回归：admin 不得重置同租户三员/超管密码。
// 此前 ResetPassword 是 rank 守卫的漏网写路径——攻击者可重置 sysadmin 密码后以其身份登录，
// 完成 admin → sysadmin 的租户内提权（DeleteUser/ChangeUserStatus 因有守卫反而被挡住）。
func TestResetPassword_RejectsHigherRankTarget(t *testing.T) {
	for _, targetRole := range []string{"super_admin", "sysadmin", "security_admin", "audit_admin"} {
		svc := &rankGuardService{target: &ent.User{ID: 1, TenantID: 1, Role: entuser.Role(targetRole), Active: true}}
		h := newRankGuardHandler(svc)

		w, c := doRankGuardJSON(h, http.MethodPut, `{"newPassword":"Str0ng!Pass2026"}`, "admin", 1)
		h.ResetPassword(c)

		assert.Equal(t, http.StatusForbidden, w.Code, "admin 重置 %s 密码应被拒绝", targetRole)
		assert.False(t, svc.resetPasswordCall, "重置 %s 密码时不得触达 service", targetRole)
	}
}

// TestResetPassword_AllowsLowerRankTarget 平级/低级目标照常放行（admin 重置 agent），
// 防止修复退化为「所有重置一律 403」的假安全。
func TestResetPassword_AllowsLowerRankTarget(t *testing.T) {
	svc := &rankGuardService{target: &ent.User{ID: 1, TenantID: 1, Role: entuser.Role("agent"), Active: true}}
	h := newRankGuardHandler(svc)

	w, c := doRankGuardJSON(h, http.MethodPut, `{"newPassword":"Str0ng!Pass2026"}`, "admin", 1)
	h.ResetPassword(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.True(t, svc.resetPasswordCall)
	assert.Equal(t, "Str0ng!Pass2026", svc.resetPasswordValue, "密码应原样传给 service")
}

// TestResetPassword_UnknownTargetFallsThrough 目标不存在时守卫放行、交由 service 统一报
// 「用户不存在」，与 Delete/Status 既有语义一致；守卫不得擅自改变错误契约。
func TestResetPassword_UnknownTargetFallsThrough(t *testing.T) {
	svc := &rankGuardService{getUserErr: errors.New("用户不存在")}
	h := newRankGuardHandler(svc)

	w, c := doRankGuardJSON(h, http.MethodPut, `{"newPassword":"Str0ng!Pass2026"}`, "admin", 1)
	h.ResetPassword(c)

	assert.Equal(t, http.StatusOK, w.Code, "mock service 返回成功；守卫不应自行伪造响应")
	assert.True(t, svc.resetPasswordCall, "目标不存在时应落入 service 由其报 404")
}

// doBatchRankGuardPOST 构造批量请求 context；userIds 决定守卫检查哪些目标。
func doBatchRankGuardPOST(h *UserHandler, userIDs string, action, callerRole string) (*httptest.ResponseRecorder, *gin.Context) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	body := `{"userIds":` + userIDs + `,"action":"` + action + `"}`
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/users/batch", bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("user_id", 100)
	c.Set("role", callerRole)
	c.Set("tenant_id", 1)
	return w, c
}

// TestBatchUpdateUsers_RejectsHigherRankTarget V3.0 第 11 轮回归：批量停用不得包含
// 高于自身角色的用户。此前批量路径绕过单用户秩守卫，admin 可一次停用 sysadmin/super_admin。
func TestBatchUpdateUsers_RejectsHigherRankTarget(t *testing.T) {
	for _, action := range []string{"deactivate", "activate", "department"} {
		svc := &rankGuardService{targetsByID: map[int]*ent.User{
			2: {ID: 2, TenantID: 1, Role: entuser.Role("agent"), Active: true},
			3: {ID: 3, TenantID: 1, Role: entuser.Role("sysadmin"), Active: true},
		}}
		h := newRankGuardHandler(svc)

		w, c := doBatchRankGuardPOST(h, "[2,3]", action, "admin")
		h.BatchUpdateUsers(c)

		assert.Equal(t, http.StatusForbidden, w.Code, "%s 批量含 sysadmin 应被拒绝", action)
		assert.False(t, svc.batchUpdateCalled, "%s 被拒时不得触达 service", action)
	}
}

// TestBatchUpdateUsers_AllowsLowerRankTargets 全部为同级/低级目标时整批放行，
// 防止修复退化为「凡批量一律 403」的假安全。
func TestBatchUpdateUsers_AllowsLowerRankTargets(t *testing.T) {
	svc := &rankGuardService{targetsByID: map[int]*ent.User{
		2: {ID: 2, TenantID: 1, Role: entuser.Role("agent"), Active: true},
		3: {ID: 3, TenantID: 1, Role: entuser.Role("admin"), Active: true}, // 同级放行
	}}
	h := newRankGuardHandler(svc)

	w, c := doBatchRankGuardPOST(h, "[2,3]", "deactivate", "admin")
	h.BatchUpdateUsers(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.True(t, svc.batchUpdateCalled)
}

// TestBatchUpdateUsers_UnknownTargetFallsThrough 目标不存在时守卫放行，交由 service
// 按既有语义报「部分用户不存在或不属于当前租户」，错误契约不变。
func TestBatchUpdateUsers_UnknownTargetFallsThrough(t *testing.T) {
	svc := &rankGuardService{getUserErr: errors.New("用户不存在")}
	h := newRankGuardHandler(svc)

	w, c := doBatchRankGuardPOST(h, "[999]", "deactivate", "admin")
	h.BatchUpdateUsers(c)

	assert.Equal(t, http.StatusOK, w.Code, "mock service 返回成功；守卫不应自行伪造响应")
	assert.True(t, svc.batchUpdateCalled, "目标不存在时应落入 service 由其报 404")
}
