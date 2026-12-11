package containers

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/blkiodev"
	"github.com/moby/moby/api/types/container"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/errs"
)

// Resource limits work as dockerd's do on cgroup v2: the same checks and
// messages (daemon_unix.go verifyPlatformContainerResources), the same
// mapping to the OCI spec, and the same merge for docker update.

// Cgroups is what the machine's cgroup v2 tree offers, as dockerd's
// sysinfo reads it.
type Cgroups struct {
	Memory, CPU, Cpuset, Pids, IO bool
	Swap                          bool   // memory.swap.max: swap accounting
	IOWeight                      bool   // io.weight (blk-iocost); absent on the sax machine
	Cpus, Mems                    string // cpuset.cpus.effective, cpuset.mems.effective
	NumCPU                        int
}

const linuxMinMemory = 6291456 // dockerd's 6MB

// checkResources validates res like dockerd and returns it with what the
// kernel cannot do discarded, and the warnings saying so.
func checkResources(res container.Resources, cg Cgroups, update bool) (container.Resources, []string, error) {
	var warns []string
	warn := func(w string) { warns = append(warns, w) }
	if res.MemorySwappiness != nil && *res.MemorySwappiness == -1 {
		res.MemorySwappiness = nil
	}
	if err := checkMemory(&res, cg, update, warn); err != nil {
		return res, warns, err
	}
	if err := checkCPU(&res, cg, warn); err != nil {
		return res, warns, err
	}
	if res.PidsLimit != nil && !cg.Pids {
		if *res.PidsLimit > 0 {
			warn("Your kernel does not support PIDs limit capabilities or the cgroup is not mounted. PIDs limit discarded.")
		}
		res.PidsLimit = nil
	}
	return res, warns, checkIO(&res, cg, warn)
}

func checkMemory(res *container.Resources, cg Cgroups, update bool, warn func(string)) error {
	if res.Memory != 0 && res.Memory < linuxMinMemory {
		return errors.New("Minimum memory limit allowed is 6MB")
	}
	if res.Memory > 0 && !cg.Memory {
		warn("Your kernel does not support memory limit capabilities or the cgroup is not mounted. Limitation discarded.")
		res.Memory, res.MemorySwap = 0, -1
	}
	if res.Memory > 0 && res.MemorySwap != -1 && !cg.Swap {
		warn("Your kernel does not support swap limit capabilities or the cgroup is not mounted. Memory limited without swap.")
		res.MemorySwap = -1
	}
	if res.Memory > 0 && res.MemorySwap > 0 && res.MemorySwap < res.Memory {
		return errors.New("Minimum memoryswap limit should be larger than memory limit, see usage")
	}
	if res.Memory == 0 && res.MemorySwap > 0 && !update {
		return errors.New("You should always set the Memory limit when using Memoryswap limit, see usage")
	}
	if res.MemorySwappiness != nil { // no per-cgroup swappiness on cgroup v2
		warn("Your kernel does not support memory swappiness capabilities or the cgroup is not mounted. Memory swappiness discarded.")
		res.MemorySwappiness = nil
	}
	if res.MemoryReservation > 0 && !cg.Memory {
		warn("Your kernel does not support memory soft limit capabilities or the cgroup is not mounted. Limitation discarded.")
		res.MemoryReservation = 0
	}
	if res.MemoryReservation > 0 && res.MemoryReservation < linuxMinMemory {
		return errors.New("Minimum memory reservation allowed is 6MB")
	}
	if res.Memory > 0 && res.MemoryReservation > 0 && res.Memory < res.MemoryReservation {
		return errors.New("Minimum memory limit can not be less than memory reservation limit, see usage")
	}
	if res.OomKillDisable != nil { // nor an OOM-killer switch
		if *res.OomKillDisable {
			warn("Your kernel does not support OomKillDisable. OomKillDisable discarded.")
		}
		res.OomKillDisable = nil
	}
	return nil
}

