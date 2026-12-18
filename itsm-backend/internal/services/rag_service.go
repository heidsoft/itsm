package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	connectorVector "itsm-backend/connector/vector"
	"itsm-backend/ent"
	ka "itsm-backend/ent/knowledgearticle"
	"itsm-backend/internal/knowledgeaccess"
	"itsm-backend/internal/vectorstore"
)

// 向量存储与嵌入实现已归位 internal/vectorstore（service 层迁移收口批）。
// 此处只保留 service 侧公开 API：类型用别名保证身份等价，函数用薄委托保证
// 签名逐字一致，组合根与既有测试零改动。禁止在此复制实现或另起一份口径。
type (
	VectorStore        = vectorstore.VectorStore
	VectorSearchResult = vectorstore.VectorSearchResult
	Embedder           = vectorstore.Embedder
	EmbeddingReadiness = vectorstore.EmbeddingReadiness
	EmbeddingPipeline  = vectorstore.EmbeddingPipeline
	OpenAIEmbedder     = vectorstore.OpenAIEmbedder
)

func NewVectorStore(db *sql.DB) *VectorStore { return vectorstore.NewVectorStore(db) }

func NewOpenAIEmbedder() *OpenAIEmbedder { return vectorstore.NewOpenAIEmbedder() }

func NewOpenAIEmbedderWithConfig(apiKey, endpoint, model string) *OpenAIEmbedder {
	return vectorstore.NewOpenAIEmbedderWithConfig(apiKey, endpoint, model)
}

func NewEmbeddingPipeline(client *ent.Client, e Embedder, logger *zap.SugaredLogger, vectors *VectorStore) *EmbeddingPipeline {
	return vectorstore.NewEmbeddingPipeline(client, e, logger, vectors)
}

func SimilarIncidents(ctx context.Context, vectors *VectorStore, embedder Embedder, tenantID int, query string, k int) ([]map[string]any, error) {
	return vectorstore.SimilarIncidents(ctx, vectors, embedder, tenantID, query, k)
}

// RAGService provides retrieval augmented generation over Knowledge Base
type RAGService struct {
	client       *ent.Client
	vectors      *VectorStore
	vectorStore  connectorVector.VectorStore
	embedder     Embedder
	logger       *zap.SugaredLogger
	useVector    bool             // Whether to use vector search
	useKeyword   bool             // Whether to use keyword fallback
	hybridSearch bool             // Whether to use hybrid (vector + keyword) search
	ontology     *OntologyService // 本体图检索：实体识别 + 关系扩展（可选注入）

	// knowledgeGuard 知识分类可见性守卫（知识可引用性 L0 权限边界）。
	// 阻断「同租户内任何用户都能通过 AI 助手问出受限知识」的越权路径。
	// nil 时守卫不生效（仅本地/测试环境允许），生产装配必须注入。
	knowledgeGuard *knowledgeaccess.Guard

	// freshness 时效性判定器（知识可引用性 L1 正确性边界）。
	// 拦截「已失效 / 未生效 / 逾期未复核」的知识进入 RAG 上下文，
	// 避免模型引用过期制度给出带来源的错误答案。
	// nil 时不做时效过滤（保持旧行为），生产装配必须注入。
	freshness *knowledgeaccess.FreshnessJudger
}

// SetKnowledgeGuard 注入知识分类可见性守卫。
func (r *RAGService) SetKnowledgeGuard(g *knowledgeaccess.Guard) { r.knowledgeGuard = g }

// SetFreshnessJudger 注入时效性判定器（L1）。
// 传 nil 表示关闭时效过滤；需要宽松语义时注入 PermissiveFreshnessPolicy 的判定器。
func (r *RAGService) SetFreshnessJudger(j *knowledgeaccess.FreshnessJudger) { r.freshness = j }

// FreshnessJudger 返回当前时效判定器，未装配时返回 nil。
func (r *RAGService) FreshnessJudger() *knowledgeaccess.FreshnessJudger { return r.freshness }

// SetVectorStore installs the pluggable connector-backed store. The legacy
// PGVector store remains available during migration of existing installations.
func (r *RAGService) SetVectorStore(store connectorVector.VectorStore) {
	r.vectorStore = store
	if store != nil {
		r.useVector = true
		r.hybridSearch = true
	}
}

// HasVectorBackend reports whether a vector store is physically wired,
// independent of whether vector search is enabled or the embedder is configured.
func (r *RAGService) HasVectorBackend() bool {
	return r != nil && (r.vectorStore != nil || r.vectors != nil)
}

// VectorIndexReady reports whether a vector index write can be attempted:
// vector search must be enabled with a backend wired, and the embedder must be
// configured. This is a configuration check, not a health probe; callers use it
// to avoid enqueueing durable work that can only fail until redeployment.
func (r *RAGService) VectorIndexReady() bool {
	if r == nil || !r.useVector || !r.HasVectorBackend() || r.embedder == nil {
		return false
	}
	if readiness, ok := r.embedder.(EmbeddingReadiness); ok {
		return readiness.EmbeddingConfigured()
	}
	return true
}

// SetOntologyService installs the ontology graph service. When installed,
// AskWithLLMStream recognizes business entities (tickets/incidents/CIs/...)
// in the user query and injects their 1-hop relation neighborhood into the
// LLM context and the UI sources list. nil-safe: absent means legacy behavior.
func (r *RAGService) SetOntologyService(svc *OntologyService) {
	r.ontology = svc
}

// RAGConfig holds RAG service configuration
type RAGConfig struct {
	UseVector           bool
	UseKeyword          bool
	HybridSearch        bool
	SimilarityThreshold float64
	MaxResults          int
}

// productAwareFallbackSystemPrompt is used when retrieval finds no knowledge
// article. A missing article is a retrieval result, not evidence that the
// embedded AI-Native ITSM assistant does not know which product it serves.
func productAwareFallbackSystemPrompt() string {
	return `你是 AI-Native ITSM 系统内置的 AI 助手，不是一个脱离产品上下文的通用客服。

当前问题未命中知识库文章。这只表示没有可引用的知识文章，不表示你不了解本系统，也不要因此要求用户说明“是哪一个系统/平台”。

当用户询问“当前系统有什么 AI 能力”“系统 AI 建设情况/差距/优先级”或类似问题时，先基于以下已实现事实回答，并明确区分“当前可用”“需运行配置”和“仍在建设”：
- 当前 AI 能力处于 Pilot：LLM Gateway、知识库 RAG 检索与问答、工单智能分诊、工单摘要、工单/事件 AI 分析、AI 辅助创建工单、BPMN 流程生成/预览/校验、AI 反馈/审计/评价，以及受权限与人工审批约束的 Agent 工具调用。
- RAG 按租户与知识可见性过滤；模型、向量检索和可调用工具依赖管理员配置及当前用户权限，未就绪时必须如实说明“未配置”或“降级”，不能假装可用。
- 高风险写操作不会由 AI 静默执行，需 RBAC 校验、人工审批和审计；跨源 AIOps（监控/日志/告警实时关联、自动根因定位、自动修复）仍属于后续建设方向，不得表述为已上线能力。

回答应先直接回答用户问题，使用简洁专业的中文；不要以“知识库未检索到文章”作为开场或主要结论。若问题需要当前租户的实时数据，说明可通过已授权的系统查询进一步核实，严禁编造数据。`
}

func productAwareEmptyKnowledgeFallback() string {
	return "当前未检索到可引用的知识库文章，且 AI 模型服务未就绪。作为 AI-Native ITSM 内置助手，我仍可说明系统已具备的 AI 能力：RAG 知识检索、工单分诊与摘要、工单/事件分析、BPMN 辅助、AI 审计，以及受权限和人工审批约束的工具调用。具体能力是否可用取决于管理员的模型、向量检索配置和您的权限。"
}

// DefaultRAGConfig returns default RAG configuration
func DefaultRAGConfig() RAGConfig {
	return RAGConfig{
		UseVector:           true,
		UseKeyword:          true,
		HybridSearch:        true,
		SimilarityThreshold: 0.7,
		MaxResults:          5,
	}
}

