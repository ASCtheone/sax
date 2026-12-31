package agent

import (
	"os"
	"time"
)

// readNodeUsage reads the node's usage from /proc.
func readNodeUsage(now time.Time) (NodeUsage, error) {
	stat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return NodeUsage{}, err
	}
	cpu, err := parseProcStatCPU(stat)
	if err != nil {
		return NodeUsage{}, err
	}
	mem, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return NodeUsage{}, err
	}
	ws, err := parseMeminfoWorkingSet(mem)
	if err != nil {
		return NodeUsage{}, err
	}
	return NodeUsage{CPU: cpu, WorkingSet: ws, Time: now}, nil
}
