package containerd

import (
	"context"
	"fmt"
	"time"

	v1 "github.com/containerd/cgroups/v3/cgroup1/stats"
	v2 "github.com/containerd/cgroups/v3/cgroup2/stats"
	"github.com/containerd/typeurl/v2"
	"github.com/moby/moby/api/types/container"
)

// metricsTimeout bounds one metrics call, so a stuck containerd cannot
// hold a stats stream after its client left.
const metricsTimeout = 5 * time.Second

// Metrics is the task's cgroup v2 figures (the machine mounts only v2).
func (w *task) Metrics(ctx context.Context) (container.StatsResponse, error) {
	t, err := w.whole()
	if err != nil {
		return container.StatsResponse{}, err
	}
	ctx, cancel := context.WithTimeout(w.ctx(ctx), metricsTimeout)
	defer cancel()
	m, err := t.Metrics(ctx)
	if err != nil {
		return container.StatsResponse{}, err
	}
	return decodeMetrics(m.Data)
}

func decodeMetrics(data typeurl.Any) (container.StatsResponse, error) {
	v, err := typeurl.UnmarshalAny(data)
	if err != nil {
		return container.StatsResponse{}, fmt.Errorf("decode metrics: %w", err)
	}
	switch m := v.(type) {
	case *v2.Metrics:
		return statsFromV2(m), nil
	case *v1.Metrics: // Kata Containers' shim
		return statsFromV1(m), nil
	}
	return container.StatsResponse{}, fmt.Errorf("unexpected metrics type %T", v)
}

// statsFromV2 is dockerd's statsV2: CPU in nanoseconds, memory.stat
// under v2's names, block I/O as read and write bytes per device.
func statsFromV2(m *v2.Metrics) container.StatsResponse {
	var s container.StatsResponse
	if m.Io != nil {
		var isbr []container.BlkioStatEntry
		for _, e := range m.Io.Usage {
			isbr = append(isbr,
				container.BlkioStatEntry{Major: e.Major, Minor: e.Minor, Op: "read", Value: e.Rbytes},
				container.BlkioStatEntry{Major: e.Major, Minor: e.Minor, Op: "write", Value: e.Wbytes},
			)
		}
		s.BlkioStats = container.BlkioStats{IoServiceBytesRecursive: isbr}
	}
	if c := m.CPU; c != nil {
		s.CPUStats = container.CPUStats{
			CPUUsage: container.CPUUsage{
				TotalUsage:        c.UsageUsec * 1000,
				UsageInKernelmode: c.SystemUsec * 1000,
				UsageInUsermode:   c.UserUsec * 1000,
			},
			ThrottlingData: container.ThrottlingData{
				Periods:          c.NrPeriods,
				ThrottledPeriods: c.NrThrottled,
				ThrottledTime:    c.ThrottledUsec * 1000,
			},
		}
	}
	if mem := m.Memory; mem != nil {
		s.MemoryStats = container.MemoryStats{Usage: mem.Usage, Limit: mem.UsageLimit, Stats: memoryStat(mem)}
		if m.MemoryEvents != nil { // memory.events "oom", as dockerd
			s.MemoryStats.Failcnt = m.MemoryEvents.Oom
		}
	}
	if m.Pids != nil {
		s.PidsStats = container.PidsStats{Current: m.Pids.Current, Limit: m.Pids.Limit}
	}
	return s
}

func memoryStat(m *v2.MemoryStat) map[string]uint64 {
	return map[string]uint64{
		"anon":                   m.Anon,
		"file":                   m.File,
		"kernel_stack":           m.KernelStack,
		"slab":                   m.Slab,
		"sock":                   m.Sock,
		"shmem":                  m.Shmem,
		"file_mapped":            m.FileMapped,
		"file_dirty":             m.FileDirty,
		"file_writeback":         m.FileWriteback,
		"anon_thp":               m.AnonThp,
		"inactive_anon":          m.InactiveAnon,
		"active_anon":            m.ActiveAnon,
		"inactive_file":          m.InactiveFile,
		"active_file":            m.ActiveFile,
		"unevictable":            m.Unevictable,
		"slab_reclaimable":       m.SlabReclaimable,
		"slab_unreclaimable":     m.SlabUnreclaimable,
		"pgfault":                m.Pgfault,
		"pgmajfault":             m.Pgmajfault,
		"workingset_refault":     m.WorkingsetRefault,
		"workingset_activate":    m.WorkingsetActivate,
		"workingset_nodereclaim": m.WorkingsetNodereclaim,
		"pgrefill":               m.Pgrefill,
		"pgscan":                 m.Pgscan,
		"pgsteal":                m.Pgsteal,
		"pgactivate":             m.Pgactivate,
		"pgdeactivate":           m.Pgdeactivate,
		"pglazyfree":             m.Pglazyfree,
		"pglazyfreed":            m.Pglazyfreed,
		"thp_fault_alloc":        m.ThpFaultAlloc,
		"thp_collapse_alloc":     m.ThpCollapseAlloc,
	}
}

// oomKilled reports whether the kernel's OOM killer killed a process of
// the stopped container (memory.events oom_kill), read before the task
// and its cgroup are deleted. An exec process has no cgroup of its own.
// dockerd also reports a kill the container survives, when it happens;
// here it shows only once the container exits.
func (w *task) oomKilled(ctx context.Context) bool {
	t, err := w.whole()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(w.ctx(ctx), metricsTimeout)
	defer cancel()
	m, err := t.Metrics(ctx)
	if err != nil {
		return false
	}
	return oomKills(m.Data)
}

func oomKills(data typeurl.Any) bool {
	v, err := typeurl.UnmarshalAny(data)
	if err != nil {
		return false
	}
	switch m := v.(type) {
	case *v2.Metrics:
		return m.MemoryEvents != nil && m.MemoryEvents.OomKill > 0
	case *v1.Metrics:
		return m.MemoryOomControl != nil && m.MemoryOomControl.OomKill > 0
	}
	return false
}
