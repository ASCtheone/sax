package containers

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/networks"
	"github.com/asc/sax/engine/ports"
)

const (
	defaultStopTimeout = 10 // seconds
	killWait           = 10 * time.Second
	lostExitCode       = 255 // the task vanished while the engine was down
)

// Manager implements api.ContainerBackend over a Runtime.
type Manager struct {
	store *Store
	rt    Runtime
	nets  *networks.Manager
	ports *ports.Proxy
	now   func() time.Time

	mu    sync.Mutex // guards tasks, notes, ops, hubs and execs
	tasks map[string]*running
	notes map[string]*notifier
	ops   map[string]*sync.Mutex
	hubs  map[string]*hub
	execs map[string]*execRec
	netMu map[string]*sync.Mutex // per container: network changes vs teardown
}

type running struct {
	task     Task
	log      *logFile
	out, err *lineWriter
	exiting  bool // the task ended; its network is being torn down
}

// event fires once; code is valid after done is closed.
type event struct {
	done chan struct{}
	code int
	err  string // set when the awaited thing failed (a removal)
}

func newEvent() *event { return &event{done: make(chan struct{})} }

type notifier struct{ exit, removed *event }

// NewManager loads the store, reattaches to tasks that outlived a
// previous engine and answers DNS for the networks' containers.
func NewManager(ctx context.Context, store *Store, rt Runtime, nets *networks.Manager, proxy *ports.Proxy) *Manager {
	m := &Manager{store: store, rt: rt, nets: nets, ports: proxy, now: time.Now,
		tasks: map[string]*running{}, notes: map[string]*notifier{}, ops: map[string]*sync.Mutex{},
		hubs: map[string]*hub{}, execs: map[string]*execRec{}, netMu: map[string]*sync.Mutex{}}
	nets.SetResolver(m.resolveName)
	m.reconcile(ctx)
	nets.Adopt(m.attachedNetworks())
	return m
}

// attachedNetworks lists networks with running members.
func (m *Manager) attachedNetworks() []string {
	var ids []string
	for _, r := range m.store.List() {
		for _, e := range r.Networks {
			if e.attached() {
				ids = append(ids, e.NetworkID)
			}
		}
	}
	return ids
}

func (m *Manager) logPath(id string) string {
	return filepath.Join(m.store.Dir(id), id+"-json.log")
}

