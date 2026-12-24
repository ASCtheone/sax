package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/asc/sax/engine/errs"
)

type fakeVolumeArchive struct {
	fakeBackend
	exportOpts VolumeExportOptions
	importOpts VolumeImportOptions
	body       string // what an export writes
	failAfter  bool   // fail once the body is out
	imported   string
	name       string
}

func (f *fakeVolumeArchive) VolumeExport(_ context.Context, name string, o VolumeExportOptions, w io.Writer) error {
	f.name, f.exportOpts = name, o
	switch name {
	case "ghost":
		return errs.NotFound("get ghost: no such volume")
	case "busy":
		return errs.Conflict("volume busy is being restored")
	}
	if _, err := io.WriteString(w, f.body); err != nil {
		return err
	}
	if f.failAfter {
		return errors.New("disk read error")
	}
	return nil
}

func (f *fakeVolumeArchive) VolumeImport(_ context.Context, name string, o VolumeImportOptions, r io.Reader) (VolumeImportReport, error) {
	f.name, f.importOpts = name, o
	b, err := io.ReadAll(r)
	if err != nil {
		return VolumeImportReport{}, err
	}
	f.imported = string(b)
	if name == "full" {
		return VolumeImportReport{}, errs.Conflict("volume full is not empty")
	}
	return VolumeImportReport{Entries: 3, Skipped: 1}, nil
}

func TestVolumeExportRoute(t *testing.T) {
	for _, tc := range []struct {
		path, contentType, body string
		code                    int
		want                    VolumeExportOptions
	}{
		{"/sax/volumes/data/export", "application/x-tar", "TAR", 200, VolumeExportOptions{}},
		{"/v1.47/sax/volumes/data/export?compress=gzip&pause=1", "application/gzip", "GZ", 200, VolumeExportOptions{Gzip: true, Pause: true}},
		{"/sax/volumes/data/export?compress=none&pause=0", "application/x-tar", "", 200, VolumeExportOptions{}},
		{"/sax/volumes/data/export?compress=zstd", "", "", 400, VolumeExportOptions{}},
		{"/sax/volumes/ghost/export", "", "", 404, VolumeExportOptions{}},
		{"/sax/volumes/busy/export", "", "", 409, VolumeExportOptions{}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			f := &fakeVolumeArchive{body: tc.body}
			rec := httptest.NewRecorder()
			newTestServer(f).ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
			if rec.Code != tc.code {
				t.Fatalf("code = %d %s", rec.Code, rec.Body)
			}
			if tc.code != 200 {
				return
			}
			if rec.Body.String() != tc.body || rec.Header().Get("Content-Type") != tc.contentType || f.exportOpts != tc.want || f.name != "data" {
				t.Fatalf("got %q %s %+v %s", rec.Body, rec.Header().Get("Content-Type"), f.exportOpts, f.name)
			}
		})
	}
}

func TestVolumeExportBreaksOnLateError(t *testing.T) {
	f := &fakeVolumeArchive{body: strings.Repeat("x", 1<<16), failAfter: true}
	srv := httptest.NewServer(newTestServer(f))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/sax/volumes/data/export")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("a failed export read as a complete body")
	}
}

func TestVolumeImportRoute(t *testing.T) {
	f := &fakeVolumeArchive{}
	s := newTestServer(f)
	put := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest("PUT", path, strings.NewReader(body)))
		return rec
	}
	if rec := put("/sax/volumes/data/import?replace=1", "TARBYTES"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"Entries":3`) ||
		f.imported != "TARBYTES" || !f.importOpts.Replace || f.name != "data" {
		t.Fatalf("import = %d %s %+v", rec.Code, rec.Body, f)
	}
	if rec := put("/sax/volumes/full/import", "x"); rec.Code != 409 || f.importOpts.Replace {
		t.Fatalf("import full = %d %+v", rec.Code, f.importOpts)
	}
	if rec := do(t, s, "GET", "/sax/volumes/data/import"); rec.Code == 200 {
		t.Fatal("GET import answered")
	}
}

func TestVolumeArchiveNeedsBackend(t *testing.T) {
	s := newTestServer(fakeBackend{})
	for _, r := range []struct{ method, path string }{{"GET", "/sax/volumes/data/export"}, {"PUT", "/sax/volumes/data/import"}} {
		if rec := do(t, s, r.method, r.path); rec.Code != 404 || !strings.Contains(rec.Body.String(), "not implemented") {
			t.Errorf("%s %s = %d %s", r.method, r.path, rec.Code, rec.Body)
		}
	}
}
