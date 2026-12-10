package containers

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/events"
	"github.com/asc/sax/engine/ports"
)

func policy(name string, n int) container.HostConfig {
	return container.HostConfig{RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyMode(name), MaximumRetryCount: n}}
}

// nextTask waits for id to run a task other than prev.
func nextTask(t *testing.T, m *Manager, rt *fakeRuntime, id string, prev *fakeTask) *fakeTask {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if tk := rt.task(id); tk != nil && tk != prev && m.isRunning(id) {
			return tk
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no restart")
	return nil
}

// waitStatus waits for id to reach st.
func waitStatus(t *testing.T, s *Store, id string, st container.ContainerState) Record {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r, err := s.Get(id); err == nil && r.State.Status == st {
			return r
		}
		time.Sleep(5 * time.Millisecond)
	}
	r, _ := s.Get(id)
	t.Fatalf("%s is %s, want %s", id[:12], r.State.Status, st)
	return r
}

// stays checks that id does not run again for a while.
func stays(t *testing.T, m *Manager, id string) {
	t.Helper()
	time.Sleep(3 * restartBackoffMin)
	if m.isRunning(id) {
		t.Fatal("restarted")
	}
}

func TestRestartOnFailureLimit(t *testing.T) {
	rt := newFakeRuntime()
	m, s := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "flaky", container.Config{}, policy("on-failure", 2))
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	tk := rt.task(id)
	for i := 0; i < 2; i++ {
		tk.exit(1)
		tk = nextTask(t, m, rt, id, tk)
	}
	tk.exit(1)
	r := waitStatus(t, s, id, container.StateExited)
	stays(t, m, id)
	if r.RestartCount != 2 || r.State.ExitCode != 1 {
		t.Fatalf("after the limit: %+v count %d", r.State, r.RestartCount)
	}
	// a clean exit is not a failure
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Get(id); r.RestartCount != 0 {
		t.Fatalf("user start kept count %d", r.RestartCount)
	}
	rt.task(id).exit(0)
	waitStatus(t, s, id, container.StateExited)
	stays(t, m, id)
}

