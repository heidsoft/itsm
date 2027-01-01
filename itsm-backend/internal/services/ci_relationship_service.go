package service

import (
	"context"
	"fmt"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/cirelationship"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/incident"
	"itsm-backend/ent/schema"
	"itsm-backend/ent/ticket"

	"go.uber.org/zap"
)

// ErrInvalidRelationshipType 关系类型不在受控词表内（词表单一源见 ent/schema/ci_relationship.go）。
// handler 通过 errors.Is 将其映射为 400 参数错误，而不是 500。
var ErrInvalidRelationshipType = dto.ErrInvalidRelationshipType

// ErrInvalidRelationshipGrade 关系的 strength / impact_level 不在四级词表内。
// 与关系类型同理：非法值若直落 DB 会撞 enum check constraint 报 500，
// 由 handler 映射为 400 参数错误。
var ErrInvalidRelationshipGrade = dto.ErrInvalidRelationshipGrade

// validateRelationshipType 校验请求中的关系类型是否在受控词表内（创建与更新共用）。
func validateRelationshipType(t dto.CIRelationshipType) error {
	if !schema.IsValidCIRelationshipType(string(t)) {
		return fmt.Errorf("%w: %q (allowed: depends_on, hosts, hosted_on, connects_to, runs_on, contains, part_of, impacts, impacted_by, owns, owned_by, uses, used_by)",
			ErrInvalidRelationshipType, string(t))
	}
	return nil
}

// validateRelationshipGrades 校验 strength / impact_level 是否在四级词表内（创建与更新共用）。
//
// 空值表示「使用 schema 默认值 medium」，放行。非法值必须在落库前拦下：
// ent Enum 违反会在 DB 层撞 check constraint，classifyError 归为未分类错误兜底 500，
// 调用方（尤其 AI Agent 的 create_ci_relationship 工具）只会看到「服务端故障」。
func validateRelationshipGrades(strength dto.RelationshipStrength, impact dto.ImpactLevel) error {
	if strength != "" && !dto.IsValidRelationshipStrength(strength) {
		return fmt.Errorf("%w: strength=%q (allowed: critical, high, medium, low)",
			ErrInvalidRelationshipGrade, string(strength))
	}
	if impact != "" && !dto.IsValidImpactLevel(impact) {
		return fmt.Errorf("%w: impactLevel=%q (allowed: critical, high, medium, low)",
			ErrInvalidRelationshipGrade, string(impact))
	}
	return nil
}

// CIRelationshipService CI关系服务
type CIRelationshipService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

// NewCIRelationshipService 创建CI关系服务
func NewCIRelationshipService(client *ent.Client, logger *zap.SugaredLogger) *CIRelationshipService {
	return &CIRelationshipService{
		client: client,
		logger: logger,
	}
}

