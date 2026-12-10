package containerd

import (
	"context"
	"fmt"
	"syscall"
	"time"

	"github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/pkg/cio"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/containerd/v2/pkg/oci"
	"github.com/containerd/errdefs"
	"github.com/containerd/platforms"
	"github.com/moby/moby/api/types/image"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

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
	return containers.ImageInfo{ID: g.Target.Digest.String(), Name: g.Names[0], Platform: platforms.Format(p), Config: cfg.Config.ImageConfig}, nil
}

// runPlatform is the requested platform, else the engine's own, if its
// content is present. Like dockerd, a foreign-only image is "not found" so
// the client pulls the native variant.
func runPlatform(mans []image.ManifestSummary, want string) (ocispec.Platform, bool) {
	m := platforms.Default()
	if want != "" {
		p, err := platforms.Parse(want)
		if err != nil {
			return ocispec.Platform{}, false
		}
		m = platforms.Only(p)
	}
	for _, s := range mans {
		if s.Available && s.ImageData != nil && m.Match(s.ImageData.Platform) {
			return s.ImageData.Platform, true
		}
	}
	return ocispec.Platform{}, false
}

// Create makes the containerd container with a fresh snapshot.
func (r runtime) Create(ctx context.Context, s containers.CreateSpec) error {
	ctx = r.bg(ctx)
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
	_, err = r.b.client.NewContainer(ctx, s.ID,
		client.WithImage(img),
		client.WithSnapshotter(snapshotter),
		client.WithNewSnapshot(s.ID, img),
		client.WithRuntime(runcRuntime, nil),
		client.WithContainerLabels(labels),
		client.WithNewSpec(opts...),
	)
	return err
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
		return []cio.Opt{cio.WithStreams(nil, io.Stdout, nil), cio.WithTerminal}
	}
	return []cio.Opt{cio.WithStreams(nil, io.Stdout, io.Stderr)}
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
	return nil
}

// task wraps a containerd task; Exited fires after the task is deleted
// (its output fully copied).
type task struct {
	t         client.Task
	namespace string
	exited    chan containers.Exit
}

func newTask(ctx context.Context, ns string, t client.Task, statusC <-chan client.ExitStatus) *task {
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
	if _, err := w.t.Delete(ctx); err != nil && !errdefs.IsNotFound(err) {
		time.Sleep(rewaitBackoff)
		_, _ = w.t.Delete(ctx)
	}
	at := st.ExitTime()
	if at.IsZero() {
		at = time.Now()
	}
	w.send(containers.Exit{Code: int(st.ExitCode()), At: at})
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
func (w *task) Signal(ctx context.Context, sig syscall.Signal) error {
	err := w.t.Kill(namespaces.WithNamespace(context.WithoutCancel(ctx), w.namespace), sig)
	if errdefs.IsNotFound(err) {
		return nil
	}
	return err
}
