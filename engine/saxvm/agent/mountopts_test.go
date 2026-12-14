//go:build linux

package agent

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestParseOptions(t *testing.T) {
	cases := []struct {
		in    []string
		flags uintptr
		data  string
	}{
		{nil, 0, ""},
		{[]string{"nosuid", "noexec", "nodev"}, unix.MS_NOSUID | unix.MS_NOEXEC | unix.MS_NODEV, ""},
		{[]string{"nosuid", "strictatime", "mode=755", "size=65536k"}, unix.MS_NOSUID | unix.MS_STRICTATIME, "mode=755,size=65536k"},
		{[]string{"ro", "rw"}, 0, ""},
		{[]string{"rbind", "rprivate", "ro"}, unix.MS_BIND | unix.MS_REC | unix.MS_RDONLY, ""},
		{[]string{"newinstance", "ptmxmode=0666", "mode=0620", "gid=5"}, 0, "newinstance,ptmxmode=0666,mode=0620,gid=5"},
	}
	for _, c := range cases {
		flags, data := parseOptions(c.in)
		if flags != c.flags || data != c.data {
			t.Errorf("%v: got %#x %q, want %#x %q", c.in, flags, data, c.flags, c.data)
		}
	}
}
