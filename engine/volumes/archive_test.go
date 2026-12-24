package volumes

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asc/sax/engine/errs"
)

// --- helpers ---

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	must(t, err)
	return s
}

func newVolume(t *testing.T, s *Store, name string) string {
	t.Helper()
	if _, err := s.Create(name, nil, nil); err != nil {
		t.Fatal(err)
	}
	return s.Path(name)
}

func export(t *testing.T, s *Store, name string, gz bool) []byte {
	t.Helper()
	release, err := s.Claim(name, OpExport)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var buf bytes.Buffer
	if err := s.Export(name, &buf, gz); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func importInto(s *Store, name string, r io.Reader, replace bool) (ImportReport, error) {
	release, err := s.Claim(name, OpImport)
	if err != nil {
		return ImportReport{}, err
	}
	defer release()
	return s.Import(name, r, replace)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var stamp = time.Date(2026, 12, 24, 10, 11, 12, 345678000, time.UTC)

// fillTree makes a volume's worth of everything a tar can carry.
func fillTree(t *testing.T, dir string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Join(dir, "a/deep/er"), 0o755))
	must(t, os.Mkdir(filepath.Join(dir, "empty"), 0o700))
	must(t, os.Mkdir(filepath.Join(dir, "shared"), 0o755))
	must(t, os.Chmod(filepath.Join(dir, "shared"), 0o2775|fs.ModeSetgid))
	must(t, os.WriteFile(filepath.Join(dir, "a/file"), []byte("hello volume"), 0o640))
	must(t, os.WriteFile(filepath.Join(dir, "a/deep/er/run.sh"), []byte("#!/bin/sh\necho hi\n"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "big"), bytes.Repeat([]byte("0123456789"), 100000), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "hard1"), []byte("linked"), 0o644))
	must(t, os.Link(filepath.Join(dir, "hard1"), filepath.Join(dir, "hard2")))
	must(t, os.Symlink("a/file", filepath.Join(dir, "rel")))
	must(t, os.Symlink("/etc/passwd", filepath.Join(dir, "abs"))) // kept as is, never followed
	must(t, os.Symlink("nowhere", filepath.Join(dir, "dangling")))
	must(t, os.Chmod(filepath.Join(dir, "a/file"), 0o640))
	for _, p := range []string{"a/file", "a/deep/er/run.sh", "big", "a/deep/er", "a/deep", "a", "empty", "."} {
		must(t, os.Chtimes(filepath.Join(dir, p), stamp, stamp))
	}
	must(t, os.Chmod(dir, 0o750))
}

type node struct {
	mode     fs.FileMode
	uid, gid int
	content  string
	link     string
	mtime    time.Time
}

// snapshot describes the tree under dir, by slash path.
func snapshot(t *testing.T, dir string) map[string]node {
	t.Helper()
	out := map[string]node{}
	must(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		n := node{mode: fi.Mode()}
		n.uid, n.gid, _ = ownerOf(fi)
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			n.link, _ = os.Readlink(p)
		case fi.Mode().IsRegular():
			b, _ := os.ReadFile(p)
			n.content, n.mtime = string(b), fi.ModTime()
		case fi.IsDir():
			n.mtime = fi.ModTime()
		}
		out[filepath.ToSlash(rel)] = n
		return nil
	}))
	return out
}

func sameInode(t *testing.T, a, b string) bool {
	t.Helper()
	fa, err := os.Stat(a)
	must(t, err)
	fb, err := os.Stat(b)
	must(t, err)
	return os.SameFile(fa, fb)
}

// tarOf builds an archive from headers; a regular file's body is its
// Linkname field's twin, given in bodies.
func tarOf(t *testing.T, hdrs []tar.Header, bodies map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range hdrs {
		body := bodies[h.Name]
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		h.Uid, h.Gid = os.Getuid(), os.Getgid()
		must(t, tw.WriteHeader(&h))
		if h.Typeflag == tar.TypeReg && body != "" {
			_, err := tw.Write([]byte(body))
			must(t, err)
		}
	}
	must(t, tw.Close())
	return buf.Bytes()
}

// --- tests ---

