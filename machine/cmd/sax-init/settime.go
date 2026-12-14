//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// clockSlack is how far the guest's clock may be off before settime sets it
// (an exec round trip and scheduling are well under it).
const clockSlack = time.Second

// clockOff says whether guest is more than clockSlack away from host.
func clockOff(guest, host time.Time) bool {
	d := guest.Sub(host)
	return d > clockSlack || d < -clockSlack
}

// parseHostTime reads settime's argument: the host's time in Unix
// nanoseconds.
func parseHostTime(args []string) (time.Time, error) {
	if len(args) != 1 {
		return time.Time{}, errors.New("usage: sax-init settime UNIX_NANOSECONDS")
	}
	ns, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || ns <= 0 {
		return time.Time{}, fmt.Errorf("bad time %q", args[0])
	}
	return time.Unix(0, ns), nil
}

// settimeMain is `sax-init settime NS`: the host (sax-machine) sets the
// guest's clock after the Mac slept, and now and then against drift.
func settimeMain(args []string) int {
	host, err := parseHostTime(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax-init:", err)
		return 2
	}
	if !clockOff(time.Now(), host) {
		return 0
	}
	tv := unix.NsecToTimeval(host.UnixNano())
	if err := unix.Settimeofday(&tv); err != nil {
		fmt.Fprintln(os.Stderr, "sax-init: settimeofday:", err)
		return 1
	}
	return 0
}
