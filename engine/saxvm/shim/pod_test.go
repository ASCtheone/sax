package shim

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	taskAPI "github.com/containerd/containerd/api/runtime/task/v3"
	"github.com/containerd/errdefs"
	"github.com/containerd/errdefs/pkg/errgrpc"
	"github.com/containerd/typeurl/v2"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/plan"
)

// fakePod is a pod VM: members join the fake guest's VM.
type fakePod struct {
	*fakeGuest
	mu       sync.Mutex
	joined   []plan.Plan
	left     []string
	joinErr  error
	leaveErr error
}

func (f *fakePod) Join(_ context.Context, r *taskAPI.CreateTaskRequest, p plan.Plan, _ *specs.Spec) (guest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.joinErr != nil {
		return nil, f.joinErr
	}
	f.joined = append(f.joined, p)
	return newMemberGuest(f.fakeGuest, func(context.Context) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.leaveErr != nil {
			return f.leaveErr
		}
		f.left = append(f.left, r.ID)
		return nil
	}), nil
}

func podBundle(t *testing.T, sandbox string, args ...string) string {
	t.Helper()
	dir := t.TempDir()
	sp := specs.Spec{Root: &specs.Root{Path: "rootfs"}, Process: &specs.Process{Args: args, Cwd: "/"},
		Annotations: map[string]string{plan.SandboxAnnotation: sandbox}}
	b, _ := json.Marshal(sp)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

type podHarness struct {
	*harness
	pod   *fakePod
	plans []plan.Plan
}

func newPodHarness(t *testing.T) *podHarness {
	h := &podHarness{harness: &harness{t: t, g: newFakeGuest(), pub: newFakePub(), down: make(chan struct{}, 1), ctx: context.Background()}}
	h.pod = &fakePod{fakeGuest: h.g}
	create := func(_ context.Context, _ *taskAPI.CreateTaskRequest, p plan.Plan, _ *specs.Spec) (guest, error) {
		h.plans = append(h.plans, p)
		return h.pod, nil
	}
	h.s = New(h.ctx, h.pub, create, func() { h.down <- struct{}{} })
	return h
}

func (h *podHarness) start(id, exec string) {
	h.t.Helper()
	if _, err := h.s.Start(h.ctx, &taskAPI.StartRequest{ID: id, ExecID: exec}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *podHarness) waitFor(id, exec string) uint32 {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
	defer cancel()
	w, err := h.s.Wait(ctx, &taskAPI.WaitRequest{ID: id, ExecID: exec})
	if err != nil {
		h.t.Fatal(err)
	}
	return w.ExitStatus
}

func TestPodMembers(t *testing.T) {
	h := newPodHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "sb", Bundle: podBundle(t, "sb", "sleep")})
	if len(h.plans) != 1 || !h.plans[0].Setup.Pod {
		t.Fatalf("sandbox plan %+v", h.plans)
	}
	h.start("sb", "")
	h.create(&taskAPI.CreateTaskRequest{ID: "m1", Bundle: podBundle(t, "sb", "echo", "hi")})
	h.create(&taskAPI.CreateTaskRequest{ID: "m2", Bundle: podBundle(t, "sb", "sleep")})
	if len(h.plans) != 1 || len(h.pod.joined) != 2 || h.pod.joined[0].Init.Container != "m1" {
		t.Fatalf("plans %d, joined %+v", len(h.plans), h.pod.joined)
	}
	h.start("m1", "")
	if got := h.waitFor("m1", ""); got != 0 {
		t.Fatalf("m1 exit %d", got)
	}
	h.start("m2", "")
	spec, _ := typeurl.MarshalAnyToProto(&specs.Process{Args: []string{"echo", "x"}, Cwd: "/"})
	if _, err := h.s.Exec(h.ctx, &taskAPI.ExecProcessRequest{ID: "m2", ExecID: "e1", Spec: spec}); err != nil {
		t.Fatal(err)
	}
	h.start("m2", "e1")
	if h.waitFor("m2", "e1") != 0 {
		t.Fatal("exec exit")
	}
	byContainer := map[string]int{}
	for _, r := range h.g.requests() {
		byContainer[r.Container+"/"+r.ID]++
	}
	if byContainer["/init"] != 1 || byContainer["m1/init"] != 1 || byContainer["m2/init"] != 1 || byContainer["m2/e1"] != 1 {
		t.Fatalf("requests %v", byContainer)
	}
	// a member's SIGKILL ends its processes, not the pod's VM
	if _, err := h.s.Kill(h.ctx, &taskAPI.KillRequest{ID: "m2", Signal: 9}); err != nil {
		t.Fatal(err)
	}
	if got := h.waitFor("m2", ""); got != 137 {
		t.Fatalf("m2 exit %d", got)
	}
	if h.g.killed != 0 {
		t.Fatal("the VM was killed for a member")
	}
	// the whole-VM operations are the sandbox's
	if _, err := h.s.Pause(h.ctx, &taskAPI.PauseRequest{ID: "m1"}); err == nil {
		t.Fatal("paused an exited member")
	}
	for _, id := range []string{"m1", "m2"} {
		if _, err := h.s.Delete(h.ctx, &taskAPI.DeleteRequest{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(h.pod.left, ",") != "m1,m2" || h.g.shutdown != 0 {
		t.Fatalf("left %v, shutdown %d", h.pod.left, h.g.shutdown)
	}
	_, _ = h.s.Shutdown(h.ctx, &taskAPI.ShutdownRequest{})
	select {
	case <-h.down:
		t.Fatal("shim shut down with its sandbox left")
	default:
	}
	if _, err := h.s.Kill(h.ctx, &taskAPI.KillRequest{ID: "sb", Signal: 9}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Delete(h.ctx, &taskAPI.DeleteRequest{ID: "sb"}); err != nil {
		t.Fatal(err)
	}
	_, _ = h.s.Shutdown(h.ctx, &taskAPI.ShutdownRequest{})
	select {
	case <-h.down:
	case <-time.After(time.Second):
		t.Fatal("no shutdown with no container left")
	}
}

func TestPodMemberRefused(t *testing.T) {
	h := newPodHarness(t)
	_, err := h.s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "m1", Bundle: podBundle(t, "sb", "sleep")})
	if !errdefs.IsFailedPrecondition(errgrpc.ToNative(err)) {
		t.Fatalf("member without its sandbox: %v", err)
	}
	h.create(&taskAPI.CreateTaskRequest{ID: "sb", Bundle: podBundle(t, "sb", "sleep")})
	if _, err := h.s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "sb", Bundle: podBundle(t, "sb", "sleep")}); !errdefs.IsAlreadyExists(errgrpc.ToNative(err)) {
		t.Fatalf("the sandbox twice: %v", err)
	}
	if _, err := h.s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "other", Bundle: bundle(t, "sleep")}); !errdefs.IsAlreadyExists(errgrpc.ToNative(err)) {
		t.Fatalf("a second VM in the shim: %v", err)
	}
	h.pod.joinErr = errBoom
	if _, err := h.s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "m1", Bundle: podBundle(t, "sb", "sleep")}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("join error: %v", err)
	}
	h.pod.joinErr = nil
	// a member of a member is refused
	h.create(&taskAPI.CreateTaskRequest{ID: "m1", Bundle: podBundle(t, "sb", "sleep")})
	if _, err := h.s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "m2", Bundle: podBundle(t, "m1", "sleep")}); !errdefs.IsFailedPrecondition(errgrpc.ToNative(err)) {
		t.Fatalf("member of a member: %v", err)
	}
	// once the sandbox has exited, nothing joins
	h.start("sb", "")
	h.g.die()
	if got := h.waitFor("sb", ""); got != 255 {
		t.Fatalf("sandbox exit %d", got)
	}
	if _, err := h.s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "m3", Bundle: podBundle(t, "sb", "sleep")}); !errdefs.IsFailedPrecondition(errgrpc.ToNative(err)) {
		t.Fatalf("join an exited sandbox: %v", err)
	}
}

