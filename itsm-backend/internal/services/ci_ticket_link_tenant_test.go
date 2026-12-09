// Package service 的「配置项 ↔ 工单」关联写路径租户约束回归测试（V4.0 r23）。
//
// 背景：CMDB 关联是跨模块本体闭环（故障 → 配置项 → 工单）的落地通道，三个写入
// 入口分别是 CMDB 侧 LinkTicketToCI / UnlinkTicketFromCI、工单关联服务
// AddConfigurationItem / RemoveConfigurationItem，以及事件侧 LinkIncidentCIs。
// 这些入口都先做了一次「按租户读存在性」的校验，然后把写入交给
// `ConfigurationItem.UpdateOneID(ci.ID)`。
//
// 缺陷形态：ent 的 UpdateOneID 只按主键定位，**不会**追加任何谓词。读校验通过
// 并不等于写语句本身受租户约束——只要读校验被放宽（例如有人把
// getConfigurationItemForAssociation 的租户过滤删掉、或换成只按 ID 查），写路径
// 就直接变成跨租户边注入：A 租户的工单被挂到 B 租户的配置项上，B 租户的拓扑/
// 影响面分析里会凭空出现 A 租户的工单号。
//
// 本文件钉住的契约（每个用例都同时断言「拒绝」与「零副作用」）：
//  1. 跨租户 CI × 本租户工单 被拒绝，且两端边表都不新增行；
//  2. 跨租户工单 × 本租户 CI 被拒绝（两个方向都堵，避免只堵一侧）；
//  3. 反方向移除不能跨租户解绑（越权删除比越权写入更隐蔽）；
//  4. 跨租户 CI 加入事件被拒绝，且 ci_incidents 不新增行；
//  5. 同租户正控制：关联成功并可见，证明上面的拒绝不是「一律失败」。
//
// 写语句上的租户谓词是本轮修复的实质：把用例里「放宽读校验」的那一步去掉，
// 用例仍然应当全绿——因为约束钉在 UPDATE 上，而不依赖校验函数保持正确。
package service

