package containerd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/containerd/containerd/v2/core/mount"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/moby/sys/mountinfo"

	"github.com/asc/sax/engine/containerfs"
	"github.com/asc/sax/engine/containers"
)

// taskStateDir is containerd's --state (machine/cmd/sax-init): a running
// task's rootfs is mounted in its bundle there.
const taskStateDir = "/run/containerd/io.containerd.runtime.v2.task"

// OpenFS opens the container's view on its rootfs: a running container's
// own mount (a second overlay mount of a live upper layer is undefined
// behaviour, the kernel warns), else its snapshot, mounted for the view.
func (r runtime) OpenFS(ctx context.Context, id string, mounts []containers.FSMount) (containers.FS, error) {
	binds := make([]containerfs.Bind, len(mounts))
	for i, m := range mounts {
		binds[i] = containerfs.Bind{Source: m.Source, Destination: m.Destination, RW: m.RW}
	}
	live := filepath.Join(taskStateDir, r.b.namespace, id, "rootfs")
	if ok, _ := mountinfo.Mounted(live); ok {
		v, err := containerfs.Open(live, binds)
		if err != nil {
			return nil, err
		}
		return &fsView{View: v}, nil
	}
	ms, err := r.b.client.SnapshotService(snapshotter).Mounts(namespaces.WithNamespace(ctx, r.b.namespace), id)
	if err != nil {
		return nil, fmt.Errorf("snapshot mounts %s: %w", id, err)
	}
	if err := os.MkdirAll(viewDir, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(viewDir, "")
	if err != nil {
		return nil, err
	}
	if err := mount.All(ms, dir); err != nil {
		_ = os.Remove(dir)
		return nil, fmt.Errorf("mount rootfs: %w", err)
	}
	v, err := containerfs.Open(dir, binds)
	if err != nil {
		return nil, errors.Join(err, unmountDir(dir))
	}
	return &fsView{View: v, dir: dir}, nil
}

// viewDir holds the rootfs mounts of stopped containers' views; it is on
// tmpfs, and SweepViews clears what a crash left.
var viewDir = "/run/sax/cfs"

// SweepViews unmounts and removes view mounts left by an engine that
// died mid-copy: they would pin the containers' snapshots.
func SweepViews() error {
	entries, err := os.ReadDir(viewDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if err := unmountDir(filepath.Join(viewDir, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

type fsView struct {
	*containerfs.View
	dir string // the rootfs the view mounted, "" if the container's own
}

// Close ends the view, then unmounts the rootfs it mounted.
func (f *fsView) Close() error {
	err := f.View.Close()
	if f.dir == "" {
		return err
	}
	return errors.Join(err, unmountDir(f.dir))
}

// unmountDir unmounts dir and removes it; a dir still mounted is kept.
func unmountDir(dir string) error {
	if ok, _ := mountinfo.Mounted(dir); ok {
		if err := mount.UnmountAll(dir, 0); err != nil {
			return fmt.Errorf("unmount rootfs: %w", err)
		}
	}
	return os.Remove(dir)
}
