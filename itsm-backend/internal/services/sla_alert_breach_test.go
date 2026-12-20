package service

import (
	"bufio"
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/slaalerthistory"
	"itsm-backend/ent/user"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// SLA 超时后告警缺失的回归锁。
//
// 缺陷（2026-11-05 白盒审查 P0-2）：CheckAndTriggerAlerts 只在
// `timeRemaining > 0` 时评估规则，TriggerSLAWarning 在 `percentage <= 0` 时直接
// 返回。而 EscalationService 唯一的升级数据源就是 sla_alert_history 里
// `resolved_at IS NULL` 的行——于是**已经超时的工单永远没有告警行，也就永远
// 不升级**，升级矩阵对最该生效的场景完全失效。
//
// 这里锁住三件事：
//  1. 超时后仍会落一条告警（升级链路有数据源）；
//  2. 超时告警的 actual_percentage 是 0，不是负数；
//  3. 多档阈值（80/50/20）在超时后只补发最紧急的一档，不会一次刷三条。

type breachFixture struct {
	client     *ent.Client
	svc        *SLAAlertService
	tenantID   int
	ticketID   int
	stateID    int
	definition *ent.SLADefinition
}

func newBreachedTicketFixture(t *testing.T, suffix string) breachFixture {
	t.Helper()
	client, _, ctx := setupSLAMonitorTest(t)
	t.Cleanup(func() { client.Close() })

	tn, err := createSLATestTenant(ctx, client, suffix)
	require.NoError(t, err)
	user, err := createSLATestUser(ctx, client, tn.ID, suffix)
	require.NoError(t, err)
	def, err := createSLATestDefinition(ctx, client, tn.ID, "SLA "+suffix)
	require.NoError(t, err)

	// 4 小时前创建、deadline 已过 2 小时：总时长为正、剩余为负，正是超时形态。
	ticketEntity, err := client.Ticket.Create().
		SetTitle("超时工单 " + suffix).
		SetTicketNumber("TKT-BREACH-" + suffix).
		SetStatus("open").
		SetPriority("high").
		SetType("incident").
		SetTenantID(tn.ID).
		SetRequesterID(user.ID).
		SetCreatedAt(time.Now().Add(-4 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	state, err := client.SLAState.Create().
		SetTenantID(tn.ID).
		SetAggregateType("ticket").
		SetAggregateID(ticketEntity.ID).
		SetSLADefinitionID(def.ID).
		SetStatus("active").
		SetResponseDeadline(time.Now().Add(-2 * time.Hour)).
		SetResolutionDeadline(time.Now().Add(-1 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	return breachFixture{
		client:     client,
		svc:        NewSLAAlertService(client, zaptest.NewLogger(t).Sugar()),
		tenantID:   tn.ID,
		ticketID:   ticketEntity.ID,
		stateID:    state.ID,
		definition: def,
	}
}

func (f breachFixture) createRule(t *testing.T, threshold int) *ent.SLAAlertRule {
	t.Helper()
	rule, err := f.client.SLAAlertRule.Create().
		SetName("超时规则-" + strconv.Itoa(threshold)).
		SetSLADefinitionID(f.definition.ID).
		SetAlertLevel("warning").
		SetThresholdPercentage(threshold).
		SetEscalationEnabled(true).
		SetIsActive(true).
		SetTenantID(f.tenantID).
		Save(context.Background())
	require.NoError(t, err)
	return rule
}

func TestCheckAndTriggerAlerts_FiresAfterDeadlinePassed(t *testing.T) {
	ctx := context.Background()
	f := newBreachedTicketFixture(t, "breach-basic")
	rule := f.createRule(t, 80)

	triggered, err := f.svc.CheckAndTriggerAlerts(ctx, f.ticketID, f.tenantID)
	require.NoError(t, err)
	require.True(t, triggered, "超时后必须建告警，否则升级链路没有数据源")

	alerts, err := f.client.SLAAlertHistory.Query().
		Where(slaalerthistory.TicketIDEQ(f.ticketID)).
		All(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, alerts, "sla_alert_history 必须有记录")

	for _, alert := range alerts {
		require.Equal(t, 0.0, alert.ActualPercentage, "超时按 0%% 记录，不写负数")
	}

	// 升级服务的数据源口径：同一规则下 resolved_at 为空的行。
	pending, err := f.client.SLAAlertHistory.Query().
		Where(
			slaalerthistory.AlertRuleIDEQ(rule.ID),
			slaalerthistory.ResolvedAtIsNil(),
		).
		Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, pending, "升级服务必须能查到这条待升级告警")
}

func TestCheckAndTriggerAlerts_BreachUsesOnlyMostUrgentRule(t *testing.T) {
	ctx := context.Background()
	f := newBreachedTicketFixture(t, "breach-multi")
	f.createRule(t, 80)
	f.createRule(t, 50)
	f.createRule(t, 20)

	_, err := f.svc.CheckAndTriggerAlerts(ctx, f.ticketID, f.tenantID)
	require.NoError(t, err)

	alerts, err := f.client.SLAAlertHistory.Query().
		Where(slaalerthistory.TicketIDEQ(f.ticketID)).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, alerts, 1, "超时后只补发最紧急（阈值最低）的一档，避免一次刷三条升级通知")
	require.Equal(t, 20, alerts[0].ThresholdPercentage)
}

func TestCheckAndTriggerAlerts_StillSilentWhenTimeRemains(t *testing.T) {
	ctx := context.Background()
	f := newBreachedTicketFixture(t, "breach-future")
	rule := f.createRule(t, 20)

	// deadline 推到未来 6 小时：总时长 10h、剩余 6h → 60%，远高于 20% 阈值。
	_, err := f.client.SLAState.UpdateOneID(f.stateID).
		SetResponseDeadline(time.Now().Add(6 * time.Hour)).
		SetResolutionDeadline(time.Now().Add(6 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	triggered, err := f.svc.CheckAndTriggerAlerts(ctx, f.ticketID, f.tenantID)
	require.NoError(t, err)
	require.False(t, triggered, "剩余时间充足时不应告警（确认修复没有放宽成误报）")

	count, err := f.client.SLAAlertHistory.Query().
		Where(slaalerthistory.AlertRuleIDEQ(rule.ID)).
		Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, count)
}

// captureSMTPServer 是测试专用的最小 SMTP 接收端，只记录 RCPT TO。
// 仅在本机模拟 AUTH PLAIN，匹配 EmailService 的同步发信流程。
func captureSMTPServer(t *testing.T) (int, <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	recipients := make(chan string, 64)
	go func() {
		// EmailService.Send 最多重试 3 次：必须持续Accept，否则重试连接会
		// 卡在等 220 问候语上（测试假死，不是产品缺陷）。
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				reader := bufio.NewReader(conn)
				writeLine := func(line string) {
					_, _ = conn.Write([]byte(line + "\r\n"))
				}
				writeLine("220 localhost test-smtp")
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimRight(line, "\r\n")
					upper := strings.ToUpper(trimmed)
					switch {
					case strings.HasPrefix(upper, "EHLO"):
						writeLine("250-localhost")
						writeLine("250 AUTH PLAIN")
					case strings.HasPrefix(upper, "AUTH PLAIN"):
						writeLine("235 Authentication successful")
					case strings.HasPrefix(upper, "MAIL FROM"):
						writeLine("250 OK")
					case strings.HasPrefix(upper, "RCPT TO"):
						idx := strings.Index(trimmed, ":")
						if idx >= 0 {
							select {
							case recipients <- strings.TrimSpace(strings.Trim(trimmed[idx+1:], "<> ")):
							default:
							}
						}
						writeLine("250 OK")
					case strings.HasPrefix(upper, "DATA"):
						writeLine("354 End data with <CR><LF>.<CR><LF>")
						for {
							dataLine, err := reader.ReadString('\n')
							if err != nil {
								return
							}
							if strings.TrimRight(dataLine, "\r\n") == "." {
								break
							}
						}
						writeLine("250 OK")
					case strings.HasPrefix(upper, "QUIT"):
						writeLine("221 Bye")
						return
					default:
						writeLine("250 OK")
					}
				}
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, recipients
}

// TestCheckAndTriggerAlerts_CriticalEmailStaysInTenant 锁住 QA-0372：
// 严重 SLA 告警邮件用裸主键解析收件人时，工单上的历史跨租脏引用会把
// 「工单编号 + 标题 + 告警内容」投递给另一个租户的用户。
func TestCheckAndTriggerAlerts_CriticalEmailStaysInTenant(t *testing.T) {
	ctx := context.Background()
	f := newBreachedTicketFixture(t, "breach-email-tenant")

	_, err := f.client.SLAAlertRule.Create().
		SetName("严重告警-r136").
		SetSLADefinitionID(f.definition.ID).
		SetAlertLevel("critical").
		SetThresholdPercentage(20).
		SetEscalationEnabled(true).
		SetIsActive(true).
		SetTenantID(f.tenantID).
		Save(ctx)
	require.NoError(t, err)

	localUser, err := f.client.User.Query().Where(user.TenantIDEQ(f.tenantID)).Only(ctx)
	require.NoError(t, err)

	// 历史脏数据形态：工单属于租户 A，但 requester_id 指向租户 B 的用户。
	foreignTenant, err := createSLATestTenant(ctx, f.client, "breach-email-foreign")
	require.NoError(t, err)
	foreignUser, err := createSLATestUser(ctx, f.client, foreignTenant.ID, "breach-email-foreign")
	require.NoError(t, err)
	_, err = f.client.Ticket.UpdateOneID(f.ticketID).SetRequesterID(foreignUser.ID).SetAssigneeID(localUser.ID).Save(ctx)
	require.NoError(t, err)

	port, recipients := captureSMTPServer(t)
	logger := zaptest.NewLogger(t).Sugar()
	notif := NewTicketNotificationService(f.client, logger)
	notif.EnableTxOutbox()
	notif.SetEmailService(NewEmailService(EmailConfig{
		Host: "127.0.0.1",
		Port: port,
		From: "itsm@example.com",
	}, logger))
	f.svc.SetNotificationService(notif)

	triggered, err := f.svc.CheckAndTriggerAlerts(ctx, f.ticketID, f.tenantID)
	require.NoError(t, err)
	require.True(t, triggered, "超时工单必须触发严重告警，否则本用例无判别力")

	// SendTicketNotification 同步完成后，所有 RCPT TO 均已入队。
	require.Len(t, recipients, 1)
	require.Equal(t, localUser.Email, <-recipients)
}

func TestNotifySLABreached_EmailStaysInTenant(t *testing.T) {
	ctx := context.Background()
	f := newBreachedTicketFixture(t, "breach-notify-tenant")
	localUser, err := f.client.User.Query().Where(user.TenantIDEQ(f.tenantID)).Only(ctx)
	require.NoError(t, err)

	foreignTenant, err := createSLATestTenant(ctx, f.client, "breach-notify-foreign")
	require.NoError(t, err)
	foreignUser, err := createSLATestUser(ctx, f.client, foreignTenant.ID, "breach-notify-foreign")
	require.NoError(t, err)
	_, err = f.client.Ticket.UpdateOneID(f.ticketID).
		SetRequesterID(foreignUser.ID).
		SetAssigneeID(localUser.ID).
		Save(ctx)
	require.NoError(t, err)

	port, recipients := captureSMTPServer(t)
	logger := zaptest.NewLogger(t).Sugar()
	notif := NewTicketNotificationService(f.client, logger)
	notif.SetEmailService(NewEmailService(EmailConfig{
		Host: "127.0.0.1",
		Port: port,
		From: "itsm@example.com",
	}, logger))

	require.NoError(t, notif.NotifySLABreached(ctx, f.ticketID, "response_time", 30, f.tenantID))

	require.Len(t, recipients, 1)
	require.Equal(t, localUser.Email, <-recipients)
	require.Error(t, notif.NotifySLABreached(ctx, f.ticketID, "response_time", 30, foreignTenant.ID))
	require.Empty(t, recipients)
}
