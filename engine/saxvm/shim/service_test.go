package shim

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	cgstats "github.com/containerd/cgroups/v3/cgroup2/stats"
	taskAPI "github.com/containerd/containerd/api/runtime/task/v3"
	"github.com/containerd/containerd/api/types/task"
	"github.com/containerd/errdefs"
	"github.com/containerd/errdefs/pkg/errgrpc"
	"github.com/containerd/typeurl/v2"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"google.golang.org/protobuf/types/known/anypb"
)

func bundle(t *testing.T, args ...string) string {
	t.Helper()
	dir := t.TempDir()
	sp := specs.Spec{Root: &specs.Root{Path: "rootfs"}, Process: &specs.Process{Args: args, Cwd: "/"}}
	b, _ := json.Marshal(sp)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

type harness struct {
	t    *testing.T
	s    *Service
	g    *fakeGuest
	pub  *fakePub
	down chan struct{}
	ctx  context.Context
}

func newHarness(t *testing.T) *harness {
	h := &harness{t: t, g: newFakeGuest(), pub: newFakePub(), down: make(chan struct{}, 1), ctx: context.Background()}
	h.s = New(h.ctx, h.pub, fakeCreator(h.g, nil), func() { h.down <- struct{}{} })
	return h
}

func (h *harness) create(r *taskAPI.CreateTaskRequest) {
	h.t.Helper()
	if _, err := h.s.Create(h.ctx, r); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) wait(execID string) uint32 {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
	defer cancel()
	w, err := h.s.Wait(ctx, &taskAPI.WaitRequest{ID: "c1", ExecID: execID})
	if err != nil {
		h.t.Fatal(err)
	}
	return w.ExitStatus
}

func (h *harness) expectTopics(want ...string) {
	h.t.Helper()
	for _, w := range want {
		select {
		case got := <-h.pub.got:
			if got != w {
				h.t.Fatalf("event %s, want %s", got, w)
			}
		case <-time.After(5 * time.Second):
			h.t.Fatalf("no %s event", w)
		}
	}
}

func TestLifecycle(t *testing.T) {
	h := newHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "exit", "7")})
	st, _ := h.s.State(h.ctx, &taskAPI.StateRequest{ID: "c1"})
	if st.Status != task.Status_CREATED || st.Pid != 4242 {
		t.Fatalf("state %v", st)
	}
	if r, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1"}); err != nil || r.Pid != 4242 {
		t.Fatalf("start %v %v", r, err)
	}
	if got := h.wait(""); got != 7 {
		t.Fatalf("exit %d", got)
	}
	st, _ = h.s.State(h.ctx, &taskAPI.StateRequest{ID: "c1"})
	if st.Status != task.Status_STOPPED || st.ExitStatus != 7 {
		t.Fatalf("state %v", st)
	}
	d, err := h.s.Delete(h.ctx, &taskAPI.DeleteRequest{ID: "c1"})
	if err != nil || d.ExitStatus != 7 {
		t.Fatalf("delete %v %v", d, err)
	}
	if h.g.shutdown != 1 {
		t.Fatalf("VM shut down %d times", h.g.shutdown)
	}
	h.expectTopics("/tasks/create", "/tasks/start", "/tasks/exit", "/tasks/delete")
	if _, err := h.s.State(h.ctx, &taskAPI.StateRequest{ID: "c1"}); !errdefs.IsNotFound(errgrpc.ToNative(err)) {
		t.Fatalf("state after delete: %v", err)
	}
	_, _ = h.s.Shutdown(h.ctx, &taskAPI.ShutdownRequest{})
	select {
	case <-h.down:
	case <-time.After(time.Second):
		t.Fatal("no shutdown with no container left")
	}
}

func TestStdoutFifo(t *testing.T) {
	h := newHarness(t)
	fifoPath := filepath.Join(t.TempDir(), "out")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() {
		f, err := os.Open(fifoPath)
		if err != nil {
			got <- err.Error()
			return
		}
		b, _ := io.ReadAll(f)
		got <- string(b)
	}()
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "echo", "hello", "vm"), Stdout: fifoPath})
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if h.wait("") != 0 {
		t.Fatal("exit")
	}
	select {
	case s := <-got:
		if s != "hello vm\n" {
			t.Fatalf("stdout %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stdout fifo not closed")
	}
}

