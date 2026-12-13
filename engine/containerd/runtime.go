package containerd

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/containerd/containerd/v2/client"
	ctrs "github.com/containerd/containerd/v2/core/containers"
	"github.com/containerd/containerd/v2/pkg/cio"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/containerd/v2/pkg/oci"
	"github.com/containerd/errdefs"
	"github.com/containerd/platforms"
	"github.com/moby/moby/api/types/image"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/containers"
	"github.com/asc/sax/engine/errs"
)

const (
	runcRuntime  = "io.containerd.runc.v2"
	engineLabel  = "io.sax.engine"
	cleanupLimit = 30 * time.Second

	rewaitAttempts = 10
	rewaitBackoff  = 500 * time.Millisecond
	lostCode       = 255
)

// Runtime adapts the backend to containers.Runtime.
func (b *Backend) Runtime() containers.Runtime { return runtime{b} }

type runtime struct{ b *Backend }

// bg is a namespaced context that outlives the HTTP request: tasks and
// their wait loops must not die with it.
func (r runtime) bg(ctx context.Context) context.Context {
	return namespaces.WithNamespace(context.WithoutCancel(ctx), r.b.namespace)
}

// ResolveImage finds a local image and the platform to run.
func (r runtime) ResolveImage(ctx context.Context, ref, platform string) (containers.ImageInfo, error) {
	ctx = r.bg(ctx)
	g, err := r.b.findImage(ctx, ref)
	if err != nil {
		return containers.ImageInfo{}, err
	}
	mans := r.b.manifests(ctx, g.Names[0], g.Target)
	p, ok := runPlatform(mans, platform)
	if !ok {
		return containers.ImageInfo{}, errs.NotFound("No such image: " + ref)
	}
	cfg := r.b.configFor(ctx, g, p)
	if cfg == nil {
		return containers.ImageInfo{}, errs.NotFound("No such image: " + ref)
	}
	return containers.ImageInfo{ID: g.Target.Digest.String(), Name: preferredName(g.Names), Platform: platforms.Format(p), Config: cfg.Config.ImageConfig,
		Healthcheck: cfg.Config.Healthcheck, Shell: cfg.Config.Shell}, nil
}

// runPlatform is the requested platform, else the engine's own, if its
// content is present. Like dockerd, a foreign-only image is "not found" so
// the client pulls the native variant.
func runPlatform(mans []image.ManifestSummary, want string) (ocispec.Platform, bool) {
	var m platforms.MatchComparer = platforms.Default()
	if want != "" {
		p, err := platforms.Parse(want)
		if err != nil {
			return ocispec.Platform{}, false
		}
		m = platforms.Only(p)
	}
	return bestMatch(mans, m)
}

