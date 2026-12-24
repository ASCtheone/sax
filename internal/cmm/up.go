package cmm

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/compose-spec/compose-go/v2/graph"
	"github.com/compose-spec/compose-go/v2/types"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// UpOptions are docker compose up's flags that sax cmm takes.
type UpOptions struct {
	ForceRecreate bool
	NoRecreate    bool
	RemoveOrphans bool
	Pull          string // always, missing (default), never
	Build         bool   // build images before starting (--build)
	NoBuild       bool   // never build, even a missing image (--no-build)
	Wait          bool   // after up, wait until running/healthy (--wait)
	WaitTimeout   time.Duration
	// Rollout updates changed services start-first where it is safe
	// (--rollout): see rollout.go.
	Rollout        bool
	RolloutTimeout time.Duration // for a new container to become ready
	MinReady       time.Duration // running without a healthcheck counts as ready after this
}

// pollInterval paces dependency conditions (healthy, completed).
var pollInterval = 500 * time.Millisecond

// Up creates or updates the project: networks, volumes, then each service
// once its dependencies meet their conditions.
func (r *Runner) Up(ctx context.Context, o UpOptions) error {
	if err := r.orphans(ctx, o.RemoveOrphans); err != nil {
		return err
	}
	if err := r.upServices(ctx, o); err != nil {
		return err
	}
	if !o.Wait {
		return nil
	}
	if o.WaitTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.WaitTimeout)
		defer cancel()
	}
	return r.waitReady(ctx)
}

// waitReady is --wait: every container running, healthy where it has a
// healthcheck; a one-shot that others need completed may have exited 0.
func (r *Runner) waitReady(ctx context.Context) error {
	completes := map[string]bool{}
	for _, s := range r.Project.Services {
		for dep, d := range s.DependsOn {
			if d.Condition == types.ServiceConditionCompletedSuccessfully {
				completes[dep] = true
			}
		}
	}
	for _, name := range r.Project.ServiceNames() {
		cs, err := r.serviceContainers(ctx, name)
		if err != nil {
			return err
		}
		for _, c := range cs {
			cond := "ready"
			if completes[name] {
				cond = types.ServiceConditionCompletedSuccessfully
			}
			if err := r.waitCondition(ctx, c.ID, displayName(c), cond); err != nil {
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return fmt.Errorf("timed out waiting for %s", displayName(c))
				}
				return err
			}
		}
	}
	return nil
}

// upServices converges each service of r.Project once its dependencies
// meet their conditions.
func (r *Runner) upServices(ctx context.Context, o UpOptions) error {
	if err := r.buildImages(ctx, o); err != nil {
		return err
	}
	if err := r.ensureNetworks(ctx); err != nil {
		return err
	}
	if err := r.ensureVolumes(ctx); err != nil {
		return err
	}
	return graph.InDependencyOrder(ctx, r.Project, func(ctx context.Context, _ string, s types.ServiceConfig) error {
		if err := r.waitDependencies(ctx, s); err != nil {
			return err
		}
		imageID, err := r.ensureImage(ctx, s, o.Pull)
		if err != nil {
			return err
		}
		return r.converge(ctx, s, imageID, o)
	})
}

// replicas is the service's scale (deploy.replicas or scale), default 1.
func replicas(s types.ServiceConfig) int {
	if s.Scale != nil {
		return *s.Scale
	}
	if s.Deploy != nil && s.Deploy.Replicas != nil {
		return *s.Deploy.Replicas
	}
	return 1
}

// serviceContainers lists s's containers (not one-off), by number.
func (r *Runner) serviceContainers(ctx context.Context, service string) ([]container.Summary, error) {
	res, err := r.Engine.ContainerList(ctx, client.ContainerListOptions{All: true,
		Filters: projectFilter(r.Project.Name, service).Add("label", labelOneoff+"=False")})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	items := res.Items
	sort.Slice(items, func(i, j int) bool { return number(items[i]) < number(items[j]) })
	return items, nil
}

func number(c container.Summary) int {
	n, _ := strconv.Atoi(c.Labels[labelNumber])
	return n
}

func displayName(c container.Summary) string {
	if len(c.Names) > 0 {
		return c.Names[0][1:]
	}
	return c.ID[:12]
}

func (r *Runner) converge(ctx context.Context, s types.ServiceConfig, imageID string, o UpOptions) error {
	hash, err := serviceHash(s)
	if err != nil {
		return err
	}
	existing, err := r.serviceContainers(ctx, s.Name)
	if err != nil {
		return err
	}
	want := replicas(s)
	joined, err := r.joinedContainer(ctx, s)
	if err != nil {
		return err
	}
	byNum := map[int]container.Summary{}
	for _, c := range existing {
		if n := number(c); n > want || n < 1 {
			if err := r.removeContainer(ctx, c, false); err != nil {
				return err
			}
			continue
		}
		byNum[number(c)] = c
	}
	for n := 1; n <= want; n++ {
		c, ok := byNum[n]
		stale := ok && !o.NoRecreate && (o.ForceRecreate || c.Labels[labelConfigHash] != hash ||
			(imageID != "" && c.Labels[labelImage] != imageID) || // a new image, as compose compares
			(joined != "" && c.HostConfig.NetworkMode != "container:"+joined)) // its network_mode service was recreated
		switch {
		case ok && !stale:
			if c.State == container.StateRunning {
				r.say("Container", displayName(c), "Running")
				continue
			}
			if err := r.start(ctx, c.ID, displayName(c)); err != nil {
				return err
			}
		case stale && o.Rollout && c.State == container.StateRunning:
			if err := r.update(ctx, s, c, n, hash, imageID, o); err != nil {
				return err
			}
		case stale:
			if err := r.removeContainer(ctx, c, false); err != nil {
				return err
			}
			if err := r.createStart(ctx, s, n, hash, imageID, "Recreated"); err != nil {
				return err
			}
		default:
			if err := r.createStart(ctx, s, n, hash, imageID, "Created"); err != nil {
				return err
			}
		}
	}
	return nil
}

