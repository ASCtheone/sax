package containerd

import (
	v1 "github.com/containerd/cgroups/v3/cgroup1/stats"
	"github.com/moby/moby/api/types/container"
)

// statsFromV1 is dockerd's statsV1, for shims that report cgroup v1
// figures: Kata Containers does, measured in its VM, with the VM's
// network interfaces too.
func statsFromV1(m *v1.Metrics) container.StatsResponse {
	var s container.StatsResponse
	if b := m.Blkio; b != nil {
		s.BlkioStats = container.BlkioStats{
			IoServiceBytesRecursive: blkioEntries(b.IoServiceBytesRecursive),
			IoServicedRecursive:     blkioEntries(b.IoServicedRecursive),
			IoQueuedRecursive:       blkioEntries(b.IoQueuedRecursive),
			IoServiceTimeRecursive:  blkioEntries(b.IoServiceTimeRecursive),
			IoWaitTimeRecursive:     blkioEntries(b.IoWaitTimeRecursive),
			IoMergedRecursive:       blkioEntries(b.IoMergedRecursive),
			IoTimeRecursive:         blkioEntries(b.IoTimeRecursive),
			SectorsRecursive:        blkioEntries(b.SectorsRecursive),
		}
	}
	if c := m.CPU; c != nil && c.Usage != nil {
		s.CPUStats.CPUUsage = container.CPUUsage{
			TotalUsage: c.Usage.Total, PercpuUsage: c.Usage.PerCPU,
			UsageInKernelmode: c.Usage.Kernel, UsageInUsermode: c.Usage.User,
		}
		if t := c.Throttling; t != nil {
			s.CPUStats.ThrottlingData = container.ThrottlingData{Periods: t.Periods, ThrottledPeriods: t.ThrottledPeriods, ThrottledTime: t.ThrottledTime}
		}
	}
	if mem := m.Memory; mem != nil {
		s.MemoryStats.Stats = map[string]uint64{
			"cache": mem.Cache, "rss": mem.RSS, "mapped_file": mem.MappedFile, "dirty": mem.Dirty, "writeback": mem.Writeback,
			"pgfault": mem.PgFault, "pgmajfault": mem.PgMajFault, "inactive_anon": mem.InactiveAnon, "active_anon": mem.ActiveAnon,
			"inactive_file": mem.InactiveFile, "active_file": mem.ActiveFile, "unevictable": mem.Unevictable,
			"total_inactive_file": mem.TotalInactiveFile, "hierarchical_memory_limit": mem.HierarchicalMemoryLimit,
		}
		if u := mem.Usage; u != nil {
			s.MemoryStats.Usage, s.MemoryStats.MaxUsage, s.MemoryStats.Limit, s.MemoryStats.Failcnt = u.Usage, u.Max, u.Limit, u.Failcnt
		}
	}
	if m.Pids != nil {
		s.PidsStats = container.PidsStats{Current: m.Pids.Current, Limit: m.Pids.Limit}
	}
	for _, n := range m.Network {
		if n == nil || n.Name == "" || n.Name == "lo" {
			continue
		}
		if s.Networks == nil {
			s.Networks = map[string]container.NetworkStats{}
		}
		s.Networks[n.Name] = container.NetworkStats{
			RxBytes: n.RxBytes, RxPackets: n.RxPackets, RxErrors: n.RxErrors, RxDropped: n.RxDropped,
			TxBytes: n.TxBytes, TxPackets: n.TxPackets, TxErrors: n.TxErrors, TxDropped: n.TxDropped,
		}
	}
	return s
}

func blkioEntries(in []*v1.BlkIOEntry) []container.BlkioStatEntry {
	var out []container.BlkioStatEntry
	for _, e := range in {
		if e != nil {
			out = append(out, container.BlkioStatEntry{Major: e.Major, Minor: e.Minor, Op: e.Op, Value: e.Value})
		}
	}
	return out
}
