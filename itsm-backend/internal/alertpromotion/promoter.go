// Package alertpromotion 把已标准化的外部告警提升为「事件 + 跟进工单」闭环。
//
// 它只依赖各领域的最小接口，不新增实体、路由或微服务；去重复用
// connector.InboundDedup 的持久化 (tenant, connector, event_id) 约束。
package alertpromotion

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"

	"itsm-backend/common"
	"itsm-backend/connector/alert"
	"itsm-backend/dto"
	repositoryTicket "itsm-backend/repository/ticket"
)

// ErrReporterUnconfigured 表示没有配置自动建单账号。该状态下不认领任何告警，
// 避免用「0 条单据」冒充成功。
var ErrReporterUnconfigured = errors.New("alert promotion: automation reporter is not configured")

const (
	dedupConnectorPrefix = "alert"
	promotionSource      = "alert-ingest"
	maxTitleRunes        = 200
	maxDescriptionRunes  = 4000
)

// IncidentCreator 由 incident 域的生产服务实现。
type IncidentCreator interface {
	CreateAutomatedIncident(ctx context.Context, req *dto.CreateIncidentRequest, tenantID, reporterID int) (*dto.IncidentResponse, error)
}

// IncidentMetadataUpdater 回写事件 metadata 中的工单 ID，形成双向关联。
type IncidentMetadataUpdater interface {
	UpdateIncident(ctx context.Context, id int, req *dto.UpdateIncidentRequest, tenantID int) (*dto.IncidentResponse, error)
}

// incidentMetadataReader 是可选的窄读面：写回遇到版本冲突时，用它取最新
// metadata + version 重试。生产 IncidentService 同时实现这两个接口；单测
// 夹具只实现写接口时，冲突不再重试而是如实上抛，不会静默丢关联。
type incidentMetadataReader interface {
	GetIncidentMetadata(ctx context.Context, id, tenantID int) (map[string]interface{}, int, error)
}

// TicketCreator 由 ticket 域的生产服务实现（含 SLA、通知、outbox 副作用）。
type TicketCreator interface {
	CreateTicket(ctx context.Context, req *dto.CreateTicketRequest, tenantID int) (*repositoryTicket.Ticket, error)
}

// TicketCIAssociator 把告警命中的配置项挂到跟进工单上。
type TicketCIAssociator interface {
	SetConfigurationItems(ctx context.Context, ticketID int, ciIDs []int, tenantID int) error
}

// InboundDeduper 是 connector.InboundDedup 的最小接口。
type InboundDeduper interface {
	HandleBeforeProcess(ctx context.Context, tenantID int, connectorName, eventID string, payload []byte) (bool, error)
	MarkProcessed(ctx context.Context, tenantID int, connectorName, eventID, status string) error
	Forget(ctx context.Context, tenantID int, connectorName, eventID string) error
}

// CILookup 从告警标签解析同租户配置项 ID。查不到不阻断建单。
type CILookup interface {
	FindCIIDs(ctx context.Context, tenantID int, labels map[string]string) ([]int, error)
}

// Promoter 编排告警 → 事件 → 工单。
type Promoter struct {
	incidents   IncidentCreator
	incidentUpd IncidentMetadataUpdater
	tickets     TicketCreator
	ticketCIs   TicketCIAssociator
	dedup       InboundDeduper
	ci          CILookup
	reporterID  int
	logger      *zap.SugaredLogger
	now         func() time.Time
}

func New(incidents IncidentCreator, incidentUpd IncidentMetadataUpdater, tickets TicketCreator, ticketCIs TicketCIAssociator, dedup InboundDeduper, ci CILookup, reporterID int, logger *zap.SugaredLogger) *Promoter {
	if logger == nil {
		logger = zap.NewNop().Sugar()
	}
	return &Promoter{
		incidents:   incidents,
		incidentUpd: incidentUpd,
		tickets:     tickets,
		ticketCIs:   ticketCIs,
		dedup:       dedup,
		ci:          ci,
		reporterID:  reporterID,
		logger:      logger,
		now:         time.Now,
	}
}

