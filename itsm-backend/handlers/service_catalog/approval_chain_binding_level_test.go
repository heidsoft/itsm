package service_catalog

import (
	"context"
	"testing"

	"itsm-backend/ent/enttest"
	"itsm-backend/ent/schema"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// TestGetApprovalChainBinding_RejectsChainBeyondServiceRequestCapacity 锁定
// 「前端配置能力不得超出对应业务域执行能力」（K1.3 INV-09）。
//
// 现状：服务请求的状态机只支持三级审批（SRStatusManagerApproved→ITApproved→
// SecurityApproved），超限时在**员工提交**阶段才 409 拒绝；但审批链创建 API
// 不限制层级数，管理员可以成功配置一条 4 层链。结果是「管理员配置成功、
// 普通员工申请失败」的业务断点：配置时无提示，申请时才炸，且错误发生在
// 业务数据写入前的最后一步。
//
// 正确落点是**绑定时**校验：目录专属审批链绑定是服务请求审批策略的第一
// 优先级，绑定即承诺「这条链能被服务请求执行」。绑定时拒绝，配置者当场
// 就能拿到可行动的错误；不改变全局多级审批引擎（change 域仍支持任意层级）。
//
// 本用例只锁定绑定判定：4 层链对 service_request 目录必须判为不可绑定。
func TestGetApprovalChainBinding_RejectsChainBeyondServiceRequestCapacity(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:ent?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	ctx := context.Background()
	repo := NewEntRepository(client)

	mkChain := func(name string, steps []schema.ApprovalChainStep) int {
		ch, err := client.ApprovalChain.Create().
			SetName(name).
			SetEntityType(ApprovalChainEntityTypeServiceRequest).
			SetStatus(ApprovalChainStatusActive).
			SetTenantID(1).
			SetChain(steps).
			Save(ctx)
		require.NoError(t, err)
		return ch.ID
	}

	// 三层链：服务请求可执行 → 绑定有效。
	okChain := mkChain("three levels", []schema.ApprovalChainStep{
		{Level: 1, Role: "manager", Name: "L1", IsRequired: true},
		{Level: 2, Role: "agent", Name: "L2", IsRequired: true},
		{Level: 3, Role: "security_admin", Name: "L3", IsRequired: true},
	})
	binding, err := repo.GetApprovalChainBinding(ctx, 1, okChain)
	require.NoError(t, err)
	require.Equal(t, ApprovalChainBindingOK, binding.Status)

	// 四层链：超出服务请求执行能力 → 绑定必须被判不可用，
	// 而不是等到员工提交时才失败。
	tooDeep := mkChain("four levels", []schema.ApprovalChainStep{
		{Level: 1, Role: "manager", Name: "L1", IsRequired: true},
		{Level: 2, Role: "agent", Name: "L2", IsRequired: true},
		{Level: 3, Role: "security_admin", Name: "L3", IsRequired: true},
		{Level: 4, Role: "security_admin", Name: "L4", IsRequired: true},
	})
	binding, err = repo.GetApprovalChainBinding(ctx, 1, tooDeep)
	require.NoError(t, err)
	require.Equal(t, ApprovalChainBindingTooManyLevels, binding.Status,
		"四层链超出服务请求三级执行能力，绑定时必须拒绝，不能等到员工提交才失败")
}
