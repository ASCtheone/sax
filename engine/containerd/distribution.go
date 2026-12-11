package containerd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"

	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/core/remotes"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/errdefs"
	"github.com/containerd/platforms"
	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/registry"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

const (
	maxManifestSize = 4 << 20
	// a statement layer's in-toto predicate type
	predicateAnnotation = "in-toto.io/predicate-type"
)

// DistributionInspect implements api.ImageRegistry (GET
// /distribution/{name}/json): the registry's descriptor for name and the
// platforms it offers, as dockerd's fetchManifest reports them.
func (b *Backend) DistributionInspect(ctx context.Context, name string, auth *registry.AuthConfig) (registry.DistributionInspect, error) {
	var out registry.DistributionInspect
	ref, err := reference.ParseAnyReference(name)
	if err != nil {
		return out, errs.Invalid(err.Error())
	}
	named, ok := ref.(reference.Named)
	if !ok {
		if _, ok := ref.(reference.Digested); ok {
			return out, fmt.Errorf("no manifest found for full image ID")
		}
		return out, errs.Invalid("unknown image reference format: " + name)
	}
	if _, ok := named.(reference.Canonical); !ok {
		named = reference.TagNameOnly(named)
	}
	resolver := newResolverWith(ctx, auth, nil)
	resolved, desc, err := resolver.Resolve(ctx, named.String())
	if err != nil {
		return out, remoteErr(err)
	}
	f, err := resolver.Fetcher(ctx, resolved)
	if err != nil {
		return out, remoteErr(err)
	}
	blob, err := fetchBlob(ctx, f, desc)
	if err != nil {
		return out, err
	}
	out.Descriptor = ocispec.Descriptor{MediaType: desc.MediaType, Digest: desc.Digest, Size: desc.Size}
	out.Platforms, err = remotePlatforms(ctx, f, desc, blob)
	return out, err
}

// remotePlatforms lists an index's platforms (attestations left out), or
// a single manifest's from its config.
func remotePlatforms(ctx context.Context, f remotes.Fetcher, desc ocispec.Descriptor, blob []byte) ([]ocispec.Platform, error) {
	if images.IsIndexType(desc.MediaType) {
		var idx ocispec.Index
		if err := json.Unmarshal(blob, &idx); err != nil {
			return nil, fmt.Errorf("decode index: %w", err)
		}
		var out []ocispec.Platform
		for _, m := range idx.Manifests {
			if m.Platform != nil && m.Annotations[refTypeAnnotation] == "" {
				out = append(out, *m.Platform)
			}
		}
		return out, nil
	}
	var man ocispec.Manifest
	if err := json.Unmarshal(blob, &man); err != nil {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}
	cfg, err := fetchBlob(ctx, f, man.Config)
	if err != nil {
		return nil, nil // dockerd: a config it cannot read lists no platform
	}
	var p ocispec.Platform
	if json.Unmarshal(cfg, &p) == nil && (p.OS != "" || p.Architecture != "") {
		return []ocispec.Platform{p}, nil
	}
	return nil, nil
}

func fetchBlob(ctx context.Context, f remotes.Fetcher, desc ocispec.Descriptor) ([]byte, error) {
	rc, err := f.Fetch(ctx, desc)
	if err != nil {
		return nil, remoteErr(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, maxManifestSize+1))
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", desc.Digest, err)
	}
	if len(b) > maxManifestSize {
		return nil, fmt.Errorf("fetch %s: larger than %d bytes", desc.Digest, maxManifestSize)
	}
	return b, nil
}

func remoteErr(err error) error {
	switch {
	case errdefs.IsNotFound(err):
		return errs.NotFound(err.Error())
	case isUnauthorized(err):
		return errs.Unauthorized(err.Error())
	}
	return err
}

// ImageAttestations implements api.ImageRegistry: the in-toto statements
// BuildKit attached to the image's manifest for the platform.
func (b *Backend) ImageAttestations(ctx context.Context, name string, o api.AttestationOptions) ([]image.AttestationStatement, error) {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	g, err := b.findImage(ctx, name)
	if err != nil {
		return nil, err
	}
	out := []image.AttestationStatement{}
	if !images.IsIndexType(g.Target.MediaType) {
		return out, nil
	}
	cs := b.client.ContentStore()
	var idx ocispec.Index
	if err := readJSONBlob(ctx, cs, g.Target, &idx); err != nil {
		return nil, err
	}
	want := platforms.Default()
	if o.Platform != nil {
		want = platforms.Only(*o.Platform)
	}
	att, err := attestationManifest(idx, want)
	if err != nil {
		return nil, err
	}
	if att == nil {
		return out, nil
	}
	var man ocispec.Manifest
	if err := readJSONBlob(ctx, cs, *att, &man); err != nil {
		return nil, err
	}
	return statements(ctx, cs, man, o)
}

// attestationManifest finds the image manifest best matching the
// platform, then the attestation manifest pointing at it (nil if none).
func attestationManifest(idx ocispec.Index, want platforms.MatchComparer) (*ocispec.Descriptor, error) {
	var best *ocispec.Descriptor
	for i, m := range idx.Manifests {
		if m.Platform == nil || m.Annotations[refTypeAnnotation] != "" || !want.Match(*m.Platform) {
			continue
		}
		if best == nil || want.Less(*m.Platform, *best.Platform) {
			best = &idx.Manifests[i]
		}
	}
	if best == nil {
		return nil, errs.NotFound("no manifest found for the requested platform")
	}
	for i, m := range idx.Manifests {
		if m.Annotations[refTypeAnnotation] == attestationRefType && m.Annotations[refDigestAnnotation] == best.Digest.String() {
			return &idx.Manifests[i], nil
		}
	}
	return nil, nil
}

func statements(ctx context.Context, cs content.Provider, man ocispec.Manifest, o api.AttestationOptions) ([]image.AttestationStatement, error) {
	out := []image.AttestationStatement{}
	for _, l := range man.Layers {
		pt := l.Annotations[predicateAnnotation]
		if pt == "" || (len(o.PredicateTypes) > 0 && !slices.Contains(o.PredicateTypes, pt)) {
			continue
		}
		st := image.AttestationStatement{Descriptor: l, PredicateType: pt}
		if o.Statement {
			data, err := content.ReadBlob(ctx, cs, l)
			if err != nil {
				return nil, fmt.Errorf("attestation statement %s is not available locally: %w", l.Digest, err)
			}
			raw := json.RawMessage(data)
			st.Statement = &raw
		}
		out = append(out, st)
	}
	return out, nil
}

func readJSONBlob(ctx context.Context, cs content.Provider, desc ocispec.Descriptor, v any) error {
	b, err := content.ReadBlob(ctx, cs, desc)
	if err != nil {
		if errdefs.IsNotFound(err) {
			return errs.NotFound(fmt.Sprintf("content %s is not available locally", desc.Digest))
		}
		return fmt.Errorf("read %s: %w", desc.Digest, err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("decode %s: %w", desc.Digest, err)
	}
	return nil
}
