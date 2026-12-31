//go:build linux

package agent

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestMountFlagsLeaveReadOnlyToARemount(t *testing.T) {
	flags, ro := mountFlags(unix.MS_RDONLY | unix.MS_NOSUID | unix.MS_NOEXEC)
	if !ro || flags != unix.MS_NOSUID|unix.MS_NOEXEC {
		t.Fatalf("read-only: flags %#x, ro %v", flags, ro)
	}
	flags, ro = mountFlags(unix.MS_NODEV)
	if ro || flags != unix.MS_NODEV {
		t.Fatalf("read-write: flags %#x, ro %v", flags, ro)
	}
}
