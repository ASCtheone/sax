package containers

import (
	"context"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// collect gathers events from live until the stream is quiet.
func collect(live <-chan events.Message) []events.Message {
	var out []events.Message
	for {
		select {
		case m := <-live:
			out = append(out, m)
		case <-time.After(300 * time.Millisecond):
			return out
		}
	}
}

func actions(msgs []events.Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = string(m.Type) + " " + string(m.Action)
	}
	return out
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

func TestContainerEvents(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	_, live, cancel, err := m.SubscribeEvents(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if _, err := m.VolumeCreate(ctx, volume.CreateRequest{Name: "data"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.VolumeCreate(ctx, volume.CreateRequest{Name: "data"}); err != nil { // exists: no event
		t.Fatal(err)
	}
	if _, err := m.NetworkCreate(ctx, network.CreateRequest{Name: "app"}); err != nil {
		t.Fatal(err)
	}
	id := create(t, m, "web", container.Config{Labels: map[string]string{"com.example": "x"}},
		container.HostConfig{NetworkMode: "app", Binds: []string{"data:/data"}})
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	ex, err := m.CreateExec(ctx, id, container.ExecCreateRequest{Cmd: []string{"ls", "-l"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.StartExec(ctx, ex.ID, api.ExecStartOptions{Detach: true}, nil); err != nil {
		t.Fatal(err)
	}
	rt.lastExec.exit(2)
	for i := 0; i < 200; i++ { // exec_die comes from the exec's own goroutine
		if insp, _ := m.InspectExec(ctx, ex.ID); !insp.Running && insp.ExitCode != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if err := m.RenameContainer(ctx, id, "web2"); err != nil {
		t.Fatal(err)
	}
	if err := m.StopContainer(ctx, id, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.VolumeRemove(ctx, "data", false); err != nil {
		t.Fatal(err)
	}
	if err := m.NetworkRemove(ctx, "app"); err != nil {
		t.Fatal(err)
	}
	msgs := collect(live)
	got := actions(msgs)
	order := []string{"volume create", "network create", "container create", "network connect", "container start",
		"volume mount", "container exec_create: ls -l", "container exec_start: ls -l", "container exec_die",
		"container rename", "container kill", "network disconnect", "container die", "container stop",
		"container destroy", "volume destroy", "network destroy"}
	last := -1
	for _, want := range order {
		i := indexOf(got, want)
		if i < 0 || i < last {
			t.Fatalf("%q missing or out of order in %v", want, got)
		}
		last = i
	}
	if n := len(got); n != len(order)+1 { // + volume unmount
		t.Fatalf("got %d events: %v", n, got)
	}
	for _, msg := range msgs {
		a := msg.Actor.Attributes
		switch msg.Action {
		case events.ActionCreate:
			if msg.Type == events.ContainerEventType && (a["name"] != "web" || a["image"] != "alpine" || a["com.example"] != "x") {
				t.Fatalf("create attrs = %v", a)
			}
		case events.ActionDie:
			if a["exitCode"] != "143" {
				t.Fatalf("die attrs = %v", a)
			}
		case events.ActionExecDie:
			if a["exitCode"] != "2" || a["execID"] != ex.ID {
				t.Fatalf("exec_die attrs = %v", a)
			}
		case events.ActionRename:
			if a["name"] != "web2" || a["oldName"] != "/web" {
				t.Fatalf("rename attrs = %v", a)
			}
		case events.ActionKill:
			if a["signal"] != "15" {
				t.Fatalf("kill attrs = %v", a)
			}
		case events.ActionMount:
			if a["container"] != id || a["destination"] != "/data" || a["read/write"] != "true" {
				t.Fatalf("mount attrs = %v", a)
			}
		}
	}
	if _, _, _, err := m.SubscribeEvents(map[string][]string{"bogus": {"x"}}); errs.Status(err) != 400 {
		t.Fatalf("bad filter = %v", err)
	}
	// a manager without a bus serves an empty stream
	bare := &Manager{}
	if past, ch, stop, err := bare.SubscribeEvents(nil); err != nil || past != nil || ch == nil {
		t.Fatalf("no bus = %v %v", past, err)
	} else {
		stop()
	}
}

// rm -f of a running container publishes kill (SIGKILL) before die, as
// dockerd does: sax cm monitor tells a user's removal from a crash by it.
func TestForceRemoveEvents(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	_, live, cancel, err := m.SubscribeEvents(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	id := create(t, m, "web", container.Config{}, container.HostConfig{})
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	msgs := collect(live)
	got := actions(msgs)
	kill, die, destroy := indexOf(got, "container kill"), indexOf(got, "container die"), indexOf(got, "container destroy")
	if kill < 0 || die < kill || destroy < die {
		t.Fatalf("events %v", got)
	}
	if s := msgs[kill].Actor.Attributes["signal"]; s != "9" {
		t.Fatalf("kill signal %q", s)
	}
}

func TestStartFailedAndPruneEvents(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	_, live, cancel, _ := m.SubscribeEvents(map[string][]string{"event": {"die", "prune", "attach"}})
	defer cancel()
	id := create(t, m, "bad", container.Config{}, container.HostConfig{})
	rt.startErr = errs.NotFound("exec: \"nope\": executable file not found in $PATH")
	_ = m.StartContainer(ctx, id)
	if _, err := m.VolumePrune(ctx, nil); err != nil {
		t.Fatal(err)
	}
	got := actions(collect(live))
	if len(got) != 2 || got[0] != "container die" || got[1] != "volume prune" {
		t.Fatalf("events = %v", got)
	}
}
