//go:build integration

package containerd

import (
	"context"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/containers"
	"github.com/asc/sax/engine/networks"
	"github.com/asc/sax/engine/ports"
	"github.com/asc/sax/engine/volumes"
)

var (
	netsOnce sync.Once
	itNets   *networks.Manager
	itNetErr error
)

// sharedNets is one network layer for the whole run: the default bridge
// is a single host interface, so every test must agree on its subnet.
func sharedNets(t *testing.T) *networks.Manager {
	t.Helper()
	netsOnce.Do(func() {
		root, err := os.MkdirTemp("", "sax-it-nets")
		if err != nil {
			itNetErr = err
			return
		}
		bin := os.Getenv("SAX_CNI_BIN")
		if bin == "" {
			bin = "/opt/cni/bin"
		}
		resolv, _ := os.ReadFile("/run/systemd/resolve/resolv.conf")
		if len(resolv) == 0 {
			resolv, _ = os.ReadFile("/etc/resolv.conf")
		}
		itNets, itNetErr = networks.New(networks.Options{Dir: root + "/networks", NetNSDir: root + "/netns",
			CNIDir: root + "/cni", BinDir: bin, HostResolvConf: resolv, DefaultBridge: "saxit0"})
	})
	if itNetErr != nil {
		t.Fatal(itNetErr)
	}
	return itNets
}

func ctrBackend(t *testing.T) *Backend {
	t.Helper()
	addr := os.Getenv("SAX_CONTAINERD_ADDRESS")
	if addr == "" {
		addr = "/run/containerd/containerd.sock"
	}
	b, err := New(addr, "sax-it-containers")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	if err := b.PullImage(context.Background(), api.PullOptions{Ref: "alpine:3.22"}, func(jsonstream.Message) {}); err != nil {
		t.Fatal(err)
	}
	return b
}

func newCtr(t *testing.T, m *containers.Manager, name string, cmd ...string) string {
	t.Helper()
	resp, err := m.CreateContainer(context.Background(), api.CreateOptions{Name: name, Req: container.CreateRequest{
		Config: &container.Config{Image: "alpine:3.22", Cmd: cmd}, HostConfig: &container.HostConfig{}}})
	if err != nil {
		t.Fatal(err)
	}
	return resp.ID
}

func waitCode(t *testing.T, ch <-chan container.WaitResponse) int64 {
	t.Helper()
	select {
	case r := <-ch:
		return r.StatusCode
	case <-time.After(30 * time.Second):
		t.Fatal("wait timed out")
	}
	return -1
}

// create, start, exit code, logs, stop by SIGKILL, rm.
func TestContainerLifecycle(t *testing.T) {
	ctx := context.Background()
	b := ctrBackend(t)
	store, err := containers.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := containers.NewManager(ctx, containers.Deps{Store: store, Runtime: b.Runtime(), Networks: sharedNets(t), Ports: ports.New(), Volumes: itVols(t)})

	id := newCtr(t, m, "it-exit", "sh", "-c", "echo out; echo err >&2; exit 7")
	ch, _ := m.WaitContainer(ctx, id, container.WaitConditionNextExit)
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if code := waitCode(t, ch); code != 7 {
		t.Fatalf("exit = %d", code)
	}
	ls, err := m.ContainerLogs(ctx, id, api.LogsOptions{Stdout: true, Stderr: true, Tail: -1})
	if err != nil || len(ls.Entries) != 2 {
		t.Fatalf("logs = %+v %v", ls.Entries, err)
	}
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}

	sleeper := newCtr(t, m, "it-sleep", "sleep", "300")
	if err := m.StartContainer(ctx, sleeper); err != nil {
		t.Fatal(err)
	}
	insp, _ := m.InspectContainer(ctx, sleeper)
	if !insp.State.Running || insp.State.Pid == 0 {
		t.Fatalf("not running: %+v", insp.State)
	}
	one := 1
	if err := m.StopContainer(ctx, sleeper, api.StopOptions{Timeout: &one}); err != nil {
		t.Fatal(err)
	}
	if insp, _ := m.InspectContainer(ctx, sleeper); insp.State.ExitCode != 137 {
		t.Fatalf("pid 1 sleep ignores TERM, so stop must kill: %+v", insp.State)
	}
	if err := m.RemoveContainer(ctx, sleeper, api.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}

	if _, err := m.CreateContainer(ctx, api.CreateOptions{Req: container.CreateRequest{
		Config: &container.Config{Image: "alpine:3.22", Cmd: []string{"no-such-binary"}}, HostConfig: &container.HostConfig{}}}); err != nil {
		t.Fatal(err)
	}
	list, _ := m.ListContainers(ctx, api.ContainerListOptions{All: true})
	if err := m.StartContainer(ctx, list[0].ID); err == nil || !strings.Contains(err.Error(), "executable file not found") {
		t.Fatalf("missing binary start = %v", err)
	}
	if _, err := m.PruneContainers(ctx, nil); err != nil {
		t.Fatal(err)
	}
}

