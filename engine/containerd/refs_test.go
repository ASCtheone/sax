package containerd

import (
	"strings"
	"testing"
	"time"

	"github.com/containerd/containerd/v2/core/images"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestNormalizeRef(t *testing.T) {
	tests := []struct {
		in, want string
		wantErr  bool
	}{
		{"alpine", "docker.io/library/alpine:latest", false},
		{"alpine:3.22", "docker.io/library/alpine:3.22", false},
		{"ghcr.io/o/r:v1", "ghcr.io/o/r:v1", false},
		{"user/app", "docker.io/user/app:latest", false},
		{"alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f",
			"docker.io/library/alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f", false},
		// a tag next to a digest is ignored, as dockerd does
		{"alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f",
			"docker.io/library/alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f", false},
		{"Bad Ref", "", true},
		{"", "", true},
	}
	for _, tt := range tests {
		got, err := normalizeRef(tt.in)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("normalizeRef(%q) = %q, %v; want %q, err %v", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestFamiliar(t *testing.T) {
	tests := map[string]string{
		"docker.io/library/alpine:latest": "alpine:latest",
		"docker.io/user/app:v1":           "user/app:v1",
		"ghcr.io/o/r:v1":                  "ghcr.io/o/r:v1",
		"not a ref":                       "not a ref",
	}
	for in, want := range tests {
		if got := familiar(in); got != want {
			t.Errorf("familiar(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIDPrefix(t *testing.T) {
	tests := map[string]string{
		"sha256:49340b346798": "49340b346798",
		"49340b346798":        "49340b346798",
		"4934":                "4934",
		"alpine":              "",
		"49340b34679g":        "",
		"":                    "",
	}
	for in, want := range tests {
		if got := idPrefix(in); got != want {
			t.Errorf("idPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGroupImages(t *testing.T) {
	d1 := ocispec.Descriptor{Digest: "sha256:1111111111111111111111111111111111111111111111111111111111111111", MediaType: ocispec.MediaTypeImageIndex}
	d2 := ocispec.Descriptor{Digest: "sha256:2222222222222222222222222222222222222222222222222222222222222222"}
	t0 := time.Unix(100, 0)
	imgs := []images.Image{
		{Name: "docker.io/library/alpine:latest", Target: d1, CreatedAt: t0},
		{Name: "docker.io/library/alpine:3.22", Target: d1, CreatedAt: t0.Add(time.Second)},
		{Name: "docker.io/library/alpine@" + d1.Digest.String(), Target: d1, CreatedAt: t0},
		{Name: "ghcr.io/o/r:v1", Target: d2, CreatedAt: t0},
	}
	groups := groupImages(imgs)
	if len(groups) != 2 {
		t.Fatalf("groups = %+v", groups)
	}
	g := groups[0]
	if g.Target.Digest != d1.Digest {
		t.Fatalf("first group = %+v", g)
	}
	if len(g.Tags) != 2 || g.Tags[0] != "alpine:3.22" || g.Tags[1] != "alpine:latest" {
		t.Fatalf("tags = %v", g.Tags)
	}
	if len(g.Digests) != 1 || g.Digests[0] != "alpine@"+d1.Digest.String() {
		t.Fatalf("digests = %v", g.Digests)
	}
	if len(g.Names) != 3 {
		t.Fatalf("names = %v", g.Names)
	}
	// an untagged build: kept as a name, shown with no tag or repo digest
	d3 := ocispec.Descriptor{Digest: "sha256:3333333333333333333333333333333333333333333333333333333333333333"}
	dg := groupImages([]images.Image{{Name: "moby-dangling@" + d3.Digest.String(), Target: d3, CreatedAt: t0}})
	if len(dg) != 1 || len(dg[0].Tags) != 0 || len(dg[0].Digests) != 0 || len(dg[0].Names) != 1 {
		t.Fatalf("dangling = %+v", dg)
	}
	if isDangling("docker.io/library/alpine@"+d1.Digest.String()) || isDangling("moby-dangling:latest") {
		t.Fatal("isDangling")
	}
}

func TestRemoveTargets(t *testing.T) {
	dg := "moby-dangling@sha256:" + strings.Repeat("3", 64)
	app, app2 := "docker.io/library/app:latest", "docker.io/library/app:v2"
	for _, c := range []struct {
		names []string
		full  string
		force bool
		want  string // "" with err
		err   bool
	}{
		{[]string{dg}, "", false, dg, false},                   // rmi <id> of an untagged build
		{[]string{app, dg}, app, false, app + "," + dg, false}, // last real name takes the dangling one
		{[]string{app, dg}, "", false, app + "," + dg, false},  // by ID: one repository
		{[]string{app, app2, dg}, app, false, app, false},      // other tags stay
		{[]string{app, app2, dg}, "", false, "", true},         // by ID: multiple repositories
		{[]string{app, app2, dg}, "", true, app + "," + app2 + "," + dg, false},
	} {
		got, err := removeTargets(c.names, c.full, c.force)
		if (err != nil) != c.err || strings.Join(got, ",") != c.want {
			t.Errorf("%v %q force=%v = %v %v", c.names, c.full, c.force, got, err)
		}
	}
	if preferredName([]string{dg, app}) != app || preferredName([]string{dg}) != dg {
		t.Fatal("preferredName")
	}
}
