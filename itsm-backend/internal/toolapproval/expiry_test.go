package toolapproval

import (
	"testing"
	"time"
)

func TestExpired(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		at   time.Time
		want bool
	}{
		{"zero timestamp fails closed", time.Time{}, true},
		{"fresh", now.Add(-time.Minute), false},
		{"just inside window", now.Add(-TTL + time.Second), false},
		{"exactly at TTL is still valid", now.Add(-TTL), false},
		{"past window", now.Add(-TTL - time.Second), true},
		{"future timestamp is not expired", now.Add(time.Hour), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Expired(tc.at, now); got != tc.want {
				t.Fatalf("Expired(%s, now) = %v, want %v", tc.at, got, tc.want)
			}
		})
	}
}

// 起点映射是决策侧/执行侧/复核读面共享的口径：任何一处改了状态到起点的映射，
// 都会立刻在这里暴露，而不是等到线上出现「页面可批、批准 409」才被发现。
func TestExpiredForUsesApprovalAnchor(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	oldCreated := now.Add(-TTL - time.Hour)
	freshApproved := now.Add(-time.Minute)
	oldApproved := now.Add(-TTL - time.Hour)

	cases := []struct {
		name       string
		state      string
		createdAt  time.Time
		approvedAt time.Time
		want       bool
	}{
		{"pending uses created_at", "pending", oldCreated, freshApproved, true},
		{"pending_agent ignores fresh approved_at", "pending_agent", oldCreated, freshApproved, true},
		{"pending_agent_two uses created_at", "pending_agent_two", oldCreated, freshApproved, true},
		{"awaiting_second uses first vote time", "awaiting_second", oldCreated, freshApproved, false},
		{"awaiting_second expires on first vote", "awaiting_second", now, oldApproved, true},
		{"approved uses decision time", "approved", oldCreated, freshApproved, false},
		{"approved expires on decision time", "approved", now, oldApproved, true},
		{"approved without decision time fails closed", "approved", now, time.Time{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExpiredFor(tc.state, tc.createdAt, tc.approvedAt, now); got != tc.want {
				t.Fatalf("ExpiredFor(%s) = %v, want %v", tc.state, got, tc.want)
			}
		})
	}
}
