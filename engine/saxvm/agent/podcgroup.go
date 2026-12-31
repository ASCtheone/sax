//go:build linux

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// cgroupRoot is where a pod VM mounts cgroup v2: each member's processes go
// in a cgroup of their own, so they can be ended together.
const cgroupRoot = "/sys/fs/cgroup"

// cgroupDrain bounds waiting for a killed member's processes to go.
const cgroupDrain = 2 * time.Second

// mountCgroups mounts cgroup v2 at dir unless it is there already.
func mountCgroups(dir string) error {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) == nil && st.Type == unix.CGROUP2_SUPER_MAGIC {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := unix.Mount("cgroup2", dir, "cgroup2", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("mount cgroup2: %w", err)
	}
	return nil
}

// newCgroup makes the cgroup of member id under root.
func newCgroup(root, id string) (string, error) {
	dir := filepath.Join(root, "sax-"+id)
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("cgroup for %s: %w", id, err)
	}
	return dir, nil
}

// cgroupPids are the processes in the cgroup dir.
func cgroupPids(dir string) ([]int, error) {
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil {
		return nil, err
	}
	var out []int
	for _, f := range bytes.Fields(b) {
		if pid, err := strconv.Atoi(string(f)); err == nil && pid > 1 {
			out = append(out, pid)
		}
	}
	return out, nil
}

// signalCgroup sends sig to every process in the cgroup dir.
func signalCgroup(dir string, sig unix.Signal) {
	pids, _ := cgroupPids(dir)
	for _, pid := range pids {
		_ = unix.Kill(pid, sig)
	}
}

// killCgroup kills every process in the cgroup dir: at once with
// cgroup.kill (Linux 5.14), else one by one.
func killCgroup(dir string) {
	if writeExisting(filepath.Join(dir, "cgroup.kill"), "1") == nil {
		return
	}
	signalCgroup(dir, unix.SIGKILL)
}

// writeExisting writes s to a file that must exist (a cgroup's).
func writeExisting(p, s string) error {
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(s)
	return errors.Join(err, f.Close())
}

// removeCgroup kills the cgroup's processes, waits up to drain for them to
// go, and removes it.
func removeCgroup(dir string, drain time.Duration) error {
	if dir == "" {
		return nil
	}
	killCgroup(dir)
	deadline := time.Now().Add(drain)
	for {
		err := unix.Rmdir(dir)
		if err == nil || errors.Is(err, unix.ENOENT) {
			return nil
		}
		if !errors.Is(err, unix.EBUSY) || time.Now().After(deadline) {
			return fmt.Errorf("remove cgroup %s: %w", dir, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
