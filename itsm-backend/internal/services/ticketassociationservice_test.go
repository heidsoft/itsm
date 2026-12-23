package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	baseent "entgo.io/ent"
	_ "github.com/mattn/go-sqlite3"
	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTicketAssociationService_ConfigurationItemAssociations(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", "file:ticketassoc?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	tenant := createTicketAssociationTenant(t, ctx, client, "assoc")
	user := createTicketAssociationUser(t, ctx, client, tenant.ID, "assoc-user")
	ciType := createTicketAssociationCIType(t, ctx, client, tenant.ID, "server")
	ticket := createTicketAssociationTicket(t, ctx, client, tenant.ID, user.ID, "TKT-ASSOC-001")
	ci1 := createTicketAssociationCI(t, ctx, client, tenant.ID, ciType.ID, "web-01", "SN-001")
	ci2 := createTicketAssociationCI(t, ctx, client, tenant.ID, ciType.ID, "db-01", "SN-002")

	service := NewTicketAssociationService(client)

	err := service.AddConfigurationItem(ctx, ticket.ID, ci1.ID, tenant.ID)
	require.NoError(t, err)

	items, err := service.GetConfigurationItems(ctx, ticket.ID, tenant.ID)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, ci1.ID, items[0].ID)
	assert.Equal(t, "server", items[0].CIType)

	err = service.SetConfigurationItems(ctx, ticket.ID, []int{ci2.ID}, tenant.ID)
	require.NoError(t, err)

	items, err = service.GetConfigurationItems(ctx, ticket.ID, tenant.ID)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, ci2.ID, items[0].ID)

	err = service.RemoveConfigurationItem(ctx, ticket.ID, ci2.ID, tenant.ID)
	require.NoError(t, err)

	items, err = service.GetConfigurationItems(ctx, ticket.ID, tenant.ID)
	require.NoError(t, err)
	assert.Empty(t, items)
}

func TestTicketAssociationService_RejectsCrossTenantConfigurationItemAssociation(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", "file:ticketassoc-cross?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	tenantA := createTicketAssociationTenant(t, ctx, client, "tenant-a")
	tenantB := createTicketAssociationTenant(t, ctx, client, "tenant-b")
	user := createTicketAssociationUser(t, ctx, client, tenantA.ID, "user-a")
	ciTypeA := createTicketAssociationCIType(t, ctx, client, tenantA.ID, "server-a")
	ciTypeB := createTicketAssociationCIType(t, ctx, client, tenantB.ID, "server-b")
	ticket := createTicketAssociationTicket(t, ctx, client, tenantA.ID, user.ID, "TKT-ASSOC-002")
	foreignCI := createTicketAssociationCI(t, ctx, client, tenantB.ID, ciTypeB.ID, "foreign-ci", "SN-100")
	_ = ciTypeA

	service := NewTicketAssociationService(client)

	err := service.AddConfigurationItem(ctx, ticket.ID, foreignCI.ID, tenantA.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "配置项不存在")

	items, err := service.GetConfigurationItems(ctx, ticket.ID, tenantA.ID)
	require.NoError(t, err)
	assert.Empty(t, items)
}

