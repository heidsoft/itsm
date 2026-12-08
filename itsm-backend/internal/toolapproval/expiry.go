// Package toolapproval is the single source of truth for how long an AI tool
// approval stays valid.
//
// Both the approval decision path (handlers/ai) and the execution path
// (internal/services) must use this window. Duplicating the duration in two
// places is exactly how "approved but never expires" drift happens: one side
// can tighten the check while the other keeps executing stale intent.
package toolapproval

import "time"

// TTL bounds how long each step of an AI tool approval stays valid:
//
//   - a pending invocation waiting for a human decision,
//   - the first vote of a two-person approval (awaiting_second),
//   - an approved invocation waiting for the outbox executor.
//
// 24h is deliberately conservative. An AI write tool's intent (arguments,
// target resource, policy version) is only trustworthy while the surrounding
// context is fresh; a longer window turns a forgotten approval into a permanent
// capability grant, while a much shorter one creates churn for tickets raised
// at the end of a working day. Changing the window is a product/security
// decision: change it here, once, and both enforcement points follow.
const TTL = 24 * time.Hour

// Expired reports whether an approval timestamp has exceeded TTL.
//
// A zero timestamp is treated as expired. An "approved" row without a recorded
// decision time cannot prove it is still inside its validity window, so the
// safe answer is "no" (fail-closed), not "assume fresh".
func Expired(at, now time.Time) bool {
	if at.IsZero() {
		return true
	}
	return now.Sub(at) > TTL
}

// ExpiredFor 按审批态选择有效期起算点，供决策侧、执行侧与**复核读面**共用。
//
// 起算点不是所有状态都一样：
//   - awaiting_second 的第一票已批，第二票的有效期从首审时间起算；
//   - approved 已批准待执行，有效期从最终批准时间起算；
//   - 其余待决态（pending / pending_agent / pending_agent_two）从创建时间起算。
//
// 把这张映射留在 toolapproval 而不是各调用点，是为了让「决策侧过期」「执行侧过期」
// 与「复核读面提示过期」三处口径不会各自漂移：任一处改了 TTL 或起算点，另外两处
// 不必跟着改，也不该出现「页面说仍可放行、点批准却 409」的分叉。
// rejected / expired 等终态不参与判定，由调用方先过滤。
func ExpiredFor(state string, createdAt, approvedAt, now time.Time) bool {
	switch state {
	case "awaiting_second", "approved":
		return Expired(approvedAt, now)
	default:
		return Expired(createdAt, now)
	}
}