// lockOp serializes lifecycle operations on one container.
func (m *Manager) lockOp(id string) func() {
	m.mu.Lock()
	l, ok := m.ops[id]
	if !ok {
		l = &sync.Mutex{}
		m.ops[id] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// hub returns id's I/O hub, creating it on first use.
func (m *Manager) hub(id string) *hub {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hubLocked(id)
}

func (m *Manager) hubLocked(id string) *hub {
	h, ok := m.hubs[id]
	if !ok {
		h = &hub{}
		m.hubs[id] = h
	}
	return h
}

// streams wires a task's output to the log and to attached clients, and
// its stdin to the hub.
func (m *Manager) streams(r Record, rn *running) StdIO {
	h := m.hub(r.ID)
	io := StdIO{Stdout: multiWriter(rn.out, &h.stdout), Stderr: multiWriter(rn.err, &h.stderr), TTY: r.Config.Tty}
	if r.Config.Tty {
		io.Stderr = nil
	}
	if r.Config.OpenStdin {
		io.Stdin = h.stdinReader()
	}
	return io
}

// noteLocked returns id's notifier; m.mu must be held.
func (m *Manager) noteLocked(id string) *notifier {
	n, ok := m.notes[id]
	if !ok {
		n = &notifier{exit: newEvent(), removed: newEvent()}
		m.notes[id] = n
	}
	return n
}

// locked resolves ref, takes its op lock and re-reads the record.
func (m *Manager) locked(ref string) (Record, func(), error) {
	r, err := m.store.Get(ref)
	if err != nil {
		return Record{}, nil, err
	}
	unlock := m.lockOp(r.ID)
	r2, err := m.store.Get(r.ID)
	if err != nil {
		unlock()
		m.mu.Lock()
		delete(m.ops, r.ID)
		m.mu.Unlock()
		return Record{}, nil, err
	}
	return r2, unlock, nil
}

// CreateContainer implements api.ContainerBackend.
func (m *Manager) CreateContainer(ctx context.Context, o api.CreateOptions) (container.CreateResponse, error) {
	cfg, hc := *o.Req.Config, *o.Req.HostConfig
	name := strings.TrimPrefix(o.Name, "/")
	if name != "" && !validName(name) {
		return container.CreateResponse{}, errs.Invalid(fmt.Sprintf("Invalid container name (%s), only [a-zA-Z0-9][a-zA-Z0-9_.-] are allowed", o.Name))
	}
	if cfg.Image == "" {
		return container.CreateResponse{}, errs.Invalid("config error: an image is required")
	}
	if err := unsupported(&cfg, &hc); err != nil {
		return container.CreateResponse{}, err
	}
	eps, err := m.netConfig(&cfg, &hc, o.Req.NetworkingConfig)
	if err != nil {
		return container.CreateResponse{}, err
	}
	img, err := m.rt.ResolveImage(ctx, cfg.Image, o.Platform)
	if err != nil {
		return container.CreateResponse{}, err
	}
	warnings, err := portConfig(&cfg, &hc, img.Config.ExposedPorts)
	if err != nil {
		return container.CreateResponse{}, err
	}
	r, err := m.newRecord(name, cfg, hc, img)
	if err != nil {
		return container.CreateResponse{}, err
	}
	r.Networks = eps
	unlock := m.lockOp(r.ID) // a concurrent rm waits until containerd has it
	defer unlock()
	if err := m.store.Add(r); err != nil {
		return container.CreateResponse{}, err
	}
	if err := m.writeNetFiles(r); err != nil { // bind mount sources must exist
		_ = m.store.Remove(r.ID)
		return container.CreateResponse{}, err
	}
	if err := m.rt.Create(ctx, m.createSpec(r)); err != nil {
		_ = m.store.Remove(r.ID)
		return container.CreateResponse{}, fmt.Errorf("create container: %w", err)
	}
	return container.CreateResponse{ID: r.ID, Warnings: append([]string{}, warnings...)}, nil
}

// newRecord fills Docker's defaults from the image.
func (m *Manager) newRecord(name string, cfg container.Config, hc container.HostConfig, img ImageInfo) (Record, error) {
	path, args, err := resolveArgs(img.Config.Entrypoint, img.Config.Cmd, cfg.Entrypoint, cfg.Cmd)
	if err != nil {
		return Record{}, err
	}
	cfg.Entrypoint, cfg.Cmd = mergeEntryCmd(img.Config.Entrypoint, img.Config.Cmd, cfg.Entrypoint, cfg.Cmd)
	cfg.Env = mergeEnv(img.Config.Env, cfg.Env)
	cfg.Labels = mergeLabels(img.Config.Labels, cfg.Labels)
	if cfg.WorkingDir == "" {
		cfg.WorkingDir = img.Config.WorkingDir
	}
	if cfg.User == "" {
		cfg.User = img.Config.User
	}
	if cfg.StopSignal == "" {
		cfg.StopSignal = img.Config.StopSignal
	}
	id := newID()
	if name == "" {
		name = randomName(m.nameTaken)
	}
	if cfg.Hostname == "" {
		cfg.Hostname = id[:12]
	}
	return Record{
		ID: id, Name: name, Created: m.now().UTC(), ImageID: img.ID, ImageName: img.Name, Platform: img.Platform,
		Path: path, Args: args, Config: cfg, HostConfig: hc, State: State{Status: container.StateCreated},
	}, nil
}

func (m *Manager) nameTaken(n string) bool {
	_, err := m.store.Get("/" + n)
	return err == nil
}

func (m *Manager) createSpec(r Record) CreateSpec {
	s := CreateSpec{
		ID: r.ID, ImageName: r.ImageName, Platform: r.Platform, Path: r.Path, Args: r.Args, Env: r.Config.Env,
		WorkingDir: r.Config.WorkingDir, User: r.Config.User, Hostname: r.Config.Hostname, Domainname: r.Config.Domainname,
		TTY: r.Config.Tty, OpenStdin: r.Config.OpenStdin, Privileged: r.HostConfig.Privileged,
		ReadOnly: r.HostConfig.ReadonlyRootfs,
		CapAdd:   r.HostConfig.CapAdd, CapDrop: r.HostConfig.CapDrop, Labels: r.Config.Labels,
	}
	m.netSpec(r, &s)
	return s
}

// StartContainer implements api.ContainerBackend.
func (m *Manager) StartContainer(ctx context.Context, ref string) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	return m.startLocked(ctx, r)
}

func (m *Manager) startLocked(ctx context.Context, r Record) error {
	if ev := m.exitingEvent(r.ID); ev != nil { // let the old task finish its teardown
		<-ev.done
		var err error
		if r, err = m.store.Get(r.ID); err != nil {
			return err
		}
	}
	if m.isRunning(r.ID) {
		return errs.NotModified("container already started")
	}
	if r.State.Status == container.StateRemoving || r.State.Status == container.StateDead {
		return errs.Conflict(fmt.Sprintf("cannot start container %s: it is %s", r.ID[:12], r.State.Status))
	}
	r, err := m.setupNetwork(ctx, r)
	if err != nil { // wakes docker run's waiter and honours --rm
		return m.startFailed(r.ID, err)
	}
	if r, err = m.publish(r); err != nil {
		m.teardownNetwork(r.ID)
		return m.startFailed(r.ID, err)
	}
	log, err := openLog(m.logPath(r.ID))
	if err != nil {
		m.teardownNetwork(r.ID)
		return err
	}
	rn := &running{log: log, out: log.stream("stdout"), err: log.stream("stderr")}
	task, err := m.rt.Start(ctx, r.ID, m.streams(r, rn))
	if err != nil {
		_ = log.Close()
		m.teardownNetwork(r.ID)
		return m.startFailed(r.ID, err)
	}

	rn.task = task
	m.mu.Lock()
	_, err = m.store.Update(r.ID, func(r Record) Record {
		r.State = State{Status: container.StateRunning, Pid: task.Pid(), StartedAt: m.now().UTC()}
		return r
	})
	if err != nil { // never run a container whose state could not be saved
		m.mu.Unlock()
		_ = task.Signal(ctx, syscall.SIGKILL)
		<-task.Exited()
		_ = log.Close()
		m.teardownNetwork(r.ID)
		return err
	}
	m.tasks[r.ID] = rn
	go m.watch(r.ID, rn)
	m.mu.Unlock()
	// after registration: a concurrent closeStdin either sees the task or
	// left the pipe marked closed for this check.
	if r.Config.OpenStdin && m.hub(r.ID).stdinClosed() {
		_ = task.CloseStdin(ctx)
	}
	return nil
}

// startFailed records the error like dockerd: a missing executable is the
// caller's fault (400, exit 127).
func (m *Manager) startFailed(id string, err error) error {
	msg := err.Error()
	code := 128
	notFound := strings.Contains(msg, "executable file not found") || strings.Contains(msg, "no such file or directory")
	if notFound {
		code = 127
	}
	m.mu.Lock()
	r, uerr := m.store.Update(id, func(r Record) Record {
		r.State.ExitCode, r.State.Error = code, msg
		return r
	})
	// wake waiters and attach sessions: docker run waits on next-exit and
	// reports 127 for a missing binary.
	n := m.noteLocked(id)
	ev := n.exit
	n.exit = newEvent()
	ev.code = code
	close(ev.done)
	m.mu.Unlock()
	m.hub(id).resetStdin()
	// dockerd removes a --rm container whose start failed; docker run
	// --rm waits for that removal. autoRemove runs after our op lock.
	if uerr == nil && r.HostConfig.AutoRemove {
		go m.autoRemove(id)
	}
	if notFound {
		return errs.Invalid("failed to start container: " + msg)
	}
	return fmt.Errorf("failed to start container: %w", err)
}

// watch records the task's exit and wakes waiters.
func (m *Manager) watch(id string, rn *running) {
	ex := <-rn.task.Exited()
	rn.out.Flush()
	rn.err.Flush()
	_ = rn.log.Close()
	m.hub(id).resetStdin()
	m.mu.Lock()
	rn.exiting = true
	m.mu.Unlock()
	m.teardownNetwork(id) // still in m.tasks: a start waits for the exit event
	m.mu.Lock()
	delete(m.tasks, id)
	r, err := m.store.Update(id, func(r Record) Record {
		r.State.Status, r.State.Pid, r.State.ExitCode, r.State.FinishedAt = container.StateExited, 0, ex.Code, ex.At.UTC()
		return r
	})
	n := m.noteLocked(id)
	ev := n.exit
	n.exit = newEvent()
	ev.code = ex.Code
	close(ev.done)
	m.mu.Unlock()
	if err == nil && r.HostConfig.AutoRemove {
		go m.autoRemove(id)
	}
}

func (m *Manager) autoRemove(id string) {
	r, unlock, err := m.locked(id)
	if err != nil {
		return
	}
	defer unlock()
	if !m.isRunning(id) {
		_ = m.removeLocked(context.Background(), r)
	}
}

// PublishedPorts lists every published port (for the machine's mirror).
func (m *Manager) PublishedPorts() []ports.Mapping { return m.ports.Snapshot() }

// WatchPorts signals changes of the published ports until stop.
func (m *Manager) WatchPorts() (<-chan struct{}, func()) { return m.ports.Watch() }

// exitingEvent is the exit event of a task that ended but is still
// tearing down, or nil.
func (m *Manager) exitingEvent(id string) *event {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rn := m.tasks[id]; rn != nil && rn.exiting {
		return m.noteLocked(id).exit
	}
	return nil
}

// attachable reports whether id runs and is not exiting: its sandbox can
// take another interface.
func (m *Manager) attachable(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	rn := m.tasks[id]
	return rn != nil && !rn.exiting
}

// netLock serialises network changes of one container with its teardown
// (which runs without the op lock: stop holds that while it waits).
func (m *Manager) netLock(id string) func() {
	m.mu.Lock()
	l, ok := m.netMu[id]
	if !ok {
		l = &sync.Mutex{}
		m.netMu[id] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (m *Manager) isRunning(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tasks[id] != nil
}

// runningTask returns the task and the event of its next exit.
func (m *Manager) runningTask(id string) (Task, *event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rn := m.tasks[id]
	if rn == nil {
		return nil, nil
	}
	return rn.task, m.noteLocked(id).exit
}

// StopContainer implements api.ContainerBackend.
func (m *Manager) StopContainer(ctx context.Context, ref string, o api.StopOptions) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	return m.stopLocked(ctx, r, o)
}

func (m *Manager) stopLocked(ctx context.Context, r Record, o api.StopOptions) error {
	task, ev := m.runningTask(r.ID)
	if task == nil {
		return errs.NotModified("container already stopped")
	}
	sigName := o.Signal
	if sigName == "" {
		sigName = r.Config.StopSignal
	}
	sig, err := parseSignal(sigName, syscall.SIGTERM)
	if err != nil {
		return err
	}
	timeout := defaultStopTimeout
	if r.Config.StopTimeout != nil {
		timeout = *r.Config.StopTimeout
	}
	if o.Timeout != nil {
		timeout = *o.Timeout
	}
	return stopTask(ctx, task, ev, sig, timeout)
}

// stopTask sends sig, waits up to timeout seconds (forever if negative),
// then kills.
func stopTask(ctx context.Context, task Task, ev *event, sig syscall.Signal, timeout int) error {
	if err := task.Signal(ctx, sig); err != nil {
		return killTask(ctx, task, ev)
	}
	var expire <-chan time.Time
	if timeout >= 0 {
		t := time.NewTimer(time.Duration(timeout) * time.Second)
		defer t.Stop()
		expire = t.C
	}
	select {
	case <-ev.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-expire:
	}
	return killTask(ctx, task, ev)
}

func killTask(ctx context.Context, task Task, ev *event) error {
	if err := task.Signal(ctx, syscall.SIGKILL); err != nil {
		select {
		case <-ev.done:
			return nil
		default:
		}
	}
	select {
	case <-ev.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(killWait):
		return fmt.Errorf("container did not exit %s after SIGKILL", killWait)
	}
}

// RestartContainer implements api.ContainerBackend.
func (m *Manager) RestartContainer(ctx context.Context, ref string, o api.StopOptions) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	if err := m.stopLocked(ctx, r, o); err != nil && !errs.IsNotModified(err) {
		return err
	}
	r, err = m.store.Get(r.ID)
	if err != nil {
		return err
	}
	return m.startLocked(ctx, r)
}

// KillContainer implements api.ContainerBackend.
func (m *Manager) KillContainer(ctx context.Context, ref, signal string) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	sig, err := parseSignal(signal, syscall.SIGKILL)
	if err != nil {
		return err
	}
	task, ev := m.runningTask(r.ID)
	if task == nil {
		return errs.Conflict(fmt.Sprintf("cannot kill container: %s: container %s is not running", ref, r.ID[:12]))
	}
	if sig == syscall.SIGKILL {
		return killTask(ctx, task, ev)
	}
	if err := task.Signal(ctx, sig); err != nil {
		return fmt.Errorf("signal container: %w", err)
	}
	return nil
}

