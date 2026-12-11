package containerd

import (
	"context"
	"encoding/json"

	"github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/platforms"
	"github.com/moby/moby/api/types/image"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	refTypeAnnotation   = "vnd.docker.reference.type"
	refDigestAnnotation = "vnd.docker.reference.digest"
	attestationRefType  = "attestation-manifest"
)

// manifestKind classifies an index entry. Attestations always carry the
// digest they attest: docker's CLI dereferences AttestationData.For.
func manifestKind(m ocispec.Descriptor) (image.ManifestKind, *image.AttestationProperties) {
	if m.Annotations[refTypeAnnotation] == attestationRefType {
		return image.ManifestKindAttestation, &image.AttestationProperties{For: digest.Digest(m.Annotations[refDigestAnnotation])}
	}
	if images.IsManifestType(m.MediaType) {
		return image.ManifestKindImage, nil
	}
	return image.ManifestKindUnknown, nil
}

// manifests describes target's platform manifests (one for a single
// manifest image), with what is present locally and its sizes, like
// dockerd's containerd image store.
func (b *Backend) manifests(ctx context.Context, name string, target ocispec.Descriptor) []image.ManifestSummary {
	cs := b.client.ContentStore()
	children := []ocispec.Descriptor{target}
	if images.IsIndexType(target.MediaType) {
		var err error
		if children, err = images.Children(ctx, cs, target); err != nil {
			return nil
		}
	}
	var out []image.ManifestSummary
	for _, m := range children {
		if !images.IsManifestType(m.MediaType) {
			continue
		}
		out = append(out, b.manifestSummary(ctx, cs, name, m))
	}
	return out
}

func (b *Backend) manifestSummary(ctx context.Context, cs content.Store, name string, m ocispec.Descriptor) image.ManifestSummary {
	s := image.ManifestSummary{ID: m.Digest.String(), Descriptor: m}
	s.Kind, s.AttestationData = manifestKind(m)
	man, err := images.Manifest(ctx, cs, m, platforms.All)
	if s.Kind == image.ManifestKindImage {
		// docker's CLI dereferences ImageData of every image manifest,
		// available or not.
		p := manifestPlatform(m)
		if m.Platform == nil && err == nil {
			p = configPlatform(ctx, cs, man.Config, p)
		}
		s.ImageData = &image.ImageProperties{Platform: p, Containers: []string{}}
	}
	if err != nil {
		return s // manifest blob not present: not available
	}
	s.Available = true
	s.Size.Content = m.Size + man.Config.Size
	for _, l := range man.Layers {
		if _, err := cs.Info(ctx, l.Digest); err != nil {
			s.Available = false
			continue
		}
		s.Size.Content += l.Size
	}
	s.Size.Total = s.Size.Content
	if s.ImageData == nil || !s.Available {
		return s
	}
	props := s.ImageData
	img := client.NewImageWithPlatform(b.client, images.Image{Name: name, Target: m}, platforms.Only(props.Platform))
	if total, err := img.Usage(ctx, client.WithSnapshotUsage()); err == nil && total > s.Size.Content {
		props.Size.Unpacked = total - s.Size.Content
	}
	s.Size.Total = s.Size.Content + props.Size.Unpacked
	return s
}

// configPlatform reads os/architecture/variant from an image config; def
// when the config is missing or says nothing.
func configPlatform(ctx context.Context, cs content.Provider, cfg ocispec.Descriptor, def ocispec.Platform) ocispec.Platform {
	raw, err := content.ReadBlob(ctx, cs, cfg)
	if err != nil {
		return def
	}
	return platformFromConfig(raw, def)
}

func platformFromConfig(raw []byte, def ocispec.Platform) ocispec.Platform {
	var c ocispec.Image
	if json.Unmarshal(raw, &c) != nil || c.OS == "" || c.Architecture == "" {
		return def
	}
	return platforms.Normalize(ocispec.Platform{OS: c.OS, Architecture: c.Architecture, Variant: c.Variant, OSVersion: c.OSVersion})
}

// manifestPlatform is the index entry's platform, or the engine's own for
// a single-manifest image.
func manifestPlatform(m ocispec.Descriptor) ocispec.Platform {
	if m.Platform != nil {
		return *m.Platform
	}
	return platforms.DefaultSpec()
}

// bestPlatform picks the platform to read the image config from: the one
// docker run would use when available, else the first available image
// manifest.
func bestPlatform(ms []image.ManifestSummary) (ocispec.Platform, bool) {
	if p, ok := bestMatch(ms, platforms.Default()); ok {
		return p, true
	}
	for _, m := range ms {
		if m.Available && m.ImageData != nil {
			return m.ImageData.Platform, true
		}
	}
	return ocispec.Platform{}, false
}

// bestMatch is the available platform m ranks highest, not the first it
// accepts: on arm64 it also accepts arm/v7 (and amd64 accepts 386), which
// an index may list first.
func bestMatch(ms []image.ManifestSummary, m platforms.MatchComparer) (ocispec.Platform, bool) {
	var best *ocispec.Platform
	for _, s := range ms {
		if !s.Available || s.ImageData == nil || !m.Match(s.ImageData.Platform) {
			continue
		}
		if p := s.ImageData.Platform; best == nil || m.Less(p, *best) {
			best = &p
		}
	}
	if best == nil {
		return ocispec.Platform{}, false
	}
	return *best, true
}

// totalSize sums the available manifests (dockerd's "disk usage").
func totalSize(ms []image.ManifestSummary) int64 {
	var n int64
	for _, m := range ms {
		if m.Available {
			n += m.Size.Total
		}
	}
	return n
}