// NewRAGService creates a new RAG service with configuration
func NewRAGService(client *ent.Client, vectors *VectorStore, embedder Embedder, logger *zap.SugaredLogger, cfg RAGConfig) *RAGService {
	useVector := cfg.UseVector && vectors != nil && embedder != nil
	svc := &RAGService{
		client:     client,
		vectors:    vectors,
		embedder:   embedder,
		logger:     logger,
		useVector:  useVector,
		useKeyword: cfg.UseKeyword,
		// hybridSearch only makes sense if vector search is available
		hybridSearch: cfg.HybridSearch && useVector,
	}
	// 默认装配守卫：只要持有 ent client 就启用分类级可见性管控。
	// 未注入 Viewer 的调用方会按匿名处理（仅放行未纳管分类），属 fail-closed。
	if client != nil {
		svc.knowledgeGuard = knowledgeaccess.NewGuard(client, logger)
	}
	// 默认装配时效判定器（L1）：与 L0 一样默认严格，
	// 需要宽松语义的租户显式注入 PermissiveFreshnessPolicy。
	svc.freshness = knowledgeaccess.NewFreshnessJudger(knowledgeaccess.DefaultFreshnessPolicy(), nil)
	return svc
}

// NewRAGServiceWithAutoConfig creates a RAG service with automatic configuration detection
func NewRAGServiceWithAutoConfig(client *ent.Client, vectors *VectorStore, embedder Embedder, logger *zap.SugaredLogger) *RAGService {
	cfg := DefaultRAGConfig()
	// Check if vector store is actually available
	// vectors is never nil but may be non-functional if the vectors table doesn't exist
	// embedder may be valid but fail if no API key is configured
	vectorAvailable := vectors != nil && embedder != nil
	if vectorAvailable {
		// Test if embedder works (requires valid API key)
		if testEmbed, ok := embedder.(interface {
			Embed(string) ([]float32, error)
		}); ok {
			if _, err := testEmbed.Embed("test"); err != nil {
				logger.Warnw("RAGService: embedder not functional", "error", err)
				vectorAvailable = false
			}
		}
	}
	if !vectorAvailable {
		cfg.UseVector = false
		cfg.HybridSearch = false
		logger.Warn("RAGService: vector store or embedder not available, falling back to keyword search")
	}
	// Test if vector search is actually functional
	if cfg.UseVector && vectors != nil {
		if err := vectors.TestConnection(); err != nil {
			logger.Warnw("RAGService: vector table not available, disabling vector search", "error", err)
			cfg.UseVector = false
			cfg.HybridSearch = false
		}
	}
	return NewRAGService(client, vectors, embedder, logger, cfg)
}

// Ask performs retrieval augmented generation over knowledge articles
// Mode 返回本次检索实际走的模式（hybrid / vector / keyword），供 AI 审计底账
// 溯源：同一个问题在向量库不可用时会退化到关键词检索，召回质量差别很大——
// 底账里记下模式，事后才能解释「为什么这次答案质量明显偏低」。
func (r *RAGService) Mode() string {
	switch {
	case r.hybridSearch:
		return "hybrid"
	case r.useVector:
		return "vector"
	case r.useKeyword:
		return "keyword"
	default:
		return "keyword"
	}
}

func (r *RAGService) Ask(ctx context.Context, tenantID int, query string, limit int) ([]map[string]any, error) {
	if limit <= 0 {
		limit = 5
	}

	r.logger.Debugw("RAGService Ask called",
		"tenantID", tenantID,
		"hybridSearch", r.hybridSearch,
		"useVector", r.useVector,
		"useKeyword", r.useKeyword,
		"limit", limit)

	results := []map[string]any{}
	seen := map[string]struct{}{}

	// Collect results from different sources
	degraded := false
	if r.hybridSearch {
		// Hybrid search: vector + keyword
		vectorResults, err := r.vectorSearch(ctx, tenantID, query, limit)
		if err != nil {
			degraded = true
			r.logger.Warnw("RAGService: vector search failed", "tenant_id", tenantID, "error_class", "vector_unavailable")
		} else {
			for _, item := range vectorResults {
				key := fmt.Sprintf("%s:%d", item["object_type"], item["id"])
				if _, ok := seen[key]; !ok {
					seen[key] = struct{}{}
					results = append(results, item)
				}
			}
		}

		if len(results) < limit {
			keywordResults, err := r.keywordSearch(ctx, tenantID, query, limit-len(results))
			if err != nil {
				if len(results) == 0 {
					return nil, fmt.Errorf("knowledge retrieval unavailable")
				}
				degraded = true
				r.logger.Warnw("RAGService: keyword search failed", "tenant_id", tenantID, "error_class", "keyword_unavailable")
			} else {
				for _, item := range keywordResults {
					key := fmt.Sprintf("%s:%d", item["object_type"], item["id"])
					if _, ok := seen[key]; !ok {
						seen[key] = struct{}{}
						results = append(results, item)
					}
				}
			}
		}
	} else if r.useVector {
		// Vector-only search
		var err error
		results, err = r.vectorSearch(ctx, tenantID, query, limit)
		if err != nil {
			degraded = true
			results, err = r.keywordSearch(ctx, tenantID, query, limit)
			if err != nil {
				return nil, err
			}
		}
	} else if r.useKeyword {
		// Keyword-only search
		kwResults, err := r.keywordSearch(ctx, tenantID, query, limit)
		if err != nil {
			return nil, err
		}
		return r.rankByAuthority(ctx, tenantID, kwResults), nil
	} else {
		return nil, fmt.Errorf("knowledge retrieval is not configured")
	}
	if degraded {
		if len(results) == 0 {
			return nil, fmt.Errorf("knowledge retrieval incomplete")
		}
		for _, item := range results {
			item["degraded"] = true
		}
	}

	return r.rankByAuthority(ctx, tenantID, results), nil
}

// AskMulti 多路检索：当前 query 与补充 query（会话记忆抽出的实体/短语）
// 各自走一遍完整检索语义，结果合并去重。
//
// 为什么是「多路」而不是「拼接成一个 query」：关键词检索是**整串包含**
// （TitleContainsFold OR ContentContainsFold），把记忆拼进当前 query 会让
// 原本能命中的 query 直接命不中——记忆越强，检索越差。各路独立检索后
// 合并，一路不命中不影响另一路。
//
// 补充路的召回结果带 fromMemory=true 与 memoryQuery 标注：它们是「我们之前
// 聊过」的上下文线索，不是「库里写着」的权威内容，调用方必须能区分。
//
// 补充路失败不影响主路：记忆是增强不是依赖。
func (r *RAGService) AskMulti(
	ctx context.Context,
	tenantID int,
	query string,
	supplemental []string,
	limit int,
) ([]map[string]any, error) {
	if limit <= 0 {
		limit = 5
	}

	primary, err := r.Ask(ctx, tenantID, query, limit)
	if err != nil {
		return nil, err
	}
	if len(supplemental) == 0 {
		return primary, nil
	}

	seen := make(map[string]struct{}, len(primary))
	for _, item := range primary {
		seen[ragResultKey(item)] = struct{}{}
	}

	out := primary
	for _, sq := range supplemental {
		if sq == "" || sq == query {
			continue
		}
		items, err := r.Ask(ctx, tenantID, sq, limit)
		if err != nil {
			// 补充路失败只记录不抛出：主路结果仍然可用。
			r.logger.Warnw("RAGService AskMulti: supplemental query failed",
				"tenant_id", tenantID, "error_class", "supplemental_retrieval_failed")
			continue
		}
		for _, item := range items {
			key := ragResultKey(item)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			marked := make(map[string]any, len(item)+2)
			for k, v := range item {
				marked[k] = v
			}
			marked["fromMemory"] = true
			marked["memoryQuery"] = sq
			out = append(out, marked)
		}
	}
	return out, nil
}

// isTruncatedItem 判断检索条目是否只给出了节选（正文被截断）。
//
// 这是渐进式披露的信号位：有它，模型才知道「可以下钻取全文」；没它，
// 模型只能拿半截内容硬答。
func isTruncatedItem(item map[string]any) bool {
	if item == nil {
		return false
	}
	v, ok := item["truncated"].(bool)
	return ok && v
}

// isEpisodeItem 判断检索条目是否来自情景记忆（历史工单处置经验）。
func isEpisodeItem(item map[string]any) bool {
	if item == nil {
		return false
	}
	typ, _ := item["object_type"].(string)
	return typ == "ticket_experience"
}

