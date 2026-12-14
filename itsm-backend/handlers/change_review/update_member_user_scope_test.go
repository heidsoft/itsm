// QA-0327：评审组成员更新时的引用用户解析必须落在请求租户内。
//
// 背景：ChangeReviewMember.user_id 是不带 FK edge 的普通整数字段，
// 历史导入/迁移可能留下指向他租用户或已不存在用户的成员行；
// ListMembers 已针对该数据态做过防御（注释见 service.go）。
// 旧 UpdateMember 用无租户谓词的 User.Get 回显身份，并在 not-found
// 仅告警后继续解引用 nil user：前者跨租户泄漏姓名/邮箱，后者 panic→500。
package change_review_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChangeReviewUpdateMemberUserScope(t *testing.T) {
	fx := newFixture(t)
	base := "/api/v1/change-review/members"
	ctx := context.Background()

	// 造数：租户 A 的成员行，但 user_id 指向租户 B 的用户（模拟历史脏数据，
	// AddMember 的写入路径已阻止这种情况，故直接在存储层构造）。
	crossTenantMember := fx.client.ChangeReviewMember.Create().
		SetUserID(fx.stranger.ID).
		SetType("REVIEW").
		SetRole("member").
		SetIsActive(true).
		SetTenantID(fx.tenantA.ID).
		SaveX(ctx)

	t.Run("他租user引用不得回显他租身份且整笔拒绝", func(t *testing.T) {
		w := fx.do(t, http.MethodPut, fmt.Sprintf("%s/%d", base, crossTenantMember.ID), fx.userA,
			`{"role":"chair","isActive":false}`)

		// 修复前：200 + "userName":"Stranger B" / "email":"cr-b@example.com"（跨租户泄漏）。
		require.NotEqual(t, http.StatusOK, w.Code, "他租 user 引用不得返回 200，body=%s", w.Body.String())
		require.Less(t, w.Code, 500, "应为可操作的 4xx 业务错误，不是 500，body=%s", w.Body.String())
		require.NotContains(t, w.Body.String(), "Stranger B", "不得回显他租用户姓名")
		require.NotContains(t, w.Body.String(), "cr-b@example.com", "不得回显他租用户邮箱")
		require.Contains(t, w.Body.String(), "用户不存在", "错误信息须指出下一步：先移除该成员")

		// 零副作用：拒绝时不得半提交改角色/激活态。
		fresh, err := fx.client.ChangeReviewMember.Get(ctx, crossTenantMember.ID)
		require.NoError(t, err)
		require.Equal(t, "member", fresh.Role, "拒绝时不得改角色")
		require.True(t, fresh.IsActive, "拒绝时不得改激活态")
	})

	// 造数：租户 A 的成员行，user_id 指向不存在的用户（用户行被清理/导入坏数据）。
	danglingMember := fx.client.ChangeReviewMember.Create().
		SetUserID(99999999).
		SetType("REVIEW").
		SetRole("member").
		SetIsActive(true).
		SetTenantID(fx.tenantA.ID).
		SaveX(ctx)

	t.Run("dangling user引用是明确业务错误不是500", func(t *testing.T) {
		w := fx.do(t, http.MethodPut, fmt.Sprintf("%s/%d", base, danglingMember.ID), fx.userA,
			`{"role":"chair","isActive":true}`)

		// 修复前：User.Get 返回 nil+err，仅告警后解引用 user.Name → gin.Recovery → 500。
		require.NotEqual(t, http.StatusInternalServerError, w.Code,
			"引用用户不存在不得 panic 成 500，body=%s", w.Body.String())
		require.NotEqual(t, http.StatusOK, w.Code,
			"引用用户不存在不得伪装成功，body=%s", w.Body.String())
		require.Less(t, w.Code, 500, "应为可操作的 4xx 业务错误，body=%s", w.Body.String())

		fresh, err := fx.client.ChangeReviewMember.Get(ctx, danglingMember.ID)
		require.NoError(t, err)
		require.Equal(t, "member", fresh.Role, "拒绝时不得改角色")
	})

	t.Run("本租正常成员仍可更新并正确回显本租身份", func(t *testing.T) {
		w := fx.do(t, http.MethodPut, fmt.Sprintf("%s/%d", base, fx.memberA1.ID), fx.userA,
			`{"role":"secretary","isActive":true}`)
		require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
		require.Contains(t, w.Body.String(), `"userName":"Owner A"`, "正控制仍回显本租用户姓名")
		require.Contains(t, w.Body.String(), `"role":"secretary"`)

		fresh, err := fx.client.ChangeReviewMember.Get(ctx, fx.memberA1.ID)
		require.NoError(t, err)
		require.Equal(t, "secretary", fresh.Role, "正控制须真实落库")
	})
}
