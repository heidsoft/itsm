package rbac

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/menu"

	_ "github.com/mattn/go-sqlite3"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// TestFilterMenusByPermission_RespectsGrantedPermissionCode 修复回归：
// 删除 isElevatedMenuForRole + restrictedPrefixes 之后，菜单过滤必须纯按权限码判定，
// DB 已授权的低角色用户（如 security_admin 持 user:read）能看到 /admin/users 菜单，
// 不再被路径前缀硬编码遮蔽。
func TestFilterMenusByPermission_RespectsGrantedPermissionCode(t *testing.T) {
	svc := &menuServiceImpl{}
	menus := []*ent.Menu{
		{Name: "事件管理", Path: "/incidents", PermissionCode: "incident:read"},
		{Name: "工作流", Path: "/workflow", PermissionCode: "workflow:read"},
		{Name: "用户管理", Path: "/admin/users", PermissionCode: "user:read"},
		{Name: "租户设置", Path: "/admin/tenants", PermissionCode: "tenant:write"},
	}

	// 低角色 end_user 只持 workflow:read，应能看到 /workflow，看不到其他三个
	filtered := svc.filterMenusByPermission(
		menus,
		map[string]bool{"workflow:read": true},
		map[string]bool{"end_user": true},
	)
	if len(filtered) != 1 || filtered[0].Path != "/workflow" {
		t.Fatalf("end_user 仅持 workflow:read 应只看到 /workflow，实际: %+v", pathsOf(filtered))
	}

	// security_admin 持 user:read 应能看到 /admin/users（修复前会被路径前缀黑名单拦截）
	filtered = svc.filterMenusByPermission(
		menus,
		map[string]bool{"user:read": true},
		map[string]bool{"security_admin": true},
	)
	if len(filtered) != 1 || filtered[0].Path != "/admin/users" {
		t.Fatalf("security_admin 持 user:read 应看到 /admin/users，实际: %+v", pathsOf(filtered))
	}
}

func pathsOf(menus []*ent.Menu) []string {
	out := make([]string, 0, len(menus))
	for _, m := range menus {
		out = append(out, m.Path)
	}
	return out
}

// TestFilterMenusByPermission_CanonicalResourceCodesAreNotAliased 修复回归：
// 菜单过滤曾把 team/department/tenant 别名到 org，而 GET /api/v1/org/teams 用
// middleware.RequirePermission("team", "read") 按字面码把关。只持 org:read 的最终用户
// 因此在侧边栏看到「团队管理」，点进去恒定 403（2026-10-18 本地生产栈实测 code 2003）。
// 同时保留 service→service_catalog 这类别名：它是租户管理员真实依赖的桥。
func TestFilterMenusByPermission_CanonicalResourceCodesAreNotAliased(t *testing.T) {
	svc := &menuServiceImpl{}
	menus := []*ent.Menu{
		{Name: "团队管理", Path: "/admin/teams", PermissionCode: "team:read"},
		{Name: "部门管理", Path: "/admin/departments", PermissionCode: "department:read"},
		{Name: "服务目录", Path: "/service-catalog", PermissionCode: "service:read"},
	}

	// org:read 与 team/department 是码空间里各自独立的资源，不得互相放行
	filtered := svc.filterMenusByPermission(
		menus,
		map[string]bool{"org:read": true},
		map[string]bool{"end_user": true},
	)
	if paths := pathsOf(filtered); len(paths) != 0 {
		t.Fatalf("只持 org:read 不应看到任何菜单，实际: %+v", paths)
	}

	// 持字面码的角色照常可见，接口也会放行
	filtered = svc.filterMenusByPermission(
		menus,
		map[string]bool{"team:read": true, "department:read": true},
		map[string]bool{"agent": true},
	)
	if paths := pathsOf(filtered); len(paths) != 2 {
		t.Fatalf("持 team:read 与 department:read 应看到两个菜单，实际: %+v", paths)
	}

	// service→service_catalog 别名仍然生效：只持 service_catalog:read 的角色看得到服务目录
	filtered = svc.filterMenusByPermission(
		[]*ent.Menu{{Name: "服务目录", Path: "/service-catalog", PermissionCode: "service:read"}},
		map[string]bool{"service_catalog:read": true},
		map[string]bool{"it_admin": true},
	)
	if paths := pathsOf(filtered); len(paths) != 1 || paths[0] != "/service-catalog" {
		t.Fatalf("service:read 菜单应对只持 service_catalog:read 的角色可见，实际: %+v", paths)
	}
}

