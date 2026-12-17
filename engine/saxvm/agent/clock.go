//go:build linux

package agent

import (
	"github.com/asc/sax/engine/saxvm/proto"
	"golang.org/x/sys/unix"
)

// setTime sets the VM's wall clock from a TypeSetTime frame: the host's
// clock after the host slept or its time was set (a VM's clock stands
// still while its host is suspended).
func setTime(b []byte) error {
	t, err := proto.Time(b)
	if err != nil {
		return err
	}
	ts := unix.NsecToTimespec(t.UnixNano())
	return unix.ClockSettime(unix.CLOCK_REALTIME, &ts)
}
