// Package shim is containerd's io.containerd.saxvm.v1 runtime: one VM per
// container, with its processes run by the saxvm agent in the guest.
package shim

import (
	"context"
	"encoding/json"
	"fmt"
	cgstats "github.com/containerd/cgroups/v3/cgroup2/stats"
	"os"
	"path/filepath"
	"sync"
	"time"

	eventstypes "github.com/containerd/containerd/api/events"
	taskAPI "github.com/containerd/containerd/api/runtime/task/v3"
	"github.com/containerd/containerd/api/types/task"
	"github.com/containerd/containerd/v2/core/events"
	"github.com/containerd/containerd/v2/core/runtime"
	"github.com/containerd/containerd/v2/pkg/protobuf"
	"github.com/containerd/errdefs"
	"github.com/containerd/errdefs/pkg/errgrpc"
	"github.com/containerd/typeurl/v2"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/asc/sax/engine/saxvm/plan"
)

// Publisher sends task events to containerd.
type Publisher interface {
	Publish(ctx context.Context, topic string, event events.Event) error
}

// Creator builds a container's VM from a create request and its plan.
type Creator func(ctx context.Context, r *taskAPI.CreateTaskRequest, p plan.Plan, spec *specs.Spec) (guest, error)

// Service is the task service.
type Service struct {
	ctx      context.Context
	create   Creator
	events   chan events.Event
	shutdown func()

	mu sync.Mutex
	// cs: the VM's container, or a pod VM's sandbox and members
	cs map[string]*container
	// creating holds the IDs Create works on, without holding mu
	creating map[string]bool
	// oomEvery overrides oomEventGap (tests)
	oomEvery time.Duration
}

var empty = &emptypb.Empty{}

// New returns the service; shutdown ends the shim once the container is gone.
func New(ctx context.Context, pub Publisher, create Creator, shutdown func()) *Service {
	s := &Service{ctx: ctx, create: create, events: make(chan events.Event, 128), shutdown: shutdown,
		cs: map[string]*container{}, creating: map[string]bool{}}
	go s.forward(pub)
	return s
}

func (s *Service) forward(pub Publisher) {
	for e := range s.events {
		ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
		_ = pub.Publish(ctx, runtime.GetTopic(e), e)
		cancel()
	}
}

func (s *Service) send(e events.Event) { s.events <- e }

func (s *Service) container(id string) (*container, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cs[id]
	if !ok {
		return nil, errgrpc.ToGRPC(fmt.Errorf("%s: %w", id, errdefs.ErrNotFound))
	}
	return c, nil
}

func readSpec(bundle string) (*specs.Spec, error) {
	b, err := os.ReadFile(filepath.Join(bundle, "config.json"))
	if err != nil {
		return nil, err
	}
	var sp specs.Spec
	if err := json.Unmarshal(b, &sp); err != nil {
		return nil, fmt.Errorf("config.json: %w", err)
	}
	return &sp, nil
}

