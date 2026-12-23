package notification

import (
	"context"
	"fmt"
	"time"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/notificationpreference"

	"go.uber.org/zap"
)

// preferenceService 通知偏好服务
type preferenceService struct {
	client *ent.Client
	logger *zap.SugaredLogger
}

// NewPreferenceService 创建通知偏好服务
func NewPreferenceService(client *ent.Client, logger *zap.SugaredLogger) *preferenceService {
	return &preferenceService{
		client: client,
		logger: logger,
	}
}

// GetUserPreferences 获取用户的所有通知偏好
func (s *preferenceService) GetUserPreferences(ctx context.Context, userID, tenantID int) ([]*dto.NotificationPreferenceResponse, error) {
	prefs, err := s.client.NotificationPreference.Query().
		Where(
			notificationpreference.UserID(userID),
			notificationpreference.TenantID(tenantID),
		).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("查询通知偏好失败: %w", err)
	}

	responses := make([]*dto.NotificationPreferenceResponse, len(prefs))
	for i, p := range prefs {
		responses[i] = s.toPreferenceResponse(p)
	}

	return responses, nil
}

// GetUserPreferenceByEventType 获取用户特定事件类型的通知偏好
func (s *preferenceService) GetUserPreferenceByEventType(ctx context.Context, userID, tenantID int, eventType string) (*dto.NotificationPreferenceResponse, error) {
	pref, err := s.client.NotificationPreference.Query().
		Where(
			notificationpreference.UserID(userID),
			notificationpreference.TenantID(tenantID),
			notificationpreference.EventType(eventType),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			// 返回默认偏好
			return s.getDefaultPreference(userID, tenantID, eventType), nil
		}
		return nil, fmt.Errorf("查询通知偏好失败: %w", err)
	}

	return s.toPreferenceResponse(pref), nil
}

// CreateOrUpdatePreference 创建或更新通知偏好（单条，独立提交）。
func (s *preferenceService) CreateOrUpdatePreference(ctx context.Context, userID, tenantID int, req *dto.NotificationPreferenceRequest) (*dto.NotificationPreferenceResponse, error) {
	return s.createOrUpdatePreferenceWithClient(ctx, s.client, userID, tenantID, req)
}

// createOrUpdatePreferenceWithClient 是单条写入的唯一实现。client 既可以是根客户端
// （单条 API），也可以是事务客户端 tx.Client()（批量 API）——所有查询与写入都必须
// 走同一个 client，否则事务内的写入会借到第二条连接，既破坏原子性又会在池=1 时自锁。
func (s *preferenceService) createOrUpdatePreferenceWithClient(
	ctx context.Context,
	client *ent.Client,
	userID, tenantID int,
	req *dto.NotificationPreferenceRequest,
) (*dto.NotificationPreferenceResponse, error) {
	s.logger.Infow("Creating/updating notification preference", "user_id", userID, "event_type", req.EventType)

	// 检查是否已存在
	existing, err := client.NotificationPreference.Query().
		Where(
			notificationpreference.UserID(userID),
			notificationpreference.TenantID(tenantID),
			notificationpreference.EventType(req.EventType),
		).
		Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, fmt.Errorf("查询通知偏好失败: %w", err)
	}

	emailEnabled := true
	smsEnabled := false
	inAppEnabled := true
	pushEnabled := false
	frequency := "immediate"
	timezone := "UTC"

	if req.EmailEnabled != nil {
		emailEnabled = *req.EmailEnabled
	}
	if req.SMSEnabled != nil {
		smsEnabled = *req.SMSEnabled
	}
	if req.InAppEnabled != nil {
		inAppEnabled = *req.InAppEnabled
	}
	if req.PushEnabled != nil {
		pushEnabled = *req.PushEnabled
	}
	if req.Frequency != "" {
		frequency = req.Frequency
	}
	if req.Timezone != "" {
		timezone = req.Timezone
	}

	if existing != nil {
		// 更新现有偏好。写必须与前面的租户读校验同口径：读校验（见上方
		// UserID+TenantID+EventType 的 Only）与主键写之间存在 TOCTOU 窗口，
		// 若该行在读后迁到他租（跨租重装/历史脏边/并发），裸 UpdateOneID
		// 仍会命中并改写他租用户的偏好。叠加 TenantID+UserID 谓词让归属变化
		// 时写不匹配；NotFound 归一为「偏好不存在」，不泄漏存在性（QA-0393）。
		updated, err := client.NotificationPreference.UpdateOneID(existing.ID).
			Where(
				notificationpreference.TenantID(tenantID),
				notificationpreference.UserID(userID),
			).
			SetEmailEnabled(emailEnabled).
			SetSmsEnabled(smsEnabled).
			SetInAppEnabled(inAppEnabled).
			SetPushEnabled(pushEnabled).
			SetFrequency(frequency).
			SetTimezone(timezone).
			Save(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				return nil, fmt.Errorf("通知偏好不存在")
			}
			return nil, fmt.Errorf("更新通知偏好失败: %w", err)
		}
		return s.toPreferenceResponse(updated), nil
	}

	// 创建新偏好
	created, err := client.NotificationPreference.Create().
		SetUserID(userID).
		SetTenantID(tenantID).
		SetEventType(req.EventType).
		SetEmailEnabled(emailEnabled).
		SetSmsEnabled(smsEnabled).
		SetInAppEnabled(inAppEnabled).
		SetPushEnabled(pushEnabled).
		SetFrequency(frequency).
		SetTimezone(timezone).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("创建通知偏好失败: %w", err)
	}

	return s.toPreferenceResponse(created), nil
}

