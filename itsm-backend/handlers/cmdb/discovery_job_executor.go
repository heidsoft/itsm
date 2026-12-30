package cmdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.uber.org/zap"

	"itsm-backend/ent"
	"itsm-backend/service/cloud"
)

// maxDiscoveryPages 是单个 scope 允许翻的最大页数。
//
// 适配器若回显不变的 NextToken（或恒返回同一个非空 token），无上限的 for{}
// 会让 job 永不结束：计费 API 被持续放大、账号级限流、worker 被占死。
// 命中上限时**必须返回 scopeFailure 终止整个 scope**，不能静默 break ——
// 循环后面的缺失扫描会把「没扫到的存量资源」当作本轮未出现而推进
// missing_count，连续几轮就误置 stale（与漏洞同步跳过收口同理）。
const maxDiscoveryPages = 100

// DiscoveryAdapterProvider 是执行器对适配器注册表的窄依赖（生产实现 *cloud.Registry）。
type DiscoveryAdapterProvider interface {
	Get(provider, serviceCode string) (cloud.CloudDiscoveryAdapter, bool)
}

var _ DiscoveryAdapterProvider = (*cloud.Registry)(nil)

// DiscoveryJobExecutor 是 job 级云发现执行器，消费出箱命令 `cmdb.cloud_discovery.run`。
//
// 链路：payload 解析 → 认领 job（租约 + fencing token，双写命令租约由 commandbus
// 负责，job 租约权威在本执行器）→ 解析 source/account/凭据 → 按
// serviceCodes × regions 逐 scope 拉取 → 与 CloudResource 按 identity_hash 做
// diff（create/update/unchanged）→ DiscoveryResult 落库 → 资源写回并维护
// first/last_seen、missing_count（超阈值置 stale）→ 进度/心跳/取消检查 →
// 终态 + summary + source.last_success_at。
//
// 与旧 Runner.RunAll 的区别：RunAll 直接 upsert CI、绕过 discovery_jobs/results/
// CloudResource 三张表，且忽略命令 payload；本执行器是唯一生产路径。
type DiscoveryJobExecutor struct {
	repo        Repository
	adapters    DiscoveryAdapterProvider
	resolver    cloud.TenantSecretResolver
	ciProjector *DiscoveryCIProjector
	scopeStates ScopeStateRepository
	logger      *zap.SugaredLogger
	workerID    string
	leaseTTL    time.Duration
}

// maxScopeWatermarkFailures 是同一覆盖水位线的连续失败上限：达上限重置水位线
// 从零开窗，防 provider 游标失效后无限续扫同一条死路径。
const maxScopeWatermarkFailures = 3

// ciProjector 允许为 nil（CI 域未装配），此时每条资源记一次 ciUnavailable 而不是静默不回写。
func NewDiscoveryJobExecutor(repo Repository, adapters DiscoveryAdapterProvider, resolver cloud.TenantSecretResolver, ciProjector *DiscoveryCIProjector, logger *zap.SugaredLogger) *DiscoveryJobExecutor {
	if logger == nil {
		logger = zap.NewNop().Sugar()
	}
	ttl := 5 * time.Minute
	return &DiscoveryJobExecutor{
		repo:        repo,
		adapters:    adapters,
		resolver:    resolver,
		ciProjector: ciProjector,
		logger:      logger,
		workerID:    fmt.Sprintf("discovery-%s-%d", hostnameShort(), os.Getpid()),
		leaseTTL:    ttl,
	}
}

// SetScopeStateRepository 注入覆盖水位线仓储（可选）。未注入时每轮开新窗，
// 语义与无水位线的旧实现一致。
func (e *DiscoveryJobExecutor) SetScopeStateRepository(repo ScopeStateRepository) {
	e.scopeStates = repo
}

// Handle 实现 commandbus.Handler。
func (e *DiscoveryJobExecutor) Handle(ctx context.Context, command *ent.OperationalCommand) error {
	if e == nil || e.repo == nil {
		return fmt.Errorf("discovery job executor is not configured")
	}
	if command == nil || command.TenantID <= 0 {
		return fmt.Errorf("tenant-scoped cloud discovery command is required")
	}
	var payloadJobID int
	if command.Payload != nil {
		switch v := command.Payload["discoveryJobId"].(type) {
		case float64:
			payloadJobID = int(v)
		case int:
			payloadJobID = v
		case json.Number:
			n, _ := v.Int64()
			payloadJobID = int(n)
		}
	}
	if payloadJobID <= 0 {
		return fmt.Errorf("discovery command payload missing discoveryJobId (command=%d)", command.ID)
	}
	return e.Execute(ctx, command.TenantID, payloadJobID)
}

