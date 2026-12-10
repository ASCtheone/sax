package containerd

import (
	"testing"

	"github.com/containerd/platforms"
	"github.com/moby/moby/api/types/image"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func ms(p string, available bool, total int64) image.ManifestSummary {
	m := image.ManifestSummary{Available: available, Kind: image.ManifestKindImage,
		ImageData: &image.ImageProperties{Platform: platforms.MustParse(p)}}
	m.Size.Total = total
	return m
}

func TestBestPlatform(t *testing.T) {
	native := platforms.DefaultSpec()
	other := "linux/riscv64"
	if p, ok := bestPlatform([]image.ManifestSummary{ms(other, true, 1), ms(platforms.Format(native), true, 2)}); !ok || p.Architecture != native.Architecture {
		t.Fatalf("native not preferred: %+v %v", p, ok)
	}
	if p, ok := bestPlatform([]image.ManifestSummary{ms(platforms.Format(native), false, 0), ms(other, true, 1)}); !ok || p.Architecture != "riscv64" {
		t.Fatalf("fallback = %+v %v", p, ok)
	}
	att := image.ManifestSummary{Available: true, Kind: image.ManifestKindAttestation}
	if _, ok := bestPlatform([]image.ManifestSummary{att, ms(other, false, 0)}); ok {
		t.Fatal("nothing available should be false")
	}
	if got := totalSize([]image.ManifestSummary{ms(other, true, 5), ms(other, false, 7), ms(other, true, 3)}); got != 8 {
		t.Fatalf("totalSize = %d", got)
	}
	_ = ocispec.Platform{}
}

func TestManifestKind(t *testing.T) {
	att := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Annotations: map[string]string{
		refTypeAnnotation: attestationRefType, refDigestAnnotation: "sha256:abc"}}
	k, data := manifestKind(att)
	if k != image.ManifestKindAttestation || data == nil || data.For != "sha256:abc" {
		t.Fatalf("attestation = %v %+v", k, data)
	}
	if k, data := manifestKind(ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest}); k != image.ManifestKindImage || data != nil {
		t.Fatalf("image = %v %+v", k, data)
	}
	if k, _ := manifestKind(ocispec.Descriptor{MediaType: "application/x-other"}); k != image.ManifestKindUnknown {
		t.Fatalf("other = %v", k)
	}
}

func TestManifestPlatform(t *testing.T) {
	p := platforms.MustParse("linux/amd64")
	if got := manifestPlatform(ocispec.Descriptor{Platform: &p}); got.Architecture != "amd64" {
		t.Fatalf("got %+v", got)
	}
	if got := manifestPlatform(ocispec.Descriptor{}); got.Architecture != platforms.DefaultSpec().Architecture {
		t.Fatalf("default = %+v", got)
	}
}

func TestPlatformFromConfig(t *testing.T) {
	def := platforms.MustParse("linux/arm64")
	if p := platformFromConfig([]byte(`{"os":"linux","architecture":"amd64"}`), def); p.Architecture != "amd64" {
		t.Fatalf("amd64 config = %+v", p)
	}
	if p := platformFromConfig([]byte(`{"os":"linux","architecture":"arm","variant":"v7"}`), def); p.Variant != "v7" {
		t.Fatalf("arm config = %+v", p)
	}
	for _, raw := range []string{`{`, `{"os":"linux"}`} {
		if p := platformFromConfig([]byte(raw), def); p.Architecture != "arm64" {
			t.Fatalf("%s should fall back: %+v", raw, p)
		}
	}
}

// TestBestMatch: variants a host also runs (arm/v7 on arm64, 386 on amd64)
// may come first in an index; the host's own platform still wins.
func TestBestMatch(t *testing.T) {
	compat := []image.ManifestSummary{ms("linux/arm/v7", true, 1), ms("linux/386", true, 1),
		ms("linux/amd64", true, 1), ms("linux/arm64", true, 1), ms("linux/riscv64", true, 1)}
	for host, want := range map[string]string{"linux/arm64": "arm64", "linux/amd64": "amd64"} {
		p, ok := bestMatch(compat, platforms.Only(platforms.MustParse(host)))
		if !ok || p.Architecture != want {
			t.Errorf("%s host = %+v", host, p)
		}
	}
	// only a compatible variant present: it is used
	if p, ok := bestMatch(compat[:1], platforms.Only(platforms.MustParse("linux/arm64"))); !ok || p.Variant != "v7" {
		t.Errorf("arm/v7 only = %+v", p)
	}
	if _, ok := bestMatch(compat[4:], platforms.Only(platforms.MustParse("linux/arm64"))); ok {
		t.Error("riscv64 matched arm64")
	}
}
