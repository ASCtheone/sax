package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

var fakeStat = container.PathStat{Name: "a.txt", Size: 3, Mode: 0o644, Mtime: time.Unix(1700000000, 0).UTC()}

func (f *fakeContainers) ContainerStatPath(_ context.Context, ref, path string) (container.PathStat, error) {
	if path == "/nope" {
		return container.PathStat{}, errs.NotFound("Could not find the file /nope in container " + ref)
	}
	f.record("stat " + ref + " " + path)
	return fakeStat, nil
}

func (f *fakeContainers) ContainerArchivePath(_ context.Context, ref, path string) (io.ReadCloser, container.PathStat, error) {
	if path == "/nope" {
		return nil, container.PathStat{}, errs.NotFound("Could not find the file /nope in container " + ref)
	}
	f.record("get " + ref + " " + path)
	if path == "/broken" {
		return io.NopCloser(io.MultiReader(strings.NewReader("TAR"), errReader{})), fakeStat, nil
	}
	return io.NopCloser(strings.NewReader("TARDATA")), fakeStat, nil
}

func (f *fakeContainers) ContainerExtractToDir(_ context.Context, ref, path string, o ExtractOptions, content io.Reader) error {
	if path == "/file" {
		return errs.Invalid("extraction point is not a directory")
	}
	b, _ := io.ReadAll(content)
	f.record(fmt.Sprintf("put %s %s %q noOverwrite=%t uidgid=%t", ref, path, b, o.NoOverwriteDirNonDir, o.CopyUIDGID))
	return nil
}

func (f *fakeContainers) ContainerExport(_ context.Context, ref string, w io.Writer) error {
	if ref == "missing" {
		return errs.NotFound("No such container: missing")
	}
	f.record("export " + ref)
	_, _ = io.WriteString(w, "ROOTFS")
	if ref == "late" {
		return fmt.Errorf("Error exporting container late: disk gone")
	}
	return nil
}

func pathStat(t *testing.T, h http.Header) container.PathStat {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(h.Get("X-Docker-Container-Path-Stat"))
	if err != nil {
		t.Fatal(err)
	}
	var st container.PathStat
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestArchiveRoutes(t *testing.T) {
	fc := &fakeContainers{}
	s := containersServer(fc)
	rec := do(t, s, http.MethodHead, "/containers/web/archive?path=/a.txt")
	if rec.Code != 200 || pathStat(t, rec.Header()).Name != "a.txt" || rec.Body.Len() != 0 {
		t.Fatalf("head = %d %v", rec.Code, rec.Header())
	}
	rec = do(t, s, http.MethodGet, "/containers/web/archive?path=/a.txt")
	if rec.Code != 200 || rec.Body.String() != "TARDATA" || rec.Header().Get("Content-Type") != "application/x-tar" ||
		pathStat(t, rec.Header()).Mode != os.FileMode(0o644) {
		t.Fatalf("get = %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	if rec := doBody(t, s, http.MethodPut, "/containers/web/archive?path=/data&noOverwriteDirNonDir=1&copyUIDGID=true", "TAR", nil); rec.Code != 200 {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, http.MethodPut, "/containers/web/archive?path=/data", "T2", nil); rec.Code != 200 {
		t.Fatalf("put plain = %d %s", rec.Code, rec.Body)
	}
	rec = do(t, s, http.MethodGet, "/containers/web/export")
	if rec.Code != 200 || rec.Body.String() != "ROOTFS" || rec.Header().Get("Content-Type") != "application/x-tar" {
		t.Fatalf("export = %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	errCases := []struct {
		method, path string
		code         int
	}{
		{http.MethodHead, "/containers/web/archive", 400},
		{http.MethodGet, "/containers/web/archive", 400},
		{http.MethodPut, "/containers/web/archive", 400},
		{http.MethodHead, "/containers/web/archive?path=/nope", 404},
		{http.MethodGet, "/containers/web/archive?path=/nope", 404},
		{http.MethodPut, "/containers/web/archive?path=/file", 400},
		{http.MethodGet, "/containers/missing/export", 404},
		{http.MethodDelete, "/containers/web/archive?path=/a", 404},
		{http.MethodPatch, "/containers/web/archive", 404},
	}
	for _, c := range errCases {
		if rec := do(t, s, c.method, c.path); rec.Code != c.code {
			t.Errorf("%s %s = %d (%s), want %d", c.method, c.path, rec.Code, rec.Body, c.code)
		}
	}
	want := `stat web /a.txt|get web /a.txt|put web /data "TAR" noOverwrite=true uidgid=true|put web /data "T2" noOverwrite=false uidgid=false|export web`
	if got := strings.Join(fc.calls, "|"); got != want {
		t.Fatalf("calls = %s\nwant    %s", got, want)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, fmt.Errorf("disk gone") }

// A stream that fails after the 200 aborts the response, so the client
// sees a broken transfer rather than a short, valid-looking tar.
func TestArchiveAbortsMidStream(t *testing.T) {
	s := containersServer(&fakeContainers{})
	for _, path := range []string{"/containers/web/archive?path=/broken", "/containers/late/export"} {
		func() {
			defer func() {
				if r := recover(); r != http.ErrAbortHandler {
					t.Errorf("%s: recovered %v, want ErrAbortHandler", path, r)
				}
			}()
			do(t, s, http.MethodGet, path)
		}()
	}
}