// RemoveContainer implements api.ContainerBackend.
func (m *Manager) RemoveContainer(ctx context.Context, ref string, o api.RemoveOptions) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	if task, ev := m.runningTask(r.ID); task != nil {
		if !o.Force {
			return errs.Conflict(fmt.Sprintf("cannot remove container \"/%s\": container is running: stop the container before removing or force remove", r.Name))
		}
		if err := killTask(ctx, task, ev); err != nil {
			return err
		}
	}
	return m.removeLocked(ctx, r)
}

func (m *Manager) removeLocked(ctx context.Context, r Record) error {
	if _, err := m.store.Update(r.ID, func(r Record) Record {
		r.State.Status = container.StateRemoving
		return r
	}); err != nil {
		return err
	}
	m.teardownNetwork(r.ID) // a dead container may still hold addresses
	if err := m.rt.Delete(ctx, r.ID); err != nil && !errs.IsNotFound(err) {
		_, _ = m.store.Update(r.ID, func(r Record) Record {
			r.State.Status, r.State.Error = container.StateDead, err.Error()
			return r
		})
		m.fireRemoved(r.ID, 0, "removal failed: "+err.Error(), false)
		return fmt.Errorf("remove container: %w", err)
	}
	m.mu.Lock() // removal and its event are atomic for WaitContainer
	defer m.mu.Unlock()
	final, _ := m.store.Get(r.ID)
	if err := m.store.Remove(r.ID); err != nil {
		return err
	}
	m.fireRemovedLocked(r.ID, final.State.ExitCode, "", true)
	delete(m.ops, r.ID)
	delete(m.hubs, r.ID)
	delete(m.netMu, r.ID)
	for id, e := range m.execs {
		if e.containerID == r.ID {
			delete(m.execs, id)
		}
	}
	return nil
}