func TestExportImportRoundTrip(t *testing.T) {
	for _, gz := range []bool{false, true} {
		t.Run(map[bool]string{false: "tar", true: "gzip"}[gz], func(t *testing.T) {
			s := testStore(t)
			src := newVolume(t, s, "src")
			fillTree(t, src)
			archive := export(t, s, "src", gz)
			if gz != (archive[0] == 0x1f && archive[1] == 0x8b) {
				t.Fatalf("gzip = %v, magic %x", gz, archive[:2])
			}
			dst := newVolume(t, s, "dst")
			rep, err := importInto(s, "dst", bytes.NewReader(archive), false)
			if err != nil {
				t.Fatal(err)
			}
			want, got := snapshot(t, src), snapshot(t, dst)
			if rep.Entries != len(want) || rep.Skipped != 0 {
				t.Errorf("report = %+v, want %d entries", rep, len(want))
			}
			for p, w := range want {
				g, ok := got[p]
				switch {
				case !ok:
					t.Errorf("%s missing after restore", p)
				case g.mode != w.mode || g.uid != w.uid || g.gid != w.gid || g.link != w.link || g.content != w.content:
					t.Errorf("%s = %v %d:%d %q, want %v %d:%d %q", p, g.mode, g.uid, g.gid, g.link, w.mode, w.uid, w.gid, w.link)
				case !g.mtime.Equal(w.mtime):
					t.Errorf("%s mtime = %v, want %v", p, g.mtime, w.mtime)
				}
			}
			if len(got) != len(want) {
				t.Errorf("restored %d entries, want %d", len(got), len(want))
			}
			if !sameInode(t, filepath.Join(dst, "hard1"), filepath.Join(dst, "hard2")) {
				t.Error("hard link not restored as a link")
			}
		})
	}
}

func TestExportNamesAndLinks(t *testing.T) {
	s := testStore(t)
	fillTree(t, newVolume(t, s, "vol"))
	tr := tar.NewReader(bytes.NewReader(export(t, s, "vol", false)))
	types := map[string]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		must(t, err)
		types[h.Name] = h.Typeflag
		if h.Uname != "" || h.Gname != "" {
			t.Errorf("%s carries names %q/%q", h.Name, h.Uname, h.Gname)
		}
	}
	for name, want := range map[string]byte{"./": tar.TypeDir, "a/": tar.TypeDir, "a/file": tar.TypeReg, "rel": tar.TypeSymlink, "hard2": tar.TypeLink} {
		if types[name] != want {
			t.Errorf("%s type %q, want %q (all: %v)", name, types[name], want, types)
		}
	}
}

func TestImportRefusesEscapes(t *testing.T) {
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim")
	must(t, os.WriteFile(victim, []byte("safe"), 0o644))
	dir := func(n string) tar.Header { return tar.Header{Name: n, Typeflag: tar.TypeDir, Mode: 0o755} }
	file := func(n string) tar.Header { return tar.Header{Name: n, Typeflag: tar.TypeReg} }
	sym := func(n, to string) tar.Header { return tar.Header{Name: n, Typeflag: tar.TypeSymlink, Linkname: to} }
	hard := func(n, to string) tar.Header { return tar.Header{Name: n, Typeflag: tar.TypeLink, Linkname: to} }
	for _, tc := range []struct {
		name string
		hdrs []tar.Header
	}{
		{"dot-dot", []tar.Header{file("../pwned")}},
		{"dot-dot inside", []tar.Header{dir("a/"), file("a/../../pwned")}},
		{"absolute", []tar.Header{file(filepath.Join(outside, "pwned"))}},
		{"through absolute symlink", []tar.Header{sym("l", outside), file("l/pwned")}},
		{"through relative symlink", []tar.Header{sym("l", "../../../../../../../.."+outside), file("l/pwned")}},
		{"through symlink chain", []tar.Header{sym("b", outside), sym("a", "b"), file("a/pwned")}},
		{"dir through symlink", []tar.Header{sym("l", outside), dir("l/sub/")}},
		{"symlink then nested", []tar.Header{sym("l", outside), file("l/x/y")}},
		{"hard link up", []tar.Header{hard("h", "../victim")}},
		{"hard link absolute", []tar.Header{hard("h", victim)}},
		{"hard link through symlink", []tar.Header{sym("l", outside), hard("h", "l/victim")}},
		{"symlink over file then write", []tar.Header{sym("vol", victim), sym("d", outside), file("d/victim")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			data := newVolume(t, s, "vol")
			bodies := map[string]string{}
			for _, h := range tc.hdrs {
				bodies[h.Name] = "pwned"
			}
			_, err := importInto(s, "vol", bytes.NewReader(tarOf(t, tc.hdrs, bodies)), false)
			if errs.Status(err) != 400 {
				t.Fatalf("import = %v (status %d), want a refusal", err, errs.Status(err))
			}
			if b, _ := os.ReadFile(victim); string(b) != "safe" {
				t.Fatalf("victim = %q", b)
			}
			entries, _ := os.ReadDir(outside)
			if len(entries) != 1 {
				t.Fatalf("outside now holds %v", entries)
			}
			if empty, _ := isEmptyDir(data); !empty {
				t.Fatal("a refused archive left data in the volume")
			}
			if _, err := os.Lstat(filepath.Join(filepath.Dir(data), stagingDir)); !os.IsNotExist(err) {
				t.Fatalf("staging left behind: %v", err)
			}
		})
	}
}

