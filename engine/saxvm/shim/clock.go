package shim

import (
	"time"
)

// A VM's clock stands still while its host is suspended: on a Mac, the
// machine's clock is set again after a sleep, and so must be the clock of
// every VM inside it. The shim checks its own clocks: when the wall clock
// moved away from the monotonic one, the host's time jumped (it slept, or
// was set), and the guest gets the host's clock. It also gets it every
// clockResyncEvery, against drift.
const (
	clockCheckEvery  = 30 * time.Second
	clockResyncEvery = 10 * time.Minute
	// clockJump is how far the wall clock may move from the monotonic
	// one over a check before it counts as a jump
	clockJump = 2 * time.Second
)

// guestClock is keepGuestClock's state between checks.
type guestClock struct {
	prevWall, prevMono time.Time
	last               time.Time // the last sync that worked (monotonic)
	owed               bool      // a jump the guest hasn't been told of
}

func newGuestClock(wall, mono time.Time) *guestClock {
	return &guestClock{prevWall: wall, prevMono: mono, last: mono}
}

// check runs at wall (and monotonic mono): it notes a jump since the last
// check and sends the clock when a sync is due. A sync after a jump stays
// due until one works.
func (c *guestClock) check(wall, mono time.Time, send func(time.Time) error) error {
	if d := wall.Sub(c.prevWall) - mono.Sub(c.prevMono); d > clockJump || d < -clockJump {
		c.owed = true
	}
	c.prevWall, c.prevMono = wall, mono
	if !c.owed && mono.Sub(c.last) < clockResyncEvery {
		return nil
	}
	if err := send(wall); err != nil {
		return err
	}
	c.last, c.owed = mono, false
	return nil
}

// keepGuestClock sends the host's clock to the guest when it's due, until
// done is closed.
func keepGuestClock(send func(time.Time) error, logf func(string, ...any), done <-chan struct{}) {
	t := time.NewTicker(clockCheckEvery)
	defer t.Stop()
	now := time.Now()
	c := newGuestClock(now.Round(0), now)
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		now := time.Now()
		if err := c.check(now.Round(0), now, send); err != nil {
			logf("saxvm: set the guest's clock: %v", err)
		}
	}
}
