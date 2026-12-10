package containerd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sync"

	"github.com/containerd/containerd/v2/core/mount"
	cfs "github.com/containerd/continuity/fs"

	"github.com/asc/sax/engine/containers"
)

// volumeLocks serialise copy-ups per volume: two containers created at
// once on a new volume must not both see it empty and copy into it.
var volumeLocks keyedMutex

// copyUp fills each empty volume with the image's content at its mount
// point, as Docker does on a volume's first use, reading the container's
// fresh snapshot.
func (r runtime) copyUp(ctx context.Context, s containers.CreateSpec) error {
	var todo []containers.MountSpec
	locked := map[string]bool{}
	for _, m := range s.Mounts {
		if !m.CopyUp || locked[m.Source] { // one volume may be mounted twice: copy once
			continue
		}
		locked[m.Source] = true
		unlock := volumeLocks.lock(m.Source)
		defer unlock() // held until the copy is done
		if emptyDir(m.Source) {
			todo = append(todo, m)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	mounts, err := r.b.client.SnapshotService(snapshotter).Mounts(ctx, s.ID)
	if err != nil {
		return fmt.Errorf("snapshot mounts: %w", err)
	}
	return mount.WithReadonlyTempMount(ctx, mounts, func(root string) error {
		return copyInto(root, todo)
	})
}

// copyInto copies root's directory at each mount point into the volume.
// Paths resolve inside root, so an image symlink cannot reach the host.
func copyInto(root string, todo []containers.MountSpec) error {
	for _, m := range todo {
		src, err := cfs.RootPath(root, m.Destination)
		if err != nil {
			return fmt.Errorf("resolve %s in the image: %w", m.Destination, err)
		}
		fi, err := os.Stat(src)
		if errors.Is(err, fs.ErrNotExist) || (err == nil && !fi.IsDir()) {
			continue // nothing to copy: the mount point is made at start
		}
		if err != nil {
			return fmt.Errorf("stat %s in the image: %w", m.Destination, err)
		}
		if err := cfs.CopyDir(m.Source, src); err != nil {
			return fmt.Errorf("copy %s into its volume: %w", m.Destination, err)
		}
	}
	return nil
}

// keyedMutex is a mutex per key, dropped when nobody holds it.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[string]*keyedEntry
}

type keyedEntry struct {
	mu   sync.Mutex
	refs int
}

func (k *keyedMutex) lock(key string) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]*keyedEntry{}
	}
	e, ok := k.locks[key]
	if !ok {
		e = &keyedEntry{}
		k.locks[key] = e
	}
	e.refs++
	k.mu.Unlock()
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		k.mu.Lock()
		if e.refs--; e.refs == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
	}
}

// emptyDir reports whether dir exists and has no entries.
func emptyDir(dir string) bool {
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	return errors.Is(err, io.EOF)
}