// TestTicketAssociationService_RejectsForeignTenantTicketReads 覆盖租户收敛的基础不变量：
// 所有关联读写都必须先按调用者租户定位工单，而不是先按 ID 取行再决定是否过滤。
// router/ticket_relations_tenant_scope_route_test.go 在同一不变量上打真实 HTTP 端点。
func TestTicketAssociationService_RejectsForeignTenantTicketReads(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", "file:ticketassoc-tenant?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	tenantA := createTicketAssociationTenant(t, ctx, client, "read-a")
	tenantB := createTicketAssociationTenant(t, ctx, client, "read-b")
	userA := createTicketAssociationUser(t, ctx, client, tenantA.ID, "read-user-a")
	ticketA := createTicketAssociationTicket(t, ctx, client, tenantA.ID, userA.ID, "TKT-READ-A")
	// 乙租户的一行把 parent_ticket_id 指向甲租户的工单：缺少租户谓词时
	// getChildrenTree 会把它当成自己的子工单返回。
	foreignChild := createTicketAssociationTicket(t, ctx, client, tenantB.ID, userA.ID, "TKT-READ-B")
	if _, err := client.Ticket.UpdateOne(foreignChild).SetParentTicketID(ticketA.ID).Save(ctx); err != nil {
		t.Fatalf("注入跨租户口子工单失败: %v", err)
	}

	service := NewTicketAssociationService(client)

	err := service.UpdateTicketAssociations(ctx, ticketA.ID, tenantB.ID, &UpdateAssociationsRequest{})
	requireTicketAssociationNotFound(t, err)

	_, err = service.GetRelatedTickets(ctx, ticketA.ID, tenantB.ID)
	requireTicketAssociationNotFound(t, err)

	_, err = service.GetConfigurationItems(ctx, ticketA.ID, tenantB.ID)
	requireTicketAssociationNotFound(t, err)

	// 同租户读取不受影响，且子工单里不出现对方租户的行。
	deps, err := service.GetTicketDependencies(ctx, ticketA.ID, tenantA.ID)
	require.NoError(t, err)
	for _, item := range deps.ChildrenTree {
		assert.Equal(t, tenantA.ID, item.TenantID, "childrenTree 不得包含其他租户的行")
	}
	assert.Empty(t, deps.ChildrenTree)

	// 缺少租户上下文（<=0）必须 fail-closed，而不是退化成无租户过滤的全库读取。
	_, err = service.GetTicketDependencies(ctx, ticketA.ID, 0)
	requireTicketAssociationNotFound(t, err)
}

func TestTicketAssociationService_MaintainsBidirectionalRelatedTickets(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", "file:ticketassoc-related?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	tenant := createTicketAssociationTenant(t, ctx, client, "related")
	user := createTicketAssociationUser(t, ctx, client, tenant.ID, "related-user")
	ticketA := createTicketAssociationTicket(t, ctx, client, tenant.ID, user.ID, "TKT-REL-001")
	ticketB := createTicketAssociationTicket(t, ctx, client, tenant.ID, user.ID, "TKT-REL-002")
	ticketC := createTicketAssociationTicket(t, ctx, client, tenant.ID, user.ID, "TKT-REL-003")
	service := NewTicketAssociationService(client)

	require.NoError(t, service.UpdateTicketAssociations(ctx, ticketA.ID, tenant.ID, &UpdateAssociationsRequest{RelatedIDs: []int{ticketB.ID}}))
	relatedToB, err := service.GetRelatedTickets(ctx, ticketB.ID, tenant.ID)
	require.NoError(t, err)
	require.Len(t, relatedToB, 1)
	assert.Equal(t, ticketA.ID, relatedToB[0].ID)

	require.NoError(t, service.UpdateTicketAssociations(ctx, ticketA.ID, tenant.ID, &UpdateAssociationsRequest{RelatedIDs: []int{ticketC.ID}}))
	relatedToB, err = service.GetRelatedTickets(ctx, ticketB.ID, tenant.ID)
	require.NoError(t, err)
	assert.Empty(t, relatedToB)
	relatedToC, err := service.GetRelatedTickets(ctx, ticketC.ID, tenant.ID)
	require.NoError(t, err)
	require.Len(t, relatedToC, 1)
	assert.Equal(t, ticketA.ID, relatedToC[0].ID)
}