// CreateCIRelationship 创建CI关系
func (s *CIRelationshipService) CreateCIRelationship(ctx context.Context, req *dto.CreateCIRelationshipRequest, tenantID int) (*dto.CIRelationshipResponse, error) {
	// 词表收口： 关系类型必须在 13 种内置受控词表内，拒绝自由字符串脏值
	if err := validateRelationshipType(req.RelationshipType); err != nil {
		return nil, err
	}
	// 等级词表收口：strength/impact_level 是 ent Enum，非法值必须在落库前拦下（否则 500）
	if err := validateRelationshipGrades(req.Strength, req.ImpactLevel); err != nil {
		return nil, err
	}

	// 检查源CI是否存在
	sourceCI, err := s.client.ConfigurationItem.Query().
		Where(configurationitem.IDEQ(req.SourceCIID), configurationitem.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			// 客户端指向不存在的 CI 是 404，不是服务端故障。裸 fmt.Errorf 会被
			// classifyError 归为未分类错误并兜底成 500，agent/SDK 无法区分
			// "关系非法" 与 "后端挂了"。
			return nil, common.NewNotFoundError("源CI")
		}
		s.logger.Errorw("Failed to get source CI", "error", err, "ci_id", req.SourceCIID)
		return nil, fmt.Errorf("failed to get source CI: %w", err)
	}

	// 检查目标CI是否存在
	targetCI, err := s.client.ConfigurationItem.Query().
		Where(configurationitem.IDEQ(req.TargetCIID), configurationitem.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError("目标CI")
		}
		s.logger.Errorw("Failed to get target CI", "error", err, "ci_id", req.TargetCIID)
		return nil, fmt.Errorf("failed to get target CI: %w", err)
	}

	// 检查关系是否已存在
	exists, err := s.client.CIRelationship.Query().
		Where(
			cirelationship.SourceCiIDEQ(req.SourceCIID),
			cirelationship.TargetCiIDEQ(req.TargetCIID),
			cirelationship.RelationshipTypeEQ(string(req.RelationshipType)),
			cirelationship.TenantIDEQ(tenantID),
		).
		Exist(ctx)
	if err != nil {
		s.logger.Errorw("Failed to check relation existence", "error", err)
		return nil, fmt.Errorf("failed to check relation existence: %w", err)
	}
	if exists {
		return nil, common.NewStateConflictError(
			fmt.Sprintf("源CI %d 与目标CI %d 之间已存在类型为 %s 的关系", req.SourceCIID, req.TargetCIID, req.RelationshipType),
			"duplicate relationship")
	}

	// 环检测：若 targetCI 已存在通向 sourceCI 的有向路径，则本次插入会形成环
	// 语义：CI 关系图应是 DAG（拓扑）。对同类型关系（如 depends_on 全局）单独判环。
	// 实现：从 targetCIID 出发做 DFS，看是否可达 sourceCIID。
	if req.SourceCIID == req.TargetCIID {
		return nil, common.NewValidationError("源CI和目标CI不能相同", nil)
	}
	cyclic, cycleErr := s.wouldCreateCycle(ctx, tenantID, req.SourceCIID, req.TargetCIID, string(req.RelationshipType))
	if cycleErr != nil {
		s.logger.Errorw("cycle detection failed", "error", cycleErr,
			"source_ci_id", req.SourceCIID, "target_ci_id", req.TargetCIID)
		return nil, fmt.Errorf("failed to detect cycle: %w", cycleErr)
	}
	if cyclic {
		return nil, common.NewStateConflictError(
			fmt.Sprintf("该关系会在 CI 依赖图中形成环（source=%d target=%d type=%s）", req.SourceCIID, req.TargetCIID, req.RelationshipType),
			"cycle detected")
	}

	// 创建关系
	create := s.client.CIRelationship.Create().
		SetRelationshipType(string(req.RelationshipType)).
		SetSourceCiID(req.SourceCIID).
		SetTargetCiID(req.TargetCIID).
		SetTenantID(tenantID)

	if req.Strength != "" {
		create.SetStrength(cirelationship.Strength(req.Strength))
	}
	if req.ImpactLevel != "" {
		create.SetImpactLevel(cirelationship.ImpactLevel(req.ImpactLevel))
	}
	if req.Description != "" {
		create.SetDescription(req.Description)
	}
	if req.Metadata != nil {
		create.SetMetadata(req.Metadata)
	}
	if req.IsDiscovered != nil {
		create.SetIsDiscovered(*req.IsDiscovered)
	}

	relation, err := create.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to create CI relationship", "error", err,
			"source_ci_id", req.SourceCIID, "target_ci_id", req.TargetCIID, "type", req.RelationshipType)
		return nil, fmt.Errorf("failed to create CI relationship: %w", err)
	}

	// 加载关联的CI信息
	relation, err = s.client.CIRelationship.Query().
		Where(cirelationship.IDEQ(relation.ID)).
		WithSourceCi().
		WithTargetCi().
		First(ctx)
	if err != nil {
		s.logger.Errorw("Failed to load created relation", "error", err, "relation_id", relation.ID)
		return nil, fmt.Errorf("failed to load created relation: %w", err)
	}

	s.logger.Infow("CI relationship created successfully", "relation_id", relation.ID,
		"source_ci_id", sourceCI.ID, "target_ci_id", targetCI.ID, "type", req.RelationshipType)
	return dto.ToCIRelationshipResponse(relation), nil
}