func TestKillAndExec(t *testing.T) {
	h := newHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "sleep")})
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	spec, _ := typeurl.MarshalAnyToProto(&specs.Process{Args: []string{"echo", "in", "vm"}, Cwd: "/"})
	if _, err := h.s.Exec(h.ctx, &taskAPI.ExecProcessRequest{ID: "c1", ExecID: "e1", Spec: spec}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Exec(h.ctx, &taskAPI.ExecProcessRequest{ID: "c1", ExecID: "e1", Spec: spec}); err == nil {
		t.Fatal("duplicate exec id accepted")
	}
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1", ExecID: "e1"}); err != nil {
		t.Fatal(err)
	}
	if h.wait("e1") != 0 {
		t.Fatal("exec exit")
	}
	if _, err := h.s.Delete(h.ctx, &taskAPI.DeleteRequest{ID: "c1", ExecID: "e1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Delete(h.ctx, &taskAPI.DeleteRequest{ID: "c1"}); err == nil {
		t.Fatal("running container deleted")
	}
	if _, err := h.s.Kill(h.ctx, &taskAPI.KillRequest{ID: "c1", Signal: 15, All: true}); err != nil {
		t.Fatal(err)
	}
	if got := h.wait(""); got != 143 {
		t.Fatalf("exit %d", got)
	}
	if len(h.g.signals) != 1 || h.g.signals[0] != -15 {
		t.Fatalf("signals %v", h.g.signals)
	}
	if _, err := h.s.Kill(h.ctx, &taskAPI.KillRequest{ID: "c1", Signal: 9}); !errdefs.IsNotFound(errgrpc.ToNative(err)) {
		t.Fatalf("kill after exit: %v", err)
	}
	if _, err := h.s.Exec(h.ctx, &taskAPI.ExecProcessRequest{ID: "c1", ExecID: "e2", Spec: spec}); err == nil {
		t.Fatal("exec in an exited container accepted")
	}
}

func TestVMDies(t *testing.T) {
	h := newHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "sleep")})
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	h.g.die()
	if got := h.wait(""); got != 255 {
		t.Fatalf("exit %d", got)
	}
	h.expectTopics("/tasks/create", "/tasks/start", "/tasks/exit")
	select {
	case e := <-h.pub.got:
		t.Fatalf("extra event %s", e)
	case <-time.After(100 * time.Millisecond):
	}
}

// SIGKILL to the container ends its VM from the host.
func TestKillVM(t *testing.T) {
	h := newHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "sleep")})
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Kill(h.ctx, &taskAPI.KillRequest{ID: "c1", Signal: 9}); err != nil {
		t.Fatal(err)
	}
	if got := h.wait(""); got != 137 {
		t.Fatalf("exit %d", got)
	}
	if h.g.killed != 1 || len(h.g.signals) != 0 {
		t.Fatalf("killed %d, signals %v", h.g.killed, h.g.signals)
	}
	h.expectTopics("/tasks/create", "/tasks/start", "/tasks/exit")
	select {
	case e := <-h.pub.got:
		t.Fatalf("extra event %s", e)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := h.s.Kill(h.ctx, &taskAPI.KillRequest{ID: "c1", Signal: 9}); err == nil {
		t.Fatal("second SIGKILL accepted")
	}
}

func TestKillCreated(t *testing.T) {
	h := newHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "sleep")})
	if _, err := h.s.Kill(h.ctx, &taskAPI.KillRequest{ID: "c1", Signal: 9}); err != nil {
		t.Fatal(err)
	}
	if got := h.wait(""); got != 137 {
		t.Fatalf("exit %d", got)
	}
}

func TestStartErrors(t *testing.T) {
	h := newHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "fail")})
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1"}); err == nil {
		t.Fatal("failed start accepted")
	}
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1", ExecID: "nope"}); !errdefs.IsNotFound(errgrpc.ToNative(err)) {
		t.Fatalf("unknown exec: %v", err)
	}
	if _, err := h.s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "c2", Bundle: bundle(t, "sleep")}); err == nil {
		t.Fatal("second container in one shim accepted")
	}

	h2 := newHarness(t)
	h2.g.dialErr = errBoom
	h2.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "sleep")})
	if _, err := h2.s.Start(h2.ctx, &taskAPI.StartRequest{ID: "c1"}); err == nil {
		t.Fatal("start with an unreachable VM accepted")
	}
}

