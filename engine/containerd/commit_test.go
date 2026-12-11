package containerd

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/go-archive"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/asc/sax/engine/containers"
)

func TestSetupInitLayer(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/hosts"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := setupInitLayer(root); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "etc/hosts")); string(b) != "keep" {
		t.Fatalf("existing file replaced: %q", b)
	}
	for _, p := range []string{"dev/pts", "dev/shm", "proc", "sys"} {
		if fi, err := os.Stat(filepath.Join(root, p)); err != nil || !fi.IsDir() {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{".dockerenv", "etc/resolv.conf", "etc/hostname", "dev/console"} {
		if fi, err := os.Stat(filepath.Join(root, p)); err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s: %v", p, err)
		}
	}
	if l, err := os.Readlink(filepath.Join(root, "etc/mtab")); err != nil || l != "/proc/mounts" {
		t.Errorf("mtab -> %q %v", l, err)
	}
	if err := setupInitLayer(root); err != nil { // idempotent
		t.Fatal(err)
	}
}

func TestOverlayReadonly(t *testing.T) {
	tests := []struct{ in, want []string }{
		{[]string{"index=off", "workdir=/w", "upperdir=/u", "lowerdir=/l1:/l2"}, []string{"index=off", "lowerdir=/u:/l1:/l2"}},
		{[]string{"upperdir=/u", "workdir=/w"}, []string{"lowerdir=/u"}},
		{[]string{"lowerdir=/l"}, []string{"lowerdir=/l"}},
	}
	for _, tt := range tests {
		in := append([]string(nil), tt.in...)
		if got := overlayReadonly(in); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("overlayReadonly(%v) = %v, want %v", tt.in, got, tt.want)
		}
		if !reflect.DeepEqual(in, tt.in) {
			t.Errorf("input mutated: %v", in)
		}
	}
}

func TestCommitImageConfig(t *testing.T) {
	old := time.Unix(1, 0)
	base := dockerspec.DockerOCIImage{Image: ocispec.Image{
		Author: "base", Platform: ocispec.Platform{Architecture: "arm64", OS: "linux"},
		RootFS:  ocispec.RootFS{Type: "layers", DiffIDs: []digest.Digest{"sha256:a"}},
		History: []ocispec.History{{Created: &old, CreatedBy: "ADD"}},
	}}
	p80, _ := network.ParsePort("80/tcp")
	s := containers.CommitSpec{Comment: "c", CreatedBy: "sh", Config: container.Config{
		Cmd: []string{"sh"}, ExposedPorts: network.PortSet{p80: {}}, Labels: map[string]string{"a": "b"},
		Healthcheck: &container.HealthConfig{Test: []string{"CMD", "true"}, Retries: 2}, Shell: []string{"/bin/bash", "-c"},
	}}
	now := time.Unix(2, 0)
	got := commitImageConfig(base, ocispec.Platform{}, "sha256:b", s, now)
	if got.Author != "base" || got.Architecture != "arm64" || !got.Created.Equal(now) {
		t.Fatalf("image = %+v", got.Image)
	}
	if !reflect.DeepEqual(got.RootFS.DiffIDs, []digest.Digest{"sha256:a", "sha256:b"}) || len(base.RootFS.DiffIDs) != 1 {
		t.Fatalf("diff IDs %v (base %v)", got.RootFS.DiffIDs, base.RootFS.DiffIDs)
	}
	h := got.History[1]
	if len(got.History) != 2 || h.CreatedBy != "sh" || h.Comment != "c" || h.EmptyLayer || h.Author != "base" {
		t.Fatalf("history %+v", got.History)
	}
	c := got.Config
	if _, ok := c.ExposedPorts["80/tcp"]; !ok || c.Labels["a"] != "b" || c.Healthcheck.Retries != 2 || c.Shell[0] != "/bin/bash" {
		t.Fatalf("config %+v", c)
	}

	empty := commitImageConfig(dockerspec.DockerOCIImage{}, ocispec.Platform{Architecture: "amd64", OS: "linux"}, "", containers.CommitSpec{Author: "me"}, now)
	if empty.Architecture != "amd64" || empty.OS != "linux" || empty.Author != "me" || !empty.History[0].EmptyLayer || len(empty.RootFS.DiffIDs) != 0 {
		t.Fatalf("scratch commit %+v", empty)
	}
	if empty.Config.ExposedPorts != nil {
		t.Fatalf("no ports should stay nil: %v", empty.Config.ExposedPorts)
	}
}

func TestToFilesystemChanges(t *testing.T) {
	in := []archive.Change{{Path: "/a", Kind: archive.ChangeModify}, {Path: "/b", Kind: archive.ChangeAdd}, {Path: "/c", Kind: archive.ChangeDelete}}
	want := []container.FilesystemChange{{Path: "/a", Kind: container.ChangeModify}, {Path: "/b", Kind: container.ChangeAdd}, {Path: "/c", Kind: container.ChangeDelete}}
	if got := toFilesystemChanges(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

// An image's symlinked /dev or /etc must not make the init layer write
// outside the rootfs.
func TestSetupInitLayerSymlinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "dev")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/"+filepath.Base(outside)+"-etc", filepath.Join(root, "etc")); err != nil {
		t.Fatal(err)
	}
	if err := setupInitLayer(root); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("wrote outside the rootfs: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.Base(outside)+"-etc", "hosts")); err != nil {
		t.Fatalf("absolute symlink not resolved inside root: %v", err)
	}
}
