package containers

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// syncBuf is a goroutine-safe output sink.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func opener(stdin io.Reader, out *syncBuf) (api.OpenStreams, *bool) {
	var gotTTY bool
	return func(tty bool) (api.Streams, error) {
		gotTTY = tty
		return api.Streams{Stdin: stdin, Stdout: out, Stderr: out}, nil
	}, &gotTTY
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition never met")
}

// docker run -i: attach before start, input piped, StdinOnce closes stdin.
func TestAttachBeforeStartWithStdin(t *testing.T) {
	rt := newFakeRuntime()
	rt.cat = true
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "", container.Config{OpenStdin: true, StdinOnce: true, AttachStdin: true}, container.HostConfig{})
	out := &syncBuf{}
	open, _ := opener(strings.NewReader("piped input\n"), out)
	done := make(chan error, 1)
	go func() {
		done <- m.AttachContainer(ctx, id, api.AttachOptions{Stdin: true, Stdout: true, Stderr: true, Stream: true}, open)
	}()
	time.Sleep(20 * time.Millisecond)
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach did not end when the container exited")
	}
	if out.String() != "piped input\n" {
		t.Fatalf("output = %q", out.String())
	}
	_, entries, _ := func() (bool, []api.LogEntry, error) {
		ls, err := m.ContainerLogs(ctx, id, api.LogsOptions{Stdout: true, Tail: -1})
		return ls.TTY, ls.Entries, err
	}()
	if len(entries) != 1 {
		t.Fatalf("log = %+v", entries)
	}
}

// Without a TTY stdin is binary data: the detach keys pass through, as
// with dockerd (a piped file that holds ctrl-p ctrl-q must arrive whole).
func TestAttachNoTTYIgnoresDetachKeys(t *testing.T) {
	rt := newFakeRuntime()
	rt.cat = true
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "", container.Config{OpenStdin: true, StdinOnce: true, AttachStdin: true}, container.HostConfig{})
	out := &syncBuf{}
	input := "bin\x10\x11ary\x10\x11"
	open, _ := opener(strings.NewReader(input), out)
	done := make(chan error, 1)
	go func() {
		done <- m.AttachContainer(ctx, id, api.AttachOptions{Stdin: true, Stdout: true, Stream: true}, open)
	}()
	time.Sleep(20 * time.Millisecond)
	_ = m.StartContainer(ctx, id)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stdin detached: the container never saw EOF")
	}
	if out.String() != input {
		t.Fatalf("output = %q", out.String())
	}
}

func TestAttachDetachAndLogs(t *testing.T) {
	rt := newFakeRuntime()
	rt.output = "boot\n"
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "", container.Config{OpenStdin: true, Tty: true}, container.HostConfig{})
	_ = m.StartContainer(ctx, id)
	out := &syncBuf{}
	open, tty := opener(strings.NewReader("ls\x10\x11ignored"), out)
	if err := m.AttachContainer(ctx, id, api.AttachOptions{Stdin: true, Stdout: true, Stream: true, Logs: true}, open); err != nil {
		t.Fatal(err)
	}
	if !*tty || out.String() != "boot\n" {
		t.Fatalf("tty=%v replayed=%q", *tty, out.String())
	}
	if !m.isRunning(id) {
		t.Fatal("detach must leave the container running")
	}
	if err := m.AttachContainer(ctx, id, api.AttachOptions{Stream: true, DetachKeys: "ctrl-1"}, open); errs.Status(err) != 400 {
		t.Fatalf("bad detach keys = %v", err)
	}
	if err := m.ResizeContainer(ctx, id, 40, 120); err != nil {
		t.Fatal(err)
	}
	if sizes := rt.task(id).sizes; len(sizes) != 1 || sizes[0] != "120x40" {
		t.Fatalf("sizes = %v", sizes)
	}
	_ = m.KillContainer(ctx, id, "")
	eventually(t, func() bool { return !m.isRunning(id) })
	// docker start -a: attaching to a stopped container waits for it, and
	// a removal ends the session.
	ended := make(chan error, 1)
	go func() {
		ended <- m.AttachContainer(ctx, id, api.AttachOptions{Stream: true}, func(bool) (api.Streams, error) {
			return api.Streams{Stdin: blockingReader{}, Stdout: out, Stderr: out}, nil
		})
	}()
	time.Sleep(30 * time.Millisecond)
	select {
	case err := <-ended:
		t.Fatalf("attach to stopped container ended early: %v", err)
	default:
	}
	if err := m.ResizeContainer(ctx, id, 1, 1); errs.Status(err) != 409 {
		t.Fatalf("resize stopped = %v", err)
	}
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("removal did not end the attach session")
	}
}