func TestCreateErrors(t *testing.T) {
	h := newHarness(t)
	if _, err := h.s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "c1", Bundle: t.TempDir()}); err == nil {
		t.Fatal("bundle without config.json accepted")
	}
	if _, err := h.s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t)}); err == nil {
		t.Fatal("spec without args accepted")
	}
	if _, err := h.s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "x"), Checkpoint: "/cp"}); err == nil {
		t.Fatal("checkpoint accepted")
	}
	s := New(h.ctx, h.pub, fakeCreator(nil, errBoom), func() {})
	if _, err := s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "x")}); err == nil {
		t.Fatal("failed VM accepted")
	}
}

// Without stdin the process reads end-of-file at once, as from /dev/null.
func TestNoStdinEOF(t *testing.T) {
	h := newHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "cat")})
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if h.wait("") != 0 {
		t.Fatal("cat did not end")
	}
}

// A task killed before it started doesn't start.
func TestStartAfterKill(t *testing.T) {
	h := newHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "sleep")})
	if _, err := h.s.Kill(h.ctx, &taskAPI.KillRequest{ID: "c1", Signal: 9}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1"}); err == nil {
		t.Fatal("killed task started")
	}
}

func TestMisc(t *testing.T) {
	h := newHarness(t)
	in := filepath.Join(t.TempDir(), "in")
	if err := syscall.Mkfifo(in, 0o600); err != nil {
		t.Fatal(err)
	}
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "cat"), Stdin: in})
	if _, err := h.s.ResizePty(h.ctx, &taskAPI.ResizePtyRequest{ID: "c1", Width: 80, Height: 24}); err == nil {
		t.Fatal("resize before start accepted")
	}
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.ResizePty(h.ctx, &taskAPI.ResizePtyRequest{ID: "c1", Width: 80, Height: 24}); err != nil {
		t.Fatal(err)
	}
	if p, err := h.s.Pids(h.ctx, &taskAPI.PidsRequest{ID: "c1"}); err != nil || p.Processes[0].Pid != 4242 {
		t.Fatalf("pids %v %v", p, err)
	}
	if c, err := h.s.Connect(h.ctx, &taskAPI.ConnectRequest{ID: "c1"}); err != nil || c.TaskPid != 4242 {
		t.Fatalf("connect %v %v", c, err)
	}
	if st, err := h.s.Stats(h.ctx, &taskAPI.StatsRequest{ID: "c1"}); err != nil || st.Stats == nil {
		t.Fatalf("stats %v %v", st, err)
	}
	if _, err := h.s.CloseIO(h.ctx, &taskAPI.CloseIORequest{ID: "c1", Stdin: true}); err != nil {
		t.Fatal(err)
	}
	if h.wait("") != 0 {
		t.Fatal("cat did not end on stdin EOF")
	}
	for name, err := range map[string]error{
		"cp": second(h.s.Checkpoint(h.ctx, &taskAPI.CheckpointTaskRequest{ID: "c1"})),
	} {
		if !errdefs.IsNotImplemented(errgrpc.ToNative(err)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, _ = h.s.Shutdown(h.ctx, &taskAPI.ShutdownRequest{})
	select {
	case <-h.down:
		t.Fatal("shut down with a container left")
	default:
	}
	if _, err := h.s.Wait(h.ctx, &taskAPI.WaitRequest{ID: "other"}); err == nil {
		t.Fatal("unknown container accepted")
	}
}

func second[T any](_ T, err error) error { return err }

func (h *harness) startSleep(t *testing.T) {
	t.Helper()
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "sleep")})
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	h.expectTopics("/tasks/create", "/tasks/start")
}

