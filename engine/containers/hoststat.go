package containers

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/container"
)

// readProc reads a file under the machine's /proc, where the engine runs.
// A variable for tests.
var readProc = func(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join("/proc", name))
}

// clockTicks is USER_HZ, the unit of /proc/stat (100 on Linux, as
// dockerd assumes too).
const clockTicks = 100

// parseProcStat returns the machine's CPU time in nanoseconds (user to
// softirq, dockerd's sum) and how many CPUs it has.
func parseProcStat(data []byte) (uint64, uint32, error) {
	var total uint64
	var cpus uint32
	found := false
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		switch {
		case len(f) == 0:
		case f[0] == "cpu":
			if len(f) < 8 {
				return 0, 0, errors.New("invalid /proc/stat cpu line")
			}
			for _, v := range f[1:8] {
				n, err := strconv.ParseUint(v, 10, 64)
				if err != nil {
					return 0, 0, fmt.Errorf("invalid /proc/stat cpu line: %w", err)
				}
				total += n
			}
			found = true
		case strings.HasPrefix(f[0], "cpu"):
			cpus++
		}
	}
	if !found {
		return 0, 0, errors.New("no cpu line in /proc/stat")
	}
	return total * (1_000_000_000 / clockTicks), cpus, nil
}

// parseMemTotal returns the machine's memory in bytes.
func parseMemTotal(data []byte) (uint64, error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 2 && f[0] == "MemTotal:" {
			kb, err := strconv.ParseUint(f[1], 10, 64)
			if err != nil {
				return 0, fmt.Errorf("invalid MemTotal: %w", err)
			}
			return kb * 1024, nil
		}
	}
	return 0, errors.New("no MemTotal in /proc/meminfo")
}

// parseNetDev reads /proc/<pid>/net/dev, the interfaces of the process's
// network namespace; loopback is left out, as dockerd does.
func parseNetDev(data []byte) (map[string]container.NetworkStats, error) {
	out := map[string]container.NetworkStats{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		name = strings.TrimSpace(name)
		if !ok || strings.Contains(name, "|") || name == "lo" {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 16 {
			return nil, fmt.Errorf("invalid /proc/net/dev row for %s", name)
		}
		var n [16]uint64
		for i := range n {
			v, err := strconv.ParseUint(f[i], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid /proc/net/dev row for %s: %w", name, err)
			}
			n[i] = v
		}
		out[name] = container.NetworkStats{
			RxBytes: n[0], RxPackets: n[1], RxErrors: n[2], RxDropped: n[3],
			TxBytes: n[8], TxPackets: n[9], TxErrors: n[10], TxDropped: n[11],
		}
	}
	return out, nil
}
