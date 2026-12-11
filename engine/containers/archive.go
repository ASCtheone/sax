package containers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/moby/go-archive"
	"github.com/moby/go-archive/compression"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"
	"github.com/moby/sys/symlink"
	"github.com/moby/sys/user"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// The archive endpoints (docker cp) and export work as dockerd's do: in
// a view of the container's filesystem, running or not, with its binds
// and volumes on top, so paths and symlinks resolve as inside it.

// ContainerStatPath implements api.ContainerBackend (HEAD archive).
func (m *Manager) ContainerStatPath(ctx context.Context, ref, path string) (container.PathStat, error) {
	_, view, done, err := m.openFS(ctx, ref, true)
	if err != nil {
		return container.PathStat{}, err
	}
	defer done()
	var st container.PathStat
	err = view.Run(ctx, func() error {
		var err error
		st, err = statIn(view.Root(), inRoot(view.Root(), path))
		return err
	})
	return st, fileErr(err, path, ref)
}

// ContainerArchivePath implements api.ContainerBackend (GET archive): a
// tar of path, named after its base. The container stays locked until
// the reader is closed.
func (m *Manager) ContainerArchivePath(ctx context.Context, ref, path string) (io.ReadCloser, container.PathStat, error) {
	r, view, done, err := m.openFS(ctx, ref, true)
	if err != nil {
		return nil, container.PathStat{}, err
	}
	var st container.PathStat
	var tb *archive.Tarballer
	err = view.Run(ctx, func() error {
		full := inRoot(view.Root(), path)
		var err error
		if st, err = statIn(view.Root(), full); err != nil {
			return err
		}
		dir, base := full, "."
		if !st.Mode.IsDir() {
			dir, base = filepath.Split(full)
		}
		tb, err = archive.NewTarballer(dir, archive.TarResourceRebaseOpts(base, filepath.Base(full)))
		return err
	})
	if err == nil {
		err = view.Go(ctx, tb.Do)
	}
	if err != nil {
		done()
		return nil, container.PathStat{}, fileErr(err, path, ref)
	}
	m.emit(r, events.ActionArchivePath, nil)
	return &closer{ReadCloser: tb.Reader(), done: done}, st, nil
}

// closer releases the view once the tar's reader is closed; closing
// again does nothing.
type closer struct {
	io.ReadCloser
	done func()
	once sync.Once
	err  error
}

func (c *closer) Close() error {
	c.once.Do(func() {
		c.err = c.ReadCloser.Close()
		c.done()
	})
	return c.err
}

// ContainerExtractToDir implements api.ContainerBackend (PUT archive): it
// unpacks the tar, compressed or not, into the directory at path.
func (m *Manager) ContainerExtractToDir(ctx context.Context, ref, path string, o api.ExtractOptions, content io.Reader) error {
	opts, cleanup, err := archive.WithProcSelfFD(&archive.TarOptions{NoOverwriteDirNonDir: o.NoOverwriteDirNonDir})
	if err != nil {
		return err
	}
	defer cleanup()
	data, err := compression.DecompressStream(content)
	if err != nil {
		return errs.Invalid(fmt.Sprintf("read archive: %v", err))
	}
	defer data.Close()
	r, view, done, err := m.openFS(ctx, ref, true)
	if err != nil {
		return err
	}
	defer done()
	err = view.Run(ctx, func() error {
		root := view.Root()
		resolved, err := symlink.FollowSymlinkInScope(filepath.Join(root, filepath.Join("/", path)), root)
		if err != nil {
			return err
		}
		full := archive.PreserveTrailingDotOrSeparator(resolved, path)
		st, err := os.Lstat(full)
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return errs.Invalid("extraction point is not a directory")
		}
		if err := checkWritable(r, outOfRoot(root, resolved)); err != nil {
			return err
		}
		if o.CopyUIDGID {
			if err := chownToUser(r, root, opts); err != nil {
				return err
			}
		}
		return archive.UntarUncompressed(data, full, opts)
	})
	if err != nil {
		return fileErr(err, path, ref)
	}
	m.emit(r, events.ActionExtractToDir, nil)
	return nil
}

// ContainerExport implements api.ContainerBackend: a tar of the rootfs,
// without volumes or binds, as dockerd's.
func (m *Manager) ContainerExport(ctx context.Context, ref string, w io.Writer) error {
	r, view, done, err := m.openFS(ctx, ref, false)
	if err != nil {
		return err
	}
	defer done()
	var tb *archive.Tarballer
	err = view.Run(ctx, func() error {
		var err error
		tb, err = archive.NewTarballer(view.Root(), &archive.TarOptions{})
		return err
	})
	if err == nil {
		err = view.Go(ctx, tb.Do)
	}
	if err != nil {
		return fmt.Errorf("Error exporting container %s: %w", ref, err)
	}
	data := tb.Reader()
	stop := context.AfterFunc(ctx, func() { _ = data.Close() })
	defer stop()
	_, err = io.Copy(w, data)
	_ = data.Close()
	if err != nil {
		return fmt.Errorf("Error exporting container %s: %w", ref, err)
	}
	m.emit(r, events.ActionExport, nil)
	return nil
}