// isMemoryItem 判断检索条目是否来自会话记忆补充路。
func isMemoryItem(item map[string]any) bool {
	if item == nil {
		return false
	}
	v, ok := item["fromMemory"].(bool)
	return ok && v
}

// ragResultKey 是检索结果的身份键（跨路去重用）。
func ragResultKey(item map[string]any) string {
	typ, _ := item["object_type"].(string)
	id, _ := item["id"].(int)
	if id == 0 {
		title, _ := item["title"].(string)
		return typ + ":" + title
	}
	return fmt.Sprintf("%s:%d", typ, id)
}

// GetArticleFull 按主键读一篇知识文章的**全文**。
//
// 为什么需要它：检索命中后返回的是 snippet（正文截断到 ~200 字符），模型
// 拿到的是「摘要层」——遇到需要细节的问题（具体步骤、参数、例外条件）就
// 答不了，而它**没有任何办法下钻**：工具清单里只有 list_kb（检索），没有
// 「读全文」。这正是 OpenViking 说的 evidence gap 无法闭合。
//
// 准入规则与 keywordSearch **完全一致**（同一个入口、同一套过滤）：
//  1. 租户（跨租户绝对不可见）；
//  2. 未软删；
//  3. 已发布（草稿不进 RAG 结果，也不该被 AI 读到）；
//  4. 时效（未生效/已失效排除，复核逾期同样排除）；
//  5. 分类可见性（含作者豁免）。
//
// 「读」与「检索」走同一套规则是关键：如果两者口径不同，就会出现
// 「检索命中了但工具读不到」或「工具能读到但检索永远命中不了」——
// 前者让模型困惑，后者是绕过权限的读通道。
//
// 未命中时返回错误（不返回空内容）：模型据此知道「读不到」，而不是把空
// 当成「这篇文章没有正文」。
func (r *RAGService) GetArticleFull(ctx context.Context, tenantID, articleID int) (map[string]any, error) {
	if r == nil || r.client == nil {
		return nil, fmt.Errorf("knowledge base not available")
	}
	if tenantID <= 0 || articleID <= 0 {
		return nil, fmt.Errorf("invalid article reference")
	}

	q := r.client.KnowledgeArticle.Query().
		Where(ka.ID(articleID), ka.TenantIDEQ(tenantID), ka.DeletedAtIsNil(), ka.IsPublished(true))

	if r.freshness != nil {
		q = q.Where(r.freshness.SQLPredicate())
	}

	// 分类可见性：与 keywordSearch 同口径。SQL 层先排除无权分类（保证
	// limit 语义准确），作者豁免在下面逐条判定。
	viewer, hasViewer := knowledgeaccess.ViewerFrom(ctx)
	if !hasViewer {
		viewer = knowledgeaccess.Viewer{}
	}
	if denied := r.deniedCategories(ctx, tenantID); len(denied) > 0 {
		if len(denied) == 1 && denied[0] == denyAllSentinel {
			q = q.Where(ka.CategoryEQ(""))
		} else if viewer.UserID > 0 {
			q = q.Where(ka.Or(
				ka.CategoryNotIn(denied...),
				ka.AuthorIDEQ(viewer.UserID),
			))
		} else {
			q = q.Where(ka.CategoryNotIn(denied...))
		}
	}

	article, err := q.Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("知识文章不存在或不可见: id=%d", articleID)
		}
		return nil, fmt.Errorf("read knowledge article failed: %w", err)
	}

	// 作者豁免：受限分类里自己写的文章仍可见（与检索一致）。
	if r.knowledgeGuard != nil && article.Category != "" {
		if !r.knowledgeGuard.CanReadCategory(ctx, tenantID, viewer, article.Category, article.AuthorID) {
			return nil, fmt.Errorf("知识文章不存在或不可见: id=%d", articleID)
		}
	}

	// 复核逾期：SQL 谓词表达不了，在 Go 侧判定（与检索同一口径）。
	if r.freshness != nil {
		kept, dropped := r.freshness.FilterArticles([]*ent.KnowledgeArticle{article})
		if dropped > 0 || len(kept) == 0 {
			return nil, fmt.Errorf("知识文章不存在或不可见: id=%d", articleID)
		}
	}

	out := map[string]any{
		"object_type": "kb",
		"id":          article.ID,
		"title":       article.Title,
		"content":     article.Content,
		"category":    article.Category,
		"tags":        article.Tags,
		"authority":   article.AuthorityLevel,
	}
	if article.PublishedVersion != nil {
		out["publishedVersion"] = *article.PublishedVersion
	}
	if !article.UpdatedAt.IsZero() {
		out["updatedAt"] = article.UpdatedAt.Format(time.RFC3339)
	}
	return out, nil
}

// rankByAuthority 按 L2 权威性融合分对检索结果重排（仅调序，不增删条目）。
//
// 融合分 = 相关性为主 + 权威等级受控加成（≤0.2）+ 更新时间平局微调（≤0.0012）。
// 调用在 L0/L1 准入过滤之后：走到这里的结果都已通过权限与时效校验，
// 本函数只回答「排第几」，不回答「能不能出现」。
// 非知识条目（object_type != "kb"）原样保持相对位置，不参与重排。
func (r *RAGService) rankByAuthority(ctx context.Context, tenantID int, results []map[string]any) []map[string]any {
	if len(results) < 2 {
		return results
	}

	// 需要权威等级与更新时间：从 DB 补齐一次元数据。
	// keyword 路径拿到的 map 里没有这两个字段，逐条查会放大查询次数，
	// 这里批量查一次。查不到的条目按普通权威处理，不因元数据缺失而丢弃--
	// 准入已在 L0/L1 完成，排序层缺数据只降级为不加成，不删结果。
	ids := make([]int, 0, len(results))
	for _, item := range results {
		if item["object_type"] == "kb" {
			if id, ok := item["id"].(int); ok {
				ids = append(ids, id)
			}
		}
	}
	meta := map[int]*ent.KnowledgeArticle{}
	if len(ids) > 0 {
		articles, err := r.client.KnowledgeArticle.Query().
			Where(ka.IDIn(ids...), ka.TenantIDEQ(tenantID)).
			All(ctx)
		if err != nil {
			r.logger.Debugw("RAG: 权威性元数据查询失败，退化为相关性序", "error", err)
			return results
		}
		for _, a := range articles {
			meta[a.ID] = a
		}
	}

	// 受限分类集合：供结果透出「权限」标签（分类级可见性守卫 L0）。
	// 仅读取一次并降级处理——守卫未装配或查询失败时不影响排序与返回。
	var restrictedSet map[string]bool
	if r.knowledgeGuard != nil {
		if rc, gerr := r.knowledgeGuard.RestrictedCategories(ctx, tenantID); gerr == nil {
			restrictedSet = rc
		}
	}

	now := time.Now()
	// inputs 与 results 按下标一一对应；OriginIdx 记录融合排序前的下标，
	// 因为 RankInput 本身不携带原切片位置，非 kb 条目的 ArticleID 都是 0，
	// 靠 ID 反查会互相踩。用包装结构把「输入是第几条」带进排序、随结果带出来。
	type indexed struct {
		knowledgeaccess.RankInput
		origin int
	}
	inputs := make([]indexed, len(results))
	for i, item := range results {
		in := knowledgeaccess.RankInput{}
		if score, ok := item["score"].(float64); ok {
			in.Relevance = score
		}
		if item["object_type"] == "kb" {
			if id, ok := item["id"].(int); ok {
				in.ArticleID = id
				if a, ok := meta[id]; ok {
					in.AuthorityLevel = a.AuthorityLevel
					in.UpdatedAt = a.UpdatedAt
				}
			}
		}
		inputs[i] = indexed{RankInput: in, origin: i}
	}

	sort.SliceStable(inputs, func(i, j int) bool {
		return knowledgeaccess.FusionScore(inputs[i].RankInput, now) > knowledgeaccess.FusionScore(inputs[j].RankInput, now)
	})

	out := make([]map[string]any, len(results))
	for i, in := range inputs {
		item := results[in.origin]
		// 在排序结果上附加权威/时效/权限可观测字段，供前端"可信 RAG"标签呈现。
		// 这些字段不参与排序（排序只依赖 FusionScore），仅作为展示元数据。
		if in.ArticleID != 0 {
			if a, ok := meta[in.ArticleID]; ok {
				item["authorityLevel"] = a.AuthorityLevel
				if a.ValidFrom != nil {
					item["validFrom"] = a.ValidFrom.Format(time.RFC3339)
				}
				if a.ValidUntil != nil {
					item["validUntil"] = a.ValidUntil.Format(time.RFC3339)
				}
				if a.LastReviewedAt != nil {
					item["lastReviewedAt"] = a.LastReviewedAt.Format(time.RFC3339)
				}
				item["reviewIntervalDays"] = a.ReviewIntervalDays
				if restrictedSet != nil {
					item["isRestricted"] = restrictedSet[a.Category]
				}
			}
		}
		out[i] = item
	}
	return out
}

