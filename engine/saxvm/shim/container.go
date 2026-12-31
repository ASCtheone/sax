package shim

import (
	"context"
	"net"
	"sync"

	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/plan"
)

// guest is a container's VM as the service sees it.
type guest interface {
	// Dial opens a process connection to the agent.
	Dial(ctx context.Context) (net.Conn, error)
	// Pid is the VMM's host pid, what containerd sees as the task's pid.
	Pid() int
	// Shutdown powers the VM off (killing it if it doesn't go) and frees
	// what the container held on the host.
	Shutdown(ctx context.Context) error
	// Kill ends the VM at once, from the host.
	Kill()
	// Done is closed once the VM is gone.
	Done() <-chan struct{}
	// Stats is the VM's resource use, as a cgroup metrics message, with
	// the guest's OOM kills.
	Stats(ctx context.Context) (any, error)
	// Pause and Resume stop and restart the whole VM.
	Pause(ctx context.Context) error
	Resume(ctx context.Context) error
	// Resize changes the VM's CPUs and memory as res asks.
	Resize(ctx context.Context, res *specs.LinuxResources) error
	// OOM receives (coalesced) each time the guest's OOM killer acts.
	OOM() <-chan struct{}
}

// container is one task: a VM, its init process and its execs.
type container struct {
	id     string
	bundle string
	guest  guest
	init   *rproc
	// member: it joined its pod's VM; its processes name it
	member bool
	// pod: its VM is a pod's, which members join
	pod bool

	mu     sync.Mutex
	execs  map[string]*rproc
	paused bool
	ooms   int64
	// opMu orders pause, resume and update of the VM
	opMu sync.Mutex
}

// noteOOM keeps the highest OOM kill count a process exit carried.
func (c *container) noteOOM(n int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ooms = max(c.ooms, n)
}

// oomKills is the highest OOM kill count an exit frame carried. Each
// process stores its count before it is marked exited, so this holds as
// soon as Wait returns.
func (c *container) oomKills() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := max(c.ooms, c.init.oomKills.Load())
	for _, p := range c.execs {
		n = max(n, p.oomKills.Load())
	}
	return n
}

func (c *container) setPaused(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.paused = v
}

func (c *container) isPaused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.paused
}

func (c *container) process(execID string) (*rproc, error) {
	if execID == "" {
		return c.init, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.execs[execID]
	if !ok {
		return nil, errNotFound("exec " + execID)
	}
	return p, nil
}

func (c *container) addExec(id string, p *rproc) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.execs[id]; ok || id == plan.InitID {
		return errExists("exec " + id)
	}
	c.execs[id] = p
	return nil
}

func (c *container) removeExec(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.execs, id)
}

// liveExecs are the execs that have started and not exited.
func (c *container) liveExecs() []*rproc {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*rproc
	for _, p := range c.execs {
		if _, _, done := p.exit(); p.isStarted() && !done {
			out = append(out, p)
		}
	}
	return out
}
