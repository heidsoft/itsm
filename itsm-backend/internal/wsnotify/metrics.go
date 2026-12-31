package wsnotify

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// 跨进程实时通知通道的监控指标（QA-0492）。
//
// 标签只使用有界枚举值（状态名、发布结果、丢弃原因），不携带租户/用户 ID、
// 通知正文等高基数或敏感数据；业务通知是否持久化由 notifications /
// notification_deliveries 表与既有投递指标表达，这里的 publish_* 只描述
// 「实时通道是否成功发布」，两者语义分离。
var (
	// fanoutStateGauge 当前通道状态（只有当前状态为 1，其余为 0）：
	// disabled / unavailable / ready / recovering。
	fanoutStateGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "itsm_ws_notify_fanout_state",
		Help: "Current cross-process WebSocket notification fanout state (1 for the active state, 0 for the other states).",
	}, []string{"state"})

	// fanoutPublishTotal 每次 in_app 推送的发布结果：
	// published（经 Redis 发布成功）/ publish_failed（发布失败并回退本地投递）/ disabled（未配置 Redis，仅本地投递）。
	fanoutPublishTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "itsm_ws_notify_publish_total",
		Help: "Total in-app WebSocket notification pushes by publish outcome (published|publish_failed|disabled).",
	}, []string{"result"})

	// fanoutSubscriberReconnectsTotal 订阅连接失败后的重建尝试次数。
	fanoutSubscriberReconnectsTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "itsm_ws_notify_subscriber_reconnects_total",
		Help: "Total subscription rebuild attempts after a Redis notification channel failure.",
	})

	// fanoutEnvelopesDeliveredTotal 订阅端成功投递到本地 WebSocket hub 的扇出消息数。
	fanoutEnvelopesDeliveredTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "itsm_ws_notify_envelopes_delivered_total",
		Help: "Total fanout envelopes delivered to the local WebSocket hub.",
	})

	// fanoutEnvelopesDroppedTotal 订阅端按原因丢弃的扇出消息数（malformed|unscoped）。
	fanoutEnvelopesDroppedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "itsm_ws_notify_envelopes_dropped_total",
		Help: "Total fanout envelopes dropped on the receiving side by reason (malformed|unscoped).",
	}, []string{"reason"})
)

// setStateGauge 把状态仪表盘设为「仅当前状态为 1」。
func setStateGauge(state State) {
	for _, candidate := range []State{StateDisabled, StateUnavailable, StateReady, StateRecovering} {
		v := 0.0
		if candidate == state {
			v = 1
		}
		fanoutStateGauge.WithLabelValues(string(candidate)).Set(v)
	}
}
