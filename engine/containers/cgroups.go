package containers

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// ProbeCgroups reads what the cgroup v2 tree at root offers to the
// engine's own group (named in selfCgroup, /proc/self/cgroup), as
// dockerd's sysinfo does: the enabled controllers, io.weight, and the
// CPUs and memory nodes cpusets may use.
func ProbeCgroups(root, selfCgroup string) Cgroups {
	cg := Cgroups{NumCPU: runtime.NumCPU()}
	dir := root
	if b, err := os.ReadFile(selfCgroup); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if rel, ok := strings.CutPrefix(line, "0::"); ok {
				dir = filepath.Join(root, rel)
			}
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.controllers"))
	if err != nil {
		return cg
	}
	ctl := strings.Fields(string(b))
	cg.Memory, cg.CPU, cg.Pids, cg.IO = slices.Contains(ctl, "memory"), slices.Contains(ctl, "cpu"), slices.Contains(ctl, "pids"), slices.Contains(ctl, "io")
	// per-group files: the root group never has them, so from there a
	// child group shows what containers' groups get
	groups := []string{dir}
	if dir == root {
		groups = childGroups(root)
		if probe, ok := probeGroup(root, ctl); ok { // at boot there may be none
			defer func() { _ = os.Remove(probe) }()
			groups = append(groups, probe)
		}
	}
	cg.Swap = hasFile(groups, "memory.swap.max")
	cg.IOWeight = hasFile(groups, "io.weight") || hasFile(groups, "io.bfq.weight")
	if slices.Contains(ctl, "cpuset") {
		cg.Cpus, cg.Mems = readTrim(filepath.Join(dir, "cpuset.cpus.effective")), readTrim(filepath.Join(dir, "cpuset.mems.effective"))
		cg.Cpuset = cg.Cpus != ""
	}
	return cg
}

func readTrim(path string) string {
	b, _ := os.ReadFile(path)
	return strings.TrimSpace(string(b))
}

func childGroups(root string) []string {
	ents, _ := os.ReadDir(root)
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, filepath.Join(root, e.Name()))
		}
	}
	return out
}

func hasFile(dirs []string, name string) bool {
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(d, name)); err == nil {
			return true
		}
	}
	return false
}

// probeGroup makes an empty child group with the memory and io controllers
// enabled, as runc does for a container's group, to see their files.
func probeGroup(root string, ctl []string) (string, bool) {
	var enable []string
	for _, c := range []string{"memory", "io"} {
		if slices.Contains(ctl, c) {
			enable = append(enable, "+"+c)
		}
	}
	if len(enable) == 0 {
		return "", false
	}
	if f, err := os.OpenFile(filepath.Join(root, "cgroup.subtree_control"), os.O_WRONLY, 0); err == nil {
		_, _ = f.WriteString(strings.Join(enable, " "))
		_ = f.Close()
	}
	dir := filepath.Join(root, "sax-probe")
	if err := os.Mkdir(dir, 0o755); err != nil && !os.IsExist(err) {
		return "", false
	}
	return dir, true
}