// Execute 执行单个 discovery job。
func (e *DiscoveryJobExecutor) Execute(ctx context.Context, tenantID, jobID int) error {
	job, err := e.repo.GetDiscoveryJob(ctx, tenantID, jobID)
	if err != nil {
		return fmt.Errorf("load discovery job %d: %w", jobID, err)
	}
	// 终态任务的重复投递（outbox 至少一次语义）直接幂等吞掉。
	if isTerminalDiscoveryJobStatus(job.Status) {
		e.logger.Infow("discovery job already terminal, skip", "job", jobID, "status", job.Status)
		return nil
	}

	now := time.Now()
	if _, err := ClaimDiscoveryJob(job, e.workerID, now, e.leaseTTL); err != nil {
		if err == ErrJobAttemptsExhausted {
			return e.failJob(ctx, job, "attempts_exhausted", "发现任务重试次数已耗尽")
		}
		// 租约被其他 worker 持有：按可重试错误返回，commandbus 退避后重投。
		return fmt.Errorf("claim discovery job %d: %w", jobID, err)
	}
	if err := e.repo.UpdateDiscoveryJob(ctx, job); err != nil {
		return fmt.Errorf("persist claim for job %d: %w", jobID, err)
	}

	source, err := e.repo.GetDiscoverySource(ctx, tenantID, job.SourceID)
	if err != nil {
		return e.failJob(ctx, job, "source_not_found", fmt.Sprintf("发现源不存在: %v", err))
	}
	if !source.IsActive {
		return e.failJob(ctx, job, "source_inactive", "发现源已停用")
	}
	account, err := e.repo.GetCloudAccount(ctx, tenantID, source.CloudAccountID)
	if err != nil {
		return e.failJob(ctx, job, "account_not_found", fmt.Sprintf("云账号不存在: %v", err))
	}
	if !account.IsActive {
		return e.failJob(ctx, job, "account_inactive", "云账号已停用")
	}
	if e.resolver == nil {
		return e.failJob(ctx, job, "resolver_missing", "云凭据解析器未装配")
	}
	credential, err := e.resolver.Resolve(ctx, tenantID, account.CredentialRef)
	if err != nil {
		return e.failJob(ctx, job, "credential_resolve_failed", fmt.Sprintf("解析云凭据失败: %v", err))
	}
	// Never persist resolved material: adapters receive a request-local copy.
	resolvedAccount := entCloudAccountFromDomain(account)
	resolvedAccount.CredentialRef = credential
	accountEnt := resolvedAccount

	summary := map[string]interface{}{
		"discovered": 0, "created": 0, "updated": 0, "unchanged": 0, "missing": 0,
	}
	var (
		counts           discoveryScopeCounts
		ciCounts         ciProjectionCounts
		failedScopes     []string
		completedScopes  []string
		failedDetails    []discoveryScopeFailure
		firstScopeCode   string
		firstScopeReason string
	)

	scopes, emptyReason, err := e.resolveScopes(ctx, source, accountEnt)
	if err != nil {
		return e.failJob(ctx, job, "scope_resolution_failed", err.Error())
	}
	if len(scopes) == 0 {
		return e.failJob(ctx, job, "no_scopes", emptyReason)
	}

	scopeFailed := false
	for i, sc := range scopes {
		// 取消检查：每 scope 前重读一次（API 侧只写 cancel_requested_at）。
		fresh, err := e.repo.GetDiscoveryJob(ctx, tenantID, jobID)
		if err == nil && fresh.CancelRequestedAt != nil {
			if err := TransitionDiscoveryJob(job, DiscoveryJobCancelled, time.Now()); err == nil {
				if uerr := e.repo.UpdateDiscoveryJob(ctx, job); uerr != nil {
					return fmt.Errorf("persist cancel for job %d: %w", jobID, uerr)
				}
				e.logger.Infow("discovery job cancelled by request", "job", jobID)
				return nil
			}
		}

		scopeErr := e.runScope(ctx, job, source, accountEnt, sc, &ciCounts, &counts)
		if scopeErr != nil {
			scopeFailed = true
			code := scopeErrorCode(scopeErr)
			message := truncateScopeMessage(scopeErr.Error(), 400)
			if firstScopeCode == "" {
				firstScopeCode = code
				firstScopeReason = message
			}
			failedScopes = append(failedScopes, sc.serviceCode+"/"+sc.region)
			failedDetails = append(failedDetails, discoveryScopeFailure{
				ServiceCode: sc.serviceCode,
				Region:      sc.region,
				ErrorCode:   code,
				Message:     message,
			})
			e.logger.Warnw("discovery scope failed", "job", jobID, "scope", sc.serviceCode+"/"+sc.region, "error", scopeErr)
		} else {
			completedScopes = append(completedScopes, sc.serviceCode+"/"+sc.region)
		}

		// 进度 + 心跳 + 租约续期持久化。
		job.CompletedScopes = completedScopes
		job.FailedScopes = failedScopes
		job.Progress = (i + 1) * 100 / len(scopes)
		_ = HeartbeatDiscoveryJob(job, e.workerID, job.FencingToken, time.Now(), e.leaseTTL)
		if err := e.repo.UpdateDiscoveryJob(ctx, job); err != nil {
			return fmt.Errorf("persist progress for job %d: %w", jobID, err)
		}
	}

	summary["discovered"] = counts.discovered
	summary["created"] = counts.created
	summary["updated"] = counts.updated
	summary["unchanged"] = counts.unchanged
	summary["missing"] = counts.missing
	summary["pending"] = counts.pending
	summary["pendingDuplicates"] = counts.pendingDuplicates
	summary["applyFailed"] = counts.applyFailed
	summary["failedScopes"] = failedScopes
	if len(failedDetails) > 0 {
		summary["failedScopeDetails"] = failedDetails
	}
	ciCounts.mergeInto(summary)

	now = time.Now()
	var finalStatus string
	if scopeFailed && len(completedScopes) == 0 {
		finalStatus = DiscoveryJobFailed
	} else if scopeFailed {
		finalStatus = DiscoveryJobPartialFailed
	} else {
		finalStatus = DiscoveryJobSucceeded
	}
	if finalStatus == DiscoveryJobSucceeded {
		// 显式走 discovered → reconciling → succeeded，保持状态机语义完整。
		if err := TransitionDiscoveryJob(job, DiscoveryJobDiscovered, now); err == nil {
			if err := TransitionDiscoveryJob(job, DiscoveryJobReconciling, now); err == nil {
				_ = e.repo.UpdateDiscoveryJob(ctx, job)
			}
		}
	}
	if err := TransitionDiscoveryJob(job, finalStatus, now); err != nil {
		// 已是终态或非法迁移：记录但不让命令重试（避免重复执行）。
		e.logger.Warnw("discovery job final transition skipped", "job", jobID, "from", job.Status, "to", finalStatus, "error", err)
	}
	if finalStatus == DiscoveryJobFailed {
		// 全部 scope 失败时此前只留 status=failed，错误详情在 summary 里但
		// errorCode/errorMessage 为空，前端与告警都没有可展示的原因。
		job.ErrorCode = firstScopeCode
		if job.ErrorCode == "" {
			job.ErrorCode = "all_scopes_failed"
		}
		job.ErrorMessage = firstScopeReason
	}
	job.Summary = summary
	if err := e.repo.UpdateDiscoveryJob(ctx, job); err != nil {
		return fmt.Errorf("persist final state for job %d: %w", jobID, err)
	}
	if finalStatus != DiscoveryJobFailed {
		if err := e.repo.TouchDiscoverySourceSuccess(ctx, tenantID, source.ID, now); err != nil {
			e.logger.Warnw("touch discovery source success failed", "source", source.ID, "error", err)
		}
	}
	e.logger.Infow("discovery job finished", "job", jobID, "status", finalStatus, "summary", summary)
	return nil
}

