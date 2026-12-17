package shim

import (
	"errors"
	"testing"
	"time"
)

// at is a moment on both clocks: wall and monotonic may move apart.
type at struct{ wall, mono time.Time }

func TestClockSyncsAfterAJump(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	c := newGuestClock(t0, t0)
	var sent int
	send := func(time.Time) error { sent++; return nil }
	steps := []struct {
		at   at
		want int
	}{
		{at{t0.Add(clockCheckEvery), t0.Add(clockCheckEvery)}, 0},
		// the host slept a day: wall moved, monotonic didn't
		{at{t0.Add(24 * time.Hour), t0.Add(2 * clockCheckEvery)}, 1},
		{at{t0.Add(24*time.Hour + clockCheckEvery), t0.Add(3 * clockCheckEvery)}, 1},
		// its clock was set back
		{at{t0.Add(23 * time.Hour), t0.Add(4 * clockCheckEvery)}, 2},
	}
	for i, s := range steps {
		if err := c.check(s.at.wall, s.at.mono, send); err != nil {
			t.Fatal(err)
		}
		if sent != s.want {
			t.Fatalf("step %d: %d syncs, want %d", i, sent, s.want)
		}
	}
}

func TestClockResyncsEvery10Minutes(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	c := newGuestClock(t0, t0)
	var sent int
	send := func(time.Time) error { sent++; return nil }
	for d := clockCheckEvery; d <= clockResyncEvery; d += clockCheckEvery {
		_ = c.check(t0.Add(d), t0.Add(d), send)
	}
	if sent != 1 {
		t.Fatalf("%d syncs in %v, want 1", sent, clockResyncEvery)
	}
}

func TestClockRetriesAFailedSync(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	c := newGuestClock(t0, t0)
	fail := true
	var sent int
	send := func(time.Time) error {
		if fail {
			return errors.New("guest busy")
		}
		sent++
		return nil
	}
	if err := c.check(t0.Add(time.Hour), t0.Add(clockCheckEvery), send); err == nil {
		t.Fatal("a failed sync wasn't reported")
	}
	fail = false
	// no jump on this check, but the last one is still owed
	if err := c.check(t0.Add(time.Hour+clockCheckEvery), t0.Add(2*clockCheckEvery), send); err != nil || sent != 1 {
		t.Fatalf("sync not retried: %d %v", sent, err)
	}
}
