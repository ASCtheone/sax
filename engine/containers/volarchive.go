package containers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/volumes"
)

// unpauseTimeout bounds unfreezing the containers after an export, which
// runs even when the client has gone.
const unpauseTimeout = 30 * time.Second

// VolumeExport implements api.VolumeArchiveBackend. With Pause, every
// running container that mounts the volume is frozen while it is read,
// and unfrozen afterwards whatever happened: a crash-consistent copy, as
// a power cut would leave it.
func (m *Manager) VolumeExport(ctx context.Context, name string, o api.VolumeExportOptions, w io.Writer) (err error) {
	release, err := m.vols.Claim(name, volumes.OpExport)
	if err != nil {
		return err
	}
	defer release()
	if o.Pause {
		paused, err := m.pauseUsers(ctx, name)
		defer func() {
			if uerr := m.unpauseAll(ctx, paused); uerr != nil {
				err = errors.Join(err, uerr)
			}
		}()
		if err != nil {
			return err
		}
	}
	return m.vols.Export(name, w, o.Gzip)
}

// VolumeImport implements api.VolumeArchiveBackend: refused while a
// container that mounts the volume is up.
func (m *Manager) VolumeImport(_ context.Context, name string, o api.VolumeImportOptions, r io.Reader) (api.VolumeImportReport, error) {
	release, err := m.claimForImport(name)
	if err != nil {
		return api.VolumeImportReport{}, err
	}
	defer release()
	rep, err := m.vols.Import(name, r, o.Replace)
	if err != nil {
		return api.VolumeImportReport{}, err
	}
	return api.VolumeImportReport{Entries: rep.Entries, Skipped: rep.Skipped}, nil
}

// claimForImport claims the volume once no container using it is up;
// startLocked refuses to start one until the claim is released.
func (m *Manager) claimForImport(name string) (func(), error) {
	m.volMu.Lock()
	defer m.volMu.Unlock()
	if _, err := m.vols.Get(name); err != nil {
		return nil, err
	}
	release, err := m.vols.Claim(name, volumes.OpImport)
	if err != nil {
		return nil, err
	}
	if up := m.upUsers(name); len(up) > 0 {
		release()
		return nil, errs.Conflict(fmt.Sprintf("volume %s is in use by running container(s) %v: stop them before restoring it", name, up))
	}
	return release, nil
}

// upUsers are the containers mounting the volume that are running,
// paused or restarting, by name.
func (m *Manager) upUsers(name string) []string {
	var out []string
	for _, id := range m.volumeUsers(name) {
		if r, err := m.store.Get(id); err == nil && isUp(r.State.Status) {
			out = append(out, shortName(r))
		}
	}
	return out
}

// pauseUsers pauses the running containers that mount the volume and
// returns their IDs. On an error, the ones it paused are unpaused again.
func (m *Manager) pauseUsers(ctx context.Context, name string) ([]string, error) {
	var paused []string
	for _, id := range m.volumeUsers(name) {
		r, err := m.store.Get(id)
		if err != nil || r.State.Status != container.StateRunning {
			continue // paused already (left so), stopped, or gone
		}
		if err := m.PauseContainer(ctx, id); err != nil {
			if cur, gerr := m.store.Get(id); gerr != nil || cur.State.Status != container.StateRunning {
				continue // it stopped meanwhile: nothing writes
			}
			return paused, fmt.Errorf("pause %s for the export: %w", shortName(r), err)
		}
		paused = append(paused, id)
	}
	return paused, nil
}

// unpauseAll unpauses the containers, on a context of its own: a client
// that went away must not leave them frozen.
func (m *Manager) unpauseAll(ctx context.Context, ids []string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unpauseTimeout)
	defer cancel()
	var all error
	for _, id := range ids {
		if err := m.UnpauseContainer(ctx, id); err != nil && m.isPaused(id) {
			log.Printf("container %s: unpause after volume export: %v", id[:12], err)
			all = errors.Join(all, fmt.Errorf("unpause %s: %w", id[:12], err))
		}
	}
	return all
}

// volumeRestoring refuses to start a container on a volume an import is
// filling.
func (m *Manager) volumeRestoring(r Record) error {
	for _, mt := range r.Mounts {
		if mt.Type == mount.TypeVolume && m.vols.Busy(mt.Source) == volumes.OpImport {
			return errs.Conflict(fmt.Sprintf("cannot start container %s: volume %s is being restored", r.ID[:12], mt.Source))
		}
	}
	return nil
}

// shortName is the container's name, else its short ID.
func shortName(r Record) string {
	if r.Name != "" {
		return r.Name
	}
	return r.ID[:12]
}