// Create boots the container's VM and prepares its root, or, for a pod's
// member, adds it to its sandbox's VM; the process starts on Start.
func (s *Service) Create(ctx context.Context, r *taskAPI.CreateTaskRequest) (*taskAPI.CreateTaskResponse, error) {
	if r.Checkpoint != "" || r.ParentCheckpoint != "" {
		return nil, errgrpc.ToGRPC(fmt.Errorf("checkpoints: %w", errdefs.ErrNotImplemented))
	}
	spec, err := readSpec(r.Bundle)
	if err != nil {
		return nil, errgrpc.ToGRPC(fmt.Errorf("%w: %v", errdefs.ErrInvalidArgument, err))
	}
	p, err := plan.Build(spec)
	if err != nil {
		return nil, errgrpc.ToGRPC(fmt.Errorf("%w: %v", errdefs.ErrInvalidArgument, err))
	}
	role, sandbox := plan.RoleOf(spec, r.ID)
	pod, err := s.reserve(r.ID, role, sandbox)
	if err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	defer s.unreserve(r.ID)
	var g guest
	switch role {
	case plan.Member:
		p.Init.Container = r.ID
		g, err = pod.Join(ctx, r, p, spec)
	case plan.Sandbox:
		p.Setup.Pod = true
		g, err = s.create(ctx, r, p, spec)
	default:
		g, err = s.create(ctx, r, p, spec)
	}
	if err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	c := &container{
		id: r.ID, bundle: r.Bundle, guest: g, execs: map[string]*rproc{}, member: role == plan.Member, pod: role == plan.Sandbox,
		init: newProc("", p.Init, r.Stdin, r.Stdout, r.Stderr, r.Terminal),
	}
	s.mu.Lock()
	s.cs[r.ID] = c
	s.mu.Unlock()
	go s.watchVM(c)
	go s.watchOOM(c)
	s.send(&eventstypes.TaskCreate{
		ContainerID: r.ID, Bundle: r.Bundle, Rootfs: r.Rootfs, Pid: uint32(g.Pid()),
		IO: &eventstypes.TaskIO{Stdin: r.Stdin, Stdout: r.Stdout, Stderr: r.Stderr, Terminal: r.Terminal},
	})
	return &taskAPI.CreateTaskResponse{Pid: uint32(g.Pid())}, nil
}

// watchVM ends every process when the VM dies under them (exit 255).
func (s *Service) watchVM(c *container) {
	<-c.guest.Done()
	for _, p := range append(c.liveExecs(), c.init) {
		if _, _, done := p.exit(); !done {
			p.finish(255)
			s.exited(c, p)
		}
	}
}

// oomEventGap spaces a container's TaskOOM events: the count comes from
// the guest, which could otherwise flood containerd's event bus.
const oomEventGap = time.Second

func (s *Service) oomGap() time.Duration {
	if s.oomEvery > 0 {
		return s.oomEvery
	}
	return oomEventGap
}

// watchOOM publishes the guest's OOM kills until the VM is gone, at most
// one event per oomEventGap.
func (s *Service) watchOOM(c *container) {
	for {
		select {
		case <-c.guest.Done():
			return
		case <-c.guest.OOM():
			s.send(&eventstypes.TaskOOM{ContainerID: c.id})
		}
		select {
		case <-c.guest.Done():
			return
		case <-time.After(s.oomGap()):
		}
	}
}

// exited reports p's exit to containerd, once.
func (s *Service) exited(c *container, p *rproc) {
	c.noteOOM(p.oomKills.Load())
	p.exitSent.Do(func() { s.sendExit(c, p) })
}

func (s *Service) sendExit(c *container, p *rproc) {
	status, at, _ := p.exit()
	s.send(&eventstypes.TaskExit{
		ContainerID: c.id, ID: procID(c, p), Pid: uint32(c.guest.Pid()),
		ExitStatus: uint32(status), ExitedAt: protobuf.ToTimestamp(at),
	})
}

func procID(c *container, p *rproc) string {
	if p == c.init {
		return c.id
	}
	return p.id
}

// Start runs the init or an exec in the VM.
func (s *Service) Start(ctx context.Context, r *taskAPI.StartRequest) (*taskAPI.StartResponse, error) {
	c, err := s.container(r.ID)
	if err != nil {
		return nil, err
	}
	p, err := c.process(r.ExecID)
	if err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	if p != c.init {
		if _, _, done := c.init.exit(); done || !c.init.isStarted() {
			return nil, errgrpc.ToGRPC(fmt.Errorf("container %s is not running: %w", c.id, errdefs.ErrFailedPrecondition))
		}
		if c.isPaused() {
			return nil, errgrpc.ToGRPC(fmt.Errorf("container %s is paused: %w", c.id, errdefs.ErrFailedPrecondition))
		}
	}
	if err := p.start(ctx, c.guest.Dial, func(p *rproc) { s.exited(c, p) }); err != nil {
		return nil, errgrpc.ToGRPC(fmt.Errorf("%w: %v", errdefs.ErrUnknown, err))
	}
	pid := uint32(c.guest.Pid())
	if p == c.init {
		s.send(&eventstypes.TaskStart{ContainerID: c.id, Pid: pid})
	} else {
		s.send(&eventstypes.TaskExecStarted{ContainerID: c.id, ExecID: r.ExecID, Pid: pid})
	}
	return &taskAPI.StartResponse{Pid: pid}, nil
}

