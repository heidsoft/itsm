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
