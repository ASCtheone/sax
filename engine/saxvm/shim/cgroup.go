package shim

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	cgstats "github.com/containerd/cgroups/v3/cgroup2/stats"
)

// vmCgroup is the cgroup v2 directory holding a VM's VMM and virtiofsd, for
// the container's stats. It sets no limits: the VM's size is the limit.
type vmCgroup struct{ dir string }

// newCgroup creates group (an absolute cgroup path, as in the OCI spec)
// under root and moves pids into it.
func newCgroup(root, group string, pids ...int) (*vmCgroup, error) {
	if !filepath.IsAbs(group) || strings.Contains(group, "..") {
		return nil, fmt.Errorf("cgroup path %q", group)
	}
	dir := filepath.Join(root, group)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for _, pid := range pids {
		if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0o644); err != nil {
			return nil, fmt.Errorf("join cgroup %s: %w", group, err)
		}
	}
	return &vmCgroup{dir: dir}, nil
}

// remove deletes the (empty) cgroup.
func (c *vmCgroup) remove() error {
	if err := os.Remove(c.dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// stat reads the cgroup's metrics.
func (c *vmCgroup) stat() (*cgstats.Metrics, error) {
	m := &cgstats.Metrics{
		Memory: &cgstats.MemoryStat{},
		CPU:    &cgstats.CPUStat{},
		Pids:   &cgstats.PidsStat{},
	}
	cur, err := c.uint("memory.current")
	if err != nil {
		return nil, err
	}
	m.Memory.Usage = cur
	m.Memory.UsageLimit, _ = c.uint("memory.max")
	kv := c.keyed("memory.stat")
	m.Memory.Anon, m.Memory.File = kv["anon"], kv["file"]
	m.Memory.InactiveFile, m.Memory.ActiveFile = kv["inactive_file"], kv["active_file"]
	m.Memory.Shmem = kv["shmem"]
	cpu := c.keyed("cpu.stat")
	m.CPU.UsageUsec, m.CPU.UserUsec, m.CPU.SystemUsec = cpu["usage_usec"], cpu["user_usec"], cpu["system_usec"]
	m.Pids.Current, _ = c.uint("pids.current")
	m.Pids.Limit, _ = c.uint("pids.max")
	return m, nil
}

// uint reads a one-number file; "max" is the largest value.
func (c *vmCgroup) uint(name string) (uint64, error) {
	b, err := os.ReadFile(filepath.Join(c.dir, name))
	if err != nil {
		return 0, err
	}
	s := string(bytes.TrimSpace(b))
	if s == "max" {
		return ^uint64(0), nil
	}
	return strconv.ParseUint(s, 10, 64)
}

// keyed reads a "key value" per line file.
func (c *vmCgroup) keyed(name string) map[string]uint64 {
	out := map[string]uint64{}
	b, err := os.ReadFile(filepath.Join(c.dir, name))
	if err != nil {
		return out
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		if v, err := strconv.ParseUint(f[1], 10, 64); err == nil {
			out[f[0]] = v
		}
	}
	return out
}
