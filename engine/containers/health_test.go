package containers

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/ports"
)

func TestMergeAndValidateHealth(t *testing.T) {
	img := &container.HealthConfig{Test: []string{"CMD", "img"}, Interval: time.Second, Timeout: 2 * time.Second, StartPeriod: 3, StartInterval: 4, Retries: 5}
	if got := mergeHealth(nil, nil); got != nil {
		t.Fatalf("none = %+v", got)
	}
	if got := mergeHealth(img, nil); got == img || got.Test[1] != "img" || got.Retries != 5 {
		t.Fatalf("image only = %+v", got)
	}
	got := mergeHealth(img, &container.HealthConfig{Interval: 9 * time.Second})
	if got.Test[1] != "img" || got.Interval != 9*time.Second || got.Timeout != 2*time.Second || got.StartPeriod != 3 || got.StartInterval != 4 || got.Retries != 5 {
		t.Fatalf("merged = %+v", got)
	}
	if got := mergeHealth(img, &container.HealthConfig{Test: []string{"NONE"}}); probeCmd(container.Config{Healthcheck: got}) != nil {
		t.Fatal("NONE runs a probe")
	}
	for _, c := range []struct {
		hc *container.HealthConfig
		ok bool
	}{
		{nil, true},
		{&container.HealthConfig{Interval: time.Millisecond}, true},
		{&container.HealthConfig{Interval: time.Microsecond}, false},
		{&container.HealthConfig{Timeout: 1}, false},
		{&container.HealthConfig{StartPeriod: 1}, false},
		{&container.HealthConfig{StartInterval: 1}, false},
		{&container.HealthConfig{Retries: -1}, false},
	} {
		if err := validateHealth(c.hc); (err == nil) != c.ok || (err != nil && errs.Status(err) != 400) {
			t.Errorf("%+v = %v", c.hc, err)
		}
	}
}

func TestProbeCmd(t *testing.T) {
	for _, c := range []struct {
		test  []string
		shell []string
		want  string
	}{
		{nil, nil, ""},
		{[]string{"NONE"}, nil, ""},
		{[]string{"CMD"}, nil, ""},
		{[]string{"BOGUS", "x"}, nil, ""},
		{[]string{"CMD", "curl", "-f", "x"}, nil, "curl -f x"},
		{[]string{"CMD-SHELL", "curl -f x || exit 1"}, nil, "/bin/sh -c curl -f x || exit 1"},
		{[]string{"CMD-SHELL", "x"}, []string{"pwsh", "-c"}, "pwsh -c x"},
	} {
		cfg := container.Config{Shell: c.shell}
		if c.test != nil {
			cfg.Healthcheck = &container.HealthConfig{Test: c.test}
		}
		if got := strings.Join(probeCmd(cfg), " "); got != c.want {
			t.Errorf("%v = %q", c.test, got)
		}
	}
	if healthSuffix(nil) != "" || healthSuffix(&container.Health{Status: "bogus"}) != "" ||
		healthSuffix(&container.Health{Status: container.Starting}) != " (health: starting)" {
		t.Fatal("healthSuffix")
	}
	b := &cappedBuffer{max: 4}
	if n, _ := b.Write([]byte("abcdef")); n != 6 || b.String() != "abcd..." {
		t.Fatalf("capped = %q", b.String())
	}
}

// waitHealth waits for id's health to reach st.
func waitHealth(t *testing.T, s *Store, id string, st container.HealthStatus) *container.Health {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r, _ := s.Get(id); r.State.Health != nil && r.State.Health.Status == st {
			return r.State.Health
		}
		time.Sleep(5 * time.Millisecond)
	}
	r, _ := s.Get(id)
	t.Fatalf("health = %+v, want %s", r.State.Health, st)
	return nil
}

