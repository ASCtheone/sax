package containers

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

func (f *fakeRuntime) Changes(_ context.Context, id string) ([]container.FilesystemChange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.changes, nil
}

func (f *fakeRuntime) Commit(_ context.Context, s CommitSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t := f.tasks[s.ID]; t != nil {
		f.pausedAtCommit = t.isPaused()
	}
	f.commits = append(f.commits, s)
	return "sha256:new", nil
}

func TestCommitContainer(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "web", container.Config{Image: "db", Cmd: []string{"sleep", "9"}, Env: []string{"X=1"}}, container.HostConfig{})
	if err := m.StartContainer(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	_, live, cancel, _ := m.SubscribeEvents(map[string][]string{"event": {"commit"}})
	defer cancel()

	got, err := m.CommitContainer(ctx, api.CommitOptions{Container: "web", Repo: "me/app", Tag: "v1", Author: "a", Comment: "c",
		Pause: true, Changes: []string{"ENV Y=2", `CMD ["run"]`}})
	if err != nil || got != "sha256:new" {
		t.Fatalf("commit = %q %v", got, err)
	}
	s := rt.commits[0]
	if s.ID != id || s.Ref != "docker.io/me/app:v1" || s.Author != "a" || s.Comment != "c" || s.CreatedBy != "sleep 9" {
		t.Fatalf("spec = %+v", s)
	}
	if !reflect.DeepEqual(s.Config.Cmd, []string{"run"}) || !slices.Contains(s.Config.Env, "X=1") || !slices.Contains(s.Config.Env, "Y=2") {
		t.Fatalf("config = %+v", s.Config)
	}
	if _, ok := s.Config.Volumes["/var/lib/db"]; !ok {
		t.Fatalf("image volumes lost: %v", s.Config.Volumes)
	}
	if !rt.pausedAtCommit || rt.tasks[id].isPaused() {
		t.Fatalf("paused during commit %v, after %v", rt.pausedAtCommit, rt.tasks[id].isPaused())
	}
	ev := <-live
	if ev.Action != events.ActionCommit || ev.Actor.Attributes["imageRef"] != "me/app:v1" || ev.Actor.Attributes["imageID"] != "sha256:new" {
		t.Fatalf("event = %+v", ev)
	}

	if _, err := m.CommitContainer(ctx, api.CommitOptions{Container: "web", Pause: false}); err != nil {
		t.Fatal(err)
	}
	if rt.pausedAtCommit || rt.commits[1].Ref != "" {
		t.Fatalf("pause=false paused %v, ref %q", rt.pausedAtCommit, rt.commits[1].Ref)
	}
}

func TestCommitContainerErrors(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	create(t, m, "web", container.Config{}, container.HostConfig{})
	tests := []struct {
		name string
		o    api.CommitOptions
		code int
	}{
		{"missing", api.CommitOptions{Container: "nope"}, 404},
		{"bad change", api.CommitOptions{Container: "web", Changes: []string{"RUN x"}}, 400},
		{"bad repo", api.CommitOptions{Container: "web", Repo: "UPPER"}, 400},
		{"digest repo", api.CommitOptions{Container: "web", Repo: "a@sha256:" + sixtyFour}, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := m.CommitContainer(ctx, tt.o); errs.Status(err) != tt.code {
				t.Fatalf("err = %v (%d)", err, errs.Status(err))
			}
		})
	}
	if len(rt.commits) != 0 {
		t.Fatalf("refused commits reached the runtime: %d", len(rt.commits))
	}
}

const sixtyFour = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestContainerChanges(t *testing.T) {
	rt := newFakeRuntime()
	rt.changes = []container.FilesystemChange{{Path: "/tmp", Kind: container.ChangeModify}, {Path: "/tmp/x", Kind: container.ChangeAdd}}
	m, _ := newTestManager(t, rt)
	create(t, m, "web", container.Config{}, container.HostConfig{})
	got, err := m.ContainerChanges(context.Background(), "web")
	if err != nil || !reflect.DeepEqual(got, rt.changes) {
		t.Fatalf("changes = %v %v", got, err)
	}
	if _, err := m.ContainerChanges(context.Background(), "nope"); !errs.IsNotFound(err) {
		t.Fatalf("missing = %v", err)
	}
}