// Delete removes an exited exec, or the container: its VM goes and the shim
// can shut down.
func (s *Service) Delete(ctx context.Context, r *taskAPI.DeleteRequest) (*taskAPI.DeleteResponse, error) {
	c, err := s.container(r.ID)
	if err != nil {
		return nil, err
	}
	p, err := c.process(r.ExecID)
	if err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	status, at, done := p.exit()
	if p.isStarted() && !done {
		return nil, errgrpc.ToGRPC(fmt.Errorf("process %s is running: %w", procID(c, p), errdefs.ErrFailedPrecondition))
	}
	if !p.isStarted() && !done {
		status, at = 0, time.Now() // created, never run
		p.finish(0)
	}
	pid := uint32(c.guest.Pid())
	if p != c.init {
		c.removeExec(r.ExecID)
		return &taskAPI.DeleteResponse{Pid: pid, ExitStatus: uint32(status), ExitedAt: protobuf.ToTimestamp(at)}, nil
	}
	if err := c.guest.Shutdown(ctx); err != nil {
		return nil, errgrpc.ToGRPC(fmt.Errorf("remove the VM: %w", err))
	}
	s.mu.Lock()
	delete(s.cs, c.id)
	s.mu.Unlock()
	s.send(&eventstypes.TaskDelete{ContainerID: c.id, Pid: pid, ExitStatus: uint32(status), ExitedAt: protobuf.ToTimestamp(at)})
	return &taskAPI.DeleteResponse{Pid: pid, ExitStatus: uint32(status), ExitedAt: protobuf.ToTimestamp(at)}, nil
}

// Exec records a process to run in the VM on Start.
func (s *Service) Exec(ctx context.Context, r *taskAPI.ExecProcessRequest) (*emptypb.Empty, error) {
	c, err := s.container(r.ID)
	if err != nil {
		return nil, err
	}
	if _, _, done := c.init.exit(); done {
		return nil, errgrpc.ToGRPC(fmt.Errorf("container %s has exited: %w", c.id, errdefs.ErrFailedPrecondition))
	}
	v, err := typeurl.UnmarshalAny(r.Spec)
	if err != nil {
		return nil, errgrpc.ToGRPC(fmt.Errorf("%w: exec spec: %v", errdefs.ErrInvalidArgument, err))
	}
	proc, ok := v.(*specs.Process)
	if !ok || len(proc.Args) == 0 {
		return nil, errgrpc.ToGRPC(fmt.Errorf("%w: exec spec has no process", errdefs.ErrInvalidArgument))
	}
	req := plan.Request(r.ExecID, proc)
	if c.member {
		req.Container = c.id
	}
	p := newProc(r.ExecID, req, r.Stdin, r.Stdout, r.Stderr, r.Terminal)
	if err := c.addExec(r.ExecID, p); err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	return empty, nil
}

// State reports a process.
func (s *Service) State(ctx context.Context, r *taskAPI.StateRequest) (*taskAPI.StateResponse, error) {
	c, err := s.container(r.ID)
	if err != nil {
		return nil, err
	}
	p, err := c.process(r.ExecID)
	if err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	st := task.Status_CREATED
	status, at, done := p.exit()
	switch {
	case done:
		st = task.Status_STOPPED
	case p.isStarted() && c.isPaused():
		st = task.Status_PAUSED
	case p.isStarted():
		st = task.Status_RUNNING
	}
	return &taskAPI.StateResponse{
		ID: procID(c, p), Bundle: c.bundle, Pid: uint32(c.guest.Pid()), Status: st,
		Stdin: p.stdin, Stdout: p.stdout, Stderr: p.stderr, Terminal: p.terminal,
		ExitStatus: uint32(status), ExitedAt: protobuf.ToTimestamp(at), ExecID: r.ExecID,
	}, nil
}

