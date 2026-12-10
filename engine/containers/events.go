package containers

import (
	"maps"
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/api/types/mount"

	evbus "github.com/asc/sax/engine/events"
	"github.com/asc/sax/engine/volumes"
)

// SubscribeEvents implements api.EventBackend.
func (m *Manager) SubscribeEvents(filters map[string][]string) ([]events.Message, <-chan events.Message, func(), error) {
	f, err := evbus.NewFilter(filters)
	if err != nil {
		return nil, nil, nil, err
	}
	if m.events == nil {
		ch := make(chan events.Message)
		return nil, ch, func() {}, nil
	}
	past, live, cancel := m.events.Subscribe(f)
	return past, live, cancel, nil
}

// emit publishes a container event with dockerd's attributes: the
// container's labels, its name and image, and extra.
func (m *Manager) emit(r Record, action events.Action, extra map[string]string) {
	attrs := make(map[string]string, len(r.Config.Labels)+2+len(extra))
	maps.Copy(attrs, r.Config.Labels)
	attrs["name"], attrs["image"] = r.Name, r.Config.Image
	maps.Copy(attrs, extra)
	m.events.Publish(events.ContainerEventType, action, r.ID, attrs)
}

// emitNetwork publishes a network event.
func (m *Manager) emitNetwork(action events.Action, id, name string, extra map[string]string) {
	attrs := map[string]string{"name": name, "type": "bridge"}
	maps.Copy(attrs, extra)
	m.events.Publish(events.NetworkEventType, action, id, attrs)
}

// emitVolume publishes a volume event.
func (m *Manager) emitVolume(action events.Action, name string, extra map[string]string) {
	attrs := map[string]string{"driver": "local"}
	maps.Copy(attrs, extra)
	m.events.Publish(events.VolumeEventType, action, name, attrs)
}

// emitMounts publishes a volume mount or unmount event for each of r's
// volumes, as dockerd does at start and exit.
func (m *Manager) emitMounts(r Record, action events.Action) {
	for _, mt := range r.Mounts {
		if mt.Type != mount.TypeVolume {
			continue
		}
		attrs := map[string]string{"container": r.ID}
		if action == events.ActionMount {
			attrs["destination"] = mt.Destination
			attrs["read/write"] = strconv.FormatBool(mt.RW)
			attrs["propagation"] = mt.Propagation
		}
		m.emitVolume(action, mt.Source, attrs)
	}
}

// createVolume creates a volume (or returns the one named), publishing
// "create" only for a new one. Call it with volMu held.
func (m *Manager) createVolume(name string, labels, opts map[string]string) (volumes.Volume, error) {
	existed := false
	if name != "" {
		_, err := m.vols.Get(name)
		existed = err == nil
	}
	v, err := m.vols.Create(name, labels, opts)
	if err == nil && !existed {
		m.emitVolume(events.ActionCreate, v.Name, nil)
	}
	return v, err
}

// removeVolume removes a volume, publishing "destroy". Call it with volMu
// held.
func (m *Manager) removeVolume(name string) error {
	if err := m.vols.Remove(name); err != nil {
		return err
	}
	m.emitVolume(events.ActionDestroy, name, nil)
	return nil
}

// emitExec publishes an exec event; dockerd puts the command in the
// action of exec_create and exec_start ("exec_start: sh -c ls").
func (m *Manager) emitExec(e *execRec, action events.Action, extra map[string]string) {
	r, err := m.store.Get(e.containerID)
	if err != nil {
		return
	}
	if action != events.ActionExecDie {
		action = events.Action(string(action) + ": " + strings.Join(e.req.Cmd, " "))
	}
	attrs := map[string]string{"execID": e.id}
	maps.Copy(attrs, extra)
	m.emit(r, action, attrs)
}

// execDied publishes exec_die with the exit code and schedules the
// instance's expiry.
func (m *Manager) execDied(e *execRec) {
	e.mu.Lock()
	code := 0
	if e.exitCode != nil {
		code = *e.exitCode
	}
	e.mu.Unlock()
	m.emitExec(e, events.ActionExecDie, map[string]string{"exitCode": strconv.Itoa(code)})
	m.expireExec(e.id)
}
