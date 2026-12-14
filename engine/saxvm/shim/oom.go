package shim

import cgstats "github.com/containerd/cgroups/v3/cgroup2/stats"

// withOOM records the guest's OOM kills in m: the VMM's own cgroup never
// sees them.
func withOOM(m *cgstats.Metrics, kills uint64) *cgstats.Metrics {
	if kills == 0 {
		return m
	}
	if m.MemoryEvents == nil {
		m.MemoryEvents = &cgstats.MemoryEvents{}
	}
	m.MemoryEvents.OomKill = max(m.MemoryEvents.OomKill, kills)
	m.MemoryEvents.Oom = max(m.MemoryEvents.Oom, kills)
	return m
}