// Kill signals a process (all of them in the VM with All).
func (s *Service) Kill(ctx context.Context, r *taskAPI.KillRequest) (*emptypb.Empty, error) {
	c, err := s.container(r.ID)
	if err != nil {
		return nil, err
	}
	p, err := c.process(r.ExecID)
	if err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	if !p.isStarted() {
		if _, _, done := p.exit(); !done && p == c.init {
			// a created container that is killed never runs
			p.finish(128 + int(r.Signal))
			s.exited(c, p)
		}
		return empty, nil
	}
	if p == c.init && r.Signal == sigkill && !c.member {
		// everything in the container dies: end the VM from the host, so
		// it can't depend on the guest
		if _, _, done := p.exit(); done {
			return nil, errgrpc.ToGRPC(fmt.Errorf("%w: %v", errdefs.ErrNotFound, errProcessDone))
		}
		p.finish(128 + sigkill)
		c.guest.Kill() // before the exit event, which may wait for the queue
		s.exited(c, p)
		return empty, nil
	}
	if err := p.signal(r.Signal, r.All); err != nil {
		return nil, errgrpc.ToGRPC(fmt.Errorf("%w: %v", errdefs.ErrNotFound, err))
	}
	return empty, nil
}

const sigkill = 9

// Wait blocks until a process exits.
func (s *Service) Wait(ctx context.Context, r *taskAPI.WaitRequest) (*taskAPI.WaitResponse, error) {
	c, err := s.container(r.ID)
	if err != nil {
		return nil, err
	}
	p, err := c.process(r.ExecID)
	if err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	select {
	case <-p.exited:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	status, at, _ := p.exit()
	return &taskAPI.WaitResponse{ExitStatus: uint32(status), ExitedAt: protobuf.ToTimestamp(at)}, nil
}

// Pids lists the task's host pid: the VMM.
func (s *Service) Pids(ctx context.Context, r *taskAPI.PidsRequest) (*taskAPI.PidsResponse, error) {
	c, err := s.container(r.ID)
	if err != nil {
		return nil, err
	}
	return &taskAPI.PidsResponse{Processes: []*task.ProcessInfo{{Pid: uint32(c.guest.Pid())}}}, nil
}

// CloseIO closes a process's stdin.
func (s *Service) CloseIO(ctx context.Context, r *taskAPI.CloseIORequest) (*emptypb.Empty, error) {
	c, err := s.container(r.ID)
	if err != nil {
		return nil, err
	}
	p, err := c.process(r.ExecID)
	if err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	if r.Stdin {
		p.closeStdin()
	}
	return empty, nil
}

// ResizePty resizes a process's terminal.
func (s *Service) ResizePty(ctx context.Context, r *taskAPI.ResizePtyRequest) (*emptypb.Empty, error) {
	c, err := s.container(r.ID)
	if err != nil {
		return nil, err
	}
	p, err := c.process(r.ExecID)
	if err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	if err := p.resize(r.Height, r.Width); err != nil {
		return nil, errgrpc.ToGRPC(fmt.Errorf("%w: %v", errdefs.ErrFailedPrecondition, err))
	}
	return empty, nil
}

// Stats reports the VM's resource use on the host.
func (s *Service) Stats(ctx context.Context, r *taskAPI.StatsRequest) (*taskAPI.StatsResponse, error) {
	c, err := s.container(r.ID)
	if err != nil {
		return nil, err
	}
	m, err := c.guest.Stats(ctx)
	if err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	if cm, ok := m.(*cgstats.Metrics); ok {
		m = withOOM(cm, uint64(c.oomKills()))
	}
	a, err := typeurl.MarshalAnyToProto(m)
	if err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	return &taskAPI.StatsResponse{Stats: a}, nil
}

// Connect reports the shim's and the task's pids.
func (s *Service) Connect(ctx context.Context, r *taskAPI.ConnectRequest) (*taskAPI.ConnectResponse, error) {
	resp := &taskAPI.ConnectResponse{ShimPid: uint32(os.Getpid())}
	if c, err := s.container(r.ID); err == nil {
		resp.TaskPid = uint32(c.guest.Pid())
	}
	return resp, nil
}

// Shutdown ends the shim once no container is left.
func (s *Service) Shutdown(ctx context.Context, r *taskAPI.ShutdownRequest) (*emptypb.Empty, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cs) > 0 || len(s.creating) > 0 {
		return empty, nil
	}
	s.shutdown()
	return empty, nil
}

