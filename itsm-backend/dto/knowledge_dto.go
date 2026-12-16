package dto

import (
	"time"
)

// 创建知识库文章请求
type CreateKnowledgeArticleRequest struct {
	Title    string   `json:"title" binding:"required"`
	Content  string   `json:"content" binding:"required,min=1,max=10000"`
	Category string   `json:"category" binding:"required,max=50"`
	Tags     []string `json:"tags"`

	// 知识可引用性 L1：时效性。均为可选，留空表示「长期有效、不设复核」。
	ValidFrom          *time.Time `json:"validFrom"`
	ValidUntil         *time.Time `json:"validUntil"`
	ReviewIntervalDays *int       `json:"reviewIntervalDays" binding:"omitempty,min=0,max=3650"`

	// 知识可引用性 L2：权威性。0=普通 10=部门推荐 20=官方标准 30=唯一真相源。
	AuthorityLevel *int `json:"authorityLevel" binding:"omitempty,min=0,max=30"`
}

// 更新知识库文章请求
type UpdateKnowledgeArticleRequest struct {
	Title    *string  `json:"title"`
	Content  *string  `json:"content"`
	Category *string  `json:"category"`
	Status   *string  `json:"status"`
	Tags     []string `json:"tags"`

	// 知识可引用性 L1：时效性。指针语义即「不传=保持不变」。
	// 传 nil 指针本身在部分更新里就是「不改」，要解除时效需显式传空字符串等哨兵，
	// 当前版本请通过复核接口与创建时的声明管理时效，暂不支持把已设时效改回永久。
	ValidFrom          *time.Time `json:"validFrom"`
	ValidUntil         *time.Time `json:"validUntil"`
	ReviewIntervalDays *int       `json:"reviewIntervalDays" binding:"omitempty,min=0,max=3650"`

	// 知识可引用性 L2：权威性。
	AuthorityLevel *int `json:"authorityLevel" binding:"omitempty,min=0,max=30"`

	// 注意：这里刻意不暴露 LastReviewedAt。
	// 复核时间是可引用性的判定依据，一旦允许客户端直接写入，
	// 就能随便把时间改成未来值来消除逾期提醒，L1 会形同虚设。
	// 复核请走 POST /api/v1/knowledge/articles/:id/review。
}

// KnowledgeFreshness 时效状态，随文章响应返回，供前端提示「内容可能已过期」。
type KnowledgeFreshness struct {
	// Verdict 时效判定结果：ok / not_yet_effective / expired / review_overdue
	Verdict string `json:"verdict"`
	// Citable 当前是否可被 RAG 引用
	Citable bool `json:"citable"`
	// ReviewDueAt 下次复核到期时间，未设复核周期时为空
	ReviewDueAt *time.Time `json:"reviewDueAt,omitempty"`
}

// KnowledgeArticleReviewResult 保留评审动作原有的审计字段，文章字段与详情接口同源。
type KnowledgeArticleReviewResult struct {
	*KnowledgeArticleResponse
	AuthorID      int        `json:"authorId"`
	AuthorName    string     `json:"authorName,omitempty"`
	ReviewerID    *int       `json:"reviewerId,omitempty"`
	ReviewedAt    *time.Time `json:"reviewedAt,omitempty"`
	ReviewComment string     `json:"reviewComment,omitempty"`
}

type KnowledgeArticleListItem struct {
	KnowledgeArticleResponse
	IsAuthor bool `json:"isAuthor"`
}

type KnowledgeArticleResponse struct {
	PublishedVersion *int   `json:"publishedVersion,omitempty"`
	ID               int    `json:"id"`
	Title            string `json:"title"`
	Content          string `json:"content"`
	Category         string `json:"category"`
	Status           string `json:"status"`
	// IsPublished 与 Status 同源，但显式透出布尔值，避免 API 消费者靠字符串
	// 反推可见性（历史响应里该字段恒为 null）。
	IsPublished bool      `json:"isPublished"`
	Author      string    `json:"author"`
	Views       int       `json:"views"`
	Tags        []string  `json:"tags"`
	TenantID    int       `json:"tenantId"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`

	// 评审状态（draft / under_review / approved / rejected），与 Status 是两条
	// 独立的轴：Status 由 is_published 派生（草稿 vs 已发布），评审状态描述
	// 内容是否过审。发布门禁要求 review_status == approved，而历史数据里存在
	// 「未过评审就已发布」的文章，所以两者都不能靠另一个推出来。
	// 此前响应里根本没有这个字段：库里有 under_review 的文章，API 消费者却
	// 只能看到 status=draft，无法判断「卡在评审中」还是「只是没发布」，
	// 也无法预判 /publish 会不会被 409 拒绝。
	ReviewStatus string `json:"reviewStatus"`

	// 知识可引用性 L1：时效性
	ValidFrom          *time.Time          `json:"validFrom,omitempty"`
	ValidUntil         *time.Time          `json:"validUntil,omitempty"`
	LastReviewedAt     *time.Time          `json:"lastReviewedAt,omitempty"`
	ReviewIntervalDays int                 `json:"reviewIntervalDays"`
	Freshness          *KnowledgeFreshness `json:"freshness,omitempty"`

	// 知识可引用性 L2：权威性
	AuthorityLevel int `json:"authorityLevel"`

	// 来源追溯：文章由哪个问题沉淀而来；空 = 手工创建
	SourceProblemID *int `json:"sourceProblemId,omitempty"`
}