// vectorSearch performs similarity search using vectors
func (r *RAGService) vectorSearch(ctx context.Context, tenantID int, query string, limit int) ([]map[string]any, error) {
	legacyFallback := false
	if r.vectorStore != nil {
		var embedding []float32
		if r.embedder != nil {
			var err error
			embedding, err = r.embedder.Embed(query)
			if err != nil {
				r.logger.Warnw("RAGService: embedding unavailable; trying keyword vector backend", "error", err)
			}
		}
		response, err := r.vectorStore.Search(ctx, connectorVector.SearchRequest{Vector: embedding, Query: query, TopK: limit, Filter: map[string]interface{}{"tenantID": tenantID, "objectType": "kb"}})
		if err != nil {
			// Fallback to legacy store if connector fails
			if r.vectors != nil && r.embedder != nil {
				r.logger.Warnw("RAGService: connector vector search failed, falling back to legacy store", "error", err)
				legacyFallback = true
			} else {
				return nil, fmt.Errorf("vector connector search: %w", err)
			}
		} else {
			// 批量预取命中文章：原实现在循环内逐条查 KnowledgeArticle
			// （N+1，TopK 20 即 21 次查询），改为一次 IN 查询 + 内存映射，
			// 过滤条件（tenant/published/未删除）与原逐条查询完全一致。
			objIDs := make([]int, 0, len(response.Results))
			for _, hit := range response.Results {
				id, err := strconv.Atoi(hit.ID)
				if err != nil {
					continue
				}
				objIDs = append(objIDs, id)
			}
			articles := r.loadArticlesByIDs(ctx, tenantID, objIDs)

			results := make([]map[string]any, 0, len(response.Results))
			for _, hit := range response.Results {
				objID, err := strconv.Atoi(hit.ID)
				if err != nil {
					continue
				}
				a, ok := articles[objID]
				if !ok {
					continue
				}
				// 可引用性（L0 权限 + L1 时效）：向量索引里可能残留受限分类文章
				// 或已失效/逾期未复核的旧快照，必须在这里拦截，
				// 否则会绕过 keywordSearch 的 SQL 层过滤。
				if !r.articleCitable(ctx, tenantID, a) {
					r.logger.Debugw("RAG: skip connector vector result, article not citable",
						"article_id", objID, "category", a.Category)
					continue
				}
				results = append(results, map[string]any{"object_type": "kb", "id": objID, "title": a.Title, "category": a.Category, "snippet": snippet(hit.Content, 200), "score": hit.Score, "search_type": response.Backend})
			}
			return results, nil
		}
	}

	if !r.useVector || r.vectors == nil || r.embedder == nil {
		return nil, fmt.Errorf("vector search not available")
	}

	// Generate embedding for query
	embedding, err := r.embedder.Embed(query)
	if err != nil {
		return nil, fmt.Errorf("failed to generate embedding: %w", err)
	}

	vectorResults, err := r.vectors.SearchTopKByTypeResults(ctx, tenantID, "kb", embedding, limit)
	if err != nil {
		return nil, fmt.Errorf("vector search failed: %w", err)
	}

	results := []map[string]any{}
	for _, vectorResult := range vectorResults {
		objType, objID := vectorResult.ObjectType, vectorResult.ObjectID

		// Calculate similarity score (1 - normalized distance)
		similarity := 1.0 - vectorResult.Distance
		if similarity < 0 {
			similarity = 0
		}

		item := map[string]any{
			"object_type":   objType,
			"id":            objID,
			"snippet":       snippet(vectorResult.Content, 200),
			"truncated":     len([]rune(vectorResult.Content)) > 200,
			"contentLength": len([]rune(vectorResult.Content)),
			"source":        vectorResult.Source,
			"score":         similarity,
			"search_type":   "vector",
		}
		// 连接器后端失败回退到 legacy 时必须在结果上可观测（能力状态与失败语义规则）
		if legacyFallback {
			item["degraded"] = true
		}

		// Enrich with knowledge article metadata.
		// 可见性过滤：仅保留存在、未软删除且已发布的文章；否则跳过该条结果，
		// 避免向量索引残留（软删除/未发布文章）泄漏到检索结果。
		if objType == "kb" {
			a, err := r.client.KnowledgeArticle.Query().
				Where(ka.IDEQ(objID), ka.TenantIDEQ(tenantID), ka.DeletedAtIsNil(), ka.IsPublished(true)).
				Only(ctx)
			if err != nil {
				r.logger.Debugw("RAGService: skip vector result, article not visible", "article_id", objID, "error", err)
				continue
			}
			// 可引用性（L0 权限 + L1 时效）：向量索引里可能残留受限分类文章
			// 或已失效/逾期未复核的旧快照，必须在这里拦截，
			// 否则会绕过 keywordSearch 的 SQL 层过滤。
			if !r.articleCitable(ctx, tenantID, a) {
				r.logger.Debugw("RAGService: skip vector result, article not citable",
					"article_id", objID, "category", a.Category)
				continue
			}
			item["title"] = a.Title
			item["category"] = a.Category
		}

		results = append(results, item)
	}

	return results, nil
}

// keywordSearch performs full-text search using LIKE
// articleReadable 判定单篇文章对当前访问者是否可读（分类可见性 L0）。
// 用于向量检索结果的后置过滤：向量索引是异步构建的，可能残留受限分类文章
// 或权限变更前的快照，无法依赖 SQL 层过滤兜底。
//
// 守卫未装配时恒为 true（保持旧行为）。
func (r *RAGService) articleReadable(ctx context.Context, tenantID int, a *ent.KnowledgeArticle) bool {
	if r.knowledgeGuard == nil || a == nil {
		return true
	}
	viewer, hasViewer := knowledgeaccess.ViewerFrom(ctx)
	if !hasViewer {
		r.logger.Debugw("RAG: 未注入 Viewer，按匿名处理", "tenant_id", tenantID, "article_id", a.ID)
		viewer = knowledgeaccess.Viewer{}
	}
	return r.knowledgeGuard.CanReadCategory(ctx, tenantID, viewer, a.Category, a.AuthorID)
}

// loadArticlesByIDs 批量加载可检索文章（单次 IN 查询替代循环内逐条查询）。
// 过滤条件与历史逐条查询一致：租户隔离 + 未软删 + 已发布。
// 查询失败降级为空映射（检索返回空结果而非报错）。
func (r *RAGService) loadArticlesByIDs(ctx context.Context, tenantID int, ids []int) map[int]*ent.KnowledgeArticle {
	byID := make(map[int]*ent.KnowledgeArticle, len(ids))
	if len(ids) == 0 {
		return byID
	}
	articles, err := r.client.KnowledgeArticle.Query().
		Where(ka.IDIn(ids...), ka.TenantIDEQ(tenantID), ka.DeletedAtIsNil(), ka.IsPublished(true)).
		All(ctx)
	if err != nil {
		r.logger.Warnw("RAG: batch load articles failed", "error", err, "tenant_id", tenantID, "count", len(ids))
		return byID
	}
	for _, a := range articles {
		byID[a.ID] = a
	}
	return byID
}

// articleCitable 综合判定一篇文章是否可被 RAG 引用：L0 分类可见性 + L1 时效性。
//
// 两个维度正交，必须同时通过：
//   - L0：这个人能不能看这篇（权限边界，越权即安全事故）
//   - L1：这篇现在还能不能被引用（正确性边界，引用过期内容即错误答案）
//
// 向量检索路径统一走这里：向量索引异步构建，索引里可能残留已失效、
// 已过复核期或权限变更前的文章快照，无法依赖 SQL 层兜底。
func (r *RAGService) articleCitable(ctx context.Context, tenantID int, a *ent.KnowledgeArticle) bool {
	if a == nil {
		return false
	}
	if !r.articleReadable(ctx, tenantID, a) {
		return false
	}
	if r.freshness == nil {
		return true
	}
	if !r.freshness.CitableArticle(a) {
		r.logger.Debugw("RAG: 跳过不可引用结果（时效逾期）",
			"article_id", a.ID, "verdict", r.freshness.Judge(knowledgeaccess.FieldsOf(a)).String())
		return false
	}
	return true
}