// A second manager on the same store (an engine restart) adopts the task.
func TestReattachAfterRestart(t *testing.T) {
	ctx := context.Background()
	b := ctrBackend(t)
	dir := t.TempDir()
	store, _ := containers.OpenStore(dir)
	first := containers.NewManager(ctx, containers.Deps{Store: store, Runtime: b.Runtime(), Networks: sharedNets(t), Ports: ports.New(), Volumes: itVols(t)})
	id := newCtr(t, first, "it-survivor", "sh", "-c", "trap 'exit 5' TERM; while true; do sleep 0.1; done")
	if err := first.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	store2, _ := containers.OpenStore(dir)
	second := containers.NewManager(ctx, containers.Deps{Store: store2, Runtime: b.Runtime(), Networks: sharedNets(t), Ports: ports.New(), Volumes: itVols(t)})
	insp, err := second.InspectContainer(ctx, id)
	if err != nil || !insp.State.Running {
		t.Fatalf("after restart = %+v %v", insp.State, err)
	}
	ch, _ := second.WaitContainer(ctx, id, container.WaitConditionNextExit)
	if err := second.StopContainer(ctx, id, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if code := waitCode(t, ch); code != 5 {
		t.Fatalf("exit after reattach = %d", code)
	}
	// the first manager still watches the task too: let it finish its own
	// exit bookkeeping (state, log) before the directory goes
	for i := 0; i < 100; i++ {
		if fi, err := first.InspectContainer(ctx, id); err != nil || !fi.State.Running {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := second.RemoveContainer(ctx, id, api.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
}

type itBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *itBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *itBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// docker run -i (attach before start, piped stdin), exec and logs -f on
// real containerd.
func TestAttachExecFollow(t *testing.T) {
	ctx := context.Background()
	b := ctrBackend(t)
	store, _ := containers.OpenStore(t.TempDir())
	m := containers.NewManager(ctx, containers.Deps{Store: store, Runtime: b.Runtime(), Networks: sharedNets(t), Ports: ports.New(), Volumes: itVols(t)})

	resp, err := m.CreateContainer(ctx, api.CreateOptions{Req: container.CreateRequest{
		Config:     &container.Config{Image: "alpine:3.22", Cmd: []string{"wc", "-l"}, OpenStdin: true, StdinOnce: true, AttachStdin: true},
		HostConfig: &container.HostConfig{}}})
	if err != nil {
		t.Fatal(err)
	}
	out := &itBuf{}
	open := func(bool) (api.Streams, error) {
		return api.Streams{Stdin: strings.NewReader("a\nb\nc\n"), Stdout: out, Stderr: out}, nil
	}
	done := make(chan error, 1)
	go func() {
		done <- m.AttachContainer(ctx, resp.ID, api.AttachOptions{Stdin: true, Stdout: true, Stderr: true, Stream: true}, open)
	}()
	time.Sleep(100 * time.Millisecond)
	if err := m.StartContainer(ctx, resp.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("attach did not end")
	}
	if strings.TrimSpace(out.String()) != "3" {
		t.Fatalf("wc -l over attach = %q", out.String())
	}

	id := newCtr(t, m, "it-exec", "sh", "-c", "for i in 1 2 3 4 5; do echo f$i; sleep 0.3; done; sleep 300")
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	ls, err := m.ContainerLogs(ctx, id, api.LogsOptions{Stdout: true, Tail: -1, Follow: true})
	if err != nil || ls.Follow == nil {
		t.Fatalf("follow = %+v %v", ls, err)
	}
	seen := len(ls.Entries)
	for seen < 5 {
		select {
		case <-ls.Follow:
			seen++
		case <-time.After(10 * time.Second):
			t.Fatalf("followed only %d lines", seen)
		}
	}
	ls.Stop()

	ex, err := m.CreateExec(ctx, id, container.ExecCreateRequest{Cmd: []string{"sh", "-c", "id -un; exit 6"}, User: "nobody", AttachStdout: true})
	if err != nil {
		t.Fatal(err)
	}
	eout := &itBuf{}
	if err := m.StartExec(ctx, ex.ID, api.ExecStartOptions{}, func(bool) (api.Streams, error) {
		return api.Streams{Stdin: strings.NewReader(""), Stdout: eout, Stderr: eout}, nil
	}); err != nil {
		t.Fatal(err)
	}
	insp, _ := m.InspectExec(ctx, ex.ID)
	if strings.TrimSpace(eout.String()) != "nobody" || insp.ExitCode == nil || *insp.ExitCode != 6 {
		t.Fatalf("exec = %q %+v", eout.String(), insp)
	}
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	_ = m.RemoveContainer(ctx, resp.ID, api.RemoveOptions{})
}

// runIn runs cmd in a fresh container with the given network settings and
// returns its exit code and output.
func runIn(t *testing.T, m *containers.Manager, hc container.HostConfig, eps map[string]*network.EndpointSettings, cmd ...string) (int64, string) {
	t.Helper()
	ctx := context.Background()
	resp, err := m.CreateContainer(ctx, api.CreateOptions{Req: container.CreateRequest{
		Config: &container.Config{Image: "alpine:3.22", Cmd: cmd}, HostConfig: &hc,
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: eps}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.RemoveContainer(ctx, resp.ID, api.RemoveOptions{Force: true}) }()
	ch, _ := m.WaitContainer(ctx, resp.ID, container.WaitConditionNextExit)
	if err := m.StartContainer(ctx, resp.ID); err != nil {
		t.Fatal(err)
	}
	code := waitCode(t, ch)
	ls, _ := m.ContainerLogs(ctx, resp.ID, api.LogsOptions{Stdout: true, Stderr: true, Tail: -1})
	var out strings.Builder
	for _, e := range ls.Entries {
		out.Write(e.Line)
	}
	return code, out.String()
}

// user-defined network with DNS, the default bridge without, none,
// container: mode and egress through NAT, on real CNI.
func TestNetworking(t *testing.T) {
	ctx := context.Background()
	b := ctrBackend(t)
	store, _ := containers.OpenStore(t.TempDir())
	m := containers.NewManager(ctx, containers.Deps{Store: store, Runtime: b.Runtime(), Networks: sharedNets(t), Ports: ports.New(), Volumes: itVols(t)})
	if _, err := m.NetworkCreate(ctx, network.CreateRequest{Name: "it-app", IPAM: &network.IPAM{Config: []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.123.0.0/24")}}}}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.NetworkRemove(ctx, "it-app") }()
	web, err := m.CreateContainer(ctx, api.CreateOptions{Name: "it-web", Req: container.CreateRequest{
		Config:     &container.Config{Image: "alpine:3.22", Cmd: []string{"sleep", "300"}, Hostname: "webhost"},
		HostConfig: &container.HostConfig{NetworkMode: "it-app"},
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{"it-app": {
			Aliases: []string{"www"}, IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: netip.MustParseAddr("10.123.0.10")}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.RemoveContainer(ctx, web.ID, api.RemoveOptions{Force: true}) }()
	if err := m.StartContainer(ctx, web.ID); err != nil {
		t.Fatal(err)
	}
	app := container.HostConfig{NetworkMode: "it-app"}
	if code, out := runIn(t, m, app, nil, "sh", "-c", "nslookup it-web && ping -c1 -W3 www"); code != 0 || !strings.Contains(out, "10.123.0.10") {
		t.Fatalf("name resolution on it-app: %d %s", code, out)
	}
	if code, out := runIn(t, m, container.HostConfig{}, nil, "nslookup", "it-web"); code == 0 {
		t.Fatalf("the default bridge must not resolve container names: %s", out)
	}
	if code, out := runIn(t, m, container.HostConfig{}, nil, "sh", "-c", "ip -4 addr show eth0 && cat /etc/resolv.conf"); code != 0 || !strings.Contains(out, "inet ") {
		t.Fatalf("default bridge: %d %s", code, out)
	}
	if code, out := runIn(t, m, container.HostConfig{NetworkMode: "none"}, nil, "ls", "/sys/class/net"); code != 0 || strings.TrimSpace(out) != "lo" {
		t.Fatalf("none: %d %q", code, out)
	}
	if code, out := runIn(t, m, container.HostConfig{NetworkMode: "container:it-web"}, nil, "sh", "-c", "cat /etc/hostname; ip -4 addr show eth0"); code != 0 ||
		!strings.Contains(out, "webhost") || !strings.Contains(out, "10.123.0.10") {
		t.Fatalf("container mode: %d %s", code, out)
	}
	if code, out := runIn(t, m, app, nil, "wget", "-q", "-T", "10", "-O", "/dev/null", "http://example.com"); code != 0 {
		t.Fatalf("egress through NAT: %d %s", code, out)
	}
	if err := m.NetworkRemove(ctx, "it-app"); err == nil {
		t.Fatal("removing a network with a running member must fail")
	}
}

// -p reaches the container through the proxy; stop releases the port.
func TestPublishedPorts(t *testing.T) {
	ctx := context.Background()
	b := ctrBackend(t)
	store, _ := containers.OpenStore(t.TempDir())
	m := containers.NewManager(ctx, containers.Deps{Store: store, Runtime: b.Runtime(), Networks: sharedNets(t), Ports: ports.New(), Volumes: itVols(t)})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hostPort := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	resp, err := m.CreateContainer(ctx, api.CreateOptions{Name: "it-ports", Req: container.CreateRequest{
		Config: &container.Config{Image: "alpine:3.22", Hostname: "porthost",
			Cmd: []string{"sh", "-c", "while true; do hostname | nc -l -p 80; done"}},
		HostConfig: &container.HostConfig{PortBindings: network.PortMap{
			network.MustParsePort("80/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: hostPort}}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.RemoveContainer(ctx, resp.ID, api.RemoveOptions{Force: true}) }()
	if err := m.StartContainer(ctx, resp.ID); err != nil {
		t.Fatal(err)
	}
	var got string
	for i := 0; i < 50 && got != "porthost\n"; i++ { // nc needs a moment to listen
		time.Sleep(100 * time.Millisecond)
		if c, err := net.DialTimeout("tcp", "127.0.0.1:"+hostPort, time.Second); err == nil {
			_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
			b, _ := io.ReadAll(c)
			c.Close()
			got = string(b)
		}
	}
	if got != "porthost\n" {
		t.Fatalf("via 127.0.0.1:%s = %q", hostPort, got)
	}
	stopAfter := 1
	if err := m.StopContainer(ctx, resp.ID, api.StopOptions{Timeout: &stopAfter}); err != nil {
		t.Fatal(err)
	}
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+hostPort, time.Second); err == nil {
		c.Close()
		t.Fatal("port still published after stop")
	}
}

func itVols(t *testing.T) *volumes.Store {
	t.Helper()
	v, err := volumes.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Volumes get the image's content on first use; binds and tmpfs mount.
func TestVolumeMounts(t *testing.T) {
	ctx := context.Background()
	b := ctrBackend(t)
	store, _ := containers.OpenStore(t.TempDir())
	vols := itVols(t)
	m := containers.NewManager(ctx, containers.Deps{Store: store, Runtime: b.Runtime(), Networks: sharedNets(t), Ports: ports.New(), Volumes: vols})
	host := t.TempDir()
	if err := os.WriteFile(host+"/h", []byte("host"), 0o644); err != nil {
		t.Fatal(err)
	}
	hc := container.HostConfig{Binds: []string{"it-etc:/etc", host + ":/b:ro"}, Tmpfs: map[string]string{"/scratch": "size=1m"}}
	code, out := runIn(t, m, hc, nil, "sh", "-c", "cat /b/h && mount | grep ' /scratch ' && ! touch /b/x 2>/dev/null")
	if code != 0 || !strings.Contains(out, "host") || !strings.Contains(out, "tmpfs") {
		t.Fatalf("mounts: %d %s", code, out)
	}
	// a regular file: alpine's os-release is a relative symlink, copied as is
	if fi, err := os.Lstat(vols.Path("it-etc") + "/passwd"); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("copy-up: %v", err)
	}
	if fi, err := os.Lstat(vols.Path("it-etc") + "/os-release"); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("copy-up kept symlinks: %v", err)
	}
	// a second use of the (no longer empty) volume sees the same files
	if code, out := runIn(t, m, container.HostConfig{Binds: []string{"it-etc:/x"}}, nil, "test", "-f", "/x/os-release"); code != 0 {
		t.Fatalf("reuse: %d %s", code, out)
	}
	if err := m.VolumeRemove(ctx, "it-etc", false); err != nil {
		t.Fatal(err)
	}
}
