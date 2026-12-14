package shim

import (
	"context"
	"net"
	"sync"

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
	// Stats is the VM's resource use, as a cgroup metrics message.
	Stats(ctx context.Context) (any, error)
}

// container is one task: a VM, its init process and its execs.
type container struct {
	id     string
	bundle string
	guest  guest
	init   *rproc

	mu    sync.Mutex
	execs map[string]*rproc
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