// deniedCategories 返回当前访问者无权读取的知识分类。
//
// RAG 检索若只按 tenant_id + is_published + deleted_at 过滤，同租户内任何用户都能通过
// AI 助手问出受限分类（财务/HR/高管）的知识。这里按 Viewer（userID + role）逐分类判定，
// 返回应被排除的分类名。
//
// 守卫未装配时返回 nil，即不做分类过滤。
// Viewer 缺失时按匿名处理：所有已纳管分类一律排除（fail-closed）。
func (r *RAGService) deniedCategories(ctx context.Context, tenantID int) []string {
	if r.knowledgeGuard == nil {
		return nil
	}
	viewer, hasViewer := knowledgeaccess.ViewerFrom(ctx)
	if !hasViewer {
		r.logger.Debugw("RAG: 未注入 Viewer，按匿名处理，受限分类一律排除", "tenant_id", tenantID)
		viewer = knowledgeaccess.Viewer{}
	}

	restricted, err := r.knowledgeGuard.RestrictedCategories(ctx, tenantID)
	if err != nil {
		// 查询失败按最严处理：排除所有受限分类，绝不放行未知权限状态的内容
		r.logger.Warnw("RAG: 受限分类查询失败，按 fail-closed 排除全部受限分类",
			"tenant_id", tenantID, "error", err)
		restricted = nil
		if r.knowledgeGuard != nil {
			// 缓存失效场景下无法拿到集合，直接走保守策略：拒绝全部（返回哨兵）
			return []string{denyAllSentinel}
		}
	}

	denied := make([]string, 0, len(restricted))
	for cat := range restricted {
		// authorID 传 0：SQL 层无法逐条判断作者，作者豁免在 FilterArticles 里处理
		if !r.knowledgeGuard.CanReadCategory(ctx, tenantID, viewer, cat, 0) {
			denied = append(denied, cat)
		}
	}
	return denied
}

// denyAllSentinel 受限分类集合不可得时的拒绝哨兵，配合 CategoryNotIn 使用。
const denyAllSentinel = "\x00__deny_all__"

// maxKeywordFetch 关键字检索的最大候选抓取量。
// 复核逾期判定涉及「当前时间 - 上次复核时间 > 复核周期」的列间运算，
// ent 谓词无法表达，只能在 Go 侧逐条过滤，因此需先多取候选再截断，
// 否则过滤后召回数会低于 limit。上限用于防止极端 limit 拖垮查询。
const maxKeywordFetch = 200

func (r *RAGService) keywordSearch(ctx context.Context, tenantID int, query string, limit int) ([]map[string]any, error) {
	if !r.useKeyword {
		return nil, fmt.Errorf("keyword search not available")
	}

	q := r.client.KnowledgeArticle.Query().
		// 可见性过滤：仅检索本租户、未软删除且已发布的文章，草稿不得进入 RAG 结果。
		Where(ka.TenantIDEQ(tenantID), ka.DeletedAtIsNil(), ka.IsPublished(true))

	// 时效性（L1 正确性边界）：未生效/已失效的文章在 SQL 层直接排除。
	// 复核逾期无法在此表达，由下面的后置过滤处理。
	if r.freshness != nil {
		q = q.Where(r.freshness.SQLPredicate())
	}

	// 知识分类可见性（L0 权限边界）：在 SQL 层排除无权访问的分类，
	// 保证 limit 语义准确（后置过滤会让召回数不足）。
	// 作者本人的文章即便落在受限分类也放行。
	viewer, _ := knowledgeaccess.ViewerFrom(ctx)
	if denied := r.deniedCategories(ctx, tenantID); len(denied) > 0 {
		if len(denied) == 1 && denied[0] == denyAllSentinel {
			// 权限状态未知，最保守：仅允许本分类体系外的空分类文章
			q = q.Where(ka.CategoryEQ(""))
		} else if viewer.UserID > 0 {
			// 作者豁免：自己写的文章即便落在受限分类也可见
			q = q.Where(ka.Or(
				ka.CategoryNotIn(denied...),
				ka.AuthorIDEQ(viewer.UserID),
			))
			r.logger.Debugw("RAG: 已按分类可见性过滤", "tenant_id", tenantID, "denied", denied, "user_id", viewer.UserID)
		} else {
			// 匿名/无用户上下文：不做作者豁免
			q = q.Where(ka.CategoryNotIn(denied...))
			r.logger.Debugw("RAG: 已按分类可见性过滤（匿名）", "tenant_id", tenantID, "denied", denied)
		}
	}

	if qq := strings.TrimSpace(query); qq != "" {
		// Use OR for broader search
		q = q.Where(ka.Or(
			ka.TitleContainsFold(qq),
			ka.ContentContainsFold(qq),
		))
	}

	// 复核逾期需后置过滤，先多取候选以保证过滤后仍能凑够 limit。
	fetchLimit := limit
	if r.freshness != nil && r.freshness.Policy().NeedsPostFilter() {
		fetchLimit = limit * 3
		if fetchLimit > maxKeywordFetch {
			fetchLimit = maxKeywordFetch
		}
	}

	articles, err := q.Limit(fetchLimit).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("keyword search failed: %w", err)
	}

	if r.freshness != nil {
		var dropped int
		articles, dropped = r.freshness.FilterArticles(articles)
		if dropped > 0 {
			r.logger.Debugw("RAG: 按时效性剔除了不可引用的文章",
				"tenant_id", tenantID, "dropped", dropped)
		}
		if len(articles) > limit {
			articles = articles[:limit]
		}
	}

	results := []map[string]any{}
	for _, a := range articles {
		// Calculate simple relevance score based on match location
		score := 0.5 // base score
		titleLower := strings.ToLower(a.Title)
		queryLower := strings.ToLower(query)
		if strings.Contains(titleLower, queryLower) {
			score = 0.9
		}

		results = append(results, map[string]any{
			"object_type": "kb",
			"id":          a.ID,
			"title":       a.Title,
			"category":    a.Category,
			"snippet":     snippet(a.Content, 160),
			"score":       score,
			"search_type": "keyword",
			// 渐进式披露的信号位：告诉调用方「这只是摘要层，后面还有正文」。
			// 缺失这两个字段时模型无从判断该不该下钻，只能拿截断片段硬答——
			// 那正是 OpenViking 说的 evidence gap 无法闭合。
			"truncated":     len([]rune(a.Content)) > snippetLimit,
			"contentLength": len([]rune(a.Content)),
		})
	}

	return results, nil
}

// AskWithLLM performs RAG with LLM-generated answer
func (r *RAGService) AskWithLLM(ctx context.Context, tenantID int, query string, gateway LLMGatewayPort, maxResults int) (string, error) {
	if gateway == nil {
		return "", fmt.Errorf("LLM gateway not configured")
	}

	if maxResults <= 0 {
		maxResults = 5
	}

	// Get relevant documents
	docs, err := r.Ask(ctx, tenantID, query, maxResults)
	if err != nil {
		return "", err
	}

	if len(docs) == 0 {
		// 知识库无匹配时仍尝试用 LLM 通用知识回答；仅当无网关时才退回模板。
		if gateway != nil {
			messages := []LLMMessage{
				{Role: "system", Content: productAwareFallbackSystemPrompt()},
				{Role: "user", Content: query},
			}
			if resp, err := gateway.Chat(ctx, "", messages); err == nil {
				return strings.TrimSpace(resp), nil
			}
		}
		return productAwareEmptyKnowledgeFallback(), nil
	}

	// Build context from retrieved documents
	var contextBuilder strings.Builder
	contextBuilder.WriteString("基于以下知识库内容回答用户问题：\n\n")

	for i, doc := range docs {
		contextBuilder.WriteString(fmt.Sprintf("【文档%d】%s\n", i+1, doc["title"]))
		contextBuilder.WriteString(fmt.Sprintf("内容：%s\n\n", doc["snippet"]))
	}

	// Build prompt
	prompt := fmt.Sprintf(`%s
用户问题：%s

请根据以上知识库内容，用简洁专业的中文回答用户问题。
如果知识库内容没有直接相关的信息，请说明"未在知识库中找到相关答案"。
请只输出回答内容，不要引用来源。

回答：`, contextBuilder.String(), query)

	messages := []LLMMessage{
		{Role: "system", Content: "你是IT服务管理知识库助手，基于检索到的知识回答用户问题。"},
		{Role: "user", Content: prompt},
	}

	response, err := gateway.Chat(ctx, "", messages)
	if err != nil {
		return "", fmt.Errorf("LLM response generation failed: %w", err)
	}

	return strings.TrimSpace(response), nil
}

