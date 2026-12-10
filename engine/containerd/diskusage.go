package containerd

import (
	"context"
	"fmt"

	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/core/snapshots"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/platforms"
	"github.com/opencontainers/image-spec/identity"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// LayersSize is what images take on disk, each blob and layer counted
// once however many images share it: the content store's blobs and the
// committed (unpacked image) snapshots. dockerd reports it as LayersSize.
func (b *Backend) LayersSize(ctx context.Context) (int64, error) {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	var n int64
	err := b.client.ContentStore().Walk(ctx, func(info content.Info) error {
		n += info.Size
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("walk content: %w", err)
	}
	sn := b.client.SnapshotService(snapshotter)
	err = sn.Walk(ctx, func(ctx context.Context, info snapshots.Info) error {
		if info.Kind != snapshots.KindCommitted {
			return nil
		}
		if u, uerr := sn.Usage(ctx, info.Name); uerr == nil {
			n += u.Size
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("walk snapshots: %w", err)
	}
	return n, nil
}

// SharedSizes is each image's size shared with other images (by ID): the
// blobs and unpacked layers that another image uses too. docker system df shows it, and the size minus it is what removing
// the image alone frees.
func (b *Backend) SharedSizes(ctx context.Context) (map[string]int64, error) {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	imgs, err := b.client.ImageService().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	parts := map[string]map[string]int64{}
	for _, g := range groupImages(imgs) {
		parts[g.Target.Digest.String()] = b.imageParts(ctx, g)
	}
	return sharedSizes(parts), nil
}

// imageParts is what one image is made of, on every platform present (as
// its size counts them): "blob:<digest>" and "layer:<chain ID>" keys with
// their sizes.
func (b *Backend) imageParts(ctx context.Context, g imageGroup) map[string]int64 {
	out := map[string]int64{}
	for _, m := range b.manifests(ctx, g.Names[0], g.Target) {
		if m.Available && m.ImageData != nil {
			b.platformParts(ctx, g, m.ImageData.Platform, out)
		}
	}
	return out
}

// platformParts adds one platform's parts of g to out.
func (b *Backend) platformParts(ctx context.Context, g imageGroup, p ocispec.Platform, out map[string]int64) {
	cs := b.client.ContentStore()
	m, err := images.Manifest(ctx, cs, g.Target, platforms.Only(p))
	if err != nil {
		return
	}
	for _, d := range append([]ocispec.Descriptor{m.Config}, m.Layers...) {
		out["blob:"+d.Digest.String()] = d.Size
	}
	cfg := b.configFor(ctx, g, p)
	if cfg == nil {
		return
	}
	sn := b.client.SnapshotService(snapshotter)
	for _, chain := range identity.ChainIDs(cfg.RootFS.DiffIDs) {
		if u, err := sn.Usage(ctx, chain.String()); err == nil {
			out["layer:"+chain.String()] = u.Size
		}
	}
}

// sharedSizes sums, for each image, its parts that other images have too.
func sharedSizes(parts map[string]map[string]int64) map[string]int64 {
	users := map[string]int{}
	for _, ps := range parts {
		for k := range ps {
			users[k]++
		}
	}
	out := make(map[string]int64, len(parts))
	for id, ps := range parts {
		var n int64
		for k, size := range ps {
			if users[k] > 1 {
				n += size
			}
		}
		out[id] = n
	}
	return out
}