func TestLogsFollowManager(t *testing.T) {
	rt := newFakeRuntime()
	rt.cat = true
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "", container.Config{OpenStdin: true}, container.HostConfig{})
	_ = m.StartContainer(ctx, id)
	h := m.hub(id)
	_ = h.writeStdin([]byte("one\n"))
	eventually(t, func() bool {
		ls, _ := m.ContainerLogs(ctx, id, api.LogsOptions{Stdout: true, Tail: -1})
		return len(ls.Entries) == 1
	})
	ls, err := m.ContainerLogs(ctx, id, api.LogsOptions{Stdout: true, Tail: -1, Follow: true})
	if err != nil || len(ls.Entries) != 1 || ls.Follow == nil {
		t.Fatalf("follow = %+v %v", ls, err)
	}
	_ = h.writeStdin([]byte("two\n"))
	if e := <-ls.Follow; string(e.Line) != "two\n" {
		t.Fatalf("followed = %q", e.Line)
	}
	m.closeStdin(ctx, id, h) // cat exits: follow ends
	for range ls.Follow {
	}
	ls.Stop()
	stopped, _ := m.ContainerLogs(ctx, id, api.LogsOptions{Stdout: true, Tail: -1, Follow: true})
	if stopped.Follow != nil || len(stopped.Entries) != 2 {
		t.Fatalf("follow of a stopped container = %+v", stopped)
	}
	if _, err := m.ContainerLogs(ctx, "nope", api.LogsOptions{Stdout: true}); !errs.IsNotFound(err) {
		t.Fatal("logs of missing container")
	}
}

func TestExec(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "", container.Config{}, container.HostConfig{})
	if _, err := m.CreateExec(ctx, id, container.ExecCreateRequest{Cmd: []string{"ls"}}); errs.Status(err) != 409 {
		t.Fatalf("exec in created container = %v", err)
	}
	_ = m.StartContainer(ctx, id)
	if _, err := m.CreateExec(ctx, id, container.ExecCreateRequest{}); errs.Status(err) != 400 {
		t.Fatalf("exec without cmd = %v", err)
	}
	resp, err := m.CreateExec(ctx, id, container.ExecCreateRequest{Cmd: []string{"ls", "-l"}, AttachStdin: true, AttachStdout: true, Tty: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ResizeExec(ctx, resp.ID, 30, 100); err != nil {
		t.Fatal("early resize should be kept")
	}
	out := &syncBuf{}
	open, tty := opener(strings.NewReader("in\n"), out)
	if err := m.StartExec(ctx, resp.ID, api.ExecStartOptions{}, open); err != nil {
		t.Fatal(err)
	}
	if !*tty || out.String() != "in\nexec:ls -l\n" {
		t.Fatalf("tty=%v out=%q", *tty, out.String())
	}
	eventually(t, func() bool {
		rt.lastExec.mu.Lock()
		defer rt.lastExec.mu.Unlock()
		return rt.lastExec.stdinClosed
	})
	if s := rt.lastExec.sizes; len(s) != 1 || s[0] != "100x30" {
		t.Fatalf("exec sizes = %v", s)
	}
	insp, err := m.InspectExec(ctx, resp.ID)
	if err != nil || insp.Running || insp.ExitCode == nil || *insp.ExitCode != 2 || insp.ProcessConfig.Entrypoint != "ls" || insp.Pid != 99 {
		t.Fatalf("inspect = %+v %v", insp, err)
	}
	if err := m.StartExec(ctx, resp.ID, api.ExecStartOptions{}, open); errs.Status(err) != 409 {
		t.Fatalf("second start = %v", err)
	}
	if err := m.ResizeExec(ctx, resp.ID, 1, 1); errs.Status(err) != 409 {
		t.Fatalf("resize finished exec = %v", err)
	}

	bad, _ := m.CreateExec(ctx, id, container.ExecCreateRequest{Cmd: []string{"nope"}, AttachStdout: true})
	out2 := &syncBuf{}
	open2, _ := opener(strings.NewReader(""), out2)
	if err := m.StartExec(ctx, bad.ID, api.ExecStartOptions{}, open2); err != nil {
		t.Fatal(err)
	}
	if insp, _ := m.InspectExec(ctx, bad.ID); *insp.ExitCode != 127 || !strings.Contains(out2.String(), "executable file not found") {
		t.Fatalf("failed exec = %+v %q", insp, out2.String())
	}

	det, _ := m.CreateExec(ctx, id, container.ExecCreateRequest{Cmd: []string{"touch", "/x", "/y"}})
	if err := m.StartExec(ctx, det.ID, api.ExecStartOptions{Detach: true}, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { i, _ := m.InspectExec(ctx, det.ID); return i.ExitCode != nil && *i.ExitCode == 3 })
	if _, err := m.InspectExec(ctx, "nope"); !errs.IsNotFound(err) {
		t.Fatal("missing exec")
	}
	_ = m.RemoveContainer(ctx, id, api.RemoveOptions{Force: true})
	if _, err := m.InspectExec(ctx, det.ID); !errs.IsNotFound(err) {
		t.Fatal("execs must go with their container")
	}
}

func TestOnEOF(t *testing.T) {
	var n int
	var mu sync.Mutex
	inc := func() { mu.Lock(); n++; mu.Unlock() }
	early := &onEOF{}
	early.fire()
	early.set(inc)
	late := &onEOF{}
	late.set(inc)
	late.fire()
	late.fire()
	eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return n == 2 })
}