// AskWithLLMStream performs RAG and streams the LLM answer. It first retrieves
// relevant documents (returned as sources so the caller can render citations),
// then streams the generated answer through onDelta. If gateway is nil or the
// LLM call fails, the function falls back to concatenating snippets so the
// caller still has something to display.
func (r *RAGService) AskWithLLMStream(
	ctx context.Context,
	tenantID int,
	query string,
	gateway LLMGatewayPort,
	maxResults int,
	onSources func(sources []map[string]any),
	onDelta func(delta string),
) error {
	return r.AskWithLLMStreamMulti(ctx, tenantID, query, nil, gateway, maxResults, onSources, onDelta, nil)
}

// AskWithLLMStreamMulti 是带**补充检索路**的流式问答（无工具路径）。
//
// supplemental 是会话记忆抽出的实体/短语：当前 query 之外再走几路独立
// 检索，命中项合并进上下文并标注 fromMemory。各路独立检索而非拼接 query，
// 因为关键词检索是整串包含，拼接会让当前 query 也命不中。
func (r *RAGService) AskWithLLMStreamMulti(
	ctx context.Context,
	tenantID int,
	query string,
	supplemental []string,
	gateway LLMGatewayPort,
	maxResults int,
	onSources func(sources []map[string]any),
	onDelta func(delta string),
	extraDocs []map[string]any,
) error {
	if maxResults <= 0 {
		maxResults = 5
	}
	if onDelta == nil {
		onDelta = func(string) {}
	}
	if onSources == nil {
		onSources = func([]map[string]any) {}
	}

	docs, err := r.AskMulti(ctx, tenantID, query, supplemental, maxResults)
	if err != nil {
		return fmt.Errorf("retrieval failed: %w", err)
	}
	// 情景经验（历史工单处置结论）：由调用方按 DataScope 过滤后传入，
	// 与知识库条目区分标注，不参与权威性重排（非 kb 类型）。
	docs = append(docs, extraDocs...)

	// 本体增强：识别 query 中的业务实体（工单号/事件号/CI 名等），
	// 做 1 跳关系扩展，实体卡注入 sources、图谱事实注入 prompt。
	// 查询失败仅降级（不注入），不影响 KB 主链路。
	var ontologyBlock string
	if r.ontology != nil {
		oc := r.ontology.ExtractAndExpand(ctx, tenantID, query)
		if !oc.Empty() {
			ontologyBlock = oc.PromptBlock()
			docs = append(oc.Sources(), docs...)
		}
	}

	// Emit sources first so the UI can show citations while the answer streams.
	onSources(docs)

	if len(docs) == 0 {
		// 知识库无匹配文章时：若已配置 LLM 网关，仍调用大模型用通用 ITSM 知识回答，
		// 而不是直接返回"无内容"模板——否则助手对通用问题（如"你能做什么"）完全失效。
		if gateway != nil {
			generalMessages := []LLMMessage{
				{Role: "system", Content: productAwareFallbackSystemPrompt()},
				{Role: "user", Content: query},
			}
			if err := gateway.ChatStream(ctx, "", generalMessages, onDelta); err != nil {
				r.logger.Warnw("RAGService: general LLM answer failed, falling back to KB-empty template", "error", err)
			} else {
				return nil
			}
		}
		// 无 LLM 网关或 LLM 调用失败：给出静态引导模板
		onDelta(productAwareEmptyKnowledgeFallback())
		return nil
	}

	// Fallback path when there is no LLM gateway: return concatenated snippets.
	if gateway == nil {
		var b strings.Builder
		b.WriteString("知识库检索结果如下：\n\n")
		for i, doc := range docs {
			b.WriteString(fmt.Sprintf("【%d】%v\n", i+1, doc["title"]))
			if snip, ok := doc["snippet"].(string); ok && snip != "" {
				b.WriteString(snip)
				b.WriteString("\n\n")
			}
		}
		onDelta(b.String())
		return nil
	}

	var contextBuilder strings.Builder
	contextBuilder.WriteString("基于以下知识库内容回答用户问题：\n\n")
	truncatedHint := false
	for i, doc := range docs {
		contextBuilder.WriteString(fmt.Sprintf("【文档%d】%v\n", i+1, doc["title"]))
		switch {
		case isEpisodeItem(doc):
			// 情景经验：历史工单的处置结论。必须与知识库正文区分——
			// 它是同类问题的**先例**，不是标准流程。
			contextBuilder.WriteString("（来源：历史工单处置经验，非知识库正文；可信度低于知识库文档）\n")
		case isMemoryItem(doc):
			// 记忆条目必须显式标注：它是「本次会话此前提到过的上下文线索」，
			// 不是「知识库里写着的内容」。不标注的话模型会把两者当同一权威
			// 来源，编造出「文档里写了」的说法——那是伪造溯源。
			contextBuilder.WriteString("（来源：会话记忆上下文线索，非知识库正文）\n")
		}
		if isTruncatedItem(doc) {
			truncatedHint = true
			contextBuilder.WriteString("（以下内容为节选，末尾可能有省略）\n")
		}
		contextBuilder.WriteString(fmt.Sprintf("内容：%v\n\n", doc["snippet"]))
	}
	if truncatedHint {
		// 无工具路径不能承诺「可以调工具」——那时根本没有工具可用。
		// 空承诺比不提示更糟：模型会说自己要调用 get_kb_article，然后编造
		// 它的返回内容。这里如实说明「只有节选」，让它在片段范围内作答，
		// 必要时说明信息不完整。
		contextBuilder.WriteString("提示：部分文档只给出节选。若问题需要具体步骤、参数或例外条件，\n" +
			"请在可见范围内作答，并说明当前依据的是节选内容。\n\n")
	}
	// 本体图谱块：业务实体及其关系邻居（若有）
	if ontologyBlock != "" {
		contextBuilder.WriteString(ontologyBlock)
	}

	prompt := fmt.Sprintf(`%s
用户问题：%s

请根据以上知识库内容与业务实体图谱（如有），用简洁专业的中文回答用户问题。
回答涉及具体业务对象（工单/事件/CI/问题/发布）时，优先依据图谱上下文中的事实，给出对象编号、状态与关联关系。
如果知识库内容没有直接相关的信息，请说明"未在知识库中找到相关答案"。
可以在回答末尾用【文档X】形式引用来源，但不要重复输出文档全文。

回答：`, contextBuilder.String(), query)

	messages := []LLMMessage{
		{Role: "system", Content: "你是IT服务管理知识库助手，基于检索到的知识内容与CMDB/工单图谱事实回答用户问题。图谱中的对象编号、状态、关联关系是系统实时数据，可信度高于推测。"},
		{Role: "user", Content: prompt},
	}

	if err := gateway.ChatStream(ctx, "", messages, onDelta); err != nil {
		return fmt.Errorf("LLM stream failed: %w", err)
	}
	return nil
}

// maxToolRounds 工具循环上限，防止模型无限循环调用工具。
const maxToolRounds = 5

// AskWithLLMStreamWithTools 是 AskWithLLMStream 的工具增强版本：除检索知识库与本体图谱外，
// 还向 LLM 声明一组只读工具。模型若发起工具调用，通过 execTool 执行（由调用方负责
// RBAC 校验与审计），结果回填对话后继续生成，最终答案经 onDelta 流式下发。
//
// 不改动原 AskWithLLMStream 签名；当 gateway 为 nil 或 tools 为空时完全退化为原方法行为，
// 保证既有调用方零回归。execTool 返回的 error 会被序列化为工具结果（{"error": ...}），
// 让模型感知执行失败而不中断整条流。
func (r *RAGService) AskWithLLMStreamWithTools(
	ctx context.Context,
	tenantID int,
	query string,
	gateway LLMGatewayPort,
	maxResults int,
	tools []LLMTool,
	onSources func(sources []map[string]any),
	onDelta func(delta string),
	execTool func(name string, args map[string]any) (any, error),
) error {
	return r.AskWithLLMStreamWithToolsMulti(
		ctx, tenantID, query, nil, gateway, maxResults, tools, onSources, onDelta, execTool, nil)
}