func (m *Manager) fireRemoved(id string, code int, errMsg string, gone bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fireRemovedLocked(id, code, errMsg, gone)
}

// fireRemovedLocked wakes "removed" waiters; m.mu must be held.
func (m *Manager) fireRemovedLocked(id string, code int, errMsg string, gone bool) {
	n := m.noteLocked(id)
	ev := n.removed
	ev.code, ev.err = code, errMsg
	close(ev.done)
	if gone {
		delete(m.notes, id)
		return
	}
	n.removed = newEvent()
}

// RenameContainer implements api.ContainerBackend.
func (m *Manager) RenameContainer(_ context.Context, ref, name string) error {
	if !validName(name) {
		return errs.Invalid(fmt.Sprintf("Invalid container name (%s), only [a-zA-Z0-9][a-zA-Z0-9_.-] are allowed", name))
	}
	r, err := m.store.Get(ref)
	if err != nil {
		return err
	}
	return m.store.Rename(r.ID, name)
}

// WaitContainer implements api.ContainerBackend.
func (m *Manager) WaitContainer(ctx context.Context, ref string, cond container.WaitCondition) (<-chan container.WaitResponse, error) {
	r, err := m.store.Get(ref)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	cur, err := m.store.Get(r.ID) // under m.mu: a removal cannot slip in
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	n := m.noteLocked(r.ID)
	ev := n.exit
	if cond == container.WaitConditionRemoved {
		ev = n.removed
	}
	running := m.tasks[r.ID] != nil
	m.mu.Unlock()
	ch := make(chan container.WaitResponse, 1)
	if cond == container.WaitConditionNotRunning && !running {
		ch <- container.WaitResponse{StatusCode: int64(cur.State.ExitCode)}
		return ch, nil
	}
	go func() {
		select {
		case <-ev.done:
			resp := container.WaitResponse{StatusCode: int64(ev.code)}
			if ev.err != "" {
				resp.Error = &container.WaitExitError{Message: ev.err}
			}
			ch <- resp
		case <-ctx.Done():
		}
	}()
	return ch, nil
}