// 知识库文章列表请求
type ListKnowledgeArticlesRequest struct {
	Page     int    `form:"page" binding:"min=1"`
	PageSize int    `form:"pageSize" binding:"min=1,max=100"`
	Category string `form:"category"`
	Status   string `form:"status"`
	Search   string `form:"search"`
}

// KnowledgeSearchItem 知识检索结果项。
//
// 历史实现用 map 手拼响应，key 直接写成 is_published / relevance_score /
// created_at 等 snake_case，等于把持久化列名泄漏成 API 字段；调用方按
// camelCase 契约读取时全部读到 undefined。这里用 DTO 固定字段名。
type KnowledgeSearchItem struct {
	ID             int       `json:"id"`
	Title          string    `json:"title"`
	Category       string    `json:"category"`
	Snippet        string    `json:"snippet"`
	Tags           []string  `json:"tags"`
	IsPublished    bool      `json:"isPublished"`
	RelevanceScore float64   `json:"relevanceScore"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// KnowledgeSearchResponse 知识检索响应。
//
// 检索是 top-N（limit 上限 50）而非分页遍历：total 是本次返回条数，
// truncated 明确告知「还有更多结果被 limit 截断」，避免调用方把截断结果
// 当成全集（C3「截断不可判断」）。
type KnowledgeSearchResponse struct {
	Items     []KnowledgeSearchItem `json:"items"`
	Total     int                   `json:"total"`
	Limit     int                   `json:"limit"`
	Truncated bool                  `json:"truncated"`
}

// KnowledgeStatsResponse 知识库统计响应
type KnowledgeStatsResponse struct {
	Total      int             `json:"total"`      // 总文章数
	Published  int             `json:"published"`  // 已发布文章数
	Draft      int             `json:"draft"`      // 草稿数
	Views      int64           `json:"views"`      // 总浏览次数
	Rating     float64         `json:"rating"`     // 平均评分 (基于点赞数)
	Categories []CategoryStats `json:"categories"` // 按分类统计
}

// CategoryStats 分类统计
type CategoryStats struct {
	Name  string `json:"name"`  // 分类名称
	Count int    `json:"count"` // 文章数量
}

// KnowledgeArticleVersionResponse 文章版本历史响应
type KnowledgeArticleVersionResponse struct {
	ID            int       `json:"id"`
	ArticleID     int       `json:"articleId"`
	Version       int       `json:"version"`
	Title         string    `json:"title"`
	Content       string    `json:"content"`
	Category      string    `json:"category"`
	Tags          []string  `json:"tags"`
	AuthorID      int       `json:"authorId"`
	AuthorName    string    `json:"authorName"`
	ChangeSummary string    `json:"changeSummary"`
	CreatedAt     time.Time `json:"createdAt"`
}

// ListArticleVersionsRequest 列出版本请求
type ListArticleVersionsRequest struct {
	Page     int `form:"page" binding:"min=1"`
	PageSize int `form:"pageSize" binding:"min=1,max=50"`
}

// RestoreArticleVersionRequest 恢复版本请求
type RestoreArticleVersionRequest struct {
	Version int `json:"version" binding:"required,min=1"`
}

// ArticleSessionResponse 协作会话响应
type ArticleSessionResponse struct {
	SessionID     int       `json:"sessionId"`
	ArticleID     int       `json:"articleId"`
	UserID        int       `json:"userId"`
	UserName      string    `json:"userName"`
	SessionToken  string    `json:"sessionToken"`
	Status        string    `json:"status"`
	LastHeartbeat time.Time `json:"lastHeartbeat"`
	CreatedAt     time.Time `json:"createdAt"`
}

// CreateSessionRequest 创建会话请求
type CreateSessionRequest struct {
	ArticleID int `json:"articleId" binding:"required,min=1"`
}

// SessionHeartbeatRequest 心跳请求
type SessionHeartbeatRequest struct {
	SessionToken string `json:"sessionToken" binding:"required"`
	CursorPos    *int   `json:"cursorPosition"`
}
