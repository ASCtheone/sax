package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

// maxBackoff caps the wait before a crashing container restarts.
const maxBackoff = 5 * time.Minute

// run is one run of a container: what the engine has for it now.
type run struct {
	id      string
	attempt int
	state   ContainerState
	probes  *prober
	// msgFile is the node file the run writes its termination message
	// to, and msgRead whether its state's Message has been read from it
	msgFile string
	msgRead bool
	// previous is the run before, while it is kept (for its exit)
	previous *ContainerState
	// applied is the resources its container has (nil: not known, as
	// for a run adopted after the agent restarted)
	applied *corev1.ResourceRequirements
}

// worker runs one pod: its sandbox, init containers and containers.
type worker struct {
	a   *Agent
	uid types.UID
	vol *volumes

	sandbox          *run
	inits, main, eph map[string]*run // eph: the ephemeral containers
	// waiting is why a container isn't running yet (an image pull
	// failure, a bad config), and backoff when it may try again
	waiting map[string]corev1.ContainerStateWaiting
	backoff map[string]time.Time
	failed  bool // an init container failed and won't run again, or the pod's deadline passed
	// reason and message say why the pod failed, if the agent failed it
	reason, message string
	started         time.Time
	// runtime is the pod's runtime handler, once known; vm: the pod runs
	// in one micro-VM, its sandbox's (vmpod.go)
	runtime string
	vm      bool
	// mountErr is the last FailedMount event's message, not to repeat it
	mountErr string
	// hostNet: the pod is on the node's network, its IP the node's
	hostNet bool
	// alloc is the resources allocated to each container (resize.go),
	// and resize how the pod's resize stands
	alloc  map[string]corev1.ResourceRequirements
	resize resizeState
}

func newWorker(a *Agent, uid types.UID) *worker {
	w := &worker{a: a, uid: uid, vol: newVolumes(a.engine, a.objs, a.allocatable), inits: map[string]*run{}, main: map[string]*run{}, eph: map[string]*run{},
		waiting: map[string]corev1.ContainerStateWaiting{}, backoff: map[string]time.Time{}, alloc: map[string]corev1.ResourceRequirements{}}
	w.vol.pull = func(ctx context.Context, image string, policy corev1.PullPolicy) error {
		_, err := a.ensureImage(ctx, image, policy, nil)
		return err
	}
	return w
}

// adopt takes over the pod's containers the engine has (after the agent
// restarted): the latest run of each.
func (w *worker) adopt(states []ContainerState) {
	for _, st := range states {
		attempt, _ := strconv.Atoi(st.Labels[restartLabel])
		r := &run{id: st.ID, attempt: attempt, state: st}
		name := st.Labels[containerLabel]
		switch {
		case name == sandboxName:
			if w.sandbox == nil || attempt > w.sandbox.attempt {
				w.sandbox = r
			}
		case st.Labels[ephemeralLabel] == "true":
			if old := w.eph[name]; old == nil || attempt > old.attempt {
				w.eph[name] = r
			}
		case st.Labels[initLabel] == "true":
			if old := w.inits[name]; old == nil || attempt > old.attempt {
				w.inits[name] = r
			}
		default:
			if old := w.main[name]; old == nil || attempt > old.attempt {
				w.main[name] = r
			}
		}
		if w.started.IsZero() || (!st.StartedAt.IsZero() && st.StartedAt.Before(w.started)) {
			w.started = st.StartedAt
		}
	}
}

// sync moves the pod toward its spec, and is whether the worker is done
// (the pod is gone, and so are its containers).
func (w *worker) sync(ctx context.Context, p *corev1.Pod) (bool, error) {
	if p == nil || p.DeletionTimestamp != nil {
		return w.terminate(ctx, p)
	}
	if w.started.IsZero() {
		w.started = w.a.now()
	}
	w.hostNet = p.Spec.HostNetwork
	if err := w.refresh(ctx); err != nil {
		return false, err
	}
	w.recordTerminations(ctx, p)
	if w.pastDeadline(p) {
		if err := w.exceedDeadline(ctx, p); err != nil {
			return false, err
		}
	}
	if !w.terminal(p) && !w.failed {
		if err := w.resolveRuntime(ctx, p); err != nil {
			w.waitAll(p, "ContainerCreating", err.Error())
		} else if err := w.vol.ensure(ctx, p); err != nil {
			w.failedMount(p, err)
			w.waitAll(p, "ContainerCreating", err.Error())
		} else if err := w.step(ctx, p); err != nil {
			return false, err
		}
	} else if w.sandbox != nil && w.sandbox.state.Running {
		// finished: free its network
		if err := w.a.engine.Stop(ctx, w.sandbox.id, 0); err != nil && !isNotFound(err) {
			return false, err
		}
	}
	w.recordTerminations(ctx, p) // of runs that ended at once
	return false, w.writeStatus(ctx, p)
}

