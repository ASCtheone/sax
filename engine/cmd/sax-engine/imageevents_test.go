package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/jsonstream"

	"github.com/asc/sax/engine/api"
)

type fakeOps struct{ fail bool }

func (f fakeOps) err() error {
	if f.fail {
		return errors.New("boom")
	}
	return nil
}
func (f fakeOps) PullImage(context.Context, api.PullOptions, func(jsonstream.Message)) error {
	return f.err()
}
func (f fakeOps) PushImage(context.Context, api.PushOptions, func(jsonstream.Message)) error {
	return f.err()
}
func (f fakeOps) TagImage(context.Context, string, string, string) error { return f.err() }
func (f fakeOps) InspectImage(context.Context, string) (image.InspectResponse, error) {
	return image.InspectResponse{ID: "sha256:abc"}, nil
}
func (f fakeOps) RemoveImage(context.Context, string, bool) ([]image.DeleteResponse, error) {
	return []image.DeleteResponse{{Untagged: "app:v1"}, {Deleted: "sha256:abc"}}, f.err()
}
func (f fakeOps) PruneImages(context.Context, api.PruneOptions) (image.PruneReport, error) {
	return image.PruneReport{ImagesDeleted: []image.DeleteResponse{{Deleted: "sha256:def"}}, SpaceReclaimed: 42}, f.err()
}
func (f fakeOps) LoadImages(_ context.Context, _ io.Reader, send func(jsonstream.Message)) error {
	send(jsonstream.Message{Stream: "Loaded image: app:v2\n"})
	send(jsonstream.Message{Stream: "Loaded image ID: sha256:abc\n"})
	return f.err()
}
func (f fakeOps) ExportImages(context.Context, []string, io.Writer) error { return f.err() }

type recorder []string

func (r *recorder) Publish(typ events.Type, action events.Action, id string, attrs map[string]string) {
	*r = append(*r, string(typ)+" "+string(action)+" "+id+" "+attrs["name"]+attrs["reclaimed"])
}

func TestImageEvents(t *testing.T) {
	ctx := context.Background()
	nop := func(jsonstream.Message) {}
	run := func(b imageBackend) {
		_ = b.PullImage(ctx, api.PullOptions{Ref: "alpine:latest"}, nop)
		_ = b.PushImage(ctx, api.PushOptions{Name: "reg/app", Tag: "v1"}, nop)
		_ = b.TagImage(ctx, "alpine", "app", "v1")
		_, _ = b.RemoveImage(ctx, "app:v1", false)
		_, _ = b.PruneImages(ctx, api.PruneOptions{})
		_ = b.LoadImages(ctx, strings.NewReader(""), nop)
		_ = b.ExportImages(ctx, []string{"app:v1"}, io.Discard)
	}
	var ok recorder
	run(imageBackend{ops: fakeOps{}, bus: &ok})
	want := []string{
		"image pull alpine:latest alpine:latest",
		"image push reg/app:v1 reg/app:v1",
		"image tag sha256:abc app:v1",
		"image untag sha256:abc app:v1",
		"image delete sha256:abc ",
		"image delete sha256:def ",
		"image prune  42",
		"image load app:v2 app:v2",
		"image save app:v1 app:v1",
	}
	if strings.Join(ok, "\n") != strings.Join(want, "\n") {
		t.Fatalf("events:\n%s", strings.Join(ok, "\n"))
	}
	// failures publish only what the response still lists
	var failed recorder
	run(imageBackend{ops: fakeOps{fail: true}, bus: &failed})
	if strings.Join(failed, "\n") != "image untag sha256:abc app:v1\nimage delete sha256:abc \nimage load app:v2 app:v2" {
		t.Fatalf("failed events:\n%s", strings.Join(failed, "\n"))
	}
}

func TestPublishBuilt(t *testing.T) {
	var r recorder
	b := imageBackend{ops: fakeOps{}, bus: &r}
	b.publishBuilt([]string{"docker.io/library/app:latest", "ghcr.io/o/r:v1"}, "sha256:1")
	b.publishBuilt(nil, "sha256:2")
	want := "image tag sha256:1 app:latest|image tag sha256:1 ghcr.io/o/r:v1|image create sha256:2 "
	if got := strings.Join(r, "|"); got != want {
		t.Fatalf("events = %q", got)
	}
}
