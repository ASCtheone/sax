package containerd

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/containerd/platforms"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/asc/sax/engine/errs"
)

func testIndex() ocispec.Index {
	amd := ocispec.Platform{OS: "linux", Architecture: "amd64"}
	arm := ocispec.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}
	unknown := ocispec.Platform{OS: "unknown", Architecture: "unknown"}
	return ocispec.Index{Manifests: []ocispec.Descriptor{
		{Digest: "sha256:amd", Platform: &amd},
		{Digest: "sha256:arm", Platform: &arm},
		{Digest: "sha256:att-amd", Platform: &unknown, Annotations: map[string]string{refTypeAnnotation: attestationRefType, refDigestAnnotation: "sha256:amd"}},
	}}
}

func TestAttestationManifest(t *testing.T) {
	idx := testIndex()
	got, err := attestationManifest(idx, platforms.Only(ocispec.Platform{OS: "linux", Architecture: "amd64"}))
	if err != nil || got == nil || got.Digest != "sha256:att-amd" {
		t.Fatalf("amd64 = %v %v", got, err)
	}
	if got, err := attestationManifest(idx, platforms.Only(ocispec.Platform{OS: "linux", Architecture: "arm64"})); err != nil || got != nil {
		t.Fatalf("arm64 has none: %v %v", got, err)
	}
	if _, err := attestationManifest(idx, platforms.Only(ocispec.Platform{OS: "linux", Architecture: "s390x"})); !errs.IsNotFound(err) {
		t.Fatalf("s390x = %v", err)
	}
}

func TestRemotePlatformsIndex(t *testing.T) {
	blob, _ := json.Marshal(testIndex())
	got, err := remotePlatforms(context.Background(), nil, ocispec.Descriptor{MediaType: ocispec.MediaTypeImageIndex}, blob)
	if err != nil || len(got) != 2 || got[0].Architecture != "amd64" || got[1].Variant != "v8" {
		t.Fatalf("platforms = %+v %v", got, err)
	}
}
