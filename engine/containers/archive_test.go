package containers

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// fsTree fills the fake container filesystem.
func fsTree(t *testing.T, rt *fakeRuntime) string {
	t.Helper()
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "data/sub"), 0o755))
	must(os.MkdirAll(filepath.Join(root, "etc"), 0o755))
	must(os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hi"), 0o644))
	must(os.WriteFile(filepath.Join(root, "data/a"), []byte("aaa"), 0o644))
	must(os.WriteFile(filepath.Join(root, "etc/passwd"), []byte("root:x:0:0:root:/root:/bin/sh\n"), 0o644))
	must(os.WriteFile(filepath.Join(root, "etc/group"), []byte("root:x:0:\n"), 0o644))
	must(os.Symlink("/data", filepath.Join(root, "link")))
	rt.mu.Lock()
	rt.fsRoot = root
	rt.mu.Unlock()
	return root
}

// tarNames lists the entries of a tar stream.
func tarNames(t *testing.T, r io.Reader) map[string]string {
	t.Helper()
	out := map[string]string{}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[h.Name] = string(b)
	}
}

func tarOf(t *testing.T, files map[string]string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range files {
			if !yield(k) {
				return
			}
		}
	}) {
		body := files[name]
		// owned by the test's user, which may not chown
		h := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg, Uid: os.Getuid(), Gid: os.Getgid()}
		if strings.HasSuffix(name, "/") {
			h.Mode, h.Size, h.Typeflag = 0o755, 0, tar.TypeDir
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	return &buf
}

func TestStatPath(t *testing.T) {
	rt := newFakeRuntime()
	fsTree(t, rt)
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	create(t, m, "web", container.Config{}, container.HostConfig{})
	st, err := m.ContainerStatPath(ctx, "web", "hello.txt")
	if err != nil || st.Name != "hello.txt" || st.Size != 2 || st.Mode.IsDir() || st.LinkTarget != "" {
		t.Fatalf("file = %+v %v", st, err)
	}
	if st, err = m.ContainerStatPath(ctx, "web", "/data"); err != nil || !st.Mode.IsDir() || st.Name != "data" {
		t.Fatalf("dir = %+v %v", st, err)
	}
	if st, err = m.ContainerStatPath(ctx, "web", "/link"); err != nil || st.LinkTarget != "/data" || st.Mode&os.ModeSymlink == 0 {
		t.Fatalf("symlink = %+v %v", st, err)
	}
	_, err = m.ContainerStatPath(ctx, "web", "/nope")
	if !errs.IsNotFound(err) || err.Error() != "Could not find the file /nope in container web" {
		t.Fatalf("missing file = %v", err)
	}
	if _, err := m.ContainerStatPath(ctx, "ghost", "/"); !errs.IsNotFound(err) {
		t.Fatalf("missing container = %v", err)
	}
	if rt.fsCloses() != 4 {
		t.Fatalf("views closed = %d", rt.fsCloses())
	}
}

func TestArchivePath(t *testing.T) {
	rt := newFakeRuntime()
	fsTree(t, rt)
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	create(t, m, "web", container.Config{}, container.HostConfig{})
	_, live, cancel, _ := m.SubscribeEvents(map[string][]string{"event": {"archive-path"}})
	defer cancel()

	rc, st, err := m.ContainerArchivePath(ctx, "web", "/hello.txt")
	if err != nil || st.Name != "hello.txt" {
		t.Fatalf("archive file = %+v %v", st, err)
	}
	if got := tarNames(t, rc); len(got) != 1 || got["hello.txt"] != "hi" {
		t.Fatalf("file entries = %v", got)
	}
	_ = rc.Close()
	rc, _, err = m.ContainerArchivePath(ctx, "web", "/data")
	if err != nil {
		t.Fatal(err)
	}
	if got := tarNames(t, rc); got["data/a"] != "aaa" || !hasKey(got, "data/sub/") {
		t.Fatalf("dir entries = %v", got)
	}
	_ = rc.Close()
	if _, _, err := m.ContainerArchivePath(ctx, "web", "/nope"); !errs.IsNotFound(err) {
		t.Fatalf("missing = %v", err)
	}
	if n := len(collect(live)); n != 2 {
		t.Fatalf("archive-path events = %d", n)
	}
	if rt.fsCloses() != 3 {
		t.Fatalf("views closed = %d", rt.fsCloses())
	}
}