// AskWithLLMStreamWithToolsMulti 是带**补充检索路**的流式问答。
//
// supplemental 是会话记忆抽出的实体/短语（见 handlers/ai/memory.go）：当前
// query 之外再走几路独立检索，命中项合并进上下文并标注 fromMemory。
//
// 为什么不把记忆拼进 query：关键词检索是整串包含，拼接会让当前 query 也
// 命不中。各路独立检索后合并，一路不命中不影响另一路。
//
// 记忆条目在 prompt 里会被显式区分（「来自会话记忆的上下文线索」），不能让
// 模型把「我们之前聊过」当成「知识库里写着」——那是伪造权威。
func (r *RAGService) AskWithLLMStreamWithToolsMulti(
	ctx context.Context,
	tenantID int,
	query string,
	supplemental []string,
	gateway LLMGatewayPort,
	maxResults int,
	tools []LLMTool,
	onSources func(sources []map[string]any),
	onDelta func(delta string),
	execTool func(name string, args map[string]any) (any, error),
	extraDocs []map[string]any,
) error {
	if gateway == nil || len(tools) == 0 {
		return r.AskWithLLMStreamMulti(ctx, tenantID, query, supplemental, gateway, maxResults, onSources, onDelta, extraDocs)
	}
	if maxResults <= 0 {
		maxResults = 5
	}
	if onDelta == nil {
		onDelta = func(string) {}
	}
	if onSources == nil {
		onSources = func([]map[string]any) {}
	}

	// 检索（与 AskWithLLMStream 一致：KB + 本体增强；此处额外合并记忆补充路）
	docs, err := r.AskMulti(ctx, tenantID, query, supplemental, maxResults)
	if err != nil {
		return fmt.Errorf("retrieval failed: %w", err)
	}
	// 情景经验（历史工单处置结论），来源标注同无工具路径。
	docs = append(docs, extraDocs...)
	var ontologyBlock string
	if r.ontology != nil {
		oc := r.ontology.ExtractAndExpand(ctx, tenantID, query)
		if !oc.Empty() {
			ontologyBlock = oc.PromptBlock()
			docs = append(oc.Sources(), docs...)
		}
	}
	// 先发 sources，让前端在答案流式期间渲染引用/实体卡
	onSources(docs)

	var contextBuilder strings.Builder
	if len(docs) > 0 {
		contextBuilder.WriteString("基于以下知识库内容回答用户问题：\n\n")
		truncatedHint := false
		for i, doc := range docs {
			contextBuilder.WriteString(fmt.Sprintf("【文档%d】%v\n", i+1, doc["title"]))
			switch {
			case isEpisodeItem(doc):
				contextBuilder.WriteString("（来源：历史工单处置经验，非知识库正文；可信度低于知识库文档）\n")
			case isMemoryItem(doc):
				// 见 AskWithLLMStreamMulti 的同名注释：记忆条目必须与知识库
				// 正文区分，否则模型会把「聊过」说成「文档里写着」。
				contextBuilder.WriteString("（来源：会话记忆上下文线索，非知识库正文）\n")
			}
			if isTruncatedItem(doc) {
				truncatedHint = true
				contextBuilder.WriteString("（以下内容为节选，末尾可能有省略）\n")
			}
			contextBuilder.WriteString(fmt.Sprintf("内容：%v\n\n", doc["snippet"]))
		}
		if truncatedHint {
			contextBuilder.WriteString("提示：部分文档只给出节选。若问题需要具体步骤、参数或例外条件，\n" +
				"请调用 get_kb_article 按文档 id 读取完整正文后再作答。\n\n")
		}
	} else {
		contextBuilder.WriteString("知识库未检索到相关内容。如用户需要实时业务数据（工单/事件/CI 等），请优先使用工具查询。\n\n")
	}
	if ontologyBlock != "" {
		contextBuilder.WriteString(ontologyBlock)
	}

	prompt := fmt.Sprintf(`%s
用户问题：%s

请根据以上知识库内容与业务实体图谱（如有），用简洁专业的中文回答用户问题。
回答涉及具体业务对象（工单/事件/CI/问题/发布）时，优先依据图谱上下文中的事实，给出对象编号、状态与关联关系。
如用户需要实时业务数据（例如当前有哪些工单），请调用提供的工具查询后再回答，不要臆造数据。
如果知识库内容没有直接相关的信息，请说明"未在知识库中找到相关答案"。
可以在回答末尾用【文档X】形式引用来源，但不要重复输出文档全文。

回答：`, contextBuilder.String(), query)

	messages := []LLMMessage{
		{Role: "system", Content: `你是 IT 服务管理（ITSM）智能助手，基于检索到的知识库内容与 CMDB/工单图谱事实回答用户问题。请遵守以下约定：
1. 口语与错别字纠正：用户常把"工单"说成"工地"，"单子/报修/工单子"也指工单；"测试工单/探针工单"通常指 E2E 或探针产生的测试数据，可先用 list_tickets 查询并询问是否需要清理归档，不要当作未知概念去检索知识库。
2. 图谱中的对象编号、状态、关联关系是系统实时数据，可信度高于推测。需要实时数据（当前有哪些工单、事件统计、CI 列表等）时，必须优先调用已提供的工具获取，严禁编造数据。
3. 你可以调用 create_ticket 创建工单、create_ticket_type 创建工单类型、update_ticket 更新工单；这些写操作会进入审批流，调用后请明确告知用户"已提交、待人工审批（含 invocationId）"，并说明审批通过后才会正式生效。
4. CMDB 本体关联（故障→配置项→工单）：当用户报告某台设备/数据库/服务/网络故障（如"HIS-DB-01 连接超时""护士站电脑蓝屏""PACS 上传失败"）时，必须先定位受影响的配置项（CI），再把工单挂到该 CI 上，形成 ITSM↔CMDB 本体闭环。操作顺序：
   (a) 用 list_cis 定位 CI —— 支持 search 按名称/资产标签/序列号/型号/厂商/云资源ID 模糊匹配，也支持 ciType 按类型过滤（类型名以 GET /cmdb/ontology 返回的为准，如 cmdb_ci_server/cmdb_ci_database/cmdb_ci_business_service）。从返回结果中取 id 作为 ciId。
   (b) 建单时带 ciId：调用 create_ticket 时把 ciId 一并传入，工单创建后会自动绑定到该配置项。
   (c) 若用户先报障建单、后才说清是哪台设备，用 link_ticket_ci 把已存在的工单补挂到 CI（需审批）。
   (d) 影响面分析：用 get_ci_tickets 查询某个 CI 上已关联的工单，判断是否为重复报障、该资产是否反复故障。这在回答"这台服务器最近怎么老出问题"类问题时是必做步骤。
   (e) 若 list_cis 未找到匹配 CI，可正常创建工单，并在回答中明确提示用户补充设备名称/资产编号，不要编造 ciId。`},
		{Role: "user", Content: prompt},
	}

	// 工具循环：模型发起调用 → 执行 → 结果回填 → 再请求，直到模型给出最终回答
	// 同一轮流式问答可能跨多次模型调用。保留首次回执（包括失败），
	// 防止模型重发同一个工具调用时重复执行。不得跨请求或跨租户缓存。
	type toolReceipt struct {
		call    LLMToolCall
		content string
	}
	receipts := make(map[string]toolReceipt)
	for round := 0; round < maxToolRounds; round++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		var toolCalls []LLMToolCall
		if err := gateway.ChatStreamWithTools(ctx, "", messages, tools, onDelta, func(tcs []LLMToolCall) {
			toolCalls = tcs
		}); err != nil {
			return fmt.Errorf("LLM stream failed: %w", err)
		}
		if len(toolCalls) == 0 {
			// 无工具调用：本轮已流式输出最终答案
			return nil
		}

		// 回填 assistant 的工具调用消息与各工具的执行结果
		messages = append(messages, LLMMessage{Role: "assistant", ToolCalls: toolCalls})
		for _, tc := range toolCalls {
			if err := ctx.Err(); err != nil {
				return err
			}
			if cached, exists := receipts[tc.ID]; exists {
				content := cached.content
				if cached.call.Name != tc.Name || cached.call.Arguments != tc.Arguments {
					content = `{"error":"tool_call_id_conflict"}`
				}
				messages = append(messages, LLMMessage{Role: "tool", ToolCallID: tc.ID, Content: content})
				continue
			}
			var result any
			args, valid := parseToolArgs(tc.Arguments)
			switch {
			case strings.TrimSpace(tc.ID) == "":
				result = map[string]string{"error": "missing_tool_call_id"}
			case !valid:
				result = map[string]string{"error": "invalid_tool_arguments"}
			case execTool == nil:
				result = map[string]string{"error": "tool_unavailable"}
			default:
				var execErr error
				result, execErr = execTool(tc.Name, args)
				if execErr != nil {
					// 工具错误可能含有目标系统信息，不回填到模型上下文。
					result = map[string]string{"error": "tool_execution_failed"}
				}
			}
			b, marshalErr := json.Marshal(result)
			if marshalErr != nil {
				b = []byte(`{"error":"failed to serialize tool result"}`)
			}
			if strings.TrimSpace(tc.ID) != "" {
				receipts[tc.ID] = toolReceipt{call: tc, content: string(b)}
			}
			messages = append(messages, LLMMessage{Role: "tool", ToolCallID: tc.ID, Content: string(b)})
		}
		// 继续下一轮，让模型基于工具结果生成最终回答
	}
	return fmt.Errorf("tool loop exceeded max rounds (%d)", maxToolRounds)
}

