//go:build integration

package containerd

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/containers"
)

func ctrBackend(t *testing.T) *Backend {
	t.Helper()
	addr := os.Getenv("SAX_CONTAINERD_ADDRESS")
	if addr == "" {
		addr = "/run/containerd/containerd.sock"
	}
	b, err := New(addr, "sax-it-containers")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	if err := b.PullImage(context.Background(), api.PullOptions{Ref: "alpine:3.22"}, func(jsonstream.Message) {}); err != nil {
		t.Fatal(err)
	}
	return b
}

func newCtr(t *testing.T, m *containers.Manager, name string, cmd ...string) string {
	t.Helper()
	resp, err := m.CreateContainer(context.Background(), api.CreateOptions{Name: name, Req: container.CreateRequest{
		Config: &container.Config{Image: "alpine:3.22", Cmd: cmd}, HostConfig: &container.HostConfig{}}})
	if err != nil {
		t.Fatal(err)
	}
	return resp.ID
}

func waitCode(t *testing.T, ch <-chan container.WaitResponse) int64 {
	t.Helper()
	select {
	case r := <-ch:
		return r.StatusCode
	case <-time.After(30 * time.Second):
		t.Fatal("wait timed out")
	}
	return -1
}

// create, start, exit code, logs, stop by SIGKILL, rm.
func TestContainerLifecycle(t *testing.T) {
	ctx := context.Background()
	b := ctrBackend(t)
	store, err := containers.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := containers.NewManager(ctx, store, b.Runtime())

	id := newCtr(t, m, "it-exit", "sh", "-c", "echo out; echo err >&2; exit 7")
	ch, _ := m.WaitContainer(ctx, id, container.WaitConditionNextExit)
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if code := waitCode(t, ch); code != 7 {
		t.Fatalf("exit = %d", code)
	}
	_, entries, err := m.ContainerLogs(ctx, id, api.LogsOptions{Stdout: true, Stderr: true, Tail: -1})
	if err != nil || len(entries) != 2 {
		t.Fatalf("logs = %+v %v", entries, err)
	}
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}

	sleeper := newCtr(t, m, "it-sleep", "sleep", "300")
	if err := m.StartContainer(ctx, sleeper); err != nil {
		t.Fatal(err)
	}
	insp, _ := m.InspectContainer(ctx, sleeper)
	if !insp.State.Running || insp.State.Pid == 0 {
		t.Fatalf("not running: %+v", insp.State)
	}
	one := 1
	if err := m.StopContainer(ctx, sleeper, api.StopOptions{Timeout: &one}); err != nil {
		t.Fatal(err)
	}
	if insp, _ := m.InspectContainer(ctx, sleeper); insp.State.ExitCode != 137 {
		t.Fatalf("pid 1 sleep ignores TERM, so stop must kill: %+v", insp.State)
	}
	if err := m.RemoveContainer(ctx, sleeper, api.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}

	if _, err := m.CreateContainer(ctx, api.CreateOptions{Req: container.CreateRequest{
		Config: &container.Config{Image: "alpine:3.22", Cmd: []string{"no-such-binary"}}, HostConfig: &container.HostConfig{}}}); err != nil {
		t.Fatal(err)
	}
	list, _ := m.ListContainers(ctx, api.ContainerListOptions{All: true})
	if err := m.StartContainer(ctx, list[0].ID); err == nil || !strings.Contains(err.Error(), "executable file not found") {
		t.Fatalf("missing binary start = %v", err)
	}
	if _, err := m.PruneContainers(ctx, nil); err != nil {
		t.Fatal(err)
	}
}

// A second manager on the same store (an engine restart) adopts the task.
func TestReattachAfterRestart(t *testing.T) {
	ctx := context.Background()
	b := ctrBackend(t)
	dir := t.TempDir()
	store, _ := containers.OpenStore(dir)
	first := containers.NewManager(ctx, store, b.Runtime())
	id := newCtr(t, first, "it-survivor", "sh", "-c", "trap 'exit 5' TERM; while true; do sleep 0.1; done")
	if err := first.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	store2, _ := containers.OpenStore(dir)
	second := containers.NewManager(ctx, store2, b.Runtime())
	insp, err := second.InspectContainer(ctx, id)
	if err != nil || !insp.State.Running {
		t.Fatalf("after restart = %+v %v", insp.State, err)
	}
	ch, _ := second.WaitContainer(ctx, id, container.WaitConditionNextExit)
	if err := second.StopContainer(ctx, id, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if code := waitCode(t, ch); code != 5 {
		t.Fatalf("exit after reattach = %d", code)
	}
	if err := second.RemoveContainer(ctx, id, api.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
}