// Pause stops the whole VM: every process in it, with its clock.
func (s *Service) Pause(ctx context.Context, r *taskAPI.PauseRequest) (*emptypb.Empty, error) {
	c, err := s.running(r.ID)
	if err != nil {
		return nil, err
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.isPaused() {
		return empty, nil
	}
	if err := c.guest.Pause(ctx); err != nil {
		return nil, errgrpc.ToGRPC(fmt.Errorf("pause the VM: %w", err))
	}
	c.setPaused(true)
	s.send(&eventstypes.TaskPaused{ContainerID: c.id})
	return empty, nil
}

// Resume runs a paused VM again.
func (s *Service) Resume(ctx context.Context, r *taskAPI.ResumeRequest) (*emptypb.Empty, error) {
	c, err := s.running(r.ID)
	if err != nil {
		return nil, err
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if !c.isPaused() {
		return empty, nil
	}
	if err := c.guest.Resume(ctx); err != nil {
		return nil, errgrpc.ToGRPC(fmt.Errorf("resume the VM: %w", err))
	}
	c.setPaused(false)
	s.send(&eventstypes.TaskResumed{ContainerID: c.id})
	return empty, nil
}

// running is a container whose init runs.
func (s *Service) running(id string) (*container, error) {
	c, err := s.container(id)
	if err != nil {
		return nil, err
	}
	if _, _, done := c.init.exit(); done || !c.init.isStarted() {
		return nil, errgrpc.ToGRPC(fmt.Errorf("container %s is not running: %w", c.id, errdefs.ErrFailedPrecondition))
	}
	return c, nil
}

func (s *Service) Checkpoint(context.Context, *taskAPI.CheckpointTaskRequest) (*emptypb.Empty, error) {
	return nil, notImplemented("checkpoint")
}

// Update resizes the running VM: CPUs (from the quota) and memory (from the
// limit) are hotplugged. Other resources have no meaning for a VM.
func (s *Service) Update(ctx context.Context, r *taskAPI.UpdateTaskRequest) (*emptypb.Empty, error) {
	c, err := s.running(r.ID)
	if err != nil {
		return nil, err
	}
	if r.Resources == nil {
		return empty, nil
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.isPaused() {
		return nil, errgrpc.ToGRPC(fmt.Errorf("container %s is paused: %w", c.id, errdefs.ErrFailedPrecondition))
	}
	v, err := typeurl.UnmarshalAny(r.Resources)
	if err != nil {
		return nil, errgrpc.ToGRPC(fmt.Errorf("%w: resources: %v", errdefs.ErrInvalidArgument, err))
	}
	res, ok := v.(*specs.LinuxResources)
	if !ok {
		return nil, errgrpc.ToGRPC(fmt.Errorf("%w: resources are %T, not Linux resources", errdefs.ErrInvalidArgument, v))
	}
	if err := c.guest.Resize(ctx, res); err != nil {
		return nil, errgrpc.ToGRPC(err)
	}
	return empty, nil
}

func notImplemented(what string) error {
	return errgrpc.ToGRPC(fmt.Errorf("%s in a VM (isolation vm): %w", what, errdefs.ErrNotImplemented))
}

func errNotFound(what string) error { return fmt.Errorf("%s: %w", what, errdefs.ErrNotFound) }
func errExists(what string) error   { return fmt.Errorf("%s: %w", what, errdefs.ErrAlreadyExists) }

var _ taskAPI.TTRPCTaskService = (*Service)(nil)