// BulkUpdatePreferences 批量更新通知偏好。
//
// 整批共用一个事务：任一条查询/写入失败即整笔回滚并把带事件类型序号的错误上抛，
// 由 handler 映射为失败响应。旧实现逐条吞错后 continue，HTTP 200 + 只含成功项的
// 数组让界面显示「保存成功」，库里却缺条目；重试又重复写已落库项。语义与
// handlers/systemconfig.BatchUpdateSystemConfigs 保持一致。
func (s *preferenceService) BulkUpdatePreferences(ctx context.Context, userID, tenantID int, req *dto.BulkNotificationPreferenceRequest) ([]*dto.NotificationPreferenceResponse, error) {
	s.logger.Infow("Bulk updating notification preferences", "user_id", userID, "count", len(req.Preferences))

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("开启批量更新事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // Commit 后再 Rollback 是 no-op

	responses := make([]*dto.NotificationPreferenceResponse, 0, len(req.Preferences))
	for i := range req.Preferences {
		pref := &req.Preferences[i]
		resp, err := s.createOrUpdatePreferenceWithClient(ctx, tx.Client(), userID, tenantID, pref)
		if err != nil {
			return nil, fmt.Errorf("第 %d 条通知偏好（%s）保存失败: %w", i+1, pref.EventType, err)
		}
		responses = append(responses, resp)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交批量更新事务失败: %w", err)
	}
	return responses, nil
}

// DeletePreference 删除通知偏好
func (s *preferenceService) DeletePreference(ctx context.Context, userID, tenantID int, eventType string) error {
	s.logger.Infow("Deleting notification preference", "user_id", userID, "event_type", eventType)

	_, err := s.client.NotificationPreference.Delete().
		Where(
			notificationpreference.UserID(userID),
			notificationpreference.TenantID(tenantID),
			notificationpreference.EventType(eventType),
		).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("删除通知偏好失败: %w", err)
	}

	return nil
}

// ResetToDefaults 重置为默认偏好
func (s *preferenceService) ResetToDefaults(ctx context.Context, userID, tenantID int) error {
	s.logger.Infow("Resetting notification preferences to defaults", "user_id", userID)

	// 删除所有现有偏好
	_, err := s.client.NotificationPreference.Delete().
		Where(
			notificationpreference.UserID(userID),
			notificationpreference.TenantID(tenantID),
		).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("重置通知偏好失败: %w", err)
	}

	return nil
}

// InitializeDefaultPreferences 初始化默认通知偏好
func (s *preferenceService) InitializeDefaultPreferences(ctx context.Context, userID, tenantID int) error {
	s.logger.Infow("Initializing default notification preferences", "user_id", userID)

	defaultPreferences := []dto.NotificationPreferenceRequest{
		{EventType: "ticket_created", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(false), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(false), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "ticket_assigned", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(true), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(true), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "ticket_updated", EmailEnabled: boolPtr(false), SMSEnabled: boolPtr(false), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(false), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "ticket_resolved", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(false), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(false), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "ticket_closed", EmailEnabled: boolPtr(false), SMSEnabled: boolPtr(false), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(false), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "sla_warning", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(true), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(true), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "sla_violated", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(true), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(true), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "comment_added", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(false), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(false), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "approval_required", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(true), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(true), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "mention", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(false), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(false), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "incident_created", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(true), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(true), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "incident_escalated", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(true), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(true), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "change_approved", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(false), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(false), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "change_rejected", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(false), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(false), Frequency: "immediate", Timezone: "UTC"},
		{EventType: "problem_identified", EmailEnabled: boolPtr(true), SMSEnabled: boolPtr(false), InAppEnabled: boolPtr(true), PushEnabled: boolPtr(false), Frequency: "immediate", Timezone: "UTC"},
	}

	for _, req := range defaultPreferences {
		_, err := s.CreateOrUpdatePreference(ctx, userID, tenantID, &req)
		if err != nil {
			s.logger.Warnw("Failed to create default preference", "event_type", req.EventType, "error", err)
		}
	}

	return nil
}

func (s *preferenceService) toPreferenceResponse(pref *ent.NotificationPreference) *dto.NotificationPreferenceResponse {
	return &dto.NotificationPreferenceResponse{
		ID:              pref.ID,
		UserID:          pref.UserID,
		EventType:       pref.EventType,
		EmailEnabled:    pref.EmailEnabled,
		SmsEnabled:      pref.SmsEnabled,
		InAppEnabled:    pref.InAppEnabled,
		PushEnabled:     pref.PushEnabled,
		Frequency:       pref.Frequency,
		QuietHoursStart: pref.QuietHoursStart,
		QuietHoursEnd:   pref.QuietHoursEnd,
		Timezone:        pref.Timezone,
		CreatedAt:       pref.CreatedAt,
		UpdatedAt:       pref.UpdatedAt,
	}
}

func (s *preferenceService) getDefaultPreference(userID, tenantID int, eventType string) *dto.NotificationPreferenceResponse {
	now := time.Now()
	return &dto.NotificationPreferenceResponse{
		ID:           0,
		UserID:       userID,
		EventType:    eventType,
		EmailEnabled: true,
		SmsEnabled:   false,
		InAppEnabled: true,
		PushEnabled:  false,
		Frequency:    "immediate",
		Timezone:     "UTC",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
}

func boolPtr(b bool) *bool {
	return &b
}
