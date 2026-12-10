package containerd

import (
	"context"
	"fmt"

	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/image"

	"github.com/asc/sax/engine/api"
)

// PruneImages implements api.ImageBackend: untagged images, or with All
// every image no container uses.
func (b *Backend) PruneImages(ctx context.Context, o api.PruneOptions) (image.PruneReport, error) {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	imgs, err := b.client.ImageService().List(ctx)
	if err != nil {
		return image.PruneReport{}, fmt.Errorf("list images: %w", err)
	}
	report := image.PruneReport{ImagesDeleted: []image.DeleteResponse{}}
	for _, g := range pruneCandidates(groupImages(imgs), o.All) {
		if b.checkNotInUse(ctx, g.Names, false) != nil {
			continue
		}
		size := totalSize(b.manifests(ctx, g.Names[0], g.Target))
		resp, err := b.deleteGroup(ctx, g)
		if err != nil {
			return report, err
		}
		report.ImagesDeleted = append(report.ImagesDeleted, resp...)
		if size > 0 {
			report.SpaceReclaimed += uint64(size)
		}
	}
	return report, nil
}

// pruneCandidates: dangling (no tag) images, or all of them.
func pruneCandidates(groups []imageGroup, all bool) []imageGroup {
	var out []imageGroup
	for _, g := range groups {
		if all || len(g.Tags) == 0 {
			out = append(out, g)
		}
	}
	return out
}

// deleteGroup removes every name of g, the last one synchronously so the
// content is garbage collected before returning.
func (b *Backend) deleteGroup(ctx context.Context, g imageGroup) ([]image.DeleteResponse, error) {
	is := b.client.ImageService()
	var resp []image.DeleteResponse
	for i, n := range g.Names {
		var opts []images.DeleteOpt
		if i == len(g.Names)-1 {
			opts = append(opts, images.SynchronousDelete())
		}
		if err := is.Delete(ctx, n, opts...); err != nil && !errdefs.IsNotFound(err) {
			return resp, fmt.Errorf("delete %s: %w", familiar(n), err)
		}
		if isTagged(n) {
			resp = append(resp, image.DeleteResponse{Untagged: familiar(n)})
		}
	}
	return append(resp, image.DeleteResponse{Deleted: g.Target.Digest.String()}), nil
}
