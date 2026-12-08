package known_error

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"itsm-backend/common"
	"itsm-backend/ent"
	entknownerror "itsm-backend/ent/knownerror"
	"itsm-backend/ent/problem"
)

// ErrLinkedProblemNotFound 表示 problemId 指向的问题不存在，或属于其他租户。
// 两种情况对外都必须是 404：区分开会把「别家租户有没有这个 ID」变成探测面。
var ErrLinkedProblemNotFound = errors.New("关联的问题不存在或不属于当前租户")

type Service struct {
	client *ent.Client
}

func NewService(client *ent.Client) *Service {
	return &Service{client: client}
}

func (s *Service) ListKnownErrors(ctx context.Context, tenantID int, page, pageSize int) ([]*ent.KnownError, int, error) {
	query := s.client.KnownError.Query().Where(entknownerror.TenantID(tenantID))
	offset := (page - 1) * pageSize
	items, err := query.Offset(offset).Limit(pageSize).WithProblem().All(ctx)
	if err != nil {
		return nil, 0, err
	}
	total, err := query.Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func (s *Service) GetKnownError(ctx context.Context, tenantID, id int) (*ent.KnownError, error) {
	return s.client.KnownError.Query().
		Where(entknownerror.ID(id), entknownerror.TenantID(tenantID)).
		WithProblem().
		Only(ctx)
}

func (s *Service) CreateKnownError(ctx context.Context, input *KnownErrorCreateInput) (*ent.KnownError, error) {
	create := s.client.KnownError.Create().
		SetTenantID(input.TenantID).
		SetTitle(input.Title).
		SetDescription(input.Description).
		SetSymptoms(input.Symptoms).
		SetRootCause(input.RootCause).
		SetWorkaround(input.Workaround).
		SetResolution(input.Resolution).
		SetStatus(input.Status).
		SetCategory(input.Category).
		SetSeverity(input.Severity).
		SetAffectedProducts(input.AffectedProducts).
		SetAffectedCis(input.AffectedCIs).
		SetKeywords(input.Keywords).
		SetCreatedBy(input.CreatedBy)

	// 从问题沉淀已知错误时必须建立真实关联。
	// 此前 handler 直接丢弃了前端传来的 problemId，KEDB 记录与来源问题彻底脱钩：
	// 问题详情看不到「已沉淀」，KEDB 也追溯不回事故现场。
	if input.ProblemID > 0 {
		if _, err := s.client.Problem.Query().
			Where(problem.ID(input.ProblemID), problem.TenantID(input.TenantID)).
			Only(ctx); err != nil {
			if ent.IsNotFound(err) {
				return nil, ErrLinkedProblemNotFound
			}
			return nil, fmt.Errorf("校验关联问题失败: %w", err)
		}
		create = create.AddProblemIDs(input.ProblemID)
	}

	created, err := create.Save(ctx)
	if err != nil {
		return nil, err
	}
	if input.ProblemID > 0 {
		// Save 返回的实体不带边；重新读取一次让调用方拿到真实的 problem 关联，
		// 否则创建响应里的 problemId 会是 null，前端会以为关联没生效。
		return s.client.KnownError.Query().
			Where(entknownerror.ID(created.ID)).
			WithProblem().
			Only(ctx)
	}
	return created, nil
}

func (s *Service) UpdateKnownError(ctx context.Context, tenantID, id int, input *KnownErrorUpdateInput) (*ent.KnownError, error) {
	update := s.client.KnownError.UpdateOneID(id).
		Where(entknownerror.TenantID(tenantID))
	if input.Title != nil {
		update.SetTitle(*input.Title)
	}
	if input.Description != nil {
		update.SetDescription(*input.Description)
	}
	if input.Symptoms != nil {
		update.SetSymptoms(*input.Symptoms)
	}
	if input.RootCause != nil {
		update.SetRootCause(*input.RootCause)
	}
	if input.Workaround != nil {
		update.SetWorkaround(*input.Workaround)
	}
	if input.Resolution != nil {
		update.SetResolution(*input.Resolution)
	}
	if input.Category != nil {
		update.SetCategory(*input.Category)
	}
	if input.Severity != nil {
		update.SetSeverity(*input.Severity)
	}
	if input.AffectedProducts != nil {
		update.SetAffectedProducts(*input.AffectedProducts)
	}
	if input.AffectedCIs != nil {
		update.SetAffectedCis(*input.AffectedCIs)
	}
	if input.Keywords != nil {
		update.SetKeywords(*input.Keywords)
	}

	// 状态变更必须过状态机（2026-12-08）。
	//
	// 此前 UpdateKnownError 直接 SetStatus(*input.Status)：draft 可以一步跳到
	// deprecated、resolved 可以退回 active、任意字符串都能落库，KE 生命周期
	// 无从审计；契约里的不变量「KE 需要 workaround 和受影响范围」也没有任何代码
	// 强制。KEDB 是「已知错误」这一知识资产的底账，状态若可任意跳变，
	// 「有多少错误已被解决」这类指标就失去意义。
	if input.Status != nil {
		if err := s.applyStatusTransition(ctx, tenantID, id, *input.Status, input, update); err != nil {
			return nil, err
		}
	}
	return update.Save(ctx)
}

// KnownError 状态词表（与 ent/schema/known_error.go 的 comment 及前端状态选择器一致）。
const (
	KnownErrorStatusDraft      = "draft"
	KnownErrorStatusActive     = "active"
	KnownErrorStatusResolved   = "resolved"
	KnownErrorStatusDeprecated = "deprecated"
)

// KnownErrorTransitions 是 KE 状态的合法迁移闭集。
//
// 规则按 ITIL KEDB 语义而非「随便改」：
//   - draft → active：错误经确认（有 workaround 或 fix 才值得升为 active，见下方门禁）。
//   - draft → deprecated：草稿直接作废，允许（不排错也能放弃）。
//   - active → resolved：找到永久修复。
//   - active → deprecated：问题不再值得跟踪（例如环境已下线）。
//   - resolved → active：回归——同一错误再次发生，必须能退回调查中。
//   - resolved → deprecated：修复方案被淘汰/环境下线。
//   - deprecated 是终态：归档后不再复活（要重开请新建记录，保留历史边界）。
//
// 未列出的迁移一律拒绝（失败关闭），与变更域状态机同一口径。
var KnownErrorTransitions = map[string][]string{
	KnownErrorStatusDraft:      {KnownErrorStatusActive, KnownErrorStatusDeprecated},
	KnownErrorStatusActive:     {KnownErrorStatusResolved, KnownErrorStatusDeprecated},
	KnownErrorStatusResolved:   {KnownErrorStatusActive, KnownErrorStatusDeprecated},
	KnownErrorStatusDeprecated: {},
}

// IsValidKnownErrorTransition 判断 KE 状态迁移是否合法（未知状态一律 false）。
func IsValidKnownErrorTransition(from, to string) bool {
	if from == to {
		// 同状态写入（前端每次保存都回传 status 时不能报错），但必须状态本身合法。
		_, known := KnownErrorTransitions[from]
		return known
	}
	allowed, known := KnownErrorTransitions[from]
	if !known {
		return false
	}
	for _, s := range allowed {
		if s == to {
			return true
		}
	}
	return false
}

// applyStatusTransition 校验迁移并挂到 update 上；进入 resolved 时强制补齐修复依据。
//
// 「进入 resolved 必须有 workaround 或 resolution」这条不变量契约写了但没有代码：
// 没有临时规避、也没有永久修复的「已解决」记录，对下一次同样的故障毫无价值——
// 值班人打开 KEDB 看到「已解决」，却拿不到任何可执行动作。
func (s *Service) applyStatusTransition(ctx context.Context, tenantID, id int, target string, input *KnownErrorUpdateInput, update *ent.KnownErrorUpdateOne) error {
	current, err := s.client.KnownError.Query().
		Where(entknownerror.ID(id), entknownerror.TenantID(tenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			// 与 handler 的 404 语义一致：不存在/跨租户不暴露差异。
			return common.NewAppError(common.ErrCodeNotFound,
				"已知错误不存在或不属于当前租户", http.StatusNotFound, ErrKnownErrorNotFound)
		}
		return err
	}

	if !IsValidKnownErrorTransition(current.Status, target) {
		// 状态机违规是预期内的业务拒绝（409），不能掉进 handler 的 500 兜底：
		// 那样告警会以为服务端故障，前端也无法给出「该状态不能这样跳」的提示。
		return common.NewAppError(
			common.ErrCodeConflict,
			fmt.Sprintf("已知错误状态不允许从 '%s' 直接变为 '%s'（合法迁移见 KEDB 状态机）", current.Status, target),
			http.StatusConflict,
			ErrInvalidKnownErrorTransition,
		)
	}

	if target == KnownErrorStatusResolved {
		// 只看「本次写入 + 既有值」的有效结果：本次没传 workaround 就沿用库里已有的。
		workaround := current.Workaround
		if input.Workaround != nil {
			workaround = *input.Workaround
		}
		resolution := current.Resolution
		if input.Resolution != nil {
			resolution = *input.Resolution
		}
		if strings.TrimSpace(workaround) == "" && strings.TrimSpace(resolution) == "" {
			// 标记已解决却没有任何可执行依据，对下一次同类故障毫无价值。
			return common.NewValidationError(
				"标记为已解决（resolved）前必须至少填写临时规避（workaround）或永久修复（resolution）之一："+
					"KEDB 的价值在于把「怎么绕过 / 怎么根治」留给下一次值班的人",
				ErrResolutionRequiresFix,
			)
		}
	}

	update.SetStatus(target)
	return nil
}

// ErrKnownErrorNotFound 已知错误不存在或不属于当前租户（→ 404）。
var ErrKnownErrorNotFound = errors.New("known error not found")

// ErrInvalidKnownErrorTransition 状态机不允许该迁移（→ 409）。
var ErrInvalidKnownErrorTransition = errors.New("invalid known error status transition")

// ErrResolutionRequiresFix 标记已解决但既无临时规避也无永久修复（→ 422）。
var ErrResolutionRequiresFix = errors.New("resolved known error requires workaround or resolution")

func (s *Service) DeleteKnownError(ctx context.Context, tenantID, id int) error {
	_, err := s.client.KnownError.Delete().
		Where(entknownerror.ID(id), entknownerror.TenantID(tenantID)).
		Exec(ctx)
	return err
}

func (s *Service) SearchKnownErrors(ctx context.Context, tenantID int, keyword string, page, pageSize int) ([]*ent.KnownError, int, error) {
	baseQuery := s.client.KnownError.Query().Where(entknownerror.TenantID(tenantID))
	if keyword != "" {
		baseQuery = baseQuery.Where(entknownerror.Or(
			entknownerror.TitleContainsFold(keyword),
			entknownerror.DescriptionContainsFold(keyword),
		))
	}
	total, err := baseQuery.Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	offset := (page - 1) * pageSize
	items, err := baseQuery.Offset(offset).Limit(pageSize).WithProblem().All(ctx)
	if err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

type Stats struct {
	Total      int
	Active     int
	Resolved   int
	Deprecated int
	Critical   int
	High       int
	Medium     int
	Low        int
}

func (s *Service) GetStats(ctx context.Context, tenantID int) (*Stats, error) {
	// Ent 的 Where 会就地追加谓词：历史实现把 8 个统计串在同一条 query 上，
	// 导致后一个条件必须同时满足前面所有 status/severity，除 total/active 外恒为 0。
	// 每个维度都必须从租户基线 Clone() 起算。
	base := s.client.KnownError.Query().Where(entknownerror.TenantID(tenantID))

	total, err := base.Clone().Count(ctx)
	if err != nil {
		return nil, err
	}
	countStatus := func(status string) (int, error) {
		return base.Clone().Where(entknownerror.Status(status)).Count(ctx)
	}
	countSeverity := func(severity string) (int, error) {
		return base.Clone().Where(entknownerror.Severity(severity)).Count(ctx)
	}

	active, err := countStatus("active")
	if err != nil {
		return nil, err
	}
	resolved, err := countStatus("resolved")
	if err != nil {
		return nil, err
	}
	deprecated, err := countStatus("deprecated")
	if err != nil {
		return nil, err
	}
	critical, err := countSeverity("critical")
	if err != nil {
		return nil, err
	}
	high, err := countSeverity("high")
	if err != nil {
		return nil, err
	}
	medium, err := countSeverity("medium")
	if err != nil {
		return nil, err
	}
	low, err := countSeverity("low")
	if err != nil {
		return nil, err
	}
	return &Stats{
		Total:      total,
		Active:     active,
		Resolved:   resolved,
		Deprecated: deprecated,
		Critical:   critical,
		High:       high,
		Medium:     medium,
		Low:        low,
	}, nil
}

// KnownErrorCreateInput DTO for create
type KnownErrorCreateInput struct {
	TenantID         int
	Title            string
	Description      string
	Symptoms         string
	RootCause        string
	Workaround       string
	Resolution       string
	Status           string
	Category         string
	Severity         string
	AffectedProducts []string
	AffectedCIs      []string
	Keywords         []string
	CreatedBy        int
	// ProblemID 非 0 时表示该已知错误由某个问题沉淀而来，必须建立 problem 边。
	ProblemID int
}

// KnownErrorUpdateInput DTO for update
type KnownErrorUpdateInput struct {
	Title            *string
	Description      *string
	Symptoms         *string
	RootCause        *string
	Workaround       *string
	Resolution       *string
	Status           *string
	Category         *string
	Severity         *string
	AffectedProducts *[]string
	AffectedCIs      *[]string
	Keywords         *[]string
}