// GetCIRelationshipByID 根据ID获取CI关系
func (s *CIRelationshipService) GetCIRelationshipByID(ctx context.Context, id, tenantID int) (*dto.CIRelationshipResponse, error) {
	relationScope, scopeErr := ciReadRelationshipPredicates(ctx, s.client, tenantID)
	if scopeErr != nil {
		return nil, scopeErr
	}
	relation, err := s.client.CIRelationship.Query().Where(relationScope...).
		Where(cirelationship.IDEQ(id), cirelationship.TenantIDEQ(tenantID)).
		WithSourceCi().
		WithTargetCi().
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}
		s.logger.Errorw("Failed to get CI relationship", "error", err, "relation_id", id)
		return nil, fmt.Errorf("failed to get CI relationship: %w", err)
	}

	return dto.ToCIRelationshipResponse(relation), nil
}

// ListCIRelationshipsByCIID 根据CI ID获取关系列表
func (s *CIRelationshipService) ListCIRelationshipsByCIID(ctx context.Context, ciID, tenantID int, direction string) ([]*dto.CIRelationshipResponse, error) {
	relationScope, scopeErr := ciReadRelationshipPredicates(ctx, s.client, tenantID)
	if scopeErr != nil {
		return nil, scopeErr
	}
	// 未知 CI 不能返回 ok:true + []：调用方（CLI/MCP/agent）无法区分
	// 「该 CI 确实没有关系」与「CI 不存在 / 跨租户 / ID 写错」。
	// 存在性口径与 GetCIByID 一致：同租户且未报废。
	exists, err := scopedCIQuery(ctx, s.client, tenantID).
		Where(
			configurationitem.IDEQ(ciID),
			configurationitem.TenantIDEQ(tenantID),
			configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
		).
		Exist(ctx)
	if err != nil {
		s.logger.Errorw("Failed to check CI existence", "error", err, "ci_id", ciID, "tenant_id", tenantID)
		return nil, fmt.Errorf("failed to check configuration item: %w", err)
	}
	if !exists {
		return nil, common.NewNotFoundError("配置项")
	}

	query := s.client.CIRelationship.Query().Where(relationScope...).
		Where(cirelationship.TenantIDEQ(tenantID), cirelationship.IsActiveEQ(true))

	if direction == "outgoing" {
		query = query.Where(cirelationship.SourceCiIDEQ(ciID))
	} else if direction == "incoming" {
		query = query.Where(cirelationship.TargetCiIDEQ(ciID))
	} else {
		query = query.Where(
			cirelationship.Or(
				cirelationship.SourceCiIDEQ(ciID),
				cirelationship.TargetCiIDEQ(ciID),
			),
		)
	}

	relations, err := query.
		WithSourceCi().
		WithTargetCi().
		Order(ent.Desc(cirelationship.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to list CI relationships", "error", err, "ci_id", ciID)
		return nil, fmt.Errorf("failed to list CI relationships: %w", err)
	}

	return dto.ToCIRelationshipResponseList(relations), nil
}

// ListAllCIRelationships 获取所有CI关系列表
func (s *CIRelationshipService) ListAllCIRelationships(ctx context.Context, tenantID int, page, pageSize int, relationType string) (*dto.CIRelationshipListResponse, error) {
	relationScope, scopeErr := ciReadRelationshipPredicates(ctx, s.client, tenantID)
	if scopeErr != nil {
		return nil, scopeErr
	}
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}

	query := s.client.CIRelationship.Query().Where(relationScope...).
		Where(cirelationship.TenantIDEQ(tenantID), cirelationship.IsActiveEQ(true))

	if relationType != "" {
		query = query.Where(cirelationship.RelationshipTypeEQ(relationType))
	}

	total, err := query.Count(ctx)
	if err != nil {
		s.logger.Errorw("Failed to count CI relationships", "error", err, "tenant_id", tenantID)
		return nil, fmt.Errorf("failed to count CI relationships: %w", err)
	}

	relations, err := query.
		WithSourceCi().
		WithTargetCi().
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		Order(ent.Desc(cirelationship.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		s.logger.Errorw("Failed to list CI relationships", "error", err, "tenant_id", tenantID)
		return nil, fmt.Errorf("failed to list CI relationships: %w", err)
	}

	totalPages := 0
	if pageSize > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}

	return &dto.CIRelationshipListResponse{
		Items:      dto.ToCIRelationshipResponseList(relations),
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages,
	}, nil
}

