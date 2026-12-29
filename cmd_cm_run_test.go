//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"iter"
	"net"
	"slices"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/client"
)

// fakeRunEngine is just enough engine for sax cm run.
type fakeRunEngine struct {
	haveImage bool
	pulls     []client.ImagePullOptions
	created   client.ContainerCreateOptions
	createErr error
	startErr  error
	output    string // what the container prints
	exitCode  int64
	calls     []string
	stopErr   error
	rmErr     error
}

type runPull struct{ io.ReadCloser }

func (runPull) JSONMessages(context.Context) iter.Seq2[jsonstream.Message, error] {
	return func(func(jsonstream.Message, error) bool) {}
}
func (runPull) Wait(context.Context) error { return nil }

func (f *fakeRunEngine) ImageInspect(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
	if !f.haveImage {
		return client.ImageInspectResult{}, cerrdefs.ErrNotFound
	}
	return client.ImageInspectResult{}, nil
}

func (f *fakeRunEngine) ImagePull(_ context.Context, _ string, o client.ImagePullOptions) (client.ImagePullResponse, error) {
	f.pulls = append(f.pulls, o)
	return runPull{io.NopCloser(strings.NewReader(""))}, nil
}

func (f *fakeRunEngine) ContainerCreate(_ context.Context, o client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	f.created = o
	return client.ContainerCreateResult{ID: "c0ffee", Warnings: []string{"careful"}}, f.createErr
}

func (f *fakeRunEngine) ContainerStart(context.Context, string, client.ContainerStartOptions) (client.ContainerStartResult, error) {
	f.calls = append(f.calls, "start")
	return client.ContainerStartResult{}, f.startErr
}

func (f *fakeRunEngine) ContainerAttach(context.Context, string, client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
	f.calls = append(f.calls, "attach")
	payload := f.output
	if !f.created.Config.Tty {
		hdr := []byte{byte(stdcopy.Stdout), 0, 0, 0, 0, 0, 0, 0} // a stdout frame
		binary.BigEndian.PutUint32(hdr[4:], uint32(len(f.output)))
		payload = string(hdr) + f.output
	}
	conn, peer := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, peer) }()
	return client.ContainerAttachResult{HijackedResponse: client.HijackedResponse{Conn: conn,
		Reader: bufio.NewReader(strings.NewReader(payload))}}, nil
}

func (f *fakeRunEngine) ContainerWait(context.Context, string, client.ContainerWaitOptions) client.ContainerWaitResult {
	res := make(chan container.WaitResponse, 1)
	res <- container.WaitResponse{StatusCode: f.exitCode}
	return client.ContainerWaitResult{Result: res, Error: make(chan error)}
}

func (f *fakeRunEngine) ContainerStop(context.Context, string, client.ContainerStopOptions) (client.ContainerStopResult, error) {
	f.calls = append(f.calls, "stop")
	return client.ContainerStopResult{}, f.stopErr
}

func (f *fakeRunEngine) ContainerRemove(context.Context, string, client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	f.calls = append(f.calls, "rm")
	return client.ContainerRemoveResult{}, f.rmErr
}

func useFakeRun(t *testing.T, f *fakeRunEngine) {
	t.Helper()
	old := runEngine
	t.Cleanup(func() { runEngine = old })
	runEngine = func(string) (cmRunEngine, error) { return f, nil }
	t.Setenv("DOCKER_CONFIG", t.TempDir()) // never the user's logins
}

func testRunIO(tty bool) (runIO, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return runIO{stdin: strings.NewReader(""), out: &out, errOut: &errOut, stdinTTY: tty,
		size:         func() (uint, uint, bool) { return 100, 30, true },
		beforeAttach: func() (func(), error) { return func() {}, nil }}, &out, &errOut
}