func checkCPU(res *container.Resources, cg Cgroups, warn func(string)) error {
	if res.CPUShares < 0 {
		return fmt.Errorf("invalid CPU shares (%d): value must be a positive integer", res.CPUShares)
	}
	if res.NanoCPUs > 0 && res.CPUPeriod > 0 {
		return errors.New("Conflicting options: Nano CPUs and CPU Period cannot both be set")
	}
	if res.NanoCPUs > 0 && res.CPUQuota > 0 {
		return errors.New("Conflicting options: Nano CPUs and CPU Quota cannot both be set")
	}
	if res.NanoCPUs > 0 && !cg.CPU {
		return errors.New("NanoCPUs can not be set, as your kernel does not support CPU CFS scheduler or the cgroup is not mounted")
	}
	if res.NanoCPUs != 0 && (res.NanoCPUs < 0 || res.NanoCPUs > int64(cg.NumCPU)*1e9) {
		return fmt.Errorf("range of CPUs is from 0.01 to %[1]d.00, as there are only %[1]d CPUs available", cg.NumCPU)
	}
	if res.CPUShares > 0 && !cg.CPU {
		warn("Your kernel does not support CPU shares or the cgroup is not mounted. Shares discarded.")
		res.CPUShares = 0
	}
	if (res.CPUPeriod != 0 || res.CPUQuota != 0) && !cg.CPU {
		warn("Your kernel does not support CPU CFS scheduler. CPU period/quota discarded.")
		res.CPUPeriod, res.CPUQuota = 0, 0
	}
	if res.CPUPeriod != 0 && (res.CPUPeriod < 1000 || res.CPUPeriod > 1000000) {
		return errors.New("CPU cfs period can not be less than 1ms (i.e. 1000) or larger than 1s (i.e. 1000000)")
	}
	if res.CPUQuota > 0 && res.CPUQuota < 1000 {
		return errors.New("CPU cfs quota can not be less than 1ms (i.e. 1000)")
	}
	if res.CPURealtimePeriod != 0 || res.CPURealtimeRuntime != 0 { // cgroup v2 has no RT group scheduling
		return errors.New("Your kernel does not support CPU real-time scheduler")
	}
	if res.CPUPercent > 0 {
		warn("linux does not support CPU percent. Percent discarded.")
		res.CPUPercent = 0
	}
	return checkCpuset(res, cg, warn)
}

func checkCpuset(res *container.Resources, cg Cgroups, warn func(string)) error {
	if (res.CpusetCpus != "" || res.CpusetMems != "") && !cg.Cpuset {
		warn("Your kernel does not support cpuset or the cgroup is not mounted. Cpuset discarded.")
		res.CpusetCpus, res.CpusetMems = "", ""
	}
	for _, c := range []struct{ asked, avail, kind, what string }{
		{res.CpusetCpus, cg.Cpus, "cpus", "CPUs"},
		{res.CpusetMems, cg.Mems, "mems", "memory nodes"},
	} {
		if c.asked == "" {
			continue
		}
		ok, err := subsetOf(c.asked, c.avail)
		if err != nil {
			return fmt.Errorf("Invalid value %s for cpuset %s: %w", c.asked, c.kind, err)
		}
		if !ok {
			return fmt.Errorf("Requested %s are not available - requested %s, available: %s", c.what, c.asked, c.avail)
		}
	}
	return nil
}

func checkIO(res *container.Resources, cg Cgroups, warn func(string)) error {
	if res.BlkioWeight > 0 && !cg.IOWeight {
		warn("Your kernel does not support Block I/O weight or the cgroup is not mounted. Weight discarded.")
		res.BlkioWeight = 0
	}
	if res.BlkioWeight > 0 && (res.BlkioWeight < 10 || res.BlkioWeight > 1000) {
		return errors.New("Range of blkio weight is from 10 to 1000")
	}
	if res.IOMaximumBandwidth != 0 || res.IOMaximumIOps != 0 {
		return errors.New("Invalid QoS settings: linux does not support Maximum IO Bandwidth or Maximum IO IOps")
	}
	if len(res.BlkioWeightDevice) > 0 && !cg.IOWeight {
		warn("Your kernel does not support Block I/O weight_device or the cgroup is not mounted. Weight-device discarded.")
		res.BlkioWeightDevice = nil
	}
	if !cg.IO {
		for _, d := range []struct {
			devs *[]*blkiodev.ThrottleDevice
			msg  string
		}{
			{&res.BlkioDeviceReadBps, "Your kernel does not support BPS Block I/O read limit or the cgroup is not mounted. Block I/O BPS read limit discarded."},
			{&res.BlkioDeviceWriteBps, "Your kernel does not support BPS Block I/O write limit or the cgroup is not mounted. Block I/O BPS write limit discarded."},
			{&res.BlkioDeviceReadIOps, "Your kernel does not support IOPS Block read limit or the cgroup is not mounted. Block I/O IOPS read limit discarded."},
			{&res.BlkioDeviceWriteIOps, "Your kernel does not support IOPS Block write limit or the cgroup is not mounted. Block I/O IOPS write limit discarded."},
		} {
			if len(*d.devs) > 0 {
				warn(d.msg)
				*d.devs = nil
			}
		}
	}
	return nil
}

