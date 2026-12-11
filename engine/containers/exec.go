package containers

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// execRec is one docker exec instance (kept in memory, like dockerd).
type execRec struct {
	id, containerID string
	req             container.ExecCreateRequest

	mu       sync.Mutex
	started  bool
	running  bool
	exitCode *int
	pid      int
	task     Task
	size     *[2]uint // a resize that arrived before the process existed
}

// CreateExec implements api.ContainerBackend.
func (m *Manager) CreateExec(_ context.Context, ref string, req container.ExecCreateRequest) (container.ExecCreateResponse, error) {
	r, err := m.store.Get(ref)
	if err != nil {
		return container.ExecCreateResponse{}, err
	}
	if len(req.Cmd) == 0 {
		return container.ExecCreateResponse{}, errs.Invalid("No exec command specified")
	}
	if !m.isRunning(r.ID) {
		return container.ExecCreateResponse{}, errs.Conflict(fmt.Sprintf("container %s is not running", r.ID))
	}
	if m.isPaused(r.ID) {
		return container.ExecCreateResponse{}, pausedConflict(r.ID)
	}
	e := &execRec{id: newID(), containerID: r.ID, req: req}
	m.mu.Lock()
	m.execs[e.id] = e
	m.mu.Unlock()
	m.emitExec(e, events.ActionExecCreate, nil)
	return container.ExecCreateResponse{ID: e.id}, nil
}

func (m *Manager) getExec(id string) (*execRec, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.execs[id]; ok {
		return e, nil
	}
	return nil, errs.NotFound("No such exec instance: " + id)
}

// StartExec implements api.ContainerBackend. Without open (detached) the
// output is discarded and it returns once the process runs.
func (m *Manager) StartExec(ctx context.Context, id string, o api.ExecStartOptions, open api.OpenStreams) error {
	e, err := m.getExec(id)
	if err != nil {
		return err
	}
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return errs.Conflict("exec " + id + " has already been started")
	}
	e.started = true
	e.mu.Unlock()
	if !m.isRunning(e.containerID) {
		return errs.Conflict(fmt.Sprintf("container %s is not running", e.containerID))
	}
	if m.isPaused(e.containerID) {
		return pausedConflict(e.containerID)
	}
	tty := e.req.Tty || o.Tty
	spec := ExecSpec{Args: e.req.Cmd, Env: e.req.Env, Cwd: e.req.WorkingDir, User: e.req.User, TTY: tty, Privileged: e.req.Privileged}
	if o.Detach || open == nil {
		task, err := m.rt.Exec(ctx, e.containerID, e.id, spec, StdIO{Stdout: io.Discard, Stderr: io.Discard, TTY: tty})
		if err != nil {
			e.finish(execFailCode(err))
			return fmt.Errorf("exec: %w", err)
		}
		e.begin(ctx, task, o.ConsoleSize)
		m.emitExec(e, events.ActionExecStart, nil)
		go func() {
			e.wait(task)
			m.execDied(e)
		}()
		return nil
	}
	st, err := open(tty)
	if err != nil {
		return err
	}
	stdio := execStreams(e.req, st, tty)
	closer := &onEOF{}
	if stdio.Stdin != nil {
		stdio.Stdin = &eofReader{r: stdio.Stdin, done: closer.fire}
	}
	task, err := m.rt.Exec(ctx, e.containerID, e.id, spec, stdio)
	if err != nil {
		e.finish(execFailCode(err))
		_, _ = fmt.Fprintf(st.Stdout, "%v\r\n", err)
		return nil
	}
	closer.set(func() { _ = task.CloseStdin(context.WithoutCancel(ctx)) })
	e.begin(ctx, task, o.ConsoleSize)
	m.emitExec(e, events.ActionExecStart, nil)
	select {
	case ex := <-task.Exited():
		e.finish(ex.Code)
		m.execDied(e)
	case <-ctx.Done(): // client gone: dockerd kills the exec
		_ = task.Signal(context.WithoutCancel(ctx), syscall.SIGKILL)
		go func() {
			e.wait(task)
			m.execDied(e)
		}()
	}
	return nil
}

// execRetention keeps finished exec instances inspectable for a while
// (the CLI reads the exit code right after the stream ends).
const execRetention = 5 * time.Minute