func hasKey(m map[string]string, k string) bool { _, ok := m[k]; return ok }

func TestExtractToDir(t *testing.T) {
	rt := newFakeRuntime()
	root := fsTree(t, rt)
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	create(t, m, "web", container.Config{}, container.HostConfig{})
	_, live, cancel, _ := m.SubscribeEvents(map[string][]string{"event": {"extract-to-dir"}})
	defer cancel()

	if err := m.ContainerExtractToDir(ctx, "web", "/data", api.ExtractOptions{}, tarOf(t, map[string]string{"new.txt": "new"})); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "data/new.txt")); string(b) != "new" {
		t.Fatalf("extracted = %q", b)
	}
	var gz bytes.Buffer // a compressed archive is accepted, as dockerd does
	zw := gzip.NewWriter(&gz)
	_, _ = io.Copy(zw, tarOf(t, map[string]string{"z.txt": "zip"}))
	_ = zw.Close()
	if err := m.ContainerExtractToDir(ctx, "web", "/link", api.ExtractOptions{}, &gz); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "data/z.txt")); string(b) != "zip" {
		t.Fatalf("through symlink = %q", b)
	}
	cases := []struct {
		path   string
		o      api.ExtractOptions
		files  map[string]string
		status int
	}{
		{"/hello.txt", api.ExtractOptions{}, map[string]string{"x": "1"}, 400}, // not a directory
		{"/nope", api.ExtractOptions{}, map[string]string{"x": "1"}, 404},
		{"/data", api.ExtractOptions{NoOverwriteDirNonDir: true}, map[string]string{"sub": "file over dir"}, 500},
	}
	for _, c := range cases {
		err := m.ContainerExtractToDir(ctx, "web", c.path, c.o, tarOf(t, c.files))
		if errs.Status(err) != c.status {
			t.Errorf("%s %+v = %v (%d), want %d", c.path, c.o, err, errs.Status(err), c.status)
		}
	}
	if n := len(collect(live)); n != 2 {
		t.Fatalf("extract-to-dir events = %d", n)
	}
}

func TestExtractReadOnly(t *testing.T) {
	rt := newFakeRuntime()
	root := fsTree(t, rt)
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	_ = os.MkdirAll(filepath.Join(root, "ro"), 0o755)
	create(t, m, "vol", container.Config{}, container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: "v1", Target: "/ro", ReadOnly: true}}})
	create(t, m, "rofs", container.Config{}, container.HostConfig{ReadonlyRootfs: true,
		Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: "v2", Target: "/data"}}})
	cases := []struct {
		ref, path, msg string
	}{
		{"vol", "/ro", "mounted volume is marked read-only"},
		{"rofs", "/etc", "container rootfs is marked read-only"},
		{"rofs", "/data", ""}, // a writable volume on a read-only rootfs
		{"rofs", "/data/sub", ""},
	}
	for _, c := range cases {
		err := m.ContainerExtractToDir(ctx, c.ref, c.path, api.ExtractOptions{}, tarOf(t, map[string]string{"f": "1"}))
		if c.msg == "" && err != nil || c.msg != "" && (errs.Status(err) != 400 || err.Error() != c.msg) {
			t.Errorf("%s %s = %v", c.ref, c.path, err)
		}
	}
}

func TestExtractCopyUIDGID(t *testing.T) {
	rt := newFakeRuntime()
	fsTree(t, rt)
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	create(t, m, "ghostuser", container.Config{User: "nobody"}, container.HostConfig{})
	err := m.ContainerExtractToDir(ctx, "ghostuser", "/data", api.ExtractOptions{CopyUIDGID: true}, tarOf(t, map[string]string{"f": "1"}))
	if errs.Status(err) != 400 || !strings.Contains(err.Error(), `failed to resolve user "nobody" in container`) {
		t.Fatalf("unknown user = %v", err)
	}
}