// UpdateCIRelationship 更新CI关系
func (s *CIRelationshipService) UpdateCIRelationship(ctx context.Context, id, tenantID int, req *dto.UpdateCIRelationshipRequest) (*dto.CIRelationshipResponse, error) {
	// 词表收口： 更新侧同样拒绝词表外的关系类型
	if req.RelationshipType != nil {
		if err := validateRelationshipType(*req.RelationshipType); err != nil {
			return nil, err
		}
	}
	// 等级词表收口：更新侧同样必须在落库前拦下非法 strength/impact_level
	var updateStrength dto.RelationshipStrength
	if req.Strength != nil {
		updateStrength = *req.Strength
	}
	var updateImpact dto.ImpactLevel
	if req.ImpactLevel != nil {
		updateImpact = *req.ImpactLevel
	}
	if err := validateRelationshipGrades(updateStrength, updateImpact); err != nil {
		return nil, err
	}
	update := s.client.CIRelationship.UpdateOneID(id).
		Where(cirelationship.TenantIDEQ(tenantID))

	if req.RelationshipType != nil {
		update.SetRelationshipType(string(*req.RelationshipType))
	}
	if req.Strength != nil {
		update.SetStrength(cirelationship.Strength(*req.Strength))
	}
	if req.ImpactLevel != nil {
		update.SetImpactLevel(cirelationship.ImpactLevel(*req.ImpactLevel))
	}
	if req.Description != nil {
		update.SetDescription(*req.Description)
	}
	if req.Metadata != nil {
		update.SetMetadata(*req.Metadata)
	}
	if req.IsActive != nil {
		update.SetIsActive(*req.IsActive)
	}

	relation, err := update.Save(ctx)
	if err != nil {
		s.logger.Errorw("Failed to update CI relationship", "error", err, "relation_id", id)
		return nil, fmt.Errorf("failed to update CI relationship: %w", err)
	}

	// 重新加载关联信息
	relation, err = s.client.CIRelationship.Query().
		Where(cirelationship.IDEQ(relation.ID)).
		WithSourceCi().
		WithTargetCi().
		First(ctx)
	if err != nil {
		s.logger.Errorw("Failed to load updated relation", "error", err, "relation_id", relation.ID)
		return nil, fmt.Errorf("failed to load updated relation: %w", err)
	}

	s.logger.Infow("CI relationship updated successfully", "relation_id", relation.ID, "tenant_id", tenantID)
	return dto.ToCIRelationshipResponse(relation), nil
}

// DeleteCIRelationship 删除CI关系
func (s *CIRelationshipService) DeleteCIRelationship(ctx context.Context, id, tenantID int) error {
	err := s.client.CIRelationship.DeleteOneID(id).
		Where(cirelationship.TenantIDEQ(tenantID)).
		Exec(ctx)
	if err != nil {
		s.logger.Errorw("Failed to delete CI relationship", "error", err, "relation_id", id)
		return fmt.Errorf("failed to delete CI relationship: %w", err)
	}

	s.logger.Infow("CI relationship deleted successfully", "relation_id", id, "tenant_id", tenantID)
	return nil
}

