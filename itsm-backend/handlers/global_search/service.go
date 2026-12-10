package global_search

import (
	"context"

	"itsm-backend/ent"
	"itsm-backend/ent/change"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/knowledgearticle"
	"itsm-backend/ent/problem"
	"itsm-backend/ent/ticket"
	"itsm-backend/internal/datascope"
	"itsm-backend/internal/knowledgeaccess"
	"itsm-backend/middleware"
)

const perTypeLimit = 10

// Service owns the tenant-scoped global-search use case.
type Service struct {
	client *ent.Client
	// guard 知识分类可见性守卫，与知识库读面同一套分类纳管判定。
	// 由 NewService 默认装配（fail-closed 安全默认）；bootstrap 可注入共享实例。
	guard *knowledgeaccess.Guard
}

func NewService(client *ent.Client) *Service {
	return &Service{client: client, guard: knowledgeaccess.NewGuard(client, nil)}
}

// NewServiceWithGuard 用共享的知识分类可见性守卫构造服务，使纳管变更后的
// 缓存失效与知识库/AI 检索联动（推荐装配方式）。g 为 nil 时退化为无分类过滤。
func NewServiceWithGuard(client *ent.Client, g *knowledgeaccess.Guard) *Service {
	return &Service{client: client, guard: g}
}

// searchDomain 把搜索结果类型映射到该域的读权限码资源名。
//
// 全局搜索是跨域聚合面（工单/事件/问题/变更/知识），访问者只能搜到
// 自己有权读的域——搜索结果会带标题与描述正文，不是有无所谓的元数据。
// 单一源：authz 词表资源名，变更域为 change、知识域为 knowledge。
type searchDomain struct {
	Type     string
	Resource string
}

// searchDomains 固定序展开（不用 map 迭代，避免结果顺序随机）。
var searchDomains = []searchDomain{
	{Type: "ticket", Resource: "ticket"},
	{Type: "incident", Resource: "incident"},
	{Type: "problem", Resource: "problem"},
	{Type: "change", Resource: "change"},
	{Type: "knowledge", Resource: "knowledge"},
}

// allowedDomains 返回访问者有权搜索的域集合。
//
// roles 为全部生效角色（主角色 + 附加角色），判定复用统一入口
// middleware.AuthorizeResource——与路由层 RequirePermission 同一套语义
// （多角色并集、super_admin 直通、DBOnly fail-closed）。
func (s *Service) allowedDomains(ctx context.Context, tenantID int, roles []string) map[string]bool {
	allowed := make(map[string]bool, len(searchDomains))
	for _, d := range searchDomains {
		if middleware.AuthorizeResource(ctx, s.client, roles, d.Resource, "read", tenantID) {
			allowed[d.Type] = true
		}
	}
	return allowed
}

// isFullScope 判定访问者是否拥有全租户行级可见范围。
//
// roles 为全部生效角色（主角色 + 附加角色）：任一角色命中管理词表即为全量。
// 词表单源 datascope.IsDataScopeAllRole（→ domain/role.IsAdminLike），与各域
// 列表读面的判定完全一致，避免搜索面与列表面口径漂移。
func isFullScope(roles []string) bool {
	for _, r := range roles {
		if datascope.IsDataScopeAllRole(r) {
			return true
		}
	}
	return false
}

