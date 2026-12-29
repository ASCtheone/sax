//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"
)

var testNow = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

// fakeDocker is the engine for the docker-style commands; methods it
// does not override panic through the nil embedded interface.
type fakeDocker struct {
	cmDockerEngine
	containers map[string]container.Summary
	tty        bool
	logs       string
	logOpts    client.ContainerLogsOptions
	execCode   int
	execOpts   client.ExecCreateOptions
	images     []image.Summary
	removed    []string
	calls      []string
	pulls      []string
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{containers: map[string]container.Summary{
		"web": {ID: "aaaaaaaaaaaaaaaa", Names: []string{"/web"}, Image: "nginx", Command: "nginx -g 'daemon off;'",
			Created: testNow.Add(-5 * time.Minute).Unix(), Status: "Up 5 minutes", State: "running",
			Ports: []container.PortSummary{{IP: netip.MustParseAddr("127.0.0.1"), PrivatePort: 80, PublicPort: 8080, Type: "tcp"},
				{PrivatePort: 443, Type: "tcp"}}},
		"old": {ID: "bbbbbbbbbbbbbbbb", Names: []string{"/old"}, Image: "alpine", Command: "sh",
			Created: testNow.Add(-3 * time.Hour).Unix(), Status: "Exited (0) 2 hours ago", State: "exited"},
	}}
}

func (f *fakeDocker) known(id string) error {
	if _, ok := f.containers[id]; !ok {
		return cerrdefs.ErrNotFound.WithMessage("no such container: " + id)
	}
	return nil
}

func (f *fakeDocker) ContainerList(_ context.Context, o client.ContainerListOptions) (client.ContainerListResult, error) {
	var out []container.Summary
	for _, c := range f.containers {
		if o.All || c.State == "running" {
			out = append(out, c)
		}
	}
	return client.ContainerListResult{Items: out}, nil
}

func (f *fakeDocker) ContainerInspect(_ context.Context, id string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	if err := f.known(id); err != nil {
		return client.ContainerInspectResult{}, err
	}
	return client.ContainerInspectResult{Raw: json.RawMessage(`{"Name":"/` + id + `"}`),
		Container: container.InspectResponse{Config: &container.Config{Tty: f.tty}}}, nil
}

func (f *fakeDocker) act(what, id string) error {
	f.calls = append(f.calls, what+" "+id)
	return f.known(id)
}

func (f *fakeDocker) ContainerStart(_ context.Context, id string, _ client.ContainerStartOptions) (client.ContainerStartResult, error) {
	return client.ContainerStartResult{}, f.act("start", id)
}

func (f *fakeDocker) ContainerStop(_ context.Context, id string, o client.ContainerStopOptions) (client.ContainerStopResult, error) {
	what := "stop"
	if o.Timeout != nil {
		what += "/" + string(rune('0'+*o.Timeout))
	}
	return client.ContainerStopResult{}, f.act(what, id)
}

func (f *fakeDocker) ContainerRestart(_ context.Context, id string, _ client.ContainerRestartOptions) (client.ContainerRestartResult, error) {
	return client.ContainerRestartResult{}, f.act("restart", id)
}

func (f *fakeDocker) ContainerKill(_ context.Context, id string, o client.ContainerKillOptions) (client.ContainerKillResult, error) {
	return client.ContainerKillResult{}, f.act("kill/"+o.Signal, id)
}

func (f *fakeDocker) ContainerRemove(_ context.Context, id string, o client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	what := "rm"
	if o.Force {
		what += "/f"
	}
	if o.RemoveVolumes {
		what += "/v"
	}
	return client.ContainerRemoveResult{}, f.act(what, id)
}

func frame(s string) string {
	hdr := []byte{byte(stdcopy.Stdout), 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(s)))
	return string(hdr) + s
}

func (f *fakeDocker) ContainerLogs(_ context.Context, id string, o client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
	f.logOpts = o
	if f.tty {
		return io.NopCloser(strings.NewReader(f.logs)), nil
	}
	return io.NopCloser(strings.NewReader(frame(f.logs))), nil
}

func (f *fakeDocker) ExecCreate(_ context.Context, id string, o client.ExecCreateOptions) (client.ExecCreateResult, error) {
	f.execOpts = o
	return client.ExecCreateResult{ID: "exec1"}, f.known(id)
}

func (f *fakeDocker) ExecStart(context.Context, string, client.ExecStartOptions) (client.ExecStartResult, error) {
	f.calls = append(f.calls, "exec-start")
	return client.ExecStartResult{}, nil
}