// GetCIImpactAnalysis 获取CI影响分析
const (
	maxCIImpactAnalysisDepth = 10
	maxCIGraphNodes          = 200
	maxCIGraphEdges          = 400
)

// Fail explicitly instead of returning an apparently complete partial graph.
func ciGraphBudgetError() error {
	return common.NewValidationError("图查询超过预算（200节点/400边），请缩小深度或范围", nil)
}

func topologyNodeFromCI(ci *ent.ConfigurationItem) dto.TopologyNode {
	return dto.TopologyNode{
		ID: ci.ID, Name: ci.Name, Type: ci.CiType, TypeName: ci.CiType,
		Status: ci.Status, Criticality: ci.Criticality, Attributes: ci.Attributes,
	}
}

func topologyEdgeFromRelationship(rel *ent.CIRelationship) dto.TopologyEdge {
	return dto.TopologyEdge{
		ID: rel.ID, Source: rel.SourceCiID, Target: rel.TargetCiID,
		RelationshipType: rel.RelationshipType, RelationshipLabel: rel.RelationshipType,
		Strength: string(rel.Strength), ImpactLevel: string(rel.ImpactLevel),
	}
}

// GetCITopology 返回统一的图结构，并对租户、深度和环路做强制约束。
func (s *CIRelationshipService) GetCITopology(ctx context.Context, ciID, tenantID, maxDepth int) (*dto.TopologyGraph, error) {
	relationScope, scopeErr := ciReadRelationshipPredicates(ctx, s.client, tenantID)
	if scopeErr != nil {
		return nil, scopeErr
	}
	if tenantID <= 0 {
		return nil, fmt.Errorf("tenant ID is required")
	}
	if maxDepth <= 0 {
		maxDepth = 3
	}
	if maxDepth > maxCIImpactAnalysisDepth {
		return nil, common.NewValidationError("maxDepth/depth 不能超过10", nil)
	}
	root, err := scopedCIQuery(ctx, s.client, tenantID).
		Where(configurationitem.IDEQ(ciID), configurationitem.TenantIDEQ(tenantID)).Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get topology root CI: %w", err)
	}

	nodes := map[int]dto.TopologyNode{root.ID: topologyNodeFromCI(root)}
	edges := make(map[int]dto.TopologyEdge)
	visited := map[int]bool{root.ID: true}
	frontier := []int{root.ID}
	for depth := 0; depth < maxDepth && len(frontier) > 0; depth++ {
		relations, err := s.client.CIRelationship.Query().Where(relationScope...).Where(
			cirelationship.TenantIDEQ(tenantID), cirelationship.IsActiveEQ(true),
			cirelationship.Or(cirelationship.SourceCiIDIn(frontier...), cirelationship.TargetCiIDIn(frontier...)),
		).Limit(maxCIGraphEdges + 1).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to query topology relationships: %w", err)
		}
		if len(relations) > maxCIGraphEdges {
			return nil, ciGraphBudgetError()
		}
		nextIDs := make([]int, 0)
		for _, rel := range relations {
			edges[rel.ID] = topologyEdgeFromRelationship(rel)
			for _, id := range []int{rel.SourceCiID, rel.TargetCiID} {
				if !visited[id] {
					visited[id] = true
					nextIDs = append(nextIDs, id)
				}
			}
		}
		if len(visited) > maxCIGraphNodes || len(edges) > maxCIGraphEdges {
			return nil, ciGraphBudgetError()
		}
		if len(nextIDs) == 0 {
			break
		}
		cis, err := scopedCIQuery(ctx, s.client, tenantID).
			Where(configurationitem.IDIn(nextIDs...), configurationitem.TenantIDEQ(tenantID)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to query topology CIs: %w", err)
		}
		frontier = frontier[:0]
		for _, ci := range cis {
			nodes[ci.ID] = topologyNodeFromCI(ci)
			frontier = append(frontier, ci.ID)
		}
	}

	// Nodes/Edges 必须显式初始化为空 slice：零值 nil slice 会被序列化成
	// "edges": null，前端对 list 字段裸调 .map 即 TypeError（历史 bottleneckTasks
	// 同病）。孤点 CI（无任何关系）是常态而非异常，不能让空图变成 null。
	graph := &dto.TopologyGraph{
		RootCIID: ciID,
		Depth:    maxDepth,
		Nodes:    make([]dto.TopologyNode, 0, len(nodes)),
		Edges:    make([]dto.TopologyEdge, 0, len(edges)),
	}
	for _, node := range nodes {
		graph.Nodes = append(graph.Nodes, node)
	}
	for _, edge := range edges {
		if _, sourceOK := nodes[edge.Source]; sourceOK {
			if _, targetOK := nodes[edge.Target]; targetOK {
				graph.Edges = append(graph.Edges, edge)
			}
		}
	}
	graph.TotalNodes, graph.TotalEdges = len(graph.Nodes), len(graph.Edges)
	return graph, nil
}