// TestBackfillParentMenus_OrphanedSubtreePreserved 修复回归（源自 2026-10-06 未落地的
// wip-pre-sprint1 stash，2026-10-17 正式落地）：filterMenusByPermission 逐条独立过滤，
// 父菜单权限码不满足被剔除、子菜单权限码满足存活时，buildMenuTree 只从存活的根节点
// 出发建树，存活子菜单会因父节点缺失被整棵丢弃。backfillParentMenus 必须把父菜单
// 作为纯导航容器回填，让子树在树中可达。
func TestBackfillParentMenus_OrphanedSubtreePreserved(t *testing.T) {
	svc := &menuServiceImpl{}
	parentID := 10
	grandparentID := 20
	menus := []*ent.Menu{
		{ID: grandparentID, Name: "工作台", Path: "/workflow", PermissionCode: "approval:read"},
		{ID: parentID, Name: "审批中心", Path: "/approvals", PermissionCode: "approval:read", ParentID: &grandparentID},
		{Name: "待我审批", Path: "/approvals/pending", PermissionCode: "task:read", ParentID: &parentID},
	}

	// 用户只持 task:read：父/祖父两个 approval:read 节点都被过滤，只留下「待我审批」
	filtered := svc.filterMenusByPermission(
		menus,
		map[string]bool{"task:read": true},
		map[string]bool{"agent": true},
	)
	if len(filtered) != 1 || filtered[0].Path != "/approvals/pending" {
		t.Fatalf("过滤后应只剩 /approvals/pending，实际: %+v", pathsOf(filtered))
	}

	backfilled, navContainers := svc.backfillParentMenus(filtered, menus)
	// 修复点：两级祖先都必须被回填，否则 buildMenuTree 找不到根节点仍丢子树
	got := map[string]bool{}
	for _, m := range backfilled {
		got[m.Path] = true
	}
	for _, want := range []string{"/workflow", "/approvals", "/approvals/pending"} {
		if !got[want] {
			t.Fatalf("回填后 %s 必须存在（导航容器），实际: %+v", want, pathsOf(backfilled))
		}
	}

	// 行为断言：经回填后的建树必须让「待我审批」挂在树上可达
	// （/workflow 按 isAdminMenu 归管理菜单桶，主/管理两桶都查）
	main, admin := svc.buildMenuTree(backfilled, navContainers)
	if !menuTreeHasPath(main, "/approvals/pending") && !menuTreeHasPath(admin, "/approvals/pending") {
		t.Fatalf("改前缺陷：父节点被过滤导致 /approvals/pending 整棵丢失；回填后树中必须可达")
	}

	// 容器标记断言（2026-12-08 #9）：两个被回填的祖先都必须带上 IsNavContainer，
	// 「待我审批」是权限通过的叶子，不得被标记。
	// 反向判据：若把标记改成「有 children 就算容器」，/approvals/pending 是叶子无
	// children 不受影响，但真实父菜单会被误标——那条由
	// TestBackfillParentMenus_GrantedParentIsNotContainer 负责。
	if v, ok := findMenuDTO(main, admin, "/approvals"); !ok || !v.IsNavContainer {
		t.Fatalf("被回填的父菜单 /approvals 必须标记为导航容器，实际: %+v", v)
	}
	if v, ok := findMenuDTO(main, admin, "/workflow"); !ok || !v.IsNavContainer {
		t.Fatalf("被回填的祖父菜单 /workflow 必须标记为导航容器，实际: %+v", v)
	}
	if v, ok := findMenuDTO(main, admin, "/approvals/pending"); !ok || v.IsNavContainer {
		t.Fatalf("权限通过的叶子 /approvals/pending 不得被标记为容器，实际: %+v", v)
	}
}

