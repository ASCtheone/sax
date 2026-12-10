package containerd

import (
	"testing"

	"github.com/containerd/containerd/v2/core/content"
	"github.com/moby/moby/api/types/jsonstream"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestPullProgress(t *testing.T) {
	var got []string
	p := newPullProgress(func(m jsonstream.Message) {
		s := m.ID + " " + m.Status
		if m.Progress != nil {
			s += " " + itoa(m.Progress.Current) + "/" + itoa(m.Progress.Total)
		}
		got = append(got, s)
	})
	l1 := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayerGzip, Digest: "sha256:aaaaaaaaaaaa1111", Size: 100}
	l2 := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayerGzip, Digest: "sha256:bbbbbbbbbbbb2222", Size: 50}
	p.layer(ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: "sha256:m"})
	p.layer(l1)
	p.layer(l2)
	p.layer(l1) // duplicate ignored
	p.update([]content.Status{{Ref: "layer-sha256:aaaaaaaaaaaa1111", Offset: 40, Total: 100}, {Ref: "manifest-sha256:m"}})
	p.update(nil)
	p.finish(map[string]bool{"bbbbbbbbbbbb": true})
	want := []string{
		"aaaaaaaaaaaa Pulling fs layer",
		"bbbbbbbbbbbb Pulling fs layer",
		"aaaaaaaaaaaa Downloading 40/100",
		"aaaaaaaaaaaa Download complete",
		"aaaaaaaaaaaa Pull complete",
		"bbbbbbbbbbbb Already exists",
	}
	if len(got) != len(want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("message %d = %q, want %q (all: %q)", i, got[i], want[i], got)
		}
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}