func (s *CIRelationshipService) GetCIImpactAnalysis(ctx context.Context, ciID, tenantID int, maxDepth int) (*dto.CIImpactAnalysisResponse, error) {
	if tenantID <= 0 {
		return nil, fmt.Errorf("tenant ID is required")
	}
	if maxDepth <= 0 {
		maxDepth = 3
	}
	if maxDepth > maxCIImpactAnalysisDepth {
		return nil, common.NewValidationError("maxDepth/depth 不能超过10", nil)
	}
	// 检查CI是否存在
	root, err := scopedCIQuery(ctx, s.client, tenantID).
		Where(configurationitem.IDEQ(ciID), configurationitem.TenantIDEQ(tenantID)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("CI not found: %w", err)
		}
		s.logger.Errorw("Failed to get CI for impact analysis", "error", err, "ci_id", ciID)
		return nil, fmt.Errorf("failed to get CI: %w", err)
	}

	// 下游（root 影响谁）与上游（谁影响 root）均用按层 BFS，每层批量读取关系和 CI，避免逐节点 N+1 查询。
	downstream, downNodes, downEdges, downCritical, err := s.traverseImpactLayers(ctx, tenantID, ciID, maxDepth, "downstream")
	if err != nil {
		return nil, err
	}
	upstream, upNodes, upEdges, upCritical, err := s.traverseImpactLayers(ctx, tenantID, ciID, maxDepth, "upstream")
	if err != nil {
		return nil, err
	}

	// 合并双向图（按 ID 去重）
	impactNodes := []dto.TopologyNode{topologyNodeFromCI(root)}
	seenNodes := map[int]bool{impactNodes[0].ID: true}
	for _, node := range append(downNodes, upNodes...) {
		if !seenNodes[node.ID] {
			seenNodes[node.ID] = true
			impactNodes = append(impactNodes, node)
		}
	}
	impactEdges := make([]dto.TopologyEdge, 0, len(downEdges)+len(upEdges))
	seenEdges := map[int]bool{}
	for _, edge := range append(downEdges, upEdges...) {
		// Legacy relationships may reference a CI outside the caller's tenant.
		// Only expose edges whose endpoints passed the scoped CI queries.
		if !seenNodes[edge.Source] || !seenNodes[edge.Target] {
			continue
		}
		if !seenEdges[edge.ID] {
			seenEdges[edge.ID] = true
			impactEdges = append(impactEdges, edge)
		}
	}
	if len(impactNodes) > maxCIGraphNodes || len(impactEdges) > maxCIGraphEdges {
		return nil, ciGraphBudgetError()
	}
	criticalDeps := append(downCritical, upCritical...)

	// 受影响的工单/事件：通过 CI 已有的 tickets/incidents 边填充
	affectedTickets := make([]dto.AffectedTicket, 0)
	tickets, err := root.QueryTickets().Where(ticket.TenantIDEQ(tenantID)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query affected tickets: %w", err)
	}
	for _, tk := range tickets {
		affectedTickets = append(affectedTickets, dto.AffectedTicket{
			ID: tk.ID, Title: tk.Title, Status: tk.Status, Priority: tk.Priority,
			CreatedAt: tk.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
		})
	}
	affectedIncidents := make([]dto.AffectedIncident, 0)
	incidents, err := root.QueryIncidents().Where(incident.TenantIDEQ(tenantID)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query affected incidents: %w", err)
	}
	for _, in := range incidents {
		affectedIncidents = append(affectedIncidents, dto.AffectedIncident{
			ID: in.ID, Title: in.Title, Status: in.Status, Severity: in.Severity,
			CreatedAt: in.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
		})
	}

	graph := &dto.TopologyGraph{Nodes: impactNodes, Edges: impactEdges, RootCIID: ciID, Depth: maxDepth}
	graph.TotalNodes, graph.TotalEdges = len(graph.Nodes), len(graph.Edges)
	riskLevel := "low"
	if len(downstream) >= 10 {
		riskLevel = "critical"
	} else if len(downstream) >= 5 {
		riskLevel = "high"
	} else if len(downstream) > 0 {
		riskLevel = "medium"
	}
	return &dto.CIImpactAnalysisResponse{
		SourceCIID: ciID, TargetCI: ptrTopologyNode(topologyNodeFromCI(root)), Graph: graph,
		UpstreamImpact: upstream, DownstreamImpact: downstream,
		CriticalDependencies: criticalDeps, AffectedTickets: affectedTickets,
		AffectedIncidents: affectedIncidents, RiskLevel: riskLevel,
		Summary:       fmt.Sprintf("%d configuration items may be impacted, %d upstream dependencies", len(downstream), len(upstream)),
		TotalImpacted: len(downstream),
	}, nil
}