// resolveRuntime finds the pod's runtime handler: runc, or saxvm where
// the engine has a micro-VM runtime.
func (w *worker) resolveRuntime(ctx context.Context, p *corev1.Pod) error {
	if w.runtime != "" {
		return nil
	}
	handler := RuntimeRunc
	if rc := p.Spec.RuntimeClassName; rc != nil && *rc != "" {
		h, err := w.a.objs.RuntimeHandler(ctx, *rc)
		if err != nil {
			return fmt.Errorf("runtime class %s: %w", *rc, err)
		}
		handler = h
	}
	switch {
	case handler == RuntimeSaxVM && !w.a.vm:
		return fmt.Errorf("this node's engine has no micro-VM runtime for runtime class %s", *p.Spec.RuntimeClassName)
	case handler != RuntimeRunc && handler != RuntimeSaxVM && handler != RuntimeTestHandler:
		return fmt.Errorf("runtime handler %q isn't supported (only %s and %s are)", handler, RuntimeRunc, RuntimeSaxVM)
	}
	if handler == RuntimeTestHandler {
		handler = RuntimeRunc
	}
	w.runtime, w.vm = handler, handler == RuntimeSaxVM
	return nil
}

// refresh reads the state of the containers it runs.
func (w *worker) refresh(ctx context.Context) error {
	runs := []*run{w.sandbox}
	for _, r := range w.inits {
		runs = append(runs, r)
	}
	for _, r := range w.main {
		runs = append(runs, r)
	}
	for _, r := range w.eph {
		runs = append(runs, r)
	}
	for _, r := range runs {
		if r == nil {
			continue
		}
		st, err := w.a.engine.Inspect(ctx, r.id)
		if isNotFound(err) {
			st = ContainerState{ID: r.id, Labels: r.state.Labels, ExitCode: 137, Error: "the container is gone",
				StartedAt: r.state.StartedAt, FinishedAt: w.a.now()}
		} else if err != nil {
			return err
		}
		st.Message = r.state.Message
		r.state = st
	}
	return nil
}

// step starts what should run next.
func (w *worker) step(ctx context.Context, p *corev1.Pod) error {
	if err := w.ensureSandbox(ctx, p); err != nil {
		return err
	}
	if w.sandbox == nil || !w.sandbox.state.Running {
		return nil
	}
	if err := w.actuate(ctx, p); err != nil {
		return err
	}
	if !w.initsDone(p) {
		return w.stepInits(ctx, p)
	}
	if err := w.stepSidecars(ctx, p); err != nil {
		return err
	}
	for i := range p.Spec.Containers {
		if err := w.stepContainer(ctx, p, &p.Spec.Containers[i], w.main, false); err != nil {
			return err
		}
	}
	return w.stepEphemeral(ctx, p)
}

