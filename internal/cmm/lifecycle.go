package cmm

import (
	"context"
	"fmt"

	"github.com/compose-spec/compose-go/v2/graph"
	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// Restart restarts the services' containers, dependencies first.
func (r *Runner) Restart(ctx context.Context, services []string) error {
	return r.eachContainer(ctx, services, false, func(c container.Summary) error {
		if _, err := r.Engine.ContainerRestart(ctx, c.ID, client.ContainerRestartOptions{}); err != nil {
			return fmt.Errorf("restart %s: %w", displayName(c), err)
		}
		r.say("Container", displayName(c), "Restarted")
		return nil
	})
}

// Stop stops the services' running containers, dependents first.
func (r *Runner) Stop(ctx context.Context, services []string) error {
	return r.eachContainer(ctx, services, true, func(c container.Summary) error {
		if c.State != container.StateRunning && c.State != container.StatePaused {
			return nil
		}
		if _, err := r.Engine.ContainerStop(ctx, c.ID, client.ContainerStopOptions{}); err != nil {
			return fmt.Errorf("stop %s: %w", displayName(c), err)
		}
		r.say("Container", displayName(c), "Stopped")
		return nil
	})
}

// Start starts the services' existing stopped containers, dependencies first.
func (r *Runner) Start(ctx context.Context, services []string) error {
	return r.eachContainer(ctx, services, false, func(c container.Summary) error {
		if c.State == container.StateRunning {
			return nil
		}
		return r.start(ctx, c.ID, displayName(c))
	})
}

// eachContainer runs fn on the containers of the named services (all when
// none), in dependency order or its reverse.
func (r *Runner) eachContainer(ctx context.Context, services []string, reverse bool, fn func(container.Summary) error) error {
	want := map[string]bool{}
	for _, s := range services {
		if _, err := r.Project.GetService(s); err != nil {
			return err
		}
		want[s] = true
	}
	var opts []func(*graph.Options)
	if reverse {
		opts = append(opts, graph.InReverseOrder)
	}
	return graph.InDependencyOrder(ctx, r.Project, func(ctx context.Context, _ string, s types.ServiceConfig) error {
		if len(want) > 0 && !want[s.Name] {
			return nil
		}
		cs, err := r.serviceContainers(ctx, s.Name)
		if err != nil {
			return err
		}
		for _, c := range cs {
			if err := fn(c); err != nil {
				return err
			}
		}
		return nil
	}, opts...)
}

// Pull pulls the images of the named services (all when none); services
// that only build are skipped.
func (r *Runner) Pull(ctx context.Context, services []string) error {
	for _, name := range r.selected(services) {
		s, err := r.Project.GetService(name)
		if err != nil {
			return err
		}
		if s.Image == "" {
			continue
		}
		if err := r.pull(ctx, s, s.Image); err != nil {
			return err
		}
	}
	return nil
}