// subsetOf reports whether the cpuset list asked ("0-2,4") is within avail.
func subsetOf(asked, avail string) (bool, error) {
	a, err := parseCpuset(asked)
	if err != nil {
		return false, err
	}
	have, err := parseCpuset(avail)
	if err != nil {
		return false, err
	}
	for n := range a {
		if !have[n] {
			return false, nil
		}
	}
	return true, nil
}

func parseCpuset(s string) (map[int]bool, error) {
	out := map[int]bool{}
	if s == "" {
		return out, nil
	}
	for _, part := range strings.Split(s, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil || a < 0 {
			return nil, fmt.Errorf("invalid format: %s", s)
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a {
				return nil, fmt.Errorf("invalid format: %s", s)
			}
		}
		for n := a; n <= b; n++ {
			out[n] = true
		}
	}
	return out, nil
}

// defaultSwap is dockerd's create-time default: swap twice the memory.
func defaultSwap(res container.Resources) container.Resources {
	if res.Memory > 0 && res.MemorySwap == 0 {
		res.MemorySwap = res.Memory * 2
	}
	return res
}

// statDevice returns a device file's major and minor numbers. A variable
// for tests.
var statDevice = deviceNumbers

// linuxResources maps res to the OCI spec as dockerd does; nil if none.
func linuxResources(res container.Resources) (*specs.LinuxResources, error) {
	var out specs.LinuxResources
	var mem specs.LinuxMemory
	if res.Memory > 0 {
		mem.Limit = &res.Memory
	}
	if res.MemoryReservation > 0 {
		mem.Reservation = &res.MemoryReservation
	}
	if res.MemorySwap > 0 {
		mem.Swap = &res.MemorySwap
	}
	if mem != (specs.LinuxMemory{}) {
		out.Memory = &mem
	}
	cpu := specs.LinuxCPU{Cpus: res.CpusetCpus, Mems: res.CpusetMems}
	if res.CPUShares > 0 {
		shares := uint64(res.CPUShares)
		cpu.Shares = &shares
	}
	if res.NanoCPUs > 0 {
		period := uint64(100 * time.Millisecond / time.Microsecond)
		quota := res.NanoCPUs * int64(period) / 1e9
		cpu.Period, cpu.Quota = &period, &quota
	}
	if res.CPUPeriod != 0 {
		period := uint64(res.CPUPeriod)
		cpu.Period = &period
	}
	if res.CPUQuota != 0 {
		quota := res.CPUQuota
		cpu.Quota = &quota
	}
	if cpu != (specs.LinuxCPU{}) {
		out.CPU = &cpu
	}
	if res.PidsLimit != nil {
		limit := *res.PidsLimit
		if limit <= 0 {
			limit = -1
		}
		out.Pids = &specs.LinuxPids{Limit: &limit}
	}
	io, err := blockIO(res)
	if err != nil {
		return nil, err
	}
	out.BlockIO = io
	if out.Memory == nil && out.CPU == nil && out.Pids == nil && out.BlockIO == nil {
		return nil, nil
	}
	return &out, nil
}

func blockIO(res container.Resources) (*specs.LinuxBlockIO, error) {
	var io specs.LinuxBlockIO
	if res.BlkioWeight > 0 {
		io.Weight = &res.BlkioWeight
	}
	for _, d := range res.BlkioWeightDevice {
		major, minor, err := statDevice(d.Path)
		if err != nil {
			return nil, err
		}
		w := d.Weight
		wd := specs.LinuxWeightDevice{Weight: &w}
		wd.Major, wd.Minor = major, minor
		io.WeightDevice = append(io.WeightDevice, wd)
	}
	var err error
	for _, t := range []struct {
		in  []*blkiodev.ThrottleDevice
		out *[]specs.LinuxThrottleDevice
	}{
		{res.BlkioDeviceReadBps, &io.ThrottleReadBpsDevice},
		{res.BlkioDeviceWriteBps, &io.ThrottleWriteBpsDevice},
		{res.BlkioDeviceReadIOps, &io.ThrottleReadIOPSDevice},
		{res.BlkioDeviceWriteIOps, &io.ThrottleWriteIOPSDevice},
	} {
		if *t.out, err = throttles(t.in); err != nil {
			return nil, err
		}
	}
	if io.Weight == nil && io.WeightDevice == nil && io.ThrottleReadBpsDevice == nil && io.ThrottleWriteBpsDevice == nil &&
		io.ThrottleReadIOPSDevice == nil && io.ThrottleWriteIOPSDevice == nil {
		return nil, nil
	}
	return &io, nil
}

