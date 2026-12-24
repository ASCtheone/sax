package cmm

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// PortMover is sax's port takeover (POST /sax/containers/{id}/ports/takeover):
// id takes over from's published ports with their listeners open.
type PortMover interface {
	TakeoverPorts(ctx context.Context, id, from string) error
}

// Rollout defaults: how long a new container gets to become healthy, and
// how long one without a healthcheck must keep running.
const (
	DefaultRolloutTimeout = 2 * time.Minute
	defaultMinReady       = 5 * time.Second
	rolloutSuffix         = "-rollout"
)

// errNotReady is a new container that failed its rollout: it exited or
// turned unhealthy.
var errNotReady = errors.New("not ready")

// startFirst says whether s can be updated start-first (the new container
// serves before the old one stops) and, when not, why.
func (r *Runner) startFirst(s types.ServiceConfig) (bool, string) {
	order := ""
	if s.Deploy != nil && s.Deploy.UpdateConfig != nil {
		order = s.Deploy.UpdateConfig.Order
	}
	switch order {
	case "stop-first":
		return false, "update_config.order is stop-first"
	case "start-first":
		return true, ""
	}
	switch {
	case s.NetworkMode == "host" || strings.HasPrefix(s.NetworkMode, "service:") || strings.HasPrefix(s.NetworkMode, "container:"):
		return false, "network_mode " + s.NetworkMode
	case r.joinedBy(s.Name):
		return false, "another service joins its network"
	}
	for _, v := range s.Volumes {
		if (v.Type == types.VolumeTypeVolume || v.Type == types.VolumeTypeBind) && !v.ReadOnly {
			return false, "it writes to " + v.Type + " " + v.Source + " (two copies at once could corrupt it; set update_config.order: start-first to allow)"
		}
	}
	return true, ""
}

// joinedBy reports whether a service uses network_mode service:name.
func (r *Runner) joinedBy(name string) bool {
	for _, s := range r.Project.Services {
		if s.NetworkMode == "service:"+name {
			return true
		}
	}
	return false
}

// rollout replaces old start-first: a new container starts beside it
// (without host ports), and once it is ready it takes over old's
// published ports, so no connection is refused; then old stops. If the
// new container is not ready in time, it is removed and old keeps
// serving.
func (r *Runner) rollout(ctx context.Context, old container.Summary, opts client.ContainerCreateOptions, o UpOptions) error {
	name := opts.Name
	oldInsp, err := r.Engine.ContainerInspect(ctx, old.ID, client.ContainerInspectOptions{})
	if err != nil {
		return fmt.Errorf("inspect %s: %w", name, err)
	}
	if !samePorts(oldInsp.Container.HostConfig, opts.HostConfig) {
		r.say("Container", name, "Recreate (its published ports changed)")
		return r.replace(ctx, old, opts)
	}
	publishes := len(oldInsp.Container.HostConfig.PortBindings) > 0 || oldInsp.Container.HostConfig.PublishAllPorts
	if publishes && r.Ports == nil {
		return fmt.Errorf("rollout %s: this engine has no port takeover (a sax engine is needed)", name)
	}
	next := withoutPorts(opts)
	next.Name = name + rolloutSuffix
	r.removeLeftover(ctx, next.Name)
	res, err := r.Engine.ContainerCreate(ctx, next)
	if err != nil {
		return fmt.Errorf("create %s: %w", next.Name, err)
	}
	r.say("Container", next.Name, "Created")
	if err := r.start(ctx, res.ID, next.Name); err != nil {
		r.discard(res.ID, next.Name)
		return err
	}
	if err := r.awaitReady(ctx, res.ID, next.Name, o); err != nil {
		r.discard(res.ID, next.Name)
		return fmt.Errorf("rollout %s: %w; %s keeps serving", name, err, name)
	}
	if publishes {
		if err := r.Ports.TakeoverPorts(ctx, res.ID, old.ID); err != nil {
			r.discard(res.ID, next.Name)
			return fmt.Errorf("rollout %s: take over its ports: %w", name, err)
		}
		r.say("Container", next.Name, "Serving "+name+"'s ports")
	}
	if err := r.removeContainer(ctx, old, false); err != nil {
		return err
	}
	if _, err := r.Engine.ContainerRename(ctx, res.ID, client.ContainerRenameOptions{NewName: name}); err != nil {
		return fmt.Errorf("rename %s to %s: %w", next.Name, name, err)
	}
	r.say("Container", name, "Rolled out")
	return nil
}