// discoveryScope 一个 (serviceCode, region) 执行单元。
type discoveryScope struct {
	serviceCode string
	region      string
}

// discoveryScopeCounts 是 job 级计数，按 scope 累加。
type discoveryScopeCounts struct {
	created, updated, unchanged, discovered, missing int
	applyFailed, pending, pendingDuplicates          int
}

// discoveryScopeFailure 是一个失败 scope 的持久化摘要。此前 scope 错误只进
// Warn 日志，而生产 LOG_LEVEL=error 时日志根本不写，任务只剩 failedScopes 的
// 「服务/地域」，运维无法判断是超时、鉴权还是接口变更。
type discoveryScopeFailure struct {
	ServiceCode string `json:"serviceCode"`
	Region      string `json:"region"`
	ErrorCode   string `json:"errorCode"`
	Message     string `json:"message"`
}

// scopeRunError 给 scope 内错误挂稳定错误码，供 summary 与前端展示；原始错误
// 仍通过 Unwrap 保留，日志与 errors.Is 判断不受影响。
type scopeRunError struct {
	code string
	err  error
}

func (e *scopeRunError) Error() string { return e.err.Error() }
func (e *scopeRunError) Unwrap() error { return e.err }

func scopeFailure(code, format string, args ...interface{}) error {
	return &scopeRunError{code: code, err: fmt.Errorf(format, args...)}
}

func scopeErrorCode(err error) string {
	var sfe *scopeRunError
	if errors.As(err, &sfe) && sfe.code != "" {
		return sfe.code
	}
	return "scope_failed"
}

// truncateScopeMessage 只保留排障所需的头部，避免把整段供应商报文写进任务摘要。
func truncateScopeMessage(message string, limit int) string {
	message = strings.Join(strings.Fields(message), " ")
	if limit <= 0 || len([]rune(message)) <= limit {
		return message
	}
	return string([]rune(message)[:limit]) + "…"
}

