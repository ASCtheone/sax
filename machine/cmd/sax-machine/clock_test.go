//go:build darwin

package main

import (
	"testing"
	"time"
)

// A Mac that slept: its monotonic clock stood still while the wall clock
// went on, and so did the guest's clock.
func TestSlept(t *testing.T) {
	tests := []struct {
		wall, mono time.Duration
		want       bool
	}{
		{30 * time.Second, 30 * time.Second, false},                      // awake
		{30*time.Second + 500*time.Millisecond, 30 * time.Second, false}, // jitter
		{48 * time.Hour, 30 * time.Second, true},                         // asleep two days
		{-time.Hour, 30 * time.Second, true},                             // wall clock set back
	}
	for _, tt := range tests {
		if got := slept(tt.wall, tt.mono); got != tt.want {
			t.Errorf("wall %v, mono %v: slept = %v", tt.wall, tt.mono, got)
		}
	}
}

func TestSyncDue(t *testing.T) {
	last := time.Now()
	if syncDue(last, last.Add(time.Minute), false) {
		t.Error("synced again after a minute")
	}
	if !syncDue(last, last.Add(clockResync), false) {
		t.Error("no periodic sync")
	}
	if !syncDue(last, last.Add(time.Second), true) {
		t.Error("no sync after sleep")
	}
}