// Promote 对同一 (租户, 告警源, 外部告警 ID) 在同一去重窗口内只生效一次。
// 建单前失败释放去重登记让上游重投接管；业务单据已落地后的失败必须保留登记，
// 避免重投重复建出第二套事件与工单（QA-0315）。
func (p *Promoter) Promote(ctx context.Context, tenantID int, a *alert.StandardAlert, rawPayload []byte) (alert.PromotionResult, error) {
	var result alert.PromotionResult
	if p == nil || a == nil || tenantID <= 0 {
		return result, errors.New("alert promotion: missing tenant or alert")
	}
	if p.dedup == nil || p.incidents == nil || p.tickets == nil {
		return result, errors.New("alert promotion: dependencies are not configured")
	}
	if p.reporterID <= 0 {
		return result, ErrReporterUnconfigured
	}
	eventID := strings.TrimSpace(a.AlertID)
	if eventID == "" {
		return result, errors.New("alert promotion: alert id is required")
	}
	connectorName := dedupConnectorPrefix + ":" + strings.TrimSpace(a.Source)

	duplicate, err := p.dedup.HandleBeforeProcess(ctx, tenantID, connectorName, eventID, rawPayload)
	if err != nil {
		return result, fmt.Errorf("register alert dedup: %w", err)
	}
	if duplicate {
		result.Duplicate = true
		return result, nil
	}

	completed := false
	// businessRecordsCreated 标记「事件 + 跟进工单」是否都已落库。一旦为 true，
	// 收尾阶段的记账失败（MarkProcessed）就不得再释放去重登记：否则上游重投会
	// 重新走完整条提升链，重复建出第二套事件与工单（QA-0315）。
	// 与之相对，建单本身失败时业务记录尚未完整落地，仍释放登记让重投接管。
	businessRecordsCreated := false
	defer func() {
		if !completed && !businessRecordsCreated {
			if forgetErr := p.dedup.Forget(ctx, tenantID, connectorName, eventID); forgetErr != nil {
				p.logger.Warnw("release alert dedup failed", "tenant_id", tenantID, "alert_id", eventID, "error", forgetErr)
			}
		}
	}()

	ciIDs := p.relatedCIIDs(ctx, tenantID, a)

	incidentResp, err := p.incidents.CreateAutomatedIncident(ctx, buildIncidentRequest(a, ciIDs), tenantID, p.reporterID)
	if err != nil {
		return result, fmt.Errorf("create incident from alert: %w", err)
	}
	if incidentResp == nil || incidentResp.ID <= 0 {
		return result, errors.New("incident service returned an empty response")
	}
	result.IncidentID = incidentResp.ID

	ticketResp, err := p.tickets.CreateTicket(ctx, buildTicketRequest(a, incidentResp, p.reporterID), tenantID)
	if err != nil {
		return result, fmt.Errorf("create follow-up ticket from alert: %w", err)
	}
	if ticketResp == nil || ticketResp.ID <= 0 {
		return result, errors.New("ticket service returned an empty response")
	}
	result.TicketID = ticketResp.ID
	businessRecordsCreated = true

	if len(ciIDs) > 0 && p.ticketCIs != nil {
		if err := p.ticketCIs.SetConfigurationItems(ctx, ticketResp.ID, ciIDs, tenantID); err != nil {
			// CI 关联失败不回滚单据：告警本身的价值高于关联完整性，
			// 但必须留下可检索的告警日志，不能静默吞掉。
			p.logger.Warnw("associate alert CIs to ticket failed", "tenant_id", tenantID, "ticket_id", ticketResp.ID, "error", err)
		}
	}
	if err := p.linkIncidentToTicket(ctx, tenantID, incidentResp, ticketResp.ID); err != nil {
		// 关联写失败不能伪装成成功：事件缺少 ticketId 时 ConfirmRecovery 会以 422
		// 永久拒绝业务恢复确认。单据已落地故保留去重（重投判重复，不重复建单）。
		return result, err
	}

	if err := p.dedup.MarkProcessed(ctx, tenantID, connectorName, eventID, "ok"); err != nil {
		return result, fmt.Errorf("mark alert dedup processed: %w", err)
	}
	completed = true
	result.Applied = true
	return result, nil
}

// relatedCIIDs 尽力解析 CI；查询失败或标签不足都只记录告警，不阻断建单。
func (p *Promoter) relatedCIIDs(ctx context.Context, tenantID int, a *alert.StandardAlert) []int {
	if p.ci == nil {
		return nil
	}
	ids, err := p.ci.FindCIIDs(ctx, tenantID, a.Labels)
	if err != nil {
		p.logger.Warnw("lookup CIs for alert failed", "tenant_id", tenantID, "alert_id", a.AlertID, "error", err)
		return nil
	}
	return ids
}

const maxIncidentTicketLinkAttempts = 3