// replace is the stop-first update: remove old, create and start anew.
func (r *Runner) replace(ctx context.Context, old container.Summary, opts client.ContainerCreateOptions) error {
	if err := r.removeContainer(ctx, old, false); err != nil {
		return err
	}
	res, err := r.Engine.ContainerCreate(ctx, opts)
	if err != nil {
		return fmt.Errorf("create %s: %w", opts.Name, err)
	}
	r.say("Container", opts.Name, "Recreated")
	return r.start(ctx, res.ID, opts.Name)
}

// awaitReady waits until id is healthy (with a healthcheck) or has kept
// running for the minimum time (without one).
func (r *Runner) awaitReady(ctx context.Context, id, name string, o UpOptions) error {
	timeout := o.RolloutTimeout
	if timeout <= 0 {
		timeout = DefaultRolloutTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	minReady := o.MinReady
	if minReady <= 0 {
		minReady = defaultMinReady
	}
	var runningSince time.Time
	for {
		insp, err := r.Engine.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			return fmt.Errorf("inspect %s: %w", name, err)
		}
		st := insp.Container.State
		switch {
		case st == nil || st.Status == container.StateExited || st.Status == container.StateDead || st.Restarting:
			return fmt.Errorf("%s %w: it stopped", name, errNotReady)
		case st.Health != nil && st.Health.Status == container.Unhealthy:
			return fmt.Errorf("%s %w: unhealthy", name, errNotReady)
		case st.Health != nil && st.Health.Status == container.Healthy:
			r.say("Container", name, "Healthy")
			return nil
		case st.Health == nil && st.Running:
			if runningSince.IsZero() {
				runningSince = now()
			} else if now().Sub(runningSince) >= minReady {
				r.say("Container", name, "Running")
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s %w within %s", name, errNotReady, timeout)
		case <-after(pollInterval):
		}
	}
}

// now and after are the clock, replaced in tests.
var (
	now   = time.Now
	after = time.After
)

// discard removes a failed new container, whatever the caller's context.
func (r *Runner) discard(id, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := r.Engine.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true}); err != nil {
		fmt.Fprintf(r.Out, "remove %s: %v\n", name, err)
		return
	}
	r.say("Container", name, "Removed")
}

// removeLeftover removes a new container an interrupted rollout left.
func (r *Runner) removeLeftover(ctx context.Context, name string) {
	insp, err := r.Engine.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		return
	}
	r.discard(insp.Container.ID, name)
}

// withoutPorts is opts with no host ports: the new container must not
// bind them while the old one holds them.
func withoutPorts(opts client.ContainerCreateOptions) client.ContainerCreateOptions {
	out := opts
	if opts.HostConfig != nil {
		hc := *opts.HostConfig
		hc.PortBindings, hc.PublishAllPorts = nil, false
		out.HostConfig = &hc
	}
	return out
}

// samePorts compares the published ports of two host configs.
func samePorts(a, b *container.HostConfig) bool {
	pa, pb := network.PortMap{}, network.PortMap{}
	allA, allB := false, false
	if a != nil {
		pa, allA = maps.Clone(a.PortBindings), a.PublishAllPorts
	}
	if b != nil {
		pb, allB = maps.Clone(b.PortBindings), b.PublishAllPorts
	}
	if allA != allB || len(pa) != len(pb) {
		return false
	}
	for k, va := range pa {
		vb, ok := pb[k]
		if !ok || !reflect.DeepEqual(normalBindings(va), normalBindings(vb)) {
			return false
		}
	}
	return true
}

// normalBindings treats "-p 80" sent as nil or as one empty binding alike.
func normalBindings(bs []network.PortBinding) []network.PortBinding {
	if len(bs) == 0 {
		return []network.PortBinding{{}}
	}
	return bs
}
