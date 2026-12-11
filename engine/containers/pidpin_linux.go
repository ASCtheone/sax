package containers

import (
	"errors"

	"golang.org/x/sys/unix"
)

// pinProcess holds a pidfd on pid: alive reports whether that very process
// (not a later one with the same number) still runs.
func pinProcess(pid int) (alive func() bool, release func(), err error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, nil, err
	}
	alive = func() bool {
		return !errors.Is(unix.PidfdSendSignal(fd, 0, nil, 0), unix.ESRCH)
	}
	return alive, func() { _ = unix.Close(fd) }, nil
}