func (f *fakeDocker) ExecAttach(context.Context, string, client.ExecAttachOptions) (client.ExecAttachResult, error) {
	conn, peer := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, peer) }()
	out := frame("ran\n")
	if f.execOpts.TTY {
		out = "ran\n"
	}
	return client.ExecAttachResult{HijackedResponse: client.HijackedResponse{Conn: conn, Reader: bufio.NewReader(strings.NewReader(out))}}, nil
}

func (f *fakeDocker) ExecInspect(context.Context, string, client.ExecInspectOptions) (client.ExecInspectResult, error) {
	return client.ExecInspectResult{ExitCode: f.execCode}, nil
}

func (f *fakeDocker) ImageList(context.Context, client.ImageListOptions) (client.ImageListResult, error) {
	return client.ImageListResult{Items: f.images}, nil
}

func (f *fakeDocker) ImageRemove(_ context.Context, ref string, _ client.ImageRemoveOptions) (client.ImageRemoveResult, error) {
	if ref == "missing" {
		return client.ImageRemoveResult{}, cerrdefs.ErrNotFound
	}
	f.removed = append(f.removed, ref)
	return client.ImageRemoveResult{Items: []image.DeleteResponse{{Untagged: ref}, {Deleted: "sha256:abc"}}}, nil
}

func (f *fakeDocker) ImageInspect(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
	if ref != "nginx" {
		return client.ImageInspectResult{}, cerrdefs.ErrNotFound
	}
	return client.ImageInspectResult{InspectResponse: image.InspectResponse{ID: "sha256:nginx"}}, nil
}

func (f *fakeDocker) ImagePull(_ context.Context, ref string, _ client.ImagePullOptions) (client.ImagePullResponse, error) {
	f.pulls = append(f.pulls, ref)
	return runPull{io.NopCloser(strings.NewReader(""))}, nil
}

func useFakeDocker(t *testing.T, f *fakeDocker) {
	t.Helper()
	old := dockerEngine
	t.Cleanup(func() { dockerEngine = old })
	dockerEngine = func(string) (cmDockerEngine, error) { return f, nil }
	t.Setenv("DOCKER_CONFIG", t.TempDir())
}

func testDockerIO(tty bool) (dockerIO, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return dockerIO{stdin: strings.NewReader(""), out: &out, errOut: &errOut, stdinTTY: tty,
		size:    func() (uint, uint, bool) { return 80, 24, true },
		makeRaw: func() (func(), error) { return func() {}, nil },
		now:     func() time.Time { return testNow }}, &out, &errOut
}

func run(t *testing.T, f *fakeDocker, cmd string, args ...string) (int, string, string) {
	t.Helper()
	useFakeDocker(t, f)
	dio, out, errOut := testDockerIO(false)
	code := doCMDocker(cmd, args, dio)
	return code, out.String(), errOut.String()
}

func TestCMPs(t *testing.T) {
	code, out, _ := run(t, newFakeDocker(), "ps")
	if code != 0 || !strings.Contains(out, "CONTAINER ID") || !strings.Contains(out, "aaaaaaaaaaaa") ||
		strings.Contains(out, "old") || !strings.Contains(out, "127.0.0.1:8080->80/tcp, 443/tcp") ||
		!strings.Contains(out, "5 minutes ago") || !strings.Contains(out, `"nginx -g 'daemon of…"`) {
		t.Fatalf("ps: %d\n%s", code, out)
	}
	_, out, _ = run(t, newFakeDocker(), "ps", "-a", "-q")
	if out != "aaaaaaaaaaaa\nbbbbbbbbbbbb\n" {
		t.Fatalf("ps -aq: %q", out)
	}
	if code, _, errOut := run(t, newFakeDocker(), "ps", "--nope"); code != 2 || !strings.Contains(errOut, "usage") {
		t.Fatalf("bad flag: %d %q", code, errOut)
	}
}