// Search 在调用者有权读的域内搜索。
//
// roles 为访问者的全部生效角色，userID 为当前用户 ID。两者缺一不可：
// roles 决定"能搜哪个域"（能力），userID + roles 决定"能搜到该域里哪些行"
// （行级范围）。搜索结果带标题与描述正文，只判能力不判范围会让同租户普通
// 用户一次搜走全租户单据正文（2026-12-10 审计缺陷）。
//
// 收窄在 SQL 层完成，与 ticket/incident/problem/change 各域列表读面同口径：
// 普通角色仅本人创建或受理，管理角色全量；userID<=0 且非全量角色 fail-closed
// 返回空集。
func (s *Service) Search(ctx context.Context, tenantID int, keyword string, roles []string, userID int) (*SearchResponse, error) {
	allowed := s.allowedDomains(ctx, tenantID, roles)
	fullScope := isFullScope(roles)
	results := make([]*SearchResult, 0)

	if allowed["ticket"] {
		query := s.client.Ticket.Query().Where(ticket.TenantID(tenantID), ticket.Or(
			ticket.TitleContainsFold(keyword), ticket.DescriptionContainsFold(keyword), ticket.TicketNumberContainsFold(keyword),
		))
		if !fullScope {
			query = datascope.ApplyTicketFilter(query, userID, 0, datascope.DataScopeOwnedOrAssigned)
		}
		tickets, err := query.Limit(perTypeLimit).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, item := range tickets {
			results = append(results, &SearchResult{ID: item.ID, Type: "ticket", Title: item.Title, Description: item.Description, Status: item.Status, TicketNumber: item.TicketNumber})
		}
	}

	if allowed["incident"] {
		query := s.client.Incident.Query().Where(incident.TenantID(tenantID), incident.Or(
			incident.TitleContainsFold(keyword), incident.DescriptionContainsFold(keyword), incident.IncidentNumberContainsFold(keyword),
		))
		if !fullScope {
			if userID <= 0 {
				query = query.Where(incident.IDEQ(-1))
			} else {
				query = query.Where(incident.Or(incident.ReporterIDEQ(userID), incident.AssigneeIDEQ(userID)))
			}
		}
		incidents, err := query.Limit(perTypeLimit).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, item := range incidents {
			results = append(results, &SearchResult{ID: item.ID, Type: "incident", Title: item.Title, Description: item.Description, Status: item.Status, TicketNumber: item.IncidentNumber})
		}
	}

	if allowed["problem"] {
		query := s.client.Problem.Query().Where(problem.TenantID(tenantID), problem.Or(
			problem.TitleContainsFold(keyword), problem.DescriptionContainsFold(keyword),
		))
		if !fullScope {
			if userID <= 0 {
				query = query.Where(problem.IDEQ(-1))
			} else {
				query = query.Where(problem.Or(problem.CreatedByEQ(userID), problem.AssigneeIDEQ(userID)))
			}
		}
		problems, err := query.Limit(perTypeLimit).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, item := range problems {
			results = append(results, &SearchResult{ID: item.ID, Type: "problem", Title: item.Title, Description: item.Description, Status: item.Status})
		}
	}

	if allowed["change"] {
		query := s.client.Change.Query().Where(change.TenantID(tenantID), change.Or(
			change.TitleContainsFold(keyword), change.DescriptionContainsFold(keyword),
		))
		if !fullScope {
			if userID <= 0 {
				query = query.Where(change.IDEQ(-1))
			} else {
				query = query.Where(change.Or(change.CreatedByEQ(userID), change.AssigneeIDEQ(userID)))
			}
		}
		changes, err := query.Limit(perTypeLimit).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, item := range changes {
			results = append(results, &SearchResult{ID: item.ID, Type: "change", Title: item.Title, Description: item.Description, Status: string(item.Status)})
		}
	}

	if allowed["knowledge"] {
		// 只搜已发布文章：草稿与评审中的内容尚未对外可见，
		// 搜索结果会带正文片段，等于绕过评审门禁泄出未发布内容。
		query := s.client.KnowledgeArticle.Query().Where(
			knowledgearticle.TenantID(tenantID),
			knowledgearticle.DeletedAtIsNil(),
			knowledgearticle.IsPublished(true),
			knowledgearticle.Or(
				knowledgearticle.TitleContainsFold(keyword), knowledgearticle.ContentContainsFold(keyword),
			),
		)
		// 分类级可见性：与知识库列表/详情/AI 检索同一套 Guard 判定。
		// 受限分类（如财务制度）在知识库里看不到，就绝不能经全局搜索
		// 把标题+正文搜出来——那是绕过分类纳管的另一条读面。
		// 收窄在 SQL 层（先过滤再 Limit），权限查询失败即 fail-closed。
		if s.guard != nil {
			denied, err := s.guard.DeniedCategories(ctx, tenantID)
			if err != nil {
				return nil, err
			}
			query = knowledgeaccess.ApplyArticleVisibility(query, denied, userID)
		}
		articles, err := query.Limit(perTypeLimit).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, item := range articles {
			results = append(results, &SearchResult{ID: item.ID, Type: "knowledge", Title: item.Title, Description: item.Content, Status: "published"})
		}
	}

	return &SearchResponse{Results: results, Total: len(results)}, nil
}