// ensureSandbox starts the pod's sandbox, again (with every container) if
// it stopped.
func (w *worker) ensureSandbox(ctx context.Context, p *corev1.Pod) error {
	w.hostNet = p.Spec.HostNetwork
	if w.sandbox != nil && w.sandbox.state.Running {
		return nil
	}
	attempt := 0
	if w.sandbox != nil {
		attempt = w.sandbox.attempt + 1
		w.a.logf("pod %s/%s: its sandbox stopped; starting it again", p.Namespace, p.Name)
		if err := w.removeAll(ctx, p, w.a.grace(p)); err != nil {
			return err
		}
	}
	if _, err := w.a.ensureImage(ctx, w.a.opts.PauseImage, corev1.PullIfNotPresent, nil); err != nil {
		w.waitAll(p, "ContainerCreating", "pull the sandbox image: "+err.Error())
		return nil
	}
	sb := sandboxSpec(p, w.a.opts.PauseImage, attempt)
	sb.Domainname = podDomain(p, w.a.opts.ClusterDomain)
	if w.a.opts.PodNetwork != nil {
		sb.Ports = nil // the node's iptables publish them (startServices): by address and protocol
	}
	sb.NetworkMode = w.a.podNet
	if p.Spec.HostNetwork {
		sb = hostNetSandbox(sb)
	}
	if w.vm {
		sb = vmSandbox(sb, p) // the sandbox boots the pod's VM
	}
	id, err := w.a.engine.Create(ctx, containerName(p, sandboxName, attempt), sb)
	if err == nil {
		err = w.a.engine.Start(ctx, id)
	}
	if err != nil {
		w.a.recorder().Eventf(p, corev1.EventTypeWarning, reasonFailedCreateSandB, "Failed to create pod sandbox: %v", err)
		w.waitAll(p, "ContainerCreating", "start the sandbox: "+err.Error())
		if id != "" {
			_ = w.a.engine.Remove(ctx, id)
		}
		return nil
	}
	st, err := w.a.engine.Inspect(ctx, id)
	if err != nil {
		return err
	}
	w.sandbox = &run{id: id, attempt: attempt, state: st}
	w.waiting = map[string]corev1.ContainerStateWaiting{}
	return nil
}

// initsDone is whether every init container has succeeded.
func (w *worker) initsDone(p *corev1.Pod) bool {
	for i := range p.Spec.InitContainers {
		c := &p.Spec.InitContainers[i]
		if !initDone(c, w.inits[c.Name]) {
			return false
		}
	}
	return true
}

// stepInits runs the init containers in order, one at a time.
func (w *worker) stepInits(ctx context.Context, p *corev1.Pod) error {
	for i := range p.Spec.InitContainers {
		c := &p.Spec.InitContainers[i]
		r := w.inits[c.Name]
		if initDone(c, r) {
			if err := w.stepContainer(ctx, p, c, w.inits, true); err != nil { // a sidecar's probes
				return err
			}
			continue
		}
		if r != nil && !r.state.Running && !r.state.FinishedAt.IsZero() && restartPolicy(p, c) == corev1.RestartPolicyNever {
			w.failed = true
			return nil
		}
		return w.stepContainer(ctx, p, c, w.inits, true)
	}
	return nil
}

// stepContainer starts c if it has never run, restarts it if it exited
// and the restart policy says so (after its back-off), and runs its
// probes if it is running.
func (w *worker) stepContainer(ctx context.Context, p *corev1.Pod, c *corev1.Container, runs map[string]*run, init bool) error {
	r := runs[c.Name]
	plain := init && !isSidecar(c) // an init container that runs to completion
	switch {
	case r == nil:
		return w.start(ctx, p, c, runs, 0, init)
	case r.state.Running:
		if plain || r.probes == nil {
			return nil
		}
		v := r.probes.run(ctx, c, r.state.StartedAt, w.a.now(), w.a.probe(r.id, c, w.podIP()))
		for _, msg := range v.unhealthy {
			w.containerEvent(p, c, init, corev1.EventTypeWarning, reasonUnhealthy, "%s", msg)
		}
		if v.kill {
			w.a.logf("pod %s/%s: container %s: %s; restarting it", p.Namespace, p.Name, c.Name, v.why)
			w.containerEvent(p, c, init, corev1.EventTypeNormal, reasonKilling, "Container %s %s, will be restarted", c.Name, v.why)
			return w.a.engine.Stop(ctx, r.id, w.preStop(ctx, p, c.Name, r.id, init, w.a.grace(p)))
		}
		return nil
	case r.state.Created:
		return w.a.engine.Start(ctx, r.id)
	case !restarts(restartPolicy(p, c), r.state.ExitCode, plain):
		return nil
	}
	if until, ok := w.backoff[c.Name]; !ok {
		w.backoff[c.Name] = r.state.FinishedAt.Add(w.a.backoffFor(r.attempt))
		if w.a.now().Before(w.backoff[c.Name]) {
			w.containerEvent(p, c, init, corev1.EventTypeWarning, reasonBackOff, "Back-off restarting failed container %s in pod %s_%s(%s)", c.Name, p.Name, p.Namespace, p.UID)
		}
		return nil
	} else if w.a.now().Before(until) {
		return nil
	}
	return w.start(ctx, p, c, runs, r.attempt+1, init)
}