func TestExpandShortFlags(t *testing.T) {
	got := expandShortFlags([]string{"-it", "-p", "80", "--name=x", "-e", "-dit", "alpine", "sh", "-it"})
	want := []string{"-i", "-t", "-p", "80", "--name=x", "-e", "-dit", "alpine", "sh", "-it"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
	if got := expandShortFlags([]string{"-dit", "--", "-it"}); !slices.Equal(got, []string{"-d", "-i", "-t", "--", "-it"}) {
		t.Fatalf("got %v", got)
	}
}

func TestParseCMRun(t *testing.T) {
	t.Setenv("FROM_HOST", "h")
	a, err := parseCMRun([]string{"-d", "--rm", "--name", "web", "-p", "8080:80", "-e", "A=1", "-e", "FROM_HOST", "-e", "UNSET_X",
		"-v", "/a:/b", "-l", "k=v", "--network", "n", "-u", "1", "-w", "/w", "--entrypoint", "", "--restart", "no",
		"--pull", "always", "--machine", "m", "--runtime", "saxvm", "--isolation", "vm", "nginx", "nginx", "-g", "daemon off;"})
	if err != nil {
		t.Fatal(err)
	}
	s := a.spec
	if !a.detach || !a.rm || a.pull != "always" || a.machine != "m" || s.Image != "nginx" ||
		!slices.Equal(s.Cmd, []string{"nginx", "-g", "daemon off;"}) || s.Name != "web" ||
		!slices.Equal(s.Env, []string{"A=1", "FROM_HOST=h"}) || s.Entrypoint == nil || len(s.Entrypoint) != 0 ||
		s.Publish[0] != "8080:80" || s.Volumes[0] != "/a:/b" || s.Labels[0] != "k=v" || s.Network != "n" ||
		s.User != "1" || s.WorkDir != "/w" || s.Restart != "no" || !s.AutoRemove || s.Attach ||
		s.Runtime != "saxvm" || s.Isolation != "vm" {
		t.Fatalf("%+v", a)
	}
	a, err = parseCMRun([]string{"-it", "--entrypoint", "sh", "alpine"})
	if err != nil || !a.spec.TTY || !a.spec.Interactive || !a.spec.Attach || a.spec.AutoRemove || a.spec.Entrypoint[0] != "sh" {
		t.Fatalf("%+v %v", a, err)
	}
	for _, bad := range [][]string{nil, {"--nope", "x"}, {"-di", "x"}} {
		if _, err := parseCMRun(bad); err == nil {
			t.Errorf("%v: want error", bad)
		}
	}
}

func TestCMRunAttached(t *testing.T) {
	f := &fakeRunEngine{output: "Hello from sax\n", exitCode: 3}
	useFakeRun(t, f)
	rio, out, errOut := testRunIO(false)
	code := doCMRun([]string{"--rm", "-e", "A=1", "hello"}, rio)
	if code != 3 || out.String() != "Hello from sax\n" {
		t.Fatalf("code %d out %q err %q", code, out.String(), errOut.String())
	}
	if !strings.Contains(errOut.String(), "Pulling hello...") || !strings.Contains(errOut.String(), "warning: careful") || len(f.pulls) != 1 {
		t.Fatalf("err %q pulls %d", errOut.String(), len(f.pulls))
	}
	if !slices.Equal(f.calls, []string{"attach", "start", "rm"}) || f.created.HostConfig.AutoRemove || !f.created.Config.AttachStdout {
		t.Fatalf("calls %v host %+v", f.calls, f.created.HostConfig)
	}
}

func TestCMRunTTY(t *testing.T) {
	f := &fakeRunEngine{haveImage: true, output: "\x1b[1mhi\x1b[0m"}
	useFakeRun(t, f)
	rio, out, _ := testRunIO(true)
	raw := false
	rio.beforeAttach = func() (func(), error) { raw = true; return func() {}, nil }
	if code := doCMRun([]string{"-it", "alpine", "sh"}, rio); code != 0 || out.String() != "\x1b[1mhi\x1b[0m" {
		t.Fatalf("code %d out %q", code, out.String())
	}
	if !raw || len(f.pulls) != 0 || f.created.HostConfig.ConsoleSize != [2]uint{30, 100} || !f.created.Config.OpenStdin {
		t.Fatalf("raw %v pulls %d %+v", raw, len(f.pulls), f.created)
	}
	rio, _, errOut := testRunIO(false)
	if code := doCMRun([]string{"-it", "alpine"}, rio); code != 1 || !strings.Contains(errOut.String(), "not a TTY") {
		t.Fatalf("no tty: %d %q", code, errOut.String())
	}
}

func TestCMRunDetached(t *testing.T) {
	f := &fakeRunEngine{haveImage: true}
	useFakeRun(t, f)
	rio, out, _ := testRunIO(false)
	if code := doCMRun([]string{"-d", "--rm", "-p", "8080:80", "nginx"}, rio); code != 0 || out.String() != "c0ffee\n" {
		t.Fatalf("code %d out %q", code, out.String())
	}
	if !slices.Equal(f.calls, []string{"start"}) || !f.created.HostConfig.AutoRemove || f.created.Config.AttachStdout {
		t.Fatalf("calls %v %+v", f.calls, f.created.HostConfig)
	}
}

func TestCMRunErrors(t *testing.T) {
	rio, _, errOut := testRunIO(false)
	if code := doCMRun(nil, rio); code != 2 || !strings.Contains(errOut.String(), "needs an image") {
		t.Fatalf("usage: %d %q", code, errOut.String())
	}
	rio, out, _ := testRunIO(false)
	if code := doCMRun([]string{"--help"}, rio); code != 0 || !strings.Contains(out.String(), "docker run") {
		t.Fatalf("help: %d", code)
	}
	cases := map[string]*fakeRunEngine{
		"create": {haveImage: true, createErr: errors.New("name in use")},
		"start":  {haveImage: true, startErr: errors.New("port taken")},
	}
	for want, f := range cases {
		useFakeRun(t, f)
		rio, _, errOut := testRunIO(false)
		if code := doCMRun([]string{"-d", "x"}, rio); code != 1 || !strings.Contains(errOut.String(), want) {
			t.Errorf("%s: %d %q", want, code, errOut.String())
		}
	}
	useFakeRun(t, &fakeRunEngine{haveImage: true})
	rio, _, errOut = testRunIO(false)
	if code := doCMRun([]string{"--restart", "sometimes", "x"}, rio); code != 1 || !strings.Contains(errOut.String(), "sometimes") {
		t.Errorf("restart: %d %q", code, errOut.String())
	}
	runEngine = func(string) (cmRunEngine, error) { return nil, errors.New("machine down") }
	rio, _, errOut = testRunIO(false)
	if code := doCMRun([]string{"x"}, rio); code != 1 || !strings.Contains(errOut.String(), "machine down") {
		t.Errorf("engine: %d %q", code, errOut.String())
	}
}

func TestFinishRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &fakeRunEngine{stopErr: errors.New("stuck"), rmErr: errors.New("busy")}
	err := finishRun(ctx, f, "id", true, errors.New("wait: canceled"))
	if !slices.Equal(f.calls, []string{"stop", "rm"}) || err == nil ||
		!strings.Contains(err.Error(), "stuck") || !strings.Contains(err.Error(), "busy") || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("calls %v err %v", f.calls, err)
	}
	f = &fakeRunEngine{}
	if err := finishRun(context.Background(), f, "id", false, nil); err != nil || len(f.calls) != 0 {
		t.Fatalf("plain exit: %v %v", f.calls, err)
	}
}