func TestPauseResume(t *testing.T) {
	h := newHarness(t)
	if _, err := h.s.Pause(h.ctx, &taskAPI.PauseRequest{ID: "c1"}); err == nil {
		t.Fatal("pause of nothing accepted")
	}
	h.startSleep(t)
	for range 2 { // the second is a no-op
		if _, err := h.s.Pause(h.ctx, &taskAPI.PauseRequest{ID: "c1"}); err != nil {
			t.Fatal(err)
		}
	}
	h.expectTopics("/tasks/paused")
	if st, err := h.s.State(h.ctx, &taskAPI.StateRequest{ID: "c1"}); err != nil || st.Status != task.Status_PAUSED {
		t.Fatalf("state %v %v", st, err)
	}
	if _, err := h.s.Exec(h.ctx, &taskAPI.ExecProcessRequest{ID: "c1", ExecID: "e1", Spec: execSpec(t, "echo", "hi")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1", ExecID: "e1"}); err == nil {
		t.Fatal("exec started in a paused VM")
	}
	for range 2 {
		if _, err := h.s.Resume(h.ctx, &taskAPI.ResumeRequest{ID: "c1"}); err != nil {
			t.Fatal(err)
		}
	}
	h.expectTopics("/tasks/resumed")
	if st, _ := h.s.State(h.ctx, &taskAPI.StateRequest{ID: "c1"}); st.Status != task.Status_RUNNING {
		t.Fatalf("state %v", st.Status)
	}
	if h.g.pauses != 1 || h.g.resumes != 1 {
		t.Fatalf("pauses %d resumes %d", h.g.pauses, h.g.resumes)
	}
	h.g.pauseErr = errors.New("api down")
	if _, err := h.s.Pause(h.ctx, &taskAPI.PauseRequest{ID: "c1"}); err == nil {
		t.Fatal("failed pause accepted")
	}
	if st, _ := h.s.State(h.ctx, &taskAPI.StateRequest{ID: "c1"}); st.Status != task.Status_RUNNING {
		t.Fatalf("state after a failed pause %v", st.Status)
	}
}

func TestUpdate(t *testing.T) {
	h := newHarness(t)
	h.startSleep(t)
	limit := int64(2 << 30)
	any, err := typeurl.MarshalAnyToProto(&specs.LinuxResources{Memory: &specs.LinuxMemory{Limit: &limit}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Update(h.ctx, &taskAPI.UpdateTaskRequest{ID: "c1", Resources: any}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Update(h.ctx, &taskAPI.UpdateTaskRequest{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if len(h.g.resized) != 1 || *h.g.resized[0].Memory.Limit != limit {
		t.Fatalf("resized %v", h.g.resized)
	}
	wrong, _ := typeurl.MarshalAnyToProto(&specs.Process{})
	if _, err := h.s.Update(h.ctx, &taskAPI.UpdateTaskRequest{ID: "c1", Resources: wrong}); err == nil {
		t.Fatal("non-resources accepted")
	}
}

// A guest reporting OOM kills nonstop gets one TaskOOM per gap.
func TestOOMEventRate(t *testing.T) {
	h := newHarness(t)
	h.s.oomEvery = 300 * time.Millisecond
	h.startSleep(t)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case h.g.oom <- struct{}{}:
			}
		}
	}()
	h.expectTopics("/tasks/oom")
	select {
	case e := <-h.pub.got:
		t.Fatalf("event within the gap: %s", e)
	case <-time.After(150 * time.Millisecond):
	}
	h.expectTopics("/tasks/oom")
}

func TestUpdatePaused(t *testing.T) {
	h := newHarness(t)
	h.startSleep(t)
	if _, err := h.s.Pause(h.ctx, &taskAPI.PauseRequest{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	limit := int64(1 << 30)
	a, _ := typeurl.MarshalAnyToProto(&specs.LinuxResources{Memory: &specs.LinuxMemory{Limit: &limit}})
	_, err := h.s.Update(h.ctx, &taskAPI.UpdateTaskRequest{ID: "c1", Resources: a})
	if !errdefs.IsFailedPrecondition(errgrpc.ToNative(err)) {
		t.Fatalf("update of a paused VM: %v", err)
	}
}

func TestWithOOM(t *testing.T) {
	m := withOOM(&cgstats.Metrics{}, 0)
	if m.MemoryEvents != nil {
		t.Fatal("events without kills")
	}
	m = withOOM(&cgstats.Metrics{MemoryEvents: &cgstats.MemoryEvents{OomKill: 1}}, 3)
	if m.MemoryEvents.OomKill != 3 || m.MemoryEvents.Oom != 3 {
		t.Fatalf("%+v", m.MemoryEvents)
	}
}

func execSpec(t *testing.T, args ...string) *anypb.Any {
	t.Helper()
	a, err := typeurl.MarshalAnyToProto(&specs.Process{Args: args, Cwd: "/"})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// An OOM kill the exit frame carries is in the metrics the engine reads
// for OOMKilled, before any control frame says so.
func TestOOMOnExit(t *testing.T) {
	h := newHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "oom")})
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if got := h.wait(""); got != 137 {
		t.Fatalf("exit %d", got)
	}
	st, err := h.s.Stats(h.ctx, &taskAPI.StatsRequest{ID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	v, err := typeurl.UnmarshalAny(st.Stats)
	if err != nil {
		t.Fatal(err)
	}
	if m := v.(*cgstats.Metrics); m.MemoryEvents == nil || m.MemoryEvents.OomKill != 2 {
		t.Fatalf("%+v", m.MemoryEvents)
	}
}
