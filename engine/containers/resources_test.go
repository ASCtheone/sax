package containers

import (
	"strings"
	"testing"

	"github.com/moby/moby/api/types/blkiodev"
	"github.com/moby/moby/api/types/container"
)

// machineCgroups is the sax machine's kernel: no io.weight on cgroup v2.
var machineCgroups = Cgroups{Memory: true, Swap: true, CPU: true, Cpuset: true, Pids: true, IO: true, Cpus: "0-3", Mems: "0", NumCPU: 4}

func ptr[T any](v T) *T { return &v }

func TestCheckResources(t *testing.T) {
	cases := []struct {
		name   string
		in     container.Resources
		update bool
		err    string
		warn   string
		check  func(container.Resources) bool
	}{
		{name: "empty"},
		{name: "min memory", in: container.Resources{Memory: 4 << 20}, err: "Minimum memory limit allowed is 6MB"},
		{name: "swap below memory", in: container.Resources{Memory: 64 << 20, MemorySwap: 32 << 20}, err: "Minimum memoryswap limit should be larger than memory limit, see usage"},
		{name: "swap without memory", in: container.Resources{MemorySwap: 64 << 20}, err: "You should always set the Memory limit when using Memoryswap limit, see usage"},
		{name: "swap without memory on update", in: container.Resources{MemorySwap: 64 << 20}, update: true},
		{name: "min reservation", in: container.Resources{MemoryReservation: 1 << 20}, err: "Minimum memory reservation allowed is 6MB"},
		{name: "memory below reservation", in: container.Resources{Memory: 16 << 20, MemoryReservation: 32 << 20}, err: "Minimum memory limit can not be less than memory reservation limit, see usage"},
		{name: "swappiness discarded", in: container.Resources{MemorySwappiness: ptr[int64](10)},
			warn:  "Your kernel does not support memory swappiness capabilities or the cgroup is not mounted. Memory swappiness discarded.",
			check: func(r container.Resources) bool { return r.MemorySwappiness == nil }},
		{name: "swappiness -1 is unset", in: container.Resources{MemorySwappiness: ptr[int64](-1)},
			check: func(r container.Resources) bool { return r.MemorySwappiness == nil }},
		{name: "oom kill disable discarded", in: container.Resources{OomKillDisable: ptr(true)},
			warn:  "Your kernel does not support OomKillDisable. OomKillDisable discarded.",
			check: func(r container.Resources) bool { return r.OomKillDisable == nil }},
		{name: "nano and period", in: container.Resources{NanoCPUs: 1e9, CPUPeriod: 50000}, err: "Conflicting options: Nano CPUs and CPU Period cannot both be set"},
		{name: "nano and quota", in: container.Resources{NanoCPUs: 1e9, CPUQuota: 50000}, err: "Conflicting options: Nano CPUs and CPU Quota cannot both be set"},
		{name: "too many cpus", in: container.Resources{NanoCPUs: 5e9}, err: "range of CPUs is from 0.01 to 4.00, as there are only 4 CPUs available"},
		{name: "period range", in: container.Resources{CPUPeriod: 500}, err: "CPU cfs period can not be less than 1ms (i.e. 1000) or larger than 1s (i.e. 1000000)"},
		{name: "quota min", in: container.Resources{CPUQuota: 500}, err: "CPU cfs quota can not be less than 1ms (i.e. 1000)"},
		{name: "cpu percent", in: container.Resources{CPUPercent: 50}, warn: "linux does not support CPU percent. Percent discarded.",
			check: func(r container.Resources) bool { return r.CPUPercent == 0 }},
		{name: "cpuset ok", in: container.Resources{CpusetCpus: "0-1,3", CpusetMems: "0"}},
		{name: "cpuset unavailable", in: container.Resources{CpusetCpus: "2-5"}, err: "Requested CPUs are not available - requested 2-5, available: 0-3"},
		{name: "cpuset invalid", in: container.Resources{CpusetCpus: "a"}, err: "Invalid value a for cpuset cpus"},
		{name: "mems unavailable", in: container.Resources{CpusetMems: "1"}, err: "Requested memory nodes are not available - requested 1, available: 0"},
		{name: "blkio weight discarded", in: container.Resources{BlkioWeight: 300},
			warn:  "Your kernel does not support Block I/O weight or the cgroup is not mounted. Weight discarded.",
			check: func(r container.Resources) bool { return r.BlkioWeight == 0 }},
		{name: "io maximum", in: container.Resources{IOMaximumIOps: 10}, err: "Invalid QoS settings: linux does not support Maximum IO Bandwidth or Maximum IO IOps"},
		{name: "realtime", in: container.Resources{CPURealtimePeriod: 1000}, err: "Your kernel does not support CPU real-time scheduler"},
		{name: "negative shares", in: container.Resources{CPUShares: -1}, err: "invalid CPU shares (-1): value must be a positive integer"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := c.in
			got, warns, err := checkResources(in, machineCgroups, c.update)
			if c.err != "" {
				if err == nil || !strings.HasPrefix(err.Error(), c.err) {
					t.Fatalf("err = %v, want %q", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.warn != "" && (len(warns) != 1 || warns[0] != c.warn) {
				t.Fatalf("warnings = %q", warns)
			}
			if c.warn == "" && len(warns) != 0 {
				t.Fatalf("unexpected warnings %q", warns)
			}
			if c.check != nil && !c.check(got) {
				t.Fatalf("result = %+v", got)
			}
		})
	}
	// the caller's value is never changed
	in := container.Resources{BlkioWeight: 300}
	_, _, _ = checkResources(in, machineCgroups, false)
	if in.BlkioWeight != 300 {
		t.Fatal("input mutated")
	}
	// with io.weight the weight is kept and its range checked
	cg := machineCgroups
	cg.IOWeight = true
	if _, _, err := checkResources(container.Resources{BlkioWeight: 5}, cg, false); err == nil || err.Error() != "Range of blkio weight is from 10 to 1000" {
		t.Fatalf("weight range = %v", err)
	}
	// no swap accounting: memory is limited without swap, as dockerd does
	cg = machineCgroups
	cg.Swap = false
	got, warns, err := checkResources(container.Resources{Memory: 64 << 20}, cg, false)
	if err != nil || got.MemorySwap != -1 || len(warns) != 1 ||
		warns[0] != "Your kernel does not support swap limit capabilities or the cgroup is not mounted. Memory limited without swap." {
		t.Fatalf("no swap = %+v %q %v", got, warns, err)
	}
	if got = defaultSwap(got); got.MemorySwap != -1 {
		t.Fatalf("default swap overrode -1: %d", got.MemorySwap)
	}
	// no memory controller: the soft limit goes too
	cg = machineCgroups
	cg.Memory = false
	got, warns, _ = checkResources(container.Resources{MemoryReservation: 32 << 20}, cg, false)
	if got.MemoryReservation != 0 || len(warns) != 1 ||
		warns[0] != "Your kernel does not support memory soft limit capabilities or the cgroup is not mounted. Limitation discarded." {
		t.Fatalf("no memory = %+v %q", got, warns)
	}
}

func TestLinuxResources(t *testing.T) {
	oldStat := statDevice
	statDevice = func(path string) (int64, int64, error) { return 254, 0, nil }
	t.Cleanup(func() { statDevice = oldStat })
	r, err := linuxResources(container.Resources{
		Memory: 64 << 20, MemorySwap: 128 << 20, MemoryReservation: 32 << 20,
		NanoCPUs: 1500000000, CPUShares: 512, CpusetCpus: "0-1", CpusetMems: "0",
		PidsLimit:          ptr[int64](50),
		BlkioDeviceReadBps: []*blkiodev.ThrottleDevice{{Path: "/dev/vda", Rate: 1 << 20}},
	})
	if err != nil {
		t.Fatal(err)
	}
	m, c := r.Memory, r.CPU
	if *m.Limit != 64<<20 || *m.Swap != 128<<20 || *m.Reservation != 32<<20 {
		t.Fatalf("memory = %+v", m)
	}
	if *c.Period != 100000 || *c.Quota != 150000 || *c.Shares != 512 || c.Cpus != "0-1" || c.Mems != "0" {
		t.Fatalf("cpu = %+v", c)
	}
	if *r.Pids.Limit != 50 {
		t.Fatalf("pids = %+v", r.Pids)
	}
	if d := r.BlockIO.ThrottleReadBpsDevice; len(d) != 1 || d[0].Major != 254 || d[0].Rate != 1<<20 {
		t.Fatalf("blkio = %+v", r.BlockIO)
	}
	if r, _ := linuxResources(container.Resources{PidsLimit: ptr[int64](0)}); *r.Pids.Limit != -1 {
		t.Fatal("pids 0 must be unlimited (-1)")
	}
	if r, _ := linuxResources(container.Resources{CPUPeriod: 50000, CPUQuota: 25000}); *r.CPU.Period != 50000 || *r.CPU.Quota != 25000 {
		t.Fatalf("period/quota = %+v", r.CPU)
	}
	if r, _ := linuxResources(container.Resources{}); r != nil {
		t.Fatalf("empty = %+v", r)
	}
}

func TestMergeUpdate(t *testing.T) {
	cur := container.HostConfig{Resources: container.Resources{Memory: 64 << 20, MemorySwap: 128 << 20, NanoCPUs: 1e9}}
	cases := []struct {
		name string
		cur  container.HostConfig
		upd  container.UpdateConfig
		err  string
		ok   func(container.HostConfig) bool
	}{
		{name: "memory within swap", cur: cur, upd: container.UpdateConfig{Resources: container.Resources{Memory: 100 << 20}},
			ok: func(h container.HostConfig) bool {
				return h.Memory == 100<<20 && h.MemorySwap == 128<<20 && h.NanoCPUs == 1e9
			}},
		{name: "memory over swap", cur: cur, upd: container.UpdateConfig{Resources: container.Resources{Memory: 200 << 20}},
			err: "Memory limit should be smaller than already set memoryswap limit, update the memoryswap at the same time"},
		{name: "memory and swap", cur: cur, upd: container.UpdateConfig{Resources: container.Resources{Memory: 200 << 20, MemorySwap: -1}},
			ok: func(h container.HostConfig) bool { return h.Memory == 200<<20 && h.MemorySwap == -1 }},
		{name: "period after nano", cur: cur, upd: container.UpdateConfig{Resources: container.Resources{CPUPeriod: 50000}},
			err: "Conflicting options: CPU Period cannot be updated as NanoCPUs has already been set"},
		{name: "nano after quota", cur: container.HostConfig{Resources: container.Resources{CPUQuota: 5000}}, upd: container.UpdateConfig{Resources: container.Resources{NanoCPUs: 1e9}},
			err: "Conflicting options: Nano CPUs cannot be updated as CPU Quota has already been set"},
		{name: "pids and restart", cur: cur, upd: container.UpdateConfig{Resources: container.Resources{PidsLimit: ptr[int64](10)}, RestartPolicy: container.RestartPolicy{Name: "always"}},
			ok: func(h container.HostConfig) bool { return *h.PidsLimit == 10 && h.RestartPolicy.Name == "always" }},
		{name: "restart with auto remove", cur: container.HostConfig{AutoRemove: true}, upd: container.UpdateConfig{RestartPolicy: container.RestartPolicy{Name: "always"}},
			err: "Restart policy cannot be updated because AutoRemove is enabled for the container"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := mergeUpdate(c.cur, c.upd)
			if c.err != "" {
				if err == nil || err.Error() != c.err {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil || !c.ok(got) {
				t.Fatalf("merged = %+v %v", got.Resources, err)
			}
		})
	}
	if cur.Memory != 64<<20 {
		t.Fatal("current config mutated")
	}
}