// resolveScopes 计算 serviceCodes × regions 执行矩阵：
// region 取 source 声明 ∩ 账号白名单（白名单非空时），source 未声明则由
// adapter ListRegions 发现。矩阵为空时第二个返回值给出具体成因。
func (e *DiscoveryJobExecutor) resolveScopes(ctx context.Context, source *DiscoverySource, account *ent.CloudAccount) ([]discoveryScope, string, error) {
	whitelist := map[string]struct{}{}
	for _, r := range account.RegionWhitelist {
		whitelist[strings.ToLower(strings.TrimSpace(r))] = struct{}{}
	}
	var scopes []discoveryScope
	seenScopes := make(map[discoveryScope]bool)
	// 被账号白名单挡掉的地域单独记账：否则「地域写错」会伪装成「适配器缺失」。
	var excludedByWhitelist []string
	// 未声明 regions 且 provider 侧查不到地域的 serviceCode，同样单独记账。
	var regionsUnavailable []string
	hasServiceCode := false
	for _, code := range source.ServiceCodes {
		code = strings.ToLower(strings.TrimSpace(code))
		if code == "" {
			continue
		}
		hasServiceCode = true
		regions := source.Regions
		if len(regions) == 0 {
			adapter, ok := e.adapters.Get(cloud.NormalizeProvider(source.Provider), code)
			if !ok {
				scopes = append(scopes, discoveryScope{serviceCode: code, region: "(adapter-missing)"})
				continue
			}
			rs, err := adapter.ListRegions(ctx, account)
			if err != nil {
				return nil, "", fmt.Errorf("ListRegions(%s): %w", code, err)
			}
			regions = rs
			if len(regions) == 0 {
				regionsUnavailable = append(regionsUnavailable, code)
			}
		}
		for _, region := range regions {
			region = strings.ToLower(strings.TrimSpace(region))
			if region == "" {
				continue
			}
			if len(whitelist) > 0 {
				if _, ok := whitelist[region]; !ok {
					excludedByWhitelist = append(excludedByWhitelist, code+"/"+region)
					continue
				}
			}
			scope := discoveryScope{serviceCode: code, region: region}
			if !seenScopes[scope] {
				seenScopes[scope] = true
				scopes = append(scopes, scope)
			}
		}
	}
	if len(scopes) > 0 {
		return scopes, "", nil
	}
	switch {
	case !hasServiceCode:
		return nil, "发现源未配置 serviceCodes", nil
	case len(excludedByWhitelist) > 0:
		return nil, fmt.Sprintf("地域被云账号 regionWhitelist(%s) 排除: %s",
			strings.Join(account.RegionWhitelist, ","), strings.Join(excludedByWhitelist, ",")), nil
	case len(regionsUnavailable) > 0:
		return nil, fmt.Sprintf("未声明 regions 且 provider 未返回可用地域: %s",
			strings.Join(regionsUnavailable, ",")), nil
	default:
		return nil, "scope 解析为空（未得到有效 serviceCode × region 组合，检查 source.regions 是否为空值）", nil
	}
}

// runScope 执行一个 scope：拉取 → diff → 落库 → 缺失扫描。
func (e *DiscoveryJobExecutor) runScope(ctx context.Context, job *DiscoveryJob, source *DiscoverySource, account *ent.CloudAccount, sc discoveryScope, ciCounts *ciProjectionCounts, counts *discoveryScopeCounts) error {
	provider := cloud.NormalizeProvider(source.Provider)
	adapter, ok := e.adapters.Get(provider, sc.serviceCode)
	if !ok {
		return scopeFailure("adapter_missing", "no adapter for %s/%s", provider, sc.serviceCode)
	}
	svcDef, err := e.findCloudService(ctx, account.TenantID, provider, sc.serviceCode)
	if err != nil {
		return scopeFailure("cloud_service_unavailable", "load cloud service %s: %w", sc.serviceCode, err)
	}

	clients, err := adapter.InitClients(ctx, account, []string{sc.region})
	if err != nil {
		return scopeFailure("client_init_failed", "InitClients: %w", err)
	}
	client := clients[sc.region]
	if client == nil {
		return scopeFailure("client_missing", "adapter returned no client for region %s", sc.region)
	}

	// 覆盖水位线（蓝图 §3.2-17）：每个 scope 独立保存 coverage start/end、
	// 分页完成证明与 provider watermark。断点续扫沿用原窗口——失败 scope 的
	// 补采不得伪装成新时间快照，也不得触发全局退役。
	state := e.openScopeWindow(ctx, source, sc, job.Operation == DiscoveryJobOperationFull)

	seenIdentities := map[string]struct{}{}
	nextToken := state.ProviderWatermark
	paginationCompleted := false
	for pageIndex := 0; pageIndex < maxDiscoveryPages; pageIndex++ {
		page, err := adapter.DiscoverRegion(ctx, account, sc.region, client, nextToken)
		if err != nil {
			e.failScopeWindow(ctx, state, "discover_region_failed")
			return scopeFailure("discover_region_failed", "DiscoverRegion: %w", err)
		}
		for i := range page.Resources {
			res := &page.Resources[i]
			counts.discovered++
			idHash := resourceIdentityHash(account.TenantID, provider, account.AccountID, sc.region, sc.serviceCode, svcDef.ResourceTypeCode, res.ResourceID)
			// 先登记「本轮见过」再回写：回写失败（DB/CI 抖动）不能让已存在的资源
			// 被缺失扫描推进 missing_count，否则连续几轮写失败会把资源误标 stale。
			seenIdentities[idHash] = struct{}{}
			action, projection, derr := e.applyResource(ctx, job, source, account, svcDef, sc, res)
			if derr != nil {
				counts.applyFailed++
				e.logger.Warnw("apply discovered resource failed", "job", job.ID, "resource", res.ResourceID, "error", derr)
				continue
			}
			switch action {
			case "create":
				counts.created++
			case "update":
				counts.updated++
			case "pending":
				counts.pending++
			case "pending_duplicate":
				counts.pendingDuplicates++
			default:
				counts.unchanged++
			}
			ciCounts.add(projection)
		}
		if page.NextToken == "" {
			paginationCompleted = true
			break
		}
		// 适配器回显同一个 token 时不前进：静默继续会重复消费同一页资源，
		// 既放大调用也会把去重后的资源重复计数。
		if page.NextToken == nextToken {
			e.failScopeWindow(ctx, state, "discover_page_token_stalled")
			return scopeFailure("discover_page_token_stalled",
				"DiscoverRegion returned unchanged NextToken %q for %s/%s", nextToken, sc.serviceCode, sc.region)
		}
		nextToken = page.NextToken
		// 每页 checkpoint：中断后下一轮从水位线续扫，不再从零全量列举。
		state.ProviderWatermark = nextToken
		if err := e.saveScopeState(ctx, state); err != nil {
			e.logger.Warnw("discovery scope watermark checkpoint failed", "job", job.ID,
				"scope", sc.serviceCode+"/"+sc.region, "error", err)
		}
	}
	// 只有自然耗尽游标才会走到这里；翻页上限是异常，必须显式失败，
	// 否则下面的缺失扫描会把未扫到的存量资源误标 stale。
	if !paginationCompleted {
		e.failScopeWindow(ctx, state, "discover_page_limit_exceeded")
		return scopeFailure("discover_page_limit_exceeded",
			"DiscoverRegion exceeded %d pages for %s/%s", maxDiscoveryPages, sc.serviceCode, sc.region)
	}

	// 封窗：翻页自然耗尽 = 本窗口的完整覆盖证明。清水位线、落水位线时刻。
	e.sealScopeWindow(ctx, state)

	// 缺失扫描：本轮没见到的存量资源推进 missing_count，超阈值置 stale。
	// 判定是「水位线窗口」口径：窗口起点以来从未露面且本轮也没见到的资源才算
	// 缺失——同一窗口的断点补采不会把上一轮已见资源误判缺失（蓝图 §3.2-17：
	// 失败 scope 的补采不得触发退役）。
	existing, err := e.repo.ListCloudResourcesByAccountService(ctx, account.TenantID, account.ID, sc.serviceCode)
	if err != nil {
		return scopeFailure("missing_scan_failed", "list resources for missing scan: %w", err)
	}
	missingNow := 0
	for _, ex := range existing {
		// 其他来源或地域归属不明的记录不能从本轮缺席推断消失。
		if ex.SourceID != source.ID || !strings.EqualFold(strings.TrimSpace(ex.Region), sc.region) {
			continue
		}
		if _, seen := seenIdentities[ex.IdentityHash]; seen {
			continue
		}
		// 水位线窗口内已露面（含同一窗口前几次补采的更新）→ 不缺失。
		if state.CoverageStart != nil && ex.LastSeenAt != nil && !ex.LastSeenAt.Before(*state.CoverageStart) {
			continue
		}
		ex.MissingCount++
		turnedStale := false
		if ex.LifecycleState != "stale" && source.StaleThreshold > 0 && ex.MissingCount >= source.StaleThreshold {
			ex.LifecycleState = "stale"
			turnedStale = true
		}
		if err := e.repo.UpdateDiscoveredCloudResource(ctx, ex); err != nil {
			return scopeFailure("missing_update_failed", "missing scan update failed for resource %d: %w", ex.ID, err)
		}
		missingNow++
		if turnedStale {
			ciCounts.addStale(e.ciProjector.MarkStale(ctx, ex))
		}
	}
	counts.missing += missingNow
	return nil
}

