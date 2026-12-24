package volbackup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sampleTar(t *testing.T, gz bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w io.Writer = &buf
	var zw *gzip.Writer
	if gz {
		zw = gzip.NewWriter(&buf)
		w = zw
	}
	tw := tar.NewWriter(w)
	for _, h := range []*tar.Header{{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755}, {Name: "f", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5}} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tw.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if zw != nil {
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

// fakeEngine serves the endpoints from handler and is the client's dial
// target.
func fakeEngine(t *testing.T, handler http.HandlerFunc) Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "http://")
	return Client{Dial: func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}}
}

func TestExport(t *testing.T) {
	for _, tc := range []struct {
		name    string
		gz      bool
		body    func([]byte) []byte
		status  int
		msg     string
		wantErr string
	}{
		{name: "tar", body: func(b []byte) []byte { return b }},
		{name: "gzip", gz: true, body: func(b []byte) []byte { return b }},
		{name: "truncated tar", body: func(b []byte) []byte { return b[:600] }, wantErr: "broke off"},
		{name: "truncated gzip", gz: true, body: func(b []byte) []byte { return b[:len(b)/2] }, wantErr: "broke off"},
		{name: "gzip without trailer", gz: true, body: func(b []byte) []byte { return b[:len(b)-6] }, wantErr: "damaged"},
		{name: "damaged gzip trailer", gz: true, body: func(b []byte) []byte {
			c := bytes.Clone(b)
			c[len(c)-5] ^= 0xff
			return c
		}, wantErr: "damaged"},
		{name: "not gzip", gz: true, body: func([]byte) []byte { return []byte("plain") }, wantErr: "not gzip"},
		{name: "empty", body: func([]byte) []byte { return make([]byte, 1024) }, wantErr: "empty"},
		{name: "missing volume", status: 404, msg: "get db: no such volume", wantErr: "no such volume"},
		{name: "old engine", status: 404, msg: "GET /sax/volumes/db/export: not implemented by sax yet", wantErr: "update sax"},
		{name: "busy", status: 409, msg: "volume db is being restored", wantErr: "being restored"},
		{name: "no message", status: 500, wantErr: "500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var query string
			c := fakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
				query = r.URL.Path + "?" + r.URL.RawQuery
				if tc.status != 0 {
					w.WriteHeader(tc.status)
					if tc.msg != "" {
						_, _ = io.WriteString(w, `{"message":"`+tc.msg+`"}`)
					}
					return
				}
				_, _ = w.Write(tc.body(sampleTar(t, tc.gz)))
			})
			var out bytes.Buffer
			sum, err := c.Export(context.Background(), "db", ExportOptions{Pause: true, Gzip: tc.gz}, &out)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := sampleTar(t, tc.gz)
			h := sha256.Sum256(out.Bytes())
			if !bytes.Equal(out.Bytes(), want) || sum.Entries != 2 || sum.Bytes != int64(len(want)) || sum.SHA256 != hex.EncodeToString(h[:]) {
				t.Fatalf("summary %+v, %d bytes", sum, out.Len())
			}
			wantQuery := "/sax/volumes/db/export?pause=1"
			if tc.gz {
				wantQuery = "/sax/volumes/db/export?compress=gzip&pause=1"
			}
			if query != wantQuery {
				t.Fatalf("query = %s", query)
			}
		})
	}
}

func TestExportBrokenTransfer(t *testing.T) {
	c := fakeEngine(t, func(w http.ResponseWriter, _ *http.Request) {
		b := sampleTar(t, false)
		_, _ = w.Write(b[:512])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	if _, err := c.Export(context.Background(), "db", ExportOptions{}, io.Discard); err == nil {
		t.Fatal("a broken transfer passed")
	}
}

func TestImport(t *testing.T) {
	var got []byte
	var path string
	c := fakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery
		got, _ = io.ReadAll(r.Body)
		if strings.Contains(r.URL.Path, "full") {
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"message":"volume full is not empty"}`)
			return
		}
		_, _ = io.WriteString(w, `{"Entries":2,"Skipped":1}`)
	})
	rep, err := c.Import(context.Background(), "my vol", true, strings.NewReader("TAR"))
	if err != nil || rep != (Report{Entries: 2, Skipped: 1}) || string(got) != "TAR" || path != "PUT /sax/volumes/my vol/import?replace=1" {
		t.Fatalf("import = %+v %v %q %s", rep, err, got, path)
	}
	if _, err := c.Import(context.Background(), "full", false, strings.NewReader("TAR")); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("import full = %v", err)
	}
	bad := fakeEngine(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "nope") })
	if _, err := bad.Import(context.Background(), "x", false, strings.NewReader("")); err == nil {
		t.Fatal("garbage answer accepted")
	}
	if _, err := (Client{}).Import(context.Background(), "x", false, nil); err == nil {
		t.Fatal("no dialer")
	}
	down := Client{Dial: func(context.Context) (net.Conn, error) { return nil, errors.New("refused") }}
	if _, err := down.Export(context.Background(), "x", ExportOptions{}, io.Discard); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("engine down = %v", err)
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "b.tar.gz")
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	if err := WriteFileAtomic(p, func(w io.Writer) error { _, _ = io.WriteString(w, "partial"); return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "old" {
		t.Fatalf("a failed write touched the file: %q", b)
	}
	if err := WriteFileAtomic(p, func(w io.Writer) error { _, err := io.WriteString(w, "new"); return err }); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	if b, _ := os.ReadFile(p); string(b) != "new" || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %q %v", b, fi.Mode())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("temp files left: %v", entries)
	}
	if err := WriteFileAtomic(filepath.Join(dir, "no/such/dir/f"), func(io.Writer) error { return nil }); err == nil {
		t.Fatal("missing dir")
	}
}

func TestFileNamesAndPrune(t *testing.T) {
	at := time.Date(2026, 12, 24, 3, 4, 5, 0, time.FixedZone("x", 3600))
	if got := FileName("shop_db", at); got != "shop_db-20261224T020405Z.tar.gz" {
		t.Fatalf("FileName = %s", got)
	}
	dir := t.TempDir()
	var names []string
	for i := 0; i < 5; i++ {
		names = append(names, FileName("db", at.Add(time.Duration(i)*time.Hour)))
	}
	others := []string{FileName("db-old", at), "db-latest.tar.gz", "db-20261224T020405Z.tar.gz.tmp", FileName("xdb", at)}
	for _, n := range append(append([]string{}, names...), others...) {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		keep, left int
	}{{0, 5}, {7, 5}, {3, 3}, {1, 1}} {
		removed, err := Prune(dir, "db", tc.keep)
		if err != nil {
			t.Fatal(err)
		}
		left, _ := Backups(dir, "db")
		if len(left) != tc.left || (len(left) > 0 && left[len(left)-1] != names[4]) {
			t.Fatalf("keep %d: left %v, removed %v", tc.keep, left, removed)
		}
	}
	for _, n := range others {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Errorf("prune removed %s", n)
		}
	}
	if got, err := Backups(filepath.Join(dir, "none"), "db"); err != nil || got != nil {
		t.Fatalf("missing dir = %v %v", got, err)
	}
}
