package containerd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/containerd/containerd/v2/client"
	ctrs "github.com/containerd/containerd/v2/core/containers"
	cfs "github.com/containerd/continuity/fs"
	"github.com/containerd/errdefs"
	"github.com/opencontainers/image-spec/identity"
)

// initSuffix names a container's init snapshot: the image plus the mount
// points the runtime needs, as dockerd's "-init" layer. The container's
// own snapshot sits on it, so docker diff and commit leave those out.
const initSuffix = "-init"

// initPaths are dockerd's init layer (daemon/initlayer): created when
// missing, so that the runtime does not make them in the container's
// writable layer. Directories end in "/"; "->" is a symlink.
var initPaths = []string{
	"/dev/pts/", "/dev/shm/", "/proc/", "/sys/",
	"/.dockerenv", "/etc/resolv.conf", "/etc/hosts", "/etc/hostname", "/dev/console",
	"/etc/mtab->/proc/mounts",
}

// setupInitLayer creates initPaths under root, leaving existing entries.
// Paths resolve as inside the container, so an image's symlinks (/dev ->
// /run) cannot make them land outside root. Parent directories it has to
// create get mode 0755.
func setupInitLayer(root string) error {
	for _, p := range initPaths {
		p, link, isLink := strings.Cut(p, "->")
		dir, err := cfs.RootPath(root, filepath.Dir(strings.TrimSuffix(p, "/")))
		if err != nil {
			return fmt.Errorf("init layer %s: %w", p, err)
		}
		dst := filepath.Join(dir, filepath.Base(p))
		if _, err := os.Lstat(dst); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("init layer %s: %w", p, err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("init layer %s: %w", p, err)
		}
		switch {
		case isLink:
			err = os.Symlink(link, dst)
		case strings.HasSuffix(p, "/"):
			err = os.Mkdir(dst, 0o755)
		default:
			var f *os.File
			if f, err = os.OpenFile(dst, os.O_CREATE|os.O_EXCL, 0o755); err == nil {
				err = f.Close()
			}
		}
		if err != nil {
			return fmt.Errorf("init layer %s: %w", p, err)
		}
	}
	return nil
}

// withInitSnapshot is client.WithNewSnapshot with an init snapshot under
// the container's: id+"-init" holds the init layer on the image. ctx must
// hold a lease until the container exists.
func withInitSnapshot(id string, img client.Image) client.NewContainerOpts {
	return func(ctx context.Context, c *client.Client, ctr *ctrs.Container) error {
		diffIDs, err := img.RootFS(ctx)
		if err != nil {
			return fmt.Errorf("image rootfs: %w", err)
		}
		sn := c.SnapshotService(snapshotter)
		parent, key := identity.ChainID(diffIDs).String(), id+initSuffix+"-key"
		ms, err := sn.Prepare(ctx, key, parent)
		if err != nil {
			return fmt.Errorf("prepare init layer: %w", err)
		}
		err = withMounted(ms, false, setupInitLayer)
		if err == nil {
			err = sn.Commit(ctx, id+initSuffix, key)
		}
		if err != nil && !errdefs.IsAlreadyExists(err) {
			_ = sn.Remove(context.WithoutCancel(ctx), key)
			return fmt.Errorf("init layer: %w", err)
		}
		if _, err := sn.Prepare(ctx, id, id+initSuffix); err != nil {
			return fmt.Errorf("prepare snapshot: %w", err)
		}
		ctr.Snapshotter, ctr.SnapshotKey, ctr.Image = snapshotter, id, img.Name()
		return nil
	}
}

// removeInitSnapshot removes a deleted container's init snapshot; old
// containers have none.
func (r runtime) removeInitSnapshot(ctx context.Context, id string) error {
	err := r.b.client.SnapshotService(snapshotter).Remove(ctx, id+initSuffix)
	if err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove init snapshot: %w", err)
	}
	return nil
}
