package containerd

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/core/remotes/docker"
	"github.com/containerd/errdefs"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/registry"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestRegistryHost(t *testing.T) {
	for in, want := range map[string]string{
		"":                            "docker.io",
		"https://index.docker.io/v1/": "docker.io",
		"registry-1.docker.io":        "docker.io",
		"ghcr.io":                     "ghcr.io",
		"http://localhost:5000/v2/":   "localhost:5000",
	} {
		if got := registryHost(in); got != want {
			t.Errorf("registryHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCredentials(t *testing.T) {
	tests := []struct {
		in         registry.AuthConfig
		user, pass string
	}{
		{registry.AuthConfig{IdentityToken: "tok", Username: "u"}, "", "tok"},
		{registry.AuthConfig{Username: "u", Password: "p"}, "u", "p"},
		{registry.AuthConfig{Auth: "dTpwOnE="}, "u", "p:q"},
		{registry.AuthConfig{Auth: "!!"}, "", ""},
	}
	for _, tt := range tests {
		if u, p := credentials(&tt.in); u != tt.user || p != tt.pass {
			t.Errorf("credentials(%+v) = %q %q", tt.in, u, p)
		}
	}
}

func TestIsUnauthorized(t *testing.T) {
	tests := map[error]bool{
		nil:                        false,
		errdefs.ErrUnauthenticated: true,
		fmt.Errorf("x: %w", errdefs.ErrPermissionDenied):                    true,
		errors.New("unexpected status from HEAD request: 401 Unauthorized"): true,
		errors.New("connection refused"):                                    false,
	}
	for err, want := range tests {
		if got := isUnauthorized(err); got != want {
			t.Errorf("isUnauthorized(%v) = %v", err, got)
		}
	}
}

func TestTagsOfAndIsTagged(t *testing.T) {
	list := []images.Image{
		{Name: "docker.io/library/alpine:3.22"},
		{Name: "docker.io/library/alpine:latest"},
		{Name: "docker.io/library/alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f"},
		{Name: "docker.io/library/alpine-x:1"},
		{Name: "ghcr.io/o/r:v1"},
	}
	got := tagsOf(list, "docker.io/library/alpine")
	if len(got) != 2 || got[0].Name != list[0].Name || got[1].Name != list[1].Name {
		t.Fatalf("tagsOf = %+v", got)
	}
	if !isTagged("docker.io/library/alpine:3.22") || isTagged(list[2].Name) || isTagged("Bad Ref") {
		t.Fatal("isTagged")
	}
}

func TestExportNames(t *testing.T) {
	g := imageGroup{Names: []string{"docker.io/library/alpine:3.22", "docker.io/library/alpine:latest", "docker.io/library/alpine@sha256:4934"}}
	if got := exportNames("alpine:3.22", g); len(got) != 1 || got[0] != "docker.io/library/alpine:3.22" {
		t.Fatalf("by name = %v", got)
	}
	if got := exportNames("4934", g); len(got) != 2 {
		t.Fatalf("by id = %v", got)
	}
	if got := appendUniqueAll([]string{"a"}, "a", "b", "b"); strings.Join(got, ",") != "a,b" {
		t.Fatalf("appendUniqueAll = %v", got)
	}
}

func TestHistoryItems(t *testing.T) {
	t0 := time.Unix(1000, 0)
	cfg := &dockerspec.DockerOCIImage{Image: ocispec.Image{History: []ocispec.History{
		{Created: &t0, CreatedBy: "ADD rootfs"},
		{CreatedBy: "ENV A=1", EmptyLayer: true},
		{CreatedBy: "RUN apk add x", Comment: "c"},
	}}}
	got := historyItems(cfg, []int64{100, 20}, "sha256:img", []string{"alpine:3.22"})
	if len(got) != 3 {
		t.Fatalf("items = %+v", got)
	}
	if got[0].ID != "sha256:img" || got[0].Size != 20 || got[0].Tags[0] != "alpine:3.22" || got[0].Comment != "c" {
		t.Fatalf("newest = %+v", got[0])
	}
	if got[1].ID != missingID || got[1].Size != 0 || got[2].Size != 100 || got[2].Created != 1000 {
		t.Fatalf("older = %+v %+v", got[1], got[2])
	}
	if empty := historyItems(&dockerspec.DockerOCIImage{}, nil, "x", nil); len(empty) != 0 {
		t.Fatal("no history should be empty")
	}
}

func TestPruneCandidates(t *testing.T) {
	byDigest := imageGroup{Digests: []string{"busybox@sha256:" + strings.Repeat("1", 64)}} // pulled by digest
	groups := []imageGroup{{Tags: []string{"a:1"}}, {}, {Tags: []string{"b:1"}}, byDigest}
	if got := pruneCandidates(groups, false); len(got) != 1 || len(got[0].Tags) != 0 || len(got[0].Digests) != 0 {
		t.Fatalf("dangling = %+v", got)
	}
	if got := pruneCandidates(groups, true); len(got) != 4 {
		t.Fatalf("all = %+v", got)
	}
}

type fakeTracker map[string]docker.Status

func (f fakeTracker) GetStatus(k string) (docker.Status, error) {
	s, ok := f[k]
	if !ok {
		return docker.Status{}, errdefs.ErrNotFound
	}
	return s, nil
}
func (f fakeTracker) SetStatus(k string, s docker.Status) { f[k] = s }

func TestPushProgress(t *testing.T) {
	var got []string
	p := newPushProgress(func(m jsonstream.Message) {
		s := m.ID + " " + m.Status
		if m.Progress != nil {
			s += fmt.Sprintf(" %d/%d", m.Progress.Current, m.Progress.Total)
		}
		got = append(got, s)
	})
	l := func(d string) ocispec.Descriptor {
		return ocispec.Descriptor{Digest: digest.Digest("sha256:" + d), Size: 10}
	}
	p.layer(l("aaaaaaaaaaaa1"), "k1")
	p.layer(l("bbbbbbbbbbbb2"), "k2")
	p.layer(l("cccccccccccc3"), "k3")
	p.layer(l("aaaaaaaaaaaa1"), "k1")
	tr := fakeTracker{
		"k1": {Status: content.Status{Offset: 4}},
		"k2": {PushStatus: docker.PushStatus{Exists: true}, Committed: true},
	}
	p.update(tr)
	tr["k1"] = docker.Status{Committed: true}
	p.update(tr)
	p.update(tr)
	p.finish()
	want := []string{
		"aaaaaaaaaaaa Preparing", "bbbbbbbbbbbb Preparing", "cccccccccccc Preparing",
		"aaaaaaaaaaaa Pushing 4/10", "bbbbbbbbbbbb Layer already exists",
		"aaaaaaaaaaaa Pushed", "cccccccccccc Pushed",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}
