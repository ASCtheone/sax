package containers

import (
	"context"
	"testing"

	"github.com/moby/moby/api/types/container"
)

// A container the kernel OOM-killed reports it in inspect and with an
// oom event before die, as dockerd's; starting it again clears it.
func TestOOMKilled(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "hog", container.Config{}, container.HostConfig{Resources: container.Resources{Memory: 16 << 20}})
	_, live, cancel, _ := m.SubscribeEvents(map[string][]string{"event": {"oom", "die"}})
	defer cancel()
	_ = m.StartContainer(ctx, "hog")
	rt.task(id).exitWith(Exit{Code: 137, OOMKilled: true})
	waitFor(t, m, id, container.WaitConditionNotRunning)
	insp, err := m.InspectContainer(ctx, "hog")
	if err != nil || !insp.State.OOMKilled || insp.State.ExitCode != 137 {
		t.Fatalf("state = %+v %v", insp.State, err)
	}
	evs := collect(live)
	if len(evs) != 2 || evs[0].Action != "oom" || evs[1].Action != "die" {
		t.Fatalf("events = %+v", evs)
	}
	_ = m.StartContainer(ctx, "hog")
	if insp, _ = m.InspectContainer(ctx, "hog"); insp.State.OOMKilled {
		t.Fatal("OOMKilled survived a start")
	}
}
