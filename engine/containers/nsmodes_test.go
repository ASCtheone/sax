package containers

import (
	"context"
	"strconv"
	"testing"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

func (f *fakeRuntime) SetPIDNamespace(_ context.Context, id, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pidNS == nil {
		f.pidNS = map[string]string{}
	}
	f.pidNS[id] = path
	return nil
}

func TestNamespaceModes(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	host := create(t, m, "host", container.Config{}, container.HostConfig{PidMode: "host", CgroupnsMode: "host"})
	if s := rt.specs[host]; !s.HostPID || !s.HostCgroupns {
		t.Fatalf("host spec = %+v", s)
	}
	priv := create(t, m, "priv", container.Config{}, container.HostConfig{})
	if s := rt.specs[priv]; s.HostPID || s.HostCgroupns {
		t.Fatalf("default spec = %+v", s)
	}
	for _, hc := range []container.HostConfig{{PidMode: "bogus"}, {CgroupnsMode: "bogus"}} {
		_, err := m.CreateContainer(ctx, api.CreateOptions{Req: container.CreateRequest{Config: &container.Config{Image: "alpine"}, HostConfig: &hc}})
		if errs.Status(err) != 400 {
			t.Fatalf("%+v: %v", hc, err)
		}
	}
	_, err := m.CreateContainer(ctx, api.CreateOptions{Req: container.CreateRequest{Config: &container.Config{Image: "alpine"},
		HostConfig: &container.HostConfig{PidMode: "container:nope"}}})
	if !errs.IsNotFound(err) {
		t.Fatalf("missing target = %v", err)
	}

	joiner := create(t, m, "joiner", container.Config{}, container.HostConfig{PidMode: "container:priv"})
	if err := m.StartContainer(ctx, joiner); errs.Status(err) != 409 {
		t.Fatalf("target not running = %v", err)
	}
	if err := m.StartContainer(ctx, priv); err != nil {
		t.Fatal(err)
	}
	if err := m.StartContainer(ctx, joiner); err != nil {
		t.Fatal(err)
	}
	want := "/proc/" + strconv.Itoa(rt.tasks[priv].Pid()) + "/ns/pid"
	if got := rt.pidNS[joiner]; got != want {
		t.Fatalf("pid ns = %q, want %q", got, want)
	}
	// the target dies while the joiner starts: the joiner must not run
	if err := m.StopContainer(ctx, joiner, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	released := false
	m.pinPID = func(int) (func() bool, func(), error) {
		return func() bool { return false }, func() { released = true }, nil
	}
	if err := m.StartContainer(ctx, joiner); errs.Status(err) != 409 {
		t.Fatalf("target died mid-start = %v", err)
	}
	if m.isRunning(joiner) || !released {
		t.Fatalf("running=%v released=%v", m.isRunning(joiner), released)
	}
}

func TestBootOrderJoinersLast(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime())
	tgt := create(t, m, "tgt", container.Config{}, container.HostConfig{})
	pj := create(t, m, "pj", container.Config{}, container.HostConfig{PidMode: "container:tgt"})
	nj := create(t, m, "nj", container.Config{}, container.HostConfig{NetworkMode: "container:tgt"})
	other := create(t, m, "other", container.Config{}, container.HostConfig{})
	got := m.bootOrder([]string{pj, nj, tgt, other})
	if got[0] != tgt || got[1] != other || got[2] != pj || got[3] != nj {
		t.Fatalf("order = %v", got)
	}
}