// restarts is whether a container that exited with code is run again.
func restarts(policy corev1.RestartPolicy, code int, init bool) bool {
	switch {
	case policy == corev1.RestartPolicyAlways:
		return !init || code != 0
	case policy == corev1.RestartPolicyOnFailure:
		return code != 0
	}
	return false
}

// start creates and starts c's run attempt, keeping the run before it
// (for its exit) and removing older ones.
func (w *worker) start(ctx context.Context, p *corev1.Pod, c *corev1.Container, runs map[string]*run, attempt int, init bool) error {
	delete(w.backoff, c.Name)
	if err := w.pullImage(ctx, p, c, init); err != nil {
		reason := "ErrImagePull"
		if errors.Is(err, errNeverPull) {
			reason = "ErrImageNeverPull"
		}
		w.containerEvent(p, c, init, corev1.EventTypeWarning, reasonFailed, "Error: %s", reason)
		w.containerEvent(p, c, init, corev1.EventTypeNormal, reasonBackOff, "Back-off pulling image %q", c.Image)
		w.waiting[c.Name] = corev1.ContainerStateWaiting{Reason: reason, Message: err.Error()}
		w.backoff[c.Name] = w.a.now().Add(w.a.backoffFor(attempt))
		return nil
	}
	roots, err := w.volumeRoots(ctx, p, c)
	if err != nil {
		w.containerEvent(p, c, init, corev1.EventTypeWarning, reasonFailed, "Error: %v", err)
		w.waiting[c.Name] = corev1.ContainerStateWaiting{Reason: "CreateContainerConfigError", Message: err.Error()}
		return nil
	}
	for name, dir := range w.a.memoryVolumes(p) {
		roots[name] = dir
	}
	spec, err := containerSpec(ctx, w.a.objs, withHostIP(p, w.a.hostIP()), c, w.sandbox.id, w.podIP(), attempt, init, w.a.allocatable(), roots)
	res := w.allocated(c)
	spec.Resources = cgroupResources(res)
	if w.vm {
		spec = vmMember(spec) // in the sandbox's VM
	}
	if err == nil && !mountsResolvConf(c) {
		var conf string
		if conf, err = w.a.writeResolvConf(p); conf != "" {
			spec.Binds = append(spec.Binds, conf+":/etc/resolv.conf:ro")
		}
	}
	if err == nil && managesEtcHosts(p, c) {
		var hosts string
		if hosts, err = w.a.writeEtcHosts(p, w.podIP()); hosts != "" {
			spec.Binds = append(spec.Binds, hosts+":/etc/hosts")
		}
	}
	if err != nil {
		w.containerEvent(p, c, init, corev1.EventTypeWarning, reasonFailed, "Error: %v", err)
		w.waiting[c.Name] = corev1.ContainerStateWaiting{Reason: "CreateContainerConfigError", Message: err.Error()}
		return nil
	}
	msgFile, err := w.a.terminationFile(p, c.Name, attempt)
	if err != nil {
		return fmt.Errorf("container %s's termination message file: %w", c.Name, err)
	}
	spec = withTermination(spec, c, msgFile)
	if isEphemeral(p, c.Name) {
		spec.Labels[ephemeralLabel] = "true"
	}
	old := runs[c.Name]
	id, err := w.a.engine.Create(ctx, containerName(p, c.Name, attempt), spec)
	if err == nil {
		err = w.a.engine.Start(ctx, id)
	}
	if err != nil {
		w.containerEvent(p, c, init, corev1.EventTypeWarning, reasonFailed, "Error: %v", err)
		w.waiting[c.Name] = corev1.ContainerStateWaiting{Reason: "CreateContainerError", Message: err.Error()}
		if id != "" {
			_ = w.a.engine.Remove(ctx, id)
		}
		return nil
	}
	delete(w.waiting, c.Name)
	w.containerEvent(p, c, init, corev1.EventTypeNormal, reasonCreated, "Created container: %s", c.Name)
	w.containerEvent(p, c, init, corev1.EventTypeNormal, reasonStarted, "Started container %s", c.Name)
	st, err := w.a.engine.Inspect(ctx, id)
	if err != nil {
		return err
	}
	r := &run{id: id, attempt: attempt, state: st, probes: newProber(c), msgFile: msgFile, applied: &res}
	if old != nil {
		prev := old.state
		r.previous = &prev
		if old.previous != nil {
			_ = w.a.engine.Remove(ctx, old.previous.ID)
		}
	}
	runs[c.Name] = r
	if err := w.postStart(ctx, p, c, id, init); err != nil {
		w.a.logf("pod %s/%s: container %s: postStart hook: %v; killing it", p.Namespace, p.Name, c.Name, err)
		return w.a.engine.Stop(ctx, id, w.a.grace(p))
	}
	return nil
}