// TestBackfillParentMenus_NoParentNoBackfill 全部子菜单都被过滤时，
// 父菜单不得被回填成空导航容器；已保留的父菜单也不得重复插入。
func TestBackfillParentMenus_NoParentNoBackfill(t *testing.T) {
	svc := &menuServiceImpl{}
	parentID := 30
	menus := []*ent.Menu{
		{ID: parentID, Name: "报表", Path: "/reports", PermissionCode: "report:read"},
		{Name: "服务使用", Path: "/reports/usage", PermissionCode: "report:read", ParentID: &parentID},
		{Name: "独立页", Path: "/standalone", PermissionCode: ""},
	}

	// 用户一个 report:read 都没有：只剩无码的「独立页」，父菜单不得回填
	filtered := svc.filterMenusByPermission(
		menus,
		map[string]bool{"irrelevant:read": true},
		map[string]bool{"end_user": true},
	)
	backfilled, navContainers := svc.backfillParentMenus(filtered, menus)
	if len(backfilled) != 1 || backfilled[0].Path != "/standalone" {
		t.Fatalf("子菜单全被过滤时不得回填父菜单，实际: %+v", pathsOf(backfilled))
	}
	// 没有回填发生，容器集合必须为空。这条**不是**凑数：若 backfillParentMenus
	// 把「权限已通过但无子项存活」的父菜单也记进容器集合，前端就会把一个本来
	// 合法的父菜单禁掉——症状与「漏标容器」相反，但同样是错的。
	if len(navContainers) != 0 {
		t.Fatalf("子菜单全被过滤、未发生回填时容器集合必须为空，实际: %+v", navContainers)
	}

	// 父菜单本来就存活：回填必须幂等，不得产生重复项
	// （过滤结果 = /reports + /reports/usage + 无码恒保留的 /standalone，共 3 项）
	filtered = svc.filterMenusByPermission(
		menus,
		map[string]bool{"report:read": true},
		map[string]bool{"manager": true},
	)
	backfilled, navContainers = svc.backfillParentMenus(filtered, menus)
	if len(backfilled) != 3 {
		t.Fatalf("已存活的父菜单回填后不得重复，实际: %+v", pathsOf(backfilled))
	}
	reportsCount := 0
	for _, m := range backfilled {
		if m.Path == "/reports" {
			reportsCount++
		}
	}
	if reportsCount != 1 {
		t.Fatalf("/reports 在回填结果中必须恰好出现一次，实际 %d 次", reportsCount)
	}
	// 这一轮 /reports 是权限通过的，不是回填进来的 → 容器集合必须为空。
	// 这条与上一轮的「全被过滤」互为反向：同一个 /reports 菜单，一条路径下它该
	// 被标容器（若被回填），另一条路径下它不该被标。混用「有 children」判定会
	// 让这里恒定失败或恒定通过，掩盖真正的区分。
	if len(navContainers) != 0 {
		t.Fatalf("权限通过的父菜单不得进入容器集合，实际: %+v", navContainers)
	}
}

// menuTreeHasPath 深度优先判断菜单树中是否存在目标路径。
func menuTreeHasPath(trees []dto.MenuDTO, target string) bool {
	_, ok := findMenuDTO(trees, nil, target)
	return ok
}

// findMenuDTO 在主/管理两桶里深度优先查找目标路径，返回命中的 DTO 副本。
// 返回副本而非指针，是为了让断言失败时的打印不随遍历顺序抖动。
func findMenuDTO(main, admin []dto.MenuDTO, target string) (dto.MenuDTO, bool) {
	for _, bucket := range [][]dto.MenuDTO{main, admin} {
		if node, ok := findMenuDTOIn(bucket, target); ok {
			return node, true
		}
	}
	return dto.MenuDTO{}, false
}