// traverseImpactLayers 按层 BFS 遍历影响链。
// direction=downstream：沿出边 source→target 前进（root 影响的 CI）；
// direction=upstream：沿入边反向前进（影响 root 的 CI）。
// 返回影响项、节点、边，以及经由 strength=critical 边到达的关键依赖项。
func (s *CIRelationshipService) traverseImpactLayers(ctx context.Context, tenantID, rootID, maxDepth int, direction string) (
	[]dto.ImpactAnalysisItem, []dto.TopologyNode, []dto.TopologyEdge, []dto.ImpactAnalysisItem, error,
) {
	relationScope, scopeErr := ciReadRelationshipPredicates(ctx, s.client, tenantID)
	if scopeErr != nil {
		return nil, nil, nil, nil, scopeErr
	}
	visited := map[int]bool{rootID: true}
	type queueItem struct {
		ciID  int
		depth int
	}
	queue := []queueItem{{ciID: rootID, depth: 0}}

	items := make([]dto.ImpactAnalysisItem, 0)
	nodes := make([]dto.TopologyNode, 0)
	edges := make([]dto.TopologyEdge, 0)
	criticalItems := make([]dto.ImpactAnalysisItem, 0)

	for len(queue) > 0 {
		currentDepth := queue[0].depth
		frontier := make([]int, 0)
		for len(queue) > 0 && queue[0].depth == currentDepth {
			frontier = append(frontier, queue[0].ciID)
			queue = queue[1:]
		}
		if currentDepth >= maxDepth {
			continue
		}

		query := s.client.CIRelationship.Query().Where(relationScope...).
			Where(
				cirelationship.TenantIDEQ(tenantID),
				cirelationship.IsActiveEQ(true),
				cirelationship.RelationshipTypeIn("impacts", "depends_on", "uses"),
			)
		if direction == "upstream" {
			query = query.Where(cirelationship.TargetCiIDIn(frontier...))
		} else {
			query = query.Where(cirelationship.SourceCiIDIn(frontier...))
		}
		relations, err := query.Limit(maxCIGraphEdges + 1).All(ctx)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("failed to query %s impact relationships: %w", direction, err)
		}

		if len(relations) > maxCIGraphEdges {
			return nil, nil, nil, nil, ciGraphBudgetError()
		}
		nextIDs := make([]int, 0)
		nextRelType := make(map[int]string)
		nextCritical := make(map[int]bool)
		for _, rel := range relations {
			edges = append(edges, topologyEdgeFromRelationship(rel))
			nextID := rel.TargetCiID
			if direction == "upstream" {
				nextID = rel.SourceCiID
			}
			if !visited[nextID] {
				visited[nextID] = true
				nextIDs = append(nextIDs, nextID)
				nextRelType[nextID] = rel.RelationshipType
				nextCritical[nextID] = rel.Strength == cirelationship.StrengthCritical
			}
		}
		if len(visited) > maxCIGraphNodes || len(edges) > maxCIGraphEdges {
			return nil, nil, nil, nil, ciGraphBudgetError()
		}
		if len(nextIDs) == 0 {
			continue
		}
		cis, err := scopedCIQuery(ctx, s.client, tenantID).
			Where(configurationitem.IDIn(nextIDs...), configurationitem.TenantIDEQ(tenantID)).
			All(ctx)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("failed to query %s impacted CIs: %w", direction, err)
		}
		for _, ci := range cis {
			nodes = append(nodes, topologyNodeFromCI(ci))
			item := dto.ImpactAnalysisItem{
				CIID: ci.ID, CIName: ci.Name, CIT: ci.CiType, Distance: currentDepth + 1,
				Direction: direction, Relationship: "impact path",
				RelationshipType: dto.CIRelationshipType(nextRelType[ci.ID]),
				ImpactLevel:      impactLevelForCI(ci),
			}
			items = append(items, item)
			if nextCritical[ci.ID] {
				criticalItems = append(criticalItems, item)
			}
			queue = append(queue, queueItem{ciID: ci.ID, depth: currentDepth + 1})
		}
	}
	return items, nodes, edges, criticalItems, nil
}

