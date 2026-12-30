package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// tree makes a volume's files in dir.
func tree(t *testing.T, dir string) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "a", "b"), 0o750))
	must(os.WriteFile(filepath.Join(dir, "top.txt"), []byte("top"), 0o640))
	must(os.WriteFile(filepath.Join(dir, "a", "b", "deep.bin"), bytes.Repeat([]byte{7}, 100_000), 0o600))
	must(os.Symlink("a/b/deep.bin", filepath.Join(dir, "link")))
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	must(os.Chtimes(filepath.Join(dir, "top.txt"), old, old))
}

// same checks that got holds tree's files.
func same(t *testing.T, got string) {
	t.Helper()
	if b, err := os.ReadFile(filepath.Join(got, "top.txt")); err != nil || string(b) != "top" {
		t.Fatalf("top.txt %q %v", b, err)
	}
	st, err := os.Stat(filepath.Join(got, "top.txt"))
	if err != nil || st.Mode().Perm() != 0o640 || !st.ModTime().Equal(time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("top.txt's mode and time: %v %v", st, err)
	}
	if st, err := os.Stat(filepath.Join(got, "a")); err != nil || st.Mode().Perm() != 0o750 {
		t.Fatalf("a: %v %v", st, err)
	}
	if b, err := os.ReadFile(filepath.Join(got, "a", "b", "deep.bin")); err != nil || len(b) != 100_000 {
		t.Fatalf("deep.bin %d %v", len(b), err)
	}
	if l, err := os.Readlink(filepath.Join(got, "link")); err != nil || l != "a/b/deep.bin" {
		t.Fatalf("link %q %v", l, err)
	}
}

func TestArchiveRoundTrip(t *testing.T) {
	for _, gz := range []bool{false, true} {
		src := t.TempDir()
		tree(t, src)
		var buf bytes.Buffer
		n, err := writeArchive(src, &buf, gz)
		if err != nil || n != 6 { // ., top.txt, a, a/b, deep.bin, link
			t.Fatalf("gz %v: %d entries, %v", gz, n, err)
		}
		dst := t.TempDir()
		rep, err := extractArchive(bytes.NewReader(buf.Bytes()), dst)
		if err != nil || rep.Entries != 6 {
			t.Fatalf("gz %v: %+v %v", gz, rep, err)
		}
		same(t, dst)
		// cut short: refused
		if _, err := extractArchive(bytes.NewReader(buf.Bytes()[:buf.Len()/2]), t.TempDir()); err == nil {
			t.Errorf("gz %v: a cut archive was taken", gz)
		}
	}
}

// archiveOf is a tar of the given entries.
func archiveOf(t *testing.T, hs ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range hs {
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(h.Linkname))
		}
		body := h.Linkname
		if h.Typeflag == tar.TypeReg {
			h.Linkname = ""
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			_, _ = io.WriteString(tw, body)
		}
	}
	_ = tw.Close()
	return buf.Bytes()
}

func TestExtractRefuses(t *testing.T) {
	outside := t.TempDir()
	for name, data := range map[string][]byte{
		"empty":    {},
		"no entry": archiveOf(t),
		"dotdot":   archiveOf(t, &tar.Header{Name: "../evil", Typeflag: tar.TypeReg, Mode: 0o644, Linkname: "x"}),
		"absolute": archiveOf(t, &tar.Header{Name: "/etc/evil", Typeflag: tar.TypeReg, Mode: 0o644, Linkname: "x"}),
		// a link out, then a file through it: the root refuses
		"through a link": archiveOf(t, &tar.Header{Name: "out", Typeflag: tar.TypeSymlink, Linkname: outside},
			&tar.Header{Name: "out/evil", Typeflag: tar.TypeReg, Mode: 0o644, Linkname: "x"}),
		"hard link out": archiveOf(t, &tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "../x"}),
	} {
		if _, err := extractArchive(bytes.NewReader(data), t.TempDir()); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("wrote outside: %v", ents)
	}
	// devices are skipped, missing parents made, hard links kept
	dst := t.TempDir()
	rep, err := extractArchive(bytes.NewReader(archiveOf(t,
		&tar.Header{Name: "x/y/f", Typeflag: tar.TypeReg, Mode: 0o644, Linkname: "hi"},
		&tar.Header{Name: "x/h", Typeflag: tar.TypeLink, Linkname: "x/y/f"},
		&tar.Header{Name: "fifo", Typeflag: tar.TypeFifo, Mode: 0o644})), dst)
	if err != nil || rep.Entries != 2 || rep.Skipped != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "x", "h")); string(b) != "hi" {
		t.Fatalf("hard link %q", b)
	}
}