// Create makes the containerd container with a fresh snapshot.
func (r runtime) Create(ctx context.Context, s containers.CreateSpec) error {
	ctx, done, err := r.leased(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	defer done()
	rec, err := r.b.client.ImageService().Get(ctx, s.ImageName)
	if err != nil {
		return fmt.Errorf("image %s: %w", familiar(s.ImageName), err)
	}
	p, err := platforms.Parse(s.Platform)
	if err != nil {
		return fmt.Errorf("platform %q: %w", s.Platform, err)
	}
	img := client.NewImageWithPlatform(r.b.client, rec, platforms.Only(p))
	if ok, _ := img.IsUnpacked(ctx, snapshotter); !ok {
		if err := img.Unpack(ctx, snapshotter); err != nil {
			return fmt.Errorf("unpack %s: %w", familiar(s.ImageName), err)
		}
	}
	labels := map[string]string{engineLabel: "1"}
	for k, v := range s.Labels {
		labels[k] = v
	}
	opts := append([]oci.SpecOpts{oci.WithImageConfig(img)}, specOpts(s)...)
	shim := s.Runtime
	if shim == "" {
		return errors.New("create container: no runtime")
	}
	c, err := r.b.client.NewContainer(ctx, s.ID,
		client.WithImage(img),
		withInitSnapshot(s.ID, img),
		client.WithRuntime(shim, nil),
		client.WithContainerLabels(labels),
		client.WithNewSpec(opts...),
	)
	if err != nil {
		return err
	}
	if err := r.copyUp(ctx, s); err != nil {
		_ = c.Delete(context.WithoutCancel(ctx), client.WithSnapshotCleanup)
		return err
	}
	return nil
}

// Start creates and starts the task with output to io.
func (r runtime) Start(ctx context.Context, id string, io containers.StdIO) (containers.Task, error) {
	ctx = r.bg(ctx)
	c, err := r.b.client.LoadContainer(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("load container: %w", err)
	}
	task, err := c.NewTask(ctx, cio.NewCreator(streamOpts(io)...))
	if err != nil {
		return nil, err
	}
	statusC, err := task.Wait(ctx)
	if err != nil {
		_, _ = task.Delete(ctx, client.WithProcessKill)
		return nil, fmt.Errorf("wait task: %w", err)
	}
	if err := task.Start(ctx); err != nil {
		_, _ = task.Delete(ctx, client.WithProcessKill)
		return nil, err
	}
	return newTask(ctx, r.b.namespace, task, statusC), nil
}

// Reattach adopts a task that outlived the engine.
func (r runtime) Reattach(ctx context.Context, id string, io containers.StdIO) (containers.Task, error) {
	ctx = r.bg(ctx)
	c, err := r.b.client.LoadContainer(ctx, id)
	if err != nil {
		return nil, errs.NotFound("no container " + id)
	}
	task, err := c.Task(ctx, cio.NewAttach(streamOpts(io)...))
	if err != nil {
		return nil, errs.NotFound("no task for " + id)
	}
	statusC, err := task.Wait(ctx)
	if err != nil {
		return nil, fmt.Errorf("wait task: %w", err)
	}
	return newTask(ctx, r.b.namespace, task, statusC), nil
}

func streamOpts(io containers.StdIO) []cio.Opt {
	if io.TTY {
		return []cio.Opt{cio.WithStreams(io.Stdin, io.Stdout, nil), cio.WithTerminal}
	}
	return []cio.Opt{cio.WithStreams(io.Stdin, io.Stdout, io.Stderr)}
}

// Exec runs an extra process in a running container, with the container's
// process settings as the base (like dockerd).
func (r runtime) Exec(ctx context.Context, id, execID string, s containers.ExecSpec, io containers.StdIO) (containers.Task, error) {
	ctx = r.bg(ctx)
	c, err := r.b.client.LoadContainer(ctx, id)
	if err != nil {
		return nil, errs.Conflict("container " + id + " is not running")
	}
	t, err := c.Task(ctx, nil)
	if err != nil {
		return nil, errs.Conflict("container " + id + " is not running")
	}
	spec, err := t.Spec(ctx)
	if err != nil {
		return nil, fmt.Errorf("task spec: %w", err)
	}
	info, err := c.Info(ctx)
	if err != nil {
		return nil, fmt.Errorf("container info: %w", err)
	}
	proc, err := execProcess(ctx, r.b.client, &info, spec, s)
	if err != nil {
		return nil, err
	}
	p, err := t.Exec(ctx, execID, proc, cio.NewCreator(streamOpts(io)...))
	if err != nil {
		return nil, err
	}
	statusC, err := p.Wait(ctx)
	if err != nil {
		_, _ = p.Delete(ctx, client.WithProcessKill)
		return nil, fmt.Errorf("wait exec: %w", err)
	}
	if err := p.Start(ctx); err != nil {
		_, _ = p.Delete(ctx, client.WithProcessKill)
		return nil, err
	}
	return newTask(ctx, r.b.namespace, p, statusC), nil
}

func clone(s []string) []string { return append([]string(nil), s...) }

// execProcess derives the exec's process from the container's spec.
func execProcess(ctx context.Context, cl oci.Client, info *ctrs.Container, base *oci.Spec, s containers.ExecSpec) (*specs.Process, error) {
	spec := *base
	proc := *base.Process
	proc.Args = s.Args
	proc.Terminal = s.TTY
	proc.Env = append([]string(nil), base.Process.Env...)
	if c := base.Process.Capabilities; c != nil { // options edit these in place
		proc.Capabilities = &specs.LinuxCapabilities{
			Bounding: clone(c.Bounding), Effective: clone(c.Effective), Inheritable: clone(c.Inheritable),
			Permitted: clone(c.Permitted), Ambient: clone(c.Ambient),
		}
	}
	if s.Cwd != "" {
		proc.Cwd = s.Cwd
	}
	spec.Process = &proc
	var opts []oci.SpecOpts
	if s.TTY {
		opts = append(opts, oci.WithEnv([]string{"TERM=xterm"}))
	}
	opts = append(opts, oci.WithEnv(s.Env))
	if s.User != "" {
		opts = append(opts, oci.WithUser(s.User), oci.WithAdditionalGIDs(s.User))
	}
	if s.Privileged {
		opts = append(opts, oci.WithAllKnownCapabilities)
	}
	for _, o := range opts {
		if err := o(ctx, cl, info, &spec); err != nil {
			return nil, errs.Invalid("exec: " + err.Error())
		}
	}
	return spec.Process, nil
}

// Usage implements containers.Runtime: the container snapshot's own size.
// It follows the caller's context: measuring walks the writable layer.
func (r runtime) Usage(ctx context.Context, id string) (int64, error) {
	u, err := r.b.client.SnapshotService(snapshotter).Usage(namespaces.WithNamespace(ctx, r.b.namespace), id)
	if err != nil {
		return 0, fmt.Errorf("snapshot usage %s: %w", id, err)
	}
	return u.Size, nil
}

// Delete removes the task (killing it), the container and its snapshot.
func (r runtime) Delete(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(r.bg(ctx), cleanupLimit)
	defer cancel()
	c, err := r.b.client.LoadContainer(ctx, id)
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load container: %w", err)
	}
	if task, err := c.Task(ctx, nil); err == nil {
		if _, err := task.Delete(ctx, client.WithProcessKill); err != nil && !errdefs.IsNotFound(err) {
			return fmt.Errorf("delete task: %w", err)
		}
	}
	if err := c.Delete(ctx, client.WithSnapshotCleanup); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("delete container: %w", err)
	}
	return r.removeInitSnapshot(ctx, id)
}

