package containers

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
	evbus "github.com/asc/sax/engine/events"
	"github.com/asc/sax/engine/networks"
	"github.com/asc/sax/engine/ports"
	"github.com/asc/sax/engine/volumes"
)

const (
	defaultStopTimeout = 10 // seconds
	killWait           = 10 * time.Second
	lostExitCode       = 255 // the task vanished while the engine was down
)

// Manager implements api.ContainerBackend over a Runtime.
type Manager struct {
	store  *Store
	rt     Runtime
	nets   *networks.Manager
	ports  *ports.Proxy
	vols   *volumes.Store
	events *evbus.Bus
	// policy restarts: pending timers and the current backoff, under mu
	restarts map[string]*pendingRestart
	backoff  map[string]time.Duration
	volMu    sync.Mutex // volume use changes: taken before mu, never under it
	now      func() time.Time
	pinPID   func(pid int) (alive func() bool, release func(), err error) // pins a --pid container: target
	cgroups  Cgroups
	runtimes Runtimes // --runtime and --isolation vm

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
	// stopHealth ends the health monitor (nil without one), under mu
	stopHealth context.CancelFunc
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
// Deps is what a Manager works with.
type Deps struct {
	Store    *Store
	Runtime  Runtime
	Networks *networks.Manager
	Ports    *ports.Proxy
	Volumes  *volumes.Store
	Events   *evbus.Bus // nil: no events
	Cgroups  *Cgroups   // nil: every controller, all CPUs (tests)
	Runtimes *Runtimes  // nil: runc alone
}

// NewManager adopts what outlived the engine and serves containers.
func NewManager(ctx context.Context, d Deps) *Manager {
	store, rt, nets := d.Store, d.Runtime, d.Networks
	runtimes := DefaultRuntimes()
	if d.Runtimes != nil {
		runtimes = *d.Runtimes
	}
	m := &Manager{runtimes: runtimes, store: store, rt: rt, nets: nets, ports: d.Ports, vols: d.Volumes, events: d.Events, now: time.Now, pinPID: pinProcess, cgroups: cgroupsOr(d.Cgroups),
		tasks: map[string]*running{}, notes: map[string]*notifier{}, ops: map[string]*sync.Mutex{},
		hubs: map[string]*hub{}, execs: map[string]*execRec{}, netMu: map[string]*sync.Mutex{},
		restarts: map[string]*pendingRestart{}, backoff: map[string]time.Duration{}}
	nets.SetResolver(m.resolveName)
	boot := m.reconcile(ctx)
	nets.Adopt(m.attachedNetworks())
	m.bootStart(boot)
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
	if err := validateRestart(hc); err != nil {
		return container.CreateResponse{}, err
	}
	if err := validateHealth(cfg.Healthcheck); err != nil {
		return container.CreateResponse{}, err
	}
	if err := m.validateNamespaces(hc); err != nil {
		return container.CreateResponse{}, err
	}
	res, resWarnings, err := checkResources(hc.Resources, m.cgroups, false)
	if err != nil {
		return container.CreateResponse{}, errs.Invalid(err.Error())
	}
	hc.Resources = defaultSwap(res)
	if _, err := linuxResources(hc.Resources); err != nil { // devices must exist
		return container.CreateResponse{}, errs.Invalid(err.Error())
	}
	if _, err := ParseSecurityOpt(hc.SecurityOpt); err != nil {
		return container.CreateResponse{}, errs.Invalid(err.Error())
	}
	eps, err := m.netConfig(&cfg, &hc, o.Req.NetworkingConfig)
	if err != nil {
		return container.CreateResponse{}, err
	}
	cfg.Env = m.sandboxEnv(cfg.Env, hc)
	// after netConfig: --network <host network's ID> is "host" by now
	rtName, _, err := m.runtimes.Resolve(hc)
	if err != nil {
		return container.CreateResponse{}, err
	}
	hc.Runtime = rtName // inspect shows it, as dockerd's
	if err := m.checkJoins(hc); err != nil {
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
	mreq, err := parseMounts(cfg, hc, img.Config.Volumes)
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
	r, undoVolumes, err := m.storeWithMounts(r, mreq)
	if err != nil {
		return container.CreateResponse{}, err
	}
	if err := m.writeNetFiles(r); err != nil { // bind mount sources must exist
		m.unstore(r.ID, undoVolumes)
		return container.CreateResponse{}, err
	}
	spec, err := m.createSpec(r)
	if err != nil {
		m.unstore(r.ID, undoVolumes)
		return container.CreateResponse{}, err
	}
	if err := m.rt.Create(ctx, spec); err != nil {
		m.unstore(r.ID, undoVolumes)
		return container.CreateResponse{}, fmt.Errorf("create container: %w", err)
	}
	m.emit(r, events.ActionCreate, nil)
	return container.CreateResponse{ID: r.ID, Warnings: append(append([]string{}, resWarnings...), warnings...)}, nil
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
	if len(cfg.Shell) == 0 {
		cfg.Shell = slices.Clone(img.Shell)
	}
	cfg.Healthcheck = mergeHealth(img.Healthcheck, cfg.Healthcheck)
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

func (m *Manager) createSpec(r Record) (CreateSpec, error) {
	s := CreateSpec{
		ID: r.ID, ImageName: r.ImageName, Platform: r.Platform, Path: r.Path, Args: r.Args, Env: r.Config.Env,
		WorkingDir: r.Config.WorkingDir, User: r.Config.User, Hostname: r.Config.Hostname, Domainname: r.Config.Domainname,
		TTY: r.Config.Tty, OpenStdin: r.Config.OpenStdin, Privileged: r.HostConfig.Privileged,
		ReadOnly: r.HostConfig.ReadonlyRootfs,
		CapAdd:   r.HostConfig.CapAdd, CapDrop: r.HostConfig.CapDrop, Labels: r.Config.Labels, Sysctls: r.HostConfig.Sysctls,
		GroupAdd: r.HostConfig.GroupAdd,
		HostPID:  r.HostConfig.PidMode.IsHost(), HostCgroupns: r.HostConfig.CgroupnsMode.IsHost(),
	}
	m.netSpec(r, &s)
	s.Mounts = m.mountSpecs(r)
	s.Resources, _ = linuxResources(r.HostConfig.Resources) // checked at create
	s.Security, _ = ParseSecurityOpt(r.HostConfig.SecurityOpt)
	s.Security.SetPaths(r.HostConfig.MaskedPaths, r.HostConfig.ReadonlyPaths)
	shim, err := m.runtimes.Shim(r.HostConfig.Runtime)
	if err != nil {
		return CreateSpec{}, err
	}
	s.Runtime = shim
	if m.runtimes.IsVM(r.HostConfig.Runtime) && s.HostNetwork { // never a VM in the machine's network
		return CreateSpec{}, errs.Invalid("a container in its own VM (isolation vm) can't use the host network")
	}
	s.VMSandbox = m.vmSandbox(r)
	return s, nil
}

// StartContainer implements api.ContainerBackend.
func (m *Manager) StartContainer(ctx context.Context, ref string) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	if ev := m.exitingEvent(r.ID); ev != nil { // the old task's teardown decides
		<-ev.done
		if r, err = m.store.Get(r.ID); err != nil {
			return err
		}
	}
	if m.isRunning(r.ID) {
		return errs.NotModified("container already started")
	}
	if r, err = m.userStart(r); err != nil {
		return err
	}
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
	if err := m.volumeRestoring(r); err != nil {
		return err
	}
	pidAlive, unpin, err := m.joinPID(ctx, r)
	if err != nil {
		return m.startFailed(r.ID, err)
	}
	defer unpin()
	r, err = m.setupNetwork(ctx, r)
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
	if !pidAlive() { // the target exited while this started: its PID may be another process's now
		_ = task.Signal(ctx, syscall.SIGKILL)
		<-task.Exited()
		_ = log.Close()
		m.teardownNetwork(r.ID)
		return m.startFailed(r.ID, errs.Conflict("cannot join PID of a non running container: "+r.HostConfig.PidMode.Container()))
	}

	rn.task = task
	m.mu.Lock()
	_, err = m.store.Update(r.ID, func(r Record) Record {
		r.State = State{Status: container.StateRunning, Pid: task.Pid(), StartedAt: m.now().UTC(), Health: startingHealth(r)}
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
	if started, gerr := m.store.Get(r.ID); gerr == nil {
		m.startHealthLocked(started, rn)
	}
	m.mu.Unlock()
	m.emit(r, events.ActionStart, nil)
	m.emitMounts(r, events.ActionMount)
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
	// dockerd removes a --rm container whose start failed (docker run --rm
	// waits for that removal) after our op lock; a failed start is never
	// restarted by the policy.
	if uerr == nil {
		m.emit(r, events.ActionDie, map[string]string{"exitCode": strconv.Itoa(code)})
		m.afterExit(r, 0)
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
	if rn.stopHealth != nil {
		rn.stopHealth()
	}
	m.mu.Unlock()
	m.teardownNetwork(id) // still in m.tasks: a start waits for the exit event
	m.mu.Lock()
	delete(m.tasks, id)
	r, err := m.store.Update(id, func(r Record) Record {
		r.State.Status, r.State.Pid, r.State.ExitCode, r.State.FinishedAt = container.StateExited, 0, ex.Code, ex.At.UTC()
		r.State.OOMKilled = ex.OOMKilled
		r.State.Health = stoppedHealth(r.State.Health)
		if shouldRestart(r, ex.Code) { // set before die: compose inspects on it
			r.State.Status = container.StateRestarting
		}
		return r
	})
	if err == nil && ex.OOMKilled {
		m.emit(r, events.ActionOOM, nil)
	}
	if err == nil { // before the exit event: dockerd's order is kill, die, stop
		m.emit(r, events.ActionDie, map[string]string{"exitCode": strconv.Itoa(ex.Code)})
		m.emitMounts(r, events.ActionUnmount)
	}
	n := m.noteLocked(id)
	ev := n.exit
	n.exit = newEvent()
	ev.code = ex.Code
	close(ev.done)
	m.mu.Unlock()
	if err == nil {
		m.afterExit(r, ex.At.Sub(r.State.StartedAt))
	}
}

func (m *Manager) autoRemove(id string) {
	r, unlock, err := m.locked(id)
	if err != nil {
		return
	}
	defer unlock()
	if !m.isRunning(id) {
		_ = m.autoRemoveLocked(context.Background(), r)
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

// RemoveContainer implements api.ContainerBackend.
func (m *Manager) RemoveContainer(ctx context.Context, ref string, o api.RemoveOptions) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	if r.State.Status == container.StateRestarting && !o.Force {
		return errs.Conflict(fmt.Sprintf("cannot remove container \"/%s\": container is restarting: stop the container before removing or force remove", r.Name))
	}
	m.cancelRestart(r.ID)
	if task, ev := m.runningTask(r.ID); task != nil {
		if !o.Force && r.State.Status == container.StatePaused {
			return errs.Conflict(fmt.Sprintf("cannot remove container \"/%s\": container is paused and must be unpaused first", r.Name))
		}
		if !o.Force {
			return errs.Conflict(fmt.Sprintf("cannot remove container \"/%s\": container is running: stop the container before removing or force remove", r.Name))
		}
		if err := m.markManualStop(r.ID); err != nil { // its exit must not restart it
			return err
		}
		// dockerd kills a running container on rm -f, publishing kill
		// before die: watchers tell it from a crash by that
		m.emit(r, events.ActionKill, map[string]string{"signal": strconv.Itoa(int(syscall.SIGKILL))})
		if err := killTask(ctx, task, ev); err != nil {
			return err
		}
	}
	m.cancelRestart(r.ID)
	if err := m.removeLocked(ctx, r); err != nil {
		return err
	}
	if o.Volumes { // rm -v
		m.dropAnonymousVolumes(r)
	}
	return nil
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
	return m.forget(r.ID)
}

// autoRemoveLocked is the engine's own removal of a --rm container, which
// takes the container's anonymous volumes along, as Docker's does.
func (m *Manager) autoRemoveLocked(ctx context.Context, r Record) error {
	if err := m.removeLocked(ctx, r); err != nil {
		return err
	}
	m.dropAnonymousVolumes(r)
	return nil
}

// forget drops a removed container's record and state, and fires its
// removal (atomically for WaitContainer).
func (m *Manager) forget(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	final, _ := m.store.Get(id)
	if err := m.store.Remove(id); err != nil {
		return err
	}
	m.fireRemovedLocked(id, final.State.ExitCode, "", true)
	if p, ok := m.restarts[id]; ok {
		p.timer.Stop()
		delete(m.restarts, id)
	}
	delete(m.backoff, id)
	m.emit(final, events.ActionDestroy, nil)
	delete(m.ops, id)
	delete(m.hubs, id)
	delete(m.netMu, id)
	for eid, e := range m.execs {
		if e.containerID == id {
			delete(m.execs, eid)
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
	if err := m.store.Rename(r.ID, name); err != nil {
		return err
	}
	renamed := r
	renamed.Name = name
	m.emit(renamed, events.ActionRename, map[string]string{"oldName": "/" + r.Name})
	return nil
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