func findMenuDTOIn(trees []dto.MenuDTO, target string) (dto.MenuDTO, bool) {
	for _, node := range trees {
		if node.Path == target {
			return node, true
		}
		if node, ok := findMenuDTOIn(node.Children, target); ok {
			return node, true
		}
	}
	return dto.MenuDTO{}, false
}

// TestBackfillParentMenus_GrantedParentIsNotContainer 是本批 #9 的核心反向用例：
// 同一个父菜单路径，在「权限通过」与「因回填进入」两种情况下必须得到**不同**的
// 容器标记。这是「靠 children 推断容器」无法满足的区分——两种情况下父菜单都有
// children。只有 backfillParentMenus 直接回传的 ID 集合能区分它们。
//
// 若不区分，端到端后果是：end_user 与 admin 都会看到侧边栏父项不可点，或都不
// 可点，二者必有一错。
func TestBackfillParentMenus_GrantedParentIsNotContainer(t *testing.T) {
	svc := &menuServiceImpl{}
	parentID := 40
	menus := []*ent.Menu{
		{ID: parentID, Name: "审计日志", Path: "/audit-logs", PermissionCode: "audit:read"},
		{Name: "AI 效果评估", Path: "/ai/audit", PermissionCode: "ai:read", ParentID: &parentID},
	}

	// 情形 A：用户同时持有 audit:read + ai:read —— 父菜单是自己有权进入的页面
	filtered := svc.filterMenusByPermission(
		menus,
		map[string]bool{"audit:read": true, "ai:read": true},
		map[string]bool{"audit_admin": true},
	)
	backfilledA, containersA := svc.backfillParentMenus(filtered, menus)
	mainA, adminA := svc.buildMenuTree(backfilledA, containersA)
	if v, ok := findMenuDTO(mainA, adminA, "/audit-logs"); !ok || v.IsNavContainer {
		t.Fatalf("持 audit:read 时 /audit-logs 是合法可达页面，不得标记为容器；实际: %+v (found=%v)", v, ok)
	}

	// 情形 B：用户只持 ai:read（end_user 的真实画像）—— 父菜单被过滤，只能回填
	filtered = svc.filterMenusByPermission(
		menus,
		map[string]bool{"ai:read": true},
		map[string]bool{"end_user": true},
	)
	backfilledB, containersB := svc.backfillParentMenus(filtered, menus)
	mainB, adminB := svc.buildMenuTree(backfilledB, containersB)
	if v, ok := findMenuDTO(mainB, adminB, "/audit-logs"); !ok || !v.IsNavContainer {
		t.Fatalf("只持 ai:read 时 /audit-logs 由回填进入，必须标记为容器；实际: %+v (found=%v)", v, ok)
	}

	// 关键区分：两桶的 /audit-logs 都带 children，唯一差别就是容器标记
	if len(containersA) != 0 || len(containersB) != 1 {
		t.Fatalf("容器集合必须按回填事实区分：A=%+v（应空） B=%+v（应含 %d）", containersA, containersB, parentID)
	}
}

