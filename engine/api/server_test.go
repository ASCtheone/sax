package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/system"
)

type fakeBackend struct {
	info   SystemInfo
	err    error
	images *fakeImages
}

func (f fakeBackend) System(context.Context) (SystemInfo, error) { return f.info, f.err }

func (f fakeBackend) img() *fakeImages {
	if f.images == nil {
		return &fakeImages{}
	}
	return f.images
}

func (f fakeBackend) PullImage(ctx context.Context, o PullOptions, p func(jsonstream.Message)) error {
	return f.img().PullImage(ctx, o, p)
}
func (f fakeBackend) ListImages(ctx context.Context, o ListOptions) ([]image.Summary, error) {
	return f.img().ListImages(ctx, o)
}
func (f fakeBackend) InspectImage(ctx context.Context, n string) (image.InspectResponse, error) {
	return f.img().InspectImage(ctx, n)
}
func (f fakeBackend) RemoveImage(ctx context.Context, n string, force bool) ([]image.DeleteResponse, error) {
	return f.img().RemoveImage(ctx, n, force)
}
func (f fakeBackend) TagImage(ctx context.Context, src, repo, tag string) error {
	return f.img().TagImage(ctx, src, repo, tag)
}

type fakeHost struct{}

func (fakeHost) Facts() HostFacts {
	return HostFacts{Hostname: "saxvm", KernelVersion: "6.12.28", OperatingSystem: "Alpine Linux v3.25",
		OSVersion: "3.25.0", Arch: "aarch64", GOARCH: "arm64", NCPU: 4, MemTotal: 4 << 30, CgroupVersion: "2"}
}

func newTestServer(b Backend) *Server {
	return New(Config{Version: "0.4.0-test", GitCommit: "abc", ID: "ID1", RootDir: "/var/lib/sax/engine"}, b, fakeHost{})
}

func do(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestPing(t *testing.T) {
	s := newTestServer(fakeBackend{})
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		for _, p := range []string{"/_ping", "/v1.44/_ping"} {
			rec := do(t, s, m, p)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s = %d", m, p, rec.Code)
			}
			if rec.Header().Get("Api-Version") != MaxAPIVersion || rec.Header().Get("Ostype") != "linux" {
				t.Fatalf("%s %s headers = %v", m, p, rec.Header())
			}
			if m == http.MethodGet && rec.Body.String() != "OK" {
				t.Fatalf("GET %s body = %q", p, rec.Body.String())
			}
		}
	}
}

func TestVersion(t *testing.T) {
	s := newTestServer(fakeBackend{info: SystemInfo{ContainerdVersion: "v2.4.2", ContainerdRevision: "b7a2"}})
	rec := do(t, s, http.MethodGet, "/v1.56/version")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var v system.VersionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.APIVersion != MaxAPIVersion || v.MinAPIVersion != MinAPIVersion || v.Os != "linux" || v.Arch != "arm64" ||
		v.Version != "0.4.0-test" || v.KernelVersion != "6.12.28" || !strings.Contains(v.Platform.Name, "sax") {
		t.Fatalf("version = %+v", v)
	}
	var names []string
	for _, c := range v.Components {
		names = append(names, c.Name+"="+c.Version)
	}
	if strings.Join(names, ",") != "Engine=0.4.0-test,containerd=v2.4.2" {
		t.Fatalf("components = %v", names)
	}
}

func TestInfo(t *testing.T) {
	s := newTestServer(fakeBackend{info: SystemInfo{ContainerdVersion: "v2.4.2", ContainerdRevision: "b7a2",
		Containers: 3, Running: 1, Stopped: 2, Images: 5, ContainerdAddress: "/run/containerd/containerd.sock", Namespace: "sax"}})
	rec := do(t, s, http.MethodGet, "/info")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var i system.Info
	if err := json.Unmarshal(rec.Body.Bytes(), &i); err != nil {
		t.Fatal(err)
	}
	if i.ID != "ID1" || i.Containers != 3 || i.ContainersRunning != 1 || i.Images != 5 || i.NCPU != 4 ||
		i.OSType != "linux" || i.Name != "saxvm" || i.ServerVersion != "0.4.0-test" || i.ContainerdCommit.ID != "b7a2" ||
		i.Containerd == nil || i.Containerd.Namespaces.Containers != "sax" || i.DockerRootDir != "/var/lib/sax/engine" ||
		i.Swarm.LocalNodeState != "inactive" {
		t.Fatalf("info = %+v", i)
	}
}

func TestVersionBounds(t *testing.T) {
	s := newTestServer(fakeBackend{})
	for _, p := range []string{"/v1.99/version", "/v1.20/version"} {
		rec := do(t, s, http.MethodGet, p)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"message"`) {
			t.Fatalf("%s = %d %s", p, rec.Code, rec.Body)
		}
	}
}

func TestNotFoundAndMethod(t *testing.T) {
	s := newTestServer(fakeBackend{})
	rec := do(t, s, http.MethodGet, "/v1.57/networks")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not implemented by sax yet") {
		t.Fatalf("unknown endpoint = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodPost, "/version"); rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
		t.Fatalf("POST /version = %d", rec.Code)
	}
}

func TestBackendError(t *testing.T) {
	s := newTestServer(fakeBackend{err: errors.New("containerd down")})
	rec := do(t, s, http.MethodGet, "/info")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "containerd down") {
		t.Fatalf("info with backend error = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodGet, "/_ping"); rec.Code != http.StatusOK {
		t.Fatalf("ping must not depend on the backend: %d", rec.Code)
	}
}