func TestHealthLifecycle(t *testing.T) {
	rt := newFakeRuntime()
	var code atomic.Int32
	rt.probe = func([]string) (int, bool) { return int(code.Load()), false }
	m, s := newTestManager(t, rt)
	ctx := context.Background()
	_, live, cancel, _ := m.SubscribeEvents(map[string][]string{"event": {"health_status"}})
	defer cancel()
	hc := &container.HealthConfig{Test: []string{"CMD", "check"}, Interval: 10 * time.Millisecond, Retries: 2}
	id := create(t, m, "hc", container.Config{Healthcheck: hc}, container.HostConfig{})
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Get(id); r.State.Health == nil || r.State.Health.Status != container.Starting {
		t.Fatalf("after start = %+v", r.State.Health)
	}
	h := waitHealth(t, s, id, container.Healthy)
	if h.Log[len(h.Log)-1].Output != "probe check" || h.Log[0].ExitCode != 0 {
		t.Fatalf("log = %+v", h.Log[0])
	}
	list, _ := m.ListContainers(ctx, api.ContainerListOptions{Filters: map[string][]string{"health": {"healthy"}}})
	if len(list) != 1 || !strings.HasSuffix(list[0].Status, "(healthy)") || list[0].Health.Status != container.Healthy {
		t.Fatalf("ps = %+v", list)
	}
	code.Store(1)
	h = waitHealth(t, s, id, container.Unhealthy)
	if h.FailingStreak < 2 || len(h.Log) > healthLogLen {
		t.Fatalf("unhealthy = %+v", h)
	}
	insp, _ := m.InspectContainer(ctx, id)
	if insp.State.Health == nil || insp.State.Health.Status != container.Unhealthy {
		t.Fatalf("inspect = %+v", insp.State.Health)
	}
	code.Store(0)
	waitHealth(t, s, id, container.Healthy)
	if err := m.StopContainer(ctx, id, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Get(id); r.State.Health.Status != container.Unhealthy {
		t.Fatalf("stopped health = %s", r.State.Health.Status)
	}
	got := actions(collect(live))
	want := "container health_status: healthy,container health_status: unhealthy,container health_status: healthy"
	if strings.Join(got, ",") != want {
		t.Fatalf("events = %v", got)
	}
	// a restart starts over, keeping the log
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Get(id); r.State.Health.Status != container.Starting || len(r.State.Health.Log) == 0 {
		t.Fatalf("restarted health = %+v", r.State.Health)
	}
	if _, err := m.ListContainers(ctx, api.ContainerListOptions{Filters: map[string][]string{"health": {"sick"}}}); errs.Status(err) != 400 {
		t.Fatalf("bad health filter = %v", err)
	}
	if err := m.StopContainer(ctx, id, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestHealthStartPeriodAndTimeout(t *testing.T) {
	rt := newFakeRuntime()
	var hang atomic.Bool
	rt.probe = func([]string) (int, bool) { return 1, hang.Load() }
	m, s := newTestManager(t, rt)
	ctx := context.Background()
	// failures in the start period do not count
	hc := &container.HealthConfig{Test: []string{"CMD", "x"}, Interval: 10 * time.Millisecond, StartInterval: 10 * time.Millisecond,
		StartPeriod: time.Hour, Retries: 1}
	id := create(t, m, "slow", container.Config{Healthcheck: hc}, container.HostConfig{})
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if r, _ := s.Get(id); r.State.Health.Status != container.Starting || r.State.Health.FailingStreak != 0 || len(r.State.Health.Log) == 0 {
		t.Fatalf("in start period = %+v", r.State.Health)
	}
	if err := m.StopContainer(ctx, id, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	// a probe that outlasts its timeout fails with -1
	hang.Store(true)
	hc2 := &container.HealthConfig{Test: []string{"CMD", "x"}, Interval: 10 * time.Millisecond, Timeout: 20 * time.Millisecond, Retries: 1}
	id2 := create(t, m, "hangs", container.Config{Healthcheck: hc2}, container.HostConfig{})
	if err := m.StartContainer(ctx, id2); err != nil {
		t.Fatal(err)
	}
	h := waitHealth(t, s, id2, container.Unhealthy)
	if last := h.Log[len(h.Log)-1]; last.ExitCode != -1 || !strings.Contains(last.Output, "exceeded timeout") {
		t.Fatalf("timeout result = %+v", last)
	}
	if err := m.StopContainer(ctx, id2, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestHealthFromImageAndExecError(t *testing.T) {
	rt := newFakeRuntime()
	rt.probe = func(args []string) (int, bool) { return 0, false }
	m, s := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "img", container.Config{Image: "checked"}, container.HostConfig{})
	r, _ := s.Get(id)
	if got := strings.Join(probeCmd(r.Config), " "); got != "/bin/bash -c check" || r.Config.Healthcheck.Retries != 5 {
		t.Fatalf("from image = %q %+v", got, r.Config.Healthcheck)
	}
	if _, err := m.CreateContainer(ctx, api.CreateOptions{Req: container.CreateRequest{
		Config: &container.Config{Image: "alpine", Healthcheck: &container.HealthConfig{Retries: -1}}, HostConfig: &container.HostConfig{}}}); errs.Status(err) != 400 {
		t.Fatalf("bad health = %v", err)
	}
	// a probe that cannot run fails with -1 and the error
	res := m.probe(ctx, Record{ID: id, Config: container.Config{}}, []string{"nope"}, time.Second)
	if res.ExitCode != -1 || !strings.Contains(res.Output, "not found") {
		t.Fatalf("exec error = %+v", res)
	}
	// without a check, ps filters it as none and inspect has no health
	plain := create(t, m, "plain", container.Config{}, container.HostConfig{})
	if err := m.StartContainer(ctx, plain); err != nil {
		t.Fatal(err)
	}
	list, _ := m.ListContainers(ctx, api.ContainerListOptions{Filters: map[string][]string{"health": {"none"}}})
	if len(list) != 1 || list[0].Health != nil || strings.Contains(list[0].Status, "health") {
		t.Fatalf("none = %+v", list)
	}
	if err := m.StopContainer(ctx, plain, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestHealthOnAdopt(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("h", 64)
	r := rec(id, "adopted", time.Now())
	r.Config.Healthcheck = &container.HealthConfig{Test: []string{"CMD", "x"}, Interval: time.Hour}
	r.State = State{Status: container.StateRunning, Pid: 7, StartedAt: time.Now()}
	if err := s.Add(r); err != nil {
		t.Fatal(err)
	}
	rt := newFakeRuntime()
	alive := &fakeTask{pid: 7, exited: make(chan Exit, 1)}
	rt.reattach[id] = alive
	m := NewManager(context.Background(), Deps{Store: s, Runtime: rt, Networks: testNets(t), Ports: ports.NewWithListen(ports.Loopback), Volumes: testVols(t)})
	if got, _ := s.Get(id); got.State.Health == nil || got.State.Health.Status != container.Starting {
		t.Fatalf("adopted health = %+v", got.State.Health)
	}
	alive.exit(0)
	waitFor(t, m, id, container.WaitConditionNotRunning)
	if got, _ := s.Get(id); got.State.Health.Status != container.Unhealthy {
		t.Fatalf("exited health = %+v", got.State.Health)
	}
}