func TestImportReplacesSymlinkNotTarget(t *testing.T) {
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim")
	must(t, os.WriteFile(victim, []byte("safe"), 0o644))
	s := testStore(t)
	data := newVolume(t, s, "vol")
	hdrs := []tar.Header{{Name: "x", Typeflag: tar.TypeSymlink, Linkname: victim}, {Name: "x", Typeflag: tar.TypeReg}}
	if _, err := importInto(s, "vol", bytes.NewReader(tarOf(t, hdrs, map[string]string{"x": "new"})), false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "safe" {
		t.Fatalf("victim = %q", b)
	}
	if fi, _ := os.Lstat(filepath.Join(data, "x")); !fi.Mode().IsRegular() {
		t.Fatalf("x = %v", fi.Mode())
	}
}

func TestImportBadArchives(t *testing.T) {
	good := tarOf(t, []tar.Header{{Name: "f", Typeflag: tar.TypeReg}}, map[string]string{"f": strings.Repeat("x", 4096)})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(good)
	_ = zw.Close()
	for name, b := range map[string][]byte{
		"garbage":        bytes.Repeat([]byte("not a tar "), 100),
		"truncated":      good[:700],
		"truncated gzip": gz.Bytes()[:gz.Len()/2],
		"bad gzip":       {0x1f, 0x8b, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			newVolume(t, s, "vol")
			if _, err := importInto(s, "vol", bytes.NewReader(b), false); errs.Status(err) != 400 {
				t.Fatalf("import = %v", err)
			}
		})
	}
}

func TestImportSkipsDevicesAndEmpty(t *testing.T) {
	s := testStore(t)
	data := newVolume(t, s, "vol")
	hdrs := []tar.Header{{Name: "fifo", Typeflag: tar.TypeFifo}, {Name: "d/f", Typeflag: tar.TypeReg}, {Name: "d/f", Typeflag: tar.TypeReg}}
	rep, err := importInto(s, "vol", bytes.NewReader(tarOf(t, hdrs, map[string]string{"d/f": "last"})), false)
	if err != nil || rep.Skipped != 1 || rep.Entries != 2 {
		t.Fatalf("report %+v, %v", rep, err)
	}
	if b, _ := os.ReadFile(filepath.Join(data, "d/f")); string(b) != "last" {
		t.Fatalf("d/f = %q", b)
	}
	if rep, err := importInto(s, "vol", bytes.NewReader(nil), true); err != nil || rep.Entries != 0 {
		t.Fatalf("empty archive: %+v %v", rep, err)
	}
	if empty, _ := isEmptyDir(data); !empty {
		t.Fatal("an empty archive with replace left data")
	}
}

func TestImportDirAfterContents(t *testing.T) {
	s := testStore(t)
	data := newVolume(t, s, "vol")
	hdrs := []tar.Header{{Name: "d/f", Typeflag: tar.TypeReg}, {Name: "d/", Typeflag: tar.TypeDir, Mode: 0o750, ModTime: stamp}}
	if _, err := importInto(s, "vol", bytes.NewReader(tarOf(t, hdrs, map[string]string{"d/f": "x"})), false); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(data, "d"))
	if err != nil || fi.Mode().Perm() != 0o750 || !fi.ModTime().Equal(stamp.Truncate(time.Second)) {
		t.Fatalf("d = %v %v %v", fi.Mode(), fi.ModTime(), err)
	}
	// a directory where a file is: refused, not merged
	bad := []tar.Header{{Name: "f", Typeflag: tar.TypeReg}, {Name: "f/", Typeflag: tar.TypeDir}}
	if _, err := importInto(s, "vol", bytes.NewReader(tarOf(t, bad, map[string]string{"f": "x"})), true); errs.Status(err) != 400 {
		t.Fatalf("dir over file = %v", err)
	}
}

func TestImportNonEmptyAndReplace(t *testing.T) {
	s := testStore(t)
	data := newVolume(t, s, "vol")
	must(t, os.WriteFile(filepath.Join(data, "old"), []byte("old"), 0o644))
	archive := tarOf(t, []tar.Header{{Name: "new", Typeflag: tar.TypeReg}}, map[string]string{"new": "new"})
	if _, err := importInto(s, "vol", bytes.NewReader(archive), false); errs.Status(err) != 409 || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("import into data = %v", err)
	}
	// a refused archive with replace keeps the old data
	bad := tarOf(t, []tar.Header{{Name: "../x", Typeflag: tar.TypeReg}}, nil)
	if _, err := importInto(s, "vol", bytes.NewReader(bad), true); errs.Status(err) != 400 {
		t.Fatalf("bad replace = %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, "old")); err != nil {
		t.Fatalf("old data gone after a refused import: %v", err)
	}
	if _, err := importInto(s, "vol", bytes.NewReader(archive), true); err != nil {
		t.Fatal(err)
	}
	snap := snapshot(t, data)
	if _, ok := snap["old"]; ok || snap["new"].content != "new" {
		t.Fatalf("after replace: %v", snap)
	}
	for _, left := range []string{stagingDir, oldDir} {
		if _, err := os.Lstat(filepath.Join(filepath.Dir(data), left)); !os.IsNotExist(err) {
			t.Errorf("%s left behind", left)
		}
	}
}