func (m *Manager) expireExec(id string) {
	time.AfterFunc(execRetention, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if e, ok := m.execs[id]; ok {
			e.mu.Lock()
			finished := !e.running
			e.mu.Unlock()
			if finished {
				delete(m.execs, id)
			}
		}
	})
}

func execStreams(req container.ExecCreateRequest, st api.Streams, tty bool) StdIO {
	io2 := StdIO{Stdout: io.Discard, Stderr: io.Discard, TTY: tty}
	if req.AttachStdin {
		io2.Stdin = st.Stdin
	}
	if req.AttachStdout {
		io2.Stdout = &swallow{w: st.Stdout}
	}
	if req.AttachStderr {
		io2.Stderr = &swallow{w: st.Stderr}
	}
	if tty {
		io2.Stderr = nil
	}
	return io2
}

// execFailCode is what docker reports for an exec that never started.
func execFailCode(err error) int {
	msg := err.Error()
	if strings.Contains(msg, "executable file not found") || strings.Contains(msg, "no such file or directory") {
		return 127
	}
	return 126
}

func (e *execRec) begin(ctx context.Context, task Task, size *[2]uint) {
	e.mu.Lock()
	e.running, e.pid, e.task = true, task.Pid(), task
	if size == nil {
		size = e.req.ConsoleSize
	}
	if e.size != nil {
		size = e.size
	}
	e.mu.Unlock()
	if size != nil {
		_ = task.Resize(ctx, uint32(size[1]), uint32(size[0]))
	}
}

func (e *execRec) wait(task Task) {
	ex := <-task.Exited()
	e.finish(ex.Code)
}

func (e *execRec) finish(code int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.running, e.task = false, nil
	e.exitCode = &code
}

// InspectExec implements api.ContainerBackend.
func (m *Manager) InspectExec(_ context.Context, id string) (container.ExecInspectResponse, error) {
	e, err := m.getExec(id)
	if err != nil {
		return container.ExecInspectResponse{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	priv := e.req.Privileged
	return container.ExecInspectResponse{
		ID: e.id, Running: e.running, ExitCode: e.exitCode, ContainerID: e.containerID, Pid: e.pid,
		OpenStdin: e.req.AttachStdin, OpenStdout: e.req.AttachStdout, OpenStderr: e.req.AttachStderr,
		CanRemove: !e.running, DetachKeys: []byte{},
		ProcessConfig: &container.ExecProcessConfig{Tty: e.req.Tty, Entrypoint: e.req.Cmd[0], Arguments: nonNilSlice(e.req.Cmd[1:]),
			Privileged: &priv, User: e.req.User},
	}, nil
}

// ResizeExec implements api.ContainerBackend; a resize that races the
// start is applied once the process exists.
func (m *Manager) ResizeExec(ctx context.Context, id string, height, width uint) error {
	e, err := m.getExec(id)
	if err != nil {
		return err
	}
	e.mu.Lock()
	task := e.task
	if task == nil {
		if e.exitCode != nil {
			e.mu.Unlock()
			return errs.Conflict("exec " + id + " is not running")
		}
		e.size = &[2]uint{height, width}
		e.mu.Unlock()
		return nil
	}
	e.mu.Unlock()
	if err := task.Resize(ctx, uint32(width), uint32(height)); err != nil {
		return fmt.Errorf("resize exec: %w", err)
	}
	return nil
}

// swallow drops writes once its writer failed (the client went away), so
// the process's output pipe keeps draining instead of blocking it.
type swallow struct {
	mu     sync.Mutex
	w      io.Writer
	failed bool
}

func (s *swallow) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.failed {
		if _, err := s.w.Write(p); err != nil {
			s.failed = true
		}
	}
	return len(p), nil
}

// onEOF runs fn once both the input ended and fn is known.
type onEOF struct {
	mu      sync.Mutex
	fn      func()
	pending bool
	done    bool
}

func (o *onEOF) fire() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.done {
		return
	}
	if o.fn == nil {
		o.pending = true
		return
	}
	o.done = true
	go o.fn()
}

func (o *onEOF) set(fn func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.fn = fn
	if o.pending && !o.done {
		o.done = true
		go fn()
	}
}

// eofReader calls done when r reports EOF.
type eofReader struct {
	r    io.Reader
	done func()
}

func (e *eofReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err == io.EOF {
		e.done()
	}
	return n, err
}