func throttles(devs []*blkiodev.ThrottleDevice) ([]specs.LinuxThrottleDevice, error) {
	var out []specs.LinuxThrottleDevice
	for _, d := range devs {
		major, minor, err := statDevice(d.Path)
		if err != nil {
			return nil, err
		}
		td := specs.LinuxThrottleDevice{Rate: d.Rate}
		td.Major, td.Minor = major, minor
		out = append(out, td)
	}
	return out, nil
}

// mergeUpdate is dockerd's UpdateContainer: the update's set fields
// replace the container's, with its conflict checks. cur is not changed.
func mergeUpdate(cur container.HostConfig, upd container.UpdateConfig) (container.HostConfig, error) {
	n, c := upd.Resources, cur.Resources
	switch {
	case n.NanoCPUs > 0 && c.CPUPeriod > 0:
		return cur, errs.Conflict("Conflicting options: Nano CPUs cannot be updated as CPU Period has already been set")
	case n.NanoCPUs > 0 && c.CPUQuota > 0:
		return cur, errs.Conflict("Conflicting options: Nano CPUs cannot be updated as CPU Quota has already been set")
	case n.CPUPeriod > 0 && c.NanoCPUs > 0:
		return cur, errs.Conflict("Conflicting options: CPU Period cannot be updated as NanoCPUs has already been set")
	case n.CPUQuota > 0 && c.NanoCPUs > 0:
		return cur, errs.Conflict("Conflicting options: CPU Quota cannot be updated as NanoCPUs has already been set")
	case n.Memory != 0 && n.Memory > c.MemorySwap && n.MemorySwap == 0:
		return cur, errs.Conflict("Memory limit should be smaller than already set memoryswap limit, update the memoryswap at the same time")
	}
	setIf(&c.BlkioWeight, n.BlkioWeight)
	setIf(&c.CPUShares, n.CPUShares)
	setIf(&c.NanoCPUs, n.NanoCPUs)
	setIf(&c.CPUPeriod, n.CPUPeriod)
	setIf(&c.CPUQuota, n.CPUQuota)
	setIf(&c.CpusetCpus, n.CpusetCpus)
	setIf(&c.CpusetMems, n.CpusetMems)
	setIf(&c.Memory, n.Memory)
	setIf(&c.MemorySwap, n.MemorySwap)
	setIf(&c.MemoryReservation, n.MemoryReservation)
	if n.BlkioWeightDevice != nil {
		c.BlkioWeightDevice = n.BlkioWeightDevice
	}
	for _, d := range []struct{ dst, src *[]*blkiodev.ThrottleDevice }{
		{&c.BlkioDeviceReadBps, &n.BlkioDeviceReadBps}, {&c.BlkioDeviceWriteBps, &n.BlkioDeviceWriteBps},
		{&c.BlkioDeviceReadIOps, &n.BlkioDeviceReadIOps}, {&c.BlkioDeviceWriteIOps, &n.BlkioDeviceWriteIOps},
	} {
		if *d.src != nil {
			*d.dst = *d.src
		}
	}
	if n.PidsLimit != nil {
		c.PidsLimit = n.PidsLimit
	}
	next := cur
	next.Resources = c
	if upd.RestartPolicy.Name != "" {
		if cur.AutoRemove && !upd.RestartPolicy.IsNone() {
			return cur, errs.Conflict("Restart policy cannot be updated because AutoRemove is enabled for the container")
		}
		next.RestartPolicy = upd.RestartPolicy
	}
	return next, nil
}

func setIf[T comparable](dst *T, v T) {
	var zero T
	if v != zero {
		*dst = v
	}
}