// applyResource 对单个发现资源做 diff + 落库 + CI 回写，返回 action（create/update/unchanged）
// 与本次回写结果（未触发回写时为零值 outcome）。
// openScopeWindow 打开或续扫本 scope 的覆盖窗口（水位线状态）。
//
//   - forceNew（full_discovery）：重置水位线，强制从零开新窗。
//   - 有未完成窗口且水位线非空：沿用原 coverage_start 续扫——补采不得伪装成
//     新时间快照（蓝图 §3.2-17）。
//   - 其余：开新窗。
//
// 状态仓储未装配或读写失败时降级为「本轮内存窗口」：窗口过滤仍生效，只是
// 断点续扫能力丢失，语义与旧实现一致。
func (e *DiscoveryJobExecutor) openScopeWindow(ctx context.Context, source *DiscoverySource, sc discoveryScope, forceNew bool) *DiscoveryScopeState {
	st := &DiscoveryScopeState{
		TenantID:    source.TenantID,
		SourceID:    source.ID,
		ServiceCode: sc.serviceCode,
		Region:      sc.region,
	}
	if e.scopeStates != nil {
		if loaded, err := e.scopeStates.Load(ctx, source.TenantID, source.ID, sc.serviceCode, sc.region); err != nil {
			e.logger.Warnw("discovery scope state load failed, fallback to fresh window",
				"scope", sc.serviceCode+"/"+sc.region, "error", err)
		} else if loaded != nil {
			st = loaded
		}
	}
	resuming := !forceNew && st.ProviderWatermark != "" && st.CoverageStart != nil && !st.PaginationCompleted
	if resuming {
		e.logger.Infow("discovery scope resumes from watermark", "scope", sc.serviceCode+"/"+sc.region,
			"watermark", st.ProviderWatermark, "coverage_start", st.CoverageStart)
	} else {
		now := time.Now()
		st.ProviderWatermark = ""
		st.CoverageStart = &now
		st.PaginationCompleted = false
	}
	if err := e.saveScopeState(ctx, st); err != nil {
		e.logger.Warnw("discovery scope window persist failed", "scope", sc.serviceCode+"/"+sc.region, "error", err)
	}
	return st
}