import (
	"context"
	"testing"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/enttest"
	entticket "itsm-backend/ent/ticket"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// ciLinkFixture 两个租户各一套 CI / 工单 / 事件，用于双向越权用例。
type ciLinkFixture struct {
	client *ent.Client
	svc    *ConfigurationItemService
	assoc  *TicketAssociationService
	sla    *IncidentService

	tenantA *ent.Tenant
	tenantB *ent.Tenant

	ciA     *ent.ConfigurationItem
	ciB     *ent.ConfigurationItem
	ticketA *ent.Ticket
	ticketB *ent.Ticket
	userA   *ent.User
	userB   *ent.User
}

func newCILinkFixture(t *testing.T) *ciLinkFixture {
	t.Helper()
	ctx := context.Background()
	logger := zaptest.NewLogger(t).Sugar()

	// 每个用例独立的内存库：共享 cache 时要显式唯一化，否则并行用例互相污染。
	client := enttest.Open(t, "sqlite3", "file:ci_link_tenant_"+t.Name()+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(ctx))

	tenantA := client.Tenant.Create().SetName("租户A").SetCode("ci-link-a-" + t.Name()).
		SetDomain("a.example.com").SetStatus("active").SaveX(ctx)
	tenantB := client.Tenant.Create().SetName("租户B").SetCode("ci-link-b-" + t.Name()).
		SetDomain("b.example.com").SetStatus("active").SaveX(ctx)

	userA := client.User.Create().SetUsername("ci-link-a-" + t.Name()).SetEmail("a@example.com").
		SetName("A").SetPasswordHash("h").SetRole("agent").SetActive(true).SetTenantID(tenantA.ID).SaveX(ctx)
	userB := client.User.Create().SetUsername("ci-link-b-" + t.Name()).SetEmail("b@example.com").
		SetName("B").SetPasswordHash("h").SetRole("agent").SetActive(true).SetTenantID(tenantB.ID).SaveX(ctx)

	typeA := client.CIType.Create().SetName("服务器-A-" + t.Name()).SetTenantID(tenantA.ID).SaveX(ctx)
	typeB := client.CIType.Create().SetName("服务器-B-" + t.Name()).SetTenantID(tenantB.ID).SaveX(ctx)

	ciA := client.ConfigurationItem.Create().SetName("A-业务机").SetCiType("server").
		SetCiTypeID(typeA.ID).SetCriticality("medium").SetStatus("in_service").
		SetEnvironment("production").SetTenantID(tenantA.ID).SaveX(ctx)
	ciB := client.ConfigurationItem.Create().SetName("B-业务机").SetCiType("server").
		SetCiTypeID(typeB.ID).SetCriticality("medium").SetStatus("in_service").
		SetEnvironment("production").SetTenantID(tenantB.ID).SaveX(ctx)

	ticketA := client.Ticket.Create().SetTicketNumber("TKT-CILINK-A-1").SetTitle("A 工单").
		SetType("incident").SetPriority("high").SetStatus("open").
		SetRequesterID(userA.ID).SetTenantID(tenantA.ID).SaveX(ctx)
	ticketB := client.Ticket.Create().SetTicketNumber("TKT-CILINK-B-1").SetTitle("B 工单").
		SetType("incident").SetPriority("high").SetStatus("open").
		SetRequesterID(userB.ID).SetTenantID(tenantB.ID).SaveX(ctx)

	return &ciLinkFixture{
		client:  client,
		svc:     NewConfigurationItemService(client, logger, NewCIHistoryService(client, logger), NewCITagService(client, logger)),
		assoc:   NewTicketAssociationService(client),
		sla:     NewIncidentService(client, logger, nil),
		tenantA: tenantA,
		tenantB: tenantB,
		ciA:     ciA,
		ciB:     ciB,
		ticketA: ticketA,
		ticketB: ticketB,
		userA:   userA,
		userB:   userB,
	}
}

// assertCIHasNoTickets 断言配置项上没有任何工单边（零副作用）。
func assertCIHasNoTickets(t *testing.T, client *ent.Client, ciID int, note string) {
	t.Helper()
	n, err := client.ConfigurationItem.Query().Where(configurationitem.IDEQ(ciID)).QueryTickets().Count(context.Background())
	require.NoError(t, err)
	assert.Zero(t, n, "%s：配置项 %d 不应挂任何工单", note, ciID)
}

// TestLinkTicketToCICrossTenantRejected 跨租户 CI × 本租户工单必须拒绝且零副作用。
//
// 这是最直接的 IDOR 形态：A 租户拥有 ticketA，攻击者在请求体里把 ci_id 改成
// B 租户的配置项主键。旧实现在 getConfigurationItemForAssociation 里拦；本轮把
// 约束同时钉在 UPDATE 的租户谓词上，因此即使前置换成只按 ID 查也仍然拒绝。
func TestLinkTicketToCICrossTenantRejected(t *testing.T) {
	fx := newCILinkFixture(t)
	ctx := context.Background()

	err := fx.svc.LinkTicketToCI(ctx, fx.tenantA.ID, fx.ciB.ID, fx.ticketA.ID)
	require.Error(t, err, "跨租户关联必须失败")

	var biz *common.BusinessError
	require.ErrorAs(t, err, &biz, "必须是业务错误，不能落成 500")
	assert.Equal(t, common.NotFoundCode, biz.Code, "对外口径应为 not-found，不得泄露目标存在性")

	assertCIHasNoTickets(t, fx.client, fx.ciB.ID, "跨租户写入")
	assertCIHasNoTickets(t, fx.client, fx.ciA.ID, "跨租户写入")
}

// TestAddConfigurationItemCrossTenantRejected 两个方向都堵：CI 与工单分属不同租户。
func TestAddConfigurationItemCrossTenantRejected(t *testing.T) {
	fx := newCILinkFixture(t)
	ctx := context.Background()

	t.Run("他租户CI", func(t *testing.T) {
		err := fx.assoc.AddConfigurationItem(ctx, fx.ticketA.ID, fx.ciB.ID, fx.tenantA.ID)
		require.Error(t, err)
		assertCIHasNoTickets(t, fx.client, fx.ciB.ID, "他租户 CI")
	})

	t.Run("他租户工单", func(t *testing.T) {
		// 用本租户上下文 A 去动 B 的工单：写路径若只看 CI 归属就会放行。
		err := fx.assoc.AddConfigurationItem(ctx, fx.ticketB.ID, fx.ciA.ID, fx.tenantA.ID)
		require.Error(t, err)
		assertCIHasNoTickets(t, fx.client, fx.ciA.ID, "他租户工单")
	})
}

// TestUnlinkTicketFromCICrossTenantRejected 越权删除：移除同样必须受租户约束。
func TestUnlinkTicketFromCICrossTenantRejected(t *testing.T) {
	fx := newCILinkFixture(t)
	ctx := context.Background()

	// 先在 B 租户内建立一条合法关联，再尝试用 A 租户身份解绑。
	require.NoError(t, fx.svc.LinkTicketToCI(ctx, fx.tenantB.ID, fx.ciB.ID, fx.ticketB.ID))
	n, err := fx.client.ConfigurationItem.Query().Where(configurationitem.IDEQ(fx.ciB.ID)).QueryTickets().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n, "前置：B 租户内的合法关联应已建立")

	err = fx.svc.UnlinkTicketFromCI(ctx, fx.tenantA.ID, fx.ciB.ID, fx.ticketB.ID)
	require.Error(t, err, "跨租户解绑必须失败")

	n, err = fx.client.ConfigurationItem.Query().Where(configurationitem.IDEQ(fx.ciB.ID)).QueryTickets().Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "越权解绑不得删除既有合法关联")
}

