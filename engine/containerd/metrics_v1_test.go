package containerd

import (
	"testing"

	v1 "github.com/containerd/cgroups/v3/cgroup1/stats"
	"github.com/containerd/typeurl/v2"
)

// Kata Containers' shim reports cgroup v1 figures from inside its VM.
func TestDecodeMetricsV1(t *testing.T) {
	a, err := typeurl.MarshalAny(&v1.Metrics{
		Pids:   &v1.PidsStat{Current: 3, Limit: 100},
		CPU:    &v1.CPUStat{Usage: &v1.CPUUsage{Total: 900, Kernel: 300, User: 600, PerCPU: []uint64{450, 450}}, Throttling: &v1.Throttle{Periods: 2}},
		Memory: &v1.MemoryStat{Cache: 10, RSS: 20, TotalInactiveFile: 5, Usage: &v1.MemoryEntry{Usage: 4096, Max: 8192, Limit: 1 << 28, Failcnt: 1}},
		Blkio:  &v1.BlkIOStat{IoServiceBytesRecursive: []*v1.BlkIOEntry{{Op: "Read", Major: 254, Value: 512}}},
		Network: []*v1.NetworkStat{
			{Name: "lo", RxBytes: 1},
			{Name: "eth0", RxBytes: 100, TxBytes: 200, RxPackets: 3},
			nil,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := decodeMetrics(a)
	if err != nil {
		t.Fatal(err)
	}
	if s.PidsStats.Current != 3 || s.CPUStats.CPUUsage.TotalUsage != 900 || s.CPUStats.CPUUsage.UsageInUsermode != 600 ||
		len(s.CPUStats.CPUUsage.PercpuUsage) != 2 || s.CPUStats.ThrottlingData.Periods != 2 {
		t.Fatalf("cpu/pids = %+v %+v", s.CPUStats, s.PidsStats)
	}
	if s.MemoryStats.Usage != 4096 || s.MemoryStats.MaxUsage != 8192 || s.MemoryStats.Limit != 1<<28 || s.MemoryStats.Stats["total_inactive_file"] != 5 {
		t.Fatalf("memory = %+v", s.MemoryStats)
	}
	if b := s.BlkioStats.IoServiceBytesRecursive; len(b) != 1 || b[0].Op != "Read" || b[0].Value != 512 {
		t.Fatalf("blkio = %+v", b)
	}
	if len(s.Networks) != 1 || s.Networks["eth0"].TxBytes != 200 || s.Networks["eth0"].RxPackets != 3 {
		t.Fatalf("networks = %+v", s.Networks)
	}
	if empty := statsFromV1(&v1.Metrics{}); empty.Networks != nil || empty.MemoryStats.Usage != 0 {
		t.Fatalf("empty = %+v", empty)
	}
}

func TestOOMKillsV1(t *testing.T) {
	kill, _ := typeurl.MarshalAny(&v1.Metrics{MemoryOomControl: &v1.MemoryOomControl{OomKill: 1}})
	none, _ := typeurl.MarshalAny(&v1.Metrics{MemoryOomControl: &v1.MemoryOomControl{UnderOom: 1}})
	if !oomKills(kill) || oomKills(none) {
		t.Fatal("v1 OOM kills")
	}
}