func TestCMLifecycle(t *testing.T) {
	f := newFakeDocker()
	cases := []struct {
		cmd  string
		args []string
		call string
	}{
		{"stop", []string{"-t", "3", "web"}, "stop/3 web"},
		{"stop", []string{"web"}, "stop web"},
		{"start", []string{"old"}, "start old"},
		{"restart", []string{"web"}, "restart web"},
		{"kill", []string{"-s", "HUP", "web"}, "kill/HUP web"},
		{"rm", []string{"-f", "-v", "old"}, "rm/f/v old"},
	}
	for _, c := range cases {
		f.calls = nil
		code, out, _ := run(t, f, c.cmd, c.args...)
		name := c.args[len(c.args)-1]
		if code != 0 || out != name+"\n" || !slices.Equal(f.calls, []string{c.call}) {
			t.Errorf("%s %v: %d %q %v", c.cmd, c.args, code, out, f.calls)
		}
	}
	code, out, errOut := run(t, f, "stop", "web", "ghost")
	if code != 1 || out != "web\n" || !strings.Contains(errOut, "ghost: no such container") {
		t.Fatalf("partial failure: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := run(t, f, "rm"); code != 2 || !strings.Contains(errOut, "rm needs a container") {
		t.Fatalf("no args: %d %q", code, errOut)
	}
}

func TestCMLogs(t *testing.T) {
	f := newFakeDocker()
	f.logs = "line 1\nline 2\n"
	code, out, _ := run(t, f, "logs", "-n", "5", "-t", "--since", "1h", "web")
	if code != 0 || out != "line 1\nline 2\n" || f.logOpts.Tail != "5" || !f.logOpts.Timestamps || f.logOpts.Since != "1h" || f.logOpts.Follow {
		t.Fatalf("logs: %d %q %+v", code, out, f.logOpts)
	}
	f.tty = true
	if code, out, _ := run(t, f, "logs", "-f", "web"); code != 0 || out != "line 1\nline 2\n" || !f.logOpts.Follow || f.logOpts.Tail != "all" {
		t.Fatalf("tty -f: %d %q %+v", code, out, f.logOpts)
	}
	if code, _, _ := run(t, f, "logs", "a", "b"); code != 2 {
		t.Fatalf("two containers: %d", code)
	}
	if code, _, errOut := run(t, f, "logs", "ghost"); code != 1 || !strings.Contains(errOut, "no such container") {
		t.Fatalf("missing: %d %q", code, errOut)
	}
}

func TestCMExec(t *testing.T) {
	f := newFakeDocker()
	f.execCode = 4
	t.Setenv("FROM_SHELL", "s")
	code, out, _ := run(t, f, "exec", "-e", "A=1", "-e", "FROM_SHELL", "-u", "root", "-w", "/tmp", "web", "ls", "-l")
	if code != 4 || out != "ran\n" || !slices.Equal(f.execOpts.Cmd, []string{"ls", "-l"}) || f.execOpts.User != "root" ||
		f.execOpts.WorkingDir != "/tmp" || !slices.Equal(f.execOpts.Env, []string{"A=1", "FROM_SHELL=s"}) || f.execOpts.TTY {
		t.Fatalf("exec: %d %q %+v", code, out, f.execOpts)
	}
	useFakeDocker(t, f)
	dio, out2, _ := testDockerIO(true)
	f.execCode = 0
	raw := false
	dio.makeRaw = func() (func(), error) { raw = true; return func() {}, nil }
	if code := doCMDocker("exec", []string{"-it", "web", "sh"}, dio); code != 0 || out2.String() != "ran\n" || !raw ||
		f.execOpts.ConsoleSize.Width != 80 || !f.execOpts.AttachStdin {
		t.Fatalf("exec -it: %d %q raw=%v %+v", code, out2.String(), raw, f.execOpts)
	}
	f.calls = nil
	if code, _, _ := run(t, f, "exec", "-d", "web", "sleep", "9"); code != 0 || !slices.Equal(f.calls, []string{"exec-start"}) {
		t.Fatalf("exec -d: %d %v", code, f.calls)
	}
	if code, _, errOut := run(t, f, "exec", "-it", "web", "sh"); code != 1 || !strings.Contains(errOut, "not a TTY") {
		t.Fatalf("no tty: %d %q", code, errOut)
	}
	if code, _, _ := run(t, f, "exec", "web"); code != 2 {
		t.Fatalf("no command: %d", code)
	}
	useFakeDocker(t, f)
	dio, _, errOut := testDockerIO(true)
	dio.makeRaw = func() (func(), error) { return nil, errors.New("no raw") }
	if code := doCMDocker("exec", []string{"-it", "web", "sh"}, dio); code != 1 || !strings.Contains(errOut.String(), "no raw") {
		t.Fatalf("raw error: %d %q", code, errOut.String())
	}
}

func TestCMInspect(t *testing.T) {
	code, out, _ := run(t, newFakeDocker(), "inspect", "web", "nginx")
	var got []map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || len(got) != 2 || got[0]["Name"] != "/web" || got[1]["Id"] != "sha256:nginx" {
		t.Fatalf("inspect: %d %s", code, out)
	}
	if code, _, errOut := run(t, newFakeDocker(), "inspect", "ghost"); code != 1 || !strings.Contains(errOut, "no such container or image: ghost") {
		t.Fatalf("missing: %d %q", code, errOut)
	}
}

func TestCMImages(t *testing.T) {
	f := newFakeDocker()
	f.images = []image.Summary{
		{ID: "sha256:1111111111111111", RepoTags: []string{"nginx:alpine", "localhost:5000/team/app:1"}, Created: testNow.Add(-50 * time.Hour).Unix(), Size: 9_220_000},
		{ID: "sha256:2222222222222222", Created: testNow.Add(-30 * 24 * time.Hour).Unix(), Size: 512},
	}
	code, out, _ := run(t, f, "images")
	for _, want := range []string{"REPOSITORY", "nginx", "alpine", "localhost:5000/team/app", "111111111111", "2 days ago", "9.22MB", "<none>", "4 weeks ago", "512B"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("images lacks %q:\n%s", want, out)
		}
	}
	if _, out, _ := run(t, f, "images", "-q"); out != "111111111111\n222222222222\n" {
		t.Fatalf("images -q: %q", out)
	}
}

