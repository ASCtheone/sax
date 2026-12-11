package cmm

import (
	"context"
	"fmt"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// waitDependencies blocks until each dependency of s meets its condition:
// service_started (already, by graph order), service_healthy or
// service_completed_successfully. A missing optional dependency is skipped.
func (r *Runner) waitDependencies(ctx context.Context, s types.ServiceConfig) error {
	for _, name := range sortedKeys(s.DependsOn) {
		d := s.DependsOn[name]
		if d.Condition == types.ServiceConditionStarted || d.Condition == "" {
			continue
		}
		cs, err := r.serviceContainers(ctx, name)
		if err != nil {
			return err
		}
		if len(cs) == 0 {
			if !d.Required {
				continue
			}
			return fmt.Errorf("service %q depends on %q, which has no container", s.Name, name)
		}
		for _, c := range cs {
			if err := r.waitCondition(ctx, c.ID, displayName(c), d.Condition); err != nil {
				return fmt.Errorf("dependency failed to start: %w", err)
			}
		}
	}
	return nil
}

func (r *Runner) waitCondition(ctx context.Context, id, name, cond string) error {
	reported := false
	for {
		res, err := r.Engine.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			return fmt.Errorf("inspect %s: %w", name, err)
		}
		st := res.Container.State
		done, err := conditionMet(name, cond, st)
		if done || err != nil {
			if err == nil {
				r.say("Container", name, conditionWord(cond))
			}
			return err
		}
		if !reported {
			r.say("Container", name, "Waiting")
			reported = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func conditionWord(cond string) string {
	switch cond {
	case types.ServiceConditionHealthy:
		return "Healthy"
	case "ready":
		return "Ready"
	}
	return "Exited"
}

// conditionMet: dockerd's states, as compose reads them.
func conditionMet(name, cond string, st *container.State) (bool, error) {
	if st == nil {
		return false, nil
	}
	switch cond {
	case types.ServiceConditionHealthy:
		if st.Health == nil {
			return false, fmt.Errorf("container %s has no healthcheck configured", name)
		}
		switch st.Health.Status {
		case container.Healthy:
			return true, nil
		case container.Unhealthy:
			return false, fmt.Errorf("container %s is unhealthy", name)
		}
		if !st.Running && !st.Restarting {
			return false, fmt.Errorf("container %s exited (%d)", name, st.ExitCode)
		}
		return false, nil
	case "ready": // --wait: running, and healthy if it has a healthcheck
		if st.Health != nil {
			return conditionMet(name, types.ServiceConditionHealthy, st)
		}
		if st.Running {
			return true, nil
		}
		if st.Restarting || st.Status == container.StateCreated {
			return false, nil
		}
		return false, fmt.Errorf("container %s exited (%d)", name, st.ExitCode)
	case types.ServiceConditionCompletedSuccessfully:
		if st.Running || st.Restarting || st.Status == container.StateCreated {
			return false, nil
		}
		if st.ExitCode != 0 {
			return false, fmt.Errorf("service %s didn't complete successfully: exit %d", name, st.ExitCode)
		}
		return true, nil
	}
	return false, fmt.Errorf("unknown depends_on condition %q", cond)
}
