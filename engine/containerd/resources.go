package containerd

import (
	"context"
	"fmt"
	"slices"

	"github.com/containerd/containerd/v2/client"
	ctrs "github.com/containerd/containerd/v2/core/containers"
	"github.com/containerd/containerd/v2/pkg/oci"
	"github.com/containerd/errdefs"
	specs "github.com/opencontainers/runtime-spec/specs-go"
)

// withResources sets the spec's cgroup limits (memory, CPU, pids, block
// I/O), keeping the rest of its resources (the device rules).
func withResources(res *specs.LinuxResources) oci.SpecOpts {
	return func(_ context.Context, _ oci.Client, _ *ctrs.Container, s *specs.Spec) error {
		if res == nil {
			return nil
		}
		if s.Linux == nil {
			s.Linux = &specs.Linux{}
		}
		if s.Linux.Resources == nil {
			s.Linux.Resources = &specs.LinuxResources{}
		}
		lr := s.Linux.Resources
		lr.Memory, lr.CPU, lr.Pids, lr.BlockIO = res.Memory, res.CPU, res.Pids, res.BlockIO
		return nil
	}
}

// UpdateResources sets res in the container's spec, for its next start,
// then on its task if one runs. A task that refuses the values gets the
// old spec back, so nothing changes; a task that has exited but is not yet
// deleted only needs the spec, as dockerd does for a stopped container.
func (r runtime) UpdateResources(ctx context.Context, id string, res *specs.LinuxResources) error {
	if res == nil {
		return nil
	}
	ctx = r.bg(ctx)
	c, err := r.b.client.LoadContainer(ctx, id)
	if err != nil {
		return fmt.Errorf("load container: %w", err)
	}
	old, err := c.Spec(ctx)
	if err != nil {
		return fmt.Errorf("read spec: %w", err)
	}
	if err := c.Update(ctx, client.UpdateContainerOpts(client.WithSpec(specCopy(old), withResources(res)))); err != nil {
		return fmt.Errorf("update spec: %w", err)
	}
	if err := updateTask(ctx, c, res); err != nil {
		if rerr := c.Update(context.WithoutCancel(ctx), client.UpdateContainerOpts(client.WithSpec(old))); rerr != nil {
			return fmt.Errorf("%w (and restoring the spec: %v)", err, rerr)
		}
		return err
	}
	return nil
}

func updateTask(ctx context.Context, c client.Container, res *specs.LinuxResources) error {
	task, err := c.Task(ctx, nil)
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load task: %w", err)
	}
	if err := task.Update(ctx, client.WithResources(res)); err != nil {
		if st, serr := task.Status(ctx); serr == nil && st.Status == client.Stopped {
			return nil
		}
		return fmt.Errorf("update task: %w", err)
	}
	return nil
}

// specCopy copies s down to the resources withResources sets, so the
// original stays as it was for a rollback.
func specCopy(s *oci.Spec) *oci.Spec {
	next := *s
	if s.Linux != nil {
		l := *s.Linux
		if l.Resources != nil {
			lr := *l.Resources
			l.Resources = &lr
		}
		next.Linux = &l
	}
	return &next
}

// SetPIDNamespace implements containers.Runtime: the spec's PID namespace
// becomes path, for the next start.
func (r runtime) SetPIDNamespace(ctx context.Context, id, path string) error {
	ctx = r.bg(ctx)
	c, err := r.b.client.LoadContainer(ctx, id)
	if err != nil {
		return fmt.Errorf("load container: %w", err)
	}
	old, err := c.Spec(ctx)
	if err != nil {
		return fmt.Errorf("read spec: %w", err)
	}
	next := specCopy(old)
	if next.Linux != nil {
		next.Linux.Namespaces = slices.Clone(next.Linux.Namespaces)
	}
	opt := oci.WithLinuxNamespace(specs.LinuxNamespace{Type: specs.PIDNamespace, Path: path})
	if err := c.Update(ctx, client.UpdateContainerOpts(client.WithSpec(next, opt))); err != nil {
		return fmt.Errorf("update spec: %w", err)
	}
	return nil
}