func TestCMPullRmi(t *testing.T) {
	f := newFakeDocker()
	code, out, errOut := run(t, f, "pull", "nginx", "alpine")
	if code != 0 || out != "nginx\nalpine\n" || !strings.Contains(errOut, "Pulling alpine...") || len(f.pulls) != 2 {
		t.Fatalf("pull: %d %q %q %v", code, out, errOut, f.pulls)
	}
	code, out, errOut = run(t, f, "rmi", "-f", "nginx", "missing")
	if code != 1 || !strings.Contains(out, "Untagged: nginx") || !strings.Contains(out, "Deleted: sha256:abc") || !strings.Contains(errOut, "missing:") {
		t.Fatalf("rmi: %d %q %q", code, out, errOut)
	}
}

func TestCMDockerHelpAndEngine(t *testing.T) {
	dio, out, _ := testDockerIO(false)
	if code := doCMDocker("ps", []string{"--help"}, dio); code != 0 || !strings.Contains(out.String(), "sax cm logs") {
		t.Fatalf("help: %d", code)
	}
	old := dockerEngine
	t.Cleanup(func() { dockerEngine = old })
	var gotMachine string
	dockerEngine = func(m string) (cmDockerEngine, error) { gotMachine = m; return nil, errors.New("machine down") }
	dio, _, errOut := testDockerIO(false)
	if code := doCMDocker("ps", []string{"--machine", "build"}, dio); code != 1 || gotMachine != "build" || !strings.Contains(errOut.String(), "machine down") {
		t.Fatalf("engine: %d %q %q", code, gotMachine, errOut.String())
	}
	if machineArg([]string{"--machine=x"}) != "x" || machineArg([]string{"--", "--machine", "y"}) != "default" {
		t.Fatal("machineArg")
	}
}

func TestFormatHelpers(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "Less than a second ago", 30 * time.Second: "30 seconds ago", time.Minute: "a minute ago",
		time.Hour: "an hour ago", 3 * time.Hour: "3 hours ago", 72 * time.Hour: "3 days ago", 21 * 24 * time.Hour: "3 weeks ago"} {
		if got := ago(testNow, testNow.Add(-d).Unix()); got != want {
			t.Errorf("ago(%v) = %q, want %q", d, got, want)
		}
	}
	for n, want := range map[int64]string{0: "0B", 999: "999B", 1500: "1.5kB", 9_220_000: "9.22MB", 2_000_000_000: "2GB"} {
		if got := humanSize(n); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", n, got, want)
		}
	}
	for ref, want := range map[string][2]string{"nginx": {"nginx", "<none>"}, "a/b:1": {"a/b", "1"}, "host:5000/a": {"host:5000/a", "<none>"}} {
		if r, tg := splitTag(ref); r != want[0] || tg != want[1] {
			t.Errorf("splitTag(%q) = %q %q", ref, r, tg)
		}
	}
	if p := portsOf([]container.PortSummary{{IP: netip.MustParseAddr("::"), PrivatePort: 80, PublicPort: 80, Type: "tcp"}, {PrivatePort: 53, Type: "udp"}, {PrivatePort: 22, PublicPort: 2222, Type: "tcp"}}); p != "0.0.0.0:2222->22/tcp, 53/udp, [::]:80->80/tcp" {
		t.Errorf("portsOf = %q", p)
	}
	if shortID("abc") != "abc" || truncate("short", 20) != "short" {
		t.Error("shortID/truncate")
	}
}