// network is the run that holds the pod's network: its sandbox (a
// micro-VM pod's VM).
func (w *worker) network() *run {
	return w.sandbox
}

// podIP is the pod's IP while its network is up.
func (w *worker) podIP() string {
	if r := w.network(); r != nil && r.state.Running {
		if w.hostNet {
			return w.a.hostIP()
		}
		return r.state.IP
	}
	return ""
}

// waitAll sets why the pod's containers wait.
func (w *worker) waitAll(p *corev1.Pod, reason, msg string) {
	for _, cs := range [][]corev1.Container{p.Spec.InitContainers, p.Spec.Containers} {
		for _, c := range cs {
			w.waiting[c.Name] = corev1.ContainerStateWaiting{Reason: reason, Message: msg}
		}
	}
}

// terminal is whether the pod has finished: it won't run again.
func (w *worker) terminal(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

// terminate stops and removes the pod's containers and volumes, and, if
// the pod is still there (terminating), deletes it.
func (w *worker) terminate(ctx context.Context, p *corev1.Pod) (bool, error) {
	grace := time.Duration(0)
	if p != nil {
		grace = w.a.grace(p)
		if g := p.DeletionGracePeriodSeconds; g != nil {
			grace = time.Duration(*g) * time.Second
		}
	}
	if err := w.removeAll(ctx, p, grace); err != nil {
		return false, err
	}
	if w.sandbox != nil {
		if err := w.a.engine.Remove(ctx, w.sandbox.id); err != nil && !isNotFound(err) {
			return false, err
		}
		w.sandbox = nil
	}
	if p == nil {
		return true, w.a.removeVolumes(ctx, w.uid)
	}
	if err := w.vol.remove(ctx, p); err != nil {
		return false, err
	}
	if w.a.opts.DataDir != "" {
		if err := w.a.unmountMemory(p.UID); err != nil {
			return false, err
		}
		if err := os.RemoveAll(w.a.podDir(p.UID)); err != nil {
			return false, err
		}
	}
	return true, w.a.finishDelete(ctx, p)
}

// removeAll stops (within grace) and removes every container of the pod
// (nil: gone) but the sandbox.
func (w *worker) removeAll(ctx context.Context, p *corev1.Pod, grace time.Duration) error {
	for i, runs := range []map[string]*run{w.main, w.inits, w.eph} {
		for name, r := range runs {
			if r.state.Running {
				w.killing(p, name, i == 1)
				left := w.preStop(ctx, p, name, r.id, i == 1, grace)
				if err := w.a.engine.Stop(ctx, r.id, left); err != nil && !isNotFound(err) {
					return fmt.Errorf("stop %s: %w", name, err)
				}
			}
			for _, id := range []string{r.id, prevID(r)} {
				if id == "" {
					continue
				}
				if err := w.a.engine.Remove(ctx, id); err != nil && !isNotFound(err) {
					return fmt.Errorf("remove %s: %w", name, err)
				}
			}
			delete(runs, name)
		}
	}
	return nil
}

func prevID(r *run) string {
	if r.previous == nil {
		return ""
	}
	return r.previous.ID
}
