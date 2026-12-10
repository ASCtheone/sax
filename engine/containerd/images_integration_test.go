//go:build integration

package containerd

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/registry"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

func testBackend(t *testing.T) *Backend {
	t.Helper()
	addr := os.Getenv("SAX_CONTAINERD_ADDRESS")
	if addr == "" {
		addr = "/run/containerd/containerd.sock"
	}
	b, err := New(addr, "sax-it-images")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}

// Pull from Docker Hub, then list, inspect, tag and remove like docker does.
func TestImageLifecycle(t *testing.T) {
	ctx := context.Background()
	b := testBackend(t)
	var msgs []string
	err := b.PullImage(ctx, api.PullOptions{Ref: "alpine:3.22"}, func(m jsonstream.Message) { msgs = append(msgs, m.Status) })
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(msgs, "|")
	for _, want := range []string{"Pulling from library/alpine", "Digest: sha256:", "Status: "} {
		if !strings.Contains(all, want) {
			t.Fatalf("progress %q lacks %q", all, want)
		}
	}
	list, err := b.ListImages(ctx, api.ListOptions{})
	if err != nil || len(list) == 0 {
		t.Fatalf("list = %v %v", list, err)
	}
	insp, err := b.InspectImage(ctx, "alpine:3.22")
	if err != nil || insp.Os != "linux" || len(insp.RootFS.Layers) == 0 || insp.Config == nil {
		t.Fatalf("inspect = %+v %v", insp, err)
	}
	if _, err := b.InspectImage(ctx, insp.ID[7:19]); err != nil {
		t.Fatalf("inspect by short id: %v", err)
	}
	if err := b.TagImage(ctx, "alpine:3.22", "sax/test", "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.RemoveImage(ctx, insp.ID, false); err == nil {
		t.Fatal("removing an ID with two names must need force")
	}
	resp, err := b.RemoveImage(ctx, "sax/test:v1", false)
	if err != nil || len(resp) != 1 || resp[0].Untagged != "sax/test:v1" {
		t.Fatalf("untag = %+v %v", resp, err)
	}
	resp, err = b.RemoveImage(ctx, "alpine:3.22", false)
	if err != nil || resp[len(resp)-1].Deleted != insp.ID {
		t.Fatalf("remove = %+v %v", resp, err)
	}
	if _, err := b.InspectImage(ctx, "alpine:3.22"); !errs.IsNotFound(err) {
		t.Fatalf("inspect after rmi = %v", err)
	}
	if err := b.PullImage(ctx, api.PullOptions{Ref: "alpine:no-such-tag-sax"}, func(jsonstream.Message) {}); !errs.IsNotFound(err) {
		t.Fatalf("missing tag = %v", err)
	}
}

// docker save, rmi, load, history and prune round trip.
func TestArchiveHistoryPrune(t *testing.T) {
	ctx := context.Background()
	b := testBackend(t)
	if err := b.PullImage(ctx, api.PullOptions{Ref: "alpine:3.22"}, func(jsonstream.Message) {}); err != nil {
		t.Fatal(err)
	}
	hist, err := b.ImageHistory(ctx, "alpine:3.22")
	if err != nil || len(hist) == 0 || !strings.HasPrefix(hist[0].ID, "sha256:") || hist[len(hist)-1].Size == 0 {
		t.Fatalf("history = %+v %v", hist, err)
	}
	var buf bytes.Buffer
	if err := b.ExportImages(ctx, []string{"alpine:3.22"}, &buf); err != nil {
		t.Fatal(err)
	}
	if _, err := b.RemoveImage(ctx, "alpine:3.22", false); err != nil {
		t.Fatal(err)
	}
	var loaded []string
	if err := b.LoadImages(ctx, &buf, func(m jsonstream.Message) { loaded = append(loaded, m.Stream) }); err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || loaded[0] != "Loaded image: alpine:3.22\n" {
		t.Fatalf("loaded = %q", loaded)
	}
	if err := b.ExportImages(ctx, []string{"missing-sax"}, &buf); !errs.IsNotFound(err) {
		t.Fatalf("export missing = %v", err)
	}
	report, err := b.PruneImages(ctx, api.PruneOptions{All: true})
	if err != nil || len(report.ImagesDeleted) == 0 || report.SpaceReclaimed == 0 {
		t.Fatalf("prune = %+v %v", report, err)
	}
	if list, _ := b.ListImages(ctx, api.ListOptions{}); len(list) != 0 {
		t.Fatalf("after prune -a = %+v", list)
	}
}

// Push to the registry in SAX_TEST_REGISTRY (e.g. localhost:5000).
func TestPush(t *testing.T) {
	reg := os.Getenv("SAX_TEST_REGISTRY")
	if reg == "" {
		t.Skip("SAX_TEST_REGISTRY not set")
	}
	ctx := context.Background()
	b := testBackend(t)
	if err := b.PullImage(ctx, api.PullOptions{Ref: "alpine:3.22"}, func(jsonstream.Message) {}); err != nil {
		t.Fatal(err)
	}
	if err := b.TagImage(ctx, "alpine:3.22", reg+"/sax/it", "v1"); err != nil {
		t.Fatal(err)
	}
	var msgs []string
	err := b.PushImage(ctx, api.PushOptions{Name: reg + "/sax/it", Tag: "v1"}, func(m jsonstream.Message) { msgs = append(msgs, m.Status) })
	if err != nil {
		t.Fatal(err)
	}
	if all := strings.Join(msgs, "|"); !strings.Contains(all, "v1: digest: sha256:") {
		t.Fatalf("push progress = %q", all)
	}
	if err := b.PushImage(ctx, api.PushOptions{Name: reg + "/sax/none", Tag: "v1"}, func(jsonstream.Message) {}); !errs.IsNotFound(err) {
		t.Fatalf("push missing = %v", err)
	}
	if _, err := b.Login(ctx, registry.AuthConfig{ServerAddress: reg}); err != nil {
		t.Fatalf("login to an open registry: %v", err)
	}
}
