package shim

import (
	"context"
	"fmt"
	"net"
	"sync"

	taskAPI "github.com/containerd/containerd/api/runtime/task/v3"
	"github.com/containerd/errdefs"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/plan"
)

// podGuest is a pod's VM, which other containers join (its sandbox's
// guest).
type podGuest interface {
	guest
	// Join adds a container to the VM: its root and binds are shared,
	// and the agent sets it up.
	Join(ctx context.Context, r *taskAPI.CreateTaskRequest, p plan.Plan, sp *specs.Spec) (guest, error)
}

// memberGuest is a container's view of the pod VM it joined: processes
// and stats are the VM's; leaving takes the container out of the VM,
// which stays for the others. Pause, resume and resize act on the whole
// VM, so only its sandbox may.
type memberGuest struct {
	pod   guest
	leave func(ctx context.Context) error

	once  sync.Once
	left  chan struct{}
	ended chan struct{} // left, or the VM is gone
	mu    sync.Mutex
	done  bool // left without error
}

func newMemberGuest(pod guest, leave func(context.Context) error) *memberGuest {
	m := &memberGuest{pod: pod, leave: leave, left: make(chan struct{}), ended: make(chan struct{})}
	go func() {
		select {
		case <-m.left:
		case <-pod.Done():
		}
		close(m.ended)
	}()
	return m
}

func (m *memberGuest) Dial(ctx context.Context) (net.Conn, error) { return m.pod.Dial(ctx) }
func (m *memberGuest) Pid() int                                   { return m.pod.Pid() }
func (m *memberGuest) Stats(ctx context.Context) (any, error)     { return m.pod.Stats(ctx) }

// Kill does nothing: the VM is the pod's. The service ends a member's
// processes with a signal to all of them instead.
func (m *memberGuest) Kill() {}

// OOM never fires: the VM's OOM kills are reported on its sandbox.
func (m *memberGuest) OOM() <-chan struct{} { return nil }

// Done is closed once the container left the VM, or the VM is gone.
func (m *memberGuest) Done() <-chan struct{} { return m.ended }

// Shutdown takes the container out of the VM; if the VM is gone, there
// is nothing left to do in it. A leave that fails is retried on the next
// call.
func (m *memberGuest) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.done {
		return nil
	}
	select {
	case <-m.pod.Done():
	default:
		if err := m.leave(ctx); err != nil {
			return err
		}
	}
	m.done = true
	m.once.Do(func() { close(m.left) })
	return nil
}

func (m *memberGuest) Pause(context.Context) error  { return errWholeVM("pause") }
func (m *memberGuest) Resume(context.Context) error { return errWholeVM("resume") }
func (m *memberGuest) Resize(context.Context, *specs.LinuxResources) error {
	return errWholeVM("update")
}

func errWholeVM(what string) error {
	return fmt.Errorf("%s a container in a pod's VM: %w (it acts on the whole VM: %s its sandbox)", what, errdefs.ErrNotImplemented, what)
}