// linkIncidentToTicket 把工单 ID 写回事件 metadata（乐观锁版本来自建单响应）。
// 事件创建后规则/工作流可能同步推进版本，旧快照 CAS 必然冲突；此时取最新
// metadata + version 重试，避免用过期快照覆盖并发写入的字段。重试耗尽或非
// 冲突类错误一律上抛——ConfirmRecovery 依赖 ticketId，静默丢关联会让事件
// 永久无法确认业务恢复（QA-0321）。
func (p *Promoter) linkIncidentToTicket(ctx context.Context, tenantID int, incidentResp *dto.IncidentResponse, ticketID int) error {
	if p.incidentUpd == nil {
		return nil
	}
	reader, _ := p.incidentUpd.(incidentMetadataReader)
	metadata := cloneMetadata(incidentResp.Metadata)
	version := incidentResp.Version
	var lastErr error
	for attempt := 0; attempt < maxIncidentTicketLinkAttempts; attempt++ {
		next := cloneMetadata(metadata)
		next["ticketId"] = ticketID
		_, err := p.incidentUpd.UpdateIncident(ctx, incidentResp.ID, &dto.UpdateIncidentRequest{
			Metadata: next,
			Version:  version,
		}, tenantID)
		if err == nil {
			return nil
		}
		lastErr = err
		var conflict *common.VersionConflictError
		if !errors.As(err, &conflict) || reader == nil {
			break
		}
		fresh, freshVersion, readErr := reader.GetIncidentMetadata(ctx, incidentResp.ID, tenantID)
		if readErr != nil {
			return fmt.Errorf("reload incident %d metadata for ticket back-link: %w", incidentResp.ID, readErr)
		}
		metadata, version = fresh, freshVersion
	}
	p.logger.Warnw("link incident to ticket failed", "tenant_id", tenantID,
		"incident_id", incidentResp.ID, "ticket_id", ticketID, "error", lastErr)
	return fmt.Errorf("link incident %d to ticket %d: %w", incidentResp.ID, ticketID, lastErr)
}

func cloneMetadata(metadata map[string]interface{}) map[string]interface{} {
	cloned := make(map[string]interface{}, len(metadata)+1)
	for key, value := range metadata {
		cloned[key] = value
	}
	return cloned
}

func buildIncidentRequest(a *alert.StandardAlert, ciIDs []int) *dto.CreateIncidentRequest {
	title := strings.TrimSpace(fmt.Sprintf("[%s] %s", a.Severity, a.Name))
	description := strings.TrimSpace(a.Description)
	contextLines := make([]string, 0, 3)
	if a.Service != "" {
		contextLines = append(contextLines, "服务: "+a.Service)
	}
	if a.Source != "" {
		contextLines = append(contextLines, "告警源: "+a.Source)
	}
	if fired := a.FiredAt; !fired.IsZero() {
		contextLines = append(contextLines, "触发时间: "+fired.UTC().Format(time.RFC3339))
	}
	if len(contextLines) > 0 {
		description = strings.TrimSpace(description + "\n\n" + strings.Join(contextLines, "\n"))
	}
	metadata := map[string]interface{}{
		"alertId":       a.AlertID,
		"alertSource":   a.Source,
		"alertSeverity": string(a.Severity),
		"promotion":     promotionSource,
	}
	firedAt := a.FiredAt
	return &dto.CreateIncidentRequest{
		Title:                truncateRunes(title, maxTitleRunes),
		Description:          truncateRunes(description, maxDescriptionRunes),
		Type:                 "incident",
		Priority:             priorityFromSeverity(a.Severity),
		Impact:               priorityFromSeverity(a.Severity),
		Urgency:              priorityFromSeverity(a.Severity),
		Category:             "monitoring",
		ConfigurationItemIDs: ciIDs,
		Source:               "monitoring",
		Metadata:             metadata,
		DetectedAt:           &firedAt,
	}
}

func buildTicketRequest(a *alert.StandardAlert, incidentResp *dto.IncidentResponse, reporterID int) *dto.CreateTicketRequest {
	title := strings.TrimSpace(fmt.Sprintf("[跟进] [%s] %s", a.Severity, a.Name))
	description := strings.TrimSpace(fmt.Sprintf(
		"由告警自动创建的跟进工单。\n\n事件 ID：%d\n事件编号：%s\n告警 ID：%s\n告警源：%s\n\n%s",
		incidentResp.ID, incidentResp.IncidentNumber, a.AlertID, a.Source, a.Description,
	))
	return &dto.CreateTicketRequest{
		Title:       truncateRunes(title, maxTitleRunes),
		Description: truncateRunes(description, maxDescriptionRunes),
		Type:        "incident",
		Priority:    priorityFromSeverity(a.Severity),
		RequesterID: reporterID,
		FormFields: map[string]interface{}{
			"alert_id":        a.AlertID,
			"alert_source":    a.Source,
			"incident_id":     incidentResp.ID,
			"incident_number": incidentResp.IncidentNumber,
			"promotion":       promotionSource,
		},
	}
}

func priorityFromSeverity(severity alert.Severity) string {
	switch strings.ToUpper(strings.TrimSpace(string(severity))) {
	case string(alert.SeverityP1):
		return "critical"
	case string(alert.SeverityP2):
		return "high"
	case string(alert.SeverityP3):
		return "medium"
	default:
		return "low"
	}
}

func truncateRunes(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max])
}
