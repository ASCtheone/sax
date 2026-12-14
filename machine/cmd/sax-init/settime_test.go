//go:build linux

package main

import (
	"testing"
	"time"
)

// The guest's clock is set only when it is off by more than a second: the
// exec round trip and scheduling would otherwise make it jitter.
func TestClockOff(t *testing.T) {
	host := time.Unix(1_800_000_000, 0)
	tests := []struct {
		guest time.Time
		want  bool
	}{
		{host, false},
		{host.Add(900 * time.Millisecond), false},
		{host.Add(-900 * time.Millisecond), false},
		{host.Add(-2 * time.Second), true},
		{host.Add(-48 * time.Hour), true}, // a Mac that slept two days
		{host.Add(3 * time.Second), true},
	}
	for _, tt := range tests {
		if got := clockOff(tt.guest, host); got != tt.want {
			t.Errorf("guest %v, host %v: clockOff = %v", tt.guest, host, got)
		}
	}
}

func TestParseHostTime(t *testing.T) {
	if got, err := parseHostTime([]string{"1800000000123456789"}); err != nil || got.UnixNano() != 1800000000123456789 {
		t.Fatal(got, err)
	}
	for _, bad := range [][]string{nil, {"x"}, {"-5"}, {"1", "2"}} {
		if _, err := parseHostTime(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
