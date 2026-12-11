package cmm

import (
	"context"
	"fmt"

	"github.com/compose-spec/compose-go/v2/graph"
	"github.com/compose-spec/compose-go/v2/types"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// DownOptions are docker compose down's flags that sax cmm takes.
type DownOptions struct {
	Volumes       bool // named volumes of the project too, and anonymous ones
	RemoveOrphans bool
}

// Down stops and removes the project's containers (dependents first),
// then its networks, and with Volumes its volumes.
func (r *Runner) Down(ctx context.Context, o DownOptions) error {
	err := graph.InDependencyOrder(ctx, r.Project, func(ctx context.Context, _ string, s types.ServiceConfig) error {
		cs, err := r.serviceContainers(ctx, s.Name)
		if err != nil {
			return err
		}
		for _, c := range cs {
			if err := r.removeContainer(ctx, c, o.Volumes); err != nil {
				return err
			}
		}
		return nil
	}, graph.InReverseOrder)
	if err != nil {
		return err
	}
	if err := r.removeRest(ctx, o); err != nil {
		return err
	}
	if err := r.removeNetworks(ctx); err != nil {
		return err
	}
	if o.Volumes {
		return r.removeVolumes(ctx)
	}
	return nil
}

// removeRest removes the project's containers the graph walk did not see:
// one-off ones, services outside the active profiles, and, with
// RemoveOrphans, those of services gone from the file (else a warning).
func (r *Runner) removeRest(ctx context.Context, o DownOptions) error {
	res, err := r.Engine.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: projectFilter(r.Project.Name, "")})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	for _, c := range res.Items {
		svc := c.Labels[labelService]
		_, active := r.Project.Services[svc]
		_, disabled := r.Project.DisabledServices[svc]
		if !active && !disabled && !o.RemoveOrphans {
			fmt.Fprintf(r.Out, "Found orphan container (%s) for this project. Remove it with --remove-orphans.\n", displayName(c))
			continue
		}
		if err := r.removeContainer(ctx, c, o.Volumes); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) removeNetworks(ctx context.Context) error {
	for _, key := range sortedKeys(r.Project.Networks) {
		n := r.Project.Networks[key]
		if n.External {
			continue
		}
		res, err := r.Engine.NetworkList(ctx, client.NetworkListOptions{Filters: projectFilter(r.Project.Name, "").Add("label", labelNetwork+"="+key)})
		if err != nil {
			return fmt.Errorf("list networks: %w", err)
		}
		for _, item := range res.Items {
			_, err := r.Engine.NetworkRemove(ctx, item.ID, client.NetworkRemoveOptions{})
			switch {
			case cerrdefs.IsNotFound(err):
				continue
			case cerrdefs.IsConflict(err) || cerrdefs.IsPermissionDenied(err): // endpoints left (orphans): as compose, warn
				fmt.Fprintf(r.Out, " ! Network   %-30s Resource is still in use\n", item.Name)
				continue
			case err != nil:
				return fmt.Errorf("remove network %s: %w", item.Name, err)
			}
			r.say("Network", item.Name, "Removed")
		}
	}
	return nil
}

func (r *Runner) removeVolumes(ctx context.Context) error {
	for _, key := range sortedKeys(r.Project.Volumes) {
		v := r.Project.Volumes[key]
		if v.External {
			continue
		}
		res, err := r.Engine.VolumeInspect(ctx, v.Name, client.VolumeInspectOptions{})
		if cerrdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect volume %s: %w", v.Name, err)
		}
		if res.Volume.Labels[labelProject] != r.Project.Name { // not ours: leave it, as compose does
			continue
		}
		if _, err := r.Engine.VolumeRemove(ctx, v.Name, client.VolumeRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("remove volume %s: %w", v.Name, err)
		}
		r.say("Volume", v.Name, "Removed")
	}
	return nil
}
