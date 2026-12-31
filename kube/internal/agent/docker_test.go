package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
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

// frame is a multiplexed stream's frame.
func frame(stream byte, s string) []byte {
	h := []byte{stream, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
	return append(h, s...)
}

// execStart takes the connection over and runs a pretend command: it
// says hi, then echoes stdin (until it is closed) on stderr.
func execStart(w http.ResponseWriter, r *http.Request) {
	var body struct{ Tty bool }
	_ = json.NewDecoder(r.Body).Decode(&body)
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	_, _ = brw.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
	if body.Tty {
		_, _ = brw.WriteString("tty hi\n")
	} else {
		_, _ = brw.Write(frame(1, "hi\n"))
	}
	_ = brw.Flush()
	in, _ := io.ReadAll(brw)
	if body.Tty {
		_, _ = brw.WriteString("got " + string(in))
	} else {
		_, _ = brw.Write(frame(2, "got "+string(in)))
	}
	_ = brw.Flush()
}

func (d *dockerAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/"+apiVersion)
	key := r.Method + " " + path
	if key == "POST /exec/e1/start" && r.Header.Get("Upgrade") == "tcp" {
		execStart(w, r)
		return
	}
	if key == "POST /containers/c1/attach" && r.Header.Get("Upgrade") == "tcp" {
		// the sax engine passes a request body on to the container's
		// stdin: an attach must send none
		if r.ContentLength > 0 || r.Header.Get("Content-Type") != "" {
			http.Error(w, "attach with a body", http.StatusBadRequest)
			return
		}
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = brw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		_ = brw.Flush()
		in, _ := io.ReadAll(brw)
		_, _ = brw.Write(frame(1, "got "+string(in)))
		_ = brw.Flush()
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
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
		if img := r.URL.Query().Get("fromImage"); img == "stalls" || img == "slow" {
			// a layer at the same offset again and again (stalls), or
			// a bit further each time (slow), then done
			for i := range 20 {
				at := 10
				if img == "slow" {
					at += i
				}
				_, _ = fmt.Fprintf(w, `{"status":"Downloading","id":"l1","progressDetail":{"current":%d}}`+"\n", at)
				http.NewResponseController(w).Flush()
				select {
				case <-r.Context().Done():
					return
				case <-time.After(10 * time.Millisecond):
				}
			}
			if img == "stalls" {
				<-r.Context().Done()
				return
			}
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
	case key == "GET /containers/c1/export":
		_, _ = io.WriteString(w, "IMAGE TAR")
	case key == "POST /containers/c1/exec":
		w.WriteHeader(201)
		reply(map[string]string{"Id": "e1"})
	case key == "POST /containers/paused/exec":
		w.WriteHeader(201)
		reply(map[string]string{"Id": "bad"})
	case key == "GET /exec/e1/json":
		d.exec--
		reply(map[string]any{"Running": d.exec > 0, "ExitCode": 3})
	case key == "GET /containers/c1/logs":
		w.Header().Set("Content-Type", multiplexed)
		_, _ = w.Write(frame(1, "out\n"))
		_, _ = w.Write(frame(2, "err\n"))
	case key == "GET /containers/raw/logs":
		w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
		_, _ = io.WriteString(w, "tty line\n")
	case key == "POST /exec/e1/resize":
		w.WriteHeader(201)
	case key == "POST /exec/bad/start":
		w.WriteHeader(409)
		reply(map[string]string{"message": "container is paused"})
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
	case key == "PUT /sax/volumes/full/import":
		w.WriteHeader(409)
		reply(map[string]string{"message": "volume full is not empty"})
	case key == "PUT /sax/volumes/broken/import":
		w.WriteHeader(500)
		reply(map[string]string{"message": "disk on fire"})
	case key == "GET /networks/none":
		w.WriteHeader(404)
		reply(map[string]string{"message": "network none not found"})
	case strings.HasPrefix(key, "GET /networks/"):
		name := strings.TrimPrefix(key, "GET /networks/")
		subnet, containers := "10.244.1.0/24", map[string]any{}
		if name != "same" {
			subnet = "10.244.9.0/24"
		}
		if name == "busy" {
			containers["c1"] = map[string]any{}
		}
		reply(map[string]any{"ID": "n-" + name, "IPAM": map[string]any{"Config": []map[string]string{{"Subnet": subnet}}},
			"Containers": containers, "Options": map[string]string{optBridgeName: "saxk0", optMasquerade: "false", optMTU: "1420"}})
	case key == "DELETE /networks/n-other":
		w.WriteHeader(204)
	case key == "POST /networks/create":
		w.WriteHeader(201)
		reply(map[string]string{"Id": "n1"})
	case key == "DELETE /volumes/v2":
		w.WriteHeader(404)
		reply(map[string]string{"message": "no such volume"})
	case key == "POST /containers/c1/start", key == "POST /containers/c1/stop", key == "DELETE /containers/c1",
		key == "POST /exec/e1/start", key == "POST /containers/c1/update", key == "POST /volumes/create", key == "DELETE /volumes/v1":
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
	// a pull without progress is given up; a slow one that moves isn't
	e.(*dockerEngine).pullStall = 60 * time.Millisecond
	if err := e.Pull(ctx, "stalls:1"); err == nil || !strings.Contains(err.Error(), "no progress for 60ms") {
		t.Errorf("a stalled pull: %v", err)
	}
	if err := e.Pull(ctx, "slow:1"); err != nil {
		t.Errorf("a slow pull: %v", err)
	}
	e.(*dockerEngine).pullStall = 0
	if err := e.Pull(ctx, "bad"); err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Errorf("pull error %v", err)
	}
	if have, err := e.HasImage(ctx, "there:1"); !have || err != nil {
		t.Errorf("has %v %v", have, err)
	}
	if have, err := e.HasImage(ctx, "absent"); have || err != nil {
		t.Errorf("has %v %v", have, err)
	}
	id, err := e.Create(ctx, "k8s_x", ContainerSpec{Image: "app", Env: []string{"A=1"}, NetworkMode: "container:s", Hostname: "h", Domainname: "sub.ns.svc.cluster.local",
		Ports: []HostPort{{ContainerPort: 80, HostPort: 8080, Protocol: "TCP"}}, Resources: Resources{Memory: 64 << 20, MemorySwap: 64 << 20, CPUShares: 2}, Stdin: true, StdinOnce: true})
	if err != nil || id != "c1" {
		t.Fatalf("create %q %v", id, err)
	}
	body := d.body["POST /containers/create"]
	hc := body["HostConfig"].(map[string]any)
	if hc["NetworkMode"] != "container:s" || hc["PortBindings"].(map[string]any)["80/tcp"] == nil || body["Image"] != "app" ||
		body["OpenStdin"] != true || body["StdinOnce"] != true || body["Hostname"] != "h" || body["Domainname"] != "sub.ns.svc.cluster.local" ||
		hc["MemorySwap"] != float64(64<<20) || hc["CpuShares"] != float64(2) {
		t.Errorf("create body %v", body)
	}
	if err := e.Update(ctx, "c1", Resources{NanoCPUs: 25_000_000, CPUShares: 25, Memory: 50 << 20, MemorySwap: 50 << 20}); err != nil {
		t.Fatal(err)
	}
	if upd := d.body["POST /containers/c1/update"]; upd["NanoCpus"] != float64(25_000_000) || upd["CpuShares"] != float64(25) || upd["Memory"] != float64(50<<20) {
		t.Errorf("update body %v", upd)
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
	// an emptyDir opened: its top directory 0777, by an import without
	// replace; one with files (409) or an old engine (404) left alone
	if err := e.OpenVolume(ctx, "v1"); err != nil {
		t.Errorf("open: %v", err)
	}
	if h, err := tar.NewReader(bytes.NewReader(d.tar)).Next(); err != nil || h.Name != "./" || h.Mode != 0o777 || h.Typeflag != tar.TypeDir {
		t.Errorf("open's tar: %+v %v", h, err)
	}
	if !strings.HasSuffix(d.reqs[len(d.reqs)-1], "PUT /sax/volumes/v1/import?") {
		t.Errorf("open's request %q", d.reqs[len(d.reqs)-1])
	}
	for _, name := range []string{"full", "old"} {
		if err := e.OpenVolume(ctx, name); err != nil {
			t.Errorf("open %s: %v", name, err)
		}
	}
	if err := e.OpenVolume(ctx, "broken"); err == nil || !strings.Contains(err.Error(), "disk on fire") {
		t.Errorf("open broken: %v", err)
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

func TestDockerNetworks(t *testing.T) {
	d, e := serveDocker(t)
	ctx := context.Background()
	spec := func(name string) NetworkSpec {
		return NetworkSpec{Name: name, Bridge: "saxk0", Subnet: netip.MustParsePrefix("10.244.1.0/24"),
			Gateway: netip.MustParseAddr("10.244.1.1"), MTU: 1420, Labels: map[string]string{ManagedLabel: "true"}}
	}
	for _, name := range []string{"same", "none", "other"} {
		if err := e.EnsureNetwork(ctx, spec(name)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := e.EnsureNetwork(ctx, spec("busy")); err == nil || !strings.Contains(err.Error(), "1 containers") {
		t.Fatalf("busy: %v", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	creates := 0
	for _, r := range d.reqs {
		if strings.HasPrefix(r, "POST /networks/create") {
			creates++
		}
	}
	if creates != 2 || !slices.Contains(d.reqs, "DELETE /networks/n-other?") {
		t.Fatalf("requests %v", d.reqs)
	}
	body := d.body["POST /networks/create"]
	opts := body["Options"].(map[string]any)
	cfg := body["IPAM"].(map[string]any)["Config"].([]any)[0].(map[string]any)
	if opts[optMasquerade] != "false" || opts[optMTU] != "1420" || opts[optBridgeName] != "saxk0" ||
		cfg["Subnet"] != "10.244.1.0/24" || cfg["Gateway"] != "10.244.1.1" {
		t.Fatalf("create %v", body)
	}
	if n := spec("x"); matches(dockerNetwork{}, n) {
		t.Error("an empty network matched")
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

func TestDockerStreams(t *testing.T) {
	d, e := serveDocker(t)
	ctx := context.Background()
	read := func(id string, o LogOptions) string {
		rc, err := e.Logs(ctx, id, o)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		b, _ := io.ReadAll(rc)
		return string(b)
	}
	if got := read("c1", LogOptions{Follow: true, Timestamps: true, Tail: 5, Since: time.Unix(100, 0)}); got != "out\nerr\n" {
		t.Errorf("logs %q", got)
	}
	if got := read("raw", LogOptions{Tail: -1}); got != "tty line\n" {
		t.Errorf("raw logs %q", got)
	}
	if !strings.Contains(strings.Join(d.reqs, "\n"), "GET /containers/c1/logs?follow=1&since=100&stderr=1&stdout=1&tail=5&timestamps=1") {
		t.Errorf("requests %v", d.reqs)
	}
	if _, err := e.Logs(ctx, "gone", LogOptions{}); err == nil {
		t.Error("logs of a missing container")
	}
	var out, errOut bytes.Buffer
	d.exec = 1
	sizes := make(chan TermSize, 1)
	sizes <- TermSize{Width: 80, Height: 24}
	close(sizes)
	code, err := e.ExecStream(ctx, "c1", ExecRequest{Cmd: []string{"cat"}, Stdin: strings.NewReader("abc"), Stdout: &out, Stderr: &errOut, Resize: sizes})
	if err != nil || code != 3 || out.String() != "hi\n" || errOut.String() != "got abc" {
		t.Errorf("exec %d %v %q %q", code, err, out.String(), errOut.String())
	}
	if body := d.body["POST /containers/c1/exec"]; body["AttachStdin"] != true || body["Tty"] != false {
		t.Errorf("exec create %v", body)
	}
	out.Reset()
	d.exec = 1
	if _, err := e.ExecStream(ctx, "c1", ExecRequest{Cmd: []string{"sh"}, Tty: true, Stdin: strings.NewReader("x"), Stdout: &out}); err != nil || out.String() != "tty hi\ngot x" {
		t.Errorf("tty exec %v %q", err, out.String())
	}
	if _, err := e.ExecStream(ctx, "paused", ExecRequest{Cmd: []string{"sh"}}); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Errorf("exec start refused: %v", err)
	}
	if _, err := e.ExecStream(ctx, "gone", ExecRequest{Cmd: []string{"sh"}}); err == nil {
		t.Error("exec in a missing container")
	}
}

func TestDemux(t *testing.T) {
	var out bytes.Buffer
	data := append(frame(1, "a"), frame(2, "b")...)
	if err := demux(bytes.NewReader(data), &out, nil); err != nil || out.String() != "a" {
		t.Errorf("%q %v", out.String(), err)
	}
	if err := demux(bytes.NewReader(frame(1, "abc")[:9]), &out, nil); err == nil {
		t.Error("a short frame passed")
	}
}

func TestDockerAttach(t *testing.T) {
	_, e := serveDocker(t)
	var out bytes.Buffer
	err := e.Attach(context.Background(), "c1", ExecRequest{Stdin: strings.NewReader("hello"), Stdout: &out, Stderr: io.Discard})
	if err != nil || out.String() != "got hello" {
		t.Fatalf("attach: %q %v", out.String(), err)
	}
}
