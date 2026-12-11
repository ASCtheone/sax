//go:build integration

package containerd

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/containers"
	"github.com/asc/sax/engine/ports"
)

// docker diff on a running container, then docker commit and a container
// from the new image that sees the change.
func TestDiffCommit(t *testing.T) {
	ctx := context.Background()
	b := ctrBackend(t)
	store, err := containers.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := containers.NewManager(ctx, containers.Deps{Store: store, Runtime: b.Runtime(), Networks: sharedNets(t), Ports: ports.New(), Volumes: itVols(t)})
	id := newCtr(t, m, "it-diff", "sh", "-c", "mkdir /tmp/d && echo x > /tmp/d/f && rm /etc/motd && sleep 300")
	t.Cleanup(func() { _ = m.RemoveContainer(context.Background(), id, api.RemoveOptions{Force: true}) })
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	var shown []string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		cs, err := m.ContainerChanges(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		shown = shown[:0]
		for _, c := range cs {
			shown = append(shown, "CAD"[c.Kind:c.Kind+1]+" "+c.Path)
		}
		if slices.Contains(shown, "A /tmp/d/f") && slices.Contains(shown, "D /etc/motd") {
			break
		}
	}
	for _, want := range []string{"C /tmp", "A /tmp/d", "A /tmp/d/f", "C /etc", "D /etc/motd"} {
		if !slices.Contains(shown, want) {
			t.Fatalf("diff %q lacks %q", shown, want)
		}
	}
	for _, init := range []string{"/etc/hosts", "/etc/resolv.conf", "/etc/hostname", "/.dockerenv", "/proc", "/dev"} {
		for _, s := range shown {
			if strings.HasSuffix(s, " "+init) {
				t.Fatalf("diff shows the init layer: %q", shown)
			}
		}
	}

	imgID, err := m.CommitContainer(ctx, api.CommitOptions{Container: id, Repo: "sax-it-commit", Tag: "v1", Pause: true,
		Changes: []string{`CMD ["cat", "/tmp/d/f"]`, "ENV FROM_COMMIT=1"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = b.RemoveImage(context.Background(), "sax-it-commit:v1", true) })
	if !strings.HasPrefix(imgID, "sha256:") {
		t.Fatalf("image id %q", imgID)
	}
	if insp, _ := m.InspectContainer(ctx, id); !insp.State.Running || insp.State.Paused {
		t.Fatalf("commit left the container %+v", insp.State)
	}
	resp, err := m.CreateContainer(ctx, api.CreateOptions{Name: "it-from-commit", Req: container.CreateRequest{
		Config: &container.Config{Image: "sax-it-commit:v1"}, HostConfig: &container.HostConfig{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.RemoveContainer(context.Background(), resp.ID, api.RemoveOptions{Force: true}) })
	ch, _ := m.WaitContainer(ctx, resp.ID, container.WaitConditionNextExit)
	if err := m.StartContainer(ctx, resp.ID); err != nil {
		t.Fatal(err)
	}
	if code := waitCode(t, ch); code != 0 {
		t.Fatalf("exit %d", code)
	}
	ls, err := m.ContainerLogs(ctx, resp.ID, api.LogsOptions{Stdout: true, Tail: -1})
	if err != nil || len(ls.Entries) != 1 || strings.TrimSpace(string(ls.Entries[0].Line)) != "x" {
		t.Fatalf("logs %+v %v", ls.Entries, err)
	}
	insp, _ := m.InspectContainer(ctx, resp.ID)
	if !slices.Contains(insp.Config.Env, "FROM_COMMIT=1") {
		t.Fatalf("env %v", insp.Config.Env)
	}
	if cs, _ := m.ContainerChanges(ctx, resp.ID); len(cs) != 0 {
		t.Fatalf("a fresh container from the commit has changes: %v", cs)
	}
}