func TestTicketAssociationService_RejectsInvalidParentRelationships(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", "file:ticketassoc-parent?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	tenant := createTicketAssociationTenant(t, ctx, client, "parent")
	otherTenant := createTicketAssociationTenant(t, ctx, client, "parent-other")
	user := createTicketAssociationUser(t, ctx, client, tenant.ID, "parent-user")
	otherUser := createTicketAssociationUser(t, ctx, client, otherTenant.ID, "parent-other-user")
	ticketA := createTicketAssociationTicket(t, ctx, client, tenant.ID, user.ID, "TKT-PARENT-001")
	ticketB := createTicketAssociationTicket(t, ctx, client, tenant.ID, user.ID, "TKT-PARENT-002")
	foreignTicket := createTicketAssociationTicket(t, ctx, client, otherTenant.ID, otherUser.ID, "TKT-PARENT-003")
	service := NewTicketAssociationService(client)

	err := service.UpdateTicketAssociations(ctx, ticketA.ID, tenant.ID, &UpdateAssociationsRequest{ParentID: &ticketA.ID})
	require.ErrorContains(t, err, "自己的父工单")

	err = service.UpdateTicketAssociations(ctx, ticketA.ID, tenant.ID, &UpdateAssociationsRequest{ParentID: &foreignTicket.ID})
	require.ErrorContains(t, err, "父工单不存在")

	require.NoError(t, service.UpdateTicketAssociations(ctx, ticketB.ID, tenant.ID, &UpdateAssociationsRequest{ParentID: &ticketA.ID}))
	err = service.UpdateTicketAssociations(ctx, ticketA.ID, tenant.ID, &UpdateAssociationsRequest{ParentID: &ticketB.ID})
	require.ErrorContains(t, err, "不能形成循环")
}

func createTicketAssociationTenant(t *testing.T, ctx context.Context, client *ent.Client, code string) *ent.Tenant {
	t.Helper()
	tenant, err := client.Tenant.Create().
		SetName(code).
		SetCode(code).
		SetDomain(code + ".example.com").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)
	return tenant
}

func createTicketAssociationUser(t *testing.T, ctx context.Context, client *ent.Client, tenantID int, username string) *ent.User {
	t.Helper()
	user, err := client.User.Create().
		SetUsername(username).
		SetEmail(username + "@example.com").
		SetName(username).
		SetPasswordHash("hash").
		SetRole("agent").
		SetActive(true).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return user
}

func createTicketAssociationCIType(t *testing.T, ctx context.Context, client *ent.Client, tenantID int, name string) *ent.CIType {
	t.Helper()
	ciType, err := client.CIType.Create().
		SetName(name).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return ciType
}

func createTicketAssociationTicket(t *testing.T, ctx context.Context, client *ent.Client, tenantID, requesterID int, number string) *ent.Ticket {
	t.Helper()
	ticket, err := client.Ticket.Create().
		SetTitle(number).
		SetDescription("ticket for associations").
		SetPriority("medium").
		SetType("incident").
		SetStatus("open").
		SetTicketNumber(number).
		SetRequesterID(requesterID).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return ticket
}

func createTicketAssociationCI(t *testing.T, ctx context.Context, client *ent.Client, tenantID, ciTypeID int, name, serial string) *ent.ConfigurationItem {
	t.Helper()
	ci, err := client.ConfigurationItem.Create().
		SetName(name).
		SetCiTypeID(ciTypeID).
		SetCiType("server").
		SetStatus("active").
		SetSerialNumber(serial).
		SetTenantID(tenantID).
		Save(ctx)
	require.NoError(t, err)
	return ci
}

// requireTicketAssociationNotFound 断言错误是可分类的 4004 业务拒绝，而不是一条会
// 被 router 映射成 500/5001 并透出底层错误串的裸 error。
func requireTicketAssociationNotFound(t *testing.T, err error) {
	t.Helper()

	var bizErr *common.BusinessError
	require.True(t, errors.As(err, &bizErr), "必须是可分类的业务拒绝: %v", err)
	assert.Equal(t, common.NotFoundCode, bizErr.Code)
}

// ==================== QA-0391：SetConfigurationItems 清边写路径租户收窄（TOCTOU 回归） ====================

