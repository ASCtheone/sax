//go:build darwin

package main

import (
	"fmt"
	"io"
	"log"
	"net"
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

// clockExecTimeout bounds one settime in the guest: a guest that
// accepts and never answers (wedged after a wake) mustn't stop the loop.
const clockExecTimeout = 15 * time.Second

// clock is keepClock's state between checks.
type clock struct {
	prevWall time.Time // the last check, by the wall clock
	prevMono time.Time // and by the monotonic clock
	last     time.Time // the last sync that worked (monotonic)
	pending  bool      // the Mac slept and the guest's clock isn't set yet
}

func newClock(now time.Time) *clock {
	return &clock{prevWall: now.Round(0), prevMono: now, last: now}
}

// check runs at wall time wall (monotonic reading mono): it notes a sleep
// since the last check and sets the guest's clock when one is due. A sync
// after a sleep stays due until it works; woke says this one was that.
func (c *clock) check(wall, mono time.Time, run func(argv []string) (int, error)) (woke bool, err error) {
	if slept(wall.Sub(c.prevWall), mono.Sub(c.prevMono)) {
		c.pending = true
	}
	c.prevWall, c.prevMono = wall, mono
	if !syncDue(c.last, mono, c.pending) {
		return false, nil
	}
	code, err := run([]string{"sax-init", "settime", strconv.FormatInt(time.Now().UnixNano(), 10)})
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d", code)
	}
	if err != nil {
		return false, err
	}
	woke = c.pending
	c.last, c.pending = mono, false
	return woke, nil
}

// keepClock sets the guest's clock (sax-init settime) when it's due, until
// stop is closed. run runs a command in the guest.
func keepClock(run func(argv []string) (int, error), logger *log.Logger, stop <-chan struct{}) {
	t := time.NewTicker(clockCheck)
	defer t.Stop()
	c := newClock(time.Now())
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		now := time.Now()
		woke, err := c.check(now.Round(0), now, run)
		switch {
		case err != nil:
			logger.Printf("set the guest's clock: %v", err)
		case woke:
			logger.Printf("the Mac slept: set the guest's clock")
		}
	}
}

// execRunner runs argv in the guest over dial, with no input, discarding
// its output; it gives up after timeout by closing the connection.
func execRunner(dial execDialer, timeout time.Duration) func(argv []string) (int, error) {
	return func(argv []string) (int, error) {
		var timer *time.Timer
		bounded := func() (net.Conn, error) {
			c, err := dial()
			if err == nil {
				timer = time.AfterFunc(timeout, func() { c.Close() })
			}
			return c, err
		}
		code, err := runExec(bounded, argv, "/", strings.NewReader(""), io.Discard)
		if timer != nil && !timer.Stop() && err == nil && code < 0 {
			err = fmt.Errorf("no answer in %v", timeout)
		}
		return code, err
	}
}

// guestRunner runs argv in m's guest, for keepClock.
func guestRunner(m *machine) func(argv []string) (int, error) {
	return execRunner(m.dialExec, clockExecTimeout)
}
