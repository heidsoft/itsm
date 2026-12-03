package user

import (
	"context"
	"net/http"
	"testing"

	"itsm-backend/dto"
	"itsm-backend/ent"
	entuser "itsm-backend/ent/user"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

// lastAdminService 最小 mock：四个写入口都返回领域哨兵，用来验证 handler 确实把
// 可行动文案透出，而不是被通用 FailWithErr 折叠成「操作失败」。
type lastAdminService struct {
	Service
	target *ent.User
}

func (m *lastAdminService) GetUserByID(ctx context.Context, id, tenantID int) (*ent.User, error) {
	return m.target, nil
}

func (m *lastAdminService) DeleteUser(ctx context.Context, id, tenantID int) error {
	return dto.ErrTenantLastAdministrator
}

func (m *lastAdminService) ChangeUserStatus(ctx context.Context, id int, active bool, currentUserID, tenantID int) error {
	return dto.ErrTenantLastAdministrator
}

func (m *lastAdminService) UpdateUser(ctx context.Context, id int, req *dto.UpdateUserRequest, tenantID int) (*ent.User, error) {
	return nil, dto.ErrTenantLastAdministrator
}

func (m *lastAdminService) BatchUpdateUsers(ctx context.Context, req *dto.BatchUpdateUsersRequest, tenantID int) error {
	return dto.ErrTenantLastAdministrator
}

// TestLastAdmin_HandlerReturns403WithActionableMessage 四条写路径都必须返回 403，
// 且 body 含「管理员」诊断——否则管理员不知道要先增设管理员，只能看到「操作失败」。
func TestLastAdmin_HandlerReturns403WithActionableMessage(t *testing.T) {
	cases := []struct {
		name   string
		method string
		body   string
		call   func(h *UserHandler, c *gin.Context)
	}{
		{"delete", http.MethodDelete, "", func(h *UserHandler, c *gin.Context) { h.DeleteUser(c) }},
		{"status", http.MethodPut, `{"active":false}`, func(h *UserHandler, c *gin.Context) { h.ChangeUserStatus(c) }},
		{"update", http.MethodPut, `{"role":"end_user"}`, func(h *UserHandler, c *gin.Context) { h.UpdateUser(c) }},
		{"batch", http.MethodPut, `{"userIds":[1],"action":"deactivate"}`, func(h *UserHandler, c *gin.Context) { h.BatchUpdateUsers(c) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &lastAdminService{target: &ent.User{ID: 1, TenantID: 1, Role: entuser.Role("admin"), Active: true}}
			h := newRankGuardHandler(svc)
			w, c := doRankGuardJSON(h, tc.method, tc.body, "admin", 1)
			tc.call(h, c)

			assert.Equal(t, http.StatusForbidden, w.Code, "最后管理员保护必须是 403")
			assert.Contains(t, w.Body.String(), "管理员", "必须透出可行动诊断，不能被折叠成操作失败")
		})
	}
}