// failScopeWindow 记一次窗口内失败。连续失败达上限时重置水位线：provider 游标
// 可能已失效，续扫同一死路径会永远失败，从零开窗才能自愈。
func (e *DiscoveryJobExecutor) failScopeWindow(ctx context.Context, st *DiscoveryScopeState, code string) {
	if st == nil {
		return
	}
	st.ConsecutiveFailures++
	st.LastErrorCode = code
	if st.ConsecutiveFailures >= maxScopeWatermarkFailures {
		e.logger.Warnw("discovery scope watermark reset after consecutive failures",
			"scope", st.ServiceCode+"/"+st.Region, "failures", st.ConsecutiveFailures, "last_error", code)
		st.ProviderWatermark = ""
		st.CoverageStart = nil
		st.PaginationCompleted = false
		st.ConsecutiveFailures = 0
	}
	if err := e.saveScopeState(ctx, st); err != nil {
		e.logger.Warnw("discovery scope failure state persist failed",
			"scope", st.ServiceCode+"/"+st.Region, "error", err)
	}
}

// sealScopeWindow 封窗：翻页自然耗尽是本窗口的完整覆盖证明。
func (e *DiscoveryJobExecutor) sealScopeWindow(ctx context.Context, st *DiscoveryScopeState) {
	now := time.Now()
	st.ProviderWatermark = ""
	st.PaginationCompleted = true
	st.LastFullCompletedAt = &now
	st.ConsecutiveFailures = 0
	st.LastErrorCode = ""
	if err := e.saveScopeState(ctx, st); err != nil {
		e.logger.Warnw("discovery scope seal persist failed",
			"scope", st.ServiceCode+"/"+st.Region, "error", err)
	}
}

func (e *DiscoveryJobExecutor) saveScopeState(ctx context.Context, st *DiscoveryScopeState) error {
	if e.scopeStates == nil {
		return nil
	}
	return e.scopeStates.Save(ctx, st)
}

