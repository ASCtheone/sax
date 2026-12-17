//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/engine/saxvm/proto"
	"golang.org/x/sys/unix"
)

func TestInitMountsMakeTheCgroupWritable(t *testing.T) {
	in := []proto.Mount{
		{Dest: "/sys/fs/cgroup", Type: "cgroup", Source: "cgroup", Options: []string{"nosuid", "ro", "nodev"}},
		{Dest: "/etc/hosts", Source: "m/0", Bind: true, Options: []string{"ro"}},
		{Dest: "/sys", Type: "sysfs", Source: "sysfs", Options: []string{"ro"}},
	}
	got := initMounts(in)
	if want := []string{"nosuid", "nodev"}; !reflect.DeepEqual(got[0].Options, want) {
		t.Errorf("cgroup options %v, want %v", got[0].Options, want)
	}
	for i := 1; i < len(in); i++ {
		if !reflect.DeepEqual(got[i], in[i]) {
			t.Errorf("mount %d changed: %+v", i, got[i])
		}
	}
	if in[0].Options[1] != "ro" {
		t.Error("the input was changed")
	}
}

func TestProcPaths(t *testing.T) {
	got := procPaths([]string{"/proc/kcore", "/sys/firmware", "/proc", "/procfs", "/proc/sys"})
	if want := []string{"/proc/kcore", "/proc", "/proc/sys"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestStopSignal(t *testing.T) {
	term, kill, hup := int32(unix.SIGTERM), int32(unix.SIGKILL), int32(unix.SIGHUP)
	for _, tc := range []struct {
		sig     int32
		systemd bool
		want    int32
	}{
		{term, true, sigRTMin3}, {term, false, term},
		{kill, true, kill}, {hup, true, hup},
	} {
		if got := stopSignal(tc.sig, tc.systemd); got != tc.want {
			t.Errorf("stopSignal(%d, %v) = %d, want %d", tc.sig, tc.systemd, got, tc.want)
		}
	}
}

func TestInitNSWait(t *testing.T) {
	n := newInitNS(proto.InitSystemd, nil, nil)
	if err := n.wait(10 * time.Millisecond); err == nil || !strings.Contains(err.Error(), "not started") {
		t.Fatalf("wait before the init: %v", err)
	}
	if n.runsSystemd() {
		t.Fatal("systemd before the init ran")
	}
	n.fail(os.ErrClosed)
	if err := n.wait(time.Second); err != os.ErrClosed {
		t.Fatalf("wait after a failure: %v", err)
	}
}

func TestIsSystemd(t *testing.T) {
	if isSystemd(os.Getpid()) {
		t.Fatal("the test binary is not systemd")
	}
}

// testCgroup makes a cgroup of the test's own under the cgroup2 mount.
func testCgroup(t *testing.T) string {
	t.Helper()
	needRoot(t)
	var st unix.Statfs_t
	if unix.Statfs("/sys/fs/cgroup", &st) != nil || st.Type != unix.CGROUP2_SUPER_MAGIC {
		t.Skip("needs cgroup2 at /sys/fs/cgroup")
	}
	dir, err := os.MkdirTemp("/sys/fs/cgroup", "saxvm-test-")
	if err != nil {
		t.Skipf("can't make a cgroup: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Remove(filepath.Join(dir, initCgroupName))
		_ = os.Remove(dir)
	})
	return dir
}

func TestPrepareInitCgroup(t *testing.T) {
	dir := testCgroup(t)
	if err := prepareInitCgroup(dir); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, initCgroupName, "cgroup.procs")); err != nil || fi.IsDir() {
		t.Fatalf("no init cgroup: %v", err)
	}
	if err := prepareInitCgroup(t.TempDir()); err == nil {
		t.Fatal("a directory that isn't cgroup2 was accepted")
	}
}

// TestInitModeNamespaces runs an init in init mode and an exec beside it:
// the init is PID 1 of its namespace with its own /proc and cgroup root,
// and the exec sees what it sees.
func TestInitModeNamespaces(t *testing.T) {
	dir := testCgroup(t)
	if err := prepareInitCgroup(dir); err != nil {
		t.Fatal(err)
	}
	oldDir, oldKill := cgroupDir, killAll
	cgroupDir, killAll = dir, func() {}
	t.Cleanup(func() { cgroupDir, killAll = oldDir, oldKill })

	sys := newInitNS(proto.InitSystemd, []string{"/proc/cpuinfo"}, []string{"/proc/sys"})
	done := make(chan result, 1)
	go func() {
		done <- runWith(t, &process{init: true, sys: sys}, proto.Request{ID: "init", Args: []string{"sh", "-c",
			`echo pid=$$; echo env=$container; cat /proc/self/cgroup; echo masked=$(wc -c </proc/cpuinfo)
			touch /proc/sys/x 2>/dev/null || echo sysro; grep -q ' /run tmpfs' /proc/mounts && echo runtmpfs; sleep 3`}})
	}()
	if err := sys.wait(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	ex := runWith(t, &process{sys: sys}, proto.Request{ID: "exec-1", Args: []string{"sh", "-c",
		`tr '\0' ' ' </proc/1/cmdline; echo; readlink /proc/self/ns/mnt; echo self=$$`}})
	r := <-done
	if r.exit != 0 {
		t.Fatalf("init: %+v", r)
	}
	for _, want := range []string{"pid=1\n", "env=sax\n", "0::/\n", "masked=0\n", "sysro\n", "runtmpfs\n"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("init output has no %q: %q (stderr %q)", want, r.stdout, r.stderr)
		}
	}
	if ex.exit != 0 || !strings.Contains(ex.stdout, "sleep 3") {
		t.Fatalf("the exec doesn't see the init as PID 1: %+v", ex)
	}
	if strings.Contains(ex.stdout, "self=1\n") {
		t.Errorf("the exec is PID 1: %q", ex.stdout)
	}
	self, _ := os.Readlink("/proc/self/ns/mnt")
	if strings.Contains(ex.stdout, self) {
		t.Errorf("the exec is in the agent's mount namespace (%s): %q", self, ex.stdout)
	}
}