// TestCreateMenu_DuplicatePathReturnsConflict 修复回归：menus 按 (tenant, path) 业务唯一
// （唯一索引由 20261011 迁移承担，测试库无索引），CreateMenu 侧 Exist 查重必须把重复
// 创建挡成 conflict——原先不查重，重复行会让 seedMenus 的 Only 报错、reconcile 失效。
func TestCreateMenu_DuplicatePathReturnsConflict(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	svc := NewMenuService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("Menu Dup Tenant").
		SetCode("menu-dup").
		SetDomain("menu-dup.example.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	seedMenuPermission(t, client, tenant.ID, "ticket:read")
	perm := "ticket:read"
	req := &dto.CreateMenuRequest{Name: "工单管理", Path: "/tickets", PermissionCode: &perm}

	created, err := svc.CreateMenu(ctx, req, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, perm, *created.PermissionCode, "权限码必须一次性写入成功")

	_, err = svc.CreateMenu(ctx, req, tenant.ID)
	require.Error(t, err, "重复 path 必须被拒绝")
	var bizErr *common.BusinessError
	require.True(t, errors.As(err, &bizErr), "应返回业务 conflict 错误，实际: %v", err)
	require.Equal(t, common.ConflictCode, bizErr.Code)

	// 同 path 不同租户互不影响（唯一键是组合键，不是全局 path）
	tenantB, err := client.Tenant.Create().
		SetName("Menu Dup Tenant B").
		SetCode("menu-dup-b").
		SetDomain("menu-dup-b.example.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	seedMenuPermission(t, client, tenantB.ID, "ticket:read")
	_, err = svc.CreateMenu(ctx, req, tenantB.ID)
	require.NoError(t, err, "另一租户同 path 应创建成功")
}

func intRef(v int) *int { return &v }

// TestUpdateMenu_ParentAssignmentSemantics 锁住 PUT /menus/{id} 的上级语义：
// 传 0 必须真的清成顶级菜单（此前只按指针判断，页面上「移除上级菜单」静默失效），
// 未传保持原值，指向其他租户 / 自身 / 自己的后代时拒绝且不落脏数据。
func TestUpdateMenu_ParentAssignmentSemantics(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	svc := NewMenuService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("Menu Parent Tenant").SetCode("menu-parent").
		SetDomain("menu-parent.example.com").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().
		SetName("Menu Parent Tenant B").SetCode("menu-parent-b").
		SetDomain("menu-parent-b.example.com").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	parent, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{Name: "工单管理", Path: "/tickets"}, tenant.ID)
	require.NoError(t, err)
	require.Nil(t, parent.ParentID, "未传上级时不得写入 0 这类悬空引用")
	child, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{
		Name: "我的工单", Path: "/tickets/mine", ParentID: intRef(parent.ID),
	}, tenant.ID)
	require.NoError(t, err)
	otherTenantMenu, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{Name: "他租户工单", Path: "/tickets"}, tenantB.ID)
	require.NoError(t, err)

	// 只改名称时上级保持不动
	renamed, err := svc.UpdateMenu(ctx, child.ID, &dto.UpdateMenuRequest{Name: ptr("我的工单 V2")}, tenant.ID)
	require.NoError(t, err)
	require.NotNil(t, renamed.ParentID)
	require.Equal(t, parent.ID, *renamed.ParentID)

	// 显式 0 清空上级，数据库写 NULL 而不是残留 0
	cleared, err := svc.UpdateMenu(ctx, child.ID, &dto.UpdateMenuRequest{ParentID: intRef(0)}, tenant.ID)
	require.NoError(t, err)
	require.Nil(t, cleared.ParentID)
	dbRow, err := client.Menu.Get(ctx, child.ID)
	require.NoError(t, err)
	require.Nil(t, dbRow.ParentID, "清空上级必须写 NULL")

	// 跨租户上级：拒绝且不改数据
	_, err = svc.UpdateMenu(ctx, child.ID, &dto.UpdateMenuRequest{ParentID: intRef(otherTenantMenu.ID)}, tenant.ID)
	require.Error(t, err, "上级菜单必须属于当前租户")
	var invalid *common.AppError
	require.True(t, errors.As(err, &invalid), "应返回参数错误，实际: %v", err)
	require.Equal(t, http.StatusBadRequest, invalid.HTTPStatus)
	dbRow, err = client.Menu.Get(ctx, child.ID)
	require.NoError(t, err)
	require.Nil(t, dbRow.ParentID, "被拒绝的写入不得留下脏数据")

	// 恢复合法上级后拒绝成环：自身与自己的后代都不能当上级
	_, err = svc.UpdateMenu(ctx, child.ID, &dto.UpdateMenuRequest{ParentID: intRef(parent.ID)}, tenant.ID)
	require.NoError(t, err)

	_, err = svc.UpdateMenu(ctx, parent.ID, &dto.UpdateMenuRequest{ParentID: intRef(parent.ID)}, tenant.ID)
	require.Error(t, err, "上级不能是自身")
	_, err = svc.UpdateMenu(ctx, parent.ID, &dto.UpdateMenuRequest{ParentID: intRef(child.ID)}, tenant.ID)
	require.Error(t, err, "上级不能是自己的后代")
	dbRow, err = client.Menu.Get(ctx, parent.ID)
	require.NoError(t, err)
	require.Nil(t, dbRow.ParentID, "成环写入必须被挡在落库之前")
}