// TestRemoveConfigurationItemCrossTenantRejected 工单关联服务的移除路径同理。
func TestRemoveConfigurationItemCrossTenantRejected(t *testing.T) {
	fx := newCILinkFixture(t)
	ctx := context.Background()

	require.NoError(t, fx.assoc.AddConfigurationItem(ctx, fx.ticketB.ID, fx.ciB.ID, fx.tenantB.ID))

	err := fx.assoc.RemoveConfigurationItem(ctx, fx.ticketB.ID, fx.ciB.ID, fx.tenantA.ID)
	require.Error(t, err, "跨租户移除必须失败")

	n, err := fx.client.ConfigurationItem.Query().Where(configurationitem.IDEQ(fx.ciB.ID)).QueryTickets().Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "越权移除不得解绑既有合法关联")
}

// TestLinkIncidentCIsCrossTenantRejected 事件侧关联：CI 与事件必须同租户。
func TestLinkIncidentCIsCrossTenantRejected(t *testing.T) {
	fx := newCILinkFixture(t)
	ctx := context.Background()

	incidentA := fx.client.Incident.Create().SetIncidentNumber("INC-CILINK-A-1").
		SetTitle("A 事件").SetDescription("d").SetStatus("open").SetPriority("high").
		SetReporterID(fx.userA.ID).SetTenantID(fx.tenantA.ID).SaveX(ctx)

	err := fx.sla.LinkIncidentCIs(ctx, incidentA.ID, []int{fx.ciB.ID}, fx.tenantA.ID)
	require.Error(t, err, "跨租户 CI 加入事件必须失败")

	n, err := fx.client.ConfigurationItem.Query().Where(configurationitem.IDEQ(fx.ciB.ID)).QueryIncidents().Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "跨租户关联不得在 ci_incidents 留下行")
}

// TestLinkIncidentCIsDedupesInput 重复 id 不应被误判成「配置项不存在」。
//
// 旧实现用 `count != len(ciIDs)` 比较：同一 id 传两次时 count 恒为 1、len 为 2，
// 合法请求被判失败。去重后比较的是唯一 id 数。
func TestLinkIncidentCIsDedupesInput(t *testing.T) {
	fx := newCILinkFixture(t)
	ctx := context.Background()

	incidentA := fx.client.Incident.Create().SetIncidentNumber("INC-CILINK-A-2").
		SetTitle("A 事件-去重").SetDescription("d").SetStatus("open").SetPriority("high").
		SetReporterID(fx.userA.ID).SetTenantID(fx.tenantA.ID).SaveX(ctx)

	require.NoError(t, fx.sla.LinkIncidentCIs(ctx, incidentA.ID, []int{fx.ciA.ID, fx.ciA.ID}, fx.tenantA.ID),
		"重复 id 是合法入参，不应判为配置项不存在")

	n, err := fx.client.ConfigurationItem.Query().Where(configurationitem.IDEQ(fx.ciA.ID)).QueryIncidents().Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "重复 id 只应建立一条关联")
}