// PruneContainers implements api.ContainerBackend: removes every stopped
// container. Filters are not supported yet.
func (m *Manager) PruneContainers(ctx context.Context, filters map[string][]string) (container.PruneReport, error) {
	for k := range filters {
		return container.PruneReport{}, errs.Invalid("invalid filter '" + k + "': not supported by sax yet")
	}
	report := container.PruneReport{ContainersDeleted: []string{}}
	for _, r := range m.store.List() {
		r, unlock, err := m.locked(r.ID)
		if err != nil {
			continue
		}
		if !m.isRunning(r.ID) && m.removeLocked(ctx, r) == nil {
			report.ContainersDeleted = append(report.ContainersDeleted, r.ID)
		}
		unlock()
	}
	return report, nil
}

// reconcile adopts tasks that outlived the engine and settles containers
// whose task vanished (a machine restart).
func (m *Manager) reconcile(ctx context.Context) {
	for _, r := range m.store.List() {
		switch r.State.Status {
		case container.StateRunning:
			m.readopt(ctx, r)
		case container.StateRemoving, container.StateDead:
			_ = m.removeLocked(ctx, r)
		case container.StateExited:
			if r.HostConfig.AutoRemove {
				_ = m.removeLocked(ctx, r)
			}
		}
	}
}

func (m *Manager) readopt(ctx context.Context, r Record) {
	log, err := openLog(m.logPath(r.ID))
	if err == nil {
		rn := &running{log: log, out: log.stream("stdout"), err: log.stream("stderr")}
		task, terr := m.rt.Reattach(ctx, r.ID, m.streams(r, rn))
		if terr == nil {
			rn.task = task
			m.mu.Lock()
			m.tasks[r.ID] = rn
			m.mu.Unlock()
			m.republish(r)
			go m.watch(r.ID, rn)
			return
		}
		_ = log.Close()
	}
	m.teardownNetwork(r.ID)
	_, _ = m.store.Update(r.ID, func(r Record) Record {
		r.State.Status, r.State.Pid, r.State.ExitCode, r.State.FinishedAt = container.StateExited, 0, lostExitCode, m.now().UTC()
		return r
	})
	if r.HostConfig.AutoRemove {
		_ = m.removeLocked(ctx, r)
	}
}
