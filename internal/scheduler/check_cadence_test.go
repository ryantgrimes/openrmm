package scheduler

import (
	"testing"
	"time"
)

// The scheduler ticks every 30 seconds and anchors the interval on the last
// dispatch, which is the tick's own time. A check must run on the first tick
// at or after its interval, never one tick later and never a tick early.
func TestCheckDueRunsOnTheFirstTickAtOrAfterTheInterval(t *testing.T) {
	last := time.Date(2026, 12, 12, 2, 31, 0, 0, time.UTC)
	tick := func(n int, jitter time.Duration) time.Time { return last.Add(time.Duration(n)*30*time.Second + jitter) }
	cases := []struct {
		name     string
		interval int
		at       time.Time
		want     bool
	}{
		{"never dispatched", 60, time.Time{}, true},
		{"60s, one tick later", 60, tick(1, 0), false},
		{"60s, two ticks later", 60, tick(2, 0), true},
		{"60s, two ticks later, this tick read the clock sooner", 60, tick(2, -40*time.Millisecond), true},
		{"30s, next tick", 30, tick(1, 0), true},
		{"45s rounds up, not down", 45, tick(1, 0), false},
		{"31s is never run a second early", 31, tick(1, 0), false},
		{"31s, two ticks later", 31, tick(2, 0), true},
		{"45s, two ticks later", 45, tick(2, 0), true},
		{"300s, one tick early", 300, tick(9, 0), false},
		{"300s, on time, this tick read the clock sooner", 300, tick(10, -200*time.Millisecond), true},
	}
	for _, tc := range cases {
		if tc.at.IsZero() {
			if got := checkDue(time.Time{}, last, tc.interval); got != tc.want {
				t.Errorf("%s: checkDue = %v, want %v", tc.name, got, tc.want)
			}
			continue
		}
		if got := checkDue(last, tc.at, tc.interval); got != tc.want {
			t.Errorf("%s: checkDue = %v, want %v", tc.name, got, tc.want)
		}
	}
}
