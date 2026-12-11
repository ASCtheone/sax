package containerd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/containerd/containerd/v2/core/leases"
	"github.com/containerd/containerd/v2/core/mount"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/moby/sys/mountinfo"
)

// withRoots calls fn with the container's image rootfs (lower: its
// snapshot's parent, read-only) and its own rootfs (upper), both mounted.
// A running container's upper is its live mount: mounting a live overlay
// upper a second time is undefined behaviour. If the task exits during
// fn, its teardown unmounts that mount and fn saw part of an empty tree:
// fn runs again on the snapshot, so it must be safe to repeat. ctx must
// hold a lease.
func (r runtime) withRoots(ctx context.Context, id string, fn func(lower, upper string) error) error {
	sn := r.b.client.SnapshotService(snapshotter)
	info, err := sn.Stat(ctx, id)
	if err != nil {
		return fmt.Errorf("snapshot %s: %w", id, err)
	}
	return r.withParent(ctx, info.Parent, func(lower string) error {
		live := filepath.Join(taskStateDir, r.b.namespace, id, "rootfs")
		if ok, _ := mountinfo.Mounted(live); ok {
			err := fn(lower, live)
			if still, _ := mountinfo.Mounted(live); still {
				return err
			}
		}
		ms, err := sn.Mounts(ctx, id)
		if err != nil {
			return fmt.Errorf("snapshot mounts %s: %w", id, err)
		}
		return withMounted(ms, true, func(upper string) error { return fn(lower, upper) })
	})
}

// withParent mounts a read-only view of the parent snapshot; an empty
// parent (FROM scratch) is an empty directory.
func (r runtime) withParent(ctx context.Context, parent string, fn func(root string) error) error {
	if parent == "" {
		dir, err := newViewDir()
		if err != nil {
			return err
		}
		defer os.Remove(dir)
		return fn(dir)
	}
	sn := r.b.client.SnapshotService(snapshotter)
	key := parent + "-view-" + uniqueSuffix()
	ms, err := sn.View(ctx, key, parent)
	if err != nil {
		return fmt.Errorf("view %s: %w", parent, err)
	}
	defer func() { _ = sn.Remove(context.WithoutCancel(ctx), key) }()
	return withMounted(ms, true, fn)
}

// withMounted mounts ms on a fresh directory under viewDir (swept at
// engine start if a crash leaves it) for the call to fn.
func withMounted(ms []mount.Mount, readonly bool, fn func(root string) error) error {
	dir, err := newViewDir()
	if err != nil {
		return err
	}
	if readonly {
		ms = readonlyMounts(ms)
	}
	if err := mount.All(ms, dir); err != nil {
		_ = os.Remove(dir)
		return fmt.Errorf("mount rootfs: %w", err)
	}
	return errors.Join(fn(dir), unmountDir(dir))
}

func newViewDir() (string, error) {
	if err := os.MkdirAll(viewDir, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(viewDir, "")
}

// readonlyMounts makes overlay mounts lower-only and binds read-only, as
// containerd's WithReadonlyTempMount does.
func readonlyMounts(ms []mount.Mount) []mount.Mount {
	out := make([]mount.Mount, len(ms))
	for i, m := range ms {
		m.Options = append([]string(nil), m.Options...)
		switch m.Type {
		case "overlay":
			m.Options = overlayReadonly(m.Options)
		case "bind":
			m.Options = append(m.Options, "ro")
		}
		out[i] = m
	}
	return out
}

// overlayReadonly drops upperdir and workdir; the upper joins the lowers.
func overlayReadonly(opts []string) []string {
	var upper string
	out := make([]string, 0, len(opts))
	for _, o := range opts {
		if v, ok := strings.CutPrefix(o, "upperdir="); ok {
			upper = v
			continue
		}
		if !strings.HasPrefix(o, "workdir=") {
			out = append(out, o)
		}
	}
	if upper == "" {
		return out
	}
	for i, o := range out {
		if v, ok := strings.CutPrefix(o, "lowerdir="); ok {
			out[i] = "lowerdir=" + upper + ":" + v
			return out
		}
	}
	return append(out, "lowerdir="+upper)
}

// leaseLimit outlives any commit of a large rootfs; done releases the
// lease earlier, and the limit only frees what a crashed engine held.
const leaseLimit = 24 * time.Hour

// leased returns a namespaced context holding a fresh lease, so that
// views and new content survive garbage collection until done.
func (r runtime) leased(ctx context.Context) (context.Context, func(), error) {
	ctx = namespaces.WithNamespace(ctx, r.b.namespace)
	ctx, done, err := r.b.client.WithLease(ctx, leases.WithRandomID(), leases.WithExpiration(leaseLimit))
	if err != nil {
		return nil, nil, fmt.Errorf("lease: %w", err)
	}
	return ctx, func() { _ = done(context.WithoutCancel(ctx)) }, nil
}

func uniqueSuffix() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