// TestLinkTicketToCISurvivesRelaxedReadCheck 是本轮修复的**判别性**用例。
//
// 上面那些「跨租户被拒绝」的用例有一个共同弱点：只要前置读校验还在，它们必然是绿的——
// 拒绝可能来自读校验、也可能来自写语句谓词，用例无法区分。也就是说，把写入端的
// 租户谓词删掉后这些用例仍然全绿（实测确认），它们证明不了写语句受到约束。
//
// 真实风险场景恰恰是「读校验被放宽」：有人把 getConfigurationItemForAssociation
// 改成只按 ID 查、或直接复用一份缓存里的 CI 实体（实体上的 TenantID 来自本租户，
// 与 UPDATE 定位到的行无关），读校验就会放行。这里直接构造这个场景——传入一个
// 「ID 指向 B 的 CI、TenantID 却是 A」的实体走写入路径：
//
//   - 写入端有租户谓词 → 谓词落空，返回 not-found，边表零写入；
//   - 写入端没有租户谓词 → UpdateOneID 只按主键命中 B 的 CI，跨租户边注入成功。
//
// 因此本用例是红的当且仅当写入端谓词被去掉，这正是我们要钉住的契约。
func TestLinkTicketToCISurvivesRelaxedReadCheck(t *testing.T) {
	fx := newCILinkFixture(t)
	ctx := context.Background()

	// 模拟「读校验只按 ID 查」后拿到的实体：主键是 B 租户的 CI，租户字段却来自 A。
	forged := &ent.ConfigurationItem{ID: fx.ciB.ID, TenantID: fx.tenantA.ID}

	_, err := fx.assoc.linkUpdateMutation(forged).AddTicketIDs(fx.ticketA.ID).Save(ctx)
	require.Error(t, err, "写语句必须自己带租户谓词；放宽读校验后仍不得跨租户写入")
	assert.True(t, ent.IsNotFound(err), "谓词落空应映射为 not-found，实际: %v", err)

	assertCIHasNoTickets(t, fx.client, fx.ciB.ID, "放宽读校验后")

	// 对照：同一实体、同一工单，租户字段正确时写入必须成功。
	// 没有这一步，「报错」可能只是「这条语句根本不能用」。
	legit := &ent.ConfigurationItem{ID: fx.ciB.ID, TenantID: fx.tenantB.ID}
	_, err = fx.assoc.linkUpdateMutation(legit).AddTicketIDs(fx.ticketB.ID).Save(ctx)
	require.NoError(t, err, "同租户写入应成功")

	n, err := fx.client.ConfigurationItem.Query().Where(configurationitem.IDEQ(fx.ciB.ID)).QueryTickets().Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "同租户写入应落库一行")
	nAttached, err := fx.client.ConfigurationItem.Query().
		Where(configurationitem.HasTicketsWith(entticket.IDEQ(fx.ticketA.ID))).Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, nAttached, "跨租户那次写入不得留下任何边")
}

// TestLinkTicketToCIWithinTenantSucceeds 正控制：同租户关联成功且双向可见。
// 没有这一条，上面所有「拒绝」都可能只是「功能整体坏掉」。
func TestLinkTicketToCIWithinTenantSucceeds(t *testing.T) {
	fx := newCILinkFixture(t)
	ctx := context.Background()

	require.NoError(t, fx.svc.LinkTicketToCI(ctx, fx.tenantA.ID, fx.ciA.ID, fx.ticketA.ID))

	n, err := fx.client.ConfigurationItem.Query().Where(configurationitem.IDEQ(fx.ciA.ID)).QueryTickets().Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "同租户关联应落库")

	require.NoError(t, fx.assoc.RemoveConfigurationItem(ctx, fx.ticketA.ID, fx.ciA.ID, fx.tenantA.ID))
	n, err = fx.client.ConfigurationItem.Query().Where(configurationitem.IDEQ(fx.ciA.ID)).QueryTickets().Count(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "同租户移除应生效")
}