func TestPodMemberOfNonPod(t *testing.T) {
	h := newPodHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "solo", Bundle: bundle(t, "sleep")})
	if _, err := h.s.Create(h.ctx, &taskAPI.CreateTaskRequest{ID: "m1", Bundle: podBundle(t, "solo", "sleep")}); !errdefs.IsFailedPrecondition(errgrpc.ToNative(err)) {
		t.Fatalf("join a VM of its own: %v", err)
	}
}

func TestPodMemberVMDies(t *testing.T) {
	h := newPodHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "sb", Bundle: podBundle(t, "sb", "sleep")})
	h.start("sb", "")
	h.create(&taskAPI.CreateTaskRequest{ID: "m1", Bundle: podBundle(t, "sb", "sleep")})
	h.start("m1", "")
	if _, err := h.s.Pause(h.ctx, &taskAPI.PauseRequest{ID: "m1"}); !errdefs.IsNotImplemented(errgrpc.ToNative(err)) {
		t.Fatalf("pause a member: %v", err)
	}
	h.g.die()
	if got := h.waitFor("m1", ""); got != 255 {
		t.Fatalf("member exit %d", got)
	}
	// the VM is gone: deleting the member doesn't ask it to leave
	if _, err := h.s.Delete(h.ctx, &taskAPI.DeleteRequest{ID: "m1"}); err != nil {
		t.Fatal(err)
	}
	if len(h.pod.left) != 0 {
		t.Fatalf("left %v", h.pod.left)
	}
}

func TestMemberGuest(t *testing.T) {
	g := newFakeGuest()
	calls := 0
	var leaveErr error = errBoom
	m := newMemberGuest(g, func(context.Context) error { calls++; return leaveErr })
	if m.Pid() != 4242 || m.OOM() != nil {
		t.Fatal("pid or oom")
	}
	if _, err := m.Stats(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.Kill() // the pod's VM stays
	if g.killed != 0 {
		t.Fatal("killed the VM")
	}
	if err := m.Resume(context.Background()); !errors.Is(err, errdefs.ErrNotImplemented) {
		t.Fatal(err)
	}
	if err := m.Resize(context.Background(), nil); !errors.Is(err, errdefs.ErrNotImplemented) {
		t.Fatal(err)
	}
	if err := m.Shutdown(context.Background()); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	select {
	case <-m.Done():
		t.Fatal("done after a failed leave")
	default:
	}
	leaveErr = nil
	if err := m.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.Shutdown(context.Background()); err != nil || calls != 2 {
		t.Fatal(err, calls)
	}
	select {
	case <-m.Done():
	case <-time.After(time.Second):
		t.Fatal("not done after leaving")
	}
	if c, err := m.Dial(context.Background()); err != nil {
		t.Fatal(err)
	} else {
		c.Close()
	}
}
