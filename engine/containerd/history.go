package containerd

import (
	"context"

	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/platforms"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/api/types/image"
)

const missingID = "<missing>"

// ImageHistory implements api.ImageBackend from the config's history and
// the manifest's layer sizes, newest first like dockerd.
func (b *Backend) ImageHistory(ctx context.Context, name string) ([]image.HistoryResponseItem, error) {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	g, err := b.findImage(ctx, name)
	if err != nil {
		return nil, err
	}
	mans := b.manifests(ctx, g.Names[0], g.Target)
	cfg := b.imageConfig(ctx, g, mans)
	if cfg == nil {
		return []image.HistoryResponseItem{}, nil
	}
	return historyItems(cfg, b.layerSizes(ctx, g, mans), g.Target.Digest.String(), g.Tags), nil
}

func (b *Backend) layerSizes(ctx context.Context, g imageGroup, mans []image.ManifestSummary) []int64 {
	p, ok := bestPlatform(mans)
	if !ok {
		return nil
	}
	m, err := images.Manifest(ctx, b.client.ContentStore(), g.Target, platforms.Only(p))
	if err != nil {
		return nil
	}
	sizes := make([]int64, len(m.Layers))
	for i, l := range m.Layers {
		sizes[i] = l.Size
	}
	return sizes
}

// historyItems pairs history entries with layers (empty-layer entries have
// none) and reverses them; the newest carries the image ID and tags.
func historyItems(cfg *dockerspec.DockerOCIImage, sizes []int64, id string, tags []string) []image.HistoryResponseItem {
	out := make([]image.HistoryResponseItem, 0, len(cfg.History))
	layer := 0
	for _, h := range cfg.History {
		it := image.HistoryResponseItem{ID: missingID, CreatedBy: h.CreatedBy, Comment: h.Comment}
		if h.Created != nil {
			it.Created = h.Created.Unix()
		}
		if !h.EmptyLayer {
			if layer < len(sizes) {
				it.Size = sizes[layer]
			}
			layer++
		}
		out = append(out, it)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if len(out) > 0 {
		out[0].ID = id
		out[0].Tags = nonNil(tags)
	}
	return out
}
