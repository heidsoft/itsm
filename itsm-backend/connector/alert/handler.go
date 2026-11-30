package alert

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"itsm-backend/common"
	"itsm-backend/connector"
	"itsm-backend/ent"

	"github.com/gin-gonic/gin"
)

const defaultMaxPayloadBytes int64 = 1 << 20

// Handler exposes authenticated, tenant-scoped alert ingestion.
type Handler struct {
	registry         *Registry
	connectorManager *connector.Manager
	repository       alertRepository
	envIsDevelopment bool
	promoter         Promoter
}

// SetPromoter 注入「告警 → 事件 + 工单」提升器。未注入时告警只落库，
// 保持原有行为（兼容未装配业务域的测试与轻量部署）。
func (h *Handler) SetPromoter(promoter Promoter) {
	if h != nil {
		h.promoter = promoter
	}
}

// NewHandler creates an alert ingestion handler.
func NewHandler(registry *Registry, connectorManager *connector.Manager, client *ent.Client, envIsDevelopment bool) *Handler {
	if registry == nil {
		registry = Default()
	}
	return &Handler{registry: registry, connectorManager: connectorManager, repository: newEntAlertRepository(client), envIsDevelopment: envIsDevelopment}
}

// Ingest receives a monitoring webhook and normalizes it into StandardAlert.
func (h *Handler) Ingest(c *gin.Context) {
	if h == nil || h.registry == nil || h.connectorManager == nil || h.repository == nil {
		common.Fail(c, common.InternalErrorCode, "告警接入服务未就绪")
		return
	}
	mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || mediaType != "application/json" {
		common.Fail(c, common.ParamErrorCode, "Content-Type 必须为 application/json")
		return
	}

	tenantID, ok := tenantIDFromContext(c)
	if !ok {
		common.Fail(c, common.AuthFailedCode, "租户信息缺失或格式错误")
		return
	}

	factory, ok := h.registry.Get(strings.TrimSpace(c.Param("source")))
	if !ok {
		common.Fail(c, common.ParamErrorCode, "未知或未启用的告警源")
		return
	}
	source := factory()
	if source == nil {
		common.Fail(c, common.InternalErrorCode, "告警源初始化失败")
		return
	}
	defer source.Close()

	maxBytes, signatureHeader, signatureSecret := sourceWebhookConfig(source)
	limited := http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
	body, err := io.ReadAll(limited)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			common.Fail(c, common.ParamErrorCode, "告警 payload 超过大小限制")
			return
		}
		common.Fail(c, common.InternalErrorCode, "读取告警 payload 失败")
		return
	}

	providedSignature := c.GetHeader(signatureHeader)
	if err := VerifyWebhookSignature(body, signatureHeader, signatureSecret, providedSignature, h.envIsDevelopment); err != nil {
		common.Fail(c, common.AuthFailedCode, "Webhook 签名验证失败")
		return
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var payload map[string]interface{}
	if err := decoder.Decode(&payload); err != nil || payload == nil {
		common.Fail(c, common.ValidationError, "Webhook payload 必须是有效的 JSON 对象")
		return
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		common.Fail(c, common.ValidationError, "Webhook payload 只能包含一个 JSON 对象")
		return
	}
	if !source.ValidatePayload(payload) {
		common.Fail(c, common.ValidationError, "Webhook payload 校验失败")
		return
	}

	normalized, err := source.Normalize(c.Request.Context(), tenantID, payload)
	if err != nil {
		common.FailWithData(c, common.UnprocessableEntityCode, "告警标准化失败", gin.H{"detail": err.Error()})
		return
	}
	if normalized == nil {
		common.Fail(c, common.InternalErrorCode, "告警源返回了空结果")
		return
	}
	if _, _, err := h.repository.Store(c.Request.Context(), tenantID, normalized); err != nil {
		common.Fail(c, common.InternalErrorCode, "保存告警失败")
		return
	}

	promotion := PromotionResult{}
	if h.promoter != nil {
		promotion, err = h.promoter.Promote(c.Request.Context(), tenantID, normalized, body)
		if err != nil {
			// 告警已落库但提升失败：如实返回 422，让上游重投而不是把
			// 「只落库没建单」伪装成完整成功。提升器内部会释放去重登记，
			// 重投可重新接管。
			common.FailWithData(c, common.UnprocessableEntityCode, "告警转事件工单失败", gin.H{"detail": err.Error()})
			return
		}
	}

	response := gin.H{
		"alert_id": normalized.AlertID,
		"source":   normalized.Source,
		"severity": normalized.Severity,
		"status":   normalized.Status,
	}
	if h.promoter != nil {
		response["promotion"] = promotion
		response["incident_id"] = promotion.IncidentID
		response["ticket_id"] = promotion.TicketID
	}
	common.Success(c, response)
}

func tenantIDFromContext(c *gin.Context) (int, bool) {
	value, exists := c.Get("tenant_id")
	if !exists {
		return 0, false
	}
	tenantID, ok := value.(int)
	return tenantID, ok && tenantID > 0
}

func sourceWebhookConfig(source AlertSource) (int64, string, string) {
	maxBytes := defaultMaxPayloadBytes
	header := "X-Signature"
	webhook, ok := source.(*WebhookAlertSource)
	if !ok || webhook.config == nil {
		return maxBytes, header, ""
	}
	if webhook.config.Cfg.MaxPayloadBytes > 0 {
		maxBytes = int64(webhook.config.Cfg.MaxPayloadBytes)
	}
	if configured := strings.TrimSpace(webhook.config.Cfg.SignatureHeader); configured != "" {
		header = configured
	}
	return maxBytes, header, webhook.config.Cfg.SignatureSecret
}
