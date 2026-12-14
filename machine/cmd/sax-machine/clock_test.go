//go:build darwin

package main

import (
	"io"
	"net"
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

// A sync after sleep that fails stays due until one succeeds: right after
// the Mac wakes is when the guest is likeliest not to answer.
func TestClockRetriesAfterSleep(t *testing.T) {
	start := time.Now()
	c := newClock(start)
	fail := true
	calls := 0
	run := func([]string) (int, error) {
		calls++
		if fail {
			return 1, nil
		}
		return 0, nil
	}
	// a check that finds the wall clock two days ahead of the monotonic one
	c.check(start.Round(0).Add(48*time.Hour), start.Add(clockCheck), run)
	if calls != 1 || !c.pending {
		t.Fatalf("after sleep: %d calls, pending %v", calls, c.pending)
	}
	fail = false
	woke, err := c.check(start.Round(0).Add(48*time.Hour+clockCheck), start.Add(2*clockCheck), run)
	if calls != 2 || c.pending || !woke || err != nil {
		t.Fatalf("retry: %d calls, pending %v", calls, c.pending)
	}
	c.check(start.Round(0).Add(48*time.Hour+2*clockCheck), start.Add(3*clockCheck), run)
	if calls != 2 {
		t.Fatalf("synced again with nothing due: %d calls", calls)
	}
}

// A guest that accepts the exec and never answers doesn't hold the clock
// loop: the connection is closed at the deadline.
func TestExecRunnerGivesUp(t *testing.T) {
	var peers []net.Conn
	defer func() {
		for _, p := range peers {
			p.Close()
		}
	}()
	dial := func() (net.Conn, error) {
		c, peer := net.Pipe()
		peers = append(peers, peer)
		go io.Copy(io.Discard, peer) // reads the request, never answers
		return c, nil
	}
	run := execRunner(dial, 50*time.Millisecond)
	done := make(chan error, 1)
	go func() { _, err := run([]string{"true"}); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("no error after the deadline")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run blocked")
	}
}
