package containers

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/api/types/volume"

	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/volumes"
)

// VolumeCreate implements api.VolumeBackend.
func (m *Manager) VolumeCreate(_ context.Context, req volume.CreateRequest) (volume.Volume, error) {
	if req.Driver != "" && req.Driver != volumes.Driver {
		return volume.Volume{}, errs.NotFound(fmt.Sprintf("error looking up volume plugin %s: plugin %q not found", req.Driver, req.Driver))
	}
	m.volMu.Lock()
	defer m.volMu.Unlock()
	v, err := m.createVolume(req.Name, req.Labels, req.DriverOpts)
	if err != nil {
		return volume.Volume{}, err
	}
	return m.volumeAPI(v, false), nil
}

// VolumeInspect implements api.VolumeBackend.
func (m *Manager) VolumeInspect(_ context.Context, name string) (volume.Volume, error) {
	v, err := m.vols.Get(name)
	if err != nil {
		return volume.Volume{}, err
	}
	return m.volumeAPI(v, false), nil
}

// VolumeList implements api.VolumeBackend.
func (m *Manager) VolumeList(_ context.Context, filters map[string][]string) (volume.ListResponse, error) {
	for k := range filters {
		switch k {
		case "name", "label", "dangling", "driver":
		default:
			return volume.ListResponse{}, errs.Invalid(fmt.Sprintf("invalid filter '%s'", k))
		}
	}
	out := volume.ListResponse{Volumes: []volume.Volume{}, Warnings: []string{}}
	for _, v := range m.vols.List() {
		used := len(m.volumeUsers(v.Name)) > 0
		if anyMatch(filters["name"], func(s string) bool { return strings.Contains(v.Name, s) }) &&
			anyMatch(filters["driver"], func(s string) bool { return s == volumes.Driver }) &&
			anyMatch(filters["dangling"], func(s string) bool { return (s == "true" || s == "1") == !used }) &&
			allMatch(filters["label"], func(s string) bool { return hasLabel(v.Labels, s) }) {
			out.Volumes = append(out.Volumes, m.volumeAPI(v, false))
		}
	}
	return out, nil
}

// VolumeRemove implements api.VolumeBackend: a volume any container
// mounts, running or not, stays.
func (m *Manager) VolumeRemove(_ context.Context, name string, force bool) error {
	m.volMu.Lock()
	defer m.volMu.Unlock()
	if _, err := m.vols.Get(name); err != nil {
		if force && errs.IsNotFound(err) {
			return nil
		}
		return err
	}
	if users := m.volumeUsers(name); len(users) > 0 {
		return errs.Conflict(fmt.Sprintf("remove %s: volume is in use - %v", name, users))
	}
	return m.removeVolume(name)
}

// VolumePrune implements api.VolumeBackend: unused anonymous volumes go,
// and named ones too with all=true (API 1.42 and later).
func (m *Manager) VolumePrune(_ context.Context, filters map[string][]string) (volume.PruneReport, error) {
	if _, ok := filters["until"]; ok { // dockerd has no until for volumes
		return volume.PruneReport{}, errs.Invalid("invalid filter 'until'")
	}
	pf, err := newPruneFilter(filters, "all")
	if err != nil {
		return volume.PruneReport{}, err
	}
	all := len(filters["all"]) > 0 && (filters["all"][0] == "true" || filters["all"][0] == "1")
	m.volMu.Lock()
	defer m.volMu.Unlock()
	report := volume.PruneReport{VolumesDeleted: []string{}}
	for _, v := range m.vols.List() {
		if (!all && !v.Anonymous()) || len(m.volumeUsers(v.Name)) > 0 || !pf.ok(v.Created, v.Labels) {
			continue
		}
		size := m.vols.Size(v.Name)
		if err := m.removeVolume(v.Name); err == nil {
			report.VolumesDeleted = append(report.VolumesDeleted, v.Name)
			report.SpaceReclaimed += uint64(size)
		}
	}
	m.events.Publish(events.VolumeEventType, events.ActionPrune, "", map[string]string{"reclaimed": strconv.FormatUint(report.SpaceReclaimed, 10)})
	return report, nil
}

func (m *Manager) volumeAPI(v volumes.Volume, usage bool) volume.Volume {
	out := volume.Volume{Name: v.Name, Driver: volumes.Driver, Mountpoint: m.vols.Path(v.Name), Scope: "local",
		CreatedAt: v.Created.Format(time.RFC3339), Labels: nonNilMap(v.Labels), Options: nonNilMap(v.Options)}
	if usage {
		out.UsageData = &volume.UsageData{RefCount: int64(len(m.volumeUsers(v.Name))), Size: m.vols.Size(v.Name)}
	}
	return out
}