// docker run without -i: the client half-closes at once; output must still
// stream until the container exits.
func TestAttachHalfCloseKeepsSession(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := create(t, m, "", container.Config{}, container.HostConfig{})
	out := &syncBuf{}
	open, _ := opener(strings.NewReader(""), out) // immediate EOF
	done := make(chan struct{})
	go func() {
		_ = m.AttachContainer(ctx, id, api.AttachOptions{Stdout: true, Stderr: true, Stream: true}, open)
		close(done)
	}()
	time.Sleep(30 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("session ended on the client's half-close")
	default:
	}
	rt.output = "late output\n"
	_ = m.StartContainer(ctx, id)
	rt.task(id).exit(0)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("session did not end at exit")
	}
	if out.String() != "late output\n" {
		t.Fatalf("output = %q", out.String())
	}
}

// blockingReader is a client that never sends input nor goes away.
type blockingReader struct{}

func (blockingReader) Read([]byte) (int, error) { select {} }

// A failed start ends attach sessions with the start error's code.
func TestAttachEndsOnFailedStart(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "", container.Config{}, container.HostConfig{})
	rt.startErr = errs.Invalid(`exec: "nope": executable file not found in $PATH`)
	ended := make(chan error, 1)
	go func() {
		ended <- m.AttachContainer(ctx, id, api.AttachOptions{Stream: true, Stdout: true}, func(bool) (api.Streams, error) {
			return api.Streams{Stdin: blockingReader{}, Stdout: io.Discard, Stderr: io.Discard}, nil
		})
	}()
	time.Sleep(30 * time.Millisecond)
	_ = m.StartContainer(ctx, id)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("failed start did not end the attach session")
	}
}

// docker run --rm waits for removal after a failed start.
func TestFailedStartAutoRemoves(t *testing.T) {
	rt := newFakeRuntime()
	rt.startErr = errs.Invalid(`exec: "nope": executable file not found in $PATH`)
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "", container.Config{}, container.HostConfig{AutoRemove: true})
	if err := m.StartContainer(ctx, id); errs.Status(err) != 400 {
		t.Fatalf("start = %v", err)
	}
	eventually(t, func() bool { _, err := m.store.Get(id); return errs.IsNotFound(err) })
}
