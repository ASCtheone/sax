package containers

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

func TestPauseUnpause(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "web", container.Config{}, container.HostConfig{})
	if err := m.PauseContainer(ctx, "web"); errs.Status(err) != 409 || !strings.Contains(err.Error(), "is not running") {
		t.Fatalf("pause created = %v", err)
	}
	if err := m.UnpauseContainer(ctx, "web"); errs.Status(err) != 409 {
		t.Fatalf("unpause created = %v", err)
	}
	if err := m.StartContainer(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := m.UnpauseContainer(ctx, "web"); errs.Status(err) != 409 || !strings.Contains(err.Error(), "is not paused") {
		t.Fatalf("unpause running = %v", err)
	}
	_, live, cancel, _ := m.SubscribeEvents(map[string][]string{"event": {"pause", "unpause"}})
	defer cancel()

	if err := m.PauseContainer(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if !rt.task(id).isPaused() {
		t.Fatal("task not paused")
	}
	if err := m.PauseContainer(ctx, "web"); errs.Status(err) != 409 || !strings.Contains(err.Error(), "already paused") {
		t.Fatalf("pause twice = %v", err)
	}
	insp, _ := m.InspectContainer(ctx, "web")
	if st := insp.State; st.Status != container.StatePaused || !st.Running || !st.Paused {
		t.Fatalf("inspect paused = %+v", st)
	}
	list, _ := m.ListContainers(ctx, api.ContainerListOptions{}) // docker ps without -a
	if len(list) != 1 || list[0].State != container.StatePaused || !strings.HasSuffix(list[0].Status, "(Paused)") {
		t.Fatalf("ps = %+v", list)
	}
	if filtered, _ := m.ListContainers(ctx, api.ContainerListOptions{Filters: map[string][]string{"status": {"paused"}}}); len(filtered) != 1 {
		t.Fatalf("status=paused = %d", len(filtered))
	}
	if _, err := m.CreateExec(ctx, "web", container.ExecCreateRequest{Cmd: []string{"ls"}}); errs.Status(err) != 409 || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("exec paused = %v", err)
	}
	if err := m.RemoveContainer(ctx, "web", api.RemoveOptions{}); errs.Status(err) != 409 || !strings.Contains(err.Error(), "unpaused first") {
		t.Fatalf("rm paused = %v", err)
	}

	if err := m.UnpauseContainer(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if insp, _ := m.InspectContainer(ctx, "web"); insp.State.Status != container.StateRunning || insp.State.Paused || rt.task(id).isPaused() {
		t.Fatalf("after unpause = %+v", insp.State)
	}
	for _, want := range []events.Action{events.ActionPause, events.ActionUnPause} {
		select {
		case ev := <-live:
			if ev.Action != want || ev.Actor.ID != id {
				t.Fatalf("event = %s %s, want %s", ev.Action, ev.Actor.ID, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("no %s event", want)
		}
	}
}

// A paused container is thawed right after its stop signal, as dockerd
// does, so it stops gracefully instead of waiting for SIGKILL.
func TestPausedStops(t *testing.T) {
	ctx := context.Background()
	for _, timeout := range []int{5, -1} { // -1 must not wait forever
		rt := newFakeRuntime()
		m, _ := newTestManager(t, rt)
		id := create(t, m, "web", container.Config{}, container.HostConfig{})
		_ = m.StartContainer(ctx, "web")
		_ = m.PauseContainer(ctx, "web")
		start := time.Now()
		if err := m.StopContainer(ctx, "web", api.StopOptions{Timeout: &timeout}); err != nil {
			t.Fatal(err)
		}
		insp, _ := m.InspectContainer(ctx, "web")
		if insp.State.Status != container.StateExited || insp.State.ExitCode != 143 || time.Since(start) > 2*time.Second {
			t.Fatalf("t=%d: stop paused = %+v after %v", timeout, insp.State, time.Since(start))
		}
		if resumes, last := rt.task(id).counts(); resumes != 1 || last != syscall.SIGTERM {
			t.Fatalf("t=%d: resumes=%d last=%v", timeout, resumes, last)
		}
	}
}

// docker kill thaws for the stop signal, or any signal when none is set;
// rm -f thaws after SIGKILL.
func TestPausedKillAndRemove(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "web", container.Config{}, container.HostConfig{})
	sid := create(t, m, "custom", container.Config{StopSignal: "SIGINT"}, container.HostConfig{})
	for _, ref := range []string{"web", "custom"} {
		_ = m.StartContainer(ctx, ref)
		_ = m.PauseContainer(ctx, ref)
		if err := m.KillContainer(ctx, ref, "HUP"); err != nil {
			t.Fatal(err)
		}
	}
	if insp, _ := m.InspectContainer(ctx, "web"); insp.State.Status != container.StateRunning || rt.task(id).isPaused() {
		t.Fatalf("kill -s HUP, no stop signal = %+v", insp.State)
	}
	if insp, _ := m.InspectContainer(ctx, "custom"); insp.State.Status != container.StatePaused || !rt.task(sid).isPaused() {
		t.Fatalf("kill -s HUP, stop signal INT = %+v", insp.State)
	}
	if err := m.AttachContainer(ctx, "custom", api.AttachOptions{Stream: true}, nil); errs.Status(err) != 409 {
		t.Fatalf("attach paused = %v", err)
	}
	if err := m.PauseContainer(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveContainer(ctx, "web", api.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.InspectContainer(ctx, id); !errs.IsNotFound(err) {
		t.Fatal("paused container not removed")
	}
	// the task ends while paused (killed from outside): exited, not paused
	rt.task(sid).exit(9)
	eventually(t, func() bool {
		insp, _ := m.InspectContainer(ctx, "custom")
		return insp.State.Status == container.StateExited && !insp.State.Paused
	})
}

func TestReconcileKeepsPaused(t *testing.T) {
	rt := newFakeRuntime()
	m, s := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "web", container.Config{}, container.HostConfig{})
	_ = m.StartContainer(ctx, "web")
	_ = m.PauseContainer(ctx, "web")
	rt.reattach[id] = rt.task(id) // the task outlives the engine
	m2 := NewManager(ctx, Deps{Store: s, Runtime: rt, Networks: m.nets, Ports: m.ports, Volumes: m.vols, Events: m.events})
	t.Cleanup(func() { settle(m2) })
	insp, err := m2.InspectContainer(ctx, "web")
	if err != nil || insp.State.Status != container.StatePaused {
		t.Fatalf("after reconcile = %+v %v", insp.State, err)
	}
	if err := m2.UnpauseContainer(ctx, "web"); err != nil {
		t.Fatal(err)
	}
}

func TestStatusTextPaused(t *testing.T) {
	now := time.Now()
	st := State{Status: container.StatePaused, StartedAt: now.Add(-3 * time.Minute)}
	if got := statusText(st, now); got != "Up 3 minutes (Paused)" {
		t.Fatalf("status = %q", got)
	}
}