func (e *DiscoveryJobExecutor) applyResource(ctx context.Context, job *DiscoveryJob, source *DiscoverySource, account *ent.CloudAccount, svcDef *CloudService, sc discoveryScope, res *cloud.DiscoveredResource) (string, CIProjectionOutcome, error) {
	provider := cloud.NormalizeProvider(source.Provider)
	identityHash := resourceIdentityHash(account.TenantID, provider, account.AccountID, sc.region, sc.serviceCode, svcDef.ResourceTypeCode, res.ResourceID)
	fingerprint := resourceFingerprint(res)
	now := time.Now()

	existing, err := e.repo.GetCloudResourceByIdentity(ctx, account.TenantID, identityHash)
	if err != nil && !ent.IsNotFound(err) {
		return "", CIProjectionOutcome{}, fmt.Errorf("load resource by identity: %w", err)
	}

	if existing == nil {
		cr := &CloudResource{
			CloudAccountID:     account.ID,
			ServiceID:          svcDef.ID,
			ResourceID:         res.ResourceID,
			IdentityVersion:    1,
			Provider:           provider,
			Partition:          "public",
			CanonicalAccountID: strings.TrimSpace(account.AccountID),
			ResourceScope:      resourceScope(res.Zone, res.Region),
			ServiceCode:        sc.serviceCode,
			ResourceType:       strings.ToLower(strings.TrimSpace(svcDef.ResourceTypeCode)),
			IdentityHash:       identityHash,
			SourceID:           source.ID,
			SourceFingerprint:  fingerprint,
			MissingCount:       0,
			ResourceName:       res.ResourceName,
			Region:             strings.ToLower(sc.region),
			Zone:               strings.ToLower(strings.TrimSpace(res.Zone)),
			Status:             cloud.NormalizeStatus(res.Status),
			Tags:               res.Tags,
			Metadata:           res.Extra,
			FirstSeenAt:        &now,
			LastSeenAt:         &now,
			LifecycleState:     "active",
			TenantID:           account.TenantID,
		}
		saved, err := e.repo.CreateCloudResource(ctx, cr)
		if err != nil {
			return "", CIProjectionOutcome{}, fmt.Errorf("create cloud resource: %w", err)
		}
		projection := e.ciProjector.Project(ctx, saved)
		createResult := &DiscoveryResult{
			JobID:            job.ID,
			CIID:             projection.CIID,
			Action:           "create",
			ResourceType:     cr.ResourceType,
			ResourceID:       cr.ResourceID,
			ResourceIdentity: identityHash,
			IdentityVersion:  1,
			ResourceSnapshot: resourceSnapshot(res),
			AfterHash:        fingerprint,
			Diff:             map[string]interface{}{"op": "create", "resource": resourceSnapshot(res)},
			Status:           "applied",
			TenantID:         account.TenantID,
		}
		recordProjectionError(createResult, projection)
		if _, err := e.repo.CreateDiscoveryResult(ctx, createResult); err != nil {
			return "", projection, fmt.Errorf("create discovery result: %w", err)
		}
		return "create", projection, nil
	}

	// 已存在：指纹一致 → unchanged（仍要清零缺失计数 + 刷新 last_seen）。
	if existing.SourceFingerprint == fingerprint {
		wasStale := existing.LifecycleState == "stale"
		existing.MissingCount = 0
		existing.SourceID = source.ID
		if wasStale {
			// 资源回来了就要从 stale 回到 active，否则下一轮内容没变化时
			// 它会永远停在「缺失」，配置项也跟着被误标。
			existing.LifecycleState = "active"
		}
		if err := e.repo.UpdateDiscoveredCloudResource(ctx, existing); err != nil {
			return "", CIProjectionOutcome{}, fmt.Errorf("touch unchanged resource: %w", err)
		}
		if !wasStale {
			// 指纹未变但还没建上账的资源必须重试回写：create 失败时 CloudResource
			// 已落库、指纹已前进，若短路不再回写，这台资源就成为永久孤儿——不进
			// 待补全队列（必填项齐全），重跑发现也不再试，只剩任务汇总的聚合计数。
			// 覆盖投影瞬时失败、租户后补 CI 类型、人工删账三类可自愈场景。
			// 已链接的账平时不动：每轮无谓刷新会放大写入与历史噪声。但上一轮
			// update 回写失败留痕的除外——指纹已前进、失败行还是该指纹下最新
			// 一条 update 行，不重试云上新属性就永远回不去（V18 P1-C）。重试
			// 成功补一条恢复行收口，失败留痕不再是最新的行，后续轮次自然停止。
			if p := e.ciProjector; p != nil && p.repo != nil {
				if _, mapped := CITypeForCloudResource(existing.ServiceCode, existing.ResourceType); mapped {
					if p.findLinkedCI(ctx, existing) == nil {
						return "unchanged", p.Project(ctx, existing), nil
					}
					failed, err := e.repo.FindLatestUpdateResult(ctx, existing.TenantID, existing.IdentityHash, fingerprint)
					if err != nil && !ent.IsNotFound(err) {
						return "", CIProjectionOutcome{}, fmt.Errorf("load latest update result: %w", err)
					}
					if failed != nil && failed.ErrorCode == "ci_projection_failed" {
						outcome := p.Project(ctx, existing)
						if outcome.Status == CIProjectionUpdated && outcome.CIID > 0 {
							if err := e.createProjectionRecoveryResult(ctx, job, existing, res, fingerprint, outcome); err != nil {
								return "", outcome, err
							}
						}
						return "unchanged", outcome, nil
					}
				}
			}
			return "unchanged", CIProjectionOutcome{}, nil
		}
		return "unchanged", e.ciProjector.Project(ctx, existing), nil
	}

	// 有变化：按 reconcile_policy 决定是否自动应用。
	diff := map[string]interface{}{}
	if existing.ResourceName != res.ResourceName {
		diff["resourceName"] = map[string]interface{}{"before": existing.ResourceName, "after": res.ResourceName}
	}
	if existing.Status != cloud.NormalizeStatus(res.Status) {
		diff["status"] = map[string]interface{}{"before": existing.Status, "after": cloud.NormalizeStatus(res.Status)}
	}
	if existing.Region != strings.ToLower(sc.region) {
		diff["region"] = map[string]interface{}{"before": existing.Region, "after": strings.ToLower(sc.region)}
	}

	manual := source.ReconcilePolicy == string(cloud.ReconcileManual)
	resultStatus := DiscoveryResultApplied
	action := "update"
	var projection CIProjectionOutcome
	if manual {
		// manual 下资源指纹要等人工应用才前进，下一轮发现会算出完全相同的
		// 一条 update。只抑制指纹相同的重复行；云上内容再变仍会产生新差异。
		pending, err := e.repo.FindPendingDiscoveryResult(ctx, account.TenantID, identityHash, fingerprint)
		if err != nil && !ent.IsNotFound(err) {
			return "", CIProjectionOutcome{}, fmt.Errorf("load pending discovery result: %w", err)
		}
		if pending != nil {
			return "pending_duplicate", CIProjectionOutcome{}, nil
		}
		resultStatus = DiscoveryResultPending
		action = "pending"
	} else {
		existing.ResourceName = res.ResourceName
		existing.Status = cloud.NormalizeStatus(res.Status)
		existing.Region = strings.ToLower(sc.region)
		existing.Zone = strings.ToLower(strings.TrimSpace(res.Zone))
		existing.Tags = res.Tags
		existing.Metadata = res.Extra
		existing.SourceID = source.ID
		existing.SourceFingerprint = fingerprint
		existing.MissingCount = 0
		existing.LifecycleState = "active"
		if err := e.repo.UpdateDiscoveredCloudResource(ctx, existing); err != nil {
			return "", CIProjectionOutcome{}, fmt.Errorf("apply resource update: %w", err)
		}
		projection = e.ciProjector.Project(ctx, existing)
	}
	updateResult := &DiscoveryResult{
		JobID:            job.ID,
		CIID:             projection.CIID,
		Action:           "update",
		ResourceType:     existing.ResourceType,
		ResourceID:       existing.ResourceID,
		ResourceIdentity: identityHash,
		IdentityVersion:  existing.IdentityVersion,
		ResourceSnapshot: resourceSnapshot(res),
		BeforeHash:       existing.SourceFingerprint,
		AfterHash:        fingerprint,
		Diff:             diff,
		Status:           resultStatus,
		TenantID:         account.TenantID,
	}
	recordProjectionError(updateResult, projection)
	if _, err := e.repo.CreateDiscoveryResult(ctx, updateResult); err != nil {
		return "", projection, fmt.Errorf("create update result: %w", err)
	}
	return action, projection, nil
}

