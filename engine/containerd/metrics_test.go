package containerd

import (
	"math"
	"testing"

	v2 "github.com/containerd/cgroups/v3/cgroup2/stats"
	"github.com/containerd/typeurl/v2"
)

func TestStatsFromV2(t *testing.T) {
	m := &v2.Metrics{
		CPU:          &v2.CPUStat{UsageUsec: 5, UserUsec: 3, SystemUsec: 2, NrPeriods: 7, NrThrottled: 1, ThrottledUsec: 4},
		Memory:       &v2.MemoryStat{Usage: 900, UsageLimit: math.MaxUint64, InactiveFile: 100, Anon: 600, File: 300},
		MemoryEvents: &v2.MemoryEvents{Oom: 2},
		Pids:         &v2.PidsStat{Current: 3, Limit: 50},
		Io:           &v2.IOStat{Usage: []*v2.IOEntry{{Major: 254, Minor: 0, Rbytes: 4096, Wbytes: 8192}}},
	}
	s := statsFromV2(m)
	c := s.CPUStats
	if c.CPUUsage.TotalUsage != 5000 || c.CPUUsage.UsageInUsermode != 3000 || c.CPUUsage.UsageInKernelmode != 2000 ||
		c.ThrottlingData.Periods != 7 || c.ThrottlingData.ThrottledPeriods != 1 || c.ThrottlingData.ThrottledTime != 4000 {
		t.Fatalf("cpu = %+v", c)
	}
	mem := s.MemoryStats
	if mem.Usage != 900 || mem.Limit != math.MaxUint64 || mem.Failcnt != 2 ||
		mem.Stats["inactive_file"] != 100 || mem.Stats["anon"] != 600 || mem.Stats["file"] != 300 {
		t.Fatalf("memory = %+v", mem)
	}
	if s.PidsStats.Current != 3 || s.PidsStats.Limit != 50 {
		t.Fatalf("pids = %+v", s.PidsStats)
	}
	io := s.BlkioStats.IoServiceBytesRecursive
	if len(io) != 2 || io[0].Op != "read" || io[0].Value != 4096 || io[1].Op != "write" || io[1].Value != 8192 || io[1].Major != 254 {
		t.Fatalf("blkio = %+v", io)
	}
	if empty := statsFromV2(&v2.Metrics{}); empty.MemoryStats.Stats != nil || empty.BlkioStats.IoServiceBytesRecursive != nil {
		t.Fatalf("empty = %+v", empty)
	}
}

func TestDecodeMetrics(t *testing.T) {
	a, err := typeurl.MarshalAny(&v2.Metrics{Pids: &v2.PidsStat{Current: 4}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := decodeMetrics(a)
	if err != nil || s.PidsStats.Current != 4 {
		t.Fatalf("decode = %+v %v", s, err)
	}
	other, _ := typeurl.MarshalAny(&v2.PidsStat{Current: 1})
	if _, err := decodeMetrics(other); err == nil {
		t.Fatal("cgroup v1 or other metrics accepted")
	}
}

func TestOOMKills(t *testing.T) {
	cases := []struct {
		m    *v2.Metrics
		want bool
	}{
		{&v2.Metrics{MemoryEvents: &v2.MemoryEvents{OomKill: 1}}, true},
		{&v2.Metrics{MemoryEvents: &v2.MemoryEvents{Oom: 3}}, false}, // hit the limit, nothing killed
		{&v2.Metrics{}, false},
	}
	for _, c := range cases {
		a, _ := typeurl.MarshalAny(c.m)
		if got := oomKills(a); got != c.want {
			t.Errorf("%+v = %t", c.m.MemoryEvents, got)
		}
	}
	other, _ := typeurl.MarshalAny(&v2.PidsStat{})
	if oomKills(other) {
		t.Error("other metrics read as an OOM kill")
	}
}