// 空参数兼容无参工具；其余值必须是完整 JSON 对象，禁止部分解析后执行。
func parseToolArgs(s string) (map[string]any, bool) {
	if strings.TrimSpace(s) == "" {
		return map[string]any{}, true
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(s), &args); err != nil || args == nil {
		return nil, false
	}
	return args, true
}

// IndexArticle adds a knowledge article to all available vector stores.
// It writes to both the connector store and the legacy store and reports any
// partial failure so callers do not mistake an incomplete index for success.
func (r *RAGService) IndexArticle(ctx context.Context, tenantID int, articleID int, title, content string) error {
	// 能力未就绪时索引写入不可能成功。入队侧已按同一判定避免制造注定失败的任务；
	// 这里兜住「入队后配置被撤掉」：命令以无事可做结束，而不是重试到死信。
	if !r.VectorIndexReady() {
		r.logger.Debugw("RAGService: vector indexing unavailable, skipping index write",
			"article_id", articleID, "tenant_id", tenantID)
		return nil
	}

	// Generate embedding once; both stores share the same vector
	var embedding []float32
	if r.embedder != nil {
		var err error
		embedding, err = r.embedder.Embed(title + "\n" + content)
		if err != nil {
			r.logger.Warnw("RAGService: failed to generate embedding, skipping all vector stores", "article_id", articleID, "error", err)
			return fmt.Errorf("failed to generate embedding: %w", err)
		}
	} else {
		// No embedder: keyword fallback can still index if legacy store is available
		r.logger.Debugw("RAGService: no embedder, skipping vector indexing", "article_id", articleID)
		return nil
	}

	insertReq := connectorVector.InsertRequest{
		Chunks: []connectorVector.ChunkInput{{
			ID:      fmt.Sprintf("tenant:%d:kb:%d", tenantID, articleID),
			Content: content,
			Vector:  embedding,
			Metadata: map[string]interface{}{
				"tenantID":   tenantID,
				"objectType": "kb",
				"source":     title,
			},
		}},
	}

	// Dual-write: write to both connector and legacy simultaneously
	if r.vectorStore != nil {
		if err := r.vectorStore.Insert(ctx, insertReq); err != nil {
			if r.vectors != nil {
				if compensationErr := r.vectors.Delete(ctx, tenantID, "kb", articleID); compensationErr != nil {
					r.logger.Errorw("RAGService: failed to compensate legacy vector after connector insert failure", "article_id", articleID, "tenant_id", tenantID, "error", compensationErr)
				}
			}
			return fmt.Errorf("connector vector insert: %w", err)
		}
	}
	if r.vectors != nil {
		if err := r.vectors.Upsert(ctx, tenantID, "kb", articleID, embedding, content, title); err != nil {
			r.logger.Errorw("RAGService: legacy vector upsert failed after connector insert", "article_id", articleID, "tenant_id", tenantID, "error", err)
			return fmt.Errorf("legacy vector upsert: %w", err)
		}
	}

	return nil
}

// RemoveArticle removes a knowledge article from the vector store.
// 真实删除：软删除/取消发布文章时调用，物理移除 vectors 表中的残留向量，
// 使检索侧不再依赖 enrichment 阶段的兜底过滤。幂等：条目不存在时静默成功。
func (r *RAGService) RemoveArticle(ctx context.Context, tenantID int, articleID int) error {
	var deleteErrors []error

	// Clean connector store
	if r.vectorStore != nil {
		if err := r.vectorStore.Delete(ctx, []string{fmt.Sprintf("tenant:%d:kb:%d", tenantID, articleID)}); err != nil {
			r.logger.Warnw("RAGService: failed to remove article from connector vector store", "article_id", articleID, "tenant_id", tenantID, "error", err)
			deleteErrors = append(deleteErrors, fmt.Errorf("connector vector delete: %w", err))
		}
	}
	// Also clean legacy store if available
	// 删除不依赖 useVector：即使检索因 embedder/配置不可用而降级，历史向量仍需清理。
	if r.vectors != nil {
		if err := r.vectors.Delete(ctx, tenantID, "kb", articleID); err != nil {
			r.logger.Warnw("RAGService: failed to remove article vector from legacy store", "article_id", articleID, "tenant_id", tenantID, "error", err)
			deleteErrors = append(deleteErrors, fmt.Errorf("legacy vector delete: %w", err))
		}
	}
	if len(deleteErrors) > 0 {
		return errors.Join(deleteErrors...)
	}
	r.logger.Infow("RAGService: article vector removed", "article_id", articleID, "tenant_id", tenantID)
	return nil
}

// GetStats returns RAG service statistics
func (r *RAGService) GetStats() map[string]interface{} {
	return map[string]interface{}{
		"use_vector":    r.useVector,
		"use_keyword":   r.useKeyword,
		"hybrid_search": r.hybridSearch,
	}
}

// CheckHealth checks RAG service health
func (r *RAGService) CheckHealth(ctx context.Context) map[string]interface{} {
	health := map[string]interface{}{
		"status": "healthy",
		"time":   time.Now().Format(time.RFC3339),
	}

	// Check vector store
	if r.useVector {
		if r.vectors != nil {
			health["vector_store"] = "connected"
		} else {
			health["vector_store"] = "not configured"
		}
	} else {
		health["vector_store"] = "disabled"
	}

	// Check embedder
	if r.embedder != nil {
		health["embedder"] = "available"
	} else {
		health["embedder"] = "not configured"
	}

	// Test embedding generation
	if r.embedder != nil {
		_, err := r.embedder.Embed("health check")
		if err != nil {
			health["embedder"] = fmt.Sprintf("error: %v", err)
			health["status"] = "degraded"
		}
	}

	return health
}

// snippet extracts a preview from content
// snippetLimit 是关键词检索返回给模型的正文片段长度（字符数）。
//
// 它是「摘要层」的长度上限：模型先看片段判断相关性，需要细节时用
// get_kb_article 取全文（渐进式披露）。定得太小会让片段答不了问题，
// 定得太大则每次都把全文塞进上下文，浪费 token 且稀释注意力。
const snippetLimit = 160

func snippet(s string, n int) string {
	if n <= 0 {
		n = 160
	}
	if len(s) <= n {
		return s
	}
	// Try to cut at a sentence boundary
	cut := s[:n]
	lastPeriod := strings.LastIndex(cut, "。")
	lastNewline := strings.LastIndex(cut, "\n")
	cutPos := lastPeriod
	if lastNewline > cutPos {
		cutPos = lastNewline
	}
	if cutPos > n/2 {
		return s[:cutPos+1] + "..."
	}
	return s[:n] + "..."
}