// TestDeleteMenu_StateAndTenantSemantics 锁住 DELETE /menus/{id} 的三条失败语义：
// 还有子菜单是 conflict（原先是裸 fmt.Errorf，响应兜底成 500/5001），
// 未知 ID 与跨租户 ID 都按未命中拒绝（原先按 0 行影响静默返回成功）。
func TestDeleteMenu_StateAndTenantSemantics(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	svc := NewMenuService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("Menu Delete Tenant").SetCode("menu-del").
		SetDomain("menu-del.example.com").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	tenantB, err := client.Tenant.Create().
		SetName("Menu Delete Tenant B").SetCode("menu-del-b").
		SetDomain("menu-del-b.example.com").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	parent, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{Name: "工单管理", Path: "/tickets"}, tenant.ID)
	require.NoError(t, err)
	child, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{
		Name: "我的工单", Path: "/tickets/mine", ParentID: intRef(parent.ID),
	}, tenant.ID)
	require.NoError(t, err)
	foreign, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{Name: "他租户菜单", Path: "/other"}, tenantB.ID)
	require.NoError(t, err)

	err = svc.DeleteMenu(ctx, parent.ID, tenant.ID)
	var bizErr *common.BusinessError
	require.True(t, errors.As(err, &bizErr), "有子菜单应返回业务 conflict，实际: %v", err)
	require.Equal(t, common.ConflictCode, bizErr.Code)
	require.Equal(t, "请先删除子菜单", bizErr.Message)
	_, err = client.Menu.Get(ctx, parent.ID)
	require.NoError(t, err, "冲突拒绝不得删掉父菜单")

	var notFound *ent.NotFoundError
	err = svc.DeleteMenu(ctx, 999999, tenant.ID)
	require.True(t, errors.As(err, &notFound), "未知菜单应返回 not found，实际: %v", err)

	err = svc.DeleteMenu(ctx, foreign.ID, tenant.ID)
	require.True(t, errors.As(err, &notFound), "跨租户菜单应按未命中拒绝，实际: %v", err)
	_, err = client.Menu.Get(ctx, foreign.ID)
	require.NoError(t, err, "他租户菜单不得被删除")

	require.NoError(t, svc.DeleteMenu(ctx, child.ID, tenant.ID))
	require.NoError(t, svc.DeleteMenu(ctx, parent.ID, tenant.ID))
	_, err = client.Menu.Get(ctx, child.ID)
	require.True(t, ent.IsNotFound(err), "叶子菜单删除后不应存在")
	_, err = client.Menu.Get(ctx, parent.ID)
	require.True(t, ent.IsNotFound(err), "子菜单清空后父菜单应可删除")
	_, err = client.Menu.Get(ctx, foreign.ID)
	require.NoError(t, err, "删除操作不得波及他租户")
}

// 迁移自共享 service 包的测试辅助（包私有，跨包不可见，须在本域重建）。
// 前缀与 service/enttest_dsn_test.go 的 svc_test_ 区分，避免跨包同名内存库串数据。
var rbacTestDBCounter int64

func testDSN() string {
	return fmt.Sprintf("file:rbac_test_%d?mode=memory&cache=shared&_fk=1", atomic.AddInt64(&rbacTestDBCounter, 1))
}

