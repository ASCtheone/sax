package containers

import (
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/moby/moby/api/types/mount"

	"github.com/asc/sax/engine/errs"
)

// resolveMounts turns a create's mount request into mounts, creating the
// volumes it names (and anonymous ones) and missing -v bind sources, as
// Docker does. Call it with volMu held, until the record is stored; undo
// removes the volumes it created when the create fails later.
func (m *Manager) resolveMounts(req mountRequest, binds []string) (out []Mount, undo func(), err error) {
	var created []string
	undo = func() { // under volMu, with the record gone: keep what others now use
		for _, name := range created {
			if len(m.volumeUsers(name)) == 0 {
				_ = m.removeVolume(name)
			}
		}
	}
	defer func() {
		if err != nil {
			undo()
		}
	}()
	ensure := func(mt *Mount) error {
		if mt.Source != "" {
			if _, gerr := m.vols.Get(mt.Source); gerr == nil {
				return nil
			}
		}
		v, cerr := m.createVolume(mt.Source, nil, nil)
		if cerr != nil {
			return cerr
		}
		created = append(created, v.Name)
		mt.Source = v.Name
		return nil
	}
	fromBinds := map[string]bool{}
	for _, b := range binds {
		if mt, perr := parseBind(b); perr == nil {
			fromBinds[mt.Destination] = true
		}
	}
	taken := map[string]bool{}
	for _, mt := range req.explicit {
		switch mt.Type {
		case mount.TypeVolume:
			if err := ensure(&mt); err != nil {
				return nil, undo, err
			}
		case mount.TypeBind:
			if err := bindSource(mt.Source, fromBinds[mt.Destination]); err != nil {
				return nil, undo, err
			}
		}
		taken[mt.Destination] = true
		out = append(out, mt)
	}
	from, err := m.volumesFrom(req.from, taken)
	if err != nil {
		return nil, undo, err
	}
	out = append(out, from...)
	for _, dst := range req.volumes {
		if taken[dst] {
			continue
		}
		mt := Mount{Type: mount.TypeVolume, Destination: dst, RW: true, Anonymous: true}
		if err := ensure(&mt); err != nil {
			return nil, undo, err
		}
		taken[dst] = true
		out = append(out, mt)
	}
	return out, undo, nil
}

// bindSource checks a bind mount's host path: -v creates a missing one,
// --mount refuses it.
func bindSource(src string, create bool) error {
	if _, err := os.Stat(src); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("bind source %s: %w", src, err)
	}
	if !create {
		return errs.Invalid(fmt.Sprintf("invalid mount config for type \"bind\": bind source path does not exist: %s", src))
	}
	if err := os.MkdirAll(src, 0o755); err != nil {
		return fmt.Errorf("create bind source %s: %w", src, err)
	}
	return nil
}

// volumesFrom copies other containers' bind and volume mounts for every
// destination not taken; ":ro" makes them read-only.
func (m *Manager) volumesFrom(specs []string, taken map[string]bool) ([]Mount, error) {
	var out []Mount
	for _, spec := range specs {
		ref, mode, _ := strings.Cut(spec, ":")
		if mode != "" && mode != "ro" && mode != "rw" {
			return nil, errs.Invalid(fmt.Sprintf("invalid mode for volumes-from: %s", mode))
		}
		src, err := m.store.Get(ref)
		if err != nil {
			return nil, err
		}
		for _, mt := range src.Mounts {
			if mt.Type == mount.TypeTmpfs || taken[mt.Destination] {
				continue
			}
			// Anonymous stays: rm -v of either container removes the volume
			// once nobody mounts it
			if mode != "" {
				mt.RW = mode == "rw"
			}
			taken[mt.Destination] = true
			out = append(out, mt)
		}
	}
	return out, nil
}

// volumeUsers lists the containers that mount a volume.
func (m *Manager) volumeUsers(name string) []string {
	var ids []string
	for _, r := range m.store.List() {
		for _, mt := range r.Mounts {
			if mt.Type == mount.TypeVolume && mt.Source == name {
				ids = append(ids, r.ID)
				break
			}
		}
	}
	return ids
}

// dropAnonymousVolumes removes the anonymous volumes a removed container
// made (rm -v, --rm) unless another container still mounts them. Never
// call it with m.mu held: volMu comes first.
func (m *Manager) dropAnonymousVolumes(r Record) {
	m.volMu.Lock()
	defer m.volMu.Unlock()
	for _, mt := range r.Mounts {
		if mt.Type != mount.TypeVolume || !mt.Anonymous || len(m.volumeUsers(mt.Source)) > 0 {
			continue
		}
		if err := m.removeVolume(mt.Source); err != nil && !errs.IsNotFound(err) {
			log.Printf("container %s: remove volume %s: %v", r.ID[:12], mt.Source, err)
		}
	}
}

// storeWithMounts resolves r's mounts and stores it, under volMu so a
// volume rm cannot slip in between. undo removes the volumes it created.
func (m *Manager) storeWithMounts(r Record, req mountRequest) (Record, func(), error) {
	m.volMu.Lock()
	defer m.volMu.Unlock()
	mounts, undo, err := m.resolveMounts(req, r.HostConfig.Binds)
	if err != nil {
		return r, nil, err
	}
	r.Mounts = mounts
	r.Config.Volumes = mergeVolumes(r.Config.Volumes, req.volumes)
	if err := m.store.Add(r); err != nil {
		undo()
		return r, nil, err
	}
	return r, undo, nil
}

// unstore takes back a create that failed after storeWithMounts.
func (m *Manager) unstore(id string, undoVolumes func()) {
	m.volMu.Lock()
	defer m.volMu.Unlock()
	_ = m.store.Remove(id)
	undoVolumes()
}

// mergeVolumes is Config.Volumes with the image's VOLUMEs, as inspect
// shows them.
func mergeVolumes(cfg map[string]struct{}, dsts []string) map[string]struct{} {
	if len(dsts) == 0 {
		return cfg
	}
	out := map[string]struct{}{}
	for k := range cfg {
		out[k] = struct{}{}
	}
	for _, d := range dsts {
		out[d] = struct{}{}
	}
	return out
}
