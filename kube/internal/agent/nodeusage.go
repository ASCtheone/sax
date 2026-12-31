package agent

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// NodeUsage is the node's resource usage at Time, as kubelet reports it
// for the node's root cgroup: CPU time so far and the memory working set.
type NodeUsage struct {
	CPU        time.Duration
	WorkingSet uint64 // bytes
	Time       time.Time
}

// errNoNodeUsage is a system whose node figures the agent can't read.
var errNoNodeUsage = errors.New("node usage: not supported on this system")

// userHZ is /proc/stat's tick: 100 a second on every Linux kubelet runs on.
const userHZ = 100

// parseProcStatCPU is the CPU time /proc/stat's first line counts as
// busy: all but idle and iowait. guest time is in user already.
func parseProcStatCPU(data []byte) (time.Duration, error) {
	line, _, _ := bytes.Cut(data, []byte("\n"))
	f := strings.Fields(string(line))
	if len(f) < 8 || f[0] != "cpu" {
		return 0, fmt.Errorf("/proc/stat: no cpu line")
	}
	var busy uint64
	for i, v := range f[1:] {
		if i >= 8 { // guest and guest_nice: counted in user and nice
			break
		}
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("/proc/stat: %w", err)
		}
		if i != 3 && i != 4 { // idle, iowait
			busy += n
		}
	}
	return time.Duration(busy) * time.Second / userHZ, nil
}

// parseMeminfoWorkingSet is the node's memory working set from
// /proc/meminfo: what is in use (total less free) less the inactive file
// pages, as cadvisor counts the root cgroup's.
func parseMeminfoWorkingSet(data []byte) (uint64, error) {
	kb := map[string]uint64{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		if n, err := strconv.ParseUint(f[0], 10, 64); err == nil {
			kb[name] = n
		}
	}
	total, ok := kb["MemTotal"]
	if !ok {
		return 0, fmt.Errorf("/proc/meminfo: no MemTotal")
	}
	used := total - min(total, kb["MemFree"])
	used -= min(used, kb["Inactive(file)"])
	return used * 1024, nil
}