func ptrTopologyNode(node dto.TopologyNode) *dto.TopologyNode { return &node }

func impactLevelForCI(ci *ent.ConfigurationItem) dto.ImpactLevel {
	switch ci.Criticality {
	case "critical":
		return dto.ImpactCritical
	case "high":
		return dto.ImpactHigh
	case "medium":
		return dto.ImpactMedium
	default:
		return dto.ImpactLow
	}
}

// wouldCreateCycle 检测新增 source→target 边是否会导致 CI 关系图形成环。
// 算法：一次性批量加载租户内所有 is_active=true 的边构建邻接表，
// 再从 target 出发内存 DFS，若能到达 source 即添加后形成环（消除逐节点 N+1 查询）。
// 关系类型语义：depends_on/contains/parent_of 等有明确层级方向；relates_to 等弱关系仍视为有向。
// 复杂度：1 次查询 + O(V+E) 内存遍历；visited 集合保证脏数据下也不会死循环。
func (s *CIRelationshipService) wouldCreateCycle(ctx context.Context, tenantID, sourceID, targetID int, _ string) (bool, error) {
	rels, err := s.client.CIRelationship.Query().
		Where(
			cirelationship.TenantIDEQ(tenantID),
			cirelationship.IsActiveEQ(true),
		).
		Select(cirelationship.FieldSourceCiID, cirelationship.FieldTargetCiID).
		All(ctx)
	if err != nil {
		return false, fmt.Errorf("load active relationship edges for cycle detection: %w", err)
	}
	adjacency := make(map[int][]int, len(rels))
	for _, rel := range rels {
		adjacency[rel.SourceCiID] = append(adjacency[rel.SourceCiID], rel.TargetCiID)
	}

	visited := make(map[int]bool)
	stack := []int{targetID}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == sourceID {
			return true, nil
		}
		if visited[cur] {
			continue
		}
		visited[cur] = true
		stack = append(stack, adjacency[cur]...)
	}
	return false, nil
}
