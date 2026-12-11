package cmm

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// fake log output and exec results, per container name
var (
	fakeLogs     = map[string]string{}
	fakeExitCode = 0
)

func (f *fakeEngine) ContainerLogs(_ context.Context, id string, o client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
	f.mu.Lock()
	c, ok := f.containers[id]
	f.logOpts = append(f.logOpts, o)
	f.mu.Unlock()
	if !ok {
		return nil, cerrdefs.ErrNotFound
	}
	var b bytes.Buffer
	frame(&b, 1, fakeLogs[c.name])
	return io.NopCloser(&b), nil
}

func (f *fakeEngine) ContainerRestart(_ context.Context, id string, _ client.ContainerRestartOptions) (client.ContainerRestartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.containers[id]
	c.state = container.StateRunning
	c.started = time.Now().Format(time.RFC3339Nano)
	f.record("restart %s", c.name)
	return client.ContainerRestartResult{}, nil
}

func (f *fakeEngine) ExecCreate(_ context.Context, id string, o client.ExecCreateOptions) (client.ExecCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("exec %s %s", f.containers[id].name, strings.Join(o.Cmd, " "))
	return client.ExecCreateResult{ID: "exec1"}, nil
}

func (f *fakeEngine) ExecStart(context.Context, string, client.ExecStartOptions) (client.ExecStartResult, error) {
	f.record("exec start detached")
	return client.ExecStartResult{}, nil
}

func (f *fakeEngine) ExecAttach(context.Context, string, client.ExecAttachOptions) (client.ExecAttachResult, error) {
	ours, theirs := net.Pipe()
	go func() {
		frame(theirs, 1, "out\n")
		frame(theirs, 2, "err\n")
		_ = theirs.Close()
	}()
	return client.ExecAttachResult{HijackedResponse: client.NewHijackedResponse(ours, "")}, nil
}

func (f *fakeEngine) ExecInspect(context.Context, string, client.ExecInspectOptions) (client.ExecInspectResult, error) {
	return client.ExecInspectResult{ExitCode: fakeExitCode}, nil
}

func TestLogs(t *testing.T) {
	f := newFakeEngine()
	f.images["x"] = true
	r, _ := newRunner(t, f, "services:\n  web: {image: x}\n  database: {image: x}\n")
	if err := r.Up(context.Background(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	fakeLogs["demo-web-1"] = "a\nb\npartial"
	fakeLogs["demo-database-1"] = "db up\n"
	var out bytes.Buffer
	if err := r.Logs(context.Background(), &out, LogsOptions{}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	slices.Sort(lines)
	want := []string{"demo-database-1 | db up", "demo-web-1      | a", "demo-web-1      | b", "demo-web-1      | partial"}
	if !slices.Equal(lines, want) {
		t.Fatalf("logs = %q", lines)
	}
	out.Reset()
	if err := r.Logs(context.Background(), &out, LogsOptions{NoPrefix: true, Services: []string{"database"}}); err != nil || out.String() != "db up\n" {
		t.Fatalf("no prefix = %q %v", out.String(), err)
	}
}

func TestLifecycleAndPull(t *testing.T) {
	ctx := context.Background()
	f := newFakeEngine()
	f.images["x"] = true
	r, _ := newRunner(t, f, "services:\n  db: {image: x}\n  app: {image: x, depends_on: [db]}\n  local: {build: .}\n")
	delete(r.Project.Services, "local")
	if err := r.Up(ctx, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	f.log = nil
	if err := r.Stop(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.log, []string{"stop demo-app-1", "stop demo-db-1"}) {
		t.Fatalf("stop order = %v", f.log)
	}
	f.log = nil
	if err := r.Start(ctx, nil); err != nil || !slices.Equal(f.log, []string{"start demo-db-1", "start demo-app-1"}) {
		t.Fatalf("start = %v %v", f.log, err)
	}
	f.log = nil
	if err := r.Restart(ctx, []string{"app"}); err != nil || !slices.Equal(f.log, []string{"restart demo-app-1"}) {
		t.Fatalf("restart = %v %v", f.log, err)
	}
	if err := r.Restart(ctx, []string{"nope"}); err == nil {
		t.Fatal("unknown service accepted")
	}
	f.pulled = nil
	if err := r.Pull(ctx, nil); err != nil || len(f.pulled) != 2 {
		t.Fatalf("pull = %v %v", f.pulled, err)
	}
}

func TestExec(t *testing.T) {
	ctx := context.Background()
	f := newFakeEngine()
	f.images["x"] = true
	r, _ := newRunner(t, f, "services:\n  app: {image: x}\n")
	if _, err := r.Exec(ctx, ExecOptions{Service: "app", Cmd: []string{"ls"}}, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("exec before up")
	}
	if err := r.Up(ctx, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	fakeExitCode = 3
	var out, errOut bytes.Buffer
	code, err := r.Exec(ctx, ExecOptions{Service: "app", Cmd: []string{"ls", "-l"}}, nil, &out, &errOut)
	if err != nil || code != 3 || out.String() != "out\n" || errOut.String() != "err\n" {
		t.Fatalf("exec = %d %v %q %q", code, err, out.String(), errOut.String())
	}
	if !slices.Contains(f.log, "exec demo-app-1 ls -l") {
		t.Fatalf("log = %v", f.log)
	}
	if _, err := r.Exec(ctx, ExecOptions{Service: "app", Cmd: []string{"x"}, Detach: true}, nil, nil, nil); err != nil || !slices.Contains(f.log, "exec start detached") {
		t.Fatalf("detach: %v", err)
	}
	if _, err := r.Exec(ctx, ExecOptions{Service: "app", Index: 2, Cmd: []string{"x"}}, nil, nil, nil); err == nil {
		t.Fatal("missing replica accepted")
	}
	if _, err := r.Exec(ctx, ExecOptions{Service: "app"}, nil, nil, nil); err == nil {
		t.Fatal("empty command accepted")
	}
}

// frame writes s as one multiplexed stream frame (1 stdout, 2 stderr).
func frame(w io.Writer, stream byte, s string) {
	hdr := []byte{stream, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(s)))
	_, _ = w.Write(append(hdr, s...))
}