func TestRestartAlwaysAndManualStop(t *testing.T) {
	rt := newFakeRuntime()
	m, s := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "svc", container.Config{}, policy("always", 0))
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	tk := rt.task(id)
	tk.exit(0)
	tk = nextTask(t, m, rt, id, tk)
	if r, _ := s.Get(id); r.RestartCount != 1 {
		t.Fatalf("count = %d", r.RestartCount)
	}
	if err := m.StopContainer(ctx, id, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	r := waitStatus(t, s, id, container.StateExited)
	stays(t, m, id)
	if !r.ManualStop {
		t.Fatal("stop not recorded")
	}
	// kill is a manual stop too
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Get(id); r.ManualStop {
		t.Fatal("start kept the manual stop")
	}
	if err := m.KillContainer(ctx, id, "KILL"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s, id, container.StateExited)
	stays(t, m, id)
	// restart runs it again, and its exits restart again
	if err := m.RestartContainer(ctx, id, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	tk = rt.task(id)
	tk.exit(3)
	nextTask(t, m, rt, id, tk)
}

func TestStopWhileRestarting(t *testing.T) {
	rt := newFakeRuntime()
	m, s := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "loop", container.Config{}, policy("unless-stopped", 0))
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.backoff[id] = 30 * time.Second // the next delay is a minute
	m.mu.Unlock()
	_, live, cancel, _ := m.SubscribeEvents(map[string][]string{"type": {"container"}})
	defer cancel()
	rt.task(id).exit(1)
	select { // compose inspects on die: it must already read restarting
	case msg := <-live:
		if r, _ := s.Get(id); msg.Action != "die" || r.State.Status != container.StateRestarting {
			t.Fatalf("on %s the container is %s", msg.Action, r.State.Status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no die")
	}
	if c, _ := m.ListContainers(ctx, api.ContainerListOptions{All: true}); len(c) != 1 || !strings.HasPrefix(c[0].Status, "Restarting (1)") {
		t.Fatalf("ps = %+v", c)
	}
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{}); errs.Status(err) != 409 {
		t.Fatalf("remove restarting = %v", err)
	}
	if err := m.StopContainer(ctx, id, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := actions(collect(live)); strings.Join(got, ",") != "container kill,container die,container stop" {
		t.Fatalf("stop while restarting published %v", got)
	}
	r, _ := s.Get(id)
	if r.State.Status != container.StateExited || !r.ManualStop || m.cancelRestart(id) {
		t.Fatalf("after stop: %+v manual %v", r.State, r.ManualStop)
	}
	if err := m.StopContainer(ctx, id, api.StopOptions{}); !errs.IsNotModified(err) {
		t.Fatalf("second stop = %v", err)
	}
	// kill and forced remove of a restarting container
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.backoff[id] = 30 * time.Second
	m.mu.Unlock()
	rt.task(id).exit(1)
	waitStatus(t, s, id, container.StateRestarting)
	if err := m.KillContainer(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s, id, container.StateExited)
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	rt.task(id).exit(1)
	waitStatus(t, s, id, container.StateRestarting)
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	pending := len(m.restarts) + len(m.backoff)
	m.mu.Unlock()
	if pending != 0 {
		t.Fatal("restart state outlived the container")
	}
}

func TestRestartBackoff(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	id := create(t, m, "b", container.Config{}, policy("always", 0))
	delay := func(ran time.Duration) time.Duration {
		m.scheduleRestart(id, ran)
		m.cancelRestart(id)
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.backoff[id]
	}
	for i, want := range []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond} {
		if got := delay(time.Second); got != want {
			t.Fatalf("delay %d = %v", i, got)
		}
	}
	if got := delay(restartBackoffReset); got != restartBackoffMin {
		t.Fatalf("after a long run = %v", got)
	}
	m.mu.Lock()
	m.backoff[id] = 50 * time.Second
	m.mu.Unlock()
	if got := delay(0); got != restartBackoffMax {
		t.Fatalf("cap = %v", got)
	}
}

func TestRestartOnBoot(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, pol string
		st        container.ContainerState
		manual    bool
		want      bool
	}{
		{"always-stopped", "always", container.StateExited, true, true},
		{"unless-clean", "unless-stopped", container.StateExited, false, true},
		{"unless-stopped", "unless-stopped", container.StateExited, true, false},
		{"lost-onfail", "on-failure", container.StateRunning, false, true},
		{"lost-none", "no", container.StateRunning, false, false},
		{"exited-onfail", "on-failure", container.StateExited, false, false},
		{"failed-onfail", "on-failure", container.StateExited, false, true},
		{"mid-backoff", "always", container.StateRestarting, false, true},
	}
	for i, c := range cases {
		r := rec(strings.Repeat(string(rune('a'+i)), 64), c.name, time.Now())
		r.HostConfig = policy(c.pol, 0)
		r.State.Status, r.ManualStop = c.st, c.manual
		if c.name == "failed-onfail" {
			r.State.ExitCode = 1
		}
		if err := s.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	m := NewManager(context.Background(), Deps{Store: s, Runtime: newFakeRuntime(), Networks: testNets(t), Ports: ports.NewWithListen(ports.Loopback), Volumes: testVols(t), Events: events.New()})
	t.Cleanup(func() {
		for _, c := range cases {
			_ = m.StopContainer(context.Background(), c.name, api.StopOptions{})
		}
		settle(m)
	})
	for _, c := range cases {
		r, _ := s.Get(c.name)
		if got := m.isRunning(r.ID); got != c.want {
			t.Errorf("%s running = %v, want %v", c.name, got, c.want)
		}
		if c.want && r.ManualStop {
			t.Errorf("%s kept its manual stop", c.name)
		}
	}
}

func TestFailedStartNotRestarted(t *testing.T) {
	rt := newFakeRuntime()
	m, s := newTestManager(t, rt)
	id := create(t, m, "busy", container.Config{}, policy("always", 0))
	rt.startErr = errs.Conflict("port is already allocated")
	if err := m.StartContainer(context.Background(), id); err == nil {
		t.Fatal("start succeeded")
	}
	stays(t, m, id)
	r, _ := s.Get(id)
	m.mu.Lock()
	pending := len(m.restarts)
	m.mu.Unlock()
	if r.State.Status == container.StateRestarting || pending != 0 {
		t.Fatalf("failed start scheduled a restart: %s", r.State.Status)
	}
	if err := m.RemoveContainer(context.Background(), id, api.RemoveOptions{}); err != nil {
		t.Fatalf("rm = %v", err)
	}
}

func TestRestartRaces(t *testing.T) {
	rt := newFakeRuntime()
	m, s := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "race", container.Config{}, policy("always", 0))
	setState := func(st container.ContainerState, manual bool) {
		if _, err := s.Update(id, func(r Record) Record { r.State.Status, r.ManualStop = st, manual; return r }); err != nil {
			t.Fatal(err)
		}
	}
	// a stop marked after the exit was recorded restarting: no restart
	setState(container.StateRestarting, true)
	m.scheduleRestart(id, 0)
	stays(t, m, id)
	if r, _ := s.Get(id); r.State.Status != container.StateExited || r.RestartCount != 0 {
		t.Fatalf("after a raced stop: %s count %d", r.State.Status, r.RestartCount)
	}
	// settleStopped ends such a restart at once
	setState(container.StateRestarting, true)
	m.scheduleRestart(id, 0)
	m.settleStopped(id)
	if r, _ := s.Get(id); r.State.Status != container.StateExited || m.cancelRestart(id) {
		t.Fatalf("settle left %s", r.State.Status)
	}
	// a timer that fired late does nothing
	setState(container.StateRestarting, false)
	m.restartNow(id, &pendingRestart{})
	if m.isRunning(id) {
		t.Fatal("stale timer started the container")
	}
	// rm -f of a running container leaves no restart behind
	setState(container.StateExited, false)
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * restartBackoffMin)
	m.mu.Lock()
	left := len(m.restarts) + len(m.backoff)
	m.mu.Unlock()
	if left != 0 {
		t.Fatal("rm -f left restart state")
	}
	m.scheduleRestart(id, 0) // gone: nothing scheduled
	if m.cancelRestart(id) {
		t.Fatal("scheduled a removed container")
	}
}