// ptr 原本定义在 service/user_service_table_test.go，随菜单测试迁入后须在本包重建。
func ptr(s string) *string { return &s }

func seedMenuPermission(t *testing.T, client *ent.Client, tenantID int, code string) {
	t.Helper()
	parts := strings.SplitN(code, ":", 2)
	if len(parts) != 2 {
		t.Fatalf("测试权限码必须是 resource:action，实际 %q", code)
	}
	_, err := client.Permission.Create().
		SetCode(code).SetName(code).SetResource(parts[0]).SetAction(parts[1]).
		SetTenantID(tenantID).Save(context.Background())
	require.NoError(t, err)
}

func menuTenant(t *testing.T, client *ent.Client, name, code string) *ent.Tenant {
	t.Helper()
	tenant, err := client.Tenant.Create().
		SetName(name).SetCode(code).SetDomain(code + ".example.com").SetStatus("active").
		Save(context.Background())
	require.NoError(t, err)
	return tenant
}

// 权限码自由输入的 P1：AutoComplete 可提交任意字符串，服务端必须只接受
// 当前租户 permissions 表里已登记的码；空值仍表示「对所有登录用户可见」。
func TestMenuPermissionCodeMustBeRegistered(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	svc := NewMenuService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()
	tenant := menuTenant(t, client, "Menu Perm Tenant", "menu-perm")

	bogus := "ticket:totally-bogus"
	_, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{
		Name: "越权菜单", Path: "/bogus", PermissionCode: &bogus,
	}, tenant.ID)
	require.Error(t, err, "未登记权限码必须拒绝")
	var invalid *common.AppError
	require.True(t, errors.As(err, &invalid), "应返回参数错误，实际: %v", err)
	require.Equal(t, http.StatusBadRequest, invalid.HTTPStatus)
	count, err := client.Menu.Query().Where(menu.TenantID(tenant.ID)).Count(ctx)
	require.NoError(t, err)
	require.Zero(t, count, "被拒绝的创建不得落库")

	seedMenuPermission(t, client, tenant.ID, "ticket:read")
	registered := " ticket:read "
	created, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{
		Name: "工单管理", Path: "/tickets", PermissionCode: &registered,
	}, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, "ticket:read", *created.PermissionCode, "权限码落库前应 trim")

	// 更新同样受闸门约束，且拒绝时不改任何字段
	name := "改名不应落库"
	_, err = svc.UpdateMenu(ctx, created.ID, &dto.UpdateMenuRequest{Name: &name, PermissionCode: &bogus}, tenant.ID)
	require.Error(t, err, "更新时的未登记权限码必须拒绝")
	dbRow, err := client.Menu.Get(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, "工单管理", dbRow.Name, "整次更新应 fail-closed")
	require.Equal(t, "ticket:read", dbRow.PermissionCode)
}

// 侧栏只渲染两级：创建时不能把菜单挂到二级菜单下，更新时也不能把带子树的
// 顶级菜单挂到另一顶级菜单下（否则它的子项会变成第三级并静默消失）。
func TestMenuDepthConvergesToTwoLevels(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	svc := NewMenuService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()
	tenant := menuTenant(t, client, "Menu Depth Tenant", "menu-depth")

	parent, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{Name: "工单", Path: "/tickets"}, tenant.ID)
	require.NoError(t, err)
	child, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{
		Name: "我的工单", Path: "/tickets/mine", ParentID: intRef(parent.ID),
	}, tenant.ID)
	require.NoError(t, err)

	_, err = svc.CreateMenu(ctx, &dto.CreateMenuRequest{
		Name: "三级菜单", Path: "/tickets/mine/detail", ParentID: intRef(child.ID),
	}, tenant.ID)
	require.Error(t, err, "不能创建第三级菜单")
	require.Contains(t, err.Error(), "两级")

	other, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{Name: "事件", Path: "/incidents"}, tenant.ID)
	require.NoError(t, err)
	_, err = svc.UpdateMenu(ctx, parent.ID, &dto.UpdateMenuRequest{ParentID: intRef(other.ID)}, tenant.ID)
	require.Error(t, err, "带子树的菜单不能再挂到其它菜单下")
	dbParent, err := client.Menu.Get(ctx, parent.ID)
	require.NoError(t, err)
	require.Nil(t, dbParent.ParentID, "被拒绝的移动不得改库")

	// 叶子子菜单在顶级之间移动仍然合法
	_, err = svc.UpdateMenu(ctx, child.ID, &dto.UpdateMenuRequest{ParentID: intRef(other.ID)}, tenant.ID)
	require.NoError(t, err)
	dbChild, err := client.Menu.Get(ctx, child.ID)
	require.NoError(t, err)
	require.Equal(t, other.ID, *dbChild.ParentID)
}