// joinedContainer is the container s joins with network_mode service:x
// ("" for other modes), so up can tell when x was recreated under it.
func (r *Runner) joinedContainer(ctx context.Context, s types.ServiceConfig) (string, error) {
	svc, ok := strings.CutPrefix(s.NetworkMode, "service:")
	if !ok {
		return "", nil
	}
	return r.serviceContainerID(ctx, svc)
}

// serviceContainerID resolves a service:<name> reference: its running
// container, else its first.
func (r *Runner) serviceContainerID(ctx context.Context, svc string) (string, error) {
	cs, err := r.serviceContainers(ctx, svc)
	if err != nil {
		return "", err
	}
	if len(cs) == 0 {
		return "", fmt.Errorf("no container for service %q", svc)
	}
	for _, c := range cs {
		if c.State == container.StateRunning {
			return c.ID, nil
		}
	}
	return cs[0].ID, nil
}

// update replaces a running, stale container for up --rollout:
// start-first where that is safe, else stop-first.
func (r *Runner) update(ctx context.Context, s types.ServiceConfig, c container.Summary, n int, hash, imageID string, o UpOptions) error {
	opts, err := createOptions(r.Project, s, n, hash, imageID, func(svc string) (string, error) {
		return r.serviceContainerID(ctx, svc)
	})
	if err != nil {
		return err
	}
	if ok, why := r.startFirst(s); !ok {
		r.say("Container", opts.Name, "Recreate ("+why+")")
		return r.replace(ctx, c, opts)
	}
	return r.rollout(ctx, c, opts, o)
}

func (r *Runner) createStart(ctx context.Context, s types.ServiceConfig, n int, hash, imageID, what string) error {
	opts, err := createOptions(r.Project, s, n, hash, imageID, func(svc string) (string, error) {
		return r.serviceContainerID(ctx, svc)
	})
	if err != nil {
		return err
	}
	res, err := r.Engine.ContainerCreate(ctx, opts)
	if err != nil {
		return fmt.Errorf("create %s: %w", opts.Name, err)
	}
	r.say("Container", opts.Name, what)
	return r.start(ctx, res.ID, opts.Name)
}

func (r *Runner) start(ctx context.Context, id, name string) error {
	if _, err := r.Engine.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	r.say("Container", name, "Started")
	return nil
}

// removeContainer stops and removes c (and its anonymous volumes with
// volumes).
func (r *Runner) removeContainer(ctx context.Context, c container.Summary, volumes bool) error {
	name := displayName(c)
	if c.State == container.StateRunning || c.State == container.StatePaused || c.State == container.StateRestarting {
		if _, err := r.Engine.ContainerStop(ctx, c.ID, client.ContainerStopOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("stop %s: %w", name, err)
		}
		r.say("Container", name, "Stopped")
	}
	if _, err := r.Engine.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: volumes}); err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("remove %s: %w", name, err)
	}
	r.say("Container", name, "Removed")
	return nil
}

// orphans: containers of the project for services no longer in it.
func (r *Runner) orphans(ctx context.Context, remove bool) error {
	res, err := r.Engine.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: projectFilter(r.Project.Name, "")})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	known := map[string]bool{}
	for _, name := range r.Project.ServiceNames() {
		known[name] = true
	}
	for name := range r.Project.DisabledServices {
		known[name] = true
	}
	for _, c := range res.Items {
		if known[c.Labels[labelService]] {
			continue
		}
		if !remove {
			fmt.Fprintf(r.Out, "Found orphan container (%s) for this project. Remove it with --remove-orphans.\n", displayName(c))
			continue
		}
		if err := r.removeContainer(ctx, c, false); err != nil {
			return err
		}
	}
	return nil
}

// sayMu serializes progress lines from services converging in parallel.
var sayMu sync.Mutex

// buildImages builds, one at a time and once per image, the images up
// needs: missing ones, or all with --build or pull_policy: build.
func (r *Runner) buildImages(ctx context.Context, o UpOptions) error {
	if o.NoBuild {
		return nil
	}
	built := map[string]bool{}
	for _, name := range r.Project.ServiceNames() {
		s := r.Project.Services[name]
		img := imageName(r.Project, s)
		if s.Build == nil || built[img] {
			continue
		}
		_, present, err := r.imageID(ctx, img)
		if err != nil {
			return err
		}
		if o.Build || !present || s.PullPolicy == types.PullPolicyBuild {
			if err := r.buildService(ctx, s, BuildOptions{}); err != nil {
				return err
			}
			built[img] = true
		}
	}
	return nil
}