// openFS locks the container and opens its view; done closes the view
// and unlocks.
func (m *Manager) openFS(ctx context.Context, ref string, withMounts bool) (Record, FS, func(), error) {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return Record{}, nil, nil, err
	}
	var mounts []FSMount
	if withMounts {
		mounts = m.fsMounts(r)
	}
	view, err := m.rt.OpenFS(ctx, r.ID, mounts)
	if err != nil {
		unlock()
		return Record{}, nil, nil, fmt.Errorf("open container filesystem: %w", err)
	}
	return r, view, func() {
		if err := view.Close(); err != nil {
			log.Printf("container %s: close filesystem: %v", r.ID[:12], err)
		}
		unlock()
	}, nil
}

// fsMounts is what the view mounts, in the order the container gets
// them: the generated /etc files, then binds and volumes. tmpfs is left
// out: its content exists only inside the running container.
func (m *Manager) fsMounts(r Record) []FSMount {
	var s CreateSpec
	m.netSpec(r, &s)
	user := map[string]bool{}
	for _, mt := range r.Mounts {
		user[mt.Destination] = true
	}
	var out []FSMount
	for _, f := range []struct{ dst, src string }{{"/etc/hosts", s.HostsFile}, {"/etc/resolv.conf", s.ResolvFile}, {"/etc/hostname", s.HostnameFile}} {
		if f.src != "" && !s.HostNetwork && !user[f.dst] {
			out = append(out, FSMount{Source: f.src, Destination: f.dst, RW: true})
		}
	}
	for _, ms := range m.mountSpecs(r) {
		if ms.Type == "bind" {
			out = append(out, FSMount{Source: ms.Source, Destination: ms.Destination, RW: slices.Contains(ms.Options, "rw")})
		}
	}
	return out
}

// inRoot maps a container path into the view, keeping a trailing "/" or
// "/." (which asks to follow a final symlink or to copy a directory's
// content).
func inRoot(root, p string) string {
	abs := archive.PreserveTrailingDotOrSeparator(filepath.Join("/", p), p)
	return archive.PreserveTrailingDotOrSeparator(filepath.Join(root, abs), abs)
}

// outOfRoot maps a view path back to the container's.
func outOfRoot(root, p string) string {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return p
	}
	return filepath.Join("/", rel)
}

// statIn is dockerd's PathStat: Lstat, with the link's target resolved
// inside the container.
func statIn(root, full string) (container.PathStat, error) {
	st, err := os.Lstat(full)
	if err != nil {
		return container.PathStat{}, err
	}
	var target string
	if st.Mode()&os.ModeSymlink != 0 {
		t, err := symlink.FollowSymlinkInScope(full, root)
		if err != nil {
			return container.PathStat{}, err
		}
		target = outOfRoot(root, t)
	}
	return container.PathStat{Name: filepath.Base(full), Size: st.Size(), Mode: st.Mode(), Mtime: st.ModTime(), LinkTarget: target}, nil
}

// checkWritable refuses extracting into a read-only mount, or into a
// read-only rootfs outside the mounts. The deepest mount holding path
// decides.
func checkWritable(r Record, path string) error {
	best := -1
	for i, mt := range r.Mounts {
		if within(path, mt.Destination) && (best < 0 || len(mt.Destination) > len(r.Mounts[best].Destination)) {
			best = i
		}
	}
	switch {
	case best >= 0 && r.Mounts[best].RW:
		return nil
	case best >= 0:
		return errs.Invalid("mounted volume is marked read-only")
	case r.HostConfig.ReadonlyRootfs:
		return errs.Invalid("container rootfs is marked read-only")
	}
	return nil
}

func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// chownToUser gives the files to the container's user, resolved in its
// own passwd and group files, as dockerd does; no user keeps the tar's.
func chownToUser(r Record, root string, opts *archive.TarOptions) error {
	if r.Config.User == "" {
		return nil
	}
	eu, err := user.GetExecUserPath(r.Config.User, nil, filepath.Join(root, "etc/passwd"), filepath.Join(root, "etc/group"))
	if err != nil {
		return errs.Invalid(fmt.Sprintf("failed to resolve user %q in container: %v", r.Config.User, err))
	}
	opts.IDMap = user.IdentityMapping{}
	opts.ChownOpts = &archive.ChownOpts{UID: eu.Uid, GID: eu.Gid}
	return nil
}

// fileErr is dockerd's answer for a path that does not exist.
func fileErr(err error, path, ref string) error {
	if errors.Is(err, fs.ErrNotExist) {
		return errs.NotFound(fmt.Sprintf("Could not find the file %s in container %s", path, ref))
	}
	return err
}