// TestUpdateMenu_ClosingParentWithActiveChildren 锁住「关父菜单=关掉整棵子树」的交互守卫。
// GetUserMenus 只消费 enabled+visible 的行并回填父节点；父级一旦被禁用或隐藏，
// 子菜单就失去父节点而被 buildMenuTree 丢弃——界面上只改了一个开关，
// 实际消失了整个功能分组。这里要求与删除同口径：先处理子项。
func TestUpdateMenu_ClosingParentWithActiveChildren(t *testing.T) {
	client := enttest.Open(t, "sqlite3", testDSN())
	defer client.Close()
	svc := NewMenuService(client, zaptest.NewLogger(t).Sugar())
	ctx := context.Background()
	no := false
	yes := true

	tenant, err := client.Tenant.Create().
		SetName("Menu Parent Guard").SetCode("menu-parent-guard").
		SetDomain("menu-parent-guard.example.com").SetStatus("active").Save(ctx)
	require.NoError(t, err)

	parent, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{Name: "工单管理", Path: "/tickets"}, tenant.ID)
	require.NoError(t, err)
	child, err := svc.CreateMenu(ctx, &dto.CreateMenuRequest{
		Name: "我的工单", Path: "/tickets/mine", ParentID: intRef(parent.ID),
	}, tenant.ID)
	require.NoError(t, err)

	assertConflict := func(req *dto.UpdateMenuRequest) {
		t.Helper()
		_, err := svc.UpdateMenu(ctx, parent.ID, req, tenant.ID)
		var bizErr *common.BusinessError
		require.True(t, errors.As(err, &bizErr), "应返回业务 conflict，实际: %v", err)
		require.Equal(t, common.ConflictCode, bizErr.Code)
		require.Contains(t, bizErr.Message, "子菜单")
		dbParent, dbErr := client.Menu.Get(ctx, parent.ID)
		require.NoError(t, dbErr)
		require.True(t, dbParent.IsEnabled, "被拒绝的关闭不得改启用态")
		require.True(t, dbParent.IsVisible, "被拒绝的关闭不得改可见态")
	}

	assertConflict(&dto.UpdateMenuRequest{IsEnabled: &no})
	assertConflict(&dto.UpdateMenuRequest{IsVisible: &no})
	assertConflict(&dto.UpdateMenuRequest{IsEnabled: &no, IsVisible: &no})

	// 子项先关掉后，父级可以关闭；叶子菜单没有子项，也允许直接关闭。
	_, err = svc.UpdateMenu(ctx, child.ID, &dto.UpdateMenuRequest{IsEnabled: &no}, tenant.ID)
	require.NoError(t, err)
	_, err = svc.UpdateMenu(ctx, parent.ID, &dto.UpdateMenuRequest{IsEnabled: &no}, tenant.ID)
	require.NoError(t, err)
	dbParent, err := client.Menu.Get(ctx, parent.ID)
	require.NoError(t, err)
	require.False(t, dbParent.IsEnabled)

	_, err = svc.UpdateMenu(ctx, child.ID, &dto.UpdateMenuRequest{IsEnabled: &yes}, tenant.ID)
	require.NoError(t, err, "叶子菜单重新启用不应被父菜单守卫拦截")
}
