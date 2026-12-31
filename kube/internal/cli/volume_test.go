package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/asc/sax/kube/internal/apiserver"
)

// tarball is an archive of one file, gzipped if gz.
func tarball(t *testing.T, gz bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w io.Writer = &buf
	var zw *gzip.Writer
	if gz {
		zw = gzip.NewWriter(&buf)
		w = zw
	}
	tw := tar.NewWriter(w)
	_ = tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
	_ = tw.WriteHeader(&tar.Header{Name: "f", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2})
	_, _ = tw.Write([]byte("hi"))
	_ = tw.Close()
	if zw != nil {
		_ = zw.Close()
	}
	return buf.Bytes()
}

// fakeVolumeAPI is an API server with claim "data" bound to pv-1, claim
// "new" not bound, and the volume archive endpoints; it records imports.
func fakeVolumeAPI(t *testing.T, archive func(gz bool) []byte) (string, *[]string) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/namespaces/apps/persistentvolumeclaims/data":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"kind":"PersistentVolumeClaim","apiVersion":"v1","metadata":{"name":"data","namespace":"apps"},"spec":{"volumeName":"pv-1"}}`)
		case r.URL.Path == "/api/v1/namespaces/default/persistentvolumeclaims/new":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"kind":"PersistentVolumeClaim","apiVersion":"v1","metadata":{"name":"new","namespace":"default"},"spec":{}}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"not found","reason":"NotFound","code":404}`)
		case r.Method == "GET" && r.URL.Path == apiserver.VolumesPath+"/pv-1/export":
			_, _ = w.Write(archive(r.URL.Query().Get("compress") == "gzip"))
		case r.Method == "PUT" && r.URL.Path == apiserver.VolumesPath+"/pv-1/import":
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			got = append(got, fmt.Sprintf("%s %d", r.URL.RawQuery, len(b)))
			mu.Unlock()
			if r.URL.Query().Get("replace") != "1" {
				w.WriteHeader(409)
				_, _ = io.WriteString(w, "volume pv-1 has files: restore with --replace to replace them")
				return
			}
			_, _ = io.WriteString(w, `{"entries":2,"skipped":1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	kc := filepath.Join(t.TempDir(), "kubeconfig")
	conf := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: %q, insecure-skip-tls-verify: true}}]
users: [{name: u, user: {}}]
contexts: [{name: c, context: {cluster: c, user: u}}]
current-context: c
`, srv.URL)
	if err := os.WriteFile(kc, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return kc, &got
}

func TestVolumeBackupRestore(t *testing.T) {
	whole := func(gz bool) []byte { return tarball(t, gz) }
	kc, imports := fakeVolumeAPI(t, whole)
	dir := t.TempDir()
	e, out, errOut := testEnv(t, "sxk")
	run := func(args ...string) int {
		out.Reset()
		errOut.Reset()
		return Run(context.Background(), append([]string{"volume"}, append(args, "--kubeconfig", kc)...), e)
	}
	// a claim, gzipped; a pv, plain tar
	gzFile := filepath.Join(dir, "data.tar.gz")
	if code := run("backup", "data", gzFile, "-n", "apps"); code != 0 || !strings.Contains(out.String(), "backed up volume pv-1 to "+gzFile+" (2 entries") {
		t.Fatalf("backup: %d %q %q", code, out.String(), errOut.String())
	}
	if b, _ := os.ReadFile(gzFile); !bytes.Equal(b, tarball(t, true)) {
		t.Fatal("not the archive")
	}
	if st, _ := os.Stat(gzFile); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	tarFile := filepath.Join(dir, "data.tar")
	if code := run("backup", "pv/pv-1", tarFile); code != 0 {
		t.Fatalf("backup pv: %d %q", code, errOut.String())
	}
	if b, _ := os.ReadFile(tarFile); !bytes.Equal(b, tarball(t, false)) {
		t.Fatal("not the plain archive")
	}
	// to stdout
	if code := run("backup", "pv/pv-1", "-"); code != 0 || out.String() != string(tarball(t, true)) || !strings.Contains(errOut.String(), "backed up volume pv-1") {
		t.Fatalf("stdout: %d %q", code, errOut.String())
	}
	// restore: refused over files, then replaced; from stdin
	if code := run("restore", "data", gzFile, "--namespace=apps"); code != 1 || !strings.Contains(errOut.String(), "--replace") {
		t.Fatalf("restore over files: %d %q", code, errOut.String())
	}
	if code := run("restore", "--replace", "pv/pv-1", gzFile); code != 0 || !strings.Contains(out.String(), "restored volume pv-1 from "+gzFile+" (2 entries; 1 devices or FIFOs left out)") {
		t.Fatalf("restore: %d %q %q", code, out.String(), errOut.String())
	}
	e.In = bytes.NewReader(tarball(t, false))
	if code := run("restore", "pv/pv-1", "-", "--replace"); code != 0 {
		t.Fatalf("restore stdin: %d %q", code, errOut.String())
	}
	if want := fmt.Sprintf(" %d|replace=1 %d|replace=1 %d", len(tarball(t, true)), len(tarball(t, true)), len(tarball(t, false))); strings.Join(*imports, "|") != want {
		t.Fatalf("imports %q, want %q", *imports, want)
	}
	// refusals
	for _, tc := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"backup", "new", filepath.Join(dir, "x")}, 1, "not bound"},
		{[]string{"backup", "nope", filepath.Join(dir, "x")}, 1, "not found"},
		{[]string{"backup", "pv/other", filepath.Join(dir, "x")}, 1, "404"},
		{[]string{"backup", "data"}, 2, ""},
		{[]string{"backup", "data", "f", "--replace"}, 2, ""},
		{[]string{"restore", "pv/pv-1", filepath.Join(dir, "missing")}, 1, "no such file"},
	} {
		if code := run(tc.args...); code != tc.code || !strings.Contains(errOut.String(), tc.msg) {
			t.Errorf("%v: %d %q", tc.args, code, errOut.String())
		}
	}
	if code := Run(context.Background(), []string{"volume"}, e); code != 2 {
		t.Errorf("no op: %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "x")); !os.IsNotExist(err) {
		t.Errorf("a failed backup left a file: %v", err)
	}
	// a cut-off archive is not kept
	kc2, _ := fakeVolumeAPI(t, func(gz bool) []byte { b := tarball(t, gz); return b[:len(b)-30] })
	cut := filepath.Join(dir, "cut.tar.gz")
	if code := Run(context.Background(), []string{"volume", "backup", "pv/pv-1", cut, "--kubeconfig", kc2}, e); code != 1 {
		t.Fatalf("cut: %d", code)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 2 {
		t.Fatalf("files left: %v", ents)
	}
}
