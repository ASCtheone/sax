//go:build darwin

package main

import (
	"io"
	"log"
	"strconv"
	"strings"
	"time"
)

// The guest's clock comes from sax.time= at boot and then runs on its own:
// it stands still while the Mac sleeps (and drifts). The daemon sets it
// from the Mac's after a sleep, and every clockResync.
const (
	clockCheck  = 30 * time.Second
	clockResync = 10 * time.Minute
	// a wall clock that ran this much further than the monotonic one: the
	// Mac slept (its monotonic clock stops in sleep), or its time was set
	clockJump = 2 * time.Second
)

// slept says whether, over one check, the wall clock and the monotonic
// clock moved apart: the Mac slept, or its time was changed.
func slept(wall, mono time.Duration) bool {
	d := wall - mono
	return d > clockJump || d < -clockJump
}

// syncDue says whether to set the guest's clock now.
func syncDue(last, now time.Time, sleptSince bool) bool {
	return sleptSince || now.Sub(last) >= clockResync
}

// keepClock sets the guest's clock (sax-init settime) when syncDue, until
// stop is closed. run runs a command in the guest.
func keepClock(run func(argv []string) (int, error), logger *log.Logger, stop <-chan struct{}) {
	t := time.NewTicker(clockCheck)
	defer t.Stop()
	prev, last := time.Now(), time.Now()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		now := time.Now()
		wasAsleep := slept(now.Round(0).Sub(prev.Round(0)), now.Sub(prev))
		prev = now
		if !syncDue(last, now, wasAsleep) {
			continue
		}
		code, err := run([]string{"sax-init", "settime", strconv.FormatInt(time.Now().UnixNano(), 10)})
		if err != nil || code != 0 {
			logger.Printf("set the guest's clock: exit %d, %v", code, err)
			continue
		}
		if wasAsleep {
			logger.Printf("the Mac slept: set the guest's clock")
		}
		last = now
	}
}

// guestRunner runs argv in the guest through m, with no input, discarding
// its output.
func guestRunner(m *machine) func(argv []string) (int, error) {
	return func(argv []string) (int, error) {
		return m.run(argv, "/", strings.NewReader(""), io.Discard)
	}
}