func TestVolumeEndpoints(t *testing.T) {
	e := start(t)
	base := t.TempDir()
	retain := func(pv *corev1.PersistentVolume) {
		pv.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimRetain
	}
	src := filepath.Join(base, "pv-src")
	tree(t, src)
	e.volume("pv-src", src, node, retain)
	dst := filepath.Join(base, "pv-dst")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	e.volume("pv-dst", dst, node, retain)
	e.volume("pv-other", filepath.Join(base, "x"), "node-2", retain)
	e.volume("pv-missing", filepath.Join(base, "missing"), node, retain)
	srv := httptest.NewServer(e.agent.streamHandler())
	defer srv.Close()
	do := func(method, path string, body []byte) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, bytes.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	code, archive := do("GET", "/volumes/pv-src/export?compress=gzip", nil)
	if code != 200 {
		t.Fatalf("export %d %s", code, archive)
	}
	if _, err := gzip.NewReader(bytes.NewReader(archive)); err != nil {
		t.Fatalf("not gzip: %v", err)
	}
	// into an empty volume
	if code, b := do("PUT", "/volumes/pv-dst/import", archive); code != 200 {
		t.Fatalf("import %d %s", code, b)
	} else {
		var rep restoreReport
		if err := json.Unmarshal(b, &rep); err != nil || rep.Entries != 6 {
			t.Fatalf("report %s %v", b, err)
		}
	}
	same(t, dst)
	// one with files: only replaced, and then only those of the archive
	if code, b := do("PUT", "/volumes/pv-dst/import", archive); code != 409 || !strings.Contains(string(b), "--replace") {
		t.Fatalf("over files: %d %s", code, b)
	}
	_ = os.WriteFile(filepath.Join(dst, "stray"), []byte("x"), 0o644)
	if code, b := do("PUT", "/volumes/pv-dst/import?replace=1", archive); code != 200 {
		t.Fatalf("replace %d %s", code, b)
	}
	same(t, dst)
	if _, err := os.Stat(filepath.Join(dst, "stray")); !os.IsNotExist(err) {
		t.Fatalf("a file not in the archive stayed: %v", err)
	}
	// a broken archive leaves the volume as it was
	if code, _ := do("PUT", "/volumes/pv-dst/import?replace=1", archive[:len(archive)/2]); code != 400 {
		t.Fatalf("broken archive: %d", code)
	}
	same(t, dst)
	if ents, _ := os.ReadDir(base); len(ents) != 2 {
		t.Fatalf("staging left behind: %v", ents)
	}
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{"GET", "/volumes/nope/export", 404},
		{"GET", "/volumes/pv-other/export", 400},
		{"GET", "/volumes/pv-missing/export", 409},
	} {
		if code, b := do(tc.method, tc.path, nil); code != tc.code {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, code, b)
		}
	}
	// a pod here uses the claim: no restore
	p := simple("user", "busybox")
	p.Spec.Volumes = []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "c-pv-dst"}}}}
	e.create(p)
	e.eventually("the pod is seen", func() error {
		if e.agent.volumeUser(mustPV(t, e, "pv-dst")) == "" {
			return fmt.Errorf("not yet")
		}
		return nil
	})
	if code, b := do("PUT", "/volumes/pv-dst/import?replace=1", archive); code != 409 || !strings.Contains(string(b), "default/user") {
		t.Fatalf("in use: %d %s", code, b)
	}
}

func mustPV(t *testing.T, e *env, name string) *corev1.PersistentVolume {
	t.Helper()
	pv, err := e.client.CoreV1().PersistentVolumes().Get(e.ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return pv
}