func TestImportKeepsRootMetaWithoutDotEntry(t *testing.T) {
	s := testStore(t)
	data := newVolume(t, s, "vol")
	must(t, os.Chmod(data, 0o711))
	archive := tarOf(t, []tar.Header{{Name: "f", Typeflag: tar.TypeReg}}, map[string]string{"f": "x"})
	if _, err := importInto(s, "vol", bytes.NewReader(archive), true); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(data); fi.Mode().Perm() != 0o711 {
		t.Fatalf("root mode = %v", fi.Mode())
	}
}

func TestImportOwnerNeedsPrivilege(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may give files away")
	}
	s := testStore(t)
	newVolume(t, s, "vol")
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	must(t, tw.WriteHeader(&tar.Header{Name: "f", Typeflag: tar.TypeReg, Mode: 0o644, Uid: 0, Gid: 0}))
	must(t, tw.Close())
	if _, err := importInto(s, "vol", &buf, false); err == nil || !strings.Contains(err.Error(), "owner") {
		t.Fatalf("import of root's file = %v; an owner that can't be set must fail it", err)
	}
}

func TestClaims(t *testing.T) {
	s := testStore(t)
	newVolume(t, s, "vol")
	if _, err := s.Claim("nope", OpExport); errs.Status(err) != 404 {
		t.Fatalf("claim missing = %v", err)
	}
	release, err := s.Claim("vol", OpImport)
	must(t, err)
	if _, err := s.Claim("vol", OpExport); errs.Status(err) != 409 || !strings.Contains(err.Error(), "being restored") {
		t.Fatalf("second claim = %v", err)
	}
	if err := s.Remove("vol"); errs.Status(err) != 409 {
		t.Fatalf("remove while claimed = %v", err)
	}
	if err := s.Export("vol", io.Discard, false); err == nil {
		t.Fatal("export under an import claim")
	}
	release()
	if s.Busy("vol") != "" {
		t.Fatal("still busy")
	}
	if _, err := s.Import("vol", bytes.NewReader(nil), false); err == nil {
		t.Fatal("import without a claim")
	}
	must(t, s.Remove("vol"))
}

func TestOpenRecoversInterruptedImport(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	must(t, err)
	data := newVolume(t, s, "vol")
	must(t, os.WriteFile(filepath.Join(data, "keep"), []byte("k"), 0o644))
	vdir := filepath.Dir(data)
	must(t, os.Mkdir(filepath.Join(vdir, stagingDir), 0o700))
	must(t, os.Rename(data, filepath.Join(vdir, oldDir))) // the crash: between the renames
	s2, err := Open(dir)
	must(t, err)
	if _, err := os.Stat(filepath.Join(s2.Path("vol"), "keep")); err != nil {
		t.Fatalf("data not recovered: %v", err)
	}
	for _, left := range []string{stagingDir, oldDir} {
		if _, err := os.Lstat(filepath.Join(vdir, left)); !os.IsNotExist(err) {
			t.Errorf("%s left behind", left)
		}
	}
}

func TestEntryPath(t *testing.T) {
	for in, want := range map[string]string{
		"./": ".", ".": ".", "a": "a", "a/": "a", "./a/b": "a/b", "a//b/./c": "a/b/c", "dir\\name": "dir\\name",
		"": "!", "/": "!", "/a": "!", "..": "!", "../a": "!", "a/../b": "!", "a/..": "!", "a\x00b": "!",
	} {
		got, err := entryPath(in)
		if want == "!" {
			if err == nil {
				t.Errorf("entryPath(%q) = %q, want a refusal", in, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("entryPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestExportSkipsSockets(t *testing.T) {
	s := testStore(t)
	data := newVolume(t, s, "vol")
	sock := filepath.Join(data, "s")
	if len(sock) > 100 {
		t.Skip("temp path too long for a socket")
	}
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	must(t, err)
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: sock}); err != nil {
		t.Skipf("bind: %v", err)
	}
	tr := tar.NewReader(bytes.NewReader(export(t, s, "vol", false)))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		must(t, err)
		if h.Name == "s" {
			t.Fatal("socket exported")
		}
	}
}
