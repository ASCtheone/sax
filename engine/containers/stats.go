package containers

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// statsInterval is how often a stream samples, as dockerd's collector.
var statsInterval = time.Second

// ContainerStats implements api.ContainerBackend the way dockerd does: a
// stream sends a sample every interval, each carrying the previous CPU
// figures for the client's delta; a container that is not running sends
// samples with only its ID and name. Without stream, one sample is sent,
// after a first one that only primes the delta unless one-shot.
func (m *Manager) ContainerStats(ctx context.Context, ref string, o api.StatsOptions, emit func(container.StatsResponse) error) error {
	if o.Stream && o.OneShot {
		return errs.Invalid("cannot have stream=true and one-shot=true")
	}
	r, err := m.store.Get(ref)
	if err != nil {
		return err
	}
	if !o.Stream && !m.isRunning(r.ID) {
		return emit(container.StatsResponse{ID: r.ID, Name: "/" + r.Name})
	}
	var pre container.StatsResponse
	next := func(r Record) (container.StatsResponse, error) {
		s, err := m.sample(ctx, r)
		if err != nil {
			return s, err
		}
		s.PreCPUStats, s.PreRead = pre.CPUStats, pre.Read
		pre = s
		return s, nil
	}
	if o.OneShot {
		s, err := next(r)
		if err != nil {
			return err
		}
		return emit(s)
	}
	tick := time.NewTicker(statsInterval)
	defer tick.Stop()
	for primed, failed := o.Stream, 0; ; {
		// like dockerd's collector, a failed sample sends nothing and
		// keeps the previous figures for the next delta
		if s, err := next(r); err != nil {
			if ctx.Err() == nil {
				log.Printf("container %s: stats: %v", r.ID[:12], err)
			}
			if failed++; !o.Stream && failed >= statsAttempts { // --no-stream must end
				return err
			}
		} else {
			if primed {
				if err := emit(s); err != nil || !o.Stream {
					return err
				}
			}
			primed = true
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		if r, err = m.store.Get(r.ID); err != nil {
			return nil // removed: the stream ends, as with dockerd
		}
	}
}

// statsAttempts is how many failed samples a --no-stream request takes
// before it gives up.
const statsAttempts = 3

// sample reads the container's figures now. A container that is not
// running has only its ID and name; one that is running but whose
// figures cannot be read is an error.
func (m *Manager) sample(ctx context.Context, r Record) (container.StatsResponse, error) {
	empty := container.StatsResponse{ID: r.ID, Name: "/" + r.Name}
	task, _ := m.runningTask(r.ID)
	if task == nil {
		return empty, nil
	}
	s, err := task.Metrics(ctx)
	if err == nil {
		// a VM's pid is its VMM on the machine: its network figures come
		// with the shim's metrics, from inside the VM
		skipNet := r.HostConfig.NetworkMode.IsHost() || m.runtimes.IsVM(r.HostConfig.Runtime)
		err = addHostStats(&s, task.Pid(), skipNet)
	}
	if err != nil {
		if !m.isRunning(r.ID) { // it exited meanwhile
			return empty, nil
		}
		return empty, err
	}
	s.ID, s.Name, s.Read = r.ID, "/"+r.Name, time.Now().UTC()
	return s, nil
}

// addHostStats completes the cgroup figures with what the machine knows:
// its CPU time and count, its memory as the limit of an unlimited
// container, and the interfaces of the container's network namespace.
func addHostStats(s *container.StatsResponse, pid int, skipNet bool) error {
	data, err := readProc("stat")
	if err != nil {
		return err
	}
	if s.CPUStats.SystemUsage, s.CPUStats.OnlineCPUs, err = parseProcStat(data); err != nil {
		return err
	}
	if data, err = readProc("meminfo"); err != nil {
		return err
	}
	total, err := parseMemTotal(data)
	if err != nil {
		return err
	}
	if s.MemoryStats.Limit > total {
		s.MemoryStats.Limit = total
	}
	if skipNet { // host networking: dockerd reports none; a VM: the shim's
		return nil
	}
	if data, err = readProc(strconv.Itoa(pid) + "/net/dev"); err != nil {
		return fmt.Errorf("read network figures: %w", err)
	}
	s.Networks, err = parseNetDev(data)
	return err
}
