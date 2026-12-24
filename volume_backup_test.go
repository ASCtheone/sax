//go:build !sax_core && !sax_vm

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/asc/sax/internal/volbackup"
)

// fakeVolumeEngine serves the engine's volume archive endpoints; every
// request is recorded as "METHOD name?query".
type fakeVolumeEngine struct {
	mu       sync.Mutex
	calls    []string
	imported map[string][]byte
}

func (f *fakeVolumeEngine) record(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakeVolumeEngine) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeVolumeEngine) got(name string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.imported[name]
}

func (f *fakeVolumeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.Split(strings.TrimPrefix(r.URL.Path, "/sax/volumes/"), "/")[0]
	f.record(r.Method + " " + name + "?" + r.URL.RawQuery)
	if strings.HasPrefix(name, "missing") {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"get `+name+`: no such volume"}`)
		return
	}
	if r.Method == http.MethodPut {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.imported[name] = b
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"Entries":2,"Skipped":0}`)
		return
	}
	_, _ = w.Write(volumeArchive(name, r.URL.Query().Get("compress") == "gzip"))
}

// volumeArchive is a two-entry tar holding the volume's name.
func volumeArchive(name string, gz bool) []byte {
	var buf bytes.Buffer
	var w io.Writer = &buf
	zw := gzip.NewWriter(&buf)
	if gz {
		w = zw
	}
	tw := tar.NewWriter(w)
	_ = tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
	_ = tw.WriteHeader(&tar.Header{Name: "name", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(name))})
	_, _ = io.WriteString(tw, name)
	_ = tw.Close()
	if gz {
		_ = zw.Close()
	}
	return buf.Bytes()
}

// useFakeVolumeEngine points volumeEngine at a fake for the test.
func useFakeVolumeEngine(t *testing.T) *fakeVolumeEngine {
	t.Helper()
	f := &fakeVolumeEngine{imported: map[string][]byte{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "http://")
	restore := volumeEngine
	t.Cleanup(func() { volumeEngine = restore })
	volumeEngine = func(string) (volbackup.Client, error) {
		return volbackup.Client{Dial: func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		}}, nil
	}
	return f
}

func TestBackupAndRestoreVolume(t *testing.T) {
	f := useFakeVolumeEngine(t)
	c, _ := volumeEngine("default")
	ctx := context.Background()
	dir := t.TempDir()
	for _, tc := range []struct {
		file  string
		pause bool
		query string
	}{
		{filepath.Join(dir, "a.tar.gz"), true, "compress=gzip&pause=1"},
		{filepath.Join(dir, "a.tar"), false, ""},
	} {
		sum, err := backupVolume(ctx, c, backupRequest{volume: "data", file: tc.file, pause: tc.pause}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(tc.file)
		if err != nil || fi.Mode().Perm() != 0o600 || fi.Size() != sum.Bytes || sum.Entries != 2 {
			t.Fatalf("%s: %v %+v", tc.file, err, sum)
		}
		if calls := f.log(); calls[len(calls)-1] != "GET data?"+tc.query {
			t.Fatalf("call = %s", calls[len(calls)-1])
		}
	}
	var stdout bytes.Buffer
	if _, err := backupVolume(ctx, c, backupRequest{volume: "data", file: "-"}, &stdout); err != nil || stdout.Len() == 0 {
		t.Fatalf("to stdout: %v (%d bytes)", err, stdout.Len())
	}
	missing := filepath.Join(dir, "missing.tar.gz")
	if _, err := backupVolume(ctx, c, backupRequest{volume: "missing", file: missing}, io.Discard); err == nil || !strings.Contains(err.Error(), "no such volume") {
		t.Fatalf("missing volume = %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("a failed backup left files: %v", entries)
	}
	if _, err := restoreVolume(ctx, c, "data", filepath.Join(dir, "a.tar"), true, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.got("data"), volumeArchive("data", false)) {
		t.Fatal("restore sent other bytes")
	}
	if _, err := restoreVolume(ctx, c, "data", "-", false, strings.NewReader("stdin")); err != nil || string(f.got("data")) != "stdin" {
		t.Fatalf("from stdin: %v %q", err, f.got("data"))
	}
	if _, err := restoreVolume(ctx, c, "data", filepath.Join(dir, "nope"), false, nil); err == nil {
		t.Fatal("missing file restored")
	}
}

func TestDescribe(t *testing.T) {
	if s := describeBackup("db", "/b/db.tar.gz", volbackup.Summary{Entries: 3, Bytes: 10, SHA256: "ab"}); s != "backed up volume db to /b/db.tar.gz (3 entries, 10 bytes, sha256 ab)" {
		t.Fatal(s)
	}
	if s := describeRestore("db", volbackup.Report{Entries: 3, Skipped: 1}); !strings.Contains(s, "1 devices or FIFOs skipped") {
		t.Fatal(s)
	}
}