func TestExport(t *testing.T) {
	rt := newFakeRuntime()
	fsTree(t, rt)
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	create(t, m, "web", container.Config{}, container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: "v1", Target: "/vol"}}})
	_, live, cancel, _ := m.SubscribeEvents(map[string][]string{"event": {"export"}})
	defer cancel()
	var buf bytes.Buffer
	if err := m.ContainerExport(ctx, "web", &buf); err != nil {
		t.Fatal(err)
	}
	got := tarNames(t, &buf)
	if got["hello.txt"] != "hi" || got["data/a"] != "aaa" || !hasKey(got, "link") {
		t.Fatalf("export = %v", got)
	}
	if mounts := rt.lastFSMounts(); len(mounts) != 0 { // the rootfs only, as dockerd
		t.Fatalf("export mounts = %+v", mounts)
	}
	if len(collect(live)) != 1 {
		t.Fatal("no export event")
	}
	if err := m.ContainerExport(ctx, "ghost", &buf); !errs.IsNotFound(err) {
		t.Fatalf("missing = %v", err)
	}
}

func TestFSMounts(t *testing.T) {
	rt := newFakeRuntime()
	fsTree(t, rt)
	m, _ := newTestManager(t, rt)
	site := t.TempDir()
	create(t, m, "web", container.Config{}, container.HostConfig{
		Binds: []string{site + ":/site:ro"},
		Mounts: []mount.Mount{
			{Type: mount.TypeVolume, Source: "v1", Target: "/vol"},
			{Type: mount.TypeTmpfs, Target: "/scratch"},
		},
	})
	if _, err := m.ContainerStatPath(context.Background(), "web", "/"); err != nil {
		t.Fatal(err)
	}
	got := rt.lastFSMounts()
	var siteOK, vol bool
	for _, b := range got {
		switch b.Destination {
		case "/site":
			siteOK = b.Source == site && !b.RW
		case "/vol":
			vol = strings.HasSuffix(b.Source, "v1/_data") && b.RW
		case "/scratch":
			t.Fatal("tmpfs mounted in the view")
		}
	}
	if !siteOK || !vol {
		t.Fatalf("view mounts = %+v", got)
	}
}

// fakeFS is a view rooted at a plain directory: no namespace, no chroot.
type fakeFS struct {
	root string
	rt   *fakeRuntime
	wg   sync.WaitGroup
}

func (f *fakeFS) Root() string                                 { return f.root }
func (f *fakeFS) Run(_ context.Context, fn func() error) error { return fn() }
func (f *fakeFS) Go(_ context.Context, fn func()) error        { go fn(); return nil }
func (f *fakeFS) Close() error {
	f.rt.mu.Lock()
	defer f.rt.mu.Unlock()
	f.rt.fsClosed++
	return nil
}

func (f *fakeRuntime) OpenFS(_ context.Context, id string, mounts []FSMount) (FS, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fsMounts = append(f.fsMounts, mounts)
	return &fakeFS{root: f.fsRoot, rt: f}, nil
}

func (f *fakeRuntime) fsCloses() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fsClosed
}

func (f *fakeRuntime) lastFSMounts() []FSMount {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.fsMounts) == 0 {
		return nil
	}
	return f.fsMounts[len(f.fsMounts)-1]
}

// A tar being read keeps the container locked: a stop waits until the
// reader is closed, then proceeds. Closing twice is harmless.
func TestArchiveHoldsLock(t *testing.T) {
	rt := newFakeRuntime()
	fsTree(t, rt)
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	create(t, m, "web", container.Config{}, container.HostConfig{})
	_ = m.StartContainer(ctx, "web")
	rc, _, err := m.ContainerArchivePath(ctx, "web", "/data")
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- m.StopContainer(ctx, "web", api.StopOptions{}) }()
	select {
	case <-stopped:
		t.Fatal("stop ran while the tar was open")
	case <-time.After(50 * time.Millisecond):
	}
	_ = rc.Close()
	_ = rc.Close()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("lock not released by Close")
	}
	if rt.fsCloses() != 1 {
		t.Fatalf("views closed = %d", rt.fsCloses())
	}
}