// task wraps a containerd task; Exited fires after the task is deleted
// (its output fully copied).
type task struct {
	t         client.Process
	namespace string
	exited    chan containers.Exit
}

func newTask(ctx context.Context, ns string, t client.Process, statusC <-chan client.ExitStatus) *task {
	w := &task{t: t, namespace: ns, exited: make(chan containers.Exit, 1)}
	go w.watch(ctx, statusC)
	return w
}

// watch reports the exit. A Wait error means the connection to containerd
// broke (engine shutdown, containerd restart), not that the task ended:
// it reattaches, and if that keeps failing it reports nothing, leaving the
// container running for the next engine's reconcile.
func (w *task) watch(ctx context.Context, statusC <-chan client.ExitStatus) {
	for attempt := 0; ; attempt++ {
		st := <-statusC
		if st.Error() == nil {
			w.report(ctx, st)
			return
		}
		if attempt >= rewaitAttempts {
			return
		}
		time.Sleep(rewaitBackoff * time.Duration(attempt+1))
		next, err := w.t.Wait(ctx)
		if err != nil {
			if errdefs.IsNotFound(err) {
				w.send(containers.Exit{Code: lostCode, At: time.Now()})
				return
			}
			statusC = failed(err)
			continue
		}
		statusC = next
	}
}

// report deletes the stopped task (which waits for its output to be
// copied) and sends the exit.
func (w *task) report(ctx context.Context, st client.ExitStatus) {
	oom := w.oomKilled(ctx) // its cgroup goes with the task
	if _, err := w.t.Delete(ctx); err != nil && !errdefs.IsNotFound(err) {
		time.Sleep(rewaitBackoff)
		_, _ = w.t.Delete(ctx)
	}
	at := st.ExitTime()
	if at.IsZero() {
		at = time.Now()
	}
	w.send(containers.Exit{Code: int(st.ExitCode()), At: at, OOMKilled: oom})
}

func (w *task) send(e containers.Exit) {
	w.exited <- e
	close(w.exited)
}

// failed is a status channel that reports err once.
func failed(err error) <-chan client.ExitStatus {
	ch := make(chan client.ExitStatus, 1)
	ch <- *client.NewExitStatus(lostCode, time.Time{}, err)
	return ch
}

func (w *task) Pid() int                       { return int(w.t.Pid()) }
func (w *task) Exited() <-chan containers.Exit { return w.exited }
func (w *task) Resize(ctx context.Context, width, height uint32) error {
	return w.t.Resize(namespaces.WithNamespace(context.WithoutCancel(ctx), w.namespace), width, height)
}

func (w *task) CloseStdin(ctx context.Context) error {
	err := w.t.CloseIO(namespaces.WithNamespace(context.WithoutCancel(ctx), w.namespace), client.WithStdinCloser)
	if errdefs.IsNotFound(err) {
		return nil
	}
	return err
}

func (w *task) Signal(ctx context.Context, sig syscall.Signal) error {
	err := w.t.Kill(namespaces.WithNamespace(context.WithoutCancel(ctx), w.namespace), sig)
	if errdefs.IsNotFound(err) {
		return nil
	}
	return err
}

// whole is the container's task; an exec process has no pause or pids.
func (w *task) whole() (client.Task, error) {
	t, ok := w.t.(client.Task)
	if !ok {
		return nil, fmt.Errorf("%w: not a container task", errdefs.ErrNotImplemented)
	}
	return t, nil
}

func (w *task) ctx(ctx context.Context) context.Context {
	return namespaces.WithNamespace(context.WithoutCancel(ctx), w.namespace)
}

func (w *task) Pause(ctx context.Context) error {
	t, err := w.whole()
	if err != nil {
		return err
	}
	return t.Pause(w.ctx(ctx))
}

func (w *task) Resume(ctx context.Context) error {
	t, err := w.whole()
	if err != nil {
		return err
	}
	return t.Resume(w.ctx(ctx))
}

func (w *task) Pids(ctx context.Context) ([]int, error) {
	t, err := w.whole()
	if err != nil {
		return nil, err
	}
	ps, err := t.Pids(w.ctx(ctx))
	if err != nil {
		return nil, err
	}
	out := make([]int, len(ps))
	for i, p := range ps {
		out[i] = int(p.Pid)
	}
	return out, nil
}
