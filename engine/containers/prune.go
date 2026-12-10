package containers

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

// pruneFilter is a prune's filters with dockerd's rules: until (created
// before), label and label! (all must hold).
type pruneFilter struct {
	until    time.Time
	label    []string
	labelNot []string
}

// newPruneFilter validates filters; keys beyond until, label and label!
// must be among extra.
func newPruneFilter(filters map[string][]string, extra ...string) (pruneFilter, error) {
	for k := range filters {
		switch {
		case k == "until" || k == "label" || k == "label!" || slices.Contains(extra, k):
		default:
			return pruneFilter{}, errs.Invalid(fmt.Sprintf("invalid filter '%s'", k))
		}
	}
	until, err := untilTime(filters["until"])
	if err != nil {
		return pruneFilter{}, err
	}
	return pruneFilter{until: until, label: filters["label"], labelNot: filters["label!"]}, nil
}

func (f pruneFilter) ok(created time.Time, labels map[string]string) bool {
	return (f.until.IsZero() || created.Before(f.until)) &&
		allMatch(f.label, func(v string) bool { return hasLabel(labels, v) }) &&
		allMatch(f.labelNot, func(v string) bool { return !hasLabel(labels, v) })
}

// PruneContainers implements api.ContainerBackend: stopped containers the
// filters select go, and their writable layers count as reclaimed.
func (m *Manager) PruneContainers(ctx context.Context, filters map[string][]string) (container.PruneReport, error) {
	fl, err := newPruneFilter(filters)
	if err != nil {
		return container.PruneReport{}, err
	}
	report := container.PruneReport{ContainersDeleted: []string{}}
	for _, r := range m.store.List() {
		if !fl.ok(r.Created, r.Config.Labels) {
			continue
		}
		r, unlock, err := m.locked(r.ID)
		if err != nil {
			continue
		}
		if !m.isRunning(r.ID) {
			size, _ := m.rt.Usage(ctx, r.ID)
			if m.removeLocked(ctx, r) == nil {
				report.ContainersDeleted = append(report.ContainersDeleted, r.ID)
				report.SpaceReclaimed += uint64(max(size, 0))
			}
		}
		unlock()
	}
	return report, nil
}