// ciAssociationTakeover 在第一次 ConfigurationItemQuery 命中目标 CI 后，把该 CI
// 搬到他租，模拟 SetConfigurationItems 读校验与 491 行裸 UpdateOneID 清边写之间
// 的 TOCTOU 窗口。同文件 linkUpdateMutation 已带租户谓词，唯独清旧边这处遗漏。
type ciAssociationTakeover struct {
	client   *ent.Client
	armed    bool
	fired    bool
	targetID int
	toTenant int
}

func (i *ciAssociationTakeover) Intercept() baseent.Interceptor {
	return baseent.InterceptFunc(func(next baseent.Querier) baseent.Querier {
		return baseent.QuerierFunc(func(ctx context.Context, q baseent.Query) (baseent.Value, error) {
			value, err := next.Query(ctx, q)
			if err != nil || !i.armed || i.fired {
				return value, err
			}
			if _, ok := q.(*ent.ConfigurationItemQuery); !ok {
				return value, err
			}
			hit := false
			switch v := value.(type) {
			case *ent.ConfigurationItem:
				hit = v != nil && v.ID == i.targetID
			case []*ent.ConfigurationItem:
				for _, ci := range v {
					if ci != nil && ci.ID == i.targetID {
						hit = true
					}
				}
			}
			if !hit {
				return value, err
			}
			i.fired = true
			_, moveErr := i.client.ConfigurationItem.UpdateOneID(i.targetID).
				SetTenantID(i.toTenant).Save(ctx)
			if moveErr != nil {
				return value, moveErr
			}
			return value, nil
		})
	})
}

// QA-0391：SetConfigurationItems 先用租户读校验查出「现有关联 CI」（485 行查询带
// TenantIDEQ），随后 491 行清旧边却是裸 UpdateOneID。读校验与清边写之间 CI 归属
// 变化时，本租请求会改写他租 CI 的工单关联边。
func TestSetConfigurationItemsClearEdgeCarriesTenantScope(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:ci_assoc_guard_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	defer client.Close()

	tenantA := createTicketAssociationTenant(t, ctx, client, "qa391a")
	tenantB := createTicketAssociationTenant(t, ctx, client, "qa391b")
	user := createTicketAssociationUser(t, ctx, client, tenantA.ID, "qa391-user")
	ciType := createTicketAssociationCIType(t, ctx, client, tenantA.ID, "server")
	ticket := createTicketAssociationTicket(t, ctx, client, tenantA.ID, user.ID, "TKT-QA391-001")
	ci1 := createTicketAssociationCI(t, ctx, client, tenantA.ID, ciType.ID, "qa391-01", "SN-QA391-001")
	ci2 := createTicketAssociationCI(t, ctx, client, tenantA.ID, ciType.ID, "qa391-02", "SN-QA391-002")

	svc := NewTicketAssociationService(client)
	// 先建立 ci1 的现有关联，SetConfigurationItems 才会走「清旧边」分支。
	require.NoError(t, svc.AddConfigurationItem(ctx, ticket.ID, ci1.ID, tenantA.ID))

	takeover := &ciAssociationTakeover{client: client, targetID: ci1.ID, toTenant: tenantB.ID}
	client.Intercept(takeover.Intercept())
	takeover.armed = true

	// 换成 ci2：先触发「查现有 → 清 ci1 旧边（目标行在读后迁他租）」→ 再加 ci2。
	err := svc.SetConfigurationItems(ctx, ticket.ID, []int{ci2.ID}, tenantA.ID)
	require.Error(t, err, "清旧边写必须按租户收窄：读校验后 CI 归属已变，裸写即越权")
	require.True(t, takeover.fired, "TOCTOU 拦截器必须真实触发，否则用例无判别力")

	after, getErr := client.ConfigurationItem.Get(ctx, ci1.ID)
	require.NoError(t, getErr)
	require.Equal(t, tenantB.ID, after.TenantID)
}
