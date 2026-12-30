package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// dockerAPI is a Docker API on a unix socket that records its requests.
type dockerAPI struct {
	mu   sync.Mutex
	reqs []string
	body map[string]map[string]any
	tar  []byte
	exec int // polls before an exec finishes
}

func serveDocker(t *testing.T) (*dockerAPI, Engine) {
	dir, err := os.MkdirTemp("", "sxa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	d := &dockerAPI{body: map[string]map[string]any{}}
	srv := &http.Server{Handler: d}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })
	return d, NewDockerEngine(sock, "")
}

func (d *dockerAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/"+apiVersion)
	key := r.Method + " " + path
	d.reqs = append(d.reqs, key+"?"+r.URL.RawQuery)
	b, _ := io.ReadAll(r.Body)
	if r.Header.Get("Content-Type") == "application/json" {
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		d.body[key] = m
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case key == "GET /info":
		reply(map[string]any{"ServerVersion": "1.2", "OSType": "linux", "OperatingSystem": "sax", "KernelVersion": "6.6",
			"Architecture": "aarch64", "NCPU": 8, "MemTotal": 1 << 30})
	case key == "POST /images/create":
		if r.URL.Query().Get("fromImage") == "bad" {
			_, _ = io.WriteString(w, `{"status":"Pulling"}`+"\n"+`{"error":"manifest unknown"}`+"\n")
			return
		}
		_, _ = io.WriteString(w, `{"status":"Pulling"}`+"\n"+`{"status":"Done"}`+"\n")
	case key == "GET /images/there:1/json", key == "GET /images/"+PauseImage+"/json":
		reply(map[string]any{"Id": "sha256:x"})
	case strings.HasPrefix(key, "GET /images/"):
		w.WriteHeader(404)
		reply(map[string]string{"message": "no such image"})
	case key == "POST /containers/create":
		if r.URL.Query().Get("name") == "taken" {
			w.WriteHeader(409)
			reply(map[string]string{"message": "name in use"})
			return
		}
		w.WriteHeader(201)
		reply(map[string]string{"Id": "c1"})
	case key == "GET /containers/json":
		reply([]map[string]string{{"Id": "c1"}, {"Id": "gone"}})
	case key == "GET /containers/gone/json":
		w.WriteHeader(404)
		reply(map[string]string{"message": "no such container"})
	case key == "GET /containers/c1/json":
		reply(map[string]any{"Id": "c1", "Name": "/k8s_x", "Image": "sha256:img",
			"Config":          map[string]any{"Labels": map[string]string{ManagedLabel: "true"}},
			"State":           map[string]any{"Status": "running", "Running": true, "StartedAt": "2026-01-02T03:04:05.5Z", "FinishedAt": "0001-01-01T00:00:00Z"},
			"NetworkSettings": map[string]any{"Networks": map[string]any{"bridge": map[string]string{"IPAddress": "10.88.0.2"}}}})
	case key == "POST /containers/c1/exec":
		w.WriteHeader(201)
		reply(map[string]string{"Id": "e1"})
	case key == "GET /exec/e1/json":
		d.exec--
		reply(map[string]any{"Running": d.exec > 0, "ExitCode": 3})
	case key == "GET /volumes":
		reply(map[string]any{"Volumes": []map[string]string{{"Name": "v1"}, {"Name": "v2"}}})
	case key == "PUT /sax/volumes/old/import":
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"message":"not implemented by sax yet"}`)
	case key == "PUT /containers/c1/archive":
		d.tar = b
		w.WriteHeader(200)
	case key == "PUT /sax/volumes/v1/import":
		d.tar = b
		reply(map[string]int{"Entries": 1})
	case key == "DELETE /volumes/v2":
		w.WriteHeader(404)
		reply(map[string]string{"message": "no such volume"})
	case key == "POST /containers/c1/start", key == "POST /containers/c1/stop", key == "DELETE /containers/c1",
		key == "POST /exec/e1/start", key == "POST /volumes/create", key == "DELETE /volumes/v1":
		w.WriteHeader(204)
	default:
		w.WriteHeader(500)
		_, _ = io.WriteString(w, "unexpected "+key)
	}
}

func TestDockerEngine(t *testing.T) {
	d, e := serveDocker(t)
	ctx := context.Background()
	info, err := e.Info(ctx)
	if err != nil || info.CPUs != 8 || info.Arch != "aarch64" || info.Memory != 1<<30 || info.OSImage != "sax" {
		t.Fatalf("info %+v %v", info, err)
	}
	if err := e.Pull(ctx, "registry.example.com:5000/app:1.2"); err != nil {
		t.Fatal(err)
	}
	if err := e.Pull(ctx, "bad"); err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Errorf("pull error %v", err)
	}
	if have, err := e.HasImage(ctx, "there:1"); !have || err != nil {
		t.Errorf("has %v %v", have, err)
	}
	if have, err := e.HasImage(ctx, "absent"); have || err != nil {
		t.Errorf("has %v %v", have, err)
	}
	id, err := e.Create(ctx, "k8s_x", ContainerSpec{Image: "app", Env: []string{"A=1"}, NetworkMode: "container:s",
		Ports: []HostPort{{ContainerPort: 80, HostPort: 8080, Protocol: "TCP"}}, Memory: 64 << 20})
	if err != nil || id != "c1" {
		t.Fatalf("create %q %v", id, err)
	}
	body := d.body["POST /containers/create"]
	hc := body["HostConfig"].(map[string]any)
	if hc["NetworkMode"] != "container:s" || hc["PortBindings"].(map[string]any)["80/tcp"] == nil || body["Image"] != "app" {
		t.Errorf("create body %v", body)
	}
	var apiErr *apiError
	if _, err := e.Create(ctx, "taken", ContainerSpec{}); !errors.As(err, &apiErr) || apiErr.Status != 409 || !strings.Contains(err.Error(), "name in use") {
		t.Errorf("conflict %v", err)
	}
	for _, f := range []func() error{
		func() error { return e.Start(ctx, "c1") },
		func() error { return e.Stop(ctx, "c1", 5*time.Second) },
		func() error { return e.Remove(ctx, "c1") },
		func() error { return e.CreateVolume(ctx, "v1", map[string]string{"a": "b"}) },
		func() error { return e.FillVolume(ctx, "v1", []byte("tar")) },
		func() error { return e.RemovePodVolumes(ctx, "u1") },
	} {
		if err := f(); err != nil {
			t.Error(err)
		}
	}
	if string(d.tar) != "tar" {
		t.Errorf("tar %q", d.tar)
	}
	// an engine without the volume import: through a helper container
	if err := e.FillVolume(ctx, "old", []byte("tar2")); err != nil || string(d.tar) != "tar2" {
		t.Errorf("fill through a container: %v %q", err, d.tar)
	}
	if body := d.body["POST /containers/create"]; body["HostConfig"].(map[string]any)["Binds"].([]any)[0] != "old:/volume" {
		t.Errorf("helper %v", body)
	}
	st, err := e.Inspect(ctx, "c1")
	if err != nil || !st.Running || st.IP != "10.88.0.2" || st.Name != "k8s_x" || st.StartedAt.Second() != 5 {
		t.Errorf("inspect %+v %v", st, err)
	}
	if _, err := e.Inspect(ctx, "gone"); !errors.Is(err, ErrNotFound) {
		t.Errorf("inspect gone: %v", err)
	}
	list, err := e.List(ctx)
	if err != nil || len(list) != 1 {
		t.Errorf("list %v %v", list, err)
	}
	d.exec = 2
	if code, err := e.Exec(ctx, "c1", []string{"true"}); code != 3 || err != nil {
		t.Errorf("exec %d %v", code, err)
	}
	if err := e.Start(ctx, "nope"); err == nil || !strings.Contains(err.Error(), "unexpected") {
		t.Errorf("start nope: %v", err)
	}
	joined := strings.Join(d.reqs, "\n")
	for _, want := range []string{"fromImage=registry.example.com%3A5000%2Fapp&tag=1.2", "POST /containers/c1/stop?t=5",
		"DELETE /containers/c1?force=1&v=1", "PUT /sax/volumes/v1/import?replace=1", "name=k8s_x"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no request with %s in\n%s", want, joined)
		}
	}
}

func TestSplitImage(t *testing.T) {
	for in, want := range map[string]string{"nginx": "nginx latest", "nginx:1.27": "nginx 1.27",
		"localhost:5000/app": "localhost:5000/app latest", "app@sha256:abc": "app sha256:abc"} {
		n, tag := splitImage(in)
		if n+" "+tag != want {
			t.Errorf("%s: %s %s", in, n, tag)
		}
	}
}

func TestEngineDown(t *testing.T) {
	e := NewDockerEngine(filepath.Join(os.TempDir(), "sax-no-such.sock"), "")
	if _, err := e.Info(context.Background()); err == nil {
		t.Error("no error from a missing socket")
	}
}
