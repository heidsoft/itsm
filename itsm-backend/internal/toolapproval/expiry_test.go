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