// createProjectionRecoveryResult 给「失败留痕驱动的自愈重试成功」补一条恢复行：
// action=update、status=applied、无错误码，成为该指纹下最新一条 update 行后收口
// 失败留痕，后续轮次不再重试；失败行本身保留，运营仍能看到事故痕迹。云上内容
// 未变（before/after 同指纹），diff 只标记这是一次回写恢复而非新差异。
func (e *DiscoveryJobExecutor) createProjectionRecoveryResult(ctx context.Context, job *DiscoveryJob, existing *CloudResource, res *cloud.DiscoveredResource, fingerprint string, outcome CIProjectionOutcome) error {
	recovery := &DiscoveryResult{
		JobID:            job.ID,
		CIID:             outcome.CIID,
		Action:           "update",
		ResourceType:     existing.ResourceType,
		ResourceID:       existing.ResourceID,
		ResourceIdentity: existing.IdentityHash,
		IdentityVersion:  existing.IdentityVersion,
		ResourceSnapshot: resourceSnapshot(res),
		BeforeHash:       fingerprint,
		AfterHash:        fingerprint,
		Diff:             map[string]interface{}{"op": "ci_projection_recovered"},
		Status:           DiscoveryResultApplied,
		TenantID:         existing.TenantID,
	}
	if _, err := e.repo.CreateDiscoveryResult(ctx, recovery); err != nil {
		return fmt.Errorf("create projection recovery result: %w", err)
	}
	return nil
}

func (e *DiscoveryJobExecutor) findCloudService(ctx context.Context, tenantID int, provider, serviceCode string) (*CloudService, error) {
	list, err := e.repo.ListCloudServices(ctx, tenantID, provider)
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		if strings.EqualFold(s.ServiceCode, serviceCode) {
			return s, nil
		}
	}
	return nil, &ent.NotFoundError{}
}

// failJob 把 job 推到 failed 终态并写错误信息；返回 nil 让命令不再重试
// （业务性失败重试无意义，死信/人工重试面已有专门通道）。
func (e *DiscoveryJobExecutor) failJob(ctx context.Context, job *DiscoveryJob, code, message string) error {
	now := time.Now()
	if job.Status == DiscoveryJobQueued {
		_, _ = ClaimDiscoveryJob(job, e.workerID, now, e.leaseTTL)
	}
	if err := TransitionDiscoveryJob(job, DiscoveryJobFailed, now); err != nil {
		if !isTerminalDiscoveryJobStatus(job.Status) {
			return fmt.Errorf("transition job %d to failed: %w", job.ID, err)
		}
	}
	job.ErrorCode = code
	job.ErrorMessage = message
	job.Summary = map[string]interface{}{"errorCode": code}
	if err := e.repo.UpdateDiscoveryJob(ctx, job); err != nil {
		return fmt.Errorf("persist failure for job %d: %w", job.ID, err)
	}
	e.logger.Warnw("discovery job failed", "job", job.ID, "code", code, "message", message)
	return nil
}

// resourceIdentityHash 与 prepareCloudResourceIdentity 的身份算法逐字节一致
// （v1|tenant|provider|partition|account|scope|region|service|type|resourceID → sha256 hex）。
// 两处共用一条算法：改动必须同步并递增 identity_version。
func resourceIdentityHash(tenantID int, provider, canonicalAccount, region, serviceCode, resourceType, resourceID string) string {
	region = strings.ToLower(strings.TrimSpace(region))
	identity := strings.Join([]string{
		"v1", fmt.Sprint(tenantID), provider, "public",
		strings.TrimSpace(canonicalAccount), resourceScope("", region), region,
		serviceCode, strings.ToLower(strings.TrimSpace(resourceType)), strings.TrimSpace(resourceID),
	}, "|")
	hash := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(hash[:])
}

func resourceScope(zone, region string) string {
	if strings.TrimSpace(zone) != "" {
		return "zonal"
	}
	if strings.TrimSpace(region) != "" {
		return "regional"
	}
	return "global"
}

// resourceFingerprint 发现快照的内容指纹：身份之外的属性变化都要被 diff 捕捉。
func resourceFingerprint(res *cloud.DiscoveredResource) string {
	payload, _ := json.Marshal(map[string]interface{}{
		"name":   res.ResourceName,
		"status": res.Status,
		"zone":   res.Zone,
		"tags":   res.Tags,
		"extra":  res.Extra,
	})
	hash := sha256.Sum256(payload)
	return hex.EncodeToString(hash[:])
}

func resourceSnapshot(res *cloud.DiscoveredResource) map[string]interface{} {
	snap := map[string]interface{}{
		"resourceId":   res.ResourceID,
		"resourceName": res.ResourceName,
		"region":       res.Region,
		"status":       res.Status,
	}
	if res.Zone != "" {
		snap["zone"] = res.Zone
	}
	if len(res.Tags) > 0 {
		snap["tags"] = res.Tags
	}
	if len(res.Extra) > 0 {
		snap["extra"] = res.Extra
	}
	return snap
}

// entCloudAccountFromDomain 把域 CloudAccount 映射为 ent 实体（适配器接口吃 ent 类型）。
func entCloudAccountFromDomain(ca *CloudAccount) *ent.CloudAccount {
	return &ent.CloudAccount{
		ID:              ca.ID,
		Provider:        ca.Provider,
		AccountID:       ca.AccountID,
		AccountName:     ca.AccountName,
		CredentialRef:   ca.CredentialRef,
		RegionWhitelist: ca.RegionWhitelist,
		IsActive:        ca.IsActive,
		TenantID:        ca.TenantID,
	}
}

func hostnameShort() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return h
}
